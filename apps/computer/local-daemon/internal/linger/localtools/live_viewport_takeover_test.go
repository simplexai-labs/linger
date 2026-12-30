package localtools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestLiveViewportObserveUpgradeDesktopWindowLifecycleAndRollback(t *testing.T) {
	origEveryday := everydayChromePID
	everydayChromePID = func(context.Context) (int, string, error) { return 0, "", nil }
	t.Cleanup(func() { everydayChromePID = origEveryday })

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

func TestLiveViewportObserveUpgradeAgentBrowserLifecycleAndCloseRace(t *testing.T) {
	jpg := makeTestJPEG(t, 400, 300, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	cdpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		attached := false
		width := 1280.0
		height := 800.0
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
			switch req.Method {
			case "Target.getTargets":
				_ = conn.WriteJSON(map[string]any{
					"id": req.ID,
					"result": map[string]any{
						"targetInfos": []map[string]any{
							{"type": "page", "targetId": "target_1", "url": "https://example.com/login", "attached": attached},
						},
					},
				})
			case "Target.attachToTarget":
				attached = true
				_ = conn.WriteJSON(map[string]any{
					"id":     req.ID,
					"result": map[string]any{"sessionId": "cdp_sess_1"},
				})
			case "Target.detachFromTarget":
				attached = false
				_ = conn.WriteJSON(map[string]any{"id": req.ID, "result": map[string]any{}})
			case "Page.getFrameTree":
				_ = conn.WriteJSON(map[string]any{
					"id":        req.ID,
					"sessionId": req.SessionID,
					"result": map[string]any{
						"frameTree": map[string]any{
							"frame": map[string]any{
								"id":             "target_1",
								"loaderId":       "loader_1",
								"url":            "https://example.com/login",
								"securityOrigin": "https://example.com",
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
							"clientWidth":  width,
							"clientHeight": height,
							"pageX":        0,
							"pageY":        0,
							"scale":        1,
						},
						"cssContentSize": map[string]any{
							"width":  width,
							"height": height,
						},
					},
				})
			case "Emulation.setDeviceMetricsOverride":
				var p struct {
					Width  float64 `json:"width"`
					Height float64 `json:"height"`
				}
				if json.Unmarshal(req.Params, &p) == nil && p.Width > 0 && p.Height > 0 {
					width, height = p.Width, p.Height
				}
				_ = conn.WriteJSON(map[string]any{"id": req.ID, "sessionId": req.SessionID, "result": map[string]any{}})
			case "Page.createIsolatedWorld":
				_ = conn.WriteJSON(map[string]any{
					"id":        req.ID,
					"sessionId": req.SessionID,
					"result":    map[string]any{"executionContextId": 1},
				})
			case "Runtime.evaluate":
				_ = conn.WriteJSON(map[string]any{
					"id":        req.ID,
					"sessionId": req.SessionID,
					"result":    map[string]any{"result": map[string]any{"type": "number", "value": 0}},
				})
			case "Page.captureScreenshot":
				_ = conn.WriteJSON(map[string]any{
					"id":        req.ID,
					"sessionId": req.SessionID,
					"result":    map[string]any{"data": base64.StdEncoding.EncodeToString(jpg)},
				})
			default:
				_ = conn.WriteJSON(map[string]any{"id": req.ID, "sessionId": req.SessionID, "result": map[string]any{}})
			}
		}
	}))
	defer cdpServer.Close()
	wsURL := "ws" + strings.TrimPrefix(cdpServer.URL, "http")

	t.Run("failed viewport setup resumes proxy and keeps observing frame healthy", func(t *testing.T) {
		b, m, op, run := testLiveViewportFixture(t)
		proxy := &nativeCDPProxy{active: false, pages: map[string]string{"s1": "target_1"}}
		op.nativeBrowser = &nativeBrowser{webSocketEndpoint: wsURL, done: make(chan struct{})}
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
			targetOp.pages.forgetBeforeReturn()
			targetOp.pages.setReturnedTarget("target_1", takeoverOrigin(rawURL))
			return &takeoverPage{origin: takeoverOrigin(rawURL), targetID: "target_1"}, nil
		}
		w := postBridge(b, "/live-viewport/control", liveViewportControlRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
			ViewportSessionID: op.viewportSessionID, Runs: []takeoverRun{run}, Action: "takeover",
		}, true)
		if w.Code != http.StatusGone {
			t.Fatalf("expected 410 when fake takeoverPage has no CDP websocket, got %d (%s)", w.Code, w.Body.String())
		}
		// nativeCDPProxy must stay paused outside an active host action receipt.
		proxy.mu.Lock()
		active := proxy.active
		proxy.mu.Unlock()
		if active {
			t.Fatal("nativeProxy must remain paused after failed agent_browser upgrade")
		}
		if op.pauseGate.IsPaused() {
			t.Fatal("pauseGate was not rolled back after failed agent_browser upgrade")
		}
		if retID, _ := op.pages.returnedTarget(); retID != "target_1" {
			t.Fatalf("returnedTarget = %q, want target_1 preserved after dropped browser session", retID)
		}
		// Pausing re-enables read-only frame observation over the preserved returnedTarget.
		pw := postBridge(b, "/live-viewport/control", liveViewportControlRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
			ViewportSessionID: op.viewportSessionID, Runs: []takeoverRun{run}, Action: "pause",
		}, true)
		if pw.Code != http.StatusOK {
			t.Fatalf("pause after rollback = %d, want 200", pw.Code)
		}
		fw := postBridge(b, "/live-viewport/frame", liveViewportFrameRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
			ViewportSessionID: op.viewportSessionID, Runs: []takeoverRun{run},
		}, true)
		if fw.Code != http.StatusOK {
			t.Fatalf("frame after rollback+pause = %d, want 200", fw.Code)
		}
	})

	t.Run("release keeps returnedTarget for paused frame and second upgrade; return keeps returnedTarget for Agent", func(t *testing.T) {
		b, m, op, run := testLiveViewportFixture(t)
		proxy := &nativeCDPProxy{active: false, pages: map[string]string{"s1": "target_1"}}
		op.nativeBrowser = &nativeBrowser{webSocketEndpoint: wsURL, done: make(chan struct{})}
		op.nativeProxy = proxy
		op.pages.mu.Lock()
		op.pages.url = "https://example.com/login"
		op.pages.targetID = "target_1"
		op.pages.mu.Unlock()
		op.recordViewportAgentBrowser(op.nativeBrowser, proxy)

		var pinCalls int
		m.pinTakeoverPageFn = func(ctx context.Context, targetOp *operation, rawURL string) (*takeoverPage, error) {
			pinCalls++
			// Mirror real pinTakeoverPage: drop Playwright, forget current(), record returnedTarget.
			if targetOp.nativeProxy != nil {
				targetOp.nativeProxy.pause()
			}
			targetOp.pages.forgetBeforeReturn()
			targetOp.pages.setReturnedTarget("target_1", takeoverOrigin(rawURL))
			p := &takeoverPage{origin: takeoverOrigin(rawURL), targetID: "target_1", wsEndpoint: wsURL}
			if err := p.connect(ctx, targetOp.nativeBrowser); err != nil {
				return nil, err
			}
			var attachedResp struct{ SessionID string }
			if err := p.call(ctx, "Target.attachToTarget", map[string]any{"targetId": p.targetID, "flatten": true}, &attachedResp); err != nil {
				return nil, err
			}
			p.sessionID = attachedResp.SessionID
			return p, nil
		}

		// 1st observe -> takeover upgrade.
		w := postBridge(b, "/live-viewport/control", liveViewportControlRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
			ViewportSessionID: op.viewportSessionID, Runs: []takeoverRun{run}, Action: "takeover",
		}, true)
		if w.Code != http.StatusOK {
			t.Fatalf("1st agent_browser upgrade = (%d, %s), want 200", w.Code, w.Body.String())
		}
		var ctrlResp liveViewportControlResponse
		_ = json.Unmarshal(w.Body.Bytes(), &ctrlResp)

		// Release drops back to observing (paused=true) while preserving returnedTarget.
		rw := postBridge(b, "/browser-takeover", takeoverRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
			ID: ctrlResp.Takeover.ID, Runs: []takeoverRun{run},
			Command: &takeoverCommand{Action: "release", Lease: ctrlResp.Lease},
		}, true)
		if rw.Code != http.StatusOK {
			t.Fatalf("release = (%d, %s), want 200", rw.Code, rw.Body.String())
		}
		retID, retOrigin := op.pages.returnedTarget()
		if retID != "target_1" || retOrigin != "https://example.com" {
			t.Fatalf("returnedTarget after release = (%q, %q), want (target_1, https://example.com)", retID, retOrigin)
		}
		if !op.pauseGate.IsPaused() {
			t.Fatal("pauseGate must remain paused after release")
		}
		// While paused with returnedTarget preserved, read-only observing frame still succeeds via returnedTarget.
		fw := postBridge(b, "/live-viewport/frame", liveViewportFrameRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
			ViewportSessionID: op.viewportSessionID, Runs: []takeoverRun{run},
		}, true)
		if fw.Code != http.StatusOK {
			t.Fatalf("paused frame after release = %d, want 200", fw.Code)
		}

		// 2nd upgrade (now with op.pages.current() empty & op.browser == nil) must succeed using real pinObserveTakeoverPage.
		m.pinTakeoverPageFn = nil
		op.nativeProxy = nil // Also simulate pooled session where dropBrowserSession cleared nativeProxy.
		w = postBridge(b, "/live-viewport/control", liveViewportControlRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
			ViewportSessionID: op.viewportSessionID, Runs: []takeoverRun{run}, Action: "takeover",
		}, true)
		if w.Code != http.StatusOK {
			t.Fatalf("2nd agent_browser upgrade via pinObserveTakeoverPage = (%d, %s), want 200", w.Code, w.Body.String())
		}
		_ = json.Unmarshal(w.Body.Bytes(), &ctrlResp)

		// Explicit return resumes pauseGate while preserving returnedTarget so Agent must run browser_snapshot.
		rw = postBridge(b, "/browser-takeover", takeoverRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
			ID: ctrlResp.Takeover.ID, Runs: []takeoverRun{run},
			Command: &takeoverCommand{Action: "return", Lease: ctrlResp.Lease},
		}, true)
		if rw.Code != http.StatusOK {
			t.Fatalf("return = (%d, %s), want 200", rw.Code, rw.Body.String())
		}
		if op.pauseGate.IsPaused() {
			t.Fatal("pauseGate must resume after explicit return")
		}
		retID, retOrigin = op.pages.returnedTarget()
		if retID != "target_1" || retOrigin != "https://example.com" {
			t.Fatalf("returnedTarget after return = (%q, %q), want preserved for BROWSER_OBSERVE_REQUIRED", retID, retOrigin)
		}
		if pinCalls != 1 {
			t.Fatalf("initial pinCalls = %d, want 1", pinCalls)
		}
	})

	t.Run("concurrent op.close waits for monitorObserveTakeover without racing op.nativeProxy", func(t *testing.T) {
		b, m, op, run := testLiveViewportFixture(t)
		proxy := &nativeCDPProxy{active: true, server: &http.Server{}, pages: map[string]string{"s1": "target_1"}}
		op.nativeBrowser = &nativeBrowser{webSocketEndpoint: wsURL, done: make(chan struct{})}
		op.nativeProxy = proxy
		op.pages.setReturnedTarget("target_1", "https://example.com")
		op.recordViewportAgentBrowser(op.nativeBrowser, proxy)

		w := postBridge(b, "/live-viewport/control", liveViewportControlRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
			ViewportSessionID: op.viewportSessionID, Runs: []takeoverRun{run}, Action: "takeover",
		}, true)
		if w.Code != http.StatusOK {
			t.Fatalf("upgrade before op.close = (%d, %s), want 200", w.Code, w.Body.String())
		}
		// op.close() cancels op.ctx, waits on op.active.Wait() for monitorObserveTakeover
		// cleanupFn to finish, and only then tears down op.nativeProxy.
		if err := op.close(); err != nil {
			t.Fatalf("op.close() error = %v", err)
		}
		if op.viewportTakeoverBusy.Load() {
			t.Fatal("viewportTakeoverBusy remained true after op.close() waited for monitorObserveTakeover")
		}
		m.mu.Lock()
		delete(m.operations, op)
		m.mu.Unlock()
	})

	t.Run("drains in-flight nativeBrowserCall with cleared targetID and returns 409 on drain timeout", func(t *testing.T) {
		// Subcase A: in-flight nativeBrowserCall holds holdBrowserCalls + browserLane
		// with targetID temporarily cleared, then finishes after the upgrade enters
		// upgradeAgentBrowserFromObserve (op.viewportTakeoverBusy == true) and restores
		// url + targetID -> upgrade must wait and succeed with 200 under the full drain budget.
		b, m, op, run := testLiveViewportFixture(t)
		proxy := &nativeCDPProxy{active: false, pages: map[string]string{"s1": "target_1"}}
		op.nativeBrowser = &nativeBrowser{webSocketEndpoint: wsURL, done: make(chan struct{})}
		op.nativeProxy = proxy
		pr, pw := io.Pipe()
		t.Cleanup(func() { _ = pr.Close(); _ = pw.Close() })
		exited := make(chan struct{})
		close(exited)
		op.browser = &mcpClient{stdin: pw, stop: func() {}, done: make(chan struct{}), exited: exited}
		// Simulate mid-requestBrowserTimed state: url may be stale/empty and targetID is cleared.
		op.pages.mu.Lock()
		op.pages.url = "https://example.com/login"
		op.pages.targetID = ""
		op.pages.mu.Unlock()
		op.recordViewportAgentBrowser(op.nativeBrowser, proxy)

		releaseCalls, err := op.holdBrowserCalls(t.Context())
		if err != nil {
			t.Fatalf("holdBrowserCalls: %v", err)
		}
		_, releaseLane, err := m.holdLane(t.Context(), browserLane(op.spec.AgentID))
		if err != nil {
			releaseCalls()
			t.Fatalf("holdLane: %v", err)
		}
		go func() {
			deadline := time.Now().Add(2 * time.Second)
			for !op.viewportTakeoverBusy.Load() && time.Now().Before(deadline) {
				time.Sleep(2 * time.Millisecond)
			}
			op.pages.mu.Lock()
			op.pages.url = "https://example.com/login"
			op.pages.targetID = "target_1"
			op.pages.mu.Unlock()
			releaseLane()
			releaseCalls()
		}()

		w := postBridge(b, "/live-viewport/control", liveViewportControlRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
			ViewportSessionID: op.viewportSessionID, Runs: []takeoverRun{run}, Action: "takeover",
		}, true)
		if w.Code != http.StatusOK {
			t.Fatalf("agent_browser upgrade draining in-flight call = (%d, %s), want 200", w.Code, w.Body.String())
		}
		var ctrlResp liveViewportControlResponse
		if err := json.Unmarshal(w.Body.Bytes(), &ctrlResp); err != nil || ctrlResp.Takeover == nil {
			t.Fatalf("decode upgrade response: %v (%s)", err, w.Body.String())
		}
		rw := postBridge(b, "/browser-takeover", takeoverRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
			ID: ctrlResp.Takeover.ID, Runs: []takeoverRun{run},
			Command: &takeoverCommand{Action: "return", Lease: ctrlResp.Lease},
		}, true)
		if rw.Code != http.StatusOK {
			t.Fatalf("return after drained upgrade = (%d, %s), want 200", rw.Code, rw.Body.String())
		}

		// Subcase B: in-flight nativeBrowserCall holds holdBrowserCalls past a short drain
		// deadline while targetID and url are empty -> must return 409 AGENT_ACTION_IN_FLIGHT
		// (never premature 410 BROWSER_TAKEOVER_GONE) and roll back pauseGate cleanly.
		origDrain := liveViewportTakeoverDrainLimit
		liveViewportTakeoverDrainLimit = 180 * time.Millisecond
		t.Cleanup(func() { liveViewportTakeoverDrainLimit = origDrain })
		b2, m2, op2, run2 := testLiveViewportFixture(t)
		proxy2 := &nativeCDPProxy{active: false, pages: map[string]string{"s1": "target_1"}}
		op2.nativeBrowser = &nativeBrowser{webSocketEndpoint: wsURL, done: make(chan struct{})}
		op2.nativeProxy = proxy2
		op2.pages.mu.Lock()
		op2.pages.url = ""
		op2.pages.targetID = ""
		op2.pages.mu.Unlock()
		op2.recordViewportAgentBrowser(op2.nativeBrowser, proxy2)

		releaseCalls2, err := op2.holdBrowserCalls(t.Context())
		if err != nil {
			t.Fatalf("holdBrowserCalls2: %v", err)
		}
		defer releaseCalls2()

		w2 := postBridge(b2, "/live-viewport/control", liveViewportControlRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
			ViewportSessionID: op2.viewportSessionID, Runs: []takeoverRun{run2}, Action: "takeover",
		}, true)
		if w2.Code != http.StatusConflict || decodeErrCode(t, w2) != "AGENT_ACTION_IN_FLIGHT" {
			t.Fatalf("timed-out drain upgrade = (%d, %s), want 409 AGENT_ACTION_IN_FLIGHT", w2.Code, w2.Body.String())
		}
		if op2.pauseGate.IsPaused() {
			t.Fatal("pauseGate was not rolled back after 409 AGENT_ACTION_IN_FLIGHT drain timeout")
		}
		laneCtx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		_, relDesktop, err := m2.holdLane(laneCtx, desktopLane)
		if err != nil {
			t.Fatalf("desktopLane leaked after drain timeout: %v", err)
		}
		relDesktop()
	})
}

