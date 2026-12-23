package native

import (
	"encoding/json"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
)

func (t *acpTurn) permission(frame acpFrame) {
	var request struct {
		ToolCall acpUpdate `json:"toolCall"`
		Options  []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	if json.Unmarshal(frame.Params, &request) != nil {
		_ = t.proc.conn.respondError(frame.ID, -32602, "invalid permission request")
		return
	}
	allow := !t.compaction && (t.dialect == nil || t.dialect.CheckTool == nil || t.dialect.CheckTool(t, request.ToolCall))
	if allow {
		if reviewer := t.spec.PermissionReviewer; reviewer != nil {
			allow = reviewer.Review(t.runCtx, t.dialect.review(t.providerID(), request.ToolCall, t.spec.Dir)).Decision == permission.Allow
		}
	}
	wanted := []string{"reject_once", "reject_always"}
	if allow {
		wanted = []string{"allow_once", "allow_always"}
	}
	for _, kind := range wanted {
		for _, option := range request.Options {
			if option.Kind == kind {
				_ = t.proc.conn.respond(frame.ID, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": option.OptionID}})
				return
			}
		}
	}
	_ = t.proc.conn.respond(frame.ID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
}

func (d *acpDialect) review(runtime string, call acpUpdate, workspace string) permission.Request {
	input := d.input(call.RawInput)
	_, hasCmd := input["command"].(string)
	isCommand := call.Kind == "execute" || (call.Kind == "other" && hasCmd)
	return toolReview(runtime, acpToolName(call), isCommand, input, workspace)
}

// toolReview builds the permission review of one call of a Runtime that hands
// the Daemon its tool calls. A command call is reviewed as a shell command,
// from its input's "command", so the shared shell rules apply.
func toolReview(runtime, tool string, isCommand bool, input map[string]any, workspace string) permission.Request {
	if input == nil {
		input = map[string]any{}
	}
	encoded, _ := json.Marshal(input)
	command := ""
	if isCommand {
		command, _ = input["command"].(string)
		if tool == "powershell" {
			tool = "PowerShell"
		} else {
			tool = "Bash"
		}
	}
	request := permission.Request{Action: permission.Action{
		Runtime: runtime, Surface: permission.Surface(tool, command), Tool: tool,
		Command: command, Input: string(encoded),
	}}
	if isCommand {
		request.Evidence = permission.ScriptEvidence(command, workspace)
	}
	return request
}
