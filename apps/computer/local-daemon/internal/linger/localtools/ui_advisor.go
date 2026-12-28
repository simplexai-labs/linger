package localtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
)

const (
	maxUIAdvisorCallsPerOp     = 2
	minUIAdvisorTurnCooldown   = 2
	maxUIAdviceCapsuleBytes    = 7200
	maxUIAdviceGoalBytes       = 1000
	maxUIAdviceHistoryBytes    = 1200
	maxUIAdviceLedgerBytes     = 600
	maxUIAdviceLiveViewBytes   = 3800
	maxUIAdviceStuckBytes      = 600
	maxUIAdviceHistoryReceipts = 10
	maxUIAdvisorOutputBytes    = 1200
)

const uiAdvisorSystemInstructions = "You are a concise tactical UI automation advisor for Linger ui_exec. " +
	"Given the task goal, verified action trajectory, state ledger, and current live UI view, reply in <= 160 words with: " +
	"(1) a one-line diagnosis, and (2) 2-4 concrete next ui_exec steps using ui.page/ui.humanPage/ui.app/ui.window, " +
	"v.click/setValue/paste/search, app.saveSheet, or v.expect. Never invent unseen refs or suggest bypassing CAPTCHAs or OS permissions."

// uiAdvisorState tracks bounded out-of-band Advisor usage and compact
// verified action receipts across ui_exec turns within one Operation.
type uiAdvisorState struct {
	callsUsed          int
	actionTurnSeq      int
	lastCallTurnSeq    int
	failStreak         int
	history            []string
	latestLiveView     string
	latestLiveSurface  string
	askedInCurrentTurn bool
	inTurnGuidance     string
}

func (s *uiAdvisorState) ResetObservation() {
	if s == nil {
		return
	}
	s.latestLiveView = ""
	s.latestLiveSurface = ""
}

func (s *uiAdvisorState) RecordLatestObservation(surface, obsText string) {
	if s == nil {
		return
	}
	trimmed := strings.TrimSpace(obsText)
	if trimmed == "" {
		return
	}
	if len(trimmed) > 16384 {
		trimmed = truncateUTF8Bytes(trimmed, 16384)
	}
	s.latestLiveSurface = surface
	s.latestLiveView = trimmed
}

func (s *uiAdvisorState) BeginTurn() {
	if s == nil {
		return
	}
	s.askedInCurrentTurn = false
	s.inTurnGuidance = ""
}

func (s *uiAdvisorState) CanInvoke(nextTurnSeq int) (bool, string) {
	if s == nil {
		return false, "unavailable"
	}
	if s.callsUsed >= maxUIAdvisorCallsPerOp {
		return false, "budget_exhausted"
	}
	if s.callsUsed > 0 && nextTurnSeq-s.lastCallTurnSeq < minUIAdvisorTurnCooldown {
		return false, "cooldown"
	}
	return true, ""
}

func isNonAdvisorHardStopCode(errCode string) bool {
	switch errCode {
	case "COMPUTER_ACTION_UNKNOWN", "COMPUTER_INPUT_PARTIAL", "COMPUTER_POLICY_DENIED",
		"COMPUTER_BOT_WALL", "COMPUTER_WINDOW_OCCLUDED", "UI_NO_ACTION", "UI_LOOP_GUARD":
		return true
	default:
		return false
	}
}

func isGenuineTransientUIAdvisorError(turnErr error, errCode string) bool {
	if turnErr == nil {
		return false
	}
	if errors.Is(turnErr, context.DeadlineExceeded) || errors.Is(turnErr, context.Canceled) || errors.Is(turnErr, errNotSent) {
		return true
	}
	switch errCode {
	case "COMPUTER_BUSY", "BROWSER_BUSY", "COMPUTER_FOREGROUND_LEASE_HELD":
		return true
	default:
		return false
	}
}

func (s *uiAdvisorState) ObserveTurnOutcome(turnErr error, errCode, escalation string) {
	if s == nil {
		return
	}
	if turnErr == nil {
		s.failStreak = 0
		return
	}
	if escalation == "ask_user" || isNonAdvisorHardStopCode(errCode) || isGenuineTransientUIAdvisorError(turnErr, errCode) {
		return
	}
	s.failStreak++
}

