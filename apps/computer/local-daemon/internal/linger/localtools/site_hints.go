package localtools

import (
	"cmp"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

// learnedUIQuirk is a strictly allowlisted enum tag representing a structural
// recovery pattern discovered on a specific domain or canonical app ID. Free
// text from web pages, window titles, or model outputs is never stored on disk,
// preventing cross-session indirect prompt injection.
type learnedUIQuirk string

const (
	quirkKeysRefusedSetValue  learnedUIQuirk = "keys_refused_set_value"
	quirkTargetOccludedScroll learnedUIQuirk = "target_occluded_scroll"
	quirkSilentClickFallback  learnedUIQuirk = "silent_click_fallback"
	quirkSeparateModalWindow  learnedUIQuirk = "separate_modal_window"
	quirkSaveSheetHelper      learnedUIQuirk = "save_sheet_helper"
)

const (
	learnedUIHintTTL          = 30 * 24 * time.Hour
	maxLearnedUIHintTargets   = 128
	maxLearnedQuirksPerTarget = 2
)

var (
	learnedUIHintNow              = time.Now
	canonicalLearnedAppKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._!-]{1,79}$`)
	canonicalLearnedHostPattern   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$`)
)

var learnedUIQuirkTemplates = map[learnedUIQuirk]string{
	quirkKeysRefusedSetValue:  "Learned hint: keyboard typing was refused here earlier; prefer direct setValue or paste.",
	quirkTargetOccludedScroll: "Learned hint: sticky headers or overlays occluded targets here earlier; dismiss overlays or scroll target into center view before clicking.",
	quirkSilentClickFallback:  "Learned hint: outer container clicks produced no UI change here earlier; click specific child controls/links or logical coordinates.",
	quirkSeparateModalWindow:  "Learned hint: dialogs here open as separate windows or floating panels; check list_windows or NEW_FLOATING_PANEL.",
	quirkSaveSheetHelper:      "Learned hint: manual Save shortcuts stalled here earlier; use 1-call await app.saveSheet(targetPath).",
}

var builtinSiteHints = map[string]appHintEntry{
	"github.com": {
		canonicalKey: "site:github.com",
		hint:         "Site hint (github.com): prefer v.search(query) or explicit searchbox/button refs; confirm filter dropdowns or PR dialogs update via v.expect before reading list rows.",
	},
	"notion.so": {
		canonicalKey: "site:notion.so",
		hint:         "Site hint (notion.so): click rich-text blocks to activate focus before typing or pasting; use v.search(query) or quick-find instead of deep sidebar scrolling.",
	},
	"feishu.cn": {
		canonicalKey: "site:feishu-lark",
		hint:         "Site hint (feishu/lark): Base and sheet grids render on canvas; use toolbar search/export refs or v.capture({som: true}) + ui.clickAt(x, y, {visual: 'always'}) for grid cells.",
	},
	"larksuite.com": {
		canonicalKey: "site:feishu-lark",
		hint:         "Site hint (feishu/lark): Base and sheet grids render on canvas; use toolbar search/export refs or v.capture({som: true}) + ui.clickAt(x, y, {visual: 'always'}) for grid cells.",
	},
	"docs.google.com": {
		canonicalKey: "site:docs.google.com",
		hint:         "Site hint (docs.google.com): document canvas omits body text from DOM inputs; interact via menu bar refs (File/Edit) or keyboard shortcuts after focusing the editor.",
	},
	"figma.com": {
		canonicalKey: "site:figma.com",
		hint:         "Site hint (figma.com): the design canvas is WebGL; drive surrounding toolbar/layer DOM refs or use v.capture({som: true}) + ui.clickAt(x, y, {visual: 'always'}) on canvas targets.",
	},
}

type learnedUIHintRecord struct {
	Quirks    []learnedUIQuirk `json:"quirks"`
	UpdatedAt time.Time        `json:"updated_at"`
}

type learnedUIHintsFile struct {
	Targets map[string]learnedUIHintRecord `json:"targets"`
}

func isValidLearnedUIQuirk(q learnedUIQuirk) bool {
	_, ok := learnedUIQuirkTemplates[q]
	return ok
}

