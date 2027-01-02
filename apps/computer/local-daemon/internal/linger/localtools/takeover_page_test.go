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
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestTakeoverRejectsAmbiguousTargets(t *testing.T) {
	p := &nativeCDPProxy{}
	attach := func(session, target, kind string) {
		data, _ := json.Marshal(map[string]any{"params": map[string]any{"sessionId": session, "targetInfo": map[string]string{"targetId": target, "type": kind}}})
		p.observeTarget("Target.attachedToTarget", data)
	}
	attach("s1", "tab", "page")
	attach("s2", "worker", "service_worker")
	original := p.solePage()
	if original != "tab" {
		t.Fatal("missing page identity")
	}
	attach("s3", "another", "page")
	if p.solePage() != "" {
		t.Fatal("selected a page among multiple tabs")
	}
	p.observeTarget("Target.detachedFromTarget", []byte(`{"params":{"sessionId":"s1"}}`))
	if p.solePage() == original {
		t.Fatal("lost page remained available")
	}
	p.unknown = true
	if p.solePage() != "" {
		t.Fatal("allowed takeover with a pending action")
	}
}

func TestTakeoverRefusesChangedOrUntrustedView(t *testing.T) {
	for _, tt := range []struct {
		name, target, origin, loader string
		pageY, contentHeight         float64
		want                         error
	}{
		{"same URL replacement", "another", "https://app.example", "doc", 0, 800, errTakeoverPageLost},
		{"different origin", "tab", "https://other.example", "doc", 0, 800, errTakeoverPageLost},
		{"credentials in address", "tab", "https://name@app.example", "doc", 0, 800, errTakeoverPageLost},
		{"reload", "tab", "https://app.example", "next", 0, 800, errTakeoverStale},
		{"scroll shift", "tab", "https://app.example", "doc", 40, 800, errTakeoverStale},
		{"content height shift", "tab", "https://app.example", "doc", 0, 920, errTakeoverStale},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer socket.Close()
				for {
					var command struct {
						ID                uint64
						Method, SessionID string
					}
					if socket.ReadJSON(&command) != nil {
						return
					}
					var result any
					switch command.Method {
					case "Target.getTargets":
						result = map[string]any{"targetInfos": []any{map[string]any{"type": "page", "targetId": tt.target, "url": tt.origin, "attached": true}}}
					case "Page.getFrameTree":
						result = map[string]any{"frameTree": map[string]any{"frame": map[string]string{"id": tt.target, "loaderId": tt.loader, "url": tt.origin, "securityOrigin": tt.origin}}}
					case "Page.getLayoutMetrics":
						result = map[string]any{
							"cssVisualViewport": map[string]any{"clientWidth": 600, "clientHeight": 400, "pageY": tt.pageY, "scale": 1},
							"cssContentSize":    map[string]any{"width": 600, "height": tt.contentHeight},
						}
					default:
						t.Errorf("dispatched %s to an unverified page", command.Method)
						return
					}
					if socket.WriteJSON(map[string]any{"id": command.ID, "sessionId": command.SessionID, "result": result}) != nil {
						return
					}
				}
			}))
			defer server.Close()
			ws, _, err := websocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			page := &takeoverPage{origin: "https://app.example", targetID: "tab", sessionID: "session", ws: ws, seen: takeoverView{
				ClientWidth: 600, ClientHeight: 400, Scale: 1, loader: "doc", url: "https://app.example", contentWidth: 600, contentHeight: 800,
			}}
			defer page.close()
			if err := page.input(t.Context(), "tap", .5, .5, 0, 0, ""); !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
		})
	}
}

