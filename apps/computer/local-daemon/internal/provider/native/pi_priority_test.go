package native

import (
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeSkydivePriorityAndManagedKitModel(t *testing.T) {
	if got := NormalizeSkydivePriority(" foreground "); got != SkydivePriorityForeground {
		t.Fatalf("NormalizeSkydivePriority(foreground) = %q", got)
	}
	if got := NormalizeSkydivePriority("BACKGROUND"); got != SkydivePriorityBackground {
		t.Fatalf("NormalizeSkydivePriority(BACKGROUND) = %q", got)
	}
	for _, invalid := range []string{"", "   ", "high", "urgent", "bg"} {
		if got := NormalizeSkydivePriority(invalid); got != "" {
			t.Fatalf("NormalizeSkydivePriority(%q) = %q, want empty", invalid, got)
		}
	}

	for _, managed := range []string{
		"localmodels-lib-qwen/qwen3.5-35b",
		"localmodels-library/localmodels-lib-qwen/qwen3.5-35b",
		"localmodels-lib-remote.0123456789abcdef01234567/qwen4",
	} {
		if !IsManagedLocalKitModel(managed) {
			t.Fatalf("IsManagedLocalKitModel(%q) = false, want true", managed)
		}
	}
	for _, nonManaged := range []string{
		"",
		"pi-default",
		"localmodels-lib-qwen/",
		"localmodels-byok/demo",
		"localmodels-byok-custom/demo",
		"openai/gpt-5",
		"anthropic/claude-sonnet",
	} {
		if IsManagedLocalKitModel(nonManaged) {
			t.Fatalf("IsManagedLocalKitModel(%q) = true, want false", nonManaged)
		}
	}
}

func TestPiStructuredOutputExtensionSkydivePriority(t *testing.T) {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}

	runHarness := func(t *testing.T, extPath, envPriority string) map[string]any {
		t.Helper()
		script := `
import assert from "node:assert/strict";
import { pathToFileURL } from "node:url";

const mod = await import(pathToFileURL(process.argv[1]).href);
const envAfterLoad = process.env.LINGER_PI_SKYDIVE_PRIORITY ?? null;

const handlers = new Map();
const pi = {
  on(name, fn) {
    const list = handlers.get(name) ?? [];
    list.push(fn);
    handlers.set(name, list);
  },
};
mod.default(pi);

const emitHeaders = (model, initial = {}) => {
  const headers = { ...initial };
  for (const fn of handlers.get("before_provider_headers") ?? []) {
    fn({ headers }, { model });
  }
  return headers;
};
const emitPayload = (payload) => {
  let out = undefined;
  for (const fn of handlers.get("before_provider_request") ?? []) {
    out = fn({ payload });
  }
  return out;
};

const result = {
  envAfterLoad,
  localKit: emitHeaders(
    { provider: "localmodels-lib-qwen", id: "qwen3.5", api: "openai-completions", headers: { "x-skydive-priority": "foreground" } },
    { "x-skydive-priority": "foreground" },
  ),
  remoteKit: emitHeaders(
    { provider: "localmodels-lib-remote.0123456789abcdef01234567", id: "qwen4", api: "openai-completions" },
  ),
  byok: emitHeaders(
    { provider: "localmodels-byok", id: "demo", api: "openai-completions" },
    { "X-Skydive-Priority": "foreground" },
  ),
  cloud: emitHeaders(
    { provider: "openai", id: "gpt-5", api: "openai-completions" },
    { "X-Skydive-Priority": "foreground" },
  ),
  payload: emitPayload({ model: "demo", messages: [] }) ?? null,
};
process.stdout.write(JSON.stringify(result));
`
		cmd := exec.Command(nodePath, "--input-type=module", "--eval", script, extPath)
		cmd.Env = append(os.Environ(), "LINGER_PI_SKYDIVE_PRIORITY="+envPriority)
		out, runErr := cmd.CombinedOutput()
		if runErr != nil {
			t.Fatalf("node harness failed: %v\n%s", runErr, out)
		}
		var parsed map[string]any
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("unmarshal harness output: %v\n%s", err, out)
		}
		return parsed
	}

	scratch := t.TempDir()
	structuredExt, err := WritePiStructuredOutputExtension(scratch, json.RawMessage(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	res := runHarness(t, structuredExt, "background")
	if res["envAfterLoad"] != nil {
		t.Fatalf("LINGER_PI_SKYDIVE_PRIORITY leaked after load: %v", res["envAfterLoad"])
	}
	localKit := res["localKit"].(map[string]any)
	if localKit["X-Skydive-Priority"] != "background" || localKit["x-skydive-priority"] != nil {
		t.Fatalf("localKit headers = %#v", localKit)
	}
	remoteKit := res["remoteKit"].(map[string]any)
	if remoteKit["X-Skydive-Priority"] != "background" {
		t.Fatalf("remoteKit headers = %#v", remoteKit)
	}
	if byok := res["byok"].(map[string]any); byok["X-Skydive-Priority"] != nil {
		t.Fatalf("BYOK should strip priority header, got %#v", byok)
	}
	if cloud := res["cloud"].(map[string]any); cloud["X-Skydive-Priority"] != nil {
		t.Fatalf("cloud should strip priority header, got %#v", cloud)
	}
	payload := res["payload"].(map[string]any)
	if _, ok := payload["response_format"]; !ok {
		t.Fatalf("structured extension lost response_format: %#v", payload)
	}

	// Unset priority still strips stray headers on managed Kits.
	unset := runHarness(t, structuredExt, "")
	unsetLocal := unset["localKit"].(map[string]any)
	if unsetLocal["X-Skydive-Priority"] != nil || unsetLocal["x-skydive-priority"] != nil {
		t.Fatalf("unset priority should strip stray header, got %#v", unsetLocal)
	}

	// Header-only extension leaves payload untouched while still propagating priority.
	plainScratch := t.TempDir()
	headerOnlyExt, err := WritePiPriorityExtension(plainScratch)
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(plainScratch, "structured.json")); !os.IsNotExist(statErr) {
		t.Fatalf("expected no structured.json for header-only extension, statErr = %v", statErr)
	}
	plain := runHarness(t, headerOnlyExt, "foreground")
	if plain["payload"] != nil {
		t.Fatalf("header-only extension should not rewrite payload, got %#v", plain["payload"])
	}
	if got := plain["remoteKit"].(map[string]any)["X-Skydive-Priority"]; got != "foreground" {
		t.Fatalf("header-only remoteKit priority = %v, want foreground", got)
	}
}

