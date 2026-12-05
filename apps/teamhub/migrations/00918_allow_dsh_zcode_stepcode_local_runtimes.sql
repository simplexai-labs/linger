-- +goose Up
-- An Agent may run on a Computer's DSH, ZCode, or Stepcode Runtime.
ALTER TABLE agent_registrations DROP CONSTRAINT agent_registrations_placement_check;
ALTER TABLE agent_registrations ADD CONSTRAINT agent_registrations_placement_check CHECK (
    status = 'revoked'
    OR (
        computer_id IS NOT NULL
        AND computer_id ~ '^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$'
        AND local_runtime_type IS NOT NULL
        AND local_runtime_type = ANY (ARRAY['codex', 'claude', 'pi', 'antigravity', 'dsh', 'zcode', 'stepcode'])
        AND workspace_grant_id IS NOT NULL
        AND workspace_grant_id ~ '^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$'
    )
);

-- +goose Down
-- Restore the previous runtime set without rewriting any registration data.
-- +goose StatementBegin
DO $$
DECLARE
    added_runtime_registrations bigint;
BEGIN
    SELECT count(*) INTO added_runtime_registrations
    FROM agent_registrations
    WHERE local_runtime_type IN ('dsh', 'zcode', 'stepcode');

    IF added_runtime_registrations > 0 THEN
        RAISE EXCEPTION 'cannot remove the added local runtimes while % Agent registration(s) still use them', added_runtime_registrations;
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
