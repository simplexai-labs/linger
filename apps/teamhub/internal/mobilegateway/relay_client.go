package mobilegateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/curve25519"
)

const (
	defaultRelayDialTimeout         = 5 * time.Second
	defaultRelayControlPingInterval = 10 * time.Second
	defaultRelayControlReadTimeout  = 25 * time.Second
	defaultRelayControlProbeTimeout = 2500 * time.Millisecond
	// defaultRelaySpareIdleTimeout matches defaultRelayControlReadTimeout (25s)
	// so a NAT-dropped spare releases spareHeld before Relay's 25s silence + 1s
	// watchSpare replacement offer at t=26s, while remaining above legacy
	// Relays' 20s ping interval.
	defaultRelaySpareIdleTimeout = 25 * time.Second
	relayControlWriteTimeout     = 5 * time.Second

	// maxRelayDataSockets bounds the data sockets one control connection may
	// have dialed or open at once, spares included.
	maxRelayDataSockets = 32

	// relayProofLabel domain-separates the host proof; the Relay computes the
	// same value.
	relayProofLabel = "linger-relay-host/1"
)

// errRelayAddress refuses a Relay that resolves to an address disallowed for
// its policy.
var errRelayAddress = errors.New("relay resolves to a disallowed address")

// sharedAddressSpace is RFC 6598's 100.64.0.0/10 (carrier NAT / Tailscale).
var sharedAddressSpace = &net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

type relayMessage struct {
	Type     string `json:"type"`
	RelayKey string `json:"relay_key,omitempty"`
	Nonce    string `json:"nonce,omitempty"`
	HostKey  string `json:"host_key,omitempty"`
	Proof    string `json:"proof,omitempty"`
	Conn     string `json:"conn,omitempty"`
	Ticket   string `json:"ticket,omitempty"`
	Code     string `json:"code,omitempty"`
	// Spares in the hello offers to hold a spare data socket, which a Relay
	// that knows it then requests with "spare" messages.
	Spares bool `json:"spares,omitempty"`
}

func relayProof(private, relayKey, nonce, hostKey []byte) ([]byte, error) {
	shared, err := curve25519.X25519(private, relayKey)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, shared)
	mac.Write([]byte(relayProofLabel))
	mac.Write(nonce)
	mac.Write(hostKey)
	return mac.Sum(nil), nil
}

func relayEndpoint(base, path string) (string, error) {
	parsed, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil {
		return "", err
	}
	switch parsed.Scheme {
	case "wss", "ws":
	default:
		return "", fmt.Errorf("relay URL scheme %q is not ws or wss", parsed.Scheme)
	}
	return parsed.String() + path, nil
}

// relayControlKeepAlive coordinates read deadlines, periodic keepalive pings,
// and nudge-driven active probes for one outbound Relay control connection.
type relayControlKeepAlive struct {
	conn         *websocket.Conn
	dialTimeout  time.Duration
	readTimeout  time.Duration
	pingInterval time.Duration
	probeTimeout time.Duration

	mu         sync.Mutex
	ready      bool
	probing    bool
	probeSeq   uint64
	probeToken string
	done       chan struct{}
}

func newRelayControlKeepAlive(
	conn *websocket.Conn,
	dialTimeout, readTimeout, pingInterval, probeTimeout time.Duration,
) *relayControlKeepAlive {
	k := &relayControlKeepAlive{
		conn:         conn,
		dialTimeout:  dialTimeout,
		readTimeout:  readTimeout,
		pingInterval: pingInterval,
		probeTimeout: probeTimeout,
	}
	k.alive()
	conn.SetPingHandler(func(data string) error {
		k.alive()
		return conn.WriteControl(websocket.PongMessage, []byte(data), deadline(relayControlWriteTimeout))
	})
	conn.SetPongHandler(func(data string) error {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.probing {
			if data == k.probeToken {
				k.probing = false
				k.probeToken = ""
				k.refreshReadDeadlineLocked()
			}
			return nil
		}
		k.refreshReadDeadlineLocked()
		return nil
	})
	return k
}

func (k *relayControlKeepAlive) refreshReadDeadlineLocked() {
	if k.probing {
		return
	}
	if k.ready {
		_ = k.conn.SetReadDeadline(deadline(k.readTimeout))
	} else {
		_ = k.conn.SetReadDeadline(deadline(k.dialTimeout))
	}
}

func (k *relayControlKeepAlive) alive() {
	k.mu.Lock()
	k.refreshReadDeadlineLocked()
	k.mu.Unlock()
}

func (k *relayControlKeepAlive) markReady() {
	k.mu.Lock()
	k.ready = true
	k.refreshReadDeadlineLocked()
	k.mu.Unlock()
}

