package localtools

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

const silentNoOpWarningText = "Interactive action completed without error, but observable UI state did not change. Check whether the target requires hover, double-click, scrolling away from a sticky header, dismissing an overlay, or targeting a specific child control or coordinate instead of repeating the same selector."

var (
	browserRefTokenPattern       = regexp.MustCompile(`\[ref=[A-Za-z0-9_-]+\]`)
	desktopSnapshotIDAttrPattern = regexp.MustCompile(`\bsnapshot_id=s[0-9a-f]+\b`)
	desktopItemIndexPattern      = regexp.MustCompile(`(?m)^(\s*(?:[-+~]\s+)?)\[\d+\](\*?)`)
	desktopHeaderDeltaPattern    = regexp.MustCompile(`(?m)^(?:since\s+s[0-9a-f]+:|(?:window_id=|-\s+)[^\n]*\bsince_status=diff\b)`)
	desktopHeaderNoChangePattern = regexp.MustCompile(`(?m)^(?:no change since\s+s[0-9a-f]+\b|(?:window_id=|-\s+)[^\n]*\bsince_status=no_change\b)`)
	desktopFullWindowTreePattern = regexp.MustCompile(`(?m)^(?:window_id=\d+\b|Window ")`)
	desktopDiffRowPattern        = regexp.MustCompile(`(?m)^\s*[+~-]\s+\[\d+(?:\.\.\d+)?\]`)
)

// uiNoOpTracker detects consecutive ui_exec turns whose confirmed interactive
// writes produce zero observable UI mutation across browser YAML snapshots or
// desktop window trees without relying on language-specific label matching.
type uiNoOpTracker struct {
	lastObsFingerprint string
	noChangeStreak     int

	// Per-turn transient state reset at the start of each ui_exec call.
	turnBaselineFp      string
	turnCurrentFp       string
	turnWriteCount      int
	turnPostWriteObs    bool
	turnSawMutation     bool
	turnExplicitNoDelta bool
}

func (t *uiNoOpTracker) ResetBaseline() {
	if t == nil {
		return
	}
	t.lastObsFingerprint = ""
	t.turnBaselineFp = ""
	t.turnCurrentFp = ""
	t.turnWriteCount = 0
	t.turnPostWriteObs = false
	t.turnSawMutation = false
	t.turnExplicitNoDelta = false
}

func (t *uiNoOpTracker) BeginTurn() {
	if t == nil {
		return
	}
	t.turnBaselineFp = t.lastObsFingerprint
	t.turnCurrentFp = ""
	t.turnWriteCount = 0
	t.turnPostWriteObs = false
	t.turnSawMutation = false
	t.turnExplicitNoDelta = false
}

func isInteractiveMutationCall(server, method string) bool {
	switch server {
	case "browser":
		switch method {
		case "browser_click",
			"browser_mouse_click_xy",
			"browser_type",
			"browser_fill_form",
			"browser_select_option",
			"browser_press_key",
			"browser_drag":
			return true
		}
	case "computer":
		switch method {
		case "click",
			"click_element",
			"double_click",
			"right_click",
			"type_text",
			"set_value",
			"press_key",
			"hotkey",
			"invoke_menu",
			"run_actions":
			return true
		}
	}
	return false
}

func isResettingNavigationCall(server, method string) bool {
	switch server {
	case "browser":
		return method == "browser_navigate" || method == "browser_navigate_back" || method == "browser_tabs"
	case "computer":
		return method == "launch_app" || method == "open_application" || method == "open_url"
	}
	return false
}

// RecordConfirmedDispatch updates the current turn's mutation and observation
// state after one confirmed driver RPC completes.
func (t *uiNoOpTracker) RecordConfirmedDispatch(server, method, joinedText, pageURL string) {
	_ = t.RecordConfirmedDispatchParts(server, method, []string{joinedText}, pageURL)
}

// RecordConfirmedDispatchParts inspects individual MCP text content parts in
// reverse order (so Linux JSON metadata in content[0] or macOS/Windows action
// receipts before post-action readbacks never mask the window tree in
// content[1]) and returns the matched observation text when present.
func (t *uiNoOpTracker) RecordConfirmedDispatchParts(server, method string, textParts []string, pageURL string) string {
	if t == nil {
		return ""
	}
	isMut := isInteractiveMutationCall(server, method)
	isNav := isResettingNavigationCall(server, method)
	sawSpawnedWindow := false
	for _, part := range textParts {
		if strings.Contains(part, "NEW_OWNED_WINDOW") || strings.Contains(part, "NEW_FLOATING_PANEL") {
			sawSpawnedWindow = true
			break
		}
	}
	fp, explicitNoChange, explicitDiff, hasObs, matchedObs := fingerprintUIObservationParts(textParts, pageURL)
	liveObs := ""
	if hasObs && !explicitNoChange && !explicitDiff {
		liveObs = matchedObs
	}

	if isNav {
		t.turnSawMutation = true
		t.turnExplicitNoDelta = false
		if hasObs && fp != "" {
			t.turnBaselineFp = fp
			t.turnCurrentFp = fp
		}
		return liveObs
	}

	if !isMut && t.turnWriteCount == 0 {
		if hasObs && fp != "" {
			t.turnBaselineFp = fp
			t.turnCurrentFp = fp
		}
		return liveObs
	}

	if isMut {
		t.turnWriteCount++
		t.turnPostWriteObs = false
		t.turnExplicitNoDelta = false
	}
	if sawSpawnedWindow {
		t.turnSawMutation = true
		t.turnExplicitNoDelta = false
	}

	if !hasObs {
		return ""
	}
	t.turnPostWriteObs = true
	if explicitNoChange {
		if !sawSpawnedWindow {
			t.turnExplicitNoDelta = true
		}
		if t.turnCurrentFp == "" {
			t.turnCurrentFp = t.turnBaselineFp
		}
		return ""
	}
	t.turnExplicitNoDelta = false
	if explicitDiff {
		t.turnSawMutation = true
		if fp != "" {
			t.turnCurrentFp = fp
		}
		return liveObs
	}
	if fp != "" {
		if t.turnBaselineFp != "" && fp != t.turnBaselineFp {
			t.turnSawMutation = true
		}
		t.turnCurrentFp = fp
	}
	return liveObs
}

