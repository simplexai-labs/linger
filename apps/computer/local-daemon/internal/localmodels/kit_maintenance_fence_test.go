package localmodels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func seedDiskModelRecord(t *testing.T, stateDir, modelID, piModel string) {
	t.Helper()
	modelsDir := filepath.Join(stateDir, "library", "models")
	if err := os.MkdirAll(modelsDir, 0o700); err != nil {
		t.Fatalf("mkdir models dir: %v", err)
	}
	payload := map[string]any{
		"id":       modelID,
		"pi_model": piModel,
		"state":    "loaded",
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal disk model: %v", err)
	}
	if err := os.WriteFile(filepath.Join(modelsDir, modelID+".json"), raw, 0o600); err != nil {
		t.Fatalf("write disk model: %v", err)
	}
}

func TestKitUpdaterActivationFencesActEnsureLoadedAndAcquireUse(t *testing.T) {
	t.Parallel()
	env := setupKitUpdaterTestEnv(t, "0.1.0.dev111")
	syncDir := t.TempDir()
	migrateMarker := filepath.Join(syncDir, "migrate-started")
	migrateResume := filepath.Join(syncDir, "migrate-resume")

	const (
		modelID = "qwen-fence"
		piModel = "localmodels-lib-qwen-fence/qwen-fence"
	)
	populatedStatus := fmt.Sprintf(
		`{"schema":"localmodels.library-status/v1","tool_version":"0.1.0.dev120","observed_at":"2026-12-12T00:00:00Z","host":{"platform":"linux","arch":"x86_64","os_label":"Linux","engine_label":"llama.cpp","ram_total_bytes":17179869184,"disk_free_bytes":10737418240,"gpus":[]},"pools":[{"id":"system","total_bytes":17179869184,"used_bytes":0,"holders":[]}],"models":[{"id":%q,"name":"Qwen Fence","quant":"Q4_K_M","fit":"system","pool":"system","state":"loaded","pi_model":%q,"endpoint":{"base_url":"http://127.0.0.1:18080/v1","model":%q},"pi_spec":{"provider":"localmodels-lib-qwen-fence","model":%q,"pi_model":%q,"name":"Qwen Fence","api":"openai-completions","base_url":"http://127.0.0.1:18080/v1","context_tokens":32768},"availability":{"downloadable":true}}]}`,
		modelID, piModel, modelID, modelID, piModel,
	)

	v2Arch := buildRunnableKitArchive(t, "0.1.0.dev120", strings.Repeat("2", 40), fakeKitPythonConfig{
		StatusJSON:      populatedStatus,
		MigrateLogFile:  migrateMarker,
		MigrateWaitFile: migrateResume,
	})
	rawV2, sigV2 := signKitManifestForArchive(t, env.signer, KitChannelNext, 120, v2Arch, nil, nil)

	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cli/localmodels/channels/next/manifest.json":
			_, _ = w.Write(rawV2)
		case "/cli/localmodels/channels/next/manifest.json.sig":
			_, _ = w.Write([]byte(sigV2))
		case "/cli/localmodels/0.1.0.dev120/" + CurrentKitTarget() + ".tgz":
			_, _ = w.Write(v2Arch.archiveBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	lib := New(Options{
		ToolHandle:   env.handle,
		JobDirectory: t.TempDir(),
		Publish:      func(wire.LocalModelsSnapshot) {},
	})
	defer lib.Close()
	lib.healthCheck = func(context.Context, string) bool { return true }
	lib.mu.Lock()
	lib.current = &wire.LocalModelsSnapshot{
		Available: true,
		Models: []wire.LocalModel{
			{
				ID:      modelID,
				PiModel: piModel,
				State:   "loaded",
			},
		},
	}
	lib.mu.Unlock()

	updater := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:         env.handle,
		BundledTool:        env.bundled,
		ToolsRoot:          env.toolsRoot,
		StateDirectory:     env.stateDir,
		BaseDirectory:      env.baseDir,
		LingerVersion:      "0.2.5",
		DaemonVersion:      "0.2.5",
		UpdateChannel:      KitChannelNext,
		Library:            lib,
		PublicKeys:         env.signer.publicKeys(),
		HTTPClient:         newRoutedTLSClient(ts),
		DisableNpmFallback: true,
		DisableAutoCheck:   true,
	})
	defer updater.Close()

	type applyRes struct {
		status KitUpdateStatus
		err    error
	}
	applyDone := make(chan applyRes, 1)
	go func() {
		st, err := updater.Apply(context.Background(), KitApplyOptions{})
		applyDone <- applyRes{status: st, err: err}
	}()

	// Wait until commitActivationLocked is actively executing kit migrate.
	waitDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(waitDeadline) {
		if _, err := os.Stat(migrateMarker); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(migrateMarker); err != nil {
		t.Fatalf("kit migrate did not start: %v", err)
	}

	// 1. Act() must be refused while the kit swap maintenance fence is active.
	for _, action := range []Action{
		{Name: ActionRefresh},
		{Name: ActionLoad, Model: modelID},
		{Name: ActionUnload, Model: modelID},
	} {
		refusal, answered := lib.Act(context.Background(), action, time.Now().Add(time.Second))
		if !answered || refusal == nil {
			t.Fatalf("Act(%s) slipped through during commitActivationLocked: refusal=%+v answered=%v", action.Name, refusal, answered)
		}
	}

	// 2. AcquireUse() must not increment activeLeases while fenced.
	releaseNamed := lib.AcquireUse(piModel)
	releaseAny := lib.AcquireUse("")
	if got := lib.ActiveInferenceLeaseCount(); got != 0 {
		releaseNamed()
		releaseAny()
		t.Fatalf("AcquireUse slipped through during commitActivationLocked: ActiveInferenceLeaseCount=%d, want 0", got)
	}
	releaseNamed()
	releaseAny()

	// 3. EnsureLoaded() with a short timeout must block on the fence and time out
	// rather than reading cached/unproven state mid-swap.
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer shortCancel()
	if err := lib.EnsureLoaded(shortCtx, piModel); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("EnsureLoaded(shortCtx) during commitActivationLocked = %v, want context.DeadlineExceeded", err)
	}

	// 4. An EnsureLoaded() caller that waits through the swap must stay blocked
	// until commitActivationLocked releases the fence, then resume cleanly.
	ensureDone := make(chan error, 1)
	go func() {
		ensureDone <- lib.EnsureLoaded(context.Background(), piModel)
	}()
	select {
	case err := <-ensureDone:
		t.Fatalf("EnsureLoaded returned before kit swap released fence: %v", err)
	case <-time.After(60 * time.Millisecond):
	}

	// Unblock kit migrate and verify Apply completes cleanly.
	if err := os.WriteFile(migrateResume, []byte("go"), 0o600); err != nil {
		t.Fatalf("write migrate resume: %v", err)
	}
	res := <-applyDone
	if res.err != nil {
		t.Fatalf("Apply failed after releasing migrate: %v (status=%+v)", res.err, res.status)
	}

	select {
	case err := <-ensureDone:
		if err != nil {
			t.Fatalf("EnsureLoaded after kit swap failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("EnsureLoaded did not unblock after kit swap completed")
	}

	// 5. After activation releases the fence, AcquireUse works normally again.
	lib.mu.Lock()
	lib.current = &wire.LocalModelsSnapshot{
		Available: true,
		Models:    []wire.LocalModel{{ID: modelID, PiModel: piModel, State: "loaded"}},
	}
	lib.mu.Unlock()
	releaseAfter := lib.AcquireUse(piModel)
	if got := lib.ActiveInferenceLeaseCount(); got != 1 {
		releaseAfter()
		t.Fatalf("ActiveInferenceLeaseCount after swap = %d, want 1", got)
	}
	releaseAfter()
}

func TestAcquireUseGuardsClosedStoppingAndUnloading(t *testing.T) {
	t.Parallel()
	const (
		modelID = "qwen-guard"
		piModel = "localmodels-lib-qwen-guard/qwen-guard"
	)

	newTestLib := func(t *testing.T, warmCache bool) (*Library, string) {
		t.Helper()
		stateDir := t.TempDir()
		seedDiskModelRecord(t, stateDir, modelID, piModel)
		tool := &Tool{
			Python:          "/usr/bin/python3",
			ModuleDirectory: t.TempDir(),
			StateDirectory:  stateDir,
		}
		lib := New(Options{
			Tool:         tool,
			JobDirectory: t.TempDir(),
			Publish:      func(wire.LocalModelsSnapshot) {},
		})
		if warmCache {
			lib.mu.Lock()
			lib.current = &wire.LocalModelsSnapshot{
				Available: true,
				Models:    []wire.LocalModel{{ID: modelID, PiModel: piModel, State: "loaded"}},
			}
			lib.mu.Unlock()
		}
		return lib, stateDir
	}

	for _, warmCache := range []bool{true, false} {
		mode := "cold_disk"
		if warmCache {
			mode = "warm_cache"
		}
		t.Run(mode+"/closed", func(t *testing.T) {
			t.Parallel()
			lib, _ := newTestLib(t, warmCache)
			lib.Close()
			release := lib.AcquireUse(piModel)
			defer release()
			if got := lib.ActiveInferenceLeaseCount(); got != 0 {
				t.Fatalf("AcquireUse on closed Library acquired %d lease(s), want 0", got)
			}
		})
		t.Run(mode+"/stopping", func(t *testing.T) {
			t.Parallel()
			lib, _ := newTestLib(t, warmCache)
			defer lib.Close()
			endStop := lib.beginStopAll()
			defer endStop()
			release := lib.AcquireUse(piModel)
			defer release()
			if got := lib.ActiveInferenceLeaseCount(); got != 0 {
				t.Fatalf("AcquireUse during StopAll acquired %d lease(s), want 0", got)
			}
		})
		t.Run(mode+"/unloading", func(t *testing.T) {
			t.Parallel()
			lib, _ := newTestLib(t, warmCache)
			defer lib.Close()
			lib.mu.Lock()
			lib.unloading[modelID] = struct{}{}
			lib.mu.Unlock()
			release := lib.AcquireUse(piModel)
			defer release()
			if got := lib.ActiveInferenceLeaseCount(); got != 0 {
				t.Fatalf("AcquireUse on unloading model acquired %d lease(s), want 0", got)
			}
		})
		t.Run(mode+"/maintenance", func(t *testing.T) {
			t.Parallel()
			lib, _ := newTestLib(t, warmCache)
			defer lib.Close()
			leave := lib.enterMaintenanceFence()
			defer leave()
			release := lib.AcquireUse(piModel)
			defer release()
			if got := lib.ActiveInferenceLeaseCount(); got != 0 {
				t.Fatalf("AcquireUse during maintenance fence acquired %d lease(s), want 0", got)
			}
		})
	}
}

func TestAcquireUseColdDiskRelockRaceGuards(t *testing.T) {
	t.Parallel()
	const (
		modelID = "qwen-relock"
		piModel = "localmodels-lib-qwen-relock/qwen-relock"
	)

	cases := []struct {
		name   string
		mutate func(lib *Library) func()
	}{
		{
			name: "closed_during_disk_lookup",
			mutate: func(lib *Library) func() {
				lib.Close()
				return func() {}
			},
		},
		{
			name: "stopping_during_disk_lookup",
			mutate: func(lib *Library) func() {
				return lib.beginStopAll()
			},
		},
		{
			name: "maintenance_during_disk_lookup",
			mutate: func(lib *Library) func() {
				return lib.enterMaintenanceFence()
			},
		},
		{
			name: "unloading_during_disk_lookup",
			mutate: func(lib *Library) func() {
				lib.mu.Lock()
				lib.unloading[modelID] = struct{}{}
				lib.mu.Unlock()
				return func() {}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stateDir := t.TempDir()
			seedDiskModelRecord(t, stateDir, modelID, piModel)
			tool := &Tool{
				Python:          "/usr/bin/python3",
				ModuleDirectory: t.TempDir(),
				StateDirectory:  stateDir,
			}
			lib := New(Options{
				Tool:         tool,
				JobDirectory: t.TempDir(),
				Publish:      func(wire.LocalModelsSnapshot) {},
			})
			defer lib.Close()

			var cleanup func()
			hookRan := false
			lib.testBeforeAcquireDiskRelock = func() {
				hookRan = true
				cleanup = tc.mutate(lib)
			}
			release := lib.AcquireUse(piModel)
			if cleanup != nil {
				defer cleanup()
			}
			defer release()

			if !hookRan {
				t.Fatal("expected cold disk lookup hook to execute")
			}
			if got := lib.ActiveInferenceLeaseCount(); got != 0 {
				t.Fatalf("AcquireUse acquired %d phantom lease(s) after %s, want 0", got, tc.name)
			}
		})
	}
}

func TestEnsureLoadedWakesImmediatelyWhenStopAllInterruptsMaintenance(t *testing.T) {
	t.Parallel()
	const (
		modelID = "qwen-stop-wake"
		piModel = "localmodels-lib-qwen-stop-wake/qwen-stop-wake"
	)
	env := setupKitUpdaterTestEnv(t, "0.1.0.dev111")
	lib := New(Options{
		ToolHandle:   env.handle,
		JobDirectory: t.TempDir(),
		Publish:      func(wire.LocalModelsSnapshot) {},
	})
	defer lib.Close()

	leaveFence := lib.enterMaintenanceFence()
	defer leaveFence()

	done := make(chan error, 1)
	go func() {
		done <- lib.EnsureLoaded(context.Background(), piModel)
	}()

	select {
	case err := <-done:
		t.Fatalf("EnsureLoaded returned before maintenance ended: %v", err)
	case <-time.After(40 * time.Millisecond):
	}

	endStop := lib.beginStopAll()
	defer endStop()

	select {
	case err := <-done:
		if !errors.Is(err, errLibraryStopping) {
			t.Fatalf("EnsureLoaded error = %v, want errLibraryStopping", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("EnsureLoaded did not wake when StopAll interrupted maintenance fence")
	}
}

func TestKitUpdaterLiveVerifyFailureRollbackHoldsMaintenanceFence(t *testing.T) {
	t.Parallel()
	env := setupKitUpdaterTestEnv(t, "0.1.0.dev111")
	syncDir := t.TempDir()
	liveMarker := filepath.Join(syncDir, "live-started")
	liveResume := filepath.Join(syncDir, "live-resume")

	const (
		modelID = "qwen-rollback"
		piModel = "localmodels-lib-qwen-rollback/qwen-rollback"
	)

	v2Arch := buildRunnableKitArchive(t, "0.1.0.dev120", strings.Repeat("2", 40), fakeKitPythonConfig{
		LiveStateDir:         env.stateDir,
		LiveStatusMarkerFile: liveMarker,
		LiveStatusWaitFile:   liveResume,
		LiveStatusExit:       1,
		LiveStatusJSON:       `{"error":"boom"}`,
	})
	rawV2, sigV2 := signKitManifestForArchive(t, env.signer, KitChannelNext, 120, v2Arch, nil, nil)

	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cli/localmodels/channels/next/manifest.json":
			_, _ = w.Write(rawV2)
		case "/cli/localmodels/channels/next/manifest.json.sig":
			_, _ = w.Write([]byte(sigV2))
		case "/cli/localmodels/0.1.0.dev120/" + CurrentKitTarget() + ".tgz":
			_, _ = w.Write(v2Arch.archiveBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	lib := New(Options{
		ToolHandle:   env.handle,
		JobDirectory: t.TempDir(),
		Publish:      func(wire.LocalModelsSnapshot) {},
	})
	defer lib.Close()
	lib.mu.Lock()
	lib.current = &wire.LocalModelsSnapshot{
		Available: true,
		Models:    []wire.LocalModel{{ID: modelID, PiModel: piModel, State: "loaded"}},
	}
	lib.mu.Unlock()

	updater := NewKitUpdater(KitUpdaterOptions{
		ToolHandle:         env.handle,
		BundledTool:        env.bundled,
		ToolsRoot:          env.toolsRoot,
		StateDirectory:     env.stateDir,
		BaseDirectory:      env.baseDir,
		LingerVersion:      "0.2.5",
		DaemonVersion:      "0.2.5",
		UpdateChannel:      KitChannelNext,
		Library:            lib,
		PublicKeys:         env.signer.publicKeys(),
		HTTPClient:         newRoutedTLSClient(ts),
		DisableNpmFallback: true,
		DisableAutoCheck:   true,
	})
	defer updater.Close()

	applyDone := make(chan KitUpdateStatus, 1)
	go func() {
		st, _ := updater.Apply(context.Background(), KitApplyOptions{})
		applyDone <- st
	}()

	waitDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(waitDeadline) {
		if _, err := os.Stat(liveMarker); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(liveMarker); err != nil {
		t.Fatalf("live_verify did not start: %v", err)
	}

	// During live_verify, Act and AcquireUse must be fenced.
	refusal, answered := lib.Act(context.Background(), Action{Name: ActionRefresh}, time.Now().Add(time.Second))
	if !answered || refusal == nil {
		t.Fatalf("Act slipped through during live_verify: refusal=%+v answered=%v", refusal, answered)
	}
	release := lib.AcquireUse(piModel)
	if got := lib.ActiveInferenceLeaseCount(); got != 0 {
		release()
		t.Fatalf("AcquireUse slipped through during live_verify: leases=%d", got)
	}
	release()

	// Release live_verify so it fails and triggers rollbackActivation.
	if err := os.WriteFile(liveResume, []byte("fail"), 0o600); err != nil {
		t.Fatalf("write live resume: %v", err)
	}
	status := <-applyDone
	if status.State != KitUpdateStateRolledBack {
		t.Fatalf("expected rolled_back state, got %+v", status)
	}
	if env.handle.Current().Python != env.bundled.Python {
		t.Fatalf("expected rollback to bundled kit %q, got %q", env.bundled.Python, env.handle.Current().Python)
	}

	// After rollback completes, the fence is released and Act/AcquireUse work again.
	refusalAfter, answeredAfter := lib.Act(context.Background(), Action{Name: ActionRefresh}, time.Now().Add(5*time.Second))
	if !answeredAfter || refusalAfter != nil {
		t.Fatalf("Act after rollback failed: refusal=%+v answered=%v", refusalAfter, answeredAfter)
	}
}
