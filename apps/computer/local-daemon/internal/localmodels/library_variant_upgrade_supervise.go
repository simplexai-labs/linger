package localmodels

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func (l *Library) startVariantUpgradeJob(ctx context.Context, action Action, deadline time.Time) (*wire.LocalModelActionRefusal, bool) {
	launchCtx, gen, refusal := l.enterPreLaunch()
	if refusal != nil {
		return refusal, true
	}
	answer := newPendingAnswer()
	go func() {
		defer l.wg.Done()
		defer l.leavePreLaunch()
		l.launchVariantUpgradeJob(launchCtx, action, answer, gen, variantUpgradeLaunchOpts{})
	}()
	return answer.await(ctx, deadline)
}

func (l *Library) launchVariantUpgradeJob(launchCtx context.Context, action Action, answer *pendingAnswer, gen uint64, opts variantUpgradeLaunchOpts) {
	if fenced := l.checkLaunchAllowed(gen); fenced != nil {
		l.releasePreclaimedVariantSwap(action.Model, opts.preclaimedOverlayID)
		answer.give(fenced)
		if opts.fromDeferred {
			l.publishVariantUpgradeSnapshot(true)
		}
		return
	}
	tool := l.currentTool()
	if tool == nil || !tool.installed() {
		l.releasePreclaimedVariantSwap(action.Model, opts.preclaimedOverlayID)
		answer.give(&wire.LocalModelActionRefusal{Code: CodeToolNotInstalled})
		if opts.fromDeferred {
			l.publishVariantUpgradeSnapshot(true)
		}
		return
	}
	if !tool.SupportsSlotVariants() {
		l.releasePreclaimedVariantSwap(action.Model, opts.preclaimedOverlayID)
		refusal := variantUpgradeUnsupportedRefusal()
		answer.give(refusal)
		if opts.fromDeferred {
			l.recordVariantUpgradeFailure(action.Model, action.TargetModel, refusal.Code, refusal.Detail)
		}
		return
	}
	follow, refusal := l.startLibraryStream(launchCtx, action, gen)
	if refusal != nil {
		l.releasePreclaimedVariantSwap(action.Model, opts.preclaimedOverlayID)
		answer.give(refusal)
		if opts.fromDeferred {
			if refusal.Code == CodeToolFailed {
				l.recordVariantUpgradeFailure(action.Model, action.TargetModel, "UNKNOWN_ERROR", refusal.Detail)
			} else {
				l.publishVariantUpgradeSnapshot(true)
			}
		}
		return
	}

	slog.Info("local_models.variant_upgrade_started",
		"model", action.Model,
		"target", action.TargetModel,
		"deferred", opts.fromDeferred,
		"stage_only", action.StageOnly,
		"apply_staged", action.ApplyStaged,
		"space_saver", action.ReplaceFirst,
	)
	readKitEvents(l, follow, parseSwitchEvent, func(events <-chan switchEvent, ended <-chan jobTailResult) {
		l.superviseVariantUpgrade(action, events, ended, answer, opts)
	})
}

