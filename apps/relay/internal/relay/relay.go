// Package relay joins a phone's WebSocket to a data WebSocket the computer
// dials on demand and forwards binary messages both ways without reading them.
// All state lives in memory: online hosts, pending connections, and rate-limit
// counters.
package relay

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/curve25519"
)

// Limits and timeouts. docs/mobile.md "Relay protocol" is the contract the
// Mobile Gateway and the Mobile App rely on.
const (
	// MaxMessageBytes caps one forwarded message; the session layer never
	// sends more.
	MaxMessageBytes = 70000
	// MaxPendingBytes caps what a phone may send before its host data socket
	// arrives.
	MaxPendingBytes = 256 * 1024
	// MaxPendingMessages caps the number of early frames held before the host
	// data socket arrives, so empty binary frames cannot grow the queue without
	// bound.
	MaxPendingMessages = 256
	// MaxLinksPerHost caps phone links, waiting or spliced, per Host ID.
	MaxLinksPerHost = 32
	// PhoneDialsPerMinute and HostDialsPerMinute are per client address.
	PhoneDialsPerMinute = 60
	HostDialsPerMinute  = 20

	// Capacity defaults sized for small 2 GiB instances so unauthenticated
	// floods cannot exhaust file descriptors or memory.
	DefaultMaxHosts         = 2048
	DefaultMaxTotalSockets  = 8192
	DefaultMaxPendingLinks  = 1024
	DefaultMaxHostsPerIP    = 32
	DefaultMaxSocketsPerIP  = 128
	DefaultRateLimitEntries = defaultMaxRateLimitEntries

	// maxControlBytes caps one message on a host control link; the only
	// message a host sends there is a short hello.
	maxControlBytes  = 4096
	handshakeTimeout = 10 * time.Second
	writeTimeout     = 10 * time.Second
)

// Close codes the Relay sends. Codes from 4000 are application codes the
// Mobile App interprets.
const (
	CloseHostOffline  = 4404
	CloseHostSilent   = 4408
	CloseRateLimited  = 4429
	CloseTooLarge     = 4413
	closeReplacedHost = websocket.CloseNormalClosure
)

// Options configures a Server. Zero values for capacity fields use the
// corresponding Default* constants.
type Options struct {
	Logger *slog.Logger
	// TrustedProxies lists the networks whose X-Forwarded-For is believed.
	TrustedProxies []netip.Prefix
	// MaxHosts caps registered online hosts globally.
	MaxHosts int
	// MaxTotalSockets caps all active WebSockets (control, data, spare, phone).
	MaxTotalSockets int
	// MaxPendingLinks caps concurrent pending phone and spare handoffs.
	MaxPendingLinks int
	// MaxHostsPerIP caps registered online hosts per client address.
	MaxHostsPerIP int
	// MaxSocketsPerIP caps active WebSockets per client address.
	MaxSocketsPerIP int
	// RateLimitEntries caps tracked client addresses per rate limiter.
	RateLimitEntries int
}

// Server is the Relay's HTTP and WebSocket handler.
type Server struct {
	logger          *slog.Logger
	trustedProxies  []netip.Prefix
	phoneDials      *limiter
	hostDials       *limiter
	upgrader        websocket.Upgrader
	maxHosts        int
	maxTotalSockets int
	maxPendingLinks int
	maxHostsPerIP   int
	maxSocketsPerIP int

	// Tests shorten these.
	helloTimeout        time.Duration
	openTimeout         time.Duration
	controlProbeTimeout time.Duration
	pingInterval        time.Duration
	silenceTimeout      time.Duration
	closeGrace          time.Duration

	mu                sync.Mutex
	hosts             map[string]*host
	hostsByIP         map[string]int
	links             map[string]int
	pending           map[string]*pendingLink
	sockets           map[*socket]trackedSocket
	socketsByIP       map[string]int
	pendingSocketAddr map[*websocket.Conn]string
	reservedSockets   int
	open              sync.WaitGroup
}

type trackedSocket struct {
	addr    string
	counted bool
}

type host struct {
	id         string
	clientAddr string
	counted    bool
	control    *socket
	// spares is set when the host's hello offered to hold a spare data
	// socket; spare is the one it holds now, which a phone takes at once
	// instead of waiting for an open and a fresh dial.
	spares bool
	spare  *socket
}

