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

func TestCodexContextCLIArgsForwardWindowsAgentDefaultsWhenSet(t *testing.T) {
	withDefaults := codexContextCLIArgsForOS(map[string]string{
		"TEAMHUB_CONFIG":      `C:\work\.teamhub\cli\config.json`,
		"TEAMHUB_PROFILE":     "runtime",
		"PYTHONUTF8":          "1",
		"PYTHONIOENCODING":    "utf-8",
		"GIT_TERMINAL_PROMPT": "0",
		"GCM_INTERACTIVE":     "never",
		"GIT_PAGER":           "cat",
		"PAGER":               "cat",
		"PIP_NO_INPUT":        "1",
		"GH_PROMPT_DISABLED":  "1",
	}, "windows")
	want := []string{
		"-c", `shell_environment_policy.set.TEAMHUB_CONFIG="C:\\work\\.teamhub\\cli\\config.json"`,
		"-c", `shell_environment_policy.set.TEAMHUB_PROFILE="runtime"`,
		"-c", `shell_environment_policy.set.PYTHONUTF8="1"`,
		"-c", `shell_environment_policy.set.PYTHONIOENCODING="utf-8"`,
		"-c", `shell_environment_policy.set.GIT_TERMINAL_PROMPT="0"`,
		"-c", `shell_environment_policy.set.GCM_INTERACTIVE="never"`,
		"-c", `shell_environment_policy.set.GIT_PAGER="cat"`,
		"-c", `shell_environment_policy.set.PAGER="cat"`,
		"-c", `shell_environment_policy.set.PIP_NO_INPUT="1"`,
		"-c", `shell_environment_policy.set.GH_PROMPT_DISABLED="1"`,
	}
	if !slices.Equal(withDefaults, want) {
		t.Fatalf("with Windows defaults = %q, want %q", withDefaults, want)
	}
	if len(WindowsAgentDefaultEnv) != 8 {
		t.Fatalf("len(WindowsAgentDefaultEnv) = %d, want 8", len(WindowsAgentDefaultEnv))
	}
	withDefaultsJoined := strings.Join(withDefaults, " ")
	for _, entry := range WindowsAgentDefaultEnv {
		wantEntry := "shell_environment_policy.set." + entry.Key + "=" + tomlString(entry.Value)
		if !strings.Contains(withDefaultsJoined, wantEntry) {
			t.Fatalf("WindowsAgentDefaultEnv entry %+v missing from %q", entry, withDefaults)
		}
	}

	// Lowercase overrides preserved by withWindowsAgentDefaults are forwarded
	// under their canonical uppercase names without trimming whitespace, while
	// exact uppercase keys take precedence over lowercase variants.
	withCaseOverrides := codexContextCLIArgsForOS(map[string]string{
		"TEAMHUB_CONFIG": `C:\work\.teamhub\cli\config.json`,
		"pythonutf8":     "0",
		"git_pager":      " less ",
		"PAGER":          "more",
		"pager":          "less",
	}, "windows")
	wantCaseOverrides := []string{
		"-c", `shell_environment_policy.set.TEAMHUB_CONFIG="C:\\work\\.teamhub\\cli\\config.json"`,
		"-c", `shell_environment_policy.set.PYTHONUTF8="0"`,
		"-c", `shell_environment_policy.set.GIT_PAGER=" less "`,
		"-c", `shell_environment_policy.set.PAGER="more"`,
	}
	if !slices.Equal(withCaseOverrides, wantCaseOverrides) {
		t.Fatalf("with Windows case overrides = %q, want %q", withCaseOverrides, wantCaseOverrides)
	}

	withoutDefaults := codexContextCLIArgsForOS(map[string]string{
		"TEAMHUB_CONFIG":      "/private/runtime/teamhub/config.json",
		"TEAMHUB_PROFILE":     "runtime",
		"PYTHONUTF8":          "",
		"GIT_TERMINAL_PROMPT": "",
	}, "windows")
	joined := strings.Join(withoutDefaults, " ")
	for _, entry := range WindowsAgentDefaultEnv {
		if strings.Contains(joined, entry.Key) {
			t.Fatalf("absent/empty %s was emitted: %q", entry.Key, withoutDefaults)
		}
	}
}

func TestCodexContextCLIArgsOmitWindowsAgentDefaultsOnNonWindows(t *testing.T) {
	env := map[string]string{
		"TEAMHUB_CONFIG":      "/private/runtime/teamhub/config.json",
		"TEAMHUB_PROFILE":     "runtime",
		"PATH":                "/trusted/cli:/bin",
		"PYTHONUTF8":          "1",
		"PYTHONIOENCODING":    "utf-8",
		"GIT_TERMINAL_PROMPT": "0",
		"GCM_INTERACTIVE":     "never",
		"GIT_PAGER":           "less",
		"PAGER":               "less",
		"PIP_NO_INPUT":        "1",
		"GH_PROMPT_DISABLED":  "1",
	}
	want := []string{
		"-c", `shell_environment_policy.set.TEAMHUB_CONFIG="/private/runtime/teamhub/config.json"`,
		"-c", `shell_environment_policy.set.TEAMHUB_PROFILE="runtime"`,
		"-c", `shell_environment_policy.set.PATH="/trusted/cli:/bin"`,
	}
	for _, goos := range []string{"darwin", "linux"} {
		got := codexContextCLIArgsForOS(env, goos)
		if !slices.Equal(got, want) {
			t.Fatalf("codexContextCLIArgsForOS(%s) = %q, want %q", goos, got, want)
		}
	}
}

