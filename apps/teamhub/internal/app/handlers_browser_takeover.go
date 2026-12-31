package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/mobilegateway"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/pairedphone"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
)

var errBrowserTakeoverBridgeUnavailable = typedcard.ErrBrowserTakeoverUnavailable

// Only the command and opaque request ID come from the phone. In particular,
// neither a phone nor a browser cookie can specify a Run or a connection.
type takeoverRequest struct {
	PhoneID   string                          `json:"phoneId"`
	SessionID string                          `json:"sessionId"`
	RoomID    string                          `json:"roomId"`
	Runs      []pairedphone.TakeoverRun       `json:"runs"`
	ID        string                          `json:"id,omitempty"`
	Command   *httpapi.BrowserTakeoverCommand `json:"command,omitempty"`
}

type takeoverCoverBridgeRequest struct {
	PhoneID     string                    `json:"phoneId"`
	SessionID   string                    `json:"sessionId"`
	RoomID      string                    `json:"roomId"`
	ID          string                    `json:"id"`
	Runs        []pairedphone.TakeoverRun `json:"runs"`
	IfNoneMatch string                    `json:"ifNoneMatch,omitempty"`
}

type takeoverCoverBridgeResponse struct {
	JPEG   []byte
	ETag   string
	Width  string
	Height string
}

type takeoverDecisionSettleBridgeRequest struct {
	ID     string `json:"id"`
	RunID  string `json:"runId"`
	Action string `json:"action"`
}

type takeoverDecisionStatusBridgeRequest struct {
	ID    string `json:"id"`
	RunID string `json:"runId,omitempty"`
}

type takeoverDecisionSettleBridgeResponse struct {
	Status        string `json:"status"`
	StoppedByUser bool   `json:"stoppedByUser,omitempty"`
}

type takeoverDecisionStatusBridgeResponse struct {
	Active bool   `json:"active"`
	Status string `json:"status"`
}

type takeoverBridgeError struct {
	Code                  string `json:"code"`
	Message               string `json:"message,omitempty"`
	OriginatedFromObserve bool   `json:"-"`
}

var (
	takeoverConflictErrorMessages = map[string]string{
		"FRAME_STALE":                       "Check the latest screen before acting",
		"WINDOW_NOT_FRONT":                  "Target window is not in front",
		"SECURE_INPUT_BLOCKED":              "Protected password input cannot be typed remotely",
		"SYSTEM_PROMPT_BLOCKED":             "Complete the system confirmation prompt on your computer",
		"ELEVATED_WINDOW_BLOCKED":           "Target window requires administrator privileges on your computer",
		"DESKTOP_USER_ACTIVE":               "Recent keyboard or mouse activity was detected on your computer",
		"AGENT_ACTION_IN_FLIGHT":            "Current step is still finishing; try again shortly",
		"TAKEOVER_BUSY":                     "Another takeover session is already active",
		"DESKTOP_LOCKED":                    "Your computer is locked; unlock it and retry",
		"ACCESSIBILITY_PERMISSION_REQUIRED": "Grant accessibility permission in Linger on your computer",
	}
	takeoverGoneErrorMessages = map[string]string{
		"WINDOW_CLOSED":         "Target window was closed",
		"BROWSER_TAKEOVER_GONE": "This page is no longer available",
	}
)

func (a *App) writeTakeoverBridgeError(c *gin.Context, status int, bridgeErr takeoverBridgeError, defaultCode, defaultMessage string) {
	a.writeTakeoverBridgeErrorWithHelper(c, status, bridgeErr, defaultCode, defaultMessage, "", "")
}

