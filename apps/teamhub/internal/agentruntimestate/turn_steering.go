package agentruntimestate

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

// RoomSteering resolves current, non-canceling Meta Runs from Computer heartbeats.
func RoomSteering(ctx context.Context, q *store.Queries, roomID string) (map[string]httpapi.TurnSteering, error) {
	rows, err := q.ListRoomSteeringFacts(ctx, roomID)
	if err != nil {
		return nil, err
	}
	result := make(map[string]httpapi.TurnSteering, len(rows))
	for _, row := range rows {
		result[row.RunID] = steeringCapability(row)
	}
	return result, nil
}

// The Computer reports the whole CLI version line. Like the native provider,
// compare its first numeric triple and reject prereleases of the minimum.
var runtimeVersion = regexp.MustCompile(`([0-9]+)\.([0-9]+)\.([0-9]+)(-?)`)

func steeringCapability(row store.ListRoomSteeringFactsRow) httpapi.TurnSteering {
	unavailable := func(reason string) httpapi.TurnSteering {
		return httpapi.TurnSteering{Mode: "unavailable", Reason: &reason}
	}
	if !row.Online {
		return unavailable("computer_offline")
	}
	if row.Phase == "queued" || row.Phase == "stopped" || row.Phase == "" && row.Visibility == "starting" {
		return unavailable("turn_not_ready")
	}
	var version [3]uint64
	var mode httpapi.TurnSteeringMode
	switch row.RuntimeType.String {
	case "codex":
		version, mode = [3]uint64{0, 166, 0}, "immediate"
	case "pi":
		version, mode = [3]uint64{1, 2, 0}, "immediate"
	case "antigravity":
		version, mode = [3]uint64{1, 5, 12}, "tool_boundary"
		if row.Phase == "waiting_background" {
			mode = "background_wake"
		}
	case "claude":
		version, mode = [3]uint64{2, 1, 282}, "next_tool_boundary"
	default:
		return unavailable("unsupported_runtime")
	}
	var diagnostics []struct{ Type, Status, Version string }
	raw, err := ActiveLocalRuntimeDiagnostics(row.Diagnostics)
	if err == nil && json.Unmarshal(raw, &diagnostics) == nil {
		for _, d := range diagnostics {
			if d.Type != row.RuntimeType.String || d.Status != "ready" {
				continue
			}
			parts := runtimeVersion.FindStringSubmatch(d.Version)
			var actual [3]uint64
			if parts == nil {
				return unavailable("unsupported_version")
			}
			for i, p := range parts[1:4] {
				n, err := strconv.ParseUint(p, 10, 64)
				if err != nil {
					return unavailable("unsupported_version")
				}
				actual[i] = n
			}
			if slices.Compare(actual[:], version[:]) < 0 || (actual == version && parts[4] == "-") {
				return unavailable("unsupported_version")
			}
			return httpapi.TurnSteering{Mode: mode}
		}
	}
	return unavailable("runtime_not_ready")
}
