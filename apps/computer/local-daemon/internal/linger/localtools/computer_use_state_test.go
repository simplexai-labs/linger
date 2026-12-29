package localtools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"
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

func TestStopAllComputerUseCancelsDesktopBeforeWindowRegistration(t *testing.T) {
	prevHost := linuxHost
	linuxHost = func() bool { return false }
	t.Cleanup(func() { linuxHost = prevHost })
	desktopCtx, cancelDesktop := context.WithCancel(t.Context())
	defer cancelDesktop()
	browserCtx, cancelBrowser := context.WithCancel(t.Context())
	defer cancelBrowser()
	m := &Manager{}
	desktop := &operation{manager: m, ctx: desktopCtx, cancel: cancelDesktop}
	browser := &operation{manager: m, ctx: browserCtx, cancel: cancelBrowser}
	m.operations = map[*operation]bool{desktop: true, browser: true}
	started := make(chan struct{})
	m.openCuaSession = func(ctx context.Context, _ *operation) (*cuaSession, []tool, error) {
		close(started)
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	done := make(chan error, 1)
	go func() {
		_, err := desktop.computerCall(desktopCtx, "press_key", nil)
		done <- err
	}()
	<-started
	stopped := make(chan struct{})
	go func() {
		m.StopAllComputerUse()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("stop waited for a driver that was waiting for cancellation")
	}
	if desktopCtx.Err() == nil || browserCtx.Err() != nil {
		t.Fatalf("desktop = %v, unrelated operation = %v", desktopCtx.Err(), browserCtx.Err())
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("desktop input after stop = %v", err)
	}
	m.recordComputerUseWindow(desktop, 101, "com.apple.Notes", "Notes", 10)
	if apps := m.ActiveComputerUseApps(); len(apps) != 0 {
		t.Fatalf("late window callback revived stopped desktop operation: %+v", apps)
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
