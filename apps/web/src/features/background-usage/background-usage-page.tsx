import type { components } from "@linger/wire-contracts/teamhub-public/types";
import { useQuery, useMutation } from "@tanstack/react-query";
import { useState } from "react";
import { useParams } from "react-router";

import { SegmentedTabs } from "@/components/ui/segmented-tabs";
import { Select, SelectItem } from "@/components/ui/select";
import { compareComputerVersion } from "@/features/local-computer/computer-version";
import { tenantAgentsQueryOptions } from "@/features/rooms/room-queries";
import { localComputersQueryOptions } from "@/features/local-computer/local-computer-queries";
import { requireRoomRouteParam } from "@/features/rooms/room-route-params";
import {
  SettingRow,
  SettingsPage,
  SettingsCard,
} from "@/features/settings/settings-ui";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { useT } from "@/i18n/use-translation";
import { backgroundMessages as m } from "./background-usage.messages";
import { UsageView } from "./usage-view";

type Task = components["schemas"]["BackgroundModel"];

function availableModels(computer: components["schemas"]["LocalComputer"]) {
  const choices = new Set<string>();
  const version = computer.daemon_version ?? "";
  if (computer.status !== "online" || computer.upgrade_required) return choices;
  // The gateway accepts source builds and strict release versions.
  if (
    version !== "dev" &&
    !/^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/.test(version)
  )
    return choices;
  for (const runtime of computer.runtimes) {
    if (runtime.type === "acp" || runtime.status !== "ready") continue;
    const minimum = runtime.type === "antigravity" ? "0.67.0" : "0.62.0";
    if (
      version !== "dev" &&
      (compareComputerVersion(version, minimum) ?? -1) < 0
    )
      continue;
    for (const { id } of runtime.models)
      if (id !== `${runtime.type}-default`) choices.add(id);
  }
  return choices;
}

export function BackgroundUsagePage() {
  const tenantId = requireRoomRouteParam(useParams().tenantId, "Tenant");
  const { client } = useTeamHubRuntime();
  const t = useT();
  const [tab, setTab] = useState("tasks");
  const policies = useQuery({
    queryKey: ["teamhub", tenantId, "background-models"],
    queryFn: ({ signal }) =>
      teamHubData(
        client.api.GET("/v0/tenants/{tenantId}/background-models", {
          params: { path: { tenantId } },
          signal,
        }),
      ),
    refetchInterval: 15000,
  });
  const computers = useQuery(localComputersQueryOptions(client, tenantId));
  const agents = useQuery(tenantAgentsQueryOptions(client, tenantId));
  const update = useMutation({
    mutationFn: ({
      task,
      patch,
    }: {
      task: Task;
      patch: Omit<
        components["schemas"]["UpdateBackgroundModel"],
        "expected_revision"
      >;
    }) =>
      teamHubData(
        client.api.PATCH(
          "/v0/tenants/{tenantId}/background-models/{taskKind}",
          {
            params: { path: { tenantId, taskKind: task.task_kind } },
            body: { expected_revision: task.revision, ...patch },
          },
        ),
      ),
    onSettled: () => policies.refetch(),
  });
  const bindings = policies.data?.bindings ?? [];
  const models = new Map(
    computers.data?.items.map((c) => [c.computer_id, availableModels(c)]),
  );
  const targets = bindings.map((binding) =>
    agents.data?.items.find((a) => a.actor.id === binding.agent_actor_id),
  );
  const choicesFor = (agent: (typeof targets)[number]) =>
    models.get(agent?.runtime.placement?.computer_id ?? "") ??
    new Set<string>();
  const ownerModels = choicesFor(
    targets.find((a) => a?.agent_type === "anotherme"),
  );
  // Agent memory has one policy across all placements. Only advertise their intersection.
  const sharedModels = new Set(choicesFor(targets[0]));
  for (const agent of targets) {
    const available = choicesFor(agent);
    for (const id of sharedModels)
      if (!available.has(id)) sharedModels.delete(id);
  }
  return (
    <SettingsPage
      title={t(m.title)}
      tabs={
        <SegmentedTabs
          items={[
            { id: "tasks", label: t(m.tasks) },
            { id: "usage", label: t(m.usage) },
          ]}
          value={tab}
          onChange={setTab}
          label={t(m.title)}
        />
      }
    >
      {tab === "usage" ? (
        <UsageView
          key={tenantId}
          tenantId={tenantId}
          bindings={bindings}
          tasks={policies.data?.items ?? []}
        />
      ) : (
        <div className="space-y-3">
          <p className="text-sm text-muted-foreground">{t(m.hint)}</p>
          {policies.isPending && <p>{t(m.loading)}</p>}
          {(policies.isError || update.isError) && (
            <p role="alert" className="text-sm text-destructive">
              {t(update.isError ? m.saveError : m.error)}
            </p>
          )}
          {policies.data && (
            <SettingsCard>
              {policies.data.items.map((task) => {
                const name = t(m[task.task_kind]);
                const inherited =
                  task.source === "agent_binding"
                    ? bindings
                        .map((b) => b.name + " · " + (b.model || t(m.runtime)))
                        .join(", ")
                    : task.effective_model || t(m.runtime);
                const busy = update.isPending;
                const choices =
                  task.task_kind === "agent_memory"
                    ? sharedModels
                    : ownerModels;
                const override =
                  task.source === "override" ? task.effective_model : "";
                return (
                  <SettingRow
                    key={task.task_kind}
                    label={
                      <>
                        {name}
                        {task.paused && (
                          <span className="ml-2 rounded-md bg-muted px-2 py-0.5 text-xs text-muted-foreground">
                            {t(m.paused)}
                          </span>
                        )}
                      </>
                    }
                    description={
                      <span className="break-words">
                        {t(m[task.source])}
                        {task.override_supported && inherited
                          ? " · " + inherited
                          : null}
                      </span>
                    }
                  >
                    <Select
                      className="w-44"
                      aria-label={t(m.modelFor, { task: name })}
                      disabled={
                        busy ||
                        !task.override_supported ||
                        (!override && !choices.size)
                      }
                      value={override}
                      onValueChange={(value) =>
                        update.mutate({
                          task,
                          patch: { override_model: value },
                        })
                      }
                    >
                      <SelectItem value="">
                        {t(task.override_supported ? m.inherit : m.native)}
                      </SelectItem>
                      {override && !choices.has(override) && (
                        <SelectItem value={override} disabled>
                          {override}
                        </SelectItem>
                      )}
                      {[...choices].map((model) => (
                        <SelectItem key={model} value={model}>
                          {model}
                        </SelectItem>
                      ))}
                    </Select>
                    <input
                      className="agent-connector-switch ml-2"
                      aria-label={t(m.enabled, { task: name })}
                      checked={!task.paused}
                      type="checkbox"
                      role="switch"
                      disabled={busy}
                      onChange={() =>
                        update.mutate({ task, patch: { paused: !task.paused } })
                      }
                    />
                  </SettingRow>
                );
              })}
            </SettingsCard>
          )}
        </div>
      )}
    </SettingsPage>
  );
}
