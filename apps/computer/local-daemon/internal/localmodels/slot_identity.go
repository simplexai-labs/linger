package localmodels

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

const (
	slotPiModelPrefix     = localPiProviderPrefix + "slot-"
	slotAliasesSchema     = "linger.local-models-slot-aliases/v1"
	slotAliasesFileName   = "slot-aliases.json"
	maxSlotAliasesBytes   = 256 << 10
	maxSlotSlugLen        = 48
	maxLegacyPiModelsSlot = 32
	maxStoredSlotAliases  = 256
)

type slotAliasesDoc struct {
	Schema   string              `json:"schema"`
	Aliases  map[string][]string `json:"aliases"`
	ModelIDs map[string][]string `json:"model_ids,omitempty"`
}

type slotAliasesSnapshot struct {
	aliases  map[string][]string
	modelIDs map[string][]string
}

func (s slotAliasesSnapshot) empty() bool {
	return len(s.aliases) == 0 && len(s.modelIDs) == 0
}

// SlotPiModelID returns the stable logical Pi model selector for a curated
// local model slot (`localmodels-lib-slot-<slug>/<slug>`). It always starts
// with `localmodels-lib-` and stays within 120 characters so existing
// local-model prefix checks and TeamHub runtime_model constraints hold.
func SlotPiModelID(slotID string) string {
	trimmed := strings.TrimSpace(slotID)
	if trimmed == "" || len(trimmed) > 120 || !groupIDPattern.MatchString(trimmed) {
		return ""
	}
	slug := trimmed
	if len(slug) > maxSlotSlugLen {
		sum := sha256.Sum256([]byte(trimmed))
		slug = trimmed[:maxSlotSlugLen-9] + "-" + hex.EncodeToString(sum[:4])
	}
	return slotPiModelPrefix + slug + "/" + slug
}

// IsSlotPiModel reports whether piModel is a stable logical slot Pi selector.
func IsSlotPiModel(piModel string) bool {
	return strings.HasPrefix(NormalizeLocalPiModel(piModel), slotPiModelPrefix)
}

func slotAliasesPath(stateDir string) string {
	trimmed := strings.TrimSpace(stateDir)
	if trimmed == "" {
		return ""
	}
	return filepath.Join(filepath.Clean(trimmed), slotAliasesFileName)
}

func readSlotAliasesData(stateDir string) (map[string][]string, map[string][]string) {
	path := slotAliasesPath(stateDir)
	if path == "" {
		return nil, nil
	}
	raw, err := privatefs.ReadFile(path, maxSlotAliasesBytes)
	if err != nil {
		return nil, nil
	}
	var doc slotAliasesDoc
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Schema != slotAliasesSchema {
		return nil, nil
	}
	piOut := make(map[string][]string, len(doc.Aliases))
	for slotID, ids := range doc.Aliases {
		if len(slotID) == 0 || len(slotID) > 120 || !groupIDPattern.MatchString(slotID) {
			continue
		}
		var cleaned []string
		for _, id := range ids {
			norm := NormalizeLocalPiModel(id)
			if norm == "" || len(norm) > 200 || IsSlotPiModel(norm) || slices.Contains(cleaned, norm) {
				continue
			}
			cleaned = append(cleaned, norm)
			if len(cleaned) >= maxStoredSlotAliases {
				break
			}
		}
		if len(cleaned) > 0 {
			sort.Strings(cleaned)
			piOut[slotID] = cleaned
		}
	}
	modelIDOut := make(map[string][]string, len(doc.ModelIDs))
	for slotID, ids := range doc.ModelIDs {
		if len(slotID) == 0 || len(slotID) > 120 || !groupIDPattern.MatchString(slotID) {
			continue
		}
		var cleaned []string
		for _, id := range ids {
			trimmed := strings.TrimSpace(id)
			if !ValidModelID(trimmed) || slices.Contains(cleaned, trimmed) {
				continue
			}
			cleaned = append(cleaned, trimmed)
			if len(cleaned) >= maxStoredSlotAliases {
				break
			}
		}
		if len(cleaned) > 0 {
			sort.Strings(cleaned)
			modelIDOut[slotID] = cleaned
		}
	}
	return piOut, modelIDOut
}

func readSlotAliases(stateDir string) map[string][]string {
	aliases, _ := readSlotAliasesData(stateDir)
	return aliases
}

