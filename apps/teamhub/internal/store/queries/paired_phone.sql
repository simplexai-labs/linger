-- name: CreateMobilePairingInvite :one
INSERT INTO mobile_pairing_invites (id, account_id, token_hash, expires_at)
VALUES ($1, $2, $3, now() + sqlc.arg(lifetime)::interval)
RETURNING id, expires_at;

-- name: ConsumeMobilePairingInvite :one
-- Spends one live invite; a used or expired invite returns no row.
UPDATE mobile_pairing_invites
SET consumed_at = now()
WHERE token_hash = $1 AND consumed_at IS NULL AND expires_at > now()
RETURNING id, account_id;

-- name: CreatePendingPairedPhone :one
INSERT INTO paired_phones (id, account_id, public_key, name, platform, confirmation_code, device_id)
VALUES ($1, $2, $3, $4, $5, $6, sqlc.narg(device_id))
RETURNING id;

-- name: CreatePhoneSession :one
-- A device Session has no idle renewal; the Gateway replaces it before it
-- expires.
INSERT INTO auth_sessions (id, account_id, token_hash, expires_at)
VALUES ($1, $2, $3, now() + sqlc.arg(lifetime)::interval)
RETURNING id;

-- name: GetPairedPhoneByKey :one
SELECT p.id, p.account_id, p.session_id, p.removed_at, p.approved_at, p.confirmation_code, p.created_at,
       s.token_hash AS session_token_hash, s.expires_at AS session_expires_at,
       s.revoked_at AS session_revoked_at
FROM paired_phones p
LEFT JOIN auth_sessions s ON s.id = p.session_id
WHERE p.public_key = $1
FOR UPDATE OF p;

-- name: DeletePendingPairedPhone :exec
DELETE FROM paired_phones WHERE id = $1 AND approved_at IS NULL;

-- name: GetPairedPhoneDeviceID :one
SELECT device_id FROM paired_phones
WHERE id = $1 AND account_id = $2;

-- name: LockPendingPairedPhoneForApproval :one
SELECT id, device_id FROM paired_phones
WHERE id = $1 AND account_id = $2 AND approved_at IS NULL AND removed_at IS NULL
  AND created_at > now() - sqlc.arg(pending_lifetime)::interval
FOR UPDATE;

-- name: ReplaceApprovedPhonesByDeviceID :many
-- Atomically retires earlier approved rows belonging to the same Account and
-- stable mobile device_id right before approving the replacement pairing.
UPDATE paired_phones
SET removed_at = now(), push_grant = NULL, push_service_url = NULL, push_public_key = NULL
WHERE account_id = $1 AND device_id = sqlc.arg(device_id)::text AND id <> sqlc.arg(keep_id)::text
  AND approved_at IS NOT NULL AND removed_at IS NULL
RETURNING id, session_id;

-- name: ApprovePairedPhone :one
UPDATE paired_phones
SET approved_at = now(), session_id = $3, last_seen_at = now()
WHERE id = $1 AND account_id = $2 AND approved_at IS NULL AND removed_at IS NULL
  AND created_at > now() - sqlc.arg(pending_lifetime)::interval
RETURNING id;

-- name: ReplacePairedPhoneSession :exec
UPDATE paired_phones SET session_id = $2, last_seen_at = now() WHERE id = $1;

-- name: RevokePhoneSession :exec
UPDATE auth_sessions
SET revoked_at = coalesce(revoked_at, now()),
    revoked_reason = CASE WHEN revoked_at IS NULL THEN sqlc.arg(reason)::text ELSE revoked_reason END
WHERE id = $1;

-- name: TouchPairedPhone :exec
UPDATE paired_phones SET last_seen_at = now() WHERE id = $1 AND removed_at IS NULL;

-- name: ListPairedPhones :many
-- Pending phones older than the pending lifetime are left out; Resume or
-- the next approval attempt deletes them.
SELECT id, name, platform, created_at, last_seen_at, approved_at, confirmation_code,
       (push_grant IS NOT NULL)::boolean AS push_enabled
FROM paired_phones
WHERE account_id = $1 AND removed_at IS NULL
  AND (approved_at IS NOT NULL OR created_at > now() - sqlc.arg(pending_lifetime)::interval)
ORDER BY created_at DESC, id;

