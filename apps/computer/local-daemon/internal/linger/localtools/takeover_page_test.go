package localtools

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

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
