package native

import (
	"bytes"
	"cmp"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// piMinimalSkillsMaxContextWindow and piLocalMinimalSkillsMaxContextWindow
// match MINIMAL_INSTRUCTIONS_MAX_CONTEXT_WINDOW and
// LOCAL_MINIMAL_INSTRUCTIONS_MAX_CONTEXT_WINDOW in
// apps/node-services/src/agent/prompt/instruction-tier.ts: models at or below
// their threshold omit Pi's full-description --skill expansion and read a
// compact inline skill index instead. Keep both pairs of constants equal.
// Note: disabling micro_prefix on the Local Computer Daemon reverts this
// local Pi skill-index cutoff to 16K for every model; Agent Service's
// server-side minimal prompt tier remains a static cross-service baseline.
const (
	piMinimalSkillsMaxContextWindow       = 32 * 1024
	piLocalMinimalSkillsMaxContextWindow  = 64 * 1024
	piLegacyMinimalSkillsMaxContextWindow = 16 * 1024
)

const (
	piSkillFrontmatterReadLimit = 256 * 1024
	piSkillFrontmatterChunkSize = 4 * 1024
	piSkillHintMaxRunes         = 160
	piSkillIndexMaxBytes        = 1500
	piSkillIndexMaxTokens       = 375 // Cost of a full ASCII index.
)

// isValidPiSkillName rejects directory names that could escape
// .agents/skills/<name>/ or break out of structural <skills> prompt blocks.
func isValidPiSkillName(name string) bool {
	if name == "" || !utf8.ValidString(name) || strings.TrimSpace(name) != name || strings.HasPrefix(name, ".") {
		return false
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r == '<' || r == '>' || unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp) {
			return false
		}
	}
	return true
}

// IsManagedLocalPiModel reports whether model identifies a Linger-managed Pi
// local or BYOK model, including the legacy bare "localmodels-byok" selector.
func IsManagedLocalPiModel(model string) bool {
	return piIsManagedLocalModelName(model, "")
}

func piIsManagedLocalModelName(model, defaultModel string) bool {
	resolved := strings.TrimSpace(model)
	if resolved == "" || resolved == piDefaultModel {
		resolved = strings.TrimSpace(defaultModel)
	}
	return resolved == "localmodels-byok" || IsManagedPiModel(resolved)
}

// PiSkillIndexMode selects how the Daemon indexes workspace Skills for Pi.
type PiSkillIndexMode string

const (
	// PiSkillIndexModeNative delegates workspace Skill discovery to Pi via
	// --skill (rollback path when micro_prefix is disabled above 16K).
	PiSkillIndexModeNative PiSkillIndexMode = ""
	// PiSkillIndexModeMinimal renders compact first-sentence hints bounded by
	// the cold-resume byte and token budgets.
	PiSkillIndexModeMinimal PiSkillIndexMode = "minimal"
	// PiSkillIndexModeFull renders complete untruncated Skill descriptions with
	// workspace-relative paths for large-context Pi Runs.
	PiSkillIndexModeFull PiSkillIndexMode = "full"
)

// PiSkillIndexModeForModel selects the Daemon's Pi skill indexing mode for the
// given model, context window, and micro_prefix rollout setting.
func PiSkillIndexModeForModel(model, defaultModel string, contextWindow int, disableMicroPrefix bool) PiSkillIndexMode {
	if UsesMinimalSkillIndexForModel(model, defaultModel, contextWindow, disableMicroPrefix) {
		return PiSkillIndexModeMinimal
	}
	if disableMicroPrefix {
		return PiSkillIndexModeNative
	}
	return PiSkillIndexModeFull
}

// UseNativePiSkills reports whether spec delegates workspace Skill discovery
// to Pi via --skill instead of Daemon-owned inline <skills> indexing. Mounted
// plugin Skills are gated separately by usesMinimalSkillIndex.
func UseNativePiSkills(spec RunSpec) bool {
	return PiSkillIndexModeForModel(spec.Model, spec.DefaultModel, spec.ContextWindow, spec.DisableMicroPrefix) == PiSkillIndexModeNative
}

