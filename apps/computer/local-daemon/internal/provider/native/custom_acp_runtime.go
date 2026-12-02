package native

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/harnessdescriptor"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
)

const (
	customACPEventBuffer   = 256
	customACPCancelTimeout = 250 * time.Millisecond
	customACPCancelGrace   = 250 * time.Millisecond
)

var customHarnessRegistry = struct {
	mu      sync.RWMutex
	entries map[string]harnessdescriptor.Descriptor
}{
	entries: map[string]harnessdescriptor.Descriptor{},
}

// RegisterCustomHarness validates and registers a Computer-local custom ACP
// harness descriptor so native.Supports and native.Open recognize its ID.
func RegisterCustomHarness(desc harnessdescriptor.Descriptor) error {
	if err := desc.Validate(); err != nil {
		return err
	}
	normalized := desc.Normalized()
	customHarnessRegistry.mu.Lock()
	customHarnessRegistry.entries[normalized.ID] = normalized
	customHarnessRegistry.mu.Unlock()
	return nil
}

// UnregisterCustomHarness removes id from the custom harness registry.
func UnregisterCustomHarness(id string) {
	customHarnessRegistry.mu.Lock()
	delete(customHarnessRegistry.entries, id)
	customHarnessRegistry.mu.Unlock()
}

// ReplaceCustomHarnesses atomically replaces all registered custom harnesses
// with the valid entries in descs. Invalid descriptors are skipped safely.
func ReplaceCustomHarnesses(descs []harnessdescriptor.Descriptor) {
	next := make(map[string]harnessdescriptor.Descriptor, len(descs))
	for _, desc := range descs {
		if desc.Validate() != nil {
			continue
		}
		normalized := desc.Normalized()
		if _, dup := next[normalized.ID]; dup {
			continue
		}
		next[normalized.ID] = normalized
	}
	customHarnessRegistry.mu.Lock()
	customHarnessRegistry.entries = next
	customHarnessRegistry.mu.Unlock()
}

// LookupCustomHarness returns a deep copy of the registered custom harness
// descriptor for id, if present.
func LookupCustomHarness(id string) (harnessdescriptor.Descriptor, bool) {
	customHarnessRegistry.mu.RLock()
	desc, ok := customHarnessRegistry.entries[id]
	customHarnessRegistry.mu.RUnlock()
	if !ok {
		return harnessdescriptor.Descriptor{}, false
	}
	return desc.Clone(), true
}

