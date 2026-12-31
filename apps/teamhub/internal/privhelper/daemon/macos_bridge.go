package daemon

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/ipc"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/proto"
)

const (
	defaultMacOSRFBAddr        = "127.0.0.1:5900"
	rfbMaxAuthAttempts         = 3
	defaultReturnStableWindow  = 1500 * time.Millisecond
	defaultLocalBusyIdleWindow = 5 * time.Second
)

// MacOSHostProbe inspects live macOS Screen Sharing, lock-screen, SecurityAgent,
// and physical HID idle state. Abstracted for deterministic cross-platform tests.
type MacOSHostProbe interface {
	IsScreenSharingReachable(addr string) bool
	IsScreenLocked() bool
	HasProtectedSystemPrompt() bool
	LocalHIDIdleSeconds() float64
}

// MacOSScreenSharingBackend implements Phase B-2A: daily ScreenCaptureKit stays
// untouched, and 127.0.0.1:5900 RFB is dialed strictly on demand during lock
// screen or SecurityAgent prompts, then torn down 1.5s after they clear.
type MacOSScreenSharingBackend struct {
	RFBAddr            string
	AccountHint        string
	Probe              MacOSHostProbe
	MonitorInterval    time.Duration
	ReturnStableWindow time.Duration
	FrameInterval      time.Duration
	RequireRFBAuth     bool
}

// Mode returns the frozen wire mode identifier for macOS Phase B-2A.
func (b *MacOSScreenSharingBackend) Mode() string {
	return "macos_screensharing_bridge"
}

// Capabilities reports macOS Phase B-2A capabilities.
func (b *MacOSScreenSharingBackend) Capabilities() ipc.Capabilities {
	return ipc.Capabilities{
		ElevatedWindows:     false,
		UACSecureDesktop:    false,
		LockScreen:          true,
		SendSAS:             false,
		SecurityAgent:       true,
		ScreenSharingBridge: true,
	}
}

func (b *MacOSScreenSharingBackend) rfbAddr() string {
	if b.RFBAddr != "" {
		return b.RFBAddr
	}
	return defaultMacOSRFBAddr
}

// ProbeOSPermission verifies that macOS native Screen Sharing is enabled on 127.0.0.1:5900.
func (b *MacOSScreenSharingBackend) ProbeOSPermission() (bool, string, string) {
	if b.Probe == nil {
		return false, "enable_screen_sharing", "SCREEN_SHARING_OFF"
	}
	if !b.Probe.IsScreenSharingReachable(b.rfbAddr()) {
		return false, "enable_screen_sharing", "SCREEN_SHARING_OFF"
	}
	return true, "", ""
}

// StartSession prepares an on-demand RFB bridge session. It does not dial
// 127.0.0.1:5900 until Noise_IK succeeds and credentials arrive (or immediately
// when RequireRFBAuth is false in local test configurations).
func (b *MacOSScreenSharingBackend) StartSession(ctx context.Context, trigger string, sink SessionSink) (ActiveBackendSession, StartInfo, error) {
	if err := ValidateLoopbackRFBAddr(b.rfbAddr()); err != nil {
		return nil, StartInfo{}, err
	}
	desktopCtx := "security_agent"
	if trigger == "DESKTOP_LOCKED" || (b.Probe != nil && b.Probe.IsScreenLocked()) {
		desktopCtx = "lock_screen"
	}
	monInterval := b.MonitorInterval
	if monInterval <= 0 {
		monInterval = 300 * time.Millisecond
	}
	stableWindow := b.ReturnStableWindow
	if stableWindow <= 0 {
		stableWindow = defaultReturnStableWindow
	}
	frameInterval := b.FrameInterval
	if frameInterval <= 0 {
		frameInterval = 100 * time.Millisecond
	}

	sessCtx, cancel := context.WithCancel(ctx)
	s := &macOSRFBSession{
		backend:      b,
		ctx:          sessCtx,
		cancel:       cancel,
		sink:         sink,
		desktopCtx:   desktopCtx,
		monInterval:  monInterval,
		stableWindow: stableWindow,
		frameIntv:    frameInterval,
		maxAttempts:  rfbMaxAuthAttempts,
	}

	if b.RequireRFBAuth {
		_ = sink.SendRFBChallenge(proto.RFBAuthChallenge{
			AuthKind:    "macos_account_credentials",
			AccountHint: b.AccountHint,
			Attempt:     1,
			MaxAttempts: s.maxAttempts,
		})
	} else {
		if err := s.connectRFB(nil, nil); err != nil {
			cancel()
			return nil, StartInfo{}, err
		}
	}

	return s, StartInfo{
		DesktopContext: desktopCtx,
		RequiresRFB:    b.RequireRFBAuth,
		AccountHint:    b.AccountHint,
	}, nil
}

type macOSRFBSession struct {
	backend      *MacOSScreenSharingBackend
	ctx          context.Context
	cancel       context.CancelFunc
	sink         SessionSink
	desktopCtx   string
	monInterval  time.Duration
	stableWindow time.Duration
	frameIntv    time.Duration
	maxAttempts  int

	mu            sync.Mutex
	attempts      int
	rfb           *RFBClient
	closed        bool
	desktopPaused atomic.Bool
	wg            sync.WaitGroup
}

