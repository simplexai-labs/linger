package permission

import (
	"path"
	"regexp"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// WindowsGitBashRootFindMessage refuses a Windows Git Bash find invocation
// that targets /, /proc, a Windows drive root, or an unbounded or
// symlink-following user home directory, which can hang on MSYS2
// /proc/registry or NTFS junctions and AppData.
const WindowsGitBashRootFindMessage = "Searching /, /proc, a Windows drive root, or an unbounded/symlink-following user home directory with find in Windows Git Bash hangs on MSYS2 /proc/registry or NTFS junctions and AppData. Use a directory listing (such as the built-in ls tool when available, or ls <dir>), or scope find to . or an explicit subdirectory with -maxdepth (<= 2 on a user home root, without -L)."

const windowsGitBashHomeMaxDepth = 2

var windowsFindCdOrPushdPattern = regexp.MustCompile(`\b(?:cd|pushd)\b`)

type windowsFindTargetKind int

// Ordering from narrowest to broadest lets conservative branch merges keep the
// more restrictive directory classification.
const (
	windowsFindTargetSafe windowsFindTargetKind = iota
	windowsFindTargetHome
	windowsFindTargetUsers
	windowsFindTargetRoot
)

type windowsFindShellState struct {
	cwd  windowsFindTargetKind
	prev windowsFindTargetKind
}

// WindowsGitBashRootFind reports whether a Bash command invokes GNU find (or
// find.exe, excluding Windows System32/SysWOW64 text-filter find.exe) with a
// starting path (or inherited cd/pushd/env-chdir working directory) that can
// hang in Windows Git Bash (MSYS2):
//   - MSYS2 root or /proc (/, //, \, /., /.., /proc, ///proc/registry), which
//     descends into MSYS2's virtual /proc/registry filesystem;
//   - a Windows drive root (/c, /c/, C:/, C:\, C:) or parent traversal above a
//     home directory (~/.., ~/../.., "$USERPROFILE/.."); or
//   - a Windows Users or user-home root (~, ~/, ~<user>, $HOME, $USERPROFILE,
//     ${USERPROFILE//\\//}, $(cygpath -u "$USERPROFILE"), /c/Users,
//     /c/Users/<user>, "/c/Users/$USERNAME", C:/Users, C:/Users/<user>) when
//     -L/-follow is present, -maxdepth is omitted, or the effective -maxdepth
//     exceeds 2, which traverses NTFS junctions and AppData.
//
// Explicit subdirectories (such as ., ./playground/<scope>, ~/Downloads,
// "$USERPROFILE/Downloads", or /c/Users/<user>/Downloads) and shallow
// non-symlink user-home searches (such as find ~ -maxdepth 1 or -maxdepth 2)
// are allowed. Words containing unrelated parameter or command substitutions
// (such as $(pwd)/ or "$PWD"/proc) are not treated as literal root paths. A
// command the parser cannot read is not judged.
func WindowsGitBashRootFind(command string) bool {
	lower := strings.ToLower(command)
	if !strings.Contains(lower, "find") {
		return false
	}
	if !strings.ContainsAny(command, `/\~:$`) && !windowsFindCdOrPushdPattern.MatchString(lower) {
		return false
	}
	normalized := strings.ReplaceAll(command, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(normalized), "")
	if err != nil {
		return false
	}
	state := windowsFindShellState{}
	return hasBlockedWindowsFindInStmts(file.Stmts, &state)
}

func hasBlockedWindowsFindInStmts(stmts []*syntax.Stmt, state *windowsFindShellState) bool {
	for _, stmt := range stmts {
		if hasBlockedWindowsFindInStmt(stmt, state) {
			return true
		}
	}
	return false
}

func hasBlockedWindowsFindInStmt(stmt *syntax.Stmt, state *windowsFindShellState) bool {
	if stmt == nil {
		return false
	}
	for _, redir := range stmt.Redirs {
		if hasBlockedWindowsFindInEmbedded(redir, *state) {
			return true
		}
	}
	if stmt.Cmd == nil {
		return false
	}
	switch cmd := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		for _, assign := range cmd.Assigns {
			if hasBlockedWindowsFindInEmbedded(assign, *state) {
				return true
			}
		}
		for _, arg := range cmd.Args {
			if hasBlockedWindowsFindInEmbedded(arg, *state) {
				return true
			}
		}
		if isRootFindCall(cmd, state.cwd) {
			return true
		}
		applyDirectoryChangeCall(cmd, state)
		return false
	case *syntax.BinaryCmd:
		switch cmd.Op {
		case syntax.Pipe, syntax.PipeAll:
			left := *state
			if hasBlockedWindowsFindInStmt(cmd.X, &left) {
				return true
			}
			right := *state
			return hasBlockedWindowsFindInStmt(cmd.Y, &right)
		case syntax.AndStmt:
			if hasBlockedWindowsFindInStmt(cmd.X, state) {
				return true
			}
			return hasBlockedWindowsFindInStmt(cmd.Y, state)
		case syntax.OrStmt:
			before := *state
			afterX := before
			if hasBlockedWindowsFindInStmt(cmd.X, &afterX) {
				return true
			}
			startY := afterX
			if isSimpleDirectoryChangeStmt(cmd.X) {
				startY = before
			}
			afterY := startY
			if hasBlockedWindowsFindInStmt(cmd.Y, &afterY) {
				return true
			}
			switch {
			case stmtAlwaysExits(cmd.Y):
				*state = afterX
			case afterY.cwd != startY.cwd:
				if afterX.cwd >= afterY.cwd {
					*state = afterX
				} else {
					*state = afterY
				}
			default:
				if afterX.cwd >= before.cwd {
					*state = afterX
				} else {
					*state = before
				}
			}
			return false
		default:
			if hasBlockedWindowsFindInStmt(cmd.X, state) {
				return true
			}
			return hasBlockedWindowsFindInStmt(cmd.Y, state)
		}
	case *syntax.Block:
		return hasBlockedWindowsFindInStmts(cmd.Stmts, state)
	case *syntax.Subshell:
		sub := *state
		return hasBlockedWindowsFindInStmts(cmd.Stmts, &sub)
	case *syntax.TimeClause:
		return hasBlockedWindowsFindInStmt(cmd.Stmt, state)
	case *syntax.CoprocClause:
		sub := *state
		return hasBlockedWindowsFindInStmt(cmd.Stmt, &sub)
	case *syntax.IfClause:
		return hasBlockedWindowsFindInIf(cmd, *state)
	case *syntax.WhileClause:
		branch := *state
		if hasBlockedWindowsFindInStmts(cmd.Cond, &branch) {
			return true
		}
		return hasBlockedWindowsFindInStmts(cmd.Do, &branch)
	case *syntax.ForClause:
		if hasBlockedWindowsFindInEmbedded(cmd.Loop, *state) {
			return true
		}
		branch := *state
		return hasBlockedWindowsFindInStmts(cmd.Do, &branch)
	case *syntax.CaseClause:
		if hasBlockedWindowsFindInEmbedded(cmd.Word, *state) {
			return true
		}
		for _, item := range cmd.Items {
			for _, pattern := range item.Patterns {
				if hasBlockedWindowsFindInEmbedded(pattern, *state) {
					return true
				}
			}
			branch := *state
			if hasBlockedWindowsFindInStmts(item.Stmts, &branch) {
				return true
			}
		}
		return false
	case *syntax.FuncDecl:
		fnState := windowsFindShellState{}
		return hasBlockedWindowsFindInStmt(cmd.Body, &fnState)
	default:
		return hasBlockedWindowsFindInEmbedded(cmd, *state)
	}
}

