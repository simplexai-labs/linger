package native

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestDSHRenderedExitCode(t *testing.T) {
	for _, testCase := range []struct {
		output string
		want   int
	}{
		{output: "(no output)\n[exit code: 3221225794]", want: 3221225794},
		{output: "error detail\r\n[exit code: 1]\r\n", want: 1},
		{output: "[exit code: 0]", want: 0},
		{output: "[exit code: -1]", want: 0},
		{output: "[exit code: invalid]", want: 0},
		{output: "user text\n[exit code: 7] is an example", want: 0},
		{output: "prefix [exit code: 7]", want: 0},
		{output: "ordinary tool output", want: 0},
	} {
		if got := dshRenderedExitCode(testCase.output); got != testCase.want {
			t.Fatalf("dshRenderedExitCode(%q) = %d, want %d", testCase.output, got, testCase.want)
		}
	}
}

func TestDSHToolResultMarksRenderedNonzeroExitFailed(t *testing.T) {
	var events []Event
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	turn := &dshTurn{
		events:   make(chan Event, 1),
		runCtx:   runCtx,
		tools:    map[string]BackgroundTool{"call-1": {CallID: "call-1", ToolName: "pwsh"}},
		requests: newModelRequestClock(GranularityBlock),
	}
	content, err := json.Marshal([]any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "(no output)\n[exit code: 3221225794]"}}})
	if err != nil {
		t.Fatal(err)
	}
	turn.toolResult(dshACPSessionUpdate{
		ToolCallID: "call-1", Status: "completed", Content: content,
	}, time.Now())
	events = append(events, <-turn.events)
	if len(events) != 1 || events[0].Status != "failed" {
		t.Fatalf("tool events = %+v", events)
	}
}
