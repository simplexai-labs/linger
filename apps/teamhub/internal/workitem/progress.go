package workitem

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/account"
	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

func progressDelta(progress string) int64 {
	switch progress {
	case "submitted", "deliverable_accepted":
		return 1
	}
	return 0
}

func checkParent(id string, ancestors []string) error {
	if len(ancestors) == 0 {
		return ErrNotFound
	}
	if slices.Contains(ancestors, id) {
		return ErrInvalid
	}
	return nil
}

func setLinks(ctx context.Context, q *store.Queries, item store.WorkItem, actorID string, parent *string, rooms *[]string) error {
	if parent != nil {
		if *parent != "" {
			ancestors, err := q.WorkItemAncestors(ctx, store.WorkItemAncestorsParams{ParentID: *parent, TenantID: item.TenantID})
			if err != nil {
				return err
			}
			if err := checkParent(item.ID, ancestors); err != nil {
				return err
			}
		}
		if err := q.SetWorkItemParent(ctx, store.SetWorkItemParentParams{ItemID: item.ID, ParentID: *parent}); err != nil {
			return err
		}
	}
	if rooms == nil {
		return nil
	}
	if len(*rooms) > 50 {
		return ErrInvalid
	}
	if err := q.ClearVisibleWorkItemSessions(ctx, store.ClearVisibleWorkItemSessionsParams{ItemID: item.ID, ActorID: actorID}); err != nil {
		return err
	}
	n, err := q.LinkWorkItemSessions(ctx, store.LinkWorkItemSessionsParams{ItemID: item.ID, ActorID: actorID, TenantID: item.TenantID, RoomIds: *rooms})
	if err != nil {
		return err
	}
	if n != int64(len(*rooms)) {
		return ErrInvalid
	}
	return nil
}

func humanItems(ctx context.Context, q *store.Queries, records []store.WorkItem, actorID string) ([]Item, error) {
	items, err := loadItems(ctx, q, records)
	if err != nil || len(items) == 0 {
		return items, err
	}
	ids := make([]string, len(items))
	byID := make(map[string]*Item, len(items))
	for i := range items {
		ids[i] = items[i].ID
		byID[ids[i]] = &items[i]
		items[i].LastProgressAt = records[i].LastProgressAt.Time.UTC()
		items[i].ProgressRevision = records[i].ProgressRevision
	}
	links, err := q.ListHumanWorkItemLinks(ctx, store.ListHumanWorkItemLinksParams{ItemIds: ids, ActorID: actorID})
	if err != nil {
		return nil, err
	}
	for _, link := range links {
		item := byID[link.ID]
		if link.ParentID.Valid {
			item.ParentWorkItemID = &link.ParentID.String
		}
		item.ChildWorkItemIDs = link.ChildIds
		item.SessionRoomIDs = link.RoomIds
		if link.RemindedAt.Valid {
			item.StaleReminderAt = &link.RemindedAt.Time
		}
	}
	return items, nil
}

const staleWindow = 72 * time.Hour

// ScanStale locks a bounded batch and publishes a refresh only for newly
// inserted reminders. The Work Item itself is never touched by a scan.
func (s *Service) ScanStale(ctx context.Context, now time.Time) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	rows, err := q.ListStaleWorkRecipients(ctx, pgtype.Timestamptz{Time: now.UTC().Add(-staleWindow), Valid: true})
	if err != nil {
		return false, err
	}
	if err := publishStale(ctx, q, rows, now); err != nil {
		return false, err
	}
	return len(rows) > 0, tx.Commit(ctx)
}

type reminderStore interface {
	InsertStaleWorkReminder(context.Context, store.InsertStaleWorkReminderParams) (int64, error)
}

func insertStale(ctx context.Context, q reminderStore, row store.ListStaleWorkRecipientsRow, now time.Time) (bool, error) {
	n, err := q.InsertStaleWorkReminder(ctx, store.InsertStaleWorkReminderParams{
		WorkItemID: row.ID, ProgressRevision: row.ProgressRevision, RecipientActorID: row.RecipientActorID,
		RemindedAt: pgtype.Timestamptz{Time: now.UTC(), Valid: true},
	})
	return n > 0, err
}

func publishStale(ctx context.Context, q *store.Queries, rows []store.ListStaleWorkRecipientsRow, now time.Time) error {
	tenants := make(map[string]bool)
	for _, row := range rows {
		inserted, err := insertStale(ctx, q, row, now)
		if err != nil {
			return err
		}
		if inserted && !tenants[row.TenantID] {
			if err := account.PublishTenantChange(ctx, q, row.TenantID, "tenant.work-items.changed"); err != nil {
				return err
			}
			tenants[row.TenantID] = true
		}
	}
	return nil
}
