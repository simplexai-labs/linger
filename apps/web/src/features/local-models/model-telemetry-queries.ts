import type { components } from "@linger/wire-contracts/teamhub-public/types";
import { keepPreviousData, queryOptions } from "@tanstack/react-query";

import { teamHubData } from "@/features/teamhub/teamhub-api";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import { TeamHubError } from "@/features/teamhub/teamhub-error";

type Schemas = components["schemas"];
export type LocalComputerModelTelemetryView =
  Schemas["LocalComputerModelTelemetryView"];
export type LiveModelTelemetry = Schemas["LiveModelTelemetry"];
export type ModelRuntimeQueueState = Schemas["ModelRuntimeQueueState"];
export type ModelUsageTotal = Schemas["ModelUsageTotal"];
export type ModelTelemetryUsageWindow = Schemas["ModelTelemetryUsageWindow"];
export type ModelTelemetryGranularity = Schemas["ModelTelemetryGranularity"];

export const MODEL_TELEMETRY_WINDOWS: readonly ModelTelemetryUsageWindow[] = [
  "24h",
  "7d",
  "30d",
  "all",
];

export const DEFAULT_MODEL_TELEMETRY_WINDOW: ModelTelemetryUsageWindow = "7d";

const modelTelemetryPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/model-telemetry";

/** Every Computer's cross-runtime telemetry queries in one Tenant. */
export function tenantModelTelemetryQueryKey(tenantId: string) {
  return ["teamhub", tenantId, "model-telemetry"] as const;
}

/** All window variants of one Computer's cross-runtime telemetry query. */
export function computerModelTelemetryQueryKey(
  tenantId: string,
  computerId: string,
) {
  return [...tenantModelTelemetryQueryKey(tenantId), computerId] as const;
}

/** One Computer's cross-runtime inference telemetry and historical usage for one window. */
export function modelTelemetryQueryKey(
  tenantId: string,
  computerId: string,
  window: ModelTelemetryUsageWindow,
) {
  return [
    ...computerModelTelemetryQueryKey(tenantId, computerId),
    window,
  ] as const;
}

/**
 * Queries TeamHub for cross-runtime live inference metrics (60m rolling window,
 * live ModelQueue admission state) and tenant-scoped historical token usage.
 */
export function modelTelemetryQueryOptions(
  client: TeamHubClient,
  tenantId: string,
  computerId: string,
  window: ModelTelemetryUsageWindow = DEFAULT_MODEL_TELEMETRY_WINDOW,
) {
  return queryOptions({
    placeholderData: keepPreviousData,
    queryFn: ({ signal }) =>
      teamHubData(
        client.api.GET(modelTelemetryPath, {
          params: {
            path: { computerId, tenantId },
            query: { window },
          },
          signal,
        }),
      ),
    queryKey: modelTelemetryQueryKey(tenantId, computerId, window),
    refetchOnMount: "always",
    refetchOnWindowFocus: false,
    retry: false,
    staleTime: 30_000,
  });
}

/**
 * Older TeamHub servers without the model-telemetry endpoint answer 404 or 501;
 * treat those as a clean feature absence instead of surfacing an error banner.
 */
export function isModelTelemetryUnsupportedError(error: unknown): boolean {
  return (
    error instanceof TeamHubError &&
    (error.status === 404 || error.status === 501)
  );
}
