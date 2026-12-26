package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/localtools"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/mcpproxy"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

type fakeExternalLeaseTools struct {
	mu      sync.Mutex
	snap    localtools.ExternalForegroundLeaseSnapshot
	waitCh  chan struct{}
	waitErr error
	waits   int
}

func (*fakeExternalLeaseTools) Bind(context.Context, provider.OperationSpec, mcpproxy.OperationIdentity, *mcpproxy.Set) error {
	return nil
}

func (*fakeExternalLeaseTools) BindUI(context.Context, provider.OperationSpec, mcpproxy.OperationIdentity, *mcpproxy.Set) error {
	return nil
}

func (f *fakeExternalLeaseTools) AcquireExternalForegroundLease(req localtools.ExternalForegroundLeaseRequest) (localtools.ExternalForegroundLeaseSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snap = localtools.ExternalForegroundLeaseSnapshot{
		Active:                  true,
		HolderID:                req.HolderID,
		OwnerKind:               req.OwnerKind,
		Mode:                    req.Mode,
		DeferLocalUnifiedMemory: req.DeferLocalUnifiedMemory,
	}
	return f.snap, nil
}

func (f *fakeExternalLeaseTools) ReleaseExternalForegroundLease(string) localtools.ExternalForegroundLeaseSnapshot {
	f.mu.Lock()
	f.snap = localtools.ExternalForegroundLeaseSnapshot{}
	ch := f.waitCh
	f.waitCh = nil
	f.mu.Unlock()
	if ch != nil {
		close(ch)
	}
	return localtools.ExternalForegroundLeaseSnapshot{}
}

func (f *fakeExternalLeaseTools) ReleaseAllExternalForegroundLeases() {
	_ = f.ReleaseExternalForegroundLease("")
}

func (f *fakeExternalLeaseTools) ExternalForegroundLeaseStatus() localtools.ExternalForegroundLeaseSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap
}

func (f *fakeExternalLeaseTools) WaitForLocalUnifiedMemoryWindow(ctx context.Context, _ time.Duration) error {
	f.mu.Lock()
	f.waits++
	ch := f.waitCh
	err := f.waitErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	if ch == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-ch:
		return nil
	}
}

func TestApplyLocalModelPiProfileSetsBackgroundPriorityWhenExternalLeaseActive(t *testing.T) {
	leaseTools := &fakeExternalLeaseTools{}
	source := &byokEngineSource{}
	source.gatewayMode = "byok"
	d := &Daemon{
		modelSource: source,
		localTools:  leaseTools,
	}

	// Without active external foreground lease, InferencePriority stays unset (default foreground).
	specIdle := provider.OperationSpec{Provider: "pi", Model: "localmodels-byok/demo"}
	d.applyLocalModelPiProfile(&specIdle)
	if specIdle.LocalEngine != "polystrata" || specIdle.InferencePriority != "" {
		t.Fatalf("idle spec = %+v, want LocalEngine=polystrata InferencePriority=\"\"", specIdle)
	}

	// With active external foreground lease, PolyStrata Pi Run gets background priority.
	_, _ = leaseTools.AcquireExternalForegroundLease(localtools.ExternalForegroundLeaseRequest{
		HolderID: "live-skydive-1",
		Mode:     "drive",
	})
	specBusy := provider.OperationSpec{Provider: "pi", Model: "localmodels-byok/demo"}
	d.applyLocalModelPiProfile(&specBusy)
	if specBusy.InferencePriority != native.PiSkydivePriorityBackground {
		t.Fatalf("busy spec InferencePriority = %q, want %q", specBusy.InferencePriority, native.PiSkydivePriorityBackground)
	}
}

func TestWaitForLocalUnifiedMemoryIdleScopedToDarwinLocalModelsOnly(t *testing.T) {
	origHost := isUnifiedMemoryDeferHost
	t.Cleanup(func() { isUnifiedMemoryDeferHost = origHost })

	leaseTools := &fakeExternalLeaseTools{waitCh: make(chan struct{})}
	d := &Daemon{localTools: leaseTools}

	// Non-darwin host must never defer.
	isUnifiedMemoryDeferHost = func() bool { return false }
	if err := d.WaitForLocalUnifiedMemoryIdle(t.Context(), "localmodels-lib-1/qwen"); err != nil {
		t.Fatalf("non-darwin err: %v", err)
	}
	if leaseTools.waits != 0 {
		t.Fatalf("non-darwin waited %d times, want 0", leaseTools.waits)
	}

	// Darwin host + remote BYOK model (e.g. discrete GPU 118:18426) must never defer.
	isUnifiedMemoryDeferHost = func() bool { return true }
	if err := d.WaitForLocalUnifiedMemoryIdle(t.Context(), "localmodels-byok/qwen-35b"); err != nil {
		t.Fatalf("remote byok err: %v", err)
	}
	if leaseTools.waits != 0 {
		t.Fatalf("remote byok waited %d times, want 0", leaseTools.waits)
	}

	// Darwin host + managed local loopback model defers and wakes promptly on ctx cancel.
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	err := d.WaitForLocalUnifiedMemoryIdle(ctx, "localmodels-lib-1/qwen-35b")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("darwin local model err = %v, want context.Canceled", err)
	}
	if leaseTools.waits != 1 {
		t.Fatalf("darwin local model waited %d times, want 1", leaseTools.waits)
	}
}

func TestPrefixWarmupRunnerWaitBeforeStepAbortsImmediatelyOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	calledRun := false
	runner := &PrefixWarmupRunner{
		ManagedMCPExtension: "/tmp/pi-mcp.mjs",
		WaitBeforeStep: func(waitCtx context.Context, _ string) error {
			return waitCtx.Err()
		},
		RunWarmup: func(context.Context, native.Profile, string, string, string, string, native.StrataPinSpec, json.RawMessage) error {
			calledRun = true
			return nil
		},
	}
	if _, err := runner.WarmupRoomPrefix(ctx, RoomPrefixWarmupRequest{
		Model:        "localmodels-lib-1/qwen",
		WorkingDir:   t.TempDir(),
		SystemPrompt: "hello",
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("WarmupRoomPrefix err = %v, want context.Canceled", err)
	}
	if calledRun {
		t.Fatal("RunWarmup ran despite canceled WaitBeforeStep")
	}
}
