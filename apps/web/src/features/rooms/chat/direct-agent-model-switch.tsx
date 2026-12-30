import { ArrowDown01Icon } from "@hugeicons/core-free-icons";
import { sameLocalPiModel } from "@linger/service-kit/local-pi-model";
import {
  useIsFetching,
  useMutation,
  useQueryClient,
} from "@tanstack/react-query";
import { lazy, Suspense, useRef, useState } from "react";

import { Icon } from "@/components/ui/icon";
import { engineBadgeCopy } from "@/features/local-models/local-model-engine";
import { localComputersQueryOptions } from "@/features/local-computer/local-computer-queries";
import { customModelsMessages } from "@/features/local-models/custom-models.messages";
import {
  type LocalModelsView,
  type LocalModelActionInput,
  localModelActionMutationKey,
  actOnLocalComputerModel,
  localModelsQueryKey,
  localModelsQueryOptions,
  tenantLocalModelsQueryKey,
} from "@/features/local-models/local-models-queries";
import { localModelsMessages as m } from "@/features/local-models/local-models.messages";
import {
  WeightUpdate,
  weightDownloadSize,
  type WeightAction,
} from "@/features/local-models/weight-update";
import { teamHubData, teamHubDone } from "@/features/teamhub/teamhub-api";
import { type TeamHubClient } from "@/features/teamhub/teamhub-client";
import type { TeamHubTenantAgent } from "@/features/teamhub/teamhub-types";
import { useT } from "@/i18n/use-translation";
import { agentRuntimeMessages } from "../members/agent-runtime.messages";
import type { AgentRuntimeUpdateInput } from "../members/edit-agent-runtime-dialog";
import {
  reasoningEffortLabel,
  useResolvedAgentModelDisplay,
} from "../members/use-agent-model-selection";
import {
  anotherMeQueryKey,
  tenantAgentAvailabilityQueryKey,
  tenantAgentsQueryKey,
} from "../room-queries";
import "./direct-agent-model-switch.css";

const loadEditAgentRuntimeDialog = () =>
  import("../members/edit-agent-runtime-dialog");

const EditAgentRuntimeDialog = lazy(async () => ({
  default: (await loadEditAgentRuntimeDialog()).EditAgentRuntimeDialog,
}));

interface Props {
  client: TeamHubClient;
  currentActorId?: string;
  registration: TeamHubTenantAgent;
  roomId?: string;
  tenantId: string;
  busy?: boolean;
}

export function DirectAgentModelSwitch(props: Props) {
  const { currentActorId, registration } = props;
  if (!currentActorId || registration.created_by.id !== currentActorId)
    return null;
  return (
    <RuntimeSettingsEntry
      key={JSON.stringify([
        props.tenantId,
        currentActorId,
        registration.actor.id,
        registration.configuration_revision,
        props.roomId,
      ])}
      {...props}
    />
  );
}

