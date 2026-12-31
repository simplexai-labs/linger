package localmodels

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func (l *Library) stagedEngines() map[string]stagedEngine {
	tool := l.currentTool()
	if tool == nil || tool.StateDirectory == "" {
		return make(map[string]stagedEngine)
	}
	l.engines.stagedMu.Lock()
	defer l.engines.stagedMu.Unlock()
	return readEngineState[stagedEngine](filepath.Join(tool.StateDirectory, "staged-engines.json"))
}

func TestIdleSwitchRebindsKitHTTPChatBeforeWaitingCallersProceed(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	const (
		modelID = "qwen3-4b"
		piModel = "localmodels-lib-qwen3/qwen3-4b"
	)
	staged := true
	h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", &staged)
	zero := 0
	h.activityResp[modelID] = KitRuntimeActivity{
		RuntimeID:      "rt-1",
		ModelID:        modelID,
		Checked:        true,
		Idle:           true,
		ActiveRequests: &zero,
		BusySlots:      &zero,
		LastRequestAt:  json.RawMessage(`"2026-12-27T11:50:00Z"`),
	}

	var (
		teardownCount    atomic.Int32
		invalidatedMu    sync.Mutex
		invalidatedCalls []string
		upgradeStarted   = make(chan struct{})
		allowUpgradeDone = make(chan struct{})
	)

	h.onAction = func(req map[string]any, _ string, _ <-chan struct{}) ([]json.RawMessage, int) {
		// Teardown notification must fire BEFORE Kit HTTP upgrade_engine starts.
		if teardownCount.Load() == 0 {
			t.Errorf("notifyBeforeModelTeardown was not invoked before upgrade_engine")
		}
		close(upgradeStarted)
		<-allowUpgradeDone
		// Switch Kit status to the new instance_id before reporting success.
		stagedAfter := false
		h.setLoadedModelStatus(modelID, piModel, testKitInstanceNew, "b5000", "b5000", &stagedAfter)
		return []json.RawMessage{
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"model_done","model_id":"qwen3-4b","ok":true,"was_loaded":true,"rolled_back":false}`),
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true,"upgraded":["qwen3-4b"],"failed":[],"rolled_back":[]}`),
		}, 0
	}

	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	lib := New(Options{
		ToolHandle:     h.handle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
		Now:            func() time.Time { return now },
		BeforeModelTeardown: func() {
			teardownCount.Add(1)
		},
		OnPrefixWarmupInvalidated: func(pm string) {
			invalidatedMu.Lock()
			invalidatedCalls = append(invalidatedCalls, pm)
			invalidatedMu.Unlock()
		},
	})
	defer lib.Close()
	h.attach(lib)
	lib.setEngineMaintenanceRunning(true)

	// Initial Refresh binds inst-old into models.json.
	snap := lib.Refresh(t.Context())
	if !snap.Available {
		t.Fatalf("initial Refresh failed: %+v", snap.Reason)
	}
	if entry := readManagedPiModels(ManagedPiDir(h.stateDir))["localmodels-lib-qwen3"]; entry.Headers[kitInstanceHeader] != testKitInstanceOld {
		t.Fatalf("expected initial X-LocalModels-Instance=%s, got %q", testKitInstanceOld, entry.Headers[kitInstanceHeader])
	}

	lib.setStagedEngine(modelID, "b5000")
	// Advance clock past 5-minute cooldown.
	now = now.Add(6 * time.Minute)

	switchDone := make(chan struct{})
	go func() {
		defer close(switchDone)
		lib.sweepIdleEngines(t.Context(), t.Context())
	}()

	<-upgradeStarted

	// While restarting: AcquireUse returns nil, IsLoadedHealthy returns false,
	// and EnsureLoaded blocks until Refresh rebinds inst-new into models.json.
	if rel := lib.AcquireUse(piModel); rel != nil {
		rel()
		t.Fatal("AcquireUse must return nil while idle engine switch is restarting")
	}
	if lib.IsLoadedHealthy(t.Context(), piModel) {
		t.Fatal("IsLoadedHealthy must return false while idle engine switch is restarting")
	}

	ensureDone := make(chan error, 1)
	go func() {
		ensureDone <- lib.EnsureLoaded(t.Context(), piModel)
	}()

	select {
	case err := <-ensureDone:
		t.Fatalf("EnsureLoaded returned prematurely during idle switch: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	// Let upgrade_engine finish; rebindSwitchedEngine runs Refresh + bindChat + SyncLocalPiProfile.
	close(allowUpgradeDone)

	select {
	case err := <-ensureDone:
		if err != nil {
			t.Fatalf("EnsureLoaded after idle switch failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for EnsureLoaded after idle switch")
	}

	// IMMEDIATELY when EnsureLoaded returns, models.json MUST already contain testKitInstanceNew!
	if entry := readManagedPiModels(ManagedPiDir(h.stateDir))["localmodels-lib-qwen3"]; entry.Headers[kitInstanceHeader] != testKitInstanceNew {
		t.Fatalf("models.json X-LocalModels-Instance = %q after EnsureLoaded returned, want %s", entry.Headers[kitInstanceHeader], testKitInstanceNew)
	}

	<-switchDone

	// Verify exact Kit HTTP upgrade_engine request payload.
	h.mu.Lock()
	if h.activityCalls != 1 {
		t.Fatalf("expected 1 activity probe call, got %d", h.activityCalls)
	}
	if len(h.actionReqs) != 1 {
		t.Fatalf("expected 1 upgrade_engine action call, got %d", len(h.actionReqs))
	}
	req := h.actionReqs[0]
	h.mu.Unlock()
	if req["action"] != ActionUpgradeEngine || req["model"] != modelID ||
		req["apply_staged"] != true || req["preserve_voice"] != true || req["cached_facts"] != true {
		t.Fatalf("unexpected Kit HTTP upgrade_engine payload: %+v", req)
	}
	if _, hasStageOnly := req["stage_only"]; hasStageOnly {
		t.Fatalf("apply_staged request must not set stage_only: %+v", req)
	}
	if len(lib.stagedEngines()) != 0 {
		t.Fatalf("expected staged-engines.json cleared after switch, got %+v", lib.stagedEngines())
	}

	// Subsequent AcquireUse succeeds cleanly.
	rel := lib.AcquireUse(piModel)
	if rel == nil {
		t.Fatal("AcquireUse must succeed after idle switch completes")
	}
	rel()
}

func TestIdleSwitchVoiceActiveMemoryTightDefersAndKeepsStagedReceipt(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	const (
		modelID = "qwen3-4b"
		piModel = "localmodels-lib-qwen3/qwen3-4b"
	)
	staged := true
	h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", &staged)
	zero := 0
	h.activityResp[modelID] = KitRuntimeActivity{
		ModelID: modelID, Checked: true, Idle: true, ActiveRequests: &zero, BusySlots: &zero,
	}
	h.onAction = func(_ map[string]any, _ string, _ <-chan struct{}) ([]json.RawMessage, int) {
		return []json.RawMessage{
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"model_done","model_id":"qwen3-4b","status":"skipped","reason":"VOICE_ACTIVE_MEMORY_TIGHT"}`),
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true,"skipped":["qwen3-4b"],"details":[{"model_id":"qwen3-4b","status":"skipped","reason":"VOICE_ACTIVE_MEMORY_TIGHT"}]}`),
		}, 0
	}

	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	lib := New(Options{
		ToolHandle:     h.handle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
		Now:            func() time.Time { return now },
	})
	defer lib.Close()
	h.attach(lib)
	lib.setEngineMaintenanceRunning(true)
	lib.Refresh(t.Context())
	lib.setStagedEngine(modelID, "b5000")

	now = now.Add(6 * time.Minute)
	lib.sweepIdleEngines(t.Context(), t.Context())

	// Staged receipt must be preserved and target must NOT be rejected.
	receipts := lib.stagedEngines()
	if receipts[modelID].TargetVersion != "b5000" {
		t.Fatalf("expected staged receipt preserved on VOICE_ACTIVE_MEMORY_TIGHT, got %+v", receipts)
	}
	if lib.engineUpgradeBlocked(engineTarget{modelID, "b5000"}) {
		t.Fatal("VOICE_ACTIVE_MEMORY_TIGHT deferral must not record rejection")
	}

	// Immediate second sweep must defer (cooldown reset to now).
	lib.sweepIdleEngines(t.Context(), t.Context())
	h.mu.Lock()
	if len(h.actionReqs) != 1 {
		t.Fatalf("expected second sweep within cooldown to defer, got %d action calls", len(h.actionReqs))
	}
	h.mu.Unlock()
}

