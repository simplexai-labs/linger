package permission

import (
	"path"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isRelativeWindowsGitBashPath(raw string) bool {
	if raw == "" {
		return false
	}
	if raw[0] == '/' || raw[0] == '\\' {
		return false
	}
	if len(raw) >= 2 && isASCIILetter(raw[0]) && raw[1] == ':' {
		return false
	}
	return true
}

func resolvePathTargetFromCWD(word *syntax.Word, cwd windowsFindTargetKind) windowsFindTargetKind {
	if target, handled := classifyWindowsGitBashPathWord(word, 0); handled {
		return target
	}
	return resolveRelativeTokensFromCWD(flattenWordTokens(word), cwd)
}

func resolveLiteralPathTargetFromCWD(raw string, cwd windowsFindTargetKind) windowsFindTargetKind {
	if raw == "" {
		return windowsFindTargetSafe
	}
	return resolveWordTokensFromCWD([]wordToken{{lit: raw}}, cwd, 0)
}

func resolveWordTokensFromCWD(tokens []wordToken, cwd windowsFindTargetKind, depth int) windowsFindTargetKind {
	if target, handled := classifyWordTokens(tokens, depth); handled {
		return target
	}
	return resolveRelativeTokensFromCWD(tokens, cwd)
}

// classifyWindowsGitBashPathWord classifies a Bash word that explicitly names a
// root, drive root, Users directory, or user-home path (including tilde,
// $HOME/$USERPROFILE, cygpath, and drive/Users/$USERNAME forms). The second
// return reports whether the word carried an explicit root/home anchor (even
// when it descended into an explicit safe subdirectory like ~/Downloads), so
// callers do not treat it as relative to cwd.
func classifyWindowsGitBashPathWord(word *syntax.Word, depth int) (windowsFindTargetKind, bool) {
	if word == nil || len(word.Parts) == 0 || depth > 2 {
		return windowsFindTargetSafe, false
	}
	if tildeSuffix, isTilde := extractUnquotedTildeSuffix(word); isTilde {
		return classifyTildeRemainder(word, tildeSuffix), true
	}
	return classifyWordTokens(flattenWordTokens(word), depth)
}

func classifyWordTokens(tokens []wordToken, depth int) (windowsFindTargetKind, bool) {
	if len(tokens) == 0 || depth > 2 {
		return windowsFindTargetSafe, false
	}
	if len(tokens) == 1 && tokens[0].part == nil {
		stripped := stripTrailingWildcardSegment(tokens[0].lit)
		target := classifyLiteralWindowsPath(stripped)
		if target != windowsFindTargetSafe {
			return target, true
		}
		return windowsFindTargetSafe, !isRelativeWindowsGitBashPath(stripped)
	}
	if tokens[0].part != nil {
		baseKind, isBase := classifyDynamicBasePart(tokens[0].part, depth)
		if !isBase {
			return windowsFindTargetSafe, false
		}
		return classifyTargetWithTrailingTokens(baseKind, tokens[1:]), true
	}
	if len(tokens) >= 2 && tokens[0].part == nil && tokens[1].part != nil {
		if isWindowsUsersDirPrefix(tokens[0].lit) && isUserNameParamExp(tokens[1].part) {
			return classifyTargetWithTrailingTokens(windowsFindTargetHome, tokens[2:]), true
		}
	}
	return windowsFindTargetSafe, false
}

func resolveRelativePathFromTarget(relPath string, cwd windowsFindTargetKind) windowsFindTargetKind {
	stripped := stripTrailingWildcardSegment(relPath)
	switch cwd {
	case windowsFindTargetHome:
		return classifyRelativeDepthFromHome("/" + stripped)
	case windowsFindTargetUsers:
		depth, dipped := relativePathDepth(stripped)
		if dipped {
			return windowsFindTargetRoot
		}
		switch depth {
		case 0:
			return windowsFindTargetUsers
		case 1:
			return windowsFindTargetHome
		default:
			return windowsFindTargetSafe
		}
	case windowsFindTargetRoot:
		depth, dipped := relativePathDepth(stripped)
		if dipped || depth == 0 {
			return windowsFindTargetRoot
		}
		rooted := "/" + strings.ReplaceAll(stripped, `\`, "/")
		if target := classifyLiteralWindowsPath(rooted); target != windowsFindTargetSafe {
			return target
		}
		cleaned := strings.TrimPrefix(path.Clean(rooted), "/")
		return classifyAfterDrivePath(cleaned)
	default:
		return windowsFindTargetSafe
	}
}

func resolveRelativeTokensFromCWD(tokens []wordToken, cwd windowsFindTargetKind) windowsFindTargetKind {
	if cwd == windowsFindTargetSafe || len(tokens) == 0 {
		return windowsFindTargetSafe
	}
	if tokens[0].part == nil && !isRelativeWindowsGitBashPath(tokens[0].lit) {
		return windowsFindTargetSafe
	}
	if len(tokens) == 1 && tokens[0].part == nil {
		return resolveRelativePathFromTarget(tokens[0].lit, cwd)
	}
	switch cwd {
	case windowsFindTargetHome:
		if tokens[0].part == nil && classifyRelativeDepthFromHome("/"+stripTrailingWildcardSegment(tokens[0].lit)) == windowsFindTargetRoot {
			return windowsFindTargetRoot
		}
		return windowsFindTargetSafe

	case windowsFindTargetUsers:
		rest := tokens
		if rest[0].part == nil {
			depth, dipped := relativePathDepth(rest[0].lit)
			if dipped {
				return windowsFindTargetRoot
			}
			slashed := strings.ReplaceAll(rest[0].lit, `\`, "/")
			if depth != 0 || !strings.HasSuffix(slashed, "/") {
				return windowsFindTargetSafe
			}
			rest = rest[1:]
		}
		if len(rest) > 0 && isUserNameParamExp(rest[0].part) {
			return classifyTargetWithTrailingTokens(windowsFindTargetHome, rest[1:])
		}
		return windowsFindTargetSafe

	case windowsFindTargetRoot:
		if tokens[0].part == nil {
			_, dipped := relativePathDepth(tokens[0].lit)
			if dipped {
				return windowsFindTargetRoot
			}
			slashed := strings.ReplaceAll(tokens[0].lit, `\`, "/")
			if len(tokens) >= 2 && strings.HasSuffix(slashed, "/") && isUserNameParamExp(tokens[1].part) {
				rooted := "/" + slashed
				if isWindowsUsersDirPrefix(rooted) || strings.EqualFold(path.Clean(rooted), "/users") {
					return classifyTargetWithTrailingTokens(windowsFindTargetHome, tokens[2:])
				}
			}
		}
		return windowsFindTargetSafe
	}
	return windowsFindTargetSafe
}

func extractUnquotedTildeSuffix(word *syntax.Word) (string, bool) {
	first, ok := word.Parts[0].(*syntax.Lit)
	if !ok || !strings.HasPrefix(first.Value, "~") {
		return "", false
	}
	if slash := strings.IndexByte(first.Value, '/'); slash >= 0 {
		prefix := first.Value[:slash]
		if !isHomeTildePrefix(prefix) {
			return "", false
		}
		return first.Value[slash:], true
	}
	if len(word.Parts) != 1 || !isHomeTildePrefix(first.Value) {
		return "", false
	}
	return "", true
}

func isHomeTildePrefix(prefix string) bool {
	if prefix == "~" {
		return true
	}
	if len(prefix) <= 1 || prefix[0] != '~' {
		return false
	}
	// ~+ ($PWD) and ~- ($OLDPWD) are not user-home prefixes, and any backslash
	// quotes the tilde-prefix and suppresses tilde expansion in Bash.
	if prefix[1] == '+' || prefix[1] == '-' || strings.ContainsRune(prefix, '\\') {
		return false
	}
	return true
}

func classifyTildeRemainder(word *syntax.Word, firstSuffix string) windowsFindTargetKind {
	var prefix strings.Builder
	writeUnescapedBashLit(&prefix, firstSuffix, false)
	if len(word.Parts) == 1 {
		return classifyRelativeDepthFromHome(stripTrailingWildcardSegment(prefix.String()))
	}
	rest := flattenWordParts(word.Parts[1:])
	if len(rest) == 0 {
		return classifyRelativeDepthFromHome(stripTrailingWildcardSegment(prefix.String()))
	}
	if rest[0].part == nil {
		prefix.WriteString(rest[0].lit)
		if len(rest) == 1 {
			return classifyRelativeDepthFromHome(stripTrailingWildcardSegment(prefix.String()))
		}
	}
	// Dynamic segment after ~/... — block only if static segments before it
	// already climbed above home (e.g. ~/../$SUB).
	if classifyRelativeDepthFromHome(stripTrailingWildcardSegment(prefix.String())) == windowsFindTargetRoot {
		return windowsFindTargetRoot
	}
	return windowsFindTargetSafe
}

type wordToken struct {
	lit  string
	part syntax.WordPart
}

func unescapeSimpleWordPart(part syntax.WordPart, doubleQuoted bool) (string, bool) {
	switch p := part.(type) {
	case *syntax.Lit:
		var b strings.Builder
		writeUnescapedBashLit(&b, p.Value, doubleQuoted)
		return b.String(), true
	case *syntax.SglQuoted:
		if p.Dollar {
			return "", false
		}
		return p.Value, true
	default:
		return "", false
	}
}

func flattenWordParts(parts []syntax.WordPart) []wordToken {
	var tokens []wordToken
	appendLit := func(s string) {
		if s == "" {
			return
		}
		if len(tokens) > 0 && tokens[len(tokens)-1].part == nil {
			tokens[len(tokens)-1].lit += s
			return
		}
		tokens = append(tokens, wordToken{lit: s})
	}
	consume := func(part syntax.WordPart, doubleQuoted bool) {
		if lit, ok := unescapeSimpleWordPart(part, doubleQuoted); ok {
			appendLit(lit)
			return
		}
		tokens = append(tokens, wordToken{part: part})
	}
	for _, part := range parts {
		if dq, ok := part.(*syntax.DblQuoted); ok {
			for _, inner := range dq.Parts {
				consume(inner, true)
			}
			continue
		}
		consume(part, false)
	}
	return tokens
}

func flattenWordTokens(word *syntax.Word) []wordToken {
	if word == nil {
		return nil
	}
	return flattenWordParts(word.Parts)
}

// literalBashWord evaluates word to its static string value and reports
// whether the entire word is literal. When word contains a dynamic expansion
// (such as $VAR, $(...), or backticks), it returns the static literal prefix
// before that expansion and false.
func literalBashWord(word *syntax.Word) (string, bool) {
	if word == nil {
		return "", false
	}
	tokens := flattenWordTokens(word)
	if len(tokens) == 0 {
		return "", true
	}
	if tokens[0].part != nil {
		return "", false
	}
	return tokens[0].lit, len(tokens) == 1
}

func writeUnescapedBashLit(b *strings.Builder, s string, doubleQuoted bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			next := s[i+1]
			if next == '\n' {
				i++
				continue
			}
			if !doubleQuoted || strings.IndexByte("\"$`\\", next) >= 0 {
				b.WriteByte(next)
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
}

func classifyDynamicBasePart(part syntax.WordPart, depth int) (windowsFindTargetKind, bool) {
	switch p := part.(type) {
	case *syntax.ParamExp:
		if isHomeEnvParamExp(p) {
			return windowsFindTargetHome, true
		}
	case *syntax.CmdSubst:
		return classifyCygpathCmdSubst(p, depth+1)
	}
	return windowsFindTargetSafe, false
}

func classifyCygpathCmdSubst(cs *syntax.CmdSubst, depth int) (windowsFindTargetKind, bool) {
	if cs == nil || len(cs.Stmts) != 1 || depth > 2 {
		return windowsFindTargetSafe, false
	}
	call, ok := cs.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) < 2 {
		return windowsFindTargetSafe, false
	}
	prog, ok := literalBashWord(call.Args[0])
	if !ok {
		return windowsFindTargetSafe, false
	}
	base := strings.ToLower(path.Base(strings.ReplaceAll(prog, `\`, "/")))
	if base != "cygpath" && base != "cygpath.exe" {
		return windowsFindTargetSafe, false
	}
	idx := 1
	for idx < len(call.Args) {
		opt, ok := literalBashWord(call.Args[idx])
		if !ok {
			break
		}
		if opt == "--" {
			idx++
			break
		}
		if !strings.HasPrefix(opt, "-") || opt == "-" {
			break
		}
		if opt == "-f" || opt == "--file" || opt == "-t" || opt == "--type" {
			idx += 2
			continue
		}
		idx++
	}
	if idx != len(call.Args)-1 {
		return windowsFindTargetSafe, false
	}
	target, handled := classifyWindowsGitBashPathWord(call.Args[idx], depth)
	if !handled || target == windowsFindTargetSafe {
		return windowsFindTargetSafe, false
	}
	return target, true
}

func classifyTargetWithTrailingTokens(base windowsFindTargetKind, rest []wordToken) windowsFindTargetKind {
	if len(rest) == 0 {
		return base
	}
	if rest[0].part != nil {
		return windowsFindTargetSafe
	}
	slashed := strings.ReplaceAll(rest[0].lit, `\`, "/")
	if !strings.HasPrefix(slashed, "/") {
		return windowsFindTargetSafe
	}
	withDot := make([]wordToken, len(rest))
	copy(withDot, rest)
	withDot[0].lit = "." + rest[0].lit
	return resolveRelativeTokensFromCWD(withDot, base)
}

func relativePathDepth(raw string) (int, bool) {
	slashed := strings.ReplaceAll(raw, `\`, "/")
	depth := 0
	for _, seg := range strings.Split(slashed, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			depth--
			if depth < 0 {
				return depth, true
			}
		default:
			depth++
		}
	}
	return depth, false
}

// stripTrailingWildcardSegment peels trailing glob segments (containing '*' or
// '?') off a path so root/drive/Users/home globs (such as /*, /c/*, C:/*, C:\*,
// ~/*, or bare *) resolve to their parent directory while explicit
// subdirectories (such as ~/Downloads/* or ./playground/room1/*.log) remain safe.
func stripTrailingWildcardSegment(raw string) string {
	if !strings.ContainsAny(raw, "*?") {
		return raw
	}
	cur := strings.ReplaceAll(raw, `\`, "/")
	for strings.ContainsAny(cur, "*?") {
		trimmed := strings.TrimRight(cur, "/")
		if trimmed == "" {
			return "/"
		}
		slash := strings.LastIndexByte(trimmed, '/')
		if slash < 0 {
			if len(trimmed) >= 2 && isASCIILetter(trimmed[0]) && trimmed[1] == ':' {
				return trimmed[:2]
			}
			return "."
		}
		last := trimmed[slash+1:]
		if !strings.ContainsAny(last, "*?") {
			return cur
		}
		if slash == 0 {
			return "/"
		}
		cur = trimmed[:slash]
	}
	return cur
}

// classifyRelativeDepthFromHome evaluates a suffix rooted at a user home
// directory without letting path.Clean erase climbs above home. Returning
// windowsFindTargetRoot means traversal climbs above home (e.g. /.. or
// /../.. or /../other); windowsFindTargetHome means depth 0 (home itself);
// windowsFindTargetSafe means an explicit subdirectory below home.
func classifyRelativeDepthFromHome(suffix string) windowsFindTargetKind {
	if suffix == "" {
		return windowsFindTargetHome
	}
	slashed := strings.ReplaceAll(suffix, `\`, "/")
	if !strings.HasPrefix(slashed, "/") {
		return windowsFindTargetSafe
	}
	depth, dipped := relativePathDepth(slashed)
	if dipped {
		return windowsFindTargetRoot
	}
	if depth == 0 {
		return windowsFindTargetHome
	}
	return windowsFindTargetSafe
}

// splitWindowsDrivePath strips a Windows drive prefix (<letter>: or /<letter>)
// from raw (normalizing backslashes) and returns the cleaned relative path
// below the drive root (empty string for the drive root itself).
func splitWindowsDrivePath(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	slashed := strings.ReplaceAll(raw, `\`, "/")
	if len(slashed) >= 2 && isASCIILetter(slashed[0]) && slashed[1] == ':' {
		rest := slashed[2:]
		if rest == "" {
			return "", true
		}
		if !strings.HasPrefix(rest, "/") {
			return "", false
		}
		cleaned := path.Clean(rest)
		if cleaned == "/" {
			return "", true
		}
		return strings.TrimPrefix(cleaned, "/"), true
	}
	if !strings.HasPrefix(slashed, "/") {
		return "", false
	}
	cleaned := path.Clean(slashed)
	if len(cleaned) < 2 || cleaned[0] != '/' || !isASCIILetter(cleaned[1]) {
		return "", false
	}
	if len(cleaned) == 2 {
		return "", true
	}
	if cleaned[2] != '/' {
		return "", false
	}
	return cleaned[3:], true
}

func classifyLiteralWindowsPath(raw string) windowsFindTargetKind {
	if raw == "" {
		return windowsFindTargetSafe
	}
	if afterDrive, ok := splitWindowsDrivePath(raw); ok {
		if afterDrive == "" {
			return windowsFindTargetRoot
		}
		return classifyAfterDrivePath(afterDrive)
	}
	slashed := strings.ReplaceAll(raw, `\`, "/")
	if !strings.HasPrefix(slashed, "/") {
		return windowsFindTargetSafe
	}
	cleaned := path.Clean(slashed)
	if cleaned == "/" || cleaned == "/proc" || strings.HasPrefix(cleaned, "/proc/") {
		return windowsFindTargetRoot
	}
	return windowsFindTargetSafe
}

func classifyAfterDrivePath(afterDrive string) windowsFindTargetKind {
	parts := strings.Split(afterDrive, "/")
	if !strings.EqualFold(parts[0], "users") {
		return windowsFindTargetSafe
	}
	if len(parts) == 1 {
		return windowsFindTargetUsers
	}
	if len(parts) == 2 && parts[1] != "" {
		return windowsFindTargetHome
	}
	return windowsFindTargetSafe
}

func isWindowsUsersDirPrefix(raw string) bool {
	if raw == "" {
		return false
	}
	slashed := strings.ReplaceAll(raw, `\`, "/")
	if !strings.HasSuffix(slashed, "/") {
		return false
	}
	afterDrive, ok := splitWindowsDrivePath(slashed)
	return ok && strings.EqualFold(afterDrive, "users")
}

func isUserNameParamExp(part syntax.WordPart) bool {
	p, ok := part.(*syntax.ParamExp)
	if !ok || p == nil || p.Param == nil {
		return false
	}
	if p.Excl || p.Length || p.Width || p.Index != nil || p.Slice != nil || p.Repl != nil || p.Names != 0 || p.Exp != nil {
		return false
	}
	return strings.EqualFold(p.Param.Value, "USERNAME") || p.Param.Value == "USER"
}

func isHomeEnvParamExp(p *syntax.ParamExp) bool {
	if p == nil || p.Param == nil {
		return false
	}
	// Allow Repl (e.g. ${USERPROFILE//\\//}) for backslash-to-slash conversion.
	if p.Excl || p.Length || p.Width || p.Index != nil || p.Slice != nil || p.Names != 0 || p.Exp != nil {
		return false
	}
	return p.Param.Value == "HOME" || strings.EqualFold(p.Param.Value, "USERPROFILE")
}
