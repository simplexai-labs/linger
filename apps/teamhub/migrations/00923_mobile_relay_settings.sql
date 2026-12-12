-- +goose Up
-- Singleton deployment-wide master switch for outbound Mobile Gateway Relay
-- links, kept separate from per-node mobile_relay_nodes.enabled so pausing
-- Relay from Settings > Phones drops all Relay links without mutating
-- individual official or custom node rows. Canary 0.2.5-canary.1 and .2
-- shipped this table as version 00922, so those databases already have it.
CREATE TABLE IF NOT EXISTS mobile_relay_settings (
    singleton boolean PRIMARY KEY DEFAULT true CONSTRAINT mobile_relay_settings_singleton_check CHECK (singleton),
    enabled boolean NOT NULL DEFAULT true,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE mobile_relay_settings;