-- name: RemovePairedPhone :one
UPDATE paired_phones
SET removed_at = now(), push_grant = NULL, push_service_url = NULL, push_public_key = NULL
WHERE id = $1 AND account_id = $2 AND removed_at IS NULL
RETURNING session_id;

-- name: PairedPhoneExists :one
SELECT EXISTS (SELECT 1 FROM paired_phones WHERE id = $1 AND account_id = $2) AS exists;

-- name: GetPairedPhoneBySession :one
SELECT id, account_id FROM paired_phones
WHERE session_id = $1 AND removed_at IS NULL;

-- name: SetPairedPhonePushGrant :exec
UPDATE paired_phones
SET push_grant = sqlc.narg(push_grant),
    push_service_url = sqlc.narg(push_service_url),
    push_public_key = CASE
        WHEN sqlc.narg(push_grant)::text IS NULL THEN NULL
        WHEN sqlc.arg(update_push_public_key)::boolean THEN sqlc.narg(push_public_key)::bytea
        ELSE push_public_key
    END,
    push_language = CASE
        WHEN coalesce(sqlc.arg(push_language)::text, '') <> '' THEN sqlc.arg(push_language)::text
        ELSE push_language
    END
WHERE id = $1 AND removed_at IS NULL;

-- name: ClearPairedPhonePushGrant :exec
-- The Push Service refused the grant: it expired or the phone uninstalled.
UPDATE paired_phones SET push_grant = NULL, push_service_url = NULL
WHERE id = $1 AND push_grant = $2;

-- name: GetPairedPhonePushPreferences :one
SELECT push_replies, push_decisions, push_when_active, push_group_mode,
       (push_public_key IS NOT NULL)::boolean AS preview_enabled,
       push_language
FROM paired_phones
WHERE id = $1 AND removed_at IS NULL;

-- name: ListPushTargetsForRoom :many
-- Active participating Human members of the Room (or parent Room for a Thread)
-- who have an approved Paired Phone with a registered push grant, together with
-- their global and per-Room push settings and read watermark.
SELECT p.id, p.account_id, coalesce(p.session_id, '')::text AS session_id,
       p.push_grant::text AS push_grant, p.push_service_url::text AS push_service_url,
       human.id AS human_actor_id, p.push_replies, p.push_decisions, p.push_when_active,
       p.push_group_mode, p.push_public_key, p.push_language,
       coalesce(state.read_through_room_seq, 0)::bigint AS read_through_room_seq,
       coalesce(room_pref.push_mode, '')::text AS room_push_mode
FROM rooms r
JOIN actors human ON human.tenant_id = r.tenant_id AND human.kind = 'human'
JOIN active_room_members membership
  ON membership.room_id = collaboration_membership_room_id(r.id)
 AND membership.actor_id = human.id
JOIN paired_phones p ON p.account_id = human.account_id
LEFT JOIN room_member_states state ON state.room_id = r.id AND state.actor_id = human.id
LEFT JOIN room_member_states room_pref ON room_pref.room_id = COALESCE(r.parent_room_id, r.id) AND room_pref.actor_id = human.id
WHERE r.id = sqlc.arg(room_id)::text
  AND r.tenant_id = sqlc.arg(tenant_id)::text
  AND r.deleted_at IS NULL
  AND room_actor_participating(r.id, human.id)
  AND p.removed_at IS NULL AND p.approved_at IS NOT NULL
  AND p.push_grant IS NOT NULL;

-- name: SetPairedPhonePushPreferences :execrows
UPDATE paired_phones
SET push_replies = sqlc.arg(push_replies)::boolean,
    push_decisions = sqlc.arg(push_decisions)::boolean,
    push_when_active = sqlc.arg(push_when_active)::boolean,
    push_group_mode = CASE
        WHEN coalesce(sqlc.arg(push_group_mode)::text, '') <> '' THEN sqlc.arg(push_group_mode)::text
        ELSE push_group_mode
    END,
    push_public_key = CASE
        WHEN sqlc.arg(update_push_public_key)::boolean THEN sqlc.narg(push_public_key)::bytea
        ELSE push_public_key
    END,
    push_language = CASE
        WHEN coalesce(sqlc.arg(push_language)::text, '') <> '' THEN sqlc.arg(push_language)::text
        ELSE push_language
    END
