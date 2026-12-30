package localtools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
)

func makeTestJPEG(t *testing.T, width, height int, fill color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, fill)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode test jpeg: %v", err)
	}
	return buf.Bytes()
}

func testLiveViewportFixture(t *testing.T) (*takeoverBridge, *Manager, *operation, takeoverRun) {
	t.Helper()
	journal, err := openJournal(filepath.Join(t.TempDir(), "journal.json"))
	if err != nil {
		t.Fatalf("open test journal: %v", err)
	}
	m := &Manager{
		goos:       "darwin",
		journal:    journal,
		operations: map[*operation]bool{},
	}
	b := &takeoverBridge{
		manager: m,
		secret:  "0123456789abcdef0123456789abcdef",
	}
	m.takeover = b
	run := takeoverRun{
		RunID:        "run_1",
		ContextKey:   `["meta","agent_1","room","room_1"]`,
		TenantID:     "tenant_1",
		OwnerActorID: "actor_owner",
		ComputerID:   "comp_1",
		AgentID:      "agent_1",
		AgentActorID: "actor_agent_1",
		TaskID:       "task_1",
	}
	gate := newPauseGate(10 * time.Minute)
	t.Cleanup(gate.Close)
	opCtx, opCancel := context.WithCancel(t.Context())
	t.Cleanup(opCancel)
	op := &operation{
		manager: m,
		ctx:     opCtx,
		cancel:  opCancel,
		spec: provider.OperationSpec{
			ExecutionRunRef: run.RunID,
			ScopeID:         run.ContextKey,
			TenantID:        run.TenantID,
			OwnerActorID:    run.OwnerActorID,
			ComputerID:      run.ComputerID,
			AgentID:         run.AgentID,
		},
		label:               "linger-op-1",
		pauseGate:           gate,
		viewportSessionID:   "vp_test_1",
		viewportCaptureSlot: make(chan struct{}, 1),
	}
	m.operations[op] = true
	return b, m, op, run
}

func postBridge(b *takeoverBridge, path string, body any, auth bool) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	if auth {
		req.Header.Set("Authorization", "Bearer "+b.secret)
	}
	if path == "/browser-takeover" {
		req.Header.Set("X-Takeover-Has-Cover", "1")
	}
	if path == "/browser-takeover" || path == "/live-viewport" {
		req.Header.Set("X-Takeover-Desktop-Fields", "1")
	}
	w := httptest.NewRecorder()
	b.ServeHTTP(w, req)
	return w
}

