package localmodels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

const kitLifecycleSchema = "localmodels.model-lifecycle/v1"

// Select once from the installed package. A broken lifecycle operation must
// never start a second, legacy teardown against a partially stopped Kit.
func (t *Tool) ownsLifecycle() bool { return t.hasModule("model_lifecycle.py") }

type lifecycleRequest struct {
	Schema          string   `json:"schema"`
	Action          string   `json:"action"`
	BaseDir         string   `json:"base_dir"`
	Selector        string   `json:"selector,omitempty"`
	Fallback        string   `json:"fallback,omitempty"`
	Busy            []string `json:"busy,omitempty"`
	FoundationsRoot string   `json:"foundations_root,omitempty"`
	KeepController  bool     `json:"keep_controller,omitempty"`
}

// The supervisor and the offline Desktop quit path use the same private
// entry point. Independent HTTP clients have no lifecycle authority.
func (t *Tool) lifecycle(ctx context.Context, env map[string]string, tempDir string, req lifecycleRequest, result any) error {
	req.Schema, req.BaseDir = kitLifecycleSchema, t.BaseDirectory
	input, err := json.Marshal(req)
	if err != nil {
		return err
	}
	args := []string{"-P", "-s", "-S", "-m", "localmodels.model_lifecycle"}
	out, _, code, err := t.runBuffered(ctx, env, tempDir, "kit-lifecycle", maxEventLine, args, input)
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

func (l *Library) restoreManaged(ctx context.Context, tool *Tool, opts RestoreOptions, source *OverlayState, planID string) (RestoreResult, error) {
	req := lifecycleRequest{Action: "restore"}
	selected := source.UsesLocalKit() || (source == nil && planID != "")
	l.mu.Lock()
	for id := range l.unloading {
		req.Busy = append(req.Busy, id)
	}
	for id := range l.jobs {
		req.Busy = append(req.Busy, id)
	}
	l.mu.Unlock()
	if selected {
		req.Fallback = planID
		if source != nil {
			req.Selector = NormalizeLocalPiModel(source.RuntimeModel)
		}
		if _, err := l.modelClient(ctx, tool, l.toolHandle.Generation()); err != nil {
			return RestoreResult{}, err
		}
	}
	var result RestoreResult
	if err := tool.lifecycle(ctx, l.environment, l.jobDirectory, req, &result); err != nil {
		return result, err
	}
	active := append(append([]string(nil), result.AlreadyHealthy...), result.Restored...)
	return l.finishRestore(ctx, opts, tool.StateDirectory, planID, active, result)
}