// pendingLink is a phone waiting for its host's data socket.
type pendingLink struct {
	ticket string
	// data hands the host data socket to the waiting phone; it is unbuffered
	// so a hand-off either reaches the phone or sees gone.
	data chan *socket
	gone chan struct{}
}

type controlMessage struct {
	Type     string `json:"type"`
	RelayKey string `json:"relay_key,omitempty"`
	Nonce    string `json:"nonce,omitempty"`
	HostKey  string `json:"host_key,omitempty"`
	Proof    string `json:"proof,omitempty"`
	Conn     string `json:"conn,omitempty"`
	Ticket   string `json:"ticket,omitempty"`
	Code     string `json:"code,omitempty"`
	// Spares in a hello says the host keeps a spare data socket when the
	// Relay offers one; a Relay that does not know it ignores it.
	Spares bool `json:"spares,omitempty"`
}

func defaultLimit(value, fallback int) int {
	if value > 0 {
		return value
	}
	return fallback
}

// New returns a Server with the documented limits.
func New(options Options) *Server {
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	rateLimitEntries := defaultLimit(options.RateLimitEntries, DefaultRateLimitEntries)
	return &Server{
		logger:          logger,
		trustedProxies:  options.TrustedProxies,
		phoneDials:      newLimiter(PhoneDialsPerMinute, rateLimitEntries),
		hostDials:       newLimiter(HostDialsPerMinute, rateLimitEntries),
		maxHosts:        defaultLimit(options.MaxHosts, DefaultMaxHosts),
		maxTotalSockets: defaultLimit(options.MaxTotalSockets, DefaultMaxTotalSockets),
		maxPendingLinks: defaultLimit(options.MaxPendingLinks, DefaultMaxPendingLinks),
		maxHostsPerIP:   defaultLimit(options.MaxHostsPerIP, DefaultMaxHostsPerIP),
		maxSocketsPerIP: defaultLimit(options.MaxSocketsPerIP, DefaultMaxSocketsPerIP),
		upgrader: websocket.Upgrader{
			HandshakeTimeout: handshakeTimeout,
			ReadBufferSize:   16 * 1024,
			WriteBufferSize:  16 * 1024,
			// Every byte after the upgrade is either a host proof or an
			// end-to-end encrypted message, so a browser page gains nothing.
			CheckOrigin: func(*http.Request) bool { return true },
		},
		helloTimeout:        10 * time.Second,
		openTimeout:         4 * time.Second,
		controlProbeTimeout: 3 * time.Second,
		pingInterval:        10 * time.Second,
		silenceTimeout:      25 * time.Second,
		closeGrace:          time.Second,
		hosts:               map[string]*host{},
		hostsByIP:           map[string]int{},
		links:               map[string]int{},
		pending:             map[string]*pendingLink{},
		sockets:             map[*socket]trackedSocket{},
		socketsByIP:         map[string]int{},
		pendingSocketAddr:   map[*websocket.Conn]string{},
	}
}

// Handler routes the Relay's endpoints.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /v1/host", s.handleHost)
	mux.HandleFunc("GET /v1/host/data/{conn}", s.handleHostData)
	mux.HandleFunc("GET /v1/connect/{host_id}", s.handleConnect)
	return mux
}

// Shutdown closes every open socket with going away and waits for them to
// finish or for ctx to end. Call it after http.Server.Shutdown, which does not
// track upgraded connections.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	sockets := make([]*socket, 0, len(s.sockets))
	for k := range s.sockets {
		sockets = append(sockets, k)
	}
	s.mu.Unlock()
	for _, k := range sockets {
		k.close(websocket.CloseGoingAway)
	}
	done := make(chan struct{})
	go func() {
		s.open.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) track(k *socket) {
	s.mu.Lock()
	addr, reserved := s.pendingSocketAddr[k.conn]
	if reserved {
		delete(s.pendingSocketAddr, k.conn)
		s.reservedSockets--
	}
	s.sockets[k] = trackedSocket{addr: addr, counted: reserved}
	s.open.Add(1)
	s.mu.Unlock()
}

func (s *Server) untrack(k *socket) {
	s.mu.Lock()
	if rec, ok := s.sockets[k]; ok {
		delete(s.sockets, k)
		if rec.counted {
			s.decrementSocketIPLocked(rec.addr)
		}
	}
	s.mu.Unlock()
	s.open.Done()
}

func (s *Server) decrementSocketIPLocked(addr string) {
	if s.socketsByIP[addr]--; s.socketsByIP[addr] <= 0 {
		delete(s.socketsByIP, addr)
	}
}

