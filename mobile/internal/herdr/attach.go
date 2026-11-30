package herdr

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

// AttachMode describes how an AttachClient is currently streaming a terminal.
type AttachMode string

const (
	AttachModeDisconnected AttachMode = "disconnected"
	AttachModeWebSocket    AttachMode = "websocket"
	AttachModePolling      AttachMode = "polling"
)

// AttachOptions configures a live terminal attach session.
type AttachOptions struct {
	Cols                 int
	Rows                 int
	Observe              bool
	Resumed              bool
	PollInterval         time.Duration
	ReconnectInitialWait time.Duration
	ReadLines            int
}

// AttachOutput represents either a full screen snapshot (Replace=true) or an incremental chunk.
type AttachOutput struct {
	Data     []byte
	Text     string
	Replace  bool
	Complete bool
	How      string
	Why      string
}

// AttachCallbacks receives live output, status changes, transport mode changes, and errors.
type AttachCallbacks struct {
	OnOutput      func(out AttachOutput)
	OnStatus      func(status OSCStatus)
	OnModeChanged func(mode AttachMode)
	OnExit        func(exitCode *int, reason string)
	OnError       func(err error)
}

// ControlFrame represents a JSON control message sent over the live attach WebSocket.
type ControlFrame struct {
	Type    string   `json:"type"`
	Text    string   `json:"text,omitempty"`
	Keys    []string `json:"keys,omitempty"`
	Cols    int      `json:"cols,omitempty"`
	Rows    int      `json:"rows,omitempty"`
	Observe *bool    `json:"observe,omitempty"`
}

// AttachClient streams raw output and control frames over /herdr-core/attach,
// automatically falling back to periodic terminal/read polling when WS attach is unavailable
// and upgrading back to WebSocket after transient mid-session disconnects.
type AttachClient struct {
	client  *Client
	address string
	opts    AttachOptions
	cb      AttachCallbacks

	mu             sync.Mutex
	mode           AttachMode
	ws             *wsConn
	cancel         context.CancelFunc
	done           chan struct{}
	pollWake       chan struct{}
	lastPolled     string
	terminalClosed bool
	closed         bool
}

// NewAttachClient creates an AttachClient bound to client and terminal address.
func (c *Client) NewAttachClient(address string, opts AttachOptions, cb AttachCallbacks) *AttachClient {
	if opts.Cols <= 0 {
		opts.Cols = 80
	}
	if opts.Rows <= 0 {
		opts.Rows = 24
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 1500 * time.Millisecond
	}
	if opts.ReconnectInitialWait <= 0 {
		opts.ReconnectInitialWait = 3 * time.Second
	}
	if opts.ReadLines <= 0 {
		opts.ReadLines = DefaultReadLines
	}
	return &AttachClient{
		client:   c,
		address:  strings.TrimSpace(address),
		opts:     opts,
		cb:       cb,
		mode:     AttachModeDisconnected,
		pollWake: make(chan struct{}, 1),
	}
}

// Mode returns the active transport mode (websocket, polling, or disconnected).
func (a *AttachClient) Mode() AttachMode {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.mode
}

// Observe reports whether the live attach session is currently in read-only observe mode.
func (a *AttachClient) Observe() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.opts.Observe
}

