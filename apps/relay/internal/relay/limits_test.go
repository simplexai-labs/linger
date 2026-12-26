package relay

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/curve25519"
)

func newTestServerWithOptions(t *testing.T, opts Options, tune func(*Server)) (*Server, string) {
	t.Helper()
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	server := New(opts)
	if tune != nil {
		tune(server)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	return server, "ws" + strings.TrimPrefix(httpServer.URL, "http")
}

func dialWithIP(t *testing.T, url, ip string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	header := http.Header{}
	if ip != "" {
		header.Set("X-Forwarded-For", ip)
	}
	conn, response, err := websocket.DefaultDialer.Dial(url, header)
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if conn != nil {
		t.Cleanup(func() { _ = conn.Close() })
	}
	return conn, response, err
}

func connectHostFromIP(t *testing.T, base string, private []byte, ip string, spares bool) *fakeHost {
	t.Helper()
	public, err := curve25519.X25519(private, curve25519.Basepoint)
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := dialWithIP(t, base+"/v1/host", ip)
	if err != nil {
		t.Fatalf("dial host (%s): %v", ip, err)
	}
	challenge := readJSON(t, control)
	relayKey, _ := base64.RawURLEncoding.DecodeString(challenge.RelayKey)
	nonce, _ := base64.RawURLEncoding.DecodeString(challenge.Nonce)
	if err := control.WriteJSON(controlMessage{
		Type:    "hello",
		HostKey: base64.RawURLEncoding.EncodeToString(public),
		Proof:   base64.RawURLEncoding.EncodeToString(gatewayProof(private, relayKey, nonce, public)),
		Spares:  spares,
	}); err != nil {
		t.Fatal(err)
	}
	if ready := readJSON(t, control); ready.Type != "ready" {
		t.Fatalf("expected ready, got %+v", ready)
	}
	_ = control.SetReadDeadline(time.Time{})
	h := &fakeHost{
		t: t, base: base, private: private, public: public, id: hostID(public),
		control: control, opens: make(chan controlMessage, 64), spares: make(chan controlMessage, 64), ended: make(chan error, 1),
	}
	go func() {
		for {
			var message controlMessage
			if err := control.ReadJSON(&message); err != nil {
				h.ended <- err
				return
			}
			switch message.Type {
			case "open":
				h.opens <- message
			case "spare":
				h.spares <- message
			}
		}
	}()
	return h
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

func assertServerCountersClean(t *testing.T, s *Server) {
	t.Helper()
	waitForCondition(t, 2*time.Second, "relay counters to drain to zero", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.hosts) == 0 &&
			len(s.hostsByIP) == 0 &&
			len(s.links) == 0 &&
			len(s.pending) == 0 &&
			len(s.sockets) == 0 &&
			len(s.socketsByIP) == 0 &&
			len(s.pendingSocketAddr) == 0 &&
			s.reservedSockets == 0
	})
}

func TestGlobalMaxHostsCapAndCleanup(t *testing.T) {
	server, base := newTestServerWithOptions(t, Options{
		TrustedProxies:  []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
		MaxHosts:        2,
		MaxHostsPerIP:   10,
		MaxTotalSockets: 20,
		MaxSocketsPerIP: 20,
	}, func(s *Server) {
		s.closeGrace = 50 * time.Millisecond
	})

	h1 := connectHostFromIP(t, base, newHostKey(t), "198.51.100.1", false)
	h2 := connectHostFromIP(t, base, newHostKey(t), "198.51.100.2", false)

	// 3rd host from another IP is rejected pre-upgrade with HTTP 503.
	_, resp, err := dialWithIP(t, base+"/v1/host", "198.51.100.3")
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected HTTP 503 when MaxHosts reached, got resp=%v err=%v", resp, err)
	}

	// Disconnecting h1 frees its global and per-IP host slots.
	_ = h1.control.Close()
	waitForCondition(t, 2*time.Second, "host 1 cleanup", func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		return len(server.hosts) == 1 && server.hostsByIP["198.51.100.1"] == 0
	})

	h3 := connectHostFromIP(t, base, newHostKey(t), "198.51.100.3", false)
	_ = h2.control.Close()
	_ = h3.control.Close()
	assertServerCountersClean(t, server)
}

