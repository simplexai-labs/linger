package native

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"

	localworkspace "github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/workspace"
)

const (
	claudeDisableNonessentialTrafficKey = "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"
	claudeGitBashPathKey                = "CLAUDE_CODE_GIT_BASH_PATH"
	gitConfigNoSystemKey                = "GIT_CONFIG_NOSYSTEM"
	gitConfigSystemKey                  = "GIT_CONFIG_SYSTEM"
)

// ClaudeEnvironment returns a copy of env with
// CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 set unless the caller already
// configured it, suppressing Claude Code's periodic /api/hello connectivity
// checks against local gateways without mutating env. On Windows, when
// CLAUDE_CODE_GIT_BASH_PATH targets a Git installation whose system
// etc/gitconfig configures helper-selector, it also sets GIT_CONFIG_NOSYSTEM=1
// unless GIT_CONFIG_NOSYSTEM or GIT_CONFIG_SYSTEM is already set.
func ClaudeEnvironment(env map[string]string) map[string]string {
	return claudeEnvironmentForOS(env, runtime.GOOS)
}

func claudeEnvironmentForOS(env map[string]string, goos string) map[string]string {
	cloned := maps.Clone(env)
	if cloned == nil {
		cloned = make(map[string]string, 1)
	}
	if !hasEnvKey(cloned, claudeDisableNonessentialTrafficKey) {
		cloned[claudeDisableNonessentialTrafficKey] = "1"
	}
	if goos == "windows" &&
		!hasEnvKey(cloned, gitConfigNoSystemKey) &&
		!hasEnvKey(cloned, gitConfigSystemKey) {
		if gitBashPath := lookupEnvKeyFold(cloned, claudeGitBashPathKey); gitBashPath != "" &&
			localworkspace.GitInstallUsesCredentialHelperSelector(gitBashPath) {
			cloned[gitConfigNoSystemKey] = "1"
		}
	}
	return cloned
}

// AntigravityEnvironment copies env without parent sessions or Gemini routing overrides.
func AntigravityEnvironment(env map[string]string) map[string]string {
	out := maps.Clone(env)
	maps.DeleteFunc(out, func(key, _ string) bool { return antigravityExcludedKey(key) })
	return out
}

func antigravityExcludedKey(key string) bool {
	switch strings.ToUpper(key) {
	case "GOOGLE_GEMINI_BASE_URL", "GEMINI_BASE_URL", "GEMINI_API_BASE_URL", "GEMINI_MODEL":
		return true
	}
	return parentAgentSessionKey(key)
}

func antigravityInvocation(inv Invocation) Invocation {
	base := inv.Env
	if base == nil {
		base = os.Environ()
	}
	inv.Env = make([]string, 0, len(base))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if !antigravityExcludedKey(key) {
			inv.Env = append(inv.Env, entry)
		}
	}
	return inv
}

// claudeInvocation returns a copy of inv whose child environment applies
// ClaudeEnvironment's defaults without mutating inv.Env.
func claudeInvocation(inv Invocation) Invocation {
	return claudeInvocationForOS(inv, runtime.GOOS)
}

func claudeInvocationForOS(inv Invocation, goos string) Invocation {
	out := inv
	out.Leading = slices.Clone(inv.Leading)
	var base []string
	if inv.Env == nil {
		base = os.Environ()
	} else {
		base = slices.Clone(inv.Env)
	}
	if !hasEnvEntry(base, claudeDisableNonessentialTrafficKey) {
		base = append(base, claudeDisableNonessentialTrafficKey+"=1")
	}
	if goos == "windows" &&
		!hasEnvEntry(base, gitConfigNoSystemKey) &&
		!hasEnvEntry(base, gitConfigSystemKey) {
		if gitBashPath := lookupEnvEntryFold(base, claudeGitBashPathKey); gitBashPath != "" &&
			localworkspace.GitInstallUsesCredentialHelperSelector(gitBashPath) {
			base = append(base, gitConfigNoSystemKey+"=1")
		}
	}
	out.Env = base
	return out
}

func hasEnvKey(env map[string]string, name string) bool {
	for key := range env {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

func lookupEnvKeyFold(env map[string]string, name string) string {
	if value, ok := env[name]; ok {
		return strings.TrimSpace(value)
	}
	var matched []string
	for key := range env {
		if strings.EqualFold(key, name) {
			matched = append(matched, key)
		}
	}
	if len(matched) == 0 {
		return ""
	}
	sort.Strings(matched)
	return strings.TrimSpace(env[matched[0]])
}

func hasEnvEntry(entries []string, name string) bool {
	for _, entry := range entries {
		if key, _, ok := strings.Cut(entry, "="); ok && strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

func lookupEnvEntryFold(entries []string, name string) string {
	for i := len(entries) - 1; i >= 0; i-- {
		if key, value, ok := strings.Cut(entries[i], "="); ok && key == name {
			return strings.TrimSpace(value)
		}
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if key, value, ok := strings.Cut(entries[i], "="); ok && strings.EqualFold(key, name) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// Keys a parent Claude Code session sets about itself. A child must not
// inherit them, or it would identify as that session.
var claudeSessionKeys = []string{
	"CLAUDECODE",
	"CLAUDE_CODE_ENTRYPOINT",
	"CLAUDE_CODE_EXECPATH",
	"CLAUDE_CODE_SESSION_ID",
	"CLAUDE_CODE_SSE_PORT",
}

// childEnvironment renders Profile.Env for a provider process. It never
// consults the Daemon's own environment, which carries Daemon secrets.
func childEnvironment(env map[string]string) []string {
	kept := make(map[string]string, len(env))
	for key, value := range env {
		if !parentAgentSessionKey(key) && !strings.EqualFold(key, piWarmupEnvKey) {
			kept[key] = value
		}
	}
	return renderEnvironment(kept)
}

func parentAgentSessionKey(key string) bool {
	upper := strings.ToUpper(key)
	if strings.HasPrefix(upper, "ANTIGRAVITY_") || strings.HasPrefix(upper, "CLAUDECODE_") {
		return true
	}
	for _, reserved := range claudeSessionKeys {
		if upper == reserved {
			return true
		}
	}
	return false
}

// profileInvocation is the invocation of a provider process: the profile's
// program, optional wrapper arguments, and the filtered child environment.
func profileInvocation(program string, leading []string, env map[string]string) Invocation {
	invocation := NewInvocation(program, leading)
	invocation.Env = childEnvironment(env)
	return invocation
}

// mcpNamespace is the MCP set an Operation runs with. The Daemon owns the MCP
// namespace of every Operation, so no set means the empty set, never the
// CLI's own servers: a prepare and the Run that adopts it always match.
func mcpNamespace(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(`{"mcpServers":{}}`)
	}
	return raw
}
