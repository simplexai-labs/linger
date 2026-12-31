package localmodels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const kitLifecycleSchema = "localmodels.model-lifecycle/v1"

// Select once from the installed package. A broken lifecycle operation must
// never start a second, legacy teardown against a partially stopped Kit.
func (t *Tool) ownsLifecycle() bool { return t.hasModule("model_lifecycle.py") }

type lifecycleRequest struct {
	Schema          string   `json:"schema,omitempty"`
	Action          string   `json:"action"`
	BaseDir         string   `json:"base_dir,omitempty"`
	Selector        string   `json:"selector,omitempty"`
	Fallback        string   `json:"fallback,omitempty"`
	Busy            []string `json:"busy,omitempty"`
	FoundationsRoot string   `json:"foundations_root,omitempty"`
	KeepController  bool     `json:"keep_controller,omitempty"`
	ApplyStaged     bool     `json:"apply_staged,omitempty"`
}

// The supervisor and the offline Desktop quit path use the same private
// entry point. Independent HTTP clients have no lifecycle authority.
func (t *Tool) runLifecycle(ctx context.Context, client *KitClient, env map[string]string, tempDir string, req lifecycleRequest, result any) error {
	started := time.Now()
	var out []byte
	var code int
	var err error
	if t.hasManagement() {
		if client == nil {
			var closeSession func()
			client, closeSession, err = t.managementSession(ctx, env)
			if err != nil {
				return err
			}
			defer closeSession()
		}
		if req.FoundationsRoot == FoundationsRoot(t.StateDirectory) {
			req.FoundationsRoot = ""
		}
		out, code, err = client.runManagement(ctx, lifecycleActions, req)
	} else {
		out, code, err = t.legacyLifecycle(ctx, env, tempDir, req)
	}
	slog.Info("local_models.kit_lifecycle", "action", req.Action, "duration_ms", time.Since(started).Milliseconds(), "exit_code", code, "canceled", ctx.Err() != nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("Kit %s exited %d", req.Action, code)
	}
	var reply struct {
		Schema string
		Result json.RawMessage
	}
	if json.Unmarshal(out, &reply) != nil || reply.Schema != kitLifecycleSchema || len(reply.Result) == 0 || reply.Result[0] != '{' {
		return errors.New("invalid Kit lifecycle response")
	}
	return json.Unmarshal(reply.Result, result)
}

func (t *Tool) legacyLifecycle(ctx context.Context, env map[string]string, tempDir string, req lifecycleRequest) ([]byte, int, error) {
	req.Schema, req.BaseDir = kitLifecycleSchema, t.BaseDirectory
	input, err := json.Marshal(req)
	if err != nil {
		return nil, -1, err
	}
	args := []string{"-P", "-s", "-S", "-m", "localmodels.model_lifecycle"}
	out, _, code, err := t.runBuffered(ctx, env, tempDir, "kit-lifecycle", maxEventLine, args, input)
	return out, code, err
}

func isStandbyOnRestartID(modelID string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(modelID)), "local-") || isCustomOriginModel("", modelID)
}

func isStandbyOnRestartRow(row wire.LocalModel) bool {
	return isCustomOriginModel(row.Origin, row.ID) ||
		isStandbyOnRestartID(row.ID) ||
		(row.LocalImport != nil && row.LocalImport.StandbyOnRestart)
}

func isStandbyOnRestartRecord(rec diskModelRecord) bool {
	return rec.StandbyOnRestart ||
		isStandbyOnRestartID(rec.ID) ||
		isCustomOriginModel(rec.Origin, rec.ID)
}

func standbyOnRestartModelSet(stateDir string) map[string]struct{} {
	if strings.TrimSpace(stateDir) == "" {
		return nil
	}
	set := make(map[string]struct{})
	for _, rec := range readLifecycleModelRecords(stateDir).records {
		if isStandbyOnRestartRecord(rec) {
			set[rec.ID] = struct{}{}
		}
	}
	return set
}

func isStandbyOnRestartModel(stateDir, modelID string, standbySet map[string]struct{}) bool {
	if isStandbyOnRestartID(modelID) {
		return true
	}
	if standbySet != nil {
		_, ok := standbySet[modelID]
		return ok
	}
	if strings.TrimSpace(stateDir) != "" {
		_, ok := standbyOnRestartModelSet(stateDir)[modelID]
		return ok
	}
	return false
}
func buildManagedRestoreRequest(stateDir string, source *OverlayState, planID string, activeBusy []string) (lifecycleRequest, bool) {
	req := lifecycleRequest{Action: "restore"}
	selected := source.UsesLocalKit() || (source == nil && planID != "")
	busySet := make(map[string]struct{}, len(activeBusy))
	addBusy := func(id string) {
		if id == "" {
			return
		}
		if _, dup := busySet[id]; dup {
			return
		}
		busySet[id] = struct{}{}
		req.Busy = append(req.Busy, id)
	}
	for _, id := range activeBusy {
		addBusy(id)
	}
	// Standby-First: custom hub and externally imported models never auto-load on Daemon startup.
	savedRuntimeModel := ""
	if source != nil && source.Mode == "local" {
		savedRuntimeModel = NormalizeLocalPiModel(source.RuntimeModel)
	}
	selectedIsStandby := false
	standbyIDs := make(map[string]struct{})
	for _, rec := range readLifecycleModelRecords(stateDir).records {
		if !rec.StandbyOnRestart && !isStandbyOnRestartID(rec.ID) && !isCustomOriginModel(rec.Origin, rec.ID) {
			continue
		}
		standbyIDs[rec.ID] = struct{}{}
		addBusy(rec.ID)
		if savedRuntimeModel != "" && (sameLocalPiModel(rec.PiModel, savedRuntimeModel) ||
			(rec.PiSpec != nil && sameLocalPiModel(rec.PiSpec.PiModel, savedRuntimeModel))) {
			selectedIsStandby = true
		}
	}
	if _, isStandby := standbyIDs[planID]; isStandby || isStandbyOnRestartID(planID) || isCustomOriginModel("", planID) {
		planID = ""
	}
	if selected && !selectedIsStandby {
		req.Fallback = planID
		req.Selector = savedRuntimeModel
	}
	return req, selected
}

func (l *Library) restoreManaged(ctx context.Context, tool *Tool, gen uint64, opts RestoreOptions, source *OverlayState, planID string) (RestoreResult, error) {
	var activeBusy []string
	l.mu.Lock()
	for id := range l.unloading {
		activeBusy = append(activeBusy, id)
	}
	for id := range l.jobs {
		activeBusy = append(activeBusy, id)
	}
	l.mu.Unlock()
	req, selected := buildManagedRestoreRequest(tool.StateDirectory, source, planID, activeBusy)
	req.ApplyStaged = l.engineAutoUpdatePolicyAllows(tool, source)
	var client *KitClient
	if selected {
		defer l.holdKit()()
		var err error
		client, err = l.modelClient(ctx, tool, gen)
		if err != nil {
			return RestoreResult{}, err
		}
		// Failed rows do not trigger job polling. Re-read status while Kit
		// takes over pending loads from a previous owner.
		l.scheduleBackgroundRefresh()
	}
	var result RestoreResult
	if err := tool.runLifecycle(ctx, client, l.environment, l.jobDirectory, req, &result); err != nil {
		if ctx.Err() == nil {
			l.scheduleBackgroundRefresh()
		}
		return result, err
	}
	active := append(append([]string(nil), result.AlreadyHealthy...), result.Restored...)
	return l.finishRestore(ctx, opts, tool.StateDirectory, planID, active, result)
}
