import type { ReactNode } from "react";
import {
  Alert02Icon,
  AlertCircleIcon,
  ArrowRight01Icon,
  LinkSquare02Icon,
} from "@hugeicons/core-free-icons";
import { normalizeLocalPiModel } from "@linger/service-kit/local-pi-model";
import { NVIDIA_DRIVER_GUIDE_URL } from "@linger/service-kit/nvidia-driver";
import { Link } from "react-router";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { Select, SelectItem } from "@/components/ui/select";
import { relativeTime } from "@/features/local-computer/computer-relative-time";
import { reasoningEffortLabel } from "@/features/rooms/members/use-agent-model-selection";
import type { TeamHubLocalComputerPage } from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import { formatLocale, type Translate } from "@/i18n/language";
import { useT, useTranslation } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import {
  type AssignableLocalModelAgent,
  isAgentUsingModel,
  primaryLocalModelAgent,
  usedByAgentNames,
} from "./local-model-agents";
import {
  CopyableCode,
  externalSegmentWidths,
  memoryComponentSegmentColor,
  memoryExternalSegmentColor,
  memoryModelSegmentColors,
  memoryOverheadSegmentColor,
  TechnicalDetailDisclosure,
} from "./local-model-memory";
import {
  capabilityCopy,
  concurrencyCopy,
  degradedDetailCopy,
  engineBadgeCopy,
  engineHintCopy,
  modelErrorCopy,
  modelNoteCopy,
  modelSourceModeLabels,
  modelSourceRuntimeLabels,
  pressureWarningCopy,
  unavailableCopy,
} from "./local-models-copy";
import { localModelsMessages as m } from "./local-models.messages";
import type { LocalModelPool, LocalModelsView } from "./local-models-queries";
import {
  contextLabel,
  downloadStopped,
  formatExternalHoldersInline,
  formatGigabytes,
  isModelOnComputer,
  joinList,
  memoryReclaimable,
  modelCapabilities,
  modelSourceLabel,
  parametersLabel,
  placeName,
  poolExternalHolders,
  poolFreeBytes,
  poolLabel,
  poolOf,
  poolOtherBytes,
  poolUnaccountedBytes,
  reclaimableExternalHolders,
  safeModelSourceUrl,
  speedLabel,
  type ModelEntry,
} from "./local-models-rules";
import type { ModelSourceStatus } from "./model-source-queries";
import { ModelLifecycleFacts } from "./local-model-live-strip";
import type { ModelLiveTelemetry } from "./local-model-telemetry";
import {
  AdvancedStorageFact,
  ModelStorageFact,
} from "./model-storage-location";

/** Category colors from the Nature palette, one per model holding memory. */
const segmentColors = memoryModelSegmentColors;
/** Foundation components hold memory too, but are not models of the list. */
const componentColor = memoryComponentSegmentColor;

function Fact({
  bordered = true,
  children,
  className,
  label,
}: {
  bordered?: boolean;
  children: ReactNode;
  className?: string;
  label: string;
}) {
  return (
    <div
      className={cn(
        "flex min-h-9 items-center gap-3 py-1.5 text-sm",
        bordered && "border-t border-border/70",
        className,
      )}
    >
      <span className="w-28 shrink-0 text-xs font-medium text-muted-foreground">
        {label}
      </span>
      <span className="min-w-0 flex-1 tabular-nums text-foreground">
        {children}
      </span>
    </div>
  );
}

function CopyEndpoint({ endpoint, name }: { endpoint: string; name: string }) {
  const t = useT();
  return (
    <CopyableCode
      copiedLabel={t(m.copiedEndpointOf, { name })}
      copyLabel={t(m.copyEndpointOf, { name })}
      label={t(m.factEndpoint)}
      value={endpoint}
    />
  );
}

function gatewayFactValue(
  entry: ModelEntry,
  view: LocalModelsView,
  computer: TeamHubLocalComputerPage["items"][number] | undefined,
  t: Translate,
): ReactNode {
  // The direct connection label when Pi details are unavailable.
  if (!computer || !entry.model.pi_model) return t(m.gatewayDirect);
  const piRuntime = computer.runtimes.find((runtime) => runtime.type === "pi");
  if (!piRuntime) {
    return (
      <span className="text-muted-foreground">
        {t(m.gatewayPiNotInstalled)}
      </span>
    );
  }
  if (piRuntime.status === "ready") {
    if (
      piRuntime.models.some(
        (item) =>
          normalizeLocalPiModel(item.id) ===
          normalizeLocalPiModel(entry.model.pi_model),
      )
    ) {
      return (
        <span className="inline-flex items-center gap-1.5">
          <span
            aria-hidden
            className="size-1.5 shrink-0 rounded-full bg-app-success"
          />
          <span>{t(m.gatewayReady)}</span>
        </span>
      );
    }
    return (
      <span className="text-muted-foreground">{t(m.gatewayRegistering)}</span>
    );
  }
  if (piRuntime.status === "not_installed") {
    return (
      <span className="text-muted-foreground">
        {t(
          view.computer.status === "online"
            ? m.gatewaySettingUp
            : m.gatewayPiNotInstalled,
        )}
      </span>
    );
  }
  return <span className="text-app-warning">{t(m.gatewayPiUnavailable)}</span>;
}

