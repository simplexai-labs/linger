package collaboration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/realtime"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

// ErrChatLayoutConflict indicates a stale revision on a personal layout edit.
var ErrChatLayoutConflict = errors.New("chat layout changed")

// ErrInvalidChatLayout covers malformed layouts and inaccessible placements.
var ErrInvalidChatLayout = errors.New("invalid chat layout")

// ChatLayout reads only placements still visible to this Human.
func (s *Service) ChatLayout(ctx context.Context, accountID, tenantID string) (httpapi.ChatLayout, error) {
	row, err := s.queries.GetChatLayout(ctx, store.GetChatLayoutParams{TenantID: tenantID, AccountID: textValue(accountID)})
	if err != nil {
		return httpapi.ChatLayout{}, err
	}
	layout := httpapi.ChatLayout{Revision: row.Revision}
	if err := json.Unmarshal(row.Groups, &layout.Groups); err != nil {
		return httpapi.ChatLayout{}, err
	}
	err = json.Unmarshal(row.Placements, &layout.Placements)
	return layout, err
}

func normalizeChatLayout(layout httpapi.ChatLayout) ([]string, error) {
	if layout.Revision < 0 || layout.Groups == nil || layout.Placements == nil {
		return nil, ErrInvalidChatLayout
	}
	ids := make([]string, len(layout.Groups))
	groups := make(map[string]bool, len(ids))
	for i, group := range layout.Groups {
		id, name := group.GroupId, strings.TrimSpace(group.Name)
		if id == "" || strings.TrimSpace(id) != id || groups[id] || utf8.RuneCountInString(id) > 128 ||
			name == "" || utf8.RuneCountInString(name) > 100 || strings.ContainsRune(id+name, 0) {
			return nil, ErrInvalidChatLayout
		}
		layout.Groups[i].Name = name
		groups[id], ids[i] = true, id
	}
	rooms := make(map[string]bool, len(layout.Placements))
	for _, p := range layout.Placements {
		if strings.TrimSpace(p.RoomId) == "" || strings.ContainsRune(p.RoomId, 0) || rooms[p.RoomId] || (p.GroupId != nil && !groups[*p.GroupId]) {
			return nil, ErrInvalidChatLayout
		}
		rooms[p.RoomId] = true
	}
	return ids, nil
}

// UpdateChatLayout serializes snapshot replacements on the Human's revision row.
// Only personal rows are replaced. Room contents and membership are read-only.
func (s *Service) UpdateChatLayout(ctx context.Context, accountID, tenantID string, layout httpapi.ChatLayout) (httpapi.ChatLayout, error) {
	ids, err := normalizeChatLayout(layout)
	if err != nil {
		return httpapi.ChatLayout{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return httpapi.ChatLayout{}, err
	}
	defer tx.Rollback(ctx)
	q := s.queries.WithTx(tx)
	actor, err := q.GetHumanActor(ctx, store.GetHumanActorParams{TenantID: tenantID, AccountID: textValue(accountID)})
	if err != nil {
		return httpapi.ChatLayout{}, err
	}
	if err := q.EnsureChatLayout(ctx, store.EnsureChatLayoutParams{TenantID: tenantID, ActorID: actor.ID}); err != nil {
		return httpapi.ChatLayout{}, err
	}
	layout.Revision, err = q.AdvanceChatLayout(ctx, store.AdvanceChatLayoutParams{TenantID: tenantID, ActorID: actor.ID, Revision: layout.Revision})
	if errors.Is(err, pgx.ErrNoRows) {
		return httpapi.ChatLayout{}, ErrChatLayoutConflict
	}
	if err != nil {
		return httpapi.ChatLayout{}, err
	}
	if err := q.ClearChatPlacements(ctx, store.ClearChatPlacementsParams{TenantID: tenantID, ActorID: actor.ID}); err != nil {
		return httpapi.ChatLayout{}, err
	}
	if err := q.DeleteOmittedChatGroups(ctx, store.DeleteOmittedChatGroupsParams{TenantID: tenantID, ActorID: actor.ID, GroupIds: ids}); err != nil {
		return httpapi.ChatLayout{}, err
	}
	groups, err := json.Marshal(layout.Groups)
	if err != nil {
		return httpapi.ChatLayout{}, err
	}
	if err := q.SaveChatGroups(ctx, store.SaveChatGroupsParams{TenantID: tenantID, ActorID: actor.ID, Groups: groups}); err != nil {
		return httpapi.ChatLayout{}, err
	}
	placements, err := json.Marshal(layout.Placements)
	if err != nil {
		return httpapi.ChatLayout{}, err
	}
	count, err := q.SaveChatPlacements(ctx, store.SaveChatPlacementsParams{TenantID: tenantID, ActorID: actor.ID, Placements: placements})
	if err != nil {
		return httpapi.ChatLayout{}, err
	}
	if count != int64(len(layout.Placements)) {
		return httpapi.ChatLayout{}, ErrInvalidChatLayout
	}
	if err := realtime.Invalidate(ctx, q, realtime.Invalidation{TenantID: tenantID, Resource: realtime.InvalidateChatLayout, ID: accountID}); err != nil {
		return httpapi.ChatLayout{}, err
	}
	return layout, tx.Commit(ctx)
}
