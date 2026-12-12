-- +goose Up
-- The custom cloud ASR endpoint joins the per-account speech provider
-- selection: dictation may target the deployment's VOICE_ASR_CLOUD_*
-- endpoint instead of Soniox or local speech. The column check is unnamed,
-- so PostgreSQL's <table>_<column>_check name applies to both the 00898
-- create and the 00907 repair create.
ALTER TABLE public.voice_settings
    DROP CONSTRAINT voice_settings_speech_provider_check;

ALTER TABLE public.voice_settings
    ADD CONSTRAINT voice_settings_speech_provider_check
    CHECK (speech_provider IN ('auto', 'local', 'cloud', 'custom'));

-- +goose Down
-- A saved custom selection has no meaning without this migration's schema,
-- so it returns to auto before the stricter check re-applies.
UPDATE public.voice_settings SET speech_provider = 'auto'
WHERE speech_provider = 'custom';

ALTER TABLE public.voice_settings
    DROP CONSTRAINT voice_settings_speech_provider_check;

ALTER TABLE public.voice_settings
    ADD CONSTRAINT voice_settings_speech_provider_check
    CHECK (speech_provider IN ('auto', 'local', 'cloud'));