func TestObserveTakeoverUpgradePreservesPauseOn409B(t *testing.T) {
	origEveryday := everydayChromePID
	everydayChromePID = func(context.Context) (int, string, error) { return 0, "", nil }
	t.Cleanup(func() { everydayChromePID = origEveryday })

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

func TestObserveTakeoverCleanupGuardAndReservingBlocksPauseResume(t *testing.T) {
	b, m, op, run := testLiveViewportFixture(t)
	jpg := makeTestJPEG(t, 300, 200, color.RGBA{R: 30, G: 60, B: 90, A: 255})
	backend := &fakeDesktopWindowBackend{
		probeState: desktopWindowProbe{
			Exists:       true,
			OnScreen:     true,
			Bounds:       desktopWindowBounds{X: 10, Y: 10, Width: 300, Height: 200},
			FrontAllowed: true,
		},
		frameJPEG: jpg,
		frameW:    300,
		frameH:    200,
	}
	m.desktopBusyFn = backend.checkDesktopBusy
	m.desktopTakeoverBackendFn = func() desktopWindowBackend { return backend }
	m.captureLiveViewportFrameFn = func(context.Context, *operation, liveViewportCaptureSpec) ([]byte, int, int, error) {
		return jpg, 300, 200, nil
	}
	m.recordComputerUseWindow(op, 555, "com.apple.calculator", "Calculator", 7777)

	// 1. While a takeover upgrade is reserving (Step 1..3), concurrent pause/resume
	//    on the same session must return 409 Conflict instead of racing pauseGate.
	b.mu.Lock()
	b.reserving = true
	b.reservingSessionID = op.viewportSessionID
	b.mu.Unlock()
	for _, act := range []string{"pause", "resume"} {
		cw := postBridge(b, "/live-viewport/control", liveViewportControlRequest{
			PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
			ViewportSessionID: op.viewportSessionID, Action: act, Runs: []takeoverRun{run},
		}, true)
		if cw.Code != http.StatusConflict {
			t.Fatalf("%s during reserving returned %d, want 409", act, cw.Code)
		}
	}
	b.mu.Lock()
	b.reserving = false
	b.reservingSessionID = ""
	b.mu.Unlock()

	// 2. SetTakeoverFrozen(true) must ignore an unpaused pauseGate.
	op.pauseGate.SetTakeoverFrozen(true)
	_, frozen, _, _ := op.pauseGate.snapshotState()
	if frozen {
		t.Fatal("SetTakeoverFrozen(true) must be a no-op when pauseGate is unpaused")
	}

	// 3. While h1's cleanupFn is running (b.cleaningHandoff != nil), a second
	//    observe-to-takeover upgrade AND pause/resume must return 409, and after
	//    cleanupFn finishes the slot opens cleanly.
	cleanupStarted := make(chan struct{})
	cleanupRelease := make(chan struct{})
	h1 := &handoff{
		desktop:               m.lane(desktopLane),
		ctx:                   t.Context(),
		run:                   op.takeoverRunKey(),
		id:                    "to_clean_1",
		kind:                  "user_requested",
		status:                "controlled",
		expires:               time.Now().Add(10 * time.Minute),
		done:                  make(chan struct{}),
		sessionID:             op.viewportSessionID,
		source:                liveViewportSourceDesktopWindow,
		originatedFromObserve: true,
		cleanupFn: func(string) {
			close(cleanupStarted)
			<-cleanupRelease
		},
	}
	b.mu.Lock()
	b.current = h1
	b.mu.Unlock()

	revokeDone := make(chan struct{})
	go func() {
		b.revoke()
		close(revokeDone)
	}()
	<-cleanupStarted

	if !b.hasActiveTakeover() {
		t.Fatal("hasActiveTakeover must remain true while cleaningHandoff is running")
	}
	uw := postBridge(b, "/live-viewport/control", liveViewportControlRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
		ViewportSessionID: op.viewportSessionID, Action: "takeover", Runs: []takeoverRun{run},
	}, true)
	if uw.Code != http.StatusConflict || decodeErrCode(t, uw) != "TAKEOVER_BUSY" {
		t.Fatalf("takeover during cleanup = (%d, %s), want 409 TAKEOVER_BUSY", uw.Code, uw.Body.String())
	}
	pw := postBridge(b, "/live-viewport/control", liveViewportControlRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
		ViewportSessionID: op.viewportSessionID, Action: "pause", Runs: []takeoverRun{run},
	}, true)
	if pw.Code != http.StatusConflict {
		t.Fatalf("pause during cleanup = %d, want 409", pw.Code)
	}

	close(cleanupRelease)
	<-revokeDone
	if b.hasActiveTakeover() {
		t.Fatal("hasActiveTakeover remained true after cleanup completed")
	}
}

