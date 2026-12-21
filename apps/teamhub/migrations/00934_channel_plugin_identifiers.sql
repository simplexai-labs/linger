-- +goose Up
ALTER TABLE rooms DROP CONSTRAINT rooms_channel_kind_check,
  ADD CONSTRAINT rooms_channel_kind_check CHECK (
    channel_kind IS NULL OR channel_kind ~ '^[a-z0-9][a-z0-9_-]{0,31}$' OR channel_kind ~ '^plugin\.[a-z0-9][a-z0-9_-]{0,31}\.[a-z0-9][a-z0-9_-]{0,31}$'
  );
ALTER TABLE im_channel_bindings DROP CONSTRAINT im_channel_bindings_provider_check,
  ADD CONSTRAINT im_channel_bindings_provider_check CHECK (
    (provider <> 'imessage' AND provider ~ '^[a-z0-9][a-z0-9_-]{0,31}$') OR provider ~ '^plugin\.[a-z0-9][a-z0-9_-]{0,31}\.[a-z0-9][a-z0-9_-]{0,31}$'
  );

-- +goose Down
ALTER TABLE rooms DROP CONSTRAINT rooms_channel_kind_check,
  ADD CONSTRAINT rooms_channel_kind_check CHECK (
    channel_kind IS NULL OR channel_kind IN ('imessage','wechat') OR channel_kind ~ '^plugin\.[a-z0-9][a-z0-9_-]{0,31}\.[a-z0-9][a-z0-9_-]{0,31}$'
  );
ALTER TABLE im_channel_bindings DROP CONSTRAINT im_channel_bindings_provider_check,
  ADD CONSTRAINT im_channel_bindings_provider_check CHECK (
    provider = 'wechat' OR provider ~ '^plugin\.[a-z0-9][a-z0-9_-]{0,31}\.[a-z0-9][a-z0-9_-]{0,31}$'
  );

