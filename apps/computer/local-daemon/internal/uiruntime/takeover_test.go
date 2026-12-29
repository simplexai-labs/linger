package uiruntime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestPhoneBrowserHumanPage(t *testing.T) {
	navigations, reports := 0, 0
	r := nodeRuntimeForPlatform(t, "darwin", func(_ context.Context, c Call) (json.RawMessage, error) {
		switch c.Method {
		case "navigate":
			navigations++
		case "snapshot":
		case "report_blocker":
			reports++
			var body struct{ URL, Kind string }
			if json.Unmarshal(c.Arguments, &body) != nil || body.URL != "https://example.org" || body.Kind != "login_required" {
				t.Error("wrong blocker or address")
			}
			return json.RawMessage(`{"structuredContent":{"takeover":"returned"}}`), nil
		default:
			t.Errorf("unexpected tool %s", c.Method)
		}
		return json.Marshal(map[string]any{"content": []map[string]string{{"type": "text", "text": "### Page\n- Page URL: https://example.org/login?state=private\n### Snapshot\n- heading \"Welcome\" [ref=e1]"}}})
	}, Limits{})
	r.opts.Features = map[string]bool{"phone_browser": true}
	first := execute(t, r, `let v=await ui.humanPage("https://example.org/"); return await v.reportBlocker("login_required");`)
	if !strings.Contains(string(first.Value), "returned") {
		t.Fatalf("first: %s", first.Value)
	}
	execute(t, r, `return (await ui.humanPage()).text`)
	execute(t, r, `return (await ui.humanPage("https://example.org/")).text`)
	if navigations != 1 || reports != 1 {
		t.Fatalf("navigations=%d reports=%d", navigations, reports)
	}
}

func TestPhoneBrowserNativeRoute(t *testing.T) {
	var calls []string
	refusal := errors.New("COMPUTER_ROUTE_HUMANLIKE")
	r := nodeRuntimeForPlatform(t, "darwin", func(_ context.Context, c Call) (json.RawMessage, error) {
		calls = append(calls, c.Method)
		switch c.Method {
		case "navigate":
			return nil, refusal
		case "launch_app":
			return json.RawMessage(`{"structuredContent":{"pid":500,"windows":[{"window_id":77,"on_screen":true}]}}`), nil
		case "get_window_state":
			return json.RawMessage(`{"content":[{"type":"text","text":"window_id=77 pid=500 snapshot_id=s0"}]}`), nil
		default:
			return nil, errors.New("unexpected tool")
		}
	}, Limits{})
	r.opts.Features = map[string]bool{"phone_browser": true}
	const open = `return (await ui.humanPage("https://example.org/")).text`
	if _, err := r.Exec(t.Context(), t.Context(), open); err == nil || strings.Join(calls, ",") != "navigate" {
		t.Fatalf("replayed a navigation based on untrusted prose: %v", calls)
	}
	calls = nil
	refusal = WithErrorCode(errors.New("native route required"), "COMPUTER_ROUTE_HUMANLIKE")
	execute(t, r, open)
	execute(t, r, `return (await ui.humanPage()).text`)
	if strings.Join(calls, ",") != "navigate,launch_app,get_window_state,get_window_state" {
		t.Fatalf("expected native window reuse: %v", calls)
	}
}

