import { normalizeLocalPiModel } from "@linger/service-kit/local-pi-model";

import type {
  SystemTelemetryComponent,
  SystemTelemetrySlotPhase,
  SystemTelemetrySnapshot,
} from "@/features/system-telemetry/telemetry-types";
import { figureValue } from "@/features/system-telemetry/telemetry-math";
import type { Translate } from "@/i18n/language";

import { localModelsMessages as m } from "./local-models.messages";
import type {
  LocalModel,
  LocalModelLoadBreakdown,
} from "./local-models-queries";
import { modelBaseName } from "./local-models-rules";
import type { ModelSourceStatus } from "./model-source-queries";
import type { LiveModelTelemetry } from "./model-telemetry-queries";

export const THERMAL_WARNING_TEMP_C = 85;

export type ModelTelemetryAnomaly =
  | { readonly kind: "thermal"; readonly tempC: number }
  | { readonly kind: "wddm_spill"; readonly spillBytes: number }
  | { readonly kind: "io_bound" };

export interface ModelLiveTelemetry {
  readonly activeSlots: number;
  readonly anomalies: readonly ModelTelemetryAnomaly[];
  readonly componentId: string;
  readonly decodeTokS: number | null;
  readonly expertCacheHitPct: number | null;
  readonly kvCacheUsagePct: number | null;
  readonly maxSlots: number | null;
  readonly p50TtftMs: number | null;
  readonly pcieSharePct: number | null;
  readonly phase: SystemTelemetrySlotPhase;
  readonly prefixHitPct: number | null;
  readonly specDecodeAcceptancePct: number | null;
}

export type LoadBreakdownPhaseKey =
  | "prepare"
  | "engine_load"
  | "touch_verify"
  | "warm"
  | "register"
  | "concurrency_probe";

export interface LoadBreakdownPhase {
  readonly key: LoadBreakdownPhaseKey;
  readonly ms: number;
}

export interface ModelLifecycleClock {
  readonly activeLeases: number;
  readonly idleRemainingSeconds?: number;
  readonly idleUnloadSeconds?: number;
  readonly uptimeSeconds?: number;
}

const AUXILIARY_COMPONENT_ROLES = new Set([
  "asr",
  "embedding",
  "reranker",
  "speech",
  "tts",
]);

function isFiniteNumber(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value);
}

function firstClampedPct(...values: readonly unknown[]): number | null {
  for (const value of values) {
    if (isFiniteNumber(value)) {
      return Math.min(100, Math.max(0, Math.round(value)));
    }
  }
  return null;
}

function medianPositive(values: readonly number[]): number | null {
  if (values.length === 0) return null;
  const sorted = [...values].sort((left, right) => left - right);
  const middle = Math.floor(sorted.length / 2);
  if (sorted.length % 2 === 1) return sorted[middle] ?? null;
  return ((sorted[middle - 1] ?? 0) + (sorted[middle] ?? 0)) / 2;
}

function normalizeModelIdentifier(raw: string | undefined): string | null {
  const trimmed = raw?.trim().toLowerCase();
  return trimmed ? trimmed : null;
}

function stripProviderPrefix(value: string): string {
  const slashIndex = value.indexOf("/");
  return slashIndex >= 0 ? value.slice(slashIndex + 1) : value;
}

function stripQuantSuffix(value: string): string {
  const colonIndex = value.indexOf(":");
  return colonIndex >= 0 ? value.slice(0, colonIndex) : value;
}

function isAuxiliaryComponent(component: SystemTelemetryComponent): boolean {
  const role = component.role?.trim().toLowerCase();
  return Boolean(role && AUXILIARY_COMPONENT_ROLES.has(role));
}

/**
 * Matches one loaded `LocalModel` to its `SystemTelemetryComponent` from the
 * 1 Hz live snapshot: exact `library_id` first, then `library:<id>`, then
 * case-insensitive ID/name fallback for older localmodels kits.
 */
