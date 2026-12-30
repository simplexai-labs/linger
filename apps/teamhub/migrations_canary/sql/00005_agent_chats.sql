-- +goose Up
-- Canary-only experimental migration (tracked in goose_db_version_canary).
-- Uses idempotent DDL so later promotion into apps/teamhub/migrations/ on main
-- upgrades existing Canary databases without a reset.
CREATE TABLE IF NOT EXISTS agent_chats (
 room_id text PRIMARY KEY,
 tenant_id text NOT NULL,
 human_actor_id text NOT NULL,
 agent_actor_id text NOT NULL,
 session_kind text NOT NULL CHECK (session_kind IN ('side','fork')),
 title text NOT NULL CHECK (length(title) BETWEEN 1 AND 120),
 origin_room_id text,
 origin_message_id text,
 snapshot_id text UNIQUE,
 visible_prefix jsonb,
 FOREIGN KEY (room_id,tenant_id) REFERENCES rooms(id,tenant_id),
 FOREIGN KEY (human_actor_id,tenant_id) REFERENCES actors(id,tenant_id),
 FOREIGN KEY (agent_actor_id,tenant_id) REFERENCES agent_registrations(actor_id,tenant_id),
 CHECK ((session_kind='side' AND num_nonnulls(origin_room_id,origin_message_id,snapshot_id,visible_prefix)=0)
     OR (session_kind='fork' AND num_nonnulls(origin_room_id,origin_message_id,snapshot_id,visible_prefix)=4
         AND jsonb_array_length(visible_prefix)>0))
);

CREATE TABLE IF NOT EXISTS agent_message_deliveries (
 message_id text PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
 mode text NOT NULL CHECK (mode IN ('steer','queue')),
 target_run_id text,
 reason text,
 CHECK ((mode='steer') = (target_run_id IS NOT NULL))
);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION place_agent_inbox_input(
 p_context text, p_inbox text, p_message text, p_input text, p_payload jsonb, p_targeted boolean)
RETURNS void
LANGUAGE plpgsql
AS $$
DECLARE
 v_run text;
 v_candidate text;
 v_ordinal bigint := 0;
 v_chat boolean;
 v_tenant_id text;
 v_context_kind text;
 v_status_room_id text;
 v_visibility text;
 v_title text;
 v_delivery agent_message_deliveries%ROWTYPE;
 v_snapshot jsonb;
