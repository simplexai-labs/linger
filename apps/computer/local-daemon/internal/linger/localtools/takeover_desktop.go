package localtools

import (
	"context"
	"crypto/rand"
	"errors"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	desktopBusyIdleWindow       = 5 * time.Second
	windowsSyntheticIgnoreAfter = 30 * time.Second
	windowsSyntheticSlackMS     = 300

	windowsTextDefaultStepDelay = 12 * time.Millisecond
	windowsTextMinStepDelay     = 2 * time.Millisecond
	windowsTextMaxPacingBudget  = 3 * time.Second
	windowsKeyPostSettleDelay   = 12 * time.Millisecond

	takeoverInputBlockedNone           = ""
	takeoverInputBlockedWindowNotFront = "window_not_front"
	takeoverInputBlockedSecureInput    = "secure_input"
	takeoverInputBlockedSystemPrompt   = "system_prompt"
	takeoverInputBlockedElevatedWindow = "elevated_window"
)

// takeoverBridgeErr carries an explicit HTTP status and structured error code
// across the private daemon <-> TeamHub takeover bridge. ReleaseToPending is
// true for 409B errors (DESKTOP_LOCKED, ACCESSIBILITY_PERMISSION_REQUIRED)
// where the daemon releases the active lease without collapsing a persistent
// chat card to lost.
type takeoverBridgeErr struct {
	HTTPStatus       int
	Code             string
	Message          string
	ReleaseToPending bool
}

func (e *takeoverBridgeErr) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

func newTakeoverConflictErr(code, msg string) *takeoverBridgeErr {
	return &takeoverBridgeErr{
		HTTPStatus: http.StatusConflict,
		Code:       code,
		Message:    msg,
	}
}

func newTakeoverReleaseErr(code, msg string) *takeoverBridgeErr {
	return &takeoverBridgeErr{
		HTTPStatus:       http.StatusConflict,
		Code:             code,
		Message:          msg,
		ReleaseToPending: true,
	}
}

func newTakeoverGoneErr(code, msg string) *takeoverBridgeErr {
	return &takeoverBridgeErr{
		HTTPStatus: http.StatusGone,
		Code:       code,
		Message:    msg,
	}
}

func asTakeoverBridgeErr(err error) (*takeoverBridgeErr, bool) {
	var target *takeoverBridgeErr
	if errors.As(err, &target) && target != nil {
		return target, true
	}
	return nil, false
}

// claimablePage is optionally implemented by handoffPage targets that need
// explicit preparation on claim (such as desktop foreground activation and
// 5-second user-activity checks).
type claimablePage interface {
	claim(ctx context.Context, forceForeground bool) error
}

// refocusablePage is optionally implemented by handoffPage targets that can
// bring their window back to the foreground after WINDOW_NOT_FRONT without
// triggering a second DESKTOP_USER_ACTIVE confirmation.
type refocusablePage interface {
	refocus(ctx context.Context) (inputBlocked string, err error)
}

// takeoverLeaseCleanup is optionally implemented by handoffPage targets that
// hold auxiliary UI state (such as hiding the macOS floating PiP preview while
// a phone takeover lease is active) and must restore it whenever the lease
// ends or reverts to pending.
type takeoverLeaseCleanup interface {
	onLeaseCleared()
}

type desktopWindowOverlayBackend interface {
	setPiPOverlayHidden(hidden bool)
}

type desktopWindowBounds struct {
	X, Y, Width, Height float64
}

func (b desktopWindowBounds) valid() bool {
	return b.Width >= 1 && b.Height >= 1 &&
		!math.IsNaN(b.X) && !math.IsNaN(b.Y) &&
		!math.IsNaN(b.Width) && !math.IsNaN(b.Height)
}

func (b desktopWindowBounds) closeTo(other desktopWindowBounds) bool {
	return math.Abs(b.X-other.X) <= 2 &&
		math.Abs(b.Y-other.Y) <= 2 &&
		math.Abs(b.Width-other.Width) <= 2 &&
		math.Abs(b.Height-other.Height) <= 2
}

type desktopWindowProbe struct {
	DesktopLocked      bool
	PermissionDenied   bool
	Exists             bool
	OnScreen           bool
	Bounds             desktopWindowBounds
	FrontAllowed       bool
	SystemPromptActive bool
	SecureInput        bool
	Elevated           bool
	FocusEditable      bool
	FocusFingerprint   string
	DesktopBusy        bool
}