func TestIdleSwitchRollbackSuppressesTargetInRejections(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	const (
		modelID = "qwen3-4b"
		piModel = "localmodels-lib-qwen3/qwen3-4b"
	)
	staged := true
	h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", &staged)
	zero := 0
	h.activityResp[modelID] = KitRuntimeActivity{
		ModelID: modelID, Checked: true, Idle: true, ActiveRequests: &zero, BusySlots: &zero,
	}
	h.onAction = func(_ map[string]any, _ string, _ <-chan struct{}) ([]json.RawMessage, int) {
		return []json.RawMessage{
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"model_done","model_id":"qwen3-4b","ok":false,"rolled_back":true,"rollback_ok":true,"status":"rolled_back"}`),
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":false,"rolled_back":["qwen3-4b"]}`),
		}, 1
	}

	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	lib := New(Options{
		ToolHandle:     h.handle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
		Now:            func() time.Time { return now },
	})
	defer lib.Close()
	h.attach(lib)
	lib.setEngineMaintenanceRunning(true)
	lib.Refresh(t.Context())
	lib.setStagedEngine(modelID, "b5000")

	now = now.Add(6 * time.Minute)
	lib.sweepIdleEngines(t.Context(), t.Context())

	if !lib.engineUpgradeBlocked(engineTarget{modelID, "b5000"}) {
		t.Fatal("expected rollback to permanently suppress target in engine-upgrade-rejected.json")
	}
	if len(lib.stagedEngines()) != 0 {
		t.Fatalf("expected staged receipt cleared after rollback, got %+v", lib.stagedEngines())
	}

	// Next sweep after another cooldown must skip suppressed target without calling Kit HTTP.
	now = now.Add(10 * time.Minute)
	lib.sweepIdleEngines(t.Context(), t.Context())
	h.mu.Lock()
	if len(h.actionReqs) != 1 {
		t.Fatalf("suppressed target must not be retried, got %d action calls", len(h.actionReqs))
	}
	h.mu.Unlock()
}

func TestIdleSwitchConcurrentModelSourceApplyPreservesCommittedSpecGen(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	const (
		modelID = "qwen3-4b"
		piModel = "localmodels-lib-qwen3/qwen3-4b"
	)
	staged := true
	h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", &staged)
	zero := 0
	h.activityResp[modelID] = KitRuntimeActivity{
		ModelID: modelID, Checked: true, Idle: true, ActiveRequests: &zero, BusySlots: &zero,
	}

	var ms *ModelSource
	var holdWriteLock sync.Mutex
	inWriteLock := make(chan struct{})
	releaseWriteLock := make(chan struct{})

	h.onAction = func(_ map[string]any, _ string, _ <-chan struct{}) ([]json.RawMessage, int) {
		// Hold ModelSource's settingsSyncMu.Lock() while rebindSwitchedEngine runs Refresh!
		go func() {
			_, _ = ms.withSettingsSyncWriteLocked(func() (wire.ModelSourceStatus, error) {
				holdWriteLock.Lock()
				defer holdWriteLock.Unlock()
				close(inWriteLock)
				<-releaseWriteLock
				return wire.ModelSourceStatus{}, nil
			})
		}()
		<-inWriteLock
		stagedAfter := false
		h.setLoadedModelStatus(modelID, piModel, testKitInstanceNew, "b5000", "b5000", &stagedAfter)
		return []json.RawMessage{
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"model_done","model_id":"qwen3-4b","ok":true,"was_loaded":true}`),
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true,"upgraded":["qwen3-4b"]}`),
		}, 0
	}

	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	var lib *Library
	ms = NewModelSource(ModelSourceOptions{
		StateDirectory: h.stateDir,
		ToolHandle:     h.handle,
	})
	lib = New(Options{
		ToolHandle:         h.handle,
		StateDirectory:     h.stateDir,
		IdleUnloadTTL:      -1,
		Now:                func() time.Time { return now },
		WithPiSettingsSync: ms.WithPiSettingsSync,
	})
	defer lib.Close()
	ms.library = lib
	h.attach(lib)
	lib.setEngineMaintenanceRunning(true)
	lib.Refresh(t.Context())
	lib.setStagedEngine(modelID, "b5000")

	now = now.Add(6 * time.Minute)
	lib.sweepIdleEngines(t.Context(), t.Context())

	// Refresh ran while settingsSyncMu was held, so committedSpecGen MUST be non-zero,
	// the healthy switched model MUST stay loaded (never marked unloaded), and AcquireUse
	// MUST stay fenced until settingsSyncMu unlocks and drains syncCurrentPiProfile.
	lib.mu.Lock()
	entry, stillUnpublished := lib.engines.unpublished[modelID]
	row := lib.rowLocked(func(m wire.LocalModel) bool { return m.ID == modelID })
	lib.mu.Unlock()
	if !stillUnpublished || entry.committedSpecGen == 0 {
		t.Fatalf("expected unpublished entry with committedSpecGen > 0, got present=%v entry=%+v", stillUnpublished, entry)
	}
	if row == nil || row.State != "loaded" {
		t.Fatalf("healthy switched model must not be marked unloaded while waiting on settingsSyncMu, got %+v", row)
	}
	if rel := lib.AcquireUse(piModel); rel != nil {
		rel()
		t.Fatal("AcquireUse must stay fenced until deferred Pi profile sync completes")
	}

	// Releasing settingsSyncMu triggers syncCurrentPiProfile -> writes inst-new and clears unpublished.
	close(releaseWriteLock)
	waitFor(t, "deferred Pi profile sync resolves unpublished model", func() bool {
		lib.mu.Lock()
		_, pending := lib.engines.unpublished[modelID]
		lib.mu.Unlock()
		return !pending
	})

	if entry := readManagedPiModels(ManagedPiDir(h.stateDir))["localmodels-lib-qwen3"]; entry.Headers[kitInstanceHeader] != testKitInstanceNew {
		t.Fatalf("models.json X-LocalModels-Instance = %q after drain, want %s", entry.Headers[kitInstanceHeader], testKitInstanceNew)
	}
	if rel := lib.AcquireUse(piModel); rel == nil {
		t.Fatal("AcquireUse must succeed after deferred Pi profile sync resolves")
	} else {
		rel()
	}
}

func TestIdleSwitchDefersDuringVoicePrefixWarmupAndReschedulesAfter(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	const (
		modelID = "qwen3-4b"
		piModel = "localmodels-lib-qwen3/qwen3-4b"
	)
	staged := true
	h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", &staged)
	zero := 0
	h.activityResp[modelID] = KitRuntimeActivity{
		ModelID: modelID, Checked: true, Idle: true, ActiveRequests: &zero, BusySlots: &zero,
	}
	h.onAction = func(_ map[string]any, _ string, _ <-chan struct{}) ([]json.RawMessage, int) {
		stagedAfter := false
		h.setLoadedModelStatus(modelID, piModel, testKitInstanceNew, "b5000", "b5000", &stagedAfter)
		return []json.RawMessage{
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"model_done","model_id":"qwen3-4b","ok":true,"was_loaded":true}`),
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true,"upgraded":["qwen3-4b"]}`),
		}, 0
	}

	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	lib := New(Options{
		ToolHandle:     h.handle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
		Now:            func() time.Time { return now },
	})
	defer lib.Close()
	h.attach(lib)
	lib.setEngineMaintenanceRunning(true)
	lib.Refresh(t.Context())
	lib.setStagedEngine(modelID, "b5000")

	// Simulate an active prefix warmup (including linger-voice cascaded prefill).
	lib.mu.Lock()
	lib.prefixWarmups[modelID] = &activePrefixWarmup{cancel: func() {}}
	lib.mu.Unlock()

	now = now.Add(6 * time.Minute)
	lib.sweepIdleEngines(t.Context(), t.Context())
	h.mu.Lock()
	if h.activityCalls != 0 || len(h.actionReqs) != 0 {
		t.Fatalf("idle switch must defer while prefixWarmups (linger-voice) is active, got activity=%d actions=%d", h.activityCalls, len(h.actionReqs))
	}
	h.mu.Unlock()

	// Once warmup finishes, sweepIdleEngines proceeds cleanly.
	lib.mu.Lock()
	delete(lib.prefixWarmups, modelID)
	lib.mu.Unlock()

	lib.sweepIdleEngines(t.Context(), t.Context())
	h.mu.Lock()
	if len(h.actionReqs) != 1 {
		t.Fatalf("expected idle switch to run after prefix warmup ended, got %d action calls", len(h.actionReqs))
	}
	h.mu.Unlock()
}