func (s *Server) decrementHostIPLocked(addr string) {
	if s.hostsByIP[addr]--; s.hostsByIP[addr] <= 0 {
		delete(s.hostsByIP, addr)
	}
}

func (s *Server) reserveSocketLocked(addr string) (int, string) {
	if s.maxTotalSockets > 0 && len(s.sockets)+s.reservedSockets >= s.maxTotalSockets {
		return http.StatusServiceUnavailable, "socket_limit"
	}
	if s.maxSocketsPerIP > 0 && s.socketsByIP[addr] >= s.maxSocketsPerIP {
		return http.StatusTooManyRequests, "ip_socket_limit"
	}
	s.reservedSockets++
	s.socketsByIP[addr]++
	return 0, ""
}

func (s *Server) releaseReservedSocket(addr string) {
	s.mu.Lock()
	s.reservedSockets--
	s.decrementSocketIPLocked(addr)
	s.mu.Unlock()
}

func (s *Server) checkHostCapacity(addr string) (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.maxHosts > 0 && len(s.hosts) >= s.maxHosts {
		return http.StatusServiceUnavailable, "host_limit"
	}
	if s.maxHostsPerIP > 0 && s.hostsByIP[addr] >= s.maxHostsPerIP {
		return http.StatusTooManyRequests, "ip_host_limit"
	}
	return 0, ""
}

func (s *Server) spareCapReasonLocked(addr string) string {
	if s.maxTotalSockets > 0 && len(s.sockets)+s.reservedSockets >= s.maxTotalSockets {
		return "socket_limit"
	}
	if s.maxSocketsPerIP > 0 && s.socketsByIP[addr] >= s.maxSocketsPerIP {
		return "ip_socket_limit"
	}
	if s.maxPendingLinks > 0 && len(s.pending) >= s.maxPendingLinks {
		return "pending_limit"
	}
	return ""
}

func (s *Server) pendingFullForHost(id string) bool {
	if s.maxPendingLinks <= 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hosts[id]
	return h != nil && h.spare == nil && len(s.pending) >= s.maxPendingLinks
}

func (s *Server) accept(w http.ResponseWriter, r *http.Request, addr, route string, limit int) *socket {
	s.mu.Lock()
	status, reason := s.reserveSocketLocked(addr)
	s.mu.Unlock()
	if status != 0 {
		s.logger.Warn("relay.socket_rejected", "route", route, "reason", reason)
		http.Error(w, http.StatusText(status), status)
		return nil
	}
	return s.upgradeReserved(w, r, addr, limit)
}

func (s *Server) upgradeReserved(w http.ResponseWriter, r *http.Request, addr string, limit int) *socket {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.releaseReservedSocket(addr)
		return nil
	}
	// Clear any HTTP server read/write deadlines before WebSocket loops start;
	// newSocket sets the WebSocket silence read deadline immediately.
	_ = conn.SetReadDeadline(time.Time{})
	_ = conn.SetWriteDeadline(time.Time{})
	s.mu.Lock()
	s.pendingSocketAddr[conn] = addr
	s.mu.Unlock()
	return s.newSocket(conn, limit)
}

func (s *Server) rateLimitedAddr(w http.ResponseWriter, addr string, dials *limiter, route string) bool {
	if dials.allow(addr, time.Now()) {
		return false
	}
	s.logger.Warn("relay.rate_limited", "route", route)
	http.Error(w, "rate limited", http.StatusTooManyRequests)
	return true
}

