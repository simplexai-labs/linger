import {
  Activity01Icon,
  ArrowDown01Icon,
  InformationCircleIcon,
} from "@hugeicons/core-free-icons";
import { useId, useState } from "react";

import { AutoHeight } from "@/components/ui/auto-height";
import { Icon } from "@/components/ui/icon";
import { Hint } from "@/features/local-computer/computer-hint";
import { appNames } from "@/features/local-computer/computer-readiness";
import { relativeTime } from "@/features/local-computer/computer-relative-time";
import { RuntimeLogo } from "@/features/local-computer/runtime-logo";
import type { Message } from "@/i18n/messages";
import { useT, useTranslation } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { localModelsMessages as m } from "./local-models.messages";
import {
  formatCompactTokens,
  formatLatencyMs,
  formatLiveTokS,
  formatRatePct,
} from "./local-model-telemetry";
import {
  MODEL_TELEMETRY_WINDOWS,
  type LiveModelTelemetry,
  type LocalComputerModelTelemetryView,
  type ModelRuntimeQueueState,
  type ModelTelemetryGranularity,
  type ModelTelemetryUsageWindow,
  type ModelUsageTotal,
} from "./model-telemetry-queries";

const WINDOW_LABELS: Record<ModelTelemetryUsageWindow, Message<string>> = {
  "24h": m.telemetryWindow24h,
  "30d": m.telemetryWindow30d,
  "7d": m.telemetryWindow7d,
  all: m.telemetryWindowAll,
};

const GRANULARITY_LABELS: Record<ModelTelemetryGranularity, Message<string>> = {
  block: m.telemetryGranularityBlock,
  delta: m.telemetryGranularityDelta,
  item: m.telemetryGranularityItem,
};

function totalUsageTokens(rows: readonly ModelUsageTotal[]): number {
  let sum = 0;
  for (const row of rows) {
    sum +=
      row.input_tokens +
      row.output_tokens +
      row.cache_read_tokens +
      row.cache_write_tokens;
  }
  return sum;
}

function RuntimeQueueChip({
  runtime,
}: {
  readonly runtime: ModelRuntimeQueueState;
}) {
  const t = useT();
  const hasLoad = runtime.active > 0 || runtime.waiting > 0;
  return (
    <div
      className="flex flex-wrap items-center gap-x-2 gap-y-1 rounded-xl border border-border/55 bg-muted/30 px-3 py-2 text-xs tabular-nums"
      data-runtime-queue={runtime.runtime}
    >
      <span className="inline-flex items-center gap-1.5 font-medium text-foreground">
        <RuntimeLogo active={hasLoad} size={14} type={runtime.runtime} />
        <span>{appNames[runtime.runtime]}</span>
      </span>
      <span
        className={cn(
          "font-medium",
          runtime.active > 0 ? "text-app-success" : "text-muted-foreground",
        )}
      >
        {t(m.telemetryQueueActiveLimit, {
          active: runtime.active,
          limit: runtime.limit,
        })}
      </span>
      {runtime.waiting > 0 ? (
        <span className="font-medium text-app-warning">
          {t(m.telemetryQueueWaiting, { count: runtime.waiting })}
        </span>
      ) : null}
      {runtime.suspended > 0 ? (
        <span className="text-muted-foreground">
          {t(m.telemetryQueueSuspended, { count: runtime.suspended })}
        </span>
      ) : null}
      {runtime.probing !== undefined ? (
        <span className="inline-flex h-4.5 items-center rounded bg-[var(--app-mention-surface)] px-1.5 text-[10.5px] font-medium text-app-info">
          {t(m.telemetryQueueProbing, { target: runtime.probing })}
        </span>
      ) : null}
      {runtime.ceiling !== undefined ? (
        <span className="inline-flex h-4.5 items-center rounded bg-muted px-1.5 text-[10.5px] text-muted-foreground">
          {t(m.telemetryQueueCeiling, { ceiling: runtime.ceiling })}
        </span>
      ) : null}
    </div>
  );
}

