import type { components } from "@linger/wire-contracts/teamhub-internal/types";
import { isRecord } from "@linger/service-kit";
import { isBackgroundModelCall, isModelCallKind } from "./model-tasks.js";

export type BackgroundTask = components["schemas"]["BackgroundTaskKind"];
type Policy = components["schemas"]["BackgroundModel"];
export type ReadBackgroundPolicy = (
  target: { agentId: string } | { tenantId: string; ownerActorId: string },
  task: BackgroundTask,
  signal?: AbortSignal,
) => Promise<Policy | undefined>;

export function backgroundTask(kind: string): BackgroundTask | undefined {
  switch (kind) {
    case "memory":
      return "memory_daily_weekly";
    case "profile":
      return "personal_profile";
    case "insight":
      return "personal_insight";
    case "wiki":
    case "agent_memory":
    case "voice_live_summary":
      return kind;
    default:
      return undefined;
  }
}

export function usageClass(kind: string) {
  if (isBackgroundModelCall(kind)) return "background";
  return isModelCallKind(kind) ? "foreground" : "unclassified";
}

/** Never cache a decision across queue waits, retries or recovery. */
export function createBackgroundPolicyReader(
  baseUrl: string,
  serviceToken: string,
): ReadBackgroundPolicy {
  return async (target, task, signal) => {
    const url = new URL(
      "v0/agent-runtime/background-models",
      baseUrl.replace(/\/?$/, "/"),
    );
    if ("agentId" in target) url.searchParams.set("agent_id", target.agentId);
    else {
      url.searchParams.set("tenant_id", target.tenantId);
      url.searchParams.set("owner_actor_id", target.ownerActorId);
    }
    const timeout = AbortSignal.timeout(10000);
    const response = await fetch(url, {
      redirect: "error",
      headers: { authorization: `Bearer ${serviceToken}` },
      signal: signal ? AbortSignal.any([timeout, signal]) : timeout,
    });
    // An older TeamHub has no policies to enforce.
    if (response.status === 404) {
      await response.body?.cancel();
      return undefined;
    }
    if (!response.ok) throw new Error("Background policies unavailable");
    const body: unknown = await response.json();
    const item: unknown =
      isRecord(body) && Array.isArray(body.items)
        ? body.items.find(
            (value: unknown) => isRecord(value) && value.task_kind === task,
          )
        : undefined;
    if (
      !isRecord(item) ||
      typeof item.paused !== "boolean" ||
      typeof item.revision !== "number" ||
      typeof item.effective_model !== "string"
    )
      throw new Error("Invalid background policy");
    return item as unknown as Policy;
  };
}
