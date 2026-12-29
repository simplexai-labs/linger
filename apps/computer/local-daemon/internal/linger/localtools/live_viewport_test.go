package localtools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/mcpproxy"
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
	m := &Manager{
		goos:       "darwin",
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
	op := &operation{
		manager: m,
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
	w := httptest.NewRecorder()
	b.ServeHTTP(w, req)
	return w
}

func getBridge(b *takeoverBridge, path, prevSeq string, auth bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if auth {
		req.Header.Set("Authorization", "Bearer "+b.secret)
	}
	if prevSeq != "" {
		req.Header.Set("X-Previous-Sequence", prevSeq)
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

func TestTakeoverStaticCoverAndLeaselessSettle(t *testing.T) {
	t.Parallel()
	b, _, _, run := testLiveViewportFixture(t)
	coverBytes := makeTestJPEG(t, 800, 500, color.RGBA{R: 80, G: 120, B: 160, A: 255})
	page := &fakeHandoffPage{}
	b.mu.Lock()
	b.current = &handoff{
		ctx:         t.Context(),
		run:         normalizeRunKey(run),
		id:          "tk_cover_1",
		origin:      "https://github.com",
		kind:        "login_required",
		status:      "pending",
		expires:     time.Now().Add(5 * time.Minute),
		done:        make(chan struct{}),
		page:        page,
		coverJPEG:   coverBytes,
		coverWidth:  800,
		coverHeight: 500,
		coverETag:   `"cover-abc123"`,
	}
	b.mu.Unlock()

	// Cover fetch succeeds without claiming or resizing viewport.
	coverReq := takeoverCoverRequest{
		PhoneID:   "phone_1",
		SessionID: "sess_1",
		RoomID:    "room_1",
		ID:        "tk_cover_1",
		Runs:      []takeoverRun{run},
	}
	w := postBridge(b, "/browser-takeover/cover", coverReq, true)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/jpeg" ||
		w.Header().Get("ETag") != `"cover-abc123"` || w.Header().Get("X-Frame-Width") != "800" || w.Header().Get("X-Frame-Height") != "500" {
		t.Fatalf("cover response = (%d, ct=%q, etag=%q, w=%q, h=%q)", w.Code, w.Header().Get("Content-Type"), w.Header().Get("ETag"), w.Header().Get("X-Frame-Width"), w.Header().Get("X-Frame-Height"))
	}
	if !bytes.Equal(w.Body.Bytes(), coverBytes) {
		t.Fatal("cover JPEG bytes mismatch")
	}
	if page.setViewportCalls != 0 {
		t.Fatalf("cover fetch mutated viewport %d times, want 0", page.setViewportCalls)
	}

	// Matching If-None-Match returns 304 Not Modified.
	coverReq.IfNoneMatch = `"cover-abc123"`
	if w := postBridge(b, "/browser-takeover/cover", coverReq, true); w.Code != http.StatusNotModified {
		t.Fatalf("cover 304 status = %d, want 304", w.Code)
	}

	// Lease-less return on pending takeover succeeds without setPhoneViewport.
	w = postBridge(b, "/browser-takeover", takeoverRequest{
		PhoneID:   "phone_1",
		SessionID: "sess_1",
		RoomID:    "room_1",
		ID:        "tk_cover_1",
		Runs:      []takeoverRun{run},
		Command:   &takeoverCommand{Action: "return"},
	}, true)
	if w.Code != http.StatusOK {
		t.Fatalf("lease-less return status = %d, want 200", w.Code)
	}
	if page.setViewportCalls != 0 || page.restoreViewportCalls != 0 {
		t.Fatalf("lease-less return touched viewport (set=%d, restore=%d)", page.setViewportCalls, page.restoreViewportCalls)
	}
	if b.current.status != "returned" {
		t.Fatalf("handoff status = %q, want returned", b.current.status)
	}
	// Cover after terminal returns 410 Gone.
	if w := postBridge(b, "/browser-takeover/cover", coverReq, true); w.Code != http.StatusGone {
		t.Fatalf("cover after return status = %d, want 410", w.Code)
	}

	// Lease-less cancel must return 409 Conflict when controlled by an active lease.
	page2 := &fakeHandoffPage{}
	b.mu.Lock()
	b.current = &handoff{
		ctx:       t.Context(),
		run:       normalizeRunKey(run),
		id:        "tk_ctrl_2",
		origin:    "https://github.com",
		kind:      "verification",
		status:    "controlled",
		phone:     "phone_1",
		session:   "sess_1",
		lease:     "lease_active",
		last:      time.Now(),
		lastInput: time.Now(),
		expires:   time.Now().Add(5 * time.Minute),
		done:      make(chan struct{}),
		page:      page2,
	}
	b.mu.Unlock()
	if w := postBridge(b, "/browser-takeover", takeoverRequest{
		PhoneID:   "phone_1",
		SessionID: "sess_1",
		RoomID:    "room_1",
		ID:        "tk_ctrl_2",
		Runs:      []takeoverRun{run},
		Command:   &takeoverCommand{Action: "cancel"},
	}, true); w.Code != http.StatusConflict {
		t.Fatalf("lease-less cancel while controlled status = %d, want 409", w.Code)
	}
}

type fakeHandoffPage struct {
	setViewportCalls     int
	restoreViewportCalls int
}

func (f *fakeHandoffPage) frame(context.Context) (takeoverFrame, error) {
	return takeoverFrame{}, nil
}
func (f *fakeHandoffPage) input(context.Context, string, float64, float64, float64, float64, string) error {
	return nil
}
func (f *fakeHandoffPage) validate(context.Context) error { return nil }
func (f *fakeHandoffPage) setPhoneViewport(context.Context) error {
	f.setViewportCalls++
	return nil
}
func (f *fakeHandoffPage) restoreViewport(context.Context) error {
	f.restoreViewportCalls++
	return nil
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
	w := postBridge(b, "/browser-takeover/decision-settle", takeoverDecisionSettleRequest{
		ID: takeoverID, RunID: run1.RunID, Action: "cancel",
	}, true)
	if w.Code != http.StatusOK {
		t.Fatalf("decision-settle cancel status = %d, want 200", w.Code)
	}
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

func TestTakeoverEndedHistoryPreservesMultipleOutcomesAndZeroSeqWait(t *testing.T) {
	t.Parallel()
	b, _, _, run := testLiveViewportFixture(t)

	// X-Previous-Sequence: 0 must block when bridge lifecycleSeq == 0 and wake
	// immediately when event 1 arrives.
	waitDone := make(chan takeoverLifecycleSnapshot, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, "/browser-takeover/lifecycle/wait", nil)
		req.Header.Set("Authorization", "Bearer "+b.secret)
		req.Header.Set("X-Previous-Sequence", "0")
		w := httptest.NewRecorder()
		b.ServeHTTP(w, req)
		var snap takeoverLifecycleSnapshot
		_ = json.Unmarshal(w.Body.Bytes(), &snap)
		waitDone <- snap
	}()
	select {
	case snap := <-waitDone:
		t.Fatalf("wait with X-Previous-Sequence: 0 returned early while seq=0: %+v", snap)
	case <-time.After(80 * time.Millisecond):
	}

	// Takeover A ends returned (seq 1); Takeover B ends lost (seq 2).
	hA := &handoff{
		ctx: t.Context(), run: normalizeRunKey(run), id: "to_A",
		origin: "https://github.com", kind: "login_required", status: "pending",
		expires: time.Now().Add(5 * time.Minute), done: make(chan struct{}), page: &fakeHandoffPage{},
	}
	b.mu.Lock()
	b.current = hA
	b.finishHandoffLocked(hA, "returned", false)
	b.mu.Unlock()

	select {
	case snap := <-waitDone:
		if snap.Sequence != 1 || len(snap.EndedEvents) != 1 || snap.EndedEvents[0].ID != "to_A" || snap.EndedEvents[0].Status != "returned" {
			t.Fatalf("unexpected wakeup snapshot: %+v", snap)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for seq=1 wakeup")
	}

	hB := &handoff{
		ctx: t.Context(), run: normalizeRunKey(run), id: "to_B",
		origin: "https://github.com", kind: "verification", status: "pending",
		expires: time.Now().Add(5 * time.Minute), done: make(chan struct{}), page: &fakeHandoffPage{},
	}
	b.mu.Lock()
	b.current = hB
	b.finishHandoffLocked(hB, "lost", false)
	b.mu.Unlock()

	// A reconnecting consumer with seq=0 (or stale seq=7 from pre-restart)
	// receives BOTH ended events in chronological order.
	for _, prev := range []string{"", "0", "7"} {
		req := httptest.NewRequest(http.MethodGet, "/browser-takeover/lifecycle", nil)
		req.Header.Set("Authorization", "Bearer "+b.secret)
		if prev != "" {
			req.Header.Set("X-Previous-Sequence", prev)
		}
		w := httptest.NewRecorder()
		b.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("lifecycle prev=%q status=%d", prev, w.Code)
		}
		var snap takeoverLifecycleSnapshot
		if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil {
			t.Fatal(err)
		}
		if snap.Sequence != 2 || len(snap.EndedEvents) != 2 ||
			snap.EndedEvents[0].ID != "to_A" || snap.EndedEvents[0].Status != "returned" ||
			snap.EndedEvents[1].ID != "to_B" || snap.EndedEvents[1].Status != "lost" {
			t.Fatalf("lifecycle prev=%q returned %+v, want [to_A:returned, to_B:lost]", prev, snap)
		}
	}

	// Querying decision-settle or decision-status for A after B ended must
	// still return A's true outcome ("returned"), never "expired".
	settleA := postBridge(b, "/browser-takeover/decision-settle", takeoverDecisionSettleRequest{
		ID: "to_A", RunID: run.RunID, Action: "return",
	}, true)
	if settleA.Code != http.StatusGone || !strings.Contains(settleA.Body.String(), `"returned"`) {
		t.Fatalf("decision-settle to_A = (%d, %q), want 410 returned", settleA.Code, settleA.Body.String())
	}
	statusA := postBridge(b, "/browser-takeover/decision-status", takeoverDecisionStatusRequest{ID: "to_A", RunID: run.RunID}, true)
	if statusA.Code != http.StatusGone || !strings.Contains(statusA.Body.String(), `"returned"`) {
		t.Fatalf("decision-status to_A = (%d, %q), want 410 returned", statusA.Code, statusA.Body.String())
	}
	statusB := postBridge(b, "/browser-takeover/decision-status", takeoverDecisionStatusRequest{ID: "to_B", RunID: run.RunID}, true)
	if statusB.Code != http.StatusGone || !strings.Contains(statusB.Body.String(), `"lost"`) {
		t.Fatalf("decision-status to_B = (%d, %q), want 410 lost", statusB.Code, statusB.Body.String())
	}
}

func TestTakeoverDecisionStatusPreservesFinalOutcomeAfterExpiryAndStoppedByUser(t *testing.T) {
	t.Parallel()
	b, _, _, run := testLiveViewportFixture(t)

	// Scenario 1: Last takeover finishes returned and no takeover B replaces
	// b.current. Even after its original deadline passes and its context cancels,
	// decision-status and decision-settle must still report returned (never expired).
	ctxA, cancelA := context.WithCancel(t.Context())
	hA := &handoff{
		ctx: ctxA, run: normalizeRunKey(run), id: "to_last_returned",
		origin: "https://github.com", kind: "login_required", status: "pending",
		expires: time.Now().Add(5 * time.Minute), done: make(chan struct{}), page: &fakeHandoffPage{},
	}
	b.mu.Lock()
	b.current = hA
	b.finishHandoffLocked(hA, "returned", false)
	hA.expires = time.Now().Add(-time.Minute)
	b.mu.Unlock()
	cancelA()

	statusA := postBridge(b, "/browser-takeover/decision-status", takeoverDecisionStatusRequest{
		ID: "to_last_returned", RunID: run.RunID,
	}, true)
	if statusA.Code != http.StatusGone {
		t.Fatalf("decision-status after expiry code = %d, want 410", statusA.Code)
	}
	var bodyA struct {
		Status        string `json:"status"`
		StoppedByUser bool   `json:"stoppedByUser"`
	}
	if err := json.Unmarshal(statusA.Body.Bytes(), &bodyA); err != nil {
		t.Fatalf("decode statusA: %v", err)
	}
	if bodyA.Status != "returned" || bodyA.StoppedByUser {
		t.Fatalf("decision-status after expiry = %+v, want {Status:returned StoppedByUser:false}", bodyA)
	}

	settleA := postBridge(b, "/browser-takeover/decision-settle", takeoverDecisionSettleRequest{
		ID: "to_last_returned", RunID: run.RunID, Action: "return",
	}, true)
	if settleA.Code != http.StatusGone || !strings.Contains(settleA.Body.String(), `"returned"`) {
		t.Fatalf("decision-settle after expiry = (%d, %q), want 410 returned", settleA.Code, settleA.Body.String())
	}

	// Scenario 2: Last takeover is stopped by user (revoke) and remains in
	// b.current across its deadline. decision-status must preserve stoppedByUser=true.
	ctxStop, cancelStop := context.WithCancel(t.Context())
	hStop := &handoff{
		ctx: ctxStop, run: normalizeRunKey(run), id: "to_last_stopped",
		origin: "https://github.com", kind: "verification", status: "pending",
		expires: time.Now().Add(5 * time.Minute), done: make(chan struct{}), page: &fakeHandoffPage{},
	}
	b.mu.Lock()
	b.current = hStop
	b.mu.Unlock()
	b.revoke()
	b.mu.Lock()
	hStop.expires = time.Now().Add(-time.Minute)
	b.mu.Unlock()
	cancelStop()

	statusStop := postBridge(b, "/browser-takeover/decision-status", takeoverDecisionStatusRequest{
		ID: "to_last_stopped", RunID: run.RunID,
	}, true)
	if statusStop.Code != http.StatusGone {
		t.Fatalf("decision-status stopped code = %d, want 410", statusStop.Code)
	}
	var bodyStop struct {
		Status        string `json:"status"`
		StoppedByUser bool   `json:"stoppedByUser"`
	}
	if err := json.Unmarshal(statusStop.Body.Bytes(), &bodyStop); err != nil {
		t.Fatalf("decode statusStop: %v", err)
	}
	if bodyStop.Status != "cancelled" || !bodyStop.StoppedByUser {
		t.Fatalf("decision-status stopped = %+v, want {Status:cancelled StoppedByUser:true}", bodyStop)
	}
}

func newTestMCPClient(t *testing.T, handler func(method string, params json.RawMessage) (json.RawMessage, error)) (*mcpClient, *atomic.Bool) {
	t.Helper()
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	stopped := &atomic.Bool{}
	done := make(chan struct{})
	exited := make(chan struct{})
	c := &mcpClient{
		pending:   map[uint64]chan rpcReply{},
		stdin:     stdinW,
		stdout:    stdoutR,
		writeSlot: make(chan struct{}, 1),
		done:      done,
		exited:    exited,
		stop: func() {
			stopped.Store(true)
			_ = stdinR.Close()
			_ = stdoutW.Close()
		},
	}
	go c.read()
	go func() {
		defer close(exited)
		defer func() { _ = stdoutW.Close() }()
		scanner := bufio.NewScanner(stdinR)
		scanner.Buffer(make([]byte, 64*1024), maxMCPBytes)
		for scanner.Scan() {
			var req struct {
				ID     uint64          `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(scanner.Bytes(), &req) != nil || req.ID == 0 {
				continue
			}
			res, err := handler(req.Method, req.Params)
			resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
			if err != nil {
				resp["error"] = map[string]any{"code": -32000, "message": err.Error()}
			} else {
				resp["result"] = res
			}
			line, _ := json.Marshal(resp)
			if _, writeErr := stdoutW.Write(append(line, '\n')); writeErr != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = stdinW.Close()
		_ = stdinR.Close()
		_ = stdoutW.Close()
		_ = stdoutR.Close()
		<-done
	})
	return c, stopped
}

func TestLiveViewportUserChromeObserveCaptureCacheAndDisconnectIsolation(t *testing.T) {
	t.Parallel()
	b, _, op, run := testLiveViewportFixture(t)
	workDir := t.TempDir()
	outDir := filepath.Join(workDir, ".linger", "browser-output", "uc1")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	op.spec.WorkingDirectory = workDir
	op.ctx = t.Context()

	frameA := makeTestJPEG(t, 1280, 720, color.RGBA{R: 30, G: 90, B: 180, A: 255})
	var calls atomic.Int32
	var observedTool atomic.Bool
	var noOpenPages atomic.Bool
	var lastToolName atomic.Value
	var shotStarted chan struct{}
	var releaseShot chan struct{}
	var mu sync.Mutex

	client, stopped := newTestMCPClient(t, func(method string, params json.RawMessage) (json.RawMessage, error) {
		if method != "tools/call" {
			return nil, errors.New("unexpected method")
		}
		var callParams struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(params, &callParams)
		lastToolName.Store(callParams.Name)
		calls.Add(1)
		mu.Lock()
		started := shotStarted
		rel := releaseShot
		mu.Unlock()
		if started != nil {
			close(started)
		}
		if rel != nil {
			<-rel
		}
		if noOpenPages.Load() {
			return json.Marshal(map[string]any{
				"isError": true,
				"content": []map[string]string{{"type": "text", "text": "### Error\nNo open pages available."}},
			})
		}
		return json.Marshal(map[string]any{
			"content": []map[string]string{
				{"type": "text", "text": ""},
				{"type": "image", "mimeType": "image/jpeg", "data": base64.StdEncoding.EncodeToString(frameA)},
			},
		})
	})
	client.setObserve(func(any, json.RawMessage) {
		observedTool.Store(true)
	})

	chrome := &browserConnection{BrowserExecutable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
	// Before session checkout, user_chrome is not yet observable.
	op.recordViewportUserChrome(chrome)
	w0 := postBridge(b, "/live-viewport", liveViewportRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", Runs: []takeoverRun{run},
	}, true)
	if w0.Code != http.StatusOK {
		t.Fatalf("metadata before checkout = %d", w0.Code)
	}
	var resp0 liveViewportResponse
	if err := json.Unmarshal(w0.Body.Bytes(), &resp0); err != nil {
		t.Fatal(err)
	}
	if resp0.Viewport == nil || resp0.Viewport.CanObserveFrame {
		t.Fatalf("expected CanObserveFrame=false before session checkout, got %+v", resp0.Viewport)
	}

	// Attach live user_chrome session.
	session := &userChromeSession{client: client, output: outDir}
	op.browser = client
	op.userChromeSession = session
	op.recordViewportUserChromeSession(chrome, session)

	w1 := postBridge(b, "/live-viewport", liveViewportRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", Runs: []takeoverRun{run},
	}, true)
	var resp1 liveViewportResponse
	if err := json.Unmarshal(w1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if resp1.Viewport == nil || resp1.Viewport.Source != liveViewportSourceUserChrome || !resp1.Viewport.CanObserveFrame {
		t.Fatalf("expected observable user_chrome viewport, got %+v", resp1.Viewport)
	}

	// Capture frame: calls internal in-memory browser_observe_screenshot,
	// downscales to maxWidth=640, writes zero files, never fires client.observe.
	frameReq := liveViewportFrameRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
		ViewportSessionID: "vp_test_1", Runs: []takeoverRun{run}, MaxWidth: 640, Quality: 70,
	}
	wf := postBridge(b, "/live-viewport/frame", frameReq, true)
	if wf.Code != http.StatusOK {
		t.Fatalf("user_chrome frame status = %d, want 200", wf.Code)
	}
	if got, _ := lastToolName.Load().(string); got != "browser_observe_screenshot" {
		t.Fatalf("expected browser_observe_screenshot, got %q", got)
	}
	if wf.Header().Get("X-Frame-Width") != "640" || wf.Header().Get("X-Frame-Height") != "360" {
		t.Fatalf("unexpected user_chrome dimensions: %sx%s", wf.Header().Get("X-Frame-Width"), wf.Header().Get("X-Frame-Height"))
	}
	etag := wf.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag on user_chrome frame")
	}
	if observedTool.Load() {
		t.Fatal("read-only live viewport screenshot must use requestUnobserved and never fire client.observe")
	}
	if entries, err := os.ReadDir(outDir); err != nil || len(entries) != 0 {
		t.Fatalf("expected zero disk files from in-memory observation, entries=%v err=%v", entries, err)
	}

	// Identical frame with If-None-Match returns 304 Not Modified.
	frameReq304 := frameReq
	frameReq304.IfNoneMatch = etag
	if w304 := postBridge(b, "/live-viewport/frame", frameReq304, true); w304.Code != http.StatusNotModified {
		t.Fatalf("unchanged user_chrome frame status = %d, want 304", w304.Code)
	}

	// While an Agent browser call holds holdBrowserCalls, a frame poll returns the
	// fresh cached frame smoothly without 409 flicker or calling MCP again.
	callsBeforeBusy := calls.Load()
	releaseCalls, err := op.holdBrowserCalls(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wBusy := postBridge(b, "/live-viewport/frame", frameReq, true)
	releaseCalls()
	if wBusy.Code != http.StatusOK || wBusy.Header().Get("ETag") != etag {
		t.Fatalf("busy cached fallback = (%d, %q), want (200, %q)", wBusy.Code, wBusy.Header().Get("ETag"), etag)
	}
	if calls.Load() != callsBeforeBusy {
		t.Fatalf("expected busy cached fallback to skip MCP call, got %d vs %d", calls.Load(), callsBeforeBusy)
	}

	// When the last controlled tab closes, observation returns 409 without
	// calling browser_take_screenshot or creating a replacement tab, and
	// invalidates the previous ETag so a reopened page does not reuse it.
	noOpenPages.Store(true)
	if wClosed := postBridge(b, "/live-viewport/frame", frameReq, true); wClosed.Code != http.StatusConflict {
		t.Fatalf("frame with no open pages = %d, want 409", wClosed.Code)
	}
	noOpenPages.Store(false)
	wReopened := postBridge(b, "/live-viewport/frame", frameReq304, true)
	if wReopened.Code != http.StatusOK || wReopened.Header().Get("ETag") == etag {
		t.Fatalf("reopened frame after no-open-pages = (%d, %q), want (200, != %q)", wReopened.Code, wReopened.Header().Get("ETag"), etag)
	}

	// Phone HTTP disconnect mid-capture must NEVER kill op.browser (client.stop()).
	mu.Lock()
	shotStarted = make(chan struct{})
	releaseShot = make(chan struct{})
	mu.Unlock()
	cancelCtx, cancelHTTP := context.WithCancel(t.Context())
	body, _ := json.Marshal(frameReq)
	httpReq := httptest.NewRequest(http.MethodPost, "/live-viewport/frame", bytes.NewReader(body)).WithContext(cancelCtx)
	httpReq.Header.Set("Authorization", "Bearer "+b.secret)
	doneHTTP := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		b.ServeHTTP(w, httpReq)
		doneHTTP <- w.Code
	}()
	<-shotStarted
	cancelHTTP()
	close(releaseShot)
	<-doneHTTP
	mu.Lock()
	shotStarted = nil
	releaseShot = nil
	mu.Unlock()
	if stopped.Load() || client.closed() {
		t.Fatal("phone HTTP disconnect must never call mcpClient.stop() on Agent's user_chrome client")
	}

	// Owner disconnect marks user_chrome non-observable and refuses frame capture.
	session.disconnectedByOwner.Store(true)
	wDisc := postBridge(b, "/live-viewport", liveViewportRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", Runs: []takeoverRun{run},
	}, true)
	var respDisc liveViewportResponse
	if err := json.Unmarshal(wDisc.Body.Bytes(), &respDisc); err != nil {
		t.Fatal(err)
	}
	if respDisc.Viewport != nil && respDisc.Viewport.CanObserveFrame {
		t.Fatalf("expected CanObserveFrame=false after owner disconnect, got %+v", respDisc.Viewport)
	}
	if wDiscFrame := postBridge(b, "/live-viewport/frame", frameReq, true); wDiscFrame.Code != http.StatusConflict {
		t.Fatalf("frame after owner disconnect status = %d, want 409", wDiscFrame.Code)
	}
}

func TestUserChromeBlockerOfferStaticCoverAndLeaselessSettle(t *testing.T) {
	t.Parallel()
	b, m, op, run := testLiveViewportFixture(t)
	op.spec.WorkingDirectory = t.TempDir()
	op.ctx = t.Context()

	coverFrame := makeTestJPEG(t, 1000, 625, color.RGBA{R: 220, G: 60, B: 80, A: 255})
	var failCover atomic.Bool
	client, _ := newTestMCPClient(t, func(method string, _ json.RawMessage) (json.RawMessage, error) {
		if failCover.Load() {
			return nil, errors.New("screenshot failed")
		}
		return json.Marshal(map[string]any{
			"content": []map[string]string{
				{"type": "image", "mimeType": "image/jpeg", "data": base64.StdEncoding.EncodeToString(coverFrame)},
			},
		})
	})
	session := &userChromeSession{client: client}
	chrome := &browserConnection{BrowserExecutable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
	op.browser = client
	op.userChromeSession = session
	op.recordViewportUserChromeSession(chrome, session)
	op.pages.observe(json.RawMessage(`{"content":[{"type":"text","text":"### Page\n- Page URL: https://www.xiaohongshu.com/notification\n- Page Title: Xiaohongshu"}]}`))

	// Mismatched origin must fail closed.
	if _, ok := op.offerTakeover(t.Context(), json.RawMessage(`{"kind":"login_required","url":"https://evil.example/login"}`)); ok {
		t.Fatal("expected mismatched origin to be rejected")
	}

	// Hold desktopLane to prove user_chrome blocker never blocks on desktopLane.
	_, releaseDesktop, err := m.holdLane(t.Context(), desktopLane)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseDesktop()

	offerResultCh := make(chan json.RawMessage, 1)
	go func() {
		res, ok := op.offerTakeover(t.Context(), json.RawMessage(`{"kind":"login_required","url":"https://www.xiaohongshu.com"}`))
		if !ok {
			offerResultCh <- nil
			return
		}
		offerResultCh <- res
	}()

	// Wait until lifecycle reports active user_chrome non-interactive handoff with cover.
	var active *takeoverLifecycleActive
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		w := getBridge(b, "/browser-takeover/lifecycle", "", true)
		var snap takeoverLifecycleSnapshot
		if w.Code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &snap) == nil && snap.Active != nil {
			active = snap.Active
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if active == nil {
		t.Fatal("timed out waiting for user_chrome lifecycle active handoff")
	}
	if active.Source != liveViewportSourceUserChrome || active.CanTakeover || !active.HasCover || active.Origin != "https://www.xiaohongshu.com" {
		t.Fatalf("unexpected lifecycle active: %+v", active)
	}

	// GET /live-viewport reports mode=takeover, source=user_chrome, canTakeover=false, hasCover=true.
	wLV := postBridge(b, "/live-viewport", liveViewportRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", Runs: []takeoverRun{run},
	}, true)
	var lvResp liveViewportResponse
	if err := json.Unmarshal(wLV.Body.Bytes(), &lvResp); err != nil {
		t.Fatal(err)
	}
	if lvResp.Viewport == nil || lvResp.Viewport.Mode != liveViewportModeTakeover ||
		lvResp.Viewport.Source != liveViewportSourceUserChrome || lvResp.Viewport.CanTakeover ||
		lvResp.Viewport.Takeover == nil || !lvResp.Viewport.Takeover.HasCover {
		t.Fatalf("unexpected live-viewport takeover state: %+v", lvResp.Viewport)
	}

	// Legacy GET /browser-takeover hides non-interactive handoff so old claim pollers do not trigger 409.
	wLegacy := postBridge(b, "/browser-takeover", takeoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", Runs: []takeoverRun{run},
	}, true)
	if wLegacy.Code != http.StatusOK || !strings.Contains(wLegacy.Body.String(), `"takeover":null`) {
		t.Fatalf("legacy poll for non-interactive handoff = (%d, %q), want 200 takeover:null", wLegacy.Code, wLegacy.Body.String())
	}

	// Interactive claim must be rejected with 409 Conflict.
	wClaim := postBridge(b, "/browser-takeover", takeoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: active.ID, Runs: []takeoverRun{run},
		Command: &takeoverCommand{Action: "claim"},
	}, true)
	if wClaim.Code != http.StatusConflict {
		t.Fatalf("claim on user_chrome blocker = %d, want 409", wClaim.Code)
	}

	// Cover endpoint returns the static JPEG and supports ETag 304.
	wCover := postBridge(b, "/browser-takeover/cover", takeoverCoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: active.ID, Runs: []takeoverRun{run},
	}, true)
	if wCover.Code != http.StatusOK || wCover.Header().Get("Content-Type") != "image/jpeg" || wCover.Header().Get("X-Frame-Width") != "960" {
		t.Fatalf("cover = (%d, %q, w=%q)", wCover.Code, wCover.Header().Get("Content-Type"), wCover.Header().Get("X-Frame-Width"))
	}
	wCover304 := postBridge(b, "/browser-takeover/cover", takeoverCoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: active.ID, Runs: []takeoverRun{run},
		IfNoneMatch: wCover.Header().Get("ETag"),
	}, true)
	if wCover304.Code != http.StatusNotModified {
		t.Fatalf("cover 304 = %d, want 304", wCover304.Code)
	}

	// Settle via decision-settle ("return") wakes Agent and preserves op.userChromeSession.
	wSettle := postBridge(b, "/browser-takeover/decision-settle", takeoverDecisionSettleRequest{
		ID: active.ID, RunID: run.RunID, Action: "return",
	}, true)
	if wSettle.Code != http.StatusOK || !strings.Contains(wSettle.Body.String(), `"returned"`) {
		t.Fatalf("decision-settle return = (%d, %q), want 200 returned", wSettle.Code, wSettle.Body.String())
	}
	select {
	case res := <-offerResultCh:
		if !strings.Contains(string(res), `"takeover":"returned"`) || !strings.Contains(string(res), "ui.page()") {
			t.Fatalf("unexpected offerTakeover returned payload: %s", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for user_chrome offerTakeover to resume")
	}
	if op.userChromeSession != session || op.browser != client {
		t.Fatal("user_chrome session must stay open across blocker handoff")
	}

	// Cover capture failure degrades cleanly to hasCover=false and settles via leaseless cancel.
	failCover.Store(true)
	offerCancelCh := make(chan json.RawMessage, 1)
	go func() {
		res, ok := op.offerTakeover(t.Context(), json.RawMessage(`{"kind":"verification","url":"https://www.xiaohongshu.com"}`))
		if !ok {
			offerCancelCh <- nil
			return
		}
		offerCancelCh <- res
	}()
	var active2 *takeoverLifecycleActive
	deadline2 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline2) {
		w := getBridge(b, "/browser-takeover/lifecycle", "", true)
		var snap takeoverLifecycleSnapshot
		if w.Code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &snap) == nil && snap.Active != nil {
			active2 = snap.Active
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if active2 == nil || active2.HasCover || active2.CanTakeover || active2.Source != liveViewportSourceUserChrome {
		t.Fatalf("expected degraded hasCover=false user_chrome card, got %+v", active2)
	}
	wCancel := postBridge(b, "/browser-takeover", takeoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: active2.ID, Runs: []takeoverRun{run},
		Command: &takeoverCommand{Action: "cancel"},
	}, true)
	if wCancel.Code != http.StatusOK {
		t.Fatalf("leaseless cancel on user_chrome = %d, want 200", wCancel.Code)
	}
	select {
	case res := <-offerCancelCh:
		if !strings.Contains(string(res), `"takeover":"cancelled"`) {
			t.Fatalf("unexpected cancelled payload: %s", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cancelled offerTakeover")
	}

	// Owner disconnect before decision-settle(return) fails closed to 410 lost.
	op.mu.Lock()
	op.takeoverStopped = false
	op.chromeBlocked = ""
	op.mu.Unlock()
	offerLostCh := make(chan json.RawMessage, 1)
	go func() {
		res, ok := op.offerTakeover(t.Context(), json.RawMessage(`{"kind":"captcha","url":"https://www.xiaohongshu.com"}`))
		if !ok {
			offerLostCh <- nil
			return
		}
		offerLostCh <- res
	}()
	var active3 *takeoverLifecycleActive
	deadline3 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline3) {
		w := getBridge(b, "/browser-takeover/lifecycle", "", true)
		var snap takeoverLifecycleSnapshot
		if w.Code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &snap) == nil && snap.Active != nil {
			active3 = snap.Active
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if active3 == nil {
		t.Fatal("timed out waiting for third user_chrome handoff")
	}
	session.disconnectedByOwner.Store(true)
	wLost := postBridge(b, "/browser-takeover/decision-settle", takeoverDecisionSettleRequest{
		ID: active3.ID, RunID: run.RunID, Action: "return",
	}, true)
	if wLost.Code != http.StatusGone || !strings.Contains(wLost.Body.String(), `"lost"`) {
		t.Fatalf("decision-settle after owner disconnect = (%d, %q), want 410 lost", wLost.Code, wLost.Body.String())
	}
	select {
	case res := <-offerLostCh:
		if !strings.Contains(string(res), `"takeover":"lost"`) {
			t.Fatalf("unexpected lost payload: %s", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for lost offerTakeover")
	}
}

func TestLiveViewportUserChromePageGenerationInvalidation(t *testing.T) {
	t.Parallel()
	b, _, op, run := testLiveViewportFixture(t)
	op.spec.WorkingDirectory = t.TempDir()
	op.ctx = t.Context()

	frameA := makeTestJPEG(t, 640, 360, color.RGBA{R: 20, G: 100, B: 200, A: 255})
	var currentFrame atomic.Value
	currentFrame.Store(frameA)
	var navStarted chan struct{}
	var releaseNav chan struct{}
	var navMu sync.Mutex

	client, _ := newTestMCPClient(t, func(method string, params json.RawMessage) (json.RawMessage, error) {
		var call struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(params, &call)
		switch call.Name {
		case "browser_observe_screenshot":
			img := currentFrame.Load().([]byte)
			return json.Marshal(map[string]any{
				"content": []map[string]string{
					{"type": "image", "mimeType": "image/jpeg", "data": base64.StdEncoding.EncodeToString(img)},
				},
			})
		case "browser_navigate", "browser_tabs", "browser_close":
			navMu.Lock()
			started := navStarted
			rel := releaseNav
			navMu.Unlock()
			if started != nil {
				close(started)
			}
			if rel != nil {
				<-rel
			}
			if call.Name == "browser_close" {
				return json.Marshal(map[string]any{
					"isClose": true,
					"content": []map[string]string{{"type": "text", "text": "No open tabs."}},
				})
			}
			return json.Marshal(map[string]any{
				"content": []map[string]string{{"type": "text", "text": "### Page\n- Page URL: https://site-b.example/\n- Page Title: Site B"}},
			})
		default:
			return json.Marshal(map[string]any{
				"content": []map[string]string{{"type": "text", "text": "### Page\n- Page URL: https://site-a.example/\n- Page Title: Site A"}},
			})
		}
	})
	session := &userChromeSession{client: client}
	chrome := &browserConnection{BrowserExecutable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
	op.browser = client
	op.userChromeSession = session
	op.recordViewportUserChromeSession(chrome, session)

	frameReq := liveViewportFrameRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
		ViewportSessionID: "vp_test_1", Runs: []takeoverRun{run}, MaxWidth: 640, Quality: 70,
	}

	// 1. Capture Page A and verify same-page busy wait reuses cached Page A frame.
	wA := postBridge(b, "/live-viewport/frame", frameReq, true)
	if wA.Code != http.StatusOK {
		t.Fatalf("page A frame = %d, want 200", wA.Code)
	}
	etagA := wA.Header().Get("ETag")
	verA := wA.Header().Get("X-Frame-Version")

	relSame, err := op.holdBrowserCalls(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wSameBusy := postBridge(b, "/live-viewport/frame", frameReq, true)
	relSame()
	if wSameBusy.Code != http.StatusOK || wSameBusy.Header().Get("ETag") != etagA {
		t.Fatalf("same-page busy reuse = (%d, %q), want (200, %q)", wSameBusy.Code, wSameBusy.Header().Get("ETag"), etagA)
	}

	// 2. Switching page mid-wait (phone entered before pageGen bumped, then page
	// switches while holdBrowserCalls is held >1.2s) must NOT serve Page A or 304.
	relMid, err := op.holdBrowserCalls(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	midDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req304 := frameReq
		req304.IfNoneMatch = etagA
		midDone <- postBridge(b, "/live-viewport/frame", req304, true)
	}()
	time.Sleep(150 * time.Millisecond)
	op.bumpViewportPageGen()
	wMid := <-midDone
	relMid()
	if wMid.Code != http.StatusConflict {
		t.Fatalf("cross-page mid-wait poll = %d, want 409 (must not return stale Page A or 304)", wMid.Code)
	}

	// 3. Re-capture after page switch: even with identical JPEG bytes, version/ETag
	// must advance because capture pageGen changed (no cross-page 304 reuse).
	reqAfterSwitch := frameReq
	reqAfterSwitch.IfNoneMatch = etagA
	wB := postBridge(b, "/live-viewport/frame", reqAfterSwitch, true)
	if wB.Code != http.StatusOK {
		t.Fatalf("post-switch frame with old If-None-Match = %d, want 200", wB.Code)
	}
	if wB.Header().Get("ETag") == etagA || wB.Header().Get("X-Frame-Version") == verA {
		t.Fatalf("expected new ETag/version after page switch, got (%q, %q) vs (%q, %q)",
			wB.Header().Get("ETag"), wB.Header().Get("X-Frame-Version"), etagA, verA)
	}

	// 4. Slow browser_navigate / browser_tabs(select) / browser_close invalidates
	// cache immediately before dispatching, so a poll during >1.2s wait gets 409.
	for _, tc := range []struct {
		name string
		args string
	}{
		{"browser_navigate", `{"url":"https://site-b.example/"}`},
		{"browser_tabs", `{"action":"select","index":1}`},
		{"browser_close", `{}`},
	} {
		// Prime cache before the slow page-changing call.
		if wp := postBridge(b, "/live-viewport/frame", frameReq, true); wp.Code != http.StatusOK {
			t.Fatalf("prime cache before %s = %d", tc.name, wp.Code)
		}
		navMu.Lock()
		navStarted = make(chan struct{})
		releaseNav = make(chan struct{})
		navMu.Unlock()
		relNavCall, err := op.holdBrowserCalls(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		callDone := make(chan error, 1)
		go func() {
			defer relNavCall()
			_, callErr := op.requestBrowserTimed(t.Context(), tc.name, json.RawMessage(tc.args), nil)
			callDone <- callErr
		}()
		<-navStarted
		wDuring := postBridge(b, "/live-viewport/frame", frameReq, true)
		close(releaseNav)
		if err := <-callDone; err != nil {
			t.Fatalf("%s failed: %v", tc.name, err)
		}
		navMu.Lock()
		navStarted, releaseNav = nil, nil
		navMu.Unlock()
		if wDuring.Code != http.StatusConflict {
			t.Fatalf("frame during slow %s = %d, want 409", tc.name, wDuring.Code)
		}
	}

	// 5. Cache expiring DURING the 1.2s busy wait must NOT be served after waiting.
	if wp := postBridge(b, "/live-viewport/frame", frameReq, true); wp.Code != http.StatusOK {
		t.Fatalf("prime cache before TTL expiry = %d", wp.Code)
	}
	op.viewportFrameMu.Lock()
	op.viewportLastAt = time.Now().Add(-(userChromeFrameCacheTTL - 200*time.Millisecond))
	op.viewportFrameMu.Unlock()
	relTTL, err := op.holdBrowserCalls(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wExpired := postBridge(b, "/live-viewport/frame", frameReq, true)
	relTTL()
	if wExpired.Code != http.StatusConflict {
		t.Fatalf("cache expired during busy wait = %d, want 409", wExpired.Code)
	}
}

func TestLiveViewportUserChromeNavGenerationAndNoPagesInvalidateCache(t *testing.T) {
	t.Parallel()
	b, _, op, run := testLiveViewportFixture(t)
	op.spec.WorkingDirectory = t.TempDir()
	op.ctx = t.Context()

	framePre := makeTestJPEG(t, 640, 360, color.RGBA{R: 30, G: 90, B: 180, A: 255})
	var navGen atomic.Int32
	navGen.Store(1)
	var noPages atomic.Bool

	client, _ := newTestMCPClient(t, func(method string, params json.RawMessage) (json.RawMessage, error) {
		var call struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(params, &call)
		switch call.Name {
		case "browser_observe_screenshot":
			if noPages.Load() {
				return json.Marshal(map[string]any{
					"isError": true,
					"content": []map[string]string{
						{"type": "text", "text": "### Error\nError: No open pages available."},
					},
				})
			}
			return json.Marshal(map[string]any{
				"content": []map[string]string{
					{"type": "image", "mimeType": "image/jpeg", "data": base64.StdEncoding.EncodeToString(framePre)},
				},
			})
		default:
			// Same URL and same title across clicks; only _meta.navGeneration advances on submit reload.
			return json.Marshal(map[string]any{
				"content": []map[string]string{
					{"type": "text", "text": "### Page\n- Page URL: https://form.example/checkout\n- Page Title: Checkout"},
				},
				"_meta": map[string]any{
					"navGeneration": int(navGen.Load()),
				},
			})
		}
	})
	session := &userChromeSession{client: client}
	chrome := &browserConnection{BrowserExecutable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
	op.browser = client
	op.userChromeSession = session
	op.recordViewportUserChromeSession(chrome, session)

	frameReq := liveViewportFrameRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
		ViewportSessionID: "vp_test_1", Runs: []takeoverRun{run}, MaxWidth: 640, Quality: 70,
	}

	// Establish initial page state at navGeneration=1 and prime cached frame.
	if _, err := op.requestBrowserTimed(t.Context(), "browser_snapshot", json.RawMessage(`{}`), nil); err != nil {
		t.Fatal(err)
	}
	wInitial := postBridge(b, "/live-viewport/frame", frameReq, true)
	if wInitial.Code != http.StatusOK {
		t.Fatalf("initial frame = %d, want 200", wInitial.Code)
	}
	etagInitial := wInitial.Header().Get("ETag")

	// Same-page non-navigating click (same URL, same title, same navGeneration=1)
	// must keep cache valid so a subsequent busy wait still reuses it (200 or 304).
	if _, err := op.requestBrowserTimed(t.Context(), "browser_click", json.RawMessage(`{"ref":"e1"}`), nil); err != nil {
		t.Fatal(err)
	}
	relSamePage, err := op.holdBrowserCalls(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	reqSameETag := frameReq
	reqSameETag.IfNoneMatch = etagInitial
	wSameBusy := postBridge(b, "/live-viewport/frame", reqSameETag, true)
	relSamePage()
	if wSameBusy.Code != http.StatusNotModified {
		t.Fatalf("same-page same-navGeneration busy wait with matching ETag = %d, want 304", wSameBusy.Code)
	}

	// Case 1: Same-URL, same-title reload after submit click advances _meta.navGeneration (1 -> 2).
	// Immediately holding browser lock and polling with the old ETag must refuse reusing the stale frame or 304.
	navGen.Store(2)
	if _, err := op.requestBrowserTimed(t.Context(), "browser_click", json.RawMessage(`{"ref":"submit"}`), nil); err != nil {
		t.Fatal(err)
	}
	relAfterReload, err := op.holdBrowserCalls(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	reqOldETag := frameReq
	reqOldETag.IfNoneMatch = etagInitial
	wAfterReload := postBridge(b, "/live-viewport/frame", reqOldETag, true)
	relAfterReload()
	if wAfterReload.Code != http.StatusConflict {
		t.Fatalf("post-reload (navGeneration 1->2) busy poll with old ETag = %d, want 409", wAfterReload.Code)
	}

	// Re-prime cache at navGeneration=2, then confirm "No open pages available." returns 409 and clears cache.
	wGen2 := postBridge(b, "/live-viewport/frame", frameReq, true)
	if wGen2.Code != http.StatusOK {
		t.Fatalf("re-prime frame at navGeneration=2 = %d, want 200", wGen2.Code)
	}
	etagGen2 := wGen2.Header().Get("ETag")
	if etagGen2 == etagInitial {
		t.Fatalf("expected new ETag after navGeneration advance, still got %q", etagGen2)
	}

	// Case 2: Confirming no open pages returns 409 AND clears cached frame so a subsequent
	// busy lock with the old ETag must NOT serve the closed page's cached frame or 304.
	noPages.Store(true)
	wNoPages := postBridge(b, "/live-viewport/frame", frameReq, true)
	if wNoPages.Code != http.StatusConflict {
		t.Fatalf("no-open-pages frame = %d, want 409", wNoPages.Code)
	}
	relAfterClosed, err := op.holdBrowserCalls(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	reqClosedETag := frameReq
	reqClosedETag.IfNoneMatch = etagGen2
	wAfterClosedBusy := postBridge(b, "/live-viewport/frame", reqClosedETag, true)
	relAfterClosed()
	if wAfterClosedBusy.Code != http.StatusConflict {
		t.Fatalf("post-no-pages busy poll with old ETag = %d, want 409", wAfterClosedBusy.Code)
	}
}

func TestLiveViewportUserChromeConcurrentCloseLateReplyAndClientReuseRace(t *testing.T) {
	t.Parallel()
	b, m, op, run := testLiveViewportFixture(t)
	opCtx, opCancel := context.WithCancel(t.Context())
	op.ctx = opCtx
	op.cancel = opCancel
	op.spec.WorkingDirectory = t.TempDir()
	outDir := filepath.Join(op.spec.WorkingDirectory, ".linger", "browser-output", "race")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}

	frameA := makeTestJPEG(t, 640, 360, color.RGBA{R: 50, G: 160, B: 90, A: 255})
	shotEntered := make(chan struct{}, 2)
	releaseShot := make(chan struct{})
	var blockFirstShot atomic.Bool
	blockFirstShot.Store(true)

	client, _ := newTestMCPClient(t, func(method string, params json.RawMessage) (json.RawMessage, error) {
		var call struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(params, &call)
		if call.Name == "browser_observe_screenshot" {
			select {
			case shotEntered <- struct{}{}:
			default:
			}
			if blockFirstShot.Load() {
				<-releaseShot
			}
			return json.Marshal(map[string]any{
				"content": []map[string]string{
					{"type": "image", "mimeType": "image/jpeg", "data": base64.StdEncoding.EncodeToString(frameA)},
				},
			})
		}
		return json.Marshal(map[string]any{
			"content": []map[string]string{{"type": "text", "text": "### Page\n- Page URL: https://reused.example/\n- Page Title: Reused"}},
		})
	})

	session := &userChromeSession{
		key:    "race-key",
		client: client,
		output: outDir,
		inUse:  true,
	}
	m.userChromeSessions = map[string]*userChromeSession{session.key: session}
	chrome := &browserConnection{BrowserExecutable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
	op.browser = client
	op.userChromeSession = session
	op.recordViewportUserChromeSession(chrome, session)

	// Part 1: Frame capture times out while MCP reply is still in flight; op.close()
	// runs concurrently while serveLiveViewportFrame holds op.active. op.close()
	// must wait for serveLiveViewportFrame to finish before pooling session, and a
	// late reply arriving AFTER pooling/reuse must never write files or corrupt the
	// next task reusing the same mcpClient.
	frameReq := liveViewportFrameRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
		ViewportSessionID: "vp_test_1", Runs: []takeoverRun{run}, MaxWidth: 640, Quality: 70,
	}
	reqCtx, reqCancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer reqCancel()
	rawReq, _ := json.Marshal(frameReq)
	httpReq := httptest.NewRequest(http.MethodPost, "/live-viewport/frame", bytes.NewReader(rawReq)).WithContext(reqCtx)
	httpReq.Header.Set("Authorization", "Bearer "+b.secret)

	frameDone := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		b.ServeHTTP(w, httpReq)
		frameDone <- w.Code
	}()
	<-shotEntered

	// Start op.close() concurrently while frame capture is still in op.active.
	closeDone := make(chan error, 1)
	go func() {
		closeDone <- op.close()
	}()

	// Verify frame returns (cancelled by op.cancel / reqCtx) and close completes cleanly.
	code := <-frameDone
	if code != http.StatusConflict && code != http.StatusGone {
		t.Fatalf("frame during concurrent close = %d, want 409 or 410", code)
	}
	if err := <-closeDone; err != nil {
		t.Fatalf("op.close() returned unexpected error: %v", err)
	}
	if op.userChromeSession != nil {
		t.Fatal("expected op.close() to release and clear op.userChromeSession")
	}

	// Simulate second task checking out the SAME pooled client BEFORE the late
	// screenshot reply arrives, then release the late reply and run a normal call.
	m.mu.Lock()
	pooled := m.userChromeSessions[session.key]
	if pooled == nil || pooled.inUse || pooled.client != client {
		m.mu.Unlock()
		t.Fatalf("expected healthy session to be pooled for reuse, got %+v", pooled)
	}
	pooled.inUse = true
	if pooled.idle != nil {
		pooled.idle.Stop()
	}
	m.mu.Unlock()

	blockFirstShot.Store(false)
	close(releaseShot) // Late reply for timed-out observe screenshot now lands on stdout.
	time.Sleep(50 * time.Millisecond)

	// Next task reusing the same pooled client succeeds cleanly with zero stale reply mismatch.
	res, err := pooled.client.request(t.Context(), "tools/call", map[string]any{"name": "browser_snapshot", "arguments": map[string]any{}})
	if err != nil {
		t.Fatalf("reused client request after late observe reply failed: %v", err)
	}
	if !strings.Contains(string(res), "https://reused.example/") {
		t.Fatalf("unexpected reused client response: %s", res)
	}
	if entries, err := os.ReadDir(outDir); err != nil || len(entries) != 0 {
		t.Fatalf("expected zero disk files even after late reply, entries=%v err=%v", entries, err)
	}
}

func TestUserChromeBlockerLostOnClientExitOrRelayClose(t *testing.T) {
	prevTick := takeoverAwaitTickNanos.Swap(int64(25 * time.Millisecond))
	t.Cleanup(func() { takeoverAwaitTickNanos.Store(prevTick) })

	startPending := func(t *testing.T) (*takeoverBridge, *Manager, *operation, takeoverRun, *mcpClient, chan json.RawMessage, string) {
		t.Helper()
		b, m, op, run := testLiveViewportFixture(t)
		op.spec.WorkingDirectory = t.TempDir()
		op.ctx = t.Context()
		coverFrame := makeTestJPEG(t, 640, 400, color.RGBA{R: 180, G: 80, B: 40, A: 255})
		client, _ := newTestMCPClient(t, func(method string, _ json.RawMessage) (json.RawMessage, error) {
			return json.Marshal(map[string]any{
				"content": []map[string]string{
					{"type": "image", "mimeType": "image/jpeg", "data": base64.StdEncoding.EncodeToString(coverFrame)},
				},
			})
		})
		session := &userChromeSession{client: client}
		chrome := &browserConnection{BrowserExecutable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
		op.browser = client
		op.userChromeSession = session
		op.recordViewportUserChromeSession(chrome, session)
		op.pages.observe(json.RawMessage(`{"content":[{"type":"text","text":"### Page\n- Page URL: https://www.xiaohongshu.com/login\n- Page Title: Login"}]}`))

		ch := make(chan json.RawMessage, 1)
		go func() {
			res, ok := op.offerTakeover(t.Context(), json.RawMessage(`{"kind":"login_required","url":"https://www.xiaohongshu.com"}`))
			if !ok {
				ch <- nil
				return
			}
			ch <- res
		}()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			w := getBridge(b, "/browser-takeover/lifecycle", "", true)
			var snap takeoverLifecycleSnapshot
			if w.Code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &snap) == nil && snap.Active != nil {
				return b, m, op, run, client, ch, snap.Active.ID
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out waiting for pending user_chrome blocker")
		return nil, nil, nil, run, nil, nil, ""
	}

	// 1. Relay closed with NO user action -> auto-transitions to lost.
	t.Run("auto lost on relayClosed without user action", func(t *testing.T) {
		b, _, _, run, client, ch, id := startPending(t)
		client.setRelayClosed()
		select {
		case res := <-ch:
			if !strings.Contains(string(res), `"takeover":"lost"`) {
				t.Fatalf("expected auto lost on relayClosed, got %s", res)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for auto-lost on relayClosed")
		}
		wSt := postBridge(b, "/browser-takeover/decision-status", takeoverDecisionStatusRequest{ID: id, RunID: run.RunID}, true)
		if wSt.Code != http.StatusGone || !strings.Contains(wSt.Body.String(), `"lost"`) {
			t.Fatalf("decision-status after auto-lost = (%d, %q), want 410 lost", wSt.Code, wSt.Body.String())
		}
	})

	// 2. MCP child exits with NO user action -> auto-transitions immediately to lost.
	t.Run("auto lost on client exit without user action", func(t *testing.T) {
		_, _, _, _, client, ch, _ := startPending(t)
		_ = client.close()
		select {
		case res := <-ch:
			if !strings.Contains(string(res), `"takeover":"lost"`) {
				t.Fatalf("expected auto lost on client exit, got %s", res)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for auto-lost on client exit")
		}
	})

	// 3. Relay closed before tick -> decision-settle(return) returns 410 lost.
	t.Run("decision-settle return fails closed with 410 lost on relayClosed", func(t *testing.T) {
		takeoverAwaitTickNanos.Store(int64(time.Hour))
		defer takeoverAwaitTickNanos.Store(int64(25 * time.Millisecond))
		b, _, _, run, client, ch, id := startPending(t)
		client.setRelayClosed()
		w := postBridge(b, "/browser-takeover/decision-settle", takeoverDecisionSettleRequest{
			ID: id, RunID: run.RunID, Action: "return",
		}, true)
		if w.Code != http.StatusGone || !strings.Contains(w.Body.String(), `"lost"`) {
			t.Fatalf("decision-settle on relayClosed = (%d, %q), want 410 lost", w.Code, w.Body.String())
		}
		select {
		case res := <-ch:
			if !strings.Contains(string(res), `"takeover":"lost"`) {
				t.Fatalf("expected takeover=lost, got %s", res)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for lost result")
		}
	})

	// 4. Relay closed before tick -> leaseless POST /browser-takeover(return) returns 410 lost.
	t.Run("leaseless browser-takeover return fails closed with 410 lost on relayClosed", func(t *testing.T) {
		takeoverAwaitTickNanos.Store(int64(time.Hour))
		defer takeoverAwaitTickNanos.Store(int64(25 * time.Millisecond))
		b, _, _, run, client, ch, id := startPending(t)
		client.setRelayClosed()
		w := postBridge(b, "/browser-takeover", takeoverRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: id, Runs: []takeoverRun{run},
			Command: &takeoverCommand{Action: "return"},
		}, true)
		if w.Code != http.StatusGone {
			t.Fatalf("leaseless return on relayClosed = %d, want 410", w.Code)
		}
		select {
		case res := <-ch:
			if !strings.Contains(string(res), `"takeover":"lost"`) {
				t.Fatalf("expected takeover=lost, got %s", res)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for lost result")
		}
		wSt := postBridge(b, "/browser-takeover/decision-status", takeoverDecisionStatusRequest{ID: id, RunID: run.RunID}, true)
		if wSt.Code != http.StatusGone || !strings.Contains(wSt.Body.String(), `"lost"`) {
			t.Fatalf("decision-status after leaseless return lost = (%d, %q), want 410 lost", wSt.Code, wSt.Body.String())
		}
	})
}

func TestUserChromeReportBlockerBypassesOccupiedDesktopLane(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("report_blocker phone fast-path applies to darwin and windows")
	}
	b, m, op, run := testLiveViewportFixture(t)
	op.spec.WorkingDirectory = t.TempDir()
	op.ctx = t.Context()
	op.phoneReports = true
	op.userChrome = &browserConnection{BrowserExecutable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}

	coverFrame := makeTestJPEG(t, 640, 400, color.RGBA{R: 40, G: 130, B: 210, A: 255})
	browserClient, _ := newTestMCPClient(t, func(method string, _ json.RawMessage) (json.RawMessage, error) {
		return json.Marshal(map[string]any{
			"content": []map[string]string{
				{"type": "image", "mimeType": "image/jpeg", "data": base64.StdEncoding.EncodeToString(coverFrame)},
			},
		})
	})
	session := &userChromeSession{client: browserClient}
	op.browser = browserClient
	op.userChromeSession = session
	op.recordViewportUserChromeSession(op.userChrome, session)
	op.pages.observe(json.RawMessage(`{"content":[{"type":"text","text":"### Page\n- Page URL: https://www.xiaohongshu.com/explore\n- Page Title: Explore"}]}`))

	cuaClient, _ := newTestMCPClient(t, func(string, json.RawMessage) (json.RawMessage, error) {
		return nil, errors.New("cua driver should not be invoked for user_chrome report_blocker")
	})
	cua := &cuaSession{op: op, client: cuaClient}
	op.cua = cua

	// Pre-occupy desktopLane so any code path trying to acquire desktopLane blocks forever.
	_, releaseDesktop, err := m.holdLane(t.Context(), desktopLane)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseDesktop()

	// 1. Pause gate is STILL honored before returning pending.
	op.pauseGate.SetPaused(true)
	pausedCtx, pausedCancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
	defer pausedCancel()
	if _, err := cua.call(pausedCtx, "report_blocker", json.RawMessage(`{"kind":"login_required","url":"https://www.xiaohongshu.com"}`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected paused report_blocker to wait on pauseGate, got %v", err)
	}
	op.pauseGate.SetPaused(false)

	// 2. Retired Cua session validation is STILL preserved before returning pending.
	retiredCua := &cuaSession{op: op, client: cuaClient, lost: true}
	if _, err := retiredCua.call(t.Context(), "report_blocker", json.RawMessage(`{"kind":"login_required","url":"https://www.xiaohongshu.com"}`)); !errors.Is(err, errDriverGone) {
		t.Fatalf("expected retired cuaSession to return errDriverGone, got %v", err)
	}

	// 3. Wire real ui_exec runtime (with computer endpoint bound to cua.call) and
	// invoke v.reportBlocker while desktopLane stays held -> card emits and settles
	// cleanly on both "return" (done) and "cancel" (skip).
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	pwEntry, err := filepath.Abs("../../../../node_modules/@playwright/mcp/cli.js")
	if err != nil {
		t.Fatal(err)
	}

	identity := mcpproxy.OperationIdentity{OperationID: t.Name(), ExecutionLeaseID: "lease-1", RuntimeType: "codex"}
	op.identity = identity
	m.options = Options{NodePath: nodePath, PlaywrightEntry: pwEntry}
	set, err := mcpproxy.Open(t.Context(), nil, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = set.Close() })

	compTools := []tool{{Name: "report_blocker", InputSchema: reportBlockerSchema()}}
	compSrv, err := openToolServer(t.Context(), identity, compTools, cua.call, mcpproxy.LocalToolTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if err := set.AddLocal(mcpproxy.LocalBinding{
		Name: "computer", URL: compSrv.url, ToolNames: []string{"report_blocker"},
		WaitReady: compSrv.waitReady, Close: compSrv.server.Close,
	}); err != nil {
		t.Fatal(err)
	}
	browserTools := []tool{{Name: "browser_snapshot", InputSchema: schema(map[string]any{})}}
	browserSrv, err := openToolServer(t.Context(), identity, browserTools, func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"content":[{"type":"text","text":"### Page\n- Page URL: https://www.xiaohongshu.com/explore\n- Page Title: Explore\n### Snapshot\n- heading \"Sign in\" [ref=e1]"}]}`), nil
	}, mcpproxy.LocalToolTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if err := set.AddLocal(mcpproxy.LocalBinding{
		Name: "browser", URL: browserSrv.url, ToolNames: []string{"browser_snapshot"},
		WaitReady: browserSrv.waitReady, Close: browserSrv.server.Close,
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.BindUI(t.Context(), op.spec, identity, set); err != nil {
		t.Fatal(err)
	}
	clearReview, err := set.RegisterToolReviewer(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clearReview()

	var cfg struct {
		Servers map[string]struct {
			URL string `json:"url"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(set.Config(), &cfg); err != nil {
		t.Fatal(err)
	}
	uiURL := cfg.Servers["computer"].URL
	if uiURL == "" {
		t.Fatal("missing bound ui_exec endpoint")
	}
	callUIExec := func(seq uint64, code string) json.RawMessage {
		body, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": seq, "method": "tools/call",
			"params": map[string]any{"name": "ui_exec", "arguments": map[string]any{"code": code}},
		})
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, uiURL, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, reqErr := http.DefaultClient.Do(req)
		if reqErr != nil {
			t.Fatalf("ui_exec request failed: %v", reqErr)
		}
		defer resp.Body.Close()
		var envelope struct {
			Result json.RawMessage `json:"result"`
		}
		if decErr := json.NewDecoder(resp.Body).Decode(&envelope); decErr != nil {
			t.Fatalf("decode ui_exec response: %v", decErr)
		}
		return envelope.Result
	}

	for i, tc := range []struct {
		action     string
		wantStatus string
	}{
		{"return", "returned"},
		{"cancel", "cancelled"},
	} {
		op.mu.Lock()
		op.takeoverStopped = false
		op.chromeBlocked = ""
		op.mu.Unlock()
		execDone := make(chan json.RawMessage, 1)
		go func(seq uint64) {
			execDone <- callUIExec(seq, `let v = await ui.page(); return await v.reportBlocker("login_required");`)
		}(uint64(i + 1))

		var active *takeoverLifecycleActive
		dl := time.Now().Add(5 * time.Second)
		for time.Now().Before(dl) {
			w := getBridge(b, "/browser-takeover/lifecycle", "", true)
			var snap takeoverLifecycleSnapshot
			if w.Code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &snap) == nil && snap.Active != nil {
				active = snap.Active
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if active == nil {
			t.Fatalf("case %s: timed out waiting for user_chrome card while desktopLane was held", tc.action)
		}
		if active.Source != liveViewportSourceUserChrome || !active.HasCover || active.CanTakeover {
			t.Fatalf("case %s: unexpected active card %+v", tc.action, active)
		}
		wSettle := postBridge(b, "/browser-takeover/decision-settle", takeoverDecisionSettleRequest{
			ID: active.ID, RunID: run.RunID, Action: tc.action,
		}, true)
		if wSettle.Code != http.StatusOK || !strings.Contains(wSettle.Body.String(), `"`+tc.wantStatus+`"`) {
			t.Fatalf("case %s: settle = (%d, %q), want 200 %s", tc.action, wSettle.Code, wSettle.Body.String(), tc.wantStatus)
		}
		select {
		case res := <-execDone:
			if !strings.Contains(string(res), `"takeover":"`+tc.wantStatus+`"`) {
				t.Fatalf("case %s: ui_exec result = %s, want takeover=%s", tc.action, res, tc.wantStatus)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("case %s: timed out waiting for ui_exec to return", tc.action)
		}
	}
}
