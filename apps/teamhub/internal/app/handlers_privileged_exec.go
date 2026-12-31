package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentauth"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentregistry"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/messagecreation"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
	api "github.com/simplexai-labs/linger/contracts-go/teamhubagentapi"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

const (
	privilegedExecMaxSubmitBodyBytes = 64 * 1024
	privilegedExecMaxPasswordBytes   = 4096
	// Accommodates worst-case 6x JSON escaping (\u00xx) of 32 KiB daemon output
	// plus 2 KiB preview and response metadata.
	privilegedExecMaxBridgeRespBytes = 256 * 1024
)

type localPrivilegedExecBridgeResponse struct {
	Outcome       string `json:"outcome"`
	ExitCode      int    `json:"exit_code"`
	DurationMS    int64  `json:"duration_ms"`
	Output        string `json:"output,omitempty"`
	OutputPreview string `json:"output_preview,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	ErrorMessage  string `json:"error_message,omitempty"`
}

type privilegedExecBridgeResult struct {
	Resp               *localPrivilegedExecBridgeResponse
	HTTPStatus         int
	BridgeErrorCode    string
	BridgeErrorMessage string
	PostWriteUncertain bool
}

type decodedPrivilegedExecSubmit struct {
	ExpectedVersion int64
	ConfirmDigest   string
	PasswordBytes   []byte
	HasPassword     bool
}

// createAgentPrivilegedExecRequest posts a zero-disk, command-bound
// privileged_exec decision card for the owner of the Agent's placed Local
// Computer. Target computer_id, platform, display name, and owner all come
// from the Agent's live LocalComputerPlacementDetails, never from request
// fields or TeamHub's own runtime.GOOS.
func (a *App) createAgentPrivilegedExecRequest(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	token, ok := a.agentCommandBearer(c)
	if !ok {
		return
	}
	var request api.AgentPrivilegedExecRequestCreateRequest
	if !a.decodeAgentRequest(c, &request) {
		return
	}
	if !agentregistry.AgentInvocationPattern.MatchString(request.InvocationId) {
		a.writeAgentAPIError(c, http.StatusBadRequest, api.AgentApiErrorCodeInvalidRequest, "Privileged execution request is invalid")
		return
	}
	ttl, timeoutSec, ok := validatePrivilegedExecBounds(request.TtlSeconds, request.ExecTimeoutSeconds)
	if !ok {
		a.writeAgentAPIError(c, http.StatusBadRequest, api.AgentApiErrorCodeInvalidRequest, "Privileged execution ttl_seconds or exec_timeout_seconds is out of range")
		return
	}
	ctx := c.Request.Context()
	auth, err := a.agentAuth.Authorize(ctx, token, "request_privileged_exec")
	if a.writeAgentAuthError(c, "request privileged execution", err) {
		return
	}
	if auth.Principal == nil {
		a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "Privileged execution requests require an Agent identity")
		return
	}
	if !liveViewportBridgeConfigured(a.cfg.Mobile) {
		a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "Privileged execution requires a paired local computer daemon")
		return
	}
	placement, err := a.agents.LocalComputerPlacementDetails(ctx, auth.TenantID, auth.AgentActorID)
	if errors.Is(err, pgx.ErrNoRows) {
		a.writeAgentAPIError(c, http.StatusConflict, api.AgentApiErrorCodeOperationForbidden, "This Agent does not run on a Local Computer, so it cannot request privileged execution")
		return
	}
	if err != nil {
		if a.logger != nil {
			a.logger.Error("read privileged exec placement", "request_id", c.GetString("request_id"), "error_type", fmt.Sprintf("%T", err))
		}
		a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "Privileged execution requests are temporarily unavailable")
		return
	}
	platform := strings.TrimSpace(placement.Platform)
	if platform != "darwin" && platform != "linux" {
		a.writeAgentAPIError(c, http.StatusBadRequest, api.AgentApiErrorCodeInvalidRequest, "Privileged execution cards are supported on macOS and Linux in V1")
		return
	}
	roomID, ok := a.resolvePrivilegedExecRequestRoom(c, auth, placement.OwnerActorID, request.ThreadId)
	if !ok {
		return
	}
	// Resolve the originating Run against the Agent's source Room before any
	// cross-Room redirect so explicit user Stop blocks late card creation even
	// after the Run reached terminal "canceled" status.
	claimedRunID := messagecreation.RunClaim(ctx)
	runID, err := a.typedCards.RunClaim(ctx, auth.TenantID, auth.AgentActorID, auth.RoomID)
	if err != nil {
		a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "Privileged execution requests are temporarily unavailable")
		return
	}
	requiresPassword := true
	if request.RequiresPassword != nil {
		requiresPassword = *request.RequiresPassword
	}
	hostName := strings.TrimSpace(placement.DisplayName)
	if hostName == "" {
		hostName = "This Computer"
	}
	hostName = truncateRunes(hostName, 120)
	decision := typedcard.PrivilegedExecDecision{
		Title:              request.Title,
		Purpose:            request.Purpose,
		Argv:               request.Argv,
		Cwd:                request.Cwd,
		ComputerID:         placement.ComputerID,
		HostName:           hostName,
		Platform:           platform,
		RequiresPassword:   requiresPassword,
		TTL:                ttl,
		ExecTimeoutSeconds: timeoutSec,
	}
	encoded, _ := json.Marshal(struct {
		RoomID             string   `json:"room_id"`
		ComputerID         string   `json:"computer_id"`
		Title              string   `json:"title"`
		Purpose            string   `json:"purpose"`
		Argv               []string `json:"argv"`
		Cwd                string   `json:"cwd"`
		RequiresPassword   bool     `json:"requires_password"`
		TTLSeconds         int64    `json:"ttl_seconds"`
		ExecTimeoutSeconds int      `json:"exec_timeout_seconds"`
	}{
		RoomID:             roomID,
		ComputerID:         placement.ComputerID,
		Title:              strings.TrimSpace(decision.Title),
		Purpose:            strings.TrimSpace(decision.Purpose),
		Argv:               decision.Argv,
		Cwd:                decision.Cwd,
		RequiresPassword:   decision.RequiresPassword,
		TTLSeconds:         int64(ttl / time.Second),
		ExecTimeoutSeconds: timeoutSec,
	})
	hash := sha256.Sum256(encoded)
	cardCtx := ctx
	if roomID != auth.RoomID {
		cardCtx = messagecreation.WithRunClaim(ctx, "")
	}
	result, err := a.typedCards.CreateDecision(cardCtx, roomID, auth.AgentID, "privileged-exec-"+request.InvocationId, hash[:], typedcard.DecisionCommand{
		Principal:      auth.Principal,
		DeciderActorID: placement.OwnerActorID,
		RunID:          runID.String,
		ClaimedRunID:   claimedRunID,
		AlterEgoTaskID: auth.ParticipantTaskID,
		PrivilegedExec: &decision,
	})
	switch {
	case errors.Is(err, typedcard.ErrRunStopped):
		a.writeAgentAPIError(c, http.StatusConflict, api.AgentApiErrorCodeConflict, "This Run was stopped by the user; do not request further privileged actions")
		return
	case errors.Is(err, typedcard.ErrAssigneeNotMember):
		a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "The Computer owner isn't in this chat, so there is nobody to authorize here")
		return
	case errors.Is(err, typedcard.ErrInvalid):
		a.writeAgentAPIError(c, http.StatusBadRequest, api.AgentApiErrorCodeInvalidRequest, "The privileged execution request violates V1 single-command or card validation rules")
		return
	case errors.Is(err, typedcard.ErrIdempotencyConflict):
		a.writeAgentAPIError(c, http.StatusConflict, api.AgentApiErrorCodeIdempotencyConflict, "This operation already posted a different privileged execution request")
		return
	case errors.Is(err, typedcard.ErrForbidden), errors.Is(err, typedcard.ErrNotFound):
		a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "Privileged execution requests are unavailable in this chat")
		return
	case err != nil:
		if a.logger != nil {
			a.logger.Error("create privileged exec request", "request_id", c.GetString("request_id"), "error_type", fmt.Sprintf("%T", err))
		}
		a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "Privileged execution requests are temporarily unavailable")
		return
	}
	expiresAt := time.Now().UTC().Add(ttl)
	if result.ExpiresAt != nil {
		expiresAt = result.ExpiresAt.UTC()
	}
	c.JSON(http.StatusOK, api.AgentPrivilegedExecRequestCreateResponse{
		InteractionId: result.DecisionID,
		MessageId:     result.MessageID,
		RoomId:        roomID,
		Status:        api.AgentPrivilegedExecRequestCreateResponseStatusPending,
		CommandDigest: typedcard.PrivilegedExecCommandDigest(placement.ComputerID, request.Argv, request.Cwd),
		ExpiresAt:     expiresAt,
	})
}

func validatePrivilegedExecBounds(ttlSeconds, execTimeoutSeconds *int) (time.Duration, int, bool) {
	ttl := typedcard.PrivilegedExecDefaultTTL
	if ttlSeconds != nil {
		minSec := int(typedcard.PrivilegedExecMinTTL / time.Second)
		maxSec := int(typedcard.PrivilegedExecMaxTTL / time.Second)
		if *ttlSeconds < minSec || *ttlSeconds > maxSec {
			return 0, 0, false
		}
		ttl = time.Duration(*ttlSeconds) * time.Second
	}
	timeoutSec := typedcard.PrivilegedExecDefaultTimeoutSec
	if execTimeoutSeconds != nil {
		if *execTimeoutSeconds < typedcard.PrivilegedExecMinTimeoutSec || *execTimeoutSeconds > typedcard.PrivilegedExecMaxTimeoutSec {
			return 0, 0, false
		}
		timeoutSec = *execTimeoutSeconds
	}
	return ttl, timeoutSec, true
}

func (a *App) resolvePrivilegedExecRequestRoom(c *gin.Context, auth agentauth.Authorization, ownerID string, threadID *string) (string, bool) {
	ctx := c.Request.Context()
	if threadID != nil {
		if auth.ParticipantTaskID != "" {
			a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "A Task cannot target a Thread for a privileged execution request")
			return "", false
		}
		thread, err := a.collaboration.AgentThreadRoom(ctx, auth.TenantID, auth.AgentActorID, *threadID)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !agentauth.AllowsRoomTarget(auth, thread.ParentRoomID) {
			a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "That Thread isn't in this chat")
			return "", false
		}
		if err != nil {
			a.writeAgentAPIError(c, http.StatusServiceUnavailable, api.AgentApiErrorCodeDependencyUnavailable, "Privileged execution requests are temporarily unavailable")
			return "", false
		}
		return thread.RoomID, true
	}
	roomID, err := a.humanConfirmationRoom(ctx, auth, ownerID)
	if err != nil || roomID == "" {
		a.writeAgentAPIError(c, http.StatusForbidden, api.AgentApiErrorCodeForbidden, "The Computer owner has no chat with this Agent to show the privileged execution card")
		return "", false
	}
	if auth.ParticipantTaskID == "" && auth.RoomID != "" && roomID != auth.RoomID {
		a.writeAgentAPIError(c, http.StatusConflict, api.AgentApiErrorCodeOperationForbidden, "The owner of this Computer is not in this chat, so they cannot authorize privileged execution here")
		return "", false
	}
	return roomID, true
}

func truncateRunes(value string, maxRunes int) string {
	if utf8.RuneCountInString(value) <= maxRunes {
		return value
	}
	return string([]rune(value)[:maxRunes])
}

// submitDecisionPrivilegedExec confirms and dispatches a pending
// privileged_exec decision card directly over the private local computer daemon
// bridge. The submitted OS administrator password is held exclusively in
// mutable []byte buffers, never written to Postgres/WAL/logs, and zeroed as
// soon as the request body is parsed and immediately after bridge handoff.
func (a *App) submitDecisionPrivilegedExec(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !liveViewportBridgeConfigured(a.cfg.Mobile) {
		a.writeError(c, http.StatusServiceUnavailable, string(httpapi.PrivilegedExecErrorLocalDaemonRequired), "Privileged execution requires a paired local computer daemon")
		return
	}
	submitReq, errMsg := decodePrivilegedExecSubmitRequest(c.Writer, c.Request.Body)
	defer func() {
		clear(submitReq.PasswordBytes)
		runtime.KeepAlive(submitReq.PasswordBytes)
	}()
	if errMsg != "" {
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", errMsg)
		return
	}

	accountID := currentPrincipal(c).Session.AccountID
	decisionID := c.Param("decisionId")
	claim, err := a.typedCards.BeginPrivilegedExecExecution(
		c.Request.Context(),
		accountID,
		decisionID,
		submitReq.ExpectedVersion,
		submitReq.ConfirmDigest,
		submitReq.HasPassword,
	)
	if a.writePrivilegedExecBeginError(c, err) {
		return
	}

	// Once authorized and marked executing in Postgres, detach from request
	// cancellation so a brief mobile disconnect cannot orphan the card in
	// "executing" state; execution remains strictly bounded by the timeout.
	detachedCtx := context.WithoutCancel(c.Request.Context())
	bridgeRes := callPrivilegedExecBridge(detachedCtx, a.cfg.Mobile, claim, submitReq.PasswordBytes)
	clear(submitReq.PasswordBytes)
	runtime.KeepAlive(submitReq.PasswordBytes)

	a.settlePrivilegedExecBridgeResult(detachedCtx, c, claim, bridgeRes)
}

// decodePrivilegedExecSubmitRequest reads the bounded JSON body via
// json.Unmarshal (avoiding json.Decoder's unzeroable internal buffer),
// rejects unknown fields, decodes the password into a mutable []byte slice,
// and zeroes both rawBody and the raw password JSON token before returning so
// no extra plaintext copies survive during the bridge execution wait.
func decodePrivilegedExecSubmitRequest(w http.ResponseWriter, body io.ReadCloser) (decodedPrivilegedExecSubmit, string) {
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, body, privilegedExecMaxSubmitBodyBytes))
	defer func() {
		clear(rawBody)
		runtime.KeepAlive(rawBody)
	}()
	if err != nil {
		return decodedPrivilegedExecSubmit{}, "Privileged execution request is invalid"
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &fields); err != nil || fields == nil {
		return decodedPrivilegedExecSubmit{}, "Privileged execution payload is malformed"
	}
	defer func() {
		for _, v := range fields {
			clear(v)
			runtime.KeepAlive(v)
		}
	}()
	for key := range fields {
		switch key {
		case "expected_version", "confirm_digest", "password":
		default:
			return decodedPrivilegedExecSubmit{}, "Privileged execution payload contains an unknown field"
		}
	}
	var out decodedPrivilegedExecSubmit
	if rawVer, ok := fields["expected_version"]; !ok || json.Unmarshal(rawVer, &out.ExpectedVersion) != nil {
		return decodedPrivilegedExecSubmit{}, "Privileged execution payload is malformed"
	}
	if rawDigest, ok := fields["confirm_digest"]; !ok || json.Unmarshal(rawDigest, &out.ConfirmDigest) != nil {
		return decodedPrivilegedExecSubmit{}, "Privileged execution payload is malformed"
	}
	if rawPw, ok := fields["password"]; ok && !bytes.Equal(bytes.TrimSpace(rawPw), []byte("null")) {
		decoded, decErr := decodeJSONStringBytes(rawPw)
		if decErr != nil {
			clear(decoded)
			return decodedPrivilegedExecSubmit{}, "Password must be a valid string"
		}
		if len(decoded) == 0 ||
			len(decoded) > privilegedExecMaxPasswordBytes ||
			len(bytes.TrimSpace(decoded)) == 0 ||
			bytes.IndexByte(decoded, 0) >= 0 ||
			bytes.IndexByte(decoded, '\n') >= 0 ||
			bytes.IndexByte(decoded, '\r') >= 0 {
			clear(decoded)
			return decodedPrivilegedExecSubmit{}, "Administrator password is invalid"
		}
		out.PasswordBytes = decoded
		out.HasPassword = true
	}
	return out, ""
}

func (a *App) writePrivilegedExecBeginError(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	switch {
	case errors.Is(err, typedcard.ErrPrivilegedDigestMismatch):
		a.writeError(c, http.StatusConflict, string(httpapi.PrivilegedExecErrorCommandDigestMismatch), "Command digest does not match the frozen command")
	case errors.Is(err, typedcard.ErrPrivilegedExpired):
		a.writeError(c, http.StatusGone, string(httpapi.PrivilegedExecErrorCardExpired), "Privileged execution card has expired")
	case errors.Is(err, typedcard.ErrNotFound):
		a.writeError(c, http.StatusNotFound, "NOT_FOUND", "Privileged execution card was not found")
	case errors.Is(err, typedcard.ErrForbidden):
		a.writeError(c, http.StatusForbidden, "FORBIDDEN", "Only the target Computer's owner may authorize this command")
	case errors.Is(err, typedcard.ErrConflict):
		a.writeError(c, http.StatusConflict, "CONFLICT", "Privileged execution card state conflicts with the request")
	case errors.Is(err, typedcard.ErrInvalid):
		a.writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Privileged execution request is invalid")
	default:
		a.internalError(c, "begin privileged exec decision", err)
	}
	return true
}

func (a *App) writePrivilegedExecExpired(c *gin.Context, fin typedcard.PrivilegedExecFinishResult, includeAttempts bool) {
	details := make([]httpapi.ErrorDetail, 0, 3)
	if includeAttempts {
		details = append(details,
			httpapi.ErrorDetail{Field: "attempts_used", Reason: strconv.Itoa(fin.AttemptsUsed)},
			httpapi.ErrorDetail{Field: "max_attempts", Reason: strconv.Itoa(fin.MaxAttempts)},
		)
	}
	details = append(details, httpapi.ErrorDetail{Field: "version", Reason: strconv.FormatInt(fin.Version, 10)})
	a.writeErrorWithDetails(c, http.StatusGone, string(httpapi.PrivilegedExecErrorCardExpired), "Privileged execution card has expired", details)
}

func (a *App) settlePrivilegedExecBridgeResult(
	detachedCtx context.Context,
	c *gin.Context,
	claim typedcard.PrivilegedExecClaim,
	bridgeRes privilegedExecBridgeResult,
) {
	settleCtx, cancelSettle := context.WithTimeout(detachedCtx, 15*time.Second)
	defer cancelSettle()

	if bridgeRes.PostWriteUncertain {
		fin, finErr := a.typedCards.FinishPrivilegedExecExecution(settleCtx, claim, typedcard.PrivilegedExecExecutionOutcome{
			Kind: "exec_unknown",
		})
		if finErr != nil {
			a.internalError(c, "settle privileged exec unknown outcome", finErr)
			return
		}
		c.Data(fin.Status, "application/json; charset=utf-8", fin.Body)
		return
	}

	if bridgeRes.Resp == nil {
		// Explicit daemon-side command policy rejections (e.g. runtime-configured
		// StateDirectory/TakeoverPath blocks) are permanent for this frozen card:
		// settle terminally as exec_failed instead of rolling back with 503.
		if bridgeRes.HTTPStatus == http.StatusBadRequest && bridgeRes.BridgeErrorCode == "INVALID_COMMAND" {
			errMsg := strings.TrimSpace(bridgeRes.BridgeErrorMessage)
			if errMsg == "" {
				errMsg = "Command rejected by local computer daemon policy"
			}
			fin, finErr := a.typedCards.FinishPrivilegedExecExecution(settleCtx, claim, typedcard.PrivilegedExecExecutionOutcome{
				Kind:         "exec_failed",
				ExitCode:     1,
				ErrorMessage: errMsg,
			})
			if finErr != nil {
				a.internalError(c, "settle privileged exec invalid command", finErr)
				return
			}
			c.Data(fin.Status, "application/json; charset=utf-8", fin.Body)
			return
		}
		fin, finErr := a.typedCards.FinishPrivilegedExecExecution(settleCtx, claim, typedcard.PrivilegedExecExecutionOutcome{
			Kind: "daemon_unavailable",
		})
		if finErr != nil {
			a.internalError(c, "rollback privileged exec on daemon unavailable", finErr)
			return
		}
		if fin.ExpiredDuringExec {
			a.writePrivilegedExecExpired(c, fin, false)
			return
		}
		versionDetail := []httpapi.ErrorDetail{{Field: "version", Reason: strconv.FormatInt(fin.Version, 10)}}
		if bridgeRes.HTTPStatus == http.StatusConflict {
			if bridgeRes.BridgeErrorCode == string(httpapi.PrivilegedExecErrorComputerMismatch) {
				a.writeErrorWithDetails(c, http.StatusConflict, string(httpapi.PrivilegedExecErrorComputerMismatch), "Target computer does not match the paired local daemon", versionDetail)
				return
			}
			a.writeErrorWithDetails(c, http.StatusConflict, string(httpapi.PrivilegedExecErrorCommandDigestMismatch), "Command digest does not match the frozen command", versionDetail)
			return
		}
		a.writeErrorWithDetails(c, http.StatusServiceUnavailable, string(httpapi.PrivilegedExecErrorLocalDaemonUnavailable), "Target computer daemon is temporarily unavailable", versionDetail)
		return
	}

	switch bridgeRes.Resp.Outcome {
	case "unsupported_platform":
		fin, finErr := a.typedCards.FinishPrivilegedExecExecution(settleCtx, claim, typedcard.PrivilegedExecExecutionOutcome{
			Kind: "daemon_unavailable",
		})
		if finErr != nil {
			a.internalError(c, "rollback privileged exec on unsupported platform", finErr)
			return
		}
		if fin.ExpiredDuringExec {
			a.writePrivilegedExecExpired(c, fin, false)
			return
		}
		a.writeErrorWithDetails(c, http.StatusServiceUnavailable, string(httpapi.PrivilegedExecErrorLocalDaemonRequired), "Privileged execution requires a supported macOS or Linux local computer daemon", []httpapi.ErrorDetail{
			{Field: "version", Reason: strconv.FormatInt(fin.Version, 10)},
		})
		return

	case "auth_failed":
		fin, finErr := a.typedCards.FinishPrivilegedExecExecution(settleCtx, claim, typedcard.PrivilegedExecExecutionOutcome{
			Kind: "auth_failed",
		})
		if finErr != nil {
			a.internalError(c, "record privileged exec auth failure", finErr)
			return
		}
		if fin.ExpiredDuringExec {
			a.writePrivilegedExecExpired(c, fin, true)
			return
		}
		if fin.AuthLimitReached {
			a.writeErrorWithDetails(c, http.StatusConflict, string(httpapi.PrivilegedExecErrorAuthFailedLimit), "Maximum administrator password attempts reached; authorization locked", []httpapi.ErrorDetail{
				{Field: "attempts_used", Reason: strconv.Itoa(fin.AttemptsUsed)},
				{Field: "max_attempts", Reason: strconv.Itoa(fin.MaxAttempts)},
				{Field: "version", Reason: strconv.FormatInt(fin.Version, 10)},
			})
			return
		}
		// Use HTTP 403 (never 401) for a wrong OS administrator password so
		// HTTP 401 stays strictly reserved for TeamHub session expiration.
		a.writeErrorWithDetails(c, http.StatusForbidden, string(httpapi.PrivilegedExecErrorInvalidPassword), "Incorrect administrator password", []httpapi.ErrorDetail{
			{Field: "attempts_used", Reason: strconv.Itoa(fin.AttemptsUsed)},
			{Field: "attempts_remaining", Reason: strconv.Itoa(fin.AttemptsRemaining)},
			{Field: "max_attempts", Reason: strconv.Itoa(fin.MaxAttempts)},
			{Field: "version", Reason: strconv.FormatInt(fin.Version, 10)},
		})
		return

	default:
		fin, finErr := a.typedCards.FinishPrivilegedExecExecution(settleCtx, claim, typedcard.PrivilegedExecExecutionOutcome{
			Kind:          bridgeRes.Resp.Outcome,
			ExitCode:      bridgeRes.Resp.ExitCode,
			DurationMS:    bridgeRes.Resp.DurationMS,
			Output:        bridgeRes.Resp.Output,
			OutputPreview: bridgeRes.Resp.OutputPreview,
			ErrorMessage:  bridgeRes.Resp.ErrorMessage,
		})
		if finErr != nil {
			a.internalError(c, "settle privileged exec decision", finErr)
			return
		}
		c.Data(fin.Status, "application/json; charset=utf-8", fin.Body)
	}
}

func callPrivilegedExecBridge(
	ctx context.Context,
	cfg config.MobileConfig,
	claim typedcard.PrivilegedExecClaim,
	passwordBytes []byte,
) privilegedExecBridgeResult {
	if len(cfg.BrowserTakeoverSecret) < 32 || !privateTakeoverSocket(cfg.BrowserTakeoverSocket) {
		return privilegedExecBridgeResult{HTTPStatus: http.StatusServiceUnavailable}
	}
	basePayload, err := json.Marshal(struct {
		DecisionID         string   `json:"decision_id"`
		ComputerID         string   `json:"computer_id"`
		Argv               []string `json:"argv"`
		Cwd                string   `json:"cwd"`
		CommandDigest      string   `json:"command_digest"`
		RequiresPassword   bool     `json:"requires_password"`
		ExecTimeoutSeconds int      `json:"exec_timeout_seconds"`
	}{
		DecisionID:         claim.DecisionID,
		ComputerID:         claim.ComputerID,
		Argv:               claim.Argv,
		Cwd:                claim.Cwd,
		CommandDigest:      claim.CommandDigest,
		RequiresPassword:   claim.RequiresPassword,
		ExecTimeoutSeconds: claim.ExecTimeoutSeconds,
	})
	if err != nil || len(basePayload) < 2 || basePayload[len(basePayload)-1] != '}' {
		return privilegedExecBridgeResult{HTTPStatus: http.StatusServiceUnavailable}
	}

	var payloadBuf bytes.Buffer
	if claim.RequiresPassword && len(passwordBytes) > 0 {
		b64 := make([]byte, base64.StdEncoding.EncodedLen(len(passwordBytes)))
		base64.StdEncoding.Encode(b64, passwordBytes)
		payloadBuf.Grow(len(basePayload) + len(b64) + 24)
		payloadBuf.Write(basePayload[:len(basePayload)-1])
		payloadBuf.WriteString(`,"password_b64":"`)
		payloadBuf.Write(b64)
		payloadBuf.WriteString(`"}`)
		clear(b64)
		runtime.KeepAlive(b64)
	} else {
		payloadBuf.Write(basePayload)
	}
	payloadBytes := payloadBuf.Bytes()
	defer func() {
		clear(payloadBytes)
		runtime.KeepAlive(payloadBytes)
	}()

	timeout := time.Duration(claim.ExecTimeoutSeconds+15) * time.Second
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	request, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://computer.invalid/privileged-exec", bytes.NewReader(payloadBytes))
	if err != nil {
		return privilegedExecBridgeResult{HTTPStatus: http.StatusServiceUnavailable}
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+cfg.BrowserTakeoverSecret)

	// Track whether the socket connection actually succeeded before any error:
	// pre-connect dial failures are safe to roll back to pending, while
	// post-write transport/timeout failures must settle as unknown so a
	// side-effecting root command is never replayed.
	var dialed atomic.Bool
	transport := http.Transport{
		DisableKeepAlives:  true,
		DisableCompression: true,
		DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
			conn, dialErr := dialTakeoverBridge(dialCtx, cfg.BrowserTakeoverSocket)
			if dialErr == nil {
				dialed.Store(true)
			}
			return conn, dialErr
		},
	}
	response, err := transport.RoundTrip(request)
	clear(payloadBytes)
	runtime.KeepAlive(payloadBytes)
	if err != nil {
		return privilegedExecBridgeResult{
			HTTPStatus:         http.StatusServiceUnavailable,
			PostWriteUncertain: dialed.Load(),
		}
	}
	defer response.Body.Close()

	raw, readErr := io.ReadAll(io.LimitReader(response.Body, privilegedExecMaxBridgeRespBytes+1))
	if response.StatusCode != http.StatusOK {
		var bridgeErr takeoverBridgeError
		if readErr == nil && len(raw) > 0 && len(raw) <= privilegedExecMaxBridgeRespBytes {
			_ = json.Unmarshal(raw, &bridgeErr)
		}
		// Explicit 4xx rejections happen before child execution starts.
		if response.StatusCode >= 400 && response.StatusCode < 500 {
			return privilegedExecBridgeResult{
				HTTPStatus:         response.StatusCode,
				BridgeErrorCode:    strings.TrimSpace(bridgeErr.Code),
				BridgeErrorMessage: strings.TrimSpace(bridgeErr.Message),
			}
		}
		return privilegedExecBridgeResult{
			HTTPStatus:         response.StatusCode,
			PostWriteUncertain: true,
		}
	}
	if readErr != nil || len(raw) == 0 || len(raw) > privilegedExecMaxBridgeRespBytes {
		return privilegedExecBridgeResult{
			HTTPStatus:         http.StatusServiceUnavailable,
			PostWriteUncertain: true,
		}
	}
	var parsed localPrivilegedExecBridgeResponse
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Outcome == "" {
		return privilegedExecBridgeResult{
			HTTPStatus:         http.StatusServiceUnavailable,
			PostWriteUncertain: true,
		}
	}
	return privilegedExecBridgeResult{
		Resp:       &parsed,
		HTTPStatus: http.StatusOK,
	}
}