func (a *App) writeTakeoverBridgeErrorWithHelper(c *gin.Context, status int, bridgeErr takeoverBridgeError, defaultCode, defaultMessage, computerID, phoneID string) {
	code := strings.TrimSpace(bridgeErr.Code)
	switch status {
	case http.StatusConflict:
		if msg, ok := takeoverConflictErrorMessages[code]; ok {
			if isPrivilegedBoundaryConflict(code) && computerID != "" {
				a.writeErrorWithDetails(c, status, code, msg, a.privilegedHelperConflictDetails(c.Request.Context(), computerID, phoneID))
				return
			}
			a.writeError(c, status, code, msg)
			return
		}
	case http.StatusGone:
		if msg, ok := takeoverGoneErrorMessages[code]; ok {
			a.writeError(c, status, code, msg)
			return
		}
	}
	a.writeError(c, status, defaultCode, defaultMessage)
}

func (a *App) browserTakeover(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	ctx := c.Request.Context()
	phoneID, phone := mobilegateway.PhoneID(ctx)
	connectionID, connected := mobilegateway.ConnectionID(ctx)
	if !phone || !connected {
		a.writeError(c, http.StatusForbidden, "PHONE_ONLY", "Use a paired phone to control this page")
		return
	}
	cfg := a.cfg.Mobile
	if !liveViewportBridgeConfigured(cfg) {
		a.writeError(c, http.StatusNotFound, "NOT_FOUND", "Browser takeover is unavailable")
		return
	}
	req := takeoverRequest{PhoneID: phoneID, SessionID: connectionID, RoomID: c.Param("roomId"), ID: c.Param("id")}
	if c.Request.Method == http.MethodPost {
		var command httpapi.BrowserTakeoverCommand
		if req.ID == "" || len(req.ID) > 64 || decodeStrictJSON(http.MaxBytesReader(c.Writer, c.Request.Body, 8192), &command, "invalid command") != nil || !validTakeoverCommand(command) {
			a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Invalid browser command")
			return
		}
		req.Command = &command
	}
	session := currentPrincipal(c).Session
	runs, err := a.pairedPhones.BrowserTakeoverRuns(ctx, session.AccountID, session.ID, phoneID, req.RoomID)
	if err != nil {
		a.internalError(c, "authorize browser takeover", err)
		return
	}
	if len(runs) == 0 {
		if req.Command == nil {
			c.JSON(http.StatusOK, httpapi.BrowserTakeoverState{})
		} else {
			a.writeError(c, http.StatusGone, "BROWSER_TAKEOVER_GONE", "This page is no longer available")
		}
		return
	}
	req.Runs = runs
	result, status, bridgeErr := callTakeover(ctx, cfg, req)
	switch status {
	case http.StatusOK:
		if req.Command == nil {
			if state, ok := result.(*httpapi.BrowserTakeoverState); ok && state != nil {
				if state.Takeover != nil && (state.Takeover.OriginatedFromObserve == nil || !*state.Takeover.OriginatedFromObserve) {
					a.attachTakeoverDecisionID(ctx, runs[0].TenantID, state.Takeover)
				}
				if a.privilegedHelper != nil && runs[0].ComputerID != "" {
					state.PrivilegedHelper = a.privilegedHelperSummary(ctx, runs[0].ComputerID, phoneID)
				}
			}
		} else if !bridgeErr.OriginatedFromObserve && (req.Command.Action == httpapi.BrowserTakeoverReturn || req.Command.Action == httpapi.BrowserTakeoverCancel) {
			if err := a.settleTakeoverCardAfterCommand(ctx, req.ID, runs[0].OwnerActorID, req.Command.Action); err != nil {
				terminalState := typedcard.OutcomeCodeCancelled
				if req.Command.Action == httpapi.BrowserTakeoverReturn {
					terminalState = typedcard.OutcomeCodeReturned
				}
				a.enqueuePendingTakeoverSettlement(pendingTakeoverSettlement{
					ID:             req.ID,
					DeciderActorID: runs[0].OwnerActorID,
					Status:         terminalState,
				})
				a.writeError(c, http.StatusServiceUnavailable, "BROWSER_TAKEOVER_SYNC_FAILED", "Browser action completed, but syncing the chat card failed")
				return
			}
		}
		c.JSON(status, result)
	case http.StatusBadRequest:
		a.writeError(c, status, "INVALID_REQUEST", "Invalid browser command")
	case http.StatusForbidden:
		a.writeError(c, status, "BROWSER_TAKEOVER_DENIED", "Reopen the request on your paired phone")
	case http.StatusConflict:
		a.writeTakeoverBridgeErrorWithHelper(c, status, bridgeErr, "BROWSER_TAKEOVER_CONFLICT", "Check the latest page before acting", runs[0].ComputerID, phoneID)
	case http.StatusGone, http.StatusNotFound:
		a.writeTakeoverBridgeError(c, http.StatusGone, bridgeErr, "BROWSER_TAKEOVER_GONE", "This page is no longer available")
	default:
		a.writeError(c, http.StatusServiceUnavailable, "BROWSER_TAKEOVER_UNAVAILABLE", "The browser is unavailable")
	}
}

