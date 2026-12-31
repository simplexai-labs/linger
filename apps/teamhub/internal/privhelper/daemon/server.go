package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/ipc"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/proto"
)

const HelperVersion = "1.0.0"

// PeerIdentity describes an OS-verified local IPC caller.
type PeerIdentity struct {
	PID      int
	UID      int
	Path     string
	TeamID   string
	BundleID string
}

// PeerVerifier authenticates local IPC connections at the OS kernel boundary
// before any control or tunnel bytes are accepted.
type PeerVerifier interface {
	Mode() string
	Verify(conn net.Conn) (PeerIdentity, error)
}

// SessionSink delivers encrypted frames from a platform backend to the active
// paired phone over the nested Noise_IK tunnel.
type SessionSink interface {
	SendVideoFrame(hdr proto.VideoFrameChunkHeader, imageBytes []byte) error
	SendSessionState(ev proto.SessionStateEvent) error
	SendRFBChallenge(ch proto.RFBAuthChallenge) error
}

// StartInfo describes initial backend session parameters carried in Noise_IK Msg2.
type StartInfo struct {
	DesktopContext string
	RequiresRFB    bool
	AccountHint    string
}

// ActiveBackendSession handles decrypted remote input and lifecycle teardown
// for one authenticated privileged session.
type ActiveBackendSession interface {
	HandlePointer(ev proto.PointerEvent) error
	HandleKey(ev proto.KeyEvent) error
	HandleText(ev proto.TextInput) error
	HandleSendSAS() error
	// HandleRFBAuth consumes ephemeral credentials; caller immediately clears slices upon return.
	HandleRFBAuth(username, password []byte) error
	Close(reason string) error
}

// Backend abstracts OS-specific privileged capture/input (macOS Screen Sharing
// bridge or Windows LocalSystem Session-N worker).
type Backend interface {
	Mode() string
	Capabilities() ipc.Capabilities
	ProbeOSPermission() (ready bool, actionRequired string, detailCode string)
	StartSession(ctx context.Context, trigger string, sink SessionSink) (ActiveBackendSession, StartInfo, error)
}

// ServerOptions configures a privileged helper Server.
type ServerOptions struct {
	Store         *TrustStore
	Audit         *AuditLog
	Verifier      PeerVerifier
	Backend       Backend
	Logger        *slog.Logger
	Now           func() time.Time
	IdleTimeout   time.Duration
	HardCap       time.Duration
	HeartbeatTick time.Duration
	SilenceLimit  time.Duration
}

type liveSession struct {
	id             string
	phoneID        string
	phoneName      string
	desktopContext string
	startedAt      time.Time
	expiresAt      time.Time
	cancel         context.CancelFunc
	tunnel         *proto.Tunnel
	backend        ActiveBackendSession
	done           chan struct{}
}

// Server serves local IPC control RPCs and nested Noise_IK privileged tunnels.
type Server struct {
	store         *TrustStore
	audit         *AuditLog
	verifier      PeerVerifier
	backend       Backend
	logger        *slog.Logger
	now           func() time.Time
	idleTimeout   time.Duration
	hardCap       time.Duration
	heartbeatTick time.Duration
	silenceLimit  time.Duration

	mu     sync.Mutex
	active *liveSession
}

// NewServer constructs a privileged helper Server.
func NewServer(opts ServerOptions) (*Server, error) {
	if opts.Store == nil {
		return nil, errors.New("trust store is required")
	}
	if opts.Verifier == nil {
		return nil, errors.New("peer verifier is required")
	}
	if opts.Backend == nil {
		return nil, errors.New("platform backend is required")
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	idleTimeout := opts.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = time.Duration(proto.DefaultIdleTimeoutSec) * time.Second
	}
	hardCap := opts.HardCap
	if hardCap <= 0 {
		hardCap = time.Duration(proto.DefaultHardCapSec) * time.Second
	}
	hb := opts.HeartbeatTick
	if hb <= 0 {
		hb = proto.HeartbeatInterval
	}
	silence := opts.SilenceLimit
	if silence <= 0 {
		silence = proto.SilenceTimeout
	}
	return &Server{
		store:         opts.Store,
		audit:         opts.Audit,
		verifier:      opts.Verifier,
		backend:       opts.Backend,
		logger:        logger,
		now:           now,
		idleTimeout:   idleTimeout,
		hardCap:       hardCap,
		heartbeatTick: hb,
		silenceLimit:  silence,
	}, nil
}

