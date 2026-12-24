package mobilegateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/curve25519"
)

// relayMaxMessage matches the Relay's per-message limit.
const (
	relayMaxMessage = 70000

	// tcpNotSentLowatBytes caps unsent bytes queued in the kernel TCP send buffer
	// on Darwin and Linux so control and interactive frames never sit behind
	// megabytes of buffered bulk download data, and backpressure surfaces early.
	tcpNotSentLowatBytes = 128 * 1024

	defaultRelayDialTimeout         = 5 * time.Second
	defaultRelayControlPingInterval = 10 * time.Second
	defaultRelayControlReadTimeout  = 25 * time.Second
	defaultRelayControlProbeTimeout = 2500 * time.Millisecond
	defaultRelaySpareIdleTimeout    = 30 * time.Second
	defaultRelayMonitorInterval     = time.Second
	defaultRelayWakeThreshold       = 3 * time.Second
	defaultRelayBackoffBase         = 500 * time.Millisecond
	defaultRelayBackoffCap          = 10 * time.Second
	defaultRelayDialWindow          = time.Minute
	// defaultRelayMaxDialsPerWindow stays strictly below the Relay's 10 host
	// dials/minute limit across every sliding 60-second window (including the
	// initial dial and wake/network nudges).
	defaultRelayMaxDialsPerWindow = 9
	relayControlWriteTimeout      = 5 * time.Second
	relayRateLimitPenaltyAttempt  = 5
)

var errPongClosed = errors.New("wsWire closed before writing pong")

// wsWire adapts a gorilla WebSocket to wire. WebSocket pings are coalesced and
// answered on a dedicated connection-scoped goroutine so slow Pong writes can
// never block ReadMessage, control handling, or session shutdown.
type wsWire struct {
	conn      *websocket.Conn
	writeMu   sync.Mutex
	closeOnce sync.Once
	closed    chan struct{}

	pongMu      sync.Mutex
	pongPending bool
	pongData    []byte
	pongSignal  chan struct{}
	pongErr     error
	pongFailed  bool
	pongDone    chan struct{}

	idleMu      sync.Mutex
	idleTimeout time.Duration
	idleCap     time.Time
}

func unwrapTCPConn(conn net.Conn) *net.TCPConn {
	for conn != nil {
		if tcp, ok := conn.(*net.TCPConn); ok {
			return tcp
		}
		unwrapper, ok := conn.(interface{ NetConn() net.Conn })
		if !ok {
			return nil
		}
		next := unwrapper.NetConn()
		if next == conn {
			return nil
		}
		conn = next
	}
	return nil
}

func newWSWire(conn *websocket.Conn) *wsWire {
	conn.SetReadLimit(relayMaxMessage)
	if tcp := unwrapTCPConn(conn.NetConn()); tcp != nil {
		_ = configureTCPSendBuffer(tcp)
	}
	w := &wsWire{
		conn:       conn,
		closed:     make(chan struct{}),
		pongSignal: make(chan struct{}, 1),
		pongDone:   make(chan struct{}),
	}
	// Replace gorilla's default synchronous 1-second ping writeWait: enqueue
	// one coalesced Pong without touching the socket on the read goroutine so
	// TCP backpressure cannot stall reads, resets, or shutdown.
	conn.SetPingHandler(func(data string) error {
		w.idleMu.Lock()
		if w.idleTimeout > 0 {
			d := deadline(w.idleTimeout)
			if !w.idleCap.IsZero() && w.idleCap.Before(d) {
				d = w.idleCap
			}
			_ = conn.SetReadDeadline(d)
		}
		w.idleMu.Unlock()
		w.pongMu.Lock()
		if w.pongErr != nil {
			err := w.pongErr
			w.pongMu.Unlock()
			return err
		}
		w.pongData = append(w.pongData[:0], data...)
		w.pongPending = true
		w.pongMu.Unlock()
		select {
		case w.pongSignal <- struct{}{}:
		default:
		}
		return nil
	})
	go w.pongLoop()
	return w
}

