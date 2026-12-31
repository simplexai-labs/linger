package permission

import "strings"

// WindowsPowerShellRootTraversalMessage refuses a recursive PowerShell search
// across a drive root, Users directory, or user home root that can hang on
// large directory trees or self-referential NTFS junctions.
const WindowsPowerShellRootTraversalMessage = "Not run: recursive search across a drive root, Users directory, or user home root in PowerShell can hang on large trees or NTFS junctions (such as AppData\\Local\\Application Data). Scope the command to the current workspace or an explicit subdirectory (for example ./playground/<task> or ~/Downloads), or bound depth without -FollowSymlink (-Depth 1 on a drive/Users root, -Depth 2 on a home root)."

// WindowsPowerShellDevNullMessage refuses unquoted POSIX /dev/null output
// redirection in PowerShell.
const WindowsPowerShellDevNullMessage = "Not run: PowerShell does not have POSIX /dev/null; redirecting to /dev/null fails or creates a stray file. Use PowerShell $null instead (for example 2>$null, >$null, or | Out-Null)."

// WindowsPowerShell51ChainMessage refuses unquoted POSIX && or || command
// chaining operators in Windows PowerShell 5.1.
const WindowsPowerShell51ChainMessage = "Not run: Windows PowerShell 5.1 does not support && or || command-chaining operators. Use ';' to run commands sequentially, or 'if ($?) { ... }' to gate on the previous command's exit status."

// WindowsPowerShell51CurlMessage refuses bare curl with POSIX flags in Windows
// PowerShell 5.1, where curl is an alias for Invoke-WebRequest.
const WindowsPowerShell51CurlMessage = "Not run: in Windows PowerShell 5.1, bare 'curl' is an alias for Invoke-WebRequest and rejects POSIX flags. Use 'curl.exe' explicitly (for example curl.exe -fsSL ...) or PowerShell's Invoke-WebRequest parameters (-Uri, -OutFile)."

// WindowsPowerShellCommandProblem checks a PowerShell command for TeamHub text
// rewriting issues first, then checks Windows PowerShell traversal and
// POSIX-pitfall guards using a single shared scan. Clean commands return "".
func WindowsPowerShellCommandProblem(command string, powerShell51 bool) string {
	if strings.TrimSpace(command) == "" {
		return ""
	}
	scan := scanPowerShellSegments(command)
	if msg := powerShellTextProblemFromScan(command, scan, powerShell51); msg != "" {
		return msg
	}
	return windowsPowerShellGuardProblemFromScan(scan, powerShell51)
}

func windowsPowerShellGuardProblemFromScan(scan psScanResult, powerShell51 bool) string {
	if powerShellPrivilegeElevationFromScan(scan, 0) {
		return PowerShellPrivilegeElevationMessage
	}
	if hasPowerShellWideTraversal(scan.segments) {
		return WindowsPowerShellRootTraversalMessage
	}
	if scan.hasUnquotedDevNull {
		return WindowsPowerShellDevNullMessage
	}
	if powerShell51 {
		if scan.hasUnquotedPosixChain {
			return WindowsPowerShell51ChainMessage
		}
		if hasPowerShell51PosixCurl(scan.segments) {
			return WindowsPowerShell51CurlMessage
		}
	}
	return ""
}

func hasPowerShellWideTraversal(segments []psSegment) bool {
	state := psGuardState{}
	for _, seg := range segments {
		if isPowerShellWideTraversalTokens(seg.tokens, state.cwd, seg.fromPipe) {
			return true
		}
		if !seg.fromPipe && !seg.toPipe {
			applyPowerShellLocationChange(seg.tokens, &state)
		}
	}
	return false
}

func isPSOpenGroup(tok psToken) bool {
	return tok.isBare("(") || tok.isBare("$(") || tok.isBare("@(")
}