// Serve accepts connections from ln until ctx is cancelled or ln closes.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	go func() {
		<-ctx.Done()
		s.KillActive("helper_shutdown", "server_stopping")
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go s.handleConn(ctx, conn)
	}
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()

	peer, err := s.verifier.Verify(conn)
	if err != nil {
		pid := peer.PID
		var pidPtr *int
		if pid > 0 {
			pidPtr = &pid
		}
		_ = s.audit.Record(ipc.AuditEntry{
			Event:      "ipc_rejected",
			Reason:     err.Error(),
			CallerPID:  pidPtr,
			CallerPath: peer.Path,
		})
		_ = writeControlResponse(conn, ipc.ControlResponse{
			OK:      false,
			Code:    "UNAUTHORIZED_CALLER",
			Message: "Caller failed kernel code-signature verification",
		})
		return
	}

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := readLineExact(conn, ipc.MaxControlLineBytes)
	if err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	var req ipc.ControlRequest
	if err := json.Unmarshal(line, &req); err != nil {
		_ = writeControlResponse(conn, ipc.ControlResponse{
			OK:      false,
			Code:    "INVALID_REQUEST",
			Message: "Malformed IPC control request",
		})
		return
	}

	switch req.Op {
	case "status":
		st := s.Status(req.ComputerID, req.PhoneID)
		_ = writeControlResponse(conn, ipc.ControlResponse{OK: true, Status: &st})
	case "revoke_phone":
		s.handleRevokePhone(conn, req)
	case "set_enabled":
		s.handleSetEnabled(conn, req)
	case "kill_session":
		s.handleKillSession(conn, req)
	case "audit_log":
		page, err := s.audit.ReadTail(req.Limit)
		if err != nil {
			_ = writeControlResponse(conn, ipc.ControlResponse{OK: false, Code: "AUDIT_UNAVAILABLE", Message: err.Error()})
			return
		}
		_ = writeControlResponse(conn, ipc.ControlResponse{OK: true, Audit: &page})
	case "tunnel":
		s.handleTunnel(ctx, conn, req, peer)
	default:
		// Note: authorize_phone is intentionally excluded from IPC and only
		// permitted via an elevated local OS administrator CLI ceremony.
		_ = writeControlResponse(conn, ipc.ControlResponse{
			OK:      false,
			Code:    "UNSUPPORTED_OP",
			Message: "Operation is not permitted over local IPC",
		})
	}
}

// Status computes the exact 8-state PrivilegedHelperStatus snapshot.
func (s *Server) Status(computerID, phoneID string) ipc.HelperStatus {
	cfg := s.store.Config()
	if computerID == "" {
		computerID = cfg.ComputerID
	}
	phones := s.store.AuthorizedPhones()
	currentPhoneAuthorized := s.store.IsPhoneIDAuthorized(phoneID)
	osReady, osAction, osDetail := s.backend.ProbeOSPermission()

	s.mu.Lock()
	active := s.active
	var activeSnapshot ipc.ActiveSession
	if active != nil {
		started := active.startedAt
		expires := active.expiresAt
		activeSnapshot = ipc.ActiveSession{
			Active:         true,
			SessionID:      active.id,
			PhoneID:        active.phoneID,
			PhoneName:      active.phoneName,
			DesktopContext: active.desktopContext,
			StartedAt:      &started,
			ExpiresAt:      &expires,
		}
	}
	s.mu.Unlock()

	var state string
	var actionRequired *string
	var detailCode string
	setAction := func(v string) {
		if v != "" {
			actionRequired = &v
		}
	}

	switch {
	case activeSnapshot.Active:
		state = "active_privileged_session"
	case !cfg.EnabledByUser:
		state = "installed_disabled"
		setAction("enable_toggle")
	case !osReady:
		state = "needs_os_permission"
		setAction(osAction)
		detailCode = osDetail
	case (phoneID != "" && !currentPhoneAuthorized) || len(phones) == 0:
		state = "needs_phone_auth"
		setAction("authorize_phone")
	default:
		state = "ready"
	}

	return ipc.HelperStatus{
		ComputerID:              computerID,
		Platform:                helperPlatform(),
		Mode:                    s.backend.Mode(),
		State:                   state,
		VerifierMode:            s.verifier.Mode(),
		HelperVersion:           HelperVersion,
		ProtocolVersion:         proto.ProtocolVersion,
		ProtocolCompatible:      true,
		EnabledByUser:           cfg.EnabledByUser,
		AuthorizedPhoneCount:    len(phones),
		CurrentPhoneAuthorized:  currentPhoneAuthorized,
		HelperStaticPubkeyB64:   s.store.PublicBase64(),
		HelperPubkeyFingerprint: s.store.Fingerprint(),
		Capabilities:            s.backend.Capabilities(),
		ActiveSession:           activeSnapshot,
		ActionRequired:          actionRequired,
		DetailCode:              detailCode,
		AuthorizedPhones:        phones,
	}
}

