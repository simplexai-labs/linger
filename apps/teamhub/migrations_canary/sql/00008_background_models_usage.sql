-- +goose Up
-- Canary-only experimental migration (tracked in goose_db_version_canary).
-- Uses idempotent DDL so later promotion into apps/teamhub/migrations/ on main
-- upgrades existing Canary databases without a reset.
CREATE TABLE IF NOT EXISTS background_model_policies (
    tenant_id text NOT NULL,
    owner_actor_id text NOT NULL REFERENCES actors(id) ON DELETE CASCADE,
    task_kind text NOT NULL,
    override_model text NOT NULL DEFAULT '',
    paused boolean NOT NULL DEFAULT false,
    revision bigint NOT NULL CHECK (revision > 0),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, owner_actor_id, task_kind),
    CHECK (task_kind <> 'context_compaction' OR override_model = '')
);

-- The first model row claims the whole receipt in the same transaction as
-- every sibling model and the legacy totals. A replay cannot append siblings.
CREATE TABLE IF NOT EXISTS model_usage_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id text NOT NULL,
    owner_actor_id text NOT NULL REFERENCES actors(id) ON DELETE CASCADE,
    attempt_key text NOT NULL,
    entry_index integer NOT NULL,
    occurred_at timestamptz NOT NULL DEFAULT now(),
    execution_class text NOT NULL CHECK (execution_class IN ('foreground','background','unclassified')),
    task_kind text NOT NULL,
    task_subkind text NOT NULL,
    agent_actor_id text NOT NULL,
    provider text NOT NULL,
    model text NOT NULL,
    outcome text NOT NULL,
    measurement text NOT NULL CHECK (measurement IN ('measured','estimated','unknown')),
    tokens bigint CHECK (tokens >= 0),
    missing_reason text NOT NULL DEFAULT '',
    CHECK ((measurement = 'unknown') = (tokens IS NULL)),
    CHECK ((measurement = 'unknown') = (missing_reason <> '')),
    UNIQUE (tenant_id, owner_actor_id, attempt_key, entry_index)
);
CREATE INDEX IF NOT EXISTS model_usage_owner_time ON model_usage_events (tenant_id, owner_actor_id, occurred_at DESC, id DESC);

-- +goose Down
DROP TABLE IF EXISTS model_usage_events;
DROP TABLE IF EXISTS background_model_policies;