export function SpecTile({
  gauge,
  label,
  subline,
  value,
}: {
  gauge?: {
    readonly ratio: number;
    readonly tone: "danger" | "ok" | "warning";
  };
  label: string;
  subline?: ReactNode;
  value: ReactNode;
}) {
  return (
    <div className="min-w-0">
      <span className="block text-[11px] font-medium text-muted-foreground">
        {label}
      </span>
      <span className="mt-1 block text-[15px] font-semibold leading-snug tracking-[-0.015em] tabular-nums text-foreground">
        {value}
      </span>
      {gauge ? (
        <span
          aria-hidden
          className="mt-1.5 block h-1 max-w-28 overflow-hidden rounded-full bg-muted"
        >
          <span
            className={cn(
              "block h-full rounded-full transition-[width] duration-200",
              gauge.tone === "danger"
                ? "bg-app-danger/70"
                : gauge.tone === "warning"
                  ? "bg-app-warning/80"
                  : "bg-app-success/75",
            )}
            style={{
              width: `${Math.min(100, Math.max(6, gauge.ratio * 100))}%`,
            }}
          />
        </span>
      ) : null}
      {subline ? (
        <span className="mt-1 block text-[11px] leading-snug tabular-nums text-muted-foreground/80">
          {subline}
        </span>
      ) : null}
    </div>
  );
}

export function MetaItem({
  label,
  subline,
  value,
  wrapSubline = false,
}: {
  label: string;
  subline?: ReactNode;
  value: ReactNode;
  wrapSubline?: boolean;
}) {
  return (
    <div className="min-w-0">
      <span className="block text-[11px] text-muted-foreground/80">
        {label}
      </span>
      <span className="mt-0.5 block truncate text-xs font-medium text-foreground/90">
        {value}
      </span>
      {subline ? (
        <span
          className={cn(
            "mt-0.5 block text-[11px] text-muted-foreground/75",
            wrapSubline ? "leading-snug" : "truncate",
          )}
        >
          {subline}
        </span>
      ) : null}
    </div>
  );
}

