import { useMutation, useQueryClient } from "@tanstack/react-query";

import { tenantLocalModelsQueryKey } from "@/features/local-models/local-models-queries";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import type { TeamHubTenantAgent } from "@/features/teamhub/teamhub-types";

import {
  anotherMeQueryKey,
  tenantAgentAvailabilityQueryKey,
  tenantAgentsQueryKey,
} from "../room-queries";
import type { AgentRuntimeUpdateInput } from "./edit-agent-runtime-dialog";

export interface UseUpdateAgentRuntimeInput {
  client: TeamHubClient;
  onSuccess?: (updated: TeamHubTenantAgent) => void;
  registration: Pick<TeamHubTenantAgent, "actor" | "configuration_revision">;
  tenantId: string;
}

/**
 * Updates an Agent's runtime configuration with optimistic revision checking
 * and synchronizes tenant Agent, availability, Another Me, and local-model
 * caches.
 */
export function useUpdateAgentRuntime({
  client,
  onSuccess,
  registration,
  tenantId,
}: UseUpdateAgentRuntimeInput) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: AgentRuntimeUpdateInput) =>
      teamHubData(
        client.api.PATCH("/v0/tenants/{tenantId}/agents/{agentId}", {
          params: { path: { tenantId, agentId: registration.actor.id } },
          body: {
            ...input,
            expected_configuration_revision:
              registration.configuration_revision,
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
      onSuccess?.(updated);
    },
  });
}
