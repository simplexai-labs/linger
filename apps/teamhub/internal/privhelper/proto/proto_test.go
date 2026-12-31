package proto

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"
)

func TestPrologueExactLayout(t *testing.T) {
	helperKey, err := GenerateStaticKey()
	if err != nil {
		t.Fatal(err)
	}
	defer helperKey.Zero()

	got, err := Prologue(helperKey.Public(), "comp_01", "room_02")
	if err != nil {
		t.Fatal(err)
	}
	var want []byte
	want = append(want, "linger-priv-helper/1"...)
	want = append(want, helperKey.Public()...)
	want = append(want, "comp_01"...)
	want = append(want, 0x00)
	want = append(want, "room_02"...)

	if !bytes.Equal(got, want) {
		t.Fatalf("prologue mismatch:\ngot  %x\nwant %x", got, want)
	}

	if _, err := Prologue(helperKey.Public()[:16], "comp_01", "room_02"); err == nil {
		t.Fatal("expected error for short public key")
	}
	if _, err := Prologue(helperKey.Public(), "comp\x001", "room_02"); err == nil {
		t.Fatal("expected error for NUL in computer_id")
	}
	if _, err := Prologue(helperKey.Public(), "comp_01", ""); err == nil {
		t.Fatal("expected error for empty room_id")
	}
}