WHERE id = $1 AND removed_at IS NULL;

-- name: GetMobilePushMessage :one
-- The facts a push job needs about one published Message: who wrote it and
-- where, whom it mentions or replies to, which Humans it asks to decide
-- something, preview fields for end-to-end encrypted alerts, whether a later
-- Agent message supersedes it, and whether this Message's Run is still working.
SELECT e.tenant_id, e.room_id, e.event_id, e.room_seq, e.occurred_at,
       m.id AS message_id, m.message_kind, m.mentioned_actor_ids, m.continues,
       m.body AS message_body, m.segments AS message_segments,
       coalesce(m.card_title, '')::text AS card_title,
       coalesce(m.card_kind, '')::text AS card_kind,
       (author.kind = 'agent')::boolean AS from_agent,
       author.display_name AS author_display_name,
       coalesce(parent_room.name, r.name, '')::text AS room_name,
       coalesce(parent_room.direct_human_actor_id, r.direct_human_actor_id, '')::text AS direct_human_actor_id,
       coalesce(m.author_actor_id = coalesce(parent_room.direct_agent_actor_id, r.direct_agent_actor_id), false)::boolean AS from_direct_agent,
       (r.parent_room_id IS NOT NULL)::boolean AS is_thread,
       EXISTS (
           SELECT 1 FROM decisions d
           WHERE d.message_id = m.id
       )::boolean AS has_decision,
       coalesce((
           SELECT array_agg(d.decider_actor_id ORDER BY d.decider_actor_id) FROM decisions d
           JOIN actors human ON human.id = d.decider_actor_id AND human.kind = 'human'
           WHERE d.message_id = m.id AND d.status = 'pending'
             AND (d.expires_at IS NULL OR d.expires_at > now())
             AND d.kind <> 'browser_takeover'
             AND NOT (d.kind = 'search_key' AND coalesce(d.view->>'reason', '') IN ('setup_tip', 'quota_tip'))
       ), '{}')::text[] AS decider_actor_ids,
       coalesce((
           SELECT coalesce(
               nullif(btrim(d.view->>'title'), ''),
               nullif(btrim(d.view->>'prompt'), ''),
               nullif(btrim(d.view->>'origin'), ''),
               nullif(btrim(d.view->>'app_name'), ''),
               ''
           )
           FROM decisions d
           WHERE d.message_id = m.id AND d.status = 'pending'
             AND (d.expires_at IS NULL OR d.expires_at > now())
             AND d.kind <> 'browser_takeover'
             AND NOT (d.kind = 'search_key' AND coalesce(d.view->>'reason', '') IN ('setup_tip', 'quota_tip'))
           ORDER BY d.created_at, d.id
           LIMIT 1
       ), '')::text AS decision_summary,
       coalesce((
           SELECT array_agg(DISTINCT ref_msg.author_actor_id ORDER BY ref_msg.author_actor_id)
           FROM messages ref_msg
           JOIN actors ref_author ON ref_author.id = ref_msg.author_actor_id AND ref_author.kind = 'human'
           WHERE ref_msg.tenant_id = e.tenant_id
             AND (
                 (m.reply_to_message_id IS NOT NULL AND ref_msg.id = m.reply_to_message_id)
                 OR (cardinality(m.context_message_ids) > 0 AND ref_msg.id = ANY(m.context_message_ids))
                 OR (r.parent_room_id IS NOT NULL AND r.root_message_id IS NOT NULL AND ref_msg.id = r.root_message_id)
             )
       ), '{}')::text[] AS replied_actor_ids,
       coalesce(first_att.filename, '')::text AS first_attachment_filename,
       coalesce(first_att.media_type, '')::text AS first_attachment_media_type,
       -- In a direct chat any later non-continuing, non-decision Agent reply
       -- speaks for this one; in a collaboration Room/Thread a later
       -- non-continuing, non-decision reply from the same Agent supersedes it
       -- only when every Human directly addressed by this Message is still
       -- addressed by the later Message, so a subsequent peer message never
       -- drops a Human's mention or reply alert.
       EXISTS (
           SELECT 1 FROM room_events later
           JOIN messages lm ON lm.id = later.resource_id
           JOIN actors la ON la.id = lm.author_actor_id AND la.kind = 'agent'
           WHERE later.room_id = e.room_id AND later.event_type = 'message.created'
             AND later.room_seq > e.room_seq AND lm.message_kind = 'conversation'
             AND NOT lm.continues
             AND NOT EXISTS (
                 SELECT 1 FROM decisions ld
                 WHERE ld.message_id = lm.id
             )
             AND (
                 coalesce(parent_room.direct_human_actor_id, r.direct_human_actor_id) IS NOT NULL
                 OR (
                     lm.author_actor_id = m.author_actor_id
                     AND NOT EXISTS (
                         SELECT addressed_id FROM (
                             SELECT hm.id AS addressed_id
                             FROM actors hm
                             WHERE hm.tenant_id = e.tenant_id AND hm.kind = 'human'
                               AND hm.id = ANY(m.mentioned_actor_ids)
                             UNION
                             SELECT ref_m.author_actor_id AS addressed_id
                             FROM messages ref_m
                             JOIN actors ref_a ON ref_a.id = ref_m.author_actor_id AND ref_a.kind = 'human'
                             WHERE ref_m.tenant_id = e.tenant_id
                               AND (
                                   (m.reply_to_message_id IS NOT NULL AND ref_m.id = m.reply_to_message_id)
                                   OR (cardinality(m.context_message_ids) > 0 AND ref_m.id = ANY(m.context_message_ids))
                                   OR (r.parent_room_id IS NOT NULL AND r.root_message_id IS NOT NULL AND ref_m.id = r.root_message_id)
                               )
                         ) m_addressed
                         WHERE m_addressed.addressed_id NOT IN (
                             SELECT hl.id
                             FROM actors hl
                             WHERE hl.tenant_id = e.tenant_id AND hl.kind = 'human'
                               AND hl.id = ANY(lm.mentioned_actor_ids)
                             UNION
                             SELECT lref_m.author_actor_id
                             FROM messages lref_m
                             JOIN actors lref_a ON lref_a.id = lref_m.author_actor_id AND lref_a.kind = 'human'
                             WHERE lref_m.tenant_id = e.tenant_id
                               AND (
                                   (lm.reply_to_message_id IS NOT NULL AND lref_m.id = lm.reply_to_message_id)
                                   OR (cardinality(lm.context_message_ids) > 0 AND lref_m.id = ANY(lm.context_message_ids))
                                   OR (r.parent_room_id IS NOT NULL AND r.root_message_id IS NOT NULL AND lref_m.id = r.root_message_id)
                               )
                         )
                     )
                 )
             )
       )::boolean AS superseded,
       -- Suppress the delayed completion/recovery message push when its
       -- meeting quick notes have already settled ready (and therefore
       -- enqueued the immediate meeting_summary_* milestone alert).
       EXISTS (
           SELECT 1
           FROM jsonb_array_elements(
               CASE WHEN jsonb_typeof(m.segments) = 'array' THEN m.segments ELSE '[]'::jsonb END
           ) AS seg(elem)
           JOIN capture_sessions capture
             ON capture.id = seg.elem->>'capture_id'
            AND capture.tenant_id = m.tenant_id
           WHERE seg.elem->>'type' = 'meeting_notes'
             AND capture.quick_notes_state = 'ready'
       )::boolean AS meeting_summary_ready,
       -- Scope the active-run delay to this Message's own Run (or author in
       -- the same Room/Thread when no local_run_id is recorded) so another
       -- Agent working in the same Room does not delay a finished reply.
       EXISTS (
           SELECT 1 FROM room_agent_runs run
           WHERE run.context_room_id = COALESCE(r.parent_room_id, e.room_id)
             AND run.status = 'running'
             AND NOT agent_local_run_replied(run.run_id)
             AND (
                 (m.local_run_id IS NOT NULL AND run.run_id = m.local_run_id)
                 OR (m.local_run_id IS NULL AND run.room_id = e.room_id AND run.agent_actor_id = m.author_actor_id)
             )
       )::boolean AS run_active