func (a *App) getBrowserTakeoverCover(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	ctx := c.Request.Context()
	phoneID, phone := mobilegateway.PhoneID(ctx)
	connectionID, connected := mobilegateway.ConnectionID(ctx)
	if !phone || !connected {
		a.writeError(c, http.StatusForbidden, "PHONE_ONLY", "Use a paired phone to control this page")
		return
	}
	cfg := a.cfg.Mobile
	if !liveViewportBridgeConfigured(cfg) {
		a.writeError(c, http.StatusNotFound, "NOT_FOUND", "Browser takeover is unavailable")
		return
	}
	id := c.Param("id")
	if id == "" || len(id) > 64 {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Invalid browser takeover cover request")
		return
	}
	params := contractParams[httpapi.GetBrowserTakeoverCoverParams](c)
	var ifNoneMatch string
	if params.IfNoneMatch != nil {
		ifNoneMatch = strings.TrimSpace(*params.IfNoneMatch)
	}
	roomID := c.Param("roomId")
	session := currentPrincipal(c).Session
	runs, err := a.pairedPhones.BrowserTakeoverRuns(ctx, session.AccountID, session.ID, phoneID, roomID)
	if err != nil {
		a.internalError(c, "authorize browser takeover cover", err)
		return
	}
	if len(runs) == 0 {
		a.writeError(c, http.StatusGone, "BROWSER_TAKEOVER_GONE", "This page is no longer available")
		return
	}
	cover, status := callTakeoverCover(ctx, cfg, takeoverCoverBridgeRequest{
		PhoneID:     phoneID,
		SessionID:   connectionID,
		RoomID:      roomID,
		ID:          id,
		Runs:        runs,
		IfNoneMatch: ifNoneMatch,
	})
	switch status {
	case http.StatusOK:
		if cover.ETag != "" {
			c.Header("ETag", cover.ETag)
		}
		if cover.Width != "" {
			c.Header("X-Frame-Width", cover.Width)
		}
		if cover.Height != "" {
			c.Header("X-Frame-Height", cover.Height)
		}
		c.Data(http.StatusOK, "image/jpeg", cover.JPEG)
	case http.StatusNotModified:
		if cover.ETag != "" {
			c.Header("ETag", cover.ETag)
		}
		c.Status(http.StatusNotModified)
	case http.StatusBadRequest:
		a.writeError(c, status, "INVALID_REQUEST", "Invalid browser takeover cover request")
	case http.StatusForbidden:
		a.writeError(c, status, "BROWSER_TAKEOVER_DENIED", "Reopen the request on your paired phone")
	case http.StatusNotFound:
		a.writeError(c, status, "BROWSER_TAKEOVER_COVER_UNAVAILABLE", "No preview image is available for this checkpoint")
	case http.StatusGone:
		a.writeError(c, status, "BROWSER_TAKEOVER_GONE", "This page is no longer available")
	default:
		a.writeError(c, http.StatusServiceUnavailable, "BROWSER_TAKEOVER_UNAVAILABLE", "The browser is unavailable")
	}
}

