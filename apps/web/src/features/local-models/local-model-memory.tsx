import {
  ArrowDown01Icon,
  Copy01Icon,
  Tick02Icon,
} from "@hugeicons/core-free-icons";
import { findRuntimeModelMatch } from "@linger/service-kit/local-pi-model";
import { useEffect, useId, useRef, useState } from "react";

import { AutoHeight } from "@/components/ui/auto-height";
import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import {
  appNames,
  runtimeStatusLabels,
} from "@/features/local-computer/computer-readiness";
import { RuntimeLogo } from "@/features/local-computer/runtime-logo";
import { reasoningEffortLabel } from "@/features/rooms/members/use-agent-model-selection";
import type { TeamHubLocalComputerPage } from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { localModelsMessages as m } from "./local-models.messages";
import type { LocalModelsView } from "./local-models-queries";
import {
  formatExternalHoldersInline,
  formatGigabytes,
  joinList,
  memorySummary,
  type ExternalMemoryHolder,
  type MemoryPoolGroupSummary,
} from "./local-models-rules";
import type { ModelSourceStatus } from "./model-source-queries";
import { selectCodeText } from "./model-storage-location";

/** Category colors from the Town Nature palette, one per loaded model. */
export const memoryModelSegmentColors = [
  "bg-rain-500",
  "bg-lichen-500",
  "bg-sun-500",
] as const;

/** Foundation components hold memory too, but are not model rows. */
export const memoryComponentSegmentColor = "bg-muted-foreground/45";
/** Closeable external desktop apps occupying pool memory. */
export const memoryExternalSegmentColor = "bg-app-warning/50";
/** Unaccounted driver, desktop, or engine overhead. */
export const memoryOverheadSegmentColor = "bg-muted-foreground/20";

interface CopyableCodeProps {
  readonly className?: string;
  readonly copyLabel?: string;
  readonly copiedLabel?: string;
  readonly label: string;
  readonly value: string;
}

/** Monospace identifier or URL with one-click copy and selection fallback. */
export function CopyableCode({
  className,
  copiedLabel,
  copyLabel,
  label,
  value,
}: CopyableCodeProps) {
  const t = useT();
  const [copiedValue, setCopiedValue] = useState<string | null>(null);
  const timerRef = useRef<number | undefined>(undefined);
  const codeRef = useRef<HTMLElement>(null);
  const copied = copiedValue === value;

  useEffect(
    () => () => {
      window.clearTimeout(timerRef.current);
    },
    [],
  );

  function markCopied() {
    window.clearTimeout(timerRef.current);
    setCopiedValue(value);
    timerRef.current = window.setTimeout(() => setCopiedValue(null), 1_500);
  }

  function copy() {
    const clipboard = navigator.clipboard;
    if (clipboard?.writeText) {
      void clipboard.writeText(value).then(
        () => markCopied(),
        () => selectCodeText(codeRef.current),
      );
      return;
    }
    selectCodeText(codeRef.current);
  }

  const ariaLabel = copied
    ? (copiedLabel ?? t(m.copiedValueOf, { label }))
    : (copyLabel ?? t(m.copyValueOf, { label }));

  return (
    <span
      className={cn(
        "inline-flex min-w-0 max-w-full items-center gap-1.5",
        className,
      )}
    >
      <code
        className="min-w-0 truncate rounded-sm bg-muted px-1.5 py-0.5 font-mono text-xs text-foreground"
        ref={codeRef}
        title={value}
      >
        {value}
      </code>
      <Button
        aria-label={ariaLabel}
        className={cn("shrink-0", copied && "text-app-success")}
        onClick={copy}
        size="compactIcon"
        title={copied ? t(commonMessages.copied) : ariaLabel}
        tone="ghost"
      >
        <Icon icon={copied ? Tick02Icon : Copy01Icon} size={14} />
      </Button>
    </span>
  );
}

/**
 * Discreet read-only disclosure for raw diagnostic `detail` strings inside
 * failure or unavailable panels. Collapsed by default with no debug-dump CTA.
 */
