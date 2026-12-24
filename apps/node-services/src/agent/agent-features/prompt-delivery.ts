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

const MAX_DECIDED_ENTRIES = 256;

/**
 * Latest connected app and web search resources per Agent, populated by
 * activation and `prepareNextRun` reads without extra network round trips.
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

interface PendingPromptDeliveryPersist {
  readonly sequence: number;
  readonly generation: number;
  readonly state: ContextPromptDeliveryState | undefined;
  readonly expectedSessionRevision: string | undefined;
  readonly retryOnlyOnRevisionAdvance?: boolean;
}

interface RunOfferEntry {
  readonly messageId: string;
  readonly sha256: string;
}

interface RunOfferBucket {
  userMemory: RunOfferEntry[];
  contextResources: RunOfferEntry[];
}

function isUnsupportedPromptDeliveryError(error: unknown): boolean {
  if (!(error instanceof Error)) return false;
  const { status, code } = error as {
    readonly status?: unknown;
    readonly code?: unknown;
  };
  if (status === 405 || status === 501) return true;
  // Unmounted route on an older TeamHub returns HTTP 404 without a domain
  // NOT_FOUND code; disable further persistence attempts for this Context.
  return status === 404 && code !== "NOT_FOUND";
}

function isSessionConflictPersistError(error: unknown): boolean {
  if (!(error instanceof Error)) return false;
  const { status, code } = error as {
    readonly status?: unknown;
    readonly code?: unknown;
  };
  return status === 409 && code === "AGENT_RUNTIME_CONFLICT";
}

function isNonRetryablePersistError(error: unknown): boolean {
  return (
    error instanceof Error &&
    "retryable" in error &&
    (error as { readonly retryable?: unknown }).retryable === false
  );
}

function hasStrictlyHigherSessionRevision(
  currentRevision: string | undefined,
  previousRevision: string | undefined,
): boolean {
  if (
    currentRevision === undefined ||
    currentRevision === "0" ||
    previousRevision === undefined
  ) {
    return false;
  }
  try {
    return BigInt(currentRevision) > BigInt(previousRevision);
  } catch {
    return false;
  }
}

function setBounded(
  map: Map<string, string | null>,
  key: string,
  value: string | null,
): void {
  if (map.size >= MAX_DECIDED_ENTRIES && !map.has(key)) {
    const oldest = map.keys().next().value;
    if (oldest !== undefined) map.delete(oldest);
  }
  map.set(key, value);
}

function decidedKey(runKey: string, messageId: string): string {
  return `${runKey}\u0000${messageId}`;
}

function deleteDecidedForRun(
  map: Map<string, string | null>,
  runKey: string,
): void {
  const prefix = `${runKey}\u0000`;
  for (const key of map.keys()) {
    if (key.startsWith(prefix)) {
      map.delete(key);
    }
  }
}

function createPromptDeliveryContextSlot(
  context: BoundFeatureContext,
  options: PromptDeliveryCoordinatorOptions,
): PromptDeliveryContextSlot {
  let heldUserMemorySha256 = context.promptDeliveryState?.userMemorySha256;
  let heldContextResourcesSha256 =
    context.promptDeliveryState?.contextResourcesSha256;
  const offersByRun = new Map<string, RunOfferBucket>();
  const decidedUserMemory = new Map<string, string | null>();
  const decidedContextResources = new Map<string, string | null>();
  const compactionActivityIds = new Set<string>();

  let trackBackground: TrackBackground | undefined;
  let lifecycleBound = false;
  let activeFlush: Promise<void> | null = null;
  let generation = 0;
  let inFlightWrites = 0;
  let latestQueuedSequence = 0;
  let dirtyPersist: PendingPromptDeliveryPersist | null = null;
  let persistChain: Promise<void> = Promise.resolve();
  let persistScheduled = false;
  let unsupportedByServer = false;

  const ensureRunBucket = (runKey: string): RunOfferBucket => {
    let bucket = offersByRun.get(runKey);
    if (!bucket) {
      bucket = { userMemory: [], contextResources: [] };
      offersByRun.set(runKey, bucket);
    }
    return bucket;
  };

  const pruneRunBucket = (runKey: string): void => {
    const bucket = offersByRun.get(runKey);
    if (
      bucket &&
      bucket.userMemory.length === 0 &&
      bucket.contextResources.length === 0
    ) {
      offersByRun.delete(runKey);
    }
  };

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

  const enqueuePersist = (
    state: ContextPromptDeliveryState | undefined,
    expectedSessionRevision = options.readSessionRevision?.(context.ref),
  ): void => {
    if (!options.persistState || unsupportedByServer) return;
    const persistState = options.persistState;
    const targetGeneration = generation;
    const sequence = ++latestQueuedSequence;
    dirtyPersist = {
      sequence,
      generation: targetGeneration,
      state,
      expectedSessionRevision,
    };
    inFlightWrites += 1;
    const next = persistChain.then(async () => {
      try {
        if (targetGeneration !== generation || unsupportedByServer) {
          if (dirtyPersist?.sequence === sequence) dirtyPersist = null;
          return;
        }
        if (
          sequence < latestQueuedSequence &&
          dirtyPersist?.generation === targetGeneration
        ) {
          return;
        }
        await persistState(context.ref, state, expectedSessionRevision);
        if (targetGeneration === generation && !unsupportedByServer) {
          if (sequence === latestQueuedSequence) {
            options.onPersisted?.(context.ref, state);
          }
          if (dirtyPersist?.sequence === sequence) {
            dirtyPersist = null;
          }
        }
      } catch (error: unknown) {
        if (isUnsupportedPromptDeliveryError(error)) {
          unsupportedByServer = true;
          if (dirtyPersist?.sequence === sequence) dirtyPersist = null;
          options.logger?.log("warn", "prompt_delivery.persist_unsupported", {
            agentId: context.ref.agentId,
            contextKind: context.ref.kind,
            error,
          });
          return;
        }
        options.logger?.log("warn", "prompt_delivery.persist_failed", {
          agentId: context.ref.agentId,
          contextKind: context.ref.kind,
          error,
        });
        if (dirtyPersist?.sequence === sequence) {
          if (targetGeneration !== generation) {
            dirtyPersist = null;
          } else if (isSessionConflictPersistError(error)) {
            dirtyPersist = {
              ...dirtyPersist,
              retryOnlyOnRevisionAdvance: true,
            };
          } else if (isNonRetryablePersistError(error)) {
            dirtyPersist = null;
          }
        }
      } finally {
        inFlightWrites -= 1;
      }
    });
    persistChain = next;
    trackBackground?.(
      next,
      context.ref,
      "prompt_delivery.persist_background_failed",
    );
  };

  // Coalesce synchronous updates from both features within the same turn into
  // a single TeamHub write containing both watermarks.
  const schedulePersist = (): void => {
    if (!options.persistState || unsupportedByServer || persistScheduled) {
      return;
    }
    persistScheduled = true;
    const scheduledGeneration = generation;
    queueMicrotask(() => {
      if (!persistScheduled) return;
      persistScheduled = false;
      if (scheduledGeneration !== generation || unsupportedByServer) return;
      enqueuePersist(currentSnapshot());
    });
  };

  const clearForCompaction = (): void => {
    const needsPersist =
      heldUserMemorySha256 !== undefined ||
      heldContextResourcesSha256 !== undefined ||
      dirtyPersist !== null ||
      persistScheduled;
    heldUserMemorySha256 = undefined;
    heldContextResourcesSha256 = undefined;
    offersByRun.clear();
    decidedUserMemory.clear();
    decidedContextResources.clear();
    if (needsPersist) {
      schedulePersist();
    }
  };

  const runFlush = async (): Promise<void> => {
    for (;;) {
      if (persistScheduled) {
        persistScheduled = false;
        if (!unsupportedByServer) {
          enqueuePersist(currentSnapshot());
        }
      }
      if (inFlightWrites > 0) {
        await persistChain;
        continue;
      }
      break;
    }
    if (
      !unsupportedByServer &&
      dirtyPersist &&
      dirtyPersist.generation === generation
    ) {
      const retry = dirtyPersist;
      const currentRevision = options.readSessionRevision?.(context.ref);
      if (retry.retryOnlyOnRevisionAdvance) {
        if (
          !hasStrictlyHigherSessionRevision(
            currentRevision,
            retry.expectedSessionRevision,
          )
        ) {
          return;
        }
        enqueuePersist(retry.state, currentRevision);
      } else {
        // Keep the captured non-zero session revision if the session has since
        // cleared ("0"), so TeamHub rejects pre-clear resurrection.
        const retryRevision =
          currentRevision !== undefined &&
          !(
            currentRevision === "0" &&
            retry.expectedSessionRevision !== undefined &&
            retry.expectedSessionRevision !== "0"
          )
            ? currentRevision
            : retry.expectedSessionRevision;
        enqueuePersist(retry.state, retryRevision);
      }
      while (inFlightWrites > 0) {
        await persistChain;
      }
    }
  };

  // Single-flight flush prevents overlapping release/stop callers from
  // issuing duplicate retry writes for the same dirty snapshot.
  const flush = (): Promise<void> => {
    if (activeFlush) return activeFlush;
    const pending = runFlush().finally(() => {
      if (activeFlush === pending) activeFlush = null;
    });
    activeFlush = pending;
    return pending;
  };

  return {
    attachTrackBackground(nextTrackBackground) {
      if (nextTrackBackground && !trackBackground) {
        trackBackground = nextTrackBackground;
      }
    },
    bindLifecycleSource() {
      if (lifecycleBound) return undefined;
      lifecycleBound = true;
      return {
        stop: () => flush(),
        flush: () => flush(),
      };
    },
    get heldUserMemorySha256() {
      return heldUserMemorySha256;
    },
    offeredUserMemorySha256(runId) {
      const entries = offersByRun.get(runId ?? "")?.userMemory;
      return entries && entries.length > 0
        ? entries[entries.length - 1]!.sha256
        : undefined;
    },
    get heldContextResourcesSha256() {
      return heldContextResourcesSha256;
    },
    offeredContextResourcesSha256(runId) {
      const entries = offersByRun.get(runId ?? "")?.contextResources;
      return entries && entries.length > 0
        ? entries[entries.length - 1]!.sha256
        : undefined;
    },
    decideUserMemory(runId, messageId, compute) {
      const runKey = runId ?? "";
      const key = decidedKey(runKey, messageId);
      if (decidedUserMemory.has(key)) {
        return decidedUserMemory.get(key) ?? null;
      }
      const result = compute();
      if (result) {
        ensureRunBucket(runKey).userMemory.push({
          messageId,
          sha256: result.sha256,
        });
        setBounded(decidedUserMemory, key, result.text);
        return result.text;
      }
      setBounded(decidedUserMemory, key, null);
      return null;
    },
    decideContextResources(runId, messageId, compute) {
      const runKey = runId ?? "";
      const key = decidedKey(runKey, messageId);
      if (decidedContextResources.has(key)) {
        return decidedContextResources.get(key) ?? null;
      }
      const result = compute();
      if (result) {
        ensureRunBucket(runKey).contextResources.push({
          messageId,
          sha256: result.sha256,
        });
        setBounded(decidedContextResources, key, result.text);
        return result.text;
      }
      setBounded(decidedContextResources, key, null);
      return null;
    },
    discardRunInputs(runId, messageIds) {
      if (messageIds.length === 0) return;
      const discarded = new Set(messageIds);
      const bucket = offersByRun.get(runId);
      if (bucket) {
        bucket.userMemory = bucket.userMemory.filter(
          (entry) => !discarded.has(entry.messageId),
        );
        bucket.contextResources = bucket.contextResources.filter(
          (entry) => !discarded.has(entry.messageId),
        );
        pruneRunBucket(runId);
      }
      for (const messageId of discarded) {
        decidedUserMemory.delete(decidedKey(runId, messageId));
        decidedContextResources.delete(decidedKey(runId, messageId));
      }
    },
    finishUserMemoryRun(runId, succeeded) {
      const offerKey = offersByRun.has(runId)
        ? runId
        : offersByRun.has("")
          ? ""
          : undefined;
      deleteDecidedForRun(decidedUserMemory, runId);
      if (offerKey === undefined) {
        if (!succeeded && offersByRun.size === 0) {
          deleteDecidedForRun(decidedUserMemory, "");
        }
        return;
      }
      const bucket = offersByRun.get(offerKey)!;
      const lastOffer = bucket.userMemory[bucket.userMemory.length - 1];
      if (
        succeeded &&
        lastOffer !== undefined &&
        lastOffer.sha256 !== heldUserMemorySha256
      ) {
        heldUserMemorySha256 = lastOffer.sha256;
        schedulePersist();
      }
      bucket.userMemory = [];
      pruneRunBucket(offerKey);
      deleteDecidedForRun(decidedUserMemory, offerKey);
    },
    finishContextResourcesRun(runId, succeeded) {
      const offerKey = offersByRun.has(runId)
        ? runId
        : offersByRun.has("")
          ? ""
          : undefined;
      deleteDecidedForRun(decidedContextResources, runId);
      if (offerKey === undefined) {
        if (!succeeded && offersByRun.size === 0) {
          deleteDecidedForRun(decidedContextResources, "");
        }
        return;
      }
      const bucket = offersByRun.get(offerKey)!;
      const lastOffer =
        bucket.contextResources[bucket.contextResources.length - 1];
      if (
        succeeded &&
        lastOffer !== undefined &&
        lastOffer.sha256 !== heldContextResourcesSha256
      ) {
        heldContextResourcesSha256 = lastOffer.sha256;
        schedulePersist();
      }
      bucket.contextResources = [];
      pruneRunBucket(offerKey);
      deleteDecidedForRun(decidedContextResources, offerKey);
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
      generation += 1;
      heldUserMemorySha256 = undefined;
      heldContextResourcesSha256 = undefined;
      offersByRun.clear();
      decidedUserMemory.clear();
      decidedContextResources.clear();
      compactionActivityIds.clear();
      dirtyPersist = null;
      persistScheduled = false;
    },
    flush,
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
