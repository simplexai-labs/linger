package localtools

import "testing"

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
}
