package mobilegateway

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/flynn/noise"

	privproto "github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/proto"
)

type stubTunnelOpener struct {
	open func(ctx context.Context, req PrivilegedTunnelRequest) (net.Conn, error)
}

func (s stubTunnelOpener) OpenPrivilegedTunnel(ctx context.Context, req PrivilegedTunnelRequest) (net.Conn, error) {
	return s.open(ctx, req)
}

// streamConn adapts one open mobilegateway frameSocket stream on testPhone
// into an io.ReadWriter so privproto.HandshakeInitiator runs directly over the
// outer Noise_XK tunnel.
type streamConn struct {
	phone    *testPhone
	streamID uint32
	buf      []byte
}

func (c *streamConn) Read(p []byte) (int, error) {
	for len(c.buf) == 0 {
		f, ok := <-c.phone.frames
		if !ok {
			return 0, io.EOF
		}
		if f.stream != c.streamID {
			continue
		}
		switch f.kind {
		case frameData:
			c.buf = append(c.buf, f.payload...)
		case frameEnd, frameReset:
			return 0, io.EOF
		}
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

func (c *streamConn) Write(p []byte) (int, error) {
	c.phone.write(frameData, c.streamID, p)
	return len(p), nil
}

func newPrivilegedTunnelTestGateway(t *testing.T, opener PrivilegedTunnelOpener) (*Gateway, *testPhone, func()) {
	t.Helper()
	secret := make([]byte, 32)
	for i := range secret {
		secret[i] = byte(i + 1)
	}
	key, err := NewStaticKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	phoneKey, err := privproto.GenerateStaticKey()
	if err != nil {
		t.Fatal(err)
	}
	phones := &fakePhones{
		known: map[string]Phone{
			string(phoneKey.Public()): {ID: "phone_01", SessionDigest: []byte("digest_01")},
		},
	}
	gw := New(Config{
		Key:              key,
		ComputerName:     "TestMac",
		PrivilegedTunnel: opener,
	}, http.NotFoundHandler(), phones, slog.New(slog.NewTextHandler(io.Discard, nil)))

	gwWire, phoneWire := newPipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		gw.serve(ctx, gwWire, "lan")
	}()
	phone := dialPhone(t, phoneWire, key.Public(), privprotoKeyToNoise(phoneKey), helloPayload{
		Type:           "resume",
		DownlinkWindow: 256 * 1024,
	})
	cleanup := func() {
		cancel()
		phoneWire.Close(closeNormal, "")
		<-done
	}
	return gw, phone, cleanup
}

func privprotoKeyToNoise(k privproto.StaticKey) noise.DHKey {
	return noise.DHKey{Private: k.Private(), Public: k.Public()}
}

func TestPrivilegedTunnelUnconfiguredReturns404JSON(t *testing.T) {
	_, phone, cleanup := newPrivilegedTunnelTestGateway(t, nil)
	defer cleanup()

	head, _ := json.Marshal(socketHead{
		Path:    "/v0/rooms/room_01/privileged-tunnel",
		Headers: map[string]string{"X-Linger-Privileged-Computer-Id": "comp_01"},
	})
	phone.write(frameSocket, 1, head)

	respFrame := <-phone.frames
	if respFrame.kind != frameResponse {
		t.Fatalf("expected frameResponse, got kind %d", respFrame.kind)
	}
	var resp responseHead
	if err := json.Unmarshal(respFrame.payload, &resp); err != nil || resp.Status != http.StatusNotFound {
		t.Fatalf("expected 404 responseHead, got %+v err=%v", resp, err)
	}
	dataFrame := <-phone.frames
	if dataFrame.kind != frameData {
		t.Fatalf("expected frameData error body, got %d", dataFrame.kind)
	}
	var errBody struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(dataFrame.payload, &errBody); err != nil || errBody.Error.Code != "NOT_AVAILABLE_ON_MOBILE" {
		t.Fatalf("unexpected error body: %s", dataFrame.payload)
	}
	endFrame := <-phone.frames
	if endFrame.kind != frameEnd {
		t.Fatalf("expected frameEnd, got %d", endFrame.kind)
	}
}

func TestPrivilegedTunnelRejectionReturnsStructuredStatus(t *testing.T) {
	opener := stubTunnelOpener{
		open: func(_ context.Context, req PrivilegedTunnelRequest) (net.Conn, error) {
			if req.RoomID != "room_01" || req.ComputerID != "comp_01" || req.Trigger != "DESKTOP_LOCKED" {
				t.Errorf("unexpected tunnel request: %+v", req)
			}
			return nil, &PrivilegedTunnelRejection{
				Status:  http.StatusConflict,
				Code:    "HELPER_DISABLED",
				Message: "Privileged helper is paused",
			}
		},
	}
	_, phone, cleanup := newPrivilegedTunnelTestGateway(t, opener)
	defer cleanup()

	head, _ := json.Marshal(socketHead{
		Path: "/v0/rooms/room_01/privileged-tunnel",
		Headers: map[string]string{
			"X-Linger-Privileged-Computer-Id": "comp_01",
			"X-Linger-Privileged-Trigger":     "DESKTOP_LOCKED",
		},
	})
	phone.write(frameSocket, 3, head)

	var resp responseHead
	_ = json.Unmarshal((<-phone.frames).payload, &resp)
	if resp.Status != http.StatusConflict {
		t.Fatalf("expected 409, got %d", resp.Status)
	}
	_ = <-phone.frames // JSON error body
	if f := <-phone.frames; f.kind != frameEnd {
		t.Fatalf("expected frameEnd, got %d", f.kind)
	}
}

func TestPrivilegedTunnelRelaysNestedNoiseIKOpaqueBytes(t *testing.T) {
	helperKey, err := privproto.GenerateStaticKey()
	if err != nil {
		t.Fatal(err)
	}
	defer helperKey.Zero()
	phoneInnerKey, err := privproto.GenerateStaticKey()
	if err != nil {
		t.Fatal(err)
	}
	defer phoneInnerKey.Zero()

	now := time.Now()
	helperErr := make(chan error, 1)
	opener := stubTunnelOpener{
		open: func(_ context.Context, req PrivilegedTunnelRequest) (net.Conn, error) {
			gwSide, helperSide := net.Pipe()
			go func() {
				defer helperSide.Close()
				tun, _, _, err := privproto.HandshakeResponder(
					helperSide,
					helperKey,
					req.ComputerID,
					req.RoomID,
					func() time.Time { return now },
					func(peerPub []byte, msg1 privproto.HandshakeMsg1) (privproto.HandshakeMsg2, error) {
						if subtle.ConstantTimeCompare(peerPub, phoneInnerKey.Public()) != 1 {
							t.Errorf("inner peer key mismatch")
						}
						return privproto.HandshakeMsg2{
							Version:        privproto.ProtocolVersion,
							SessionID:      "privsess_e2e",
							Mode:           "macos_screensharing_bridge",
							DesktopContext: "security_agent",
							RequiresRFB:    true,
						}, nil
					},
				)
				if err != nil {
					helperErr <- err
					return
				}
				f, err := tun.Recv()
				if err != nil || f.Type != privproto.FramePointerEvent || f.Seq != 1 {
					helperErr <- io.ErrUnexpectedEOF
					return
				}
				if err := tun.SendJSON(privproto.FrameSessionState, privproto.SessionStateEvent{
					State: "desktop_returned_to_normal",
				}); err != nil {
					helperErr <- err
					return
				}
				helperErr <- nil
			}()
			return gwSide, nil
		},
	}

	_, phone, cleanup := newPrivilegedTunnelTestGateway(t, opener)
	defer cleanup()

	head, _ := json.Marshal(socketHead{
		Path: "/v0/rooms/room_99/privileged-tunnel",
		Headers: map[string]string{
			"X-Linger-Privileged-Computer-Id": "comp_99",
			"X-Linger-Privileged-Trigger":     "SYSTEM_PROMPT_BLOCKED",
		},
	})
	phone.write(frameSocket, 5, head)

	var resp responseHead
	if f := <-phone.frames; f.kind != frameResponse || json.Unmarshal(f.payload, &resp) != nil || resp.Status != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101 Switching Protocols, got %+v resp=%+v", f, resp)
	}

	sc := &streamConn{phone: phone, streamID: 5}
	tun, msg2, err := privproto.HandshakeInitiator(sc, phoneInnerKey, helperKey.Public(), privproto.HandshakeMsg1{
		Version:     privproto.ProtocolVersion,
		PhoneID:     "phone_01",
		ComputerID:  "comp_99",
		RoomID:      "room_99",
		TriggerCode: "SYSTEM_PROMPT_BLOCKED",
		ClientTSMs:  now.UnixMilli(),
	})
	if err != nil {
		t.Fatalf("inner Noise_IK handshake over mobilegateway failed: %v", err)
	}
	if msg2.SessionID != "privsess_e2e" || !msg2.RequiresRFB {
		t.Fatalf("unexpected msg2: %+v", msg2)
	}
	if err := tun.SendJSON(privproto.FramePointerEvent, privproto.PointerEvent{Action: "click", X: 0.4, Y: 0.6}); err != nil {
		t.Fatalf("inner send failed: %v", err)
	}
	stateFrame, err := tun.Recv()
	if err != nil || stateFrame.Type != privproto.FrameSessionState {
		t.Fatalf("expected session_state frame, got (%+v, %v)", stateFrame, err)
	}
	phone.write(frameEnd, 5, nil)
	if err := <-helperErr; err != nil {
		t.Fatalf("helper goroutine failed: %v", err)
	}
}
