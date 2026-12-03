package localmodels

import (
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const (
	unloadReasonIdleTimeout = "idle_timeout"
	unloadReasonManual      = "manual"
	unloadReasonMakeRoom    = "make_room"
	unloadReasonError       = "error"
)

// modelLoadTiming retains Daemon-observed load timings and post-load
// concurrency probe durations for one loaded (or probing) local model.
type modelLoadTiming struct {
	loadedAt           time.Time
	loadDurationMs     *uint64
	loadBreakdown      *wire.LocalModelLoadBreakdown
	coldLoad           *bool
	concurrencyProbeMs *uint64
	// daemonMeasured is true when loadDurationMs was measured by the Daemon
	// rather than reported by upstream localmodels. Daemon-measured totals
	// include register_ms and post-load concurrency_probe_ms.
	daemonMeasured bool
	registerSynced bool
}

// loadTracker measures wall-clock phase durations across one ActionLoad run
// (both UI-triggered Act(ActionLoad) and chat-triggered EnsureLoaded).
type loadTracker struct {
	startedAt      time.Time
	launchedAt     time.Time
	currentPhase   string
	phaseEnteredAt time.Time
	prepareMs      uint64
	engineLoadMs   uint64
	touchVerifyMs  uint64
	warmMs         uint64
	registerMs     uint64
	sawPrepare     bool
	sawEngineLoad  bool
	sawTouchVerify bool
	sawWarm        bool
	sawRegister    bool
	coldLoad       bool
}

func newLoadTracker(startedAt time.Time) *loadTracker {
	return &loadTracker{
		startedAt:      startedAt,
		phaseEnteredAt: startedAt,
		coldLoad:       true,
	}
}

func (t *loadTracker) markLaunched(at time.Time) {
	if t == nil {
		return
	}
	t.launchedAt = at
	if t.currentPhase == "" {
		t.prepareMs += durationMs(at.Sub(t.startedAt))
		t.sawPrepare = true
		t.phaseEnteredAt = at
	}
}

func (t *loadTracker) enterPhase(phase string, at time.Time) {
	if t == nil || phase == "" || phase == t.currentPhase {
		return
	}
	elapsed := durationMs(at.Sub(t.phaseEnteredAt))
	if t.currentPhase == "" {
		t.prepareMs += elapsed
		t.sawPrepare = true
	} else {
		t.addPhaseDuration(t.currentPhase, elapsed)
	}
	t.currentPhase = phase
	t.phaseEnteredAt = at
}

func (t *loadTracker) addPhaseDuration(phase string, ms uint64) {
	switch phase {
	case "prepare":
		t.prepareMs += ms
		t.sawPrepare = true
	case "load", "engine_load":
		t.engineLoadMs += ms
		t.sawEngineLoad = true
	case "touch_verify", "verify_touch", "health_check":
		t.touchVerifyMs += ms
		t.sawTouchVerify = true
	case "warm":
		t.warmMs += ms
		t.sawWarm = true
	case "register":
		t.registerMs += ms
		t.sawRegister = true
	}
}

func (t *loadTracker) finish(at time.Time, final *libraryEvent) *modelLoadTiming {
	if t == nil {
		t = newLoadTracker(at)
	}
	elapsed := durationMs(at.Sub(t.phaseEnteredAt))
	if t.currentPhase != "" {
		t.addPhaseDuration(t.currentPhase, elapsed)
	} else {
		engineRef := t.launchedAt
		if engineRef.IsZero() {
			engineRef = t.startedAt
		}
		t.engineLoadMs += durationMs(at.Sub(engineRef))
		t.sawEngineLoad = true
	}

	daemonBreakdown := &wire.LocalModelLoadBreakdown{}
	if t.sawPrepare {
		v := min(t.prepareMs, maxWireInteger)
		daemonBreakdown.PrepareMs = &v
	}
	if t.sawEngineLoad {
		v := min(t.engineLoadMs, maxWireInteger)
		daemonBreakdown.EngineLoadMs = &v
	}
	if t.sawTouchVerify {
		v := min(t.touchVerifyMs, maxWireInteger)
		daemonBreakdown.TouchVerifyMs = &v
	}
	if t.sawWarm {
		v := min(t.warmMs, maxWireInteger)
		daemonBreakdown.WarmMs = &v
	}
	if t.sawRegister {
		v := min(t.registerMs, maxWireInteger)
		daemonBreakdown.RegisterMs = &v
	}
	daemonBreakdown = sanitizeLoadBreakdown(daemonBreakdown)

	timing := &modelLoadTiming{
		loadedAt: at.UTC(),
	}
	if final != nil {
		if ts := sanitizeTimestamp(final.LoadedAt); ts != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil {
				timing.loadedAt = parsed.UTC()
			}
		}
		if upstreamDur := counter(final.LoadDurationMs); upstreamDur != nil {
			timing.loadDurationMs = upstreamDur
			timing.daemonMeasured = false
		}
		if upstreamBreakdown := final.LoadBreakdownMs.wire(); upstreamBreakdown != nil {
			timing.loadBreakdown = upstreamBreakdown
		}
		if final.ColdLoad != nil {
			cold := *final.ColdLoad
			timing.coldLoad = &cold
		}
	}
	if timing.loadDurationMs == nil {
		dur := durationMs(at.Sub(t.startedAt))
		timing.loadDurationMs = &dur
		timing.daemonMeasured = true
	}
	if timing.loadBreakdown == nil {
		timing.loadBreakdown = daemonBreakdown
	}
	if timing.coldLoad == nil {
		cold := t.coldLoad
		timing.coldLoad = &cold
	}
	return timing
}

