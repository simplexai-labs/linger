import type {
  ContextPromptDeliveryState,
  ExecutionContextRef,
} from "../executor/context-ref.js";
import type { RunEvent } from "../executor/provider.js";
import type { AgentLogger } from "../observability/agent-log.js";
import type {
  ContextResourcesSnapshot,
  InstructionTier,
} from "../prompt/index.js";
import type { BoundFeatureContext, ContextBoundSource } from "./contracts.js";
import type { TrackBackground } from "./host-ports.js";
import { createPromptDeliveryOfferLedger } from "./prompt-delivery-ledger.js";
import { createPromptDeliveryPersistenceStore } from "./prompt-delivery-store.js";

/**
 * Latest connected app and web search resources per Agent, populated by
 * activation reads (all Context kinds) and `prepareNextRun` reads for ordinary
 * Meta and `alter_ego` Contexts (`alter_ego` refreshes the tracker without
 * Skill-digest Runtime replacement; `document` Contexts do not render
 * `<context-resources>`).
 */
export interface ContextResourcesTracker {
  record(agentId: string, snapshot: ContextResourcesSnapshot): void;
  latest(agentId: string): ContextResourcesSnapshot | undefined;
  setInstructionTier(contextKey: string, tier: InstructionTier): void;
  instructionTier(contextKey: string): InstructionTier | undefined;
}

export function createContextResourcesTracker(): ContextResourcesTracker {
  const latest = new Map<string, ContextResourcesSnapshot>();
  const tiers = new Map<string, InstructionTier>();
  return {
    record(agentId, snapshot) {
      latest.set(
        agentId,
        Object.freeze({
          connectedApps: snapshot.connectedApps,
          connectedAppKeys: Object.freeze([...snapshot.connectedAppKeys]),
          connectableAppKeys: Object.freeze([...snapshot.connectableAppKeys]),
          webSearchKeyBackends: Object.freeze([
            ...snapshot.webSearchKeyBackends,
          ]),
        }),
      );
    },
    latest: (agentId) => latest.get(agentId),
    setInstructionTier: (contextKey, tier) => void tiers.set(contextKey, tier),
    instructionTier: (contextKey) => tiers.get(contextKey),
  };
}

export interface PromptDeliveryCoordinatorOptions {
  readonly readSessionRevision?: (
    ref: Readonly<ExecutionContextRef>,
  ) => string | undefined;
  readonly persistState?: (
    ref: Readonly<ExecutionContextRef>,
    state: ContextPromptDeliveryState | undefined,
    expectedSessionRevision?: string,
  ) => Promise<void>;
  /**
   * Invoked only when a completed persist still matches the active generation
   * and latest queued sequence, preventing a stale pre-clear write from
   * resurrecting watermarks in local caches.
   */
  readonly onPersisted?: (
    ref: Readonly<ExecutionContextRef>,
    state: ContextPromptDeliveryState | undefined,
  ) => void;
  readonly logger?: AgentLogger;
}

export interface PromptDeliveryContextSlot {
  attachTrackBackground(trackBackground: TrackBackground | undefined): void;
  /**
   * Claims the single lifecycle `ContextBoundSource` for this Context slot;
   * subsequent features sharing the slot receive `undefined` so `stop()` and
   * `flush()` run once per Context.
   */
  bindLifecycleSource(): ContextBoundSource | undefined;
  readonly heldUserMemorySha256: string | undefined;
  offeredUserMemorySha256(runId?: string): string | undefined;
  readonly heldContextResourcesSha256: string | undefined;
  offeredContextResourcesSha256(runId?: string): string | undefined;
  decideUserMemory(
    runId: string | undefined,
    messageId: string,
    compute: () => { readonly text: string; readonly sha256: string } | null,
  ): string | null;
  decideContextResources(
    runId: string | undefined,
    messageId: string,
    compute: () => { readonly text: string; readonly sha256: string } | null,
  ): string | null;
  discardRunInputs(runId: string, messageIds: readonly string[]): void;
  finishUserMemoryRun(runId: string, succeeded: boolean): void;
  finishContextResourcesRun(runId: string, succeeded: boolean): void;
  observeRunEvent(event: RunEvent): void;
  onCompactionCompleted(): void;
  onSessionCleared(): void;
  flush(): Promise<void>;
}

/**
 * Coordinates per-Context SHA-256 prompt delivery watermarks across features so
 * `<user-memory>` and `<context-resources>` share one serialized persistence
 * queue, coalesce terminal updates into one write, and reset atomically on
 * compaction or session clear without overwriting each other's fields.
 */
export interface PromptDeliveryCoordinator {
  forContext(context: BoundFeatureContext): PromptDeliveryContextSlot;
}

