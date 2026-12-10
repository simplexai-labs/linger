-- name: GetRoomHistoryClearState :one
SELECT history_cleared_through_room_seq,
       (
         next_room_seq > history_cleared_through_room_seq
         OR EXISTS (
           SELECT 1 FROM rooms child
           WHERE child.parent_room_id=rooms.id
             AND child.deleted_at IS NULL
             AND child.deletion_started_at IS NULL
             AND child.next_room_seq > child.history_cleared_through_room_seq
         )
       )::boolean AS has_visible_history
FROM rooms
WHERE id=sqlc.arg(room_id)::text
  AND deleted_at IS NULL
  AND deletion_started_at IS NULL;

-- name: SetRoomHistoryClearCutoff :exec
UPDATE rooms
SET history_cleared_through_room_seq=sqlc.arg(room_seq)::bigint,
    updated_at=clock_timestamp()
WHERE id=sqlc.arg(room_id)::text
  AND history_cleared_through_room_seq<sqlc.arg(room_seq)::bigint;

-- name: LockHistoryClearRooms :many
-- Lock the Direct Room and its Thread Rooms in one deterministic pass before
-- appending any history-clear event. NO KEY UPDATE stays compatible with the
-- KEY SHARE locks taken by Agent Thread readers.
SELECT id
FROM rooms
WHERE (
    id=sqlc.arg(room_id)::text
    OR parent_room_id=sqlc.arg(room_id)::text
  )
  AND deleted_at IS NULL
  AND deletion_started_at IS NULL
ORDER BY id
FOR NO KEY UPDATE;

-- name: MarkRoomRunsCleared :exec
UPDATE agent_local_runs run
SET history_cleared_at=clock_timestamp(),
    updated_at=clock_timestamp()
FROM agent_execution_contexts context
WHERE context.context_key=run.context_key
  AND context.context_kind='meta'
  AND (
    context.room_id=sqlc.arg(room_id)::text
    OR context.room_id IN (
      SELECT id FROM rooms
      WHERE parent_room_id=sqlc.arg(room_id)::text
        AND deleted_at IS NULL AND deletion_started_at IS NULL
    )
  )
  AND run.status IN ('succeeded','failed','canceled')
  AND run.history_cleared_at IS NULL;

-- name: MarkRoomVoiceSessionsCleared :exec
UPDATE voice_sessions
SET history_cleared_at=clock_timestamp(),
    updated_at=clock_timestamp()
WHERE room_id IN (
    SELECT id FROM rooms
    WHERE id=sqlc.arg(room_id)::text OR (parent_room_id=sqlc.arg(room_id)::text AND deleted_at IS NULL AND deletion_started_at IS NULL)
  )
  AND purpose='chat_live'
  AND status='closed'
  AND history_cleared_at IS NULL;

-- name: ResetRoomConversationWindowProgress :exec
UPDATE proactive_conversation_windows
SET judged_count=0,
    updated_at=now()
WHERE room_id=sqlc.arg(room_id)::text;

-- name: DeleteUndeliveredRoomReviewWakes :exec
DELETE FROM proactive_pending_wakes
WHERE room_id=sqlc.arg(room_id)::text
  AND delivered_at IS NULL
  AND source='review';

-- name: HasActiveRoomHistoryClearWork :one
SELECT EXISTS(
  SELECT 1
  FROM agent_local_runs run
  JOIN agent_execution_contexts context ON context.context_key=run.context_key
  WHERE context.context_kind='meta'
    AND (
      context.room_id=sqlc.arg(room_id)::text
      OR context.room_id IN (
        SELECT id FROM rooms
        WHERE parent_room_id=sqlc.arg(room_id)::text
          AND deleted_at IS NULL AND deletion_started_at IS NULL
      )
    )
    AND run.status IN ('queued','running')
) OR EXISTS(
  SELECT 1
  FROM voice_sessions voice
  WHERE voice.room_id IN (
      SELECT id FROM rooms
      WHERE id=sqlc.arg(room_id)::text OR (parent_room_id=sqlc.arg(room_id)::text AND deleted_at IS NULL AND deletion_started_at IS NULL)
    )
    AND voice.purpose='chat_live'
    AND voice.status IN ('provisioning','connected','reconnecting','closing')
) OR EXISTS(
  SELECT 1
  FROM decisions decision
  WHERE decision.room_id IN (
      SELECT id FROM rooms
      WHERE id=sqlc.arg(room_id)::text OR (parent_room_id=sqlc.arg(room_id)::text AND deleted_at IS NULL AND deletion_started_at IS NULL)
    )
    AND (
      decision.status='pending'
      OR (decision.kind='connection_auth' AND decision.status='authorizing')
    )
    AND (decision.expires_at IS NULL OR decision.expires_at>clock_timestamp())
) OR EXISTS(
  SELECT 1
  FROM agent_presentation_sequences sequence
  WHERE sequence.room_id IN (
      SELECT id FROM rooms
      WHERE id=sqlc.arg(room_id)::text OR (parent_room_id=sqlc.arg(room_id)::text AND deleted_at IS NULL AND deletion_started_at IS NULL)
    )
    AND sequence.status IN ('pending','delivering')
) OR EXISTS(
  SELECT 1
  FROM decisions decision
  WHERE decision.room_id IN (
      SELECT id FROM rooms
      WHERE id=sqlc.arg(room_id)::text OR (parent_room_id=sqlc.arg(room_id)::text AND deleted_at IS NULL AND deletion_started_at IS NULL)
    )
    AND decision.kind IN ('connector_write','agent_change')
    AND decision.status IN ('approved','executing')
);
