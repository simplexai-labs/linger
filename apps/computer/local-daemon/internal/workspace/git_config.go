package workspace

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
)

const maxGitConfigInspectBytes = 256 * 1024

var (
	gitConfigSectionPattern      = regexp.MustCompile(`^\[\s*([^\s\]"]+)(?:\s+"[^"]*")?\s*\](?:\s*[#;].*)?$`)
	gitCredentialSelectorPattern = regexp.MustCompile(`(?i)^helper\s*=\s*(?:"helper-selector"|helper-selector)(?:\s*[#;].*)?$`)
	gitInstallSelectorCache      sync.Map
)

// GitInstallUsesCredentialHelperSelector reports whether the first existing
// system etc/gitconfig adjacent to exePath configures Git for Windows's GUI
// credential helper-selector, which spawns a blocking Win32 dialog on HTTP 401
// even when GIT_TERMINAL_PROMPT=0 and GCM_INTERACTIVE=never. It fails open
// (false) when no system gitconfig exists or cannot be read. Results are
// memoized per cleaned path so startup warms the lookup once and per-turn
// provider launches incur no filesystem I/O.
func GitInstallUsesCredentialHelperSelector(exePath string) bool {
	trimmed := strings.TrimSpace(exePath)
	if trimmed == "" {
		return false
	}
	key := filepath.Clean(trimmed)
	if cached, ok := gitInstallSelectorCache.Load(key); ok {
		return cached.(bool)
	}
	usesSelector := gitInstallUsesCredentialHelperSelectorUncached(key)
	gitInstallSelectorCache.Store(key, usesSelector)
	return usesSelector
}

func gitInstallUsesCredentialHelperSelectorUncached(exePath string) bool {
	dir := filepath.Dir(exePath)
	first := filepath.Join(dir, "..", "etc", "gitconfig")
	second := filepath.Join(dir, "..", "..", "etc", "gitconfig")
	candidates := []string{first}
	if second != first {
		candidates = append(candidates, second)
	}
	for _, candidate := range candidates {
		file, err := os.Open(candidate)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return false
		}
		info, statErr := file.Stat()
		if statErr != nil || !info.Mode().IsRegular() {
			_ = file.Close()
			if statErr == nil && info.IsDir() {
				continue
			}
			return false
		}
		content, readErr := io.ReadAll(io.LimitReader(file, maxGitConfigInspectBytes))
		_ = file.Close()
		if readErr != nil {
			return false
		}
		return gitConfigUsesCredentialHelperSelector(string(content))
	}
	return false
}

func gitConfigUsesCredentialHelperSelector(content string) bool {
	content = strings.TrimPrefix(content, "\uFEFF")
	inCredential := false
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if section := gitConfigSectionPattern.FindStringSubmatch(line); section != nil {
			inCredential = strings.EqualFold(section[1], "credential")
			continue
		}
		if inCredential && gitCredentialSelectorPattern.MatchString(line) {
			return true
		}
	}
	return false
}

// ResolveFirstWindowsGitOnPath returns the first existing regular git.exe
// resolved from env's PATH (case-insensitively), or "" if none is present.
func ResolveFirstWindowsGitOnPath(env map[string]string) string {
	return resolveFirstWindowsGitOnPathWithStat(env, isRegularGitFile)
}

func isRegularGitFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func resolveFirstWindowsGitOnPathWithStat(env map[string]string, exists func(string) bool) string {
	pathValue := lookupCodexEnv(env, "PATH", true)
	if strings.TrimSpace(pathValue) == "" {
		return ""
	}
	sep := ";"
	trimmedFirst := strings.TrimLeft(strings.TrimSpace(pathValue), `"`)
	if runtime.GOOS != "windows" &&
		!strings.Contains(pathValue, ";") &&
		strings.Contains(pathValue, ":") &&
		!strings.Contains(pathValue, `\`) &&
		!(len(trimmedFirst) >= 2 && trimmedFirst[1] == ':') {
		sep = ":"
	}
	for _, entry := range strings.Split(pathValue, sep) {
		dir := strings.Trim(strings.TrimSpace(entry), `"`)
		if dir == "" {
			continue
		}
		candidate := joinWindowsPathEntry(dir, "git.exe")
		if exists(candidate) {
			return candidate
		}
	}
	return ""
}

func joinWindowsPathEntry(dir, name string) string {
	if filepath.Separator != '\\' && strings.Contains(dir, `\`) {
		return strings.TrimRight(dir, `\/`) + `\` + name
	}
	return filepath.Join(dir, name)
}
