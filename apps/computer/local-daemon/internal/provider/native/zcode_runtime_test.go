package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

func TestZCodeRuntimeHandshakeEventsAndMCP(t *testing.T) {
	inv, record := zcodeFixtureInvocation(t, "normal")
	run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{
		Dir: t.TempDir(), RuntimeHome: t.TempDir(), Model: "zai/glm-5.4", Effort: "high", ExposeTurnStarted: true,
		SystemPrompt: "Follow the Room instructions.",
		MCPServers:   json.RawMessage(`{"mcpServers":{"local":{"command":"tool","args":["--stdio"],"env":{"A":"1"}}}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	events, outcome := drainZCode(t, run)
	if outcome.Status != statusCompleted || outcome.Output != "Hello world" || !outcome.ExitConfirmed {
		t.Fatalf("outcome = %+v", outcome)
	}
	if outcome.SessionID == "" || outcome.TurnID != "turn-1" || outcome.LastUsage["zcode"].Input != 85 || outcome.LastUsage["zcode"].Output != 20 || outcome.LastUsage["zcode"].Reasoning != 5 {
		t.Fatalf("outcome identity/usage = %+v", outcome)
	}
	if outcome.Usage["zcode"] != outcome.LastUsage["zcode"] {
		t.Fatalf("total usage = %+v, last = %+v", outcome.Usage["zcode"], outcome.LastUsage["zcode"])
	}
	var thinking, text, call, result bool
	started := 0
	for _, event := range events {
		switch event.Kind {
		case EventStatus:
			if event.Status == "running" {
				started++
			}
			if event.TurnID == "" || event.SessionID != outcome.SessionID {
				t.Fatalf("status = %+v", event)
			}
		case EventReasoning:
			thinking = event.Body == "thinking"
		case EventText:
			text = text || event.Body == "Hello" || event.Body == " world"
		case EventToolCall:
			call = event.ToolName == "pwsh" && event.ActivityKind == ActivityCommand && event.Input["command"] == "Get-Date"
		case EventToolOutput:
			result = event.InvocationID == "call-1" && event.Status == "completed" && strings.Contains(event.Output, "tool output")
		}
	}
	if !thinking || !text || !call || !result {
		t.Fatalf("event projection incomplete: thinking=%v text=%v call=%v result=%v", thinking, text, call, result)
	}
	if started != 1 {
		t.Fatalf("run.started events = %d, want exactly one", started)
	}
	commands := zcodeMethodRequests(zcodeFixtureRequests(t, record), "v4/command")
	if len(commands) != 2 || commands[0]["params"].(map[string]any)["type"] != "createSession" || commands[1]["params"].(map[string]any)["type"] != "sendText" {
		t.Fatalf("commands = %#v", commands)
	}
	createPayload := commands[0]["params"].(map[string]any)["payload"].(map[string]any)
	if _, sent := createPayload["firstInput"]; sent {
		t.Fatalf("createSession must not start the turn: %#v", createPayload)
	}
	sendPayload := commands[1]["params"].(map[string]any)["payload"].(map[string]any)
	first := sendPayload["text"].(string)
	if !strings.Contains(first, "hello") || !strings.Contains(first, "Follow the Room instructions.") {
		t.Fatalf("system prompt fallback lost input: %q", first)
	}
	model := sendPayload["modelSelection"].(map[string]any)
	if model["providerId"] != "zai" || model["modelId"] != "glm-5.4" || model["options"].(map[string]any)["reasoningLevel"] != "high" {
		t.Fatalf("model selection = %#v", model)
	}
	servers := createPayload["mcpServers"].([]any)
	if len(servers) != 1 || servers[0].(map[string]any)["name"] != "local" {
		t.Fatalf("per-session MCP not forwarded: %#v", servers)
	}
	local := servers[0].(map[string]any)
	if _, sent := local["type"]; sent {
		t.Fatalf("ZCode stdio MCP must omit type: %#v", local)
	}
	if args, ok := local["args"].([]any); !ok || len(args) != 1 || args[0] != "--stdio" {
		t.Fatalf("ZCode stdio MCP args missing: %#v", local)
	}
	if env, ok := local["env"].([]any); !ok || len(env) != 1 {
		t.Fatalf("ZCode stdio MCP env missing: %#v", local)
	}
}

func TestZCodeMCPProjectsRequiredEmptyArrays(t *testing.T) {
	servers, err := zcodeMCPServers(json.RawMessage(`{"mcpServers":{"stdio":{"command":"tool"},"http":{"type":"http","url":"https://example.test/mcp"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(servers)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, server := range decoded {
		switch server["name"] {
		case "stdio":
			if _, sent := server["type"]; sent {
				t.Fatalf("stdio type must be omitted: %#v", server)
			}
			if args, ok := server["args"].([]any); !ok || len(args) != 0 {
				t.Fatalf("stdio args must be an empty array: %#v", server)
			}
			if env, ok := server["env"].([]any); !ok || len(env) != 0 {
				t.Fatalf("stdio env must be an empty array: %#v", server)
			}
		case "http":
			if server["type"] != "http" {
				t.Fatalf("http type missing: %#v", server)
			}
			if headers, ok := server["headers"].([]any); !ok || len(headers) != 0 {
				t.Fatalf("http headers must be an empty array: %#v", server)
			}
		}
	}
}

func TestZCodeRuntimeResumeNotFoundDoesNotCreate(t *testing.T) {
	inv, record := zcodeFixtureInvocation(t, "normal")
	_, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "continue", RunSpec{
		Dir: t.TempDir(), RuntimeHome: t.TempDir(), ResumeID: "missing-session", ResumeRequired: true,
	})
	if err == nil {
		t.Fatal("expected missing-session resume to fail")
	}
	requests := zcodeFixtureRequests(t, record)
	if len(zcodeMethodRequests(requests, "session/resume")) != 1 || len(zcodeMethodRequests(requests, "v4/command")) != 0 {
		t.Fatalf("missing resume fell back to create: %#v", requests)
	}
}

func TestZCodeRuntimeRejectsCommandIdentityMismatch(t *testing.T) {
	for _, mode := range []string{"command-key-mismatch", "command-session-mismatch"} {
		t.Run(mode, func(t *testing.T) {
			inv, _ := zcodeFixtureInvocation(t, mode)
			_, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir()})
			if err == nil {
				t.Fatal("expected mismatched command response identity to fail")
			}
		})
	}
}

func TestZCodeRuntimeRejectsResumeSendSessionMismatch(t *testing.T) {
	inv, _ := zcodeFixtureInvocation(t, "resume-send-mismatch")
	_, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "continue", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir(), ResumeID: "sess_requested", ResumeRequired: true})
	if err == nil {
		t.Fatal("expected resume sendText session mismatch to fail")
	}
}