func (w *wsWire) pongLoop() {
	defer close(w.pongDone)
	for {
		select {
		case <-w.closed:
			return
		case <-w.pongSignal:
		}
		w.pongMu.Lock()
		if !w.pongPending {
			w.pongMu.Unlock()
			continue
		}
		data := append([]byte(nil), w.pongData...)
		w.pongPending = false
		w.pongMu.Unlock()
		if err := w.writePong(data); err != nil {
			if errors.Is(err, errPongClosed) {
				return
			}
			w.pongMu.Lock()
			w.pongFailed = true
			select {
			case <-w.closed:
				w.pongMu.Unlock()
				return
			default:
			}
			if w.pongErr == nil {
				w.pongErr = err
			}
			w.pongMu.Unlock()
			// Surface dead-socket Pong write failures to Read/Write instead of
			// silently dropping them.
			_ = w.conn.Close()
			return
		}
	}
}

func (w *wsWire) writePong(data []byte) error {
	select {
	case <-w.closed:
		return errPongClosed
	default:
	}
	netConn := w.conn.NetConn()
	var (
		writeDone chan struct{}
		afterDone chan struct{}
	)
	if netConn != nil {
		writeDone = make(chan struct{})
		afterDone = make(chan struct{})
		go func() {
			defer close(afterDone)
			select {
			case <-writeDone:
				return
			case <-w.closed:
			}
			_ = netConn.SetWriteDeadline(time.Now())
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-writeDone:
					return
				case <-ticker.C:
					_ = netConn.SetWriteDeadline(time.Now())
				}
			}
		}()
	}
	err := w.conn.WriteControl(websocket.PongMessage, data, deadline(sessionWriteTimeout))
	if writeDone != nil {
		close(writeDone)
		<-afterDone
	}
	return err
}

func (w *wsWire) pongError() error {
	w.pongMu.Lock()
	defer w.pongMu.Unlock()
	return w.pongErr
}

func (w *wsWire) Read(ctx context.Context) ([]byte, error) {
	return w.readWithIdle(ctx, 0)
}

// ReadIdle waits for the next binary message while enforcing an idle read
// timeout refreshed on each incoming WebSocket Ping. Used for idle Relay spare
// sockets so NAT drops cannot leave them stuck indefinitely.
func (w *wsWire) ReadIdle(ctx context.Context, timeout time.Duration) ([]byte, error) {
	return w.readWithIdle(ctx, timeout)
}

func (w *wsWire) readWithIdle(ctx context.Context, idle time.Duration) ([]byte, error) {
	if err := w.pongError(); err != nil {
		return nil, err
	}
	capDeadline, hasCap := ctx.Deadline()
	if idle > 0 {
		w.idleMu.Lock()
		w.idleTimeout = idle
		if hasCap {
			w.idleCap = capDeadline
		} else {
			w.idleCap = time.Time{}
		}
		d := deadline(idle)
		if hasCap && capDeadline.Before(d) {
			d = capDeadline
		}
		_ = w.conn.SetReadDeadline(d)
		w.idleMu.Unlock()
		defer func() {
			w.idleMu.Lock()
			w.idleTimeout = 0
			w.idleCap = time.Time{}
			w.idleMu.Unlock()
		}()
	} else if hasCap {
		_ = w.conn.SetReadDeadline(capDeadline)
	} else {
		_ = w.conn.SetReadDeadline(time.Time{})
	}
	stop := context.AfterFunc(ctx, func() {
		if idle > 0 {
			w.idleMu.Lock()
			w.idleTimeout = 0
			w.idleCap = time.Time{}
			w.idleMu.Unlock()
		}
		_ = w.conn.SetReadDeadline(time.Now())
	})
	defer stop()
	for {
		kind, message, err := w.conn.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}
			if perr := w.pongError(); perr != nil {
				return nil, perr
			}
			return nil, err
		}
		if kind == websocket.BinaryMessage {
			return message, nil
		}
	}
}