func TestObserveTakeoverReturnWithZeroRemainingPauseBudgetDoesNotAbortWait(t *testing.T) {
	b, m, op, run := testLiveViewportFixture(t)
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	gate := newPauseGate(100 * time.Millisecond)
	gate.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	op.pauseGate = gate

	jpg := makeTestJPEG(t, 300, 200, color.RGBA{R: 30, G: 60, B: 90, A: 255})
	backend := &fakeDesktopWindowBackend{
		probeState: desktopWindowProbe{
			Exists:       true,
			OnScreen:     true,
			Bounds:       desktopWindowBounds{X: 10, Y: 10, Width: 300, Height: 200},
			FrontAllowed: true,
		},
		frameJPEG: jpg,
		frameW:    300,
		frameH:    200,
	}
	m.desktopBusyFn = backend.checkDesktopBusy
	m.desktopTakeoverBackendFn = func() desktopWindowBackend { return backend }
	m.captureLiveViewportFrameFn = func(context.Context, *operation, liveViewportCaptureSpec) ([]byte, int, int, error) {
		return jpg, 300, 200, nil
	}
	m.recordComputerUseWindow(op, 555, "com.apple.calculator", "Calculator", 7777)

	// Exhaust the entire 100ms observe pause budget while already paused, then upgrade.
	if _, _, err := gate.TrySetPaused(true); err != nil {
		t.Fatalf("initial pause: %v", err)
	}
	clockMu.Lock()
	now = now.Add(150 * time.Millisecond)
	clockMu.Unlock()

	uw := postBridge(b, "/live-viewport/control", liveViewportControlRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1",
		ViewportSessionID: op.viewportSessionID, Action: "takeover", Runs: []takeoverRun{run},
	}, true)
	if uw.Code != http.StatusOK {
		t.Fatalf("upgrade while paused at zero remaining budget = (%d, %s), want 200", uw.Code, uw.Body.String())
	}
	var ctrlResp liveViewportControlResponse
	if err := json.Unmarshal(uw.Body.Bytes(), &ctrlResp); err != nil || ctrlResp.Takeover == nil {
		t.Fatalf("decode upgrade response: %v (%s)", err, uw.Body.String())
	}

	waitEntered := make(chan struct{}, 1)
	gate.mu.Lock()
	gate.onWaitEnter = func() {
		select {
		case waitEntered <- struct{}{}:
		default:
		}
	}
	gate.mu.Unlock()

	waitErrCh := make(chan error, 1)
	go func() {
		_, _, err := gate.Wait(t.Context())
		waitErrCh <- err
	}()
	<-waitEntered

	// Returning must atomically clear frozen+paused via TrySetPaused(false) so
	// Wait returns nil instead of errPauseBudgetExceeded.
	rw := postBridge(b, "/browser-takeover", takeoverRequest{
		PhoneID: "phone_1", SessionID: "sess_1", RoomID: "room_1", ID: ctrlResp.Takeover.ID, Runs: []takeoverRun{run},
		Command: &takeoverCommand{Action: "return", Lease: ctrlResp.Lease},
	}, true)
	if rw.Code != http.StatusOK {
		t.Fatalf("return = (%d, %s), want 200", rw.Code, rw.Body.String())
	}
	select {
	case err := <-waitErrCh:
		if err != nil {
			t.Fatalf("gate.Wait returned %v on return with exhausted budget, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for gate.Wait to unblock on return")
	}

	// Now unpaused with 0 remaining pause budget: discovery must advertise canTakeover=false.
	resp := b.resolveViewportState(liveViewportRequest{Runs: []takeoverRun{run}})
	if resp.Viewport == nil {
		t.Fatal("expected observing viewport after return")
	}
	if resp.Viewport.CanPause || resp.Viewport.CanTakeover {
		t.Fatalf("exhausted pause budget viewport = (canPause=%v, canTakeover=%v), want (false, false)", resp.Viewport.CanPause, resp.Viewport.CanTakeover)
	}
}

