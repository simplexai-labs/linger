package localmodels

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func setupEnv() map[string]string {
	return map[string]string{"LOCALMODELS_FAKE_TOOL": "1"}
}

func setupReport() map[string]any {
	return map[string]any{
		"schema": setupReportSchema,
		"facts": map[string]any{
			"platform": "linux", "arch": "x86_64",
			"ram":  map[string]any{"total_bytes": 7},
			"disk": map[string]any{"free_bytes": 9},
			"gpus": []any{},
		},
		"stack": map[string]any{
			"available": true,
			"state":     "ready",
			"reasons":   []any{},
			"plan": map[string]any{
				"llm": map[string]any{
					"model":     map[string]any{"id": "inkling-2-mini", "quant": "UD-Q4_K_M"},
					"placement": map[string]any{"gpus": []any{map[string]any{"index": 0}}},
				},
				"budget": map[string]any{"download_bytes": 11, "disk_needed_bytes": 13, "ram_needed_bytes": 17},
			},
		},
	}
}

func TestInspectSetupUsesOnePythonForkWhenIncludeModelsReturnsLibrary(t *testing.T) {
	fake := newFakeTool(t)
	report := setupReport()
	report["library"] = status(model(testModel, "absent"))
	fake.write("setup-inspect-include.json", report)

	doc, err := InspectSetup(context.Background(), fake.tool, setupEnv(), SetupInspectOptions{ShareGPU: true})
	if err != nil {
		t.Fatal(err)
	}
	if !doc.OK || !doc.IncludeModels || doc.Forks != 1 {
		t.Fatalf("document = %+v", doc)
	}
	if !jsonHasLibrary(mustRaw(t, report)) && len(doc.Library) == 0 {
		t.Fatal("expected library payload")
	}
	calls := nonEmpty(fake.calls())
	if len(calls) != 1 || !strings.Contains(calls[0], "setup inspect") || !strings.Contains(calls[0], "--include-models") {
		t.Fatalf("calls = %#v", calls)
	}
	for _, call := range calls {
		if strings.Contains(call, "status ") || strings.HasPrefix(call, "stack ") {
			t.Fatalf("fallback fork in one-shot path: %q", call)
		}
	}
}

func TestInspectSetupFallsBackWhenIncludeModelsIsRejected(t *testing.T) {
	fake := newFakeTool(t)
	fake.write("setup-inspect-reject-include", map[string]any{"reject": true})
	fake.write("setup-inspect.json", setupReport())
	fake.write("status.json", status(model(testModel, "absent")))
	fake.write("stack-hardware.json", map[string]any{"schema": "localmodels.stack-hardware/v1", "cards": []any{}})

	doc, err := InspectSetup(context.Background(), fake.tool, setupEnv(), SetupInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !doc.OK || doc.IncludeModels || doc.Forks != 4 {
		t.Fatalf("document = %+v forks=%d", doc, doc.Forks)
	}
	if len(doc.Library) == 0 || len(doc.Hardware) == 0 || len(doc.Report) == 0 {
		t.Fatal("fallback omitted a payload")
	}
	joined := strings.Join(fake.calls(), "\n")
	if !strings.Contains(joined, "--include-models") || !strings.Contains(joined, "status --base-dir") || !strings.Contains(joined, "stack hardware") {
		t.Fatalf("calls = %s", joined)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(fake.tool.StateDirectory), "operation.sqlite")); !os.IsNotExist(err) {
		t.Fatal("setup inspect created operation.sqlite")
	}
}

func TestCheckSetupModelRejectsInvalidIDWithoutForking(t *testing.T) {
	fake := newFakeTool(t)
	doc, err := CheckSetupModel(context.Background(), fake.tool, setupEnv(), "../not a model", true)
	if err == nil || doc.Code != "MODEL_UNKNOWN" || doc.Fits {
		t.Fatalf("doc=%+v err=%v", doc, err)
	}
	if lines := nonEmpty(fake.calls()); len(lines) != 0 {
		t.Fatalf("invalid id forked python: %#v", lines)
	}
}

