-- +goose Up
-- Expose live ModelQueue and Context queue_ahead for every non-background
-- active Run, including alter_ego/document Runs (visibility_kind IS NULL) and
-- yielded foreground Runs re-entering ModelQueue.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.agent_local_run_queue_ahead(p_run_id text) RETURNS integer
    LANGUAGE sql STABLE
    AS $$
WITH target AS (
    SELECT run.run_id, run.context_key, run.status, run.visibility_kind, run.queue_ahead, run.created_at,
           agent_local_run_serves_chat(run.run_id) AS serves_chat
    FROM agent_local_runs run
    WHERE run.run_id = p_run_id
)
SELECT CASE
    WHEN target.status NOT IN ('queued', 'running')
      OR agent_local_run_effective_visibility_kind(target.run_id, target.visibility_kind) IN (
          'background_callback',
          'background_check',
          'background_proactive',
          'background_routine'
      )
    THEN NULL::integer
    WHEN target.status = 'running' THEN target.queue_ahead
    ELSE coalesce(target.queue_ahead, 0) + (
        SELECT count(*)::integer
        FROM agent_local_runs other
        WHERE other.context_key = target.context_key
          AND other.run_id <> target.run_id
          AND (
              other.status = 'running'
              OR (
                  other.status = 'queued'
                  AND (
                      (agent_local_run_serves_chat(other.run_id) AND NOT target.serves_chat)
                      OR (
                          agent_local_run_serves_chat(other.run_id) = target.serves_chat
                          AND (other.created_at, other.run_id) < (target.created_at, target.run_id)
                      )
                  )
              )
          )
    )
END
FROM target;
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.agent_local_run_queue_ahead(p_run_id text) RETURNS integer
    LANGUAGE sql STABLE
    AS $$
WITH target AS (
    SELECT run.run_id, run.context_key, run.status, run.visibility_kind, run.queue_ahead, run.created_at,
           agent_local_run_serves_chat(run.run_id) AS serves_chat
    FROM agent_local_runs run
    WHERE run.run_id = p_run_id
)
SELECT CASE
    WHEN agent_local_run_effective_visibility_kind(target.run_id, target.visibility_kind) IS DISTINCT FROM 'starting'
      OR target.status NOT IN ('queued', 'running')
    THEN NULL::integer
    WHEN target.status = 'running' THEN target.queue_ahead
    ELSE coalesce(target.queue_ahead, 0) + (
        SELECT count(*)::integer
        FROM agent_local_runs other
        WHERE other.context_key = target.context_key
          AND other.run_id <> target.run_id
          AND (
              other.status = 'running'
              OR (
                  other.status = 'queued'
                  AND (
                      (agent_local_run_serves_chat(other.run_id) AND NOT target.serves_chat)
                      OR (
                          agent_local_run_serves_chat(other.run_id) = target.serves_chat
                          AND (other.created_at, other.run_id) < (target.created_at, target.run_id)
                      )
                  )
              )
          )
    )
END
FROM target;
$$;
-- +goose StatementEnd
