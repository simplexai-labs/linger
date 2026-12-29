package plugins

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	"gopkg.in/yaml.v3"
)

const (
	maxSkillManifestBytes = 64 * 1024
	maxPluginSkills       = 32
	maxSkillFileBytes     = 4 * 1024 * 1024
	maxSkillTotalBytes    = 16 * 1024 * 1024
)

var pluginSkillNamePattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// SkillSpec describes one Agent Skill bundled inside a local plugin directory.
type SkillSpec struct {
	digest      string
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description" yaml:"description"`
	Directory   string `json:"-" yaml:"-"`
	HasScripts  bool   `json:"has_scripts,omitempty" yaml:"has_scripts,omitempty"`
}

func discoverPluginSkills(pluginDir string) []SkillSpec {
	skillsRoot := filepath.Join(pluginDir, "skills")
	if root, err := os.Lstat(skillsRoot); err != nil || !root.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(skillsRoot)
	if err != nil {
		return nil
	}
	var out []SkillSpec
	seen := map[string]bool{}
	for _, entry := range entries {
		if len(out) >= maxPluginSkills {
			break
		}
		name := entry.Name()
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !pluginSkillNamePattern.MatchString(name) || len(name) > 64 {
			continue
		}
		skillDir := filepath.Join(skillsRoot, name)
		spec, ok := inspectPluginSkillDir(skillDir, name)
		if !ok || seen[spec.Name] {
			continue
		}
		seen[spec.Name] = true
		out = append(out, spec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func validSkillSize(size, total int64) bool {
	return size >= 0 && size <= maxSkillFileBytes && total <= maxSkillTotalBytes
}

func inspectPluginSkillDir(skillDir, expectedName string) (SkillSpec, bool) {
	var totalBytes int64
	hasScripts := false
	safe := true
	walkErr := filepath.WalkDir(skillDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			safe = false
			return err
		}
		if d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			safe = false
			return fs.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil || !info.Mode().IsRegular() {
			safe = false
			return fs.SkipAll
		}
		totalBytes += info.Size()
		if !validSkillSize(info.Size(), totalBytes) {
			safe = false
			return fs.SkipAll
		}
		rel, relErr := filepath.Rel(skillDir, path)
		if relErr != nil {
			safe = false
			return fs.SkipAll
		}
		if !staticSkillFile(rel, info.Mode()) {
			hasScripts = true
		}
		return nil
	})
	if walkErr != nil || !safe {
		return SkillSpec{}, false
	}

	manifestPath := filepath.Join(skillDir, "SKILL.md")
	info, err := os.Lstat(manifestPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxSkillManifestBytes {
		return SkillSpec{}, false
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return SkillSpec{}, false
	}
	parsedName, description, ok := parsePluginSkillFrontmatter(raw)
	if !ok || parsedName != expectedName {
		return SkillSpec{}, false
	}
	return SkillSpec{
		Name:        parsedName,
		Description: clipString(description, 1024),
		Directory:   skillDir,
		HasScripts:  hasScripts,
	}, true
}

// Interpreters can run files without an executable bit. Only recognized
// static assets outside script directories qualify for the restricted mount.
func staticSkillFile(rel string, mode fs.FileMode) bool {
	rel = strings.ToLower(filepath.ToSlash(rel))
	if mode.Perm()&0o111 != 0 || strings.Contains("/"+rel, "/scripts/") {
		return false
	}
	switch filepath.Ext(rel) {
	case ".md", ".txt", ".csv", ".tsv", ".json", ".yaml", ".yml", ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return filepath.Base(rel) == "license"
}

func splitSkillManifest(raw []byte) (string, string, bool) {
	if len(raw) > maxSkillManifestBytes {
		return "", "", false
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return "", "", false
	}
	end := strings.Index(text[4:], "\n---\n")
	if end < 0 && strings.HasSuffix(text, "\n---") {
		end = len(text) - 4 - len("\n---")
	}
	if end <= 0 {
		return "", "", false
	}
	return text[4 : 4+end], text[4+end:], true
}

func parsePluginSkillFrontmatter(raw []byte) (name, description string, ok bool) {
	header, _, ok := splitSkillManifest(raw)
	if !ok {
		return "", "", false
	}
	var meta struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal([]byte(header), &meta); err != nil {
		return "", "", false
	}
	name = strings.TrimSpace(meta.Name)
	description = strings.TrimSpace(meta.Description)
	if !pluginSkillNamePattern.MatchString(name) || len(name) > 64 || description == "" {
		return "", "", false
	}
	return name, description, true
}

func (m *Manager) activeSkillsDir() string {
	if m == nil || !filepath.IsAbs(m.stateDir) {
		return ""
	}
	return filepath.Join(m.stateDir, "active-skills")
}

// ActiveSkills reads the last reconciled index without traversing the filesystem during a turn.
func (m *Manager) ActiveSkills() provider.PluginSkills {
	if current := m.skillIndex.Load(); current != nil {
		return *current
	}
	return provider.PluginSkills{}
}

// An alias changes the published frontmatter but not the reviewed package.
type skillDigests struct{ source, mounted string }

type skillMount struct {
	plugin string
	skill  SkillSpec
}

// Reserve declared names first. Aliases can never displace another command.
func skillMounts(resolved map[string]resolvedPlugin, allowUnverified bool) map[string]skillMount {
	counts := map[string]int{}
	var candidates []skillMount
	for _, id := range slices.Sorted(maps.Keys(resolved)) {
		item := resolved[id]
		if !item.diagnostic.Enabled {
			continue
		}
		for _, skill := range item.spec.Skills {
			if skill.Directory == "" || !pluginSkillNamePattern.MatchString(skill.Name) || (!item.spec.mayRunLocally(allowUnverified) && item.spec.skillNeedsExecution(skill)) {
				continue
			}
			candidates = append(candidates, skillMount{id, skill})
			counts[skill.Name]++
		}
	}
	desired := map[string]skillMount{}
	for _, m := range candidates {
		name := m.skill.Name
		if counts[name] > 1 {
			prefix := strings.Join(strings.FieldsFunc(m.plugin, func(r rune) bool { return r == '_' || r == '-' }), "-")
			name = prefix + "-" + name
			for i := 0; len(name) > 64 || counts[name] != 0; i++ {
				sum := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", m.plugin, m.skill.Name, i)))
				base := prefix + "-" + m.skill.Name
				name = fmt.Sprintf("%s-%x", strings.TrimRight(base[:min(len(base), 51)], "-"), sum[:6])
			}
			counts[name] = 1
		}
		desired[name] = m
	}
	return desired
}

// syncActiveSkills runs under writeMu. Only published directories enter the
// Agent prompt and the Computer inventory.
func (m *Manager) syncActiveSkills(resolved map[string]resolvedPlugin, allowUnverified bool) map[string][]SkillSpec {
	mounted := map[string][]SkillSpec{}
	root := m.activeSkillsDir()
	if root == "" {
		return mounted
	}
	desired := skillMounts(resolved, allowUnverified)
	previous := m.activeSkillDigests
	m.activeSkillDigests = map[string]skillDigests{}
	if len(desired) == 0 {
		m.skillIndex.Store(nil)
		if err := os.RemoveAll(root); err != nil {
			slog.Warn("local_plugin.skill_cleanup_failed", "error", err)
		}
		return mounted
	}
	if err := privatefs.EnsureDir(root); err != nil {
		slog.Warn("local_plugin.skill_root_failed", "error", err)
		m.skillIndex.Store(nil)
		return mounted
	}
	var lines []string
	digest := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(desired)) {
		skill := desired[name].skill
		dest := filepath.Join(root, name)
		id := desired[name].plugin
		hash, err := hashTree(skill.Directory, skillContents)
		if err == nil && hash != skill.digest {
			err = fs.ErrInvalid
		}
		prior := previous[name]
		var mountedHash string
		if err == nil && prior.source == hash {
			mountedHash, _ = hashTree(dest, skillContents)
		}
		if err == nil && (mountedHash == "" || mountedHash != prior.mounted) {
			mountedHash, err = publishSkill(root, skill, dest)
		}
		if err != nil {
			slog.Warn("local_plugin.skill_mount_failed", "plugin_id", id, "skill", name, "error", err)
			continue
		}
		m.activeSkillDigests[name] = skillDigests{source: hash, mounted: mountedHash}
		skill.Name = name
		mounted[id] = append(mounted[id], skill)
		_, _ = fmt.Fprintf(digest, "%s:%s:%s\n", id, name, hash)
		lines = append(lines, "- "+name+" ("+filepath.Join(dest, "SKILL.md")+")")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		slog.Warn("local_plugin.skill_read_failed", "error", err)
	}
	for _, entry := range entries {
		if _, ok := m.activeSkillDigests[entry.Name()]; !ok {
			if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
				slog.Warn("local_plugin.skill_cleanup_failed", "error", err)
			}
		}
	}
	if len(lines) == 0 {
		m.skillIndex.Store(nil)
	} else {
		m.skillIndex.Store(&provider.PluginSkills{Root: root, Prompt: "<plugin_skills>\nRead the matching SKILL.md when a user invokes /<skill-name>:\n" + strings.Join(lines, "\n") + "\n</plugin_skills>", Digest: hex.EncodeToString(digest.Sum(nil))})
	}
	return mounted
}

func publishSkill(root string, skill SkillSpec, dest string) (string, error) {
	source := skill.Directory
	stage, err := os.MkdirTemp(root, ".mount-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	if err := copySkillTree(source, stage); err != nil {
		return "", err
	}
	// Check the actual copy before applying the host-owned alias.
	digest, err := hashTree(stage, skillContents)
	if err != nil {
		return "", err
	}
	if digest != skill.digest {
		return "", fs.ErrInvalid
	}
	if staged, ok := inspectPluginSkillDir(stage, skill.Name); !ok || staged.HasScripts != skill.HasScripts {
		return "", fs.ErrInvalid
	}
	if name := filepath.Base(dest); name != filepath.Base(source) {
		if err := renameMountedSkill(filepath.Join(stage, "SKILL.md"), name); err != nil {
			return "", err
		}
		digest, err = hashTree(stage, skillContents)
		if err != nil {
			return "", err
		}
	}
	if err := os.RemoveAll(dest); err != nil {
		return "", err
	}
	return digest, os.Rename(stage, dest)
}

// The directory and frontmatter must agree for clients that discover Skills
// themselves. Rewrite only the staged copy, preserving all plugin metadata.
func renameMountedSkill(path, name string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	header, body, ok := splitSkillManifest(raw)
	var meta map[string]yaml.Node
	if !ok || yaml.Unmarshal([]byte(header), &meta) != nil || meta == nil {
		return fmt.Errorf("invalid skill manifest")
	}
	meta["name"] = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}
	updated, err := yaml.Marshal(meta)
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte("---\n"+strings.TrimSuffix(string(updated), "\n")+body), 0o600)
}

func copySkillTree(srcRoot, dstRoot string) error {
	if err := privatefs.EnsureDir(dstRoot); err != nil {
		return err
	}
	return filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(srcRoot, path)
		if relErr != nil || rel == "." {
			return relErr
		}
		target := filepath.Join(dstRoot, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}
		if !info.Mode().IsRegular() {
			return fs.ErrInvalid
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		mode := os.FileMode(0o600)
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o700
		}
		if writeErr := os.WriteFile(target, data, mode); writeErr != nil {
			return writeErr
		}
		return os.Chmod(target, mode)
	})
}