export function matchTelemetryComponent(
  snapshot: SystemTelemetrySnapshot | null | undefined,
  model: Pick<LocalModel, "id" | "name" | "pi_model" | "quant">,
): SystemTelemetryComponent | undefined {
  const components = snapshot?.components;
  if (!components?.length) return undefined;

  const modelId = model.id.trim();
  const libraryPrefixedId = `library:${modelId}`;
  for (const component of components) {
    if (component.library_id?.trim() === modelId) return component;
  }
  for (const component of components) {
    if (component.id.trim() === libraryPrefixedId) return component;
  }

  const lowerId = modelId.toLowerCase();
  const lowerPrefixedId = libraryPrefixedId.toLowerCase();
  for (const component of components) {
    if (
      component.library_id?.trim().toLowerCase() === lowerId ||
      component.id.trim().toLowerCase() === lowerPrefixedId
    ) {
      return component;
    }
  }

  // Fallback for older kits that omit `library_id` on telemetry components.
  const exactCandidates = new Set<string>();
  exactCandidates.add(lowerId);
  const baseCatalogId = stripQuantSuffix(lowerId);
  if (baseCatalogId) exactCandidates.add(baseCatalogId);
  const piNormalized = normalizeModelIdentifier(
    normalizeLocalPiModel(model.pi_model),
  );
  if (piNormalized) {
    exactCandidates.add(piNormalized);
    exactCandidates.add(stripProviderPrefix(piNormalized));
  }
  const lowerName = normalizeModelIdentifier(model.name);
  if (lowerName) exactCandidates.add(lowerName);
  const lowerBaseName = normalizeModelIdentifier(
    modelBaseName(model as LocalModel),
  );
  if (lowerBaseName) exactCandidates.add(lowerBaseName);

  for (const component of components) {
    if (isAuxiliaryComponent(component)) continue;
    const fields = [component.model, component.title, component.id]
      .map(normalizeModelIdentifier)
      .filter((candidate): candidate is string => candidate !== null);
    if (fields.some((field) => exactCandidates.has(field))) {
      return component;
    }
  }
  return undefined;
}

function inferComponentPhase(
  component: SystemTelemetryComponent,
  activeSlots: number,
): SystemTelemetrySlotPhase {
  const liveSlots = component.live_slots ?? [];
  let hasPrefill = false;
  let hasQueued = false;
  for (const slot of liveSlots) {
    const phase =
      slot.phase ??
      (!slot.busy
        ? "idle"
        : (slot.decoded ?? slot.n_decoded ?? 0) > 0
          ? "decoding"
          : "prefill");
    if (slot.busy && phase === "decoding") return "decoding";
    if (slot.busy && phase === "prefill") hasPrefill = true;
    if (phase === "queued") hasQueued = true;
  }
  if (hasPrefill) return "prefill";
  if (hasQueued) return "queued";
  return activeSlots > 0 ? "decoding" : "idle";
}

function componentSlotPrefixHitPct(
  component: SystemTelemetryComponent,
): number | null {
  const liveSlots = component.live_slots ?? [];
  let cachedSum = 0;
  let promptSum = 0;
  let hasCached = false;
  for (const slot of liveSlots) {
    const prompt = slot.prompt_done ?? slot.prompt_tokens ?? slot.n_prompt;
    const cached = slot.cached ?? slot.cached_prefix_tokens;
    if (isFiniteNumber(prompt) && prompt > 0 && isFiniteNumber(cached)) {
      promptSum += prompt;
      cachedSum += Math.max(0, Math.min(prompt, cached));
      hasCached = true;
    }
  }
  if (hasCached && promptSum > 0) {
    return Math.min(
      100,
      Math.max(0, Math.round((cachedSum / promptSum) * 100)),
    );
  }
  const promptTokens = component.perf?.counters?.prompt_tokens;
  const cachedTokens = component.perf?.counters?.prompt_tokens_cached;
  if (
    isFiniteNumber(promptTokens) &&
    promptTokens > 0 &&
    isFiniteNumber(cachedTokens) &&
    cachedTokens >= 0
  ) {
    return Math.min(
      100,
      Math.max(0, Math.round((cachedTokens / promptTokens) * 100)),
    );
  }
  return null;
}

function componentWaterfallTtftMs(
  snapshot: SystemTelemetrySnapshot,
  component: SystemTelemetryComponent,
): number | null {
  const waterfall = snapshot.waterfall;
  if (!waterfall?.length) return null;
  const keys = new Set(
    [component.library_id, component.id, component.model, component.title]
      .map(normalizeModelIdentifier)
      .filter((value): value is string => value !== null),
  );
  const samples: number[] = [];
  for (const entry of waterfall) {
    const entryModel = normalizeModelIdentifier(entry.model_id);
    if (
      entryModel &&
      keys.has(entryModel) &&
      entry.basis !== "none" &&
      isFiniteNumber(entry.ttft_ms) &&
      entry.ttft_ms > 0
    ) {
      samples.push(entry.ttft_ms);
    }
  }
  return medianPositive(samples);
}

