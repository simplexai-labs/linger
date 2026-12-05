package native

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func newZCodeProjectionTestTurn() *zcodeTurn {
	return &zcodeTurn{
		runCtx:           context.Background(),
		events:           make(chan Event, 32),
		rows:             map[int64]zcodeRow{},
		emittedText:      map[string]int64{},
		emittedReasoning: map[string]int64{},
		emittedTools:     map[string]zcodeToolProjection{},
		requests:         newModelRequestClock(GranularityDelta),
	}
}

func TestZCodeProjectedTextUsesRuneWatermarkOnce(t *testing.T) {
	turn := newZCodeProjectionTestTurn()
	turn.projectRow(zcodeRow{Kind: "assistantText", AssistantResponseID: "message-1", Text: "Hello"})
	turn.projectRow(zcodeRow{Kind: "assistantText", AssistantResponseID: "message-1", Text: "Hello world"})
	turn.projectRow(zcodeRow{Kind: "assistantText", AssistantResponseID: "message-1", Text: "Hello world!"})
	if got := turn.output.String(); got != "Hello world!" {
		t.Fatalf("output = %q, want Hello world!", got)
	}
	if got := turn.emittedText["message-1"]; got != 12 {
		t.Fatalf("emittedText = %d, want 12 runes", got)
	}
}

func TestZCodeHistoricalTurnHeaderDoesNotFinishCurrentTurn(t *testing.T) {
	turn := newZCodeProjectionTestTurn()
	turn.currentTurnID = "turn-2"
	historical := zcodeRow{Kind: "turnHeader", State: "completedSuccess"}
	historical.TurnID = "turn-1"
	turn.projectRow(historical)
	if turn.terminal {
		t.Fatal("historical turn header finished the current turn")
	}
	current := zcodeRow{Kind: "turnHeader", State: "completedSuccess"}
	current.TurnID = "turn-2"
	turn.projectRow(current)
	if !turn.terminal {
		t.Fatal("current turn header did not finish the turn")
	}
}

func TestZCodeFailedTurnHeaderMarksFailure(t *testing.T) {
	turn := newZCodeProjectionTestTurn()
	turn.currentTurnID = "turn-1"
	turn.sawActivity = true
	row := zcodeRow{Kind: "turnHeader", State: "failed"}
	row.TurnID = "turn-1"
	row.Error = &struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{Code: "model_error", Message: "model request failed"}
	turn.projectRow(row)
	if !turn.terminal || turn.terminalStatus != statusFailed || turn.terminalError != "model request failed" {
		t.Fatalf("failed turn header = terminal:%v status:%q error:%q", turn.terminal, turn.terminalStatus, turn.terminalError)
	}
}

func TestZCodeInterruptedTurnHeaderMarksAborted(t *testing.T) {
	turn := newZCodeProjectionTestTurn()
	turn.currentTurnID = "turn-1"
	turn.sawActivity = true
	row := zcodeRow{Kind: "turnHeader", State: "completedInterrupted"}
	row.TurnID = "turn-1"
	turn.projectRow(row)
	if !turn.terminal || turn.terminalStatus != statusAborted {
		t.Fatalf("interrupted turn header = terminal:%v status:%q", turn.terminal, turn.terminalStatus)
	}
}

func TestZCodeEmptyTurnIDHeaderDoesNotFinishTurn(t *testing.T) {
	for _, state := range []string{"completedSuccess", "failed", "completedInterrupted"} {
		t.Run(state, func(t *testing.T) {
			turn := newZCodeProjectionTestTurn()
			turn.projectRow(zcodeRow{Kind: "turnHeader", State: state})
			if turn.terminal || turn.terminalStatus != "" {
				t.Fatalf("empty turn header = terminal:%v status:%q", turn.terminal, turn.terminalStatus)
			}
		})
	}
}

