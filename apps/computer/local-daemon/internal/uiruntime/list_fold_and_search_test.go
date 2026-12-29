package uiruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestBrowserSiblingFoldingSearchMacroAndPlanBridge(t *testing.T) {
	t.Parallel()

	// Build a dense 12-item search results page snapshot.
	var sb strings.Builder
	sb.WriteString("### Page\n- Page URL: https://catalog.example.com/list\n### Snapshot\n```yaml\n")
	sb.WriteString("- search:\n  - textbox \"Find products\" [ref=e2]\n")
	sb.WriteString("- list \"Products\":\n")
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&sb, "  - listitem [ref=item%d]:\n", i)
		fmt.Fprintf(&sb, "    - heading \"Product Alpha %d\" [ref=h%d]\n", i, i)
		fmt.Fprintf(&sb, "    - link \"Open Details %d\" [ref=lnk%d]\n", i, i)
		fmt.Fprintf(&sb, "    - button \"Compare %d\" [ref=cmp%d]\n", i, i)
		if i == 6 {
			// Filled form input inside a middle sibling must pin that item open.
			fmt.Fprintf(&sb, "    - textbox \"Note 6\" [ref=note6]: Custom Draft Value\n")
		}
		fmt.Fprintf(&sb, "    - text: \"$%d00\"\n", i)
	}
	sb.WriteString("```")
	densePage := sb.String()

	var seenCalls []string
	var planPayload string
	var advisePayload string

	makeRuntime := func(listFold bool) *Runtime {
		return nodeRuntimeForPlatformWithFeatures(t, "darwin", map[string]bool{
			"mask":         true,
			"browser_fast": true,
			"list_fold":    listFold,
			"ui_advisor":   true,
		}, func(_ context.Context, c Call) (json.RawMessage, error) {
			seenCalls = append(seenCalls, c.Namespace+"."+c.Method)
			switch c.Namespace + "." + c.Method {
			case "memo.plan":
				planPayload = string(c.Arguments)
				return json.RawMessage(`{"ok":true}`), nil
			case "advisor.ask":
				advisePayload = string(c.Arguments)
				return json.RawMessage(`{"ok":true,"guidance":"1. Use v.search"}`), nil
			case "browser.navigate", "browser.snapshot":
				return json.Marshal(map[string]any{
					"content": []map[string]string{{"type": "text", "text": densePage}},
					"_meta":   map[string]any{"pageURL": "https://catalog.example.com/list"},
				})
			case "browser.type":
				var args struct {
					Target string `json:"target"`
					Text   string `json:"text"`
					Scope  string `json:"scope"`
				}
				_ = json.Unmarshal(c.Arguments, &args)
				if args.Target != "e2" || args.Text != "M4 Laptop" {
					t.Fatalf("unexpected v.search type args: %s", c.Arguments)
				}
				if args.Scope == "none" {
					return json.Marshal(map[string]any{
						"content": []map[string]string{{"type": "text", "text": "Typed."}},
						"_meta":   map[string]any{"snapshotSkipped": true, "pageURL": "https://catalog.example.com/list"},
					})
				}
				return json.Marshal(map[string]any{
					"content": []map[string]string{{"type": "text", "text": densePage}},
					"_meta":   map[string]any{"pageURL": "https://catalog.example.com/list"},
				})
			case "browser.click":
				return json.Marshal(map[string]any{
					"content": []map[string]string{{"type": "text", "text": "### Page\n- Page URL: https://catalog.example.com/list?submitted=button\n### Snapshot\n```yaml\n- heading \"Submitted via Role Tuple\" [ref=r2]\n```"}},
					"_meta":   map[string]any{"pageURL": "https://catalog.example.com/list?submitted=button"},
				})
			case "browser.press_key":
				return json.Marshal(map[string]any{
					"content": []map[string]string{{"type": "text", "text": "### Page\n- Page URL: https://catalog.example.com/list?q=M4\n### Snapshot\n```yaml\n- heading \"1 Result for M4 Laptop\" [ref=r1]\n```"}},
					"_meta":   map[string]any{"pageURL": "https://catalog.example.com/list?q=M4"},
				})
			default:
				return nil, fmt.Errorf("unexpected call %s.%s", c.Namespace, c.Method)
			}
		}, Limits{})
	}

	// 1. With list_fold=true: first 3 and last 1 listitems stay expanded, middle items fold to 1-line summaries, while v.text inside QuickJS keeps full text!
	rtFold := makeRuntime(true)
	res := execute(t, rtFold, `
await ui.plan([{ step: "Search catalog", status: "in_progress" }, "Save choice"]);
const adv = await ui.advise("Which filter applies?");
let v = await ui.page("https://catalog.example.com/list");
if (!v.text.includes("Compare 7")) {
  throw new Error("v.text inside QuickJS lost unfolded item 7");
}
state.advOk = adv.ok;
return v;
`)
	wireVal := string(res.Value)
	if !strings.Contains(planPayload, `"Search catalog"`) || !strings.Contains(planPayload, `"Save choice"`) {
		t.Fatalf("ui.plan payload mismatch: %s", planPayload)
	}
	if !strings.Contains(advisePayload, `"Which filter applies?"`) {
		t.Fatalf("ui.advise payload mismatch: %s", advisePayload)
	}
	// First 3 items keep inner buttons, middle item #6 stays pinned because of its filled textbox, middle item #7 is folded to 1 summary line with title + primary ref, last item #12 stays expanded.
	if !strings.Contains(wireVal, `Compare 1`) || !strings.Contains(wireVal, `Compare 3`) || !strings.Contains(wireVal, `Compare 12`) {
		t.Fatalf("boundary items 1, 3, or 12 were unexpectedly folded: %s", wireVal)
	}
	if !strings.Contains(wireVal, `Compare 6`) || !strings.Contains(wireVal, `Custom Draft Value`) {
		t.Fatalf("middle item 6 with filled textbox must stay pinned and unfolded: %s", wireVal)
	}
	if strings.Contains(wireVal, `Compare 7`) {
		t.Fatalf("middle item 7 child button should be folded in wire view: %s", wireVal)
	}
	if !strings.Contains(wireVal, `Product Alpha 7`) || !strings.Contains(wireVal, `folded +`) {
		t.Fatalf("folded item 7 missing title or fold annotation: %s", wireVal)
	}

	// 2. v.search(query) locates the ARIA search landmark textbox [ref=e2], types with browser_fast skip-observe, and submits Enter in 1 call!
	seenCalls = nil
	resSearch := execute(t, rtFold, `
let v = await ui.page("https://catalog.example.com/list");
v = await v.search("  M4 Laptop  ");
return v;
`)
	if !strings.Contains(string(resSearch.Value), "1 Result for M4 Laptop") {
		t.Fatalf("v.search did not return post-search view: %s", resSearch.Value)
	}
	if got := strings.Join(seenCalls, ","); got != "browser.snapshot,browser.type,browser.press_key" {
		t.Fatalf("v.search call sequence = %q, want browser.snapshot,browser.type,browser.press_key", got)
	}

	// 2b. Browser v.search with a [role, name] submitTarget tuple keeps post-type snapshot under browser_fast so click(role, name) succeeds!
	seenCalls = nil
	resTupleSubmit := execute(t, rtFold, `
let v = await ui.page("https://catalog.example.com/list");
v = await v.search("M4 Laptop", { submitTarget: ["button", "Compare 1"] });
return v;
`)
	if !strings.Contains(string(resTupleSubmit.Value), "Submitted via Role Tuple") {
		t.Fatalf("v.search with [role, name] submitTarget failed: %s", resTupleSubmit.Value)
	}
	if got := strings.Join(seenCalls, ","); got != "browser.navigate,browser.type,browser.click" {
		t.Fatalf("v.search tuple submit call sequence = %q, want browser.navigate,browser.type,browser.click", got)
	}

	// 3. With list_fold=false (rollback): middle items remain unfolded when under MaxCompactViewItems.
	rtNoFold := makeRuntime(false)
	resUnfolded := execute(t, rtNoFold, `return await ui.page("https://catalog.example.com/list");`)
	if strings.Contains(string(resUnfolded.Value), "folded +") {
		t.Fatalf("list_fold=false unexpectedly folded siblings: %s", resUnfolded.Value)
	}

	// 4. Desktop v.search re-observes cleanly when setValue falls back to type, and never matches unrelated English "Query" prose fields.
	var desktopCalls []string
	rtDesktop := nodeRuntimeForPlatformWithFeatures(t, "darwin", map[string]bool{
		"list_fold": true,
	}, func(_ context.Context, c Call) (json.RawMessage, error) {
		desktopCalls = append(desktopCalls, c.Namespace+"."+c.Method)
		winTree := "window_id=88 pid=42 app=\"Finder\" snapshot_id=s10\n[1] AXWindow \"Docs\"\n  [2] AXTextField \"Query timeout (ms)\" token=t2\n  [3] AXSearchField \"\u681c\u7d22\" token=t3"
		switch c.Namespace + "." + c.Method {
		case "computer.get_window_state":
			return json.Marshal(map[string]any{
				"content": []map[string]string{{"type": "text", "text": winTree}},
			})
		case "computer.set_value":
			return nil, fmt.Errorf("AXErrorAttributeUnsupported: value is not writable")
		case "computer.type_text":
			var args struct {
				Token string `json:"element_token"`
				Text  string `json:"text"`
			}
			_ = json.Unmarshal(c.Arguments, &args)
			if args.Token != "s10:3" || args.Text != "report.pdf" {
				t.Fatalf("desktop v.search fallback typed wrong target/text: %s", c.Arguments)
			}
			return json.Marshal(map[string]any{
				"content": []map[string]string{{"type": "text", "text": winTree}},
			})
		case "computer.press_key":
			return json.Marshal(map[string]any{
				"content": []map[string]string{{"type": "text", "text": "window_id=88 pid=42 app=\"Finder\" snapshot_id=s11\n[1] AXWindow \"Docs\"\n  [4] AXRow \"report.pdf\" token=t4"}},
			})
		default:
			return nil, fmt.Errorf("unexpected desktop call %s.%s", c.Namespace, c.Method)
		}
	}, Limits{})
	resDesktop := execute(t, rtDesktop, `
let v = await ui.window(42, 88).observe();
v = await v.search("report.pdf");
return v;
`)
	if !strings.Contains(string(resDesktop.Value), "report.pdf") {
		t.Fatalf("desktop v.search fallback did not return post-search window view: %s", resDesktop.Value)
	}
	if got := strings.Join(desktopCalls, ","); got != "computer.get_window_state,computer.set_value,computer.get_window_state,computer.get_window_state,computer.type_text,computer.press_key" {
		t.Fatalf("desktop v.search fallback call sequence = %q", got)
	}
}
