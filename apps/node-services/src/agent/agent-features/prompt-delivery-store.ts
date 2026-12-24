import type {
  ContextPromptDeliveryState,
  ExecutionContextRef,
} from "../executor/context-ref.js";
import type { AgentLogger } from "../observability/agent-log.js";
import type { TrackBackground } from "./host-ports.js";

export interface PromptDeliveryPersistenceStoreOptions {
  readonly ref: Readonly<ExecutionContextRef>;
  readonly readSnapshot: () => ContextPromptDeliveryState | undefined;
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

/**
 * Serialized persistence queue for a single Context's prompt delivery
 * watermarks. Coalesces synchronous turn updates into one TeamHub write,
 * fences stale writes across session clears, retries `409` conflicts once the
 * session revision advances, degrades gracefully against older TeamHub builds,
 * and single-flights overlapping `flush()` calls.
 */
export interface PromptDeliveryPersistenceStore {
  attachTrackBackground(trackBackground: TrackBackground | undefined): void;
  schedule(): void;
  hasPendingWork(): boolean;
  resetGeneration(): void;
  flush(): Promise<void>;
}

interface PendingPromptDeliveryPersist {
  readonly sequence: number;
  readonly generation: number;
  readonly state: ContextPromptDeliveryState | undefined;
  readonly expectedSessionRevision: string | undefined;
  readonly retryOnlyOnRevisionAdvance?: boolean;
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

export function createPromptDeliveryPersistenceStore(
  options: PromptDeliveryPersistenceStoreOptions,
): PromptDeliveryPersistenceStore {
  let trackBackground: TrackBackground | undefined;
  let activeFlush: Promise<void> | null = null;
  let generation = 0;
  let inFlightWrites = 0;
  let latestQueuedSequence = 0;
  let dirtyPersist: PendingPromptDeliveryPersist | null = null;
  let persistChain: Promise<void> = Promise.resolve();
  let persistScheduled = false;
  let unsupportedByServer = false;

  const enqueuePersist = (
    state: ContextPromptDeliveryState | undefined,
    expectedSessionRevision = options.readSessionRevision?.(options.ref),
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
        await persistState(options.ref, state, expectedSessionRevision);
        if (targetGeneration === generation && !unsupportedByServer) {
          if (sequence === latestQueuedSequence) {
            options.onPersisted?.(options.ref, state);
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
            agentId: options.ref.agentId,
            contextKind: options.ref.kind,
            error,
          });
          return;
        }
        options.logger?.log("warn", "prompt_delivery.persist_failed", {
          agentId: options.ref.agentId,
          contextKind: options.ref.kind,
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
      options.ref,
      "prompt_delivery.persist_background_failed",
    );
  };

  // Coalesce synchronous updates from both features within the same turn into
  // a single TeamHub write containing both watermarks.
  const schedule = (): void => {
    if (!options.persistState || unsupportedByServer || persistScheduled) {
      return;
    }
    persistScheduled = true;
    const scheduledGeneration = generation;
    queueMicrotask(() => {
      if (scheduledGeneration !== generation) return;
      if (!persistScheduled) return;
      persistScheduled = false;
      if (unsupportedByServer) return;
      enqueuePersist(options.readSnapshot());
    });
  };

  const runFlush = async (): Promise<void> => {
    for (;;) {
      if (persistScheduled) {
        persistScheduled = false;
        if (!unsupportedByServer) {
          enqueuePersist(options.readSnapshot());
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
      const currentRevision = options.readSessionRevision?.(options.ref);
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
    schedule,
    hasPendingWork: () => dirtyPersist !== null || persistScheduled,
    resetGeneration() {
      generation += 1;
      dirtyPersist = null;
      persistScheduled = false;
    },
    flush,
  };
}
