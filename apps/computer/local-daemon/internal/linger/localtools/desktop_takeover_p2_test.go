package localtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/color"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
)

type fakeDesktopWindowBackend struct {
	mu          sync.Mutex
	busy        bool
	probeState  desktopWindowProbe
	probeErr    error
	bringState  *desktopWindowProbe
	bringErr    error
	frameJPEG   []byte
	frameW      int
	frameH      int
	frameErr    error
	injectFn    func(req desktopWindowInjectReq) (desktopWindowInjectOutcome, error)
	bringCalls  int
	injectCalls []desktopWindowInjectReq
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

func TestRequestTakeoverPermissionTargetAndEverydayBrowserIsolation(t *testing.T) {
	origEveryday := everydayChromePID
	origLookupApp := lookupPIDAppInfo
	origLookupStart := lookupPIDStart
	origOwner := lookupWindowOwnerPID
	t.Cleanup(func() {
		everydayChromePID = origEveryday
		lookupPIDAppInfo = origLookupApp
		lookupPIDStart = origLookupStart
		lookupWindowOwnerPID = origOwner
	})

	const (
		pidSettings   = 41001
		pidUnapproved = 41002
		pidApproved   = 41003
		pidChrome     = 41004
	)
	everydayChromePID = func(context.Context) (int, string, error) {
		return pidChrome, "/Applications/Google Chrome.app", nil
	}
	lookupPIDStart = func(context.Context, int) (string, error) { return "Mon Dec 28 10:00:00 2026", nil }
	lookupPIDAppInfo = func(_ context.Context, pid int) (string, string, bool) {
		switch pid {
		case pidSettings:
			return "com.apple.systempreferences", "System Settings", true
		case pidUnapproved:
			return "com.example.unapproved", "UnapprovedApp", true
		case pidApproved:
			return "com.apple.calculator", "Calculator", true
		case pidChrome:
			return "com.google.Chrome", "Google Chrome", true
		default:
			return "", "", false
		}
	}
	lookupWindowOwnerPID = func(_ context.Context, wid int) (int, bool, error) {
		switch wid {
		case 8001:
			return pidSettings, true, nil
		case 8002:
			return pidUnapproved, true, nil
		case 8003:
			return pidApproved, true, nil
		case 8004:
			return pidChrome, true, nil
		default:
			return 0, false, nil
		}
	}

	_, m, op, _ := testLiveViewportFixture(t)
	backend := &fakeDesktopWindowBackend{
		probeState: desktopWindowProbe{
			Exists:       true,
			OnScreen:     true,
			Bounds:       desktopWindowBounds{X: 0, Y: 0, Width: 400, Height: 300},
			FrontAllowed: true,
		},
	}
	m.desktopTakeoverBackendFn = func() desktopWindowBackend { return backend }

	// 1. Browser URL request_takeover resolves as AppAgnostic and is allowed by Reviewer.
	browserTarget := op.resolveAppTarget(t.Context(), "request_takeover", json.RawMessage(`{"kind":"user_requested","url":"https://example.com/auth"}`))
	if browserTarget == nil || !browserTarget.AppAgnostic || browserTarget.DenyReason != "" {
		t.Fatalf("browser URL request_takeover target = %+v, want AppAgnostic=true", browserTarget)
	}
	askReq := &takeoverAskRequester{}
	reviewer := &permission.Reviewer{
		Requester:            askReq,
		ApprovedComputerApps: map[string]bool{"com.apple.calculator": true},
		ResolveComputerTarget: func(ctx context.Context, toolName, input string) *permission.Desktop {
			return op.resolveAppTarget(ctx, strings.TrimPrefix(toolName, "mcp__computer__"), json.RawMessage(input))
		},
	}
	verdict := reviewer.Review(t.Context(), permission.Request{
		Action: permission.Action{
			Tool:  "mcp__computer__request_takeover",
			Input: `{"kind":"user_requested","url":"https://example.com/auth"}`,
		},
	})
	if verdict.Decision != permission.Allow {
		t.Fatalf("browser URL request_takeover verdict = %+v, want Allow", verdict)
	}

	if runtime.GOOS == "darwin" {
		// 2. Protected macOS app (System Settings) MUST be denied without asking.
		verdict = reviewer.Review(t.Context(), permission.Request{
			Action: permission.Action{
				Tool:  "mcp__computer__request_takeover",
				Input: `{"kind":"user_requested","pid":41001,"window_id":8001}`,
			},
		})
		if verdict.Decision != permission.Deny {
			t.Fatalf("protected app request_takeover verdict = %+v, want Deny", verdict)
		}

		// 3. Unapproved macOS app MUST hit remote permission review (never silently Allow).
		verdict = reviewer.Review(t.Context(), permission.Request{
			Action: permission.Action{
				Tool:  "mcp__computer__request_takeover",
				Input: `{"kind":"user_requested","pid":41002,"window_id":8002}`,
			},
		})
		if askReq.calls != 1 || verdict.Decision == permission.Allow {
			t.Fatalf("unapproved app request_takeover verdict = %+v (askCalls=%d), want remote review prompt (not Allow)", verdict, askReq.calls)
		}

		// 4. Approved macOS app MUST be Allowed.
		verdict = reviewer.Review(t.Context(), permission.Request{
			Action: permission.Action{
				Tool:  "mcp__computer__request_takeover",
				Input: `{"kind":"user_requested","pid":41003,"window_id":8003}`,
			},
		})
		if verdict.Decision != permission.Allow {
			t.Fatalf("approved app request_takeover verdict = %+v, want Allow", verdict)
		}

		// 5. Running everyday Chrome PID MUST be Denied by permission review AND rejected by offerDesktopWindowTakeover.
		verdict = reviewer.Review(t.Context(), permission.Request{
			Action: permission.Action{
				Tool:  "mcp__computer__request_takeover",
				Input: `{"kind":"user_requested","pid":41004,"window_id":8004}`,
			},
		})
		if verdict.Decision != permission.Deny {
			t.Fatalf("everyday Chrome request_takeover verdict = %+v, want Deny", verdict)
		}
		if _, ok := op.offerDesktopWindowTakeover(t.Context(), "user_requested", pidChrome, 8004, "Google Chrome", "com.google.Chrome"); ok {
			t.Fatal("offerDesktopWindowTakeover must reject running everyday Chrome PID")
		}
	}

	// 6. Protected macOS app MUST be rejected by offerDesktopWindowTakeover even if called directly.
	if _, ok := op.offerDesktopWindowTakeover(t.Context(), "user_requested", pidSettings, 8001, "", ""); ok {
		t.Fatal("offerDesktopWindowTakeover must reject protected macOS app")
	}
}

type takeoverAskRequester struct {
	calls int
}

func (r *takeoverAskRequester) Request(_ string, _ map[string]any, respond func(json.RawMessage) error) error {
	r.calls++
	return respond(json.RawMessage(`{"decision":"deny","message":"denied by test"}`))
}

func (r *takeoverAskRequester) Forget(string) {}

func TestDecisionSettlePreservesPendingDesktopCardOn409Conflict(t *testing.T) {
	b, m, op, run := testLiveViewportFixture(t)
	backend := &fakeDesktopWindowBackend{
		probeState: desktopWindowProbe{DesktopLocked: true},
	}
	m.desktopTakeoverBackendFn = func() desktopWindowBackend { return backend }
	page := newDesktopWindowTakeoverPage(420, 9001, "Calculator", "com.apple.calculator", backend)
	h := &handoff{
		desktop:            m.lane(desktopLane),
		ctx:                t.Context(),
		run:                op.takeoverRunKey(),
		id:                 "to_settle_1",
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

	settle := func() *httptest.ResponseRecorder {
		return postBridge(b, "/browser-takeover/decision-settle", takeoverDecisionSettleRequest{
			ID:     h.id,
			RunID:  run.RunID,
			Action: "return",
		}, true)
	}

	// 1. Locked computer -> 409 Conflict; card MUST remain pending (never lost).
	w := settle()
	if w.Code != http.StatusConflict {
		t.Fatalf("decision-settle while locked = (%d, %s), want 409", w.Code, w.Body.String())
	}
	b.mu.Lock()
	st := h.status
	b.mu.Unlock()
	if st != "pending" {
		t.Fatalf("handoff status after locked decision-settle = %q, want pending", st)
	}

	// 2. Missing accessibility permission -> 409 Conflict; card MUST remain pending.
	backend.mu.Lock()
	backend.probeState = desktopWindowProbe{Exists: true, PermissionDenied: true}
	backend.mu.Unlock()
	w = settle()
	if w.Code != http.StatusConflict {
		t.Fatalf("decision-settle without accessibility = (%d, %s), want 409", w.Code, w.Body.String())
	}
	b.mu.Lock()
	st = h.status
	b.mu.Unlock()
	if st != "pending" {
		t.Fatalf("handoff status after permission-denied decision-settle = %q, want pending", st)
	}

	// 3. Unlock + restore window -> decision-settle succeeds with 200 returned.
	backend.mu.Lock()
	backend.probeState = desktopWindowProbe{
		Exists:       true,
		OnScreen:     true,
		Bounds:       desktopWindowBounds{X: 0, Y: 0, Width: 400, Height: 300},
		FrontAllowed: true,
	}
	backend.mu.Unlock()
	w = settle()
	if w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte(`"returned"`)) {
		t.Fatalf("decision-settle after unlock = (%d, %s), want 200 returned", w.Code, w.Body.String())
	}
}

func TestOfferRequestTakeoverDesktopWindowCoverNoLaneHoldAndBusyMutex(t *testing.T) {
	origEveryday := everydayChromePID
	everydayChromePID = func(context.Context) (int, string, error) { return 0, "", nil }
	t.Cleanup(func() { everydayChromePID = origEveryday })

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

func TestResolveRequestTakeoverDeterministicAndConsistent(t *testing.T) {
	origEveryday := everydayChromePID
	everydayChromePID = func(context.Context) (int, string, error) { return 0, "", nil }
	t.Cleanup(func() { everydayChromePID = origEveryday })

	_, m, op, _ := testLiveViewportFixture(t)

	// 1a. Active desktop viewport snapshot wins consistently for both review & execution.
	m.recordComputerUseWindow(op, 900, "com.apple.systempreferences", "System Settings", 100)
	m.recordComputerUseWindow(op, 502, "com.apple.Notes", "Notes", 9000)
	m.recordComputerUseWindow(op, 501, "com.apple.calculator", "Calculator", 3000)
	m.recordComputerUseWindow(op, 503, "com.apple.TextEdit", "TextEdit", 6000)

	if res := op.resolveRequestTakeover(t.Context(), map[string]any{"kind": "user_requested"}); res.mode != "desktop" || res.pid != 503 || res.windowID != 6000 {
		t.Fatalf("active viewport resolveRequestTakeover = %+v, want TextEdit (6000)", res)
	}

	// 1b. Without an active desktop viewport snapshot, multiple tracked windows
	//     deterministically select the lowest non-protected windowID across both
	//     resolveRequestTakeoverTarget (permission review) and resolveRequestTakeover.
	op.mu.Lock()
	op.viewportSource = ""
	op.viewportPID = 0
	op.viewportWindowID = 0
	op.mu.Unlock()

	for i := 0; i < 32; i++ {
		res := op.resolveRequestTakeover(t.Context(), map[string]any{"kind": "user_requested"})
		if res.mode != "desktop" || res.pid != 501 || res.windowID != 3000 || res.bundleID != "com.apple.calculator" {
			t.Fatalf("iter %d resolveRequestTakeover = %+v, want lowest non-protected windowID 3000 (Calculator)", i, res)
		}
		target := op.resolveRequestTakeoverTarget(t.Context(), map[string]any{"kind": "user_requested"})
		if target == nil || target.BundleID != "com.apple.calculator" || target.AppAgnostic {
			t.Fatalf("iter %d resolveRequestTakeoverTarget = %+v, want Calculator", i, target)
		}
	}

	// 2. Partial explicit desktop args (pid XOR window_id) are rejected with
	//    COMPUTER_TARGET_REQUIRED and never fall through to URL or tracked windows.
	for _, payload := range []map[string]any{
		{"kind": "user_requested", "pid": float64(501)},
		{"kind": "user_requested", "window_id": float64(3000)},
		{"kind": "user_requested", "pid": float64(501), "url": "https://example.com"},
	} {
		res := op.resolveRequestTakeover(t.Context(), payload)
		if res.denyCode != "COMPUTER_TARGET_REQUIRED" || res.mode != "" {
			t.Fatalf("partial payload %v -> %+v, want denyCode=COMPUTER_TARGET_REQUIRED", payload, res)
		}
		target := op.resolveRequestTakeoverTarget(t.Context(), payload)
		if target == nil || target.DenyCode != "COMPUTER_TARGET_REQUIRED" {
			t.Fatalf("partial payload %v review target = %+v, want COMPUTER_TARGET_REQUIRED", payload, target)
		}
	}

	// 3. Browser viewport with cleared current() (e.g. right after observe return/release)
	//    never falls through to tracked desktop windows or grants AppAgnostic approval.
	op.recordViewportAgentBrowser(&nativeBrowser{}, nil)
	op.pages.setReturnedTarget("target-returned-1", "https://example.com")
	res := op.resolveRequestTakeover(t.Context(), map[string]any{"kind": "user_requested"})
	if res.mode != "" {
		t.Fatalf("browser viewport with empty current() resolved to %+v, want empty (no desktop fallthrough)", res)
	}
	if target := op.resolveRequestTakeoverTarget(t.Context(), map[string]any{"kind": "user_requested"}); target != nil {
		t.Fatalf("browser viewport with empty current() review target = %+v, want nil", target)
	}
}

func TestUserChromeUserRequestedCancelDoesNotLockOutAndReportsBusy(t *testing.T) {
	b, m, op, run := testLiveViewportFixture(t)
	jpg := makeTestJPEG(t, 400, 300, color.RGBA{R: 15, G: 90, B: 200, A: 255})
	m.captureLiveViewportFrameFn = func(context.Context, *operation, liveViewportCaptureSpec) ([]byte, int, int, error) {
		return jpg, 400, 300, nil
	}
	client, _ := newTestMCPClient(t, func(string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	})
	ucSession := &userChromeSession{client: client}
	chrome := &browserConnection{BrowserExecutable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
	op.browser = client
	op.userChromeSession = ucSession
	op.pages.observe(json.RawMessage(`{"content":[{"type":"text","text":"### Page\n- Page URL: https://example.com/settings\n- Page Title: Settings\n"}]}`))
	op.recordViewportUserChromeSession(chrome, ucSession)

	done := make(chan json.RawMessage, 1)
	go func() {
		res, ok := op.offerRequestTakeover(t.Context(), json.RawMessage(`{"kind":"user_requested"}`))
		if !ok {
			done <- nil
			return
		}
		done <- res
	}()

	var publishedID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		if b.current != nil && b.current.status == "pending" {
			publishedID = b.current.id
		}
		b.mu.Unlock()
		if publishedID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if publishedID == "" {
		t.Fatal("user_chrome offerRequestTakeover did not publish pending handoff")
	}

	// Concurrent request_takeover while occupied must return TAKEOVER_BUSY.
	busyRes, ok := op.offerRequestTakeover(t.Context(), json.RawMessage(`{"kind":"user_requested"}`))
	if !ok || !bytes.Contains(busyRes, []byte("TAKEOVER_BUSY")) {
		t.Fatalf("occupied user_chrome offerRequestTakeover = (%v, %s), want TAKEOVER_BUSY", ok, busyRes)
	}

	// Cancelling a user_requested handoff must NOT set op.takeoverStopped or op.chromeBlocked.
	cw := postBridge(b, "/browser-takeover", takeoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: publishedID, Runs: []takeoverRun{run},
		Command: &takeoverCommand{Action: "cancel"},
	}, true)
	if cw.Code != http.StatusOK {
		t.Fatalf("cancel pending user_chrome takeover = (%d, %s), want 200", cw.Code, cw.Body.String())
	}
	select {
	case res := <-done:
		if !bytes.Contains(res, []byte(`"takeover":"cancelled"`)) {
			t.Fatalf("cancelled user_chrome result = %s, want takeover=cancelled", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for cancelled user_chrome offerRequestTakeover")
	}
	op.mu.Lock()
	stopped := op.takeoverStopped
	blocked := op.chromeBlocked
	op.mu.Unlock()
	if stopped || blocked != "" {
		t.Fatalf("user_requested cancel poisoned browser state: takeoverStopped=%v chromeBlocked=%q", stopped, blocked)
	}
}

type blockingClaim409BPage struct {
	entered chan struct{}
	release chan struct{}
}

func (p *blockingClaim409BPage) frame(context.Context) (takeoverFrame, error) {
	return takeoverFrame{}, nil
}

func (p *blockingClaim409BPage) input(context.Context, string, float64, float64, float64, float64, string) error {
	return nil
}

func (p *blockingClaim409BPage) validate(context.Context) error { return nil }

func (p *blockingClaim409BPage) claim(context.Context, bool) error {
	close(p.entered)
	<-p.release
	return newTakeoverReleaseErr("DESKTOP_LOCKED", "Your computer is locked; unlock it and retry")
}

func TestApplyClaim409BDoesNotResurrectTerminatedHandoff(t *testing.T) {
	b, m, op, run := testLiveViewportFixture(t)
	page := &blockingClaim409BPage{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	h := &handoff{
		desktop:   m.lane(desktopLane),
		ctx:       t.Context(),
		run:       op.takeoverRunKey(),
		id:        "to_claim_race_1",
		kind:      "user_requested",
		status:    "pending",
		expires:   time.Now().Add(10 * time.Minute),
		done:      make(chan struct{}),
		page:      page,
		sessionID: op.viewportSessionID,
		appName:   "Calculator",
		bundleID:  "com.apple.calculator",
		source:    liveViewportSourceDesktopWindow,
	}
	b.mu.Lock()
	b.current = h
	b.mu.Unlock()

	claimDone := make(chan int, 1)
	go func() {
		w := postBridge(b, "/browser-takeover", takeoverRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: h.id, Runs: []takeoverRun{run},
			Command: &takeoverCommand{Action: "claim"},
		}, true)
		claimDone <- w.Code
	}()

	<-page.entered
	// Concurrently terminate the handoff (e.g. Run stopped) while cp.claim is in flight.
	b.revoke()
	close(page.release)

	select {
	case code := <-claimDone:
		if code != http.StatusGone {
			t.Fatalf("claim after concurrent termination returned %d, want 410", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for claim response")
	}

	b.mu.Lock()
	gotStatus := h.status
	gotPage := h.page
	b.mu.Unlock()
	if gotStatus == "pending" || gotStatus == "controlled" || gotPage != nil {
		t.Fatalf("handoff resurrected: status=%q page=%v, want terminal/nil", gotStatus, gotPage)
	}
	// Calling lifecycleSnapshot and revoke again must not panic (no double-close of h.done).
	_ = b.lifecycleSnapshot(0, false)
	b.revoke()
}

func TestRequestTakeoverAllowsOnceAlwaysApprovalAndReadsOnlyWindow(t *testing.T) {
	origEveryday := everydayChromePID
	origLookupApp := lookupPIDAppInfo
	origLookupStart := lookupPIDStart
	origOwner := lookupWindowOwnerPID
	t.Cleanup(func() {
		everydayChromePID = origEveryday
		lookupPIDAppInfo = origLookupApp
		lookupPIDStart = origLookupStart
		lookupWindowOwnerPID = origOwner
	})
	everydayChromePID = func(context.Context) (int, string, error) { return 0, "", nil }
	lookupPIDStart = func(context.Context, int) (string, error) { return "Mon Dec 28 10:00:00 2026", nil }

	// 1. macOS explicit (pid, wid) approved via "once"/"always" (not in ApprovedComputerApps
	//    and not yet tracked in op.reads or computerUseWindows) resolves and publishes.
	const (
		pidOnceApp = 42001
		widOnceApp = 9101
	)
	lookupPIDAppInfo = func(_ context.Context, pid int) (string, string, bool) {
		if pid == pidOnceApp {
			return "com.example.onceapp", "OnceApp", true
		}
		return "", "", false
	}
	lookupWindowOwnerPID = func(_ context.Context, wid int) (int, bool, error) {
		if wid == widOnceApp {
			return pidOnceApp, true, nil
		}
		return 0, false, nil
	}

	b, m, op, run := testLiveViewportFixture(t)
	jpg := makeTestJPEG(t, 400, 300, color.RGBA{R: 30, G: 120, B: 200, A: 255})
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
	m.desktopTakeoverBackendFn = func() desktopWindowBackend { return backend }

	done := make(chan json.RawMessage, 1)
	go func() {
		res, ok := op.offerRequestTakeover(t.Context(), json.RawMessage(`{"kind":"user_requested","pid":42001,"window_id":9101}`))
		if !ok {
			done <- nil
			return
		}
		done <- res
	}()

	var publishedID, publishedApp, publishedBundle string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		if b.current != nil && b.current.status == "pending" {
			publishedID = b.current.id
			publishedApp = b.current.appName
			publishedBundle = b.current.bundleID
		}
		b.mu.Unlock()
		if publishedID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if publishedID == "" {
		t.Fatal("offerRequestTakeover did not publish once/always approved explicit desktop window")
	}
	if publishedApp != "OnceApp" || publishedBundle != "com.example.onceapp" {
		t.Fatalf("published metadata = (%q, %q), want (OnceApp, com.example.onceapp)", publishedApp, publishedBundle)
	}
	_ = postBridge(b, "/browser-takeover", takeoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: publishedID, Runs: []takeoverRun{run},
		Command: &takeoverCommand{Action: "cancel"},
	}, true)
	select {
	case res := <-done:
		if !bytes.Contains(res, []byte(`"takeover":"cancelled"`)) {
			t.Fatalf("cancelled result = %s, want takeover=cancelled", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for offerRequestTakeover return")
	}

	// 2. Non-darwin / Windows read-tracked window recorded only in op.reads (not in
	//    computerUseWindows or viewportSnapshot) resolves via op.reads.hasWindow.
	const (
		pidWinRead = 42002
		widWinRead = 9102
	)
	op.reads.observe(json.RawMessage(`{"content":[{"type":"text","text":"window_id=9102 pid=42002\n- [1] Button OK"}],"structuredContent":{"snapshot_id":"snap_win_read_1"}}`))
	res := op.resolveRequestTakeover(t.Context(), map[string]any{
		"kind":      "user_requested",
		"pid":       float64(pidWinRead),
		"window_id": float64(widWinRead),
	})
	if res.mode != "desktop" || res.pid != pidWinRead || res.windowID != widWinRead || res.denyCode != "" {
		t.Fatalf("reads-only resolveRequestTakeover = %+v, want desktop (%d, %d)", res, pidWinRead, widWinRead)
	}
}

func TestDesktopTakeoverMetadataNotOverwrittenByUnrelatedSnapshotOrChromeDefault(t *testing.T) {
	b, m, op, run := testLiveViewportFixture(t)
	// Operation was previously observing an unrelated browser viewport.
	op.recordViewportAgentBrowser(&nativeBrowser{}, nil)
	h := &handoff{
		desktop:   m.lane(desktopLane),
		ctx:       t.Context(),
		run:       op.takeoverRunKey(),
		id:        "to_meta_1",
		kind:      "user_requested",
		status:    "pending",
		expires:   time.Now().Add(10 * time.Minute),
		done:      make(chan struct{}),
		sessionID: op.viewportSessionID,
		appName:   "Calculator",
		bundleID:  "com.apple.calculator",
		source:    liveViewportSourceDesktopWindow,
	}
	b.mu.Lock()
	b.current = h
	b.mu.Unlock()

	resp := b.resolveViewportState(liveViewportRequest{Runs: []takeoverRun{run}, includeDesktopFields: true})
	if resp.Viewport == nil || resp.Viewport.Takeover == nil {
		t.Fatalf("expected active takeover viewport, got %+v", resp)
	}
	if resp.Viewport.AppName != "Calculator" || resp.Viewport.BundleID != "com.apple.calculator" {
		t.Fatalf("viewport metadata = (%q, %q), want Calculator / com.apple.calculator", resp.Viewport.AppName, resp.Viewport.BundleID)
	}
	if resp.Viewport.Takeover.AppName != "Calculator" || resp.Viewport.Takeover.BundleID != "com.apple.calculator" {
		t.Fatalf("takeover metadata = (%q, %q), want Calculator / com.apple.calculator", resp.Viewport.Takeover.AppName, resp.Viewport.Takeover.BundleID)
	}

	// Empty appName/bundleID on a Windows desktop_window handoff must default to
	// "Desktop" / "" instead of "Google Chrome" / "com.google.Chrome".
	b.mu.Lock()
	h.appName = ""
	h.bundleID = ""
	b.mu.Unlock()

	resp = b.resolveViewportState(liveViewportRequest{Runs: []takeoverRun{run}, includeDesktopFields: true})
	if resp.Viewport.AppName != "Desktop" || resp.Viewport.BundleID != "" {
		t.Fatalf("empty desktop_window viewport metadata = (%q, %q), want (Desktop, \"\")", resp.Viewport.AppName, resp.Viewport.BundleID)
	}
	if resp.Viewport.Takeover.AppName != "Desktop" || resp.Viewport.Takeover.BundleID != "" {
		t.Fatalf("empty desktop_window takeover metadata = (%q, %q), want (Desktop, \"\")", resp.Viewport.Takeover.AppName, resp.Viewport.Takeover.BundleID)
	}
	snap := b.lifecycleSnapshot(0, false)
	if snap.Active == nil || snap.Active.AppName != "Desktop" || snap.Active.BundleID != "" {
		t.Fatalf("empty desktop_window lifecycle metadata = %+v, want (Desktop, \"\")", snap.Active)
	}
}
