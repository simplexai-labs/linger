package localtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/color"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

type fakeDesktopWindowBackend struct {
	mu           sync.Mutex
	busy         bool
	probeState   desktopWindowProbe
	probeErr     error
	bringState   *desktopWindowProbe
	bringErr     error
	frameJPEG    []byte
	frameW       int
	frameH       int
	frameErr     error
	injectFn     func(req desktopWindowInjectReq) (desktopWindowInjectOutcome, error)
	bringCalls   int
	injectCalls  []desktopWindowInjectReq
	overlayLog   []string
	overlayState bool
}

func (f *fakeDesktopWindowBackend) setPiPOverlayHidden(hidden bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.overlayState = hidden
	if hidden {
		f.overlayLog = append(f.overlayLog, "hide")
	} else {
		f.overlayLog = append(f.overlayLog, "show")
	}
}

func (f *fakeDesktopWindowBackend) checkDesktopBusy(context.Context) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.busy
}

func (f *fakeDesktopWindowBackend) probe(context.Context, int, uint32) (desktopWindowProbe, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.probeState, f.probeErr
}

func (f *fakeDesktopWindowBackend) bringToFront(context.Context, int, uint32) (desktopWindowProbe, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bringCalls++
	f.overlayLog = append(f.overlayLog, "bring")
	if f.bringErr != nil {
		return desktopWindowProbe{}, f.bringErr
	}
	if f.bringState != nil {
		return *f.bringState, nil
	}
	return f.probeState, nil
}

func (f *fakeDesktopWindowBackend) captureFrame(context.Context, int, uint32) ([]byte, int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.frameErr != nil {
		return nil, 0, 0, f.frameErr
	}
	return f.frameJPEG, f.frameW, f.frameH, nil
}

func (f *fakeDesktopWindowBackend) injectInput(_ context.Context, req desktopWindowInjectReq) (desktopWindowInjectOutcome, error) {
	f.mu.Lock()
	f.injectCalls = append(f.injectCalls, req)
	fn := f.injectFn
	f.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return desktopWindowInjectOutcome{FrontAllowed: true}, nil
}

func decodeErrCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("failed to decode bridge error JSON %q: %v", w.Body.String(), err)
	}
	return body.Code
}

