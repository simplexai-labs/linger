package mobilegateway

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/curve25519"
)

func TestDirectURLsFromAddrs(t *testing.T) {
	t.Parallel()

	toIPNet := func(cidr string) net.Addr {
		t.Helper()
		ip, network, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatalf("parse cidr %q: %v", cidr, err)
		}
		return &net.IPNet{IP: ip, Mask: network.Mask}
	}

	addrs := []net.Addr{
		toIPNet("127.0.0.1/8"),
		toIPNet("169.254.10.2/16"),
		toIPNet("100.63.255.255/32"),
		toIPNet("100.128.0.0/32"),
		toIPNet("100.88.12.34/32"),
		toIPNet("100.64.0.1/10"),
		toIPNet("100.127.255.254/10"),
		toIPNet("192.168.1.20/24"),
		toIPNet("10.0.0.5/8"),
		toIPNet("192.168.1.20/24"),
		toIPNet("8.8.8.8/32"),
		toIPNet("fd7a:115c:a1e0::1/128"),
		&net.TCPAddr{IP: net.ParseIP("192.168.1.99"), Port: 80},
	}

	got := directURLsFromAddrs(addrs, 39081)
	want := []string{
		"ws://192.168.1.20:39081",
		"ws://10.0.0.5:39081",
		"ws://100.88.12.34:39081",
		"ws://100.64.0.1:39081",
		"ws://100.127.255.254:39081",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("directURLsFromAddrs() = %v, want %v", got, want)
	}

	if empty := directURLsFromAddrs(nil, 39081); empty == nil || len(empty) != 0 {
		t.Fatalf("directURLsFromAddrs(nil) = %#v, want non-nil empty slice", empty)
	}
}

func TestClassifyDirectAddresses(t *testing.T) {
	t.Parallel()

	lan, tailscale := classifyDirectAddresses([]string{
		"ws://192.168.1.20:39081",
		"ws://10.0.0.5:39081",
		"ws://192.168.1.20:39082",
		"ws://100.88.12.34:39081",
		"ws://100.64.0.1:39081",
		"ws://100.127.255.254:39081",
		"ws://100.63.255.255:39081",
		"ws://100.128.0.0:39081",
		"ws://8.8.8.8:39081",
		"ws://[fd7a:115c:a1e0::1]:39081",
		"not a url",
	})

	wantLAN := []string{"192.168.1.20", "10.0.0.5"}
	wantTailscale := []string{"100.88.12.34", "100.64.0.1", "100.127.255.254"}
	if !slices.Equal(lan, wantLAN) {
		t.Fatalf("lan = %v, want %v", lan, wantLAN)
	}
	if !slices.Equal(tailscale, wantTailscale) {
		t.Fatalf("tailscale = %v, want %v", tailscale, wantTailscale)
	}

	emptyLAN, emptyTailscale := classifyDirectAddresses(nil)
	if emptyLAN == nil || len(emptyLAN) != 0 || emptyTailscale == nil || len(emptyTailscale) != 0 {
		t.Fatalf("classifyDirectAddresses(nil) = (%#v, %#v), want non-nil empty slices", emptyLAN, emptyTailscale)
	}
}

func TestCheckRelayDialAddressEnforcesPublicOnly(t *testing.T) {
	t.Parallel()

	for _, addr := range []string{
		"127.0.0.1:7787",
		"[::1]:7787",
		"10.0.0.8:7787",
		"192.168.1.20:7787",
		"100.64.0.1:7787",
		"[::ffff:100.101.2.3]:7787",
	} {
		if err := checkRelayDialAddress(addr, true); !errors.Is(err, errRelayAddress) {
			t.Errorf("checkRelayDialAddress(%q, true) = %v, want errRelayAddress", addr, err)
		}
		if err := checkRelayDialAddress(addr, false); err != nil {
			t.Errorf("checkRelayDialAddress(%q, false) = %v, want nil", addr, err)
		}
	}
	for _, addr := range []string{"169.254.169.254:80", "0.0.0.0:7787", "224.0.0.1:7787"} {
		if err := checkRelayDialAddress(addr, false); !errors.Is(err, errRelayAddress) {
			t.Errorf("checkRelayDialAddress(%q, false) = %v, want errRelayAddress", addr, err)
		}
		if err := checkRelayDialAddress(addr, true); !errors.Is(err, errRelayAddress) {
			t.Errorf("checkRelayDialAddress(%q, true) = %v, want errRelayAddress", addr, err)
		}
	}
	if err := checkRelayDialAddress("120.26.232.218:7787", true); err != nil {
		t.Errorf("public address rejected: %v", err)
	}
}

