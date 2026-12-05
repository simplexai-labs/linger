package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

type fakeBackend struct {
	session   *native.Run
	onExecute func(native.RunSpec)
}

func TestPrepareMCPPreservesContextCause(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	results := make(chan native.Outcome, 1)
	messages := make(chan native.Event)
	close(messages)
	executor := Executor{NewBackend: func(string, native.Profile) (native.Runtime, error) {
		return fakeBackend{session: &native.Run{Events: messages, Outcome: results}, onExecute: func(native.RunSpec) {
			cancel()
			results <- native.Outcome{Status: "failed", Error: "MCP query canceled"}
			close(results)
		}}, nil
	}}
	_, err := executor.PrepareMCP(ctx, OperationSpec{Provider: "codex", ExecutablePath: "/bin/codex", WorkingDirectory: t.TempDir()})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("prepare lost context cancellation: %v", err)
	}
}

func (f fakeBackend) Start(_ context.Context, _ string, options native.RunSpec) (*native.Run, error) {
	if f.onExecute != nil {
		f.onExecute(options)
	}
	return f.session, nil
}

func TestExecutorMapsProviderEventsAndResult(t *testing.T) {
	messages := make(chan native.Event, 1)
	results := make(chan native.Outcome, 1)
	messages <- native.Event{Kind: native.EventText, Body: "hello"}
	close(messages)
	results <- native.Outcome{Status: "completed", Output: "done", SessionID: "thread-1"}
	close(results)

	var events []protocol.Event
	executor := Executor{
		NewBackend: func(string, native.Profile) (native.Runtime, error) {
			return fakeBackend{session: &native.Run{Events: messages, Outcome: results}}, nil
		},
	}
	execution, err := executor.Start(context.Background(), OperationSpec{
		Provider:         "codex",
		ExecutablePath:   "/bin/codex",
		WorkingDirectory: "/tmp",
		Prompt:           "hello",
		Timeout:          10 * time.Second,
	}, func(_ context.Context, event protocol.Event) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	result := <-execution.Result
	if result.Status != "completed" || result.Output != "done" || result.SessionID != "thread-1" {
		t.Fatalf("unexpected result: %+v", result)
	}
	if len(events) != 1 || events[0].Type != protocol.EventOperationEvent {
		t.Fatalf("unexpected events: %+v", events)
	}
	var normalized map[string]any
	if err := json.Unmarshal(events[0].Payload, &normalized); err != nil {
		t.Fatal(err)
	}
	if normalized["type"] != "message.delta" || normalized["delta"] != "hello" {
		t.Fatalf("provider event was not normalized for Runner Gateway: %+v", normalized)
	}
}

func TestExecutorPreservesCleanupFailureAfterEventWriteFailure(t *testing.T) {
	messages := make(chan native.Event, 1)
	messages <- native.Event{Kind: native.EventText, Body: "partial"}
	close(messages)
	results := make(chan native.Outcome, 1)
	results <- native.Outcome{Status: "failed", ExitUnconfirmed: true}
	close(results)
	executor := Executor{NewBackend: func(string, native.Profile) (native.Runtime, error) {
		return fakeBackend{session: &native.Run{Events: messages, Outcome: results}}, nil
	}}
	execution, err := executor.Start(t.Context(), OperationSpec{
		OperationKind: "run.start", Provider: "codex", ExecutablePath: "/bin/codex",
		WorkingDirectory: t.TempDir(), TaskID: "cleanup-event-failure",
	}, func(context.Context, protocol.Event) error {
		return errors.New("event ledger unavailable")
	})
	if err != nil {
		t.Fatal(err)
	}
	result := <-execution.Result
	if result.Status != "failed" || !result.CleanupUnconfirmed || !strings.Contains(result.Error, "event ledger unavailable") {
		t.Fatalf("event failure lost cleanup evidence: %+v", result)
	}
}

func TestExecutorSynthesizesResultOnlyRunOutput(t *testing.T) {
	messages := make(chan native.Event, 1)
	messages <- native.Event{Kind: native.EventStatus, Status: "running", TurnID: "native-turn"}
	results := make(chan native.Outcome, 1)
	close(messages)
	results <- native.Outcome{Status: "completed", Output: "final only", SessionID: "session-1"}
	close(results)

	var events []protocol.Event
	executor := Executor{NewBackend: func(string, native.Profile) (native.Runtime, error) {
		return fakeBackend{session: &native.Run{Events: messages, Outcome: results}}, nil
	}}
	execution, err := executor.Start(context.Background(), OperationSpec{
		OperationKind: "run.start", Provider: "claude", ExecutablePath: "/bin/claude",
		WorkingDirectory: "/tmp", TaskID: "run-result-only",
	}, func(_ context.Context, event protocol.Event) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	result := <-execution.Result
	if result.Status != "completed" || result.Output != "final only" || result.SessionID != "session-1" {
		t.Fatalf("unexpected result: %+v", result)
	}
	if len(events) != 2 {
		t.Fatalf("events=%+v, want native start and final output", events)
	}
	var started, delta map[string]any
	if err := json.Unmarshal(events[0].Payload, &started); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(events[1].Payload, &delta); err != nil {
		t.Fatal(err)
	}
	if started["type"] != "run.started" || started["turn_id"] != "native-turn" || delta["type"] != "message.delta" || delta["delta"] != "final only" || delta["message_id"] == "" {
		t.Fatalf("unexpected normalized events: started=%+v delta=%+v", started, delta)
	}
}

func TestExecutorClosesStreamWithEmptyFinalAnswer(t *testing.T) {
	messages := make(chan native.Event, 1)
	messages <- native.Event{Kind: native.EventText, ID: "commentary", Body: "Draft saved."}
	close(messages)
	results := make(chan native.Outcome, 1)
	results <- native.Outcome{Status: "completed", Output: "", SessionID: "thread-1"}
	close(results)

	var events []protocol.Event
	executor := Executor{NewBackend: func(string, native.Profile) (native.Runtime, error) {
		return fakeBackend{session: &native.Run{Events: messages, Outcome: results}}, nil
	}}
	execution, err := executor.Start(t.Context(), OperationSpec{
		OperationKind: "run.start", Provider: "codex", ExecutablePath: "/bin/codex",
		WorkingDirectory: t.TempDir(), TaskID: "run-empty-final",
	}, func(_ context.Context, event protocol.Event) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if result := <-execution.Result; result.Status != "completed" || result.Output != "" {
		t.Fatalf("unexpected result: %+v", result)
	}
	var deltas []map[string]any
	for _, event := range events {
		var payload map[string]any
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload["type"] == "message.delta" {
			deltas = append(deltas, payload)
		}
	}
	if len(deltas) != 2 || deltas[0]["message_id"] != "commentary" {
		t.Fatalf("deltas=%+v, want the commentary then a closing message", deltas)
	}
	if closing := deltas[1]; closing["message_id"] == "commentary" || closing["delta"] != "" {
		t.Fatalf("closing message=%+v, want an empty reply in its own message", closing)
	}
}

func TestNormalizeMessagePreservesProviderMessageIdentity(t *testing.T) {
	first := normalizeMessage(native.Event{
		Kind: native.EventText, ID: "message-progress", Body: "working",
	}, "operation-1").(map[string]any)
	final := normalizeMessage(native.Event{
		Kind: native.EventText, ID: "message-final", Body: "done",
	}, "operation-1").(map[string]any)

	if first["message_id"] != "message-progress" || final["message_id"] != "message-final" {
		t.Fatalf("provider message identity was not preserved: first=%+v final=%+v", first, final)
	}
}

func TestExecutorRequiresLingerEventEmitter(t *testing.T) {
	_, err := (Executor{}).Start(context.Background(), OperationSpec{
		Provider:       "codex",
		ExecutablePath: "/bin/codex",
	}, nil)
	if err == nil || err.Error() != "provider executor requires an event emitter" {
		t.Fatal("expected missing emitter error")
	}
}

func TestExecutorOwnsOperationTempDirectoryUntilProviderCleanup(t *testing.T) {
	base := filepath.Join(t.TempDir(), "operation-tmp")
	messages := make(chan native.Event)
	close(messages)
	results := make(chan native.Outcome, 1)
	configured := make(chan string, 1)
	executor := Executor{
		TempBase: base,
		NewBackend: func(_ string, config native.Profile) (native.Runtime, error) {
			temp := config.Env["TMPDIR"]
			if temp == "" || config.Env["TMP"] != temp || config.Env["TEMP"] != temp {
				return nil, errors.New("Operation temp environment is inconsistent")
			}
			configured <- temp
			return fakeBackend{session: &native.Run{Events: messages, Outcome: results}}, nil
		},
	}
	execution, err := executor.Start(context.Background(), OperationSpec{
		Provider: "codex", ExecutablePath: "/bin/codex", WorkingDirectory: "/tmp",
		Environment: map[string]string{"PATH": "/bin"}, OperationKind: "run.start",
	}, func(context.Context, protocol.Event) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	temp := <-configured
	if relative, err := filepath.Rel(base, temp); err != nil || relative == "." || filepath.IsAbs(relative) || relative == ".." {
		t.Fatalf("Operation temp path = %q relative=%q err=%v", temp, relative, err)
	}
	if info, err := os.Stat(temp); err != nil || !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o700) {
		t.Fatalf("Operation temp directory info = %+v err=%v", info, err)
	}
	if runtime.GOOS == "windows" {
		if err := privatefs.CheckPath(temp, "directory", true); err != nil {
			t.Fatalf("Operation temp directory ACL: %v", err)
		}
	}
	results <- native.Outcome{Status: "completed", Output: "done"}
	close(results)
	if result := <-execution.Result; result.Status != "completed" {
		t.Fatalf("Provider result = %+v", result)
	}
	if _, err := os.Stat(temp); !os.IsNotExist(err) {
		t.Fatalf("Operation temp survived Provider cleanup: %v", err)
	}
}

func TestExecutorPreservesFailureDiagnostics(t *testing.T) {
	diagnostics := native.RuntimeFailureDiagnostics{Code: "httpConnectionFailed", StatusCode: new(429), ExitCode: new(3), Signal: "SIGSEGV"}
	messages := make(chan native.Event)
	close(messages)
	results := make(chan native.Outcome, 1)
	results <- native.Outcome{Status: "failed", Error: "failed", Diagnostics: diagnostics}
	close(results)
	executor := Executor{NewBackend: func(string, native.Profile) (native.Runtime, error) {
		return fakeBackend{session: &native.Run{Events: messages, Outcome: results}}, nil
	}}
	execution, err := executor.Start(t.Context(), OperationSpec{Provider: "codex", ExecutablePath: "/bin/codex", WorkingDirectory: t.TempDir(), Prompt: "prompt"}, func(context.Context, protocol.Event) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	result := <-execution.Result
	encoded, _ := json.Marshal(result.Diagnostics)
	want, _ := json.Marshal(diagnostics)
	if string(encoded) != string(want) {
		t.Fatalf("diagnostics=%s want=%s", encoded, want)
	}
}

type sequenceBackend struct {
	runs  []*native.Run
	specs *[]native.RunSpec
}

func (b sequenceBackend) Start(_ context.Context, _ string, options native.RunSpec) (*native.Run, error) {
	*b.specs = append(*b.specs, options)
	if len(*b.specs) > len(b.runs) {
		return nil, errors.New("unexpected native start")
	}
	return b.runs[len(*b.specs)-1], nil
}

func finishedRun(outcome native.Outcome, events ...native.Event) *native.Run {
	messages := make(chan native.Event, len(events))
	for _, event := range events {
		messages <- event
	}
	close(messages)
	results := make(chan native.Outcome, 1)
	results <- outcome
	close(results)
	return &native.Run{Events: messages, Outcome: results}
}

func TestExecutorReturnsSessionNotFoundWithoutSilentFallback(t *testing.T) {
	for _, provider := range []string{"codex", "claude", "pi", "antigravity", "dsh", "zcode", "stepcode"} {
		t.Run(provider, func(t *testing.T) {
			var specs []native.RunSpec
			executor := Executor{
				RuntimeHomeRoot: t.TempDir(),
				NewBackend: func(string, native.Profile) (native.Runtime, error) {
					return sequenceBackend{specs: &specs, runs: []*native.Run{
						finishedRun(native.Outcome{Status: "failed", FailureCode: "session_not_found", Error: "session history could not be restored"}),
					}}, nil
				},
			}
			execution, err := executor.Start(t.Context(), OperationSpec{
				OperationKind: "run.start", Provider: provider, ExecutablePath: "/bin/" + provider,
				WorkingDirectory: t.TempDir(), TaskID: "missing-" + provider, ResumeSessionID: "legacy-session",
				Environment: map[string]string{"HOME": t.TempDir()},
				TenantID:    "tenant-1", OwnerActorID: "owner-1", AgentID: "agent-1", ScopeID: "scope-1",
			}, func(context.Context, protocol.Event) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			result := <-execution.Result
			if result.Status != "failed" || result.FailureCode != "session_not_found" {
				t.Fatalf("result=%+v, want failed session_not_found", result)
			}
			if len(specs) != 1 || specs[0].ResumeID != "legacy-session" || !specs[0].ResumeRequired {
				t.Fatalf("native starts=%+v, want single strict resume", specs)
			}
		})
	}
}

func TestExecutorReusesPersistentRuntimeHomeAcrossRuns(t *testing.T) {
	for _, provider := range []string{"dsh", "zcode", "stepcode"} {
		t.Run(provider, func(t *testing.T) {
			var specs []native.RunSpec
			root := t.TempDir()
			executor := Executor{
				RuntimeHomeRoot: root,
				NewBackend: func(string, native.Profile) (native.Runtime, error) {
					return sequenceBackend{specs: &specs, runs: []*native.Run{
						finishedRun(native.Outcome{Status: "completed", SessionID: "native-session"}),
						finishedRun(native.Outcome{Status: "completed", SessionID: "native-session"}),
					}}, nil
				},
			}
			operation := OperationSpec{
				OperationKind: "run.start", Provider: provider, ExecutablePath: filepath.Join(root, provider),
				WorkingDirectory: t.TempDir(), TaskID: "persistent-" + provider,
				Environment: map[string]string{"HOME": t.TempDir()},
				TenantID:    "tenant-1", OwnerActorID: "owner-1", AgentID: "agent-1", ScopeID: "scope-1",
			}
			for range 2 {
				execution, err := executor.Start(t.Context(), operation, func(context.Context, protocol.Event) error { return nil })
				if err != nil {
					t.Fatal(err)
				}
				if result := <-execution.Result; result.Status != "completed" {
					t.Fatalf("result = %+v", result)
				}
			}
			if len(specs) != 2 || specs[0].RuntimeHome == "" || specs[1].RuntimeHome != specs[0].RuntimeHome {
				t.Fatalf("Runtime homes = %+v, want one stable persistent home", specs)
			}
			if info, err := os.Stat(specs[0].RuntimeHome); err != nil || !info.IsDir() {
				t.Fatalf("Runtime home was removed after Run cleanup: %v", err)
			}
		})
	}
}

func TestExecutorDSHDoesNotEmitSyntheticRunStarted(t *testing.T) {
	var specs []native.RunSpec
	executor := Executor{
		RuntimeHomeRoot: t.TempDir(),
		NewBackend: func(string, native.Profile) (native.Runtime, error) {
			return sequenceBackend{specs: &specs, runs: []*native.Run{
				finishedRun(native.Outcome{Status: "completed", SessionID: "dsh-session", TurnID: "dsh-turn"}),
			}}, nil
		},
	}
	var events []protocol.Event
	execution, err := executor.Start(t.Context(), OperationSpec{
		OperationKind: "run.start", Provider: "dsh", ExecutablePath: "/bin/dsh",
		WorkingDirectory: t.TempDir(), TaskID: "dsh-task",
		Environment: map[string]string{"HOME": t.TempDir()},
		TenantID:    "tenant-1", OwnerActorID: "owner-1", AgentID: "agent-1", ScopeID: "scope-1",
	}, func(_ context.Context, event protocol.Event) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	result := <-execution.Result
	if result.Status != "completed" || result.SessionID != "dsh-session" {
		t.Fatalf("result=%+v", result)
	}
	for _, event := range events {
		if event.Type != protocol.EventOperationEvent {
			continue
		}
		var payload struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Type == "run.started" {
			t.Fatal("DSH adapter must emit its own run.started event")
		}
	}
	if len(specs) != 1 || specs[0].RuntimeHome == "" {
		t.Fatalf("DSH native start did not receive an isolated Runtime home: %+v", specs)
	}
}

func TestRunStartedUsesProviderCompatibleSessionShape(t *testing.T) {
	for _, tc := range []struct {
		provider string
		want     map[string]any
	}{
		{"codex", map[string]any{"threadId": "native-session", "canYield": true}},
		{"dsh", map[string]any{"provider": "dsh", "sessionId": "native-session", "lingerMaterialized": true, "canYield": true}},
		{"zcode", map[string]any{"provider": "zcode", "sessionId": "native-session", "lingerMaterialized": true, "canYield": true}},
		{"stepcode", map[string]any{"provider": "stepcode", "sessionId": "native-session", "lingerMaterialized": true, "canYield": true}},
	} {
		projection := eventProjection{canYield: true, provider: tc.provider}
		events := projection.project(native.Event{Kind: native.EventStatus, TurnID: "turn", SessionID: "native-session"})
		start := events[0].(map[string]any)
		if !reflect.DeepEqual(start["session"], tc.want) {
			t.Fatalf("provider=%s session=%+v, want %+v", tc.provider, start["session"], tc.want)
		}
	}
}

func TestRunStartedOffersYieldOnlyWithNativeSession(t *testing.T) {
	for _, tc := range []struct {
		run     bool
		session string
		want    bool
	}{{true, "native-session", true}, {true, "", false}, {false, "native-session", false}} {
		projection := eventProjection{canYield: tc.run}
		events := projection.project(native.Event{Kind: native.EventStatus, TurnID: "turn", SessionID: tc.session})
		start := events[0].(map[string]any)
		session, _ := start["session"].(map[string]any)
		if (session["canYield"] == true) != tc.want {
			t.Fatalf("run=%v session=%q: %+v", tc.run, tc.session, start)
		}
	}
}

type failingStartBackend struct{ err error }

func (b failingStartBackend) Start(context.Context, string, native.RunSpec) (*native.Run, error) {
	return nil, b.err
}

func TestExecutorPrepareProviderAntigravityAndNotEligiblePropagation(t *testing.T) {
	t.Run("not_eligible", func(t *testing.T) {
		executor := Executor{
			NewBackend: func(string, native.Profile) (native.Runtime, error) {
				return failingStartBackend{err: fmt.Errorf("%w: missing capabilities", native.ErrProviderPrepareNotEligible)}, nil
			},
		}
		result, err := executor.PrepareProvider(t.Context(), OperationSpec{
			Provider: "antigravity", ExecutablePath: "/bin/agy", WorkingDirectory: t.TempDir(),
		})
		if !errors.Is(err, native.ErrProviderPrepareNotEligible) {
			t.Fatalf("err=%v, want ErrProviderPrepareNotEligible", err)
		}
		if result.FailureCode != "not_eligible" {
			t.Fatalf("result=%+v, want FailureCode=not_eligible", result)
		}
	})

	t.Run("model authentication required", func(t *testing.T) {
		// The Pi pre-flight has no provider response to classify, so the
		// code must come from the sentinel or the Run reads as execution_failed.
		executor := Executor{
			RuntimeHomeRoot: t.TempDir(),
			NewBackend: func(string, native.Profile) (native.Runtime, error) {
				return failingStartBackend{err: fmt.Errorf("%w: Pi model %q has no credentials on this Computer: configure the provider's API key as the Computer user or run pi /login", native.ErrPiModelAuthenticationRequired, "anthropic/claude-haiku-4-5")}, nil
			},
		}
		execution, err := executor.Start(t.Context(), OperationSpec{
			OperationKind: "run.start", Provider: "pi", ExecutablePath: "/bin/pi",
			WorkingDirectory: t.TempDir(), TaskID: "model-auth-required",
			Environment: map[string]string{"HOME": t.TempDir()},
			TenantID:    "tenant-1", OwnerActorID: "owner-1", AgentID: "agent-1", ScopeID: "scope-1",
		}, func(context.Context, protocol.Event) error { return nil })
		if err != nil {
			t.Fatalf("executor.Start err=%v", err)
		}
		result := <-execution.Result
		if result.Status != "failed" || result.FailureCode != "authentication_required" {
			t.Fatalf("result=%+v, want failed authentication_required", result)
		}
		if !strings.Contains(result.Error, "anthropic/claude-haiku-4-5") || !strings.Contains(result.Error, "no credentials") {
			t.Fatalf("result.Error=%q, want the model id and the missing-credential hint", result.Error)
		}
		// The recovery hint must reach the client: the daemon only publishes
		// PublicDetail, so Error alone would strand it in the Daemon log.
		if !strings.Contains(result.PublicDetail, "run pi /login") {
			t.Fatalf("result.PublicDetail=%q, want the recovery hint", result.PublicDetail)
		}
	})

	t.Run("completed", func(t *testing.T) {
		var specs []native.RunSpec
		executor := Executor{
			NewBackend: func(string, native.Profile) (native.Runtime, error) {
				return sequenceBackend{specs: &specs, runs: []*native.Run{
					finishedRun(native.Outcome{Status: "completed", Parked: true}),
				}}, nil
			},
		}
		result, err := executor.PrepareProvider(t.Context(), OperationSpec{
			Provider: "antigravity", ExecutablePath: "/bin/agy", WorkingDirectory: t.TempDir(),
		})
		if err != nil || !result.PreparedParked {
			t.Fatalf("result=%+v err=%v, want parked completion", result, err)
		}
		if len(specs) != 1 || !specs[0].PrepareOnly || specs[0].WarmMCP {
			t.Fatalf("specs=%+v, want single provider prepare", specs)
		}
	})
}

func TestExecutorFlushesStalledSingleLineReasoning(t *testing.T) {
	origDelay := reasoningFlushDelay
	reasoningFlushDelay = 25 * time.Millisecond
	defer func() { reasoningFlushDelay = origDelay }()

	messages := make(chan native.Event)
	results := make(chan native.Outcome, 1)
	published := make(chan map[string]any, 16)
	executor := Executor{
		RuntimeHomeRoot: t.TempDir(),
		NewBackend: func(string, native.Profile) (native.Runtime, error) {
			return fakeBackend{session: &native.Run{Events: messages, Outcome: results}}, nil
		},
	}
	execution, err := executor.Start(t.Context(), OperationSpec{
		OperationKind: "run.start", Provider: "pi", ExecutablePath: "/bin/pi",
		WorkingDirectory: t.TempDir(), TaskID: "stalled-reasoning",
		Environment: map[string]string{"HOME": t.TempDir()},
		TenantID:    "tenant-1", OwnerActorID: "owner-1", AgentID: "agent-1", ScopeID: "scope-1",
	}, func(_ context.Context, event protocol.Event) error {
		var payload map[string]any
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			return err
		}
		published <- payload
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	nextPublished := func(label string) map[string]any {
		t.Helper()
		select {
		case event := <-published:
			return event
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for %s", label)
			return nil
		}
	}

	messages <- native.Event{Kind: native.EventReasoning, Body: "The user wants a pelican"}
	first := nextPublished("untitled thinking status")
	if first["type"] != "status.changed" || first["status"] != "thinking" || first["title"] != nil {
		t.Fatalf("first event = %+v, want untitled thinking", first)
	}

	// Wait for the debounce flush before sending any subsequent event.
	flushed := nextPublished("debounced thinking title")
	if flushed["type"] != "status.changed" || flushed["status"] != "thinking" || flushed["title"] != "The user wants a pelican" {
		t.Fatalf("flushed event = %+v, want single-line thinking title", flushed)
	}

	messages <- native.Event{
		Kind:         native.EventToolCall,
		InvocationID: "call-1",
		ToolName:     "bash",
		ActivityKind: native.ActivityCommand,
		Input:        map[string]any{"command": "ls"},
	}
	working := nextPublished("working status")
	called := nextPublished("tool.called")
	started := nextPublished("activity.started")
	if working["type"] != "status.changed" || working["status"] != "working" ||
		called["type"] != "tool.called" || started["type"] != "activity.started" {
		t.Fatalf("tool sequence = [%+v %+v %+v]", working, called, started)
	}

	close(messages)
	results <- native.Outcome{Status: "completed", Output: ""}
	close(results)
	if result := <-execution.Result; result.Status != "completed" {
		t.Fatalf("result = %+v", result)
	}
	if len(published) != 0 {
		t.Fatalf("unexpected trailing events: %d", len(published))
	}
}

func TestNormalizeMessageForProviderMapsOpaqueToolCallIDs(t *testing.T) {
	for _, nativeID := range []string{"01JXYZ@foo", "tool/call", "call_9307780c378a637f|85eb342cecfce14a", strings.Repeat("x", 129), "call with spaces"} {
		t.Run(fmt.Sprintf("length-%d", len(nativeID)), func(t *testing.T) {
			called := normalizeMessageForProvider(native.Event{
				Kind: native.EventToolCall, InvocationID: nativeID, ToolName: "pwsh", Input: map[string]any{"command": "Get-Date"},
			}, "operation-1", "dsh")
			returned := normalizeMessageForProvider(native.Event{
				Kind: native.EventToolOutput, InvocationID: nativeID, ToolName: "pwsh", Output: "done", Status: "completed",
			}, "operation-1", "dsh")
			callID, ok := called.(map[string]any)["call_id"].(string)
			if !ok || !validRunnerID(callID) {
				t.Fatalf("call_id %q is not a valid Runner id", callID)
			}
			if returned.(map[string]any)["call_id"] != callID {
				t.Fatalf("call and return ids differ: %v / %v", callID, returned)
			}
			if strings.Contains(callID, nativeID) && !validRunnerID(nativeID) {
				t.Fatalf("opaque native id leaked into call_id: %q", callID)
			}
		})
	}
	if got := runnerCallID("operation-1", native.Event{InvocationID: "call-1"}); got != "call-1" {
		t.Fatalf("valid native id changed: %q", got)
	}
}

func TestExecutorDebouncesReasoningFlushWhileStreaming(t *testing.T) {
	origDelay := reasoningFlushDelay
	reasoningFlushDelay = 60 * time.Millisecond
	defer func() { reasoningFlushDelay = origDelay }()

	messages := make(chan native.Event)
	results := make(chan native.Outcome, 1)
	published := make(chan map[string]any, 16)
	executor := Executor{
		RuntimeHomeRoot: t.TempDir(),
		NewBackend: func(string, native.Profile) (native.Runtime, error) {
			return fakeBackend{session: &native.Run{Events: messages, Outcome: results}}, nil
		},
	}
	execution, err := executor.Start(t.Context(), OperationSpec{
		OperationKind: "run.start", Provider: "pi", ExecutablePath: "/bin/pi",
		WorkingDirectory: t.TempDir(), TaskID: "debounced-reasoning",
		Environment: map[string]string{"HOME": t.TempDir()},
		TenantID:    "tenant-1", OwnerActorID: "owner-1", AgentID: "agent-1", ScopeID: "scope-1",
	}, func(_ context.Context, event protocol.Event) error {
		var payload map[string]any
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			return err
		}
		published <- payload
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	nextPublished := func(label string) map[string]any {
		t.Helper()
		select {
		case event := <-published:
			return event
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for %s", label)
			return nil
		}
	}

	messages <- native.Event{Kind: native.EventReasoning, Body: "Checking"}
	first := nextPublished("untitled thinking status")
	if first["status"] != "thinking" || first["title"] != nil {
		t.Fatalf("first event = %+v, want untitled thinking", first)
	}

	time.Sleep(15 * time.Millisecond)
	messages <- native.Event{Kind: native.EventReasoning, Body: " the files\nmore details"}
	second := nextPublished("full first-line title")
	if second["status"] != "thinking" || second["title"] != "Checking the files" {
		t.Fatalf("second event = %+v, want full first-line title", second)
	}

	close(messages)
	results <- native.Outcome{Status: "completed", Output: ""}
	close(results)
	if result := <-execution.Result; result.Status != "completed" {
		t.Fatalf("result = %+v", result)
	}
	if len(published) != 0 {
		t.Fatalf("unexpected trailing events: %d", len(published))
	}
}

func TestExecutorDSHWindowsSetsBundledLauncherPathOnlyWhenPresent(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("DSH PowerShell launcher wiring is Windows-only")
	}
	desktopRoot := t.TempDir()
	standaloneRoot := t.TempDir()
	standaloneLauncher := filepath.Join(standaloneRoot, "computer-tools", "bin", "linger-dsh-launcher.exe")
	desktopLauncher := filepath.Join(desktopRoot, "cli", "computer-tools", "bin", "linger-dsh-launcher.exe")
	for _, path := range []string{filepath.Join(standaloneRoot, "teamhub.exe"), filepath.Join(desktopRoot, "app", "dist", "teamhub-cli", "teamhub.exe")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, launcher := range []string{standaloneLauncher, desktopLauncher} {
		if err := os.MkdirAll(filepath.Dir(launcher), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(launcher, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	electronRoot := t.TempDir()
	electronProgram := filepath.Join(electronRoot, "DeepSeek Harness.exe")
	if err := os.MkdirAll(filepath.Join(electronRoot, "resources"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(electronProgram, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(electronRoot, "resources", "app.asar"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		provider   string
		cliRoot    string
		executable string
		wantSet    bool
		wantPath   string
		wantErr    bool
	}{
		{name: "standalone launcher", provider: "dsh", cliRoot: standaloneRoot, executable: electronProgram, wantSet: true, wantPath: standaloneLauncher},
		{name: "desktop layout", provider: "dsh", cliRoot: filepath.Join(desktopRoot, "app", "dist", "teamhub-cli"), executable: electronProgram, wantSet: true, wantPath: desktopLauncher},
		{name: "dsh without launcher", provider: "dsh", cliRoot: t.TempDir(), executable: electronProgram, wantErr: true},
		{name: "dsh without cli root", provider: "dsh", executable: electronProgram, wantErr: true},
		{name: "non-electron dsh", provider: "dsh", executable: `C:\fixture\dsh.exe`},
		{name: "other provider ignores launcher", provider: "codex", cliRoot: standaloneRoot, executable: electronProgram},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var captured native.Profile
			executor := Executor{
				NewBackend: func(_ string, profile native.Profile) (native.Runtime, error) {
					captured = profile
					messages := make(chan native.Event)
					results := make(chan native.Outcome, 1)
					close(messages)
					results <- native.Outcome{Status: "completed"}
					close(results)
					return fakeBackend{session: &native.Run{Events: messages, Outcome: results}}, nil
				},
			}
			execution, err := executor.Start(t.Context(), OperationSpec{
				OperationKind: "run.start", Provider: tc.provider, ExecutablePath: tc.executable,
				WorkingDirectory: t.TempDir(), TaskID: "dsh-launcher-" + tc.name,
				TeamHubCLIBin: tc.cliRoot, Environment: map[string]string{"PATH": `C:\fixture\bin`},
			}, func(context.Context, protocol.Event) error { return nil })
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "launcher_missing") {
					t.Fatalf("error = %v, want launcher_missing", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if result := <-execution.Result; result.Status != "completed" {
				t.Fatalf("result = %+v", result)
			}
			got, exists := captured.Env["DSH_LAUNCHER_PATH"]
			if tc.wantSet {
				if !exists || got != tc.wantPath {
					t.Fatalf("DSH_LAUNCHER_PATH = %q (exists=%v), want %q", got, exists, tc.wantPath)
				}
			} else if exists {
				t.Fatalf("DSH_LAUNCHER_PATH unexpectedly set to %q", got)
			}
			if tc.wantSet {
				path := captured.Env["PATH"]
				if !strings.Contains(path, tc.cliRoot) || !strings.HasPrefix(path, tc.cliRoot+";") {
					t.Fatalf("DSH PATH does not expose bundled TeamHub CLI %q: %q", tc.cliRoot, path)
				}
			}
		})
	}
}

func TestExecutorPiSyncsManagedCompactionBeforeDigestAndLeavesPersonalUntouched(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "localmodels", "state")
	managedAgentDir := filepath.Join(root, "localmodels", "tools", "gateway-home", ".pi", "agent")
	if err := os.MkdirAll(managedAgentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(managedAgentDir, "settings.json"), []byte(`{"defaultModel":"qwen"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var capturedProfiles []native.Profile
	executor := Executor{
		RuntimeHomeRoot: t.TempDir(),
		ManagedPiRoots:  func() []string { return []string{stateDir} },
		NewBackend: func(_ string, profile native.Profile) (native.Runtime, error) {
			capturedProfiles = append(capturedProfiles, profile)
			messages := make(chan native.Event)
			results := make(chan native.Outcome, 1)
			close(messages)
			results <- native.Outcome{Status: "completed"}
			close(results)
			return fakeBackend{session: &native.Run{Events: messages, Outcome: results}}, nil
		},
	}

	specFor := func(env map[string]string, contextWindow int) OperationSpec {
		return OperationSpec{
			OperationKind: "run.start", Provider: "pi", ExecutablePath: "/bin/pi",
			Model: "local-llama/qwen", ContextWindow: contextWindow,
			WorkingDirectory: t.TempDir(), TaskID: fmt.Sprintf("task-%d", len(capturedProfiles)+1),
			Environment: env,
			TenantID:    "tenant-1", OwnerActorID: "owner-1", AgentID: "agent-1", ScopeID: "scope-1",
		}
	}
	runWithEnv := func(env map[string]string, contextWindow int, syncFirst bool) native.Profile {
		spec := specFor(env, contextWindow)
		if syncFirst {
			executor.SyncPiCompactionSettings(spec)
		}
		execution, err := executor.Start(t.Context(), spec, func(context.Context, protocol.Event) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		if result := <-execution.Result; result.Status != "completed" {
			t.Fatalf("result = %+v", result)
		}
		return capturedProfiles[len(capturedProfiles)-1]
	}

	env := map[string]string{"HOME": root, "PI_CODING_AGENT_DIR": managedAgentDir}
	// Start alone stays read-only and does not mutate settings.json.
	_ = runWithEnv(env, 16384, false)
	rawBeforeSync, err := os.ReadFile(filepath.Join(managedAgentDir, "settings.json"))
	if err != nil || string(rawBeforeSync) != `{"defaultModel":"qwen"}` {
		t.Fatalf("Start unexpectedly modified settings.json: %q (%v)", rawBeforeSync, err)
	}

	first := runWithEnv(env, 16384, true)
	second := runWithEnv(env, 16384, true)
	if first.PiConfigDigest != second.PiConfigDigest {
		t.Fatalf("PiConfigDigest changed across identical turns: %s vs %s", first.PiConfigDigest, second.PiConfigDigest)
	}
	rawManaged, err := os.ReadFile(filepath.Join(managedAgentDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(rawManaged, &doc); err != nil {
		t.Fatal(err)
	}
	override := doc["compaction"].(map[string]any)["modelOverrides"].(map[string]any)["local-llama/qwen"].(map[string]any)
	if override["reserveTokens"] != float64(6144) || override["keepRecentTokens"] != float64(2048) {
		t.Fatalf("managed override = %+v, want (6144, 2048)", override)
	}

	// Custom ManagedPiRoots overrides allow verified legacy directories while
	// still refusing unverified directories outside those roots.
	legacyRoot := filepath.Join(root, "legacy-share", "tools")
	legacyAgentDir := filepath.Join(legacyRoot, "gateway-home", ".pi", "agent")
	if err := os.MkdirAll(legacyAgentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyAgentDir, "settings.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	unverifiedDir := filepath.Join(root, "other", "localmodels", "tools", "gateway-home", ".pi", "agent")
	if err := os.MkdirAll(unverifiedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unverifiedDir, "settings.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyExecutor := Executor{
		ManagedPiRoots: func() []string {
			return []string{stateDir, legacyRoot}
		},
	}
	legacyExecutor.SyncPiCompactionSettings(specFor(map[string]string{"PI_CODING_AGENT_DIR": legacyAgentDir}, 32768))
	rawLegacy, err := os.ReadFile(filepath.Join(legacyAgentDir, "settings.json"))
	if err != nil || !strings.Contains(string(rawLegacy), "8192") {
		t.Fatalf("expected verified legacy root to sync, got %q (%v)", rawLegacy, err)
	}
	legacyExecutor.SyncPiCompactionSettings(specFor(map[string]string{"PI_CODING_AGENT_DIR": unverifiedDir}, 32768))
	rawUnverified, err := os.ReadFile(filepath.Join(unverifiedDir, "settings.json"))
	if err != nil || string(rawUnverified) != `{}` {
		t.Fatalf("unverified directory modified: %q (%v)", rawUnverified, err)
	}

	// A personal ~/.pi/agent directory is never modified.
	personalDir := filepath.Join(root, "user-home", ".pi", "agent")
	if err := os.MkdirAll(personalDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const personalOriginal = `{"defaultModel":"claude-sonnet"}`
	if err := os.WriteFile(filepath.Join(personalDir, "settings.json"), []byte(personalOriginal), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = runWithEnv(map[string]string{"HOME": filepath.Join(root, "user-home")}, 16384, true)
	rawPersonal, err := os.ReadFile(filepath.Join(personalDir, "settings.json"))
	if err != nil || string(rawPersonal) != personalOriginal {
		t.Fatalf("personal settings.json changed to %q (%v)", rawPersonal, err)
	}

	// SyncPiCompactionSettings delegates writes through WithPiSettingsSync so a
	// skipped callback writes nothing and an invoked callback updates overrides.
	allowSync := false
	syncCalls := 0
	guardedExecutor := Executor{
		ManagedPiRoots: func() []string { return []string{stateDir} },
		WithPiSettingsSync: func(fn func()) {
			syncCalls++
			if allowSync {
				fn()
			}
		},
	}
	guardedExecutor.SyncPiCompactionSettings(specFor(env, 65536))
	if syncCalls != 1 {
		t.Fatalf("WithPiSettingsSync calls = %d, want 1", syncCalls)
	}
	rawGuarded, err := os.ReadFile(filepath.Join(managedAgentDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawGuarded, &doc); err != nil {
		t.Fatal(err)
	}
	override = doc["compaction"].(map[string]any)["modelOverrides"].(map[string]any)["local-llama/qwen"].(map[string]any)
	if override["reserveTokens"] != float64(6144) || override["keepRecentTokens"] != float64(2048) {
		t.Fatalf("blocked sync mutated override to %+v, want (6144, 2048)", override)
	}
	allowSync = true
	guardedExecutor.SyncPiCompactionSettings(specFor(env, 65536))
	if syncCalls != 2 {
		t.Fatalf("WithPiSettingsSync calls = %d, want 2", syncCalls)
	}
	rawUnblocked, err := os.ReadFile(filepath.Join(managedAgentDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawUnblocked, &doc); err != nil {
		t.Fatal(err)
	}
	override = doc["compaction"].(map[string]any)["modelOverrides"].(map[string]any)["local-llama/qwen"].(map[string]any)
	if override["reserveTokens"] != float64(16384) || override["keepRecentTokens"] != float64(8192) {
		t.Fatalf("unblocked sync override = %+v, want (16384, 8192)", override)
	}
}
