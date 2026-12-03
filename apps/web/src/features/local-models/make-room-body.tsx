import { FormFeedback } from "@/components/ui/form-feedback";
import { sourceCheckClassName } from "@/features/settings/provider-selection-picker";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { localModelsMessages as m } from "./local-models.messages";
import type { LocalModelsView } from "./local-models-queries";
import {
  formatGigabytes,
  joinList,
  makesRoom,
  placeName,
  poolLabel,
  poolOtherBytes,
  poolUnaccountedBytes,
  type LoadCheck,
  type ModelEntry,
} from "./local-models-rules";

export interface EvaluateMakeRoomInput {
  check: LoadCheck;
  entry: ModelEntry;
  hasForceLoadHandler?: boolean;
  selectedUnloadIds: readonly string[];
  view: LocalModelsView;
}

export interface MakeRoomEvaluation {
  allowForceLoad: boolean;
  chosen: ReadonlySet<string>;
  chosenLoaded: ModelEntry[];
  effectiveSelected: string[];
  enough: boolean;
  otherBytes: number;
  reachable: boolean;
  remainingShortfallBytes: number;
  roomFreeNow: boolean;
  tooBig: boolean;
  unaccountedBytes: number;
  unifiedFitsHardware: boolean;
}

/**
 * Evaluates Make room memory arithmetic, filtered unload selection, and
 * elastic-admission force-load eligibility from the latest snapshot.
 */
export function evaluateMakeRoom({
  check,
  entry,
  hasForceLoadHandler = false,
  selectedUnloadIds,
  view,
}: EvaluateMakeRoomInput): MakeRoomEvaluation {
  const roomFreeNow = check.freeBytes >= check.needBytes;
  const loadedIds = new Set(check.loaded.map((item) => item.model.id));
  const effectiveSelected = roomFreeNow
    ? []
    : selectedUnloadIds.filter((id) => loadedIds.has(id));
  const chosen = new Set(effectiveSelected);
  const enough = roomFreeNow || makesRoom(check, chosen);
  // Whether unloading every model offered here frees enough; when not, what
  // else holds the memory is the thing to show.
  const reachable = roomFreeNow || makesRoom(check, loadedIds);
  // Free memory never exceeds the pool's total, whatever else closes.
  const tooBig = check.needBytes > check.pool.total_bytes;
  const otherBytes = poolOtherBytes(check.pool);
  const unaccountedBytes = poolUnaccountedBytes(check.pool);
  const unifiedFitsHardware =
    check.pool.kind === "unified" &&
    (view.computer.host?.ram_total_bytes ?? 0) >= check.needBytes;
  const chosenLoaded = check.loaded.filter((item) => chosen.has(item.model.id));
  const selectedFreedBytes = chosenLoaded.reduce(
    (sum, item) => sum + item.model.memory_bytes,
    0,
  );
  const remainingShortfallBytes = Math.max(
    0,
    check.needBytes - (check.freeBytes + selectedFreedBytes),
  );
  // Older Computers (< 0.66.0) reject `force` and never report
  // `minimum_memory_bytes` or `can_force`, so pre-load unified fallback
  // applies only when the snapshot carries admission-v2 metadata.
  const supportsElasticAdmission =
    entry.model.minimum_memory_bytes !== undefined;
  const allowForceLoad =
    !roomFreeNow &&
    !enough &&
    hasForceLoadHandler &&
    (check.canForce === true ||
      entry.model.error?.can_force === true ||
      (check.canForce !== false &&
        entry.model.error?.can_force !== false &&
        supportsElasticAdmission &&
        unifiedFitsHardware));

  return {
    allowForceLoad,
    chosen,
    chosenLoaded,
    effectiveSelected,
    enough,
    otherBytes,
    reachable,
    remainingShortfallBytes,
    roomFreeNow,
    tooBig,
    unaccountedBytes,
    unifiedFitsHardware,
  };
}

export interface MakeRoomBodyProps {
  affectedNames: readonly string[];
  allowForceLoad: boolean;
  canRecheck: boolean;
  check: LoadCheck;
  compact?: boolean;
  disabled?: boolean;
  entry: ModelEntry;
  evaluation: MakeRoomEvaluation;
  loadedModelUsers: (item: ModelEntry) => readonly string[];
  onToggleUnload?: (modelId: string, checked: boolean) => void;
  view: LocalModelsView;
}

/**
 * Shared Make room body rendered by both the Settings › Models dialog and the
 * inline Pi local-model panel inside Agent runtime and creation dialogs.
 */