func TestGatewaySetRelaysConcurrentWithShutdown(t *testing.T) {
	t.Parallel()

	key, err := NewStaticKey(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	gw := New(Config{Key: key, ComputerName: "Test"}, http.NotFoundHandler(), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())

	var runDone sync.WaitGroup
	runDone.Add(1)
	go func() {
		defer runDone.Done()
		gw.Run(ctx)
	}()

	stopWriters := make(chan struct{})
	var writers sync.WaitGroup
	writers.Add(1)
	go func() {
		defer writers.Done()
		for i := 0; ; i++ {
			select {
			case <-stopWriters:
				return
			default:
				if i%2 == 0 {
					gw.SetRelays([]Relay{{ID: "r1", URL: "ws://127.0.0.1:1", Label: "Closed"}})
				} else {
					gw.SetRelays(nil)
				}
			}
		}
	}()

	time.Sleep(15 * time.Millisecond)
	cancel()
	runDone.Wait()
	close(stopWriters)
	writers.Wait()
}

func TestRelayDialPacerEnforcesSlidingMinuteCap(t *testing.T) {
	t.Parallel()

	t.Run("zero ms failures and nudge storms never exceed sliding 60s budget or Relay 10/min bucket", func(t *testing.T) {
		pacer := newRelayDialPacer(
			defaultRelayMaxDialsPerWindow,
			defaultRelayDialWindow,
			defaultRelayBackoffBase,
			defaultRelayBackoffCap,
			func(time.Duration) time.Duration { return 0 }, // worst-case minimum jitter
		)
		start := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
		now := start
		end := start.Add(10 * time.Minute)

		// Replica of Relay's token bucket (HostDialsPerMinute = 10).
		const relayPerMinute = 10.0
		tokens := relayPerMinute
		lastBucketUpdate := start

		var dials []time.Time
		for now.Before(end) {
			if wait := pacer.waitForBudget(now); wait > 0 {
				now = now.Add(wait)
				continue
			}
			// Consume from Relay's exact token bucket formula.
			tokens = min(relayPerMinute, tokens+now.Sub(lastBucketUpdate).Minutes()*relayPerMinute)
			lastBucketUpdate = now
			if tokens < 1 {
				t.Fatalf("Relay 10/min token bucket exhausted at %v after %d dials (tokens=%.4f)", now.Sub(start), len(dials), tokens)
			}
			tokens--

			pacer.recordDial(now)
			dials = append(dials, now)

			// Simulate an instant 0ms dial failure followed by an aggressive nudge
			// 200ms into backoff.
			wait := pacer.nextBackoff()
			if budgetWait := pacer.waitForBudget(now); budgetWait > wait {
				wait = budgetWait
			}
			if wait > 200*time.Millisecond {
				now = now.Add(200 * time.Millisecond)
				pacer.resetBackoff()
			} else {
				now = now.Add(wait)
			}
		}

		if len(dials) < 80 {
			t.Fatalf("expected continuous dialing across 10 minutes, got only %d dials", len(dials))
		}
		// Verify EVERY sliding 60-second window (including starting from dial 0).
		left := 0
		for right, ts := range dials {
			for ts.Sub(dials[left]) >= time.Minute {
				left++
			}
			count := right - left + 1
			if count > defaultRelayMaxDialsPerWindow {
				t.Fatalf("sliding 60s window [%v, %v] had %d dials, want <= %d",
					dials[left].Sub(start), ts.Sub(start), count, defaultRelayMaxDialsPerWindow)
			}
		}
	})

	t.Run("steady offline backoff leaves instant budget for wake nudge", func(t *testing.T) {
		pacer := newRelayDialPacer(
			defaultRelayMaxDialsPerWindow,
			defaultRelayDialWindow,
			defaultRelayBackoffBase,
			defaultRelayBackoffCap,
			func(time.Duration) time.Duration { return 0 },
		)
		now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
		end := now.Add(3 * time.Minute)
		for now.Before(end) {
			if wait := pacer.waitForBudget(now); wait > 0 {
				now = now.Add(wait)
				continue
			}
			pacer.recordDial(now)
			wait := pacer.nextBackoff()
			if budgetWait := pacer.waitForBudget(now); budgetWait > wait {
				wait = budgetWait
			}
			now = now.Add(wait)
		}
		if wait := pacer.waitForBudget(now); wait != 0 {
			t.Fatalf("expected 0ms budget wait after steady offline backoff, got %v", wait)
		}
	})

	t.Run("rate limit penalty advances backoff to steady cap", func(t *testing.T) {
		pacer := newRelayDialPacer(
			defaultRelayMaxDialsPerWindow,
			defaultRelayDialWindow,
			defaultRelayBackoffBase,
			defaultRelayBackoffCap,
			func(time.Duration) time.Duration { return 0 },
		)
		pacer.penalizeRateLimit()
		got := pacer.nextBackoff()
		minSteady := defaultRelayBackoffCap * 4 / 5
		if got < minSteady || got > defaultRelayBackoffCap {
			t.Fatalf("rate-limited backoff = %v, want in [%v, %v]", got, minSteady, defaultRelayBackoffCap)
		}
	})

	t.Run("elapsedSince ages out pre-sleep dials on wall jump and ignores backward NTP", func(t *testing.T) {
		earlier := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
		if got := elapsedSince(earlier, earlier.Add(90*time.Second)); got != 90*time.Second {
			t.Fatalf("forward wall elapsed = %v, want 90s", got)
		}
		if got := elapsedSince(earlier, earlier.Add(-30*time.Second)); got >= 0 {
			t.Fatalf("backward step should not report positive elapsed, got %v", got)
		}
	})
}

func newRelayTestGateway(t *testing.T) *Gateway {
	t.Helper()
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	key, err := NewStaticKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	return New(
		Config{Key: key, ComputerName: "Test"},
		http.NotFoundHandler(),
		nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
}

func serveRelayHostHandshake(t *testing.T, conn *websocket.Conn) error {
	t.Helper()
	relayPrivate := make([]byte, curve25519.ScalarSize)
	if _, err := rand.Read(relayPrivate); err != nil {
		return err
	}
	relayPublic, err := curve25519.X25519(relayPrivate, curve25519.Basepoint)
	if err != nil {
		return err
	}
	nonce := make([]byte, 24)
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	if err := conn.WriteJSON(relayMessage{
		Type:     "challenge",
		RelayKey: base64.RawURLEncoding.EncodeToString(relayPublic),
		Nonce:    base64.RawURLEncoding.EncodeToString(nonce),
	}); err != nil {
		return err
	}
	var hello relayMessage
	if err := conn.ReadJSON(&hello); err != nil {
		return err
	}
	if hello.Type != "hello" {
		return errors.New("expected hello")
	}
	return conn.WriteJSON(relayMessage{Type: "ready"})
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestRelayLinkNudgeInterruptsBackoff(t *testing.T) {
	t.Parallel()

	var dials atomic.Int32
	firstFailed := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := dials.Add(1)
		if n == 1 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			close(firstFailed)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if err := serveRelayHostHandshake(t, conn); err != nil {
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")

	gw := newRelayTestGateway(t)
	gw.relayBackoffBase = 10 * time.Second
	gw.relayBackoffCap = 10 * time.Second
	gw.relayMonitorInterval = time.Hour
	gw.SetRelays([]Relay{{ID: "r1", URL: wsBase, Label: "Test"}})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		gw.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	select {
	case <-firstFailed:
	case <-time.After(3 * time.Second):
		t.Fatal("first dial did not happen")
	}
	// Let runRelayLink enter its 8-10s backoff sleep.
	time.Sleep(50 * time.Millisecond)
	started := time.Now()
	gw.NudgeRelays("network_change")

	waitForCondition(t, 2*time.Second, "reconnected after nudge", func() bool {
		return gw.RelayConnected(wsBase)
	})
	if elapsed := time.Since(started); elapsed >= 2*time.Second {
		t.Fatalf("nudge reconnect took %v, want < 2s", elapsed)
	}
}

func TestRelayControlProbeClosesHalfOpenAndRedialsImmediately(t *testing.T) {
	t.Parallel()

	var dials atomic.Int32
	conn1Hold := make(chan struct{})
	defer close(conn1Hold)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := dials.Add(1)
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if err := serveRelayHostHandshake(t, conn); err != nil {
			return
		}
		if n == 1 {
			// Stop reading without closing: simulates a half-open socket that
			// never answers WebSocket Pings.
			<-conn1Hold
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")

	gw := newRelayTestGateway(t)
	gw.relayControlReadTimeout = 10 * time.Second
	gw.relayControlPingInterval = 10 * time.Second
	gw.relayControlProbeTimeout = 150 * time.Millisecond
	gw.relayBackoffBase = 5 * time.Second
	gw.relayBackoffCap = 5 * time.Second
	gw.relayMonitorInterval = time.Hour
	gw.SetRelays([]Relay{{ID: "r1", URL: wsBase, Label: "Test"}})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		gw.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	waitForCondition(t, 3*time.Second, "initial relay connected", func() bool {
		return gw.RelayConnected(wsBase) && dials.Load() == 1
	})

	started := time.Now()
	gw.NudgeRelays("wake")

	waitForCondition(t, 2*time.Second, "half-open replaced by second dial", func() bool {
		return dials.Load() >= 2 && gw.RelayConnected(wsBase)
	})
	if elapsed := time.Since(started); elapsed >= 2*time.Second {
		t.Fatalf("half-open probe + immediate redial took %v, want < 2s", elapsed)
	}
}

func TestRelayControlProbePreservesLiveLink(t *testing.T) {
	t.Parallel()

	var dials atomic.Int32
	var pings atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dials.Add(1)
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetPingHandler(func(data string) error {
			pings.Add(1)
			return conn.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(time.Second))
		})
		if err := serveRelayHostHandshake(t, conn); err != nil {
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")

	gw := newRelayTestGateway(t)
	gw.relayControlReadTimeout = 5 * time.Second
	gw.relayControlPingInterval = 10 * time.Second
	gw.relayControlProbeTimeout = 150 * time.Millisecond
	gw.relayMonitorInterval = time.Hour
	gw.SetRelays([]Relay{{ID: "r1", URL: wsBase, Label: "Test"}})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		gw.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	waitForCondition(t, 3*time.Second, "relay connected", func() bool {
		return gw.RelayConnected(wsBase)
	})

	gw.NudgeRelays("network_change")
	waitForCondition(t, 2*time.Second, "probe ping received", func() bool {
		return pings.Load() >= 1
	})
	time.Sleep(300 * time.Millisecond)

	if got := dials.Load(); got != 1 {
		t.Fatalf("live link reconnected on nudge: dials = %d, want 1", got)
	}
	if !gw.RelayConnected(wsBase) {
		t.Fatal("live link dropped after successful probe")
	}
}

func TestRelayControlProbeIgnoresStalePongToken(t *testing.T) {
	t.Parallel()

	var dials atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := dials.Add(1)
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if n == 1 {
			// Answer with a mismatched Pong payload instead of echoing the probe token.
			conn.SetPingHandler(func(string) error {
				return conn.WriteControl(websocket.PongMessage, []byte("ka"), time.Now().Add(time.Second))
			})
		}
		if err := serveRelayHostHandshake(t, conn); err != nil {
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")

	gw := newRelayTestGateway(t)
	gw.relayControlReadTimeout = 10 * time.Second
	gw.relayControlPingInterval = 10 * time.Second
	gw.relayControlProbeTimeout = 150 * time.Millisecond
	gw.relayMonitorInterval = time.Hour
	gw.SetRelays([]Relay{{ID: "r1", URL: wsBase, Label: "Test"}})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		gw.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	waitForCondition(t, 3*time.Second, "initial relay connected", func() bool {
		return gw.RelayConnected(wsBase) && dials.Load() == 1
	})

	gw.NudgeRelays("wake")
	waitForCondition(t, 2*time.Second, "redial after stale pong token rejected", func() bool {
		return dials.Load() >= 2 && gw.RelayConnected(wsBase)
	})
}

func TestRelaySpareReadIdleTimeoutAndPingRefresh(t *testing.T) {
	t.Parallel()

	t.Run("pings refresh idle deadline until server stops pinging", func(t *testing.T) {
		serverReady := make(chan *websocket.Conn, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			serverReady <- conn
		}))
		defer srv.Close()

		clientConn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		wire := newWSWire(clientConn)
		defer wire.Close(closeNormal, "")

		serverConn := <-serverReady
		defer serverConn.Close()

		readErr := make(chan error, 1)
		go func() {
			_, err := wire.ReadIdle(context.Background(), 140*time.Millisecond)
			readErr <- err
		}()

		// Send 3 pings spaced 60ms apart (total 180ms > 140ms idle timeout).
		for range 3 {
			time.Sleep(60 * time.Millisecond)
			if err := serverConn.WriteControl(websocket.PingMessage, []byte("keep"), time.Now().Add(time.Second)); err != nil {
				t.Fatalf("write ping: %v", err)
			}
		}
		select {
		case err := <-readErr:
			t.Fatalf("ReadIdle returned early despite pings: %v", err)
		default:
		}

		// Stop pinging: ReadIdle must time out instead of hanging forever.
		select {
		case err := <-readErr:
			if err == nil {
				t.Fatal("expected idle timeout error, got nil")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("ReadIdle hung after pings stopped")
		}
	})

	t.Run("returns first binary message cleanly", func(t *testing.T) {
		serverReady := make(chan *websocket.Conn, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			serverReady <- conn
		}))
		defer srv.Close()

		clientConn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		wire := newWSWire(clientConn)
		defer wire.Close(closeNormal, "")

		serverConn := <-serverReady
		defer serverConn.Close()

		go func() {
			_ = serverConn.WriteControl(websocket.PingMessage, []byte("p"), time.Now().Add(time.Second))
			time.Sleep(20 * time.Millisecond)
			_ = serverConn.WriteMessage(websocket.BinaryMessage, []byte("noise-msg-1"))
		}()

		got, err := wire.ReadIdle(context.Background(), 500*time.Millisecond)
		if err != nil {
			t.Fatalf("ReadIdle: %v", err)
		}
		if string(got) != "noise-msg-1" {
			t.Fatalf("got %q, want %q", string(got), "noise-msg-1")
		}
	})
}

func TestDetectWakeJump(t *testing.T) {
	t.Parallel()

	threshold := 3 * time.Second
	if detectWakeJumpDeltas(time.Second, time.Second, threshold) {
		t.Fatal("normal 1s tick triggered wake")
	}
	// Monotonic froze during sleep while wall clock advanced (macOS/Linux).
	if !detectWakeJumpDeltas(time.Second, 30*time.Second, threshold) {
		t.Fatal("monotonic-frozen sleep jump failed to trigger wake")
	}
	// Monotonic and wall clock both jumped (Windows suspend / timer pause).
	if !detectWakeJumpDeltas(10*time.Second, 10*time.Second, threshold) {
		t.Fatal("monotonic jump failed to trigger wake")
	}
	// Backward NTP adjustment must not trigger wake.
	if detectWakeJumpDeltas(time.Second, -30*time.Second, threshold) {
		t.Fatal("backward wall-clock step triggered wake")
	}
	// Verify time.Time wrapper as well.
	base := time.Now()
	if detectWakeJump(base, base.Add(time.Second), threshold) {
		t.Fatal("normal time.Time tick triggered wake")
	}
	if !detectWakeJump(base, base.Add(10*time.Second), threshold) {
		t.Fatal("10s time.Time jump failed to trigger wake")
	}
}

func TestMonitorRelaysDetectsNetworkChangeAndWakesBackoff(t *testing.T) {
	t.Parallel()

	var dials atomic.Int32
	firstFailed := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if dials.Add(1) == 1 {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			close(firstFailed)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if err := serveRelayHostHandshake(t, conn); err != nil {
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")

	var netMu sync.Mutex
	currentNet := "en0=192.168.1.5"

	gw := newRelayTestGateway(t)
	gw.relayBackoffBase = 10 * time.Second
	gw.relayBackoffCap = 10 * time.Second
	gw.relayMonitorInterval = 20 * time.Millisecond
	gw.netSnapshot = func() (string, error) {
		netMu.Lock()
		defer netMu.Unlock()
		return currentNet, nil
	}
	gw.SetRelays([]Relay{{ID: "r1", URL: wsBase, Label: "Test"}})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		gw.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	select {
	case <-firstFailed:
	case <-time.After(3 * time.Second):
		t.Fatal("first dial did not happen")
	}
	time.Sleep(50 * time.Millisecond)

	// Switch interface IP: monitorRelays should detect it within ~40ms and wake backoff.
	netMu.Lock()
	currentNet = "en0=172.20.10.2"
	netMu.Unlock()

	waitForCondition(t, 2*time.Second, "reconnected after network snapshot change", func() bool {
		return gw.RelayConnected(wsBase) && dials.Load() >= 2
	})
}

func TestMonitorRelaysDetectsWakeJumpAndWakesBackoff(t *testing.T) {
	t.Parallel()

	var dials atomic.Int32
	firstFailed := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if dials.Add(1) == 1 {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			close(firstFailed)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if err := serveRelayHostHandshake(t, conn); err != nil {
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")

	var clockMu sync.Mutex
	fakeNow := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

	gw := newRelayTestGateway(t)
	gw.relayBackoffBase = 10 * time.Second
	gw.relayBackoffCap = 10 * time.Second
	gw.relayMonitorInterval = 20 * time.Millisecond
	gw.relayWakeThreshold = 3 * time.Second
	gw.clock = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return fakeNow
	}
	gw.netSnapshot = func() (string, error) { return "en0=192.168.1.5", nil }
	gw.SetRelays([]Relay{{ID: "r1", URL: wsBase, Label: "Test"}})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		gw.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	select {
	case <-firstFailed:
	case <-time.After(3 * time.Second):
		t.Fatal("first dial did not happen")
	}
	time.Sleep(50 * time.Millisecond)

	// Simulate system wake (+30s jump) while interface snapshot stays unchanged.
	clockMu.Lock()
	fakeNow = fakeNow.Add(30 * time.Second)
	clockMu.Unlock()

	waitForCondition(t, 2*time.Second, "reconnected after wake jump", func() bool {
		return gw.RelayConnected(wsBase) && dials.Load() >= 2
	})
}

func TestConfigureTCPSendBuffer(t *testing.T) {
	t.Parallel()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	peer := <-accepted
	defer peer.Close()

	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		t.Fatalf("expected *net.TCPConn, got %T", conn)
	}
	if err := configureTCPSendBuffer(tcp); err != nil {
		t.Fatalf("configureTCPSendBuffer: %v", err)
	}
}
