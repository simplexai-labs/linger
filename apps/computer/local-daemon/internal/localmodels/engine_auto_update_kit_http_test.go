package localmodels

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/kitpolicy"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const (
	testKitInstanceOld = "11111111111111111111111111111111"
	testKitInstanceNew = "22222222222222222222222222222222"
	testKitRevision    = "0123456789abcdef"
)

func testModelRuntimeDoc(modelID, instanceID string) map[string]any {
	return map[string]any{
		"schema":      "localmodels.model-runtime/v1",
		"model_id":    modelID,
		"state":       "loaded",
		"instance_id": instanceID,
		"revision":    testKitRevision,
		"resources": map[string]any{
			"effective_context_window": 32768,
			"degraded":                 false,
		},
		"inference": map[string]any{
			"protocol":          "openai-chat",
			"vision":            false,
			"reasoning_efforts": []string{},
			"json_schema":       piNativeJSONSchemaUnsupported,
		},
		"optimizations": map[string]any{
			"prefix_warmup":      false,
			"room_warmup":        false,
			"conversation_cache": false,
			"prefill_progress":   false,
		},
	}
}

type noopWriteCloser struct {
	onClose func()
}

func (n *noopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (n *noopWriteCloser) Close() error {
	if n.onClose != nil {
		n.onClose()
	}
	return nil
}

// kitHTTPTestHarness provides an in-process Kit HTTP server wired into a
// Library without spawning Python subprocesses, so tests exercise real Kit
// HTTP payloads, headers, streaming jobs, cancellation, and bindChat rebinding
// deterministically under -race.
type kitHTTPTestHarness struct {
	t        *testing.T
	tool     *Tool
	handle   *ToolHandle
	server   *httptest.Server
	client   *KitClient
	stateDir string

	mu                sync.Mutex
	statusJSON        []byte
	activityResp      map[string]KitRuntimeActivity
	activityStatus    int
	activityCalls     int
	lifecycleReqs     []map[string]any
	actionReqs        []map[string]any
	cancelCalls       int
	onAction          func(req map[string]any, jobID string, cancelCh <-chan struct{}) (lines []json.RawMessage, exitCode int)
	onLifecycle       func(req map[string]any) (result json.RawMessage, exitCode int)
	onRuntimeProbe    func(modelID string)
	jobs              map[string]*kitHTTPTestJob
	rejectUnknownOpts bool
}

type kitHTTPTestJob struct {
	req       map[string]any
	kind      string
	cancelCh  chan struct{}
	cancelOne sync.Once
}

func (j *kitHTTPTestJob) cancel() {
	j.cancelOne.Do(func() { close(j.cancelCh) })
}

func newKitHTTPTestHarness(t *testing.T, engineUpgradeVersion string) *kitHTTPTestHarness {
	t.Helper()
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	modDir := filepath.Join(root, "modules")
	pkgDir := filepath.Join(modDir, "localmodels")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pkgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	pythonPath := filepath.Join(root, "python3")
	if err := os.WriteFile(pythonPath, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, mod := range []string{"model_server.py", "model_management.py", "model_lifecycle.py", "library_upgrade.py"} {
		if err := os.WriteFile(filepath.Join(pkgDir, mod), []byte("# stub\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if engineUpgradeVersion != "" {
		compat := fmt.Sprintf(`{"cliContract":"5.0","capabilities":{"engineUpgrade":%q}}`, engineUpgradeVersion)
		if err := os.WriteFile(filepath.Join(pkgDir, "compatibility.json"), []byte(compat), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	tool := &Tool{
		Python:          pythonPath,
		ModuleDirectory: modDir,
		StateDirectory:  stateDir,
		BaseDirectory:   filepath.Join(root, "models"),
	}
	h := &kitHTTPTestHarness{
		t:                 t,
		tool:              tool,
		handle:            NewToolHandle(tool),
		stateDir:          stateDir,
		activityResp:      make(map[string]KitRuntimeActivity),
		jobs:              make(map[string]*kitHTTPTestJob),
		rejectUnknownOpts: engineUpgradeVersion == "1.2",
	}

	const apiToken = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const mgmtToken = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/library/status":
			h.mu.Lock()
			raw := append([]byte(nil), h.statusJSON...)
			h.mu.Unlock()
			if len(raw) == 0 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(raw)

		case r.Method == http.MethodPost && r.URL.Path == lifecycleActions:
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			h.mu.Lock()
			reject := h.rejectUnknownOpts
			h.lifecycleReqs = append(h.lifecycleReqs, req)
			h.mu.Unlock()
			if reject {
				if _, has := req["apply_staged"]; has {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"invalid_action","detail":"unknown options"}`))
					return
				}
			}
			jobID := r.Header.Get("X-LocalModels-Request")
			h.mu.Lock()
			h.jobs[jobID] = &kitHTTPTestJob{req: req, kind: "lifecycle", cancelCh: make(chan struct{})}
			h.mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprintf(w, `{"job_id":%q}`, jobID)

		case r.Method == http.MethodPost && r.URL.Path == libraryActions:
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			h.mu.Lock()
			reject := h.rejectUnknownOpts
			h.actionReqs = append(h.actionReqs, req)
			h.mu.Unlock()
			if reject && req["action"] == ActionUpgradeEngine {
				for _, key := range []string{"apply_staged", "only_unloaded", "preserve_voice", "cached_facts"} {
					if _, has := req[key]; has {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":"invalid_action","detail":"unknown options"}`))
						return
					}
				}
			}
			jobID := r.Header.Get("X-LocalModels-Request")
			h.mu.Lock()
			h.jobs[jobID] = &kitHTTPTestJob{req: req, kind: "action", cancelCh: make(chan struct{})}
			h.mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_, _ = fmt.Fprintf(w, `{"job_id":%q}`, jobID)

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/jobs/") && strings.HasSuffix(r.URL.Path, "/cancel"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/jobs/"), "/cancel")
			h.mu.Lock()
			h.cancelCalls++
			job := h.jobs[id]
			h.mu.Unlock()
			if job != nil {
				job.cancel()
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/jobs/") && strings.HasSuffix(r.URL.Path, "/events"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/jobs/"), "/events")
			h.mu.Lock()
			job := h.jobs[id]
			onAction := h.onAction
			onLifecycle := h.onLifecycle
			h.mu.Unlock()
			if job == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			if job.kind == "lifecycle" {
				res := json.RawMessage(`{"already_healthy":[],"restored":[],"skipped":[],"errors":[]}`)
				exitCode := 0
				if onLifecycle != nil {
					res, exitCode = onLifecycle(job.req)
				}
				payload := fmt.Sprintf(`{"schema":%q,"result":%s}`, kitLifecycleSchema, string(res))
				_, _ = fmt.Fprintf(w, "{\"data\":%s}\n{\"exit_code\":%d}\n", payload, exitCode)
				if flusher != nil {
					flusher.Flush()
				}
				return
			}
			var lines []json.RawMessage
			exitCode := 0
			if onAction != nil {
				lines, exitCode = onAction(job.req, id, job.cancelCh)
			}
			for _, line := range lines {
				_, _ = fmt.Fprintf(w, "{\"data\":%s}\n", string(line))
				if flusher != nil {
					flusher.Flush()
				}
			}
			_, _ = fmt.Fprintf(w, "{\"exit_code\":%d}\n", exitCode)
			if flusher != nil {
				flusher.Flush()
			}

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/runtimes/") && strings.HasSuffix(r.URL.Path, "/activity"):
			modelID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/runtimes/"), "/activity")
			h.mu.Lock()
			h.activityCalls++
			status := h.activityStatus
			resp, has := h.activityResp[modelID]
			h.mu.Unlock()
			if status != 0 && status != http.StatusOK {
				w.WriteHeader(status)
				if status == http.StatusNotFound {
					_, _ = w.Write([]byte(`{"error":"not_found"}`))
				}
				return
			}
			if !has {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"not_found"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/runtimes/"):
			modelID := strings.TrimPrefix(r.URL.Path, "/v1/runtimes/")
			h.mu.Lock()
			onProbe := h.onRuntimeProbe
			h.mu.Unlock()
			if onProbe != nil {
				onProbe(modelID)
			}
			h.mu.Lock()
			raw := append([]byte(nil), h.statusJSON...)
			h.mu.Unlock()
			var statusDoc struct {
				Models []struct {
					ID         string `json:"id"`
					State      string `json:"state"`
					InstanceID string `json:"instance_id"`
				} `json:"models"`
			}
			_ = json.Unmarshal(raw, &statusDoc)
			var runtimes []map[string]any
			for _, m := range statusDoc.Models {
				if m.ID == modelID && m.State == "loaded" && m.InstanceID != "" {
					runtimes = append(runtimes, testModelRuntimeDoc(m.ID, m.InstanceID))
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"schema": "localmodels.runtimes/v1",
				"audio":  true,
				"models": runtimes,
			})

		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not_found"}`))
		}
	}))
	t.Cleanup(h.server.Close)

	client, err := NewKitClient(h.server.URL, apiToken)
	if err != nil {
		t.Fatal(err)
	}
	client.management = mgmtToken
	client.privateStatus = true
	client.chat = true
	client.audio = true
	client.capacity = true
	h.client = client
	t.Cleanup(client.Close)
	return h
}

