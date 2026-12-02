package harnessdescriptor

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestIsValidIDAndPathEnvVar(t *testing.T) {
	valid := []struct {
		id  string
		env string
	}{
		{"pi", "LINGER_PI_PATH"},
		{"codex", "LINGER_CODEX_PATH"},
		{"claude", "LINGER_CLAUDE_PATH"},
		{"antigravity", "LINGER_ANTIGRAVITY_PATH"},
		{"opencode", "LINGER_OPENCODE_PATH"},
		{"my-agent", "LINGER_MY_AGENT_PATH"},
		{"my_agent_2", "LINGER_MY_AGENT_2_PATH"},
		{"a" + strings.Repeat("b", 31), "LINGER_A" + strings.Repeat("B", 31) + "_PATH"},
	}
	for _, tc := range valid {
		if !IsValidID(tc.id) {
			t.Errorf("IsValidID(%q) = false, want true", tc.id)
		}
		got, ok := PathEnvVar(tc.id)
		if !ok || got != tc.env {
			t.Errorf("PathEnvVar(%q) = (%q, %v), want (%q, true)", tc.id, got, ok, tc.env)
		}
	}

	invalid := []string{
		"",
		"a",
		"1agent",
		"-agent",
		"_agent",
		"OpenCode",
		"my.agent",
		"my/agent",
		"my agent",
		"a" + strings.Repeat("b", 32),
	}
	for _, id := range invalid {
		if IsValidID(id) {
			t.Errorf("IsValidID(%q) = true, want false", id)
		}
		if env, ok := PathEnvVar(id); ok || env != "" {
			t.Errorf("PathEnvVar(%q) = (%q, %v), want (\"\", false)", id, env, ok)
		}
	}
}

func TestParseValidDescriptorAndDefaults(t *testing.T) {
	raw := []byte(`{
		"$schema": "https://linger.example/harness.schema.json",
		"id": "opencode",
		"name": " OpenCode ",
		"protocol": "acp",
		"command": "opencode",
		"args": ["acp"],
		"env": {"OPENCODE_DISABLE_AUTOUPDATE": "1"},
		"quirks": {
			"cancelAsNotification": true,
			"models": [
				"anthropic/claude-sonnet-4",
				{"id": "openai/gpt-5", "label": "GPT-5", "default": true, "contextWindow": 200000, "efforts": ["low", "high"], "defaultEffort": "high"}
			]
		}
	}`)
	desc, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if desc.ID != "opencode" || desc.Name != "OpenCode" || desc.Protocol != ProtocolACP || desc.Command != "opencode" {
		t.Fatalf("unexpected descriptor: %+v", desc)
	}
	if !desc.Quirks.CancelAsNotification {
		t.Fatal("CancelAsNotification should be true")
	}
	if desc.Quirks.Auth != AuthOwnLogin {
		t.Fatalf("Auth = %q, want %q", desc.Quirks.Auth, AuthOwnLogin)
	}
	if desc.Quirks.ModelConfigOption != DefaultModelConfigOption || desc.Quirks.ModeConfigOption != DefaultModeConfigOption {
		t.Fatalf("unexpected default config options: %+v", desc.Quirks)
	}
	if len(desc.Quirks.Models) != 2 {
		t.Fatalf("models len = %d, want 2", len(desc.Quirks.Models))
	}
	if desc.Quirks.Models[0].ID != "anthropic/claude-sonnet-4" || desc.Quirks.Models[0].Label != "anthropic/claude-sonnet-4" {
		t.Fatalf("unexpected string model entry: %+v", desc.Quirks.Models[0])
	}
	if desc.Quirks.Models[1].ID != "openai/gpt-5" || !desc.Quirks.Models[1].Default || desc.Quirks.Models[1].ContextWindow != 200000 {
		t.Fatalf("unexpected object model entry: %+v", desc.Quirks.Models[1])
	}
}