func (w *wsWire) Write(ctx context.Context, message []byte) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return context.Cause(ctx)
	}
	if d, ok := ctx.Deadline(); ok {
		_ = w.conn.SetWriteDeadline(d)
	} else {
		_ = w.conn.SetWriteDeadline(time.Time{})
	}
	netConn := w.conn.NetConn()
	var (
		writeDone chan struct{}
		afterDone chan struct{}
		stop      func() bool
	)
	if netConn != nil {
		writeDone = make(chan struct{})
		afterDone = make(chan struct{})
		stop = context.AfterFunc(ctx, func() {
			defer close(afterDone)
			_ = netConn.SetWriteDeadline(time.Now())
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-writeDone:
					return
				case <-ticker.C:
					_ = netConn.SetWriteDeadline(time.Now())
				}
			}
		})
	}
	err := w.conn.WriteMessage(websocket.BinaryMessage, message)
	if stop != nil {
		close(writeDone)
		if !stop() {
			<-afterDone
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return err
	}
	return nil
}

func (w *wsWire) pongWriteFailed() bool {
	w.pongMu.Lock()
	defer w.pongMu.Unlock()
	return w.pongFailed
}

func (w *wsWire) Close(code int, reason string) {
	w.closeOnce.Do(func() {
		close(w.closed)
		<-w.pongDone
		if !w.pongWriteFailed() {
			w.writeMu.Lock()
			_ = w.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), deadline(time.Second))
			w.writeMu.Unlock()
		}
		_ = w.conn.Close()
	})
}

var upgrader = websocket.Upgrader{
	ReadBufferSize: 16 * 1024, WriteBufferSize: 16 * 1024,
	// Every byte after the upgrade is a Noise message bound to this
	// computer's key, so a page in a browser gains nothing by connecting.
	CheckOrigin: func(*http.Request) bool { return true },
}

// serveLAN binds the LAN listener and serves it.
func (g *Gateway) serveLAN(ctx context.Context) {
	listener, err := net.Listen("tcp", g.lanAddress)
	if err != nil {
		host, _, splitErr := net.SplitHostPort(g.lanAddress)
		if splitErr != nil {
			g.logger.Error("mobile.lan_listen_failed", "error", err)
			return
		}
		// The preferred port is taken, for example by a second instance;
		// any free port works because pairing codes carry the real one.
		listener, err = net.Listen("tcp", net.JoinHostPort(host, "0"))
		if err != nil {
			g.logger.Error("mobile.lan_listen_failed", "error", err)
			return
		}
	}
	address := listener.Addr().(*net.TCPAddr)
	if address.IP.IsUnspecified() {
		g.setLANPort(address.Port)
	} else {
		// A listener bound to one address is reachable only there.
		g.setLANEndpoints([]string{"ws://" + address.String()})
	}
	port := address.Port
	g.logger.Info("mobile.lan_listening", "port", port)
	g.ServeLAN(ctx, listener)
}

// ServeLAN answers GET /v1/connect/<host_id> on listener until ctx ends.
func (g *Gateway) ServeLAN(ctx context.Context, listener net.Listener) {
	mux := http.NewServeMux()
	limits := newLANLimits()
	mux.HandleFunc("GET /v1/connect/{host}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("host") != g.HostID() {
			http.NotFound(w, r)
			return
		}
		// Limits apply before the upgrade, so a flood of handshakes costs no
		// WebSocket or key agreement.
		release, ok := limits.admit(r.RemoteAddr)
		if !ok {
			http.Error(w, "too many connections", http.StatusTooManyRequests)
			return
		}
		defer release()
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		g.serve(ctx, newWSWire(conn), "lan")
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		g.logger.Error("mobile.lan_serve_failed", "error", err)
	}
}

// lanURLs lists ws:// origins on every direct IPv4 address of this machine:
// RFC 1918 LAN addresses first, then RFC 6598 shared/overlay addresses
// (100.64.0.0/10, such as Tailscale).
func lanURLs(port int) []string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return []string{}
	}
	var addrs []net.Addr
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		ifaceAddrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		addrs = append(addrs, ifaceAddrs...)
	}
	return directURLsFromAddrs(addrs, port)
}

func isCGNATIPv4(ip net.IP) bool {
	ip4 := ip.To4()
	return ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
}