// Connect opens the WebSocket attach stream and starts reading in the background.
// When WebSocket attach is unavailable (HTTP 404/405/426/501/503 or upgrade failure),
// it automatically falls back to terminal/read polling and returns nil.
func (a *AttachClient) Connect(ctx context.Context) error {
	if a.client == nil || a.address == "" {
		return ErrNotConnected
	}

	a.mu.Lock()
	opts := a.opts
	if a.closed {
		a.mu.Unlock()
		return errors.New("herdr: attach client already closed")
	}
	a.mu.Unlock()

	wsURL, err := a.client.AttachURL(a.address, opts)
	if err != nil {
		return err
	}

	runCtx, cancel := context.WithCancel(context.Background())

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		cancel()
		return errors.New("herdr: attach client already closed")
	}
	a.cancel = cancel
	a.done = make(chan struct{})
	a.mu.Unlock()

	ws, dialErr := dialWebSocket(ctx, wsURL, a.client.API())
	if dialErr == nil {
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			_ = ws.Close()
			close(a.done)
			return nil
		}
		a.ws = ws
		a.mode = AttachModeWebSocket
		a.mu.Unlock()
		a.emitMode(AttachModeWebSocket)
		go a.runSessionLoop(runCtx, ws, true)
		return nil
	}

	// Only hard-fail on explicit auth or plain-HTTP policy rejections; fall back to read polling otherwise.
	var upErr *wsUpgradeError
	if errors.As(dialErr, &upErr) && upErr.StatusCode == 401 {
		a.mu.Lock()
		a.cancel = nil
		close(a.done)
		a.mu.Unlock()
		cancel()
		return &ClientError{StatusCode: 401, Sentinel: ErrUnauthorized, Message: upErr.Error(), Cause: dialErr}
	}
	if errors.Is(dialErr, ErrUnauthorized) {
		a.mu.Lock()
		a.cancel = nil
		close(a.done)
		a.mu.Unlock()
		cancel()
		return dialErr
	}

	go a.runSessionLoop(runCtx, nil, false)
	return nil
}

// SendRaw writes raw PTY bytes directly as a binary WebSocket frame when interactive WS is attached.
func (a *AttachClient) SendRaw(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	a.mu.Lock()
	mode := a.mode
	ws := a.ws
	observe := a.opts.Observe
	a.mu.Unlock()

	if mode != AttachModeWebSocket || ws == nil {
		return ErrNotConnected
	}
	if observe {
		return &ClientError{Code: "OBSERVE_ONLY", Message: "Terminal is in observe mode; switch to interactive mode to type."}
	}
	return ws.WriteBinary(data)
}

// Send transmits a prompt line over interactive WS as a binary PTY frame (matching herdr-core's
// local-bridge binary stdin protocol), or delegates to HTTP terminal/send in polling or observe mode.
func (a *AttachClient) Send(ctx context.Context, text string) error {
	a.mu.Lock()
	mode := a.mode
	ws := a.ws
	observe := a.opts.Observe
	a.mu.Unlock()

	if mode == AttachModeWebSocket && ws != nil && !observe {
		payload := text
		if payload != "" && !strings.HasSuffix(payload, "\r") && !strings.HasSuffix(payload, "\n") {
			payload += "\r"
		}
		return ws.WriteBinary([]byte(payload))
	}
	_, err := a.client.Send(ctx, SendRequest{Address: a.address, Text: text})
	if err == nil {
		a.triggerPollNow()
	}
	return err
}

// Keys transmits named keystrokes over interactive WS as binary PTY escape sequences when all
// key names are known, falling back to HTTP terminal/keys in polling mode or for custom key names.
func (a *AttachClient) Keys(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	a.mu.Lock()
	mode := a.mode
	ws := a.ws
	observe := a.opts.Observe
	a.mu.Unlock()

	if mode == AttachModeWebSocket && ws != nil && !observe {
		if raw, ok := encodePTYKeys(keys); ok {
			return ws.WriteBinary(raw)
		}
	}
	_, err := a.client.Keys(ctx, KeysRequest{Address: a.address, Keys: keys})
	if err == nil {
		a.triggerPollNow()
	}
	return err
}

// encodePTYKeys converts standard herdr-core named keys into raw PTY input bytes
// for binary WebSocket transmission over /herdr-core/attach.
func encodePTYKeys(keys []string) ([]byte, bool) {
	var out []byte
	for _, k := range keys {
		norm := strings.ToLower(strings.TrimSpace(k))
		switch norm {
		case "enter", "return":
			out = append(out, '\r')
		case "esc", "escape":
			out = append(out, 0x1b)
		case "tab":
			out = append(out, '\t')
		case "space":
			out = append(out, ' ')
		case "backspace", "bspace":
			out = append(out, 0x7f)
		case "up":
			out = append(out, 0x1b, '[', 'A')
		case "down":
			out = append(out, 0x1b, '[', 'B')
		case "right":
			out = append(out, 0x1b, '[', 'C')
		case "left":
			out = append(out, 0x1b, '[', 'D')
		case "ctrl+c", "c-c":
			out = append(out, 0x03)
		case "ctrl+d", "c-d":
			out = append(out, 0x04)
		case "ctrl+l", "c-l":
			out = append(out, 0x0c)
		case "ctrl+z", "c-z":
			out = append(out, 0x1a)
		default:
			if len(k) == 1 && k[0] >= 0x20 && k[0] <= 0x7e {
				out = append(out, k[0])
			} else {
				return nil, false
			}
		}
	}
	return out, len(out) > 0
}