func (s *uiAdvisorState) RecordTurnReceipt(receipts []uiDispatchReceipt, errCode string, noChangeStreak int, ledger *uiStateLedger) {
	if s == nil || len(receipts) == 0 {
		return
	}
	s.actionTurnSeq++
	if s.askedInCurrentTurn && s.lastCallTurnSeq < s.actionTurnSeq {
		s.lastCallTurnSeq = s.actionTurnSeq
	}
	tokens := make([]string, 0, min(len(receipts), 5))
	for _, r := range receipts {
		if len(tokens) >= 5 {
			break
		}
		tokens = append(tokens, r.Server+"."+r.Method+":"+r.Status)
	}
	status := "ok"
	if errCode != "" {
		status = "error(" + errCode + ")"
	}
	extra := ""
	if noChangeStreak > 0 {
		extra = fmt.Sprintf(" no_change_streak=%d", noChangeStreak)
	}
	target := ""
	if ledger != nil {
		ledger.mu.Lock()
		if ledger.pageURL != "" {
			target = " page=" + ledger.pageURL
		} else if ledger.desktopApp != "" || ledger.desktopWID > 0 {
			target = fmt.Sprintf(" win=%s(%d:%d)", ledger.desktopApp, ledger.desktopPID, ledger.desktopWID)
		}
		ledger.mu.Unlock()
	}
	line := fmt.Sprintf("#%d %s%s actions=%s%s", s.actionTurnSeq, status, extra, strings.Join(tokens, ","), target)
	if len(line) > 160 {
		line = truncateUTF8Bytes(line, 160)
	}
	s.history = append(s.history, line)
	if len(s.history) > maxUIAdviceHistoryReceipts {
		s.history = append([]string(nil), s.history[len(s.history)-maxUIAdviceHistoryReceipts:]...)
	}
}

func capCleanUTF8(raw string, maxBytes int) string {
	cleaned := redact.Text(strings.TrimSpace(raw))
	if len(cleaned) <= maxBytes {
		return cleaned
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(cleaned[end]) {
		end--
	}
	return strings.TrimSpace(cleaned[:end]) + "..."
}

func capRedactedUISnapshotUTF8(raw string, maxBytes int) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	return capCleanUTF8(redactSensitiveSnapshotText(raw), maxBytes)
}

func isRecognizedLiveUIObservation(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	_, explicitNoChange, explicitDiff, hasObs := fingerprintUIObservation(trimmed, "")
	return hasObs && !explicitNoChange && !explicitDiff
}

func extractLatestLiveViewFromLastResults(lastResults map[string]json.RawMessage, preferredSurface string) string {
	order := []string{"browser", "computer"}
	if preferredSurface == "browser" || preferredSurface == "computer" {
		order = []string{preferredSurface}
	}
	for _, ns := range order {
		raw, ok := lastResults[ns]
		if !ok || len(raw) == 0 {
			continue
		}
		var env struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if json.Unmarshal(raw, &env) != nil {
			continue
		}
		var parts []string
		for _, c := range env.Content {
			if (c.Type == "" || c.Type == "text") && strings.TrimSpace(c.Text) != "" {
				parts = append(parts, strings.TrimSpace(c.Text))
			}
		}
		if _, explicitNoChange, explicitDiff, hasObs, matched := fingerprintUIObservationParts(parts, ""); hasObs && !explicitNoChange && !explicitDiff && matched != "" {
			return matched
		}
	}
	return ""
}

var runtimePromptEnvelopeTagPattern = regexp.MustCompile(`(?s)<system-reminder\b[^>]*>.*?</system-reminder>|<recent_messages\b[^>]*>.*?</recent_messages>|<profile_update\b[^>]*>.*?</profile_update>`)

func extractUIAdviceGoal(rawPrompt string) string {
	stripped := strings.TrimSpace(runtimePromptEnvelopeTagPattern.ReplaceAllString(rawPrompt, " "))
	if stripped == "" {
		stripped = strings.TrimSpace(rawPrompt)
	}
	if stripped == "" {
		return ""
	}
	cleaned := redact.Text(redactSensitiveSnapshotText(stripped))
	if len(cleaned) <= maxUIAdviceGoalBytes {
		return cleaned
	}
	start := len(cleaned) - maxUIAdviceGoalBytes
	for start < len(cleaned) && !utf8.RuneStart(cleaned[start]) {
		start++
	}
	return "..." + strings.TrimSpace(cleaned[start:])
}

