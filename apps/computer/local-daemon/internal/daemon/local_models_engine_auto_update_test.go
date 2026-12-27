package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/transport"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/localmodels"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

type customAcquireLocalModels struct {
	*fakeLocalModels
	onAcquireUse func(piModel string) func()
}

func (c *customAcquireLocalModels) AcquireUse(piModel string) func() {
	if c.onAcquireUse != nil {
		return c.onAcquireUse(piModel)
	}
	return c.fakeLocalModels.AcquireUse(piModel)
}

type fakeModelSourceStatusOnly struct {
	status wire.ModelSourceStatus
}

func (f fakeModelSourceStatusOnly) Status(context.Context) (wire.ModelSourceStatus, error) {
	return f.status, nil
}
func (f fakeModelSourceStatusOnly) TestByok(context.Context, wire.ByokConfigInput) (wire.ByokTestResult, error) {
	return wire.ByokTestResult{}, errors.New("unused")
}
func (f fakeModelSourceStatusOnly) ListByokModels(context.Context, wire.ByokConfigInput) (wire.ByokModelList, error) {
	return wire.ByokModelList{}, errors.New("unused")
}
func (f fakeModelSourceStatusOnly) ListSelfHosted(context.Context, wire.ByokConfigInput) (wire.ByokModelList, error) {
	return wire.ByokModelList{}, errors.New("unused")
}
func (f fakeModelSourceStatusOnly) Apply(context.Context, localmodels.ModelSourceApply) (wire.ModelSourceStatus, error) {
	return f.status, nil
}
func (f fakeModelSourceStatusOnly) EnsureGateway(context.Context, string) error {
	return nil
}
func (f fakeModelSourceStatusOnly) GatewayMode(string) string { return f.status.Mode }
func (f fakeModelSourceStatusOnly) ResolvePiModel(string) localmodels.PiModelBinding {
	return localmodels.PiModelBinding{}
}

