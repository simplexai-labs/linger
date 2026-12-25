import {
  encodeExecutionContextRef,
  type ContextPromptDeliveryState,
  type ExecutionContextRef,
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
    signal?: AbortSignal,
  ) => Promise<void>;
  /**
   * Invoked immediately whenever compaction or an ambiguous Run failure
   * invalidates previously confirmed watermarks, before HTTP persistence
   * completes, so local Context caches drop stale hashes at once.
   */
  readonly onInvalidated?: (
    ref: Readonly<ExecutionContextRef>,
    state: ContextPromptDeliveryState | undefined,
  ) => void;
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
  readonly userMemoryResendRequired: boolean;
  offeredUserMemorySha256(runId?: string): string | undefined;
  isUserMemoryOfferedUncertain(runId?: string): boolean;
  readonly heldContextResourcesSha256: string | undefined;
  readonly contextResourcesResendRequired: boolean;
  offeredContextResourcesSha256(runId?: string): string | undefined;
  isContextResourcesOfferedUncertain(runId?: string): boolean;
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
  markRunInputsUncertain(runId: string, messageIds: readonly string[]): void;
  finishUserMemoryRun(runId: string, succeeded: boolean): void;
  finishContextResourcesRun(runId: string, succeeded: boolean): void;
  observeRunEvent(event: RunEvent): void;
  prepareForCompaction(signal?: AbortSignal): Promise<void>;
  onCompactionCompleted(): void;
  onSessionCleared(): void;
  flush(): Promise<void>;
}

/**
 * Coordinates per-Context SHA-256 prompt delivery watermarks across features so
 * `<user-memory>` and `<context-resources>` share one serialized persistence
 * queue, coalesce terminal updates into one write, retain unpersisted
 * invalidations across teardown/rebind during transient outages, and reset
 * atomically on compaction or session clear without overwriting each other's
 * fields.
 */
export interface PromptDeliveryCoordinator {
  forContext(context: BoundFeatureContext): PromptDeliveryContextSlot;
}

interface PendingInvalidationEntry {
  readonly clearAll: boolean;
  readonly userMemoryResendRequired: boolean;
  readonly contextResourcesResendRequired: boolean;
  readonly version: number;
  readonly expectedSessionRevision?: string;
}

interface PendingInvalidationPatch {
  readonly clearAll?: boolean;
  readonly userMemoryResendRequired?: boolean;
  readonly contextResourcesResendRequired?: boolean;
  readonly expectedSessionRevision?: string;
}

interface PendingInvalidationRegistry {
  nextVersion(): number;
  get(contextKey: string): PendingInvalidationEntry | undefined;
  has(contextKey: string): boolean;
  merge(contextKey: string, patch: PendingInvalidationPatch): number;
  delete(contextKey: string): void;
  deleteIfNotNewer(contextKey: string, version: number): void;
}

function isObsoletePendingInvalidation(
  currentSessionRevision: string | undefined,
  capturedSessionRevision: string | undefined,
): boolean {
  if (
    currentSessionRevision === undefined ||
    capturedSessionRevision === undefined ||
    capturedSessionRevision === "0"
  ) {
    return false;
  }
  if (currentSessionRevision === "0") {
    return true;
  }
  try {
    return BigInt(currentSessionRevision) < BigInt(capturedSessionRevision);
  } catch {
    return false;
  }
}

function createPendingInvalidationRegistry(): PendingInvalidationRegistry {
  const entries = new Map<string, PendingInvalidationEntry>();
  let versionCounter = 0;
  return {
    nextVersion: () => ++versionCounter,
    get: (contextKey) => entries.get(contextKey),
    has: (contextKey) => entries.has(contextKey),
    merge(contextKey, patch) {
      const version = ++versionCounter;
      const existing = entries.get(contextKey);
      const effectiveRevision =
        patch.expectedSessionRevision ?? existing?.expectedSessionRevision;
      const clearAll =
        patch.clearAll === true ? true : (existing?.clearAll ?? false);
      const userMemoryResendRequired =
        patch.clearAll === true
          ? false
          : (existing?.userMemoryResendRequired ?? false) ||
            patch.userMemoryResendRequired === true;
      const contextResourcesResendRequired =
        patch.clearAll === true
          ? false
          : (existing?.contextResourcesResendRequired ?? false) ||
            patch.contextResourcesResendRequired === true;
      entries.set(contextKey, {
        clearAll,
        userMemoryResendRequired,
        contextResourcesResendRequired,
        version,
        ...(effectiveRevision !== undefined
          ? { expectedSessionRevision: effectiveRevision }
          : {}),
      });
      return version;
    },
    delete(contextKey) {
      entries.delete(contextKey);
    },
    deleteIfNotNewer(contextKey, version) {
      const current = entries.get(contextKey);
      if (current && current.version <= version) {
        entries.delete(contextKey);
      }
    },
  };
}

