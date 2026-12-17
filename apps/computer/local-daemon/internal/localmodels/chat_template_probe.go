package localmodels

import (
	"regexp"
	"strings"
)

type jinjaTokenKind int

const (
	jinjaTokenStmt jinjaTokenKind = iota
	jinjaTokenOutput
)

type jinjaToken struct {
	kind jinjaTokenKind
	body string
}

type systemBranchVerdict int

const (
	systemBranchUnsupported systemBranchVerdict = iota
	systemBranchSupported
	systemBranchRejected
)

type positionGuardKind int

const (
	positionGuardNone positionGuardKind = iota
	positionGuardFirstOnly
	positionGuardNonFirst
	positionGuardUnknown
)

var (
	multiSystemTemplateRejectionPhrases = []string{
		"system message must be",
		"system messages must be",
		"system message is only allowed",
		"system message may only",
		"only allowed at the beginning",
		"only at the beginning",
		"system role not supported",
		"system role is not supported",
		"only one system message",
		"multiple system messages",
		"must alternate",
		"system message cannot follow",
	}

	jinjaForMessagesPattern        = regexp.MustCompile(`^for\s+([A-Za-z_][A-Za-z0-9_]*)\s+in\s+messages$`)
	jinjaFirstMessageAccessRegex   = regexp.MustCompile(`\bmessages\s*\[\s*0\s*\]`)
	jinjaLeadingSkipGuardPattern   = regexp.MustCompile(`\bloop\.(?:index0\s*(?:>=|>)|index\s*>)\s*[A-Za-z_]`)
	jinjaNonFirstConditionRegex    = regexp.MustCompile(`(?:\bnot\s+loop\.first\b|\bloop\.first\s*(?:==\s*false|is\s+false)\b|\bloop\.index0\s*(?:>\s*0|!=\s*0|>=\s*1)\b|\bloop\.index\s*(?:>\s*1|!=\s*1|>=\s*2)\b)`)
	jinjaFirstOnlyConditionRegex   = regexp.MustCompile(`(?:\bloop\.first\b|\bloop\.index0\s*(?:==\s*0|<\s*1|<=\s*0)\b|\bloop\.index\s*(?:==\s*1|<\s*2|<=\s*1)\b|\bnot\s+loop\.index0\b|\bmessages\s*\[\s*0\s*\])`)
	jinjaNamespaceStateGuardRegex  = regexp.MustCompile(`\b[A-Za-z_]*ns\.[A-Za-z_][A-Za-z0-9_]*\b`)
	jinjaContentPresenceGuardRegex = regexp.MustCompile(`(?i)^(?:[A-Za-z_][A-Za-z0-9_]*(?:\.content|\[\s*['"]content['"]\s*\]|\.get\(\s*['"]content['"][^)]*\))|content)(?:\s+is\s+(?:string|defined|not\s+none))?$`)
	jinjaNegatedSystemRegex        = regexp.MustCompile(`(?i)(?:!=\s*['"]system['"]|\bnot\s+in\s*[\(\[][^\)\]]*['"]system['"]|\bnot\s*\([^)]*['"]system['"])`)
	jinjaRoleEqSystemRegex         = regexp.MustCompile(`(?i)\b(?:[A-Za-z_][A-Za-z0-9_]*(?:\.role|\[\s*['"]role['"]\s*\]|\.get\(\s*['"]role['"][^)]*\))|role)\s*==\s*['"]system['"]`)
	jinjaRoleInSystemRegex         = regexp.MustCompile(`(?i)\b(?:[A-Za-z_][A-Za-z0-9_]*(?:\.role|\[\s*['"]role['"]\s*\]|\.get\(\s*['"]role['"][^)]*\))|role)\s+in\s*[\(\[][^\)\]]*['"]system['"][^\)\]]*[\)\]]`)
	jinjaOutputContentHintRegex    = regexp.MustCompile(`(?i)\b(?:content|render_content|visible_text)\b`)
)

// classifyLlamaPropsMultiSystem reports whether a llama.cpp /props document's
// chat_template explicitly renders non-first system messages.
func classifyLlamaPropsMultiSystem(doc map[string]any) bool {
	if doc == nil {
		return false
	}
	template, _ := doc["chat_template"].(string)
	return supportsMultiSystemMessagesFromTemplate(template)
}

