import { ArrowDown01Icon, FolderAddIcon } from "@hugeicons/core-free-icons";
import type { components } from "@linger/wire-contracts/teamhub-public/types";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type DragEvent, type ReactNode, useRef, useState } from "react";

import { ActionMenu, type ActionMenuItem } from "@/components/ui/action-menu";
import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { TeamHubError } from "@/features/teamhub/teamhub-client";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type { TeamHubRoomListItem } from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";

import { navPlusButtonClass } from "./agent-create-menu";
import { roomListMessages as m } from "./room-list.messages";
import { pinnedFirst } from "./room-nav-actions";
import {
  chatLayoutQueryKey,
  teamHubIdentityQueryOptions,
  tenantRoomsQueryKey,
} from "./room-queries";

type Layout = components["schemas"]["ChatLayout"];
type Group = components["schemas"]["ChatGroup"];
type Placement = components["schemas"]["ChatPlacement"];
type GroupEdit = { kind: "new" } | { kind: "rename" | "remove"; group: Group };

const path = "/v0/tenants/{tenantId}/me/chat-layout";
const empty: Layout = { revision: 0, groups: [], placements: [] };

// New chats outside a manual snapshot have a stable creation order. Until
// the first edit, keep the usual most-recent-message order.
function orderedChats(rooms: TeamHubRoomListItem[], layout: Layout) {
  const ranks = new Map(
    layout.placements.map((p, index) => [p.room_id, index]),
  );
  const time = (r: TeamHubRoomListItem) =>
    Date.parse(
      (layout.revision === 0 && r.latest_message?.created_at) || r.created_at,
    );
  return [...rooms].sort(
    (a, b) =>
      (ranks.get(a.id) ?? ranks.size) - (ranks.get(b.id) ?? ranks.size) ||
      time(b) - time(a),
  );
}

function moved<T>(items: T[], from: number, to: number) {
  const next = [...items];
  next.splice(to, 0, ...next.splice(from, 1));
  return next;
}

export function useChatLayout(
  tenantId: string,
  rooms: TeamHubRoomListItem[],
  isSidebarChat: (room: TeamHubRoomListItem) => boolean,
) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const cache = useQueryClient();
  const { data: identity } = useQuery(teamHubIdentityQueryOptions(client));
  const actorId = identity?.actors.find((a) => a.tenant_id === tenantId)?.id;
  const queryKey = [...chatLayoutQueryKey(tenantId), actorId];
  const params = { path: { tenantId } };
  const query = useQuery({
    queryKey,
    enabled: !!actorId,
    retry: false,
    queryFn: async ({ signal }) => {
      const result = await teamHubData(
        client.api.GET(path, { params, signal }),
      );
      const current = cache.getQueryData<Layout>(queryKey);
      return current && current.revision > result.revision ? current : result;
    },
  });
  const layout = query.data ?? empty;
  const { groups, revision } = layout;
  const [edit, setDraft] = useState<(GroupEdit & { revision: number }) | null>(
    null,
  );
  function setEdit(action: GroupEdit | null) {
    setDraft(action && { ...action, revision });
  }
  const save = useMutation({
    mutationFn: ({ groups, placements, revision }: Layout) =>
      teamHubData(
        client.api.PUT(path, {
          params,
          body: { groups, placements, expected_revision: revision },
        }),
      ),
    onSuccess: (result) => {
      cache.setQueryData<Layout>(queryKey, (previous) =>
        previous && previous.revision > result.revision ? previous : result,
      );
      setEdit(null);
    },
    onError: (error) => {
      setEdit(null);
      void cache.invalidateQueries({ queryKey });
      if (error instanceof TeamHubError && error.status === 400) {
        void cache.invalidateQueries({
          queryKey: tenantRoomsQueryKey(tenantId),
        });
      }
    },
  });
  const ready = !!query.data && !save.isPending;
  const ordered = orderedChats(rooms, layout);
  const assigned = new Map(
    layout.placements.map((p) => [p.room_id, p.group_id]),
  );
  const buckets = new Map<string | undefined, TeamHubRoomListItem[]>();
  const placements: Placement[] = [];
  for (const room of ordered) {
    const group_id = assigned.get(room.id);
    // Only live Rooms can be saved. Preserve companion placements for
    // sessions outside this sidebar, such as Threads.
    if (isSidebarChat(room)) {
      const bucket = buckets.get(group_id) ?? [];
      bucket.push(room);
      buckets.set(group_id, bucket);
    } else if (!assigned.has(room.id)) continue;
    placements.push({ room_id: room.id, group_id });
  }
  function commit(next: Placement[], nextGroups = groups) {
    if (!ready) return;
    save.mutate({
      revision: edit?.revision ?? revision,
      groups: nextGroups,
      placements: next,
    });
  }
  function moveRoom(roomId: string, group_id?: string, target?: string) {
    const from = placements.findIndex((p) => p.room_id === roomId);
    const to = target
      ? placements.findIndex((p) => p.room_id === target)
      : placements.length;
    if (from < 0 || to < 0) return;
    const next = [...placements];
    next[from] = { room_id: roomId, group_id };
    commit(moved(next, from, to));
  }
  function groupEdit(action: GroupEdit, name: string) {
    if (action.kind === "new") {
      commit(placements, [
        ...groups,
        {
          group_id: crypto.getRandomValues(new Uint32Array(4)).join("-"),
          name,
        },
      ]);
      return;
    }
    const id = action.group.group_id;
    if (action.kind === "remove") {
      commit(
        placements.map((p) => (p.group_id === id ? { room_id: p.room_id } : p)),
        groups.filter((g) => g.group_id !== id),
      );
      return;
    }
    commit(
      placements,
      groups.map((g) => (g.group_id === id ? { ...g, name } : g)),
    );
  }
  return {
    ready,
    groups,
    ordered,
    buckets,
    moveRoom,
    moveGroup: (from: number, to: number) =>
      commit(placements, moved(groups, from, to)),
    setEdit,
    create: query.data ? (
      <button
        type="button"
        disabled={!ready}
        className={navPlusButtonClass}
        title={t(m.newGroup)}
        aria-label={t(m.newGroup)}
        onClick={() => setEdit({ kind: "new" })}
      >
        <Icon icon={FolderAddIcon} size={16} />
      </button>
    ) : null,
    dialog: edit ? (
      <GroupDialog
        edit={edit}
        busy={!ready}
        onClose={() => setEdit(null)}
        onSave={(name) => groupEdit(edit, name)}
      />
    ) : null,
    error: save.error ? (
      <p className="px-2 text-xs text-destructive" role="alert">
        {t(
          save.error instanceof TeamHubError && save.error.status === 409
            ? m.layoutConflict
            : m.layoutError,
        )}
      </p>
    ) : null,
  };
}

