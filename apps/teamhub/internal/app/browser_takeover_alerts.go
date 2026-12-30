package app

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/mobilepush"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
)

const (
	takeoverWaitPath          = "/browser-takeover/wait"
	takeoverLifecyclePath     = "/browser-takeover/lifecycle"
	takeoverLifecycleWaitPath = "/browser-takeover/lifecycle/wait"
)

type takeoverNotice struct {
	ID      string `json:"id"`
	RunID   string `json:"runId"`
	Origin  string `json:"origin,omitempty"`
	AppName string `json:"appName,omitempty"`
}

type takeoverLifecycleActive struct {
	ID                    string    `json:"id"`
	RunID                 string    `json:"runId"`
	TaskID                string    `json:"taskId,omitempty"`
	AgentActorID          string    `json:"agentActorId,omitempty"`
	SessionID             string    `json:"sessionId,omitempty"`
	Origin                string    `json:"origin,omitempty"`
	Kind                  string    `json:"kind"`
	Source                string    `json:"source"`
	AppName               string    `json:"appName"`
	BundleID              string    `json:"bundleId,omitempty"`
	Status                string    `json:"status"`
	CanTakeover           bool      `json:"canTakeover"`
	HasCover              bool      `json:"hasCover"`
	OriginatedFromObserve bool      `json:"originatedFromObserve,omitempty"`
	ExpiresAt             time.Time `json:"expiresAt"`
}

type takeoverLifecycleEnded struct {
	Sequence      uint64 `json:"sequence,omitempty"`
	ID            string `json:"id"`
	RunID         string `json:"runId"`
	Status        string `json:"status"`
	StoppedByUser bool   `json:"stoppedByUser,omitempty"`
}

type takeoverLifecycleSnapshot struct {
	Sequence    uint64                   `json:"sequence"`
	Active      *takeoverLifecycleActive `json:"active,omitempty"`
	Ended       *takeoverLifecycleEnded  `json:"ended,omitempty"`
	EndedEvents []takeoverLifecycleEnded `json:"endedEvents,omitempty"`
}

type pendingTakeoverSettlement struct {
	ID             string
	DeciderActorID string
	Status         string
	StoppedByUser  bool
}

func (a *App) takeoverWakeChannel() chan struct{} {
	a.browserTakeoverSettleMu.Lock()
	defer a.browserTakeoverSettleMu.Unlock()
	if a.browserTakeoverWakeCh == nil {
		a.browserTakeoverWakeCh = make(chan struct{}, 1)
	}
	return a.browserTakeoverWakeCh
}

