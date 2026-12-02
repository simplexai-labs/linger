package computerconfig

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRuntimeDiscoveryOptionsScrubsEnvAndResolvesPaths(t *testing.T) {
	absCodex := filepath.Join(t.TempDir(), "codex")
	absClaude := filepath.Join(t.TempDir(), "claude")
	options, err := RuntimeDiscoveryOptions(RuntimeDiscoveryRequest{
		ConfiguredPaths: map[string]string{
			"codex": absCodex,
		},
		Environment: map[string]string{
			"HOME":                 "/Users/me",
			"PATH":                 "/usr/bin:/bin",
			"CODEX_HOME":           "/Users/me/.codex",
			"CLAUDE_CONFIG_DIR":    "/Users/me/.claude",
			"LINGER_CODEX_PATH":    filepath.Join(t.TempDir(), "env-codex"),
			"LINGER_CLAUDE_PATH":   absClaude,
			"LINGER_PI_PATH":       "relative/pi",
			"LINGER_SECRET":        "secret",
			"TEAMHUB_TOKEN":        "th-token",
			"RUNNER_GATEWAY_TOKEN": "gw-token",
			"SERVICE_TOKEN":        "svc-token",
		},
		Runtimes:             []string{"codex", "claude", "pi"},
		SkipModelCatalog:     true,
		Timeout:              5 * time.Second,
		RequireAbsolutePaths: true,
	})
	if err != nil {
		t.Fatalf("RuntimeDiscoveryOptions failed: %v", err)
	}
	if options.ConfiguredPaths["codex"] != absCodex {
		t.Fatalf("codex path = %q, want explicit %q", options.ConfiguredPaths["codex"], absCodex)
	}
	if options.ConfiguredPaths["claude"] != absClaude {
		t.Fatalf("claude path = %q, want env %q", options.ConfiguredPaths["claude"], absClaude)
	}
	if _, exists := options.ConfiguredPaths["pi"]; exists {
		t.Fatalf("relative LINGER_PI_PATH should be ignored, got %q", options.ConfiguredPaths["pi"])
	}
	if !options.SkipModelCatalog || options.Timeout != 5*time.Second {
		t.Fatalf("unexpected discovery options: %+v", options)
	}
	for _, forbidden := range []string{"LINGER_CODEX_PATH", "LINGER_CLAUDE_PATH", "LINGER_SECRET", "TEAMHUB_TOKEN", "RUNNER_GATEWAY_TOKEN", "SERVICE_TOKEN"} {
		if _, leaked := options.Environment[forbidden]; leaked {
			t.Fatalf("sensitive variable %s leaked into RuntimeEnvironment", forbidden)
		}
	}
	for _, kept := range []string{"HOME", "PATH", "CODEX_HOME", "CLAUDE_CONFIG_DIR"} {
		if options.Environment[kept] == "" {
			t.Fatalf("user variable %s was dropped", kept)
		}
	}
}

func TestRuntimeDiscoveryOptionsRejectsInvalidInputs(t *testing.T) {
	if _, err := RuntimeDiscoveryOptions(RuntimeDiscoveryRequest{
		Runtimes: []string{"unknown"},
	}); err == nil {
		t.Fatal("expected error for unknown runtime")
	}
	if _, err := RuntimeDiscoveryOptions(RuntimeDiscoveryRequest{
		ConfiguredPaths:      map[string]string{"codex": "relative/codex"},
		RequireAbsolutePaths: true,
	}); err == nil {
		t.Fatal("expected error for relative configured path when RequireAbsolutePaths is true")
	}
	if _, err := RuntimeDiscoveryOptions(RuntimeDiscoveryRequest{
		TempBase: "relative/tmp",
	}); err == nil {
		t.Fatal("expected error for relative TempBase")
	}
}

func TestRuntimeDiscoveryOptionsForwardsTempBase(t *testing.T) {
	tempBase := filepath.Join(t.TempDir(), "operation-tmp")
	options, err := RuntimeDiscoveryOptions(RuntimeDiscoveryRequest{
		TempBase: tempBase,
	})
	if err != nil {
		t.Fatalf("RuntimeDiscoveryOptions failed: %v", err)
	}
	if options.TempBase != tempBase {
		t.Fatalf("TempBase = %q, want %q", options.TempBase, tempBase)
	}
}

func TestRuntimeDiscoveryOptionsForwardsBundledPaths(t *testing.T) {
	bundledPi := filepath.Join(t.TempDir(), "bin", "pi")
	options, err := RuntimeDiscoveryOptions(RuntimeDiscoveryRequest{
		BundledPaths: map[string]string{"pi": bundledPi},
		Runtimes:     []string{"pi"},
	})
	if err != nil {
		t.Fatalf("RuntimeDiscoveryOptions failed: %v", err)
	}
	if options.BundledPaths["pi"] != bundledPi {
		t.Fatalf("BundledPaths[pi] = %q, want %q", options.BundledPaths["pi"], bundledPi)
	}

	defaultOptions, err := RuntimeDiscoveryOptions(RuntimeDiscoveryRequest{
		Runtimes: []string{"pi"},
	})
	if err != nil {
		t.Fatalf("RuntimeDiscoveryOptions without bundled paths failed: %v", err)
	}
	if len(defaultOptions.BundledPaths) != 0 {
		t.Fatalf("BundledPaths = %v, want empty", defaultOptions.BundledPaths)
	}
}

