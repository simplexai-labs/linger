package relay

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// defaultMaxRateLimitEntries bounds memory for per-IP rate-limit buckets.
const defaultMaxRateLimitEntries = 65536

// limiter is a bounded-memory token bucket per client address that refills
// perMinute tokens each minute up to a burst of perMinute. Entries sit in an
// intrusive LRU doubly-linked list so lookups, promotions, and evictions are
// O(1) without full-table scans under the mutex.
type limiter struct {
	perMinute  float64
	maxEntries int

	mu      sync.Mutex
	buckets map[string]*bucket
	head    *bucket // most recently used
	tail    *bucket // least recently used
}

type bucket struct {
	key     string
	tokens  float64
	updated time.Time
	prev    *bucket
	next    *bucket
}

func newLimiter(perMinute, maxEntries int) *limiter {
	if maxEntries <= 0 {
		maxEntries = defaultMaxRateLimitEntries
	}
	return &limiter{
		perMinute:  float64(perMinute),
		maxEntries: maxEntries,
		buckets:    map[string]*bucket{},
	}
}

func (l *limiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if b, ok := l.buckets[key]; ok {
		l.moveToFront(b)
		if elapsed := now.Sub(b.updated); elapsed > 0 {
			b.tokens = min(l.perMinute, b.tokens+elapsed.Minutes()*l.perMinute)
			b.updated = now
		}
		if b.tokens < 1 {
			return false
		}
		b.tokens--
		return true
	}

	// Reclaim one expired tail entry opportunistically in O(1) so idle memory
	// shrinks after bursts without ever scanning the map.
	if l.tail != nil && now.Sub(l.tail.updated) >= time.Minute {
		l.remove(l.tail)
	}
	for len(l.buckets) >= l.maxEntries && l.tail != nil {
		l.remove(l.tail)
	}

	b := &bucket{key: key, tokens: l.perMinute, updated: now}
	l.buckets[key] = b
	l.pushFront(b)
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (l *limiter) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}

func (l *limiter) pushFront(b *bucket) {
	b.prev = nil
	b.next = l.head
	if l.head != nil {
		l.head.prev = b
	} else {
		l.tail = b
	}
	l.head = b
}

func (l *limiter) moveToFront(b *bucket) {
	if l.head == b {
		return
	}
	if b.prev != nil {
		b.prev.next = b.next
	}
	if b.next != nil {
		b.next.prev = b.prev
	} else {
		l.tail = b.prev
	}
	b.prev = nil
	b.next = l.head
	if l.head != nil {
		l.head.prev = b
	} else {
		l.tail = b
	}
	l.head = b
}

func (l *limiter) remove(b *bucket) {
	if b.prev != nil {
		b.prev.next = b.next
	} else {
		l.head = b.next
	}
	if b.next != nil {
		b.next.prev = b.prev
	} else {
		l.tail = b.prev
	}
	b.prev = nil
	b.next = nil
	delete(l.buckets, b.key)
}

// clientAddress returns the address rate limits apply to. X-Forwarded-For is
// read right to left, and only while each hop is a trusted proxy, so a client
// cannot pick its own key by sending the header itself.
func clientAddress(r *http.Request, trusted []netip.Prefix) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	addr = addr.Unmap()
	hops := []string{}
	for _, value := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(value, ",")...)
	}
	for i := len(hops) - 1; i >= 0 && isTrusted(addr, trusted); i-- {
		hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		addr = hop.Unmap()
	}
	return addr.String()
}

func isTrusted(addr netip.Addr, trusted []netip.Prefix) bool {
	for _, prefix := range trusted {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// ClientAddress is the rate-limit key the Relay uses for a request, so the
// Push Service limits clients the same way.
func (s *Server) ClientAddress(r *http.Request) string {
	return clientAddress(r, s.trustedProxies)
}