func (s *Server) handleRevokePhone(conn net.Conn, req ipc.ControlRequest) {
	phoneID := strings.TrimSpace(req.PhoneID)
	if phoneID == "" {
		_ = writeControlResponse(conn, ipc.ControlResponse{OK: false, Code: "INVALID_REQUEST", Message: "phone_id is required"})
		return
	}
	revoked, err := s.store.RevokePhone(phoneID)
	if err != nil {
		_ = writeControlResponse(conn, ipc.ControlResponse{OK: false, Code: "STORE_ERROR", Message: err.Error()})
		return
	}
	s.killIfMatchingPhone(phoneID, "phone_revoked")
	if revoked {
		_ = s.audit.Record(ipc.AuditEntry{
			Event:   "phone_revoked",
			PhoneID: phoneID,
		})
	}
	st := s.Status(req.ComputerID, phoneID)
	_ = writeControlResponse(conn, ipc.ControlResponse{OK: true, Status: &st})
}

func (s *Server) handleSetEnabled(conn net.Conn, req ipc.ControlRequest) {
	if req.Enabled == nil {
		_ = writeControlResponse(conn, ipc.ControlResponse{OK: false, Code: "INVALID_REQUEST", Message: "enabled is required"})
		return
	}
	if err := s.store.SetEnabled(*req.Enabled); err != nil {
		_ = writeControlResponse(conn, ipc.ControlResponse{OK: false, Code: "STORE_ERROR", Message: err.Error()})
		return
	}
	event := "helper_enabled"
	if !*req.Enabled {
		event = "helper_disabled"
		s.KillActive("local_user_killed", "helper_paused_by_owner")
	}
	_ = s.audit.Record(ipc.AuditEntry{Event: event})
	st := s.Status(req.ComputerID, "")
	_ = writeControlResponse(conn, ipc.ControlResponse{OK: true, Status: &st})
}

func (s *Server) handleKillSession(conn net.Conn, req ipc.ControlRequest) {
	s.mu.Lock()
	active := s.active
	matches := active != nil && (req.SessionID == "" || active.id == req.SessionID)
	s.mu.Unlock()
	if matches {
		s.KillActive("local_user_killed", "emergency_kill")
	}
	_ = writeControlResponse(conn, ipc.ControlResponse{OK: true})
}

// KillActive immediately notifies the phone (best-effort) and tears down the
// active privileged session and backend worker.
func (s *Server) KillActive(stateCode, reason string) {
	s.mu.Lock()
	active := s.active
	s.mu.Unlock()
	if active == nil {
		return
	}
	if active.tunnel != nil && stateCode != "" {
		_ = active.tunnel.SendJSON(proto.FrameSessionState, proto.SessionStateEvent{
			State:  stateCode,
			Reason: reason,
		})
		_ = active.tunnel.SendJSON(proto.FrameClose, proto.CloseEvent{Reason: stateCode})
	}
	active.cancel()
	<-active.done
}

func (s *Server) killIfMatchingPhone(phoneID, stateCode string) {
	s.mu.Lock()
	active := s.active
	matches := active != nil && active.phoneID == phoneID
	s.mu.Unlock()
	if matches {
		s.KillActive(stateCode, "phone_authorization_revoked")
	}
}

