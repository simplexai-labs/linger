package localtools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"math"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

func (b *takeoverBridge) captureLiveViewportFrame(ctx context.Context, op *operation, snap operationViewportSnapshot, spec liveViewportCaptureSpec) ([]byte, int, int, error) {
	if b.manager != nil && b.manager.captureLiveViewportFrameFn != nil {
		raw, width, height, err := b.manager.captureLiveViewportFrameFn(ctx, op, spec)
		if err != nil {
			return nil, 0, 0, err
		}
		if width > 0 && height > 0 && len(raw) <= liveViewportMaxFrameBytes {
			return raw, width, height, nil
		}
		return normalizeLiveViewportJPEG(raw, spec.MaxWidth, spec.Quality)
	}
	switch spec.Source {
	case liveViewportSourceAgentBrowser:
		if !nativeBrowserAlive(snap.nativeBrowser) {
			return nil, 0, 0, errors.New("agent browser is not running")
		}
		preferredTarget := op.pages.currentTargetID()
		if preferredTarget == "" {
			preferredTarget, _ = op.pages.returnedTarget()
		}
		if preferredTarget == "" && snap.nativeProxy != nil {
			preferredTarget = snap.nativeProxy.anyPage()
		}
		raw, err := captureAgentBrowserReadOnlyJPEG(ctx, snap.nativeBrowser.webSocketEndpoint, preferredTarget, spec.Quality)
		if err != nil {
			return nil, 0, 0, err
		}
		return normalizeLiveViewportJPEG(raw, spec.MaxWidth, spec.Quality)
	case liveViewportSourceDesktopWindow:
		if b.manager == nil || spec.WindowID == 0 {
			return nil, 0, 0, errors.New("desktop window target unavailable")
		}
		watcher := b.manager.sharedWindowShare()
		if watcher == nil {
			return nil, 0, 0, errors.New("window capture helper unavailable")
		}
		raw, _, _, err := watcher.captureFrame(ctx, spec.WindowID, spec.PID, spec.MaxWidth, spec.Quality)
		if err != nil {
			return nil, 0, 0, err
		}
		return normalizeLiveViewportJPEG(raw, spec.MaxWidth, spec.Quality)
	case liveViewportSourceUserChrome:
		return captureUserChromeReadOnlyJPEG(ctx, op, snap.userChromeClient, spec)
	default:
		return nil, 0, 0, errors.New("unsupported viewport source")
	}
}

var errViewportNoOpenPages = errors.New("browser has no open pages")

const (
	userChromeMinCaptureBudget     = 500 * time.Millisecond
	userChromePlaywrightHeadroom   = 250 * time.Millisecond
	userChromeMinPlaywrightTimeout = 200 * time.Millisecond
)

// captureUserChromeReadOnlyJPEG captures one tab-scoped read-only screenshot
// through the active everyday-Chrome Playwright MCP client (bound strictly to
// the Agent's owned tab inside the Chrome extension). Callers must already
// hold holdBrowserCalls, browserLane, holdBrowserFocus, and the capture slot.
func captureUserChromeReadOnlyJPEG(ctx context.Context, op *operation, client *mcpClient, spec liveViewportCaptureSpec) ([]byte, int, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, 0, err
	}
	if client == nil || client.closed() || client.isRelayClosed() {
		return nil, 0, 0, errors.New("everyday chrome session is not running")
	}
	// Derive the MCP write/call context from the Operation lifecycle instead of
	// the HTTP request context so a phone closing its poll connection never
	// triggers mcpClient.stop() and kills the Agent's Playwright child.
	baseCtx := context.Background()
	if op != nil && op.ctx != nil {
		baseCtx = op.ctx
	}
	timeout := liveViewportCaptureTimeout
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem < timeout {
			timeout = rem
		}
	}
	if timeout < userChromeMinCaptureBudget {
		return nil, 0, 0, errors.New("insufficient remaining capture budget")
	}
	playwrightTimeout := max(userChromeMinPlaywrightTimeout, timeout-userChromePlaywrightHeadroom)
	reqCtx, cancel := context.WithTimeout(baseCtx, timeout)
	defer cancel()
	// Use the internal read-only in-memory observation tool so capturing a frame
	// never opens a replacement tab when the last controlled page closed, never
	// steals focus, never writes temp files to disk, and never mutates tab header
	// or snapshot state.
	result, err := client.requestUnobserved(reqCtx, "tools/call", map[string]any{
		"name": "browser_observe_screenshot",
		"arguments": map[string]any{
			"type":      "jpeg",
			"quality":   clampLiveViewportQuality(spec.Quality),
			"timeoutMs": int(playwrightTimeout / time.Millisecond),
		},
	})
	if err != nil {
		return nil, 0, 0, err
	}
	raw, err := decodeMCPImageBytes(result)
	if err != nil {
		return nil, 0, 0, err
	}
	return normalizeLiveViewportImage(raw, spec.MaxWidth, spec.Quality)
}

