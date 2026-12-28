package mobilegateway

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/curve25519"
)

type capturedLog struct {
	msg   string
	attrs map[string]string
}

type logRecorder struct {
	mu      sync.Mutex
	entries []capturedLog
	notify  chan struct{}
}

func newLogRecorder() *logRecorder {
	return &logRecorder{notify: make(chan struct{}, 1)}
}

func (r *logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (r *logRecorder) Handle(_ context.Context, rec slog.Record) error {
	attrs := map[string]string{}
	rec.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	r.mu.Lock()
	r.entries = append(r.entries, capturedLog{msg: rec.Message, attrs: attrs})
	r.mu.Unlock()
	select {
	case r.notify <- struct{}{}:
	default:
	}
	return nil
}

func (r *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *logRecorder) WithGroup(string) slog.Handler      { return r }

func (r *logRecorder) count(msg string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, entry := range r.entries {
		if entry.msg == msg {
			n++
		}
	}
	return n
}

func (r *logRecorder) nth(msg string, want int) (capturedLog, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, entry := range r.entries {
		if entry.msg == msg {
			n++
			if n == want {
				return entry, true
			}
		}
	}
	return capturedLog{}, false
}

func (r *logRecorder) waitForCount(t *testing.T, timeout time.Duration, msg string, want int) capturedLog {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		if entry, ok := r.nth(msg, want); ok {
			return entry
		}
		select {
		case <-r.notify:
		case <-deadline.C:
			t.Fatalf("timed out waiting for %d occurrences of log %q (got %d)", want, msg, r.count(msg))
		}
	}
}

func newRelayTestGateway(t *testing.T) *Gateway {
	t.Helper()
	gw, _ := newRelayTestGatewayWithLogs(t)
	return gw
}

