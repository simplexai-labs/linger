package localmodels

import (
	"context"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const (
	backgroundEngineSwitchCooldown = 5 * time.Minute
	backgroundEngineStageInterval  = 5 * time.Minute
)

func (l *Library) engineSwitchCooldown() time.Duration {
	if l != nil && l.engines.cooldown > 0 {
		return l.engines.cooldown
	}
	return backgroundEngineSwitchCooldown
}

func (u *KitUpdater) requestEngineStaging() {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.engineAutoEnabled || u.closed || u.library == nil {
		return
	}
	select {
	case u.stageRequested <- struct{}{}:
	default:
	}
}

func (u *KitUpdater) canMaintainEngine(ctx context.Context) bool {
	if u == nil || ctx.Err() != nil || u.library == nil {
		return false
	}
	u.mu.Lock()
	enabled := u.engineAutoEnabled && !u.closed
	u.mu.Unlock()
	if !enabled || u.library.isStoppingOrClosed() {
		return false
	}
	tool := u.library.currentTool()
	if tool == nil || !tool.installed() || !tool.SupportsKitHTTPEngineAutoUpdate() {
		return false
	}
	return !ReadOverlay(u.library.stateDirectoryOrTool(tool)).usesIndependentKit()
}

func (u *KitUpdater) isOpBusy() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.opDone != nil || u.closed
}

func (u *KitUpdater) runEngineMaintenance(parent context.Context) {
	ctx, cancel := u.bindOperationContext(parent)
	defer cancel()
	stop := context.AfterFunc(u.library.ctx, cancel)
	defer stop()
	ticker := time.NewTicker(u.library.idleSweepInterval)
	defer ticker.Stop()
	stageTicker := time.NewTicker(backgroundEngineStageInterval)
	defer stageTicker.Stop()
	u.stageEngineUpdates(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-u.stageRequested:
			u.stageEngineUpdates(ctx)
		case <-stageTicker.C:
			u.stageEngineUpdates(ctx)
		case <-ticker.C:
			if u.canMaintainEngine(ctx) && !u.isOpBusy() {
				u.library.sweepIdleEngines(u.library.ctx, ctx)
			}
		}
	}
}

func (u *KitUpdater) stageEngineUpdates(ctx context.Context) {
	if u.canMaintainEngine(ctx) && !u.isOpBusy() && u.library.hasEngineCandidates() {
		u.library.StageDriftedEnginesBackground(ctx, runtime.GOOS, u.isOpBusy)
	}
}

func (l *Library) hasEngineCandidates() bool {
	l.mu.Lock()
	if l.current != nil && l.current.Available {
		defer l.mu.Unlock()
		return len(l.current.Models) > 0
	}
	l.mu.Unlock()
	tool := l.currentTool()
	return tool != nil && tool.StateDirectory != "" && hasLocalModelsOrResume(tool.StateDirectory)
}

func (l *Library) sweepIdleEngines(serviceCtx, ctx context.Context) {
	if !l.lifecycleMu.TryLock() {
		return
	}
	defer l.lifecycleMu.Unlock()
	tool, gen := l.toolHandle.Snapshot()
	if ctx.Err() != nil || tool == nil || !tool.installed() || !tool.SupportsKitHTTPEngineAutoUpdate() || tool.StateDirectory == "" {
		return
	}
	if ReadOverlay(l.stateDirectoryOrTool(tool)).usesIndependentKit() {
		return
	}
	receipts := l.reconcileStagedEngines()
	l.mu.Lock()
	var candidates []engineTarget
	if l.current != nil && l.current.Available && l.engineAutoUpdateConfigEnabledLocked() {
		for _, model := range l.current.Models {
			if target, ok := l.idleEngineTargetLocked(model, receipts[model.ID]); ok {
				candidates = append(candidates, target)
			}
		}
	}
	l.mu.Unlock()
	for _, target := range candidates {
		if ctx.Err() != nil || l.engineUpgradeBlocked(target) {
			continue
		}
		if l.switchIdleEngine(serviceCtx, ctx, tool, gen, target, receipts[target.modelID]) {
			// Let the next tick reassess live memory and activity after a restart.
			return
		}
	}
}

// Start the clock at the first positive status.
func (l *Library) observeEngineReadinessLocked(act *modelActivity, model wire.LocalModel, now time.Time) {
	target, drift := engineDrift(model)
	ready, known := l.engines.ready[target]
	if !drift || known && !ready {
		act.eligibleVersion = ""
	} else if target.version != act.eligibleVersion && (ready || isEngineUpdateAlreadyStaged(model.EngineUpdate)) {
		act.eligibleVersion = target.version
		act.eligibleAt = now
	}
}

