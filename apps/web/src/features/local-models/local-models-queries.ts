import type { components } from "@linger/wire-contracts/teamhub-public/types";
import { queryOptions, type QueryClient } from "@tanstack/react-query";

import { localComputersQueryKey } from "@/features/local-computer/local-computer-queries";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";

import { modelSourceQueryKey } from "./model-source-queries";

type Schemas = components["schemas"];
export type LocalModelsView = Schemas["LocalModelsView"];
export type LocalModelView = Schemas["LocalModelView"];
export type LocalModel = Schemas["LocalModel"];
export type LocalModelPool = Schemas["LocalModelPool"];
export type LocalModelHost = Schemas["LocalModelHost"];
export type LocalModelStorage = Schemas["LocalModelStorage"];
export type LocalModelStorageFile = Schemas["LocalModelStorageFile"];
export type LocalModelEngineUpdate = Schemas["LocalModelEngineUpdate"];
export type LocalModelVariantUpdate = Schemas["LocalModelVariantUpdate"];
export type LocalModelSlot = Schemas["LocalModelSlot"];
export type LocalModelActionRequest = Schemas["LocalModelActionRequest"];
export type LocalModelAction = LocalModelActionRequest["action"];
export type LocalModelsRefreshAccepted = Schemas["LocalModelsRefreshAccepted"];

const localModelsPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models";

/** Every Computer's local-models view of a Tenant: the prefix a computers hint refreshes. */
export function tenantLocalModelsQueryKey(tenantId: string) {
  return ["teamhub", tenantId, "local-models"] as const;
}

export function localModelsQueryKey(tenantId: string, computerId: string) {
  return [...tenantLocalModelsQueryKey(tenantId), computerId] as const;
}

/** Invalidates the Computer's inventory, library, and model-source queries after an offline refusal. */
export function invalidateOfflineComputer(
  queryClient: QueryClient,
  tenantId: string,
  computerId: string,
) {
  return Promise.all([
    queryClient.invalidateQueries({
      queryKey: localComputersQueryKey(tenantId),
    }),
    queryClient.invalidateQueries({
      queryKey: localModelsQueryKey(tenantId, computerId),
    }),
    queryClient.invalidateQueries({
      queryKey: modelSourceQueryKey(tenantId, computerId),
    }),
  ]);
}

/**
 * One Computer's model library as it last reported it. A local-models hint
 * with the Computer ID refreshes it while a download or load runs.
 */
export function localModelsQueryOptions(
  client: TeamHubClient,
  tenantId: string,
  computerId: string,
) {
  return queryOptions({
    queryFn: ({ signal }) =>
      teamHubData(
        client.api.GET(localModelsPath, {
          params: { path: { computerId, tenantId } },
          signal,
        }),
      ),
    queryKey: localModelsQueryKey(tenantId, computerId),
    refetchOnMount: "always",
    refetchOnWindowFocus: true,
    retry: false,
  });
}
