package localmodels

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

const (
	defaultKitPrefetchCooldown = 5 * time.Minute
	maxPrefetchCooldownEntries = 16
	maxPrefetchVersionLen      = 128
)

type kitPrefetchState struct {
	stageMu            sync.Mutex
	recent             map[string]time.Time
	goos               string
	suppressFailNotify atomic.Bool
}

func (u *KitUpdater) suppressedPrefetchFailStatus(code, message, curVer string, curOrig KitOrigin) (KitUpdateStatus, bool) {
	if u == nil || !u.prefetch.suppressFailNotify.Load() {
		return KitUpdateStatus{}, false
	}
	return KitUpdateStatus{
		State:          KitUpdateStateFailed,
		CurrentVersion: curVer,
		CurrentOrigin:  curOrig,
		ErrorCode:      code,
		ErrorMessage:   message,
	}, true
}

// TriggerAppUpdatePrefetch runs pre-restart parallel prefetch in response to
// an app update download starting in Desktop when automatic runtime updates
// are enabled:
//
//   - Phase 1: syncs signed channels/v4/stable non-prerelease npm-package-v2
//     thin localmodels kits through KitUpdater's full Ed25519, SHA-256,
//     smoke-test, job-quiescence, and rollback pipeline without bypassing
//     minLingerVersion or interrupting active inference leases.
//   - Phase 2: sequentially stages (--stage-only) drifted installed models
//     one at a time without restarting loaded servers or surfacing failure
//     banners, yielding cleanly to user actions and cancellation.
//
// targetAppVersion and source are strictly local dedupe and structured log
// metadata; neither is ever sent in any outbound HTTP URL, query, or header.
func (u *KitUpdater) TriggerAppUpdatePrefetch(ctx context.Context, targetAppVersion, source string) {
	if u == nil {
		return
	}
	normalizedVersion, ok := normalizePrefetchTargetVersion(targetAppVersion)
	if !ok {
		u.logger.Debug("localmodels.kit_prefetch.skipped", "reason", "invalid_target_app_version")
		return
	}
	normalizedSource := normalizePrefetchSource(source)

	opCtx, finish := u.beginAppUpdateSync(ctx)
	if finish == nil {
		return
	}
	defer finish()

	if !u.recordPrefetchVersion(normalizedVersion) {
		u.logger.Debug("localmodels.kit_prefetch.skipped",
			"reason", "cooldown",
			"target_app_version", normalizedVersion,
			"source", normalizedSource,
		)
		return
	}

	u.logger.Info("localmodels.kit_prefetch.started",
		"target_app_version", normalizedVersion,
		"source", normalizedSource,
	)

	phase1 := u.runPrefetchPhase1(opCtx, normalizedVersion, normalizedSource, nil)
	if phase1.outcome == prefetchPhase1Busy {
		// A manual operation can win the race after the initial busy check.
		delete(u.prefetch.recent, normalizedVersion)
	}
	var phase2 prefetchPhase2Result
	if opCtx.Err() == nil && (phase1.outcome == prefetchPhase1Applied || phase1.outcome == prefetchPhase1UpToDate) {
		phase2 = u.runPrefetchPhase2(opCtx, phase1.outcome == prefetchPhase1Applied, phase1.appliedVersion)
	}

	u.logger.Info("localmodels.kit_prefetch.completed",
		"target_app_version", normalizedVersion,
		"source", normalizedSource,
		"phase1_outcome", string(phase1.outcome),
		"applied_version", phase1.appliedVersion,
		"phase2_staged", phase2.staged,
		"phase2_skipped", phase2.skipped,
		"phase2_deferred", phase2.deferred,
		"phase2_yielded", phase2.yielded,
		"phase2_failed", phase2.failed,
	)
}

// App downloads, startup restore and recovery share the periodic updater's
// cancellation slot. Never queue them behind an operation the owner started.
func (u *KitUpdater) beginAppUpdateSync(ctx context.Context) (context.Context, func()) {
	if !u.canRunAppUpdatePrefetch(ctx) || !u.backgroundMu.TryLock() {
		return nil, nil
	}
	u.mu.Lock()
	if u.closed || u.opBusy {
		u.mu.Unlock()
		u.backgroundMu.Unlock()
		return nil, nil
	}
	u.wg.Add(1)
	u.mu.Unlock()

	opCtx, cancel := u.bindOperationContext(ctx)
	if enabled, _ := u.registerAutoApply(cancel); !enabled {
		cancel()
		u.wg.Done()
		u.backgroundMu.Unlock()
		return nil, nil
	}
	return opCtx, func() {
		u.unregisterAutoApply()
		cancel()
		u.wg.Done()
		u.backgroundMu.Unlock()
	}
}