func TestLiveViewportDiscoveryZeroCaptureOverhead(t *testing.T) {
	t.Parallel()
	b, m, op, run := testLiveViewportFixture(t)
	var captureCalls atomic.Int32
	m.captureLiveViewportFrameFn = func(_ context.Context, _ *operation, _ liveViewportCaptureSpec) ([]byte, int, int, error) {
		captureCalls.Add(1)
		return makeTestJPEG(t, 640, 400, color.RGBA{R: 30, G: 90, B: 180, A: 255}), 640, 400, nil
	}

	req := liveViewportRequest{
		PhoneID:   "phone_1",
		SessionID: "sess_1",
		RoomID:    "room_1",
		Runs:      []takeoverRun{run},
	}

	// Missing auth must be rejected.
	if w := postBridge(b, "/live-viewport", req, false); w.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated status = %d, want 403", w.Code)
	}

	// Operation with no desktop or browser activity returns viewport=null and zero captures.
	w := postBridge(b, "/live-viewport", req, true)
	if w.Code != http.StatusOK {
		t.Fatalf("idle discovery status = %d, want 200", w.Code)
	}
	var idleResp liveViewportResponse
	if err := json.Unmarshal(w.Body.Bytes(), &idleResp); err != nil {
		t.Fatalf("decode idle response: %v", err)
	}
	if idleResp.Viewport != nil || len(idleResp.Viewports) != 0 {
		t.Fatalf("expected nil viewport and empty viewports when idle, got %+v", idleResp)
	}

	// Activate desktop window + sanitized summary.
	m.recordComputerUseWindow(op, 420, "com.apple.Notes", "Notes", 9001)
	op.setViewportSummary(sanitizeProgressSummary("Searching notes for travel itinerary"))

	w = postBridge(b, "/live-viewport", req, true)
	if w.Code != http.StatusOK {
		t.Fatalf("active discovery status = %d, want 200", w.Code)
	}
	var resp liveViewportResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode active response: %v", err)
	}
	if resp.Viewport == nil || len(resp.Viewports) != 1 {
		t.Fatalf("expected 1 active viewport, got %+v", resp)
	}
	v := resp.Viewport
	wantCanTakeover := desktopWindowTakeoverSupported()
	if v.Mode != "observing" || v.SessionID != "vp_test_1" || v.RunID != "run_1" || v.TaskID != "task_1" ||
		v.AgentActorID != "actor_agent_1" || v.Source != "desktop_window" || v.AppName != "Notes" ||
		v.BundleID != "com.apple.Notes" || v.Summary != "Searching notes for travel itinerary" ||
		v.Paused || v.PauseBudgetRemainingSec != 600 || !v.CanPause || !v.CanObserveFrame ||
		v.CanTakeover != wantCanTakeover || v.AllowBlindKeyboard != wantCanTakeover {
		t.Fatalf("unexpected viewport state: %+v", v)
	}
	if got := captureCalls.Load(); got != 0 {
		t.Fatalf("discovery triggered %d frame captures, want 0", got)
	}

	// Takeover handoff preempts observing mode while preserving sessionId.
	b.mu.Lock()
	b.current = &handoff{
		ctx:     t.Context(),
		run:     normalizeRunKey(run),
		id:      "tk_1",
		origin:  "https://example.com",
		kind:    "login_required",
		status:  "pending",
		expires: time.Now().Add(5 * time.Minute),
		done:    make(chan struct{}),
	}
	b.mu.Unlock()

	w = postBridge(b, "/live-viewport", req, true)
	if w.Code != http.StatusOK {
		t.Fatalf("takeover discovery status = %d, want 200", w.Code)
	}
	var tkResp liveViewportResponse
	if err := json.Unmarshal(w.Body.Bytes(), &tkResp); err != nil {
		t.Fatalf("decode takeover response: %v", err)
	}
	if tkResp.Viewport == nil || len(tkResp.Viewports) != 1 || tkResp.Viewport.Mode != "takeover" || !tkResp.Viewport.CanTakeover ||
		tkResp.Viewport.CanObserveFrame || tkResp.Viewport.CanPause || tkResp.Viewport.SessionID != "vp_test_1" ||
		tkResp.Viewport.Takeover == nil || tkResp.Viewport.Takeover.ID != "tk_1" || tkResp.Viewport.Takeover.TaskID != "task_1" {
		t.Fatalf("unexpected takeover viewport state: %+v", tkResp.Viewport)
	}

	// Frame and control requests return 409 Conflict during takeover.
	frameReq := liveViewportFrameRequest{
		PhoneID:           "phone_1",
		SessionID:         "sess_1",
		RoomID:            "room_1",
		ViewportSessionID: "vp_test_1",
		Runs:              []takeoverRun{run},
	}
	if w := postBridge(b, "/live-viewport/frame", frameReq, true); w.Code != http.StatusConflict {
		t.Fatalf("frame during takeover status = %d, want 409", w.Code)
	}
	ctrlReq := liveViewportControlRequest{
		PhoneID:           "phone_1",
		SessionID:         "sess_1",
		RoomID:            "room_1",
		ViewportSessionID: "vp_test_1",
		Runs:              []takeoverRun{run},
		Action:            "pause",
	}
	if w := postBridge(b, "/live-viewport/control", ctrlReq, true); w.Code != http.StatusConflict {
		t.Fatalf("control during takeover status = %d, want 409", w.Code)
	}

	// Closing the operation clears discovery and turns session requests into 410 Gone.
	b.mu.Lock()
	b.current = nil
	b.mu.Unlock()
	op.mu.Lock()
	op.closing = true
	op.mu.Unlock()

	w = postBridge(b, "/live-viewport", req, true)
	var closedResp liveViewportResponse
	_ = json.Unmarshal(w.Body.Bytes(), &closedResp)
	if closedResp.Viewport != nil {
		t.Fatalf("expected nil viewport after closing, got %+v", closedResp.Viewport)
	}
	if w := postBridge(b, "/live-viewport/frame", frameReq, true); w.Code != http.StatusGone {
		t.Fatalf("frame after close status = %d, want 410", w.Code)
	}
	if w := postBridge(b, "/live-viewport/control", ctrlReq, true); w.Code != http.StatusGone {
		t.Fatalf("control after close status = %d, want 410", w.Code)
	}
}