// buildUIAdviceCapsule deterministically packs a <= 7200-byte (< 2K-token)
// briefing from trusted runtime state without delegating summarization to the
// small executor model.
func buildUIAdviceCapsule(goal string, history []string, ledgerBlock, liveView, impasse string) string {
	var sections []string
	if g := extractUIAdviceGoal(goal); g != "" {
		sections = append(sections, "## Task Goal\n"+g)
	}
	if len(history) > 0 {
		histJoined := strings.Join(history, "\n")
		sections = append(sections, "## Verified UI Trajectory\n"+capCleanUTF8(histJoined, maxUIAdviceHistoryBytes))
	}
	if lb := capRedactedUISnapshotUTF8(ledgerBlock, maxUIAdviceLedgerBytes); lb != "" {
		sections = append(sections, "## State Ledger\n"+lb)
	}
	if lv := capRedactedUISnapshotUTF8(liveView, maxUIAdviceLiveViewBytes); lv != "" {
		sections = append(sections, "## Current Live UI View\n"+lv)
	}
	if imp := capRedactedUISnapshotUTF8(impasse, maxUIAdviceStuckBytes); imp != "" {
		sections = append(sections, "## Current Impasse\n"+imp)
	}
	out := strings.Join(sections, "\n\n")
	if len(out) > maxUIAdviceCapsuleBytes {
		out = capCleanUTF8(out, maxUIAdviceCapsuleBytes)
	}
	return out
}

func buildDeterministicRecoveryChecklist(errCode string, noChangeStreak int, hasBrowser, hasComputer bool) string {
	var items []string
	switch errCode {
	case "COMPUTER_EXPECTATION_FAILED":
		items = append(items,
			"Inspect the expectation diff and visible alerts before acting; never replay a write blindly.",
			"Confirm whether the edit needed Enter/Tab commit or an explicit Save/Apply click.",
		)
	case "COMPUTER_TARGET_OCCLUDED":
		items = append(items,
			"Dismiss or close the covering modal, cookie banner, or sticky overlay reported in occluder first.",
			"Scroll the target toward the viewport center before clicking.",
		)
	case "COMPUTER_KEYS_REFUSED":
		items = append(items,
			"Direct key events were refused on this surface; use setValue(target, text) or paste(text) instead.",
		)
	default:
		if noChangeStreak >= 2 {
			items = append(items,
				"Two consecutive interactive actions produced 0 UI change; stop repeating the same selector.",
				"Check whether a child button/link, hover/doubleClick, scroll-into-view, or logical coordinate click is required.",
			)
		} else {
			items = append(items,
				"Re-observe the live view to refresh stale refs or indices before retrying.",
			)
		}
	}
	if hasComputer {
		items = append(items, "Check ui.computer.list_windows({}) or NEW_FLOATING_PANEL if a dialog opened in a separate window, and use app.saveSheet(path) for Save sheets.")
	}
	if hasBrowser {
		items = append(items, "If an element is off-viewport or inside a canvas, call await v.full() or v.capture({som: true}).")
	}
	return "<ui_recovery_checklist>\n- " + strings.Join(items, "\n- ") + "\n</ui_recovery_checklist>"
}