func TestSelectedRuntimePathSupportsAllBuiltinsAndCustomIDs(t *testing.T) {
	dir := t.TempDir()
	env := map[string]string{
		"LINGER_CODEX_PATH":       filepath.Join(dir, "codex"),
		"LINGER_CLAUDE_PATH":      filepath.Join(dir, "claude"),
		"LINGER_PI_PATH":          filepath.Join(dir, "pi"),
		"LINGER_ANTIGRAVITY_PATH": filepath.Join(dir, "agy"),
		"LINGER_OPENCODE_PATH":    filepath.Join(dir, "opencode"),
		"LINGER_MY_ACP_2_PATH":    filepath.Join(dir, "my-acp"),
	}
	cases := []struct {
		id   string
		want string
	}{
		{id: "codex", want: env["LINGER_CODEX_PATH"]},
		{id: "claude", want: env["LINGER_CLAUDE_PATH"]},
		{id: "pi", want: env["LINGER_PI_PATH"]},
		{id: "antigravity", want: env["LINGER_ANTIGRAVITY_PATH"]},
		{id: "opencode", want: env["LINGER_OPENCODE_PATH"]},
		{id: "my-acp-2", want: env["LINGER_MY_ACP_2_PATH"]},
		{id: "my_acp_2", want: env["LINGER_MY_ACP_2_PATH"]},
		{id: "", want: ""},
		{id: "UPPER", want: ""},
		{id: "../evil", want: ""},
	}
	for _, tc := range cases {
		if got := SelectedRuntimePath(env, tc.id); got != tc.want {
			t.Errorf("SelectedRuntimePath(%q) = %q, want %q", tc.id, got, tc.want)
		}
	}
}

func TestRuntimeDiscoveryOptionsResolvesAntigravityPathFromEnv(t *testing.T) {
	absAgy := filepath.Join(t.TempDir(), "agy")
	options, err := RuntimeDiscoveryOptions(RuntimeDiscoveryRequest{
		Environment: map[string]string{
			"HOME":                    t.TempDir(),
			"PATH":                    "/usr/bin:/bin",
			"LINGER_ANTIGRAVITY_PATH": absAgy,
		},
		Runtimes:             []string{"antigravity"},
		RequireAbsolutePaths: true,
	})
	if err != nil {
		t.Fatalf("RuntimeDiscoveryOptions failed: %v", err)
	}
	if options.ConfiguredPaths["antigravity"] != absAgy {
		t.Fatalf("antigravity path = %q, want %q", options.ConfiguredPaths["antigravity"], absAgy)
	}
	if _, leaked := options.Environment["LINGER_ANTIGRAVITY_PATH"]; leaked {
		t.Fatal("LINGER_ANTIGRAVITY_PATH leaked into RuntimeEnvironment")
	}
}

func TestRuntimeDiscoveryOptionsLoadsCustomHarnessesAndResolvesEnvPaths(t *testing.T) {
	harnessDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(harnessDir, "opencode.json"), []byte(`{
		"id": "opencode",
		"name": "OpenCode",
		"protocol": "acp",
		"command": "opencode",
		"args": ["acp"],
		"quirks": {"cancelAsNotification": true}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(harnessDir, "broken.json"), []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	absOpencode := filepath.Join(t.TempDir(), "opencode")
	options, err := RuntimeDiscoveryOptions(RuntimeDiscoveryRequest{
		Environment: map[string]string{
			"HOME":                 t.TempDir(),
			"PATH":                 "/usr/bin:/bin",
			"LINGER_HARNESS_DIR":   harnessDir,
			"LINGER_OPENCODE_PATH": absOpencode,
		},
		Runtimes:             []string{"opencode"},
		RequireAbsolutePaths: true,
	})
	if err != nil {
		t.Fatalf("RuntimeDiscoveryOptions with custom harness failed: %v", err)
	}
	if len(options.CustomHarnesses) != 1 || options.CustomHarnesses[0].ID != "opencode" {
		t.Fatalf("CustomHarnesses = %+v, want [opencode]", options.CustomHarnesses)
	}
	if options.ConfiguredPaths["opencode"] != absOpencode {
		t.Fatalf("ConfiguredPaths[opencode] = %q, want %q", options.ConfiguredPaths["opencode"], absOpencode)
	}
	for _, forbidden := range []string{"LINGER_HARNESS_DIR", "LINGER_OPENCODE_PATH"} {
		if _, leaked := options.Environment[forbidden]; leaked {
			t.Fatalf("%s leaked into RuntimeEnvironment", forbidden)
		}
	}
}
