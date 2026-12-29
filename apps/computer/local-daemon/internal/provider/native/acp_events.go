package native

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/redact"
)

// handle runs on the ACP reader for every notification and agent request.
func (t *acpTurn) handle(frame acpFrame) {
	switch frame.Method {
	case "session/update":
		t.update(frame.Params, time.Now())
	case "session/request_permission":
		go t.permission(frame, t.reportedCalls())
	default:
		if len(frame.ID) > 0 {
			_ = t.proc.conn.respondError(frame.ID, -32601, "method not supported by Linger")
		}
	}
}

type acpUpdate struct {
	Locations []struct {
		Path string `json:"path"`
		Line *int   `json:"line,omitempty"`
	} `json:"locations,omitempty"`
	SessionUpdate string           `json:"sessionUpdate"`
	Content       json.RawMessage  `json:"content"`
	Name          string           `json:"name"`
	MessageID     string           `json:"messageId"`
	ToolCallID    string           `json:"toolCallId"`
	Title         string           `json:"title"`
	Kind          string           `json:"kind"`
	Status        string           `json:"status"`
	RawInput      json.RawMessage  `json:"rawInput"`
	RawOutput     json.RawMessage  `json:"rawOutput"`
	Used          *int64           `json:"used,omitempty"`
	ConfigOptions acpConfigOptions `json:"configOptions,omitempty"`
	Entries       []struct {
		Content string `json:"content"`
		Status  string `json:"status"`
	} `json:"entries"`
}

// started reports the turn-started status carrying the session ID.
func (t *acpTurn) started(sessionID string, at time.Time) {
	if !t.spec.ExposeTurnStarted {
		return
	}
	reused := t.reused
	t.emit(Event{Kind: EventStatus, Status: "running", TurnID: t.turnID, SessionID: sessionID, ProcessReused: &reused, SentAt: at})
}

func (t *acpTurn) resumeRefused(outcome Outcome) Outcome {
	outcome.ResumeRefused = true
	return outcome
}

