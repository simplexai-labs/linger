-- +goose Up
-- A single pairing attempt owns the same slot as its eventual binding, even
-- when two different Computers finish in reverse order.
CREATE TABLE im_channel_pairings (
    tenant_id text NOT NULL,
    human_actor_id text NOT NULL REFERENCES actors(id) ON DELETE CASCADE,
    provider text NOT NULL,
    binding_id text NOT NULL,
    PRIMARY KEY (tenant_id, human_actor_id, provider)
);

-- Keep only the old routing data and sealed local session handle until the
-- Computer acknowledges deletion. Pausing a binding preserves its session.
CREATE TABLE im_channel_session_cleanup (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    human_actor_id text NOT NULL,
    account_id text NOT NULL,
    provider text NOT NULL,
    sealed_credentials bytea NOT NULL,
    config_json jsonb NOT NULL
);

-- +goose StatementBegin
CREATE FUNCTION retire_im_channel_session() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.provider LIKE 'plugin.%' AND (TG_OP = 'DELETE' OR OLD.sealed_credentials <> NEW.sealed_credentials) THEN
        INSERT INTO im_channel_session_cleanup
        VALUES (OLD.id, OLD.tenant_id, OLD.human_actor_id, OLD.account_id, OLD.provider,
                OLD.sealed_credentials, jsonb_build_object('computer_id', OLD.config_json->'computer_id',
                                                        'fingerprint', OLD.config_json->'fingerprint'));
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER retire_im_channel_session AFTER DELETE OR UPDATE OF sealed_credentials
ON im_channel_bindings FOR EACH ROW EXECUTE FUNCTION retire_im_channel_session();

-- +goose Down
-- Refuse to discard unacknowledged cleanup on rollback.
ALTER TABLE im_channel_session_cleanup ADD CHECK (false);
DROP TRIGGER retire_im_channel_session ON im_channel_bindings;
DROP FUNCTION retire_im_channel_session();
DROP TABLE im_channel_session_cleanup, im_channel_pairings;
