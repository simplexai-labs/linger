const MAX_DECIDED_ENTRIES = 256;

export type PromptDeliveryChannel = "userMemory" | "contextResources";

export interface PromptDeliveryDecision {
  readonly text: string;
  readonly sha256: string;
}

/**
 * Pure, synchronous per-Run offer and decision ledger shared by prompt
 * delivery channels (`<user-memory>` and `<context-resources>`). Tracks
 * offered SHA-256 watermarks per Run so failed/discarded inputs roll back
 * cleanly and terminal promotion advances only confirmed deliveries.
 */
export interface PromptDeliveryOfferLedger {
  offered(channel: PromptDeliveryChannel, runId?: string): string | undefined;
  decide(
    channel: PromptDeliveryChannel,
    runId: string | undefined,
    messageId: string,
    compute: () => PromptDeliveryDecision | null,
  ): string | null;
  discardRunInputs(runId: string, messageIds: readonly string[]): void;
  finishRun(
    channel: PromptDeliveryChannel,
    runId: string,
    succeeded: boolean,
  ): string | undefined;
  clear(): void;
}

interface RunOfferEntry {
  readonly messageId: string;
  readonly sha256: string;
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
      return entries && entries.length > 0
        ? entries[entries.length - 1]?.sha256
        : undefined;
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
        return undefined;
      }
      const bucket = offersByRun.get(offerKey)!;
      const entries = bucket[channel];
      const promotedSha256 = succeeded
        ? entries[entries.length - 1]?.sha256
        : undefined;
      bucket[channel] = [];
      pruneRunBucket(offerKey);
      deleteDecidedForRun(decided, offerKey);
      return promotedSha256;
    },
    clear() {
      offersByRun.clear();
      decidedByChannel.userMemory.clear();
      decidedByChannel.contextResources.clear();
    },
  };
}
