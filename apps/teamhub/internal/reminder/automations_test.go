package reminder

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

func TestAutomationCapabilities(t *testing.T) {
	matrix := capabilities()
	if len(matrix) != 3 || matrix[0].Tier != "P0" || matrix[1].Tier != "P1" || matrix[2].Tier != "P2" {
		t.Fatalf("tiers: %+v", matrix)
	}
	for _, cadence := range []string{"once", "daily", "weekly", "every_n_minutes"} {
		if !slices.Contains(matrix[0].TriggerTypes, cadence) {
			t.Fatalf("missing %s", cadence)
		}
	}
	for _, tier := range matrix[1:] {
		if !slices.Equal(tier.Sources, []string{"gmail", "outlook", "google_calendar", "outlook_calendar", "slack", "feishu_mail"}) {
			t.Fatalf("sources: %v", tier)
		}
	}
}

func TestScheduleTriggerMatchesPublicCadence(t *testing.T) {
	for _, tc := range []struct {
		stored  string
		minutes int32
		want    string
	}{
		{"every_n_minutes", 120, "every_n_hours"},
		{"every_n_minutes", 15, "every_n_minutes"},
		{"once", 0, "once"},
	} {
		item := automationFromRow(store.ListVisibleAutomationsRow{Tier: "P0", RoomReminder: store.RoomReminder{
			CadenceKind:     pgtype.Text{Valid: true, String: tc.stored},
			IntervalMinutes: pgtype.Int4{Valid: tc.minutes > 0, Int32: tc.minutes},
		}})
		if item.TriggerType != tc.want || item.TriggerType != string(item.Routine.Cadence.Kind) {
			t.Errorf("%d min: trigger %q, cadence %q, want %q", tc.minutes, item.TriggerType, item.Routine.Cadence.Kind, tc.want)
		}
	}
}
