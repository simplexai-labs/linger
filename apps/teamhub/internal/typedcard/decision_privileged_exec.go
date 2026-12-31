package typedcard

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/jobs"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/messagecreation"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

// BeginPrivilegedExecExecution verifies ownership (both card decider and live
// local_computers ownership), Run cancellation state, version, TTL, and
// confirm_digest, then atomically transitions the privileged_exec decision card
// from pending to executing, schedules an orphan-execution deadline check, and
// advances its Room card version before any local-daemon call runs.
func (s *Service) BeginPrivilegedExecExecution(
	ctx context.Context,
	accountID, decisionID string,
	expectedVersion int64,
	confirmDigest string,
	hasPassword bool,
) (PrivilegedExecClaim, error) {
	if expectedVersion < 1 {
		return PrivilegedExecClaim{}, ErrInvalid
	}
	confirmDigest = strings.ToLower(strings.TrimSpace(confirmDigest))
	if len(confirmDigest) != 64 {
		return PrivilegedExecClaim{}, ErrPrivilegedDigestMismatch
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return PrivilegedExecClaim{}, err
	}
	defer tx.Rollback(ctx)
	queries := store.New(tx)
	location, err := queries.LocateDecision(ctx, decisionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return PrivilegedExecClaim{}, ErrNotFound
	}
	if err != nil {
		return PrivilegedExecClaim{}, err
	}
	// Check explicit user Stop on the originating Run before taking the Room
	// membership lock so Run-before-Room lock order never inverts.
	var stoppedRun bool
	runID, err := decisionLocalRunID(ctx, tx, decisionID, DecisionKindPrivilegedExec)
	if err != nil {
		return PrivilegedExecClaim{}, err
	}
	if runID != "" {
		stoppedRun, err = isRunExplicitlyStopped(ctx, tx, runID)
		if err != nil {
			return PrivilegedExecClaim{}, err
		}
	}
	if err := queries.AcquireAdvisoryTransactionLock(ctx, "room-membership|"+location.RoomID); err != nil {
		return PrivilegedExecClaim{}, err
	}
	authority, err := queries.GetDecisionAuthority(ctx, store.GetDecisionAuthorityParams{
		AccountID: accountID, DecisionID: decisionID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return PrivilegedExecClaim{}, ErrNotFound
	case err != nil:
		return PrivilegedExecClaim{}, err
	case authority.CallerActorID != authority.DeciderActorID:
		return PrivilegedExecClaim{}, ErrForbidden
	case authority.Kind != DecisionKindPrivilegedExec:
		return PrivilegedExecClaim{}, ErrInvalid
	}
	if err := queries.LockTenantDeliveryRooms(ctx, store.LockTenantDeliveryRoomsParams{
		TenantID: location.TenantID, RoomIds: []string{location.RoomID},
	}); err != nil {
		return PrivilegedExecClaim{}, err
	}
	if stoppedRun && authority.Status == "pending" {
		if err := expireDecisionWithOutcomeCode(ctx, tx, queries, location.TenantID, authority.CallerActorID, decisionID, authority.MessageID, OutcomeCodeStoppedByUser); err != nil {
			return PrivilegedExecClaim{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return PrivilegedExecClaim{}, err
		}
		return PrivilegedExecClaim{}, ErrConflict
	}
	if authority.Status == "expired" {
		return PrivilegedExecClaim{}, ErrPrivilegedExpired
	}
	if authority.Status != "pending" {
		return PrivilegedExecClaim{}, ErrConflict
	}
	if !authority.Open {
		if _, err := tx.Exec(ctx, `UPDATE decisions SET status='expired', finished_at=clock_timestamp() WHERE id=$1 AND status='pending'`, decisionID); err != nil {
			return PrivilegedExecClaim{}, err
		}
		if err := endSettledDecision(ctx, tx, decisionID, authority.AlterEgoTaskID != ""); err != nil {
			return PrivilegedExecClaim{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return PrivilegedExecClaim{}, err
		}
		return PrivilegedExecClaim{}, ErrPrivilegedExpired
	}
	if authority.CardVersion != expectedVersion {
		return PrivilegedExecClaim{}, ErrConflict
	}
	var view privilegedExecView
	if err := json.Unmarshal(authority.View, &view); err != nil {
		return PrivilegedExecClaim{}, err
	}
	if strings.TrimSpace(view.ComputerID) == "" {
		return PrivilegedExecClaim{}, ErrForbidden
	}
	// Re-verify live Computer ownership inside the same transaction so a
	// removed or transferred Computer can never execute a stale card.
	var owned bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(
 SELECT 1 FROM local_computers
 WHERE computer_id=$1 AND owner_tenant_id=$2 AND owner_actor_id=$3
   AND removed_at IS NULL AND status<>'removed'
)`, view.ComputerID, authority.TenantID, authority.CallerActorID).Scan(&owned)
	if err != nil {
		return PrivilegedExecClaim{}, err
	}
	if !owned {
		return PrivilegedExecClaim{}, ErrForbidden
	}
	if view.RequiresPassword && !hasPassword {
		return PrivilegedExecClaim{}, ErrInvalid
	}
	expectedDigest := PrivilegedExecCommandDigest(view.ComputerID, view.Argv, view.Cwd)
	if subtle.ConstantTimeCompare([]byte(confirmDigest), []byte(view.CommandDigest)) != 1 ||
		subtle.ConstantTimeCompare([]byte(confirmDigest), []byte(expectedDigest)) != 1 {
		return PrivilegedExecClaim{}, ErrPrivilegedDigestMismatch
	}
	answerJSON, err := json.Marshal(decisionAnswer{Decision: "approve"})
	if err != nil {
		return PrivilegedExecClaim{}, err
	}
	tag, err := tx.Exec(ctx, `UPDATE decisions
 SET status='executing', answer=$2::jsonb, decided_at=clock_timestamp(), decided_by_actor_id=$3
 WHERE id=$1 AND status='pending'`,
		decisionID, answerJSON, authority.CallerActorID)
	if err != nil {
		return PrivilegedExecClaim{}, err
	}
	if tag.RowsAffected() == 0 {
		return PrivilegedExecClaim{}, ErrConflict
	}
	timeoutSec := view.ExecTimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = PrivilegedExecDefaultTimeoutSec
	}
	orphanDeadline := time.Now().Add(time.Duration(timeoutSec)*time.Second + PrivilegedExecOrphanGrace)
	if err := jobs.InsertTx(ctx, tx, DecisionExpireArgs{DecisionID: decisionID}, &river.InsertOpts{ScheduledAt: orphanDeadline}); err != nil {
		return PrivilegedExecClaim{}, err
	}
	if err := messagecreation.AdvanceCards(ctx, queries, authority.TenantID, authority.CallerActorID, []string{authority.MessageID}); err != nil {
		return PrivilegedExecClaim{}, err
	}
	var newVersion int64
	if err := tx.QueryRow(ctx, `SELECT version FROM message_cards WHERE message_id=$1`, authority.MessageID).Scan(&newVersion); err != nil {
		return PrivilegedExecClaim{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return PrivilegedExecClaim{}, err
	}
	return PrivilegedExecClaim{
		DecisionID:         decisionID,
		TenantID:           authority.TenantID,
		RoomID:             authority.RoomID,
		MessageID:          authority.MessageID,
		CallerActorID:      authority.CallerActorID,
		DeciderActorID:     authority.DeciderActorID,
		RequestedByActorID: authority.RequestedByActorID,
		AlterEgoTaskID:     authority.AlterEgoTaskID,
		ComputerID:         view.ComputerID,
		Argv:               view.Argv,
		Cwd:                view.Cwd,
		CommandDigest:      view.CommandDigest,
		RequiresPassword:   view.RequiresPassword,
		ExecTimeoutSeconds: timeoutSec,
		MaxAttempts:        view.MaxAttempts,
		AttemptsUsed:       view.AttemptsUsed,
		ExecutingVersion:   newVersion,
	}, nil
}

// FinishPrivilegedExecExecution settles a claimed privileged_exec decision
// card after the local computer daemon returns, or rolls it back to pending on
// retryable wrong password / pre-connect daemon unavailability (expiring
// immediately if expires_at elapsed while executing). If Room deletion started
// mid-execution, the decision row still settles (and any AlterEgo task still
// wakes) without attempting Room event delivery.
func (s *Service) FinishPrivilegedExecExecution(
	ctx context.Context,
	claim PrivilegedExecClaim,
	outcome PrivilegedExecExecutionOutcome,
) (PrivilegedExecFinishResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	defer tx.Rollback(ctx)
	queries := store.New(tx)
	if err := queries.AcquireAdvisoryTransactionLock(ctx, "room-membership|"+claim.RoomID); err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	roomLive, err := isRoomLiveInTx(ctx, tx, claim.RoomID)
	if err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	var status string
	var viewRaw, answerRaw []byte
	var expiresAt pgtype.Timestamptz
	var remainingSec float64
	err = tx.QueryRow(ctx, `SELECT status, view, coalesce(answer, '{}'::jsonb), expires_at,
 coalesce(extract(epoch FROM expires_at - clock_timestamp())::float8, 0)
 FROM decisions WHERE id=$1 FOR UPDATE`, claim.DecisionID).Scan(&status, &viewRaw, &answerRaw, &expiresAt, &remainingSec)
	if errors.Is(err, pgx.ErrNoRows) {
		return PrivilegedExecFinishResult{}, ErrNotFound
	}
	if err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	if status != "executing" {
		return PrivilegedExecFinishResult{}, ErrConflict
	}
	if roomLive {
		if err := queries.LockTenantDeliveryRooms(ctx, store.LockTenantDeliveryRoomsParams{
			TenantID: claim.TenantID, RoomIds: []string{claim.RoomID},
		}); err != nil {
			return PrivilegedExecFinishResult{}, err
		}
	}
	var view privilegedExecView
	if err := json.Unmarshal(viewRaw, &view); err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	if view.MaxAttempts <= 0 {
		view.MaxAttempts = PrivilegedExecMaxAttempts
	}

	switch outcome.Kind {
	case "daemon_unavailable":
		return s.rollbackPrivilegedExecInTx(ctx, tx, queries, claim, view, expiresAt, remainingSec, roomLive, false)
	case "auth_failed":
		view.AttemptsUsed++
		if view.AttemptsUsed < view.MaxAttempts {
			return s.rollbackPrivilegedExecInTx(ctx, tx, queries, claim, view, expiresAt, remainingSec, roomLive, true)
		}
		return s.lockPrivilegedExecAuthLimitInTx(ctx, tx, queries, claim, view, answerRaw, roomLive)
	default:
		return s.settlePrivilegedExecTerminalInTx(ctx, tx, queries, claim, view, answerRaw, outcome, roomLive)
	}
}

func isRoomLiveInTx(ctx context.Context, tx pgx.Tx, roomID string) (bool, error) {
	var live bool
	err := tx.QueryRow(ctx, `SELECT deletion_started_at IS NULL FROM rooms WHERE id=$1`, roomID).Scan(&live)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return live, err
}

func (s *Service) rollbackPrivilegedExecInTx(
	ctx context.Context,
	tx pgx.Tx,
	queries *store.Queries,
	claim PrivilegedExecClaim,
	view privilegedExecView,
	expiresAt pgtype.Timestamptz,
	remainingSec float64,
	roomLive bool,
	authFailed bool,
) (PrivilegedExecFinishResult, error) {
	updatedView, err := json.Marshal(view)
	if err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	// If the card's TTL already elapsed during PAM delay or bridge dial, settle
	// directly to expired instead of stranding an expired pending card forever.
	if expiresAt.Valid && remainingSec <= 0 {
		if _, err := tx.Exec(ctx, `UPDATE decisions
 SET status='expired', view=$2::jsonb, answer=NULL, decided_at=NULL, decided_by_actor_id=NULL, finished_at=clock_timestamp()
 WHERE id=$1 AND status='executing'`, claim.DecisionID, updatedView); err != nil {
			return PrivilegedExecFinishResult{}, err
		}
		if err := s.publishPrivilegedSettlementInTx(ctx, tx, queries, claim, "expired", updatedView, nil, nil, roomLive); err != nil {
			return PrivilegedExecFinishResult{}, err
		}
		newVersion, err := readMessageCardVersionInTx(ctx, tx, claim.MessageID, claim.ExecutingVersion)
		if err != nil {
			return PrivilegedExecFinishResult{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return PrivilegedExecFinishResult{}, err
		}
		return PrivilegedExecFinishResult{
			ExpiredDuringExec: true,
			AuthFailed:        authFailed,
			AttemptsUsed:      view.AttemptsUsed,
			AttemptsRemaining: max(0, view.MaxAttempts-view.AttemptsUsed),
			MaxAttempts:       view.MaxAttempts,
			Version:           newVersion,
		}, nil
	}

	if _, err := tx.Exec(ctx, `UPDATE decisions
 SET status='pending', view=$2::jsonb, answer=NULL, decided_at=NULL, decided_by_actor_id=NULL, finished_at=NULL
 WHERE id=$1 AND status='executing'`, claim.DecisionID, updatedView); err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	if expiresAt.Valid {
		if err := jobs.InsertTx(ctx, tx, DecisionExpireArgs{DecisionID: claim.DecisionID}, &river.InsertOpts{ScheduledAt: expiresAt.Time}); err != nil {
			return PrivilegedExecFinishResult{}, err
		}
	}
	if roomLive {
		if err := messagecreation.AdvanceCards(ctx, queries, claim.TenantID, claim.CallerActorID, []string{claim.MessageID}); err != nil {
			return PrivilegedExecFinishResult{}, err
		}
	}
	newVersion, err := readMessageCardVersionInTx(ctx, tx, claim.MessageID, claim.ExecutingVersion)
	if err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	return PrivilegedExecFinishResult{
		RolledBack:        true,
		AuthFailed:        authFailed,
		AttemptsUsed:      view.AttemptsUsed,
		AttemptsRemaining: max(0, view.MaxAttempts-view.AttemptsUsed),
		MaxAttempts:       view.MaxAttempts,
		Version:           newVersion,
	}, nil
}

func (s *Service) lockPrivilegedExecAuthLimitInTx(
	ctx context.Context,
	tx pgx.Tx,
	queries *store.Queries,
	claim PrivilegedExecClaim,
	view privilegedExecView,
	answerRaw []byte,
	roomLive bool,
) (PrivilegedExecFinishResult, error) {
	updatedView, err := json.Marshal(view)
	if err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	storedResult, err := json.Marshal(decisionStoredResult{
		Outcome:     fmt.Sprintf("Administrator password failed %d times; authorization locked.", view.MaxAttempts),
		OutcomeCode: OutcomeCodePrivilegedAuthFailedLimit,
	})
	if err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE decisions
 SET status='failed', view=$2::jsonb, result=$3::jsonb, finished_at=clock_timestamp()
 WHERE id=$1 AND status='executing'`, claim.DecisionID, updatedView, storedResult); err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	if err := s.publishPrivilegedSettlementInTx(ctx, tx, queries, claim, "failed", updatedView, answerRaw, storedResult, roomLive); err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	newVersion, err := readMessageCardVersionInTx(ctx, tx, claim.MessageID, claim.ExecutingVersion)
	if err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	return PrivilegedExecFinishResult{
		AuthLimitReached:  true,
		AttemptsUsed:      view.AttemptsUsed,
		AttemptsRemaining: 0,
		MaxAttempts:       view.MaxAttempts,
		Version:           newVersion,
	}, nil
}

func (s *Service) settlePrivilegedExecTerminalInTx(
	ctx context.Context,
	tx pgx.Tx,
	queries *store.Queries,
	claim PrivilegedExecClaim,
	view privilegedExecView,
	answerRaw []byte,
	outcome PrivilegedExecExecutionOutcome,
	roomLive bool,
) (PrivilegedExecFinishResult, error) {
	var targetStatus, outcomeCode, summaryOutcome string
	errDetail := truncateUTF8BytesString(strings.TrimSpace(outcome.ErrorMessage), 512)
	switch outcome.Kind {
	case "succeeded":
		targetStatus = "succeeded"
		outcomeCode = OutcomeCodePrivilegedSucceeded
		summaryOutcome = fmt.Sprintf("Command succeeded on %s (exit code 0).", view.HostName)
	case "exec_timeout":
		targetStatus = "expired"
		outcomeCode = OutcomeCodePrivilegedExecTimeout
		summaryOutcome = fmt.Sprintf("Command timed out on %s after %ds and was terminated.", view.HostName, view.ExecTimeoutSeconds)
	case "exec_unknown":
		targetStatus = "unknown"
		outcomeCode = OutcomeCodePrivilegedExecUnknown
		summaryOutcome = fmt.Sprintf("Execution status on %s is unknown because the bridge connection dropped after dispatch.", view.HostName)
	default:
		targetStatus = "failed"
		outcomeCode = OutcomeCodePrivilegedExecFailed
		if errDetail != "" {
			summaryOutcome = fmt.Sprintf("Command exited with status %d on %s: %s", outcome.ExitCode, view.HostName, errDetail)
		} else {
			summaryOutcome = fmt.Sprintf("Command exited with status %d on %s.", outcome.ExitCode, view.HostName)
		}
	}

	var dataJSON json.RawMessage
	if outcome.Kind != "exec_unknown" {
		exitCode := outcome.ExitCode
		durationMS := max(int64(0), outcome.DurationMS)
		preview := truncateUTF8BytesString(strings.TrimSpace(outcome.OutputPreview), PrivilegedExecMaxOutputPreviewBytes)
		if preview == "" && strings.TrimSpace(outcome.Output) != "" {
			preview = truncateUTF8BytesString(strings.TrimSpace(outcome.Output), PrivilegedExecMaxOutputPreviewBytes)
		}
		if preview == "" && errDetail != "" {
			preview = errDetail
		}
		view.Result = &PrivilegedExecResultSummary{
			ExitCode:      &exitCode,
			DurationMS:    &durationMS,
			OutputPreview: preview,
		}
		noticeOutput := truncateUTF8BytesString(strings.TrimSpace(outcome.Output), PrivilegedExecMaxNoticeOutputBytes)
		if noticeOutput == "" && errDetail != "" {
			noticeOutput = errDetail
		}
		encodedData, err := json.Marshal(privilegedExecResultData{
			ExitCode:   &exitCode,
			DurationMS: &durationMS,
			Output:     noticeOutput,
		})
		if err != nil {
			return PrivilegedExecFinishResult{}, err
		}
		dataJSON = encodedData
	}

	updatedView, err := json.Marshal(view)
	if err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	storedResult, err := json.Marshal(decisionStoredResult{
		Outcome:     summaryOutcome,
		OutcomeCode: outcomeCode,
		Data:        dataJSON,
	})
	if err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE decisions
 SET status=$2, view=$3::jsonb, result=$4::jsonb, finished_at=clock_timestamp()
 WHERE id=$1 AND status='executing'`, claim.DecisionID, targetStatus, updatedView, storedResult); err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	if err := s.publishPrivilegedSettlementInTx(ctx, tx, queries, claim, targetStatus, updatedView, answerRaw, storedResult, roomLive); err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	response, err := loadTypedCardMessageResponse(ctx, queries, claim.MessageID)
	if err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	newVersion, err := readMessageCardVersionInTx(ctx, tx, claim.MessageID, claim.ExecutingVersion)
	if err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return PrivilegedExecFinishResult{}, err
	}
	return PrivilegedExecFinishResult{
		Status:            http.StatusOK,
		Body:              response,
		AttemptsUsed:      view.AttemptsUsed,
		AttemptsRemaining: max(0, view.MaxAttempts-view.AttemptsUsed),
		MaxAttempts:       view.MaxAttempts,
		Version:           newVersion,
	}, nil
}

// expirePrivilegedExecDecision handles both normal pending-card expiry and
// crash recovery for orphaned executing cards whose TeamHub process restarted
// or failed to settle before decided_at + exec_timeout_seconds + grace.
// It acquires room-membership|<roomID> before locking decisions FOR UPDATE and
// handles deleting Rooms cleanly without wedging River retries.
func (s *Service) expirePrivilegedExecDecision(ctx context.Context, decisionID string) (bool, time.Duration, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback(ctx)
	live, err := lockDecisionRoomScan(ctx, tx, decisionID)
	if err != nil {
		return false, 0, err
	}
	var tenantID, roomID, status string
	var remainingPending float64
	var decidedAge float64
	var hasDecidedAt bool
	var viewRaw []byte
	var alterEgo bool
	err = tx.QueryRow(ctx, `SELECT tenant_id, room_id, status,
 coalesce(extract(epoch FROM expires_at - clock_timestamp())::float8, 0),
 coalesce(extract(epoch FROM clock_timestamp() - decided_at)::float8, 0),
 decided_at IS NOT NULL,
 view,
 alter_ego_task_id IS NOT NULL
 FROM decisions WHERE id=$1 AND expires_at IS NOT NULL FOR UPDATE`, decisionID).Scan(
		&tenantID, &roomID, &status, &remainingPending, &decidedAge, &hasDecidedAt, &viewRaw, &alterEgo,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	queries := store.New(tx)
	switch status {
	case "pending":
		if remainingPending > 0 {
			return false, time.Duration(remainingPending*float64(time.Second)) + time.Second, nil
		}
		if live {
			if err := queries.LockTenantDeliveryRooms(ctx, store.LockTenantDeliveryRoomsParams{
				TenantID: tenantID, RoomIds: []string{roomID},
			}); err != nil {
				return false, 0, err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE decisions SET status='expired', finished_at=clock_timestamp() WHERE id=$1`, decisionID); err != nil {
			return false, 0, err
		}
		if err := settleExpiredDecisionForRoomState(ctx, tx, decisionID, alterEgo, live); err != nil {
			return false, 0, err
		}
		return true, 0, tx.Commit(ctx)

	case "executing":
		var view privilegedExecView
		_ = json.Unmarshal(viewRaw, &view)
		timeoutSec := view.ExecTimeoutSeconds
		if timeoutSec <= 0 {
			timeoutSec = PrivilegedExecDefaultTimeoutSec
		}
		orphanLimit := (time.Duration(timeoutSec)*time.Second + PrivilegedExecOrphanGrace).Seconds()
		if hasDecidedAt && decidedAge < orphanLimit {
			wait := time.Duration((orphanLimit-decidedAge)*float64(time.Second)) + time.Second
			return false, wait, nil
		}
		if live {
			if err := queries.LockTenantDeliveryRooms(ctx, store.LockTenantDeliveryRoomsParams{
				TenantID: tenantID, RoomIds: []string{roomID},
			}); err != nil {
				return false, 0, err
			}
		}
		hostName := view.HostName
		if strings.TrimSpace(hostName) == "" {
			hostName = "this computer"
		}
		storedResult, err := json.Marshal(decisionStoredResult{
			Outcome:     fmt.Sprintf("Execution status on %s is unknown because the server interrupted before settlement.", hostName),
			OutcomeCode: OutcomeCodePrivilegedExecUnknown,
		})
		if err != nil {
			return false, 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE decisions SET status='unknown', result=$2::jsonb, finished_at=clock_timestamp() WHERE id=$1`, decisionID, storedResult); err != nil {
			return false, 0, err
		}
		if err := settleExpiredDecisionForRoomState(ctx, tx, decisionID, alterEgo, live); err != nil {
			return false, 0, err
		}
		return true, 0, tx.Commit(ctx)

	default:
		return false, 0, nil
	}
}

func settleExpiredDecisionForRoomState(ctx context.Context, tx pgx.Tx, decisionID string, alterEgo, roomLive bool) error {
	if roomLive {
		return endSettledDecision(ctx, tx, decisionID, alterEgo)
	}
	if alterEgo {
		return jobs.InsertTx(ctx, tx, jobs.DecisionRunArgs{DecisionID: decisionID}, nil)
	}
	return nil
}

func readMessageCardVersionInTx(ctx context.Context, tx pgx.Tx, messageID string, fallback int64) (int64, error) {
	var version int64
	err := tx.QueryRow(ctx, `SELECT version FROM message_cards WHERE message_id=$1`, messageID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return fallback, nil
	}
	return version, err
}

func (s *Service) publishPrivilegedSettlementInTx(
	ctx context.Context,
	tx pgx.Tx,
	queries *store.Queries,
	claim PrivilegedExecClaim,
	status string,
	viewJSON, answerJSON, resultJSON []byte,
	roomLive bool,
) error {
	if !roomLive {
		if claim.AlterEgoTaskID != "" {
			return jobs.InsertTx(ctx, tx, jobs.DecisionRunArgs{DecisionID: claim.DecisionID}, nil)
		}
		return nil
	}
	if err := messagecreation.AdvanceCards(ctx, queries, claim.TenantID, claim.CallerActorID, []string{claim.MessageID}); err != nil {
		return err
	}
	if claim.AlterEgoTaskID != "" {
		return jobs.InsertTx(ctx, tx, jobs.DecisionRunArgs{DecisionID: claim.DecisionID}, nil)
	}
	text, err := decisionNoticeText(claim.DecisionID, decisionRecord{
		Kind:   DecisionKindPrivilegedExec,
		Status: status,
		View:   viewJSON,
		Answer: answerJSON,
		Result: resultJSON,
	})
	if err != nil {
		return err
	}
	handoff, err := decisionHandoff(ctx, queries, claim.TenantID, claim.RoomID, claim.MessageID,
		claim.DeciderActorID, claim.RequestedByActorID, " "+text)
	if err != nil {
		return err
	}
	_, err = messagecreation.Publish(ctx, queries, handoff)
	return err
}
