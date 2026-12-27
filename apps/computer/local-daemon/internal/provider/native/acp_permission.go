package native

import (
	"cmp"
	"encoding/json"
	"maps"
	"strings"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/permission"
)

// permission answers one request. calls is what the Agent had reported when it
// asked, so that a later update cannot change what is reviewed.
func (t *acpTurn) permission(frame acpFrame, calls map[string]acpUpdate) {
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
	call := calls[request.ToolCall.ToolCallID].merge(request.ToolCall)
	allow := !t.compaction && (t.dialect == nil || t.dialect.CheckTool == nil || t.dialect.CheckTool(t, call))
	if reviewer := t.spec.PermissionReviewer; allow && reviewer != nil {
		review, described := t.dialect.review(t.providerID(), call, t.spec.Dir)
		if !described && t.profile.Logger != nil {
			t.profile.Logger.Warn("acp.permission_undescribed", "runtime", t.providerID())
		}
		allow = described && reviewer.Review(t.runCtx, review).Decision == permission.Allow
	}
	// A single review cannot authorize the Agent to remember a decision.
	wanted := "reject_once"
	if allow {
		wanted = "allow_once"
	}
	for _, option := range request.Options {
		if option.Kind == wanted && option.OptionID != "" {
			_ = t.proc.conn.respond(frame.ID, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": option.OptionID}})
			return
		}
	}
	_ = t.proc.conn.respond(frame.ID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
}

// rememberCall keeps what the Agent has said about a call until it finishes.
// ACP requires only the call's ID in an update or a permission request.
func (t *acpTurn) rememberCall(update acpUpdate) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, terminal := acpTerminalStatus(update.Status); terminal || update.ToolCallID == "" {
		delete(t.calls, update.ToolCallID)
		return
	}
	if t.calls == nil {
		t.calls = make(map[string]acpUpdate)
	}
	t.calls[update.ToolCallID] = t.calls[update.ToolCallID].merge(update)
}

// reportedCalls is a copy of what the Agent has said about its open calls.
func (t *acpTurn) reportedCalls() map[string]acpUpdate {
	t.mu.Lock()
	defer t.mu.Unlock()
	return maps.Clone(t.calls)
}

// merge returns the call with the fields update supplies. A field left out or
// empty keeps its value.
func (call acpUpdate) merge(update acpUpdate) acpUpdate {
	update.Name = cmp.Or(update.Name, call.Name)
	update.Title = cmp.Or(update.Title, call.Title)
	update.Kind = cmp.Or(update.Kind, call.Kind)
	if len(update.Locations) == 0 {
		update.Locations = call.Locations
	}
	if acpEmpty(update.Content) {
		update.Content = call.Content
	}
	if len(update.RawInput) == 0 || acpEmpty(update.RawInput) && !acpEmpty(call.RawInput) {
		update.RawInput = call.RawInput
	}
	return update
}

// acpEmpty reports whether a JSON field is missing or holds nothing.
func acpEmpty(raw json.RawMessage) bool {
	var value any
	_ = json.Unmarshal(raw, &value)
	switch value := value.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(value) == ""
	case []any:
		return len(value) == 0
	case map[string]any:
		return len(value) == 0
	}
	return false
}

// review builds the permission review of one call. An approval is bound to the
// reviewed action, so it reports false for a call that nothing tells apart
// from another call of the same tool.
func (d *acpDialect) review(runtime string, call acpUpdate, workspace string) (permission.Request, bool) {
	input := d.input(call.RawInput)
	isCommand := acpCommand(call.Name, call.Kind, input)
	request := toolReview(runtime, acpToolName(call), isCommand, input, workspace)
	if _, mcp := activityForMCPToolName(call.Name); mcp {
		// A qualified MCP call is its name and arguments, even for {}. Local
		// rules read those arguments, so no description may stand in for them.
		return request, input != nil
	}
	// Even a nonempty raw input can leave the target or patch in a sibling
	// field. Keep native arguments intact for tools with no additional data.
	if len(call.Locations) == 0 && acpEmpty(call.Content) {
		if isCommand && strings.TrimSpace(request.Action.Command) != "" {
			return request, true
		}
		if !isCommand && len(input) > 0 && strings.TrimSpace(call.Title) == "" {
			return request, true
		}
	}
	description, described := call.describe()
	request.Action.Input = description
	return request, described
}

// describe binds the review to the full call when arguments alone are insufficient.
// The title never becomes the reviewed command, because it is display text that
// local rules must not allow. Content is last since the approval card cuts a
// long input.
func (call acpUpdate) describe() (string, bool) {
	description := struct {
		Title     string          `json:"title,omitempty"`
		Kind      string          `json:"kind,omitempty"`
		Locations any             `json:"locations,omitempty"`
		Input     json.RawMessage `json:"input,omitempty"`
		Content   json.RawMessage `json:"content,omitempty"`
	}{Title: strings.TrimSpace(call.Title), Kind: call.Kind}
	if len(call.Locations) > 0 {
		description.Locations = call.Locations
	}
	if !acpEmpty(call.RawInput) {
		description.Input = call.RawInput
	}
	if !acpEmpty(call.Content) {
		description.Content = call.Content
	}
	encoded, err := json.Marshal(description)
	return string(encoded), err == nil && (description.Title != "" || description.Locations != nil || description.Input != nil || description.Content != nil)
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
		if tool == "powershell" || tool == "PowerShell" {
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