function GroupDialog({
  edit,
  busy,
  onClose,
  onSave,
}: {
  edit: GroupEdit;
  busy: boolean;
  onClose: () => void;
  onSave: (value: string) => void;
}) {
  const t = useT();
  const [name, setName] = useState(
    edit.kind === "rename" ? edit.group.name : "",
  );
  const remove = edit.kind === "remove";
  return (
    <ModalDialog
      size="sm"
      title={t(
        remove
          ? m.removeGroup
          : edit.kind === "new"
            ? m.newGroup
            : m.renameGroup,
      )}
      onClose={onClose}
      footer={
        <>
          <Button tone="secondary" onClick={onClose}>
            {t(commonMessages.cancel)}
          </Button>
          <Button
            tone={remove ? "danger" : "primary"}
            data-voice-risk={remove ? "never" : "confirm"}
            disabled={busy || (!remove && !name.trim())}
            onClick={() => onSave(name.trim())}
          >
            {t(remove ? m.removeGroup : commonMessages.save)}
          </Button>
        </>
      }
    >
      {remove ? (
        <p className="px-5 text-sm wrap-anywhere">
          {t(m.removeGroupHint, { name: edit.group.name })}
        </p>
      ) : (
        <form
          className="px-5"
          onSubmit={(e) => {
            e.preventDefault();
            if (name.trim() && !busy) onSave(name.trim());
          }}
        >
          <input
            aria-label={t(m.groupName)}
            placeholder={t(m.groupName)}
            className="w-full rounded-lg border border-input bg-card px-3 py-2 text-sm"
            maxLength={100}
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
        </form>
      )}
    </ModalDialog>
  );
}