func TestPiPriorityIsolatesSessionAndResidentSignatures(t *testing.T) {
	baseRuntime := PiModelRuntime{
		Executable:  "/usr/bin/pi",
		Version:     "1.0.0",
		Model:       "localmodels-lib-qwen/qwen3.5",
		Dir:         "/tmp/work",
		Environment: map[string]string{PiSkydivePriorityEnvKey: SkydivePriorityForeground},
	}
	fgWarmup := PiModelCall{Instructions: "Rules", Effort: "low", Warmup: true}
	fgTurn := PiModelCall{Instructions: "Rules", Effort: "low", Warmup: false}
	if piModelSessionSignature(baseRuntime, fgWarmup) != piModelSessionSignature(baseRuntime, fgTurn) {
		t.Fatal("warmup and turn with matching priority must share session signature")
	}

	bgRuntime := baseRuntime
	bgRuntime.Environment = map[string]string{PiSkydivePriorityEnvKey: SkydivePriorityBackground}
	if piModelSessionSignature(baseRuntime, fgTurn) == piModelSessionSignature(bgRuntime, fgTurn) {
		t.Fatal("foreground and background model sessions must not alias")
	}

	dir := t.TempDir()
	fgShape, err := piShapeFor("/usr/bin/pi", []string{"--mode", "rpc"}, Profile{
		Env: map[string]string{PiSkydivePriorityEnvKey: SkydivePriorityForeground},
	}, RunSpec{Dir: dir}, "sys", "")
	if err != nil {
		t.Fatal(err)
	}
	bgShape, err := piShapeFor("/usr/bin/pi", []string{"--mode", "rpc"}, Profile{
		Env: map[string]string{PiSkydivePriorityEnvKey: SkydivePriorityBackground},
	}, RunSpec{Dir: dir}, "sys", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(fgShape.differs(bgShape, false)) == 0 {
		t.Fatal("foreground and background resident Pi processes must not share reuse shape")
	}
}

func TestWarmupPiPrefixSetsBackgroundPriorityForManagedKits(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	temp := t.TempDir()
	extDir := filepath.Join(temp, "tools", "ext")
	if err := os.MkdirAll(extDir, 0o700); err != nil {
		t.Fatal(err)
	}
	extPath := filepath.Join(extDir, "pi-mcp.mjs")
	if err := os.WriteFile(extPath, []byte("// fake extension\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	instructionsPath := filepath.Join(temp, "meta.md")
	if err := os.WriteFile(instructionsPath, []byte("Static prefix"), 0o600); err != nil {
		t.Fatal(err)
	}
	pin := fixtureWarmup("linger-meta", "ram")

	for _, tc := range []struct {
		name         string
		model        string
		wantPriority string
	}{
		{
			name:         "local_kit",
			model:        "localmodels-lib-qwen/qwen3.5-35b",
			wantPriority: SkydivePriorityBackground,
		},
		{
			name:         "remote_kit",
			model:        "localmodels-lib-remote.0123456789abcdef01234567/qwen4",
			wantPriority: SkydivePriorityBackground,
		},
		{
			name:         "byok_omitted",
			model:        "localmodels-byok/demo",
			wantPriority: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workDir := filepath.Join(temp, "work-"+tc.name)
			if err := os.MkdirAll(workDir, 0o700); err != nil {
				t.Fatal(err)
			}
			recordPath := filepath.Join(temp, "record-"+tc.name+".json")
			profile := Profile{
				Program:             program,
				ManagedMCPExtension: extPath,
				Env: map[string]string{
					piFakeEnv:                    "prefix-warmup",
					piFakeRecordEnv:              recordPath,
					"linger_pi_skydive_priority": SkydivePriorityForeground,
				},
			}
			if _, err := WarmupPiPrefixWithResult(t.Context(), profile, PiPrefixWarmupOptions{
				ScratchDir: workDir,
				WorkDir:    workDir,
			}, instructionsPath, tc.model, "", pin, nil); err != nil {
				t.Fatalf("WarmupPiPrefixWithResult(%s): %v", tc.model, err)
			}
			raw, err := os.ReadFile(recordPath)
			if err != nil {
				t.Fatal(err)
			}
			var rec struct {
				SkydivePriority   string `json:"skydive_priority"`
				LowercasePriority string `json:"lowercase_priority"`
			}
			if err := json.Unmarshal(raw, &rec); err != nil {
				t.Fatalf("unmarshal record: %v\n%s", err, raw)
			}
			if rec.SkydivePriority != tc.wantPriority {
				t.Fatalf("skydive_priority = %q, want %q", rec.SkydivePriority, tc.wantPriority)
			}
			if rec.LowercasePriority != "" {
				t.Fatalf("ambient lowercase priority leaked: %q", rec.LowercasePriority)
			}
		})
	}
}

func TestPiModelSessionHeaderOnlyPriorityExtensionAndNoReadOnlyWarmup(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runCase := func(t *testing.T, model string, env map[string]string, warmup bool) map[string]any {
		t.Helper()
		recordPath := filepath.Join(t.TempDir(), "turns.jsonl")
		var logBuf strings.Builder
		sessions := &PiModelSessions{}
		defer sessions.Close()
		fullEnv := map[string]string{
			fixtureEnvKey:             "pi-model-session",
			piSessionFixtureRecordEnv: recordPath,
		}
		for k, v := range env {
			fullEnv[k] = v
		}
		rt := PiModelRuntime{
			Executable:  exe,
			Environment: fullEnv,
			Dir:         t.TempDir(),
			Root:        filepath.Join(t.TempDir(), "pi-sessions"),
			Model:       model,
			Logger:      slog.New(slog.NewJSONHandler(&logBuf, nil)),
		}
		call := PiModelCall{
			Session:            "text-priority:" + model,
			Instructions:       "Rules.",
			Input:              "hello",
			PiNativeJSONSchema: false,
			Warmup:             warmup,
		}
		if _, err := sessions.Run(t.Context(), rt, call); err != nil {
			t.Fatalf("sessions.Run(%s): %v", model, err)
		}
		raw, err := os.ReadFile(recordPath)
		if err != nil {
			t.Fatal(err)
		}
		firstLine, _, _ := strings.Cut(strings.TrimSpace(string(raw)), "\n")
		var parsed map[string]any
		if err := json.Unmarshal([]byte(firstLine), &parsed); err != nil {
			t.Fatalf("unmarshal session record: %v\n%s", err, raw)
		}
		return parsed
	}

	// Plain-text warmup on a managed Kit attaches the header-only extension,
	// canonicalizes lowercase priority env, and does NOT trigger readOnlyWarmup.
	kitRec := runCase(t, "localmodels-lib-qwen/qwen3.5", map[string]string{
		"linger_pi_skydive_priority": "FOREGROUND",
	}, true)
	if kitRec["hasExtension"] != true {
		t.Fatalf("managed Kit expected header-only extension, got %#v", kitRec)
	}
	if kitRec["skydivePriority"] != SkydivePriorityForeground {
		t.Fatalf("managed Kit skydivePriority = %v, want foreground", kitRec["skydivePriority"])
	}
	if kitRec["lowercasePriority"] != "" {
		t.Fatalf("managed Kit leaked lowercase priority = %v", kitRec["lowercasePriority"])
	}
	if kitRec["readOnlyWarmup"] != false {
		t.Fatalf("plain-text warmup must not set readOnlyWarmup, got %#v", kitRec)
	}

	// BYOK strips case-variant priority env and attaches no header-only extension.
	byokRec := runCase(t, "localmodels-byok/demo", map[string]string{
		"linger_pi_skydive_priority": "background",
	}, false)
	if byokRec["hasExtension"] != false {
		t.Fatalf("BYOK should not attach header-only priority extension, got %#v", byokRec)
	}
	if byokRec["skydivePriority"] != "" || byokRec["lowercasePriority"] != "" {
		t.Fatalf("BYOK leaked priority env: %#v", byokRec)
	}
}
