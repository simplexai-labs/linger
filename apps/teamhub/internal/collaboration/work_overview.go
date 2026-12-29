package collaboration

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

// WorkOverview reads both collections from one snapshot. Room events are
// invalidations only and can never restore a settled decision.
func (s *Service) WorkOverview(ctx context.Context, tenantID, actorID, takeoverRunID string) (httpapi.WorkOverview, error) {
	var result httpapi.WorkOverview
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	rows, err := q.ListLiveWork(ctx, store.ListLiveWorkParams{TenantID: tenantID, ActorID: actorID})
	if err != nil {
		return result, err
	}
	var ids []string
	for _, row := range rows {
		if row.RunID != "" && row.Status != "failed" {
			ids = append(ids, row.RunID)
		}
	}
	events, err := q.ListBackgroundTaskRunLiveEvents(ctx, ids)
	if err != nil {
		return result, err
	}
	byRun := make(map[string][]store.ListBackgroundTaskRunLiveEventsRow)
	for _, event := range events {
		byRun[event.LocalRunID] = append(byRun[event.LocalRunID], event)
	}
	actions, err := q.ListPersonalActions(ctx, store.ListPersonalActionsParams{TenantID: tenantID, ActorID: actorID})
	if err != nil {
		return result, err
	}
	result.NeedsYou = make([]httpapi.PersonalAction, 0, len(actions))
	waiting := make(map[string]bool)
	for _, row := range actions {
		action := httpapi.PersonalAction{Kind: row.Kind, RoomId: row.RoomID, RoomName: row.RoomName, DecisionId: &row.ID, MessageId: &row.MessageID}
		if row.AlterEgoTaskID.Valid {
			action.TaskId = &row.AlterEgoTaskID.String
		}
		if row.ExpiresAt.Valid {
			action.ExpiresAt = &row.ExpiresAt.Time
		}
		if row.RunID != "" {
			waiting[row.RunID] = true
		}
		result.NeedsYou = append(result.NeedsYou, action)
	}
	if takeoverRunID != "" {
		room, err := q.GetPersonalTakeover(ctx, store.GetPersonalTakeoverParams{TenantID: tenantID, ActorID: actorID, RunID: takeoverRunID})
		if err == nil {
			action := httpapi.PersonalAction{Kind: "browser_takeover", RoomId: room.ID, RoomName: room.Name}
			if room.TaskID.Valid {
				action.TaskId = &room.TaskID.String
			}
			result.NeedsYou = append(result.NeedsYou, action)
			waiting[takeoverRunID] = true
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return result, err
		}
	}
	result.LiveCenter = make([]httpapi.LiveWork, 0, len(rows))
	for _, row := range rows {
		item := httpapi.LiveWork{RoomId: row.RoomID, RoomName: row.RoomName, Status: row.Status, Title: row.Title}
		if row.TaskID != "" {
			item.TaskId = &row.TaskID
		}
		if row.MessageID != "" {
			item.MessageId = &row.MessageID
		}
		if row.RunID != "" {
			item.RunId = &row.RunID
			item.AgentActorId = &row.AgentActorID
			if row.Status != "failed" {
				item.Status = string(deriveBackgroundTaskLiveStatus("", row.Status, byRun[row.RunID]).Status)
				if item.Status == "pending" {
					item.Status = "queued"
				}
				if waiting[row.RunID] {
					item.Status = "waiting_for_approval"
				}
			}
		}
		item.Category = liveCategory(item.Status)
		result.LiveCenter = append(result.LiveCenter, item)
	}
	if err := tx.Commit(ctx); err != nil {
		return result, err
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return result, err
	}
	result.Revision = fmt.Sprintf("%x", sha256.Sum256(payload))
	result.SnapshotAt = time.Now().UTC()
	return result, nil
}

func liveCategory(status string) httpapi.LiveWorkCategory {
	switch status {
	case "queued", "loading_local_model", "yielded":
		return "queued"
	case "waiting_for_approval", "waiting_background":
		return "waiting"
	case "failed":
		return "failed"
	default:
		return "running"
	}
}
