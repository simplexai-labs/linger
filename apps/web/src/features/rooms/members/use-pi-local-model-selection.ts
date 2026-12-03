import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";

import {
  classifyPiLocalModelsState,
  type PiLocalModelsState,
} from "@/features/local-computer/pi-runtime-setup-guidance";
import {
  actOnLocalComputerModel,
  invalidateOfflineComputer,
  localModelsQueryKey,
  localModelsQueryOptions,
  type LocalModelsView,
  refreshLocalComputerModels,
} from "@/features/local-models/local-models-queries";
import {
  makeRoomSelection,
  type ModelEntry,
} from "@/features/local-models/local-models-rules";
import {
  evaluateMakeRoom,
  type MakeRoomEvaluation,
} from "@/features/local-models/make-room-body";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { useT } from "@/i18n/use-translation";

import { agentRuntimeMessages } from "./agent-runtime.messages";
import type { PiLocalModelStatusPanelProps } from "./pi-local-model-panel";
import {
  findLocalModelByPiModel,
  formatLocalModelActionError,
  indexLocalModelsByPiModel,
  type PiLocalModelActionState,
  resolvePiLocalModelActionState,
  sortPiModelOptions,
} from "./pi-local-model-readiness";

const EMPTY_LOCAL_MODEL_MAP: ReadonlyMap<string, ModelEntry> = new Map();

export interface UsePiLocalModelSelectionInput<
  TModel extends { id: string },
  TPayload,
> {
  /** Whether load/Make room actions apply for the current selection. */
  actionEnabled: boolean;
  client: Partial<Pick<TeamHubClient, "api">>;
  computerId: string;
  computerOnline: boolean;
  isPi: boolean;
  models: readonly TModel[];
  onLoadSuccess: (payload: TPayload) => void;
  /** Whether to query the Computer's local-models snapshot. */
  queryEnabled: boolean;
  resolveSelectedModelId: (
    sortedModels: readonly TModel[],
  ) => string | undefined;
  tenantId: string;
}

export interface PiLocalModelSelectionResult<
  TModel extends { id: string },
  TPayload,
> {
  actionState: PiLocalModelActionState;
  allowForceLoad: boolean;
  clearFeedback: () => void;
  isLoadingLocalModels: boolean;
  isLoadPending: boolean;
  localModelsView: LocalModelsView | undefined;
  makeRoomEnough: boolean;
  makeRoomEvaluation: MakeRoomEvaluation | undefined;
  modelOptions: TModel[];
  /** Readiness index shown on model Select options; empty while Computer is offline. */
  optionReadinessByPiModel: ReadonlyMap<string, ModelEntry>;
  panelProps: Pick<
    PiLocalModelStatusPanelProps,
    | "actionError"
    | "actionState"
    | "makeRoomEvaluation"
    | "onRecheck"
    | "onToggleUnload"
    | "recheckError"
    | "rechecking"
    | "selectedUnloadIds"
    | "view"
  >;
  piModelsState: PiLocalModelsState;
  /**
   * Starts a local-model load (with optional unload_first or force) when the
   * current selection requires loading before saving or creating; returns true
   * if handled asynchronously, or false when the caller should proceed directly.
   */
  submitLoad: (payload: TPayload, options?: { force?: boolean }) => boolean;
}

/**
 * Shared Pi local-model readiness query, scoped Make room selection, memory
 * recheck, and load mutation state used by both EditAgentRuntimeDialog and
 * QuickCreateLocalAgentDialog.
 */
export function usePiLocalModelSelection<
  TModel extends { id: string },
  TPayload,
