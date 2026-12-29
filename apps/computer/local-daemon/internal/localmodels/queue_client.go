package localmodels

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxQueueJSONBodyBytes matches simplex-localmodels http_api.py MAX_JSON_BODY (16 MiB).
	MaxQueueJSONBodyBytes = 16 << 20

	// DefaultQueueDataConcurrency leaves headroom below WS3's 64-request server gate
	// so control-plane cancel/status/drain requests are not starved by long streams.
	DefaultQueueDataConcurrency = 48

	// DefaultQueueControlTimeout bounds fast control-plane HTTP calls (healthz, status,
	// get, cancel, drain) independently of long-running invoke/stream calls.
	DefaultQueueControlTimeout = 10 * time.Second

	// DefaultQueuePollInterval is the default polling cadence for WaitTerminal.
	DefaultQueuePollInterval = 50 * time.Millisecond

	// QueueDrainModeDeferUntilIdle is the normative Kit hot-upgrade drain mode.
	QueueDrainModeDeferUntilIdle = "defer_until_idle"
)

// QueueTier matches the 4 normative scheduling tiers in simplex-localmodels.
type QueueTier string

const (
	QueueTierRealtime    QueueTier = "realtime"
	QueueTierInteractive QueueTier = "interactive"
	QueueTierStandard    QueueTier = "standard"
	QueueTierBackground  QueueTier = "background"
)

// QueueTerminalStatus matches the 4 normative terminal states in simplex-localmodels.
type QueueTerminalStatus string

const (
	QueueStatusSucceeded QueueTerminalStatus = "succeeded"
	QueueStatusFailed    QueueTerminalStatus = "failed"
	QueueStatusCanceled  QueueTerminalStatus = "canceled"
	QueueStatusUnknown   QueueTerminalStatus = "unknown"
)