func makeTestTakeoverJPEG(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 20, G: 40, B: 80, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestTakeoverAllowsBenignRepaintAndContinuousKeyboardInput(t *testing.T) {
	jpegB64 := makeTestTakeoverJPEG(t)
	var mu sync.Mutex
	editorGen := 1.0
	contentHeight := 800.0
	loader := "doc1"
	var inserted []string
	var dispatched []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer socket.Close()
		for {
			var command struct {
				ID                uint64
				Method, SessionID string
				Params            json.RawMessage
			}
			if socket.ReadJSON(&command) != nil {
				return
			}
			mu.Lock()
			gen := editorGen
			ch := contentHeight
			ld := loader
			mu.Unlock()

			var result any
			switch command.Method {
			case "Target.getTargets":
				result = map[string]any{"targetInfos": []any{map[string]any{"type": "page", "targetId": "tab", "url": "https://app.example", "attached": true}}}
			case "Page.getFrameTree":
				result = map[string]any{"frameTree": map[string]any{"frame": map[string]string{"id": "tab", "loaderId": ld, "url": "https://app.example", "securityOrigin": "https://app.example"}}}
			case "Page.getLayoutMetrics":
				result = map[string]any{
					"cssVisualViewport": map[string]any{"clientWidth": 600, "clientHeight": 400, "scale": 1},
					"cssContentSize":    map[string]any{"width": 600, "height": ch},
				}
			case "Page.createIsolatedWorld":
				result = map[string]any{"executionContextId": 7}
			case "Runtime.evaluate":
				result = map[string]any{"result": map[string]any{"type": "number", "value": gen}}
			case "Page.captureScreenshot":
				result = map[string]any{"data": jpegB64}
			case "Input.insertText":
				var p struct{ Text string }
				_ = json.Unmarshal(command.Params, &p)
				mu.Lock()
				inserted = append(inserted, p.Text)
				// Simulate a growing multiline input box during typing.
				contentHeight = 824
				mu.Unlock()
				result = map[string]any{}
			case "Input.dispatchKeyEvent":
				var p struct{ Type, Key string }
				_ = json.Unmarshal(command.Params, &p)
				mu.Lock()
				dispatched = append(dispatched, p.Type+":"+p.Key)
				// Simulate Enter blurring/submitting the input so the next
				// command must fetch a fresh frame.
				if p.Type == "keyUp" && p.Key == "Enter" {
					editorGen = 0
				}
				mu.Unlock()
				result = map[string]any{}
			case "Input.dispatchMouseEvent":
				var p struct{ Type string }
				_ = json.Unmarshal(command.Params, &p)
				mu.Lock()
				dispatched = append(dispatched, p.Type)
				mu.Unlock()
				result = map[string]any{}
			case "Emulation.clearDeviceMetricsOverride", "Emulation.setFocusEmulationEnabled":
				result = map[string]any{}
			case "Performance.getMetrics":
				t.Errorf("Performance.getMetrics must not be queried; countdown ticks must not trigger 409")
				return
			default:
				t.Errorf("unexpected CDP method %s", command.Method)
				return
			}
			if socket.WriteJSON(map[string]any{"id": command.ID, "sessionId": command.SessionID, "result": result}) != nil {
				return
			}
		}
	}))
	defer server.Close()

	ws, _, err := websocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	page := &takeoverPage{origin: "https://app.example", targetID: "tab", sessionID: "session", ws: ws, viewportWidth: 600}
	defer page.close()

	frame, err := page.frame(t.Context())
	if err != nil || frame.Focus == "" {
		t.Fatalf("initial frame failed: err=%v focus=%q", err, frame.Focus)
	}
	// Tap succeeds without Performance.getMetrics and clears seen.
	if err := page.input(t.Context(), "tap", .5, .5, 0, 0, ""); err != nil {
		t.Fatalf("tap failed: %v", err)
	}
	if err := page.input(t.Context(), "tap", .5, .5, 0, 0, ""); !errors.Is(err, errTakeoverStale) {
		t.Fatalf("second tap without fresh frame got %v, want errTakeoverStale", err)
	}

	// Re-arm with one frame, then send consecutive keyboard inputs without any
	// intermediate screenshot round-trip.
	frame, err = page.frame(t.Context())
	if err != nil || frame.Focus == "" {
		t.Fatalf("second frame failed: err=%v focus=%q", err, frame.Focus)
	}
	nextFocus, keepReady, err := page.keyInputKeepFocus(t.Context(), "text", "138")
	if err != nil || !keepReady || nextFocus != frame.Focus {
		t.Fatalf("first keyInputKeepFocus: focus=%q keepReady=%v err=%v", nextFocus, keepReady, err)
	}
	nextFocus, keepReady, err = page.keyInputKeepFocus(t.Context(), "text", "985")
	if err != nil || !keepReady || nextFocus != frame.Focus {
		t.Fatalf("second keyInputKeepFocus without frame: focus=%q keepReady=%v err=%v", nextFocus, keepReady, err)
	}
	// Pointer gesture on a keyboard-only re-armed state must be refused until a fresh frame is fetched.
	if err := page.input(t.Context(), "tap", .5, .5, 0, 0, ""); !errors.Is(err, errTakeoverStale) {
		t.Fatalf("tap after keyboard-only re-arm got %v, want errTakeoverStale", err)
	}
	// Re-arm with a fresh frame, then test Enter blurring the editor.
	frame, err = page.frame(t.Context())
	if err != nil || frame.Focus == "" {
		t.Fatalf("third frame failed: err=%v focus=%q", err, frame.Focus)
	}
	// Enter blurs the editor: succeeds, returns keepReady=false, and clears seen.
	nextFocus, keepReady, err = page.keyInputKeepFocus(t.Context(), "enter", "")
	if err != nil || keepReady || nextFocus != "" {
		t.Fatalf("enter after blur: focus=%q keepReady=%v err=%v", nextFocus, keepReady, err)
	}
	if _, _, err := page.keyInputKeepFocus(t.Context(), "text", "x"); !errors.Is(err, errTakeoverStale) {
		t.Fatalf("text after focus blur got %v, want errTakeoverStale", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(inserted, ",") != "138,985" {
		t.Fatalf("unexpected inserted texts: %v", inserted)
	}
	if len(dispatched) < 4 {
		t.Fatalf("expected mouse and enter key events, got %v", dispatched)
	}
}

func TestTakeoverRefusesSameSizeLayoutShiftAndOverlay(t *testing.T) {
	jpegB64 := makeTestTakeoverJPEG(t)
	for _, tc := range []struct {
		name           string
		failFrameCheck bool
		failTapCheck   bool
		action         string
	}{
		{name: "mid_capture_same_size_reflow_rejects_frame", failFrameCheck: true, action: "frame"},
		{name: "same_size_element_shift_rejects_tap", failTapCheck: true, action: "tap"},
		{name: "same_size_overlay_rejects_drag", failTapCheck: true, action: "drag"},
		{name: "same_size_overlay_rejects_scroll", failTapCheck: true, action: "scroll"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			mouseCalls := 0
			var seenPointerExpr string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer socket.Close()
				for {
					var command struct {
						ID                uint64
						Method, SessionID string
						Params            json.RawMessage
					}
					if socket.ReadJSON(&command) != nil {
						return
					}
					var result any
					switch command.Method {
					case "Target.getTargets":
						result = map[string]any{"targetInfos": []any{map[string]any{"type": "page", "targetId": "tab", "url": "https://app.example", "attached": true}}}
					case "Page.getFrameTree":
						result = map[string]any{"frameTree": map[string]any{"frame": map[string]string{"id": "tab", "loaderId": "doc1", "url": "https://app.example", "securityOrigin": "https://app.example"}}}
					case "Page.getLayoutMetrics":
						// Keep viewport and content dimensions completely unchanged throughout.
						result = map[string]any{
							"cssVisualViewport": map[string]any{"clientWidth": 600, "clientHeight": 400, "scale": 1},
							"cssContentSize":    map[string]any{"width": 600, "height": 800},
						}
					case "Page.createIsolatedWorld":
						result = map[string]any{"executionContextId": 7}
					case "Page.captureScreenshot":
						result = map[string]any{"data": jpegB64}
					case "Runtime.evaluate":
						var params struct{ Expression string }
						_ = json.Unmarshal(command.Params, &params)
						val := 1.0
						switch {
						case strings.Contains(params.Expression, "linger-editor"):
							val = 0
						case strings.Contains(params.Expression, "state.boxes = boxes"):
							val = 1
						case strings.Contains(params.Expression, "state.grid.length"):
							if tc.failFrameCheck {
								val = 0
							}
						case strings.Contains(params.Expression, "state.rects.get"):
							mu.Lock()
							seenPointerExpr = params.Expression
							mu.Unlock()
							if tc.failTapCheck {
								val = 0
							}
						}
						result = map[string]any{"result": map[string]any{"type": "number", "value": val}}
					case "Input.dispatchMouseEvent":
						mu.Lock()
						mouseCalls++
						mu.Unlock()
						result = map[string]any{}
					case "Emulation.clearDeviceMetricsOverride", "Emulation.setFocusEmulationEnabled":
						result = map[string]any{}
					default:
						t.Errorf("unexpected CDP method %s", command.Method)
						return
					}
					if socket.WriteJSON(map[string]any{"id": command.ID, "sessionId": command.SessionID, "result": result}) != nil {
						return
					}
				}
			}))
			defer server.Close()

			ws, _, err := websocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			page := &takeoverPage{origin: "https://app.example", targetID: "tab", sessionID: "session", ws: ws, viewportWidth: 600}
			defer page.close()

			_, err = page.frame(t.Context())
			if tc.failFrameCheck {
				if !errors.Is(err, errTakeoverStale) {
					t.Fatalf("frame with mid-capture same-size reflow got %v, want errTakeoverStale", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("initial frame failed: %v", err)
			}
			err = page.input(t.Context(), tc.action, .2, .2, .8, .8, "")
			if !errors.Is(err, errTakeoverStale) {
				t.Fatalf("%s after same-size layout shift got %v, want errTakeoverStale", tc.action, err)
			}
			mu.Lock()
			gotMouse := mouseCalls
			gotExpr := seenPointerExpr
			mu.Unlock()
			if gotMouse != 0 {
				t.Fatalf("dispatched %d mouse events despite same-size layout shift", gotMouse)
			}
			if tc.action == "drag" && !strings.Contains(gotExpr, "[479.20,319.20]") {
				t.Fatalf("drag pointer layout check did not verify end coordinate: %s", gotExpr)
			}
		})
	}
}

