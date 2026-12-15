package uiruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestHumanPageWindowsControls(t *testing.T) {
	const start = `let v = await ui.humanPage("https://shop.example.com/");`
	const submit = `return (await v.fillAndSubmit(["Edit","Search"], "kettle", ["Button","Go"])).text`
	for _, tc := range []struct {
		name, script, value, want, inputs string
	}{
		{"submit", submit, "kettle", "Sent", "set_value click"},
		{"numeric", `return (await v.fillAndSubmit(1, "kettle", 2)).text`, "kettle", "Sent", "set_value click"},
		{"unchanged", submit, "draft", "exact field", "set_value"},
		{"partial", submit, "ket", "exact field", "set_value"},
		{"missing", submit, "", "exact field", "set_value"},
		{"changedField", submit, "kettle", "exact field", "set_value"},
		{"changed", submit, "kettle", "button changed", "set_value"},
		{"refused", submit, "", "non-sensitive Edit", ""},
		{"blank", `return await v.fillAndSubmit(1," ",2)`, "", "Empty submission", ""},
		{"emptyType", `return (await v.type(1, "kettle")).text`, "kettle", "kettle", "set_value"},
		{"append", `return (await v.type(1, "kettle")).text`, "draftkettle", "draftkettle", "type_text"},
		{"wait", `return (await v.clickAndWait(2,"Complete",{intervalMs:50})).text`, "", "Complete", "click"},
		{"alreadyVisible", `return await v.clickAndWait(2,"Search")`, "", "No click sent", ""},
		{"timeout", `return await v.clickAndWait(2,"Never",{timeoutMs:100})`, "", "Never", "click"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var inputs []string
			seq := 0
			r := nodeRuntimeForPlatform(t, "windows", func(_ context.Context, c Call) (json.RawMessage, error) {
				seq++
				value, button, actions := "draft", "Go", "set_value,text"
				if tc.name == "emptyType" {
					value = ""
				}
				if tc.name == "refused" {
					actions = "text"
				}
				status := ""
				switch c.Method {
				case "launch_app":
					return json.RawMessage(`{"structuredContent":{"browser":"Chrome","pid":800,"windows":[{"window_id":88,"title":"Shop","on_screen":true}],"channel":"isolated","isolated_profile":true}}`), nil
				case "get_window_state":
					if len(inputs) > 0 {
						status = "Complete"
					}
				case "type_text", "set_value":
					inputs = append(inputs, c.Method)
					value = tc.value
					if tc.name == "changed" {
						button = "Discard"
					}
				case "click":
					inputs = append(inputs, c.Method)
					if !strings.Contains(string(c.Arguments), `:2"`) {
						return nil, fmt.Errorf("unexpected click %s", c.Arguments)
					}
					status = "Sent"
				default:
					return nil, fmt.Errorf("unexpected %s", c.Method)
				}
				fieldName := "Search"
				if tc.name == "changedField" && len(inputs) > 0 {
					fieldName = "Another field"
				}
				body := fmt.Sprintf("window_id=88 pid=800 snapshot_id=s%x\n- [1] Edit %q [value=%q actions=[%s]]\n- [2] Button %q\n- [3] Text %q", seq, fieldName, value, actions, button, status)
				return json.Marshal(map[string]any{"content": []map[string]string{{"type": "text", "text": body}}})
			}, Limits{})
			got := execute(t, r, start+"try {"+tc.script+"} catch (e) {return String(e)}")
			if !strings.Contains(string(got.Value), tc.want) || strings.Join(inputs, " ") != tc.inputs {
				t.Fatalf("result %s inputs %v", got.Value, inputs)
			}
		})
	}
}
