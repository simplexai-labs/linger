package native

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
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
	piSkillFrontmatterReadLimit     = 16 * 1024
	piSkillHintMaxRunes             = 160
	piSkillIndexMaxBytes            = 1500
	piSkillIndexMaxTokens           = 375 // Cost of a full ASCII index.
	piMaxDiscoveredSkillViews       = 64
	piMaxDiscoveredSkillSignatures  = 8
	piLegacyLocalPrefix             = "localmodels-library/"
	piLocalProviderPrefix           = "localmodels-lib-"
	pinnedMinimalSkillsFileVersion  = 1
	pinnedMinimalSkillsMaxFileBytes = 1 << 20
)

// IsManagedLocalPiModel reports whether model identifies a Linger-managed Pi
// local or BYOK model, including the legacy bare "localmodels-byok" selector.
func IsManagedLocalPiModel(model string) bool {
	return piIsManagedLocalModelName(model, "")
}

// PiSkillEntry holds one skill directory name and its compact inline routing
// hint parsed from SKILL.md frontmatter.
type PiSkillEntry struct {
	Name string `json:"name"`
	Hint string `json:"hint,omitempty"`
}

type pinnedMinimalSkillsFile struct {
	Version int                       `json:"version"`
	ByModel map[string][]PiSkillEntry `json:"by_model"`
}

// PinnedMinimalSkillsCache stores the minimal-tier Pi skill entries pinned
// during prefix warm-up, keyed by normalized Pi model ID with monotonic
// generation fencing against superseded or invalidated warm-ups. When backed by
// a path, Begin (when clearing a recorded pin), Commit, Set, Invalidate, and
// InvalidateAll persist the latest state atomically so Daemon restarts keep
// PolyStrata RAM pins aligned.
type PinnedMinimalSkillsCache struct {
	mu           sync.RWMutex
	nextGen      uint64
	genBy        map[string]uint64
	byModel      map[string][]PiSkillEntry
	stateRev     uint64
	path         string
	persistMu    sync.Mutex
	persistedRev uint64
}

// NewPinnedMinimalSkillsCache returns an empty in-memory PinnedMinimalSkillsCache.
func NewPinnedMinimalSkillsCache() *PinnedMinimalSkillsCache {
	return &PinnedMinimalSkillsCache{
		genBy:   make(map[string]uint64),
		byModel: make(map[string][]PiSkillEntry),
	}
}

// NewPinnedMinimalSkillsCacheWithPath returns a PinnedMinimalSkillsCache backed
// by path. Any existing valid JSON snapshot is loaded best-effort; missing or
// corrupt files are ignored so startup never fails.
func NewPinnedMinimalSkillsCacheWithPath(path string) *PinnedMinimalSkillsCache {
	cache := NewPinnedMinimalSkillsCache()
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return cache
	}
	cache.path = trimmed
	if loaded, err := loadPinnedMinimalSkillsFile(trimmed); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Debug("pi.pinned_minimal_skills_load_ignored", "path", trimmed, "error", err)
		}
	} else {
		cache.byModel = loaded
	}
	return cache
}

func sanitizePinnedMinimalSkillsEntries(entries []PiSkillEntry) []PiSkillEntry {
	if len(entries) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(entries))
	valid := make([]PiSkillEntry, 0, len(entries))
	for _, entry := range entries {
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		valid = append(valid, PiSkillEntry{Name: name, Hint: entry.Hint})
	}
	if len(valid) == 0 {
		return nil
	}
	return valid
}

func loadPinnedMinimalSkillsFile(path string) (map[string][]PiSkillEntry, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !info.Mode().IsRegular() {
		return nil, errors.New("pinned minimal skills file is not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, pinnedMinimalSkillsMaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > pinnedMinimalSkillsMaxFileBytes {
		return nil, errors.New("pinned minimal skills file exceeds size limit")
	}
	var payload pinnedMinimalSkillsFile
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}
	if payload.Version != pinnedMinimalSkillsFileVersion {
		return nil, errors.New("unsupported pinned minimal skills version")
	}
	loaded := make(map[string][]PiSkillEntry, len(payload.ByModel))
	for model, entries := range payload.ByModel {
		key := normalizePinnedMinimalSkillsModelKey(model)
		if key == "" {
			continue
		}
		if valid := sanitizePinnedMinimalSkillsEntries(entries); len(valid) > 0 {
			loaded[key] = valid
		}
	}
	return loaded, nil
}

