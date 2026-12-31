import {
  Add01Icon,
  ArrowUpRight01Icon,
  Delete02Icon,
} from "@hugeicons/core-free-icons";
import { useMutation } from "@tanstack/react-query";
import { createContext, useState, type ReactNode } from "react";

import { Icon } from "@/components/ui/icon";
import { idempotencyHeader, teamHubData } from "@/features/teamhub/teamhub-api";
import { createTeamHubIdempotencyKey } from "@/features/teamhub/teamhub-client";
import type { TeamHubRoomPage } from "@/features/teamhub/teamhub-types";
import { useT } from "@/i18n/use-translation";

import { RoomDeleteDialog } from "../room-delete-dialog";
import { roomQueryKey, tenantRoomsQueryKey } from "../room-queries";
import { chatMessages as m } from "./chat.messages";
import type { RoomChatData } from "./use-room-chat-data";

export const ForkChatContext = createContext<
  ((id: string) => void) | undefined
>(undefined);

const action =
  "inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs text-muted-foreground hover:bg-muted hover:text-foreground disabled:opacity-50";

export function AgentChatTools({
  data,
  children,
}: {
  data: RoomChatData;
  children: ReactNode;
}) {
  const t = useT();
  const { client, room, roomId, tenantId, navigate, queryClient } = data;
  const agentId = room.agent_actor_id ?? room.direct_peer?.id;
  const [deleting, setDeleting] = useState(false);
  const create = useMutation({
    mutationFn: ({ key, anchor }: { key: string; anchor?: string }) =>
      teamHubData(
        client.api.POST("/v0/tenants/{tenantId}/agent-chats", {
          params: { path: { tenantId }, header: idempotencyHeader(key) },
          body: {
            agent_actor_id: agentId!,
            ...(anchor
              ? {
                  kind: "fork",
                  origin_room_id: roomId,
                  origin_message_id: anchor,
                }
              : { kind: "side" }),
          },
        }),
      ),
    onSuccess: async (chat) => {
      queryClient.setQueryData(roomQueryKey(tenantId, chat.id), chat);
      void queryClient.invalidateQueries({
        queryKey: tenantRoomsQueryKey(tenantId),
      });
      await navigate(`/t/${tenantId}/rooms/${chat.id}/chat`);
    },
  });
  const jump = useMutation({
    mutationFn: async () => {
      const { room_id: source, message_id: message } = room.origin!;
      await teamHubData(
        client.api.GET("/v0/rooms/{roomId}/messages/{messageId}", {
          params: { path: { roomId: source, messageId: message } },
        }),
      );
      await navigate(
        `/t/${tenantId}/rooms/${source}/chat?message=${encodeURIComponent(message)}`,
      );
    },
  });
  const inactive = room.direct_peer_active === false;
  if (!agentId || (inactive && !room.session_kind)) return children;
  function start(anchor?: string) {
    if (create.isPending) return;
    create.mutate({
      key:
        create.isError && create.variables?.anchor === anchor
          ? create.variables.key
          : createTeamHubIdempotencyKey(),
      anchor,
    });
  }
  return (
    <ForkChatContext value={inactive ? undefined : start}>
      <div className="shrink-0 px-3 pb-1 sm:px-7">
        <div className="flex flex-wrap items-center gap-1">
          {room.session_kind ? (
            <span className="rounded-md bg-muted px-2 py-1 text-xs font-medium">
              {t(room.session_kind === "fork" ? m.forkChat : m.sideChat)}
            </span>
          ) : null}
          {room.origin ? (
            <button
              type="button"
              className={action}
              disabled={jump.isPending}
              onClick={() => jump.mutate()}
            >
              <Icon icon={ArrowUpRight01Icon} size={14} />
              {t(jump.isError ? m.sourceUnavailable : m.jumpToSource)}
            </button>
          ) : null}
          {!inactive ? (
            <button
              type="button"
              className={action + " ml-auto"}
              disabled={create.isPending}
              onClick={() => start()}
            >
              <Icon icon={Add01Icon} size={14} />
              {t(m.sideChat)}
            </button>
          ) : null}
          {room.session_kind ? (
            <button
              type="button"
              className={action}
              data-voice-risk="never"
              aria-label={t(m.deleteChat)}
              title={t(m.deleteChat)}
              onClick={() => setDeleting(true)}
            >
              <Icon icon={Delete02Icon} size={15} />
            </button>
          ) : null}
        </div>
        {create.isError ? (
          <p role="alert" className="text-xs text-destructive">
            {t(m.chatUnavailable)}
          </p>
        ) : null}
        {room.origin ? (
          <details
            open
            className="mt-1 rounded-xl border border-border bg-muted/30 px-3 py-2 text-sm"
          >
            <summary className="cursor-pointer text-xs text-muted-foreground">
              {t(m.frozenHistory)}
            </summary>
            <div className="workspace-scrollbar mt-2 max-h-[25dvh] space-y-2 overflow-y-auto">
              {room.origin.messages.map((quote) => (
                <p
                  key={quote.id}
                  className="whitespace-pre-wrap [overflow-wrap:anywhere]"
                >
                  <strong className="mr-2 font-medium">{quote.author}</strong>
                  {quote.text}
                </p>
              ))}
            </div>
          </details>
        ) : null}
        {deleting ? (
          <RoomDeleteDialog
            closeAfterNavigation
            fallbackRoomId={
              queryClient
                .getQueryData<TeamHubRoomPage>(tenantRoomsQueryKey(tenantId))
                ?.items.find(
                  (item) =>
                    item.kind === "direct" && item.direct_peer?.id === agentId,
                )?.id
            }
            room={room}
            tenantId={tenantId}
            onClose={() => setDeleting(false)}
          />
        ) : null}
      </div>
      {children}
    </ForkChatContext>
  );
}