function createPromptDeliveryContextSlot(
  context: BoundFeatureContext,
  options: PromptDeliveryCoordinatorOptions,
): PromptDeliveryContextSlot {
  let heldUserMemorySha256 = context.promptDeliveryState?.userMemorySha256;
  let heldContextResourcesSha256 =
    context.promptDeliveryState?.contextResourcesSha256;
  const ledger = createPromptDeliveryOfferLedger();
  const compactionActivityIds = new Set<string>();
  let lifecycleBound = false;

  const currentSnapshot = (): ContextPromptDeliveryState | undefined => {
    if (
      heldUserMemorySha256 === undefined &&
      heldContextResourcesSha256 === undefined
    ) {
      return undefined;
    }
    return {
      ...(heldUserMemorySha256 !== undefined
        ? { userMemorySha256: heldUserMemorySha256 }
        : {}),
      ...(heldContextResourcesSha256 !== undefined
        ? { contextResourcesSha256: heldContextResourcesSha256 }
        : {}),
    };
  };

  const store = createPromptDeliveryPersistenceStore({
    ref: context.ref,
    readSnapshot: currentSnapshot,
    ...(options.readSessionRevision
      ? { readSessionRevision: options.readSessionRevision }
      : {}),
    ...(options.persistState ? { persistState: options.persistState } : {}),
    ...(options.onPersisted ? { onPersisted: options.onPersisted } : {}),
    ...(options.logger ? { logger: options.logger } : {}),
  });

  const clearForCompaction = (): void => {
    const needsPersist =
      heldUserMemorySha256 !== undefined ||
      heldContextResourcesSha256 !== undefined ||
      store.hasPendingWork();
    heldUserMemorySha256 = undefined;
    heldContextResourcesSha256 = undefined;
    ledger.clear();
    if (needsPersist) {
      store.schedule();
    }
  };

  return {
    attachTrackBackground: (trackBackground) =>
      store.attachTrackBackground(trackBackground),
    bindLifecycleSource() {
      if (lifecycleBound) return undefined;
      lifecycleBound = true;
      return {
        stop: () => store.flush(),
        flush: () => store.flush(),
      };
    },
    get heldUserMemorySha256() {
      return heldUserMemorySha256;
    },
    offeredUserMemorySha256: (runId) => ledger.offered("userMemory", runId),
    get heldContextResourcesSha256() {
      return heldContextResourcesSha256;
    },
    offeredContextResourcesSha256: (runId) =>
      ledger.offered("contextResources", runId),
    decideUserMemory: (runId, messageId, compute) =>
      ledger.decide("userMemory", runId, messageId, compute),
    decideContextResources: (runId, messageId, compute) =>
      ledger.decide("contextResources", runId, messageId, compute),
    discardRunInputs: (runId, messageIds) =>
      ledger.discardRunInputs(runId, messageIds),
    finishUserMemoryRun(runId, succeeded) {
      const promoted = ledger.finishRun("userMemory", runId, succeeded);
      if (promoted !== undefined && promoted !== heldUserMemorySha256) {
        heldUserMemorySha256 = promoted;
        store.schedule();
      }
    },
    finishContextResourcesRun(runId, succeeded) {
      const promoted = ledger.finishRun("contextResources", runId, succeeded);
      if (promoted !== undefined && promoted !== heldContextResourcesSha256) {
        heldContextResourcesSha256 = promoted;
        store.schedule();
      }
    },
    observeRunEvent(event) {
      if (
        event.type === "activity.started" &&
        event.kind === "recovery" &&
        event.title === "context_compaction"
      ) {
        compactionActivityIds.add(event.activityId);
        return;
      }
      if (
        event.type === "activity.finished" &&
        compactionActivityIds.delete(event.activityId) &&
        event.outcome === "succeeded"
      ) {
        clearForCompaction();
      }
    },
    onCompactionCompleted() {
      clearForCompaction();
    },
    onSessionCleared() {
      // ClearAgentRuntimeSession already cleared prompt_delivery_state = NULL
      // atomically in TeamHub; bump generation to discard any in-flight write
      // without issuing another request.
      store.resetGeneration();
      heldUserMemorySha256 = undefined;
      heldContextResourcesSha256 = undefined;
      ledger.clear();
      compactionActivityIds.clear();
    },
    flush: () => store.flush(),
  };
}

export function createPromptDeliveryCoordinator(
  options: PromptDeliveryCoordinatorOptions = {},
): PromptDeliveryCoordinator {
  const slots = new WeakMap<AbortSignal, PromptDeliveryContextSlot>();
  return {
    forContext(context) {
      let slot = slots.get(context.signal);
      if (!slot) {
        slot = createPromptDeliveryContextSlot(context, options);
        slots.set(context.signal, slot);
      }
      return slot;
    },
  };
}