// supportsMultiSystemMessagesFromTemplate inspects a live llama.cpp /props
// Jinja chat_template fail-closed and returns true only when the template does
// not reject non-first system messages and explicitly renders non-first
// role="system" messages inside its message loop.
func supportsMultiSystemMessagesFromTemplate(chatTemplate string) bool {
	if strings.TrimSpace(chatTemplate) == "" {
		return false
	}
	tokens, nonComment := tokenizeJinjaTemplate(chatTemplate)
	if len(tokens) == 0 {
		return false
	}
	lower := strings.ToLower(nonComment)
	for _, phrase := range multiSystemTemplateRejectionPhrases {
		if strings.Contains(lower, phrase) {
			return false
		}
	}

	macroDepth := 0
	consumesFirstSystem := false
	foundSupported := false
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.kind != jinjaTokenStmt {
			if macroDepth == 0 && jinjaFirstMessageAccessRegex.MatchString(tok.body) {
				consumesFirstSystem = true
			}
			continue
		}
		stmt := normalizeJinjaSpaces(tok.body)
		switch {
		case isJinjaKeyword(stmt, "macro"):
			macroDepth++
			continue
		case isJinjaKeyword(stmt, "endmacro"):
			if macroDepth > 0 {
				macroDepth--
			}
			continue
		}
		if macroDepth > 0 {
			continue
		}
		if match := jinjaForMessagesPattern.FindStringSubmatch(stmt); len(match) == 2 {
			loopVar := match[1]
			endIdx := findMatchingJinjaEndFor(tokens, i)
			if endIdx <= i {
				return false
			}
			verdict := inspectMessagesLoopForMultiSystem(tokens[i+1:endIdx], loopVar, consumesFirstSystem)
			if verdict == systemBranchRejected {
				return false
			}
			if verdict == systemBranchSupported {
				foundSupported = true
			}
			i = endIdx
			continue
		}
		if jinjaFirstMessageAccessRegex.MatchString(stmt) {
			consumesFirstSystem = true
		}
	}
	return foundSupported
}

func tokenizeJinjaTemplate(template string) ([]jinjaToken, string) {
	var tokens []jinjaToken
	var nonComment strings.Builder
	nonComment.Grow(len(template))

	for i := 0; i < len(template); {
		if i+1 < len(template) && template[i] == '{' {
			switch template[i+1] {
			case '#':
				end := strings.Index(template[i+2:], "#}")
				if end < 0 {
					return tokens, nonComment.String()
				}
				i += 2 + end + 2
				continue
			case '%', '{':
				open := template[i+1]
				closeChar := byte('%')
				kind := jinjaTokenStmt
				if open == '{' {
					closeChar = '}'
					kind = jinjaTokenOutput
				}
				end := findJinjaTagEnd(template, i+2, closeChar)
				if end < 0 {
					nonComment.WriteString(template[i:])
					return tokens, nonComment.String()
				}
				nonComment.WriteString(template[i : end+2])
				rawBody := template[i+2 : end]
				rawBody = strings.TrimPrefix(rawBody, "-")
				rawBody = strings.TrimSuffix(rawBody, "-")
				rawBody = strings.TrimSpace(rawBody)
				tokens = append(tokens, jinjaToken{kind: kind, body: rawBody})
				i = end + 2
				continue
			}
		}
		nonComment.WriteByte(template[i])
		i++
	}
	return tokens, nonComment.String()
}

func findJinjaTagEnd(s string, start int, closeChar byte) int {
	var quote byte
	for i := start; i+1 < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			continue
		}
		if ch == closeChar && s[i+1] == '}' {
			return i
		}
	}
	return -1
}

func normalizeJinjaSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func isJinjaKeyword(stmt, kw string) bool {
	if stmt == kw {
		return true
	}
	if !strings.HasPrefix(stmt, kw) || len(stmt) <= len(kw) {
		return false
	}
	next := stmt[len(kw)]
	return next == ' ' || next == '(' || next == '\t'
}