func durationMs(d time.Duration) uint64 {
	if d <= 0 {
		return 0
	}
	return min(uint64(d.Milliseconds()), maxWireInteger)
}

func (l *Library) setLastUnloadReason(id, reason string) {
	if id == "" || reason == "" {
		return
	}
	l.mu.Lock()
	l.lastUnloadReasons[id] = reason
	l.mu.Unlock()
}

func (l *Library) clearModelLifecycle(id string) {
	if id == "" {
		return
	}
	l.mu.Lock()
	delete(l.loadTimings, id)
	delete(l.lastUnloadReasons, id)
	l.mu.Unlock()
}

// recordConcurrencyProbeDurationLocked attaches the Daemon's post-load
// concurrency probe duration to a model's load timing record. Caller holds l.mu.
func (l *Library) recordConcurrencyProbeDurationLocked(modelID string, probeMs uint64) {
	if modelID == "" {
		return
	}
	clamped := min(probeMs, maxWireInteger)
	timing := l.loadTimings[modelID]
	if timing == nil {
		timing = &modelLoadTiming{loadedAt: l.now().UTC()}
		l.loadTimings[modelID] = timing
	}
	timing.concurrencyProbeMs = &clamped
	if timing.daemonMeasured && timing.loadDurationMs != nil {
		updated := min(*timing.loadDurationMs+clamped, maxWireInteger)
		timing.loadDurationMs = &updated
		timing.loadedAt = l.now().UTC()
	}
}

// syncLifecycleLocked reconciles per-model lifecycle maps against a fresh
// library snapshot. Caller holds l.mu.
func (l *Library) syncLifecycleLocked(snapshot wire.LocalModelsSnapshot, piSyncMs uint64, hasPiSync bool) {
	if !snapshot.Available {
		return
	}
	seen := make(map[string]struct{}, len(snapshot.Models))
	for _, model := range snapshot.Models {
		seen[model.ID] = struct{}{}
		switch model.State {
		case "loaded":
			delete(l.lastUnloadReasons, model.ID)
			if hasPiSync {
				if timing := l.loadTimings[model.ID]; timing != nil && timing.daemonMeasured && !timing.registerSynced {
					timing.registerSynced = true
					if timing.loadBreakdown == nil {
						timing.loadBreakdown = &wire.LocalModelLoadBreakdown{}
					}
					if timing.loadBreakdown.RegisterMs == nil {
						reg := min(piSyncMs, maxWireInteger)
						timing.loadBreakdown.RegisterMs = &reg
					}
				}
			}
		case "loading":
			delete(l.lastUnloadReasons, model.ID)
		case "absent":
			delete(l.lastUnloadReasons, model.ID)
			delete(l.loadTimings, model.ID)
		case "idle", "failed", "downloading":
			if _, probing := l.probes[model.ID]; !probing {
				delete(l.loadTimings, model.ID)
			}
		}
	}
	for id := range l.loadTimings {
		if _, ok := seen[id]; !ok {
			delete(l.loadTimings, id)
		}
	}
	for id := range l.lastUnloadReasons {
		if _, ok := seen[id]; !ok {
			delete(l.lastUnloadReasons, id)
		}
	}
}

