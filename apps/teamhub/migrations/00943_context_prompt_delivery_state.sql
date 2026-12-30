-- +goose Up
-- Lightweight SHA-256 watermarks of append-only prompt deliveries
-- (<user-memory> and <context-resources>) and the latest claimed Local Run ID
-- per Agent Execution Context so idle suspension and Agent Service restarts
-- preserve prefix stability while proving watermark coverage across crashes
-- and transient TeamHub outages.
ALTER TABLE public.agent_execution_contexts
    ADD COLUMN prompt_delivery_state jsonb
        CONSTRAINT agent_execution_contexts_prompt_delivery_state_check CHECK (
            prompt_delivery_state IS NULL OR jsonb_typeof(prompt_delivery_state) = 'object'::text
        ),
    ADD COLUMN last_claimed_run_id text;

-- +goose Down
ALTER TABLE public.agent_execution_contexts
    DROP CONSTRAINT IF EXISTS agent_execution_contexts_prompt_delivery_state_check,
    DROP COLUMN IF EXISTS prompt_delivery_state,
    DROP COLUMN IF EXISTS last_claimed_run_id;
