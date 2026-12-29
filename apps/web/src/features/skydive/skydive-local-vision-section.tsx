import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState } from "react";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Skeleton } from "@/components/ui/skeleton";
import { ModelBrandIcon } from "@/features/local-models/local-model-brand-icon";
import {
  actionErrorCopy,
  modelErrorCopy,
} from "@/features/local-models/local-models-copy";
import {
  actOnLocalComputerModel,
  invalidateOfflineComputer,
  localModelActionMutationKey,
  localModelsQueryKey,
  localModelsQueryOptions,
  type LocalModelActionInput,
} from "@/features/local-models/local-models-queries";
import {
  downloadStopped,
  modelBaseName,
  modelEntries,
} from "@/features/local-models/local-models-rules";
import { SettingsStatusBadge } from "@/features/settings/settings-ui";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { useT } from "@/i18n/use-translation";

import {
  isLocalModelRunnable,
  localModelKey,
  type SkydiveConfiguredModelSummary,
} from "./skydive-bridge";
import {
  isVisionLocalModel,
  matchesActiveLocalKey,
  useSkydiveComputerTarget,
} from "./skydive-computer-target";
import { skydiveSettingsMessages as m } from "./skydive-settings.messages";
import {
  SkydiveCollapsibleRow,
  SkydiveSettingsLinkCard,
} from "./skydive-shared-ui";

function FallbackLocalVisionList({
  activeLocalKey,
  activeSource,
  busy,
  configuredLocalModels,
  modelsHref,
  onSelectLocalModel,
}: {
  activeLocalKey?: string;
  activeSource?: "byok" | "local-downloaded";
  busy: boolean;
  configuredLocalModels: readonly SkydiveConfiguredModelSummary[];
  modelsHref: string;
  onSelectLocalModel: (localModelId: string) => void;
}) {
  const t = useT();
  if (configuredLocalModels.length === 0) {
    return (
      <SkydiveSettingsLinkCard
        dataAttr="local"
        label={t(m.openModels)}
        to={modelsHref}
      />
    );
  }
  return (
    <ul className="divide-y divide-border/40" data-skydive-inline-local="">
      {configuredLocalModels.map((item) => {
        const itemKey = localModelKey(item);
        const itemRunnable = isLocalModelRunnable(item);
        const itemActive =
          activeSource === "local-downloaded" &&
          itemRunnable &&
          itemKey === activeLocalKey;
        const itemTitle = item.displayName ?? item.model;
        const showModelId =
          Boolean(item.displayName) && item.displayName !== item.model;
        return (
          <li
            className="flex flex-wrap items-center justify-between gap-2 py-2 first:pt-0 last:pb-0"
            key={itemKey}
          >
            <div className="min-w-0 flex-1">
              <div className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5">
                <span className="truncate text-xs font-medium text-foreground">
                  {itemTitle}
                </span>
                {showModelId ? (
                  <span className="truncate font-mono text-xs text-muted-foreground">
                    {item.model}
                  </span>
                ) : null}
              </div>
              {itemRunnable && item.baseUrl ? (
                <p className="mt-0.5 truncate font-mono text-xs text-muted-foreground">
                  {item.baseUrl}
                </p>
              ) : null}
            </div>
            <div className="flex shrink-0 items-center gap-2">
              <SettingsStatusBadge tone="neutral">
                {itemRunnable ? t(m.modelLoaded) : t(m.modelNotLoaded)}
              </SettingsStatusBadge>
              {itemRunnable ? (
                <Button
                  aria-label={
                    itemActive
                      ? t(m.modelActiveNamed, { name: itemTitle })
                      : t(m.modelUseNamed, { name: itemTitle })
                  }
                  aria-pressed={itemActive}
                  disabled={busy}
                  onClick={() => {
                    if (!itemActive) onSelectLocalModel(itemKey);
                  }}
                  size="compact"
                  tone={itemActive ? "primary" : "secondary"}
                >
                  {itemActive ? t(m.modelActive) : t(m.modelUse)}
                </Button>
              ) : null}
            </div>
          </li>
        );
      })}
    </ul>
  );
}

