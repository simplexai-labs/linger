import {
  Alert02Icon,
  ArrowDown01Icon,
  InformationCircleIcon,
} from "@hugeicons/core-free-icons";
import { useEffect, useId, useState } from "react";

import { Icon } from "@/components/ui/icon";
import { Hint } from "@/features/local-computer/computer-hint";
import { relativeTime } from "@/features/local-computer/computer-relative-time";
import type { SystemTelemetrySlotPhase } from "@/features/system-telemetry/telemetry-types";
import type { Translate } from "@/i18n/language";
import type { Message } from "@/i18n/messages";
import { useT, useTranslation } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { localModelsMessages as m } from "./local-models.messages";
import type { LocalModel } from "./local-models-queries";
import { formatGigabytes } from "./local-models-rules";
import {
  buildLoadBreakdownPhases,
  computeModelLifecycleClock,
  formatCompactDuration,
  formatLatencyMs,
  formatLiveTokS,
  type LoadBreakdownPhaseKey,
  type ModelLiveTelemetry,
  type ModelTelemetryAnomaly,
} from "./local-model-telemetry";
import type { LiveModelTelemetry } from "./model-telemetry-queries";

const PHASE_LABELS: Record<SystemTelemetrySlotPhase, Message<string>> = {
  decoding: m.livePhaseDecoding,
  idle: m.livePhaseIdle,
  prefill: m.livePhasePrefill,
  queued: m.livePhaseQueued,
};

const BREAKDOWN_LABELS: Record<LoadBreakdownPhaseKey, Message<string>> = {
  concurrency_probe: m.loadPhaseConcurrencyProbe,
  engine_load: m.loadPhaseEngineLoad,
  prepare: m.loadPhasePrepare,
  register: m.loadPhaseRegister,
  touch_verify: m.loadPhaseTouchVerify,
  warm: m.loadPhaseWarm,
};

/**
 * Ticks client wall-clock time at 1 Hz only while enabled and the page is
 * visible, so uptime and auto-standby countdown advance smoothly without
 * polling the server.
 */
export function useLifecycleNow(enabled: boolean): number {
  const [nowMs, setNowMs] = useState<number>(() => Date.now());

  useEffect(() => {
    if (!enabled) return;
    const tick = () => {
      if (
        typeof document !== "undefined" &&
        document.visibilityState === "hidden"
      ) {
        return;
      }
      setNowMs(Date.now());
    };
    const timer = window.setInterval(tick, 1_000);
    const onVisibility = () => {
      if (document.visibilityState !== "hidden") {
        setNowMs(Date.now());
      }
    };
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", onVisibility);
    }
    return () => {
      window.clearInterval(timer);
      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onVisibility);
      }
    };
  }, [enabled]);

  return nowMs;
}

export function formatLoadDurationSummary(
  model: Pick<LocalModel, "cold_load" | "load_duration_ms">,
  t: Translate,
): string | undefined {
  if (model.load_duration_ms === undefined || model.load_duration_ms < 0) {
    return undefined;
  }
  const duration = formatLatencyMs(model.load_duration_ms);
  if (model.cold_load === true) return t(m.loadDurationCold, { duration });
  if (model.cold_load === false) return t(m.loadDurationWarm, { duration });
  return t(m.loadDurationPlain, { duration });
}

export function formatLoadDurationFact(
  model: Pick<LocalModel, "cold_load" | "load_duration_ms">,
  t: Translate,
): string | undefined {
  if (model.load_duration_ms === undefined || model.load_duration_ms < 0) {
    return undefined;
  }
  const duration = formatLatencyMs(model.load_duration_ms);
  if (model.cold_load === true) return t(m.loadDurationFactCold, { duration });
  if (model.cold_load === false) return t(m.loadDurationFactWarm, { duration });
  return duration;
}

