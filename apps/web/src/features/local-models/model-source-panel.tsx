import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { SegmentedTabs } from "@/components/ui/segmented-tabs";
import { Hint } from "@/features/local-computer/computer-hint";
import { localComputersQueryKey } from "@/features/local-computer/local-computer-queries";
import {
  tenantAgentAvailabilityQueryKey,
  tenantAgentsQueryKey,
} from "@/features/rooms/room-queries";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { commonMessages } from "@/i18n/common.messages";
import type { Translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";

import {
  modelSourceFailureCopy,
  modelSourceModeLabels,
  modelSourceRuntimeLabels,
} from "./local-models-copy";
import { localModelsMessages as m } from "./local-models.messages";
import {
  invalidateOfflineComputer,
  tenantLocalModelsQueryKey,
} from "./local-models-queries";
import { joinList } from "./local-models-rules";
import {
  type ByokEndpointSaveRequest,
  type ByokInput,
  type ModelSourceMode,
  type ModelSourceStatus,
  type ModelSourceSwitchRequest,
  type ModelSourceView,
  modelSourceQueryKey,
  removeByokEndpoint,
  saveByokEndpoint,
  switchModelSource,
} from "./model-source-queries";

// Subscription is not offered: switching to it moves every Agent on the
// Computer to one Runtime without checking that Runtime is signed in, and
// unloads local models.
const modes: readonly ModelsPageTab[] = ["local", "self_hosted", "byok"];

/** What the page says the Computer's Agents run on now. */
function activeSourceLabel(status: ModelSourceStatus, t: Translate) {
  const runtime = modelSourceRuntimeLabels[status.runtime];
  if (status.self_hosted?.active)
    return t(m.sourceHosted, {
      model: status.self_hosted.endpoint.model_id ?? runtime,
    });
  if (status.mode === "byok") {
    const active = status.byok_endpoints?.find((item) => item.active);
    const model = (active?.endpoint ?? status.byok).model_id;
    return t(m.sourceByok, { model: model ?? runtime });
  }
  if (status.mode === "subscription")
    return t(m.sourceSubscription, { runtime });
  return t(m.modeLocal);
}

export interface ModelSourceSwitcher {
  clearFeedback: () => void;
  failure: string | undefined;
  pending: ModelSourceSwitchRequest | undefined;
  /** The saved BYOK endpoint being saved or removed. */
  pendingEndpointId: string | undefined;
  removeEndpoint: (endpointId: string) => void;
  request: (body: ModelSourceSwitchRequest) => void;
  saveEndpoint: (endpointId: string, byok: ByokInput) => void;
  saveRevision: number;
}

interface SwitchChange {
  readonly body: ModelSourceSwitchRequest;
  readonly kind: "switch";
}
interface SaveEndpointChange {
  readonly body: ByokEndpointSaveRequest;
  readonly endpointId: string;
  readonly kind: "save_endpoint";
}
interface RemoveEndpointChange {
  readonly endpointId: string;
  readonly kind: "remove_endpoint";
}
/** A change that running work can hold up until the owner ends it. */
type InterruptingChange = SaveEndpointChange | SwitchChange;
type ModelSourceChange = InterruptingChange | RemoveEndpointChange;

function endingTasks(change: InterruptingChange): InterruptingChange {
  return change.kind === "switch"
    ? { ...change, body: { ...change.body, force_terminate: true } }
    : { ...change, body: { ...change.body, force_terminate: true } };
}

/**
 * Switching may take minutes while the Computer installs a Runtime or starts
 * its gateway. When Agents are working, the owner chooses whether to end
 * their tasks; nothing changes until they do. Work that starts during the
 * switch is asked about once the Computer has switched.
 */
export function useModelSourceSwitch({
  computerId,
  computerName,
  tenantId,
}: {
  computerId: string;
  computerName: string;
  tenantId: string;
}) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const [busy, setBusy] = useState<{
    agents: string[];
    change: InterruptingChange;
  } | null>(null);
  // The answer to the last switch, kept so its notice follows the language.
  const [switched, setSwitched] = useState<ModelSourceView | null>(null);
  const [saveRevision, setSaveRevision] = useState(0);
  const mutation = useMutation({
    mutationFn: (change: ModelSourceChange) => {
      switch (change.kind) {
        case "switch":
          return switchModelSource(client, tenantId, computerId, change.body);
        case "save_endpoint":
          return saveByokEndpoint(
            client,
            tenantId,
            computerId,
            change.endpointId,
            change.body,
          );
        case "remove_endpoint":
          return removeByokEndpoint(
            client,
            tenantId,
            computerId,
            change.endpointId,
          );
      }
    },
    onError: (error, change) => {
      if (
        error instanceof TeamHubError &&
        error.code === "LOCAL_COMPUTER_OFFLINE"
      ) {
        void invalidateOfflineComputer(queryClient, tenantId, computerId);
      } else {
        // A switch can fail after the Computer changed (work started meanwhile,
        // or no answer in time), so show what it serves now.
        void queryClient.invalidateQueries({
          queryKey: modelSourceQueryKey(tenantId, computerId),
        });
      }
      if (
        change.kind !== "remove_endpoint" &&
        error instanceof TeamHubError &&
        error.code === "AGENT_HAS_ACTIVE_RUNS"
      )
        setBusy({
          agents: (error.details ?? []).map((detail) => detail.reason),
          change,
        });
    },
    onMutate: () => setSwitched(null),
    onSuccess: (view) => {
      queryClient.setQueryData(modelSourceQueryKey(tenantId, computerId), view);
      setSwitched(view);
      setSaveRevision((current) => current + 1);
      void Promise.all([
        queryClient.invalidateQueries({
          queryKey: tenantLocalModelsQueryKey(tenantId),
        }),
        queryClient.invalidateQueries({
          queryKey: localComputersQueryKey(tenantId),
        }),
        queryClient.invalidateQueries({
          queryKey: tenantAgentsQueryKey(tenantId),
        }),
        queryClient.invalidateQueries({
          queryKey: tenantAgentAvailabilityQueryKey(tenantId),
        }),
      ]);
    },
  });
  const failureError =
    mutation.error instanceof TeamHubError ? mutation.error : undefined;
  const pending = mutation.isPending ? mutation.variables : undefined;
  const switcher: ModelSourceSwitcher = {
    clearFeedback: () => {
      setSwitched(null);
      if (mutation.isError) mutation.reset();
    },
    failure:
      mutation.isError && failureError?.code !== "AGENT_HAS_ACTIVE_RUNS"
        ? modelSourceFailureCopy(failureError, t)
        : undefined,
    pending: pending?.kind === "switch" ? pending.body : undefined,
    pendingEndpointId:
      pending && pending.kind !== "switch" ? pending.endpointId : undefined,
    removeEndpoint: (endpointId) =>
      mutation.mutate({ endpointId, kind: "remove_endpoint" }),
    request: (body) => mutation.mutate({ body, kind: "switch" }),
    saveEndpoint: (endpointId, byok) =>
      mutation.mutate({ body: { byok }, endpointId, kind: "save_endpoint" }),
    saveRevision,
  };
  const feedback = (
    <>
      {switched ? (
        <div className="mt-4">
          <FormFeedback tone="success">
            {changeNotice(mutation.variables, switched, t)}
          </FormFeedback>
        </div>
      ) : null}
      {busy ? (
        <TerminateTasksDialog
          agents={busy.agents}
          computerName={computerName}
          onClose={() => setBusy(null)}
          change={busy.change}
          onConfirm={() => {
            mutation.mutate(endingTasks(busy.change));
            setBusy(null);
          }}
          directPi={
            queryClient.getQueryData<ModelSourceView>(
              modelSourceQueryKey(tenantId, computerId),
            )?.status?.direct_pi
          }
        />
      ) : null}
    </>
  );
  return { feedback, switcher };
}

