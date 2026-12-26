package localmodels

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func variantCancelRefusal(stdout []byte, exitCode int, err error, detail string) *wire.LocalModelActionRefusal {
	if err != nil {
		return &wire.LocalModelActionRefusal{Code: CodeToolFailed, Detail: detail}
	}
	trimmed := bytes.TrimSpace(stdout)
	if event, ok := parseEvent(trimmed); ok {
		if event.Event == "result" && exitCode == 0 {
			return nil
		}
		if event.Event == "error" {
			return event.refusal()
		}
	}
	if sw, ok := parseSwitchEvent(trimmed); ok {
		if sw.kind() == "result" && exitCode == 0 && (sw.OK == nil || *sw.OK) {
			return nil
		}
		if sw.kind() == "error" {
			return sw.refusal()
		}
	}
	if exitCode == 0 {
		return nil
	}
	return &wire.LocalModelActionRefusal{Code: CodeToolFailed, Detail: detail}
}

func variantUpgradeUnsupportedRefusal() *wire.LocalModelActionRefusal {
	return &wire.LocalModelActionRefusal{
		Code:   CodeVariantUpgradeUnsupported,
		Detail: "the installed localmodels kit does not support variant upgrades",
	}
}

func (l *Library) startVariantUpgrade(ctx context.Context, action Action, deadline time.Time) (*wire.LocalModelActionRefusal, bool) {
	tool := l.currentTool()
	if tool == nil || !tool.installed() {
		return &wire.LocalModelActionRefusal{Code: CodeToolNotInstalled}, true
	}
	if !tool.SupportsSlotVariants() {
		return variantUpgradeUnsupportedRefusal(), true
	}

	l.mu.Lock()
	known := l.current != nil
	l.mu.Unlock()
	if !known {
		l.Refresh(ctx)
	}

	l.publishMu.Lock()
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		l.publishMu.Unlock()
		refusal := closedRefusal
		return &refusal, true
	}
	if l.stoppingCount > 0 {
		l.mu.Unlock()
		l.publishMu.Unlock()
		refusal := stoppingRefusal
		return &refusal, true
	}
	if l.current == nil || !l.current.Available {
		l.mu.Unlock()
		l.publishMu.Unlock()
		return &wire.LocalModelActionRefusal{Code: CodeToolFailed, Detail: "localmodels library is not available"}, true
	}

	row := l.rowLocked(func(model wire.LocalModel) bool { return model.ID == action.Model })
	if row == nil {
		l.mu.Unlock()
		l.publishMu.Unlock()
		return &wire.LocalModelActionRefusal{Code: "MODEL_UNKNOWN", Detail: "the Computer does not know this model"}, true
	}
	allowFailedRequired := row.State == "failed" && row.VariantUpdate != nil && row.VariantUpdate.Policy == "required"
	if row.State != "idle" && row.State != "loaded" && !allowFailedRequired {
		l.mu.Unlock()
		l.publishMu.Unlock()
		return &wire.LocalModelActionRefusal{Code: "INVALID_STATE", Detail: "only installed models can run a variant upgrade"}, true
	}
	if _, running := l.jobs[action.Model]; running || l.engineUpgrades[action.Model] != nil || l.variantUpgrades[action.Model] != nil || l.isUnloadingLocked(action.Model) {
		l.mu.Unlock()
		l.publishMu.Unlock()
		return &wire.LocalModelActionRefusal{Code: "JOB_RUNNING", Detail: "another operation is already running on this model"}, true
	}
	if _, alreadyPending := l.pendingVariantSwaps[action.Model]; alreadyPending {
		if !action.ForceTerminate {
			l.mu.Unlock()
			l.publishMu.Unlock()
			return &wire.LocalModelActionRefusal{Code: "JOB_RUNNING", Detail: "a variant switch is already queued for this model"}, true
		}
		delete(l.pendingVariantSwaps, action.Model)
	}

	targetModelID := strings.TrimSpace(action.TargetModel)
	if targetModelID == "" && row.VariantUpdate != nil {
		targetModelID = strings.TrimSpace(row.VariantUpdate.TargetModelID)
	}
	if !ValidModelID(targetModelID) || targetModelID == action.Model {
		l.mu.Unlock()
		l.publishMu.Unlock()
		return &wire.LocalModelActionRefusal{Code: "INVALID_STATE", Detail: "no valid target variant is available for this model"}, true
	}
	if _, runningTarget := l.jobs[targetModelID]; runningTarget || l.hasActiveVariantUpgradeForTargetLocked(targetModelID) {
		l.mu.Unlock()
		l.publishMu.Unlock()
		return &wire.LocalModelActionRefusal{Code: "JOB_RUNNING", Detail: "another operation is already running on the target variant"}, true
	}
	action.TargetModel = targetModelID

	stagedReady := row.VariantUpdate != nil && row.VariantUpdate.StagedReady != nil && *row.VariantUpdate.StagedReady

	// Disk pre-check before starting any download or deleting old files.
	if row.VariantUpdate != nil && !stagedReady {
		if !action.ReplaceFirst && row.VariantUpdate.DiskFitsCoexist != nil && !*row.VariantUpdate.DiskFitsCoexist {
			refusal := &wire.LocalModelActionRefusal{
				Code:                "DISK_INSUFFICIENT",
				Detail:              "not enough free disk space to download alongside the current version",
				NeedBytes:           cloneUint64Ptr(row.VariantUpdate.CoexistDiskNeedBytes),
				FreeBytes:           cloneUint64Ptr(row.VariantUpdate.DiskFreeBytes),
				SpaceSaverPossible:  cloneBoolPtr(row.VariantUpdate.DiskFitsReplace),
				SpaceSaverNeedBytes: cloneUint64Ptr(row.VariantUpdate.ReplaceDiskNeedBytes),
				ReclaimableOldBytes: cloneUint64Ptr(row.VariantUpdate.ReclaimableOldBytes),
			}
			l.mu.Unlock()
			l.publishMu.Unlock()
			return refusal, true
		}
		if action.ReplaceFirst && row.VariantUpdate.DiskFitsReplace != nil && !*row.VariantUpdate.DiskFitsReplace {
			possible := false
			refusal := &wire.LocalModelActionRefusal{
				Code:                "DISK_INSUFFICIENT",
				Detail:              "not enough free disk space even after removing the current version",
				NeedBytes:           cloneUint64Ptr(row.VariantUpdate.CoexistDiskNeedBytes),
				FreeBytes:           cloneUint64Ptr(row.VariantUpdate.DiskFreeBytes),
				SpaceSaverPossible:  &possible,
				SpaceSaverNeedBytes: cloneUint64Ptr(row.VariantUpdate.ReplaceDiskNeedBytes),
				ReclaimableOldBytes: cloneUint64Ptr(row.VariantUpdate.ReclaimableOldBytes),
			}
			l.mu.Unlock()
			l.publishMu.Unlock()
			return refusal, true
		}
	}

	activeLeases := 0
	if act := l.activity[action.Model]; act != nil {
		activeLeases = act.activeLeases
	}
	if action.ReplaceFirst && row.State == "loaded" && activeLeases > 0 && !action.ForceTerminate {
		l.mu.Unlock()
		l.publishMu.Unlock()
		return &wire.LocalModelActionRefusal{
			Code:   CodeModelBusy,
			Detail: "model has active inference requests in flight",
		}, true
	}

	delete(l.variantUpgradeNotices, action.Model)

	if !action.ReplaceFirst && stagedReady {
		swapAction := action
		swapAction.StageOnly = false
		swapAction.ApplyStaged = true
		if row.State == "loaded" && activeLeases > 0 && !action.ForceTerminate {
			l.pendingVariantSwaps[action.Model] = pendingVariantSwap{action: swapAction}
			l.advanceObservedAtLocked()
			l.applyVariantUpgradeOverlaysLocked(l.current)
			l.signalLocked()
			if l.progressTimer != nil {
				l.progressTimer.Stop()
				l.progressTimer = nil
			}
			l.lastProgress = l.now()
			published := cloneSnapshot(*l.current)
			l.mu.Unlock()
			l.publish(published)
			l.publishMu.Unlock()
			slog.Info("local_models.variant_upgrade_waiting_for_idle", "model", action.Model, "target", targetModelID, "active_leases", activeLeases)
			return nil, true
		}
		l.mu.Unlock()
		l.publishMu.Unlock()
		return l.startVariantUpgradeJob(ctx, swapAction, deadline)
	}

	if action.ReplaceFirst {
		action.StageOnly = false
		action.ApplyStaged = false
	} else {
		action.StageOnly = true
		action.ApplyStaged = false
	}
	l.mu.Unlock()
	l.publishMu.Unlock()

	return l.startVariantUpgradeJob(ctx, action, deadline)
}

