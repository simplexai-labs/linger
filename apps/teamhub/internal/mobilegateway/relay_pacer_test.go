package mobilegateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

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
		// Monotonic froze at 1s during macOS/Linux sleep while wall advanced 90s.
		if got := elapsedSinceDeltas(time.Second, 90*time.Second); got != 90*time.Second {
			t.Fatalf("monotonic-frozen sleep elapsed = %v, want 90s", got)
		}
		// Backward NTP step must keep the positive monotonic elapsed time.
		if got := elapsedSinceDeltas(5*time.Second, -30*time.Second); got != 5*time.Second {
			t.Fatalf("backward NTP step elapsed = %v, want 5s", got)
		}
		// Verify time.Time wrapper as well.
		earlier := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
		if got := elapsedSince(earlier, earlier.Add(90*time.Second)); got != 90*time.Second {
			t.Fatalf("forward wall elapsed = %v, want 90s", got)
		}
		if got := elapsedSince(earlier, earlier.Add(-30*time.Second)); got >= 0 {
			t.Fatalf("backward step should not report positive elapsed, got %v", got)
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

func TestMonitorRelaysIdleWhenNoLinksConfigured(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

	var polls atomic.Int32
	gw := newRelayTestGateway(t)
	gw.relayMonitorInterval = 15 * time.Millisecond
	gw.netSnapshot = func() (string, error) {
		polls.Add(1)
		return "en0=192.168.1.5", nil
	}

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

	// Wait until Run has initialized runCtx before asserting zero polls.
	waitForCondition(t, 2*time.Second, "gateway Run initialized", func() bool {
		gw.mu.Lock()
		running := gw.runCtx != nil
		gw.mu.Unlock()
		return running
	})

	// With zero relays configured, monitorRelays must not run or poll interfaces.
	time.Sleep(80 * time.Millisecond)
	if got := polls.Load(); got != 0 {
		t.Fatalf("netSnapshot polled %d times with no relays configured, want 0", got)
	}

	// Adding a relay lazily starts monitorRelays.
	gw.SetRelays([]Relay{{ID: "r1", URL: wsBase, Label: "Test"}})
	waitForCondition(t, 2*time.Second, "monitorRelays polled after relay added", func() bool {
		return polls.Load() >= 2
	})

	// Removing all relays stops both the link and monitorRelays completely.
	gw.SetRelays(nil)
	gw.relayWG.Wait()
	afterClear := polls.Load()
	time.Sleep(90 * time.Millisecond)
	if got := polls.Load(); got != afterClear {
		t.Fatalf("netSnapshot kept polling after relays cleared: %d -> %d", afterClear, got)
	}
}

func TestMonitorRelaysDetectsNetworkChangeAndWakesBackoff(t *testing.T) {
	t.Parallel()

	var dials atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if dials.Add(1) == 1 {
			http.Error(w, "offline", http.StatusServiceUnavailable)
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
	var readyOnce sync.Once
	monitorReady := make(chan struct{})

	gw, rec := newRelayTestGatewayWithLogs(t)
	gw.relayBackoffBase = 10 * time.Second
	gw.relayBackoffCap = 10 * time.Second
	gw.relayMonitorInterval = 20 * time.Millisecond
	gw.netSnapshot = func() (string, error) {
		readyOnce.Do(func() { close(monitorReady) })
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
	case <-monitorReady:
	case <-time.After(3 * time.Second):
		t.Fatal("monitorRelays did not capture initial snapshot")
	}
	rec.waitForCount(t, 3*time.Second, "mobile.relay_disconnected", 1)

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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if dials.Add(1) == 1 {
			http.Error(w, "offline", http.StatusServiceUnavailable)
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
	gw.relayBackoffBase = 10 * time.Second
	gw.relayBackoffCap = 10 * time.Second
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
	rec.waitForCount(t, 3*time.Second, "mobile.relay_disconnected", 1)

	// Simulate system wake (+30s jump) while interface snapshot stays unchanged.
	clockMu.Lock()
	fakeNow = fakeNow.Add(30 * time.Second)
	clockMu.Unlock()

	waitForCondition(t, 2*time.Second, "reconnected after wake jump", func() bool {
		return gw.RelayConnected(wsBase) && dials.Load() >= 2
	})
}
