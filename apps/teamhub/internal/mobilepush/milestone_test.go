package mobilepush

import (
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/jobs"
)

func TestAddWorkerRegistersMessageAndMilestoneWorkers(t *testing.T) {
	workers := river.NewWorkers()
	queues := map[string]river.QueueConfig{}
	w := &Worker{now: time.Now}
	AddWorker(workers, queues, w)
	if _, ok := queues[Queue]; !ok {
		t.Fatalf("queue %q not registered", Queue)
	}
	if got := w.MilestoneWorker().Timeout(nil); got != 30*time.Second {
		t.Fatalf("MilestoneWorker.Timeout = %v, want 30s", got)
	}
	// Unknown milestone kind is a safe no-op without touching DB.
	if err := w.MilestoneWorker().Work(t.Context(), &river.Job[jobs.MobileMilestonePushArgs]{
		Args: jobs.MobileMilestonePushArgs{Milestone: "unknown"},
	}); err != nil {
		t.Fatalf("unknown milestone returned error: %v", err)
	}
}