func canonicalSiteHintTarget(rawURL string) (host string, regSite string, targetKey string, ok bool) {
	if !isRecordableDomainRoute(rawURL) {
		return "", "", "", false
	}
	parsedHost := ""
	if idx := strings.Index(rawURL, "://"); idx >= 0 {
		rest := rawURL[idx+3:]
		if slash := strings.IndexAny(rest, "/?#"); slash >= 0 {
			rest = rest[:slash]
		}
		if at := strings.LastIndexByte(rest, '@'); at >= 0 {
			rest = rest[at+1:]
		}
		if colon := strings.IndexByte(rest, ':'); colon >= 0 {
			rest = rest[:colon]
		}
		parsedHost = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(rest), "."))
	}
	parsedHost = strings.TrimPrefix(parsedHost, "www.")
	regSite = strings.ToLower(strings.TrimSpace(siteOf(rawURL)))
	if parsedHost == "" || len(parsedHost) > 120 || !canonicalLearnedHostPattern.MatchString(parsedHost) {
		return "", "", "", false
	}
	return parsedHost, regSite, "site:" + parsedHost, true
}

func canonicalAppHintTarget(canonicalAppID string) (targetKey string, ok bool) {
	norm := normalizeCanonicalAppID(canonicalAppID)
	if norm == "" || strings.Contains(norm, " ") || !canonicalLearnedAppKeyPattern.MatchString(norm) {
		return "", false
	}
	// Require bundle-style dot, Windows .exe/AUMID bang, or known Linux binary table membership
	// so arbitrary single-word display titles never persist as app keys.
	if !strings.Contains(norm, ".") && !strings.Contains(norm, "!") {
		if _, found := linuxAppHints[norm]; !found {
			return "", false
		}
	}
	return "app:" + norm, true
}

func isValidLearnedTargetKey(targetKey string) bool {
	if strings.HasPrefix(targetKey, "site:") {
		host := strings.TrimPrefix(targetKey, "site:")
		return host != "" && len(host) <= 120 && canonicalLearnedHostPattern.MatchString(host) && isRecordableDomainRoute("https://"+host+"/")
	}
	if strings.HasPrefix(targetKey, "app:") {
		appID := strings.TrimPrefix(targetKey, "app:")
		_, ok := canonicalAppHintTarget(appID)
		return ok
	}
	return false
}

func isLearnedUIHintExpired(rec learnedUIHintRecord, now time.Time) bool {
	if len(rec.Quirks) == 0 || rec.UpdatedAt.IsZero() {
		return true
	}
	return now.Sub(rec.UpdatedAt) > learnedUIHintTTL
}

func sanitizeLearnedQuirkSlice(raw []learnedUIQuirk) []learnedUIQuirk {
	if len(raw) == 0 {
		return nil
	}
	out := make([]learnedUIQuirk, 0, min(len(raw), maxLearnedQuirksPerTarget))
	for _, q := range raw {
		if !isValidLearnedUIQuirk(q) || slices.Contains(out, q) {
			continue
		}
		out = append(out, q)
		if len(out) >= maxLearnedQuirksPerTarget {
			break
		}
	}
	return out
}

func renderLearnedQuirksText(quirks []learnedUIQuirk) string {
	var parts []string
	for _, q := range quirks {
		if tpl, ok := learnedUIQuirkTemplates[q]; ok {
			parts = append(parts, tpl)
		}
	}
	return strings.Join(parts, " ")
}

func combineBoundedUIHint(baseHint, learnedHint string) string {
	base := strings.TrimSpace(baseHint)
	learned := strings.TrimSpace(learnedHint)
	if base == "" {
		if len(learned) > maxAppHintBytes {
			return learned[:maxAppHintBytes]
		}
		return learned
	}
	if learned == "" {
		return base
	}
	combined := base + " " + learned
	if len(combined) <= maxAppHintBytes {
		return combined
	}
	return base
}

func lookupStaticSiteHint(host, regSite string) (canonicalKey string, hint string, ok bool) {
	if entry, found := builtinSiteHints[strings.ToLower(strings.TrimSpace(host))]; found {
		return entry.canonicalKey, entry.hint, true
	}
	if regSite != "" && regSite != host {
		if entry, found := builtinSiteHints[strings.ToLower(strings.TrimSpace(regSite))]; found {
			return entry.canonicalKey, entry.hint, true
		}
	}
	return "", "", false
}

func lookupStaticSiteHintByKey(canonicalKey string) (string, bool) {
	if !strings.HasPrefix(canonicalKey, "site:") {
		return "", false
	}
	for _, entry := range builtinSiteHints {
		if entry.canonicalKey == canonicalKey {
			return entry.hint, true
		}
	}
	return "", false
}

func (m *Manager) learnedUIHintsPath(tenantID, ownerActorID string) string {
	if tenantID == "" && ownerActorID == "" {
		return filepath.Join(m.options.StateDirectory, "computer-tools", "learned-ui-hints.json")
	}
	return filepath.Join(m.options.StateDirectory, "computer-tools", "learned-ui-hints-"+domainRoutesOwnerKey(tenantID, ownerActorID)+".json")
}