func (s *Server) handleTunnel(ctx context.Context, conn net.Conn, req ipc.ControlRequest, peer PeerIdentity) {
	cfg := s.store.Config()
	if !cfg.EnabledByUser {
		_ = writeControlResponse(conn, ipc.ControlResponse{
			OK:      false,
			Code:    "HELPER_DISABLED",
			Message: "Privileged remote helper is paused on this computer",
		})
		return
	}
	expectedComputerID := cfg.ComputerID
	if expectedComputerID == "" {
		expectedComputerID = req.ComputerID
	}
	if req.ComputerID == "" || req.RoomID == "" || req.ComputerID != expectedComputerID {
		_ = writeControlResponse(conn, ipc.ControlResponse{
			OK:      false,
			Code:    "COMPUTER_MISMATCH",
			Message: "Requested computer does not match this helper",
		})
		return
	}
	osReady, _, osDetail := s.backend.ProbeOSPermission()
	if !osReady {
		_ = writeControlResponse(conn, ipc.ControlResponse{
			OK:      false,
			Code:    "NEEDS_OS_PERMISSION",
			Message: osDetail,
		})
		return
	}

	s.mu.Lock()
	if s.active != nil {
		s.mu.Unlock()
		_ = writeControlResponse(conn, ipc.ControlResponse{
			OK:      false,
			Code:    "SESSION_BUSY",
			Message: "Another privileged session is already active",
		})
		return
	}
	sessCtx, sessCancel := context.WithCancel(ctx)
	sessID := newPrivilegedSessionID()
	now := s.now().UTC()
	sess := &liveSession{
		id:        sessID,
		startedAt: now,
		expiresAt: now.Add(s.hardCap),
		cancel:    sessCancel,
		done:      make(chan struct{}),
	}
	s.active = sess
	s.mu.Unlock()

	defer func() {
		sessCancel()
		s.mu.Lock()
		if s.active == sess {
			s.active = nil
		}
		s.mu.Unlock()
		close(sess.done)
	}()

	// Acknowledge tunnel open; from the next byte onward, conn carries raw
	// length-prefixed nested Noise_IK messages opaque to TeamHub.
	if err := writeControlResponse(conn, ipc.ControlResponse{OK: true}); err != nil {
		return
	}

	helperKey := s.store.StaticKey()
	defer helperKey.Zero()

	var (
		authedPhone StoredPhone
		startInfo   StartInfo
		backendSess ActiveBackendSession
		tun         *proto.Tunnel
		sink        = &tunnelSink{server: s, sess: sess}
	)

	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	tun, _, _, err := proto.HandshakeResponder(
		conn,
		helperKey,
		expectedComputerID,
		req.RoomID,
		s.now,
		func(peerStaticPub []byte, msg1 proto.HandshakeMsg1) (proto.HandshakeMsg2, error) {
			phone, ok := s.store.LookupAuthorizedPhone(peerStaticPub)
			if !ok {
				return proto.HandshakeMsg2{}, errors.New("phone static key not authorized")
			}
			if phone.PhoneID != msg1.PhoneID {
				return proto.HandshakeMsg2{}, errors.New("phone id mismatch")
			}
			if !s.store.Config().EnabledByUser {
				return proto.HandshakeMsg2{}, errors.New("helper disabled")
			}
			bs, info, startErr := s.backend.StartSession(sessCtx, req.Trigger, sink)
			if startErr != nil {
				return proto.HandshakeMsg2{}, startErr
			}
			authedPhone = phone
			startInfo = info
			backendSess = bs
			if info.AccountHint == "" {
				info.AccountHint = cfg.AccountHint
			}
			caps := s.backend.Capabilities()
			return proto.HandshakeMsg2{
				Version:        proto.ProtocolVersion,
				SessionID:      sessID,
				Mode:           s.backend.Mode(),
				DesktopContext: info.DesktopContext,
				IdleTimeoutSec: int(s.idleTimeout.Seconds()),
				HardCapSec:     int(s.hardCap.Seconds()),
				RequiresRFB:    info.RequiresRFB,
				AccountHint:    info.AccountHint,
				Capabilities: proto.Capabilities{
					ElevatedWindows:     caps.ElevatedWindows,
					UACSecureDesktop:    caps.UACSecureDesktop,
					LockScreen:          caps.LockScreen,
					SendSAS:             caps.SendSAS,
					SecurityAgent:       caps.SecurityAgent,
					ScreenSharingBridge: caps.ScreenSharingBridge,
				},
			}, nil
		},
	)
	_ = conn.SetDeadline(time.Time{})
	if err != nil {
		if backendSess != nil {
			_ = backendSess.Close("handshake_failed")
		}
		pid := peer.PID
		_ = s.audit.Record(ipc.AuditEntry{
			Event:      "tunnel_auth_failed",
			SessionID:  sessID,
			Reason:     err.Error(),
			CallerPID:  &pid,
			CallerPath: peer.Path,
		})
		return
	}

	s.mu.Lock()
	sess.phoneID = authedPhone.PhoneID
	sess.phoneName = authedPhone.PhoneName
	sess.desktopContext = startInfo.DesktopContext
	sess.tunnel = tun
	sess.backend = backendSess
	s.mu.Unlock()
	sink.bind(tun)

	defer func() {
		if backendSess != nil {
			_ = backendSess.Close("session_ended")
		}
		_ = s.audit.Record(ipc.AuditEntry{
			Event:          "session_ended",
			PhoneID:        authedPhone.PhoneID,
			PhoneName:      authedPhone.PhoneName,
			SessionID:      sessID,
			DesktopContext: sess.desktopContext,
		})
	}()

	_ = s.audit.Record(ipc.AuditEntry{
		Event:          "session_started",
		PhoneID:        authedPhone.PhoneID,
		PhoneName:      authedPhone.PhoneName,
		SessionID:      sessID,
		DesktopContext: startInfo.DesktopContext,
		Reason:         req.Trigger,
	})

	s.runActiveSession(sessCtx, conn, sess, tun, backendSess)
}