func TestGlobalMaxHostsConcurrentRace(t *testing.T) {
	server, base := newTestServerWithOptions(t, Options{
		TrustedProxies:  []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
		MaxHosts:        3,
		MaxHostsPerIP:   20,
		MaxTotalSockets: 40,
		MaxSocketsPerIP: 40,
	}, func(s *Server) {
		s.closeGrace = 50 * time.Millisecond
	})

	const attempts = 12
	var readyCount atomic.Int32
	var connsMu sync.Mutex
	var openConns []*websocket.Conn
	start := make(chan struct{})
	var wg sync.WaitGroup

	for i := range attempts {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			private := newHostKey(t)
			public, err := curve25519.X25519(private, curve25519.Basepoint)
			if err != nil {
				t.Errorf("x25519: %v", err)
				return
			}
			ip := fmt.Sprintf("198.51.100.%d", idx+1)
			<-start
			conn, resp, err := websocket.DefaultDialer.Dial(base+"/v1/host", http.Header{"X-Forwarded-For": []string{ip}})
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			if err != nil {
				if resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
					t.Errorf("unexpected dial failure: resp=%v err=%v", resp, err)
				}
				return
			}
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			var challenge controlMessage
			if err := conn.ReadJSON(&challenge); err != nil {
				_ = conn.Close()
				return
			}
			relayKey, _ := base64.RawURLEncoding.DecodeString(challenge.RelayKey)
			nonce, _ := base64.RawURLEncoding.DecodeString(challenge.Nonce)
			if err := conn.WriteJSON(controlMessage{
				Type:    "hello",
				HostKey: base64.RawURLEncoding.EncodeToString(public),
				Proof:   base64.RawURLEncoding.EncodeToString(gatewayProof(private, relayKey, nonce, public)),
			}); err != nil {
				_ = conn.Close()
				return
			}
			var reply controlMessage
			if err := conn.ReadJSON(&reply); err != nil {
				_ = conn.Close()
				return
			}
			if reply.Type == "ready" {
				readyCount.Add(1)
				connsMu.Lock()
				openConns = append(openConns, conn)
				connsMu.Unlock()
				return
			}
			if reply.Type != "error" || reply.Code != "OVER_CAPACITY" {
				t.Errorf("expected OVER_CAPACITY error, got %+v", reply)
			}
			_ = conn.Close()
		}(i)
	}

	close(start)
	wg.Wait()

	if got := readyCount.Load(); got != 3 {
		t.Fatalf("expected exactly 3 hosts accepted, got %d", got)
	}
	server.mu.Lock()
	hostCount := len(server.hosts)
	server.mu.Unlock()
	if hostCount != 3 {
		t.Fatalf("expected server.hosts len 3, got %d", hostCount)
	}

	connsMu.Lock()
	for _, c := range openConns {
		_ = c.Close()
	}
	connsMu.Unlock()
	assertServerCountersClean(t, server)
}