func (l *Library) superviseVariantUpgrade(action Action, events <-chan switchEvent, ended <-chan jobTailResult, answer *pendingAnswer, opts variantUpgradeLaunchOpts) {
	answered := opts.preclaimedOverlayID != 0
	accepted := opts.preclaimedOverlayID != 0
	overlayID := opts.preclaimedOverlayID

	var ownedOverlay *variantUpgradeOverlay
	if opts.preclaimedOverlayID != 0 {
		l.mu.Lock()
		if cur := l.variantUpgrades[action.Model]; cur != nil && cur.id == opts.preclaimedOverlayID {
			cur.supervised = true
			ownedOverlay = cur
		}
		l.mu.Unlock()
	}

	initialState := variantUpgradeStateDownloading
	initialSwitching := false
	if action.ApplyStaged {
		initialState = variantUpgradeStateSwitching
		initialSwitching = true
	}

	reply := func(refusal *wire.LocalModelActionRefusal) {
		if answered {
			return
		}
		answered, accepted = true, refusal == nil
		var invalidated []string
		if accepted {
			l.mu.Lock()
			l.variantUpgradeSeq++
			overlayID = l.variantUpgradeSeq
			ownedOverlay = &variantUpgradeOverlay{
				id:            overlayID,
				targetModelID: action.TargetModel,
				state:         initialState,
				switching:     initialSwitching,
				spaceSaver:    action.ReplaceFirst,
				supervised:    true,
			}
			l.variantUpgrades[action.Model] = ownedOverlay
			if initialSwitching {
				l.variantSwitchTargets[action.Model] = action.TargetModel
				l.jobs[action.Model] = &job{action: action}
				l.cancelProbeLocked(action.Model)
				invalidated = l.cancelPrefixWarmupLocked(action.Model)
			}
			delete(l.variantUpgradeNotices, action.Model)
			delete(l.causes, action.Model)
			l.mu.Unlock()
		}
		answer.give(refusal)
		if accepted && initialSwitching {
			l.notifyBeforeModelTeardown()
			l.notifyPrefixWarmupInvalidatedModels(invalidated)
			l.publishVariantUpgradeSnapshot(true)
		}
	}

	var (
		finalResult *switchEvent
		lastError   *switchEvent
	)

	for event := range events {
		switch event.kind() {
		case "phase":
			phase := strings.ToLower(strings.TrimSpace(event.Phase))
			if phase == "preflight" {
				// Wait for the first post-preflight event (download/reclaim/switch/result/error)
				// so synchronous DISK_INSUFFICIENT or MODEL_BUSY errors return as command refusals.
				continue
			}
			reply(nil)
			l.handleVariantUpgradePhase(action, overlayID, phase)
		case "progress":
			reply(nil)
			l.handleVariantUpgradeProgress(action.Model, overlayID, event)
		case "result":
			reply(nil)
			copied := event
			finalResult = &copied
		case "error":
			copied := event
			lastError = &copied
			reply(event.refusal())
		}
	}

	exitCode := (<-ended).exitCode
	if l.ctx.Err() != nil {
		return
	}
	if !answered {
		slog.Warn("local_models.variant_upgrade_without_events", "model", action.Model, "target", action.TargetModel, "exit_code", exitCode)
		reply(&wire.LocalModelActionRefusal{Code: CodeToolFailed, Detail: "localmodels exited without a result"})
	}
	if !accepted {
		l.handleUnacceptedVariantUpgrade(action, answer, opts, lastError)
		return
	}

	l.finalizeVariantUpgrade(action, overlayID, ownedOverlay, exitCode, finalResult, lastError)
}

func (l *Library) handleVariantUpgradePhase(action Action, overlayID uint64, phase string) {
	nextState := ""
	enteringSwitch := false
	leavingSwitch := false
	switch phase {
	case "download":
		nextState = variantUpgradeStateDownloading
		leavingSwitch = true
	case "verify":
		nextState = variantUpgradeStateVerifying
		leavingSwitch = true
	case "reclaim", "switch":
		nextState = variantUpgradeStateSwitching
		enteringSwitch = true
	case "cleanup":
		nextState = variantUpgradeStateCleaningUp
		enteringSwitch = true
	case "rollback":
		nextState = variantUpgradeStateSwitching
		enteringSwitch = true
	}
	if nextState == "" {
		return
	}
	changed := false
	var invalidated []string
	l.mu.Lock()
	if cur := l.variantUpgrades[action.Model]; cur != nil && cur.id == overlayID && !cur.pausing && !cur.cancelling {
		if cur.state != nextState || (enteringSwitch && !cur.switching) || (leavingSwitch && cur.switching) {
			changed = true
		}
		cur.state = nextState
		if leavingSwitch {
			// Space-Saver runs reclaim -> download -> verify -> switch. Clear
			// switching during download/verify so progress streams and pause/cancel
			// remain available while l.jobs[action.Model] continues fencing loads.
			cur.switching = false
		}
		if enteringSwitch {
			cur.switching = true
			cur.progress = nil
			l.variantSwitchTargets[action.Model] = action.TargetModel
			if _, exists := l.jobs[action.Model]; !exists {
				l.jobs[action.Model] = &job{action: action}
			}
			l.cancelProbeLocked(action.Model)
			invalidated = l.cancelPrefixWarmupLocked(action.Model)
		}
	}
	l.mu.Unlock()
	if enteringSwitch {
		l.notifyBeforeModelTeardown()
		l.notifyPrefixWarmupInvalidatedModels(invalidated)
	}
	if changed {
		l.publishVariantUpgradeSnapshot(true)
	}
}