BEGIN
 SELECT context.tenant_id, context.context_kind INTO v_tenant_id, v_context_kind
 FROM agent_execution_contexts context
 WHERE context.context_key=p_context;

 v_chat := agent_runtime_input_is_chat(p_payload) AND v_context_kind='meta';
 v_status_room_id := agent_runtime_meta_status_room_id(p_context, p_inbox);
 IF v_status_room_id IS NOT NULL THEN
  v_visibility := agent_runtime_input_visibility_kind(p_payload, p_inbox, 'inbox');
  IF v_visibility = 'background_callback' THEN
   v_title := agent_runtime_input_visibility_title(p_context, agent_runtime_input_effective_inbox(p_payload, p_inbox));
  END IF;
 END IF;

 SELECT * INTO v_delivery FROM agent_message_deliveries WHERE message_id=p_message;
 -- Each Run can be the first to materialize a native session. A reserved
 -- Claude or Pi identity is still fresh until its first native turn.
 IF v_context_kind='meta' THEN
  SELECT jsonb_build_object('id',chat.snapshot_id,'messages',chat.visible_prefix) INTO v_snapshot
  FROM agent_chats chat JOIN agent_execution_contexts context ON context.room_id=chat.room_id
  WHERE context.context_key=p_context AND chat.session_kind='fork'
    AND (context.session IS NULL OR coalesce(context.session #> '{nativeSession,lingerMaterialized}',
         context.session->'lingerMaterialized')='false'::jsonb);
 END IF;

 IF (p_targeted OR v_chat) AND (v_delivery.message_id IS NULL OR
    (v_delivery.mode='steer' AND v_delivery.reason IS NULL)) THEN
  SELECT run.run_id INTO v_run
  FROM agent_local_runs run
  WHERE run.context_key=p_context AND run.status='running' AND NOT run.cancellation_requested
   AND (v_delivery.message_id IS NULL OR run.run_id=v_delivery.target_run_id)
   AND (v_chat OR EXISTS (
    SELECT 1 FROM agent_local_run_inputs relation
    JOIN agent_runtime_inputs input ON input.context_key=relation.context_key AND input.input_id=relation.input_id
    WHERE relation.run_id=run.run_id AND input.payload->'sourceInboxIds' @> jsonb_build_array(p_inbox)));
  IF v_run IS NOT NULL THEN
   -- A rejected Steer becomes the first input of a separate queued Run.
   IF v_snapshot IS NOT NULL THEN
    p_payload := p_payload || jsonb_build_object('forkSnapshot',v_snapshot);
   END IF;
   IF v_delivery.mode='steer' THEN
    p_payload := p_payload || jsonb_build_object('targetRunId',v_run);
   END IF;
   INSERT INTO agent_runtime_inputs(context_key,input_id,payload,payload_hash,source_kind,source_message_id,source_inbox_id,
    status,selection_result,steer_group_id)
   VALUES(p_context,p_input,p_payload,sha256(convert_to(p_payload::text,'UTF8')),'inbox',p_message,p_inbox,
    'steering','{"selected":"trusted_inbox_notification"}'::jsonb,'steer-'||replace(gen_random_uuid()::text,'-',''));
   PERFORM publish_teamhub_realtime_wake('agent-inbox:all','run.steered',p_context,0,0);
   RETURN;
  END IF;
 END IF;

 SELECT run.run_id INTO v_candidate FROM agent_local_runs run
 WHERE run.context_key=p_context AND run.status='queued' AND run.attempt_count=0
 ORDER BY run.created_at DESC,run.run_id DESC LIMIT 1;
 IF v_candidate IS NOT NULL AND (NOT v_chat OR agent_local_run_serves_chat(v_candidate)) AND NOT EXISTS (
  SELECT 1 FROM agent_local_run_inputs relation
  JOIN agent_runtime_inputs input ON input.context_key=relation.context_key AND input.input_id=relation.input_id
  WHERE relation.run_id=v_candidate AND (input.source_kind<>'inbox' OR input.source_inbox_id IS DISTINCT FROM p_inbox
   OR input.selection_result->>'selected' IS DISTINCT FROM 'trusted_inbox_notification')) THEN
  -- A Run being claimed, already attempted, or canceled keeps its Inputs; this Message starts the next one.
  SELECT run.run_id INTO v_run FROM agent_local_runs run
  WHERE run.run_id=v_candidate AND run.context_key=p_context AND run.status='queued' AND run.attempt_count=0 AND NOT run.cancellation_requested
  FOR NO KEY UPDATE SKIP LOCKED;
 END IF;
 IF v_run IS NULL THEN
  -- Only the first input seeds the Run. Coalesced inputs share its history.
  IF v_snapshot IS NOT NULL THEN
   p_payload := p_payload || jsonb_build_object('forkSnapshot',v_snapshot);
  END IF;
  v_run := 'local-run-'||replace(gen_random_uuid()::text,'-','');
  INSERT INTO agent_local_runs(run_id,context_key,status,status_room_id,visibility_kind,visibility_title)
  VALUES(v_run,p_context,'queued',v_status_room_id,v_visibility,v_title);
 ELSE
  SELECT coalesce(max(relation.ordinal)+1,0) INTO v_ordinal FROM agent_local_run_inputs relation
  WHERE relation.run_id=v_run AND relation.relation='initial';
  IF v_status_room_id IS NOT NULL THEN
   UPDATE agent_local_runs
   SET status_room_id = coalesce(status_room_id, v_status_room_id),
       visibility_kind = CASE
        WHEN agent_local_run_visibility_rank(v_visibility) > agent_local_run_visibility_rank(visibility_kind) THEN v_visibility
        ELSE visibility_kind
       END,
       visibility_title = CASE
        WHEN agent_local_run_visibility_rank(v_visibility) > agent_local_run_visibility_rank(visibility_kind) THEN coalesce(v_title, visibility_title)
        ELSE coalesce(visibility_title, v_title)
       END,
       updated_at = clock_timestamp()
   WHERE run_id = v_run
     AND (status_room_id IS NULL OR agent_local_run_visibility_rank(v_visibility) > agent_local_run_visibility_rank(visibility_kind));
  END IF;
 END IF;
 INSERT INTO agent_runtime_inputs(context_key,input_id,payload,payload_hash,source_kind,source_message_id,source_inbox_id,
  status,selection_result,local_run_id)
 VALUES(p_context,p_input,p_payload,sha256(convert_to(p_payload::text,'UTF8')),'inbox',p_message,p_inbox,
  'handled','{"selected":"trusted_inbox_notification","effective":"enqueue"}'::jsonb,v_run);
 INSERT INTO agent_local_run_inputs(run_id,context_key,input_id,relation,ordinal)
 VALUES(v_run,p_context,p_input,'initial',v_ordinal);
 IF v_status_room_id IS NOT NULL AND v_tenant_id IS NOT NULL THEN
  PERFORM publish_teamhub_realtime_wake('tenant:'||v_tenant_id,'invalidate.room-run-status',v_status_room_id,0,0);
 END IF;
 PERFORM publish_teamhub_realtime_wake('agent-inbox:all','run.queued',p_context,0,0);
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION flush_agent_message_delivery() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
 SET CONSTRAINTS room_events_queue_agent_inputs IMMEDIATE;