function deriveComponentAnomalies(
  snapshot: SystemTelemetrySnapshot,
  component: SystemTelemetryComponent,
): ModelTelemetryAnomaly[] {
  const anomalies: ModelTelemetryAnomaly[] = [];
  const gpuIndex = component.gpu ?? snapshot.gpus?.[0]?.index;
  const gpu =
    gpuIndex !== undefined
      ? snapshot.gpus?.find((item) => item.index === gpuIndex)
      : snapshot.gpus?.[0];
  const gpuLoad =
    gpuIndex !== undefined
      ? (snapshot.gpu_load?.find((item) => item.index === gpuIndex) ??
        snapshot.gpu_load?.[0])
      : snapshot.gpu_load?.[0];

  if (
    gpuLoad &&
    gpuLoad.basis !== "none" &&
    isFiniteNumber(gpuLoad.temp_c) &&
    gpuLoad.temp_c >= THERMAL_WARNING_TEMP_C
  ) {
    anomalies.push({
      kind: "thermal",
      tempC: Math.round(gpuLoad.temp_c),
    });
  }

  const spillBytes =
    isFiniteNumber(gpuLoad?.wddm_shared_spill_bytes) &&
    gpuLoad.wddm_shared_spill_bytes > 0
      ? gpuLoad.wddm_shared_spill_bytes
      : isFiniteNumber(gpu?.wddm_shared_spill_bytes) &&
          gpu.wddm_shared_spill_bytes > 0
        ? gpu.wddm_shared_spill_bytes
        : null;
  if (spillBytes !== null) {
    anomalies.push({ kind: "wddm_spill", spillBytes });
  }

  if (snapshot.bottleneck === "io_bound") {
    anomalies.push({ kind: "io_bound" });
  }

  return anomalies;
}

/**
 * Projects live 1 Hz system telemetry for a single loaded `LocalModel`.
 * Unavailable or `basis: "none"` figures remain `null` instead of fabricating 0.
 */
