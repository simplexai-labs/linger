package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
)

const dshDefaultModel = "dsh-default"

var errDSHSystemPromptFallback = errors.New("DSH ACP does not consume systemPrompt metadata; instructions were prepended to the user prompt")

// DSHStartError preserves machine-classifiable startup failures for Provider
// classification without parsing prose messages.
type DSHStartError struct {
	Code string
	Err  error
}

func (e *DSHStartError) Error() string {
	if e == nil || e.Err == nil {
		return "DSH start failed"
	}
	return "DSH " + e.Code + ": " + e.Err.Error()
}

func (e *DSHStartError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *DSHStartError) StartFailureCode() string {
	if e == nil {
		return ""
	}
	return e.Code
}

type dshRuntime struct{ profile Profile }

func newDSHRuntime(profile Profile) Runtime {
	if profile.Logger == nil {
		profile.Logger = slog.Default()
	}
	return &dshRuntime{profile: profile}
}

func (r *dshRuntime) Start(ctx context.Context, prompt string, spec RunSpec) (*Run, error) {
	if spec.PrepareOnly {
		return nil, ErrProviderPrepareNotEligible
	}
	if spec.AssignSessionID != "" {
		return nil, errors.New("DSH names its own sessions")
	}
	if len(spec.ComputerArgs) > 0 || len(spec.AgentArgs) > 0 {
		return nil, errors.New("DSH accepts no custom launch arguments")
	}
	if spec.Dir == "" || !filepath.IsAbs(spec.Dir) {
		return nil, errors.New("DSH requires an absolute working directory")
	}
	if strings.TrimSpace(prompt) == "" {
		return nil, errors.New("DSH requires a non-empty prompt")
	}
	if spec.RuntimeHome != "" && !filepath.IsAbs(spec.RuntimeHome) {
		return nil, errors.New("DSH Runtime home must be absolute")
	}
	servers, err := acpMCPServers(mcpNamespace(spec.MCPServers))
	if err != nil {
		return nil, fmt.Errorf("DSH MCP configuration: %w", err)
	}
	env := environmentMap(r.profile.Env)
	inv, releaseInvocation, err := PrepareDSHInvocation(r.profile.Program, env, r.profile.TempBase)
	if err != nil {
		return nil, err
	}
	env = invocationEnvironment(inv)
	if spec.RuntimeHome != "" {
		// Each Agent owns its session store. Project only the managed profile
		// metadata; never copy another Agent's sessions, caches, or credentials.
		if err := prepareDSHRuntimeHome(env, spec.RuntimeHome); err != nil {
			releaseInvocation()
			return nil, err
		}
		env["DSH_HOME"] = spec.RuntimeHome
	}
	if err := dshManagedPermissionMode(env); err != nil {
		releaseInvocation()
		return nil, err
	}
	inv = DSHInvocation(r.profile.Program, env)
	modelPatch, releaseModelPatch, err := prepareDSHModelPatch(spec.Model, r.profile.TempBase)
	if err != nil {
		releaseInvocation()
		return nil, err
	}
	if modelPatch != "" {
		inv = AppendDSHPatch(inv, modelPatch)
	}
	releaseProvider := releaseInvocation
	releaseInvocation = func() {
		releaseModelPatch()
		releaseProvider()
	}
	proc, err := startDSHProcess(inv, spec.Dir)
	if err != nil {
		releaseInvocation()
		return nil, err
	}
	proc.logRuntimeLaunch(r.profile.Logger)
	runCtx, cancel := budgetContext(ctx, spec.Budget)
	turn := &dshTurn{
		profile: r.profile, spec: spec, proc: proc, runCtx: runCtx, cancel: cancel, env: env,
		turnID: "dsh-turn-" + piRandomHex(12), servers: servers,
		events: make(chan Event, 256), outcome: make(chan Outcome, 1), done: make(chan struct{}),
		tools: map[string]BackgroundTool{}, requests: newModelRequestClock(GranularityBlock),
		releaseInvocation: releaseInvocation,
	}
	proc.setHandle(turn.handle)
	if err := turn.openSession(); err != nil {
		cancel()
		proc.stop()
		releaseInvocation()
		return nil, err
	}
	spec.Readiness.spawned()
	spec.Readiness.session(spec.ResumeID != "")
	go turn.drive(prompt)
	return &Run{Events: turn.events, Outcome: turn.outcome, Steer: turn.steer}, nil
}