// Resize sends a terminal dimension resize control frame over WS.
func (a *AttachClient) Resize(_ context.Context, cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return nil
	}
	a.mu.Lock()
	a.opts.Cols = cols
	a.opts.Rows = rows
	mode := a.mode
	ws := a.ws
	a.mu.Unlock()

	if mode == AttachModeWebSocket && ws != nil {
		return a.writeControl(ws, ControlFrame{Type: "resize", Cols: cols, Rows: rows})
	}
	return nil
}

// SetMode switches observe-only vs interactive attach mode via a control frame over WS.
func (a *AttachClient) SetMode(_ context.Context, observe bool) error {
	a.mu.Lock()
	a.opts.Observe = observe
	cols := a.opts.Cols
	rows := a.opts.Rows
	mode := a.mode
	ws := a.ws
	a.mu.Unlock()

	if mode == AttachModeWebSocket && ws != nil {
		obs := observe
		return a.writeControl(ws, ControlFrame{Type: "mode", Observe: &obs, Cols: cols, Rows: rows})
	}
	return nil
}

// Close shuts down the WebSocket connection or polling loop and waits for cleanup.
func (a *AttachClient) Close() error {
	a.mu.Lock()
	if a.closed {
		done := a.done
		a.mu.Unlock()
		if done != nil {
			<-done
		}
		return nil
	}
	a.closed = true
	cancel := a.cancel
	ws := a.ws
	a.ws = nil
	a.mode = AttachModeDisconnected
	done := a.done
	a.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if ws != nil {
		_ = ws.Close()
	}
	if done != nil {
		<-done
	}
	a.emitMode(AttachModeDisconnected)
	return nil
}

func (a *AttachClient) writeControl(ws *wsConn, frame ControlFrame) error {
	payload, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	return ws.WriteText(payload)
}

func (a *AttachClient) runSessionLoop(ctx context.Context, initialWS *wsConn, canUpgradeWS bool) {
	defer func() {
		a.mu.Lock()
		ws := a.ws
		a.ws = nil
		done := a.done
		a.mu.Unlock()
		if ws != nil {
			_ = ws.Close()
		}
		if done != nil {
			close(done)
		}
	}()

	ws := initialWS
	for {
		if ws != nil {
			a.readWebSocketOnce(ctx, ws)
			ws = nil
			a.mu.Lock()
			closed := a.closed || a.terminalClosed
			a.mu.Unlock()
			if closed || ctx.Err() != nil {
				return
			}
		}

		// Fall back to terminal/read polling and, if WS previously succeeded, periodically
		// attempt to re-upgrade back to live WebSocket streaming with resumed=true.
		reconnected := a.runPollingLoop(ctx, canUpgradeWS)
		if reconnected == nil {
			return
		}
		ws = reconnected
	}
}

func (a *AttachClient) readWebSocketOnce(ctx context.Context, ws *wsConn) {
	defer func() {
		_ = ws.Close()
		a.mu.Lock()
		if a.ws == ws {
			a.ws = nil
		}
		a.mu.Unlock()
	}()

	stopWatch := context.AfterFunc(ctx, func() {
		_ = ws.Close()
	})
	defer stopWatch()

	for {
		op, payload, err := ws.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			a.mu.Lock()
			closed := a.closed || a.terminalClosed
			a.mu.Unlock()
			if !closed && a.cb.OnError != nil {
				a.cb.OnError(err)
			}
			return
		}
		if op == wsOpBinary {
			a.emitOutput(AttachOutput{
				Data: append([]byte(nil), payload...),
				Text: string(payload),
			})
			continue
		}
		a.handleTextFrame(payload)
	}
}

