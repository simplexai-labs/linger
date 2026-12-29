-- name: ListLiveWork :many
-- Meta Runs have independent cards. A delegated Task has one card in its
-- visible source conversation even when it has several execution Runs.
WITH visible AS (
    SELECT r.id, r.name FROM rooms r JOIN active_room_members member
      ON member.room_id=collaboration_membership_room_id(r.id)
    WHERE r.tenant_id=sqlc.arg(tenant_id)::text AND member.actor_id=sqlc.arg(actor_id)::text
      AND r.deleted_at IS NULL AND r.deletion_started_at IS NULL AND room_actor_participating(r.id,member.actor_id)
      AND NOT EXISTS (SELECT 1 FROM work_item_room_links work
        WHERE work.room_id=r.id AND work.tenant_id=r.tenant_id AND work.link_type='work')
), live AS (
    SELECT run.run_id,ctx.agent_actor_id, ''::text AS task_id, room.id AS room_id, room.name AS room_name,
      coalesce(run.visibility_title,agent.display_name)::text AS title,
      run.status, coalesce(run.finished_at,run.created_at) AS activity_at,
      coalesce((SELECT input.source_message_id FROM agent_runtime_inputs input
        JOIN messages msg ON msg.id=input.source_message_id AND msg.room_id=room.id
        JOIN agent_local_run_inputs selected ON selected.context_key=input.context_key AND selected.input_id=input.input_id
        WHERE selected.run_id=run.run_id AND input.context_key=ctx.context_key
        ORDER BY input.input_sequence LIMIT 1),'')::text AS message_id
    FROM agent_local_runs run
    JOIN agent_execution_contexts ctx ON ctx.context_key=run.context_key
    JOIN actors agent ON agent.id=ctx.agent_actor_id
    JOIN visible room ON room.id=run.status_room_id
    WHERE ctx.tenant_id=sqlc.arg(tenant_id)::text AND ctx.terminal_reason IS NULL
      AND NOT ctx.task_archive_suspended AND NOT run.cancellation_requested
      AND (run.status='running'
        OR (run.status='queued' AND (run.claim_not_before IS NULL OR run.claim_not_before<=now()))
        OR (run.status='failed' AND run.finished_at>=now()-interval '24 hours'))
      AND ctx.context_kind='meta' AND EXISTS (SELECT 1 FROM active_room_members member
        WHERE member.room_id=ctx.room_id AND member.actor_id=ctx.agent_actor_id
          AND member.membership_epoch_id=ctx.membership_epoch_id)
    UNION ALL
    SELECT ''::text,''::text,w.id, room.id, room.name, w.title, w.task_execution_status, w.task_execution_updated_at,
      coalesce(origin.origin_message_id,'')::text
    FROM work_items w
    LEFT JOIN work_item_room_links origin ON origin.work_item_id=w.id AND origin.tenant_id=w.tenant_id AND origin.link_type='origin'
    LEFT JOIN voice_live_tasks voice ON voice.work_item_id=w.id
    JOIN visible room ON room.id=coalesce(origin.room_id,voice.home_room_id)
    WHERE w.tenant_id=sqlc.arg(tenant_id)::text AND w.kind='task' AND w.archived_at IS NULL
      AND w.state<>'resolved' AND NOT w.quiet
      AND (w.task_execution_status IN ('running','waiting_for_approval')
        OR (w.task_execution_status='failed' AND w.task_execution_updated_at>=now()-interval '24 hours'))
)
SELECT run_id,agent_actor_id,task_id,room_id,room_name,title,status,message_id FROM live
ORDER BY (status='failed'),activity_at DESC,run_id,task_id LIMIT 200;

-- name: ListPersonalActions :many
SELECT d.id, d.kind, d.room_id, r.name AS room_name, d.message_id, d.alter_ego_task_id, d.expires_at,
  coalesce(d.request->'runtime'->>'execution_run_ref','')::text AS run_id