func newRelayTestGatewayWithLogs(t *testing.T) (*Gateway, *logRecorder) {
	t.Helper()
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	key, err := NewStaticKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	rec := newLogRecorder()
	return New(
		Config{Key: key, ComputerName: "Test"},
		http.NotFoundHandler(),
		nil,
		slog.New(rec),
	), rec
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

func TestRelayLinkNudgeInterruptsBackoff(t *testing.T) {
	t.Parallel()

	var dials atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := dials.Add(1)
		if n == 1 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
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

	gw, rec := newRelayTestGatewayWithLogs(t)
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

	// Wait until runRelayLink has logged disconnect (after drainSignal and
	// before sleeping on the 8-10s backoff) so the buffered nudge cannot race.
	rec.waitForCount(t, 3*time.Second, "mobile.relay_disconnected", 1)
	started := time.Now()
	gw.NudgeRelays("network_change")

	waitForCondition(t, 2*time.Second, "reconnected after nudge", func() bool {
		return gw.RelayConnected(wsBase)
	})
	if elapsed := time.Since(started); elapsed >= 2*time.Second {
		t.Fatalf("nudge reconnect took %v, want < 2s", elapsed)
	}
}

func TestRelayLinkBudgetPacedWakeAfterClockJump(t *testing.T) {
	t.Parallel()

	var dials atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(dials.Add(1))
		if n <= defaultRelayMaxDialsPerWindow {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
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
	var readyOnce sync.Once
	monitorReady := make(chan struct{})

	gw, rec := newRelayTestGatewayWithLogs(t)
	gw.relayBackoffBase = time.Millisecond
	gw.relayBackoffCap = time.Millisecond
	gw.relayMonitorInterval = 20 * time.Millisecond
	gw.relayWakeThreshold = 3 * time.Second
	gw.clock = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return fakeNow
	}
	gw.netSnapshot = func() (string, error) {
		readyOnce.Do(func() { close(monitorReady) })
		return "en0=192.168.1.5", nil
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
	case <-monitorReady:
	case <-time.After(3 * time.Second):
		t.Fatal("monitorRelays did not capture initial snapshot")
	}

	// Exhaust the sliding 60-second dial cap (9 dials).
	rec.waitForCount(t, 5*time.Second, "mobile.relay_disconnected", defaultRelayMaxDialsPerWindow)

	// Interrupt the post-disconnect backoff sleep so runRelayLink enters the
	// top-of-loop budget-paced wait (mobile.relay_dial_paced).
	gw.NudgeRelays("network_change")
	rec.waitForCount(t, 2*time.Second, "mobile.relay_dial_paced", 1)

	if got := int(dials.Load()); got != defaultRelayMaxDialsPerWindow {
		t.Fatalf("dials = %d while budget exhausted, want %d", got, defaultRelayMaxDialsPerWindow)
	}

	// Spurious nudges before the 60s window ages out must be consumed without
	// exceeding the dial cap or repeating the paced warning log. Draining two
	// sequential nudges guarantees at least one full budget-loop iteration ran
	// before we assert dial and log counts.
	for range 2 {
		gw.NudgeRelays("network_change")
		waitForCondition(t, 2*time.Second, "spurious nudge consumed in budget loop", func() bool {
			gw.mu.Lock()
			link := gw.links[wsBase]
			gw.mu.Unlock()
			return link != nil && len(link.nudge) == 0
		})
	}
	if got := int(dials.Load()); got != defaultRelayMaxDialsPerWindow {
		t.Fatalf("spurious nudge bypassed dial budget: dials = %d, want %d", got, defaultRelayMaxDialsPerWindow)
	}
	if got := rec.count("mobile.relay_dial_paced"); got != 1 {
		t.Fatalf("mobile.relay_dial_paced logged %d times in one paced window, want 1", got)
	}

	// Simulate macOS/Linux sleep/wake (+65s wall-clock jump while monotonic
	// timer still has ~59s remaining). monitorRelays should nudge and break the
	// budget wait immediately.
	wakeAt := time.Now()
	clockMu.Lock()
	fakeNow = fakeNow.Add(65 * time.Second)
	clockMu.Unlock()

	waitForCondition(t, 2*time.Second, "reconnected immediately after wake jump in budget wait", func() bool {
		return gw.RelayConnected(wsBase) && int(dials.Load()) == defaultRelayMaxDialsPerWindow+1
	})
	if elapsed := time.Since(wakeAt); elapsed >= 2*time.Second {
		t.Fatalf("budget-paced wake reconnect took %v, want < 2s", elapsed)
	}
}

// TestRelayLinkResetsBackoffAfterOneMinuteConnection verifies that a link open
// for >1 minute resets exponential backoff on disconnect (monotonic-vs-wall
// sleep skew in elapsedSince is directly unit-tested via elapsedSinceDeltas).
func TestRelayLinkResetsBackoffAfterOneMinuteConnection(t *testing.T) {
	t.Parallel()

	var dials atomic.Int32
	dropConn3 := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := dials.Add(1)
		if n <= 2 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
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
		if n == 3 {
			<-dropConn3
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

	gw, rec := newRelayTestGatewayWithLogs(t)
	gw.relayBackoffBase = 100 * time.Millisecond
	gw.relayBackoffCap = 10 * time.Second
	gw.relayMonitorInterval = time.Hour
	gw.clock = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return fakeNow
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

	// After 2 failed dials (attempt == 2), dial 3 connects. Without backoff
	// reset, attempt 2 would yield retry_in in [320ms, 400ms].
	waitForCondition(t, 3*time.Second, "third dial connected", func() bool {
		return gw.RelayConnected(wsBase) && dials.Load() == 3
	})

	// Advance fake clock past 1 minute while real elapsed time is milliseconds,
	// then drop dial 3 cleanly (no wake probe).
	clockMu.Lock()
	fakeNow = fakeNow.Add(2 * time.Minute)
	clockMu.Unlock()
	close(dropConn3)

	entry := rec.waitForCount(t, 3*time.Second, "mobile.relay_disconnected", 3)
	retryIn, err := time.ParseDuration(entry.attrs["retry_in"])
	if err != nil {
		t.Fatalf("parse retry_in %q: %v", entry.attrs["retry_in"], err)
	}
	if retryIn > gw.relayBackoffBase {
		t.Fatalf("retry_in = %v after >1m clock jump, want <= base backoff %v", retryIn, gw.relayBackoffBase)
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
	gw.relayControlProbeTimeout = 250 * time.Millisecond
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
	pingTokens := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dials.Add(1)
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetPingHandler(func(data string) error {
			select {
			case pingTokens <- data:
			default:
			}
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
	gw.relayControlProbeTimeout = 300 * time.Millisecond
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
	select {
	case tok := <-pingTokens:
		if tok != "p1" {
			t.Fatalf("first probe token = %q, want %q", tok, "p1")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first probe ping")
	}

	// Wait past probeTimeout so an un-restored probe deadline would have expired
	// the read loop, then trigger a second probe and assert the same connection
	// still answers.
	time.Sleep(400 * time.Millisecond)
	gw.NudgeRelays("network_change")
	select {
	case tok := <-pingTokens:
		if tok != "p2" {
			t.Fatalf("second probe token = %q, want %q", tok, "p2")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second probe ping on preserved link")
	}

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
	gw.relayControlProbeTimeout = 250 * time.Millisecond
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

func TestRelayControlSpareHeldResetsWhenDataSlotsFull(t *testing.T) {
	t.Parallel()

	var openDataConns atomic.Int32
	var releaseOnce sync.Once
	releaseOpens := make(chan struct{})
	closeOpens := func() { releaseOnce.Do(func() { close(releaseOpens) }) }
	defer closeOpens()

	spareDialed := make(chan string, 4)
	controlReady := make(chan *websocket.Conn, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		if r.URL.Path == "/v1/host" {
			if err := serveRelayHostHandshake(t, conn); err != nil {
				return
			}
			controlReady <- conn
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}

		if strings.HasPrefix(r.URL.Path, "/v1/host/data/spare-") {
			select {
			case spareDialed <- strings.TrimPrefix(r.URL.Path, "/v1/host/data/"):
			default:
			}
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}
		if strings.HasPrefix(r.URL.Path, "/v1/host/data/open-") {
			openDataConns.Add(1)
			<-releaseOpens
			return
		}
	}))
	defer srv.Close()
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")

	gw, rec := newRelayTestGatewayWithLogs(t)
	gw.relayMonitorInterval = time.Hour
	gw.SetRelays([]Relay{{ID: "r1", URL: wsBase, Label: "Test"}})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		gw.Run(ctx)
	}()
	defer func() {
		closeOpens()
		cancel()
		<-done
	}()

	var ctrl *websocket.Conn
	select {
	case ctrl = <-controlReady:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for control handshake")
	}

	// Fill all maxRelayDataSockets slots with active open sockets.
	for i := range maxRelayDataSockets {
		if err := ctrl.WriteJSON(relayMessage{
			Type:   "open",
			Conn:   "open-" + strconv.Itoa(i),
			Ticket: "t",
		}); err != nil {
			t.Fatalf("send open %d: %v", i, err)
		}
	}
	waitForCondition(t, 3*time.Second, "all data slots occupied", func() bool {
		return int(openDataConns.Load()) == maxRelayDataSockets
	})

	// Offer a spare while all 32 slots are busy: withSlot must refuse and reset
	// spareHeld instead of stranding it true for the rest of the connection.
	if err := ctrl.WriteJSON(relayMessage{
		Type:   "spare",
		Conn:   "spare-refused",
		Ticket: "t",
	}); err != nil {
		t.Fatalf("send refused spare: %v", err)
	}
	rec.waitForCount(t, 2*time.Second, "mobile.relay_data_refused", 1)

	// Release all open sockets so slots free up, then offer another spare.
	closeOpens()
	waitForCondition(t, 3*time.Second, "a follow-up spare offer succeeds once slots free", func() bool {
		if err := ctrl.WriteJSON(relayMessage{
			Type:   "spare",
			Conn:   "spare-after-free",
			Ticket: "t",
		}); err != nil {
			return false
		}
		select {
		case id := <-spareDialed:
			return id == "spare-after-free"
		case <-time.After(50 * time.Millisecond):
			return false
		}
	})
}
