-- name: ListIMChannelBindingsForActor :many
SELECT id, tenant_id, account_id, human_actor_id, provider, enabled,
       sealed_credentials, config_json, adapter_state_json,
       outbound_room_id, outbound_room_seq, pending_card_json,
       runtime_status, runtime_error_code, cooldown_until,
       last_inbound_at, last_outbound_at, created_at, updated_at
FROM im_channel_bindings
WHERE tenant_id = sqlc.arg(tenant_id)::text
  AND human_actor_id = sqlc.arg(human_actor_id)::text
ORDER BY created_at ASC;

-- name: GetIMChannelBindingForActor :one
SELECT id, tenant_id, account_id, human_actor_id, provider, enabled,
       sealed_credentials, config_json, adapter_state_json,
       outbound_room_id, outbound_room_seq, pending_card_json,
       runtime_status, runtime_error_code, cooldown_until,
       last_inbound_at, last_outbound_at, created_at, updated_at
FROM im_channel_bindings
WHERE tenant_id = sqlc.arg(tenant_id)::text
  AND human_actor_id = sqlc.arg(human_actor_id)::text
  AND provider = sqlc.arg(provider)::text;

-- name: GetIMChannelBindingByID :one
SELECT id, tenant_id, account_id, human_actor_id, provider, enabled,
       sealed_credentials, config_json, adapter_state_json,
       outbound_room_id, outbound_room_seq, pending_card_json,
       runtime_status, runtime_error_code, cooldown_until,
       last_inbound_at, last_outbound_at, created_at, updated_at
FROM im_channel_bindings
WHERE id = sqlc.arg(id)::text;

-- name: ListEnabledIMChannelBindings :many
-- Expiry competes with adoption for the same claim. Read delivery and cleanup
-- in one snapshot so a session can never be both live and retired.
WITH expired AS (
    DELETE FROM im_channel_pairings p
    USING im_channel_session_cleanup c
    WHERE c.id = p.binding_id AND (c.config_json->>'pairing_deadline')::timestamptz <= now()
    RETURNING p.binding_id
), unreachable AS (
    DELETE FROM im_channel_session_cleanup c
    WHERE NOT EXISTS (
        SELECT 1 FROM local_computers pc
        WHERE pc.computer_id = c.config_json->>'computer_id'
          AND pc.owner_tenant_id = c.tenant_id AND pc.owner_actor_id = c.human_actor_id
          AND pc.removed_at IS NULL
    ) AND NOT EXISTS (SELECT 1 FROM im_channel_pairings p WHERE p.binding_id = c.id)
    RETURNING c.id
)
SELECT b.id, b.tenant_id, b.account_id, b.human_actor_id, b.provider, b.enabled,
       b.sealed_credentials, b.config_json, b.adapter_state_json,
       b.outbound_room_id, b.outbound_room_seq, b.pending_card_json,
       b.runtime_status, b.runtime_error_code, b.cooldown_until,
       b.last_inbound_at, b.last_outbound_at, b.created_at, b.updated_at,
       reg.actor_id AS another_me_actor_id,
       room.id AS another_me_room_id, false AS cleanup_pending
FROM im_channel_bindings b
LEFT JOIN agent_registrations reg
  ON reg.tenant_id = b.tenant_id
 AND reg.represented_human_actor_id = b.human_actor_id
 AND reg.agent_type = 'anotherme'
 AND reg.status = 'active'
LEFT JOIN rooms room
  ON room.tenant_id = reg.tenant_id
 AND room.channel_kind = b.provider
 AND room.channel_human_actor_id = reg.represented_human_actor_id
 AND room.channel_agent_actor_id = reg.actor_id
 AND room.deletion_started_at IS NULL
WHERE b.enabled = true
UNION ALL
SELECT c.id, c.tenant_id, c.account_id, c.human_actor_id, c.provider, false,
       c.sealed_credentials, c.config_json, '{}'::jsonb, NULL, 0, NULL,
       'disconnected', NULL, NULL, NULL, NULL, now(), now(), NULL, NULL, true
