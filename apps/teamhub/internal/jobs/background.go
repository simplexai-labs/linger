package jobs

import (
	"context"
	"time"

	"github.com/riverqueue/river"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

// CheckBackgroundTask defers a paused River job without consuming an attempt.
func CheckBackgroundTask(ctx context.Context, db store.DBTX, tenantID, ownerID, task string) error {
	return checkPolicy(ctx, store.New(db), tenantID, ownerID, task)
}

// RunBackgroundTask also checks after a failed dispatch. A pause between the
// admission check and Memory's own check must not spend a River attempt.
func RunBackgroundTask(ctx context.Context, queries *store.Queries, tenantID, ownerID, task string, run func() error) error {
	if err := checkPolicy(ctx, queries, tenantID, ownerID, task); err != nil {
		return err
	}
	err := run()
	if err != nil {
		if policyErr := checkPolicy(ctx, queries, tenantID, ownerID, task); policyErr != nil {
			return policyErr
		}
	}
	return err
}

func checkPolicy(ctx context.Context, queries *store.Queries, tenantID, ownerID, task string) error {
	paused, err := queries.BackgroundTaskPaused(ctx, store.BackgroundTaskPausedParams{TenantID: tenantID, OwnerActorID: ownerID, TaskKind: task})
	if err != nil {
		return err
	}
	if paused {
		return river.JobSnooze(time.Minute)
	}
	return nil
}
