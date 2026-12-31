package localmodels

import (
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

type engineRejection struct {
	Failures   int       `json:"failures"`
	RetryAfter time.Time `json:"retry_after"`
	Suppressed bool      `json:"suppressed"`
}

type engineRejections map[string]engineRejection

type engineAutoUpdatePolicyState struct {
	supported  bool
	remoteKit  bool
	generation uint64
}

func (l *Library) engineUpgradeBlocked(target engineTarget) bool {
	tool := l.currentTool()
	if tool == nil || tool.StateDirectory == "" || target.version == "" {
		return false
	}
	l.engines.policyMu.Lock()
	defer l.engines.policyMu.Unlock()
	path := filepath.Join(tool.StateDirectory, "engine-upgrade-rejected.json")
	versions := readEngineState[engineRejections](path)[target.modelID]
	entry := versions[target.version]
	return entry.Suppressed || l.now().Before(entry.RetryAfter)
}

type engineOutcome int

const (
	engineSucceeded engineOutcome = iota
	engineTransientFailure
	engineRejected
)

// A new target starts with its own retry budget. A manual success can clear
// a permanent rejection, even after the daemon has restarted.
func (l *Library) recordEngineOutcome(target engineTarget, outcome engineOutcome) {
	tool := l.currentTool()
	if tool == nil || tool.StateDirectory == "" || target.version == "" {
		return
	}
	l.engines.policyMu.Lock()
	defer l.engines.policyMu.Unlock()
	path := filepath.Join(tool.StateDirectory, "engine-upgrade-rejected.json")
	records := readEngineState[engineRejections](path)
	versions := records[target.modelID]
	entry, exists := versions[target.version]
	if outcome == engineSucceeded {
		if !exists {
			return
		}
		delete(versions, target.version)
		if len(versions) == 0 {
			delete(records, target.modelID)
		}
	} else {
		if entry.Suppressed {
			return
		}
		entry.Failures++
		entry.Suppressed = outcome == engineRejected || entry.Failures >= 3
		switch {
		case entry.Suppressed:
			entry.RetryAfter = time.Time{}
		case entry.Failures == 1:
			entry.RetryAfter = l.now().UTC().Add(15 * time.Minute)
		default:
			entry.RetryAfter = l.now().UTC().Add(time.Hour)
		}
		if versions == nil {
			versions = make(engineRejections)
			records[target.modelID] = versions
		}
		versions[target.version] = entry
	}
	if err := writePrivateJSON(path, records); err != nil {
		slog.Warn("local_models.engine_rejections_write_failed", "error", err)
	}
}

func deterministicEngineFailure(code string) bool {
	switch strings.ToUpper(strings.TrimSpace(code)) {
	case "ENGINE_START_FAILED", "HEALTH_CHECK_FAILED", "ENGINE_VERIFY_FAILED", "ENGINE_VERIFICATION_FAILED", "VERIFY_FAILED", "CHECKSUM_MISMATCH", "SHA256_MISMATCH":
		return true
	}
	return false
}

func (l *Library) stateDirectoryOrTool(tool *Tool) string {
	if l != nil && strings.TrimSpace(l.stateDirectory) != "" {
		return l.stateDirectory
	}
	if tool != nil {
		return tool.StateDirectory
	}
	return ""
}

// readEngineAutoUpdatePolicyState inspects tool manifests and model-source.json
// outside publishMu and mu so lock-held paths never perform manifest file I/O.
func (l *Library) readEngineAutoUpdatePolicyState() engineAutoUpdatePolicyState {
	if l == nil {
		return engineAutoUpdatePolicyState{}
	}
	tool, gen := l.toolHandle.Snapshot()
	remote := ReadOverlay(l.stateDirectoryOrTool(tool)).usesIndependentKit()
	supported := !remote && tool != nil && tool.installed() && tool.SupportsKitHTTPEngineAutoUpdate()
	return engineAutoUpdatePolicyState{
		supported:  supported,
		remoteKit:  remote,
		generation: gen,
	}
}

func (l *Library) engineAutoUpdateConfigEnabledLocked() bool {
	if l.toolHandle.ActiveOrigin() == KitOriginDev || IsDevLocalModelsEnvironment(l.environment) {
		return false
	}
	if l.engines.configured != nil {
		return *l.engines.configured
	}
	return engineAutoUpdateEnabled(l.environment)
}

func (l *Library) engineAutoUpdatePolicyAllows(tool *Tool, source *OverlayState) bool {
	if l == nil || tool == nil || !tool.installed() || !tool.SupportsKitHTTPEngineAutoUpdate() {
		return false
	}
	if source == nil {
		source = ReadOverlay(l.stateDirectoryOrTool(tool))
	}
	if source.usesIndependentKit() {
		return false
	}
	l.mu.Lock()
	allowed := !l.closed && l.engineAutoUpdateConfigEnabledLocked()
	l.mu.Unlock()
	return allowed
}

func (l *Library) engineAutoUpdateEnabledLocked(state engineAutoUpdatePolicyState) *bool {
	currentGen := l.toolHandle.Generation()
	if state.generation == currentGen {
		l.engines.lastPolicyGen = state.generation
		l.engines.lastPolicyState = state
	} else if l.engines.lastPolicyGen == currentGen && currentGen != 0 {
		state = l.engines.lastPolicyState
	} else {
		// Fail closed until the new tool generation's capability is observed.
		return nil
	}
	if !state.supported || state.remoteKit {
		return nil
	}
	enabled := l.engines.running && l.engineAutoUpdateConfigEnabledLocked()
	return &enabled
}

func (l *Library) applyEngineAutoUpdatePolicyLocked(snapshot *wire.LocalModelsSnapshot, state engineAutoUpdatePolicyState) {
	if snapshot == nil {
		return
	}
	if !snapshot.Available {
		snapshot.EngineAutoUpdateEnabled = nil
		return
	}
	snapshot.EngineAutoUpdateEnabled = l.engineAutoUpdateEnabledLocked(state)
}

// EngineAutoUpdateEnabled reports whether Kit-HTTP-native automatic engine
// maintenance is active for the currently installed local Kit.
func (l *Library) EngineAutoUpdateEnabled() bool {
	if l == nil {
		return false
	}
	state := l.readEngineAutoUpdatePolicyState()
	l.mu.Lock()
	ptr := l.engineAutoUpdateEnabledLocked(state)
	l.mu.Unlock()
	return ptr != nil && *ptr
}

func (l *Library) setEngineAutoUpdateConfigured(enabled bool) {
	if l == nil {
		return
	}
	state := l.readEngineAutoUpdatePolicyState()
	l.publishMu.Lock()
	defer l.publishMu.Unlock()
	l.mu.Lock()
	v := enabled
	l.engines.configured = &v
	l.republishEngineAutoUpdatePolicyLocked(state)
	l.mu.Unlock()
}

func (l *Library) setEngineMaintenanceRunning(running bool) {
	if l == nil {
		return
	}
	state := l.readEngineAutoUpdatePolicyState()
	l.publishMu.Lock()
	defer l.publishMu.Unlock()
	l.mu.Lock()
	l.engines.running = running
	l.republishEngineAutoUpdatePolicyLocked(state)
	l.mu.Unlock()
}

// RefreshEngineAutoUpdatePolicy re-evaluates local vs remote Kit capability
// and republishes the cached snapshot when EngineAutoUpdateEnabled changes.
func (l *Library) RefreshEngineAutoUpdatePolicy() {
	if l == nil {
		return
	}
	state := l.readEngineAutoUpdatePolicyState()
	l.publishMu.Lock()
	defer l.publishMu.Unlock()
	l.mu.Lock()
	l.republishEngineAutoUpdatePolicyLocked(state)
	l.mu.Unlock()
}

func (l *Library) republishEngineAutoUpdatePolicyLocked(state engineAutoUpdatePolicyState) {
	if l.closed || l.ctx.Err() != nil || l.current == nil || !l.current.Available {
		return
	}
	next := l.engineAutoUpdateEnabledLocked(state)
	if boolPtrEqual(l.current.EngineAutoUpdateEnabled, next) {
		return
	}
	l.current.EngineAutoUpdateEnabled = next
	l.advanceObservedAtLocked()
	l.signalLocked()
	if l.progressTimer != nil {
		l.progressTimer.Stop()
		l.progressTimer = nil
	}
	l.lastProgress = l.now()
	l.queueSnapshotLocked(cloneSnapshot(*l.current))
}

func boolPtrEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