FROM room_events e
JOIN messages m ON m.id = e.resource_id
JOIN actors author ON author.id = m.author_actor_id
JOIN rooms r ON r.id = e.room_id
LEFT JOIN rooms parent_room ON parent_room.id = r.parent_room_id AND parent_room.deleted_at IS NULL
LEFT JOIN LATERAL (
    SELECT dv.filename, dv.media_type
    FROM jsonb_array_elements(
        CASE WHEN jsonb_typeof(m.attachments) = 'array' THEN m.attachments ELSE '[]'::jsonb END
    ) WITH ORDINALITY AS att(elem, ord)
    JOIN document_versions dv ON dv.id = att.elem->>'document_version_id' AND dv.tenant_id = m.tenant_id
    ORDER BY att.ord
    LIMIT 1
) first_att ON true
WHERE e.event_id = $1 AND e.event_type = 'message.created' AND r.deleted_at IS NULL;

-- name: EnqueueMobileMilestonePush :exec
-- Enqueues a mobile.milestone_push River job in the caller's transaction only
-- when at least one approved Paired Phone in the tenant holds a live push
-- grant, mirroring the room_events_mobile_push trigger.
WITH inserted AS (
    INSERT INTO river_job (kind, queue, args, max_attempts)
    SELECT 'mobile.milestone_push', 'mobile', sqlc.arg(args)::jsonb, 5
    WHERE EXISTS (
        SELECT 1
        FROM paired_phones p
        JOIN actors human ON human.account_id = p.account_id AND human.kind = 'human'
        WHERE human.tenant_id = sqlc.arg(tenant_id)::text
          AND p.removed_at IS NULL AND p.approved_at IS NOT NULL AND p.push_grant IS NOT NULL
    )
    RETURNING id
)
SELECT notify_river_queue('mobile')
FROM inserted;