func (k *relayControlKeepAlive) start(ctx context.Context, cancel context.CancelFunc, nudge <-chan struct{}) {
	if k.done != nil {
		return
	}
	done := make(chan struct{})
	k.done = done
	go func() {
		defer close(done)
		ticker := time.NewTicker(k.pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				k.mu.Lock()
				inProbe := k.probing
				k.mu.Unlock()
				if inProbe {
					continue
				}
				if err := k.conn.WriteControl(websocket.PingMessage, []byte("ka"), deadline(relayControlWriteTimeout)); err != nil {
					cancel()
					return
				}
			case <-nudge:
				k.mu.Lock()
				if k.probing {
					k.mu.Unlock()
					continue
				}
				k.probeSeq++
				token := "p" + strconv.FormatUint(k.probeSeq, 10)
				k.probing = true
				k.probeToken = token
				probeDeadline := deadline(k.probeTimeout)
				_ = k.conn.SetReadDeadline(probeDeadline)
				k.mu.Unlock()
				if err := k.conn.WriteControl(websocket.PingMessage, []byte(token), probeDeadline); err != nil {
					cancel()
					return
				}
			}
		}
	}()
}

func (k *relayControlKeepAlive) stop() {
	if k.done != nil {
		<-k.done
	}
}

func (k *relayControlKeepAlive) probeTimedOut(parentCtx context.Context) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.probing && parentCtx.Err() == nil
}

// runRelayLink keeps the control link to one Relay node open, redialing with
// jittered backoff bounded by a sliding-minute dial cap, and dials a data
// socket for every phone it announces.
func (g *Gateway) runRelayLink(ctx context.Context, link *relayLink) {
	pacer := newRelayDialPacer(
		defaultRelayMaxDialsPerWindow,
		defaultRelayDialWindow,
		g.relayBackoffBase,
		g.relayBackoffCap,
		nil,
	)
	for ctx.Err() == nil {
		pacedLogged := false
		for wait := pacer.waitForBudget(g.now()); wait > 0; wait = pacer.waitForBudget(g.now()) {
			if !pacedLogged {
				g.logger.Warn("mobile.relay_dial_paced", "relay", link.url, "wait", wait.String())
				pacedLogged = true
			}
			// Listen on link.nudge so a wake jump after macOS/Linux sleep
			// immediately re-evaluates waitForBudget using wall-clock time
			// instead of stalling on a frozen monotonic timer.
			if !sleepOrNudge(ctx, link.nudge, wait, nil) {
				return
			}
		}
		// Clear any stale nudge before opening a brand-new connection so it
		// does not immediately trigger a redundant liveness probe.
		drainSignal(link.nudge)
		started := g.now()
		pacer.recordDial(started)
		wasReady, probeFailed, rateLimited, err := g.relayControl(ctx, link)
		link.ready.Store(false)
		if ctx.Err() != nil {
			return
		}
		now := g.now()
		if elapsedSince(started, now) > time.Minute {
			pacer.resetBackoff()
		}
		var wait time.Duration
		switch {
		case rateLimited:
			pacer.penalizeRateLimit()
			wait = pacer.nextBackoff()
		case wasReady && probeFailed:
			// A wake or network-change probe caught a half-open link; redial
			// immediately unless the sliding-minute dial budget requires waiting.
			pacer.resetBackoff()
			wait = 0
		default:
			wait = pacer.nextBackoff()
		}
		if budgetWait := pacer.waitForBudget(now); budgetWait > wait {
			wait = budgetWait
		}
		g.logger.Warn("mobile.relay_disconnected", "relay", link.url, "error", err, "retry_in", wait.String())
		if wait == 0 {
			continue
		}
		if !sleepOrNudge(ctx, link.nudge, wait, func() { pacer.resetBackoff() }) {
			return
		}
	}
}

