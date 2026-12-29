package workspace

import (
	"fmt"
	"strings"
)

// CodexShellEnvArgs returns the Codex `-c` overrides that apply default shell
// environment settings (PYTHONUTF8=1) even when the user's config.toml
// restricts shell_environment_policy inheritance. When configuredInConfig is
// true (config.toml already sets PYTHONUTF8 under shell_environment_policy.set),
// no override is emitted so config.toml remains authoritative. Any explicit
// PYTHONUTF8 in environment (matched case-insensitively) is preserved instead
// of forcing "1".
func CodexShellEnvArgs(environment map[string]string, configuredInConfig bool) []string {
	if configuredInConfig {
		return nil
	}
	if value, ok := lookupEnvFold(environment, "PYTHONUTF8"); ok {
		if value == "" {
			return nil
		}
		return []string{"-c", "shell_environment_policy.set.PYTHONUTF8=" + tomlString(value)}
	}
	return []string{"-c", `shell_environment_policy.set.PYTHONUTF8="1"`}
}

func lookupEnvFold(environment map[string]string, name string) (string, bool) {
	if value, ok := environment[name]; ok {
		return value, true
	}
	for key, value := range environment {
		if strings.EqualFold(key, name) {
			return value, true
		}
	}
	return "", false
}

// CodexContextCLIArgs returns the Codex `-c` overrides that expose the
// persistent CLI profile location to provider shells. TeamHub business
// credentials remain in the private profile token file, never in provider
// config or argv. The task home's config.toml is not touched: rewriting it
// dropped the daemon's managed-block markers and produced duplicate keys (#249).
func CodexContextCLIArgs(environment map[string]string) []string {
	if environment["TEAMHUB_CONFIG"] == "" {
		return nil
	}
	var args []string
	for _, name := range []string{"TEAMHUB_CONFIG", "TEAMHUB_PROFILE", "LINGER_WEB_ACCESS_CONFIG", "WSLENV", "PATH", "LINGER_CLI_NODE_PATH"} {
		if environment[name] == "" {
			continue
		}
		args = append(args, "-c", "shell_environment_policy.set."+name+"="+tomlString(environment[name]))
	}
	return args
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
