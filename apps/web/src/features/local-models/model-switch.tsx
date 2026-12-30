import type { components } from "@linger/wire-contracts/teamhub-public/types";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { Select, SelectItem } from "@/components/ui/select";
import {
  tenantAgentAvailabilityQueryKey,
  tenantAgentsQueryKey,
  tenantAgentsQueryOptions,
} from "@/features/rooms/room-queries";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { createTeamHubIdempotencyKey } from "@/features/teamhub/teamhub-client";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";

import { localModelsQueryKey } from "./local-models-queries";
import { modelSwitchMessages as m } from "./model-switch.messages";

type Schema = components["schemas"];
type Result = Schema["ModelSwitchResult"];
type Runtime = Schema["ModelSwitchRuntime"];
interface Props {
  computer: Schema["LocalComputer"];
  tenantId: string;
}

const path = "/v0/tenants/{tenantId}/agents/batch-model-switch";

function describeRuntime(runtime: Runtime) {
  return [runtime.runtime_type, runtime.runtime_model, runtime.reasoning_effort]
    .filter(Boolean)
    .join(" · ");
}

function SwitchResults({ result }: { result: Result }) {
  const t = useT();
  return (
    <div className="px-5 pb-1">
      <div className="divide-y divide-app-border rounded-xl border border-app-border">
        {result.items.map((item) => (
          <div
            className="px-4 py-3 text-sm [overflow-wrap:anywhere]"
            key={item.agent_id}
          >
            <div className="flex flex-wrap items-center justify-between gap-1">
              <span className="font-medium">{item.name ?? item.agent_id}</span>
              <span
                className={
                  item.status === "applied" || item.status === "ready"
                    ? "text-xs text-app-success"
                    : "text-xs text-app-muted"
                }
              >
                {t(m[item.reason])}
              </span>
            </div>
            <div className="mt-1 text-xs leading-5 text-app-muted">
              {item.before ? describeRuntime(item.before) : null}
              {item.before &&
              item.target &&
              (result.batch_id
                ? item.status === "applied"
                : item.status !== "unchanged") ? (
                <> → {describeRuntime(item.after ?? item.target)}</>
              ) : null}
            </div>
          </div>
        ))}
      </div>
      {result.unselected_followers?.length ? (
        <div className="mt-4 text-sm">
          <div className="font-medium">{t(m.followers)}</div>
          <ul className="mt-1 text-app-muted">
            {result.unselected_followers.map((f) => (
              <li key={f.agent_id} className="[overflow-wrap:anywhere]">
                {f.name}
              </li>
            ))}
          </ul>
        </div>
      ) : null}
    </div>
  );
}

export function ModelSwitch(props: Props) {
  const t = useT();
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button size="compact" tone="subtle" onClick={() => setOpen(true)}>
        {t(m.title)}
      </Button>
      {open ? <SwitchDialog {...props} onClose={() => setOpen(false)} /> : null}
    </>
  );
}