FROM im_channel_session_cleanup c
WHERE (c.config_json ? 'pairing_started' OR c.config_json->>'pairing_deadline' IS NULL OR (c.config_json->>'pairing_deadline')::timestamptz <= now())
  AND NOT EXISTS (SELECT 1 FROM unreachable u WHERE u.id = c.id)
  AND (NOT EXISTS (SELECT 1 FROM im_channel_pairings p WHERE p.binding_id = c.id)
       OR EXISTS (SELECT 1 FROM expired e WHERE e.binding_id = c.id))
ORDER BY created_at ASC;

-- name: ListEnabledIMChannelWakeRoomIDs :many
SELECT DISTINCT COALESCE(room.id, b.outbound_room_id)::text AS room_id
FROM im_channel_bindings b
LEFT JOIN agent_registrations reg
  ON reg.tenant_id = b.tenant_id
 AND reg.represented_human_actor_id = b.human_actor_id
 AND reg.agent_type = 'anotherme'
 AND reg.status = 'active'
LEFT JOIN rooms room
  ON room.tenant_id = reg.tenant_id
 AND room.channel_kind = b.provider
 AND room.channel_human_actor_id = reg.represented_human_actor_id
 AND room.channel_agent_actor_id = reg.actor_id
 AND room.deletion_started_at IS NULL
WHERE b.enabled = true
  AND COALESCE(room.id, b.outbound_room_id) IS NOT NULL
  AND COALESCE(room.id, b.outbound_room_id) <> '';

-- name: HasEnabledIMChannelBindingForRoom :one
SELECT (
    EXISTS (
        SELECT 1
        FROM im_channel_bindings b
        WHERE b.enabled = true
          AND b.outbound_room_id = sqlc.arg(room_id)::text
    )
    OR EXISTS (
        SELECT 1
        FROM rooms r
        JOIN im_channel_bindings b
          ON b.tenant_id = r.tenant_id
         AND b.human_actor_id = r.channel_human_actor_id
         AND b.provider = r.channel_kind
         AND b.enabled = true
        WHERE r.id = sqlc.arg(room_id)::text
          AND r.channel_kind IS NOT NULL
          AND r.deletion_started_at IS NULL
    )
)::boolean AS has_binding;

-- name: GetChannelRoomForActor :one
SELECT r.id AS room_id, r.channel_agent_actor_id AS agent_actor_id
FROM rooms r
JOIN agent_registrations reg
  ON reg.tenant_id = r.tenant_id
 AND reg.actor_id = r.channel_agent_actor_id
 AND reg.represented_human_actor_id = r.channel_human_actor_id
 AND reg.agent_type = 'anotherme'
 AND reg.status = 'active'
WHERE r.tenant_id = sqlc.arg(tenant_id)::text
  AND r.channel_human_actor_id = sqlc.arg(human_actor_id)::text
  AND r.channel_kind = sqlc.arg(channel_kind)::text
  AND r.deletion_started_at IS NULL
LIMIT 1;

-- name: GetIMChannelDecisionState :one
SELECT room_id,
       status,
       (status = 'pending' AND (expires_at IS NULL OR expires_at > clock_timestamp()))::boolean AS open
FROM decisions
WHERE id = sqlc.arg(decision_id)::text;

-- name: IsDocumentBoundToRoom :one
SELECT EXISTS (
    SELECT 1
    FROM document_context_bindings
    WHERE document_id = sqlc.arg(document_id)::text
      AND binding_kind = 'room'
      AND room_id = sqlc.arg(room_id)::text
      AND status = 'active'
)::boolean AS bound;

-- name: CompleteIMChannelSessionCleanup :exec
DELETE FROM im_channel_session_cleanup WHERE id = sqlc.arg(id)::text;