-- name: GetMobilePushFailedRun :one
-- Loads the facts needed to deliver a zero-delay run-failure push for a meta
-- Room/Thread Run that terminated abnormally as failed without user-requested
-- cancellation, background-only status, or a still-current visible reply.
-- Also serves as the single eligibility check at enqueue time so ineligible
-- failed Runs do not insert no-op milestone jobs.
SELECT ctx.tenant_id,
       run.run_id,
       run.status_room_id::text AS room_id,
       ctx.agent_actor_id,
       coalesce(agent_actor.display_name, '')::text AS agent_display_name,
       coalesce(parent_room.name, target_room.name, '')::text AS room_name,
       coalesce(parent_room.direct_human_actor_id, target_room.direct_human_actor_id, '')::text AS direct_human_actor_id,
       coalesce(ctx.agent_actor_id = coalesce(parent_room.direct_agent_actor_id, target_room.direct_agent_actor_id), false)::boolean AS from_direct_agent,
       coalesce((
           SELECT array_agg(DISTINCT trigger_author.id ORDER BY trigger_author.id)
           FROM (
               SELECT src_msg.author_actor_id AS actor_id
               FROM agent_local_run_inputs rel
               JOIN agent_runtime_inputs inp
                 ON inp.context_key = rel.context_key AND inp.input_id = rel.input_id
               JOIN messages src_msg
                 ON src_msg.id = inp.source_message_id
                AND src_msg.tenant_id = ctx.tenant_id
               WHERE rel.run_id = run.run_id
                 AND inp.source_message_id IS NOT NULL
               UNION
               SELECT src_msg.author_actor_id AS actor_id
               FROM agent_local_run_inputs rel
               JOIN agent_runtime_inputs inp
                 ON inp.context_key = rel.context_key AND inp.input_id = rel.input_id
               JOIN LATERAL (
                   SELECT jsonb_array_elements_text(
                       CASE WHEN inp.source_kind = 'inbox'
                         AND jsonb_typeof(inp.payload->'invocationMessageIds') = 'array'
                         THEN inp.payload->'invocationMessageIds'
                         ELSE '[]'::jsonb END
                   ) AS id
               ) inv ON true
               JOIN messages src_msg
                 ON src_msg.id = inv.id
                AND src_msg.tenant_id = ctx.tenant_id
               WHERE rel.run_id = run.run_id
               UNION
               SELECT root_msg.author_actor_id AS actor_id
               FROM messages root_msg
               WHERE target_room.parent_room_id IS NOT NULL
                 AND target_room.root_message_id IS NOT NULL
                 AND root_msg.id = target_room.root_message_id
                 AND root_msg.tenant_id = ctx.tenant_id
           ) src
           JOIN actors trigger_author
             ON trigger_author.id = src.actor_id
            AND trigger_author.tenant_id = ctx.tenant_id
            AND trigger_author.kind = 'human'
       ), '{}')::text[] AS triggered_human_actor_ids
