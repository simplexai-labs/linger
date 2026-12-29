//go:build windows

package localtools

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procCreateWindowExW  = user32.NewProc("CreateWindowExW")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procUpdateWindow     = user32.NewProc("UpdateWindow")
	procGetMessageW      = user32.NewProc("GetMessageW")
	procTranslateMessage = user32.NewProc("TranslateMessage")
	procDispatchMessageW = user32.NewProc("DispatchMessageW")
	procPostMessageWTest = user32.NewProc("PostMessageW")
)

type win32Msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	ptX     int32
	ptY     int32
	private uint32
}

// createTestStaticWindow creates a real Win32 STATIC top-level window on a
// dedicated message-pumping OS thread so PrintWindow (which dispatches WM_PRINT
// synchronously to the owning thread) always gets a responsive message loop.
func createTestStaticWindow(t *testing.T, width, height int) uintptr {
	t.Helper()
	className, err := windows.UTF16PtrFromString("STATIC")
	if err != nil {
		t.Fatal(err)
	}
	title, err := windows.UTF16PtrFromString("LingerViewportTest")
	if err != nil {
		t.Fatal(err)
	}

	type windowReady struct {
		hwnd uintptr
		err  error
	}
	ready := make(chan windowReady, 1)
	exited := make(chan struct{})
	const (
		wsExNoActivate = 0x08000000
		wsPopup        = 0x80000000
		wsVisible      = 0x10000000
		wmApp          = 0x8000
	)

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(exited)

		hwnd, _, callErr := procCreateWindowExW.Call(
			wsExNoActivate,
			uintptr(unsafe.Pointer(className)),
			uintptr(unsafe.Pointer(title)),
			wsPopup|wsVisible,
			0, 0, uintptr(width), uintptr(height),
			0, 0, 0, 0,
		)
		if hwnd == 0 {
			ready <- windowReady{err: callErr}
			return
		}
		procUpdateWindow.Call(hwnd)
		ready <- windowReady{hwnd: hwnd}

		var msg win32Msg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			if msg.message == wmApp {
				procDestroyWindow.Call(hwnd)
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}()

	res := <-ready
	if res.hwnd == 0 {
		t.Skipf("CreateWindowExW unavailable in this Windows test environment: %v", res.err)
	}
	t.Cleanup(func() {
		procPostMessageWTest.Call(res.hwnd, wmApp, 0, 0)
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
		}
	})
	return res.hwnd
}

func TestWindowsWindowShareLifecycleAndGuards(t *testing.T) {
	w := newWindowShareWatcher("", nil)
	if w == nil {
		t.Fatal("expected non-nil Windows windowShareWatcher")
	}
	if !w.canCaptureFrame() {
		t.Fatal("expected Windows windowShareWatcher.canCaptureFrame() == true")
	}

	prevReady := windowsDesktopReady
	t.Cleanup(func() { windowsDesktopReady = prevReady })

	// Lock-screen / secure-desktop guard must fail closed.
	windowsDesktopReady = func() error { return errDesktopLocked }
	if _, _, _, err := w.captureFrame(t.Context(), 12345, os.Getpid(), "", 640, 70); !errors.Is(err, errDesktopLocked) {
		t.Fatalf("expected errDesktopLocked when desktop locked, got %v", err)
	}

	windowsDesktopReady = func() error { return nil }
	// Zero window handle, zero PID, and nonexistent handle must fail cleanly.
	if _, _, _, err := w.captureFrame(t.Context(), 0, os.Getpid(), "", 640, 70); err == nil {
		t.Fatal("expected error for zero window handle")
	}
	if _, _, _, err := w.captureFrame(t.Context(), 12345, 0, "", 640, 70); err == nil {
		t.Fatal("expected error for missing tracked PID")
	}
	if _, _, _, err := w.captureFrame(t.Context(), 0x7fffffff, os.Getpid(), "", 640, 70); err == nil {
		t.Fatal("expected error for nonexistent window handle")
	}

	// Cancelled context must fail before capture.
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, _, err := w.captureFrame(cancelled, 12345, os.Getpid(), "", 640, 70); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Closing the watcher disables capture.
	w.close()
	if w.canCaptureFrame() {
		t.Fatal("expected canCaptureFrame() == false after close")
	}
	if _, _, _, err := w.captureFrame(t.Context(), 12345, os.Getpid(), "", 640, 70); err == nil {
		t.Fatal("expected error after close")
	}
}

