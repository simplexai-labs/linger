package collaboration

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

// ErrRoomPushModeUnsupported reports an attempt to set a per-Room push override
// on a direct Room or Thread rather than a collaboration Room.
var ErrRoomPushModeUnsupported = errors.New("per-room push mode is only supported for collaboration rooms")

// UpdateRoomPushMode sets or clears (nil pushMode) the calling Human's per-Room
// push notification override on a collaboration Room.
func (s *Service) UpdateRoomPushMode(ctx context.Context, accountID, roomID string, pushMode *httpapi.RoomPushMode) (httpapi.RoomPushModeState, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return httpapi.RoomPushModeState{}, err
	}
	defer tx.Rollback(ctx)
	queries := s.queries.WithTx(tx)
	authority, err := queries.GetRoomPushModeAuthority(ctx, store.GetRoomPushModeAuthorityParams{
		ID: roomID, AccountID: textValue(accountID),
	})
	if err != nil {
		return httpapi.RoomPushModeState{}, err
	}
	if authority.IsDirect || authority.IsThread {
		return httpapi.RoomPushModeState{}, ErrRoomPushModeUnsupported
	}
	var mode pgtype.Text
	if pushMode != nil {
		mode = pgtype.Text{String: string(*pushMode), Valid: true}
	}
	row, err := queries.SetRoomMemberPushMode(ctx, store.SetRoomMemberPushModeParams{
		RoomID: roomID, ActorID: authority.ActorID, PushMode: mode,
	})
	if err != nil {
		return httpapi.RoomPushModeState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return httpapi.RoomPushModeState{}, err
	}
	state := httpapi.RoomPushModeState{RoomId: row.RoomID}
	if row.PushMode.Valid && row.PushMode.String != "" {
		value := httpapi.RoomPushMode(row.PushMode.String)
		state.PushMode = &value
	}
	return state, nil
}