func findLocalChromeBinary() string {
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	candidates := []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
	}
	if runtime.GOOS == "windows" {
		candidates = []string{
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
		}
	}
	for _, path := range candidates {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	return ""
}

func TestTakeoverSameSizeReflowAndOverlayInRealBrowser(t *testing.T) {
	t.Parallel()
	chromeBin := findLocalChromeBinary()
	if chromeBin == "" {
		t.Skip("no local Chrome/Chromium binary available")
	}

	const pageHTML = `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<style>
  html, body { margin: 0; padding: 0; width: 600px; height: 400px; overflow: hidden; background: #fff; font-family: sans-serif; }
  #stage { position: relative; width: 600px; height: 400px; overflow: hidden; }
  #target-wrap { position: absolute; left: 40px; top: 60px; width: 160px; height: 44px; }
  #action-btn, #danger-btn { width: 160px; height: 44px; border: 0; background: #111; color: #fff; font-size: 16px; display: block; }
  #countdown { position: absolute; right: 24px; top: 24px; font-size: 14px; }
  #spinner { position: absolute; right: 24px; top: 60px; width: 20px; height: 20px; background: #09f; }
  #scroller { position: absolute; left: 40px; top: 180px; width: 220px; height: 140px; overflow-y: auto; border: 1px solid #ccc; }
  .row { height: 48px; line-height: 48px; padding-left: 8px; }
  #overlay { position: fixed; inset: 0; background: rgba(0,0,0,0.6); z-index: 999; display: none; }
</style>
</head>
<body>
<div id="stage">
  <div id="target-wrap"><button id="action-btn" onclick="window.__clicks++">Continue</button></div>
  <span id="countdown">59s</span>
  <div id="spinner"></div>
  <div id="scroller">
    <div class="row" id="row0" onclick="window.__rowClicks++">Row 0</div>
    <div class="row" id="row1" onclick="window.__rowClicks++">Row 1</div>
    <div class="row" id="row2" onclick="window.__rowClicks++">Row 2</div>
    <div class="row" id="row3" onclick="window.__rowClicks++">Row 3</div>
    <div class="row" id="row4" onclick="window.__rowClicks++">Row 4</div>
  </div>
  <div id="overlay" onclick="window.__overlayClicks++"></div>
</div>
<script>
  window.__clicks = 0;
  window.__dangerClicks = 0;
  window.__overlayClicks = 0;
  window.__rowClicks = 0;
</script>
</body>
</html>`

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(pageHTML))
	}))
	defer ts.Close()

	userDataDir, err := os.MkdirTemp("", "takeover-chrome-*")
	if err != nil {
		t.Fatalf("mkdtemp: %v", err)
	}
	args := []string{
		"--headless=new",
		"--remote-debugging-port=0",
		"--user-data-dir=" + userDataDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--window-size=600,400",
	}
	if runtime.GOOS == "linux" {
		args = append(args, "--no-sandbox")
	}
	args = append(args, ts.URL)

	cmd := exec.Command(chromeBin, args...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = os.RemoveAll(userDataDir)
		t.Fatalf("stderr pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(userDataDir)
		t.Skipf("failed to start headless Chrome: %v", err)
	}
	cmdDone := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(cmdDone)
	}()
	t.Cleanup(func() {
		select {
		case <-cmdDone:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-cmdDone
		}
		for range 5 {
			if os.RemoveAll(userDataDir) == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	})

	wsURLCh := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			line := scanner.Text()
			if idx := strings.Index(line, "DevTools listening on "); idx >= 0 {
				wsURLCh <- strings.TrimSpace(line[idx+len("DevTools listening on "):])
				return
			}
		}
	}()
	var browserWSURL string
	portDeadline := time.Now().Add(10 * time.Second)
	for browserWSURL == "" && time.Now().Before(portDeadline) {
		select {
		case browserWSURL = <-wsURLCh:
		default:
			if raw, err := os.ReadFile(filepath.Join(userDataDir, "DevToolsActivePort")); err == nil {
				lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
				if len(lines) >= 2 && strings.TrimSpace(lines[0]) != "" && strings.TrimSpace(lines[1]) != "" {
					browserWSURL = "ws://127.0.0.1:" + strings.TrimSpace(lines[0]) + strings.TrimSpace(lines[1])
				}
			}
			if browserWSURL == "" {
				time.Sleep(50 * time.Millisecond)
			}
		}
	}
	if browserWSURL == "" {
		t.Skip("headless Chrome did not expose a DevTools WebSocket in this environment")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	ws, _, err := websocket.DefaultDialer.DialContext(ctx, browserWSURL, nil)
	if err != nil {
		t.Fatalf("dial browser ws: %v", err)
	}
	page := &takeoverPage{origin: takeoverOrigin(ts.URL), ws: ws}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		page.sessionID = ""
		_ = page.call(closeCtx, "Browser.close", nil, nil)
		closeCancel()
		page.close()
	}()

	var targetID string
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		var list struct {
			TargetInfos []struct {
				Type, TargetID, URL string
			}
		}
		if err := page.call(ctx, "Target.getTargets", nil, &list); err == nil {
			for _, info := range list.TargetInfos {
				if info.Type == "page" && takeoverOrigin(info.URL) == page.origin {
					targetID = info.TargetID
					break
				}
			}
		}
		if targetID != "" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if targetID == "" {
		t.Fatal("could not find headless Chrome page target")
	}
	var attached struct{ SessionID string }
	if err := page.call(ctx, "Target.attachToTarget", map[string]any{"targetId": targetID, "flatten": true}, &attached); err != nil {
		t.Fatalf("attachToTarget: %v", err)
	}
	page.targetID = targetID
	page.sessionID = attached.SessionID
	if err := page.call(ctx, "Page.enable", nil, nil); err != nil {
		t.Fatalf("Page.enable: %v", err)
	}
	if err := page.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 600, "height": 400, "mobile": false, "deviceScaleFactor": 1,
	}, nil); err != nil {
		t.Fatalf("setDeviceMetricsOverride: %v", err)
	}
	page.viewportWidth = 600

	evalMain := func(expr string) float64 {
		t.Helper()
		var res struct {
			Result struct {
				Value float64
			}
		}
		if err := page.call(ctx, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true}, &res); err != nil {
			t.Fatalf("evalMain(%s): %v", expr, err)
		}
		return res.Result.Value
	}
	for time.Now().Before(deadline) {
		if evalMain(`document.readyState === "complete" && document.getElementById("action-btn") ? 1 : 0`) == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	assertSameMetrics := func(label string, before takeoverView) {
		t.Helper()
		after, err := page.view(ctx)
		if err != nil {
			t.Fatalf("%s: view failed: %v", label, err)
		}
		if after != before {
			t.Fatalf("%s: expected unchanged viewport/content metrics, before=%+v after=%+v", label, before, after)
		}
	}

	// Button center is at (120, 82) inside a 600x400 viewport -> normalized (120/599, 82/399).
	btnX, btnY := 120.0/599.0, 82.0/399.0

	// 1. Benign countdown tick + spinner rotation elsewhere must NOT cause 409.
	if _, err := page.frame(ctx); err != nil {
		t.Fatalf("frame 1: %v", err)
	}
	v1 := page.seen
	evalMain(`(() => { document.getElementById("countdown").textContent = "9s"; document.getElementById("spinner").style.transform = "rotate(90deg)"; return 1; })()`)
	assertSameMetrics("benign_repaint", v1)
	if err := page.input(ctx, "tap", btnX, btnY, 0, 0, ""); err != nil {
		t.Fatalf("tap after benign countdown/spinner repaint failed: %v", err)
	}
	if got := evalMain(`window.__clicks`); got != 1 {
		t.Fatalf("benign tap clicks = %.0f, want 1", got)
	}

	// 2. Same-size CSS transform moving button down 60px (vacating spot onto unchanged #stage) -> errTakeoverStale.
	if _, err := page.frame(ctx); err != nil {
		t.Fatalf("frame 2: %v", err)
	}
	v2 := page.seen
	evalMain(`(() => { document.getElementById("target-wrap").style.transform = "translateY(60px)"; return 1; })()`)
	assertSameMetrics("same_size_transform_shift", v2)
	if err := page.input(ctx, "tap", btnX, btnY, 0, 0, ""); !errors.Is(err, errTakeoverStale) {
		t.Fatalf("tap after same-size CSS transform shift got %v, want errTakeoverStale", err)
	}
	if got := evalMain(`window.__clicks`); got != 1 {
		t.Fatalf("shifted tap unexpectedly clicked button: clicks=%.0f", got)
	}

	// 3. Same-size fixed overlay covering viewport -> errTakeoverStale.
	evalMain(`(() => { document.getElementById("target-wrap").style.transform = ""; return 1; })()`)
	if _, err := page.frame(ctx); err != nil {
		t.Fatalf("frame 3: %v", err)
	}
	v3 := page.seen
	evalMain(`(() => { document.getElementById("overlay").style.display = "block"; return 1; })()`)
	assertSameMetrics("same_size_fixed_overlay", v3)
	if err := page.input(ctx, "tap", btnX, btnY, 0, 0, ""); !errors.Is(err, errTakeoverStale) {
		t.Fatalf("tap after fixed overlay got %v, want errTakeoverStale", err)
	}
	if got := evalMain(`window.__overlayClicks`); got != 0 {
		t.Fatalf("overlay unexpectedly received click: %.0f", got)
	}

	// 4. Same-size in-place DOM button swap at identical coordinates -> errTakeoverStale.
	evalMain(`(() => { document.getElementById("overlay").style.display = "none"; return 1; })()`)
	if _, err := page.frame(ctx); err != nil {
		t.Fatalf("frame 4: %v", err)
	}
	v4 := page.seen
	evalMain(`(() => { const b = document.createElement("button"); b.id = "danger-btn"; b.textContent = "Delete"; b.onclick = () => window.__dangerClicks++; document.getElementById("action-btn").replaceWith(b); return 1; })()`)
	assertSameMetrics("same_size_dom_swap", v4)
	if err := page.input(ctx, "tap", btnX, btnY, 0, 0, ""); !errors.Is(err, errTakeoverStale) {
		t.Fatalf("tap after same-size DOM node swap got %v, want errTakeoverStale", err)
	}
	if got := evalMain(`window.__dangerClicks`); got != 0 {
		t.Fatalf("swapped danger button unexpectedly received click: %.0f", got)
	}

	// 5. Same-size inner container scroll -> errTakeoverStale.
	if _, err := page.frame(ctx); err != nil {
		t.Fatalf("frame 5: %v", err)
	}
	v5 := page.seen
	evalMain(`(() => { document.getElementById("scroller").scrollTop = 72; return 1; })()`)
	assertSameMetrics("same_size_inner_scroll", v5)
	rowX, rowY := 120.0/599.0, 205.0/399.0
	if err := page.input(ctx, "tap", rowX, rowY, 0, 0, ""); !errors.Is(err, errTakeoverStale) {
		t.Fatalf("tap after same-size inner container scroll got %v, want errTakeoverStale", err)
	}
	if got := evalMain(`window.__rowClicks`); got != 0 {
		t.Fatalf("scrolled inner list unexpectedly received click: %.0f", got)
	}

	// 6. Shadow DOM button overlapping light-DOM backdrop -> tap succeeds (no false 409 from compareDocumentPosition bit 1).
	evalMain(`(() => {
		window.__shadowClicks = 0;
		const host = document.createElement("div");
		host.style.cssText = "position:fixed;left:320px;top:40px;width:120px;height:44px;z-index:20;";
		const sr = host.attachShadow({mode: "open"});
		const btn = document.createElement("button");
		btn.style.cssText = "width:120px;height:44px;display:block;";
		btn.textContent = "Shadow";
		btn.onclick = () => window.__shadowClicks++;
		sr.appendChild(btn);
		document.body.appendChild(host);
		return 1;
	})()`)
	if _, err := page.frame(ctx); err != nil {
		t.Fatalf("frame 6 (shadow dom): %v", err)
	}
	shadowX, shadowY := 380.0/599.0, 62.0/399.0
	if err := page.input(ctx, "tap", shadowX, shadowY, 0, 0, ""); err != nil {
		t.Fatalf("tap on Shadow DOM button got %v, want nil", err)
	}
	if got := evalMain(`window.__shadowClicks`); got != 1 {
		t.Fatalf("Shadow DOM button clicks = %.0f, want 1", got)
	}

	// 7. Interactive opacity:0 input overlay (custom checkbox / file input pattern) -> tap succeeds via hitTestable.
	evalMain(`(() => {
		window.__opaque0Clicks = 0;
		const wrap = document.createElement("div");
		wrap.style.cssText = "position:fixed;left:320px;top:110px;width:120px;height:44px;background:#eef;z-index:20;";
		const cb = document.createElement("input");
		cb.type = "checkbox";
		cb.style.cssText = "position:absolute;inset:0;width:100%;height:100%;opacity:0;margin:0;cursor:pointer;";
		cb.onclick = () => window.__opaque0Clicks++;
		wrap.appendChild(cb);
		document.body.appendChild(wrap);
		return 1;
	})()`)
	if _, err := page.frame(ctx); err != nil {
		t.Fatalf("frame 7 (opacity 0): %v", err)
	}
	op0X, op0Y := 380.0/599.0, 132.0/399.0
	if err := page.input(ctx, "tap", op0X, op0Y, 0, 0, ""); err != nil {
		t.Fatalf("tap on opacity:0 input got %v, want nil", err)
	}
	if got := evalMain(`window.__opaque0Clicks`); got != 1 {
		t.Fatalf("opacity:0 input clicks = %.0f, want 1", got)
	}

	// 8. Visible [role="dialog"] modal rendered over light-DOM page -> tap on modal button succeeds
	// without ord inversion against <html>/<body>.
	evalMain(`(() => {
		window.__modalClicks = 0;
		const dlg = document.createElement("div");
		dlg.setAttribute("role", "dialog");
		dlg.setAttribute("aria-modal", "true");
		dlg.style.cssText = "position:fixed;left:280px;top:180px;width:220px;height:120px;background:#fff;border:2px solid #222;z-index:2000;";
		const btn = document.createElement("button");
		btn.style.cssText = "position:absolute;left:30px;top:36px;width:160px;height:44px;display:block;";
		btn.textContent = "Confirm";
		btn.onclick = () => window.__modalClicks++;
		dlg.appendChild(btn);
		document.body.appendChild(dlg);
		return 1;
	})()`)
	if _, err := page.frame(ctx); err != nil {
		t.Fatalf("frame 8 (visible dialog): %v", err)
	}
	modalX, modalY := 390.0/599.0, 238.0/399.0
	if err := page.input(ctx, "tap", modalX, modalY, 0, 0, ""); err != nil {
		t.Fatalf("tap on visible [role=dialog] button got %v, want nil", err)
	}
	if got := evalMain(`window.__modalClicks`); got != 1 {
		t.Fatalf("visible [role=dialog] button clicks = %.0f, want 1", got)
	}

	// 9. SPA #root painting (0.1, 0.1) with >8,000 off-screen nodes, >512 off-screen
	// buttons, AND >250 visible background buttons must NOT starve either:
	// (a) an in-#root non-ARIA centered portal (where #root has <=64 direct children)
	//     holding a nested <svg> + off-grid 3-deep <span>, or
	// (b) a sibling [role="dialog"] positioned off-grid with a Shadow DOM control.
	evalMain(`(() => {
		window.__deepClicks = 0;
		window.__deepDlgClicks = 0;
		const appRoot = document.createElement("div");
		appRoot.id = "root";
		appRoot.style.cssText = "position:fixed;inset:0;z-index:2500;background:rgba(0,0,0,0.02);";
		const offscreen = document.createElement("div");
		offscreen.style.cssText = "position:absolute;left:0;top:-5000px;width:100px;height:100px;";
		for (let i = 0; i < 600; i++) {
			const b = document.createElement("button");
			b.textContent = "off";
			offscreen.appendChild(b);
		}
		for (let i = 0; i < 8200; i++) {
			offscreen.appendChild(document.createElement("div"));
		}
		appRoot.appendChild(offscreen);

		// Dense visible background interactive controls behind the modal/portal.
		const denseBg = document.createElement("div");
		denseBg.style.cssText = "position:fixed;left:0;top:0;width:200px;height:200px;z-index:2501;overflow:hidden;";
		for (let i = 0; i < 260; i++) {
			const b = document.createElement("button");
			b.style.cssText = "width:10px;height:10px;padding:0;margin:0;";
			const s = document.createElement("span");
			const t = document.createElement("span");
			t.textContent = "x";
			s.appendChild(t);
			b.appendChild(s);
			denseBg.appendChild(b);
		}
		appRoot.appendChild(denseBg);

		// Non-ARIA centered portal mounted INSIDE #root (so #root has only 3 direct children <= 64).
		const portal = document.createElement("div");
		portal.style.cssText = "position:fixed;left:240px;top:140px;width:280px;height:180px;background:#fff;z-index:3000;";
		const btn = document.createElement("button");
		btn.style.cssText = "position:absolute;left:20px;top:20px;width:220px;height:56px;display:flex;align-items:center;justify-content:center;";
		btn.onclick = () => window.__deepClicks++;
		const outerSvg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
		outerSvg.setAttribute("width", "120");
		outerSvg.setAttribute("height", "40");
		const innerSvg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
		innerSvg.setAttribute("width", "120");
		innerSvg.setAttribute("height", "40");
		const rect = document.createElementNS("http://www.w3.org/2000/svg", "rect");
		rect.setAttribute("width", "120");
		rect.setAttribute("height", "40");
		rect.setAttribute("role", "button");
		innerSvg.appendChild(rect);
		outerSvg.appendChild(innerSvg);
		btn.appendChild(outerSvg);
		portal.appendChild(btn);

		// 3-deep clickable non-interactive <div> inside the in-#root portal positioned strictly
		// off the 5x5 grid (x=[340..390], y=[225..255]) so only near-container seed-walk records it.
		const w1 = document.createElement("div");
		w1.style.cssText = "position:absolute;left:100px;top:85px;width:50px;height:30px;";
		const w2 = document.createElement("div");
		w2.style.cssText = "width:100%;height:100%;";
		const w3 = document.createElement("div");
		w3.style.cssText = "width:100%;height:100%;background:#ddd;";
		const w4 = document.createElement("span");
		w4.textContent = "Deep";
		w4.style.cssText = "display:block;width:100%;height:100%;";
		w4.onclick = () => window.__deepClicks++;
		w3.appendChild(w4);
		w2.appendChild(w3);
		w1.appendChild(w2);
		portal.appendChild(w1);
		appRoot.appendChild(portal);
		document.body.insertBefore(appRoot, document.body.firstChild);

		// Sibling [role="dialog"] positioned strictly off the 5x5 grid (x=[85..160],
		// y=[215..265]) containing a Shadow DOM control, so only the dedicated
		// dialog pass can record it without being starved by #root.
		const dlg = document.createElement("div");
		dlg.setAttribute("role", "dialog");
		dlg.style.cssText = "position:fixed;left:85px;top:215px;width:75px;height:50px;background:#fff;z-index:3100;";
		const host = document.createElement("div");
		host.style.cssText = "position:absolute;left:5px;top:5px;width:65px;height:40px;";
		const sr = host.attachShadow({mode: "open"});
		const sBtn = document.createElement("div");
		sBtn.style.cssText = "width:100%;height:100%;background:#cfe;";
		sBtn.onclick = () => window.__deepDlgClicks++;
		sr.appendChild(sBtn);
		dlg.appendChild(host);
		document.body.appendChild(dlg);
		return 1;
	})()`)
	if _, err := page.frame(ctx); err != nil {
		t.Fatalf("frame 9a (SPA #root + non-ARIA portal + dialog): %v", err)
	}
	// Tap nested <svg> inside non-ARIA portal.
	if err := page.input(ctx, "tap", 370.0/599.0, 188.0/399.0, 0, 0, ""); err != nil {
		t.Fatalf("tap on deep-DOM nested-svg portal button got %v, want nil", err)
	}
	if _, err := page.frame(ctx); err != nil {
		t.Fatalf("frame 9b (3-deep portal label): %v", err)
	}
	// Tap 3-deep <span> off-grid inside non-ARIA portal.
	if err := page.input(ctx, "tap", 365.0/599.0, 240.0/399.0, 0, 0, ""); err != nil {
		t.Fatalf("tap on 3-deep label inside non-ARIA portal got %v, want nil", err)
	}
	if got := evalMain(`window.__deepClicks`); got != 2 {
		t.Fatalf("deep-DOM portal clicks = %.0f, want 2", got)
	}
	if _, err := page.frame(ctx); err != nil {
		t.Fatalf("frame 9c (off-grid dialog Shadow DOM): %v", err)
	}
	// Tap Shadow DOM control inside sibling [role="dialog"] not starved by #root.
	if err := page.input(ctx, "tap", 122.0/599.0, 240.0/399.0, 0, 0, ""); err != nil {
		t.Fatalf("tap on Shadow DOM control inside dialog got %v, want nil", err)
	}
	if got := evalMain(`window.__deepDlgClicks`); got != 1 {
		t.Fatalf("dialog Shadow DOM clicks = %.0f, want 1", got)
	}
}

