-- name: CreateAgentChat :one
INSERT INTO agent_chats(room_id,tenant_id,human_actor_id,agent_actor_id,session_kind,title,
 origin_room_id,origin_message_id,snapshot_id,visible_prefix)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
RETURNING *;

-- name: GetAgentChat :one
SELECT sqlc.embed(chat), (reg.status='active')::boolean AS direct_peer_active
FROM agent_chats chat
JOIN agent_registrations reg ON reg.tenant_id=chat.tenant_id AND reg.actor_id=chat.agent_actor_id
WHERE chat.room_id=$1;

-- name: IsPrivateAgentRoom :one
SELECT (EXISTS(SELECT 1 FROM rooms WHERE id=$1 AND direct_agent_actor_id IS NOT NULL)
 OR EXISTS(SELECT 1 FROM agent_chats WHERE room_id=$1))::boolean;

-- name: FreezeAgentChatPrefix :one
-- Match the Web timeline, including notices before other messages at a tie.
-- Copy only display text, never card payloads, action IDs or attachments.
WITH recent AS (
 SELECT m.created_at, m.message_kind<>'room_notice' AS ordinary, m.id,
   jsonb_build_object('id',m.id,'author',author.display_name,'text',
     CASE WHEN card.message_id IS NOT NULL THEN coalesce(m.card_title,'[Card]') ELSE m.body END) AS quote
 FROM rooms r
 JOIN messages anchor ON anchor.room_id=r.id AND anchor.id=sqlc.arg(message_id)::text
  AND anchor.message_kind NOT IN ('agent_runtime','task_terminal_notice')
 JOIN messages m ON m.room_id=r.id AND m.message_kind NOT IN ('agent_runtime','task_terminal_notice')
  AND (m.created_at,m.message_kind<>'room_notice',m.id COLLATE "C") <=
      (anchor.created_at,anchor.message_kind<>'room_notice',anchor.id COLLATE "C")
 JOIN actors author ON author.id=m.author_actor_id AND author.tenant_id=m.tenant_id
 LEFT JOIN message_cards card ON card.message_id=m.id
 WHERE r.id=sqlc.arg(room_id)::text AND r.tenant_id=sqlc.arg(tenant_id)::text
  AND r.deleted_at IS NULL AND r.deletion_started_at IS NULL
  AND room_actor_participating(r.id,sqlc.arg(human_actor_id)::text)
  AND EXISTS (SELECT 1 FROM active_room_members member
    WHERE member.room_id=collaboration_membership_room_id(r.id) AND member.actor_id=sqlc.arg(agent_actor_id)::text)
 ORDER BY m.created_at DESC, (m.message_kind<>'room_notice') DESC, m.id COLLATE "C" DESC
 LIMIT 100
), history AS (
 SELECT coalesce((SELECT visible_prefix FROM agent_chats WHERE room_id=sqlc.arg(room_id)::text),'[]'::jsonb)
   || jsonb_agg(quote ORDER BY created_at,ordinary,id COLLATE "C") AS items
 FROM recent
), tail AS (
 -- Bound inherited history too. A single oversized anchor keeps a UTF-8 safe excerpt.
 SELECT ord, CASE WHEN octet_length(item::text)>32766
   THEN jsonb_set(item,'{text}',to_jsonb(left(item->>'text',4096))) ELSE item END AS quote
 FROM history CROSS JOIN LATERAL jsonb_array_elements(items) WITH ORDINALITY AS entry(item,ord)
 ORDER BY ord DESC LIMIT 100
), sized AS (
 -- Two bytes per quote cover the JSON array brackets and comma-space separators.
 SELECT ord, quote, sum(octet_length(quote::text)+2) OVER (ORDER BY ord DESC) AS bytes
 FROM tail
)
SELECT jsonb_agg(quote ORDER BY ord)::jsonb AS visible_prefix FROM sized
WHERE bytes<=32768 HAVING count(*)>0;

-- name: RecordMessageDelivery :exec
INSERT INTO agent_message_deliveries(message_id,mode,target_run_id,reason) VALUES ($1,$2,$3,$4);

-- name: GetMessageDelivery :one
SELECT d.mode,d.target_run_id,coalesce(d.reason,'')::text AS reason,
 coalesce(i.steer_outcome,CASE WHEN i.status='steering' THEN 'steering' ELSE 'queued' END)::text AS status
FROM agent_message_deliveries d
JOIN agent_runtime_inputs i ON i.source_message_id=d.message_id AND i.source_kind='inbox'
WHERE d.message_id=$1 AND (i.status='steering' OR i.local_run_id IS NOT NULL)
-- Prefer the targeted Agent over other recipients, then its latest manual redelivery.
ORDER BY (i.payload->>'targetRunId'=d.target_run_id) DESC NULLS LAST, i.input_sequence DESC, i.input_id DESC
LIMIT 1;

-- name: ListRoomSteeringFacts :many
SELECT run.run_id, reg.local_runtime_type AS runtime_type,
 coalesce(computer.status='online' AND computer.last_seen_at>=now()-interval '60 seconds',false)::boolean AS online,
 coalesce(computer.runtime_diagnostics,'[]'::jsonb)::jsonb AS diagnostics,
 coalesce((SELECT event.payload->>'status' FROM agent_runtime_status_events event
    WHERE event.local_run_id=run.run_id AND event.event_type='status.changed'
    ORDER BY event.event_ordinal DESC LIMIT 1),'')::text AS phase,
 coalesce(run.visibility_kind,'')::text AS visibility
FROM agent_local_runs run
JOIN agent_execution_contexts context ON context.context_key=run.context_key AND context.context_kind='meta'
JOIN agent_registrations reg ON reg.actor_id=context.agent_actor_id AND reg.status='active'
LEFT JOIN local_computers computer ON computer.computer_id=reg.computer_id
WHERE run.status_room_id=sqlc.arg(room_id)::text AND run.status='running'
 AND NOT run.cancellation_requested AND context.terminal_reason IS NULL
 AND context.room_id=collaboration_membership_room_id(run.status_room_id);

-- name: FlushMessageDelivery :exec
-- Publish has completed the Message and all related Room state. Resolve its
-- deferred placement before saving the idempotent response.
SELECT flush_agent_message_delivery();
