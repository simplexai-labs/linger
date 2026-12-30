-- name: ConfigurationOwner :one
-- The local owner is provisioned first, as in GetOwnerAccount.
SELECT h.id, h.tenant_id, a.id AS account_id, coalesce(a.generation_language,'')::text AS language
FROM actors h JOIN accounts a ON a.id=h.account_id
WHERE h.kind='human' AND h.tenant_id=$1 AND h.id=$2
  AND a.id=(SELECT id FROM accounts ORDER BY created_at, id LIMIT 1);

-- name: ListConfigurationAgents :many
SELECT r.actor_id, a.display_name, r.description, r.instructions, r.avatar_key,
       r.local_runtime_type, r.runtime_model, r.runtime_reasoning_effort, r.follows_another_me_runtime
FROM agent_registrations r JOIN actors a ON a.id=r.actor_id
WHERE r.tenant_id=$1 AND r.created_by_actor_id=$2 AND r.agent_type='general' AND r.status='active'
ORDER BY r.actor_id;

-- name: ListConfigurationRules :many
SELECT r.id, r.name, r.instruction, r.mention_actor_id, r.cadence_kind, r.timezone,
       r.hour, r.minute, r.weekdays, r.interval_minutes, r.run_at,
       coalesce(r.trigger->0->>'type','')::text AS listener_type
FROM room_reminders r
JOIN rooms rm ON rm.id=r.room_id AND rm.tenant_id=r.tenant_id
  AND rm.deleted_at IS NULL AND rm.deletion_started_at IS NULL
WHERE r.tenant_id=sqlc.arg(tenant_id)::text AND r.tracking_item_id IS NULL
  AND (r.created_by_actor_id=sqlc.arg(owner_id)::text OR EXISTS (
      SELECT 1 FROM agent_registrations a WHERE a.actor_id=r.created_by_actor_id
        AND a.represented_human_actor_id=sqlc.arg(owner_id)::text AND a.status='active'))
  AND (r.cadence_kind IS DISTINCT FROM 'once' OR (r.enabled AND r.run_at > now()))
ORDER BY r.id;

-- name: ListConfigurationImports :many
SELECT * FROM configuration_imports WHERE owner_id=$1 ORDER BY portable_id;

-- name: SaveConfigurationImport :exec
INSERT INTO configuration_imports(owner_id,portable_id,kind,local_id,draft,listener_provider,import_locked)
VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT (owner_id,portable_id) DO UPDATE
SET local_id=excluded.local_id, draft=excluded.draft, listener_provider=excluded.listener_provider,
    import_locked=excluded.import_locked;

-- name: DismissConfigurationAutomation :execrows
DELETE FROM configuration_imports
WHERE owner_id=$1 AND portable_id=$2 AND kind='automation' AND import_locked;

-- name: GetConfigurationReceipt :one
SELECT digest,result FROM configuration_import_receipts WHERE owner_id=$1 AND request_key=$2;

-- name: SaveConfigurationReceipt :exec
INSERT INTO configuration_import_receipts(owner_id,request_key,digest,result) VALUES ($1,$2,$3,$4);

-- name: SaveConfigurationVoice :exec
INSERT INTO voice_settings(account_id,tenant_id,language,tts_auto_read_reply,tts_show_read_button,tts_volume)
VALUES ($1,$2,$3,$4,$5,$6)
ON CONFLICT (account_id,tenant_id) DO UPDATE SET language=excluded.language,
    tts_auto_read_reply=excluded.tts_auto_read_reply,tts_show_read_button=excluded.tts_show_read_button,
    tts_volume=excluded.tts_volume,updated_at=now();

-- name: HasLockedListener :one
SELECT EXISTS(SELECT 1 FROM configuration_imports
    WHERE owner_id=$1 AND listener_provider=$2 AND import_locked);

-- name: GetConfigurationMirror :one
SELECT * FROM configuration_mirrors WHERE owner_id=$1;

-- name: PublishConfigurationMirror :one
INSERT INTO configuration_mirrors(owner_id,generation,agent_count,automation_count)
VALUES ($1,$2,$3,$4)
ON CONFLICT (owner_id) DO UPDATE SET generation=excluded.generation, synced_at=clock_timestamp(),
    agent_count=excluded.agent_count, automation_count=excluded.automation_count
RETURNING *;

-- name: GetInstalledListenerID :one
SELECT id FROM room_reminders WHERE template_agent_actor_id=$1 AND template_routine_key=$2;
