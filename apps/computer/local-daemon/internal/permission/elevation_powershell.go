package permission

import "strings"

// PowerShellPrivilegeElevationMessage tells the Agent why direct Windows UAC
// elevation was blocked in PowerShell.
const PowerShellPrivilegeElevationMessage = "PRIVILEGED_SHELL_BLOCKED: this command did not run. Direct UAC elevation (Start-Process -Verb RunAs, ProcessStartInfo Verb=runas, runas, or sudo) triggers a Secure Desktop prompt that cannot be controlled remotely. Prefer userspace alternatives first (./agent, user-writable folders). If administrator privilege is genuinely unavoidable on Windows, ask the user to complete it directly on their computer."

// PowerShellPrivilegeElevation reports whether a PowerShell command attempts
// Windows UAC / administrator elevation via Start-Process -Verb RunAs (including
// colon syntax and module-qualified cmdlets), ProcessStartInfo Verb='runas'
// (property assignment or hashtable literal), runas/sudo/gsudo in command
// position, nested subexpressions, or nested powershell -Command / positional
// calls. Quoted prose and here-strings are never flagged.
func PowerShellPrivilegeElevation(command string) bool {
	return powerShellPrivilegeElevation(command, 0)
}

func powerShellPrivilegeElevation(command string, depth int) bool {
	if depth > 4 || strings.TrimSpace(command) == "" {
		return false
	}
	return powerShellPrivilegeElevationFromScan(scanPowerShellSegments(command), depth)
}

func powerShellPrivilegeElevationFromScan(scan psScanResult, depth int) bool {
	if depth > 4 {
		return false
	}
	inHashtable := false
	for _, seg := range scan.segments {
		if psSegmentHasElevation(seg, &inHashtable, depth) {
			return true
		}
	}
	return false
}

func psSegmentHasElevation(seg psSegment, inHashtable *bool, depth int) bool {
	if psTokensHaveElevation(seg.tokens, inHashtable, depth) {
		return true
	}
	// Inspect unescaped subexpressions captured directly during double-quote
	// scanning (ignoring backtick-escaped `$(...)` literal prose).
	for _, dq := range seg.doubleQuotes {
		for _, sub := range dq.subexprs {
			if powerShellPrivilegeElevation(sub, depth+1) {
				return true
			}
		}
	}
	return false
}

func psTokensHaveElevation(tokens []psToken, inHashtable *bool, depth int) bool {
	if len(tokens) == 0 {
		return false
	}
	if cmd, args, ok := powerShellCommandHead(tokens); ok {
		base := normalizeExecBase(cmd)
		switch base {
		case "runas", "sudo", "gsudo":
			return true
		case "start-process", "saps", "start":
			if psStartProcessHasRunAsVerb(args) {
				return true
			}
		case "powershell", "pwsh":
			rawArgs, quoted := psTokenTextsAndQuotes(args)
			if sub := extractPowerShellCLICommand(rawArgs, quoted); sub != "" && powerShellPrivilegeElevation(sub, depth+1) {
				return true
			}
		case "cmd":
			rawArgs, _ := psTokenTextsAndQuotes(args)
			if sub := extractCmdCLICommand(rawArgs); sub != "" &&
				(powerShellPrivilegeElevation(sub, depth+1) || systemPrivilegeElevation(sub, depth+1)) {
				return true
			}
		}
	}

	if psTokensHaveRunAsVerbAssignment(tokens, inHashtable) {
		return true
	}

	return anyPSNestedGroup(tokens, func(inner []psToken) bool {
		nestedHT := false
		return psTokensHaveElevation(inner, &nestedHT, depth)
	})
}

func psTokenTextsAndQuotes(tokens []psToken) ([]string, []bool) {
	texts := make([]string, len(tokens))
	quoted := make([]bool, len(tokens))
	for i, tok := range tokens {
		texts[i] = tok.text
		quoted[i] = tok.isQuoted()
	}
	return texts, quoted
}

func extractCmdCLICommand(args []string) string {
	for i := 0; i < len(args); i++ {
		lower := strings.ToLower(strings.TrimSpace(args[i]))
		if (lower == "/c" || lower == "/k") && i+1 < len(args) {
			return strings.Join(args[i+1:], " ")
		}
	}
	return ""
}

func isPowerShellOptionTakingValue(flag string) bool {
	return isPSFlagPrefix(flag, "-windowstyle", 2) ||
		isPSFlagPrefix(flag, "-executionpolicy", 3) ||
		isPSFlagPrefix(flag, "-ep", 3) ||
		isPSFlagPrefix(flag, "-inputformat", 3) ||
		isPSFlagPrefix(flag, "-if", 3) ||
		isPSFlagPrefix(flag, "-outputformat", 3) ||
		isPSFlagPrefix(flag, "-of", 3) ||
		isPSFlagPrefix(flag, "-version", 2) ||
		isPSFlagPrefix(flag, "-configurationname", 4) ||
		isPSFlagPrefix(flag, "-custompipename", 4) ||
		isPSFlagPrefix(flag, "-workingdirectory", 3) ||
		isPSFlagPrefix(flag, "-wd", 3) ||
		isPSFlagPrefix(flag, "-settingsfile", 4) ||
		isPSFlagPrefix(flag, "-encodedcommand", 2) ||
		isPSFlagPrefix(flag, "-ec", 3)
}

