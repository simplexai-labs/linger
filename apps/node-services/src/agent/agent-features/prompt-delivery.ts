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
import {
  createPromptDeliveryOfferLedger,
  type PromptDeliveryChannel,
  type PromptDeliveryRunOutcome,
} from "./prompt-delivery-ledger.js";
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
  readonly readLastClaimedRunId?: (
    ref: Readonly<ExecutionContextRef>,
  ) => string | undefined;
  readonly persistState?: (
    ref: Readonly<ExecutionContextRef>,
    state: ContextPromptDeliveryState | undefined,
    expectedSessionRevision?: string,
    signal?: AbortSignal,
  ) => Promise<void>;
  /**
   * Invoked immediately whenever compaction, an ambiguous Run failure, or
   * unconfirmed-coverage hydration invalidates previously confirmed
   * watermarks, before HTTP persistence completes, so local Context caches
   * drop stale hashes at once. Always omits `confirmedRunId`; only
   * `onPersisted` proves durable coverage.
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
  finishUserMemoryRun(
    runId: string,
    succeeded: boolean,
    markConfirmed?: boolean,
  ): void;
  finishContextResourcesRun(
    runId: string,
    succeeded: boolean,
    markConfirmed?: boolean,
  ): void;
  observeRunEvent(event: RunEvent): void;
  prepareForCompaction(signal?: AbortSignal): Promise<void>;
  onCompactionCompleted(): void;
  onSessionCleared(): void;
  flush(): Promise<void>;
}

/**
 * Coordinates per-Context SHA-256 prompt delivery watermarks across features so
 * `<user-memory>` and `<context-resources>` share one serialized persistence
 * queue, coalesce terminal updates into one write, prove durable coverage
 * against `lastClaimedRunId` on resume, keep `*_resend_required` across
 * compaction (because Pi retains recent turns), and reset to `absent`/`NULL`
 * only on session clear.
 */
export interface PromptDeliveryCoordinator {
  forContext(context: BoundFeatureContext): PromptDeliveryContextSlot;
}

interface HydratedSlotState {
  heldUserMemorySha256: string | undefined;
  heldContextResourcesSha256: string | undefined;
  userMemoryResendRequired: boolean;
  contextResourcesResendRequired: boolean;
  confirmedRunId: string | undefined;
  slotVersion: number;
  readonly conservativeResendApplied: boolean;
}

function hydrateSlotState(
  context: BoundFeatureContext,
  sessionRevision?: string,
): HydratedSlotState {
  // session_revision === "0" proves PostgreSQL has session IS NULL, so the
  // next activation starts a fresh empty native session even if a prior Run
  // was claimed before any session checkpoint succeeded.
  if (sessionRevision === "0") {
    return {
      heldUserMemorySha256: undefined,
      heldContextResourcesSha256: undefined,
      userMemoryResendRequired: false,
      contextResourcesResendRequired: false,
      confirmedRunId: undefined,
      slotVersion: 0,
      conservativeResendApplied: false,
    };
  }
  const supportsUserMemory = context.identity.agentType === "anotherme";
  const supportsContextResources = context.ref.kind !== "document";
  const baseState = context.promptDeliveryState;
  const lastClaimedRunId =
    context.lastClaimedRunId !== undefined &&
    context.lastClaimedRunId.length > 0
      ? context.lastClaimedRunId
      : undefined;
  const hasConfirmedHash =
    baseState?.userMemorySha256 !== undefined ||
    baseState?.contextResourcesSha256 !== undefined;
  const coverageProven =
    lastClaimedRunId !== undefined &&
    baseState?.confirmedRunId !== undefined &&
    baseState.confirmedRunId === lastClaimedRunId;
  const needsConservativeResend =
    (supportsUserMemory || supportsContextResources) &&
    ((lastClaimedRunId !== undefined && !coverageProven) ||
      (hasConfirmedHash && !coverageProven));
  if (needsConservativeResend) {
    return {
      heldUserMemorySha256: undefined,
      heldContextResourcesSha256: undefined,
      userMemoryResendRequired: supportsUserMemory,
      contextResourcesResendRequired: supportsContextResources,
      confirmedRunId: undefined,
      slotVersion: 0,
      conservativeResendApplied: true,
    };
  }
  const userMemoryResendRequired = baseState?.userMemoryResendRequired === true;
  const contextResourcesResendRequired =
    baseState?.contextResourcesResendRequired === true;
  return {
    heldUserMemorySha256: userMemoryResendRequired
      ? undefined
      : baseState?.userMemorySha256,
    heldContextResourcesSha256: contextResourcesResendRequired
      ? undefined
      : baseState?.contextResourcesSha256,
    userMemoryResendRequired,
    contextResourcesResendRequired,
    confirmedRunId:
      baseState?.confirmedRunId !== undefined &&
      baseState.confirmedRunId.length > 0
        ? baseState.confirmedRunId
        : undefined,
    slotVersion: 0,
    conservativeResendApplied: false,
  };
}