func (g *Gateway) relayControl(parentCtx context.Context, link *relayLink) (wasReady, probeFailed, rateLimited bool, err error) {
	base := link.url
	endpoint, err := relayEndpoint(base, "/v1/host")
	if err != nil {
		return false, false, false, err
	}
	dialer := g.relayDialer(link.publicOnly)
	conn, response, err := dialer.DialContext(parentCtx, endpoint, nil)
	if response != nil {
		if response.StatusCode == http.StatusTooManyRequests {
			rateLimited = true
		}
		if response.Body != nil {
			_ = response.Body.Close()
		}
	}
	if err != nil {
		return false, false, rateLimited, err
	}
	defer conn.Close()
	conn.SetReadLimit(4096)
	// Data sockets belong to this control connection: when it ends, spares
	// waiting on it close and no announced phone is still dialed.
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	keepAlive := newRelayControlKeepAlive(
		conn,
		defaultRelayDialTimeout,
		g.relayControlReadTimeout,
		g.relayControlPingInterval,
		g.relayControlProbeTimeout,
	)
	defer func() {
		cancel()
		keepAlive.stop()
	}()

	var spareHeld atomic.Bool
	dataSlots := make(chan struct{}, maxRelayDataSockets)
	withSlot := func(run func()) bool {
		select {
		case dataSlots <- struct{}{}:
		default:
			g.logger.Warn("mobile.relay_data_refused", "relay", base, "reason", "too_many_sockets")
			return false
		}
		go func() {
			defer func() { <-dataSlots }()
			run()
		}()
		return true
	}

	var writeMu sync.Mutex
	send := func(message relayMessage) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(deadline(defaultRelayDialTimeout))
		return conn.WriteJSON(message)
	}
	for {
		var message relayMessage
		if err := conn.ReadJSON(&message); err != nil {
			return wasReady, keepAlive.probeTimedOut(parentCtx), false, err
		}
		keepAlive.alive()
		switch message.Type {
		case "challenge":
			relayKey, err1 := base64.RawURLEncoding.DecodeString(message.RelayKey)
			nonce, err2 := base64.RawURLEncoding.DecodeString(message.Nonce)
			if err1 != nil || err2 != nil || len(relayKey) != 32 || len(nonce) < 16 {
				return wasReady, false, false, errors.New("relay sent a malformed challenge")
			}
			proof, err := relayProof(g.key.pair.Private, relayKey, nonce, g.key.pair.Public)
			if err != nil {
				return wasReady, false, false, err
			}
			if err := send(relayMessage{
				Type:    "hello",
				HostKey: base64.RawURLEncoding.EncodeToString(g.key.pair.Public),
				Proof:   base64.RawURLEncoding.EncodeToString(proof),
				Spares:  true,
			}); err != nil {
				return wasReady, false, false, err
			}
		case "ready":
			keepAlive.markReady()
			wasReady = true
			link.ready.Store(true)
			keepAlive.start(ctx, cancel, link.nudge)
			g.logger.Info("mobile.relay_connected", "relay", base, "host_id", g.HostID())
		case "open":
			withSlot(func() { g.dialRelayData(ctx, base, link.publicOnly, message.Conn, message.Ticket) })
		case "spare":
			// One spare at a time; a Relay asking for more is ignored.
			if !spareHeld.CompareAndSwap(false, true) {
				continue
			}
			if !withSlot(func() { g.holdRelaySpare(ctx, base, link.publicOnly, message.Conn, message.Ticket, &spareHeld) }) {
				spareHeld.Store(false)
			}
		case "error":
			return wasReady, false, false, fmt.Errorf("relay refused the host: %s", message.Code)
		}
	}
}

func (g *Gateway) dialRelayData(ctx context.Context, base string, publicOnly bool, connID, ticket string) {
	wire := g.dialRelaySocket(ctx, base, publicOnly, connID, ticket)
	if wire == nil {
		return
	}
	g.serve(ctx, wire, "relay")
}

// holdRelaySpare dials a data socket before any phone needs it and waits for
// the Relay to splice a phone onto it; the handshake clock starts with the
// phone's first message. Relay WebSocket pings refresh the idle deadline so
// silently dropped NAT flows do not strand a zombie spare indefinitely.
func (g *Gateway) holdRelaySpare(ctx context.Context, base string, publicOnly bool, connID, ticket string, held *atomic.Bool) {
	wire := g.dialRelaySocket(ctx, base, publicOnly, connID, ticket)
	if wire == nil {
		held.Store(false)
		return
	}
	first, err := wire.ReadIdle(ctx, defaultRelaySpareIdleTimeout)
	held.Store(false)
	if err != nil {
		wire.Close(websocket.CloseGoingAway, "")
		return
	}
	g.serve(ctx, &primedWire{wire: wire, first: first}, "relay")
}

func (g *Gateway) dialRelaySocket(ctx context.Context, base string, publicOnly bool, connID, ticket string) *wsWire {
	if connID == "" || ticket == "" || strings.ContainsAny(connID, "/?#") {
		return nil
	}
	endpoint, err := relayEndpoint(base, "/v1/host/data/"+url.PathEscape(connID)+"?ticket="+url.QueryEscape(ticket))
	if err != nil {
		return nil
	}
	dialer := g.relayDialer(publicOnly)
	conn, response, err := dialer.DialContext(ctx, endpoint, nil)
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if err != nil {
		g.logger.Warn("mobile.relay_data_dial_failed", "relay", base, "error", err)
		return nil
	}
	return newWSWire(conn)
}

// relayDialer dials Relay nodes and checks the address actually dialed, after
// DNS, so a node URL cannot aim the computer at cloud metadata or a link-local
// device. When publicOnly is true (nodes added from a phone), loopback,
// private and shared address space targets are also refused on every dial so
// DNS rebinding cannot pivot into the computer's network.
func (g *Gateway) relayDialer(publicOnly bool) *websocket.Dialer {
	dialer := &net.Dialer{
		Timeout: defaultRelayDialTimeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			return checkRelayDialAddress(address, publicOnly)
		},
	}
	return &websocket.Dialer{HandshakeTimeout: defaultRelayDialTimeout, NetDialContext: dialer.DialContext}
}

func checkRelayDialAddress(address string, publicOnly bool) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return errRelayAddress
	}
	if publicOnly && (ip.IsLoopback() || ip.IsPrivate() || sharedAddressSpace.Contains(ip)) {
		return errRelayAddress
	}
	return nil
}
