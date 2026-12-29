//go:build windows

package localtools

import (
	"context"
	"errors"
	"image"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	gdi32                  = windows.NewLazySystemDLL("gdi32.dll")
	procPrintWindow        = user32.NewProc("PrintWindow")
	procGetDC              = user32.NewProc("GetDC")
	procReleaseDC          = user32.NewProc("ReleaseDC")
	procCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC           = gdi32.NewProc("DeleteDC")
	procCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	procSelectObject       = gdi32.NewProc("SelectObject")
	procDeleteObject       = gdi32.NewProc("DeleteObject")
	procGdiFlush           = gdi32.NewProc("GdiFlush")

	windowsDesktopReady        = desktopReady
	windowsProcessCreateTimeFn = windowsProcessCreateTimeOS
	windowsCheckWindowOwner    = windowsVerifyWindowOwnerOS
	windowsCaptureRGBA         = captureWin32WindowRGBA
)

const (
	pwRenderFullContent = 0x00000002
	dibRGBColors        = 0
	biRGB               = 0
)

type win32BitmapInfoHeader struct {
	biSize          uint32
	biWidth         int32
	biHeight        int32
	biPlanes        uint16
	biBitCount      uint16
	biCompression   uint32
	biSizeImage     uint32
	biXPelsPerMeter int32
	biYPelsPerMeter int32
	biClrUsed       uint32
	biClrImportant  uint32
}

type windowShareStoppedEvent struct {
	TaskID        string
	WindowID      uint32
	PID           int
	BundleID      string
	StoppedByUser bool
}

// windowShareWatcher captures live JPEG frames of Windows desktop application
// windows in the background via Win32 PrintWindow(PW_RENDERFULLCONTENT) without
// stealing focus or modifying window Z-order.
type windowShareWatcher struct {
	mu         sync.Mutex
	closed     bool
	captureSem chan struct{}
}

func newWindowShareWatcher(string, func(windowShareStoppedEvent)) *windowShareWatcher {
	return &windowShareWatcher{
		captureSem: make(chan struct{}, 2),
	}
}

func (*windowShareWatcher) setPiPEnabled(bool)           {}
func (*windowShareWatcher) setOnPauseToggled(func(bool)) {}
func (*windowShareWatcher) setPaused(bool)               {}
func (*windowShareWatcher) helperPID() int               { return 0 }
func (*windowShareWatcher) sendActivity(uint32, string, float64, float64, float64, float64, bool) {
}
func (*windowShareWatcher) sendActivityForTask(string, uint32, string, float64, float64, float64, float64, bool) {
}
func (*windowShareWatcher) watchWindow(uint32, int, string, string)                {}
func (*windowShareWatcher) watchWindowForTask(string, uint32, int, string, string) {}
func (*windowShareWatcher) stopWindow(uint32)                                      {}
func (*windowShareWatcher) stopTask(string)                                        {}
func (*windowShareWatcher) stopApp(string, int)                                    {}
func (*windowShareWatcher) stopAll()                                               {}

func (w *windowShareWatcher) close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
}

func (w *windowShareWatcher) canCaptureFrame() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.closed
}

func (w *windowShareWatcher) captureFrame(ctx context.Context, windowID uint32, pid int, _ string, maxWidth, quality int) ([]byte, int, int, error) {
	if w == nil || windowID == 0 || pid <= 0 {
		return nil, 0, 0, errors.New("window capture target is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, 0, err
	}
	w.mu.Lock()
	closed := w.closed
	sem := w.captureSem
	w.mu.Unlock()
	if closed {
		return nil, 0, 0, errors.New("window capture watcher is closed")
	}
	if err := windowsDesktopReady(); err != nil {
		return nil, 0, 0, err
	}
	if sem != nil {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return nil, 0, 0, ctx.Err()
		}
	}
	// Recheck readiness after acquiring the queue slot in case Windows locked
	// while this request waited behind active captures.
	if err := windowsDesktopReady(); err != nil {
		if sem != nil {
			<-sem
		}
		return nil, 0, 0, err
	}

	type captureOutcome struct {
		img *image.RGBA
		err error
	}
	done := make(chan captureOutcome, 1)
	go func() {
		defer func() {
			if sem != nil {
				<-sem
			}
		}()
		img, err := windowsCaptureRGBA(uintptr(windowID), pid)
		done <- captureOutcome{img: img, err: err}
	}()

	select {
	case <-ctx.Done():
		return nil, 0, 0, ctx.Err()
	case out := <-done:
		if out.err != nil {
			return nil, 0, 0, out.err
		}
		// Recheck readiness before releasing pixels in case Windows locked
		// while PrintWindow was in progress.
		if err := windowsDesktopReady(); err != nil {
			return nil, 0, 0, err
		}
		return encodeLiveViewportImage(out.img, maxWidth, quality)
	}
}