/**
 * Downloaded-only local vision model picker for Skydive.
 * Never lists catalog downloads or exposes Unload/Delete library controls.
 */
function InlineLocalVisionPanel({
  activeLocalKey,
  activeSource,
  busy,
  configuredLocalModels,
  modelsHref,
  onConfigChanged,
  onSelectLocalModel,
  tenantId,
}: {
  activeLocalKey?: string;
  activeSource?: "byok" | "local-downloaded";
  busy: boolean;
  configuredLocalModels: readonly SkydiveConfiguredModelSummary[];
  modelsHref: string;
  onConfigChanged: () => void;
  onSelectLocalModel: (localModelId: string) => void;
  tenantId: string;
}) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const {
    computer,
    computerId,
    isPending: computersPending,
  } = useSkydiveComputerTarget(tenantId);

  const modelsQuery = useQuery({
    ...localModelsQueryOptions(client, tenantId, computerId ?? ""),
    enabled: Boolean(computerId),
  });

  const [actionError, setActionError] = useState<string | null>(null);
  const [pendingModels, setPendingModels] = useState<ReadonlySet<string>>(
    () => new Set(),
  );

  const actionMutation = useMutation({
    mutationKey: computerId
      ? localModelActionMutationKey(tenantId, computerId)
      : ["skydive-inline-local-noop"],
    mutationFn: (input: LocalModelActionInput) => {
      if (!computerId) return Promise.reject(new Error("Computer unavailable"));
      return actOnLocalComputerModel(client, tenantId, computerId, input);
    },
    onMutate: (variables) => {
      setActionError(null);
      setPendingModels((prev) => new Set(prev).add(variables.modelId));
    },
    onError: (err) => {
      const code = err instanceof TeamHubError ? err.code : undefined;
      if (code === "LOCAL_COMPUTER_OFFLINE" && computerId) {
        void invalidateOfflineComputer(queryClient, tenantId, computerId);
      }
      setActionError(actionErrorCopy(code, t));
    },
    onSettled: (_data, _error, variables) => {
      setPendingModels((prev) => {
        if (!prev.has(variables.modelId)) return prev;
        const next = new Set(prev);
        next.delete(variables.modelId);
        return next;
      });
      if (computerId) {
        void queryClient.invalidateQueries({
          queryKey: localModelsQueryKey(tenantId, computerId),
        });
      }
      onConfigChanged();
    },
  });

  const downloadedEntries = useMemo(() => {
    const view = modelsQuery.data;
    if (!view?.available) return [];
    return modelEntries(view).filter(
      (entry) =>
        isVisionLocalModel(entry.model) &&
        (entry.status === "loaded" ||
          entry.status === "idle" ||
          entry.status === "loading" ||
          (entry.status === "failed" && !downloadStopped(entry.model))),
    );
  }, [modelsQuery.data]);

  const diskStatusSignature = useMemo(() => {
    if (!modelsQuery.data) return null;
    const parts: string[] = [];
    for (const entry of downloadedEntries) {
      if (entry.status === "loaded" || entry.status === "idle") {
        parts.push(`${entry.model.id}:${entry.status}`);
      }
    }
    return parts.join(",");
  }, [downloadedEntries, modelsQuery.data]);

  const prevStatusSigRef = useRef<string | null>(null);
  useEffect(() => {
    if (diskStatusSignature === null) return;
    if (prevStatusSigRef.current === null) {
      prevStatusSigRef.current = diskStatusSignature;
      return;
    }
    if (prevStatusSigRef.current !== diskStatusSignature) {
      prevStatusSigRef.current = diskStatusSignature;
      onConfigChanged();
    }
  }, [diskStatusSignature, onConfigChanged]);

  if (computersPending || (computerId && modelsQuery.isPending)) {
    return (
      <div className="space-y-2.5" data-skydive-inline-local-loading="">
        <Skeleton className="h-4 w-44" />
        <Skeleton className="h-10 w-full rounded-lg" />
      </div>
    );
  }

  const view = modelsQuery.data;
  const offline =
    computer?.status === "offline" || view?.computer.status === "offline";

  if (!computerId || !view?.available) {
    return (
      <FallbackLocalVisionList
        activeLocalKey={activeLocalKey}
        activeSource={activeSource}
        busy={busy}
        configuredLocalModels={configuredLocalModels}
        modelsHref={modelsHref}
        onSelectLocalModel={onSelectLocalModel}
      />
    );
  }

  if (downloadedEntries.length === 0) {
    return (
      <SkydiveSettingsLinkCard
        dataAttr="local"
        label={t(m.openModels)}
        to={modelsHref}
      />
    );
  }

  const canManage = view.viewer_is_owner && !offline;

  return (
    <div className="space-y-3" data-skydive-inline-local="">
      {actionError ? (
        <FormFeedback tone="danger">{actionError}</FormFeedback>
      ) : null}

      <ul className="divide-y divide-border/40 rounded-xl bg-card px-3 shadow-outline">
        {downloadedEntries.map(({ model, status }) => {
          const title = modelBaseName(model);
          const isPending = pendingModels.has(model.id);
          const isLoaded = status === "loaded";
          const isActive =
            activeSource === "local-downloaded" &&
            isLoaded &&
            matchesActiveLocalKey(model, activeLocalKey);
          const failedErrorText =
            status === "failed" && model.error
              ? modelErrorCopy(model.error, t)
              : undefined;
          const statusLabel =
            status === "loaded"
              ? t(m.modelLoaded)
              : status === "loading"
                ? t(m.inlineLocalLoading)
                : t(m.modelNotLoaded);

          return (
            <li
              className="flex flex-wrap items-center justify-between gap-2.5 py-2.5"
              key={model.id}
            >
              <div className="flex min-w-0 flex-1 items-center gap-2.5">
                <ModelBrandIcon model={model} />
                <div className="min-w-0 flex-1">
                  <div className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5">
                    <span className="truncate text-xs font-medium text-foreground">
                      {title}
                    </span>
                    {model.quant ? (
                      <span className="shrink-0 font-mono text-[11px] text-muted-foreground">
                        {model.quant}
                      </span>
                    ) : null}
                  </div>
                  {failedErrorText ? (
                    <p className="mt-0.5 text-[11px] text-app-danger">
                      {failedErrorText}
                    </p>
                  ) : null}
                </div>
              </div>

              <div className="flex shrink-0 items-center gap-1.5">
                <SettingsStatusBadge
                  tone={status === "failed" ? "danger" : "neutral"}
                >
                  {statusLabel}
                </SettingsStatusBadge>

                {isLoaded ? (
                  <Button
                    aria-label={
                      isActive
                        ? t(m.modelActiveNamed, { name: title })
                        : t(m.modelUseNamed, { name: title })
                    }
                    aria-pressed={isActive}
                    disabled={busy || offline}
                    onClick={() => {
                      if (!isActive) onSelectLocalModel(model.id);
                    }}
                    size="compact"
                    tone={isActive ? "primary" : "secondary"}
                  >
                    {isActive ? t(m.modelActive) : t(m.modelUse)}
                  </Button>
                ) : (status === "idle" || status === "failed") && canManage ? (
                  <Button
                    disabled={isPending}
                    loading={isPending}
                    onClick={() =>
                      actionMutation.mutate({
                        action: "load",
                        modelId: model.id,
                      })
                    }
                    size="compact"
                    tone="secondary"
                  >
                    {status === "failed"
                      ? t(m.inlineLocalRetry)
                      : t(m.inlineLocalLoad)}
                  </Button>
                ) : null}
              </div>
            </li>
          );
        })}
      </ul>
    </div>
  );
}