func TestLiveViewportFrameOnDemandETagResizeAndErrors(t *testing.T) {
	t.Parallel()
	b, m, op, run := testLiveViewportFixture(t)
	op.recordViewportUserChrome(&browserConnection{BrowserExecutable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"})

	frameA := makeTestJPEG(t, 1280, 720, color.RGBA{R: 12, G: 34, B: 56, A: 255})
	frameB := makeTestJPEG(t, 1280, 720, color.RGBA{R: 200, G: 100, B: 20, A: 255})
	var current atomic.Value
	current.Store(frameA)
	var failCapture atomic.Bool
	m.captureLiveViewportFrameFn = func(_ context.Context, _ *operation, spec liveViewportCaptureSpec) ([]byte, int, int, error) {
		if failCapture.Load() {
			return nil, 0, 0, errors.New("window minimized")
		}
		if spec.Source != liveViewportSourceUserChrome || spec.BundleID != "com.google.Chrome" {
			t.Errorf("unexpected capture spec: %+v", spec)
		}
		raw := current.Load().([]byte)
		return normalizeLiveViewportJPEG(raw, spec.MaxWidth, spec.Quality)
	}

	req := liveViewportFrameRequest{
		PhoneID:           "phone_1",
		SessionID:         "sess_1",
		RoomID:            "room_1",
		ViewportSessionID: "vp_test_1",
		Runs:              []takeoverRun{run},
		MaxWidth:          640,
		Quality:           70,
	}

	// First frame returns 200 image/jpeg downscaled to maxWidth=640 (640x360).
	w := postBridge(b, "/live-viewport/frame", req, true)
	if w.Code != http.StatusOK {
		t.Fatalf("first frame status = %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("Content-Type = %q, want image/jpeg", ct)
	}
	if w.Header().Get("X-Frame-Width") != "640" || w.Header().Get("X-Frame-Height") != "360" || w.Header().Get("X-Frame-Version") != "1" {
		t.Fatalf("unexpected frame headers: W=%q H=%q V=%q", w.Header().Get("X-Frame-Width"), w.Header().Get("X-Frame-Height"), w.Header().Get("X-Frame-Version"))
	}
	etag1 := w.Header().Get("ETag")
	if etag1 == "" {
		t.Fatal("missing ETag on frame response")
	}
	dim, err := jpeg.DecodeConfig(bytes.NewReader(w.Body.Bytes()))
	if err != nil || dim.Width != 640 || dim.Height != 360 {
		t.Fatalf("decoded jpeg = (%dx%d, %v), want 640x360", dim.Width, dim.Height, err)
	}

	// Identical frame with matching If-None-Match returns 304 with zero body.
	req.IfNoneMatch = etag1
	w = postBridge(b, "/live-viewport/frame", req, true)
	if w.Code != http.StatusNotModified || w.Body.Len() != 0 || w.Header().Get("ETag") != etag1 {
		t.Fatalf("If-None-Match 304 response = (%d, len=%d, etag=%q)", w.Code, w.Body.Len(), w.Header().Get("ETag"))
	}

	// Identical frame with matching sinceVersion also returns 304.
	req.IfNoneMatch = ""
	req.SinceVersion = 1
	w = postBridge(b, "/live-viewport/frame", req, true)
	if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Fatalf("sinceVersion 304 response = (%d, len=%d)", w.Code, w.Body.Len())
	}

	// Changed frame bumps version to 2 and returns 200 image/jpeg.
	current.Store(frameB)
	req.IfNoneMatch = etag1
	req.SinceVersion = 1
	w = postBridge(b, "/live-viewport/frame", req, true)
	if w.Code != http.StatusOK || w.Header().Get("X-Frame-Version") != "2" || w.Header().Get("ETag") == etag1 {
		t.Fatalf("changed frame response = (%d, V=%q, ETag=%q)", w.Code, w.Header().Get("X-Frame-Version"), w.Header().Get("ETag"))
	}

	// Transient capture failure returns 409 Conflict (never 404).
	failCapture.Store(true)
	if w := postBridge(b, "/live-viewport/frame", req, true); w.Code != http.StatusConflict {
		t.Fatalf("capture failure status = %d, want 409", w.Code)
	}

	// Unknown session returns 410 Gone (never 404).
	req.ViewportSessionID = "vp_unknown"
	if w := postBridge(b, "/live-viewport/frame", req, true); w.Code != http.StatusGone {
		t.Fatalf("unknown session status = %d, want 410", w.Code)
	}
}

func TestLiveViewportAgentBrowserReadOnlyCDP(t *testing.T) {
	t.Parallel()
	testJPEG := makeTestJPEG(t, 1200, 800, color.RGBA{R: 40, G: 160, B: 80, A: 255})
	var methodsMu sync.Mutex
	var methods []string
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	cdpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for {
			var req struct {
				ID        uint64          `json:"id"`
				SessionID string          `json:"sessionId"`
				Method    string          `json:"method"`
				Params    json.RawMessage `json:"params"`
			}
			if err := conn.ReadJSON(&req); err != nil {
				return
			}
			methodsMu.Lock()
			methods = append(methods, req.Method)
			methodsMu.Unlock()
			switch req.Method {
			case "Target.getTargets":
				_ = conn.WriteJSON(map[string]any{
					"id": req.ID,
					"result": map[string]any{
						"targetInfos": []map[string]any{
							{"type": "page", "targetId": "target_page_1", "url": "https://example.com/search"},
						},
					},
				})
			case "Target.attachToTarget":
				_ = conn.WriteJSON(map[string]any{
					"id":     req.ID,
					"result": map[string]any{"sessionId": "cdp_ro_1"},
				})
			case "Page.captureScreenshot":
				_ = conn.WriteJSON(map[string]any{
					"id":        req.ID,
					"sessionId": req.SessionID,
					"result":    map[string]any{"data": base64.StdEncoding.EncodeToString(testJPEG)},
				})
			case "Target.detachFromTarget":
				_ = conn.WriteJSON(map[string]any{"id": req.ID, "result": map[string]any{}})
			default:
				t.Errorf("unexpected mutating/unsolicited CDP method %q", req.Method)
			}
		}
	}))
	defer cdpServer.Close()

	b, _, op, run := testLiveViewportFixture(t)
	wsURL := "ws" + strings.TrimPrefix(cdpServer.URL, "http")
	op.recordViewportAgentBrowser(&nativeBrowser{
		webSocketEndpoint: wsURL,
		done:              make(chan struct{}),
	}, nil)
	op.pages.setTargetID("target_page_1")

	w := postBridge(b, "/live-viewport/frame", liveViewportFrameRequest{
		PhoneID:           "phone_1",
		SessionID:         "sess_1",
		RoomID:            "room_1",
		ViewportSessionID: "vp_test_1",
		Runs:              []takeoverRun{run},
		MaxWidth:          600,
		Quality:           70,
	}, true)
	if w.Code != http.StatusOK {
		t.Fatalf("read-only CDP frame status = %d, want 200", w.Code)
	}
	if w.Header().Get("X-Frame-Width") != "600" || w.Header().Get("X-Frame-Height") != "400" {
		t.Fatalf("unexpected scaled dimensions: %sx%s", w.Header().Get("X-Frame-Width"), w.Header().Get("X-Frame-Height"))
	}
	methodsMu.Lock()
	joined := strings.Join(methods, ",")
	methodsMu.Unlock()
	if joined != "Target.getTargets,Target.attachToTarget,Page.captureScreenshot,Target.detachFromTarget" {
		t.Fatalf("unexpected CDP call sequence: %q", joined)
	}
	// While returnedID is still pending Agent resume, live-viewport frames must
	// return 409 Conflict instead of reattaching to the returned tab.
	op.pages.setReturnedTarget("target_page_1", "https://example.com")
	if w := postBridge(b, "/live-viewport/frame", liveViewportFrameRequest{
		PhoneID:           "phone_1",
		SessionID:         "sess_1",
		RoomID:            "room_1",
		ViewportSessionID: "vp_test_1",
		Runs:              []takeoverRun{run},
	}, true); w.Code != http.StatusConflict {
		t.Fatalf("frame while returnedID active status = %d, want 409", w.Code)
	}
	op.pages.setReturnedTarget("", "")
}