// extractPowerShellCLICommand resolves the script passed to `powershell` or
// `pwsh` via `-Command` / `-c` or a positional command operand (ignoring
// `-File` invocations). Optional `quoted` marks tokens that were quoted in
// PowerShell so they are treated as positional operands rather than flags.
func extractPowerShellCLICommand(args []string, quoted []bool) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		isQuoted := i < len(quoted) && quoted[i]
		if isQuoted || !strings.HasPrefix(arg, "-") || arg == "-" {
			return strings.Join(args[i:], " ")
		}
		if arg == "--" {
			if i+1 < len(args) {
				return strings.Join(args[i+1:], " ")
			}
			return ""
		}
		flag, inlineVal, hasInline := splitPSParam(arg)
		if isPSFlagPrefix(flag, "-file", 2) {
			return ""
		}
		if isPSFlagPrefix(flag, "-command", 2) {
			if hasInline && inlineVal != "" {
				return inlineVal
			}
			if i+1 < len(args) {
				return strings.Join(args[i+1:], " ")
			}
			return ""
		}
		if !hasInline && isPowerShellOptionTakingValue(flag) {
			i++
		}
	}
	return ""
}

func psStartProcessHasRunAsVerb(args []psToken) bool {
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok.isQuoted() || !strings.HasPrefix(tok.text, "-") || tok.text == "-" {
			continue
		}
		flag, inlineVal, hasInline := splitPSParam(tok.text)
		if !isPSFlagPrefix(flag, "-verb", 2) {
			continue
		}
		if hasInline {
			if strings.EqualFold(strings.Trim(strings.TrimSpace(inlineVal), `'"`), "runas") {
				return true
			}
			continue
		}
		if i+1 < len(args) && strings.EqualFold(strings.TrimSpace(args[i+1].text), "runas") {
			return true
		}
	}
	return false
}

func psNormalizeVerbRHS(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "}")
	return strings.Trim(trimmed, `'"`)
}

func psIsVerbLHS(lhs string, inHashtable bool) bool {
	return strings.HasSuffix(lhs, ".verb") || (inHashtable && lhs == "verb")
}

// psTokensHaveRunAsVerbAssignment detects unquoted `.Verb = 'runas'` property
// assignments and `@{ ... Verb = 'runas' ... }` ProcessStartInfo hashtable
// literals (across all `=` spacing forms) while ignoring quoted string arguments.
func psTokensHaveRunAsVerbAssignment(tokens []psToken, inHashtable *bool) bool {
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.isQuoted() {
			continue
		}
		text := tok.text
		lower := strings.ToLower(text)

		if strings.Contains(text, "@{") {
			*inHashtable = true
			if idx := strings.LastIndex(lower, "@{"); idx >= 0 {
				after := strings.TrimSpace(lower[idx+2:])
				if psInlineVerbRunAs(after) {
					return true
				}
				if after == "verb=" && i+1 < len(tokens) {
					if strings.EqualFold(psNormalizeVerbRHS(tokens[i+1].text), "runas") {
						return true
					}
				}
				if after == "verb" && psTrailingEqualsRunAs(tokens, i+1) {
					return true
				}
			}
		}

		if eqIdx := strings.IndexByte(lower, '='); eqIdx > 0 {
			lhs := strings.TrimSpace(lower[:eqIdx])
			rhsPart := strings.TrimSpace(lower[eqIdx+1:])
			if psIsVerbLHS(lhs, *inHashtable) {
				if rhsPart != "" {
					if strings.EqualFold(psNormalizeVerbRHS(rhsPart), "runas") {
						return true
					}
				} else if i+1 < len(tokens) {
					if strings.EqualFold(psNormalizeVerbRHS(tokens[i+1].text), "runas") {
						return true
					}
				}
			}
		}

		if psIsVerbLHS(lower, *inHashtable) && psTrailingEqualsRunAs(tokens, i+1) {
			return true
		}

		if strings.Contains(text, "}") {
			*inHashtable = false
		}
	}
	return false
}

func psTrailingEqualsRunAs(tokens []psToken, nextIdx int) bool {
	if nextIdx >= len(tokens) {
		return false
	}
	next := tokens[nextIdx]
	if next.isBare("=") {
		return nextIdx+1 < len(tokens) && strings.EqualFold(psNormalizeVerbRHS(tokens[nextIdx+1].text), "runas")
	}
	if !next.isQuoted() && strings.HasPrefix(next.text, "=") {
		return strings.EqualFold(psNormalizeVerbRHS(next.text[1:]), "runas")
	}
	return false
}

func psInlineVerbRunAs(fragment string) bool {
	eqIdx := strings.IndexByte(fragment, '=')
	if eqIdx <= 0 {
		return false
	}
	lhs := strings.TrimSpace(fragment[:eqIdx])
	rhs := psNormalizeVerbRHS(fragment[eqIdx+1:])
	return lhs == "verb" && strings.EqualFold(rhs, "runas")
}
