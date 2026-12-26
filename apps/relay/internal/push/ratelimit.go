package push

import (
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

// evictBatch bounds how many expired entries are popped from the tail per call
// so every allow call stays O(1) without scanning the map.
const evictBatch = 8

type keyCounter struct {
	key         string
	minute      time.Time
	minuteCount int
	day         time.Time
	dayCount    int
	prev        *keyCounter
	next        *keyCounter
}

// keyedLimiter enforces per-minute and optional per-day fixed-window limits per
// key with a hard entry cap and an intrusive LRU list for O(1) amortized
// expiration and eviction.
type keyedLimiter struct {
	perMinute  int
	perDay     int
	maxEntries int

	mu      sync.Mutex
	entries map[string]*keyCounter
	head    *keyCounter
	tail    *keyCounter
}

func newKeyedLimiter(perMinute, perDay, maxEntries int) *keyedLimiter {
	if maxEntries < 1 {
		maxEntries = MaxTrackedKeys
	}
	return &keyedLimiter{
		perMinute:  perMinute,
		perDay:     perDay,
		maxEntries: maxEntries,
		entries:    map[string]*keyCounter{},
	}
}

func (l *keyedLimiter) allow(key string, now time.Time) (bool, time.Duration) {
	now = now.UTC()
	minute := now.Truncate(time.Minute)
	day := now.Truncate(24 * time.Hour)
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.perMinute <= 0 {
		return false, minute.Add(time.Minute).Sub(now)
	}
	l.evictExpiredLocked(minute, day, evictBatch)

	e := l.entries[key]
	if e == nil {
		if len(l.entries) >= l.maxEntries && l.tail != nil {
			old := l.tail
			l.removeLocked(old)
			delete(l.entries, old.key)
		}
		e = &keyCounter{key: key, minute: minute, day: day}
		l.entries[key] = e
		l.pushFrontLocked(e)
	} else {
		l.moveToFrontLocked(e)
		if !e.minute.Equal(minute) {
			e.minute, e.minuteCount = minute, 0
		}
		if l.perDay > 0 && !e.day.Equal(day) {
			e.day, e.dayCount = day, 0
		}
	}

	if l.perDay > 0 && e.dayCount >= l.perDay {
		return false, day.Add(24 * time.Hour).Sub(now)
	}
	if e.minuteCount >= l.perMinute {
		return false, minute.Add(time.Minute).Sub(now)
	}
	e.minuteCount++
	if l.perDay > 0 {
		e.dayCount++
	}
	return true, 0
}

func (l *keyedLimiter) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

func (l *keyedLimiter) isExpired(e *keyCounter, minute, day time.Time) bool {
	if l.perDay > 0 {
		return e.day.Before(day)
	}
	return e.minute.Before(minute)
}

func (l *keyedLimiter) evictExpiredLocked(minute, day time.Time, limit int) {
	for swept := 0; swept < limit && l.tail != nil; swept++ {
		if !l.isExpired(l.tail, minute, day) {
			break
		}
		old := l.tail
		l.removeLocked(old)
		delete(l.entries, old.key)
	}
}

func (l *keyedLimiter) pushFrontLocked(e *keyCounter) {
	e.prev = nil
	e.next = l.head
	if l.head != nil {
		l.head.prev = e
	} else {
		l.tail = e
	}
	l.head = e
}

func (l *keyedLimiter) removeLocked(e *keyCounter) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		l.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		l.tail = e.prev
	}
	e.prev = nil
	e.next = nil
}

func (l *keyedLimiter) moveToFrontLocked(e *keyCounter) {
	if l.head == e {
		return
	}
	l.removeLocked(e)
	l.pushFrontLocked(e)
}

// minuteCounter enforces a single global fixed-minute rate limit in O(1) space.
type minuteCounter struct {
	perMinute int

	mu     sync.Mutex
	minute time.Time
	count  int
}

func newMinuteCounter(perMinute int) *minuteCounter {
	return &minuteCounter{perMinute: perMinute}
}

func (c *minuteCounter) allow(now time.Time) (bool, time.Duration) {
	now = now.UTC()
	minute := now.Truncate(time.Minute)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.perMinute <= 0 {
		return false, minute.Add(time.Minute).Sub(now)
	}
	if !c.minute.Equal(minute) {
		c.minute, c.count = minute, 0
	}
	if c.count >= c.perMinute {
		return false, minute.Add(time.Minute).Sub(now)
	}
	c.count++
	return true, 0
}

// defaultClientAddress extracts the canonical peer IP from r.RemoteAddr without
// trusting X-Forwarded-For, used when Options.ClientAddress is omitted.
func defaultClientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	return addr.Unmap().String()
}
