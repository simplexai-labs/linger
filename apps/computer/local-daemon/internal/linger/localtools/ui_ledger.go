package localtools

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
)

const (
	maxLedgerMemoKeys       = 16
	maxLedgerMemoValueBytes = 160
	maxLedgerPlanSteps      = 8
	maxLedgerPlanStepBytes  = 80
	maxLedgerTotalBytes     = 600
)

var ledgerMemoKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,48}$`)

type uiPlanStep struct {
	Step   string `json:"step"`
	Status string `json:"status"`
}

// uiStateLedger tracks compact, non-sensitive active-session landmarks for the
// trailing <ui_state_ledger> block appended only to the tail of the latest
// ui_exec tool result (never to the system prompt prefix).
type uiStateLedger struct {
	mu         sync.Mutex
	memos      map[string]string
	planSteps  []uiPlanStep
	pageURL    string
	desktopPID int
	desktopWID int64
	desktopApp string
}

func (l *uiStateLedger) Reset() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.memos = nil
	l.planSteps = nil
	l.pageURL = ""
	l.desktopPID = 0
	l.desktopWID = 0
	l.desktopApp = ""
}

func normalizeLedgerPlanStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "completed", "done":
		return "completed"
	case "in_progress", "in-progress", "active":
		return "in_progress"
	default:
		return "pending"
	}
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func cleanLedgerSingleLine(raw string, maxBytes int) string {
	cleaned := redact.Text(strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(raw, "\r", " "), "\n", " ")))
	if len(cleaned) > maxBytes {
		cleaned = strings.TrimSpace(truncateUTF8Bytes(cleaned, maxBytes))
	}
	return cleaned
}

// SetPlan stores or clears the bounded in-script milestone plan from ui.plan(steps).
func (l *uiStateLedger) SetPlan(steps []uiPlanStep) error {
	if len(steps) > maxLedgerPlanSteps {
		return fmt.Errorf("ui.plan accepts at most %d steps", maxLedgerPlanSteps)
	}
	normalized := make([]uiPlanStep, 0, len(steps))
	for _, item := range steps {
		text := cleanLedgerSingleLine(item.Step, maxLedgerPlanStepBytes)
		if text == "" {
			continue
		}
		normalized = append(normalized, uiPlanStep{
			Step:   text,
			Status: normalizeLedgerPlanStatus(item.Status),
		})
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(normalized) == 0 {
		l.planSteps = nil
		return nil
	}
	l.planSteps = normalized
	return nil
}

// SetMemo stores or deletes a bounded scalar memo entry from ui.memo(key, val).
func (l *uiStateLedger) SetMemo(key string, rawVal any) error {
	if !ledgerMemoKeyPattern.MatchString(key) {
		return fmt.Errorf("ui.memo key must match %s", ledgerMemoKeyPattern.String())
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if rawVal == nil {
		delete(l.memos, key)
		return nil
	}
	var val string
	switch v := rawVal.(type) {
	case string:
		val = cleanLedgerSingleLine(v, maxLedgerMemoValueBytes)
	case float64:
		val = truncateUTF8Bytes(strconv.FormatFloat(v, 'f', -1, 64), maxLedgerMemoValueBytes)
	case bool:
		val = strconv.FormatBool(v)
	default:
		return fmt.Errorf("ui.memo value must be a scalar string, number, boolean, or null")
	}
	if l.memos == nil {
		l.memos = map[string]string{}
	}
	if _, exists := l.memos[key]; !exists && len(l.memos) >= maxLedgerMemoKeys {
		return fmt.Errorf("ui.memo limit reached (%d keys)", maxLedgerMemoKeys)
	}
	l.memos[key] = val
	return nil
}

// SanitizeLedgerPageURL strips credentials, query strings, and fragments so
// <ui_state_ledger> never persists sensitive query parameters or tokens.
func SanitizeLedgerPageURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" {
		return ""
	}
	scheme := strings.ToLower(parsed.Scheme)
	switch scheme {
	case "http", "https":
		if parsed.Host == "" {
			return ""
		}
		path := parsed.EscapedPath()
		if path == "" {
			path = "/"
		}
		if len(path) > 120 {
			path = truncateUTF8Bytes(path, 120)
		}
		return scheme + "://" + parsed.Host + path
	case "file":
		path := parsed.EscapedPath()
		if len(path) > 120 {
			path = truncateUTF8Bytes(path, 120)
		}
		return "file://" + path
	default:
		return ""
	}
}

func (l *uiStateLedger) RecordPageURL(raw string) {
	if safe := SanitizeLedgerPageURL(raw); safe != "" {
		l.mu.Lock()
		l.pageURL = safe
		l.mu.Unlock()
	}
}

func (l *uiStateLedger) RecordDesktopWindow(pid int, wid int64, app string) {
	if pid <= 0 && wid <= 0 {
		return
	}
	l.mu.Lock()
	if pid > 0 {
		l.desktopPID = pid
	}
	if wid > 0 {
		l.desktopWID = wid
	}
	if cleaned := cleanLedgerSingleLine(app, 80); cleaned != "" {
		l.desktopApp = cleaned
	}
	l.mu.Unlock()
}

// FormatBlock renders the compact trailing <ui_state_ledger> block only when
// explicit memos, plan steps, or a verified file receipt exist.
func (l *uiStateLedger) FormatBlock(lastFile *verifiedFileReceipt) string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.memos) == 0 && len(l.planSteps) == 0 && (lastFile == nil || !lastFile.Verified) {
		return ""
	}
	var lines []string
	lines = append(lines, "<ui_state_ledger>")
	if l.desktopPID > 0 {
		if l.desktopApp != "" {
			lines = append(lines, fmt.Sprintf("desktop: app=%s pid=%d window_id=%d", l.desktopApp, l.desktopPID, l.desktopWID))
		} else {
			lines = append(lines, fmt.Sprintf("desktop: pid=%d window_id=%d", l.desktopPID, l.desktopWID))
		}
	}
	if l.pageURL != "" {
		lines = append(lines, "page: "+l.pageURL)
	}
	if lastFile != nil && lastFile.Verified {
		lines = append(lines, fmt.Sprintf("file_receipt: path=%s verified=true size_bytes=%d", lastFile.Path, lastFile.SizeBytes))
	}
	if len(l.planSteps) > 0 {
		parts := make([]string, 0, len(l.planSteps))
		for idx, st := range l.planSteps {
			mark := "[ ]"
			switch st.Status {
			case "completed":
				mark = "[x]"
			case "in_progress":
				mark = "[>]"
			}
			parts = append(parts, fmt.Sprintf("%s %d.%s", mark, idx+1, st.Step))
		}
		lines = append(lines, "plan: "+strings.Join(parts, " | "))
	}
	if len(l.memos) > 0 {
		keys := make([]string, 0, len(l.memos))
		for k := range l.memos {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			lines = append(lines, fmt.Sprintf("memo.%s=%s", k, l.memos[k]))
		}
	}
	lines = append(lines, "</ui_state_ledger>")
	out := redact.Text(strings.Join(lines, "\n"))
	if len(out) > maxLedgerTotalBytes {
		const closing = "\n</ui_state_ledger>"
		out = truncateUTF8Bytes(out, maxLedgerTotalBytes-len(closing)) + closing
	}
	return out
}

func (u *uiExecution) handleMemoCall(method string, rawArgs json.RawMessage) (json.RawMessage, error) {
	if !u.features.Mask {
		return json.RawMessage(`{"ok":true}`), nil
	}
	switch method {
	case "set":
		var params struct {
			Key   string `json:"key"`
			Value any    `json:"value"`
		}
		if err := json.Unmarshal(rawArgs, &params); err != nil {
			return nil, fmt.Errorf("invalid ui.memo arguments: %w", err)
		}
		if err := u.ledger.SetMemo(params.Key, params.Value); err != nil {
			return nil, err
		}
		return json.RawMessage(`{"ok":true}`), nil
	case "plan":
		var params struct {
			Steps []json.RawMessage `json:"steps"`
		}
		if err := json.Unmarshal(rawArgs, &params); err != nil {
			return nil, fmt.Errorf("invalid ui.plan arguments: %w", err)
		}
		if len(params.Steps) > maxLedgerPlanSteps {
			return nil, fmt.Errorf("ui.plan accepts at most %d steps", maxLedgerPlanSteps)
		}
		parsed := make([]uiPlanStep, 0, len(params.Steps))
		for _, rawStep := range params.Steps {
			var strStep string
			if json.Unmarshal(rawStep, &strStep) == nil {
				parsed = append(parsed, uiPlanStep{Step: strStep, Status: "pending"})
				continue
			}
			var objStep struct {
				Step    string `json:"step"`
				Content string `json:"content"`
				Title   string `json:"title"`
				Status  string `json:"status"`
			}
			if err := json.Unmarshal(rawStep, &objStep); err != nil {
				return nil, fmt.Errorf("ui.plan step must be a string or {step, status} object")
			}
			text := objStep.Step
			if strings.TrimSpace(text) == "" {
				text = objStep.Content
			}
			if strings.TrimSpace(text) == "" {
				text = objStep.Title
			}
			parsed = append(parsed, uiPlanStep{Step: text, Status: objStep.Status})
		}
		if err := u.ledger.SetPlan(parsed); err != nil {
			return nil, err
		}
		return json.RawMessage(`{"ok":true}`), nil
	default:
		return json.RawMessage(`{"ok":true}`), nil
	}
}
