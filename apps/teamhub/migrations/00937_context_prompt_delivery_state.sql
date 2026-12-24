-- +goose Up
-- Lightweight SHA-256 watermarks of append-only prompt deliveries
-- (<user-memory> and <context-resources>) per Agent Execution Context so
-- idle suspension and Agent Service restarts preserve prefix stability and
-- avoid re-delivering unchanged context.
ALTER TABLE public.agent_execution_contexts
    ADD COLUMN prompt_delivery_state jsonb
    CONSTRAINT agent_execution_contexts_prompt_delivery_state_check CHECK (
        prompt_delivery_state IS NULL OR jsonb_typeof(prompt_delivery_state) = 'object'::text
    );

-- +goose Down
ALTER TABLE public.agent_execution_contexts
    DROP CONSTRAINT IF EXISTS agent_execution_contexts_prompt_delivery_state_check,
    DROP COLUMN IF EXISTS prompt_delivery_state;