function AnomalyPill({ anomaly }: { readonly anomaly: ModelTelemetryAnomaly }) {
  const t = useT();
  if (anomaly.kind === "thermal") {
    const critical = anomaly.tempC >= 92;
    return (
      <span
        className={cn(
          "inline-flex h-5 items-center gap-1 rounded-full px-2 text-[11px] font-medium tabular-nums",
          critical
            ? "bg-[var(--app-status-danger-surface)] text-app-danger"
            : "bg-[var(--app-status-warning-surface)] text-app-warning",
        )}
        data-telemetry-anomaly="thermal"
        title={t(m.anomalyThermalTooltip, { temp: anomaly.tempC })}
      >
        <Icon icon={Alert02Icon} size={11} />
        <span>{t(m.anomalyThermalPill, { temp: anomaly.tempC })}</span>
      </span>
    );
  }
  if (anomaly.kind === "wddm_spill") {
    const size = formatGigabytes(anomaly.spillBytes, t);
    return (
      <span
        className="inline-flex h-5 items-center gap-1 rounded-full bg-[var(--app-status-warning-surface)] px-2 text-[11px] font-medium tabular-nums text-app-warning"
        data-telemetry-anomaly="wddm_spill"
        title={t(m.anomalyWddmSpillTooltip, { size })}
      >
        <Icon icon={Alert02Icon} size={11} />
        <span>{t(m.anomalyWddmSpillPill, { size })}</span>
      </span>
    );
  }
  return (
    <span
      className="inline-flex h-5 items-center gap-1 rounded-full bg-[var(--app-status-warning-surface)] px-2 text-[11px] font-medium text-app-warning"
      data-telemetry-anomaly="io_bound"
      title={t(m.anomalyIoBoundTooltip)}
    >
      <Icon icon={Alert02Icon} size={11} />
      <span>{t(m.anomalyIoBoundPill)}</span>
    </span>
  );
}

/**
 * Compact, calm telemetry and lifecycle strip rendered beneath the header of a
 * loaded local model row whenever live 1 Hz telemetry, rolling cross-runtime
 * TTFT, load timings, or uptime/auto-standby metadata exist.
 */