func (l *Library) pauseVariantUpgrade(ctx context.Context, action Action, deadline time.Time) (*wire.LocalModelActionRefusal, bool) {
	tool, gen := l.toolHandle.Snapshot()
	if tool == nil || !tool.installed() {
		return &wire.LocalModelActionRefusal{Code: CodeToolNotInstalled}, true
	}
	if !tool.SupportsSlotVariants() {
		return variantUpgradeUnsupportedRefusal(), true
	}
	if !l.track(1) {
		refusal := closedRefusal
		return &refusal, true
	}

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		l.wg.Done()
		refusal := closedRefusal
		return &refusal, true
	}
	if l.stoppingCount > 0 {
		l.mu.Unlock()
		l.wg.Done()
		refusal := stoppingRefusal
		return &refusal, true
	}
	overlay := l.variantUpgrades[action.Model]
	if overlay == nil {
		l.mu.Unlock()
		l.wg.Done()
		return &wire.LocalModelActionRefusal{Code: "INVALID_STATE", Detail: "no active variant upgrade download is running for this model"}, true
	}
	if overlay.switching || overlay.state == variantUpgradeStateSwitching || overlay.state == variantUpgradeStateCleaningUp {
		l.mu.Unlock()
		l.wg.Done()
		return &wire.LocalModelActionRefusal{Code: "INVALID_STATE", Detail: "variant switch is already applying and cannot be paused"}, true
	}
	if overlay.cancelling {
		l.mu.Unlock()
		l.wg.Done()
		return &wire.LocalModelActionRefusal{Code: "INVALID_STATE", Detail: "variant upgrade is being cancelled"}, true
	}
	overlay.pausing = true
	overlayID := overlay.id
	targetModelID := overlay.targetModelID
	resumable := cloneUint64Ptr(overlay.resumableBytes)
	if resumable == nil && overlay.progress != nil && overlay.progress.DoneBytes > 0 {
		v := overlay.progress.DoneBytes
		resumable = &v
	}
	l.mu.Unlock()

	answer := newPendingAnswer()
	go func() {
		defer l.wg.Done()
		runCtx, cancel := context.WithTimeout(l.ctx, l.actionTimeout)
		defer cancel()
		cancelAction := Action{Name: ActionCancel, Model: targetModelID, KeepPartial: true}
		stdout, exitCode, err := l.runOnceWithTool(runCtx, tool, gen, cancelAction)
		if refusal := variantCancelRefusal(stdout, exitCode, err, "could not pause variant upgrade download"); refusal != nil {
			l.mu.Lock()
			if cur := l.variantUpgrades[action.Model]; cur != nil && cur.id == overlayID {
				cur.pausing = false
			}
			l.mu.Unlock()
			answer.give(refusal)
			if answer.missed() && l.ctx.Err() == nil {
				l.Refresh(l.ctx)
			}
			return
		}

		l.mu.Lock()
		cur := l.variantUpgrades[action.Model]
		if cur != nil && cur.id == overlayID {
			if cur.switching || cur.state == variantUpgradeStateSwitching || cur.state == variantUpgradeStateCleaningUp {
				cur.pausing = false
				l.mu.Unlock()
				answer.give(&wire.LocalModelActionRefusal{Code: "INVALID_STATE", Detail: "variant switch is already applying and cannot be paused"})
				return
			}
			if cur.cancelling {
				l.mu.Unlock()
				answer.give(&wire.LocalModelActionRefusal{Code: "INVALID_STATE", Detail: "variant upgrade is being cancelled"})
				return
			}
			cur.state = variantUpgradeStatePaused
			cur.resumableBytes = cloneUint64Ptr(resumable)
			delete(l.variantSwitchTargets, action.Model)
			l.variantUpgradeNotices[action.Model] = &variantUpgradeNotice{
				targetModelID:  targetModelID,
				state:          variantUpgradeStatePaused,
				resumableBytes: cloneUint64Ptr(resumable),
			}
			l.mu.Unlock()
			l.publishVariantUpgradeSnapshot(true)
			slog.Info("local_models.variant_upgrade_paused", "model", action.Model, "target", targetModelID)
			answer.give(nil)
			return
		}
		// If the background supervisor already observed cur.pausing == true and
		// transitioned cleanly to the paused notice while ActionCancel was running,
		// pausing has already succeeded.
		if cur == nil {
			if notice := l.variantUpgradeNotices[action.Model]; notice != nil && notice.state == variantUpgradeStatePaused {
				l.mu.Unlock()
				slog.Info("local_models.variant_upgrade_paused", "model", action.Model, "target", targetModelID)
				answer.give(nil)
				return
			}
		}
		l.mu.Unlock()
		answer.give(&wire.LocalModelActionRefusal{Code: "INVALID_STATE", Detail: "variant upgrade is no longer downloadable and cannot be paused"})
	}()
	return answer.await(ctx, deadline)
}