func TestPerIPMaxHostsCapAndReplacement(t *testing.T) {
	server, base := newTestServerWithOptions(t, Options{
		TrustedProxies:  []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
		MaxHosts:        10,
		MaxHostsPerIP:   2,
		MaxTotalSockets: 30,
		MaxSocketsPerIP: 30,
	}, func(s *Server) {
		s.closeGrace = 50 * time.Millisecond
	})

	key1 := newHostKey(t)
	h1 := connectHostFromIP(t, base, key1, "198.51.100.1", false)
	h2 := connectHostFromIP(t, base, newHostKey(t), "198.51.100.1", false)

	// 3rd host from the same IP gets HTTP 429 before upgrade.
	_, resp, err := dialWithIP(t, base+"/v1/host", "198.51.100.1")
	if err == nil || resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected HTTP 429 when MaxHostsPerIP reached, got resp=%v err=%v", resp, err)
	}

	// Another IP is unaffected.
	h3 := connectHostFromIP(t, base, newHostKey(t), "198.51.100.2", false)

	// Replacing h1 from 198.51.100.2 transfers its per-IP host count off 198.51.100.1.
	h1Replacement := connectHostFromIP(t, base, key1, "198.51.100.2", false)
	select {
	case <-h1.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("replaced host control link stayed open")
	}

	server.mu.Lock()
	ip1Count := server.hostsByIP["198.51.100.1"]
	ip2Count := server.hostsByIP["198.51.100.2"]
	server.mu.Unlock()
	if ip1Count != 1 || ip2Count != 2 {
		t.Fatalf("unexpected hostsByIP counts after replacement: ip1=%d ip2=%d", ip1Count, ip2Count)
	}

	// 198.51.100.1 now has headroom for another host.
	h4 := connectHostFromIP(t, base, newHostKey(t), "198.51.100.1", false)

	_ = h2.control.Close()
	_ = h3.control.Close()
	_ = h1Replacement.control.Close()
	_ = h4.control.Close()
	assertServerCountersClean(t, server)
}

func TestGlobalAndPerIPSocketCapsAndCleanup(t *testing.T) {
	t.Run("global MaxTotalSockets", func(t *testing.T) {
		server, base := newTestServerWithOptions(t, Options{
			TrustedProxies:  []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
			MaxHosts:        10,
			MaxHostsPerIP:   10,
			MaxTotalSockets: 3,
			MaxSocketsPerIP: 10,
		}, func(s *Server) {
			s.closeGrace = 50 * time.Millisecond
		})

		h := connectHostFromIP(t, base, newHostKey(t), "203.0.113.1", false)
		phone, _, err := dialWithIP(t, base+"/v1/connect/"+h.id, "203.0.113.2")
		if err != nil {
			t.Fatalf("dial phone: %v", err)
		}
		open := h.nextOpen()
		data, _, err := dialWithIP(t, base+"/v1/host/data/"+open.Conn+"?ticket="+open.Ticket, "203.0.113.1")
		if err != nil {
			t.Fatalf("dial data: %v", err)
		}

		// 3/3 sockets active: both new phone and new host dials get HTTP 503.
		if _, resp, err := dialWithIP(t, base+"/v1/connect/"+h.id, "203.0.113.3"); err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("phone over MaxTotalSockets: expected 503, got resp=%v err=%v", resp, err)
		}
		if _, resp, err := dialWithIP(t, base+"/v1/host", "203.0.113.4"); err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("host over MaxTotalSockets: expected 503, got resp=%v err=%v", resp, err)
		}

		_ = phone.Close()
		_ = data.Close()
		waitForCondition(t, 2*time.Second, "splice sockets closed", func() bool {
			server.mu.Lock()
			defer server.mu.Unlock()
			return len(server.sockets) == 1
		})

		_ = h.control.Close()
		assertServerCountersClean(t, server)
	})

	t.Run("per-IP MaxSocketsPerIP", func(t *testing.T) {
		server, base := newTestServerWithOptions(t, Options{
			TrustedProxies:  []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
			MaxHosts:        10,
			MaxHostsPerIP:   10,
			MaxTotalSockets: 20,
			MaxSocketsPerIP: 2,
		}, func(s *Server) {
			s.closeGrace = 50 * time.Millisecond
		})

		h1 := connectHostFromIP(t, base, newHostKey(t), "203.0.113.10", false)
		h2 := connectHostFromIP(t, base, newHostKey(t), "203.0.113.10", false)

		if _, resp, err := dialWithIP(t, base+"/v1/host", "203.0.113.10"); err == nil || resp == nil || resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("same IP over MaxSocketsPerIP: expected 429, got resp=%v err=%v", resp, err)
		}

		// Distinct IP still allowed.
		h3 := connectHostFromIP(t, base, newHostKey(t), "203.0.113.11", false)

		_ = h1.control.Close()
		_ = h2.control.Close()
		_ = h3.control.Close()
		assertServerCountersClean(t, server)
	})

	t.Run("concurrent MaxTotalSockets race", func(t *testing.T) {
		server, base := newTestServerWithOptions(t, Options{
			TrustedProxies:  []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
			MaxHosts:        40,
			MaxHostsPerIP:   40,
			MaxTotalSockets: 4,
			MaxSocketsPerIP: 40,
		}, func(s *Server) {
			s.closeGrace = 50 * time.Millisecond
		})

		const attempts = 16
		var accepted atomic.Int32
		var connsMu sync.Mutex
		var conns []*websocket.Conn
		start := make(chan struct{})
		var wg sync.WaitGroup

		for i := range attempts {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				ip := fmt.Sprintf("203.0.113.%d", idx+1)
				<-start
				conn, resp, err := websocket.DefaultDialer.Dial(base+"/v1/host", http.Header{"X-Forwarded-For": []string{ip}})
				if resp != nil && resp.Body != nil {
					_ = resp.Body.Close()
				}
				if err != nil {
					if resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
						t.Errorf("expected 503 on cap overflow, got resp=%v err=%v", resp, err)
					}
					return
				}
				accepted.Add(1)
				connsMu.Lock()
				conns = append(conns, conn)
				connsMu.Unlock()
			}(i)
		}

		close(start)
		wg.Wait()

		if got := accepted.Load(); got != 4 {
			t.Fatalf("expected exactly 4 accepted sockets, got %d", got)
		}

		connsMu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		connsMu.Unlock()
		assertServerCountersClean(t, server)
	})
}