var (
	queueIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,128}$`)

	// ErrQueueNonLoopback indicates a non-loopback endpoint URL was rejected fail-closed.
	ErrQueueNonLoopback = errors.New("unified model queue URL must be direct loopback HTTP")
	// ErrQueueAdminKeyMissing indicates an admin-only operation was invoked without AdminKey.
	ErrQueueAdminKeyMissing = errors.New("unified model queue admin credential is not configured")
	// ErrQueueUnexpectedEOF indicates an SSE stream closed without a properly terminated [DONE] event.
	ErrQueueUnexpectedEOF = errors.New("unified model queue stream ended before [DONE]")
	// ErrQueueStopUnconfirmed indicates the queue reported terminal status "unknown",
	// meaning physical engine stop could not be confirmed (the attempt may be quarantined).
	ErrQueueStopUnconfirmed = errors.New("unified model queue reported unknown terminal state; physical engine stop is unconfirmed")
	// ErrQueueNotQuiescing indicates DrainStatus observed a non-QUIESCING lifecycle
	// (e.g. the queue process restarted into READY/ACTIVE mid-drain).
	ErrQueueNotQuiescing = errors.New("unified model queue is no longer quiescing")
)

// QueueError represents a structured error from the WS3 unified model queue HTTP gateway.
type QueueError struct {
	HTTPStatus int
	Code       string
	Message    string
	Uncertain  bool
}

func (e *QueueError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != "" && e.Message != "" {
		return fmt.Sprintf("queue error (%d %s): %s", e.HTTPStatus, e.Code, e.Message)
	}
	if e.Code != "" {
		return fmt.Sprintf("queue error (%d %s)", e.HTTPStatus, e.Code)
	}
	if e.Message != "" {
		return fmt.Sprintf("queue error (%d): %s", e.HTTPStatus, e.Message)
	}
	return fmt.Sprintf("queue error (%d)", e.HTTPStatus)
}

// QueueCallOrigin identifies the trusted caller source and upstream request reference.
type QueueCallOrigin struct {
	Source     string `json:"source"`
	RequestRef string `json:"requestRef"`
}

// QueueScheduling carries the normative tier and priority (0..100, smaller = higher priority).
// Priority intentionally omits omitempty so priority 0 is always serialized on the wire.
type QueueScheduling struct {
	Tier     QueueTier `json:"tier"`
	Priority int       `json:"priority"`
}

// QueueModelCall is the exact normative 6-field ModelCall wire contract.
// Input intentionally omits omitempty so explicit JSON null or empty objects serialize cleanly.
type QueueModelCall struct {
	CallID               string          `json:"callId"`
	Model                string          `json:"model"`
	Input                json.RawMessage `json:"input"`
	Origin               QueueCallOrigin `json:"origin"`
	Scheduling           QueueScheduling `json:"scheduling"`
	BlockingParentCallID string          `json:"blockingParentCallId,omitempty"`
}

// QueueCallOptions carries transport-layer metadata kept strictly outside the 6-field ModelCall.
type QueueCallOptions struct {
	// SessionKey maps to X-Queue-Session-Key for conversation cache affinity (must not start with "__").
	SessionKey string
	// ExecutionTimeout maps to X-Queue-Execution-Timeout-Seconds (post-admission execution budget,
	// cleanly separated from caller business deadline in ctx).
	ExecutionTimeout time.Duration
}

// QueueHealthz is returned by GET /healthz.
type QueueHealthz struct {
	OK        bool   `json:"ok"`
	Lifecycle string `json:"lifecycle"`
}

// QueueStatusSnapshot is returned by GET /v1/queue/status.
type QueueStatusSnapshot struct {
	Schema              string         `json:"schema"`
	Lifecycle           string         `json:"lifecycle"`
	CanExitDrained      bool           `json:"canExitDrained"`
	QueuedCalls         int            `json:"queuedCalls"`
	RunningCalls        int            `json:"runningCalls"`
	BlockedCalls        int            `json:"blockedCalls"`
	ChargedAttempts     int            `json:"chargedAttempts"`
	QuarantinedAttempts int            `json:"quarantinedAttempts"`
	UnconsumedTickets   int            `json:"unconsumedTickets"`
	InflightTickets     int            `json:"inflightTickets"`
	CanceledTombstones  int            `json:"canceledTombstones"`
	Brake               map[string]any `json:"brake,omitempty"`
	Models              []string       `json:"models,omitempty"`
	Pools               []string       `json:"pools,omitempty"`
}

// QueueCompletion is the nested terminal completion object in CallStatusSnapshot.
type QueueCompletion struct {
	CallID string              `json:"callId"`
	Status QueueTerminalStatus `json:"status"`
	Output json.RawMessage     `json:"output,omitempty"`
	Error  string              `json:"error,omitempty"`
}

// QueueCallStatusSnapshot is returned by GET /v1/queue/calls/{callId}.
type QueueCallStatusSnapshot struct {
	CallID               string           `json:"callId"`
	Model                string           `json:"model"`
	Status               string           `json:"status"`
	Scheduling           QueueScheduling  `json:"scheduling"`
	EffectiveScheduling  QueueScheduling  `json:"effectiveScheduling"`
	QueuePosition        *int             `json:"queuePosition"`
	QueueAhead           *int             `json:"queueAhead"`
	BlockingParentCallID *string          `json:"blockingParentCallId"`
	Completion           *QueueCompletion `json:"completion,omitempty"`
	CreatedAt            float64          `json:"createdAt"`
	AdmittedAt           *float64         `json:"admittedAt"`
	FinishedAt           *float64         `json:"finishedAt"`
}

// IsTerminal reports whether the call has reached one of the 4 normative terminal states.
func (s QueueCallStatusSnapshot) IsTerminal() bool {
	switch QueueTerminalStatus(s.Status) {
	case QueueStatusSucceeded, QueueStatusFailed, QueueStatusCanceled, QueueStatusUnknown:
		return true
	default:
		return false
	}
}

// QueueInvokeResult is returned by POST /v1/queue/invoke on HTTP 200.
type QueueInvokeResult struct {
	CallID string          `json:"callId"`
	Status string          `json:"status"`
	Output json.RawMessage `json:"output"`
}

// QueueSubmitReceipt is returned by POST /v1/queue/submit on HTTP 202.
type QueueSubmitReceipt struct {
	CallID string `json:"callId"`
}

// QueueCancelReceipt is returned by POST /v1/queue/calls/{callId}/cancel on HTTP 200.
type QueueCancelReceipt struct {
	CallID   string `json:"callId"`
	Canceled bool   `json:"canceled"`
}

// QueueDispatchResult is returned by POST /v1/queue/dispatch.
type QueueDispatchResult struct {
	OK     bool            `json:"ok"`
	Output json.RawMessage `json:"output,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// QueueDrainResult is returned by POST /v1/queue/drain on HTTP 202.
type QueueDrainResult struct {
	Draining       bool `json:"draining"`
	CanExitDrained bool `json:"canExitDrained"`
}

// QueueClientConfig configures the authenticated loopback HTTP client for WS3 simplex-localmodels.
type QueueClientConfig struct {
	BaseURL         string
	ExecutionKey    string
	AdminKey        string
	HTTPClient      *http.Client
	ControlTimeout  time.Duration
	DataConcurrency int
}

