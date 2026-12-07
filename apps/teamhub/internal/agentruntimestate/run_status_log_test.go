package agentruntimestate

import (
	"encoding/json"
	"testing"

	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func TestOutputsAndTheStoppedEventCloseTheirSegment(t *testing.T) {
	for _, test := range []struct {
		eventType string
		payload   string
		closes    bool
	}{
		{"presentation.output_created", `{"type":"presentation.output_created"}`, true},
		{"status.changed", `{"type":"status.changed","status":"stopped","outcome":"completed"}`, true},
		{"status.changed", `{"type":"status.changed","status":"working"}`, false},
		{"status.changed", `{"type":"status.changed","status":"queued"}`, false},
		{"status.changed", `{"type":"status.changed","status":"waiting_background"}`, false},
		{"activity.finished", `{"type":"activity.finished","activity_id":"a","outcome":"succeeded"}`, false},
		{"plan.updated", `{"type":"plan.updated","steps":[]}`, false},
	} {
		if got := closesSegment(test.eventType, json.RawMessage(test.payload)); got != test.closes {
			t.Fatalf("%s %s closes=%t want %t", test.eventType, test.payload, got, test.closes)
		}
	}
}

func TestPublicRunStatusShowsUnfinishedRunsAsActive(t *testing.T) {
	for status, want := range map[string]httpapi.RoomRunStatusState{
		"queued": httpapi.RoomRunStatusStateActive, "running": httpapi.RoomRunStatusStateActive,
		"succeeded": httpapi.RoomRunStatusStateCompleted,
		"failed":    httpapi.RoomRunStatusStateAborted, "canceled": httpapi.RoomRunStatusStateAborted,
	} {
		if got := PublicRunStatus(status); got != want {
			t.Fatalf("%s -> %s, want %s", status, got, want)
		}
	}
}

func TestSegmentIDsAreStablePerRunAndOrdinal(t *testing.T) {
	first, again, second := deriveSegmentID("run-1", 1), deriveSegmentID("run-1", 1), deriveSegmentID("run-1", 2)
	if first != again || first == second || first == deriveSegmentID("run-2", 1) {
		t.Fatalf("segment IDs %s %s %s", first, again, second)
	}
}

func TestNormalizeOfferedPresentationEventLoadingLocalModelStage(t *testing.T) {
	normalized, err := normalizeOfferedPresentationEvent(json.RawMessage(`{"type":"status.changed","status":"queued","stage":"loading_local_model"}`))
	if err != nil {
		t.Fatalf("valid loading_local_model status rejected: %v", err)
	}
	if normalized.EventType != "status.changed" {
		t.Fatalf("event type = %q", normalized.EventType)
	}
	var payload map[string]any
	if err := json.Unmarshal(normalized.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["status"] != "queued" || payload["stage"] != "loading_local_model" {
		t.Fatalf("normalized payload = %v", payload)
	}

	for _, invalid := range []string{
		`{"type":"status.changed","status":"working","stage":"loading_local_model"}`,
		`{"type":"status.changed","status":"queued","stage":"unknown_stage"}`,
	} {
		if _, err := normalizeOfferedPresentationEvent(json.RawMessage(invalid)); err == nil {
			t.Errorf("invalid event accepted: %s", invalid)
		}
	}
}

func TestRoomRunStatusIncludesVisibilityAndActiveQueueAhead(t *testing.T) {
	ahead := int32(3)
	for _, tc := range []struct {
		name           string
		runStatus      string
		visibilityKind string
		wantQueueAhead bool
	}{
		{name: "task_queued", runStatus: "queued", visibilityKind: "", wantQueueAhead: true},
		{name: "task_running", runStatus: "running", visibilityKind: "", wantQueueAhead: true},
		{name: "starting_queued", runStatus: "queued", visibilityKind: string(httpapi.Starting), wantQueueAhead: true},
		{name: "starting_running", runStatus: "running", visibilityKind: string(httpapi.Starting), wantQueueAhead: true},
		{name: "foreground_running_yielded", runStatus: "running", visibilityKind: string(httpapi.Foreground), wantQueueAhead: true},
		{name: "background_callback", runStatus: "queued", visibilityKind: string(httpapi.BackgroundCallback), wantQueueAhead: false},
		{name: "background_check", runStatus: "queued", visibilityKind: string(httpapi.BackgroundCheck), wantQueueAhead: false},
		{name: "background_proactive", runStatus: "queued", visibilityKind: string(httpapi.BackgroundProactive), wantQueueAhead: false},
		{name: "background_routine", runStatus: "queued", visibilityKind: string(httpapi.BackgroundRoutine), wantQueueAhead: false},
	} {
		status := RoomRunStatus(RoomRunStatusFields{
			RunID: "run-1", RoomID: "room-1", RunStatus: tc.runStatus,
			AgentActorID: "actor-1", AgentKind: "agent", AgentDisplayName: "Codex",
			VisibilityKind: tc.visibilityKind, QueueAhead: &ahead, VisibilityTitle: "Voxel pelican",
		})
		if tc.visibilityKind == "" {
			if status.VisibilityKind != nil {
				t.Fatalf("%s unexpectedly set visibility_kind=%v", tc.name, *status.VisibilityKind)
			}
		} else if status.VisibilityKind == nil || string(*status.VisibilityKind) != tc.visibilityKind {
			t.Fatalf("%s visibility_kind=%v, want %q", tc.name, status.VisibilityKind, tc.visibilityKind)
		}
		if tc.wantQueueAhead {
			if status.QueueAhead == nil || *status.QueueAhead != 3 {
				t.Fatalf("%s omitted queue_ahead: %v", tc.name, status.QueueAhead)
			}
		} else if status.QueueAhead != nil {
			t.Fatalf("%s unexpectedly carried queue_ahead=%d", tc.name, *status.QueueAhead)
		}
		if status.VisibilityTitle == nil || *status.VisibilityTitle != "Voxel pelican" {
			t.Fatalf("%s visibility_title=%v", tc.name, status.VisibilityTitle)
		}
	}

	for _, runStatus := range []string{"succeeded", "failed", "canceled"} {
		for _, kind := range []string{"", string(httpapi.Starting), string(httpapi.Foreground)} {
			terminal := RoomRunStatus(RoomRunStatusFields{
				RunID: "run-1", RoomID: "room-1", RunStatus: runStatus,
				AgentActorID: "actor-1", AgentKind: "agent", AgentDisplayName: "Codex",
				VisibilityKind: kind, QueueAhead: &ahead,
			})
			if terminal.QueueAhead != nil {
				t.Fatalf("terminal status=%s kind=%q kept queue_ahead=%d", runStatus, kind, *terminal.QueueAhead)
			}
		}
	}
}

func TestRoomRunStatusMarksQueuedRunsOnlyWhileQueued(t *testing.T) {
	queued := RoomRunStatus(RoomRunStatusFields{
		RunID: "run-queued", RoomID: "room-1", RunStatus: "queued",
		AgentActorID: "actor-1", AgentKind: "agent", AgentDisplayName: "Codex",
	})
	if queued.Queued == nil || !*queued.Queued {
		t.Fatalf("queued run status Queued=%v, want true", queued.Queued)
	}

	for _, status := range []string{"running", "succeeded", "failed", "canceled"} {
		got := RoomRunStatus(RoomRunStatusFields{
			RunID: "run-" + status, RoomID: "room-1", RunStatus: status,
			AgentActorID: "actor-1", AgentKind: "agent", AgentDisplayName: "Codex",
		})
		if got.Queued != nil {
			t.Fatalf("status=%s unexpectedly set Queued=%t", status, *got.Queued)
		}
	}
}

func TestNormalizeOfferedQueuedStatusWithQueueAhead(t *testing.T) {
	if _, err := normalizeOfferedPresentationEvent(json.RawMessage(`{"type":"status.changed","status":"queued","queue_ahead":2}`)); err != nil {
		t.Fatalf("expected queued status with queue_ahead=2 to normalize: %v", err)
	}
	if _, err := normalizeOfferedPresentationEvent(json.RawMessage(`{"type":"status.changed","status":"queued","queue_ahead":0}`)); err != nil {
		t.Fatalf("expected queued status with queue_ahead=0 to normalize: %v", err)
	}
	for _, invalid := range []string{
		`{"type":"status.changed","status":"queued","queue_ahead":-1}`,
		`{"type":"status.changed","status":"working","queue_ahead":1}`,
		`{"type":"status.changed","status":"thinking","queue_ahead":0}`,
	} {
		if _, err := normalizeOfferedPresentationEvent(json.RawMessage(invalid)); err == nil {
			t.Fatalf("expected %s to fail validation", invalid)
		}
	}
}
