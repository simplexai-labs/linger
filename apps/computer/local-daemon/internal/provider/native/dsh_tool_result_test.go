package native

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestDSHRenderedExitCodeOnlyAppliesToCommandTools(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		title  string
		kind   string
		status string
	}{
		{name: "read output is not a command status", title: "read", kind: "read", status: "completed"},
		{name: "command renderer carries status", title: "pwsh", kind: "execute", status: "failed"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			turn := &dshTurn{
				runCtx: context.Background(), events: make(chan Event, 4), requests: newModelRequestClock(GranularityDelta),
				tools: map[string]BackgroundTool{"call-1": {CallID: "call-1"}},
			}
			rawOutput, err := json.Marshal("fixture output\n[exit code: 1]")
			if err != nil {
				t.Fatal(err)
			}
			turn.toolResult(dshACPSessionUpdate{
				SessionUpdate: "tool_call_update", ToolCallID: "call-1", Title: testCase.title,
				Kind: testCase.kind, Status: "completed", RawOutput: rawOutput,
			}, time.Now())
			event := <-turn.events
			if event.Status != testCase.status {
				t.Fatalf("tool status = %q, want %q", event.Status, testCase.status)
			}
		})
	}
}
