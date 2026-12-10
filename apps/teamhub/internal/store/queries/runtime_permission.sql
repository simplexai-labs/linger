-- name: LockRuntimePermissionForConsumption :one
SELECT d.id, d.tenant_id, d.requested_by_actor_id, d.message_id, d.room_id,
       (d.alter_ego_task_id IS NULL)::boolean AS cutoff_required
FROM decisions d
JOIN messages message ON message.id=d.message_id
JOIN rooms room ON room.id=message.room_id AND room.tenant_id=message.tenant_id
WHERE d.kind='runtime_permission'
  AND d.request->>'context_key'=sqlc.arg(context_key)::text
  AND d.request->>'action_digest'=sqlc.arg(action_digest)::text
  AND d.status='approved'
  AND coalesce(d.answer->>'approval_scope','') IN ('','once')
  AND d.expires_at>clock_timestamp()
  AND (d.alter_ego_task_id IS NOT NULL OR message.room_seq>coalesce(room.history_cleared_through_room_seq,0))
ORDER BY d.decided_at
LIMIT 1
FOR UPDATE OF d SKIP LOCKED;

-- name: ConsumeRuntimePermissionDecision :execrows
UPDATE decisions
SET status='consumed', finished_at=clock_timestamp()
WHERE id=sqlc.arg(decision_id)::text AND status='approved' AND expires_at>clock_timestamp();

-- name: FindClaimedRuntimeComputerTaskApproval :one
SELECT d.id, d.room_id, d.message_id,
       (d.alter_ego_task_id IS NULL)::boolean AS cutoff_required
FROM decisions d
JOIN messages message ON message.id=d.message_id
JOIN rooms room ON room.id=message.room_id AND room.tenant_id=message.tenant_id
WHERE d.kind='runtime_permission'
  AND d.request->>'context_key'=sqlc.arg(context_key)::text
  AND lower(d.view->'computer_app'->>'bundle_id')=lower(sqlc.arg(bundle_id)::text)
  AND d.status='consumed'
  AND d.answer->>'approval_scope'='task'
  AND (d.expires_at IS NULL OR d.expires_at>clock_timestamp())
  AND (
    d.result->>'claimed_run_id'=sqlc.arg(run_id)::text
    OR (coalesce(d.result->>'claimed_run_id','')='' AND d.request->'runtime'->>'execution_run_ref'=sqlc.arg(run_id)::text)
  )
  AND (d.alter_ego_task_id IS NOT NULL OR message.room_seq>coalesce(room.history_cleared_through_room_seq,0))
  AND NOT EXISTS (
    SELECT 1 FROM decisions newer
    WHERE newer.kind='runtime_permission'
      AND newer.request->>'context_key'=sqlc.arg(context_key)::text
      AND lower(newer.view->'computer_app'->>'bundle_id')=lower(sqlc.arg(bundle_id)::text)
      AND newer.status='denied'
      AND newer.decided_at > d.decided_at
  )
ORDER BY d.decided_at DESC
LIMIT 1;

-- name: LockRuntimeComputerTaskApproval :one
SELECT d.id, d.tenant_id, d.requested_by_actor_id, d.message_id, d.room_id,
       (d.alter_ego_task_id IS NULL)::boolean AS cutoff_required
FROM decisions d
JOIN messages message ON message.id=d.message_id
JOIN rooms room ON room.id=message.room_id AND room.tenant_id=message.tenant_id
WHERE d.kind='runtime_permission'
  AND d.request->>'context_key'=sqlc.arg(context_key)::text
  AND lower(d.view->'computer_app'->>'bundle_id')=lower(sqlc.arg(bundle_id)::text)
  AND d.status='approved'
  AND d.answer->>'approval_scope'='task'
  AND (d.expires_at IS NULL OR d.expires_at>clock_timestamp())
  AND (d.alter_ego_task_id IS NOT NULL OR message.room_seq>coalesce(room.history_cleared_through_room_seq,0))
  AND NOT EXISTS (
    SELECT 1 FROM decisions newer
    WHERE newer.kind='runtime_permission'
      AND newer.request->>'context_key'=sqlc.arg(context_key)::text
      AND lower(newer.view->'computer_app'->>'bundle_id')=lower(sqlc.arg(bundle_id)::text)
      AND newer.status='denied'
      AND newer.decided_at > d.decided_at
  )
ORDER BY d.decided_at DESC
LIMIT 1
FOR UPDATE OF d;

-- name: ClaimRuntimeComputerTaskApprovalDecision :execrows
UPDATE decisions
SET status='consumed',
    finished_at=clock_timestamp(),
    result=coalesce(result, '{}'::jsonb) || jsonb_build_object('claimed_run_id', sqlc.arg(run_id)::text)
WHERE id=sqlc.arg(decision_id)::text AND status='approved' AND (expires_at IS NULL OR expires_at>clock_timestamp());
