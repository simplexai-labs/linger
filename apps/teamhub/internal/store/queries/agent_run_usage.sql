-- name: RecordAgentLocalRunOperation :exec
-- A Run keeps one entry per Runner Operation, written when the Operation
-- starts with no usage yet; Message activities resolve native records by it.
UPDATE agent_local_runs
SET usage=coalesce(usage,'{}'::jsonb)||jsonb_build_object(sqlc.arg(operation_id)::text,'[]'::jsonb),
    updated_at=clock_timestamp()
WHERE run_id=sqlc.arg(run_id)::text
  AND NOT coalesce(usage,'{}'::jsonb) ? sqlc.arg(operation_id)::text;

-- name: RecordAgentLocalRunTurn :exec
-- A Run keeps each Runtime turn its Operations started once; a Run runs a
-- handful of Operations, so the cap only bounds a misbehaving Runtime.
UPDATE agent_local_runs
SET turn_ids=array_append(turn_ids,sqlc.arg(turn_id)::text),
    updated_at=clock_timestamp()
WHERE run_id=sqlc.arg(run_id)::text
  AND NOT sqlc.arg(turn_id)::text=ANY(turn_ids)
  AND cardinality(turn_ids)<64;

-- name: RecordAgentLocalRunUsage :execrows
-- One Runner Operation's usage lands on its Run once; a repeated terminal of
-- the same Operation changes nothing.
UPDATE agent_local_runs
SET usage=coalesce(usage,'{}'::jsonb)||jsonb_build_object(sqlc.arg(operation_id)::text,sqlc.arg(usage)::jsonb),
    updated_at=clock_timestamp()
WHERE run_id=sqlc.arg(run_id)::text
  AND coalesce(usage->sqlc.arg(operation_id)::text,'[]'::jsonb)='[]'::jsonb;

-- name: AddAgentUsageTotals :exec
INSERT INTO agent_usage_totals(provider,model,input_tokens,cache_read_tokens,cache_write_tokens,output_tokens,reasoning_tokens,compaction_count)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT (provider,model) DO UPDATE SET
 input_tokens=agent_usage_totals.input_tokens+EXCLUDED.input_tokens,
 cache_read_tokens=agent_usage_totals.cache_read_tokens+EXCLUDED.cache_read_tokens,
 cache_write_tokens=agent_usage_totals.cache_write_tokens+EXCLUDED.cache_write_tokens,
 output_tokens=agent_usage_totals.output_tokens+EXCLUDED.output_tokens,
 reasoning_tokens=agent_usage_totals.reasoning_tokens+EXCLUDED.reasoning_tokens,
 compaction_count=agent_usage_totals.compaction_count+EXCLUDED.compaction_count;

-- name: AggregateTenantModelUsage :many
-- Aggregates historical token usage strictly scoped to one tenant from
-- agent_local_runs (never from global agent_usage_totals), optionally filtered
-- by computer_id and a lower timestamp bound.
SELECT
    (entry->>'provider')::text AS provider,
    (entry->>'model')::text AS model,
    COALESCE(SUM(GREATEST(COALESCE((entry->>'input')::bigint, 0), 0)), 0)::bigint AS input_tokens,
    COALESCE(SUM(GREATEST(COALESCE((entry->>'cache_read')::bigint, 0), 0)), 0)::bigint AS cache_read_tokens,
    COALESCE(SUM(GREATEST(COALESCE((entry->>'cache_write')::bigint, 0), 0)), 0)::bigint AS cache_write_tokens,
    COALESCE(SUM(GREATEST(COALESCE((entry->>'output')::bigint, 0), 0)), 0)::bigint AS output_tokens,
    COALESCE(SUM(GREATEST(COALESCE((entry->>'reasoning')::bigint, 0), 0)), 0)::bigint AS reasoning_tokens,
    COUNT(DISTINCT run.run_id)::bigint AS run_count,
    MAX(COALESCE(run.finished_at, run.updated_at, run.created_at))::timestamptz AS last_used_at
FROM agent_local_runs run
JOIN agent_execution_contexts ctx
  ON ctx.context_key = run.context_key
LEFT JOIN agent_registrations reg
  ON reg.tenant_id = ctx.tenant_id
 AND reg.actor_id = ctx.agent_actor_id
CROSS JOIN LATERAL jsonb_each(run.usage) AS op(op_id, entries)
CROSS JOIN LATERAL jsonb_array_elements(
    CASE WHEN jsonb_typeof(op.entries) = 'array' THEN op.entries ELSE '[]'::jsonb END
) AS item(entry)
WHERE ctx.tenant_id = sqlc.arg(tenant_id)::text
  AND run.usage IS NOT NULL
  AND (sqlc.narg(computer_id)::text IS NULL OR reg.computer_id = sqlc.narg(computer_id)::text)
  AND (sqlc.narg(since)::timestamptz IS NULL OR run.updated_at >= sqlc.narg(since)::timestamptz)
  AND (
      sqlc.narg(since)::timestamptz IS NULL
      OR COALESCE(run.finished_at, run.updated_at, run.created_at) >= sqlc.narg(since)::timestamptz
  )
  AND COALESCE(entry->>'provider', '') <> ''
  AND COALESCE(entry->>'model', '') <> ''
GROUP BY (entry->>'provider')::text, (entry->>'model')::text
ORDER BY last_used_at DESC, provider ASC, model ASC
LIMIT 500;
