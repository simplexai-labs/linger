-- +goose Up
-- Idempotent DDL so existing Canary databases that applied canary migration
-- 00001_browser_takeover_decision.sql upgrade cleanly without a reset.
ALTER TABLE decisions DROP CONSTRAINT IF EXISTS decisions_kind_check;
ALTER TABLE decisions ADD CONSTRAINT decisions_kind_check CHECK (kind = ANY (ARRAY[
    'connector_write', 'agent_change', 'question', 'runtime_permission', 'profile_setup_apps',
    'profile_setup_web_search', 'profile_setup_sources', 'connection_auth', 'provider_key',
    'browser_connection', 'room_creation', 'computer_permission', 'search_key', 'web_site_auth',
    'browser_takeover'
]));
CREATE INDEX IF NOT EXISTS idx_decisions_browser_takeover_id
    ON decisions ((view->>'takeover_id'))
    WHERE kind = 'browser_takeover';

-- +goose Down
DROP INDEX IF EXISTS idx_decisions_browser_takeover_id;
DELETE FROM decisions WHERE kind = 'browser_takeover';
ALTER TABLE decisions DROP CONSTRAINT IF EXISTS decisions_kind_check;
ALTER TABLE decisions ADD CONSTRAINT decisions_kind_check CHECK (kind = ANY (ARRAY[
    'connector_write', 'agent_change', 'question', 'runtime_permission', 'profile_setup_apps',
    'profile_setup_web_search', 'profile_setup_sources', 'connection_auth', 'provider_key',
    'browser_connection', 'room_creation', 'computer_permission', 'search_key', 'web_site_auth'
]));