func writePinnedMinimalSkillsFile(path string, snapshot map[string][]PiSkillEntry) error {
	encoded, err := json.Marshal(pinnedMinimalSkillsFile{
		Version: pinnedMinimalSkillsFileVersion,
		ByModel: snapshot,
	})
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".pinned-minimal-skills-*.tmp")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	_, err = temp.Write(encoded)
	if err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(tempName, 0o600)
	}
	if err == nil {
		err = privatefs.ReplaceFile(tempName, path)
	}
	if err != nil {
		_ = os.Remove(tempName)
		return err
	}
	return nil
}

// persistLatest snapshots the latest in-memory map under persistMu -> mu.RLock
// and atomically replaces the backing file so concurrent mutations never write
// an older state over a newer one.
func (c *PinnedMinimalSkillsCache) persistLatest() {
	if c == nil || c.path == "" {
		return
	}
	c.persistMu.Lock()
	defer c.persistMu.Unlock()

	c.mu.RLock()
	rev := c.stateRev
	if rev <= c.persistedRev {
		c.mu.RUnlock()
		return
	}
	snapshot := make(map[string][]PiSkillEntry, len(c.byModel))
	for model, entries := range c.byModel {
		if len(entries) > 0 {
			snapshot[model] = slices.Clone(entries)
		}
	}
	c.mu.RUnlock()

	if err := writePinnedMinimalSkillsFile(c.path, snapshot); err != nil {
		slog.Debug("pi.pinned_minimal_skills_save_failed", "path", c.path, "error", err)
		return
	}
	c.persistedRev = rev
}

func normalizePinnedMinimalSkillsModelKey(model string) string {
	trimmed := strings.TrimSpace(model)
	if rest, ok := strings.CutPrefix(trimmed, piLegacyLocalPrefix); ok && strings.HasPrefix(rest, piLocalProviderPrefix) {
		return rest
	}
	return trimmed
}

// Reserve advances the generation fence for model without clearing or
// persisting any currently recorded pin, returning the generation token that
// ClearIfGen and Commit must present.
func (c *PinnedMinimalSkillsCache) Reserve(model string) uint64 {
	if c == nil {
		return 0
	}
	key := normalizePinnedMinimalSkillsModelKey(model)
	if key == "" {
		return 0
	}
	c.mu.Lock()
	if c.genBy == nil {
		c.genBy = make(map[string]uint64)
	}
	c.nextGen++
	gen := c.nextGen
	c.genBy[key] = gen
	c.mu.Unlock()
	return gen
}

// ClearIfGen removes any recorded pin for model (persisting the removal when
// backed by disk) only if gen is still the active generation for model.
func (c *PinnedMinimalSkillsCache) ClearIfGen(model string, gen uint64) bool {
	if c == nil || gen == 0 {
		return false
	}
	key := normalizePinnedMinimalSkillsModelKey(model)
	if key == "" {
		return false
	}
	c.mu.Lock()
	if c.genBy[key] != gen {
		c.mu.Unlock()
		return false
	}
	_, hadEntry := c.byModel[key]
	if hadEntry {
		delete(c.byModel, key)
		c.stateRev++
	}
	c.mu.Unlock()
	if hadEntry {
		c.persistLatest()
	}
	return true
}

// Begin clears any current pin for model, advances its generation fence, and
// returns the generation token that Commit must present to publish entries.
func (c *PinnedMinimalSkillsCache) Begin(model string) uint64 {
	if c == nil {
		return 0
	}
	key := normalizePinnedMinimalSkillsModelKey(model)
	if key == "" {
		return 0
	}
	c.mu.Lock()
	if c.genBy == nil {
		c.genBy = make(map[string]uint64)
	}
	c.nextGen++
	gen := c.nextGen
	c.genBy[key] = gen
	_, hadEntry := c.byModel[key]
	if hadEntry {
		delete(c.byModel, key)
		c.stateRev++
	}
	c.mu.Unlock()
	if hadEntry {
		c.persistLatest()
	}
	return gen
}

// Commit stores a defensive copy of entries for model (or clears it when
// entries is empty) only if gen is still the active generation for model.
func (c *PinnedMinimalSkillsCache) Commit(model string, gen uint64, entries []PiSkillEntry) bool {
	if c == nil || gen == 0 {
		return false
	}
	key := normalizePinnedMinimalSkillsModelKey(model)
	if key == "" {
		return false
	}
	sanitized := sanitizePinnedMinimalSkillsEntries(entries)
	c.mu.Lock()
	if c.genBy[key] != gen {
		c.mu.Unlock()
		return false
	}
	changed := false
	if len(sanitized) == 0 {
		if _, hadEntry := c.byModel[key]; hadEntry {
			delete(c.byModel, key)
			changed = true
		}
	} else {
		if c.byModel == nil {
			c.byModel = make(map[string][]PiSkillEntry)
		}
		c.byModel[key] = sanitized
		changed = true
	}
	if changed {
		c.stateRev++
	}
	c.mu.Unlock()
	if changed {
		c.persistLatest()
	}
	return true
}