func (l *Library) idleEngineTargetLocked(model wire.LocalModel, receipt stagedEngine) (engineTarget, bool) {
	act := l.activity[model.ID]
	if act == nil {
		return engineTarget{}, false
	}
	target, drift := engineDrift(model)
	if model.State != "loaded" || !drift || !l.locallyStagedLocked(target, model.EngineUpdate, receipt) {
		act.eligibleVersion = ""
		return engineTarget{}, false
	}
	now := l.now()
	if act.eligibleVersion != target.version {
		act.eligibleVersion = target.version
		act.eligibleAt = now
		if receipt.TargetVersion == target.version && !receipt.StagedAt.IsZero() {
			act.eligibleAt = receipt.StagedAt
		}
	}
	if receipt.TargetVersion == target.version && receipt.StagedAt.After(act.eligibleAt) {
		act.eligibleAt = receipt.StagedAt
	}
	_, probing := l.probes[model.ID]
	_, warming := l.prefixWarmups[model.ID]
	if l.closed || l.stoppingCount > 0 || l.kitSwitchDone != nil || probing || warming || act.activeLeases > 0 ||
		l.hasPendingOrActiveEngineUpgradeLocked(model.ID) || l.activeJobCountLocked() != 0 {
		return engineTarget{}, false
	}
	cooldown := l.engineSwitchCooldown()
	return target, now.Sub(act.lastUsedAt) >= cooldown &&
		now.Sub(act.loadedAt) >= cooldown && now.Sub(act.eligibleAt) >= cooldown
}

func (l *Library) deferEngineSwitch(target engineTarget) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if act := l.activity[target.modelID]; act != nil && act.eligibleVersion == target.version {
		act.eligibleAt = l.now()
	}
}

func (l *Library) engineTurnLocked(id string) *ensureLoad {
	ensure := l.ensures[id]
	if ensure == nil {
		ensure = &ensureLoad{turn: make(chan struct{}, 1)}
		l.ensures[id] = ensure
	}
	return ensure
}

// Existing turns win. Claim the restart under the same lock used to grant
// inference leases, then keep the turn until Refresh rebinds Kit HTTP chat
// (X-LocalModels-Instance) and publishes the new Pi profile.
func (l *Library) switchIdleEngine(serviceCtx, ctx context.Context, tool *Tool, toolGen uint64, target engineTarget, receipt stagedEngine) bool {
	id := target.modelID
	l.mu.Lock()
	if l.prefetchUserPreempt > 0 || l.prefetchActive {
		l.mu.Unlock()
		return false
	}
	ensure := l.engineTurnLocked(id)
	row := l.rowLocked(func(model wire.LocalModel) bool { return model.ID == id })
	if len(ensure.turn) != 0 || row == nil || row.State != "loaded" {
		l.mu.Unlock()
		return false
	}
	prevInstanceID := l.runtimeByModel[id].instanceID
	prevEndpoint := ""
	if row.Endpoint != nil {
		prevEndpoint = row.Endpoint.BaseURL
	}
	l.mu.Unlock()

	if !l.engineActivityIdle(ctx, tool, toolGen, id, l.engineSwitchCooldown()) {
		l.deferEngineSwitch(target)
		return false
	}

	select {
	case ensure.turn <- struct{}{}:
	default:
		return false
	}
	defer func() { <-ensure.turn }()

	// Skip an in-flight refresh that might still start a probe or warm-up.
	if !l.refreshMu.TryLock() {
		return false
	}

	action := Action{
		Name:          ActionUpgradeEngine,
		Model:         id,
		ApplyStaged:   true,
		PreserveVoice: true,
		CachedFacts:   true,
	}

	l.mu.Lock()
	var (
		claim     *deferredEngineUpgradeLaunch
		launchCtx context.Context
		stopGen   uint64
		piModel   string
	)
	activeTool, activeGen := l.toolHandle.Snapshot()
	row = l.rowLocked(func(model wire.LocalModel) bool { return model.ID == id })
	sameEndpoint := row != nil && (prevEndpoint == "" || (row.Endpoint != nil && row.Endpoint.BaseURL == prevEndpoint))
	sameInstance := prevInstanceID == "" || l.runtimeByModel[id].instanceID == prevInstanceID
	if activeTool != nil && activeGen == toolGen && row != nil && sameEndpoint && sameInstance &&
		l.current != nil && l.current.Available && ctx.Err() == nil &&
		!l.prefetchActive && l.prefetchUserPreempt == 0 && l.engineAutoUpdateConfigEnabledLocked() {
		if current, ok := l.idleEngineTargetLocked(*row, receipt); ok && current == target {
			piModel = row.PiModel
			claim = l.prepareSilentEngineSwitchLocked(id, piModel, action)
			if claim != nil {
				launchCtx = l.launchCtx
				stopGen = l.stopGen
				l.wg.Add(1)
				if l.activePreLaunch == 0 {
					l.preLaunchZero = make(chan struct{})
				}
				l.activePreLaunch++
			}
		}
	}
	l.mu.Unlock()
	l.refreshMu.Unlock()
	if claim == nil {
		return false
	}
	defer func() {
		l.leavePreLaunch()
		l.wg.Done()
	}()

	l.notifyBeforeModelTeardown()
	l.notifyPrefixWarmupInvalidatedModels(claim.invalidated)

	swapCtx, cancel := context.WithTimeout(ctx, l.actionTimeout)
	stopWatch := context.AfterFunc(launchCtx, cancel)
	deferred := l.applyStaged(swapCtx, tool, toolGen, target, action)
	stopWatch()
	cancel()

	if deferred {
		l.deferEngineSwitch(target)
		l.releasePreclaimedEngineUpgrade(id, claim.overlayID)
		return true
	}

	l.rebindSwitchedEngine(serviceCtx, id, piModel, claim.overlayID, stopGen)
	l.releasePreclaimedEngineUpgrade(id, claim.overlayID)
	if serviceCtx.Err() == nil && launchCtx.Err() == nil {
		l.runtimeChanged()
	}
	return true
}

