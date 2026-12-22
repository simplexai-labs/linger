package app

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/config"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/mobilepush"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/typedcard"
)

const (
	takeoverWaitPath          = "/browser-takeover/wait"
	takeoverLifecyclePath     = "/browser-takeover/lifecycle"
	takeoverLifecycleWaitPath = "/browser-takeover/lifecycle/wait"
)

type takeoverNotice struct {
	ID    string `json:"id"`
	RunID string `json:"runId"`
}

type takeoverLifecycleActive struct {
	ID           string    `json:"id"`
	RunID        string    `json:"runId"`
	TaskID       string    `json:"taskId,omitempty"`
	AgentActorID string    `json:"agentActorId,omitempty"`
	SessionID    string    `json:"sessionId,omitempty"`
	Origin       string    `json:"origin,omitempty"`
	Kind         string    `json:"kind"`
	Source       string    `json:"source"`
	AppName      string    `json:"appName"`
	BundleID     string    `json:"bundleId,omitempty"`
	Status       string    `json:"status"`
	CanTakeover  bool      `json:"canTakeover"`
	HasCover     bool      `json:"hasCover"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

type takeoverLifecycleEnded struct {
	ID            string `json:"id"`
	RunID         string `json:"runId"`
	Status        string `json:"status"`
	StoppedByUser bool   `json:"stoppedByUser,omitempty"`
}

type takeoverLifecycleSnapshot struct {
	Sequence uint64                   `json:"sequence"`
	Active   *takeoverLifecycleActive `json:"active,omitempty"`
	Ended    *takeoverLifecycleEnded  `json:"ended,omitempty"`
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
				a.deliverTakeoverNotice(notice, alerts.BrowserTakeover)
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
	if !liveViewportBridgeConfigured(cfg) || a.typedCards == nil || a.pool == nil {
		return
	}
	a.workerWG.Add(1)
	go func() {
		defer a.workerWG.Done()
		ctx := a.workerContext
		var previousSeq uint64
		retry := time.Second
		for ctx.Err() == nil {
			var snap takeoverLifecycleSnapshot
			prevHeader := ""
			if previousSeq > 0 {
				prevHeader = strconv.FormatUint(previousSeq, 10)
			}
			status := takeoverExchangeWithHeader(ctx, cfg, http.MethodGet, takeoverLifecycleWaitPath, nil, &snap, "X-Previous-Sequence", prevHeader)
			if ctx.Err() != nil {
				return
			}
			switch status {
			case http.StatusOK:
				retry = time.Second
				if snap.Sequence > 0 {
					previousSeq = snap.Sequence
				}
				a.syncTakeoverLifecycleSnapshot(ctx, snap)
			case http.StatusNotFound:
				// Older daemon without /browser-takeover/lifecycle/wait.
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Minute):
				}
			default:
				select {
				case <-ctx.Done():
					return
				case <-time.After(retry):
				}
				retry = min(time.Minute, 2*retry)
			}
		}
	}()
}

func (a *App) syncTakeoverLifecycleSnapshot(ctx context.Context, snap takeoverLifecycleSnapshot) {
	workCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if snap.Ended != nil && snap.Ended.ID != "" {
		if err := a.typedCards.SettleBrowserTakeoverDecision(workCtx, snap.Ended.ID, "", snap.Ended.Status, snap.Ended.StoppedByUser); err != nil && workCtx.Err() == nil && a.logger != nil {
			a.logger.Warn("mobile.takeover_lifecycle_settle_failed", "error", err)
		}
	}
	if snap.Active == nil || snap.Active.ID == "" || snap.Active.RunID == "" {
		return
	}
	target, err := store.New(a.pool).GetBrowserTakeoverCardTarget(workCtx, snap.Active.RunID)
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		if workCtx.Err() == nil && a.logger != nil {
			a.logger.Warn("mobile.takeover_card_target_failed", "error", err)
		}
		return
	}
	taskID := snap.Active.TaskID
	if taskID == "" {
		taskID = target.TaskID
	}
	agentActorID := target.AgentActorID
	if agentActorID == "" {
		agentActorID = snap.Active.AgentActorID
	}
	_, err = a.typedCards.EnsureBrowserTakeoverDecision(
		workCtx,
		target.TenantID,
		target.RoomID,
		agentActorID,
		target.OwnerActorID,
		snap.Active.RunID,
		taskID,
		typedcard.BrowserTakeoverDecision{
			TakeoverID:   snap.Active.ID,
			AgentActorID: agentActorID,
			RunID:        snap.Active.RunID,
			TaskID:       taskID,
			SessionID:    snap.Active.SessionID,
			Origin:       snap.Active.Origin,
			Kind:         snap.Active.Kind,
			Source:       snap.Active.Source,
			AppName:      snap.Active.AppName,
			BundleID:     snap.Active.BundleID,
			CanTakeover:  snap.Active.CanTakeover,
			HasCover:     snap.Active.HasCover,
		},
		snap.Active.ExpiresAt,
	)
	if err != nil && workCtx.Err() == nil && a.logger != nil {
		a.logger.Warn("mobile.takeover_card_ensure_failed", "error", err)
	}
}

func (a *App) deliverTakeoverNotice(notice takeoverNotice, alert func(context.Context, string, string, func() bool) error) {
	ctx, cfg := a.workerContext, a.cfg.Mobile
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := alert(ctx, notice.ID, notice.RunID, func() bool { return notice == pendingTakeover(ctx, cfg) }); err != nil && ctx.Err() != context.Canceled {
		a.logger.Warn("mobile.takeover_push_failed")
	}
}