// UsesMinimalSkillIndexForModel reports whether a Pi run on the given model
// and context window uses the compact inline skill index instead of full
// skill descriptions.
func UsesMinimalSkillIndexForModel(model, defaultModel string, contextWindow int, disableMicroPrefix bool) bool {
	limit := piMinimalSkillsMaxContextWindow
	if piIsManagedLocalModelName(model, defaultModel) {
		limit = piLocalMinimalSkillsMaxContextWindow
	}
	if disableMicroPrefix {
		limit = piLegacyMinimalSkillsMaxContextWindow
	}
	return contextWindow > 0 && contextWindow <= limit
}

// UsesMinimalSkillIndex reports whether spec uses the compact inline skill
// index.
func UsesMinimalSkillIndex(spec RunSpec) bool {
	return usesMinimalSkillIndex(spec)
}

func withPluginSkills(prompt, index string) string {
	if index == "" {
		return prompt
	}
	if strings.TrimSpace(prompt) == "" {
		return index
	}
	return strings.TrimRight(prompt, "\n") + "\n\n" + index
}

func usesMinimalSkillIndex(spec RunSpec) bool {
	return UsesMinimalSkillIndexForModel(spec.Model, spec.DefaultModel, spec.ContextWindow, spec.DisableMicroPrefix)
}

// EffectivePiSystemPrompt returns spec.SystemPrompt with the inline skill
// index appended when spec uses Daemon-owned skill indexing and the caller
// has not already embedded skills into spec.SystemPrompt.
func EffectivePiSystemPrompt(spec RunSpec) string {
	return piEffectiveSystemPrompt(spec)
}

// piEffectiveSystemPrompt returns spec.SystemPrompt with the inline skill
// index appended at the end for Daemon-indexed modes unless the caller already
// placed a <skills> block into spec.SystemPrompt.
func piEffectiveSystemPrompt(spec RunSpec) string {
	if spec.SkillsIndexed {
		return spec.SystemPrompt
	}
	mode := PiSkillIndexModeForModel(spec.Model, spec.DefaultModel, spec.ContextWindow, spec.DisableMicroPrefix)
	if mode == PiSkillIndexModeNative {
		return spec.SystemPrompt
	}
	index := FormatPiSkillIndex(mode, ReadPiSkills(spec.Dir, mode))
	if index == "" {
		return spec.SystemPrompt
	}
	if strings.TrimSpace(spec.SystemPrompt) == "" {
		return index
	}
	return strings.TrimRight(spec.SystemPrompt, "\n") + "\n\n" + index
}

func lstatNonSymlinkDir(path string) (os.FileInfo, bool) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !info.IsDir() {
		return nil, false
	}
	return info, true
}

// ReadPiSkills reads skill directories under <dir>/.agents/skills for mode and
// returns entries sorted by Name ascending. Symlinks, non-regular files, and
// skills with disable-model-invocation: true are excluded. Returns nil for
// PiSkillIndexModeNative or any unrecognized mode.
func ReadPiSkills(dir string, mode PiSkillIndexMode) []PiSkillEntry {
	entries, _ := readPiSkillsWithModTime(dir, mode)
	return entries
}

// ReadPiMinimalSkills reads skill directories under <dir>/.agents/skills and
// returns their compact entries sorted by Name ascending. Symlinks,
// non-regular files, and skills with disable-model-invocation: true are
// ignored.
func ReadPiMinimalSkills(dir string) []PiSkillEntry {
	return ReadPiSkills(dir, PiSkillIndexModeMinimal)
}

