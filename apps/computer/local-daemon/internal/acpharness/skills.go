package acpharness

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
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
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description" yaml:"description"`
	Directory   string `json:"-" yaml:"-"`
	HasScripts  bool   `json:"has_scripts,omitempty" yaml:"has_scripts,omitempty"`
}

func discoverPluginSkills(pluginDir string) []SkillSpec {
	skillsRoot := filepath.Join(pluginDir, "skills")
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
		if infoErr != nil || !info.Mode().IsRegular() || info.Size() > maxSkillFileBytes {
			safe = false
			return fs.SkipAll
		}
		totalBytes += info.Size()
		if totalBytes > maxSkillTotalBytes {
			safe = false
			return fs.SkipAll
		}
		rel, relErr := filepath.Rel(skillDir, path)
		if relErr != nil {
			safe = false
			return fs.SkipAll
		}
		slashRel := filepath.ToSlash(rel)
		if strings.HasPrefix(slashRel, "scripts/") || info.Mode().Perm()&0o111 != 0 {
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

func parsePluginSkillFrontmatter(raw []byte) (name, description string, ok bool) {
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
	var meta struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal([]byte(text[4:4+end]), &meta); err != nil {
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
	if m == nil || strings.TrimSpace(m.harnessesDir) == "" || !filepath.IsAbs(m.harnessesDir) {
		return ""
	}
	return filepath.Join(filepath.Dir(m.harnessesDir), "active-skills")
}

func (m *Manager) syncActiveSkills(resolved []resolvedHarness, allowUnverified bool) {
	if m == nil {
		return
	}
	m.skillsMu.Lock()
	defer m.skillsMu.Unlock()

	targetRoot := m.activeSkillsDir()
	if targetRoot == "" {
		return
	}
	if m.activeSkillDigests == nil {
		m.activeSkillDigests = map[string]string{}
	}
	desired := map[string]SkillSpec{}
	for _, item := range resolved {
		if !item.enabled {
			continue
		}
		for _, skill := range item.spec.Skills {
			if skill.Directory == "" || !pluginSkillNamePattern.MatchString(skill.Name) {
				continue
			}
			if item.spec.Source == "local" && skill.HasScripts && !allowUnverified {
				continue
			}
			if _, exists := desired[skill.Name]; !exists {
				desired[skill.Name] = skill
			}
		}
	}
	if len(desired) == 0 {
		clear(m.activeSkillDigests)
		_ = os.RemoveAll(targetRoot)
		return
	}
	if err := privatefs.EnsureDir(targetRoot); err != nil {
		return
	}
	for name := range m.activeSkillDigests {
		if _, keep := desired[name]; !keep {
			delete(m.activeSkillDigests, name)
		}
	}
	existing, err := os.ReadDir(targetRoot)
	if err == nil {
		for _, entry := range existing {
			if _, keep := desired[entry.Name()]; !keep {
				_ = os.RemoveAll(filepath.Join(targetRoot, entry.Name()))
			}
		}
	}
	names := make([]string, 0, len(desired))
	for name := range desired {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		skill := desired[name]
		digest, digestErr := digestSkillTree(skill.Directory)
		if digestErr != nil {
			continue
		}
		destDir := filepath.Join(targetRoot, name)
		if m.activeSkillDigests[name] == digest {
			if info, statErr := os.Stat(destDir); statErr == nil && info.IsDir() {
				continue
			}
		}
		stageDir, tempErr := os.MkdirTemp(targetRoot, "."+name+".*.tmp")
		if tempErr != nil {
			continue
		}
		if copySkillTree(skill.Directory, stageDir) != nil {
			_ = os.RemoveAll(stageDir)
			continue
		}
		_ = os.RemoveAll(destDir)
		if os.Rename(stageDir, destDir) != nil {
			_ = os.RemoveAll(stageDir)
			delete(m.activeSkillDigests, name)
			continue
		}
		m.activeSkillDigests[name] = digest
	}
}

func digestSkillTree(srcRoot string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, err error) error {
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
		slashRel := filepath.ToSlash(rel)
		if d.IsDir() {
			_, _ = fmt.Fprintf(h, "D:%s\x00", slashRel)
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil || !info.Mode().IsRegular() {
			return infoErr
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		execBit := 0
		if info.Mode().Perm()&0o111 != 0 {
			execBit = 1
		}
		_, _ = fmt.Fprintf(h, "F:%s:%d:%d\x00", slashRel, execBit, len(data))
		_, _ = h.Write(data)
		_, _ = h.Write([]byte{0})
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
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
		if infoErr != nil || !info.Mode().IsRegular() {
			return infoErr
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