function isPiScopedSwitch(
  mode: ModelSourceMode,
  directPi: boolean | undefined,
) {
  return directPi === true && (mode === "byok" || mode === "local");
}

function changeNotice(
  change: ModelSourceChange | undefined,
  view: ModelSourceView,
  t: Translate,
) {
  if (
    change?.kind === "remove_endpoint" ||
    (change?.kind === "switch" && change.body.forget_self_hosted)
  )
    return t(m.hostedRemoved);
  if (!view.status) return t(m.switched);
  const updated = view.updated_agent_count ?? 0;
  const ended = view.terminated_run_count ?? 0;
  const savedOnly = change?.kind === "save_endpoint";
  if (!updated && !ended && !savedOnly && view.status.self_hosted?.active)
    return t(m.hostedSaved);
  const piScoped = isPiScopedSwitch(view.status.mode, view.status.direct_pi);
  const parts = [
    savedOnly
      ? t(m.hostedSaved)
      : t(piScoped ? m.agentsNowUse : m.agentsNowUseAll, {
          source: activeSourceLabel(view.status, t),
        }),
  ];
  if (updated) parts.push(t(m.agentsMoved, { count: updated }));
  if (ended) parts.push(t(m.tasksEnded, { count: ended }));
  return parts.reduce((first, second) => t(m.sentences, { first, second }));
}

