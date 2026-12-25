-- +goose Up
-- Canary-only experimental migration (tracked in goose_db_version_canary).
-- Uses idempotent DDL so later promotion into apps/teamhub/migrations/ on main
-- upgrades existing Canary databases without a reset.
ALTER TABLE paired_phones
    ADD COLUMN IF NOT EXISTS push_group_mode text NOT NULL DEFAULT 'mentions',
    ADD COLUMN IF NOT EXISTS push_public_key bytea,
    ADD COLUMN IF NOT EXISTS push_language text NOT NULL DEFAULT 'en';

ALTER TABLE paired_phones DROP CONSTRAINT IF EXISTS paired_phones_push_group_mode_check;
ALTER TABLE paired_phones ADD CONSTRAINT paired_phones_push_group_mode_check
    CHECK (push_group_mode IN ('all', 'mentions', 'none'));

ALTER TABLE paired_phones DROP CONSTRAINT IF EXISTS paired_phones_push_public_key_check;
ALTER TABLE paired_phones ADD CONSTRAINT paired_phones_push_public_key_check
    CHECK (push_public_key IS NULL OR octet_length(push_public_key) = 32);

ALTER TABLE paired_phones DROP CONSTRAINT IF EXISTS paired_phones_push_language_check;
ALTER TABLE paired_phones ADD CONSTRAINT paired_phones_push_language_check
    CHECK (char_length(push_language) BETWEEN 1 AND 16);

ALTER TABLE room_member_states
    ADD COLUMN IF NOT EXISTS push_mode text;

ALTER TABLE room_member_states DROP CONSTRAINT IF EXISTS room_member_states_push_mode_check;
ALTER TABLE room_member_states ADD CONSTRAINT room_member_states_push_mode_check
    CHECK (push_mode IS NULL OR push_mode IN ('all', 'mentions', 'mute'));

-- +goose Down
ALTER TABLE room_member_states DROP CONSTRAINT IF EXISTS room_member_states_push_mode_check;
ALTER TABLE room_member_states DROP COLUMN IF EXISTS push_mode;
ALTER TABLE paired_phones DROP CONSTRAINT IF EXISTS paired_phones_push_language_check;
ALTER TABLE paired_phones DROP CONSTRAINT IF EXISTS paired_phones_push_public_key_check;
ALTER TABLE paired_phones DROP CONSTRAINT IF EXISTS paired_phones_push_group_mode_check;
ALTER TABLE paired_phones
    DROP COLUMN IF EXISTS push_language,
    DROP COLUMN IF EXISTS push_public_key,
    DROP COLUMN IF EXISTS push_group_mode;
