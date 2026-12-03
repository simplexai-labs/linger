package native

import (
	"encoding/json"
	"testing"
	"time"
)

func TestModelRequestClockSplitsThinkingAndVisibleText(t *testing.T) {
	clock := newModelRequestClock(GranularityDelta)
	start := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	thinkAt := start.Add(120 * time.Millisecond)
	textAt := start.Add(450 * time.Millisecond)
	endAt := start.Add(900 * time.Millisecond)

	clock.begin("", start)
	clock.thinking("", thinkAt)
	clock.thinking("", thinkAt.Add(50*time.Millisecond))
	clock.text("", textAt)
	clock.text("", textAt.Add(50*time.Millisecond))

	resp := clock.respond(ModelResponse{Model: "local/qwen"}, endAt)
	if !resp.StartedAt.Equal(start) {
		t.Fatalf("StartedAt = %v, want %v", resp.StartedAt, start)
	}
	if !resp.FirstItemAt.Equal(thinkAt) {
		t.Fatalf("FirstItemAt = %v, want %v", resp.FirstItemAt, thinkAt)
	}
	if !resp.FirstThinkingAt.Equal(thinkAt) {
		t.Fatalf("FirstThinkingAt = %v, want %v", resp.FirstThinkingAt, thinkAt)
	}
	if !resp.FirstTextAt.Equal(textAt) {
		t.Fatalf("FirstTextAt = %v, want %v", resp.FirstTextAt, textAt)
	}

	// Next request starts clean at endAt with only visible text.
	textOnlyAt := endAt.Add(80 * time.Millisecond)
	nextEnd := endAt.Add(200 * time.Millisecond)
	clock.text("", textOnlyAt)
	resp2 := clock.respond(ModelResponse{Model: "local/qwen"}, nextEnd)
	if !resp2.FirstThinkingAt.IsZero() {
		t.Fatalf("expected zero FirstThinkingAt on text-only response, got %v", resp2.FirstThinkingAt)
	}
	if !resp2.FirstTextAt.Equal(textOnlyAt) || !resp2.FirstItemAt.Equal(textOnlyAt) {
		t.Fatalf("resp2 = %+v, want FirstItemAt == FirstTextAt == %v", resp2, textOnlyAt)
	}
}

func TestPiEventsTrackThinkingAndVisibleTextTTFT(t *testing.T) {
	turn := &piTurn{
		events:      make(chan Event, 32),
		requests:    newModelRequestClock(GranularityDelta),
		runCtx:      t.Context(),
		piTurnState: piTurnState{usage: map[string]TokenCount{}},
	}
	start := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	thinkAt := start.Add(100 * time.Millisecond)
	textAt := start.Add(350 * time.Millisecond)
	endAt := start.Add(700 * time.Millisecond)
	turn.requests.begin("", start)

	turn.apply(piEventFrame{
		Type: "message_update",
		AssistantMessageEvent: &struct {
			Type     string `json:"type"`
			Delta    string `json:"delta"`
			Content  string `json:"content"`
			ID       string `json:"id"`
			ToolName string `json:"toolName"`
		}{Type: "thinking_delta", Delta: "Let me check..."},
	}, thinkAt)
	turn.apply(piEventFrame{
		Type: "message_update",
		AssistantMessageEvent: &struct {
			Type     string `json:"type"`
			Delta    string `json:"delta"`
			Content  string `json:"content"`
			ID       string `json:"id"`
			ToolName string `json:"toolName"`
		}{Type: "text_delta", Delta: "Hello!"},
	}, textAt)

	msgJSON, _ := json.Marshal(piWireMessage{
		Role:     "assistant",
		Provider: "localmodels-direct",
		Model:    "qwen3-4b",
		Usage:    &piWireUsage{Input: 100, Output: 24, Reasoning: 12},
	})
	turn.apply(piEventFrame{Type: "message_end", Message: msgJSON}, endAt)
	close(turn.events)

	var events []Event
	for ev := range turn.events {
		events = append(events, ev)
	}
	responses := modelResponses(events)
	if len(responses) != 1 {
		t.Fatalf("responses = %d, want 1", len(responses))
	}
	resp := responses[0]
	if !resp.FirstThinkingAt.Equal(thinkAt) || !resp.FirstTextAt.Equal(textAt) || !resp.FirstItemAt.Equal(thinkAt) {
		t.Fatalf("Pi TTFT split = %+v, want think=%v text=%v", resp, thinkAt, textAt)
	}
}