func (l *Library) handleVariantUpgradeProgress(modelID string, overlayID uint64, event switchEvent) {
	done := event.doneValue()
	total := event.totalValue()
	incoming := &wire.LocalModelDownloadProgress{
		Step:           "download",
		DoneBytes:      done,
		TotalBytes:     total,
		BytesPerSecond: event.speedValue(),
		Source:         clip(strings.TrimSpace(event.Source), 200),
	}
	changed := false
	l.mu.Lock()
	if cur := l.variantUpgrades[modelID]; cur != nil && cur.id == overlayID && !cur.pausing && !cur.cancelling && !cur.switching {
		cur.state = variantUpgradeStateDownloading
		merged := mergeModelDownloadProgress(cur.progress, incoming)
		if !modelDownloadProgressEqual(cur.progress, merged) {
			cur.progress = merged
			changed = true
		}
		if done > 0 {
			v := done
			cur.resumableBytes = &v
		}
	}
	l.mu.Unlock()
	if changed {
		l.publishVariantUpgradeSnapshot(false)
	}
}

func (l *Library) handleUnacceptedVariantUpgrade(action Action, answer *pendingAnswer, opts variantUpgradeLaunchOpts, lastError *switchEvent) {
	if opts.fromDeferred {
		code := "UNKNOWN_ERROR"
		detail := "the variant switch could not start"
		if lastError != nil {
			ref := lastError.refusal()
			code, detail = ref.Code, ref.Detail
		}
		l.recordVariantUpgradeFailure(action.Model, action.TargetModel, code, detail)
	} else if answer.missed() {
		l.Refresh(l.ctx)
	}
}

func (l *Library) finalizeVariantUpgrade(action Action, overlayID uint64, ownedOverlay *variantUpgradeOverlay, exitCode int, finalResult, lastError *switchEvent) {
	l.mu.Lock()
	cur := l.variantUpgrades[action.Model]
	wasPaused := (cur != nil && cur.id == overlayID && cur.pausing) || (ownedOverlay != nil && ownedOverlay.pausing)
	wasCancelled := (cur != nil && cur.id == overlayID && cur.cancelling) || (ownedOverlay != nil && ownedOverlay.cancelling)
	var preservedResumable *uint64
	if cur != nil && cur.id == overlayID {
		preservedResumable = cloneUint64Ptr(cur.resumableBytes)
	} else if ownedOverlay != nil {
		preservedResumable = cloneUint64Ptr(ownedOverlay.resumableBytes)
	}
	l.mu.Unlock()

	if wasPaused {
		l.mu.Lock()
		l.clearVariantUpgradeOverlayLocked(action.Model, overlayID)
		delete(l.variantSwitchTargets, action.Model)
		l.variantUpgradeNotices[action.Model] = &variantUpgradeNotice{
			targetModelID:  action.TargetModel,
			state:          variantUpgradeStatePaused,
			resumableBytes: preservedResumable,
		}
		l.mu.Unlock()
		l.Refresh(l.ctx)
		return
	}
	if wasCancelled {
		l.mu.Lock()
		l.clearVariantUpgradeOverlayLocked(action.Model, overlayID)
		delete(l.variantSwitchTargets, action.Model)
		delete(l.variantUpgradeNotices, action.Model)
		l.mu.Unlock()
		l.Refresh(l.ctx)
		return
	}

	rolledBack := lastError != nil && lastError.RolledBack != nil && *lastError.RolledBack
	failed := lastError != nil || exitCode != 0 || (finalResult != nil && finalResult.OK != nil && !*finalResult.OK)
	errCode := ""
	errMessage := ""
	if lastError != nil {
		ref := lastError.refusal()
		errCode, errMessage = ref.Code, ref.Detail
	} else if failed {
		errCode = "UNKNOWN_ERROR"
		errMessage = "variant upgrade exited with an error"
	}

	if action.StageOnly {
		l.finishVariantUpgradeStage(action, overlayID, exitCode, failed, rolledBack, errCode, errMessage, preservedResumable)
		return
	}
	l.finishVariantUpgradeSwitch(action, overlayID, exitCode, failed, rolledBack, errCode, errMessage)
}