type dshTurn struct {
	profile Profile
	spec    RunSpec
	proc    *dshProcess
	runCtx  context.Context
	cancel  context.CancelFunc
	env     map[string]string
	turnID  string
	servers []any

	events             chan Event
	outcome            chan Outcome
	done               chan struct{}
	wake               chan struct{}
	requests           *modelRequestClock
	mu                 sync.Mutex
	emitMu             sync.RWMutex
	eventsClosed       bool
	sessionID          string
	output             strings.Builder
	textID             string
	currentMessageID   string
	sawActivity        bool
	tools              map[string]BackgroundTool
	promptGen          uint64
	promptDone         chan dshPromptResult
	permissionMu       sync.Mutex
	pendingPermissions int
	permissionDenied   bool
	unregister         func()
	releaseInvocation  func()
}

type dshPromptResult struct {
	gen uint64
	raw json.RawMessage
	err error
}

func (t *dshTurn) openSession() error {
	caps, err := acpInitialize(t.runCtx, t.proc.conn)
	if err != nil {
		return fmt.Errorf("DSH ACP handshake failed: %w", err)
	}
	method := "session/new"
	params := map[string]any{"cwd": t.spec.Dir, "mcpServers": t.servers}
	if t.spec.ResumeID != "" {
		if !caps.SessionResume {
			return fmt.Errorf("DSH session/resume unavailable: %w", ErrSessionNotFound)
		}
		method = "session/resume"
		params["sessionId"] = t.spec.ResumeID
	}
	if t.spec.SystemPrompt != "" {
		params["_meta"] = map[string]any{"antigravity": map[string]any{"systemPrompt": map[string]any{"append": t.spec.SystemPrompt}}}
	}
	raw, err := t.proc.conn.call(t.runCtx, method, params)
	if err != nil {
		if acpNeedsAuth(err) {
			return &DSHStartError{Code: "authentication_required", Err: err}
		}
		if t.spec.ResumeID != "" && acpSessionNotFound(err) {
			return &DSHStartError{Code: "session_not_found", Err: errors.Join(ErrSessionNotFound, err)}
		}
		return fmt.Errorf("DSH %s failed: %w", method, err)
	}
	var session struct {
		SessionID     string            `json:"sessionId"`
		ConfigOptions []dshConfigOption `json:"configOptions"`
	}
	if err := json.Unmarshal(raw, &session); err != nil {
		return errors.New("DSH session open returned an invalid response")
	}
	if t.spec.ResumeID != "" {
		// DSH's session/resume returns only configOptions. The requested id is
		// the restored identity; a different explicit id is still a protocol
		// violation, never a reason to silently create a new session.
		if session.SessionID == "" {
			session.SessionID = t.spec.ResumeID
		} else if session.SessionID != t.spec.ResumeID {
			return &DSHStartError{Code: "session_not_found", Err: errors.Join(ErrSessionNotFound, errors.New("DSH resumed a different session identity"))}
		}
	}
	if session.SessionID == "" {
		return errors.New("DSH session open returned no session id")
	}
	t.mu.Lock()
	t.sessionID = session.SessionID
	t.mu.Unlock()
	if err := t.configure(session, t.spec.Model, t.spec.Effort); err != nil {
		return err
	}
	if t.spec.SystemPrompt != "" {
		t.profile.Logger.Warn(errDSHSystemPromptFallback.Error())
	}
	t.started()
	return nil
}

