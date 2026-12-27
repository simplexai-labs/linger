package localmodels

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/kitpolicy"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const (
	defaultEnginePrefetchPerModelTimeout = 10 * time.Minute
	enginePrefetchYieldPollInterval      = 250 * time.Millisecond
	prefetchYieldWaitBudget              = 7 * time.Second
)

// EnginePrefetchReport summarizes one background --stage-only engine pre-warming pass.
type EnginePrefetchReport struct {
	Staged    []string
	Skipped   []string
	Failed    []string
	Preempted bool
}

func isPrefetchBusyCode(code string) bool {
	switch strings.ToUpper(strings.TrimSpace(code)) {
	case "BUSY", "JOB_RUNNING", "MODEL_BUSY", "LOCK_BUSY", "CANCELLED", "CANCELED":
		return true
	default:
		return false
	}
}

func foregroundPrefetchContext(ctx, lifetime context.Context, deadline time.Time) (context.Context, func()) {
	if ctx == nil {
		ctx = context.Background()
	}
	var wait context.Context
	var cancel context.CancelFunc
	if deadline.IsZero() {
		wait, cancel = context.WithCancel(ctx)
	} else {
		wait, cancel = context.WithDeadline(ctx, deadline)
	}
	stop := func() bool { return false }
	if lifetime != nil {
		stop = context.AfterFunc(lifetime, cancel)
	}
	return wait, func() { stop(); cancel() }
}

func prefetchBusyRefusal() *wire.LocalModelActionRefusal {
	return &wire.LocalModelActionRefusal{Code: CodeModelBusy, Detail: "engine staging is still stopping"}
}

// CancelBackgroundEnginePrefetch cancels any in-flight background --stage-only
// engine prefetch pass and waits for its Kit job cancellation to settle.
func (l *Library) CancelBackgroundEnginePrefetch(ctx context.Context) error {
	if l == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	l.mu.Lock()
	l.cancelBackgroundPrefetchLocked()
	done := l.prefetchDone
	l.mu.Unlock()
	return waitPrefetchDone(ctx, done)
}