FROM decisions d
JOIN message_cards card ON card.message_id=d.message_id AND card.room_id=d.room_id
JOIN rooms r ON r.id=d.room_id AND r.tenant_id=d.tenant_id
JOIN active_room_members member ON member.room_id=collaboration_membership_room_id(r.id) AND member.actor_id=d.decider_actor_id
WHERE d.tenant_id=sqlc.arg(tenant_id)::text AND d.decider_actor_id=sqlc.arg(actor_id)::text
  AND d.status='pending' AND (d.expires_at IS NULL OR d.expires_at>clock_timestamp())
  AND r.deleted_at IS NULL AND r.deletion_started_at IS NULL AND room_actor_participating(r.id,member.actor_id)
  AND NOT (d.kind='search_key' AND coalesce(d.view->>'reason','') IN ('setup_tip','quota_tip'))
  AND (d.kind<>'question' OR NOT (d.request ? 'runtime') OR EXISTS (
    SELECT 1 FROM agent_local_runs run JOIN agent_execution_contexts ctx ON ctx.context_key=run.context_key
    WHERE run.run_id=d.request->'runtime'->>'execution_run_ref' AND run.context_key=d.request->'runtime'->>'context_key'
      AND run.status='running' AND NOT run.cancellation_requested AND ctx.terminal_reason IS NULL))
  AND (d.kind<>'runtime_permission' OR EXISTS (
    SELECT 1 FROM agent_execution_contexts ctx JOIN agent_registrations reg ON reg.actor_id=ctx.agent_actor_id
    WHERE ctx.context_key=d.request->>'context_key' AND ctx.tenant_id=d.tenant_id AND ctx.terminal_reason IS NULL
      AND reg.status='active' AND reg.created_by_actor_id=d.decider_actor_id))
  AND (d.alter_ego_task_id IS NULL OR EXISTS (SELECT 1 FROM work_items w
    WHERE w.id=d.alter_ego_task_id AND w.tenant_id=d.tenant_id AND w.archived_at IS NULL
      AND w.task_execution_status IN ('running','waiting_for_approval')))
ORDER BY d.created_at,d.id;

-- name: GetPersonalTakeover :one
SELECT r.id, r.name, ctx.task_id
FROM agent_local_runs run JOIN agent_execution_contexts ctx ON ctx.context_key=run.context_key
JOIN agent_registrations reg ON reg.actor_id=ctx.agent_actor_id AND reg.agent_management_id=ctx.agent_management_id AND reg.tenant_id=ctx.tenant_id
JOIN local_computers computer ON computer.computer_id=reg.computer_id AND computer.owner_actor_id=reg.created_by_actor_id AND computer.owner_tenant_id=ctx.tenant_id
LEFT JOIN work_item_room_links origin ON origin.work_item_id=ctx.task_id AND origin.tenant_id=ctx.tenant_id AND origin.link_type='origin'
LEFT JOIN voice_live_tasks live ON live.work_item_id=ctx.task_id
JOIN rooms r ON r.id=coalesce(origin.room_id,live.home_room_id,run.status_room_id) AND r.tenant_id=ctx.tenant_id
JOIN active_room_members member ON member.room_id=collaboration_membership_room_id(r.id) AND member.actor_id=reg.created_by_actor_id
WHERE run.run_id=sqlc.arg(run_id)::text AND ctx.tenant_id=sqlc.arg(tenant_id)::text AND member.actor_id=sqlc.arg(actor_id)::text
  AND run.status='running' AND NOT run.cancellation_requested AND ctx.terminal_reason IS NULL
  AND reg.status='active' AND computer.removed_at IS NULL AND computer.status='online'
  AND r.deleted_at IS NULL AND r.deletion_started_at IS NULL AND room_actor_participating(r.id,member.actor_id)
  AND NOT EXISTS (SELECT 1 FROM work_item_room_links hidden
    WHERE hidden.room_id=r.id AND hidden.tenant_id=r.tenant_id AND hidden.link_type='work')
  AND ((ctx.context_kind='meta' AND ctx.room_id=member.room_id AND EXISTS (SELECT 1 FROM active_room_members agent
    WHERE agent.room_id=member.room_id AND agent.actor_id=ctx.agent_actor_id AND agent.membership_epoch_id=ctx.membership_epoch_id))
    OR (ctx.context_kind='alter_ego' AND EXISTS (SELECT 1 FROM work_items w
      JOIN task_execution_generations g ON g.task_id=w.id AND g.generation=w.task_execution_generation AND g.terminal_at IS NULL
      JOIN task_execution_participants p ON p.task_id=w.id AND p.generation=g.generation AND p.actor_id=ctx.agent_actor_id
      JOIN work_item_room_links l ON l.work_item_id=w.id AND l.tenant_id=w.tenant_id AND l.link_type='work' AND l.room_id=run.status_room_id
      JOIN rooms work ON work.id=l.room_id AND work.tenant_id=l.tenant_id
        AND work.deleted_at IS NULL AND work.deletion_started_at IS NULL
      JOIN active_room_members participant ON participant.room_id=collaboration_membership_room_id(work.id)
        AND participant.actor_id=member.actor_id AND room_actor_participating(work.id,participant.actor_id)
      WHERE w.id=ctx.task_id AND w.tenant_id=ctx.tenant_id AND w.kind='task'
        AND w.archived_at IS NULL AND p.agent_management_id=ctx.agent_management_id)));