export function LoadedModelTelemetryStrip({
  crossRuntimeTelemetry,
  liveTelemetry,
  model,
  observedAt,
  offline,
}: {
  readonly crossRuntimeTelemetry?: LiveModelTelemetry;
  readonly liveTelemetry?: ModelLiveTelemetry;
  readonly model: LocalModel;
  readonly observedAt?: string;
  readonly offline: boolean;
}) {
  const t = useT();
  const breakdownId = useId();
  const [breakdownOpen, setBreakdownOpen] = useState(false);

  const hasClockFields = Boolean(
    model.uptime_s !== undefined ||
    model.idle_remaining_seconds !== undefined ||
    model.loaded_at,
  );
  const nowMs = useLifecycleNow(hasClockFields && !offline);
  const clock = computeModelLifecycleClock(model, observedAt, nowMs, offline);
  const breakdownPhases = buildLoadBreakdownPhases(model.load_breakdown_ms);
  const loadSummary = formatLoadDurationSummary(model, t);

  const hasLiveDecode =
    liveTelemetry?.decodeTokS !== null &&
    liveTelemetry?.decodeTokS !== undefined;
  const hasThinkingSplit = Boolean(
    crossRuntimeTelemetry &&
    (crossRuntimeTelemetry.p50_thinking_ttft_ms !== undefined ||
      crossRuntimeTelemetry.p50_visible_ttft_ms !== undefined),
  );
  const effectiveTtftMs =
    liveTelemetry?.p50TtftMs ?? crossRuntimeTelemetry?.p50_ttft_ms ?? null;
  const effectivePrefixHitPct =
    liveTelemetry?.prefixHitPct ??
    (crossRuntimeTelemetry?.prefix_cache_hit_pct !== undefined
      ? Math.round(crossRuntimeTelemetry.prefix_cache_hit_pct)
      : null);
  const hasSlots = Boolean(liveTelemetry && liveTelemetry.maxSlots !== null);
  const hasKvCache =
    liveTelemetry?.kvCacheUsagePct !== null &&
    liveTelemetry?.kvCacheUsagePct !== undefined;
  const hasAnomalies = Boolean(liveTelemetry && liveTelemetry.anomalies.length);

  const hasLifecycle = Boolean(
    loadSummary ||
    clock.uptimeSeconds !== undefined ||
    clock.activeLeases > 0 ||
    clock.idleRemainingSeconds !== undefined,
  );
  const hasTelemetryMetrics = Boolean(
    hasLiveDecode ||
    hasThinkingSplit ||
    (effectiveTtftMs !== null && effectiveTtftMs > 0) ||
    hasSlots ||
    hasKvCache ||
    effectivePrefixHitPct !== null ||
    hasAnomalies,
  );

  if (!hasTelemetryMetrics && !hasLifecycle) return null;

  const slotLabel =
    liveTelemetry && liveTelemetry.maxSlots !== null
      ? liveTelemetry.activeSlots > 0
        ? t(m.liveSlotsActive, {
            active: liveTelemetry.activeSlots,
            max: liveTelemetry.maxSlots,
            phase: t(PHASE_LABELS[liveTelemetry.phase]),
          })
        : t(m.liveSlotsIdle, { count: liveTelemetry.maxSlots })
      : undefined;

  return (
    <div
      className="border-t border-border/35 bg-muted/[0.16] px-4 py-2 text-[11.5px] tabular-nums text-muted-foreground"
      data-live-telemetry-strip=""
    >
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1.5">
        {hasTelemetryMetrics ? (
          <div className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1">
            {hasLiveDecode && liveTelemetry ? (
              <span
                className="inline-flex items-center gap-1.5 font-medium text-foreground"
                data-live-decode=""
                title={t(m.liveDecodeTooltip)}
              >
                <span
                  aria-hidden
                  className="size-1.5 shrink-0 rounded-full bg-app-success"
                />
                <span>{formatLiveTokS(liveTelemetry.decodeTokS)}</span>
                <span className="inline-flex h-4 items-center rounded bg-[var(--app-status-success-surface)] px-1.5 text-[10px] font-medium text-app-success">
                  {t(m.liveBadge)}
                </span>
              </span>
            ) : null}
            {hasThinkingSplit && crossRuntimeTelemetry ? (
              <span
                className="inline-flex items-center gap-1 text-foreground/85"
                data-thinking-ttft-split=""
              >
                <span>
                  {t(m.telemetryThinkShort, {
                    time: formatLatencyMs(
                      crossRuntimeTelemetry.p50_thinking_ttft_ms,
                    ),
                  })}
                </span>
                <span aria-hidden className="text-muted-foreground/45">
                  ·
                </span>
                <span>
                  {t(m.telemetryVisibleShort, {
                    time: formatLatencyMs(
                      crossRuntimeTelemetry.p50_visible_ttft_ms,
                    ),
                  })}
                </span>
                <Hint
                  align="start"
                  floating
                  placement="top"
                  text={t(m.telemetryThinkingTooltip)}
                >
                  <span
                    aria-hidden
                    className="inline-flex size-3.5 shrink-0 items-center justify-center text-muted-foreground/60 hover:text-muted-foreground"
                  >
                    <Icon icon={InformationCircleIcon} size={11} />
                  </span>
                </Hint>
              </span>
            ) : effectiveTtftMs !== null && effectiveTtftMs > 0 ? (
              <span data-live-ttft="" title={t(m.liveTtftTooltip)}>
                {t(m.liveTtftLabel, {
                  time: formatLatencyMs(effectiveTtftMs),
                })}
              </span>
            ) : null}
            {slotLabel ? (
              <span
                className={cn(
                  liveTelemetry &&
                    liveTelemetry.activeSlots > 0 &&
                    "font-medium text-foreground/90",
                )}
                data-live-slots=""
              >
                {slotLabel}
              </span>
            ) : null}
            {hasKvCache &&
            liveTelemetry &&
            liveTelemetry.kvCacheUsagePct !== null ? (
              <span data-live-kv-cache="" title={t(m.liveKvCacheTooltip)}>
                {t(m.liveKvCacheLabel, {
                  percent: liveTelemetry.kvCacheUsagePct,
                })}
              </span>
            ) : null}
            {effectivePrefixHitPct !== null ? (
              <span data-live-prefix-hit="" title={t(m.livePrefixHitTooltip)}>
                {t(m.livePrefixHitLabel, { percent: effectivePrefixHitPct })}
              </span>
            ) : null}
            {hasAnomalies && liveTelemetry
              ? liveTelemetry.anomalies.map((anomaly) => (
                  <AnomalyPill anomaly={anomaly} key={anomaly.kind} />
                ))
              : null}
          </div>
        ) : null}

        {hasLifecycle ? (
          <div
            className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1 text-muted-foreground"
            data-lifecycle-summary=""
          >
            {loadSummary ? (
              breakdownPhases.length > 0 ? (
                <button
                  aria-controls={breakdownId}
                  aria-expanded={breakdownOpen}
                  className="inline-flex items-center gap-1 rounded px-1 -mx-1 py-0.5 text-[11.5px] text-muted-foreground transition-colors hover:bg-muted/60 hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                  data-load-breakdown-toggle=""
                  onClick={(event) => {
                    event.stopPropagation();
                    setBreakdownOpen((open) => !open);
                  }}
                  type="button"
                >
                  <span>{loadSummary}</span>
                  <Icon
                    className={cn(
                      "transition-transform duration-150 motion-reduce:transition-none",
                      breakdownOpen && "rotate-180",
                    )}
                    icon={ArrowDown01Icon}
                    size={11}
                  />
                </button>
              ) : (
                <span data-load-duration="">{loadSummary}</span>
              )
            ) : null}
            {clock.uptimeSeconds !== undefined ? (
              <span data-model-uptime="">
                {t(m.runningFor, {
                  duration: formatCompactDuration(clock.uptimeSeconds, t),
                })}
              </span>
            ) : null}
            {clock.activeLeases > 0 ? (
              <span
                className="font-medium text-app-success"
                data-active-leases=""
              >
                {t(m.activeLeaseCount, { count: clock.activeLeases })}
              </span>
            ) : clock.idleRemainingSeconds !== undefined ? (
              <span
                data-idle-countdown=""
                title={
                  clock.idleUnloadSeconds !== undefined
                    ? t(m.idleUnloadTtlHint, {
                        duration: formatCompactDuration(
                          clock.idleUnloadSeconds,
                          t,
                        ),
                      })
                    : undefined
                }
              >
                {clock.idleRemainingSeconds > 0
                  ? t(m.standbyIn, {
                      duration: formatCompactDuration(
                        clock.idleRemainingSeconds,
                        t,
                        "ceil",
                      ),
                    })
                  : t(m.standbyImminent)}
              </span>
            ) : null}
          </div>
        ) : null}
      </div>

      {breakdownOpen && breakdownPhases.length > 0 ? (
        <div
          className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 border-t border-border/35 pt-1.5 text-[11px] text-muted-foreground"
          data-load-breakdown-panel=""
          id={breakdownId}
        >
          {breakdownPhases.map((phase) => (
            <span className="inline-flex items-center gap-1" key={phase.key}>
              <span className="text-muted-foreground/80">
                {t(BREAKDOWN_LABELS[phase.key])}
              </span>
              <span className="font-medium text-foreground/85">
                {formatLatencyMs(phase.ms)}
              </span>
            </span>
          ))}
        </div>
      ) : null}
    </div>
  );
}