func hasBlockedWindowsFindInIf(clause *syntax.IfClause, base windowsFindShellState) bool {
	if clause == nil {
		return false
	}
	condState := base
	if hasBlockedWindowsFindInStmts(clause.Cond, &condState) {
		return true
	}
	thenState := condState
	if hasBlockedWindowsFindInStmts(clause.Then, &thenState) {
		return true
	}
	return hasBlockedWindowsFindInIf(clause.Else, base)
}

func hasBlockedWindowsFindInEmbedded(node syntax.Node, base windowsFindShellState) bool {
	if node == nil {
		return false
	}
	found := false
	syntax.Walk(node, func(n syntax.Node) bool {
		if found || n == nil {
			return false
		}
		switch sub := n.(type) {
		case *syntax.CmdSubst:
			subState := base
			if hasBlockedWindowsFindInStmts(sub.Stmts, &subState) {
				found = true
			}
			return false
		case *syntax.ProcSubst:
			subState := base
			if hasBlockedWindowsFindInStmts(sub.Stmts, &subState) {
				found = true
			}
			return false
		}
		return true
	})
	return found
}

func isSimpleDirectoryChangeStmt(stmt *syntax.Stmt) bool {
	if stmt == nil {
		return false
	}
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok {
		return false
	}
	probe := windowsFindShellState{}
	_, matched := resolveDirectoryChangeCall(call, probe)
	return matched
}

