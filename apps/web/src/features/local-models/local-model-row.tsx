import { ArrowDown01Icon, Download01Icon } from "@hugeicons/core-free-icons";
import { isInkling2MiniModelId } from "@linger/service-kit/featured-models";
import { useId, type MouseEvent } from "react";

import { AutoHeight } from "@/components/ui/auto-height";
import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import type {
  TeamHubLocalComputerPage,
  TeamHubTenantAgent,
} from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import type { Message } from "@/i18n/messages";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { customModelsMessages as cm } from "./custom-models.messages";
import {
  type AssignableLocalModelAgent,
  usedByAgentNames,
} from "./local-model-agents";
import { ModelBrandIcon } from "./local-model-brand-icon";
import { ApiAddress, ModelFacts, modelIssue } from "./local-model-details";
import { engineNameCopy } from "./local-model-engine";
import { localImportMessages as im } from "./local-import.messages";
import { blockedStatusMessage } from "./local-models-copy";
import { localModelsMessages as m } from "./local-models.messages";
import type {
  LocalModel,
  LocalModelAction,
  LocalModelsView,
} from "./local-models-queries";
import type { LocalModelStaticMetrics } from "./local-models-static-metrics-queries";
import { WeightUpdate, type WeightAction } from "./weight-update";
import { useSteadyModelDownload } from "./steady-download";
import {
  blockedReason,
  downloadPercent,
  downloadStopped,
  formatGigabytes,
  isStandbyNoRoomModel,
  memoryReclaimable,
  modelBaseName,
  type ModelEntry,
  type ModelStatus,
} from "./local-models-rules";

function rowTone(status: ModelStatus, expanded: boolean): string {
  if (status === "failed") {
    return cn(
      "bg-[var(--app-status-danger-surface)]/30",
      !expanded && "hover:bg-[var(--app-status-danger-surface)]/45",
    );
  }
  if (status === "unavailable") {
    return cn("bg-muted/20", !expanded && "hover:bg-muted/35");
  }
  return cn(expanded ? "bg-muted/[0.14]" : "bg-card hover:bg-muted/30");
}

const statusTags: Record<
  ModelStatus,
  { dot?: string; label: Message<string>; working?: boolean }
> = {
  available: { label: m.statusAvailable },
  downloading: {
    dot: "bg-app-info",
    label: m.statusDownloading,
    working: true,
  },
  failed: { dot: "bg-app-danger", label: m.statusFailed },
  idle: { dot: "bg-muted-foreground/60", label: m.statusIdle },
  loaded: { label: m.statusLoaded },
  loading: { dot: "bg-app-info", label: m.statusLoading, working: true },
  unavailable: { label: m.statusUnavailable },
};

/**
 * The label a row shows while an action that ends its current status is
 * under way: until a snapshot moves the model on, the status alone would
 * read as if nothing had happened.
 */
const endingLabels: Partial<Record<LocalModelAction, Message<string>>> = {
  cancel: m.endingCancel,
  remove: m.endingRemove,
  unload: m.endingUnload,
};

interface Handlers {
  onCancel: () => void;
  onDownload: () => void;
  onLoad: () => void;
  onRelink?: () => void;
  onRemove: () => void;
  onToggle: () => void;
  onUnload: () => void;
  onUseForAgents?: () => void;
}

function stopRowClick(event: MouseEvent) {
  event.stopPropagation();
}