func (a *App) attachTakeoverDecisionID(ctx context.Context, tenantID string, takeover *httpapi.BrowserTakeover) {
	if a == nil || takeover == nil || takeover.Id == "" || tenantID == "" {
		return
	}
	if takeover.DecisionId != nil && *takeover.DecisionId != "" {
		return
	}
	lookup := a.browserTakeoverLookupDecisionID
	if lookup == nil {
		if a.typedCards == nil {
			return
		}
		lookup = a.typedCards.LookupBrowserTakeoverDecisionID
	}
	decisionID, err := lookup(ctx, tenantID, takeover.Id)
	if err != nil {
		if a.logger != nil {
			a.logger.Warn("mobile.takeover_decision_lookup_failed", "error", err)
		}
		return
	}
	if decisionID != "" {
		takeover.DecisionId = &decisionID
	}
}

func (a *App) settleTakeoverCardAfterCommand(ctx context.Context, takeoverID, deciderActorID string, action httpapi.BrowserTakeoverCommandAction) error {
	if a == nil || takeoverID == "" {
		return nil
	}
	settle := a.browserTakeoverSettleCard
	if settle == nil {
		if a.typedCards == nil {
			return nil
		}
		settle = a.typedCards.SettleBrowserTakeoverDecision
	}
	terminalState := typedcard.OutcomeCodeCancelled
	if action == httpapi.BrowserTakeoverReturn {
		terminalState = typedcard.OutcomeCodeReturned
	}
	if err := settle(ctx, takeoverID, deciderActorID, terminalState, false); err != nil {
		if a.logger != nil {
			a.logger.Warn("mobile.takeover_card_settle_failed", "error", err)
		}
		return err
	}
	return nil
}

func validTakeoverCommand(cmd httpapi.BrowserTakeoverCommand) bool {
	if !cmd.Action.Valid() || (cmd.Lease != nil && len(*cmd.Lease) > 128) || (cmd.Text != nil && len(*cmd.Text) > 1024) {
		return false
	}
	if cmd.Action == httpapi.BrowserTakeoverClaim {
		return cmd.Lease == nil
	}
	if cmd.Action == httpapi.BrowserTakeoverReturn || cmd.Action == httpapi.BrowserTakeoverCancel {
		return true
	}
	if cmd.Lease == nil || *cmd.Lease == "" {
		return false
	}
	switch cmd.Action {
	case httpapi.BrowserTakeoverFrame, httpapi.BrowserTakeoverRelease, httpapi.BrowserTakeoverRefocus:
		return true
	}
	if cmd.Version == nil || *cmd.Version < 1 {
		return false
	}
	normalized := func(f *float64) bool { return f != nil && *f >= 0 && *f <= 1 }
	switch cmd.Action {
	case httpapi.BrowserTakeoverScroll, httpapi.BrowserTakeoverDrag:
		return normalized(cmd.X) && normalized(cmd.Y) && normalized(cmd.ToX) && normalized(cmd.ToY)
	case httpapi.BrowserTakeoverTap:
		return normalized(cmd.X) && normalized(cmd.Y)
	case httpapi.BrowserTakeoverText:
		return cmd.Text != nil && *cmd.Text != ""
	case httpapi.BrowserTakeoverEnter, httpapi.BrowserTakeoverBackspace, httpapi.BrowserTakeoverEscape:
		return true
	}
	return false
}

func callTakeover(ctx context.Context, cfg config.MobileConfig, req takeoverRequest) (any, int, takeoverBridgeError) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, http.StatusBadRequest, takeoverBridgeError{}
	}
	var result any = &httpapi.BrowserTakeoverResult{}
	if req.Command == nil {
		result = &httpapi.BrowserTakeoverState{}
	}
	status, bridgeErr := takeoverExchangeWithError(ctx, cfg, http.MethodPost, "/browser-takeover", bytes.NewReader(payload), result, "X-Previous-Takeover", "")
	if status != http.StatusOK {
		return nil, status, bridgeErr
	}
	return result, status, bridgeErr
}

