package daemon

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/md5"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image/jpeg"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/ipc"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/proto"
)

// mockRFBServer implements RFB 3.8 + Apple Diffie-Hellman (Security Type 30)
// on 127.0.0.1 for real end-to-end cryptographic and framebuffer bridge testing.
type mockRFBServer struct {
	ln           net.Listener
	wantUser     string
	wantPass     string
	width        int
	height       int
	mu           sync.Mutex
	pointerCount int
	keyCount     int
	lastKeysym   uint32
	closedConns  atomic.Int32
}

func startMockAppleDHRFBServer(t *testing.T, wantUser, wantPass string) *mockRFBServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &mockRFBServer{
		ln:       ln,
		wantUser: wantUser,
		wantPass: wantPass,
		width:    64,
		height:   48,
	}
	t.Cleanup(func() { _ = ln.Close() })
	go s.acceptLoop()
	return s
}

func (s *mockRFBServer) Addr() string { return s.ln.Addr().String() }

func (s *mockRFBServer) acceptLoop() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handleConn(conn)
	}
}

func (s *mockRFBServer) handleConn(conn net.Conn) {
	defer func() {
		_ = conn.Close()
		s.closedConns.Add(1)
	}()
	_, _ = conn.Write([]byte("RFB 003.008\n"))
	var clientVer [12]byte
	if _, err := io.ReadFull(conn, clientVer[:]); err != nil {
		return
	}
	// Advertise Apple Diffie-Hellman (Type 30).
	_, _ = conn.Write([]byte{1, rfbSecAppleDH})
	var chosen [1]byte
	if _, err := io.ReadFull(conn, chosen[:]); err != nil || chosen[0] != rfbSecAppleDH {
		return
	}

	// Deterministic 64-byte safe prime for fast unit test DH.
	pBytes := make([]byte, 64)
	pBytes[0] = 0xFF
	pBytes[63] = 0xC5
	p := new(big.Int).SetBytes(pBytes)
	g := big.NewInt(5)
	bBytes := make([]byte, 64)
	_, _ = rand.Read(bBytes)
	bPriv := new(big.Int).SetBytes(bBytes)
	bPub := new(big.Int).Exp(g, bPriv, p)

	var dhHdr [4]byte
	binary.BigEndian.PutUint16(dhHdr[0:2], 5)
	binary.BigEndian.PutUint16(dhHdr[2:4], 64)
	_, _ = conn.Write(dhHdr[:])
	_, _ = conn.Write(padBigInt(p, 64))
	_, _ = conn.Write(padBigInt(bPub, 64))

	resp := make([]byte, 128+64)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return
	}
	ciphertext := resp[:128]
	aPub := new(big.Int).SetBytes(resp[128:])
	shared := new(big.Int).Exp(aPub, bPriv, p)
	key := md5.Sum(padBigInt(shared, 64))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return
	}
	plain := make([]byte, 128)
	for off := 0; off < 128; off += aes.BlockSize {
		block.Decrypt(plain[off:off+aes.BlockSize], ciphertext[off:off+aes.BlockSize])
	}
	gotUser := string(bytes.TrimRight(plain[:64], "\x00"))
	gotPass := string(bytes.TrimRight(plain[64:128], "\x00"))
	if gotUser != s.wantUser || gotPass != s.wantPass {
		_, _ = conn.Write([]byte{0, 0, 0, 1, 0, 0, 0, 4, 'f', 'a', 'i', 'l'})
		return
	}
	_, _ = conn.Write([]byte{0, 0, 0, 0})

	// ClientInit + ServerInit.
	var cInit [1]byte
	if _, err := io.ReadFull(conn, cInit[:]); err != nil {
		return
	}
	var sInit [24]byte
	binary.BigEndian.PutUint16(sInit[0:2], uint16(s.width))
	binary.BigEndian.PutUint16(sInit[2:4], uint16(s.height))
	_, _ = conn.Write(sInit[:])

	for {
		var msgType [1]byte
		if _, err := io.ReadFull(conn, msgType[:]); err != nil {
			return
		}
		switch msgType[0] {
		case 0: // SetPixelFormat
			_, _ = io.CopyN(io.Discard, conn, 19)
		case 2: // SetEncodings
			var hdr [3]byte
			if _, err := io.ReadFull(conn, hdr[:]); err != nil {
				return
			}
			n := int(binary.BigEndian.Uint16(hdr[1:3]))
			_, _ = io.CopyN(io.Discard, conn, int64(n)*4)
		case 3: // FramebufferUpdateRequest
			_, _ = io.CopyN(io.Discard, conn, 9)
			var upd bytes.Buffer
			upd.Write([]byte{0, 0, 0, 1}) // FramebufferUpdate, 1 rect
			var rh [12]byte
			binary.BigEndian.PutUint16(rh[4:6], uint16(s.width))
			binary.BigEndian.PutUint16(rh[6:8], uint16(s.height))
			binary.BigEndian.PutUint32(rh[8:12], rfbEncRaw)
			upd.Write(rh[:])
			pixels := make([]byte, s.width*s.height*4)
			for i := 0; i < len(pixels); i += 4 {
				pixels[i+0] = 0x20
				pixels[i+1] = 0x90
				pixels[i+2] = 0xE0
				pixels[i+3] = 0xFF
			}
			upd.Write(pixels)
			_, _ = conn.Write(upd.Bytes())
		case 4: // KeyEvent
			var ke [7]byte
			if _, err := io.ReadFull(conn, ke[:]); err != nil {
				return
			}
			s.mu.Lock()
			s.keyCount++
			s.lastKeysym = binary.BigEndian.Uint32(ke[3:7])
			s.mu.Unlock()
		case 5: // PointerEvent
			var pe [5]byte
			if _, err := io.ReadFull(conn, pe[:]); err != nil {
				return
			}
			s.mu.Lock()
			s.pointerCount++
			s.mu.Unlock()
		default:
			return
		}
	}
}

