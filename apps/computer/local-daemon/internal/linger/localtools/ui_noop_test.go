package localtools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/computerconfig"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/linger/mcpproxy"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/uiruntime"
)

func TestUINoOpTrackerDetectsBrowserAndDesktopSilentNoOp(t *testing.T) {
	t.Parallel()

	pageSnapV1RefA := "### Page\n- Page URL: https://app.example/items\n### Snapshot\n```yaml\n- button \"Filter\" [ref=e4]\n- textbox \"Query\" [ref=e5]\n```"
	pageSnapV1RefB := "### Page\n- Page URL: https://app.example/items\n### Snapshot\n```yaml\n- button \"Filter\" [ref=e19]\n- textbox \"Query\" [ref=e20]\n```"
	pageSnapV2 := "### Page\n- Page URL: https://app.example/items\n### Snapshot\n```yaml\n- button \"Filter\" [ref=e19] [expanded]\n- listbox \"Options\" [ref=e21]\n```"

	var tr uiNoOpTracker

	// Turn 1: pure navigation + read -> streak stays 0.
	tr.BeginTurn()
	tr.RecordConfirmedDispatch("browser", "browser_navigate", pageSnapV1RefA, "https://app.example/items")
	if streak, noop := tr.FinalizeTurn(true, nil, false); noop || streak != 0 {
		t.Fatalf("pure navigate turn reported silent no-op: streak=%d noop=%v", streak, noop)
	}

	// Turn 2: browser_click returns identical DOM (even with renumbered refs) -> streak=1.
	tr.BeginTurn()
	tr.RecordConfirmedDispatch("browser", "browser_click", pageSnapV1RefB, "https://app.example/items")
	if streak, noop := tr.FinalizeTurn(true, nil, false); !noop || streak != 1 {
		t.Fatalf("unchanged browser click should increment streak to 1, got streak=%d noop=%v", streak, noop)
	}

	// Turn 3: skipped post-write observation ({observe: false}) does NOT false-positive.
	tr.BeginTurn()
	tr.RecordConfirmedDispatch("browser", "browser_type", "Typed text without snapshot.", "https://app.example/items")
	if streak, noop := tr.FinalizeTurn(true, nil, false); noop || streak != 1 {
		t.Fatalf("observe:false turn must not increment no-op streak: streak=%d noop=%v", streak, noop)
	}

	// Turn 4: click opens dropdown -> streak resets to 0.
	tr.BeginTurn()
	tr.RecordConfirmedDispatch("browser", "browser_click", pageSnapV2, "https://app.example/items")
	if streak, noop := tr.FinalizeTurn(true, nil, false); noop || streak != 0 {
		t.Fatalf("mutating click must reset streak to 0, got streak=%d noop=%v", streak, noop)
	}

	// Desktop explicit no_change delta after click -> streak=1, then verified save clears it.
	winFull := "window_id=700 pid=42 app=\"Preview\" snapshot_id=s100\n[1] AXWindow \"Doc\"\n  [2] AXButton \"Adjust\""
	tr.ResetBaseline()
	tr.BeginTurn()
	tr.RecordConfirmedDispatch("computer", "get_window_state", winFull, "")
	tr.RecordConfirmedDispatch("computer", "click", "no change since s100 (snapshot_id=s101)", "")
	if streak, noop := tr.FinalizeTurn(true, nil, false); !noop || streak != 1 {
		t.Fatalf("desktop explicit no_change after click must report silent no-op: streak=%d noop=%v", streak, noop)
	}

	tr.BeginTurn()
	tr.RecordConfirmedDispatch("computer", "click", "no change since s101 (snapshot_id=s102)", "")
	if streak, noop := tr.FinalizeTurn(true, nil, true); noop || streak != 0 {
		t.Fatalf("verified file receipt must clear silent no-op streak: streak=%d noop=%v", streak, noop)
	}

	// Rollback (enabled=false) never reports silent no-op.
	tr.BeginTurn()
	tr.RecordConfirmedDispatch("computer", "click", "no change since s102 (snapshot_id=s103)", "")
	if streak, noop := tr.FinalizeTurn(false, nil, false); noop || streak != 0 {
		t.Fatalf("disabled NoOpHeal reported streak=%d noop=%v", streak, noop)
	}

	// Unnumbered desktop diff summaries (since_status=diff / unnumbered + rows) count as real mutations.
	tr.ResetBaseline()
	tr.BeginTurn()
	tr.RecordConfirmedDispatch("computer", "click", "window_id=700 pid=42 since_status=no_change snapshot_id=s200", "")
	if streak, noop := tr.FinalizeTurn(true, nil, false); !noop || streak != 1 {
		t.Fatalf("expected initial desktop no_change streak=1, got streak=%d noop=%v", streak, noop)
	}
	tr.BeginTurn()
	tr.RecordConfirmedDispatch("computer", "click", "window_id=700 pid=42 since_status=diff snapshot_id=s201\n+ AXStaticText \"Saved\"", "")
	if streak, noop := tr.FinalizeTurn(true, nil, false); noop || streak != 0 {
		t.Fatalf("unnumbered desktop since_status=diff must clear silent no-op streak: streak=%d noop=%v", streak, noop)
	}

	// Multi-part Linux desktop responses (including first-seen [1]* markers) and macOS/Windows NEW_FLOATING_PANEL spawns.
	tr.ResetBaseline()
	tr.BeginTurn()
	tr.RecordConfirmedDispatchParts("computer", "get_window_state", []string{
		`{"window":"Editor","window_id":12345,"pid":678}`,
		"Window \"Editor\"\n[1]* push button \"Apply\"",
	}, "")
	tr.RecordConfirmedDispatchParts("computer", "click_element", []string{
		`{"window":"Editor","window_id":12345,"pid":678,"clicked":1}`,
		"Window \"Editor\"\n[1] push button \"Apply\"",
	}, "")
	if streak, noop := tr.FinalizeTurn(true, nil, false); !noop || streak != 1 {
		t.Fatalf("multi-part Linux unchanged window tree (with first-seen *) must increment no-op streak to 1, got streak=%d noop=%v", streak, noop)
	}
	tr.BeginTurn()
	tr.RecordConfirmedDispatchParts("computer", "click_element", []string{
		`{"window":"Editor","window_id":12345,"pid":678,"clicked":1}`,
		"Window \"Editor\"\n[1] push button \"Applied\"",
	}, "")
	if streak, noop := tr.FinalizeTurn(true, nil, false); noop || streak != 0 {
		t.Fatalf("multi-part Linux mutated window tree must reset streak to 0, got streak=%d noop=%v", streak, noop)
	}

	tr.ResetBaseline()
	tr.BeginTurn()
	tr.RecordConfirmedDispatchParts("computer", "get_window_state", []string{
		"window_id=700 pid=42 app=\"Preview\" snapshot_id=s300\n[1] AXWindow \"Doc\"\n  [2] AXButton \"Adjust Color\"",
	}, "")
	if gotObs := tr.RecordConfirmedDispatchParts("computer", "click", []string{
		"no change since s300 (snapshot_id=s301)",
		"NEW_FLOATING_PANEL: window_id=701 title=\"Adjust Color\"",
	}, ""); gotObs != "" {
		t.Fatalf("no_change header must not return non-empty live observation text, got %q", gotObs)
	}
	if streak, noop := tr.FinalizeTurn(true, nil, false); noop || streak != 0 {
		t.Fatalf("spawning NEW_FLOATING_PANEL must count as UI mutation instead of silent no-op: streak=%d noop=%v", streak, noop)
	}
	if gotDiffObs := tr.RecordConfirmedDispatchParts("computer", "click", []string{
		"window_id=700 pid=42 since_status=diff snapshot_id=s302\n+ [3] AXButton \"Confirm\"",
	}, ""); gotDiffObs != "" {
		t.Fatalf("since_status=diff partial delta must not overwrite cached full live observation, got %q", gotDiffObs)
	}

	tr.ResetBaseline()
	tr.BeginTurn()
	tr.RecordConfirmedDispatchParts("computer", "get_window_state", []string{
		"window_id=700 pid=42 app=\"Preview\" snapshot_id=s300\n[1] AXWindow \"Doc\"\n  [2] AXButton \"OK\"",
	}, "")
	tr.RecordConfirmedDispatchParts("computer", "click", []string{
		"Clicked AXButton \"OK\".",
		"window_id=700 pid=42 app=\"Preview\" snapshot_id=s301\n[1] AXWindow \"Doc\"\n  [2] AXButton \"OK\"",
	}, "")
	if streak, noop := tr.FinalizeTurn(true, nil, false); !noop || streak != 1 {
		t.Fatalf("multi-part macOS/Windows post-action full readback must increment no-op streak to 1, got streak=%d noop=%v", streak, noop)
	}
}