func TestZCodeRuntimeResumesExistingSession(t *testing.T) {
	t.Setenv("ZCODE_FAKE_HISTORY", "1")
	inv, record := zcodeFixtureInvocation(t, "normal")
	run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "continue", RunSpec{
		Dir: t.TempDir(), RuntimeHome: t.TempDir(), ResumeID: "sess_existing", ResumeRequired: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	events, outcome := drainZCode(t, run)
	if outcome.Status != statusCompleted || outcome.SessionID != "sess_existing" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if strings.Contains(outcome.Output, "OLD_HISTORY") {
		t.Fatalf("resume replayed persisted history: %+v", outcome)
	}
	for _, event := range events {
		if strings.Contains(event.Body, "OLD_HISTORY") {
			t.Fatalf("resume emitted persisted history: %+v", event)
		}
	}
	requests := zcodeFixtureRequests(t, record)
	if len(zcodeMethodRequests(requests, "session/resume")) != 1 || len(zcodeMethodRequests(requests, "v4/command")) != 1 {
		t.Fatalf("resume did not use legacy session/resume and sendText: %#v", requests)
	}
}

func TestZCodeRuntimeNewSessionStartsTurn(t *testing.T) {
	inv, record := zcodeFixtureInvocation(t, "normal")
	run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainZCode(t, run)
	if outcome.Status != statusCompleted || outcome.Output != "Hello world" {
		t.Fatalf("outcome = %+v", outcome)
	}
	commands := zcodeMethodRequests(zcodeFixtureRequests(t, record), "v4/command")
	if len(commands) != 2 || commands[0]["params"].(map[string]any)["type"] != "createSession" || commands[1]["params"].(map[string]any)["type"] != "sendText" {
		t.Fatalf("commands = %#v", commands)
	}
	payload := commands[1]["params"].(map[string]any)["payload"].(map[string]any)
	if payload["text"] != "hello" {
		t.Fatalf("sendText payload = %#v", payload)
	}
	if _, sent := payload["source"]; sent {
		t.Fatalf("ZCode 0.18.3 requires source to be an object; legacy string must be omitted: %#v", payload)
	}
}

func TestZCodeRuntimeStopHookContinuesOnce(t *testing.T) {
	inv, record := zcodeFixtureInvocation(t, "normal")
	calls := 0
	stop := func(context.Context, StopHookRequest) StopHookDecision {
		calls++
		if calls == 1 {
			return StopHookDecision{Action: "block", Reason: "Send the Room reply."}
		}
		return StopHookDecision{Action: "allow"}
	}
	run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir(), StopHook: stop})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainZCode(t, run)
	if outcome.Status != statusCompleted || calls != 2 {
		t.Fatalf("outcome = %+v, stop hook calls = %d", outcome, calls)
	}
	commands := zcodeMethodRequests(zcodeFixtureRequests(t, record), "v4/command")
	var sends []map[string]any
	for _, command := range commands {
		if command["params"].(map[string]any)["type"] == "sendText" {
			sends = append(sends, command["params"].(map[string]any)["payload"].(map[string]any))
		}
	}
	if len(sends) != 2 || sends[1]["text"] != "Send the Room reply." {
		t.Fatalf("sendText payloads = %#v", sends)
	}
}

func TestZCodeRuntimePermissionFailsClosed(t *testing.T) {
	inv, record := zcodeFixtureInvocation(t, "permission")
	run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainZCode(t, run)
	if outcome.Status != statusFailed || !strings.Contains(outcome.Error, "permission") {
		t.Fatalf("outcome = %+v", outcome)
	}
	commands := zcodeMethodRequests(zcodeFixtureRequests(t, record), "v4/command")
	if len(commands) != 3 {
		t.Fatalf("permission did not resolve via command: %#v", commands)
	}
	payload := commands[2]["params"].(map[string]any)["payload"].(map[string]any)
	if payload["answer"].(map[string]any)["action"] != "decline" {
		t.Fatalf("permission was not declined: %#v", payload)
	}
}

func TestZCodeRuntimePermissionReverseRequestDoesNotLeakPending(t *testing.T) {
	inv, _ := zcodeFixtureInvocation(t, "permission-reverse")
	reviewer := &permission.Reviewer{Requester: zcodeRequester{decision: "allow"}, Timeout: time.Second}
	run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir(), PermissionReviewer: reviewer})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainZCode(t, run)
	if outcome.Status != statusCompleted {
		t.Fatalf("reverse permission request left the run pending: %+v", outcome)
	}
}

func TestZCodeRuntimePermissionReviewIsSingleFlight(t *testing.T) {
	inv, record := zcodeFixtureInvocation(t, "permission-reverse")
	requester := &zcodeBlockingRequester{started: make(chan struct{}), release: make(chan struct{})}
	reviewer := &permission.Reviewer{Requester: requester, Timeout: 5 * time.Second}
	run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir(), PermissionReviewer: reviewer})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-requester.started:
	case <-time.After(5 * time.Second):
		t.Fatal("permission review did not start")
	}
	// The reverse RPC starts the review; the session event performs a
	// session/read before joining the same interaction. Wait for that read rather
	// than racing the two paths with a fixed sleep.
	deadline := time.Now().Add(5 * time.Second)
	for {
		reads := 0
		for _, request := range zcodeFixtureRequests(t, record) {
			if request["method"] == "session/read" {
				reads++
			}
		}
		if reads >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("permission session event did not reach the in-flight review")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(requester.release)
	_, outcome := drainZCode(t, run)
	if outcome.Status != statusCompleted {
		t.Fatalf("single-flight permission failed: %+v", outcome)
	}
	if calls := requester.calls.Load(); calls != 1 {
		t.Fatalf("permission reviews = %d, want 1", calls)
	}
}

