package mobilepush

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/ids"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/jobs"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

// MilestoneWorker delivers zero-delay lock-screen alerts for terminal
// milestones (abnormal Run failures and completed meeting quick notes).
type MilestoneWorker struct {
	river.WorkerDefaults[jobs.MobileMilestonePushArgs]
	worker *Worker
}

// MilestoneWorker returns the River worker that handles mobile.milestone_push
// jobs using this Worker's queries, presence, HTTP client, and StaticDH.
func (w *Worker) MilestoneWorker() *MilestoneWorker {
	return &MilestoneWorker{worker: w}
}

// Timeout bounds one milestone delivery round across all eligible phones.
func (m *MilestoneWorker) Timeout(*river.Job[jobs.MobileMilestonePushArgs]) time.Duration {
	return 30 * time.Second
}

// Work executes one mobile.milestone_push job immediately without ReplyDelay.
func (m *MilestoneWorker) Work(ctx context.Context, job *river.Job[jobs.MobileMilestonePushArgs]) error {
	args := job.Args
	switch args.Milestone {
	case jobs.MobileMilestoneRunFailed:
		return m.deliverRunFailed(ctx, args)
	case jobs.MobileMilestoneMeetingSummary:
		return m.deliverMeetingSummary(ctx, args)
	default:
		return nil
	}
}

func (m *MilestoneWorker) deliverRunFailed(ctx context.Context, args jobs.MobileMilestonePushArgs) error {
	if strings.TrimSpace(args.RunID) == "" {
		return nil
	}
	w := m.worker
	facts, err := w.queries.GetMobilePushFailedRun(ctx, args.RunID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read failed run for push: %w", err)
	}
	targets, err := w.queries.ListPushTargetsForRoom(ctx, store.ListPushTargetsForRoomParams{
		TenantID: facts.TenantID,
		RoomID:   facts.RoomID,
	})
	if err != nil {
		return fmt.Errorf("list push targets for failed run: %w", err)
	}
	eventID := strings.TrimSpace(args.EventID)
	if eventID == "" {
		eventID = ids.New("run_failed")
	}
	isDirect := facts.DirectHumanActorID != ""
	var failed error
	for _, target := range targets {
		kind := ClassifyFailedRun(facts, target)
		if kind == "" || (!target.PushWhenActive && w.present(target.AccountID, facts.RoomID)) {
			continue
		}
		handle := Handle{HostID: w.hostID, RoomID: facts.RoomID, EventID: eventID}
		preview := BuildRunFailedPreview(facts.RoomName, facts.AgentDisplayName, isDirect, target.PushLanguage)
		failed = errors.Join(failed, w.deliverToTarget(ctx, target, handle, kind, preview))
	}
	return failed
}

func (m *MilestoneWorker) deliverMeetingSummary(ctx context.Context, args jobs.MobileMilestonePushArgs) error {
	if strings.TrimSpace(args.TenantID) == "" || strings.TrimSpace(args.RoomID) == "" || strings.TrimSpace(args.OwnerActorID) == "" {
		return nil
	}
	w := m.worker
	targets, err := w.queries.ListPushTargetsForRoom(ctx, store.ListPushTargetsForRoomParams{
		TenantID: args.TenantID,
		RoomID:   args.RoomID,
	})
	if err != nil {
		return fmt.Errorf("list push targets for meeting summary: %w", err)
	}
	eventID := strings.TrimSpace(args.EventID)
	if eventID == "" {
		eventID = ids.New("meeting_summary")
	}
	var failed error
	for _, target := range targets {
		kind := ClassifyMeetingSummary(args.OwnerActorID, target)
		if kind == "" || (!target.PushWhenActive && w.present(target.AccountID, args.RoomID)) {
			continue
		}
		handle := Handle{HostID: w.hostID, RoomID: args.RoomID, EventID: eventID}
		preview := BuildMeetingSummaryPreview(args.Title, target.PushLanguage)
		failed = errors.Join(failed, w.deliverToTarget(ctx, target, handle, kind, preview))
	}
	return failed
}

// ClassifyFailedRun decides whether a phone should receive an immediate
// KindMessage alert when a user-visible Run terminates abnormally without a
// reply. Direct chats alert the direct Human; collaboration Rooms/Threads
// follow the effective group push mode, matching waiting Humans who triggered
// the Run under "mentions" mode.
func ClassifyFailedRun(facts store.GetMobilePushFailedRunRow, target store.ListPushTargetsForRoomRow) string {
	if !target.PushReplies {
		return ""
	}
	if facts.DirectHumanActorID != "" {
		if facts.FromDirectAgent && facts.DirectHumanActorID == target.HumanActorID {
			return KindMessage
		}
		return ""
	}
	switch effectiveGroupPushMode(target) {
	case "all":
		return KindMessage
	case "mentions":
		if slices.Contains(facts.TriggeredHumanActorIds, target.HumanActorID) {
			return KindMessage
		}
		return ""
	default:
		return ""
	}
}

// ClassifyMeetingSummary decides whether a phone should receive an immediate
// KindMessage alert when meeting quick notes finish generating.
func ClassifyMeetingSummary(ownerActorID string, target store.ListPushTargetsForRoomRow) string {
	if !target.PushReplies || ownerActorID == "" || target.HumanActorID != ownerActorID {
		return ""
	}
	return KindMessage
}
