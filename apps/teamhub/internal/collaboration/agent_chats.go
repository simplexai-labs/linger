package collaboration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/agentruntimestate"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/idempotency"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/ids"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/roomcreation"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/tenantmembership"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

// CreateAgentChat creates a private top-level Room without opening or modifying the primary pair.
func (s *Service) CreateAgentChat(ctx context.Context, accountID, tenantID string, req httpapi.AgentChatCreateRequest, key string) (idempotency.Result, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return idempotency.Result{}, err
	}
	defer tx.Rollback(ctx)
	scope := idempotency.AccountKey(accountID, "createAgentChat:"+tenantID, key)
	hash := idempotency.HashRequest(req)
	if err := idempotency.Lock(ctx, tx, scope); err != nil {
		return idempotency.Result{}, err
	}
	q := s.queries.WithTx(tx)
	human, err := q.GetHumanActor(ctx, store.GetHumanActorParams{TenantID: tenantID, AccountID: textValue(accountID)})
	if err != nil {
		return idempotency.Result{}, err
	}
	if replay, found, err := idempotency.Replay(ctx, tx, scope, hash); err != nil {
		return idempotency.Result{}, err
	} else if found {
		return replay, tx.Commit(ctx)
	}
	if req.Kind == "fork" {
		membershipRoom, _, err := mentionMembershipRoom(ctx, q, *req.OriginRoomId)
		if err != nil {
			return idempotency.Result{}, err
		}
		if err := roomcreation.LockMemberships(ctx, q, *req.OriginRoomId, membershipRoom); err != nil {
			return idempotency.Result{}, err
		}
	}
	if err := tenantmembership.LockAgent(ctx, q, req.AgentActorId); err != nil {
		return idempotency.Result{}, err
	}
	chat := store.CreateAgentChatParams{
		TenantID: tenantID, HumanActorID: human.ID, AgentActorID: req.AgentActorId,
		SessionKind: string(req.Kind), Title: "Side chat",
	}
	if req.Kind == "fork" {
		chat.Title = "Fork chat"
		origin, err := q.GetRoomForAccount(ctx, store.GetRoomForAccountParams{ID: *req.OriginRoomId, AccountID: textValue(accountID)})
		if err != nil {
			return idempotency.Result{}, err
		}
		if origin.TenantID != tenantID {
			return idempotency.Result{}, pgx.ErrNoRows
		}
		chat.VisiblePrefix, err = q.FreezeAgentChatPrefix(ctx, store.FreezeAgentChatPrefixParams{
			TenantID: tenantID, RoomID: origin.ID, MessageID: *req.OriginMessageId, HumanActorID: human.ID, AgentActorID: req.AgentActorId,
		})
		if err != nil {
			return idempotency.Result{}, err
		}
		chat.SnapshotID = textValue(ids.New("snapshot"))
		chat.OriginRoomID = textValue(origin.ID)
		chat.OriginMessageID = textValue(*req.OriginMessageId)
	}
	peer, err := q.GetVisibleActiveAgentForDirectRoom(ctx, store.GetVisibleActiveAgentForDirectRoomParams{
		TenantID: tenantID, HumanActorID: human.ID, AgentActorID: req.AgentActorId,
	})
	if err != nil {
		return idempotency.Result{}, err
	}
	if req.Title != nil {
		chat.Title = strings.TrimSpace(*req.Title)
	} else {
		title := []rune(chat.Title + " · " + peer.DisplayName)
		chat.Title = string(title[:min(roomcreation.MaxNameRunes, len(title))])
	}
	created, err := roomcreation.Create(ctx, q, roomcreation.Spec{
		TenantID: tenantID, Name: chat.Title, Creator: human, Owner: human,
		MemberActorIDs: []string{req.AgentActorId}, AgentsAuthorized: true, SuppressAgentMetaContexts: true,
	})
	if err != nil {
		return idempotency.Result{}, err
	}
	chat.RoomID = created.Room.ID
	row, err := q.CreateAgentChat(ctx, chat)
	if err != nil {
		return idempotency.Result{}, err
	}
	if err := agentruntimestate.EnsurePerRoomMetaContexts(ctx, q, req.AgentActorId); err != nil {
		return idempotency.Result{}, err
	}
	room := roomModel(created.Room, human)
	room.DirectPeerActive = new(true)
	if err := applyAgentChat(&room, row); err != nil {
		return idempotency.Result{}, err
	}
	body, err := json.Marshal(room)
	if err != nil {
		return idempotency.Result{}, err
	}
	if err := idempotency.Save(ctx, tx, scope, hash, idempotency.Record{ResourceID: room.Id, Status: http.StatusCreated, Body: body}); err != nil {
		return idempotency.Result{}, err
	}
	return idempotency.Result{Status: http.StatusCreated, Body: body}, tx.Commit(ctx)
}

func applyAgentChat(room *httpapi.Room, chat store.AgentChat) error {
	kind := httpapi.AgentChatKind(chat.SessionKind)
	room.SessionKind, room.Title, room.AgentActorId = &kind, &chat.Title, &chat.AgentActorID
	if chat.SnapshotID.Valid {
		room.Origin = &httpapi.AgentChatOrigin{RoomId: chat.OriginRoomID.String, MessageId: chat.OriginMessageID.String, SnapshotId: chat.SnapshotID.String}
		return json.Unmarshal(chat.VisiblePrefix, &room.Origin.Messages)
	}
	return nil
}