function LiveModelRow({ item }: { readonly item: LiveModelTelemetry }) {
  const t = useT();
  const hasThinkingSplit =
    item.p50_thinking_ttft_ms !== undefined ||
    item.p50_visible_ttft_ms !== undefined;
  const hasErrors = item.error_rate_pct > 0 || item.timeout_rate_pct > 0;
  const highErrorRate = item.error_rate_pct >= 10 || item.timeout_rate_pct >= 5;

  const ttftDisplay =
    item.p50_ttft_ms !== undefined || item.p95_ttft_ms !== undefined
      ? `${formatLatencyMs(item.p50_ttft_ms)} / ${formatLatencyMs(item.p95_ttft_ms)}`
      : "\u2014";

  return (
    <div
      className="grid grid-cols-1 gap-2 px-4 py-3 text-xs tabular-nums @2xl:grid-cols-[minmax(0,1.6fr)_minmax(0,1fr)_minmax(0,1.25fr)_minmax(0,0.75fr)_minmax(0,0.65fr)_minmax(0,0.75fr)] @2xl:items-center @2xl:gap-3"
      data-live-model-row=""
    >
      <div className="min-w-0">
        <div className="flex min-w-0 items-center gap-2">
          <RuntimeLogo active size={14} type={item.runtime} />
          <span
            className="min-w-0 truncate font-medium text-foreground"
            title={item.model}
          >
            {item.model}
          </span>
        </div>
        <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 pl-[22px] text-[11px] text-muted-foreground">
          <span>{appNames[item.runtime]}</span>
          <span aria-hidden className="text-muted-foreground/45">
            ·
          </span>
          <span>
            {t(m.telemetrySamplesCount, { count: item.sample_count })}
          </span>
          <span
            className="inline-flex h-4 items-center rounded bg-muted/80 px-1.5 text-[10px] font-medium text-muted-foreground"
            title={t(m.telemetryGranularityTooltip)}
          >
            {t(GRANULARITY_LABELS[item.granularity])}
          </span>
        </div>
      </div>

      <div className="grid grid-cols-2 gap-x-4 gap-y-2 pl-[22px] @2xl:contents @2xl:pl-0">
        <div className="min-w-0">
          <span className="block text-[10.5px] text-muted-foreground @2xl:hidden">
            {t(m.telemetryColTtft)}
          </span>
          <span className="font-medium text-foreground/90">{ttftDisplay}</span>
        </div>

        <div className="min-w-0">
          <span className="block text-[10.5px] text-muted-foreground @2xl:hidden">
            {t(m.telemetryColThinkingVsVisible)}
          </span>
          {hasThinkingSplit ? (
            <span className="flex flex-col gap-0.5 leading-snug">
              <span className="text-foreground/90">
                {t(m.telemetryThinkShort, {
                  time: formatLatencyMs(item.p50_thinking_ttft_ms),
                })}
              </span>
              <span className="text-muted-foreground">
                {t(m.telemetryVisibleShort, {
                  time: formatLatencyMs(item.p50_visible_ttft_ms),
                })}
              </span>
            </span>
          ) : (
            <span className="text-muted-foreground">{"\u2014"}</span>
          )}
        </div>

        <div className="min-w-0">
          <span className="block text-[10.5px] text-muted-foreground @2xl:hidden">
            {t(m.telemetryColDecode)}
          </span>
          <span
            className={cn(
              item.p50_decode_tok_s !== undefined
                ? "font-medium text-foreground/90"
                : "text-muted-foreground",
            )}
          >
            {formatLiveTokS(item.p50_decode_tok_s)}
          </span>
        </div>

        <div className="min-w-0">
          <span className="block text-[10.5px] text-muted-foreground @2xl:hidden">
            {t(m.telemetryColPrefixHit)}
          </span>
          <span
            className={cn(
              item.prefix_cache_hit_pct !== undefined
                ? "text-foreground/90"
                : "text-muted-foreground",
            )}
          >
            {item.prefix_cache_hit_pct !== undefined
              ? `${Math.round(item.prefix_cache_hit_pct)}%`
              : "\u2014"}
          </span>
        </div>

        <div className="min-w-0">
          <span className="block text-[10.5px] text-muted-foreground @2xl:hidden">
            {t(m.telemetryColErrors)}
          </span>
          <span
            className={cn(
              "inline-flex flex-wrap items-center gap-1",
              hasErrors
                ? highErrorRate
                  ? "font-medium text-app-danger"
                  : "font-medium text-app-warning"
                : "text-muted-foreground",
            )}
            data-error-rate={item.error_rate_pct}
          >
            <span>{formatRatePct(item.error_rate_pct)}</span>
            {item.timeout_rate_pct > 0 ? (
              <span className="text-[11px]">
                (
                {t(m.telemetryTimeoutShort, {
                  rate: formatRatePct(item.timeout_rate_pct),
                })}
                )
              </span>
            ) : null}
          </span>
        </div>
      </div>
    </div>
  );
}

