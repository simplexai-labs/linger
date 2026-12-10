-- +goose Up
ALTER TABLE public.rooms
ADD COLUMN IF NOT EXISTS history_cleared_through_room_seq bigint NOT NULL DEFAULT 0;

ALTER TABLE public.rooms
ADD CONSTRAINT rooms_history_cleared_through_room_seq_check
CHECK (history_cleared_through_room_seq >= 0);

ALTER TABLE public.agent_local_runs
ADD COLUMN IF NOT EXISTS history_cleared_at timestamp with time zone;

ALTER TABLE public.voice_sessions
ADD COLUMN IF NOT EXISTS history_cleared_at timestamp with time zone;

ALTER TABLE public.agent_execution_contexts
ADD COLUMN IF NOT EXISTS reset_generation bigint NOT NULL DEFAULT 0;

ALTER TABLE public.agent_execution_contexts
ADD CONSTRAINT agent_execution_contexts_reset_generation_check
CHECK (reset_generation >= 0);

CREATE OR REPLACE VIEW public.room_agent_runs AS
SELECT run.run_id,
       run.status,
       run.created_at,
       run.context_key,
       context.tenant_id,
       coalesce(run.status_room_id, context.room_id) AS room_id,
       context.room_id AS context_room_id,
       context.agent_management_id,
       context.agent_actor_id,
       run.history_cleared_at
FROM public.agent_local_runs run
JOIN public.agent_execution_contexts context ON context.context_key = run.context_key
JOIN public.active_room_members membership
  ON membership.room_id = context.room_id
 AND membership.actor_id = context.agent_actor_id
 AND membership.membership_epoch_id = context.membership_epoch_id
WHERE context.context_kind = 'meta'::text;

CREATE OR REPLACE VIEW public.agent_history_messages AS
SELECT message.tenant_id,
       message.id AS message_id,
       CASE
           WHEN thread.parent_room_id IS NOT NULL THEN 'thread:' || message.room_id
           WHEN work_link.work_item_id IS NOT NULL THEN 'task:' || work_link.work_item_id
           ELSE 'room:' || message.room_id
       END AS inbox_id,
       message.room_id AS source_room_id,
       event.room_seq AS source_sequence,
       message.author_actor_id,
       author.display_name AS author,
       author.kind AS author_kind,
       message.body,
       message.segments,
       message.message_kind,
       message.created_at,
       to_jsonb(message.context_message_ids) AS context_message_ids,
       COALESCE((
           SELECT jsonb_agg(jsonb_build_object('document_id', refs.document_id))
           FROM (
               SELECT value.value ->> 'document_id' AS document_id
               FROM jsonb_array_elements(message.segments) value(value)
               WHERE value.value ->> 'document_id' IS NOT NULL
               UNION
               SELECT attachment.value ->> 'document_id' AS document_id
               FROM jsonb_array_elements(message.attachments) attachment(value)
               WHERE attachment.value ->> 'document_id' IS NOT NULL
           ) refs
       ), '[]'::jsonb)::jsonb AS resource_references
FROM public.messages message
JOIN public.room_events event
  ON event.tenant_id = message.tenant_id
 AND event.room_id = message.room_id
 AND event.resource_id = message.id
 AND event.event_type = 'message.created'
JOIN public.actors author
  ON author.id = message.author_actor_id
 AND author.tenant_id = message.tenant_id
LEFT JOIN public.rooms thread
  ON thread.id = message.room_id
 AND thread.tenant_id = message.tenant_id
LEFT JOIN public.work_item_room_links work_link
  ON work_link.room_id = message.room_id
 AND work_link.tenant_id = message.tenant_id
 AND work_link.link_type = 'work'
 AND EXISTS (
     SELECT 1 FROM public.work_items item
     WHERE item.id = work_link.work_item_id
       AND item.tenant_id = work_link.tenant_id
       AND item.kind = 'task'
 )