func (l *Library) finishVariantUpgradeStage(action Action, overlayID uint64, exitCode int, failed, rolledBack bool, errCode, errMessage string, preservedResumable *uint64) {
	if !failed && !rolledBack {
		l.completeVariantUpgradeStage(action, overlayID)
		return
	}
	canceled := strings.EqualFold(errCode, "CANCELLED") || strings.EqualFold(errCode, "CANCELED")
	slog.Info("local_models.variant_upgrade_stage_stopped", "model", action.Model, "target", action.TargetModel, "exit_code", exitCode, "canceled", canceled)
	l.mu.Lock()
	l.clearVariantUpgradeOverlayLocked(action.Model, overlayID)
	if canceled {
		delete(l.variantUpgradeNotices, action.Model)
	} else {
		l.variantUpgradeNotices[action.Model] = &variantUpgradeNotice{
			targetModelID:  action.TargetModel,
			state:          variantUpgradeStateFailed,
			errorCode:      errCode,
			errorMessage:   clip(strings.TrimSpace(errMessage), maxVariantUpgradeErrorMessageLen),
			resumableBytes: preservedResumable,
		}
	}
	l.mu.Unlock()
	l.Refresh(l.ctx)
}

func (l *Library) finishVariantUpgradeSwitch(action Action, overlayID uint64, exitCode int, failed, rolledBack bool, errCode, errMessage string) {
	outcome := "succeeded"
	if rolledBack {
		outcome = "rolled_back"
	} else if failed {
		outcome = "failed"
	}
	attrs := []any{"model", action.Model, "target", action.TargetModel, "exit_code", exitCode, "outcome", outcome}
	if errMessage != "" {
		attrs = append(attrs, "detail", redact.Text(clip(errMessage, 500)))
	}
	slog.Info("local_models.variant_upgrade_finished", attrs...)

	var oldSlotID, oldPiModel string
	var aliasesToPersist slotAliasesSnapshot
	l.mu.Lock()
	if row := l.rowLocked(func(model wire.LocalModel) bool { return model.ID == action.Model }); row != nil {
		oldSlotID = row.SlotID
		oldPiModel = row.PiModel
	}
	l.clearVariantUpgradeOverlayLocked(action.Model, overlayID)
	switch {
	case rolledBack:
		delete(l.variantSwitchTargets, action.Model)
		l.variantUpgradeNotices[action.Model] = &variantUpgradeNotice{
			targetModelID: action.TargetModel,
			state:         variantUpgradeStateRolledBack,
			errorCode:     errCode,
			errorMessage:  clip(strings.TrimSpace(errMessage), maxVariantUpgradeErrorMessageLen),
		}
	case failed:
		delete(l.variantSwitchTargets, action.Model)
		l.variantUpgradeNotices[action.Model] = &variantUpgradeNotice{
			targetModelID: action.TargetModel,
			state:         variantUpgradeStateFailed,
			errorCode:     errCode,
			errorMessage:  clip(strings.TrimSpace(errMessage), maxVariantUpgradeErrorMessageLen),
		}
	default:
		delete(l.variantUpgradeNotices, action.Model)
		l.variantSwitchTargets[action.Model] = action.TargetModel
		l.touchActivityLocked(action.TargetModel)
		if oldSlotID != "" {
			changed := false
			if oldPiModel != "" && l.recordSlotAliasLocked(oldSlotID, oldPiModel) {
				changed = true
			}
			if l.recordSlotModelIDLocked(oldSlotID, action.Model) {
				changed = true
			}
			if l.recordSlotModelIDLocked(oldSlotID, action.TargetModel) {
				changed = true
			}
			if changed {
				aliasesToPersist = l.cloneSlotAliasesSnapshotLocked()
			}
		}
	}
	l.mu.Unlock()

	if !failed && !rolledBack {
		l.reconcileAfterVariantSwitch(action.Model, action.TargetModel, aliasesToPersist)
	} else {
		l.invalidateEngineUpgradeCaches(action.Model)
	}
	l.Refresh(l.ctx)
	l.runtimeChanged()
	l.catalogChanged()
}