function buildPromptDeliverySnapshot(
  slotState: Pick<
    HydratedSlotState,
    | "heldUserMemorySha256"
    | "heldContextResourcesSha256"
    | "userMemoryResendRequired"
    | "contextResourcesResendRequired"
    | "confirmedRunId"
  >,
): ContextPromptDeliveryState | undefined {
  if (
    slotState.heldUserMemorySha256 === undefined &&
    slotState.heldContextResourcesSha256 === undefined &&
    !slotState.userMemoryResendRequired &&
    !slotState.contextResourcesResendRequired &&
    slotState.confirmedRunId === undefined
  ) {
    return undefined;
  }
  return {
    ...(slotState.heldUserMemorySha256 !== undefined
      ? { userMemorySha256: slotState.heldUserMemorySha256 }
      : {}),
    ...(slotState.heldContextResourcesSha256 !== undefined
      ? { contextResourcesSha256: slotState.heldContextResourcesSha256 }
      : {}),
    ...(slotState.userMemoryResendRequired
      ? { userMemoryResendRequired: true }
      : {}),
    ...(slotState.contextResourcesResendRequired
      ? { contextResourcesResendRequired: true }
      : {}),
    ...(slotState.confirmedRunId !== undefined
      ? { confirmedRunId: slotState.confirmedRunId }
      : {}),
  };
}

function buildInvalidationSnapshot(
  slotState: Pick<
    HydratedSlotState,
    | "heldUserMemorySha256"
    | "heldContextResourcesSha256"
    | "userMemoryResendRequired"
    | "contextResourcesResendRequired"
  >,
): ContextPromptDeliveryState | undefined {
  return buildPromptDeliverySnapshot({
    ...slotState,
    confirmedRunId: undefined,
  });
}

function applyUncertainCompaction(slotState: HydratedSlotState): boolean {
  const changedUserMemory = slotState.heldUserMemorySha256 !== undefined;
  const changedContextResources =
    slotState.heldContextResourcesSha256 !== undefined;
  if (!changedUserMemory && !changedContextResources) return false;
  if (changedUserMemory) {
    slotState.heldUserMemorySha256 = undefined;
    slotState.userMemoryResendRequired = true;
  }
  if (changedContextResources) {
    slotState.heldContextResourcesSha256 = undefined;
    slotState.contextResourcesResendRequired = true;
  }
  return true;
}

function applyChannelRunOutcome(
  slotState: HydratedSlotState,
  channel: PromptDeliveryChannel,
  result: PromptDeliveryRunOutcome,
): { readonly notifyInvalidated: boolean } | null {
  const isMemory = channel === "userMemory";
  const held = isMemory
    ? slotState.heldUserMemorySha256
    : slotState.heldContextResourcesSha256;
  const resendRequired = isMemory
    ? slotState.userMemoryResendRequired
    : slotState.contextResourcesResendRequired;
  const setChannel = (
    nextHeld: string | undefined,
    nextResend: boolean,
  ): void => {
    if (isMemory) {
      slotState.heldUserMemorySha256 = nextHeld;
      slotState.userMemoryResendRequired = nextResend;
    } else {
      slotState.heldContextResourcesSha256 = nextHeld;
      slotState.contextResourcesResendRequired = nextResend;
    }
  };

  if (result.outcome === "promoted") {
    if (result.sha256 === held && !resendRequired) return null;
    setChannel(result.sha256, false);
    return { notifyInvalidated: false };
  }
  if (
    result.outcome === "ambiguous" &&
    (held !== undefined || !resendRequired)
  ) {
    setChannel(undefined, true);
    return { notifyInvalidated: true };
  }
  return null;
}

