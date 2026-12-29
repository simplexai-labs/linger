-- name: ListProcessTargets :many
-- Only operations recorded on live Runs may identify a destination. A Task
-- comes from the execution context, never from the daemon's operation ID.
SELECT DISTINCT run.run_id, operation.operation_id::text AS operation_id,
       execution.agent_management_id,
       coalesce(room.id,'')::text AS room_id,
       coalesce(room.parent_room_id,'')::text AS parent_room_id,
       coalesce(room.root_message_id,'')::text AS root_message_id,
       CASE WHEN room.id IS NOT NULL OR task.created_by_actor_id=caller.id
            THEN coalesce(task.id,'') ELSE '' END::text AS task_id
FROM agent_local_runs run
CROSS JOIN LATERAL jsonb_object_keys(run.usage) AS operation(operation_id)
JOIN agent_execution_contexts execution ON execution.context_key=run.context_key
JOIN agent_registrations agent ON agent.tenant_id=execution.tenant_id
 AND agent.actor_id=execution.agent_actor_id AND agent.agent_management_id=execution.agent_management_id
 AND agent.status='active' AND agent.computer_id=sqlc.arg(computer_id)::text
JOIN local_computers computer ON computer.computer_id=agent.computer_id
 AND computer.owner_tenant_id=execution.tenant_id AND computer.removed_at IS NULL
JOIN actors caller ON caller.id=computer.owner_actor_id AND caller.kind='human'
 AND caller.tenant_id=execution.tenant_id AND caller.id=sqlc.arg(viewer_id)::text
LEFT JOIN work_items task ON task.id=execution.task_id
 AND task.tenant_id=execution.tenant_id AND task.kind='task' AND task.archived_at IS NULL
LEFT JOIN work_item_room_links origin ON origin.work_item_id=task.id AND origin.link_type='origin'
LEFT JOIN work_item_room_links work ON work.work_item_id=task.id AND work.link_type='work'
LEFT JOIN rooms room ON room.id=coalesce(origin.room_id,work.room_id,run.status_room_id,execution.room_id)
 AND room.tenant_id=execution.tenant_id AND room.deleted_at IS NULL AND room.deletion_started_at IS NULL
 AND EXISTS (
    SELECT 1 FROM active_room_members member
    JOIN rooms parent ON parent.id=member.room_id AND parent.deleted_at IS NULL AND parent.deletion_started_at IS NULL
    WHERE member.room_id=coalesce(room.parent_room_id,room.id)
      AND member.actor_id=caller.id AND room_actor_participating(member.room_id,caller.id)
 )
WHERE execution.tenant_id=sqlc.arg(tenant_id)::text
 AND run.run_id=ANY(sqlc.arg(run_ids)::text[]) AND run.status='running'
 AND execution.terminated_at IS NULL
 AND (agent.visibility_scope='workspace' OR agent.created_by_actor_id=caller.id OR EXISTS (
    SELECT 1 FROM active_room_members human JOIN active_room_members peer ON peer.room_id=human.room_id
    WHERE human.actor_id=caller.id AND peer.actor_id=agent.actor_id
 ))
ORDER BY 1,2,4,7;
