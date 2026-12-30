const MAX_DECIDED_ENTRIES = 256;

export type PromptDeliveryChannel = "userMemory" | "contextResources";

export interface PromptDeliveryDecision {
  readonly text: string;
  readonly sha256: string;
}

export type PromptDeliveryRunOutcome =
  | { readonly outcome: "promoted"; readonly sha256: string }
  | { readonly outcome: "ambiguous" }
  | { readonly outcome: "none" };

/**
 * Pure, synchronous per-Run offer and decision ledger shared by prompt
 * delivery channels (`<user-memory>` and `<context-resources>`). Tracks
 * offered SHA-256 watermarks per Run so definitely-discarded inputs roll back
 * cleanly, ambiguous failures or uncertain steers force an authoritative
 * resend, and terminal promotion advances only confirmed deliveries.
 */
export interface PromptDeliveryOfferLedger {
  offered(channel: PromptDeliveryChannel, runId?: string): string | undefined;
  isOfferedUncertain(channel: PromptDeliveryChannel, runId?: string): boolean;
  decide(
    channel: PromptDeliveryChannel,
    runId: string | undefined,
    messageId: string,
    compute: () => PromptDeliveryDecision | null,
  ): string | null;
  discardRunInputs(runId: string, messageIds: readonly string[]): void;
  markRunInputsUncertain(runId: string, messageIds: readonly string[]): void;
  markCompacted(): void;
  markUncertain(): void;
  hasRun(runId: string): boolean;
  hasOtherRun(runId: string): boolean;
  hasAnyOffer(channel: PromptDeliveryChannel): boolean;
  finishRun(
    channel: PromptDeliveryChannel,
    runId: string,
    succeeded: boolean,
  ): PromptDeliveryRunOutcome;
  clear(): void;
}

interface RunOfferEntry {
  readonly messageId: string;
  readonly sha256: string;
  uncertain?: boolean;
  compacted?: boolean;
}

interface RunOfferBucket {
  userMemory: RunOfferEntry[];
  contextResources: RunOfferEntry[];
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

export function createPromptDeliveryOfferLedger(): PromptDeliveryOfferLedger {
  const offersByRun = new Map<string, RunOfferBucket>();
  const decidedByChannel: Record<
    PromptDeliveryChannel,
    Map<string, string | null>
  > = {
    userMemory: new Map(),
    contextResources: new Map(),
  };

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

  return {
    offered(channel, runId) {
      const entries = offersByRun.get(runId ?? "")?.[channel];
      const latest =
        entries && entries.length > 0 ? entries[entries.length - 1] : undefined;
      return latest && !latest.uncertain && !latest.compacted
        ? latest.sha256
        : undefined;
    },
    isOfferedUncertain(channel, runId) {
      const entries = offersByRun.get(runId ?? "")?.[channel];
      const latest =
        entries && entries.length > 0 ? entries[entries.length - 1] : undefined;
      return latest?.uncertain === true && !latest.compacted;
    },
    decide(channel, runId, messageId, compute) {
      const runKey = runId ?? "";
      const decided = decidedByChannel[channel];
      const key = decidedKey(runKey, messageId);
      if (decided.has(key)) {
        return decided.get(key) ?? null;
      }
      const result = compute();
      if (result) {
        ensureRunBucket(runKey)[channel].push({
          messageId,
          sha256: result.sha256,
        });
        setBounded(decided, key, result.text);
        return result.text;
      }
      setBounded(decided, key, null);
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
        decidedByChannel.userMemory.delete(decidedKey(runId, messageId));
        decidedByChannel.contextResources.delete(decidedKey(runId, messageId));
      }
    },
    markRunInputsUncertain(runId, messageIds) {
      if (messageIds.length === 0) return;
      const uncertainIds = new Set(messageIds);
      const bucket = offersByRun.get(runId);
      if (!bucket) return;
      for (const entry of bucket.userMemory) {
        if (uncertainIds.has(entry.messageId)) entry.uncertain = true;
      }
      for (const entry of bucket.contextResources) {
        if (uncertainIds.has(entry.messageId)) entry.uncertain = true;
      }
    },
    markCompacted() {
      for (const bucket of offersByRun.values()) {
        for (const entry of bucket.userMemory) {
          entry.compacted = true;
        }
        for (const entry of bucket.contextResources) {
          entry.compacted = true;
        }
      }
      decidedByChannel.userMemory.clear();
      decidedByChannel.contextResources.clear();
    },
    markUncertain() {
      for (const bucket of offersByRun.values()) {
        for (const entry of bucket.userMemory) {
          entry.uncertain = true;
        }
        for (const entry of bucket.contextResources) {
          entry.uncertain = true;
        }
      }
      decidedByChannel.userMemory.clear();
      decidedByChannel.contextResources.clear();
    },
    hasRun(runId) {
      return offersByRun.has(runId);
    },
    hasOtherRun(runId) {
      for (const key of offersByRun.keys()) {
        if (key !== runId && key !== "") return true;
      }
      return false;
    },
    hasAnyOffer(channel) {
      for (const bucket of offersByRun.values()) {
        if (bucket[channel].length > 0) return true;
      }
      return false;
    },
    finishRun(channel, runId, succeeded) {
      const decided = decidedByChannel[channel];
      // Direct feature callers omitting runId record under the anonymous ""
      // bucket; fall back to it only when no runId-scoped bucket exists.
      const offerKey = offersByRun.has(runId)
        ? runId
        : offersByRun.has("")
          ? ""
          : undefined;
      deleteDecidedForRun(decided, runId);
      if (offerKey === undefined) {
        if (!succeeded && offersByRun.size === 0) {
          deleteDecidedForRun(decided, "");
        }
        return { outcome: "none" };
      }
      const bucket = offersByRun.get(offerKey)!;
      const entries = bucket[channel];
      bucket[channel] = [];
      pruneRunBucket(offerKey);
      deleteDecidedForRun(decided, offerKey);
      if (entries.length === 0) {
        return { outcome: "none" };
      }
      const latest = entries[entries.length - 1]!;
      if (!succeeded) {
        return { outcome: "ambiguous" };
      }
      if (latest.compacted) {
        return { outcome: "none" };
      }
      if (latest.uncertain) {
        return { outcome: "ambiguous" };
      }
      return { outcome: "promoted", sha256: latest.sha256 };
    },
    clear() {
      offersByRun.clear();
      decidedByChannel.userMemory.clear();
      decidedByChannel.contextResources.clear();
    },
  };
}
