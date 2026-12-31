-- +goose Up
-- Add the privileged_exec decision kind for zero-disk, command-bound single-shot
-- privileged execution. No secret storage table is created: passwords stay in
-- memory only and are zeroed immediately after dispatch to the local daemon.
ALTER TABLE decisions DROP CONSTRAINT IF EXISTS decisions_kind_check;
ALTER TABLE decisions ADD CONSTRAINT decisions_kind_check CHECK (kind = ANY (ARRAY[
    'connector_write', 'agent_change', 'question', 'runtime_permission', 'profile_setup_apps',
    'profile_setup_web_search', 'profile_setup_sources', 'connection_auth', 'provider_key',
    'browser_connection', 'room_creation', 'computer_permission', 'search_key', 'web_site_auth',
    'browser_takeover', 'privileged_exec'
]));

-- +goose Down
DELETE FROM decisions WHERE kind = 'privileged_exec';
ALTER TABLE decisions DROP CONSTRAINT IF EXISTS decisions_kind_check;
ALTER TABLE decisions ADD CONSTRAINT decisions_kind_check CHECK (kind = ANY (ARRAY[
    'connector_write', 'agent_change', 'question', 'runtime_permission', 'profile_setup_apps',
    'profile_setup_web_search', 'profile_setup_sources', 'connection_auth', 'provider_key',
    'browser_connection', 'room_creation', 'computer_permission', 'search_key', 'web_site_auth',
    'browser_takeover'
]));