// One short label for the row's state; a model that can simply be
// downloaded, or sits in standby, needs none.
function RowStatusLine({
  progress,
  sourceCue,
  status,
  tag,
}: {
  progress?: number;
  sourceCue?: string;
  status: ModelStatus;
  tag?: { dot?: string; label: Message<string>; working?: boolean };
}) {
  const t = useT();
  if (!tag && !sourceCue) return null;
  return (
    <span
      className="mt-0.5 flex min-w-0 items-start gap-1.5 text-xs text-muted-foreground"
      data-status-line=""
    >
      {tag?.dot ? (
        <span
          aria-hidden
          className={cn("mt-1.5 size-1.5 shrink-0 rounded-full", tag.dot)}
        />
      ) : null}
      <span
        className={cn(
          "min-w-0 leading-snug",
          tag?.working && "town-shimmer-text",
          status === "loaded"
            ? "font-medium text-foreground"
            : status === "failed"
              ? "text-app-danger"
              : tag?.dot && "text-foreground",
        )}
      >
        {tag ? t(tag.label) : null}
        {progress === undefined ? null : ` · ${progress}%`}
        {sourceCue ? (
          <span className="font-normal text-muted-foreground">
            {tag ? ` · ${sourceCue}` : sourceCue}
          </span>
        ) : null}
      </span>
    </span>
  );
}

function DownloadProgress({
  model,
  progress,
}: {
  model: LocalModel;
  progress: number;
}) {
  const t = useT();
  const shownProgress =
    model.download?.step === "verify" && !model.download.total_bytes
      ? 100
      : progress;
  return (
    <div className="px-4 pb-3">
      <span
        aria-label={t(m.downloadProgress, { name: model.name })}
        aria-valuemax={100}
        aria-valuemin={0}
        aria-valuenow={shownProgress}
        className="block h-1.5 overflow-hidden rounded-full bg-muted"
        role="progressbar"
      >
        <span
          className={cn(
            "block h-full origin-left rounded-full bg-app-info transition-transform duration-200 motion-reduce:transition-none",
            model.download?.step === "verify" &&
              "animate-pulse motion-reduce:animate-none",
          )}
          style={{ transform: `scaleX(${shownProgress / 100})` }}
        />
      </span>
    </div>
  );
}

/**
 * One catalog model on one Computer: a full-width Connectors-style card whose
 * header carries the status and one action, and which expands to the details.
 */
