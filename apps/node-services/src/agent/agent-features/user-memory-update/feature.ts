import type { AgentUserMemory } from "../../executor/types.js";
import { encodeExecutionContextRef } from "../../executor/context-ref.js";
import {
  computeUserMemorySha256,
  renderUserMemory,
  renderUserMemoryUpdate,
  type UserMemoryTracker,
} from "../user-memory/index.js";
import {
  createPromptDeliveryCoordinator,
  type PromptDeliveryCoordinator,
} from "../prompt-delivery.js";
import { defineFeature, type FeatureDeclaration } from "../contracts.js";
import type { TrackBackground } from "../host-ports.js";

export const USER_MEMORY_UPDATE_FEATURE_ID = "user-memory-update";

export interface UserMemoryUpdateFeatureDeps {
  readonly memories: UserMemoryTracker;
  readonly promptDelivery?: PromptDeliveryCoordinator;
  readonly trackBackground?: TrackBackground;
}

/**
 * Delivers AnotherMe memory.md append-only via turn context so `messages[0]`
 * stays invariant across sleep/reactivation and nightly memory updates. Tracks
 * the confirmed SHA-256 watermark through the shared PromptDeliveryCoordinator,
 * advancing only when a Run succeeds and resetting on compaction or session
 * clear.
 */
export function createUserMemoryUpdateFeature(
  deps: UserMemoryUpdateFeatureDeps,
): FeatureDeclaration {
  const coordinator = deps.promptDelivery ?? createPromptDeliveryCoordinator();
  return defineFeature({
    id: USER_MEMORY_UPDATE_FEATURE_ID,
    match: { agentTypes: ["anotherme"] },
    context: {
      ports: {
        onContextBound: {},
        prepareInput: {},
        onRunInputDiscarded: {},
        onRunTerminal: {},
        onRunEvent: {},
        prepareMaintenance: {},
        onMaintenance: {},
        onSessionCleared: {},
      },
      create: (context) => {
        const slot = coordinator.forContext(context);
        slot.attachTrackBackground(deps.trackBackground);
        return {
          onContextBound: () => slot.bindLifecycleSource(),
          prepareInput: (view, message, inputContext) => {
            if (message.trustedNotification) return null;
            const contextKey = encodeExecutionContextRef(view.ref);
            const runId = inputContext?.runId;
            const text = slot.decideUserMemory(runId, message.messageId, () => {
              const latest = deps.memories.latest(view.ref.agentId);
              const tier = deps.memories.instructionTier(contextKey) ?? "full";
              const offeredSha = slot.offeredUserMemorySha256(runId);
              const heldSha = slot.heldUserMemorySha256;
              const effectiveSha = offeredSha ?? heldSha;
              const resendRequired =
                slot.userMemoryResendRequired ||
                slot.isUserMemoryOfferedUncertain(runId);
              const hasMemory =
                latest !== undefined && latest.markdown.trim().length > 0;
              if (effectiveSha === undefined && !resendRequired) {
                if (!hasMemory) return null;
                const currentSha = computeUserMemorySha256(latest, tier);
                return {
                  text: renderUserMemory(latest, tier),
                  sha256: currentSha,
                };
              }
              const effectiveLatest: AgentUserMemory = hasMemory
                ? latest
                : { version: latest?.version ?? 0, markdown: "No memory yet." };
              const currentSha = computeUserMemorySha256(effectiveLatest, tier);
              if (offeredSha !== undefined) {
                if (currentSha === offeredSha) return null;
              } else if (!resendRequired && currentSha === heldSha) {
                return null;
              }
              return {
                text: renderUserMemoryUpdate(effectiveLatest, tier),
                sha256: currentSha,
              };
            });
            return text ? { text } : null;
          },
          onRunInputDiscarded: (_bound, event) => {
            if (event.outcome === "abandoned_uncertain") {
              slot.finishUserMemoryRun(event.runId, false, false);
              return;
            }
            if (event.outcome === "uncertain") {
              slot.markRunInputsUncertain(event.runId, event.messageIds);
              return;
            }
            slot.discardRunInputs(event.runId, event.messageIds);
          },
          onRunTerminal: (_bound, event) => {
            slot.finishUserMemoryRun(
              event.runId,
              event.terminal.type === "succeeded",
            );
          },
          onRunEvent: (_view, event) => {
            slot.observeRunEvent(event);
            return null;
          },
          prepareMaintenance: (_bound, input) => {
            if (input.action.kind === "compact") {
              return slot.prepareForCompaction(input.signal);
            }
            return undefined;
          },
          onMaintenance: (_bound, event) => {
            if (
              event.phase === "finished" &&
              event.action.kind === "compact" &&
              event.outcome.status === "completed"
            ) {
              slot.onCompactionCompleted();
            }
          },
          onSessionCleared: () => {
            slot.onSessionCleared();
          },
        };
      },
    },
  });
}