func TestSpareSocketsRespectCaps(t *testing.T) {
	t.Run("spare skipped at MaxTotalSockets", func(t *testing.T) {
		server, base := newTestServerWithOptions(t, Options{
			MaxHosts:        10,
			MaxHostsPerIP:   10,
			MaxTotalSockets: 1,
			MaxSocketsPerIP: 10,
		}, func(s *Server) {
			s.closeGrace = 50 * time.Millisecond
		})

		h := connectHostWith(t, base, newHostKey(t), true)
		select {
		case offer := <-h.spares:
			t.Fatalf("spare offered despite MaxTotalSockets=1: %+v", offer)
		case <-time.After(150 * time.Millisecond):
		}
		server.mu.Lock()
		pendingLen := len(server.pending)
		server.mu.Unlock()
		if pendingLen != 0 {
			t.Fatalf("expected 0 pending entries, got %d", pendingLen)
		}
		_ = h.control.Close()
		assertServerCountersClean(t, server)
	})

	t.Run("spare skipped at MaxSocketsPerIP after splice takes spare", func(t *testing.T) {
		server, base := newTestServerWithOptions(t, Options{
			TrustedProxies:  []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
			MaxHosts:        10,
			MaxHostsPerIP:   10,
			MaxTotalSockets: 20,
			MaxSocketsPerIP: 2,
		}, func(s *Server) {
			s.closeGrace = 50 * time.Millisecond
		})

		h := connectHostFromIP(t, base, newHostKey(t), "198.51.100.5", true)
		var firstOffer controlMessage
		select {
		case firstOffer = <-h.spares:
		case <-time.After(5 * time.Second):
			t.Fatal("expected initial spare offer")
		}
		spare, _, err := dialWithIP(t, base+"/v1/host/data/"+firstOffer.Conn+"?ticket="+firstOffer.Ticket, "198.51.100.5")
		if err != nil {
			t.Fatalf("dial spare: %v", err)
		}
		waitForCondition(t, 2*time.Second, "spare registered on host", func() bool {
			server.mu.Lock()
			defer server.mu.Unlock()
			entry := server.hosts[h.id]
			return entry != nil && entry.spare != nil
		})

		// Phone from a different IP takes the spare. Host IP still holds 2/2 sockets
		// (control + spliced data), so no replacement spare may be offered.
		phone, _, err := dialWithIP(t, base+"/v1/connect/"+h.id, "198.51.100.9")
		if err != nil {
			t.Fatalf("dial phone: %v", err)
		}
		if err := phone.WriteMessage(websocket.BinaryMessage, []byte("ping")); err != nil {
			t.Fatal(err)
		}
		expectBinary(t, spare, []byte("ping"))

		select {
		case offer := <-h.spares:
			t.Fatalf("replacement spare offered while host IP at MaxSocketsPerIP: %+v", offer)
		case <-time.After(150 * time.Millisecond):
		}

		_ = phone.Close()
		_ = spare.Close()
		_ = h.control.Close()
		assertServerCountersClean(t, server)
	})

	t.Run("spare data dial rejected atomically when cap fills mid-flight", func(t *testing.T) {
		server, base := newTestServerWithOptions(t, Options{
			TrustedProxies:  []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
			MaxHosts:        10,
			MaxHostsPerIP:   10,
			MaxTotalSockets: 2,
			MaxSocketsPerIP: 10,
		}, func(s *Server) {
			s.closeGrace = 50 * time.Millisecond
		})

		h1 := connectHostFromIP(t, base, newHostKey(t), "198.51.100.1", true)
		var offer controlMessage
		select {
		case offer = <-h1.spares:
		case <-time.After(5 * time.Second):
			t.Fatal("expected spare offer")
		}

		// Fill the remaining socket slot with a second host before h1 dials the spare.
		h2 := connectHostFromIP(t, base, newHostKey(t), "198.51.100.2", false)

		_, resp, err := dialWithIP(t, base+"/v1/host/data/"+offer.Conn+"?ticket="+offer.Ticket, "198.51.100.1")
		if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected HTTP 503 on spare data dial at cap, got resp=%v err=%v", resp, err)
		}

		waitForCondition(t, 2*time.Second, "pending entry cleared after rejected spare dial", func() bool {
			server.mu.Lock()
			defer server.mu.Unlock()
			return len(server.pending) == 0 && len(server.sockets) == 2 && server.reservedSockets == 0
		})

		_ = h1.control.Close()
		_ = h2.control.Close()
		assertServerCountersClean(t, server)
	})

	t.Run("spare skipped at MaxPendingLinks", func(t *testing.T) {
		server, base := newTestServerWithOptions(t, Options{
			MaxPendingLinks: 1,
		}, func(s *Server) {
			s.openTimeout = 2 * time.Second
			s.closeGrace = 50 * time.Millisecond
		})

		h1 := connectHost(t, base, newHostKey(t))
		phone := dialPhone(t, base, h1.id)
		h1.nextOpen()

		h2 := connectHostWith(t, base, newHostKey(t), true)
		select {
		case offer := <-h2.spares:
			t.Fatalf("spare offered despite MaxPendingLinks=1: %+v", offer)
		case <-time.After(150 * time.Millisecond):
		}

		_ = phone.Close()
		_ = h1.control.Close()
		_ = h2.control.Close()
		assertServerCountersClean(t, server)
	})
}

