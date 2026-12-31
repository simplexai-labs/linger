package permission

import (
	"path"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// SystemPrivilegeElevationMessage tells the Agent why direct POSIX shell
// privilege elevation was blocked and directs it to userspace alternatives or
// asking the user directly on their computer.
const SystemPrivilegeElevationMessage = "PRIVILEGED_SHELL_BLOCKED: this command did not run. Direct osascript administrator prompts, sudo, pkexec, doas, and su hang or trigger blocked system authentication dialogs during remote control. Prefer userspace alternatives first (npm --prefix ./agent, uv --directory ./agent, ~/.local/bin or ./agent/bin, tar --no-same-owner, user LaunchAgents). If administrator privilege is genuinely unavoidable, ask the user to run the command directly on their computer."

var appleScriptAdminPrivileges = regexp.MustCompile(`(?i)\bwith\s+administrator\s+privileges\b`)

// SystemPrivilegeElevation reports whether a POSIX shell command directly
// invokes an interactive privilege-escalation tool (sudo, pkexec, doas, su,
// runas, gsudo) or an osascript administrator-privileges dialog. Prose inside
// arguments, comments, or non-osascript heredocs is not flagged.
func SystemPrivilegeElevation(command string) bool {
	return systemPrivilegeElevation(command, 0)
}

func systemPrivilegeElevation(command string, depth int) bool {
	if depth > 4 || strings.TrimSpace(command) == "" {
		return false
	}
	normalized := strings.ReplaceAll(command, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(normalized), "")
	if err != nil {
		return false
	}
	elevated := false
	syntax.Walk(file, func(node syntax.Node) bool {
		if elevated {
			return false
		}
		switch n := node.(type) {
		case *syntax.BinaryCmd:
			if (n.Op == syntax.Pipe || n.Op == syntax.PipeAll) && pipelineHasOsascriptElevation(n) {
				elevated = true
				return false
			}
		case *syntax.Stmt:
			if n == nil {
				return true
			}
			call, ok := n.Cmd.(*syntax.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			if posixCallTriggersElevation(n, call, depth) {
				elevated = true
				return false
			}
		}
		return true
	})
	return elevated
}

func pipelineHasOsascriptElevation(bin *syntax.BinaryCmd) bool {
	stages := pipelineStages(bin, nil)
	hasUpstreamAdminScript := false
	for _, stage := range stages {
		if stage == nil {
			continue
		}
		call, ok := stage.Cmd.(*syntax.CallExpr)
		if ok && len(call.Args) > 0 {
			words := posixWordsText(call.Args)
			execName, _, _ := unwrapPosixCall(words)
			if execName == "osascript" && hasUpstreamAdminScript {
				return true
			}
			for _, w := range words {
				if appleScriptAdminPrivileges.MatchString(w) {
					hasUpstreamAdminScript = true
					break
				}
			}
		}
		if !hasUpstreamAdminScript {
			for _, redir := range stage.Redirs {
				if text := posixRedirInputText(redir); text != "" && appleScriptAdminPrivileges.MatchString(text) {
					hasUpstreamAdminScript = true
					break
				}
			}
		}
	}
	return false
}

func posixCallTriggersElevation(stmt *syntax.Stmt, call *syntax.CallExpr, depth int) bool {
	words := posixWordsText(call.Args)
	execName, args, nestedSplitStrings := unwrapPosixCall(words)
	for _, splitCmd := range nestedSplitStrings {
		if systemPrivilegeElevation(splitCmd, depth+1) {
			return true
		}
	}
	if execName == "" {
		return false
	}
	if isPosixEscalator(execName) {
		return true
	}
	if execName == "osascript" {
		for _, arg := range args {
			if appleScriptAdminPrivileges.MatchString(arg) {
				return true
			}
		}
		for _, redir := range stmt.Redirs {
			if text := posixRedirInputText(redir); text != "" && appleScriptAdminPrivileges.MatchString(text) {
				return true
			}
		}
		return false
	}
	if isPosixSubshell(execName) {
		for _, script := range extractPosixDashCScripts(args) {
			if systemPrivilegeElevation(script, depth+1) {
				return true
			}
		}
		for _, redir := range stmt.Redirs {
			if text := posixRedirInputText(redir); text != "" && systemPrivilegeElevation(text, depth+1) {
				return true
			}
		}
		return false
	}
	if execName == "cmd" {
		if script := extractCmdCLICommand(args); script != "" {
			return powerShellPrivilegeElevation(script, depth+1) || systemPrivilegeElevation(script, depth+1)
		}
		return false
	}
	if execName == "powershell" || execName == "pwsh" {
		if script := extractPowerShellCLICommand(args, nil); script != "" {
			return powerShellPrivilegeElevation(script, depth+1)
		}
	}
	return false
}

func posixWordsText(args []*syntax.Word) []string {
	words := make([]string, len(args))
	for i, arg := range args {
		words[i] = posixWordText(arg)
	}
	return words
}

func posixRedirInputText(redir *syntax.Redirect) string {
	if redir == nil {
		return ""
	}
	if redir.Hdoc != nil {
		if isQuotedHeredocDelimiter(redir.Word) {
			return posixRawWordText(redir.Hdoc)
		}
		return posixWordTextMode(redir.Hdoc, true)
	}
	if redir.Op == syntax.WordHdoc && redir.Word != nil {
		return posixWordText(redir.Word)
	}
	return ""
}

func isQuotedHeredocDelimiter(word *syntax.Word) bool {
	if word == nil {
		return false
	}
	for _, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.SglQuoted, *syntax.DblQuoted:
			return true
		case *syntax.Lit:
			if strings.ContainsRune(p.Value, '\\') {
				return true
			}
		}
	}
	return false
}