function createPromptDeliveryContextSlot(
  context: BoundFeatureContext,
  options: PromptDeliveryCoordinatorOptions,
): PromptDeliveryContextSlot {
  const supportsUserMemory = context.identity.agentType === "anotherme";
  const supportsContextResources = context.ref.kind !== "document";
  const slotState = hydrateSlotState(
    context,
    options.readSessionRevision?.(context.ref),
  );
  const ledger = createPromptDeliveryOfferLedger();
  const compactionActivityIds = new Set<string>();
  let lifecycleBound = false;
  let activePrepareCompaction: Promise<void> | null = null;

  const currentSnapshot = (): ContextPromptDeliveryState | undefined =>
    buildPromptDeliverySnapshot(slotState);

  const store = createPromptDeliveryPersistenceStore({
    ref: context.ref,
    readSnapshot: () => ({
      state: currentSnapshot(),
      version: slotState.slotVersion,
    }),
    ...(options.readSessionRevision
      ? { readSessionRevision: options.readSessionRevision }
      : {}),
    ...(options.persistState ? { persistState: options.persistState } : {}),
    onPersisted: (ref, persistedState, persistedVersion) => {
      if (persistedVersion === slotState.slotVersion) {
        options.onPersisted?.(ref, persistedState);
      }
    },
    ...(options.logger ? { logger: options.logger } : {}),
  });

  const canPersist = (): boolean =>
    Boolean(options.persistState) && !store.isUnsupported();

  if (slotState.conservativeResendApplied) {
    options.onInvalidated?.(context.ref, buildInvalidationSnapshot(slotState));
  }

  // Successful compaction retains durable *_resend_required: true instead of
  // clearing to absent/NULL because Pi keeps recent turns across compaction;
  // only onSessionCleared resets unconditionally to absent/NULL.
  const markCompactedResendRequired = (preserveActiveOffers: boolean): void => {
    const affectUserMemory =
      slotState.heldUserMemorySha256 !== undefined ||
      slotState.userMemoryResendRequired ||
      ledger.hasAnyOffer("userMemory");
    const affectContextResources =
      slotState.heldContextResourcesSha256 !== undefined ||
      slotState.contextResourcesResendRequired ||
      ledger.hasAnyOffer("contextResources");
    if (preserveActiveOffers) ledger.markCompacted();
    else ledger.clear();
    const changed =
      slotState.heldUserMemorySha256 !== undefined ||
      slotState.heldContextResourcesSha256 !== undefined ||
      (affectUserMemory && !slotState.userMemoryResendRequired) ||
      (affectContextResources && !slotState.contextResourcesResendRequired);
    if (affectUserMemory) {
      slotState.heldUserMemorySha256 = undefined;
      slotState.userMemoryResendRequired = true;
    }
    if (affectContextResources) {
      slotState.heldContextResourcesSha256 = undefined;
      slotState.contextResourcesResendRequired = true;
    }
    if (!changed) return;
    slotState.slotVersion += 1;
    options.onInvalidated?.(context.ref, buildInvalidationSnapshot(slotState));
    if (canPersist()) store.schedule();
  };

  const escalateUncertainCompaction = (): void => {
    ledger.markUncertain();
    if (!applyUncertainCompaction(slotState)) return;
    slotState.slotVersion += 1;
    options.onInvalidated?.(context.ref, buildInvalidationSnapshot(slotState));
    if (canPersist()) store.schedule();
  };

  const finishChannelRun = (
    channel: PromptDeliveryChannel,
    runId: string,
    succeeded: boolean,
    markConfirmed = true,
  ): void => {
    const hadRunOffer = ledger.hasRun(runId);
    const isKnownClaimedRun =
      options.readLastClaimedRunId !== undefined
        ? runId.length > 0 &&
          options.readLastClaimedRunId(context.ref) === runId
        : runId.length > 0 &&
          (succeeded || hadRunOffer || !ledger.hasOtherRun(runId));
    if (
      compactionActivityIds.size > 0 &&
      (succeeded || hadRunOffer || isKnownClaimedRun)
    ) {
      compactionActivityIds.clear();
      escalateUncertainCompaction();
    }
    const transition = applyChannelRunOutcome(
      slotState,
      channel,
      ledger.finishRun(channel, runId, succeeded),
    );
    const canConfirmRun =
      markConfirmed &&
      isKnownClaimedRun &&
      !ledger.hasRun(runId) &&
      (supportsUserMemory || supportsContextResources);
    const confirmedAdvanced =
      canConfirmRun && slotState.confirmedRunId !== runId;
    if (confirmedAdvanced) {
      slotState.confirmedRunId = runId;
    }
    if (!transition && !confirmedAdvanced) return;
    slotState.slotVersion += 1;
    if (transition?.notifyInvalidated) {
      options.onInvalidated?.(
        context.ref,
        buildInvalidationSnapshot(slotState),
      );
    }
    if (canPersist()) store.schedule();
  };

  const prepareForCompaction = (signal?: AbortSignal): Promise<void> => {
    if (activePrepareCompaction) return activePrepareCompaction;
    const needsConfirm =
      slotState.heldUserMemorySha256 !== undefined ||
      slotState.heldContextResourcesSha256 !== undefined ||
      store.hasPendingWork();
    if (!needsConfirm) return Promise.resolve();
    const markUserMemoryResend =
      slotState.heldUserMemorySha256 !== undefined ||
      slotState.userMemoryResendRequired;
    const markContextResourcesResend =
      slotState.heldContextResourcesSha256 !== undefined ||
      slotState.contextResourcesResendRequired;
    const preCompactState = buildPromptDeliverySnapshot({
      heldUserMemorySha256: undefined,
      heldContextResourcesSha256: undefined,
      userMemoryResendRequired: markUserMemoryResend,
      contextResourcesResendRequired: markContextResourcesResend,
      confirmedRunId: slotState.confirmedRunId,
    });
    const startSlotVersion = slotState.slotVersion;
    const pending = (async () => {
      await store.confirmState(preCompactState, startSlotVersion, signal);
      if (slotState.slotVersion !== startSlotVersion) return;
      slotState.heldUserMemorySha256 = undefined;
      slotState.heldContextResourcesSha256 = undefined;
      slotState.userMemoryResendRequired = markUserMemoryResend;
      slotState.contextResourcesResendRequired = markContextResourcesResend;
      ledger.clear();
      slotState.slotVersion += 1;
      if (!canPersist()) {
        options.onInvalidated?.(
          context.ref,
          buildInvalidationSnapshot(slotState),
        );
      }
    })().finally(() => {
      if (activePrepareCompaction === pending) activePrepareCompaction = null;
    });
    activePrepareCompaction = pending;
    return pending;
  };

  return {
    attachTrackBackground: store.attachTrackBackground,
    bindLifecycleSource() {
      if (lifecycleBound) return undefined;
      lifecycleBound = true;
      return { stop: () => store.flush(), flush: () => store.flush() };
    },
    get heldUserMemorySha256() {
      return slotState.heldUserMemorySha256;
    },
    get userMemoryResendRequired() {
      return slotState.userMemoryResendRequired;
    },
    offeredUserMemorySha256: (runId) => ledger.offered("userMemory", runId),
    isUserMemoryOfferedUncertain: (runId) =>
      ledger.isOfferedUncertain("userMemory", runId),
    get heldContextResourcesSha256() {
      return slotState.heldContextResourcesSha256;
    },
    get contextResourcesResendRequired() {
      return slotState.contextResourcesResendRequired;
    },
    offeredContextResourcesSha256: (runId) =>
      ledger.offered("contextResources", runId),
    isContextResourcesOfferedUncertain: (runId) =>
      ledger.isOfferedUncertain("contextResources", runId),
    decideUserMemory: (runId, messageId, compute) =>
      ledger.decide("userMemory", runId, messageId, compute),
    decideContextResources: (runId, messageId, compute) =>
      ledger.decide("contextResources", runId, messageId, compute),
    discardRunInputs: ledger.discardRunInputs,
    markRunInputsUncertain: ledger.markRunInputsUncertain,
    finishUserMemoryRun: (runId, succeeded, markConfirmed = true) =>
      finishChannelRun("userMemory", runId, succeeded, markConfirmed),
    finishContextResourcesRun: (runId, succeeded, markConfirmed = true) =>
      finishChannelRun("contextResources", runId, succeeded, markConfirmed),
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
        compactionActivityIds.delete(event.activityId)
      ) {
        if (event.outcome === "succeeded") {
          markCompactedResendRequired(true);
        } else if (event.outcome === "canceled") {
          escalateUncertainCompaction();
        }
      }
    },
    prepareForCompaction,
    onCompactionCompleted: () => markCompactedResendRequired(false),
    onSessionCleared() {
      // ClearAgentRuntimeSession already cleared prompt_delivery_state = NULL
      // and last_claimed_run_id = NULL atomically in TeamHub; bump generation
      // to discard any in-flight write without issuing another request.
      store.resetGeneration();
      slotState.heldUserMemorySha256 = undefined;
      slotState.heldContextResourcesSha256 = undefined;
      slotState.userMemoryResendRequired = false;
      slotState.contextResourcesResendRequired = false;
      slotState.confirmedRunId = undefined;
      ledger.clear();
      compactionActivityIds.clear();
      slotState.slotVersion += 1;
      options.onInvalidated?.(context.ref, undefined);
    },
    flush: store.flush,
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