func TestZCodeRuntimePermissionResolveFailureRemainsFailed(t *testing.T) {
	inv, _ := zcodeFixtureInvocation(t, "permission-resolve-failed")
	run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainZCode(t, run)
	if outcome.Status != statusFailed || !strings.Contains(outcome.Error, "permission") {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestZCodeRuntimePermissionReviewerAllowsOnlyExplicitAllow(t *testing.T) {
	for _, decision := range []string{"allow", "deny"} {
		t.Run(decision, func(t *testing.T) {
			inv, record := zcodeFixtureInvocation(t, "permission")
			reviewer := &permission.Reviewer{Requester: zcodeRequester{decision: decision}, Timeout: time.Second}
			run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir(), PermissionReviewer: reviewer})
			if err != nil {
				t.Fatal(err)
			}
			_, outcome := drainZCode(t, run)
			if decision == "allow" && outcome.Status != statusCompleted {
				t.Fatalf("allowed permission failed: %+v", outcome)
			}
			if decision == "deny" && outcome.Status != statusFailed {
				t.Fatalf("denied permission did not fail: %+v", outcome)
			}
			commands := zcodeMethodRequests(zcodeFixtureRequests(t, record), "v4/command")
			if len(commands) != 3 {
				t.Fatalf("commands = %#v", commands)
			}
			payload := commands[2]["params"].(map[string]any)["payload"].(map[string]any)
			answer := payload["answer"].(map[string]any)
			if decision == "allow" && answer["optionId"] != "allow-once" {
				t.Fatalf("allow answer = %#v", answer)
			}
			if decision == "deny" && answer["action"] != "decline" {
				t.Fatalf("deny answer = %#v", answer)
			}
		})
	}
}

func TestZCodeRuntimeGuideSteerCAS(t *testing.T) {
	inv, record := zcodeFixtureInvocation(t, "guide")
	run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir(), ExposeTurnStarted: true})
	if err != nil {
		t.Fatal(err)
	}
	waitForZCodeTurnID(t, run, "turn-1")
	ack, err := run.Steer(t.Context(), SteerRequest{ExpectedTurnID: "turn-1", Input: "more"})
	if err != nil || ack.TurnID != "turn-1" {
		t.Fatalf("steer ack=%+v error=%v", ack, err)
	}
	_, _ = drainZCode(t, run)
	commands := zcodeMethodRequests(zcodeFixtureRequests(t, record), "v4/command")
	if len(commands) != 3 {
		t.Fatalf("guide command missing: %#v", commands)
	}
	payload := commands[2]["params"].(map[string]any)["payload"].(map[string]any)
	if payload["requestedDelivery"] != "guide" || payload["text"] != "more" {
		t.Fatalf("guide payload = %#v", payload)
	}
}

func TestZCodeRuntimeSteerRejectsMismatchAndUnconfirmedGuide(t *testing.T) {
	inv, _ := zcodeFixtureInvocation(t, "guide")
	run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir(), ExposeTurnStarted: true})
	if err != nil {
		t.Fatal(err)
	}
	waitForZCodeTurnID(t, run, "turn-1")
	_, steerErr := run.Steer(t.Context(), SteerRequest{ExpectedTurnID: "other", Input: "more"})
	var steer *SteerError
	if !errors.As(steerErr, &steer) || steer.Effect != "definitely_not_applied" || steer.Reason != "target_mismatch" {
		t.Fatalf("steer error = %#v", steerErr)
	}
	_, _ = drainZCode(t, run)

	inv, _ = zcodeFixtureInvocation(t, "guide-rejected")
	run, err = newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir(), ExposeTurnStarted: true})
	if err != nil {
		t.Fatal(err)
	}
	waitForZCodeTurnID(t, run, "turn-1")
	_, steerErr = run.Steer(t.Context(), SteerRequest{ExpectedTurnID: "turn-1", Input: "more"})
	if !errors.As(steerErr, &steer) || steer.Effect != "uncertain" || steer.Reason != "ack_mismatch" {
		t.Fatalf("unconfirmed guide error = %#v", steerErr)
	}
	_, _ = drainZCode(t, run)
}

func TestZCodeRuntimeTurnFailedWithOutputIsNotCompleted(t *testing.T) {
	inv, _ := zcodeFixtureInvocation(t, "turn-failed")
	run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainZCode(t, run)
	if outcome.Status != statusFailed || outcome.Error != "provider refused the request" || outcome.Output != "Hello world" {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestZCodeRuntimeTimeoutAndCancel(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		budget time.Duration
		cancel bool
		status string
	}{
		{name: "timeout", budget: 150 * time.Millisecond, status: statusTimeout},
		{name: "cancel", cancel: true, status: statusAborted},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			inv, _ := zcodeFixtureInvocation(t, "cancel")
			ctx, cancel := contextWithCancel(t)
			defer cancel()
			run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(ctx, "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir(), Budget: testCase.budget, ExposeTurnStarted: true})
			if err != nil && !testCase.cancel {
				t.Fatal(err)
			}
			if err != nil {
				return
			}
			if testCase.cancel {
				waitForZCodeTurnID(t, run, "turn-1")
				cancel()
			}
			_, outcome := drainZCode(t, run)
			if outcome.Status != testCase.status || !outcome.ExitConfirmed {
				t.Fatalf("outcome = %+v", outcome)
			}
		})
	}
}

