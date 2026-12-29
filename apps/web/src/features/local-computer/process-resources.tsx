import type { components } from "@linger/wire-contracts/teamhub-public/types";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { Link } from "react-router";
import { Button } from "@/components/ui/button";
import { SegmentedTabs } from "@/components/ui/segmented-tabs";
import {
  SettingsCard,
  SettingsPage,
  SettingsSection,
} from "@/features/settings/settings-ui";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type {
  TeamHubLocalComputerPage,
  TeamHubTenantAgent,
} from "@/features/teamhub/teamhub-types";
import { useT } from "@/i18n/use-translation";
import { formatBytes } from "@/lib/format-bytes";
import { computersMessages as m } from "./computers.messages";

type Row = components["schemas"]["ComputerProcess"];
type Order = "cpu_percent" | "rss_bytes" | "tree";
interface TargetContext {
  tenantId: string;
  agents: TeamHubTenantAgent[];
}
interface ResourceProps extends TargetContext {
  computerId: string;
  computer: TeamHubLocalComputerPage["items"][number] | undefined;
  picker: ReactNode;
  onReturn: () => void;
}

export function ProcessResources({
  agents,
  computer,
  picker,
  onReturn,
  computerId,
  tenantId,
}: ResourceProps) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const online = computer?.status === "online";
  const sample = useQuery({
    queryKey: ["teamhub", tenantId, "processes", computerId],
    enabled: online,
    gcTime: 0,
    retry: false,
    refetchInterval: 3000,
    refetchIntervalInBackground: false,
    queryFn: ({ signal }) =>
      teamHubData(
        client.api.GET(
          "/v0/tenants/{tenantId}/local-computers/{computerId}/processes",
          {
            params: { path: { tenantId, computerId } },
            signal,
            cache: "no-store",
          },
        ),
      ),
  });
  const data =
    online && !sample.isError && sample.data?.computer_id === computerId
      ? sample.data
      : undefined;
  return (
    <SettingsPage
      title={t(m.resources)}
      actions={
        <Button
          tone="subtle"
          size="compact"
          onClick={() => void sample.refetch()}
          disabled={!online || sample.isFetching}
        >
          {t(m.refreshSample)}
        </Button>
      }
    >
      <SettingsCard divided={false} className="space-y-3 p-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <Link
            className="min-w-0 break-words text-sm font-medium hover:underline"
            to={{ search: "" }}
            onClick={onReturn}
          >
            ← {data?.display_name ?? computer?.display_name ?? t(m.pageTitle)}
          </Link>
          {picker}
        </div>
        <p className="break-all text-xs text-muted-foreground">
          {computerId} · {data?.platform ?? computer?.platform}
          {data ? ` · ${new Date(data.sampled_at).toLocaleString()}` : null}
        </p>
        <p className="text-xs text-muted-foreground">{t(m.counterGuide)}</p>
        {data?.stale ? <p role="status">{t(m.resourceStale)}</p> : null}
        {data?.partial ? (
          <p className="text-xs text-muted-foreground">
            {t(m.resourcePartial)}
          </p>
        ) : null}
      </SettingsCard>
      {data ? (
        <ProcessTable
          agents={agents}
          key={data.generation}
          rows={data.processes}
          tenantId={tenantId}
        />
      ) : (
        <p role="status">
          {t(
            online && sample.isPending
              ? m.readingCounters
              : m.processUnavailable,
          )}
        </p>
      )}
    </SettingsPage>
  );
}