-- name: MarkIMChannelPairingStarted :exec
-- An acknowledged start can be retired as soon as another attempt owns the
-- slot. A lost response still needs the deadline in case launch is in flight.
UPDATE im_channel_session_cleanup
SET config_json = config_json || '{"pairing_started":true}'::jsonb
WHERE id = sqlc.arg(id)::text;

-- name: BeginIMChannelPairing :execrows
-- Reserve cleanup before any local credentials can be created. The record
-- remains hidden while this attempt owns the pairing slot.
WITH reservation AS (
    INSERT INTO im_channel_session_cleanup
        (id, tenant_id, human_actor_id, account_id, provider, sealed_credentials, config_json)
    SELECT sqlc.arg(id)::text, sqlc.arg(tenant_id)::text, sqlc.arg(human_actor_id)::text,
            sqlc.arg(account_id)::text, sqlc.arg(provider)::text, sqlc.arg(sealed_credentials)::bytea,
            sqlc.arg(config_json)::jsonb || jsonb_build_object('pairing_deadline', now() + make_interval(secs => sqlc.arg(ttl_seconds)::int))
    FROM local_computers pc
    WHERE pc.computer_id = (sqlc.arg(config_json)::jsonb)->>'computer_id'
      AND pc.owner_tenant_id = sqlc.arg(tenant_id)::text AND pc.owner_actor_id = sqlc.arg(human_actor_id)::text
      AND pc.removed_at IS NULL
    FOR SHARE
    RETURNING id, tenant_id, human_actor_id, provider
)
INSERT INTO im_channel_pairings (tenant_id, human_actor_id, provider, binding_id)
SELECT tenant_id, human_actor_id, provider, id FROM reservation
ON CONFLICT (tenant_id, human_actor_id, provider) DO UPDATE SET binding_id = EXCLUDED.binding_id;

-- name: UpsertIMChannelBinding :one
-- Lock the Computer before its binding, then claim the pairing. Pause and
-- disconnect already lock the binding before cancelling a pending pairing.
WITH verified AS (
    SELECT c.id, c.tenant_id, c.human_actor_id, c.provider
    FROM im_channel_session_cleanup c JOIN local_computers pc
      ON pc.computer_id = c.config_json->>'computer_id'
     AND pc.owner_tenant_id = c.tenant_id AND pc.owner_actor_id = c.human_actor_id
     AND pc.removed_at IS NULL
    WHERE c.id = sqlc.arg(id)::text AND c.tenant_id = sqlc.arg(tenant_id)::text
      AND c.human_actor_id = sqlc.arg(human_actor_id)::text AND c.provider = sqlc.arg(provider)::text
      AND (c.config_json->>'pairing_deadline')::timestamptz > now()
      AND c.config_json->>'computer_id' = (sqlc.arg(config_json)::jsonb)->>'computer_id'
      AND c.config_json->>'fingerprint' = (sqlc.arg(config_json)::jsonb)->>'fingerprint'
    FOR SHARE OF pc
), claim AS (
    DELETE FROM im_channel_pairings p USING verified v
    WHERE p.tenant_id = v.tenant_id AND p.human_actor_id = v.human_actor_id
      AND p.provider = v.provider AND p.binding_id = v.id
      AND v.id IS DISTINCT FROM (
          SELECT b.id FROM im_channel_bindings b
          WHERE b.tenant_id = v.tenant_id AND b.human_actor_id = v.human_actor_id
            AND b.provider = v.provider
          FOR UPDATE
      )
    RETURNING p.binding_id
), adopted AS (
    DELETE FROM im_channel_session_cleanup c USING claim
    WHERE c.id = claim.binding_id
), reread AS (
    -- The Room exists before its first binding, so its Agent may already have
    -- read a channel without capabilities.
    UPDATE agent_execution_contexts
    SET state_revision = state_revision + 1, updated_at = clock_timestamp()
    WHERE context_kind = 'meta' AND room_id = sqlc.narg(outbound_room_id)::text
      AND terminal_reason IS NULL
)
INSERT INTO im_channel_bindings (
    id, tenant_id, account_id, human_actor_id, provider, enabled,
    sealed_credentials, config_json, adapter_state_json,
    outbound_room_id, outbound_room_seq, pending_card_json,
    runtime_status, runtime_error_code, cooldown_until
)
SELECT
    sqlc.arg(id)::text,
    sqlc.arg(tenant_id)::text,
    sqlc.arg(account_id)::text,
    sqlc.arg(human_actor_id)::text,
    sqlc.arg(provider)::text,
    true,
    sqlc.arg(sealed_credentials)::bytea,
    sqlc.arg(config_json)::jsonb,
    '{}'::jsonb,
    sqlc.narg(outbound_room_id)::text,
    sqlc.arg(outbound_room_seq)::bigint,
    NULL,
    'starting',
    NULL,
    NULL
