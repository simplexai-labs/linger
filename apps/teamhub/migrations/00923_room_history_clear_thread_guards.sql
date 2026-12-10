-- +goose Up
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.actor_can_read_inbox(p_tenant text, p_actor text, p_inbox text) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
 SELECT CASE
 WHEN left(p_inbox,5)='room:' OR left(p_inbox,7)='thread:' THEN EXISTS(
   SELECT 1 FROM rooms room JOIN rooms parent ON parent.id=collaboration_membership_room_id(room.id) AND parent.tenant_id=room.tenant_id
   JOIN active_room_members membership ON membership.room_id=parent.id AND membership.tenant_id=p_tenant AND membership.actor_id=p_actor
   WHERE room.id=agent_inbox_resource_room(p_tenant,p_inbox) AND room.tenant_id=p_tenant
     AND room.deleted_at IS NULL AND room.deletion_started_at IS NULL AND parent.deleted_at IS NULL AND parent.deletion_started_at IS NULL
     AND (left(p_inbox,7)<>'thread:' OR room.history_cleared_through_room_seq=0))
 WHEN left(p_inbox,5)='task:' THEN EXISTS(
   SELECT 1 FROM work_items item JOIN work_item_room_links link ON link.work_item_id=item.id AND link.tenant_id=item.tenant_id AND link.link_type='work'
   JOIN rooms room ON room.id=link.room_id AND room.tenant_id=item.tenant_id AND room.deleted_at IS NULL AND room.deletion_started_at IS NULL
   LEFT JOIN task_execution_generations generation ON generation.task_id=item.id AND generation.tenant_id=item.tenant_id AND generation.generation=item.task_execution_generation
   WHERE item.id=substring(p_inbox FROM 6) AND item.tenant_id=p_tenant AND item.kind='task'
    AND (generation.coordinator_actor_id=p_actor
     OR EXISTS(SELECT 1 FROM active_room_members membership WHERE membership.room_id=room.id AND membership.actor_id=p_actor AND room_actor_participating(room.id,p_actor))
     OR EXISTS(SELECT 1 FROM work_item_assignments assignment WHERE assignment.work_item_id=item.id AND assignment.tenant_id=p_tenant AND assignment.actor_id=p_actor)
     OR EXISTS(SELECT 1 FROM task_execution_participants participant WHERE participant.task_id=item.id AND participant.tenant_id=p_tenant AND participant.actor_id=p_actor AND participant.generation=item.task_execution_generation)))
 WHEN left(p_inbox,5)='meta:' THEN EXISTS(
   SELECT 1 FROM task_meta_inboxes inbox JOIN work_items item ON item.id=inbox.task_id AND item.tenant_id=inbox.tenant_id AND item.kind='task'
   JOIN task_execution_generations generation ON generation.task_id=item.id AND generation.tenant_id=item.tenant_id AND generation.generation=item.task_execution_generation
   JOIN task_execution_participants participant ON participant.task_id=item.id AND participant.tenant_id=item.tenant_id AND participant.generation=item.task_execution_generation AND participant.actor_id=inbox.agent_actor_id
   JOIN actors actor ON actor.id=p_actor AND actor.tenant_id=p_tenant AND actor.kind='agent'
   WHERE inbox.tenant_id=p_tenant AND p_inbox='meta:'||inbox.agent_actor_id||':'||inbox.task_id AND (inbox.agent_actor_id=p_actor OR generation.coordinator_actor_id=p_actor))
 WHEN left(p_inbox,9)='taskmeta:' THEN EXISTS(
   SELECT 1 FROM task_meta_callbacks callback JOIN work_items item ON item.id=callback.task_id AND item.tenant_id=callback.tenant_id AND item.kind='task' AND item.task_execution_generation=callback.generation
   JOIN task_execution_generations generation ON generation.task_id=item.id AND generation.tenant_id=item.tenant_id AND generation.generation=item.task_execution_generation AND generation.coordinator_actor_id=callback.coordinator_actor_id AND generation.coordinator_context_key=callback.coordinator_context_key
   WHERE callback.task_id=substring(p_inbox FROM 10) AND callback.tenant_id=p_tenant AND callback.coordinator_actor_id=p_actor)
 ELSE false END;
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.actor_can_read_inbox(p_tenant text, p_actor text, p_inbox text) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
 SELECT CASE
 WHEN left(p_inbox,5)='room:' OR left(p_inbox,7)='thread:' THEN EXISTS(
   SELECT 1 FROM rooms room JOIN rooms parent ON parent.id=collaboration_membership_room_id(room.id) AND parent.tenant_id=room.tenant_id
   JOIN active_room_members membership ON membership.room_id=parent.id AND membership.tenant_id=p_tenant AND membership.actor_id=p_actor
   WHERE room.id=agent_inbox_resource_room(p_tenant,p_inbox) AND room.tenant_id=p_tenant
     AND room.deleted_at IS NULL AND room.deletion_started_at IS NULL AND parent.deleted_at IS NULL AND parent.deletion_started_at IS NULL)
 WHEN left(p_inbox,5)='task:' THEN EXISTS(
   SELECT 1 FROM work_items item JOIN work_item_room_links link ON link.work_item_id=item.id AND link.tenant_id=item.tenant_id AND link.link_type='work'
   JOIN rooms room ON room.id=link.room_id AND room.tenant_id=item.tenant_id AND room.deleted_at IS NULL AND room.deletion_started_at IS NULL
   LEFT JOIN task_execution_generations generation ON generation.task_id=item.id AND generation.tenant_id=item.tenant_id AND generation.generation=item.task_execution_generation
   WHERE item.id=substring(p_inbox FROM 6) AND item.tenant_id=p_tenant AND item.kind='task'
    AND (generation.coordinator_actor_id=p_actor
     OR EXISTS(SELECT 1 FROM active_room_members membership WHERE membership.room_id=room.id AND membership.actor_id=p_actor AND room_actor_participating(room.id,p_actor))
     OR EXISTS(SELECT 1 FROM work_item_assignments assignment WHERE assignment.work_item_id=item.id AND assignment.tenant_id=p_tenant AND assignment.actor_id=p_actor)
     OR EXISTS(SELECT 1 FROM task_execution_participants participant WHERE participant.task_id=item.id AND participant.tenant_id=p_tenant AND participant.actor_id=p_actor AND participant.generation=item.task_execution_generation)))
 WHEN left(p_inbox,5)='meta:' THEN EXISTS(
   SELECT 1 FROM task_meta_inboxes inbox JOIN work_items item ON item.id=inbox.task_id AND item.tenant_id=inbox.tenant_id AND item.kind='task'
   JOIN task_execution_generations generation ON generation.task_id=item.id AND generation.tenant_id=item.tenant_id AND generation.generation=item.task_execution_generation
   JOIN task_execution_participants participant ON participant.task_id=item.id AND participant.tenant_id=item.tenant_id AND participant.generation=item.task_execution_generation AND participant.actor_id=inbox.agent_actor_id
   JOIN actors actor ON actor.id=p_actor AND actor.tenant_id=p_tenant AND actor.kind='agent'
   WHERE inbox.tenant_id=p_tenant AND p_inbox='meta:'||inbox.agent_actor_id||':'||inbox.task_id AND (inbox.agent_actor_id=p_actor OR generation.coordinator_actor_id=p_actor))
 WHEN left(p_inbox,9)='taskmeta:' THEN EXISTS(
   SELECT 1 FROM task_meta_callbacks callback JOIN work_items item ON item.id=callback.task_id AND item.tenant_id=callback.tenant_id AND item.kind='task' AND item.task_execution_generation=callback.generation
   JOIN task_execution_generations generation ON generation.task_id=item.id AND generation.tenant_id=item.tenant_id AND generation.generation=item.task_execution_generation AND generation.coordinator_actor_id=callback.coordinator_actor_id AND generation.coordinator_context_key=callback.coordinator_context_key
   WHERE callback.task_id=substring(p_inbox FROM 10) AND callback.tenant_id=p_tenant AND callback.coordinator_actor_id=p_actor)
 ELSE false END;
$$;
-- +goose StatementEnd