// handleHost runs one host control link: challenge, proof, then announcing
// phones until the link ends.
func (s *Server) handleHost(w http.ResponseWriter, r *http.Request) {
	addr := clientAddress(r, s.trustedProxies)
	if s.rateLimitedAddr(w, addr, s.hostDials, "host") {
		return
	}
	if status, reason := s.checkHostCapacity(addr); status != 0 {
		s.logger.Warn("relay.host_rejected", "reason", reason)
		http.Error(w, http.StatusText(status), status)
		return
	}
	control := s.accept(w, r, addr, "host", maxControlBytes)
	if control == nil {
		return
	}
	// A fresh relay key per link means a proof recorded on one link is
	// worthless on any other.
	relayPrivate := randomBytes(curve25519.ScalarSize)
	relayPublic, err := curve25519.X25519(relayPrivate, curve25519.Basepoint)
	if err != nil {
		control.close(websocket.CloseInternalServerErr)
		return
	}
	nonce := randomBytes(24)
	if err := control.writeJSON(controlMessage{
		Type:     "challenge",
		RelayKey: base64.RawURLEncoding.EncodeToString(relayPublic),
		Nonce:    base64.RawURLEncoding.EncodeToString(nonce),
	}); err != nil {
		control.close(websocket.CloseGoingAway)
		return
	}

	timer := time.NewTimer(s.helloTimeout)
	defer timer.Stop()
	var hello controlMessage
	select {
	case m, ok := <-control.messages:
		if !ok {
			return
		}
		_ = json.Unmarshal(m.data, &hello)
	case <-timer.C:
	}
	hostKey, keyErr := base64.RawURLEncoding.DecodeString(hello.HostKey)
	proof, proofErr := base64.RawURLEncoding.DecodeString(hello.Proof)
	if hello.Type != "hello" || keyErr != nil || proofErr != nil ||
		!verifyHostProof(relayPrivate, nonce, hostKey, proof) {
		s.logger.Warn("relay.host_rejected", "reason", "bad_proof")
		_ = control.writeJSON(controlMessage{Type: "error", Code: "BAD_PROOF"})
		control.close(websocket.ClosePolicyViolation)
		return
	}

	h := &host{id: hostID(hostKey), clientAddr: addr, control: control, spares: hello.Spares}
	s.mu.Lock()
	previous := s.hosts[h.id]
	if previous == nil {
		if s.maxHosts > 0 && len(s.hosts) >= s.maxHosts {
			s.mu.Unlock()
			s.logger.Warn("relay.host_rejected", "reason", "host_limit")
			_ = control.writeJSON(controlMessage{Type: "error", Code: "OVER_CAPACITY"})
			control.close(websocket.CloseTryAgainLater)
			return
		}
		if s.maxHostsPerIP > 0 && s.hostsByIP[addr] >= s.maxHostsPerIP {
			s.mu.Unlock()
			s.logger.Warn("relay.host_rejected", "reason", "ip_host_limit")
			_ = control.writeJSON(controlMessage{Type: "error", Code: "OVER_CAPACITY"})
			control.close(websocket.CloseTryAgainLater)
			return
		}
	} else if previous.clientAddr != addr && s.maxHostsPerIP > 0 && s.hostsByIP[addr] >= s.maxHostsPerIP {
		s.mu.Unlock()
		s.logger.Warn("relay.host_rejected", "reason", "ip_host_limit")
		_ = control.writeJSON(controlMessage{Type: "error", Code: "OVER_CAPACITY"})
		control.close(websocket.CloseTryAgainLater)
		return
	}
	var prevSpare *socket
	if previous != nil {
		if previous.counted {
			s.decrementHostIPLocked(previous.clientAddr)
			previous.counted = false
		}
		prevSpare = previous.spare
		previous.spare = nil
	}
	h.counted = true
	s.hosts[h.id] = h
	s.hostsByIP[addr]++
	s.mu.Unlock()
	if previous != nil {
		previous.control.close(closeReplacedHost)
	}
	if prevSpare != nil {
		prevSpare.close(websocket.CloseGoingAway)
	}
	if err := control.writeJSON(controlMessage{Type: "ready"}); err != nil {
		control.close(websocket.CloseGoingAway)
	}
	s.logger.Info("relay.host_online", "host_id", h.id, "replaced", previous != nil, "spares", h.spares)
	if h.spares {
		go s.offerSpare(h)
	}

	// The host sends nothing after its hello; reading keeps pings, pongs and
	// the close handshake moving.
	for range control.messages {
	}
	s.mu.Lock()
	if s.hosts[h.id] == h {
		delete(s.hosts, h.id)
	}
	if h.counted {
		s.decrementHostIPLocked(h.clientAddr)
		h.counted = false
	}
	spare := h.spare
	h.spare = nil
	s.mu.Unlock()
	if spare != nil {
		spare.close(websocket.CloseGoingAway)
	}
	s.logger.Info("relay.host_offline", "host_id", h.id)
}