function createPromptDeliveryContextSlot(
  context: BoundFeatureContext,
  options: PromptDeliveryCoordinatorOptions,
  pendingInvalidations: PendingInvalidationRegistry,
): PromptDeliveryContextSlot {
  const contextKey = encodeExecutionContextRef(context.ref);
  const currentSessionRevision = options.readSessionRevision?.(context.ref);
  let pendingInvalidation = pendingInvalidations.get(contextKey);
  if (
    pendingInvalidation !== undefined &&
    isObsoletePendingInvalidation(
      currentSessionRevision,
      pendingInvalidation.expectedSessionRevision,
    )
  ) {
    // Session was cleared externally while unbound; drop the obsolete
    // invalidation instead of stamping stale state onto the fresh session.
    pendingInvalidations.delete(contextKey);
    pendingInvalidation = undefined;
  }
  const baseState = pendingInvalidation?.clearAll
    ? undefined
    : context.promptDeliveryState;
  let userMemoryResendRequired =
    pendingInvalidation?.userMemoryResendRequired === true ||
    baseState?.userMemoryResendRequired === true;
  let contextResourcesResendRequired =
    pendingInvalidation?.contextResourcesResendRequired === true ||
    baseState?.contextResourcesResendRequired === true;
  let heldUserMemorySha256 = userMemoryResendRequired
    ? undefined
    : baseState?.userMemorySha256;
  let heldContextResourcesSha256 = contextResourcesResendRequired
    ? undefined
    : baseState?.contextResourcesSha256;
  let slotVersion = pendingInvalidation?.version ?? 0;
  const ledger = createPromptDeliveryOfferLedger();
  const compactionActivityIds = new Set<string>();
  let lifecycleBound = false;
  let activePrepareCompaction: Promise<void> | null = null;

  const currentSnapshot = (): ContextPromptDeliveryState | undefined => {
    if (
      heldUserMemorySha256 === undefined &&
      heldContextResourcesSha256 === undefined &&
      !userMemoryResendRequired &&
      !contextResourcesResendRequired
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
      ...(userMemoryResendRequired ? { userMemoryResendRequired: true } : {}),
      ...(contextResourcesResendRequired
        ? { contextResourcesResendRequired: true }
        : {}),
    };
  };

  const store = createPromptDeliveryPersistenceStore({
    ref: context.ref,
    readSnapshot: () => ({
      state: currentSnapshot(),
      version: slotVersion,
    }),
    ...(options.readSessionRevision
      ? { readSessionRevision: options.readSessionRevision }
      : {}),
    ...(options.persistState ? { persistState: options.persistState } : {}),
    onPersisted: (ref, persistedState, persistedVersion) => {
      pendingInvalidations.deleteIfNotNewer(contextKey, persistedVersion);
      if (persistedVersion === slotVersion) {
        options.onPersisted?.(ref, persistedState);
      }
    },
    onPersistenceAbandoned: (_ref, abandonedVersion) => {
      pendingInvalidations.deleteIfNotNewer(contextKey, abandonedVersion);
    },
    ...(options.logger ? { logger: options.logger } : {}),
  });

  const canPersist = (): boolean =>
    Boolean(options.persistState) && !store.isUnsupported();

  if (pendingInvalidation !== undefined) {
    slotVersion = pendingInvalidations.merge(contextKey, {
      ...(currentSessionRevision !== undefined
        ? { expectedSessionRevision: currentSessionRevision }
        : {}),
    });
    const hydrated = currentSnapshot();
    options.onInvalidated?.(context.ref, hydrated);
    store.schedule(
      pendingInvalidations.get(contextKey)?.expectedSessionRevision,
    );
  }

  const clearForCompaction = (): void => {
    const needsPersist =
      heldUserMemorySha256 !== undefined ||
      heldContextResourcesSha256 !== undefined ||
      userMemoryResendRequired ||
      contextResourcesResendRequired ||
      store.hasPendingWork() ||
      pendingInvalidations.has(contextKey);
    heldUserMemorySha256 = undefined;
    heldContextResourcesSha256 = undefined;
    userMemoryResendRequired = false;
    contextResourcesResendRequired = false;
    ledger.clear();
    if (needsPersist && canPersist()) {
      const liveRevision = options.readSessionRevision?.(context.ref);
      slotVersion = pendingInvalidations.merge(contextKey, {
        clearAll: true,
        ...(liveRevision !== undefined
          ? { expectedSessionRevision: liveRevision }
          : {}),
      });
      options.onInvalidated?.(context.ref, undefined);
      store.schedule(
        pendingInvalidations.get(contextKey)?.expectedSessionRevision,
      );
    } else {
      slotVersion = pendingInvalidations.nextVersion();
      if (needsPersist) {
        pendingInvalidations.delete(contextKey);
        options.onInvalidated?.(context.ref, undefined);
      }
    }
  };

  const prepareForCompaction = (signal?: AbortSignal): Promise<void> => {
    if (activePrepareCompaction) return activePrepareCompaction;
    const needsConfirm =
      heldUserMemorySha256 !== undefined ||
      heldContextResourcesSha256 !== undefined ||
      store.hasPendingWork() ||
      pendingInvalidations.has(contextKey);
    if (!needsConfirm) {
      return Promise.resolve();
    }
    const markUserMemoryResend =
      heldUserMemorySha256 !== undefined || userMemoryResendRequired;
    const markContextResourcesResend =
      heldContextResourcesSha256 !== undefined ||
      contextResourcesResendRequired;
    const preCompactState: ContextPromptDeliveryState | undefined =
      markUserMemoryResend || markContextResourcesResend
        ? {
            ...(markUserMemoryResend ? { userMemoryResendRequired: true } : {}),
            ...(markContextResourcesResend
              ? { contextResourcesResendRequired: true }
              : {}),
          }
        : undefined;
    const startSlotVersion = slotVersion;
    const pending = (async () => {
      await store.confirmState(preCompactState, startSlotVersion, signal);
      if (slotVersion !== startSlotVersion) {
        return;
      }
      heldUserMemorySha256 = undefined;
      heldContextResourcesSha256 = undefined;
      userMemoryResendRequired = markUserMemoryResend;
      contextResourcesResendRequired = markContextResourcesResend;
      ledger.clear();
      slotVersion = pendingInvalidations.nextVersion();
      pendingInvalidations.deleteIfNotNewer(contextKey, slotVersion);
      options.onInvalidated?.(context.ref, currentSnapshot());
    })().finally(() => {
      if (activePrepareCompaction === pending) {
        activePrepareCompaction = null;
      }
    });
    activePrepareCompaction = pending;
    return pending;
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
    get userMemoryResendRequired() {
      return userMemoryResendRequired;
    },
    offeredUserMemorySha256: (runId) => ledger.offered("userMemory", runId),
    isUserMemoryOfferedUncertain: (runId) =>
      ledger.isOfferedUncertain("userMemory", runId),
    get heldContextResourcesSha256() {
      return heldContextResourcesSha256;
    },
    get contextResourcesResendRequired() {
      return contextResourcesResendRequired;
    },
    offeredContextResourcesSha256: (runId) =>
      ledger.offered("contextResources", runId),
    isContextResourcesOfferedUncertain: (runId) =>
      ledger.isOfferedUncertain("contextResources", runId),
    decideUserMemory: (runId, messageId, compute) =>
      ledger.decide("userMemory", runId, messageId, compute),
    decideContextResources: (runId, messageId, compute) =>
      ledger.decide("contextResources", runId, messageId, compute),
    discardRunInputs: (runId, messageIds) =>
      ledger.discardRunInputs(runId, messageIds),
    markRunInputsUncertain: (runId, messageIds) =>
      ledger.markRunInputsUncertain(runId, messageIds),
    finishUserMemoryRun(runId, succeeded) {
      const result = ledger.finishRun("userMemory", runId, succeeded);
      if (result.outcome === "promoted") {
        if (
          result.sha256 !== heldUserMemorySha256 ||
          userMemoryResendRequired
        ) {
          heldUserMemorySha256 = result.sha256;
          userMemoryResendRequired = false;
          if (canPersist()) {
            const liveRevision = options.readSessionRevision?.(context.ref);
            slotVersion = pendingInvalidations.merge(contextKey, {
              userMemoryResendRequired: true,
              ...(liveRevision !== undefined
                ? { expectedSessionRevision: liveRevision }
                : {}),
            });
            store.schedule(
              pendingInvalidations.get(contextKey)?.expectedSessionRevision,
            );
          } else {
            slotVersion = pendingInvalidations.nextVersion();
          }
        }
        return;
      }
      if (result.outcome === "ambiguous") {
        if (heldUserMemorySha256 !== undefined || !userMemoryResendRequired) {
          heldUserMemorySha256 = undefined;
          userMemoryResendRequired = true;
          if (canPersist()) {
            const liveRevision = options.readSessionRevision?.(context.ref);
            slotVersion = pendingInvalidations.merge(contextKey, {
              userMemoryResendRequired: true,
              ...(liveRevision !== undefined
                ? { expectedSessionRevision: liveRevision }
                : {}),
            });
            options.onInvalidated?.(context.ref, currentSnapshot());
            store.schedule(
              pendingInvalidations.get(contextKey)?.expectedSessionRevision,
            );
          } else {
            slotVersion = pendingInvalidations.nextVersion();
            options.onInvalidated?.(context.ref, currentSnapshot());
          }
        }
      }
    },
    finishContextResourcesRun(runId, succeeded) {
      const result = ledger.finishRun("contextResources", runId, succeeded);
      if (result.outcome === "promoted") {
        if (
          result.sha256 !== heldContextResourcesSha256 ||
          contextResourcesResendRequired
        ) {
          heldContextResourcesSha256 = result.sha256;
          contextResourcesResendRequired = false;
          if (canPersist()) {
            const liveRevision = options.readSessionRevision?.(context.ref);
            slotVersion = pendingInvalidations.merge(contextKey, {
              contextResourcesResendRequired: true,
              ...(liveRevision !== undefined
                ? { expectedSessionRevision: liveRevision }
                : {}),
            });
            store.schedule(
              pendingInvalidations.get(contextKey)?.expectedSessionRevision,
            );
          } else {
            slotVersion = pendingInvalidations.nextVersion();
          }
        }
        return;
      }
      if (result.outcome === "ambiguous") {
        if (
          heldContextResourcesSha256 !== undefined ||
          !contextResourcesResendRequired
        ) {
          heldContextResourcesSha256 = undefined;
          contextResourcesResendRequired = true;
          if (canPersist()) {
            const liveRevision = options.readSessionRevision?.(context.ref);
            slotVersion = pendingInvalidations.merge(contextKey, {
              contextResourcesResendRequired: true,
              ...(liveRevision !== undefined
                ? { expectedSessionRevision: liveRevision }
                : {}),
            });
            options.onInvalidated?.(context.ref, currentSnapshot());
            store.schedule(
              pendingInvalidations.get(contextKey)?.expectedSessionRevision,
            );
          } else {
            slotVersion = pendingInvalidations.nextVersion();
            options.onInvalidated?.(context.ref, currentSnapshot());
          }
        }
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
    prepareForCompaction,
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
      userMemoryResendRequired = false;
      contextResourcesResendRequired = false;
      ledger.clear();
      compactionActivityIds.clear();
      slotVersion = pendingInvalidations.nextVersion();
      pendingInvalidations.delete(contextKey);
      options.onInvalidated?.(context.ref, undefined);
    },
    flush: () => store.flush(),
  };
}

export function createPromptDeliveryCoordinator(
  options: PromptDeliveryCoordinatorOptions = {},
): PromptDeliveryCoordinator {
  const slots = new WeakMap<AbortSignal, PromptDeliveryContextSlot>();
  const pendingInvalidations = createPendingInvalidationRegistry();
  return {
    forContext(context) {
      let slot = slots.get(context.signal);
      if (!slot) {
        slot = createPromptDeliveryContextSlot(
          context,
          options,
          pendingInvalidations,
        );
        slots.set(context.signal, slot);
      }
      return slot;
    },
  };
}
