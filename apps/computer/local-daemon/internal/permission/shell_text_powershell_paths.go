package permission

import (
	"os"
	"path"
	"path/filepath"
	"strings"
)

// IsWindowsPowerShell51Env reports whether a Windows process environment lacks
// pwsh.exe on PATH and therefore falls back to Windows PowerShell 5.1. When
// multiple case-insensitive PATH entries appear, the last entry wins.
func IsWindowsPowerShell51Env(environ []string) bool {
	var pathVal string
	for _, entry := range environ {
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			continue
		}
		if strings.EqualFold(entry[:eq], "PATH") {
			pathVal = entry[eq+1:]
		}
	}
	return isWindowsPowerShell51Path(pathVal)
}

// IsWindowsPowerShell51Map reports whether an environment map lacks pwsh.exe
// on PATH and therefore falls back to Windows PowerShell 5.1. When env is nil
// or does not specify a PATH key, it falls back to the current process
// environment.
func IsWindowsPowerShell51Map(env map[string]string) bool {
	if env != nil {
		if v, ok := env["PATH"]; ok {
			return isWindowsPowerShell51Path(v)
		}
		if v, ok := env["Path"]; ok {
			return isWindowsPowerShell51Path(v)
		}
		var matchKey string
		found := false
		for k := range env {
			if strings.EqualFold(k, "PATH") && (!found || k < matchKey) {
				matchKey = k
				found = true
			}
		}
		if found {
			return isWindowsPowerShell51Path(env[matchKey])
		}
	}
	return IsWindowsPowerShell51Env(os.Environ())
}

func isWindowsPowerShell51Path(pathVal string) bool {
	if strings.TrimSpace(pathVal) == "" {
		return true
	}
	for _, dir := range filepath.SplitList(pathVal) {
		cleaned := strings.Trim(strings.TrimSpace(dir), `"`)
		if cleaned == "" {
			continue
		}
		if info, err := os.Stat(filepath.Join(cleaned, "pwsh.exe")); err == nil && !info.IsDir() {
			return false
		}
	}
	return true
}

type psGuardState struct {
	cwd   windowsFindTargetKind
	stack []windowsFindTargetKind
}

func applyPowerShellLocationChange(tokens []psToken, state *psGuardState) {
	cmd, args, ok := powerShellCommandHead(tokens)
	if !ok {
		return
	}
	switch cmd {
	case "pop-location", "popd":
		if len(state.stack) > 0 {
			state.cwd = state.stack[len(state.stack)-1]
			state.stack = state.stack[:len(state.stack)-1]
		}
		return
	case "set-location", "sl", "cd", "chdir", "push-location", "pushd":
	default:
		return
	}
	isPush := cmd == "push-location" || cmd == "pushd"
	var target *psToken
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok.isBare(")") || tok.isBare(",") {
			continue
		}
		if !tok.isQuoted() && strings.HasPrefix(tok.text, "-") {
			flag, inlineVal, hasInline := splitPSParam(tok.text)
			switch {
			case isPSFlagPrefix(flag, "-path", 2) || isPSFlagPrefix(flag, "-literalpath", 3) || flag == "-lp" || flag == "-pspath":
				vals, last := consumePSParamValues(args, i, inlineVal, hasInline)
				if len(vals) > 0 {
					v := vals[0]
					target = &v
				}
				i = last
			case isPSFlagPrefix(flag, "-stackname", 2):
				_, last := consumePSParamValues(args, i, inlineVal, hasInline)
				i = last
			}
			continue
		}
		vals, last := consumePSValueList(args, i)
		if target == nil && len(vals) > 0 {
			v := vals[0]
			target = &v
		}
		i = last
	}
	if target == nil {
		return
	}
	if isPush {
		state.stack = append(state.stack, state.cwd)
	}
	state.cwd = classifyPowerShellPathToken(*target, state.cwd)
}

func classifyCmdPath(raw string, cwd windowsFindTargetKind) windowsFindTargetKind {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return cwd
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "%userprofile%") {
		rest := trimmed[len("%userprofile%"):]
		if rest == "" {
			return windowsFindTargetHome
		}
		if rest[0] == '\\' || rest[0] == '/' {
			return classifyRelativeDepthFromHome(stripTrailingWildcardSegment(rest))
		}
		return windowsFindTargetSafe
	}
	return classifyPowerShellPathToken(psToken{text: trimmed, kind: psTokenBare}, cwd)
}

