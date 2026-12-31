package agentruntimestate

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

const continuationPrefix = "recovery-run-"

// CodexRecovery carries public progress and provider timing only.
type CodexRecovery struct {
	ResetAt           string `json:"reset_at,omitempty"`
	RetryAfterSeconds *int64 `json:"retry_after_seconds,omitempty"`
	CompletedTools    int    `json:"completed_tools"`
	Safety            string `json:"safety"`
	Guidance          string `json:"recovery_guidance"`
	AccountSwitch     string `json:"account_switch"`
}

func (r *CodexRecovery) valid() bool {
	if r == nil || r.CompletedTools < 0 || r.Guidance != "check_codex_login" {
		return false
	}
	if r.Safety != "review_required" && r.Safety != "execution_outcome_unknown" {
		return false
	}
	if r.AccountSwitch != "unsupported" {
		return false
	}
	if v := r.RetryAfterSeconds; v != nil && (*v < 0 || *v > 2147483647) {
		return false
	}
	if r.ResetAt != "" {
		if _, err := time.Parse(time.RFC3339, r.ResetAt); err != nil {
			return false
		}
	}
	return true
}

// RunRecovery is the decision receipt shared by the sponsor's clients.
type RunRecovery struct {
	State             string         `json:"state"`
	Revision          int64          `json:"revision"`
	Reason            string         `json:"reason"`
	Recovery          *CodexRecovery `json:"recovery"`
	CanResume         bool           `json:"can_resume"`
	ContinuationRunID string         `json:"continuation_run_id,omitempty"`
}

// RecoveryDecision consumes one observed checkpoint. A nil decision only reads it.
type RecoveryDecision struct {
	Action           string `json:"action"`
	ExpectedRevision int64  `json:"expected_revision"`
	ConfirmedEffects bool   `json:"confirmed_effects"`
}

// RoomRunRecovery serializes sponsor decisions with claims, session updates
// and new input. No original input or tool arguments are ever re-enqueued.
func (s *Service) RoomRunRecovery(ctx context.Context, accountID, roomID, runID string, decision *RecoveryDecision) (RunRecovery, error) {
	params := store.ReadCodexRecoveryParams{AccountID: accountID, RoomID: roomID, RunID: runID}
	// Authorize against the original Run even if its Agent has since left.
	// A poll must never contend with an update for registration or Context locks.
	row, err := store.New(s.pool).ReadCodexRecovery(ctx, params)
	if isNoRows(err) {
		return RunRecovery{}, ErrNotFound
	}
	if err != nil {
		return RunRecovery{}, err
	}
	failure, err := terminalRuntimeFailure(row.Terminal)
	if err != nil || failure == nil || failure.Recovery == nil {
		return RunRecovery{}, ErrInvalid
	}
	receipt := func(row store.ReadCodexRecoveryRow) RunRecovery {
		return RunRecovery{Revision: row.Revision, State: row.State, Reason: failure.Code, Recovery: failure.Recovery, CanResume: row.CanResume, ContinuationRunID: row.ContinuationRunID}
	}
	if decision == nil {
		return receipt(row), nil
	}
	next := "stopped"
	if decision.Action == "resume" {
		next = "resumed"
	} else if decision.Action != "stop" {
		return RunRecovery{}, ErrInvalid
	}
	return executeTx(ctx, s, func(ctx context.Context, tx pgx.Tx, q *store.Queries) (RunRecovery, error) {
		var result RunRecovery
		var owner contextRecord
		var authority inboxAuthority
		var err error
		if next == "resumed" {
			owner, authority, err = lockInboxContext(ctx, q, row.ContextKey, []string{row.InboxID}, true)
		} else if _, err = q.LockAgentLocalRunConfiguration(ctx, row.ContextKey); err == nil {
			_, err = q.LockAgentExecutionContext(ctx, row.ContextKey)
		}
		if isNoRows(err) {
			return result, ErrNotFound
		}
		if err != nil {
			return result, err
		}
		current, err := q.ReadCodexRecovery(ctx, params)
		if isNoRows(err) {
			return result, ErrNotFound
		}
		if err != nil {
			return result, err
		}
		result = receipt(current)
		if result.State == next && decision.ExpectedRevision == result.Revision-1 {
			return result, nil
		}
		if decision.ExpectedRevision != result.Revision || result.State != "paused" {
			return result, ErrConflict
		}
		if next == "resumed" {
			if !result.CanResume || !decision.ConfirmedEffects || current.InboxID != row.InboxID {
				return result, ErrConflict
			}
			inputID := "continue-" + runID
			const instruction = "Continue only unfinished work from this Codex session. Inspect the recorded tool results first. Never repeat a completed operation. Stop and ask if an effect cannot be verified."
			payload, err := canonicalJSON(map[string]any{"messageId": inputID, "rawMessage": instruction, "segments": []any{map[string]string{"type": "text", "content": instruction}}, "sourceInboxIds": []string{row.InboxID}})
			if err != nil {
				return result, err
			}
			input := SubmitTrustedTurnInput{ContextKey: row.ContextKey, Inputs: []RuntimeInput{{InputID: inputID, Payload: payload, SourceKind: "trusted_turn"}}}
			if err := requireRuntimeInputsAuthority(ctx, tx, q, owner, input.Inputs); err != nil {
				return result, err
			}
			id, err := newID(continuationPrefix)
			if err != nil {
				return result, err
			}
			if _, err = enqueueTrustedTurn(ctx, q, owner, authority, input, id); err != nil {
				return result, err
			}
			result.ContinuationRunID = id
		}
		changed, err := q.ResolveCodexRecovery(ctx, store.ResolveCodexRecoveryParams{RunID: runID, Revision: result.Revision, State: next, ContinuationRunID: result.ContinuationRunID})
		if err != nil {
			return result, err
		}
		if changed != 1 {
			return result, ErrConflict
		}
		result.Revision++
		result.State = next
		result.CanResume = false
		return result, nil
	})
}