// overlayLifecycleLocked projects Daemon load timings, idle auto-unload
// countdown state, active leases, and last unload reasons onto a cloned
// snapshot without mutating Library state. Upstream-reported values are
// preserved and augmented with Daemon-only fields such as concurrency_probe_ms
// and fresher local activity timestamps. Caller holds l.mu.
func (l *Library) overlayLifecycleLocked(snapshot *wire.LocalModelsSnapshot) {
	if snapshot == nil || !snapshot.Available {
		return
	}
	now := l.now().UTC()
	observedAt := now
	if parsed, err := time.Parse(time.RFC3339Nano, snapshot.ObservedAt); err == nil {
		observedAt = parsed.UTC()
	}

	var ttlSeconds *uint64
	if l.idleUnloadTTL > 0 {
		sec := uint64(max(int64(l.idleUnloadTTL.Round(time.Second)/time.Second), 1))
		ttlSeconds = &sec
	}

	for i := range snapshot.Models {
		model := &snapshot.Models[i]
		if model.State != "loaded" {
			model.LoadedAt = ""
			model.UptimeS = nil
			model.IdleUnloadSeconds = nil
			model.IdleRemainingSeconds = nil
			model.ActiveLeases = nil
			model.ConcurrencyProbe = nil
			if model.State == "idle" || model.State == "failed" {
				if model.LastUnloadReason == "" {
					if reason := l.lastUnloadReasons[model.ID]; reason != "" {
						model.LastUnloadReason = reason
					}
				}
			} else {
				model.LastUnloadReason = ""
			}
			continue
		}

		model.LastUnloadReason = ""
		timing := l.loadTimings[model.ID]
		if model.LoadedAt == "" && timing != nil && !timing.loadedAt.IsZero() {
			model.LoadedAt = timing.loadedAt.UTC().Format(time.RFC3339Nano)
		}
		if model.UptimeS == nil && model.LoadedAt != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, model.LoadedAt); err == nil {
				ref := now
				if parsed.After(ref) && !observedAt.Before(parsed) {
					ref = observedAt
				}
				uptime := uint64(0)
				if diff := ref.Sub(parsed); diff > 0 {
					uptime = min(uint64(diff/time.Second), maxWireInteger)
				}
				model.UptimeS = &uptime
			}
		}
		if model.LoadDurationMs == nil && timing != nil && timing.loadDurationMs != nil {
			v := *timing.loadDurationMs
			model.LoadDurationMs = &v
		}
		if timing != nil {
			if model.LoadBreakdownMs == nil && timing.loadBreakdown != nil {
				model.LoadBreakdownMs = cloneLoadBreakdown(timing.loadBreakdown)
			}
			if timing.concurrencyProbeMs != nil {
				breakdown := cloneLoadBreakdown(model.LoadBreakdownMs)
				if breakdown == nil {
					breakdown = &wire.LocalModelLoadBreakdown{}
				}
				if breakdown.ConcurrencyProbeMs == nil {
					v := *timing.concurrencyProbeMs
					breakdown.ConcurrencyProbeMs = &v
				}
				model.LoadBreakdownMs = breakdown
			}
			if model.ColdLoad == nil && timing.coldLoad != nil {
				v := *timing.coldLoad
				model.ColdLoad = &v
			}
		}

		act := l.activity[model.ID]
		leases := uint64(0)
		if act != nil && act.activeLeases > 0 {
			leases = min(uint64(act.activeLeases), maxWireInteger)
		}
		model.ActiveLeases = &leases
		if act != nil && !act.lastUsedAt.IsZero() {
			useAct := true
			if model.LastUsedAt != "" {
				if parsed, err := time.Parse(time.RFC3339Nano, model.LastUsedAt); err == nil && parsed.After(act.lastUsedAt) {
					useAct = false
				}
			}
			if useAct {
				model.LastUsedAt = act.lastUsedAt.UTC().Format(time.RFC3339Nano)
			}
		}
		if ttlSeconds != nil {
			ttl := *ttlSeconds
			model.IdleUnloadSeconds = &ttl
			if leases == 0 && act != nil && !act.lastUsedAt.IsZero() {
				remaining := l.idleUnloadTTL - now.Sub(act.lastUsedAt)
				remSec := uint64(0)
				if remaining > 0 {
					remSec = min(uint64(remaining/time.Second), maxWireInteger)
				}
				model.IdleRemainingSeconds = &remSec
			} else {
				model.IdleRemainingSeconds = nil
			}
		} else {
			model.IdleUnloadSeconds = nil
			model.IdleRemainingSeconds = nil
		}
	}
}