func readPiSkillsWithModTime(dir string, mode PiSkillIndexMode) ([]PiSkillEntry, time.Time) {
	if mode != PiSkillIndexModeMinimal && mode != PiSkillIndexModeFull {
		return nil, time.Time{}
	}
	trimmedDir := strings.TrimSpace(dir)
	if trimmedDir == "" {
		return nil, time.Time{}
	}
	agentsDir := filepath.Join(trimmedDir, ".agents")
	if _, ok := lstatNonSymlinkDir(agentsDir); !ok {
		return nil, time.Time{}
	}
	skillsDir := filepath.Join(agentsDir, "skills")
	dirInfo, ok := lstatNonSymlinkDir(skillsDir)
	if !ok {
		return nil, time.Time{}
	}
	newest := dirInfo.ModTime()
	skillsRoot, err := os.OpenRoot(skillsDir)
	if err != nil {
		return nil, time.Time{}
	}
	defer skillsRoot.Close()
	dirFile, err := skillsRoot.Open(".")
	if err != nil {
		return nil, time.Time{}
	}
	entries, err := dirFile.ReadDir(-1)
	_ = dirFile.Close()
	if err != nil {
		return nil, time.Time{}
	}
	var skills []PiSkillEntry
	for _, entry := range entries {
		name := entry.Name()
		if !isValidPiSkillName(name) || entry.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 || !entry.IsDir() {
			continue
		}
		skillDirInfo, dirErr := skillsRoot.Lstat(name)
		if dirErr != nil || skillDirInfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !skillDirInfo.IsDir() {
			continue
		}
		rel := filepath.Join(name, "SKILL.md")
		info, statErr := skillsRoot.Lstat(rel)
		if statErr != nil || !info.Mode().IsRegular() {
			continue
		}
		file, openErr := skillsRoot.Open(rel)
		if openErr != nil {
			continue
		}
		fileInfo, fstatErr := file.Stat()
		if fstatErr != nil || !fileInfo.Mode().IsRegular() {
			_ = file.Close()
			continue
		}
		fm := piSkillFrontmatterFromReader(file)
		_ = file.Close()
		if fm.disableModelInvocation {
			continue
		}
		if fileInfo.ModTime().After(newest) {
			newest = fileInfo.ModTime()
		}
		hint := fm.description
		if mode == PiSkillIndexModeMinimal {
			hint = piSkillHintFromDescription(fm.description)
		}
		skills = append(skills, PiSkillEntry{
			Name: name,
			Hint: hint,
		})
	}
	if len(skills) == 0 {
		return nil, time.Time{}
	}
	slices.SortFunc(skills, func(a, b PiSkillEntry) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return skills, newest
}

func formatPiSkillIndexBlock(tag string, entries []PiSkillEntry) string {
	skills := sanitizePinnedMinimalSkillsEntries(entries)
	if len(skills) == 0 {
		return ""
	}
	header := "<" + tag + ">\nRead .agents/skills/<name>/SKILL.md when a task matches:\n"
	footer := "</" + tag + ">"
	for i := range skills {
		skills[i].Hint = sanitizePiSkillDescription(skills[i].Hint)
	}
	var used piTextSize
	used.add(header + footer)
	for _, entry := range skills {
		used.add(entry.Name + "\n")
	}
	// Short hints leave their unused share for longer ones, independent of name order.
	slices.SortStableFunc(skills, func(a, b PiSkillEntry) int {
		if diff := len(a.Hint) - len(b.Hint); diff != 0 {
			return diff
		}
		return cmp.Compare(a.Name, b.Name)
	})
	lines := make([]string, len(skills))
	for i, s := range skills {
		lines[i] = s.Name
		if hint := piFitSkillHint(s.Hint, used, len(skills)-i); hint != "" {
			lines[i] += ": " + hint
			used.add(": " + hint)
		}
	}
	slices.Sort(lines)
	return header + strings.Join(lines, "\n") + "\n" + footer
}

func formatPiFullSkillIndexBlock(tag string, entries []PiSkillEntry) string {
	skills := sanitizePinnedMinimalSkillsEntries(entries)
	if len(skills) == 0 {
		return ""
	}
	for i := range skills {
		skills[i].Hint = sanitizePiSkillDescription(skills[i].Hint)
	}
	slices.SortFunc(skills, func(a, b PiSkillEntry) int {
		return cmp.Compare(a.Name, b.Name)
	})
	header := "<" + tag + ">\nRead .agents/skills/<name>/SKILL.md when a task matches. Resolve relative paths inside a skill against .agents/skills/<name>/:\n"
	footer := "</" + tag + ">"
	lines := make([]string, len(skills))
	for i, s := range skills {
		if s.Hint == "" {
			lines[i] = s.Name
		} else {
			lines[i] = s.Name + ": " + s.Hint
		}
	}
	return header + strings.Join(lines, "\n") + "\n" + footer
}

// FormatPiMinimalSkillIndex formats entries as a compact <skills> prompt block
// bounded by the cold-resume byte and token budgets.
func FormatPiMinimalSkillIndex(entries []PiSkillEntry) string {
	return formatPiSkillIndexBlock("skills", entries)
}

// FormatPiAdditionalSkillIndex formats extra workspace skills as a trailing
// compact <additional-skills> prompt block.
func FormatPiAdditionalSkillIndex(entries []PiSkillEntry) string {
	return formatPiSkillIndexBlock("additional-skills", entries)
}

// FormatPiFullSkillIndex formats entries as an untruncated <skills> prompt
// block with workspace-relative paths for large-context Pi runs.
func FormatPiFullSkillIndex(entries []PiSkillEntry) string {
	return formatPiFullSkillIndexBlock("skills", entries)
}

// FormatPiAdditionalFullSkillIndex formats extra workspace skills as a
// trailing untruncated <additional-skills> prompt block.
func FormatPiAdditionalFullSkillIndex(entries []PiSkillEntry) string {
	return formatPiFullSkillIndexBlock("additional-skills", entries)
}

// FormatPiSkillIndex formats entries as a <skills> prompt block for mode.
// Returns "" for PiSkillIndexModeNative, unrecognized modes, or empty entries.
func FormatPiSkillIndex(mode PiSkillIndexMode, entries []PiSkillEntry) string {
	switch mode {
	case PiSkillIndexModeMinimal:
		return FormatPiMinimalSkillIndex(entries)
	case PiSkillIndexModeFull:
		return FormatPiFullSkillIndex(entries)
	default:
		return ""
	}
}

// FormatPiAdditionalSkillIndexForMode formats extra workspace skills as an
// <additional-skills> prompt block for mode. Returns "" for
// PiSkillIndexModeNative, unrecognized modes, or empty entries.
func FormatPiAdditionalSkillIndexForMode(mode PiSkillIndexMode, entries []PiSkillEntry) string {
	switch mode {
	case PiSkillIndexModeMinimal:
		return FormatPiAdditionalSkillIndex(entries)
	case PiSkillIndexModeFull:
		return FormatPiAdditionalFullSkillIndex(entries)
	default:
		return ""
	}
}

func piMinimalSkillIndex(dir string) string {
	return FormatPiMinimalSkillIndex(ReadPiMinimalSkills(dir))
}

// Measure against a copy so only the trimmed hint counts toward the next share.
func piFitSkillHint(hint string, used piTextSize, left int) string {
	if hint == "" {
		return ""
	}
	tokens := used.tokens()
	if used.bytes >= piSkillIndexMaxBytes || tokens >= piSkillIndexMaxTokens {
		return ""
	}
	byteLimit := used.bytes + (piSkillIndexMaxBytes-used.bytes)/left
	tokenLimit := tokens + (piSkillIndexMaxTokens-tokens)/left
	used.add(": ")
	for i, r := range hint {
		used.addRune(r)
		if used.bytes > byteLimit || used.tokens() > tokenLimit {
			return piTrimSkillHint(hint, hint[:i])
		}
	}
	return hint
}

var piSkillPromptStructureTag = regexp.MustCompile(`(?i)</?(?:additional-)?skills(?:\s[^>]*)?/?>|<!--`)

// sanitizePiSkillDescription flattens embedded line/paragraph breaks and
// neutralizes structural prompt tags and HTML comment openers (including
// StaticPrefixEndMarker) while leaving arrows and ordinary placeholders intact.
func sanitizePiSkillDescription(desc string) string {
	if strings.ContainsAny(desc, "\r\n\v\f\u0085\u2028\u2029") {
		desc = strings.Join(strings.FieldsFunc(desc, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.In(r, unicode.Zl, unicode.Zp)
		}), " ")
	}
	if !strings.ContainsRune(desc, '<') {
		return desc
	}
	return piSkillPromptStructureTag.ReplaceAllStringFunc(desc, func(match string) string {
		return "&lt;" + match[1:]
	})
}