END;
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION IF EXISTS flush_agent_message_delivery();
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION place_agent_inbox_input(
 p_context text, p_inbox text, p_message text, p_input text, p_payload jsonb, p_targeted boolean)
RETURNS void
LANGUAGE plpgsql
AS $$
DECLARE
 v_run text;
 v_candidate text;
 v_ordinal bigint := 0;
 v_chat boolean;
 v_tenant_id text;
 v_context_kind text;
 v_status_room_id text;
 v_visibility text;
 v_title text;
BEGIN
 SELECT context.tenant_id, context.context_kind INTO v_tenant_id, v_context_kind
 FROM agent_execution_contexts context
 WHERE context.context_key=p_context;

 v_chat := agent_runtime_input_is_chat(p_payload) AND v_context_kind='meta';
 v_status_room_id := agent_runtime_meta_status_room_id(p_context, p_inbox);
 IF v_status_room_id IS NOT NULL THEN
  v_visibility := agent_runtime_input_visibility_kind(p_payload, p_inbox, 'inbox');
  IF v_visibility = 'background_callback' THEN
   v_title := agent_runtime_input_visibility_title(p_context, agent_runtime_input_effective_inbox(p_payload, p_inbox));
  END IF;
 END IF;

 IF p_targeted OR v_chat THEN
  SELECT run.run_id INTO v_run
  FROM agent_local_runs run
  WHERE run.context_key=p_context AND run.status='running' AND NOT run.cancellation_requested
   AND (v_chat OR EXISTS (
    SELECT 1 FROM agent_local_run_inputs relation
    JOIN agent_runtime_inputs input ON input.context_key=relation.context_key AND input.input_id=relation.input_id
    WHERE relation.run_id=run.run_id AND input.payload->'sourceInboxIds' @> jsonb_build_array(p_inbox)));
  IF v_run IS NOT NULL THEN
   INSERT INTO agent_runtime_inputs(context_key,input_id,payload,payload_hash,source_kind,source_message_id,source_inbox_id,
    status,selection_result,steer_group_id)
   VALUES(p_context,p_input,p_payload,sha256(convert_to(p_payload::text,'UTF8')),'inbox',p_message,p_inbox,
    'steering','{"selected":"trusted_inbox_notification"}'::jsonb,'steer-'||replace(gen_random_uuid()::text,'-',''));
   PERFORM publish_teamhub_realtime_wake('agent-inbox:all','run.steered',p_context,0,0);
   RETURN;
  END IF;
 END IF;

 SELECT run.run_id INTO v_candidate FROM agent_local_runs run
 WHERE run.context_key=p_context AND run.status='queued' AND run.attempt_count=0
 ORDER BY run.created_at DESC,run.run_id DESC LIMIT 1;
 IF v_candidate IS NOT NULL AND (NOT v_chat OR agent_local_run_serves_chat(v_candidate)) AND NOT EXISTS (
  SELECT 1 FROM agent_local_run_inputs relation
  JOIN agent_runtime_inputs input ON input.context_key=relation.context_key AND input.input_id=relation.input_id
  WHERE relation.run_id=v_candidate AND (input.source_kind<>'inbox' OR input.source_inbox_id IS DISTINCT FROM p_inbox
   OR input.selection_result->>'selected' IS DISTINCT FROM 'trusted_inbox_notification')) THEN
  -- A Run being claimed, already attempted, or canceled keeps its Inputs; this Message starts the next one.
  SELECT run.run_id INTO v_run FROM agent_local_runs run
  WHERE run.run_id=v_candidate AND run.context_key=p_context AND run.status='queued' AND run.attempt_count=0 AND NOT run.cancellation_requested
  FOR NO KEY UPDATE SKIP LOCKED;
 END IF;
 IF v_run IS NULL THEN
  v_run := 'local-run-'||replace(gen_random_uuid()::text,'-','');
  INSERT INTO agent_local_runs(run_id,context_key,status,status_room_id,visibility_kind,visibility_title)
  VALUES(v_run,p_context,'queued',v_status_room_id,v_visibility,v_title);
 ELSE
  SELECT coalesce(max(relation.ordinal)+1,0) INTO v_ordinal FROM agent_local_run_inputs relation
  WHERE relation.run_id=v_run AND relation.relation='initial';
  IF v_status_room_id IS NOT NULL THEN
   UPDATE agent_local_runs
   SET status_room_id = coalesce(status_room_id, v_status_room_id),
       visibility_kind = CASE
        WHEN agent_local_run_visibility_rank(v_visibility) > agent_local_run_visibility_rank(visibility_kind) THEN v_visibility
        ELSE visibility_kind
       END,
       visibility_title = CASE
        WHEN agent_local_run_visibility_rank(v_visibility) > agent_local_run_visibility_rank(visibility_kind) THEN coalesce(v_title, visibility_title)
        ELSE coalesce(visibility_title, v_title)
       END,
       updated_at = clock_timestamp()
   WHERE run_id = v_run
     AND (status_room_id IS NULL OR agent_local_run_visibility_rank(v_visibility) > agent_local_run_visibility_rank(visibility_kind));
  END IF;
 END IF;
 INSERT INTO agent_runtime_inputs(context_key,input_id,payload,payload_hash,source_kind,source_message_id,source_inbox_id,
  status,selection_result,local_run_id)
 VALUES(p_context,p_input,p_payload,sha256(convert_to(p_payload::text,'UTF8')),'inbox',p_message,p_inbox,
  'handled','{"selected":"trusted_inbox_notification","effective":"enqueue"}'::jsonb,v_run);
 INSERT INTO agent_local_run_inputs(run_id,context_key,input_id,relation,ordinal)
 VALUES(v_run,p_context,p_input,'initial',v_ordinal);
 IF v_status_room_id IS NOT NULL AND v_tenant_id IS NOT NULL THEN
  PERFORM publish_teamhub_realtime_wake('tenant:'||v_tenant_id,'invalidate.room-run-status',v_status_room_id,0,0);
 END IF;
 PERFORM publish_teamhub_realtime_wake('agent-inbox:all','run.queued',p_context,0,0);
END;
$$;
-- +goose StatementEnd

DROP TABLE IF EXISTS agent_message_deliveries;
DROP TABLE IF EXISTS agent_chats;
