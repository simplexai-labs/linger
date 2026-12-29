import { useMutation, useQueryClient } from "@tanstack/react-query";
import type { components } from "@linger/wire-contracts/teamhub-public/types";
import { Link } from "react-router";
import { Button } from "@/components/ui/button";
import { teamHubData, idempotencyHeader } from "@/features/teamhub/teamhub-api";
import { createTeamHubIdempotencyKey } from "@/features/teamhub/teamhub-client";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type {
  TeamHubRoomListItem,
  TeamHubWorkItem,
} from "@/features/teamhub/teamhub-types";
import { useT } from "@/i18n/use-translation";
import { formatWhen } from "@/features/rooms/task-sidebar/routine-cadence";
import { dashboardWorkItemPath } from "./work-item-routes";
import { workItemsMessages as m } from "./work-items.messages";

interface LinkProps {
  item: TeamHubWorkItem;
  items: readonly TeamHubWorkItem[];
  rooms: readonly TeamHubRoomListItem[];
}

export function WorkItemLinks({ item, items, rooms }: LinkProps) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queries = useQueryClient();
  const update = useMutation({
    mutationFn: (
      patch: Omit<
        components["schemas"]["WorkItemUpdateRequest"],
        "expected_version"
      >,
    ) =>
      teamHubData(
        client.api.PATCH("/v0/work-items/{workItemId}", {
          params: {
            path: { workItemId: item.id },
            header: idempotencyHeader(createTeamHubIdempotencyKey()),
          },
          body: { ...patch, expected_version: item.version },
        }),
      ),
    onSettled: () =>
      queries.invalidateQueries({
        queryKey: ["teamhub", item.tenant_id, "work-items"],
      }),
  });
  const linked = item.session_room_ids ?? [];
  const parent = items.find((other) => other.id === item.parent_work_item_id);
  const children = item.child_work_item_ids ?? [];
  const choices = rooms.filter(
    (room) =>
      room.participation !== "left" &&
      ![item.origin_room_id, item.work_room_id, ...linked].includes(room.id),
  );
  const to = (id: string) => dashboardWorkItemPath(item.tenant_id, id);
  return (
    <fieldset
      className="min-w-0 space-y-3 border-y border-app-border py-4 text-sm"
      disabled={update.isPending}
    >
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs text-muted-foreground">
          {t(m.lastProgress)}
          <br />
          {item.last_progress_at && formatWhen(item.last_progress_at)}
        </span>
        {item.state !== "resolved" ? (
          <Button onClick={() => update.mutate({ progress: "submitted" })}>
            {t(m.progress)}
          </Button>
        ) : null}
      </div>
      {item.stale_reminder_at ? (
        <p className="font-medium text-app-warning">{t(m.stale)}</p>
      ) : null}
      <label className="block text-xs text-muted-foreground">
        {t(m.parent)}
        <select
          className="ui-field-control mt-1 h-9 w-full px-2 text-sm"
          value={item.parent_work_item_id ?? ""}
          onChange={(event) =>
            update.mutate({ parent_work_item_id: event.target.value })
          }
        >
          <option value="">{t(m.noParent)}</option>
          {item.parent_work_item_id && !parent ? (
            <option value={item.parent_work_item_id}>{t(m.parent)}</option>
          ) : null}
          {items
            .filter((other) => other.id !== item.id && !other.archived_at)
            .map((other) => (
              <option key={other.id} value={other.id}>
                {other.title}
              </option>
            ))}
        </select>
      </label>
      {item.parent_work_item_id ? (
        <Link
          className="block text-app-link [overflow-wrap:anywhere]"
          to={to(item.parent_work_item_id)}
        >
          {parent?.title ?? t(m.parent)} ↗
        </Link>
      ) : null}
      {children.length ? (
        <div>
          <h3 className="text-xs text-muted-foreground">{t(m.children)}</h3>
          {children.map((id) => (
            <Link
              className="mt-1 block pl-3 text-app-link [overflow-wrap:anywhere]"
              key={id}
              to={to(id)}
            >
              ↳{" "}
              {items.find((other) => other.id === id)?.title ??
                t(m.detailTitle)}
            </Link>
          ))}
        </div>
      ) : null}
      <h3 className="text-xs text-muted-foreground">{t(m.sessions)}</h3>
      {rooms
        .filter((room) => linked.includes(room.id))
        .map((room) => (
          <div
            key={room.id}
            className="flex items-center justify-between gap-2"
          >
            <Link
              className="truncate text-app-link"
              to={`/t/${encodeURIComponent(item.tenant_id)}/rooms/${encodeURIComponent(room.id)}/chat`}
            >
              {room.name}
            </Link>
            <button
              type="button"
              className="text-xs text-muted-foreground hover:underline"
              onClick={() =>
                update.mutate({
                  session_room_ids: linked.filter((id) => id !== room.id),
                })
              }
            >
              {t(m.unlink)}
            </button>
          </div>
        ))}
      {choices.length ? (
        <select
          aria-label={t(m.linkSession)}
          className="ui-field-control h-9 w-full px-2 text-sm"
          value=""
          onChange={(event) =>
            update.mutate({ session_room_ids: [...linked, event.target.value] })
          }
        >
          <option disabled value="">
            {t(m.linkSession)}
          </option>
          {choices.map((room) => (
            <option key={room.id} value={room.id}>
              {room.name}
            </option>
          ))}
        </select>
      ) : null}
      {update.isError ? (
        <p role="alert" className="text-destructive">
          {t(m.updateFailed)}
        </p>
      ) : null}
    </fieldset>
  );
}