func (t *acpTurn) update(params json.RawMessage, observed time.Time) {
	var envelope struct {
		SessionID string    `json:"sessionId"`
		Update    acpUpdate `json:"update"`
	}
	if json.Unmarshal(params, &envelope) != nil {
		return
	}
	update := envelope.Update
	if update.SessionUpdate == "config_option_update" && len(update.ConfigOptions) > 0 && t.proc != nil {
		t.proc.mu.Lock()
		if t.proc.sessionID == "" || envelope.SessionID == "" || envelope.SessionID == t.proc.sessionID {
			if envelope.SessionID != "" {
				t.proc.sessionConfig.SessionID = envelope.SessionID
			}
			t.proc.sessionConfig.ConfigOptions = update.ConfigOptions
		}
		t.proc.mu.Unlock()
	}
	t.mu.Lock()
	if envelope.SessionID != "" && t.sessionID != "" && envelope.SessionID != t.sessionID {
		t.mu.Unlock()
		return
	}
	prompting := t.prompting
	if !prompting && update.SessionUpdate == "user_message_chunk" {
		t.replayedPrompts++
	}
	resumedFromWait := false
	if prompting {
		t.lastUpdate = observed
		switch update.SessionUpdate {
		case "agent_message_chunk", "agent_thought_chunk", "tool_call", "plan":
			t.fullyIdle = false
			if update.SessionUpdate == "tool_call" {
				t.backgroundReplyChecked = false
			}
			if t.phase == "waiting_background" {
				t.phase = "running"
				resumedFromWait = true
			}
		}
	}
	t.mu.Unlock()
	if !prompting {
		return
	}
	t.recordTurnLink(false)
	if resumedFromWait {
		t.emit(Event{Kind: EventBackgroundResumed, ObservedAt: observed, BackgroundTrigger: "background_continuation"})
	}
	if update.SessionUpdate == "tool_call" || update.SessionUpdate == "tool_call_update" {
		t.rememberCall(update)
	}
	switch update.SessionUpdate {
	case "agent_message_chunk":
		text := acpContentText(update.Content, "user")
		if text == "" {
			return
		}
		t.requests.item("", observed)
		t.mu.Lock()
		if t.textID == "" {
			t.textID = t.textPrefix() + piRandomHex(12)
			t.output.Reset()
		}
		id := t.textID
		t.output.WriteString(text)
		t.mu.Unlock()
		t.emit(Event{Kind: EventText, ObservedAt: observed, ID: id, ModelMessageID: update.MessageID, Body: text, StreamingText: true})
	case "agent_thought_chunk":
		if text := acpContentText(update.Content, ""); text != "" {
			t.mu.Lock()
			t.sawActivity = true
			t.mu.Unlock()
			t.requests.item("", observed)
			t.emit(Event{Kind: EventReasoning, ObservedAt: observed, ModelMessageID: update.MessageID, Body: text})
		}
	case "tool_call":
		toolName := acpToolName(update)
		callID := t.callID(update.ToolCallID)
		parsedInput := t.dialect.input(update.RawInput)
		t.mu.Lock()
		if _, published := t.publishedTools[update.ToolCallID]; published {
			t.mu.Unlock()
			return
		}
		if t.publishedTools == nil {
			t.publishedTools = make(map[string]string)
		}
		t.publishedTools[update.ToolCallID] = ""
		t.sawActivity = true
		t.textID = ""
		t.tools[update.ToolCallID] = BackgroundTool{CallID: callID, ToolName: toolName, StartedAt: observed}
		if isDaemonToolInput(parsedInput) {
			if t.daemonTools == nil {
				t.daemonTools = make(map[string]bool)
			}
			t.daemonTools[update.ToolCallID] = true
		}
		t.mu.Unlock()
		t.emit(Event{
			Kind: EventToolCall, ObservedAt: observed, ToolName: toolName, InvocationID: callID,
			Input: parsedInput, ActivityKind: t.dialect.activity(toolName, update.Kind, parsedInput),
		})
		t.toolResult(update, observed)
	case "tool_call_update":
		if _, terminal := acpTerminalStatus(update.Status); terminal {
			t.toolResult(update, observed)
		} else {
			t.toolProgress(update, observed)
		}
	case "usage_update":
		if t.compaction && update.Used != nil && *update.Used > 0 {
			used := *update.Used
			t.mu.Lock()
			if t.preTokens == nil {
				t.preTokens = &used
			}
			t.mu.Unlock()
		}
	case "plan":
		t.mu.Lock()
		t.sawActivity = true
		t.mu.Unlock()
		steps := make([]any, 0, len(update.Entries))
		for _, entry := range update.Entries {
			if entry.Content == "" {
				continue
			}
			status := entry.Status
			if status != "in_progress" && status != "completed" {
				status = "pending"
			}
			steps = append(steps, map[string]any{"content": entry.Content, "status": status})
		}
		t.emit(Event{Kind: EventPlan, Input: map[string]any{"steps": steps}})
	}
}

func (t *acpTurn) toolProgress(update acpUpdate, observed time.Time) {
	detail := strings.TrimSpace(update.Title)
	if detail == "" {
		detail = strings.TrimSpace(acpToolOutput(update.Content))
	}
	if detail == "" {
		return
	}
	detail = redact.Text(detail)
	const maxDetailRunes = 200
	if utf8.RuneCountInString(detail) > maxDetailRunes {
		detail = strings.TrimSpace(string([]rune(detail)[:maxDetailRunes]))
	}

	t.mu.Lock()
	tool, open := t.tools[update.ToolCallID]
	if !open || detail == t.publishedTools[update.ToolCallID] {
		t.mu.Unlock()
		return
	}
	t.publishedTools[update.ToolCallID] = detail
	t.mu.Unlock()
	t.emit(Event{Kind: EventToolProgress, ObservedAt: observed, InvocationID: tool.CallID, Body: detail})
}