func TestForegroundLeaseHeldSkipsAutoContextAndRediscovery(t *testing.T) {
	var calls []string
	r := nodeRuntimeForPlatform(t, "darwin", func(_ context.Context, c Call) (json.RawMessage, error) {
		calls = append(calls, c.Method)
		switch c.Method {
		case "list_windows":
			return json.RawMessage(`{"content":[{"type":"text","text":"pid=500 window_id=77 app=\"Notes\" title=\"Notes\" on_screen=true"}],"structuredContent":{"windows":[{"pid":500,"window_id":77,"app":"Notes","title":"Notes","on_screen":true}]}}`), nil
		case "get_window_state":
			return json.RawMessage(`{"content":[{"type":"text","text":"window_id=77 pid=500 snapshot_id=s0\nAXTextArea [token=t1]"}]}`), nil
		case "type_text":
			return nil, WithErrorCode(errors.New("COMPUTER_FOREGROUND_LEASE_HELD: physical desktop input deferred"), "COMPUTER_FOREGROUND_LEASE_HELD")
		default:
			t.Errorf("unexpected tool call %s", c.Method)
			return nil, errors.New("unexpected tool")
		}
	}, Limits{})
	_, err := r.Exec(t.Context(), t.Context(), `const app = await ui.app("Notes"); await app.type("hello");`)
	if err == nil || !strings.Contains(err.Error(), "COMPUTER_FOREGROUND_LEASE_HELD") {
		t.Fatalf("err = %v, want COMPUTER_FOREGROUND_LEASE_HELD", err)
	}
	if strings.Contains(err.Error(), "Current view after failure") {
		t.Fatalf("attached auto-context on fatal COMPUTER_FOREGROUND_LEASE_HELD: %v", err)
	}
	typeCount := 0
	listCount := 0
	for _, method := range calls {
		if method == "type_text" {
			typeCount++
		}
		if method == "list_windows" {
			listCount++
		}
	}
	if typeCount != 1 || listCount != 1 {
		t.Fatalf("expected zero rediscovery/retry on COMPUTER_FOREGROUND_LEASE_HELD, calls = %v", calls)
	}
}

func TestRequestTakeoverOnWindowPageAndHumanPage(t *testing.T) {
	var seen []struct {
		Method string
		Body   map[string]any
	}
	r := nodeRuntimeForPlatform(t, "darwin", func(_ context.Context, c Call) (json.RawMessage, error) {
		switch c.Method {
		case "navigate", "snapshot":
			return json.Marshal(map[string]any{
				"content": []map[string]string{{"type": "text", "text": "### Page\n- Page URL: https://example.org/account\n### Snapshot\n- heading \"Account\" [ref=e1]"}},
			})
		case "get_window_state":
			return json.RawMessage(`{"content":[{"type":"text","text":"window_id=88 pid=600 snapshot_id=s1\n[1] AXButton \"1\""}]}`), nil
		case "request_takeover":
			var body map[string]any
			if err := json.Unmarshal(c.Arguments, &body); err != nil {
				t.Errorf("unmarshal request_takeover args: %v", err)
			}
			seen = append(seen, struct {
				Method string
				Body   map[string]any
			}{Method: c.Method, Body: body})
			return json.RawMessage(`{"structuredContent":{"takeover":"returned"}}`), nil
		default:
			t.Errorf("unexpected tool %s", c.Method)
			return nil, errors.New("unexpected")
		}
	}, Limits{})
	r.opts.Features = map[string]bool{"phone_browser": true}

	res1 := execute(t, r, `let v = await ui.window(600, 88).observe(); return await v.requestTakeover({kind: "user_requested", reason: "tap calculator"});`)
	if !strings.Contains(string(res1.Value), "returned") {
		t.Fatalf("window requestTakeover = %s", res1.Value)
	}
	res2 := execute(t, r, `let p = await ui.page("https://example.org/account"); return await p.requestTakeover("user_requested");`)
	if !strings.Contains(string(res2.Value), "returned") {
		t.Fatalf("page requestTakeover = %s", res2.Value)
	}
	if len(seen) != 2 {
		t.Fatalf("expected 2 request_takeover calls, got %d: %+v", len(seen), seen)
	}
	if seen[0].Body["kind"] != "user_requested" || seen[0].Body["pid"] != float64(600) || seen[0].Body["window_id"] != float64(88) {
		t.Fatalf("window request_takeover payload = %+v", seen[0].Body)
	}
	if seen[1].Body["kind"] != "user_requested" || seen[1].Body["url"] != "https://example.org" {
		t.Fatalf("page request_takeover payload = %+v", seen[1].Body)
	}
}