func (s *macOSRFBSession) HandleRFBAuth(username, password []byte) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("session closed")
	}
	if s.rfb != nil {
		s.mu.Unlock()
		return nil
	}
	s.attempts++
	attempt := s.attempts
	s.mu.Unlock()

	err := s.connectRFB(username, password)
	if err != nil {
		rem := max(s.maxAttempts-attempt, 0)
		_ = s.sink.SendSessionState(proto.SessionStateEvent{
			State:             "rfb_auth_failed",
			DesktopContext:    s.desktopCtx,
			Reason:            "invalid_credentials",
			AttemptsRemaining: &rem,
		})
		if rem > 0 {
			_ = s.sink.SendRFBChallenge(proto.RFBAuthChallenge{
				AuthKind:    "macos_account_credentials",
				AccountHint: s.backend.AccountHint,
				Attempt:     attempt + 1,
				MaxAttempts: s.maxAttempts,
			})
		} else {
			_ = s.Close("rfb_auth_limit")
		}
		return err
	}
	return nil
}

func (s *macOSRFBSession) connectRFB(username, password []byte) error {
	client, err := DialRFB(s.ctx, s.backend.rfbAddr(), username, password)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = client.Close()
		return errors.New("session closed")
	}
	s.rfb = client
	s.mu.Unlock()

	_ = s.sink.SendSessionState(proto.SessionStateEvent{
		State:          "active",
		DesktopContext: s.desktopCtx,
	})

	s.wg.Add(2)
	go s.framePump(client)
	go s.monitorDesktop(client)
	return nil
}

func (s *macOSRFBSession) framePump(client *RFBClient) {
	defer s.wg.Done()
	w, h := client.Dimensions()
	var frameID uint32
	first := true
	for {
		if s.ctx.Err() != nil {
			return
		}
		if err := client.RequestFramebufferUpdate(!first); err != nil {
			return
		}
		first = false
		jpegBytes, err := client.ReadNextFrameJPEG()
		if err != nil {
			if s.ctx.Err() == nil {
				_ = s.sink.SendSessionState(proto.SessionStateEvent{
					State:  "error",
					Reason: "rfb_disconnected",
				})
			}
			return
		}
		frameID++
		hdr := proto.VideoFrameChunkHeader{
			FrameID:   frameID,
			LogicalW:  uint16(min(w, 0xFFFF)),
			LogicalH:  uint16(min(h, 0xFFFF)),
			ScaleX100: 100,
			Codec:     proto.VideoCodecJPEG,
			Context:   proto.ParseDesktopContextCode(s.desktopCtx),
			Flags:     proto.VideoFlagCursorVisible,
		}
		if err := s.sink.SendVideoFrame(hdr, jpegBytes); err != nil {
			return
		}
		timer := time.NewTimer(s.frameIntv)
		select {
		case <-s.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// monitorDesktop enforces local physical HID Anti-Hijack and automatic
// on-demand teardown 1.5s after lock screen / SecurityAgent clears.
func (s *macOSRFBSession) monitorDesktop(client *RFBClient) {
	defer s.wg.Done()
	probe := s.backend.Probe
	if probe == nil {
		return
	}
	ticker := time.NewTicker(s.monInterval)
	defer ticker.Stop()

	var clearSince time.Time
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			// Anti-Hijack: physical local input pauses remote input until 5s idle.
			idleSec := probe.LocalHIDIdleSeconds()
			if idleSec >= 0 && idleSec < defaultLocalBusyIdleWindow.Seconds() {
				if !s.desktopPaused.Swap(true) {
					_ = s.sink.SendSessionState(proto.SessionStateEvent{
						State:          "desktop_user_active",
						DesktopContext: s.desktopCtx,
					})
				}
			} else if s.desktopPaused.Swap(false) {
				_ = s.sink.SendSessionState(proto.SessionStateEvent{
					State:          "active",
					DesktopContext: s.desktopCtx,
				})
			}

			// Auto-disconnect 1.5s after lock screen AND SecurityAgent are both gone.
			stillProtected := probe.IsScreenLocked() || probe.HasProtectedSystemPrompt()
			if stillProtected {
				clearSince = time.Time{}
				continue
			}
			now := time.Now()
			if clearSince.IsZero() {
				clearSince = now
				continue
			}
			if now.Sub(clearSince) >= s.stableWindow {
				_ = s.sink.SendSessionState(proto.SessionStateEvent{
					State:          "desktop_returned_to_normal",
					DesktopContext: "default",
				})
				_ = client.Close()
				s.cancel()
				return
			}
		}
	}
}

func (s *macOSRFBSession) HandlePointer(ev proto.PointerEvent) error {
	if s.desktopPaused.Load() {
		return nil
	}
	s.mu.Lock()
	client := s.rfb
	s.mu.Unlock()
	if client == nil {
		return nil
	}
	return client.SendPointer(ev)
}

func (s *macOSRFBSession) HandleKey(ev proto.KeyEvent) error {
	if s.desktopPaused.Load() {
		return nil
	}
	s.mu.Lock()
	client := s.rfb
	s.mu.Unlock()
	if client == nil {
		return nil
	}
	return client.SendKey(ev)
}

func (s *macOSRFBSession) HandleText(ev proto.TextInput) error {
	if s.desktopPaused.Load() {
		return nil
	}
	s.mu.Lock()
	client := s.rfb
	s.mu.Unlock()
	if client == nil {
		return nil
	}
	return client.SendText(ev)
}

func (s *macOSRFBSession) HandleSendSAS() error {
	return errors.New("send_sas is not supported on macOS")
}

func (s *macOSRFBSession) Close(_ string) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	client := s.rfb
	s.rfb = nil
	s.mu.Unlock()

	s.cancel()
	if client != nil {
		_ = client.Close()
	}
	s.wg.Wait()
	return nil
}