// toolResult emits a tool call's result once, when it reaches a terminal
// status.
func (t *acpTurn) toolResult(update acpUpdate, observed time.Time) {
	if _, terminal := acpTerminalStatus(update.Status); !terminal {
		return
	}
	status := acpToolStatus(update)
	t.mu.Lock()
	_, open := t.tools[update.ToolCallID]
	if open {
		delete(t.tools, update.ToolCallID)
		delete(t.daemonTools, update.ToolCallID)
		t.publishedTools[update.ToolCallID] = ""
		t.backgroundReplyChecked = false
	}
	t.mu.Unlock()
	if !open {
		return
	}
	t.requests.ready("", observed)
	output := acpToolOutput(update.Content)
	if output == "" && len(update.RawOutput) > 0 && string(update.RawOutput) != "null" {
		output = piText(update.RawOutput)
	}
	t.emit(Event{Kind: EventToolOutput, ObservedAt: observed, Status: status, InvocationID: t.callID(update.ToolCallID), Output: output})
}

func (d *acpDialect) input(raw json.RawMessage) map[string]any {
	if d != nil && d.ParseInput != nil {
		return d.ParseInput(raw)
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	return fields
}

func isDaemonToolInput(input map[string]any) bool {
	for _, key := range []string{"IsDaemon", "isDaemon", "is_daemon"} {
		if value, ok := input[key].(bool); ok && value {
			return true
		}
	}
	return false
}

// acpTerminalStatus recognizes every ACP tool-call terminal status and
// normalizes cancellation spellings to "cancelled".
func acpTerminalStatus(status string) (string, bool) {
	switch status {
	case "completed", "failed", "declined":
		return status, true
	case "cancelled", "canceled":
		return "cancelled", true
	default:
		return "", false
	}
}

// acpToolStatus is a tool call's terminal status. run_command reports
// a command that exits non-zero as completed, with its exit code in the raw
// output.
func acpToolStatus(update acpUpdate) string {
	status, ok := acpTerminalStatus(update.Status)
	if !ok {
		status = update.Status
	}
	var output struct {
		ExitCode *int `json:"exit_code"`
	}
	if status == "completed" && json.Unmarshal(update.RawOutput, &output) == nil && output.ExitCode != nil && *output.ExitCode != 0 {
		return "failed"
	}
	return status
}

// acpToolName is the tool's own name, such as run_command, falling back
// to the ACP kind rather than update.Title, which can contain unredacted raw
// command lines or sensitive arguments.
func acpToolName(update acpUpdate) string {
	if update.Name != "" {
		return update.Name
	}
	if update.Kind != "" {
		return update.Kind
	}
	return "tool"
}

// A command argument alone says nothing about the target of the operation.
func acpCommand(name, kind string, input map[string]any) bool {
	if _, ok := activityForMCPToolName(name); ok {
		return false
	}
	if kind == "execute" {
		return true
	}
	if kind != "" && kind != "other" {
		return false
	}
	if isShellBackgroundTool(name) {
		command, _ := input["command"].(string)
		return strings.TrimSpace(command) != ""
	}
	return false
}

// activity maps an ACP tool call to the Runtime-neutral class,
// checking qualified MCP tool names first so browser MCP calls classify as
// browse even when ACP reports a generic kind.
func (d *acpDialect) activity(toolName, kind string, input map[string]any) string {
	if mcpKind, ok := activityForMCPToolName(toolName); ok {
		return mcpKind
	}
	switch kind {
	case "read":
		return ActivityRead
	case "edit", "delete", "move":
		return ActivityFileChange
	case "search":
		return ActivitySearch
	case "fetch":
		return ActivityBrowse
	}
	if acpCommand(toolName, kind, input) {
		return ActivityCommand
	}
	if d != nil && d.ToolActivity != nil {
		return d.ToolActivity(toolName)
	}
	return ActivityTool
}

// acpContentText is the text of one ACP content block.
func acpContentText(raw json.RawMessage, audience string) string {
	var block struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Annotations struct {
			Audience []string `json:"audience"`
		} `json:"annotations"`
	}
	if json.Unmarshal(raw, &block) != nil || block.Type != "text" {
		return ""
	}
	if audience != "" && block.Annotations.Audience != nil && !slices.Contains(block.Annotations.Audience, audience) {
		return ""
	}
	return block.Text
}

// acpToolOutput joins the text of a tool call's content list.
func acpToolOutput(raw json.RawMessage) string {
	var items []struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &items) != nil {
		return ""
	}
	var text strings.Builder
	for _, item := range items {
		if item.Type == "content" {
			text.WriteString(acpContentText(item.Content, ""))
		}
	}
	return text.String()
}