func writeSlotAliasesSnapshot(stateDir string, snap slotAliasesSnapshot) {
	path := slotAliasesPath(stateDir)
	if path == "" {
		return
	}
	doc := slotAliasesDoc{
		Schema:   slotAliasesSchema,
		Aliases:  snap.aliases,
		ModelIDs: snap.modelIDs,
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return
	}
	_ = privatefs.EnsureDir(filepath.Dir(path))
	_ = privatefs.WriteFile(path, encoded, false)
}

func writeSlotAliases(stateDir string, aliases map[string][]string) {
	writeSlotAliasesSnapshot(stateDir, slotAliasesSnapshot{aliases: aliases})
}

// loadSlotAliasesLocked initializes l.slotAliases and l.slotModelIDs from disk
// once per Library. Caller holds l.mu.
func (l *Library) loadSlotAliasesLocked() {
	if l.slotAliasesLoaded {
		return
	}
	l.slotAliasesLoaded = true
	if l.slotAliases == nil {
		l.slotAliases = make(map[string][]string)
	}
	if l.slotModelIDs == nil {
		l.slotModelIDs = make(map[string][]string)
	}
	tool := l.currentTool()
	if tool == nil || strings.TrimSpace(tool.StateDirectory) == "" {
		return
	}
	piAliases, modelIDs := readSlotAliasesData(tool.StateDirectory)
	for slotID, ids := range piAliases {
		l.slotAliases[slotID] = ids
	}
	for slotID, ids := range modelIDs {
		l.slotModelIDs[slotID] = ids
	}
}

func (l *Library) recordSlotAliasLocked(slotID, piModel string) bool {
	slotID = strings.TrimSpace(slotID)
	norm := NormalizeLocalPiModel(piModel)
	if slotID == "" || norm == "" || len(norm) > 200 || IsSlotPiModel(norm) {
		return false
	}
	l.loadSlotAliasesLocked()
	existing := l.slotAliases[slotID]
	if slices.Contains(existing, norm) {
		return false
	}
	if len(existing) >= maxStoredSlotAliases {
		return false
	}
	next := append(slices.Clone(existing), norm)
	sort.Strings(next)
	l.slotAliases[slotID] = next
	return true
}

func (l *Library) recordSlotModelIDLocked(slotID, modelID string) bool {
	slotID = strings.TrimSpace(slotID)
	trimmed := strings.TrimSpace(modelID)
	if slotID == "" || !ValidModelID(trimmed) {
		return false
	}
	l.loadSlotAliasesLocked()
	existing := l.slotModelIDs[slotID]
	if slices.Contains(existing, trimmed) {
		return false
	}
	if len(existing) >= maxStoredSlotAliases {
		return false
	}
	next := append(slices.Clone(existing), trimmed)
	sort.Strings(next)
	l.slotModelIDs[slotID] = next
	return true
}

func (l *Library) cloneSlotAliasesLocked() map[string][]string {
	copied := make(map[string][]string, len(l.slotAliases))
	for slotID, ids := range l.slotAliases {
		if len(ids) > 0 {
			copied[slotID] = slices.Clone(ids)
		}
	}
	return copied
}

func (l *Library) cloneSlotModelIDsLocked() map[string][]string {
	copied := make(map[string][]string, len(l.slotModelIDs))
	for slotID, ids := range l.slotModelIDs {
		if len(ids) > 0 {
			copied[slotID] = slices.Clone(ids)
		}
	}
	return copied
}

func (l *Library) cloneSlotAliasesSnapshotLocked() slotAliasesSnapshot {
	return slotAliasesSnapshot{
		aliases:  l.cloneSlotAliasesLocked(),
		modelIDs: l.cloneSlotModelIDsLocked(),
	}
}

