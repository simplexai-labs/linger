import {
  encodeExecutionContextRef,
  type MetaRoomKind,
} from "../../executor/context-ref.js";
import {
  computeContextResourcesSha256,
  renderContextResources,
  renderContextResourcesBody,
  REVOKED_CONTEXT_RESOURCES_BODY,
} from "../../prompt/index.js";
import { defineFeature, type FeatureDeclaration } from "../contracts.js";
import type { TrackBackground } from "../host-ports.js";
import {
  createPromptDeliveryCoordinator,
  type ContextResourcesTracker,
  type PromptDeliveryCoordinator,
} from "../prompt-delivery.js";
import { assembleExecutionContextDeveloperInstructions } from "./context-instructions.js";

export const CONTEXT_INSTRUCTIONS_FEATURE_ID = "context-instructions";

export interface ContextInstructionsFeatureDeps {
  readonly contextResources?: ContextResourcesTracker;
  readonly promptDelivery?: PromptDeliveryCoordinator;
  readonly trackBackground?: TrackBackground;
}

/**
 * Contributes Context identity and role-capability instructions split into
 * static and dynamic sections around the static prefix marker, and delivers
 * mutable per-Agent connected apps and web search providers append-only via
 * turn context (`<context-resources>` / `<context-resources-update>`).
 */
export function createContextInstructionsFeature(
  deps: ContextInstructionsFeatureDeps = {},
): FeatureDeclaration {
  const coordinator = deps.promptDelivery ?? createPromptDeliveryCoordinator();
  return defineFeature({
    id: CONTEXT_INSTRUCTIONS_FEATURE_ID,
    context: {
      ports: {
        contributeContextInstructions: {},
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
          contributeContextInstructions: (view, facts) => {
            const ref = view.ref;
            const contextPromptInput =
              ref.kind === "alter_ego"
                ? ({
                    contextKind: ref.kind,
                    taskId: ref.taskId,
                    taskSkills: view.taskSkills,
                  } as const)
                : ref.kind === "document"
                  ? ({ contextKind: ref.kind } as const)
                  : // The core validity check rejects a Meta Context without a
                    // trusted roomKind before contributions run.
                    ({
                      contextKind: ref.kind,
                      roomId: ref.roomId,
                      roomKind: view.roomKind as MetaRoomKind,
                      ...(view.roomChannel !== undefined
                        ? { roomChannel: view.roomChannel }
                        : {}),
                    } as const);
            return assembleExecutionContextDeveloperInstructions({
              agentName: facts.sessionAgentName ?? view.agent.name,
              agentActorId: view.identity.actorId,
              agentType: view.identity.agentType,
              representedHuman: view.identity.representedHuman,
              sponsor: view.identity.sponsor,
              connectedApps: facts.connectedApps,
              connectedAppKeys: facts.connectedAppKeys,
              connectableAppKeys: facts.connectableAppKeys,
              ...(facts.webSearchKeyBackends?.length
                ? { webSearchKeyBackends: facts.webSearchKeyBackends }
                : {}),
              instructionTier: facts.instructionTier,
              shellDialect: facts.shellDialect,
              ...contextPromptInput,
            });
          },
          onContextBound: () => slot.bindLifecycleSource(),
          prepareInput: (view, message, inputContext) => {
            if (
              message.trustedNotification ||
              !deps.contextResources ||
              view.ref.kind === "document"
            ) {
              return null;
            }
            const contextResources = deps.contextResources;
            const contextKey = encodeExecutionContextRef(view.ref);
            const runId = inputContext?.runId;
            const text = slot.decideContextResources(
              runId,
              message.messageId,
              () => {
                const snapshot = contextResources.latest(view.ref.agentId);
                if (!snapshot) return null;
                const tier =
                  contextResources.instructionTier(contextKey) ?? "full";
                const offeredSha = slot.offeredContextResourcesSha256(runId);
                const heldSha = slot.heldContextResourcesSha256;
                const effectiveSha = offeredSha ?? heldSha;
                const resendRequired =
                  slot.contextResourcesResendRequired ||
                  slot.isContextResourcesOfferedUncertain(runId);
                const rawBody = renderContextResourcesBody(snapshot, {
                  contextKind: view.ref.kind,
                  tier,
                });
                if (effectiveSha === undefined && !resendRequired) {
                  if (!rawBody) return null;
                  const currentSha = computeContextResourcesSha256(rawBody, {
                    contextKind: view.ref.kind,
                    tier,
                  });
                  const rendered = renderContextResources(snapshot, {
                    contextKind: view.ref.kind,
                    tier,
                    update: false,
                  });
                  return rendered
                    ? { text: rendered, sha256: currentSha }
                    : null;
                }
                const canonicalBody = rawBody ?? REVOKED_CONTEXT_RESOURCES_BODY;
                const currentSha = computeContextResourcesSha256(
                  canonicalBody,
                  {
                    contextKind: view.ref.kind,
                    tier,
                  },
                );
                if (offeredSha !== undefined) {
                  if (currentSha === offeredSha) return null;
                } else if (!resendRequired && currentSha === heldSha) {
                  return null;
                }
                const rendered = renderContextResources(snapshot, {
                  contextKind: view.ref.kind,
                  tier,
                  update: true,
                });
                return rendered ? { text: rendered, sha256: currentSha } : null;
              },
            );
            return text ? { text } : null;
          },
          onRunInputDiscarded: (_bound, event) => {
            if (event.outcome === "abandoned_uncertain") {
              slot.finishContextResourcesRun(event.runId, false, false);
              return;
            }
            if (event.outcome === "uncertain") {
              slot.markRunInputsUncertain(event.runId, event.messageIds);
              return;
            }
            slot.discardRunInputs(event.runId, event.messageIds);
          },
          onRunTerminal: (_bound, event) => {
            slot.finishContextResourcesRun(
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