func TestKitHTTPBackgroundPrefetchPreemptionCancelsJobImmediately(t *testing.T) {
	scenarios := []struct {
		name    string
		preempt func(t *testing.T, h *kitHTTPTestHarness, lib *Library) func()
	}{
		{
			name: "AcquireUse",
			preempt: func(_ *testing.T, _ *kitHTTPTestHarness, lib *Library) func() {
				return lib.AcquireUse("localmodels-lib-qwen3/qwen3-4b")
			},
		},
		{
			name: "CancelBackgroundEnginePrefetch",
			preempt: func(t *testing.T, _ *kitHTTPTestHarness, lib *Library) func() {
				if err := lib.CancelBackgroundEnginePrefetch(t.Context()); err != nil {
					t.Errorf("CancelBackgroundEnginePrefetch failed: %v", err)
				}
				return func() {}
			},
		},
		{
			name: "UserAction",
			preempt: func(t *testing.T, _ *kitHTTPTestHarness, lib *Library) func() {
				rel, err := lib.beginUserPrefetchPreemption(t.Context())
				if err != nil {
					t.Errorf("beginUserPrefetchPreemption failed: %v", err)
					return func() {}
				}
				return rel
			},
		},
		{
			name: "RemoteKitSwitch",
			preempt: func(t *testing.T, h *kitHTTPTestHarness, lib *Library) func() {
				writeModelSourceJSON(t, h.stateDir, map[string]any{
					"schema":        modelSourceSchema,
					"mode":          "local",
					"runtime":       "pi",
					"runtime_model": remoteKitPrefix + strings.Repeat("b", 24) + "/remote-model",
				})
				_ = lib.CancelBackgroundEnginePrefetch(t.Context())
				return func() {}
			},
		},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			h := newKitHTTPTestHarness(t, "1.3")
			h.setLoadedModelStatus("qwen3-4b", "localmodels-lib-qwen3/qwen3-4b", testKitInstanceOld, "b4000", "b5000", nil)
			started := make(chan struct{})
			canceled := make(chan struct{})
			h.onAction = func(req map[string]any, _ string, cancelCh <-chan struct{}) ([]json.RawMessage, int) {
				if req["action"] != ActionUpgradeEngine || req["stage_only"] != true {
					t.Errorf("expected stage_only:true upgrade_engine action, got %+v", req)
				}
				close(started)
				<-cancelCh
				close(canceled)
				return []json.RawMessage{
					json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"error","code":"CANCELLED"}`),
				}, 130
			}

			lib := New(Options{
				ToolHandle:     h.handle,
				StateDirectory: h.stateDir,
				IdleUnloadTTL:  -1,
			})
			defer lib.Close()
			h.attach(lib)
			lib.Refresh(t.Context())

			done := make(chan EnginePrefetchReport, 1)
			go func() {
				done <- lib.StageDriftedEnginesBackground(t.Context(), "linux", nil)
			}()

			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatalf("%s: timed out waiting for background prefetch job to start", sc.name)
			}
			cleanup := sc.preempt(t, h, lib)
			defer cleanup()

			select {
			case <-canceled:
			case <-time.After(3 * time.Second):
				t.Fatalf("%s did not send POST /v1/jobs/<id>/cancel to Kit HTTP", sc.name)
			}

			select {
			case rep := <-done:
				if !rep.Preempted {
					t.Fatalf("%s: expected Preempted=true, got %+v", sc.name, rep)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("%s: StageDriftedEnginesBackground did not return promptly", sc.name)
			}

			h.mu.Lock()
			if h.cancelCalls == 0 {
				t.Fatalf("%s: expected Kit HTTP cancel endpoint to be called", sc.name)
			}
			h.mu.Unlock()
			if _, err := filepath.Abs(h.stateDir); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func setTwoLoadedModelsStatus(h *kitHTTPTestHarness, instA, instB string) {
	modelRow := func(id, piModel, inst string) map[string]any {
		providerID, servedModel, _ := strings.Cut(piModel, "/")
		return map[string]any{
			"id":             id,
			"name":           id,
			"family":         "qwen",
			"architecture":   "dense",
			"quant":          "Q4_K_M",
			"fit":            "gpu",
			"pool":           "gpu:0",
			"context_tokens": 32768,
			"download_bytes": 1000,
			"memory_bytes":   2000,
			"engine":         "llama.cpp",
			"state":          "loaded",
			"pi_model":       piModel,
			"capabilities":   []string{},
			"availability":   map[string]any{"downloadable": true, "loadable": true},
			"endpoint":       map[string]any{"base_url": "http://127.0.0.1:41234/v1"},
			"instance_id":    inst,
			"runtime":        map[string]any{"schema": "localmodels.serving/v1"},
			"model_runtime":  testModelRuntimeDoc(id, inst),
			"pi_spec": map[string]any{
				"provider":       providerID,
				"model":          servedModel,
				"pi_model":       piModel,
				"name":           id,
				"api":            "openai-completions",
				"base_url":       "http://127.0.0.1:41234/v1",
				"context_tokens": 32768,
			},
		}
	}
	doc := map[string]any{
		"schema":       statusSchema,
		"tool_version": "0.2.10rc3",
		"observed_at":  "2026-12-27T12:00:00Z",
		"host": map[string]any{
			"platform":     "linux",
			"arch":         "x86_64",
			"os_label":     "Linux",
			"engine_label": "llama.cpp",
			"gpus":         []any{},
		},
		"pools": []any{},
		"models": []any{
			modelRow("model-a", "localmodels-lib-a/model-a", instA),
			modelRow("model-b", "localmodels-lib-b/model-b", instB),
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		h.t.Fatal(err)
	}
	h.setStatus(raw)
}

func TestIdleSwitchModelSourceApplyPathAFastOKAndPathBRefreshResolveUnpublished(t *testing.T) {
	const (
		piA = "localmodels-lib-a/model-a"
		piB = "localmodels-lib-b/model-b"
	)

	t.Run("Path A fastOK true concurrent with switchIdleEngine Refresh drains inst-new and resolves unpublished", func(t *testing.T) {
		h := newKitHTTPTestHarness(t, "1.3")
		setTwoLoadedModelsStatus(h, testKitInstanceOld, testKitInstanceOld)

		var ms *ModelSource
		ms = NewModelSource(ModelSourceOptions{
			StateDirectory: h.stateDir,
			ToolHandle:     h.handle,
		})
		lib := New(Options{
			ToolHandle:         h.handle,
			StateDirectory:     h.stateDir,
			IdleUnloadTTL:      -1,
			WithPiSettingsSync: ms.WithPiSettingsSync,
		})
		defer lib.Close()
		ms.library = lib
		h.attach(lib)
		lib.healthCheck = func(context.Context, string) bool { return true }
		lib.Refresh(t.Context())
		lib.mu.Lock()
		lib.postSettleSnapshot = true
		lib.mu.Unlock()

		// Simulate applyLocalLocked taking Path A (fastOK == true) under
		// settingsSyncMu.Lock(): on the second /v1/runtimes/model-b probe
		// (inside fastLoadedSpecsWithGenForApply, AFTER it already snapshotted
		// pre-switch cachedSpecs with inst-old and cachedSpecGen), a concurrent
		// switchIdleEngine Refresh binds inst-new, bumps l.specGen, misses
		// settingsSyncMu.TryRLock(), and stamps committedSpecGen on
		// l.engines.unpublished["model-a"].
		var probeCount atomic.Int32
		h.mu.Lock()
		h.onRuntimeProbe = func(modelID string) {
			if modelID != "model-b" {
				return
			}
			if probeCount.Add(1) == 2 {
				setTwoLoadedModelsStatus(h, testKitInstanceNew, testKitInstanceOld)
				lib.mu.Lock()
				lib.engines.unpublished = map[string]unpublishedEngine{"model-a": {piModel: piA}}
				lib.mu.Unlock()
				lib.Refresh(t.Context())
			}
		}
		h.mu.Unlock()

		_, err := ms.withSettingsSyncWriteLocked(func() (wire.ModelSourceStatus, error) {
			return ms.applyLocalLocked(t.Context(), "model-b", nil)
		})
		if err != nil {
			t.Fatalf("withSettingsSyncWriteLocked failed: %v", err)
		}
		if got := probeCount.Load(); got < 2 {
			t.Fatalf("expected fastLoadedSpecsWithGenForApply to trigger 2nd runtime probe, got %d", got)
		}

		// After unlock, defer MUST have drained syncCurrentPiProfile with inst-new
		// and resolved l.engines.unpublished["model-a"].
		if entry := readManagedPiModels(ManagedPiDir(h.stateDir))["localmodels-lib-a"]; entry.Headers[kitInstanceHeader] != testKitInstanceNew {
			t.Fatalf("Path A models.json X-LocalModels-Instance for model-a = %q, want %s", entry.Headers[kitInstanceHeader], testKitInstanceNew)
		}
		lib.mu.Lock()
		_, orphaned := lib.engines.unpublished["model-a"]
		lib.mu.Unlock()
		if orphaned {
			t.Fatal("Path A left l.engines.unpublished[model-a] orphaned")
		}
		if got := lib.ActiveJobCount(); got != 0 {
			t.Fatalf("Path A ActiveJobCount() = %d, want 0", got)
		}
		if rel := lib.AcquireUse(piA); rel == nil {
			t.Fatal("Path A AcquireUse(piA) returned nil")
		} else {
			rel()
		}
	})

	t.Run("Path B fastOK false calling Refresh under settingsSyncMu resolves unpublished", func(t *testing.T) {
		h := newKitHTTPTestHarness(t, "1.3")
		setTwoLoadedModelsStatus(h, testKitInstanceNew, testKitInstanceOld)

		var ms *ModelSource
		ms = NewModelSource(ModelSourceOptions{
			StateDirectory: h.stateDir,
			ToolHandle:     h.handle,
		})
		lib := New(Options{
			ToolHandle:         h.handle,
			StateDirectory:     h.stateDir,
			IdleUnloadTTL:      -1,
			WithPiSettingsSync: ms.WithPiSettingsSync,
		})
		defer lib.Close()
		ms.library = lib
		h.attach(lib)
		// Force fastOK == false by leaving lib.current == nil before Apply.
		lib.mu.Lock()
		lib.engines.unpublished = map[string]unpublishedEngine{"model-a": {piModel: piA}}
		lib.mu.Unlock()

		_, err := ms.withSettingsSyncWriteLocked(func() (wire.ModelSourceStatus, error) {
			return ms.applyLocalLocked(t.Context(), "model-b", nil)
		})
		if err != nil {
			t.Fatalf("Path B applyLocalLocked failed: %v", err)
		}

		if entry := readManagedPiModels(ManagedPiDir(h.stateDir))["localmodels-lib-a"]; entry.Headers[kitInstanceHeader] != testKitInstanceNew {
			t.Fatalf("Path B models.json X-LocalModels-Instance for model-a = %q, want %s", entry.Headers[kitInstanceHeader], testKitInstanceNew)
		}
		lib.mu.Lock()
		_, orphaned := lib.engines.unpublished["model-a"]
		lib.mu.Unlock()
		if orphaned {
			t.Fatal("Path B left l.engines.unpublished[model-a] orphaned")
		}
		if got := lib.ActiveJobCount(); got != 0 {
			t.Fatalf("Path B ActiveJobCount() = %d, want 0", got)
		}
		if rel := lib.AcquireUse(piA); rel == nil {
			t.Fatal("Path B AcquireUse(piA) returned nil")
		} else {
			rel()
		}
	})
}

func TestManualEngineUpgradeDoesNotSetPreserveVoiceOnKit13(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	const (
		modelID = "qwen3-4b"
		piModel = "localmodels-lib-qwen3/qwen3-4b"
	)
	h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", nil)
	h.onAction = func(req map[string]any, _ string, _ <-chan struct{}) ([]json.RawMessage, int) {
		if req["stage_only"] == true {
			return []json.RawMessage{
				json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"stage_start","total_bytes":100}`),
				json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"stage_done","ok":true}`),
				json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true}`),
			}, 0
		}
		return []json.RawMessage{
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"model_swap_start","model_id":"qwen3-4b"}`),
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"model_done","model_id":"qwen3-4b","ok":true,"was_loaded":true}`),
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true,"upgraded":["qwen3-4b"]}`),
		}, 0
	}

	lib := New(Options{
		ToolHandle:     h.handle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
	})
	defer lib.Close()
	h.attach(lib)
	lib.Refresh(t.Context())

	refusal, answered := lib.Act(t.Context(), Action{
		Name:           ActionUpgradeEngine,
		Model:          modelID,
		ForceTerminate: true,
	}, time.Now().Add(5*time.Second))
	if !answered || refusal != nil {
		t.Fatalf("manual Act(upgrade_engine) = (%+v, %v), want accepted", refusal, answered)
	}

	waitFor(t, "manual upgrade_engine completion", func() bool {
		return lib.ActiveJobCount() == 0
	})

	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.actionReqs) == 0 {
		t.Fatal("expected at least 1 Kit HTTP upgrade_engine request")
	}
	for _, req := range h.actionReqs {
		if req["preserve_voice"] == true {
			t.Fatalf("manual ActionUpgradeEngine must NOT set preserve_voice:true on Kit 1.3, got %+v", req)
		}
	}
}

func TestStopAllClearsUnpublishedAwaitsPrefetchAndQueuesOrderedSnapshot(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	const (
		modelID = "qwen3-4b"
		piModel = "localmodels-lib-qwen3/qwen3-4b"
	)
	h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", nil)

	prefetchStarted := make(chan struct{})
	prefetchCanceled := make(chan struct{})
	h.onAction = func(req map[string]any, _ string, cancelCh <-chan struct{}) ([]json.RawMessage, int) {
		close(prefetchStarted)
		<-cancelCh
		close(prefetchCanceled)
		return []json.RawMessage{
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"error","code":"CANCELLED"}`),
		}, 130
	}
	h.onLifecycle = func(req map[string]any) (json.RawMessage, int) {
		// StopAll must have waited for prefetch cancellation before running stop.
		select {
		case <-prefetchCanceled:
		default:
			t.Errorf("StopAll ran lifecycle stop before background prefetch finished canceling")
		}
		return json.RawMessage(`{"ok":true,"used_full_shutdown":true}`), 0
	}

	var (
		pubMu        sync.Mutex
		publishedSeq []string
		stallOnce    sync.Once
		stallEntered = make(chan struct{})
		releaseStall = make(chan struct{})
	)
	lib := New(Options{
		ToolHandle:     h.handle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
		Publish: func(s wire.LocalModelsSnapshot) {
			state := ""
			if len(s.Models) > 0 {
				state = s.Models[0].State
			}
			if state == "loaded" {
				stallOnce.Do(func() {
					close(stallEntered)
					<-releaseStall
				})
			}
			pubMu.Lock()
			publishedSeq = append(publishedSeq, state)
			pubMu.Unlock()
		},
	})
	defer lib.Close()
	h.attach(lib)
	lib.mu.Lock()
	lib.current = &wire.LocalModelsSnapshot{
		Available: true,
		Models: []wire.LocalModel{{
			ID:      modelID,
			PiModel: piModel,
			State:   "loaded",
			Engine:  "llama.cpp",
			EngineUpdate: &wire.LocalModelEngineUpdate{
				Available:     true,
				Upgradeable:   true,
				TargetVersion: "b5000",
			},
		}},
	}
	lib.mu.Unlock()

	// Start background prefetch first.
	prefetchDone := make(chan EnginePrefetchReport, 1)
	go func() {
		prefetchDone <- lib.StageDriftedEnginesBackground(t.Context(), "linux", nil)
	}()
	select {
	case <-prefetchStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for prefetch start")
	}

	// Queue a pre-stop "loaded" snapshot that stalls the delivery worker, and
	// seed an unpublished entry that StopAll must clear.
	lib.publishMu.Lock()
	lib.queueSnapshotLocked(wire.LocalModelsSnapshot{
		Available: true,
		Models:    []wire.LocalModel{{ID: modelID, State: "loaded"}},
	})
	lib.publishMu.Unlock()
	<-stallEntered

	lib.mu.Lock()
	lib.engines.unpublished = map[string]unpublishedEngine{modelID: {piModel: piModel}}
	lib.mu.Unlock()

	ensureWait := make(chan error, 1)
	go func() {
		ensureWait <- lib.EnsureLoaded(t.Context(), piModel)
	}()

	stopDone := make(chan error, 1)
	go func() {
		_, err := lib.StopAll(t.Context(), StopOptions{Timeout: 5 * time.Second})
		stopDone <- err
	}()

	// Release the stalled pre-stop publisher after a short pause so any direct
	// out-of-order publish would have overtaken it.
	time.Sleep(30 * time.Millisecond)
	close(releaseStall)

	if err := <-stopDone; err != nil {
		t.Fatalf("StopAll failed: %v", err)
	}
	<-prefetchDone

	lib.mu.Lock()
	unpublishedLeft := len(lib.engines.unpublished)
	lib.mu.Unlock()
	if unpublishedLeft != 0 {
		t.Fatalf("expected StopAll to clear l.engines.unpublished, still has %d entries", unpublishedLeft)
	}

	// Waiting EnsureLoaded must wake cleanly (not hang on stale unpublished).
	select {
	case <-ensureWait:
	case <-time.After(3 * time.Second):
		t.Fatal("EnsureLoaded did not wake after StopAll cleared unpublished")
	}

	// Final delivered snapshot MUST be "idle" (strictly after "loaded", never out of order).
	lib.waitForSnapshotDelivery(t.Context())
	pubMu.Lock()
	defer pubMu.Unlock()
	if len(publishedSeq) == 0 || publishedSeq[len(publishedSeq)-1] != "idle" {
		t.Fatalf("expected final published state after StopAll to be idle, got sequence %v", publishedSeq)
	}
}

