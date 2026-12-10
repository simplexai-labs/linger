package collaboration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/idempotency"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomevent"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/tenantmembership"
)

var (
	// ErrDirectRoomRequired means history clearing is only available for Direct Rooms.
	ErrDirectRoomRequired = errors.New("history clearing requires a Direct Room")
	// ErrRoomHistoryClearBusy means the Direct Room still has active work or an open decision.
	ErrRoomHistoryClearBusy = errors.New("Direct Room is busy")
	// ErrRoomHistoryClearConflict means the Direct Room changed before the reset committed.
	ErrRoomHistoryClearConflict = errors.New("Direct Room changed while clearing history")
)

// ClearHistoryResult identifies the Room and the latest visible history boundary.
type ClearHistoryResult struct {
	RoomID                string `json:"room_id"`
	ClearedThroughRoomSeq int64  `json:"cleared_through_room_seq"`
}

// ClearDirectRoomHistory clears visible Direct Room history while preserving
// the Room, Agent, memberships, and files.
func (s *Service) ClearDirectRoomHistory(ctx context.Context, accountID, roomID, key string) (idempotency.Result, error) {
	operation := "clearRoomHistory:" + roomID
	requestHash := idempotency.HashRequest(struct {
		RoomID string `json:"room_id"`
	}{RoomID: roomID})
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return idempotency.Result{}, err
	}
	defer tx.Rollback(ctx)
	if err := idempotency.Lock(ctx, tx, idempotency.AccountKey(accountID, operation, key)); err != nil {
		return idempotency.Result{}, err
	}
	if replay, found, err := idempotency.Replay(ctx, tx, idempotency.AccountKey(accountID, operation, key), requestHash); err != nil {
		return idempotency.Result{}, err
	} else if found {
		return replay, tx.Commit(ctx)
	}
	result, err := s.clearDirectRoomHistoryInTx(ctx, tx, accountID, roomID)
	if err != nil {
		return idempotency.Result{}, err
	}
	body, err := json.Marshal(result)
	if err != nil {
		return idempotency.Result{}, err
	}
	if err := idempotency.Save(ctx, tx, idempotency.AccountKey(accountID, operation, key), requestHash, idempotency.Record{
		ResourceID: result.RoomID,
		Status:     http.StatusOK,
		Body:       body,
	}); err != nil {
		return idempotency.Result{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return idempotency.Result{}, err
	}
	return idempotency.Result{Status: http.StatusOK, Body: body}, nil
}

