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

var windowsGitBashFastPathPattern = regexp.MustCompile(`\b(?:find|grep|egrep|fgrep|rg|du|ls|tree)(?:\.(?:exe|com))?\b`)

type windowsBashProblemKind int

// Ordered from lowest to highest priority so compound commands report
// deterministic refusals (find > wide traversal > literal NUL).
const (
	windowsBashProblemNone windowsBashProblemKind = iota
	windowsBashProblemLiteralNul
	windowsBashProblemWideTraversal
	windowsBashProblemRootFind
)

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

// WindowsGitBashCommandProblem inspects a Windows Git Bash command for:
//   - hang-prone GNU find invocations (excluding Windows System32/SysWOW64
//     text-filter find.exe) targeting /, /proc, a Windows drive root, parent
//     traversal above home, or an unbounded/deep (-maxdepth > 2)/symlink-following
//     Users or user-home root (including after chained cd/pushd/env -C);
//   - same-family wide traversals (recursive grep/egrep/fgrep, unbounded or
//     symlink-following rg, du, recursive ls -R, and tree); and
//   - output redirections targeting literal NUL instead of /dev/null.
//
// Clean commands or commands the parser cannot read return "".
func WindowsGitBashCommandProblem(command string) string {
	lower := strings.ToLower(command)
	hasTraversalCmd := windowsGitBashFastPathPattern.MatchString(lower)
	hasNulRedir := strings.Contains(lower, ">") && strings.Contains(lower, "nul")
	if !hasTraversalCmd && !hasNulRedir {
		return ""
	}
	normalized := strings.ReplaceAll(command, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(normalized), "")
	if err != nil {
		return ""
	}
	state := windowsFindShellState{}
	switch scanWindowsGitBashStmts(file.Stmts, &state) {
	case windowsBashProblemRootFind:
		return WindowsGitBashRootFindMessage
	case windowsBashProblemWideTraversal:
		return WindowsGitBashWideTraversalMessage
	case windowsBashProblemLiteralNul:
		return WindowsGitBashLiteralNulMessage
	default:
		return ""
	}
}

func scanWindowsGitBashStmts(stmts []*syntax.Stmt, state *windowsFindShellState) windowsBashProblemKind {
	best := windowsBashProblemNone
	for _, stmt := range stmts {
		if got := scanWindowsGitBashStmt(stmt, state); got > best {
			best = got
			if best == windowsBashProblemRootFind {
				return best
			}
		}
	}
	return best
}