func windowsProcessCreateTimeOS(pid uint32) (uint64, bool) {
	if pid == 0 {
		return 0, false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil || handle == 0 {
		return 0, false
	}
	defer windows.CloseHandle(handle)
	var creation, exit, kernel, user windows.Filetime
	if windows.GetProcessTimes(handle, &creation, &exit, &kernel, &user) != nil {
		return 0, false
	}
	return uint64(creation.HighDateTime)<<32 | uint64(creation.LowDateTime), true
}

func windowsVerifyWindowOwnerOS(hwnd uintptr, expectedPID int) (windowsWindowOwnerToken, error) {
	if hwnd == 0 || expectedPID <= 0 {
		return windowsWindowOwnerToken{}, errors.New("window capture requires a valid handle and process id")
	}
	valid, _, _ := procIsWindow.Call(hwnd)
	var ownerPID uint32
	if valid != 0 {
		procGetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&ownerPID)))
	}
	return verifyWindowsWindowOwner(hwnd, expectedPID, valid != 0, ownerPID, windowsInspectWindow, windowsProcessCreateTimeFn)
}

func captureWin32WindowRGBA(hwnd uintptr, expectedPID int) (*image.RGBA, error) {
	// Pin this goroutine to one OS thread for the full lifetime of GetDC ->
	// ReleaseDC so Win32 ReleaseDC always executes on the acquiring thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	ownerBefore, err := windowsCheckWindowOwner(hwnd, expectedPID)
	if err != nil {
		return nil, err
	}
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		return nil, errors.New("target window is minimized")
	}
	rect, ok := win32GetWindowRect(hwnd)
	if !ok {
		return nil, errors.New("failed to query window bounds")
	}
	width := int(rect.right - rect.left)
	height := int(rect.bottom - rect.top)
	if width <= 0 || height <= 0 || width > maxWindowCaptureDim || height > maxWindowCaptureDim {
		return nil, errors.New("invalid target window bounds")
	}

	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return nil, errors.New("failed to acquire screen device context")
	}
	defer procReleaseDC.Call(0, screenDC)

	memDC, _, _ := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return nil, errors.New("failed to create compatible device context")
	}
	defer procDeleteDC.Call(memDC)

	bmi := win32BitmapInfoHeader{
		biSize:        uint32(unsafe.Sizeof(win32BitmapInfoHeader{})),
		biWidth:       int32(width),
		biHeight:      -int32(height),
		biPlanes:      1,
		biBitCount:    32,
		biCompression: biRGB,
	}
	var bitsPtr unsafe.Pointer
	hBitmap, _, _ := procCreateDIBSection.Call(
		memDC,
		uintptr(unsafe.Pointer(&bmi)),
		dibRGBColors,
		uintptr(unsafe.Pointer(&bitsPtr)),
		0,
		0,
	)
	if hBitmap == 0 || bitsPtr == nil {
		return nil, errors.New("failed to allocate capture bitmap")
	}
	defer procDeleteObject.Call(hBitmap)

	prevObj, _, _ := procSelectObject.Call(memDC, hBitmap)
	if prevObj == 0 {
		return nil, errors.New("failed to select capture bitmap")
	}
	defer procSelectObject.Call(memDC, prevObj)

	printed, _, _ := procPrintWindow.Call(hwnd, memDC, pwRenderFullContent)
	if printed == 0 {
		printed, _, _ = procPrintWindow.Call(hwnd, memDC, 0)
	}
	if printed == 0 {
		return nil, errors.New("PrintWindow capture failed")
	}
	procGdiFlush.Call()

	// Re-verify handle ownership after PrintWindow so a closed handle or UWP
	// hosted process reused during capture can never leak unrelated pixels.
	ownerAfter, err := windowsCheckWindowOwner(hwnd, expectedPID)
	if err != nil {
		return nil, err
	}
	if ownerAfter != ownerBefore {
		return nil, errors.New("target window owner changed during capture")
	}

	raw := unsafe.Slice((*byte)(bitsPtr), width*height*4)
	return bgraBufferToRGBA(raw, width, height)
}