// Invalidate clears any pinned entries for model and advances its generation
// fence so any in-flight warm-up for model cannot commit stale entries.
func (c *PinnedMinimalSkillsCache) Invalidate(model string) {
	if c == nil {
		return
	}
	key := normalizePinnedMinimalSkillsModelKey(model)
	if key == "" {
		return
	}
	c.mu.Lock()
	if c.genBy == nil {
		c.genBy = make(map[string]uint64)
	}
	c.nextGen++
	c.genBy[key] = c.nextGen
	_, hadEntry := c.byModel[key]
	if hadEntry {
		delete(c.byModel, key)
		c.stateRev++
	}
	c.mu.Unlock()
	if hadEntry {
		c.persistLatest()
	}
}

// InvalidateAll clears every pinned entry and fences every in-flight Begin
// across all models so none can commit stale entries.
func (c *PinnedMinimalSkillsCache) InvalidateAll() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.nextGen++
	clear(c.genBy)
	hadEntries := len(c.byModel) > 0
	if hadEntries {
		clear(c.byModel)
		c.stateRev++
	}
	c.mu.Unlock()
	if hadEntries {
		c.persistLatest()
	}
}

// Set atomically stores a defensive copy of entries for model, or removes model
// when entries is empty, superseding any in-flight Begin for model.
func (c *PinnedMinimalSkillsCache) Set(model string, entries []PiSkillEntry) {
	if c == nil {
		return
	}
	key := normalizePinnedMinimalSkillsModelKey(model)
	if key == "" {
		return
	}
	sanitized := sanitizePinnedMinimalSkillsEntries(entries)
	c.mu.Lock()
	if c.genBy == nil {
		c.genBy = make(map[string]uint64)
	}
	c.nextGen++
	c.genBy[key] = c.nextGen
	changed := false
	if len(sanitized) == 0 {
		if _, hadEntry := c.byModel[key]; hadEntry {
			delete(c.byModel, key)
			changed = true
		}
	} else {
		if c.byModel == nil {
			c.byModel = make(map[string][]PiSkillEntry)
		}
		c.byModel[key] = sanitized
		changed = true
	}
	if changed {
		c.stateRev++
	}
	c.mu.Unlock()
	if changed {
		c.persistLatest()
	}
}

// Get returns a defensive copy of the pinned minimal skill entries for model,
// or nil when none are recorded.
func (c *PinnedMinimalSkillsCache) Get(model string) []PiSkillEntry {
	if c == nil {
		return nil
	}
	key := normalizePinnedMinimalSkillsModelKey(model)
	if key == "" {
		return nil
	}
	c.mu.RLock()
	entries := c.byModel[key]
	c.mu.RUnlock()
	if len(entries) == 0 {
		return nil
	}
	return slices.Clone(entries)
}

func piIsManagedLocalModelName(model, defaultModel string) bool {
	resolved := strings.TrimSpace(model)
	if resolved == "" || resolved == piDefaultModel {
		resolved = strings.TrimSpace(defaultModel)
	}
	return resolved == "localmodels-byok" || IsManagedPiModel(resolved)
}

func piIsManagedLocalModel(spec RunSpec) bool {
	return piIsManagedLocalModelName(spec.Model, spec.DefaultModel)
}

// UsesMinimalSkillIndexForModel reports whether a Pi run on the given model
// and context window uses the compact inline skill index instead of Pi's
// full-description --skill expansion.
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

func usesMinimalSkillIndex(spec RunSpec) bool {
	return UsesMinimalSkillIndexForModel(spec.Model, spec.DefaultModel, spec.ContextWindow, spec.DisableMicroPrefix)
}

