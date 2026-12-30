-- +goose Up
-- Add the secret_input decision kind and the ephemeral_secrets table for
-- burn-on-read encrypted secret handoff.
ALTER TABLE decisions DROP CONSTRAINT decisions_kind_check;
ALTER TABLE decisions ADD CONSTRAINT decisions_kind_check CHECK (kind = ANY (ARRAY[
    'connector_write', 'agent_change', 'question', 'runtime_permission', 'profile_setup_apps',
    'profile_setup_web_search', 'profile_setup_sources', 'connection_auth', 'provider_key',
    'browser_connection', 'room_creation', 'computer_permission', 'search_key', 'web_site_auth',
    'browser_takeover', 'secret_input'
]));

CREATE TABLE ephemeral_secrets (
    id text PRIMARY KEY,
    decision_id text NOT NULL UNIQUE REFERENCES decisions(id) ON DELETE CASCADE,
    tenant_id text NOT NULL,
    room_id text NOT NULL,
    agent_actor_id text NOT NULL,
    alter_ego_task_id text,
    ciphertext bytea,
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK (
        (consumed_at IS NULL AND ciphertext IS NOT NULL)
        OR (consumed_at IS NOT NULL AND ciphertext IS NULL)
    )
);

CREATE INDEX ephemeral_secrets_expires_at_idx
    ON ephemeral_secrets (expires_at);

-- +goose Down
DROP TABLE ephemeral_secrets;

DELETE FROM decisions WHERE kind = 'secret_input';
ALTER TABLE decisions DROP CONSTRAINT decisions_kind_check;
ALTER TABLE decisions ADD CONSTRAINT decisions_kind_check CHECK (kind = ANY (ARRAY[
    'connector_write', 'agent_change', 'question', 'runtime_permission', 'profile_setup_apps',
    'profile_setup_web_search', 'profile_setup_sources', 'connection_auth', 'provider_key',
    'browser_connection', 'room_creation', 'computer_permission', 'search_key', 'web_site_auth',
    'browser_takeover'
]));
