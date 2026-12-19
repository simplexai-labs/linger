import { useMutation, useQueryClient } from "@tanstack/react-query";
import { lazy, Suspense, useState } from "react";

import { Button } from "@/components/ui/button";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import type { TeamHubTenantAgent } from "@/features/teamhub/teamhub-types";
import { useT } from "@/i18n/use-translation";

import {
  anotherMeQueryKey,
  tenantAgentAvailabilityQueryKey,
  tenantAgentsQueryKey,
} from "../room-queries";
import type { AgentRuntimeUpdateInput } from "./edit-agent-runtime-dialog";
import { roomSettingsMessages as m } from "../room-settings.messages";
import { runtimeLabels } from "./agent-move-target";
import {
  reasoningEffortLabel,
  useResolvedAgentModelLabel,
} from "./use-agent-model-selection";
import { tenantLocalModelsQueryKey } from "@/features/local-models/local-models-queries";

const loadEditAgentRuntimeDialog = () => import("./edit-agent-runtime-dialog");

const EditAgentRuntimeDialog = lazy(async () => ({
  default: (await loadEditAgentRuntimeDialog()).EditAgentRuntimeDialog,
}));

/**
 * The Agent's harness, model and effort. Display-only: the member row mounts
 * this next to a single Configure trigger, and the add-members row mounts it
 * above one, so no row carries a hidden mutation.
 */
export function AgentRuntimeSummary({
  agent,
  client,
  tenantId,
}: {
  agent: TeamHubTenantAgent;
  client: TeamHubClient;
  tenantId: string;
}) {
  const t = useT();
  const model = useResolvedAgentModelLabel(client, tenantId, agent.runtime);
  const runtimeType = agent.runtime.placement?.runtime_type;
  const runtime = runtimeType ? runtimeLabels[runtimeType] : undefined;
  const effort = agent.runtime.reasoning_effort
    ? reasoningEffortLabel(agent.runtime.reasoning_effort, t)
    : undefined;
  const summary = [runtime, model || agent.runtime.model, effort]
    .filter((part): part is string => Boolean(part))
    .join(" · ");
  if (!summary) return null;
  return (
    <span className="block truncate text-2xs text-muted-foreground">
      {summary}
    </span>
  );
}

/** The one Configure trigger and its lazy dialog for an Agent the viewer sponsors. */
export function ConfigureAgentRuntimeButton({
  agent,
  busy = false,
  className,
  client,
  tenantId,
}: {
  agent: TeamHubTenantAgent;
  busy?: boolean;
  className?: string;
  client: TeamHubClient;
  tenantId: string;
}) {
  const t = useT();
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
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
    onSuccess: (updated) => {
      queryClient.setQueryData(
        tenantAgentsQueryKey(tenantId),
        (current: { items: TeamHubTenantAgent[] } | undefined) =>
          current
            ? {
                ...current,
                items: current.items.map((item) =>
                  item.actor.id === updated.actor.id
                    ? { ...item, ...updated }
                    : item,
                ),
              }
            : current,
      );
      void Promise.all([
        queryClient.invalidateQueries({
          queryKey: tenantAgentsQueryKey(tenantId),
        }),
        queryClient.invalidateQueries({
          queryKey: tenantAgentAvailabilityQueryKey(tenantId),
        }),
        queryClient.invalidateQueries({
          queryKey: anotherMeQueryKey(tenantId),
        }),
        queryClient.invalidateQueries({
          queryKey: tenantLocalModelsQueryKey(tenantId),
        }),
      ]);
      setOpen(false);
    },
  });
  const close = () => {
    if (update.isPending) return;
    update.reset();
    setOpen(false);
  };
  const label = `${t(m.configureAgent)} ${agent.actor.display_name}`;
  return (
    <>
      <Button
        aria-label={label}
        className={className}
        disabled={update.isPending}
        onClick={() => {
          update.reset();
          setOpen(true);
        }}
        size="compact"
        title={label}
        tone="subtle"
      >
        {t(m.configureAgent)}
      </Button>
      {open ? (
        <Suspense fallback={null}>
          <EditAgentRuntimeDialog
            busy={busy}
            client={client}
            error={update.error?.message}
            isPending={update.isPending}
            onClose={close}
            onSave={(input) => update.mutate(input)}
            registration={agent}
            tenantId={tenantId}
          />
        </Suspense>
      ) : null}
    </>
  );
}

/**
 * One Agent in the add-members setup list: name, runtime summary, and a
 * sponsor-only Configure trigger.
 */
export function RoomAgentConfiguration({
  agent,
  client,
  editable = true,
  tenantId,
}: {
  agent: TeamHubTenantAgent;
  client: TeamHubClient;
  editable?: boolean;
  tenantId: string;
}) {
  return (
    <div className="flex min-w-0 items-center gap-2 rounded-md border border-border px-2.5 py-2">
      <div className="min-w-0 flex-1">
        <div className="truncate text-xs font-medium text-app-body">
          {agent.actor.display_name}
        </div>
        <AgentRuntimeSummary
          agent={agent}
          client={client}
          tenantId={tenantId}
        />
      </div>
      {editable ? (
        <ConfigureAgentRuntimeButton
          agent={agent}
          client={client}
          tenantId={tenantId}
        />
      ) : null}
    </div>
  );
}
