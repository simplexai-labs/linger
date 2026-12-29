//go:build windows

package localtools

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procSendInput          = user32.NewProc("SendInput")
	procGetSystemMetrics   = user32.NewProc("GetSystemMetrics")
	procWindowFromPoint    = user32.NewProc("WindowFromPoint")
	procGetAncestor        = user32.NewProc("GetAncestor")
	procGetGUIThreadInfo   = user32.NewProc("GetGUIThreadInfo")
	procGetLastInputInfo   = user32.NewProc("GetLastInputInfo")
	procBringWindowToTop   = user32.NewProc("BringWindowToTop")
	procSetForegroundWin   = user32.NewProc("SetForegroundWindow")
	procSetActiveWindow    = user32.NewProc("SetActiveWindow")
	procAttachThreadInput  = user32.NewProc("AttachThreadInput")
	procAllowSetForeground = user32.NewProc("AllowSetForegroundWindow")
	procPeekMessageW       = user32.NewProc("PeekMessageW")
	procGetWindowLongW     = user32.NewProc("GetWindowLongW")
	procGetTickCount       = kernel32.NewProc("GetTickCount")
)

const (
	win32InputMouseType    = 0
	win32InputKeyboardType = 1

	win32MouseEventMove        = 0x0001
	win32MouseEventLeftDown    = 0x0002
	win32MouseEventLeftUp      = 0x0004
	win32MouseEventWheel       = 0x0800
	win32MouseEventHWheel      = 0x01000
	win32MouseEventVirtualDesk = 0x4000
	win32MouseEventAbsolute    = 0x8000

	win32KeyEventKeyUp   = 0x0002
	win32KeyEventUnicode = 0x0004

	win32VKBack     = 0x08
	win32VKReturn   = 0x0D
	win32VKMenu     = 0x12
	win32VKEscape   = 0x1B
	win32VKMenuMask = 0xE8

	win32SMXVirtualScreen  = 76
	win32SMYVirtualScreen  = 77
	win32SMCXVirtualScreen = 78
	win32SMCYVirtualScreen = 79

	win32GARoot        = 2
	win32SWRestore     = 9
	win32PMNoRemove    = 0x0000
	win32GWLExStyle    = ^uintptr(19) // GWL_EXSTYLE (-20)
	win32WSExTopmost   = 0x00000008
	win32HWNDTopmost   = ^uintptr(0) // HWND_TOPMOST (-1)
	win32HWNDNoTopmost = ^uintptr(1) // HWND_NOTOPMOST (-2)
	win32SWPShowWindow = 0x0040
)

type win32MouseInput struct {
	dx        int32
	dy        int32
	mouseData uint32
	dwFlags   uint32
	time      uint32
	extraInfo uintptr
}

type win32KeyboardInput struct {
	vk        uint16
	scan      uint16
	dwFlags   uint32
	time      uint32
	extraInfo uintptr
	_         [8]byte
}

type win32InputMouse struct {
	inputType uint32
	mi        win32MouseInput
}

type win32InputKeyboard struct {
	inputType uint32
	ki        win32KeyboardInput
}

type win32LastInputInfo struct {
	cbSize uint32
	dwTime uint32
}

type win32GUIThreadInfo struct {
	cbSize        uint32
	flags         uint32
	hwndActive    uintptr
	hwndFocus     uintptr
	hwndCapture   uintptr
	hwndMenuOwner uintptr
	hwndMoveSize  uintptr
	hwndCaret     uintptr
	rcCaret       win32Rect
}

type win32PeekMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	ptX     int32
	ptY     int32
	private uint32
}

func desktopWindowTakeoverSupported() bool { return true }

func win32CurrentTickCount() uint32 {
	ret, _, _ := procGetTickCount.Call()
	return uint32(ret)
}

func (m *Manager) recordWindowsCuaSyntheticInput() {
	if m == nil {
		return
	}
	m.recordSyntheticWindowsInput(time.Now(), win32CurrentTickCount())
}

