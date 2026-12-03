import type { components } from "@linger/wire-contracts/node-services-internal/types";
import type { LocalRuntimeType } from "./local-computer-management.js";

/** Rolling lookback window for live inference telemetry (60 minutes). */
export const MODEL_TELEMETRY_WINDOW_MS = 60 * 60 * 1000;
export const MODEL_TELEMETRY_WINDOW_SECONDS = 3600;
export const MODEL_TELEMETRY_MAX_SAMPLES_PER_KEY = 200;
export const MODEL_TELEMETRY_MAX_KEYS_PER_COMPUTER = 100;
export const MODEL_TELEMETRY_MAX_COMPUTERS = 2_000;
const MIN_DECODE_OUTPUT_TOKENS = 4;
const MAX_MODEL_ID_CHARS = 200;

export type ModelTelemetryGranularity =
  components["schemas"]["ModelTelemetryGranularity"];
export type ModelRuntimeQueueState =
  components["schemas"]["ModelRuntimeQueueState"];
export type LiveModelTelemetry = components["schemas"]["LiveModelTelemetry"];
export type LocalComputerLiveModelTelemetry =
  components["schemas"]["LocalComputerLiveModelTelemetry"];

export interface ModelResponseTelemetryInput {
  readonly computerId: string;
  readonly runtimeType: LocalRuntimeType;
  readonly model?: string;
  readonly granularity: ModelTelemetryGranularity;
  readonly startedAtUnixMs: number;
  readonly respondedAtUnixMs: number;
  readonly firstItemAtUnixMs?: number;
  readonly firstThinkingAtUnixMs?: number;
  readonly firstTextAtUnixMs?: number;
  readonly inputTokens: number;
  readonly cacheReadTokens: number;
  readonly outputTokens: number;
}

export interface ModelInvokeTelemetryInput {
  readonly computerId: string;
  readonly runtimeType: LocalRuntimeType;
  readonly model?: string;
  readonly outcome: "ok" | "error" | "timeout";
  readonly inputTokens?: number;
  readonly cacheReadTokens?: number;
}

export interface RunFailureTelemetryInput {
  readonly computerId: string;
  readonly runtimeType: LocalRuntimeType;
  readonly model?: string;
  readonly timedOut: boolean;
}

export interface ModelTelemetryAggregatorOptions {
  readonly now?: () => number;
  readonly windowMs?: number;
  readonly maxSamplesPerKey?: number;
  readonly maxKeysPerComputer?: number;
  readonly maxComputers?: number;
}

interface TelemetrySample {
  readonly atMs: number;
  readonly granularity: ModelTelemetryGranularity;
  readonly outcome: "ok" | "error" | "timeout";
  readonly ttftMs?: number;
  readonly thinkingTtftMs?: number;
  readonly visibleTtftMs?: number;
  readonly decodeTokS?: number;
  readonly inputTokens: number;
  readonly cacheReadTokens: number;
}

interface ModelBucket {
  readonly runtime: LocalRuntimeType;
  readonly model: string;
  lastUpdatedAtMs: number;
  readonly samples: TelemetrySample[];
}

interface ComputerTelemetry {
  lastUpdatedAtMs: number;
  readonly buckets: Map<string, ModelBucket>;
}

const GRANULARITY_RANK: Readonly<Record<ModelTelemetryGranularity, number>> = {
  item: 1,
  block: 2,
  delta: 3,
};

/**
 * Bounded rolling-window aggregator of live cross-runtime inference telemetry
 * per connected Local Computer. Keeps only numeric timings, token counters,
 * outcomes, and runtime/model identifiers; never stores prompt or reply text.
 */
export class ModelTelemetryAggregator {
  readonly #now: () => number;
  readonly #windowMs: number;
  readonly #maxSamplesPerKey: number;
  readonly #maxKeysPerComputer: number;
  readonly #maxComputers: number;
  readonly #computers = new Map<string, ComputerTelemetry>();