func (p desktopWindowProbe) inputBlocked() string {
	switch {
	case p.Elevated:
		return takeoverInputBlockedElevatedWindow
	case p.SystemPromptActive:
		return takeoverInputBlockedSystemPrompt
	case p.SecureInput:
		return takeoverInputBlockedSecureInput
	case !p.OnScreen || !p.Bounds.valid() || !p.FrontAllowed:
		return takeoverInputBlockedWindowNotFront
	default:
		return takeoverInputBlockedNone
	}
}

type desktopWindowInjectReq struct {
	PID               int
	WindowID          uint32
	Action            string
	HasExpectedBounds bool
	ExpectedBounds    desktopWindowBounds
	NX, NY            float64
	ToNX, ToNY        float64
	Text              string
}

type desktopWindowInjectOutcome struct {
	FrontAllowed       bool
	SecureInput        bool
	SystemPromptActive bool
	FocusEditable      bool
	FocusFingerprint   string
}

// desktopWindowBackend abstracts the OS-specific macOS and Windows window
// inspection, activation, screenshot capture, and input injection primitives
// so desktopWindowTakeoverPage can be verified deterministically across OSes.
type desktopWindowBackend interface {
	checkDesktopBusy(ctx context.Context) bool
	probe(ctx context.Context, pid int, windowID uint32) (desktopWindowProbe, error)
	bringToFront(ctx context.Context, pid int, windowID uint32) (desktopWindowProbe, error)
	captureFrame(ctx context.Context, pid int, windowID uint32) (jpeg []byte, width, height int, err error)
	injectInput(ctx context.Context, req desktopWindowInjectReq) (desktopWindowInjectOutcome, error)
}

type desktopWindowTakeoverPage struct {
	mu               sync.Mutex
	pid              int
	windowID         uint32
	appName          string
	bundleID         string
	backend          desktopWindowBackend
	seenValid        bool
	seenKeyOnly      bool
	seenBounds       desktopWindowBounds
	focusFingerprint string
	focusToken       string
	overlayHidden    bool
}

func (p *desktopWindowTakeoverPage) setOverlayHidden(hidden bool) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	if p.overlayHidden == hidden {
		p.mu.Unlock()
		return false
	}
	p.overlayHidden = hidden
	backend := p.backend
	p.mu.Unlock()
	if ob, ok := backend.(desktopWindowOverlayBackend); ok {
		ob.setPiPOverlayHidden(hidden)
	}
	return true
}

func (p *desktopWindowTakeoverPage) onLeaseCleared() {
	p.setOverlayHidden(false)
}

func newDesktopWindowTakeoverPage(pid int, windowID uint32, appName, bundleID string, backend desktopWindowBackend) *desktopWindowTakeoverPage {
	return &desktopWindowTakeoverPage{
		pid:      pid,
		windowID: windowID,
		appName:  appName,
		bundleID: bundleID,
		backend:  backend,
	}
}

func (p *desktopWindowTakeoverPage) mapFocusLocked(editable bool, fingerprint string) string {
	if !editable || fingerprint == "" {
		p.focusFingerprint = ""
		p.focusToken = ""
		return ""
	}
	if p.focusFingerprint != fingerprint || p.focusToken == "" {
		p.focusFingerprint = fingerprint
		p.focusToken = rand.Text()
	}
	return p.focusToken
}