func acpSessionNotFound(err error) bool {
	if errors.Is(err, ErrSessionNotFound) {
		return true
	}
	var rpc *acpError
	if !errors.As(err, &rpc) {
		return false
	}
	var data struct {
		Code       string `json:"code"`
		ReasonCode string `json:"reasonCode"`
	}
	_ = json.Unmarshal(rpc.Data, &data)
	reason := strings.ToLower(strings.TrimSpace(firstNonempty(data.ReasonCode, data.Code)))
	if strings.Contains(reason, "session") &&
		(strings.Contains(reason, "not_found") || strings.Contains(reason, "not found") ||
			strings.Contains(reason, "not_resumable") || strings.Contains(reason, "not resumable") ||
			strings.Contains(reason, "mismatch") || strings.Contains(reason, "expired")) {
		return true
	}
	if rpc.Code == -32602 {
		message := strings.ToLower(rpc.Message)
		return strings.Contains(message, "session") &&
			(strings.Contains(message, "not found") || strings.Contains(message, "not resumable") || strings.Contains(message, "does not exist"))
	}
	return false
}

func (t *dshTurn) configure(session struct {
	SessionID     string            `json:"sessionId"`
	ConfigOptions []dshConfigOption `json:"configOptions"`
}, model, effort string) error {
	currentModel := dshConfigValue(session.ConfigOptions, "model")
	if model != "" && model != dshDefaultModel && model != currentModel {
		if _, err := t.proc.conn.call(t.runCtx, "session/set_config_option", map[string]any{
			"sessionId": session.SessionID, "configId": "model", "value": model,
		}); err != nil {
			return fmt.Errorf("DSH model %s could not be selected: %w", sanitizeDiagnostic(model), err)
		}
	}
	if effort != "" {
		effectiveModel := model
		if effectiveModel == "" || effectiveModel == dshDefaultModel {
			effectiveModel = currentModel
		}
		supported, configured, err := dshProviderModelReasoningEfforts(effectiveModel, t.env["DSH_PATCH_PATH"])
		if err != nil {
			return fmt.Errorf("read DSH provider model metadata: %w", err)
		}
		if !configured || len(supported) > 0 {
			if !configured || dshEffortSupported(supported, effort) {
				if _, err := t.proc.conn.call(t.runCtx, "session/set_config_option", map[string]any{
					"sessionId": session.SessionID, "configId": "reasoning_effort", "value": effort,
				}); err != nil {
					return fmt.Errorf("DSH reasoning effort %s could not be selected: %w", sanitizeDiagnostic(effort), err)
				}
			}
		}
	}
	return nil
}

// DSHModelReasoningEfforts returns the configured effort catalog for one
// provider/model selector. The boolean is false when the model has no explicit
// metadata entry, in which case callers retain the provider default behavior.
func DSHModelReasoningEfforts(selector, patchPath string) ([]string, bool, error) {
	return dshProviderModelReasoningEfforts(selector, patchPath)
}

func dshProviderModelReasoningEfforts(selector, patchPath string) ([]string, bool, error) {
	if strings.TrimSpace(patchPath) == "" {
		return nil, false, nil
	}
	patch, err := readDSHProfileMetadata(patchPath)
	if err != nil {
		return nil, false, err
	}
	configured, err := DSHProviderModels(patch)
	if err != nil {
		return nil, false, err
	}
	provider, modelID, ok := decodeDSHModelValue(selector)
	if !ok {
		return nil, false, nil
	}
	for _, model := range configured {
		if model.Provider == provider && model.Model == modelID {
			return model.ReasoningEfforts, true, nil
		}
	}
	return nil, false, nil
}

func dshEffortSupported(efforts []string, effort string) bool {
	for _, supported := range efforts {
		if supported == effort {
			return true
		}
	}
	return false
}

func (t *dshTurn) started() {
	if !t.spec.ExposeTurnStarted {
		return
	}
	reused := false
	t.mu.Lock()
	sessionID := t.sessionID
	t.mu.Unlock()
	t.emit(Event{Kind: EventStatus, Status: "running", TurnID: t.turnID, SessionID: sessionID, ProcessReused: &reused, SentAt: time.Now()})
}