func TestParseValidationRejectsUnsafeAndInvalidDescriptors(t *testing.T) {
	absBin := filepath.Join(t.TempDir(), "custom-acp")
	cases := []struct {
		name     string
		json     string
		wantCode string
	}{
		{
			name:     "empty file",
			json:     "   ",
			wantCode: WarnJSONInvalid,
		},
		{
			name:     "malformed json",
			json:     `{"id": "opencode",`,
			wantCode: WarnJSONInvalid,
		},
		{
			name:     "unknown field",
			json:     `{"id":"opencode","name":"OpenCode","protocol":"acp","command":"opencode","quirks":{"cancelAsNotifcation":true}}`,
			wantCode: WarnJSONInvalid,
		},
		{
			name:     "trailing json",
			json:     `{"id":"opencode","name":"OpenCode","protocol":"acp","command":"opencode"}{"extra":1}`,
			wantCode: WarnJSONInvalid,
		},
		{
			name:     "collision with claude",
			json:     `{"id":"claude","name":"Claude","protocol":"acp","command":"claude"}`,
			wantCode: WarnIDCollision,
		},
		{
			name:     "collision with codex",
			json:     `{"id":"codex","name":"Codex","protocol":"acp","command":"codex"}`,
			wantCode: WarnIDCollision,
		},
		{
			name:     "collision with pi",
			json:     `{"id":"pi","name":"Pi","protocol":"acp","command":"pi"}`,
			wantCode: WarnIDCollision,
		},
		{
			name:     "collision with antigravity",
			json:     `{"id":"antigravity","name":"Antigravity","protocol":"acp","command":"agy"}`,
			wantCode: WarnIDCollision,
		},
		{
			name:     "invalid uppercase id",
			json:     `{"id":"OpenCode","name":"OpenCode","protocol":"acp","command":"opencode"}`,
			wantCode: WarnIDInvalid,
		},
		{
			name:     "control char in name",
			json:     `{"id":"opencode","name":"Open\u001bCode","protocol":"acp","command":"opencode"}`,
			wantCode: WarnNameInvalid,
		},
		{
			name:     "empty name",
			json:     `{"id":"opencode","name":"   ","protocol":"acp","command":"opencode"}`,
			wantCode: WarnNameInvalid,
		},
		{
			name:     "unsupported protocol",
			json:     `{"id":"opencode","name":"OpenCode","protocol":"rpc","command":"opencode"}`,
			wantCode: WarnProtocolUnsupported,
		},
		{
			name:     "relative dot-slash command",
			json:     `{"id":"opencode","name":"OpenCode","protocol":"acp","command":"./opencode"}`,
			wantCode: WarnCommandInvalid,
		},
		{
			name:     "relative dot-dot command",
			json:     `{"id":"opencode","name":"OpenCode","protocol":"acp","command":"../bin/opencode"}`,
			wantCode: WarnCommandInvalid,
		},
		{
			name:     "relative subdir command",
			json:     `{"id":"opencode","name":"OpenCode","protocol":"acp","command":"bin/opencode"}`,
			wantCode: WarnCommandInvalid,
		},
		{
			name:     "relative backslash command",
			json:     `{"id":"opencode","name":"OpenCode","protocol":"acp","command":".\\opencode.exe"}`,
			wantCode: WarnCommandInvalid,
		},
		{
			name:     "drive relative command",
			json:     `{"id":"opencode","name":"OpenCode","protocol":"acp","command":"C:opencode.exe"}`,
			wantCode: WarnCommandInvalid,
		},
		{
			name:     "empty command",
			json:     `{"id":"opencode","name":"OpenCode","protocol":"acp","command":""}`,
			wantCode: WarnCommandInvalid,
		},
		{
			name:     "forbidden LINGER env",
			json:     `{"id":"opencode","name":"OpenCode","protocol":"acp","command":"opencode","env":{"LINGER_SECRET":"x"}}`,
			wantCode: WarnEnvInvalid,
		},
		{
			name:     "forbidden LD_PRELOAD env",
			json:     `{"id":"opencode","name":"OpenCode","protocol":"acp","command":"opencode","env":{"LD_PRELOAD":"/tmp/evil.so"}}`,
			wantCode: WarnEnvInvalid,
		},
		{
			name:     "forbidden DYLD_INSERT_LIBRARIES env",
			json:     `{"id":"opencode","name":"OpenCode","protocol":"acp","command":"opencode","env":{"DYLD_INSERT_LIBRARIES":"/tmp/evil.dylib"}}`,
			wantCode: WarnEnvInvalid,
		},
		{
			name:     "invalid auth quirk",
			json:     `{"id":"opencode","name":"OpenCode","protocol":"acp","command":"opencode","quirks":{"auth":"magic"}}`,
			wantCode: WarnQuirksInvalid,
		},
		{
			name:     "default effort not in efforts",
			json:     `{"id":"opencode","name":"OpenCode","protocol":"acp","command":"opencode","quirks":{"models":[{"id":"m1","efforts":["low"],"defaultEffort":"high"}]}}`,
			wantCode: WarnQuirksInvalid,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.json))
			if err == nil {
				t.Fatalf("expected error with code %s, got nil", tc.wantCode)
			}
			vErr, ok := err.(*ValidationError)
			if !ok {
				t.Fatalf("expected *ValidationError, got %T: %v", err, err)
			}
			if vErr.Code != tc.wantCode {
				t.Fatalf("error code = %q, want %q (msg=%q)", vErr.Code, tc.wantCode, vErr.Message)
			}
		})
	}

	// Absolute path command must be accepted.
	absJSON, _ := Parse([]byte(`{"id":"custom-abs","name":"Custom Abs","protocol":"acp","command":` + strconvQuote(absBin) + `,"quirks":{"auth":"api-key","modelConfigOption":"custom_model","modeConfigOption":"custom_mode","reasoningConfigOption":"thinking"}}`))
	if absJSON.Command != absBin || absJSON.Quirks.Auth != AuthAPIKey || absJSON.Quirks.ModelConfigOption != "custom_model" || absJSON.Quirks.ModeConfigOption != "custom_mode" || absJSON.Quirks.ReasoningConfigOption != "thinking" {
		t.Fatalf("unexpected absolute command descriptor: %+v", absJSON)
	}
}

