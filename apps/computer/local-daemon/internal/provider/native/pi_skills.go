package native

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// piMinimalSkillsMaxContextWindow matches MINIMAL_INSTRUCTIONS_MAX_CONTEXT_WINDOW
// in apps/node-services/src/agent/prompt/instruction-tier.ts: models at or below
// this window omit Pi's full-description --skill expansion and read a compact
// inline skill index instead. Keep both constants equal.
const piMinimalSkillsMaxContextWindow = 16 * 1024

const (
	piSkillFrontmatterReadLimit = 16 * 1024
	piSkillHintMaxWords         = 7
	piSkillHintMaxRunes         = 56
)

func activePluginSkillsRoot(env map[string]string) string {
	home := strings.TrimSpace(env["HOME"])
	if home == "" {
		home = strings.TrimSpace(env["USERPROFILE"])
	}
	if !filepath.IsAbs(home) {
		return ""
	}
	dir := filepath.Join(home, ".linger", "active-skills")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			if info, statErr := os.Stat(filepath.Join(dir, entry.Name(), "SKILL.md")); statErr == nil && info.Mode().IsRegular() {
				return dir
			}
		}
	}
	return ""
}

func acpWithActivePluginSkills(spec RunSpec, env map[string]string) RunSpec {
	root := activePluginSkillsRoot(env)
	if root == "" {
		return spec
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return spec
	}
	var lines []string
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		skillFile := filepath.Join(root, entry.Name(), "SKILL.md")
		info, statErr := os.Stat(skillFile)
		if statErr != nil || !info.Mode().IsRegular() {
			continue
		}
		hint := piSkillHintFromMarkdown(skillFile)
		if hint != "" {
			lines = append(lines, "- "+entry.Name()+": "+hint+" (Path: "+skillFile+")")
		} else {
			lines = append(lines, "- "+entry.Name()+" (Path: "+skillFile+")")
		}
	}
	if len(lines) == 0 {
		return spec
	}
	slices.Sort(lines)
	block := "<plugin_skills>\nRead the matching SKILL.md file when a user invokes /<skill-name> or a task matches:\n" + strings.Join(lines, "\n") + "\n</plugin_skills>"
	if strings.TrimSpace(spec.SystemPrompt) == "" {
		spec.SystemPrompt = block
	} else {
		spec.SystemPrompt = strings.TrimRight(spec.SystemPrompt, "\n") + "\n\n" + block
	}
	return spec
}

func usesMinimalSkillIndex(spec RunSpec) bool {
	return spec.ContextWindow > 0 && spec.ContextWindow <= piMinimalSkillsMaxContextWindow
}

// piEffectiveSystemPrompt returns spec.SystemPrompt with the compact skill
// index appended at the end (after StaticPrefixEndMarker) for 16K-class models.
// Keeping it after the marker preserves KV prefix alignment with warmup.
func piEffectiveSystemPrompt(spec RunSpec) string {
	if !usesMinimalSkillIndex(spec) {
		return spec.SystemPrompt
	}
	index := piMinimalSkillIndex(spec.Dir)
	if index == "" {
		return spec.SystemPrompt
	}
	if strings.TrimSpace(spec.SystemPrompt) == "" {
		return index
	}
	return strings.TrimRight(spec.SystemPrompt, "\n") + "\n\n" + index
}

func piMinimalSkillIndex(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	skillsDir := filepath.Join(dir, ".agents", "skills")
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		return ""
	}
	var lines []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		skillFile := filepath.Join(skillsDir, name, "SKILL.md")
		info, statErr := os.Stat(skillFile)
		if statErr != nil || info.IsDir() {
			continue
		}
		hint := piSkillHintFromMarkdown(skillFile)
		if hint != "" {
			lines = append(lines, name+": "+hint)
		} else {
			lines = append(lines, name)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	slices.Sort(lines)
	return "<skills>\nRead .agents/skills/<name>/SKILL.md when a task matches:\n" + strings.Join(lines, "\n") + "\n</skills>"
}

func piSkillHintFromMarkdown(skillFile string) string {
	file, err := os.Open(skillFile)
	if err != nil {
		return ""
	}
	defer file.Close()
	buf, err := io.ReadAll(io.LimitReader(file, piSkillFrontmatterReadLimit))
	if err != nil {
		return ""
	}
	text := strings.ReplaceAll(string(buf), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return ""
	}
	end := strings.Index(text[4:], "\n---\n")
	if end < 0 && strings.HasSuffix(text, "\n---") {
		end = len(text) - 4 - len("\n---")
	}
	if end <= 0 {
		return ""
	}
	frontmatter := text[4 : 4+end]
	if !utf8.ValidString(frontmatter) {
		return ""
	}
	var fm struct {
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal([]byte(frontmatter), &fm); err != nil {
		return ""
	}
	words := strings.Fields(fm.Description)
	if len(words) == 0 {
		return ""
	}
	if len(words) > piSkillHintMaxWords {
		words = words[:piSkillHintMaxWords]
	}
	hint := strings.Join(words, " ")
	runes := []rune(hint)
	if len(runes) > piSkillHintMaxRunes {
		hint = string(runes[:piSkillHintMaxRunes])
	}
	return strings.TrimRight(hint, " \t\r\n.,;:-–—")
}