// completeVariantUpgradeStage runs once background `--stage-only` download and
// verification finish. If the old variant is loaded with active inference
// leases (and force_terminate is false), it transitions cleanly to
// waiting_for_idle so the last lease release triggers `--apply-staged`
// automatically; otherwise it immediately atomically switches.
func (l *Library) completeVariantUpgradeStage(action Action, overlayID uint64) {
	swapAction := action
	swapAction.StageOnly = false
	swapAction.ApplyStaged = true

	l.publishMu.Lock()
	l.mu.Lock()
	if l.closed || l.stoppingCount > 0 {
		if cur := l.variantUpgrades[action.Model]; cur != nil && cur.id == overlayID {
			delete(l.variantUpgrades, action.Model)
		}
		l.mu.Unlock()
		l.publishMu.Unlock()
		return
	}
	// Honor pause/cancel fencing BEFORE deferring or switching, even when
	// active leases exist.
	if cur := l.variantUpgrades[action.Model]; cur != nil && cur.id == overlayID && (cur.pausing || cur.cancelling) {
		delete(l.variantUpgrades, action.Model)
		delete(l.jobs, action.Model)
		delete(l.variantSwitchTargets, action.Model)
		l.jobEnded[action.Model] = l.commits
		if cur.pausing {
			l.variantUpgradeNotices[action.Model] = &variantUpgradeNotice{
				targetModelID:  action.TargetModel,
				state:          variantUpgradeStatePaused,
				resumableBytes: cloneUint64Ptr(cur.resumableBytes),
			}
		} else {
			delete(l.variantUpgradeNotices, action.Model)
		}
		l.mu.Unlock()
		l.publishMu.Unlock()
		l.Refresh(l.ctx)
		return
	}
	row := l.rowLocked(func(model wire.LocalModel) bool { return model.ID == action.Model })
	if row == nil || (row.State != "loaded" && row.State != "idle" && row.State != "failed") || l.jobs[action.Model] != nil || l.isUnloadingLocked(action.Model) {
		if cur := l.variantUpgrades[action.Model]; cur != nil && cur.id == overlayID {
			delete(l.variantUpgrades, action.Model)
		}
		l.mu.Unlock()
		l.publishMu.Unlock()
		l.Refresh(l.ctx)
		return
	}
	activeLeases := 0
	if act := l.activity[action.Model]; act != nil {
		activeLeases = act.activeLeases
	}
	if row.State == "loaded" && activeLeases > 0 && !action.ForceTerminate {
		if cur := l.variantUpgrades[action.Model]; cur != nil && cur.id == overlayID {
			delete(l.variantUpgrades, action.Model)
		}
		l.pendingVariantSwaps[action.Model] = pendingVariantSwap{action: swapAction}
		var published *wire.LocalModelsSnapshot
		if l.current != nil && l.current.Available {
			l.advanceObservedAtLocked()
			l.applyVariantUpgradeOverlaysLocked(l.current)
			l.signalLocked()
			if l.progressTimer != nil {
				l.progressTimer.Stop()
				l.progressTimer = nil
			}
			l.lastProgress = l.now()
			copied := cloneSnapshot(*l.current)
			published = &copied
		}
		l.mu.Unlock()
		if published != nil {
			l.publish(*published)
		}
		l.publishMu.Unlock()
		slog.Info("local_models.variant_upgrade_deferred_after_stage", "model", action.Model, "target", action.TargetModel, "active_leases", activeLeases)
		return
	}

	cur := l.variantUpgrades[action.Model]
	if cur == nil || cur.id != overlayID {
		l.variantUpgradeSeq++
		overlayID = l.variantUpgradeSeq
		cur = &variantUpgradeOverlay{id: overlayID, targetModelID: action.TargetModel, supervised: true}
		l.variantUpgrades[action.Model] = cur
	}
	cur.state = variantUpgradeStateSwitching
	cur.switching = true
	cur.supervised = true
	cur.progress = nil
	l.variantSwitchTargets[action.Model] = action.TargetModel
	l.jobs[action.Model] = &job{action: swapAction}
	l.cancelProbeLocked(action.Model)
	invalidated := l.cancelPrefixWarmupLocked(action.Model)
	var published *wire.LocalModelsSnapshot
	if l.current != nil && l.current.Available {
		l.advanceObservedAtLocked()
		l.applyVariantUpgradeOverlaysLocked(l.current)
		l.signalLocked()
		if l.progressTimer != nil {
			l.progressTimer.Stop()
			l.progressTimer = nil
		}
		l.lastProgress = l.now()
		copied := cloneSnapshot(*l.current)
		published = &copied
	}
	l.mu.Unlock()
	if published != nil {
		l.publish(*published)
	}
	l.publishMu.Unlock()
	l.notifyBeforeModelTeardown()
	l.notifyPrefixWarmupInvalidatedModels(invalidated)
	slog.Info("local_models.variant_upgrade_stage_complete_swapping", "model", action.Model, "target", action.TargetModel)
	l.launchDeferredVariantSwap(swapAction, overlayID)
}
