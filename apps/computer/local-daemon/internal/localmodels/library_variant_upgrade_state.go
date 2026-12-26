package localmodels

import (
	"slices"
	"strings"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const (
	variantUpgradeStateDownloading    = "downloading"
	variantUpgradeStatePaused         = "paused"
	variantUpgradeStateVerifying      = "verifying"
	variantUpgradeStateWaitingForIdle = "waiting_for_idle"
	variantUpgradeStateSwitching      = "switching"
	variantUpgradeStateCleaningUp     = "cleaning_up"
	variantUpgradeStateRolledBack     = "rolled_back"
	variantUpgradeStateFailed         = "failed"

	// Matches contracts/openapi/components/local-models.yaml & runner-gateway
	// envelope.schema.json maxLength on variant_update.error_message.
	maxVariantUpgradeErrorMessageLen = 500
)

type variantUpgradeOverlay struct {
	id             uint64
	targetModelID  string
	state          string
	switching      bool
	spaceSaver     bool
	pausing        bool
	cancelling     bool
	supervised     bool
	progress       *wire.LocalModelDownloadProgress
	resumableBytes *uint64
}

type variantUpgradeNotice struct {
	targetModelID  string
	state          string
	errorCode      string
	errorMessage   string
	resumableBytes *uint64
}

type pendingVariantSwap struct {
	action     Action
	cancelling bool
}

type deferredVariantSwapLaunch struct {
	action      Action
	overlayID   uint64
	invalidated []string
}

type variantUpgradeLaunchOpts struct {
	fromDeferred        bool
	preclaimedOverlayID uint64
}

func cloneVariantUpdate(update *wire.LocalModelVariantUpdate) *wire.LocalModelVariantUpdate {
	if update == nil {
		return nil
	}
	copied := *update
	if len(update.BenefitCodes) > 0 {
		copied.BenefitCodes = slices.Clone(update.BenefitCodes)
	}
	copied.DownloadBytes = cloneUint64Ptr(update.DownloadBytes)
	copied.ReusedBytes = cloneUint64Ptr(update.ReusedBytes)
	copied.CoexistDiskNeedBytes = cloneUint64Ptr(update.CoexistDiskNeedBytes)
	copied.ReplaceDiskNeedBytes = cloneUint64Ptr(update.ReplaceDiskNeedBytes)
	copied.ReclaimableOldBytes = cloneUint64Ptr(update.ReclaimableOldBytes)
	copied.DiskFreeBytes = cloneUint64Ptr(update.DiskFreeBytes)
	copied.DiskFitsCoexist = cloneBoolPtr(update.DiskFitsCoexist)
	copied.DiskFitsReplace = cloneBoolPtr(update.DiskFitsReplace)
	copied.ResumableBytes = cloneUint64Ptr(update.ResumableBytes)
	copied.Paused = cloneBoolPtr(update.Paused)
	copied.StagedReady = cloneBoolPtr(update.StagedReady)
	copied.Progress = cloneDownloadProgress(update.Progress)
	copied.SpaceSaverActive = cloneBoolPtr(update.SpaceSaverActive)
	return &copied
}

func (l *Library) isVariantSwitchingLocked(id string) bool {
	overlay := l.variantUpgrades[id]
	return overlay != nil && overlay.switching
}

func (l *Library) hasPendingOrActiveVariantUpgradeLocked(id string) bool {
	if l.variantUpgrades[id] != nil {
		return true
	}
	_, pending := l.pendingVariantSwaps[id]
	return pending
}

func (l *Library) hasActiveVariantUpgradeForTargetLocked(targetID string) bool {
	for _, overlay := range l.variantUpgrades {
		if overlay != nil && overlay.targetModelID == targetID {
			return true
		}
	}
	for _, pending := range l.pendingVariantSwaps {
		if pending.action.TargetModel == targetID {
			return true
		}
	}
	return false
}

func (l *Library) clearVariantUpgradeOverlayLocked(modelID string, overlayID uint64) {
	if cur := l.variantUpgrades[modelID]; cur != nil && (overlayID == 0 || cur.id == overlayID) {
		delete(l.variantUpgrades, modelID)
	}
	delete(l.jobs, modelID)
	l.jobEnded[modelID] = l.commits
}

// applyVariantUpgradeOverlaysLocked overlays live, paused, waiting_for_idle,
// switching, cleaning_up, rolled_back, and failed variant-upgrade states onto
// the installed slot row's variant_update (and matching slots[] entry) without
// mutating model.State so the old variant stays visibly loaded/idle and usable
// during background download. Caller holds l.mu.
func (l *Library) applyVariantUpgradeOverlaysLocked(snapshot *wire.LocalModelsSnapshot) {
	if snapshot == nil || !snapshot.Available {
		return
	}
	present := make(map[string]wire.LocalModel, len(snapshot.Models))
	slotUpdates := make(map[string]*wire.LocalModelVariantUpdate)

	for i := range snapshot.Models {
		model := &snapshot.Models[i]
		present[model.ID] = *model

		active := l.variantUpgrades[model.ID]
		pending, hasPending := l.pendingVariantSwaps[model.ID]
		notice := l.variantUpgradeNotices[model.ID]

		if model.State == "absent" {
			delete(l.variantUpgradeNotices, model.ID)
			delete(l.pendingVariantSwaps, model.ID)
			continue
		}
		if hasPending && model.State != "loaded" {
			delete(l.pendingVariantSwaps, model.ID)
			hasPending = false
		}
		if notice != nil && active == nil && !hasPending {
			if model.VariantUpdate == nil || !model.VariantUpdate.Available {
				delete(l.variantUpgradeNotices, model.ID)
				notice = nil
			}
		}

		// A fenced, cancellation-confirmed overlay stays in l.variantUpgrades
		// until its supervisor exits so new jobs cannot race with teardown,
		// while presenting the row without stale downloading progress.
		if active != nil && active.cancelling {
			active = nil
		}

		if active == nil && !hasPending && notice == nil {
			if model.VariantUpdate != nil {
				cleaned := cloneVariantUpdate(model.VariantUpdate)
				cleaned.UpgradeState = ""
				cleaned.Progress = nil
				cleaned.ErrorCode = ""
				cleaned.ErrorMessage = ""
				cleaned.SpaceSaverActive = nil
				if cleaned.Paused != nil && *cleaned.Paused {
					cleaned.UpgradeState = variantUpgradeStatePaused
				}
				model.VariantUpdate = cleaned
				if model.SlotID != "" {
					slotUpdates[model.SlotID] = cloneVariantUpdate(cleaned)
				}
			}
			continue
		}

		update := cloneVariantUpdate(model.VariantUpdate)
		if update == nil {
			update = &wire.LocalModelVariantUpdate{
				Available: true,
				Policy:    "optional",
			}
		}
		update.UpgradeState = ""
		update.Progress = nil
		update.ErrorCode = ""
		update.ErrorMessage = ""
		update.SpaceSaverActive = nil

		switch {
		case active != nil:
			if update.TargetModelID == "" {
				update.TargetModelID = active.targetModelID
			}
			update.UpgradeState = active.state
			update.Progress = cloneDownloadProgress(active.progress)
			if active.resumableBytes != nil {
				update.ResumableBytes = cloneUint64Ptr(active.resumableBytes)
			}
			if active.spaceSaver {
				v := true
				update.SpaceSaverActive = &v
			}
			paused := active.state == variantUpgradeStatePaused
			update.Paused = &paused
		case hasPending:
			if update.TargetModelID == "" {
				update.TargetModelID = pending.action.TargetModel
			}
			update.UpgradeState = variantUpgradeStateWaitingForIdle
			staged := true
			update.StagedReady = &staged
			paused := false
			update.Paused = &paused
		case notice != nil:
			if update.TargetModelID == "" {
				update.TargetModelID = notice.targetModelID
			}
			update.UpgradeState = notice.state
			update.ErrorCode = notice.errorCode
			update.ErrorMessage = clip(strings.TrimSpace(notice.errorMessage), maxVariantUpgradeErrorMessageLen)
			if notice.resumableBytes != nil {
				update.ResumableBytes = cloneUint64Ptr(notice.resumableBytes)
			}
			if notice.state == variantUpgradeStatePaused {
				paused := true
				update.Paused = &paused
			}
		}
		model.VariantUpdate = update
		if model.SlotID != "" {
			slotUpdates[model.SlotID] = cloneVariantUpdate(update)
		}
	}

	for id := range l.variantUpgradeNotices {
		if _, exists := present[id]; !exists {
			delete(l.variantUpgradeNotices, id)
		}
	}
	for id := range l.pendingVariantSwaps {
		if row, exists := present[id]; !exists || row.State != "loaded" {
			delete(l.pendingVariantSwaps, id)
		}
	}
	for i := range snapshot.Slots {
		if overlaid, ok := slotUpdates[snapshot.Slots[i].SlotID]; ok {
			snapshot.Slots[i].VariantUpdate = overlaid
		}
	}
}

func (l *Library) publishVariantUpgradeSnapshot(immediate bool) {
	l.publishMu.Lock()
	defer l.publishMu.Unlock()
	l.mu.Lock()
	if l.closed || l.current == nil || !l.current.Available {
		l.mu.Unlock()
		return
	}
	l.advanceObservedAtLocked()
	l.applyVariantUpgradeOverlaysLocked(l.current)
	l.signalLocked()
	if immediate {
		if l.progressTimer != nil {
			l.progressTimer.Stop()
			l.progressTimer = nil
		}
		l.lastProgress = l.now()
		published := cloneSnapshot(*l.current)
		l.mu.Unlock()
		l.publish(published)
		return
	}
	l.publishThrottledLocked()
	l.mu.Unlock()
}

func (l *Library) reconcileAfterVariantSwitch(fromModelID, toModelID string, aliasesToPersist slotAliasesSnapshot) {
	l.invalidateEngineUpgradeCaches(fromModelID)
	l.invalidateEngineUpgradeCaches(toModelID)
	tool := l.currentTool()
	if tool == nil || strings.TrimSpace(tool.StateDirectory) == "" {
		return
	}
	stateDir := tool.StateDirectory
	if !aliasesToPersist.empty() {
		writeSlotAliasesSnapshot(stateDir, aliasesToPersist)
	}
	if resumed, hasRecord := ReadResumeLocalModels(stateDir); hasRecord && len(resumed) > 0 {
		updated := false
		next := make([]string, 0, len(resumed))
		for _, id := range resumed {
			if id == fromModelID {
				updated = true
				if !slices.Contains(next, toModelID) {
					next = append(next, toModelID)
				}
				continue
			}
			if !slices.Contains(next, id) {
				next = append(next, id)
			}
		}
		if updated {
			_ = WriteResumeLocalModels(stateDir, next)
		}
	}
}

func (l *Library) recordVariantUpgradeFailure(modelID, targetModelID, code, detail string) {
	if !slices.Contains(errorCodes, code) {
		code = "UNKNOWN_ERROR"
	}
	l.mu.Lock()
	delete(l.variantSwitchTargets, modelID)
	l.variantUpgradeNotices[modelID] = &variantUpgradeNotice{
		targetModelID: targetModelID,
		state:         variantUpgradeStateFailed,
		errorCode:     code,
		errorMessage:  clip(strings.TrimSpace(detail), maxVariantUpgradeErrorMessageLen),
	}
	l.mu.Unlock()
	l.publishVariantUpgradeSnapshot(true)
}
