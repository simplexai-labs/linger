package ipc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

const controlTimeout = 5 * time.Second

// DialFunc dials the local privileged helper endpoint.
type DialFunc func(ctx context.Context, addr string) (net.Conn, error)

// Client speaks TeamHub's local IPC control and opaque tunnel relay protocol
// to the optional privileged remote helper.
type Client struct {
	addr string
	dial DialFunc
}

// NewClient constructs a Client for addr (or DefaultEndpoint() when empty).
func NewClient(addr string) *Client {
	if addr == "" {
		addr = DefaultEndpoint()
	}
	return &Client{addr: addr, dial: dialEndpoint}
}

// NewClientWithDialer constructs a Client with an injected dialer for tests.
func NewClientWithDialer(addr string, dial DialFunc) *Client {
	if dial == nil {
		dial = dialEndpoint
	}
	return &Client{addr: addr, dial: dial}
}

// Endpoint returns the configured IPC address.
func (c *Client) Endpoint() string {
	if c == nil {
		return ""
	}
	return c.addr
}

// Status queries the local privileged helper, returning a graceful not_installed
// status if the helper is not installed on this machine.
func (c *Client) Status(ctx context.Context, computerID, phoneID string) (HelperStatus, error) {
	if c == nil {
		return NotInstalledStatus(computerID), nil
	}
	resp, err := c.control(ctx, ControlRequest{
		Op:         "status",
		ComputerID: computerID,
		PhoneID:    phoneID,
	})
	if errors.Is(err, ErrHelperNotInstalled) {
		return NotInstalledStatus(computerID), nil
	}
	if err != nil {
		return HelperStatus{}, err
	}
	if resp.Status == nil {
		return HelperStatus{}, ErrHelperUnavailable
	}
	status := *resp.Status
	if status.ComputerID == "" {
		status.ComputerID = computerID
	}
	return status, nil
}

// RevokePhone removes phoneID from the helper's authorized store and kills its
// active privileged session without requiring an administrator password.
func (c *Client) RevokePhone(ctx context.Context, computerID, phoneID string) (HelperStatus, error) {
	if c == nil {
		return HelperStatus{}, ErrHelperNotInstalled
	}
	resp, err := c.control(ctx, ControlRequest{
		Op:         "revoke_phone",
		ComputerID: computerID,
		PhoneID:    phoneID,
	})
	if err != nil {
		return HelperStatus{}, err
	}
	if resp.Status == nil {
		return HelperStatus{}, ErrHelperUnavailable
	}
	status := *resp.Status
	if status.ComputerID == "" {
		status.ComputerID = computerID
	}
	return status, nil
}

// SetEnabled pauses or resumes the installed privileged helper.
func (c *Client) SetEnabled(ctx context.Context, computerID string, enabled bool) (HelperStatus, error) {
	if c == nil {
		return HelperStatus{}, ErrHelperNotInstalled
	}
	resp, err := c.control(ctx, ControlRequest{
		Op:         "set_enabled",
		ComputerID: computerID,
		Enabled:    &enabled,
	})
	if err != nil {
		return HelperStatus{}, err
	}
	if resp.Status == nil {
		return HelperStatus{}, ErrHelperUnavailable
	}
	status := *resp.Status
	if status.ComputerID == "" {
		status.ComputerID = computerID
	}
	return status, nil
}

// KillSession immediately terminates sessionID (or any active session if empty).
func (c *Client) KillSession(ctx context.Context, sessionID string) error {
	if c == nil {
		return ErrHelperNotInstalled
	}
	_, err := c.control(ctx, ControlRequest{
		Op:        "kill_session",
		SessionID: sessionID,
	})
	return err
}

// AuditLog reads recent hash-chained audit entries from the helper.
func (c *Client) AuditLog(ctx context.Context, limit int) (AuditPage, error) {
	if c == nil {
		return AuditPage{}, ErrHelperNotInstalled
	}
	resp, err := c.control(ctx, ControlRequest{
		Op:    "audit_log",
		Limit: limit,
	})
	if err != nil {
		return AuditPage{}, err
	}
	if resp.Audit == nil {
		return AuditPage{Items: []AuditEntry{}, ChainValid: true}, nil
	}
	return *resp.Audit, nil
}

// OpenTunnel dials the local privileged helper, performs the single-line tunnel
// open handshake, and returns the raw connection switched into opaque binary
// Noise_IK byte-relay mode without over-reading past the newline delimiter.
func (c *Client) OpenTunnel(ctx context.Context, req TunnelOpenRequest) (net.Conn, error) {
	if c == nil {
		return nil, ErrHelperNotInstalled
	}
	conn, err := c.dial(ctx, c.addr)
	if err != nil {
		return nil, err
	}
	if err := conn.SetDeadline(time.Now().Add(controlTimeout)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := writeControlLine(conn, ControlRequest{
		Op:         "tunnel",
		ComputerID: req.ComputerID,
		RoomID:     req.RoomID,
		TakeoverID: req.TakeoverID,
		Trigger:    req.Trigger,
	}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	line, err := readLineExact(conn, MaxTunnelHeaderBytes)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("%w: %v", ErrHelperUnavailable, err)
	}
	var resp ControlResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("%w: malformed tunnel response", ErrHelperUnavailable)
	}
	if !resp.OK {
		_ = conn.Close()
		code := resp.Code
		if code == "" {
			code = "HELPER_UNAVAILABLE"
		}
		return nil, &HelperError{Code: code, Message: resp.Message}
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func (c *Client) control(ctx context.Context, req ControlRequest) (ControlResponse, error) {
	conn, err := c.dial(ctx, c.addr)
	if err != nil {
		return ControlResponse{}, err
	}
	defer conn.Close()

	deadline := time.Now().Add(controlTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return ControlResponse{}, err
	}
	if err := writeControlLine(conn, req); err != nil {
		return ControlResponse{}, err
	}
	line, err := readLineExact(conn, MaxControlLineBytes)
	if err != nil {
		return ControlResponse{}, fmt.Errorf("%w: %v", ErrHelperUnavailable, err)
	}
	var resp ControlResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return ControlResponse{}, fmt.Errorf("%w: malformed control response", ErrHelperUnavailable)
	}
	if !resp.OK {
		code := resp.Code
		if code == "" {
			code = "HELPER_ERROR"
		}
		return ControlResponse{}, &HelperError{Code: code, Message: resp.Message}
	}
	return resp, nil
}

func writeControlLine(w io.Writer, req ControlRequest) error {
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = w.Write(raw)
	return err
}

// readLineExact reads up to maxBytes ending in '\n' without buffering any
// trailing bytes from the underlying stream, preserving exact framing when
// transitioning from JSON-line IPC into raw binary Noise_IK relay mode.
func readLineExact(r io.Reader, maxBytes int) ([]byte, error) {
	buf := make([]byte, 0, 256)
	var one [1]byte
	for len(buf) < maxBytes {
		n, err := r.Read(one[:])
		if n == 1 {
			if one[0] == '\n' {
				return bytes.TrimSuffix(buf, []byte{'\r'}), nil
			}
			buf = append(buf, one[0])
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, errors.New("ipc header line exceeds limit")
}