function RuntimeSettingsEntry({
  client,
  registration,
  roomId,
  tenantId,
  busy,
}: Props) {
  const t = useT();
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  const effort = registration.runtime.reasoning_effort;
  const { engineBadge, isCustom, label, tooltip, selectedLibrary } =
    useResolvedAgentModelDisplay(client, tenantId, registration.runtime);
  const placement = registration.runtime.placement;
  const computerId =
    placement?.type === "local" && placement.runtime_type === "pi"
      ? placement.computer_id
      : undefined;
  const selected =
    roomId && computerId
      ? selectedUpdate(selectedLibrary, computerId, registration.runtime.model)
      : undefined;
  const offer = selected?.weight_update;
  const hint =
    offer &&
    (offer.state === "available" ||
      offer.state === "paused" ||
      offer.state === "failed" ||
      offer.state === "waiting_for_network")
      ? t(m.weightHint, {
          size: weightDownloadSize(offer.remaining_download_bytes, t),
        })
      : undefined;
  const effortLabel = effort ? reasoningEffortLabel(effort, t) : undefined;
  const visibleSummary =
    label && engineBadge ? `${label} · ${engineBadge.label}` : label;
  const thinkingSuffix = effortLabel
    ? t(agentRuntimeMessages.thinkingTooltip, { effort: effortLabel })
    : undefined;
  const triggerTooltip =
    thinkingSuffix && (tooltip || visibleSummary)
      ? `${tooltip ?? visibleSummary} · ${thinkingSuffix}`
      : tooltip;
  const triggerAriaLabel =
    (thinkingSuffix || hint) && visibleSummary
      ? [visibleSummary, thinkingSuffix, hint].filter(Boolean).join(" · ")
      : undefined;

  function preloadDialog() {
    void loadEditAgentRuntimeDialog().catch(() => {});
    void queryClient.prefetchQuery({
      ...localComputersQueryOptions(client, tenantId),
      staleTime: 30_000,
    });
    const placement = registration.runtime.placement;
    const modelId = registration.runtime.model;
    const isLocalLibraryPi =
      placement?.type === "local" &&
      placement.runtime_type === "pi" &&
      Boolean(placement.computer_id) &&
      (modelId.startsWith("localmodels-lib-") ||
        modelId.startsWith("localmodels-library/") ||
        modelId === "pi-default" ||
        modelId === "localmodels/localmodels-agent");
    if (isLocalLibraryPi && placement.computer_id) {
      void queryClient.prefetchQuery({
        ...localModelsQueryOptions(client, tenantId, placement.computer_id),
        staleTime: 30_000,
      });
    }
  }

  const update = useMutation({
    mutationFn: (input: AgentRuntimeUpdateInput) =>
      teamHubData(
        client.api.PATCH("/v0/tenants/{tenantId}/agents/{agentId}", {
          params: { path: { tenantId, agentId: registration.actor.id } },
          body: {
            ...input,
            expected_configuration_revision:
              registration.configuration_revision,
          },
        }),
      ),
    onSuccess: (updated) => {
      queryClient.setQueryData(
        tenantAgentsQueryKey(tenantId),
        (current: { items: TeamHubTenantAgent[] } | undefined) =>
          current
            ? {
                ...current,
                items: current.items.map((item) =>
                  item.actor.id === updated.actor.id
                    ? { ...item, ...updated }
                    : item,
                ),
              }
            : current,
      );
      void Promise.all([
        queryClient.invalidateQueries({
          queryKey: tenantAgentsQueryKey(tenantId),
        }),
        queryClient.invalidateQueries({
          queryKey: tenantAgentAvailabilityQueryKey(tenantId),
        }),
        queryClient.invalidateQueries({
          queryKey: anotherMeQueryKey(tenantId),
        }),
        queryClient.invalidateQueries({
          queryKey: tenantLocalModelsQueryKey(tenantId),
        }),
      ]);
      if (roomId) {
        void teamHubDone(
          client.api.POST("/v0/rooms/{roomId}/presence", {
            params: { path: { roomId } },
          }),
        ).catch(() => {});
      }
      setOpen(false);
    },
  });
  return (
    <div className="agent-model-switch">
      <button
        aria-expanded={open}
        aria-haspopup="dialog"
        aria-label={triggerAriaLabel}
        className="agent-model-switch-trigger"
        onClick={() => {
          update.reset();
          setOpen(true);
        }}
        onFocus={preloadDialog}
        onPointerEnter={preloadDialog}
        title={triggerTooltip}
        type="button"
      >
        <span className="agent-model-switch-trigger-label">{label}</span>
        {isCustom ? (
          <span
            className="ml-1 shrink-0 text-[11px] font-normal text-muted-foreground"
            data-model-custom=""
          >
            · {t(customModelsMessages.customCue)}
          </span>
        ) : null}
        {/* A long model label shortens with an ellipsis while engine badge and chevron stay pinned. */}
        {engineBadge ? (
          <>
            {" "}
            <span
              className="agent-model-switch-trigger-engine"
              data-engine={engineBadge.engine}
              title={triggerTooltip ? undefined : engineBadge.title}
            >
              · {engineBadge.label}
            </span>
          </>
        ) : null}
        {hint ? (
          <span className="agent-model-switch-trigger-update">
            <span>{hint}</span>
            <span>{t(m.weightShortHint)}</span>
          </span>
        ) : null}
        <Icon
          aria-hidden="true"
          className="agent-model-switch-trigger-chevron"
          icon={ArrowDown01Icon}
          size={13}
        />
      </button>
      {open ? (
        <Suspense fallback={null}>
          <EditAgentRuntimeDialog
            client={client}
            registration={registration}
            tenantId={tenantId}
            busy={busy}
            modelUpdate={
              selected && computerId && selectedLibrary ? (
                <DirectWeightUpdate
                  client={client}
                  tenantId={tenantId}
                  computerId={computerId}
                  model={selected}
                  view={selectedLibrary}
                  key={JSON.stringify([
                    selected.id,
                    selected.engine,
                    offer?.target_revision,
                    offer?.remaining_download_bytes,
                    offer?.state,
                    selectedLibrary.observed_at,
                  ])}
                />
              ) : undefined
            }
            isPending={update.isPending}
            error={update.error?.message}
            onClose={() => {
              if (!update.isPending) setOpen(false);
            }}
            onSave={(input) => update.mutate(input)}
          />
        </Suspense>
      ) : null}
    </div>
  );
}