func TestMaxPendingLinksCapAndDeterministicCleanup(t *testing.T) {
	server, base := newTestServerWithOptions(t, Options{
		MaxPendingLinks: 2,
	}, func(s *Server) {
		s.openTimeout = 200 * time.Millisecond
		s.closeGrace = 50 * time.Millisecond
	})

	h := connectHost(t, base, newHostKey(t))
	p1 := dialPhone(t, base, h.id)
	h.nextOpen()
	p2 := dialPhone(t, base, h.id)
	h.nextOpen()

	// 2/2 pending links active: 3rd phone rejected before upgrade with HTTP 503.
	if _, resp, err := dial(t, base+"/v1/connect/"+h.id); err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected HTTP 503 when MaxPendingLinks reached, got resp=%v err=%v", resp, err)
	}

	// Both pending phones time out and release pending + links deterministically.
	expectClose(t, p1, CloseHostSilent)
	expectClose(t, p2, CloseHostSilent)
	waitForCondition(t, 2*time.Second, "pending cleanup after timeout", func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		return len(server.pending) == 0 && len(server.links) == 0
	})

	// Phone disconnect while pending also releases pending immediately.
	server.openTimeout = 5 * time.Second
	p3 := dialPhone(t, base, h.id)
	h.nextOpen()
	_ = p3.Close()
	waitForCondition(t, 2*time.Second, "pending cleanup after phone disconnect", func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		return len(server.pending) == 0 && len(server.links) == 0
	})

	// A host that already holds a spare still splices immediately when pending is full.
	hSpare := connectHostWith(t, base, newHostKey(t), true)
	var offer controlMessage
	select {
	case offer = <-hSpare.spares:
	case <-time.After(5 * time.Second):
		t.Fatal("expected spare offer")
	}
	spareConn, _, err := hSpare.dialData(offer)
	if err != nil {
		t.Fatalf("dial spare: %v", err)
	}
	waitForCondition(t, 2*time.Second, "spare stored", func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		entry := server.hosts[hSpare.id]
		return entry != nil && entry.spare != nil
	})

	// Fill both pending slots on h.
	p4 := dialPhone(t, base, h.id)
	h.nextOpen()
	p5 := dialPhone(t, base, h.id)
	h.nextOpen()

	// Phone to hSpare bypasses pending by taking the spare directly.
	pSpare := dialPhone(t, base, hSpare.id)
	if err := pSpare.WriteMessage(websocket.BinaryMessage, []byte("fast-path")); err != nil {
		t.Fatal(err)
	}
	expectBinary(t, spareConn, []byte("fast-path"))

	_ = p4.Close()
	_ = p5.Close()
	_ = pSpare.Close()
	_ = spareConn.Close()
	_ = h.control.Close()
	_ = hSpare.control.Close()
	assertServerCountersClean(t, server)
}