func (m *Manager) isDesktopBusyForTakeover(ctx context.Context) bool {
	if m != nil && m.desktopBusyFn != nil {
		return m.desktopBusyFn(ctx)
	}
	var info win32LastInputInfo
	info.cbSize = uint32(unsafe.Sizeof(info))
	ok, _, _ := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		return false
	}
	nowTick := win32CurrentTickCount()
	lastWall, lastTick := m.lastSyntheticWindowsInput()
	return windowsDesktopBusyFromTicks(time.Now(), nowTick, info.dwTime, lastWall, lastTick)
}

func (m *Manager) newDesktopWindowBackend() desktopWindowBackend {
	if m != nil && m.desktopTakeoverBackendFn != nil {
		return m.desktopTakeoverBackendFn()
	}
	return &windowsDesktopWindowBackend{manager: m}
}

type windowsDesktopWindowBackend struct {
	manager *Manager
}

func (b *windowsDesktopWindowBackend) checkDesktopBusy(ctx context.Context) bool {
	return b.manager.isDesktopBusyForTakeover(ctx)
}

func win32ProcessElevated(pid uint32) (elevated bool, known bool) {
	if pid == 0 {
		return false, false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil || handle == 0 {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return true, true
		}
		return false, false
	}
	defer windows.CloseHandle(handle)
	var token windows.Token
	if err := windows.OpenProcessToken(handle, windows.TOKEN_QUERY, &token); err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return true, true
		}
		return false, false
	}
	defer token.Close()
	var elev uint32
	var outLen uint32
	err = windows.GetTokenInformation(token, windows.TokenElevation, (*byte)(unsafe.Pointer(&elev)), uint32(unsafe.Sizeof(elev)), &outLen)
	if err != nil {
		return false, false
	}
	return elev != 0, true
}

func win32TargetBlockedByUIPI(ownerToken windowsWindowOwnerToken) bool {
	selfElevated, selfKnown := win32ProcessElevated(windows.GetCurrentProcessId())
	if selfKnown && selfElevated {
		return false
	}
	checkPID := func(pid uint32) bool {
		if pid == 0 {
			return false
		}
		elev, known := win32ProcessElevated(pid)
		return known && elev
	}
	return checkPID(ownerToken.ownerPID) || checkPID(ownerToken.hostedPID)
}

func win32WindowMatchesTarget(candidateHwnd, targetHwnd uintptr, expectedPID int, ownerToken windowsWindowOwnerToken, info windowsWindowIdentity) bool {
	if candidateHwnd == 0 || targetHwnd == 0 {
		return false
	}
	if candidateHwnd == targetHwnd {
		return true
	}
	if info.HostedWindowID > 0 && candidateHwnd == uintptr(info.HostedWindowID) {
		return true
	}
	// Accept owned popup dialogs whose owner chain terminates at targetHwnd,
	// without accepting unrelated sibling top-level windows of the same PID.
	cur := candidateHwnd
	for range 8 {
		owner, _, _ := procGetWindow.Call(cur, gwOwner)
		if owner == 0 {
			break
		}
		if owner == targetHwnd || (info.HostedWindowID > 0 && owner == uintptr(info.HostedWindowID)) {
			var candPID uint32
			procGetWindowThreadProcessID.Call(candidateHwnd, uintptr(unsafe.Pointer(&candPID)))
			if int(candPID) == expectedPID || (ownerToken.hostedPID != 0 && candPID == ownerToken.hostedPID) || candPID == ownerToken.ownerPID {
				return true
			}
			break
		}
		cur = owner
	}
	return false
}

