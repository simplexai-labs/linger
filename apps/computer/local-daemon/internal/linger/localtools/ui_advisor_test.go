package localtools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/computerconfig"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/mcpproxy"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
)

func TestUIAdvisorCapsuleBudgetRedactionGatingAndKVSafeChecklist(t *testing.T) {
	t.Parallel()

	// 1. Advice Capsule stays strictly <= 7200 bytes (< 2K tokens) and scrubs both bearer tokens and ARIA/AX password fields.
	hugeView := "### Snapshot\n```yaml\n- textbox \"Password\" [ref=e5]: MyPlaintextPass123!\n" +
		strings.Repeat("- listitem \"Product Row\" [ref=e12]\n", 400) + "```"
	capsule := buildUIAdviceCapsule(
		"Compare prices using Authorization: Bearer sk-secret-token-1234567890",
		[]string{"#1 ok actions=browser.navigate:confirmed page=https://shop.example.com"},
		"<ui_state_ledger>\npage: https://shop.example.com\nmemo.step=1\n</ui_state_ledger>",
		hugeView,
		"window_id=9 pid=42\n[3] AXSecureTextField \"Password\" value=\"DesktopVaultPass99!\"",
	)
	if len(capsule) > maxUIAdviceCapsuleBytes {
		t.Fatalf("Advice Capsule exceeded %d bytes: %d", maxUIAdviceCapsuleBytes, len(capsule))
	}
	if strings.Contains(capsule, "sk-secret-token-1234567890") ||
		strings.Contains(capsule, "MyPlaintextPass123!") ||
		strings.Contains(capsule, "DesktopVaultPass99!") {
		t.Fatalf("Advice Capsule leaked secret or UI password field: %s", capsule)
	}

	// 2. Observe-First Gate: calling ui.advise before any driver observation skips without burning quota.
	var advisorCalls int
	var lastCapsule string
	u := &uiExecution{
		features: computerconfig.DefaultUIFeatures(),
		endpoints: map[string]mcpproxy.ToolEndpoint{
			"browser":  {},
			"computer": {},
		},
		operationSpec: provider.OperationSpec{
			Prompt: "Export the report to /tmp/report.pdf",
			UIAdvisor: func(_ context.Context, _, input string) (string, error) {
				advisorCalls++
				lastCapsule = input
				return "1. Dismiss the banner [ref=e2]; 2. Use v.search('Report')", nil
			},
		},
	}

	rawPreObs, err := u.handleAdvisorCall(t.Context(), "ask", json.RawMessage(`{"question":"How to start?"}`))
	if err != nil {
		t.Fatalf("pre-observe handleAdvisorCall error: %v", err)
	}
	if !strings.Contains(string(rawPreObs), `"observe_first"`) || advisorCalls != 0 || u.advisor.callsUsed != 0 {
		t.Fatalf("pre-observe call must skip without consuming budget: resp=%s calls=%d used=%d", rawPreObs, advisorCalls, u.advisor.callsUsed)
	}

	// 3. After observation, explicit ui.advise succeeds, enforces cooldown, and caps at maxUIAdvisorCallsPerOp=2.
	u.anyDriverAction = true
	livePageEnv, _ := json.Marshal(map[string]any{
		"content": []map[string]string{{"type": "text", "text": "### Page\n- Page URL: https://app.example/reports\n### Snapshot\n```yaml\n- button \"Banner Close\" [ref=e2]\n```"}},
	})
	u.lastResults = map[string]json.RawMessage{"browser": livePageEnv}
	rawFirst, err := u.handleAdvisorCall(t.Context(), "ask", json.RawMessage(`{"question":"Banner blocks report table"}`))
	if err != nil {
		t.Fatalf("first handleAdvisorCall error: %v", err)
	}
	if !strings.Contains(string(rawFirst), `"mode":"advisor"`) || !strings.Contains(string(rawFirst), "Dismiss the banner") || advisorCalls != 1 {
		t.Fatalf("unexpected first advisor response: %s (calls=%d)", rawFirst, advisorCalls)
	}
	if !strings.Contains(lastCapsule, "Banner Close") {
		t.Fatalf("advisor capsule omitted live view: %s", lastCapsule)
	}

	// Immediate back-to-back call hits cooldown without invoking the model again.
	rawCooldown, _ := u.handleAdvisorCall(t.Context(), "ask", json.RawMessage(`{"question":"Again"}`))
	if !strings.Contains(string(rawCooldown), `"cooldown"`) || advisorCalls != 1 {
		t.Fatalf("expected cooldown gate, got %s (calls=%d)", rawCooldown, advisorCalls)
	}

	// Advance 2 subsequent action turns -> second call allowed, third call hits budget_exhausted.
	for range 2 {
		u.advisor.BeginTurn()
		u.advisor.RecordTurnReceipt([]uiDispatchReceipt{{Server: "browser", Method: "browser_click", Status: "confirmed"}}, "", 0, &u.ledger)
	}
	u.advisor.BeginTurn()
	rawSecond, _ := u.handleAdvisorCall(t.Context(), "ask", json.RawMessage(`{"question":"Second"}`))
	if !strings.Contains(string(rawSecond), `"ok":true`) || advisorCalls != 2 {
		t.Fatalf("expected second advisor call after cooldown, got %s (calls=%d)", rawSecond, advisorCalls)
	}
	for range 2 {
		u.advisor.BeginTurn()
		u.advisor.RecordTurnReceipt([]uiDispatchReceipt{{Server: "browser", Method: "browser_click", Status: "confirmed"}}, "", 0, &u.ledger)
	}
	u.advisor.BeginTurn()
	rawThird, _ := u.handleAdvisorCall(t.Context(), "ask", json.RawMessage(`{"question":"Third"}`))
	if !strings.Contains(string(rawThird), `"budget_exhausted"`) || advisorCalls != 2 {
		t.Fatalf("expected budget_exhausted on third call, got %s (calls=%d)", rawThird, advisorCalls)
	}

	// 4. Passive trigger gating: fires on noChangeStreak >= 2 and on 2 consecutive deterministic driver errors (e.g. COMPUTER_TARGET_OCCLUDED), never on ask_user or COMPUTER_ACTION_UNKNOWN.
	uPassive := &uiExecution{
		features:  computerconfig.DefaultUIFeatures(),
		endpoints: map[string]mcpproxy.ToolEndpoint{"computer": {}},
		operationSpec: provider.OperationSpec{
			Prompt: "Adjust slider and save",
			UIAdvisor: func(_ context.Context, _, _ string) (string, error) {
				return "", provider.ErrUIAdvisorKVUnsafe
			},
		},
	}
	if uPassive.shouldTriggerPassiveAdvisor(nil, "COMPUTER_WINDOW_OCCLUDED", "ask_user", false, 2) {
		t.Fatal("passive advisor must never trigger on ask_user escalation")
	}
	if uPassive.shouldTriggerPassiveAdvisor(nil, "COMPUTER_ACTION_UNKNOWN", "stop", false, 2) {
		t.Fatal("passive advisor must never trigger on COMPUTER_ACTION_UNKNOWN")
	}
	if !uPassive.shouldTriggerPassiveAdvisor(nil, "", "", true, 2) {
		t.Fatal("passive advisor should trigger on silent no-op streak >= 2")
	}
	occludedErr := codedError("COMPUTER_TARGET_OCCLUDED", "target covered by banner")
	uPassive.advisor.ObserveTurnOutcome(occludedErr, "COMPUTER_TARGET_OCCLUDED", "retry")
	if uPassive.shouldTriggerPassiveAdvisor(occludedErr, "COMPUTER_TARGET_OCCLUDED", "retry", false, 0) {
		t.Fatal("passive advisor should wait until 2nd consecutive deterministic driver failure")
	}
	uPassive.advisor.ObserveTurnOutcome(occludedErr, "COMPUTER_TARGET_OCCLUDED", "retry")
	if !uPassive.shouldTriggerPassiveAdvisor(occludedErr, "COMPUTER_TARGET_OCCLUDED", "retry", false, 0) {
		t.Fatal("passive advisor should trigger on 2nd consecutive deterministic COMPUTER_TARGET_OCCLUDED failure")
	}

	// Single-slot ErrUIAdvisorKVUnsafe falls back deterministically to <ui_recovery_checklist>.
	uPassive.noopTracker.noChangeStreak = 2
	block, mode := uPassive.runAdvisorEscalation(t.Context(), "Two consecutive no-op clicks", "")
	if mode != "kv_safe_checklist" || !strings.HasPrefix(block, "<ui_recovery_checklist>") {
		t.Fatalf("expected kv_safe_checklist fallback, got mode=%q block=%q", mode, block)
	}
}