func TestWindowsWindowShareRealPrintWindowCaptureAndPIDBinding(t *testing.T) {
	prevReady := windowsDesktopReady
	prevCheck := windowsCheckWindowOwner
	prevCreateTime := windowsProcessCreateTimeFn
	prevInspect := windowsInspectWindow
	windowsDesktopReady = func() error { return nil }
	t.Cleanup(func() {
		windowsDesktopReady = prevReady
		windowsCheckWindowOwner = prevCheck
		windowsProcessCreateTimeFn = prevCreateTime
		windowsInspectWindow = prevInspect
	})

	hwnd := createTestStaticWindow(t, 120, 80)
	w := newWindowShareWatcher("", nil)
	t.Cleanup(w.close)

	// Mismatched PID must fail closed even on an existing valid HWND.
	wrongPID := os.Getpid() + 999999
	if _, _, _, err := w.captureFrame(t.Context(), uint32(hwnd), wrongPID, "", 640, 75); err == nil {
		t.Fatal("expected captureFrame to reject mismatched PID")
	}

	// Matching PID succeeds and produces a valid 120x80 JPEG.
	raw, width, height, err := w.captureFrame(t.Context(), uint32(hwnd), os.Getpid(), "", 640, 75)
	if err != nil {
		t.Fatalf("captureFrame on real Win32 STATIC window failed: %v", err)
	}
	if width != 120 || height != 80 {
		t.Fatalf("capture dimensions = %dx%d, want 120x80", width, height)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width != 120 || cfg.Height != 80 {
		t.Fatalf("decoded JPEG = (%+v, %v), want 120x80 valid JPEG", cfg, err)
	}

	// Unreadable process creation time must fail closed (never accept capture).
	windowsProcessCreateTimeFn = func(uint32) (uint64, bool) { return 0, false }
	if _, _, _, err := w.captureFrame(t.Context(), uint32(hwnd), os.Getpid(), "", 640, 75); err == nil {
		t.Fatal("expected captureFrame to fail closed when process creation time cannot be read")
	}
	windowsProcessCreateTimeFn = prevCreateTime

	// Simulated HWND reuse during PrintWindow (owner creation time changes
	// between pre-capture and post-capture verification) must discard pixels.
	var checks atomic.Int32
	windowsCheckWindowOwner = func(h uintptr, expectedPID int) (windowsWindowOwnerToken, error) {
		n := checks.Add(1)
		if n == 1 {
			return windowsWindowOwnerToken{ownerPID: uint32(expectedPID), ownerCreateTime: 100}, nil
		}
		return windowsWindowOwnerToken{ownerPID: uint32(expectedPID), ownerCreateTime: 200}, nil
	}
	if _, _, _, err := w.captureFrame(t.Context(), uint32(hwnd), os.Getpid(), "", 640, 75); err == nil {
		t.Fatal("expected captureFrame to reject reused HWND whose owner creation time changed mid-capture")
	}

	// Simulated UWP hosted PID reuse under the same ApplicationFrameHost HWND
	// must also be rejected between pre-capture and post-capture checks.
	windowsCheckWindowOwner = windowsVerifyWindowOwnerOS
	const fakeHostedPID = 777777
	windowsInspectWindow = func(pid, windowID int64) windowsWindowIdentity {
		return windowsWindowIdentity{
			Exists:    true,
			PID:       int64(os.Getpid()),
			HostedPID: fakeHostedPID,
		}
	}
	var hostedReads atomic.Int32
	windowsProcessCreateTimeFn = func(pid uint32) (uint64, bool) {
		if pid == fakeHostedPID {
			if hostedReads.Add(1) == 1 {
				return 500, true
			}
			return 900, true
		}
		return 100, true
	}
	if _, _, _, err := w.captureFrame(t.Context(), uint32(hwnd), fakeHostedPID, "", 640, 75); err == nil {
		t.Fatal("expected captureFrame to reject UWP hosted PID whose creation time changed mid-capture")
	}
}

func TestWindowsWindowShareDesktopLockTransitions(t *testing.T) {
	prevReady := windowsDesktopReady
	prevCapture := windowsCaptureRGBA
	t.Cleanup(func() {
		windowsDesktopReady = prevReady
		windowsCaptureRGBA = prevCapture
	})

	testImg := image.NewRGBA(image.Rect(0, 0, 32, 24))
	testImg.SetRGBA(0, 0, color.RGBA{R: 12, G: 34, B: 56, A: 255})

	t.Run("lock while queued behind active captures skips PrintWindow", func(t *testing.T) {
		var locked atomic.Bool
		var readyChecks atomic.Int32
		firstCheckDone := make(chan struct{})
		var signalOnce sync.Once
		windowsDesktopReady = func() error {
			n := readyChecks.Add(1)
			if n == 1 {
				signalOnce.Do(func() { close(firstCheckDone) })
			}
			if locked.Load() {
				return errDesktopLocked
			}
			return nil
		}
		var captureCalls atomic.Int32
		windowsCaptureRGBA = func(uintptr, int) (*image.RGBA, error) {
			captureCalls.Add(1)
			return testImg, nil
		}

		w := newWindowShareWatcher("", nil)
		t.Cleanup(w.close)
		// Occupy both semaphore slots so the request must queue after its first
		// readiness check succeeds.
		w.captureSem <- struct{}{}
		w.captureSem <- struct{}{}

		errCh := make(chan error, 1)
		go func() {
			_, _, _, err := w.captureFrame(t.Context(), 101, 42, "", 640, 70)
			errCh <- err
		}()

		// Deterministically wait for the initial readiness check to complete
		// before locking the desktop and releasing the semaphore.
		select {
		case <-firstCheckDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for initial desktopReady check")
		}
		locked.Store(true)
		<-w.captureSem
		<-w.captureSem

		select {
		case err := <-errCh:
			if !errors.Is(err, errDesktopLocked) {
				t.Fatalf("queued capture after lock = %v, want errDesktopLocked", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for queued capture")
		}
		if got := readyChecks.Load(); got != 2 {
			t.Fatalf("windowsDesktopReady called %d times, want 2 (pre-queue + post-slot)", got)
		}
		if got := captureCalls.Load(); got != 0 {
			t.Fatalf("windowsCaptureRGBA called %d times after lock while queued, want 0", got)
		}
	})

	t.Run("lock during in-flight PrintWindow discards captured pixels", func(t *testing.T) {
		var locked atomic.Bool
		windowsDesktopReady = func() error {
			if locked.Load() {
				return errDesktopLocked
			}
			return nil
		}
		windowsCaptureRGBA = func(uintptr, int) (*image.RGBA, error) {
			// User locks Windows while PrintWindow is executing.
			locked.Store(true)
			return testImg, nil
		}

		w := newWindowShareWatcher("", nil)
		t.Cleanup(w.close)
		raw, _, _, err := w.captureFrame(t.Context(), 102, 42, "", 640, 70)
		if !errors.Is(err, errDesktopLocked) || len(raw) != 0 {
			t.Fatalf("in-flight lock capture = (%d bytes, %v), want (0 bytes, errDesktopLocked)", len(raw), err)
		}
	})
}