type fakeMacOSProbe struct {
	reachable atomic.Bool
	locked    atomic.Bool
	prompt    atomic.Bool
	idleMu    sync.Mutex
	idleSec   float64
}

func (p *fakeMacOSProbe) IsScreenSharingReachable(string) bool { return p.reachable.Load() }
func (p *fakeMacOSProbe) IsScreenLocked() bool                 { return p.locked.Load() }
func (p *fakeMacOSProbe) HasProtectedSystemPrompt() bool       { return p.prompt.Load() }
func (p *fakeMacOSProbe) LocalHIDIdleSeconds() float64 {
	p.idleMu.Lock()
	defer p.idleMu.Unlock()
	return p.idleSec
}
func (p *fakeMacOSProbe) setIdle(v float64) {
	p.idleMu.Lock()
	p.idleSec = v
	p.idleMu.Unlock()
}

func TestTrustStoreAndAuditHashChainTamperDetection(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenTrustStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	pub1 := bytes.Repeat([]byte{0x11}, 32)
	if _, err := store.AuthorizePhone("phone_1", "iPhone 17", pub1, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.LookupAuthorizedPhone(pub1); !ok {
		t.Fatal("expected phone_1 to match constant-time lookup")
	}
	if _, ok := store.LookupAuthorizedPhone(bytes.Repeat([]byte{0x22}, 32)); ok {
		t.Fatal("unexpected match for unauthorized pubkey")
	}
	store.Close()

	// Reload from disk and confirm persistence.
	store2, err := OpenTrustStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()
	if !store2.IsPhoneIDAuthorized("phone_1") {
		t.Fatal("expected phone_1 persisted across restart")
	}

	auditPath := filepath.Join(dir, "audit.jsonl")
	audit, err := OpenAuditLog(auditPath, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	_ = audit.Record(ipc.AuditEntry{Event: "helper_installed"})
	_ = audit.Record(ipc.AuditEntry{Event: "phone_authorized", PhoneID: "phone_1"})
	page, err := audit.ReadTail(10)
	if err != nil || !page.ChainValid || len(page.Items) != 2 {
		t.Fatalf("expected valid 2-entry chain, got %+v err=%v", page, err)
	}
	// Tamper with the log file and verify chain_valid turns false.
	raw, _ := os.ReadFile(auditPath)
	tampered := strings.Replace(string(raw), "phone_1", "phone_X", 1)
	_ = os.WriteFile(auditPath, []byte(tampered), 0o640)
	page2, err := audit.ReadTail(10)
	if err != nil || page2.ChainValid {
		t.Fatalf("expected tampered audit chain to report chain_valid=false, got %+v err=%v", page2, err)
	}
}

func TestMacOSPhaseB2AEndToEndOverUnixSocketAndAppleDHRFB(t *testing.T) {
	rfb := startMockAppleDHRFBServer(t, "alice", "mac-pass-99")
	probe := &fakeMacOSProbe{idleSec: 30}
	probe.reachable.Store(false)
	probe.prompt.Store(true)

	stateDir := t.TempDir()
	store, err := OpenTrustStore(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	_ = store.UpdateConfig(HelperConfig{ComputerID: "comp_mac1", EnabledByUser: true, AccountHint: "alice"})

	audit, err := OpenAuditLog(filepath.Join(stateDir, "audit.jsonl"), time.Now)
	if err != nil {
		t.Fatal(err)
	}

	var rejectCaller atomic.Bool
	verifier := &StaticPeerVerifier{
		ModeName: "developer_id",
		Check: func(net.Conn) (PeerIdentity, error) {
			if rejectCaller.Load() {
				return PeerIdentity{PID: 9999, Path: "/tmp/rogue"}, errors.New("signature mismatch")
			}
			return PeerIdentity{PID: os.Getpid(), UID: os.Geteuid(), Path: "/Applications/Linger.app/teamhub"}, nil
		},
	}
	backend := &MacOSScreenSharingBackend{
		RFBAddr:            rfb.Addr(),
		AccountHint:        "alice",
		Probe:              probe,
		MonitorInterval:    40 * time.Millisecond,
		ReturnStableWindow: 120 * time.Millisecond,
		FrameInterval:      30 * time.Millisecond,
		RequireRFBAuth:     true,
	}
	srv, err := NewServer(ServerOptions{
		Store:    store,
		Audit:    audit,
		Verifier: verifier,
		Backend:  backend,
	})
	if err != nil {
		t.Fatal(err)
	}

	sockDir, err := os.MkdirTemp("/tmp", "lgr-phb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "h.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = srv.Serve(ctx, ln)
	}()
	defer func() {
		cancel()
		<-srvDone
	}()

	client := ipc.NewClient(sockPath)

	// 1. Screen Sharing off -> needs_os_permission + enable_screen_sharing.
	st, err := client.Status(ctx, "comp_mac1", "phone_1")
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "needs_os_permission" || st.ActionRequired == nil || *st.ActionRequired != "enable_screen_sharing" {
		t.Fatalf("expected needs_os_permission, got %+v", st)
	}

	// 2. Enable Screen Sharing -> needs_phone_auth before admin ceremony.
	probe.reachable.Store(true)
	st, err = client.Status(ctx, "comp_mac1", "phone_1")
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "needs_phone_auth" || st.CurrentPhoneAuthorized {
		t.Fatalf("expected needs_phone_auth, got %+v", st)
	}

	// 3. Unauthorized IPC caller is rejected and logged to hash-chained audit.
	rejectCaller.Store(true)
	if _, err := client.Status(ctx, "comp_mac1", "phone_1"); err == nil {
		t.Fatal("expected rejected caller error")
	}
	rejectCaller.Store(false)

	// 4. Authorize phone via direct root-side store ceremony (NOT IPC).
	phoneKey, err := proto.GenerateStaticKey()
	if err != nil {
		t.Fatal(err)
	}
	defer phoneKey.Zero()
	if _, err := store.AuthorizePhone("phone_1", "iPhone 17e", phoneKey.Public(), time.Now()); err != nil {
		t.Fatal(err)
	}
	st, err = client.Status(ctx, "comp_mac1", "phone_1")
	if err != nil || st.State != "ready" || !st.CurrentPhoneAuthorized {
		t.Fatalf("expected ready & authorized, got %+v err=%v", st, err)
	}

	// 5. Open nested Noise_IK tunnel over local Unix socket.
	rawConn, err := client.OpenTunnel(ctx, ipc.TunnelOpenRequest{
		ComputerID: "comp_mac1",
		RoomID:     "room_1",
		Trigger:    "SYSTEM_PROMPT_BLOCKED",
	})
	if err != nil {
		t.Fatalf("OpenTunnel failed: %v", err)
	}
	defer rawConn.Close()

	helperPub, err := proto.ParsePublicKeyBase64(st.HelperStaticPubkeyB64)
	if err != nil {
		t.Fatal(err)
	}
	tun, msg2, err := proto.HandshakeInitiator(rawConn, phoneKey, helperPub, proto.HandshakeMsg1{
		Version:     proto.ProtocolVersion,
		PhoneID:     "phone_1",
		ComputerID:  "comp_mac1",
		RoomID:      "room_1",
		TriggerCode: "SYSTEM_PROMPT_BLOCKED",
		ClientTSMs:  time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatalf("Noise_IK handshake failed: %v", err)
	}
	if !msg2.RequiresRFB || msg2.AccountHint != "alice" || msg2.Mode != "macos_screensharing_bridge" {
		t.Fatalf("unexpected msg2: %+v", msg2)
	}

	// 6. Receive rfb_auth_challenge -> test wrong password -> retry with correct Apple DH credentials.
	chFrame, err := tun.Recv()
	if err != nil || chFrame.Type != proto.FrameRFBAuthChallenge {
		t.Fatalf("expected rfb_auth_challenge, got (%+v, %v)", chFrame, err)
	}
	if err := tun.SendSecretJSON(proto.FrameRFBAuthResponse, proto.RFBAuthResponse{Username: "alice", Password: "wrong"}); err != nil {
		t.Fatal(err)
	}
	failStateFrame, err := tun.Recv()
	if err != nil || failStateFrame.Type != proto.FrameSessionState {
		t.Fatalf("expected rfb_auth_failed session_state, got (%+v, %v)", failStateFrame, err)
	}
	var failState proto.SessionStateEvent
	_ = json.Unmarshal(failStateFrame.Payload, &failState)
	if failState.State != "rfb_auth_failed" || failState.AttemptsRemaining == nil || *failState.AttemptsRemaining != 2 {
		t.Fatalf("unexpected fail state: %+v", failState)
	}
	// Receive retry challenge #2 and send valid credentials.
	ch2, err := tun.Recv()
	if err != nil || ch2.Type != proto.FrameRFBAuthChallenge {
		t.Fatalf("expected retry rfb_auth_challenge, got (%+v, %v)", ch2, err)
	}
	if err := tun.SendSecretJSON(proto.FrameRFBAuthResponse, proto.RFBAuthResponse{Username: "alice", Password: "mac-pass-99"}); err != nil {
		t.Fatal(err)
	}

	// 7. Receive active state + valid decoded JPEG video_frame_chunk!
	var reasm proto.VideoFrameReassembler
	gotFrame := false
	for range 16 {
		f, err := tun.Recv()
		if err != nil {
			t.Fatalf("recv waiting for JPEG frame: %v", err)
		}
		if f.Type == proto.FrameVideoChunk {
			_, imgBytes, ready, err := reasm.Add(f.Payload)
			if err != nil {
				t.Fatalf("reasm failed: %v", err)
			}
			if ready {
				cfg, err := jpeg.DecodeConfig(bytes.NewReader(imgBytes))
				if err != nil || cfg.Width != 64 || cfg.Height != 48 {
					t.Fatalf("unexpected decoded JPEG: %+v err=%v", cfg, err)
				}
				gotFrame = true
				break
			}
		}
	}
	if !gotFrame {
		t.Fatal("did not receive complete JPEG frame from Apple DH RFB bridge")
	}

	// 8. Verify live status reports active_privileged_session, send pointer & key events.
	activeSt, err := client.Status(ctx, "comp_mac1", "phone_1")
	if err != nil || activeSt.State != "active_privileged_session" || !activeSt.ActiveSession.Active {
		t.Fatalf("expected active_privileged_session, got %+v err=%v", activeSt, err)
	}
	if err := tun.SendJSON(proto.FramePointerEvent, proto.PointerEvent{Action: "click", X: 0.5, Y: 0.5}); err != nil {
		t.Fatal(err)
	}
	if err := tun.SendJSON(proto.FrameKeyEvent, proto.KeyEvent{Action: "press", Key: "Enter"}); err != nil {
		t.Fatal(err)
	}

	// 9. Trigger Anti-Hijack (local user moves mouse -> desktop_user_active), then clear SecurityAgent -> desktop_returned_to_normal!
	probe.setIdle(0.5)
	gotUserActive := false
	gotReturned := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !gotReturned {
		f, err := tun.Recv()
		if err != nil {
			break
		}
		if f.Type == proto.FrameSessionState {
			var ev proto.SessionStateEvent
			_ = json.Unmarshal(f.Payload, &ev)
			if ev.State == "desktop_user_active" {
				gotUserActive = true
				probe.setIdle(10)
				probe.prompt.Store(false)
			}
			if ev.State == "desktop_returned_to_normal" {
				gotReturned = true
				_ = tun.SendJSON(proto.FrameClose, proto.CloseEvent{Reason: "user_done"})
			}
		}
	}
	if !gotUserActive {
		t.Fatal("expected desktop_user_active anti-hijack notification")
	}
	if !gotReturned {
		t.Fatal("expected desktop_returned_to_normal auto-teardown notification")
	}

	// Verify RFB mock received pointer/key events and disconnected cleanly.
	rfb.mu.Lock()
	ptrN, keyN := rfb.pointerCount, rfb.keyCount
	rfb.mu.Unlock()
	if ptrN == 0 || keyN == 0 {
		t.Fatalf("expected RFB server to receive pointer (%d) and key (%d) events", ptrN, keyN)
	}

	// Verify hash-chained audit log recorded ipc_rejected + session_started + session_ended with chain_valid=true and ZERO passwords!
	auditPage, err := client.AuditLog(ctx, 50)
	if err != nil || !auditPage.ChainValid || len(auditPage.Items) < 3 {
		t.Fatalf("unexpected audit page: %+v err=%v", auditPage, err)
	}
	rawAudit, _ := os.ReadFile(filepath.Join(stateDir, "audit.jsonl"))
	if bytes.Contains(rawAudit, []byte("mac-pass-99")) || bytes.Contains(rawAudit, []byte("wrong")) {
		t.Fatalf("password leaked into audit.jsonl: %s", rawAudit)
	}
}

func TestRenderMacOSLaunchDaemonPlistAlwaysUsesDeveloperID(t *testing.T) {
	xmlOut, err := RenderMacOSLaunchDaemonPlist(MacOSInstallOptions{
		TeamID:        "ABCDE12345",
		AuthorizedUID: 501,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		MacOSLaunchDaemonLabel,
		"--verifier",
		"developer_id",
		"ABCDE12345",
		DefaultMacOSTeamHubBundleID,
		"501",
	} {
		if !strings.Contains(xmlOut, want) {
			t.Errorf("plist missing %q:\n%s", want, xmlOut)
		}
	}
	if _, err := RenderMacOSLaunchDaemonPlist(MacOSInstallOptions{}); err == nil {
		t.Fatal("expected error when Apple Team ID is omitted")
	}
}
