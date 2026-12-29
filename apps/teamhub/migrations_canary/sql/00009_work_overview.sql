-- +goose Up
-- Canary-only experimental migration (tracked in goose_db_version_canary).
-- Uses idempotent DDL so later promotion into apps/teamhub/migrations/ on main
-- upgrades existing Canary databases without a reset.
ALTER TABLE work_items
    ADD COLUMN IF NOT EXISTS parent_work_item_id text,
    ADD COLUMN IF NOT EXISTS last_progress_at timestamptz,
    ADD COLUMN IF NOT EXISTS progress_revision bigint NOT NULL DEFAULT 1;

ALTER TABLE work_items DROP CONSTRAINT IF EXISTS work_items_parent_work_item_id_tenant_id_fkey;
ALTER TABLE work_items ADD CONSTRAINT work_items_parent_work_item_id_tenant_id_fkey
    FOREIGN KEY (parent_work_item_id, tenant_id) REFERENCES work_items(id, tenant_id);

ALTER TABLE work_items DROP CONSTRAINT IF EXISTS work_items_parent_work_item_id_check;
ALTER TABLE work_items ADD CONSTRAINT work_items_parent_work_item_id_check
    CHECK (parent_work_item_id IS DISTINCT FROM id);

-- Historical metadata touches and comments are not evidence of progress.
UPDATE work_items w SET last_progress_at = coalesce((
    SELECT max(a.occurred_at) FROM work_item_activities a
    WHERE a.work_item_id=w.id AND a.from_state IS DISTINCT FROM a.to_state
), w.created_at)
WHERE w.last_progress_at IS NULL;

ALTER TABLE work_items
    ALTER COLUMN last_progress_at SET DEFAULT now(),
    ALTER COLUMN last_progress_at SET NOT NULL;

CREATE INDEX IF NOT EXISTS work_items_parent_idx ON work_items(parent_work_item_id) WHERE parent_work_item_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS work_items_unfinished_idx ON work_items(last_progress_at, id)
    WHERE archived_at IS NULL AND state <> 'resolved';

CREATE TABLE IF NOT EXISTS work_item_session_links (
    work_item_id text NOT NULL, tenant_id text NOT NULL, room_id text NOT NULL,
    PRIMARY KEY (work_item_id, room_id),
    FOREIGN KEY (work_item_id, tenant_id) REFERENCES work_items(id, tenant_id) ON DELETE CASCADE,
    FOREIGN KEY (room_id, tenant_id) REFERENCES rooms(id, tenant_id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS work_item_stale_reminders (
    work_item_id text NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
    progress_revision bigint NOT NULL,
    recipient_actor_id text NOT NULL REFERENCES actors(id) ON DELETE CASCADE,
    reminded_at timestamptz NOT NULL,
    PRIMARY KEY (work_item_id, progress_revision, recipient_actor_id)
);

-- State transitions also come from Task and card writers outside the Human API.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION advance_work_item_progress() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.state IS DISTINCT FROM NEW.state OR NEW.progress_revision > OLD.progress_revision THEN
        NEW.progress_revision := OLD.progress_revision + 1;
        NEW.last_progress_at := clock_timestamp();
        DELETE FROM work_item_stale_reminders WHERE work_item_id=NEW.id;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER IF EXISTS work_item_progress ON work_items;
CREATE TRIGGER work_item_progress BEFORE UPDATE OF state, progress_revision ON work_items
FOR EACH ROW EXECUTE FUNCTION advance_work_item_progress();

CREATE TABLE IF NOT EXISTS routine_outcomes (
    routine_id text NOT NULL REFERENCES room_reminders(id) ON DELETE CASCADE,
    binding_id text NOT NULL,
    tier text NOT NULL CHECK (tier IN ('P0','P1','P2')),
    outcome text NOT NULL CHECK (outcome IN ('succeeded','skipped','failed')),
    reason_code text NOT NULL,
    last_success_at timestamptz,
    PRIMARY KEY (routine_id, binding_id, tier)
);

-- +goose Down
DROP TABLE IF EXISTS routine_outcomes;
DROP TRIGGER IF EXISTS work_item_progress ON work_items;
DROP FUNCTION IF EXISTS advance_work_item_progress();
DROP TABLE IF EXISTS work_item_stale_reminders, work_item_session_links;
DROP INDEX IF EXISTS work_items_unfinished_idx;
DROP INDEX IF EXISTS work_items_parent_idx;
ALTER TABLE work_items DROP CONSTRAINT IF EXISTS work_items_parent_work_item_id_check;
ALTER TABLE work_items DROP CONSTRAINT IF EXISTS work_items_parent_work_item_id_tenant_id_fkey;
ALTER TABLE work_items
    DROP COLUMN IF EXISTS parent_work_item_id,
    DROP COLUMN IF EXISTS last_progress_at,
    DROP COLUMN IF EXISTS progress_revision;
