package localmodels

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

const (
	startupManifestTimeout = 2500 * time.Millisecond
	startupApplyTimeout    = 7500 * time.Millisecond
	startupSyncTimeout     = 10 * time.Second
)

type appSyncState struct {
	LastSyncedAppVersion    string `json:"last_synced_app_version"`
	LastAttemptedAppVersion string `json:"last_attempted_app_version"`
	LastSyncedAt            string `json:"last_synced_at"`
	RetryAfter              string `json:"retry_after,omitempty"`
	RetryFailures           int    `json:"retry_failures,omitempty"`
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

// syncKitOnStartup runs in the registered restore goroutine. Recording the
// attempt first keeps repeated offline launches off the network.
func (u *KitUpdater) syncKitOnStartup(ctx context.Context) {
	if u == nil || u.disabled || u.library == nil || u.lingerVersion == "" || u.stateDir == "" || ctx.Err() != nil {
		return
	}
	u.appSyncMu.Lock()
	defer u.appSyncMu.Unlock()
	state := u.readAppSyncState()
	version := u.lingerVersion
	if state.LastSyncedAppVersion == version || state.LastAttemptedAppVersion == version {
		return
	}
	if hasLocalModelsOrResume(u.stateDir) {
		if !u.canRunAppUpdatePrefetch(ctx) {
			return
		}
		state.LastAttemptedAppVersion = version
		state.RetryAfter, state.RetryFailures = "", 0
		u.saveAppSyncState(state)
		result := u.boundedStartupSync(ctx)
		u.logger.Info("localmodels.app_sync.finished", "outcome", result.outcome)
		if result.outcome == prefetchPhase1Applied {
			u.requestEngineStaging()
		} else if result.outcome != prefetchPhase1UpToDate {
			return
		}
	}
	u.markAppSynced(state)
}

func (u *KitUpdater) readAppSyncState() appSyncState {
	path := filepath.Join(u.toolsRoot, "app-sync-state.json")
	var state appSyncState
	if raw, err := privatefs.ReadFile(path, 4096); err == nil {
		if json.Unmarshal(raw, &state) != nil {
			state = appSyncState{}
		}
	}
	return state
}

func (u *KitUpdater) saveAppSyncState(state appSyncState) {
	if err := writePrivateJSON(filepath.Join(u.toolsRoot, "app-sync-state.json"), state); err != nil {
		u.logger.Warn("localmodels.app_sync.write_failed", "error", err)
	}
}

func (u *KitUpdater) markAppSynced(state appSyncState) {
	state.LastSyncedAppVersion = u.lingerVersion
	state.LastSyncedAt = u.now().UTC().Format(time.RFC3339Nano)
	state.RetryAfter, state.RetryFailures = "", 0
	u.saveAppSyncState(state)
}

// A pending first-launch attempt uses the same signed stable feed on a
// periodic tick. Skip the ordinary check on that tick to avoid duplicate
// requests. Persist the delay so restarting offline cannot reset it.
func (u *KitUpdater) recoverStartupSync(ctx context.Context) bool {
	if !u.autoCheckEnabled || u.library == nil || u.lingerVersion == "" || !u.canRunAppUpdatePrefetch(ctx) {
		return false
	}
	u.appSyncMu.Lock()
	defer u.appSyncMu.Unlock()
	state := u.readAppSyncState()
	if state.LastSyncedAppVersion == u.lingerVersion || state.LastAttemptedAppVersion != u.lingerVersion {
		return false
	}
	if retry, _ := time.Parse(time.RFC3339Nano, state.RetryAfter); u.now().Before(retry) {
		return true
	}
	opCtx, finish := u.beginAppUpdateSync(ctx)
	if finish == nil {
		return true
	}
	defer finish()
	result := u.runPrefetchPhase1(opCtx, u.lingerVersion, "periodic", nil)
	switch result.outcome {
	case prefetchPhase1Applied, prefetchPhase1UpToDate:
		u.markAppSynced(state)
		u.requestEngineStaging()
	case prefetchPhase1Busy, prefetchPhase1Canceled:
	default:
		state.RetryFailures = min(3, state.RetryFailures+1)
		delay := 15 * time.Minute
		if state.RetryFailures == 2 {
			delay = time.Hour
		}
		if state.RetryFailures == 3 {
			delay = 4 * time.Hour
		}
		state.RetryAfter = u.now().Add(delay).UTC().Format(time.RFC3339Nano)
		u.saveAppSyncState(state)
	}
	return true
}

func (u *KitUpdater) boundedStartupSync(ctx context.Context) prefetchPhase1Result {
	opCtx, finish := u.beginAppUpdateSync(ctx)
	if finish == nil {
		return prefetchPhase1Result{outcome: prefetchPhase1Canceled}
	}
	defer finish()
	budget, cancel := context.WithTimeout(opCtx, startupSyncTimeout)
	defer cancel()

	// Local archive verification can outlive cancellation. The updater owns
	// the operation until it drains and rechecks cancellation before activation.
	done := make(chan prefetchPhase1Result, 1)
	applying := make(chan struct{}, 1)
	go func() {
		done <- u.runPrefetchPhase1(budget, u.lingerVersion, "startup", applying)
	}()
	phase := time.NewTimer(startupManifestTimeout)
	defer phase.Stop()
	for {
		select {
		case result := <-done:
			return result
		case <-applying:
			phase.Reset(startupApplyTimeout)
		case <-phase.C:
			return prefetchPhase1Result{outcome: prefetchPhase1Canceled}
		case <-budget.Done():
			return prefetchPhase1Result{outcome: prefetchPhase1Canceled}
		}
	}
}