func (h *kitHTTPTestHarness) attach(lib *Library) {
	h.t.Helper()
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		h.t.Fatal(err)
	}
	_ = wPipe.Close()
	done := make(chan struct{})
	var once sync.Once
	closeDone := func() { once.Do(func() { close(done) }) }
	h.client.done = done
	lib.kitGate <- struct{}{}
	lib.kitProcess = &kitProcess{
		client:     h.client,
		generation: lib.toolHandle.Generation(),
		input:      &noopWriteCloser{onClose: closeDone},
		pipe:       rPipe,
		done:       done,
	}
	<-lib.kitGate
}

func (h *kitHTTPTestHarness) setStatus(raw []byte) {
	h.mu.Lock()
	h.statusJSON = append([]byte(nil), raw...)
	h.mu.Unlock()
}

func (h *kitHTTPTestHarness) setLoadedModelStatus(modelID, piModel, instanceID, installedVer, targetVer string, stagedReady *bool) {
	eu := map[string]any{
		"available":         targetVer != "" && targetVer != installedVer,
		"upgradeable":       targetVer != "" && targetVer != installedVer,
		"installed_version": installedVer,
		"target_version":    targetVer,
		"reuses_weights":    true,
		"requires_restart":  true,
	}
	if stagedReady != nil {
		eu["staged_ready"] = *stagedReady
	}
	providerID, servedModel, _ := strings.Cut(piModel, "/")
	if providerID == "" || servedModel == "" {
		providerID = "localmodels-lib-test"
		servedModel = modelID
		piModel = providerID + "/" + servedModel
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
			map[string]any{
				"id":             modelID,
				"name":           modelID,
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
				"instance_id":    instanceID,
				"runtime":        map[string]any{"schema": "localmodels.serving/v1"},
				"model_runtime":  testModelRuntimeDoc(modelID, instanceID),
				"engine_update":  eu,
				"pi_spec": map[string]any{
					"provider":       providerID,
					"model":          servedModel,
					"pi_model":       piModel,
					"name":           modelID,
					"api":            "openai-completions",
					"base_url":       "http://127.0.0.1:41234/v1",
					"context_tokens": 32768,
				},
			},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		h.t.Fatal(err)
	}
	h.setStatus(raw)
}