func TestIdleSwitchSyncCurrentPiProfileConcurrentRaces(t *testing.T) {
	const (
		modelID = "qwen3-4b"
		piModel = "localmodels-lib-qwen3/qwen3-4b"
	)

	t.Run("Scenario A syncCurrentPiProfile drains between specGen bump and committedSpecGen stamp", func(t *testing.T) {
		h := newKitHTTPTestHarness(t, "1.3")
		h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", nil)

		ms := NewModelSource(ModelSourceOptions{
			StateDirectory: h.stateDir,
			ToolHandle:     h.handle,
		})

		applyHeld := make(chan struct{})
		releaseApply := make(chan struct{})
		applyDone := make(chan struct{})
		var interceptOnce sync.Once
		var interceptEnabled atomic.Bool

		lib := New(Options{
			ToolHandle:     h.handle,
			StateDirectory: h.stateDir,
			IdleUnloadTTL:  -1,
			WithPiSettingsSync: func(fn func()) {
				ms.WithPiSettingsSync(fn)
				if interceptEnabled.Load() {
					interceptOnce.Do(func() {
						// finishRefreshLocked has bumped l.specGen to G2 and failed
						// TryRLock (setting settingsSyncMissed = true), but has NOT
						// reached committedSpecGen stamping yet. Release settingsSyncMu
						// so syncCurrentPiProfile runs for G2 while committedSpecGen == 0.
						close(releaseApply)
						<-applyDone
					})
				}
			},
		})
		defer lib.Close()
		ms.library = lib
		h.attach(lib)
		lib.Refresh(t.Context())

		// Prepare the post-switch status and rebindSwitchedEngine state.
		h.setLoadedModelStatus(modelID, piModel, testKitInstanceNew, "b5000", "b5000", nil)
		go func() {
			defer close(applyDone)
			_, _ = ms.withSettingsSyncWriteLocked(func() (wire.ModelSourceStatus, error) {
				close(applyHeld)
				<-releaseApply
				return wire.ModelSourceStatus{}, nil
			})
		}()
		<-applyHeld

		interceptEnabled.Store(true)
		lib.mu.Lock()
		stopGen := lib.stopGen
		lib.engineUpgrades[modelID] = &engineUpgradeOverlay{id: 1, piModel: piModel, restarting: true, silent: true}
		lib.mu.Unlock()

		lib.rebindSwitchedEngine(t.Context(), modelID, piModel, 1, stopGen)
		lib.releasePreclaimedEngineUpgrade(modelID, 1)

		if entry := readManagedPiModels(ManagedPiDir(h.stateDir))["localmodels-lib-qwen3"]; entry.Headers[kitInstanceHeader] != testKitInstanceNew {
			t.Fatalf("Scenario A models.json X-LocalModels-Instance = %q, want %s", entry.Headers[kitInstanceHeader], testKitInstanceNew)
		}
		lib.mu.Lock()
		_, orphaned := lib.engines.unpublished[modelID]
		lib.mu.Unlock()
		if orphaned {
			t.Fatal("Scenario A left l.engines.unpublished orphaned")
		}
		if got := lib.ActiveJobCount(); got != 0 {
			t.Fatalf("Scenario A ActiveJobCount() = %d, want 0", got)
		}
		if rel := lib.AcquireUse(piModel); rel == nil {
			t.Fatal("Scenario A AcquireUse returned nil")
		} else {
			rel()
		}
	})

	t.Run("Scenario B syncCurrentPiProfile drains before commit when prior current is unavailable", func(t *testing.T) {
		h := newKitHTTPTestHarness(t, "1.3")
		h.setLoadedModelStatus(modelID, piModel, testKitInstanceNew, "b5000", "b5000", nil)

		ms := NewModelSource(ModelSourceOptions{
			StateDirectory: h.stateDir,
			ToolHandle:     h.handle,
		})
		lib := New(Options{
			ToolHandle:         h.handle,
			StateDirectory:     h.stateDir,
			IdleUnloadTTL:      -1,
			WithPiSettingsSync: ms.WithPiSettingsSync,
		})
		defer lib.Close()
		ms.library = lib
		h.attach(lib)

		// Obtain a valid bound Kit spec and available snapshot without leaving
		// l.current available yet, simulating a prior failed status read.
		availableSnap := lib.Refresh(t.Context())
		if !availableSnap.Available {
			t.Fatalf("expected available snapshot, got %+v", availableSnap.Reason)
		}
		specs, specGen := lib.SpecsWithGen()
		if len(specs) == 0 || specGen == 0 {
			t.Fatalf("expected bound specs and non-zero specGen, got %d / %d", len(specs), specGen)
		}

		// Simulate the exact window between library.go:1447 (committedSpecGen
		// stamped) and library.go:1465 (l.commit(snapshot)) while l.current is
		// unavailable: syncCurrentPiProfile writes models.json for specGen and
		// clears settingsSyncMissed = false, skipping resolve because l.current
		// is unavailable.
		lib.mu.Lock()
		unavail := unavailable(CodeToolFailed, "prior read failed", lib.now())
		lib.current = &unavail
		lib.engines.unpublished = map[string]unpublishedEngine{
			modelID: {piModel: piModel, committedSpecGen: specGen},
		}
		lib.engines.syncedSpecGen = 0
		lib.mu.Unlock()

		_, err := ms.withSettingsSyncWriteLocked(func() (wire.ModelSourceStatus, error) {
			ms.settingsSyncMissed.Store(true)
			return wire.ModelSourceStatus{}, nil
		})
		if err != nil {
			t.Fatalf("withSettingsSyncWriteLocked failed: %v", err)
		}
		if ms.settingsSyncMissed.Load() {
			t.Fatal("expected syncCurrentPiProfile to clear settingsSyncMissed")
		}

		// Now finishRefreshLocked commits the available snapshot.
		lib.commit(availableSnap, true)

		lib.mu.Lock()
		_, orphaned := lib.engines.unpublished[modelID]
		lib.mu.Unlock()
		if orphaned {
			t.Fatal("Scenario B left l.engines.unpublished orphaned after l.commit")
		}
		if got := lib.ActiveJobCount(); got != 0 {
			t.Fatalf("Scenario B ActiveJobCount() = %d, want 0", got)
		}
		if rel := lib.AcquireUse(piModel); rel == nil {
			t.Fatal("Scenario B AcquireUse returned nil")
		} else {
			rel()
		}
	})

	t.Run("Scenario C withSettingsSyncWriteLocked 3-attempt cap schedules RefreshAsync", func(t *testing.T) {
		h := newKitHTTPTestHarness(t, "1.3")
		h.setLoadedModelStatus(modelID, piModel, testKitInstanceNew, "b5000", "b5000", nil)

		ms := NewModelSource(ModelSourceOptions{
			StateDirectory: h.stateDir,
			ToolHandle:     h.handle,
		})
		lib := New(Options{
			ToolHandle:         h.handle,
			StateDirectory:     h.stateDir,
			IdleUnloadTTL:      -1,
			WithPiSettingsSync: ms.WithPiSettingsSync,
		})
		defer lib.Close()
		ms.library = lib
		h.attach(lib)
		lib.Refresh(t.Context())

		var bgRefreshCalls atomic.Int32
		lib.backgroundRefresh = func() {
			bgRefreshCalls.Add(1)
		}

		var syncAttempts atomic.Int32
		ms.syncPiProfile = func(stateDir string, specs []DirectPiModelSpec, preferred string) (string, string, error) {
			syncAttempts.Add(1)
			dir, sel, err := SyncLocalPiProfile(stateDir, specs, preferred)
			// Advance l.specGen mid-sync on every attempt so catalog != l.specGen
			// keeps settingsSyncMissed == true across all 3 attempts.
			lib.mu.Lock()
			lib.specGen++
			lib.mu.Unlock()
			return dir, sel, err
		}

		_, err := ms.withSettingsSyncWriteLocked(func() (wire.ModelSourceStatus, error) {
			ms.settingsSyncMissed.Store(true)
			return wire.ModelSourceStatus{}, nil
		})
		if err != nil {
			t.Fatalf("withSettingsSyncWriteLocked failed: %v", err)
		}
		if got := syncAttempts.Load(); got != 3 {
			t.Fatalf("expected 3 syncCurrentPiProfile attempts, got %d", got)
		}
		if got := bgRefreshCalls.Load(); got != 1 {
			t.Fatalf("expected exhausted 3-attempt cap to schedule RefreshAsync once, got %d", got)
		}
	})
}