func TestZCodeRuntimePartialAndCoalescedFrames(t *testing.T) {
	for _, mode := range []string{"half-frame", "sticky"} {
		t.Run(mode, func(t *testing.T) {
			inv, _ := zcodeFixtureInvocation(t, mode)
			run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			_, outcome := drainZCode(t, run)
			if outcome.Status != statusFailed || !outcome.ExitConfirmed || (!strings.Contains(outcome.Error, "EOF") && !strings.Contains(outcome.Error, "exited before the turn finished")) {
				t.Fatalf("outcome = %+v", outcome)
			}
		})
	}
}

func TestZCodeRuntimeRejectsUnsupportedArguments(t *testing.T) {
	inv, _ := zcodeFixtureInvocation(t, "normal")
	_, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir(), AgentArgs: []string{"--model", "other"}})
	if err == nil {
		t.Fatal("expected custom arguments to be rejected")
	}
}

func TestZCodeRuntimeAcceptsDirectCommandEnvelope(t *testing.T) {
	inv, _ := zcodeFixtureInvocation(t, "direct-envelope")
	run, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir(), RuntimeHome: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, outcome := drainZCode(t, run)
	if outcome.Status != statusCompleted || outcome.Output != "Hello world" {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestZCodeProbeHandlesRuntimePreferencesBeforeDirectCreateResult(t *testing.T) {
	inv, record := zcodeFixtureInvocation(t, "direct-probe-preferences")
	probe, err := ProbeZCode(t.Context(), inv, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if probe.AuthenticationRequired || len(probe.Models.Models) != 2 {
		t.Fatalf("probe = %+v", probe)
	}
	requests := zcodeFixtureRequests(t, record)
	var sawPreferences, sawPreferencesReply bool
	for _, request := range requests {
		if request["id"] == "server-runtime-prefs" {
			sawPreferences = true
			if result, ok := request["result"].(map[string]any); ok && result["memoryEnabled"] == false {
				sawPreferencesReply = true
			}
		}
	}
	if !sawPreferences || !sawPreferencesReply {
		t.Fatalf("runtime preferences exchange incomplete: requested=%v replied=%v", sawPreferences, sawPreferencesReply)
	}
}

func TestZCodeProbeAuthenticationAndCatalog(t *testing.T) {
	inv, _ := zcodeFixtureInvocation(t, "normal")
	probe, err := ProbeZCode(t.Context(), inv, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if probe.AuthenticationRequired || len(probe.Models.Models) != 2 || probe.Models.Models[0].ID != "zai/glm-5.4" {
		t.Fatalf("probe = %+v", probe)
	}
	inv, _ = zcodeFixtureInvocation(t, "auth-required")
	probe, err = ProbeZCode(t.Context(), inv, t.TempDir())
	if err != nil || !probe.AuthenticationRequired {
		t.Fatalf("auth probe = %+v error=%v", probe, err)
	}
}

func TestZCodeCatalogMergesAllConfiguredProviders(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "provider_config.json")
	config := `{"schemaVersion":1,"config":{"providerConfigRules":{"providerRules":[{"providerId":"provider-a","providerName":"A","config":{"personalModelIds":["model-a"],"modelOrder":["model-a"]}},{"providerId":"provider-b","providerName":"B","config":{"personalModelIds":["model-b"],"modelOrder":["model-b"]}}]},"modelConfigRules":{"providerModelRules":[{"providerId":"provider-b","modelId":"model-b","config":{"properties":{"contextWindow":32000},"optionSpecs":{"reasoningLevel":{"values":["\u4f4e","\u4e2d","\u9ad8","\u8f83\u9ad8","\u6700\u9ad8"]}}}}]}}}`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	var snapshot zcodeSnapshot
	if err := json.Unmarshal([]byte(`{"settings":{"model":{"current":{"providerId":"provider-a","modelId":"model-a"},"available":[{"ref":{"providerId":"provider-a","modelId":"model-a"},"label":"A"}]}}}`), &snapshot); err != nil {
		t.Fatal(err)
	}
	catalog := zcodeCatalogWithProviderConfig(&snapshot, configPath)
	if len(catalog.Models) != 2 {
		t.Fatalf("catalog = %+v", catalog)
	}
	for _, model := range catalog.Models {
		switch model.ID {
		case "provider-a/model-a":
			if !model.Default {
				t.Fatalf("current model lost default: %+v", model)
			}
		case "provider-b/model-b":
			if model.ContextWindow != 32000 {
				t.Fatalf("configured context window missing: %+v", model)
			}
			if model.Effort == nil || model.Effort.Default != "max" || len(model.Effort.Options) != 5 {
				t.Fatalf("configured reasoning levels missing: %+v", model)
			}
		default:
			t.Fatalf("unexpected model: %+v", model)
		}
	}
}

func TestZCodeReasoningLevelMapsLocalizedValues(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "provider_config.json")
	config := `{"schemaVersion":1,"config":{"modelConfigRules":{"providerModelRules":[{"providerId":"provider-step","modelId":"step-5","config":{"optionSpecs":{"reasoningLevel":{"values":["\u4f4e","\u4e2d","\u9ad8","\u8f83\u9ad8","\u6700\u9ad8"]}}}}]}}}`
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := zcodeReasoningLevel("provider-step/step-5", "max", configPath); got != "\u6700\u9ad8" {
		t.Fatalf("reasoning level = %q, want \u6700\u9ad8", got)
	}
	if got := zcodeReasoningLevel("provider-step/step-5", "high", configPath); got != "\u9ad8" {
		t.Fatalf("reasoning level = %q, want \u9ad8", got)
	}
	if got := zcodeReasoningLevel("provider-other/model", "max", configPath); got != "max" {
		t.Fatalf("unconfigured reasoning level = %q, want max", got)
	}
}

func TestZCodeCatalogDefaultsAndEfforts(t *testing.T) {
	var snapshot zcodeSnapshot
	if err := json.Unmarshal([]byte(`{"settings":{"model":{"current":{"providerId":"zai","modelId":"glm-5.3"},"available":[{"ref":{"providerId":"zai","modelId":"glm-5.3"},"label":"GLM 5.3","reasoning":{"levels":[{"value":"high","label":"High"}],"defaultLevel":"high"}}]}}}`), &snapshot); err != nil {
		t.Fatal(err)
	}
	models := zcodeCatalog(&snapshot)
	if len(models.Models) != 1 || !models.Models[0].Default || models.Models[0].Effort == nil {
		t.Fatalf("catalog = %+v", models)
	}
}

func TestZCodeMCPRejectsInvalidTransport(t *testing.T) {
	if _, err := zcodeMCPServers(json.RawMessage(`{"mcpServers":{"bad":{"url":"https://example.test/mcp","command":"tool"}}}`)); err == nil {
		t.Fatal("expected an ambiguous MCP transport to fail")
	}
}

func TestZCodeInvocationDoesNotMutateEnvironment(t *testing.T) {
	env := map[string]string{"ZCODE_PERSONAL_PROVIDER_CONFIG_FILE": `D:\custom\provider.json`}
	before := renderEnvironment(env)
	inv := ZCodeInvocation("ZCode.exe", env)
	if !reflect.DeepEqual(before, renderEnvironment(env)) {
		t.Fatal("environment was mutated")
	}
	if !strings.Contains(strings.Join(inv.Env, "\n"), `ZCODE_PERSONAL_PROVIDER_CONFIG_FILE=D:\custom\provider.json`) {
		t.Fatalf("personal override missing: %v", inv.Env)
	}
}

func TestZCodeProbeDeadline(t *testing.T) {
	inv, _ := zcodeFixtureInvocation(t, "normal")
	ctx, cancel := context.WithTimeout(t.Context(), time.Nanosecond)
	defer cancel()
	_, err := ProbeZCode(ctx, inv, t.TempDir())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v", err)
	}
}

func TestZCodeRuntimeHomePersistsAcrossStarts(t *testing.T) {
	inv, record := zcodeFixtureInvocation(t, "normal")
	home := t.TempDir()
	backend := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)})
	workspace := t.TempDir()
	t.Setenv("ZCODE_FAKE_WORKSPACE", workspace)
	first, err := backend.Start(t.Context(), "hello", RunSpec{Dir: workspace, RuntimeHome: home})
	if err != nil {
		t.Fatal(err)
	}
	_, firstOutcome := drainZCode(t, first)
	if firstOutcome.Status != statusCompleted {
		t.Fatalf("first outcome = %+v", firstOutcome)
	}
	if info, err := os.Stat(filepath.Join(home, "data", ".zcode")); err != nil || !info.IsDir() {
		t.Fatalf("stable session storage root missing: %v", err)
	}
	second, err := backend.Start(t.Context(), "continue", RunSpec{Dir: t.TempDir(), RuntimeHome: home, ResumeID: firstOutcome.SessionID, ResumeRequired: true})
	if err != nil {
		t.Fatal(err)
	}
	_, secondOutcome := drainZCode(t, second)
	if secondOutcome.Status != statusCompleted || secondOutcome.SessionID != firstOutcome.SessionID {
		t.Fatalf("second outcome = %+v", secondOutcome)
	}
	requests := zcodeFixtureRequests(t, record)
	if len(zcodeMethodRequests(requests, "session/resume")) != 1 {
		t.Fatalf("stable home did not resume: %#v", requests)
	}
	commands := zcodeMethodRequests(requests, "v4/command")
	if len(commands) != 3 || commands[2]["params"].(map[string]any)["type"] != "sendText" {
		t.Fatalf("resume did not start the current turn: %#v", commands)
	}
}