func findPSClosingParen(tokens []psToken, openIdx int) int {
	depth := 1
	for j := openIdx + 1; j < len(tokens); j++ {
		if isPSOpenGroup(tokens[j]) {
			depth++
		} else if tokens[j].isBare(")") {
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return len(tokens)
}

func anyPSNestedGroup(tokens []psToken, match func([]psToken) bool) bool {
	for i := 0; i < len(tokens); i++ {
		if !isPSOpenGroup(tokens[i]) {
			continue
		}
		closeIdx := findPSClosingParen(tokens, i)
		subEnd := closeIdx
		if subEnd > len(tokens) {
			subEnd = len(tokens)
		}
		if subEnd > i+1 && match(tokens[i+1:subEnd]) {
			return true
		}
		i = closeIdx
	}
	return false
}

// extractPSGroupValues extracts literal/variable values from a parenthesized
// value or array expression such as ($HOME), ('./safe', '~'), or ($HOME + '\sub').
// Multi-token command invocations such as (Join-Path $HOME 'Downloads') return
// ok=false so their arguments are not misclassified as caller path arguments.
func extractPSGroupValues(inner []psToken) ([]psToken, bool) {
	if len(inner) == 0 {
		return nil, true
	}
	var values []psToken
	i := 0
	for i < len(inner) {
		if inner[i].isBare(",") {
			return nil, false
		}
		if isPSOpenGroup(inner[i]) {
			closeIdx := findPSClosingParen(inner, i)
			subEnd := closeIdx
			if subEnd > len(inner) {
				subEnd = len(inner)
			}
			subVals, ok := extractPSGroupValues(inner[i+1 : subEnd])
			if !ok {
				return nil, false
			}
			values = append(values, subVals...)
			i = closeIdx + 1
		} else if inner[i].isBare(")") || inner[i].isBare("+") {
			return nil, false
		} else {
			item, nextIdx := consumePSPlusConcat(inner, i)
			values = append(values, item)
			i = nextIdx + 1
		}
		if i < len(inner) {
			if !inner[i].isBare(",") {
				return nil, false
			}
			i++
		}
	}
	return values, true
}

func consumePSPlusConcat(args []psToken, start int) (psToken, int) {
	item := args[start]
	i := start
	for i+2 < len(args) && args[i+1].isBare("+") && !isPSOpenGroup(args[i+2]) && !args[i+2].isBare(")") && !args[i+2].isBare(",") {
		rhs := args[i+2]
		kind := item.kind
		if !rhs.isSingleQuoted() {
			if kind == psTokenSingleQuoted {
				kind = psTokenDoubleQuoted
			}
		}
		item = psToken{text: item.text + rhs.text, kind: kind}
		i += 2
	}
	return item, i
}

func consumePSValueList(args []psToken, start int) ([]psToken, int) {
	var values []psToken
	i := start
	for i < len(args) {
		tok := args[i]
		if tok.isBare(")") {
			break
		}
		if tok.isBare(",") {
			i++
			continue
		}
		if isPSOpenGroup(tok) {
			closeIdx := findPSClosingParen(args, i)
			subEnd := closeIdx
			if subEnd > len(args) {
				subEnd = len(args)
			}
			if subVals, ok := extractPSGroupValues(args[i+1 : subEnd]); ok {
				values = append(values, subVals...)
			}
			i = closeIdx
			if i >= len(args) {
				return values, len(args) - 1
			}
		} else {
			item, lastIdx := consumePSPlusConcat(args, i)
			values = append(values, item)
			i = lastIdx
		}
		if i+1 < len(args) && args[i+1].isBare(",") {
			i += 2
			continue
		}
		return values, i
	}
	if i >= len(args) {
		return values, len(args) - 1
	}
	return values, i
}

func consumePSParamValues(args []psToken, flagIdx int, inlineVal string, hasInline bool) ([]psToken, int) {
	if hasInline && inlineVal != "" {
		values := []psToken{{text: inlineVal, kind: psTokenBare}}
		if flagIdx+1 < len(args) && args[flagIdx+1].isBare(",") {
			more, last := consumePSValueList(args, flagIdx+2)
			return append(values, more...), last
		}
		return values, flagIdx
	}
	if flagIdx+1 < len(args) {
		return consumePSValueList(args, flagIdx+1)
	}
	return nil, flagIdx
}

// powerShellCommandHead returns the normalized command name and argument slice
// after skipping leading call operators, grouping tokens, and variable assignments.
// Quoted string literals are treated as data unless preceded by '&' or '.'.
func powerShellCommandHead(tokens []psToken) (string, []psToken, bool) {
	i, sawCallOperator := skipPSCommandLead(tokens)
	if i >= len(tokens) {
		return "", nil, false
	}
	target := tokens[i]
	if target.isQuoted() && !sawCallOperator {
		return "", nil, false
	}
	head := target.text
	// Strip optional leading module qualifier such as Microsoft.PowerShell.Management\.
	if idx := strings.LastIndexAny(head, `/\`); idx >= 0 {
		prefix := head[:idx]
		base := head[idx+1:]
		if strings.EqualFold(prefix, "Microsoft.PowerShell.Management") ||
			strings.EqualFold(prefix, "Microsoft.PowerShell.Utility") {
			head = base
		} else if strings.EqualFold(base, "cmd.exe") || strings.EqualFold(base, "cmd") {
			head = base
		}
	}
	return strings.ToLower(head), tokens[i+1:], true
}

func isPowerShellWideTraversalTokens(tokens []psToken, cwd windowsFindTargetKind, fromPipe bool) bool {
	if cmd, args, ok := powerShellCommandHead(tokens); ok {
		switch cmd {
		case "get-childitem", "gci", "dir", "ls":
			if isPowerShellChildItemWideTraversal(cmd, args, cwd) {
				return true
			}
		case "select-string", "sls":
			if isPowerShellSelectStringWideTraversal(args, cwd, fromPipe) {
				return true
			}
		case "cmd", "cmd.exe":
			if isPowerShellCmdDirRecursiveTraversal(args, cwd) {
				return true
			}
		}
	}
	// Also inspect nested parenthesized subexpressions such as echo $(gci -r ~).
	return anyPSNestedGroup(tokens, func(inner []psToken) bool {
		return isPowerShellWideTraversalTokens(inner, cwd, false)
	})
}

func splitPSParam(raw string) (flag, val string, hasVal bool) {
	if idx := strings.IndexByte(raw, ':'); idx > 1 {
		return strings.ToLower(raw[:idx]), raw[idx+1:], true
	}
	return strings.ToLower(raw), "", false
}

func isPSFlagPrefix(flag, full string, minLen int) bool {
	return len(flag) >= minLen && len(flag) <= len(full) && strings.HasPrefix(full, flag)
}

func psBoolValueIsFalse(val string) bool {
	trimmed := strings.TrimSpace(val)
	return strings.EqualFold(trimmed, "$false") || strings.EqualFold(trimmed, "false") || trimmed == "0"
}

func isPowerShellChildItemWideTraversal(cmd string, args []psToken, cwd windowsFindTargetKind) bool {
	recursive := false
	followSymlink := false
	depth := -1
	explicitPaths := false
	var pathTokens []psToken
	var positionalGroups [][]psToken

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok.isBare(")") || tok.isBare(",") {
			continue
		}
		if cmd == "dir" && !tok.isQuoted() {
			if isSwitch, hasRec := parseCmdDirSwitches(tok.text); isSwitch {
				if hasRec {
					recursive = true
				}
				continue
			}
		}
		if !tok.isQuoted() && strings.HasPrefix(tok.text, "-") && tok.text != "-" {
			flag, inlineVal, hasInline := splitPSParam(tok.text)
			switch {
			case flag == "-r" || (isPSFlagPrefix(flag, "-recurse", 3) && !strings.HasPrefix(flag, "-read")):
				recursive = !(hasInline && psBoolValueIsFalse(inlineVal))
			case isPSFlagPrefix(flag, "-followsymlinks", 4):
				followSymlink = !(hasInline && psBoolValueIsFalse(inlineVal))
			case isPSFlagPrefix(flag, "-depth", 3):
				recursive = true
				depth = -1
				vals, last := consumePSParamValues(args, i, inlineVal, hasInline)
				if len(vals) > 0 {
					if parsed, ok := parseNonNegativeASCIIInt(vals[0].text); ok {
						depth = parsed
					}
				}
				i = last
			case isPSFlagPrefix(flag, "-path", 2) || isPSFlagPrefix(flag, "-literalpath", 3) || flag == "-lp" || flag == "-pspath":
				explicitPaths = true
				vals, last := consumePSParamValues(args, i, inlineVal, hasInline)
				pathTokens = append(pathTokens, vals...)
				i = last
			case isPSChildItemValueFlag(flag):
				_, last := consumePSParamValues(args, i, inlineVal, hasInline)
				i = last
			}
			continue
		}
		group, last := consumePSValueList(args, i)
		positionalGroups = append(positionalGroups, group)
		i = last
	}

	if !recursive {
		return false
	}

	// Position 0 is -Path (possibly a comma-separated list or dynamic expression)
	// unless -Path/-LiteralPath was supplied. Fall back to cwd only when no path
	// argument was provided at all.
	hasPathArg := explicitPaths
	if !explicitPaths && len(positionalGroups) > 0 {
		hasPathArg = true
		pathTokens = append(pathTokens, positionalGroups[0]...)
	}

	broadest := windowsFindTargetSafe
	if !hasPathArg {
		broadest = cwd
	} else {
		for _, p := range pathTokens {
			if target := classifyPowerShellPathToken(p, cwd); target > broadest {
				broadest = target
			}
		}
	}

	switch broadest {
	case windowsFindTargetRoot, windowsFindTargetUsers:
		return followSymlink || depth < 0 || depth > 1
	case windowsFindTargetHome:
		return followSymlink || depth < 0 || depth > windowsGitBashHomeMaxDepth
	default:
		return false
	}
}

func isPSCommonValueFlag(flag string) bool {
	return isPSFlagPrefix(flag, "-erroraction", 6) || flag == "-ea" ||
		isPSFlagPrefix(flag, "-errorvariable", 6) || flag == "-ev" ||
		isPSFlagPrefix(flag, "-warningaction", 8) || flag == "-wa" ||
		isPSFlagPrefix(flag, "-warningvariable", 8) || flag == "-wv" ||
		isPSFlagPrefix(flag, "-informationaction", 12) || flag == "-ia" ||
		isPSFlagPrefix(flag, "-informationvariable", 12) || flag == "-iv" ||
		isPSFlagPrefix(flag, "-outvariable", 4) || flag == "-ov" ||
		isPSFlagPrefix(flag, "-outbuffer", 4) || flag == "-ob" ||
		isPSFlagPrefix(flag, "-pipelinevariable", 3) || flag == "-pv" ||
		isPSFlagPrefix(flag, "-progressaction", 3)
}

func isPSChildItemValueFlag(flag string) bool {
	return isPSFlagPrefix(flag, "-filter", 4) ||
		isPSFlagPrefix(flag, "-include", 3) ||
		isPSFlagPrefix(flag, "-exclude", 3) ||
		isPSFlagPrefix(flag, "-attributes", 3) ||
		isPSCommonValueFlag(flag)
}

func isPowerShellSelectStringWideTraversal(args []psToken, cwd windowsFindTargetKind, fromPipe bool) bool {
	hasPattern := false
	explicitPaths := false
	recursive := false
	var pathTokens []psToken
	var positionalGroups [][]psToken

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok.isBare(")") || tok.isBare(",") {
			continue
		}
		if !tok.isQuoted() && strings.HasPrefix(tok.text, "-") && tok.text != "-" {
			flag, inlineVal, hasInline := splitPSParam(tok.text)
			switch {
			case isPSFlagPrefix(flag, "-pattern", 4):
				hasPattern = true
				_, last := consumePSParamValues(args, i, inlineVal, hasInline)
				i = last
			case isPSFlagPrefix(flag, "-path", 4) || isPSFlagPrefix(flag, "-literalpath", 3) || flag == "-lp":
				explicitPaths = true
				vals, last := consumePSParamValues(args, i, inlineVal, hasInline)
				pathTokens = append(pathTokens, vals...)
				i = last
			case flag == "-r" || isPSFlagPrefix(flag, "-recurse", 3):
				recursive = !(hasInline && psBoolValueIsFalse(inlineVal))
			case isPSSelectStringValueFlag(flag):
				_, last := consumePSParamValues(args, i, inlineVal, hasInline)
				i = last
			}
			continue
		}
		group, last := consumePSValueList(args, i)
		positionalGroups = append(positionalGroups, group)
		i = last
	}

	// Piped Select-String without explicit -Path/-LiteralPath binds positional
	// arguments to -Pattern against piped input rather than filesystem paths.
	hasPathArg := explicitPaths
	if !explicitPaths && !fromPipe {
		pathPos := 1
		if hasPattern {
			pathPos = 0
		}
		if pathPos < len(positionalGroups) {
			hasPathArg = true
		}
		for i := pathPos; i < len(positionalGroups); i++ {
			pathTokens = append(pathTokens, positionalGroups[i]...)
		}
	}

	if !hasPathArg {
		return !fromPipe && recursive && cwd != windowsFindTargetSafe
	}
	for _, p := range pathTokens {
		if classifyPowerShellPathToken(p, cwd) != windowsFindTargetSafe {
			return true
		}
	}
	return false
}

func isPSSelectStringValueFlag(flag string) bool {
	return isPSFlagPrefix(flag, "-include", 3) ||
		isPSFlagPrefix(flag, "-exclude", 3) ||
		isPSFlagPrefix(flag, "-context", 3) ||
		isPSFlagPrefix(flag, "-encoding", 3) ||
		isPSFlagPrefix(flag, "-culture", 3) ||
		isPSFlagPrefix(flag, "-inputobject", 3) ||
		isPSCommonValueFlag(flag)
}

func isSingleCmdDirSwitch(tok string) bool {
	lower := strings.ToLower(tok)
	switch lower {
	case "/s", "/b", "/w", "/d", "/p", "/q", "/r", "/x", "/n", "/c", "/l", "/4", "/a", "/o", "/t":
		return true
	}
	return strings.HasPrefix(lower, "/a:") || strings.HasPrefix(lower, "/o:") || strings.HasPrefix(lower, "/t:")
}

func parseCmdDirSwitches(tok string) (isSwitch, hasRecursive bool) {
	if !strings.HasPrefix(tok, "/") || len(tok) < 2 {
		return false, false
	}
	parts := strings.Split(tok[1:], "/")
	for _, part := range parts {
		if part == "" || !isSingleCmdDirSwitch("/"+part) {
			return false, false
		}
		if strings.EqualFold(part, "s") {
			hasRecursive = true
		}
	}
	return true, hasRecursive
}

func isPowerShellCmdDirRecursiveTraversal(args []psToken, cwd windowsFindTargetKind) bool {
	for i := 0; i < len(args); i++ {
		if !strings.EqualFold(args[i].text, "/c") && !strings.EqualFold(args[i].text, "/k") {
			continue
		}
		rest := args[i+1:]
		for len(rest) > 0 && rest[len(rest)-1].isBare(")") {
			rest = rest[:len(rest)-1]
		}
		if len(rest) == 0 {
			return false
		}
		var cmdLine string
		if len(rest) == 1 {
			cmdLine = rest[0].text
		} else {
			parts := make([]string, 0, len(rest))
			for _, a := range rest {
				if a.isBare(")") {
					continue
				}
				text := a.text
				if strings.ContainsAny(text, " \t") && !(strings.HasPrefix(text, `"`) && strings.HasSuffix(text, `"`)) {
					text = `"` + text + `"`
				}
				parts = append(parts, text)
			}
			cmdLine = strings.Join(parts, " ")
		}
		return isCmdSubshellDirRecursiveTraversal(cmdLine, cwd)
	}
	return false
}

func isCmdSubshellDirRecursiveTraversal(cmdLine string, cwd windowsFindTargetKind) bool {
	if !strings.Contains(strings.ToLower(cmdLine), "dir") {
		return false
	}
	subCmds := splitCmdChainedCommands(cmdLine)
	curCwd := cwd
	for _, sub := range subCmds {
		words := tokenizeCmdWords(sub)
		if len(words) == 0 {
			continue
		}
		prog := strings.ToLower(words[0])
		if prog == "cd" || prog == "chdir" || prog == "pushd" {
			for _, w := range words[1:] {
				if strings.EqualFold(w, "/d") {
					continue
				}
				curCwd = classifyCmdPath(w, curCwd)
				break
			}
			continue
		}
		if len(prog) == 2 && isASCIILetter(prog[0]) && prog[1] == ':' {
			curCwd = windowsFindTargetRoot
			continue
		}
		if prog != "dir" {
			continue
		}
		recursive := false
		var paths []string
		for _, w := range words[1:] {
			if isSwitch, hasRec := parseCmdDirSwitches(w); isSwitch {
				if hasRec {
					recursive = true
				}
				continue
			}
			paths = append(paths, w)
		}
		if !recursive {
			continue
		}
		if len(paths) == 0 {
			if curCwd != windowsFindTargetSafe {
				return true
			}
			continue
		}
		for _, p := range paths {
			if classifyCmdPath(p, curCwd) != windowsFindTargetSafe {
				return true
			}
		}
	}
	return false
}

func splitCmdChainedCommands(s string) []string {
	var parts []string
	var cur strings.Builder
	inQuote := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '"' {
			inQuote = !inQuote
			cur.WriteByte(c)
			continue
		}
		if !inQuote && (c == '&' || c == '|' || c == '\n' || c == '\r') {
			parts = append(parts, cur.String())
			cur.Reset()
			if (c == '&' || c == '|') && i+1 < len(s) && s[i+1] == c {
				i++
			}
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	return parts
}

func tokenizeCmdWords(s string) []string {
	var words []string
	var cur strings.Builder
	inWord := false
	inQuote := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '"' {
			inQuote = !inQuote
			inWord = true
			continue
		}
		if !inQuote && (c == ' ' || c == '\t') {
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
			continue
		}
		cur.WriteByte(c)
		inWord = true
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}

func hasPowerShell51PosixCurl(segments []psSegment) bool {
	for _, seg := range segments {
		if isPowerShell51PosixCurlTokens(seg.tokens) {
			return true
		}
	}
	return false
}

func isPowerShell51PosixCurlTokens(tokens []psToken) bool {
	if cmd, args, ok := powerShellCommandHead(tokens); ok && cmd == "curl" {
		for _, tok := range args {
			if tok.isQuoted() {
				continue
			}
			if isPosixCurlFlag(tok.text) {
				return true
			}
		}
	}
	return anyPSNestedGroup(tokens, isPowerShell51PosixCurlTokens)
}

func isPosixCurlFlag(arg string) bool {
	if len(arg) < 2 || arg[0] != '-' {
		return false
	}
	if strings.HasPrefix(arg, "--") {
		name := arg
		if eq := strings.IndexByte(name, '='); eq > 0 {
			name = name[:eq]
		}
		switch name {
		case "--silent", "--show-error", "--location", "--data", "--data-raw",
			"--data-binary", "--data-urlencode", "--header", "--request",
			"--fail", "--output", "--head", "--insecure", "--max-time",
			"--user", "--user-agent", "--cookie", "--cookie-jar", "--form",
			"--connect-timeout", "--compressed", "--verbose":
			return true
		}
		return false
	}
	// -ia (-InformationAction), -iv (-InformationVariable), -ob (-OutBuffer),
	// and -ov (-OutVariable) are PowerShell CommonParameter aliases.
	if strings.EqualFold(arg, "-ia") || strings.EqualFold(arg, "-iv") ||
		strings.EqualFold(arg, "-ob") || strings.EqualFold(arg, "-ov") {
		return false
	}
	if len(arg) == 2 {
		return strings.ContainsRune("sSLfIXHdoukAbcFmOi", rune(arg[1]))
	}
	// Combined short flag cluster (e.g. -sS, -sL, -fsSL, -skL, -sLo): leading
	// characters must be boolean POSIX curl flags so PowerShell parameters such
	// as -Uri, -OutFile, or -Body are never misclassified.
	flags := arg[1:]
	for i := 0; i < len(flags)-1; i++ {
		if !strings.ContainsRune("sSLfkIivO", rune(flags[i])) {
			return false
		}
	}
	return strings.ContainsRune("sSLfIXHdoukAbcFmvOi", rune(flags[len(flags)-1]))
}