func (u *uiExecution) runAdvisorEscalation(ctx context.Context, impasse, errCode, liveViewOverride string) (block string, mode string) {
	liveView := ""
	if isRecognizedLiveUIObservation(liveViewOverride) {
		liveView = strings.TrimSpace(liveViewOverride)
	}
	if liveView == "" {
		liveView = u.advisor.latestLiveView
	}
	if liveView == "" {
		liveView = extractLatestLiveViewFromLastResults(u.lastResults, u.advisor.latestLiveSurface)
	}
	ledgerBlock := ""
	if u.features.Mask {
		ledgerBlock = u.ledger.FormatBlock(u.saveReceipts.LastVerified())
	}
	spec := u.currentOperationSpec()
	capsule := buildUIAdviceCapsule(spec.Prompt, u.advisor.history, ledgerBlock, liveView, impasse)

	_, hasBrowser := u.endpoints["browser"]
	_, hasComputer := u.endpoints["computer"]
	effectiveCode := strings.TrimSpace(errCode)
	if effectiveCode == "" {
		effectiveCode = extractUIErrorCode(impasse)
	}

	if spec.UIAdvisor != nil {
		callCtx := ctx
		if deadline, ok := ctx.Deadline(); ok {
			rem := time.Until(deadline) - uiDispatchReserve
			if rem < 2*time.Second {
				return buildDeterministicRecoveryChecklist(effectiveCode, u.noopTracker.noChangeStreak, hasBrowser, hasComputer), "checklist"
			}
			var cancel context.CancelFunc
			callCtx, cancel = context.WithTimeout(ctx, min(rem, 20*time.Second))
			defer cancel()
		}
		advice, err := spec.UIAdvisor(callCtx, uiAdvisorSystemInstructions, capsule)
		if err == nil && strings.TrimSpace(advice) != "" {
			cleanAdvice := capCleanUTF8(advice, maxUIAdvisorOutputBytes)
			return "<ui_advisor_guidance>\n" + cleanAdvice + "\n</ui_advisor_guidance>", "advisor"
		}
		if errors.Is(err, provider.ErrUIAdvisorKVUnsafe) {
			return buildDeterministicRecoveryChecklist(effectiveCode, u.noopTracker.noChangeStreak, hasBrowser, hasComputer), "kv_safe_checklist"
		}
	}
	return buildDeterministicRecoveryChecklist(effectiveCode, u.noopTracker.noChangeStreak, hasBrowser, hasComputer), "checklist"
}

func (u *uiExecution) handleAdvisorCall(ctx context.Context, method string, rawArgs json.RawMessage) (json.RawMessage, error) {
	if !u.features.UIAdvisor || method != "ask" {
		return json.RawMessage(`{"ok":false,"skipped":"disabled"}`), nil
	}
	if !u.anyDriverAction && len(u.receipts) == 0 {
		return json.RawMessage(`{"ok":false,"skipped":"observe_first","note":"Observe the live page or window first (ui.page or app.observe) before calling ui.advise."}`), nil
	}
	if u.advisor.askedInCurrentTurn {
		return json.RawMessage(`{"ok":false,"skipped":"cooldown"}`), nil
	}
	effectiveSeq := u.advisor.actionTurnSeq
	if len(u.receipts) > 0 {
		effectiveSeq++
	}
	if ok, reason := u.advisor.CanInvoke(effectiveSeq); !ok {
		resp, _ := json.Marshal(map[string]any{"ok": false, "skipped": reason})
		return resp, nil
	}
	var params struct {
		Question string `json:"question"`
	}
	_ = json.Unmarshal(rawArgs, &params)
	question := strings.TrimSpace(params.Question)
	if question == "" {
		question = "Decompose the best next 2-4 concrete ui_exec steps from the current live view."
	}
	block, mode := u.runAdvisorEscalation(ctx, question, "", "")
	u.advisor.callsUsed++
	u.advisor.lastCallTurnSeq = effectiveSeq
	u.advisor.askedInCurrentTurn = true
	u.advisor.inTurnGuidance = block
	resp, _ := json.Marshal(map[string]any{
		"ok":       true,
		"mode":     mode,
		"guidance": block,
	})
	return resp, nil
}

func (u *uiExecution) shouldTriggerPassiveAdvisor(turnErr error, errCode, escalation string, silentNoOp bool, noChangeStreak int) bool {
	if !u.features.UIAdvisor || !u.anyDriverAction || u.advisor.askedInCurrentTurn {
		return false
	}
	if ok, _ := u.advisor.CanInvoke(u.advisor.actionTurnSeq); !ok {
		return false
	}
	if escalation == "ask_user" || isNonAdvisorHardStopCode(errCode) || isGenuineTransientUIAdvisorError(turnErr, errCode) {
		return false
	}
	if silentNoOp && noChangeStreak >= 2 {
		return true
	}
	if turnErr != nil {
		if u.advisor.failStreak == 2 {
			return true
		}
		if errCode == "COMPUTER_EXPECTATION_FAILED" && u.advisor.failStreak >= 1 && u.advisor.actionTurnSeq >= 2 {
			return true
		}
	}
	return false
}