func TestConcurrentRefreshAndIdleSweepHaveNoPendingReadyRace(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	const (
		modelID = "qwen3-4b"
		piModel = "localmodels-lib-qwen3/qwen3-4b"
	)
	staged := true
	h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", &staged)

	lib := New(Options{
		ToolHandle:     h.handle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
	})
	defer lib.Close()
	h.attach(lib)
	lib.Refresh(t.Context())

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			lib.Refresh(t.Context())
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			lib.sweepIdleEngines(t.Context(), t.Context())
		}
	}()
	wg.Wait()
}

func TestPrefetchRestagesAfterKitEvictionOrApplySkipAndKitSwapResetsReady(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	const (
		modelID = "qwen3-4b"
		piModel = "localmodels-lib-qwen3/qwen3-4b"
	)
	stagedFalse := false
	h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", &stagedFalse)

	var stageCount atomic.Int32
	h.onAction = func(req map[string]any, _ string, _ <-chan struct{}) ([]json.RawMessage, int) {
		if req["stage_only"] == true {
			stageCount.Add(1)
			return []json.RawMessage{
				json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"stage_done","ok":true}`),
				json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true}`),
			}, 0
		}
		// Non-voice skip on apply_staged clears staged-engines.json.
		return []json.RawMessage{
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"model_done","model_id":"qwen3-4b","status":"skipped","reason":"CACHE_EVICTED"}`),
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true,"skipped":["qwen3-4b"]}`),
		}, 0
	}

	lib := New(Options{
		ToolHandle:     h.handle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
	})
	defer lib.Close()
	h.attach(lib)
	lib.Refresh(t.Context())

	// 1. First prefetch stages b5000.
	report1 := lib.StageDriftedEnginesBackground(t.Context(), "linux", nil)
	if len(report1.Staged) != 1 || stageCount.Load() != 1 {
		t.Fatalf("first prefetch = %+v (stageCount=%d), want 1 staged", report1, stageCount.Load())
	}

	// 2. Kit evicts its staged cache (staged_ready: false) and Refresh observes it.
	h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", &stagedFalse)
	lib.Refresh(t.Context())

	// Next prefetch MUST re-stage instead of skipping forever due to stale in-memory cache.
	report2 := lib.StageDriftedEnginesBackground(t.Context(), "linux", nil)
	if len(report2.Staged) != 1 || stageCount.Load() != 2 {
		t.Fatalf("post-eviction prefetch = %+v (stageCount=%d), want re-stage (2)", report2, stageCount.Load())
	}

	// 3. applyStaged receiving a non-voice skip clears staged-engines.json and ready state,
	// allowing the next prefetch to re-stage.
	target := engineTarget{modelID: modelID, version: "b5000"}
	lib.applyStaged(t.Context(), h.tool, h.handle.Generation(), target, Action{
		Name:        ActionUpgradeEngine,
		Model:       modelID,
		ApplyStaged: true,
	})
	report3 := lib.StageDriftedEnginesBackground(t.Context(), "linux", nil)
	if len(report3.Staged) != 1 || stageCount.Load() != 3 {
		t.Fatalf("post-skip prefetch = %+v (stageCount=%d), want re-stage (3)", report3, stageCount.Load())
	}

	// 4. A Kit swap (finishRefreshLocked with a fresh stagedReady map from the
	// new Kit) must replace old Kit readiness cleanly without aliasing.
	freshReady := map[engineTarget]bool{target: false}
	lib.refreshMu.Lock()
	snap, parsed, _ := lib.read(t.Context(), h.tool, h.handle.Generation())
	lib.finishRefreshLocked(t.Context(), h.tool, h.handle.Generation(), snap, parsed, freshReady, 0, true, nil)
	lib.refreshMu.Unlock()
	freshReady[target] = true // Mutating caller map must NOT alias l.engines.ready.
	lib.mu.Lock()
	gotReady := lib.engines.ready[target]
	lib.mu.Unlock()
	if gotReady {
		t.Fatal("finishRefreshLocked aliased stagedReady map instead of cloning fresh copy")
	}
}