func (u *KitUpdater) canRunAppUpdatePrefetch(ctx context.Context) bool {
	if u == nil || u.disabled {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if disabled, _ := u.isAutoApplyDisabled(); disabled {
		return false
	}
	if u.toolHandle == nil || u.toolHandle.ActiveOrigin() == KitOriginDev || IsDevLocalModelsEnvironment(u.environment) {
		return false
	}
	if !u.hasInstalledTool() {
		return false
	}
	if u.library != nil && u.library.isStoppingOrClosed() {
		return false
	}
	return true
}

func (u *KitUpdater) hasInstalledTool() bool {
	if u == nil || u.toolHandle == nil {
		return false
	}
	tool := u.toolHandle.Current()
	if tool == nil || !tool.installed() {
		return false
	}
	if u.library != nil && !u.library.HasInstalledTool() {
		return false
	}
	return true
}

func (u *KitUpdater) isOpBusy() bool {
	if u == nil {
		return false
	}
	u.mu.Lock()
	busy := u.opBusy || u.closed
	u.mu.Unlock()
	return busy
}

func (u *KitUpdater) prefetchGOOS() string {
	override := strings.TrimSpace(u.prefetch.goos)
	if override != "" {
		return override
	}
	return runtime.GOOS
}

// The caller holds backgroundMu for both phases.
func (u *KitUpdater) recordPrefetchVersion(normalizedVersion string) bool {
	now := u.now()
	for version, recordedAt := range u.prefetch.recent {
		age := now.Sub(recordedAt)
		if age >= defaultKitPrefetchCooldown || age < 0 {
			delete(u.prefetch.recent, version)
		}
	}
	if _, exists := u.prefetch.recent[normalizedVersion]; exists {
		return false
	}
	if u.prefetch.recent == nil {
		u.prefetch.recent = make(map[string]time.Time)
	}
	for len(u.prefetch.recent) >= maxPrefetchCooldownEntries {
		var oldestKey string
		var oldestTime time.Time
		for k, ts := range u.prefetch.recent {
			if oldestKey == "" || ts.Before(oldestTime) {
				oldestKey = k
				oldestTime = ts
			}
		}
		if oldestKey == "" {
			break
		}
		delete(u.prefetch.recent, oldestKey)
	}
	u.prefetch.recent[normalizedVersion] = now
	return true
}

func normalizePrefetchTargetVersion(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) > 1 && (trimmed[0] == 'v' || trimmed[0] == 'V') {
		trimmed = strings.TrimSpace(trimmed[1:])
	}
	if trimmed == "" || len(trimmed) > maxPrefetchVersionLen {
		return "", false
	}
	for _, r := range trimmed {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", false
		}
	}
	return trimmed, true
}

func normalizePrefetchSource(raw string) string {
	switch strings.TrimSpace(raw) {
	case "desktop_shell":
		return "desktop_shell"
	case "app_bundle":
		return "app_bundle"
	default:
		return "unknown"
	}
}

type prefetchPhase1Outcome string

const (
	prefetchPhase1Applied      prefetchPhase1Outcome = "applied"
	prefetchPhase1UpToDate     prefetchPhase1Outcome = "up_to_date"
	prefetchPhase1Incompatible prefetchPhase1Outcome = "incompatible"
	prefetchPhase1Busy         prefetchPhase1Outcome = "busy"
	prefetchPhase1Canceled     prefetchPhase1Outcome = "canceled"
	prefetchPhase1RolledBack   prefetchPhase1Outcome = "rolled_back"
	prefetchPhase1Failed       prefetchPhase1Outcome = "failed"
)

type prefetchPhase1Result struct {
	outcome        prefetchPhase1Outcome
	appliedVersion string
}

// prefetchPhase1PolicyFilter restricts pre-restart prefetch strictly to stable,
// non-prerelease, dual-layer npm-package-v2 thin kits.
func prefetchPhase1PolicyFilter(manifest KitManifestV2) string {
	if manifest.Channel != KitChannelStable {
		return "non_stable_channel"
	}
	if IsPrereleaseVersion(manifest.Version) {
		return "prerelease_version"
	}
	if manifest.Compatibility.ArchiveLayout != SupportedKitArchiveLayoutV2 {
		return "non_thin_archive_layout"
	}
	return ""
}

