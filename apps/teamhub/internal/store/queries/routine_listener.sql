-- name: InsertRoomRoutineListener :one
INSERT INTO room_routine_listeners (
    id, tenant_id, room_id, routine_id, ordinal, kind, connection_id,
    poll_cursor, poll_next_at, poll_interval_seconds
) VALUES (
    sqlc.arg(id), sqlc.arg(tenant_id), sqlc.arg(room_id), sqlc.arg(routine_id),
    sqlc.arg(ordinal), sqlc.arg(kind), sqlc.arg(connection_id),
    sqlc.narg(poll_cursor), sqlc.narg(poll_next_at), sqlc.narg(poll_interval_seconds)
)
RETURNING *;

-- name: GetRoomRoutineListener :one
SELECT *
FROM room_routine_listeners
WHERE id=sqlc.arg(id)::text
FOR UPDATE;

-- name: DelayRoutineListenerPoll :exec
-- A failed poll keeps its cursor and tries again after poll_next_at.
UPDATE room_routine_listeners
SET poll_next_at=sqlc.arg(poll_next_at)::timestamptz,
    updated_at=clock_timestamp()
WHERE id=sqlc.arg(id)::text;

-- name: LockInvalidRoutineListeners :many
-- Listener Routines whose connection is no longer active or no longer granted
-- to the Agent they serve. A binding or Routine that a poll or a write holds is
-- skipped, never waited for; a later sweep takes it.
SELECT listener.routine_id
FROM room_routine_listeners listener
JOIN room_reminders reminder ON reminder.id=listener.routine_id
WHERE NOT EXISTS (
    SELECT 1
    FROM external_connection_agent_grants delegation
    JOIN external_connections conn ON conn.id=delegation.connection_id AND conn.status='active'
    WHERE delegation.connection_id=listener.connection_id
      AND delegation.agent_actor_id=reminder.mention_actor_id
      AND delegation.tenant_id=listener.tenant_id
      AND delegation.status='active'
  )
FOR UPDATE OF listener, reminder SKIP LOCKED;

-- name: DeleteRoomRemindersByID :many
DELETE FROM room_reminders
WHERE id=ANY(sqlc.arg(ids)::text[])
RETURNING *;

-- name: ListDueListenerPolls :many
SELECT listener.*, reminder.enabled AS routine_enabled
FROM room_routine_listeners listener
JOIN room_reminders reminder ON reminder.id=listener.routine_id
WHERE listener.poll_next_at IS NOT NULL
  AND listener.poll_next_at<=clock_timestamp()
ORDER BY listener.poll_next_at, listener.id;

-- name: ResumeRoomRoutineListeners :exec
UPDATE room_routine_listeners
SET poll_next_at=clock_timestamp(),
    updated_at=clock_timestamp()
WHERE routine_id=sqlc.arg(routine_id)::text
  AND tenant_id=sqlc.arg(tenant_id)::text;

-- name: AdvanceRoutineListenerPoll :exec
UPDATE room_routine_listeners
SET poll_cursor=sqlc.narg(poll_cursor),
    poll_next_at=sqlc.arg(poll_next_at)::timestamptz,
    updated_at=clock_timestamp()
WHERE id=sqlc.arg(id)::text;

-- name: LockGrantedConnectionForListener :one
SELECT conn.id, conn.upstream_connection_id, conn.provider, conn.status,
       delegation.id AS grant_id, delegation.revision AS grant_revision
FROM external_connection_agent_grants delegation
JOIN external_connections conn ON conn.id=delegation.connection_id
JOIN agent_registrations registration
  ON registration.actor_id=delegation.agent_actor_id
 AND registration.tenant_id=delegation.tenant_id
WHERE delegation.connection_id=sqlc.arg(connection_id)::text
  AND delegation.agent_actor_id=sqlc.arg(agent_actor_id)::text
  AND delegation.tenant_id=sqlc.arg(tenant_id)::text
  AND delegation.status='active'
  AND registration.status='active'
  AND conn.status='active'