function UsageTotalRow({ row }: { readonly row: ModelUsageTotal }) {
  const translation = useTranslation();
  const { t } = translation;
  const cacheHitLabel =
    row.prefix_cache_hit_pct !== undefined
      ? ` (${Math.round(row.prefix_cache_hit_pct)}%)`
      : "";

  return (
    <div
      className="grid grid-cols-1 gap-2 px-4 py-3 text-xs tabular-nums @2xl:grid-cols-[minmax(0,1.7fr)_minmax(0,0.65fr)_minmax(0,0.65fr)_minmax(0,0.7fr)_minmax(0,0.95fr)_minmax(0,0.9fr)] @2xl:items-center @2xl:gap-3"
      data-usage-total-row=""
    >
      <div className="min-w-0">
        <div className="flex min-w-0 items-center gap-2">
          <span className="inline-flex h-4.5 shrink-0 items-center rounded bg-muted/85 px-1.5 font-mono text-[10.5px] font-medium text-muted-foreground">
            {row.provider}
          </span>
          <span
            className="min-w-0 truncate font-medium text-foreground"
            title={row.model}
          >
            {row.model}
          </span>
        </div>
        <div className="mt-1 flex flex-wrap items-center gap-x-2 text-[11px] text-muted-foreground @2xl:hidden">
          <span>{t(m.telemetryUsageRunCount, { count: row.run_count })}</span>
          <span aria-hidden className="text-muted-foreground/45">
            ·
          </span>
          <span>{relativeTime(row.last_used_at, translation)}</span>
        </div>
      </div>

      <div className="grid grid-cols-2 gap-x-4 gap-y-2 @2xl:contents">
        <div className="min-w-0">
          <span className="block text-[10.5px] text-muted-foreground @2xl:hidden">
            {t(m.telemetryUsageColInput)}
          </span>
          <span className="font-medium text-foreground/90">
            {formatCompactTokens(row.input_tokens)}
          </span>
        </div>

        <div className="min-w-0">
          <span className="block text-[10.5px] text-muted-foreground @2xl:hidden">
            {t(m.telemetryUsageColOutput)}
          </span>
          <span className="font-medium text-foreground/90">
            {formatCompactTokens(row.output_tokens)}
          </span>
        </div>

        <div className="min-w-0">
          <span className="block text-[10.5px] text-muted-foreground @2xl:hidden">
            {t(m.telemetryUsageColReasoning)}
          </span>
          <span
            className={cn(
              row.reasoning_tokens > 0
                ? "text-foreground/90"
                : "text-muted-foreground",
            )}
          >
            {row.reasoning_tokens > 0
              ? formatCompactTokens(row.reasoning_tokens)
              : "\u2014"}
          </span>
        </div>

        <div className="min-w-0">
          <span className="block text-[10.5px] text-muted-foreground @2xl:hidden">
            {t(m.telemetryUsageColCacheRead)}
          </span>
          <span
            className={cn(
              row.cache_read_tokens > 0
                ? "text-foreground/90"
                : "text-muted-foreground",
            )}
          >
            {row.cache_read_tokens > 0
              ? `${formatCompactTokens(row.cache_read_tokens)}${cacheHitLabel}`
              : "\u2014"}
          </span>
        </div>

        <div className="hidden min-w-0 text-right text-muted-foreground @2xl:block">
          <span className="block font-medium text-foreground/85">
            {t(m.telemetryUsageRunCount, { count: row.run_count })}
          </span>
          <span className="block text-[11px] text-muted-foreground">
            {relativeTime(row.last_used_at, translation)}
          </span>
        </div>
      </div>
    </div>
  );
}

export interface ModelTelemetrySectionProps {
  readonly data?: LocalComputerModelTelemetryView;
  readonly isFetching?: boolean;
  readonly offline: boolean;
  readonly onWindowChange: (window: ModelTelemetryUsageWindow) => void;
  readonly window: ModelTelemetryUsageWindow;
}

