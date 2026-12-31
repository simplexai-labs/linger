package ipc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
)

func TestClientNotInstalledFallback(t *testing.T) {
	c := NewClientWithDialer("/nonexistent/helper.sock", func(context.Context, string) (net.Conn, error) {
		return nil, ErrHelperNotInstalled
	})
	st, err := c.Status(context.Background(), "comp_01", "phone_01")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if st.State != "not_installed" || st.ComputerID != "comp_01" || st.ActionRequired == nil || *st.ActionRequired != "install" {
		t.Fatalf("unexpected fallback status: %+v", st)
	}
}

func TestClientOpenTunnelPreservesBinaryPayloadBoundary(t *testing.T) {
	c := NewClientWithDialer("mem://helper", func(context.Context, string) (net.Conn, error) {
		clientConn, serverConn := net.Pipe()
		go func() {
			defer serverConn.Close()
			line, err := readLineExact(serverConn, MaxTunnelHeaderBytes)
			if err != nil {
				return
			}
			var req ControlRequest
			if err := json.Unmarshal(line, &req); err != nil || req.Op != "tunnel" || req.RoomID != "room_1" {
				return
			}
			// Send OK header immediately followed by binary Noise_IK bytes in one write.
			resp := append([]byte(`{"ok":true}`+"\n"), []byte{0x00, 0x04, 0xDE, 0xAD, 0xBE, 0xEF}...)
			_, _ = serverConn.Write(resp)
		}()
		return clientConn, nil
	})

	conn, err := c.OpenTunnel(context.Background(), TunnelOpenRequest{
		ComputerID: "comp_1",
		RoomID:     "room_1",
		Trigger:    "DESKTOP_LOCKED",
	})
	if err != nil {
		t.Fatalf("OpenTunnel failed: %v", err)
	}
	defer conn.Close()

	got := make([]byte, 6)
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("ReadFull binary payload failed: %v", err)
	}
	want := []byte{0x00, 0x04, 0xDE, 0xAD, 0xBE, 0xEF}
	if !bytes.Equal(got, want) {
		t.Fatalf("binary payload corrupted across header boundary: got %x want %x", got, want)
	}
}

func TestClientOpenTunnelStructuredRejection(t *testing.T) {
	c := NewClientWithDialer("mem://helper", func(context.Context, string) (net.Conn, error) {
		clientConn, serverConn := net.Pipe()
		go func() {
			defer serverConn.Close()
			_, _ = readLineExact(serverConn, MaxTunnelHeaderBytes)
			_, _ = serverConn.Write([]byte(`{"ok":false,"code":"HELPER_DISABLED","message":"paused by owner"}` + "\n"))
		}()
		return clientConn, nil
	})
	_, err := c.OpenTunnel(context.Background(), TunnelOpenRequest{ComputerID: "comp_1", RoomID: "room_1"})
	var helperErr *HelperError
	if !errors.As(err, &helperErr) || helperErr.Code != "HELPER_DISABLED" {
		t.Fatalf("got err %v, want HelperError(HELPER_DISABLED)", err)
	}
}