func decodeMCPImageBytes(result json.RawMessage) ([]byte, error) {
	var reply struct {
		IsError           bool `json:"isError"`
		StructuredContent struct {
			Code string `json:"code"`
		} `json:"structuredContent"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			Data string `json:"data"`
		} `json:"content"`
	}
	if json.Unmarshal(result, &reply) != nil {
		return nil, errors.New("browser screenshot returned an error")
	}
	if reply.IsError {
		if reply.StructuredContent.Code == "NO_OPEN_PAGES" {
			return nil, errViewportNoOpenPages
		}
		return nil, errors.New("browser screenshot returned an error")
	}
	for _, item := range reply.Content {
		if item.Type != "image" || item.Data == "" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(item.Data)
		if err != nil || len(raw) == 0 {
			return nil, errors.New("invalid browser screenshot encoding")
		}
		return raw, nil
	}
	return nil, errors.New("browser screenshot missing image payload")
}

func encodeLiveViewportImage(img image.Image, maxWidth, quality int) ([]byte, int, int, error) {
	if img == nil {
		return nil, 0, 0, errors.New("empty image frame")
	}
	bounds := img.Bounds()
	width := bounds.Dx()
	height := bounds.Dy()
	if width < 1 || height < 1 || width > maxWindowCaptureDim || height > maxWindowCaptureDim {
		return nil, 0, 0, errors.New("invalid image frame dimensions")
	}
	if maxWidth <= 0 {
		maxWidth = liveViewportDefaultMaxWidth
	}
	targetW := width
	targetH := height
	if targetW > maxWidth {
		scale := float64(maxWidth) / float64(targetW)
		targetW = maxWidth
		targetH = max(1, int(math.Round(float64(targetH)*scale)))
	}
	scaled := img
	if targetW != width || targetH != height {
		scaled = downscaleImage(img, targetW, targetH)
	}
	q := clampLiveViewportQuality(quality)
	for _, attempt := range []int{q, min(q, 55), 40} {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, scaled, &jpeg.Options{Quality: clampLiveViewportQuality(attempt)}); err != nil {
			return nil, 0, 0, err
		}
		if buf.Len() <= liveViewportMaxFrameBytes {
			return buf.Bytes(), targetW, targetH, nil
		}
	}
	return nil, 0, 0, errors.New("viewport frame exceeds maximum size")
}

func normalizeLiveViewportImage(raw []byte, maxWidth, quality int) ([]byte, int, int, error) {
	if _, err := jpeg.DecodeConfig(bytes.NewReader(raw)); err == nil {
		return normalizeLiveViewportJPEG(raw, maxWidth, quality)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxWindowCaptureDim || cfg.Height > maxWindowCaptureDim {
		return nil, 0, 0, errors.New("invalid image frame")
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, 0, 0, err
	}
	return encodeLiveViewportImage(img, maxWidth, quality)
}

func normalizeLiveViewportJPEG(raw []byte, maxWidth, quality int) ([]byte, int, int, error) {
	dim, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || dim.Width < 1 || dim.Height < 1 || dim.Width > maxWindowCaptureDim || dim.Height > maxWindowCaptureDim {
		return nil, 0, 0, errors.New("invalid jpeg frame")
	}
	if dim.Width <= maxWidth && len(raw) <= liveViewportMaxFrameBytes {
		return raw, dim.Width, dim.Height, nil
	}
	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, 0, 0, err
	}
	return encodeLiveViewportImage(img, maxWidth, quality)
}

// captureAgentBrowserReadOnlyJPEG opens a short-lived read-only CDP session to
// the Agent Chrome browser WebSocket, captures one JPEG screenshot without
// modifying viewport metrics or interrupting Playwright, awaits Target.detachFromTarget,
// and closes the connection.
func captureAgentBrowserReadOnlyJPEG(ctx context.Context, wsEndpoint, preferredTargetID string, quality int) ([]byte, error) {
	return captureChromeReadOnlyJPEG(ctx, wsEndpoint, preferredTargetID, false, quality)
}

// captureChromeTargetReadOnlyJPEG captures one read-only JPEG strictly from
// targetID over an isolated ephemeral CDP WebSocket connection without
// touching any existing control connection or falling back to other tabs.
func captureChromeTargetReadOnlyJPEG(ctx context.Context, wsEndpoint, targetID string, quality int) ([]byte, error) {
	if wsEndpoint == "" || targetID == "" {
		return nil, errors.New("missing browser target endpoint")
	}
	return captureChromeReadOnlyJPEG(ctx, wsEndpoint, targetID, true, quality)
}

func captureChromeReadOnlyJPEG(ctx context.Context, wsEndpoint, preferredTargetID string, strictTarget bool, quality int) ([]byte, error) {
	ws, _, err := (&websocket.Dialer{HandshakeTimeout: 2 * time.Second}).DialContext(ctx, wsEndpoint, nil) //nolint:bodyclose // WebSocket owns the upgraded connection
	if err != nil {
		return nil, err
	}
	defer func() { _ = ws.Close() }()
	ws.SetReadLimit(8 << 20)

	var seq uint64
	call := func(callCtx context.Context, sessionID, method string, params any, out any) error {
		deadline := time.Now().Add(3 * time.Second)
		if d, ok := callCtx.Deadline(); ok && d.Before(deadline) {
			deadline = d
		}
		_ = ws.SetWriteDeadline(deadline)
		_ = ws.SetReadDeadline(deadline)
		seq++
		req := map[string]any{"id": seq, "method": method}
		if params != nil {
			req["params"] = params
		}
		if sessionID != "" {
			req["sessionId"] = sessionID
		}
		if err := ws.WriteJSON(req); err != nil {
			return err
		}
		for {
			var resp struct {
				ID        uint64          `json:"id"`
				SessionID string          `json:"sessionId"`
				Result    json.RawMessage `json:"result"`
				Error     json.RawMessage `json:"error"`
			}
			if err := ws.ReadJSON(&resp); err != nil {
				return err
			}
			if resp.ID == 0 || resp.ID != seq {
				continue
			}
			if resp.Error != nil {
				return errors.New("cdp command failed")
			}
			if out != nil && len(resp.Result) > 0 {
				return json.Unmarshal(resp.Result, out)
			}
			return nil
		}
	}

	targetID := preferredTargetID
	if !strictTarget {
		var targets struct {
			TargetInfos []struct {
				Type     string `json:"type"`
				TargetID string `json:"targetId"`
				URL      string `json:"url"`
			} `json:"targetInfos"`
		}
		if err := call(ctx, "", "Target.getTargets", nil, &targets); err != nil {
			return nil, err
		}
		targetID = selectReadOnlyPageTarget(targets.TargetInfos, preferredTargetID)
	}
	if targetID == "" {
		return nil, errors.New("no observable page target")
	}

	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": targetID, "flatten": true}, &attached); err != nil || attached.SessionID == "" {
		return nil, errors.New("failed to attach read-only target")
	}
	defer func() {
		detachCtx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
		defer cancel()
		_ = call(detachCtx, "", "Target.detachFromTarget", map[string]any{"sessionId": attached.SessionID}, nil)
	}()

	var shot struct {
		Data []byte `json:"data"`
	}
	params := map[string]any{
		"format":                "jpeg",
		"quality":               clampLiveViewportQuality(quality),
		"fromSurface":           true,
		"captureBeyondViewport": false,
	}
	if err := call(ctx, attached.SessionID, "Page.captureScreenshot", params, &shot); err != nil || len(shot.Data) == 0 {
		return nil, errors.New("failed to capture browser screenshot")
	}
	return shot.Data, nil
}

func selectReadOnlyPageTarget(targets []struct {
	Type     string `json:"type"`
	TargetID string `json:"targetId"`
	URL      string `json:"url"`
}, preferred string) string {
	var firstHTTP string
	var firstAny string
	for _, t := range targets {
		if t.Type != "page" || t.TargetID == "" {
			continue
		}
		if preferred != "" && t.TargetID == preferred {
			return t.TargetID
		}
		lowerURL := strings.ToLower(strings.TrimSpace(t.URL))
		if strings.HasPrefix(lowerURL, "devtools://") {
			continue
		}
		if firstAny == "" {
			firstAny = t.TargetID
		}
		if firstHTTP == "" && (strings.HasPrefix(lowerURL, "http://") || strings.HasPrefix(lowerURL, "https://")) {
			firstHTTP = t.TargetID
		}
	}
	if firstHTTP != "" {
		return firstHTTP
	}
	return firstAny
}