type takeoverBridgeJPEG struct {
	JPEG    []byte
	ETag    string
	Width   string
	Height  string
	Version string
}

// doTakeoverBridgeRequest performs one authenticated round-trip over the
// private local daemon socket. Redirects and transport retries are disabled so
// credentials are never disclosed and non-idempotent commands never replay.
func doTakeoverBridgeRequest(
	ctx context.Context,
	cfg config.MobileConfig,
	method, path string,
	body io.Reader,
	timeout time.Duration,
	headerName, headerValue string,
) (*http.Response, context.CancelFunc, int) {
	if len(cfg.BrowserTakeoverSecret) < 32 || !privateTakeoverSocket(cfg.BrowserTakeoverSocket) {
		return nil, nil, http.StatusServiceUnavailable
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	request, err := http.NewRequestWithContext(reqCtx, method, "http://computer.invalid"+path, body)
	if err != nil {
		cancel()
		return nil, nil, http.StatusServiceUnavailable
	}
	if headerName != "" && headerValue != "" {
		request.Header.Set(headerName, headerValue)
	}
	if path == takeoverWaitPath || path == "/browser-takeover/pending" {
		request.Header.Set("X-Takeover-Notice-Origin", "1")
	}
	if path == "/browser-takeover" {
		request.Header.Set("X-Takeover-Has-Cover", "1")
	}
	if path == "/browser-takeover" || path == "/live-viewport" {
		request.Header.Set("X-Takeover-Desktop-Fields", "1")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+cfg.BrowserTakeoverSecret)
	transport := http.Transport{
		DisableKeepAlives:  true,
		DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialTakeoverBridge(ctx, cfg.BrowserTakeoverSocket)
		},
	}
	response, err := transport.RoundTrip(request)
	if err != nil {
		cancel()
		return nil, nil, http.StatusServiceUnavailable
	}
	return response, cancel, response.StatusCode
}

func callTakeoverBridgeJPEG(ctx context.Context, cfg config.MobileConfig, path string, req any) (*takeoverBridgeJPEG, int) {
	frame, status, _ := callTakeoverBridgeJPEGWithError(ctx, cfg, path, req)
	return frame, status
}

func callTakeoverBridgeJPEGWithError(ctx context.Context, cfg config.MobileConfig, path string, req any) (*takeoverBridgeJPEG, int, takeoverBridgeError) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, http.StatusBadRequest, takeoverBridgeError{}
	}
	response, cancel, status := doTakeoverBridgeRequest(ctx, cfg, http.MethodPost, path, bytes.NewReader(payload), 8*time.Second, "", "")
	if response == nil {
		return nil, status, takeoverBridgeError{}
	}
	defer cancel()
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotModified {
		return &takeoverBridgeJPEG{
			ETag: strings.TrimSpace(response.Header.Get("ETag")),
		}, http.StatusNotModified, takeoverBridgeError{}
	}
	if response.StatusCode != http.StatusOK {
		var bridgeErr takeoverBridgeError
		if response.StatusCode == http.StatusConflict || response.StatusCode == http.StatusGone {
			raw, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
			if len(raw) > 0 {
				_ = json.Unmarshal(raw, &bridgeErr)
			}
		}
		return nil, response.StatusCode, bridgeErr
	}
	contentType := strings.ToLower(strings.TrimSpace(strings.Split(response.Header.Get("Content-Type"), ";")[0]))
	if contentType != "image/jpeg" {
		return nil, http.StatusServiceUnavailable, takeoverBridgeError{}
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, liveViewportMaxFrameBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > liveViewportMaxFrameBytes {
		return nil, http.StatusServiceUnavailable, takeoverBridgeError{}
	}
	return &takeoverBridgeJPEG{
		JPEG:    raw,
		ETag:    strings.TrimSpace(response.Header.Get("ETag")),
		Width:   strings.TrimSpace(response.Header.Get("X-Frame-Width")),
		Height:  strings.TrimSpace(response.Header.Get("X-Frame-Height")),
		Version: strings.TrimSpace(response.Header.Get("X-Frame-Version")),
	}, http.StatusOK, takeoverBridgeError{}
}