func TestLiveViewportControlPauseResumeAndBudget(t *testing.T) {
	t.Parallel()
	b, _, op, run := testLiveViewportFixture(t)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	op.pauseGate.now = func() time.Time { return now }
	op.recordViewportUserChrome(nil)

	ctrl := func(action string) *httptest.ResponseRecorder {
		return postBridge(b, "/live-viewport/control", liveViewportControlRequest{
			PhoneID:           "phone_1",
			SessionID:         "sess_1",
			RoomID:            "room_1",
			ViewportSessionID: "vp_test_1",
			Runs:              []takeoverRun{run},
			Action:            action,
		}, true)
	}

	// Invalid action returns 400.
	if w := ctrl("stop"); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid action status = %d, want 400", w.Code)
	}

	// Pause succeeds and reports full 600s budget.
	w := ctrl("pause")
	if w.Code != http.StatusOK {
		t.Fatalf("pause status = %d, want 200", w.Code)
	}
	var res liveViewportControlResponse
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode pause response: %v", err)
	}
	if !res.Paused || res.PauseBudgetRemainingSec != 600 {
		t.Fatalf("pause response = %+v, want paused=true, remaining=600", res)
	}

	// Advance 35s while paused -> idempotent pause returns 565s remaining.
	now = now.Add(35 * time.Second)
	w = ctrl("pause")
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if w.Code != http.StatusOK || !res.Paused || res.PauseBudgetRemainingSec != 565 {
		t.Fatalf("idempotent pause response = (%d, %+v), want (200, paused=true, remaining=565)", w.Code, res)
	}

	// Resume succeeds, bumps revision, preserves remaining budget.
	w = ctrl("resume")
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if w.Code != http.StatusOK || res.Paused || res.PauseBudgetRemainingSec != 565 || op.pauseGate.Revision() != 1 {
		t.Fatalf("resume response = (%d, %+v, rev=%d)", w.Code, res, op.pauseGate.Revision())
	}

	// Exhaust budget -> next pause returns 409 Conflict and does NOT enter paused state.
	op.pauseGate.mu.Lock()
	op.pauseGate.totalPaused = op.pauseGate.maxPause
	op.pauseGate.mu.Unlock()
	if w := ctrl("pause"); w.Code != http.StatusConflict {
		t.Fatalf("exhausted budget pause status = %d, want 409", w.Code)
	}
	if op.pauseGate.IsPaused() {
		t.Fatal("pauseGate must not enter paused state when budget is exhausted")
	}
}

