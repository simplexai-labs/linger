import { useQuery } from "@tanstack/react-query";

import {
  byokEndpointHost,
  modelSourceQueryOptions,
} from "@/features/local-models/model-source-queries";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";

import { isAdditionalByokModel } from "./runtime-model-label";

/**
 * The host behind each saved BYOK endpoint's models, by model selector, so a
 * picker can tell apart endpoints that serve the same model. Reading it asks
 * the Computer, which answers only its owner, so nothing is asked while the
 * catalog has at most the default endpoint.
 */
export function useByokEndpointHosts(
  client: Partial<Pick<TeamHubClient, "api">>,
  tenantId: string,
  computerId: string,
  models: readonly { readonly id: string }[],
): ReadonlyMap<string, string> {
  const source = useQuery({
    ...modelSourceQueryOptions(client as TeamHubClient, tenantId, computerId),
    enabled: Boolean(
      client.api &&
      computerId &&
      models.some((model) => isAdditionalByokModel(model.id)),
    ),
  });
  const hosts = new Map<string, string>();
  for (const endpoint of source.data?.status?.byok_endpoints ?? []) {
    const host = byokEndpointHost(endpoint);
    if (!endpoint.runtime_model || !host) continue;
    const [provider] = endpoint.runtime_model.split("/");
    hosts.set(endpoint.runtime_model, host);
    for (const id of endpoint.other_model_ids ?? [])
      hosts.set(`${provider}/${id}`, host);
  }
  return hosts;
}