func findMatchingJinjaEndFor(tokens []jinjaToken, forIdx int) int {
	depth := 1
	for i := forIdx + 1; i < len(tokens); i++ {
		if tokens[i].kind != jinjaTokenStmt {
			continue
		}
		stmt := normalizeJinjaSpaces(tokens[i].body)
		switch {
		case isJinjaKeyword(stmt, "for"):
			depth++
		case isJinjaKeyword(stmt, "endfor"):
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func findJinjaBranchEnd(tokens []jinjaToken, startIdx int) int {
	depth := 0
	for i := startIdx; i < len(tokens); i++ {
		if tokens[i].kind != jinjaTokenStmt {
			continue
		}
		stmt := normalizeJinjaSpaces(tokens[i].body)
		switch {
		case isJinjaKeyword(stmt, "if"):
			depth++
		case isJinjaKeyword(stmt, "elif"), isJinjaKeyword(stmt, "else"):
			if depth == 0 {
				return i
			}
		case isJinjaKeyword(stmt, "endif"):
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return len(tokens)
}

func inspectMessagesLoopForMultiSystem(loopTokens []jinjaToken, loopVar string, consumesFirstSystem bool) systemBranchVerdict {
	type outerIfFrame struct {
		skipsLeading bool
		posGuard     positionGuardKind
	}
	var ifStack []outerIfFrame
	nestedForDepth := 0
	foundSupported := false

	isSkippedByLeadingGuard := func() bool {
		for _, frame := range ifStack {
			if frame.skipsLeading {
				return true
			}
		}
		return false
	}

	combineOuterGuard := func(condGuard positionGuardKind) positionGuardKind {
		result := condGuard
		for _, frame := range ifStack {
			if frame.posGuard == positionGuardFirstOnly || frame.posGuard == positionGuardUnknown {
				return frame.posGuard
			}
			if frame.posGuard == positionGuardNonFirst && result == positionGuardNone {
				result = positionGuardNonFirst
			}
		}
		return result
	}

	for i := 0; i < len(loopTokens); i++ {
		tok := loopTokens[i]
		if tok.kind != jinjaTokenStmt {
			continue
		}
		stmt := normalizeJinjaSpaces(tok.body)
		switch {
		case isJinjaKeyword(stmt, "for"):
			nestedForDepth++
			continue
		case isJinjaKeyword(stmt, "endfor"):
			if nestedForDepth > 0 {
				nestedForDepth--
			}
			continue
		}
		if nestedForDepth > 0 {
			continue
		}
		switch {
		case isJinjaKeyword(stmt, "if"):
			cond := strings.TrimSpace(strings.TrimPrefix(stmt, "if"))
			if isSystemRoleCondition(cond, loopVar) {
				branchEnd := findJinjaBranchEnd(loopTokens, i+1)
				verdict := analyzeSystemBranch(loopTokens[i+1:branchEnd], loopVar, combineOuterGuard(classifyPositionGuard(cond)), consumesFirstSystem, isSkippedByLeadingGuard())
				if verdict == systemBranchRejected {
					return systemBranchRejected
				}
				if verdict == systemBranchSupported {
					foundSupported = true
				}
				ifStack = append(ifStack, outerIfFrame{skipsLeading: false, posGuard: positionGuardNone})
				i = branchEnd - 1
				continue
			}
			ifStack = append(ifStack, outerIfFrame{
				skipsLeading: jinjaLeadingSkipGuardPattern.MatchString(cond),
				posGuard:     classifyInnerGuard(cond),
			})
		case isJinjaKeyword(stmt, "elif"):
			cond := strings.TrimSpace(strings.TrimPrefix(stmt, "elif"))
			if isSystemRoleCondition(cond, loopVar) {
				if len(ifStack) > 0 {
					ifStack[len(ifStack)-1] = outerIfFrame{skipsLeading: false, posGuard: positionGuardNone}
				}
				branchEnd := findJinjaBranchEnd(loopTokens, i+1)
				verdict := analyzeSystemBranch(loopTokens[i+1:branchEnd], loopVar, combineOuterGuard(classifyPositionGuard(cond)), consumesFirstSystem, isSkippedByLeadingGuard())
				if verdict == systemBranchRejected {
					return systemBranchRejected
				}
				if verdict == systemBranchSupported {
					foundSupported = true
				}
				i = branchEnd - 1
				continue
			}
			if len(ifStack) > 0 {
				ifStack[len(ifStack)-1] = outerIfFrame{
					skipsLeading: jinjaLeadingSkipGuardPattern.MatchString(cond),
					posGuard:     classifyInnerGuard(cond),
				}
			}
		case isJinjaKeyword(stmt, "else"):
			if len(ifStack) > 0 {
				frame := &ifStack[len(ifStack)-1]
				frame.skipsLeading = false
				switch frame.posGuard {
				case positionGuardFirstOnly:
					frame.posGuard = positionGuardNonFirst
				case positionGuardNonFirst:
					frame.posGuard = positionGuardFirstOnly
				default:
					frame.posGuard = positionGuardUnknown
				}
			}
		case isJinjaKeyword(stmt, "endif"):
			if len(ifStack) > 0 {
				ifStack = ifStack[:len(ifStack)-1]
			}
		}
	}
	if foundSupported {
		return systemBranchSupported
	}
	return systemBranchUnsupported
}

func isSystemRoleCondition(cond, loopVar string) bool {
	if strings.TrimSpace(cond) == "" {
		return false
	}
	if jinjaNegatedSystemRegex.MatchString(cond) {
		return false
	}
	if !jinjaRoleEqSystemRegex.MatchString(cond) && !jinjaRoleInSystemRegex.MatchString(cond) {
		return false
	}
	lower := strings.ToLower(cond)
	return strings.Contains(lower, strings.ToLower(loopVar)) || strings.Contains(lower, "role")
}

func classifyPositionGuard(cond string) positionGuardKind {
	if jinjaNonFirstConditionRegex.MatchString(cond) {
		return positionGuardNonFirst
	}
	if jinjaFirstOnlyConditionRegex.MatchString(cond) {
		return positionGuardFirstOnly
	}
	if jinjaNamespaceStateGuardRegex.MatchString(cond) {
		return positionGuardUnknown
	}
	return positionGuardNone
}

// classifyInnerGuard classifies nested if/elif guards fail-closed: only known
// loop-position guards and plain content-presence checks pass; unrecognized
// guards return positionGuardUnknown so they never count as unconditional.
func classifyInnerGuard(cond string) positionGuardKind {
	if guard := classifyPositionGuard(cond); guard != positionGuardNone {
		return guard
	}
	trimmed := strings.TrimSpace(cond)
	for strings.HasPrefix(trimmed, "(") && strings.HasSuffix(trimmed, ")") {
		trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	if jinjaContentPresenceGuardRegex.MatchString(trimmed) {
		return positionGuardNone
	}
	return positionGuardUnknown
}

func jinjaOutputRendersContent(expr, loopVar string) bool {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" || strings.Contains(strings.ToLower(trimmed), "raise_exception") {
		return false
	}
	if jinjaOutputContentHintRegex.MatchString(trimmed) {
		return true
	}
	if loopVar != "" {
		if strings.Contains(trimmed, loopVar+".content") ||
			strings.Contains(trimmed, loopVar+"['content']") ||
			strings.Contains(trimmed, loopVar+`["content"]`) {
			return true
		}
	}
	return false
}

func analyzeSystemBranch(branchTokens []jinjaToken, loopVar string, initialGuard positionGuardKind, consumesFirstSystem, enclosedByLeadingSkip bool) systemBranchVerdict {
	for _, tok := range branchTokens {
		if strings.Contains(strings.ToLower(tok.body), "raise_exception") {
			return systemBranchRejected
		}
		if tok.kind == jinjaTokenStmt {
			stmt := normalizeJinjaSpaces(tok.body)
			if isJinjaKeyword(stmt, "continue") || isJinjaKeyword(stmt, "break") {
				return systemBranchRejected
			}
		}
	}

	var guardStack []positionGuardKind
	if initialGuard != positionGuardNone {
		guardStack = append(guardStack, initialGuard)
	}
	renderedNonFirst := false
	renderedUnconditional := false

	activeGuard := func() positionGuardKind {
		result := positionGuardNone
		for _, g := range guardStack {
			if g == positionGuardFirstOnly || g == positionGuardUnknown {
				return g
			}
			if g == positionGuardNonFirst {
				result = positionGuardNonFirst
			}
		}
		return result
	}

	for _, tok := range branchTokens {
		if tok.kind == jinjaTokenStmt {
			stmt := normalizeJinjaSpaces(tok.body)
			switch {
			case isJinjaKeyword(stmt, "if"):
				cond := strings.TrimSpace(strings.TrimPrefix(stmt, "if"))
				guardStack = append(guardStack, classifyInnerGuard(cond))
			case isJinjaKeyword(stmt, "elif"):
				cond := strings.TrimSpace(strings.TrimPrefix(stmt, "elif"))
				if len(guardStack) > 0 {
					guardStack[len(guardStack)-1] = classifyInnerGuard(cond)
				}
			case isJinjaKeyword(stmt, "else"):
				if len(guardStack) > 0 {
					switch guardStack[len(guardStack)-1] {
					case positionGuardFirstOnly:
						guardStack[len(guardStack)-1] = positionGuardNonFirst
					case positionGuardNonFirst:
						guardStack[len(guardStack)-1] = positionGuardFirstOnly
					default:
						guardStack[len(guardStack)-1] = positionGuardUnknown
					}
				}
			case isJinjaKeyword(stmt, "endif"):
				if len(guardStack) > 0 {
					guardStack = guardStack[:len(guardStack)-1]
				}
			}
			continue
		}
		if !jinjaOutputRendersContent(tok.body, loopVar) {
			continue
		}
		switch activeGuard() {
		case positionGuardFirstOnly, positionGuardUnknown:
			continue
		case positionGuardNonFirst:
			renderedNonFirst = true
		default:
			renderedUnconditional = true
		}
	}

	if enclosedByLeadingSkip {
		return systemBranchUnsupported
	}
	if renderedNonFirst {
		return systemBranchSupported
	}
	if renderedUnconditional && !consumesFirstSystem {
		return systemBranchSupported
	}
	return systemBranchUnsupported
}