func (u *KitUpdater) fetchPrefetchPhase1Manifest(
	ctx context.Context,
	feedURL, curVer, targetVersion, source string,
) (rawManifest []byte, sig string, fromPrimaryFeed bool, earlyResult *prefetchPhase1Result) {
	if strings.HasSuffix(feedURL, "/manifest.json") {
		var fetchErr error
		rawManifest, sig, fetchErr = u.fetchManifestPair(ctx, feedURL, feedURL+".sig")
		if fetchErr != nil {
			if ctx.Err() != nil {
				return nil, "", false, &prefetchPhase1Result{outcome: prefetchPhase1Canceled}
			}
			u.logger.Warn("localmodels.kit_prefetch.phase1_fetch_failed", "error", fetchErr)
			return nil, "", false, &prefetchPhase1Result{outcome: prefetchPhase1Failed}
		}
		return rawManifest, sig, false, nil
	}

	// Strictly probe the contract-major v4 stable thin-kit channel. Never
	// probe next or fall back to legacy monolithic v1 root feeds on 404/403.
	v4URL := fmt.Sprintf("%s/channels/v%d/%s/manifest.json", strings.TrimRight(feedURL, "/"), SupportedKitCLIContractMajorV4, KitChannelStable)
	var v4Err error
	rawManifest, sig, v4Err = u.fetchManifestPair(ctx, v4URL, v4URL+".sig")
	switch {
	case v4Err == nil:
		return rawManifest, sig, true, nil
	case ctx.Err() != nil:
		return nil, "", false, &prefetchPhase1Result{outcome: prefetchPhase1Canceled}
	case isTrackNotPublishedError(v4Err):
		u.logger.Info("localmodels.kit_prefetch.phase1_v4_track_unpublished",
			"target_app_version", targetVersion,
			"source", source,
		)
		return nil, "", false, &prefetchPhase1Result{outcome: prefetchPhase1UpToDate}
	case !u.disableNpmFallback:
		u.logger.Info("localmodels.kit_prefetch.phase1_fallback_npm", "error", v4Err)
		var fbErr error
		rawManifest, sig, fbErr = u.fetchManifestViaNpmFallback(ctx, feedURL, KitChannelStable, curVer)
		if fbErr != nil {
			if ctx.Err() != nil {
				return nil, "", false, &prefetchPhase1Result{outcome: prefetchPhase1Canceled}
			}
			u.logger.Warn("localmodels.kit_prefetch.phase1_fetch_failed", "error", fbErr)
			return nil, "", false, &prefetchPhase1Result{outcome: prefetchPhase1Failed}
		}
		return rawManifest, sig, false, nil
	default:
		u.logger.Warn("localmodels.kit_prefetch.phase1_fetch_failed", "error", v4Err)
		return nil, "", false, &prefetchPhase1Result{outcome: prefetchPhase1Failed}
	}
}

