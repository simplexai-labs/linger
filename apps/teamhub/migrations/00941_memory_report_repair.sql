-- +goose Up
-- Keep the routing identity in TeamHub. The hint carries no report data.
-- +goose StatementBegin
CREATE FUNCTION memory_source.notify_report_repaired(p_tenant text, p_agent text)
RETURNS void LANGUAGE sql AS $$
  SELECT public.publish_teamhub_realtime_wake(
    'tenant:' || s.tenant_id, 'invalidate.memory-reports', s.represented_human_account_id, 0, 0
  )
  FROM memory_source.another_me_subjects s
  WHERE s.tenant_id = p_tenant AND s.agent_management_id = p_agent
    AND s.represented_human_account_id IS NOT NULL;
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION memory_source.notify_report_repaired(text, text);
