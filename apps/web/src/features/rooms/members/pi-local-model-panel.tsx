import { normalizeLocalPiModel } from "@linger/service-kit/local-pi-model";
import type { ReactNode } from "react";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Spinner } from "@/components/ui/spinner";
import { modelErrorCopy } from "@/features/local-models/local-models-copy";
import { localModelsMessages as lm } from "@/features/local-models/local-models.messages";
import type { LocalModelsView } from "@/features/local-models/local-models-queries";
import {
  formatGigabytes,
  poolLabel,
  type LoadCheck,
  type ModelEntry,
} from "@/features/local-models/local-models-rules";
import {
  evaluateMakeRoom,
  MakeRoomBody,
  type MakeRoomEvaluation,
} from "@/features/local-models/make-room-body";
import { useT } from "@/i18n/use-translation";

import { agentRuntimeMessages as arm } from "./agent-runtime.messages";
import type { PiLocalModelActionState } from "./pi-local-model-readiness";
import { StatusDot, type StatusTone } from "./runtime-setting-rows";

/** Readiness dot and localized status label shown beside a Pi local model option. */
export function LocalModelOptionStatus({ entry }: { entry: ModelEntry }) {
  const t = useT();
  const tone: StatusTone =
    entry.status === "loaded"
      ? "ok"
      : entry.status === "loading"
        ? "info"
        : entry.status === "failed"
          ? "danger"
          : "off";
  const label =
    entry.status === "loaded"
      ? t(lm.statusLoaded)
      : entry.status === "loading"
        ? t(
            entry.model.concurrency_probing
              ? lm.statusProbingConcurrency
              : lm.statusLoading,
          )
        : entry.status === "failed"
          ? t(lm.statusFailed)
          : t(lm.statusIdle);
  return (
    <>
      <StatusDot tone={tone} />
      <span>{label}</span>
    </>
  );
}

export interface PiLocalModelStatusPanelProps {
  actionError?: string;
  actionState: PiLocalModelActionState;
  computerName: string;
  currentAgentManagementId?: string;
  currentModel?: string;
  disabled?: boolean;
  makeRoomEvaluation?: MakeRoomEvaluation;
  modelsLink: (text: string) => ReactNode;
  onRecheck?: () => void;
  onToggleUnload?: (modelId: string, checked: boolean) => void;
  recheckError?: string;
  rechecking?: boolean;
  selectedUnloadIds?: readonly string[];
  view?: LocalModelsView;
}

/**
 * Displays local model readiness feedback and, when memory is tight, an inline
 * Make room selector so users explicitly choose which loaded models to unload
 * before switching or creating an Agent.
 */
export function PiLocalModelStatusPanel({
  actionError,
  actionState,
  computerName,
  currentAgentManagementId,
  currentModel,
  disabled = false,
  makeRoomEvaluation,
  modelsLink,
  onRecheck,
  onToggleUnload,
  recheckError,
  rechecking = false,
  selectedUnloadIds = [],
  view,
}: PiLocalModelStatusPanelProps) {
  const t = useT();
  if (actionState.kind === "none" && !actionError && !recheckError) {
    return null;
  }

  return (
    <div className="space-y-2.5">
      {actionState.kind === "loading" ? (
        <div
          className="flex items-start gap-2 rounded-lg border border-border bg-muted/40 p-3 text-sm text-app-body"
          role="status"
        >
          <span className="mt-0.5 shrink-0">
            <Spinner size={14} />
          </span>
          <span>
            {t(arm.localModelLoadingNotice, {
              computer: computerName,
              name: actionState.entry.model.name,
            })}
          </span>
        </div>
      ) : null}

      {actionState.kind === "readonly" ? (
        <div
          className="rounded-lg border border-border bg-muted/40 p-3 text-sm text-muted-foreground"
          role="status"
        >
          {t(
            actionState.reason === "offline"
              ? arm.localModelOfflineNotice
              : arm.localModelReadOnlyNotice,
            {
              computer: computerName,
              name: actionState.entry.model.name,
            },
          )}
        </div>
      ) : null}

      {actionState.kind === "load" ? (
        actionState.entry.status === "failed" ? (
          <FormFeedback tone="warning">
            {actionState.entry.model.error
              ? t(arm.localModelFailedWithReason, {
                  computer: computerName,
                  name: actionState.entry.model.name,
                  reason: modelErrorCopy(actionState.entry.model.error, t),
                })
              : t(arm.localModelFailedNotice, {
                  computer: computerName,
                  name: actionState.entry.model.name,
                })}
          </FormFeedback>
        ) : (
          <div
            className="rounded-lg border border-border bg-muted/40 p-3 text-sm text-app-body"
            role="status"
          >
            {t(arm.localModelStandbyNotice, {
              computer: computerName,
              name: actionState.entry.model.name,
            })}
          </div>
        )
      ) : null}

      {actionState.kind === "make_room" && view ? (
        <InlineMakeRoomPanel
          check={actionState.check}
          currentAgentManagementId={currentAgentManagementId}
          currentModel={currentModel}
          disabled={disabled}
          entry={actionState.entry}
          evaluation={makeRoomEvaluation}
          modelsLink={modelsLink}
          onRecheck={onRecheck}
          onToggleUnload={onToggleUnload}
          rechecking={rechecking}
          selectedUnloadIds={selectedUnloadIds}
          view={view}
        />
      ) : null}

      {recheckError ? (
        <FormFeedback tone="danger">{recheckError}</FormFeedback>
      ) : null}
      {actionError ? (
        <FormFeedback tone="danger">{actionError}</FormFeedback>
      ) : null}
    </div>
  );
}