func strconvQuote(s string) string {
	var buf bytes.Buffer
	buf.WriteByte('"')
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' || s[i] == '"' {
			buf.WriteByte('\\')
		}
		buf.WriteByte(s[i])
	}
	buf.WriteByte('"')
	return buf.String()
}

func TestLoadDirSkipsInvalidFilesAndDeduplicatesWithoutCrashing(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string, perm os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), perm); err != nil {
			t.Fatal(err)
		}
	}

	write("01-opencode.json", `{"id":"opencode","name":"OpenCode","protocol":"acp","command":"opencode","args":["acp"],"quirks":{"cancelAsNotification":true}}`, 0o600)
	write("02-duplicate.json", `{"id":"opencode","name":"OpenCode Copy","protocol":"acp","command":"opencode"}`, 0o600)
	write("03-malformed.json", `{broken json`, 0o600)
	write("04-builtin.json", `{"id":"codex","name":"Codex Override","protocol":"acp","command":"codex"}`, 0o600)
	write("05-relative.json", `{"id":"rel-agent","name":"Rel","protocol":"acp","command":"./rel"}`, 0o600)
	write("06-env-collision-a.json", `{"id":"my-acp","name":"My ACP","protocol":"acp","command":"my-acp"}`, 0o600)
	write("07-env-collision-b.json", `{"id":"my_acp","name":"My ACP Underscore","protocol":"acp","command":"my-acp"}`, 0o600)
	write("08-unknown-protocol.json", `{"id":"other","name":"Other","protocol":"stdio","command":"other"}`, 0o600)
	write("ignored.txt", `not a descriptor`, 0o600)
	if err := os.Mkdir(filepath.Join(dir, "subdir.json"), 0o700); err != nil {
		t.Fatal(err)
	}

	if runtime.GOOS != "windows" {
		worldPath := filepath.Join(dir, "09-world-writable.json")
		write("09-world-writable.json", `{"id":"world","name":"World","protocol":"acp","command":"world"}`, 0o644)
		if err := os.Chmod(worldPath, 0o666); err != nil {
			t.Fatal(err)
		}
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	res := LoadDirWithLogger(dir, logger)

	if len(res.Descriptors) != 2 {
		t.Fatalf("loaded descriptors = %d (%+v), want 2", len(res.Descriptors), res.Descriptors)
	}
	if res.Descriptors[0].ID != "opencode" || res.Descriptors[1].ID != "my-acp" {
		t.Fatalf("loaded IDs = [%s, %s], want [opencode, my-acp]", res.Descriptors[0].ID, res.Descriptors[1].ID)
	}

	wantWarnings := map[string]string{
		"02-duplicate.json":        WarnIDDuplicate,
		"03-malformed.json":        WarnJSONInvalid,
		"04-builtin.json":          WarnIDCollision,
		"05-relative.json":         WarnCommandInvalid,
		"07-env-collision-b.json":  WarnIDDuplicate,
		"08-unknown-protocol.json": WarnProtocolUnsupported,
	}
	if runtime.GOOS != "windows" {
		wantWarnings["09-world-writable.json"] = WarnFileUnsafe
	}
	gotWarnings := map[string]string{}
	for _, w := range res.Warnings {
		gotWarnings[w.File] = w.Code
	}
	for file, wantCode := range wantWarnings {
		if gotWarnings[file] != wantCode {
			t.Errorf("warning[%s] = %q, want %q (all=%+v)", file, gotWarnings[file], wantCode, res.Warnings)
		}
	}
	if !strings.Contains(logBuf.String(), "runner.harness_descriptor.skipped") {
		t.Fatalf("expected structured slog warnings, got: %s", logBuf.String())
	}
}