func callTakeoverCover(ctx context.Context, cfg config.MobileConfig, req takeoverCoverBridgeRequest) (*takeoverCoverBridgeResponse, int) {
	frame, status := callTakeoverBridgeJPEG(ctx, cfg, "/browser-takeover/cover", req)
	if frame == nil {
		return nil, status
	}
	return &takeoverCoverBridgeResponse{
		JPEG:   frame.JPEG,
		ETag:   frame.ETag,
		Width:  frame.Width,
		Height: frame.Height,
	}, status
}

type localBrowserTakeoverSettler struct {
	cfg config.MobileConfig
}

func (s localBrowserTakeoverSettler) SettleBrowserTakeover(ctx context.Context, takeoverID, runID, action string) (typedcard.BrowserTakeoverSettleOutcome, error) {
	return callTakeoverDecisionSettle(ctx, s.cfg, takeoverDecisionSettleBridgeRequest{
		ID:     takeoverID,
		RunID:  runID,
		Action: action,
	})
}

func (s localBrowserTakeoverSettler) InspectBrowserTakeover(ctx context.Context, takeoverID, runID string) (typedcard.BrowserTakeoverStatus, error) {
	return callTakeoverDecisionStatus(ctx, s.cfg, takeoverDecisionStatusBridgeRequest{
		ID:    takeoverID,
		RunID: runID,
	})
}

func callTakeoverDecisionStatus(ctx context.Context, cfg config.MobileConfig, req takeoverDecisionStatusBridgeRequest) (typedcard.BrowserTakeoverStatus, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return typedcard.BrowserTakeoverStatus{}, typedcard.ErrInvalid
	}
	response, cancel, _ := doTakeoverBridgeRequest(ctx, cfg, http.MethodPost, "/browser-takeover/decision-status", bytes.NewReader(payload), 8*time.Second, "", "")
	if response == nil {
		return typedcard.BrowserTakeoverStatus{}, errBrowserTakeoverBridgeUnavailable
	}
	defer cancel()
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
		var body takeoverDecisionStatusBridgeResponse
		if decodeStrictJSON(&io.LimitedReader{R: response.Body, N: 8192}, &body, "invalid response") != nil {
			return typedcard.BrowserTakeoverStatus{}, errBrowserTakeoverBridgeUnavailable
		}
		return typedcard.BrowserTakeoverStatus{
			Known:  true,
			Active: body.Active,
			Status: body.Status,
		}, nil
	case http.StatusGone:
		var body takeoverDecisionSettleBridgeResponse
		if decodeStrictJSON(&io.LimitedReader{R: response.Body, N: 8192}, &body, "invalid response") != nil || body.Status == "" {
			return typedcard.BrowserTakeoverStatus{}, errBrowserTakeoverBridgeUnavailable
		}
		return typedcard.BrowserTakeoverStatus{
			Known:         true,
			Active:        false,
			Status:        body.Status,
			StoppedByUser: body.StoppedByUser,
		}, nil
	case http.StatusNotFound:
		return typedcard.BrowserTakeoverStatus{Known: false}, nil
	default:
		return typedcard.BrowserTakeoverStatus{}, errBrowserTakeoverBridgeUnavailable
	}
}