func TestLiveViewportMultiAgentArrayAndOrdering(t *testing.T) {
	t.Parallel()
	b, m, op1, run1 := testLiveViewportFixture(t)
	run2 := takeoverRun{
		RunID:        "run_2",
		ContextKey:   `["meta","agent_2","room","room_1"]`,
		TenantID:     "tenant_1",
		OwnerActorID: "actor_owner",
		ComputerID:   "comp_1",
		AgentID:      "agent_2",
		AgentActorID: "actor_agent_2",
	}
	gate2 := newPauseGate(10 * time.Minute)
	t.Cleanup(gate2.Close)
	op2 := &operation{
		manager: m,
		spec: provider.OperationSpec{
			ExecutionRunRef: run2.RunID,
			ScopeID:         run2.ContextKey,
			TenantID:        run2.TenantID,
			OwnerActorID:    run2.OwnerActorID,
			ComputerID:      run2.ComputerID,
			AgentID:         run2.AgentID,
		},
		label:               "linger-op-2",
		pauseGate:           gate2,
		viewportSessionID:   "vp_test_2",
		viewportCaptureSlot: make(chan struct{}, 1),
	}
	m.operations[op2] = true
	m.captureLiveViewportFrameFn = func(_ context.Context, _ *operation, _ liveViewportCaptureSpec) ([]byte, int, int, error) {
		return makeTestJPEG(t, 640, 400, color.RGBA{R: 10, G: 20, B: 30, A: 255}), 640, 400, nil
	}

	m.recordComputerUseWindow(op1, 420, "com.apple.Notes", "Notes", 9001)
	time.Sleep(2 * time.Millisecond)
	m.recordComputerUseWindow(op2, 421, "com.apple.Safari", "Safari", 9002)

	w := postBridge(b, "/live-viewport", liveViewportRequest{
		PhoneID:   "phone_1",
		SessionID: "sess_1",
		RoomID:    "room_1",
		Runs:      []takeoverRun{run1, run2},
	}, true)
	if w.Code != http.StatusOK {
		t.Fatalf("multi-agent discovery status = %d, want 200", w.Code)
	}
	var resp liveViewportResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Viewports) != 2 || resp.Viewport == nil {
		t.Fatalf("expected 2 viewports, got %+v", resp)
	}
	if resp.Viewport.SessionID != "vp_test_2" || resp.Viewports[0].AgentActorID != "actor_agent_2" || resp.Viewports[1].AgentActorID != "actor_agent_1" {
		t.Fatalf("unexpected ordering: %+v", resp.Viewports)
	}

	// Active takeover on op1 jumps ahead of op2 while preserving op2 in viewports[1].
	b.mu.Lock()
	b.current = &handoff{
		ctx:       t.Context(),
		run:       normalizeRunKey(run1),
		id:        "tk_multi_1",
		origin:    "https://github.com",
		kind:      "login_required",
		status:    "pending",
		expires:   time.Now().Add(5 * time.Minute),
		done:      make(chan struct{}),
		sessionID: "vp_test_1",
		coverJPEG: makeTestJPEG(t, 640, 400, color.RGBA{R: 50, G: 60, B: 70, A: 255}),
	}
	b.mu.Unlock()

	w = postBridge(b, "/live-viewport", liveViewportRequest{
		PhoneID:   "phone_1",
		SessionID: "sess_1",
		RoomID:    "room_1",
		Runs:      []takeoverRun{run1, run2},
	}, true)
	var tkResp liveViewportResponse
	if err := json.Unmarshal(w.Body.Bytes(), &tkResp); err != nil {
		t.Fatalf("decode takeover multi response: %v", err)
	}
	if len(tkResp.Viewports) != 2 || tkResp.Viewport == nil {
		t.Fatalf("expected 2 viewports with takeover first, got %+v", tkResp)
	}
	if tkResp.Viewports[0].Mode != "takeover" || tkResp.Viewports[0].AgentActorID != "actor_agent_1" ||
		tkResp.Viewports[0].Takeover == nil || !tkResp.Viewports[0].Takeover.HasCover ||
		tkResp.Viewports[1].Mode != "observing" || tkResp.Viewports[1].AgentActorID != "actor_agent_2" {
		t.Fatalf("unexpected multi-agent takeover response: %+v", tkResp.Viewports)
	}
}

