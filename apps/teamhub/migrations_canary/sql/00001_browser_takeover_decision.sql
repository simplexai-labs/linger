-- +goose Up
-- Canary-only experimental migration (tracked in goose_db_version_canary).
-- Uses idempotent DDL so later promotion into apps/teamhub/migrations/ on main
-- upgrades existing Canary databases without a reset.
ALTER TABLE decisions DROP CONSTRAINT IF EXISTS decisions_kind_check;
ALTER TABLE decisions ADD CONSTRAINT decisions_kind_check CHECK (kind = ANY (ARRAY[
    'connector_write', 'agent_change', 'question', 'runtime_permission', 'profile_setup_apps',
    'profile_setup_web_search', 'profile_setup_sources', 'connection_auth', 'provider_key',
    'browser_connection', 'room_creation', 'computer_permission', 'search_key', 'web_site_auth',
    'browser_takeover'
]));

-- +goose Down
DELETE FROM decisions WHERE kind = 'browser_takeover';
ALTER TABLE decisions DROP CONSTRAINT IF EXISTS decisions_kind_check;
ALTER TABLE decisions ADD CONSTRAINT decisions_kind_check CHECK (kind = ANY (ARRAY[
    'connector_write', 'agent_change', 'question', 'runtime_permission', 'profile_setup_apps',
    'profile_setup_web_search', 'profile_setup_sources', 'connection_auth', 'provider_key',
    'browser_connection', 'room_creation', 'computer_permission', 'search_key', 'web_site_auth'
]));