func TestNoiseIKHandshakeAndDuplexTransport(t *testing.T) {
	helperKey, err := GenerateStaticKey()
	if err != nil {
		t.Fatal(err)
	}
	defer helperKey.Zero()
	phoneKey, err := GenerateStaticKey()
	if err != nil {
		t.Fatal(err)
	}
	defer phoneKey.Zero()

	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	cPhone, cHelper := net.Pipe()
	defer cPhone.Close()
	defer cHelper.Close()

	type helperResult struct {
		tunnel *Tunnel
		peer   []byte
		msg1   HandshakeMsg1
		err    error
	}
	done := make(chan helperResult, 1)
	go func() {
		tun, peer, msg1, herr := HandshakeResponder(
			cHelper,
			helperKey,
			"comp_abc",
			"room_xyz",
			func() time.Time { return now },
			func(peerStatic []byte, m1 HandshakeMsg1) (HandshakeMsg2, error) {
				if subtle.ConstantTimeCompare(peerStatic, phoneKey.Public()) != 1 {
					return HandshakeMsg2{}, errors.New("unauthorized phone")
				}
				return HandshakeMsg2{
					Version:        ProtocolVersion,
					SessionID:      "privsess_01",
					Mode:           "macos_screensharing_bridge",
					DesktopContext: "security_agent",
					IdleTimeoutSec: DefaultIdleTimeoutSec,
					HardCapSec:     DefaultHardCapSec,
					RequiresRFB:    true,
					AccountHint:    "alice",
					Capabilities: Capabilities{
						LockScreen:          true,
						SecurityAgent:       true,
						ScreenSharingBridge: true,
					},
				}, nil
			},
		)
		done <- helperResult{tunnel: tun, peer: peer, msg1: msg1, err: herr}
	}()

	phoneTun, msg2, err := HandshakeInitiator(cPhone, phoneKey, helperKey.Public(), HandshakeMsg1{
		Version:     ProtocolVersion,
		PhoneID:     "phone_01",
		ComputerID:  "comp_abc",
		RoomID:      "room_xyz",
		TakeoverID:  "takeover_01",
		TriggerCode: "SYSTEM_PROMPT_BLOCKED",
		ClientTSMs:  now.UnixMilli(),
	})
	if err != nil {
		t.Fatalf("HandshakeInitiator failed: %v", err)
	}
	hr := <-done
	if hr.err != nil {
		t.Fatalf("HandshakeResponder failed: %v", hr.err)
	}
	if !bytes.Equal(hr.peer, phoneKey.Public()) {
		t.Fatal("responder peer static key mismatch")
	}
	if msg2.SessionID != "privsess_01" || !msg2.RequiresRFB || msg2.AccountHint != "alice" {
		t.Fatalf("unexpected msg2: %+v", msg2)
	}

	// Bidirectional encrypted traffic with strict monotonic sequences.
	errCh := make(chan error, 1)
	go func() {
		if err := phoneTun.SendJSON(FramePointerEvent, PointerEvent{Action: "click", X: 0.5, Y: 0.25}); err != nil {
			errCh <- err
			return
		}
		if err := phoneTun.SendSecretJSON(FrameRFBAuthResponse, RFBAuthResponse{Username: "alice", Password: "secret-password-42"}); err != nil {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	f1, err := hr.tunnel.Recv()
	if err != nil || f1.Type != FramePointerEvent || f1.Seq != 1 {
		t.Fatalf("f1 got (%+v, %v), want pointer seq=1", f1, err)
	}
	f2, err := hr.tunnel.Recv()
	if err != nil || f2.Type != FrameRFBAuthResponse || f2.Seq != 2 {
		t.Fatalf("f2 got (%+v, %v), want rfb_auth_response seq=2", f2, err)
	}
	u, p, err := DecodeSecretRFBAuthResponse(f2.Payload)
	if err != nil {
		t.Fatalf("DecodeSecretRFBAuthResponse failed: %v", err)
	}
	if string(u) != "alice" || string(p) != "secret-password-42" {
		t.Fatalf("decoded creds mismatch: %q / %q", string(u), string(p))
	}
	clear(u)
	clear(p)
	if err := <-errCh; err != nil {
		t.Fatalf("phone send failed: %v", err)
	}

	// Helper -> Phone multi-chunk video frame reassembly.
	rawImg := bytes.Repeat([]byte{0xAB, 0xCD, 0xEF}, 30000) // 90 KiB -> 2 chunks
	chunks, err := ChunkVideoFrame(VideoFrameChunkHeader{
		FrameID:   7,
		LogicalW:  1440,
		LogicalH:  900,
		ScaleX100: 200,
		Codec:     VideoCodecJPEG,
		Context:   DesktopContextSecurityAgent,
		Flags:     VideoFlagCursorVisible,
	}, rawImg)
	if err != nil || len(chunks) != 2 {
		t.Fatalf("ChunkVideoFrame got (%d chunks, %v), want 2", len(chunks), err)
	}
	go func() {
		for _, ch := range chunks {
			_ = hr.tunnel.Send(FrameVideoChunk, ch)
		}
	}()
	var reasm VideoFrameReassembler
	for i := range chunks {
		vf, err := phoneTun.Recv()
		if err != nil || vf.Type != FrameVideoChunk || vf.Seq != uint64(i+1) {
			t.Fatalf("video recv %d failed: %+v %v", i, vf, err)
		}
		hdr, assembled, ready, err := reasm.Add(vf.Payload)
		if err != nil {
			t.Fatalf("reasm Add failed: %v", err)
		}
		if i == 0 && ready {
			t.Fatal("should not be ready after first chunk")
		}
		if i == 1 {
			if !ready || !bytes.Equal(assembled, rawImg) || hdr.Context != DesktopContextSecurityAgent || hdr.LogicalW != 1440 {
				t.Fatalf("reassembled frame mismatch: ready=%v len=%d hdr=%+v", ready, len(assembled), hdr)
			}
		}
	}
}

func TestNoiseIKRejectsCrossRoomPrologueAndReplayWindow(t *testing.T) {
	helperKey, _ := GenerateStaticKey()
	defer helperKey.Zero()
	phoneKey, _ := GenerateStaticKey()
	defer phoneKey.Zero()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

	t.Run("cross-room prologue fails AEAD", func(t *testing.T) {
		cPhone, cHelper := net.Pipe()
		defer cPhone.Close()

		done := make(chan error, 1)
		go func() {
			defer cHelper.Close()
			_, _, _, err := HandshakeResponder(cHelper, helperKey, "comp_1", "room_B", func() time.Time { return now }, func([]byte, HandshakeMsg1) (HandshakeMsg2, error) {
				t.Error("authorize must not be called on prologue mismatch")
				return HandshakeMsg2{}, nil
			})
			done <- err
		}()
		_, _, _ = HandshakeInitiator(cPhone, phoneKey, helperKey.Public(), HandshakeMsg1{
			Version:    ProtocolVersion,
			PhoneID:    "phone_1",
			ComputerID: "comp_1",
			RoomID:     "room_A",
			ClientTSMs: now.UnixMilli(),
		})
		if err := <-done; !errors.Is(err, ErrHandshakeFailed) {
			t.Fatalf("got err %v, want ErrHandshakeFailed", err)
		}
	})

	t.Run("expired client_ts_ms rejected", func(t *testing.T) {
		cPhone, cHelper := net.Pipe()
		defer cPhone.Close()

		done := make(chan error, 1)
		go func() {
			defer cHelper.Close()
			_, _, _, err := HandshakeResponder(cHelper, helperKey, "comp_1", "room_A", func() time.Time { return now }, func([]byte, HandshakeMsg1) (HandshakeMsg2, error) {
				t.Error("authorize must not be called on stale timestamp")
				return HandshakeMsg2{}, nil
			})
			done <- err
		}()
		_, _, _ = HandshakeInitiator(cPhone, phoneKey, helperKey.Public(), HandshakeMsg1{
			Version:    ProtocolVersion,
			PhoneID:    "phone_1",
			ComputerID: "comp_1",
			RoomID:     "room_A",
			ClientTSMs: now.Add(-125 * time.Second).UnixMilli(),
		})
		if err := <-done; !errors.Is(err, ErrReplayWindow) {
			t.Fatalf("got err %v, want ErrReplayWindow", err)
		}
	})
}

func TestSequenceViolationAbortsTunnel(t *testing.T) {
	helperKey, _ := GenerateStaticKey()
	defer helperKey.Zero()
	phoneKey, _ := GenerateStaticKey()
	defer phoneKey.Zero()
	now := time.Now()
	cPhone, cHelper := net.Pipe()
	defer cPhone.Close()
	defer cHelper.Close()

	done := make(chan *Tunnel, 1)
	go func() {
		tun, _, _, err := HandshakeResponder(cHelper, helperKey, "comp_1", "room_1", func() time.Time { return now }, func([]byte, HandshakeMsg1) (HandshakeMsg2, error) {
			return HandshakeMsg2{Version: ProtocolVersion, SessionID: "s1", Mode: "native_system_service", DesktopContext: "winlogon"}, nil
		})
		if err != nil {
			t.Errorf("responder failed: %v", err)
		}
		done <- tun
	}()
	phoneTun, _, err := HandshakeInitiator(cPhone, phoneKey, helperKey.Public(), HandshakeMsg1{
		Version: ProtocolVersion, PhoneID: "p1", ComputerID: "comp_1", RoomID: "room_1", ClientTSMs: now.UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	helperTun := <-done

	// Craft a valid AEAD frame with skipped sequence number (2 instead of 1).
	badPlain, _ := EncodeInnerFrame(FrameHeartbeat, 2, []byte(`{"ts_ms":1}`))
	go func() {
		phoneTun.sendMu.Lock()
		ct, _ := phoneTun.sendCS.Encrypt(nil, nil, badPlain)
		_ = WriteLengthPrefixed(phoneTun.rw, ct)
		phoneTun.sendMu.Unlock()
	}()
	if _, err := helperTun.Recv(); !errors.Is(err, ErrSequenceViolation) {
		t.Fatalf("got %v, want ErrSequenceViolation", err)
	}
}

func TestKeyEventBlocksCtrlAltDel(t *testing.T) {
	ev := KeyEvent{Action: "press", Key: "Delete", Modifiers: []string{"ctrl", "alt"}}
	if !errors.Is(ev.Validate(), ErrForbiddenSASKeyEvent) {
		t.Fatalf("expected ErrForbiddenSASKeyEvent, got %v", ev.Validate())
	}
	ok := KeyEvent{Action: "press", Key: "Enter", Modifiers: []string{"shift"}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("expected valid key event, got %v", err)
	}
	// Verify JSON serialization keeps frozen contract tags.
	raw, _ := json.Marshal(PointerEvent{Action: "scroll", X: 0.5, Y: 0.5, DeltaY: -120})
	if !bytes.Contains(raw, []byte(`"delta_y":-120`)) {
		t.Fatalf("unexpected pointer json: %s", raw)
	}
}