>({
  actionEnabled,
  client,
  computerId,
  computerOnline,
  isPi,
  models,
  onLoadSuccess,
  queryEnabled,
  resolveSelectedModelId,
  tenantId,
}: UsePiLocalModelSelectionInput<
  TModel,
  TPayload
>): PiLocalModelSelectionResult<TModel, TPayload> {
  const t = useT();
  const queryClient = useQueryClient();
  const [unloadSelection, setUnloadSelection] = useState<{
    ids: string[];
    scopeKey: string;
  } | null>(null);
  const [localActionError, setLocalActionError] = useState<{
    message: string;
    scopeKey: string;
  } | null>(null);
  const [recheckError, setRecheckError] = useState<{
    message: string;
    scopeKey: string;
  } | null>(null);

  const apiClient = client.api ? { api: client.api } : undefined;
  const localModels = useQuery({
    ...(apiClient
      ? localModelsQueryOptions(apiClient, tenantId, computerId)
      : {
          queryFn: (): Promise<LocalModelsView> =>
            Promise.reject(
              new Error(t(agentRuntimeMessages.optionsUnavailable)),
            ),
          queryKey: localModelsQueryKey(tenantId, computerId),
        }),
    enabled: Boolean(apiClient && computerId && queryEnabled),
  });

  const piModelsState = classifyPiLocalModelsState(localModels.data);
  const localModelsByPiModel = useMemo(
    () =>
      isPi
        ? indexLocalModelsByPiModel(localModels.data)
        : EMPTY_LOCAL_MODEL_MAP,
    [isPi, localModels.data],
  );
  const effectiveComputerOnline =
    computerOnline && localModels.data?.computer.status !== "offline";
  const optionReadinessByPiModel = effectiveComputerOnline
    ? localModelsByPiModel
    : EMPTY_LOCAL_MODEL_MAP;
  const modelOptions = useMemo(
    () =>
      isPi ? sortPiModelOptions(models, optionReadinessByPiModel) : [...models],
    [isPi, models, optionReadinessByPiModel],
  );
  const selectedModelId = resolveSelectedModelId(modelOptions);
  const selectedLocalEntry =
    isPi && selectedModelId
      ? findLocalModelByPiModel(localModelsByPiModel, selectedModelId)
      : undefined;
  const localModelScopeKey =
    isPi && computerId && selectedLocalEntry
      ? `${computerId}:${selectedLocalEntry.model.id}`
      : undefined;
  const actionState =
    isPi && actionEnabled && selectedModelId
      ? resolvePiLocalModelActionState({
          computerOnline: effectiveComputerOnline,
          entry: selectedLocalEntry,
          view: localModels.data,
        })
      : { kind: "none" as const };
  const makeRoomCheck =
    actionState.kind === "make_room" ? actionState.check : undefined;
  const rawUnloadIds =
    !makeRoomCheck || !localModelScopeKey
      ? []
      : unloadSelection && unloadSelection.scopeKey === localModelScopeKey
        ? unloadSelection.ids
        : makeRoomSelection(makeRoomCheck);
  const makeRoomEvaluation =
    actionState.kind === "make_room" && localModels.data
      ? evaluateMakeRoom({
          check: actionState.check,
          entry: actionState.entry,
          hasForceLoadHandler: Boolean(client.api),
          selectedUnloadIds: rawUnloadIds,
          view: localModels.data,
        })
      : undefined;
  const effectiveUnloadIds = makeRoomEvaluation?.effectiveSelected ?? [];
  const makeRoomEnough = makeRoomEvaluation
    ? !makeRoomEvaluation.tooBig && makeRoomEvaluation.enough
    : true;
  const allowForceLoad = Boolean(makeRoomEvaluation?.allowForceLoad);

  const loadMutation = useMutation({
    mutationFn: async (input: {
      computerId: string;
      force?: boolean;
      modelId: string;
      payload: TPayload;
      scopeKey: string;
      unloadFirst?: string[];
    }) => {
      if (!apiClient) {
        throw new Error(t(agentRuntimeMessages.optionsUnavailable));
      }
      await actOnLocalComputerModel(apiClient, tenantId, input.computerId, {
        action: "load",
        force: input.force,
        modelId: input.modelId,
        unloadFirst: input.unloadFirst,
      });
      return input;
    },
    onError: (cause, input) => {
      setLocalActionError({
        message: formatLocalModelActionError(cause, t),
        scopeKey: input.scopeKey,
      });
      if (
        cause instanceof TeamHubError &&
        cause.code === "LOCAL_COMPUTER_OFFLINE"
      ) {
        void invalidateOfflineComputer(queryClient, tenantId, input.computerId);
      } else {
        void queryClient.invalidateQueries({
          queryKey: localModelsQueryKey(tenantId, input.computerId),
        });
      }
    },
    onMutate: () => {
      setLocalActionError(null);
      setRecheckError(null);
    },
    onSuccess: (input) => {
      void queryClient.invalidateQueries({
        queryKey: localModelsQueryKey(tenantId, input.computerId),
      });
      onLoadSuccess(input.payload);
    },
  });

  const recheckMutation = useMutation({
    mutationFn: async (input: { computerId: string; scopeKey: string }) => {
      if (!apiClient) {
        throw new Error(t(agentRuntimeMessages.optionsUnavailable));
      }
      await refreshLocalComputerModels(apiClient, tenantId, input.computerId);
      return input;
    },
    onError: (cause, input) => {
      setRecheckError({
        message: formatLocalModelActionError(cause, t),
        scopeKey: input.scopeKey,
      });
      if (
        cause instanceof TeamHubError &&
        cause.code === "LOCAL_COMPUTER_OFFLINE"
      ) {
        void invalidateOfflineComputer(queryClient, tenantId, input.computerId);
      }
    },
    onMutate: () => {
      setRecheckError(null);
    },
    onSuccess: (input) => {
      void queryClient.invalidateQueries({
        queryKey: localModelsQueryKey(tenantId, input.computerId),
      });
    },
  });

  const activeLocalActionError =
    localModelScopeKey && localActionError?.scopeKey === localModelScopeKey
      ? localActionError.message
      : undefined;
  const activeRecheckError =
    localModelScopeKey && recheckError?.scopeKey === localModelScopeKey
      ? recheckError.message
      : undefined;

  function clearFeedback() {
    setLocalActionError(null);
    setRecheckError(null);
  }

  function submitLoad(
    payload: TPayload,
    options?: { force?: boolean },
  ): boolean {
    if (
      (actionState.kind !== "load" && actionState.kind !== "make_room") ||
      !computerId
    ) {
      return false;
    }
    loadMutation.mutate({
      computerId,
      force: options?.force ? true : undefined,
      modelId: actionState.entry.model.id,
      payload,
      scopeKey: `${computerId}:${actionState.entry.model.id}`,
      unloadFirst:
        actionState.kind === "make_room" ? effectiveUnloadIds : undefined,
    });
    return true;
  }

  return {
    actionState,
    allowForceLoad,
    clearFeedback,
    isLoadingLocalModels: localModels.isLoading,
    isLoadPending: loadMutation.isPending,
    localModelsView: localModels.data,
    makeRoomEnough,
    makeRoomEvaluation,
    modelOptions,
    optionReadinessByPiModel,
    panelProps: {
      actionError: activeLocalActionError,
      actionState,
      makeRoomEvaluation,
      onRecheck:
        apiClient && computerId && localModelScopeKey
          ? () =>
              recheckMutation.mutate({
                computerId,
                scopeKey: localModelScopeKey,
              })
          : undefined,
      onToggleUnload: localModelScopeKey
        ? (unloadModelId, checked) =>
            setUnloadSelection({
              ids: checked
                ? [...effectiveUnloadIds, unloadModelId]
                : effectiveUnloadIds.filter((id) => id !== unloadModelId),
              scopeKey: localModelScopeKey,
            })
        : undefined,
      recheckError: activeRecheckError,
      rechecking: recheckMutation.isPending,
      selectedUnloadIds: effectiveUnloadIds,
      view: localModels.data,
    },
    piModelsState,
    submitLoad,
  };
}