func TestOfferTakeoverReleasesDesktopLaneBeforeSlowCoverAndRejectsConcurrentOffer(t *testing.T) {
	t.Parallel()
	b, m, op1, run1 := testLiveViewportFixture(t)
	op1.ctx = t.Context()
	op1.nativeBrowser = &nativeBrowser{done: make(chan struct{})}

	run2 := run1
	run2.RunID = "run_2"
	run2.AgentID = "agent_2"
	run2.AgentActorID = "actor_agent_2"
	op2 := &operation{
		manager: m,
		ctx:     t.Context(),
		spec: provider.OperationSpec{
			ExecutionRunRef: run2.RunID,
			ScopeID:         run2.ContextKey,
			TenantID:        run2.TenantID,
			OwnerActorID:    run2.OwnerActorID,
			ComputerID:      run2.ComputerID,
			AgentID:         run2.AgentID,
		},
		label:               "linger-op-2",
		viewportSessionID:   "vp_test_2",
		viewportCaptureSlot: make(chan struct{}, 1),
		nativeBrowser:       &nativeBrowser{done: make(chan struct{})},
	}
	m.operations[op2] = true

	var pinCalls atomic.Int32
	coverStarted := make(chan struct{})
	releaseCover := make(chan struct{})
	coverBytes := makeTestJPEG(t, 640, 400, color.RGBA{R: 20, G: 80, B: 140, A: 255})

	m.pinTakeoverPageFn = func(_ context.Context, _ *operation, reportedURL string) (*takeoverPage, error) {
		pinCalls.Add(1)
		return &takeoverPage{origin: takeoverOrigin(reportedURL)}, nil
	}
	m.captureTakeoverCoverFn = func(ctx context.Context, _ *takeoverPage) ([]byte, int, int, error) {
		close(coverStarted)
		select {
		case <-releaseCover:
			return coverBytes, 640, 400, nil
		case <-ctx.Done():
			return nil, 0, 0, ctx.Err()
		}
	}

	args := json.RawMessage(`{"kind":"login_required","url":"https://github.com/login"}`)
	done1 := make(chan bool, 1)
	go func() {
		_, ok := op1.offerTakeover(t.Context(), args)
		done1 <- ok
	}()

	select {
	case <-coverStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cover capture to start")
	}

	// Another Agent must be able to acquire desktopLane immediately while cover
	// capture is still in flight.
	laneCtx, cancelLane := context.WithTimeout(t.Context(), 500*time.Millisecond)
	_, releaseLane, err := m.holdLane(laneCtx, desktopLane)
	cancelLane()
	if err != nil {
		t.Fatalf("desktopLane stayed blocked during slow cover capture: %v", err)
	}
	releaseLane()

	// A concurrent second offerTakeover must fail cleanly without overwriting
	// or pinning over the reserved slot.
	if _, ok := op2.offerTakeover(t.Context(), args); ok {
		t.Fatal("concurrent second offerTakeover unexpectedly succeeded")
	}
	if got := pinCalls.Load(); got != 1 {
		t.Fatalf("pinTakeoverPageFn called %d times, want 1", got)
	}

	close(releaseCover)
	deadline := time.Now().Add(3 * time.Second)
	var takeoverID string
	for time.Now().Before(deadline) {
		b.mu.Lock()
		if b.current != nil && b.current.status == "pending" {
			takeoverID = b.current.id
			hasCover := len(b.current.coverJPEG) > 0
			runID := b.current.run.RunID
			b.mu.Unlock()
			if runID != run1.RunID || !hasCover {
				t.Fatalf("published handoff mismatch: runID=%q hasCover=%v", runID, hasCover)
			}
			break
		}
		b.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	if takeoverID == "" {
		t.Fatal("timed out waiting for handoff to publish")
	}

	// Finish via cancel (avoids real CDP validate on stub takeoverPage).
	b.mu.Lock()
	if b.current == nil || b.current.id != takeoverID {
		b.mu.Unlock()
		t.Fatalf("handoff %q missing before cancel", takeoverID)
	}
	b.current.finish("cancelled")
	b.mu.Unlock()
	select {
	case ok := <-done1:
		if !ok {
			t.Fatal("offerTakeover returned ok=false")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for offerTakeover to exit")
	}
}

func TestTakeoverCoverIsolationSurvivesTimeoutAndOversizedFrame(t *testing.T) {
	t.Parallel()
	validJPEG := makeTestJPEG(t, 430, 680, color.RGBA{R: 40, G: 120, B: 200, A: 255})
	validB64 := base64.StdEncoding.EncodeToString(validJPEG)
	oversizedB64 := strings.Repeat("A", 9<<20)

	for _, tc := range []struct {
		name         string
		timeoutCover bool
	}{
		{"oversized_frame", false},
		{"read_timeout", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var connCount atomic.Int32
			upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
			cdpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				connIdx := connCount.Add(1)
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer func() { _ = conn.Close() }()
				for {
					var req struct {
						ID        uint64          `json:"id"`
						SessionID string          `json:"sessionId"`
						Method    string          `json:"method"`
						Params    json.RawMessage `json:"params"`
					}
					if err := conn.ReadJSON(&req); err != nil {
						return
					}
					// Connection #2 is captureCover's isolated ephemeral WebSocket.
					if connIdx == 2 && req.Method == "Page.captureScreenshot" {
						if tc.timeoutCover {
							time.Sleep(4 * time.Second)
							return
						}
						_ = conn.WriteJSON(map[string]any{
							"id":        req.ID,
							"sessionId": req.SessionID,
							"result":    map[string]any{"data": oversizedB64},
						})
						continue
					}
					switch req.Method {
					case "Target.getTargets":
						_ = conn.WriteJSON(map[string]any{
							"id": req.ID,
							"result": map[string]any{
								"targetInfos": []map[string]any{
									{"type": "page", "targetId": "target_page_1", "url": "https://github.com/login", "attached": true},
								},
							},
						})
					case "Target.attachToTarget":
						_ = conn.WriteJSON(map[string]any{
							"id":     req.ID,
							"result": map[string]any{"sessionId": "cdp_sess_iso"},
						})
					case "Target.detachFromTarget":
						_ = conn.WriteJSON(map[string]any{"id": req.ID, "result": map[string]any{}})
					case "Page.getFrameTree":
						_ = conn.WriteJSON(map[string]any{
							"id":        req.ID,
							"sessionId": req.SessionID,
							"result": map[string]any{
								"frameTree": map[string]any{
									"frame": map[string]any{
										"id":             "target_page_1",
										"loaderId":       "loader_1",
										"url":            "https://github.com/login",
										"securityOrigin": "https://github.com",
									},
								},
							},
						})
					case "Page.getLayoutMetrics":
						_ = conn.WriteJSON(map[string]any{
							"id":        req.ID,
							"sessionId": req.SessionID,
							"result": map[string]any{
								"cssVisualViewport": map[string]any{
									"clientWidth":  430,
									"clientHeight": 680,
									"pageX":        0,
									"pageY":        0,
									"scale":        1,
								},
								"cssContentSize": map[string]any{"width": 430},
							},
						})
					case "Performance.getMetrics":
						_ = conn.WriteJSON(map[string]any{
							"id":        req.ID,
							"sessionId": req.SessionID,
							"result": map[string]any{
								"metrics": []map[string]any{
									{"name": "LayoutCount", "value": 1},
								},
							},
						})
					case "Page.createIsolatedWorld":
						_ = conn.WriteJSON(map[string]any{
							"id":        req.ID,
							"sessionId": req.SessionID,
							"result":    map[string]any{"executionContextId": 7},
						})
					case "Runtime.evaluate":
						var params struct{ Expression string }
						_ = json.Unmarshal(req.Params, &params)
						val := 0
						if strings.Contains(params.Expression, "linger-layout") {
							val = 1
						}
						_ = conn.WriteJSON(map[string]any{
							"id":        req.ID,
							"sessionId": req.SessionID,
							"result":    map[string]any{"result": map[string]any{"type": "number", "value": val}},
						})
					case "Emulation.setDeviceMetricsOverride", "Emulation.setFocusEmulationEnabled", "Emulation.clearDeviceMetricsOverride":
						_ = conn.WriteJSON(map[string]any{"id": req.ID, "sessionId": req.SessionID, "result": map[string]any{}})
					case "Page.captureScreenshot":
						_ = conn.WriteJSON(map[string]any{
							"id":        req.ID,
							"sessionId": req.SessionID,
							"result":    map[string]any{"data": validB64},
						})
					default:
						_ = conn.WriteJSON(map[string]any{"id": req.ID, "sessionId": req.SessionID, "result": map[string]any{}})
					}
				}
			}))
			defer cdpServer.Close()

			wsURL := "ws" + strings.TrimPrefix(cdpServer.URL, "http")
			b, m, op, run := testLiveViewportFixture(t)
			op.ctx = t.Context()
			op.nativeBrowser = &nativeBrowser{webSocketEndpoint: wsURL, done: make(chan struct{})}

			m.pinTakeoverPageFn = func(ctx context.Context, _ *operation, reportedURL string) (*takeoverPage, error) {
				ws, _, err := (&websocket.Dialer{HandshakeTimeout: 2 * time.Second}).DialContext(ctx, wsURL, nil)
				if err != nil {
					return nil, err
				}
				ws.SetReadLimit(4 << 20)
				return &takeoverPage{
					origin:     takeoverOrigin(reportedURL),
					targetID:   "target_page_1",
					sessionID:  "cdp_control_1",
					wsEndpoint: wsURL,
					ws:         ws,
				}, nil
			}

			args := json.RawMessage(`{"kind":"login_required","url":"https://github.com/login"}`)
			done := make(chan json.RawMessage, 1)
			go func() {
				res, _ := op.offerTakeover(t.Context(), args)
				done <- res
			}()

			deadline := time.Now().Add(6 * time.Second)
			var takeoverID string
			for time.Now().Before(deadline) {
				b.mu.Lock()
				if b.current != nil && b.current.status == "pending" {
					takeoverID = b.current.id
					hasCover := len(b.current.coverJPEG) > 0
					b.mu.Unlock()
					if hasCover {
						t.Fatal("expected hasCover=false after cover failure")
					}
					break
				}
				b.mu.Unlock()
				time.Sleep(15 * time.Millisecond)
			}
			if takeoverID == "" {
				t.Fatal("timed out waiting for pending takeover after cover failure")
			}

			// Claim -> frame -> return on the untouched control WebSocket must all succeed.
			claimW := postBridge(b, "/browser-takeover", takeoverRequest{
				PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: takeoverID,
				Runs:    []takeoverRun{run},
				Command: &takeoverCommand{Action: "claim"},
			}, true)
			if claimW.Code != http.StatusOK {
				t.Fatalf("claim after cover failure status = %d, want 200", claimW.Code)
			}
			var claimResp struct {
				Lease string `json:"lease"`
			}
			if err := json.Unmarshal(claimW.Body.Bytes(), &claimResp); err != nil || claimResp.Lease == "" {
				t.Fatalf("decode claim lease: (%q, %v)", claimW.Body.String(), err)
			}

			frameW := postBridge(b, "/browser-takeover", takeoverRequest{
				PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: takeoverID,
				Runs:    []takeoverRun{run},
				Command: &takeoverCommand{Action: "frame", Lease: claimResp.Lease},
			}, true)
			if frameW.Code != http.StatusOK {
				t.Fatalf("frame after cover failure status = %d, want 200", frameW.Code)
			}

			returnW := postBridge(b, "/browser-takeover", takeoverRequest{
				PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: takeoverID,
				Runs:    []takeoverRun{run},
				Command: &takeoverCommand{Action: "return", Lease: claimResp.Lease},
			}, true)
			if returnW.Code != http.StatusOK {
				t.Fatalf("return after cover failure status = %d, want 200", returnW.Code)
			}

			select {
			case res := <-done:
				if !strings.Contains(string(res), `"takeover":"returned"`) {
					t.Fatalf("unexpected offerTakeover result: %s", res)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for offerTakeover to finish")
			}
		})
	}
}