func directURLsFromAddrs(addrs []net.Addr, port int) []string {
	lan := []string{}
	overlay := []string{}
	seen := map[string]struct{}{}
	portStr := strconv.Itoa(port)
	for _, address := range addrs {
		ipNet, ok := address.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipNet.IP.To4()
		if ip == nil {
			continue
		}
		private := ip.IsPrivate()
		cgnat := !private && isCGNATIPv4(ip)
		if !private && !cgnat {
			continue
		}
		host := ip.String()
		if _, dup := seen[host]; dup {
			continue
		}
		seen[host] = struct{}{}
		origin := "ws://" + net.JoinHostPort(host, portStr)
		if private {
			lan = append(lan, origin)
		} else {
			overlay = append(overlay, origin)
		}
	}
	return append(lan, overlay...)
}

// classifyDirectAddresses splits ws://host:port direct endpoints into private
// LAN (RFC 1918) and shared overlay (RFC 6598 100.64.0.0/10, such as Tailscale)
// IPv4 host addresses, preserving order and deduplicating hosts.
func classifyDirectAddresses(endpoints []string) ([]string, []string) {
	lan := []string{}
	tailscale := []string{}
	seen := map[string]struct{}{}
	for _, raw := range endpoints {
		parsed, err := url.Parse(raw)
		if err != nil {
			continue
		}
		ip := net.ParseIP(parsed.Hostname()).To4()
		if ip == nil {
			continue
		}
		host := ip.String()
		if _, dup := seen[host]; dup {
			continue
		}
		seen[host] = struct{}{}
		switch {
		case ip.IsPrivate():
			lan = append(lan, host)
		case isCGNATIPv4(ip):
			tailscale = append(tailscale, host)
		}
	}
	return lan, tailscale
}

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

// relayProofLabel domain-separates the host proof; the Relay computes the
// same value.
const relayProofLabel = "linger-relay-host/1"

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

func (g *Gateway) now() time.Time {
	if g.clock != nil {
		return g.clock()
	}
	return time.Now()
}

func (g *Gateway) relayDialTimeoutDuration() time.Duration {
	if g.relayDialTimeout > 0 {
		return g.relayDialTimeout
	}
	return defaultRelayDialTimeout
}

func (g *Gateway) relayControlPingIntervalDuration() time.Duration {
	if g.relayControlPingInterval > 0 {
		return g.relayControlPingInterval
	}
	return defaultRelayControlPingInterval
}

func (g *Gateway) relayControlReadTimeoutDuration() time.Duration {
	if g.relayControlReadTimeout > 0 {
		return g.relayControlReadTimeout
	}
	return defaultRelayControlReadTimeout
}

func (g *Gateway) relayControlProbeTimeoutDuration() time.Duration {
	if g.relayControlProbeTimeout > 0 {
		return g.relayControlProbeTimeout
	}
	return defaultRelayControlProbeTimeout
}

func (g *Gateway) relaySpareIdleTimeoutDuration() time.Duration {
	if g.relaySpareIdleTimeout > 0 {
		return g.relaySpareIdleTimeout
	}
	return defaultRelaySpareIdleTimeout
}

func (g *Gateway) relayMonitorIntervalDuration() time.Duration {
	if g.relayMonitorInterval > 0 {
		return g.relayMonitorInterval
	}
	return defaultRelayMonitorInterval
}

func (g *Gateway) relayWakeThresholdDuration() time.Duration {
	if g.relayWakeThreshold > 0 {
		return g.relayWakeThreshold
	}
	return defaultRelayWakeThreshold
}

func (g *Gateway) relayDialPacerConfig() (maxDials int, window, base, backoffCap time.Duration) {
	maxDials = g.relayMaxDialsPerWindow
	if maxDials <= 0 {
		maxDials = defaultRelayMaxDialsPerWindow
	}
	window = g.relayDialWindow
	if window <= 0 {
		window = defaultRelayDialWindow
	}
	base = g.relayBackoffBase
	if base <= 0 {
		base = defaultRelayBackoffBase
	}
	backoffCap = g.relayBackoffCap
	if backoffCap <= 0 {
		backoffCap = defaultRelayBackoffCap
	}
	return maxDials, window, base, backoffCap
}

// relayDialPacer combines bounded exponential backoff with a strict sliding
// window cap so a host link never exceeds the Relay's per-minute dial budget,
// even across initial dials, rapid failures, or repeated wake/network nudges.
type relayDialPacer struct {
	maxDials   int
	window     time.Duration
	base       time.Duration
	backoffCap time.Duration
	attempt    int
	recent     []time.Time
	randN      func(time.Duration) time.Duration
}

