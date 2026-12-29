import type { components } from "@linger/wire-contracts/teamhub-public/types";
import { useDecisionExpired } from "@/features/rooms/cards/use-decision-expired";
import { useQuery } from "@tanstack/react-query";
import { Link, useLocation, useParams } from "react-router";
import { requireRoomRouteParam } from "@/features/rooms/room-route-params";
import { navigationMessages as nav } from "@/features/rooms/room-navigation.messages";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { useT } from "@/i18n/use-translation";
import { AutomationList } from "./automation-list";
import { WorkNavigation } from "./work-navigation";
import { dashboardWorkItemPath } from "./work-item-routes";
import { workItemsMessages as m } from "./work-items.messages";

export function WorkOverviewPage() {
  const t = useT();
  const tenantId = requireRoomRouteParam(useParams().tenantId, "Tenant");
  const path = useLocation().pathname.split("/").filter(Boolean).at(-1);
  return (
    <main className="work-items-surface flex min-h-0 min-w-0 flex-1 flex-col bg-app-surface">
      <WorkNavigation tenantId={tenantId} />
      <div className="workspace-scrollbar flex-1 overflow-y-auto px-5 py-5 sm:px-8">
        <h1 className="mb-5 text-2xl font-semibold text-foreground">
          {t(
            path === "automations"
              ? nav.automation
              : path === "needs-you"
                ? nav.needsYou
                : nav.liveCenter,
          )}
        </h1>
        {path === "automations" ? (
          <AutomationList tenantId={tenantId} />
        ) : (
          <WorkSnapshot tenantId={tenantId} personal={path === "needs-you"} />
        )}
      </div>
    </main>
  );
}

const groups = [
  ["running", m.executionRunning, "bg-emerald-500"],
  ["queued", m.queued, "bg-sky-500"],
  ["waiting", m.waiting, "bg-amber-500"],
  ["failed", m.executionFailed, "bg-red-500"],
] as const;
function WorkSnapshot({
  tenantId,
  personal,
}: {
  tenantId: string;
  personal: boolean;
}) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const result = useQuery({
    queryKey: ["teamhub", tenantId, "work-items", "overview"],
    queryFn: ({ signal }) =>
      teamHubData(
        client.api.GET("/v0/tenants/{tenantId}/work-overview", {
          params: { path: { tenantId } },
          signal,
        }),
      ),
    gcTime: 0,
    refetchInterval: 3000,
    retry: false,
  });
  if (result.isError) return <p role="alert">{t(m.overviewFailed)}</p>;
  if (!result.data) return <p role="status">{t(m.overviewLoading)}</p>;
  const { needs_you: actions, live_center: live } = result.data;
  if (personal) {
    return (
      <ul className="max-w-3xl divide-y divide-app-border">
        {actions.map((item) => (
          <ActionRow
            key={item.decision_id ?? item.room_id}
            item={item}
            tenantId={tenantId}
          />
        ))}
        <li className="hidden text-sm text-muted-foreground only:block">
          {t(m.noActions)}
        </li>
      </ul>
    );
  }
  return (
    <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
      {groups.map(([category, label, color]) => {
        const items = live.filter((item) => item.category === category);
        return (
          <section key={category} className="work-item-column min-w-0 p-3">
            <h2 className="mb-3 flex items-center gap-2 text-sm font-medium">
              <span className={`size-2 rounded-full ${color}`} />
              {t(label)}
              <span className="text-muted-foreground">{items.length}</span>
            </h2>
            {items.length === 0 ? (
              <p className="py-3 text-xs text-muted-foreground">
                {t(m.noRuns)}
              </p>
            ) : null}
            {items.map((item) => (
              <Link
                className="work-item-card mb-2 block p-3 text-sm [overflow-wrap:anywhere] hover:bg-app-hover"
                key={item.run_id ?? item.task_id}
                to={workSource(tenantId, item)}
              >
                <span className="block font-medium">{item.title}</span>
                <span className="mt-1 block text-xs text-muted-foreground">
                  {item.room_name} · {item.status.replaceAll("_", " ")}
                </span>
              </Link>
            ))}
          </section>
        );
      })}
    </div>
  );
}

type PersonalAction = components["schemas"]["PersonalAction"];
type LiveWork = components["schemas"]["LiveWork"];

function workSource(tenantId: string, item: PersonalAction | LiveWork) {
  const room = `/t/${encodeURIComponent(tenantId)}/rooms/${encodeURIComponent(item.room_id)}/chat`;
  const params = new URLSearchParams();
  if (item.message_id) params.set("message", item.message_id);
  if ("run_id" in item && item.run_id && item.agent_actor_id && !item.task_id) {
    params.set("activityRun", item.run_id);
    params.set("agent", item.agent_actor_id);
  }
  if (params.size) return room + "?" + params;
  if ("kind" in item && item.kind === "browser_takeover") return room;
  return item.task_id ? dashboardWorkItemPath(tenantId, item.task_id) : room;
}

function ActionRow({
  tenantId,
  item,
}: {
  tenantId: string;
  item: PersonalAction;
}) {
  const t = useT();
  if (useDecisionExpired(item.expires_at)) return null;
  return (
    <li>
      <Link
        className="flex items-center justify-between gap-4 rounded-lg px-3 py-4 hover:bg-app-hover"
        to={workSource(tenantId, item)}
      >
        <span className="min-w-0 text-sm [overflow-wrap:anywhere]">
          <strong className="block">
            {t(
              item.kind === "browser_takeover"
                ? m.takeover
                : item.kind === "runtime_permission"
                  ? m.permission
                  : m.decision,
            )}
          </strong>
          <span className="text-muted-foreground">
            {item.room_name} · {item.kind.replaceAll("_", " ")}
          </span>
        </span>
        <span className="text-sm font-medium text-app-link">
          {t(m.review)} →
        </span>
      </Link>
    </li>
  );
}
