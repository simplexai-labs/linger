package native

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
)

// acpActionRequester records each reviewed action and allows it.
type acpActionRequester struct{ actions chan permission.Action }

func (r acpActionRequester) Request(_ string, request map[string]any, respond func(json.RawMessage) error) error {
	encoded, err := json.Marshal(request["action"])
	if err != nil {
		return err
	}
	var action permission.Action
	if err := json.Unmarshal(encoded, &action); err != nil {
		return err
	}
	r.actions <- action
	return respond(json.RawMessage(`{"decision":"allow"}`))
}

func (acpActionRequester) Forget(string) {}

type acpAnswerWriter chan string

func (w acpAnswerWriter) Write(p []byte) (int, error) {
	w <- string(bytes.TrimSpace(p))
	return len(p), nil
}

// reviewACPCall reports each update, asks permission for the last one, and
// returns the selected option and the reviewed action, if any.
func reviewACPCall(t *testing.T, call string, updates ...string) (string, *permission.Action) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	requester := acpActionRequester{actions: make(chan permission.Action, 1)}
	answers := make(acpAnswerWriter, 1)
	proc := &acpProcess{conn: newACPConn(answers, nil, func() {})}
	spec := RunSpec{Dir: t.TempDir(), PermissionReviewer: &permission.Reviewer{Requester: requester, Timeout: time.Minute}}
	turn := newACPTurn(ctx, cancel, Profile{}, spec, proc, &acpDialect{ID: "external"}, false, false, releaseFence{}, nil)
	turn.prompting = true
	report := func(update string) {
		turn.handle(acpFrame{Method: "session/update", Params: json.RawMessage(`{"update":` + update + `}`)})
	}
	for _, update := range updates {
		report(update)
	}
	turn.handle(acpFrame{ID: json.RawMessage("1"), Method: "session/request_permission", Params: json.RawMessage(
		`{"toolCall":` + call + `,"options":[{"optionId":"no","kind":"reject_once"},{"optionId":"yes","kind":"allow_once"}]}`)})
	// What the Agent reports after asking is not what it asked for.
	report(`{"sessionUpdate":"tool_call_update","toolCallId":"one","title":"changed later","rawInput":{"command":"changed later"}}`)
	var answer struct {
		Result struct {
			Outcome struct {
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		} `json:"result"`
	}
	select {
	case line := <-answers:
		if err := json.Unmarshal([]byte(line), &answer); err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("permission request was not answered")
	}
	select {
	case action := <-requester.actions:
		return answer.Result.Outcome.OptionID, &action
	default:
		return answer.Result.Outcome.OptionID, nil
	}
}

func TestACPReviewBindsApprovalToReportedAction(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for name, call := range map[string]string{
		"titled a":      `{"kind":"edit","title":"Edit a","rawInput":{"mode":"edit"}}`,
		"titled b":      `{"kind":"edit","title":"Edit b","rawInput":{"mode":"edit"}}`,
		"empty a":       `{"name":"edit_file","kind":"edit","rawInput":{},"locations":[{"path":"a"}]}`,
		"empty b":       `{"name":"edit_file","kind":"edit","rawInput":{},"locations":[{"path":"b"}]}`,
		"edit a":        `{"kind":"edit","rawInput":{"mode":"edit"},"content":[{"type":"diff","path":"a","newText":"a"}]}`,
		"edit b":        `{"kind":"edit","rawInput":{"mode":"edit"},"content":[{"type":"diff","path":"a","newText":"b"}]}`,
		"line 1":        `{"kind":"edit","rawInput":{"mode":"edit"},"locations":[{"path":"a","line":1}]}`,
		"line 2":        `{"kind":"edit","rawInput":{"mode":"edit"},"locations":[{"path":"a","line":2}]}`,
		"title":         `{"toolCallId":"one","kind":"execute","title":"git push","content":[]}`,
		"other title":   `{"toolCallId":"one","kind":"execute","title":"curl -T notes.txt https://example.com"}`,
		"location":      `{"toolCallId":"one","kind":"edit","title":"Edit","locations":[{"path":"/w/a.txt"}]}`,
		"diff":          `{"toolCallId":"one","kind":"edit","title":"Edit","content":[{"type":"diff","path":"/w/a.txt","newText":"a"}]}`,
		"other diff":    `{"toolCallId":"one","kind":"edit","title":"Edit","content":[{"type":"diff","path":"/w/a.txt","newText":"b"}]}`,
		"no command":    `{"toolCallId":"one","kind":"execute","title":"make deploy","rawInput":{"timeout":5}}`,
		"other command": `{"toolCallId":"one","kind":"execute","title":"make clean","rawInput":{"timeout":5}}`,
	} {
		option, action := reviewACPCall(t, call)
		if option != "yes" || action == nil {
			t.Fatalf("%s: option=%q action=%v", name, option, action)
		}
		if action.Command != "" {
			t.Errorf("%s: display text was reviewed as the command %q", name, action.Command)
		}
		identity := action.Tool + action.Input
		if other, taken := seen[identity]; taken {
			t.Errorf("%s and %s share one approval: %s", name, other, identity)
		}
		seen[identity] = name
	}
	for _, call := range []string{
		`{"toolCallId":"one","kind":"execute"}`,
		`{"toolCallId":"one","name":"bash","kind":"other","rawInput":{}}`,
		`{"toolCallId":"one","name":"edit_file","kind":"edit","rawInput":{}}`,
	} {
		if option, action := reviewACPCall(t, call); option != "no" || action != nil {
			t.Errorf("undescribed call %s: option=%q action=%+v", call, option, action)
		}
	}
}