func TestUnpublishedRecoveryPollingNonPiModelAndKitUpdaterClose(t *testing.T) {
	t.Run("failed post-switch Refresh while polling is active recovers via pollAdopted", func(t *testing.T) {
		h := newKitHTTPTestHarness(t, "1.3")
		const (
			modelID = "qwen3-4b"
			piModel = "localmodels-lib-qwen3/qwen3-4b"
		)
		h.setLoadedModelStatus(modelID, piModel, testKitInstanceNew, "b5000", "b5000", nil)

		lib := New(Options{
			ToolHandle:       h.handle,
			StateDirectory:   h.stateDir,
			IdleUnloadTTL:    -1,
			ProgressInterval: 10 * time.Millisecond,
		})
		defer lib.Close()
		h.attach(lib)
		lib.Refresh(t.Context())

		// Simulate an already-running pollAdopted loop (l.polling == true) while
		// a prior snapshot is available with NO adopted jobs, and an unpublished
		// entry arrives from a failed Refresh / SyncLocalPiProfile.
		lib.mu.Lock()
		lib.engines.unpublished = map[string]unpublishedEngine{modelID: {piModel: piModel}}
		lib.polling = true
		lib.wg.Add(1)
		lib.mu.Unlock()
		go lib.pollAdopted(false)

		waitFor(t, "pollAdopted clears unpublished", func() bool {
			lib.mu.Lock()
			defer lib.mu.Unlock()
			return len(lib.engines.unpublished) == 0 && !lib.polling
		})
		if rel := lib.AcquireUse(piModel); rel == nil {
			t.Fatal("AcquireUse must succeed once pollAdopted clears unpublished")
		} else {
			rel()
		}
	})

	t.Run("loaded drifted non-Pi model with empty PiModel never strands unpublished", func(t *testing.T) {
		h := newKitHTTPTestHarness(t, "1.3")
		const modelID = "whisper-large-v3"
		staged := true
		doc := map[string]any{
			"schema":       statusSchema,
			"tool_version": "0.2.10rc3",
			"observed_at":  "2026-12-27T12:00:00Z",
			"host": map[string]any{
				"platform": "linux", "arch": "x86_64", "os_label": "Linux", "engine_label": "llama.cpp", "gpus": []any{},
			},
			"pools": []any{},
			"models": []any{
				map[string]any{
					"id": modelID, "name": modelID, "family": "whisper", "architecture": "dense",
					"quant": "Q8_0", "fit": "gpu", "pool": "gpu:0", "context_tokens": 4096,
					"download_bytes": 1000, "memory_bytes": 2000, "engine": "llama.cpp",
					"state": "loaded", "pi_model": "", "capabilities": []string{},
					"availability": map[string]any{"downloadable": true, "loadable": true},
					"engine_update": map[string]any{
						"available": true, "upgradeable": true, "installed_version": "v1",
						"target_version": "v2", "reuses_weights": true, "staged_ready": staged,
					},
				},
			},
		}
		raw, _ := json.Marshal(doc)
		h.setStatus(raw)
		zero := 0
		h.activityResp[modelID] = KitRuntimeActivity{
			ModelID: modelID, Checked: true, Idle: true, ActiveRequests: &zero, BusySlots: &zero,
		}
		h.onAction = func(_ map[string]any, _ string, _ <-chan struct{}) ([]json.RawMessage, int) {
			return []json.RawMessage{
				json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"model_done","model_id":"whisper-large-v3","ok":true,"was_loaded":true}`),
				json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true,"upgraded":["whisper-large-v3"]}`),
			}, 0
		}

		if err := WriteModelSourceState(h.stateDir, storedModelSourceFile{
			Mode:         "local",
			Runtime:      "pi",
			RuntimeModel: "localmodels-lib-chat/chat",
		}); err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		lib := New(Options{
			ToolHandle:     h.handle,
			StateDirectory: h.stateDir,
			IdleUnloadTTL:  -1,
			Now:            func() time.Time { return now },
		})
		defer lib.Close()
		h.attach(lib)
		lib.setEngineMaintenanceRunning(true)
		lib.Refresh(t.Context())
		lib.setStagedEngine(modelID, "v2")
		now = now.Add(6 * time.Minute)

		lib.sweepIdleEngines(t.Context(), t.Context())

		h.mu.Lock()
		actionCalls := len(h.actionReqs)
		h.mu.Unlock()
		if actionCalls != 1 {
			t.Fatalf("expected 1 upgrade_engine action call for non-Pi model, got %d", actionCalls)
		}

		lib.mu.Lock()
		unpublishedCount := len(lib.engines.unpublished)
		lib.mu.Unlock()
		if unpublishedCount != 0 {
			t.Fatalf("non-Pi model left %d entries in l.engines.unpublished", unpublishedCount)
		}
		if got := lib.ActiveJobCount(); got != 0 {
			t.Fatalf("ActiveJobCount() = %d, want 0 after non-Pi idle switch", got)
		}
	})

	t.Run("KitUpdater.Close during applyStaged still runs post-switch Refresh on library ctx", func(t *testing.T) {
		h := newKitHTTPTestHarness(t, "1.3")
		const (
			modelID = "qwen3-4b"
			piModel = "localmodels-lib-qwen3/qwen3-4b"
		)
		staged := true
		h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", &staged)
		zero := 0
		h.activityResp[modelID] = KitRuntimeActivity{
			ModelID: modelID, Checked: true, Idle: true, ActiveRequests: &zero, BusySlots: &zero,
		}

		actionStarted := make(chan struct{})
		h.onAction = func(req map[string]any, _ string, cancelCh <-chan struct{}) ([]json.RawMessage, int) {
			if req["apply_staged"] != true {
				return []json.RawMessage{json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true}`)}, 0
			}
			// Simulate Kit having switched the engine to testKitInstanceNew right
			// as KitUpdater.Close() cancels the maintenance context.
			stagedAfter := false
			h.setLoadedModelStatus(modelID, piModel, testKitInstanceNew, "b5000", "b5000", &stagedAfter)
			close(actionStarted)
			<-cancelCh
			return []json.RawMessage{
				json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"model_done","model_id":"qwen3-4b","ok":true,"was_loaded":true}`),
				json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true,"upgraded":["qwen3-4b"]}`),
			}, 0
		}

		now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		lib := New(Options{
			ToolHandle:        h.handle,
			StateDirectory:    h.stateDir,
			IdleUnloadTTL:     -1,
			IdleSweepInterval: 10 * time.Millisecond,
			Now:               func() time.Time { return now },
		})
		defer lib.Close()
		h.attach(lib)
		lib.Refresh(t.Context())
		lib.setStagedEngine(modelID, "b5000")
		now = now.Add(6 * time.Minute)

		updater := NewKitUpdater(KitUpdaterOptions{
			ToolHandle:       h.handle,
			ToolsRoot:        t.TempDir(),
			StateDirectory:   h.stateDir,
			Library:          lib,
			DisableAutoCheck: true,
		})
		updater.Start(t.Context())

		select {
		case <-actionStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for idle switch apply_staged to start")
		}

		// Close KitUpdater mid-applyStaged while Library stays open; rebindSwitchedEngine
		// must still run post-switch Refresh on u.library.ctx and publish inst-new.
		updater.Close()

		if entry := readManagedPiModels(ManagedPiDir(h.stateDir))["localmodels-lib-qwen3"]; entry.Headers[kitInstanceHeader] != testKitInstanceNew {
			t.Fatalf("models.json X-LocalModels-Instance = %q after KitUpdater.Close mid-switch, want %s", entry.Headers[kitInstanceHeader], testKitInstanceNew)
		}
		lib.mu.Lock()
		unpublishedLeft := len(lib.engines.unpublished)
		lib.mu.Unlock()
		if unpublishedLeft != 0 {
			t.Fatalf("expected 0 unpublished entries after post-switch Refresh on library ctx, got %d", unpublishedLeft)
		}
	})
}

func TestIdleSwitchBusyDefersFullCooldownWithoutRebind(t *testing.T) {
	for _, busyCode := range []string{"BUSY", "LOCK_BUSY"} {
		t.Run(busyCode, func(t *testing.T) {
			h := newKitHTTPTestHarness(t, "1.3")
			const (
				modelID = "qwen3-4b"
				piModel = "localmodels-lib-qwen3/qwen3-4b"
			)
			staged := true
			h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", &staged)
			zero := 0
			h.activityResp[modelID] = KitRuntimeActivity{
				ModelID: modelID, Checked: true, Idle: true, ActiveRequests: &zero, BusySlots: &zero,
			}

			var (
				teardownCount atomic.Int32
				publishCount  atomic.Int32
				runtimeCount  atomic.Int32
				returnBusy    atomic.Bool
			)
			returnBusy.Store(true)
			h.onAction = func(_ map[string]any, _ string, _ <-chan struct{}) ([]json.RawMessage, int) {
				if returnBusy.Load() {
					return []json.RawMessage{
						json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"error","code":"` + busyCode + `","message":"busy"}`),
					}, 1
				}
				stagedAfter := false
				h.setLoadedModelStatus(modelID, piModel, testKitInstanceNew, "b5000", "b5000", &stagedAfter)
				return []json.RawMessage{
					json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"model_done","model_id":"qwen3-4b","ok":true,"was_loaded":true}`),
					json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true,"upgraded":["qwen3-4b"]}`),
				}, 0
			}

			now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
			lib := New(Options{
				ToolHandle:     h.handle,
				StateDirectory: h.stateDir,
				IdleUnloadTTL:  -1,
				Now:            func() time.Time { return now },
				Publish: func(_ wire.LocalModelsSnapshot) {
					publishCount.Add(1)
				},
				BeforeModelTeardown: func() {
					teardownCount.Add(1)
				},
				RuntimeChanged: func() {
					runtimeCount.Add(1)
				},
			})
			defer lib.Close()
			h.attach(lib)
			lib.setEngineMaintenanceRunning(true)
			lib.Refresh(t.Context())
			publishesBefore := publishCount.Load()

			lib.setStagedEngine(modelID, "b5000")
			now = now.Add(6 * time.Minute)
			lib.sweepIdleEngines(t.Context(), t.Context())

			h.mu.Lock()
			actionsAfterBusy := len(h.actionReqs)
			h.mu.Unlock()
			if actionsAfterBusy != 1 {
				t.Fatalf("expected 1 upgrade_engine action call, got %d", actionsAfterBusy)
			}
			if publishCount.Load() != publishesBefore {
				t.Fatalf("busy deferral must skip rebindSwitchedEngine Refresh: publishes %d -> %d", publishesBefore, publishCount.Load())
			}
			if runtimeCount.Load() != 0 {
				t.Fatalf("busy deferral must skip RuntimeChanged, got %d", runtimeCount.Load())
			}
			if receipts := lib.stagedEngines(); receipts[modelID].TargetVersion != "b5000" {
				t.Fatalf("busy deferral must keep staged receipt, got %+v", receipts)
			}
			if lib.engineUpgradeBlocked(engineTarget{modelID, "b5000"}) {
				t.Fatal("busy deferral must not reject or backoff-block the target")
			}

			// Sweeping 30s and 4m later must NOT retry during the 5m cooldown.
			now = now.Add(30 * time.Second)
			lib.sweepIdleEngines(t.Context(), t.Context())
			now = now.Add(4 * time.Minute)
			lib.sweepIdleEngines(t.Context(), t.Context())
			h.mu.Lock()
			actionsDuringCooldown := len(h.actionReqs)
			h.mu.Unlock()
			if actionsDuringCooldown != 1 || teardownCount.Load() != 1 {
				t.Fatalf("busy target retried during cooldown: actions=%d teardowns=%d", actionsDuringCooldown, teardownCount.Load())
			}

			// Once the full 5m cooldown elapses, the switch runs and succeeds.
			returnBusy.Store(false)
			now = now.Add(1 * time.Minute)
			lib.sweepIdleEngines(t.Context(), t.Context())
			h.mu.Lock()
			actionsAfterCooldown := len(h.actionReqs)
			h.mu.Unlock()
			if actionsAfterCooldown != 2 {
				t.Fatalf("expected retry after full cooldown, got %d actions", actionsAfterCooldown)
			}
		})
	}
}

