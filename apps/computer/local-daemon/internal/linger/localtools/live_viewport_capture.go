package localtools

import (
	"bytes"
	"context"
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
		if preferredTarget == "" && snap.nativeProxy != nil {
			preferredTarget = snap.nativeProxy.anyPage()
		}
		raw, err := captureAgentBrowserReadOnlyJPEG(ctx, snap.nativeBrowser.webSocketEndpoint, preferredTarget, spec.Quality)
		if err != nil {
			return nil, 0, 0, err
		}
		return normalizeLiveViewportJPEG(raw, spec.MaxWidth, spec.Quality)
	case liveViewportSourceDesktopWindow, liveViewportSourceUserChrome:
		return nil, 0, 0, errors.New("viewport source capture unavailable")
	default:
		return nil, 0, 0, errors.New("unsupported viewport source")
	}
}

func encodeLiveViewportImage(img image.Image, maxWidth, quality int) ([]byte, int, int, error) {
	if img == nil {
		return nil, 0, 0, errors.New("empty image frame")
	}
	bounds := img.Bounds()
	width := bounds.Dx()
	height := bounds.Dy()
	if width < 1 || height < 1 || width > 8192 || height > 8192 {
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

func normalizeLiveViewportJPEG(raw []byte, maxWidth, quality int) ([]byte, int, int, error) {
	dim, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || dim.Width < 1 || dim.Height < 1 || dim.Width > 8192 || dim.Height > 8192 {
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