func TestLimiterBoundedLRUAndConcurrency(t *testing.T) {
	t.Run("preserves token bucket semantics and clock skew safety", func(t *testing.T) {
		l := newLimiter(4, 16)
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

		for i := range 4 {
			if !l.allow("198.51.100.1", now) {
				t.Fatalf("call %d should be allowed", i)
			}
		}
		if l.allow("198.51.100.1", now) {
			t.Fatal("5th call should be rate limited")
		}
		// Backward timestamp must not panic or grant tokens.
		if l.allow("198.51.100.1", now.Add(-10*time.Second)) {
			t.Fatal("backward timestamp should remain rate limited")
		}
		// Half a minute refills 2 tokens (4/min * 0.5min).
		half := now.Add(30 * time.Second)
		if !l.allow("198.51.100.1", half) || !l.allow("198.51.100.1", half) {
			t.Fatal("expected 2 refilled tokens after 30s")
		}
		if l.allow("198.51.100.1", half) {
			t.Fatal("expected 3rd call after 30s to be rate limited")
		}
	})

	t.Run("evicts LRU at capacity while keeping active keys tracked", func(t *testing.T) {
		l := newLimiter(2, 4)
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

		// Exhaust key "a" and touch b, c, d.
		if !l.allow("a", now) || !l.allow("a", now) {
			t.Fatal("initial tokens for a")
		}
		_ = l.allow("b", now)
		_ = l.allow("c", now)
		_ = l.allow("d", now)

		// Touch "a" again (denied), promoting "a" to MRU ahead of b, c, d.
		if l.allow("a", now) {
			t.Fatal("a should still be rate limited")
		}

		// Inserting "e" must evict "b" (LRU), not "a".
		if !l.allow("e", now) {
			t.Fatal("e should be allowed")
		}
		if got := l.len(); got != 4 {
			t.Fatalf("expected len 4, got %d", got)
		}
		if l.allow("a", now) {
			t.Fatal("active key a was evicted instead of LRU b")
		}
		l.mu.Lock()
		_, hasB := l.buckets["b"]
		l.mu.Unlock()
		if hasB {
			t.Fatal("expected LRU key b to be evicted")
		}
	})

	t.Run("bounds memory under high-cardinality IP flood", func(t *testing.T) {
		const capEntries = 128
		l := newLimiter(20, capEntries)
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

		for i := range 10000 {
			key := fmt.Sprintf("10.%d.%d.%d", (i>>16)&255, (i>>8)&255, i&255)
			if !l.allow(key, now) {
				t.Fatalf("fresh key %s should be allowed", key)
			}
			if got := l.len(); got > capEntries {
				t.Fatalf("limiter exceeded maxEntries %d: got %d", capEntries, got)
			}
		}
		if got := l.len(); got != capEntries {
			t.Fatalf("expected saturated len %d, got %d", capEntries, got)
		}
	})

	t.Run("reclaims expired tail opportunistically in O(1)", func(t *testing.T) {
		l := newLimiter(2, 10)
		t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		_ = l.allow("stale", t0)
		_ = l.allow("fresh", t0.Add(2*time.Minute))
		if got := l.len(); got != 1 {
			t.Fatalf("expected expired tail entry to be reclaimed, len=%d", got)
		}
	})

	t.Run("concurrent race safety", func(t *testing.T) {
		const capEntries = 64
		l := newLimiter(5, capEntries)
		now := time.Now()
		var wg sync.WaitGroup
		for g := range 16 {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for i := range 500 {
					key := fmt.Sprintf("ip-%d-%d", worker%4, i%100)
					_ = l.allow(key, now.Add(time.Duration(i)*time.Millisecond))
				}
			}(g)
		}
		wg.Wait()
		if got := l.len(); got > capEntries {
			t.Fatalf("concurrent limiter exceeded cap %d: got %d", capEntries, got)
		}
	})
}

