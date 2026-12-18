-- +goose Up
-- An interrupted background wake keeps its queued row and persisted attempt
-- count. Its existing requeue timestamp and attempt count determine when the
-- next claim is eligible, so pacing survives an Agent Service restart without
-- introducing a second retry schedule.
-- +goose StatementBegin
CREATE FUNCTION agent_local_run_claim_not_before(
    p_run_id text,
    p_visibility_kind text,
    p_attempt_count integer,
    p_updated_at timestamptz
) RETURNS timestamptz
LANGUAGE sql STABLE
AS $$
SELECT CASE
    WHEN p_visibility_kind IN ('background_routine', 'background_proactive')
     AND p_attempt_count > 0
     AND NOT agent_local_run_serves_chat(p_run_id)
    THEN p_updated_at + make_interval(
        secs => LEAST(300.0, 30.0 * power(2.0, p_attempt_count - 1))
    )
    ELSE p_updated_at
END;
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION agent_local_run_claim_not_before(text, text, integer, timestamptz);