func (a *AttachClient) handleTextFrame(payload []byte) {
	var env struct {
		Type     string          `json:"type"`
		Data     string          `json:"data"`
		Text     string          `json:"text"`
		Encoding string          `json:"encoding"`
		Complete *bool           `json:"complete"`
		How      string          `json:"how"`
		Why      string          `json:"why"`
		Terminal *Terminal       `json:"terminal"`
		Cols     int             `json:"cols"`
		Rows     int             `json:"rows"`
		Observe  *bool           `json:"observe"`
		Status   json.RawMessage `json:"status"`
		State    string          `json:"state"`
		Kind     string          `json:"kind"`
		Msg      string          `json:"msg"`
		App      string          `json:"app"`
		Detail   string          `json:"detail"`
		Title    string          `json:"title"`
		Progress *float64        `json:"progress"`
		ExitCode *int            `json:"exit_code"`
		Reason   string          `json:"reason"`
		Code     string          `json:"code"`
		Message  string          `json:"message"`
	}
	if err := json.Unmarshal(payload, &env); err != nil || env.Type == "" {
		a.emitOutput(AttachOutput{
			Data: append([]byte(nil), payload...),
			Text: string(payload),
		})
		return
	}

	switch strings.ToLower(strings.TrimSpace(env.Type)) {
	case "attached":
		a.mu.Lock()
		if env.Cols > 0 {
			a.opts.Cols = env.Cols
		}
		if env.Rows > 0 {
			a.opts.Rows = env.Rows
		}
		if env.Observe != nil {
			a.opts.Observe = *env.Observe
		}
		a.mu.Unlock()
		if env.Terminal != nil && (env.Terminal.Status != nil || env.Terminal.OSCStatus != nil) && a.cb.OnStatus != nil {
			a.cb.OnStatus(env.Terminal.EffectiveStatus())
		}
	case "resize":
		if env.Cols > 0 && env.Rows > 0 {
			a.mu.Lock()
			a.opts.Cols = env.Cols
			a.opts.Rows = env.Rows
			a.mu.Unlock()
		}
	case "pong":
		return
	case "output", "data", "screen", "snapshot":
		rawStr := env.Data
		if rawStr == "" {
			rawStr = env.Text
		}
		dataBytes := []byte(rawStr)
		if strings.EqualFold(env.Encoding, "base64") && rawStr != "" {
			if decoded, err := base64.StdEncoding.DecodeString(rawStr); err == nil {
				dataBytes = decoded
			}
		}
		replace := env.Type == "screen" || env.Type == "snapshot"
		complete := true
		if env.Complete != nil {
			complete = *env.Complete
		}
		a.emitOutput(AttachOutput{
			Data:     dataBytes,
			Text:     string(dataBytes),
			Replace:  replace,
			Complete: complete,
			How:      env.How,
			Why:      env.Why,
		})
	case "status":
		st := OSCStatus{
			State:    strings.TrimSpace(env.State),
			Kind:     strings.TrimSpace(env.Kind),
			Msg:      env.Msg,
			App:      env.App,
			Detail:   env.Detail,
			Title:    env.Title,
			Progress: env.Progress,
		}
		if len(env.Status) > 0 && string(env.Status) != "null" {
			var nested OSCStatus
			if json.Unmarshal(env.Status, &nested) == nil {
				if nested.State != "" {
					st.State = nested.State
				}
				if nested.Kind != "" {
					st.Kind = nested.Kind
				}
				if nested.Msg != "" {
					st.Msg = nested.Msg
				}
				if nested.App != "" {
					st.App = nested.App
				}
				if nested.Detail != "" {
					st.Detail = nested.Detail
				}
				if nested.Title != "" {
					st.Title = nested.Title
				}
				if nested.Progress != nil {
					st.Progress = nested.Progress
				}
			}
		}
		if (st.State != "" || st.Msg != "" || st.Progress != nil) && a.cb.OnStatus != nil {
			a.cb.OnStatus(st)
		}
	case "exit", "closed":
		if strings.EqualFold(strings.TrimSpace(env.Reason), "terminal_closed") || strings.EqualFold(env.Type, "exit") {
			a.mu.Lock()
			a.terminalClosed = true
			a.mu.Unlock()
		}
		if a.cb.OnExit != nil {
			a.cb.OnExit(env.ExitCode, env.Reason)
		}
	case "error":
		if a.cb.OnError != nil {
			a.cb.OnError(&ClientError{
				Code:    env.Code,
				Message: env.Message,
			})
		}
	}
}