func (t *dshTurn) drive(prompt string) {
	outcome := t.exchange(prompt)
	stopHookActive := false
	for outcome.Status == statusCompleted && t.spec.StopHook != nil && t.runCtx.Err() == nil {
		decision := t.spec.StopHook(t.runCtx, StopHookRequest{Runtime: "dsh", StopHookActive: stopHookActive})
		reason := strings.TrimSpace(decision.Reason)
		if decision.Action != "block" || reason == "" || t.runCtx.Err() != nil {
			break
		}
		outcome = t.exchange(reason)
		stopHookActive = true
	}
	outcome.TurnID = t.turnID
	if status := interruptedStatus(t.runCtx); status != "" && outcome.Status != statusCompleted {
		outcome.Status, outcome.FailureCode, outcome.Diagnostics = status, "", RuntimeFailureDiagnostics{}
		if outcome.Error == "" {
			outcome.Error = "DSH turn was " + status
		}
	}
	t.mu.Lock()
	outcome.SessionID = t.sessionID
	t.mu.Unlock()
	confirmed := t.proc.stop()
	if t.releaseInvocation != nil {
		t.releaseInvocation()
	}
	outcome.ExitConfirmed = confirmed
	outcome.ExitUnconfirmed = !confirmed
	if outcome.Status == statusFailed && !confirmed {
		outcome.Error = withStderr(outcome.Error, "dsh", t.proc.stderrTail())
	}
	t.finish(outcome)
}

func (t *dshTurn) exchange(prompt string) Outcome {
	started := time.Now()
	failed := func(message string) Outcome {
		return Outcome{Status: statusFailed, Error: message, ElapsedMs: time.Since(started).Milliseconds()}
	}
	t.mu.Lock()
	sessionID := t.sessionID
	t.mu.Unlock()
	if t.spec.SystemPrompt != "" {
		prompt = dshPromptWithInstructions(t.spec.SystemPrompt, prompt)
	}
	t.promptDone = make(chan dshPromptResult, 8)
	t.requests.begin("", time.Now())
	if err := t.launchPrompt(sessionID, prompt); err != nil {
		return failed("DSH session/prompt failed: " + sanitizeDiagnostic(err.Error()))
	}
	var stopReason string
	for {
		select {
		case result := <-t.promptDone:
			if result.err != nil {
				if errors.Is(result.err, errACPClosed) {
					return failed("DSH exited before the turn finished")
				}
				return failed("DSH session/prompt failed: " + sanitizeDiagnostic(result.err.Error()))
			}
			if err := t.waitPermissions(t.runCtx); err != nil {
				return failed("DSH permission handling failed: " + sanitizeDiagnostic(err.Error()))
			}
			t.permissionMu.Lock()
			denied := t.permissionDenied
			t.permissionMu.Unlock()
			if denied {
				return failed("DSH tool permission was denied")
			}
			var response struct {
				StopReason string `json:"stopReason"`
			}
			_ = json.Unmarshal(result.raw, &response)
			stopReason = response.StopReason
		case <-t.wake:
			continue
		case <-t.runCtx.Done():
			_ = t.proc.conn.notify("session/cancel", map[string]any{"sessionId": sessionID})
			return Outcome{Status: interruptedStatus(t.runCtx), Error: "DSH session/prompt cancelled: " + t.runCtx.Err().Error(), ElapsedMs: time.Since(started).Milliseconds()}
		}
		break
	}
	outcome := Outcome{ElapsedMs: time.Since(started).Milliseconds()}
	t.mu.Lock()
	outcome.Output = t.output.String()
	sawActivity := t.sawActivity
	t.mu.Unlock()
	switch stopReason {
	case "end_turn":
		if !sawActivity && strings.TrimSpace(outcome.Output) == "" {
			outcome.Status = statusFailed
			outcome.Error = "DSH ended the turn without a model response"
		} else {
			outcome.Status = statusCompleted
		}
	case "cancelled":
		outcome.Status, outcome.Error = statusAborted, "DSH turn was cancelled"
	default:
		outcome.Status = statusFailed
		outcome.Error = "DSH stopped the turn: " + sanitizeDiagnostic(stopReason)
	}
	return outcome
}

