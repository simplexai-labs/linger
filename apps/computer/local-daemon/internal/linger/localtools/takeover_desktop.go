package localtools

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
)

const (
	desktopBusyIdleWindow = 5 * time.Second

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

// offerDesktopWindowTakeover publishes a persistent white card with a
// background static cover JPEG for a native desktop window (never holding
// desktopLane while waiting; desktopLane is only acquired while controlled).
// Callers resolve the target through op.resolveRequestTakeover so permission
// review and execution share one deterministic target identity.
func (op *operation) offerDesktopWindowTakeover(ctx context.Context, kind string, pid int, wid uint32, appName, bundleID string) (json.RawMessage, bool) {
	b := op.manager.takeover
	if b == nil || op.live {
		return nil, false
	}
	if !desktopWindowTakeoverSupported() && op.manager.desktopTakeoverBackendFn == nil {
		return nil, false
	}
	if pid <= 0 || wid == 0 {
		return nil, false
	}
	if bundleID == "" {
		if resolvedBundle, resolvedApp, ok := pidAppIdentity(ctx, pid); ok {
			bundleID = resolvedBundle
			if appName == "" {
				appName = resolvedApp
			}
		}
	}
	if permission.IsProtectedMacApp(bundleID) || op.manager.isEverydayBrowserPIDForTakeover(ctx, pid) {
		return nil, false
	}
	run := op.takeoverRunKey()
	if !completeRunKey(run) {
		return nil, false
	}
	wait, stop := schedulingContext(ctx)
	defer stop()
	expires := time.Now().Add(phoneWaitLimit)
	if d, ok := wait.Deadline(); ok && d.Add(-5*time.Second).Before(expires) {
		expires = d.Add(-5 * time.Second)
	}
	if time.Until(expires) < 10*time.Second {
		return nil, false
	}

	b.mu.Lock()
	occupied := b.slotOccupiedLocked()
	if !occupied {
		b.reserving = true
		b.reservingSessionID = op.viewportSessionID
	}
	b.mu.Unlock()
	if occupied {
		return op.takeoverBusyResult(), true
	}
	published := false
	defer func() {
		if !published {
			b.mu.Lock()
			b.reserving = false
			b.reservingSessionID = ""
			b.mu.Unlock()
		}
	}()
	op.viewportTakeoverBusy.Store(true)
	defer op.viewportTakeoverBusy.Store(false)
	if op.pauseGate != nil {
		op.pauseGate.SetPaused(false)
		op.syncWindowSharePaused(false)
	}

	backend := op.manager.newDesktopWindowBackend()
	if backend == nil {
		return nil, false
	}
	if appName == "" {
		if bundleID != "" {
			appName = bundleID
		} else {
			appName = "Desktop"
		}
	}
	page := newDesktopWindowTakeoverPage(pid, wid, appName, bundleID, backend)

	// Confirm the window exists before publishing a persistent chat card.
	checkCtx, checkCancel := context.WithTimeout(wait, 3*time.Second)
	validateErr := page.validate(checkCtx)
	checkCancel()
	if validateErr != nil {
		if berr, ok := asTakeoverBridgeErr(validateErr); !ok || berr.HTTPStatus == http.StatusGone {
			return nil, false
		}
	}

	// Capture one background static cover JPEG without stealing focus or
	// holding desktopLane.
	var coverJPEG []byte
	var coverWidth, coverHeight int
	var coverETag string
	coverCtx, coverCancel := context.WithTimeout(wait, takeoverCoverTimeout)
	var rawCover []byte
	var cw, ch int
	var coverErr error
	if op.manager.captureLiveViewportFrameFn != nil {
		rawCover, cw, ch, coverErr = op.manager.captureLiveViewportFrameFn(coverCtx, op, liveViewportCaptureSpec{
			Source:   liveViewportSourceDesktopWindow,
			WindowID: wid,
			PID:      pid,
			BundleID: bundleID,
			MaxWidth: liveViewportDefaultMaxWidth,
			Quality:  liveViewportDefaultQuality,
		})
	} else {
		rawCover, cw, ch, coverErr = backend.captureFrame(coverCtx, pid, wid)
	}
	if coverErr == nil && len(rawCover) > 0 && cw > 0 && ch > 0 && len(rawCover) <= liveViewportMaxFrameBytes {
		sum := sha256.Sum256(rawCover)
		coverJPEG = rawCover
		coverWidth = cw
		coverHeight = ch
		coverETag = fmt.Sprintf(`"cover-%x"`, sum[:8])
	}
	coverCancel()
	if wait.Err() != nil || (op.ctx != nil && op.ctx.Err() != nil) {
		return nil, false
	}

	snap := op.viewportSnapshot()
	handoffCtx, handoffCancel := context.WithCancel(wait)
	defer handoffCancel()
	h := &handoff{
		desktop:            op.manager.lane(desktopLane),
		ctx:                wait,
		opCtx:              handoffCtx,
		opCancel:           handoffCancel,
		run:                run,
		id:                 rand.Text(),
		origin:             "",
		kind:               kind,
		status:             "pending",
		expires:            expires,
		done:               make(chan struct{}),
		page:               page,
		sessionID:          snap.sessionID,
		appName:            appName,
		bundleID:           bundleID,
		source:             liveViewportSourceDesktopWindow,
		allowBlindKeyboard: true,
		coverJPEG:          coverJPEG,
		coverWidth:         coverWidth,
		coverHeight:        coverHeight,
		coverETag:          coverETag,
	}
	b.mu.Lock()
	b.current = h
	b.reserving = false
	b.reservingSessionID = ""
	published = true
	b.notifyPending()
	b.notifyLifecycleLocked()
	b.mu.Unlock()

	opCtx := op.ctx
	if opCtx == nil {
		opCtx = context.Background()
	}
	stoppedByUser := b.await(opCtx, h, nil)
	b.mu.Lock()
	b.finishHandoffLocked(h, "expired", stoppedByUser)
	state := h.status
	b.mu.Unlock()
	h.opMu.Lock()
	h.opMu.Unlock()

	// Always invalidate cached CUA snapshots after user desktop interaction.
	if op.pauseGate != nil {
		op.pauseGate.BumpRevision()
	}
	op.invalidateCuaSnapshotsAfterPause()

	text := "Desktop window takeover ended without a confirmed return. Stop here and report the current status to the user."
	if state == "returned" {
		text = "takeover=returned. The user returned control of the desktop window. Re-observe the window with ui.window(pid, window_id).observe() or app.observe() to verify the current state before continuing."
	}
	result, _ := json.Marshal(map[string]any{
		"content":           []map[string]string{{"type": "text", "text": text}},
		"structuredContent": map[string]string{"takeover": state},
	})
	return result, true
}
