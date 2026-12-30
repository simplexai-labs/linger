-- +goose Up
-- Canary-only experimental migration (tracked in goose_db_version_canary).
-- Uses idempotent DDL so later promotion into apps/teamhub/migrations/ on main
-- upgrades existing Canary databases without a reset.
-- Drafts are outside room_reminders. No schedule, listener, run-now command
-- or retention job can address them before the owner chooses a local Room.
CREATE TABLE IF NOT EXISTS configuration_imports (
    owner_id text NOT NULL REFERENCES actors(id) ON DELETE CASCADE,
    portable_id text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('agent','automation')),
    local_id text NOT NULL,
    draft jsonb,
    listener_provider text,
    import_locked boolean NOT NULL,
    PRIMARY KEY (owner_id, portable_id),
    UNIQUE (owner_id, local_id),
    CHECK (import_locked = (draft IS NOT NULL)),
    CHECK (listener_provider IS NULL OR (kind = 'automation' AND import_locked))
);

CREATE TABLE IF NOT EXISTS configuration_import_receipts (
    owner_id text NOT NULL REFERENCES actors(id) ON DELETE CASCADE,
    request_key text NOT NULL,
    digest text NOT NULL,
    result jsonb NOT NULL,
    PRIMARY KEY (owner_id, request_key)
);

-- Publishing one pointer makes the verified tree visible in a single commit,
-- including on platforms that cannot rename over a populated directory.
CREATE TABLE IF NOT EXISTS configuration_mirrors (
    owner_id text PRIMARY KEY REFERENCES actors(id) ON DELETE CASCADE,
    generation text NOT NULL CHECK (generation ~ '^snapshot_[a-f0-9]{32}$'),
    synced_at timestamptz NOT NULL DEFAULT now(),
    agent_count integer NOT NULL,
    automation_count integer NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS configuration_mirrors;
DROP TABLE IF EXISTS configuration_import_receipts, configuration_imports;
