package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	lingercontext "github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/context"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/localtools"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/localmodels"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

type fakeExternalLeaseTools struct {
	LocalToolBinder
	entered chan struct{}
	release chan struct{}
	waits   atomic.Int32
}

func (f *fakeExternalLeaseTools) AcquireExternalForegroundLease(req localtools.ExternalForegroundLeaseRequest) (localtools.ExternalForegroundLeaseSnapshot, error) {
	return localtools.ExternalForegroundLeaseSnapshot{
		Active:                  true,
		HolderID:                req.HolderID,
		OwnerKind:               req.OwnerKind,
		Mode:                    "drive",
		DeferLocalUnifiedMemory: req.DeferLocalUnifiedMemory,
	}, nil
}

func (f *fakeExternalLeaseTools) ReleaseExternalForegroundLease(string) localtools.ExternalForegroundLeaseSnapshot {
	return localtools.ExternalForegroundLeaseSnapshot{}
}

func (f *fakeExternalLeaseTools) ReleaseAllExternalForegroundLeases() {}

func (f *fakeExternalLeaseTools) ExternalForegroundLeaseStatus() localtools.ExternalForegroundLeaseSnapshot {
	return localtools.ExternalForegroundLeaseSnapshot{}
}

func (f *fakeExternalLeaseTools) WaitForLocalUnifiedMemoryWindow(ctx context.Context, _ time.Duration) error {
	f.waits.Add(1)
	if f.entered != nil {
		select {
		case f.entered <- struct{}{}:
		default:
		}
	}
	if f.release == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-f.release:
		return nil
	}
}