func (l *Library) beginUserPrefetchPreemption(ctx context.Context) (func(), error) {
	if l == nil {
		return func() {}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	l.mu.Lock()
	l.prefetchUserPreempt++
	l.cancelBackgroundPrefetchLocked()
	done := l.prefetchDone
	l.mu.Unlock()
	var once sync.Once
	release := func() {
		once.Do(func() {
			l.mu.Lock()
			if l.prefetchUserPreempt > 0 {
				l.prefetchUserPreempt--
			}
			l.mu.Unlock()
		})
	}
	if err := waitPrefetchDone(ctx, done); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func waitPrefetchDone(ctx context.Context, done <-chan struct{}) error {
	if done == nil {
		return nil
	}
	timer := time.NewTimer(prefetchYieldWaitBudget)
	defer timer.Stop()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("engine staging did not stop")
	}
}

// StageDriftedEnginesBackground runs sequential, low-priority `--stage-only`
// engine pre-warming via Kit HTTP (`POST /v1/library/actions`) for installed
// models whose inference engine drifted after a localmodels kit swap.
//
// Invariants:
//   - Processes at most one model at a time (never parallel).
//   - Never wakes remote HTTPS Kits or dormant Kits, never restarts a loaded
//     inference server, and never emits user-facing engine-upgrade notices.
//   - Yields immediately when a user library action starts, active CLI jobs or
//     inference leases are present, `shouldYield()` returns true, a Kit swap
//     begins, or the Library/context is shutting down.
//   - Honors the Kit's platform exclusions for loaded engines and persisted
//     `engine-upgrade-rejected.json` backoff.
func (l *Library) StageDriftedEnginesBackground(
	ctx context.Context,
	goos string,
	shouldYield func() bool,
) EnginePrefetchReport {
	var report EnginePrefetchReport
	if l == nil {
		return report
	}
	if ctx == nil {
		ctx = l.ctx
	}
	if goos == "" {
		goos = runtime.GOOS
	}

	tool := l.currentTool()
	if tool == nil || !tool.installed() || !tool.SupportsEngineUpgrade() {
		return report
	}
	if ReadOverlay(l.stateDirectoryOrTool(tool)).usesIndependentKit() {
		return report
	}

	l.mu.Lock()
	if l.closed || l.stoppingCount > 0 || l.kitSwitchDone != nil || l.prefetchUserPreempt > 0 || l.prefetchActive {
		l.mu.Unlock()
		report.Preempted = true
		return report
	}
	runCtx, cancel := context.WithCancel(ctx)
	stopWatch := context.AfterFunc(l.ctx, cancel)
	doneCh := make(chan struct{})
	l.prefetchCancel = cancel
	l.prefetchActive = true
	l.prefetchDone = doneCh
	l.mu.Unlock()

	defer func() {
		stopWatch()
		cancel()
		l.mu.Lock()
		l.prefetchActive = false
		l.prefetchCancel = nil
		if l.prefetchDone == doneCh {
			l.prefetchDone = nil
		}
		l.mu.Unlock()
		close(doneCh)
	}()

	isBusy := func() bool {
		if runCtx.Err() != nil {
			return true
		}
		if shouldYield != nil && shouldYield() {
			return true
		}
		if ReadOverlay(l.stateDirectoryOrTool(l.currentTool())).usesIndependentKit() {
			return true
		}
		l.mu.Lock()
		preempted := l.closed || l.stoppingCount > 0 || l.kitSwitchDone != nil || l.prefetchUserPreempt > 0
		l.mu.Unlock()
		if preempted {
			return true
		}
		return l.ActiveJobCount() > 0 || l.ActiveInferenceLeaseCount() > 0
	}

	if isBusy() {
		report.Preempted = true
		return report
	}

	snap := l.Snapshot()
	if snap == nil || !snap.Available {
		refreshed := l.Refresh(runCtx)
		snap = &refreshed
	}
	if snap == nil || !snap.Available {
		return report
	}

	receipts := l.reconcileStagedEngines()

	type candidate struct {
		id            string
		state         string
		engine        string
		targetVersion string
		update        *wire.LocalModelEngineUpdate
	}
	var candidates []candidate
	for _, model := range snap.Models {
		if model.State != "idle" && model.State != "loaded" {
			continue
		}
		target, drift := engineDrift(model)
		if !drift {
			continue
		}
		candidates = append(candidates, candidate{
			id:            model.ID,
			state:         model.State,
			engine:        model.Engine,
			targetVersion: target.version,
			update:        model.EngineUpdate,
		})
	}
	if len(candidates) == 0 {
		return report
	}

	for _, cand := range candidates {
		if isBusy() {
			report.Preempted = true
			return report
		}

		if shouldSkipBackgroundPrefetchForModel(goos, cand.state, cand.engine) {
			report.Skipped = append(report.Skipped, cand.id)
			continue
		}

		target := engineTarget{modelID: cand.id, version: cand.targetVersion}
		if l.engineUpgradeBlocked(target) {
			report.Skipped = append(report.Skipped, cand.id)
			continue
		}

		l.mu.Lock()
		_, jobRunning := l.jobs[cand.id]
		hasUpgrade := l.hasPendingOrActiveEngineUpgradeLocked(cand.id)
		unloading := l.isUnloadingLocked(cand.id)
		alreadyStaged := l.locallyStagedLocked(target, cand.update, receipts[cand.id])
		l.mu.Unlock()
		if jobRunning || hasUpgrade || unloading || alreadyStaged {
			report.Skipped = append(report.Skipped, cand.id)
			continue
		}

		currentTool, gen := l.toolHandle.Snapshot()
		if currentTool == nil || !currentTool.installed() || !currentTool.SupportsEngineUpgrade() ||
			ReadOverlay(l.stateDirectoryOrTool(currentTool)).usesIndependentKit() {
			report.Preempted = true
			return report
		}

		stageAction := Action{
			Name:      ActionUpgradeEngine,
			Model:     cand.id,
			StageOnly: true,
		}
		stageCtx, stageCancel := context.WithTimeout(runCtx, defaultEnginePrefetchPerModelTimeout)
		var stopYieldWatcher func()
		if shouldYield != nil {
			watchDone := make(chan struct{})
			go func() {
				ticker := time.NewTicker(enginePrefetchYieldPollInterval)
				defer ticker.Stop()
				for {
					select {
					case <-watchDone:
						return
					case <-stageCtx.Done():
						return
					case <-ticker.C:
						if shouldYield() {
							stageCancel()
							return
						}
					}
				}
			}()
			stopYieldWatcher = func() { close(watchDone) }
		}
		out, exitCode, err := l.runUpgradeAction(stageCtx, currentTool, gen, stageAction)
		if stopYieldWatcher != nil {
			stopYieldWatcher()
		}
		stageCancel()

		if runCtx.Err() != nil || isBusy() {
			report.Preempted = true
			return report
		}

		errCode := ""
		if out.lastError != nil {
			errCode = out.lastError.effectiveCode()
		}
		if isPrefetchBusyCode(errCode) {
			report.Preempted = true
			return report
		}

		stageOK := out.stageDone == nil || out.stageDone.OK == nil || *out.stageDone.OK
		resultOK := out.finalResult == nil || out.finalResult.OK == nil || *out.finalResult.OK
		if err == nil && exitCode == 0 && out.finalResult != nil && slices.Contains(out.finalResult.Skipped, cand.id) {
			report.Skipped = append(report.Skipped, cand.id)
			continue
		}
		if err != nil || exitCode != 0 || !stageOK || !resultOK || out.lastError != nil {
			if deterministicEngineFailure(errCode) {
				l.recordEngineOutcome(target, engineRejected)
			} else if cand.targetVersion != "" {
				l.recordEngineOutcome(target, engineTransientFailure)
			}
			slog.Warn("local_models.engine_prefetch.stage_failed",
				"model", cand.id,
				"exit_code", exitCode,
				"code", errCode,
				"error", err,
			)
			report.Failed = append(report.Failed, cand.id)
			continue
		}

		now := l.now()
		l.setStagedEngine(cand.id, cand.targetVersion)
		l.mu.Lock()
		l.markEngineStagedLocked(target, now)
		l.mu.Unlock()
		report.Staged = append(report.Staged, cand.id)
		slog.Info("local_models.engine_prefetch.staged",
			"model", cand.id,
			"target_version", cand.targetVersion,
		)
	}

	return report
}

// Only loaded executables are subject to the Kit's platform exclusions.
func shouldSkipBackgroundPrefetchForModel(goos, state, engine string) bool {
	policy := kitpolicy.Current()
	return state == "loaded" && slices.Contains(policy.PrefetchExclusions[goos], policy.EngineName(engine))
}

// Compile-time check that wire.LocalModel stays imported for snapshot fields.
var _ wire.LocalModel