WHERE message.message_kind = ANY (ARRAY['conversation', 'agent_runtime', 'task_terminal_notice'])
  AND event.room_seq > COALESCE(thread.history_cleared_through_room_seq, 0)
UNION ALL
SELECT message.tenant_id,
       message.id AS message_id,
       'meta:' || message.agent_actor_id || ':' || message.task_id AS inbox_id,
       NULL::text AS source_room_id,
       message.meta_seq AS source_sequence,
       message.author_actor_id,
       author.display_name AS author,
       author.kind AS author_kind,
       message.body,
       message.segments,
       'conversation'::text AS message_kind,
       message.created_at,
       '[]'::jsonb AS context_message_ids,
       COALESCE((
           SELECT jsonb_agg(jsonb_build_object('document_id', value.value ->> 'document_id'))
           FROM jsonb_array_elements(message.segments) value(value)
           WHERE value.value ->> 'document_id' IS NOT NULL
       ), '[]'::jsonb)::jsonb AS resource_references
FROM public.task_meta_messages message
JOIN public.actors author
  ON author.id = message.author_actor_id
 AND author.tenant_id = message.tenant_id
UNION ALL
SELECT message.tenant_id,
       message.id AS message_id,
       'taskmeta:' || message.task_id AS inbox_id,
       NULL::text AS source_room_id,
       message.meta_seq AS source_sequence,
       message.author_actor_id,
       author.display_name AS author,
       author.kind AS author_kind,
       message.body,
       message.segments,
       'conversation'::text AS message_kind,
       message.created_at,
       '[]'::jsonb AS context_message_ids,
       COALESCE((
           SELECT jsonb_agg(jsonb_build_object('document_id', value.value ->> 'document_id'))
           FROM jsonb_array_elements(message.segments) value(value)
           WHERE value.value ->> 'document_id' IS NOT NULL
       ), '[]'::jsonb)::jsonb AS resource_references
FROM public.task_meta_callback_messages message
JOIN public.task_meta_callbacks callback
  ON callback.task_id = message.task_id
  AND callback.tenant_id = message.tenant_id
  AND callback.generation = message.generation
JOIN public.actors author
  ON author.id = message.author_actor_id
  AND author.tenant_id = message.tenant_id;

CREATE OR REPLACE VIEW memory_source.conversation_messages AS
SELECT message.id,
       message.tenant_id,
       message.room_id,
       message.author_actor_id,
       author.display_name AS author_display_name,
       author.kind AS author_kind,
       message.message_kind,
       message.body,
       message.created_at
FROM public.messages message
JOIN public.actors author
  ON author.id = message.author_actor_id
 AND author.tenant_id = message.tenant_id
JOIN public.rooms room
  ON room.id = message.room_id
 AND room.tenant_id = message.tenant_id
WHERE message.message_kind = 'conversation'
  AND (
    COALESCE(room.history_cleared_through_room_seq, 0) = 0
    OR message.room_seq > room.history_cleared_through_room_seq
  );

CREATE OR REPLACE FUNCTION memory_source.proactive_exchanges(p_tenant_id text, p_owner_actor_id text, p_before timestamp with time zone) RETURNS TABLE(message_id text, source text, output_body text, output_at timestamp with time zone, "position" integer, author text, author_kind text, body text, at timestamp with time zone)
    LANGUAGE sql STABLE
    AS $$
SELECT output.message_id, output.source, first_message.body,
    first_message.created_at,
    coalesce(later.position, 0)::int,
    coalesce(later.author, ''),
    coalesce(later.author_kind, ''),
    coalesce(later.body, ''),
    later.created_at
FROM proactive_outputs output
JOIN messages first_message ON first_message.id = output.message_id
JOIN rooms first_room
  ON first_room.id = first_message.room_id
 AND first_room.tenant_id = first_message.tenant_id
