import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "react-router";

import { ActorAvatar } from "@/features/rooms/members/actor-avatar";
import { RoomAvatar } from "@/features/rooms/members/room-avatar";
import { eligibleRoomAgents } from "@/features/rooms/agent-admission";
import { roomListMessages as m } from "@/features/rooms/room-list.messages";
import {
  teamHubIdentityQueryOptions,
  tenantAgentsQueryOptions,
  tenantRoomsQueryKey,
} from "@/features/rooms/room-queries";
import { actorDisplayName } from "@/features/teamhub/starter-agent-text";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type {
  TeamHubActor,
  TeamHubActorRef,
  TeamHubRoomListItem,
  TeamHubTenantAgent,
} from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import type { Translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";

import { roomChatPath } from "./global-search-model";
import { searchMessages } from "./global-search.messages";
import { matchesSearchQuery, normalizeSearchQuery } from "./search-text";

type ChatPeer = TeamHubActorRef & Pick<TeamHubActor, "handle">;

function searchChats(
  text: string,
  tenantId: string,
  rooms: TeamHubRoomListItem[],
  agents: TeamHubTenantAgent[],
  sponsorActorId: string | undefined,
  t: Translate,
) {
  const query = normalizeSearchQuery(text);
  const directory = new Map<string, TeamHubActor>();
  for (const { actor } of agents) {
    if (actor.tenant_id === tenantId) directory.set(actor.id, actor);
  }
  const sessions = new Map<string, TeamHubRoomListItem>();
  for (const room of rooms) {
    if (room.tenant_id === tenantId) sessions.set(room.id, room);
  }
  const directPeers = new Set<string>();
  const matches = (actor: ChatPeer) =>
    matchesSearchQuery(query, [
      actor.display_name,
      actor.handle,
      actorDisplayName(actor, t),
    ]);
  const chats = [];
  for (const room of sessions.values()) {
    const parent = room.parent_room_id
      ? sessions.get(room.parent_room_id)
      : undefined;
    const peer = room.direct_peer ?? parent?.direct_peer;
    if (peer && room.kind === "direct") directPeers.add(peer.id);
    if (
      peer &&
      (peer.tenant_id !== tenantId ||
        room.direct_peer_active === false ||
        parent?.direct_peer_active === false)
    )
      continue;
    const agent: ChatPeer | undefined =
      peer && (directory.get(peer.id) ?? peer);
    if (
      room.kind === "thread" &&
      (!room.parent_room_id || !room.root_message_id)
    )
      continue;
    if (!matchesSearchQuery(query, [room.name]) && !(agent && matches(agent)))
      continue;
    const path =
      room.kind === "thread" && room.parent_room_id && room.root_message_id
        ? `${roomChatPath(tenantId, room.parent_room_id)}?thread=${encodeURIComponent(room.root_message_id)}`
        : roomChatPath(tenantId, room.id);
    chats.push({ room, agent, path });
  }
  return {
    chats,
    dormant: eligibleRoomAgents({
      agents,
      roomMemberIds: directPeers,
      sponsorActorId,
    }).filter((actor) => actor.tenant_id === tenantId && matches(actor)),
  };
}

export function ChatSearchResults({
  tenantId,
  rooms,
  text,
  onOpen,
}: {
  tenantId: string;
  rooms: TeamHubRoomListItem[];
  text: string;
  onOpen: () => void;
}) {
  const { client } = useTeamHubRuntime();
  const t = useT();
  const navigate = useNavigate();
  const cache = useQueryClient();
  const identity = useQuery(teamHubIdentityQueryOptions(client));
  const directory = useQuery(tenantAgentsQueryOptions(client, tenantId));
  const { chats, dormant } = searchChats(
    text,
    tenantId,
    rooms,
    directory.data?.items ?? [],
    identity.data?.actors.find((a) => a.tenant_id === tenantId)?.id,
    t,
  );
  const open = useMutation({
    mutationFn: (peer_actor_id: string) =>
      teamHubData(
        client.api.POST("/v0/tenants/{tenantId}/direct-rooms", {
          params: { path: { tenantId } },
          body: { peer_actor_id },
        }),
      ),
    onSuccess: (room) => {
      void cache.invalidateQueries({ queryKey: tenantRoomsQueryKey(tenantId) });
      onOpen();
      void navigate(roomChatPath(tenantId, room.id));
    },
  });
  const row =
    "flex min-h-14 w-full items-center gap-3 rounded-lg px-2 text-left text-sm hover:bg-muted focus-visible:ring-2";
  return (
    <div className="space-y-1">
      {chats.map(({ room, agent, path }) => {
        const name = agent ? actorDisplayName(agent, t) : "";
        const title =
          agent && room.name === agent.display_name ? name : room.name;
        return (
          <Link key={room.id} className={row} to={path} onClick={onOpen}>
            {agent ? (
              <ActorAvatar
                actorId={agent.id}
                kind="agent"
                name={name}
                size="nav"
              />
            ) : (
              <RoomAvatar members={room.member_preview ?? []} />
            )}
            <span className="min-w-0">
              <span className="block truncate">{title}</span>
              {agent ? (
                <span className="block truncate text-xs text-muted-foreground">
                  {title === name ? agent.handle : name}
                </span>
              ) : null}
            </span>
          </Link>
        );
      })}
      {dormant.map((agent) => (
        <button
          key={agent.id}
          className={row}
          disabled={open.isPending}
          onClick={() => open.mutate(agent.id)}
          type="button"
        >
          <ActorAvatar
            actorId={agent.id}
            kind="agent"
            name={actorDisplayName(agent, t)}
            size="nav"
          />
          <span className="min-w-0">
            <span className="block truncate">{actorDisplayName(agent, t)}</span>
            <span className="block truncate text-xs text-muted-foreground">
              {agent.handle}
            </span>
          </span>
        </button>
      ))}
      {open.isError || directory.isError ? (
        <p role="alert">
          {t(open.isError ? searchMessages.openFailed : searchMessages.failed)}
        </p>
      ) : chats.length + dormant.length === 0 ? (
        <p role="status" className="px-2 py-3 text-sm text-muted-foreground">
          {t(directory.isPending ? commonMessages.loading : m.noChats)}
        </p>
      ) : null}
    </div>
  );
}