// populateSlotIdentityLocked stamps stable slot_pi_model and legacy_pi_models
// onto curated slot rows and returns a snapshot of slot aliases to persist
// outside l.mu when new physical selectors or model IDs were observed.
// Custom / local_import rows omit SlotID and are never aliased.
// Caller holds l.mu.
func (l *Library) populateSlotIdentityLocked(snapshot *wire.LocalModelsSnapshot) (slotAliasesSnapshot, bool) {
	if snapshot == nil || !snapshot.Available {
		return slotAliasesSnapshot{}, false
	}
	l.loadSlotAliasesLocked()
	changed := false
	for i := range snapshot.Models {
		row := &snapshot.Models[i]
		if row.SlotID == "" {
			continue
		}
		if l.recordSlotModelIDLocked(row.SlotID, row.ID) {
			changed = true
		}
		if row.PiModel != "" {
			if l.recordSlotAliasLocked(row.SlotID, row.PiModel) {
				changed = true
			}
		}
	}
	for i := range snapshot.Models {
		row := &snapshot.Models[i]
		if row.SlotID == "" {
			continue
		}
		slotPi := SlotPiModelID(row.SlotID)
		if slotPi == "" {
			continue
		}
		row.SlotPiModel = slotPi
		known := l.slotAliases[row.SlotID]
		if len(known) > 0 {
			legacy := make([]string, 0, min(len(known), maxLegacyPiModelsSlot))
			for _, id := range known {
				if !sameLocalPiModel(id, slotPi) {
					legacy = append(legacy, id)
					if len(legacy) >= maxLegacyPiModelsSlot {
						break
					}
				}
			}
			if len(legacy) > 0 {
				row.LegacyPiModels = legacy
			}
		}
	}
	if !changed {
		return slotAliasesSnapshot{}, false
	}
	return l.cloneSlotAliasesSnapshotLocked(), true
}

func slotRowPriority(state string) int {
	switch state {
	case "loaded":
		return 6
	case "loading":
		return 5
	case "idle":
		return 4
	case "failed":
		return 3
	case "downloading":
		return 2
	case "absent":
		return 1
	default:
		return 0
	}
}

func matchRowByPiModelInModels(models []wire.LocalModel, aliases map[string][]string, piModel string) *wire.LocalModel {
	if strings.TrimSpace(piModel) == "" || len(models) == 0 {
		return nil
	}
	// 1. Direct exact physical match when that variant is installed/active.
	var exactAbsent *wire.LocalModel
	for i := range models {
		row := &models[i]
		if row.PiModel != "" && sameLocalPiModel(row.PiModel, piModel) {
			if row.State != "absent" {
				return row
			}
			if exactAbsent == nil {
				exactAbsent = row
			}
		}
	}

	// 2. Determine target slot_id from slot_pi_model, legacy_pi_models, exactAbsent, or persisted aliases.
	targetSlot := ""
	if exactAbsent != nil && exactAbsent.SlotID != "" {
		targetSlot = exactAbsent.SlotID
	}
	if targetSlot == "" {
		for i := range models {
			row := &models[i]
			if row.SlotID == "" {
				continue
			}
			slotPi := row.SlotPiModel
			if slotPi == "" {
				slotPi = SlotPiModelID(row.SlotID)
			}
			if slotPi != "" && sameLocalPiModel(slotPi, piModel) {
				targetSlot = row.SlotID
				break
			}
			if slices.ContainsFunc(row.LegacyPiModels, func(legacy string) bool { return sameLocalPiModel(legacy, piModel) }) {
				targetSlot = row.SlotID
				break
			}
		}
	}
	if targetSlot == "" && len(aliases) > 0 {
		for slotID, ids := range aliases {
			if sameLocalPiModel(SlotPiModelID(slotID), piModel) ||
				slices.ContainsFunc(ids, func(legacy string) bool { return sameLocalPiModel(legacy, piModel) }) {
				targetSlot = slotID
				break
			}
		}
	}

	if targetSlot != "" {
		var best *wire.LocalModel
		bestScore := -1
		for i := range models {
			row := &models[i]
			if row.SlotID != targetSlot {
				continue
			}
			score := slotRowPriority(row.State)
			if best == nil || score > bestScore {
				best = row
				bestScore = score
			}
		}
		if best != nil && (best.State != "absent" || exactAbsent == nil) {
			return best
		}
	}
	return exactAbsent
}

// resolveRowByPiModelLocked resolves a physical Pi selector, a stable slot Pi
// selector, or a legacy variant Pi selector to the slot's best matching row
// (preferring loaded > loading > idle > failed > downloading > absent).
// Caller holds l.mu.
func (l *Library) resolveRowByPiModelLocked(piModel string) *wire.LocalModel {
	if l.current == nil || !l.current.Available {
		return nil
	}
	l.loadSlotAliasesLocked()
	return matchRowByPiModelInModels(l.current.Models, l.slotAliases, piModel)
}