export function SkydiveLocalModelsRow({
  activeLocalKey,
  activeSource,
  busy,
  canInlineConfig,
  configuredLocal,
  configuredLocalModels,
  modelsHref,
  onConfigChanged,
  onSelectLocalModel,
  tenantId,
}: {
  activeLocalKey?: string;
  activeSource?: "byok" | "local-downloaded";
  busy: boolean;
  canInlineConfig: boolean;
  configuredLocal?: SkydiveConfiguredModelSummary;
  configuredLocalModels: readonly SkydiveConfiguredModelSummary[];
  modelsHref: string;
  onConfigChanged: () => void;
  onSelectLocalModel: (localModelId: string) => void;
  tenantId: string;
}) {
  const t = useT();
  const hasConfiguredLocal = Boolean(
    configuredLocal && configuredLocalModels.length > 0,
  );
  const configuredLocalRunnable = isLocalModelRunnable(configuredLocal);
  const isLocalActive =
    activeSource === "local-downloaded" && configuredLocalRunnable;
  const primaryTitle = configuredLocal
    ? (configuredLocal.displayName ?? configuredLocal.model)
    : undefined;

  return (
    <SkydiveCollapsibleRow
      actions={(expanded) =>
        hasConfiguredLocal && configuredLocal ? (
          configuredLocalRunnable ? (
            <Button
              aria-pressed={isLocalActive}
              className="relative z-10"
              disabled={busy}
              onClick={() => {
                if (!isLocalActive) {
                  onSelectLocalModel(localModelKey(configuredLocal));
                }
              }}
              size="compact"
              tone={isLocalActive ? "primary" : "secondary"}
            >
              {isLocalActive ? t(m.modelActive) : t(m.modelUse)}
            </Button>
          ) : (
            <>
              <SettingsStatusBadge tone="neutral">
                {t(m.modelNotLoaded)}
              </SettingsStatusBadge>
              {!expanded ? (
                <span className="text-xs font-medium text-foreground">
                  {t(m.configureInModels)}
                </span>
              ) : null}
            </>
          )
        ) : (
          <>
            <SettingsStatusBadge tone="neutral">
              {t(m.modelNotConfigured)}
            </SettingsStatusBadge>
            {!expanded ? (
              <span className="text-xs font-medium text-foreground">
                {t(m.configureInModels)}
              </span>
            ) : null}
          </>
        )
      }
      label={t(m.sourceLocal)}
      subtitle={
        primaryTitle ? (
          <span className="mt-0.5 flex max-w-full items-center gap-1.5 text-xs text-muted-foreground">
            <span className="truncate font-mono">{primaryTitle}</span>
            {configuredLocalModels.length > 1 ? (
              <>
                <span aria-hidden="true">·</span>
                <span className="shrink-0">
                  {t(m.localModelsCount, {
                    count: configuredLocalModels.length,
                  })}
                </span>
              </>
            ) : null}
          </span>
        ) : undefined
      }
    >
      {canInlineConfig ? (
        <InlineLocalVisionPanel
          activeLocalKey={activeLocalKey}
          activeSource={activeSource}
          busy={busy}
          configuredLocalModels={configuredLocalModels}
          modelsHref={modelsHref}
          onConfigChanged={onConfigChanged}
          onSelectLocalModel={onSelectLocalModel}
          tenantId={tenantId}
        />
      ) : (
        <FallbackLocalVisionList
          activeLocalKey={activeLocalKey}
          activeSource={activeSource}
          busy={busy}
          configuredLocalModels={configuredLocalModels}
          modelsHref={modelsHref}
          onSelectLocalModel={onSelectLocalModel}
        />
      )}
    </SkydiveCollapsibleRow>
  );
}