export function MakeRoomBody({
  affectedNames,
  allowForceLoad,
  canRecheck,
  check,
  compact = false,
  disabled = false,
  entry,
  evaluation,
  loadedModelUsers,
  onToggleUnload,
  view,
}: MakeRoomBodyProps) {
  const t = useT();
  const {
    chosen,
    enough,
    otherBytes,
    reachable,
    remainingShortfallBytes,
    roomFreeNow,
    tooBig,
    unaccountedBytes,
    unifiedFitsHardware,
  } = evaluation;
  const pool = poolLabel(view, check.pool, t);
  const place = placeName(view, check.pool.id, t);
  const inUse = [
    ...(otherBytes
      ? [{ bytes: otherBytes, id: "other-apps", name: t(m.otherApps) }]
      : []),
    ...(unaccountedBytes
      ? [
          {
            bytes: unaccountedBytes,
            id: "system-engine",
            name: t(m.systemAndEngine),
          },
        ]
      : []),
    ...check.kept,
  ];

  return (
    <>
      {roomFreeNow ? (
        <FormFeedback tone="success">
          {t(m.roomFreeNow, {
            free: formatGigabytes(check.freeBytes, t),
          })}
        </FormFeedback>
      ) : check.loaded.length > 0 ? (
        <fieldset className="grid gap-1.5" disabled={disabled}>
          <legend
            className={cn(
              "text-xs font-medium text-muted-foreground",
              compact ? "mb-1" : "mb-1.5",
            )}
          >
            {t(m.unloadTheseLegend)}
          </legend>
          <div className="overflow-hidden rounded-lg border border-border bg-card">
            {check.loaded.map((item) => {
              const userNames = loadedModelUsers(item);
              return (
                <label
                  className={cn(
                    "flex cursor-pointer items-center gap-2.5 px-3 text-sm transition-colors duration-150 motion-reduce:transition-none",
                    compact ? "min-h-10 py-1.5" : "min-h-11 py-2",
                    chosen.has(item.model.id)
                      ? "bg-app-selected text-app-ink"
                      : "text-app-body hover:bg-app-hover",
                  )}
                  key={item.model.id}
                >
                  <input
                    checked={chosen.has(item.model.id)}
                    className={sourceCheckClassName}
                    onChange={(event) =>
                      onToggleUnload?.(item.model.id, event.target.checked)
                    }
                    type="checkbox"
                  />
                  <span className="min-w-0 flex-1 truncate font-medium">
                    {item.model.name}
                  </span>
                  <span className="truncate text-xs text-muted-foreground">
                    {userNames.length
                      ? t(m.usedByNames, { names: joinList(userNames, t) })
                      : t(m.notUsed)}
                  </span>
                  <span className="w-16 shrink-0 text-right text-xs tabular-nums text-muted-foreground">
                    {formatGigabytes(item.model.memory_bytes, t)}
                  </span>
                </label>
              );
            })}
          </div>
        </fieldset>
      ) : null}

      {tooBig ? (
        <FormFeedback tone="danger">
          {t(m.tooBig, {
            name: entry.model.name,
            pool,
            total: formatGigabytes(check.pool.total_bytes, t),
          })}
        </FormFeedback>
      ) : reachable ? null : (
        <>
          {inUse.length > 0 ? (
            <ul
              aria-label={t(m.alsoUsingMemory)}
              className="overflow-hidden rounded-lg border border-border bg-muted/40"
            >
              {inUse.map((holder) => (
                <li
                  className={cn(
                    "flex items-center gap-2 px-3 text-app-body",
                    compact ? "min-h-8 py-1 text-xs" : "min-h-9 py-1.5 text-sm",
                  )}
                  key={holder.id}
                >
                  <span className="min-w-0 flex-1 truncate">{holder.name}</span>
                  <span className="w-16 shrink-0 text-right text-xs tabular-nums text-muted-foreground">
                    {formatGigabytes(holder.bytes, t)}
                  </span>
                </li>
              ))}
            </ul>
          ) : null}
          <FormFeedback tone="danger">
            {otherBytes > 0
              ? t(
                  canRecheck ? m.otherAppsCloseRecheck : m.otherAppsCloseRetry,
                  {
                    place: place ?? t(m.placeMemory),
                    size: formatGigabytes(otherBytes, t),
                  },
                )
              : unifiedFitsHardware
                ? t(
                    canRecheck
                      ? m.closeOtherAppsRecheck
                      : m.closeOtherAppsRetry,
                    { place: place ?? t(m.placeMemory) },
                  )
                : t(m.unloadNotEnough)}
          </FormFeedback>
        </>
      )}

      {reachable && !enough && otherBytes > 0 ? (
        <FormFeedback tone="warning">
          {t(m.otherAppsOnPool, {
            pool,
            size: formatGigabytes(otherBytes, t),
          })}
        </FormFeedback>
      ) : reachable && !enough && remainingShortfallBytes > 0 ? (
        <FormFeedback tone="info">
          {t(m.selectMore, {
            name: entry.model.name,
            size: formatGigabytes(remainingShortfallBytes, t),
          })}
        </FormFeedback>
      ) : null}

      {allowForceLoad ? (
        <FormFeedback tone="warning">{t(m.loadAnywayWarning)}</FormFeedback>
      ) : null}

      {affectedNames.length > 0 ? (
        <FormFeedback tone="info">
          {t(m.affectedUntilReload, { names: joinList(affectedNames, t) })}
        </FormFeedback>
      ) : null}
    </>
  );
}
