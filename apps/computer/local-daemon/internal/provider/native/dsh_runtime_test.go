package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
)

func TestDSHRuntimeHandshakeEventsCompletionAndHome(t *testing.T) {
	inv, record := dshFixtureInvocation(t, "normal")
	dir := t.TempDir()
	home := filepath.Join(t.TempDir(), "dsh-home")
	run, err := newDSHRuntime(Profile{Program: inv.Program, Env: map[string]string{
		dshFakeEnv: "1", dshFakeModeEnv: "normal", dshFakeRecordEnv: record,
		"DSH_HOME": home, "DSH_PROFILE": "acp", "DSH_PERMISSION_MODE": "read-only",
	}}).Start(t.Context(), "hello", RunSpec{
		Dir: dir, RuntimeHome: filepath.Join(t.TempDir(), "owner-home"),
		SystemPrompt: "Follow the Room instructions.", ExposeTurnStarted: true,
		MCPServers: json.RawMessage(`{"mcpServers":{"local":{"command":"tool","args":["--stdio"],"env":{"A":"1"}}}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	events, outcome := drainDSH(t, run)
	if outcome.Status != statusCompleted || outcome.Output != " world" || !outcome.ExitConfirmed {
		t.Fatalf("outcome = %+v", outcome)
	}
	if outcome.SessionID == "" || len(outcome.SessionID) != 36 {
		t.Fatalf("session id = %q", outcome.SessionID)
	}
	if len(events) == 0 || events[0].Kind != EventStatus || events[0].SessionID != outcome.SessionID || events[0].TurnID == "" {
		t.Fatalf("first event = %+v", events[0])
	}
	var sawThinking, sawText, sawCall, sawResult bool
	for _, event := range events {
		switch event.Kind {
		case EventReasoning:
			sawThinking = event.Body == "thinking"
		case EventText:
			sawText = sawText || event.Body == "Hello" || event.Body == " world"
		case EventToolCall:
			sawCall = event.ToolName == "pwsh" && event.ActivityKind == ActivityCommand && event.Input["command"] == "Get-Date"
		case EventToolOutput:
			sawResult = event.InvocationID != "" && event.Status == "completed" && strings.Contains(event.Output, "tool output")
		}
	}
	if !sawThinking || !sawText || !sawCall || !sawResult {
		t.Fatalf("event projection incomplete: thinking=%v text=%v call=%v result=%v", sawThinking, sawText, sawCall, sawResult)
	}
	requests := dshFixtureRequests(t, record)
	prompts := dshMethodRequests(requests, "session/prompt")
	if len(prompts) != 1 {
		t.Fatalf("prompt requests = %d", len(prompts))
	}
	params, _ := prompts[0]["params"].(map[string]any)
	prompt := params["prompt"].([]any)
	text := prompt[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "hello") || !strings.Contains(text, "Follow the Room instructions.") {
		t.Fatalf("prompt lost input or system fallback: %q", text)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("configured DSH_HOME unexpectedly replaced: %v", err)
	}
}

func TestDSHRuntimeUsesLastAssistantMessageAsResult(t *testing.T) {
	inv, _ := dshFixtureInvocation(t, "multi-message")
	run, err := newDSHRuntime(Profile{Program: inv.Program, Env: environmentMapFromInvocation(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	events, outcome := drainDSH(t, run)
	if outcome.Status != statusCompleted || outcome.Output != "Done" {
		t.Fatalf("outcome = %+v", outcome)
	}
	var textIDs []string
	for _, event := range events {
		if event.Kind == EventText {
			textIDs = append(textIDs, event.ID)
		}
	}
	if len(textIDs) != 2 || textIDs[0] == textIDs[1] {
		t.Fatalf("assistant messages shared one stream identity: %v", textIDs)
	}
}

func TestDSHRuntimeCompletesWhenPromptResponseAndExitRace(t *testing.T) {
	inv, _ := dshFixtureInvocation(t, "prompt-exit")
	for attempt := 0; attempt < 20; attempt++ {
		run, err := newDSHRuntime(Profile{Program: inv.Program, Env: environmentMapFromInvocation(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		_, outcome := drainDSH(t, run)
		if outcome.Status != statusCompleted || outcome.Output != "Hello" {
			t.Fatalf("attempt %d outcome = %+v", attempt, outcome)
		}
	}
}

func TestDSHRuntimeResumeAcceptsConfigOptionsWithoutSessionID(t *testing.T) {
	inv, record := dshFixtureInvocation(t, "resume-no-id")
	const resumedID = "11111111-1111-4111-8111-111111111111"
	run, err := newDSHRuntime(Profile{Program: inv.Program, Env: environmentMapFromInvocation(inv)}).Start(t.Context(), "continue", RunSpec{
		Dir: t.TempDir(), ResumeID: resumedID, ResumeRequired: true, ExposeTurnStarted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	events, outcome := drainDSH(t, run)
	if outcome.Status != statusCompleted || outcome.SessionID != resumedID {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(events) == 0 || events[0].SessionID != resumedID {
		t.Fatalf("resumed checkpoint = %+v", events)
	}
	requests := dshFixtureRequests(t, record)
	if len(dshMethodRequests(requests, "session/new")) != 0 {
		t.Fatalf("resume fell back to a new session: %v", requests)
	}
}

func TestDSHRuntimeRejectsDifferentResumedIdentity(t *testing.T) {
	inv, record := dshFixtureInvocation(t, "resume-mismatch")
	_, err := newDSHRuntime(Profile{Program: inv.Program, Env: environmentMapFromInvocation(inv)}).Start(t.Context(), "continue", RunSpec{
		Dir: t.TempDir(), ResumeID: "11111111-1111-4111-8111-111111111111", ResumeRequired: true,
	})
	var startErr *DSHStartError
	if !errors.As(err, &startErr) || startErr.Code != "session_not_found" || !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("start error = %v", err)
	}
	requests := dshFixtureRequests(t, record)
	if len(dshMethodRequests(requests, "session/new")) != 0 || len(dshMethodRequests(requests, "session/prompt")) != 0 {
		t.Fatalf("identity mismatch fell back to a new session: %v", requests)
	}
}

func TestDSHRuntimeMapsReasoningEffortAndModel(t *testing.T) {
	inv, record := dshFixtureInvocation(t, "normal")
	run, err := newDSHRuntime(Profile{Program: inv.Program, TempBase: t.TempDir(), Env: map[string]string{
		dshFakeEnv: "1", dshFakeModeEnv: "normal", dshFakeRecordEnv: record, "DSH_PERMISSION_MODE": "read-only",
	}}).Start(t.Context(), "hello", RunSpec{
		Dir: t.TempDir(), Model: `["deepseek-official","deepseek-v4-pro"]`, Effort: "max",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainDSH(t, run)
	if outcome.Status != statusCompleted {
		t.Fatalf("outcome = %+v", outcome)
	}
	var got []string
	for _, request := range dshMethodRequests(dshFixtureRequests(t, record), "session/set_config_option") {
		params := request["params"].(map[string]any)
		got = append(got, params["configId"].(string)+"="+params["value"].(string))
	}
	want := []string{`model=["deepseek-official","deepseek-v4-pro"]`, "reasoning_effort=max"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("config calls = %v, want %v", got, want)
	}
}

func TestDSHModelPatchSelectsRequestedRoute(t *testing.T) {
	patch, release, err := prepareDSHModelPatch(`["deepseek-account","deepseek-v4-pro"]`, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	content, err := os.ReadFile(patch)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`- id: acp`, `provider: "deepseek-account"`, `model: "deepseek-v4-pro"`} {
		if !strings.Contains(string(content), want) {
			t.Fatalf("model patch missing %q: %s", want, content)
		}
	}
	inv := AppendDSHPatch(DSHInvocation("dsh", map[string]string{"DSH_PROFILE": "acp"}), patch)
	if len(inv.Leading) < 4 || inv.Leading[len(inv.Leading)-4] != "--patch" || inv.Leading[len(inv.Leading)-3] != patch {
		t.Fatalf("model patch was not appended before the profile: %v", inv.Leading)
	}
}

func TestDSHRuntimeKeepsProviderOverlayWithoutRuntimeHome(t *testing.T) {
	inv, record := dshFixtureInvocation(t, "normal")
	patch := filepath.Join(t.TempDir(), "providers.yml")
	writeDSHFixture(t, patch, `- id: llm-pi-ai
  config:
    providers:
      qiniuyun:
        models:
          - id: qiniu-chat
`)
	run, err := newDSHRuntime(Profile{Program: inv.Program, TempBase: t.TempDir(), Env: map[string]string{
		dshFakeEnv: "1", dshFakeModeEnv: "normal", dshFakeRecordEnv: record,
		"DSH_PERMISSION_MODE": "read-only", DSHProviderPatchEnv: patch,
	}}).Start(t.Context(), "hello", RunSpec{
		Dir: t.TempDir(), Model: `["qiniuyun","qiniu-chat"]`, Effort: "low",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainDSH(t, run)
	if outcome.Status != statusCompleted {
		t.Fatalf("outcome = %+v", outcome)
	}
	for _, request := range dshMethodRequests(dshFixtureRequests(t, record), "session/set_config_option") {
		params := request["params"].(map[string]any)
		if params["configId"] == "reasoning_effort" {
			t.Fatalf("provider overlay was lost without RuntimeHome: %v", request)
		}
	}
}

func TestDSHRuntimeDefaultModelUsesProviderReasoningFilter(t *testing.T) {
	inv, record := dshFixtureInvocation(t, "normal")
	patch := filepath.Join(t.TempDir(), "providers.yml")
	writeDSHFixture(t, patch, `- id: llm-pi-ai
  config:
    providers:
      deepseek-official:
        models:
          - id: deepseek-v4-flash
`)
	run, err := newDSHRuntime(Profile{Program: inv.Program, TempBase: t.TempDir(), Env: map[string]string{
		dshFakeEnv: "1", dshFakeModeEnv: "normal", dshFakeRecordEnv: record,
		"DSH_PERMISSION_MODE": "read-only", "DSH_PATCH_PATH": patch,
	}}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), Effort: "low"})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainDSH(t, run)
	if outcome.Status != statusCompleted {
		t.Fatalf("outcome = %+v", outcome)
	}
	for _, request := range dshMethodRequests(dshFixtureRequests(t, record), "session/set_config_option") {
		params := request["params"].(map[string]any)
		if params["configId"] == "reasoning_effort" {
			t.Fatalf("default model bypassed provider reasoning filter: %v", request)
		}
	}
}

func TestDSHRuntimeStopHookContinuesOnce(t *testing.T) {
	inv, record := dshFixtureInvocation(t, "normal")
	calls := 0
	stop := func(context.Context, StopHookRequest) StopHookDecision {
		calls++
		if calls == 1 {
			return StopHookDecision{Action: "block", Reason: "Send the Room reply."}
		}
		return StopHookDecision{Action: "allow"}
	}
	run, err := newDSHRuntime(Profile{Program: inv.Program, Env: environmentMapFromInvocation(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), StopHook: stop})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainDSH(t, run)
	if outcome.Status != statusCompleted || calls != 2 {
		t.Fatalf("outcome = %+v, stop hook calls = %d", outcome, calls)
	}
	prompts := dshMethodRequests(dshFixtureRequests(t, record), "session/prompt")
	if len(prompts) != 2 {
		t.Fatalf("prompt count = %d, want 2", len(prompts))
	}
	params := prompts[1]["params"].(map[string]any)
	text := params["prompt"].([]any)[0].(map[string]any)["text"].(string)
	if text != "Send the Room reply." {
		t.Fatalf("continuation prompt = %q", text)
	}
}

func TestDSHRuntimeSkipsReasoningEffortForProviderModelWithoutReasoning(t *testing.T) {
	inv, record := dshFixtureInvocation(t, "normal")
	patch := filepath.Join(t.TempDir(), "providers.yml")
	writeDSHFixture(t, patch, `- id: llm-pi-ai
  config:
    providers:
      qiniuyun:
        models:
          - id: qiniu-chat
`)
	run, err := newDSHRuntime(Profile{Program: inv.Program, TempBase: t.TempDir(), Env: map[string]string{
		dshFakeEnv: "1", dshFakeModeEnv: "normal", dshFakeRecordEnv: record,
		"DSH_PERMISSION_MODE": "read-only", "DSH_PATCH_PATH": patch,
	}}).Start(t.Context(), "hello", RunSpec{
		Dir: t.TempDir(), Model: `["qiniuyun","qiniu-chat"]`, Effort: "low",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainDSH(t, run)
	if outcome.Status != statusCompleted {
		t.Fatalf("outcome = %+v", outcome)
	}
	for _, request := range dshMethodRequests(dshFixtureRequests(t, record), "session/set_config_option") {
		params := request["params"].(map[string]any)
		if params["configId"] == "reasoning_effort" {
			t.Fatalf("unsupported reasoning effort was sent: %#v", request)
		}
	}
}

func TestDSHRuntimeCancelReportsAborted(t *testing.T) {
	inv, _ := dshFixtureInvocation(t, "cancel")
	profileEnv := environmentMapFromInvocation(inv)
	run, err := newDSHRuntime(Profile{Program: inv.Program, Env: profileEnv}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	events, outcome := drainDSH(t, run)
	if outcome.Status != statusAborted || !outcome.ExitConfirmed {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(events) == 0 || events[len(events)-1].Kind != EventText || events[len(events)-1].Body != "partial" {
		t.Fatalf("events = %+v", events)
	}
}

func TestDSHRuntimePromptErrorIsSanitized(t *testing.T) {
	inv, _ := dshFixtureInvocation(t, "prompt-error")
	profileEnv := environmentMapFromInvocation(inv)
	run, err := newDSHRuntime(Profile{Program: inv.Program, Env: profileEnv}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainDSH(t, run)
	if outcome.Status != statusFailed || outcome.Error == "" || !outcome.ExitConfirmed {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestDSHRuntimeResumeRefusalDoesNotCreateSession(t *testing.T) {
	inv, record := dshFixtureInvocation(t, "resume-refused")
	run, err := newDSHRuntime(Profile{Program: inv.Program, Env: map[string]string{
		dshFakeEnv: "1", dshFakeModeEnv: "resume-refused", dshFakeRecordEnv: record, "DSH_PERMISSION_MODE": "read-only",
	}}).Start(t.Context(), "continue", RunSpec{Dir: t.TempDir(), ResumeID: "missing-session", ResumeRequired: true})
	if err != nil {
		var startErr *DSHStartError
		if !errors.As(err, &startErr) || startErr.Code != "session_not_found" || !errors.Is(err, ErrSessionNotFound) {
			t.Fatalf("start error = %v", err)
		}
		return
	}
	_, outcome := drainDSH(t, run)
	if outcome.Status != statusFailed || !outcome.ResumeRefused || outcome.FailureCode != "session_not_found" {
		t.Fatalf("outcome = %+v", outcome)
	}
	requests := dshFixtureRequests(t, record)
	if len(dshMethodRequests(requests, "session/new")) != 0 || len(dshMethodRequests(requests, "session/prompt")) != 0 {
		t.Fatalf("resume refusal fell back to a new session: %v", requests)
	}
}

func TestDSHRuntimePermissionIsFailClosedWithoutReviewer(t *testing.T) {
	inv, _ := dshFixtureInvocation(t, "permission")
	profileEnv := environmentMapFromInvocation(inv)
	run, err := newDSHRuntime(Profile{Program: inv.Program, Env: profileEnv}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainDSH(t, run)
	if outcome.Status != statusFailed {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestDSHRuntimePermissionReviewerDenies(t *testing.T) {
	inv, _ := dshFixtureInvocation(t, "permission")
	profileEnv := environmentMapFromInvocation(inv)
	reviewer := &permission.Reviewer{Requester: dshDenyRequester{}, Timeout: time.Second}
	run, err := newDSHRuntime(Profile{Program: inv.Program, Env: profileEnv}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), PermissionReviewer: reviewer})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainDSH(t, run)
	if outcome.Status != statusFailed {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestDSHPermissionRegisteredBeforePromptCompletion(t *testing.T) {
	var responses bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	turn := &dshTurn{
		proc:      &dshProcess{conn: newACPConn(&responses, nil)},
		runCtx:    ctx,
		sessionID: "session-1",
	}
	turn.handle(acpFrame{
		Method: "session/request_permission",
		Params: json.RawMessage(`{"sessionId":"session-1","toolCall":{"toolCallId":"call-1","title":"pwsh","kind":"other","rawInput":{"command":"Write-Output blocked"}},"options":[{"optionId":"reject-once","kind":"reject_once"}]}`),
	})
	// handle returns after registering the review, before the goroutine can
	// finish. A prompt result arriving now must still wait for that review.
	turn.permissionMu.Lock()
	pending := turn.pendingPermissions
	turn.permissionMu.Unlock()
	if pending != 1 {
		t.Fatalf("pending permissions = %d, want 1", pending)
	}
	deadline := time.After(2 * time.Second)
	for {
		turn.permissionMu.Lock()
		pending = turn.pendingPermissions
		denied := turn.permissionDenied
		turn.permissionMu.Unlock()
		if pending == 0 {
			if !denied {
				t.Fatal("review finished without marking the permission denied")
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("permission goroutine did not finish")
		case <-time.After(time.Millisecond):
		}
	}
	if !strings.Contains(responses.String(), `"optionId":"reject-once"`) {
		t.Fatalf("deny response = %s", responses.String())
	}
}

func TestDSHMalformedPermissionMarksDenied(t *testing.T) {
	var responses bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	turn := &dshTurn{proc: &dshProcess{conn: newACPConn(&responses, nil)}, runCtx: ctx}
	turn.handle(acpFrame{Method: "session/request_permission", Params: json.RawMessage(`{`)})
	deadline := time.After(2 * time.Second)
	for {
		turn.permissionMu.Lock()
		pending, denied := turn.pendingPermissions, turn.permissionDenied
		turn.permissionMu.Unlock()
		if pending == 0 {
			if !denied {
				t.Fatal("malformed permission did not mark the turn denied")
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("malformed permission goroutine did not finish")
		case <-time.After(time.Millisecond):
		}
	}
	if !strings.Contains(responses.String(), "invalid permission request") {
		t.Fatalf("response = %s", responses.String())
	}
}

func TestDSHEmitAfterFinishIsIgnored(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	turn := &dshTurn{
		runCtx: ctx, cancel: cancel,
		events: make(chan Event, 1), outcome: make(chan Outcome, 1), done: make(chan struct{}),
	}
	turn.finish(Outcome{Status: statusCompleted})
	turn.emit(Event{Kind: EventText, Body: "late"})
	if _, ok := <-turn.events; ok {
		t.Fatal("event emitted after the event stream closed")
	}
}

func TestDSHProcessHandlerCanBeSetWhileServing(t *testing.T) {
	reader, writer := io.Pipe()
	proc := &dshProcess{}
	proc.conn = newACPConn(io.Discard, proc.handleFrame)
	go proc.conn.serve(reader)
	handled := make(chan struct{}, 1)
	proc.setHandle(func(acpFrame) { handled <- struct{}{} })
	if _, err := io.WriteString(writer, "{\"method\":\"session/update\",\"params\":{}}\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-handled:
	case <-time.After(time.Second):
		t.Fatal("frame handler was not called")
	}
	_ = writer.Close()
}

func TestDSHPermissionReviewIncludesScriptEvidence(t *testing.T) {
	workspace := t.TempDir()
	const body = "print('reviewed')\n"
	if err := os.WriteFile(filepath.Join(workspace, "review.py"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	capture := &permissionCaptureRequester{}
	turn := &dshTurn{
		proc: &dshProcess{conn: newACPConn(io.Discard, nil)}, runCtx: t.Context(), sessionID: "session-1",
		spec: RunSpec{Dir: workspace, PermissionReviewer: &permission.Reviewer{Requester: capture, Timeout: time.Second}},
	}
	turn.permission(acpFrame{
		ID:     json.RawMessage(`"permission-1"`),
		Params: json.RawMessage(`{"sessionId":"session-1","toolCall":{"toolCallId":"call-1","title":"bash","kind":"execute","rawInput":{"command":"python review.py"}},"options":[{"optionId":"allow-once","kind":"allow_once"}]}`),
	})
	assertPermissionScriptEvidence(t, capture.request, body)
}

type permissionCaptureRequester struct {
	request map[string]any
}

func (r *permissionCaptureRequester) Request(_ string, request map[string]any, respond func(json.RawMessage) error) error {
	r.request = request
	return respond(json.RawMessage(`{"decision":"allow","message":"fixture"}`))
}

func (*permissionCaptureRequester) Forget(string) {}

func assertPermissionScriptEvidence(t *testing.T, request map[string]any, body string) {
	t.Helper()
	action, _ := request["action"].(map[string]any)
	if action["tool"] != "Bash" || action["command"] != "python review.py" {
		t.Fatalf("permission action = %#v", action)
	}
	evidence, _ := request["evidence"].(map[string]any)
	script, _ := evidence["script"].(map[string]any)
	if script["body"] != body {
		t.Fatalf("permission script evidence = %#v", evidence)
	}
}

func environmentMapFromInvocation(inv Invocation) map[string]string {
	out := map[string]string{}
	for _, entry := range inv.Env {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			out[key] = value
		}
	}
	return out
}

type dshDenyRequester struct{}

func (dshDenyRequester) Request(id string, _ map[string]any, respond func(json.RawMessage) error) error {
	return respond(json.RawMessage(`{"decision":"deny","message":"blocked"}`))
}
func (dshDenyRequester) Forget(string) {}

func TestDSHRuntimeSteerIsExplicitlyUnsupported(t *testing.T) {
	inv, _ := dshFixtureInvocation(t, "normal")
	run, err := newDSHRuntime(Profile{Program: inv.Program, Env: environmentMapFromInvocation(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = drainDSH(t, run)
	_, steerErr := run.Steer(t.Context(), SteerRequest{ExpectedTurnID: "turn", Input: "more"})
	var steer *SteerError
	if !errors.As(steerErr, &steer) || steer.Reason != "unsupported" || steer.Effect != "definitely_not_applied" {
		t.Fatalf("steer error = %#v", steerErr)
	}
}

func TestDSHRuntimeRejectsUnsupportedLaunchArguments(t *testing.T) {
	inv, _ := dshFixtureInvocation(t, "normal")
	_, err := newDSHRuntime(Profile{Program: inv.Program, Env: map[string]string{
		dshFakeEnv: "1", dshFakeModeEnv: "normal",
	}}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), AgentArgs: []string{"--model", "other"}})
	if err == nil {
		t.Fatal("expected custom arguments to be rejected")
	}
}

func drainDSH(t *testing.T, run *Run) ([]Event, Outcome) {
	t.Helper()
	var events []Event
	timeout := time.After(10 * time.Second)
	for {
		select {
		case event, ok := <-run.Events:
			if !ok {
				outcome, ok := <-run.Outcome
				if !ok {
					t.Fatal("outcome closed without a value")
				}
				return events, outcome
			}
			events = append(events, event)
		case <-timeout:
			t.Fatal("DSH run did not finish")
		}
	}
}