export function TechnicalDetailDisclosure({
  className,
  detail,
}: {
  readonly className?: string;
  readonly detail: string | undefined;
}) {
  const t = useT();
  const panelId = useId();
  const [open, setOpen] = useState(false);
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<number | undefined>(undefined);
  const preRef = useRef<HTMLPreElement>(null);
  const trimmed = detail?.trim();

  useEffect(
    () => () => {
      window.clearTimeout(timerRef.current);
    },
    [],
  );

  if (!trimmed) return null;

  function copyDetail() {
    if (!trimmed) return;
    const clipboard = navigator.clipboard;
    if (clipboard?.writeText) {
      void clipboard.writeText(trimmed).then(
        () => {
          window.clearTimeout(timerRef.current);
          setCopied(true);
          timerRef.current = window.setTimeout(() => setCopied(false), 1_500);
        },
        () => selectCodeText(preRef.current),
      );
      return;
    }
    selectCodeText(preRef.current);
  }

  return (
    <div className={cn("min-w-0", className)}>
      <button
        aria-controls={panelId}
        aria-expanded={open}
        className="inline-flex items-center gap-1 rounded-md py-0.5 text-[11px] font-medium text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
        data-technical-details-toggle=""
        onClick={() => setOpen((current) => !current)}
        type="button"
      >
        <Icon
          className={cn(
            "transition-transform duration-150 motion-reduce:transition-none",
            !open && "-rotate-90",
          )}
          icon={ArrowDown01Icon}
          size={12}
        />
        <span>{t(m.technicalDetails)}</span>
      </button>
      {open ? (
        <div
          className="mt-2 rounded-xl border border-border/60 bg-card/85 p-2.5 text-left"
          id={panelId}
        >
          <div className="mb-1.5 flex items-center justify-end">
            <Button
              aria-label={t(copied ? m.copiedDetails : m.copyDetails)}
              className={cn(
                "h-6 px-2 text-[11px]",
                copied && "text-app-success",
              )}
              onClick={copyDetail}
              size="compact"
              tone="ghost"
            >
              <Icon icon={copied ? Tick02Icon : Copy01Icon} size={12} />
              <span>{t(copied ? commonMessages.copied : m.copyDetails)}</span>
            </Button>
          </div>
          <pre
            className="max-h-40 overflow-auto whitespace-pre-wrap break-words font-mono text-[11px] leading-relaxed text-muted-foreground"
            ref={preRef}
          >
            {trimmed}
          </pre>
        </div>
      ) : null}
    </div>
  );
}

/** Computes safe bar segment widths for external holders scaled to `otherBytes`. */
export function externalSegmentWidths(
  holders: readonly ExternalMemoryHolder[],
  otherBytes: number,
  totalBytes: number,
): readonly {
  readonly bytes: number;
  readonly name: string;
  readonly widthPct: number;
}[] {
  if (!holders.length || otherBytes <= 0 || totalBytes <= 0) return [];
  const listedSum = holders.reduce((sum, holder) => sum + holder.bytes, 0);
  if (listedSum <= 0) return [];
  const scale = listedSum > otherBytes ? otherBytes / listedSum : 1;
  return holders.map((holder) => ({
    bytes: holder.bytes,
    name: holder.name,
    widthPct: Math.min(100, ((holder.bytes * scale) / totalBytes) * 100),
  }));
}

function GroupMemoryBar({
  group,
  label,
}: {
  readonly group: MemoryPoolGroupSummary;
  readonly label: string;
}) {
  const t = useT();
  const pct = (bytes: number) =>
    `${group.totalBytes ? Math.min(100, (bytes / group.totalBytes) * 100) : 0}%`;
  const componentTooltip =
    group.components.length > 0
      ? joinList(
          group.components.map((item) =>
            t(m.memoryExternalItem, {
              name: item.name,
              size: formatGigabytes(item.bytes, t),
            }),
          ),
          t,
        )
      : t(m.memoryComponentsTitle, {
          size: formatGigabytes(group.componentBytes, t),
        });
  const namedOtherBytes = Math.max(
    0,
    group.otherBytes - group.anonymousOtherBytes,
  );
  const externalSegments = externalSegmentWidths(
    group.externalHolders,
    namedOtherBytes,
    group.totalBytes,
  );

  return (
    <div
      aria-label={t(m.poolInUse, {
        pool: label,
        total: formatGigabytes(group.totalBytes, t),
        used: formatGigabytes(group.usedBytes, t),
      })}
      className="flex h-2 w-full overflow-hidden rounded-full bg-muted/80"
      role="img"
    >
      {group.models.map((item, index) => (
        <span
          className={cn(
            "h-full border-r-2 border-card transition-[width] duration-200 last:border-r-0 motion-reduce:transition-none",
            memoryModelSegmentColors[index % memoryModelSegmentColors.length],
          )}
          key={item.id}
          style={{ width: pct(item.bytes) }}
          title={t(m.memoryExternalItem, {
            name: item.name,
            size: formatGigabytes(item.bytes, t),
          })}
        />
      ))}
      {group.componentBytes > 0 ? (
        <span
          className={cn(
            "h-full border-r-2 border-card last:border-r-0",
            memoryComponentSegmentColor,
          )}
          style={{ width: pct(group.componentBytes) }}
          title={componentTooltip}
        />
      ) : null}
      {externalSegments.map((segment) => (
        <span
          className={cn(
            "h-full border-r border-card/80 last:border-r-0",
            memoryExternalSegmentColor,
          )}
          key={segment.name}
          style={{ width: `${segment.widthPct}%` }}
          title={t(m.memoryExternalItem, {
            name: segment.name,
            size: formatGigabytes(segment.bytes, t),
          })}
        />
      ))}
      {group.anonymousOtherBytes > 0 ? (
        <span
          className={cn(
            "h-full border-r border-card/80 last:border-r-0",
            memoryExternalSegmentColor,
          )}
          style={{ width: pct(group.anonymousOtherBytes) }}
          title={t(m.otherAppsSize, {
            size: formatGigabytes(group.anonymousOtherBytes, t),
          })}
        />
      ) : null}
      {group.unaccountedBytes > 0 ? (
        <span
          className={cn("h-full", memoryOverheadSegmentColor)}
          style={{ width: pct(group.unaccountedBytes) }}
          title={t(m.systemAndEngineSize, {
            size: formatGigabytes(group.unaccountedBytes, t),
          })}
        />
      ) : null}
    </div>
  );
}

