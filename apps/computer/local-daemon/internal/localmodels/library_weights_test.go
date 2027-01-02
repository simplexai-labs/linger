package localmodels

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const testWeightRev = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func weightUpdatePayload(modelID string, extra map[string]any) map[string]any {
	doc := map[string]any{
		"schema_version": 1, "available": true, "target_model_id": modelID, "target_revision": testWeightRev,
		"download_bytes": 4000, "remaining_download_bytes": 2500, "staged_ready": false, "in_progress": false,
	}
	for k, v := range extra {
		doc[k] = v
	}
	return doc
}

func TestSanitizeWeightUpdateValidation(t *testing.T) {
	validRaw, _ := json.Marshal(weightUpdatePayload("qwen3-4b:Q4_K_M", map[string]any{"blocked_reason": "disk_insufficient"}))
	got := sanitizeWeightUpdate(validRaw, "qwen3-4b:Q4_K_M", "idle")
	if got == nil || got.TargetRevision != testWeightRev || got.DownloadBytes != 2500 || got.BlockedReason != "disk_insufficient" {
		t.Fatalf("valid weight_update = %+v", got)
	}
	badSchema, _ := json.Marshal(weightUpdatePayload("qwen3-4b:Q4_K_M", map[string]any{"schema_version": 2}))
	badRev, _ := json.Marshal(weightUpdatePayload("qwen3-4b:Q4_K_M", map[string]any{"target_revision": "bad"}))
	if sanitizeWeightUpdate(validRaw, "qwen3-4b:Q4_K_M", "absent") != nil ||
		sanitizeWeightUpdate(validRaw, "other:Q4_K_M", "idle") != nil ||
		sanitizeWeightUpdate(badSchema, "qwen3-4b:Q4_K_M", "idle") != nil ||
		sanitizeWeightUpdate(badRev, "qwen3-4b:Q4_K_M", "idle") != nil {
		t.Fatal("invalid weight_update must be dropped")
	}
}

