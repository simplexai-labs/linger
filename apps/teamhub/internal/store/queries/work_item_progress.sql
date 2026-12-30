-- name: LockWorkItemHierarchy :exec
-- Serialize graph edits before taking any child row lock. The ancestor read
-- runs in a separate statement with a fresh READ COMMITTED snapshot.
SELECT pg_advisory_xact_lock(hashtextextended('work-item-tree:' || w.tenant_id, 0))
FROM work_items w JOIN actors a ON a.tenant_id=w.tenant_id
WHERE w.id=sqlc.arg(item_id)::text AND a.account_id=sqlc.arg(account_id)::text AND a.kind='human';

-- name: WorkItemAncestors :many
WITH RECURSIVE ancestors AS (
    SELECT w.id, w.parent_work_item_id FROM work_items w
    WHERE w.id=sqlc.arg(parent_id)::text AND w.tenant_id=sqlc.arg(tenant_id)::text AND w.archived_at IS NULL
    UNION
    SELECT parent.id, parent.parent_work_item_id FROM work_items parent
    JOIN ancestors child ON child.parent_work_item_id=parent.id
)
SELECT id FROM ancestors;

-- name: SetWorkItemParent :exec
UPDATE work_items SET parent_work_item_id=nullif(sqlc.arg(parent_id)::text,'')
WHERE id=sqlc.arg(item_id)::text;

-- name: ClearVisibleWorkItemSessions :exec
DELETE FROM work_item_session_links link USING active_room_members member
WHERE link.work_item_id=sqlc.arg(item_id)::text AND member.actor_id=sqlc.arg(actor_id)::text
  AND member.room_id=collaboration_membership_room_id(link.room_id)
  AND room_actor_participating(link.room_id,member.actor_id);

-- name: LinkWorkItemSessions :execrows
INSERT INTO work_item_session_links(work_item_id,tenant_id,room_id)
SELECT sqlc.arg(item_id)::text,r.tenant_id,r.id
FROM rooms r JOIN active_room_members member ON member.room_id=collaboration_membership_room_id(r.id)
WHERE r.id=ANY(sqlc.arg(room_ids)::text[]) AND r.tenant_id=sqlc.arg(tenant_id)::text
  AND r.deleted_at IS NULL AND r.deletion_started_at IS NULL
  AND member.actor_id=sqlc.arg(actor_id)::text AND room_actor_participating(r.id, member.actor_id);

-- name: ListHumanWorkItemLinks :many
-- Human visibility is tenant-wide for Work Items. Additional conversations
-- are narrower and must never grant access to a Room through a Work Item.
SELECT w.id, parent.id AS parent_id, reminder.reminded_at,
    ARRAY(SELECT child.id FROM work_items child WHERE child.parent_work_item_id=w.id
      AND child.tenant_id=human.tenant_id AND child.archived_at IS NULL ORDER BY child.number)::text[] AS child_ids,
    ARRAY(SELECT r.id FROM work_item_session_links link JOIN rooms r ON r.id=link.room_id
      JOIN active_room_members member ON member.room_id=collaboration_membership_room_id(r.id)
      WHERE link.work_item_id=w.id AND member.actor_id=human.id
        AND r.deleted_at IS NULL AND r.deletion_started_at IS NULL
        AND room_actor_participating(r.id,human.id) ORDER BY r.id)::text[] AS room_ids
FROM work_items w JOIN actors human ON human.tenant_id=w.tenant_id AND human.kind='human'
LEFT JOIN work_items parent ON parent.id=w.parent_work_item_id AND parent.tenant_id=human.tenant_id AND parent.archived_at IS NULL
LEFT JOIN work_item_stale_reminders reminder ON reminder.work_item_id=w.id AND reminder.progress_revision=w.progress_revision
  AND reminder.recipient_actor_id=human.id AND w.archived_at IS NULL AND w.state<>'resolved'
WHERE w.id=ANY(sqlc.arg(item_ids)::text[]) AND human.id=sqlc.arg(actor_id)::text;

-- name: ListStaleWorkRecipients :many
SELECT w.id, w.tenant_id, w.progress_revision, human.id AS recipient_actor_id
FROM work_items w
JOIN actors human ON human.tenant_id=w.tenant_id AND human.kind='human' AND human.account_id IS NOT NULL
WHERE w.archived_at IS NULL AND w.state<>'resolved' AND w.last_progress_at<=sqlc.arg(cutoff)::timestamptz
  AND (human.id=w.created_by_actor_id OR EXISTS (
    SELECT 1 FROM work_item_assignments a LEFT JOIN agent_registrations agent ON agent.actor_id=a.actor_id
    WHERE a.work_item_id=w.id AND human.id IN (a.actor_id,agent.created_by_actor_id)
  ) OR EXISTS (SELECT 1 FROM agent_registrations creator WHERE creator.actor_id=w.created_by_actor_id
        AND creator.created_by_actor_id=human.id))
  AND NOT EXISTS (SELECT 1 FROM work_item_stale_reminders sent WHERE sent.work_item_id=w.id
    AND sent.progress_revision=w.progress_revision AND sent.recipient_actor_id=human.id)
ORDER BY w.last_progress_at,w.id,human.id LIMIT 200 FOR UPDATE OF w SKIP LOCKED;

-- name: InsertStaleWorkReminder :execrows
INSERT INTO work_item_stale_reminders (work_item_id,progress_revision,recipient_actor_id,reminded_at)
VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING;
