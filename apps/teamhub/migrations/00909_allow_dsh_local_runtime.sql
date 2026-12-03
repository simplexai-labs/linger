-- +goose Up
-- An Agent may run on a Computer's DeepSeek Harness CLI.
ALTER TABLE agent_registrations DROP CONSTRAINT agent_registrations_placement_check;
ALTER TABLE agent_registrations ADD CONSTRAINT agent_registrations_placement_check CHECK (
    status = 'revoked'
    OR (
        computer_id IS NOT NULL
        AND computer_id ~ '^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$'
        AND local_runtime_type IS NOT NULL
        AND local_runtime_type = ANY (ARRAY['codex', 'claude', 'pi', 'antigravity', 'dsh'])
        AND workspace_grant_id IS NOT NULL
        AND workspace_grant_id ~ '^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$'
    )
);

-- +goose Down
-- Restore the previous runtime set without rewriting any registration data.
-- +goose StatementBegin
DO $$
DECLARE
    dsh_registrations bigint;
BEGIN
    SELECT count(*) INTO dsh_registrations
    FROM agent_registrations
    WHERE local_runtime_type = 'dsh';

    IF dsh_registrations > 0 THEN
        RAISE EXCEPTION 'cannot remove the dsh local runtime while % Agent registration(s) still use it', dsh_registrations;
    END IF;
END;
$$;
-- +goose StatementEnd
ALTER TABLE agent_registrations DROP CONSTRAINT agent_registrations_placement_check;
ALTER TABLE agent_registrations ADD CONSTRAINT agent_registrations_placement_check CHECK (
    status = 'revoked'
    OR (
        computer_id IS NOT NULL
        AND computer_id ~ '^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$'
        AND local_runtime_type IS NOT NULL
        AND local_runtime_type = ANY (ARRAY['codex', 'claude', 'pi', 'antigravity'])
        AND workspace_grant_id IS NOT NULL
        AND workspace_grant_id ~ '^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$'
    )
);
