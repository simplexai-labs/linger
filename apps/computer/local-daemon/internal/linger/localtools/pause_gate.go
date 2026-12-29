package localtools

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

const defaultMaxPauseBudget = 10 * time.Minute

var (
	errPauseBudgetExceeded = codedError("COMPUTER_USER_TOOK_OVER", "user pause exceeded the maximum 10-minute takeover budget")
	errPauseUnavailable    = codedError("COMPUTER_PAUSE_UNAVAILABLE", "pause is unavailable for this operation")
)

// pauseGate coordinates lock-free tool-boundary suspension when the user clicks
// Pause in the macOS floating PiP panel. It uses only a leaf mutex that never
// calls external callbacks or acquires other daemon locks, and releases its
// mutex before blocking in Wait.
type pauseGate struct {
	mu             sync.Mutex
	paused         bool
	takeoverFrozen bool
	closed         bool
	resumedCh      chan struct{}
	stateCh        chan struct{}
	pausedAt       time.Time
	totalPaused    time.Duration
	maxPause       time.Duration
	now            func() time.Time
	revision       atomic.Uint64
}

func newPauseGate(maxPause time.Duration) *pauseGate {
	if maxPause <= 0 {
		maxPause = defaultMaxPauseBudget
	}
	return &pauseGate{
		stateCh:  make(chan struct{}),
		maxPause: maxPause,
		now:      time.Now,
	}
}

func (g *pauseGate) IsPaused() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	paused := g.paused && !g.closed
	g.mu.Unlock()
	return paused
}

// Revision increments every time the user resumes from a pause, allowing
// callers to detect that the window state may have changed during takeover.
func (g *pauseGate) Revision() uint64 {
	if g == nil {
		return 0
	}
	return g.revision.Load()
}

// State returns whether the gate is currently paused, the remaining cumulative
// pause budget, and whether the gate has been closed.
func (g *pauseGate) State() (paused bool, remaining time.Duration, closed bool) {
	if g == nil {
		return false, 0, true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false, 0, true
	}
	return g.paused, g.remainingLocked(g.now()), false
}

func (g *pauseGate) remainingLocked(now time.Time) time.Duration {
	elapsed := time.Duration(0)
	if g.paused && !g.takeoverFrozen && !g.pausedAt.IsZero() && now.After(g.pausedAt) {
		elapsed = now.Sub(g.pausedAt)
	}
	rem := g.maxPause - g.totalPaused - elapsed
	if rem < 0 {
		return 0
	}
	return rem
}

// TrySetPaused transitions the pause state and returns the resulting paused
// flag and remaining cumulative pause budget. Pausing when the gate is closed
// returns errPauseUnavailable; pausing with no remaining budget returns
// errPauseBudgetExceeded without entering the paused state.
func (g *pauseGate) TrySetPaused(paused bool) (bool, time.Duration, error) {
	nowPaused, _, rem, err := g.TrySetPausedDetailed(paused)
	return nowPaused, rem, err
}

// TrySetPausedDetailed transitions the pause state and atomically reports both
// the resulting paused state and whether the gate was already paused before
// this call, allowing callers (such as observe->takeover upgrade) to decide
// rollback safely without a TOCTOU race against concurrent pause/resume calls.
func (g *pauseGate) TrySetPausedDetailed(paused bool) (nowPaused, wasPaused bool, remaining time.Duration, err error) {
	if g == nil {
		return false, false, 0, errPauseUnavailable
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return false, false, 0, errPauseUnavailable
	}
	wasPaused = g.paused
	now := g.now()
	if g.paused == paused {
		rem := g.remainingLocked(now)
		g.mu.Unlock()
		return paused, wasPaused, rem, nil
	}
	if paused {
		rem := g.remainingLocked(now)
		if rem <= 0 {
			g.mu.Unlock()
			return false, wasPaused, 0, errPauseBudgetExceeded
		}
		g.paused = true
		if !g.takeoverFrozen {
			g.pausedAt = now
		}
		g.resumedCh = make(chan struct{})
	} else {
		if !g.takeoverFrozen && !g.pausedAt.IsZero() && now.After(g.pausedAt) {
			g.totalPaused += now.Sub(g.pausedAt)
		}
		g.pausedAt = time.Time{}
		g.paused = false
		g.takeoverFrozen = false
		g.revision.Add(1)
		if g.resumedCh != nil {
			close(g.resumedCh)
			g.resumedCh = nil
		}
	}
	rem := g.remainingLocked(now)
	oldState := g.stateCh
	g.stateCh = make(chan struct{})
	g.mu.Unlock()
	if oldState != nil {
		close(oldState)
	}
	return paused, wasPaused, rem, nil
}

