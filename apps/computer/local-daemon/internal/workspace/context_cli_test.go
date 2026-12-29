package workspace

import (
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestCodexContextCLIArgsExposePersistentProfileWithoutBusinessCredential(t *testing.T) {
	env := map[string]string{"TEAMHUB_CONFIG": "/private/runtime/teamhub/config.json", "TEAMHUB_PROFILE": "runtime", "PATH": "/trusted/cli:/bin", "UPSTREAM_TOKEN": "private-service-token", "TEAMHUB_TOKEN": "business"}
	args := CodexContextCLIArgs(env)
	want := []string{
		"-c", `shell_environment_policy.set.TEAMHUB_CONFIG="/private/runtime/teamhub/config.json"`,
		"-c", `shell_environment_policy.set.TEAMHUB_PROFILE="runtime"`,
		"-c", `shell_environment_policy.set.PATH="/trusted/cli:/bin"`,
	}
	if !slices.Equal(args, want) {
		t.Fatalf("args = %q, want %q", args, want)
	}
	if strings.Contains(strings.Join(args, " "), "private-service-token") || strings.Contains(strings.Join(args, " "), "business") {
		t.Fatalf("credential leaked into argv: %q", args)
	}
}

func TestCodexContextCLIArgsOmitWithoutProfile(t *testing.T) {
	for _, env := range []map[string]string{nil, {"PATH": "/bin", "TEAMHUB_PROFILE": "runtime"}} {
		if args := CodexContextCLIArgs(env); args != nil {
			t.Fatalf("args = %q, want none", args)
		}
	}
}

func TestCodexContextCLIArgsEscapeSpecialCharacters(t *testing.T) {
	value := "/p ath/\"quoted\"=a\\b\nline\t'single' é"
	args := CodexContextCLIArgs(map[string]string{"TEAMHUB_CONFIG": value})
	if len(args) != 2 || strings.ContainsAny(args[1], "\n\t") {
		t.Fatalf("argv must be a single line: %q", args)
	}
	// Codex parses the part after the first `=` as a TOML value.
	_, literal, _ := strings.Cut(args[1], "=")
	var parsed struct {
		V string `toml:"v"`
	}
	if err := toml.Unmarshal([]byte("v = "+literal), &parsed); err != nil || parsed.V != value {
		t.Fatalf("round trip = %q, %v, want %q", parsed.V, err, value)
	}
}

func TestCodexContextCLIArgsForwardCLINodePathWhenSet(t *testing.T) {
	withNode := CodexContextCLIArgs(map[string]string{
		"TEAMHUB_CONFIG":       "/private/runtime/teamhub/config.json",
		"TEAMHUB_PROFILE":      "runtime",
		"PATH":                 "/trusted/cli:/bin",
		"LINGER_CLI_NODE_PATH": "/Applications/Linger.app/Contents/MacOS/Linger",
	})
	wantWithNode := []string{
		"-c", `shell_environment_policy.set.TEAMHUB_CONFIG="/private/runtime/teamhub/config.json"`,
		"-c", `shell_environment_policy.set.TEAMHUB_PROFILE="runtime"`,
		"-c", `shell_environment_policy.set.PATH="/trusted/cli:/bin"`,
		"-c", `shell_environment_policy.set.LINGER_CLI_NODE_PATH="/Applications/Linger.app/Contents/MacOS/Linger"`,
	}
	if !slices.Equal(withNode, wantWithNode) {
		t.Fatalf("args with LINGER_CLI_NODE_PATH = %q, want %q", withNode, wantWithNode)
	}

	withoutNode := CodexContextCLIArgs(map[string]string{
		"TEAMHUB_CONFIG":       "/private/runtime/teamhub/config.json",
		"TEAMHUB_PROFILE":      "runtime",
		"PATH":                 "/trusted/cli:/bin",
		"LINGER_CLI_NODE_PATH": "",
	})
	wantWithoutNode := wantWithNode[:6]
	if !slices.Equal(withoutNode, wantWithoutNode) {
		t.Fatalf("args with empty LINGER_CLI_NODE_PATH = %q, want %q", withoutNode, wantWithoutNode)
	}
}

func TestCodexContextCLIArgsForwardWSLENVWhenSet(t *testing.T) {
	withWSLENV := CodexContextCLIArgs(map[string]string{
		"TEAMHUB_CONFIG":  `C:\work\.teamhub\cli\config.json`,
		"TEAMHUB_PROFILE": "runtime",
		"WSLENV":          "FOO/u:TEAMHUB_CONFIG/p:TEAMHUB_PROFILE",
		"PATH":            `C:\cli;C:\Windows`,
	})
	want := []string{
		"-c", `shell_environment_policy.set.TEAMHUB_CONFIG="C:\\work\\.teamhub\\cli\\config.json"`,
		"-c", `shell_environment_policy.set.TEAMHUB_PROFILE="runtime"`,
		"-c", `shell_environment_policy.set.WSLENV="FOO/u:TEAMHUB_CONFIG/p:TEAMHUB_PROFILE"`,
		"-c", `shell_environment_policy.set.PATH="C:\\cli;C:\\Windows"`,
	}
	if !slices.Equal(withWSLENV, want) {
		t.Fatalf("with WSLENV = %q, want %q", withWSLENV, want)
	}
	withoutWSLENV := CodexContextCLIArgs(map[string]string{
		"TEAMHUB_CONFIG":  "/private/config.json",
		"TEAMHUB_PROFILE": "runtime",
	})
	if strings.Contains(strings.Join(withoutWSLENV, " "), "WSLENV") {
		t.Fatalf("empty WSLENV was emitted: %q", withoutWSLENV)
	}
}

func TestCodexContextCLIArgsForwardWebAccessConfigWhenSet(t *testing.T) {
	withConfig := CodexContextCLIArgs(map[string]string{
		"TEAMHUB_CONFIG":           "/private/runtime/teamhub/config.json",
		"TEAMHUB_PROFILE":          "runtime",
		"LINGER_WEB_ACCESS_CONFIG": "/private/runtime/web-access.json",
		"PATH":                     "/trusted/cli:/bin",
	})
	want := []string{
		"-c", `shell_environment_policy.set.TEAMHUB_CONFIG="/private/runtime/teamhub/config.json"`,
		"-c", `shell_environment_policy.set.TEAMHUB_PROFILE="runtime"`,
		"-c", `shell_environment_policy.set.LINGER_WEB_ACCESS_CONFIG="/private/runtime/web-access.json"`,
		"-c", `shell_environment_policy.set.PATH="/trusted/cli:/bin"`,
	}
	if !slices.Equal(withConfig, want) {
		t.Fatalf("with LINGER_WEB_ACCESS_CONFIG = %q, want %q", withConfig, want)
	}
}

func TestCodexShellEnvArgsDefaultAndPreservesOverrides(t *testing.T) {
	wantDefault := []string{"-c", `shell_environment_policy.set.PYTHONUTF8="1"`}
	for _, env := range []map[string]string{nil, {}, {"PATH": "/bin"}} {
		if got := CodexShellEnvArgs(env, false); !slices.Equal(got, wantDefault) {
			t.Fatalf("CodexShellEnvArgs(%v, false) = %q, want %q", env, got, wantDefault)
		}
	}

	wantZero := []string{"-c", `shell_environment_policy.set.PYTHONUTF8="0"`}
	if got := CodexShellEnvArgs(map[string]string{"PYTHONUTF8": "0"}, false); !slices.Equal(got, wantZero) {
		t.Fatalf("explicit PYTHONUTF8=0 = %q, want %q", got, wantZero)
	}
	if got := CodexShellEnvArgs(map[string]string{"pythonutf8": "0"}, false); !slices.Equal(got, wantZero) {
		t.Fatalf("case-insensitive pythonutf8=0 = %q, want %q", got, wantZero)
	}
	if got := CodexShellEnvArgs(map[string]string{"PYTHONUTF8": "0", "pythonutf8": "1"}, false); !slices.Equal(got, wantZero) {
		t.Fatalf("exact key precedence = %q, want %q", got, wantZero)
	}
	if got := CodexShellEnvArgs(map[string]string{"PYTHONUTF8": ""}, false); got != nil {
		t.Fatalf("explicit empty PYTHONUTF8 = %q, want nil", got)
	}
	if got := CodexShellEnvArgs(map[string]string{"PATH": "/bin"}, true); got != nil {
		t.Fatalf("configuredInConfig=true = %q, want nil", got)
	}
	if got := CodexShellEnvArgs(map[string]string{"PYTHONUTF8": "0"}, true); got != nil {
		t.Fatalf("configuredInConfig=true with env override = %q, want nil", got)
	}
}