func (a *App) enqueuePendingTakeoverSettlement(ev pendingTakeoverSettlement) {
	if a == nil || ev.ID == "" {
		return
	}
	a.browserTakeoverSettleMu.Lock()
	if a.browserTakeoverPending == nil {
		a.browserTakeoverPending = map[string]pendingTakeoverSettlement{}
	}
	a.browserTakeoverPending[ev.ID] = ev
	if a.browserTakeoverWakeCh == nil {
		a.browserTakeoverWakeCh = make(chan struct{}, 1)
	}
	wake := a.browserTakeoverWakeCh
	a.browserTakeoverSettleMu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (a *App) drainPendingTakeoverSettlements() []pendingTakeoverSettlement {
	if a == nil {
		return nil
	}
	a.browserTakeoverSettleMu.Lock()
	defer a.browserTakeoverSettleMu.Unlock()
	if len(a.browserTakeoverPending) == 0 {
		return nil
	}
	out := make([]pendingTakeoverSettlement, 0, len(a.browserTakeoverPending))
	for _, ev := range a.browserTakeoverPending {
		out = append(out, ev)
	}
	clear(a.browserTakeoverPending)
	return out
}

func pendingTakeover(ctx context.Context, cfg config.MobileConfig) takeoverNotice {
	var notice takeoverNotice
	if takeoverExchange(ctx, cfg, http.MethodGet, "/browser-takeover/pending", nil, &notice, "") != http.StatusOK {
		return takeoverNotice{}
	}
	return notice
}

// The Daemon owns the transient event outside the database. Keep one
// cancellable local subscription even on a Gateway without River.
func (a *App) startBrowserTakeoverAlerts(push *mobilepush.Worker) {
	cfg := a.cfg.Mobile
	if cfg.BrowserTakeoverSocket == "" || len(cfg.BrowserTakeoverSecret) < 32 || cfg.PushServiceURL == "" {
		return
	}
	a.workerWG.Add(1)
	go func() {
		defer a.workerWG.Done()
		alerts := push.VerificationAlerts(cfg.PushServiceURL, func(phoneID, roomID string) bool {
			return a.phoneRoomPresence.presentFor(phoneID, roomID, time.Now())
		})
		ctx := a.workerContext
		var previous string
		var due time.Time
		retry := time.Second
		for ctx.Err() == nil {
			wait := ctx
			cancel := func() {}
			if !due.IsZero() {
				wait, cancel = context.WithDeadline(ctx, due)
			}
			var notice takeoverNotice
			status := takeoverExchange(wait, cfg, http.MethodGet, takeoverWaitPath, nil, &notice, previous)
			cancel()
			if ctx.Err() != nil {
				return
			}
			switch {
			case status == http.StatusOK:
				retry = time.Second
			case !due.IsZero() && !time.Now().Before(due):
				// The desktop presence grace period or a push retry is due.
				notice = pendingTakeover(ctx, cfg)
			case status == http.StatusNotFound:
				// An older Daemon only supports an immediate snapshot.
				notice = pendingTakeover(ctx, cfg)
			default:
				select {
				case <-ctx.Done():
					return
				case <-time.After(retry):
				}
				retry = min(time.Minute, 2*retry)
				continue
			}
			previous = notice.ID
			due = time.Time{}
			if notice.ID != "" && notice.RunID != "" {
				a.deliverTakeoverNoticeWithContext(notice, alerts.BrowserTakeoverWithContext)
				due = alerts.NextCheck()
			}
			if status == http.StatusNotFound {
				delay := time.Minute
				if !due.IsZero() {
					delay = min(delay, time.Until(due))
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(delay):
				}
			}
		}
	}()
}

// startBrowserTakeoverLifecycle subscribes to the local daemon's takeover
// lifecycle stream and mirrors checkpoints into persisted browser_takeover
// decision cards in the originating Room so mobile and web clients show the
// card and collapse it to a single-line receipt on settlement.
func (a *App) startBrowserTakeoverLifecycle() {
	cfg := a.cfg.Mobile
	if !liveViewportBridgeConfigured(cfg) || a.typedCards == nil {
		return
	}
	consumer := &takeoverLifecycleConsumer{
		cfg:                    cfg,
		logger:                 a.logger,
		ensureCard:             a.ensureTakeoverCardForLifecycle,
		settleCard:             a.settleTakeoverCardForLifecycle,
		drainDirectSettlements: a.drainPendingTakeoverSettlements,
		wakeCh:                 a.takeoverWakeChannel(),
		initialRetry:           time.Second,
		maxRetry:               time.Minute,
	}
	a.workerWG.Add(1)
	go func() {
		defer a.workerWG.Done()
		consumer.run(a.workerContext)
	}()
}

type takeoverLifecycleConsumer struct {
	cfg                    config.MobileConfig
	logger                 *slog.Logger
	ensureCard             func(context.Context, takeoverLifecycleActive) error
	settleCard             func(context.Context, pendingTakeoverSettlement) error
	drainDirectSettlements func() []pendingTakeoverSettlement
	wakeCh                 <-chan struct{}
	initialRetry           time.Duration
	maxRetry               time.Duration

	syncedSeq           uint64
	hasSynced           bool
	lastEnsuredActiveID string
	lastLegacyEndedID   string
	pendingActive       *takeoverLifecycleActive
	pendingEnded        map[string]pendingTakeoverSettlement
	retry               time.Duration
}

func (c *takeoverLifecycleConsumer) run(ctx context.Context) {
	if c.initialRetry <= 0 {
		c.initialRetry = time.Second
	}
	if c.maxRetry <= 0 {
		c.maxRetry = time.Minute
	}
	c.retry = c.initialRetry
	for ctx.Err() == nil {
		c.drainDirect()
		if len(c.pendingEnded) > 0 || c.pendingActive != nil {
			c.runRetryStep(ctx)
			continue
		}
		c.runWaitStep(ctx)
	}
}

func (c *takeoverLifecycleConsumer) drainDirect() {
	if c.drainDirectSettlements == nil {
		return
	}
	for _, ev := range c.drainDirectSettlements() {
		c.mergeEnded(ev)
	}
}

func (c *takeoverLifecycleConsumer) mergeEnded(ev pendingTakeoverSettlement) {
	if ev.ID == "" {
		return
	}
	if c.pendingEnded == nil {
		c.pendingEnded = map[string]pendingTakeoverSettlement{}
	}
	if existing, ok := c.pendingEnded[ev.ID]; ok && ev.DeciderActorID == "" {
		ev.DeciderActorID = existing.DeciderActorID
	}
	c.pendingEnded[ev.ID] = ev
	if c.pendingActive != nil && c.pendingActive.ID == ev.ID {
		c.pendingActive = nil
	}
	if c.lastEnsuredActiveID == ev.ID {
		c.lastEnsuredActiveID = ""
	}
}

func (c *takeoverLifecycleConsumer) mergeSnapshot(snap takeoverLifecycleSnapshot) {
	daemonRestarted := c.hasSynced && snap.Sequence < c.syncedSeq
	if len(snap.EndedEvents) > 0 {
		for _, ev := range snap.EndedEvents {
			c.mergeEnded(pendingTakeoverSettlement{
				ID:            ev.ID,
				Status:        ev.Status,
				StoppedByUser: ev.StoppedByUser,
			})
		}
	} else if snap.Ended != nil && snap.Ended.ID != "" {
		unseen := !c.hasSynced || daemonRestarted ||
			(snap.Ended.Sequence > 0 && snap.Ended.Sequence > c.syncedSeq) ||
			(snap.Ended.Sequence == 0 && snap.Ended.ID != c.lastLegacyEndedID)
		if unseen {
			if snap.Ended.Sequence == 0 {
				c.lastLegacyEndedID = snap.Ended.ID
			}
			c.mergeEnded(pendingTakeoverSettlement{
				ID:            snap.Ended.ID,
				Status:        snap.Ended.Status,
				StoppedByUser: snap.Ended.StoppedByUser,
			})
		}
	}
	if snap.Active != nil && snap.Active.ID != "" && snap.Active.RunID != "" && !snap.Active.OriginatedFromObserve {
		if _, alreadyEnded := c.pendingEnded[snap.Active.ID]; !alreadyEnded &&
			(snap.Active.ID != c.lastEnsuredActiveID || daemonRestarted) {
			activeCopy := *snap.Active
			c.pendingActive = &activeCopy
		}
	} else {
		c.pendingActive = nil
		c.lastEnsuredActiveID = ""
	}
}

func (c *takeoverLifecycleConsumer) flushPending(ctx context.Context) bool {
	c.drainDirect()
	workCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	if len(c.pendingEnded) > 0 && c.settleCard != nil {
		ids := make([]string, 0, len(c.pendingEnded))
		for id := range c.pendingEnded {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			ev := c.pendingEnded[id]
			if err := c.settleCard(workCtx, ev); err != nil {
				if workCtx.Err() == nil && c.logger != nil {
					c.logger.Warn("mobile.takeover_lifecycle_settle_failed", "takeover_id", ev.ID, "error", err)
				}
				continue
			}
			delete(c.pendingEnded, id)
		}
	}
	if c.pendingActive != nil && c.ensureCard != nil {
		if err := c.ensureCard(workCtx, *c.pendingActive); err != nil {
			if workCtx.Err() == nil && c.logger != nil {
				c.logger.Warn("mobile.takeover_card_ensure_failed", "takeover_id", c.pendingActive.ID, "error", err)
			}
		} else {
			c.lastEnsuredActiveID = c.pendingActive.ID
			c.pendingActive = nil
		}
	}
	return len(c.pendingEnded) == 0 && c.pendingActive == nil
}

func (c *takeoverLifecycleConsumer) previousSequenceHeader() string {
	if !c.hasSynced {
		return ""
	}
	return strconv.FormatUint(c.syncedSeq, 10)
}

func (c *takeoverLifecycleConsumer) runRetryStep(ctx context.Context) {
	var snap takeoverLifecycleSnapshot
	status := takeoverExchangeWithHeader(ctx, c.cfg, http.MethodGet, takeoverLifecyclePath, nil, &snap, "X-Previous-Sequence", c.previousSequenceHeader())
	if ctx.Err() != nil {
		return
	}
	if status == http.StatusOK {
		c.mergeSnapshot(snap)
	}
	if c.flushPending(ctx) {
		if status == http.StatusOK {
			c.syncedSeq = snap.Sequence
			c.hasSynced = true
		}
		c.retry = c.initialRetry
		return
	}
	c.sleepRetry(ctx)
}

func (c *takeoverLifecycleConsumer) runWaitStep(ctx context.Context) {
	waitCtx, cancelWait := context.WithCancel(ctx)
	woken := make(chan struct{})
	var stopWake chan struct{}
	if c.wakeCh != nil {
		stopWake = make(chan struct{})
		go func() {
			select {
			case <-c.wakeCh:
				close(woken)
				cancelWait()
			case <-stopWake:
			case <-ctx.Done():
			}
		}()
	}
	var snap takeoverLifecycleSnapshot
	status := takeoverExchangeWithHeader(waitCtx, c.cfg, http.MethodGet, takeoverLifecycleWaitPath, nil, &snap, "X-Previous-Sequence", c.previousSequenceHeader())
	cancelWait()
	if stopWake != nil {
		close(stopWake)
	}
	if ctx.Err() != nil {
		return
	}
	select {
	case <-woken:
		return
	default:
	}
	switch status {
	case http.StatusOK:
		c.mergeSnapshot(snap)
		if c.flushPending(ctx) {
			c.syncedSeq = snap.Sequence
			c.hasSynced = true
			c.retry = c.initialRetry
			return
		}
		c.sleepRetry(ctx)
	case http.StatusNotFound:
		// Older daemon without /browser-takeover/lifecycle/wait.
		c.sleepDuration(ctx, time.Minute)
	default:
		c.sleepRetry(ctx)
	}
}

func (c *takeoverLifecycleConsumer) sleepRetry(ctx context.Context) {
	c.sleepDuration(ctx, c.retry)
	c.retry = min(c.maxRetry, 2*c.retry)
}

func (c *takeoverLifecycleConsumer) sleepDuration(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-c.wakeCh:
	case <-timer.C:
	}
}

