package localtools

import (
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/mcpproxy"
)

func TestManagerComputerUseAppTrackingAndStopControls(t *testing.T) {
	m, err := New(Options{StateDirectory: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var cancelledA, cancelledB atomic.Bool
	opA := &operation{manager: m, cancel: func() { cancelledA.Store(true) }}
	opB := &operation{manager: m, cancel: func() { cancelledB.Store(true) }}

	m.recordComputerUseWindow(opA, 101, "com.apple.Notes", "Notes", 20)
	m.recordComputerUseWindow(opA, 101, "com.apple.Notes", "Notes", 10)
	m.recordComputerUseWindow(opB, 202, "com.apple.Safari", "Safari", 30)

	apps := m.ActiveComputerUseApps()
	if len(apps) != 2 {
		t.Fatalf("active apps = %+v, want 2", apps)
	}
	if apps[0].BundleID != "com.apple.Notes" || apps[0].AppName != "Notes" || apps[0].PID != 101 || !slices.Equal(apps[0].WindowIDs, []uint32{10, 20}) {
		t.Fatalf("apps[0] = %+v", apps[0])
	}
	if apps[1].BundleID != "com.apple.Safari" || apps[1].AppName != "Safari" || apps[1].PID != 202 || !slices.Equal(apps[1].WindowIDs, []uint32{30}) {
		t.Fatalf("apps[1] = %+v", apps[1])
	}

	m.StopComputerUseApp("com.apple.Notes", 101)
	if !cancelledA.Load() {
		t.Fatal("opA targeting Notes was not cancelled")
	}
	if cancelledB.Load() {
		t.Fatal("opB targeting Safari was unexpectedly cancelled")
	}
	apps = m.ActiveComputerUseApps()
	if len(apps) != 1 || apps[0].BundleID != "com.apple.Safari" {
		t.Fatalf("remaining apps = %+v, want Safari only", apps)
	}

	m.StopAllComputerUse()
	if !cancelledB.Load() {
		t.Fatal("opB was not cancelled by StopAllComputerUse")
	}
	if apps := m.ActiveComputerUseApps(); len(apps) != 0 {
		t.Fatalf("active apps after stop all = %+v, want empty", apps)
	}
}

func TestCuaCursorThemeDirDetection(t *testing.T) {
	root := t.TempDir()
	cuaBinary := filepath.Join(root, "cua-driver")
	if got := cuaCursorThemeDir(cuaBinary); got != "" {
		t.Fatalf("expected empty dir when theme missing, got %q", got)
	}
	themeDir := filepath.Join(root, "cursor-themes")
	if err := os.MkdirAll(themeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(themeDir, lingerCursorThemeFile), []byte("CUATHEM3"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := cuaCursorThemeDir(cuaBinary); got != themeDir {
		t.Fatalf("cuaCursorThemeDir = %q, want %q", got, themeDir)
	}
}

func TestReleaseOperationComputerUseKeepsOperationAliveAndAllowsReattach(t *testing.T) {
	m, err := New(Options{StateDirectory: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var cancelled atomic.Bool
	id := mcpproxy.OperationIdentity{OperationID: "op-bg-1", ExecutionLeaseID: "lease-1"}
	op := &operation{
		manager:   m,
		identity:  id,
		pauseGate: newPauseGate(time.Minute),
		cancel:    func() { cancelled.Store(true) },
	}
	m.mu.Lock()
	m.operations[op] = true
	m.mu.Unlock()
	m.recordComputerUseWindow(op, 101, "com.apple.Notes", "Notes", 20)
	if apps := m.ActiveComputerUseApps(); len(apps) != 1 {
		t.Fatalf("active apps before release = %+v, want 1", apps)
	}

	// Unrelated Operation ID must not affect op.
	m.ReleaseOperationComputerUse(mcpproxy.OperationIdentity{OperationID: "op-other"})
	if apps := m.ActiveComputerUseApps(); len(apps) != 1 {
		t.Fatalf("unrelated release cleared active apps: %+v", apps)
	}

	// Releasing op clears active tracking without cancelling op.
	m.ReleaseOperationComputerUse(id)
	if cancelled.Load() {
		t.Fatal("ReleaseOperationComputerUse must not cancel the operation")
	}
	if apps := m.ActiveComputerUseApps(); len(apps) != 0 {
		t.Fatalf("active apps after release = %+v, want empty", apps)
	}

	// Subsequent desktop activity on the same Operation cleanly re-attaches.
	m.recordComputerUseWindow(op, 101, "com.apple.Notes", "Notes", 21)
	apps := m.ActiveComputerUseApps()
	if len(apps) != 1 || !slices.Equal(apps[0].WindowIDs, []uint32{21}) {
		t.Fatalf("active apps after reattach = %+v, want window 21", apps)
	}
}

func TestCuaOverlayIdleTimerReleasesReattachesAndRespectsInFlightPausedAndClose(t *testing.T) {
	m, err := New(Options{StateDirectory: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	m.cuaOverlayIdleTimeout = 40 * time.Millisecond

	var cancelled atomic.Bool
	id := mcpproxy.OperationIdentity{OperationID: "op-idle-1", ExecutionLeaseID: "lease-idle-1"}
	op := &operation{
		manager:   m,
		identity:  id,
		pauseGate: newPauseGate(time.Minute),
		cancel:    func() { cancelled.Store(true) },
	}
	m.mu.Lock()
	m.operations[op] = true
	m.mu.Unlock()

	timerState := func() (*time.Timer, uint64) {
		op.cuaOverlayMu.Lock()
		defer op.cuaOverlayMu.Unlock()
		return op.cuaIdleTimer, op.cuaIdleGen
	}

	// 1. In-flight CUA call suppresses arming the idle timer AND blocks delayed
	// background_waiting release until endCuaOverlayCall.
	op.beginCuaOverlayCall()
	op.trackCuaOverlayWindow(nil, "", 101, "com.apple.Notes", "Notes", 10)
	if timer, gen := timerState(); timer != nil {
		t.Fatal("idle timer unexpectedly armed while CUA call is in flight")
	} else {
		// Even a stale idle callback or delayed background_waiting release is a no-op mid-call.
		op.onCuaOverlayIdle(gen)
		m.ReleaseOperationComputerUse(id)
	}
	if apps := m.ActiveComputerUseApps(); len(apps) != 1 {
		t.Fatalf("overlay released while CUA call was in flight: %+v", apps)
	}
	op.endCuaOverlayCall()
	if timer, _ := timerState(); timer == nil {
		t.Fatal("expected idle timer to arm once CUA call finished")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(m.ActiveComputerUseApps()) > 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if apps := m.ActiveComputerUseApps(); len(apps) != 0 {
		t.Fatalf("overlay did not auto-release after idle timeout: %+v", apps)
	}
	if cancelled.Load() {
		t.Fatal("idle timeout must not cancel the operation")
	}

	// 2. Subsequent CUA activity re-attaches; user pause disarms the timer and
	// blocks idle_timeout without unpausing, then unpause re-arms and releases.
	op.trackCuaOverlayWindow(nil, "", 101, "com.apple.Notes", "Notes", 11)
	_, genBeforePause := timerState()
	m.handleWindowSharePauseToggled(true)
	if timer, genWhilePaused := timerState(); timer != nil {
		t.Fatal("idle timer remained armed while user-paused")
	} else {
		op.onCuaOverlayIdle(genBeforePause)
		op.onCuaOverlayIdle(genWhilePaused)
	}
	if !op.pauseGate.IsPaused() {
		t.Fatal("idle_timeout unexpectedly cleared user pause state")
	}
	if apps := m.ActiveComputerUseApps(); len(apps) != 1 {
		t.Fatalf("overlay released while user-paused: %+v", apps)
	}
	m.handleWindowSharePauseToggled(false)
	if timer, _ := timerState(); timer == nil {
		t.Fatal("expected idle timer to re-arm after unpausing")
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(m.ActiveComputerUseApps()) > 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if apps := m.ActiveComputerUseApps(); len(apps) != 0 {
		t.Fatalf("overlay did not auto-release after unpausing: %+v", apps)
	}

	// 3. Closing the Operation stops any armed idle timer and prevents re-arming.
	op.trackCuaOverlayWindow(nil, "", 101, "com.apple.Notes", "Notes", 12)
	op.close()
	if timer, _ := timerState(); timer != nil {
		t.Fatal("op.close() leaked cuaIdleTimer")
	}
	op.trackCuaOverlayWindow(nil, "", 101, "com.apple.Notes", "Notes", 13)
	op.scheduleCuaOverlayIdleTimer()
	if timer, _ := timerState(); timer != nil {
		t.Fatal("closed operation re-armed cuaIdleTimer")
	}
}