function MemoryBreakdownGroup({
  group,
  heading,
}: {
  readonly group: MemoryPoolGroupSummary;
  readonly heading?: string;
}) {
  const t = useT();
  const hasModels = group.models.length > 0;
  const hasComponents = group.components.length > 0;
  const hasExternal =
    group.externalHolders.length > 0 || group.anonymousOtherBytes > 0;
  const hasOverhead = group.unaccountedBytes > 0;
  if (!hasModels && !hasComponents && !hasExternal && !hasOverhead) return null;

  return (
    <div className="space-y-2.5">
      {heading ? (
        <p className="text-[11px] font-medium text-muted-foreground">
          {heading}
        </p>
      ) : null}
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        {hasModels ? (
          <div className="space-y-1">
            <p className="text-[11px] font-medium text-muted-foreground">
              {t(m.memoryBreakdownGroupModels)}
            </p>
            <ul className="space-y-1">
              {group.models.map((item, index) => (
                <li
                  className="flex items-center justify-between gap-2 text-xs"
                  key={item.id}
                >
                  <span className="flex min-w-0 items-center gap-1.5 text-foreground">
                    <span
                      aria-hidden
                      className={cn(
                        "size-1.5 shrink-0 rounded-full",
                        memoryModelSegmentColors[
                          index % memoryModelSegmentColors.length
                        ],
                      )}
                    />
                    <span className="truncate">{item.name}</span>
                  </span>
                  <span className="shrink-0 tabular-nums text-muted-foreground">
                    {formatGigabytes(item.bytes, t)}
                  </span>
                </li>
              ))}
            </ul>
          </div>
        ) : null}
        {hasExternal ? (
          <div className="space-y-1">
            <p className="text-[11px] font-medium text-muted-foreground">
              {t(m.memoryBreakdownGroupExternal)}
            </p>
            <ul className="space-y-1">
              {group.externalHolders.map((holder) => (
                <li
                  className="flex items-center justify-between gap-2 text-xs"
                  key={holder.name}
                >
                  <span className="flex min-w-0 items-center gap-1.5 text-foreground">
                    <span
                      aria-hidden
                      className={cn(
                        "size-1.5 shrink-0 rounded-full",
                        memoryExternalSegmentColor,
                      )}
                    />
                    <span className="truncate">{holder.name}</span>
                  </span>
                  <span className="shrink-0 tabular-nums text-muted-foreground">
                    {formatGigabytes(holder.bytes, t)}
                  </span>
                </li>
              ))}
              {group.anonymousOtherBytes > 0 ? (
                <li className="flex items-center justify-between gap-2 text-xs">
                  <span className="flex min-w-0 items-center gap-1.5 text-foreground">
                    <span
                      aria-hidden
                      className={cn(
                        "size-1.5 shrink-0 rounded-full",
                        memoryExternalSegmentColor,
                      )}
                    />
                    <span className="truncate">{t(m.otherApps)}</span>
                  </span>
                  <span className="shrink-0 tabular-nums text-muted-foreground">
                    {formatGigabytes(group.anonymousOtherBytes, t)}
                  </span>
                </li>
              ) : null}
            </ul>
          </div>
        ) : null}
        {hasComponents ? (
          <div className="space-y-1">
            <p className="text-[11px] font-medium text-muted-foreground">
              {t(m.memoryBreakdownGroupComponents)}
            </p>
            <ul className="space-y-1">
              {group.components.map((item) => (
                <li
                  className="flex items-center justify-between gap-2 text-xs"
                  key={item.id}
                >
                  <span className="flex min-w-0 items-center gap-1.5 text-foreground">
                    <span
                      aria-hidden
                      className={cn(
                        "size-1.5 shrink-0 rounded-full",
                        memoryComponentSegmentColor,
                      )}
                    />
                    <span className="truncate">{item.name}</span>
                  </span>
                  <span className="shrink-0 tabular-nums text-muted-foreground">
                    {formatGigabytes(item.bytes, t)}
                  </span>
                </li>
              ))}
            </ul>
          </div>
        ) : null}
        {hasOverhead ? (
          <div className="space-y-1">
            <p className="text-[11px] font-medium text-muted-foreground">
              {t(m.memoryBreakdownGroupOverhead)}
            </p>
            <div className="flex items-center justify-between gap-2 text-xs">
              <span className="flex min-w-0 items-center gap-1.5 text-muted-foreground">
                <span
                  aria-hidden
                  className={cn(
                    "size-1.5 shrink-0 rounded-full",
                    memoryOverheadSegmentColor,
                  )}
                />
                <span className="truncate">{t(m.systemAndEngine)}</span>
              </span>
              <span className="shrink-0 tabular-nums text-muted-foreground">
                {formatGigabytes(group.unaccountedBytes, t)}
              </span>
            </div>
          </div>
        ) : null}
      </div>
    </div>
  );
}