func (a *AttachClient) runPollingLoop(ctx context.Context, retryWS bool) *wsConn {
	a.mu.Lock()
	if a.closed || a.terminalClosed {
		a.mu.Unlock()
		return nil
	}
	a.mode = AttachModePolling
	interval := a.opts.PollInterval
	readLines := a.opts.ReadLines
	reconnectDelay := a.opts.ReconnectInitialWait
	a.mu.Unlock()
	a.emitMode(AttachModePolling)

	pollOnce := func() {
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, err := a.client.Read(reqCtx, a.address, readLines)
		cancel()
		if err != nil {
			if ctx.Err() == nil && a.cb.OnError != nil {
				a.cb.OnError(err)
			}
			return
		}
		a.mu.Lock()
		changed := res.Text != a.lastPolled || a.lastPolled == ""
		a.lastPolled = res.Text
		a.mu.Unlock()
		if changed {
			a.emitOutput(AttachOutput{
				Data:     []byte(res.Text),
				Text:     res.Text,
				Replace:  true,
				Complete: res.Complete,
				How:      res.How,
				Why:      res.Why,
			})
		}
	}

	pollOnce()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var reconnectTimer *time.Timer
	var reconnectCh <-chan time.Time
	if retryWS {
		reconnectTimer = time.NewTimer(reconnectDelay)
		reconnectCh = reconnectTimer.C
		defer reconnectTimer.Stop()
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			pollOnce()
		case <-a.pollWake:
			pollOnce()
		case <-reconnectCh:
			a.mu.Lock()
			if a.closed || a.terminalClosed {
				a.mu.Unlock()
				return nil
			}
			opts := a.opts
			opts.Resumed = true
			a.mu.Unlock()

			wsURL, urlErr := a.client.AttachURL(a.address, opts)
			if urlErr == nil {
				dialCtx, dialCancel := context.WithTimeout(ctx, 8*time.Second)
				ws, dialErr := dialWebSocket(dialCtx, wsURL, a.client.API())
				dialCancel()
				if dialErr == nil {
					a.mu.Lock()
					if a.closed || a.terminalClosed {
						a.mu.Unlock()
						_ = ws.Close()
						return nil
					}
					a.ws = ws
					a.mode = AttachModeWebSocket
					a.mu.Unlock()
					a.emitMode(AttachModeWebSocket)
					return ws
				}
				var upErr *wsUpgradeError
				if errors.As(dialErr, &upErr) && (upErr.StatusCode == 401 || upErr.StatusCode == 404 || upErr.StatusCode == 405 || upErr.StatusCode == 501) {
					// Endpoint no longer supports WS or auth expired; stop retry loop.
					reconnectCh = nil
					continue
				}
			}
			reconnectDelay *= 2
			if reconnectDelay > 30*time.Second {
				reconnectDelay = 30 * time.Second
			}
			reconnectTimer.Reset(reconnectDelay)
		}
	}
}

func (a *AttachClient) triggerPollNow() {
	select {
	case a.pollWake <- struct{}{}:
	default:
	}
}

func (a *AttachClient) emitOutput(out AttachOutput) {
	if a.cb.OnOutput != nil {
		a.cb.OnOutput(out)
	}
}

func (a *AttachClient) emitMode(mode AttachMode) {
	if a.cb.OnModeChanged != nil {
		a.cb.OnModeChanged(mode)
	}
}