func TestWaitForLocalUnifiedMemoryIdleScopingAndDeterministicWakeup(t *testing.T) {
	origHost := isUnifiedMemoryDeferHost
	t.Cleanup(func() { isUnifiedMemoryDeferHost = origHost })

	// 0. AcquireExternalForegroundLease fails closed when no controller is attached.
	emptyDaemon := &Daemon{}
	if _, err := emptyDaemon.AcquireExternalForegroundLease(localtools.ExternalForegroundLeaseRequest{
		HolderID: "skydive-1",
		Mode:     "drive",
	}); !errors.Is(err, ErrExternalLeaseUnavailable) {
		t.Fatalf("nil localTools AcquireExternalForegroundLease err = %v, want ErrExternalLeaseUnavailable", err)
	}

	// 1. Non-darwin hosts never defer.
	isUnifiedMemoryDeferHost = func() bool { return false }
	tools := &fakeExternalLeaseTools{}
	d := &Daemon{localTools: tools}
	if err := d.WaitForLocalUnifiedMemoryIdle(t.Context(), "localmodels-lib-qwen/qwen3.5"); err != nil {
		t.Fatalf("non-darwin err = %v", err)
	}
	if tools.waits.Load() != 0 {
		t.Fatalf("non-darwin deferred %d times, want 0", tools.waits.Load())
	}

	// 2. On darwin, remote Kits and BYOK never defer; only local managed Kits defer.
	isUnifiedMemoryDeferHost = func() bool { return true }
	for _, model := range []string{
		"localmodels-lib-remote.0123456789abcdef01234567/qwen4",
		"localmodels-byok/demo",
		"openai/gpt-5",
		"",
	} {
		if err := d.WaitForLocalUnifiedMemoryIdle(t.Context(), model); err != nil {
			t.Fatalf("model %q err = %v", model, err)
		}
	}
	if tools.waits.Load() != 0 {
		t.Fatalf("remote/BYOK/cloud models deferred %d times, want 0", tools.waits.Load())
	}

	// 3. Managed local loopback Kit defers deterministically and wakes on release.
	tools = &fakeExternalLeaseTools{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	d = &Daemon{localTools: tools}
	done := make(chan error, 1)
	go func() {
		done <- d.WaitForLocalUnifiedMemoryIdle(t.Context(), "localmodels-lib-qwen/qwen3.5")
	}()
	select {
	case <-tools.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("WaitForLocalUnifiedMemoryWindow never entered")
	}
	close(tools.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("local Kit wait err = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("local Kit wait did not wake on release")
	}

	// 4. Context cancellation aborts deferral immediately.
	tools = &fakeExternalLeaseTools{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	d = &Daemon{localTools: tools}
	ctx, cancel := context.WithCancel(t.Context())
	done = make(chan error, 1)
	go func() {
		done <- d.WaitForLocalUnifiedMemoryIdle(ctx, "localmodels-lib-qwen/qwen3.5")
	}()
	select {
	case <-tools.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("WaitForLocalUnifiedMemoryWindow never entered before cancel")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled wait err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("local Kit wait did not wake on cancel")
	}
}

func TestInvokeModelWithLeaseUnifiedMemoryDeferral(t *testing.T) {
	origHost := isUnifiedMemoryDeferHost
	t.Cleanup(func() { isUnifiedMemoryDeferHost = origHost })
	isUnifiedMemoryDeferHost = func() bool { return true }

	const localKitModel = "localmodels-lib-qwen/qwen3.5"

	newHarness := func(t *testing.T, tools *fakeExternalLeaseTools) (*Daemon, *fakeModelInvoker) {
		t.Helper()
		invoker := newFakeModelInvoker()
		close(invoker.release)
		d, err := newTestDaemon(t, Options{
			ComputerID:        "computer-1",
			ControlPlane:      fakeControlPlane{stream: &fakeStream{}},
			IdentityStore:     fakeStore{},
			OperationResolver: prepareOperationResolver{workingDirectory: t.TempDir()},
			ModelInvoker:      invoker,
			LocalTools:        tools,
		})
		if err != nil {
			t.Fatal(err)
		}
		d.dialNetwork = func(context.Context, string, string) error { return nil }
		return d, invoker
	}

	// 1. Foreground requests (StreamDeltas or ExpectedSessionInstanceID) never defer.
	for _, tc := range []struct {
		name string
		req  modelInvokeRequest
	}{
		{
			name: "stream_deltas_foreground",
			req:  modelInvokeRequest{Model: localKitModel, StreamDeltas: true},
		},
		{
			name: "resident_session_foreground",
			req:  modelInvokeRequest{Model: localKitModel, ExpectedSessionInstanceID: "inst-fg-1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools := &fakeExternalLeaseTools{release: make(chan struct{})}
			d, invoker := newHarness(t, tools)
			var released atomic.Bool
			res := d.invokeModelWithLease(
				t.Context(),
				&fakeStream{},
				protocol.Command{RuntimeType: "pi"},
				tc.req,
				&modelInvoke{id: tc.name},
				func() { released.Store(true) },
			)
			if res.Outcome != provider.ModelInvokeCompleted {
				t.Fatalf("outcome = %q (%s), want completed", res.Outcome, res.Reason)
			}
			if tools.waits.Load() != 0 {
				t.Fatalf("foreground request deferred %d times, want 0", tools.waits.Load())
			}
			if !released.Load() {
				t.Fatal("releaseLocalModel was not called")
			}
			select {
			case <-invoker.started:
			default:
				t.Fatal("foreground request did not invoke model")
			}
		})
	}

	// 2. Background local Kit request defers until unified memory is released, then completes.
	t.Run("background_defers_then_completes", func(t *testing.T) {
		tools := &fakeExternalLeaseTools{
			entered: make(chan struct{}, 1),
			release: make(chan struct{}),
		}
		d, invoker := newHarness(t, tools)
		done := make(chan provider.ModelInvokeResult, 1)
		go func() {
			done <- d.invokeModelWithLease(
				t.Context(),
				&fakeStream{},
				protocol.Command{RuntimeType: "pi"},
				modelInvokeRequest{Model: localKitModel, TimeoutMS: 5_000},
				&modelInvoke{id: "bg-complete"},
				func() {},
			)
		}()
		select {
		case <-tools.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("background invokeModelWithLease did not enter deferral wait")
		}
		select {
		case <-invoker.started:
			t.Fatal("model was invoked before unified memory deferral released")
		default:
		}
		close(tools.release)
		select {
		case res := <-done:
			if res.Outcome != provider.ModelInvokeCompleted {
				t.Fatalf("outcome = %q (%s), want completed", res.Outcome, res.Reason)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("background invokeModelWithLease did not finish after release")
		}
	})

	// 3. Parent context cancellation maps to ModelInvokeCanceled without invoking model.
	t.Run("background_parent_cancel_maps_to_canceled", func(t *testing.T) {
		tools := &fakeExternalLeaseTools{
			entered: make(chan struct{}, 1),
			release: make(chan struct{}),
		}
		d, invoker := newHarness(t, tools)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan provider.ModelInvokeResult, 1)
		go func() {
			done <- d.invokeModelWithLease(
				ctx,
				&fakeStream{},
				protocol.Command{RuntimeType: "pi"},
				modelInvokeRequest{Model: localKitModel, TimeoutMS: 5_000},
				&modelInvoke{id: "bg-cancel"},
				func() {},
			)
		}()
		select {
		case <-tools.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("background invokeModelWithLease did not enter deferral wait")
		}
		cancel()
		res := <-done
		if res.Outcome != provider.ModelInvokeCanceled {
			t.Fatalf("canceled outcome = %q (%s), want %q", res.Outcome, res.Reason, provider.ModelInvokeCanceled)
		}
		select {
		case <-invoker.started:
			t.Fatal("canceled request must not invoke model")
		default:
		}
	})

	// 4. Invoke timeout while parent ctx is still live maps to ModelInvokeTimedOut.
	t.Run("background_timeout_maps_to_timed_out", func(t *testing.T) {
		tools := &fakeExternalLeaseTools{
			entered: make(chan struct{}, 1),
			release: make(chan struct{}),
		}
		d, invoker := newHarness(t, tools)
		res := d.invokeModelWithLease(
			t.Context(),
			&fakeStream{},
			protocol.Command{RuntimeType: "pi"},
			modelInvokeRequest{Model: localKitModel, TimeoutMS: 30},
			&modelInvoke{id: "bg-timeout"},
			func() {},
		)
		if res.Outcome != provider.ModelInvokeTimedOut {
			t.Fatalf("timed-out outcome = %q (%s), want %q", res.Outcome, res.Reason, provider.ModelInvokeTimedOut)
		}
		if tools.waits.Load() != 1 {
			t.Fatalf("waits = %d, want 1", tools.waits.Load())
		}
		select {
		case <-invoker.started:
			t.Fatal("timed-out request must not invoke model")
		default:
		}
	})
}

func TestPrefixWarmupRunnerWaitBeforeStepDeferralAndPreemption(t *testing.T) {
	contentServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/conn/static-prefixes/v1" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"version":                    1,
			"marker":                     lingercontext.StaticPrefixEndMarker,
			"compact_max_context_tokens": 128 * 1024,
			"prefixes": map[string]any{
				"meta":      map[string]any{"full": "META", "compact": "META"},
				"alter_ego": map[string]any{"full": "ALTER", "compact": "ALTER"},
			},
		})
	}))
	defer contentServer.Close()

	// 1. RAM step aborts cleanly before RunWarmup when WaitBeforeStep returns error.
	t.Run("ram_step_aborts_on_wait_error", func(t *testing.T) {
		var runCalls atomic.Int32
		waitErr := errors.New("unified memory wait canceled")
		runner := &PrefixWarmupRunner{
			ContentURL: func() string { return contentServer.URL + "/conn" },
			PiInstallation: func() (lingercontext.ProviderInstallation, bool) {
				return lingercontext.ProviderInstallation{ExecutablePath: "/usr/local/bin/pi"}, true
			},
			ManagedMCPExtension: "/opt/tools/pi-mcp.mjs",
			HTTPClient:          contentServer.Client(),
			WaitBeforeStep: func(_ context.Context, model string) error {
				if model != "localmodels-lib-qwen/qwen4" {
					t.Fatalf("WaitBeforeStep model = %q", model)
				}
				return waitErr
			},
			RunWarmup: func(context.Context, native.Profile, string, string, string, string, native.PiWarmupRequest, json.RawMessage) error {
				runCalls.Add(1)
				return nil
			},
		}
		done, err := runner.Warmup(t.Context(), localmodels.PrefixWarmupTarget{
			ModelID: "qwen4",
			PiModel: "localmodels-lib-qwen/qwen4",
			Plan:    testWarmupPlan("low"),
		})
		if done || !errors.Is(err, waitErr) {
			t.Fatalf("RAM WaitBeforeStep err = (%t, %v), want (false, %v)", done, err, waitErr)
		}
		if runCalls.Load() != 0 {
			t.Fatalf("RunWarmup called %d times, want 0", runCalls.Load())
		}
	})

	// 2. Disk step releases idle lease and retries once when preempted during WaitBeforeStep.
	t.Run("disk_step_releases_idle_and_retries_on_preemption_during_wait", func(t *testing.T) {
		var waitCalls atomic.Int32
		var beginIdleCalls atomic.Int32
		var releaseIdleCalls atomic.Int32
		var runCalls atomic.Int32
		runner := &PrefixWarmupRunner{
			ContentURL: func() string { return contentServer.URL + "/conn" },
			PiInstallation: func() (lingercontext.ProviderInstallation, bool) {
				return lingercontext.ProviderInstallation{ExecutablePath: "/usr/local/bin/pi"}, true
			},
			ManagedMCPExtension: "/opt/tools/pi-mcp.mjs",
			HTTPClient:          contentServer.Client(),
			WaitBeforeStep: func(_ context.Context, _ string) error {
				// Calls 1-2 are RAM steps; call 3 is first attempt of first disk step.
				if waitCalls.Add(1) == 3 {
					return context.Canceled
				}
				return nil
			},
			RunWarmup: func(context.Context, native.Profile, string, string, string, string, native.PiWarmupRequest, json.RawMessage) error {
				runCalls.Add(1)
				return nil
			},
		}
		done, err := runner.Warmup(t.Context(), localmodels.PrefixWarmupTarget{
			ModelID: "qwen4",
			PiModel: "localmodels-lib-qwen/qwen4",
			Plan:    testWarmupPlan("low", "high"),
			BeginIdleStep: func(parentCtx, _ context.Context) (context.Context, func() bool, func(), error) {
				attempt := beginIdleCalls.Add(1)
				preempted := attempt == 1
				return parentCtx, func() bool { return preempted }, func() { releaseIdleCalls.Add(1) }, nil
			},
		})
		if err != nil || !done {
			t.Fatalf("disk preemption Warmup = (%t, %v), want (true, nil)", done, err)
		}
		// 2 disk steps + 1 retry for the preempted first disk step = 3 BeginIdleStep / releaseIdle pairs.
		if beginIdleCalls.Load() != 3 || releaseIdleCalls.Load() != 3 {
			t.Fatalf("beginIdle=%d releaseIdle=%d, want 3/3 (balanced cleanup + retry)", beginIdleCalls.Load(), releaseIdleCalls.Load())
		}
		// 2 RAM runs + 2 completed disk runs = 4 RunWarmup calls.
		if runCalls.Load() != 4 {
			t.Fatalf("RunWarmup calls = %d, want 4", runCalls.Load())
		}
	})

	// 3. WarmupRoomPrefix invokes WaitBeforeStep and propagates cancellation before touching Pi.
	t.Run("warmup_room_prefix_defers_and_propagates_error", func(t *testing.T) {
		waitErr := errors.New("room warmup deferred and canceled")
		var gotModel string
		runner := &PrefixWarmupRunner{
			ManagedMCPExtension: "/opt/tools/pi-mcp.mjs",
			WaitBeforeStep: func(_ context.Context, model string) error {
				gotModel = model
				return waitErr
			},
		}
		tokens, err := runner.WarmupRoomPrefix(t.Context(), RoomPrefixWarmupRequest{
			Model:        "localmodels-lib-qwen/qwen4",
			WorkingDir:   t.TempDir(),
			SystemPrompt: "You are a helpful assistant.",
		})
		if tokens != 0 || !errors.Is(err, waitErr) || gotModel != "localmodels-lib-qwen/qwen4" {
			t.Fatalf("WarmupRoomPrefix = (%d, %v, model=%q), want (0, %v, localmodels-lib-qwen/qwen4)", tokens, err, gotModel, waitErr)
		}
	})
}