func TestIdleSwitchNonVoiceSkippedDefersFullCooldownEvenWhenStatusKeepsStagedReady(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	const (
		modelID = "qwen3-4b"
		piModel = "localmodels-lib-qwen3/qwen3-4b"
	)
	staged := true
	h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", &staged)
	zero := 0
	h.activityResp[modelID] = KitRuntimeActivity{
		ModelID: modelID, Checked: true, Idle: true, ActiveRequests: &zero, BusySlots: &zero,
	}

	var teardownCount atomic.Int32
	h.onAction = func(_ map[string]any, _ string, _ <-chan struct{}) ([]json.RawMessage, int) {
		// Kit skips for a non-voice reason while disk status continues to report staged_ready: true.
		return []json.RawMessage{
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"model_done","model_id":"qwen3-4b","ok":true,"status":"skipped","reason":"POLICY_DEFERRED"}`),
			json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true,"skipped":["qwen3-4b"],"details":[{"model_id":"qwen3-4b","status":"skipped","reason":"POLICY_DEFERRED"}]}`),
		}, 0
	}

	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	lib := New(Options{
		ToolHandle:     h.handle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
		Now:            func() time.Time { return now },
		BeforeModelTeardown: func() {
			teardownCount.Add(1)
		},
	})
	defer lib.Close()
	h.attach(lib)
	lib.setEngineMaintenanceRunning(true)
	lib.Refresh(t.Context())
	lib.setStagedEngine(modelID, "b5000")

	now = now.Add(6 * time.Minute)
	lib.sweepIdleEngines(t.Context(), t.Context())

	if len(lib.stagedEngines()) != 0 {
		t.Fatalf("expected non-voice skipped to clear staged-engines.json, got %+v", lib.stagedEngines())
	}

	// Even though post-switch Refresh saw staged_ready: true again, sweeping
	// 30s and 4m later must NOT re-trigger apply_staged or teardown.
	now = now.Add(30 * time.Second)
	lib.sweepIdleEngines(t.Context(), t.Context())
	now = now.Add(4 * time.Minute)
	lib.sweepIdleEngines(t.Context(), t.Context())

	h.mu.Lock()
	actionsDuringCooldown := len(h.actionReqs)
	h.mu.Unlock()
	if actionsDuringCooldown != 1 || teardownCount.Load() != 1 {
		t.Fatalf("non-voice skipped retried during cooldown: actions=%d teardowns=%d", actionsDuringCooldown, teardownCount.Load())
	}

	// After the full 5m cooldown elapses, the next sweep can attempt again.
	now = now.Add(1 * time.Minute)
	lib.sweepIdleEngines(t.Context(), t.Context())
	h.mu.Lock()
	actionsAfterCooldown := len(h.actionReqs)
	h.mu.Unlock()
	if actionsAfterCooldown != 2 {
		t.Fatalf("expected retry after full cooldown, got %d actions", actionsAfterCooldown)
	}
}