func scanWindowsGitBashStmt(stmt *syntax.Stmt, state *windowsFindShellState) windowsBashProblemKind {
	if stmt == nil {
		return windowsBashProblemNone
	}
	best := windowsBashProblemNone
	merge := func(got windowsBashProblemKind) bool {
		if got > best {
			best = got
		}
		return best == windowsBashProblemRootFind
	}
	for _, redir := range stmt.Redirs {
		if merge(scanWindowsGitBashEmbedded(redir, *state)) {
			return best
		}
		if isLiteralNulRedir(redir) {
			merge(windowsBashProblemLiteralNul)
		}
	}
	if stmt.Cmd == nil {
		return best
	}
	switch cmd := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		for _, assign := range cmd.Assigns {
			if merge(scanWindowsGitBashEmbedded(assign, *state)) {
				return best
			}
		}
		for _, arg := range cmd.Args {
			if merge(scanWindowsGitBashEmbedded(arg, *state)) {
				return best
			}
		}
		if isRootFindCall(cmd, state.cwd) {
			return windowsBashProblemRootFind
		}
		if isWideTraversalBashCall(cmd, state.cwd) {
			merge(windowsBashProblemWideTraversal)
		}
		applyDirectoryChangeCall(cmd, state)
		return best
	case *syntax.BinaryCmd:
		switch cmd.Op {
		case syntax.Pipe, syntax.PipeAll:
			left := *state
			if merge(scanWindowsGitBashStmt(cmd.X, &left)) {
				return best
			}
			right := *state
			merge(scanWindowsGitBashStmt(cmd.Y, &right))
			return best
		case syntax.AndStmt:
			if merge(scanWindowsGitBashStmt(cmd.X, state)) {
				return best
			}
			merge(scanWindowsGitBashStmt(cmd.Y, state))
			return best
		case syntax.OrStmt:
			before := *state
			afterX := before
			if merge(scanWindowsGitBashStmt(cmd.X, &afterX)) {
				return best
			}
			startY := afterX
			if isSimpleDirectoryChangeStmt(cmd.X) {
				startY = before
			}
			afterY := startY
			if merge(scanWindowsGitBashStmt(cmd.Y, &afterY)) {
				return best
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
			return best
		default:
			if merge(scanWindowsGitBashStmt(cmd.X, state)) {
				return best
			}
			merge(scanWindowsGitBashStmt(cmd.Y, state))
			return best
		}
	case *syntax.Block:
		merge(scanWindowsGitBashStmts(cmd.Stmts, state))
		return best
	case *syntax.Subshell:
		sub := *state
		merge(scanWindowsGitBashStmts(cmd.Stmts, &sub))
		return best
	case *syntax.TimeClause:
		merge(scanWindowsGitBashStmt(cmd.Stmt, state))
		return best
	case *syntax.CoprocClause:
		sub := *state
		merge(scanWindowsGitBashStmt(cmd.Stmt, &sub))
		return best
	case *syntax.IfClause:
		merge(scanWindowsGitBashIf(cmd, *state))
		return best
	case *syntax.WhileClause:
		branch := *state
		if merge(scanWindowsGitBashStmts(cmd.Cond, &branch)) {
			return best
		}
		merge(scanWindowsGitBashStmts(cmd.Do, &branch))
		return best
	case *syntax.ForClause:
		if merge(scanWindowsGitBashEmbedded(cmd.Loop, *state)) {
			return best
		}
		branch := *state
		merge(scanWindowsGitBashStmts(cmd.Do, &branch))
		return best
	case *syntax.CaseClause:
		if merge(scanWindowsGitBashEmbedded(cmd.Word, *state)) {
			return best
		}
		for _, item := range cmd.Items {
			for _, pattern := range item.Patterns {
				if merge(scanWindowsGitBashEmbedded(pattern, *state)) {
					return best
				}
			}
			branch := *state
			if merge(scanWindowsGitBashStmts(item.Stmts, &branch)) {
				return best
			}
		}
		return best
	case *syntax.FuncDecl:
		fnState := windowsFindShellState{}
		merge(scanWindowsGitBashStmt(cmd.Body, &fnState))
		return best
	default:
		merge(scanWindowsGitBashEmbedded(cmd, *state))
		return best
	}
}

func scanWindowsGitBashIf(clause *syntax.IfClause, base windowsFindShellState) windowsBashProblemKind {
	if clause == nil {
		return windowsBashProblemNone
	}
	condState := base
	best := scanWindowsGitBashStmts(clause.Cond, &condState)
	if best == windowsBashProblemRootFind {
		return best
	}
	thenState := condState
	if got := scanWindowsGitBashStmts(clause.Then, &thenState); got > best {
		best = got
		if best == windowsBashProblemRootFind {
			return best
		}
	}
	if got := scanWindowsGitBashIf(clause.Else, base); got > best {
		best = got
	}
	return best
}

func scanWindowsGitBashEmbedded(node syntax.Node, base windowsFindShellState) windowsBashProblemKind {
	if node == nil {
		return windowsBashProblemNone
	}
	best := windowsBashProblemNone
	syntax.Walk(node, func(n syntax.Node) bool {
		if best == windowsBashProblemRootFind || n == nil {
			return false
		}
		switch sub := n.(type) {
		case *syntax.CmdSubst:
			subState := base
			if got := scanWindowsGitBashStmts(sub.Stmts, &subState); got > best {
				best = got
			}
			return false
		case *syntax.ProcSubst:
			subState := base
			if got := scanWindowsGitBashStmts(sub.Stmts, &subState); got > best {
				best = got
			}
			return false
		}
		return true
	})
	return best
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
	return isPosixEnvAssignmentToken(prefix)
}

func isPosixEnvAssignmentToken(token string) bool {
	eq := strings.IndexByte(token, '=')
	if eq <= 0 {
		return false
	}
	for idx := 0; idx < eq; idx++ {
		c := token[idx]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if (idx == 0 && !isLetter) || (idx > 0 && !isLetter && !isDigit) {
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