func (s *Server) runActiveSession(
	ctx context.Context,
	conn net.Conn,
	sess *liveSession,
	tun *proto.Tunnel,
	backend ActiveBackendSession,
) {
	// Close conn immediately on context cancellation to unblock tun.Recv().
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopWatch:
		}
	}()

	idleTimer := time.NewTimer(s.idleTimeout)
	defer idleTimer.Stop()
	hardCapTimer := time.NewTimer(s.hardCap)
	defer hardCapTimer.Stop()
	heartbeatTicker := time.NewTicker(s.heartbeatTick)
	defer heartbeatTicker.Stop()
	silenceTimer := time.NewTimer(s.silenceLimit)
	defer silenceTimer.Stop()

	type recvMsg struct {
		frame proto.InnerFrame
		err   error
	}
	recvCh := make(chan recvMsg, 8)
	go func() {
		defer close(recvCh)
		for {
			f, err := tun.Recv()
			recvCh <- recvMsg{frame: f, err: err}
			if err != nil {
				return
			}
		}
	}()

	resetTimer := func(t *time.Timer, d time.Duration) {
		if !t.Stop() {
			select {
			case <-t.C:
			default:
			}
		}
		t.Reset(d)
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-hardCapTimer.C:
			_ = tun.SendJSON(proto.FrameSessionState, proto.SessionStateEvent{State: "hard_cap_timeout"})
			_ = tun.SendJSON(proto.FrameClose, proto.CloseEvent{Reason: "timeout"})
			return
		case <-idleTimer.C:
			_ = tun.SendJSON(proto.FrameSessionState, proto.SessionStateEvent{State: "idle_timeout"})
			_ = tun.SendJSON(proto.FrameClose, proto.CloseEvent{Reason: "timeout"})
			return
		case <-silenceTimer.C:
			_ = tun.SendJSON(proto.FrameClose, proto.CloseEvent{Reason: "timeout"})
			return
		case <-heartbeatTicker.C:
			if err := tun.SendJSON(proto.FrameHeartbeat, proto.HeartbeatEvent{TSMs: s.now().UnixMilli()}); err != nil {
				return
			}
		case msg, ok := <-recvCh:
			if !ok || msg.err != nil {
				if errors.Is(msg.err, proto.ErrSequenceViolation) {
					_ = s.audit.Record(ipc.AuditEntry{
						Event:     "protocol_violation",
						PhoneID:   sess.phoneID,
						SessionID: sess.id,
						Reason:    msg.err.Error(),
					})
				}
				return
			}
			resetTimer(silenceTimer, s.silenceLimit)
			if keepGoing := s.dispatchInnerFrame(sess, tun, backend, msg.frame, func() {
				resetTimer(idleTimer, s.idleTimeout)
			}); !keepGoing {
				return
			}
		}
	}
}