// Never infer a model or its engine from a title, quantization or default.
// A second binding for the same route or full ID makes consent ambiguous.
function selectedUpdate(
  view: LocalModelsView | undefined,
  computerId: string,
  selector: string,
) {
  if (
    !view?.available ||
    !view.viewer_is_owner ||
    view.computer.status !== "online" ||
    view.computer.computer_id !== computerId
  )
    return;
  const matches = view.models.filter(({ model }) =>
    sameLocalPiModel(model.pi_model, selector),
  );
  const model = matches[0]?.model;
  const offer = model?.weight_update;
  if (
    !model?.id ||
    !engineBadgeCopy(model.engine) ||
    !model.pi_model ||
    !offer ||
    matches.length !== 1 ||
    view.models.filter((item) => item.model.id === model.id).length !== 1 ||
    (model.state !== "idle" && model.state !== "loaded") ||
    !/^[0-9a-f]{64}$/u.test(offer.target_revision) ||
    !Number.isSafeInteger(offer.remaining_download_bytes) ||
    offer.remaining_download_bytes < 0 ||
    offer.state === "blocked" ||
    offer.state === "disk_insufficient"
  )
    return;
  return { ...model, pi_model: model.pi_model, weight_update: offer };
}

function DirectWeightUpdate({
  client,
  tenantId,
  computerId,
  model,
  view,
}: {
  client: TeamHubClient;
  tenantId: string;
  computerId: string;
  model: NonNullable<ReturnType<typeof selectedUpdate>>;
  view: LocalModelsView;
}) {
  const queryClient = useQueryClient();
  const t = useT();
  const key = localModelsQueryKey(tenantId, computerId);
  const offer = model.weight_update;
  const inventory = localComputersQueryOptions(client, tenantId);
  const mutationKey = localModelActionMutationKey(tenantId, computerId);
  const fetching = useIsFetching({ queryKey: key }) > 0;
  const sent = useRef(false);
  const request = useMutation({
    mutationKey,
    mutationFn: (input: LocalModelActionInput) =>
      actOnLocalComputerModel(client, tenantId, computerId, input),
    onSettled: () => queryClient.invalidateQueries({ queryKey: key }),
    onError: () => {
      sent.current = false;
    },
    retry: false,
  });
  const act: WeightAction = (action) => {
    // A cache replacement can precede the render that withdraws this button.
    const current = queryClient.getQueryState<LocalModelsView>(key);
    if (
      sent.current ||
      current?.data !== view ||
      current.isInvalidated ||
      current.status !== "success" ||
      current.fetchStatus !== "idle"
    )
      return;
    const device = queryClient.getQueryState(inventory.queryKey);
    const computer = device?.data?.items.find(
      (entry) => entry.computer_id === computerId,
    );
    if (
      !device ||
      device.isInvalidated ||
      device.status !== "success" ||
      computer?.status !== "online" ||
      computer.upgrade_required ||
      computer.runtimes
        .find((entry) => entry.type === "pi" && entry.status === "ready")
        ?.models.filter((entry) => sameLocalPiModel(entry.id, model.pi_model))
        .length !== 1 ||
      queryClient.isMutating({
        mutationKey,
        predicate: (item) =>
          (item.state.variables as LocalModelActionInput | undefined)
            ?.modelId === model.id,
      })
    )
      return;
    sent.current = true;
    request.mutate({
      modelId: model.id,
      action,
      targetRevision: offer.target_revision,
      ...(action === "pause_weights"
        ? {}
        : { approvedDownloadBytes: offer.remaining_download_bytes }),
    });
  };
  return (
    <div className="flex flex-wrap items-center gap-x-2.5 text-xs text-muted-foreground sm:pl-[calc(7rem+1.5rem+1px)]">
      <WeightUpdate
        update={offer}
        act={act}
        disabled={request.isPending || request.isSuccess || fetching}
      />
      {request.isError ? (
        <span role="alert">{t(m.weightRequestFailed)}</span>
      ) : null}
    </div>
  );
}