func TestCheckSetupModelPassesRefusalAndDiskShortfall(t *testing.T) {
	fake := newFakeTool(t)
	if err := os.WriteFile(filepath.Join(fake.state, "stack-plan-exit"), []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake.write("stack-plan-stdout.json", map[string]any{"code": "MEMORY_INSUFFICIENT", "message": "need more memory"})
	refused, err := CheckSetupModel(context.Background(), fake.tool, setupEnv(), "qwen3-4b:Q4_K_M", true)
	if err != nil || refused.Fits || refused.Code != "MEMORY_INSUFFICIENT" {
		t.Fatalf("refusal = %+v err=%v", refused, err)
	}

	fake = newFakeTool(t)
	fake.write("stack-plan.json", map[string]any{
		"llm":    map[string]any{"model": map[string]any{"id": "qwen3-4b", "quant": "Q4_K_M"}},
		"budget": map[string]any{"ram_needed_bytes": 20, "disk_needed_bytes": 40, "disk_free_bytes": 10, "download_bytes": 5},
	})
	short, err := CheckSetupModel(context.Background(), fake.tool, setupEnv(), "qwen3-4b:Q4_K_M", false)
	if err != nil || short.Fits || short.Code != "DISK_INSUFFICIENT" || short.DiskBytes == nil || *short.DiskBytes != 40 {
		t.Fatalf("shortfall = %+v err=%v", short, err)
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(fake.tool.StateDirectory), "operation.sqlite")); !os.IsNotExist(statErr) {
		t.Fatal("setup check created operation.sqlite")
	}
}

