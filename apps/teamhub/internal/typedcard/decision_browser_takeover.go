package typedcard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	idgen "github.com/simplexai-labs/linger/apps/teamhub/internal/ids"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/jobs"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/messagecreation"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

const (
	// OutcomeCodeReturned marks a browser_takeover decision card completed by
	// the user ("done").
	OutcomeCodeReturned = "returned"
	// OutcomeCodeCancelled marks a browser_takeover decision card skipped by
	// the user ("skipped").
	OutcomeCodeCancelled = "cancelled"
	// OutcomeCodeExpired marks a browser_takeover decision card whose prompt
	// timed out.
	OutcomeCodeExpired = "expired"
	// OutcomeCodeLost marks a browser_takeover decision card whose browser tab
	// or session closed before completion.
	OutcomeCodeLost = "lost"

	defaultBrowserTakeoverCardTTL = 5 * time.Minute
	minBrowserTakeoverCardTTL     = 10 * time.Second
)

// ErrBrowserTakeoverUnavailable reports that the local Computer daemon bridge
// is unconfigured or unreachable, so a browser_takeover card cannot settle.
var ErrBrowserTakeoverUnavailable = errors.New("browser takeover bridge unavailable")

// BrowserTakeoverDecision describes a browser takeover prompt persisted in a
// Room as a decision card.
type BrowserTakeoverDecision struct {
	TakeoverID   string `json:"takeover_id"`
	AgentActorID string `json:"agent_actor_id"`
	RunID        string `json:"run_id,omitempty"`
	TaskID       string `json:"task_id,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
	Origin       string `json:"origin,omitempty"`
	Kind         string `json:"kind"`
	Source       string `json:"source"`
	AppName      string `json:"app_name"`
	BundleID     string `json:"bundle_id,omitempty"`
	CanTakeover  bool   `json:"can_takeover"`
	HasCover     bool   `json:"has_cover"`
}

type browserTakeoverRequest struct {
	TakeoverID string `json:"takeover_id"`
	RunID      string `json:"run_id,omitempty"`
}

// BrowserTakeoverSettleOutcome describes how the local takeover bridge settled
// (or had already ended) a takeover when a Human answered its card.
type BrowserTakeoverSettleOutcome struct {
	Status        string
	StoppedByUser bool
	AlreadyEnded  bool
}

// BrowserTakeoverStatus reports the local daemon's authoritative view of a
// takeover prompt so expiration never overwrites an active or completed prompt.
type BrowserTakeoverStatus struct {
	Known         bool
	Active        bool
	Status        string
	StoppedByUser bool
}

// BrowserTakeoverSettler notifies and inspects the local Computer daemon for
// browser_takeover decision cards.
type BrowserTakeoverSettler interface {
	SettleBrowserTakeover(ctx context.Context, takeoverID, runID, action string) (BrowserTakeoverSettleOutcome, error)
	InspectBrowserTakeover(ctx context.Context, takeoverID, runID string) (BrowserTakeoverStatus, error)
}

// SetBrowserTakeoverSettler installs the local daemon settlement hook for
// browser_takeover cards.
func (s *Service) SetBrowserTakeoverSettler(settler BrowserTakeoverSettler) {
	s.browserTakeoverSettler = settler
}

func (command BrowserTakeoverDecision) normalize() (BrowserTakeoverDecision, error) {
	view := BrowserTakeoverDecision{
		TakeoverID:   strings.TrimSpace(command.TakeoverID),
		AgentActorID: strings.TrimSpace(command.AgentActorID),
		RunID:        strings.TrimSpace(command.RunID),
		TaskID:       strings.TrimSpace(command.TaskID),
		SessionID:    strings.TrimSpace(command.SessionID),
		Origin:       strings.TrimSpace(command.Origin),
		Kind:         strings.TrimSpace(command.Kind),
		Source:       strings.TrimSpace(command.Source),
		AppName:      strings.TrimSpace(command.AppName),
		BundleID:     strings.TrimSpace(command.BundleID),
		CanTakeover:  command.CanTakeover,
		HasCover:     command.HasCover,
	}
	if view.TakeoverID == "" || len(view.TakeoverID) > 64 ||
		view.AgentActorID == "" || len(view.AgentActorID) > 128 ||
		view.AppName == "" || utf8.RuneCountInString(view.AppName) > 200 ||
		len(view.RunID) > 128 || len(view.TaskID) > 128 || len(view.SessionID) > 128 ||
		utf8.RuneCountInString(view.Origin) > 512 || utf8.RuneCountInString(view.BundleID) > 200 {
		return BrowserTakeoverDecision{}, ErrInvalid
	}
	switch view.Kind {
	case "login_required", "verification", "captcha", "user_requested":
	default:
		return BrowserTakeoverDecision{}, ErrInvalid
	}
	switch view.Source {
	case "agent_browser", "user_chrome", "desktop_window":
	default:
		return BrowserTakeoverDecision{}, ErrInvalid
	}
	return view, nil
}

func browserTakeoverTitle(view BrowserTakeoverDecision) string {
	var base string
	switch view.Kind {
	case "login_required":
		base = "Sign in required"
	case "captcha":
		base = "Security check required"
	case "verification":
		base = "Verification required"
	case "user_requested":
		base = "Window ready to control"
	default:
		base = "Action required in browser"
	}
	target := browserTakeoverTargetLabel(view.Origin, view.AppName)
	if target == "" {
		return base
	}
	return base + " (" + target + ")"
}

func browserTakeoverTargetLabel(origin, appName string) string {
	if raw := strings.TrimSpace(origin); raw != "" {
		if parsed, err := url.Parse(raw); err == nil && parsed.Host != "" {
			return parsed.Host
		}
		return raw
	}
	return strings.TrimSpace(appName)
}

func browserTakeoverTerminalFields(terminalState string, stoppedByUser bool) (status string, answerJSON []byte, resultJSON []byte, outcomeCode string, err error) {
	if stoppedByUser {
		resultJSON, err = json.Marshal(decisionStoredResult{OutcomeCode: OutcomeCodeStoppedByUser})
		return "expired", nil, resultJSON, OutcomeCodeStoppedByUser, err
	}
	switch terminalState {
	case OutcomeCodeReturned:
		answerJSON, err = json.Marshal(decisionAnswer{Decision: "done"})
		if err != nil {
			return "", nil, nil, "", err
		}
		resultJSON, err = json.Marshal(decisionStoredResult{OutcomeCode: OutcomeCodeReturned})
		return "answered", answerJSON, resultJSON, OutcomeCodeReturned, err
	case OutcomeCodeCancelled:
		answerJSON, err = json.Marshal(decisionAnswer{Decision: "skipped"})
		if err != nil {
			return "", nil, nil, "", err
		}
		resultJSON, err = json.Marshal(decisionStoredResult{OutcomeCode: OutcomeCodeCancelled})
		return "answered", answerJSON, resultJSON, OutcomeCodeCancelled, err
	case OutcomeCodeLost:
		resultJSON, err = json.Marshal(decisionStoredResult{OutcomeCode: OutcomeCodeLost})
		return "expired", nil, resultJSON, OutcomeCodeLost, err
	default:
		resultJSON, err = json.Marshal(decisionStoredResult{OutcomeCode: OutcomeCodeExpired})
		return "expired", nil, resultJSON, OutcomeCodeExpired, err
	}
}

// applyBrowserTakeoverSettlementInTx settles a pending browser_takeover
// decision row inside an open transaction and appends the matching Room event.
func applyBrowserTakeoverSettlementInTx(
	ctx context.Context,
	tx pgx.Tx,
	queries *store.Queries,
	tenantID, decisionID, messageID, status string,
	answerJSON, resultJSON []byte,
	actorID string,
) (bool, error) {
	var rowsAffected int64
	if status == "answered" {
		tag, err := tx.Exec(ctx, `UPDATE decisions
 SET status='answered', answer=$2::jsonb, result=$3::jsonb,
     decided_at=clock_timestamp(), decided_by_actor_id=$4, finished_at=clock_timestamp()
 WHERE id=$1 AND status='pending'`, decisionID, answerJSON, resultJSON, actorID)
		if err != nil {
			return false, err
		}
		rowsAffected = tag.RowsAffected()
	} else {
		tag, err := tx.Exec(ctx, `UPDATE decisions
 SET status='expired', result=$2::jsonb, finished_at=clock_timestamp()
 WHERE id=$1 AND status='pending'`, decisionID, resultJSON)
		if err != nil {
			return false, err
		}
		rowsAffected = tag.RowsAffected()
	}
	if rowsAffected == 0 {
		return false, nil
	}
	if err := messagecreation.AdvanceCards(ctx, queries, tenantID, actorID, []string{messageID}); err != nil {
		return false, err
	}
	return true, nil
}

// LookupBrowserTakeoverDecisionID returns the persisted decision ID for a
// takeover prompt, or an empty string if no card has been created yet.
func (s *Service) LookupBrowserTakeoverDecisionID(ctx context.Context, tenantID, takeoverID string) (string, error) {
	tenantID = strings.TrimSpace(tenantID)
	takeoverID = strings.TrimSpace(takeoverID)
	if s == nil || s.pool == nil || tenantID == "" || takeoverID == "" {
		return "", nil
	}
	var id string
	err := s.pool.QueryRow(ctx, `SELECT id FROM decisions
 WHERE tenant_id=$1 AND kind='browser_takeover' AND view->>'takeover_id'=$2
 ORDER BY created_at DESC LIMIT 1`, tenantID, takeoverID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// EnsureBrowserTakeoverDecisionForRun resolves the originating Room, Human
// owner, requesting Agent, and optional AlterEgo Task ID for runID and
// idempotently persists the browser_takeover decision card. Returns ("", nil)
// when runID no longer points to an active run target.
func (s *Service) EnsureBrowserTakeoverDecisionForRun(
	ctx context.Context,
	runID string,
	command BrowserTakeoverDecision,
	expiresAt time.Time,
) (string, error) {
	if s == nil || s.pool == nil {
		return "", ErrInvalid
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return "", ErrInvalid
	}
	target, err := store.New(s.pool).GetBrowserTakeoverCardTarget(ctx, runID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	taskID := strings.TrimSpace(command.TaskID)
	if taskID == "" {
		taskID = target.TaskID
	}
	agentActorID := strings.TrimSpace(target.AgentActorID)
	if agentActorID == "" {
		agentActorID = strings.TrimSpace(command.AgentActorID)
	}
	command.AgentActorID = agentActorID
	command.RunID = runID
	command.TaskID = taskID
	return s.EnsureBrowserTakeoverDecision(
		ctx,
		target.TenantID,
		target.RoomID,
		agentActorID,
		target.OwnerActorID,
		runID,
		taskID,
		command,
		expiresAt,
	)
}

// EnsureBrowserTakeoverDecision idempotently persists a browser_takeover
// decision card in roomID for takeover_id and publishes its Room message.
func (s *Service) EnsureBrowserTakeoverDecision(
	ctx context.Context,
	tenantID, roomID, agentActorID, deciderActorID, runID, alterEgoTaskID string,
	command BrowserTakeoverDecision,
	expiresAt time.Time,
) (string, error) {
	if s == nil || s.pool == nil {
		return "", ErrInvalid
	}
	tenantID = strings.TrimSpace(tenantID)
	roomID = strings.TrimSpace(roomID)
	agentActorID = strings.TrimSpace(agentActorID)
	deciderActorID = strings.TrimSpace(deciderActorID)
	runID = strings.TrimSpace(runID)
	alterEgoTaskID = strings.TrimSpace(alterEgoTaskID)
	if tenantID == "" || roomID == "" || agentActorID == "" || deciderActorID == "" {
		return "", ErrInvalid
	}
	if command.AgentActorID == "" {
		command.AgentActorID = agentActorID
	}
	if command.RunID == "" {
		command.RunID = runID
	}
	if command.TaskID == "" {
		command.TaskID = alterEgoTaskID
	}
	view, err := command.normalize()
	if err != nil {
		return "", err
	}
	requestJSON, err := json.Marshal(browserTakeoverRequest{
		TakeoverID: view.TakeoverID,
		RunID:      view.RunID,
	})
	if err != nil {
		return "", err
	}
	viewJSON, err := json.Marshal(view)
	if err != nil {
		return "", err
	}
	lifetime := defaultBrowserTakeoverCardTTL
	if !expiresAt.IsZero() {
		lifetime = max(time.Until(expiresAt), minBrowserTakeoverCardTTL)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if err := lockDecisionRoom(ctx, tx, roomID, ""); err != nil {
		return "", err
	}
	var existingID string
	err = tx.QueryRow(ctx, `SELECT id FROM decisions
 WHERE tenant_id=$1 AND kind='browser_takeover' AND view->>'takeover_id'=$2
 ORDER BY created_at DESC LIMIT 1`, tenantID, view.TakeoverID).Scan(&existingID)
	if err == nil {
		return existingID, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}

	var live bool
	if err := tx.QueryRow(ctx, `SELECT deletion_started_at IS NULL FROM rooms WHERE id=$1 AND tenant_id=$2`, roomID, tenantID).Scan(&live); errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	} else if err != nil {
		return "", err
	}
	if !live {
		return "", ErrConflict
	}

	queries := store.New(tx)
	author, err := queries.GetActor(ctx, store.GetActorParams{ID: agentActorID, TenantID: tenantID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	decider, err := queries.GetHumanRoomMemberActor(ctx, store.GetHumanRoomMemberActorParams{
		RoomID: roomID, ActorID: deciderActorID, TenantID: tenantID, Kind: "human",
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrAssigneeNotMember
	}
	if err != nil {
		return "", err
	}

	title := browserTakeoverTitle(view)
	content, err := messagecreation.Normalize([]messagecreation.Segment{
		{Type: "reference", Content: messagecreation.MentionToken(decider.DisplayName), Target: decider.ID, TargetType: "user"},
		{Type: "text", Content: " " + title},
	})
	if err != nil {
		return "", err
	}
	trustedRunID := runID
	if alterEgoTaskID != "" {
		trustedRunID = ""
	}
	message, err := messagecreation.Persist(ctx, queries, messagecreation.Draft{
		TenantID: tenantID, RoomID: roomID, Author: author, Content: content,
		Mentions: []store.Actor{decider},
		Card: &messagecreation.Card{
			DecisionOwnerActorID: decider.ID, CardType: "personal_notice", Intent: "decision_requested",
		},
		TrustedRunID: trustedRunID,
	})
	if err != nil {
		return "", err
	}
	decisionID := idgen.New("decision")
	insertedExpiresAt, err := queries.InsertDecision(ctx, store.InsertDecisionParams{
		ID: decisionID, TenantID: tenantID, RoomID: roomID, MessageID: message.Message.ID,
		Kind: DecisionKindBrowserTakeover, RequestedByActorID: author.ID, DeciderActorID: decider.ID,
		AlterEgoTaskID: optionalText(alterEgoTaskID), Request: requestJSON, View: viewJSON,
		LifetimeSeconds: lifetime.Seconds(),
	})
	if err != nil {
		return "", err
	}
	if insertedExpiresAt.Valid {
		if err := jobs.InsertTx(ctx, tx, DecisionExpireArgs{DecisionID: decisionID}, &river.InsertOpts{ScheduledAt: insertedExpiresAt.Time}); err != nil {
			return "", err
		}
	}
	if _, err := publishCardMessage(ctx, queries, message); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return decisionID, nil
}

// SettleBrowserTakeoverDecision settles any pending browser_takeover decision
// card for takeoverID to its terminal status and outcome_code, advancing the
// card version so clients collapse it in place without waking the Agent.
func (s *Service) SettleBrowserTakeoverDecision(
	ctx context.Context,
	takeoverID, deciderActorID, terminalState string,
	stoppedByUser bool,
) error {
	takeoverID = strings.TrimSpace(takeoverID)
	deciderActorID = strings.TrimSpace(deciderActorID)
	if s == nil || s.pool == nil || takeoverID == "" {
		return nil
	}
	status, answerJSON, resultJSON, _, err := browserTakeoverTerminalFields(terminalState, stoppedByUser)
	if err != nil {
		return err
	}
	rows, err := s.pool.Query(ctx, `SELECT id FROM decisions
 WHERE kind='browser_takeover' AND view->>'takeover_id'=$1 AND status='pending'
 ORDER BY id`, takeoverID)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var settleErr error
	for _, id := range ids {
		settleErr = errors.Join(settleErr, s.settleBrowserTakeoverCard(ctx, id, deciderActorID, status, answerJSON, resultJSON))
	}
	return settleErr
}

func (s *Service) settleBrowserTakeoverCard(
	ctx context.Context,
	decisionID, deciderActorID, status string,
	answerJSON, resultJSON []byte,
) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	live, err := lockDecisionRoomScan(ctx, tx, decisionID)
	if err != nil || !live {
		return err
	}
	var tenantID, roomID, cardDeciderID, messageID string
	err = tx.QueryRow(ctx, `SELECT tenant_id, room_id, decider_actor_id, message_id
 FROM decisions WHERE id=$1 AND kind='browser_takeover' AND status='pending' FOR UPDATE`, decisionID).Scan(
		&tenantID, &roomID, &cardDeciderID, &messageID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	queries := store.New(tx)
	if err := queries.LockTenantDeliveryRooms(ctx, store.LockTenantDeliveryRoomsParams{
		TenantID: tenantID, RoomIds: []string{roomID},
	}); err != nil {
		return err
	}
	actorID := cardDeciderID
	if status == "answered" && deciderActorID != "" {
		actorID = deciderActorID
	}
	updated, err := applyBrowserTakeoverSettlementInTx(ctx, tx, queries, tenantID, decisionID, messageID, status, answerJSON, resultJSON, actorID)
	if err != nil || !updated {
		return err
	}
	return tx.Commit(ctx)
}

// tryDecideBrowserTakeover owns every decision request targeting a
// browser_takeover card so settlements always reflect authoritative bridge
// confirmation and fail closed with ErrBrowserTakeoverUnavailable when no
// bridge settler is available.
func (s *Service) tryDecideBrowserTakeover(
	ctx context.Context,
	accountID, decisionID string,
	command DecisionAnswerCommand,
) (bool, CreateResult, error) {
	authority, err := store.New(s.pool).GetDecisionAuthority(ctx, store.GetDecisionAuthorityParams{
		AccountID: accountID, DecisionID: decisionID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return true, CreateResult{}, ErrNotFound
	}
	if err != nil {
		return true, CreateResult{}, err
	}
	if authority.Kind != DecisionKindBrowserTakeover {
		return false, CreateResult{}, nil
	}
	if authority.CallerActorID != authority.DeciderActorID {
		return true, CreateResult{}, ErrForbidden
	}
	if authority.CardVersion != command.ExpectedVersion || authority.Status != "pending" {
		return true, CreateResult{}, ErrConflict
	}
	answer, _, err := normalizeDecisionAnswer(authority.Kind, authority.View, command)
	if err != nil {
		return true, CreateResult{}, err
	}
	if s.browserTakeoverSettler == nil {
		return true, CreateResult{}, ErrBrowserTakeoverUnavailable
	}
	var view BrowserTakeoverDecision
	if err := json.Unmarshal(authority.View, &view); err != nil || strings.TrimSpace(view.TakeoverID) == "" {
		return true, CreateResult{}, ErrInvalid
	}
	action := "cancel"
	if answer.Decision == "done" {
		action = "return"
	}
	outcome, err := s.browserTakeoverSettler.SettleBrowserTakeover(ctx, view.TakeoverID, view.RunID, action)
	if err != nil {
		return true, CreateResult{}, err
	}
	res, err := s.reconcileBrowserTakeoverDecision(ctx, accountID, decisionID, command.ExpectedVersion, outcome)
	return true, res, err
}

func (s *Service) reconcileBrowserTakeoverDecision(
	ctx context.Context,
	accountID, decisionID string,
	expectedVersion int64,
	outcome BrowserTakeoverSettleOutcome,
) (CreateResult, error) {
	status, answerJSON, resultJSON, wantOutcomeCode, err := browserTakeoverTerminalFields(outcome.Status, outcome.StoppedByUser)
	if err != nil {
		return CreateResult{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CreateResult{}, err
	}
	defer tx.Rollback(ctx)
	queries := store.New(tx)
	location, err := queries.LocateDecision(ctx, decisionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return CreateResult{}, ErrNotFound
	}
	if err != nil {
		return CreateResult{}, err
	}
	if err := queries.AcquireAdvisoryTransactionLock(ctx, "room-membership|"+location.RoomID); err != nil {
		return CreateResult{}, err
	}
	authority, err := queries.GetDecisionAuthority(ctx, store.GetDecisionAuthorityParams{
		AccountID: accountID, DecisionID: decisionID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return CreateResult{}, ErrNotFound
	}
	if err != nil {
		return CreateResult{}, err
	}
	if authority.CallerActorID != authority.DeciderActorID {
		return CreateResult{}, ErrForbidden
	}
	if authority.Kind != DecisionKindBrowserTakeover {
		return CreateResult{}, ErrConflict
	}
	if err := queries.LockTenantDeliveryRooms(ctx, store.LockTenantDeliveryRoomsParams{
		TenantID: location.TenantID, RoomIds: []string{location.RoomID},
	}); err != nil {
		return CreateResult{}, err
	}
	if authority.Status == "pending" {
		if authority.CardVersion != expectedVersion {
			return CreateResult{}, ErrConflict
		}
		updated, execErr := applyBrowserTakeoverSettlementInTx(ctx, tx, queries, location.TenantID, decisionID, authority.MessageID, status, answerJSON, resultJSON, authority.CallerActorID)
		if execErr != nil {
			return CreateResult{}, execErr
		}
		if !updated {
			return CreateResult{}, ErrConflict
		}
	} else {
		var storedOutcome string
		if err := tx.QueryRow(ctx, `SELECT coalesce(result->>'outcome_code', '') FROM decisions WHERE id=$1`, decisionID).Scan(&storedOutcome); err != nil {
			return CreateResult{}, err
		}
		// Only converge to 200 if another path already persisted the exact same
		// authoritative terminal outcome and advanced the card version.
		if authority.CardVersion <= expectedVersion || authority.Status != status || storedOutcome != wantOutcomeCode {
			return CreateResult{}, ErrConflict
		}
	}
	response, err := loadTypedCardMessageResponse(ctx, queries, authority.MessageID)
	if err != nil {
		return CreateResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CreateResult{}, err
	}
	return CreateResult{Status: http.StatusOK, Body: response}, nil
}

// expireBrowserTakeoverDecision settles a due browser_takeover decision card
// using the local daemon's authoritative status whenever available so an active
// or just-completed takeover is never falsely marked expired. Transient bridge
// or database errors are returned to the caller so the job retries cleanly.
func (s *Service) expireBrowserTakeoverDecision(
	ctx context.Context,
	decisionID, status string,
	remaining float64,
	viewJSON []byte,
) (bool, time.Duration, error) {
	if status != "pending" {
		return false, 0, nil
	}
	if remaining > 0 {
		return false, time.Duration(remaining*float64(time.Second)) + time.Second, nil
	}

	terminalState := OutcomeCodeExpired
	stoppedByUser := false
	if s.browserTakeoverSettler != nil {
		var view BrowserTakeoverDecision
		if json.Unmarshal(viewJSON, &view) == nil && strings.TrimSpace(view.TakeoverID) != "" {
			inspect, inspectErr := s.browserTakeoverSettler.InspectBrowserTakeover(ctx, view.TakeoverID, view.RunID)
			if inspectErr != nil {
				// Return transient bridge errors so River retries instead of
				// permanently writing expired over a completed takeover.
				return false, 0, inspectErr
			}
			if inspect.Active {
				return false, 5 * time.Second, nil
			}
			if inspect.Known {
				terminalState = inspect.Status
				stoppedByUser = inspect.StoppedByUser
			}
		}
	}

	wantStatus, answerJSON, resultJSON, _, err := browserTakeoverTerminalFields(terminalState, stoppedByUser)
	if err != nil {
		return false, 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback(ctx)
	live, err := lockDecisionRoomScan(ctx, tx, decisionID)
	if err != nil || !live {
		return false, 0, err
	}
	var lockedStatus, tenantID, roomID, deciderActorID, messageID string
	var lockedRemaining float64
	err = tx.QueryRow(ctx, `SELECT status, extract(epoch FROM expires_at-clock_timestamp())::float8,
 tenant_id, room_id, decider_actor_id, message_id
 FROM decisions WHERE id=$1 AND kind='browser_takeover' AND expires_at IS NOT NULL FOR UPDATE`, decisionID).Scan(
		&lockedStatus, &lockedRemaining, &tenantID, &roomID, &deciderActorID, &messageID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	if lockedStatus != "pending" {
		return false, 0, nil
	}
	if lockedRemaining > 0 {
		return false, time.Duration(lockedRemaining*float64(time.Second)) + time.Second, nil
	}
	queries := store.New(tx)
	if err := queries.LockTenantDeliveryRooms(ctx, store.LockTenantDeliveryRoomsParams{
		TenantID: tenantID, RoomIds: []string{roomID},
	}); err != nil {
		return false, 0, err
	}
	updated, execErr := applyBrowserTakeoverSettlementInTx(ctx, tx, queries, tenantID, decisionID, messageID, wantStatus, answerJSON, resultJSON, deciderActorID)
	if execErr != nil || !updated {
		return false, 0, execErr
	}
	return true, 0, tx.Commit(ctx)
}
