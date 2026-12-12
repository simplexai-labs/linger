-- +goose Up
-- Singleton deployment-wide master switch for outbound Mobile Gateway Relay
-- links, kept separate from per-node mobile_relay_nodes.enabled so pausing
-- Relay from Settings > Phones drops all Relay links without mutating
-- individual official or custom node rows. IF NOT EXISTS lets databases from
-- 0.2.5-canary.1 and 0.2.5-canary.2 (which recorded this table under version
-- 00922) run this migration harmlessly.
CREATE TABLE IF NOT EXISTS mobile_relay_settings (
    singleton boolean PRIMARY KEY DEFAULT true CONSTRAINT mobile_relay_settings_singleton_check CHECK (singleton),
    enabled boolean NOT NULL DEFAULT true,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE IF EXISTS mobile_relay_settings;