func TestLiveViewportConcurrentAdoptOperationSpecNoRace(t *testing.T) {
	t.Parallel()
	b, m, op, run := testLiveViewportFixture(t)
	op.recordViewportAgentBrowser(&nativeBrowser{done: make(chan struct{})}, nil)

	baseSpec := op.spec
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 200 {
			spec := baseSpec
			spec.ExecutionRunRef = run.RunID
			if i%2 == 1 {
				spec.ScopeID = run.ContextKey
			}
			m.AdoptOperationSpec(op.identity, spec)
		}
	}()
	go func() {
		defer wg.Done()
		for range 200 {
			w := postBridge(b, "/live-viewport", liveViewportRequest{
				PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", Runs: []takeoverRun{run},
			}, true)
			if w.Code != http.StatusOK {
				t.Errorf("concurrent /live-viewport status = %d, want 200", w.Code)
				return
			}
		}
	}()
	wg.Wait()
}

func TestBrowserPagesObserveDoesNotWipeStateOnNoOpenTabsInPageContent(t *testing.T) {
	t.Parallel()
	var pages browserPages

	snapshotWithPhrase := json.RawMessage(`{"content":[{"type":"text","text":"### Page state\n- Page URL: https://docs.example.com/tabs\n- Page Title: Tab Help\n- paragraph [ref=e1]: \"Troubleshooting No open tabs. in Chrome\"\nNo open tabs.\n- link \"Next\" [ref=e2]\n  - /url: /next"}]}`)
	if !pages.observe(snapshotWithPhrase) {
		t.Fatal("expected initial snapshot with No open tabs. in content to report changed")
	}
	gotURL, gotTitle := pages.current()
	if gotURL != "https://docs.example.com/tabs" || gotTitle != "Tab Help" {
		t.Fatalf("page state wiped by content phrase: url=%q title=%q", gotURL, gotTitle)
	}
	if pages.refs["e1"] == "" || pages.refs["e2"] == "" {
		t.Fatalf("expected refs to be recorded, got %#v", pages.refs)
	}

	emptyTabsReply := json.RawMessage(`{"content":[{"type":"text","text":"### Open tabs\nNo open tabs."}]}`)
	if !pages.observe(emptyTabsReply) {
		t.Fatal("expected genuine empty-tabs response without Page URL to report changed")
	}
	gotURL, gotTitle = pages.current()
	if gotURL != "" || gotTitle != "" {
		t.Fatalf("expected page state cleared on genuine empty-tabs response, got url=%q title=%q", gotURL, gotTitle)
	}
}