export function ModelRow({
  agents,
  assignableAgents = [],
  computer,
  disabled,
  entry,
  expanded,
  onCancelEngineUpgrade,
  onUpdateDriver,
  onUpgradeEngine,
  onWeightUpdate,
  requested,
  selectedForAgents = false,
  staticMetrics,
  switchingForAgents = false,
  useReplacesStart = false,
  view,
  ...handlers
}: Handlers & {
  agents?: readonly TeamHubTenantAgent[];
  assignableAgents?: readonly AssignableLocalModelAgent[];
  computer?: TeamHubLocalComputerPage["items"][number];
  /** Actions are off: the Computer is offline, the viewer only reads, or one is pending. */
  disabled: boolean;
  entry: ModelEntry;
  expanded: boolean;
  onCancelEngineUpgrade?: () => void;
  onUpdateDriver?: () => void;
  onUpgradeEngine?: () => void;
  onWeightUpdate?: WeightAction;
  /** An action asked for and not yet in a snapshot. */
  requested?: LocalModelAction;
  /** Whether this model is currently selected as the Computer's active local model. */
  selectedForAgents?: boolean;
  /** On-demand static recent-50 performance summary shown only inside expanded details. */
  staticMetrics?: LocalModelStaticMetrics;
  switchingForAgents?: boolean;
  /**
   * Agents follow only the Computer's one model, and Use loads it when they
   * need it, so Start beside Use on a stopped model would only repeat it.
   */
  useReplacesStart?: boolean;
  view: LocalModelsView;
}) {
  const t = useT();
  const panelId = useId();
  // What is wrong, if anything, shows on the info icon in its color.
  const issue = modelIssue(entry, view, t, computer);
  // The info icon shows the issue on hover; assistive technology reads it as
  // the row button's description.
  const issueId = useId();
  const { model } = entry;
  const { download: steadyDownload } = useSteadyModelDownload(
    model.id,
    model.state,
    model.download,
  );
  const steadyModel =
    steadyDownload && steadyDownload !== model.download
      ? { ...model, download: steadyDownload }
      : model;
  // A requested load or download reads as started at once; the snapshot that
  // follows says how it went. A cancel can follow a download no snapshot
  // shows yet.
  const status: ModelStatus =
    requested === "load"
      ? "loading"
      : requested === "download" ||
          (requested === "cancel" && entry.status === "available")
        ? "downloading"
        : entry.status;
  const stopped = status === "failed" && downloadStopped(model);
  const standbyNoRoom = status === "idle" && isStandbyNoRoomModel(model);
  const availabilityKind =
    status === "available"
      ? "ready"
      : status === "unavailable"
        ? "blocked"
        : standbyNoRoom
          ? "standby_no_room"
          : "active";
  const ending = requested && endingLabels[requested];
  const agentsUse =
    selectedForAgents ||
    usedByAgentNames(entry, assignableAgents, view.computer.computer_id)
      .length > 0;
  // A stopped model the Agents use resumes; one no Agent uses, or one short
  // of memory (which may never have run), starts, as its info icon says.
  const resumable = status === "idle" && agentsUse && !standbyNoRoom;
  const reclaimable =
    status === "unavailable" && memoryReclaimable(view, model);
  const missingLocalImport = Boolean(
    model.local_import &&
    (model.local_import.missing || model.error?.code === "MODEL_FILES_MISSING"),
  );
  const localImportSourceCue = model.local_import
    ? model.local_import.source_label
      ? t(im.sourceLocalPrefix, { source: model.local_import.source_label })
      : t(im.sourceImportedFallback)
    : undefined;
  const tag = ending
    ? {
        dot: statusTags[status].dot,
        label: stopped && requested === "cancel" ? m.endingDiscard : ending,
        working: true,
      }
    : stopped
      ? { ...statusTags.failed, label: m.statusDownloadFailed }
      : missingLocalImport
        ? { dot: "bg-app-danger", label: im.statusFileMissing }
        : standbyNoRoom
          ? { dot: "bg-app-warning", label: m.statusNotEnoughMemory }
          : status === "unavailable"
            ? { label: blockedStatusMessage(model, reclaimable) }
            : status === "idle"
              ? {
                  dot: "bg-muted-foreground/60",
                  // Only a model the Agents use starts again on its own.
                  label: agentsUse ? m.statusStoppedAutoStart : m.statusStopped,
                }
              : status === "available"
                ? undefined
                : status === "loading" && model.concurrency_probing
                  ? { ...statusTags.loading, label: m.statusCheckingCapacity }
                  : status === "loaded" && agentsUse
                    ? { ...statusTags.loaded, label: m.statusUsedByLinger }
                    : statusTags[status];
  const progress = downloadPercent(steadyModel);
  // One Recommended pill: the catalog's pick before download, and the best
  // fit for this computer once it is installed. The status line says the rest.
  const bestForHost =
    (status === "loaded" || status === "idle") && Boolean(model.best_for_host);
  const recommended =
    (status === "available" && model.recommended) || bestForHost;
  const featured =
    isInkling2MiniModelId(model.id) || model.group_id === "inkling-2-mini";
  const update =
    view.viewer_is_owner &&
    onWeightUpdate &&
    (status === "idle" || status === "loaded")
      ? model.weight_update
      : undefined;
  const baseName = modelBaseName(model);
  const engine = engineNameCopy(model);
  const distinguish =
    engine &&
    (status === "idle" || status === "loaded") &&
    view.viewer_is_owner &&
    view.models.some(
      ({ model: sibling }) =>
        sibling.id !== model.id &&
        (sibling.state === "idle" || sibling.state === "loaded") &&
        (update || sibling.weight_update) &&
        sibling.quant === model.quant &&
        modelBaseName(sibling) === baseName &&
        engineNameCopy(sibling) !== engine,
    );
  const displayName = distinguish ? `${baseName} · ${engine}` : baseName;
  // Short of disk space is temporary, so only models this computer can never
  // run are dimmed.
  const mutedRow = status === "unavailable" && blockedReason(model) !== "disk";
  const isInstalled =
    status === "loaded" ||
    status === "idle" ||
    status === "loading" ||
    (status === "failed" && !stopped);
  const rawSizeBytes =
    isInstalled && model.storage && model.storage.disk_bytes > 0
      ? model.storage.disk_bytes
      : model.download_bytes;
  const sizeText =
    rawSizeBytes && rawSizeBytes > 0
      ? formatGigabytes(rawSizeBytes, t)
      : undefined;
  const sourceSubtitle = [
    localImportSourceCue ??
      (model.origin === "custom" ? t(cm.customCue) : undefined),
    sizeText,
  ]
    .filter(Boolean)
    .join(" · ");
  // Only show a status pill on the row when the state actively needs attention
  // or tells the user the model is running/used.
  const showRowPill =
    status === "loaded" ||
    status === "loading" ||
    status === "failed" ||
    missingLocalImport ||
    standbyNoRoom ||
    (status === "unavailable" &&
      (blockedReason(model) === "disk" || reclaimable)) ||
    Boolean(ending);
  const damagedFiles =
    status === "failed" &&
    (model.error?.code === "CHECKSUM_MISMATCH" ||
      model.error?.code === "CORRUPT_WEIGHTS" ||
      model.error?.code === "MODEL_FILES_MISSING" ||
      model.error?.code === "INVALID_STATE");

  // The button's word, what it does, the action it asks for, and its name
  // with the model for assistive technology.
  const statusAction = (
    {
      available: [
        m.actionDownload,
        handlers.onDownload,
        "download",
        m.downloadModel,
      ],
      downloading: [
        commonMessages.cancel,
        handlers.onCancel,
        "cancel",
        m.cancelModel,
      ],
      failed: stopped
        ? ([
            commonMessages.retry,
            handlers.onDownload,
            "download",
            m.resumeDownloadModel,
          ] as const)
        : missingLocalImport && handlers.onRelink
          ? ([
              im.actionRelink,
              handlers.onRelink,
              "relink",
              im.relinkModelAria,
            ] as const)
          : damagedFiles
            ? ([
                commonMessages.remove,
                handlers.onRemove,
                "remove",
                m.removeModel,
              ] as const)
            : ([
                commonMessages.retry,
                handlers.onLoad,
                "load",
                m.retryModel,
              ] as const),
      idle:
        resumable && !update
          ? ([m.actionResume, handlers.onLoad, "load", m.resumeModel] as const)
          : ([m.actionLoad, handlers.onLoad, "load", m.loadModel] as const),
      loaded: [m.actionUnload, handlers.onUnload, "unload", m.unloadModel],
      loading: null,
      unavailable: null,
    } as const
  )[status];
  const showsSwitchButton =
    !selectedForAgents &&
    (status === "loaded" || status === "idle") &&
    Boolean(handlers.onUseForAgents);
  const action =
    showsSwitchButton && useReplacesStart && status === "idle"
      ? null
      : statusAction;
  // A stopped download has no record to remove; discarding it deletes the
  // kept partial instead.
  const removable =
    status === "loaded" ||
    status === "idle" ||
    (status === "failed" && !stopped);

  return (
    <article
      className={cn(
        "@container relative overflow-hidden transition-colors duration-150 has-[button:focus-visible]:bg-muted/35 motion-reduce:transition-none",
        rowTone(
          status === "unavailable" && !mutedRow ? "available" : status,
          expanded,
        ),
      )}
      data-availability={availabilityKind}
      data-featured={featured || undefined}
      data-issue={issue?.tone}
      data-recommended={recommended || undefined}
      data-status={status}
    >
      <div className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-2 px-4 py-3">
        <div className="col-span-2 col-start-1 row-start-1 min-w-0 @md:col-span-1">
          <button
            aria-controls={panelId}
            aria-describedby={issue ? issueId : undefined}
            aria-expanded={expanded}
            aria-label={displayName}
            className={cn(
              "flex w-full min-w-0 items-center gap-3 rounded-md text-left transition-opacity duration-150 focus-visible:outline-none",
              mutedRow && "opacity-55 hover:opacity-85",
            )}
            onClick={handlers.onToggle}
            type="button"
          >
            <ModelBrandIcon model={model} muted={mutedRow} />
            <span className="min-w-0 flex-1">
              <span className="flex min-w-0 items-center gap-1.5">
                <span
                  className={cn(
                    "text-sm font-medium text-foreground",
                    distinguish ? "min-w-0 break-words" : "truncate",
                  )}
                >
                  {displayName}
                </span>
              </span>
              {status === "downloading" ? (
                <RowStatusLine
                  progress={
                    !ending &&
                    steadyModel.download?.step !== "verify" &&
                    steadyModel.download?.total_bytes
                      ? progress
                      : undefined
                  }
                  status={status}
                  tag={tag}
                />
              ) : sourceSubtitle ? (
                <span className="mt-0.5 block truncate text-xs text-muted-foreground">
                  {sourceSubtitle}
                </span>
              ) : null}
            </span>
          </button>
          {update && onWeightUpdate ? (
            <div
              aria-label={displayName}
              className="mt-1 flex flex-wrap items-center gap-x-2.5 pl-11 text-xs text-muted-foreground"
              role="group"
            >
              <WeightUpdate
                act={onWeightUpdate}
                disabled={disabled || view.computer.status !== "online"}
                update={update}
              />
            </div>
          ) : null}
        </div>
        {!(expanded && issue) && issue ? (
          <span className="sr-only" id={issueId}>
            {issue.text}
          </span>
        ) : null}
        <div
          className={cn(
            "col-span-2 row-start-2 mt-0.5 flex flex-wrap items-center justify-end gap-2 border-t border-border/60 pt-2.5 @md:col-span-1 @md:col-start-2 @md:row-start-1 @md:mt-0 @md:flex-nowrap @md:border-t-0 @md:pt-0",
          )}
        >
          {showRowPill && tag ? (
            <span
              className={cn(
                "inline-flex h-6 shrink-0 items-center gap-1.5 rounded-full px-2.5 text-xs font-medium",
                status === "loaded"
                  ? "bg-muted/80 text-foreground"
                  : status === "failed" || missingLocalImport
                    ? "bg-[var(--app-status-danger-surface)] text-app-danger"
                    : standbyNoRoom
                      ? "bg-[var(--app-status-warning-surface)] text-app-warning"
                      : "bg-muted/80 text-muted-foreground",
              )}
              data-status-line=""
            >
              {tag.dot ? (
                <span
                  aria-hidden
                  className={cn("size-1.5 shrink-0 rounded-full", tag.dot)}
                />
              ) : null}
              <span className={cn(tag.working && "town-shimmer-text")}>
                {t(tag.label)}
              </span>
            </span>
          ) : null}
          {showsSwitchButton ? (
            <Button
              aria-label={t(m.useModelNamed, { name: model.name })}
              className="px-2.5"
              disabled={disabled}
              loading={switchingForAgents}
              onClick={(event) => {
                stopRowClick(event);
                handlers.onUseForAgents?.();
              }}
              size="compact"
              tone="primary"
            >
              {t(m.useModel)}
            </Button>
          ) : null}
          {/* While a cancel, unload or remove is under way the status line says
              so; the button would only repeat it. */}
          {action && !(ending && requested === action[2]) ? (
            status === "available" ? (
              <Button
                aria-label={t(action[3], { name: model.name })}
                disabled={disabled}
                onClick={(event) => {
                  stopRowClick(event);
                  action[1]();
                }}
                size="compact"
                title={t(action[3], { name: model.name })}
                tone="ghost"
              >
                <Icon icon={Download01Icon} size={16} />
              </Button>
            ) : (
              <Button
                aria-label={t(action[3], { name: model.name })}
                className="px-2.5"
                disabled={disabled}
                onClick={(event) => {
                  stopRowClick(event);
                  action[1]();
                }}
                size="compact"
                tone={
                  status === "downloading"
                    ? "ghost"
                    : action[2] === "relink"
                      ? "primary"
                      : damagedFiles
                        ? "danger"
                        : "subtle"
                }
              >
                {t(action[0])}
              </Button>
            )
          ) : null}
          <button
            aria-hidden
            className="grid size-7 shrink-0 place-items-center rounded-lg text-muted-foreground/45 outline-none transition-colors duration-150 hover:bg-muted/70 hover:text-muted-foreground focus:outline-none focus-visible:outline-none motion-reduce:transition-none"
            onClick={handlers.onToggle}
            tabIndex={-1}
            type="button"
          >
            <Icon
              className={cn(
                "transition-transform duration-200 motion-reduce:transition-none",
                !expanded && "-rotate-90",
              )}
              icon={ArrowDown01Icon}
              size={14}
            />
          </button>
        </div>
      </div>
      {entry.status === "downloading" ? (
        <DownloadProgress model={steadyModel} progress={progress} />
      ) : null}
      <AutoHeight open={expanded}>
        <div
          aria-label={t(m.detailsOf, { name: model.name })}
          // Same inset as the header, so the footer's ends line up with the
          // icon and the chevron, and the figures sit centered in the card.
          className="border-t border-border/40 bg-muted/20 px-4 py-4"
          id={panelId}
          role="region"
        >
          {issue ? (
            <p
              className={cn(
                "mb-3 rounded-lg border px-3 py-2 text-xs leading-relaxed",
                issue.tone === "danger"
                  ? "border-app-danger/25 bg-[var(--app-status-danger-surface)]/45 text-app-danger"
                  : issue.tone === "warning"
                    ? "border-app-warning/25 bg-[var(--app-status-warning-surface)]/45 text-app-warning"
                    : "border-border/60 bg-muted/40 text-muted-foreground",
              )}
              data-expanded-issue={issue.tone}
              id={expanded ? issueId : undefined}
            >
              {issue.text}
            </p>
          ) : null}
          <ModelFacts
            agents={agents}
            disabled={disabled}
            entry={entry}
            onCancelEngineUpgrade={onCancelEngineUpgrade}
            onUpdateDriver={onUpdateDriver}
            onUpgradeEngine={onUpgradeEngine}
            staticMetrics={staticMetrics}
            view={view}
          />
          {/* One quiet line: the API address on request, then Remove. */}
          {model.endpoint || removable || stopped ? (
            <div className="mt-4 flex flex-wrap items-center justify-between gap-2 border-t border-border/40 pt-3">
              {model.endpoint ? (
                <ApiAddress
                  endpoint={model.endpoint.base_url}
                  name={model.name}
                />
              ) : (
                <span />
              )}
              {removable || stopped ? (
                <Button
                  className="-mr-2.5 text-app-danger! hover:bg-[var(--app-status-danger-surface)]!"
                  data-voice-risk="never"
                  disabled={disabled}
                  loading={requested === (removable ? "remove" : "cancel")}
                  onClick={removable ? handlers.onRemove : handlers.onCancel}
                  size="compact"
                  tone="ghost"
                >
                  {t(
                    removable
                      ? model.local_import
                        ? im.removeFromLinger
                        : m.removeFromComputer
                      : m.discardDownload,
                  )}
                </Button>
              ) : null}
            </div>
          ) : null}
        </div>
      </AutoHeight>
    </article>
  );
}
