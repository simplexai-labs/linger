package native

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

const stepcodeProtocolError = "PROTOCOL_VIOLATION"

type stepcodeFrame struct {
	Protocol string          `json:"protocol"`
	Version  int             `json:"version"`
	Kind     string          `json:"kind"`
	ID       string          `json:"id"`
	Method   string          `json:"method,omitempty"`
	ReplyTo  string          `json:"replyTo,omitempty"`
	Sequence *int64          `json:"sequence,omitempty"`
	Session  string          `json:"sessionId,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`
	Error    *stepcodeError  `json:"error,omitempty"`
}

type stepcodeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *stepcodeError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

func encodeStepcodeFrame(frame stepcodeFrame) ([]byte, error) {
	frame.Protocol, frame.Version = stepcodeProtocol, stepcodeVersion
	payload, err := json.Marshal(frame)
	if err != nil {
		return nil, err
	}
	if len(payload) > stepcodeMaxFrame {
		return nil, fmt.Errorf("Stepcode frame exceeds %d bytes", stepcodeMaxFrame)
	}
	out := make([]byte, 4+len(payload))
	binary.BigEndian.PutUint32(out[:4], uint32(len(payload)))
	copy(out[4:], payload)
	return out, nil
}

// stepcodeDecoder retains an incomplete header or payload across reads. A
// partial frame is not an error until EOF proves it cannot be completed.
type stepcodeDecoder struct {
	reader io.Reader
	header [4]byte
	buf    []byte
}

func newStepcodeDecoder(reader io.Reader) *stepcodeDecoder {
	return &stepcodeDecoder{reader: reader}
}

