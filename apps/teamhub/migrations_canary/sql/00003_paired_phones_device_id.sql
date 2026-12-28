-- +goose Up
-- Canary-only experimental migration (tracked in goose_db_version_canary).
-- Uses idempotent DDL so later promotion into apps/teamhub/migrations/ on main
-- upgrades existing Canary databases without a reset.
ALTER TABLE paired_phones
    ADD COLUMN IF NOT EXISTS device_id text;

ALTER TABLE paired_phones DROP CONSTRAINT IF EXISTS paired_phones_device_id_check;
ALTER TABLE paired_phones ADD CONSTRAINT paired_phones_device_id_check
    CHECK (device_id IS NULL OR (char_length(device_id) BETWEEN 1 AND 64 AND device_id ~ '^[!-~]+$'));

CREATE UNIQUE INDEX IF NOT EXISTS paired_phones_active_account_device_idx
    ON paired_phones (account_id, device_id)
    WHERE approved_at IS NOT NULL AND removed_at IS NULL AND device_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS paired_phones_active_account_device_idx;
ALTER TABLE paired_phones DROP CONSTRAINT IF EXISTS paired_phones_device_id_check;
ALTER TABLE paired_phones DROP COLUMN IF EXISTS device_id;
