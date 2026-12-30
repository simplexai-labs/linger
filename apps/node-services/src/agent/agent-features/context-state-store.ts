import type { ExecutionContextRef } from "../executor/context-ref.js";
import type { AgentLogger } from "../observability/agent-log.js";
import type { TrackBackground } from "./host-ports.js";

export interface ContextStateStoreOptions<TState> {
  readonly ref: Readonly<ExecutionContextRef>;
  readonly readSessionRevision?: (
    ref: Readonly<ExecutionContextRef>,
  ) => string | undefined;
  readonly persistState?: (
    ref: Readonly<ExecutionContextRef>,
    state: TState | undefined,
    expectedSessionRevision?: string,
    signal?: AbortSignal,
  ) => Promise<void>;
  readonly skipSuperseded?: boolean;
  readonly beforeFlush?: () => void;
  readonly isExternalWorkPending?: () => boolean;
  readonly isDisabled?: () => boolean;
  readonly onWriteError?: (
    error: unknown,
    targetGeneration: number,
    version: number,
  ) => boolean;
  readonly logEvents: {
    readonly failed: string;
    readonly backgroundFailed: string;
  };
  readonly onPersisted?: (
    ref: Readonly<ExecutionContextRef>,
    state: TState | undefined,
    version: number,
    isLatest: boolean,
  ) => void;
  readonly logger?: AgentLogger;
}

/**
 * Shared serialized CAS persistence queue for per-Context durable JSON state
 * (`compaction_state` and `prompt_delivery_state`). Serializes writes, fences
 * stale writes across generation resets, retries `409 AGENT_RUNTIME_CONFLICT`
 * once `session_revision` advances, abandons permanent 4xx/`CONTEXT_TERMINAL`
 * failures, and single-flights `flush()`.
 */
export interface ContextStateStore<TState> {
  attachTrackBackground(trackBackground: TrackBackground | undefined): void;
  enqueue(
    state: TState | undefined,
    version?: number,
    expectedSessionRevision?: string,
  ): void;
  flush(): Promise<void>;
  drainInFlight(): Promise<void>;
  runExclusiveWrite(work: (sequence: number) => Promise<void>): Promise<void>;
  generation(): number;
  isLatestSequence(sequence: number): boolean;
  hasPendingWork(): boolean;
  hasDirtyPersist(): boolean;
  hasDirtyConflict(): boolean;
  clearDirtyPersist(): void;
  hasInFlightWrites(): boolean;
  resetGeneration(): void;
}

interface PendingContextStatePersist<TState> {
  readonly sequence: number;
  readonly generation: number;
  readonly state: TState | undefined;
  readonly version: number;
  readonly expectedSessionRevision: string | undefined;
  readonly retryOnlyOnRevisionAdvance?: boolean;
}

interface PersistErrorFields {
  readonly status?: unknown;
  readonly code?: unknown;
  readonly retryable?: unknown;
}

function errorFields(error: unknown): PersistErrorFields | undefined {
  return error instanceof Error ? (error as PersistErrorFields) : undefined;
}

export function isUnsupportedRoutePersistError(error: unknown): boolean {
  const fields = errorFields(error);
  if (!fields) return false;
  if (fields.status === 405 || fields.status === 501) return true;
  return fields.status === 404 && fields.code !== "NOT_FOUND";
}

export function isContextNotFoundPersistError(error: unknown): boolean {
  const fields = errorFields(error);
  return fields?.status === 404 && fields.code === "NOT_FOUND";
}

export function isSessionConflictPersistError(error: unknown): boolean {
  const fields = errorFields(error);
  return fields?.status === 409 && fields.code === "AGENT_RUNTIME_CONFLICT";
}

export function isNonRetryablePersistError(error: unknown): boolean {
  return errorFields(error)?.retryable === false;
}

