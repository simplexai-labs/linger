package permission

import (
	"path"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// WindowsGitBashWideTraversalMessage refuses a recursive or full-tree Git Bash
// command (grep, rg, du, ls -R, tree) targeting /, /proc, a Windows drive root,
// Users directory, or user home root that can hang on MSYS2 /proc/registry or
// NTFS junctions and AppData.
const WindowsGitBashWideTraversalMessage = "Not run: recursive or full-tree traversal of /, /proc, a Windows drive root, Users directory, or a user home root in Windows Git Bash hangs on MSYS2 /proc/registry or NTFS junctions and AppData. Scope the command to . or an explicit subdirectory (for example ./playground/<task> or ~/Downloads), or bound rg with --max-depth (<= 1 on a drive/Users root, <= 2 on a home root, without -L)."

// WindowsGitBashLiteralNulMessage refuses a Windows Git Bash output redirection
// targeting literal NUL instead of POSIX /dev/null.
const WindowsGitBashLiteralNulMessage = "Not run: redirecting output to NUL in Windows Git Bash creates a literal 'NUL' file or fails on a Win32 device path. Use /dev/null instead (for example > /dev/null or 2>/dev/null)."

const windowsGitBashRootMaxDepth = 1

type unixFlagMode uint8

const (
	unixFlagBool unixFlagMode = iota
	unixFlagValue
)

type unixFlagSpec struct {
	longFlags       map[string]unixFlagMode
	shortValueFlags string
	skipLiteral     func(opt string) bool
}

type unixFlagHandlers struct {
	onLong  func(name, value string, literal bool)
	onShort func(flag byte, value string, literal bool)
}

var (
	// --color / --colour take only an optional =WHEN value in GNU grep and
	// never consume the next argument.
	grepFlagSpec = unixFlagSpec{
		longFlags: map[string]unixFlagMode{
			"--recursive":             unixFlagBool,
			"--dereference-recursive": unixFlagBool,
			"--directories":           unixFlagValue,
			"--regexp":                unixFlagValue,
			"--file":                  unixFlagValue,
			"--max-count":             unixFlagValue,
			"--after-context":         unixFlagValue,
			"--before-context":        unixFlagValue,
			"--context":               unixFlagValue,
			"--include":               unixFlagValue,
			"--exclude":               unixFlagValue,
			"--exclude-from":          unixFlagValue,
			"--exclude-dir":           unixFlagValue,
			"--devices":               unixFlagValue,
			"--binary-files":          unixFlagValue,
			"--label":                 unixFlagValue,
			"--group-separator":       unixFlagValue,
		},
		shortValueFlags: "defmABCD",
	}

	rgFlagSpec = unixFlagSpec{
		longFlags: map[string]unixFlagMode{
			"--follow":                  unixFlagBool,
			"--no-follow":               unixFlagBool,
			"--files":                   unixFlagBool,
			"--max-depth":               unixFlagValue,
			"--maxdepth":                unixFlagValue,
			"--regexp":                  unixFlagValue,
			"--file":                    unixFlagValue,
			"--glob":                    unixFlagValue,
			"--iglob":                   unixFlagValue,
			"--type":                    unixFlagValue,
			"--type-not":                unixFlagValue,
			"--type-add":                unixFlagValue,
			"--type-clear":              unixFlagValue,
			"--max-count":               unixFlagValue,
			"--max-columns":             unixFlagValue,
			"--max-filesize":            unixFlagValue,
			"--after-context":           unixFlagValue,
			"--before-context":          unixFlagValue,
			"--context":                 unixFlagValue,
			"--context-separator":       unixFlagValue,
			"--field-context-separator": unixFlagValue,
			"--field-match-separator":   unixFlagValue,
			"--encoding":                unixFlagValue,
			"--threads":                 unixFlagValue,
			"--replace":                 unixFlagValue,
			"--color":                   unixFlagValue,
			"--colors":                  unixFlagValue,
			"--engine":                  unixFlagValue,
			"--sort":                    unixFlagValue,
			"--sortr":                   unixFlagValue,
			"--ignore-file":             unixFlagValue,
			"--pre":                     unixFlagValue,
			"--pre-glob":                unixFlagValue,
			"--hostname-bin":            unixFlagValue,
			"--path-separator":          unixFlagValue,
			"--dfa-size-limit":          unixFlagValue,
			"--regex-size-limit":        unixFlagValue,
		},
		shortValueFlags: "defgtTmABCEjMr",
	}

	// --time takes only an optional =WORD value in GNU du and never consumes
	// the next argument.
	duFlagSpec = unixFlagSpec{
		longFlags: map[string]unixFlagMode{
			"--max-depth":    unixFlagValue,
			"--block-size":   unixFlagValue,
			"--threshold":    unixFlagValue,
			"--exclude":      unixFlagValue,
			"--exclude-from": unixFlagValue,
			"--time-style":   unixFlagValue,
			"--files0-from":  unixFlagValue,
		},
		shortValueFlags: "dBtX",
	}

	// --color and --hyperlink take only optional =WHEN values in GNU ls and
	// never consume the next argument.
	lsFlagSpec = unixFlagSpec{
		longFlags: map[string]unixFlagMode{
			"--recursive":       unixFlagBool,
			"--block-size":      unixFlagValue,
			"--format":          unixFlagValue,
			"--hide":            unixFlagValue,
			"--ignore":          unixFlagValue,
			"--indicator-style": unixFlagValue,
			"--quoting-style":   unixFlagValue,
			"--sort":            unixFlagValue,
			"--tabsize":         unixFlagValue,
			"--time":            unixFlagValue,
			"--time-style":      unixFlagValue,
			"--width":           unixFlagValue,
		},
		shortValueFlags: "ITw",
	}

	treeFlagSpec = unixFlagSpec{
		longFlags: map[string]unixFlagMode{
			"--charset":   unixFlagValue,
			"--sort":      unixFlagValue,
			"--timefmt":   unixFlagValue,
			"--filelimit": unixFlagValue,
			"--infofile":  unixFlagValue,
			"--fromfile":  unixFlagValue,
		},
		shortValueFlags: "LPIoHT",
		skipLiteral:     isWindowsTreeSwitch,
	}
)

func isWindowsTreeSwitch(opt string) bool {
	// Windows System32\tree.com switches (/F, /A, /?).
	return strings.EqualFold(opt, "/f") || strings.EqualFold(opt, "/a") || opt == "/?"
}

func parseUnixFlags(args []*syntax.Word, spec unixFlagSpec, handlers unixFlagHandlers) []*syntax.Word {
	endOpts := false
	var positional []*syntax.Word

	for i := 0; i < len(args); i++ {
		if endOpts {
			positional = append(positional, args[i])
			continue
		}
		opt, ok := literalBashWord(args[i])
		if !ok {
			if strings.HasPrefix(opt, "--") {
				if name, _, hasEq := strings.Cut(opt, "="); hasEq {
					if handlers.onLong != nil {
						handlers.onLong(name, "", false)
					}
					continue
				}
			} else if len(opt) >= 2 && opt[0] == '-' {
				absorbed := false
				for idx := 1; idx < len(opt); idx++ {
					ch := opt[idx]
					if strings.IndexByte(spec.shortValueFlags, ch) >= 0 {
						if handlers.onShort != nil {
							handlers.onShort(ch, "", false)
						}
						absorbed = true
						break
					}
					if handlers.onShort != nil {
						handlers.onShort(ch, "", false)
					}
				}
				if absorbed {
					continue
				}
			}
			positional = append(positional, args[i])
			continue
		}
		if opt == "--" {
			endOpts = true
			continue
		}
		if spec.skipLiteral != nil && spec.skipLiteral(opt) {
			continue
		}
		if !strings.HasPrefix(opt, "-") || opt == "-" {
			positional = append(positional, args[i])
			continue
		}
		if strings.HasPrefix(opt, "--") {
			name, val, hasEq := strings.Cut(opt, "=")
			mode, known := spec.longFlags[name]
			if known && mode == unixFlagValue {
				if hasEq {
					if handlers.onLong != nil {
						handlers.onLong(name, val, true)
					}
				} else if i+1 < len(args) {
					i++
					nextVal, nextOK := literalBashWord(args[i])
					if handlers.onLong != nil {
						handlers.onLong(name, nextVal, nextOK)
					}
				} else if handlers.onLong != nil {
					handlers.onLong(name, "", false)
				}
			} else if known && handlers.onLong != nil {
				handlers.onLong(name, val, hasEq)
			}
			continue
		}
		flags := opt[1:]
		for idx := 0; idx < len(flags); idx++ {
			ch := flags[idx]
			if strings.IndexByte(spec.shortValueFlags, ch) >= 0 {
				if idx < len(flags)-1 {
					if handlers.onShort != nil {
						handlers.onShort(ch, flags[idx+1:], true)
					}
				} else if i+1 < len(args) {
					i++
					nextVal, nextOK := literalBashWord(args[i])
					if handlers.onShort != nil {
						handlers.onShort(ch, nextVal, nextOK)
					}
				} else if handlers.onShort != nil {
					handlers.onShort(ch, "", false)
				}
				break
			}
			if handlers.onShort != nil {
				handlers.onShort(ch, "", false)
			}
		}
	}

	return positional
}

func isLiteralNulRedir(redir *syntax.Redirect) bool {
	if redir == nil || redir.Word == nil {
		return false
	}
	switch redir.Op {
	case syntax.RdrOut, syntax.AppOut, syntax.RdrAll, syntax.AppAll, syntax.RdrClob:
	default:
		return false
	}
	if lit, ok := literalBashWord(redir.Word); ok && isLiteralNulPath(lit) {
		return true
	}
	if len(redir.Word.Parts) == 1 {
		if rawLit, ok := redir.Word.Parts[0].(*syntax.Lit); ok && isLiteralNulPath(rawLit.Value) {
			return true
		}
	}
	return false
}

func isLiteralNulPath(raw string) bool {
	slashed := strings.TrimRight(strings.ReplaceAll(raw, `\`, "/"), "/")
	if len(slashed) >= 2 && isASCIILetter(slashed[0]) && slashed[1] == ':' {
		slashed = slashed[2:]
	}
	if slashed == "" {
		return false
	}
	return strings.EqualFold(path.Base(slashed), "nul")
}

func isWideTraversalBashCall(call *syntax.CallExpr, cwd windowsFindTargetKind) bool {
	if call == nil || len(call.Args) == 0 {
		return false
	}
	i, callCwd, ok := unwrapFindWrappers(call.Args, cwd)
	if !ok || i >= len(call.Args) {
		return false
	}
	prog, ok := literalBashWord(call.Args[i])
	if !ok || prog == "" || strings.HasSuffix(prog, "/") || strings.HasSuffix(prog, `\`) {
		return false
	}
	base := strings.ToLower(path.Base(strings.ReplaceAll(prog, `\`, "/")))
	args := call.Args[i+1:]
	switch base {
	case "grep", "grep.exe", "egrep", "egrep.exe", "fgrep", "fgrep.exe":
		return isWideGrepCall(args, callCwd)
	case "rg", "rg.exe":
		return isWideRgCall(args, callCwd)
	case "du", "du.exe":
		return isWideDuCall(args, callCwd)
	case "ls", "ls.exe":
		return isWideLsCall(args, callCwd)
	case "tree", "tree.exe", "tree.com":
		return isWideTreeCall(args, callCwd)
	default:
		return false
	}
}

func broadestBashTarget(paths []*syntax.Word, callCwd windowsFindTargetKind) windowsFindTargetKind {
	if len(paths) == 0 {
		return callCwd
	}
	broadest := windowsFindTargetSafe
	for _, p := range paths {
		if target := resolvePathTargetFromCWD(p, callCwd); target > broadest {
			broadest = target
			if broadest == windowsFindTargetRoot {
				return broadest
			}
		}
	}
	return broadest
}

func isWideGrepCall(args []*syntax.Word, callCwd windowsFindTargetKind) bool {
	recursive := false
	hasExplicitPattern := false

	positional := parseUnixFlags(args, grepFlagSpec, unixFlagHandlers{
		onLong: func(name, value string, literal bool) {
			switch name {
			case "--recursive", "--dereference-recursive":
				recursive = true
			case "--directories":
				if literal && value == "recurse" {
					recursive = true
				}
			case "--regexp", "--file":
				hasExplicitPattern = true
			}
		},
		onShort: func(flag byte, value string, literal bool) {
			switch flag {
			case 'r', 'R':
				recursive = true
			case 'd':
				if literal && value == "recurse" {
					recursive = true
				}
			case 'e', 'f':
				hasExplicitPattern = true
			}
		},
	})

	if !recursive {
		return false
	}
	paths := positional
	if !hasExplicitPattern && len(paths) > 0 {
		paths = paths[1:]
	}
	return broadestBashTarget(paths, callCwd) != windowsFindTargetSafe
}

func isWideRgCall(args []*syntax.Word, callCwd windowsFindTargetKind) bool {
	followSymlinks := false
	maxDepth := -1
	hasExplicitPattern := false

	updateDepth := func(value string, literal bool) {
		maxDepth = -1
		if literal {
			if parsed, valid := parseNonNegativeASCIIInt(value); valid {
				maxDepth = parsed
			}
		}
	}

	positional := parseUnixFlags(args, rgFlagSpec, unixFlagHandlers{
		onLong: func(name, value string, literal bool) {
			switch name {
			case "--follow":
				followSymlinks = true
			case "--no-follow":
				followSymlinks = false
			case "--files", "--regexp", "--file":
				hasExplicitPattern = true
			case "--max-depth", "--maxdepth":
				updateDepth(value, literal)
			}
		},
		onShort: func(flag byte, value string, literal bool) {
			switch flag {
			case 'L':
				followSymlinks = true
			case 'd':
				updateDepth(value, literal)
			case 'e', 'f':
				hasExplicitPattern = true
			}
		},
	})

	paths := positional
	if !hasExplicitPattern && len(paths) > 0 {
		paths = paths[1:]
	}
	target := broadestBashTarget(paths, callCwd)
	switch target {
	case windowsFindTargetRoot, windowsFindTargetUsers:
		return followSymlinks || maxDepth < 0 || maxDepth > windowsGitBashRootMaxDepth
	case windowsFindTargetHome:
		return followSymlinks || maxDepth < 0 || maxDepth > windowsGitBashHomeMaxDepth
	default:
		return false
	}
}

func isWideDuCall(args []*syntax.Word, callCwd windowsFindTargetKind) bool {
	paths := parseUnixFlags(args, duFlagSpec, unixFlagHandlers{})
	return broadestBashTarget(paths, callCwd) != windowsFindTargetSafe
}

func isWideLsCall(args []*syntax.Word, callCwd windowsFindTargetKind) bool {
	recursive := false
	paths := parseUnixFlags(args, lsFlagSpec, unixFlagHandlers{
		onLong: func(name, _ string, _ bool) {
			if name == "--recursive" {
				recursive = true
			}
		},
		onShort: func(flag byte, _ string, _ bool) {
			if flag == 'R' {
				recursive = true
			}
		},
	})
	if !recursive {
		return false
	}
	return broadestBashTarget(paths, callCwd) != windowsFindTargetSafe
}

func isWideTreeCall(args []*syntax.Word, callCwd windowsFindTargetKind) bool {
	paths := parseUnixFlags(args, treeFlagSpec, unixFlagHandlers{})
	return broadestBashTarget(paths, callCwd) != windowsFindTargetSafe
}