func (u *KitUpdater) runPrefetchPhase1(ctx context.Context, targetVersion, source string, startupApply chan<- struct{}) prefetchPhase1Result {
	u.mu.Lock()
	generation, busy := u.opGeneration, u.opBusy || u.closed
	u.mu.Unlock()
	if busy {
		return prefetchPhase1Result{outcome: prefetchPhase1Busy}
	}
	if ctx.Err() != nil {
		return prefetchPhase1Result{outcome: prefetchPhase1Canceled}
	}
	if !u.hasInstalledTool() {
		return prefetchPhase1Result{outcome: prefetchPhase1Failed}
	}

	manifestCtx := ctx
	if startupApply != nil {
		var cancel context.CancelFunc
		manifestCtx, cancel = context.WithTimeout(ctx, startupManifestTimeout)
		defer cancel()
	}
	before, _, _, _ := u.inspectCurrentKit()
	feedURL := strings.TrimSpace(u.feedBaseURL)
	if err := u.validateFetchURL(feedURL); err != nil {
		u.logger.Warn("localmodels.kit_prefetch.phase1_invalid_feed", "error", err)
		return prefetchPhase1Result{outcome: prefetchPhase1Failed}
	}

	rawManifest, sig, fromPrimaryFeed, early := u.fetchPrefetchPhase1Manifest(manifestCtx, feedURL, before, targetVersion, source)
	if early != nil {
		return *early
	}

	if manifestCtx.Err() != nil {
		return prefetchPhase1Result{outcome: prefetchPhase1Canceled}
	}
	curVer, curOrig, activeSeq, activeChan := u.inspectCurrentKit()
	evalRes := u.evaluateFetchedManifest(kitManifestEvalContext{
		verifyOpts:       u.verifyManifestOptions(),
		feedURL:          feedURL,
		isDirectManifest: strings.HasSuffix(feedURL, "/manifest.json"),
		requestedChannel: KitChannelStable,
		baselineVer:      u.effectiveBaselineVersion(curVer),
		curVer:           curVer,
		activeSeq:        activeSeq,
		activeChan:       activeChan,
		checkedAt:        u.now().UTC(),
		policyFilter:     prefetchPhase1PolicyFilter,
	}, KitChannelStable, rawManifest, sig, fromPrimaryFeed)

	if manifestCtx.Err() != nil {
		return prefetchPhase1Result{outcome: prefetchPhase1Canceled}
	}
	switch evalRes.outcome {
	case kitEvalEligible:
		if startupApply != nil {
			startupApply <- struct{}{}
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, startupApplyTimeout)
			defer cancel()
		}
		return u.applyPrefetchCandidate(ctx, evalRes.candidate, curVer, curOrig, generation)
	case kitEvalPolicyRejected:
		u.logger.Info("localmodels.kit_prefetch.phase1_manifest_rejected",
			"reason", evalRes.policyReason,
			"channel", evalRes.manifest.Channel,
			"archive_layout", evalRes.manifest.Compatibility.ArchiveLayout,
			"version", evalRes.manifest.Version,
		)
		return prefetchPhase1Result{outcome: prefetchPhase1UpToDate}
	case kitEvalAlreadyAtOrAbove, kitEvalRolloutKillSwitch, kitEvalRolloutPartialExcluded, kitEvalRejected:
		return prefetchPhase1Result{outcome: prefetchPhase1UpToDate}
	case kitEvalIncompatible:
		u.logger.Info("localmodels.kit_prefetch.phase1_incompatible",
			"target_app_version", targetVersion,
			"source", source,
			"candidate_version", evalRes.incompatible.version,
			"reason", evalRes.incompatible.reason,
			"min_linger_version", evalRes.incompatible.minLingerVersion,
			"current_linger_version", u.lingerVersion,
		)
		return prefetchPhase1Result{outcome: prefetchPhase1Incompatible}
	default:
		if evalRes.errCode == "channel_disallowed" {
			u.logger.Info("localmodels.kit_prefetch.phase1_manifest_rejected",
				"reason", evalRes.errCode,
				"channel", evalRes.manifest.Channel,
				"version", evalRes.manifest.Version,
			)
			return prefetchPhase1Result{outcome: prefetchPhase1UpToDate}
		}
		u.logger.Warn("localmodels.kit_prefetch.phase1_eval_failed",
			"code", evalRes.errCode,
			"error", evalRes.err,
		)
		return prefetchPhase1Result{outcome: prefetchPhase1Failed}
	}
}

func (u *KitUpdater) applyPrefetchCandidate(
	ctx context.Context,
	cand *verifiedKitCandidate,
	curVer string,
	curOrig KitOrigin,
	generation uint64,
) prefetchPhase1Result {
	stage := kitStage{KitUpdater: u}
	staged, stageErr := stage.stageAndVerifyCandidate(ctx, cand, curVer, curOrig)
	if stageErr != nil {
		if ctx.Err() != nil {
			return prefetchPhase1Result{outcome: prefetchPhase1Canceled}
		}
		u.logger.Warn("localmodels.kit_prefetch.phase1_stage_failed",
			"version", cand.manifest.Version,
			"error", stageErr,
		)
		return prefetchPhase1Result{outcome: prefetchPhase1Failed}
	}

	// A completed manual operation also invalidates the fetch, including
	// a rollback to the same version or a user rejection of this target.
	if err := u.acquireOpSince(&generation); err != nil {
		if errors.Is(err, context.Canceled) {
			return prefetchPhase1Result{outcome: prefetchPhase1Canceled}
		}
		return prefetchPhase1Result{outcome: prefetchPhase1Busy}
	}
	defer u.releaseOp()
	if ctx.Err() != nil {
		return prefetchPhase1Result{outcome: prefetchPhase1Canceled}
	}
	if active, origin, _, _ := u.inspectCurrentKit(); active != curVer || origin != curOrig ||
		IsKitRejected(u.toolsRoot, cand.manifest.Version, cand.kit.SHA256) {
		return prefetchPhase1Result{outcome: prefetchPhase1Busy}
	}

	u.mu.Lock()
	prevStatus := cloneKitUpdateStatus(u.status)
	u.mu.Unlock()

	restorePriorStatus := func() {
		u.updateStatus(func(s *KitUpdateStatus) {
			if prevStatus.State == KitUpdateStateChecking ||
				prevStatus.State == KitUpdateStateDownloading ||
				prevStatus.State == KitUpdateStateVerifying ||
				prevStatus.State == KitUpdateStateWaitingForJobs ||
				prevStatus.State == KitUpdateStateActivating {
				s.State = KitUpdateStateIdle
				s.DownloadBytes = 0
				s.DownloadedBytes = 0
				s.SpeedBps = 0
				return
			}
			// The owner may have opted out during staging.
			prevStatus.setAutoUpdatePreference(u.effectiveAutoUpdateEnabledLocked())
			*s = prevStatus
			s.DownloadedBytes = 0
			s.SpeedBps = 0
			if prevStatus.State != KitUpdateStateAvailable {
				s.DownloadBytes = 0
			}
		})
	}

	status, actErr := func() (KitUpdateStatus, error) {
		u.prefetch.suppressFailNotify.Store(true)
		defer u.prefetch.suppressFailNotify.Store(false)
		return u.activateStagedKit(ctx, cand, staged, true)
	}()
	if actErr != nil {
		if status.State == KitUpdateStateRolledBack {
			restorePriorStatus()
			return prefetchPhase1Result{outcome: prefetchPhase1RolledBack}
		}
		restorePriorStatus()
		if ctx.Err() != nil || errors.Is(actErr, errAutoUpdateDisabledByUser) {
			return prefetchPhase1Result{outcome: prefetchPhase1Canceled}
		}
		u.logger.Warn("localmodels.kit_prefetch.phase1_activate_failed",
			"version", cand.manifest.Version,
			"error", actErr,
		)
		return prefetchPhase1Result{outcome: prefetchPhase1Failed}
	}

	return prefetchPhase1Result{
		outcome:        prefetchPhase1Applied,
		appliedVersion: cand.manifest.Version,
	}
}