func (d *stepcodeDecoder) next() (stepcodeFrame, error) {
	if _, err := io.ReadFull(d.reader, d.header[:]); err != nil {
		return stepcodeFrame{}, err
	}
	length := binary.BigEndian.Uint32(d.header[:])
	if length == 0 || length > stepcodeMaxFrame {
		return stepcodeFrame{}, fmt.Errorf("Stepcode frame length %d is outside 1..%d", length, stepcodeMaxFrame)
	}
	if uint32(cap(d.buf)) < length {
		d.buf = make([]byte, length)
	} else {
		d.buf = d.buf[:length]
	}
	if _, err := io.ReadFull(d.reader, d.buf); err != nil {
		return stepcodeFrame{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(d.buf))
	decoder.DisallowUnknownFields()
	var frame stepcodeFrame
	if err := decoder.Decode(&frame); err != nil {
		return stepcodeFrame{}, fmt.Errorf("invalid Stepcode frame: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return stepcodeFrame{}, errors.New("Stepcode frame contains trailing JSON")
	}
	if frame.Protocol != stepcodeProtocol || frame.Version != stepcodeVersion || frame.ID == "" {
		return stepcodeFrame{}, errors.New("invalid Stepcode frame envelope")
	}
	switch frame.Kind {
	case "request", "event":
		if frame.Method == "" || frame.ReplyTo != "" || frame.Error != nil {
			return stepcodeFrame{}, errors.New("invalid Stepcode request/event envelope")
		}
		if frame.Kind == "event" && (frame.Sequence == nil || *frame.Sequence < 0) {
			return stepcodeFrame{}, errors.New("Stepcode event requires a non-negative sequence")
		}
	case "response":
		if frame.ReplyTo == "" || frame.Method != "" || frame.Sequence != nil || (len(frame.Payload) == 0) == (frame.Error == nil) {
			return stepcodeFrame{}, errors.New("invalid Stepcode response envelope")
		}
	default:
		return stepcodeFrame{}, errors.New("unknown Stepcode frame kind")
	}
	return frame, nil
}

type stepcodePending struct {
	method string
	done   chan stepcodeResponse
}

type stepcodeResponse struct {
	payload json.RawMessage
	err     error
}

// stepcodeConn routes responses by replyTo, events by sequence, and reverse
// requests to the active turn. Writes are serialized so cancellation and
// permission replies cannot interleave their four-byte headers.
type stepcodeConn struct {
	writer          io.Writer
	writeMu         sync.Mutex
	mu              sync.Mutex
	pending         map[string]stepcodePending
	requestSeq      uint64
	responseSeq     uint64
	closed          chan struct{}
	closeOnce       sync.Once
	readErr         error
	handle          func(stepcodeFrame) (json.RawMessage, error)
	onDisconnect    func()
	handlerMu       sync.RWMutex
	handlersMu      sync.Mutex
	pendingHandlers int
	handlersDone    chan struct{}
}

func newStepcodeConn(writer io.Writer) *stepcodeConn {
	return &stepcodeConn{writer: writer, pending: map[string]stepcodePending{}, closed: make(chan struct{})}
}

func (c *stepcodeConn) setHandle(handle func(stepcodeFrame) (json.RawMessage, error)) {
	c.handlerMu.Lock()
	c.handle = handle
	c.handlerMu.Unlock()
}

func (c *stepcodeConn) currentHandle() func(stepcodeFrame) (json.RawMessage, error) {
	c.handlerMu.RLock()
	defer c.handlerMu.RUnlock()
	return c.handle
}

func (c *stepcodeConn) serve(reader io.Reader) {
	decoder := newStepcodeDecoder(reader)
	var lastSequence int64
	for {
		frame, err := decoder.next()
		if err != nil {
			c.closeWithError(err)
			return
		}
		if frame.Kind == "event" {
			expected := int64(1)
			if lastSequence > 0 {
				expected = lastSequence + 1
			}
			if *frame.Sequence != expected {
				c.closeWithError(fmt.Errorf("Stepcode event sequence %d, expected %d", *frame.Sequence, expected))
				return
			}
			lastSequence = *frame.Sequence
		}
		switch frame.Kind {
		case "response":
			c.mu.Lock()
			pending, ok := c.pending[frame.ReplyTo]
			if ok {
				delete(c.pending, frame.ReplyTo)
			}
			c.mu.Unlock()
			if !ok {
				continue
			}
			response := stepcodeResponse{payload: frame.Payload}
			if frame.Error != nil {
				response.err = frame.Error
			}
			select {
			case pending.done <- response:
			case <-c.closed:
				return
			}
		case "request":
			c.mu.Lock()
			c.responseSeq++
			response := stepcodeFrame{Kind: "response", ID: fmt.Sprintf("res_%d", c.responseSeq), ReplyTo: frame.ID, Session: frame.Session}
			c.mu.Unlock()
			handle := c.currentHandle()
			c.beginHandler()
			go func() {
				defer c.endHandler()
				if handle == nil {
					response.Error = &stepcodeError{Code: "METHOD_NOT_SUPPORTED", Message: "no active Stepcode turn"}
				} else {
					payload, handleErr := handle(frame)
					if handleErr != nil {
						response.Error = &stepcodeError{Code: stepcodeProtocolError, Message: sanitizeDiagnostic(handleErr.Error())}
					} else {
						response.Payload = payload
					}
				}
				if err := c.write(response); err != nil {
					c.closeWithError(err)
				}
			}()
		case "event":
			handle := c.currentHandle()
			if handle != nil {
				if _, err := handle(frame); err != nil {
					c.closeWithError(err)
					return
				}
			}
		}
	}
}

func (c *stepcodeConn) beginHandler() {
	c.handlersMu.Lock()
	defer c.handlersMu.Unlock()
	if c.pendingHandlers == 0 {
		c.handlersDone = make(chan struct{})
	}
	c.pendingHandlers++
}

func (c *stepcodeConn) endHandler() {
	c.handlersMu.Lock()
	defer c.handlersMu.Unlock()
	c.pendingHandlers--
	if c.pendingHandlers == 0 {
		close(c.handlersDone)
	}
}

func (c *stepcodeConn) waitHandlers(ctx context.Context) error {
	c.handlersMu.Lock()
	if c.pendingHandlers == 0 {
		c.handlersMu.Unlock()
		return nil
	}
	done := c.handlersDone
	c.handlersMu.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *stepcodeConn) call(ctx context.Context, method string, payload any) (json.RawMessage, error) {
	if ctx == nil {
		panic("Stepcode call requires a context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.requestSeq++
	id := fmt.Sprintf("req_%d", c.requestSeq)
	done := make(chan stepcodeResponse, 1)
	c.pending[id] = stepcodePending{method: method, done: done}
	c.mu.Unlock()
	encoded, err := json.Marshal(payload)
	if err != nil {
		c.removePending(id)
		return nil, err
	}
	frame := stepcodeFrame{Kind: "request", ID: id, Method: method, Payload: encoded}
	if err := c.write(frame); err != nil {
		c.removePending(id)
		return nil, err
	}
	select {
	case response := <-done:
		return response.payload, response.err
	case <-ctx.Done():
		c.removePending(id)
		return nil, ctx.Err()
	case <-c.closed:
		// The response and EOF can become ready together. A completed reply
		// wins over the transport closing after it.
		select {
		case response := <-done:
			return response.payload, response.err
		default:
		}
		c.removePending(id)
		return nil, c.readError()
	}
}

// notify sends a request and does not await its response. It is used only for
// interrupt during cancellation; the turn still waits for query.message result.
func (c *stepcodeConn) notify(method string, payload any) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.requestSeq++
	id := fmt.Sprintf("req_%d", c.requestSeq)
	done := make(chan stepcodeResponse, 1)
	c.pending[id] = stepcodePending{method: method, done: done}
	c.mu.Unlock()
	if err := c.write(stepcodeFrame{Kind: "request", ID: id, Method: method, Payload: encoded}); err != nil {
		c.removePending(id)
		return err
	}
	go func() {
		select {
		case <-done:
		case <-c.closed:
		}
	}()
	return nil
}

func (c *stepcodeConn) removePending(id string) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *stepcodeConn) write(frame stepcodeFrame) error {
	encoded, err := encodeStepcodeFrame(frame)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.writer.Write(encoded)
	return err
}

func (c *stepcodeConn) readError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.readErr == nil {
		return io.EOF
	}
	return c.readErr
}

func (c *stepcodeConn) closeWithError(err error) {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.readErr = err
		close(c.closed)
		c.mu.Unlock()
		if c.onDisconnect != nil {
			c.onDisconnect()
		}
	})
}