func TestOfferTakeoverCancelDuringCoverClearsReturnedTarget(t *testing.T) {
	t.Parallel()
	b, m, op, _ := testLiveViewportFixture(t)
	var released atomic.Bool
	m.pinTakeoverPageFn = func(_ context.Context, targetOp *operation, _ string) (*takeoverPage, error) {
		targetOp.pages.setReturnedTarget("target-cover-cancel", "https://example.com")
		return &takeoverPage{
			origin:   "https://example.com",
			targetID: "target-cover-cancel",
			release:  func() { released.Store(true) },
		}, nil
	}

	toolCtx, cancelTool := context.WithCancel(context.Background())
	m.captureTakeoverCoverFn = func(_ context.Context, _ *takeoverPage) ([]byte, int, int, error) {
		cancelTool()
		return nil, 0, 0, context.Canceled
	}

	args := json.RawMessage(`{"kind":"login_required","url":"https://example.com/login"}`)
	res, ok := op.offerTakeover(toolCtx, args)
	if ok || res != nil {
		t.Fatalf("offerTakeover cancelled during cover = (%s, %v), want (nil, false)", string(res), ok)
	}
	if !released.Load() {
		t.Fatal("expected pinned takeover page to be closed and released")
	}
	if id, origin := op.pages.returnedTarget(); id != "" || origin != "" {
		t.Fatalf("returnedTarget leaked after cover cancellation: id=%q origin=%q", id, origin)
	}
	b.mu.Lock()
	reserving := b.reserving
	current := b.current
	b.mu.Unlock()
	if reserving || current != nil {
		t.Fatalf("bridge left dirty after cover cancellation: reserving=%v current=%v", reserving, current)
	}
}

func TestOfferTakeoverClearsPauseAndBlocksControlDuringSetup(t *testing.T) {
	b, m, op, run := testLiveViewportFixture(t)
	m.recordComputerUseWindow(op, 420, "com.apple.Notes", "Notes", 9001)
	if _, _, err := op.pauseGate.TrySetPaused(true); err != nil {
		t.Fatalf("initial pause failed: %v", err)
	}

	inPin := make(chan struct{})
	releasePin := make(chan struct{})
	m.pinTakeoverPageFn = func(_ context.Context, _ *operation, _ string) (*takeoverPage, error) {
		close(inPin)
		<-releasePin
		return nil, context.Canceled
	}

	args := json.RawMessage(`{"kind":"login_required","url":"https://example.com/login"}`)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = op.offerTakeover(t.Context(), args)
	}()

	select {
	case <-inPin:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for offerTakeover to enter pinTakeoverPage")
	}

	// Pre-existing pause must be cleared as soon as takeover setup starts.
	if op.pauseGate.IsPaused() {
		t.Fatal("expected offerTakeover to clear pre-existing pauseGate pause on entry")
	}

	// Concurrent pause control during takeover setup must fail with 409 Conflict
	// and leave pauseGate unpaused.
	ctrlW := postBridge(b, "/live-viewport/control", liveViewportControlRequest{
		PhoneID:           "phone_1",
		SessionID:         "sess_1",
		RoomID:            "room_1",
		ViewportSessionID: op.viewportSessionID,
		Runs:              []takeoverRun{run},
		Action:            "pause",
	}, true)
	if ctrlW.Code != http.StatusConflict {
		t.Fatalf("pause control during takeover setup status = %d, want 409", ctrlW.Code)
	}
	if op.pauseGate.IsPaused() {
		t.Fatal("pause control during takeover setup must not leave pauseGate paused")
	}

	close(releasePin)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for offerTakeover to exit")
	}
}