func (p *desktopWindowTakeoverPage) validate(ctx context.Context) error {
	p.mu.Lock()
	backend := p.backend
	pid := p.pid
	wid := p.windowID
	p.mu.Unlock()
	if backend == nil || pid <= 0 || wid == 0 {
		return newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	probe, err := backend.probe(ctx, pid, wid)
	if err != nil {
		if berr, ok := asTakeoverBridgeErr(err); ok {
			return berr
		}
		return newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	if probe.DesktopLocked {
		return newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
	}
	if probe.PermissionDenied {
		return newTakeoverReleaseErr("ACCESSIBILITY_PERMISSION_REQUIRED", "Grant accessibility permission in Linger on your computer")
	}
	if !probe.Exists {
		return newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	return nil
}

func (p *desktopWindowTakeoverPage) claim(ctx context.Context, forceForeground bool) error {
	p.mu.Lock()
	backend := p.backend
	pid := p.pid
	wid := p.windowID
	p.seenValid = false
	p.seenKeyOnly = false
	p.mu.Unlock()

	if backend == nil || pid <= 0 || wid == 0 {
		return newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	probe, err := backend.probe(ctx, pid, wid)
	if err != nil {
		if berr, ok := asTakeoverBridgeErr(err); ok {
			return berr
		}
		return newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	if probe.DesktopLocked {
		return newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
	}
	if probe.PermissionDenied {
		return newTakeoverReleaseErr("ACCESSIBILITY_PERMISSION_REQUIRED", "Grant accessibility permission in Linger on your computer")
	}
	if !probe.Exists {
		return newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	if !forceForeground && (probe.DesktopBusy || backend.checkDesktopBusy(ctx)) {
		return newTakeoverConflictErr("DESKTOP_USER_ACTIVE", "Recent keyboard or mouse activity was detected on your computer")
	}

	hidByThisClaim := p.setOverlayHidden(true)
	keepHidden := false
	defer func() {
		if hidByThisClaim && !keepHidden {
			p.setOverlayHidden(false)
		}
	}()

	after, err := backend.bringToFront(ctx, pid, wid)
	if err != nil {
		if berr, ok := asTakeoverBridgeErr(err); ok {
			return berr
		}
		return newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	if after.DesktopLocked {
		return newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
	}
	if after.PermissionDenied {
		return newTakeoverReleaseErr("ACCESSIBILITY_PERMISSION_REQUIRED", "Grant accessibility permission in Linger on your computer")
	}
	if !after.Exists {
		return newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	if !after.OnScreen || !after.Bounds.valid() {
		return newTakeoverConflictErr("WINDOW_NOT_FRONT", "Target window is minimized or off-screen")
	}
	keepHidden = true
	return nil
}

func (p *desktopWindowTakeoverPage) refocus(ctx context.Context) (string, error) {
	p.mu.Lock()
	backend := p.backend
	pid := p.pid
	wid := p.windowID
	p.seenValid = false
	p.seenKeyOnly = false
	p.mu.Unlock()

	if backend == nil || pid <= 0 || wid == 0 {
		return "", newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	// Explicit refocus expresses direct user intent to bring the window forward
	// and never triggers a second DESKTOP_USER_ACTIVE confirmation.
	after, err := backend.bringToFront(ctx, pid, wid)
	if err != nil {
		if berr, ok := asTakeoverBridgeErr(err); ok {
			return "", berr
		}
		return "", newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	if after.DesktopLocked {
		return "", newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
	}
	if after.PermissionDenied {
		return "", newTakeoverReleaseErr("ACCESSIBILITY_PERMISSION_REQUIRED", "Grant accessibility permission in Linger on your computer")
	}
	if !after.Exists {
		return "", newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	return after.inputBlocked(), nil
}

func (p *desktopWindowTakeoverPage) frame(ctx context.Context) (takeoverFrame, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seenValid = false
	p.seenKeyOnly = false

	if p.backend == nil || p.pid <= 0 || p.windowID == 0 {
		return takeoverFrame{}, newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	before, err := p.backend.probe(ctx, p.pid, p.windowID)
	if err != nil {
		if berr, ok := asTakeoverBridgeErr(err); ok {
			return takeoverFrame{}, berr
		}
		return takeoverFrame{}, newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	if before.DesktopLocked {
		return takeoverFrame{}, newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
	}
	if before.PermissionDenied {
		return takeoverFrame{}, newTakeoverReleaseErr("ACCESSIBILITY_PERMISSION_REQUIRED", "Grant accessibility permission in Linger on your computer")
	}
	if !before.Exists {
		return takeoverFrame{}, newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	if !before.OnScreen || !before.Bounds.valid() {
		return takeoverFrame{}, newTakeoverConflictErr("WINDOW_NOT_FRONT", "Target window is minimized or off-screen")
	}

	jpegBytes, width, height, err := p.backend.captureFrame(ctx, p.pid, p.windowID)
	if err != nil || len(jpegBytes) == 0 || width < 1 || height < 1 || len(jpegBytes) > liveViewportMaxFrameBytes {
		if berr, ok := asTakeoverBridgeErr(err); ok {
			return takeoverFrame{}, berr
		}
		// Re-probe to distinguish closed/locked windows from transient frame failure.
		recheck, recheckErr := p.backend.probe(ctx, p.pid, p.windowID)
		if recheckErr == nil {
			if recheck.DesktopLocked {
				return takeoverFrame{}, newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
			}
			if recheck.PermissionDenied {
				return takeoverFrame{}, newTakeoverReleaseErr("ACCESSIBILITY_PERMISSION_REQUIRED", "Grant accessibility permission in Linger on your computer")
			}
			if !recheck.Exists {
				return takeoverFrame{}, newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
			}
			if recheck.Elevated {
				return takeoverFrame{}, newTakeoverConflictErr("ELEVATED_WINDOW_BLOCKED", "Target window requires administrator privileges on your computer")
			}
			if recheck.SystemPromptActive {
				return takeoverFrame{}, newTakeoverConflictErr("SYSTEM_PROMPT_BLOCKED", "Complete the system confirmation prompt on your computer")
			}
			if !recheck.OnScreen || !recheck.Bounds.valid() {
				return takeoverFrame{}, newTakeoverConflictErr("WINDOW_NOT_FRONT", "Target window is minimized or off-screen")
			}
		}
		return takeoverFrame{}, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
	}

	after, err := p.backend.probe(ctx, p.pid, p.windowID)
	if err != nil {
		if berr, ok := asTakeoverBridgeErr(err); ok {
			return takeoverFrame{}, berr
		}
		return takeoverFrame{}, newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	if after.DesktopLocked {
		return takeoverFrame{}, newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
	}
	if after.PermissionDenied {
		return takeoverFrame{}, newTakeoverReleaseErr("ACCESSIBILITY_PERMISSION_REQUIRED", "Grant accessibility permission in Linger on your computer")
	}
	if !after.Exists {
		return takeoverFrame{}, newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	if !after.OnScreen || !after.Bounds.valid() {
		return takeoverFrame{}, newTakeoverConflictErr("WINDOW_NOT_FRONT", "Target window is minimized or off-screen")
	}
	if !before.Bounds.closeTo(after.Bounds) {
		return takeoverFrame{}, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
	}

	focus := p.mapFocusLocked(after.FocusEditable && !after.SecureInput && after.FrontAllowed, after.FocusFingerprint)
	p.seenBounds = after.Bounds
	p.seenValid = true
	p.seenKeyOnly = false
	return takeoverFrame{
		Image:        jpegBytes,
		Width:        width,
		Height:       height,
		Focus:        focus,
		InputBlocked: after.inputBlocked(),
	}, nil
}

func (p *desktopWindowTakeoverPage) input(ctx context.Context, action string, x, y, toX, toY float64, text string) error {
	_, _, err := p.dispatchInput(ctx, action, x, y, toX, toY, text)
	return err
}

func (p *desktopWindowTakeoverPage) keyInputKeepFocus(ctx context.Context, action, text string) (string, bool, error) {
	return p.dispatchInput(ctx, action, 0, 0, 0, 0, text)
}

func (p *desktopWindowTakeoverPage) dispatchInput(ctx context.Context, action string, x, y, toX, toY float64, text string) (string, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	seenValid := p.seenValid
	seenKeyOnly := p.seenKeyOnly
	seenBounds := p.seenBounds
	prevFocus := p.focusToken
	p.seenValid = false
	p.seenKeyOnly = false

	if p.backend == nil || p.pid <= 0 || p.windowID == 0 {
		return "", false, newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}
	isKey := action == "text" || action == "enter" || action == "backspace" || action == "escape"
	isPointer := action == "tap" || action == "drag" || action == "scroll"
	if !isKey && !isPointer {
		return "", false, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
	}
	if isPointer {
		if !seenValid || seenKeyOnly || !seenBounds.valid() {
			return "", false, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
		}
		for _, n := range []float64{x, y, toX, toY} {
			if n < 0 || n > 1 || math.IsNaN(n) {
				return "", false, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
			}
		}
	} else {
		if !seenValid {
			return "", false, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
		}
		if action == "text" {
			if text == "" || len(text) > 1024 || !utf8.ValidString(text) || strings.ContainsRune(text, '\x00') {
				return "", false, newTakeoverConflictErr("FRAME_STALE", "Check the latest screen before acting")
			}
		}
	}

	outcome, err := p.backend.injectInput(ctx, desktopWindowInjectReq{
		PID:               p.pid,
		WindowID:          p.windowID,
		Action:            action,
		HasExpectedBounds: isPointer,
		ExpectedBounds:    seenBounds,
		NX:                x,
		NY:                y,
		ToNX:              toX,
		ToNY:              toY,
		Text:              text,
	})
	if err != nil {
		if berr, ok := asTakeoverBridgeErr(err); ok {
			return "", false, berr
		}
		return "", false, newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
	}

	// Escape always forces a fresh frame refresh rather than arming fast-typing.
	if action == "escape" || !isKey {
		return "", false, nil
	}
	if !outcome.FrontAllowed || outcome.SecureInput || outcome.SystemPromptActive {
		return "", false, nil
	}
	// Preserve continuous typing when focus stays on the same editable field,
	// or in blind-keyboard mode when focus remains empty and window stays front.
	afterFocus := p.mapFocusLocked(outcome.FocusEditable, outcome.FocusFingerprint)
	if prevFocus != "" && afterFocus == prevFocus {
		p.seenValid = true
		p.seenKeyOnly = true
		p.seenBounds = seenBounds
		return afterFocus, true, nil
	}
	if prevFocus == "" && afterFocus == "" {
		p.seenValid = true
		p.seenKeyOnly = true
		p.seenBounds = seenBounds
		return "", true, nil
	}
	return "", false, nil
}

// windowsDesktopBusyFromTicks decides whether physical user input occurred on
// Windows within the last 5 seconds while filtering out recent synthetic inputs
// from the daemon's SendInput or external cua-driver tools. Signed/unsigned
// 32-bit modular arithmetic keeps the comparison safe across 49.7-day tick
// counter wraparound.
func windowsDesktopBusyFromTicks(nowWall time.Time, nowTick, lastInputTick uint32, lastSyntheticWall time.Time, lastSyntheticTick uint32) bool {
	idleMS := nowTick - lastInputTick
	if idleMS >= uint32(desktopBusyIdleWindow.Milliseconds()) {
		return false
	}
	if !lastSyntheticWall.IsZero() && nowWall.Sub(lastSyntheticWall) <= windowsSyntheticIgnoreAfter {
		if int32(lastInputTick-lastSyntheticTick) <= windowsSyntheticSlackMS {
			return false
		}
	}
	return true
}

// windowsNormalizeVirtualDesktopCoord converts a physical pixel coordinate to
// Win32 SendInput MOUSEEVENTF_ABSOLUTE|MOUSEEVENTF_VIRTUALDESK [0..65535].
func windowsNormalizeVirtualDesktopCoord(physX, physY, vx, vy, vw, vh int) (int32, int32) {
	if vw <= 1 {
		vw = 1
	}
	if vh <= 1 {
		vh = 1
	}
	ax := int32(math.Round(float64(physX-vx) * 65535.0 / float64(vw-1)))
	ay := int32(math.Round(float64(physY-vy) * 65535.0 / float64(vh-1)))
	if ax < 0 {
		ax = 0
	} else if ax > 65535 {
		ax = 65535
	}
	if ay < 0 {
		ay = 0
	} else if ay > 65535 {
		ay = 65535
	}
	return ax, ay
}

// windowsScrollWheelDelta converts normalized finger movement (y - toY) across
// windowHeight pixels into Win32 MOUSEEVENTF_WHEEL units (multiples of 120),
// matching agent_browser scroll direction (finger up => negative wheel delta =>
// scroll down).
func windowsScrollWheelDelta(deltaNorm, dimPx float64) int32 {
	rawPx := deltaNorm * dimPx
	if math.Abs(rawPx) < 4 {
		return 0
	}
	notches := math.Round(rawPx / 40.0)
	if notches == 0 {
		if rawPx > 0 {
			notches = 1
		} else {
			notches = -1
		}
	}
	return int32(-notches * 120)
}

func mapWindowsSendInputFailure(post desktopWindowProbe, probeErr error, fallbackMsg string) error {
	if probeErr == nil {
		if post.DesktopLocked {
			return newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
		}
		if !post.Exists {
			return newTakeoverGoneErr("WINDOW_CLOSED", "Target window was closed")
		}
		if post.Elevated {
			return newTakeoverConflictErr("ELEVATED_WINDOW_BLOCKED", "Target window requires administrator privileges on your computer")
		}
	}
	return newTakeoverConflictErr("WINDOW_NOT_FRONT", fallbackMsg)
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// windowsBringToFrontOps abstracts the Win32 window-activation primitives so
// the multi-tier Windows foreground escalation (AttachThreadInput first, then
// masked VK_MENU + temporary HWND_TOPMOST fallback) can be verified cleanly on
// every platform.
type windowsBringToFrontOps struct {
	targetHwnd           uintptr
	hostedHwnd           uintptr
	targetPID            uint32
	hostedPID            uint32
	probe                func() (desktopWindowProbe, error)
	isIconic             func() bool
	restoreMinimized     func()
	ensureQueue          func()
	currentThreadID      func() uint32
	foregroundWindow     func() uintptr
	windowThreadID       func(hwnd uintptr) uint32
	attachThreadInput    func(attach, attachTo uint32, enable bool) bool
	allowSetForeground   func(pid uint32)
	bringWindowToTop     func(hwnd uintptr)
	setForegroundWindow  func(hwnd uintptr)
	setActiveWindow      func(hwnd uintptr)
	isTopmost            func(hwnd uintptr) bool
	setTopmost           func(hwnd uintptr, topmost bool)
	sendMenuUnlockPress  func() int
	sendMenuUnlockUp     func()
	recordSyntheticInput func()
	sleep                func(context.Context, time.Duration) error
}

func runWindowsBringToFront(ctx context.Context, ops windowsBringToFrontOps) (desktopWindowProbe, error) {
	sleep := ops.sleep
	if sleep == nil {
		sleep = sleepWithContext
	}
	p, err := ops.probe()
	if err != nil || p.DesktopLocked || !p.Exists || p.Elevated || p.FrontAllowed {
		return p, err
	}

	if ops.isIconic != nil && ops.isIconic() {
		if ops.restoreMinimized != nil {
			ops.restoreMinimized()
		}
		for range 8 {
			if !ops.isIconic() {
				break
			}
			if sleep(ctx, 25*time.Millisecond) != nil {
				return p, nil
			}
		}
	}

	if ops.ensureQueue != nil {
		ops.ensureQueue()
	}

	attemptAttachFocus := func() {
		var curTID, fgTID, targetTID uint32
		if ops.currentThreadID != nil {
			curTID = ops.currentThreadID()
		}
		if ops.foregroundWindow != nil && ops.windowThreadID != nil {
			if fgHwnd := ops.foregroundWindow(); fgHwnd != 0 {
				fgTID = ops.windowThreadID(fgHwnd)
			}
		}
		if ops.windowThreadID != nil && ops.targetHwnd != 0 {
			targetTID = ops.windowThreadID(ops.targetHwnd)
		}

		if ops.attachThreadInput != nil && curTID != 0 && fgTID != 0 && fgTID != curTID {
			if ops.attachThreadInput(curTID, fgTID, true) {
				defer ops.attachThreadInput(curTID, fgTID, false)
			}
		}
		attachedTarget := false
		if ops.attachThreadInput != nil && curTID != 0 && targetTID != 0 && targetTID != curTID && targetTID != fgTID {
			if ops.attachThreadInput(curTID, targetTID, true) {
				attachedTarget = true
				defer ops.attachThreadInput(curTID, targetTID, false)
			}
		}

		if ops.allowSetForeground != nil {
			if ops.targetPID != 0 {
				ops.allowSetForeground(ops.targetPID)
			}
			if ops.hostedPID != 0 && ops.hostedPID != ops.targetPID {
				ops.allowSetForeground(ops.hostedPID)
			}
		}
		if ops.bringWindowToTop != nil {
			ops.bringWindowToTop(ops.targetHwnd)
		}
		if ops.setForegroundWindow != nil {
			ops.setForegroundWindow(ops.targetHwnd)
			if ops.hostedHwnd != 0 && ops.hostedHwnd != ops.targetHwnd {
				fgNow := uintptr(0)
				if ops.foregroundWindow != nil {
					fgNow = ops.foregroundWindow()
				}
				if fgNow != ops.targetHwnd && fgNow != ops.hostedHwnd {
					ops.setForegroundWindow(ops.hostedHwnd)
				}
			}
		}
		if attachedTarget && ops.setActiveWindow != nil {
			ops.setActiveWindow(ops.targetHwnd)
		}
	}

	pollFront := func(attempts int) (desktopWindowProbe, bool, error) {
		last := p
		for i := range attempts {
			cur, probeErr := ops.probe()
			if probeErr != nil || cur.DesktopLocked || !cur.Exists || cur.Elevated || cur.FrontAllowed {
				return cur, true, probeErr
			}
			last = cur
			if i+1 < attempts {
				if sleep(ctx, 25*time.Millisecond) != nil {
					return last, true, nil
				}
			}
		}
		return last, false, nil
	}

	// Tier 1: AttachThreadInput + AllowSetForegroundWindow + SetForegroundWindow
	// (zero synthetic keyboard input and zero Z-order changes).
	attemptAttachFocus()
	var done bool
	p, done, err = pollFront(4)
	if done {
		return p, err
	}
	if ctx.Err() != nil {
		return p, nil
	}

	// Tier 2: When Windows 11 foreground lock or an unattachable foreground
	// thread blocks Tier 1, pulse a masked Alt unlock (VK_MENU + unassigned 0xE8)
	// and briefly promote non-topmost targets to HWND_TOPMOST during activation,
	// always restoring HWND_NOTOPMOST, releasing VK_MENU, and recording the
	// synthetic input timestamp after key-up.
	func() {
		wasTopmost := ops.isTopmost != nil && ops.isTopmost(ops.targetHwnd)
		if !wasTopmost && ops.setTopmost != nil {
			ops.setTopmost(ops.targetHwnd, true)
			defer ops.setTopmost(ops.targetHwnd, false)
		}
		if ops.sendMenuUnlockPress != nil && ops.sendMenuUnlockPress() > 0 {
			if ops.recordSyntheticInput != nil {
				defer ops.recordSyntheticInput()
			}
			if ops.sendMenuUnlockUp != nil {
				defer ops.sendMenuUnlockUp()
			}
		}
		attemptAttachFocus()
	}()

	p, _, err = pollFront(6)
	return p, err
}

// windowsTextStep represents one discrete character or newline unit dispatched
// to Win32 SendInput. Grouping UTF-16 surrogate pairs together and separating
// consecutive Unicode packets prevents Windows 11 RichEditD2DPT / TSF from
// overwriting earlier VK_PACKET payloads with the final code unit in a burst.
type windowsTextStep struct {
	isReturn bool
	units    [2]uint16
	unitLen  int
}

func planWindowsTextSteps(text string) []windowsTextStep {
	runes := []rune(text)
	steps := make([]windowsTextStep, 0, len(runes))
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '\r' {
			if i+1 < len(runes) && runes[i+1] == '\n' {
				i++
			}
			steps = append(steps, windowsTextStep{isReturn: true})
			continue
		}
		if r == '\n' {
			steps = append(steps, windowsTextStep{isReturn: true})
			continue
		}
		units := utf16.Encode([]rune{r})
		if len(units) == 0 {
			continue
		}
		step := windowsTextStep{unitLen: len(units)}
		step.units[0] = units[0]
		if len(units) > 1 {
			step.units[1] = units[1]
		}
		steps = append(steps, step)
	}
	return steps
}

func windowsTextStepDelay(stepCount int) time.Duration {
	if stepCount <= 0 {
		return 0
	}
	delay := windowsTextDefaultStepDelay
	if time.Duration(stepCount)*delay > windowsTextMaxPacingBudget {
		delay = windowsTextMaxPacingBudget / time.Duration(stepCount)
		if delay < windowsTextMinStepDelay {
			delay = windowsTextMinStepDelay
		}
	}
	return delay
}

func dispatchWindowsTextSteps(
	ctx context.Context,
	text string,
	checkStillFront func() bool,
	sendStep func(windowsTextStep) bool,
	sleep func(context.Context, time.Duration) error,
) (bool, error) {
	steps := planWindowsTextSteps(text)
	if len(steps) == 0 {
		return true, nil
	}
	if sleep == nil {
		sleep = sleepWithContext
	}
	delay := windowsTextStepDelay(len(steps))
	for i, step := range steps {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if i > 0 && checkStillFront != nil && !checkStillFront() {
			return false, nil
		}
		if !sendStep(step) {
			return false, nil
		}
		if err := sleep(ctx, delay); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (m *Manager) recordSyntheticWindowsInput(wall time.Time, tick uint32) {
	if m == nil {
		return
	}
	m.syntheticInputMu.Lock()
	m.lastSyntheticWall = wall
	m.lastSyntheticTick = tick
	m.syntheticInputMu.Unlock()
}

func (m *Manager) lastSyntheticWindowsInput() (time.Time, uint32) {
	if m == nil {
		return time.Time{}, 0
	}
	m.syntheticInputMu.Lock()
	defer m.syntheticInputMu.Unlock()
	return m.lastSyntheticWall, m.lastSyntheticTick
}
