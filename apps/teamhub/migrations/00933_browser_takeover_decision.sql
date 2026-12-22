-- +goose Up
-- Allow persistent browser_takeover decision cards so browser/computer
-- handoffs appear in the Room timeline and collapse into single-line receipts.
ALTER TABLE decisions DROP CONSTRAINT decisions_kind_check;
ALTER TABLE decisions ADD CONSTRAINT decisions_kind_check CHECK (kind = ANY (ARRAY[
    'connector_write', 'agent_change', 'question', 'runtime_permission', 'profile_setup_apps',
    'profile_setup_web_search', 'profile_setup_sources', 'connection_auth', 'provider_key',
    'browser_connection', 'room_creation', 'computer_permission', 'search_key', 'web_site_auth',
    'browser_takeover'
]));

-- +goose Down
DELETE FROM decisions WHERE kind = 'browser_takeover';
ALTER TABLE decisions DROP CONSTRAINT decisions_kind_check;
ALTER TABLE decisions ADD CONSTRAINT decisions_kind_check CHECK (kind = ANY (ARRAY[
    'connector_write', 'agent_change', 'question', 'runtime_permission', 'profile_setup_apps',
    'profile_setup_web_search', 'profile_setup_sources', 'connection_auth', 'provider_key',
    'browser_connection', 'room_creation', 'computer_permission', 'search_key', 'web_site_auth'
]));