// rebindSwitchedEngine runs a full Refresh while ensure.turn and the silent
// restarting overlay remain held so client.bindChat and SyncLocalPiProfile
// write the new X-LocalModels-Instance header to models.json before waiting
// EnsureLoaded or AcquireUse callers proceed.
func (l *Library) rebindSwitchedEngine(ctx context.Context, id, piModel string, overlayID, stopGen uint64) {
	l.mu.Lock()
	claim := l.engineUpgrades[id]
	if l.closed || claim == nil || claim.id != overlayID || l.stopGen != stopGen {
		l.mu.Unlock()
		return
	}
	if strings.TrimSpace(piModel) != "" {
		if l.engines.unpublished == nil {
			l.engines.unpublished = make(map[string]unpublishedEngine)
		}
		l.engines.unpublished[id] = unpublishedEngine{piModel: piModel}
	}
	l.mu.Unlock()

	if ctx == nil {
		ctx = l.ctx
	}
	if ctx.Err() == nil {
		l.Refresh(ctx)
	}

	l.mu.Lock()
	entry, stillUnpublished := l.engines.unpublished[id]
	l.mu.Unlock()
	if stillUnpublished && entry.committedSpecGen == 0 {
		l.markModelsUnloaded(map[string]struct{}{id: {}})
		l.reconcile(unavailable(CodeToolFailed, "", l.now()))
	}
}

// An authoritative snapshot and synced profile resolve each pending selector.
func (l *Library) resolveRestartedModelsLocked(snapshot wire.LocalModelsSnapshot, minCatalog uint64) bool {
	resolved := false
	for id, entry := range l.engines.unpublished {
		if minCatalog != 0 && (entry.committedSpecGen == 0 || minCatalog < entry.committedSpecGen) {
			continue
		}
		index := slices.IndexFunc(snapshot.Models, func(row wire.LocalModel) bool { return row.ID == id })
		if index < 0 {
			delete(l.engines.unpublished, id)
			resolved = true
			continue
		}
		row := snapshot.Models[index]
		if row.State != "loaded" || strings.TrimSpace(row.PiModel) == "" || slices.ContainsFunc(l.specs, func(spec DirectPiModelSpec) bool {
			return sameLocalPiModel(spec.PiModel, row.PiModel) && (spec.BaseURL != "" || spec.kit != nil)
		}) {
			delete(l.engines.unpublished, id)
			resolved = true
		}
	}
	return resolved
}

func hasLocalModelsOrResume(stateDir string) bool {
	if info, err := os.Lstat(ResumeModelsFile(stateDir)); err == nil && info.Mode().IsRegular() {
		return true
	}
	scan := readDiskModelRecords(stateDir)
	if scan.fromRuntimeIndex {
		scan.records = mergeDiskRecords(scan.records, scanLibraryModelFiles(stateDir).records)
	}
	for _, rec := range scan.records {
		if rec.State != "absent" {
			return true
		}
	}
	return false
}