func newRelayDialPacer(maxDials int, window, base, backoffCap time.Duration, randN func(time.Duration) time.Duration) *relayDialPacer {
	if randN == nil {
		randN = func(n time.Duration) time.Duration {
			if n <= 0 {
				return 0
			}
			return rand.N(n) //nolint:gosec // retry jitter needs no secrecy
		}
	}
	return &relayDialPacer{
		maxDials:   maxDials,
		window:     window,
		base:       base,
		backoffCap: backoffCap,
		randN:      randN,
	}
}

// elapsedSince returns the larger of monotonic and wall-clock elapsed time
// between earlier and now so monotonic-clock freeze during macOS/Linux sleep
// still ages out pre-sleep timestamps while ignoring backward NTP steps.
func elapsedSince(earlier, now time.Time) time.Duration {
	elapsed := now.Sub(earlier)
	if wall := now.Round(0).Sub(earlier.Round(0)); wall > elapsed {
		elapsed = wall
	}
	return elapsed
}

func (p *relayDialPacer) prune(now time.Time) {
	if len(p.recent) == 0 || p.window <= 0 {
		return
	}
	keep := 0
	for keep < len(p.recent) && elapsedSince(p.recent[keep], now) >= p.window {
		keep++
	}
	if keep > 0 {
		copy(p.recent, p.recent[keep:])
		p.recent = p.recent[:len(p.recent)-keep]
	}
}

func (p *relayDialPacer) waitForBudget(now time.Time) time.Duration {
	p.prune(now)
	if p.maxDials <= 0 || len(p.recent) < p.maxDials {
		return 0
	}
	wait := p.window - elapsedSince(p.recent[0], now)
	if wait < 0 {
		return 0
	}
	return wait
}

func (p *relayDialPacer) recordDial(now time.Time) {
	p.prune(now)
	p.recent = append(p.recent, now)
}

func (p *relayDialPacer) nextBackoff() time.Duration {
	shift := min(p.attempt, 10)
	ceiling := p.base << shift
	if ceiling <= 0 || ceiling > p.backoffCap {
		ceiling = p.backoffCap
	}
	p.attempt++
	minWait := ceiling * 4 / 5
	span := ceiling - minWait
	return minWait + p.randN(span+1)
}

func (p *relayDialPacer) resetBackoff() {
	p.attempt = 0
}

func (p *relayDialPacer) penalizeRateLimit() {
	if p.attempt < relayRateLimitPenaltyAttempt {
		p.attempt = relayRateLimitPenaltyAttempt
	}
}

func drainSignal(ch <-chan struct{}) {
	select {
	case <-ch:
	default:
	}
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func sleepOrNudge(ctx context.Context, nudge <-chan struct{}, d time.Duration, onNudge func()) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-nudge:
		if onNudge != nil {
			onNudge()
		}
		return true
	case <-timer.C:
		return true
	}
}

func detectWakeJumpDeltas(monoDelta, wallDelta, threshold time.Duration) bool {
	if monoDelta > threshold {
		return true
	}
	return wallDelta > threshold && wallDelta-monoDelta > threshold
}

// detectWakeJump reports whether the gap between prev and cur indicates a
// system suspend/resume jump: either monotonic elapsed exceeded threshold
// (e.g. timer paused while InterruptTime advanced on Windows) or wall-clock
// elapsed jumped ahead of monotonic elapsed (monotonic froze during sleep on
// macOS/Linux). Backward NTP adjustments are ignored.
func detectWakeJump(prev, cur time.Time, threshold time.Duration) bool {
	return detectWakeJumpDeltas(cur.Sub(prev), cur.Round(0).Sub(prev.Round(0)), threshold)
}

// activeNetworkSnapshot returns a canonical string of active non-loopback,
// non-link-local unicast interface addresses so Wi-Fi/hotspot/VPN switches
// can be detected cross-platform without OS-specific hooks.
func activeNetworkSnapshot() (string, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	entries := make([]string, 0, len(interfaces))
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			ip := ipNet.IP
			if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
				ip.IsMulticast() || ip.IsUnspecified() {
				continue
			}
			entries = append(entries, iface.Name+"="+ip.String())
		}
	}
	slices.Sort(entries)
	entries = slices.Compact(entries)
	return strings.Join(entries, ","), nil
}