WHERE sqlc.arg(provider)::text NOT LIKE 'plugin.%' OR EXISTS (SELECT 1 FROM claim)
ON CONFLICT (tenant_id, human_actor_id, provider) DO UPDATE SET
    id = EXCLUDED.id,
    account_id = EXCLUDED.account_id,
    enabled = true,
    sealed_credentials = EXCLUDED.sealed_credentials,
    config_json = EXCLUDED.config_json,
    adapter_state_json = '{}'::jsonb,
    outbound_room_id = EXCLUDED.outbound_room_id,
    outbound_room_seq = EXCLUDED.outbound_room_seq,
    pending_card_json = NULL,
    runtime_status = 'starting',
    runtime_error_code = NULL,
    cooldown_until = NULL,
    last_inbound_at = NULL,
    last_outbound_at = NULL,
    updated_at = now()
RETURNING id, tenant_id, account_id, human_actor_id, provider, enabled,
          sealed_credentials, config_json, adapter_state_json,
          outbound_room_id, outbound_room_seq, pending_card_json,
          runtime_status, runtime_error_code, cooldown_until,
          last_inbound_at, last_outbound_at, created_at, updated_at;

-- name: SetIMChannelBindingEnabled :one
-- Only the winning write can supersede a pairing in this slot.
WITH changed AS (
    UPDATE im_channel_bindings
    SET id = CASE
            WHEN NOT enabled AND sqlc.arg(enabled)::boolean AND btrim(COALESCE(sqlc.narg(new_id)::text, '')) <> ''
            THEN sqlc.narg(new_id)::text
            ELSE id
        END,
        enabled = sqlc.arg(enabled)::boolean,
        runtime_status = CASE WHEN sqlc.arg(enabled)::boolean THEN 'starting' ELSE 'disconnected' END,
        runtime_error_code = NULL,
        cooldown_until = NULL,
        outbound_room_id = CASE WHEN sqlc.arg(enabled)::boolean THEN sqlc.narg(outbound_room_id)::text ELSE NULL END,
        outbound_room_seq = CASE WHEN sqlc.arg(enabled)::boolean THEN sqlc.arg(outbound_room_seq)::bigint ELSE 0 END,
        pending_card_json = NULL,
        updated_at = now()
    WHERE tenant_id = sqlc.arg(tenant_id)::text
      AND human_actor_id = sqlc.arg(human_actor_id)::text
      AND provider = sqlc.arg(provider)::text
      -- Optimistic guard: a stale or concurrent toggle never rewinds a live cursor.
      AND id = sqlc.arg(expected_id)::text
      AND enabled <> sqlc.arg(enabled)::boolean
      AND (NOT sqlc.arg(enabled)::boolean OR provider NOT LIKE 'plugin.%' OR EXISTS (
          SELECT 1 FROM local_computers pc
          WHERE pc.computer_id = im_channel_bindings.config_json->>'computer_id'
            AND pc.owner_tenant_id = im_channel_bindings.tenant_id
            AND pc.owner_actor_id = im_channel_bindings.human_actor_id
            AND pc.removed_at IS NULL
          FOR SHARE OF pc
      ))
    RETURNING *
), cancel AS (
    DELETE FROM im_channel_pairings p USING changed c
    WHERE p.tenant_id = c.tenant_id AND p.human_actor_id = c.human_actor_id
      AND p.provider = c.provider
), reread AS (
    -- Capabilities are readable only while the binding is enabled.
    UPDATE agent_execution_contexts context
    SET state_revision = context.state_revision + 1, updated_at = clock_timestamp()
    FROM changed c
    WHERE context.context_kind = 'meta' AND context.room_id = c.outbound_room_id
      AND context.terminal_reason IS NULL
)
SELECT * FROM changed;