func TestClaudeNoteMessageSplitsThinkingAndTextBlocks(t *testing.T) {
	turn := &claudeTurn{
		events:    make(chan Event, 16),
		runCtx:    t.Context(),
		usage:     map[string]TokenCount{},
		lastUsage: map[string]TokenCount{},
		pending:   map[string]*claudePendingResponse{},
		requests:  newModelRequestClock(GranularityBlock),
	}
	start := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	thinkAt := start.Add(150 * time.Millisecond)
	textAt := start.Add(500 * time.Millisecond)
	turn.requests.begin("", start)

	turn.noteMessage("", claudeMessage{
		ID:      "msg-1",
		Model:   "claude-sonnet-4-5",
		Content: []claudeBlock{{Type: "thinking", Text: "reasoning"}},
		Usage:   &claudeTokenTally{InputTokens: 200, OutputTokens: 10},
	}, thinkAt)
	turn.noteMessage("", claudeMessage{
		ID:      "msg-1",
		Model:   "claude-sonnet-4-5",
		Content: []claudeBlock{{Type: "text", Text: "answer"}},
		Usage:   &claudeTokenTally{InputTokens: 200, OutputTokens: 30},
	}, textAt)
	turn.flushResponses()
	close(turn.events)

	var events []Event
	for ev := range turn.events {
		events = append(events, ev)
	}
	responses := modelResponses(events)
	if len(responses) != 1 {
		t.Fatalf("responses = %d, want 1", len(responses))
	}
	resp := responses[0]
	if !resp.FirstThinkingAt.Equal(thinkAt) || !resp.FirstTextAt.Equal(textAt) || !resp.FirstItemAt.Equal(thinkAt) {
		t.Fatalf("Claude TTFT split = %+v, want think=%v text=%v", resp, thinkAt, textAt)
	}
}

func TestAntigravityAndCodexSplitThinkingAndText(t *testing.T) {
	t.Run("antigravity", func(t *testing.T) {
		turn := &antigravityTurn{
			events:    make(chan Event, 16),
			runCtx:    t.Context(),
			requests:  newModelRequestClock(GranularityDelta),
			prompting: true,
			tools:     map[string]BackgroundTool{},
		}
		start := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
		turn.requests.begin("", start)

		thoughtAt := start.Add(80 * time.Millisecond)
		textAt := start.Add(220 * time.Millisecond)
		turn.update(json.RawMessage(`{"update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"thinking"}}}`), thoughtAt)
		turn.update(json.RawMessage(`{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"visible"}}}`), textAt)

		resp := turn.requests.respond(ModelResponse{Model: "gemini-2.5-pro"}, start.Add(400*time.Millisecond))
		if !resp.FirstThinkingAt.Equal(thoughtAt) || !resp.FirstTextAt.Equal(textAt) || !resp.FirstItemAt.Equal(thoughtAt) {
			t.Fatalf("Antigravity TTFT split = %+v", resp)
		}
	})

	t.Run("codex", func(t *testing.T) {
		op := &codexOperation{requests: newModelRequestClock(GranularityItem)}
		start := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
		thinkAt := start.Add(90 * time.Millisecond)
		textAt := start.Add(300 * time.Millisecond)
		op.requests.begin("", start)
		op.noteModelOutput("item/reasoning/summaryTextDelta", "", thinkAt)
		op.noteModelOutput("item/agentMessage/delta", "", textAt)

		resp := op.requests.respond(ModelResponse{Model: "gpt-5"}, start.Add(500*time.Millisecond))
		if !resp.FirstThinkingAt.Equal(thinkAt) || !resp.FirstTextAt.Equal(textAt) || !resp.FirstItemAt.Equal(thinkAt) {
			t.Fatalf("Codex TTFT split = %+v", resp)
		}
	})
}