func TestSupportsKitHTTPEngineAutoUpdateCapabilityGate(t *testing.T) {
	makeTool := func(compatJSON string) *Tool {
		dir := t.TempDir()
		pkgDir := filepath.Join(dir, "localmodels")
		if err := os.MkdirAll(pkgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if compatJSON != "" {
			if err := os.WriteFile(filepath.Join(pkgDir, "compatibility.json"), []byte(compatJSON), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return &Tool{ModuleDirectory: dir}
	}

	if (*Tool)(nil).SupportsKitHTTPEngineAutoUpdate() {
		t.Fatal("nil tool must not support Kit HTTP engine auto-update")
	}
	if makeTool("").SupportsKitHTTPEngineAutoUpdate() {
		t.Fatal("missing manifest must fail closed")
	}
	if makeTool(`{"capabilities":{"engineUpgrade":true}}`).SupportsKitHTTPEngineAutoUpdate() {
		t.Fatal("boolean true without version must fail closed")
	}
	t12 := makeTool(`{"capabilities":{"engineUpgrade":"1.2"}}`)
	if t12.SupportsKitHTTPEngineAutoUpdate() {
		t.Fatal("engineUpgrade 1.2 (0.2.10rc2) must fail closed for Kit HTTP engine auto-update")
	}
	t13 := makeTool(`{"capabilities":{"engineUpgrade":"1.3"}}`)
	if !t13.SupportsKitHTTPEngineAutoUpdate() {
		t.Fatal("engineUpgrade 1.3 must enable Kit HTTP engine auto-update")
	}
	t20 := makeTool(`{"capabilities":{"engine_upgrade":"2.0"}}`)
	if !t20.SupportsKitHTTPEngineAutoUpdate() {
		t.Fatal("engine_upgrade 2.0 must enable Kit HTTP engine auto-update")
	}
}

func TestKitHTTP2x2DegradationOn12Vs13AndEnvOptOut(t *testing.T) {
	t.Run("kit 1.2 fail-closed omits EngineAutoUpdateEnabled and apply_staged with zero 400s", func(t *testing.T) {
		h := newKitHTTPTestHarness(t, "1.2")
		writeModelSourceJSON(t, h.stateDir, map[string]any{
			"schema":        modelSourceSchema,
			"mode":          "local",
			"runtime":       "pi",
			"runtime_model": "localmodels-lib-qwen3/qwen3-4b",
		})
		staged := true
		h.setLoadedModelStatus("qwen3-4b", "localmodels-lib-qwen3/qwen3-4b", testKitInstanceOld, "b4000", "b5000", &staged)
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

		snap := lib.Refresh(t.Context())
		if !snap.Available {
			t.Fatalf("expected available snapshot on 1.2 Kit, got %+v", snap.Reason)
		}
		if snap.EngineAutoUpdateEnabled != nil {
			t.Fatalf("expected EngineAutoUpdateEnabled == nil on 1.2 Kit, got %v", *snap.EngineAutoUpdateEnabled)
		}
		if lib.EngineAutoUpdateEnabled() {
			t.Fatal("EngineAutoUpdateEnabled() must be false on 1.2 Kit")
		}

		// Startup restore must omit apply_staged (0 HTTP 400s on 1.2 Kit).
		if _, err := lib.RestoreOnStartup(t.Context(), RestoreOptions{}); err != nil {
			t.Fatalf("RestoreOnStartup on 1.2 Kit failed: %v", err)
		}
		h.mu.Lock()
		if len(h.lifecycleReqs) != 1 {
			t.Fatalf("expected 1 lifecycle request, got %d", len(h.lifecycleReqs))
		}
		if _, hasApplyStaged := h.lifecycleReqs[0]["apply_staged"]; hasApplyStaged {
			t.Fatalf("1.2 Kit restore must omit apply_staged, got %+v", h.lifecycleReqs[0])
		}
		h.mu.Unlock()

		// Idle switch must be a complete no-op on 1.2 Kit (0 activity or action calls).
		now = now.Add(10 * time.Minute)
		lib.sweepIdleEngines(t.Context(), t.Context())
		h.mu.Lock()
		if h.activityCalls != 0 || len(h.actionReqs) != 0 {
			t.Fatalf("1.2 Kit must not call activity (%d) or actions (%d)", h.activityCalls, len(h.actionReqs))
		}
		h.mu.Unlock()
	})

	t.Run("kit 1.3 activates auto-update, honors env opt-out and fence, sends restore apply_staged", func(t *testing.T) {
		h := newKitHTTPTestHarness(t, "1.3")
		writeModelSourceJSON(t, h.stateDir, map[string]any{
			"schema":        modelSourceSchema,
			"mode":          "local",
			"runtime":       "pi",
			"runtime_model": "localmodels-lib-qwen3/qwen3-4b",
		})
		h.setLoadedModelStatus("qwen3-4b", "localmodels-lib-qwen3/qwen3-4b", testKitInstanceOld, "b4000", "b5000", nil)
		published := &recorder{}
		lib := New(Options{
			ToolHandle:     h.handle,
			StateDirectory: h.stateDir,
			Publish:        published.publish,
			IdleUnloadTTL:  -1,
		})
		defer lib.Close()
		h.attach(lib)

		// Before maintenance loop starts, supported local Kit reports false (not nil).
		snap := lib.Refresh(t.Context())
		if snap.EngineAutoUpdateEnabled == nil || *snap.EngineAutoUpdateEnabled {
			t.Fatalf("expected EngineAutoUpdateEnabled == false before maintenance starts, got %v", snap.EngineAutoUpdateEnabled)
		}

		// Starting maintenance flips EngineAutoUpdateEnabled to true and republishes.
		lib.setEngineMaintenanceRunning(true)
		lib.waitForSnapshotDelivery(t.Context())
		if snap := lib.Snapshot(); snap == nil || snap.EngineAutoUpdateEnabled == nil || !*snap.EngineAutoUpdateEnabled {
			t.Fatalf("expected EngineAutoUpdateEnabled == true while running, got %+v", snap)
		}
		if !lib.EngineAutoUpdateEnabled() {
			t.Fatal("EngineAutoUpdateEnabled() must be true on 1.3 Kit when running")
		}

		// Update EngineAutoUpdateEnabled to false when maintenance stops, and verify
		// Refresh preserves it.
		lib.setEngineMaintenanceRunning(false)
		lib.waitForSnapshotDelivery(t.Context())
		refreshed := lib.Refresh(t.Context())
		if refreshed.EngineAutoUpdateEnabled == nil || *refreshed.EngineAutoUpdateEnabled {
			t.Fatalf("expected false when maintenance stopped after Refresh, got %v", refreshed.EngineAutoUpdateEnabled)
		}
		lib.setEngineMaintenanceRunning(true)
		lib.waitForSnapshotDelivery(t.Context())

		// RestoreOnStartup sends apply_staged: true on 1.3 Kit when enabled.
		if _, err := lib.RestoreOnStartup(t.Context(), RestoreOptions{}); err != nil {
			t.Fatalf("RestoreOnStartup on 1.3 Kit failed: %v", err)
		}
		h.mu.Lock()
		if len(h.lifecycleReqs) != 1 || h.lifecycleReqs[0]["apply_staged"] != true {
			t.Fatalf("expected restore apply_staged:true on 1.3 Kit, got %+v", h.lifecycleReqs)
		}
		h.mu.Unlock()

		// Env opt-out LINGER_LOCALMODELS_ENGINE_AUTO_UPDATE=false reports false and omits apply_staged.
		libOptOut := New(Options{
			ToolHandle:     h.handle,
			StateDirectory: h.stateDir,
			Environment:    map[string]string{EngineAutoUpdateEnvVar: "false"},
			IdleUnloadTTL:  -1,
		})
		defer libOptOut.Close()
		h.attach(libOptOut)
		libOptOut.setEngineMaintenanceRunning(true)
		optSnap := libOptOut.Refresh(t.Context())
		if optSnap.EngineAutoUpdateEnabled == nil || *optSnap.EngineAutoUpdateEnabled {
			t.Fatalf("expected false under env opt-out, got %v", optSnap.EngineAutoUpdateEnabled)
		}
		if _, err := libOptOut.RestoreOnStartup(t.Context(), RestoreOptions{}); err != nil {
			t.Fatalf("RestoreOnStartup under env opt-out failed: %v", err)
		}
		h.mu.Lock()
		lastReq := h.lifecycleReqs[len(h.lifecycleReqs)-1]
		if _, has := lastReq["apply_staged"]; has {
			t.Fatalf("env opt-out must omit apply_staged on restore, got %+v", lastReq)
		}
		h.mu.Unlock()
	})
}

func TestEngineAutoUpdateRemoteAndDormantKitIsolation(t *testing.T) {
	t.Run("remote HTTPS Kit suppresses local maintenance and never blocks AcquireUse", func(t *testing.T) {
		h := newKitHTTPTestHarness(t, "1.3")
		staged := true
		h.setLoadedModelStatus("qwen3-4b", "localmodels-lib-qwen3/qwen3-4b", testKitInstanceOld, "b4000", "b5000", &staged)
		remoteSelector := remoteKitPrefix + strings.Repeat("a", 24) + "/qwen3-remote"
		writeModelSourceJSON(t, h.stateDir, map[string]any{
			"schema":        modelSourceSchema,
			"mode":          "local",
			"runtime":       "pi",
			"runtime_model": remoteSelector,
		})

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

		snap := lib.Refresh(t.Context())
		if snap.EngineAutoUpdateEnabled != nil {
			t.Fatalf("remote HTTPS Kit must omit EngineAutoUpdateEnabled, got %v", *snap.EngineAutoUpdateEnabled)
		}
		if lib.EngineAutoUpdateEnabled() {
			t.Fatal("EngineAutoUpdateEnabled() must be false for remote HTTPS Kit")
		}

		// Background staging and idle switch must be complete no-ops (0 Kit HTTP calls).
		now = now.Add(10 * time.Minute)
		rep := lib.StageDriftedEnginesBackground(t.Context(), "linux", nil)
		if len(rep.Staged) != 0 || len(rep.Failed) != 0 {
			t.Fatalf("expected no-op prefetch under remote Kit, got %+v", rep)
		}
		lib.sweepIdleEngines(t.Context(), t.Context())
		h.mu.Lock()
		if h.activityCalls != 0 || len(h.actionReqs) != 0 {
			t.Fatalf("remote Kit must not wake local activity (%d) or actions (%d)", h.activityCalls, len(h.actionReqs))
		}
		h.mu.Unlock()

		// Even while a local Kit swap fence and restarting overlay are active,
		// AcquireUse on the remote HTTPS Kit selector MUST still succeed (non-nil).
		lib.mu.Lock()
		lib.kitSwitchDone = make(chan struct{})
		lib.engineUpgrades["qwen3-4b"] = &engineUpgradeOverlay{id: 1, restarting: true, silent: true, piModel: "localmodels-lib-qwen3/qwen3-4b"}
		lib.mu.Unlock()

		release := lib.AcquireUse(remoteSelector)
		if release == nil {
			t.Fatal("AcquireUse(remoteSelector) returned nil while local restart fence was active")
		}
		release()
		lib.mu.Lock()
		close(lib.kitSwitchDone)
		lib.kitSwitchDone = nil
		delete(lib.engineUpgrades, "qwen3-4b")
		lib.mu.Unlock()
	})

	t.Run("dormant TOOL_INACTIVE Kit stays idle until activate()", func(t *testing.T) {
		h := newKitHTTPTestHarness(t, "1.3")
		h.handle.DeferInference()
		if h.handle.Current() != nil {
			t.Fatal("expected nil tool after DeferInference")
		}
		lib := New(Options{
			ToolHandle:     h.handle,
			StateDirectory: h.stateDir,
			IdleUnloadTTL:  -1,
		})
		defer lib.Close()

		updater := NewKitUpdater(KitUpdaterOptions{
			ToolHandle:       h.handle,
			StateDirectory:   h.stateDir,
			Library:          lib,
			DisableAutoCheck: true,
			PrepareInference: func(context.Context, string, string) (*kitpolicy.Prepared, error) {
				return kitpolicy.Snapshot(), nil
			},
		})
		defer updater.Close()

		// Matches main.go's conditional startup: do NOT start KitUpdater while dormant.
		if h.handle.Current() != nil {
			updater.Start(t.Context())
		}
		if lib.EngineAutoUpdateEnabled() {
			t.Fatal("dormant Kit must not report EngineAutoUpdateEnabled")
		}

		// Activating the deferred Kit starts KitUpdater maintenance automatically.
		if err := h.handle.activate(t.Context(), false); err != nil {
			t.Fatalf("activate() failed: %v", err)
		}
		if h.handle.Current() == nil {
			t.Fatal("expected non-nil tool after activate()")
		}
		if !lib.EngineAutoUpdateEnabled() {
			t.Fatal("expected EngineAutoUpdateEnabled == true after deferred 1.3 Kit activates")
		}
	})
}

func TestEngineActivityKitHTTPFailClosed(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 10, 0, 0, time.UTC)
	intPtr := func(v int) *int { return &v }
	cooldown := 5 * time.Minute

	cases := []struct {
		name     string
		activity KitRuntimeActivity
		status   int
		wantIdle bool
	}{
		{
			name:     "checked idle zero counts and null last_request_at",
			activity: KitRuntimeActivity{ModelID: "qwen3", Checked: true, Idle: true, ActiveRequests: intPtr(0), BusySlots: intPtr(0), LastRequestAt: json.RawMessage("null")},
			wantIdle: true,
		},
		{
			name:     "checked idle outside 5m cooldown RFC3339",
			activity: KitRuntimeActivity{ModelID: "qwen3", Checked: true, Idle: true, ActiveRequests: intPtr(0), BusySlots: intPtr(0), LastRequestAt: json.RawMessage(`"2026-12-27T12:04:00Z"`)},
			wantIdle: true,
		},
		{
			name:     "within 5m cooldown fails closed",
			activity: KitRuntimeActivity{ModelID: "qwen3", Checked: true, Idle: true, ActiveRequests: intPtr(0), BusySlots: intPtr(0), LastRequestAt: json.RawMessage(`"2026-12-27T12:07:00Z"`)},
			wantIdle: false,
		},
		{
			name:     "checked false fails closed",
			activity: KitRuntimeActivity{ModelID: "qwen3", Checked: false, Idle: true, ActiveRequests: intPtr(0), BusySlots: intPtr(0)},
			wantIdle: false,
		},
		{
			name:     "idle false fails closed",
			activity: KitRuntimeActivity{ModelID: "qwen3", Checked: true, Idle: false, ActiveRequests: intPtr(0), BusySlots: intPtr(0)},
			wantIdle: false,
		},
		{
			name:     "active_requests non-zero fails closed",
			activity: KitRuntimeActivity{ModelID: "qwen3", Checked: true, Idle: true, ActiveRequests: intPtr(1), BusySlots: intPtr(0)},
			wantIdle: false,
		},
		{
			name:     "busy_slots non-zero fails closed",
			activity: KitRuntimeActivity{ModelID: "qwen3", Checked: true, Idle: true, ActiveRequests: intPtr(0), BusySlots: intPtr(1)},
			wantIdle: false,
		},
		{
			name:     "missing counts fails closed",
			activity: KitRuntimeActivity{ModelID: "qwen3", Checked: true, Idle: true},
			wantIdle: false,
		},
		{
			name:     "mismatched model_id fails closed",
			activity: KitRuntimeActivity{ModelID: "other", Checked: true, Idle: true, ActiveRequests: intPtr(0), BusySlots: intPtr(0)},
			wantIdle: false,
		},
		{
			name:     "omitted model_id fails closed",
			activity: KitRuntimeActivity{ModelID: "", Checked: true, Idle: true, ActiveRequests: intPtr(0), BusySlots: intPtr(0)},
			wantIdle: false,
		},
		{
			name:     "malformed last_request_at fails closed",
			activity: KitRuntimeActivity{ModelID: "qwen3", Checked: true, Idle: true, ActiveRequests: intPtr(0), BusySlots: intPtr(0), LastRequestAt: json.RawMessage(`"not-a-timestamp"`)},
			wantIdle: false,
		},
		{
			name:     "HTTP 404 fails closed",
			status:   http.StatusNotFound,
			wantIdle: false,
		},
		{
			name:     "HTTP 500 fails closed",
			status:   http.StatusInternalServerError,
			wantIdle: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newKitHTTPTestHarness(t, "1.3")
			h.activityStatus = tc.status
			if tc.status == 0 {
				h.activityResp["qwen3"] = tc.activity
			}
			lib := New(Options{
				ToolHandle:     h.handle,
				StateDirectory: h.stateDir,
				IdleUnloadTTL:  -1,
				Now:            func() time.Time { return now },
			})
			defer lib.Close()
			h.attach(lib)

			got := lib.engineActivityIdle(t.Context(), h.tool, h.handle.Generation(), "qwen3", cooldown)
			if got != tc.wantIdle {
				t.Fatalf("engineActivityIdle() = %v, want %v", got, tc.wantIdle)
			}
		})
	}
}

func TestEngineRejectionBackoffAndManualClear(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	lib := New(Options{
		ToolHandle:     h.handle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
		Now:            func() time.Time { return now },
	})
	defer lib.Close()

	target := engineTarget{modelID: "qwen3", version: "b5000"}
	if lib.engineUpgradeBlocked(target) {
		t.Fatal("fresh target must not be blocked")
	}

	// 1st transient failure -> 15m backoff.
	lib.recordEngineOutcome(target, engineTransientFailure)
	if !lib.engineUpgradeBlocked(target) {
		t.Fatal("expected blocked immediately after 1st transient failure")
	}
	now = now.Add(14 * time.Minute)
	if !lib.engineUpgradeBlocked(target) {
		t.Fatal("expected still blocked at 14m")
	}
	now = now.Add(2 * time.Minute)
	if lib.engineUpgradeBlocked(target) {
		t.Fatal("expected unblocked after 15m backoff")
	}

	// 2nd transient failure -> 1h backoff.
	lib.recordEngineOutcome(target, engineTransientFailure)
	now = now.Add(59 * time.Minute)
	if !lib.engineUpgradeBlocked(target) {
		t.Fatal("expected still blocked at 59m")
	}
	now = now.Add(2 * time.Minute)
	if lib.engineUpgradeBlocked(target) {
		t.Fatal("expected unblocked after 1h backoff")
	}

	// 3rd transient failure -> permanent suppression.
	lib.recordEngineOutcome(target, engineTransientFailure)
	now = now.Add(24 * time.Hour)
	if !lib.engineUpgradeBlocked(target) {
		t.Fatal("expected permanent suppression after 3 failures")
	}

	// A newer version starts with a clean budget.
	newer := engineTarget{modelID: "qwen3", version: "b5001"}
	if lib.engineUpgradeBlocked(newer) {
		t.Fatal("newer target version must not inherit old suppression")
	}

	// Manual success clears permanent suppression.
	lib.recordEngineOutcome(target, engineSucceeded)
	if lib.engineUpgradeBlocked(target) {
		t.Fatal("manual success must clear prior suppression")
	}
}

func TestSnapshotDeliveryNonBlockingUnderStalledPublish(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	h.setLoadedModelStatus("qwen3", "localmodels-lib-qwen3/qwen3", testKitInstanceOld, "b4000", "b5000", nil)

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var delivered atomic.Int32
	lib := New(Options{
		ToolHandle:     h.handle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
		Publish: func(wire.LocalModelsSnapshot) {
			if delivered.Add(1) == 1 {
				close(firstStarted)
				<-releaseFirst
			}
		},
	})
	h.attach(lib)

	// Queue 3 snapshots while the first publish is stalled.
	lib.publishMu.Lock()
	lib.queueSnapshotLocked(wire.LocalModelsSnapshot{Available: true, ObservedAt: "1"})
	lib.publishMu.Unlock()
	<-firstStarted

	lib.publishMu.Lock()
	lib.queueSnapshotLocked(wire.LocalModelsSnapshot{Available: true, ObservedAt: "2"})
	lib.queueSnapshotLocked(wire.LocalModelsSnapshot{Available: true, ObservedAt: "3"})
	lib.publishMu.Unlock()

	// Library.Close() must return promptly even while the stalled writer is blocked.
	closed := make(chan struct{})
	go func() {
		lib.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		close(releaseFirst)
		t.Fatal("Library.Close() blocked on stalled Publish writer")
	}
	close(releaseFirst)
}

func TestByokAndCloudPiNotBlockedDuringKitSwitchAndRestartingTransientAbsentWaits(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	const (
		modelID = "qwen3-4b"
		piModel = "localmodels-lib-qwen3/qwen3-4b"
	)
	h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", nil)
	lib := New(Options{
		ToolHandle:     h.handle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
	})
	defer lib.Close()
	h.attach(lib)
	lib.Refresh(t.Context())

	// 1. While a Kit swap fence is active (kitSwitchDone != nil), BYOK and
	// cloud Pi selectors MUST NOT be blocked by AcquireUse / IsLoadedHealthy /
	// EnsureLoaded (preventing 100% CPU spin in Daemon.ensureLocalModelUse and
	// false standby refusals on non-waking model_invoke).
	fence := make(chan struct{})
	lib.mu.Lock()
	lib.kitSwitchDone = fence
	lib.mu.Unlock()

	for _, sel := range []string{"localmodels-byok/gpt-4o", "openai/gpt-5", "anthropic/claude-sonnet-4-6"} {
		if rel := lib.AcquireUse(sel); rel == nil {
			t.Fatalf("AcquireUse(%q) returned nil during active kitSwitchDone", sel)
		} else {
			rel()
		}
		if !lib.IsLoadedHealthy(t.Context(), sel) {
			t.Fatalf("IsLoadedHealthy(%q) returned false during active kitSwitchDone", sel)
		}
		if err := lib.EnsureLoaded(t.Context(), sel); err != nil {
			t.Fatalf("EnsureLoaded(%q) returned error during active kitSwitchDone: %v", sel, err)
		}
	}

	// Local selector MUST block in EnsureLoaded while kitSwitchDone != nil.
	localWait := make(chan error, 1)
	go func() {
		localWait <- lib.EnsureLoaded(t.Context(), piModel)
	}()
	select {
	case err := <-localWait:
		t.Fatalf("EnsureLoaded(%q) returned prematurely during kitSwitchDone: %v", piModel, err)
	case <-time.After(40 * time.Millisecond):
	}
	lib.mu.Lock()
	lib.kitSwitchDone = nil
	lib.wakeChangedLocked()
	lib.mu.Unlock()
	close(fence)
	select {
	case err := <-localWait:
		if err != nil {
			t.Fatalf("EnsureLoaded(%q) after kitSwitchDone cleared failed: %v", piModel, err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("EnsureLoaded(%q) did not wake after kitSwitchDone cleared", piModel)
	}

	// 2. Secondary spin variant: a restarting local model transiently absent
	// from l.current (known && cached == nil) while still in l.engines.unpublished
	// MUST block in EnsureLoaded rather than returning nil while AcquireUse returns nil.
	lib.mu.Lock()
	lib.current = &wire.LocalModelsSnapshot{Available: true, Models: []wire.LocalModel{}}
	lib.engines.unpublished = map[string]unpublishedEngine{
		modelID: {piModel: piModel},
	}
	lib.mu.Unlock()

	if rel := lib.AcquireUse(piModel); rel != nil {
		rel()
		t.Fatal("AcquireUse must return nil while model is in l.engines.unpublished")
	}
	absentWait := make(chan error, 1)
	go func() {
		absentWait <- lib.EnsureLoaded(t.Context(), piModel)
	}()
	select {
	case err := <-absentWait:
		t.Fatalf("EnsureLoaded returned prematurely while unpublished model was transiently absent from l.current: %v", err)
	case <-time.After(40 * time.Millisecond):
	}
	lib.mu.Lock()
	delete(lib.engines.unpublished, modelID)
	lib.wakeChangedLocked()
	lib.mu.Unlock()
	select {
	case err := <-absentWait:
		if err != nil {
			t.Fatalf("EnsureLoaded after unpublished cleared failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("EnsureLoaded did not wake after unpublished cleared")
	}
}

func TestForgetSelfHostedRefreshesEngineAutoUpdatePolicy(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	h.setLoadedModelStatus("qwen3-4b", "localmodels-lib-qwen3/qwen3-4b", testKitInstanceOld, "b4000", "b5000", nil)
	remoteSelector := remoteKitPrefix + strings.Repeat("d", 24) + "/qwen-remote"
	writeModelSourceJSON(t, h.stateDir, map[string]any{
		"schema":        modelSourceSchema,
		"mode":          "local",
		"runtime":       "pi",
		"runtime_model": remoteSelector,
	})

	lib := New(Options{
		ToolHandle:     h.handle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
	})
	defer lib.Close()
	h.attach(lib)
	lib.setEngineMaintenanceRunning(true)

	// While remote HTTPS Kit is active, EngineAutoUpdateEnabled is omitted (nil).
	snap := lib.Refresh(t.Context())
	if snap.EngineAutoUpdateEnabled != nil {
		t.Fatalf("expected nil EngineAutoUpdateEnabled while remote Kit active, got %v", *snap.EngineAutoUpdateEnabled)
	}

	ms := NewModelSource(ModelSourceOptions{
		StateDirectory: h.stateDir,
		ToolHandle:     h.handle,
		Library:        lib,
	})
	if _, err := ms.Apply(t.Context(), ModelSourceApply{Mode: "byok", ForgetSelfHosted: true}); err != nil {
		t.Fatalf("Apply(ForgetSelfHosted) failed: %v", err)
	}
	lib.waitForSnapshotDelivery(t.Context())

	// Immediately after forgetting the remote Kit, cached snapshot must reflect true.
	after := lib.Snapshot()
	if after == nil || after.EngineAutoUpdateEnabled == nil || !*after.EngineAutoUpdateEnabled {
		t.Fatalf("expected EngineAutoUpdateEnabled == true after ForgetSelfHosted, got %+v", after)
	}
}

func TestKitUpdaterManualApplyRequestsEngineStaging(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	lib := New(Options{
		ToolHandle:     h.handle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
	})
	defer lib.Close()

	updater := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:       h.handle,
		ToolsRoot:        t.TempDir(),
		StateDirectory:   h.stateDir,
		Library:          lib,
		DisableAutoCheck: true,
	})
	defer updater.Close()

	// Drain any initial signal.
	select {
	case <-updater.stageRequested:
	default:
	}

	// Even when Apply finishes early (e.g. check failure / up-to-date), its
	// defer triggers requestEngineStaging after releasing opDone so manual
	// applies do not wait 5 minutes for stageTicker.
	_, _ = updater.Apply(t.Context(), KitApplyOptions{FeedURL: "http://127.0.0.1:1/unreachable"})

	select {
	case <-updater.stageRequested:
	case <-time.After(time.Second):
		t.Fatal("expected manual KitUpdater.Apply to request engine staging")
	}
}

func TestDormantStartupActivatedViaToolHandleStartsEngineMaintenance(t *testing.T) {
	h := newKitHTTPTestHarness(t, "1.3")
	const (
		modelID = "qwen3-4b"
		piModel = "localmodels-lib-qwen3/qwen3-4b"
	)
	stagedFalse := false
	h.setLoadedModelStatus(modelID, piModel, testKitInstanceOld, "b4000", "b5000", &stagedFalse)
	var stageCalls atomic.Int32
	h.onAction = func(req map[string]any, _ string, _ <-chan struct{}) ([]json.RawMessage, int) {
		if req["stage_only"] == true {
			stageCalls.Add(1)
			return []json.RawMessage{
				json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"stage_done","ok":true}`),
				json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true}`),
			}, 0
		}
		return []json.RawMessage{json.RawMessage(`{"schema":"localmodels.library-upgrade-event/v1","event":"result","ok":true}`)}, 0
	}

	// Simulate dormant startup: ToolHandle starts with nil (never called updater.Start),
	// then an out-of-band Kit swap (like ApplyUnified / Apply) populates h.Current()
	// before ToolHandle.activate runs.
	dormantHandle := NewToolHandle(nil)
	lib := New(Options{
		ToolHandle:     dormantHandle,
		StateDirectory: h.stateDir,
		IdleUnloadTTL:  -1,
	})
	defer lib.Close()

	updater := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:       dormantHandle,
		ToolsRoot:        t.TempDir(),
		StateDirectory:   h.stateDir,
		Library:          lib,
		DisableAutoCheck: true,
	})
	defer updater.Close()

	// Before activation, engine maintenance has not started.
	if lib.EngineAutoUpdateEnabled() {
		t.Fatal("dormant Kit must not report EngineAutoUpdateEnabled before activation")
	}

	// Simulate ApplyUnified activating the 1.3 Kit on the dormant handle.
	dormantHandle.SwapWithOrigin(h.tool, KitOriginActive)
	h.attach(lib)
	lib.Refresh(t.Context())
	// ToolHandle.activate sees h.Current() != nil and MUST start updater maintenance
	// and trigger staging cleanly after releaseOp().
	if err := dormantHandle.activate(t.Context(), false); err != nil {
		t.Fatalf("activate failed: %v", err)
	}

	waitFor(t, "engine maintenance started and staged after dormant activation", func() bool {
		return lib.EngineAutoUpdateEnabled() && stageCalls.Load() >= 1
	})
	snap := lib.Refresh(t.Context())
	if snap.EngineAutoUpdateEnabled == nil || !*snap.EngineAutoUpdateEnabled {
		t.Fatalf("expected EngineAutoUpdateEnabled == true after dormant activation, got %v", snap.EngineAutoUpdateEnabled)
	}
}