FOR SHARE OF delegation, conn, registration;

-- name: ClaimRoutineEventDelivery :execrows
INSERT INTO routine_event_deliveries (
    routine_id, source, upstream_event_id
) VALUES (
    sqlc.arg(routine_id), sqlc.arg(source), sqlc.arg(upstream_event_id)
)
ON CONFLICT (routine_id, source, upstream_event_id) DO NOTHING;

-- name: RecordRoutineOutcome :exec
INSERT INTO routine_outcomes (routine_id,binding_id,tier,outcome,reason_code,last_success_at)
VALUES (sqlc.arg(routine_id),sqlc.arg(binding_id),sqlc.arg(tier),sqlc.arg(outcome),sqlc.arg(reason_code),
  CASE WHEN sqlc.arg(outcome)::text='succeeded' THEN clock_timestamp() END)
ON CONFLICT (routine_id,binding_id,tier) DO UPDATE SET outcome=excluded.outcome,reason_code=excluded.reason_code,
  last_success_at=coalesce(excluded.last_success_at,routine_outcomes.last_success_at);

-- name: ListVisibleAutomations :many
WITH entries AS (
    SELECT rr.id AS routine_id, ''::text AS binding_id, 'P0'::text AS tier FROM room_reminders rr
    WHERE rr.tenant_id=sqlc.arg(tenant_id)::text AND rr.cadence_kind IS NOT NULL
    UNION ALL
    SELECT l.routine_id,l.id,'P1'::text FROM room_routine_listeners l WHERE l.tenant_id=sqlc.arg(tenant_id)::text
    UNION ALL
    SELECT l.routine_id,l.id,'P2'::text FROM room_routine_listeners l WHERE l.tenant_id=sqlc.arg(tenant_id)::text
)
SELECT sqlc.embed(reminder), room.name AS room_name, e.tier,
  (e.tier||':'||e.routine_id||':'||e.binding_id)::text AS entry_id,
  coalesce(l.ordinal,0)::int AS ordinal,coalesce(l.poll_interval_seconds,0)::int AS interval_seconds,l.poll_next_at,
  (conn.id IS NOT NULL AND registration.actor_id IS NOT NULL)::boolean AS connected,
  coalesce(result.outcome,'never')::text AS outcome,coalesce(result.reason_code,'')::text AS reason_code,result.last_success_at
FROM entries e JOIN room_reminders reminder ON reminder.id=e.routine_id
JOIN rooms room ON room.id=reminder.room_id AND room.tenant_id=reminder.tenant_id
JOIN active_room_members member ON member.room_id=room.id AND member.actor_id=sqlc.arg(actor_id)::text
LEFT JOIN room_routine_listeners l ON l.id=e.binding_id
LEFT JOIN external_connections conn ON conn.id=l.connection_id AND conn.status='active'
LEFT JOIN external_connection_agent_grants delegation ON delegation.connection_id=l.connection_id
  AND delegation.agent_actor_id=reminder.mention_actor_id AND delegation.status='active' AND delegation.tenant_id=l.tenant_id
LEFT JOIN agent_registrations registration ON registration.actor_id=delegation.agent_actor_id
  AND registration.tenant_id=l.tenant_id AND registration.status='active'
LEFT JOIN routine_outcomes result ON result.routine_id=e.routine_id AND result.binding_id=e.binding_id AND result.tier=e.tier
WHERE room.deleted_at IS NULL AND room.deletion_started_at IS NULL AND room_actor_participating(room.id,member.actor_id)
  AND (e.tier||':'||e.routine_id||':'||e.binding_id)>sqlc.arg(after_id)::text
ORDER BY entry_id LIMIT sqlc.arg(page_limit)::int;
>>>>>>> 288f0a0e0492f6da98f4143713e58d80406b86df