func TestZCodeProviderConfigCopiesRefreshesAndKeepsLastGoodCopy(t *testing.T) {
	source := filepath.Join(t.TempDir(), "provider.json")
	if err := protectPrivateDir(filepath.Dir(source)); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(filepath.Dir(source), "provider_config.json")
	if err := os.WriteFile(source, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	copied, err := zcodeSyncProviderConfig(source, destination)
	if err != nil || !copied {
		t.Fatalf("initial copy = %v, %v", copied, err)
	}
	first, err := os.ReadFile(destination)
	if err != nil || string(first) != `{"version":1}` {
		t.Fatalf("copy = %q, %v", first, err)
	}
	copied, err = zcodeSyncProviderConfig(source, destination)
	if err != nil || copied {
		t.Fatalf("unchanged source recopied = %v, %v", copied, err)
	}
	if err := os.WriteFile(destination, []byte(`{"runtime":"refresh"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	copied, err = zcodeSyncProviderConfig(source, destination)
	if err != nil || !copied {
		t.Fatalf("runtime refresh was not replaced by source = %v, %v", copied, err)
	}
	if err := os.WriteFile(source, []byte(`{"version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	copied, err = zcodeSyncProviderConfig(source, destination)
	if err != nil || !copied {
		t.Fatalf("changed source was not copied = %v, %v", copied, err)
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	copied, err = zcodeSyncProviderConfig(source, destination)
	if err != nil || copied {
		t.Fatalf("missing source changed the retained copy = %v, %v", copied, err)
	}
	retained, err := os.ReadFile(destination)
	if err != nil || string(retained) != `{"version":2}` {
		t.Fatalf("retained copy = %q, %v", retained, err)
	}
}

func TestZCodeEnsurePrivateDirCreatesOwnerOnlyDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "private")
	if err := zcodeEnsurePrivateDir(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		t.Fatalf("private directory = %v, %v", info, err)
	}
	if runtime.GOOS != "windows" && !privateModeMatches(info, 0o700) {
		t.Fatalf("private directory permissions = %v", info.Mode().Perm())
	}
}

func TestZCodeCredentialsInheritanceRefreshesAndRetainsPrivateCopy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	sourceDir := filepath.Join(home, ".zcode", "v2")
	if err := zcodeEnsurePrivateDir(sourceDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "credentials.json"), []byte(`{"oauth":"ciphertext-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "credential-source"), []byte("os\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	destinationDir := filepath.Join(t.TempDir(), "data", ".zcode", "v2")
	if err := zcodeSyncCredentials(map[string]string{"ZCODE_DATA_BASE_DIR": t.TempDir()}, destinationDir); err != nil {
		t.Fatal(err)
	}
	credentials := filepath.Join(destinationDir, "credentials.json")
	content, err := os.ReadFile(credentials)
	if err != nil || string(content) != `{"oauth":"ciphertext-1"}` {
		t.Fatalf("credential copy = %q, %v", content, err)
	}
	pin, err := os.ReadFile(filepath.Join(destinationDir, "credential-source"))
	if err != nil || string(pin) != "os\n" {
		t.Fatalf("credential source = %q, %v", pin, err)
	}
	if err := os.WriteFile(credentials, []byte(`{"runtime":"refresh"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := zcodeSyncCredentials(nil, destinationDir); err != nil {
		t.Fatal(err)
	}
	content, err = os.ReadFile(credentials)
	if err != nil || string(content) != `{"oauth":"ciphertext-1"}` {
		t.Fatalf("unchanged source did not replace runtime refresh: %q, %v", content, err)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "credentials.json"), []byte(`{"oauth":"ciphertext-2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := zcodeSyncCredentials(nil, destinationDir); err != nil {
		t.Fatal(err)
	}
	content, err = os.ReadFile(credentials)
	if err != nil || string(content) != `{"oauth":"ciphertext-2"}` {
		t.Fatalf("changed source was not copied: %q, %v", content, err)
	}
	if err := os.Remove(filepath.Join(sourceDir, "credentials.json")); err != nil {
		t.Fatal(err)
	}
	if err := zcodeSyncCredentials(nil, destinationDir); err != nil {
		t.Fatal(err)
	}
	content, err = os.ReadFile(credentials)
	if err != nil || string(content) != `{"oauth":"ciphertext-2"}` {
		t.Fatalf("missing source removed retained credentials: %q, %v", content, err)
	}
}

func TestZCodePrivateInvocationKeepsPersonalConfigPinnedAfterSourceRemoval(t *testing.T) {
	source := filepath.Join(t.TempDir(), "provider.json")
	if err := protectPrivateDir(filepath.Dir(source)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	privateRoot := t.TempDir()
	if err := protectPrivateDir(filepath.Join(privateRoot, "data")); err != nil {
		t.Fatal(err)
	}
	inv := NewInvocation("zcode", nil).WithEnvironment(map[string]string{"ZCODE_PERSONAL_PROVIDER_CONFIG_FILE": source})
	inv, err := zcodePrivateInvocation(inv, privateRoot)
	if err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(privateRoot, "provider_config.json")
	if got := zcodeInvocationEnvironment(inv)["ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"]; got != copyPath {
		t.Fatalf("personal source = %q, want %q", got, copyPath)
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	inv, err = zcodePrivateInvocation(inv, privateRoot)
	if err != nil {
		t.Fatal(err)
	}
	if got := zcodeInvocationEnvironment(inv)["ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"]; got != copyPath {
		t.Fatalf("personal source fell back after removal: %q", got)
	}
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Fatalf("global source was unexpectedly recreated: %v", err)
	}
}

func TestZCodePrivateInvocationFailsWithoutInitialPersonalConfig(t *testing.T) {
	source := filepath.Join(t.TempDir(), "missing-provider.json")
	if err := protectPrivateDir(filepath.Dir(source)); err != nil {
		t.Fatal(err)
	}
	inv := NewInvocation("zcode", nil).WithEnvironment(map[string]string{"ZCODE_PERSONAL_PROVIDER_CONFIG_FILE": source})
	if _, err := zcodePrivateInvocation(inv, t.TempDir()); err == nil {
		t.Fatal("expected missing initial personal config to fail")
	}
}

func TestZCodePrivateInvocationPinsIsolatedCredentials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	sourceDir := filepath.Join(home, ".zcode", "v2")
	if err := zcodeEnsurePrivateDir(sourceDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "credentials.json"), []byte(`{"oauth":"ciphertext"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	privateRoot := t.TempDir()
	inv, err := zcodePrivateInvocation(NewInvocation("zcode", nil), privateRoot)
	if err != nil {
		t.Fatal(err)
	}
	env := zcodeInvocationEnvironment(inv)
	want := filepath.Join(privateRoot, "data", ".zcode", "v2", "credentials.json")
	if env["ZCODE_CREDENTIALS_FILE"] != want {
		t.Fatalf("credentials path = %q, want %q", env["ZCODE_CREDENTIALS_FILE"], want)
	}
	if env["ZCODE_DATA_BASE_DIR"] != filepath.Join(privateRoot, "data") {
		t.Fatalf("data root = %q", env["ZCODE_DATA_BASE_DIR"])
	}
	if env["HOME"] != privateRoot || env["USERPROFILE"] != privateRoot {
		t.Fatalf("OS home = %q / %q, want %q", env["HOME"], env["USERPROFILE"], privateRoot)
	}
}

func TestZCodePrivateInvocationAcceptsWorldReadableExternalSources(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	sourceDir := filepath.Join(home, ".zcode", "v2")
	if err := os.MkdirAll(sourceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"credentials.json":  `{"oauth":"ciphertext"}`,
		"credential-source": "fixture-source",
	} {
		if err := os.WriteFile(filepath.Join(sourceDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	privateRoot := t.TempDir()
	inv, err := zcodePrivateInvocation(NewInvocation("zcode", nil), privateRoot)
	if err != nil {
		t.Fatal(err)
	}
	destination := zcodeInvocationEnvironment(inv)["ZCODE_CREDENTIALS_FILE"]
	if _, err := privatefs.ReadFile(destination, 4<<20); err != nil {
		t.Fatalf("isolated credential is not owner-only: %v", err)
	}
}

func TestZCodeRuntimeRequiresRuntimeHome(t *testing.T) {
	inv, _ := zcodeFixtureInvocation(t, "normal")
	_, err := newZCodeRuntime(Profile{Program: inv.Program, Env: zcodeInvocationEnvironment(inv)}).Start(t.Context(), "hello", RunSpec{Dir: t.TempDir()})
	if err == nil {
		t.Fatal("expected missing Runtime home to fail")
	}
}

func TestZCodeOfficialAuthHeadersReturnEmpty(t *testing.T) {
	for _, method := range []string{"interaction/requestOfficialMcpAuthHeaders", "interaction/requestProviderRuntimeHeaders"} {
		t.Run(method, func(t *testing.T) {
			var output bytes.Buffer
			turn := &zcodeTurn{proc: &zcodeProcess{conn: newZCodeConn(&output, nil)}}
			if err := turn.handle(zcodeFrame{ID: json.RawMessage(`"server-1"`), Method: method}); err != nil {
				t.Fatal(err)
			}
			var response struct {
				Result struct {
					Headers map[string]string `json:"headers"`
				} `json:"result"`
			}
			if err := json.Unmarshal(output.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Result.Headers == nil || len(response.Result.Headers) != 0 {
				t.Fatalf("headers = %#v, want empty object", response.Result.Headers)
			}
		})
	}
}

func TestZCodeHandleEventAcceptsSingleEventObject(t *testing.T) {
	turn := &zcodeTurn{
		profile:   Profile{Logger: slog.Default()},
		sessionID: "sess_single",
		requests:  newModelRequestClock(GranularityDelta),
		wake:      make(chan struct{}, 1),
	}
	raw := json.RawMessage(`{"eventId":"evt-1","sessionId":"sess_single","turnId":"turn-1","seq":1,"timestamp":1796315000000,"type":"turn.completed","payload":{"status":"success","durationMs":10}}`)
	if err := turn.handleEvent(raw); err != nil {
		t.Fatal(err)
	}
	if !turn.terminal || turn.terminalStatus != "" {
		t.Fatalf("terminal=%v status=%q", turn.terminal, turn.terminalStatus)
	}
}

func TestZCodeEmitAfterFinishIsIgnored(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	turn := &zcodeTurn{
		runCtx: ctx, cancel: cancel,
		events: make(chan Event, 1), outcome: make(chan Outcome, 1), done: make(chan struct{}),
	}
	turn.finish(Outcome{Status: statusCompleted})
	turn.emit(Event{Kind: EventText, Body: "late"})
	if _, ok := <-turn.events; ok {
		t.Fatal("event emitted after the event stream closed")
	}
}

func TestZCodeWaitPermissionsStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	turn := &zcodeTurn{runCtx: ctx, pendingPermissions: 1}
	done := make(chan error, 1)
	go func() { done <- turn.waitPermissions(ctx) }()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waitPermissions error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waitPermissions did not stop after cancellation")
	}
}

func TestZCodeWaitPermissionsStopsOnConnectionClose(t *testing.T) {
	var output syncBuffer
	conn := newZCodeConn(&output, nil)
	turn := &zcodeTurn{proc: &zcodeProcess{conn: conn}, pendingPermissions: 1}
	done := make(chan error, 1)
	go func() { done <- turn.waitPermissions(t.Context()) }()
	conn.closeWithError(errors.New("closed"))
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("waitPermissions error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waitPermissions did not stop after connection close")
	}
}

func TestZCodeUserInputForgetsRequestWhenConnectionCloses(t *testing.T) {
	var output syncBuffer
	conn := newZCodeConn(&output, nil)
	bridge := NewHumanInteractionBridge(nil)
	turn := &zcodeTurn{
		proc: &zcodeProcess{conn: conn}, runCtx: t.Context(), sessionID: "session-1",
		spec: RunSpec{HumanInteraction: bridge},
	}
	if err := turn.handle(zcodeFrame{
		ID: json.RawMessage(`"input-1"`), Method: "interaction/requestUserInput",
		Params: json.RawMessage(`{"requestId":"interaction-1","prompt":"Continue?","freeText":true}`),
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for !bridge.Waiting() {
		if time.Now().After(deadline) {
			t.Fatal("human interaction request was not registered")
		}
		time.Sleep(time.Millisecond)
	}
	conn.closeWithError(errors.New("closed"))
	for bridge.Waiting() {
		if time.Now().After(deadline) {
			t.Fatal("human interaction request was not forgotten after connection close")
		}
		time.Sleep(time.Millisecond)
	}
	turn.mu.Lock()
	pending := turn.pendingPermissions
	turn.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pendingPermissions = %d, want 0", pending)
	}
}

func TestZCodePermissionRequestRepliesToFrameID(t *testing.T) {
	for _, decision := range []string{"allow", "deny"} {
		t.Run(decision, func(t *testing.T) {
			workspace := t.TempDir()
			if err := os.WriteFile(filepath.Join(workspace, "review.py"), []byte("print('reviewed')\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var output syncBuffer
			turn := &zcodeTurn{
				proc: &zcodeProcess{conn: newZCodeConn(&output, nil)}, runCtx: t.Context(), sessionID: "session-1",
				spec: RunSpec{Dir: workspace, PermissionReviewer: &permission.Reviewer{Requester: zcodeRequester{decision: decision}, Timeout: time.Second}},
			}
			frame := zcodeFrame{
				ID: json.RawMessage(`"rpc-1"`), Method: "interaction/requestPermission",
				Params: json.RawMessage(`{"requestId":"interaction-1","toolName":"bash","input":{"command":"python review.py"},"options":[{"optionId":"allow-once","kind":"allowOnce"}]}`),
			}
			if err := turn.handleInteractionRequest(frame); err != nil {
				t.Fatal(err)
			}
			deadline := time.After(time.Second)
			for !strings.Contains(output.String(), `"id":"rpc-1"`) {
				select {
				case <-deadline:
					t.Fatalf("permission RPC received no reply: %s", output.String())
				case <-time.After(time.Millisecond):
				}
			}
			if !strings.Contains(output.String(), `"decision":"`+decision+`"`) {
				t.Fatalf("permission RPC reply = %s", output.String())
			}
		})
	}
}

type zcodeCountingRequester struct{ calls int }

func (r *zcodeCountingRequester) Request(_ string, _ map[string]any, respond func(json.RawMessage) error) error {
	r.calls++
	return respond(json.RawMessage(`{"decision":"allow","message":"fixture"}`))
}
func (*zcodeCountingRequester) Forget(string) {}

func TestZCodePermissionDuplicateDoesNotReviewTwice(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "review.py"), []byte("print('reviewed')\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var output syncBuffer
	capture := &zcodeCountingRequester{}
	turn := &zcodeTurn{
		proc: &zcodeProcess{conn: newZCodeConn(&output, nil)}, runCtx: t.Context(), sessionID: "session-1",
		spec: RunSpec{Dir: workspace, PermissionReviewer: &permission.Reviewer{Requester: capture, Timeout: time.Second}},
	}
	request := zcodePermission{
		InteractionID: "interaction-1", ToolName: "bash", Input: map[string]any{"command": "python review.py"},
		Options: []zcodePermissionOption{{OptionID: "allow-once", Kind: "allowOnce"}},
	}
	turn.resolvePermissionRequest(json.RawMessage(`"rpc-1"`), request)
	turn.resolvePermissionRequest(json.RawMessage(`"rpc-2"`), request)
	if capture.calls != 1 {
		t.Fatalf("reviewer calls = %d, want 1", capture.calls)
	}
	if !strings.Contains(output.String(), `"id":"rpc-1"`) || !strings.Contains(output.String(), `"id":"rpc-2"`) {
		t.Fatalf("duplicate RPC did not receive both replies: %s", output.String())
	}
}

func TestZCodePermissionNotificationIsNotDropped(t *testing.T) {
	var output syncBuffer
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	turn := &zcodeTurn{proc: &zcodeProcess{conn: newZCodeConn(&output, nil)}, runCtx: ctx, sessionID: "session-1"}
	if err := turn.handle(zcodeFrame{
		Method: "interaction/requestPermission",
		Params: json.RawMessage(`{"requestId":"interaction-1","toolName":"bash","input":{"command":"echo ok"},"options":[{"optionId":"allow-once","kind":"allowOnce"}]}`),
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(time.Second)
	for !strings.Contains(output.String(), `"type":"resolveInteraction"`) {
		select {
		case <-deadline:
			t.Fatalf("permission notification was dropped: %s", output.String())
		case <-time.After(time.Millisecond):
		}
	}
}

func TestZCodeUserInputDoesNotBlockReader(t *testing.T) {
	var output syncBuffer
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	requests := make(chan Event, 1)
	bridge := NewHumanInteractionBridge(func(event Event) { requests <- event })
	defer bridge.Close()
	turn := &zcodeTurn{
		proc: &zcodeProcess{conn: newZCodeConn(&output, nil)}, runCtx: ctx, sessionID: "session-1",
		spec: RunSpec{HumanInteraction: bridge},
	}
	handled := make(chan error, 1)
	go func() {
		handled <- turn.handle(zcodeFrame{
			ID: json.RawMessage(`"input-1"`), Method: "interaction/requestUserInput",
			Params: json.RawMessage(`{"requestId":"interaction-1","prompt":"Continue?","freeText":true}`),
		})
	}()
	select {
	case err := <-handled:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("requestUserInput blocked the protocol reader")
	}
	select {
	case <-requests:
	case <-time.After(time.Second):
		t.Fatal("human interaction request was not emitted")
	}
	cancel()
	deadline := time.After(time.Second)
	for !strings.Contains(output.String(), `"id":"input-1"`) {
		select {
		case <-deadline:
			t.Fatalf("cancelled user input received no reply: %s", output.String())
		case <-time.After(time.Millisecond):
		}
	}
	if !strings.Contains(output.String(), `"action":"decline"`) {
		t.Fatalf("cancelled user input reply = %s", output.String())
	}
}

func TestZCodePermissionReviewIncludesScriptEvidence(t *testing.T) {
	workspace := t.TempDir()
	const body = "print('reviewed')\n"
	if err := os.WriteFile(filepath.Join(workspace, "review.py"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	capture := &permissionCaptureRequester{}
	var output syncBuffer
	turn := &zcodeTurn{
		proc: &zcodeProcess{conn: newZCodeConn(&output, nil)}, runCtx: t.Context(), sessionID: "session-1",
		spec: RunSpec{Dir: workspace, PermissionReviewer: &permission.Reviewer{Requester: capture, Timeout: time.Second}},
	}
	turn.resolvePermissionRequest(json.RawMessage(`"permission-1"`), zcodePermission{
		InteractionID: "interaction-1", ToolName: "bash", Input: map[string]any{"command": "python review.py"},
		Options: []zcodePermissionOption{{OptionID: "allow-once", Kind: "allowOnce"}},
	})
	assertPermissionScriptEvidence(t, capture.request, body)
}

func waitForZCodeTurnID(t *testing.T, run *Run, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := run.Steer(t.Context(), SteerRequest{ExpectedTurnID: "wait-only", Input: "wait"})
		var steer *SteerError
		if errors.As(err, &steer) && steer.ActualTurnID == want {
			return
		}
		if err == nil || !errors.As(err, &steer) || steer.Reason != "target_mismatch" {
			t.Fatalf("waiting for turn %q: %v", want, err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("ZCode turn %q was not published: %v", want, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func drainZCode(t *testing.T, run *Run) ([]Event, Outcome) {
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
			t.Fatal("ZCode run did not finish")
		}
	}
}

type zcodeBlockingRequester struct {
	started chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (r *zcodeBlockingRequester) Request(_ string, _ map[string]any, respond func(json.RawMessage) error) error {
	if r.calls.Add(1) == 1 {
		close(r.started)
	}
	<-r.release
	return respond(json.RawMessage(`{"decision":"allow"}`))
}

func (*zcodeBlockingRequester) Forget(string) {}

type zcodeRequester struct{ decision string }

func (z zcodeRequester) Request(id string, _ map[string]any, respond func(json.RawMessage) error) error {
	return respond(json.RawMessage(`{"decision":"` + z.decision + `"}`))
}
func (zcodeRequester) Forget(string) {}

func contextWithCancel(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithCancel(t.Context())
}