func TestHostDataCapacityRejectFailsWaitingPhoneFast(t *testing.T) {
	server, base := newTestServerWithOptions(t, Options{
		TrustedProxies:  []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")},
		MaxHosts:        10,
		MaxHostsPerIP:   10,
		MaxTotalSockets: 2,
		MaxSocketsPerIP: 10,
	}, func(s *Server) {
		s.openTimeout = 5 * time.Second
		s.closeGrace = 50 * time.Millisecond
	})

	h := connectHostFromIP(t, base, newHostKey(t), "203.0.113.1", false)
	phone, _, err := dialWithIP(t, base+"/v1/connect/"+h.id, "203.0.113.2")
	if err != nil {
		t.Fatalf("dial phone: %v", err)
	}
	open := h.nextOpen()

	// Both socket slots are full (host control + phone); host data dial gets 503
	// and the waiting phone closes immediately with 4429 instead of waiting 5s.
	started := time.Now()
	_, resp, err := dialWithIP(t, base+"/v1/host/data/"+open.Conn+"?ticket="+open.Ticket, "203.0.113.1")
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected HTTP 503 on data dial at cap, got resp=%v err=%v", resp, err)
	}
	_ = phone.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, readErr := phone.ReadMessage()
	var closeErr *websocket.CloseError
	if !errors.As(readErr, &closeErr) || closeErr.Code != CloseRateLimited {
		t.Fatalf("expected phone close 4429, got %v", readErr)
	}
	if elapsed := time.Since(started); elapsed >= time.Second {
		t.Fatalf("phone waited %v instead of failing fast on data socket cap reject", elapsed)
	}

	_ = h.control.Close()
	assertServerCountersClean(t, server)
}
