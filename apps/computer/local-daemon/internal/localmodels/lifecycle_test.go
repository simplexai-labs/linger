package localmodels

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func TestLoadTimingDaemonMeasuredAndEnsureLoaded(t *testing.T) {
	fake := newFakeTool(t)
	fake.write("status.json", status(model(testModel, "idle")))
	loadedAfter, _ := json.Marshal(status(model(testModel, "loaded")))
	fake.script("load", fakeScript{
		Lines: []fakeLine{
			{Line: progressLine(testModel, "load", 0, 100), DelayMS: 15},
			{Line: progressLine(testModel, "warm", 50, 100), DelayMS: 20},
			{Line: resultLine(testModel), DelayMS: 15},
		},
		StatusAfter: loadedAfter,
	})
	record := &recorder{}
	library := New(Options{
		Tool:             &fake.tool,
		Environment:      map[string]string{"LOCALMODELS_FAKE_TOOL": "1", "PATH": os.Getenv("PATH")},
		JobDirectory:     filepath.Join(t.TempDir(), "jobs"),
		Publish:          record.publish,
		RuntimeChanged:   record.runtimeChanged,
		ProgressInterval: 10 * time.Millisecond,
	})
	library.healthCheck = func(context.Context, string) bool { return true }
	t.Cleanup(library.Close)

	library.Refresh(context.Background())

	// Chat-triggered EnsureLoaded delegates to ActionLoad and must populate Daemon timings.
	if err := library.EnsureLoaded(context.Background(), testPiModel); err != nil {
		t.Fatalf("EnsureLoaded error = %v", err)
	}
	snap := library.Snapshot()
	if snap == nil {
		t.Fatal("Snapshot() = nil")
	}
	row := modelState(*snap, testModel)
	if row == nil || row.State != "loaded" {
		t.Fatalf("loaded row = %+v", row)
	}
	if row.LoadedAt == "" {
		t.Fatalf("expected loaded_at to be populated, got empty")
	}
	if row.UptimeS == nil {
		t.Fatalf("expected uptime_s to be populated")
	}
	if row.LoadDurationMs == nil || *row.LoadDurationMs == 0 {
		t.Fatalf("load_duration_ms = %v, want > 0", row.LoadDurationMs)
	}
	if row.ColdLoad == nil || !*row.ColdLoad {
		t.Fatalf("cold_load = %v, want true", row.ColdLoad)
	}
	if row.LoadBreakdownMs == nil {
		t.Fatalf("expected load_breakdown_ms to be populated")
	}
	if row.LoadBreakdownMs.PrepareMs == nil || row.LoadBreakdownMs.EngineLoadMs == nil || row.LoadBreakdownMs.WarmMs == nil || row.LoadBreakdownMs.RegisterMs == nil {
		t.Fatalf("load_breakdown_ms = %+v, want prepare_ms, engine_load_ms, warm_ms, and register_ms", row.LoadBreakdownMs)
	}
	if row.ActiveLeases == nil || *row.ActiveLeases != 0 {
		t.Fatalf("active_leases = %v, want 0", row.ActiveLeases)
	}
	if row.LastUsedAt == "" {
		t.Fatalf("expected last_used_at to be populated after load")
	}
}

