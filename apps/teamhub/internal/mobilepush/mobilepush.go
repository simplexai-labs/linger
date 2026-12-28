// Package mobilepush tells Paired Phones about Messages that need the Human,
// the way agent products do: once when an Agent's turn in a chat ends, not
// for every message, and at once for a decision the Human must make. A reply
// waits ReplyDelay; it is skipped when a later Agent message supersedes it,
// when the Human has read it, or when they are looking at the Room on any
// device. A database trigger enqueues one job per published Message in the
// transaction that publishes it. docs/mobile.md describes the Push Service.
package mobilepush

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

// Queue runs push jobs; the trigger in migration 00903 names it.
const Queue = "mobile"

// Args names one published Message's room event.
type Args struct {
	EventID  string `json:"event_id"`
	TenantID string `json:"tenant_id"`
}

// Kind is the job kind the trigger inserts.
func (Args) Kind() string { return "mobile.push" }

// InsertOpts matches what the trigger inserts.
func (Args) InsertOpts() river.InsertOpts { return river.InsertOpts{Queue: Queue, MaxAttempts: 5} }

// Kinds of push a phone may receive; docs/mobile.md lists their alert text.
const (
	KindMessage      = "message"
	KindDecision     = "decision"
	KindVerification = "verification"
)

// Handle tells the phone what to open; it names no content.
type Handle struct {
	HostID  string `json:"host_id"`
	RoomID  string `json:"room_id"`
	EventID string `json:"event_id"`
}

type sendRequest struct {
	Grant      string `json:"grant"`
	Kind       string `json:"kind"`
	Handle     Handle `json:"handle"`
	Ciphertext string `json:"ciphertext,omitempty"`
}

// ReplyDelay is how long a finished reply waits before it may alert, so a
// Human who reads it in that time is not alerted and a turn's later messages
// replace it. RunGrace bounds how long a reply waits for a still-working Agent.
const (
	ReplyDelay = 10 * time.Second
	runRecheck = 30 * time.Second
	RunGrace   = 10 * time.Minute
)

// Presence reports whether an Account looked at the Room on any device
// within the last half minute.
type Presence func(accountID, roomID string) bool

// Worker works push jobs.
type Worker struct {
	river.WorkerDefaults[Args]
	queries  *store.Queries
	hostID   string
	client   *http.Client
	logger   *slog.Logger
	present  Presence
	now      func() time.Time
	staticDH StaticDH
}