// ResolveActivePiModel maps a stable slot Pi selector or legacy variant Pi
// selector to the currently installed/active physical Pi selector exposed in
// pi-home/.pi/agent/models.json. Non-slot and unknown selectors pass through
// normalized. When l.current is still nil on cold start, falls back to the
// on-disk runtime-index / slot-aliases records.
func (l *Library) ResolveActivePiModel(piModel string) string {
	norm := NormalizeLocalPiModel(piModel)
	if l == nil || norm == "" {
		return norm
	}
	l.mu.Lock()
	if l.current != nil {
		if row := l.resolveRowByPiModelLocked(norm); row != nil && row.PiModel != "" {
			resolved := NormalizeLocalPiModel(row.PiModel)
			l.mu.Unlock()
			return resolved
		}
		l.mu.Unlock()
		return norm
	}
	l.mu.Unlock()
	if tool := l.currentTool(); tool != nil && strings.TrimSpace(tool.StateDirectory) != "" {
		if _, rec, found := findDiskModelByPiModel(tool.StateDirectory, norm); found && rec.PiModel != "" {
			return NormalizeLocalPiModel(rec.PiModel)
		}
	}
	return norm
}

func resolveDiskRecordBySlotAlias(stateDir string, records []diskModelRecord, piModel string) (diskModelRecord, bool) {
	if strings.TrimSpace(piModel) == "" || len(records) == 0 {
		return diskModelRecord{}, false
	}
	aliases := readSlotAliases(stateDir)
	if len(aliases) == 0 {
		return diskModelRecord{}, false
	}
	var targetSlot string
	for slotID, ids := range aliases {
		if sameLocalPiModel(SlotPiModelID(slotID), piModel) ||
			slices.ContainsFunc(ids, func(legacy string) bool { return sameLocalPiModel(legacy, piModel) }) {
			targetSlot = slotID
			break
		}
	}
	if targetSlot == "" {
		return diskModelRecord{}, false
	}
	known := aliases[targetSlot]
	var best diskModelRecord
	bestScore := -1
	for _, rec := range records {
		if !slices.ContainsFunc(known, func(id string) bool { return sameLocalPiModel(id, rec.PiModel) }) {
			continue
		}
		score := slotRowPriority(rec.State)
		if score > bestScore {
			best = rec
			bestScore = score
		}
	}
	if bestScore >= 0 {
		return best, true
	}
	return diskModelRecord{}, false
}

func piModelMatchesModelIDProvider(piModel, modelID string) bool {
	providerID := localPiProviderID(modelID)
	if providerID == "" {
		return false
	}
	prefix, _, ok := strings.Cut(NormalizeLocalPiModel(piModel), "/")
	return ok && strings.EqualFold(prefix, providerID)
}

func slotIDForModelID(models []wire.LocalModel, piAliases, modelIDs map[string][]string, modelID string) string {
	for slotID, ids := range modelIDs {
		if slices.Contains(ids, modelID) {
			return slotID
		}
	}
	for slotID, pis := range piAliases {
		if slices.ContainsFunc(pis, func(pi string) bool { return piModelMatchesModelIDProvider(pi, modelID) }) {
			return slotID
		}
	}
	for i := range models {
		row := &models[i]
		if row.SlotID == "" {
			continue
		}
		if row.ID == modelID {
			return row.SlotID
		}
		if slices.ContainsFunc(row.LegacyPiModels, func(pi string) bool { return piModelMatchesModelIDProvider(pi, modelID) }) {
			return row.SlotID
		}
	}
	return ""
}

