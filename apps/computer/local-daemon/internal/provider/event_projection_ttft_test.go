package provider

import (
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

func TestModelRespondedProjectsThinkingAndTextTimestamps(t *testing.T) {
	start := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	thinkAt := start.Add(110 * time.Millisecond)
	textAt := start.Add(340 * time.Millisecond)
	respondedAt := start.Add(800 * time.Millisecond)

	ev := modelResponded(native.ModelResponse{
		Model:           "localmodels-direct/qwen3-4b",
		StartedAt:       start,
		FirstItemAt:     thinkAt,
		FirstThinkingAt: thinkAt,
		FirstTextAt:     textAt,
		Granularity:     native.GranularityDelta,
		Usage:           native.TokenCount{Input: 100, Output: 40, Reasoning: 15},
	}, respondedAt)

	if ev["first_thinking_at_unix_ms"] != thinkAt.UnixMilli() {
		t.Fatalf("first_thinking_at_unix_ms = %v, want %d", ev["first_thinking_at_unix_ms"], thinkAt.UnixMilli())
	}
	if ev["first_text_at_unix_ms"] != textAt.UnixMilli() {
		t.Fatalf("first_text_at_unix_ms = %v, want %d", ev["first_text_at_unix_ms"], textAt.UnixMilli())
	}

	// Zero thinking/text timestamps must be omitted.
	omitted := modelResponded(native.ModelResponse{
		Model:       "gpt-5",
		StartedAt:   start,
		Granularity: native.GranularityItem,
		Usage:       native.TokenCount{Input: 10, Output: 5},
	}, respondedAt)
	if _, ok := omitted["first_thinking_at_unix_ms"]; ok {
		t.Fatalf("unexpected first_thinking_at_unix_ms: %+v", omitted)
	}
	if _, ok := omitted["first_text_at_unix_ms"]; ok {
		t.Fatalf("unexpected first_text_at_unix_ms: %+v", omitted)
	}
}
