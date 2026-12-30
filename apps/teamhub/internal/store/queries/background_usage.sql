-- name: ListBackgroundModelPolicies :many
SELECT * FROM background_model_policies WHERE tenant_id=$1 AND owner_actor_id=$2;

-- name: ListBackgroundBindings :many
SELECT r.actor_id, a.display_name, r.runtime_model, r.agent_type
FROM agent_registrations r JOIN actors a ON a.id=r.actor_id
WHERE r.tenant_id=$1 AND r.created_by_actor_id=$2 AND r.status='active'
ORDER BY a.display_name,r.actor_id;

-- name: ListBackgroundOverrideTargets :many
-- Agent memory uses every owned Agent's Computer. The other tasks use Another Me.
SELECT DISTINCT coalesce(computer_id,'')::text AS computer_id
FROM agent_registrations
WHERE tenant_id=$1 AND created_by_actor_id=$2 AND status='active'
  AND (agent_type='anotherme' OR sqlc.arg(task_kind)::text='agent_memory');

-- name: BackgroundTaskPaused :one
SELECT EXISTS (SELECT 1 FROM background_model_policies
WHERE tenant_id=$1 AND owner_actor_id=$2 AND task_kind=$3 AND paused);

-- name: SetBackgroundModel :one
INSERT INTO background_model_policies(tenant_id,owner_actor_id,task_kind,paused,override_model,revision)
SELECT sqlc.arg(tenant_id)::text,sqlc.arg(owner_actor_id)::text,sqlc.arg(task_kind)::text,
       sqlc.arg(paused)::boolean,sqlc.arg(override_model)::text,1
WHERE sqlc.arg(expected_revision)::bigint=0 OR EXISTS (
  SELECT 1 FROM background_model_policies
  WHERE tenant_id=sqlc.arg(tenant_id) AND owner_actor_id=sqlc.arg(owner_actor_id)
    AND task_kind=sqlc.arg(task_kind) AND revision=sqlc.arg(expected_revision))
ON CONFLICT (tenant_id,owner_actor_id,task_kind) DO UPDATE
SET paused=excluded.paused,override_model=excluded.override_model,
    revision=background_model_policies.revision+1,updated_at=now()
WHERE background_model_policies.revision=sqlc.arg(expected_revision)
RETURNING *;

-- name: InsertModelUsageEvent :execrows
INSERT INTO model_usage_events (tenant_id,owner_actor_id,attempt_key,entry_index,
  execution_class,task_kind,task_subkind,agent_actor_id,provider,model,outcome,measurement,tokens,missing_reason)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
ON CONFLICT (tenant_id,owner_actor_id,attempt_key,entry_index) DO NOTHING;

-- name: QueryModelUsage :one
WITH filtered AS (
 SELECT e.id, e.attempt_key, e.occurred_at,
        to_char(timezone(sqlc.arg(zone)::text,e.occurred_at),'YYYY-MM-DD') AS day,
        e.execution_class,e.task_kind,e.task_subkind,e.agent_actor_id,e.provider,e.model,e.outcome,
        e.measurement,e.tokens,nullif(e.missing_reason,'') AS missing_reason
 FROM model_usage_events e
 WHERE e.tenant_id=sqlc.arg(tenant_id) AND e.owner_actor_id=sqlc.arg(owner_actor_id)
   AND e.occurred_at>=sqlc.arg(start_time)::timestamptz AND e.occurred_at<sqlc.arg(end_time)::timestamptz
   AND (sqlc.arg(class_filter)::text='' OR e.execution_class=sqlc.arg(class_filter))
   AND (sqlc.arg(task_filter)::text='' OR e.task_kind=sqlc.arg(task_filter))
   AND (sqlc.arg(agent_filter)::text='' OR e.agent_actor_id=sqlc.arg(agent_filter))
   AND (sqlc.arg(model_filter)::text='' OR e.model=sqlc.arg(model_filter))
), page AS (
 SELECT f.* FROM filtered f WHERE sqlc.arg(before_id)::bigint=0 OR f.id<sqlc.arg(before_id)
 ORDER BY f.id DESC LIMIT sqlc.arg(page_size)::int
), buckets AS (
 SELECT f.day,f.execution_class,f.task_kind,f.agent_actor_id,f.provider,f.model,
        count(DISTINCT f.attempt_key) AS attempts,
        sum(f.tokens) FILTER (WHERE f.measurement='measured') AS measured_tokens,
        sum(f.tokens) FILTER (WHERE f.measurement='estimated') AS estimated_tokens,
        count(*) FILTER (WHERE f.measurement='unknown') AS unknown_count
 FROM filtered f GROUP BY f.day,f.execution_class,f.task_kind,f.agent_actor_id,f.provider,f.model
)
SELECT jsonb_build_object(
 'summary',jsonb_build_object('attempts',count(DISTINCT f.attempt_key),
   'measured_tokens',sum(f.tokens) FILTER (WHERE f.measurement='measured'),
   'estimated_tokens',sum(f.tokens) FILTER (WHERE f.measurement='estimated'),
   'unknown_count',count(*) FILTER (WHERE f.measurement='unknown')),
 'buckets',coalesce((SELECT jsonb_agg(b ORDER BY b.day DESC,b.task_kind,b.agent_actor_id,b.model) FROM buckets b),'[]'),
 'events',coalesce((SELECT jsonb_agg((to_jsonb(p)-'attempt_key') || jsonb_build_object('id',p.id::text) ORDER BY p.id DESC) FROM page p),'[]')
)::jsonb AS report FROM filtered f;
