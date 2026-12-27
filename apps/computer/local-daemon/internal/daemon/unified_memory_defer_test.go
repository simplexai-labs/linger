package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/localtools"
)

type fakeExternalLeaseTools struct {
	LocalToolBinder
	entered chan struct{}
	release chan struct{}
	waits   int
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
	f.waits++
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

	// 1. Non-darwin hosts never defer.
	isUnifiedMemoryDeferHost = func() bool { return false }
	tools := &fakeExternalLeaseTools{}
	d := &Daemon{localTools: tools}
	if err := d.WaitForLocalUnifiedMemoryIdle(t.Context(), "localmodels-lib-qwen/qwen3.5"); err != nil {
		t.Fatalf("non-darwin err = %v", err)
	}
	if tools.waits != 0 {
		t.Fatalf("non-darwin deferred %d times, want 0", tools.waits)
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
	if tools.waits != 0 {
		t.Fatalf("remote/BYOK/cloud models deferred %d times, want 0", tools.waits)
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