export function deriveModelLiveTelemetry(
  snapshot: SystemTelemetrySnapshot | null | undefined,
  model: Pick<LocalModel, "concurrency" | "id" | "name" | "pi_model" | "quant">,
): ModelLiveTelemetry | undefined {
  if (!snapshot) return undefined;
  const component = matchTelemetryComponent(snapshot, model);
  if (!component) return undefined;

  const nonAuxComponents = (snapshot.components ?? []).filter(
    (item) => !isAuxiliaryComponent(item),
  );
  const canUseSnapshotFallback = nonAuxComponents.length <= 1;

  const liveSlots = component.live_slots ?? [];
  const activeSlots =
    liveSlots.length > 0
      ? liveSlots.filter((slot) => slot.busy).length
      : Math.max(0, Math.round(component.perf?.counters?.processing ?? 0));
  const rawMaxSlots =
    component.slots ??
    (liveSlots.length > 0 ? liveSlots.length : undefined) ??
    model.concurrency;
  const maxSlots =
    rawMaxSlots !== undefined && rawMaxSlots > 0
      ? Math.max(rawMaxSlots, activeSlots)
      : activeSlots > 0
        ? activeSlots
        : null;
  const phase = inferComponentPhase(component, activeSlots);

  const figureDecode = figureValue(component.perf?.decode_tok_s);
  const slotDecodeValues = liveSlots
    .filter((slot) => slot.busy && isFiniteNumber(slot.tok_s) && slot.tok_s > 0)
    .map((slot) => slot.tok_s!);
  const slotDecodeSum =
    slotDecodeValues.length > 0
      ? slotDecodeValues.reduce((sum, value) => sum + value, 0)
      : null;
  const counterDecode = component.perf?.counters?.predicted_tokens_seconds;
  const decodeTokS =
    figureDecode !== null && figureDecode > 0
      ? figureDecode
      : slotDecodeSum !== null && slotDecodeSum > 0
        ? slotDecodeSum
        : isFiniteNumber(counterDecode) && counterDecode > 0
          ? counterDecode
          : null;

  const slotTtftSamples = liveSlots
    .map((slot) => slot.ttft_ms)
    .filter((value): value is number => isFiniteNumber(value) && value > 0);
  const snapshotTtft = canUseSnapshotFallback
    ? (figureValue(snapshot.p50_ttft_ms) ??
      figureValue(snapshot.gateway?.p50_ttft_ms))
    : null;
  const p50TtftMs =
    medianPositive(slotTtftSamples) ??
    componentWaterfallTtftMs(snapshot, component) ??
    (snapshotTtft !== null && snapshotTtft > 0 ? snapshotTtft : null);

  const componentKvRatio = component.perf?.counters?.kv_cache_usage_ratio;
  const snapshotKvRatio = canUseSnapshotFallback
    ? figureValue(snapshot.kv_cache_usage_ratio)
    : null;
  const kvRatio = isFiniteNumber(componentKvRatio)
    ? componentKvRatio
    : snapshotKvRatio;
  const kvCacheUsagePct =
    kvRatio !== null && kvRatio >= 0
      ? Math.min(100, Math.round(kvRatio * 100))
      : null;

  const snapshotPrefixHit = canUseSnapshotFallback
    ? figureValue(snapshot.prefix_hit_pct)
    : null;
  const prefixHitPct = firstClampedPct(
    componentSlotPrefixHitPct(component),
    snapshotPrefixHit,
  );

  const draftTokens = component.perf?.counters?.spec_decode_draft_tokens;
  const acceptedTokens = component.perf?.counters?.spec_decode_accepted_tokens;
  const derivedSpecPct =
    isFiniteNumber(draftTokens) &&
    draftTokens > 0 &&
    isFiniteNumber(acceptedTokens) &&
    acceptedTokens >= 0
      ? (acceptedTokens / draftTokens) * 100
      : null;

  const specDecodeAcceptancePct = firstClampedPct(
    component.perf?.spec_decode_acceptance_pct,
    component.perf?.counters?.spec_decode_acceptance_pct,
    derivedSpecPct,
    canUseSnapshotFallback
      ? figureValue(snapshot.spec_decode_acceptance_pct)
      : null,
  );
  const expertCacheHitPct = firstClampedPct(
    component.perf?.expert_cache_hit_pct,
    component.perf?.counters?.expert_cache_hit_pct,
    canUseSnapshotFallback ? figureValue(snapshot.expert_cache_hit_pct) : null,
  );
  const pcieSharePct = firstClampedPct(
    component.perf?.pcie_share_pct,
    component.perf?.counters?.pcie_share_pct,
    canUseSnapshotFallback ? figureValue(snapshot.pcie_share_pct) : null,
  );

  return {
    activeSlots,
    anomalies: deriveComponentAnomalies(snapshot, component),
    componentId: component.id,
    decodeTokS,
    expertCacheHitPct,
    kvCacheUsagePct,
    maxSlots,
    p50TtftMs,
    pcieSharePct,
    phase,
    prefixHitPct,
    specDecodeAcceptancePct,
  };
}

/** Matches a rolling 60m cross-runtime telemetry row to a loaded local model. */
export function matchLocalLiveModelTelemetry(
  liveModels: readonly LiveModelTelemetry[] | undefined,
  model: Pick<LocalModel, "id" | "pi_model">,
): LiveModelTelemetry | undefined {
  if (!liveModels?.length) return undefined;
  const exactTargets = new Set<string>();
  const slugTargets = new Set<string>();
  const piNormalized = normalizeModelIdentifier(
    normalizeLocalPiModel(model.pi_model),
  );
  if (piNormalized) {
    exactTargets.add(piNormalized);
    slugTargets.add(stripProviderPrefix(piNormalized));
  }
  const rawId = normalizeModelIdentifier(model.id);
  if (rawId) {
    exactTargets.add(rawId);
    slugTargets.add(stripQuantSuffix(rawId));
  }

  const ordered = [...liveModels].sort((left, right) => {
    const leftIsPi = left.runtime === "pi" ? 0 : 1;
    const rightIsPi = right.runtime === "pi" ? 0 : 1;
    return leftIsPi - rightIsPi;
  });

  for (const item of ordered) {
    const candidate = normalizeModelIdentifier(
      normalizeLocalPiModel(item.model) ?? item.model,
    );
    if (candidate && exactTargets.has(candidate)) return item;
  }
  for (const item of ordered) {
    const candidate = normalizeModelIdentifier(item.model);
    if (!candidate) continue;
    if (
      slugTargets.has(stripProviderPrefix(candidate)) ||
      slugTargets.has(stripQuantSuffix(stripProviderPrefix(candidate)))
    ) {
      return item;
    }
  }
  return undefined;
}

