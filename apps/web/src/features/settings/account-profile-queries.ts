import { queryOptions } from "@tanstack/react-query";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";

export const accountProfileQueryKey = (tenantId: string) =>
  ["teamhub", "account-profile", tenantId] as const;

export function accountProfileQueryOptions(
  client: TeamHubClient,
  tenantId: string,
) {
  return queryOptions({
    queryKey: accountProfileQueryKey(tenantId),
    queryFn: () =>
      teamHubData(
        client.api.GET("/v0/tenants/{tenantId}/account-profile", {
          params: { path: { tenantId } },
        }),
      ),
    retry: false,
    staleTime: 5_000,
  });
}

/** Tokens the Human's Agents used, by day in this browser's time zone. */
export function tokenUsageQueryOptions(
  client: TeamHubClient,
  tenantId: string,
) {
  const { timeZone } = Intl.DateTimeFormat().resolvedOptions();
  return queryOptions({
    queryKey: ["teamhub", "token-usage", tenantId, timeZone] as const,
    queryFn: () =>
      teamHubData(
        client.api.GET("/v0/tenants/{tenantId}/token-usage", {
          params: { path: { tenantId }, query: { timezone: timeZone } },
        }),
      ),
    retry: false,
    staleTime: 60_000,
  });
}
