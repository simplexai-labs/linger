import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router";
import type { components } from "@linger/wire-contracts/teamhub-public/types";
import { Button } from "@/components/ui/button";
import { connectedAppDisplayName } from "@/features/rooms/cards/connected-app-names";
import {
  roomMembersQueryOptions,
  roomRoutinesQueryKey,
  tenantRoomsQueryOptions,
} from "@/features/rooms/room-queries";
import { routinesMessages as r } from "@/features/rooms/task-sidebar/routines.messages";
import type { Message } from "@/i18n/messages";
import { RoutineDialog } from "@/features/rooms/task-sidebar/routine-dialog";
import {
  cadenceLabel,
  formatWhen,
  isScheduled,
} from "@/features/rooms/task-sidebar/routine-cadence";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { collectTeamHubCursorPages } from "@/features/teamhub/teamhub-cursor-pages";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type {
  TeamHubScheduledRoutine,
  TeamHubRoutine,
} from "@/features/teamhub/teamhub-types";
import { useT } from "@/i18n/use-translation";
import { workItemsMessages as m } from "./work-items.messages";

type Tier = components["schemas"]["AutomationTier"];
const tiers = { P0: m.schedules, P1: m.events, P2: m.listeners };
const scheduleKinds: Record<string, Message<string>> = {
  once: r.once,
  daily: r.whenDaily,
  weekly: r.whenWeekly,
  every_n_minutes: r.whenMinutes,
  every_n_hours: r.whenHours,
};
const outcomes = {
  never: m.never,
  succeeded: m.succeeded,
  skipped: m.skipped,
  failed: m.executionFailed,
};
const health = {
  connected: m.connected,
  disconnected: m.disconnected,
  degraded: m.degraded,
};
interface Editor {
  roomId: string;
  routine?: TeamHubScheduledRoutine;
}