func classifyPowerShellPathToken(tok psToken, cwd windowsFindTargetKind) windowsFindTargetKind {
	raw := tok.text
	if raw == "" {
		return windowsFindTargetSafe
	}
	// Strip PowerShell FileSystem provider prefix such as FileSystem::C:\.
	if idx := strings.Index(raw, "::"); idx > 0 {
		prov := strings.ToLower(raw[:idx])
		if prov == "filesystem" || strings.HasSuffix(prov, `\filesystem`) {
			raw = raw[idx+2:]
		}
	}
	if raw == "" {
		return windowsFindTargetSafe
	}
	// PowerShell's FileSystem provider expands ~ even inside single quotes.
	if raw == "~" {
		return windowsFindTargetHome
	}
	if strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, `~\`) {
		return classifyRelativeDepthFromHome(stripTrailingWildcardSegment(raw[1:]))
	}
	// PowerShell expands variables in bare words and double quotes, not single quotes.
	if !tok.isSingleQuoted() {
		if target, ok := classifyPowerShellHomeVarPath(raw); ok {
			return target
		}
		if target, ok := classifyPowerShellUsersVarPath(raw); ok {
			return target
		}
	}
	stripped := stripTrailingWildcardSegment(raw)
	// Handle bare drive with wildcard such as C:*.
	if len(raw) >= 3 && isASCIILetter(raw[0]) && raw[1] == ':' && strings.ContainsAny(raw[2:], "*?") && !strings.ContainsAny(raw[2:], `/\`) {
		return windowsFindTargetRoot
	}
	if stripped == "" {
		return cwd
	}
	if target := classifyLiteralWindowsPath(stripped); target != windowsFindTargetSafe {
		return target
	}
	// Handle drive-root-relative Windows paths such as \Users or \Users\Alice
	// (excluding UNC shares starting with \\).
	slashed := strings.ReplaceAll(stripped, `\`, "/")
	if strings.HasPrefix(slashed, "/") && !strings.HasPrefix(slashed, "//") {
		if cleaned := strings.TrimPrefix(path.Clean(slashed), "/"); cleaned != "" {
			if target := classifyAfterDrivePath(cleaned); target != windowsFindTargetSafe {
				return target
			}
		}
	}
	if !isRelativeWindowsGitBashPath(stripped) {
		return windowsFindTargetSafe
	}
	return resolveRelativePathFromTarget(stripped, cwd)
}

func classifyPowerShellHomeVarPath(raw string) (windowsFindTargetKind, bool) {
	lower := strings.ToLower(raw)
	for _, prefix := range []string{"$home", "${home}", "$env:userprofile", "${env:userprofile}"} {
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		rest := raw[len(prefix):]
		if rest == "" {
			return windowsFindTargetHome, true
		}
		if rest[0] == '/' || rest[0] == '\\' {
			return classifyRelativeDepthFromHome(stripTrailingWildcardSegment(rest)), true
		}
	}
	return windowsFindTargetSafe, false
}

func classifyPowerShellUsersVarPath(raw string) (windowsFindTargetKind, bool) {
	slashed := strings.ReplaceAll(raw, `\`, "/")
	afterDrive, ok := splitWindowsDrivePath(slashed)
	if !ok {
		if !strings.HasPrefix(slashed, "/") || strings.HasPrefix(slashed, "//") {
			return windowsFindTargetSafe, false
		}
		afterDrive = strings.TrimPrefix(path.Clean(slashed), "/")
	}
	parts := strings.Split(afterDrive, "/")
	if len(parts) < 2 || !strings.EqualFold(parts[0], "users") {
		return windowsFindTargetSafe, false
	}
	userSeg := strings.ToLower(parts[1])
	if userSeg != "$env:username" && userSeg != "${env:username}" && userSeg != "$env:user" && userSeg != "${env:user}" {
		return windowsFindTargetSafe, false
	}
	if len(parts) == 2 {
		return windowsFindTargetHome, true
	}
	rest := "/" + strings.Join(parts[2:], "/")
	return classifyRelativeDepthFromHome(stripTrailingWildcardSegment(rest)), true
}
