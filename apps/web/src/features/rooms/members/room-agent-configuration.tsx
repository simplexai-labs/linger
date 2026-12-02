import { useMutation, useQueryClient } from "@tanstack/react-query";
import { lazy, Suspense, useState } from "react";

import { Button } from "@/components/ui/button";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import type { TeamHubTenantAgent } from "@/features/teamhub/teamhub-types";
import { useT } from "@/i18n/use-translation";

import { tenantAgentsQueryOptions } from "../room-queries";
import type { AgentRuntimeUpdateInput } from "./edit-agent-runtime-dialog";
import { roomSettingsMessages as m } from "../room-settings.messages";
import { runtimeLabels } from "./agent-move-target";
import {
  reasoningEffortLabel,
  useResolvedAgentModelLabel,
} from "./use-agent-model-selection";

const EditAgentRuntimeDialog = lazy(async () => ({
  default: (await import("./edit-agent-runtime-dialog")).EditAgentRuntimeDialog,
}));

/**
 * One Agent member's harness and cost, in the Room composition flow and the
 * member list. Editing reuses the Agent runtime dialog; the setting lives on
 * the Agent, not on this Room membership.
 */
export function RoomAgentConfiguration({
  agent,
  client,
  compact = false,
  editable = true,
  tenantId,
  variant = "row",
}: {
  agent: TeamHubTenantAgent;
  client: TeamHubClient;
  compact?: boolean;
  editable?: boolean;
  tenantId: string;
  /** `summary` is the member-list line; `button` is the row action. */
  variant?: "row" | "summary" | "button";
}) {
  const t = useT();
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  const model = useResolvedAgentModelLabel(client, tenantId, agent.runtime);
  const runtimeType = agent.runtime.placement?.runtime_type;
  const runtime = runtimeType ? runtimeLabels[runtimeType] : undefined;
  const effort = agent.runtime.reasoning_effort
    ? reasoningEffortLabel(agent.runtime.reasoning_effort)
    : undefined;
  const summary = [runtime, model || agent.runtime.model, effort]
    .filter((part): part is string => Boolean(part))
    .join(" · ");
  const update = useMutation({
    mutationFn: async (runtimeInput: AgentRuntimeUpdateInput) =>
      await teamHubData(
        client.api.PATCH("/v0/tenants/{tenantId}/agents/{agentId}", {
          params: { path: { tenantId, agentId: agent.actor.id } },
          body: {
            expected_configuration_revision: agent.configuration_revision,
            runtime: runtimeInput.runtime,
          },
        }),
      ),
    onSuccess: async () => {
      await queryClient.invalidateQueries({
        queryKey: tenantAgentsQueryOptions(client, tenantId).queryKey,
      });
      setOpen(false);
    },
  });

  if (!summary) return null;
  if (compact || variant === "summary")
    return (
      <span className="block truncate text-2xs text-muted-foreground">
        {summary}
      </span>
    );
  const dialog = open ? (
    <Suspense fallback={null}>
      <EditAgentRuntimeDialog
        client={client}
        error={update.error?.message}
        isPending={update.isPending}
        onClose={() => setOpen(false)}
        onSave={(input) => update.mutate(input)}
        registration={agent}
        tenantId={tenantId}
      />
    </Suspense>
  ) : null;
  if (variant === "button")
    return (
      <>
        <Button
          disabled={update.isPending}
          onClick={() => setOpen(true)}
          size="large"
          tone="subtle"
        >
          {t(m.configureAgent)}
        </Button>
        {dialog}
      </>
    );
  return (
    <div className="flex min-w-0 items-center gap-2 rounded-md border border-border px-2.5 py-2">
      <span className="min-w-0 flex-1 truncate text-xs text-app-muted">
        {summary}
      </span>
      {editable ? (
        <Button
          disabled={update.isPending}
          onClick={() => setOpen(true)}
          size="large"
          tone="subtle"
        >
          {t(m.configureAgent)}
        </Button>
      ) : null}
      {dialog}
    </div>
  );
}
