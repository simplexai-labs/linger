package localmodels

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const maxPrefetchStageLogBytes = 16 << 20

type engineTarget struct {
	modelID string
	version string
}

type stagedEngine struct {
	TargetVersion string    `json:"target_version"`
	StagedAt      time.Time `json:"staged_at"`
}

type unpublishedEngine struct {
	piModel          string
	committedSpecGen uint64
}

type engineMaintenance struct {
	cooldown        time.Duration
	configured      *bool
	running         bool
	lastPolicyGen   uint64
	lastPolicyState engineAutoUpdatePolicyState
	stagedMu        sync.Mutex
	policyMu        sync.Mutex
	// Status reads pass stagedReady by value into finishRefreshLocked/phaseStarted,
	// committing a fresh copy under Library.mu alongside the model rows.
	ready map[engineTarget]bool
	// A failed post-restart read or deferred Pi profile sync must keep fencing
	// the Pi selector until the new X-LocalModels-Instance header is published.
	unpublished   map[string]unpublishedEngine
	syncedSpecGen uint64
}

func readEngineState[T any](path string) map[string]T {
	var entries map[string]T
	raw, err := privatefs.ReadFile(path, 1<<20)
	if err != nil || json.Unmarshal(raw, &entries) != nil || entries == nil {
		return make(map[string]T)
	}
	return entries
}

func (l *Library) stagedEngines() map[string]stagedEngine {
	tool := l.currentTool()
	if tool == nil || tool.StateDirectory == "" {
		return make(map[string]stagedEngine)
	}
	l.engines.stagedMu.Lock()
	defer l.engines.stagedMu.Unlock()
	return readEngineState[stagedEngine](filepath.Join(tool.StateDirectory, "staged-engines.json"))
}

func (l *Library) setStagedEngine(id, version string) {
	tool := l.currentTool()
	if tool == nil || tool.StateDirectory == "" {
		return
	}
	l.engines.stagedMu.Lock()
	defer l.engines.stagedMu.Unlock()
	path := filepath.Join(tool.StateDirectory, "staged-engines.json")
	entries := readEngineState[stagedEngine](path)
	if entries[id].TargetVersion == version {
		return
	}
	if version == "" {
		delete(entries, id)
	} else {
		entries[id] = stagedEngine{TargetVersion: version, StagedAt: l.now().UTC()}
	}
	if err := writePrivateJSON(path, entries); err != nil {
		slog.Warn("local_models.staged_engines_write_failed", "error", err)
	}
}

func engineDrift(model wire.LocalModel) (engineTarget, bool) {
	update := model.EngineUpdate
	if !ValidModelID(model.ID) || update == nil || !update.Available || !update.Upgradeable ||
		update.TargetVersion == "" || update.TargetVersion == update.InstalledVersion ||
		(update.ReusesWeights != nil && !*update.ReusesWeights) {
		return engineTarget{}, false
	}
	return engineTarget{model.ID, update.TargetVersion}, true
}

func isEngineUpdateAlreadyStaged(eu *wire.LocalModelEngineUpdate) bool {
	return eu != nil &&
		eu.DownloadBytes != nil && *eu.DownloadBytes == 0 &&
		eu.DiskDeltaBytes != nil && *eu.DiskDeltaBytes == 0
}

func (l *Library) locallyStagedLocked(target engineTarget, update *wire.LocalModelEngineUpdate, receipt stagedEngine) bool {
	if ready, known := l.engines.ready[target]; known {
		return ready
	}
	return receipt.TargetVersion == target.version || isEngineUpdateAlreadyStaged(update)
}

func (l *Library) markEngineStagedLocked(target engineTarget, now time.Time) {
	if target.modelID == "" || target.version == "" {
		return
	}
	if l.engines.ready == nil {
		l.engines.ready = make(map[engineTarget]bool)
	}
	l.engines.ready[target] = true
	if act := l.activity[target.modelID]; act != nil {
		act.eligibleVersion = target.version
		act.eligibleAt = now
	}
}

type engineUpgradeOutput struct {
	modelDone   *upgradeEvent
	stageDone   *upgradeEvent
	finalResult *upgradeEvent
	lastError   *upgradeEvent
}

func (out *engineUpgradeOutput) consumeLine(line []byte, modelID string) {
	event, ok := parseUpgradeEvent(bytes.TrimSpace(line))
	if !ok || (event.ModelID != "" && event.ModelID != modelID) {
		return
	}
	switch event.Event {
	case "model_done":
		copied := event
		out.modelDone = &copied
		if event.OK != nil && !*event.OK || event.RolledBack {
			out.lastError = &copied
		}
	case "stage_done":
		copied := event
		out.stageDone = &copied
		if event.OK != nil && !*event.OK {
			out.lastError = &copied
		}
	case "result":
		copied := event
		out.finalResult = &copied
		if event.OK != nil && !*event.OK && out.lastError == nil {
			out.lastError = &copied
		}
	case "error":
		copied := event
		out.lastError = &copied
	}
}

func parseEngineUpgradeOutput(file io.Reader, modelID string) engineUpgradeOutput {
	var out engineUpgradeOutput
	reader := bufio.NewReader(io.LimitReader(file, maxPrefetchStageLogBytes))
	var pending []byte
	for {
		chunk, readErr := reader.ReadBytes('\n')
		if len(chunk) > 0 {
			pending = append(pending, chunk...)
			if len(pending) > maxEventLine {
				pending = nil
			}
		}
		if readErr == nil {
			out.consumeLine(pending, modelID)
			pending = nil
			continue
		}
		if len(pending) > 0 {
			out.consumeLine(pending, modelID)
		}
		break
	}
	return out
}