function TerminateTasksDialog({
  agents,
  change,
  computerName,
  directPi,
  onClose,
  onConfirm,
}: {
  agents: string[];
  change: InterruptingChange;
  computerName: string;
  directPi: boolean | undefined;
  onClose: () => void;
  onConfirm: () => void;
}) {
  const t = useT();
  const saving = change.kind === "save_endpoint";
  const piScoped =
    change.kind === "switch" && isPiScopedSwitch(change.body.mode, directPi);
  const description = saving
    ? m.terminateDescriptionEndpoint
    : piScoped
      ? m.terminateDescription
      : m.terminateDescriptionAll;
  return (
    <ModalDialog
      footer={
        <>
          <Button onClick={onClose}>{t(commonMessages.cancel)}</Button>
          <Button onClick={onConfirm} tone="danger">
            {t(saving ? m.terminateConfirmSave : m.terminateConfirm)}
          </Button>
        </>
      }
      onClose={onClose}
      size="md"
      title={t(m.terminateTitle)}
    >
      <p className="px-5 py-4 text-sm text-muted-foreground">
        {agents.length
          ? t(description, {
              computer: computerName,
              count: agents.length,
              names: joinList(agents, t),
            })
          : t(
              piScoped
                ? m.terminateDescriptionSome
                : m.terminateDescriptionSomeAll,
              { computer: computerName },
            )}
      </p>
    </ModalDialog>
  );
}

/** Tab union for Settings → Models. */
export type ModelsPageTab = ModelSourceMode | "self_hosted";

/** The offered model sources as a segmented control. */
export function ModelSourceTabs({
  hosted,
  active,
  onChange,
  value,
}: {
  /** The source Agents on this Computer use now, marked on its tab. */
  active?: ModelsPageTab;
  hosted: boolean;
  onChange: (mode: ModelsPageTab) => void;
  value: ModelsPageTab;
}) {
  const t = useT();

  return (
    <SegmentedTabs
      items={modes
        .filter((mode) => mode !== "self_hosted" || hosted)
        .map((mode) => {
          return {
            id: mode,
            label: t(
              mode === "self_hosted"
                ? m.modeHosted
                : modelSourceModeLabels[mode],
            ),
            wrap:
              mode === "byok"
                ? (tab) => (
                    <Hint
                      align="start"
                      placement="top"
                      text={t(m.byokExplanation)}
                    >
                      {tab}
                    </Hint>
                  )
                : undefined,
          };
        })}
      label={t(m.modelSource)}
      marked={{ id: active, label: t(m.inUse) }}
      onChange={onChange}
      value={value}
    />
  );
}