func TestDesktopWindowTakeoverFourGatesErrorsAndPersistentCardLockRecovery(t *testing.T) {
	b, m, op, run := testLiveViewportFixture(t)
	jpg := makeTestJPEG(t, 400, 300, color.RGBA{R: 20, G: 80, B: 140, A: 255})
	backend := &fakeDesktopWindowBackend{
		busy: true,
		probeState: desktopWindowProbe{
			Exists:       true,
			OnScreen:     true,
			Bounds:       desktopWindowBounds{X: 100, Y: 50, Width: 400, Height: 300},
			FrontAllowed: true,
		},
		frameJPEG: jpg,
		frameW:    400,
		frameH:    300,
	}
	m.desktopBusyFn = backend.checkDesktopBusy
	m.desktopTakeoverBackendFn = func() desktopWindowBackend { return backend }

	page := newDesktopWindowTakeoverPage(420, 9001, "Calculator", "com.apple.calculator", backend)
	h := &handoff{
		desktop:            m.lane(desktopLane),
		ctx:                t.Context(),
		run:                op.takeoverRunKey(),
		id:                 "to_desk_1",
		kind:               "user_requested",
		status:             "pending",
		expires:            time.Now().Add(10 * time.Minute),
		done:               make(chan struct{}),
		page:               page,
		sessionID:          op.viewportSessionID,
		appName:            "Calculator",
		bundleID:           "com.apple.calculator",
		source:             liveViewportSourceDesktopWindow,
		allowBlindKeyboard: true,
	}
	b.mu.Lock()
	b.current = h
	b.mu.Unlock()

	callCmd := func(cmd takeoverCommand) *httptest.ResponseRecorder {
		return postBridge(b, "/browser-takeover", takeoverRequest{
			PhoneID:   "phone_1",
			SessionID: "sess_1",
			RoomID:    "room_1",
			ID:        h.id,
			Runs:      []takeoverRun{run},
			Command:   &cmd,
		}, true)
	}

	// 1. Busy desktop without forceForeground -> 409 DESKTOP_USER_ACTIVE, keeps card pending & desktopLane free.
	w := callCmd(takeoverCommand{Action: "claim"})
	if w.Code != http.StatusConflict || decodeErrCode(t, w) != "DESKTOP_USER_ACTIVE" {
		t.Fatalf("busy claim = (%d, %s), want 409 DESKTOP_USER_ACTIVE", w.Code, w.Body.String())
	}
	if h.status != "pending" || h.hasDesktop {
		t.Fatalf("busy claim must leave handoff pending without holding desktopLane: status=%q hasDesktop=%v", h.status, h.hasDesktop)
	}

	// 2. Retry claim with forceForeground: true -> 200 { lease }.
	w = callCmd(takeoverCommand{Action: "claim", ForceForeground: true})
	if w.Code != http.StatusOK {
		t.Fatalf("forced claim = (%d, %s), want 200", w.Code, w.Body.String())
	}
	var claimResp struct {
		Lease string `json:"lease"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &claimResp); err != nil || claimResp.Lease == "" {
		t.Fatalf("missing lease in claim response: %s", w.Body.String())
	}
	lease := claimResp.Lease

	// 3. Frame returns version=1, empty focus, inputBlocked="" when front.
	w = callCmd(takeoverCommand{Action: "frame", Lease: lease})
	if w.Code != http.StatusOK {
		t.Fatalf("frame = (%d, %s), want 200", w.Code, w.Body.String())
	}
	var frameResp takeoverFrame
	if err := json.Unmarshal(w.Body.Bytes(), &frameResp); err != nil || frameResp.Version != 1 || frameResp.InputBlocked != "" {
		t.Fatalf("unexpected frame response: %+v", frameResp)
	}

	// 4. Blind keyboard continuous typing works with focus="" and arms keyReady,
	//    while Escape does NOT re-arm keyReady.
	w = callCmd(takeoverCommand{Action: "text", Lease: lease, Version: frameResp.Version, Text: "42"})
	if w.Code != http.StatusOK {
		t.Fatalf("blind text 1 = (%d, %s), want 200", w.Code, w.Body.String())
	}
	var keyResp takeoverInputResult
	if err := json.Unmarshal(w.Body.Bytes(), &keyResp); err != nil || keyResp.Version != 2 {
		t.Fatalf("blind text 1 must advance version for continuous typing, got %+v", keyResp)
	}
	w = callCmd(takeoverCommand{Action: "enter", Lease: lease, Version: keyResp.Version})
	if w.Code != http.StatusOK {
		t.Fatalf("blind enter = (%d, %s), want 200", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &keyResp); err != nil || keyResp.Version != 3 {
		t.Fatalf("blind enter version = %d, want 3", keyResp.Version)
	}
	w = callCmd(takeoverCommand{Action: "escape", Lease: lease, Version: keyResp.Version})
	if w.Code != http.StatusOK {
		t.Fatalf("escape = (%d, %s), want 200", w.Code, w.Body.String())
	}
	// Next keystroke after escape MUST be rejected as FRAME_STALE until a fresh frame is fetched.
	w = callCmd(takeoverCommand{Action: "text", Lease: lease, Version: keyResp.Version, Text: "x"})
	if w.Code != http.StatusConflict || decodeErrCode(t, w) != "FRAME_STALE" {
		t.Fatalf("keystroke after escape = (%d, %s), want 409 FRAME_STALE", w.Code, w.Body.String())
	}

	// 5. Window goes behind another app -> frame reports inputBlocked="window_not_front",
	//    refocus brings it forward WITHOUT triggering DESKTOP_USER_ACTIVE (even while busy=true).
	backend.mu.Lock()
	backend.probeState.FrontAllowed = false
	backend.bringState = &desktopWindowProbe{
		Exists:       true,
		OnScreen:     true,
		Bounds:       desktopWindowBounds{X: 100, Y: 50, Width: 400, Height: 300},
		FrontAllowed: true,
	}
	backend.mu.Unlock()
	w = callCmd(takeoverCommand{Action: "frame", Lease: lease})
	if w.Code != http.StatusOK {
		t.Fatalf("unfocused frame = (%d, %s), want 200", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &frameResp); err != nil || frameResp.InputBlocked != takeoverInputBlockedWindowNotFront {
		t.Fatalf("unfocused frame inputBlocked = %q, want window_not_front", frameResp.InputBlocked)
	}
	w = callCmd(takeoverCommand{Action: "refocus", Lease: lease})
	if w.Code != http.StatusOK {
		t.Fatalf("refocus = (%d, %s), want 200", w.Code, w.Body.String())
	}
	var refocusResp takeoverInputResult
	if err := json.Unmarshal(w.Body.Bytes(), &refocusResp); err != nil || refocusResp.InputBlocked != "" {
		t.Fatalf("refocus resp = %+v, want inputBlocked=''", refocusResp)
	}

	// 6. 409A security blocks (SECURE_INPUT_BLOCKED / SYSTEM_PROMPT_BLOCKED / ELEVATED_WINDOW_BLOCKED)
	//    keep the lease alive and stay controlled.
	backend.mu.Lock()
	backend.probeState.FrontAllowed = true
	backend.mu.Unlock()
	for _, errCode := range []string{"SECURE_INPUT_BLOCKED", "SYSTEM_PROMPT_BLOCKED", "ELEVATED_WINDOW_BLOCKED"} {
		w = callCmd(takeoverCommand{Action: "frame", Lease: lease})
		if w.Code != http.StatusOK {
			t.Fatalf("frame before %s failed: %d", errCode, w.Code)
		}
		_ = json.Unmarshal(w.Body.Bytes(), &frameResp)
		backend.mu.Lock()
		codeCopy := errCode
		backend.injectFn = func(desktopWindowInjectReq) (desktopWindowInjectOutcome, error) {
			return desktopWindowInjectOutcome{}, newTakeoverConflictErr(codeCopy, "blocked")
		}
		backend.mu.Unlock()
		w = callCmd(takeoverCommand{Action: "text", Lease: lease, Version: frameResp.Version, Text: "secret"})
		if w.Code != http.StatusConflict || decodeErrCode(t, w) != errCode {
			t.Fatalf("expected 409 %s, got (%d, %s)", errCode, w.Code, w.Body.String())
		}
		if h.status != "controlled" || h.lease != lease {
			t.Fatalf("409A %s must preserve controlled lease, got status=%q", errCode, h.status)
		}
	}

	// 7. 409B DESKTOP_LOCKED on persistent white card releases lease & desktopLane
	//    and reverts h.status to "pending" (NEVER "lost"), allowing direct retry after unlock.
	backend.mu.Lock()
	backend.injectFn = nil
	backend.probeState.DesktopLocked = true
	backend.mu.Unlock()
	w = callCmd(takeoverCommand{Action: "frame", Lease: lease})
	if w.Code != http.StatusConflict || decodeErrCode(t, w) != "DESKTOP_LOCKED" {
		t.Fatalf("locked frame = (%d, %s), want 409 DESKTOP_LOCKED", w.Code, w.Body.String())
	}
	b.mu.Lock()
	stAfterLock := h.status
	heldAfterLock := h.hasDesktop
	b.mu.Unlock()
	if stAfterLock != "pending" || heldAfterLock {
		t.Fatalf("409B DESKTOP_LOCKED must revert persistent card to pending & free desktopLane, got status=%q hasDesktop=%v", stAfterLock, heldAfterLock)
	}

	// Unlock computer -> same card ID can be claimed again directly.
	backend.mu.Lock()
	backend.probeState.DesktopLocked = false
	backend.busy = false
	backend.mu.Unlock()
	w = callCmd(takeoverCommand{Action: "claim"})
	if w.Code != http.StatusOK {
		t.Fatalf("re-claim after unlock = (%d, %s), want 200", w.Code, w.Body.String())
	}
	_ = json.Unmarshal(w.Body.Bytes(), &claimResp)
	lease = claimResp.Lease

	// 8. 410 WINDOW_CLOSED transitions handoff to terminal "lost".
	backend.mu.Lock()
	backend.probeState.Exists = false
	backend.mu.Unlock()
	w = callCmd(takeoverCommand{Action: "frame", Lease: lease})
	if w.Code != http.StatusGone || decodeErrCode(t, w) != "WINDOW_CLOSED" {
		t.Fatalf("closed window frame = (%d, %s), want 410 WINDOW_CLOSED", w.Code, w.Body.String())
	}
	if h.status != "lost" {
		t.Fatalf("closed window status = %q, want lost", h.status)
	}
}

func TestLiveViewportObserveUpgradeDesktopWindowLifecycleAndRollback(t *testing.T) {
	b, m, op, run := testLiveViewportFixture(t)
	jpg := makeTestJPEG(t, 400, 300, color.RGBA{R: 50, G: 120, B: 60, A: 255})
	backend := &fakeDesktopWindowBackend{
		probeState: desktopWindowProbe{
			Exists:       true,
			OnScreen:     true,
			Bounds:       desktopWindowBounds{X: 0, Y: 0, Width: 400, Height: 300},
			FrontAllowed: true,
		},
		frameJPEG: jpg,
		frameW:    400,
		frameH:    300,
	}
	m.desktopBusyFn = backend.checkDesktopBusy
	m.desktopTakeoverBackendFn = func() desktopWindowBackend { return backend }
	m.captureLiveViewportFrameFn = func(context.Context, *operation, liveViewportCaptureSpec) ([]byte, int, int, error) {
		return jpg, 400, 300, nil
	}
	m.recordComputerUseWindow(op, 420, "com.apple.Notes", "Notes", 9001)

	// 1. Shared everyday browser PID must NOT expose canTakeover=true.
	m.setSharedWindow("com.google.Chrome", 420, 9001)
	w := postBridge(b, "/live-viewport", liveViewportRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", Runs: []takeoverRun{run},
	}, true)
	var lvResp liveViewportResponse
	_ = json.Unmarshal(w.Body.Bytes(), &lvResp)
	if lvResp.Viewport == nil || lvResp.Viewport.CanTakeover {
		t.Fatalf("shared everyday browser window must keep canTakeover=false, got %+v", lvResp.Viewport)
	}
	// Clear shared window -> normal native app window has canTakeover=true.
	m.mu.Lock()
	clear(m.sharedWindows)
	m.mu.Unlock()
	w = postBridge(b, "/live-viewport", liveViewportRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", Runs: []takeoverRun{run},
	}, true)
	_ = json.Unmarshal(w.Body.Bytes(), &lvResp)
	if lvResp.Viewport == nil || !lvResp.Viewport.CanTakeover || !lvResp.Viewport.AllowBlindKeyboard {
		t.Fatalf("native desktop_window must expose canTakeover=true & allowBlindKeyboard=true, got %+v", lvResp.Viewport)
	}

	// 2. 1-step observe -> controlled upgrade returns lease directly, skips /pending push alert,
	//    marks originatedFromObserve=true, and freezes pauseGate budget.
	w = postBridge(b, "/live-viewport/control", liveViewportControlRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
		ViewportSessionID: op.viewportSessionID, Runs: []takeoverRun{run}, Action: "takeover",
	}, true)
	if w.Code != http.StatusOK {
		t.Fatalf("takeover upgrade = (%d, %s), want 200", w.Code, w.Body.String())
	}
	var ctrlResp liveViewportControlResponse
	if err := json.Unmarshal(w.Body.Bytes(), &ctrlResp); err != nil || ctrlResp.Lease == "" || ctrlResp.Takeover == nil || !ctrlResp.Takeover.OriginatedFromObserve {
		t.Fatalf("unexpected upgrade response: %+v", ctrlResp)
	}
	if !op.pauseGate.IsPaused() {
		t.Fatal("expected pauseGate paused during observe-originated takeover")
	}
	// /browser-takeover/pending must omit observe-originated takeovers.
	b.mu.Lock()
	if id := b.pendingID(); id != "" {
		b.mu.Unlock()
		t.Fatalf("pendingID() = %q for observe-originated takeover, want empty", id)
	}
	b.mu.Unlock()

	// 3. Explicit return sets X-Takeover-Originated-From-Observe header, resumes pauseGate,
	//    bumps revision, and releases desktopLane synchronously before returning 200.
	revBefore := op.pauseGate.Revision()
	w = postBridge(b, "/browser-takeover", takeoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
		ID: ctrlResp.Takeover.ID, Runs: []takeoverRun{run},
		Command: &takeoverCommand{Action: "return", Lease: ctrlResp.Lease},
	}, true)
	if w.Code != http.StatusOK {
		t.Fatalf("observe-upgrade return = (%d, %s), want 200", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Takeover-Originated-From-Observe") != "true" {
		t.Fatalf("missing X-Takeover-Originated-From-Observe header: %q", w.Header().Get("X-Takeover-Originated-From-Observe"))
	}
	if op.pauseGate.IsPaused() {
		t.Fatal("pauseGate must resume immediately after observe-upgrade return")
	}
	if op.pauseGate.Revision() <= revBefore {
		t.Fatalf("pauseGate revision must advance on observe-upgrade return (before=%d after=%d)", revBefore, op.pauseGate.Revision())
	}

	// 4. Re-upgrade, then release (app backgrounded): must destroy temp handle (NO orphan pending!)
	//    and drop cleanly back to observing (paused: true).
	w = postBridge(b, "/live-viewport/control", liveViewportControlRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
		ViewportSessionID: op.viewportSessionID, Runs: []takeoverRun{run}, Action: "takeover",
	}, true)
	if w.Code != http.StatusOK {
		t.Fatalf("second takeover upgrade = (%d, %s), want 200", w.Code, w.Body.String())
	}
	_ = json.Unmarshal(w.Body.Bytes(), &ctrlResp)
	w = postBridge(b, "/browser-takeover", takeoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
		ID: ctrlResp.Takeover.ID, Runs: []takeoverRun{run},
		Command: &takeoverCommand{Action: "release", Lease: ctrlResp.Lease},
	}, true)
	if w.Code != http.StatusOK {
		t.Fatalf("observe-upgrade release = (%d, %s), want 200", w.Code, w.Body.String())
	}
	if !op.pauseGate.IsPaused() {
		t.Fatal("observe-upgrade release must drop back to observing (paused: true)")
	}
	w = postBridge(b, "/live-viewport", liveViewportRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", Runs: []takeoverRun{run},
	}, true)
	_ = json.Unmarshal(w.Body.Bytes(), &lvResp)
	if lvResp.Viewport == nil || lvResp.Viewport.Mode != liveViewportModeObserving || !lvResp.Viewport.Paused {
		t.Fatalf("after observe-upgrade release viewport = %+v, want observing (paused: true)", lvResp.Viewport)
	}

	// 5. Failed upgrade while already paused MUST NOT unpause pauseGate on rollback.
	backend.mu.Lock()
	backend.busy = true
	backend.mu.Unlock()
	w = postBridge(b, "/live-viewport/control", liveViewportControlRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
		ViewportSessionID: op.viewportSessionID, Runs: []takeoverRun{run}, Action: "takeover",
	}, true)
	if w.Code != http.StatusConflict || decodeErrCode(t, w) != "DESKTOP_USER_ACTIVE" {
		t.Fatalf("busy upgrade = (%d, %s), want 409 DESKTOP_USER_ACTIVE", w.Code, w.Body.String())
	}
	if !op.pauseGate.IsPaused() {
		t.Fatal("failed upgrade when wasAlreadyPaused=true must keep pauseGate paused")
	}
}

func TestLiveViewportObserveUpgradeAgentBrowserClearsReturnedTargetAndResumesProxy(t *testing.T) {
	b, m, op, run := testLiveViewportFixture(t)
	jpg := makeTestJPEG(t, 400, 300, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	proxy := &nativeCDPProxy{active: true, pages: map[string]string{"s1": "target_1"}}
	op.nativeBrowser = &nativeBrowser{done: make(chan struct{})}
	op.nativeProxy = proxy
	op.pages.mu.Lock()
	op.pages.url = "https://example.com/login"
	op.pages.targetID = "target_1"
	op.pages.mu.Unlock()
	op.recordViewportAgentBrowser(op.nativeBrowser, proxy)

	m.captureLiveViewportFrameFn = func(context.Context, *operation, liveViewportCaptureSpec) ([]byte, int, int, error) {
		return jpg, 400, 300, nil
	}
	m.pinTakeoverPageFn = func(_ context.Context, targetOp *operation, rawURL string) (*takeoverPage, error) {
		targetOp.nativeProxy.pause()
		targetOp.pages.setReturnedTarget("target_1", takeoverOrigin(rawURL))
		return &takeoverPage{origin: takeoverOrigin(rawURL), targetID: "target_1"}, nil
	}
	// Stub handoffPage via a direct observe-upgrade test using desktopWindowTakeoverPage? No, takeoverPage has nil ws,
	// so verify setPhoneViewport fails cleanly -> rolls back proxy + returnedTarget!
	w := postBridge(b, "/live-viewport/control", liveViewportControlRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
		ViewportSessionID: op.viewportSessionID, Runs: []takeoverRun{run}, Action: "takeover",
	}, true)
	if w.Code != http.StatusGone {
		t.Fatalf("expected 410 when fake takeoverPage has no CDP websocket, got %d (%s)", w.Code, w.Body.String())
	}
	if returnedID, _ := op.pages.returnedTarget(); returnedID != "" {
		t.Fatalf("returnedTarget leaked after failed agent_browser upgrade: %q", returnedID)
	}
	proxy.mu.Lock()
	active := proxy.active
	proxy.mu.Unlock()
	if !active {
		t.Fatal("nativeProxy was not resumed after failed agent_browser upgrade")
	}
	if op.pauseGate.IsPaused() {
		t.Fatal("pauseGate was not rolled back after failed agent_browser upgrade")
	}
	// Observing frame endpoint must stay healthy (200, not permanently 409).
	fw := postBridge(b, "/live-viewport/frame", liveViewportFrameRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
		ViewportSessionID: op.viewportSessionID, Runs: []takeoverRun{run},
	}, true)
	if fw.Code != http.StatusOK {
		t.Fatalf("frame after rollback = %d, want 200", fw.Code)
	}
}

func TestOfferRequestTakeoverDesktopWindowCoverNoLaneHoldAndBusyMutex(t *testing.T) {
	b, m, op, run := testLiveViewportFixture(t)
	jpg := makeTestJPEG(t, 400, 300, color.RGBA{R: 15, G: 90, B: 200, A: 255})
	backend := &fakeDesktopWindowBackend{
		probeState: desktopWindowProbe{
			Exists:       true,
			OnScreen:     true,
			Bounds:       desktopWindowBounds{X: 10, Y: 20, Width: 400, Height: 300},
			FrontAllowed: true,
		},
		frameJPEG: jpg,
		frameW:    400,
		frameH:    300,
	}
	m.desktopTakeoverBackendFn = func() desktopWindowBackend { return backend }
	m.recordComputerUseWindow(op, 555, "com.apple.calculator", "Calculator", 7777)

	done := make(chan json.RawMessage, 1)
	go func() {
		res, ok := op.offerRequestTakeover(t.Context(), json.RawMessage(`{"kind":"user_requested"}`))
		if !ok {
			done <- nil
			return
		}
		done <- res
	}()

	// Wait for handoff to publish in pending state.
	var publishedID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		if b.current != nil && b.current.status == "pending" {
			publishedID = b.current.id
			b.mu.Unlock()
			break
		}
		b.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	if publishedID == "" {
		t.Fatal("desktop offerRequestTakeover did not publish pending handoff")
	}

	// desktopLane MUST remain free while waiting in pending state.
	laneCtx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, releaseLane, err := m.holdLane(laneCtx, desktopLane)
	if err != nil {
		t.Fatalf("desktopLane must not be held while pending: %v", err)
	}
	releaseLane()

	// Concurrent offerRequestTakeover MUST return TAKEOVER_BUSY without overwriting b.current.
	busyRes, ok := op.offerRequestTakeover(t.Context(), json.RawMessage(`{"kind":"user_requested"}`))
	if !ok || !bytes.Contains(busyRes, []byte("TAKEOVER_BUSY")) {
		t.Fatalf("concurrent offerRequestTakeover = (%v, %s), want TAKEOVER_BUSY", ok, busyRes)
	}
	b.mu.Lock()
	stillSame := b.current != nil && b.current.id == publishedID
	b.mu.Unlock()
	if !stillSame {
		t.Fatal("concurrent offerRequestTakeover overwrote active b.current")
	}

	// Verify cover JPEG is served and state reports desktop_window + allowBlindKeyboard.
	cw := postBridge(b, "/browser-takeover/cover", takeoverCoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: publishedID, Runs: []takeoverRun{run},
	}, true)
	if cw.Code != http.StatusOK || len(cw.Body.Bytes()) == 0 {
		t.Fatalf("desktop takeover cover = (%d, len=%d), want 200 non-empty JPEG", cw.Code, len(cw.Body.Bytes()))
	}

	// Return from card settles offerRequestTakeover cleanly with takeover=returned.
	rw := postBridge(b, "/browser-takeover", takeoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: publishedID, Runs: []takeoverRun{run},
		Command: &takeoverCommand{Action: "return"},
	}, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("return pending desktop takeover = (%d, %s), want 200", rw.Code, rw.Body.String())
	}
	select {
	case res := <-done:
		if !bytes.Contains(res, []byte(`"takeover":"returned"`)) {
			t.Fatalf("offerRequestTakeover result = %s, want takeover=returned", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for offerRequestTakeover to return")
	}
}

func TestWindowsDesktopBusyWraparoundAndCoordScrollMath(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	// 1. Wraparound across 49.7-day uint32 boundary: synthetic input at 0xFFFFFF80,
	//    lastInputTick at 0x00000010 (144ms later <= 300ms slack), nowTick at 0x00000200 -> NOT busy.
	if windowsDesktopBusyFromTicks(now, 0x00000200, 0x00000010, now.Add(-1*time.Second), 0xFFFFFF80) {
		t.Fatal("synthetic input across uint32 wraparound must not trigger desktopBusy")
	}
	// 2. Genuine physical user input 1000ms after synthetic input across wraparound -> BUSY.
	if !windowsDesktopBusyFromTicks(now, 0x00000600, 0x00000380, now.Add(-2*time.Second), 0xFFFFFF80) {
		t.Fatal("physical input >300ms after synthetic across uint32 wraparound must trigger desktopBusy")
	}
	// 3. Stale synthetic record (>30s old) is ignored even if tick values happen to match -> BUSY.
	if !windowsDesktopBusyFromTicks(now, 10_000, 9_500, now.Add(-31*time.Second), 9_450) {
		t.Fatal("synthetic record older than 30s must be ignored")
	}
	// 4. Idle >= 5000ms -> NOT busy.
	if windowsDesktopBusyFromTicks(now, 20_000, 15_000, time.Time{}, 0) {
		t.Fatal("idle >= 5000ms must not be busy")
	}

	// 5. Virtual desktop coordinate normalization with negative secondary monitor left edge.
	ax, ay := windowsNormalizeVirtualDesktopCoord(-1920, 0, -1920, 0, 3840, 1080)
	if ax != 0 || ay != 0 {
		t.Fatalf("left-top virtual coord = (%d, %d), want (0, 0)", ax, ay)
	}
	ax, ay = windowsNormalizeVirtualDesktopCoord(1919, 1079, -1920, 0, 3840, 1080)
	if ax != 65535 || ay != 65535 {
		t.Fatalf("right-bottom virtual coord = (%d, %d), want (65535, 65535)", ax, ay)
	}

	// 6. Scroll direction parity: finger swipe up (ny - toNY > 0) scrolls down => negative WHEEL_DELTA.
	if d := windowsScrollWheelDelta(0.25, 800); d >= 0 || d%120 != 0 {
		t.Fatalf("finger-up scroll delta = %d, want negative multiple of 120", d)
	}
	if d := windowsScrollWheelDelta(-0.25, 800); d <= 0 || d%120 != 0 {
		t.Fatalf("finger-down scroll delta = %d, want positive multiple of 120", d)
	}

	// 7. SendInput failure re-probe mapping covers lock / closed / UIPI / fallback.
	for _, tc := range []struct {
		name       string
		probe      desktopWindowProbe
		probeErr   error
		wantStatus int
		wantCode   string
		wantRel    bool
	}{
		{"locked", desktopWindowProbe{DesktopLocked: true}, nil, http.StatusConflict, "DESKTOP_LOCKED", true},
		{"closed", desktopWindowProbe{Exists: false}, nil, http.StatusGone, "WINDOW_CLOSED", false},
		{"elevated", desktopWindowProbe{Exists: true, Elevated: true}, nil, http.StatusConflict, "ELEVATED_WINDOW_BLOCKED", false},
		{"not front", desktopWindowProbe{Exists: true, OnScreen: true}, nil, http.StatusConflict, "WINDOW_NOT_FRONT", false},
		{"probe error", desktopWindowProbe{}, errors.New("probe failed"), http.StatusConflict, "WINDOW_NOT_FRONT", false},
	} {
		err := mapWindowsSendInputFailure(tc.probe, tc.probeErr, "Failed to dispatch input")
		berr, ok := asTakeoverBridgeErr(err)
		if !ok || berr.HTTPStatus != tc.wantStatus || berr.Code != tc.wantCode || berr.ReleaseToPending != tc.wantRel {
			t.Fatalf("mapWindowsSendInputFailure(%s) = (%+v, ok=%v), want (%d, %s, release=%v)",
				tc.name, berr, ok, tc.wantStatus, tc.wantCode, tc.wantRel)
		}
	}
}

func TestDesktopWindowClaimSystemPromptAndFrameRecheckErrors(t *testing.T) {
	jpg := makeTestJPEG(t, 400, 300, color.RGBA{R: 20, G: 80, B: 140, A: 255})
	bounds := desktopWindowBounds{X: 100, Y: 50, Width: 400, Height: 300}

	// 1. System prompt active during bringToFront with valid real bounds must let
	//    claim() succeed so mobile can fetch frame() and enter degraded system_prompt UI.
	backend := &fakeDesktopWindowBackend{
		probeState: desktopWindowProbe{
			Exists:             true,
			OnScreen:           true,
			Bounds:             bounds,
			FrontAllowed:       false,
			SystemPromptActive: true,
		},
		bringState: &desktopWindowProbe{
			Exists:             true,
			OnScreen:           true,
			Bounds:             bounds,
			FrontAllowed:       false,
			SystemPromptActive: true,
		},
		frameJPEG: jpg,
		frameW:    400,
		frameH:    300,
	}
	page := newDesktopWindowTakeoverPage(420, 9001, "Calculator", "com.apple.calculator", backend)
	if err := page.claim(t.Context(), false); err != nil {
		t.Fatalf("claim with active system prompt and valid bounds failed: %v", err)
	}
	frame, err := page.frame(t.Context())
	if err != nil {
		t.Fatalf("frame with active system prompt failed: %v", err)
	}
	if frame.InputBlocked != takeoverInputBlockedSystemPrompt {
		t.Fatalf("frame.InputBlocked = %q, want %q", frame.InputBlocked, takeoverInputBlockedSystemPrompt)
	}

	// 2. When captureFrame fails, re-probe maps Elevated and SystemPromptActive
	//    explicitly instead of falling back to FRAME_STALE.
	for _, tc := range []struct {
		name     string
		probe    desktopWindowProbe
		wantCode string
	}{
		{
			name: "elevated",
			probe: desktopWindowProbe{
				Exists:   true,
				OnScreen: true,
				Bounds:   bounds,
				Elevated: true,
			},
			wantCode: "ELEVATED_WINDOW_BLOCKED",
		},
		{
			name: "system_prompt",
			probe: desktopWindowProbe{
				Exists:             true,
				OnScreen:           true,
				Bounds:             bounds,
				SystemPromptActive: true,
			},
			wantCode: "SYSTEM_PROMPT_BLOCKED",
		},
	} {
		backend.mu.Lock()
		backend.probeState = tc.probe
		backend.frameErr = errors.New("capture blocked")
		backend.mu.Unlock()
		_, err := page.frame(t.Context())
		berr, ok := asTakeoverBridgeErr(err)
		if !ok || berr.HTTPStatus != http.StatusConflict || berr.Code != tc.wantCode {
			t.Fatalf("capture failure recheck (%s) = (%+v, ok=%v), want 409 %s", tc.name, berr, ok, tc.wantCode)
		}
	}
}

func TestObserveTakeoverUpgradePreservesPauseOn409B(t *testing.T) {
	for _, tc := range []struct {
		name           string
		probe          desktopWindowProbe
		busy           bool
		wantCode       string
		wantPausedPost bool
	}{
		{
			name:           "DESKTOP_LOCKED keeps agent paused",
			probe:          desktopWindowProbe{DesktopLocked: true},
			wantCode:       "DESKTOP_LOCKED",
			wantPausedPost: true,
		},
		{
			name:           "ACCESSIBILITY_PERMISSION_REQUIRED keeps agent paused",
			probe:          desktopWindowProbe{PermissionDenied: true, Exists: true},
			wantCode:       "ACCESSIBILITY_PERMISSION_REQUIRED",
			wantPausedPost: true,
		},
		{
			name: "DESKTOP_USER_ACTIVE rolls back pause when agent was running",
			probe: desktopWindowProbe{
				Exists:       true,
				OnScreen:     true,
				Bounds:       desktopWindowBounds{X: 10, Y: 10, Width: 300, Height: 200},
				FrontAllowed: true,
			},
			busy:           true,
			wantCode:       "DESKTOP_USER_ACTIVE",
			wantPausedPost: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, m, op, run := testLiveViewportFixture(t)
			jpg := makeTestJPEG(t, 300, 200, color.RGBA{R: 30, G: 60, B: 90, A: 255})
			backend := &fakeDesktopWindowBackend{
				busy:       tc.busy,
				probeState: tc.probe,
				frameJPEG:  jpg,
				frameW:     300,
				frameH:     200,
			}
			m.desktopBusyFn = backend.checkDesktopBusy
			m.desktopTakeoverBackendFn = func() desktopWindowBackend { return backend }
			m.captureLiveViewportFrameFn = func(context.Context, *operation, liveViewportCaptureSpec) ([]byte, int, int, error) {
				return jpg, 300, 200, nil
			}
			m.recordComputerUseWindow(op, 555, "com.apple.calculator", "Calculator", 7777)

			w := postBridge(b, "/live-viewport/control", liveViewportControlRequest{
				PhoneID:           "phone_1",
				SessionID:         "sess_1",
				RoomID:            "room_1",
				ViewportSessionID: op.viewportSessionID,
				Action:            "takeover",
				Runs:              []takeoverRun{run},
			}, true)
			if w.Code != http.StatusConflict || decodeErrCode(t, w) != tc.wantCode {
				t.Fatalf("upgrade response = (%d, %s), want 409 %s", w.Code, w.Body.String(), tc.wantCode)
			}
			if got := op.pauseGate.IsPaused(); got != tc.wantPausedPost {
				t.Fatalf("pauseGate.IsPaused() = %v, want %v", got, tc.wantPausedPost)
			}
			// desktopLane and b.reserving must both be cleanly released.
			b.mu.Lock()
			reserving := b.reserving
			b.mu.Unlock()
			if reserving {
				t.Fatal("b.reserving remained true after failed observe upgrade")
			}
			laneCtx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			_, releaseLane, err := m.holdLane(laneCtx, desktopLane)
			if err != nil {
				t.Fatalf("desktopLane leaked after failed observe upgrade: %v", err)
			}
			releaseLane()
		})
	}
}

func TestWindowsBringToFrontEscalationAndCleanup(t *testing.T) {
	t.Parallel()
	bounds := desktopWindowBounds{X: 100, Y: 50, Width: 838, Height: 762}
	noSleep := func(context.Context, time.Duration) error { return nil }

	t.Run("already front and elevated skip activation", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			probe desktopWindowProbe
		}{
			{"already front", desktopWindowProbe{Exists: true, OnScreen: true, Bounds: bounds, FrontAllowed: true}},
			{"elevated UIPI", desktopWindowProbe{Exists: true, OnScreen: true, Bounds: bounds, Elevated: true}},
		} {
			called := false
			got, err := runWindowsBringToFront(t.Context(), windowsBringToFrontOps{
				targetHwnd: 0x100,
				probe:      func() (desktopWindowProbe, error) { return tc.probe, nil },
				ensureQueue: func() {
					called = true
				},
				setForegroundWindow: func(uintptr) {
					called = true
				},
				sendMenuUnlockPress: func() int {
					called = true
					return 3
				},
				sleep: noSleep,
			})
			if err != nil || got != tc.probe || called {
				t.Fatalf("%s: got=(%+v, %v) called=%v, want untouched probe with zero activation calls", tc.name, got, err, called)
			}
		}
	})

	t.Run("tier 1 attach-thread-input succeeds without synthetic input or topmost", func(t *testing.T) {
		var trace []string
		front := false
		iconic := true
		var fgHwnd uintptr = 0x200
		got, err := runWindowsBringToFront(t.Context(), windowsBringToFrontOps{
			targetHwnd: 0x100,
			hostedHwnd: 0x101,
			targetPID:  1000,
			hostedPID:  2000,
			probe: func() (desktopWindowProbe, error) {
				return desktopWindowProbe{Exists: true, OnScreen: !iconic, Bounds: bounds, FrontAllowed: front}, nil
			},
			isIconic: func() bool { return iconic },
			restoreMinimized: func() {
				trace = append(trace, "restore")
				iconic = false
			},
			ensureQueue: func() {
				trace = append(trace, "peek")
			},
			currentThreadID:  func() uint32 { return 10 },
			foregroundWindow: func() uintptr { return fgHwnd },
			windowThreadID: func(h uintptr) uint32 {
				switch h {
				case 0x200:
					return 20
				case 0x100:
					return 30
				default:
					return 0
				}
			},
			attachThreadInput: func(attach, attachTo uint32, enable bool) bool {
				if enable {
					trace = append(trace, "attach")
				} else {
					trace = append(trace, "detach")
				}
				return true
			},
			allowSetForeground: func(pid uint32) {
				if pid == 1000 {
					trace = append(trace, "allow-owner")
				} else if pid == 2000 {
					trace = append(trace, "allow-hosted")
				}
			},
			bringWindowToTop: func(uintptr) { trace = append(trace, "bring-top") },
			setForegroundWindow: func(h uintptr) {
				if h == 0x100 {
					trace = append(trace, "set-fg")
					fgHwnd = 0x100
					front = true
				}
			},
			setActiveWindow: func(uintptr) { trace = append(trace, "set-active") },
			setTopmost: func(uintptr, bool) {
				t.Fatal("tier 2 SetWindowPos must not run when tier 1 succeeds")
			},
			sendMenuUnlockPress: func() int {
				t.Fatal("tier 2 VK_MENU unlock must not run when tier 1 succeeds")
				return 0
			},
			sleep: noSleep,
		})
		if err != nil || !got.FrontAllowed {
			t.Fatalf("tier 1 result = (%+v, %v), want FrontAllowed=true", got, err)
		}
		wantTrace := []string{
			"restore", "peek",
			"attach", "attach",
			"allow-owner", "allow-hosted",
			"bring-top", "set-fg", "set-active",
			"detach", "detach",
		}
		if len(trace) != len(wantTrace) {
			t.Fatalf("tier 1 trace = %v, want %v", trace, wantTrace)
		}
		for i := range wantTrace {
			if trace[i] != wantTrace[i] {
				t.Fatalf("tier 1 trace[%d] = %q, want %q (full=%v)", i, trace[i], wantTrace[i], trace)
			}
		}
	})

	t.Run("tier 2 escalates on win11 foreground lock, unlocks cleanly, and records synthetic after key-up", func(t *testing.T) {
		var trace []string
		unlocked := false
		front := false
		fgHwnd := uintptr(0x200)
		got, err := runWindowsBringToFront(t.Context(), windowsBringToFrontOps{
			targetHwnd: 0x100,
			hostedHwnd: 0x101,
			targetPID:  1000,
			hostedPID:  2000,
			probe: func() (desktopWindowProbe, error) {
				return desktopWindowProbe{Exists: true, OnScreen: true, Bounds: bounds, FrontAllowed: front}, nil
			},
			currentThreadID:  func() uint32 { return 10 },
			foregroundWindow: func() uintptr { return fgHwnd },
			windowThreadID:   func(uintptr) uint32 { return 20 },
			attachThreadInput: func(uint32, uint32, bool) bool {
				// Simulate UWP/Immersive or foreground-lock refusal on Tier 1.
				return false
			},
			allowSetForeground: func(uint32) {},
			bringWindowToTop:   func(uintptr) {},
			setForegroundWindow: func(h uintptr) {
				if unlocked && h == 0x101 {
					trace = append(trace, "set-fg-hosted")
					fgHwnd = 0x101
					front = true
				}
			},
			isTopmost: func(uintptr) bool { return false },
			setTopmost: func(_ uintptr, topmost bool) {
				if topmost {
					trace = append(trace, "topmost-on")
				} else {
					trace = append(trace, "topmost-off")
				}
			},
			sendMenuUnlockPress: func() int {
				trace = append(trace, "alt-mask-down")
				unlocked = true
				return 3
			},
			sendMenuUnlockUp: func() {
				trace = append(trace, "alt-up")
			},
			recordSyntheticInput: func() {
				trace = append(trace, "record-synthetic")
			},
			sleep: noSleep,
		})
		if err != nil || !got.FrontAllowed {
			t.Fatalf("tier 2 result = (%+v, %v), want FrontAllowed=true", got, err)
		}
		wantTrace := []string{"topmost-on", "alt-mask-down", "set-fg-hosted", "alt-up", "record-synthetic", "topmost-off"}
		if len(trace) != len(wantTrace) {
			t.Fatalf("tier 2 trace = %v, want %v", trace, wantTrace)
		}
		for i := range wantTrace {
			if trace[i] != wantTrace[i] {
				t.Fatalf("tier 2 trace[%d] = %q, want %q (full=%v)", i, trace[i], wantTrace[i], trace)
			}
		}
	})

	t.Run("tier 2 preserves pre-existing topmost and skips key-up when SendInput is UIPI-blocked", func(t *testing.T) {
		var topmostCalls int
		var keyUpCalls int
		var recordCalls int
		got, err := runWindowsBringToFront(t.Context(), windowsBringToFrontOps{
			targetHwnd: 0x100,
			probe: func() (desktopWindowProbe, error) {
				return desktopWindowProbe{Exists: true, OnScreen: true, Bounds: bounds, FrontAllowed: false}, nil
			},
			isTopmost:           func(uintptr) bool { return true },
			setTopmost:          func(uintptr, bool) { topmostCalls++ },
			sendMenuUnlockPress: func() int { return 0 },
			sendMenuUnlockUp:    func() { keyUpCalls++ },
			recordSyntheticInput: func() {
				recordCalls++
			},
			sleep: noSleep,
		})
		if err != nil || got.FrontAllowed {
			t.Fatalf("blocked tier 2 result = (%+v, %v), want honest FrontAllowed=false", got, err)
		}
		if topmostCalls != 0 || keyUpCalls != 0 || recordCalls != 0 {
			t.Fatalf("unexpected cleanup/input calls: topmost=%d keyUp=%d record=%d", topmostCalls, keyUpCalls, recordCalls)
		}
	})

	t.Run("canceled context returns last probe instead of WINDOW_CLOSED error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		got, err := runWindowsBringToFront(ctx, windowsBringToFrontOps{
			targetHwnd: 0x100,
			probe: func() (desktopWindowProbe, error) {
				return desktopWindowProbe{Exists: true, OnScreen: true, Bounds: bounds, FrontAllowed: false}, nil
			},
			sleep: func(context.Context, time.Duration) error {
				cancel()
				return context.Canceled
			},
		})
		if err != nil || !got.Exists || got.FrontAllowed {
			t.Fatalf("canceled bringToFront = (%+v, %v), want last probe with nil err", got, err)
		}
	})
}

func TestWindowsTextPlanningAndPacedDispatch(t *testing.T) {
	t.Parallel()

	// 1. Multi-character CJK, repeated characters, surrogate pairs, and CRLF normalization.
	sample := "A\u4f60\u597d\u4e16\u754c\u6d4b\u8bd5\u8bd5\r\n\U0001f600\n\r"
	steps := planWindowsTextSteps(sample)
	want := []windowsTextStep{
		{unitLen: 1, units: [2]uint16{'A'}},
		{unitLen: 1, units: [2]uint16{0x4F60}},
		{unitLen: 1, units: [2]uint16{0x597D}},
		{unitLen: 1, units: [2]uint16{0x4E16}},
		{unitLen: 1, units: [2]uint16{0x754C}},
		{unitLen: 1, units: [2]uint16{0x6D4B}},
		{unitLen: 1, units: [2]uint16{0x8BD5}},
		{unitLen: 1, units: [2]uint16{0x8BD5}},
		{isReturn: true},                               // \r\n collapsed to one Return
		{unitLen: 2, units: [2]uint16{0xD83D, 0xDE00}}, // U+1F600 surrogate pair
		{isReturn: true},                               // \n
		{isReturn: true},                               // \r
	}
	if len(steps) != len(want) {
		t.Fatalf("planWindowsTextSteps len = %d, want %d (%+v)", len(steps), len(want), steps)
	}
	for i := range want {
		if steps[i] != want[i] {
			t.Fatalf("step[%d] = %+v, want %+v", i, steps[i], want[i])
		}
	}

	// 2. Pacing budget keeps normal CJK bursts at 12ms/char while capping 1024-byte pastes <= 3s.
	if d := windowsTextStepDelay(6); d != windowsTextDefaultStepDelay {
		t.Fatalf("windowsTextStepDelay(6) = %v, want %v", d, windowsTextDefaultStepDelay)
	}
	if d := windowsTextStepDelay(1024); d < windowsTextMinStepDelay || time.Duration(1024)*d > windowsTextMaxPacingBudget {
		t.Fatalf("windowsTextStepDelay(1024) = %v, total=%v out of bounds", d, time.Duration(1024)*d)
	}

	// 3. Paced dispatch sends each character separately with pacing after EVERY step
	//    (including a trailing settle delay so a following Enter never races ahead).
	var sent []windowsTextStep
	var delays []time.Duration
	ok, err := dispatchWindowsTextSteps(
		t.Context(),
		"\u4f60\u597d\u4e16\u754c\u6d4b\u8bd5",
		func() bool { return true },
		func(step windowsTextStep) bool {
			sent = append(sent, step)
			return true
		},
		func(_ context.Context, d time.Duration) error {
			delays = append(delays, d)
			return nil
		},
	)
	if err != nil || !ok {
		t.Fatalf("dispatchWindowsTextSteps = (%v, %v), want (true, nil)", ok, err)
	}
	if len(sent) != 6 || len(delays) != 6 {
		t.Fatalf("sent=%d delays=%d, want 6 discrete sends and 6 sleeps (including post-settle)", len(sent), len(delays))
	}
	if sent[0].units[0] != 0x4F60 || sent[5].units[0] != 0x8BD5 {
		t.Fatalf("unexpected CJK step sequence: first=%#x last=%#x", sent[0].units[0], sent[5].units[0])
	}

	// 4. Losing foreground mid-string halts immediately without leaking remaining characters.
	sent = nil
	checks := 0
	ok, err = dispatchWindowsTextSteps(
		t.Context(),
		"\u4f60\u597d\u4e16\u754c\u6d4b\u8bd5",
		func() bool {
			checks++
			return checks < 2 // fail before the 3rd character (index 2)
		},
		func(step windowsTextStep) bool {
			sent = append(sent, step)
			return true
		},
		func(context.Context, time.Duration) error { return nil },
	)
	if err != nil || ok {
		t.Fatalf("focus-loss dispatch = (%v, %v), want (false, nil)", ok, err)
	}
	if len(sent) != 2 {
		t.Fatalf("focus-loss sent %d chars, want 2 (stopped before 3rd char)", len(sent))
	}
}

func TestDesktopWindowTakeoverPiPOverlayHideAndRestoreLifecycle(t *testing.T) {
	b, m, op, run := testLiveViewportFixture(t)
	jpg := makeTestJPEG(t, 400, 300, color.RGBA{R: 30, G: 90, B: 160, A: 255})
	bounds := desktopWindowBounds{X: 100, Y: 50, Width: 400, Height: 300}
	backend := &fakeDesktopWindowBackend{
		busy: true,
		probeState: desktopWindowProbe{
			Exists:       true,
			OnScreen:     true,
			Bounds:       bounds,
			FrontAllowed: true,
		},
		frameJPEG: jpg,
		frameW:    400,
		frameH:    300,
	}
	m.desktopBusyFn = backend.checkDesktopBusy
	m.desktopTakeoverBackendFn = func() desktopWindowBackend { return backend }

	page := newDesktopWindowTakeoverPage(420, 9001, "Calculator", "com.apple.calculator", backend)
	h := &handoff{
		desktop:            m.lane(desktopLane),
		ctx:                t.Context(),
		run:                op.takeoverRunKey(),
		id:                 "to_pip_1",
		kind:               "user_requested",
		status:             "pending",
		expires:            time.Now().Add(10 * time.Minute),
		done:               make(chan struct{}),
		page:               page,
		sessionID:          op.viewportSessionID,
		appName:            "Calculator",
		bundleID:           "com.apple.calculator",
		source:             liveViewportSourceDesktopWindow,
		allowBlindKeyboard: true,
	}
	b.mu.Lock()
	b.current = h
	b.mu.Unlock()

	callCmd := func(cmd takeoverCommand) *httptest.ResponseRecorder {
		return postBridge(b, "/browser-takeover", takeoverRequest{
			PhoneID:   "phone_1",
			SessionID: "sess_1",
			RoomID:    "room_1",
			ID:        h.id,
			Runs:      []takeoverRun{run},
			Command:   &cmd,
		}, true)
	}
	snapshotLog := func() ([]string, bool) {
		backend.mu.Lock()
		defer backend.mu.Unlock()
		out := append([]string(nil), backend.overlayLog...)
		backend.overlayLog = nil
		return out, backend.overlayState
	}

	// 1. DESKTOP_USER_ACTIVE fails before bringToFront -> overlay never hidden.
	w := callCmd(takeoverCommand{Action: "claim"})
	if w.Code != http.StatusConflict || decodeErrCode(t, w) != "DESKTOP_USER_ACTIVE" {
		t.Fatalf("busy claim = (%d, %s), want 409 DESKTOP_USER_ACTIVE", w.Code, w.Body.String())
	}
	if log, hidden := snapshotLog(); len(log) != 0 || hidden {
		t.Fatalf("busy claim touched overlay: log=%v hidden=%v", log, hidden)
	}

	// 2. bringToFront returning off-screen -> hides before bring, immediately restores on failure.
	backend.mu.Lock()
	backend.bringState = &desktopWindowProbe{Exists: true, OnScreen: false}
	backend.mu.Unlock()
	w = callCmd(takeoverCommand{Action: "claim", ForceForeground: true})
	if w.Code != http.StatusConflict || decodeErrCode(t, w) != "WINDOW_NOT_FRONT" {
		t.Fatalf("off-screen claim = (%d, %s), want 409 WINDOW_NOT_FRONT", w.Code, w.Body.String())
	}
	if log, hidden := snapshotLog(); hidden || len(log) != 3 || log[0] != "hide" || log[1] != "bring" || log[2] != "show" {
		t.Fatalf("failed claim overlay trace = (%v, hidden=%v), want [hide bring show], hidden=false", log, hidden)
	}

	// 3. Successful claim hides overlay BEFORE bringToFront and keeps it hidden across refocus.
	backend.mu.Lock()
	backend.bringState = nil
	backend.mu.Unlock()
	w = callCmd(takeoverCommand{Action: "claim", ForceForeground: true})
	if w.Code != http.StatusOK {
		t.Fatalf("claim = (%d, %s), want 200", w.Code, w.Body.String())
	}
	var claimResp struct {
		Lease string `json:"lease"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &claimResp)
	if log, hidden := snapshotLog(); !hidden || len(log) != 2 || log[0] != "hide" || log[1] != "bring" {
		t.Fatalf("successful claim overlay trace = (%v, hidden=%v), want [hide bring], hidden=true", log, hidden)
	}

	w = callCmd(takeoverCommand{Action: "refocus", Lease: claimResp.Lease})
	if w.Code != http.StatusOK {
		t.Fatalf("refocus = (%d, %s), want 200", w.Code, w.Body.String())
	}
	if log, hidden := snapshotLog(); !hidden || len(log) != 1 || log[0] != "bring" {
		t.Fatalf("refocus overlay trace = (%v, hidden=%v), want [bring], hidden=true", log, hidden)
	}

	// 4. 409B DESKTOP_LOCKED reverts to pending and restores overlay.
	backend.mu.Lock()
	backend.probeState.DesktopLocked = true
	backend.mu.Unlock()
	w = callCmd(takeoverCommand{Action: "frame", Lease: claimResp.Lease})
	if w.Code != http.StatusConflict || decodeErrCode(t, w) != "DESKTOP_LOCKED" {
		t.Fatalf("locked frame = (%d, %s), want 409 DESKTOP_LOCKED", w.Code, w.Body.String())
	}
	if log, hidden := snapshotLog(); hidden || len(log) != 1 || log[0] != "show" {
		t.Fatalf("409B restore trace = (%v, hidden=%v), want [show], hidden=false", log, hidden)
	}

	// 5. Unlock, re-claim, and return -> hides then restores cleanly.
	backend.mu.Lock()
	backend.probeState.DesktopLocked = false
	backend.mu.Unlock()
	w = callCmd(takeoverCommand{Action: "claim", ForceForeground: true})
	if w.Code != http.StatusOK {
		t.Fatalf("re-claim = (%d, %s), want 200", w.Code, w.Body.String())
	}
	_ = json.Unmarshal(w.Body.Bytes(), &claimResp)
	_, _ = snapshotLog()
	w = callCmd(takeoverCommand{Action: "return", Lease: claimResp.Lease})
	if w.Code != http.StatusOK {
		t.Fatalf("return = (%d, %s), want 200", w.Code, w.Body.String())
	}
	if log, hidden := snapshotLog(); hidden || len(log) != 1 || log[0] != "show" {
		t.Fatalf("return restore trace = (%v, hidden=%v), want [show], hidden=false", log, hidden)
	}
}