func win32ProbeEditableFocus(fgHwnd uintptr, pid int, windowID uint32) (bool, string) {
	if fgHwnd == 0 {
		return false, ""
	}
	var fgPID uint32
	threadID, _, _ := procGetWindowThreadProcessID.Call(fgHwnd, uintptr(unsafe.Pointer(&fgPID)))
	if threadID == 0 {
		return false, ""
	}
	var gti win32GUIThreadInfo
	gti.cbSize = uint32(unsafe.Sizeof(gti))
	ok, _, _ := procGetGUIThreadInfo.Call(threadID, uintptr(unsafe.Pointer(&gti)))
	if ok == 0 {
		return false, ""
	}
	focusHwnd := gti.hwndFocus
	if focusHwnd == 0 {
		focusHwnd = gti.hwndCaret
	}
	if focusHwnd == 0 {
		return false, ""
	}
	cls := strings.ToLower(win32ClassName(focusHwnd))
	editable := gti.hwndCaret != 0 ||
		cls == "edit" ||
		strings.Contains(cls, "richedit") ||
		cls == "scintilla" ||
		cls == "textbox"
	if !editable {
		return false, ""
	}
	return true, fmt.Sprintf("%d:%d:%x:%s", pid, windowID, focusHwnd, cls)
}

func (b *windowsDesktopWindowBackend) probeLockedThread(pid int, windowID uint32) (desktopWindowProbe, windowsWindowOwnerToken, windowsWindowIdentity, error) {
	if err := windowsDesktopReady(); err != nil {
		return desktopWindowProbe{DesktopLocked: true}, windowsWindowOwnerToken{}, windowsWindowIdentity{}, nil
	}
	hwnd := uintptr(windowID)
	ownerToken, err := windowsCheckWindowOwner(hwnd, pid)
	if err != nil {
		return desktopWindowProbe{Exists: false}, windowsWindowOwnerToken{}, windowsWindowIdentity{}, nil
	}
	info := windowsInspectWindow(int64(pid), int64(windowID))
	if !info.Exists {
		return desktopWindowProbe{Exists: false}, ownerToken, info, nil
	}
	elevated := win32TargetBlockedByUIPI(ownerToken)
	onScreen := info.Visible && !info.Minimized
	var bounds desktopWindowBounds
	if onScreen {
		if rect, ok := win32GetWindowRect(hwnd); ok {
			w := float64(rect.right - rect.left)
			h := float64(rect.bottom - rect.top)
			if w >= 1 && h >= 1 {
				bounds = desktopWindowBounds{
					X:      float64(rect.left),
					Y:      float64(rect.top),
					Width:  w,
					Height: h,
				}
			}
		}
	}
	fgHwnd, _, _ := procGetForegroundWindow.Call()
	frontAllowed := onScreen && bounds.valid() && win32WindowMatchesTarget(fgHwnd, hwnd, pid, ownerToken, info)
	var editable bool
	var focusID string
	if frontAllowed && !elevated {
		editable, focusID = win32ProbeEditableFocus(fgHwnd, pid, windowID)
	}
	return desktopWindowProbe{
		Exists:           true,
		OnScreen:         onScreen,
		Bounds:           bounds,
		FrontAllowed:     frontAllowed,
		Elevated:         elevated,
		FocusEditable:    editable,
		FocusFingerprint: focusID,
	}, ownerToken, info, nil
}