LEFT JOIN LATERAL (
    SELECT row_number() OVER (ORDER BY next_message.created_at, next_message.id)::int AS position,
        author.display_name AS author, author.kind AS author_kind, next_message.body,
        next_message.created_at
    FROM messages next_message
    JOIN actors author
      ON author.id = next_message.author_actor_id
     AND author.tenant_id = next_message.tenant_id
    JOIN rooms next_room
      ON next_room.id = next_message.room_id
     AND next_room.tenant_id = next_message.tenant_id
    WHERE next_message.room_id = output.room_id
      AND next_message.tenant_id = output.tenant_id
      AND next_message.message_kind = 'conversation'
      AND (next_message.created_at, next_message.id) > (first_message.created_at, first_message.id)
      AND (
        COALESCE(next_room.history_cleared_through_room_seq, 0) = 0
        OR next_message.room_seq > next_room.history_cleared_through_room_seq
      )
    ORDER BY next_message.created_at, next_message.id
    LIMIT 20
) later ON true
WHERE output.tenant_id = p_tenant_id
  AND output.owner_actor_id = p_owner_actor_id
  AND output.created_at < p_before
  AND (
    COALESCE(first_room.history_cleared_through_room_seq, 0) = 0
    OR first_message.room_seq > first_room.history_cleared_through_room_seq
  )
ORDER BY output.created_at, output.message_id, later.position
$$;

ALTER TABLE public.room_events

DROP CONSTRAINT room_events_event_type_check;
ALTER TABLE public.room_events
ADD CONSTRAINT room_events_event_type_check CHECK (event_type = ANY (ARRAY[
    'room.participation.changed',
    'room.created',
    'room.updated',
    'room.deleted',
    'room.history.cleared',
    'room.history.compacted',
    'message.created',
    'message.thread_summary.updated',
    'message.reactions.changed',
    'card.changed',
    'room.member.added',
    'room.member.role_changed',
    'room.member.removed',
    'work_item.changed',
    'document.comment.changed',
    'document.created',
    'routine.changed',
    'capture.session.changed',
    'agent_run.status_changed',
    'team_md.published'
]));

-- +goose Down
-- +goose StatementBegin
DO $$
DECLARE
    cleared_rooms bigint;
    cleared_events bigint;
    cleared_runs bigint;
    cleared_voice_sessions bigint;
    reset_contexts bigint;
BEGIN
    SELECT count(*) INTO cleared_rooms
    FROM public.rooms
    WHERE history_cleared_through_room_seq > 0;

    SELECT count(*) INTO cleared_events
    FROM public.room_events
    WHERE event_type='room.history.cleared';

    SELECT count(*) INTO cleared_runs
    FROM public.agent_local_runs
    WHERE history_cleared_at IS NOT NULL;

    SELECT count(*) INTO cleared_voice_sessions
    FROM public.voice_sessions
    WHERE history_cleared_at IS NOT NULL;

    SELECT count(*) INTO reset_contexts
    FROM public.agent_execution_contexts
    WHERE reset_generation > 0;

    IF cleared_rooms > 0 OR cleared_events > 0 OR cleared_runs > 0
       OR cleared_voice_sessions > 0 OR reset_contexts > 0 THEN
        RAISE EXCEPTION 'cannot remove room history cutoff while % Room(s), % event(s), % Run(s), % Voice session(s), and % Context(s) have cleared history', cleared_rooms, cleared_events, cleared_runs, cleared_voice_sessions, reset_contexts;
    END IF;
END;
$$;
-- +goose StatementEnd
ALTER TABLE public.room_events
DROP CONSTRAINT room_events_event_type_check;
ALTER TABLE public.room_events
ADD CONSTRAINT room_events_event_type_check CHECK (event_type = ANY (ARRAY[
    'room.participation.changed',
    'room.created',
    'room.updated',
    'room.deleted',
    'room.history.compacted',
    'message.created',
    'message.thread_summary.updated',
    'message.reactions.changed',
    'card.changed',
    'room.member.added',
    'room.member.role_changed',
    'room.member.removed',
    'work_item.changed',
    'document.comment.changed',
    'document.created',
    'routine.changed',
    'capture.session.changed',
    'agent_run.status_changed',
    'team_md.published'
]));
DROP VIEW public.room_agent_runs;
CREATE VIEW public.room_agent_runs AS
SELECT run.run_id,
       run.status,
       run.created_at,
       run.context_key,
       context.tenant_id,
       coalesce(run.status_room_id, context.room_id) AS room_id,
       context.room_id AS context_room_id,
       context.agent_management_id,
       context.agent_actor_id