func (a *App) settleTakeoverCardForLifecycle(ctx context.Context, ev pendingTakeoverSettlement) error {
	return a.typedCards.SettleBrowserTakeoverDecision(ctx, ev.ID, ev.DeciderActorID, ev.Status, ev.StoppedByUser)
}

func (a *App) ensureTakeoverCardForLifecycle(ctx context.Context, active takeoverLifecycleActive) error {
	if active.OriginatedFromObserve {
		return nil
	}
	_, err := a.typedCards.EnsureBrowserTakeoverDecisionForRun(
		ctx,
		active.RunID,
		typedcard.BrowserTakeoverDecision{
			TakeoverID:   active.ID,
			AgentActorID: active.AgentActorID,
			RunID:        active.RunID,
			TaskID:       active.TaskID,
			SessionID:    active.SessionID,
			Origin:       active.Origin,
			Kind:         active.Kind,
			Source:       active.Source,
			AppName:      active.AppName,
			BundleID:     active.BundleID,
			CanTakeover:  active.CanTakeover,
			HasCover:     active.HasCover,
		},
		active.ExpiresAt,
	)
	if errors.Is(err, typedcard.ErrNotFound) || errors.Is(err, typedcard.ErrConflict) ||
		errors.Is(err, typedcard.ErrInvalid) || errors.Is(err, typedcard.ErrAssigneeNotMember) {
		if a.logger != nil {
			a.logger.Warn("mobile.takeover_card_ensure_skipped", "takeover_id", active.ID, "error", err)
		}
		return nil
	}
	return err
}

func (a *App) deliverTakeoverNotice(notice takeoverNotice, alert func(context.Context, string, string, func() bool) error) {
	a.deliverTakeoverNoticeWithContext(notice, func(ctx context.Context, id, runID, _, _ string, pending func() bool) error {
		return alert(ctx, id, runID, pending)
	})
}

func (a *App) deliverTakeoverNoticeWithContext(notice takeoverNotice, alert func(context.Context, string, string, string, string, func() bool) error) {
	ctx, cfg := a.workerContext, a.cfg.Mobile
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := alert(ctx, notice.ID, notice.RunID, notice.Origin, notice.AppName, func() bool {
		current := pendingTakeover(ctx, cfg)
		return current.ID == notice.ID && current.RunID == notice.RunID
	}); err != nil && ctx.Err() != context.Canceled {
		a.logger.Warn("mobile.takeover_push_failed")
	}
}