function InlineMakeRoomPanel({
  check,
  currentAgentManagementId,
  currentModel,
  disabled,
  entry,
  evaluation: providedEvaluation,
  modelsLink,
  onRecheck,
  onToggleUnload,
  rechecking,
  selectedUnloadIds,
  view,
}: {
  check: LoadCheck;
  currentAgentManagementId?: string;
  currentModel?: string;
  disabled: boolean;
  entry: ModelEntry;
  evaluation?: MakeRoomEvaluation;
  modelsLink: (text: string) => ReactNode;
  onRecheck?: () => void;
  onToggleUnload?: (modelId: string, checked: boolean) => void;
  rechecking: boolean;
  selectedUnloadIds: readonly string[];
  view: LocalModelsView;
}) {
  const t = useT();
  const evaluation =
    providedEvaluation ??
    evaluateMakeRoom({
      check,
      entry,
      selectedUnloadIds,
      view,
    });
  const pool = poolLabel(view, check.pool, t);
  const switchingAway =
    Boolean(currentAgentManagementId) &&
    normalizeLocalPiModel(currentModel) !==
      normalizeLocalPiModel(entry.model.pi_model);
  const affectedNames = [
    ...new Set(
      evaluation.chosenLoaded.flatMap((item) =>
        item.used_by
          .filter(
            (user) =>
              !(switchingAway && user.agent_id === currentAgentManagementId),
          )
          .map((user) => user.name),
      ),
    ),
  ];

  return (
    <div className="space-y-2.5 rounded-lg border border-border bg-muted/25 p-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <p className="text-xs font-medium text-foreground">
          {t(lm.makeRoomTitle)}
        </p>
        {!evaluation.tooBig && onRecheck ? (
          <Button
            disabled={disabled}
            loading={rechecking}
            onClick={onRecheck}
            size="compact"
            type="button"
          >
            {t(lm.recheckMemory)}
          </Button>
        ) : null}
      </div>
      <p className="text-xs text-muted-foreground">
        {t(lm.makeRoomDescription, {
          free: formatGigabytes(check.freeBytes, t),
          name: entry.model.name,
          need: formatGigabytes(check.needBytes, t),
          pool,
        })}
      </p>

      <MakeRoomBody
        affectedNames={affectedNames}
        allowForceLoad={evaluation.allowForceLoad}
        canRecheck={Boolean(onRecheck)}
        check={check}
        compact
        disabled={disabled}
        entry={entry}
        evaluation={evaluation}
        loadedModelUsers={(item) => item.used_by.map((user) => user.name)}
        onToggleUnload={onToggleUnload}
        view={view}
      />

      {evaluation.tooBig || !evaluation.reachable ? (
        <p className="text-xs text-muted-foreground">
          {modelsLink(t(lm.title))}
        </p>
      ) : null}
    </div>
  );
}