function hasBreakdownContent(group: MemoryPoolGroupSummary): boolean {
  return (
    group.models.length > 0 ||
    group.components.length > 0 ||
    group.externalHolders.length > 0 ||
    group.anonymousOtherBytes > 0 ||
    group.unaccountedBytes > 0
  );
}

/**
 * Calm, compact page-level memory summary for the Local model tab with an
 * expandable per-app `external_holders[]` breakdown and hybrid System RAM visibility.
 */
export function MemorySummaryCard({
  view,
}: {
  readonly view: LocalModelsView;
}) {
  const t = useT();
  const panelId = useId();
  const [expanded, setExpanded] = useState(false);
  const summary = memorySummary(view);
  if (!summary) return null;

  const { gpuCount, gpuIndex, kind, primary, system } = summary;
  const canExpand =
    hasBreakdownContent(primary) ||
    (system !== undefined && hasBreakdownContent(system));
  const primaryTitleMessage =
    kind === "gpu"
      ? m.memorySummaryGpuTitle
      : kind === "unified"
        ? m.memorySummaryUnifiedTitle
        : m.memorySummarySystemTitle;
  const primaryTitle = t(primaryTitleMessage, {
    total: formatGigabytes(primary.totalBytes, t),
    used: formatGigabytes(primary.usedBytes, t),
  });
  const primaryLabel =
    kind === "gpu"
      ? gpuCount === 1 && gpuIndex !== undefined
        ? t(m.gpuIndex, { index: String(gpuIndex) })
        : t(m.poolGpuMemory)
      : kind === "unified"
        ? t(m.poolUnified)
        : t(m.poolSystem);
  const tightPrimary =
    primary.otherBytes > 0 &&
    primary.totalBytes > 0 &&
    primary.freeBytes / primary.totalBytes < 0.25;

  return (
    <section
      aria-label={t(m.memorySummaryRegion)}
      className="mt-5 overflow-hidden rounded-2xl bg-card shadow-sm"
      data-memory-summary-card=""
    >
      <div className="space-y-3 px-4 py-3.5">
        <div className="space-y-2">
          <div className="flex items-start justify-between gap-2">
            <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-1">
              <p className="text-[13px] font-medium tabular-nums text-foreground">
                {primaryTitle}
              </p>
              <span
                className={cn(
                  "inline-flex h-5 items-center rounded-full px-2 text-[11px] font-medium tabular-nums",
                  tightPrimary
                    ? "bg-[var(--app-status-warning-surface)] text-app-warning"
                    : "bg-muted/75 text-muted-foreground",
                )}
              >
                {t(m.memoryFree, {
                  free: formatGigabytes(primary.freeBytes, t),
                })}
              </span>
            </div>
            {canExpand ? (
              <button
                aria-controls={panelId}
                aria-expanded={expanded}
                className="-mr-1.5 inline-flex h-7 shrink-0 items-center gap-1 rounded-lg px-2 text-xs font-medium text-muted-foreground transition-colors hover:bg-muted/70 hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                data-memory-breakdown-toggle=""
                onClick={() => setExpanded((current) => !current)}
                type="button"
              >
                <span>{t(m.memoryBreakdownToggle)}</span>
                <Icon
                  className={cn(
                    "transition-transform duration-150 motion-reduce:transition-none",
                    expanded && "rotate-180",
                  )}
                  icon={ArrowDown01Icon}
                  size={13}
                />
              </button>
            ) : null}
          </div>
          <GroupMemoryBar group={primary} label={primaryLabel} />
          {!expanded && primary.externalHolders.length > 0 ? (
            <p className="text-xs tabular-nums text-muted-foreground">
              {t(m.memoryExternalInline, {
                apps: formatExternalHoldersInline(primary.externalHolders, t),
              })}
            </p>
          ) : null}
        </div>

        {system ? (
          <div className="space-y-2 border-t border-border/50 pt-3">
            <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
              <p className="text-xs font-medium tabular-nums text-foreground/90">
                {t(m.memorySummarySystemTitle, {
                  total: formatGigabytes(system.totalBytes, t),
                  used: formatGigabytes(system.usedBytes, t),
                })}
              </p>
              <span className="inline-flex h-5 items-center rounded-full bg-muted/75 px-2 text-[11px] font-medium tabular-nums text-muted-foreground">
                {t(m.memoryFree, {
                  free: formatGigabytes(system.freeBytes, t),
                })}
              </span>
            </div>
            <GroupMemoryBar group={system} label={t(m.poolSystem)} />
            {!expanded && system.externalHolders.length > 0 ? (
              <p className="text-xs tabular-nums text-muted-foreground">
                {t(m.memoryExternalInline, {
                  apps: formatExternalHoldersInline(system.externalHolders, t),
                })}
              </p>
            ) : null}
          </div>
        ) : null}
      </div>

      {canExpand && expanded ? (
        <AutoHeight appear>
          <div
            className="space-y-4 border-t border-border/45 bg-muted/20 px-4 py-3.5"
            id={panelId}
          >
            <MemoryBreakdownGroup
              group={primary}
              heading={system ? primaryTitle : undefined}
            />
            {system ? (
              <div className="border-t border-border/40 pt-3">
                <MemoryBreakdownGroup
                  group={system}
                  heading={t(m.poolSystem)}
                />
              </div>
            ) : null}
          </div>
        </AutoHeight>
      ) : null}
    </section>
  );
}

