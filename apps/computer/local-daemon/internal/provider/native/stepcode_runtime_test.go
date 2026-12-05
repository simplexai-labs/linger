package native

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

func TestStepcodeTurnWaitsForQueryIdentityBeforeFirstEvent(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	turn := &stepcodeTurn{
		runCtx: ctx, queryReady: make(chan struct{}), queryDone: make(chan Outcome, 1),
		events: make(chan Event, 8), tools: map[string]BackgroundTool{}, requests: newModelRequestClock(GranularityDelta),
	}
	firstEvent := stepcodeFrame{Kind: "event", Method: "query.message", Payload: json.RawMessage(`{"queryId":"q_1","message":{"type":"result","subtype":"success","session_id":"s_1","result":"ok"}}`)}
	handled := make(chan error, 1)
	go func() {
		_, err := turn.handleFrame(firstEvent)
		handled <- err
	}()
	select {
	case err := <-handled:
		t.Fatalf("event handled before query identity was ready: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	turn.mu.Lock()
	turn.queryID, turn.sessionID = "q_1", "s_1"
	turn.mu.Unlock()
	close(turn.queryReady)
	select {
	case err := <-handled:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("event remained blocked after query identity was ready")
	}
	select {
	case outcome := <-turn.queryDone:
		if outcome.Status != statusCompleted || outcome.Output != "ok" {
			t.Fatalf("outcome = %+v", outcome)
		}
	default:
		t.Fatal("first event was dropped")
	}
}

func TestStepcodeQueryStartDoesNotBlockReaderOnEarlyEvent(t *testing.T) {
	clientReader, clientWriter := io.Pipe()
	eventReader, eventWriter := io.Pipe()
	defer clientReader.Close()
	defer clientWriter.Close()
	defer eventReader.Close()
	defer eventWriter.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	conn := newStepcodeConn(clientWriter)
	go conn.serve(eventReader)
	turn := &stepcodeTurn{
		proc: &stepcodeProcess{conn: conn}, runCtx: ctx, cancel: cancel,
		events: make(chan Event, 8), tools: map[string]BackgroundTool{}, requests: newModelRequestClock(GranularityDelta),
		seenMessage: map[string]bool{}, usage: map[string]TokenCount{}, lastUsage: map[string]TokenCount{},
	}
	conn.setHandle(turn.handleFrame)
	started := make(chan error, 1)
	go func() { started <- turn.startQuery("hello") }()
	decoder := newStepcodeDecoder(clientReader)
	request, err := decoder.next()
	if err != nil {
		t.Fatal(err)
	}
	if request.Method != "query.start" {
		t.Fatalf("first request = %#v", request)
	}
	firstSequence, secondSequence := int64(1), int64(2)
	firstEvent, err := encodeStepcodeFrame(stepcodeFrame{
		Kind: "event", ID: "event-1", Method: "query.message", Sequence: &firstSequence, Session: "s_1",
		Payload: json.RawMessage(`{"queryId":"q_1","message":{"type":"stream_event","session_id":"s_1","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"early"}}}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	secondEvent, err := encodeStepcodeFrame(stepcodeFrame{
		Kind: "event", ID: "event-2", Method: "query.message", Sequence: &secondSequence, Session: "s_1",
		Payload: json.RawMessage(`{"queryId":"q_1","message":{"type":"result","subtype":"success","session_id":"s_1","result":"ok"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eventWriter.Write(append(firstEvent, secondEvent...)); err != nil {
		t.Fatal(err)
	}
	response, err := encodeStepcodeFrame(stepcodeFrame{
		Kind: "response", ID: "response-1", ReplyTo: request.ID,
		Payload: json.RawMessage(`{"queryId":"q_1","sessionId":"s_1"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	responseWritten := make(chan error, 1)
	go func() {
		_, err := eventWriter.Write(response)
		responseWritten <- err
	}()
	select {
	case err := <-responseWritten:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("early event blocked the query.start response")
	}
	select {
	case err := <-started:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("query.start did not finish")
	}
	outcome := turn.exchange(ctx)
	if outcome.Status != statusCompleted || outcome.Output != "ok" {
		t.Fatalf("early event outcome = %+v", outcome)
	}
	select {
	case event := <-turn.events:
		if event.Kind != EventText || event.Body != "early" {
			t.Fatalf("first replayed event = %+v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("early text event was dropped")
	}
}

func TestStepcodeEmitAfterFinishIsIgnored(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	turn := &stepcodeTurn{
		runCtx: ctx, cancel: cancel,
		events: make(chan Event, 1), outcome: make(chan Outcome, 1), done: make(chan struct{}),
	}
	turn.finish(Outcome{Status: statusCompleted})
	turn.emit(Event{Kind: EventText, Body: "late"})
	if _, ok := <-turn.events; ok {
		t.Fatal("event emitted after the event stream closed")
	}
}

func TestStepcodeFailedResultRemainsFailed(t *testing.T) {
	turn := &stepcodeTurn{runCtx: t.Context(), queryDone: make(chan Outcome, 1)}
	turn.streamText.WriteString("partial")
	if _, err := turn.resultMessage(stepcodeMessage{
		Type: "result", Subtype: "error_during_execution", IsError: true, Errors: []string{"provider failed"},
	}); err != nil {
		t.Fatal(err)
	}
	outcome := <-turn.queryDone
	if outcome.Status != statusFailed || outcome.Output != "partial" {
		t.Fatalf("failed result outcome = %+v", outcome)
	}
}

func TestStepcodeEarlyAuthenticationStatusDoesNotBlockResult(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	turn := &stepcodeTurn{
		runCtx: ctx, started: true, sessionID: "s_1", queryID: "q_1", queryDone: make(chan Outcome, 1),
		events: make(chan Event, 8), seenMessage: map[string]bool{},
	}
	done := make(chan error, 1)
	go func() {
		if _, err := turn.handleFrame(stepcodeFrame{
			Kind: "event", Method: "query.message", Session: "s_1",
			Payload: json.RawMessage(`{"queryId":"q_1","message":{"type":"status","session_id":"s_1","status":"authentication_required"}}`),
		}); err != nil {
			done <- err
			return
		}
		_, err := turn.handleFrame(stepcodeFrame{
			Kind: "event", Method: "query.message", Session: "s_1",
			Payload: json.RawMessage(`{"queryId":"q_1","message":{"type":"result","subtype":"success","session_id":"s_1","result":"ok"}}`),
		})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("early authentication status blocked the result event")
	}
	outcome := <-turn.queryDone
	if outcome.Status != statusFailed || outcome.FailureCode != "authentication_required" {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestStepcodeIDLessAssistantMessagesAreNotDeduplicated(t *testing.T) {
	turn := &stepcodeTurn{
		runCtx: t.Context(), events: make(chan Event, 8), seenMessage: map[string]bool{},
		usage: map[string]TokenCount{}, lastUsage: map[string]TokenCount{}, requests: newModelRequestClock(GranularityDelta),
	}
	for _, text := range []string{"first", "second"} {
		turn.assistantMessage(stepcodeMessage{SessionID: "s_1", Message: json.RawMessage(`{"role":"assistant","content":[{"type":"text","text":"` + text + `"}]}`)})
	}
	if got := turn.output.String(); got != "firstsecond" {
		t.Fatalf("output = %q, want firstsecond", got)
	}
}

func TestStepcodePermissionReviewIncludesScriptEvidence(t *testing.T) {
	workspace := t.TempDir()
	const body = "print('reviewed')\n"
	if err := os.WriteFile(filepath.Join(workspace, "review.py"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	capture := &permissionCaptureRequester{}
	turn := &stepcodeTurn{
		runCtx: t.Context(),
		spec:   RunSpec{Dir: workspace, PermissionReviewer: &permission.Reviewer{Requester: capture, Timeout: time.Second}},
	}
	raw, err := turn.reverseRequest(stepcodeFrame{
		Method:  "permission.request",
		Payload: json.RawMessage(`{"toolName":"user_bash","input":{"command":"python review.py"},"toolUseId":"call-1"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"behavior":"allow"`) {
		t.Fatalf("permission reply = %s", raw)
	}
	assertPermissionScriptEvidence(t, capture.request, body)
}

func TestStepcodePermissionToolMapsUserBash(t *testing.T) {
	tool, command := stepcodePermissionTool("user_bash", map[string]any{"command": "echo ok"})
	if tool != "Bash" || command != "echo ok" {
		t.Fatalf("permission tool = %q, command = %q", tool, command)
	}
}

func TestStepcodeRuntimeHandshakeEventsUsageAndArgv(t *testing.T) {
	cwd := t.TempDir()
	inv, record := stepcodeFixtureInvocation(t, "normal", cwd)
	runInv := stepcodeRunInvocation(inv)
	profile := Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)}
	run, err := StepcodeRuntime(profile).Start(t.Context(), "hello", RunSpec{
		Dir: cwd, RuntimeHome: stepcodeTestTempDir(t), Model: "step/step-5-preview", Effort: "high", SystemPrompt: "Follow Room instructions.",
		ExposeTurnStarted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	events, outcome := stepcodeDrain(t, run)
	if outcome.Status != statusCompleted || outcome.Output != "Hello world" || !outcome.ExitConfirmed {
		t.Fatalf("outcome = %+v; events=%+v; requests=%v", outcome, events, stepcodeFixtureRequests(t, record))
	}
	if len(events) == 0 {
		t.Fatal("no events")
	}
	if outcome.SessionID != "019a5f7e-7aa0-7a52-8f29-000000000001" || outcome.TurnID == "" {
		t.Fatalf("identity = %+v", outcome)
	}
	if outcome.Usage["step/step-5-preview"] != (TokenCount{Input: 23, Output: 8, CacheRead: 13, CacheWrite: 5}) {
		t.Fatalf("usage = %v", outcome.Usage)
	}
	if outcome.LastUsage["step/step-5-preview"] != (TokenCount{Input: 2, Output: 1}) {
		t.Fatalf("last usage = %v", outcome.LastUsage)
	}
	var text, thinking, call, result, response bool
	for _, event := range events {
		switch event.Kind {
		case EventText:
			text = text || event.Body == "Hello" || event.Body == " world"
		case EventReasoning:
			thinking = thinking || event.Body == "thinking"
		case EventToolCall:
			call = call || event.ToolName == "run_command" && event.InvocationID == "call-1" && event.Input["command"] == "Get-Date"
		case EventToolOutput:
			result = result || event.InvocationID == "call-1" && event.Status == "completed" && event.Output == "tool output"
		case EventModelResponse:
			response = response || event.Response != nil && event.Response.Usage.Input == 21
		}
	}
	if !text || !thinking || !call || !result || !response {
		t.Fatalf("projection incomplete: text=%v thinking=%v call=%v result=%v response=%v", text, thinking, call, result, response)
	}
	requests := stepcodeFixtureRequests(t, record)
	starts := stepcodeMethodRequests(requests, "query.start")
	if len(starts) != 1 {
		t.Fatalf("query.start count = %d", len(starts))
	}
	var start struct {
		Prompt  string `json:"prompt"`
		Options struct {
			IncludePartialMessages bool   `json:"includePartialMessages"`
			PermissionMode         string `json:"permissionMode"`
			HasPermissionCallback  bool   `json:"hasPermissionCallback"`
		} `json:"options"`
	}
	params := starts[0]["payload"].(map[string]any)
	encoded, _ := json.Marshal(params)
	if err := json.Unmarshal(encoded, &start); err != nil {
		t.Fatal(err)
	}
	if start.Prompt != "hello" || !start.Options.IncludePartialMessages || start.Options.PermissionMode != "dontAsk" || start.Options.HasPermissionCallback {
		t.Fatalf("query.start without reviewer = %+v", start)
	}
	argv := stepcodeRecordArgv(requests)
	if !stepcodeContainsArg(argv, "--approval-mode", "confirm") || !stepcodeContainsArg(argv, "--non-interactive-approval", "deny") || !stepcodeContainsArg(argv, "--non-interactive-denial", "terminate") {
		t.Fatalf("unsafe argv: %v", argv)
	}
	for _, arg := range argv {
		if arg == "--append-system-prompt" {
			t.Fatalf("system prompt must not be placed on the Windows command line: %v", argv)
		}
	}
	env := stepcodeRecordEnv(requests)
	prompt, err := privatefs.ReadFile(filepath.Join(env["STEP_CODING_AGENT_DIR"], "APPEND_SYSTEM.md"), 4096)
	if err != nil || string(prompt) != "Follow Room instructions." {
		t.Fatalf("private startup instructions = %q, error = %v", prompt, err)
	}
	privateSession := false
	for index, arg := range argv {
		if arg == "--session-dir" && index+1 < len(argv) && (strings.Contains(argv[index+1], "linger-stepcode-") || strings.Contains(argv[index+1], "stepcode-test-")) {
			privateSession = true
		}
	}
	if !privateSession {
		t.Fatalf("argv lost private session directory: %v", argv)
	}
	stepcodeAssertEnv(t, env, map[string]string{
		"ELECTRON_RUN_AS_NODE": "1", "STEP_PERMISSION_PRESET": "ask", "STEP_APPROVAL_MODE": "confirm",
		"STEP_NON_INTERACTIVE_APPROVAL": "deny", "STEP_NON_INTERACTIVE_DENIAL": "terminate", "STEP_AUTOPILOT": "0",
	})
	if !strings.Contains(env["STEPCODE_STORAGE_ROOT_DIR"], "linger-stepcode-") && !strings.Contains(env["STEPCODE_STORAGE_ROOT_DIR"], "stepcode-test-") {
		t.Fatalf("storage root is not private: %q", env["STEPCODE_STORAGE_ROOT_DIR"])
	}
	if !strings.HasSuffix(env["STEPCODE_AUTH_PATH"], filepath.Join("agent", "auth.json")) || !strings.HasPrefix(env["STEPCODE_AUTH_PATH"], env["STEPCODE_STORAGE_ROOT_DIR"]) {
		t.Fatalf("auth path escaped private storage: %q", env["STEPCODE_AUTH_PATH"])
	}
	if !strings.HasSuffix(env["STEPCODE_LOGIN_STATE_PATH"], filepath.Join("agent", "step-login.json")) {
		t.Fatalf("login state path is not private: %q", env["STEPCODE_LOGIN_STATE_PATH"])
	}
	inherited, err := privatefs.ReadFile(env["STEPCODE_AUTH_PATH"], 4096)
	if err != nil || !strings.Contains(string(inherited), "source-token") {
		t.Fatalf("official auth was not inherited: %q, error = %v", inherited, err)
	}
	if _, err := privatefs.ReadFile(env["STEPCODE_LOGIN_STATE_PATH"], 4096); err != nil {
		t.Fatalf("official login state was not inherited: %v", err)
	}
	if _, err := privatefs.ReadFile(filepath.Join(filepath.Dir(env["STEP_CODING_AGENT_DIR"]), "config.toml"), 4096); err != nil {
		t.Fatalf("official config was not inherited: %v", err)
	}
}

func TestStepcodeRuntimeStopHookContinuesOnce(t *testing.T) {
	cwd := t.TempDir()
	inv, record := stepcodeFixtureInvocation(t, "normal", cwd)
	runInv := stepcodeRunInvocation(inv)
	calls := 0
	stop := func(context.Context, StopHookRequest) StopHookDecision {
		calls++
		if calls == 1 {
			return StopHookDecision{Action: "block", Reason: "Send the Room reply."}
		}
		return StopHookDecision{Action: "allow"}
	}
	run, err := StepcodeRuntime(Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)}).Start(t.Context(), "hello", RunSpec{Dir: cwd, RuntimeHome: stepcodeTestTempDir(t), StopHook: stop})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := stepcodeDrain(t, run)
	if outcome.Status != statusCompleted || calls != 2 {
		t.Fatalf("outcome = %+v, stop hook calls = %d", outcome, calls)
	}
	starts := stepcodeMethodRequests(stepcodeFixtureRequests(t, record), "query.start")
	if len(starts) != 2 {
		t.Fatalf("query.start count = %d, want 2", len(starts))
	}
	payload := starts[1]["payload"].(map[string]any)
	if payload["prompt"] != "Send the Room reply." {
		t.Fatalf("continuation prompt = %#v", payload["prompt"])
	}
}

func TestStepcodeProbeHandshakeAndCatalog(t *testing.T) {
	cwd := t.TempDir()
	inv, _ := stepcodeFixtureInvocation(t, "normal", cwd)
	probeInv := stepcodeProbeInvocation(t, inv)
	probe, err := ProbeStepcode(t.Context(), probeInv, stepcodeTestTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if probe.Version != "1.0.1" || probe.AuthenticationRequired || len(probe.Models.Models) != 2 {
		t.Fatalf("probe = %+v", probe)
	}
	for _, model := range probe.Models.Models {
		if model.Provider != "step" || model.ID == "" {
			t.Fatalf("model = %+v", model)
		}
	}
}

func TestStepcodeProbeAuthenticationRequiredFromAccountInfo(t *testing.T) {
	cwd := t.TempDir()
	inv, record := stepcodeFixtureInvocation(t, "auth-required", cwd)
	probeInv := stepcodeProbeInvocation(t, inv)
	probe, err := ProbeStepcode(t.Context(), probeInv, stepcodeTestTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if !probe.AuthenticationRequired || len(probe.Models.Models) != 1 {
		t.Fatalf("probe = %+v", probe)
	}
	requests := stepcodeMethodRequests(stepcodeFixtureRequests(t, record), "runtime.account_info")
	if len(requests) != 1 {
		t.Fatalf("account info requests = %v", requests)
	}
	if _, err := DiscoverStepcodeModels(t.Context(), probeInv, stepcodeTestTempDir(t)); err == nil || !strings.Contains(err.Error(), "sign-in") {
		t.Fatalf("discover error = %v", err)
	}
}

func TestStepcodeAuthenticationRequiredUsesCatalogProvider(t *testing.T) {
	for _, test := range []struct {
		name    string
		account string
		models  ModelList
		want    bool
	}{
		{name: "step configured", account: `{"step":{"configured":true,"source":"stored"},"llama.cpp":{"configured":false}}`, models: ModelList{Models: []ModelOption{{ID: "step/step-5-preview", Provider: "step"}}}},
		{name: "one catalog provider configured", account: `{"step":{"configured":true},"custom":{"configured":false}}`, models: ModelList{Models: []ModelOption{{ID: "step/step-5-preview", Provider: "step"}, {ID: "custom/model", Provider: "custom"}}}},
		{name: "step missing", account: `{"step":{"configured":false},"llama.cpp":{"configured":false}}`, models: ModelList{Models: []ModelOption{{ID: "step/step-5-preview", Provider: "step"}}}, want: true},
		{name: "catalog provider missing", account: `{"step":{"configured":true},"custom":{"configured":false}}`, models: ModelList{Models: []ModelOption{{ID: "custom/model", Provider: "custom"}}}, want: true},
		{name: "catalog provider environment", account: `{"custom":{"configured":true,"source":"environment"}}`, models: ModelList{Models: []ModelOption{{ID: "custom/model", Provider: "custom"}}}},
		{name: "empty catalog logged out", account: `{"step":{"configured":false}}`, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := stepcodeAuthenticationRequired(json.RawMessage(test.account), test.models)
			if err != nil || got != test.want {
				t.Fatalf("required = %v, error = %v, want %v", got, err, test.want)
			}
		})
	}
}

func TestStepcodeAuthenticationErrorRequiresStructuredCode(t *testing.T) {
	if stepcodeAuthenticationError(errors.New("authentication required")) {
		t.Fatal("plain prose must not be classified as an authentication error")
	}
	if !stepcodeAuthenticationError(&stepcodeError{Code: "AUTHENTICATION_REQUIRED"}) {
		t.Fatal("structured authentication code was not classified")
	}
}

func TestStepcodeResultAuthenticationFailureClassification(t *testing.T) {
	for _, test := range []struct {
		name    string
		message stepcodeMessage
		want    bool
	}{
		{name: "missing key prose", message: stepcodeMessage{Errors: []string{"No API key found for the selected model."}}},
		{name: "invalid key prose", message: stepcodeMessage{Errors: []string{"invalid_api_key"}}},
		{name: "unauthorized prose", message: stepcodeMessage{Result: "401 unauthorized"}},
		{name: "forbidden prose", message: stepcodeMessage{Detail: "forbidden"}},
		{name: "structured status", message: stepcodeMessage{Status: "authentication_required"}, want: true},
		{name: "structured error code", message: stepcodeMessage{ErrorCode: "AUTHENTICATION_REQUIRED"}, want: true},
		{name: "structured invalid key", message: stepcodeMessage{ErrorCode: "invalid_api_key"}, want: true},
		{name: "permission", message: stepcodeMessage{Errors: []string{"permission denied"}}},
		{name: "server", message: stepcodeMessage{Errors: []string{"internal server error"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := stepcodeResultAuthenticationFailure(test.message); got != test.want {
				t.Fatalf("authentication failure = %v, want %v", got, test.want)
			}
		})
	}
}

func TestStepcodeStructuredAuthenticationErrorUsesCode(t *testing.T) {
	for _, testCase := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "structured code", err: &stepcodeError{Code: "AUTHENTICATION_REQUIRED", Message: "sign in"}, want: true},
		{name: "prose only", err: &stepcodeError{Code: "SERVER_ERROR", Message: "unauthorized"}},
		{name: "unstructured", err: errors.New("unauthorized")},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := stepcodeStructuredAuthenticationError(testCase.err); got != testCase.want {
				t.Fatalf("authentication error = %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestStepcodeRuntimeAuthenticationFailureMapsFailureCode(t *testing.T) {
	cwd := t.TempDir()
	inv, _ := stepcodeFixtureInvocation(t, "query-auth-required", cwd)
	runInv := stepcodeRunInvocation(inv)
	run, err := StepcodeRuntime(Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)}).Start(t.Context(), "hello", RunSpec{Dir: cwd, RuntimeHome: stepcodeTestTempDir(t)})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := stepcodeDrain(t, run)
	if outcome.Status != statusFailed || outcome.FailureCode != "authentication_required" || outcome.PublicDetail == "" {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestStepcodeRuntimeCancelReportsAborted(t *testing.T) {
	cwd := t.TempDir()
	inv, record := stepcodeFixtureInvocation(t, "cancel", cwd)
	runInv := stepcodeRunInvocation(inv)
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	run, err := StepcodeRuntime(Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)}).Start(ctx, "hello", RunSpec{Dir: cwd, RuntimeHome: stepcodeTestTempDir(t)})
	if err != nil {
		t.Fatal(err)
	}
	events, outcome := stepcodeDrain(t, run)
	if outcome.Status != statusAborted || !outcome.ExitConfirmed {
		t.Fatalf("outcome = %+v", outcome)
	}
	_ = events
	_ = record
}

func TestStepcodeRuntimeResumeKeepsPersistentSessionDirectory(t *testing.T) {
	cwd := t.TempDir()
	inv, record := stepcodeFixtureInvocation(t, "normal", cwd)
	runInv := stepcodeRunInvocation(inv)
	home := stepcodeTestTempDir(t)
	profile := Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)}
	first, err := StepcodeRuntime(profile).Start(t.Context(), "hello", RunSpec{Dir: cwd, RuntimeHome: home})
	if err != nil {
		t.Fatal(err)
	}
	_, firstOutcome := stepcodeDrain(t, first)
	if firstOutcome.Status != statusCompleted {
		t.Fatalf("first outcome = %+v", firstOutcome)
	}
	sessionDir := filepath.Join(home, "sessions")
	if _, err := os.Stat(sessionDir); err != nil {
		t.Fatalf("session directory was removed: %v", err)
	}
	marker := filepath.Join(sessionDir, firstOutcome.SessionID+".jsonl")
	if err := os.WriteFile(marker, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := StepcodeRuntime(profile).Start(t.Context(), "continue", RunSpec{
		Dir: cwd, RuntimeHome: home, ResumeID: firstOutcome.SessionID, ResumeRequired: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, secondOutcome := stepcodeDrain(t, second)
	if secondOutcome.Status != statusCompleted || secondOutcome.SessionID != firstOutcome.SessionID {
		t.Fatalf("second outcome = %+v", secondOutcome)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("resume deleted retained session: %v", err)
	}
	requests := stepcodeMethodRequests(stepcodeFixtureRequests(t, record), "query.start")
	if len(requests) != 2 {
		t.Fatalf("query starts = %d", len(requests))
	}
	for _, request := range requests {
		if !stepcodeContainsArg(stepcodeRecordArgv(stepcodeFixtureRequests(t, record)), "--session-dir", sessionDir) {
			t.Fatalf("unstable session directory: %v", request)
		}
	}
}

func TestStepcodeRuntimeRequiresPersistentHomeAndRejectsUnsafeSelectors(t *testing.T) {
	inv, _ := stepcodeFixtureInvocation(t, "normal", t.TempDir())
	runInv := stepcodeRunInvocation(inv)
	runtime := StepcodeRuntime(Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)})
	if _, err := runtime.Start(t.Context(), "hello", RunSpec{Dir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "Runtime home") {
		t.Fatalf("missing home error = %v", err)
	}
	if _, err := runtime.Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: stepcodeTestTempDir(t), ResumeID: "../session"}); err == nil || !strings.Contains(err.Error(), "resume") {
		t.Fatalf("unsafe resume error = %v", err)
	}
	if _, err := runtime.Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: stepcodeTestTempDir(t), Model: "model with spaces"}); err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("unsafe model error = %v", err)
	}
}

func TestStepcodeRuntimeResumeKeepsStartupSystemPrompt(t *testing.T) {
	inv, record := stepcodeFixtureInvocation(t, "normal", t.TempDir())
	runInv := stepcodeRunInvocation(inv)
	run, err := StepcodeRuntime(Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)}).Start(t.Context(), "continue", RunSpec{
		Dir: t.TempDir(), RuntimeHome: stepcodeTestTempDir(t), ResumeID: "019a5f7e-7aa0-7a52-8f29-000000000001",
		SystemPrompt: "Updated Room instructions.",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := stepcodeDrain(t, run)
	if outcome.Status != statusCompleted {
		t.Fatalf("resume outcome = %+v", outcome)
	}
	argv := stepcodeRecordArgv(stepcodeFixtureRequests(t, record))
	for _, arg := range argv {
		if arg == "--append-system-prompt" {
			t.Fatalf("resume system prompt must not be placed on the Windows command line: %v", argv)
		}
	}
	env := stepcodeRecordEnv(stepcodeFixtureRequests(t, record))
	prompt, err := privatefs.ReadFile(filepath.Join(env["STEP_CODING_AGENT_DIR"], "APPEND_SYSTEM.md"), 4096)
	if err != nil || string(prompt) != "Updated Room instructions." {
		t.Fatalf("resume startup instructions = %q, error = %v", prompt, err)
	}
}

func TestStepcodeRuntimeResumeFailureDoesNotCreateSession(t *testing.T) {
	cwd := t.TempDir()
	inv, record := stepcodeFixtureInvocation(t, "resume-refused", cwd)
	runInv := stepcodeRunInvocation(inv)
	_, err := StepcodeRuntime(Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)}).Start(t.Context(), "continue", RunSpec{
		Dir: cwd, RuntimeHome: stepcodeTestTempDir(t), ResumeID: "019a5f7e-7aa0-7a52-8f29-000000000001", ResumeRequired: true,
	})
	var startErr *StepcodeStartError
	if !errors.Is(err, ErrSessionNotFound) || !errors.As(err, &startErr) || startErr.Code != "session_not_found" {
		t.Fatalf("resume error = %v", err)
	}
	requests := stepcodeFixtureRequests(t, record)
	if len(stepcodeMethodRequests(requests, "query.start")) != 1 {
		t.Fatalf("resume unexpectedly started a new query: %v", requests)
	}
	argv := stepcodeRecordArgv(requests)
	if !stepcodeContainsArg(argv, "--session", "019a5f7e-7aa0-7a52-8f29-000000000001") {
		t.Fatalf("resume selector missing: %v", argv)
	}
	stdioCount := 0
	for _, arg := range argv {
		if arg == "--sdk-stdio" {
			stdioCount++
		}
	}
	if stdioCount != 1 {
		t.Fatalf("duplicate --sdk-stdio: %v", argv)
	}
}

func TestStepcodeRuntimePermissionFailsClosedWithoutReviewer(t *testing.T) {
	cwd := t.TempDir()
	inv, record := stepcodeFixtureInvocation(t, "permission", cwd)
	runInv := stepcodeRunInvocation(inv)
	run, err := StepcodeRuntime(Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)}).Start(t.Context(), "hello", RunSpec{Dir: cwd, RuntimeHome: stepcodeTestTempDir(t)})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := stepcodeDrain(t, run)
	if outcome.Status != statusFailed || !strings.Contains(outcome.Error, "permission") {
		t.Fatalf("outcome = %+v", outcome)
	}
	_ = record
}

func TestStepcodeRuntimePermissionReviewerDenies(t *testing.T) {
	cwd := t.TempDir()
	inv, record := stepcodeFixtureInvocation(t, "permission", cwd)
	runInv := stepcodeRunInvocation(inv)
	reviewer := &permission.Reviewer{Requester: stepcodeRequester{decision: "deny"}, Timeout: time.Second}
	run, err := StepcodeRuntime(Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)}).Start(t.Context(), "hello", RunSpec{Dir: cwd, RuntimeHome: stepcodeTestTempDir(t), PermissionReviewer: reviewer})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := stepcodeDrain(t, run)
	if outcome.Status != statusFailed {
		t.Fatalf("outcome = %+v", outcome)
	}
	_ = record
}

func TestStepcodeRuntimePermissionDeniedSuccessRemainsFailed(t *testing.T) {
	cwd := t.TempDir()
	inv, _ := stepcodeFixtureInvocation(t, "permission-denied-success", cwd)
	runInv := stepcodeRunInvocation(inv)
	run, err := StepcodeRuntime(Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)}).Start(t.Context(), "hello", RunSpec{Dir: cwd, RuntimeHome: stepcodeTestTempDir(t)})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := stepcodeDrain(t, run)
	if outcome.Status != statusFailed || !strings.Contains(outcome.Error, "permission") {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestStepcodeRuntimePermissionAllowsOnlyReviewerAllow(t *testing.T) {
	for _, test := range []struct {
		name, mode, decision string
		wantStatus           string
	}{
		{name: "allow", mode: "permission-allow", decision: "allow", wantStatus: statusCompleted},
		{name: "deny", mode: "permission", decision: "deny", wantStatus: statusFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			cwd := t.TempDir()
			inv, record := stepcodeFixtureInvocation(t, test.mode, cwd)
			runInv := stepcodeRunInvocation(inv)
			reviewer := &permission.Reviewer{Requester: stepcodeRequester{decision: test.decision}, Timeout: time.Second}
			run, err := StepcodeRuntime(Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)}).Start(t.Context(), "hello", RunSpec{Dir: cwd, RuntimeHome: stepcodeTestTempDir(t), PermissionReviewer: reviewer})
			if err != nil {
				t.Fatal(err)
			}
			_, outcome := stepcodeDrain(t, run)
			if outcome.Status != test.wantStatus {
				t.Fatalf("outcome = %+v", outcome)
			}
			_ = record
		})
	}
}

func TestStepcodeReviewerToolOverridesReachSDKCallback(t *testing.T) {
	for _, test := range []struct {
		name     string
		reviewer bool
	}{
		{name: "with reviewer", reviewer: true},
		{name: "without reviewer", reviewer: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			cwd := t.TempDir()
			inv, record := stepcodeFixtureInvocation(t, "normal", cwd)
			runInv := stepcodeRunInvocation(inv)
			spec := RunSpec{Dir: cwd, RuntimeHome: stepcodeTestTempDir(t)}
			if test.reviewer {
				spec.PermissionReviewer = &permission.Reviewer{Requester: stepcodeRequester{decision: "allow"}, Timeout: time.Second}
			}
			run, err := StepcodeRuntime(Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)}).Start(t.Context(), "hello", spec)
			if err != nil {
				t.Fatal(err)
			}
			stepcodeDrain(t, run)
			argv := stepcodeRecordArgv(stepcodeFixtureRequests(t, record))
			for _, tool := range []string{"run_command", "bash", "powershell", "user_bash", "write_file", "edit_file", "write", "edit"} {
				if got := stepcodeContainsArg(argv, "--tool-override", tool+"=allow"); got != test.reviewer {
					t.Fatalf("tool override %s = %v, want %v", tool, got, test.reviewer)
				}
			}
		})
	}
}

func TestStepcodeRuntimeSteerIsExplicitlyUnsupported(t *testing.T) {
	cwd := t.TempDir()
	inv, record := stepcodeFixtureInvocation(t, "normal", cwd)
	runInv := stepcodeRunInvocation(inv)
	run, err := StepcodeRuntime(Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)}).Start(t.Context(), "hello", RunSpec{Dir: cwd, RuntimeHome: stepcodeTestTempDir(t)})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = stepcodeDrain(t, run)
	_, steerErr := run.Steer(t.Context(), SteerRequest{ExpectedTurnID: "turn", Input: "more"})
	var steer *SteerError
	if !errors.As(steerErr, &steer) || steer.Reason != "unsupported" || steer.Effect != "definitely_not_applied" {
		t.Fatalf("steer error = %#v", steerErr)
	}
	if len(stepcodeMethodRequests(stepcodeFixtureRequests(t, record), "query.input")) != 0 {
		t.Fatalf("steer was disguised as query.input")
	}
}

func TestStepcodeRuntimeProjectsMCPIntoPrivateConfig(t *testing.T) {
	cwd := t.TempDir()
	inv, record := stepcodeFixtureInvocation(t, "normal", cwd)
	runInv := stepcodeRunInvocation(inv)
	run, err := StepcodeRuntime(Profile{Program: runInv.Program, Env: stepcodeEnvironmentMap(runInv)}).Start(t.Context(), "hello", RunSpec{
		Dir: cwd, RuntimeHome: stepcodeTestTempDir(t),
		MCPServers: json.RawMessage(`{"mcpServers":{"local":{"command":"tool","args":["--stdio"],"env":{"A":"1"}},"room":{"type":"http","url":"http://127.0.0.1:12345/mcp","headers":{"X-Test":"yes"}}}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := stepcodeDrain(t, run)
	if outcome.Status != statusCompleted {
		t.Fatalf("outcome = %+v", outcome)
	}
	env := stepcodeRecordEnv(stepcodeFixtureRequests(t, record))
	privateRoot := filepath.Dir(env["STEP_CODING_AGENT_DIR"])
	data, err := privatefs.ReadFile(filepath.Join(privateRoot, "config.toml"), 4096)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Servers                map[string]map[string]any `toml:"mcp_servers"`
		PermissionPreset       string                    `toml:"permissionPreset"`
		PermissionMode         string                    `toml:"permissionMode"`
		ApprovalMode           string                    `toml:"approvalMode"`
		NonInteractive         string                    `toml:"nonInteractiveApproval"`
		LegacyNonInteractive   string                    `toml:"noninteractiveApproval"`
		AutoResume             bool                      `toml:"autoResume"`
		Autopilot              bool                      `toml:"autopilot"`
		FullAccessAcknowledged bool                      `toml:"fullAccessAcknowledged"`
	}
	if err := toml.Unmarshal(data, &config); err != nil {
		t.Fatalf("private config is invalid: %v\n%s", err, data)
	}
	local := config.Servers["local"]
	if local["command"] != "tool" || local["args"] == nil || local["env"] == nil {
		t.Fatalf("stdio MCP was not projected: %#v", config.Servers)
	}
	room := config.Servers["room"]
	if room["url"] != "http://127.0.0.1:12345/mcp" || room["http_headers"] == nil {
		t.Fatalf("HTTP MCP was not projected: %#v", config.Servers)
	}
	if _, sent := room["type"]; sent {
		t.Fatalf("StepCode MCP must not receive the generic type field: %#v", room)
	}
	if config.PermissionPreset != "ask" || config.PermissionMode != "ask" || config.ApprovalMode != "confirm" ||
		config.NonInteractive != "deny" || config.LegacyNonInteractive != "deny" || config.AutoResume || config.Autopilot || config.FullAccessAcknowledged {
		t.Fatalf("private config weakened Linger permissions: %#v", config)
	}
	starts := stepcodeMethodRequests(stepcodeFixtureRequests(t, record), "query.start")
	if len(starts) != 1 {
		t.Fatalf("query.start count = %d", len(starts))
	}
	encodedPayload, _ := json.Marshal(starts[0]["payload"])
	if strings.Contains(string(encodedPayload), "mcpServers") {
		t.Fatalf("per-query MCP must remain inert: %#v", starts[0])
	}
}

func TestStepcodeTransportConfirmationRequiresLingerReviewer(t *testing.T) {
	for _, test := range []struct {
		name     string
		kind     string
		reviewer bool
		want     bool
	}{
		{name: "confirm with reviewer", kind: "confirm", reviewer: true, want: true},
		{name: "confirm without reviewer", kind: "confirm", reviewer: false, want: false},
		{name: "input with reviewer", kind: "input", reviewer: true, want: false},
		{name: "select with reviewer", kind: "select", reviewer: true, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			turn := &stepcodeTurn{}
			if test.reviewer {
				turn.spec.PermissionReviewer = &permission.Reviewer{}
			}
			raw, err := turn.reverseRequest(stepcodeFrame{
				Method:  "user_dialog.request",
				Payload: json.RawMessage(`{"kind":"` + test.kind + `","title":"Approve run_command"}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			var response struct {
				Confirmed bool `json:"confirmed"`
			}
			if err := json.Unmarshal(raw, &response); err != nil {
				t.Fatal(err)
			}
			if response.Confirmed != test.want {
				t.Fatalf("confirmed = %v, want %v", response.Confirmed, test.want)
			}
		})
	}
}

type stepcodeRequester struct{ decision string }

func (r stepcodeRequester) Request(_ string, _ map[string]any, respond func(json.RawMessage) error) error {
	return respond(json.RawMessage(`{"decision":"` + r.decision + `","message":"fixture"}`))
}
func (stepcodeRequester) Forget(string) {}
