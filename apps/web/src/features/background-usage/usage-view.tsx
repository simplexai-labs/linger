import type { components } from "@linger/wire-contracts/teamhub-public/types";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { Select, SelectItem } from "@/components/ui/select";
import { SettingsCard, SettingRow } from "@/features/settings/settings-ui";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { useT } from "@/i18n/use-translation";
import { backgroundMessages as m } from "./background-usage.messages";

type Dimension = "execution_class" | "agent_actor_id" | "task_kind" | "model";
const filters = {
  execution_class: m.all,
  task_kind: m.allTasks,
  agent_actor_id: m.allAgents,
  model: m.allModels,
};
function count(value: number | null) {
  return value?.toLocaleString() ?? "—";
}

export function UsageView({
  tenantId,
  bindings,
  tasks,
}: {
  tasks: components["schemas"]["BackgroundModel"][];
  tenantId: string;
  bindings: components["schemas"]["BackgroundAgentBinding"][];
}) {
  const { client } = useTeamHubRuntime();
  const t = useT();
  const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone;
  const [days, setDays] = useState("30");
  const [cursor, setCursor] = useState<string>();
  const [selected, setSelected] = useState<Partial<Record<Dimension, string>>>(
    {},
  );
  const [observed, setObserved] = useState<
    components["schemas"]["UsageDimensions"][]
  >([]);
  const known = {
    execution_class: ["foreground", "background", "unclassified"],
    agent_actor_id: bindings.map((b) => b.agent_actor_id),
    task_kind: tasks.map((t) => t.task_kind),
    model: bindings.map((b) => b.model),
  };
  const report = useQuery({
    queryKey: ["teamhub", tenantId, "usage", timezone, days, selected, cursor],
    queryFn: ({ signal }) =>
      teamHubData(
        client.api.GET("/v0/tenants/{tenantId}/usage", {
          signal,
          params: {
            path: { tenantId },
            query: {
              from: new Date(
                Date.now() - Number(days) * 86400000,
              ).toISOString(),
              timezone,
              execution_class: selected.execution_class || undefined,
              task_kind: selected.task_kind || undefined,
              model: selected.model || undefined,
              agent_id: selected.agent_actor_id || undefined,
              cursor,
            },
          },
        }),
      ),
    refetchInterval: 15000,
  });
  const labels = new Map<string, string>(
    bindings.map((b) => [b.agent_actor_id, b.name]),
  );
  function label(key: Dimension, value: string) {
    if (key === "agent_actor_id") return labels.get(value) ?? value;
    if (
      (key === "task_kind" || key === "execution_class") &&
      Object.hasOwn(m, value)
    )
      return t(
        m[
          value as
            | components["schemas"]["BackgroundTaskKind"]
            | components["schemas"]["UsageClass"]
        ],
      );
    return value;
  }
  const data = report.data;
  const summary = data?.summary;
  const dimensions = (row: components["schemas"]["UsageDimensions"]) =>
    [
      label("execution_class", row.execution_class),
      label("task_kind", row.task_kind),
      label("agent_actor_id", row.agent_actor_id),
      row.provider,
      row.model,
    ].join(" · ");
  return (
    <>
      <div className="space-y-4">
        <div className="flex flex-wrap items-center gap-2">
          <Select
            aria-label={t(m.time)}
            value={days}
            onValueChange={(value) => {
              setDays(value);
              setObserved([]);
              setCursor(undefined);
            }}
          >
            <SelectItem value="1">{t(m.today)}</SelectItem>
            <SelectItem value="7">{t(m.week)}</SelectItem>
            <SelectItem value="30">{t(m.month)}</SelectItem>
          </Select>
          {(Object.keys(filters) as Dimension[]).map((key) => (
            <Select
              key={key}
              className="max-w-44"
              aria-label={t(filters[key])}
              value={selected[key] ?? ""}
              onValueChange={(value) => {
                // Keep historical Agents and models from the full result while narrowing it.
                if (!Object.values(selected).some(Boolean))
                  setObserved(data?.buckets ?? []);
                setSelected({ ...selected, [key]: value });
                setCursor(undefined);
              }}
            >
              <SelectItem value="">{t(filters[key])}</SelectItem>
              {[
                ...new Set([
                  ...known[key],
                  ...observed.map((b) => b[key]),
                  selected[key] ?? "",
                  ...(data?.buckets.map((b) => b[key]) ?? []),
                ]),
              ]
                .filter(Boolean)
                .map((value) => (
                  <SelectItem key={value} value={value}>
                    {label(key, value)}
                  </SelectItem>
                ))}
            </Select>
          ))}
        </div>
        {report.isPending && <p>{t(m.loading)}</p>}
        {report.isError && <p role="alert">{t(m.error)}</p>}
        {summary && (
          <>
            <SettingsCard
              divided={false}
              className="grid grid-cols-2 gap-4 p-5 tabular-nums sm:grid-cols-4"
            >
              {(
                [
                  ["attempts", summary.attempts],
                  ["measured", summary.measured_tokens],
                  ["estimated", summary.estimated_tokens],
                  ["unknown", summary.unknown_count],
                ] as const
              ).map(([key, value]) => (
                <div key={key}>
                  <p className="text-xs text-muted-foreground">{t(m[key])}</p>
                  <p className="mt-1 text-2xl font-semibold">{count(value)}</p>
                </div>
              ))}
            </SettingsCard>
            <p className="text-xs text-muted-foreground">{t(m.legend)}</p>
          </>
        )}
      </div>
      {data &&
        (data.buckets.length === 0 ? (
          <p className="text-sm text-muted-foreground">{t(m.empty)}</p>
        ) : (
          <>
            <section className="space-y-3">
              <h2 className="text-sm font-semibold">
                {t(m.daily)} · {timezone}
              </h2>
              <SettingsCard>
                {data.buckets.map((row) => (
                  <SettingRow
                    key={JSON.stringify([
                      row.day,
                      row.execution_class,
                      row.task_kind,
                      row.agent_actor_id,
                      row.provider,
                      row.model,
                    ])}
                    label={row.day}
                    description={dimensions(row)}
                  >
                    <div className="flex gap-4 text-right text-xs tabular-nums">
                      {(
                        [
                          ["measured", row.measured_tokens],
                          ["estimated", row.estimated_tokens],
                          ["unknown", row.unknown_count],
                        ] as const
                      ).map(([key, value]) => (
                        <div key={key}>
                          <span className="text-muted-foreground">
                            {t(m[key])}
                          </span>
                          <p className="mt-1 font-medium">{count(value)}</p>
                        </div>
                      ))}
                    </div>
                  </SettingRow>
                ))}
              </SettingsCard>
            </section>
            <section className="space-y-3">
              <h2 className="text-sm font-semibold">{t(m.receipts)}</h2>
              <SettingsCard>
                {data.events.map((row) => (
                  <SettingRow
                    key={row.id}
                    label={
                      new Date(row.occurred_at).toLocaleString() +
                      " · " +
                      row.outcome
                    }
                    description={dimensions(row)}
                  >
                    <div className="text-sm tabular-nums">
                      {t(m[row.measurement])} {count(row.tokens)}
                    </div>
                  </SettingRow>
                ))}
              </SettingsCard>
              <div className="flex gap-2">
                {cursor && (
                  <Button tone="secondary" onClick={() => setCursor(undefined)}>
                    {t(m.latest)}
                  </Button>
                )}
                {data.next_cursor && (
                  <Button
                    tone="secondary"
                    onClick={() => setCursor(data.next_cursor)}
                  >
                    {t(m.more)}
                  </Button>
                )}
              </div>
            </section>
          </>
        ))}
    </>
  );
}
