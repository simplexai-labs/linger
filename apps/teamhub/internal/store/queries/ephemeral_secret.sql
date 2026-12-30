-- name: InsertEphemeralSecret :one
INSERT INTO ephemeral_secrets (
  id, decision_id, tenant_id, room_id, agent_actor_id, alter_ego_task_id, ciphertext, expires_at
) VALUES (
  sqlc.arg(id)::text,
  sqlc.arg(decision_id)::text,
  sqlc.arg(tenant_id)::text,
  sqlc.arg(room_id)::text,
  sqlc.arg(agent_actor_id)::text,
  sqlc.narg(alter_ego_task_id)::text,
  sqlc.arg(ciphertext)::bytea,
  sqlc.arg(expires_at)::timestamptz
)
RETURNING id, decision_id, expires_at;

-- name: BurnEphemeralSecret :one
WITH locked AS (
  SELECT id, decision_id, ciphertext, expires_at
  FROM ephemeral_secrets
  WHERE id = sqlc.arg(id)::text
    AND tenant_id = sqlc.arg(tenant_id)::text
    AND agent_actor_id = sqlc.arg(agent_actor_id)::text
    AND alter_ego_task_id IS NOT DISTINCT FROM sqlc.narg(alter_ego_task_id)::text
    AND consumed_at IS NULL
    AND expires_at > clock_timestamp()
  FOR UPDATE
)
UPDATE ephemeral_secrets target
SET consumed_at = clock_timestamp(),
    ciphertext = NULL
FROM locked
WHERE target.id = locked.id
RETURNING locked.id, locked.decision_id, locked.ciphertext, locked.expires_at;