func stmtAlwaysExits(stmt *syntax.Stmt) bool {
	if stmt == nil || stmt.Cmd == nil {
		return false
	}
	switch cmd := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		if len(cmd.Args) == 0 {
			return false
		}
		prog, ok := literalBashWord(cmd.Args[0])
		return ok && (prog == "exit" || prog == "return")
	case *syntax.Block:
		if len(cmd.Stmts) == 0 {
			return false
		}
		return stmtAlwaysExits(cmd.Stmts[len(cmd.Stmts)-1])
	default:
		return false
	}
}

func applyDirectoryChangeCall(call *syntax.CallExpr, state *windowsFindShellState) {
	next, ok := resolveDirectoryChangeCall(call, *state)
	if ok {
		*state = next
	}
}

func resolveDirectoryChangeCall(call *syntax.CallExpr, state windowsFindShellState) (windowsFindShellState, bool) {
	if call == nil || len(call.Args) == 0 {
		return state, false
	}
	args := call.Args
	i := 0
	for i < len(args) {
		word, ok := literalBashWord(args[i])
		if !ok {
			return state, false
		}
		switch word {
		case "builtin":
			i++
			if i < len(args) {
				if opt, ok := literalBashWord(args[i]); ok && opt == "--" {
					i++
				}
			}
		case "command":
			next, ok := consumeCommandWrapper(args, i)
			if !ok {
				return state, false
			}
			i = next
		default:
			goto checkCd
		}
	}
checkCd:
	if i >= len(args) {
		return state, false
	}
	prog, ok := literalBashWord(args[i])
	if !ok || (prog != "cd" && prog != "pushd") {
		return state, false
	}
	i++
	if prog == "cd" {
		for i < len(args) {
			opt, ok := literalBashWord(args[i])
			if !ok {
				break
			}
			if opt == "--" {
				i++
				break
			}
			if opt == "-" || !strings.HasPrefix(opt, "-") {
				break
			}
			if strings.Trim(opt[1:], "LPe@") != "" {
				break
			}
			i++
		}
		if i >= len(args) {
			return windowsFindShellState{cwd: windowsFindTargetHome, prev: state.cwd}, true
		}
		if arg, ok := literalBashWord(args[i]); ok && arg == "-" {
			return windowsFindShellState{cwd: state.prev, prev: state.cwd}, true
		}
	} else {
		for i < len(args) {
			opt, ok := literalBashWord(args[i])
			if !ok {
				break
			}
			if opt == "--" {
				i++
				break
			}
			if opt == "-n" {
				i++
				continue
			}
			break
		}
		if i >= len(args) {
			return state, true
		}
		if arg, ok := literalBashWord(args[i]); ok && (strings.HasPrefix(arg, "+") || strings.HasPrefix(arg, "-")) {
			return state, true
		}
	}
	nextCwd := resolvePathTargetFromCWD(args[i], state.cwd)
	return windowsFindShellState{cwd: nextCwd, prev: state.cwd}, true
}

func consumeCommandWrapper(args []*syntax.Word, i int) (int, bool) {
	i++
	for i < len(args) {
		opt, ok := literalBashWord(args[i])
		if !ok {
			return 0, false
		}
		if opt == "--" {
			return i + 1, true
		}
		if !strings.HasPrefix(opt, "-") || opt == "-" {
			return i, true
		}
		// command -v / -V queries a command instead of running it.
		if strings.ContainsAny(opt[1:], "vV") {
			return 0, false
		}
		i++
	}
	return i, true
}

func isRootFindCall(call *syntax.CallExpr, cwd windowsFindTargetKind) bool {
	if call == nil || len(call.Args) == 0 {
		return false
	}
	i, callCwd, ok := unwrapFindWrappers(call.Args, cwd)
	if !ok || i >= len(call.Args) {
		return false
	}
	prog, ok := literalBashWord(call.Args[i])
	if !ok || !isFindProgram(prog) {
		return false
	}
	i, followSymlinks := parseFindPrePathOptions(call.Args, i+1)
	i, target := scanFindStartingPaths(call.Args, i, callCwd)
	switch target {
	case windowsFindTargetRoot:
		return true
	case windowsFindTargetHome, windowsFindTargetUsers:
		return followSymlinks || findPredicatesBlockHome(call.Args, i)
	default:
		return false
	}
}