func (g *Gateway) networkSnapshot() (string, error) {
	if g.netSnapshot != nil {
		return g.netSnapshot()
	}
	return activeNetworkSnapshot()
}

// monitorRelays watches for system wake jumps and local network interface
// changes and nudges every Relay link so half-open sockets probe promptly and
// backoff sleeps break immediately once connectivity returns.
func (g *Gateway) monitorRelays(ctx context.Context) {
	interval := g.relayMonitorIntervalDuration()
	wakeThreshold := g.relayWakeThresholdDuration()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	prevTime := g.now()
	prevNet, err := g.networkSnapshot()
	hasNet := err == nil
	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		curTime := g.now()
		woke := detectWakeJump(prevTime, curTime, wakeThreshold)
		prevTime = curTime
		if woke {
			if snap, err := g.networkSnapshot(); err == nil {
				prevNet = snap
				hasNet = true
			}
			g.NudgeRelays("wake")
			ticks = 0
			continue
		}
		ticks++
		if ticks < 2 {
			continue
		}
		ticks = 0
		snap, err := g.networkSnapshot()
		if err != nil {
			continue
		}
		if hasNet && snap != prevNet {
			prevNet = snap
			g.NudgeRelays("network_change")
		} else {
			prevNet = snap
			hasNet = true
		}
	}
}