func TestCheckSetupModelUsesLibraryStatusWithoutStackPlan(t *testing.T) {
	const gib = int64(1 << 30)
	fake := newFakeTool(t)
	// Write a failing stack-plan exit so any accidental fallback fails loudly.
	if err := os.WriteFile(filepath.Join(fake.state, "stack-plan-exit"), []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	spark := model("spark-x2.6-4b-q4km:Q4_K_M", "absent")
	spark["fit"] = "unified"
	spark["fits_now"] = true
	spark["download_bytes"] = float64(3 * gib)
	spark["memory_bytes"] = float64(5 * gib)
	spark["minimum_memory_bytes"] = float64(6 * gib)

	ornith := model("ornith-1.5-9b:Q4_K_M", "absent")
	ornith["fit"] = "unified"
	ornith["fits_now"] = false
	ornith["download_bytes"] = float64(6 * gib)
	ornith["memory_bytes"] = float64(10 * gib)
	ornith["minimum_memory_bytes"] = float64(12 * gib)

	diskHeavy := model("disk-heavy:Q4_K_M", "absent")
	diskHeavy["fit"] = "unified"
	diskHeavy["fits_now"] = true
	diskHeavy["download_bytes"] = float64(200 * gib)
	diskHeavy["memory_bytes"] = float64(5 * gib)

	loaded := model("spark-loaded:Q4_K_M", "loaded")
	loaded["fit"] = "unified"
	loaded["fits_now"] = true
	loaded["download_bytes"] = float64(3 * gib)
	loaded["memory_bytes"] = float64(5 * gib)

	lib := status(spark, ornith, diskHeavy, loaded)
	host := lib["host"].(map[string]any)
	host["ram_available_bytes"] = float64(8 * gib)
	host["disk_free_bytes"] = float64(100 * gib)
	fake.write("status.json", lib)

	fitDoc, err := CheckSetupModel(context.Background(), fake.tool, setupEnv(), "spark-x2.6-4b-q4km:Q4_K_M", true)
	if err != nil || !fitDoc.OK || !fitDoc.Fits || fitDoc.Code != "" {
		t.Fatalf("fit = %+v err=%v", fitDoc, err)
	}
	if fitDoc.MemoryBytes == nil || *fitDoc.MemoryBytes != 5*gib || fitDoc.RamAvailableBytes == nil || *fitDoc.RamAvailableBytes != 8*gib || fitDoc.DownloadBytes == nil || *fitDoc.DownloadBytes != 3*gib || fitDoc.DiskBytes == nil || *fitDoc.DiskBytes != 3*gib || fitDoc.DiskFreeBytes == nil || *fitDoc.DiskFreeBytes != 100*gib {
		t.Fatalf("fit figures = %+v", fitDoc)
	}

	memDoc, err := CheckSetupModel(context.Background(), fake.tool, setupEnv(), "ornith-1.5-9b:Q4_K_M", true)
	if err != nil || !memDoc.OK || memDoc.Fits || memDoc.Code != "MEMORY_INSUFFICIENT" || memDoc.MemoryBytes == nil || *memDoc.MemoryBytes != 12*gib {
		t.Fatalf("mem refusal = %+v err=%v", memDoc, err)
	}

	diskDoc, err := CheckSetupModel(context.Background(), fake.tool, setupEnv(), "disk-heavy:Q4_K_M", true)
	if err != nil || !diskDoc.OK || diskDoc.Fits || diskDoc.Code != "DISK_INSUFFICIENT" {
		t.Fatalf("disk refusal = %+v err=%v", diskDoc, err)
	}

	loadedDoc, err := CheckSetupModel(context.Background(), fake.tool, setupEnv(), "spark-loaded:Q4_K_M", true)
	if err != nil || !loadedDoc.OK || !loadedDoc.Fits || loadedDoc.DiskBytes == nil || *loadedDoc.DiskBytes != 0 {
		t.Fatalf("loaded = %+v err=%v", loadedDoc, err)
	}

	unknownDoc, err := CheckSetupModel(context.Background(), fake.tool, setupEnv(), "missing-model:Q4_K_M", true)
	if err != nil || !unknownDoc.OK || unknownDoc.Fits || unknownDoc.Code != "MODEL_UNKNOWN" {
		t.Fatalf("unknown = %+v err=%v", unknownDoc, err)
	}

	for _, call := range fake.calls() {
		if strings.Contains(call, "stack ") {
			t.Fatalf("unexpected stack plan fallback when library status succeeded: %q", call)
		}
	}
}

func TestCheckSetupModelFallsBackToStackPlanWhenLibraryOmitsFitsNow(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "library-status-dev38.json"))
	if err != nil {
		t.Fatal(err)
	}
	fake := newFakeTool(t)
	if err := os.WriteFile(filepath.Join(fake.state, "status.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fake.state, "stack-plan-exit"), []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake.write("stack-plan-stdout.json", map[string]any{
		"code":    "MEMORY_INSUFFICIENT",
		"message": "need more free memory",
	})

	// dev38 library-status omits fits_now; CheckSetupModel must fall back to
	// offline stack plan rather than optimistically reporting fits: true.
	doc, err := CheckSetupModel(context.Background(), fake.tool, setupEnv(), "qwen3.8-27b:UD-Q4_K_M", true)
	if err != nil || doc.Fits || doc.Code != "MEMORY_INSUFFICIENT" {
		t.Fatalf("dev38 fallback = %+v err=%v", doc, err)
	}
	joined := strings.Join(fake.calls(), "\n")
	if !strings.Contains(joined, "stack plan") {
		t.Fatalf("expected stack plan fallback when fits_now is omitted, calls = %s", joined)
	}

	// Pre-fits_now rows with definitive states (loaded, fit: none, or
	// downloadable: false) still decide from library status without stack plan.
	fake2 := newFakeTool(t)
	if err := os.WriteFile(filepath.Join(fake2.state, "stack-plan-exit"), []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded := model("spark-loaded:Q4_K_M", "loaded")
	delete(loaded, "fits_now")
	tooLarge := model("giant-70b:Q4_K_M", "absent")
	delete(tooLarge, "fits_now")
	tooLarge["fit"] = "none"
	blockedDownload := model("gated-model:Q4_K_M", "absent")
	delete(blockedDownload, "fits_now")
	blockedDownload["availability"] = map[string]any{
		"downloadable": false,
		"reason":       map[string]any{"code": "DISK_INSUFFICIENT"},
	}
	fake2.write("status.json", status(loaded, tooLarge, blockedDownload))

	loadedDoc, err := CheckSetupModel(context.Background(), fake2.tool, setupEnv(), "spark-loaded:Q4_K_M", true)
	if err != nil || !loadedDoc.Fits {
		t.Fatalf("loaded pre-fits_now = %+v err=%v", loadedDoc, err)
	}
	tooLargeDoc, err := CheckSetupModel(context.Background(), fake2.tool, setupEnv(), "giant-70b:Q4_K_M", true)
	if err != nil || tooLargeDoc.Fits || tooLargeDoc.Code != "MEMORY_INSUFFICIENT" {
		t.Fatalf("fit=none pre-fits_now = %+v err=%v", tooLargeDoc, err)
	}
	blockedDoc, err := CheckSetupModel(context.Background(), fake2.tool, setupEnv(), "gated-model:Q4_K_M", true)
	if err != nil || blockedDoc.Fits || blockedDoc.Code != "DISK_INSUFFICIENT" {
		t.Fatalf("downloadable=false pre-fits_now = %+v err=%v", blockedDoc, err)
	}
	for _, call := range fake2.calls() {
		if strings.Contains(call, "stack ") {
			t.Fatalf("unexpected stack plan fallback for definitive pre-fits_now row: %q", call)
		}
	}
}