  constructor(options: ModelTelemetryAggregatorOptions = {}) {
    this.#now = options.now ?? Date.now;
    this.#windowMs = Math.max(
      1_000,
      options.windowMs ?? MODEL_TELEMETRY_WINDOW_MS,
    );
    this.#maxSamplesPerKey = Math.max(
      1,
      options.maxSamplesPerKey ?? MODEL_TELEMETRY_MAX_SAMPLES_PER_KEY,
    );
    this.#maxKeysPerComputer = Math.max(
      1,
      options.maxKeysPerComputer ?? MODEL_TELEMETRY_MAX_KEYS_PER_COMPUTER,
    );
    this.#maxComputers = Math.max(
      1,
      options.maxComputers ?? MODEL_TELEMETRY_MAX_COMPUTERS,
    );
  }

  recordModelResponse(input: ModelResponseTelemetryInput): void {
    const model = normalizeModelName(input.model);
    if (!model) return;
    const now = this.#now();
    const ttftMs = nonNegativeDelta(
      input.firstItemAtUnixMs,
      input.startedAtUnixMs,
    );
    const thinkingTtftMs = nonNegativeDelta(
      input.firstThinkingAtUnixMs,
      input.startedAtUnixMs,
    );
    const visibleTtftMs = nonNegativeDelta(
      input.firstTextAtUnixMs,
      input.startedAtUnixMs,
    );
    const outputTokens = clampNonNegative(input.outputTokens);
    let decodeTokS: number | undefined;
    if (
      input.granularity === "delta" &&
      input.firstItemAtUnixMs !== undefined &&
      outputTokens >= MIN_DECODE_OUTPUT_TOKENS
    ) {
      const decodeDurationMs =
        input.respondedAtUnixMs - input.firstItemAtUnixMs;
      if (Number.isFinite(decodeDurationMs) && decodeDurationMs > 0) {
        decodeTokS = outputTokens / (decodeDurationMs / 1_000);
      }
    }
    this.#recordSample(input.computerId, input.runtimeType, model, {
      atMs: now,
      granularity: input.granularity,
      outcome: "ok",
      ...(ttftMs === undefined ? {} : { ttftMs }),
      ...(thinkingTtftMs === undefined ? {} : { thinkingTtftMs }),
      ...(visibleTtftMs === undefined ? {} : { visibleTtftMs }),
      ...(decodeTokS === undefined ? {} : { decodeTokS }),
      inputTokens: clampNonNegative(input.inputTokens),
      cacheReadTokens: clampNonNegative(input.cacheReadTokens),
    });
  }

  recordModelInvoke(input: ModelInvokeTelemetryInput): void {
    const model = normalizeModelName(input.model);
    if (!model) return;
    this.#recordSample(input.computerId, input.runtimeType, model, {
      atMs: this.#now(),
      granularity: "item",
      outcome: input.outcome,
      inputTokens: clampNonNegative(input.inputTokens ?? 0),
      cacheReadTokens: clampNonNegative(input.cacheReadTokens ?? 0),
    });
  }

  recordRunFailure(input: RunFailureTelemetryInput): void {
    const model = normalizeModelName(input.model);
    if (!model) return;
    this.#recordSample(input.computerId, input.runtimeType, model, {
      atMs: this.#now(),
      granularity: "item",
      outcome: input.timedOut ? "timeout" : "error",
      inputTokens: 0,
      cacheReadTokens: 0,
    });
  }

  evictComputer(computerId: string): void {
    this.#computers.delete(computerId);
  }

  snapshotComputer(computerId: string): LiveModelTelemetry[] {
    const computer = this.#computers.get(computerId);
    if (!computer) return [];
    const now = this.#now();
    const cutoff = now - this.#windowMs;
    const results: LiveModelTelemetry[] = [];
    for (const [key, bucket] of computer.buckets) {
      pruneBucket(bucket, cutoff);
      if (bucket.samples.length === 0) {
        computer.buckets.delete(key);
        continue;
      }
      results.push(summarizeBucket(bucket));
    }
    if (computer.buckets.size === 0) {
      this.#computers.delete(computerId);
      return [];
    }
    results.sort(
      (left, right) =>
        left.runtime.localeCompare(right.runtime) ||
        right.last_request_at.localeCompare(left.last_request_at) ||
        left.model.localeCompare(right.model),
    );
    return results;
  }

  #recordSample(
    computerId: string,
    runtimeType: LocalRuntimeType,
    model: string,
    sample: TelemetrySample,
  ): void {
    if (!computerId) return;
    const cutoff = sample.atMs - this.#windowMs;
    let computer = this.#computers.get(computerId);
    if (!computer) {
      this.#ensureComputerCapacity(cutoff);
      computer = { lastUpdatedAtMs: sample.atMs, buckets: new Map() };
      this.#computers.set(computerId, computer);
    }
    computer.lastUpdatedAtMs = sample.atMs;
    const key = bucketKey(runtimeType, model);
    let bucket = computer.buckets.get(key);
    if (!bucket) {
      this.#ensureKeyCapacity(computer, cutoff);
      bucket = {
        runtime: runtimeType,
        model,
        lastUpdatedAtMs: sample.atMs,
        samples: [],
      };
      computer.buckets.set(key, bucket);
    }
    pruneBucket(bucket, cutoff);
    bucket.lastUpdatedAtMs = sample.atMs;
    bucket.samples.push(sample);
    if (bucket.samples.length > this.#maxSamplesPerKey) {
      bucket.samples.splice(0, bucket.samples.length - this.#maxSamplesPerKey);
    }
  }

  #ensureComputerCapacity(cutoff: number): void {
    if (this.#computers.size < this.#maxComputers) return;
    for (const [id, entry] of this.#computers) {
      if (entry.lastUpdatedAtMs < cutoff) {
        this.#computers.delete(id);
      }
    }
    if (this.#computers.size < this.#maxComputers) return;
    let oldestId: string | undefined;
    let oldestAt = Number.POSITIVE_INFINITY;
    for (const [id, entry] of this.#computers) {
      if (entry.lastUpdatedAtMs < oldestAt) {
        oldestAt = entry.lastUpdatedAtMs;
        oldestId = id;
      }
    }
    if (oldestId !== undefined) {
      this.#computers.delete(oldestId);
    }
  }

  #ensureKeyCapacity(computer: ComputerTelemetry, cutoff: number): void {
    if (computer.buckets.size < this.#maxKeysPerComputer) return;
    for (const [key, bucket] of computer.buckets) {
      pruneBucket(bucket, cutoff);
      if (bucket.samples.length === 0) {
        computer.buckets.delete(key);
      }
    }
    if (computer.buckets.size < this.#maxKeysPerComputer) return;
    let oldestKey: string | undefined;
    let oldestAt = Number.POSITIVE_INFINITY;
    for (const [key, bucket] of computer.buckets) {
      if (bucket.lastUpdatedAtMs < oldestAt) {
        oldestAt = bucket.lastUpdatedAtMs;
        oldestKey = key;
      }
    }
    if (oldestKey !== undefined) {
      computer.buckets.delete(oldestKey);
    }
  }
}

function summarizeBucket(bucket: ModelBucket): LiveModelTelemetry {
  const ttfts: number[] = [];
  const thinkingTtfts: number[] = [];
  const visibleTtfts: number[] = [];
  const decodeRates: number[] = [];
  let totalInput = 0;
  let totalCacheRead = 0;
  let errorCount = 0;
  let timeoutCount = 0;
  let lastRequestAtMs = 0;
  let granularity: ModelTelemetryGranularity = "item";

  for (const sample of bucket.samples) {
    if (sample.atMs > lastRequestAtMs) lastRequestAtMs = sample.atMs;
    if (GRANULARITY_RANK[sample.granularity] > GRANULARITY_RANK[granularity]) {
      granularity = sample.granularity;
    }
    if (sample.ttftMs !== undefined) ttfts.push(sample.ttftMs);
    if (sample.thinkingTtftMs !== undefined) {
      thinkingTtfts.push(sample.thinkingTtftMs);
    }
    if (sample.visibleTtftMs !== undefined) {
      visibleTtfts.push(sample.visibleTtftMs);
    }
    if (sample.decodeTokS !== undefined) decodeRates.push(sample.decodeTokS);
    totalInput += sample.inputTokens;
    totalCacheRead += sample.cacheReadTokens;
    if (sample.outcome === "error") errorCount += 1;
    if (sample.outcome === "timeout") {
      errorCount += 1;
      timeoutCount += 1;
    }
  }

  const sampleCount = bucket.samples.length;
  const p50Ttft = percentile(ttfts, 0.5);
  const p95Ttft = percentile(ttfts, 0.95);
  const p50ThinkingTtft = percentile(thinkingTtfts, 0.5);
  const p50VisibleTtft = percentile(visibleTtfts, 0.5);
  const p50Decode = percentile(decodeRates, 0.5);
  const promptDenom = totalInput + totalCacheRead;
  const prefixCacheHitPct =
    promptDenom > 0
      ? clampPct(round1((totalCacheRead / promptDenom) * 100))
      : undefined;

  return {
    runtime: bucket.runtime,
    model: bucket.model,
    granularity,
    sample_count: sampleCount,
    last_request_at: new Date(lastRequestAtMs).toISOString(),
    ...(p50Ttft === undefined ? {} : { p50_ttft_ms: round1(p50Ttft) }),
    ...(p95Ttft === undefined ? {} : { p95_ttft_ms: round1(p95Ttft) }),
    ...(p50ThinkingTtft === undefined
      ? {}
      : { p50_thinking_ttft_ms: round1(p50ThinkingTtft) }),
    ...(p50VisibleTtft === undefined
      ? {}
      : { p50_visible_ttft_ms: round1(p50VisibleTtft) }),
    ...(p50Decode === undefined ? {} : { p50_decode_tok_s: round1(p50Decode) }),
    ...(prefixCacheHitPct === undefined
      ? {}
      : { prefix_cache_hit_pct: prefixCacheHitPct }),
    error_rate_pct: clampPct(round1((errorCount / sampleCount) * 100)),
    timeout_rate_pct: clampPct(round1((timeoutCount / sampleCount) * 100)),
  };
}

function pruneBucket(bucket: ModelBucket, cutoff: number): void {
  let drop = 0;
  while (drop < bucket.samples.length && bucket.samples[drop]!.atMs < cutoff) {
    drop += 1;
  }
  if (drop > 0) {
    bucket.samples.splice(0, drop);
  }
}

function bucketKey(runtimeType: LocalRuntimeType, model: string): string {
  return `${runtimeType}\u0000${model}`;
}

function normalizeModelName(raw: string | undefined): string | undefined {
  if (!raw) return undefined;
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  return trimmed.slice(0, MAX_MODEL_ID_CHARS);
}

function clampNonNegative(value: number): number {
  return Number.isFinite(value) && value > 0 ? value : 0;
}

function nonNegativeDelta(
  endMs: number | undefined,
  startMs: number,
): number | undefined {
  if (
    endMs === undefined ||
    !Number.isFinite(endMs) ||
    !Number.isFinite(startMs)
  ) {
    return undefined;
  }
  const delta = endMs - startMs;
  return delta >= 0 ? delta : undefined;
}

/**
 * Computes a linear-interpolated percentile in [0, 1] over non-empty values.
 */
export function percentile(
  values: readonly number[],
  p: number,
): number | undefined {
  if (values.length === 0) return undefined;
  const sorted = [...values].sort((left, right) => left - right);
  if (sorted.length === 1) return sorted[0];
  const rank = Math.min(Math.max(p, 0), 1) * (sorted.length - 1);
  const low = Math.floor(rank);
  const high = Math.ceil(rank);
  if (low === high) return sorted[low];
  const weight = rank - low;
  return sorted[low]! + (sorted[high]! - sorted[low]!) * weight;
}

function round1(value: number): number {
  return Math.round(value * 10) / 10;
}

function clampPct(value: number): number {
  return Math.min(100, Math.max(0, value));
}