func (b *windowsDesktopWindowBackend) probe(ctx context.Context, pid int, windowID uint32) (desktopWindowProbe, error) {
	if err := ctx.Err(); err != nil {
		return desktopWindowProbe{}, err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	restoreDPI, err := enterWindowsCaptureDPIAwareness()
	if err != nil {
		return desktopWindowProbe{}, newTakeoverConflictErr("FRAME_STALE", "Failed to establish per-monitor DPI awareness")
	}
	defer restoreDPI()
	p, _, _, err := b.probeLockedThread(pid, windowID)
	return p, err
}

func (b *windowsDesktopWindowBackend) bringToFront(ctx context.Context, pid int, windowID uint32) (desktopWindowProbe, error) {
	if err := ctx.Err(); err != nil {
		return desktopWindowProbe{}, newTakeoverConflictErr("WINDOW_NOT_FRONT", "Target window activation was canceled")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	restoreDPI, err := enterWindowsCaptureDPIAwareness()
	if err != nil {
		return desktopWindowProbe{}, newTakeoverConflictErr("WINDOW_NOT_FRONT", "Failed to establish per-monitor DPI awareness")
	}
	defer restoreDPI()

	p0, ownerToken, info, err := b.probeLockedThread(pid, windowID)
	if err != nil || p0.DesktopLocked || !p0.Exists || p0.Elevated || p0.FrontAllowed {
		return p0, err
	}

	hwnd := uintptr(windowID)
	targetPID := ownerToken.ownerPID
	if targetPID == 0 && pid > 0 {
		targetPID = uint32(pid)
	}
	firstProbe := true
	return runWindowsBringToFront(ctx, windowsBringToFrontOps{
		targetHwnd: hwnd,
		hostedHwnd: uintptr(info.HostedWindowID),
		targetPID:  targetPID,
		hostedPID:  ownerToken.hostedPID,
		probe: func() (desktopWindowProbe, error) {
			if firstProbe {
				firstProbe = false
				return p0, nil
			}
			p, _, _, probeErr := b.probeLockedThread(pid, windowID)
			return p, probeErr
		},
		isIconic: func() bool {
			iconic, _, _ := procIsIconic.Call(hwnd)
			return iconic != 0
		},
		restoreMinimized: func() {
			procShowWindowAsync.Call(hwnd, win32SWRestore)
		},
		ensureQueue: func() {
			var msg win32PeekMsg
			procPeekMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, win32PMNoRemove)
		},
		currentThreadID: func() uint32 {
			return windows.GetCurrentThreadId()
		},
		foregroundWindow: func() uintptr {
			fg, _, _ := procGetForegroundWindow.Call()
			return fg
		},
		windowThreadID: func(h uintptr) uint32 {
			if h == 0 {
				return 0
			}
			var unusedPID uint32
			tid, _, _ := procGetWindowThreadProcessID.Call(h, uintptr(unsafe.Pointer(&unusedPID)))
			return uint32(tid)
		},
		attachThreadInput: func(attach, attachTo uint32, enable bool) bool {
			var flag uintptr
			if enable {
				flag = 1
			}
			ok, _, _ := procAttachThreadInput.Call(uintptr(attach), uintptr(attachTo), flag)
			return ok != 0
		},
		allowSetForeground: func(allowPID uint32) {
			procAllowSetForeground.Call(uintptr(allowPID))
		},
		bringWindowToTop: func(h uintptr) {
			procBringWindowToTop.Call(h)
		},
		setForegroundWindow: func(h uintptr) {
			procSetForegroundWin.Call(h)
		},
		setActiveWindow: func(h uintptr) {
			procSetActiveWindow.Call(h)
		},
		isTopmost: func(h uintptr) bool {
			style, _, _ := procGetWindowLongW.Call(h, win32GWLExStyle)
			return (style & win32WSExTopmost) != 0
		},
		setTopmost: func(h uintptr, topmost bool) {
			if topmost {
				procSetWindowPos.Call(h, win32HWNDTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|win32SWPShowWindow)
				return
			}
			procSetWindowPos.Call(h, win32HWNDNoTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
		},
		sendMenuUnlockPress: func() int {
			return sendWin32KeyboardInputCount(
				win32InputKeyboard{inputType: win32InputKeyboardType, ki: win32KeyboardInput{vk: win32VKMenu}},
				win32InputKeyboard{inputType: win32InputKeyboardType, ki: win32KeyboardInput{vk: win32VKMenuMask}},
				win32InputKeyboard{inputType: win32InputKeyboardType, ki: win32KeyboardInput{vk: win32VKMenuMask, dwFlags: win32KeyEventKeyUp}},
			)
		},
		sendMenuUnlockUp: func() {
			_ = sendWin32KeyboardInput(
				win32InputKeyboard{inputType: win32InputKeyboardType, ki: win32KeyboardInput{vk: win32VKMenu, dwFlags: win32KeyEventKeyUp}},
			)
		},
		recordSyntheticInput: b.manager.recordWindowsCuaSyntheticInput,
		sleep:                sleepWithContext,
	})
}

func (b *windowsDesktopWindowBackend) captureFrame(ctx context.Context, pid int, windowID uint32) ([]byte, int, int, error) {
	if err := windowsDesktopReady(); err != nil {
		return nil, 0, 0, newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
	}
	if b.manager == nil {
		return nil, 0, 0, newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	watcher := b.manager.sharedWindowShare()
	if watcher == nil {
		return nil, 0, 0, newTakeoverConflictErr("FRAME_STALE", "Window capture helper is unavailable")
	}
	return watcher.captureFrame(ctx, windowID, pid, "", liveViewportDefaultMaxWidth, liveViewportDefaultQuality)
}

func sendWin32MouseInput(inputs ...win32InputMouse) bool {
	if len(inputs) == 0 {
		return true
	}
	sent, _, _ := procSendInput.Call(
		uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&inputs[0])),
		unsafe.Sizeof(inputs[0]),
	)
	return sent == uintptr(len(inputs))
}

func sendWin32KeyboardInputCount(inputs ...win32InputKeyboard) int {
	if len(inputs) == 0 {
		return 0
	}
	sent, _, _ := procSendInput.Call(
		uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&inputs[0])),
		unsafe.Sizeof(inputs[0]),
	)
	return int(sent)
}

