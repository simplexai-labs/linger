-- +goose Up
-- Canary-only experimental migration (tracked in goose_db_version_canary).
-- Uses idempotent DDL so later promotion into apps/teamhub/migrations/ on main
-- upgrades existing Canary databases without a reset.
-- The original Run stays terminal. A decision consumes exactly one checkpoint.
CREATE TABLE IF NOT EXISTS agent_run_recoveries (
    run_id text PRIMARY KEY REFERENCES agent_local_runs(run_id) ON DELETE CASCADE,
    session_revision bigint NOT NULL,
    input_sequence bigint NOT NULL,
    revision bigint NOT NULL DEFAULT 1,
    state text NOT NULL DEFAULT 'paused' CHECK (state IN ('paused', 'resumed', 'stopped')),
    continuation_run_id text NOT NULL DEFAULT '',
    CHECK ((state='resumed') = (continuation_run_id<>''))
);
CREATE UNIQUE INDEX IF NOT EXISTS agent_run_recoveries_continuation ON agent_run_recoveries(continuation_run_id)
    WHERE continuation_run_id<>'';

-- +goose Down
DROP INDEX IF EXISTS agent_run_recoveries_continuation;
DROP TABLE IF EXISTS agent_run_recoveries;
