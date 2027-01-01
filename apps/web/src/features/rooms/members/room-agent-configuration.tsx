import { useMutation, useQueryClient } from "@tanstack/react-query";
import { lazy, Suspense, useState } from "react";

import { Button } from "@/components/ui/button";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import type { TeamHubTenantAgent } from "@/features/teamhub/teamhub-types";
import { actorDisplayName } from "@/features/teamhub/starter-agent-text";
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

/** Whether a dialog's Runtime payload changes anything the user can see. */
function sameAgentRuntime(
  existing: TeamHubTenantAgent["runtime"],
  next: AgentRuntimeUpdateInput["runtime"],
): boolean {
  return (
    existing.model === next.model &&
    existing.placement?.type === next.placement?.type &&
    existing.placement?.computer_id === next.placement?.computer_id &&
    existing.placement?.runtime_type === next.placement?.runtime_type &&
    existing.placement?.workspace_grant_id ===
      next.placement?.workspace_grant_id &&
    (existing.reasoning_effort ?? "") === (next.reasoning_effort ?? "")
  );
}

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
  disabled = false,
  tenantId,
}: {
  agent: TeamHubTenantAgent;
  busy?: boolean;
  className?: string;
  client: TeamHubClient;
  disabled?: boolean;
  tenantId: string;
}) {
  const t = useT();
  const queryClient = useQueryClient();
  // Capture the registration and revision together. A directory refresh while
  // the form is open must not pair new props with fields read from the old
  // registration; the stale form is blocked until it is reopened.
  const [editing, setEditing] = useState<TeamHubTenantAgent | null>(null);
  const stale =
    editing !== null &&
    editing.configuration_revision !== agent.configuration_revision;
  const update = useMutation({
    mutationFn: async ({
      registration,
      runtime,
    }: {
      registration: TeamHubTenantAgent;
      runtime: AgentRuntimeUpdateInput["runtime"];
    }) =>
      await teamHubData(
        client.api.PATCH("/v0/tenants/{tenantId}/agents/{agentId}", {
          params: { path: { tenantId, agentId: registration.actor.id } },
          body: {
            expected_configuration_revision:
              registration.configuration_revision,
            runtime,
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
      setEditing(null);
    },
  });
  const close = () => {
    if (update.isPending) return;
    update.reset();
    setEditing(null);
  };
  const label = `${t(m.configureAgent)} ${actorDisplayName(agent.actor, t)}`;
  return (
    <>
      <Button
        aria-label={label}
        className={className}
        disabled={disabled || update.isPending}
        onClick={() => {
          if (disabled) return;
          update.reset();
          setEditing(agent);
        }}
        size="compact"
        title={label}
        tone="subtle"
      >
        {t(m.configureAgent)}
      </Button>
      {editing ? (
        <Suspense fallback={null}>
          <EditAgentRuntimeDialog
            busy={busy || stale}
            client={client}
            error={stale ? t(m.runtimeChanged) : update.error?.message}
            isPending={update.isPending}
            onClose={close}
            onSave={(input) => {
              if (stale) return;
              if (sameAgentRuntime(editing.runtime, input.runtime)) {
                close();
                return;
              }
              update.mutate({ registration: editing, runtime: input.runtime });
            }}
            registration={editing}
            skipUnchanged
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
  busy = false,
  client,
  disabled = false,
  editable = true,
  tenantId,
}: {
  agent: TeamHubTenantAgent;
  busy?: boolean;
  client: TeamHubClient;
  disabled?: boolean;
  editable?: boolean;
  tenantId: string;
}) {
  const t = useT();
  return (
    <div className="flex min-w-0 flex-col gap-1.5 rounded-md border border-border px-2.5 py-2">
      <div className="min-w-0">
        <div className="truncate text-xs font-medium text-app-body">
          {actorDisplayName(agent.actor, t)}
        </div>
        <AgentRuntimeSummary
          agent={agent}
          client={client}
          tenantId={tenantId}
        />
      </div>
      {editable ? (
        <div>
          <ConfigureAgentRuntimeButton
            agent={agent}
            busy={busy}
            client={client}
            disabled={disabled}
            tenantId={tenantId}
          />
        </div>
      ) : null}
    </div>
  );
}