func TestUINoOpTrackerNotDisabledByPriorVerifiedSaveReceipt(t *testing.T) {
	t.Parallel()

	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	quickJSDir, err := filepath.Abs("../../../../node_modules/quickjs-wasi")
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(quickJSDir); statErr != nil {
		t.Skip("quickjs-wasi node_modules unavailable")
	}

	identity := mcpproxy.OperationIdentity{
		OperationID:      "op-save-noop",
		ExecutionLeaseID: "lease-1",
	}
	set, err := mcpproxy.Open(t.Context(), json.RawMessage(`[]`), identity)
	if err != nil {
		t.Fatalf("mcpproxy.Open: %v", err)
	}
	defer set.Close()
	if err := set.PrivatizeComputerTools(identity, false); err != nil {
		t.Fatalf("PrivatizeComputerTools: %v", err)
	}
	clearRev, err := set.RegisterToolReviewer(nil)
	if err != nil {
		t.Fatalf("RegisterToolReviewer: %v", err)
	}
	defer clearRev()

	dir := t.TempDir()
	mgr, err := New(Options{StateDirectory: dir})
	if err != nil {
		t.Fatalf("New Manager: %v", err)
	}
	u := &uiExecution{
		set:          set,
		slot:         make(chan struct{}, 1),
		endpoints:    map[string]mcpproxy.ToolEndpoint{"computer": {}},
		catalogs:     map[string][]tool{},
		blocked:      map[string]bool{},
		images:       map[string]retainedImage{},
		manager:      mgr,
		tenantID:     "tenant-save",
		ownerActorID: "owner-save",
		features:     computerconfig.DefaultUIFeatures(),
		goos:         "darwin",
	}
	engine, err := uiruntime.New(t.Context(), uiruntime.Options{
		NodePath:         nodePath,
		QuickJSDirectory: quickJSDir,
		Platform:         "darwin",
		Features:         uiFeatureFlagMap(u.features),
		Dispatch: func(_ context.Context, call uiruntime.Call) (json.RawMessage, error) {
			switch call.Namespace + "." + call.Method {
			case "computer.get_window_state":
				obs := "window_id=700 pid=42 app=\"Preview\" snapshot_id=s100\n[1] AXWindow \"Doc\"\n  [2] AXButton \"Adjust\" token=t2"
				u.receipts = append(u.receipts, uiDispatchReceipt{Server: "computer", Method: "get_window_state", Status: "confirmed"})
				u.noopTracker.RecordConfirmedDispatch("computer", "get_window_state", obs, "")
				return json.Marshal(map[string]any{
					"content": []map[string]string{{"type": "text", "text": obs}},
				})
			case "computer.click":
				noDelta := "no change since s100 (snapshot_id=s101)"
				u.receipts = append(u.receipts, uiDispatchReceipt{Server: "computer", Method: "click", Status: "confirmed"})
				u.noopTracker.RecordConfirmedDispatch("computer", "click", noDelta, "")
				return json.Marshal(map[string]any{
					"content": []map[string]string{{"type": "text", "text": noDelta}},
				})
			default:
				return json.RawMessage(`{"ok":true}`), nil
			}
		},
	})
	if err != nil {
		t.Fatalf("uiruntime.New: %v", err)
	}
	defer func() { _ = engine.Close(context.Background()) }()
	u.engine = engine

	// Verify a save receipt in an earlier turn.
	savedPath := filepath.Join(dir, "prior-export.txt")
	tok := u.saveReceipts.Mark(savedPath)
	if err := os.WriteFile(savedPath, []byte("verified"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := u.saveReceipts.Verify(tok); !ok || u.saveReceipts.VerifiedCount() != 1 {
		t.Fatalf("expected verified save receipt count=1, got %d", u.saveReceipts.VerifiedCount())
	}

	// Mark a pending quirk before running a silent no-op turn; the prior save receipt must NOT
	// mask the silent no-op or falsely commit the pending quirk.
	u.lastLearnedTargetKey = "app:com.apple.preview"
	u.notePendingUIQuirk(quirkTargetOccludedScroll)

	rawReply, err := u.call(t.Context(), "ui_exec", json.RawMessage(`{"code":"let v = await ui.window(42, 700).observe(); v = await v.click(2); return v;"}`))
	if err != nil {
		t.Fatalf("u.call ui_exec: %v", err)
	}
	if !strings.Contains(string(rawReply), `"no_change_streak":1`) {
		t.Fatalf("prior verified save receipt suppressed no_change_streak on subsequent silent no-op turn: %s", rawReply)
	}
	if got := mgr.LearnedUIHintText("tenant-save", "owner-save", "app:com.apple.preview"); got != "" {
		t.Fatalf("prior verified save receipt falsely committed pending quirk on non-mutating turn: %q", got)
	}
}