func (l *Library) cancelVariantUpgrade(ctx context.Context, action Action, deadline time.Time) (*wire.LocalModelActionRefusal, bool) {
	tool, gen := l.toolHandle.Snapshot()
	if tool == nil || !tool.installed() {
		return &wire.LocalModelActionRefusal{Code: CodeToolNotInstalled}, true
	}
	if !tool.SupportsSlotVariants() {
		return variantUpgradeUnsupportedRefusal(), true
	}
	if !l.track(1) {
		refusal := closedRefusal
		return &refusal, true
	}

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		l.wg.Done()
		refusal := closedRefusal
		return &refusal, true
	}
	if l.stoppingCount > 0 {
		l.mu.Unlock()
		l.wg.Done()
		refusal := stoppingRefusal
		return &refusal, true
	}
	overlay := l.variantUpgrades[action.Model]
	pending, hasPending := l.pendingVariantSwaps[action.Model]
	notice := l.variantUpgradeNotices[action.Model]
	row := l.rowLocked(func(model wire.LocalModel) bool { return model.ID == action.Model })

	if overlay != nil && (overlay.switching || overlay.state == variantUpgradeStateSwitching || overlay.state == variantUpgradeStateCleaningUp) {
		l.mu.Unlock()
		l.wg.Done()
		return &wire.LocalModelActionRefusal{Code: "INVALID_STATE", Detail: "variant switch is already applying and cannot be cancelled"}, true
	}

	var (
		overlayID     uint64
		noticeState   string
		targetModelID string
		prevPausing   bool
		cancelKind    string
	)
	switch {
	case overlay != nil:
		overlayID = overlay.id
		prevPausing = overlay.pausing
		overlay.cancelling = true
		overlay.pausing = false
		targetModelID = overlay.targetModelID
		cancelKind = "overlay"
	case hasPending:
		pending.cancelling = true
		l.pendingVariantSwaps[action.Model] = pending
		targetModelID = pending.action.TargetModel
		cancelKind = "pending"
	case notice != nil:
		noticeState = notice.state
		targetModelID = notice.targetModelID
		cancelKind = "notice"
	case row != nil && row.VariantUpdate != nil && (row.VariantUpdate.Paused != nil && *row.VariantUpdate.Paused || row.VariantUpdate.StagedReady != nil && *row.VariantUpdate.StagedReady):
		targetModelID = row.VariantUpdate.TargetModelID
		cancelKind = "disk"
	default:
		l.mu.Unlock()
		l.wg.Done()
		return &wire.LocalModelActionRefusal{Code: "INVALID_STATE", Detail: "no cancellable variant upgrade exists for this model"}, true
	}
	l.mu.Unlock()

	answer := newPendingAnswer()
	go func() {
		defer l.wg.Done()
		var refusal *wire.LocalModelActionRefusal
		if ValidModelID(targetModelID) {
			runCtx, cancel := context.WithTimeout(l.ctx, l.actionTimeout)
			defer cancel()
			stdout, exitCode, err := l.runOnceWithTool(runCtx, tool, gen, Action{Name: ActionCancel, Model: targetModelID, KeepPartial: false})
			refusal = variantCancelRefusal(stdout, exitCode, err, "could not cancel variant upgrade")
		}

		// Dismissing a failed or rolled_back notice with no remaining download/partial
		// files on disk may receive INVALID_STATE from `library cancel`; treat that
		// specific idle notice cleanup as benign, while failing closed for all live
		// overlays, pending swaps, timeouts, and tool errors.
		if refusal != nil && cancelKind == "notice" &&
			(noticeState == variantUpgradeStateFailed || noticeState == variantUpgradeStateRolledBack) &&
			refusal.Code == "INVALID_STATE" {
			refusal = nil
		}

		if refusal != nil {
			l.mu.Lock()
			switch cancelKind {
			case "overlay":
				if cur := l.variantUpgrades[action.Model]; cur != nil && cur.id == overlayID {
					cur.cancelling = false
					cur.pausing = prevPausing
				}
			case "pending":
				if curPending, ok := l.pendingVariantSwaps[action.Model]; ok {
					curPending.cancelling = false
					l.pendingVariantSwaps[action.Model] = curPending
				}
			}
			l.mu.Unlock()
			answer.give(refusal)
			if answer.missed() && l.ctx.Err() == nil {
				l.Refresh(l.ctx)
			}
			return
		}

		var supervised bool
		l.mu.Lock()
		if cancelKind == "overlay" {
			if cur := l.variantUpgrades[action.Model]; cur != nil && cur.id == overlayID {
				if cur.supervised {
					// Keep the fenced overlay in l.variantUpgrades with cancelling=true
					// until superviseVariantUpgrade exits and cleans up, preventing
					// silent completion or concurrent upgrade races.
					cur.cancelling = true
					cur.pausing = false
					supervised = true
				} else {
					delete(l.variantUpgrades, action.Model)
				}
			}
		}
		delete(l.pendingVariantSwaps, action.Model)
		delete(l.variantUpgradeNotices, action.Model)
		delete(l.variantSwitchTargets, action.Model)
		l.mu.Unlock()

		if l.ctx.Err() == nil {
			if supervised {
				l.publishVariantUpgradeSnapshot(true)
			} else {
				l.Refresh(l.ctx)
			}
		}
		slog.Info("local_models.variant_upgrade_cancelled", "model", action.Model, "target", targetModelID)
		answer.give(nil)
	}()
	return answer.await(ctx, deadline)
}