func TestReconcileStagedEnginesClearsAbsentOrUnavailableUpdate(t *testing.T) {
	t.Run("omitted engine_update", func(t *testing.T) {
		h := newKitHTTPTestHarness(t, "1.3")
		const modelID = "qwen3-4b"
		h.setStatus([]byte(`{"schema":"` + statusSchema + `","tool_version":"0.2.10rc3","observed_at":"2026-12-27T12:00:00Z","host":{"platform":"linux","arch":"x86_64","os_label":"Linux","engine_label":"llama.cpp","gpus":[]},"pools":[],"models":[{"id":"qwen3-4b","name":"qwen3-4b","quant":"Q4_K_M","fit":"gpu","pool":"gpu:0","context_tokens":32768,"download_bytes":1000,"memory_bytes":2000,"engine":"llama.cpp","state":"loaded","availability":{"downloadable":true,"loadable":true}}]}`))
		lib := New(Options{ToolHandle: h.handle, StateDirectory: h.stateDir, IdleUnloadTTL: -1})
		defer lib.Close()
		h.attach(lib)
		lib.Refresh(t.Context())
		lib.setStagedEngine(modelID, "b5000")

		if receipts := lib.reconcileStagedEngines(); len(receipts) != 0 {
			t.Fatalf("expected stale receipt cleared when engine_update is omitted, got %+v", receipts)
		}
		if receipts := lib.stagedEngines(); len(receipts) != 0 {
			t.Fatalf("expected staged-engines.json cleared on disk, got %+v", receipts)
		}
	})

	t.Run("available false with empty installed_version", func(t *testing.T) {
		h := newKitHTTPTestHarness(t, "1.3")
		const modelID = "qwen3-4b"
		h.setStatus([]byte(`{"schema":"` + statusSchema + `","tool_version":"0.2.10rc3","observed_at":"2026-12-27T12:00:00Z","host":{"platform":"linux","arch":"x86_64","os_label":"Linux","engine_label":"llama.cpp","gpus":[]},"pools":[],"models":[{"id":"qwen3-4b","name":"qwen3-4b","quant":"Q4_K_M","fit":"gpu","pool":"gpu:0","context_tokens":32768,"download_bytes":1000,"memory_bytes":2000,"engine":"llama.cpp","state":"loaded","availability":{"downloadable":true,"loadable":true},"engine_update":{"available":false,"upgradeable":false}}]}`))
		lib := New(Options{ToolHandle: h.handle, StateDirectory: h.stateDir, IdleUnloadTTL: -1})
		defer lib.Close()
		h.attach(lib)
		lib.Refresh(t.Context())
		lib.setStagedEngine(modelID, "b5000")

		if receipts := lib.reconcileStagedEngines(); len(receipts) != 0 {
			t.Fatalf("expected stale receipt cleared when engine_update.available is false, got %+v", receipts)
		}
	})
}

func TestEngineDriftRejectsBlockedReason(t *testing.T) {
	model := wire.LocalModel{
		ID: "qwen3-4b",
		EngineUpdate: &wire.LocalModelEngineUpdate{
			Available:        true,
			Upgradeable:      true,
			InstalledVersion: "b4000",
			TargetVersion:    "b5000",
			BlockedReason:    "cuda_driver_update_required",
		},
	}
	if target, ok := engineDrift(model); ok {
		t.Fatalf("expected engineDrift to reject blocked_reason, got %+v", target)
	}
	model.EngineUpdate.BlockedReason = "   "
	if target, ok := engineDrift(model); !ok || target.version != "b5000" {
		t.Fatalf("expected whitespace-only blocked_reason to allow drift, got (%+v, %v)", target, ok)
	}
}