// NewWorker builds the worker. hostID names this computer to the phone;
// present may be nil, which counts nobody as present.
func NewWorker(pool *pgxpool.Pool, hostID string, client *http.Client, logger *slog.Logger, present Presence) *Worker {
	if present == nil {
		present = func(string, string) bool { return false }
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Worker{queries: store.New(pool), hostID: hostID, client: client, logger: logger, present: present, now: time.Now}
}

// SetStaticDH installs the computer's static X25519 DH oracle used to seal
// optional end-to-end encrypted lock-screen preview envelopes.
func (w *Worker) SetStaticDH(dh StaticDH) {
	w.staticDH = dh
}

// AddWorker registers the message and milestone push jobs and their queue.
func AddWorker(workers *river.Workers, queues map[string]river.QueueConfig, worker *Worker) {
	queues[Queue] = river.QueueConfig{MaxWorkers: 2}
	river.AddWorker(workers, worker)
	river.AddWorker(workers, worker.MilestoneWorker())
}

// Timeout bounds one delivery round to every phone.
func (w *Worker) Timeout(*river.Job[Args]) time.Duration { return 30 * time.Second }

// Work sends the alert a Message qualifies for to every phone that wants it.
// A phone whose Push Service refused its grant loses the grant; other
// failures retry the job, and a phone that already got the alert may get it
// again, which is harmless for a content-free alert that replaces its Room's
// last one.
func (w *Worker) Work(ctx context.Context, job *river.Job[Args]) error {
	facts, err := w.queries.GetMobilePushMessage(ctx, job.Args.EventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read pushed message: %w", err)
	}
	if facts.HasDecision && len(facts.DeciderActorIds) == 0 {
		return nil
	}
	if len(facts.DeciderActorIds) > 0 {
		if facts.DecisionKind == "browser_takeover" {
			return nil
		}
		return w.deliver(ctx, facts)
	}
	if !facts.FromAgent || facts.MessageKind != "conversation" || facts.Continues || facts.Superseded {
		return nil
	}
	age := w.now().Sub(facts.OccurredAt.Time)
	if age < ReplyDelay {
		return river.JobSnooze(ReplyDelay - age)
	}
	// The turn is not over while its Agent still works, unless it has
	// worked for so long that the Human should hear about this reply.
	if facts.RunActive && age < RunGrace {
		return river.JobSnooze(runRecheck)
	}
	return w.deliver(ctx, facts)
}

func (w *Worker) deliver(ctx context.Context, facts store.GetMobilePushMessageRow) error {
	targets, err := w.queries.ListPushTargetsForRoom(ctx, store.ListPushTargetsForRoomParams{TenantID: facts.TenantID, RoomID: facts.RoomID})
	if err != nil {
		return fmt.Errorf("list push targets: %w", err)
	}
	var failed error
	for _, target := range targets {
		kind := Classify(facts, target)
		if kind == "" || (!target.PushWhenActive && w.present(target.AccountID, facts.RoomID)) {
			continue
		}
		handle := Handle{HostID: w.hostID, RoomID: facts.RoomID, EventID: facts.EventID}
		preview := BuildMessagePreview(facts, target, kind)
		failed = errors.Join(failed, w.deliverToTarget(ctx, target, handle, kind, preview))
	}
	return failed
}

func (w *Worker) deliverToTarget(ctx context.Context, target store.ListPushTargetsForRoomRow, handle Handle, kind string, preview PreviewPayload) error {
	request := sendRequest{Grant: target.PushGrant, Kind: kind, Handle: handle}
	if len(target.PushPublicKey) > 0 && w.staticDH != nil {
		ct, sealErr := SealPreview(w.staticDH, target.PushPublicKey, handle, kind, preview)
		if sealErr != nil {
			if w.logger != nil {
				w.logger.Warn("mobile.push_preview_seal_failed", "phone_id", target.ID, "error", sealErr)
			}
		} else {
			request.Ciphertext = ct
		}
	}
	status, err := w.send(ctx, target.PushServiceUrl, request)
	switch {
	case err != nil:
		return err
	case status == http.StatusGone || status == http.StatusUnauthorized:
		return w.dropGrant(ctx, target, status)
	case status == http.StatusTooManyRequests:
		// The phone's quota is spent; the alert is dropped, not retried.
		w.logger.Info("mobile.push_rate_limited", "phone_id", target.ID)
		return nil
	case status >= 300:
		return fmt.Errorf("push service answered %d", status)
	default:
		return nil
	}
}

func (w *Worker) dropGrant(ctx context.Context, target store.ListPushTargetsForRoomRow, status int) error {
	err := w.queries.ClearPairedPhonePushGrant(ctx, store.ClearPairedPhonePushGrantParams{ID: target.ID, PushGrant: pgtype.Text{String: target.PushGrant, Valid: true}})
	w.logger.Info("mobile.push_grant_dropped", "phone_id", target.ID, "status", status)
	return err
}

// Classify decides which alert, if any, one phone gets for a Message: a
// pending blocking decision outranks a reply and bypasses per-Room mute.
// browser_takeover cards are delivered solely by VerificationAlerts, and
// non-blocking / already-settled decision cards never fall through to reply
// alerts. A finished reply alerts in the Human's direct chat with an Agent, or
// in a collaboration Room/Thread according to the effective group mode
// (per-Room override falling back to the phone's global push_group_mode), and
// only while unread.
func Classify(facts store.GetMobilePushMessageRow, target store.ListPushTargetsForRoomRow) string {
	switch {
	case len(facts.DeciderActorIds) > 0:
		if facts.DecisionKind == "browser_takeover" {
			return ""
		}
		// Only the Human the card asks; another member of the Space may not
		// even see the Room.
		if target.PushDecisions && slices.Contains(facts.DeciderActorIds, target.HumanActorID) {
			return KindDecision
		}
		return ""
	case facts.HasDecision:
		return ""
	case !facts.FromAgent || facts.MessageKind != "conversation" || facts.Continues:
		return ""
	case !target.PushReplies || target.ReadThroughRoomSeq >= facts.RoomSeq:
		return ""
	case facts.DirectHumanActorID != "":
		if facts.FromDirectAgent && facts.DirectHumanActorID == target.HumanActorID {
			return KindMessage
		}
		return ""
	default:
		mode := effectiveGroupPushMode(target)
		switch mode {
		case "all":
			return KindMessage
		case "mentions":
			if slices.Contains(facts.MentionedActorIds, target.HumanActorID) ||
				slices.Contains(facts.RepliedActorIds, target.HumanActorID) {
				return KindMessage
			}
			return ""
		default:
			return ""
		}
	}
}

func effectiveGroupPushMode(target store.ListPushTargetsForRoomRow) string {
	if target.RoomPushMode != "" {
		return target.RoomPushMode
	}
	if target.PushGroupMode != "" {
		return target.PushGroupMode
	}
	return "mentions"
}

func (w *Worker) send(ctx context.Context, serviceURL string, request sendRequest) (int, error) {
	if !strings.HasPrefix(serviceURL, "https://") {
		return 0, errors.New("push service URL is not https")
	}
	body, err := json.Marshal(request)
	if err != nil {
		return 0, err
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(serviceURL, "/")+"/v1/push/send", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	response, err := w.client.Do(httpRequest)
	if err != nil {
		return 0, fmt.Errorf("call push service: %w", err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	return response.StatusCode, nil
}
