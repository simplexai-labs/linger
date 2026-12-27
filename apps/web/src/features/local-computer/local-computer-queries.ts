import { type QueryClient, queryOptions } from "@tanstack/react-query";

import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import type { TeamHubPluginConfigureView } from "@/features/teamhub/teamhub-types";

export function localComputersQueryKey(tenantId: string) {
  return ["teamhub", tenantId, "local-computers"] as const;
}

export function localComputersQueryOptions(
  client: TeamHubClient,
  tenantId: string,
) {
  return queryOptions({
    queryFn: () => client.listTenantLocalComputers(tenantId),
    queryKey: localComputersQueryKey(tenantId),
    refetchInterval: (query) =>
      query.state.data?.items.some(
        (computer) =>
          computer.status === "online" &&
          computer.local_plugins?.some(
            (plugin) =>
              plugin.sign_in === "pending" ||
              plugin.install?.state === "installing" ||
              (plugin.enabled &&
                plugin.connectors?.some(
                  (c) => c.authorization_attempt === "pending",
                )),
          ),
      )
        ? 2500
        : false,
    retry: false,
    staleTime: 2_000,
  });
}

// The Computer answers before its inventory event. An immediate GET can undo
// the confirmed change until the event arrives.
export async function applyPluginConfigureView(
  queryClient: QueryClient,
  client: TeamHubClient,
  tenantId: string,
  { computer_id, allow_unverified, plugin }: TeamHubPluginConfigureView,
) {
  const { queryKey } = localComputersQueryOptions(client, tenantId);
  await queryClient.cancelQueries({ queryKey });
  queryClient.setQueryData(queryKey, (page) =>
    page
      ? {
          ...page,
          items: page.items.map((computer) =>
            computer.computer_id === computer_id
              ? {
                  ...computer,
                  ...(allow_unverified === undefined
                    ? {}
                    : { allow_unverified_plugins: allow_unverified }),
                  local_plugins: computer.local_plugins?.map((item) =>
                    item.id === plugin.id &&
                    item.fingerprint === plugin.fingerprint
                      ? plugin
                      : item,
                  ),
                }
              : computer,
          ),
        }
      : page,
  );
  await queryClient.invalidateQueries({ queryKey, refetchType: "none" });
}
