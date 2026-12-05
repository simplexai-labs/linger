package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
)

// StepcodeStartError preserves structured startup failures for Provider
// classification without parsing provider prose.
type StepcodeStartError struct {
	Code string
	Err  error
}

func (e *StepcodeStartError) Error() string {
	if e == nil || e.Err == nil {
		return "Stepcode start failed"
	}
	return "Stepcode " + e.Code + ": " + e.Err.Error()
}

func (e *StepcodeStartError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *StepcodeStartError) StartFailureCode() string {
	if e == nil {
		return ""
	}
	return e.Code
}

type stepcodeRuntime struct{ profile Profile }

// StepcodeRuntime returns the native Step Agent SDK v1 Runtime adapter.
func StepcodeRuntime(profile Profile) Runtime {
	if profile.Logger == nil {
		profile.Logger = slog.Default()
	}
	return &stepcodeRuntime{profile: profile}
}

func (r *stepcodeRuntime) Start(ctx context.Context, prompt string, spec RunSpec) (*Run, error) {
	if spec.PrepareOnly {
		return nil, ErrProviderPrepareNotEligible
	}
	if spec.AssignSessionID != "" {
		return nil, errors.New("Stepcode names its own sessions")
	}
	if len(spec.ComputerArgs) > 0 || len(spec.AgentArgs) > 0 {
		return nil, errors.New("Stepcode accepts no custom launch arguments")
	}
	if spec.Dir == "" || !filepath.IsAbs(spec.Dir) {
		return nil, errors.New("Stepcode requires an absolute working directory")
	}
	if strings.TrimSpace(prompt) == "" {
		return nil, errors.New("Stepcode requires a non-empty prompt")
	}
	if spec.RuntimeHome == "" || !filepath.IsAbs(spec.RuntimeHome) {
		return nil, errors.New("Stepcode requires an absolute persistent Runtime home")
	}
	sessionDir := filepath.Join(spec.RuntimeHome, "sessions")
	agentDir := filepath.Join(spec.RuntimeHome, "agent")
	for _, dir := range []string{sessionDir, agentDir} {
		if err := protectPrivateDir(dir); err != nil {
			return nil, fmt.Errorf("protect Stepcode private state: %w", err)
		}
	}
	env := StepcodeEnvironment(r.profile.Env)
	inv := StepcodeInvocation(r.profile.Program, env)
	inv, err := stepcodePrivateInvocation(inv, spec.Dir, sessionDir, agentDir, spec.ResumeID, spec.Model, spec.Effort, spec.SystemPrompt, spec.MCPServers)
	if err != nil {
		return nil, err
	}
	if spec.PermissionReviewer != nil {
		// Stepcode's built-in permission layer runs before the SDK callback and
		// otherwise denies through its headless UI. Let those tools reach the
		// callback; Linger's structured reviewer remains the final gate.
		inv.Leading = append(inv.Leading, stepcodeReviewerToolOverrides()...)
	}
	proc, err := startStepcodeProcess(ctx, inv, spec.Dir, sessionDir)
	if err != nil {
		return nil, err
	}
	proc.logRuntimeLaunch(r.profile.Logger)
	if _, err := stepcodeInitialize(ctx, proc.conn); err != nil {
		proc.stop()
		if stepcodeStructuredAuthenticationError(err) {
			return nil, &StepcodeStartError{Code: "authentication_required", Err: withStepcodeStderr(err, proc)}
		}
		if spec.ResumeID != "" && stepcodeSessionNotFound(err) {
			return nil, &StepcodeStartError{Code: "session_not_found", Err: errors.Join(ErrSessionNotFound, withStepcodeStderr(err, proc))}
		}
		return nil, withStepcodeStderr(fmt.Errorf("Stepcode SDK handshake failed: %w", err), proc)
	}
	runCtx, cancel := budgetContext(ctx, spec.Budget)
	turn := &stepcodeTurn{
		profile: r.profile, spec: spec, proc: proc, runCtx: runCtx, cancel: cancel,
		turnID: "stepcode-turn-" + piRandomHex(12), prompt: prompt, startedAt: time.Now(),
		events: make(chan Event, 256), outcome: make(chan Outcome, 1), done: make(chan struct{}),
		queryDone: make(chan Outcome, 1), queryReady: make(chan struct{}), tools: map[string]BackgroundTool{},
		requests: newModelRequestClock(GranularityDelta), seenMessage: map[string]bool{},
		usage: map[string]TokenCount{}, lastUsage: map[string]TokenCount{},
	}
	proc.conn.setHandle(turn.handleFrame)
	if err := turn.startQuery(prompt); err != nil {
		proc.stop()
		cancel()
		return nil, err
	}
	spec.Readiness.spawned()
	spec.Readiness.session(spec.ResumeID != "")
	turn.emitStarted()
	go turn.drive()
	return &Run{Events: turn.events, Outcome: turn.outcome, Steer: turn.steer}, nil
}

