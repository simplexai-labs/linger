package localtools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newTestMCPClient(t *testing.T, handler func(method string, params json.RawMessage) (json.RawMessage, error)) (*mcpClient, *atomic.Bool) {
	return newTestMCPClientWithReplyHook(t, handler, nil)
}

func newTestMCPClientWithReplyHook(t *testing.T, handler func(method string, params json.RawMessage) (json.RawMessage, error), onReplyWritten func(uint64)) (*mcpClient, *atomic.Bool) {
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
			if onReplyWritten != nil {
				onReplyWritten(req.ID)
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
				"isError":           true,
				"structuredContent": map[string]string{"code": "NO_OPEN_PAGES"},
				"content":           []map[string]string{{"type": "text", "text": "### Error\nNo open pages available."}},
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

func TestLiveViewportUserChromePageGenerationInvalidation(t *testing.T) {
	t.Parallel()
	b, _, op, run := testLiveViewportFixture(t)
	b.captureTimeout = 900 * time.Millisecond
	b.userChromeBusyWait = 250 * time.Millisecond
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
	enteredHoldWait := make(chan struct{})
	b.beforeUserChromeHoldWait = func() {
		close(enteredHoldWait)
	}
	midDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req304 := frameReq
		req304.IfNoneMatch = etagA
		midDone <- postBridge(b, "/live-viewport/frame", req304, true)
	}()
	<-enteredHoldWait
	op.bumpViewportPageGen()
	wMid := <-midDone
	b.beforeUserChromeHoldWait = nil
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
	op.viewportLastAt = time.Now().Add(-(userChromeFrameCacheTTL - 100*time.Millisecond))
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
	b.captureTimeout = 900 * time.Millisecond
	b.userChromeBusyWait = 250 * time.Millisecond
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
					"isError":           true,
					"structuredContent": map[string]string{"code": "NO_OPEN_PAGES"},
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
	firstReplyWritten := make(chan struct{}, 1)
	var firstReplySent atomic.Bool
	var blockFirstShot atomic.Bool
	blockFirstShot.Store(true)

	client, _ := newTestMCPClientWithReplyHook(t, func(method string, params json.RawMessage) (json.RawMessage, error) {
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
	}, func(_ uint64) {
		if firstReplySent.CompareAndSwap(false, true) {
			close(firstReplyWritten)
		}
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
	reqCtx, reqCancel := context.WithTimeout(t.Context(), 650*time.Millisecond)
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
	<-firstReplyWritten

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

func TestUserChromeStructuredErrorTimeoutBudgetAndSourcePageGen(t *testing.T) {
	t.Parallel()
	_, _, op, _ := testLiveViewportFixture(t)
	op.ctx = t.Context()

	// 1. decodeMCPImageBytes classifies NO_OPEN_PAGES strictly via structuredContent.code,
	// never by matching English error prose.
	proseOnly := json.RawMessage(`{"isError":true,"content":[{"type":"text","text":"### Error\nNo open pages available."}]}`)
	if _, err := decodeMCPImageBytes(proseOnly); errors.Is(err, errViewportNoOpenPages) {
		t.Fatal("decodeMCPImageBytes must not match unstructured prose for errViewportNoOpenPages")
	}
	structured := json.RawMessage(`{"isError":true,"structuredContent":{"code":"NO_OPEN_PAGES"},"content":[{"type":"text","text":"### Error\nTarget page, context or browser has been closed"}]}`)
	if _, err := decodeMCPImageBytes(structured); !errors.Is(err, errViewportNoOpenPages) {
		t.Fatalf("decodeMCPImageBytes structured NO_OPEN_PAGES err = %v, want errViewportNoOpenPages", err)
	}

	// 2. captureUserChromeReadOnlyJPEG rejects remaining budget < 500ms early without invoking MCP,
	// and passes a timeoutMs strictly shorter than ctx's deadline when budget >= 500ms.
	var mcpCalls atomic.Int32
	var gotTimeoutMs atomic.Int64
	frameA := makeTestJPEG(t, 320, 200, color.RGBA{R: 12, G: 34, B: 56, A: 255})
	client, _ := newTestMCPClient(t, func(_ string, params json.RawMessage) (json.RawMessage, error) {
		mcpCalls.Add(1)
		var call struct {
			Arguments struct {
				TimeoutMs int `json:"timeoutMs"`
			} `json:"arguments"`
		}
		_ = json.Unmarshal(params, &call)
		gotTimeoutMs.Store(int64(call.Arguments.TimeoutMs))
		return json.Marshal(map[string]any{
			"content": []map[string]string{
				{"type": "image", "mimeType": "image/jpeg", "data": base64.StdEncoding.EncodeToString(frameA)},
			},
		})
	})

	shortCtx, cancelShort := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancelShort()
	if _, _, _, err := captureUserChromeReadOnlyJPEG(shortCtx, op, client, liveViewportCaptureSpec{MaxWidth: 640, Quality: 70}); err == nil {
		t.Fatal("expected captureUserChromeReadOnlyJPEG to fail fast when remaining budget < 500ms")
	}
	if mcpCalls.Load() != 0 {
		t.Fatalf("expected zero MCP calls on <500ms budget, got %d", mcpCalls.Load())
	}

	okCtx, cancelOK := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancelOK()
	if _, _, _, err := captureUserChromeReadOnlyJPEG(okCtx, op, client, liveViewportCaptureSpec{MaxWidth: 640, Quality: 70}); err != nil {
		t.Fatalf("captureUserChromeReadOnlyJPEG with 1500ms budget failed: %v", err)
	}
	if ms := gotTimeoutMs.Load(); ms < 200 || ms > 1250 {
		t.Fatalf("passed timeoutMs = %d, want in [200, 1250] (< 1500ms deadline)", ms)
	}

	// 3. Source transitions into agent_browser and desktop_window must bump viewportPageGen.
	gen0 := op.viewportPageGen.Load()
	op.recordViewportAgentBrowser(&nativeBrowser{done: make(chan struct{})}, nil)
	gen1 := op.viewportPageGen.Load()
	if gen1 <= gen0 {
		t.Fatalf("recordViewportAgentBrowser did not bump viewportPageGen: %d -> %d", gen0, gen1)
	}
	op.recordViewportDesktopWindow(42, "com.apple.TextEdit", "TextEdit", 99)
	gen2 := op.viewportPageGen.Load()
	if gen2 <= gen1 {
		t.Fatalf("recordViewportDesktopWindow did not bump viewportPageGen: %d -> %d", gen1, gen2)
	}
}