type piSkillFrontmatter struct {
	description            string
	disableModelInvocation bool
}

func isPiSkillFrontmatterDelimiter(line []byte) bool {
	trimmed := bytes.TrimRight(line, " \t")
	return len(trimmed) == 3 && trimmed[0] == '-' && trimmed[1] == '-' && trimmed[2] == '-'
}

func canBePiSkillOpeningDelimiterPrefix(line []byte) bool {
	for i, b := range line {
		if i < 3 {
			if b != '-' {
				return false
			}
		} else if b != ' ' && b != '\t' {
			return false
		}
	}
	return true
}

func readPiSkillFrontmatter(r io.Reader) (string, bool) {
	chunk := make([]byte, piSkillFrontmatterChunkSize)
	var normalized []byte
	totalRead := 0
	emptyReads := 0
	skipNextLF := false
	bomChecked := false
	inFrontmatter := false
	lineStart := 0
	fmStart := 0

	for totalRead < piSkillFrontmatterReadLimit {
		toRead := min(len(chunk), piSkillFrontmatterReadLimit-totalRead)
		n, err := r.Read(chunk[:toRead])
		if err != nil && err != io.EOF {
			return "", false
		}
		eof := err == io.EOF
		if n == 0 {
			if eof {
				if inFrontmatter && lineStart < len(normalized) && isPiSkillFrontmatterDelimiter(normalized[lineStart:]) {
					return string(normalized[fmStart:lineStart]), true
				}
				return "", false
			}
			emptyReads++
			if emptyReads > 100 {
				return "", false
			}
			continue
		}
		emptyReads = 0
		totalRead += n

		// Normalize \r\n and standalone \r into \n across chunk boundaries.
		raw := chunk[:n]
		if skipNextLF {
			skipNextLF = false
			if raw[0] == '\n' {
				raw = raw[1:]
			}
		}
		if bytes.IndexByte(raw, '\r') < 0 {
			normalized = append(normalized, raw...)
		} else {
			for _, b := range raw {
				if skipNextLF {
					skipNextLF = false
					if b == '\n' {
						continue
					}
				}
				if b == '\r' {
					normalized = append(normalized, '\n')
					skipNextLF = true
				} else {
					normalized = append(normalized, b)
				}
			}
		}

		if !bomChecked {
			if normalized[0] == 0xef {
				if len(normalized) < 3 {
					if len(normalized) == 2 && normalized[1] != 0xbb {
						return "", false
					}
					if eof {
						return "", false
					}
					continue
				}
				if normalized[1] != 0xbb || normalized[2] != 0xbf {
					return "", false
				}
				lineStart = 3
			}
			bomChecked = true
		}

		for {
			nl := bytes.IndexByte(normalized[lineStart:], '\n')
			if nl < 0 {
				break
			}
			line := normalized[lineStart : lineStart+nl]
			nextLineStart := lineStart + nl + 1
			if !inFrontmatter {
				if !isPiSkillFrontmatterDelimiter(line) {
					return "", false
				}
				inFrontmatter = true
				fmStart = nextLineStart
				lineStart = nextLineStart
				continue
			}
			if isPiSkillFrontmatterDelimiter(line) {
				return string(normalized[fmStart:lineStart]), true
			}
			lineStart = nextLineStart
		}

		if !inFrontmatter && !canBePiSkillOpeningDelimiterPrefix(normalized[lineStart:]) {
			return "", false
		}

		if eof {
			if inFrontmatter && lineStart < len(normalized) && isPiSkillFrontmatterDelimiter(normalized[lineStart:]) {
				return string(normalized[fmStart:lineStart]), true
			}
			return "", false
		}
	}

	return "", false
}