func TestObserveTakeoverRevokeDrainsOpMuAndPreservesReturnedCleanupState(t *testing.T) {
	b, _, op, run := testLiveViewportFixture(t)

	// Subcase 1: revoke() must wait for an in-flight h.opMu holder before
	// running cleanupFn and clearing cleaningHandoff.
	var cleanupStarted atomic.Bool
	cleanupDone := make(chan string, 1)
	h1 := &handoff{
		id:                    "to-drain-opmu",
		run:                   run,
		originatedFromObserve: true,
		status:                "controlled",
		expires:               time.Now().Add(time.Minute),
		done:                  make(chan struct{}),
		cleanupFn: func(state string) {
			cleanupStarted.Store(true)
			cleanupDone <- state
		},
	}
	b.mu.Lock()
	b.current = h1
	b.mu.Unlock()

	h1.opMu.Lock()
	revokeDone := make(chan struct{})
	go func() {
		b.revoke()
		close(revokeDone)
	}()

	// Wait until revoke() has sealed h1 and set cleaningHandoff while blocked on h1.opMu.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		cleaning := b.cleaningHandoff == h1 && h1.status == "cancelled"
		b.mu.Unlock()
		if cleaning {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if cleanupStarted.Load() {
		t.Fatal("revoke() ran cleanupFn before draining h.opMu")
	}
	select {
	case <-revokeDone:
		t.Fatal("revoke() returned while h.opMu was still held")
	default:
	}

	h1.opMu.Unlock()
	select {
	case <-revokeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("revoke() did not finish after h.opMu released")
	}
	if got := <-cleanupDone; got != "cancelled" {
		t.Fatalf("revoke cleanup state = %q, want cancelled", got)
	}

	// Subcase 2: if h2 was already sealed as "returned" before a racing revoke()
	// or expired handleWithMeta poll runs, runHandoffCleanup must use the sealed
	// "returned" status (unpausing op.pauseGate), never overwrite it with
	// "cancelled" or "expired".
	if _, _, err := op.pauseGate.TrySetPaused(true); err != nil {
		t.Fatalf("expected initial pause: %v", err)
	}
	op.pauseGate.SetTakeoverFrozen(true)
	gotState := make(chan string, 1)
	h2 := &handoff{
		id:                    "to-returned-race",
		run:                   run,
		originatedFromObserve: true,
		status:                "controlled",
		expires:               time.Now().Add(-time.Second),
		done:                  make(chan struct{}),
		cleanupFn: func(state string) {
			if state == "returned" {
				op.pauseGate.TrySetPaused(false)
			} else {
				op.pauseGate.SetTakeoverFrozen(false)
			}
			gotState <- state
		},
	}
	b.mu.Lock()
	b.current = h2
	b.finishHandoffLocked(h2, "returned", false)
	b.mu.Unlock()

	// Racing revoke() wins cleanupOnce.Do on the already-returned handoff.
	b.revoke()
	if got := <-gotState; got != "returned" {
		t.Fatalf("racing revoke cleanup state = %q, want returned", got)
	}
	if op.pauseGate.IsPaused() {
		t.Fatal("expected pauseGate unpaused after returned handoff cleanup won by racing revoke()")
	}
}
