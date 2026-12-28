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

	// 1. Advice Capsule stays strictly <= 7200 bytes (< 2K tokens), strips runtime envelope prefixes while keeping the tail user goal, and scrubs secrets/passwords.
	hugeView := "### Snapshot\n```yaml\n- textbox \"Password\" [ref=e5]: MyPlaintextPass123!\n" +
		strings.Repeat("- listitem \"Product Row\" [ref=e12]\n", 400) + "```"
	wrappedPrompt := "<system-reminder>" + strings.Repeat("boilerplate ", 120) + "</system-reminder>\n\n" +
		"<recent_messages>" + strings.Repeat("old chat ", 120) + "</recent_messages>\n\n" +
		"Actual user task: export Q4 revenue PDF using Authorization: Bearer sk-secret-token-1234567890"
	capsule := buildUIAdviceCapsule(
		wrappedPrompt,
		[]string{"#1 ok actions=browser.navigate:confirmed page=https://shop.example.com"},
		"<ui_state_ledger>\npage: https://shop.example.com\nmemo.step=1\n</ui_state_ledger>",
		hugeView,
		"window_id=9 pid=42\n[3] AXSecureTextField \"Password\" value=\"DesktopVaultPass99!\"",
	)
	if len(capsule) > maxUIAdviceCapsuleBytes {
		t.Fatalf("Advice Capsule exceeded %d bytes: %d", maxUIAdviceCapsuleBytes, len(capsule))
	}
	if !strings.Contains(capsule, "Actual user task: export Q4 revenue PDF") || strings.Contains(capsule, "boilerplate") {
		t.Fatalf("Advice Capsule failed to strip envelope tags and retain user goal: %s", capsule)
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

	// 4. Passive trigger gating: never fires before first driver observation (!anyDriverAction), never on ask_user or COMPUTER_ACTION_UNKNOWN, and fires on noChangeStreak >= 2 or 2 consecutive deterministic driver errors.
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
	jsTypoErr := codedError("", "ReferenceError: foo is not defined")
	uPassive.advisor.ObserveTurnOutcome(jsTypoErr, "", "retry")
	uPassive.advisor.ObserveTurnOutcome(jsTypoErr, "", "retry")
	if uPassive.shouldTriggerPassiveAdvisor(jsTypoErr, "", "retry", false, 0) {
		t.Fatal("passive advisor must not fire before anyDriverAction is true")
	}
	uPassive.anyDriverAction = true
	uPassive.advisor.failStreak = 0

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

	// Single-slot ErrUIAdvisorKVUnsafe falls back deterministically to <ui_recovery_checklist> and preserves structured errCode even when impasse prose omits it.
	uPassive.noopTracker.noChangeStreak = 2
	block, mode := uPassive.runAdvisorEscalation(t.Context(), "target covered by sticky header", "COMPUTER_TARGET_OCCLUDED", "")
	if mode != "kv_safe_checklist" || !strings.HasPrefix(block, "<ui_recovery_checklist>") || !strings.Contains(block, "Dismiss or close the covering modal") {
		t.Fatalf("expected structured COMPUTER_TARGET_OCCLUDED kv_safe_checklist fallback, got mode=%q block=%q", mode, block)
	}

	// 5. Cross-turn live view retention & Manager.AdoptOperationSpec wiring:
	// Turn 1 records a desktop observation; Turn 2 clears u.lastResults (matching u.call) and adopts start-time Prompt/UIAdvisor via Manager.AdoptOperationSpec.
	mgr, err := New(Options{StateDirectory: t.TempDir()})
	if err != nil {
		t.Fatalf("New Manager: %v", err)
	}
	id := mcpproxy.OperationIdentity{OperationID: "op-adopt-live", ExecutionLeaseID: "lease-adopt"}
	var gotAdoptedCapsule string
	uCross := &uiExecution{
		features:  computerconfig.DefaultUIFeatures(),
		endpoints: map[string]mcpproxy.ToolEndpoint{"browser": {}, "computer": {}},
		operationSpec: provider.OperationSpec{
			Prompt: "",
		},
	}
	op := &operation{manager: mgr, identity: id, uiExec: uCross}
	mgr.mu.Lock()
	mgr.operations[op] = true
	mgr.mu.Unlock()

	// Turn 1 observes browser then computer; non-observation lastResults ("Typed.") and plain-string return overrides ("clicked")
	// must NOT shadow the retained Invoice.pdf window tree!
	uCross.advisor.RecordLatestObservation("browser", "### Snapshot\n```yaml\n- button \"Old Browser\" [ref=e1]\n```")
	uCross.advisor.RecordLatestObservation("computer", "window_id=88 pid=42 app=\"Preview\"\n[1] AXWindow \"Invoice.pdf\"")
	staleBrowserEnv, _ := json.Marshal(map[string]any{
		"content": []map[string]string{{"type": "text", "text": "### Snapshot\n```yaml\n- button \"Old Browser\" [ref=e1]\n```"}},
	})
	noChangeDesktopEnv, _ := json.Marshal(map[string]any{
		"content": []map[string]string{{"type": "text", "text": "no change since s1 (snapshot_id=s2)"}},
	})
	uCross.lastResults = map[string]json.RawMessage{
		"browser":  staleBrowserEnv,
		"computer": noChangeDesktopEnv,
	}

	mgr.AdoptOperationSpec(id, provider.OperationSpec{
		Prompt: "Export Invoice.pdf to /tmp/final-invoice.pdf",
		UIAdvisor: func(_ context.Context, _, input string) (string, error) {
			gotAdoptedCapsule = input
			return "1. Use app.saveSheet('/tmp/final-invoice.pdf')", nil
		},
	})
	advBlock, advMode := uCross.runAdvisorEscalation(t.Context(), "Save button occluded", "COMPUTER_TARGET_OCCLUDED", "window_id=88 pid=42 since_status=diff snapshot_id=s3\n+ [4] AXButton \"Cancel\"")
	if advMode != "advisor" || !strings.Contains(advBlock, "saveSheet") {
		t.Fatalf("expected adopted UIAdvisor guidance, got mode=%q block=%q", advMode, advBlock)
	}
	if !strings.Contains(gotAdoptedCapsule, "Export Invoice.pdf to /tmp/final-invoice.pdf") || !strings.Contains(gotAdoptedCapsule, "Invoice.pdf") || strings.Contains(gotAdoptedCapsule, "Old Browser") {
		t.Fatalf("adopted capsule missing desktop full tree or leaked stale browser snapshot:\n%s", gotAdoptedCapsule)
	}
}