func TestLibraryWeightUpdateLoadedSequence(t *testing.T) {
	fake := newFakeTool(t)
	row := model("qwen3-4b:Q4_K_M", "loaded")
	row["weight_update"] = weightUpdatePayload("qwen3-4b:Q4_K_M", nil)
	fake.write("status.json", status(row))
	doneRaw, _ := json.Marshal(status(model("qwen3-4b:Q4_K_M", "idle")))
	fake.script("switch", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M"}`)},
			{Line: json.RawMessage(`{"type":"progress","phase":"download","done_bytes":2000,"total_bytes":4000,"bytes_per_sec":1000}`)},
			{Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M","staged":true,"switched":false}`)},
		},
		StatusAfter: doneRaw,
	})
	fake.script("unload", fakeScript{Lines: []fakeLine{{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true,"model":"qwen3-4b:Q4_K_M"}`)}}})

	lib := New(Options{Tool: &fake.tool, Environment: map[string]string{"LOCALMODELS_FAKE_TOOL": "1"}, JobDirectory: t.TempDir(), ProgressInterval: time.Millisecond, Publish: func(wire.LocalModelsSnapshot) {}})
	defer lib.Close()
	lib.Refresh(context.Background())

	if ref, ok := lib.Act(context.Background(), Action{Name: ActionUpdateWeights, Model: "qwen3-4b:Q4_K_M", TargetRevision: testWeightRev}, time.Now().Add(5*time.Second)); !ok || ref != nil {
		t.Fatalf("Act(update_weights) = (%+v, %v)", ref, ok)
	}
	waitFor(t, "weight update to finish", func() bool { return lib.ActiveJobCount() == 0 })
	if cur := lib.Refresh(context.Background()); len(cur.Models) != 1 || cur.Models[0].WeightUpdate != nil {
		t.Fatalf("expected cleared weight_update after apply, got %+v", cur.Models)
	}
	calls := strings.Join(fake.calls(), "\n")
	stageIdx := strings.Index(calls, "switch qwen3-4b:Q4_K_M --to qwen3-4b:Q4_K_M --stage-only --target-revision "+testWeightRev)
	unloadIdx := strings.Index(calls, "unload qwen3-4b:Q4_K_M")
	applyIdx := strings.Index(calls, "switch qwen3-4b:Q4_K_M --to qwen3-4b:Q4_K_M --apply-staged --target-revision "+testWeightRev)
	if stageIdx < 0 || unloadIdx < 0 || applyIdx < 0 || !(stageIdx < unloadIdx && unloadIdx < applyIdx) {
		t.Fatalf("unexpected command order:\n%s", calls)
	}
}

func TestLibraryWeightUpdateErrorPreservesModel(t *testing.T) {
	fake := newFakeTool(t)
	row := model("qwen3-4b:Q4_K_M", "idle")
	row["weight_update"] = weightUpdatePayload("qwen3-4b:Q4_K_M", nil)
	fake.write("status.json", status(row))
	fake.script("switch", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M"}`)},
			{Line: json.RawMessage(`{"type":"error","ok":false,"code":"CHECKSUM_MISMATCH","message":"weights failed verification","old_intact":true}`)},
		},
		Exit: 1,
	})
	lib := New(Options{Tool: &fake.tool, Environment: map[string]string{"LOCALMODELS_FAKE_TOOL": "1"}, JobDirectory: t.TempDir(), ProgressInterval: time.Millisecond})
	defer lib.Close()
	lib.Refresh(context.Background())

	if ref, ok := lib.Act(context.Background(), Action{Name: ActionUpdateWeights, Model: "qwen3-4b:Q4_K_M", TargetRevision: testWeightRev}, time.Now().Add(5*time.Second)); !ok || ref != nil {
		t.Fatalf("Act(update_weights) = (%+v, %v)", ref, ok)
	}
	waitFor(t, "failed weight update to finish", func() bool { return lib.ActiveJobCount() == 0 })
	snap := lib.Refresh(context.Background())
	if len(snap.Models) != 1 || snap.Models[0].State != "idle" || snap.Models[0].WeightUpdate == nil ||
		snap.Models[0].WeightUpdate.Error == nil || snap.Models[0].WeightUpdate.Error.Code != "CHECKSUM_MISMATCH" {
		t.Fatalf("expected idle model with CHECKSUM_MISMATCH error overlay, got %+v", snap.Models)
	}
}