// decodeJSONStringBytes decodes an RFC 8259 JSON string token directly into a
// mutable []byte slice without allocating an immutable Go string.
func decodeJSONStringBytes(raw json.RawMessage) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
		return nil, errors.New("not a JSON string")
	}
	src := trimmed[1 : len(trimmed)-1]
	out := make([]byte, 0, len(src))
	var runeBuf [utf8.UTFMax]byte
	for i := 0; i < len(src); i++ {
		b := src[i]
		if b < 0x20 {
			clear(out)
			return nil, errors.New("unescaped control character in JSON string")
		}
		if b != '\\' {
			out = append(out, b)
			continue
		}
		i++
		if i >= len(src) {
			clear(out)
			return nil, errors.New("truncated JSON escape")
		}
		switch src[i] {
		case '"', '\\', '/':
			out = append(out, src[i])
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			if i+4 >= len(src) {
				clear(out)
				return nil, errors.New("truncated unicode escape")
			}
			r1, ok := parseHex4(src[i+1 : i+5])
			if !ok {
				clear(out)
				return nil, errors.New("invalid unicode escape")
			}
			i += 4
			r := rune(r1)
			if r1 >= 0xD800 && r1 <= 0xDBFF {
				if i+6 < len(src) && src[i+1] == '\\' && src[i+2] == 'u' {
					if r2, ok2 := parseHex4(src[i+3 : i+7]); ok2 && r2 >= 0xDC00 && r2 <= 0xDFFF {
						r = utf16.DecodeRune(r, rune(r2))
						i += 6
					} else {
						r = utf8.RuneError
					}
				} else {
					r = utf8.RuneError
				}
			} else if r1 >= 0xDC00 && r1 <= 0xDFFF {
				r = utf8.RuneError
			}
			n := utf8.EncodeRune(runeBuf[:], r)
			out = append(out, runeBuf[:n]...)
		default:
			clear(out)
			return nil, errors.New("invalid JSON escape sequence")
		}
	}
	clear(runeBuf[:])
	return out, nil
}

func parseHex4(b []byte) (uint16, bool) {
	if len(b) != 4 {
		return 0, false
	}
	var v uint16
	for _, c := range b {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= uint16(c - '0')
		case c >= 'a' && c <= 'f':
			v |= uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v |= uint16(c-'A') + 10
		default:
			return 0, false
		}
	}
	return v, true
}
