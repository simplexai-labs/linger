package jobs

import "github.com/riverqueue/river"

const (
	// QueueMobile runs mobile push delivery jobs.
	QueueMobile = "mobile"

	// MobileMilestoneRunFailed alerts phones immediately when a user-visible
	// chat Run terminates abnormally as failed without delivering a reply.
	MobileMilestoneRunFailed = "run_failed"

	// MobileMilestoneMeetingSummary alerts the recording owner's phones
	// immediately when meeting quick notes settle to ready.
	MobileMilestoneMeetingSummary = "meeting_summary"
)

// MobileMilestonePushArgs delivers an immediate, zero-delay lock-screen push
// for a terminal lifecycle milestone that is not backed by a newly published
// Room reply message.
type MobileMilestonePushArgs struct {
	Milestone    string `json:"milestone"`
	EventID      string `json:"event_id"`
	TenantID     string `json:"tenant_id"`
	RoomID       string `json:"room_id,omitempty"`
	RunID        string `json:"run_id,omitempty"`
	CaptureID    string `json:"capture_id,omitempty"`
	OwnerActorID string `json:"owner_actor_id,omitempty"`
	Title        string `json:"title,omitempty"`
}

// Kind names the River job.
func (MobileMilestonePushArgs) Kind() string { return "mobile.milestone_push" }

// InsertOpts routes milestone pushes to the mobile queue.
func (MobileMilestonePushArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueueMobile, MaxAttempts: 5}
}
