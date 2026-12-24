import { asError } from "@linger/service-kit";
import type {
  ContextPromptDeliveryState,
  ExecutionContextRef,
} from "../executor/context-ref.js";
import type { AgentLogger } from "../observability/agent-log.js";
import type { TrackBackground } from "./host-ports.js";

export interface PromptDeliveryPersistSnapshot {
  readonly state: ContextPromptDeliveryState | undefined;
  readonly version: number;
}

export interface PromptDeliveryPersistenceStoreOptions {
  readonly ref: Readonly<ExecutionContextRef>;
  readonly readSnapshot: () => PromptDeliveryPersistSnapshot;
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
   * Invoked only when a completed persist still matches the active generation
   * and latest queued sequence, preventing a stale pre-clear write from
   * resurrecting watermarks in local caches.
   */
  readonly onPersisted?: (
    ref: Readonly<ExecutionContextRef>,
    state: ContextPromptDeliveryState | undefined,
    version: number,
  ) => void;
  /**
   * Invoked when persistence is permanently abandoned for this write (an older
   * TeamHub without the prompt-delivery route, or a deleted Context returning
   * `404 NOT_FOUND`), so in-process pending invalidations do not linger.
   */
  readonly onPersistenceAbandoned?: (
    ref: Readonly<ExecutionContextRef>,
    version: number,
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
  schedule(fallbackExpectedSessionRevision?: string): void;
  hasPendingWork(): boolean;
  isUnsupported(): boolean;
  resetGeneration(): void;
  /**
   * Fences and drains in-flight writes, then confirms persisting `state` in
   * TeamHub before mutating native session history (such as idle maintenance
   * compaction). Throws on transient or conflict errors so callers can abort
   * compaction; resolves on unsupported older TeamHub builds.
   */
  confirmState(
    state: ContextPromptDeliveryState | undefined,
    version: number,
    signal?: AbortSignal,
  ): Promise<void>;
  flush(): Promise<void>;
}

interface PendingPromptDeliveryPersist {
  readonly sequence: number;
  readonly generation: number;
  readonly state: ContextPromptDeliveryState | undefined;
  readonly version: number;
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

function isContextNotFoundPersistError(error: unknown): boolean {
  if (!(error instanceof Error)) return false;
  const { status, code } = error as {
    readonly status?: unknown;
    readonly code?: unknown;
  };
  return status === 404 && code === "NOT_FOUND";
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
  let scheduledFallbackRevision: string | undefined;
  let unsupportedByServer = false;

  const resolveExpectedSessionRevision = (
    fallback?: string,
  ): string | undefined => {
    const currentRevision = options.readSessionRevision?.(options.ref);
    if (
      currentRevision !== undefined &&
      !(currentRevision === "0" && fallback !== undefined && fallback !== "0")
    ) {
      return currentRevision;
    }
    return fallback ?? currentRevision;
  };

  const enqueuePersist = (
    snapshot: PromptDeliveryPersistSnapshot,
    expectedSessionRevision = options.readSessionRevision?.(options.ref),
  ): void => {
    if (!options.persistState || unsupportedByServer) return;
    const persistState = options.persistState;
    const targetGeneration = generation;
    const sequence = ++latestQueuedSequence;
    const { state, version } = snapshot;
    dirtyPersist = {
      sequence,
      generation: targetGeneration,
      state,
      version,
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
          if (sequence === latestQueuedSequence && !persistScheduled) {
            options.onPersisted?.(options.ref, state, version);
          }
          if (dirtyPersist?.sequence === sequence) {
            dirtyPersist = null;
          }
        }
      } catch (error: unknown) {
        if (isUnsupportedPromptDeliveryError(error)) {
          unsupportedByServer = true;
          dirtyPersist = null;
          persistScheduled = false;
          scheduledFallbackRevision = undefined;
          if (targetGeneration === generation) {
            options.onPersistenceAbandoned?.(
              options.ref,
              Math.max(version, options.readSnapshot().version),
            );
          }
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
        if (isContextNotFoundPersistError(error)) {
          if (dirtyPersist?.sequence === sequence) {
            dirtyPersist = null;
          }
          if (targetGeneration === generation) {
            options.onPersistenceAbandoned?.(options.ref, version);
          }
        } else if (dirtyPersist?.sequence === sequence) {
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
  const schedule = (fallbackExpectedSessionRevision?: string): void => {
    if (!options.persistState || unsupportedByServer) {
      return;
    }
    if (fallbackExpectedSessionRevision !== undefined) {
      scheduledFallbackRevision = fallbackExpectedSessionRevision;
    }
    if (persistScheduled) {
      return;
    }
    persistScheduled = true;
    const scheduledGeneration = generation;
    queueMicrotask(() => {
      if (scheduledGeneration !== generation) return;
      if (!persistScheduled) return;
      persistScheduled = false;
      const fallback = scheduledFallbackRevision;
      scheduledFallbackRevision = undefined;
      if (unsupportedByServer) return;
      enqueuePersist(
        options.readSnapshot(),
        resolveExpectedSessionRevision(fallback),
      );
    });
  };

  const runFlush = async (): Promise<void> => {
    for (;;) {
      if (persistScheduled) {
        persistScheduled = false;
        const fallback = scheduledFallbackRevision;
        scheduledFallbackRevision = undefined;
        if (!unsupportedByServer) {
          enqueuePersist(
            options.readSnapshot(),
            resolveExpectedSessionRevision(fallback),
          );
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
        enqueuePersist(
          { state: retry.state, version: retry.version },
          currentRevision,
        );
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
        enqueuePersist(
          { state: retry.state, version: retry.version },
          retryRevision,
        );
      }
      while (inFlightWrites > 0) {
        await persistChain;
      }
    }
  };

  const confirmState = async (
    state: ContextPromptDeliveryState | undefined,
    version: number,
    signal?: AbortSignal,
  ): Promise<void> => {
    signal?.throwIfAborted();
    const startGeneration = generation;
    // Fence any in-flight write before clearing persistScheduled and draining
    // so an older write completing during drain cannot invoke onPersisted.
    const sequence = ++latestQueuedSequence;
    const hadPendingSchedule = persistScheduled;
    const savedFallbackRevision = scheduledFallbackRevision;
    persistScheduled = false;
    scheduledFallbackRevision = undefined;
    const restorePendingOnFailure = (): void => {
      if (
        startGeneration === generation &&
        !unsupportedByServer &&
        (hadPendingSchedule || dirtyPersist !== null)
      ) {
        schedule(savedFallbackRevision);
      }
    };
    while (inFlightWrites > 0) {
      await persistChain;
    }
    if (startGeneration !== generation) {
      return;
    }
    if (signal?.aborted) {
      restorePendingOnFailure();
      signal.throwIfAborted();
    }
    if (!options.persistState || unsupportedByServer) {
      dirtyPersist = null;
      return;
    }
    const persistState = options.persistState;
    const expectedSessionRevision = resolveExpectedSessionRevision(
      savedFallbackRevision,
    );
    inFlightWrites += 1;
    let confirmError: unknown;
    let succeeded = false;
    const next = persistChain.then(async () => {
      try {
        if (startGeneration !== generation || unsupportedByServer) {
          succeeded = true;
          return;
        }
        await (signal !== undefined
          ? persistState(options.ref, state, expectedSessionRevision, signal)
          : persistState(options.ref, state, expectedSessionRevision));
        if (startGeneration === generation && !unsupportedByServer) {
          if (sequence === latestQueuedSequence && !persistScheduled) {
            options.onPersisted?.(options.ref, state, version);
          }
          dirtyPersist = null;
          succeeded = true;
        }
      } catch (error: unknown) {
        if (isUnsupportedPromptDeliveryError(error)) {
          unsupportedByServer = true;
          dirtyPersist = null;
          persistScheduled = false;
          scheduledFallbackRevision = undefined;
          succeeded = true;
          if (startGeneration === generation) {
            options.onPersistenceAbandoned?.(
              options.ref,
              Math.max(version, options.readSnapshot().version),
            );
          }
          options.logger?.log("warn", "prompt_delivery.persist_unsupported", {
            agentId: options.ref.agentId,
            contextKind: options.ref.kind,
            error,
          });
          return;
        }
        if (isContextNotFoundPersistError(error)) {
          dirtyPersist = null;
          if (startGeneration === generation) {
            options.onPersistenceAbandoned?.(options.ref, version);
          }
        }
        confirmError = error;
        options.logger?.log("warn", "prompt_delivery.confirm_state_failed", {
          agentId: options.ref.agentId,
          contextKind: options.ref.kind,
          error,
        });
      } finally {
        inFlightWrites -= 1;
      }
    });
    persistChain = next;
    await next;
    if (!succeeded && confirmError !== undefined) {
      if (!isContextNotFoundPersistError(confirmError)) {
        restorePendingOnFailure();
      }
      throw asError(confirmError);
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
    isUnsupported: () => unsupportedByServer,
    resetGeneration() {
      generation += 1;
      dirtyPersist = null;
      persistScheduled = false;
      scheduledFallbackRevision = undefined;
    },
    confirmState,
    flush,
  };
}