-- name: DeleteIMChannelBinding :one
WITH changed AS (
    DELETE FROM im_channel_bindings
    WHERE tenant_id = sqlc.arg(tenant_id)::text
      AND human_actor_id = sqlc.arg(human_actor_id)::text
      AND provider = sqlc.arg(provider)::text
    RETURNING tenant_id, human_actor_id, provider
), cancel AS (
    DELETE FROM im_channel_pairings p USING changed c
    WHERE p.tenant_id = c.tenant_id AND p.human_actor_id = c.human_actor_id
      AND p.provider = c.provider
)
SELECT count(*)::bigint FROM changed;

-- name: DeleteUninstalledPluginChannels :one
-- Uninstalling a plugin removed its logins from this Computer. The same plugin
-- can still serve a channel from another Computer.
WITH changed AS (
    DELETE FROM im_channel_bindings
    WHERE tenant_id = sqlc.arg(tenant_id)::text
      AND human_actor_id = sqlc.arg(human_actor_id)::text
      AND starts_with(provider, 'plugin.' || sqlc.arg(plugin_id)::text || '.')
      AND config_json->>'computer_id' = sqlc.arg(computer_id)::text
    RETURNING tenant_id, human_actor_id, provider
), cancel AS (
    DELETE FROM im_channel_pairings p USING changed c
    WHERE p.tenant_id = c.tenant_id AND p.human_actor_id = c.human_actor_id
      AND p.provider = c.provider
)
SELECT count(*)::bigint FROM changed;

-- name: RetireComputerChannels :exec
-- The removed Computer can no longer acknowledge cleanup. Keep paused bindings
-- visible so their owner can explicitly reconnect on a different Computer.
WITH retired AS (
    DELETE FROM im_channel_session_cleanup
    WHERE config_json->>'computer_id' = sqlc.arg(computer_id)::text
    RETURNING id
), cancelled AS (
    DELETE FROM im_channel_pairings p USING retired r WHERE p.binding_id = r.id
)
UPDATE im_channel_bindings
SET enabled = false, runtime_status = 'disconnected', runtime_error_code = NULL,
    cooldown_until = NULL, outbound_room_id = NULL, outbound_room_seq = 0,
    pending_card_json = NULL, updated_at = now()
WHERE provider LIKE 'plugin.%' AND config_json->>'computer_id' = sqlc.arg(computer_id)::text
  AND enabled;