// piEffectiveSystemPrompt returns spec.SystemPrompt with the compact skill
// index appended at the end for minimal-tier models unless the caller already
// placed a pinned minimal skill index into spec.SystemPrompt.
func piEffectiveSystemPrompt(spec RunSpec) string {
	if spec.SkillsIndexed || !usesMinimalSkillIndex(spec) {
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

func lstatNonSymlinkDir(path string) (os.FileInfo, bool) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !info.IsDir() {
		return nil, false
	}
	return info, true
}

// ReadPiMinimalSkills reads skill directories under <dir>/.agents/skills and
// returns their compact entries sorted by Name ascending. Symlinks and
// non-regular files are ignored.
func ReadPiMinimalSkills(dir string) []PiSkillEntry {
	entries, _ := readPiMinimalSkillsWithModTime(dir)
	return entries
}

func readPiMinimalSkillsWithModTime(dir string) ([]PiSkillEntry, time.Time) {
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
		if strings.HasPrefix(name, ".") || entry.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 || !entry.IsDir() {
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
		hint := piSkillHintFromReader(file)
		_ = file.Close()
		if fileInfo.ModTime().After(newest) {
			newest = fileInfo.ModTime()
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
	if len(entries) == 0 {
		return ""
	}
	header := "<" + tag + ">\nRead .agents/skills/<name>/SKILL.md when a task matches:\n"
	footer := "</" + tag + ">"
	skills := slices.Clone(entries)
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

// FormatPiMinimalSkillIndex formats entries as a compact <skills> prompt block
// bounded by the cold-resume byte and token budgets.
func FormatPiMinimalSkillIndex(entries []PiSkillEntry) string {
	return formatPiSkillIndexBlock("skills", entries)
}

// FormatPiAdditionalSkillIndex formats extra workspace skills as a trailing
// <additional-skills> prompt block.
func FormatPiAdditionalSkillIndex(entries []PiSkillEntry) string {
	return formatPiSkillIndexBlock("additional-skills", entries)
}

func piMinimalSkillIndex(dir string) string {
	return FormatPiMinimalSkillIndex(ReadPiMinimalSkills(dir))
}

// SplitPinnedPiMinimalSkills verifies that every pinned entry exists in
// dir/.agents/skills with an identical Hint byte for byte. When every pinned
// entry matches, it returns the pinned <skills> block, an optional
// <additional-skills> block for remaining workspace skills, and matched=true.
func SplitPinnedPiMinimalSkills(dir string, pinned []PiSkillEntry) (prefixBlock, extraBlock string, matched bool) {
	if len(pinned) == 0 {
		return "", "", false
	}
	actual := ReadPiMinimalSkills(dir)
	if len(actual) == 0 {
		return "", "", false
	}
	actualByName := make(map[string]string, len(actual))
	for _, entry := range actual {
		actualByName[entry.Name] = entry.Hint
	}
	pinnedNames := make(map[string]struct{}, len(pinned))
	for _, entry := range pinned {
		if entry.Name == "" {
			return "", "", false
		}
		if _, dup := pinnedNames[entry.Name]; dup {
			return "", "", false
		}
		hint, ok := actualByName[entry.Name]
		if !ok || hint != entry.Hint {
			return "", "", false
		}
		pinnedNames[entry.Name] = struct{}{}
	}
	var extra []PiSkillEntry
	for _, entry := range actual {
		if _, isPinned := pinnedNames[entry.Name]; !isPinned {
			extra = append(extra, entry)
		}
	}
	return FormatPiMinimalSkillIndex(pinned), FormatPiAdditionalSkillIndex(extra), true
}

// DiscoverCommonMinimalSkills inspects materialized context-view workspaces
// under contextViewsDir and returns the shared minimal skill entries sorted by
// Name ascending with hints taken from the most recently modified qualifying
// view. Symlinks and non-regular files are ignored.
func DiscoverCommonMinimalSkills(contextViewsDir string) []PiSkillEntry {
	root := strings.TrimSpace(contextViewsDir)
	if root == "" {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	type candidateView struct {
		viewName     string
		workspaceDir string
		dirModTime   time.Time
	}
	var candidates []candidateView
	for _, entry := range entries {
		viewName := entry.Name()
		if strings.HasPrefix(viewName, ".") || entry.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 || !entry.IsDir() {
			continue
		}
		viewDir := filepath.Join(root, viewName)
		if _, ok := lstatNonSymlinkDir(viewDir); !ok {
			continue
		}
		workspaceDir := filepath.Join(viewDir, "workspace")
		if _, ok := lstatNonSymlinkDir(workspaceDir); !ok {
			continue
		}
		agentsDir := filepath.Join(workspaceDir, ".agents")
		if _, ok := lstatNonSymlinkDir(agentsDir); !ok {
			continue
		}
		skillsDirInfo, ok := lstatNonSymlinkDir(filepath.Join(agentsDir, "skills"))
		if !ok {
			continue
		}
		candidates = append(candidates, candidateView{
			viewName:     viewName,
			workspaceDir: workspaceDir,
			dirModTime:   skillsDirInfo.ModTime(),
		})
	}
	if len(candidates) == 0 {
		return nil
	}
	slices.SortFunc(candidates, func(a, b candidateView) int {
		if !a.dirModTime.Equal(b.dirModTime) {
			if a.dirModTime.After(b.dirModTime) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.viewName, b.viewName)
	})

	type discoveredView struct {
		viewName string
		modTime  time.Time
		skills   []PiSkillEntry
	}
	views := make([]discoveredView, 0, min(len(candidates), piMaxDiscoveredSkillViews))
	for _, candidate := range candidates {
		if len(views) >= piMaxDiscoveredSkillViews {
			break
		}
		skills, modTime := readPiMinimalSkillsWithModTime(candidate.workspaceDir)
		if len(skills) == 0 {
			continue
		}
		views = append(views, discoveredView{
			viewName: candidate.viewName,
			modTime:  modTime,
			skills:   skills,
		})
	}
	if len(views) == 0 {
		return nil
	}
	slices.SortFunc(views, func(a, b discoveredView) int {
		if !a.modTime.Equal(b.modTime) {
			if a.modTime.After(b.modTime) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.viewName, b.viewName)
	})

	type skillSignature struct {
		names []string
		set   map[string]struct{}
	}
	seenSignatures := make(map[string]struct{})
	signatures := make([]skillSignature, 0, piMaxDiscoveredSkillSignatures)
	for _, view := range views {
		if len(signatures) >= piMaxDiscoveredSkillSignatures {
			break
		}
		names := make([]string, len(view.skills))
		for i, skill := range view.skills {
			names[i] = skill.Name
		}
		sigKey := strings.Join(names, "\x00")
		if _, dup := seenSignatures[sigKey]; dup {
			continue
		}
		seenSignatures[sigKey] = struct{}{}
		nameSet := make(map[string]struct{}, len(names))
		for _, name := range names {
			nameSet[name] = struct{}{}
		}
		signatures = append(signatures, skillSignature{
			names: names,
			set:   nameSet,
		})
	}

	maxCount := 0
	for _, sig := range signatures {
		if len(sig.names) > maxCount {
			maxCount = len(sig.names)
		}
	}
	if maxCount == 0 {
		return nil
	}
	minCount := (maxCount + 1) / 2
	var common map[string]struct{}
	for _, sig := range signatures {
		if len(sig.names) < minCount {
			continue
		}
		if common == nil {
			common = make(map[string]struct{}, len(sig.names))
			for _, name := range sig.names {
				common[name] = struct{}{}
			}
			continue
		}
		for name := range common {
			if _, ok := sig.set[name]; !ok {
				delete(common, name)
			}
		}
	}
	if len(common) == 0 {
		return nil
	}

	// Only qualifying views (skill count >= minCount) contribute hints so a
	// newer stripped-down outlier view cannot poison standard hints.
	newestHint := make(map[string]string, len(common))
	for _, view := range views {
		if len(view.skills) < minCount {
			continue
		}
		for _, skill := range view.skills {
			if _, wanted := common[skill.Name]; !wanted {
				continue
			}
			if _, seen := newestHint[skill.Name]; !seen {
				newestHint[skill.Name] = skill.Hint
			}
		}
		if len(newestHint) == len(common) {
			break
		}
	}

	resultNames := make([]string, 0, len(common))
	for name := range common {
		resultNames = append(resultNames, name)
	}
	slices.Sort(resultNames)
	result := make([]PiSkillEntry, len(resultNames))
	for i, name := range resultNames {
		result[i] = PiSkillEntry{Name: name, Hint: newestHint[name]}
	}
	return result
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

func piSkillHintFromMarkdown(skillFile string) string {
	file, err := os.Open(skillFile)
	if err != nil {
		return ""
	}
	defer file.Close()
	return piSkillHintFromReader(file)
}

func piSkillHintFromReader(r io.Reader) string {
	buf, err := io.ReadAll(io.LimitReader(r, piSkillFrontmatterReadLimit))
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
	description := strings.Join(strings.Fields(fm.Description), " ")
	hint := piFirstSentence(description)
	prefix := hint
	if runes := []rune(hint); len(runes) > piSkillHintMaxRunes {
		prefix = string(runes[:piSkillHintMaxRunes])
	}
	return piTrimSkillHint(hint, prefix)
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