/** Matches a rolling 60m cross-runtime telemetry row to the configured BYOK model. */
export function matchByokLiveModelTelemetry(
  liveModels: readonly LiveModelTelemetry[] | undefined,
  status: ModelSourceStatus | undefined,
): LiveModelTelemetry | undefined {
  if (!liveModels?.length || !status?.byok.configured) return undefined;
  const targetModelId = normalizeModelIdentifier(status.byok.model_id);
  const runtimeModelId =
    status.mode === "byok"
      ? normalizeModelIdentifier(status.runtime_model)
      : null;
  if (!targetModelId && !runtimeModelId) return undefined;

  const preferredRuntime = status.direct_pi ? "pi" : status.runtime;
  const ordered = [...liveModels].sort((left, right) => {
    const leftPref = left.runtime === preferredRuntime ? 0 : 1;
    const rightPref = right.runtime === preferredRuntime ? 0 : 1;
    return leftPref - rightPref;
  });

  for (const item of ordered) {
    const candidate = normalizeModelIdentifier(item.model);
    if (!candidate) continue;
    if (candidate === targetModelId || candidate === runtimeModelId) {
      return item;
    }
    const stripped = stripProviderPrefix(candidate);
    if (
      (targetModelId && stripped === stripProviderPrefix(targetModelId)) ||
      (runtimeModelId && stripped === stripProviderPrefix(runtimeModelId))
    ) {
      return item;
    }
  }
  return undefined;
}

/**
 * Computes client-side ticking uptime and idle auto-standby countdown from the
 * snapshot's `observed_at` timestamp without extra polling. When `frozen` is
 * true (for example, while the Computer is offline), values stay anchored at
 * the last snapshot observation.
 */
export function computeModelLifecycleClock(
  model: Pick<
    LocalModel,
    | "active_leases"
    | "idle_remaining_seconds"
    | "idle_unload_seconds"
    | "loaded_at"
    | "uptime_s"
  >,
  observedAtIso: string | undefined,
  nowMs: number,
  frozen = false,
): ModelLifecycleClock {
  const observedMs = observedAtIso ? Date.parse(observedAtIso) : Number.NaN;
  const effectiveNowMs =
    frozen && Number.isFinite(observedMs) ? observedMs : nowMs;
  const elapsedSeconds =
    !frozen && Number.isFinite(observedMs)
      ? Math.max(0, Math.floor((effectiveNowMs - observedMs) / 1000))
      : 0;
  const activeLeases = Math.max(0, model.active_leases ?? 0);

  let uptimeSeconds: number | undefined;
  if (isFiniteNumber(model.uptime_s) && model.uptime_s >= 0) {
    uptimeSeconds = Math.floor(model.uptime_s) + elapsedSeconds;
  } else if (model.loaded_at) {
    const loadedAtMs = Date.parse(model.loaded_at);
    if (Number.isFinite(loadedAtMs)) {
      uptimeSeconds = Math.max(
        0,
        Math.floor((effectiveNowMs - loadedAtMs) / 1000),
      );
    }
  }

  const idleRemainingSeconds =
    activeLeases === 0 &&
    isFiniteNumber(model.idle_remaining_seconds) &&
    model.idle_remaining_seconds >= 0
      ? Math.max(0, Math.floor(model.idle_remaining_seconds) - elapsedSeconds)
      : undefined;

  const idleUnloadSeconds =
    isFiniteNumber(model.idle_unload_seconds) && model.idle_unload_seconds > 0
      ? Math.floor(model.idle_unload_seconds)
      : undefined;

  return {
    activeLeases,
    ...(idleRemainingSeconds !== undefined ? { idleRemainingSeconds } : {}),
    ...(idleUnloadSeconds !== undefined ? { idleUnloadSeconds } : {}),
    ...(uptimeSeconds !== undefined ? { uptimeSeconds } : {}),
  };
}