/**
 * Lazy-loaded collapsible section on `Settings -> Models` presenting live
 * cross-runtime queues, 60-minute rolling inference metrics (TTFT P50/P95,
 * Thinking vs Visible TTFT, decode TPS, prefix cache, error/timeout rates),
 * and tenant-scoped historical token usage across Local, BYOK, and Subscription.
 */
export function ModelTelemetrySection({
  data,
  isFetching = false,
  offline,
  onWindowChange,
  window,
}: ModelTelemetrySectionProps) {
  const t = useT();
  const panelId = useId();
  const [userExpanded, setUserExpanded] = useState<boolean | null>(null);

  if (!data) return null;

  const hasContent =
    data.runtimes.length > 0 ||
    data.live_models.length > 0 ||
    data.usage_totals.length > 0;
  const expanded = userExpanded ?? hasContent;
  const isOffline = offline || !data.online;
  const totalTokens = totalUsageTokens(data.usage_totals);

  const summaryParts = [
    data.runtimes.length > 0
      ? t(m.telemetrySummaryRuntimes, { count: data.runtimes.length })
      : undefined,
    data.live_models.length > 0
      ? t(m.telemetrySummaryModels, { count: data.live_models.length })
      : undefined,
    totalTokens > 0
      ? t(m.telemetrySummaryTokens, {
          tokens: formatCompactTokens(totalTokens),
          window: t(WINDOW_LABELS[window]),
        })
      : undefined,
  ].filter(Boolean);

  return (
    <section
      aria-label={t(m.telemetrySectionRegion)}
      className="@container mt-6 overflow-hidden rounded-2xl bg-card shadow-sm"
      data-model-telemetry-section=""
    >
      <button
        aria-controls={panelId}
        aria-expanded={expanded}
        className="flex w-full items-center justify-between gap-3 px-4 py-3 text-left transition-colors hover:bg-muted/30 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
        onClick={() => setUserExpanded(!expanded)}
        type="button"
      >
        <div className="flex min-w-0 flex-1 items-center gap-2">
          <Icon
            className="shrink-0 text-muted-foreground"
            icon={Activity01Icon}
            size={15}
          />
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
              <h2 className="text-[13px] font-medium text-foreground">
                {t(m.telemetrySectionTitle)}
              </h2>
              {summaryParts.length > 0 ? (
                <span className="text-xs tabular-nums text-muted-foreground">
                  {summaryParts.join(" · ")}
                </span>
              ) : null}
            </div>
          </div>
        </div>
        <Icon
          className={cn(
            "shrink-0 text-muted-foreground/70 transition-transform duration-150 motion-reduce:transition-none",
            !expanded && "-rotate-90",
          )}
          icon={ArrowDown01Icon}
          size={14}
        />
      </button>

      {expanded ? (
        <AutoHeight appear={userExpanded !== null}>
          <div
            className="divide-y divide-border/50 border-t border-border/50"
            id={panelId}
          >
            {isOffline ? (
              <div
                className="flex items-center gap-2 bg-muted/30 px-4 py-2.5 text-xs text-muted-foreground"
                data-telemetry-offline-notice=""
              >
                <Icon
                  className="shrink-0"
                  icon={InformationCircleIcon}
                  size={14}
                />
                <span>{t(m.telemetryOfflineNotice)}</span>
              </div>
            ) : null}

            {data.runtimes.length > 0 ? (
              <div className="px-4 py-3.5" data-telemetry-runtime-queues="">
                <h3 className="text-[11px] font-medium text-muted-foreground">
                  {t(m.telemetryRuntimeQueuesTitle)}
                </h3>
                <div className="mt-2 flex flex-wrap items-center gap-2">
                  {data.runtimes.map((runtime) => (
                    <RuntimeQueueChip key={runtime.runtime} runtime={runtime} />
                  ))}
                </div>
              </div>
            ) : null}

            {!isOffline || data.live_models.length > 0 ? (
              <div data-telemetry-recent-perf="">
                <div className="flex flex-wrap items-center justify-between gap-2 px-4 py-3">
                  <h3 className="text-[11px] font-medium text-muted-foreground">
                    {t(m.telemetryRecentPerfTitle)}
                  </h3>
                  {data.live_models.length > 0 ? (
                    <Hint
                      align="end"
                      floating
                      placement="top"
                      text={t(m.telemetryThinkingTooltip)}
                    >
                      <span className="inline-flex items-center gap-1 text-[11px] text-muted-foreground hover:text-foreground">
                        <span>{t(m.telemetryColThinkingVsVisible)}</span>
                        <Icon icon={InformationCircleIcon} size={12} />
                      </span>
                    </Hint>
                  ) : null}
                </div>
                {data.live_models.length > 0 ? (
                  <>
                    <div className="hidden grid-cols-[minmax(0,1.6fr)_minmax(0,1fr)_minmax(0,1.25fr)_minmax(0,0.75fr)_minmax(0,0.65fr)_minmax(0,0.75fr)] gap-3 border-y border-border/40 bg-muted/20 px-4 py-1.5 text-[11px] font-medium text-muted-foreground @2xl:grid">
                      <span>{t(m.telemetryColModel)}</span>
                      <span>{t(m.telemetryColTtft)}</span>
                      <span>{t(m.telemetryColThinkingVsVisible)}</span>
                      <span>{t(m.telemetryColDecode)}</span>
                      <span>{t(m.telemetryColPrefixHit)}</span>
                      <span>{t(m.telemetryColErrors)}</span>
                    </div>
                    <div className="divide-y divide-border/40">
                      {data.live_models.map((item) => (
                        <LiveModelRow
                          item={item}
                          key={`${item.runtime}:${item.model}`}
                        />
                      ))}
                    </div>
                  </>
                ) : (
                  <p className="px-4 pb-3.5 text-xs text-muted-foreground">
                    {t(m.telemetryRecentPerfEmpty)}
                  </p>
                )}
              </div>
            ) : null}

            <div
              className={cn(
                "transition-opacity duration-150 motion-reduce:transition-none",
                isFetching && "opacity-75",
              )}
              data-telemetry-usage-section=""
            >
              <div className="flex flex-wrap items-center justify-between gap-2 px-4 py-3">
                <h3 className="text-[11px] font-medium text-muted-foreground">
                  {t(m.telemetryUsageTitle)}
                </h3>
                <div
                  aria-label={t(m.telemetryUsageWindowLabel)}
                  className="inline-flex items-center gap-0.5 rounded-lg bg-muted/70 p-0.5"
                  role="group"
                >
                  {MODEL_TELEMETRY_WINDOWS.map((option) => {
                    const selected = option === window;
                    return (
                      <button
                        aria-pressed={selected}
                        className={cn(
                          "rounded-md px-2 py-1 text-[11px] font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
                          selected
                            ? "bg-card text-foreground shadow-outline"
                            : "text-muted-foreground hover:text-foreground",
                        )}
                        data-usage-window={option}
                        key={option}
                        onClick={() => {
                          setUserExpanded(true);
                          onWindowChange(option);
                        }}
                        type="button"
                      >
                        {t(WINDOW_LABELS[option])}
                      </button>
                    );
                  })}
                </div>
              </div>

              {data.usage_totals.length > 0 ? (
                <>
                  <div className="hidden grid-cols-[minmax(0,1.7fr)_minmax(0,0.65fr)_minmax(0,0.65fr)_minmax(0,0.7fr)_minmax(0,0.95fr)_minmax(0,0.9fr)] gap-3 border-y border-border/40 bg-muted/20 px-4 py-1.5 text-[11px] font-medium text-muted-foreground @2xl:grid">
                    <span>{t(m.telemetryUsageColModel)}</span>
                    <span>{t(m.telemetryUsageColInput)}</span>
                    <span>{t(m.telemetryUsageColOutput)}</span>
                    <span>{t(m.telemetryUsageColReasoning)}</span>
                    <span>{t(m.telemetryUsageColCacheRead)}</span>
                    <span className="text-right">
                      {t(m.telemetryUsageColRuns)}
                    </span>
                  </div>
                  <div className="divide-y divide-border/40">
                    {data.usage_totals.map((row) => (
                      <UsageTotalRow
                        key={`${row.provider}:${row.model}`}
                        row={row}
                      />
                    ))}
                  </div>
                </>
              ) : (
                <p
                  className="px-4 pb-4 text-xs text-muted-foreground"
                  data-telemetry-usage-empty=""
                >
                  {t(m.telemetryUsageEmpty)}
                </p>
              )}
            </div>
          </div>
        </AutoHeight>
      ) : null}
    </section>
  );
}

export default ModelTelemetrySection;