function ProcessTable({
  rows,
  agents,
  tenantId,
}: TargetContext & { rows: Row[] }) {
  const t = useT();
  const [order, setOrder] = useState<Order>("cpu_percent");
  const [expanded, setExpanded] = useState<Set<string>>(new Set());
  const [limit, setLimit] = useState(100);
  const ordered =
    order === "tree"
      ? treeRows(rows, expanded)
      : [...rows]
          .sort((a, b) => (b[order] ?? -1) - (a[order] ?? -1) || a.pid - b.pid)
          .map((row) => ({ row, depth: 0, children: false }));
  return (
    <SettingsSection
      title={t(m.processCount, { count: rows.length })}
      actions={
        <SegmentedTabs<Order>
          label={t(m.processOrder)}
          value={order}
          onChange={setOrder}
          items={[
            { id: "cpu_percent", label: "CPU" },
            { id: "rss_bytes", label: "RSS" },
            { id: "tree", label: t(m.processTree) },
          ]}
        />
      }
    >
      <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
        {(["attributed", "shared", "external", "unknown"] as const).map(
          (category) => {
            const group = rows.filter((row) => row.category === category);
            const cpu = total(group, "cpu_percent");
            const rss = total(group, "rss_bytes");
            return (
              <SettingsCard
                divided={false}
                key={category}
                className="space-y-1 p-3"
              >
                <div className="text-xs text-muted-foreground">
                  {t(m[category])} · {group.length}
                </div>
                <div className="flex flex-wrap gap-x-2 text-sm font-medium tabular-nums">
                  <span>{cpu === null ? "—" : cpu.toFixed(1) + "%"}</span>
                  <span>{rss === null ? "—" : formatBytes(rss)}</span>
                </div>
              </SettingsCard>
            );
          },
        )}
      </div>
      <SettingsCard className="overflow-hidden">
        <div className="grid grid-cols-[minmax(0,1fr)_3.75rem_4.75rem] gap-1 bg-muted/40 px-4 py-2 text-right text-xs text-muted-foreground">
          <span className="text-left">{t(m.processOwner)}</span>
          <span>CPU</span>
          <span>RSS</span>
        </div>
        {ordered.slice(0, limit).map(({ row, depth, children }) => {
          const id = processKey(row);
          return (
            <div
              key={id}
              className="grid grid-cols-[minmax(0,1fr)_3.75rem_4.75rem] gap-1 px-4 py-3 text-right text-sm tabular-nums"
            >
              <div
                className="min-w-0 break-words text-left"
                style={{ paddingInlineStart: Math.min(depth, 4) * 10 }}
              >
                <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                  {children ? (
                    <button
                      type="button"
                      aria-expanded={expanded.has(id)}
                      aria-label={t(m.processDetails, { pid: row.pid })}
                      onClick={() =>
                        setExpanded((previous) => {
                          const next = new Set(previous);
                          if (!next.delete(id)) next.add(id);
                          return next;
                        })
                      }
                    >
                      {expanded.has(id) ? "▾" : "▸"}
                    </button>
                  ) : null}
                  <span className="font-medium">PID {row.pid}</span>
                  <span className="rounded-md bg-muted px-1.5 py-0.5 text-xs">
                    {t(m[row.category])}
                  </span>
                  {row.idle_resident ? (
                    <span className="text-xs text-muted-foreground">
                      {t(m.resident)}
                    </span>
                  ) : null}
                  {row.threads ? (
                    <span className="text-xs text-muted-foreground">
                      {t(m.threadCount, { count: row.threads })}
                    </span>
                  ) : null}
                  {row.reason ? (
                    <span className="text-xs text-muted-foreground">
                      {t(m[row.reason])}
                    </span>
                  ) : null}
                </div>
                {row.targets.map((target) => (
                  <ProcessLinks
                    key={JSON.stringify(target)}
                    agents={agents}
                    target={target}
                    tenantId={tenantId}
                  />
                ))}
              </div>
              <span>
                {row.cpu_percent === null
                  ? "—"
                  : `${row.cpu_percent.toFixed(1)}%`}
              </span>
              <span>
                {row.rss_bytes === null ? "—" : formatBytes(row.rss_bytes)}
              </span>
            </div>
          );
        })}
        {ordered.length > limit ? (
          <Button tone="subtle" onClick={() => setLimit(limit + 100)}>
            {t(m.loadMoreProcesses)}
          </Button>
        ) : null}
      </SettingsCard>
    </SettingsSection>
  );
}

function total(rows: Row[], metric: "cpu_percent" | "rss_bytes") {
  let value: number | null = null;
  for (const row of rows) {
    const counter = row[metric];
    if (counter !== null) value = (value ?? 0) + counter;
  }
  return value;
}

function processKey(row: Row) {
  return `${row.pid}:${row.birth ?? "unknown"}`;
}

function treeRows(rows: Row[], expanded: Set<string>) {
  const ids = new Set(rows.map((row) => row.pid));
  const children = new Map<number, Row[]>();
  for (const row of rows) {
    const parent =
      row.parent_pid && ids.has(row.parent_pid) ? row.parent_pid : 0;
    const group = children.get(parent) ?? [];
    group.push(row);
    children.set(parent, group);
  }
  const result: Array<{ row: Row; depth: number; children: boolean }> = [];
  const visit = (parent: number, depth: number) => {
    for (const row of children.get(parent) ?? []) {
      result.push({ row, depth, children: children.has(row.pid) });
      if (expanded.has(processKey(row))) visit(row.pid, depth + 1);
    }
  };
  visit(0, 0);
  return result;
}

function ProcessLinks({
  agents,
  tenantId,
  target,
}: TargetContext & { target: Row["targets"][number] }) {
  const t = useT();
  const agent = agents.find(
    (item) => item.agent_management_id === target.agent_id,
  );
  const base = `/t/${encodeURIComponent(tenantId)}`;
  const room = target.thread_parent_room_id ?? target.room_id;
  const session = room
    ? `${base}/rooms/${encodeURIComponent(room)}/chat`
    : null;
  const thread = target.root_message_id
    ? `?thread=${encodeURIComponent(target.root_message_id)}`
    : "";
  return (
    <div className="mt-1 flex flex-wrap gap-x-3 text-xs text-muted-foreground [&_a]:underline [&_a]:underline-offset-2 [&_a:hover]:text-foreground">
      {agent && session ? (
        <Link to={`${session}?profile=${encodeURIComponent(agent.actor.id)}`}>
          {agent.actor.display_name}
        </Link>
      ) : agent ? (
        <span>{agent.actor.display_name}</span>
      ) : null}
      {session ? (
        <Link to={session + thread}>{t(m.processSession)}</Link>
      ) : null}
      {target.task_id ? (
        <Link to={`${base}/dashboard/${encodeURIComponent(target.task_id)}`}>
          {t(m.processTask)}
        </Link>
      ) : null}
    </div>
  );
}
