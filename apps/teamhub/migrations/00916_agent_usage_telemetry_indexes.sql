-- +goose Up
-- Support tenant-scoped historical model usage aggregation over agent_local_runs
-- without scanning global agent_usage_totals or unrelated tenants.
CREATE INDEX IF NOT EXISTS agent_execution_contexts_tenant_agent_idx
    ON public.agent_execution_contexts USING btree (tenant_id, agent_actor_id, context_key);

CREATE INDEX IF NOT EXISTS agent_local_runs_context_usage_updated_idx
    ON public.agent_local_runs USING btree (context_key, updated_at DESC)
    WHERE (usage IS NOT NULL);

-- +goose Down
DROP INDEX IF EXISTS public.agent_local_runs_context_usage_updated_idx;
DROP INDEX IF EXISTS public.agent_execution_contexts_tenant_agent_idx;