func TestTakeoverPageEscapeKeyDispatchWithoutFocusAndNoKeyReadyRearm(t *testing.T) {
	var mu sync.Mutex
	var keyEvents []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer socket.Close()
		for {
			var command struct {
				ID                uint64
				Method, SessionID string
				Params            map[string]any
			}
			if socket.ReadJSON(&command) != nil {
				return
			}
			var result any
			switch command.Method {
			case "Target.getTargets":
				result = map[string]any{"targetInfos": []any{map[string]any{"type": "page", "targetId": "tab", "url": "https://app.example", "attached": true}}}
			case "Page.getFrameTree":
				result = map[string]any{"frameTree": map[string]any{"frame": map[string]string{"id": "tab", "loaderId": "doc", "url": "https://app.example", "securityOrigin": "https://app.example"}}}
			case "Page.getLayoutMetrics":
				result = map[string]any{
					"cssVisualViewport": map[string]any{"clientWidth": 600, "clientHeight": 400, "pageY": 0, "scale": 1},
					"cssContentSize":    map[string]any{"width": 600, "height": 800},
				}
			case "Input.dispatchKeyEvent":
				mu.Lock()
				keyEvents = append(keyEvents, command.Params)
				mu.Unlock()
				result = map[string]any{}
			default:
				t.Errorf("unexpected CDP command during escape: %s", command.Method)
				return
			}
			if socket.WriteJSON(map[string]any{"id": command.ID, "sessionId": command.SessionID, "result": result}) != nil {
				return
			}
		}
	}))
	defer server.Close()

	ws, _, err := websocket.DefaultDialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	page := &takeoverPage{
		origin:    "https://app.example",
		targetID:  "tab",
		sessionID: "session",
		ws:        ws,
		focus:     "", // No editable control focused; escape must still dispatch.
		seen: takeoverView{
			ClientWidth: 600, ClientHeight: 400, Scale: 1, loader: "doc", url: "https://app.example", contentWidth: 600, contentHeight: 800,
		},
	}
	defer page.close()

	newFocus, keepReady, err := page.keyInputKeepFocus(t.Context(), "escape", "")
	if err != nil {
		t.Fatalf("escape dispatch failed: %v", err)
	}
	if newFocus != "" || keepReady {
		t.Fatalf("escape returned (focus=%q, keepReady=%v), want (\"\", false)", newFocus, keepReady)
	}
	mu.Lock()
	gotEvents := append([]map[string]any(nil), keyEvents...)
	mu.Unlock()
	if len(gotEvents) != 2 {
		t.Fatalf("escape dispatched %d key events, want 2 (keyDown + keyUp)", len(gotEvents))
	}
	for i, wantType := range []string{"keyDown", "keyUp"} {
		ev := gotEvents[i]
		if ev["type"] != wantType || ev["key"] != "Escape" || ev["windowsVirtualKeyCode"] != float64(27) {
			t.Fatalf("event[%d] = %+v, want type=%s key=Escape code=27", i, ev, wantType)
		}
	}
}
