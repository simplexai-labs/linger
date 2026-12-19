package agentroomhandoff

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestLiveProgressIsOptIn(t *testing.T) {
	now := time.Unix(0, 0)
	const instruction = "Ask both Agents to check the proposal."
	defaultText, err := handoffText("handoff_1", "direct_1", "room_1", instruction, "human_1", now, false)
	if err != nil {
		t.Fatal(err)
	}
	progressText, err := handoffText("handoff_1", "direct_1", "room_1", instruction, "human_1", now, true)
	if err != nil {
		t.Fatal(err)
	}
	const command = "teamhub message direct --handoff handoff_1 --handoff-state working"
	if strings.Contains(defaultText, command) || strings.Count(progressText, command) != 1 {
		t.Fatalf("working report is not opt-in: default=%q progress=%q", defaultText, progressText)
	}
	for _, phrase := range []string{"first verified partial", "work is still underway", "one short private update", "normal completed report"} {
		if !strings.Contains(progressText, phrase) {
			t.Errorf("opt-in instruction does not contain %q", phrase)
		}
	}
	for _, text := range []string{defaultText, progressText} {
		line, _, _ := strings.Cut(text, "\n")
		var envelope struct {
			Instruction string `json:"instruction"`
		}
		err := json.Unmarshal([]byte(strings.TrimPrefix(line, " Room handoff=")), &envelope)
		if err != nil || envelope.Instruction != instruction {
			t.Fatalf("original instruction changed: %q, %v", envelope.Instruction, err)
		}
	}
}

func TestLiveProgressPreservesExistingHandoffReceipts(t *testing.T) {
	input := Input{RoomID: "room_1", Instruction: "  Read this  "}
	old := sha256.Sum256([]byte("room_1\x00Read this"))
	if got := handoffRequestHash(input); got != old {
		t.Fatalf("legacy hash = %x, want %x", got, old)
	}
	input.ReportProgress = true
	optIn := handoffRequestHash(input)
	if optIn == old || optIn != handoffRequestHash(input) {
		t.Fatal("progress opt-in does not have a distinct stable hash")
	}
	input.HandoffID = "handoff_1"
	wantContinuation := sha256.Sum256([]byte("room_1\x00Read this\x00handoff_1"))
	if got := handoffRequestHash(input); got != wantContinuation {
		t.Fatalf("continuation hash = %x, want %x", got, wantContinuation)
	}
}