// QueueClient is a security-hardened loopback HTTP thin client for the WS3 UnifiedModelQueue.
type QueueClient struct {
	baseURL        string
	executionKey   string
	adminKey       string
	client         *http.Client
	controlTimeout time.Duration
	dataGate       chan struct{}
}

// NewQueueClient validates loopback target and credentials and returns a ready QueueClient.
func NewQueueClient(cfg QueueClientConfig) (*QueueClient, error) {
	parsed, ok := parseLoopbackHTTPURL(cfg.BaseURL, true)
	if !ok {
		return nil, ErrQueueNonLoopback
	}
	baseURL := strings.TrimRight(parsed.Scheme+"://"+parsed.Host+parsed.Path, "/")
	execKey := strings.TrimSpace(cfg.ExecutionKey)
	adminKey := strings.TrimSpace(cfg.AdminKey)
	if execKey == "" && adminKey == "" {
		return nil, errors.New("at least one of ExecutionKey or AdminKey is required")
	}
	if execKey != "" && adminKey != "" && execKey == adminKey {
		return nil, errors.New("ExecutionKey and AdminKey must be distinct secrets")
	}
	controlTimeout := cfg.ControlTimeout
	if controlTimeout <= 0 {
		controlTimeout = DefaultQueueControlTimeout
	}
	dataCap := cfg.DataConcurrency
	if dataCap <= 0 {
		dataCap = DefaultQueueDataConcurrency
	}
	var transport http.RoundTripper
	if cfg.HTTPClient != nil && cfg.HTTPClient.Transport != nil {
		if tr, ok := cfg.HTTPClient.Transport.(*http.Transport); ok {
			cloned := tr.Clone()
			cloned.Proxy = nil
			transport = cloned
		} else {
			transport = cfg.HTTPClient.Transport
		}
	} else if def, ok := http.DefaultTransport.(*http.Transport); ok {
		cloned := def.Clone()
		cloned.Proxy = nil
		transport = cloned
	} else {
		transport = &http.Transport{Proxy: nil}
	}
	return &QueueClient{
		baseURL:        baseURL,
		executionKey:   execKey,
		adminKey:       adminKey,
		controlTimeout: controlTimeout,
		dataGate:       make(chan struct{}, dataCap),
		client: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// ValidateQueueModelCall enforces local validation matching WS3 contracts.py before sending.
func ValidateQueueModelCall(call QueueModelCall, allowBlockingParent bool) error {
	if !queueIDPattern.MatchString(call.CallID) {
		return fmt.Errorf("invalid callId %q: must match %s", call.CallID, queueIDPattern.String())
	}
	if strings.TrimSpace(call.Model) == "" || utf8.RuneCountInString(call.Model) > 256 {
		return errors.New("invalid model: non-empty string <= 256 chars required")
	}
	trimmedInput := bytes.TrimSpace(call.Input)
	if len(trimmedInput) == 0 || !json.Valid(trimmedInput) {
		return errors.New("invalid input: valid JSON value is required")
	}
	if strings.TrimSpace(call.Origin.Source) == "" || utf8.RuneCountInString(call.Origin.Source) > 256 {
		return errors.New("invalid origin.source: non-empty string <= 256 chars required")
	}
	if strings.TrimSpace(call.Origin.RequestRef) == "" || utf8.RuneCountInString(call.Origin.RequestRef) > 256 {
		return errors.New("invalid origin.requestRef: non-empty string <= 256 chars required")
	}
	switch call.Scheduling.Tier {
	case QueueTierRealtime, QueueTierInteractive, QueueTierStandard, QueueTierBackground:
	default:
		return fmt.Errorf("invalid scheduling.tier %q", call.Scheduling.Tier)
	}
	if call.Scheduling.Priority < 0 || call.Scheduling.Priority > 100 {
		return fmt.Errorf("invalid scheduling.priority %d: must be in 0..100", call.Scheduling.Priority)
	}
	if call.BlockingParentCallID != "" {
		if !allowBlockingParent {
			return errors.New("blockingParentCallId is forbidden for submit")
		}
		if !queueIDPattern.MatchString(call.BlockingParentCallID) {
			return fmt.Errorf("invalid blockingParentCallId %q", call.BlockingParentCallID)
		}
		if call.BlockingParentCallID == call.CallID {
			return errors.New("call cannot block on itself")
		}
	}
	return nil
}

func validateQueueCallOptions(opts QueueCallOptions) error {
	if sk := strings.TrimSpace(opts.SessionKey); sk != "" && strings.HasPrefix(sk, "__") {
		return errors.New("sessionKey cannot use reserved '__' prefix")
	}
	if opts.ExecutionTimeout < 0 {
		return errors.New("executionTimeout must be non-negative")
	}
	return nil
}

// Healthz checks GET /healthz (unauthenticated).
func (c *QueueClient) Healthz(ctx context.Context) (QueueHealthz, error) {
	reqCtx, cancel := c.withControlTimeout(ctx)
	defer cancel()
	var out QueueHealthz
	if err := c.doJSON(reqCtx, http.MethodGet, "/healthz", "", "", nil, nil, &out); err != nil {
		return QueueHealthz{}, err
	}
	return out, nil
}

// Status fetches GET /v1/queue/status using ExecutionKey (falling back to AdminKey).
func (c *QueueClient) Status(ctx context.Context) (QueueStatusSnapshot, error) {
	reqCtx, cancel := c.withControlTimeout(ctx)
	defer cancel()
	token := c.execOrAdminToken()
	var out QueueStatusSnapshot
	if err := c.doJSON(reqCtx, http.MethodGet, "/v1/queue/status", "", token, nil, nil, &out); err != nil {
		return QueueStatusSnapshot{}, err
	}
	return out, nil
}

// Submit enqueues an asynchronous call via POST /v1/queue/submit (HTTP 202).
func (c *QueueClient) Submit(ctx context.Context, call QueueModelCall, opts QueueCallOptions) (QueueSubmitReceipt, error) {
	if err := ValidateQueueModelCall(call, false); err != nil {
		return QueueSubmitReceipt{}, err
	}
	if err := validateQueueCallOptions(opts); err != nil {
		return QueueSubmitReceipt{}, err
	}
	reqCtx, cancel := c.withControlTimeout(ctx)
	defer cancel()
	var out QueueSubmitReceipt
	if err := c.doJSON(reqCtx, http.MethodPost, "/v1/queue/submit", "", c.execOrAdminToken(), queueHeaders(opts, ""), call, &out); err != nil {
		return QueueSubmitReceipt{}, err
	}
	return out, nil
}

// Invoke synchronously executes a call via POST /v1/queue/invoke (HTTP 200).
// Caller ctx carries the business deadline (including queue wait); opts.ExecutionTimeout
// carries the separate post-admission execution budget.
func (c *QueueClient) Invoke(ctx context.Context, call QueueModelCall, opts QueueCallOptions) (QueueInvokeResult, error) {
	if err := ValidateQueueModelCall(call, true); err != nil {
		return QueueInvokeResult{}, err
	}
	if err := validateQueueCallOptions(opts); err != nil {
		return QueueInvokeResult{}, err
	}
	release, err := c.acquireDataSlot(ctx)
	if err != nil {
		return QueueInvokeResult{}, err
	}
	defer release()
	var out QueueInvokeResult
	if err := c.doJSON(ctx, http.MethodPost, "/v1/queue/invoke", "", c.execOrAdminToken(), queueHeaders(opts, ""), call, &out); err != nil {
		return QueueInvokeResult{}, err
	}
	return out, nil
}

// Stream executes a streaming call via POST /v1/queue/stream and delivers each JSON
// SSE data payload to onChunk until the normative "data: [DONE]" sentinel arrives.
// Unexpected EOF before [DONE] always returns ErrQueueUnexpectedEOF (never silent success).
func (c *QueueClient) Stream(
	ctx context.Context,
	call QueueModelCall,
	opts QueueCallOptions,
	onChunk func(json.RawMessage) error,
) error {
	if err := ValidateQueueModelCall(call, true); err != nil {
		return err
	}
	if err := validateQueueCallOptions(opts); err != nil {
		return err
	}
	release, err := c.acquireDataSlot(ctx)
	if err != nil {
		return err
	}
	defer release()

	bodyBytes, err := marshalBoundedJSON(call)
	if err != nil {
		return err
	}
	req, err := c.newRequest(ctx, http.MethodPost, "/v1/queue/stream", "", c.execOrAdminToken(), queueHeaders(opts, ""), bodyBytes)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, readErr := readBoundedQueueBody(resp.Body)
		if readErr != nil {
			return readErr
		}
		return decodeQueueError(resp.StatusCode, raw)
	}
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if !strings.HasPrefix(ct, "text/event-stream") {
		return fmt.Errorf("unexpected stream Content-Type %q", ct)
	}
	return consumeQueueSSE(resp.Body, onChunk)
}

// Get fetches GET /v1/queue/calls/{callId} with single-segment path escaping so
// embedded '/' in call IDs is preserved verbatim.
func (c *QueueClient) Get(ctx context.Context, callID string) (QueueCallStatusSnapshot, error) {
	if !queueIDPattern.MatchString(callID) {
		return QueueCallStatusSnapshot{}, fmt.Errorf("invalid callId %q", callID)
	}
	reqCtx, cancel := c.withControlTimeout(ctx)
	defer cancel()
	path := "/v1/queue/calls/" + callID
	rawPath := "/v1/queue/calls/" + url.PathEscape(callID)
	var out QueueCallStatusSnapshot
	if err := c.doJSON(reqCtx, http.MethodGet, path, rawPath, c.execOrAdminToken(), nil, nil, &out); err != nil {
		return QueueCallStatusSnapshot{}, err
	}
	return out, nil
}

// Cancel requests cancellation via POST /v1/queue/calls/{callId}/cancel.
// Note: Canceled=true acknowledges cancellation acceptance (or tombstone creation), NOT
// necessarily physical engine stop for an in-flight call. Use WaitTerminal/CancelAndWait
// to confirm terminal engine stop before releasing ownership.
func (c *QueueClient) Cancel(ctx context.Context, callID string) (QueueCancelReceipt, error) {
	if !queueIDPattern.MatchString(callID) {
		return QueueCancelReceipt{}, fmt.Errorf("invalid callId %q", callID)
	}
	reqCtx, cancel := c.withControlTimeout(ctx)
	defer cancel()
	path := "/v1/queue/calls/" + callID + "/cancel"
	rawPath := "/v1/queue/calls/" + url.PathEscape(callID) + "/cancel"
	var out QueueCancelReceipt
	if err := c.doJSON(reqCtx, http.MethodPost, path, rawPath, c.execOrAdminToken(), nil, struct{}{}, &out); err != nil {
		return QueueCancelReceipt{}, err
	}
	return out, nil
}

// WaitTerminal polls Get until callID reaches one of the 4 terminal states or ctx expires.
// Note: when the terminal status is "unknown", WaitTerminal returns (snap, ErrQueueStopUnconfirmed)
// so callers requiring physical stop confirmation never mistake an uncertain/quarantined outcome
// for a clean engine stop.
func (c *QueueClient) WaitTerminal(ctx context.Context, callID string, pollInterval time.Duration) (QueueCallStatusSnapshot, error) {
	if pollInterval <= 0 {
		pollInterval = DefaultQueuePollInterval
	}
	for {
		snap, err := c.Get(ctx, callID)
		if err != nil {
			return QueueCallStatusSnapshot{}, err
		}
		if snap.IsTerminal() {
			if QueueTerminalStatus(snap.Status) == QueueStatusUnknown {
				return snap, ErrQueueStopUnconfirmed
			}
			return snap, nil
		}
		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return snap, ctx.Err()
		case <-timer.C:
		}
	}
}