func unwrapFindWrappers(args []*syntax.Word, cwd windowsFindTargetKind) (int, windowsFindTargetKind, bool) {
	callCwd := cwd
	i := 0
	for i < len(args) {
		word, ok := literalBashWord(args[i])
		if !ok {
			return 0, callCwd, false
		}
		switch word {
		case "command":
			next, ok := consumeCommandWrapper(args, i)
			if !ok {
				return 0, callCwd, false
			}
			i = next
		case "exec":
			next, ok := consumeExecWrapper(args, i)
			if !ok {
				return 0, callCwd, false
			}
			i = next
		case "nohup":
			i++
			if i < len(args) {
				if opt, ok := literalBashWord(args[i]); ok && opt == "--" {
					i++
				}
			}
		case "env":
			i, callCwd = consumeEnvWrapper(args, i, callCwd)
		default:
			return i, callCwd, true
		}
	}
	return i, callCwd, true
}

func consumeExecWrapper(args []*syntax.Word, i int) (int, bool) {
	i++
	for i < len(args) {
		opt, ok := literalBashWord(args[i])
		if !ok {
			return 0, false
		}
		if opt == "--" {
			return i + 1, true
		}
		if !strings.HasPrefix(opt, "-") || opt == "-" {
			return i, true
		}
		flags := opt[1:]
		if idx := strings.IndexByte(flags, 'a'); idx >= 0 {
			if idx == len(flags)-1 {
				i += 2
				continue
			}
			i++
			continue
		}
		i++
	}
	return i, true
}