FROM agent_local_runs run
JOIN agent_execution_contexts ctx ON ctx.context_key = run.context_key
JOIN rooms target_room
  ON target_room.id = run.status_room_id
 AND target_room.tenant_id = ctx.tenant_id
 AND target_room.deleted_at IS NULL
 AND target_room.deletion_started_at IS NULL
LEFT JOIN rooms parent_room
  ON parent_room.id = target_room.parent_room_id AND parent_room.deleted_at IS NULL
LEFT JOIN actors agent_actor
  ON agent_actor.id = ctx.agent_actor_id AND agent_actor.tenant_id = ctx.tenant_id
WHERE run.run_id = sqlc.arg(run_id)::text
  AND ctx.context_kind = 'meta'
  AND run.status = 'failed'
  AND NOT run.cancellation_requested
  AND run.status_room_id IS NOT NULL
  AND NOT EXISTS (
      SELECT 1
      FROM (
          SELECT max(replied_at) AS latest_replied_at
          FROM (
              SELECT rm.created_at AS replied_at
              FROM messages rm
              WHERE rm.local_run_id = run.run_id
                AND rm.tenant_id = ctx.tenant_id
                AND rm.message_kind = 'conversation'
                AND NOT rm.continues
                AND NOT EXISTS (
                    SELECT 1 FROM decisions d WHERE d.message_id = rm.id
                )
              UNION ALL
              SELECT ev.created_at AS replied_at
              FROM agent_runtime_status_events ev
              WHERE ev.local_run_id = run.run_id
                AND ev.event_type = 'presentation.output_created'
                AND NOT coalesce((ev.payload->>'continues')::boolean, false)
                AND (
                    ev.message_id IS NULL
                    OR NOT EXISTS (
                        SELECT 1 FROM decisions d WHERE d.message_id = ev.message_id
                    )
                )
          ) replies
      ) latest
      WHERE latest.latest_replied_at IS NOT NULL
        AND NOT EXISTS (
            SELECT 1
            FROM agent_local_run_inputs steer_rel
            JOIN agent_runtime_inputs steer_inp
              ON steer_inp.context_key = steer_rel.context_key
             AND steer_inp.input_id = steer_rel.input_id
            WHERE steer_rel.run_id = run.run_id
              AND steer_rel.relation = 'steer'
              AND steer_inp.created_at > latest.latest_replied_at
        )
        AND NOT EXISTS (
            SELECT 1
            FROM messages later_msg
            WHERE later_msg.local_run_id = run.run_id
              AND later_msg.tenant_id = ctx.tenant_id
              AND later_msg.message_kind = 'conversation'
              AND later_msg.continues
              AND later_msg.created_at > latest.latest_replied_at
        )
        AND NOT EXISTS (
            SELECT 1
            FROM agent_runtime_status_events later_ev
            WHERE later_ev.local_run_id = run.run_id
              AND later_ev.event_type = 'presentation.output_created'
              AND coalesce((later_ev.payload->>'continues')::boolean, false)
              AND later_ev.created_at > latest.latest_replied_at
        )
  )
  AND NOT (
      NOT agent_local_run_serves_chat(run.run_id)
      AND (
          (
              EXISTS (
                  SELECT 1
                  FROM agent_local_run_inputs rel
                  WHERE rel.run_id = run.run_id
              )
              AND NOT EXISTS (
                  SELECT 1
                  FROM agent_local_run_inputs rel
                  JOIN agent_runtime_inputs inp
                    ON inp.context_key = rel.context_key AND inp.input_id = rel.input_id
                  WHERE rel.run_id = run.run_id
                    AND coalesce(
                        agent_runtime_input_visibility_kind(inp.payload, coalesce(inp.source_inbox_id, ''), inp.source_kind),
                        ''
                    ) NOT IN ('background_routine', 'background_proactive', 'background_callback', 'background_check')
              )
          )
          OR (
              NOT EXISTS (
                  SELECT 1
                  FROM agent_local_run_inputs rel
                  WHERE rel.run_id = run.run_id
              )
              AND coalesce(run.visibility_kind, '') IN ('background_routine', 'background_proactive', 'background_callback', 'background_check')
          )
      )
  );
