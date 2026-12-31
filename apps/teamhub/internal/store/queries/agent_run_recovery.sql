-- name: PauseCodexRun :exec
INSERT INTO agent_run_recoveries (run_id,session_revision,input_sequence)
SELECT r.run_id,
    CASE WHEN c.session_thread_id<>'' AND (
      c.session_provider_kind='codex' OR
      (c.session_provider_kind='local' AND
        CASE WHEN c.session_schema_version=2 THEN c.session->'nativeSession'->>'provider'
             ELSE c.session->>'provider' END='codex')
    ) THEN sqlc.arg(session_revision)::bigint ELSE 0 END,c.next_input_sequence
FROM agent_local_runs r JOIN agent_execution_contexts c ON c.context_key=r.context_key
WHERE r.run_id=sqlc.arg(run_id)::text AND r.status='failed';

-- name: ReadCodexRecovery :one
WITH target_room AS (
    SELECT id,tenant_id,(CASE WHEN parent_room_id IS NULL THEN 'room:' ELSE 'thread:' END || id)::text AS inbox_id
    FROM rooms WHERE id=sqlc.arg(room_id)::text
)
SELECT recovery.state,recovery.revision,recovery.continuation_run_id,r.terminal,c.context_key,room.inbox_id,
    COALESCE(recovery.state='paused' AND NOT r.cancellation_requested
      AND recovery.session_revision>0 AND recovery.session_revision=c.session_revision
      AND recovery.input_sequence=c.next_input_sequence
      AND c.session IS NOT NULL AND c.session_thread_id<>''
      AND c.session_configuration_revision=r.claim_configuration_revision
      AND agent.configuration_revision=r.claim_configuration_revision
      AND agent.local_runtime_type='codex'
      AND agent_context_can_receive_inbox(c.context_key,room.inbox_id)
      AND NOT EXISTS (SELECT 1 FROM agent_local_runs newer
        WHERE newer.context_key=r.context_key AND newer.run_id<>r.run_id
          AND (newer.status IN ('queued','running') OR newer.created_at>r.created_at)),false)::boolean AS can_resume
FROM agent_run_recoveries recovery
JOIN agent_local_runs r ON r.run_id=recovery.run_id
JOIN agent_execution_contexts c ON c.context_key=r.context_key
JOIN agent_registrations agent ON agent.actor_id=c.agent_actor_id AND agent.status='active'
JOIN actors sponsor ON sponsor.id=agent.created_by_actor_id
JOIN target_room room ON room.tenant_id=c.tenant_id
WHERE recovery.run_id=sqlc.arg(run_id)::text AND sponsor.account_id=sqlc.arg(account_id)::text
  AND c.context_kind='meta' AND c.room_id=collaboration_membership_room_id(room.id)
  AND COALESCE(r.status_room_id,c.room_id)=room.id
  AND room_actor_participating(c.room_id,sponsor.id);

-- name: ResolveCodexRecovery :execrows
UPDATE agent_run_recoveries SET state=$2,continuation_run_id=$3,revision=revision+1
WHERE run_id=$1 AND state='paused' AND revision=$4;

-- name: CanClaimCodexContinuation :one
SELECT EXISTS (
    SELECT 1 FROM agent_run_recoveries recovery
    JOIN agent_local_runs r ON r.run_id=recovery.run_id
    JOIN agent_execution_contexts c ON c.context_key=r.context_key
    JOIN agent_registrations agent ON agent.actor_id=c.agent_actor_id
    WHERE recovery.continuation_run_id=$1 AND recovery.session_revision=c.session_revision
      AND c.session IS NOT NULL AND c.session_thread_id<>''
      AND c.session_configuration_revision=r.claim_configuration_revision
      AND agent.configuration_revision=r.claim_configuration_revision
      AND agent.local_runtime_type='codex'
);