// FinalizeTurn commits the turn's final observation baseline and returns the
// updated consecutive no-change streak when enabled and a silent no-op occurred.
func (t *uiNoOpTracker) FinalizeTurn(enabled bool, turnErr error, saveVerifiedInTurn bool) (streak int, silentNoOp bool) {
	if t == nil {
		return 0, false
	}
	if turnErr != nil {
		return t.noChangeStreak, false
	}
	if t.turnCurrentFp != "" {
		t.lastObsFingerprint = t.turnCurrentFp
	} else if t.turnBaselineFp != "" {
		t.lastObsFingerprint = t.turnBaselineFp
	}
	if !enabled {
		return 0, false
	}
	if saveVerifiedInTurn {
		t.noChangeStreak = 0
		return 0, false
	}
	if t.turnWriteCount == 0 {
		return t.noChangeStreak, false
	}
	if t.turnSawMutation {
		t.noChangeStreak = 0
		return 0, false
	}
	if t.turnPostWriteObs && (t.turnExplicitNoDelta || (t.turnBaselineFp != "" && t.turnCurrentFp != "" && t.turnCurrentFp == t.turnBaselineFp)) {
		t.noChangeStreak++
		return t.noChangeStreak, true
	}
	return t.noChangeStreak, false
}

func fingerprintUIObservationParts(parts []string, metaPageURL string) (fp string, explicitNoChange, explicitDiff, hasObs bool, matchedObs string) {
	for i := len(parts) - 1; i >= 0; i-- {
		part := strings.TrimSpace(parts[i])
		if part == "" {
			continue
		}
		fp, explicitNoChange, explicitDiff, hasObs = fingerprintUIObservation(part, metaPageURL)
		if hasObs {
			return fp, explicitNoChange, explicitDiff, true, part
		}
	}
	return "", false, false, false, ""
}

func fingerprintUIObservation(rawText, metaPageURL string) (fp string, explicitNoChange, explicitDiff, hasObs bool) {
	trimmed := strings.TrimSpace(strings.ReplaceAll(rawText, "\r\n", "\n"))
	if trimmed == "" {
		return "", false, false, false
	}
	headerSlice := trimmed
	if len(headerSlice) > 16384 {
		headerSlice = headerSlice[:16384]
	}
	if desktopHeaderNoChangePattern.MatchString(headerSlice) {
		return "", true, false, true
	}
	if desktopHeaderDeltaPattern.MatchString(headerSlice) {
		hasBodyDiff := desktopDiffRowPattern.MatchString(trimmed) || strings.Contains(headerSlice, "since_status=diff")
		if !hasBodyDiff {
			if loc := desktopHeaderDeltaPattern.FindStringIndex(headerSlice); loc != nil {
				after := trimmed[loc[1]:]
				if nl := strings.IndexByte(after, '\n'); nl >= 0 && strings.TrimSpace(after[nl+1:]) != "" {
					hasBodyDiff = true
				}
			}
		}
		if hasBodyDiff {
			sum := sha256.Sum256([]byte(trimmed))
			return "windiff:" + hex.EncodeToString(sum[:16]), false, true, true
		}
		return "", true, false, true
	}
	if loc := desktopFullWindowTreePattern.FindStringIndex(trimmed); loc != nil {
		treeBody := trimmed[loc[0]:]
		norm := desktopSnapshotIDAttrPattern.ReplaceAllString(treeBody, "snapshot_id=*")
		norm = desktopItemIndexPattern.ReplaceAllString(norm, "${1}[#]")
		sum := sha256.Sum256([]byte(norm))
		return "win:" + hex.EncodeToString(sum[:16]), false, false, true
	}
	if idx := strings.LastIndex(trimmed, "### Snapshot\n```yaml\n"); idx >= 0 {
		body := trimmed[idx+len("### Snapshot\n```yaml\n"):]
		if endFence := strings.Index(body, "\n```"); endFence >= 0 {
			body = body[:endFence]
		}
		pageURL := strings.TrimSpace(metaPageURL)
		if pageURL == "" {
			if urlIdx := strings.LastIndex(trimmed[:idx], "- Page URL:"); urlIdx >= 0 {
				line := trimmed[urlIdx+len("- Page URL:"):]
				if nl := strings.IndexByte(line, '\n'); nl >= 0 {
					line = line[:nl]
				}
				pageURL = strings.TrimSpace(line)
			}
		}
		normBody := browserRefTokenPattern.ReplaceAllString(strings.TrimSpace(body), "[ref=*]")
		sum := sha256.Sum256([]byte(pageURL + "\n" + normBody))
		return "page:" + hex.EncodeToString(sum[:16]), false, false, true
	}
	return "", false, false, false
}