func TestPrepareStreamsProgressAndNeverCreatesOperationSQLite(t *testing.T) {
	fake := newFakeTool(t)
	fake.write("status.json", status(model(testModel, "absent")))
	fake.script("download", fakeScript{Lines: []fakeLine{
		{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"progress","phase":"download","done":500,"total":1000,"bytes_per_second":250}`)},
		{Line: json.RawMessage(`{"schema":"localmodels.library-event/v1","event":"result","ok":true,"model":{"id":"` + testModel + `","state":"loaded","pi_model":"localmodels-lib/Qwen"}}`)},
	}})
	var out bytes.Buffer
	err := Prepare(context.Background(), fake.tool, setupEnv(), testModel, PrepareOptions{}, &out)
	if err != nil {
		t.Fatalf("prepare: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), `"event":"progress"`) || !strings.Contains(out.String(), `"done":500`) {
		t.Fatalf("missing progress: %s", out.String())
	}
	if !strings.Contains(out.String(), `"event":"result"`) || !strings.Contains(out.String(), `"ok":true`) {
		t.Fatalf("missing result: %s", out.String())
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(fake.tool.StateDirectory), "operation.sqlite")); !os.IsNotExist(statErr) {
		t.Fatal("prepare created operation.sqlite")
	}
}

func TestPrepareCancellationAndRedaction(t *testing.T) {
	fake := newFakeTool(t)
	fake.write("status.json", status(model(testModel, "absent")))
	if err := os.WriteFile(filepath.Join(fake.state, "release-download"), []byte("hold"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake.script("download", fakeScript{Lines: []fakeLine{
		{WaitFile: "release-download", Line: json.RawMessage(`{"event":"result","ok":true,"model":{"id":"` + testModel + `","state":"loaded"}}`)},
	}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var out bytes.Buffer
	go func() {
		done <- Prepare(ctx, fake.tool, setupEnv(), testModel, PrepareOptions{}, &out)
	}()
	waitFor(t, "download to start", func() bool {
		return strings.Contains(strings.Join(fake.calls(), "\n"), "download")
	})
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected cancellation error")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("prepare did not return after cancel")
	}
	if !strings.Contains(out.String(), `"code":"CANCELLED"`) {
		t.Fatalf("stdout = %s", out.String())
	}
	lockCtx, lockCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer lockCancel()
	unlock, lockErr := AcquireOfflineLifecycleLock(lockCtx, fake.tool.StateDirectory)
	if lockErr != nil {
		t.Fatalf("lifecycle lock remained held after cancelled download: %v", lockErr)
	}
	unlock()
	_ = os.RemoveAll(filepath.Join(fake.state, "jobs"))

	// Cancelling during load must also return promptly and release daemon-localmodels.lock.
	fake = newFakeTool(t)
	fake.write("status.json", status(model(testModel, "idle")))
	if err := os.WriteFile(filepath.Join(fake.state, "release-load"), []byte("hold"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake.script("load", fakeScript{Lines: []fakeLine{
		{WaitFile: "release-load", Line: json.RawMessage(`{"event":"result","ok":true,"model":{"id":"` + testModel + `","state":"loaded"}}`)},
	}})
	loadCtx, cancelLoad := context.WithCancel(context.Background())
	loadDone := make(chan error, 1)
	out.Reset()
	go func() {
		loadDone <- Prepare(loadCtx, fake.tool, setupEnv(), testModel, PrepareOptions{}, &out)
	}()
	waitFor(t, "load to start", func() bool {
		return strings.Contains(strings.Join(fake.calls(), "\n"), "load")
	})
	cancelLoad()
	select {
	case err := <-loadDone:
		if err == nil {
			t.Fatal("expected load cancellation error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("prepare load did not return after cancel")
	}
	if !strings.Contains(out.String(), `"code":"CANCELLED"`) {
		t.Fatalf("load stdout = %s", out.String())
	}
	loadLockCtx, loadLockCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer loadLockCancel()
	unlockLoad, loadLockErr := AcquireOfflineLifecycleLock(loadLockCtx, fake.tool.StateDirectory)
	if loadLockErr != nil {
		t.Fatalf("lifecycle lock remained held after cancelled load: %v", loadLockErr)
	}
	unlockLoad()
	_ = os.RemoveAll(filepath.Join(fake.state, "jobs"))

	fake = newFakeTool(t)
	secret := "Bearer super-secret-token"
	fake.write("status.json", status(model(testModel, "absent")))
	line, _ := json.Marshal(map[string]any{
		"schema": "localmodels.library-event/v1", "event": "error", "ok": false,
		"code": "DOWNLOAD_FAILED", "detail": "download failed " + secret,
	})
	fake.script("download", fakeScript{Lines: []fakeLine{{Line: line}}, Exit: 1})
	out.Reset()
	err := Prepare(context.Background(), fake.tool, setupEnv(), testModel, PrepareOptions{}, &out)
	if err == nil {
		t.Fatal("expected download error")
	}
	if strings.Contains(out.String(), "super-secret-token") {
		t.Fatalf("secret leaked: %s", out.String())
	}
	if !strings.Contains(out.String(), "REDACTED") && !strings.Contains(out.String(), "[REDACTED]") {
		t.Fatalf("expected redaction marker: %s", out.String())
	}
}

func TestPrepareFencesLiveDaemonAndHoldsLifecycleLock(t *testing.T) {
	fake := newFakeTool(t)
	var out bytes.Buffer
	err := Prepare(context.Background(), fake.tool, setupEnv(), testModel, PrepareOptions{Fenced: true}, &out)
	if err == nil || !strings.Contains(out.String(), `"code":"DAEMON_OWNS_STATE"`) {
		t.Fatalf("fence = %v %s", err, out.String())
	}
	if lines := nonEmpty(fake.calls()); len(lines) != 0 {
		t.Fatalf("fenced prepare forked python: %#v", lines)
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(fake.tool.StateDirectory), "operation.sqlite")); !os.IsNotExist(statErr) {
		t.Fatal("fenced prepare created operation.sqlite")
	}

	unlock, lockErr := AcquireOfflineLifecycleLock(context.Background(), fake.tool.StateDirectory)
	if lockErr != nil {
		t.Fatal(lockErr)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	out.Reset()
	err = Prepare(ctx, fake.tool, setupEnv(), testModel, PrepareOptions{}, &out)
	if err == nil {
		t.Fatal("expected lock wait to stop")
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(fake.tool.StateDirectory), "operation.sqlite")); !os.IsNotExist(statErr) {
		t.Fatal("lock wait created operation.sqlite")
	}
}

func TestPrepareTreatsChildCrashAsFailureAndRedactsSignedURLs(t *testing.T) {
	fake := newFakeTool(t)
	fake.write("status.json", status(model(testModel, "absent")))
	fake.script("download", fakeScript{Exit: 1, Lines: []fakeLine{{Line: json.RawMessage(`"traceback: boom"`)}}})
	var out bytes.Buffer
	err := Prepare(context.Background(), fake.tool, setupEnv(), testModel, PrepareOptions{}, &out)
	if err == nil || strings.Contains(out.String(), `"ok":true`) || !strings.Contains(out.String(), `"event":"error"`) {
		t.Fatalf("crash = %v %s", err, out.String())
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(fake.tool.StateDirectory), "operation.sqlite")); !os.IsNotExist(statErr) {
		t.Fatal("crash created operation.sqlite")
	}

	fake = newFakeTool(t)
	fake.write("status.json", status(model(testModel, "absent")))
	signed := "https://example.invalid/model.bin?X-Amz-Signature=super-secret-token&X-Amz-Credential=abc"
	line, _ := json.Marshal(map[string]any{
		"schema": "localmodels.library-event/v1", "event": "error", "ok": false,
		"code": "DOWNLOAD_FAILED", "detail": "download failed " + signed,
	})
	fake.script("download", fakeScript{Lines: []fakeLine{{Line: line}}, Exit: 1})
	out.Reset()
	err = Prepare(context.Background(), fake.tool, setupEnv(), testModel, PrepareOptions{}, &out)
	if err == nil {
		t.Fatal("expected signed-url failure")
	}
	if strings.Contains(out.String(), "super-secret-token") || strings.Contains(out.String(), "X-Amz-Credential=abc") {
		t.Fatalf("signed query leaked: %s", out.String())
	}
	if !strings.Contains(out.String(), "?[REDACTED]") {
		t.Fatalf("expected query redaction: %s", out.String())
	}
}

func TestPrepareCreatesMissingStateDirBeforeLock(t *testing.T) {
	fake := newFakeTool(t)
	tool := fake.tool
	tool.StateDirectory = filepath.Join(t.TempDir(), "missing-state")
	var out bytes.Buffer
	err := Prepare(context.Background(), tool, setupEnv(), testModel, PrepareOptions{}, &out)
	if err == nil {
		t.Fatal("expected status failure on an empty state directory")
	}
	info, statErr := os.Stat(tool.StateDirectory)
	if statErr != nil || !info.IsDir() {
		t.Fatalf("state dir = %v %v", info, statErr)
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(tool.StateDirectory), "operation.sqlite")); !os.IsNotExist(statErr) {
		t.Fatal("missing-state prepare created operation.sqlite")
	}
	if _, statErr := os.Stat(filepath.Join(tool.StateDirectory, "operation.sqlite")); !os.IsNotExist(statErr) {
		t.Fatal("missing-state prepare created operation.sqlite in the state directory")
	}
}

func nonEmpty(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

func mustRaw(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func TestSetupRejectsInvalidAdmissionBeforePreparing(t *testing.T) {
	for _, field := range []string{"fit", "availability", "downloadable", "denied", "retired", "DOWNLOAD_FAILED", "NETWORK_UNAVAILABLE", "DISK_INSUFFICIENT"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			fake := newFakeTool(t)
			row := model(testModel, "absent")
			row["fits_now"] = true
			switch field {
			case "retired":
				row = model(testModel, "idle")
				row["fits_now"] = true
				row["catalog_status"] = "retired"
			case "DOWNLOAD_FAILED", "NETWORK_UNAVAILABLE", "DISK_INSUFFICIENT":
				row["state"] = "failed"
				row["error"] = map[string]any{"code": field}
				row["availability"] = map[string]any{"downloadable": false, "reason": map[string]any{"code": "UNAVAILABLE"}}
				fake.script("download", fakeScript{Lines: []fakeLine{{Line: resultLine(testModel)}}})
			case "denied":
				row["availability"] = map[string]any{"downloadable": false}
			case "downloadable":
				row["availability"] = map[string]any{"downloadable": "true"}
			default:
				delete(row, field)
			}
			fake.write("status.json", status(row))
			doc, err := CheckSetupModel(t.Context(), fake.tool, setupEnv(), testModel, true)
			if err != nil || doc.Fits || doc.Code == "" {
				t.Errorf("invalid admission passed check: %+v err=%v", doc, err)
			}
			var out bytes.Buffer
			for _, downloadOnly := range []bool{false, true} {
				if err := Prepare(t.Context(), fake.tool, setupEnv(), testModel, PrepareOptions{DownloadOnly: downloadOnly}, &out); err == nil {
					t.Errorf("invalid admission passed prepare (downloadOnly=%v)", downloadOnly)
				}
			}
			for _, call := range fake.calls() {
				if strings.HasPrefix(call, "download ") || strings.HasPrefix(call, "load ") || strings.Contains(call, "stack plan") {
					t.Errorf("invalid admission reached %s", call)
				}
			}
		})
	}
}

func TestSetupPreservesPredownloadAndInstalledModels(t *testing.T) {
	t.Parallel()
	fake := newFakeTool(t)
	row := model(testModel, "absent")
	row["fits_now"] = false
	row["fit"] = "none"
	fake.write("status.json", status(row))
	fake.script("download", fakeScript{Lines: []fakeLine{{Line: resultLine(testModel)}}})
	var out bytes.Buffer
	if err := Prepare(t.Context(), fake.tool, setupEnv(), testModel, PrepareOptions{DownloadOnly: true}, &out); err != nil {
		t.Fatalf("pre-download refused: %v: %s", err, out.String())
	}
	if !slices.ContainsFunc(fake.calls(), func(call string) bool { return strings.HasPrefix(call, "download ") }) {
		t.Fatal("expected a download")
	}
	installed := model(testModel, "idle")
	installed["catalog_status"] = "deprecated"
	installed["availability"] = map[string]any{"downloadable": false}
	installed["fits_now"] = true
	fake.write("status.json", status(installed))
	doc, err := CheckSetupModel(t.Context(), fake.tool, setupEnv(), testModel, true)
	if err != nil || !doc.Fits {
		t.Fatalf("installed model refused: %+v err=%v", doc, err)
	}
	installed["state"] = "failed"
	installed["error"] = map[string]any{"code": "LOAD_NO_ROOM"}
	fake.write("status.json", status(installed))
	doc, err = CheckSetupModel(t.Context(), fake.tool, setupEnv(), testModel, true)
	if err != nil || !doc.Fits || doc.DiskBytes == nil || *doc.DiskBytes != 0 {
		t.Fatalf("offline retry refused: %+v err=%v", doc, err)
	}
	fake.script("unload", fakeScript{Lines: []fakeLine{{Line: resultLine(testModel)}}})
	fake.script("load", fakeScript{Lines: []fakeLine{{Line: json.RawMessage(`{"event":"result","ok":true,"model":{"id":"` + testModel + `","state":"loaded"}}`)}}})
	before := len(fake.calls())
	out.Reset()
	if err := Prepare(t.Context(), fake.tool, setupEnv(), testModel, PrepareOptions{}, &out); err != nil {
		t.Fatalf("offline retry failed: %v: %s", err, out.String())
	}
	calls := fake.calls()[before:]
	if !slices.ContainsFunc(calls, func(s string) bool { return strings.HasPrefix(s, "load ") }) || slices.ContainsFunc(calls, func(s string) bool { return strings.HasPrefix(s, "download ") }) {
		t.Fatalf("expected offline load: %v", calls)
	}
}