// CancelAndWait issues Cancel using cleanupCtx and polls Get until the scheduler reports
// an authoritative terminal state. Callers must pass a non-canceled bounded cleanupCtx
// rather than an already-canceled business context.
// Preserves 404 (unknown call ID) as an error and returns ErrQueueStopUnconfirmed if the
// scheduler settles as "unknown" (quarantined attempt / unconfirmed physical stop).
func (c *QueueClient) CancelAndWait(cleanupCtx context.Context, callID string, pollInterval time.Duration) (QueueCallStatusSnapshot, error) {
	if _, err := c.Cancel(cleanupCtx, callID); err != nil {
		return QueueCallStatusSnapshot{}, err
	}
	return c.WaitTerminal(cleanupCtx, callID, pollInterval)
}

// DispatchWithTicket atomically verifies/consumes a single-use X-Queue-Ticket and executes
// via POST /v1/queue/dispatch.
func (c *QueueClient) DispatchWithTicket(
	ctx context.Context,
	ticketID string,
	call QueueModelCall,
	opts QueueCallOptions,
) (QueueDispatchResult, error) {
	if strings.TrimSpace(ticketID) == "" {
		return QueueDispatchResult{}, errors.New("ticketID is required")
	}
	if err := ValidateQueueModelCall(call, true); err != nil {
		return QueueDispatchResult{}, err
	}
	if err := validateQueueCallOptions(opts); err != nil {
		return QueueDispatchResult{}, err
	}
	release, err := c.acquireDataSlot(ctx)
	if err != nil {
		return QueueDispatchResult{}, err
	}
	defer release()

	bodyBytes, err := marshalBoundedJSON(call)
	if err != nil {
		return QueueDispatchResult{}, err
	}
	req, err := c.newRequest(ctx, http.MethodPost, "/v1/queue/dispatch", "", c.execOrAdminToken(), queueHeaders(opts, ticketID), bodyBytes)
	if err != nil {
		return QueueDispatchResult{}, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return QueueDispatchResult{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := readBoundedQueueBody(resp.Body)
	if err != nil {
		return QueueDispatchResult{}, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var out QueueDispatchResult
		if err := json.Unmarshal(raw, &out); err != nil {
			return QueueDispatchResult{}, fmt.Errorf("decode dispatch response: %w", err)
		}
		return out, nil
	}
	// /v1/queue/dispatch returns either {"error":{"code","message"}} (validation/ticket error)
	// or {"ok":false,"output":...,"error":"..."} (adapter execution error).
	var flat struct {
		OK     *bool           `json:"ok"`
		Output json.RawMessage `json:"output"`
		Error  *string         `json:"error"`
	}
	if json.Unmarshal(raw, &flat) == nil && flat.OK != nil {
		msg := ""
		if flat.Error != nil {
			msg = strings.TrimSpace(*flat.Error)
		}
		return QueueDispatchResult{OK: *flat.OK, Output: flat.Output, Error: msg}, &QueueError{
			HTTPStatus: resp.StatusCode,
			Code:       "dispatch_failed",
			Message:    msg,
		}
	}
	return QueueDispatchResult{}, decodeQueueError(resp.StatusCode, raw)
}

// Drain initiates queue draining via POST /v1/queue/drain (AdminKey strictly required).
func (c *QueueClient) Drain(ctx context.Context, mode string) (QueueDrainResult, error) {
	if c.adminKey == "" {
		return QueueDrainResult{}, ErrQueueAdminKeyMissing
	}
	if strings.TrimSpace(mode) == "" {
		mode = QueueDrainModeDeferUntilIdle
	}
	reqCtx, cancel := c.withControlTimeout(ctx)
	defer cancel()
	var out QueueDrainResult
	payload := struct {
		Mode string `json:"mode"`
	}{Mode: mode}
	if err := c.doJSON(reqCtx, http.MethodPost, "/v1/queue/drain", "", c.adminKey, nil, payload, &out); err != nil {
		return QueueDrainResult{}, err
	}
	return out, nil
}

func (c *QueueClient) execOrAdminToken() string {
	if c.executionKey != "" {
		return c.executionKey
	}
	return c.adminKey
}

func (c *QueueClient) withControlTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	// Always bound control RPCs to min(ctx deadline, now + c.controlTimeout)
	// so a long business deadline cannot stall control-plane requests.
	return context.WithTimeout(ctx, c.controlTimeout)
}

func (c *QueueClient) acquireDataSlot(ctx context.Context) (func(), error) {
	select {
	case c.dataGate <- struct{}{}:
		return func() { <-c.dataGate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func queueHeaders(opts QueueCallOptions, ticketID string) map[string]string {
	headers := make(map[string]string, 3)
	if sk := strings.TrimSpace(opts.SessionKey); sk != "" {
		headers["X-Queue-Session-Key"] = sk
	}
	if opts.ExecutionTimeout > 0 {
		secs := opts.ExecutionTimeout.Seconds()
		if !math.IsNaN(secs) && !math.IsInf(secs, 0) && secs > 0 {
			headers["X-Queue-Execution-Timeout-Seconds"] = strconv.FormatFloat(secs, 'f', -1, 64)
		}
	}
	if t := strings.TrimSpace(ticketID); t != "" {
		headers["X-Queue-Ticket"] = t
	}
	return headers
}

func marshalBoundedJSON(payload any) ([]byte, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if len(encoded) > MaxQueueJSONBodyBytes {
		return nil, fmt.Errorf("queue request payload (%d bytes) exceeds %d byte limit", len(encoded), MaxQueueJSONBodyBytes)
	}
	return encoded, nil
}

func (c *QueueClient) newRequest(
	ctx context.Context,
	method string,
	path string,
	rawPath string,
	token string,
	headers map[string]string,
	bodyBytes []byte,
) (*http.Request, error) {
	target := c.baseURL + path
	var bodyReader io.Reader
	if bodyBytes != nil {
		bodyReader = bytes.NewReader(bodyBytes)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bodyReader)
	if err != nil {
		return nil, err
	}
	if rawPath != "" {
		// Preserve single-segment escaping (for call IDs containing '/') on the wire.
		parsedBase, parseErr := url.Parse(c.baseURL)
		if parseErr != nil {
			return nil, parseErr
		}
		basePath := strings.TrimRight(parsedBase.Path, "/")
		req.URL.Path = basePath + path
		req.URL.RawPath = basePath + rawPath
	}
	if bodyBytes != nil {
		// Python BaseHTTPRequestHandler requires explicit Content-Length (no chunked POST).
		req.ContentLength = int64(len(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req, nil
}

func (c *QueueClient) doJSON(
	ctx context.Context,
	method string,
	path string,
	rawPath string,
	token string,
	headers map[string]string,
	payload any,
	dest any,
) error {
	var bodyBytes []byte
	if payload != nil {
		var err error
		bodyBytes, err = marshalBoundedJSON(payload)
		if err != nil {
			return err
		}
	}
	req, err := c.newRequest(ctx, method, path, rawPath, token, headers, bodyBytes)
	if err != nil {
		return err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := readBoundedQueueBody(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeQueueError(resp.StatusCode, raw)
	}
	if dest != nil {
		if err := json.Unmarshal(raw, dest); err != nil {
			return fmt.Errorf("decode queue JSON response: %w", err)
		}
	}
	return nil
}

func readBoundedQueueBody(r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxQueueJSONBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxQueueJSONBodyBytes {
		return nil, fmt.Errorf("queue response exceeded %d byte limit", MaxQueueJSONBodyBytes)
	}
	return raw, nil
}

func decodeQueueError(status int, raw []byte) error {
	var env struct {
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Error != nil {
		code := strings.TrimSpace(env.Error.Code)
		msg := strings.TrimSpace(env.Error.Message)
		return &QueueError{
			HTTPStatus: status,
			Code:       code,
			Message:    msg,
			Uncertain:  code == string(QueueStatusUnknown),
		}
	}
	return &QueueError{
		HTTPStatus: status,
		Message:    strings.TrimSpace(string(raw)),
	}
}

// readBoundedSSELine reads a single '\n'-terminated line from br without allowing
// unbounded allocation past remainingBytes.
func readBoundedSSELine(br *bufio.Reader, remainingBytes int) (line string, hasNewline bool, eof bool, err error) {
	var buf []byte
	for {
		frag, sliceErr := br.ReadSlice('\n')
		if len(buf)+len(frag) > remainingBytes {
			return "", false, false, fmt.Errorf("SSE event exceeded %d byte limit", MaxQueueJSONBodyBytes)
		}
		buf = append(buf, frag...)
		if sliceErr == nil {
			return string(buf), true, false, nil
		}
		if errors.Is(sliceErr, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(sliceErr, io.EOF) {
			return string(buf), false, true, nil
		}
		return "", false, false, sliceErr
	}
}

// consumeQueueSSE reads an SSE response body with strictly bounded per-event memory
// (supporting events up to MaxQueueJSONBodyBytes, CRLF line endings, and fragmented reads).
// Requires an explicit blank-line terminated "data: [DONE]" frame; unexpected EOF or
// unterminated frames always return ErrQueueUnexpectedEOF.
func consumeQueueSSE(r io.Reader, onChunk func(json.RawMessage) error) error {
	br := bufio.NewReaderSize(r, 32<<10)
	var eventType string
	var dataLines []string
	var eventBytes int

	dispatchEvent := func() (done bool, err error) {
		if len(dataLines) == 0 && eventType == "" {
			return false, nil
		}
		payload := strings.Join(dataLines, "\n")
		curType := eventType
		eventType = ""
		dataLines = dataLines[:0]
		eventBytes = 0

		if curType == "error" {
			var errObj struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if json.Unmarshal([]byte(payload), &errObj) == nil && (errObj.Code != "" || errObj.Message != "") {
				return false, &QueueError{
					HTTPStatus: http.StatusOK,
					Code:       strings.TrimSpace(errObj.Code),
					Message:    strings.TrimSpace(errObj.Message),
					Uncertain:  strings.TrimSpace(errObj.Code) == string(QueueStatusUnknown),
				}
			}
			return false, &QueueError{HTTPStatus: http.StatusOK, Code: "stream_error", Message: payload}
		}
		if payload == "[DONE]" {
			return true, nil
		}
		raw := json.RawMessage(payload)
		if !json.Valid(raw) {
			return false, fmt.Errorf("malformed SSE JSON chunk: %q", payload)
		}
		if onChunk != nil {
			if cbErr := onChunk(raw); cbErr != nil {
				return false, cbErr
			}
		}
		return false, nil
	}

	for {
		remaining := MaxQueueJSONBodyBytes - eventBytes
		if remaining <= 0 {
			return fmt.Errorf("SSE event exceeded %d byte limit", MaxQueueJSONBodyBytes)
		}
		rawLine, hasNewline, eof, err := readBoundedSSELine(br, remaining)
		if err != nil {
			return err
		}
		if eof {
			// An unterminated frame at EOF (including unterminated "data: [DONE]")
			// is never treated as a clean stream completion.
			return ErrQueueUnexpectedEOF
		}
		if hasNewline {
			line := strings.TrimRight(rawLine, "\r\n")
			if line == "" {
				done, dispErr := dispatchEvent()
				if dispErr != nil {
					return dispErr
				}
				if done {
					return nil
				}
				eventBytes = 0
				continue
			}
			eventBytes += len(rawLine)
			if strings.HasPrefix(line, ":") {
				// SSE comment keep-alive line; already accounted in eventBytes.
				continue
			}
			if strings.HasPrefix(line, "event:") {
				eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") {
				val := strings.TrimPrefix(line, "data:")
				if strings.HasPrefix(val, " ") {
					val = val[1:]
				}
				dataLines = append(dataLines, val)
			}
		}
	}
}

// UnifiedQueueDrainer coordinates hot-upgrade Kit swaps with a live WS3 unified model queue.
//
// Production activation prerequisites (intentionally deferred from Wave 3.3 client foundation):
//  1. Wire queue server process lifecycle ownership and restart/recovery into
//     cmd/linger-computer-daemon/main.go and localmodels_update_cli.go, constructing
//     a QueueClientDrainer with a real serving-recovery handler.
//  2. Negotiate local-queue delegation capability on the Runner control plane and
//     propagate scheduling metadata (tier/priority/blockingParentCallId) in wire contracts
//     before enabling Node's default-off isLocalQueueDelegated hook.
//  3. Wire a Runner protocol cancel:session_compact command into Daemon.cancelSessionCompactByID.
type UnifiedQueueDrainer interface {
	BeginDrain(ctx context.Context, mode string) (canExitDrained bool, err error)
	DrainStatus(ctx context.Context) (canExitDrained bool, err error)
	// RecoverAfterFailedSwap restores serving on the previous Kit if a swap aborts or fails
	// after BeginDrain placed the live queue in QUIESCING.
	RecoverAfterFailedSwap(ctx context.Context) error
}

// QueueClientDrainer adapts *QueueClient into a UnifiedQueueDrainer for KitUpdater.
// Both Client and Recover are required so a misconfigured drainer fails closed instead
// of authorizing an unsafe swap or leaving a quiesced queue stranded on failure.
type QueueClientDrainer struct {
	Client  *QueueClient
	Recover func(ctx context.Context) error
}

func (d *QueueClientDrainer) BeginDrain(ctx context.Context, mode string) (bool, error) {
	if d == nil || d.Client == nil {
		return false, errors.New("unified queue drainer client is nil")
	}
	if d.Recover == nil {
		return false, errors.New("unified queue drainer recovery handler is required")
	}
	res, err := d.Client.Drain(ctx, mode)
	if err != nil {
		return false, err
	}
	if !res.Draining {
		return false, fmt.Errorf("%w: drain response reported draining=false", ErrQueueNotQuiescing)
	}
	// Always verify authoritative QUIESCING lifecycle via /v1/queue/status before
	// reporting drain progress or completion so a DORMANT or restarted queue cannot
	// bypass the swap barrier.
	return d.DrainStatus(ctx)
}

func (d *QueueClientDrainer) DrainStatus(ctx context.Context) (bool, error) {
	if d == nil || d.Client == nil {
		return false, errors.New("unified queue drainer client is nil")
	}
	snap, err := d.Client.Status(ctx)
	if err != nil {
		return false, err
	}
	if snap.Lifecycle != "QUIESCING" {
		return false, fmt.Errorf("%w: lifecycle=%q", ErrQueueNotQuiescing, snap.Lifecycle)
	}
	return snap.CanExitDrained, nil
}

func (d *QueueClientDrainer) RecoverAfterFailedSwap(ctx context.Context) error {
	if d == nil || d.Recover == nil {
		return errors.New("unified queue drainer recovery handler is nil")
	}
	return d.Recover(ctx)
}
