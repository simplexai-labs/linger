package workspace

import (
	"fmt"
	"runtime"
	"sort"
	"strings"
)

// EnvDefault pairs a canonical environment variable name with its default value.
type EnvDefault struct {
	Key   string
	Value string
}

// WindowsAgentDefaultEnv lists the default-if-absent Windows environment
// variables applied to provider runs and forwarded to Codex so Python stays
// UTF-8 and Git, pip, and gh do not block on interactive prompts or pagers.
var WindowsAgentDefaultEnv = []EnvDefault{
	{Key: "PYTHONUTF8", Value: "1"},
	{Key: "PYTHONIOENCODING", Value: "utf-8"},
	{Key: "GIT_TERMINAL_PROMPT", Value: "0"},
	{Key: "GCM_INTERACTIVE", Value: "never"},
	{Key: "GIT_PAGER", Value: "cat"},
	{Key: "PAGER", Value: "cat"},
	{Key: "PIP_NO_INPUT", Value: "1"},
	{Key: "GH_PROMPT_DISABLED", Value: "1"},
}

var codexCrossPlatformEnvKeys = []string{
	"TEAMHUB_CONFIG",
	"TEAMHUB_PROFILE",
	"LINGER_WEB_ACCESS_CONFIG",
	"WSLENV",
	"PATH",
	"LINGER_CLI_NODE_PATH",
}

// CodexContextCLIArgs returns the Codex `-c` overrides that expose the
// persistent CLI profile location to provider shells. TeamHub business
// credentials remain in the private profile token file, never in provider
// config or argv. The task home's config.toml is not touched: rewriting it
// dropped the daemon's managed-block markers and produced duplicate keys (#249).
func CodexContextCLIArgs(environment map[string]string) []string {
	return codexContextCLIArgsForOS(environment, runtime.GOOS)
}

func codexContextCLIArgsForOS(environment map[string]string, goos string) []string {
	caseInsensitive := goos == "windows"
	var args []string
	appendKey := func(name string) {
		value := lookupCodexEnv(environment, name, caseInsensitive)
		if value == "" {
			return
		}
		args = append(args, "-c", "shell_environment_policy.set."+name+"="+tomlString(value))
	}
	if lookupCodexEnv(environment, "TEAMHUB_CONFIG", caseInsensitive) != "" {
		for _, name := range codexCrossPlatformEnvKeys {
			appendKey(name)
		}
	}
	if goos == "windows" {
		for _, entry := range WindowsAgentDefaultEnv {
			appendKey(entry.Key)
		}
		appendKey("GIT_CONFIG_NOSYSTEM")
	}
	return args
}

func lookupCodexEnv(environment map[string]string, name string, caseInsensitive bool) string {
	if value, ok := environment[name]; ok {
		return value
	}
	if !caseInsensitive {
		return ""
	}
	var matched []string
	for key := range environment {
		if strings.EqualFold(key, name) {
			matched = append(matched, key)
		}
	}
	if len(matched) == 0 {
		return ""
	}
	sort.Strings(matched)
	return environment[matched[0]]
}

// tomlString renders s as a TOML basic string, escaping quotes, backslashes and
// control characters, so it is safe as the value of a Codex `-c key=value`.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