/**
 * Expanded load-phase breakdown + ticking uptime/standby + concurrency probe
 * metadata rendered inside `ModelFacts`.
 */
export function ModelLifecycleFacts({
  model,
  observedAt,
  offline,
}: {
  readonly model: LocalModel;
  readonly observedAt?: string;
  readonly offline: boolean;
}) {
  const translation = useTranslation();
  const { t } = translation;
  const hasClockFields = Boolean(
    model.state === "loaded" &&
    (model.uptime_s !== undefined ||
      model.idle_remaining_seconds !== undefined ||
      model.loaded_at),
  );
  const nowMs = useLifecycleNow(hasClockFields && !offline);
  const clock = computeModelLifecycleClock(model, observedAt, nowMs, offline);
  const loadFact = formatLoadDurationFact(model, t);
  const breakdownPhases = buildLoadBreakdownPhases(model.load_breakdown_ms);
  const totalPhaseMs = breakdownPhases.reduce((sum, item) => sum + item.ms, 0);
  const probe = model.concurrency_probe;

  const uptimeText =
    model.state === "loaded"
      ? [
          clock.uptimeSeconds !== undefined
            ? t(m.runningFor, {
                duration: formatCompactDuration(clock.uptimeSeconds, t),
              })
            : undefined,
          clock.activeLeases > 0
            ? t(m.activeLeaseCount, { count: clock.activeLeases })
            : clock.idleRemainingSeconds !== undefined
              ? clock.idleRemainingSeconds > 0
                ? t(m.standbyIn, {
                    duration: formatCompactDuration(
                      clock.idleRemainingSeconds,
                      t,
                      "ceil",
                    ),
                  })
                : t(m.standbyImminent)
              : undefined,
        ]
          .filter(Boolean)
          .join(" · ")
      : "";
  const uptimeSubline =
    model.state === "loaded" && clock.idleUnloadSeconds !== undefined
      ? t(m.idleUnloadTtlHint, {
          duration: formatCompactDuration(clock.idleUnloadSeconds, t),
        })
      : undefined;

  const probePrimary =
    probe &&
    (probe.configured_concurrency !== undefined ||
      probe.detected_concurrency !== undefined)
      ? t(m.concurrencyProbeSummary, {
          configured: probe.configured_concurrency ?? "\u2014",
          detected: probe.detected_concurrency ?? "\u2014",
        })
      : undefined;
  const probeSubline = probe
    ? probe.baseline_ms !== undefined && probe.probed_at
      ? t(m.concurrencyProbeSubline, {
          latency: formatLatencyMs(probe.baseline_ms),
          time: relativeTime(probe.probed_at, translation),
        })
      : probe.baseline_ms !== undefined
        ? t(m.concurrencyProbeBaselineOnly, {
            latency: formatLatencyMs(probe.baseline_ms),
          })
        : probe.probed_at
          ? relativeTime(probe.probed_at, translation)
          : undefined
    : undefined;

  const hasAny = Boolean(
    loadFact || breakdownPhases.length > 0 || uptimeText || probePrimary,
  );
  if (!hasAny) return null;

  return (
    <div
      className="space-y-3 border-t border-border/40 pt-3.5"
      data-model-lifecycle-facts=""
    >
      <div className="grid grid-cols-1 gap-x-6 gap-y-3 sm:grid-cols-3">
        {loadFact ? (
          <div className="min-w-0">
            <span className="block text-[11px] text-muted-foreground/80">
              {t(m.factLoadTime)}
            </span>
            <span className="mt-0.5 block text-xs font-medium tabular-nums text-foreground/90">
              {loadFact}
            </span>
          </div>
        ) : null}
        {uptimeText ? (
          <div className="min-w-0">
            <span className="block text-[11px] text-muted-foreground/80">
              {t(m.factUptime)}
            </span>
            <span className="mt-0.5 block text-xs font-medium tabular-nums text-foreground/90">
              {uptimeText}
            </span>
            {uptimeSubline ? (
              <span className="mt-0.5 block text-[11px] text-muted-foreground/75">
                {uptimeSubline}
              </span>
            ) : null}
          </div>
        ) : null}
        {probePrimary ? (
          <div className="min-w-0" data-concurrency-probe-fact="">
            <span className="block text-[11px] text-muted-foreground/80">
              {t(m.factConcurrencyProbe)}
            </span>
            <span className="mt-0.5 block text-xs font-medium tabular-nums text-foreground/90">
              {probePrimary}
            </span>
            {probeSubline ? (
              <span className="mt-0.5 block text-[11px] tabular-nums text-muted-foreground/75">
                {probeSubline}
              </span>
            ) : null}
          </div>
        ) : null}
      </div>

      {breakdownPhases.length > 0 ? (
        <div className="space-y-1.5" data-facts-load-breakdown="">
          {totalPhaseMs > 0 ? (
            <div
              aria-hidden
              className="flex h-1.5 w-full overflow-hidden rounded-full bg-muted/80"
            >
              {breakdownPhases.map((phase, index) => {
                const widthPct = Math.max(2, (phase.ms / totalPhaseMs) * 100);
                const tones = [
                  "bg-rain-500/80",
                  "bg-foreground/55",
                  "bg-lichen-500/80",
                  "bg-bluebell-500/80",
                  "bg-muted-foreground/55",
                  "bg-lavender-500/80",
                ];
                return (
                  <span
                    className={cn(
                      "h-full border-r border-card last:border-r-0",
                      tones[index % tones.length],
                    )}
                    key={phase.key}
                    style={{ width: `${widthPct}%` }}
                    title={`${t(BREAKDOWN_LABELS[phase.key])}: ${formatLatencyMs(phase.ms)}`}
                  />
                );
              })}
            </div>
          ) : null}
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] tabular-nums text-muted-foreground">
            {breakdownPhases.map((phase) => (
              <span className="inline-flex items-center gap-1" key={phase.key}>
                <span>{t(BREAKDOWN_LABELS[phase.key])}</span>
                <span className="font-medium text-foreground/85">
                  {formatLatencyMs(phase.ms)}
                </span>
              </span>
            ))}
          </div>
        </div>
      ) : null}
    </div>
  );
}
