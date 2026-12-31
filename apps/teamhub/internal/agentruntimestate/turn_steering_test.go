package agentruntimestate

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

func TestSteeringCapability(t *testing.T) {
	for _, tc := range []struct{ runtime, version, phase, mode, reason string }{
		{"codex", "0.166.0", "working", "immediate", ""},
		{"codex", "codex-cli 0.171.0", "working", "immediate", ""},
		{"codex", "codex-cli v0.166.0-alpha.2", "working", "unavailable", "unsupported_version"},
		{"codex", "0.165.0 (0.171.0)", "working", "unavailable", "unsupported_version"},
		{"pi", "fixture 1.2.0+build", "working", "immediate", ""},
		{"claude", "2.1.326 (Claude Code)", "thinking", "next_tool_boundary", ""},
		{"antigravity", "1.5.20-6722198040346624", "working", "tool_boundary", ""},
		{"antigravity", "1.5.12-1234", "working", "unavailable", "unsupported_version"},
		{"codex", "0.165.9", "working", "unavailable", "unsupported_version"},
		{"codex", "0.166.0", "queued", "unavailable", "turn_not_ready"},
		{"pi", "1.2.0", "thinking", "immediate", ""},
		{"pi", "1.1.99", "working", "unavailable", "unsupported_version"},
		{"antigravity", "1.5.12", "working", "tool_boundary", ""},
		{"antigravity", "1.5.12", "waiting_background", "background_wake", ""},
		{"antigravity", "1.5.11", "working", "unavailable", "unsupported_version"},
		{"claude", "2.1.282", "thinking", "next_tool_boundary", ""},
		{"claude", "2.1.281", "thinking", "unavailable", "unsupported_version"},
		{"acp", "10.0.0", "working", "unavailable", "unsupported_runtime"},
		{"pi", "1.2.0", "offline", "unavailable", "computer_offline"},
	} {
		facts := store.ListRoomSteeringFactsRow{RuntimeType: pgtype.Text{String: tc.runtime, Valid: true}, Online: tc.phase != "offline", Phase: tc.phase,
			Diagnostics: []byte(fmt.Sprintf(`[{"type":%q,"version":%q,"status":"ready"}]`, tc.runtime, tc.version))}
		got := steeringCapability(facts)
		if string(got.Mode) != tc.mode || (got.Reason == nil) != (tc.reason == "") || got.Reason != nil && *got.Reason != tc.reason {
			t.Errorf("%+v: %+v", tc, got)
		}
	}
}