func callTakeoverDecisionSettle(ctx context.Context, cfg config.MobileConfig, req takeoverDecisionSettleBridgeRequest) (typedcard.BrowserTakeoverSettleOutcome, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return typedcard.BrowserTakeoverSettleOutcome{}, typedcard.ErrInvalid
	}
	response, cancel, _ := doTakeoverBridgeRequest(ctx, cfg, http.MethodPost, "/browser-takeover/decision-settle", bytes.NewReader(payload), 10*time.Second, "", "")
	if response == nil {
		return typedcard.BrowserTakeoverSettleOutcome{}, errBrowserTakeoverBridgeUnavailable
	}
	defer cancel()
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
		var body takeoverDecisionSettleBridgeResponse
		if decodeStrictJSON(&io.LimitedReader{R: response.Body, N: 8192}, &body, "invalid response") != nil {
			return typedcard.BrowserTakeoverSettleOutcome{}, errBrowserTakeoverBridgeUnavailable
		}
		if body.Status == "" {
			if req.Action == "return" {
				body.Status = typedcard.OutcomeCodeReturned
			} else {
				body.Status = typedcard.OutcomeCodeCancelled
			}
		}
		return typedcard.BrowserTakeoverSettleOutcome{
			Status:        body.Status,
			StoppedByUser: body.StoppedByUser,
		}, nil
	case http.StatusGone:
		var body takeoverDecisionSettleBridgeResponse
		if decodeStrictJSON(&io.LimitedReader{R: response.Body, N: 8192}, &body, "invalid response") != nil || body.Status == "" {
			return typedcard.BrowserTakeoverSettleOutcome{}, errBrowserTakeoverBridgeUnavailable
		}
		return typedcard.BrowserTakeoverSettleOutcome{
			Status:        body.Status,
			StoppedByUser: body.StoppedByUser,
			AlreadyEnded:  true,
		}, nil
	case http.StatusConflict:
		return typedcard.BrowserTakeoverSettleOutcome{}, typedcard.ErrConflict
	case http.StatusBadRequest:
		return typedcard.BrowserTakeoverSettleOutcome{}, typedcard.ErrInvalid
	default:
		return typedcard.BrowserTakeoverSettleOutcome{}, errBrowserTakeoverBridgeUnavailable
	}
}

// Use one round trip per command. Redirects and transport retries could
// disclose a credential or repeat a command whose acknowledgement was lost.
func takeoverExchange(ctx context.Context, cfg config.MobileConfig, method, path string, body io.Reader, result any, previous string) int {
	return takeoverExchangeWithHeader(ctx, cfg, method, path, body, result, "X-Previous-Takeover", previous)
}

func takeoverExchangeWithHeader(ctx context.Context, cfg config.MobileConfig, method, path string, body io.Reader, result any, headerName, headerValue string) int {
	status, _ := takeoverExchangeWithError(ctx, cfg, method, path, body, result, headerName, headerValue)
	return status
}

func takeoverExchangeWithError(ctx context.Context, cfg config.MobileConfig, method, path string, body io.Reader, result any, headerName, headerValue string) (int, takeoverBridgeError) {
	timeout := 8 * time.Second
	if path == takeoverWaitPath || path == takeoverLifecycleWaitPath {
		timeout += time.Minute
	}
	response, cancel, status := doTakeoverBridgeRequest(ctx, cfg, method, path, body, timeout, headerName, headerValue)
	if response == nil {
		return status, takeoverBridgeError{}
	}
	defer cancel()
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		var bridgeErr takeoverBridgeError
		if response.StatusCode == http.StatusConflict || response.StatusCode == http.StatusGone {
			raw, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
			if len(raw) > 0 {
				_ = json.Unmarshal(raw, &bridgeErr)
			}
		}
		return response.StatusCode, bridgeErr
	}
	reader := &io.LimitedReader{R: response.Body, N: 4 << 20}
	if decodeStrictJSON(reader, result, "invalid response") != nil || reader.N == 0 {
		return http.StatusServiceUnavailable, takeoverBridgeError{}
	}
	meta := takeoverBridgeError{
		OriginatedFromObserve: strings.EqualFold(strings.TrimSpace(response.Header.Get("X-Takeover-Originated-From-Observe")), "true"),
	}
	return http.StatusOK, meta
}