func matchRowByModelIDInModels(
	models []wire.LocalModel,
	switchTargets map[string]string,
	piAliases map[string][]string,
	modelIDs map[string][]string,
	modelID string,
) *wire.LocalModel {
	trimmed := strings.TrimSpace(modelID)
	if trimmed == "" || len(models) == 0 {
		return nil
	}
	// 1. Direct exact physical match when that variant is still installed/active.
	var exactAbsent *wire.LocalModel
	for i := range models {
		row := &models[i]
		if row.ID == trimmed {
			if row.State != "absent" {
				return row
			}
			if exactAbsent == nil {
				exactAbsent = row
			}
		}
	}

	// 2. Follow an active or recently completed variant switch target.
	if nextID := switchTargets[trimmed]; nextID != "" {
		for i := range models {
			row := &models[i]
			if row.ID == nextID && row.State != "absent" {
				return row
			}
		}
	}

	// 3. Resolve curated slot alias (custom / local_import rows omit SlotID and never match).
	targetSlot := ""
	if exactAbsent != nil && exactAbsent.SlotID != "" {
		targetSlot = exactAbsent.SlotID
	}
	if targetSlot == "" {
		targetSlot = slotIDForModelID(models, piAliases, modelIDs, trimmed)
	}
	if targetSlot != "" {
		var best *wire.LocalModel
		bestScore := -1
		for i := range models {
			row := &models[i]
			if row.SlotID != targetSlot {
				continue
			}
			score := slotRowPriority(row.State)
			if best == nil || score > bestScore {
				best = row
				bestScore = score
			}
		}
		if best != nil && (best.State != "absent" || exactAbsent == nil) {
			return best
		}
	}
	return exactAbsent
}

// resolveRowByModelIDLocked resolves a physical model ID (including a retired
// variant ID removed after a variant switch) to the slot's best matching row.
// Caller holds l.mu.
func (l *Library) resolveRowByModelIDLocked(modelID string) *wire.LocalModel {
	if l.current == nil || !l.current.Available {
		return nil
	}
	l.loadSlotAliasesLocked()
	return matchRowByModelIDInModels(l.current.Models, l.variantSwitchTargets, l.slotAliases, l.slotModelIDs, modelID)
}

// ResolveActiveModelID resolves a persisted physical local model ID (including
// one removed after a variant switch) to the currently active physical model ID
// in the same curated slot. Unaliased, custom, and unknown IDs pass through
// unchanged. When l.current is nil on cold start, falls back to on-disk
// runtime-index / slot-aliases records.
func (l *Library) ResolveActiveModelID(modelID string) string {
	trimmed := strings.TrimSpace(modelID)
	if l == nil || trimmed == "" {
		return trimmed
	}
	l.mu.Lock()
	if l.current != nil {
		if row := l.resolveRowByModelIDLocked(trimmed); row != nil && row.ID != "" {
			resolved := row.ID
			l.mu.Unlock()
			return resolved
		}
		if nextID := l.variantSwitchTargets[trimmed]; nextID != "" {
			l.mu.Unlock()
			return nextID
		}
		l.mu.Unlock()
		return trimmed
	}
	if nextID := l.variantSwitchTargets[trimmed]; nextID != "" {
		l.mu.Unlock()
		return nextID
	}
	l.mu.Unlock()
	if tool := l.currentTool(); tool != nil && strings.TrimSpace(tool.StateDirectory) != "" {
		if _, rec, found := findDiskModelByID(tool.StateDirectory, trimmed); found && rec.ID != "" {
			return rec.ID
		}
	}
	return trimmed
}

func resolveDiskRecordByModelIDSlotAlias(stateDir string, records []diskModelRecord, modelID string) (diskModelRecord, bool) {
	trimmed := strings.TrimSpace(modelID)
	if trimmed == "" || len(records) == 0 {
		return diskModelRecord{}, false
	}
	piAliases, modelIDs := readSlotAliasesData(stateDir)
	if len(piAliases) == 0 && len(modelIDs) == 0 {
		return diskModelRecord{}, false
	}
	targetSlot := slotIDForModelID(nil, piAliases, modelIDs, trimmed)
	if targetSlot == "" {
		return diskModelRecord{}, false
	}
	knownIDs := modelIDs[targetSlot]
	knownPis := piAliases[targetSlot]
	var best diskModelRecord
	bestScore := -1
	for _, rec := range records {
		matched := slices.Contains(knownIDs, rec.ID) ||
			(rec.PiModel != "" && slices.ContainsFunc(knownPis, func(pi string) bool { return sameLocalPiModel(pi, rec.PiModel) }))
		if !matched {
			continue
		}
		score := slotRowPriority(rec.State)
		if score > bestScore {
			best = rec
			bestScore = score
		}
	}
	if bestScore >= 0 {
		return best, true
	}
	return diskModelRecord{}, false
}