func (l *Library) prepareDeferredVariantSwapLocked(id string, pending pendingVariantSwap) *deferredVariantSwapLaunch {
	if pending.cancelling || l.variantUpgrades[id] != nil || l.engineUpgrades[id] != nil || l.jobs[id] != nil || l.isUnloadingLocked(id) {
		return nil
	}
	row := l.rowLocked(func(model wire.LocalModel) bool { return model.ID == id })
	if row != nil && row.State != "loaded" && row.State != "idle" {
		return nil
	}
	action := pending.action
	action.StageOnly = false
	action.ApplyStaged = true
	l.variantUpgradeSeq++
	overlayID := l.variantUpgradeSeq
	l.variantUpgrades[id] = &variantUpgradeOverlay{
		id:            overlayID,
		targetModelID: action.TargetModel,
		state:         variantUpgradeStateSwitching,
		switching:     true,
		supervised:    true,
	}
	l.variantSwitchTargets[id] = action.TargetModel
	l.jobs[id] = &job{action: action}
	l.cancelProbeLocked(id)
	invalidated := l.cancelPrefixWarmupLocked(id)
	delete(l.variantUpgradeNotices, id)
	delete(l.causes, id)
	return &deferredVariantSwapLaunch{action: action, overlayID: overlayID, invalidated: invalidated}
}

func (l *Library) releasePreclaimedVariantSwap(modelID string, overlayID uint64) {
	if overlayID == 0 {
		return
	}
	l.mu.Lock()
	l.clearVariantUpgradeOverlayLocked(modelID, overlayID)
	l.mu.Unlock()
}

func (l *Library) launchDeferredVariantSwap(action Action, preclaimedOverlayID uint64) {
	launchCtx, gen, refusal := l.enterPreLaunch()
	if refusal != nil {
		if preclaimedOverlayID != 0 {
			l.releasePreclaimedVariantSwap(action.Model, preclaimedOverlayID)
			l.publishVariantUpgradeSnapshot(true)
		}
		return
	}
	answer := newPendingAnswer()
	go func() {
		defer l.wg.Done()
		defer l.leavePreLaunch()
		slog.Info("local_models.variant_upgrade_deferred_swapping", "model", action.Model, "target", action.TargetModel)
		l.launchVariantUpgradeJob(launchCtx, action, answer, gen, variantUpgradeLaunchOpts{
			fromDeferred:        true,
			preclaimedOverlayID: preclaimedOverlayID,
		})
	}()
}
