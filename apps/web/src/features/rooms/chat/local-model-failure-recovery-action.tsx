import { useQuery } from "@tanstack/react-query";
import { lazy, Suspense, useState } from "react";
import { Link } from "react-router";

import { Button } from "@/components/ui/button";
import { localModelsQueryOptions } from "@/features/local-models/local-models-queries";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import type { TeamHubTenantAgent } from "@/features/teamhub/teamhub-types";
import { useT } from "@/i18n/use-translation";

import { useUpdateAgentRuntime } from "../members/use-update-agent-runtime";
import { runtimeStatusMessages as m } from "../runtime-status/runtime-status.messages";
import { composerMessages } from "./composer.messages";

const EditAgentRuntimeDialog = lazy(async () => ({
  default: (await import("../members/edit-agent-runtime-dialog"))
    .EditAgentRuntimeDialog,
}));

export interface LocalModelFailureRecoveryContext {
  agents: readonly TeamHubTenantAgent[];
  client: TeamHubClient;
  currentActorId?: string;
  tenantId: string;
}

export interface LocalModelFailureRecoveryTarget {
  computerId: string;
  registration: TeamHubTenantAgent;
}

/**
 * Resolves the owned local Pi Computer target for an Agent whose Run failed to
 * load its local model. Non-owners and non-Pi placements resolve to undefined
 * so unauthorized viewers never query local models or see recovery controls.
 */
export function resolveLocalModelFailureTarget(
  context: LocalModelFailureRecoveryContext | undefined,
  agentActorId: string,
): LocalModelFailureRecoveryTarget | undefined {
  if (!context?.currentActorId) return undefined;
  const registration = context.agents.find(
    (candidate) => candidate.actor.id === agentActorId,
  );
  if (!registration || registration.created_by.id !== context.currentActorId) {
    return undefined;
  }
  const placement = registration.runtime.placement;
  if (
    placement?.type !== "local" ||
    placement.runtime_type !== "pi" ||
    !placement.computer_id
  ) {
    return undefined;
  }
  return {
    computerId: placement.computer_id,
    registration,
  };
}

/**
 * Inline recovery controls rendered beside a failed local-model Run notice for
 * the Computer's owner when that Computer is online. Non-owners and offline
 * Computers render nothing so no unauthorized or dead-end actions appear.
 */
export function LocalModelFailureRecoveryAction({
  client,
  computerId,
  failureCode,
  registration,
  tenantId,
}: {
  client: TeamHubClient;
  computerId: string;
  failureCode: "local_model_no_room" | "local_model_unavailable";
  registration: TeamHubTenantAgent;
  tenantId: string;
}) {
  const t = useT();
  const [open, setOpen] = useState(false);
  const localModels = useQuery(
    localModelsQueryOptions(client, tenantId, computerId),
  );
  const update = useUpdateAgentRuntime({
    client,
    onSuccess: () => setOpen(false),
    registration,
    tenantId,
  });

  const view = localModels.data;
  if (!view?.viewer_is_owner || view.computer.status === "offline") {
    return null;
  }

  const showMakeRoom = failureCode === "local_model_no_room" && view.available;
  const modelsHref = `/t/${encodeURIComponent(tenantId)}/settings/models?computer=${encodeURIComponent(computerId)}`;
  const agentName = registration.actor.display_name;

  return (
    <span className="inline-flex min-w-0 shrink-0 items-center gap-1">
      {showMakeRoom ? (
        <Button
          aria-label={t(m.makeRoomForAgent, { name: agentName })}
          className="h-7 px-1.5 text-[12px] font-medium text-app-ink hover:bg-app-hover"
          data-voice-risk="never"
          onClick={() => {
            update.reset();
            setOpen(true);
          }}
          size="compact"
          tone="ghost"
          type="button"
        >
          {t(m.makeRoom)}
        </Button>
      ) : null}
      <Link
        aria-label={t(m.openLocalModelsForAgent, { name: agentName })}
        className="inline-flex h-7 items-center rounded-md px-1.5 text-[12px] font-medium text-app-muted underline decoration-app-border-strong underline-offset-2 transition-colors hover:text-app-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
        to={modelsHref}
      >
        {t(m.openLocalModels)}
      </Link>
      {open ? (
        <Suspense
          fallback={
            <span className="text-xs text-app-muted" role="status">
              {t(composerMessages.loadingSettings)}
            </span>
          }
        >
          <EditAgentRuntimeDialog
            client={client}
            error={update.error?.message}
            field="model"
            isPending={update.isPending}
            onClose={() => {
              if (!update.isPending) setOpen(false);
            }}
            onSave={(input) => update.mutate(input)}
            registration={registration}
            tenantId={tenantId}
          />
        </Suspense>
      ) : null}
    </span>
  );
}