// offerSpare asks a host that offered spares to dial one more data socket
// and holds it for the next phone. It is offered again when that phone takes
// it or when it dies, so a host keeps at most one.
func (s *Server) offerSpare(h *host) {
	connID := hex.EncodeToString(randomBytes(16))
	link := &pendingLink{
		ticket: base64.RawURLEncoding.EncodeToString(randomBytes(32)),
		data:   make(chan *socket),
		gone:   make(chan struct{}),
	}
	s.mu.Lock()
	if s.hosts[h.id] != h || h.spare != nil {
		s.mu.Unlock()
		return
	}
	if reason := s.spareCapReasonLocked(h.clientAddr); reason != "" {
		s.mu.Unlock()
		s.logger.Warn("relay.spare_skipped", "host_id", h.id, "reason", reason)
		return
	}
	s.pending[connID] = link
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, connID)
		s.mu.Unlock()
		close(link.gone)
	}()
	if err := h.control.writeJSON(controlMessage{Type: "spare", Conn: connID, Ticket: link.ticket}); err != nil {
		return
	}
	timer := time.NewTimer(s.openTimeout)
	defer timer.Stop()
	var data *socket
	select {
	case data = <-link.data:
		if data == nil {
			return
		}
	case <-timer.C:
		// A host that was slow once may be quick later: ask again, slowly.
		go s.offerSpareAfter(h, spareRetryDelay)
		return
	case <-h.control.closing:
		return
	}
	s.mu.Lock()
	if s.hosts[h.id] != h || h.spare != nil {
		s.mu.Unlock()
		data.close(websocket.CloseGoingAway)
		return
	}
	h.spare = data
	s.mu.Unlock()
	go s.watchSpare(h, data)
}

// watchSpare offers a new spare when an unused one dies.
func (s *Server) watchSpare(h *host, data *socket) {
	<-data.closing
	s.mu.Lock()
	unused := h.spare == data
	if unused {
		h.spare = nil
	}
	s.mu.Unlock()
	if unused {
		s.offerSpareAfter(h, time.Second)
	}
}

// spareRetryDelay spaces the offers to a host that let one time out.
const spareRetryDelay = 30 * time.Second

func (s *Server) offerSpareAfter(h *host, delay time.Duration) {
	select {
	case <-time.After(delay):
		s.offerSpare(h)
	case <-h.control.closing:
	}
}

// handleHostData accepts the data socket a host dials for one announced phone.
// The match happens before the upgrade so an unknown or used ticket costs no
// WebSocket.
func (s *Server) handleHostData(w http.ResponseWriter, r *http.Request) {
	connID := r.PathValue("conn")
	ticket := r.URL.Query().Get("ticket")
	addr := clientAddress(r, s.trustedProxies)
	s.mu.Lock()
	link := s.pending[connID]
	if link == nil || subtle.ConstantTimeCompare([]byte(ticket), []byte(link.ticket)) != 1 {
		s.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	delete(s.pending, connID)
	if status, reason := s.reserveSocketLocked(addr); status != 0 {
		s.mu.Unlock()
		s.logger.Warn("relay.socket_rejected", "route", "host_data", "reason", reason)
		http.Error(w, http.StatusText(status), status)
		select {
		case link.data <- nil:
		case <-link.gone:
		}
		return
	}
	s.mu.Unlock()

	data := s.upgradeReserved(w, r, addr, MaxMessageBytes)
	if data == nil {
		select {
		case link.data <- nil:
		case <-link.gone:
		}
		return
	}
	select {
	case link.data <- data:
	case <-link.gone:
		data.close(websocket.CloseGoingAway)
	}
}

// handleConnect runs one phone link from dial to the end of its splice.
func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	addr := clientAddress(r, s.trustedProxies)
	if s.rateLimitedAddr(w, addr, s.phoneDials, "connect") {
		return
	}
	id := r.PathValue("host_id")
	if s.pendingFullForHost(id) {
		s.logger.Warn("relay.phone_rejected", "host_id", id, "reason", "pending_limit")
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return
	}
	phone := s.accept(w, r, addr, "connect", MaxMessageBytes)
	if phone == nil {
		return
	}

	connID := hex.EncodeToString(randomBytes(16))
	link := &pendingLink{
		ticket: base64.RawURLEncoding.EncodeToString(randomBytes(32)),
		data:   make(chan *socket),
		gone:   make(chan struct{}),
	}
	s.mu.Lock()
	h := s.hosts[id]
	switch {
	case h == nil:
		s.mu.Unlock()
		phone.close(CloseHostOffline)
		return
	case s.links[id] >= MaxLinksPerHost:
		s.mu.Unlock()
		s.logger.Warn("relay.phone_rejected", "host_id", id, "reason", "link_limit")
		phone.close(CloseRateLimited)
		return
	}
	spare := h.spare
	if spare == nil && s.maxPendingLinks > 0 && len(s.pending) >= s.maxPendingLinks {
		s.mu.Unlock()
		s.logger.Warn("relay.phone_rejected", "host_id", id, "reason", "pending_limit")
		phone.close(CloseRateLimited)
		return
	}
	s.links[id]++
	h.spare = nil
	if spare == nil {
		s.pending[connID] = link
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, connID)
		if s.links[id]--; s.links[id] <= 0 {
			delete(s.links, id)
		}
		s.mu.Unlock()
	}()

	if spare != nil {
		close(link.gone)
		go s.offerSpare(h)
		s.splice(id, connID, phone, spare, nil)
		return
	}
	data, held := s.awaitData(h, phone, connID, link)
	s.mu.Lock()
	delete(s.pending, connID)
	s.mu.Unlock()
	close(link.gone)
	if data == nil {
		return
	}
	s.splice(id, connID, phone, data, held)
}