func (m *Manager) loadLearnedUIHintsLocked(tenantID, ownerActorID string) map[string]learnedUIHintRecord {
	if m.learnedHints == nil {
		m.learnedHints = map[string]map[string]learnedUIHintRecord{}
	}
	ownerKey := domainRoutesOwnerKey(tenantID, ownerActorID)
	if existing, loaded := m.learnedHints[ownerKey]; loaded {
		return existing
	}
	targets := map[string]learnedUIHintRecord{}
	m.learnedHints[ownerKey] = targets
	if m.options.StateDirectory == "" {
		return targets
	}
	data, err := privatefs.ReadFile(m.learnedUIHintsPath(tenantID, ownerActorID), 256*1024)
	if err != nil {
		return targets
	}
	var stored learnedUIHintsFile
	if json.Unmarshal(data, &stored) != nil || stored.Targets == nil {
		return targets
	}
	now := learnedUIHintNow().UTC()
	for key, rec := range stored.Targets {
		if !isValidLearnedTargetKey(key) || isLearnedUIHintExpired(rec, now) {
			continue
		}
		cleanQuirks := sanitizeLearnedQuirkSlice(rec.Quirks)
		if len(cleanQuirks) == 0 {
			continue
		}
		targets[key] = learnedUIHintRecord{Quirks: cleanQuirks, UpdatedAt: rec.UpdatedAt}
	}
	trimLearnedUIHints(targets)
	return targets
}

func trimLearnedUIHints(targets map[string]learnedUIHintRecord) {
	if len(targets) <= maxLearnedUIHintTargets {
		return
	}
	type item struct {
		key       string
		updatedAt time.Time
	}
	items := make([]item, 0, len(targets))
	for k, rec := range targets {
		items = append(items, item{key: k, updatedAt: rec.UpdatedAt})
	}
	slices.SortFunc(items, func(a, b item) int {
		if c := a.updatedAt.Compare(b.updatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.key, b.key)
	})
	for _, old := range items[:len(targets)-maxLearnedUIHintTargets] {
		delete(targets, old.key)
	}
}

// LearnedUIHintText returns the hardcoded template rendering of any unexpired
// enum quirks learned for targetKey ("site:<domain>" or "app:<canonicalID>").
func (m *Manager) LearnedUIHintText(tenantID, ownerActorID, targetKey string) string {
	if m == nil || !isValidLearnedTargetKey(targetKey) {
		return ""
	}
	m.learnedHintsMu.Lock()
	defer m.learnedHintsMu.Unlock()
	targets := m.loadLearnedUIHintsLocked(tenantID, ownerActorID)
	rec, ok := targets[targetKey]
	if !ok || isLearnedUIHintExpired(rec, learnedUIHintNow().UTC()) {
		delete(targets, targetKey)
		return ""
	}
	return renderLearnedQuirksText(rec.Quirks)
}

// RecordLearnedUIQuirk persists an allowlisted enum quirk for targetKey under
// (tenantID, ownerActorID). Unknown quirk tags or invalid target keys are
// silently ignored.
func (m *Manager) RecordLearnedUIQuirk(tenantID, ownerActorID, targetKey string, quirk learnedUIQuirk) error {
	if m == nil || !isValidLearnedUIQuirk(quirk) || !isValidLearnedTargetKey(targetKey) {
		return nil
	}
	m.learnedHintsMu.Lock()
	defer m.learnedHintsMu.Unlock()
	targets := m.loadLearnedUIHintsLocked(tenantID, ownerActorID)
	now := learnedUIHintNow().UTC()
	for k, rec := range targets {
		if isLearnedUIHintExpired(rec, now) {
			delete(targets, k)
		}
	}
	rec := targets[targetKey]
	merged := make([]learnedUIQuirk, 0, maxLearnedQuirksPerTarget)
	merged = append(merged, quirk)
	for _, existing := range rec.Quirks {
		if existing != quirk && isValidLearnedUIQuirk(existing) && len(merged) < maxLearnedQuirksPerTarget {
			merged = append(merged, existing)
		}
	}
	targets[targetKey] = learnedUIHintRecord{
		Quirks:    merged,
		UpdatedAt: now,
	}
	trimLearnedUIHints(targets)
	if m.options.StateDirectory == "" {
		return nil
	}
	encoded, err := json.MarshalIndent(learnedUIHintsFile{Targets: targets}, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	return privatefs.WriteFile(m.learnedUIHintsPath(tenantID, ownerActorID), encoded, true)
}