func TestDaemonModelInvokeWakeAndNoWakeHandleNilAcquireUseAndPreserveIsPiDefault(t *testing.T) {
	t.Run("no-wake returns unavailable cleanly when AcquireUse returns nil", func(t *testing.T) {
		stream := &fakeStream{}
		lib := &customAcquireLocalModels{
			fakeLocalModels: &fakeLocalModels{},
			onAcquireUse:    func(string) func() { return nil },
		}
		d, err := newTestDaemon(t, Options{
			ComputerID:        "computer-1",
			ControlPlane:      fakeControlPlane{stream: stream},
			IdentityStore:     fakeStore{},
			OperationResolver: localModelOperationResolver{},
			LocalModels:       lib,
		})
		if err != nil {
			t.Fatal(err)
		}
		wake := false
		entry := &modelInvoke{id: "inv-1", cancel: func() {}}
		d.modelInvokes[entry.id] = entry
		d.runModelInvoke(t.Context(), stream, protocol.Command{
			CommandID:   "cmd-1",
			RuntimeType: "pi",
		}, modelInvokeRequest{
			Model:          localRunModel,
			Mode:           provider.ModelInvokeText,
			Input:          "hello",
			WakeLocalModel: &wake,
		}, entry, time.Now())

		events := stream.snapshotEvents()
		if len(events) != 1 {
			t.Fatalf("expected 1 model_invoked event, got %d", len(events))
		}
		var body map[string]any
		if err := json.Unmarshal(events[0].Payload, &body); err != nil {
			t.Fatal(err)
		}
		if body["outcome"] != string(provider.ModelInvokeUnavailable) {
			t.Fatalf("outcome = %v, want %s", body["outcome"], provider.ModelInvokeUnavailable)
		}
	})

	t.Run("wake retries EnsureLoaded on nil AcquireUse and preserves isPiDefault remote selector", func(t *testing.T) {
		remoteSelector := "localmodels/remote." + strings.Repeat("c", 24) + "/qwen-remote"
		var acquireCalls atomic.Int32
		var seenModels []string
		var seenMu sync.Mutex
		baseLib := &fakeLocalModels{}
		lib := &customAcquireLocalModels{
			fakeLocalModels: baseLib,
			onAcquireUse: func(piModel string) func() {
				seenMu.Lock()
				seenModels = append(seenModels, piModel)
				seenMu.Unlock()
				if acquireCalls.Add(1) == 1 {
					// Simulate an engine restart winning between EnsureLoaded and AcquireUse.
					return nil
				}
				return baseLib.AcquireUse(piModel)
			},
		}
		stream := &fakeStream{}
		d, err := newTestDaemon(t, Options{
			ComputerID:        "computer-1",
			ControlPlane:      fakeControlPlane{stream: stream},
			IdentityStore:     fakeStore{},
			OperationResolver: localModelOperationResolver{},
			LocalModels:       lib,
			ModelInvoker: provider.ModelInvoker{
				Lookup: func(context.Context, string) (provider.ModelInvokeRuntime, bool, error) {
					return provider.ModelInvokeRuntime{}, false, nil
				},
			},
			ModelSource: fakeModelSourceStatusOnly{
				status: wire.ModelSourceStatus{
					Mode:         "local",
					Runtime:      "pi",
					RuntimeModel: remoteSelector,
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		wake := true
		entry := &modelInvoke{id: "inv-2", cancel: func() {}}
		d.modelInvokes[entry.id] = entry
		d.runModelInvoke(t.Context(), stream, protocol.Command{
			CommandID:   "cmd-2",
			RuntimeType: "pi",
		}, modelInvokeRequest{
			Model:          "default",
			Mode:           provider.ModelInvokeText,
			Input:          "hello",
			WakeLocalModel: &wake,
		}, entry, time.Now())

		if acquireCalls.Load() != 2 {
			t.Fatalf("expected 2 AcquireUse attempts (retry after nil), got %d", acquireCalls.Load())
		}
		seenMu.Lock()
		for _, m := range seenModels {
			if m != remoteSelector {
				t.Fatalf("expected isPiDefault resolved remote selector %q, got %q", remoteSelector, m)
			}
		}
		seenMu.Unlock()
		baseLib.mu.Lock()
		if len(baseLib.ensured) != 2 || baseLib.ensured[0] != remoteSelector || baseLib.ensured[1] != remoteSelector {
			t.Fatalf("expected 2 EnsureLoaded calls with %q, got %+v", remoteSelector, baseLib.ensured)
		}
		baseLib.mu.Unlock()
	})
}

func TestDaemonOperationStartPrepareHandlesNilAcquireUse(t *testing.T) {
	device, err := transport.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	payload := mustJSON(map[string]any{
		"kind": "run.start", "runtime": map[string]any{"type": "pi"},
		"input": map[string]any{"type": "text", "text": "hello"},
	})
	stream := &fakeStream{commands: []protocol.Command{
		{Type: "runner.welcome", ConnectionEpoch: 7},
		{Type: protocol.CommandRegistrationSnapshot, CommandID: "registration-snapshot-1", ConnectionEpoch: 7,
			Payload: mustJSON([]transport.RuntimeRegistration{{
				RegistrationID: "reg-1",
				Observation: transport.RegistrationObservation{
					TenantID: "tenant-1", OwnerActorID: "owner-1", ProviderType: "pi",
					Status: "online", Revision: 1, Capabilities: []string{"turn"},
				},
			}})},
		{Type: protocol.CommandOperationStart, CommandID: "cmd-start-nil-lease",
			ProtocolVersion: "1.2", TenantID: "tenant-1", RunnerID: "computer-1", RegistrationID: "reg-1", AssignmentRevision: 1,
			AgentID: "agent-1", OperationID: "op-nil-lease", ConnectionEpoch: 7, Payload: payload,
			RunnerRevision: 1, Generation: 1, ExecutionLeaseID: "lease-1", WorkspaceGrantID: "grant-1", RuntimeType: "pi",
			ExecutionContextKey: "context-1", RuntimeInstanceID: "runtime-1", ContextViewRef: testContextViewRef,
		},
	}}

	var acquireCalls atomic.Int32
	baseLib := &fakeLocalModels{}
	lib := &customAcquireLocalModels{
		fakeLocalModels: baseLib,
		onAcquireUse: func(piModel string) func() {
			if acquireCalls.Add(1) == 1 {
				return nil
			}
			return baseLib.AcquireUse(piModel)
		},
	}
	d, err := newTestDaemon(t, Options{
		ComputerID:        "computer-1",
		OperationResolver: localModelOperationResolver{piAgentDir: t.TempDir()},
		ControlPlane:      fakeControlPlane{stream: stream},
		IdentityStore:     fakeStore{value: device},
		LocalModels:       lib,
		Executor: provider.Executor{NewBackend: func(string, native.Profile) (native.Runtime, error) {
			return nil, errors.New("stop after lease verified")
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	d.daemonID = device.DaemonID
	if err := d.runConnection(t.Context(), device); !errors.Is(err, io.EOF) {
		t.Fatalf("runConnection() = %v, want EOF", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if acquireCalls.Load() >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if acquireCalls.Load() != 2 {
		t.Fatalf("expected 2 AcquireUse calls, got %d", acquireCalls.Load())
	}
	baseLib.mu.Lock()
	if len(baseLib.ensured) != 2 {
		t.Fatalf("expected 2 EnsureLoaded calls on nil AcquireUse retry, got %d", len(baseLib.ensured))
	}
	baseLib.mu.Unlock()
}

type fakeCompactParkedSession struct {
	modelID string
}

func (s fakeCompactParkedSession) CompactWithPrepare(ctx context.Context, _ string, prepare func(context.Context, string) error) native.CompactResult {
	if err := prepare(ctx, s.modelID); err != nil {
		return native.CompactResult{Outcome: "failed", Reason: err.Error()}
	}
	return native.CompactResult{Outcome: "compacted"}
}

func TestDaemonSessionCompactHandlesNilAcquireUse(t *testing.T) {
	var acquireCalls atomic.Int32
	baseLib := &fakeLocalModels{}
	lib := &customAcquireLocalModels{
		fakeLocalModels: baseLib,
		onAcquireUse: func(piModel string) func() {
			if acquireCalls.Add(1) == 1 {
				return nil
			}
			return baseLib.AcquireUse(piModel)
		},
	}
	d, err := newTestDaemon(t, Options{
		ComputerID:        "computer-1",
		ControlPlane:      fakeControlPlane{stream: &fakeStream{}},
		IdentityStore:     fakeStore{},
		OperationResolver: localModelOperationResolver{},
		LocalModels:       lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	res := d.executeSessionCompact(t.Context(), "pi", "compact", fakeCompactParkedSession{modelID: localRunModel})
	if res.Outcome != "compacted" {
		t.Fatalf("executeSessionCompact outcome = %q (%s), want compacted", res.Outcome, res.Reason)
	}
	if acquireCalls.Load() != 2 {
		t.Fatalf("expected 2 AcquireUse attempts, got %d", acquireCalls.Load())
	}
	baseLib.mu.Lock()
	if len(baseLib.ensured) != 2 || baseLib.leaseReleases != 1 {
		t.Fatalf("expected 2 EnsureLoaded and 1 release, got ensured=%d releases=%d", len(baseLib.ensured), baseLib.leaseReleases)
	}
	baseLib.mu.Unlock()
}

func TestDaemonRoomPrefixWarmupYieldsOnNilAcquireUse(t *testing.T) {
	var warmupCalled atomic.Bool
	lib := fakePolyStrataLibrary{
		onAcquireUse: func(string) func() { return nil },
	}
	d, err := newTestDaemon(t, Options{
		ComputerID:        "computer-1",
		ControlPlane:      fakeControlPlane{stream: &fakeStream{}},
		IdentityStore:     fakeStore{},
		OperationResolver: localModelOperationResolver{},
		LocalModels:       lib,
		WarmupRoomPrefix: func(context.Context, RoomPrefixWarmupRequest) (int, error) {
			warmupCalled.Store(true)
			return 128, nil
		},
		ProbeRoomWarmupCapabilities: func(context.Context, string) localmodels.RoomWarmupPlan {
			return localmodels.RoomWarmupPlan{
				Probed:  true,
				Request: &native.PiWarmupRequest{},
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	d.roomWarmupDebounce = time.Millisecond
	target := roomPrefixWarmupTarget{
		roomID:      "room-1",
		agentID:     "agent-1",
		contextKey:  "ctx-1",
		fingerprint: "fp-1",
		req: RoomPrefixWarmupRequest{
			Model:  localRunModel,
			Engine: "polystrata",
		},
	}
	warmCtx, cancel := context.WithCancel(t.Context())
	d.roomWarmupMu.Lock()
	d.roomWarmupActive = roomWarmupSlot{
		cancel:     cancel,
		roomID:     target.roomID,
		agentID:    target.agentID,
		contextKey: target.contextKey,
	}
	d.roomWarmupGen = 1
	d.roomWarmupWG.Add(1)
	d.roomWarmupMu.Unlock()

	d.runRoomPrefixWarmup(warmCtx, cancel, 1, 0, target, func(context.Context, RoomPrefixWarmupRequest) (int, error) {
		warmupCalled.Store(true)
		return 128, nil
	})
	if warmupCalled.Load() {
		t.Fatal("WarmupRoomPrefix must not run when AcquireUse returns nil")
	}
}

func TestDaemonByokAndCloudPiNotRejectedOrSpinning(t *testing.T) {
	lib := localmodels.New(localmodels.Options{IdleUnloadTTL: -1})
	defer lib.Close()

	for _, sel := range []string{"localmodels-byok/gpt-4o", "openai/gpt-5"} {
		t.Run(sel, func(t *testing.T) {
			stream := &fakeStream{}
			d, err := newTestDaemon(t, Options{
				ComputerID:        "computer-1",
				ControlPlane:      fakeControlPlane{stream: stream},
				IdentityStore:     fakeStore{},
				OperationResolver: localModelOperationResolver{},
				LocalModels:       lib,
				ModelInvoker: provider.ModelInvoker{
					Lookup: func(context.Context, string) (provider.ModelInvokeRuntime, bool, error) {
						return provider.ModelInvokeRuntime{}, false, nil
					},
				},
			})
			if err != nil {
				t.Fatal(err)
			}

			release, code, err := d.ensureLocalModelUse(t.Context(), "pi", sel)
			if err != nil || code != "" || release == nil {
				t.Fatalf("ensureLocalModelUse(%q) = (%v, %q, %v), want non-nil lease", sel, release != nil, code, err)
			}
			release()

			wake := false
			entry := &modelInvoke{id: "inv-byok-" + sel, cancel: func() {}}
			d.modelInvokes[entry.id] = entry
			d.runModelInvoke(t.Context(), stream, protocol.Command{
				CommandID:   "cmd-byok-" + sel,
				RuntimeType: "pi",
			}, modelInvokeRequest{
				Model:          sel,
				Mode:           provider.ModelInvokeText,
				Input:          "hello",
				WakeLocalModel: &wake,
			}, entry, time.Now())

			events := stream.snapshotEvents()
			if len(events) != 1 {
				t.Fatalf("expected 1 model_invoked event, got %d", len(events))
			}
			var body map[string]any
			if err := json.Unmarshal(events[0].Payload, &body); err != nil {
				t.Fatal(err)
			}
			if body["outcome"] == string(provider.ModelInvokeUnavailable) {
				t.Fatalf("non-local Pi model %q must not be rejected as standby/unavailable: %+v", sel, body)
			}
		})
	}
}

func TestInvokeUIAdvisorNilAcquireUseReturnsKVUnsafeWithoutPanic(t *testing.T) {
	inv := &recordingAdvisorInvoker{reply: "should not run"}
	lm := &customAcquireLocalModels{
		fakeLocalModels: &fakeLocalModels{},
		onAcquireUse:    func(string) func() { return nil },
	}
	d := &Daemon{modelInvoker: inv, localModels: lm}

	_, err := d.invokeUIAdvisor(t.Context(), provider.OperationSpec{
		Provider: "pi",
		Model:    "localmodels/qwen3-32b",
	}, "sys", "capsule")
	if !errors.Is(err, provider.ErrUIAdvisorKVUnsafe) {
		t.Fatalf("invokeUIAdvisor() err = %v, want ErrUIAdvisorKVUnsafe", err)
	}
	if len(inv.calls) != 0 {
		t.Fatalf("expected 0 model invocations when AcquireUse returned nil, got %d", len(inv.calls))
	}
}

func TestDaemonImplicitCloudSubscriptionPiNotFencedByLocalEngineRestart(t *testing.T) {
	t.Run("subscription mode does not reject or block implicit empty Pi selector", func(t *testing.T) {
		var acquireCalls atomic.Int32
		var ensureCalls atomic.Int32
		baseLib := &fakeLocalModels{}
		lib := &customAcquireLocalModels{
			fakeLocalModels: baseLib,
			onAcquireUse: func(piModel string) func() {
				acquireCalls.Add(1)
				return nil // Simulate an active local engine swap / Kit switch.
			},
		}
		stream := &fakeStream{}
		d, err := newTestDaemon(t, Options{
			ComputerID:        "computer-1",
			ControlPlane:      fakeControlPlane{stream: stream},
			IdentityStore:     fakeStore{},
			OperationResolver: localModelOperationResolver{},
			LocalModels:       lib,
			ModelSource: fakeModelSourceStatusOnly{
				status: wire.ModelSourceStatus{Mode: "subscription", Runtime: "claude"},
			},
			ModelInvoker: provider.ModelInvoker{
				Lookup: func(context.Context, string) (provider.ModelInvokeRuntime, bool, error) {
					return provider.ModelInvokeRuntime{}, false, nil
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		// ensureLocalModelUse("pi", "") must return immediately without touching localModels.
		ensureCtx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		release, code, err := d.ensureLocalModelUse(ensureCtx, "pi", "")
		if err != nil || code != "" || release == nil {
			t.Fatalf("ensureLocalModelUse(pi, '') in subscription mode = (%v, %q, %v), want immediate non-nil lease", release != nil, code, err)
		}
		release()

		// Non-waking model_invoke with request.Model == "" must NOT be rejected as standby.
		wakeFalse := false
		entry1 := &modelInvoke{id: "inv-sub-nowake", cancel: func() {}}
		d.modelInvokes[entry1.id] = entry1
		d.runModelInvoke(t.Context(), stream, protocol.Command{
			CommandID:   "cmd-sub-nowake",
			RuntimeType: "pi",
		}, modelInvokeRequest{
			Model:          "",
			Mode:           provider.ModelInvokeText,
			Input:          "hello",
			WakeLocalModel: &wakeFalse,
		}, entry1, time.Now())

		// Waking model_invoke with request.Model == "" must NOT block on local engine restart.
		wakeTrue := true
		entry2 := &modelInvoke{id: "inv-sub-wake", cancel: func() {}}
		d.modelInvokes[entry2.id] = entry2
		wakeCtx, wakeCancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer wakeCancel()
		d.runModelInvoke(wakeCtx, stream, protocol.Command{
			CommandID:   "cmd-sub-wake",
			RuntimeType: "pi",
		}, modelInvokeRequest{
			Model:          "",
			Mode:           provider.ModelInvokeText,
			Input:          "hello",
			WakeLocalModel: &wakeTrue,
		}, entry2, time.Now())

		events := stream.snapshotEvents()
		if len(events) != 2 {
			t.Fatalf("expected 2 model_invoked events, got %d", len(events))
		}
		for i, ev := range events {
			var body map[string]any
			if err := json.Unmarshal(ev.Payload, &body); err != nil {
				t.Fatal(err)
			}
			if body["outcome"] == string(provider.ModelInvokeUnavailable) || body["outcome"] == string(provider.ModelInvokeTimedOut) {
				t.Fatalf("event %d falsely rejected/timed out implicit cloud Pi call: %+v", i, body)
			}
		}
		if acquireCalls.Load() != 0 || ensureCalls.Load() != 0 {
			t.Fatalf("subscription implicit Pi call touched localModels: acquire=%d ensure=%d", acquireCalls.Load(), ensureCalls.Load())
		}
	})

	t.Run("local mode still fences implicit empty Pi selector during local engine restart", func(t *testing.T) {
		lib := &customAcquireLocalModels{
			fakeLocalModels: &fakeLocalModels{},
			onAcquireUse:    func(string) func() { return nil },
		}
		stream := &fakeStream{}
		d, err := newTestDaemon(t, Options{
			ComputerID:        "computer-1",
			ControlPlane:      fakeControlPlane{stream: stream},
			IdentityStore:     fakeStore{},
			OperationResolver: localModelOperationResolver{},
			LocalModels:       lib,
			ModelSource: fakeModelSourceStatusOnly{
				status: wire.ModelSourceStatus{Mode: "local", Runtime: "pi"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		wakeFalse := false
		entry := &modelInvoke{id: "inv-local-nowake", cancel: func() {}}
		d.modelInvokes[entry.id] = entry
		d.runModelInvoke(t.Context(), stream, protocol.Command{
			CommandID:   "cmd-local-nowake",
			RuntimeType: "pi",
		}, modelInvokeRequest{
			Model:          "",
			Mode:           provider.ModelInvokeText,
			Input:          "hello",
			WakeLocalModel: &wakeFalse,
		}, entry, time.Now())

		events := stream.snapshotEvents()
		if len(events) != 1 {
			t.Fatalf("expected 1 model_invoked event, got %d", len(events))
		}
		var body map[string]any
		if err := json.Unmarshal(events[0].Payload, &body); err != nil {
			t.Fatal(err)
		}
		if body["outcome"] != string(provider.ModelInvokeUnavailable) {
			t.Fatalf("local-mode implicit Pi call during restart = %+v, want unavailable", body)
		}
	})
}

type deadlineCapturingStream struct {
	fakeStream
	mu          sync.Mutex
	hasDeadline bool
}

func (s *deadlineCapturingStream) Send(ctx context.Context, event protocol.Event) error {
	s.mu.Lock()
	_, s.hasDeadline = ctx.Deadline()
	s.mu.Unlock()
	return s.fakeStream.Send(ctx, event)
}

func TestPublishLocalModelsDoesNotClampStreamContextToTwoSeconds(t *testing.T) {
	stream := &deadlineCapturingStream{}
	d, err := newTestDaemon(t, Options{
		ComputerID:        "computer-1",
		ControlPlane:      fakeControlPlane{stream: &stream.fakeStream},
		IdentityStore:     fakeStore{},
		OperationResolver: localModelOperationResolver{},
	})
	if err != nil {
		t.Fatal(err)
	}
	d.connectionMu.Lock()
	d.localModelsStream = stream
	d.connectionMu.Unlock()

	d.PublishLocalModels(wire.LocalModelsSnapshot{Available: true})

	stream.mu.Lock()
	hasDeadline := stream.hasDeadline
	stream.mu.Unlock()
	if hasDeadline {
		t.Fatal("PublishLocalModels must not wrap stream.Send in a context deadline that overrides gatewayStream writeTimeout")
	}
}