function SwitchDialog({
  computer,
  tenantId,
  onClose,
}: Props & { onClose: () => void }) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const cache = useQueryClient();
  const params = { path: { tenantId } };
  const query = useQuery(tenantAgentsQueryOptions(client, tenantId));
  const [filter, setFilter] = useState("");
  const [choice, setChoice] = useState("");
  const [effort, setEffort] = useState("");
  const [checked, setSelected] = useState<string[]>([]);
  const [result, setResult] = useState<Result>();
  const agents = (query.data?.items ?? []).filter(
    (a) => a.runtime.placement?.computer_id === computer.computer_id,
  );
  const visible = agents.filter((a) => !filter || a.runtime.model === filter);
  const checkedIDs = new Set(checked);
  const selected: string[] = [];
  for (const agent of visible) {
    if (checkedIDs.has(agent.actor.id)) selected.push(agent.actor.id);
  }
  const options = computer.runtimes.flatMap((r) => {
    if (r.status !== "ready") return [];
    return r.models.map((model) => ({
      model,
      type: r.type,
      key: r.type + "/" + model.id,
    }));
  });
  const option = options.find((o) => o.key === choice);
  const efforts = option?.model.allowed_reasoning_effort ?? [];
  const preview = useMutation({
    mutationFn: (target: Runtime) =>
      teamHubData(
        client.api.POST(`${path}/preview`, {
          params,
          body: { target, agent_ids: selected },
        }),
      ),
    onSuccess: setResult,
  });
  const apply = useMutation({
    mutationFn: (body: Schema["ModelSwitchApply"]) =>
      teamHubData(client.api.POST(`${path}/apply`, { params, body })),
    onSuccess: (next) => {
      const updates = new Map(next.items.map((item) => [item.agent_id, item]));
      setResult((previous) => ({
        ...next,
        items:
          previous?.items.map((item) => updates.get(item.agent_id) ?? item) ??
          next.items,
        unselected_followers: previous?.unselected_followers,
      }));
      for (const queryKey of [
        tenantAgentsQueryKey(tenantId),
        tenantAgentAvailabilityQueryKey(tenantId),
        localModelsQueryKey(tenantId, computer.computer_id),
      ]) {
        void cache.invalidateQueries({ queryKey });
      }
    },
  });
  const pending = apply.isPending || preview.isPending;
  const complete = !!result?.batch_id;
  const items =
    result?.items.flatMap((item) =>
      (item.status === "ready" || item.status === "busy") &&
      item.expected_configuration_revision !== undefined
        ? [
            {
              agent_id: item.agent_id,
              expected_configuration_revision:
                item.expected_configuration_revision,
            },
          ]
        : [],
    ) ?? [];
  const canApply = complete
    ? result?.items.some((item) => item.retryable)
    : items.length > 0;
  function submit() {
    if (!result) {
      if (option)
        preview.mutate({
          runtime_type: option.type,
          runtime_model: option.model.id,
          reasoning_effort: effort || undefined,
        });
      return;
    }
    // A lost response must replay the exact same batch. Only a deliberate
    // retry after a completed response gets a fresh key.
    if (apply.isError) {
      apply.mutate(apply.variables);
      return;
    }
    const batch_id = createTeamHubIdempotencyKey().replaceAll(":", "-");
    apply.mutate(
      result.batch_id
        ? { batch_id, retry_batch_id: result.batch_id }
        : { batch_id, target: result.target, items },
    );
  }
  return (
    <ModalDialog
      size="md"
      title={t(complete ? m.results : result ? m.preview : m.title)}
      description={t(m.notice)}
      onClose={() => {
        if (!pending) onClose();
      }}
      footer={
        <>
          <Button
            disabled={pending}
            onClick={() => {
              if (!result || complete) {
                onClose();
                return;
              }
              setResult(undefined);
              apply.reset();
              preview.reset();
            }}
          >
            {t(complete ? m.done : result ? m.back : commonMessages.cancel)}
          </Button>
          {!complete || canApply ? (
            <Button
              tone="primary"
              data-voice-risk="confirm"
              loading={pending}
              disabled={
                pending || (result ? !canApply : !option || !selected.length)
              }
              onClick={submit}
            >
              {t(complete ? m.retry : result ? m.apply : m.preview)}
            </Button>
          ) : null}
        </>
      }
    >
      {query.isError || preview.isError || apply.isError ? (
        <p role="alert" className="mb-3 px-5 text-sm text-destructive">
          {t(m.failed)}
        </p>
      ) : null}
      {result ? (
        <SwitchResults result={result} />
      ) : (
        <div className="flex flex-col gap-4 px-5 pb-1 text-sm">
          <div className="flex items-center justify-between gap-3">
            <Select
              aria-label={t(m.current)}
              className="flex-1"
              disabled={pending}
              value={filter}
              onValueChange={(value) => {
                setFilter(value);
                setSelected([]);
              }}
            >
              <SelectItem value="">{t(m.all)}</SelectItem>
              {[...new Set(agents.map((a) => a.runtime.model))].map((model) => (
                <SelectItem key={model} value={model}>
                  {model}
                </SelectItem>
              ))}
            </Select>
            <Button
              size="compact"
              tone="ghost"
              disabled={pending || !visible.length}
              onClick={() =>
                setSelected(
                  selected.length === visible.length
                    ? []
                    : visible.map((a) => a.actor.id),
                )
              }
            >
              {t(
                selected.length && selected.length === visible.length
                  ? m.clear
                  : m.selectAll,
              )}
            </Button>
          </div>
          <div className="max-h-64 divide-y divide-app-border overflow-y-auto rounded-xl border border-app-border">
            {visible.map((a) => (
              <label
                key={a.actor.id}
                aria-label={a.actor.display_name}
                className="flex cursor-pointer items-center gap-3 px-4 py-3 hover:bg-accent"
              >
                <input
                  className="size-4 shrink-0 accent-primary"
                  type="checkbox"
                  disabled={pending}
                  checked={checkedIDs.has(a.actor.id)}
                  onChange={(event) =>
                    setSelected(
                      event.target.checked
                        ? [...selected, a.actor.id]
                        : selected.filter((id) => id !== a.actor.id),
                    )
                  }
                />
                <span className="min-w-0 [overflow-wrap:anywhere]">
                  <span className="block font-medium">
                    {a.actor.display_name}
                  </span>
                  <span className="block text-xs text-app-muted">
                    {[
                      a.runtime.placement?.runtime_type,
                      a.runtime.model,
                      a.runtime.reasoning_effort,
                    ]
                      .filter(Boolean)
                      .join(" · ")}
                  </span>
                </span>
              </label>
            ))}
            {!visible.length ? (
              <p className="p-4 text-app-muted">
                {t(query.isPending ? m.loading : m.empty)}
              </p>
            ) : null}
          </div>
          <p className="text-xs text-app-muted">
            {t(m.selected, { count: selected.length })}
          </p>
          <div className="grid gap-3 sm:grid-cols-[minmax(0,1fr)_auto]">
            <div className="min-w-0 space-y-1.5">
              <div className="text-xs text-app-muted">{t(m.target)}</div>
              <Select
                aria-label={t(m.target)}
                className="w-full"
                disabled={pending}
                value={choice}
                placeholder={t(options.length ? m.choose : m.noModels)}
                onValueChange={(value) => {
                  setChoice(value);
                  setEffort("");
                }}
              >
                {options.map((o) => (
                  <SelectItem key={o.key} value={o.key}>
                    {o.model.label} · {o.type}
                  </SelectItem>
                ))}
              </Select>
            </div>
            {efforts.length ? (
              <div className="min-w-0 space-y-1.5">
                <div className="text-xs text-app-muted">{t(m.effort)}</div>
                <Select
                  aria-label={t(m.effort)}
                  value={effort}
                  disabled={pending}
                  onValueChange={setEffort}
                  className="w-full"
                >
                  <SelectItem value="">{t(m.defaultEffort)}</SelectItem>
                  {efforts.map((e) => (
                    <SelectItem key={e} value={e}>
                      {e}
                    </SelectItem>
                  ))}
                </Select>
              </div>
            ) : null}
          </div>
        </div>
      )}
    </ModalDialog>
  );
}
