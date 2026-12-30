import { asError } from "@linger/service-kit";
import type {
  ContextPromptDeliveryState,
  ExecutionContextRef,
} from "../executor/context-ref.js";
import type { AgentLogger } from "../observability/agent-log.js";
import {
  createContextStateStore,
  isContextNotFoundPersistError,
  isNonRetryablePersistError,
  isSessionConflictPersistError,
  isUnsupportedRoutePersistError,
  resolveExpectedSessionRevision,
} from "./context-state-store.js";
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
  readonly onPersisted?: (
    ref: Readonly<ExecutionContextRef>,
    state: ContextPromptDeliveryState | undefined,
    version: number,
  ) => void;
  readonly logger?: AgentLogger;
}

/**
 * Serialized persistence store for a single Context's prompt delivery
 * watermarks. Layers microtask coalescing (`schedule`), older-TeamHub
 * unsupported-route degradation, and pre-compaction `confirmState` over the
 * shared `ContextStateStore` CAS queue.
 */
export interface PromptDeliveryPersistenceStore {
  attachTrackBackground(trackBackground: TrackBackground | undefined): void;
  schedule(): void;
  hasPendingWork(): boolean;
  isUnsupported(): boolean;
  resetGeneration(): void;
  confirmState(
    state: ContextPromptDeliveryState | undefined,
    version: number,
    signal?: AbortSignal,
  ): Promise<void>;
  flush(): Promise<void>;
}

function isPermanentConfirmError(error: unknown): boolean {
  return (
    isContextNotFoundPersistError(error) ||
    (!isSessionConflictPersistError(error) && isNonRetryablePersistError(error))
  );
}

export function createPromptDeliveryPersistenceStore(
  options: PromptDeliveryPersistenceStoreOptions,
): PromptDeliveryPersistenceStore {
  let persistScheduled = false;
  let confirmDrainingPendingSchedule = false;
  let unsupportedByServer = false;

  const logWarn = (event: string, error: unknown): void => {
    options.logger?.log("warn", event, {
      agentId: options.ref.agentId,
      contextKind: options.ref.kind,
      error,
    });
  };

  const handleUnsupported = (error: unknown): void => {
    unsupportedByServer = true;
    persistScheduled = false;
    base.clearDirtyPersist();
    logWarn("prompt_delivery.persist_unsupported", error);
  };

  const enqueueScheduledSnapshot = (): void => {
    if (!persistScheduled) return;
    persistScheduled = false;
    if (unsupportedByServer) return;
    const snapshot = options.readSnapshot();
    base.enqueue(
      snapshot.state,
      snapshot.version,
      resolveExpectedSessionRevision(options.readSessionRevision, options.ref),
    );
  };

  const base = createContextStateStore<ContextPromptDeliveryState>({
    ref: options.ref,
    ...(options.readSessionRevision
      ? { readSessionRevision: options.readSessionRevision }
      : {}),
    ...(options.persistState ? { persistState: options.persistState } : {}),
    skipSuperseded: true,
    beforeFlush: enqueueScheduledSnapshot,
    isExternalWorkPending: () =>
      persistScheduled || confirmDrainingPendingSchedule,
    isDisabled: () => unsupportedByServer,
    onWriteError: (error) => {
      if (!isUnsupportedRoutePersistError(error)) return false;
      handleUnsupported(error);
      return true;
    },
    logEvents: {
      failed: "prompt_delivery.persist_failed",
      backgroundFailed: "prompt_delivery.persist_background_failed",
    },
    ...(options.onPersisted
      ? {
          onPersisted: (ref, state, version, isLatest) => {
            if (isLatest) options.onPersisted?.(ref, state, version);
          },
        }
      : {}),
    ...(options.logger ? { logger: options.logger } : {}),
  });

  const schedule = (): void => {
    if (!options.persistState || unsupportedByServer) return;
    if (persistScheduled) return;
    persistScheduled = true;
    const scheduledGeneration = base.generation();
    queueMicrotask(() => {
      if (scheduledGeneration === base.generation()) enqueueScheduledSnapshot();
    });
  };

  const confirmState = async (
    state: ContextPromptDeliveryState | undefined,
    version: number,
    signal?: AbortSignal,
  ): Promise<void> => {
    signal?.throwIfAborted();
    const startGeneration = base.generation();
    const hadPendingSchedule = persistScheduled;
    persistScheduled = false;
    const restorePending = (): void => {
      if (
        startGeneration === base.generation() &&
        !unsupportedByServer &&
        (hadPendingSchedule || base.hasDirtyPersist())
      ) {
        schedule();
      }
    };
    const prevDrainingPending = confirmDrainingPendingSchedule;
    if (hadPendingSchedule) confirmDrainingPendingSchedule = true;
    try {
      await base.drainInFlight();
    } finally {
      confirmDrainingPendingSchedule = prevDrainingPending;
    }
    if (startGeneration !== base.generation()) return;
    if (signal?.aborted) {
      restorePending();
      signal.throwIfAborted();
    }
    if (!options.persistState || unsupportedByServer) {
      base.clearDirtyPersist();
      return;
    }
    const persistState = options.persistState;
    const expectedRevision = resolveExpectedSessionRevision(
      options.readSessionRevision,
      options.ref,
    );
    let confirmError: unknown;
    let succeeded = false;
    await base.runExclusiveWrite(async (sequence) => {
      try {
        if (startGeneration !== base.generation() || unsupportedByServer) {
          succeeded = true;
          return;
        }
        await (signal !== undefined
          ? persistState(options.ref, state, expectedRevision, signal)
          : persistState(options.ref, state, expectedRevision));
        if (startGeneration === base.generation() && !unsupportedByServer) {
          if (base.isLatestSequence(sequence) && !persistScheduled) {
            options.onPersisted?.(options.ref, state, version);
          }
          base.clearDirtyPersist();
          succeeded = true;
        }
      } catch (error: unknown) {
        if (isUnsupportedRoutePersistError(error)) {
          handleUnsupported(error);
          succeeded = true;
          return;
        }
        if (isPermanentConfirmError(error)) {
          if (
            isContextNotFoundPersistError(error) ||
            !base.hasDirtyConflict()
          ) {
            base.clearDirtyPersist();
          }
        }
        confirmError = error;
        logWarn("prompt_delivery.confirm_state_failed", error);
      }
    });
    if (!succeeded && confirmError !== undefined) {
      if (!isPermanentConfirmError(confirmError)) restorePending();
      throw asError(confirmError);
    }
  };

  return {
    attachTrackBackground: base.attachTrackBackground,
    schedule,
    hasPendingWork: () => base.hasDirtyPersist() || persistScheduled,
    isUnsupported: () => unsupportedByServer,
    resetGeneration() {
      base.resetGeneration();
      persistScheduled = false;
    },
    confirmState,
    flush: base.flush,
  };
}