func consumeEnvWrapper(args []*syntax.Word, i int, cwd windowsFindTargetKind) (int, windowsFindTargetKind) {
	i++
	for i < len(args) {
		opt, ok := literalBashWord(args[i])
		if !ok {
			if stripLen, isChdir := extractEnvInlineChdirPrefix(opt); isChdir {
				tokens := stripLeadingLiteralPrefix(flattenWordTokens(args[i]), stripLen)
				cwd = resolveWordTokensFromCWD(tokens, cwd, 0)
				i++
				continue
			}
			if hasEnvOptionValuePrefix(opt) {
				i++
				continue
			}
			break
		}
		if opt == "--" {
			i++
			break
		}
		if opt == "-" {
			i++
			continue
		}
		if strings.HasPrefix(opt, "--") {
			if dir, isChdir := strings.CutPrefix(opt, "--chdir="); isChdir {
				cwd = resolveLiteralPathTargetFromCWD(dir, cwd)
				i++
				continue
			}
			switch opt {
			case "--chdir":
				if i+1 < len(args) {
					cwd = resolvePathTargetFromCWD(args[i+1], cwd)
				}
				i += 2
			case "--unset", "--argv0", "--split-string":
				i += 2
			default:
				i++
			}
			continue
		}
		if strings.HasPrefix(opt, "-") && len(opt) > 1 {
			flags := opt[1:]
			consumedNext := false
			for idx := 0; idx < len(flags); idx++ {
				switch flags[idx] {
				case 'C':
					if idx == len(flags)-1 {
						consumedNext = true
						if i+1 < len(args) {
							cwd = resolvePathTargetFromCWD(args[i+1], cwd)
						}
					} else {
						cwd = resolveLiteralPathTargetFromCWD(flags[idx+1:], cwd)
					}
					idx = len(flags)
				case 'u', 'S', 'P', 'a':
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
	for i < len(args) && isEnvAssignArg(args[i]) {
		i++
	}
	return i, cwd
}

// extractEnvInlineChdirPrefix reports whether a dynamic env option's literal
// prefix starts an inline chdir value (--chdir=<val> or -...C<val>, without an
// earlier argument-taking short flag such as -u, -S, -P, or -a in the same
// cluster). It returns the byte length of the prefix to strip from the word's
// leading literal token.
func extractEnvInlineChdirPrefix(prefix string) (int, bool) {
	if strings.HasPrefix(prefix, "--chdir=") {
		return len("--chdir="), true
	}
	if len(prefix) < 2 || prefix[0] != '-' || prefix[1] == '-' {
		return 0, false
	}
	for idx := 1; idx < len(prefix); idx++ {
		switch prefix[idx] {
		case 'C':
			return idx + 1, true
		case 'u', 'S', 'P', 'a':
			return 0, false
		}
	}
	return 0, false
}

func stripLeadingLiteralPrefix(tokens []wordToken, n int) []wordToken {
	if len(tokens) == 0 || tokens[0].part != nil || n <= 0 {
		return tokens
	}
	if n >= len(tokens[0].lit) {
		return tokens[1:]
	}
	out := make([]wordToken, len(tokens))
	copy(out, tokens)
	out[0].lit = out[0].lit[n:]
	return out
}

func hasEnvOptionValuePrefix(prefix string) bool {
	for _, flag := range []string{"--unset=", "--chdir=", "--argv0=", "--split-string="} {
		if strings.HasPrefix(prefix, flag) {
			return true
		}
	}
	return len(prefix) >= 2 && prefix[0] == '-' && prefix[1] != '-' && strings.ContainsAny(prefix[1:], "uCSPa")
}

func isEnvAssignArg(word *syntax.Word) bool {
	prefix, _ := literalBashWord(word)
	eq := strings.IndexByte(prefix, '=')
	if eq <= 0 {
		return false
	}
	name := prefix[:eq]
	for idx := 0; idx < len(name); idx++ {
		c := name[idx]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if idx == 0 && !isLetter || idx > 0 && !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func parseFindPrePathOptions(args []*syntax.Word, i int) (int, bool) {
	followSymlinks := false
	for i < len(args) {
		opt, ok := literalBashWord(args[i])
		if !ok {
			break
		}
		if opt == "-D" {
			i += 2
			continue
		}
		if !isFindPrePathOption(opt) {
			break
		}
		switch opt {
		case "-L":
			followSymlinks = true
		case "-H", "-P":
			followSymlinks = false
		}
		i++
	}
	if i < len(args) {
		if opt, ok := literalBashWord(args[i]); ok && opt == "--" {
			i++
		}
	}
	return i, followSymlinks
}

func scanFindStartingPaths(args []*syntax.Word, i int, callCwd windowsFindTargetKind) (int, windowsFindTargetKind) {
	sawStartingPath := false
	broadest := windowsFindTargetSafe
	for ; i < len(args); i++ {
		if arg, ok := literalBashWord(args[i]); ok {
			if strings.HasPrefix(arg, "-") || arg == "!" || arg == "(" || arg == "," {
				break
			}
		}
		sawStartingPath = true
		if target := resolvePathTargetFromCWD(args[i], callCwd); target > broadest {
			broadest = target
			if broadest == windowsFindTargetRoot {
				return i, windowsFindTargetRoot
			}
		}
	}
	if !sawStartingPath {
		return i, callCwd
	}
	return i, broadest
}

func findPredicatesBlockHome(args []*syntax.Word, i int) bool {
	maxDepth := -1
	for ; i < len(args); i++ {
		tok, ok := literalBashWord(args[i])
		if !ok {
			continue
		}
		switch tok {
		case "-exec", "-execdir", "-ok", "-okdir":
			for i++; i < len(args); i++ {
				if end, ok := literalBashWord(args[i]); ok && (end == ";" || end == "+") {
					break
				}
			}
		case "-follow":
			return true
		case "-maxdepth":
			maxDepth = -1
			if i+1 < len(args) {
				if depth, ok := literalBashWord(args[i+1]); ok {
					if parsed, valid := parseNonNegativeASCIIInt(depth); valid {
						maxDepth = parsed
					}
				}
				i++
			}
		case "-fprintf":
			i += 2
		default:
			if isFindOneArgPredicate(tok) && i+1 < len(args) {
				i++
			}
		}
	}
	return maxDepth < 0 || maxDepth > windowsGitBashHomeMaxDepth
}

func isFindOneArgPredicate(tok string) bool {
	switch tok {
	case "-name", "-iname", "-path", "-ipath", "-wholename", "-iwholename",
		"-lname", "-ilname", "-regex", "-iregex", "-regextype",
		"-type", "-xtype", "-perm", "-user", "-group", "-uid", "-gid",
		"-size", "-mtime", "-atime", "-ctime", "-mmin", "-amin", "-cmin",
		"-used", "-newer", "-anewer", "-cnewer", "-newerXY",
		"-printf", "-fprint", "-fprint0", "-fls", "-fstype",
		"-inum", "-links", "-samefile", "-mindepth", "-files0-from":
		return true
	}
	return false
}

func isFindProgram(word string) bool {
	if word == "" || strings.HasSuffix(word, "/") || strings.HasSuffix(word, `\`) {
		return false
	}
	slashed := strings.ToLower(strings.ReplaceAll(word, `\`, "/"))
	cleaned := path.Clean(slashed)
	for _, winFindSuffix := range []string{
		"/windows/system32/find.exe",
		"/windows/system32/find",
		"/windows/syswow64/find.exe",
		"/windows/syswow64/find",
	} {
		if strings.HasSuffix(cleaned, winFindSuffix) || cleaned == strings.TrimPrefix(winFindSuffix, "/") {
			return false
		}
	}
	base := path.Base(cleaned)
	return base == "find" || base == "find.exe"
}

func isFindPrePathOption(opt string) bool {
	switch opt {
	case "-H", "-L", "-P", "-O0", "-O1", "-O2", "-O3":
		return true
	}
	return len(opt) > 2 && strings.HasPrefix(opt, "-D")
}

func parseNonNegativeASCIIInt(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}