func TestLibraryWeightUpdateRespectsActiveInferenceLease(t *testing.T) {
	fake := newFakeTool(t)
	row := model("qwen3-4b:Q4_K_M", "loaded")
	row["pi_model"] = "localmodels/qwen3-4b-q4_k_m"
	row["weight_update"] = weightUpdatePayload("qwen3-4b:Q4_K_M", nil)
	fake.write("status.json", status(row))
	gate := filepath.Join(fake.state, "stage.gate")
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fake.script("switch", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M"}`)},
			{Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M","staged":true,"switched":false}`), WaitFile: "stage.gate"},
		},
	})
	var teardowns atomic.Int32
	lib := New(Options{
		Tool:                &fake.tool,
		Environment:         map[string]string{"LOCALMODELS_FAKE_TOOL": "1"},
		JobDirectory:        t.TempDir(),
		ProgressInterval:    time.Millisecond,
		BeforeModelTeardown: func() { teardowns.Add(1) },
	})
	defer lib.Close()
	lib.Refresh(context.Background())

	// Entry check: active lease must refuse immediately with MODEL_BUSY.
	release := lib.AcquireUse("localmodels/qwen3-4b-q4_k_m")
	ref, ok := lib.Act(context.Background(), Action{Name: ActionUpdateWeights, Model: "qwen3-4b:Q4_K_M", TargetRevision: testWeightRev}, time.Now().Add(5*time.Second))
	if !ok || ref == nil || ref.Code != CodeModelBusy {
		t.Fatalf("Act while leased = (%+v, %v), want MODEL_BUSY", ref, ok)
	}
	release()

	// Mid-stage lease: acquire lease while staging; post-stage must fail closed without teardown or unload.
	ref, ok = lib.Act(context.Background(), Action{Name: ActionUpdateWeights, Model: "qwen3-4b:Q4_K_M", TargetRevision: testWeightRev}, time.Now().Add(5*time.Second))
	if !ok || ref != nil {
		t.Fatalf("Act unleased = (%+v, %v), want accepted", ref, ok)
	}
	midRelease := lib.AcquireUse("localmodels/qwen3-4b-q4_k_m")
	defer midRelease()
	_ = os.Remove(gate)
	waitFor(t, "mid-stage weight update to stop", func() bool { return lib.ActiveJobCount() == 0 })
	if teardowns.Load() != 0 {
		t.Fatalf("teardowns = %d, want 0 while inference lease is active", teardowns.Load())
	}
	if calls := strings.Join(fake.calls(), "\n"); strings.Contains(calls, "unload ") || strings.Contains(calls, "--apply-staged") {
		t.Fatalf("must not unload or apply_staged while leased:\n%s", calls)
	}
	snap := lib.Refresh(context.Background())
	if len(snap.Models) != 1 || snap.Models[0].State != "loaded" || snap.Models[0].WeightUpdate == nil ||
		snap.Models[0].WeightUpdate.Error == nil || snap.Models[0].WeightUpdate.Error.Code != "JOB_RUNNING" {
		t.Fatalf("expected loaded model with JOB_RUNNING retryable notice, got %+v", snap.Models)
	}
	lib.mu.Lock()
	stillUnloading := lib.isUnloadingLocked("qwen3-4b:Q4_K_M")
	leftoverPreempt := len(lib.idlePreempt["qwen3-4b:Q4_K_M"])
	lib.mu.Unlock()
	if stillUnloading || leftoverPreempt != 0 {
		t.Fatalf("teardown state leaked: unloading=%v idlePreempt=%d", stillUnloading, leftoverPreempt)
	}
}