func TestCodexContextCLIArgsForwardWindowsAgentDefaultsWithoutTeamHubConfig(t *testing.T) {
	env := map[string]string{
		"TEAMHUB_PROFILE":     "runtime",
		"PATH":                `C:\cli;C:\Windows`,
		"PYTHONUTF8":          "1",
		"PYTHONIOENCODING":    "utf-8",
		"GIT_TERMINAL_PROMPT": "0",
		"GCM_INTERACTIVE":     "never",
		"GIT_PAGER":           "cat",
		"PAGER":               "cat",
		"PIP_NO_INPUT":        "1",
		"GH_PROMPT_DISABLED":  "1",
	}
	gotWindows := codexContextCLIArgsForOS(env, "windows")
	wantWindows := []string{
		"-c", `shell_environment_policy.set.PYTHONUTF8="1"`,
		"-c", `shell_environment_policy.set.PYTHONIOENCODING="utf-8"`,
		"-c", `shell_environment_policy.set.GIT_TERMINAL_PROMPT="0"`,
		"-c", `shell_environment_policy.set.GCM_INTERACTIVE="never"`,
		"-c", `shell_environment_policy.set.GIT_PAGER="cat"`,
		"-c", `shell_environment_policy.set.PAGER="cat"`,
		"-c", `shell_environment_policy.set.PIP_NO_INPUT="1"`,
		"-c", `shell_environment_policy.set.GH_PROMPT_DISABLED="1"`,
	}
	if !slices.Equal(gotWindows, wantWindows) {
		t.Fatalf("codexContextCLIArgsForOS(windows without TEAMHUB_CONFIG) = %q, want %q", gotWindows, wantWindows)
	}
	if gotLinux := codexContextCLIArgsForOS(env, "linux"); gotLinux != nil {
		t.Fatalf("codexContextCLIArgsForOS(linux without TEAMHUB_CONFIG) = %q, want nil", gotLinux)
	}
}

func TestCodexContextCLIArgsForwardGitConfigNoSystemOnWindowsOnly(t *testing.T) {
	withUpper := codexContextCLIArgsForOS(map[string]string{
		"TEAMHUB_CONFIG":      `C:\work\.teamhub\cli\config.json`,
		"GIT_CONFIG_NOSYSTEM": "1",
	}, "windows")
	wantUpper := []string{
		"-c", `shell_environment_policy.set.TEAMHUB_CONFIG="C:\\work\\.teamhub\\cli\\config.json"`,
		"-c", `shell_environment_policy.set.GIT_CONFIG_NOSYSTEM="1"`,
	}
	if !slices.Equal(withUpper, wantUpper) {
		t.Fatalf("windows uppercase GIT_CONFIG_NOSYSTEM = %q, want %q", withUpper, wantUpper)
	}

	withLower := codexContextCLIArgsForOS(map[string]string{
		"git_config_nosystem": "1",
	}, "windows")
	wantLower := []string{
		"-c", `shell_environment_policy.set.GIT_CONFIG_NOSYSTEM="1"`,
	}
	if !slices.Equal(withLower, wantLower) {
		t.Fatalf("windows lowercase git_config_nosystem = %q, want %q", withLower, wantLower)
	}

	whenAbsent := codexContextCLIArgsForOS(map[string]string{
		"TEAMHUB_CONFIG":      `C:\work\.teamhub\cli\config.json`,
		"GIT_CONFIG_NOSYSTEM": "",
	}, "windows")
	wantAbsent := []string{
		"-c", `shell_environment_policy.set.TEAMHUB_CONFIG="C:\\work\\.teamhub\\cli\\config.json"`,
	}
	if !slices.Equal(whenAbsent, wantAbsent) {
		t.Fatalf("windows empty GIT_CONFIG_NOSYSTEM = %q, want %q", whenAbsent, wantAbsent)
	}

	for _, goos := range []string{"linux", "darwin"} {
		got := codexContextCLIArgsForOS(map[string]string{
			"TEAMHUB_CONFIG":      "/private/runtime/teamhub/config.json",
			"GIT_CONFIG_NOSYSTEM": "1",
		}, goos)
		want := []string{
			"-c", `shell_environment_policy.set.TEAMHUB_CONFIG="/private/runtime/teamhub/config.json"`,
		}
		if !slices.Equal(got, want) {
			t.Fatalf("codexContextCLIArgsForOS(%s) = %q, want %q", goos, got, want)
		}
	}
}
