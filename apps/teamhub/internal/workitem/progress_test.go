package workitem

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

func TestParentGuard(t *testing.T) {
	if !errors.Is(checkParent("a", nil), ErrNotFound) || !errors.Is(checkParent("a", []string{"a"}), ErrInvalid) ||
		!errors.Is(checkParent("a", []string{"b", "c", "a"}), ErrInvalid) || checkParent("a", []string{"b", "c"}) != nil {
		t.Fatal("parent must exist outside the child's own subtree")
	}
}

func TestExplicitProgress(t *testing.T) {
	for _, reason := range []string{"submitted", "deliverable_accepted"} {
		if progressDelta(reason) != 1 {
			t.Fatalf("missing progress for %s", reason)
		}
	}
	for _, reason := range []string{"", "heartbeat", "assignee", "title", "comment", "reminder"} {
		if progressDelta(reason) != 0 {
			t.Fatalf("unexpected progress for %s", reason)
		}
	}
	if staleWindow != 72*3600*time.Second {
		t.Fatal("stale window must be 72 elapsed hours")
	}
}

type reminderKeys map[store.InsertStaleWorkReminderParams]bool

func (keys reminderKeys) InsertStaleWorkReminder(_ context.Context, row store.InsertStaleWorkReminderParams) (int64, error) {
	row.RemindedAt.Valid = false
	row.RemindedAt.Time = time.Time{}
	if keys[row] {
		return 0, nil
	}
	keys[row] = true
	return 1, nil
}

func TestReminderDeduplication(t *testing.T) {
	keys := reminderKeys{}
	row := store.ListStaleWorkRecipientsRow{ID: "item", ProgressRevision: 1, RecipientActorID: "human"}
	check := func(want bool) {
		t.Helper()
		inserted, err := insertStale(t.Context(), keys, row, time.Now())
		if err != nil || inserted != want {
			t.Fatalf("inserted=%t, want %t: %v", inserted, want, err)
		}
	}
	check(true)
	check(false)
	row.RecipientActorID = "peer"
	check(true)
	row.ProgressRevision++
	check(true)
	row.ID = "other"
	check(true)
}