// SetTakeoverFrozen freezes or unfreezes the 10-minute observe-pause countdown
// while a controlled takeover lease owns the session (which enforces its own
// idle and disconnect limits). Freezing accrues elapsed observe-pause time up
// to now and suspends budget drain until unfrozen or resumed.
func (g *pauseGate) SetTakeoverFrozen(frozen bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.closed || g.takeoverFrozen == frozen {
		g.mu.Unlock()
		return
	}
	now := g.now()
	if frozen {
		if g.paused && !g.pausedAt.IsZero() && now.After(g.pausedAt) {
			g.totalPaused += now.Sub(g.pausedAt)
		}
		g.pausedAt = time.Time{}
		g.takeoverFrozen = true
	} else {
		g.takeoverFrozen = false
		if g.paused {
			g.pausedAt = now
		}
	}
	oldState := g.stateCh
	g.stateCh = make(chan struct{})
	g.mu.Unlock()
	if oldState != nil {
		close(oldState)
	}
}

// BumpRevision advances the revision counter so callers invalidate cached
// snapshots after an interactive takeover even when pause state stays unchanged.
func (g *pauseGate) BumpRevision() uint64 {
	if g == nil {
		return 0
	}
	return g.revision.Add(1)
}

// SetPaused toggles the pause state and wakes waiters or budget trackers.
func (g *pauseGate) SetPaused(paused bool) {
	if g == nil {
		return
	}
	_, _, _ = g.TrySetPaused(paused)
}

// Close releases all blocked waiters and stops future pauses.
func (g *pauseGate) Close() {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.closed = true
	g.paused = false
	g.takeoverFrozen = false
	resumedCh := g.resumedCh
	g.resumedCh = nil
	stateCh := g.stateCh
	g.stateCh = nil
	g.mu.Unlock()
	if resumedCh != nil {
		close(resumedCh)
	}
	if stateCh != nil {
		close(stateCh)
	}
}

func (g *pauseGate) snapshotState() (paused bool, frozen bool, closed bool, stateCh chan struct{}) {
	g.mu.Lock()
	paused = g.paused
	frozen = g.takeoverFrozen
	closed = g.closed
	stateCh = g.stateCh
	g.mu.Unlock()
	return paused, frozen, closed, stateCh
}

// Wait blocks without holding any locks while the gate is paused. It returns
// resumed=true when the user clicked Resume (so the caller can refresh window
// snapshots and invalidate pre-pause tokens), or an error if ctx cancels or
// the cumulative pause budget expires.
func (g *pauseGate) Wait(ctx context.Context) (time.Duration, bool, error) {
	if g == nil {
		return 0, false, nil
	}
	var waited time.Duration
	resumedAny := false
	for {
		g.mu.Lock()
		if g.closed || !g.paused {
			g.mu.Unlock()
			return waited, resumedAny, nil
		}
		ch := g.resumedCh
		stateCh := g.stateCh
		frozen := g.takeoverFrozen
		now := g.now()
		remaining := g.remainingLocked(now)
		g.mu.Unlock()

		start := g.now()
		if frozen {
			select {
			case <-ch:
				if d := g.now().Sub(start); d > 0 {
					waited += d
				}
				g.mu.Lock()
				closed := g.closed
				g.mu.Unlock()
				if closed {
					if err := ctx.Err(); err != nil {
						return waited, false, err
					}
					return waited, false, nil
				}
				resumedAny = true
			case <-stateCh:
				if d := g.now().Sub(start); d > 0 {
					waited += d
				}
			case <-ctx.Done():
				if d := g.now().Sub(start); d > 0 {
					waited += d
				}
				return waited, false, ctx.Err()
			}
			continue
		}

		if remaining <= 0 {
			return waited, false, errPauseBudgetExceeded
		}
		timer := time.NewTimer(remaining)
		select {
		case <-ch:
			timer.Stop()
			if d := g.now().Sub(start); d > 0 {
				waited += d
			}
			g.mu.Lock()
			closed := g.closed
			g.mu.Unlock()
			if closed {
				if err := ctx.Err(); err != nil {
					return waited, false, err
				}
				return waited, false, nil
			}
			resumedAny = true
		case <-stateCh:
			timer.Stop()
			if d := g.now().Sub(start); d > 0 {
				waited += d
			}
		case <-ctx.Done():
			timer.Stop()
			if d := g.now().Sub(start); d > 0 {
				waited += d
			}
			return waited, false, ctx.Err()
		case <-timer.C:
			if d := g.now().Sub(start); d > 0 {
				waited += d
			}
			return waited, false, errPauseBudgetExceeded
		}
	}
}

type pauseBudgetTimer interface {
	Chan() <-chan time.Time
	Stop() bool
}

type realPauseBudgetTimer struct {
	t *time.Timer
}

func (r realPauseBudgetTimer) Chan() <-chan time.Time { return r.t.C }
func (r realPauseBudgetTimer) Stop() bool             { return r.t.Stop() }

type pauseBudgetClock struct {
	now         func() time.Time
	newTimer    func(time.Duration) pauseBudgetTimer
	onStepArmed func(paused bool, limit time.Duration)
}