func TestSnapshotAdvancesUptimeAndLastUsedAtConsistently(t *testing.T) {
	fake := newFakeTool(t)
	fake.write("status.json", status(model(testModel, "idle")))
	loadedAfter, _ := json.Marshal(status(model(testModel, "loaded")))
	fake.script("load", fakeScript{
		Lines: []fakeLine{
			{Line: progressLine(testModel, "load", 0, 100)},
			{Line: resultLine(testModel)},
		},
		StatusAfter: loadedAfter,
	})
	record := &recorder{}
	start := time.Now().UTC().Truncate(time.Second)
	clock := newTestClock(start)
	library := newIdleTestLibrary(t, fake, record, clock, 15*time.Minute, time.Hour)
	library.healthCheck = func(context.Context, string) bool { return true }

	library.Refresh(context.Background())
	if err := library.EnsureLoaded(context.Background(), testPiModel); err != nil {
		t.Fatalf("EnsureLoaded error = %v", err)
	}

	snap0 := modelState(*library.Snapshot(), testModel)
	if snap0 == nil || snap0.UptimeS == nil || *snap0.UptimeS != 0 {
		t.Fatalf("initial snapshot uptime_s = %+v, want 0", snap0)
	}
	if snap0.LastUsedAt != start.Format(time.RFC3339Nano) {
		t.Fatalf("initial last_used_at = %q, want %q", snap0.LastUsedAt, start.Format(time.RFC3339Nano))
	}

	// Advance 90s while idle: UptimeS must advance to 90 (not stay frozen at 0)
	// and IdleRemainingSeconds must drop to 810.
	clock.Advance(90 * time.Second)
	snap1 := modelState(*library.Snapshot(), testModel)
	if snap1.UptimeS == nil || *snap1.UptimeS != 90 {
		t.Fatalf("after 90s uptime_s = %v, want 90", snap1.UptimeS)
	}
	if snap1.IdleRemainingSeconds == nil || *snap1.IdleRemainingSeconds != 810 {
		t.Fatalf("after 90s idle_remaining_seconds = %v, want 810", snap1.IdleRemainingSeconds)
	}

	// Acquire a lease, advance 30s, release it: LastUsedAt must advance to T+120s
	// and IdleRemainingSeconds must reset to 900 while UptimeS reaches 120.
	release := library.AcquireUse(testPiModel)
	clock.Advance(30 * time.Second)
	release()
	wantUsedAt := start.Add(120 * time.Second).Format(time.RFC3339Nano)
	snap2 := modelState(*library.Snapshot(), testModel)
	if snap2.UptimeS == nil || *snap2.UptimeS != 120 {
		t.Fatalf("after release uptime_s = %v, want 120", snap2.UptimeS)
	}
	if snap2.LastUsedAt != wantUsedAt {
		t.Fatalf("after release last_used_at = %q, want %q", snap2.LastUsedAt, wantUsedAt)
	}
	if snap2.IdleRemainingSeconds == nil || *snap2.IdleRemainingSeconds != 900 {
		t.Fatalf("after release idle_remaining_seconds = %v, want 900", snap2.IdleRemainingSeconds)
	}

	// Upstream snapshot with an older last_used_at and upstream concurrency_probe
	// on an unprobed concurrency=1 model must preserve concurrency_probe and keep
	// the newer Daemon activity last_used_at.
	olderUsed := start.Add(10 * time.Second).Format(time.RFC3339Nano)
	upstreamRow := model(testModel, "loaded")
	upstreamRow["concurrency"] = 1
	upstreamRow["last_used_at"] = olderUsed
	upstreamRow["concurrency_probe"] = map[string]any{
		"configured_concurrency": 1,
		"detected_concurrency":   1,
		"probed_at":              olderUsed,
		"baseline_ms":            125,
	}
	fake.write("status.json", status(upstreamRow))
	library.Refresh(context.Background())

	snap3 := modelState(*library.Snapshot(), testModel)
	if snap3.LastUsedAt != wantUsedAt {
		t.Fatalf("with older upstream last_used_at, got %q, want newer %q", snap3.LastUsedAt, wantUsedAt)
	}
	if snap3.ConcurrencyProbe == nil || snap3.ConcurrencyProbe.BaselineMs == nil || *snap3.ConcurrencyProbe.BaselineMs != 125 {
		t.Fatalf("upstream concurrency_probe on unprobed model = %+v, want preserved baseline_ms=125", snap3.ConcurrencyProbe)
	}
}

func TestSyncLifecycleDoesNotSuppressRegisterMsBeforePiSync(t *testing.T) {
	library := &Library{
		loadTimings: map[string]*modelLoadTiming{
			testModel: {
				loadedAt:       time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC),
				daemonMeasured: true,
			},
		},
		lastUnloadReasons: map[string]string{},
		probes:            map[string]*activeProbe{},
	}
	snap := wire.LocalModelsSnapshot{
		Available: true,
		Models: []wire.LocalModel{
			{ID: testModel, State: "loaded"},
		},
	}

	// phaseStarted calls syncLifecycleLocked with hasPiSync=false; must not latch registerSynced.
	library.syncLifecycleLocked(snap, 0, false)
	if library.loadTimings[testModel].registerSynced {
		t.Fatal("registerSynced latched true when hasPiSync=false")
	}

	// Subsequent Refresh with hasPiSync=true must record register_ms.
	library.syncLifecycleLocked(snap, 42, true)
	timing := library.loadTimings[testModel]
	if !timing.registerSynced || timing.loadBreakdown == nil || timing.loadBreakdown.RegisterMs == nil || *timing.loadBreakdown.RegisterMs != 42 {
		t.Fatalf("after hasPiSync=true timing = %+v, want register_ms=42", timing)
	}
}