func sendWin32KeyboardInput(inputs ...win32InputKeyboard) bool {
	if len(inputs) == 0 {
		return true
	}
	return sendWin32KeyboardInputCount(inputs...) == len(inputs)
}

func win32KeyboardInputsForStep(step windowsTextStep) []win32InputKeyboard {
	if step.isReturn {
		return []win32InputKeyboard{
			{inputType: win32InputKeyboardType, ki: win32KeyboardInput{vk: win32VKReturn}},
			{inputType: win32InputKeyboardType, ki: win32KeyboardInput{vk: win32VKReturn, dwFlags: win32KeyEventKeyUp}},
		}
	}
	if step.unitLen == 2 {
		// Supplementary Unicode characters (UTF-16 surrogate pairs) must press
		// both high and low surrogates before releasing them so TranslateMessage
		// assembles a single character in modern Windows controls.
		return []win32InputKeyboard{
			{inputType: win32InputKeyboardType, ki: win32KeyboardInput{scan: step.units[0], dwFlags: win32KeyEventUnicode}},
			{inputType: win32InputKeyboardType, ki: win32KeyboardInput{scan: step.units[1], dwFlags: win32KeyEventUnicode}},
			{inputType: win32InputKeyboardType, ki: win32KeyboardInput{scan: step.units[0], dwFlags: win32KeyEventUnicode | win32KeyEventKeyUp}},
			{inputType: win32InputKeyboardType, ki: win32KeyboardInput{scan: step.units[1], dwFlags: win32KeyEventUnicode | win32KeyEventKeyUp}},
		}
	}
	if step.unitLen == 1 {
		return []win32InputKeyboard{
			{inputType: win32InputKeyboardType, ki: win32KeyboardInput{scan: step.units[0], dwFlags: win32KeyEventUnicode}},
			{inputType: win32InputKeyboardType, ki: win32KeyboardInput{scan: step.units[0], dwFlags: win32KeyEventUnicode | win32KeyEventKeyUp}},
		}
	}
	return nil
}