// awaitData announces the phone to its host and holds the phone's early
// messages until the host's data socket arrives.
func (s *Server) awaitData(h *host, phone *socket, connID string, link *pendingLink) (*socket, [][]byte) {
	if err := h.control.writeJSON(controlMessage{Type: "open", Conn: connID, Ticket: link.ticket}); err != nil {
		select {
		case <-h.control.closing:
			phone.close(CloseHostOffline)
		default:
			h.control.close(websocket.CloseGoingAway)
			phone.close(CloseHostSilent)
		}
		return nil, nil
	}
	timer := time.NewTimer(s.openTimeout)
	defer timer.Stop()
	held := [][]byte{}
	heldBytes := 0
	for {
		select {
		case data := <-link.data:
			if data == nil {
				phone.close(CloseRateLimited)
				return nil, nil
			}
			return data, held
		case <-h.control.closing:
			phone.close(CloseHostOffline)
			return nil, nil
		case m, ok := <-phone.messages:
			if !ok {
				return nil, nil
			}
			if m.kind != websocket.BinaryMessage {
				phone.close(websocket.CloseProtocolError)
				return nil, nil
			}
			heldBytes += len(m.data)
			if len(held) >= MaxPendingMessages || heldBytes > MaxPendingBytes {
				phone.close(CloseTooLarge)
				return nil, nil
			}
			held = append(held, m.data)
		case <-timer.C:
			s.logger.Info("relay.host_silent", "host_id", h.id, "conn", connID)
			phone.close(CloseHostSilent)
			h.control.startProbe(s.controlProbeTimeout)
			return nil, nil
		}
	}
}

func (s *Server) splice(hostID, connID string, phone, data *socket, held [][]byte) {
	started := time.Now()
	s.logger.Info("relay.splice_opened", "host_id", hostID, "conn", connID)
	var toHost int64
	for _, message := range held {
		if err := data.writeBinary(message); err != nil {
			phone.close(websocket.CloseGoingAway)
			data.close(websocket.CloseGoingAway)
			break
		}
		toHost += int64(len(message))
	}
	var toPhone atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		toPhone.Store(forward(data, phone))
	}()
	toHost += forward(phone, data)
	<-done
	s.logger.Info("relay.splice_closed",
		"host_id", hostID,
		"conn", connID,
		"bytes_to_host", toHost,
		"bytes_to_phone", toPhone.Load(),
		"phone_close_code", int(phone.closeCode.Load()),
		"host_close_code", int(data.closeCode.Load()),
		"duration_ms", time.Since(started).Milliseconds(),
	)
}

// forward copies binary messages from src to dst until src starts closing or
// ends, then closes dst with the code src closed with, and returns the bytes
// copied. Watching src.closing passes the code on without waiting for src's
// peer to finish the close handshake; src's reader discards from then on.
func forward(src, dst *socket) int64 {
	var copied int64
	for {
		select {
		case <-src.closing:
			dst.close(src.endCode())
			return copied
		case m, ok := <-src.messages:
			if !ok {
				dst.close(src.endCode())
				return copied
			}
			if m.kind != websocket.BinaryMessage {
				src.close(websocket.CloseProtocolError)
				continue
			}
			if err := dst.writeBinary(m.data); err != nil {
				src.close(websocket.CloseGoingAway)
				continue
			}
			copied += int64(len(m.data))
		}
	}
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}