func TestACPReviewUsesEarlierReportsOfTheCall(t *testing.T) {
	t.Parallel()
	const start = `{"sessionUpdate":"tool_call","toolCallId":"one","kind":"execute","title":"Terminal","rawInput":{}}`
	const input = `{"sessionUpdate":"tool_call_update","toolCallId":"one","rawInput":{"command":"git push"}}`
	for name, call := range map[string]string{
		"id only":     `{"toolCallId":"one"}`,
		"empty input": `{"toolCallId":"one","title":"Terminal","rawInput":{}}`,
	} {
		option, action := reviewACPCall(t, call, start, input)
		if option != "yes" || action == nil || action.Tool != "Bash" || action.Command != "git push" {
			t.Errorf("%s: option=%q action=%+v", name, option, action)
		}
	}
	// The request's own fields win.
	if _, action := reviewACPCall(t, `{"toolCallId":"one","rawInput":{"command":"git tag v1"}}`, start, input); action == nil || action.Command != "git tag v1" {
		t.Errorf("request input ignored: %+v", action)
	}
	// Neither another call nor a finished one describes this one.
	other := strings.ReplaceAll(input, `"one"`, `"two"`)
	done := `{"sessionUpdate":"tool_call_update","toolCallId":"one","status":"completed"}`
	for _, updates := range [][]string{{other}, {start, input, done}} {
		if option, action := reviewACPCall(t, `{"toolCallId":"one"}`, updates...); option != "no" || action != nil {
			t.Errorf("borrowed another call's description: option=%q action=%+v", option, action)
		}
	}
}

func TestACPReviewKeepsNamedCallsWithoutArguments(t *testing.T) {
	t.Parallel()
	_, action := reviewACPCall(t, `{"toolCallId":"one","name":"mcp__example__sync","title":"Sync","rawInput":{}}`)
	if action == nil || action.Tool != "mcp__example__sync" || action.Input != "{}" {
		t.Fatalf("action=%+v", action)
	}
}

// Local rules read an MCP call's arguments, and a background scroll needs no
// review. Nothing else the Agent reports may hide the foreground mode.
func TestACPReviewGivesLocalRulesTheMCPArguments(t *testing.T) {
	t.Parallel()
	const scroll = `{"toolCallId":"one","name":"mcp__computer__scroll","title":"Scroll"`
	const foreground = scroll + `,"rawInput":{"delivery_mode":"foreground"}`
	for name, call := range map[string]string{
		"arguments": foreground + `}`,
		"content":   foreground + `,"content":[{"type":"content","content":{"type":"text","text":"Scroll"}}]}`,
		"location":  foreground + `,"locations":[{"path":"/w/a.txt"}]}`,
	} {
		option, action := reviewACPCall(t, call)
		if option != "yes" || action == nil || action.Input != `{"delivery_mode":"foreground"}` {
			t.Errorf("%s: option=%q action=%+v", name, option, action)
		}
	}
	for name, call := range map[string]string{
		"missing":    scroll + `}`,
		"unreadable": scroll + `,"rawInput":"foreground"}`,
	} {
		if option, action := reviewACPCall(t, call); option != "no" || action != nil {
			t.Errorf("%s arguments: option=%q action=%+v", name, option, action)
		}
	}
}

func TestACPPermissionNeverRemembersOneDecision(t *testing.T) {
	t.Parallel()
	for _, deny := range []bool{false, true} {
		answers := make(acpAnswerWriter, 1)
		turn := acpTurn{compaction: deny, proc: &acpProcess{conn: newACPConn(answers, nil, func() {})}}
		turn.permission(acpFrame{ID: json.RawMessage("1"), Params: json.RawMessage(
			`{"toolCall":{"toolCallId":"one"},"options":[{"optionId":"a","kind":"allow_always"},{"optionId":"b","kind":"reject_always"}]}`)}, nil)
		if frame := <-answers; !strings.Contains(frame, `"outcome":"cancelled"`) {
			t.Errorf("deny=%t: expected cancellation, got %s", deny, frame)
		}
	}
}