// runRelayLink keeps the control link to one Relay node open, redialing with
// jittered backoff bounded by a sliding-minute dial cap, and dials a data
// socket for every phone it announces.
func (g *Gateway) runRelayLink(ctx context.Context, link *relayLink) {
	maxDials, window, base, backoffCap := g.relayDialPacerConfig()
	pacer := newRelayDialPacer(maxDials, window, base, backoffCap, nil)
	for ctx.Err() == nil {
		if wait := pacer.waitForBudget(g.now()); wait > 0 {
			g.logger.Warn("mobile.relay_dial_paced", "relay", link.url, "wait", wait.String())
			if !sleepContext(ctx, wait) {
				return
			}
			continue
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
		if now.Sub(started) > time.Minute {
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

func (g *Gateway) relayControl(parentCtx context.Context, link *relayLink) (wasReady, probeFailed, rateLimited bool, err error) {
	base := link.url
	endpoint, err := relayEndpoint(base, "/v1/host")
	if err != nil {
		return false, false, false, err
	}
	dialTimeout := g.relayDialTimeoutDuration()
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

	var keepAliveDone chan struct{}
	defer func() {
		cancel()
		if keepAliveDone != nil {
			<-keepAliveDone
		}
	}()

	var spareHeld atomic.Bool
	dataSlots := make(chan struct{}, maxRelayDataSockets)
	withSlot := func(run func()) {
		select {
		case dataSlots <- struct{}{}:
		default:
			g.logger.Warn("mobile.relay_data_refused", "relay", base, "reason", "too_many_sockets")
			return
		}
		go func() {
			defer func() { <-dataSlots }()
			run()
		}()
	}

	readTimeout := g.relayControlReadTimeoutDuration()
	pingInterval := g.relayControlPingIntervalDuration()
	probeTimeout := g.relayControlProbeTimeoutDuration()

	var (
		deadlineMu sync.Mutex
		ready      bool
		probing    bool
		probeSeq   uint64
		probeToken string
	)
	refreshReadDeadlineLocked := func() {
		if probing {
			return
		}
		if ready {
			_ = conn.SetReadDeadline(deadline(readTimeout))
		} else {
			_ = conn.SetReadDeadline(deadline(dialTimeout))
		}
	}
	alive := func() {
		deadlineMu.Lock()
		refreshReadDeadlineLocked()
		deadlineMu.Unlock()
	}
	alive()

	conn.SetPingHandler(func(data string) error {
		alive()
		return conn.WriteControl(websocket.PongMessage, []byte(data), deadline(relayControlWriteTimeout))
	})
	conn.SetPongHandler(func(data string) error {
		deadlineMu.Lock()
		defer deadlineMu.Unlock()
		if probing {
			if data == probeToken {
				probing = false
				probeToken = ""
				refreshReadDeadlineLocked()
			}
			return nil
		}
		refreshReadDeadlineLocked()
		return nil
	})

	startKeepAlive := func() {
		if keepAliveDone != nil {
			return
		}
		done := make(chan struct{})
		keepAliveDone = done
		go func() {
			defer close(done)
			ticker := time.NewTicker(pingInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					deadlineMu.Lock()
					inProbe := probing
					deadlineMu.Unlock()
					if inProbe {
						continue
					}
					if err := conn.WriteControl(websocket.PingMessage, []byte("ka"), deadline(relayControlWriteTimeout)); err != nil {
						cancel()
						return
					}
				case <-link.nudge:
					deadlineMu.Lock()
					if probing {
						deadlineMu.Unlock()
						continue
					}
					probeSeq++
					token := "p" + strconv.FormatUint(probeSeq, 10)
					probing = true
					probeToken = token
					probeDeadline := deadline(probeTimeout)
					_ = conn.SetReadDeadline(probeDeadline)
					deadlineMu.Unlock()
					if err := conn.WriteControl(websocket.PingMessage, []byte(token), probeDeadline); err != nil {
						cancel()
						return
					}
				}
			}
		}()
	}

	var writeMu sync.Mutex
	send := func(message relayMessage) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(deadline(dialTimeout))
		return conn.WriteJSON(message)
	}
	for {
		var message relayMessage
		if err := conn.ReadJSON(&message); err != nil {
			deadlineMu.Lock()
			failedProbe := probing && parentCtx.Err() == nil
			deadlineMu.Unlock()
			return wasReady, failedProbe, false, err
		}
		alive()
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
			deadlineMu.Lock()
			ready = true
			refreshReadDeadlineLocked()
			deadlineMu.Unlock()
			wasReady = true
			link.ready.Store(true)
			startKeepAlive()
			g.logger.Info("mobile.relay_connected", "relay", base, "host_id", g.HostID())
		case "open":
			withSlot(func() { g.dialRelayData(ctx, base, link.publicOnly, message.Conn, message.Ticket) })
		case "spare":
			// One spare at a time; a Relay asking for more is ignored.
			if !spareHeld.CompareAndSwap(false, true) {
				continue
			}
			withSlot(func() { g.holdRelaySpare(ctx, base, link.publicOnly, message.Conn, message.Ticket, &spareHeld) })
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
	first, err := wire.ReadIdle(ctx, g.relaySpareIdleTimeoutDuration())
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

// maxRelayDataSockets bounds the data sockets one control connection may have
// dialed or open at once, spares included.
const maxRelayDataSockets = 32

// errRelayAddress refuses a Relay that resolves to an address disallowed for
// its policy.
var errRelayAddress = errors.New("relay resolves to a disallowed address")

// sharedAddressSpace is RFC 6598's 100.64.0.0/10 (carrier NAT / Tailscale).
var sharedAddressSpace = &net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

// relayDialer dials Relay nodes and checks the address actually dialed, after
// DNS, so a node URL cannot aim the computer at cloud metadata or a link-local
// device. When publicOnly is true (nodes added from a phone), loopback,
// private and shared address space targets are also refused on every dial so
// DNS rebinding cannot pivot into the computer's network.
func (g *Gateway) relayDialer(publicOnly bool) *websocket.Dialer {
	timeout := g.relayDialTimeoutDuration()
	dialer := &net.Dialer{
		Timeout: timeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			return checkRelayDialAddress(address, publicOnly)
		},
	}
	return &websocket.Dialer{HandshakeTimeout: timeout, NetDialContext: dialer.DialContext}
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

// primedWire hands out a message already read from the wire before reading
// on.
type primedWire struct {
	wire  *wsWire
	first []byte
}

func (p *primedWire) Read(ctx context.Context) ([]byte, error) {
	if first := p.first; first != nil {
		p.first = nil
		return first, nil
	}
	return p.wire.Read(ctx)
}

func (p *primedWire) Write(ctx context.Context, message []byte) error {
	return p.wire.Write(ctx, message)
}

func (p *primedWire) Close(code int, reason string) { p.wire.Close(code, reason) }