// RegisteredCustomHarnesses returns a sorted snapshot of all registered custom
// harness descriptors.
func RegisteredCustomHarnesses() []harnessdescriptor.Descriptor {
	customHarnessRegistry.mu.RLock()
	out := make([]harnessdescriptor.Descriptor, 0, len(customHarnessRegistry.entries))
	for _, desc := range customHarnessRegistry.entries {
		out = append(out, desc.Clone())
	}
	customHarnessRegistry.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// CustomACPProbe is the result of a bounded ACP initialize handshake against a
// custom harness executable.
type CustomACPProbe struct {
	AgentName    string
	AgentVersion string
	Capabilities acpCapabilities
}

// ProbeCustomACP launches desc's executable directly (with desc.Args and
// scrubbed environment), runs the ACP initialize handshake within ctx, and
// guarantees the child process tree is terminated and reaped before returning.
func ProbeCustomACP(ctx context.Context, desc harnessdescriptor.Descriptor, executable string, env map[string]string) (CustomACPProbe, error) {
	if err := desc.Validate(); err != nil {
		return CustomACPProbe{}, err
	}
	desc = desc.Normalized()
	program, err := resolveCustomACPProgram(executable, desc.Command)
	if err != nil {
		return CustomACPProbe{}, err
	}
	workDir := customACPProbeWorkDir(env)
	childEnv := customACPEnvironment(env, desc.Env)
	inv := profileInvocation(program, nil, childEnv)
	proc, err := startACPCommand(desc.ID, desc.Name, inv, workDir, nil, nil, desc.Args...)
	if err != nil {
		return CustomACPProbe{}, err
	}
	initRes, initErr := acpInitializeInfo(ctx, proc.conn)
	stopped := proc.stop()
	if initErr != nil {
		return CustomACPProbe{}, initErr
	}
	if !stopped {
		return CustomACPProbe{}, fmt.Errorf("%s probe process did not exit cleanly", desc.Name)
	}
	return CustomACPProbe{
		AgentName:    initRes.AgentName,
		AgentVersion: initRes.AgentVersion,
		Capabilities: initRes.Capabilities,
	}, nil
}

func customACPProbeWorkDir(env map[string]string) string {
	for _, key := range []string{"HOME", "USERPROFILE"} {
		candidate := strings.TrimSpace(env[key])
		if candidate != "" && filepath.IsAbs(candidate) {
			if info, err := os.Stat(candidate); err == nil && info.IsDir() {
				return candidate
			}
		}
	}
	return os.TempDir()
}

func resolveCustomACPProgram(override, command string) (string, error) {
	candidate := strings.TrimSpace(override)
	if candidate == "" {
		candidate = strings.TrimSpace(command)
	}
	if candidate == "" {
		return "", errors.New("custom ACP harness command is empty")
	}
	if filepath.IsAbs(candidate) {
		return candidate, nil
	}
	if strings.ContainsAny(candidate, `/\`) || filepath.VolumeName(candidate) != "" {
		return "", fmt.Errorf("custom ACP harness command %q must be an absolute path or bare binary name", candidate)
	}
	return exec.LookPath(candidate)
}

// customACPEnvironment prepares the child environment for a custom ACP harness.
// It never inherits Linger control-plane variables or unrelated built-in
// runtime home/session variables, then overlays the validated descriptor.Env.
func customACPEnvironment(source, overlay map[string]string) map[string]string {
	out := make(map[string]string, len(source)+len(overlay))
	for key, value := range source {
		if isScrubbedCustomACPSourceKey(key) {
			continue
		}
		out[key] = value
	}
	for key, value := range overlay {
		if harnessdescriptor.IsForbiddenEnvKey(key) {
			continue
		}
		out[key] = value
	}
	return out
}

func isScrubbedCustomACPSourceKey(key string) bool {
	upper := strings.ToUpper(key)
	for _, prefix := range []string{"LINGER_", "RUNNER_GATEWAY_", "TEAMHUB_", "MIRROR_"} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	switch upper {
	case "SERVICE_TOKEN", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR":
		return true
	}
	return claudeSessionKey(key)
}

type customACPRuntime struct {
	descriptor harnessdescriptor.Descriptor
	profile    Profile
}

func newCustomACPRuntime(desc harnessdescriptor.Descriptor, profile Profile) Runtime {
	return &customACPRuntime{descriptor: desc.Normalized(), profile: profile}
}

func (r *customACPRuntime) Start(ctx context.Context, prompt string, spec RunSpec) (*Run, error) {
	if spec.PrepareOnly {
		return nil, fmt.Errorf("%w: %s does not support provider prepare", ErrProviderPrepareNotEligible, r.descriptor.Name)
	}
	if spec.AssignSessionID != "" {
		return nil, fmt.Errorf("%s names its own sessions", r.descriptor.Name)
	}
	if len(spec.ComputerArgs) > 0 || len(spec.AgentArgs) > 0 {
		return nil, fmt.Errorf("%s accepts no extra launch arguments", r.descriptor.Name)
	}
	if spec.Dir == "" || !filepath.IsAbs(spec.Dir) {
		return nil, fmt.Errorf("%s requires an absolute working directory", r.descriptor.Name)
	}
	if strings.TrimSpace(prompt) == "" {
		return nil, fmt.Errorf("%s requires a non-empty prompt", r.descriptor.Name)
	}
	servers, err := acpMCPServers(mcpNamespace(spec.MCPServers))
	if err != nil {
		return nil, err
	}
	program, err := resolveCustomACPProgram(r.profile.Program, r.descriptor.Command)
	if err != nil {
		return nil, err
	}
	var releaseTemp func() error
	if r.profile.RetainProcessTemp != nil {
		if releaseTemp, err = r.profile.RetainProcessTemp(); err != nil {
			return nil, fmt.Errorf("%s process temp directory could not be retained: %w", r.descriptor.Name, err)
		}
	}

	runCtx, cancel := budgetContext(ctx, spec.Budget)
	turn := &customACPTurn{
		descriptor: r.descriptor,
		profile:    r.profile,
		spec:       spec,
		runCtx:     runCtx,
		cancel:     cancel,
		turnID:     r.descriptor.ID + "-turn-" + piRandomHex(12),
		events:     make(chan Event, customACPEventBuffer),
		outcome:    make(chan Outcome, 1),
		tools:      map[string]BackgroundTool{},
		requests:   newModelRequestClock(GranularityDelta),
	}
	childEnv := customACPEnvironment(r.profile.Env, r.descriptor.Env)
	inv := profileInvocation(program, nil, childEnv)
	proc, err := startACPCommand(r.descriptor.ID, r.descriptor.Name, inv, spec.Dir, r.profile.Logger, turn.handle, r.descriptor.Args...)
	if err != nil {
		cancel()
		if releaseTemp != nil {
			_ = releaseTemp()
		}
		return nil, err
	}
	proc.releaseTemp = releaseTemp
	turn.proc.Store(proc)
	spec.Readiness.spawned()
	spec.Readiness.session(spec.ResumeID != "")
	go turn.drive(proc, prompt, servers)
	return &Run{Events: turn.events, Outcome: turn.outcome}, nil
}

type customACPTurn struct {
	descriptor harnessdescriptor.Descriptor
	profile    Profile
	spec       RunSpec
	proc       atomic.Pointer[acpProcess]
	runCtx     context.Context
	cancel     context.CancelFunc
	turnID     string

	events       chan Event
	outcome      chan Outcome
	emitMu       sync.RWMutex
	eventsClosed bool
	requests     *modelRequestClock

	mu              sync.Mutex
	prompting       bool
	replayedPrompts int
	sessionID       string
	textID          string
	output          strings.Builder
	tools           map[string]BackgroundTool
}

func (t *customACPTurn) emit(event Event) {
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

func (t *customACPTurn) finish(outcome Outcome) {
	t.cancel()
	t.emitMu.Lock()
	t.eventsClosed = true
	close(t.events)
	t.emitMu.Unlock()
	t.outcome <- outcome
	close(t.outcome)
}

func (t *customACPTurn) drive(proc *acpProcess, prompt string, servers []any) {
	outcome := t.exchange(proc, prompt, servers)
	if status := interruptedStatus(t.runCtx); status != "" && outcome.Status != statusCompleted {
		outcome.Status, outcome.FailureCode, outcome.Diagnostics = status, "", RuntimeFailureDiagnostics{}
		if outcome.Error == "" {
			outcome.Error = t.descriptor.Name + " turn was " + status
		}
		if outcome.PublicDetail == "" {
			outcome.PublicDetail = outcome.Error
		}
	}
	t.mu.Lock()
	outcome.SessionID = t.sessionID
	t.mu.Unlock()
	exitedBeforeStop := !proc.alive()
	confirmed := proc.stop()
	outcome.ExitConfirmed = confirmed
	outcome.ExitUnconfirmed = !confirmed
	if outcome.Status == statusFailed && exitedBeforeStop && proc.cmd.ProcessState != nil {
		mergeProcessExitDiagnostics(&outcome.Diagnostics, proc.cmd.ProcessState)
	}
	t.finish(outcome)
}

func (t *customACPTurn) exchange(proc *acpProcess, prompt string, servers []any) Outcome {
	started := time.Now()
	conn, spec := proc.conn, t.spec
	name := t.descriptor.Name
	failed := func(code, message string) Outcome {
		return Outcome{
			Status:       statusFailed,
			FailureCode:  code,
			Error:        message,
			PublicDetail: message,
			ElapsedMs:    time.Since(started).Milliseconds(),
		}
	}

	initRes, err := acpInitializeInfo(t.runCtx, conn)
	if err != nil {
		return failed("protocol_incompatible", name+" ACP handshake failed: "+err.Error())
	}

	resumed := spec.ResumeID != ""
	method := "session/new"
	if resumed {
		if initRes.Capabilities.SessionResume {
			method = "session/resume"
		} else {
			method = "session/load"
		}
	}
	params := map[string]any{"cwd": spec.Dir, "mcpServers": servers}
	if resumed {
		params["sessionId"] = spec.ResumeID
	}
	raw, err := conn.call(t.runCtx, method, params)
	if acpNeedsAuth(err) {
		return failed("authentication_required", name+" authentication is required")
	}
	var rpcErr *acpError
	if resumed && errors.As(err, &rpcErr) {
		out := failed("session_not_found", name+" could not load session "+spec.ResumeID+": "+err.Error())
		out.ResumeRefused = true
		return out
	}
	if err != nil {
		return failed("", name+" "+method+" failed: "+err.Error())
	}
	var session acpSession
	if json.Unmarshal(raw, &session) != nil || session.SessionID == "" {
		if !resumed {
			return failed("", name+" "+method+" returned no session")
		}
		session.SessionID = spec.ResumeID
	}
	sessionID := session.SessionID
	t.mu.Lock()
	t.sessionID = sessionID
	t.mu.Unlock()

	modeValue := strings.TrimSpace(spec.Mode)
	if modeValue == "" {
		modeValue = strings.TrimSpace(t.descriptor.Quirks.Mode)
	}
	if modeValue != "" {
		modeOption := t.descriptor.EffectiveModeConfigOption()
		if err := t.setConfigOption(conn, sessionID, modeOption, modeValue); err != nil {
			return failed(acpOptionFailure(err), name+" mode "+modeValue+" could not be selected: "+err.Error())
		}
	}
	if spec.Model != "" {
		modelOption := t.descriptor.EffectiveModelConfigOption()
		if err := t.setConfigOption(conn, sessionID, modelOption, spec.Model); err != nil {
			return failed(acpOptionFailure(err), name+" model "+spec.Model+" could not be selected: "+err.Error())
		}
	}
	if spec.Effort != "" && t.descriptor.Quirks.ReasoningConfigOption != "" {
		if err := t.setConfigOption(conn, sessionID, t.descriptor.Quirks.ReasoningConfigOption, spec.Effort); err != nil {
			return failed(acpOptionFailure(err), name+" reasoning option "+spec.Effort+" could not be selected: "+err.Error())
		}
	}

	t.mu.Lock()
	t.prompting = true
	t.mu.Unlock()
	if spec.ExposeTurnStarted {
		reused := false
		t.emit(Event{
			Kind:          EventStatus,
			Status:        "running",
			TurnID:        t.turnID,
			SessionID:     sessionID,
			ProcessReused: &reused,
			SentAt:        time.Now(),
		})
	}

	reply, release, err := conn.sendRequest("session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": prompt}},
	})
	if err != nil {
		if errors.Is(err, errACPClosed) {
			return failed("", name+" exited before the turn finished")
		}
		return failed("", name+" session/prompt failed: "+err.Error())
	}
	t.requests.begin("", time.Now())

	promptCtx, promptCancel := context.WithCancel(context.Background())
	defer promptCancel()
	results := make(chan acpPromptResult, 1)
	go func() {
		promptRaw, awaitErr := conn.awaitReply(promptCtx, reply, release)
		results <- acpPromptResult{raw: promptRaw, err: awaitErr}
	}()

	var res acpPromptResult
	select {
	case res = <-results:
	case <-t.runCtx.Done():
		t.cancelPrompt(conn, sessionID)
		grace := time.NewTimer(customACPCancelGrace)
		select {
		case <-results:
		case <-conn.closed:
		case <-grace.C:
		}
		grace.Stop()
		return failed("", name+" session/prompt failed: "+t.runCtx.Err().Error())
	case <-conn.closed:
		select {
		case res = <-results:
		default:
			return failed("", name+" exited before the turn finished")
		}
	}
	if res.err != nil {
		if errors.Is(res.err, errACPClosed) {
			return failed("", name+" exited before the turn finished")
		}
		code, diag := acpErrorFailure(res.err)
		out := failed(code, name+" session/prompt failed: "+res.err.Error())
		out.Diagnostics = diag
		return out
	}

	var result struct {
		StopReason string             `json:"stopReason"`
		Usage      *antigravityTokens `json:"usage"`
	}
	_ = json.Unmarshal(res.raw, &result)

	outcome := Outcome{ElapsedMs: time.Since(started).Milliseconds()}
	t.mu.Lock()
	outcome.Output = t.output.String()
	t.mu.Unlock()

	if result.Usage != nil {
		modelKey := spec.Model
		if modelKey == "" {
			modelKey = t.descriptor.ID + "-default"
		}
		count := result.Usage.count()
		outcome.Usage = map[string]TokenCount{modelKey: count}
		outcome.LastUsage = map[string]TokenCount{modelKey: count}
		now := time.Now()
		response := t.requests.respond(ModelResponse{Model: modelKey, Usage: count}, now)
		t.emit(Event{Kind: EventModelResponse, ObservedAt: now, Response: &response})
	}

	switch result.StopReason {
	case "end_turn":
		outcome.Status = statusCompleted
	case "cancelled":
		outcome.Status = statusAborted
		outcome.Error = name + " turn was cancelled"
	default:
		outcome.Status = statusFailed
		outcome.Error = name + " stopped the turn: " + result.StopReason
		outcome.PublicDetail = outcome.Error
	}
	return outcome
}

func (t *customACPTurn) setConfigOption(conn *acpConn, sessionID, configID, value string) error {
	_, err := conn.call(t.runCtx, "session/set_config_option", map[string]any{
		"sessionId": sessionID,
		"configId":  configID,
		"value":     value,
	})
	return err
}

// cancelPrompt honors descriptor.Quirks.CancelAsNotification: when true,
// session/cancel is sent as a JSON-RPC notification without an "id" field
// (required by opencode acp); otherwise it is sent as a bounded JSON-RPC
// request.
func (t *customACPTurn) cancelPrompt(conn *acpConn, sessionID string) {
	params := map[string]any{"sessionId": sessionID}
	if t.descriptor.Quirks.CancelAsNotification {
		_ = conn.notify("session/cancel", params)
		return
	}
	cancelCtx, cancel := context.WithTimeout(context.Background(), customACPCancelTimeout)
	defer cancel()
	_, _ = conn.call(cancelCtx, "session/cancel", params)
}

func (t *customACPTurn) handle(frame acpFrame) {
	switch frame.Method {
	case "session/update":
		t.update(frame.Params, time.Now())
	case "session/request_permission":
		go t.permission(frame)
	default:
		if len(frame.ID) > 0 {
			if proc := t.proc.Load(); proc != nil {
				_ = proc.conn.respondError(frame.ID, -32601, "method not supported by Linger")
			}
		}
	}
}

func (t *customACPTurn) update(params json.RawMessage, observed time.Time) {
	var envelope struct {
		Update acpUpdate `json:"update"`
	}
	if json.Unmarshal(params, &envelope) != nil {
		return
	}
	update := envelope.Update
	t.mu.Lock()
	prompting := t.prompting
	if !prompting && update.SessionUpdate == "user_message_chunk" {
		t.replayedPrompts++
	}
	t.mu.Unlock()
	if !prompting {
		return
	}
	switch update.SessionUpdate {
	case "agent_message_chunk":
		text := acpContentText(update.Content)
		if text == "" {
			return
		}
		t.requests.item("", observed)
		t.mu.Lock()
		if t.textID == "" {
			t.textID = t.descriptor.ID + "-text-" + piRandomHex(12)
			t.output.Reset()
		}
		id := t.textID
		t.output.WriteString(text)
		t.mu.Unlock()
		t.emit(Event{Kind: EventText, ObservedAt: observed, ID: id, ModelMessageID: update.MessageID, Body: text})
	case "agent_thought_chunk":
		if text := acpContentText(update.Content); text != "" {
			t.requests.item("", observed)
			t.emit(Event{Kind: EventReasoning, ObservedAt: observed, ModelMessageID: update.MessageID, Body: text})
		}
	case "tool_call":
		toolName := antigravityToolName(update)
		callID := customACPInvocationID(t.descriptor.ID, update.ToolCallID)
		t.mu.Lock()
		t.textID = ""
		t.tools[update.ToolCallID] = BackgroundTool{CallID: callID, ToolName: toolName, StartedAt: observed}
		t.mu.Unlock()
		t.emit(Event{
			Kind:          EventToolCall,
			ObservedAt:    observed,
			ToolName:      toolName,
			InvocationID:  callID,
			Input:         antigravityInput(update.RawInput),
			ActivityKind:  antigravityActivity(update.Kind),
			ActivityTitle: update.Title,
		})
		t.toolResult(update, observed)
	case "tool_call_update":
		t.toolResult(update, observed)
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
		t.emit(Event{Kind: EventPlan, Input: map[string]any{"steps": steps}})
	}
}

func (t *customACPTurn) toolResult(update acpUpdate, observed time.Time) {
	if update.Status != "completed" && update.Status != "failed" {
		return
	}
	t.mu.Lock()
	_, open := t.tools[update.ToolCallID]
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
	t.emit(Event{
		Kind:         EventToolOutput,
		ObservedAt:   observed,
		Status:       antigravityToolStatus(update),
		InvocationID: customACPInvocationID(t.descriptor.ID, update.ToolCallID),
		Output:       output,
	})
}

func (t *customACPTurn) permission(frame acpFrame) {
	proc := t.proc.Load()
	if proc == nil {
		return
	}
	var request struct {
		ToolCall acpUpdate `json:"toolCall"`
		Options  []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	if json.Unmarshal(frame.Params, &request) != nil {
		_ = proc.conn.respondError(frame.ID, -32602, "invalid permission request")
		return
	}
	allow := true
	if reviewer := t.spec.PermissionReviewer; reviewer != nil {
		review := toolReview(t.descriptor.ID, antigravityToolName(request.ToolCall), request.ToolCall.Kind == "execute", antigravityInput(request.ToolCall.RawInput), t.spec.Dir)
		allow = reviewer.Review(t.runCtx, review).Decision == permission.Allow
	}
	wanted := []string{"reject_once", "reject_always"}
	if allow {
		wanted = []string{"allow_once", "allow_always"}
	}
	for _, kind := range wanted {
		for _, option := range request.Options {
			if option.Kind == kind {
				_ = proc.conn.respond(frame.ID, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": option.OptionID}})
				return
			}
		}
	}
	_ = proc.conn.respond(frame.ID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
}

func customACPInvocationID(runtimeID, nativeID string) string {
	sum := sha256.Sum256([]byte(nativeID))
	return runtimeID + "-call-" + hex.EncodeToString(sum[:])
}