func (t *dshTurn) launchPrompt(sessionID, prompt string) error {
	t.mu.Lock()
	t.promptGen++
	gen := t.promptGen
	t.mu.Unlock()
	reply, release, err := t.proc.conn.sendRequest("session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": prompt}},
	})
	if err != nil {
		return err
	}
	go func() {
		raw, err := t.proc.conn.awaitReply(t.runCtx, reply, release)
		t.promptDone <- dshPromptResult{gen: gen, raw: raw, err: err}
	}()
	return nil
}

func (t *dshTurn) steer(_ context.Context, request SteerRequest) (SteerAck, error) {
	ended := t.isClosed()
	actual := t.turnID
	if ended {
		actual = ""
	}
	return SteerAck{}, &SteerError{
		Effect: "definitely_not_applied", Reason: "unsupported",
		ExpectedTurnID: request.ExpectedTurnID, ActualTurnID: actual,
		Message: "DSH ACP does not support Linger steer injection",
	}
}

func (t *dshTurn) finish(outcome Outcome) {
	t.cancel()
	t.emitMu.Lock()
	if t.eventsClosed {
		t.emitMu.Unlock()
		return
	}
	t.eventsClosed = true
	close(t.done)
	close(t.events)
	t.emitMu.Unlock()
	t.outcome <- outcome
	close(t.outcome)
}