func TestLibraryWeightUpdateAbortsUnloadWhenLeaseArrivesDuringTeardown(t *testing.T) {
	fake := newFakeTool(t)
	row := model("qwen3-4b:Q4_K_M", "loaded")
	row["pi_model"] = "localmodels/qwen3-4b-q4_k_m"
	row["weight_update"] = weightUpdatePayload("qwen3-4b:Q4_K_M", nil)
	fake.write("status.json", status(row))
	fake.script("switch", fakeScript{
		Lines: []fakeLine{
			{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M"}`)},
			{Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M","staged":true,"switched":false}`)},
		},
	})
	fake.script("unload", fakeScript{
		Lines: []fakeLine{{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true,"model":"qwen3-4b:Q4_K_M"}`)}},
	})

	var (
		lib          *Library
		teardownOnce sync.Once
		leaseCh      = make(chan func(), 1)
	)
	lib = New(Options{
		Tool:             &fake.tool,
		Environment:      map[string]string{"LOCALMODELS_FAKE_TOOL": "1"},
		JobDirectory:     t.TempDir(),
		ProgressInterval: time.Millisecond,
		BeforeModelTeardown: func() {
			teardownOnce.Do(func() {
				leaseCh <- lib.AcquireUse("localmodels/qwen3-4b-q4_k_m")
			})
		},
	})
	defer lib.Close()
	lib.Refresh(context.Background())

	ref, ok := lib.Act(context.Background(), Action{Name: ActionUpdateWeights, Model: "qwen3-4b:Q4_K_M", TargetRevision: testWeightRev}, time.Now().Add(5*time.Second))
	if !ok || ref != nil {
		t.Fatalf("Act(update_weights) = (%+v, %v), want accepted", ref, ok)
	}
	waitFor(t, "teardown-preempted weight update to stop", func() bool { return lib.ActiveJobCount() == 0 })
	select {
	case release := <-leaseCh:
		defer release()
	default:
		t.Fatal("BeforeModelTeardown did not run")
	}
	if calls := strings.Join(fake.calls(), "\n"); strings.Contains(calls, "unload ") || strings.Contains(calls, "--apply-staged") {
		t.Fatalf("must not unload or apply_staged when lease arrives during BeforeModelTeardown:\n%s", calls)
	}
	snap := lib.Refresh(context.Background())
	if len(snap.Models) != 1 || snap.Models[0].State != "loaded" || snap.Models[0].WeightUpdate == nil ||
		snap.Models[0].WeightUpdate.Error == nil || snap.Models[0].WeightUpdate.Error.Code != "JOB_RUNNING" {
		t.Fatalf("expected loaded model with JOB_RUNNING retryable notice, got %+v", snap.Models)
	}
	lib.mu.Lock()
	stillUnloading := lib.isUnloadingLocked("qwen3-4b:Q4_K_M")
	leftoverPreempt := len(lib.idlePreempt["qwen3-4b:Q4_K_M"])
	lib.mu.Unlock()
	if stillUnloading || leftoverPreempt != 0 {
		t.Fatalf("teardown state leaked: unloading=%v idlePreempt=%d", stillUnloading, leftoverPreempt)
	}
}

func TestLibraryWeightUpdateSerializesWithEnsureLoadedActionsPrefetchAndStopAll(t *testing.T) {
	t.Run("loaded_teardown_and_apply_block_ensure_loaded_actions_and_prefetch", func(t *testing.T) {
		fake := newFakeTool(t)
		if err := os.WriteFile(filepath.Join(filepath.Dir(fake.tool.ModuleDirectory), "tool.json"), []byte(`{"capabilities":{"engineUpgrade":"1.0"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		row := model("qwen3-4b:Q4_K_M", "loaded")
		row["pi_model"] = "localmodels/qwen3-4b-q4_k_m"
		row["weight_update"] = weightUpdatePayload("qwen3-4b:Q4_K_M", map[string]any{"staged_ready": true})
		row["engine_update"] = map[string]any{
			"available": true, "upgradeable": true, "target_version": "0.9.9",
		}
		fake.write("status.json", status(row))
		unloadGate := filepath.Join(fake.state, "unload.gate")
		if err := os.WriteFile(unloadGate, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		idleRow := model("qwen3-4b:Q4_K_M", "idle")
		idleRow["pi_model"] = "localmodels/qwen3-4b-q4_k_m"
		idleRaw, _ := json.Marshal(status(idleRow))
		loadedRow := model("qwen3-4b:Q4_K_M", "loaded")
		loadedRow["pi_model"] = "localmodels/qwen3-4b-q4_k_m"
		loadedRaw, _ := json.Marshal(status(loadedRow))
		fake.script("unload", fakeScript{
			Lines:       []fakeLine{{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true,"model":"qwen3-4b:Q4_K_M"}`), WaitFile: "unload.gate"}},
			StatusAfter: idleRaw,
		})
		fake.script("switch", fakeScript{
			Lines:       []fakeLine{{Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M","staged":true,"switched":true}`)}},
			StatusAfter: idleRaw,
		})
		fake.script("load", fakeScript{
			Lines: []fakeLine{
				{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"phase","model":"qwen3-4b:Q4_K_M","phase":"load"}`)},
				{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true,"model":"qwen3-4b:Q4_K_M"}`)},
			},
			StatusAfter: loadedRaw,
		})

		teardownReached := make(chan struct{}, 1)
		lib := New(Options{
			Tool:             &fake.tool,
			Environment:      map[string]string{"LOCALMODELS_FAKE_TOOL": "1"},
			JobDirectory:     t.TempDir(),
			ProgressInterval: time.Millisecond,
			BeforeModelTeardown: func() {
				select {
				case teardownReached <- struct{}{}:
				default:
				}
			},
		})
		defer lib.Close()
		lib.Refresh(context.Background())

		ref, ok := lib.Act(context.Background(), Action{Name: ActionUpdateWeights, Model: "qwen3-4b:Q4_K_M", TargetRevision: testWeightRev}, time.Now().Add(5*time.Second))
		if !ok || ref != nil {
			t.Fatalf("Act(update_weights) = (%+v, %v)", ref, ok)
		}
		<-teardownReached
		waitFor(t, "unload subprocess to start", func() bool {
			return strings.Contains(strings.Join(fake.calls(), "\n"), "unload qwen3-4b:Q4_K_M")
		})

		// Concurrent EnsureLoaded must block until unload -> refresh -> apply_staged finishes,
		// never returning nil while the model is being unloaded.
		ensureDone := make(chan error, 1)
		go func() {
			ensureDone <- lib.EnsureLoaded(context.Background(), "localmodels/qwen3-4b-q4_k_m")
		}()
		select {
		case err := <-ensureDone:
			t.Fatalf("EnsureLoaded returned prematurely during weight teardown/apply: %v", err)
		case <-time.After(150 * time.Millisecond):
		}

		// Concurrent manual load, unload, and remove must refuse with JOB_RUNNING.
		for _, actName := range []string{ActionLoad, ActionUnload, ActionRemove} {
			r, answered := lib.Act(context.Background(), Action{Name: actName, Model: "qwen3-4b:Q4_K_M"}, time.Now().Add(2*time.Second))
			if !answered || r == nil || r.Code != "JOB_RUNNING" {
				t.Fatalf("Act(%s) during weight update = (%+v, %v), want JOB_RUNNING", actName, r, answered)
			}
		}

		// Background engine prefetch must not stage a model with an active weight update.
		rep := lib.StageDriftedEnginesBackground(context.Background(), "linux", func() bool { return false })
		if len(rep.Staged) != 0 || (!rep.Preempted && !slices.Contains(rep.Skipped, "qwen3-4b:Q4_K_M")) {
			t.Fatalf("expected prefetch to preempt or skip model with active weight update, got %+v", rep)
		}

		_ = os.Remove(unloadGate)
		if err := <-ensureDone; err != nil {
			t.Fatalf("EnsureLoaded after weight update = %v, want nil", err)
		}
		waitFor(t, "weight update to finish", func() bool { return lib.ActiveJobCount() == 0 })
		calls := "\n" + strings.Join(fake.calls(), "\n")
		applyIdx := strings.Index(calls, "--apply-staged")
		loadIdx := strings.Index(calls, "\nload qwen3-4b:Q4_K_M")
		if applyIdx < 0 || loadIdx < 0 || loadIdx < applyIdx {
			t.Fatalf("expected EnsureLoaded load strictly after apply_staged:\n%s", calls)
		}
	})

	t.Run("idle_apply_staged_serializes_with_ensure_loaded", func(t *testing.T) {
		fake := newFakeTool(t)
		row := model("qwen3-4b:Q4_K_M", "idle")
		row["pi_model"] = "localmodels/qwen3-4b-q4_k_m"
		row["weight_update"] = weightUpdatePayload("qwen3-4b:Q4_K_M", map[string]any{"staged_ready": true})
		fake.write("status.json", status(row))
		applyGate := filepath.Join(fake.state, "apply.gate")
		if err := os.WriteFile(applyGate, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		idleRow := model("qwen3-4b:Q4_K_M", "idle")
		idleRow["pi_model"] = "localmodels/qwen3-4b-q4_k_m"
		idleRaw, _ := json.Marshal(status(idleRow))
		loadedRow := model("qwen3-4b:Q4_K_M", "loaded")
		loadedRow["pi_model"] = "localmodels/qwen3-4b-q4_k_m"
		loadedRaw, _ := json.Marshal(status(loadedRow))
		fake.script("switch", fakeScript{
			Lines:       []fakeLine{{Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M","staged":true,"switched":true}`), WaitFile: "apply.gate"}},
			StatusAfter: idleRaw,
		})
		fake.script("load", fakeScript{
			Lines: []fakeLine{
				{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"phase","model":"qwen3-4b:Q4_K_M","phase":"load"}`)},
				{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true,"model":"qwen3-4b:Q4_K_M"}`)},
			},
			StatusAfter: loadedRaw,
		})

		lib := New(Options{Tool: &fake.tool, Environment: map[string]string{"LOCALMODELS_FAKE_TOOL": "1"}, JobDirectory: t.TempDir(), ProgressInterval: time.Millisecond})
		defer lib.Close()
		lib.Refresh(context.Background())

		ref, ok := lib.Act(context.Background(), Action{Name: ActionUpdateWeights, Model: "qwen3-4b:Q4_K_M", TargetRevision: testWeightRev}, time.Now().Add(5*time.Second))
		if !ok || ref != nil {
			t.Fatalf("Act(update_weights) = (%+v, %v)", ref, ok)
		}
		waitFor(t, "apply_staged subprocess to start", func() bool {
			return strings.Contains(strings.Join(fake.calls(), "\n"), "--apply-staged")
		})
		ensureDone := make(chan error, 1)
		go func() {
			ensureDone <- lib.EnsureLoaded(context.Background(), "localmodels/qwen3-4b-q4_k_m")
		}()
		select {
		case err := <-ensureDone:
			t.Fatalf("EnsureLoaded raced idle apply_staged instead of waiting: %v", err)
		case <-time.After(150 * time.Millisecond):
		}
		if calls := strings.Join(fake.calls(), "\n"); strings.Contains(calls, "load qwen3-4b:Q4_K_M") {
			t.Fatalf("EnsureLoaded dispatched load while idle apply_staged was still running:\n%s", calls)
		}
		_ = os.Remove(applyGate)
		if err := <-ensureDone; err != nil {
			t.Fatalf("EnsureLoaded after idle apply_staged = %v, want nil", err)
		}
	})

	t.Run("stop_all_fence_records_no_sticky_error_or_refresh", func(t *testing.T) {
		fake := newFakeTool(t)
		row := model("qwen3-4b:Q4_K_M", "idle")
		row["weight_update"] = weightUpdatePayload("qwen3-4b:Q4_K_M", nil)
		fake.write("status.json", status(row))
		stageGate := filepath.Join(fake.state, "stage.gate")
		if err := os.WriteFile(stageGate, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		fake.script("switch", fakeScript{
			Lines: []fakeLine{
				{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M"}`)},
				{Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M","staged":true,"switched":false}`), WaitFile: "stage.gate"},
			},
		})
		lib := New(Options{Tool: &fake.tool, Environment: map[string]string{"LOCALMODELS_FAKE_TOOL": "1"}, JobDirectory: t.TempDir(), ProgressInterval: time.Millisecond})
		defer lib.Close()
		lib.Refresh(context.Background())

		ref, ok := lib.Act(context.Background(), Action{Name: ActionUpdateWeights, Model: "qwen3-4b:Q4_K_M", TargetRevision: testWeightRev}, time.Now().Add(5*time.Second))
		if !ok || ref != nil {
			t.Fatalf("Act(update_weights) = (%+v, %v)", ref, ok)
		}
		endStop := lib.beginStopAll()
		callsBefore := len(fake.calls())
		_ = os.Remove(stageGate)
		waitFor(t, "fenced weight update to exit", func() bool { return lib.ActiveJobCount() == 0 })
		endStop()
		lib.mu.Lock()
		stickyErr := lib.weightUpdateErrors["qwen3-4b:Q4_K_M"]
		lib.mu.Unlock()
		if stickyErr != nil {
			t.Fatalf("StopAll fence stored sticky weightUpdateError: %+v", stickyErr)
		}
		for _, call := range fake.calls()[callsBefore:] {
			if strings.HasPrefix(call, "status ") || strings.Contains(call, "--apply-staged") {
				t.Fatalf("StopAll fence must not run Refresh or apply_staged, saw: %s", call)
			}
		}
	})
}

func TestLibraryWeightUpdateCancelSemantics(t *testing.T) {
	t.Run("refuses_cancel_with_invalid_state_during_applying", func(t *testing.T) {
		fake := newFakeTool(t)
		row := model("qwen3-4b:Q4_K_M", "idle")
		row["weight_update"] = weightUpdatePayload("qwen3-4b:Q4_K_M", map[string]any{"staged_ready": true})
		fake.write("status.json", status(row))
		applyGate := filepath.Join(fake.state, "apply.gate")
		if err := os.WriteFile(applyGate, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		doneRaw, _ := json.Marshal(status(model("qwen3-4b:Q4_K_M", "idle")))
		fake.script("switch", fakeScript{
			Lines:       []fakeLine{{Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M","staged":true,"switched":true}`), WaitFile: "apply.gate"}},
			StatusAfter: doneRaw,
		})
		lib := New(Options{Tool: &fake.tool, Environment: map[string]string{"LOCALMODELS_FAKE_TOOL": "1"}, JobDirectory: t.TempDir(), ProgressInterval: time.Millisecond})
		defer lib.Close()
		lib.Refresh(context.Background())

		ref, ok := lib.Act(context.Background(), Action{Name: ActionUpdateWeights, Model: "qwen3-4b:Q4_K_M", TargetRevision: testWeightRev}, time.Now().Add(5*time.Second))
		if !ok || ref != nil {
			t.Fatalf("Act(update_weights) = (%+v, %v)", ref, ok)
		}
		waitFor(t, "apply_staged to start", func() bool {
			return strings.Contains(strings.Join(fake.calls(), "\n"), "--apply-staged")
		})
		cancelRef, answered := lib.Act(context.Background(), Action{Name: ActionCancel, Model: "qwen3-4b:Q4_K_M"}, time.Now().Add(2*time.Second))
		if !answered || cancelRef == nil || cancelRef.Code != "INVALID_STATE" {
			t.Fatalf("Act(cancel) during applying = (%+v, %v), want INVALID_STATE", cancelRef, answered)
		}
		_ = os.Remove(applyGate)
		waitFor(t, "apply_staged to finish", func() bool { return lib.ActiveJobCount() == 0 })
		if cur := lib.Refresh(context.Background()); len(cur.Models) != 1 || cur.Models[0].WeightUpdate != nil {
			t.Fatalf("expected apply_staged to complete cleanly after refused cancel, got %+v", cur.Models)
		}
	})

	t.Run("early_cancel_interrupts_staging_subprocess_when_kit_cancel_returns_invalid_state", func(t *testing.T) {
		fake := newFakeTool(t)
		row := model("qwen3-4b:Q4_K_M", "idle")
		row["weight_update"] = weightUpdatePayload("qwen3-4b:Q4_K_M", nil)
		fake.write("status.json", status(row))
		stageGate := filepath.Join(fake.state, "stage.gate")
		if err := os.WriteFile(stageGate, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		fake.script("switch", fakeScript{
			Lines: []fakeLine{
				{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M"}`)},
				{Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M","staged":true,"switched":false}`), WaitFile: "stage.gate"},
			},
		})
		fake.script("cancel", fakeScript{
			Lines: []fakeLine{{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"error","code":"INVALID_STATE","message":"no claim yet"}`)}},
			Exit:  1,
		})
		lib := New(Options{Tool: &fake.tool, Environment: map[string]string{"LOCALMODELS_FAKE_TOOL": "1"}, JobDirectory: t.TempDir(), ProgressInterval: time.Millisecond})
		defer lib.Close()
		lib.Refresh(context.Background())

		ref, ok := lib.Act(context.Background(), Action{Name: ActionUpdateWeights, Model: "qwen3-4b:Q4_K_M", TargetRevision: testWeightRev}, time.Now().Add(5*time.Second))
		if !ok || ref != nil {
			t.Fatalf("Act(update_weights) = (%+v, %v)", ref, ok)
		}
		// Keep stageGate in place: cancel MUST kill the staging subprocess rather than leaking it.
		cancelRef, answered := lib.Act(context.Background(), Action{Name: ActionCancel, Model: "qwen3-4b:Q4_K_M"}, time.Now().Add(5*time.Second))
		if !answered || cancelRef != nil {
			t.Fatalf("early Act(cancel) = (%+v, %v), want accepted after interrupting staging subprocess", cancelRef, answered)
		}
		waitFor(t, "cancelled staging worker to exit", func() bool { return lib.ActiveJobCount() == 0 })
		if calls := strings.Join(fake.calls(), "\n"); strings.Contains(calls, "--apply-staged") {
			t.Fatalf("must not apply_staged after early cancel:\n%s", calls)
		}
	})

	t.Run("refused_cancel_does_not_split_overlay_cancelled_state", func(t *testing.T) {
		fake := newFakeTool(t)
		row := model("qwen3-4b:Q4_K_M", "idle")
		row["weight_update"] = weightUpdatePayload("qwen3-4b:Q4_K_M", nil)
		fake.write("status.json", status(row))
		stageGate := filepath.Join(fake.state, "stage.gate")
		if err := os.WriteFile(stageGate, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		doneRaw, _ := json.Marshal(status(model("qwen3-4b:Q4_K_M", "idle")))
		fake.script("switch", fakeScript{
			Lines: []fakeLine{
				{Line: json.RawMessage(`{"type":"phase","phase":"download","from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M"}`)},
				{Line: json.RawMessage(`{"type":"result","ok":true,"from_model":"qwen3-4b:Q4_K_M","to_model":"qwen3-4b:Q4_K_M","staged":true,"switched":false}`), WaitFile: "stage.gate"},
			},
			StatusAfter: doneRaw,
		})
		fake.script("cancel", fakeScript{
			Lines: []fakeLine{{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"error","code":"NETWORK_UNAVAILABLE","message":"cancel transport failed"}`)}},
			Exit:  1,
		})
		lib := New(Options{Tool: &fake.tool, Environment: map[string]string{"LOCALMODELS_FAKE_TOOL": "1"}, JobDirectory: t.TempDir(), ProgressInterval: time.Millisecond})
		defer lib.Close()
		lib.Refresh(context.Background())

		ref, ok := lib.Act(context.Background(), Action{Name: ActionUpdateWeights, Model: "qwen3-4b:Q4_K_M", TargetRevision: testWeightRev}, time.Now().Add(5*time.Second))
		if !ok || ref != nil {
			t.Fatalf("Act(update_weights) = (%+v, %v)", ref, ok)
		}
		cancelRef, answered := lib.Act(context.Background(), Action{Name: ActionCancel, Model: "qwen3-4b:Q4_K_M"}, time.Now().Add(5*time.Second))
		if !answered || cancelRef == nil || cancelRef.Code != "NETWORK_UNAVAILABLE" {
			t.Fatalf("refused Act(cancel) = (%+v, %v), want NETWORK_UNAVAILABLE", cancelRef, answered)
		}
		lib.mu.Lock()
		ov := lib.weightUpdates["qwen3-4b:Q4_K_M"]
		splitCancelled := ov != nil && ov.cancelled.Load()
		lib.mu.Unlock()
		if splitCancelled {
			t.Fatal("refused cancel must not leave overlay.cancelled set to true")
		}
		_ = os.Remove(stageGate)
		waitFor(t, "weight update to complete after refused cancel", func() bool { return lib.ActiveJobCount() == 0 })
		if calls := strings.Join(fake.calls(), "\n"); !strings.Contains(calls, "--apply-staged") {
			t.Fatalf("refused cancel silently aborted activation:\n%s", calls)
		}
	})
}
