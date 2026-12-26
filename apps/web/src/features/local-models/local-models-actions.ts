import { teamHubData } from "@/features/teamhub/teamhub-api";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";

import type {
  LocalModelAction,
  LocalModelActionRequest,
} from "./local-models-queries";

const localModelsPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models";
const localModelActionPath =
  "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/{modelId}/actions";

/** Identifies pending memory/model refreshes for one Computer. */
export function localModelsRefreshMutationKey(
  tenantId: string,
  computerId: string,
) {
  return ["teamhub", tenantId, "local-models-refresh", computerId] as const;
}

/** Asks the Computer to recheck free memory and report a fresh snapshot. */
export function refreshLocalComputerModels(
  client: TeamHubClient,
  tenantId: string,
  computerId: string,
) {
  return teamHubData(
    client.api.POST(localModelsPath, {
      params: { path: { computerId, tenantId } },
    }),
  );
}

/** Identifies pending actions of one Computer, so each row can show its own. */
export function localModelActionMutationKey(
  tenantId: string,
  computerId: string,
) {
  return ["teamhub", tenantId, "local-model-action", computerId] as const;
}

export interface LocalModelActionInput {
  action: LocalModelAction;
  deferUntilIdle?: boolean;
  force?: boolean;
  forceTerminate?: boolean;
  modelId: string;
  replaceFirst?: boolean;
  targetModelId?: string;
  unloadFirst?: string[];
}

/** Asks the Computer to start an action; the outcome arrives as a new snapshot. */
export function actOnLocalComputerModel(
  client: TeamHubClient,
  tenantId: string,
  computerId: string,
  {
    action,
    deferUntilIdle,
    force,
    forceTerminate,
    modelId,
    replaceFirst,
    targetModelId,
    unloadFirst,
  }: LocalModelActionInput,
) {
  const body: LocalModelActionRequest = {
    action,
    ...(targetModelId ? { target_model_id: targetModelId } : {}),
    ...(replaceFirst ? { replace_first: true } : {}),
    ...(unloadFirst?.length ? { unload_first: unloadFirst } : {}),
    ...(force ? { force: true } : {}),
    ...(deferUntilIdle ? { defer_until_idle: true } : {}),
    ...(forceTerminate ? { force_terminate: true } : {}),
  };
  return teamHubData(
    client.api.POST(localModelActionPath, {
      body,
      params: { path: { computerId, modelId, tenantId } },
    }),
  );
}
