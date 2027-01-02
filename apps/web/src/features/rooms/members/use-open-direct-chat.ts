import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router";

import { teamHubData } from "@/features/teamhub/teamhub-api";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type {
  TeamHubRoomListItem,
  TeamHubRoomPage,
} from "@/features/teamhub/teamhub-types";

import { tenantRoomsQueryKey } from "../room-queries";

interface DirectChatMutationInput {
  actorId: string;
  seq: number;
}

interface DirectChatErrorState {
  actorId: string;
  error: Error;
}

export function findDirectRoomByPeer(
  rooms: TeamHubRoomPage | undefined,
  actorId: string,
): TeamHubRoomListItem | undefined {
  return rooms?.items.find(
    (room) => room.kind === "direct" && room.direct_peer?.id === actorId,
  );
}

export function useOpenDirectChat(tenantId: string) {
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const pendingActorIdRef = useRef<string | null>(null);
  const requestSeqRef = useRef(0);
  const unmountedRef = useRef(false);
  const [pendingActorId, setPendingActorId] = useState<string | null>(null);
  const [errorState, setErrorState] = useState<DirectChatErrorState | null>(
    null,
  );

  useEffect(() => {
    unmountedRef.current = false;
    return () => {
      unmountedRef.current = true;
    };
  }, []);

  const mutation = useMutation({
    mutationFn: async ({ actorId }: DirectChatMutationInput) => {
      const { id } = await teamHubData(
        client.api.POST("/v0/tenants/{tenantId}/direct-rooms", {
          params: { path: { tenantId } },
          body: { peer_actor_id: actorId },
        }),
      );
      return id;
    },
    onSuccess: async (directRoomId, { seq }) => {
      await queryClient.invalidateQueries({
        queryKey: tenantRoomsQueryKey(tenantId),
      });
      if (!unmountedRef.current && seq === requestSeqRef.current) {
        await navigate(`/t/${tenantId}/rooms/${directRoomId}/chat`, {
          state: { focusComposer: true },
        });
      }
    },
    onError: (error, { actorId, seq }) => {
      if (!unmountedRef.current && seq === requestSeqRef.current) {
        setErrorState({
          actorId,
          error: error instanceof Error ? error : new Error(String(error)),
        });
      }
    },
    onSettled: (_data, _error, { seq }) => {
      if (seq === requestSeqRef.current) {
        pendingActorIdRef.current = null;
        if (!unmountedRef.current) {
          setPendingActorId(null);
        }
      }
    },
  });

  const { mutate } = mutation;

  const openDirectChat = useCallback(
    (actorId: string) => {
      if (pendingActorIdRef.current === actorId) return;
      const seq = ++requestSeqRef.current;
      const rooms = queryClient.getQueryData<TeamHubRoomPage>(
        tenantRoomsQueryKey(tenantId),
      );
      const existing = findDirectRoomByPeer(rooms, actorId);
      if (existing) {
        pendingActorIdRef.current = null;
        setPendingActorId(null);
        setErrorState(null);
        void navigate(`/t/${tenantId}/rooms/${existing.id}/chat`, {
          state: { focusComposer: true },
        });
        return;
      }
      pendingActorIdRef.current = actorId;
      setPendingActorId(actorId);
      setErrorState(null);
      mutate({ actorId, seq });
    },
    [mutate, navigate, queryClient, tenantId],
  );

  return {
    openDirectChat,
    pendingActorId,
    error: errorState?.error ?? null,
    errorActorId: errorState?.actorId ?? null,
  };
}