FROM public.agent_local_runs run
JOIN public.agent_execution_contexts context ON context.context_key = run.context_key
JOIN public.active_room_members membership
  ON membership.room_id = context.room_id
 AND membership.actor_id = context.agent_actor_id
 AND membership.membership_epoch_id = context.membership_epoch_id
WHERE context.context_kind = 'meta'::text;

CREATE OR REPLACE VIEW public.agent_history_messages AS
SELECT message.tenant_id,
       message.id AS message_id,
       CASE
           WHEN thread.parent_room_id IS NOT NULL THEN 'thread:' || message.room_id
           WHEN work_link.work_item_id IS NOT NULL THEN 'task:' || work_link.work_item_id
           ELSE 'room:' || message.room_id
       END AS inbox_id,
       message.room_id AS source_room_id,
       event.room_seq AS source_sequence,
       message.author_actor_id,
       author.display_name AS author,
       author.kind AS author_kind,
       message.body,
       message.segments,
       message.message_kind,
       message.created_at,
       to_jsonb(message.context_message_ids) AS context_message_ids,
       COALESCE((
           SELECT jsonb_agg(jsonb_build_object('document_id', refs.document_id))
           FROM (
               SELECT value.value ->> 'document_id' AS document_id
               FROM jsonb_array_elements(message.segments) value(value)
               WHERE value.value ->> 'document_id' IS NOT NULL
               UNION
               SELECT attachment.value ->> 'document_id' AS document_id
               FROM jsonb_array_elements(message.attachments) attachment(value)
               WHERE attachment.value ->> 'document_id' IS NOT NULL
           ) refs
       ), '[]'::jsonb)::jsonb AS resource_references
FROM public.messages message
JOIN public.room_events event
  ON event.tenant_id = message.tenant_id
 AND event.room_id = message.room_id
 AND event.resource_id = message.id
 AND event.event_type = 'message.created'
JOIN public.actors author
  ON author.id = message.author_actor_id
 AND author.tenant_id = message.tenant_id
LEFT JOIN public.rooms thread
  ON thread.id = message.room_id
 AND thread.tenant_id = message.tenant_id
LEFT JOIN public.work_item_room_links work_link
  ON work_link.room_id = message.room_id
 AND work_link.tenant_id = message.tenant_id
 AND work_link.link_type = 'work'
 AND EXISTS (
     SELECT 1 FROM public.work_items item
     WHERE item.id = work_link.work_item_id
       AND item.tenant_id = work_link.tenant_id
       AND item.kind = 'task'
 )
WHERE message.message_kind = ANY (ARRAY['conversation', 'agent_runtime', 'task_terminal_notice'])
UNION ALL
SELECT message.tenant_id,
       message.id AS message_id,
       'meta:' || message.agent_actor_id || ':' || message.task_id AS inbox_id,
       NULL::text AS source_room_id,
       message.meta_seq AS source_sequence,
       message.author_actor_id,
       author.display_name AS author,
       author.kind AS author_kind,
       message.body,
       message.segments,
       'conversation'::text AS message_kind,
       message.created_at,
       '[]'::jsonb AS context_message_ids,
       COALESCE((
           SELECT jsonb_agg(jsonb_build_object('document_id', value.value ->> 'document_id'))
           FROM jsonb_array_elements(message.segments) value(value)
           WHERE value.value ->> 'document_id' IS NOT NULL
       ), '[]'::jsonb)::jsonb AS resource_references
