package daemon

import (
	"encoding/json"
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/protocol"
	wire "github.com/simplexai-labs/linger/contracts-go/runnergateway"
)

func TestStripLocalModelsLifecycle(t *testing.T) {
	u64 := func(v uint64) *uint64 { return &v }
	boolPtr := func(v bool) *bool { return &v }

	orig := wire.LocalModelsSnapshot{
		Available: true,
		Models: []wire.LocalModel{
			{
				ID:                   "qwen3-4b:Q4_K_M",
				State:                "loaded",
				LoadedAt:             "2026-12-02T10:00:00Z",
				UptimeS:              u64(120),
				LoadDurationMs:       u64(3200),
				LoadBreakdownMs:      &wire.LocalModelLoadBreakdown{EngineLoadMs: u64(2500), ConcurrencyProbeMs: u64(400)},
				ColdLoad:             boolPtr(true),
				LastUsedAt:           "2026-12-02T10:01:00Z",
				IdleUnloadSeconds:    u64(900),
				IdleRemainingSeconds: u64(840),
				ActiveLeases:         u64(1),
				LastUnloadReason:     "idle_timeout",
				ConcurrencyProbe: &wire.LocalModelConcurrencyProbe{
					ConfiguredConcurrency: u64(4),
					DetectedConcurrency:   u64(2),
					ProbedAt:              "2026-12-02T10:00:05Z",
					BaselineMs:            u64(180),
				},
			},
		},
	}

	stripped := stripLocalModelsLifecycle(orig)
	got := stripped.Models[0]
	if got.LoadedAt != "" || got.UptimeS != nil || got.LoadDurationMs != nil || got.LoadBreakdownMs != nil ||
		got.ColdLoad != nil || got.LastUsedAt != "" || got.IdleUnloadSeconds != nil || got.IdleRemainingSeconds != nil ||
		got.ActiveLeases != nil || got.LastUnloadReason != "" || got.ConcurrencyProbe != nil {
		t.Fatalf("expected all lifecycle fields stripped, got %+v", got)
	}
	// Original slice must not be mutated.
	if orig.Models[0].LoadedAt == "" || orig.Models[0].LoadDurationMs == nil || orig.Models[0].ConcurrencyProbe == nil {
		t.Fatalf("stripLocalModelsLifecycle mutated caller snapshot: %+v", orig.Models[0])
	}
}

func TestStripUnsupportedModelRespondedFields(t *testing.T) {
	raw := json.RawMessage(`{"type":"model.responded","started_at_unix_ms":1000,"first_item_at_unix_ms":1100,"first_thinking_at_unix_ms":1100,"first_text_at_unix_ms":1350,"responded_at_unix_ms":1800,"granularity":"delta","usage":{"input":10,"cache_read":0,"cache_write":0,"output":20}}`)
	ev := protocol.Event{
		Type:    protocol.EventOperationEvent,
		Payload: raw,
	}

	// When supported, payload stays unchanged.
	kept := stripUnsupportedModelRespondedFields(ev, true)
	var keptMap map[string]any
	if err := json.Unmarshal(kept.Payload, &keptMap); err != nil {
		t.Fatal(err)
	}
	if keptMap["first_thinking_at_unix_ms"] == nil || keptMap["first_text_at_unix_ms"] == nil {
		t.Fatalf("expected TTFT split fields preserved when enabled, got %+v", keptMap)
	}

	// When unsupported, thinking/text fields are removed while preserving core fields.
	stripped := stripUnsupportedModelRespondedFields(ev, false)
	var strippedMap map[string]any
	if err := json.Unmarshal(stripped.Payload, &strippedMap); err != nil {
		t.Fatal(err)
	}
	if _, ok := strippedMap["first_thinking_at_unix_ms"]; ok {
		t.Fatalf("expected first_thinking_at_unix_ms stripped, got %+v", strippedMap)
	}
	if _, ok := strippedMap["first_text_at_unix_ms"]; ok {
		t.Fatalf("expected first_text_at_unix_ms stripped, got %+v", strippedMap)
	}
	if strippedMap["first_item_at_unix_ms"] == nil {
		t.Fatalf("expected first_item_at_unix_ms preserved, got %+v", strippedMap)
	}
}