export function hasStrictlyHigherSessionRevision(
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

/**
 * Keep a captured non-zero session revision if the session has since cleared
 * ("0"), so TeamHub rejects pre-clear resurrection instead of writing under "0".
 */
export function resolveExpectedSessionRevision(
  readSessionRevision:
    | ((ref: Readonly<ExecutionContextRef>) => string | undefined)
    | undefined,
  ref: Readonly<ExecutionContextRef>,
  fallback?: string,
): string | undefined {
  const currentRevision = readSessionRevision?.(ref);
  if (
    currentRevision !== undefined &&
    !(currentRevision === "0" && fallback !== undefined && fallback !== "0")
  ) {
    return currentRevision;
  }
  return fallback ?? currentRevision;
}

function selectFlushRetryRevision<TState>(
  retry: PendingContextStatePersist<TState>,
  readSessionRevision:
    | ((ref: Readonly<ExecutionContextRef>) => string | undefined)
    | undefined,
  ref: Readonly<ExecutionContextRef>,
): { readonly shouldRetry: boolean; readonly revision: string | undefined } {
  if (retry.retryOnlyOnRevisionAdvance) {
    const current = readSessionRevision?.(ref);
    return hasStrictlyHigherSessionRevision(
      current,
      retry.expectedSessionRevision,
    )
      ? { shouldRetry: true, revision: current }
      : { shouldRetry: false, revision: undefined };
  }
  return {
    shouldRetry: true,
    revision: resolveExpectedSessionRevision(
      readSessionRevision,
      ref,
      retry.expectedSessionRevision,
    ),
  };
}

export function createContextStateStore<TState>(
  options: ContextStateStoreOptions<TState>,
): ContextStateStore<TState> {
  const skipSuperseded = options.skipSuperseded === true;
  let trackBackground: TrackBackground | undefined;
  let activeFlush: Promise<void> | null = null;
  let generation = 0;
  let inFlightWrites = 0;
  let latestQueuedSequence = 0;
  let dirtyPersist: PendingContextStatePersist<TState> | null = null;
  let persistChain: Promise<void> = Promise.resolve();

  const isDisabled = (): boolean => options.isDisabled?.() === true;

  const retryConflictIfAdvanced = (): void => {
    if (
      isDisabled() ||
      options.isExternalWorkPending?.() === true ||
      inFlightWrites > 0 ||
      dirtyPersist?.retryOnlyOnRevisionAdvance !== true ||
      dirtyPersist.generation !== generation
    ) {
      return;
    }
    const current = options.readSessionRevision?.(options.ref);
    if (
      hasStrictlyHigherSessionRevision(
        current,
        dirtyPersist.expectedSessionRevision,
      )
    ) {
      enqueue(dirtyPersist.state, dirtyPersist.version, current);
    }
  };

  const enqueue = (
    state: TState | undefined,
    version = 0,
    expectedSessionRevision = options.readSessionRevision?.(options.ref),
  ): void => {
    if (!options.persistState || isDisabled()) return;
    const persistState = options.persistState;
    const targetGeneration = generation;
    const sequence = ++latestQueuedSequence;
    dirtyPersist = {
      sequence,
      generation: targetGeneration,
      state,
      version,
      expectedSessionRevision,
    };
    inFlightWrites += 1;
    const next = persistChain.then(async () => {
      let checkRevisionRetry = false;
      try {
        if (targetGeneration !== generation || isDisabled()) {
          if (dirtyPersist?.sequence === sequence) dirtyPersist = null;
          return;
        }
        if (
          skipSuperseded &&
          sequence < latestQueuedSequence &&
          dirtyPersist?.generation === targetGeneration
        ) {
          return;
        }
        await persistState(options.ref, state, expectedSessionRevision);
        if (targetGeneration === generation && !isDisabled()) {
          options.onPersisted?.(
            options.ref,
            state,
            version,
            sequence === latestQueuedSequence &&
              options.isExternalWorkPending?.() !== true,
          );
          if (dirtyPersist?.sequence === sequence) dirtyPersist = null;
        }
      } catch (error: unknown) {
        if (options.onWriteError?.(error, targetGeneration, version)) return;
        options.logger?.log("warn", options.logEvents.failed, {
          agentId: options.ref.agentId,
          contextKind: options.ref.kind,
          error,
        });
        const isCurrentDirty = dirtyPersist?.sequence === sequence;
        if (isCurrentDirty && targetGeneration !== generation) {
          dirtyPersist = null;
        } else if (isSessionConflictPersistError(error)) {
          if (isCurrentDirty) {
            dirtyPersist = {
              ...dirtyPersist!,
              retryOnlyOnRevisionAdvance: true,
            };
            checkRevisionRetry = true;
          }
        } else if (
          isContextNotFoundPersistError(error) ||
          isNonRetryablePersistError(error)
        ) {
          if (isCurrentDirty) dirtyPersist = null;
        }
      } finally {
        inFlightWrites -= 1;
        if (checkRevisionRetry) queueMicrotask(retryConflictIfAdvanced);
      }
    });
    persistChain = next;
    trackBackground?.(next, options.ref, options.logEvents.backgroundFailed);
  };

  const drainInFlight = async (): Promise<void> => {
    while (inFlightWrites > 0) await persistChain;
  };

  const runFlush = async (): Promise<void> => {
    for (;;) {
      options.beforeFlush?.();
      if (inFlightWrites > 0) {
        await persistChain;
        continue;
      }
      break;
    }
    if (!isDisabled() && dirtyPersist?.generation === generation) {
      const retry = dirtyPersist;
      const decision = selectFlushRetryRevision(
        retry,
        options.readSessionRevision,
        options.ref,
      );
      if (!decision.shouldRetry) return;
      enqueue(retry.state, retry.version, decision.revision);
      await drainInFlight();
    }
  };

  return {
    attachTrackBackground(nextTrackBackground) {
      if (nextTrackBackground && !trackBackground) {
        trackBackground = nextTrackBackground;
      }
    },
    enqueue,
    flush(): Promise<void> {
      if (activeFlush) return activeFlush;
      const pending = runFlush().finally(() => {
        if (activeFlush === pending) activeFlush = null;
      });
      activeFlush = pending;
      return pending;
    },
    drainInFlight,
    async runExclusiveWrite(work) {
      const sequence = ++latestQueuedSequence;
      inFlightWrites += 1;
      const next = persistChain.then(async () => {
        try {
          await work(sequence);
        } finally {
          inFlightWrites -= 1;
        }
      });
      persistChain = next;
      await next;
    },
    generation: () => generation,
    isLatestSequence: (sequence) => sequence === latestQueuedSequence,
    hasPendingWork: () =>
      dirtyPersist !== null || options.isExternalWorkPending?.() === true,
    hasDirtyPersist: () => dirtyPersist !== null,
    hasDirtyConflict: () => dirtyPersist?.retryOnlyOnRevisionAdvance === true,
    clearDirtyPersist: () => {
      dirtyPersist = null;
    },
    hasInFlightWrites: () => inFlightWrites > 0,
    resetGeneration() {
      generation += 1;
      dirtyPersist = null;
    },
  };
}