/** Ordered list of non-absent phases from `LocalModel.load_breakdown_ms`. */
export function buildLoadBreakdownPhases(
  breakdown: LocalModelLoadBreakdown | undefined,
): LoadBreakdownPhase[] {
  if (!breakdown) return [];
  const entries: readonly (readonly [
    LoadBreakdownPhaseKey,
    number | undefined,
  ])[] = [
    ["prepare", breakdown.prepare_ms],
    ["engine_load", breakdown.engine_load_ms],
    ["touch_verify", breakdown.touch_verify_ms],
    ["warm", breakdown.warm_ms],
    ["register", breakdown.register_ms],
    ["concurrency_probe", breakdown.concurrency_probe_ms],
  ];
  const phases: LoadBreakdownPhase[] = [];
  for (const [key, ms] of entries) {
    if (isFiniteNumber(ms) && ms >= 0) {
      phases.push({ key, ms: Math.round(ms) });
    }
  }
  return phases;
}

/** Formats milliseconds cleanly for TTFT, BYOK latency, and load durations. */
export function formatLatencyMs(ms: number | null | undefined): string {
  if (!isFiniteNumber(ms) || ms < 0) return "\u2014";
  if (ms < 1000) return `${Math.round(ms)} ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`;
  const totalSeconds = Math.round(ms / 1000);
  const minutes = Math.floor(totalSeconds / 60);
  const seconds = totalSeconds % 60;
  return seconds > 0 ? `${minutes}m ${seconds}s` : `${minutes}m`;
}

/**
 * Formats seconds for compact uptime and standby countdown display.
 * Pass `rounding = "ceil"` for countdowns so 479s still reads "8m" until a
 * full minute elapses, matching `formatRemainingTime`.
 */
export function formatCompactDuration(
  seconds: number,
  t: Translate,
  rounding: "ceil" | "floor" = "floor",
): string {
  const clamped = Math.max(0, Math.floor(seconds));
  if (clamped < 60) return t(m.durationSeconds, { seconds: clamped });
  const totalMinutes =
    rounding === "ceil" ? Math.ceil(clamped / 60) : Math.floor(clamped / 60);
  if (totalMinutes < 60) {
    return t(m.durationMinutes, { minutes: totalMinutes });
  }
  const hours = Math.floor(totalMinutes / 60);
  const minutes = totalMinutes % 60;
  return minutes > 0
    ? t(m.durationHoursMinutes, { hours, minutes })
    : t(m.durationHours, { hours });
}

/** Formats large token counts compactly (e.g. 842, 12.4K, 1.8M, 2.1B). */
export function formatCompactTokens(tokens: number): string {
  if (!Number.isFinite(tokens) || tokens < 0) return "\u2014";
  if (tokens < 1_000) return String(Math.round(tokens));
  if (tokens < 1_000_000) {
    const thousands = tokens / 1_000;
    return thousands >= 100
      ? `${Math.round(thousands)}K`
      : `${thousands.toFixed(1).replace(/\.0$/, "")}K`;
  }
  if (tokens < 1_000_000_000) {
    const millions = tokens / 1_000_000;
    return millions >= 100
      ? `${Math.round(millions)}M`
      : `${millions.toFixed(1).replace(/\.0$/, "")}M`;
  }
  const billions = tokens / 1_000_000_000;
  return `${billions.toFixed(1).replace(/\.0$/, "")}B`;
}

/** Formats decode throughput for live telemetry strips and cross-runtime tables. */
export function formatLiveTokS(tokS: number | null | undefined): string {
  if (!isFiniteNumber(tokS) || tokS <= 0) return "\u2014";
  return tokS >= 100 ? `${Math.round(tokS)} tok/s` : `${tokS.toFixed(1)} tok/s`;
}

/** Formats a percentage with up to 1 decimal place when small (e.g. error rate 0.5%). */
export function formatRatePct(pct: number | null | undefined): string {
  if (!isFiniteNumber(pct) || pct < 0) return "\u2014";
  if (pct === 0) return "0%";
  if (pct < 10) return `${pct.toFixed(1).replace(/\.0$/, "")}%`;
  return `${Math.round(pct)}%`;
}