func (t *dshTurn) emit(event Event) {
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

func (t *dshTurn) isClosed() bool {
	t.emitMu.RLock()
	defer t.emitMu.RUnlock()
	return t.eventsClosed
}

func (t *dshTurn) handle(frame acpFrame) {
	switch frame.Method {
	case "session/update":
		t.update(frame.Params, time.Now())
	case "session/request_permission":
		// Register before the reader can dispatch a prompt result. Otherwise
		// a fast end_turn could observe zero pending reviews and complete the
		// Run before this goroutine starts.
		t.permissionMu.Lock()
		t.pendingPermissions++
		t.permissionMu.Unlock()
		go t.permission(frame)
	default:
		if len(frame.ID) > 0 {
			_ = t.proc.conn.respondError(frame.ID, -32601, "method not supported by Linger DSH adapter")
		}
	}
}

type dshACPSessionUpdate struct {
	SessionUpdate string          `json:"sessionUpdate"`
	Content       json.RawMessage `json:"content"`
	MessageID     string          `json:"messageId"`
	ToolCallID    string          `json:"toolCallId"`
	Title         string          `json:"title"`
	Kind          string          `json:"kind"`
	Status        string          `json:"status"`
	RawInput      json.RawMessage `json:"rawInput"`
	RawOutput     json.RawMessage `json:"rawOutput"`
	Used          *int64          `json:"used"`
	Size          int64           `json:"size"`
	Entries       []struct {
		Content string `json:"content"`
		Status  string `json:"status"`
	} `json:"entries"`
}

func (t *dshTurn) update(raw json.RawMessage, observed time.Time) {
	var envelope struct {
		SessionID string              `json:"sessionId"`
		Update    dshACPSessionUpdate `json:"update"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return
	}
	update := envelope.Update
	t.mu.Lock()
	if envelope.SessionID != "" && envelope.SessionID != t.sessionID {
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()
	switch update.SessionUpdate {
	case "agent_message_chunk":
		text := acpContentText(update.Content)
		if text == "" {
			return
		}
		t.requests.item("", observed)
		t.mu.Lock()
		if t.textID == "" || update.MessageID != "" && t.currentMessageID != update.MessageID {
			t.textID = "dsh-text-" + piRandomHex(12)
			// Agent Service treats the last model message as the final response.
			// Commentary before a tool call must not be concatenated into it.
			t.output.Reset()
		}
		t.currentMessageID = update.MessageID
		t.sawActivity = true
		id := t.textID
		t.output.WriteString(text)
		t.mu.Unlock()
		t.emit(Event{Kind: EventText, ObservedAt: observed, ID: id, ModelMessageID: update.MessageID, Body: text})
	case "agent_thought_chunk":
		text := acpContentText(update.Content)
		if text == "" {
			return
		}
		t.requests.item("", observed)
		t.mu.Lock()
		t.sawActivity = true
		t.mu.Unlock()
		t.emit(Event{Kind: EventReasoning, ObservedAt: observed, ModelMessageID: update.MessageID, Body: text})
	case "tool_call":
		t.requests.call("")
		name := dshToolName(update)
		kind := dshToolActivity(name, update.Kind)
		input := antigravityInput(update.RawInput)
		input = redact.InputMap(input)
		callID := update.ToolCallID
		t.mu.Lock()
		t.sawActivity = true
		t.tools[callID] = BackgroundTool{CallID: callID, ToolName: name, StartedAt: observed}
		t.mu.Unlock()
		t.emit(Event{Kind: EventToolCall, ObservedAt: observed, ToolName: name, InvocationID: callID,
			Input: input, ActivityKind: kind, ActivityTitle: update.Title})
		t.toolResult(update, observed)
	case "tool_call_update":
		t.toolResult(update, observed)
	case "usage_update":
		if update.Used != nil && update.Size > 0 {
			t.mu.Lock()
			t.sawActivity = true
			t.mu.Unlock()
		}
	case "plan":
		steps := make([]any, 0, len(update.Entries))
		for _, entry := range update.Entries {
			if entry.Content == "" {
				continue
			}
			status := entry.Status
			if status != "in_progress" && status != "completed" {
				status = "pending"
			}
			steps = append(steps, map[string]any{"content": entry.Content, "status": status})
		}
		t.emit(Event{Kind: EventPlan, ObservedAt: observed, Input: map[string]any{"steps": steps}})
	}
}

func (t *dshTurn) toolResult(update dshACPSessionUpdate, observed time.Time) {
	if update.Status != "completed" && update.Status != "failed" {
		return
	}
	t.mu.Lock()
	tool, open := t.tools[update.ToolCallID]
	delete(t.tools, update.ToolCallID)
	t.mu.Unlock()
	if !open {
		return
	}
	t.requests.ready("", observed)
	output := acpToolOutput(update.Content)
	if output == "" && len(update.RawOutput) > 0 && string(update.RawOutput) != "null" {
		output = piText(update.RawOutput)
	}
	status := update.Status
	var raw struct {
		ExitCode *int `json:"exit_code"`
	}
	if status == "completed" {
		switch {
		case json.Unmarshal(update.RawOutput, &raw) == nil && raw.ExitCode != nil:
			if *raw.ExitCode != 0 {
				status = "failed"
			}
		case dshToolActivity(firstNonempty(update.Title, tool.ToolName, update.Kind, "tool"), update.Kind) == ActivityCommand && dshRenderedExitCode(output) != 0:
			// DSH's pwsh renderer reports a non-zero process exit as a final
			// marker in the tool text rather than a structured isError flag.
			status = "failed"
		}
	}
	t.emit(Event{Kind: EventToolOutput, ObservedAt: observed, InvocationID: update.ToolCallID,
		Status: status, Output: sanitizeDiagnostic(output)})
}

// dshRenderedExitCode reads the pwsh renderer's structured terminal marker.
// Command output before the final line is not interpreted as status text.
func dshRenderedExitCode(output string) int {
	line := strings.TrimSpace(output)
	if index := strings.LastIndexByte(line, '\n'); index >= 0 {
		line = strings.TrimSpace(line[index+1:])
	}
	const prefix = "[exit code:"
	if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, "]") {
		return 0
	}
	code, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, prefix), "]")))
	if err != nil || code <= 0 {
		return 0
	}
	return code
}

func (t *dshTurn) permission(frame acpFrame) {
	defer func() {
		t.permissionMu.Lock()
		t.pendingPermissions--
		t.permissionMu.Unlock()
	}()
	var request struct {
		SessionID string              `json:"sessionId"`
		ToolCall  dshACPSessionUpdate `json:"toolCall"`
		Options   []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	if json.Unmarshal(frame.Params, &request) != nil {
		t.denyPermission()
		_ = t.proc.conn.respondError(frame.ID, -32602, "invalid permission request")
		return
	}
	t.mu.Lock()
	sessionID := t.sessionID
	t.mu.Unlock()
	if request.SessionID != "" && request.SessionID != sessionID {
		t.denyPermission()
		_ = t.proc.conn.respondError(frame.ID, -32602, "permission session mismatch")
		return
	}
	allow := false
	if reviewer := t.spec.PermissionReviewer; reviewer != nil {
		input := redact.InputMap(antigravityInput(request.ToolCall.RawInput))
		name := dshToolName(request.ToolCall)
		tool, _ := dshPermissionTool(name, input)
		review := toolReview("dsh", name, request.ToolCall.Kind == "execute" || tool == "Bash" || tool == "PowerShell", input, t.spec.Dir)
		verdict := reviewer.Review(t.runCtx, review)
		allow = verdict.Decision == permission.Allow
	}
	if !allow {
		t.denyPermission()
		t.rejectPermission(frame, request.Options)
		return
	}
	for _, option := range request.Options {
		if option.Kind == "allow_once" {
			_ = t.proc.conn.respond(frame.ID, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": option.OptionID}})
			return
		}
	}
	t.denyPermission()
	t.rejectPermission(frame, request.Options)
}

func (t *dshTurn) denyPermission() {
	t.permissionMu.Lock()
	t.permissionDenied = true
	t.permissionMu.Unlock()
}

func (t *dshTurn) waitPermissions(ctx context.Context) error {
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		t.permissionMu.Lock()
		pending := t.pendingPermissions
		t.permissionMu.Unlock()
		if pending == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func (t *dshTurn) rejectPermission(frame acpFrame, options []struct {
	OptionID string `json:"optionId"`
	Kind     string `json:"kind"`
}) {
	for _, option := range options {
		if option.Kind == "reject_once" {
			_ = t.proc.conn.respond(frame.ID, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": option.OptionID}})
			return
		}
	}
	_ = t.proc.conn.respond(frame.ID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
}

func dshToolName(update dshACPSessionUpdate) string {
	if update.Title != "" {
		return update.Title
	}
	if update.Kind != "" {
		return update.Kind
	}
	return "tool"
}

func dshToolActivity(name, kind string) string {
	switch strings.ToLower(name) {
	case "pwsh", "powershell", "bash", "shell", "run_command", "terminal":
		return ActivityCommand
	case "read", "read_file", "read_image":
		return ActivityRead
	case "write", "edit", "apply_patch":
		return ActivityFileChange
	case "grep", "glob", "search":
		return ActivitySearch
	case "fetch", "web_fetch":
		return ActivityBrowse
	}
	return antigravityActivity(kind)
}

func dshPermissionTool(name string, input map[string]any) (string, string) {
	command, _ := input["command"].(string)
	switch strings.ToLower(name) {
	case "pwsh", "powershell":
		return "PowerShell", command
	case "bash", "shell", "run_command", "terminal":
		return "Bash", command
	default:
		return name, command
	}
}

func dshPromptWithInstructions(instructions, prompt string) string {
	return "<linger_system_instructions>\n" + strings.TrimSpace(instructions) +
		"\n</linger_system_instructions>\n\n" + prompt
}