export function ChatSections({
  action,
  layout,
  children,
  openRoomId,
  renamingRoomId,
}: {
  action: ReactNode;
  layout: ReturnType<typeof useChatLayout>;
  children: (room: TeamHubRoomListItem, items: ActionMenuItem[]) => ReactNode;
  openRoomId?: string;
  renamingRoomId?: string;
}) {
  const { groups, ready, buckets, moveGroup, moveRoom, setEdit } = layout;
  const t = useT();
  const sections = [...groups, { group_id: undefined, name: t(m.ungrouped) }];
  const [moving, setMoving] = useState<string>();
  const drag = useRef<{ roomId: string } | { groupId: string } | null>(null);
  function dragProps(index: number, room?: TeamHubRoomListItem) {
    const groupId = sections[index]!.group_id;
    const draggable =
      ready &&
      (room ? !room.pinned_at && room.id !== renamingRoomId : !!groupId);
    return {
      draggable,
      onDragStart: (event: DragEvent) => {
        if (
          !draggable ||
          (event.target instanceof Element &&
            event.target.closest("input, textarea"))
        ) {
          event.preventDefault();
          return;
        }
        drag.current = room ? { roomId: room.id } : { groupId: groupId! };
        event.dataTransfer.effectAllowed = "move";
        event.dataTransfer.setData("application/x-linger-chat", "move");
      },
      onDragEnd: () => {
        drag.current = null;
      },
      onDragOver: (e: DragEvent) => {
        if (drag.current) e.preventDefault();
      },
      onDrop: (e: DragEvent) => {
        const source = drag.current;
        if (!source) return;
        e.preventDefault();
        drag.current = null;
        if ("roomId" in source) {
          if (source.roomId !== room?.id)
            moveRoom(source.roomId, groupId, room?.id);
        } else if (groupId && source.groupId !== groupId) {
          const from = groups.findIndex((g) => g.group_id === source.groupId);
          if (from !== -1) moveGroup(from, index);
        }
      },
    };
  }
  function roomItems(
    room: TeamHubRoomListItem,
    rows: TeamHubRoomListItem[],
    at: number,
    groupId?: string,
  ): ActionMenuItem[] {
    if (!ready || room.id !== openRoomId) return [];
    const items: ActionMenuItem[] = [];
    if (groups.length)
      items.push({
        label: t(m.moveGroup),
        onSelect: () => setMoving(room.id),
      });
    if (!room.pinned_at) {
      for (const step of [-1, 1]) {
        const neighbor = rows[at + step];
        items.push({
          label: t(step < 0 ? m.up : m.down),
          disabled: !neighbor || !!neighbor.pinned_at,
          onSelect: () => moveRoom(room.id, groupId, neighbor?.id),
        });
      }
    }
    return items;
  }
  return (
    <NavSection
      title={t(m.messages)}
      action={
        <>
          {layout.create}
          {action}
        </>
      }
    >
      {layout.error}
      {moving ? (
        <ModalDialog
          title={t(m.moveGroup)}
          onClose={() => setMoving(undefined)}
          size="sm"
        >
          <div className="max-h-[55vh] overflow-y-auto px-4 pb-4">
            {sections.map((group) => (
              <button
                key={group.group_id ?? ""}
                type="button"
                className="block min-h-10 w-full rounded-lg px-2 py-2 text-left text-sm wrap-anywhere hover:bg-muted disabled:text-muted-foreground"
                disabled={
                  !ready ||
                  buckets
                    .get(group.group_id)
                    ?.some((room) => room.id === moving)
                }
                onClick={() => {
                  moveRoom(moving, group.group_id);
                  setMoving(undefined);
                }}
              >
                {group.name}
              </button>
            ))}
          </div>
        </ModalDialog>
      ) : null}
      {sections.map((group, index) => {
        // Pins affect display only. Saving another edit must preserve manual ranks.
        const rows = pinnedFirst(buckets.get(group.group_id) ?? []);
        return (
          <div className="space-y-1" key={group.group_id ?? ""}>
            {groups.length > 0 ? (
              <div
                {...dragProps(index)}
                className="flex min-h-8 items-center gap-1 rounded-lg pl-3 text-xs font-medium text-muted-foreground hover:bg-muted"
              >
                <h3 className="min-w-0 flex-1 truncate">{group.name}</h3>
                {group.group_id !== undefined ? (
                  <ActionMenu
                    label={t(m.groupActions, { name: group.name })}
                    items={[
                      {
                        label: t(m.renameGroup),
                        onSelect: () => setEdit({ kind: "rename", group }),
                      },
                      {
                        label: t(m.up),
                        disabled: index === 0,
                        onSelect: () => moveGroup(index, index - 1),
                      },
                      {
                        label: t(m.down),
                        disabled: index === groups.length - 1,
                        onSelect: () => moveGroup(index, index + 1),
                      },
                      {
                        label: t(m.removeGroup),
                        danger: true,
                        voiceRisk: "never",
                        onSelect: () => setEdit({ kind: "remove", group }),
                      },
                    ]}
                  />
                ) : null}
              </div>
            ) : null}
            {rows.map((room, at) => (
              <div key={room.id} {...dragProps(index, room)}>
                {children(room, roomItems(room, rows, at, group.group_id))}
              </div>
            ))}
          </div>
        );
      })}
    </NavSection>
  );
}

export function NavSection({
  action,
  children,
  title,
}: {
  action?: ReactNode;
  children: ReactNode;
  title: string;
}) {
  const [collapsed, setCollapsed] = useState(false);
  return (
    <section className="space-y-1">
      <div
        className={`flex h-7 items-center gap-1 rounded-lg pl-2 ${action ? "pr-0" : "pr-2"}`}
      >
        <h2 className="min-w-0 flex-1">
          <button
            aria-expanded={!collapsed}
            className="flex h-7 w-full min-w-0 items-center gap-1 text-left text-sm leading-[18px] text-muted-foreground transition-colors duration-150 hover:text-foreground"
            onClick={() => setCollapsed((value) => !value)}
            type="button"
          >
            <Icon
              className={`size-3.5 shrink-0 transition-transform ${collapsed ? "-rotate-90" : ""}`}
              icon={ArrowDown01Icon}
              size={14}
            />
            <span className="truncate">{title}</span>
          </button>
        </h2>
        {action ? (
          <div className="relative flex shrink-0 items-center">{action}</div>
        ) : null}
      </div>
      {collapsed ? null : <div className="space-y-1">{children}</div>}
    </section>
  );
}