func (s *Service) clearDirectRoomHistoryInTx(ctx context.Context, tx pgx.Tx, accountID, roomID string) (ClearHistoryResult, error) {
	queries := s.queries.WithTx(tx)
	// Wake delivery takes this lock before any Room membership or Room row
	// locks. Keep the same order here so clearing cannot deadlock with Deliver.
	if err := queries.LockRoomPendingWakes(ctx, roomID); err != nil {
		return ClearHistoryResult{}, fmt.Errorf("lock pending wake delivery: %w", err)
	}
	if err := queries.AcquireAdvisoryTransactionLock(ctx, "room-membership|"+roomID); err != nil {
		return ClearHistoryResult{}, err
	}
	authority, err := queries.GetRoomOwnerAuthority(ctx, store.GetRoomOwnerAuthorityParams{
		ID: roomID, AccountID: textValue(accountID),
	})
	if err != nil {
		return ClearHistoryResult{}, err
	}
	if authority.Role != "owner" {
		return ClearHistoryResult{}, ErrRoomOwnerRequired
	}

	isDirect, err := queries.IsDirectRoom(ctx, roomID)
	if err != nil {
		return ClearHistoryResult{}, err
	}
	if !isDirect {
		return ClearHistoryResult{}, ErrDirectRoomRequired
	}
	direct, err := queries.GetDirectRoom(ctx, roomID)
	if err != nil {
		return ClearHistoryResult{}, err
	}
	if direct.AgentActorID == "" {
		return ClearHistoryResult{}, ErrDirectRoomRequired
	}

	agent, err := queries.GetDirectRoomClearAgent(ctx, roomID)
	if err != nil {
		return ClearHistoryResult{}, err
	}
	if !agent.AgentManagementID.Valid {
		return ClearHistoryResult{}, ErrRoomHistoryClearConflict
	}
	if err := tenantmembership.LockAgent(ctx, queries, agent.ActorID); err != nil {
		return ClearHistoryResult{}, err
	}
	if _, err := queries.GetRoomMemberForUpdate(ctx, store.GetRoomMemberForUpdateParams{
		RoomID: roomID, ActorID: agent.ActorID,
	}); err != nil {
		return ClearHistoryResult{}, err
	}
	// Voice Live creation takes this fence before its trigger locks Meta
	// Contexts. Keep the same order so a new active session cannot commit
	// between the busy check and the history cutoff.
	if err := queries.AcquireAdvisoryTransactionLock(ctx, "room-voice-session|"+roomID); err != nil {
		return ClearHistoryResult{}, err
	}
	if err := agentruntimestate.LockRoomMembershipContexts(ctx, queries, []string{agent.ActorID}, []string{roomID}); err != nil {
		return ClearHistoryResult{}, err
	}
	if err := queries.AcquireAdvisoryTransactionLock(ctx, "room-mutation|"+roomID); err != nil {
		return ClearHistoryResult{}, err
	}
	state, err := queries.GetRoomHistoryClearState(ctx, roomID)
	if err != nil {
		return ClearHistoryResult{}, err
	}
	busy, err := queries.HasActiveRoomHistoryClearWork(ctx, roomID)
	if err != nil {
		return ClearHistoryResult{}, err
	}
	if busy.Bool {
		return ClearHistoryResult{}, ErrRoomHistoryClearBusy
	}
	if state.HistoryClearedThroughRoomSeq > 0 && !state.HasVisibleHistory {
		return ClearHistoryResult{RoomID: roomID, ClearedThroughRoomSeq: state.HistoryClearedThroughRoomSeq}, nil
	}
	// Run visibility writers lock Context/Run rows before the status Room.
	// Mark terminal Runs before roomevent.Append or Thread Room locks take
	// rooms rows so a late status event cannot invert that order.
	if err := queries.MarkRoomRunsCleared(ctx, roomID); err != nil {
		return ClearHistoryResult{}, fmt.Errorf("mark Room Runs cleared: %w", err)
	}
	lockedRoomIDs, err := queries.LockHistoryClearRooms(ctx, roomID)
	if err != nil {
		return ClearHistoryResult{}, fmt.Errorf("lock history clear Rooms: %w", err)
	}

	seq, err := roomevent.Append(ctx, queries, roomevent.Input{
		TenantID:   authority.TenantID,
		RoomID:     roomID,
		EventType:  "room.history.cleared",
		ActorID:    authority.CallerActorID,
		ResourceID: roomID,
		Payload:    map[string]any{"kind": "room.history.cleared"},
	})
	if err != nil {
		return ClearHistoryResult{}, err
	}
	if err := queries.SetRoomHistoryClearCutoff(ctx, store.SetRoomHistoryClearCutoffParams{
		RoomID: roomID, RoomSeq: seq,
	}); err != nil {
		return ClearHistoryResult{}, fmt.Errorf("set history cutoff: %w", err)
	}
	clearProactive := func(clearedRoomID string) error {
		if err := queries.ResetRoomConversationWindowProgress(ctx, clearedRoomID); err != nil {
			return fmt.Errorf("reset proactive conversation window: %w", err)
		}
		if err := queries.DeleteUndeliveredRoomReviewWakes(ctx, clearedRoomID); err != nil {
			return fmt.Errorf("delete undelivered review wakes: %w", err)
		}
		return nil
	}
	if err := clearProactive(roomID); err != nil {
		return ClearHistoryResult{}, err
	}
	// Quiet wakes are only enqueued for Direct Rooms. Do not take Thread Room
	// wake locks after the child Room row locks above; that would invert the
	// wake-lock -> Room-row order used by delivery if a Thread wake is added.
	for _, threadRoomID := range lockedRoomIDs {
		if threadRoomID == roomID {
			continue
		}
		threadSeq, err := roomevent.Append(ctx, queries, roomevent.Input{
			TenantID:   authority.TenantID,
			RoomID:     threadRoomID,
			EventType:  "room.history.cleared",
			ActorID:    authority.CallerActorID,
			ResourceID: threadRoomID,
			Payload:    map[string]any{"kind": "room.history.cleared"},
		})
		if err != nil {
			return ClearHistoryResult{}, fmt.Errorf("append Thread Room history clear: %w", err)
		}
		if err := queries.SetRoomHistoryClearCutoff(ctx, store.SetRoomHistoryClearCutoffParams{
			RoomID: threadRoomID, RoomSeq: threadSeq,
		}); err != nil {
			return ClearHistoryResult{}, fmt.Errorf("set Thread Room history cutoff: %w", err)
		}
		if err := clearProactive(threadRoomID); err != nil {
			return ClearHistoryResult{}, err
		}
	}
	if err := queries.MarkRoomVoiceSessionsCleared(ctx, roomID); err != nil {
		return ClearHistoryResult{}, fmt.Errorf("mark Voice Live sessions cleared: %w", err)
	}
	if err := agentruntimestate.ResetRoomContextForHistoryClear(ctx, queries, agent.AgentManagementID.String, roomID); err != nil {
		if errors.Is(err, agentruntimestate.ErrConflict) {
			return ClearHistoryResult{}, ErrRoomHistoryClearConflict
		}
		return ClearHistoryResult{}, fmt.Errorf("reset Room context: %w", err)
	}
	return ClearHistoryResult{RoomID: roomID, ClearedThroughRoomSeq: seq}, nil
}