export function AutomationList({ tenantId }: { tenantId: string }) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const [tier, setTier] = useState<Tier>("P0");
  const [editor, setEditor] = useState<Editor>();
  const members = useQuery({
    ...roomMembersQueryOptions(client, tenantId, editor?.roomId ?? ""),
    enabled: Boolean(editor),
  });
  const rooms = useQuery(tenantRoomsQueryOptions(client, tenantId));
  const result = useQuery({
    queryKey: ["teamhub", tenantId, "work-items", "automations"],
    queryFn: () =>
      collectTeamHubCursorPages((query) =>
        teamHubData(
          client.api.GET("/v0/tenants/{tenantId}/automations", {
            params: { path: { tenantId }, query },
          }),
        ),
      ),
    refetchInterval: 30000,
  });
  async function refresh(roomId: string) {
    setEditor(undefined);
    await Promise.all([
      queryClient.invalidateQueries({
        queryKey: roomRoutinesQueryKey(tenantId, roomId),
      }),
      result.refetch(),
    ]);
  }
  const toggle = useMutation({
    mutationFn: (routine: TeamHubRoutine) =>
      teamHubData(
        client.api.PATCH("/v0/routines/{routineId}", {
          params: { path: { routineId: routine.id } },
          body: {
            enabled: !routine.enabled,
            expected_revision: routine.revision,
          },
        }),
      ),
    onSettled: (_data, _error, routine) => refresh(routine.room_id),
  });
  if (result.isError) return <p role="alert">{t(m.overviewFailed)}</p>;
  if (!result.data) return <p role="status">{t(m.overviewLoading)}</p>;
  const scheduleRooms = rooms.data?.items.filter(
    (room) =>
      room.participation !== "left" && room.kind !== "thread" && !room.channel,
  );
  const { items, capability_matrix: matrix } = result.data;
  const visible = items.filter((item) => item.tier === tier);
  return (
    <div className="max-w-5xl space-y-5">
      <div className="grid gap-2 sm:grid-cols-3">
        {matrix.map((level) => (
          <button
            key={level.tier}
            type="button"
            aria-pressed={tier === level.tier}
            onClick={() => setTier(level.tier)}
            className="flex min-w-0 items-center gap-2 rounded-xl border border-app-border px-3 py-3 text-left text-sm hover:bg-app-hover aria-pressed:border-app-ink aria-pressed:bg-muted"
          >
            <strong>{level.tier}</strong>
            {t(tiers[level.tier])}
            <span className="ml-auto tabular-nums text-muted-foreground">
              {items.filter((item) => item.tier === level.tier).length}
            </span>
          </button>
        ))}
      </div>
      <section className="space-y-2 text-sm">
        <h2 className="font-medium">{t(m.supported)}</h2>
        {matrix.map((level) => (
          <div
            key={level.tier}
            className="flex gap-3 text-xs leading-5 text-muted-foreground"
          >
            <strong>{level.tier}</strong>
            <span>
              {level.tier === "P0"
                ? level.trigger_types
                    .map((kind) =>
                      scheduleKinds[kind] ? t(scheduleKinds[kind]) : kind,
                    )
                    .join(" · ")
                : level.sources.map(connectedAppDisplayName).join(" · ")}
            </span>
          </div>
        ))}
        <p className="text-xs text-muted-foreground">{t(m.sharedSwitch)}</p>
      </section>
      {tier === "P0" && scheduleRooms?.length ? (
        <label className="flex flex-wrap items-center gap-3 text-sm font-medium">
          {t(m.addSchedule)}
          <select
            aria-label={t(m.selectRoom)}
            className="ui-field-control h-9 min-w-0 max-w-full px-2"
            value=""
            onChange={(event) => setEditor({ roomId: event.target.value })}
          >
            <option value="" disabled>
              {t(m.selectRoom)}
            </option>
            {scheduleRooms.map((room) => (
              <option key={room.id} value={room.id}>
                {room.name}
              </option>
            ))}
          </select>
        </label>
      ) : null}
      {toggle.isError ? <p role="alert">{t(m.updateFailed)}</p> : null}
      {visible.length === 0 ? (
        <p className="text-sm text-muted-foreground">{t(m.emptyAutomation)}</p>
      ) : null}
      <ul className="divide-y divide-app-border border-t border-app-border">
        {visible.map((item) => {
          const { routine } = item;
          const done =
            routine.cadence?.kind === "once" &&
            !routine.enabled &&
            routine.cadence.run_at &&
            Date.parse(routine.cadence.run_at) < Date.now();
          return (
            <li
              key={item.id}
              className="flex flex-wrap items-center justify-between gap-3 py-4"
            >
              <div className="min-w-0 flex-1 basis-64 space-y-1 [overflow-wrap:anywhere]">
                <h3 className="text-sm font-semibold">{routine.name}</h3>
                <p className="text-sm">
                  <Link
                    className="text-app-link hover:underline"
                    to={`/t/${encodeURIComponent(tenantId)}/rooms/${encodeURIComponent(routine.room_id)}/chat`}
                  >
                    {item.room_name}
                  </Link>{" "}
                  ·{" "}
                  {routine.cadence
                    ? cadenceLabel(routine.cadence, t)
                    : connectedAppDisplayName(item.source)}{" "}
                  ·{" "}
                  {t(
                    done ? m.completed : routine.enabled ? m.enabled : m.paused,
                  )}{" "}
                  {item.connection_health
                    ? " · " + t(health[item.connection_health])
                    : ""}
                </p>
                <p className="text-xs text-muted-foreground">
                  {t(m.result)} · {t(outcomes[item.last_outcome])}{" "}
                  {item.reason_code?.replaceAll("_", " ")}
                  {item.last_success_at
                    ? ` · ${t(m.success)} ${formatWhen(item.last_success_at)}`
                    : ""}
                  {item.next_run_at
                    ? ` · ${t(m.next)} ${formatWhen(item.next_run_at)}`
                    : ""}
                </p>
              </div>
              <div className="flex items-center gap-2">
                {isScheduled(routine) ? (
                  <Button
                    tone="ghost"
                    onClick={() =>
                      setEditor({ roomId: routine.room_id, routine })
                    }
                  >
                    {t(m.edit)}
                  </Button>
                ) : null}
                {!done ? (
                  <Button
                    disabled={toggle.isPending}
                    onClick={() => toggle.mutate(routine)}
                  >
                    {t(routine.enabled ? m.pause : m.resume)}
                  </Button>
                ) : null}
              </div>
            </li>
          );
        })}
      </ul>
      {editor ? (
        <RoutineDialog
          client={client}
          mentionOptions={
            members.data?.items
              .map((member) => member.actor)
              .filter((actor) => actor.kind === "agent") ?? []
          }
          roomId={editor.roomId}
          routine={editor.routine}
          onClose={() => setEditor(undefined)}
          onSaved={() => refresh(editor.roomId)}
        />
      ) : null}
    </div>
  );
}