func TestZCodeStatePatchPreservesRevision(t *testing.T) {
	state := zcodeProjectionState{}
	state.applyPatch(json.RawMessage(`{"revision":17,"currentTurnId":"turn-2","status":"running"}`))
	if state.snapshot == nil || state.snapshot.Runtime.StateRevision != 17 {
		t.Fatalf("snapshot = %+v, want revision 17", state.snapshot)
	}
	if state.snapshot.Projection.CurrentTurnID != "turn-2" {
		t.Fatalf("currentTurnId = %q, want turn-2", state.snapshot.Projection.CurrentTurnID)
	}
}

func TestZCodeConversationSnapshotPreservesWatermarksAndRevision(t *testing.T) {
	turn := newZCodeProjectionTestTurn()
	turn.sessionID = "session-1"
	turn.projectionReady = true
	turn.revision = 9
	turn.emittedText["message-1"] = 5
	frame := zcodeConversationFrame{Topic: "conversation/session-1"}
	frame.Payload.Kind = "snapshot"
	frame.Payload.Snapshot = &zcodeSnapshot{}
	frame.Payload.Snapshot.Projection.Rows = []zcodeRow{{Kind: "assistantText", AssistantResponseID: "message-1", Text: "Hello"}}
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	if err := turn.handleConversationFrame(raw); err != nil {
		t.Fatal(err)
	}
	if turn.revision != 9 {
		t.Fatalf("revision = %d, want 9", turn.revision)
	}
	if got := turn.output.String(); got != "" {
		t.Fatalf("snapshot replayed emitted text: %q", got)
	}
}

func TestZCodeWorkspaceValidateDefaultsKeyInPlace(t *testing.T) {
	workspace := zcodeWorkspace{WorkspacePath: "/workspace"}
	if err := workspace.validate(); err != nil {
		t.Fatal(err)
	}
	if workspace.WorkspaceKey != workspace.WorkspacePath {
		t.Fatalf("workspace key = %q, want %q", workspace.WorkspaceKey, workspace.WorkspacePath)
	}
}

func TestZCodeMessageProjectionIgnoresUsersAndDuplicateFullText(t *testing.T) {
	turn := newZCodeProjectionTestTurn()
	userMessage := zcodeMessage{}
	userMessage.Info.MessageID = "user-1"
	userMessage.Info.Role = "user"
	userMessage.Parts = []zcodeMessagePart{{Type: "text", MessageID: "user-1", Text: "private prompt"}}
	payload, err := json.Marshal(map[string]any{"message": userMessage})
	if err != nil {
		t.Fatal(err)
	}
	turn.applyMessageEvent(zcodeEvent{Type: "message.upserted", Payload: payload}, time.Now())
	if got := turn.output.String(); got != "" || turn.sawActivity {
		t.Fatalf("user message became assistant output: %q, activity=%v", got, turn.sawActivity)
	}

	assistantMessage := zcodeMessage{}
	assistantMessage.Info.MessageID = "assistant-1"
	assistantMessage.Info.Role = "assistant"
	assistantMessage.Parts = []zcodeMessagePart{{Type: "text", MessageID: "assistant-1", Text: "Hello"}}
	payload, err = json.Marshal(map[string]any{"message": assistantMessage})
	if err != nil {
		t.Fatal(err)
	}
	event := zcodeEvent{Type: "message.upserted", Payload: payload}
	turn.applyMessageEvent(event, time.Now())
	turn.applyMessageEvent(event, time.Now())
	if got := turn.output.String(); got != "Hello" {
		t.Fatalf("duplicate full text output = %q, want Hello", got)
	}

	turn.appendText(" world", "assistant-1", time.Now())
	turn.applyPart(zcodeMessagePart{Type: "text", MessageID: "assistant-1", Text: "Hello world"}, time.Now())
	if got := turn.output.String(); got != "Hello world" {
		t.Fatalf("full-text suffix output = %q, want Hello world", got)
	}
}