func (s *Server) dispatchInnerFrame(
	sess *liveSession,
	tun *proto.Tunnel,
	backend ActiveBackendSession,
	frame proto.InnerFrame,
	markActivity func(),
) bool {
	switch frame.Type {
	case proto.FramePointerEvent:
		markActivity()
		var ev proto.PointerEvent
		if err := json.Unmarshal(frame.Payload, &ev); err != nil || ev.Validate() != nil {
			return false
		}
		_ = backend.HandlePointer(ev)
		return true
	case proto.FrameKeyEvent:
		markActivity()
		var ev proto.KeyEvent
		if err := json.Unmarshal(frame.Payload, &ev); err != nil || ev.Validate() != nil {
			return false
		}
		_ = backend.HandleKey(ev)
		return true
	case proto.FrameTextInput:
		markActivity()
		defer clear(frame.Payload)
		var ev proto.TextInput
		if err := json.Unmarshal(frame.Payload, &ev); err != nil {
			return false
		}
		_ = backend.HandleText(ev)
		return true
	case proto.FrameSendSAS:
		markActivity()
		_ = s.audit.Record(ipc.AuditEntry{
			Event:     "send_sas",
			PhoneID:   sess.phoneID,
			PhoneName: sess.phoneName,
			SessionID: sess.id,
		})
		_ = backend.HandleSendSAS()
		return true
	case proto.FrameRFBAuthResponse:
		markActivity()
		defer clear(frame.Payload)
		u, p, err := proto.DecodeSecretRFBAuthResponse(frame.Payload)
		if err != nil {
			return false
		}
		defer clear(u)
		defer clear(p)
		_ = backend.HandleRFBAuth(u, p)
		return true
	case proto.FrameHeartbeat:
		return true
	case proto.FrameClose:
		return false
	default:
		return false
	}
}

type tunnelSink struct {
	server *Server
	sess   *liveSession

	mu         sync.Mutex
	tun        *proto.Tunnel
	pendingSt  []proto.SessionStateEvent
	pendingRFB []proto.RFBAuthChallenge
}

func (k *tunnelSink) bind(tun *proto.Tunnel) {
	k.mu.Lock()
	k.tun = tun
	st := k.pendingSt
	rfb := k.pendingRFB
	k.pendingSt = nil
	k.pendingRFB = nil
	k.mu.Unlock()
	for _, ch := range rfb {
		_ = tun.SendJSON(proto.FrameRFBAuthChallenge, ch)
	}
	for _, ev := range st {
		_ = tun.SendJSON(proto.FrameSessionState, ev)
	}
}

func (k *tunnelSink) SendVideoFrame(hdr proto.VideoFrameChunkHeader, imageBytes []byte) error {
	k.mu.Lock()
	tun := k.tun
	k.mu.Unlock()
	if tun == nil {
		return nil
	}
	chunks, err := proto.ChunkVideoFrame(hdr, imageBytes)
	if err != nil {
		return err
	}
	for _, ch := range chunks {
		if err := tun.Send(proto.FrameVideoChunk, ch); err != nil {
			return err
		}
	}
	return nil
}

func (k *tunnelSink) SendSessionState(ev proto.SessionStateEvent) error {
	if ev.DesktopContext != "" {
		k.server.mu.Lock()
		if k.sess != nil {
			k.sess.desktopContext = ev.DesktopContext
		}
		k.server.mu.Unlock()
	}
	k.mu.Lock()
	tun := k.tun
	if tun == nil {
		k.pendingSt = append(k.pendingSt, ev)
		k.mu.Unlock()
		return nil
	}
	k.mu.Unlock()
	return tun.SendJSON(proto.FrameSessionState, ev)
}

func (k *tunnelSink) SendRFBChallenge(ch proto.RFBAuthChallenge) error {
	k.mu.Lock()
	tun := k.tun
	if tun == nil {
		k.pendingRFB = append(k.pendingRFB, ch)
		k.mu.Unlock()
		return nil
	}
	k.mu.Unlock()
	return tun.SendJSON(proto.FrameRFBAuthChallenge, ch)
}

func writeControlResponse(w io.Writer, resp ipc.ControlResponse) error {
	raw, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = w.Write(raw)
	return err
}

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
	return nil, errors.New("ipc request line exceeds limit")
}

func newPrivilegedSessionID() string {
	var raw [12]byte
	_, _ = rand.Read(raw[:])
	return "privsess_" + hex.EncodeToString(raw[:])
}

func helperPlatform() string {
	switch runtime.GOOS {
	case "darwin":
		return "darwin"
	case "windows":
		return "windows"
	default:
		return "linux"
	}
}