-- name: UpdateIMChannelRuntimeState :execrows
UPDATE im_channel_bindings
SET runtime_status = COALESCE(sqlc.narg(runtime_status)::text, runtime_status),
    runtime_error_code = CASE
        WHEN sqlc.arg(set_runtime_error_code)::boolean THEN sqlc.narg(runtime_error_code)::text
        ELSE runtime_error_code
    END,
    cooldown_until = CASE
        WHEN sqlc.arg(clear_cooldown)::boolean THEN NULL
        WHEN sqlc.narg(cooldown_until)::timestamptz IS NOT NULL THEN sqlc.narg(cooldown_until)::timestamptz
        ELSE cooldown_until
    END,
    adapter_state_json = CASE
        WHEN sqlc.narg(adapter_state_patch)::jsonb IS NOT NULL THEN
            CASE
                WHEN btrim(COALESCE(adapter_state_json->>'remote_user_id', '')) <> ''
                THEN (adapter_state_json || sqlc.narg(adapter_state_patch)::jsonb)
                     || jsonb_build_object('remote_user_id', adapter_state_json->'remote_user_id')
                WHEN btrim(COALESCE(config_json->>'remote_user_id', '')) <> ''
                THEN (adapter_state_json || sqlc.narg(adapter_state_patch)::jsonb) - 'remote_user_id'
                ELSE adapter_state_json || sqlc.narg(adapter_state_patch)::jsonb
            END
        ELSE adapter_state_json
    END,
    outbound_room_id = COALESCE(sqlc.narg(outbound_room_id)::text, outbound_room_id),
    outbound_room_seq = CASE
        WHEN sqlc.narg(outbound_room_id)::text IS NOT NULL
         AND outbound_room_id IS DISTINCT FROM sqlc.narg(outbound_room_id)::text
        THEN COALESCE(sqlc.narg(outbound_room_seq)::bigint, 0)
        ELSE GREATEST(outbound_room_seq, COALESCE(sqlc.narg(outbound_room_seq)::bigint, 0))
    END,
    pending_card_json = CASE
        WHEN sqlc.narg(outbound_room_id)::text IS NOT NULL
         AND outbound_room_id IS DISTINCT FROM sqlc.narg(outbound_room_id)::text
        THEN sqlc.narg(pending_card_json)::jsonb
        WHEN sqlc.arg(clear_pending_card)::boolean THEN
            CASE
                WHEN sqlc.narg(clear_pending_card_decision_id)::text IS NULL
                  OR pending_card_json->>'decisionId' = sqlc.narg(clear_pending_card_decision_id)::text
                THEN NULL
                ELSE pending_card_json
            END
        WHEN sqlc.narg(pending_card_json)::jsonb IS NOT NULL THEN sqlc.narg(pending_card_json)::jsonb
        ELSE pending_card_json
    END,
    last_inbound_at = CASE
        WHEN sqlc.arg(touch_inbound)::boolean THEN now()
        ELSE last_inbound_at
    END,
    last_outbound_at = CASE
        WHEN sqlc.arg(touch_outbound)::boolean THEN now()
        ELSE last_outbound_at
    END,
    updated_at = now()
WHERE id = sqlc.arg(id)::text
  AND enabled = true;

-- name: ClearIMChannelPendingCardByDecision :exec
UPDATE im_channel_bindings
SET pending_card_json = NULL,
    updated_at = now()
WHERE id = sqlc.arg(id)::text
  AND pending_card_json->>'decisionId' = sqlc.arg(decision_id)::text;

-- name: MergeIMChannelAdapterState :exec
UPDATE im_channel_bindings
SET adapter_state_json = CASE
        WHEN sqlc.narg(adapter_state_patch)::jsonb IS NOT NULL THEN
            CASE
                WHEN btrim(COALESCE(adapter_state_json->>'remote_user_id', '')) <> ''
                THEN (adapter_state_json || sqlc.narg(adapter_state_patch)::jsonb)
                     || jsonb_build_object('remote_user_id', adapter_state_json->'remote_user_id')
                WHEN btrim(COALESCE(config_json->>'remote_user_id', '')) <> ''
                THEN (adapter_state_json || sqlc.narg(adapter_state_patch)::jsonb) - 'remote_user_id'
                ELSE adapter_state_json || sqlc.narg(adapter_state_patch)::jsonb
            END
        ELSE adapter_state_json
    END,
    last_inbound_at = now(),
    updated_at = now()
WHERE id = sqlc.arg(id)::text
  AND enabled = true;