type InventoryComputer = TeamHubLocalComputerPage["items"][number];

function runtimeStatusDotClass(
  status: InventoryComputer["runtimes"][number]["status"],
) {
  if (status === "ready") return "bg-app-success";
  if (status === "authentication_required" || status === "incompatible") {
    return "bg-app-warning";
  }
  if (status === "error") return "bg-app-danger";
  return "bg-muted-foreground/50";
}

function formatRuntimeVersion(version: string): string {
  const trimmed = version.trim();
  return /^\d/u.test(trimmed) ? `v${trimmed}` : trimmed;
}

/**
 * Calm read-only overview of `LocalComputer.runtimes[].models[]`, aligned with
 * post-Direct-Pi runtime isolation (especially useful in Subscription/BYOK modes).
 */
export function RuntimeModelsSection({
  computer,
  defaultExpanded = false,
  status,
}: {
  readonly computer?: InventoryComputer;
  readonly defaultExpanded?: boolean;
  readonly status?: ModelSourceStatus;
}) {
  const t = useT();
  const panelId = useId();
  const [userExpanded, setUserExpanded] = useState<boolean | null>(null);
  const expanded = userExpanded ?? defaultExpanded;

  if (!computer?.runtimes.length) return null;
  const visibleRuntimes = computer.runtimes.filter(
    (runtime) =>
      runtime.models.length > 0 || runtime.status !== "not_installed",
  );
  if (!visibleRuntimes.length) return null;

  const totalModels = visibleRuntimes.reduce(
    (sum, runtime) => sum + runtime.models.length,
    0,
  );

  return (
    <section
      aria-label={t(m.runtimesOverviewRegion)}
      className="mt-6 overflow-hidden rounded-2xl bg-card shadow-sm"
      data-runtimes-overview=""
    >
      <button
        aria-controls={panelId}
        aria-expanded={expanded}
        className="flex w-full items-center justify-between gap-3 px-4 py-3 text-left transition-colors hover:bg-muted/30 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
        onClick={() => setUserExpanded(!expanded)}
        type="button"
      >
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
            <h2 className="text-[13px] font-medium text-foreground">
              {t(m.runtimesOverviewTitle)}
            </h2>
            <span className="text-xs tabular-nums text-muted-foreground">
              {t(m.runtimesOverviewSummary, { count: visibleRuntimes.length })}
              {totalModels > 0
                ? ` · ${t(m.runtimesModelCount, { count: totalModels })}`
                : ""}
            </span>
          </div>
          {status?.direct_pi ? (
            <p className="mt-0.5 text-xs text-muted-foreground">
              {t(m.runtimesDirectPiNote)}
            </p>
          ) : null}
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
            {visibleRuntimes.map((runtime) => {
              const isSelectedRuntime = status?.runtime === runtime.type;
              const activeModelId =
                isSelectedRuntime && status?.runtime_model
                  ? findRuntimeModelMatch(
                      runtime.models,
                      runtime.type,
                      status.runtime_model,
                    )?.id
                  : undefined;
              const versionText = runtime.version
                ? formatRuntimeVersion(runtime.version)
                : "";
              return (
                <div className="px-4 py-3" key={runtime.type}>
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex min-w-0 items-center gap-2">
                      <RuntimeLogo
                        active={runtime.status === "ready"}
                        size={16}
                        type={runtime.type}
                      />
                      <span className="text-sm font-medium text-foreground">
                        {appNames[runtime.type]}
                      </span>
                      {versionText ? (
                        <span className="font-mono text-[11px] text-muted-foreground">
                          {versionText}
                        </span>
                      ) : null}
                      {isSelectedRuntime ? (
                        <span className="inline-flex h-5 items-center rounded-full bg-[var(--app-status-success-surface)] px-2 text-[11px] font-medium text-app-success">
                          {t(m.runtimesActiveBadge)}
                        </span>
                      ) : null}
                    </div>
                    <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
                      <span
                        aria-hidden
                        className={cn(
                          "size-1.5 shrink-0 rounded-full",
                          runtimeStatusDotClass(runtime.status),
                        )}
                      />
                      <span>{t(runtimeStatusLabels[runtime.status])}</span>
                    </span>
                  </div>
                  {runtime.models.length > 0 ? (
                    <ul className="mt-2.5 grid gap-1.5">
                      {runtime.models.map((item) => {
                        const isActiveModel = item.id === activeModelId;
                        const effort = item.default_reasoning_effort
                          ? reasoningEffortLabel(
                              item.default_reasoning_effort,
                              t,
                            )
                          : undefined;
                        return (
                          <li
                            className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 rounded-xl bg-muted/35 px-3 py-1.5 text-xs"
                            key={item.id}
                          >
                            <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5">
                              <span className="font-medium text-foreground">
                                {item.label}
                              </span>
                              {item.label !== item.id ? (
                                <code className="truncate font-mono text-[11px] text-muted-foreground">
                                  {item.id}
                                </code>
                              ) : null}
                            </div>
                            <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                              {effort ? (
                                <span className="inline-flex h-5 items-center rounded-md bg-muted px-1.5 text-[11px] text-muted-foreground">
                                  {t(m.runtimesEffortBadge, { effort })}
                                </span>
                              ) : null}
                              {item.is_default ? (
                                <span className="inline-flex h-5 items-center rounded-md bg-muted px-1.5 text-[11px] font-medium text-muted-foreground">
                                  {t(m.runtimesDefaultBadge)}
                                </span>
                              ) : null}
                              {isActiveModel ? (
                                <span className="inline-flex h-5 items-center rounded-full bg-[var(--app-status-success-surface)] px-2 text-[11px] font-medium text-app-success">
                                  {t(m.runtimesActiveBadge)}
                                </span>
                              ) : null}
                            </div>
                          </li>
                        );
                      })}
                    </ul>
                  ) : (
                    <p className="mt-1.5 text-xs text-muted-foreground">
                      {t(m.runtimesNoModels)}
                    </p>
                  )}
                </div>
              );
            })}
          </div>
        </AutoHeight>
      ) : null}
    </section>
  );
}