func win32PointBelongsToTarget(physX, physY int, targetHwnd uintptr, expectedPID int, ownerToken windowsWindowOwnerToken, info windowsWindowIdentity) bool {
	// WindowFromPoint takes POINT by value: low 32 bits = X, high 32 bits = Y on 64-bit Windows.
	ptArg := uintptr(uint32(int32(physX))) | (uintptr(uint32(int32(physY))) << 32)
	hitHwnd, _, _ := procWindowFromPoint.Call(ptArg)
	if hitHwnd == 0 {
		return false
	}
	rootHwnd, _, _ := procGetAncestor.Call(hitHwnd, win32GARoot)
	if rootHwnd == 0 {
		rootHwnd = hitHwnd
	}
	if win32WindowMatchesTarget(rootHwnd, targetHwnd, expectedPID, ownerToken, info) {
		return true
	}
	var hitPID uint32
	procGetWindowThreadProcessID.Call(rootHwnd, uintptr(unsafe.Pointer(&hitPID)))
	if ownerToken.hostedPID != 0 && hitPID == ownerToken.hostedPID {
		return true
	}
	return false
}

func (b *windowsDesktopWindowBackend) injectInput(ctx context.Context, req desktopWindowInjectReq) (desktopWindowInjectOutcome, error) {
	if err := ctx.Err(); err != nil {
		return desktopWindowInjectOutcome{}, err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	restoreDPI, err := enterWindowsCaptureDPIAwareness()
	if err != nil {
		return desktopWindowInjectOutcome{}, newTakeoverConflictErr("FRAME_STALE", "Failed to establish per-monitor DPI awareness")
	}
	defer restoreDPI()

	pre, ownerToken, info, err := b.probeLockedThread(req.PID, req.WindowID)
	if err != nil {
		return desktopWindowInjectOutcome{}, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
	}
	if pre.DesktopLocked {
		return desktopWindowInjectOutcome{}, newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
	}
	if !pre.Exists {
		return desktopWindowInjectOutcome{}, newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	if pre.Elevated {
		return desktopWindowInjectOutcome{}, newTakeoverConflictErr("ELEVATED_WINDOW_BLOCKED", "Target window requires administrator privileges on your computer")
	}
	if !pre.OnScreen || !pre.Bounds.valid() || !pre.FrontAllowed {
		return desktopWindowInjectOutcome{}, newTakeoverConflictErr("WINDOW_NOT_FRONT", "Target window is not in front")
	}

	isPointer := req.Action == "tap" || req.Action == "drag" || req.Action == "scroll"
	hwnd := uintptr(req.WindowID)

	vxRaw, _, _ := procGetSystemMetrics.Call(win32SMXVirtualScreen)
	vyRaw, _, _ := procGetSystemMetrics.Call(win32SMYVirtualScreen)
	vwRaw, _, _ := procGetSystemMetrics.Call(win32SMCXVirtualScreen)
	vhRaw, _, _ := procGetSystemMetrics.Call(win32SMCYVirtualScreen)
	vx, vy, vw, vh := int(int32(vxRaw)), int(int32(vyRaw)), int(int32(vwRaw)), int(int32(vhRaw))

	var startX, startY, endX, endY int
	if isPointer {
		if req.HasExpectedBounds && !pre.Bounds.closeTo(req.ExpectedBounds) {
			return desktopWindowInjectOutcome{}, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
		}
		maxW := max(0.0, pre.Bounds.Width-1.0)
		maxH := max(0.0, pre.Bounds.Height-1.0)
		startX = int(math.Round(pre.Bounds.X + min(1.0, max(0.0, req.NX))*maxW))
		startY = int(math.Round(pre.Bounds.Y + min(1.0, max(0.0, req.NY))*maxH))
		if !win32PointBelongsToTarget(startX, startY, hwnd, req.PID, ownerToken, info) {
			return desktopWindowInjectOutcome{}, newTakeoverConflictErr("WINDOW_NOT_FRONT", "Target window is occluded")
		}
		if req.Action == "drag" {
			endX = int(math.Round(pre.Bounds.X + min(1.0, max(0.0, req.ToNX))*maxW))
			endY = int(math.Round(pre.Bounds.Y + min(1.0, max(0.0, req.ToNY))*maxH))
			if !win32PointBelongsToTarget(endX, endY, hwnd, req.PID, ownerToken, info) {
				return desktopWindowInjectOutcome{}, newTakeoverConflictErr("WINDOW_NOT_FRONT", "Target window is occluded")
			}
		}
	}

	defer b.manager.recordWindowsCuaSyntheticInput()

	failSend := func(fallbackMsg string) (desktopWindowInjectOutcome, error) {
		post, _, _, postErr := b.probeLockedThread(req.PID, req.WindowID)
		return desktopWindowInjectOutcome{}, mapWindowsSendInputFailure(post, postErr, fallbackMsg)
	}

	switch req.Action {
	case "tap":
		ax, ay := windowsNormalizeVirtualDesktopCoord(startX, startY, vx, vy, vw, vh)
		flags := uint32(win32MouseEventMove | win32MouseEventAbsolute | win32MouseEventVirtualDesk)
		downSent := false
		defer func() {
			if downSent {
				_ = sendWin32MouseInput(
					win32InputMouse{inputType: win32InputMouseType, mi: win32MouseInput{dx: ax, dy: ay, dwFlags: flags | win32MouseEventLeftUp}},
				)
			}
		}()
		if !sendWin32MouseInput(
			win32InputMouse{inputType: win32InputMouseType, mi: win32MouseInput{dx: ax, dy: ay, dwFlags: flags}},
			win32InputMouse{inputType: win32InputMouseType, mi: win32MouseInput{dx: ax, dy: ay, dwFlags: flags | win32MouseEventLeftDown}},
		) {
			return failSend("Failed to dispatch mouse click")
		}
		downSent = true
		time.Sleep(12 * time.Millisecond)
		downSent = false
		if !sendWin32MouseInput(
			win32InputMouse{inputType: win32InputMouseType, mi: win32MouseInput{dx: ax, dy: ay, dwFlags: flags | win32MouseEventLeftUp}},
		) {
			return failSend("Failed to complete mouse click")
		}
		return desktopWindowInjectOutcome{}, nil

	case "drag":
		ax0, ay0 := windowsNormalizeVirtualDesktopCoord(startX, startY, vx, vy, vw, vh)
		flags := uint32(win32MouseEventMove | win32MouseEventAbsolute | win32MouseEventVirtualDesk)
		downSent := false
		lastAx, lastAy := ax0, ay0
		defer func() {
			if downSent {
				_ = sendWin32MouseInput(
					win32InputMouse{inputType: win32InputMouseType, mi: win32MouseInput{dx: lastAx, dy: lastAy, dwFlags: flags | win32MouseEventLeftUp}},
				)
			}
		}()
		if !sendWin32MouseInput(
			win32InputMouse{inputType: win32InputMouseType, mi: win32MouseInput{dx: ax0, dy: ay0, dwFlags: flags}},
			win32InputMouse{inputType: win32InputMouseType, mi: win32MouseInput{dx: ax0, dy: ay0, dwFlags: flags | win32MouseEventLeftDown}},
		) {
			return failSend("Failed to dispatch mouse drag")
		}
		downSent = true
		const steps = 12
		deadline := time.Now().Add(280 * time.Millisecond)
		for i := 1; i <= steps; i++ {
			if time.Now().After(deadline) {
				break
			}
			t := float64(i) / float64(steps)
			px := int(math.Round(float64(startX) + float64(endX-startX)*t))
			py := int(math.Round(float64(startY) + float64(endY-startY)*t))
			ax, ay := windowsNormalizeVirtualDesktopCoord(px, py, vx, vy, vw, vh)
			if !sendWin32MouseInput(win32InputMouse{inputType: win32InputMouseType, mi: win32MouseInput{dx: ax, dy: ay, dwFlags: flags}}) {
				return failSend("Failed to dispatch mouse drag")
			}
			lastAx, lastAy = ax, ay
			time.Sleep(16 * time.Millisecond)
		}
		downSent = false
		if !sendWin32MouseInput(
			win32InputMouse{inputType: win32InputMouseType, mi: win32MouseInput{dx: lastAx, dy: lastAy, dwFlags: flags | win32MouseEventLeftUp}},
		) {
			return failSend("Failed to complete mouse drag")
		}
		return desktopWindowInjectOutcome{}, nil

	case "scroll":
		ax, ay := windowsNormalizeVirtualDesktopCoord(startX, startY, vx, vy, vw, vh)
		moveFlags := uint32(win32MouseEventMove | win32MouseEventAbsolute | win32MouseEventVirtualDesk)
		if !sendWin32MouseInput(win32InputMouse{inputType: win32InputMouseType, mi: win32MouseInput{dx: ax, dy: ay, dwFlags: moveFlags}}) {
			return failSend("Failed to position cursor for scroll")
		}
		time.Sleep(6 * time.Millisecond)
		vDelta := windowsScrollWheelDelta(req.NY-req.ToNY, pre.Bounds.Height)
		hDelta := -windowsScrollWheelDelta(req.NX-req.ToNX, pre.Bounds.Width)
		if vDelta != 0 {
			if !sendWin32MouseInput(win32InputMouse{
				inputType: win32InputMouseType,
				mi:        win32MouseInput{mouseData: uint32(vDelta), dwFlags: win32MouseEventWheel},
			}) {
				return failSend("Failed to dispatch vertical scroll")
			}
		}
		if hDelta != 0 {
			if !sendWin32MouseInput(win32InputMouse{
				inputType: win32InputMouseType,
				mi:        win32MouseInput{mouseData: uint32(hDelta), dwFlags: win32MouseEventHWheel},
			}) {
				return failSend("Failed to dispatch horizontal scroll")
			}
		}
		return desktopWindowInjectOutcome{}, nil

	case "text":
		checkStillFront := func() bool {
			if windowsDesktopReady() != nil {
				return false
			}
			fg, _, _ := procGetForegroundWindow.Call()
			return win32WindowMatchesTarget(fg, hwnd, req.PID, ownerToken, info)
		}
		sentOK, dispatchErr := dispatchWindowsTextSteps(
			ctx,
			req.Text,
			checkStillFront,
			func(step windowsTextStep) bool {
				return sendWin32KeyboardInput(win32KeyboardInputsForStep(step)...)
			},
			sleepWithContext,
		)
		if dispatchErr != nil {
			return desktopWindowInjectOutcome{}, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
		}
		if !sentOK {
			return failSend("Failed to dispatch text input")
		}
		post, _, _, _ := b.probeLockedThread(req.PID, req.WindowID)
		return desktopWindowInjectOutcome{
			FrontAllowed:     post.FrontAllowed && !post.Elevated,
			FocusEditable:    post.FocusEditable,
			FocusFingerprint: post.FocusFingerprint,
		}, nil

	case "enter", "backspace", "escape":
		var vk uint16
		switch req.Action {
		case "enter":
			vk = win32VKReturn
		case "backspace":
			vk = win32VKBack
		case "escape":
			vk = win32VKEscape
		}
		if !sendWin32KeyboardInput(
			win32InputKeyboard{inputType: win32InputKeyboardType, ki: win32KeyboardInput{vk: vk}},
			win32InputKeyboard{inputType: win32InputKeyboardType, ki: win32KeyboardInput{vk: vk, dwFlags: win32KeyEventKeyUp}},
		) {
			return failSend("Failed to dispatch keyboard input")
		}
		if req.Action == "escape" {
			return desktopWindowInjectOutcome{}, nil
		}
		if err := sleepWithContext(ctx, windowsKeyPostSettleDelay); err != nil {
			return desktopWindowInjectOutcome{}, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
		}
		post, _, _, _ := b.probeLockedThread(req.PID, req.WindowID)
		return desktopWindowInjectOutcome{
			FrontAllowed:     post.FrontAllowed && !post.Elevated,
			FocusEditable:    post.FocusEditable,
			FocusFingerprint: post.FocusFingerprint,
		}, nil

	default:
		return desktopWindowInjectOutcome{}, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
	}
}