func piSkillFrontmatterFromReader(r io.Reader) piSkillFrontmatter {
	frontmatter, ok := readPiSkillFrontmatter(r)
	if !ok || frontmatter == "" || !utf8.ValidString(frontmatter) {
		return piSkillFrontmatter{}
	}
	var fm struct {
		Description            any `yaml:"description"`
		DisableModelInvocation any `yaml:"disable-model-invocation"`
	}
	if err := yaml.Unmarshal([]byte(frontmatter), &fm); err != nil {
		return piSkillFrontmatter{}
	}
	disabled, _ := fm.DisableModelInvocation.(bool)
	desc, _ := fm.Description.(string)
	return piSkillFrontmatter{
		description:            sanitizePiSkillDescription(strings.Join(strings.Fields(desc), " ")),
		disableModelInvocation: disabled,
	}
}

func piSkillHintFromDescription(description string) string {
	hint := piFirstSentence(description)
	prefix := hint
	if runes := []rune(hint); len(runes) > piSkillHintMaxRunes {
		prefix = string(runes[:piSkillHintMaxRunes])
	}
	return piTrimSkillHint(hint, prefix)
}

func piSkillHintFromMarkdown(skillFile string) string {
	file, err := os.Open(skillFile)
	if err != nil {
		return ""
	}
	defer file.Close()
	return piSkillHintFromReader(file)
}

