package localmodels

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func writeFakeLocalImportKit(t *testing.T, script string, includeLocalModule bool) (*Tool, string) {
	t.Helper()
	root := t.TempDir()
	modDir := filepath.Join(root, "kit")
	pkgDir := filepath.Join(modDir, "localmodels")
	stateDir := filepath.Join(root, "state")
	baseDir := filepath.Join(root, "models")
	for _, dir := range []string{pkgDir, stateDir, baseDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "__init__.py"), []byte("__version__ = '0.2.10rc2'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "__main__.py"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if includeLocalModule {
		if err := os.WriteFile(filepath.Join(pkgDir, "library_local_cli.py"), []byte("# marker\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pythonName := "python3"
	if runtime.GOOS == "windows" {
		pythonName = "python"
	}
	python, err := exec.LookPath(pythonName)
	if err != nil {
		t.Skipf("python executable not found: %v", err)
	}
	tool := &Tool{
		Python:          python,
		ModuleDirectory: modDir,
		StateDirectory:  stateDir,
		BaseDirectory:   baseDir,
	}
	return tool, root
}

func TestMapStatusDecodesLocalImportMetadata(t *testing.T) {
	raw := []byte(`{
		"schema": "localmodels.library-status/v1",
		"tool_version": "0.2.10rc2",
		"observed_at": "2026-12-28T10:00:00Z",
		"host": {"platform": "darwin", "arch": "arm64", "os_label": "macOS 15", "engine_label": "llama.cpp", "ram_total_bytes": 68719476736, "disk_free_bytes": 100000000000, "gpus": []},
		"pools": [],
		"models": [{
			"id": "local-llama-3-8b:Q4_K_M",
			"name": "Llama 3 8B",
			"description": "Local GGUF imported from Ollama",
			"quant": "Q4_K_M",
			"context_tokens": 131072,
			"vision": false,
			"download_bytes": 5000000000,
			"memory_bytes": 6000000000,
			"fit": "unified",
			"recommended": false,
			"availability": {"downloadable": true},
			"pool": "unified",
			"state": "idle",
			"local_import": {
				"source_tool": "ollama",
				"source_label": "Ollama",
				"reference_mode": "external_readonly",
				"primary_path": "/Users/alex/.ollama/models/blobs/sha256-abc",
				"shard_count": 2,
				"mmproj_path": "/Users/alex/.ollama/models/blobs/sha256-mm",
				"mmproj_bytes": 420000000,
				"standby_on_restart": true,
				"missing": true,
				"missing_reason": "cloud_placeholder",
				"imported_at": "2026-12-28T09:00:00Z"
			}
		}]
	}`)
	snap, err := mapStatus(raw, time.Now())
	if err != nil {
		t.Fatalf("mapStatus failed: %v", err)
	}
	if len(snap.Models) != 1 || snap.Models[0].LocalImport == nil {
		t.Fatalf("expected decoded LocalImport, got %+v", snap.Models)
	}
	li := snap.Models[0].LocalImport
	if li.SourceTool != "ollama" || li.SourceLabel != "Ollama" || li.ReferenceMode != "external_readonly" {
		t.Fatalf("unexpected source fields: %+v", li)
	}
	if li.PrimaryPath != "/Users/alex/.ollama/models/blobs/sha256-abc" || li.ShardCount != 2 || !li.Missing || li.MissingReason != "cloud_placeholder" {
		t.Fatalf("unexpected local_import fields: %+v", li)
	}
	if li.MmprojBytes == nil || *li.MmprojBytes != 420000000 || !li.StandbyOnRestart {
		t.Fatalf("unexpected mmproj/standby fields: %+v", li)
	}
}

func TestLocalImportCLIRoundTripAndErrors(t *testing.T) {
	script := `
import json, sys

args = sys.argv[1:]
if args[:2] == ["library", "status"]:
    print(json.dumps({
        "schema": "localmodels.library-status/v1",
        "tool_version": "0.2.10rc2",
        "observed_at": "2026-12-28T10:00:00Z",
        "host": {"platform": "linux", "arch": "x86_64", "os_label": "Linux", "engine_label": "llama.cpp", "ram_total_bytes": 17179869184, "disk_free_bytes": 100000000000, "gpus": []},
        "pools": [],
        "models": [],
    }))
    sys.exit(0)

sub = args[2]
payload = json.loads(sys.stdin.read() or "{}")

if sub == "discover":
    print(json.dumps({
        "schema": "localmodels.library-local-discover/v1",
        "ok": True,
        "mode": payload.get("mode", "auto"),
        "scanned_at": "2026-12-28T10:00:00Z",
        "truncated": False,
        "host": {"platform": "linux", "arch": "x86_64", "target_pool": "gpu:0", "pool_total_bytes": 25769803776, "pool_soft_budget_bytes": 20000000000, "pool_hard_ceiling_bytes": 23000000000, "gpu_supported": True},
        "sources": [{"kind": "ollama", "label": "Ollama", "roots": ["/home/u/.ollama/models"], "found": True, "candidate_count": 1}],
        "candidates": [{
            "candidate_id": "loc_1234567890ab",
            "source_kind": "ollama",
            "source_label": "Ollama",
            "display_name": "Qwen3 8B",
            "suggested_model_id": "local-qwen3-8b:Q4_K_M",
            "primary_path": "/models/qwen3-8b.gguf",
            "canonical_path": "/models/qwen3-8b.gguf",
            "alternate_paths": [],
            "files": [{"path": "/models/qwen3-8b.gguf", "size_bytes": 5000000000, "role": "weights"}],
            "sharded": False,
            "shard_count": 1,
            "missing_shards": [],
            "mmproj_path": None,
            "mmproj_bytes": 0,
            "mmproj_candidates": [],
            "weights_bytes": 5000000000,
            "quant": "Q4_K_M",
            "gguf_meta": {"architecture": "qwen3", "n_ctx_train": 131072, "n_layer": 36, "moe": False, "has_chat_template": True, "file_type": 15},
            "estimated_memory_bytes": 6200000000,
            "memory_estimate_basis": "gguf_header",
            "memory_status": "comfortable",
            "importable": True,
            "unimportable_reason": None,
            "already_managed": False,
            "managed_model_id": None,
        }],
        "warnings": [],
    }))
    sys.exit(0)

if sub == "import":
    p = payload.get("primary_path", "")
    if "icloud" in p:
        print(json.dumps({"schema": "localmodels.library-local-import/v1", "ok": False, "error": {"code": "DATALESS_CLOUD_FILE", "message": "cloud placeholder", "retryable": False}}))
        sys.exit(2)
    if "bad.gguf" in p:
        print(json.dumps({"schema": "localmodels.library-local-import/v1", "ok": False, "error": {"code": "NOT_A_GGUF_FILE", "message": "not gguf", "retryable": False}}))
        sys.exit(2)
    print(json.dumps({"schema": "localmodels.library-local-import/v1", "ok": True, "model_id": "local-qwen3-8b:Q4_K_M", "already_existed": False, "row": {}}))
    sys.exit(0)

if sub == "relink":
    print(json.dumps({"schema": "localmodels.library-local-relink/v1", "ok": True, "model_id": payload["model_id"], "row": {}}))
    sys.exit(0)

if sub == "roots":
    print(json.dumps({"schema": "localmodels.library-local-roots/v1", "ok": True, "max_roots": 16, "roots": [{"path": "/data/gguf", "canonical_key": "/data/gguf", "added_at": "2026-12-28T10:00:00Z", "exists": True}]}))
    sys.exit(0)

sys.exit(1)
`
	t.Setenv("HOME", t.TempDir())
	tool, root := writeFakeLocalImportKit(t, script, true)
	lib := New(Options{Tool: tool, JobDirectory: filepath.Join(root, "jobs"), IdleUnloadTTL: -1})
	defer lib.Close()

	if !tool.SupportsLocalImport() {
		t.Fatal("expected SupportsLocalImport() == true")
	}

	ctx := context.Background()
	disc, err := lib.DiscoverLocalModels(ctx, LocalImportDiscoverRequest{Mode: "auto"})
	if err != nil {
		t.Fatalf("DiscoverLocalModels failed: %v", err)
	}
	if len(disc.Candidates) != 1 || disc.Candidates[0].CandidateID != "loc_1234567890ab" {
		t.Fatalf("unexpected discover result: %+v", disc)
	}

	imp, err := lib.ImportLocalModel(ctx, LocalImportRegisterRequest{PrimaryPath: "/models/qwen3-8b.gguf", SourceTool: "ollama"})
	if err != nil {
		t.Fatalf("ImportLocalModel failed: %v", err)
	}
	if imp.ModelID != "local-qwen3-8b:Q4_K_M" || imp.AlreadyExisted {
		t.Fatalf("unexpected import result: %+v", imp)
	}

	_, err = lib.ImportLocalModel(ctx, LocalImportRegisterRequest{PrimaryPath: "/icloud/model.gguf"})
	var importErr *LocalImportError
	if !errors.As(err, &importErr) || importErr.Code != "DATALESS_CLOUD_FILE" {
		t.Fatalf("expected DATALESS_CLOUD_FILE, got %v", err)
	}

	_, err = lib.ImportLocalModel(ctx, LocalImportRegisterRequest{PrimaryPath: "/tmp/bad.gguf"})
	if !errors.As(err, &importErr) || importErr.Code != "NOT_A_GGUF_FILE" {
		t.Fatalf("expected NOT_A_GGUF_FILE, got %v", err)
	}

	// Input validation rejects control characters before spawning python.
	_, err = lib.ImportLocalModel(ctx, LocalImportRegisterRequest{PrimaryPath: "/tmp/evil\x00.gguf"})
	if !errors.As(err, &importErr) || importErr.Code != "LOCAL_PATH_INVALID" {
		t.Fatalf("expected LOCAL_PATH_INVALID for NUL byte, got %v", err)
	}

	rel, err := lib.RelinkLocalModel(ctx, LocalImportRelinkRequest{ModelID: "local-qwen3-8b:Q4_K_M", PrimaryPath: "/mnt/ssd/qwen3-8b.gguf"})
	if err != nil || rel.ModelID != "local-qwen3-8b:Q4_K_M" {
		t.Fatalf("RelinkLocalModel failed: %+v %v", rel, err)
	}

	roots, err := lib.ManageLocalScanRoots(ctx, "add", "/data/gguf")
	if err != nil || len(roots.Roots) != 1 || roots.Roots[0].Path != "/data/gguf" {
		t.Fatalf("ManageLocalScanRoots failed: %+v %v", roots, err)
	}
}

func TestLocalImportRejectedWhenKitMissingModule(t *testing.T) {
	tool, root := writeFakeLocalImportKit(t, "import sys; sys.exit(0)\n", false)
	lib := New(Options{Tool: tool, JobDirectory: filepath.Join(root, "jobs"), IdleUnloadTTL: -1})
	defer lib.Close()

	if tool.SupportsLocalImport() {
		t.Fatal("expected SupportsLocalImport() == false when library_local_cli.py is absent")
	}
	_, err := lib.DiscoverLocalModels(context.Background(), LocalImportDiscoverRequest{Mode: "auto"})
	var importErr *LocalImportError
	if !errors.As(err, &importErr) || importErr.Code != "LOCAL_IMPORT_UNSUPPORTED" {
		t.Fatalf("expected LOCAL_IMPORT_UNSUPPORTED, got %v", err)
	}
}

func TestLocalImportDistinguishesDeadlineTimeoutFromCancel(t *testing.T) {
	script := "import time; time.sleep(5)\n"
	tool, root := writeFakeLocalImportKit(t, script, true)
	lib := New(Options{Tool: tool, JobDirectory: filepath.Join(root, "jobs"), IdleUnloadTTL: -1})
	defer lib.Close()

	timeoutCtx, cancelTimeout := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancelTimeout()
	_, err := lib.DiscoverLocalModels(timeoutCtx, LocalImportDiscoverRequest{Mode: "auto"})
	var importErr *LocalImportError
	if !errors.As(err, &importErr) || importErr.Code != "LOCAL_IMPORT_TIMEOUT" {
		t.Fatalf("expected LOCAL_IMPORT_TIMEOUT on deadline, got %v", err)
	}

	cancelCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	_, err = lib.DiscoverLocalModels(cancelCtx, LocalImportDiscoverRequest{Mode: "auto"})
	if !errors.As(err, &importErr) || importErr.Code != "CANCELLED" {
		t.Fatalf("expected CANCELLED on explicit cancel, got %v", err)
	}
}

func TestStandbyFirstExcludesImportedModelsFromRestoreAndStop(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	modelsDir := filepath.Join(stateDir, "library", "models")
	if err := os.MkdirAll(modelsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	importedRecord := map[string]any{
		"schema":   "localmodels.library-record/v1",
		"id":       "local-llama-3-8b:Q4_K_M",
		"state":    "loaded",
		"pi_model": "localmodels-lib-local-llama-3-8b-q4_k_m/Llama-3-8B",
		"local_import": map[string]any{
			"source_tool":        "ollama",
			"standby_on_restart": true,
		},
	}
	curatedRecord := map[string]any{
		"schema":   "localmodels.library-record/v1",
		"id":       "qwen3-8b:Q4_K_M",
		"state":    "loaded",
		"pi_model": "localmodels-lib-qwen3-8b-q4_k_m/Qwen3-8B",
	}
	writeRec := func(name string, doc map[string]any) {
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(modelsDir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeRec("local-llama-3-8b_Q4_K_M.json", importedRecord)
	writeRec("qwen3-8b_Q4_K_M.json", curatedRecord)

	// 1. Restore request marks imported model busy and clears selector if it points to the imported model.
	req, _ := buildManagedRestoreRequest(stateDir, &OverlayState{
		Mode:         "local",
		RuntimeModel: "localmodels-lib-local-llama-3-8b-q4_k_m/Llama-3-8B",
	}, "local-llama-3-8b:Q4_K_M", nil)
	if req.Selector != "" || req.Fallback != "" {
		t.Fatalf("expected Standby-First restore to clear selector/fallback for imported model, got %+v", req)
	}
	if len(req.Busy) != 1 || req.Busy[0] != "local-llama-3-8b:Q4_K_M" {
		t.Fatalf("expected imported model in restore busy list, got %+v", req.Busy)
	}

	// 2. Pre-stop resumable collection keeps curated model and excludes imported model.
	preResumable, hasAny := collectPreStopResumableModels(stateDir, nil)
	if !hasAny || len(preResumable) != 1 || preResumable[0] != "qwen3-8b:Q4_K_M" {
		t.Fatalf("expected only curated model resumable, got %v (hasAny=%v)", preResumable, hasAny)
	}

	// 3. Managed stop post-sanitization strips imported model from resume-models.json.
	if err := WriteResumeLocalModels(stateDir, []string{"local-llama-3-8b:Q4_K_M", "qwen3-8b:Q4_K_M"}); err != nil {
		t.Fatal(err)
	}
	sanitized := sanitizeManagedStopResumeModels(stateDir, []string{"local-llama-3-8b:Q4_K_M", "qwen3-8b:Q4_K_M"})
	if len(sanitized) != 1 || sanitized[0] != "qwen3-8b:Q4_K_M" {
		t.Fatalf("expected sanitized reported resumable to keep only curated model, got %v", sanitized)
	}
	persisted, ok := ReadResumeLocalModels(stateDir)
	if !ok || len(persisted) != 1 || persisted[0] != "qwen3-8b:Q4_K_M" {
		t.Fatalf("expected persisted resume-models.json to exclude imported model, got %v (ok=%v)", persisted, ok)
	}

	// 4. Standby-only crashed state must NOT trigger deferred Kit activation via hasWorkloadToRestore.
	standbyOnlyDir := filepath.Join(t.TempDir(), "state")
	standbyModelsDir := filepath.Join(standbyOnlyDir, "library", "models")
	if err := os.MkdirAll(standbyModelsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rawStandby, err := json.Marshal(importedRecord)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(standbyModelsDir, "local-llama-3-8b_Q4_K_M.json"), rawStandby, 0o600); err != nil {
		t.Fatal(err)
	}
	if hasWorkloadToRestore(standbyOnlyDir) {
		t.Fatal("expected hasWorkloadToRestore == false when only StandbyOnRestart imported models exist")
	}
}

func TestLongHuggingFaceImportProducesPiModelWithin200Bytes(t *testing.T) {
	longFilename := "unsloth-Super-Long-HuggingFace-Repository-Model-Name-With-Extended-Quantization-Metadata-2026-Instruct-UD-Q4_K_XL.gguf"
	longPath := "/Users/alex/.cache/huggingface/hub/models--unsloth--Super-Long-Repo-GGUF/snapshots/abc123/" + longFilename
	longDisplayName := "unsloth/Super-Long-HuggingFace-Repository-Model-Name-GGUF / " + strings.TrimSuffix(longFilename, ".gguf")

	// Discovery clips display_name <= 120 runes so one-click import never violates maxLength: 120.
	discJSON, err := json.Marshal(map[string]any{
		"schema":     localImportDiscoverSchema,
		"ok":         true,
		"mode":       "auto",
		"scanned_at": "2026-12-28T10:00:00Z",
		"truncated":  false,
		"host": map[string]any{
			"platform":                "darwin",
			"arch":                    "arm64",
			"pool_total_bytes":        64,
			"pool_soft_budget_bytes":  48,
			"pool_hard_ceiling_bytes": 54,
			"gpu_supported":           true,
		},
		"sources": []any{},
		"candidates": []any{
			map[string]any{
				"candidate_id":           "loc_longhf123456",
				"source_kind":            "hf_cache",
				"source_label":           "Hugging Face",
				"display_name":           longDisplayName,
				"suggested_model_id":     "local-long:UD-Q4_K_XL",
				"primary_path":           longPath,
				"canonical_path":         longPath,
				"alternate_paths":        []string{},
				"files":                  []any{map[string]any{"path": longPath, "size_bytes": 1024, "role": "weights"}},
				"sharded":                true,
				"shard_count":            2,
				"missing_shards":         []string{"/Users/alex/" + strings.Repeat("deep-dir/", 35) + "shard-00002-of-00002.gguf"},
				"mmproj_bytes":           0,
				"mmproj_candidates":      []any{},
				"weights_bytes":          1024,
				"quant":                  "UD-Q4_K_XL",
				"estimated_memory_bytes": 2048,
				"memory_estimate_basis":  "gguf_header",
				"memory_status":          "comfortable",
				"importable":             true,
				"already_managed":        false,
			},
		},
		"warnings": []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	disc, err := decodeDiscoverResult(discJSON)
	if err != nil {
		t.Fatalf("decodeDiscoverResult failed: %v", err)
	}
	if len(disc.Candidates) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(disc.Candidates))
	}
	if utf8.RuneCountInString(disc.Candidates[0].DisplayName) > 120 {
		t.Fatalf("expected discovered display_name <= 120 runes, got %d", utf8.RuneCountInString(disc.Candidates[0].DisplayName))
	}
	if len(disc.Candidates[0].MissingShards) != 1 || !strings.HasSuffix(disc.Candidates[0].MissingShards[0], "shard-00002-of-00002.gguf") {
		t.Fatalf("expected full missing_shard path preserved without 260-char truncation, got %v", disc.Candidates[0].MissingShards)
	}

	// Simulate localmodels pi_model construction for both explicit discovered display_name and omitted display_name.
	for _, tc := range []struct {
		name      string
		requested string
	}{
		{name: "discovered_display_name", requested: disc.Candidates[0].DisplayName},
		{name: "omitted_display_name", requested: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			safe := safeImportDisplayName(longPath, tc.requested)
			if safe == "" {
				t.Fatal("expected clamped display_name for long Hugging Face filename")
			}
			// Model localmodels' make_local_model_id + library_direct.pi_model:
			// localmodels-lib-local-<slug>-<quant>/<stem>
			modelID := "local-" + strings.ToLower(strings.ReplaceAll(safe, " ", "-")) + ":UD-Q4_K_XL"
			stem := baseStemOfLocalImportPath(longPath)
			piModel := "localmodels-lib-" + strings.ReplaceAll(strings.ToLower(modelID), ":", "-") + "/" + stem
			if len(piModel) > maxPiModelRunes {
				t.Fatalf("pi_model length %d exceeds %d: %q", len(piModel), maxPiModelRunes, piModel)
			}
		})
	}
}

func TestStandbyFirstForLocalImportModels(t *testing.T) {
	stateDir := t.TempDir()

	// 1. matchFallbackRestoreModel never falls through to curated plan when selected runtime is an imported local-* model.
	records := []diskModelRecord{
		{ID: "local-qwen4-abc123", PiModel: "localmodels-library/local-qwen4-abc123", StandbyOnRestart: true, State: "idle"},
		{ID: "qwen3-8b:Q4_K_M", PiModel: "localmodels-library/qwen3-8b", State: "idle"},
	}
	if got := matchFallbackRestoreModel(records, "localmodels-library/local-qwen4-abc123", "qwen3-8b:Q4_K_M"); got != "" {
		t.Fatalf("expected empty fallback when imported model is selected, got %q", got)
	}
	if got := matchFallbackRestoreModel(records, "", "local-qwen4-abc123"); got != "" {
		t.Fatalf("expected empty fallback when saved plan is imported model, got %q", got)
	}

	// 2. persistStandbyResumeIfIdle treats a loaded local-* model as standby-only and writes empty resume-models.json.
	tool := &Tool{StateDirectory: stateDir}
	lib := New(Options{Tool: tool, JobDirectory: filepath.Join(t.TempDir(), "jobs"), IdleUnloadTTL: -1})
	defer lib.Close()
	lib.persistStandbyResumeIfIdle(wire.LocalModelsSnapshot{
		Available: true,
		Models: []wire.LocalModel{
			{
				ID:    "local-qwen4-abc123",
				State: "loaded",
				LocalImport: &wire.LocalModelLocalImport{
					StandbyOnRestart: true,
				},
			},
		},
	})
	resumed, exists := ReadResumeLocalModels(stateDir)
	if !exists || len(resumed) != 0 {
		t.Fatalf("expected explicit empty resume-models.json for loaded local-* model, got exists=%v resumed=%v", exists, resumed)
	}

	// 3. Raw dirty resume-models.json containing ONLY a local-* entry must be rewritten on disk to [].
	resumePath := ResumeModelsFile(stateDir)
	if err := os.MkdirAll(filepath.Dir(resumePath), 0o700); err != nil {
		t.Fatal(err)
	}
	dirtyOnlyImported := `{"schema":"` + resumeModelsSchema + `","models":["local-qwen4-abc123"]}`
	if err := os.WriteFile(resumePath, []byte(dirtyOnlyImported), 0o600); err != nil {
		t.Fatal(err)
	}
	filtered := sanitizeManagedStopResumeModelsWithExtra(stateDir, []string{"local-qwen4-abc123"}, nil)
	if len(filtered) != 0 {
		t.Fatalf("expected empty filtered reported resumable, got %v", filtered)
	}
	rawAfterOnly, ok := readRawResumeLocalModels(stateDir)
	if !ok || len(rawAfterOnly) != 0 {
		t.Fatalf("expected dirty resume-models.json rewritten to empty slice, got ok=%v raw=%v", ok, rawAfterOnly)
	}

	// 4. Raw dirty resume-models.json with mixed curated + local-* + custom.* must rewrite on disk keeping only curated.
	dirtyMixed := `{"schema":"` + resumeModelsSchema + `","models":["local-qwen4-abc123","custom.hf-demo","qwen3-8b:Q4_K_M"]}`
	if err := os.WriteFile(resumePath, []byte(dirtyMixed), 0o600); err != nil {
		t.Fatal(err)
	}
	extra := map[string]struct{}{"custom.hf-demo": {}}
	filtered = sanitizeManagedStopResumeModelsWithExtra(stateDir, []string{"local-qwen4-abc123", "custom.hf-demo", "qwen3-8b:Q4_K_M"}, extra)
	if len(filtered) != 1 || filtered[0] != "qwen3-8b:Q4_K_M" {
		t.Fatalf("unexpected filtered reported resumable: %v", filtered)
	}
	rawAfterMixed, ok := readRawResumeLocalModels(stateDir)
	if !ok || len(rawAfterMixed) != 1 || rawAfterMixed[0] != "qwen3-8b:Q4_K_M" {
		t.Fatalf("expected dirty mixed resume-models.json rewritten on disk to curated only, got ok=%v raw=%v", ok, rawAfterMixed)
	}
}