func (out engineUpgradeOutput) voiceDeferred(id string) bool {
	const reason = "VOICE_ACTIVE_MEMORY_TIGHT"
	if event := out.modelDone; event != nil && event.Status == "skipped" && event.Reason == reason {
		return true
	}
	result := out.finalResult
	if result == nil {
		return false
	}
	for _, detail := range result.Details {
		if (detail.ModelID == "" || detail.ModelID == id) && detail.Status == "skipped" && detail.Reason == reason {
			return true
		}
	}
	return false
}

// runUpgradeAction executes an upgrade_engine action over Kit HTTP management
// (POST /v1/library/actions + /v1/jobs/<id>/events with immediate cancel on
// ctx cancellation), falling back to buffered CLI only for non-management tools.
func (l *Library) runUpgradeAction(ctx context.Context, tool *Tool, gen uint64, action Action) (engineUpgradeOutput, int, error) {
	if tool == nil {
		return engineUpgradeOutput{}, -1, errors.New("localmodels tool is not configured")
	}
	if tool.hasManagement() {
		defer l.holdKit()()
		c, err := l.modelClient(ctx, tool, gen)
		if err != nil {
			return engineUpgradeOutput{}, -1, err
		}
		var out engineUpgradeOutput
		code, err := c.streamManagement(ctx, libraryActions, action, func(raw []byte) {
			out.consumeLine(raw, action.Model)
		})
		return out, code, err
	}
	stdout, _, exitCode, err := tool.runBuffered(ctx, l.environment, l.jobDirectory, "engine-upgrade", maxPrefetchStageLogBytes, tool.arguments(action), nil)
	return parseEngineUpgradeOutput(bytes.NewReader(stdout), action.Model), exitCode, err
}

func (l *Library) applyStaged(ctx context.Context, tool *Tool, gen uint64, target engineTarget, action Action) (deferred bool) {
	out, exitCode, err := l.runUpgradeAction(ctx, tool, gen, action)
	result := out.finalResult
	// A recovered rollback exits nonzero and reports ok:false. Preserve the
	// live engine and retire the broken target before interpreting exit code.
	rolledBack := out.modelDone != nil && out.modelDone.RolledBack ||
		result != nil && (result.RolledBack || slices.Contains(result.RolledBackIDs, target.modelID))
	switch {
	case rolledBack:
		l.recordEngineOutcome(target, engineRejected)
		slog.Info("local_models.staged_engine_rolled_back", "model", target.modelID)
	case action.PreserveVoice && out.voiceDeferred(target.modelID):
		return true
	case result != nil && slices.Contains(result.Skipped, target.modelID) || out.modelDone != nil && out.modelDone.Status == "skipped":
		l.setStagedEngine(target.modelID, "")
		l.mu.Lock()
		delete(l.engines.ready, target)
		l.mu.Unlock()
		return false
	case err != nil || exitCode != 0 || out.lastError != nil || result == nil || result.OK == nil || !*result.OK:
		code := ""
		if out.lastError != nil {
			code = out.lastError.effectiveCode()
		}
		if isPrefetchBusyCode(code) || ctx.Err() != nil {
			return false
		}
		if out.modelDone != nil || deterministicEngineFailure(code) {
			l.recordEngineOutcome(target, engineRejected)
			l.setStagedEngine(target.modelID, "")
		} else {
			l.recordEngineOutcome(target, engineTransientFailure)
		}
		slog.Warn("local_models.staged_engine_apply_failed", "model", target.modelID, "exit_code", exitCode)
		return false
	default:
		l.recordEngineOutcome(target, engineSucceeded)
	}
	l.setStagedEngine(target.modelID, "")
	l.invalidateEngineUpgradeCaches(target.modelID)
	return false
}

// Discard receipts for removed models and superseded or installed targets.
// Serialize the comparison with stage writers, snapshotting rows only while
// holding the library lock. A failed status read carries no deletion evidence.
func (l *Library) reconcileStagedEngines() map[string]stagedEngine {
	tool := l.currentTool()
	if tool == nil || tool.StateDirectory == "" {
		return make(map[string]stagedEngine)
	}
	l.engines.stagedMu.Lock()
	defer l.engines.stagedMu.Unlock()
	path := filepath.Join(tool.StateDirectory, "staged-engines.json")
	entries := readEngineState[stagedEngine](path)
	before := len(entries)
	if before == 0 {
		return entries
	}
	l.mu.Lock()
	if l.current != nil && l.current.Available {
		for id, receipt := range entries {
			row := l.rowLocked(func(model wire.LocalModel) bool { return model.ID == id })
			if row == nil || row.State == "absent" {
				delete(entries, id)
				continue
			}
			if update := row.EngineUpdate; update != nil && (update.InstalledVersion == receipt.TargetVersion ||
				update.TargetVersion != "" && update.TargetVersion != receipt.TargetVersion) {
				delete(entries, id)
			}
		}
	}
	l.mu.Unlock()
	if len(entries) != before {
		if err := writePrivateJSON(path, entries); err != nil {
			slog.Warn("local_models.staged_engines_write_failed", "error", err)
		}
	}
	return entries
}