func defaultPauseBudgetClock() pauseBudgetClock {
	return pauseBudgetClock{
		now: time.Now,
		newTimer: func(d time.Duration) pauseBudgetTimer {
			return realPauseBudgetTimer{t: time.NewTimer(d)}
		},
	}
}

type pauseBudgetContext struct {
	context.Context
	mu              sync.Mutex
	activeDeadline  time.Time
	activeRemaining time.Duration
	paused          bool
	now             func() time.Time
}

func (c *pauseBudgetContext) Err() error {
	err := c.Context.Err()
	if err == nil {
		return nil
	}
	if errors.Is(context.Cause(c.Context), context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return err
}

func (c *pauseBudgetContext) Deadline() (time.Time, bool) {
	c.mu.Lock()
	paused := c.paused
	rem := c.activeRemaining
	activeDL := c.activeDeadline
	nowFn := c.now
	c.mu.Unlock()

	if nowFn == nil {
		nowFn = time.Now
	}
	var computed time.Time
	if paused {
		computed = nowFn().Add(rem)
	} else {
		computed = activeDL
	}
	if parentDL, ok := c.Context.Deadline(); ok && parentDL.Before(computed) {
		return parentDL, true
	}
	return computed, true
}

// pauseAwareBudgetContext enforces activeBudget only while gate is unpaused and
// allows cumulative pauses up to maxPause (default 10 minutes) without killing
// an in-flight ui_exec sandbox. When gate is nil it falls back to
// context.WithTimeout with zero extra goroutines.
func pauseAwareBudgetContext(parent context.Context, activeBudget, maxPause time.Duration, gate *pauseGate) (context.Context, context.CancelFunc) {
	return pauseAwareBudgetContextWithClock(parent, activeBudget, maxPause, gate, defaultPauseBudgetClock())
}

func pauseAwareBudgetContextWithClock(parent context.Context, activeBudget, maxPause time.Duration, gate *pauseGate, clk pauseBudgetClock) (context.Context, context.CancelFunc) {
	if gate == nil {
		return context.WithTimeout(parent, activeBudget)
	}
	if maxPause <= 0 {
		maxPause = defaultMaxPauseBudget
	}
	if clk.now == nil {
		clk.now = time.Now
	}
	if clk.newTimer == nil {
		clk.newTimer = defaultPauseBudgetClock().newTimer
	}
	base, cancelCause := context.WithCancelCause(parent)
	now := clk.now()
	pctx := &pauseBudgetContext{
		Context:         base,
		activeDeadline:  now.Add(activeBudget),
		activeRemaining: activeBudget,
		now:             clk.now,
	}
	done := make(chan struct{})
	var stopOnce sync.Once
	cancel := func() {
		stopOnce.Do(func() {
			cancelCause(context.Canceled)
			close(done)
		})
	}
	go func() {
		remActive := activeBudget
		remPause := maxPause
		for {
			paused, frozen, closed, stateCh := gate.snapshotState()
			if closed {
				paused = false
				frozen = false
			}
			stepStart := clk.now()
			pctx.mu.Lock()
			pctx.paused = paused
			pctx.activeRemaining = remActive
			if !paused {
				pctx.activeDeadline = stepStart.Add(remActive)
			}
			pctx.mu.Unlock()

			// While a controlled takeover lease owns the session, pauseGate's
			// observe-pause countdown is frozen so a long takeover cannot kill
			// the suspended ui_exec sandbox (takeover enforces its own idle /
			// disconnect limits).
			if paused && frozen {
				if clk.onStepArmed != nil {
					clk.onStepArmed(true, 0)
				}
				if stateCh == nil {
					select {
					case <-done:
						return
					case <-base.Done():
						return
					}
				}
				select {
				case <-done:
					return
				case <-base.Done():
					return
				case <-stateCh:
					continue
				}
			}

			limit := remActive
			timeoutErr := context.DeadlineExceeded
			if paused {
				limit = remPause
				timeoutErr = errPauseBudgetExceeded
			}
			if limit <= 0 {
				cancelCause(timeoutErr)
				return
			}
			timer := clk.newTimer(limit)
			if clk.onStepArmed != nil {
				clk.onStepArmed(paused, limit)
			}
			if stateCh == nil {
				select {
				case <-timer.Chan():
					cancelCause(timeoutErr)
					return
				case <-done:
					timer.Stop()
					return
				case <-base.Done():
					timer.Stop()
					return
				}
			}
			select {
			case <-timer.Chan():
				cancelCause(timeoutErr)
				return
			case <-done:
				timer.Stop()
				return
			case <-base.Done():
				timer.Stop()
				return
			case <-stateCh:
				timer.Stop()
				elapsed := clk.now().Sub(stepStart)
				if elapsed > 0 {
					if paused {
						remPause -= elapsed
					} else {
						remActive -= elapsed
					}
				}
			}
		}
	}()
	return pctx, cancel
}