func TestLoadTimingPreservesUpstreamAndAugmentsConcurrencyProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[{"id":"qwen3-4b"}]}`))
		case "/v1/chat/completions":
			time.Sleep(15 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	fake := newFakeTool(t)
	loadedRow := model(testModel, "loaded")
	loadedRow["endpoint"] = map[string]any{"base_url": srv.URL + "/v1"}
	loadedRow["concurrency"] = 4
	loadedRow["loaded_at"] = "2026-11-25T09:50:00Z"
	loadedRow["uptime_s"] = 600
	loadedRow["load_duration_ms"] = 4321
	loadedRow["cold_load"] = false
	loadedRow["load_breakdown_ms"] = map[string]any{
		"prepare_ms":      100,
		"engine_load_ms":  3000,
		"touch_verify_ms": 200,
		"warm_ms":         900,
		"register_ms":     121,
	}
	fake.write("status.json", status(loadedRow))

	record := &recorder{}
	library := New(Options{
		Tool:                &fake.tool,
		Environment:         map[string]string{"LOCALMODELS_FAKE_TOOL": "1", "PATH": os.Getenv("PATH")},
		JobDirectory:        filepath.Join(t.TempDir(), "jobs"),
		ProbeCacheDirectory: t.TempDir(),
		Publish:             record.publish,
		RuntimeChanged:      record.runtimeChanged,
		ProgressInterval:    10 * time.Millisecond,
	})
	library.prober.cfg.promptWords = 32
	library.prober.cfg.readinessTimeout = 2 * time.Second
	library.prober.cfg.baselineTimeout = 5 * time.Second
	t.Cleanup(library.Close)

	library.Refresh(context.Background())

	// Wait for post-load concurrency probe to finish and republish loaded state.
	waitFor(t, "concurrency probe complete", func() bool {
		row := modelState(record.last(), testModel)
		return row != nil && row.State == "loaded" && row.ConcurrencyProbe != nil
	})
	row := modelState(record.last(), testModel)
	if row.LoadedAt != "2026-11-25T09:50:00Z" {
		t.Fatalf("loaded_at = %q, want upstream timestamp preserved", row.LoadedAt)
	}
	if row.UptimeS == nil || *row.UptimeS != 600 {
		t.Fatalf("uptime_s = %v, want upstream 600 preserved", row.UptimeS)
	}
	if row.LoadDurationMs == nil || *row.LoadDurationMs != 4321 {
		t.Fatalf("load_duration_ms = %v, want upstream 4321 preserved", row.LoadDurationMs)
	}
	if row.ColdLoad == nil || *row.ColdLoad {
		t.Fatalf("cold_load = %v, want upstream false preserved", row.ColdLoad)
	}
	if row.LoadBreakdownMs == nil || row.LoadBreakdownMs.EngineLoadMs == nil || *row.LoadBreakdownMs.EngineLoadMs != 3000 {
		t.Fatalf("load_breakdown_ms = %+v, want upstream engine_load_ms=3000 preserved", row.LoadBreakdownMs)
	}
	if row.LoadBreakdownMs.ConcurrencyProbeMs == nil || *row.LoadBreakdownMs.ConcurrencyProbeMs == 0 {
		t.Fatalf("load_breakdown_ms.concurrency_probe_ms = %v, want > 0", row.LoadBreakdownMs.ConcurrencyProbeMs)
	}
	if row.ConcurrencyProbe == nil {
		t.Fatal("expected concurrency_probe metadata")
	}
	if row.ConcurrencyProbe.ConfiguredConcurrency == nil || *row.ConcurrencyProbe.ConfiguredConcurrency != 4 {
		t.Fatalf("configured_concurrency = %v, want 4", row.ConcurrencyProbe.ConfiguredConcurrency)
	}
	if row.ConcurrencyProbe.DetectedConcurrency == nil || *row.ConcurrencyProbe.DetectedConcurrency < 1 {
		t.Fatalf("detected_concurrency = %v, want >= 1", row.ConcurrencyProbe.DetectedConcurrency)
	}
	if row.ConcurrencyProbe.ProbedAt == "" {
		t.Fatalf("expected probed_at timestamp")
	}
	if row.ConcurrencyProbe.BaselineMs == nil || *row.ConcurrencyProbe.BaselineMs == 0 {
		t.Fatalf("baseline_ms = %v, want > 0", row.ConcurrencyProbe.BaselineMs)
	}
}

func TestIdleCountdownLeasesAndUnloadReasons(t *testing.T) {
	const otherModel = "gemma3-4b:Q4_K_M"
	fake := newFakeTool(t)
	fake.write("status.json", status(model(testModel, "loaded"), model(otherModel, "idle")))
	idleAfter, _ := json.Marshal(status(model(testModel, "idle"), model(otherModel, "idle")))
	fake.script("unload", fakeScript{
		Lines:       []fakeLine{{Line: resultLine(testModel)}},
		StatusAfter: idleAfter,
	})
	swappedAfter, _ := json.Marshal(status(model(testModel, "idle"), model(otherModel, "loaded")))
	fake.script("load", fakeScript{
		Lines: []fakeLine{
			{Line: progressLine(otherModel, "load", 0, 100)},
			{Line: resultLine(otherModel)},
		},
		StatusAfter: swappedAfter,
	})

	record := &recorder{}
	clock := newTestClock(time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC))
	library := newIdleTestLibrary(t, fake, record, clock, 15*time.Minute, time.Hour)

	snap := library.Refresh(context.Background())
	row := modelState(snap, testModel)
	if row == nil || row.IdleUnloadSeconds == nil || *row.IdleUnloadSeconds != 900 {
		t.Fatalf("idle_unload_seconds = %v, want 900", row)
	}
	if row.IdleRemainingSeconds == nil || *row.IdleRemainingSeconds != 900 {
		t.Fatalf("idle_remaining_seconds = %v, want 900", row.IdleRemainingSeconds)
	}
	if row.ActiveLeases == nil || *row.ActiveLeases != 0 {
		t.Fatalf("active_leases = %v, want 0", row.ActiveLeases)
	}

	// Advance 5 minutes while idle: Snapshot() must reflect 600s remaining.
	clock.Advance(5 * time.Minute)
	snap = *library.Snapshot()
	row = modelState(snap, testModel)
	if row.IdleRemainingSeconds == nil || *row.IdleRemainingSeconds != 600 {
		t.Fatalf("idle_remaining_seconds after 5m = %v, want 600", row.IdleRemainingSeconds)
	}

	// Acquire a lease: active_leases becomes 1 and countdown pauses (omitted).
	release := library.AcquireUse(testPiModel)
	snap = *library.Snapshot()
	row = modelState(snap, testModel)
	if row.ActiveLeases == nil || *row.ActiveLeases != 1 {
		t.Fatalf("active_leases while leased = %v, want 1", row.ActiveLeases)
	}
	if row.IdleRemainingSeconds != nil {
		t.Fatalf("idle_remaining_seconds while leased = %v, want nil", *row.IdleRemainingSeconds)
	}

	// Release lease and advance past TTL -> idle sweep marks last_unload_reason="idle_timeout".
	release()
	clock.Advance(16 * time.Minute)
	library.sweepIdleModels()
	row = modelState(*library.Snapshot(), testModel)
	if row == nil || row.State != "idle" || row.LastUnloadReason != "idle_timeout" {
		t.Fatalf("after idle sweep row = %+v, want state=idle last_unload_reason=idle_timeout", row)
	}

	// Load otherModel with UnloadFirst=[testModel] -> testModel gets last_unload_reason="make_room".
	fake.write("status.json", status(model(testModel, "loaded"), model(otherModel, "idle")))
	library.Refresh(context.Background())
	refusal, answered := library.Act(context.Background(), Action{
		Name:        ActionLoad,
		Model:       otherModel,
		UnloadFirst: []string{testModel},
	}, time.Now().Add(5*time.Second))
	if !answered || refusal != nil {
		t.Fatalf("Act(load with unload_first) answered=%v refusal=%+v", answered, refusal)
	}
	waitFor(t, "make_room load complete", func() bool {
		other := modelState(record.last(), otherModel)
		evicted := modelState(record.last(), testModel)
		return other != nil && other.State == "loaded" && evicted != nil && evicted.State == "idle" && evicted.LastUnloadReason == "make_room"
	})

	// Manual unload sets last_unload_reason="manual".
	manualIdle, _ := json.Marshal(status(model(testModel, "idle"), model(otherModel, "idle")))
	fake.script("unload", fakeScript{
		Lines:       []fakeLine{{Line: resultLine(otherModel)}},
		StatusAfter: manualIdle,
	})
	refusal, answered = library.Act(context.Background(), Action{Name: ActionUnload, Model: otherModel}, time.Now().Add(5*time.Second))
	if !answered || refusal != nil {
		t.Fatalf("Act(unload) answered=%v refusal=%+v", answered, refusal)
	}
	waitFor(t, "manual unload complete", func() bool {
		row := modelState(record.last(), otherModel)
		return row != nil && row.State == "idle" && row.LastUnloadReason == "manual"
	})
}

func TestByokTestResultIncludesLatencyMs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			time.Sleep(25 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`))
		case "/v1/models":
			time.Sleep(200 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"demo-model","context_length":65536}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ms := NewModelSource(ModelSourceOptions{
		StateDirectory: t.TempDir(),
		HTTPClient:     srv.Client(),
	})
	res, err := ms.TestByok(context.Background(), wire.ByokConfigInput{
		BaseURL:  srv.URL,
		Path:     "/v1",
		Endpoint: "/chat/completions",
		Protocol: "openai-chat",
		ModelID:  "demo-model",
	})
	if err != nil {
		t.Fatalf("TestByok error = %v", err)
	}
	if !res.Ok || res.ContextWindow != 65536 {
		t.Fatalf("result = %+v", res)
	}
	if res.LatencyMs == nil || *res.LatencyMs < 20 || *res.LatencyMs >= 180 {
		t.Fatalf("latency_ms = %v, want probe POST RTT in [20, 180) excluding /models discovery", res.LatencyMs)
	}
}