FROM public.task_meta_messages message
JOIN public.actors author
  ON author.id = message.author_actor_id
 AND author.tenant_id = message.tenant_id
UNION ALL
SELECT message.tenant_id,
       message.id AS message_id,
       'taskmeta:' || message.task_id AS inbox_id,
       NULL::text AS source_room_id,
       message.meta_seq AS source_sequence,
       message.author_actor_id,
       author.display_name AS author,
       author.kind AS author_kind,
       message.body,
       message.segments,
       'conversation'::text AS message_kind,
       message.created_at,
       '[]'::jsonb AS context_message_ids,
       COALESCE((
           SELECT jsonb_agg(jsonb_build_object('document_id', value.value ->> 'document_id'))
           FROM jsonb_array_elements(message.segments) value(value)
           WHERE value.value ->> 'document_id' IS NOT NULL
       ), '[]'::jsonb)::jsonb AS resource_references
FROM public.task_meta_callback_messages message
JOIN public.task_meta_callbacks callback
  ON callback.task_id = message.task_id
  AND callback.tenant_id = message.tenant_id
  AND callback.generation = message.generation
JOIN public.actors author
  ON author.id = message.author_actor_id
  AND author.tenant_id = message.tenant_id;

CREATE OR REPLACE VIEW memory_source.conversation_messages AS
SELECT message.id,
       message.tenant_id,
       message.room_id,
       message.author_actor_id,
       author.display_name AS author_display_name,
       author.kind AS author_kind,
       message.message_kind,
       message.body,
       message.created_at
FROM public.messages message
JOIN public.actors author
  ON author.id = message.author_actor_id
 AND author.tenant_id = message.tenant_id
WHERE message.message_kind = 'conversation';

CREATE OR REPLACE FUNCTION memory_source.proactive_exchanges(p_tenant_id text, p_owner_actor_id text, p_before timestamp with time zone) RETURNS TABLE(message_id text, source text, output_body text, output_at timestamp with time zone, "position" integer, author text, author_kind text, body text, at timestamp with time zone)
    LANGUAGE sql STABLE
    AS $$
SELECT output.message_id, output.source, first_message.body,
    first_message.created_at,
    coalesce(later.position, 0)::int,
    coalesce(later.author, ''),
    coalesce(later.author_kind, ''),
    coalesce(later.body, ''),
    later.created_at
FROM proactive_outputs output
JOIN messages first_message ON first_message.id = output.message_id
LEFT JOIN LATERAL (
    SELECT row_number() OVER (ORDER BY next_message.created_at, next_message.id)::int AS position,
        author.display_name AS author, author.kind AS author_kind, next_message.body,
        next_message.created_at
    FROM messages next_message
    JOIN actors author ON author.id = next_message.author_actor_id AND author.tenant_id = next_message.tenant_id
    WHERE next_message.room_id = output.room_id
      AND next_message.tenant_id = output.tenant_id
      AND next_message.message_kind = 'conversation'
      AND (next_message.created_at, next_message.id) > (first_message.created_at, first_message.id)
    ORDER BY next_message.created_at, next_message.id
    LIMIT 20
) later ON true
WHERE output.tenant_id = p_tenant_id AND output.owner_actor_id = p_owner_actor_id
  AND output.created_at < p_before
ORDER BY output.created_at, output.message_id, later.position
$$;

ALTER TABLE public.rooms
DROP CONSTRAINT IF EXISTS rooms_history_cleared_through_room_seq_check;

ALTER TABLE public.rooms
DROP COLUMN IF EXISTS history_cleared_through_room_seq;
ALTER TABLE public.agent_local_runs
DROP COLUMN IF EXISTS history_cleared_at;
ALTER TABLE public.voice_sessions
DROP COLUMN IF EXISTS history_cleared_at;
ALTER TABLE public.agent_execution_contexts
DROP CONSTRAINT IF EXISTS agent_execution_contexts_reset_generation_check;
ALTER TABLE public.agent_execution_contexts
DROP COLUMN IF EXISTS reset_generation;