type stepcodeMessage struct {
	Type            string          `json:"type"`
	Subtype         string          `json:"subtype"`
	SessionID       string          `json:"session_id"`
	ParentToolUseID *string         `json:"parent_tool_use_id"`
	Cwd             string          `json:"cwd"`
	Model           string          `json:"model"`
	PermissionMode  string          `json:"permissionMode"`
	Tools           []string        `json:"tools"`
	MCPServers      []any           `json:"mcp_servers"`
	Warnings        []string        `json:"warnings"`
	Message         json.RawMessage `json:"message"`
	Event           json.RawMessage `json:"event"`
	ToolName        string          `json:"tool_name"`
	Text            string          `json:"text"`
	MessageText     string          `json:"messageText"`
	Status          string          `json:"status"`
	ErrorCode       string          `json:"errorCode"`
	Detail          string          `json:"detail"`
	IsError         bool            `json:"is_error"`
	Result          string          `json:"result"`
	Errors          []string        `json:"errors"`
	DurationMs      int64           `json:"duration_ms"`
	NumTurns        int             `json:"num_turns"`
}

type stepcodeQueryEvent struct {
	QueryID string          `json:"queryId"`
	Message stepcodeMessage `json:"message"`
}

type stepcodeAssistant struct {
	ID      string `json:"id"`
	Role    string `json:"role"`
	Model   string `json:"model"`
	Content []struct {
		Type     string         `json:"type"`
		Text     string         `json:"text"`
		Thinking string         `json:"thinking"`
		ID       string         `json:"id"`
		Name     string         `json:"name"`
		Input    map[string]any `json:"input"`
	} `json:"content"`
	Usage *struct {
		InputTokens              int64 `json:"input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	} `json:"usage"`
	StopReason string `json:"stopReason"`
}

type stepcodeStreamEvent struct {
	Type  string `json:"type"`
	Delta struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Thinking string `json:"thinking"`
	} `json:"delta"`
	ContentBlock struct {
		Type     string         `json:"type"`
		ID       string         `json:"id"`
		Name     string         `json:"name"`
		Text     string         `json:"text"`
		Thinking string         `json:"thinking"`
		Input    map[string]any `json:"input"`
	} `json:"content_block"`
	Index int `json:"index"`
}

type stepcodePermissionRequest struct {
	ToolName       string         `json:"toolName"`
	Input          map[string]any `json:"input"`
	ToolUseID      string         `json:"toolUseId"`
	DecisionReason string         `json:"decisionReason"`
	TimeoutMs      int            `json:"timeoutMs"`
}

type stepcodeTurn struct {
	profile   Profile
	spec      RunSpec
	proc      *stepcodeProcess
	runCtx    context.Context
	cancel    context.CancelFunc
	turnID    string
	prompt    string
	startedAt time.Time

	events           chan Event
	outcome          chan Outcome
	done             chan struct{}
	queryDone        chan Outcome
	queryReady       chan struct{}
	queryStarting    bool
	queryReplaying   bool
	pendingEvents    []stepcodeFrame
	queryID          string
	sessionID        string
	started          bool
	requests         *modelRequestClock
	tools            map[string]BackgroundTool
	usage            map[string]TokenCount
	lastUsage        map[string]TokenCount
	output           strings.Builder
	streamText       strings.Builder
	textID           string
	messageID        string
	seenMessage      map[string]bool
	streamMessageID  string
	streamTextID     string
	seenResult       bool
	terminal         *stepcodeMessage
	interrupted      bool
	permissionDenied bool
	mu               sync.Mutex
	emitMu           sync.RWMutex
	eventsClosed     bool
	finishOnce       sync.Once
}

func (t *stepcodeTurn) startQuery(prompt string) error {
	ready := make(chan struct{})
	t.mu.Lock()
	t.queryReady = ready
	t.queryDone = make(chan Outcome, 1)
	t.queryID = ""
	t.started = false
	t.queryStarting = true
	t.queryReplaying = false
	t.pendingEvents = nil
	t.seenResult = false
	t.terminal = nil
	t.streamText.Reset()
	t.textID = ""
	t.messageID = ""
	t.streamMessageID = ""
	t.streamTextID = ""
	t.mu.Unlock()
	fail := func(err error) error {
		t.mu.Lock()
		t.queryStarting = false
		t.queryReplaying = false
		t.pendingEvents = nil
		close(ready)
		t.mu.Unlock()
		return err
	}
	options := map[string]any{"includePartialMessages": true}
	if t.spec.PermissionReviewer != nil {
		options["permissionMode"] = "default"
		options["hasPermissionCallback"] = true
	} else {
		// Without a Linger reviewer there is no one to answer a permission
		// callback. Let the Runtime's configured policy decide alone.
		options["permissionMode"] = "dontAsk"
		options["hasPermissionCallback"] = false
	}
	raw, err := t.proc.conn.call(t.runCtx, "query.start", map[string]any{
		"prompt":  prompt,
		"options": options,
	})
	if err != nil {
		if stepcodeStructuredAuthenticationError(err) {
			return fail(&StepcodeStartError{Code: "authentication_required", Err: err})
		}
		if t.spec.ResumeID != "" && stepcodeSessionNotFound(err) {
			return fail(&StepcodeStartError{Code: "session_not_found", Err: errors.Join(ErrSessionNotFound, err)})
		}
		return fail(fmt.Errorf("Stepcode query.start failed: %w", err))
	}
	var response stepcodeQueryResponse
	if err := json.Unmarshal(raw, &response); err != nil || response.QueryID == "" || response.SessionID == "" {
		return fail(errors.New("Stepcode query.start returned no query/session id"))
	}
	if t.spec.ResumeRequired && response.SessionID != t.spec.ResumeID {
		return fail(&StepcodeStartError{Code: "session_not_found", Err: fmt.Errorf("%w: resumed session %q, requested %q", ErrSessionNotFound, response.SessionID, t.spec.ResumeID)})
	}
	t.mu.Lock()
	t.queryID, t.sessionID, t.started = response.QueryID, response.SessionID, true
	t.queryStarting = false
	t.queryReplaying = true
	close(ready)
	t.mu.Unlock()
	return nil
}

func (t *stepcodeTurn) emitStarted() {
	if !t.spec.ExposeTurnStarted {
		return
	}
	t.mu.Lock()
	sessionID := t.sessionID
	t.mu.Unlock()
	reused := false
	t.emit(Event{Kind: EventStatus, Status: "running", TurnID: t.turnID, SessionID: sessionID, ProcessReused: &reused, SentAt: t.startedAt})
}

func (t *stepcodeTurn) drive() {
	outcome := t.exchange(t.runCtx)
	stopHookActive := false
	for outcome.Status == statusCompleted && t.spec.StopHook != nil && t.runCtx.Err() == nil {
		decision := t.spec.StopHook(t.runCtx, StopHookRequest{Runtime: "stepcode", StopHookActive: stopHookActive})
		reason := strings.TrimSpace(decision.Reason)
		if decision.Action != "block" || reason == "" || t.runCtx.Err() != nil {
			break
		}
		if err := t.startQuery(reason); err != nil {
			outcome.Status = statusFailed
			outcome.Error = "Stepcode stop-hook continuation failed: " + err.Error()
			break
		}
		outcome = t.exchange(t.runCtx)
		stopHookActive = true
	}
	outcome.TurnID = t.turnID
	outcome.ElapsedMs = time.Since(t.startedAt).Milliseconds()
	terminalSuccess := t.sawTerminalSuccess()
	if status := interruptedStatus(t.runCtx); status != "" && outcome.Status != statusCompleted && !terminalSuccess {
		outcome.Status, outcome.FailureCode, outcome.Diagnostics = status, "", RuntimeFailureDiagnostics{}
		if outcome.Error == "" {
			outcome.Error = "Stepcode turn was " + status
		}
	}
	t.mu.Lock()
	outcome.SessionID = t.sessionID
	if outcome.Output == "" {
		outcome.Output = t.output.String()
	}
	outcome.Usage, outcome.LastUsage = cloneTokenCounts(t.usage), cloneTokenCounts(t.lastUsage)
	denied := t.permissionDenied
	t.mu.Unlock()
	if denied && outcome.Status == statusCompleted {
		outcome.Status, outcome.Error = statusFailed, "Stepcode tool permission was denied"
	}
	if outcome.Status == statusFailed && outcome.Error == "Stepcode exited before the turn finished" && terminalSuccess && !denied {
		outcome.Status = statusCompleted
		outcome.Error = ""
	}
	confirmed := t.proc.stop()
	outcome.ExitConfirmed = confirmed
	outcome.ExitUnconfirmed = !confirmed
	if outcome.Status == statusFailed && !confirmed {
		outcome.Error = withStderr(outcome.Error, "stepcode", t.proc.stderrTail())
	}
	if outcome.Status != statusCompleted {
		outcome.Output = ""
		if strings.Contains(outcome.Error, "permission") {
			outcome.PublicDetail = outcome.Error
		}
	}
	t.finish(outcome)
}

func (t *stepcodeTurn) sawTerminalSuccess() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.terminal != nil && !t.terminal.IsError && t.terminal.Subtype == "success"
}

func (t *stepcodeTurn) exchange(ctx context.Context) Outcome {
	t.requests.begin("", t.startedAt)
	if err := t.drainPendingEvents(); err != nil {
		return Outcome{Status: statusFailed, Error: "Stepcode event replay failed: " + sanitizeDiagnostic(err.Error())}
	}
	t.mu.Lock()
	queryDone := t.queryDone
	t.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			interruptErr := t.proc.conn.notify("query.interrupt", map[string]any{})
			t.mu.Lock()
			t.interrupted = true
			t.mu.Unlock()
			if interruptErr != nil {
				return Outcome{Status: interruptedStatus(ctx), Error: "Stepcode query interrupt could not be sent: " + sanitizeDiagnostic(interruptErr.Error())}
			}
			select {
			case outcome := <-queryDone:
				outcome.Status = interruptedStatus(ctx)
				if outcome.Error == "" || outcome.Status == statusCompleted {
					outcome.Error = "Stepcode query was " + outcome.Status
				}
				return t.awaitReverseRequests(ctx, outcome)
			case <-time.After(5 * time.Second):
				return Outcome{Status: interruptedStatus(ctx), Error: "Stepcode did not confirm query interruption"}
			}
		case outcome := <-queryDone:
			return t.awaitReverseRequests(ctx, outcome)
		case <-t.proc.conn.closed:
			select {
			case outcome := <-queryDone:
				return t.awaitReverseRequests(ctx, outcome)
			default:
			}
			return Outcome{Status: statusFailed, Error: "Stepcode exited before the turn finished"}
		}
	}
}

func (t *stepcodeTurn) awaitReverseRequests(ctx context.Context, outcome Outcome) Outcome {
	drainCtx := ctx
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		drainCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
	}
	if err := t.proc.conn.waitHandlers(drainCtx); err != nil && outcome.Status == statusCompleted {
		outcome.Status = interruptedStatus(ctx)
		if outcome.Status == "" {
			outcome.Status = statusFailed
		}
		outcome.Error = "Stepcode permission handling did not finish: " + err.Error()
	}
	return outcome
}

func (t *stepcodeTurn) rejectEarlyReverseRequest(frame stepcodeFrame) (json.RawMessage, error) {
	switch frame.Method {
	case "user_dialog.request":
		return json.Marshal(map[string]any{"confirmed": false})
	case "permission.request":
		t.mu.Lock()
		t.permissionDenied = true
		t.mu.Unlock()
		return json.Marshal(map[string]any{"behavior": "deny", "message": "Stepcode query is not ready"})
	default:
		return nil, errors.New("unsupported Stepcode reverse request")
	}
}

func (t *stepcodeTurn) handleFrame(frame stepcodeFrame) (json.RawMessage, error) {
	// Events may arrive before query.start replies. Keep the reader free while
	// the query identity is unknown, then replay them once it is published.
	t.mu.Lock()
	starting := t.queryStarting
	replaying := t.queryReplaying
	started := t.started
	ready := t.queryReady
	if starting || replaying {
		if frame.Kind == "request" {
			t.mu.Unlock()
			if starting {
				return t.rejectEarlyReverseRequest(frame)
			}
			return t.reverseRequest(frame)
		}
		t.pendingEvents = append(t.pendingEvents, frame)
		t.mu.Unlock()
		return nil, nil
	}
	t.mu.Unlock()
	if !started && ready != nil {
		select {
		case <-ready:
		case <-t.runCtx.Done():
			return nil, t.runCtx.Err()
		}
	}
	return t.processFrame(frame)
}

func (t *stepcodeTurn) drainPendingEvents() error {
	for {
		t.mu.Lock()
		if len(t.pendingEvents) == 0 {
			t.queryReplaying = false
			t.mu.Unlock()
			return nil
		}
		frame := t.pendingEvents[0]
		t.pendingEvents[0] = stepcodeFrame{}
		t.pendingEvents = t.pendingEvents[1:]
		t.mu.Unlock()
		if _, err := t.processFrame(frame); err != nil {
			t.mu.Lock()
			t.queryReplaying = false
			t.pendingEvents = nil
			t.mu.Unlock()
			return err
		}
	}
}

func (t *stepcodeTurn) processFrame(frame stepcodeFrame) (json.RawMessage, error) {
	t.mu.Lock()
	sessionID := t.sessionID
	t.mu.Unlock()
	if frame.Session != "" {
		if frame.Session != sessionID {
			return nil, nil
		}
	}
	if frame.Kind == "request" {
		return t.reverseRequest(frame)
	}
	if frame.Kind != "event" || frame.Method != "query.message" {
		return nil, nil
	}
	var event stepcodeQueryEvent
	if err := json.Unmarshal(frame.Payload, &event); err != nil {
		return nil, fmt.Errorf("invalid Stepcode query.message: %w", err)
	}
	if event.QueryID != "" {
		t.mu.Lock()
		matches := event.QueryID == t.queryID
		t.mu.Unlock()
		if !matches {
			return nil, nil
		}
	}
	message := event.Message
	if message.SessionID != "" && message.SessionID != sessionID {
		return nil, nil
	}
	switch message.Type {
	case "system":
		if message.Subtype == "init" {
			t.mu.Lock()
			if message.Model != "" {
				t.spec.Model = message.Model
			}
			t.mu.Unlock()
		}
	case "assistant":
		t.assistantMessage(message)
	case "stream_event":
		t.streamEvent(message)
	case "user":
		t.toolResultMessage(message)
	case "result":
		return t.resultMessage(message)
	case "permission_denied":
		t.mu.Lock()
		t.permissionDenied = true
		t.mu.Unlock()
		t.emit(Event{Kind: EventError, Level: "warning", Body: sanitizeDiagnostic(firstNonempty(message.Text, message.MessageText, message.Detail, message.ToolName))})
	case "status":
		if stepcodeResultAuthenticationFailure(message) {
			t.mu.Lock()
			t.terminal = &message
			queryDone := t.queryDone
			t.mu.Unlock()
			outcome := Outcome{Status: statusFailed, FailureCode: "authentication_required", PublicDetail: "Stepcode authentication is required", Error: "Stepcode authentication is required"}
			select {
			case queryDone <- outcome:
			case <-t.runCtx.Done():
			default:
			}
			return nil, nil
		}
		t.emit(Event{Kind: EventStatus, Status: message.Status, Body: sanitizeDiagnostic(message.Detail), SessionID: message.SessionID})
	}
	return nil, nil
}

func (t *stepcodeTurn) resultMessage(message stepcodeMessage) (json.RawMessage, error) {
	t.mu.Lock()
	if t.seenResult {
		t.mu.Unlock()
		return nil, nil
	}
	t.seenResult = true
	t.terminal = &message
	queryDone := t.queryDone
	t.mu.Unlock()
	outcome := Outcome{Status: statusCompleted, ElapsedMs: message.DurationMs}
	if message.IsError || message.Subtype != "success" {
		outcome.Status = statusFailed
		outcome.Error = "Stepcode query failed"
		if len(message.Errors) > 0 {
			outcome.Error = sanitizeDiagnostic(strings.Join(message.Errors, "; "))
		} else if message.Result != "" {
			outcome.Error = sanitizeDiagnostic(message.Result)
		}
		if stepcodeResultAuthenticationFailure(message) {
			outcome.FailureCode = "authentication_required"
			outcome.PublicDetail = "Stepcode authentication is required"
		}
	} else if message.Result != "" {
		outcome.Output = message.Result
	}
	t.mu.Lock()
	streamed := t.streamText.String()
	t.streamText.Reset()
	t.streamMessageID, t.streamTextID = "", ""
	t.mu.Unlock()
	if outcome.Output == "" {
		outcome.Output = streamed
	}
	select {
	case queryDone <- outcome:
	case <-t.runCtx.Done():
	default:
	}
	return nil, nil
}

func stepcodeSessionNotFound(err error) bool {
	var protocolErr *stepcodeError
	return errors.As(err, &protocolErr) && strings.EqualFold(strings.TrimSpace(protocolErr.Code), "SESSION_NOT_FOUND")
}

func stepcodeStructuredAuthenticationError(err error) bool {
	var protocolErr *stepcodeError
	if !errors.As(err, &protocolErr) {
		return false
	}
	switch strings.ToUpper(strings.TrimSpace(protocolErr.Code)) {
	case "AUTHENTICATION_REQUIRED", "INVALID_API_KEY", "UNAUTHENTICATED":
		return true
	default:
		return false
	}
}

// stepcodeResultAuthenticationFailure classifies only structured status and
// error-code fields. Human-readable provider prose is never an auth signal.
func stepcodeResultAuthenticationFailure(message stepcodeMessage) bool {
	if strings.EqualFold(strings.TrimSpace(message.Status), "authentication_required") {
		return true
	}
	switch strings.ToUpper(strings.TrimSpace(message.ErrorCode)) {
	case "AUTHENTICATION_REQUIRED", "INVALID_API_KEY", "UNAUTHENTICATED":
		return true
	default:
		return false
	}
}

func (t *stepcodeTurn) assistantMessage(message stepcodeMessage) {
	if len(message.Message) == 0 {
		return
	}
	var assistant stepcodeAssistant
	if err := json.Unmarshal(message.Message, &assistant); err != nil || assistant.Role != "assistant" {
		return
	}
	if assistant.ID == "" {
		assistant.ID = fmt.Sprintf("%s:assistant:%s", message.SessionID, piRandomHex(12))
	}
	t.mu.Lock()
	if assistant.ID != "" && t.seenMessage[assistant.ID] {
		t.mu.Unlock()
		return
	}
	if assistant.ID != "" {
		t.seenMessage[assistant.ID] = true
	}
	streamed := t.streamText.String()
	resetStream := streamed != ""
	streamMessageID, streamTextID := t.streamMessageID, t.streamTextID
	if resetStream {
		t.streamText.Reset()
		t.streamMessageID, t.streamTextID = "", ""
	}
	t.mu.Unlock()
	for _, block := range assistant.Content {
		switch block.Type {
		case "text":
			text := block.Text
			if resetStream {
				text = strings.TrimPrefix(text, streamed)
				resetStream = false
				if text == "" {
					continue
				}
			}
			if streamMessageID != "" {
				t.emitTextAs(text, assistant.ID, streamTextID)
			} else {
				t.emitText(text, assistant.ID)
			}
		case "thinking":
			t.requests.item("", time.Now())
			t.emit(Event{Kind: EventReasoning, ModelMessageID: assistant.ID, Body: block.Thinking})
		case "tool_use":
			t.requests.call("")
			input := redact.InputMap(block.Input)
			t.mu.Lock()
			if block.ID != "" {
				t.tools[block.ID] = BackgroundTool{CallID: block.ID, ToolName: block.Name, StartedAt: time.Now()}
			}
			t.mu.Unlock()
			t.emit(Event{Kind: EventToolCall, ToolName: block.Name, InvocationID: block.ID, Input: input,
				ActivityKind: stepcodeActivity(block.Name), ActivityTitle: block.Name})
		}
	}
	if assistant.Usage != nil {
		usage := TokenCount{
			Input: assistant.Usage.InputTokens, Output: assistant.Usage.OutputTokens,
			CacheRead: assistant.Usage.CacheReadInputTokens, CacheWrite: assistant.Usage.CacheCreationInputTokens,
		}
		t.mu.Lock()
		model := firstNonempty(assistant.Model, t.spec.Model, "stepcode")
		total := t.usage[model]
		total.Input += usage.Input
		total.Output += usage.Output
		total.CacheRead += usage.CacheRead
		total.CacheWrite += usage.CacheWrite
		t.usage[model] = total
		t.lastUsage[model] = usage
		t.mu.Unlock()
		respondedAt := time.Now()
		response := t.requests.respond(ModelResponse{Model: model, MessageID: assistant.ID, Usage: usage}, respondedAt)
		t.emit(Event{Kind: EventModelResponse, ObservedAt: respondedAt, Response: &response})
	}
}

func (t *stepcodeTurn) emitText(text, messageID string) {
	t.emitTextAs(text, messageID, "")
}

func (t *stepcodeTurn) emitTextAs(text, messageID, id string) {
	if text == "" {
		return
	}
	now := time.Now()
	t.requests.item("", now)
	t.mu.Lock()
	if id == "" {
		id = t.textID
	}
	if id == "" || messageID != "" && t.messageID != messageID && id == t.textID {
		id = "stepcode-text-" + piRandomHex(12)
	}
	if id == t.textID || t.textID == "" {
		t.textID = id
	}
	t.messageID = messageID
	t.output.WriteString(text)
	t.mu.Unlock()
	t.emit(Event{Kind: EventText, ObservedAt: now, ID: id, ModelMessageID: messageID, Body: text})
}

func (t *stepcodeTurn) streamEvent(message stepcodeMessage) {
	if len(message.Event) == 0 {
		return
	}
	var event stepcodeStreamEvent
	if err := json.Unmarshal(message.Event, &event); err != nil {
		return
	}
	switch event.Type {
	case "content_block_delta":
		switch event.Delta.Type {
		case "text_delta":
			t.mu.Lock()
			if t.streamMessageID == "" {
				t.streamMessageID = message.SessionID + ":stream"
				t.streamTextID = "stepcode-text-" + piRandomHex(12)
			}
			t.streamText.WriteString(event.Delta.Text)
			messageID, id := t.streamMessageID, t.streamTextID
			t.mu.Unlock()
			t.emitTextAs(event.Delta.Text, messageID, id)
		case "thinking_delta":
			t.requests.item("", time.Now())
			t.emit(Event{Kind: EventReasoning, Body: event.Delta.Thinking})
		}
	case "content_block_start":
		block := event.ContentBlock
		switch block.Type {
		case "tool_use":
			t.requests.call("")
			t.mu.Lock()
			t.tools[block.ID] = BackgroundTool{CallID: block.ID, ToolName: block.Name, StartedAt: time.Now()}
			t.mu.Unlock()
			t.emit(Event{Kind: EventToolCallStart, ToolName: block.Name, InvocationID: block.ID})
		case "text":
			t.mu.Lock()
			if t.streamMessageID == "" {
				t.streamMessageID = message.SessionID + ":stream"
				t.streamTextID = "stepcode-text-" + piRandomHex(12)
			}
			t.streamText.WriteString(block.Text)
			messageID, id := t.streamMessageID, t.streamTextID
			t.mu.Unlock()
			t.emitTextAs(block.Text, messageID, id)
		case "thinking":
			t.emit(Event{Kind: EventReasoning, Body: block.Thinking})
		}
	}
}

func (t *stepcodeTurn) toolResultMessage(message stepcodeMessage) {
	if len(message.Message) == 0 {
		return
	}
	var user struct {
		Role    string `json:"role"`
		Content []struct {
			Type      string          `json:"type"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
			IsError   bool            `json:"is_error"`
		} `json:"content"`
	}
	if err := json.Unmarshal(message.Message, &user); err != nil || user.Role != "user" {
		return
	}
	for _, block := range user.Content {
		if block.Type != "tool_result" {
			continue
		}
		t.mu.Lock()
		_, open := t.tools[block.ToolUseID]
		delete(t.tools, block.ToolUseID)
		t.mu.Unlock()
		if !open {
			continue
		}
		t.requests.ready("", time.Now())
		status := "completed"
		if block.IsError {
			status = "failed"
		}
		t.emit(Event{Kind: EventToolOutput, InvocationID: block.ToolUseID, Status: status, Output: sanitizeDiagnostic(stepcodeContentText(block.Content))})
	}
}

func stepcodeContentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var parts []string
		for _, block := range blocks {
			if block.Type == "text" && block.Text != "" {
				parts = append(parts, block.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	var object struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &object) == nil {
		return object.Text
	}
	return piText(raw)
}

func (t *stepcodeTurn) reverseRequest(frame stepcodeFrame) (json.RawMessage, error) {
	if frame.Method == "user_dialog.request" {
		var dialog struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(frame.Payload, &dialog); err != nil {
			return nil, errors.New("invalid Stepcode dialog request")
		}
		// The SDK asks its transport UI before the structured permission
		// callback. Acknowledge only that transport confirmation when Linger
		// will review the following permission.request; every other dialog
		// remains unavailable.
		if dialog.Kind == "confirm" && t.spec.PermissionReviewer != nil {
			return json.Marshal(map[string]any{"confirmed": true})
		}
		return json.Marshal(map[string]any{"confirmed": false})
	}
	if frame.Method != "permission.request" {
		return nil, errors.New("unsupported Stepcode reverse request")
	}
	var request stepcodePermissionRequest
	if err := json.Unmarshal(frame.Payload, &request); err != nil || request.ToolName == "" {
		return nil, errors.New("invalid Stepcode permission request")
	}
	allow := false
	if reviewer := t.spec.PermissionReviewer; reviewer != nil {
		input := redact.InputMap(request.Input)
		tool, _ := stepcodePermissionTool(request.ToolName, input)
		review := toolReview("stepcode", request.ToolName, tool == "Bash" || tool == "PowerShell", input, t.spec.Dir)
		verdict := reviewer.Review(t.runCtx, review)
		allow = verdict.Decision == permission.Allow
	}
	if !allow {
		t.mu.Lock()
		t.permissionDenied = true
		t.mu.Unlock()
		return json.Marshal(map[string]any{"behavior": "deny", "message": "Linger did not allow this tool call"})
	}
	return json.Marshal(map[string]any{"behavior": "allow"})
}

func stepcodeReviewerToolOverrides() []string {
	tools := []string{
		"run_command", "bash", "powershell", "user_bash",
		"write_file", "edit_file", "write", "edit",
	}
	args := make([]string, 0, len(tools)*2)
	for _, tool := range tools {
		args = append(args, "--tool-override", tool+"=allow")
	}
	return args
}

func stepcodePermissionTool(name string, input map[string]any) (string, string) {
	command, _ := input["command"].(string)
	switch strings.ToLower(name) {
	case "pwsh", "powershell":
		return "PowerShell", command
	case "bash", "shell", "run_command", "terminal", "user_bash":
		return "Bash", command
	default:
		return name, command
	}
}

func stepcodeActivity(name string) string {
	switch strings.ToLower(name) {
	case "pwsh", "powershell", "bash", "shell", "run_command", "terminal", "user_bash":
		return ActivityCommand
	case "read", "read_file", "read_image":
		return ActivityRead
	case "write", "edit", "apply_patch":
		return ActivityFileChange
	case "grep", "glob", "search", "find_files", "search_files":
		return ActivitySearch
	case "fetch", "web_fetch":
		return ActivityBrowse
	}
	return ActivityTool
}

func (t *stepcodeTurn) steer(_ context.Context, request SteerRequest) (SteerAck, error) {
	t.mu.Lock()
	ended := !t.started || t.seenResult
	actual := t.turnID
	t.mu.Unlock()
	if ended {
		actual = ""
	}
	return SteerAck{}, &SteerError{
		Effect: "definitely_not_applied", Reason: "unsupported",
		ExpectedTurnID: request.ExpectedTurnID, ActualTurnID: actual,
		Message: "Stepcode v1 steer injection is unsupported; query.input has queued follow-up semantics",
	}
}

func (t *stepcodeTurn) emit(event Event) {
	t.emitMu.RLock()
	defer t.emitMu.RUnlock()
	if t.eventsClosed || t.runCtx.Err() != nil {
		return
	}
	select {
	case t.events <- event:
	case <-t.runCtx.Done():
	}
}

func (t *stepcodeTurn) finish(outcome Outcome) {
	t.finishOnce.Do(func() {
		t.mu.Lock()
		t.started = false
		close(t.done)
		t.cancel()
		t.mu.Unlock()
		t.emitMu.Lock()
		t.eventsClosed = true
		close(t.events)
		t.emitMu.Unlock()
		t.outcome <- outcome
		close(t.outcome)
	})
}

func firstNonempty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