type prefetchPhase2Result struct {
	staged   int
	skipped  int
	deferred int
	yielded  int
	failed   int
}

func (u *KitUpdater) runPrefetchPhase2(ctx context.Context, kitJustApplied bool, appliedVersion string) prefetchPhase2Result {
	var res prefetchPhase2Result
	if disabled, _ := u.isAutoApplyDisabled(); disabled {
		return res
	}
	if !u.prefetch.stageMu.TryLock() {
		return res
	}
	defer u.prefetch.stageMu.Unlock()
	if ctx.Err() != nil || u.library == nil || !u.library.HasInstalledTool() || u.library.isStoppingOrClosed() {
		return res
	}
	tool := u.library.currentTool()
	if tool == nil || !tool.installed() || !tool.SupportsEngineUpgrade() {
		return res
	}

	snap := u.library.Snapshot()
	needsRefresh := snap == nil || !snap.Available || !tool.SupportsVersionedEngineStaging()
	if !needsRefresh && kitJustApplied && appliedVersion != "" {
		if normalizeToolVersion(snap.ToolVersion) != normalizeToolVersion(appliedVersion) {
			needsRefresh = true
		}
	}
	if needsRefresh {
		refreshed := u.library.Refresh(ctx)
		snap = &refreshed
	}
	if ctx.Err() != nil || snap == nil || !snap.Available {
		return res
	}

	tool = u.library.currentTool()
	if tool == nil || tool.StateDirectory == "" || !tool.installed() || !tool.SupportsEngineUpgrade() {
		return res
	}
	effectiveGOOS := u.prefetchGOOS()
	u.library.reconcileStagedEngines()

	for _, model := range snap.Models {
		if ctx.Err() != nil || u.library.isStoppingOrClosed() || u.isOpBusy() {
			break
		}
		state := effectivePrefetchModelState(model)
		if state != "loaded" && state != "idle" {
			continue
		}
		if _, drift := engineDrift(model); !drift {
			continue
		}

		outcome := u.library.stageEngineUpgradeBackground(ctx, model.ID, effectiveGOOS, u.isOpBusy)
		switch outcome.status {
		case prefetchStageStaged:
			res.staged++
		case prefetchStageCanceled:
			return res
		case prefetchStageYielded:
			res.yielded++
			if outcome.userBusy {
				return res
			}
		case prefetchStageDeferred:
			res.deferred++
		case prefetchStageSkipped:
			res.skipped++
		case prefetchStageFailed:
			res.failed++
		}
	}

	if res.staged > 0 && ctx.Err() == nil && !u.library.isStoppingOrClosed() {
		_ = u.library.Refresh(ctx)
		u.library.reconcileStagedEngines()
	}
	return res
}