func posixRawWordText(word *syntax.Word) string {
	if word == nil {
		return ""
	}
	var b strings.Builder
	for _, part := range word.Parts {
		if lit, ok := part.(*syntax.Lit); ok {
			b.WriteString(lit.Value)
		}
	}
	return b.String()
}

// posixWordText flattens literal, single-quoted, and double-quoted segments of
// a syntax.Word while unescaping bash backslash escapes (via
// writeUnescapedBashLit) without expanding runtime variables or subshells
// (which syntax.Walk visits independently as AST nodes).
func posixWordText(word *syntax.Word) string {
	return posixWordTextMode(word, false)
}

func posixWordTextMode(word *syntax.Word, doubleQuoted bool) string {
	if word == nil {
		return ""
	}
	var b strings.Builder
	for _, part := range word.Parts {
		appendPosixWordPart(&b, part, doubleQuoted)
	}
	return b.String()
}

func appendPosixWordPart(b *strings.Builder, part syntax.WordPart, doubleQuoted bool) {
	switch p := part.(type) {
	case *syntax.Lit:
		writeUnescapedBashLit(b, p.Value, doubleQuoted)
	case *syntax.SglQuoted:
		b.WriteString(p.Value)
	case *syntax.DblQuoted:
		for _, inner := range p.Parts {
			appendPosixWordPart(b, inner, true)
		}
	}
}