func piSkillHintFromReader(r io.Reader) string {
	fm := piSkillFrontmatterFromReader(r)
	if fm.disableModelInvocation {
		return ""
	}
	return piSkillHintFromDescription(fm.description)
}

func piTrimSkillHint(hint, prefix string) string {
	if len(prefix) < len(hint) && hint[len(prefix)] != ' ' {
		// Avoid discarding most of a short hint or a long stretch of unspaced text.
		if i := strings.LastIndexByte(prefix, ' '); i >= len(prefix)/2 && utf8.RuneCountInString(prefix[i+1:]) <= 32 {
			prefix = prefix[:i]
		}
	}
	return strings.TrimRight(prefix, " \t\r\n.,;:-–—。！？，；：、")
}

var piDottedInitials = regexp.MustCompile(`(?:^|[^\pL\pN])(?:\pL\.){2,}$`)

// piFirstSentence includes the terminator. CJK marks need no following space.
// Dotted initials can precede an uppercase routing term such as a file format.
func piFirstSentence(text string) string {
	for i, r := range text {
		switch r {
		case '。', '！', '？':
			return text[:i+utf8.RuneLen(r)]
		case '.', '!', '?':
			rest := text[i+1:]
			trimmed := strings.TrimLeftFunc(rest, unicode.IsSpace)
			if len(trimmed) == len(rest) || trimmed == "" {
				continue
			}
			next, _ := utf8.DecodeRuneInString(trimmed)
			if !unicode.IsUpper(next) && !unicode.IsDigit(next) {
				continue
			}
			word := text[strings.LastIndexByte(text[:i], ' ')+1 : i+1]
			if r == '.' && piDottedInitials.MatchString(word) {
				continue
			}
			return text[:i+1]
		}
	}
	return text
}
