package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	lingercontext "github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/context"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/localmodels"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

type fakeUnifiedQueueLocalModels struct {
	*fakeLocalModels
	active atomic.Bool
}

func (f *fakeUnifiedQueueLocalModels) UnifiedQueueActive() bool {
	return f.active.Load()
}

func TestLocalQueueDelegationNegotiationAndLivePublish(t *testing.T) {
	lm := &fakeUnifiedQueueLocalModels{fakeLocalModels: &fakeLocalModels{}}
	stream := &fakeStream{}
	d, err := newTestDaemon(t, Options{
		ComputerID:        "computer-1",
		ControlPlane:      fakeControlPlane{stream: stream},
		IdentityStore:     fakeStore{},
		OperationResolver: prepareOperationResolver{workingDirectory: t.TempDir()},
		LocalModels:       lm,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.UpdateRuntimeInventory(
		context.Background(),
		[]string{"pi"},
		json.RawMessage(`[{"type":"pi","status":"ready","protocol":"rpc","checked_at":"2026-10-28T00:00:00Z","version":"1.0.0","models":[]}]`),
		nil,
		nil,
	)

	// 1. Before welcome, local_queue_delegation is NOT reported.
	if d.LocalQueueDelegationReport() != nil || d.LocalQueueDelegationActive() {
		t.Fatalf("before welcome: report=%v active=%v, want nil/false", d.LocalQueueDelegationReport(), d.LocalQueueDelegationActive())
	}

	// 2. Without local_queue_delegation service feature, report stays nil even when ModelServer supports WS3.
	lm.active.Store(true)
	if d.LocalQueueDelegationReport() != nil || d.LocalQueueDelegationActive() {
		t.Fatalf("without welcome feature: report=%v active=%v, want nil/false", d.LocalQueueDelegationReport(), d.LocalQueueDelegationActive())
	}

	// 3. Negotiating local_queue_delegation enables reporting & live PublishLocalQueueDelegation.
	d.localQueueDelegationFeature.Store(true)
	d.connectionMu.Lock()
	d.diagnosticsStream = stream
	d.connectionMu.Unlock()

	if rep := d.LocalQueueDelegationReport(); rep == nil || !*rep || !d.LocalQueueDelegationActive() {
		t.Fatalf("with welcome feature + active WS3: report=%v active=%v, want true/true", rep, d.LocalQueueDelegationActive())
	}

	d.PublishLocalQueueDelegation()
	events := stream.snapshotEvents()
	if len(events) != 1 || events[0].Type != protocol.EventRuntimeDiagnostics ||
		events[0].LocalQueueDelegation == nil || !*events[0].LocalQueueDelegation {
		t.Fatalf("expected runtime_diagnostics with LocalQueueDelegation=true, got %+v", events)
	}

	// 4. Transition active true -> false pushes updated diagnostics with LocalQueueDelegation=false.
	lm.active.Store(false)
	d.PublishLocalQueueDelegation()
	events = stream.snapshotEvents()
	if len(events) != 2 || events[1].LocalQueueDelegation == nil || *events[1].LocalQueueDelegation {
		t.Fatalf("expected second runtime_diagnostics with LocalQueueDelegation=false, got %+v", events)
	}
	if events[1].Revision <= events[0].Revision {
		t.Fatalf("revisions did not advance: %d -> %d", events[0].Revision, events[1].Revision)
	}
}

func TestSessionCompactCancelWireCommandInFlightAndTombstone(t *testing.T) {
	t.Run("cancels in-flight compaction by compact_id", func(t *testing.T) {
		session := newFakeParkedSession(native.CompactResult{Outcome: "compacted"})
		d, stream, _ := sessionCompactFixture(t, session, nil)
		if err := d.handleSessionCompact(context.Background(), stream, sessionCompactCommand("compact-live-cancel")); err != nil {
			t.Fatal(err)
		}
		<-session.started
		cancelCmd := protocol.Command{
			Type: protocol.CommandSessionCompactCancel, CommandID: "cmd-cancel-1", ProtocolVersion: "2",
			RunnerID: "computer-1", ConnectionEpoch: 1, ExecutionContextKey: "context-1",
			Payload: mustJSON(map[string]any{
				"compact_id":            "compact-live-cancel",
				"execution_context_key": "context-1",
				"session_id":            "sess-1",
				"reason":                "aborted",
			}),
		}
		if err := d.handleSessionCompactCancel(cancelCmd); err != nil {
			t.Fatalf("handleSessionCompactCancel: %v", err)
		}
		payload := waitForSessionCompacted(t, stream, "compact-live-cancel")
		if payload["outcome"] != "canceled" {
			t.Fatalf("payload = %v, want outcome=canceled", payload)
		}
	})

	t.Run("out-of-order cancel before execute hits tombstone and cancels immediately", func(t *testing.T) {
		session := newFakeParkedSession(native.CompactResult{Outcome: "compacted"})
		d, stream, takes := sessionCompactFixture(t, session, nil)
		cancelCmd := protocol.Command{
			Type: protocol.CommandSessionCompactCancel, CommandID: "cmd-cancel-early", ProtocolVersion: "2",
			RunnerID: "computer-1", ConnectionEpoch: 1,
			Payload: mustJSON(map[string]any{
				"compact_id": "compact-early-cancel",
				"reason":     "aborted",
			}),
		}
		if err := d.handleSessionCompactCancel(cancelCmd); err != nil {
			t.Fatalf("handleSessionCompactCancel: %v", err)
		}
		if err := d.handleSessionCompact(context.Background(), stream, sessionCompactCommand("compact-early-cancel")); err != nil {
			t.Fatal(err)
		}
		payload := waitForSessionCompacted(t, stream, "compact-early-cancel")
		if payload["outcome"] != "canceled" || takes.Load() != 0 {
			t.Fatalf("payload=%v takes=%d, want canceled without taking parked process", payload, takes.Load())
		}
	})
}

func TestSessionCompactPropagatesSchedulingMetadataIntoContext(t *testing.T) {
	var captured *native.SchedulingMetadata
	captureSession := &contextCapturingParkedSession{
		onCompact: func(ctx context.Context) native.CompactResult {
			captured = native.SchedulingMetadataFromContext(ctx)
			return native.CompactResult{Outcome: "compacted"}
		},
	}
	stream := &fakeStream{}
	d, err := newTestDaemon(t, Options{
		ComputerID: "computer-1", ControlPlane: fakeControlPlane{stream: stream}, IdentityStore: fakeStore{},
		OperationResolver: prepareOperationResolver{workingDirectory: t.TempDir()},
	})
	if err != nil {
		t.Fatal(err)
	}
	d.takeParkedSession = func(runtimeType, contextKey string) parkedSession {
		return captureSession
	}
	t.Cleanup(d.WaitForOperations)

	cmd := protocol.Command{
		Type: protocol.CommandSessionCompact, CommandID: "cmd-compact-sched", ProtocolVersion: "2",
		RunnerID: "computer-1", ConnectionEpoch: 1, AgentID: "agent-1", RuntimeType: "pi",
		ExecutionContextKey: `["meta","agent-1","room","room-99"]`,
		Payload: mustJSON(map[string]any{
			"compact_id":   "compact-sched-1",
			"instructions": "Keep state.",
			"scheduling": map[string]any{
				"tier":     "background",
				"priority": 35,
				"room_id":  "room-99",
				"run_kind": "compact",
			},
		}),
	}
	if err := d.handleSessionCompact(context.Background(), stream, cmd); err != nil {
		t.Fatal(err)
	}
	waitForSessionCompacted(t, stream, "compact-sched-1")
	if captured == nil {
		t.Fatal("expected scheduling metadata in compaction context")
	}
	headers := captured.Headers()
	if headers["X-Linger-Tier"] != "background" || headers["X-Linger-Priority"] != "35" ||
		headers["X-Linger-Room-Id"] != "room-99" || headers["X-Linger-Run-Kind"] != "compact" ||
		headers["X-Linger-Request-Id"] != "compact-sched-1" {
		t.Fatalf("unexpected compaction headers: %v", headers)
	}
}

type contextCapturingParkedSession struct {
	onCompact func(ctx context.Context) native.CompactResult
}

func (c *contextCapturingParkedSession) CompactWithPrepare(ctx context.Context, _ string, _ func(context.Context, string) error) native.CompactResult {
	return c.onCompact(ctx)
}

func TestModelInvokePropagatesSchedulingMetadata(t *testing.T) {
	invoker := newFakeModelInvoker()
	d, stream := modelInvokeFixture(t, invoker)

	cmd := protocol.Command{
		Type: protocol.CommandModelInvoke, CommandID: "cmd-invoke-sched", ProtocolVersion: "2",
		RunnerID: "computer-1", ConnectionEpoch: 1, TenantID: "t1", OwnerActorID: "o1",
		AgentID: "agent-1", RuntimeType: "pi",
		Payload: mustJSON(map[string]any{
			"invoke_id":        "invoke-sched-1",
			"mode":             "text",
			"reasoning_effort": "low",
			"input":            "approve?",
			"timeout_ms":       5000,
			"session_key":      "approval:1",
			"scheduling": map[string]any{
				"tier":                    "interactive",
				"priority":                5,
				"blocking_parent_call_id": "op-parent-77",
				"room_id":                 "room-7",
				"run_kind":                "chat",
			},
		}),
	}
	if err := d.handleModelInvoke(context.Background(), stream, cmd); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-invoker.started:
		close(invoker.release)
		headers := req.Scheduling.Headers()
		if headers["X-Linger-Tier"] != "interactive" || headers["X-Linger-Priority"] != "5" ||
			headers["X-Linger-Blocking-Parent"] != "op-parent-77" ||
			headers["X-Linger-Room-Id"] != "room-7" ||
			headers["X-Linger-Session-Key"] != "approval:1" ||
			headers["X-Linger-Request-Id"] != "invoke-sched-1" {
			t.Fatalf("unexpected model_invoke scheduling headers: %v", headers)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("model_invoke did not reach invoker")
	}
}

func TestPrefixWarmupUsesBackgroundTierNotSystem(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/static-prefixes/v1" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version":                    1,
			"compact_max_context_tokens": 131072,
			"marker":                     lingercontext.StaticPrefixEndMarker,
			"prefixes": map[string]any{
				"meta":      map[string]any{"full": "Meta instructions " + lingercontext.StaticPrefixEndMarker, "compact": "Meta compact " + lingercontext.StaticPrefixEndMarker},
				"alter_ego": map[string]any{"full": "AE instructions " + lingercontext.StaticPrefixEndMarker, "compact": "AE compact " + lingercontext.StaticPrefixEndMarker},
			},
		})
	}))
	defer srv.Close()

	var captured []*native.SchedulingMetadata
	runner := &PrefixWarmupRunner{
		ContentURL:          func() string { return srv.URL },
		ManagedMCPExtension: "/tmp/pi-mcp.mjs",
		TempBase:            t.TempDir(),
		HTTPClient:          srv.Client(),
		PiInstallation: func() (lingercontext.ProviderInstallation, bool) {
			return lingercontext.ProviderInstallation{ExecutablePath: "/usr/bin/true"}, true
		},
		RunWarmup: func(ctx context.Context, _ native.Profile, _, _, _, _ string, _ native.PiWarmupRequest, _ json.RawMessage) error {
			captured = append(captured, native.SchedulingMetadataFromContext(ctx))
			return nil
		},
	}

	ok, err := runner.Warmup(context.Background(), localmodels.PrefixWarmupTarget{
		ModelID:       "qwen3.5",
		PiModel:       "localmodels-lib-local/qwen3.5",
		EngineFamily:  "polystrata",
		ContextTokens: 131072,
		Plan:          testWarmupPlan("low", "medium"),
	})
	if err != nil || !ok {
		t.Fatalf("Warmup = (%v, %v), want (true, nil)", ok, err)
	}
	if len(captured) == 0 {
		t.Fatal("expected RunWarmup to be called")
	}
	for i, sched := range captured {
		if sched == nil {
			t.Fatalf("captured[%d] scheduling is nil", i)
		}
		if sched.Tier != "background" {
			t.Fatalf("captured[%d].Tier = %q, want %q (must never outrank interactive)", i, sched.Tier, "background")
		}
		if sched.RunKind != "warmup" {
			t.Fatalf("captured[%d].RunKind = %q, want %q", i, sched.RunKind, "warmup")
		}
	}
}