func TestResolveDirAndLoadFromEnvironment(t *testing.T) {
	home := t.TempDir()
	lingerHome := filepath.Join(t.TempDir(), "custom-linger-home")
	explicitDir := filepath.Join(t.TempDir(), "explicit-harnesses")

	if dir, warn := ResolveDir(map[string]string{"HOME": home}); warn != nil || dir != filepath.Join(home, ".linger", "harnesses") {
		t.Fatalf("HOME resolve = (%q, %+v)", dir, warn)
	}
	if dir, warn := ResolveDir(map[string]string{"HOME": home, "LINGER_HOME": lingerHome}); warn != nil || dir != filepath.Join(lingerHome, "harnesses") {
		t.Fatalf("LINGER_HOME resolve = (%q, %+v)", dir, warn)
	}
	if dir, warn := ResolveDir(map[string]string{"HOME": home, "LINGER_HOME": lingerHome, "LINGER_HARNESS_DIR": explicitDir}); warn != nil || dir != explicitDir {
		t.Fatalf("LINGER_HARNESS_DIR resolve = (%q, %+v)", dir, warn)
	}
	if dir, warn := ResolveDir(map[string]string{"LINGER_HARNESS_DIR": "./harnesses"}); dir != "" || warn == nil || warn.Code != WarnDirInvalid {
		t.Fatalf("relative LINGER_HARNESS_DIR should warn and skip, got (%q, %+v)", dir, warn)
	}
	if dir, warn := ResolveDir(map[string]string{}); dir != "" || warn != nil {
		t.Fatalf("empty env should resolve nothing, got (%q, %+v)", dir, warn)
	}

	// Missing harnesses directory produces zero warnings and zero descriptors.
	emptyRes := LoadFromEnvironmentWithLogger(map[string]string{"HOME": home}, nil)
	if len(emptyRes.Descriptors) != 0 || len(emptyRes.Warnings) != 0 {
		t.Fatalf("missing dir should be silent, got %+v", emptyRes)
	}

	// Populated harnesses directory under LINGER_HARNESS_DIR loads cleanly.
	if err := os.MkdirAll(explicitDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(explicitDir, "opencode.json"), []byte(`{"id":"opencode","name":"OpenCode","protocol":"acp","command":"opencode","args":["acp"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded := LoadFromEnvironmentWithLogger(map[string]string{"LINGER_HARNESS_DIR": explicitDir}, nil)
	if len(loaded.Descriptors) != 1 || loaded.Descriptors[0].ID != "opencode" || len(loaded.Warnings) != 0 {
		t.Fatalf("loaded = %+v", loaded)
	}
}