/** Everything about one model on one Computer, shown when its row expands. */
export function ModelFacts({
  assignableAgents = [],
  assigningAgentId,
  computer,
  disabled = false,
  entry,
  hasPrimaryAssignAction = false,
  isLocalDesktop = false,
  liveTelemetry,
  offline = false,
  onAssignAgent,
  onForceLoad,
  onRecheck,
  onRetryLoad,
  onUpdateDriver,
  rechecking = false,
  tenantId,
  view,
}: {
  assignableAgents?: readonly AssignableLocalModelAgent[];
  assigningAgentId?: string;
  computer?: TeamHubLocalComputerPage["items"][number];
  disabled?: boolean;
  entry: ModelEntry;
  hasPrimaryAssignAction?: boolean;
  isLocalDesktop?: boolean;
  liveTelemetry?: ModelLiveTelemetry;
  offline?: boolean;
  onAssignAgent?: (agent: AssignableLocalModelAgent) => void;
  onForceLoad?: () => void;
  onRecheck?: () => void;
  onRetryLoad?: () => void;
  onUpdateDriver?: () => void;
  rechecking?: boolean;
  tenantId?: string;
  view: LocalModelsView;
}) {
  const t = useT();
  const { model, status } = entry;
  // A stopped download holds only a partial file, so it reads like a model
  // not yet on the Computer.
  const stopped = downloadStopped(model);
  const onComputer = isModelOnComputer(model, status);
  const pool = poolOf(view, model.pool);
  const plannedPlace =
    status === "available" || stopped
      ? placeName(view, model.pool, t)
      : undefined;
  const capabilities = modelCapabilities(model);
  const parameters = parametersLabel(model, t);
  const engineDisplay = model.engine_label ?? engineBadgeCopy(model.engine);
  const rawEngineHint = engineHintCopy(model.engine, model.fit, t);
  // Avoid repeating "Unified memory" under Engine when the Memory column already names it.
  const engineHint =
    pool?.kind === "unified" && model.engine === "llama.cpp"
      ? undefined
      : rawEngineHint;
  const concurrency = concurrencyCopy(model.concurrency, t);
  const hostRam =
    model.host_ram_bytes && model.host_ram_bytes > 0
      ? formatGigabytes(model.host_ram_bytes, t)
      : undefined;
  const speed = speedLabel(model, t);
  const sourceUrl = safeModelSourceUrl(model.source_url);
  const reclaimable = memoryReclaimable(view, model);
  const reclaimableApps = reclaimable
    ? reclaimableExternalHolders(view, model)
    : [];
  const errorCopy = model.error ? modelErrorCopy(model.error, t) : undefined;
  const errorDetail =
    model.error?.detail?.trim() && model.error.detail.trim() !== errorCopy
      ? model.error.detail.trim()
      : undefined;
  const computerId = view.computer.computer_id;
  const usedNames = usedByAgentNames(entry, assignableAgents, computerId);
  const standbyUsedNote =
    status === "idle" && !model.note && usedNames.length > 0;
  const unassigned = assignableAgents.filter(
    (agent) => !isAgentUsingModel(entry, agent, computerId),
  );
  const primaryAgent = primaryLocalModelAgent(assignableAgents);
  const showAgentPicker =
    status === "loaded" &&
    Boolean(model.pi_model) &&
    Boolean(onAssignAgent) &&
    unassigned.length > 0 &&
    (!hasPrimaryAssignAction ||
      unassigned.some((agent) => !agent.isAnotherMe) ||
      unassigned.length > 1);
  const primaryBusy =
    status === "loaded" &&
    Boolean(model.pi_model) &&
    Boolean(onAssignAgent) &&
    primaryAgent !== undefined &&
    !isAgentUsingModel(entry, primaryAgent, computerId) &&
    primaryAgent.busy;
  const memorySize = formatGigabytes(model.memory_bytes, t);
  const memoryPoolLabel = pool ? poolLabel(view, pool, t) : plannedPlace;
  const useInlineMemoryOn = Boolean(
    (onComputer && pool) || pool?.kind === "gpu",
  );
  const unavailableMemoryReason =
    status === "unavailable" &&
    model.availability.reason?.code === "MEMORY_INSUFFICIENT"
      ? model.availability.reason
      : undefined;
  const memoryCapacityBytes =
    pool?.total_bytes ?? unavailableMemoryReason?.have_bytes;
  const memoryGauge =
    memoryCapacityBytes && memoryCapacityBytes > 0
      ? {
          ratio: model.memory_bytes / memoryCapacityBytes,
          tone:
            unavailableMemoryReason || model.memory_bytes > memoryCapacityBytes
              ? ("danger" as const)
              : model.memory_bytes / memoryCapacityBytes > 0.8
                ? ("warning" as const)
                : ("ok" as const),
        }
      : undefined;
  const driverUpdateBlocked =
    status === "unavailable" &&
    model.availability.reason?.code === "DRIVER_UPDATE_REQUIRED";
  const engineShortName = engineBadgeCopy(model.engine);
  const hasMetadata = Boolean(
    model.publisher ||
    engineDisplay ||
    concurrency ||
    model.license ||
    hostRam ||
    (status === "loaded" &&
      liveTelemetry &&
      (liveTelemetry.specDecodeAcceptancePct !== null ||
        liveTelemetry.expertCacheHitPct !== null ||
        liveTelemetry.pcieSharePct !== null)),
  );
  const showSystemMonitorLink = Boolean(
    status === "loaded" && view.viewer_is_owner && tenantId,
  );
  const hasFooterTags = Boolean(model.quant || capabilities.length);
  const hasRuntimeLinks = Boolean(
    onComputer ||
    sourceUrl ||
    model.endpoint ||
    model.id ||
    model.pi_model ||
    hasFooterTags,
  );
  const degradedDetail =
    status === "loaded" ? degradedDetailCopy(model, t) : undefined;
  const pressureWarning =
    status === "loaded"
      ? pressureWarningCopy(model.memory_pressure_warning, t)
      : undefined;
  const loadNoRoomError =
    model.error?.code === "LOAD_NO_ROOM" ? model.error : undefined;

  return (
    <div className="space-y-4">
      {model.error || status === "unavailable" ? (
        <div
          className={cn(
            "flex items-start gap-2.5 rounded-xl px-3.5 py-2.5 text-xs leading-relaxed",
            driverUpdateBlocked && !model.error
              ? "bg-[var(--app-status-warning-surface)]/75 text-foreground"
              : "bg-[var(--app-status-danger-surface)]/70 text-app-danger",
          )}
        >
          <Icon
            className={cn(
              "mt-0.5 shrink-0",
              driverUpdateBlocked && !model.error
                ? "text-app-warning"
                : "text-app-danger",
            )}
            icon={
              driverUpdateBlocked && !model.error
                ? Alert02Icon
                : AlertCircleIcon
            }
            size={14}
          />
          <div className="min-w-0 flex-1 space-y-2">
            {model.error ? (
              <div className="space-y-1.5">
                <p>
                  <span className="mr-1.5 font-medium">
                    {t(stopped ? m.factLastDownload : m.factLastLoad)} ·
                  </span>
                  <span>{errorCopy}</span>
                </p>
                {errorDetail ? (
                  <TechnicalDetailDisclosure detail={errorDetail} />
                ) : null}
              </div>
            ) : null}
            {loadNoRoomError &&
            !disabled &&
            (onRecheck ||
              onRetryLoad ||
              (loadNoRoomError.can_force && onForceLoad)) ? (
              <div className="flex flex-wrap items-center gap-2">
                {onRecheck ? (
                  <Button
                    loading={rechecking}
                    onClick={onRecheck}
                    size="compact"
                    tone="secondary"
                  >
                    {t(m.recheckMemory)}
                  </Button>
                ) : null}
                {onRetryLoad ? (
                  <Button onClick={onRetryLoad} size="compact" tone="secondary">
                    {t(commonMessages.retry)}
                  </Button>
                ) : null}
                {loadNoRoomError.can_force === true && onForceLoad ? (
                  <Button
                    onClick={onForceLoad}
                    size="compact"
                    title={t(m.loadAnywayWarning)}
                    tone="ghost"
                  >
                    {t(m.actionLoadAnyway)}
                  </Button>
                ) : null}
              </div>
            ) : null}
            {status === "unavailable" ? (
              <div className="space-y-2">
                <p
                  className={
                    driverUpdateBlocked ? "text-foreground" : "text-app-danger"
                  }
                >
                  {unavailableCopy(
                    model.availability.reason,
                    reclaimable,
                    t,
                    engineShortName,
                  )}
                </p>
                {reclaimable && reclaimableApps.length > 0 ? (
                  <div className="flex flex-wrap items-center gap-2">
                    <p className="text-xs tabular-nums text-muted-foreground">
                      {t(m.memoryReclaimableApps, {
                        apps: formatExternalHoldersInline(reclaimableApps, t),
                      })}
                    </p>
                    {onRecheck && !disabled ? (
                      <Button
                        loading={rechecking}
                        onClick={onRecheck}
                        size="compact"
                        tone="secondary"
                      >
                        {t(m.recheckMemory)}
                      </Button>
                    ) : null}
                  </div>
                ) : null}
                {driverUpdateBlocked ? (
                  <div className="flex flex-wrap items-center gap-2">
                    {onUpdateDriver ? (
                      <Button
                        onClick={onUpdateDriver}
                        size="compact"
                        tone="primary"
                      >
                        {t(m.updateDriverAction)}
                      </Button>
                    ) : null}
                    {onRecheck && !disabled ? (
                      <Button
                        loading={rechecking}
                        onClick={onRecheck}
                        size="compact"
                        tone="subtle"
                      >
                        {t(m.driverCheckAgain)}
                      </Button>
                    ) : null}
                    <a
                      className="inline-flex items-center gap-1 text-xs font-medium text-app-link underline-offset-2 hover:underline focus-visible:rounded-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                      href={NVIDIA_DRIVER_GUIDE_URL}
                      rel="noopener noreferrer"
                      target="_blank"
                    >
                      <span>{t(m.driverGuide)}</span>
                      <Icon icon={LinkSquare02Icon} size={14} />
                    </a>
                  </div>
                ) : null}
              </div>
            ) : null}
          </div>
        </div>
      ) : null}
      {model.note ? (
        <div className="flex items-start gap-2.5 rounded-xl bg-[var(--app-status-warning-surface)]/75 px-3.5 py-2.5 text-xs leading-relaxed text-app-warning">
          <Icon className="mt-0.5 shrink-0" icon={Alert02Icon} size={14} />
          <p className="min-w-0 flex-1">
            {modelNoteCopy(model.note.code, placeName(view, model.pool, t), t)}
          </p>
        </div>
      ) : null}
      {degradedDetail ? (
        <div className="my-1.5">
          <FormFeedback tone="info">{degradedDetail}</FormFeedback>
        </div>
      ) : null}
      {pressureWarning ? (
        <div className="my-1.5">
          <FormFeedback tone="warning">{pressureWarning.detail}</FormFeedback>
        </div>
      ) : null}
      {standbyUsedNote ? (
        <FormFeedback tone="info">
          {t(m.standbyAutoLoadNote, {
            count: usedNames.length,
            names: joinList(usedNames, t),
          })}
        </FormFeedback>
      ) : null}

      <div
        className={cn(
          "grid grid-cols-2 gap-x-6 gap-y-4",
          parameters ? "@lg:grid-cols-4" : "@lg:grid-cols-3",
        )}
      >
        {parameters ? (
          <SpecTile label={t(m.factParameters)} value={parameters} />
        ) : null}
        <SpecTile
          gauge={memoryGauge}
          label={t(m.factMemory)}
          subline={
            !useInlineMemoryOn && memoryPoolLabel
              ? memoryPoolLabel
              : t(m.runtimeMemory)
          }
          value={
            useInlineMemoryOn && memoryPoolLabel
              ? t(m.memoryOn, { place: memoryPoolLabel, size: memorySize })
              : memorySize
          }
        />
        <SpecTile
          label={t(onComputer ? m.factOnDisk : m.factDownload)}
          subline={t(m.diskSpace)}
          value={formatGigabytes(
            onComputer && model.storage && model.storage.disk_bytes > 0
              ? model.storage.disk_bytes
              : model.download_bytes,
            t,
          )}
        />
        <SpecTile
          label={t(m.factContext)}
          subline={speed}
          value={contextLabel(model.context_tokens, t)}
        />
      </div>

      {hasMetadata ? (
        <div className="grid grid-cols-2 gap-x-6 gap-y-3 border-t border-border/40 pt-3.5 @lg:grid-cols-4">
          {model.publisher ? (
            <MetaItem label={t(m.factPublisher)} value={model.publisher} />
          ) : null}
          {engineDisplay ? (
            <MetaItem
              label={t(m.factEngine)}
              subline={engineHint}
              value={engineDisplay}
            />
          ) : null}
          {concurrency ? (
            <MetaItem label={t(m.factConcurrency)} value={concurrency} />
          ) : null}
          {model.license ? (
            <MetaItem label={t(m.factLicense)} value={model.license} />
          ) : null}
          {hostRam ? (
            <MetaItem label={t(m.factSystemMemory)} value={hostRam} />
          ) : null}
          {status === "loaded" &&
          liveTelemetry &&
          liveTelemetry.specDecodeAcceptancePct !== null ? (
            <MetaItem
              label={t(m.factSpecDecode)}
              value={t(m.percent, {
                percent: liveTelemetry.specDecodeAcceptancePct,
              })}
            />
          ) : null}
          {status === "loaded" &&
          liveTelemetry &&
          liveTelemetry.expertCacheHitPct !== null ? (
            <MetaItem
              label={t(m.factExpertCacheHit)}
              value={t(m.percent, {
                percent: liveTelemetry.expertCacheHitPct,
              })}
            />
          ) : null}
          {status === "loaded" &&
          liveTelemetry &&
          liveTelemetry.pcieSharePct !== null ? (
            <MetaItem
              label={t(m.factPcieShare)}
              value={t(m.percent, { percent: liveTelemetry.pcieSharePct })}
            />
          ) : null}
        </div>
      ) : null}

      <ModelLifecycleFacts
        model={model}
        observedAt={view.observed_at}
        offline={offline}
      />

      <ModelStorageFact
        isLocalDesktop={isLocalDesktop}
        model={model}
        viewerIsOwner={view.viewer_is_owner}
      />

      {hasRuntimeLinks ? (
        <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2 border-t border-border/40 pt-3 text-xs">
          <div className="flex min-w-0 flex-wrap items-center gap-x-6 gap-y-2">
            {onComputer ? (
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-[11px] font-medium text-muted-foreground">
                  {t(m.factUsedBy)}
                </span>
                <span className="font-medium text-foreground">
                  {usedNames.length ? joinList(usedNames, t) : t(m.noAgentYet)}
                </span>
                {showAgentPicker && onAssignAgent ? (
                  <Select
                    aria-label={t(m.switchAgentTo, { name: model.name })}
                    disabled={disabled || Boolean(assigningAgentId)}
                    onValueChange={(actorId) => {
                      const target = unassigned.find(
                        (agent) => agent.actorId === actorId,
                      );
                      if (target) onAssignAgent(target);
                    }}
                    placeholder={t(
                      assigningAgentId ? m.switchingAgent : m.switchAgent,
                    )}
                    value=""
                    variant="pill"
                  >
                    {unassigned.map((agent) => (
                      <SelectItem
                        disabled={agent.busy}
                        key={agent.actorId}
                        value={agent.actorId}
                      >
                        {agent.busy
                          ? t(m.agentWorking, { name: agent.name })
                          : agent.name}
                      </SelectItem>
                    ))}
                  </Select>
                ) : primaryBusy ? (
                  <span className="text-muted-foreground">
                    {t(m.finishTurnToSwitch)}
                  </span>
                ) : null}
              </div>
            ) : null}
            {status === "loaded" && model.endpoint ? (
              <div className="flex items-center gap-2">
                <span className="text-[11px] font-medium text-muted-foreground">
                  {t(m.factGateway)}
                </span>
                <span className="font-medium text-foreground">
                  {gatewayFactValue(entry, view, computer, t)}
                </span>
              </div>
            ) : null}
            {model.endpoint ? (
              <div className="flex min-w-0 items-center gap-2">
                <span className="text-[11px] font-medium text-muted-foreground">
                  {t(m.factEndpoint)}
                </span>
                <CopyEndpoint
                  endpoint={model.endpoint.base_url}
                  name={model.name}
                />
              </div>
            ) : null}
            <div className="flex min-w-0 items-center gap-2">
              <span className="text-[11px] font-medium text-muted-foreground">
                {t(m.factModelId)}
              </span>
              <CopyableCode label={t(m.factModelId)} value={model.id} />
            </div>
            {model.pi_model ? (
              <div className="flex min-w-0 items-center gap-2">
                <span className="text-[11px] font-medium text-muted-foreground">
                  {t(m.factPiModel)}
                </span>
                <CopyableCode label={t(m.factPiModel)} value={model.pi_model} />
              </div>
            ) : null}
            {sourceUrl ? (
              <a
                className="inline-flex max-w-full items-center gap-1 text-xs text-muted-foreground transition-colors hover:text-foreground focus-visible:rounded-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                href={sourceUrl}
                rel="noopener noreferrer"
                target="_blank"
              >
                <span className="truncate">{modelSourceLabel(sourceUrl)}</span>
                <Icon className="shrink-0" icon={LinkSquare02Icon} size={12} />
              </a>
            ) : null}
            {showSystemMonitorLink && tenantId ? (
              <Link
                className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground focus-visible:rounded-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                data-open-system-monitor=""
                to={`/t/${encodeURIComponent(tenantId)}/settings/system?computer=${encodeURIComponent(view.computer.computer_id)}`}
              >
                <span>{t(m.openSystemMonitor)}</span>
                <Icon className="shrink-0" icon={ArrowRight01Icon} size={12} />
              </Link>
            ) : null}
          </div>
          {hasFooterTags ? (
            <div className="flex flex-wrap items-center gap-1.5">
              {model.quant ? (
                <code className="inline-flex h-5 items-center rounded-md bg-muted/75 px-2 font-mono text-[11px] font-medium text-muted-foreground">
                  {model.quant}
                </code>
              ) : null}
              {capabilities.length ? (
                <div
                  aria-label={t(m.factCapabilities)}
                  className="flex flex-wrap items-center gap-1.5"
                >
                  {capabilities.map((capability) => (
                    <span
                      className="inline-flex h-5 items-center rounded-md bg-muted/75 px-2 text-[11px] font-medium text-muted-foreground"
                      key={capability}
                    >
                      {capabilityCopy(capability, t)}
                    </span>
                  ))}
                </div>
              ) : null}
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

function PoolBar({
  colorOf,
  pool,
  view,
}: {
  colorOf: (holderId: string) => string;
  pool: LocalModelPool;
  view: LocalModelsView;
}) {
  const t = useT();
  const label = poolLabel(view, pool, t);
  // used_bytes is the device's real use; on a shared card other processes
  // hold memory that no holder accounts for.
  const otherBytes = poolOtherBytes(pool);
  const unaccountedBytes = poolUnaccountedBytes(pool);
  const externalHolders = poolExternalHolders(pool);
  const hasNamedExternal = pool.external_holders !== undefined;
  const externalSegments = hasNamedExternal
    ? externalSegmentWidths(externalHolders, otherBytes, pool.total_bytes)
    : [];
  const activeHolders = pool.holders.filter((holder) => holder.bytes > 0);
  const width = (bytes: number) =>
    `${pool.total_bytes ? Math.min(100, (bytes / pool.total_bytes) * 100) : 0}%`;
  const hasLegend =
    activeHolders.length > 0 ||
    externalHolders.length > 0 ||
    (!hasNamedExternal && otherBytes > 0) ||
    unaccountedBytes > 0;

  return (
    <div className="py-2.5 text-sm">
      <div className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1.5 sm:min-h-7 sm:grid-cols-[7rem_minmax(0,1fr)_6rem]">
        <span className="col-start-1 row-start-1 text-xs font-medium text-muted-foreground">
          {pool.kind === "gpu"
            ? t(m.gpuIndex, { index: String(pool.gpu_index) })
            : label}
        </span>
        <span
          aria-label={t(m.poolInUse, {
            pool: label,
            total: formatGigabytes(pool.total_bytes, t),
            used: formatGigabytes(pool.used_bytes, t),
          })}
          className="col-span-2 row-start-2 flex h-2 min-w-0 overflow-hidden rounded-full bg-muted sm:col-span-1 sm:col-start-2 sm:row-start-1"
          role="img"
        >
          {activeHolders.map((holder) => (
            <span
              className={cn(
                "h-full border-r-2 border-card last:border-r-0",
                colorOf(holder.id),
              )}
              key={holder.id}
              style={{ width: width(holder.bytes) }}
              title={t(m.memoryExternalItem, {
                name: holder.name,
                size: formatGigabytes(holder.bytes, t),
              })}
            />
          ))}
          {hasNamedExternal ? (
            externalSegments.map((segment) => (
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
            ))
          ) : otherBytes > 0 ? (
            <span
              className={cn("h-full", memoryExternalSegmentColor)}
              style={{ width: width(otherBytes) }}
              title={t(m.otherAppsSize, {
                size: formatGigabytes(otherBytes, t),
              })}
            />
          ) : null}
          {unaccountedBytes ? (
            <span
              className={cn("h-full", memoryOverheadSegmentColor)}
              style={{ width: width(unaccountedBytes) }}
              title={t(m.systemAndEngineSize, {
                size: formatGigabytes(unaccountedBytes, t),
              })}
            />
          ) : null}
        </span>
        <span className="col-start-2 row-start-1 text-right text-xs whitespace-nowrap tabular-nums text-muted-foreground sm:col-start-3">
          {t(m.memoryFree, { free: formatGigabytes(poolFreeBytes(pool), t) })}
        </span>
      </div>
      {hasLegend ? (
        <ul
          className="mt-1.5 flex flex-wrap gap-x-3 gap-y-1 pl-0 text-[11px] tabular-nums text-muted-foreground sm:pl-[7.75rem]"
          data-pool-legend={pool.id}
        >
          {activeHolders.map((holder) => (
            <li className="flex items-center gap-1.5" key={holder.id}>
              <span
                aria-hidden
                className={cn(
                  "size-1.5 shrink-0 rounded-full",
                  colorOf(holder.id),
                )}
              />
              <span>
                {t(m.memoryExternalItem, {
                  name: holder.name,
                  size: formatGigabytes(holder.bytes, t),
                })}
              </span>
            </li>
          ))}
          {hasNamedExternal ? (
            externalHolders.map((holder) => (
              <li className="flex items-center gap-1.5" key={holder.name}>
                <span
                  aria-hidden
                  className={cn(
                    "size-1.5 shrink-0 rounded-full",
                    memoryExternalSegmentColor,
                  )}
                />
                <span>
                  {t(m.memoryExternalItem, {
                    name: holder.name,
                    size: formatGigabytes(holder.bytes, t),
                  })}
                </span>
              </li>
            ))
          ) : otherBytes > 0 ? (
            <li className="flex items-center gap-1.5">
              <span
                aria-hidden
                className={cn(
                  "size-1.5 shrink-0 rounded-full",
                  memoryExternalSegmentColor,
                )}
              />
              <span>
                {t(m.otherAppsSize, {
                  size: formatGigabytes(otherBytes, t),
                })}
              </span>
            </li>
          ) : null}
          {unaccountedBytes > 0 ? (
            <li className="flex items-center gap-1.5">
              <span
                aria-hidden
                className={cn(
                  "size-1.5 shrink-0 rounded-full",
                  memoryOverheadSegmentColor,
                )}
              />
              <span>
                {t(m.systemAndEngineSize, {
                  size: formatGigabytes(unaccountedBytes, t),
                })}
              </span>
            </li>
          ) : null}
        </ul>
      ) : null}
    </div>
  );
}

/** Memory, hardware, and runtime metadata of one Computer, for people who want the numbers. */
export function AdvancedDialog({
  isLocalDesktop = false,
  onClose,
  status,
  view,
}: {
  isLocalDesktop?: boolean;
  onClose: () => void;
  status?: ModelSourceStatus;
  view: LocalModelsView;
}) {
  const translation = useTranslation();
  const { t } = translation;
  const host = view.computer.host;
  type PoolHolder = LocalModelPool["holders"][number];
  const seenHolderIds = new Set<string>();
  const models: PoolHolder[] = [];
  for (const pool of view.pools) {
    for (const holder of pool.holders) {
      if (seenHolderIds.has(holder.id)) continue;
      seenHolderIds.add(holder.id);
      if (holder.kind === "model") models.push(holder);
    }
  }
  const colorOf = (holderId: string) => {
    const index = models.findIndex((holder) => holder.id === holderId);
    return index < 0
      ? componentColor
      : segmentColors[index % segmentColors.length]!;
  };
  const systemSummary = host
    ? [host.os_label, host.arch].filter(Boolean).join(" · ")
    : undefined;
  const showLegacyGatewayUrl = Boolean(
    status && !status.direct_pi && status.gateway_url?.trim(),
  );

  return (
    <ModalDialog
      closeOnBackdrop
      onClose={onClose}
      size="md"
      title={t(m.detailsOf, { name: view.computer.display_name })}
    >
      <div className="space-y-5 px-5 py-4">
        {view.pools.length ? (
          <section>
            <h3 className="mb-2 text-xs font-medium text-muted-foreground">
              {t(m.factMemory)}
            </h3>
            <div className="divide-y divide-border/50 rounded-2xl bg-muted/35 px-3.5">
              {view.pools.map((pool) => (
                <PoolBar
                  colorOf={colorOf}
                  key={pool.id}
                  pool={pool}
                  view={view}
                />
              ))}
            </div>
          </section>
        ) : null}
        {host ? (
          <section>
            <h3 className="mb-2 text-xs font-medium text-muted-foreground">
              {t(m.hardware)}
            </h3>
            <div className="rounded-2xl bg-muted/35 px-3.5">
              {systemSummary ? (
                <Fact bordered={false} label={t(m.factSystem)}>
                  {systemSummary}
                </Fact>
              ) : null}
              {host.engine_label ? (
                <Fact bordered={Boolean(systemSummary)} label={t(m.factEngine)}>
                  {host.engine_label}
                </Fact>
              ) : null}
              <Fact
                bordered={Boolean(systemSummary || host.engine_label)}
                label={t(m.factMemory)}
              >
                {formatGigabytes(host.ram_total_bytes, t)}
              </Fact>
              {host.gpus.map((gpu) => (
                <Fact
                  className="items-start py-2"
                  key={gpu.index}
                  label={t(m.gpuIndex, { index: String(gpu.index) })}
                >
                  <span className="block">
                    {t(m.gpuFreeOfTotal, {
                      free: formatGigabytes(gpu.free_bytes, t),
                      name: gpu.name,
                      total: formatGigabytes(gpu.total_bytes, t),
                    })}
                  </span>
                  {gpu.uuid ? (
                    <span className="mt-1 flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground">
                      <span className="shrink-0 text-[11px]">
                        {t(m.factGpuUuid)}
                      </span>
                      <CopyableCode
                        label={`${t(m.gpuIndex, { index: String(gpu.index) })} ${t(m.factGpuUuid)}`}
                        value={gpu.uuid}
                      />
                    </span>
                  ) : null}
                </Fact>
              ))}
              <Fact label={t(m.factFreeDisk)}>
                {formatGigabytes(host.disk_free_bytes, t)}
              </Fact>
              <AdvancedStorageFact
                host={host}
                isLocalDesktop={isLocalDesktop}
                viewerIsOwner={view.viewer_is_owner}
              />
            </div>
          </section>
        ) : null}
        <section>
          <h3 className="mb-2 text-xs font-medium text-muted-foreground">
            {t(m.details)}
          </h3>
          <div className="rounded-2xl bg-muted/35 px-3.5">
            <Fact bordered={false} label={t(m.factComputerId)}>
              <CopyableCode
                label={t(m.factComputerId)}
                value={view.computer.computer_id}
              />
            </Fact>
            {view.tool_version ? (
              <Fact label={t(m.factToolVersion)}>
                <code className="font-mono text-xs">{view.tool_version}</code>
              </Fact>
            ) : null}
            {view.observed_at ? (
              <Fact label={t(m.factLastChecked)}>
                <time
                  dateTime={view.observed_at}
                  title={new Date(view.observed_at).toLocaleString(
                    formatLocale(translation.language),
                  )}
                >
                  {relativeTime(view.observed_at, translation)}
                </time>
              </Fact>
            ) : null}
            {status ? (
              <>
                <Fact label={t(m.factActiveMode)}>
                  {t(modelSourceModeLabels[status.mode])}
                  {status.direct_pi ? ` · ${t(m.gatewayDirect)}` : ""}
                </Fact>
                <Fact label={t(m.factRuntime)}>
                  {modelSourceRuntimeLabels[status.runtime]}
                </Fact>
                {status.runtime_model ? (
                  <Fact label={t(m.factRuntimeModel)}>
                    <CopyableCode
                      label={t(m.factRuntimeModel)}
                      value={status.runtime_model}
                    />
                  </Fact>
                ) : null}
                {status.reasoning_effort ? (
                  <Fact label={t(m.factReasoningEffort)}>
                    {reasoningEffortLabel(status.reasoning_effort, t)}
                  </Fact>
                ) : null}
                {showLegacyGatewayUrl && status.gateway_url ? (
                  <Fact label={t(m.factGatewayUrl)}>
                    <CopyableCode
                      label={t(m.factGatewayUrl)}
                      value={status.gateway_url}
                    />
                  </Fact>
                ) : null}
              </>
            ) : null}
          </div>
        </section>
      </div>
    </ModalDialog>
  );
}
