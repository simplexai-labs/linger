package mobilegateway

import (
	"context"
	"math/rand/v2"
	"net"
	"slices"
	"strings"
	"time"
)

const (
	defaultRelayMonitorInterval = time.Second
	defaultRelayWakeThreshold   = 3 * time.Second
	defaultRelayBackoffBase     = 500 * time.Millisecond
	defaultRelayBackoffCap      = 10 * time.Second
	defaultRelayDialWindow      = time.Minute
	// defaultRelayMaxDialsPerWindow stays strictly below the Relay's 10 host
	// dials/minute limit across every sliding 60-second window (including the
	// initial dial and wake/network nudges).
	defaultRelayMaxDialsPerWindow = 9
	relayRateLimitPenaltyAttempt  = 5
)

func (g *Gateway) now() time.Time {
	if g.clock != nil {
		return g.clock()
	}
	return time.Now()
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

func elapsedSinceDeltas(monoDelta, wallDelta time.Duration) time.Duration {
	if wallDelta > monoDelta {
		return wallDelta
	}
	return monoDelta
}

// elapsedSince returns the larger of monotonic and wall-clock elapsed time
// between earlier and now so monotonic-clock freeze during macOS/Linux sleep
// still ages out pre-sleep timestamps while ignoring backward NTP steps.
func elapsedSince(earlier, now time.Time) time.Duration {
	return elapsedSinceDeltas(now.Sub(earlier), now.Round(0).Sub(earlier.Round(0)))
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
// changes while at least one Relay link is active, nudging links so half-open
// sockets probe promptly and backoff/budget sleeps break immediately once
// connectivity returns.
func (g *Gateway) monitorRelays(ctx context.Context) {
	ticker := time.NewTicker(g.relayMonitorInterval)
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
		woke := detectWakeJump(prevTime, curTime, g.relayWakeThreshold)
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