func normalizeExecBase(token string) string {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return ""
	}
	base := path.Base(strings.ReplaceAll(trimmed, `\`, "/"))
	base = strings.ToLower(base)
	return strings.TrimSuffix(base, ".exe")
}

// unwrapPosixCall strips common command wrappers (env, command, exec, nohup,
// time, nice, timeout, setsid, stdbuf) and captures any `env -S` split-string
// payloads for recursive inspection.
func unwrapPosixCall(words []string) (execName string, args []string, splitStrings []string) {
	i := 0
	for i < len(words) {
		for i < len(words) && isPosixEnvAssignmentToken(words[i]) {
			i++
		}
		if i >= len(words) {
			return "", nil, splitStrings
		}
		base := normalizeExecBase(words[i])
		switch base {
		case "env":
			i, splitStrings = skipEnvWrapperWords(words, i+1, splitStrings)
		case "command":
			var ok bool
			i, ok = skipCommandWrapperWords(words, i+1)
			if !ok {
				return "", nil, splitStrings
			}
		case "exec":
			i = skipExecWrapperWords(words, i+1)
		case "nohup":
			i++
			if i < len(words) && words[i] == "--" {
				i++
			}
		case "setsid", "time":
			i = skipFlagWords(words, i+1, nil)
		case "nice":
			i = skipFlagWords(words, i+1, map[string]bool{"-n": true, "--adjustment": true})
		case "timeout":
			i = skipFlagWords(words, i+1, map[string]bool{"-k": true, "-s": true, "--kill-after": true, "--signal": true})
			if i < len(words) {
				i++ // duration positional operand
			}
		case "stdbuf":
			i = skipFlagWords(words, i+1, map[string]bool{"-i": true, "-o": true, "-e": true})
		default:
			return base, words[i+1:], splitStrings
		}
	}
	return "", nil, splitStrings
}

func skipEnvWrapperWords(words []string, i int, splitStrings []string) (int, []string) {
	for i < len(words) {
		tok := words[i]
		if tok == "--" {
			return i + 1, splitStrings
		}
		if tok == "-" || isPosixEnvAssignmentToken(tok) {
			i++
			continue
		}
		if strings.HasPrefix(tok, "--") {
			if val, ok := strings.CutPrefix(tok, "--split-string="); ok {
				splitStrings = append(splitStrings, val)
				i++
				continue
			}
			switch tok {
			case "--split-string":
				if i+1 < len(words) {
					splitStrings = append(splitStrings, words[i+1])
				}
				i += 2
			case "--unset", "--chdir", "--argv0":
				i += 2
			default:
				i++
			}
			continue
		}
		if strings.HasPrefix(tok, "-") && len(tok) > 1 {
			flags := tok[1:]
			consumedNext := false
			for idx := 0; idx < len(flags); idx++ {
				switch flags[idx] {
				case 'S':
					if idx == len(flags)-1 {
						consumedNext = true
						if i+1 < len(words) {
							splitStrings = append(splitStrings, words[i+1])
						}
					} else {
						splitStrings = append(splitStrings, flags[idx+1:])
					}
					idx = len(flags)
				case 'u', 'C', 'P', 'a':
					if idx == len(flags)-1 {
						consumedNext = true
					}
					idx = len(flags)
				}
			}
			if consumedNext {
				i += 2
			} else {
				i++
			}
			continue
		}
		break
	}
	return i, splitStrings
}

func skipCommandWrapperWords(words []string, i int) (int, bool) {
	for i < len(words) && strings.HasPrefix(words[i], "-") && words[i] != "-" {
		tok := words[i]
		if tok == "--" {
			return i + 1, true
		}
		if strings.ContainsAny(tok[1:], "vV") {
			return i, false
		}
		i++
	}
	return i, true
}

func skipExecWrapperWords(words []string, i int) int {
	for i < len(words) && strings.HasPrefix(words[i], "-") && words[i] != "-" {
		tok := words[i]
		if tok == "--" {
			return i + 1
		}
		flags := tok[1:]
		if idx := strings.IndexByte(flags, 'a'); idx >= 0 && idx == len(flags)-1 {
			i += 2
			continue
		}
		i++
	}
	return i
}

func skipFlagWords(words []string, i int, valueFlags map[string]bool) int {
	for i < len(words) && strings.HasPrefix(words[i], "-") && words[i] != "-" {
		tok := words[i]
		if tok == "--" {
			return i + 1
		}
		if valueFlags[tok] {
			i += 2
			continue
		}
		i++
	}
	return i
}

func isPosixEscalator(base string) bool {
	switch base {
	case "sudo", "pkexec", "doas", "su", "runas", "gsudo":
		return true
	default:
		return false
	}
}

func isPosixSubshell(base string) bool {
	switch base {
	case "sh", "bash", "zsh", "dash", "ash", "ksh":
		return true
	default:
		return false
	}
}

// extractPosixDashCScripts extracts the command_string operand for invocations
// such as `bash -c 'sudo id'`, `sh -lc -- 'sudo id'`, or `bash -o pipefail -c 'sudo id'`.
func extractPosixDashCScripts(args []string) []string {
	sawC := false
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			if sawC && i+1 < len(args) {
				return []string{args[i+1]}
			}
			return nil
		}
		if (tok == "-o" || tok == "+o") && i+1 < len(args) {
			i++
			continue
		}
		if strings.HasPrefix(tok, "-") && len(tok) > 1 && !strings.HasPrefix(tok, "--") {
			if strings.ContainsRune(tok[1:], 'c') {
				sawC = true
			}
			continue
		}
		if strings.HasPrefix(tok, "+") && len(tok) > 1 || strings.HasPrefix(tok, "--") {
			continue
		}
		if sawC {
			return []string{tok}
		}
		return nil
	}
	return nil
}
