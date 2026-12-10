import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { teamHubData } from "@/features/teamhub/teamhub-api";
import {
  type TeamHubRuntime,
  TeamHubRuntimeProvider,
} from "@/features/teamhub/teamhub-runtime";
import type { TeamHubRoom } from "@/features/teamhub/teamhub-types";
import {
  createTestTeamHubRuntime,
  type TestTeamHubRuntime,
} from "@/test/teamhub-test-runtime";
import {
  teamHubErrorResponse,
  type TestRouteHandler,
} from "@/test/teamhub-test-server";

import { RoomHistoryClearDialog } from "./room-history-clear-dialog";
import {
  roomMessagesQueryKey,
  roomRunStatusesQueryKey,
  teamHubQueryRoot,
  tenantRoomActivityQueryKey,
} from "./room-queries";

describe("Room history clearing", () => {
  it("confirms the clear, sends an idempotency key, and resets history caches", async () => {
    const runtime = createTestTeamHubRuntime();
    const room = await getRoom(runtime, "room-dm-codex");
    const clear = vi.fn<TestRouteHandler>(() => ({
      room_id: room.id,
      cleared_through_room_seq: 9,
    }));
    runtime.server.on("POST", "/v0/rooms/{roomId}/history-clear", clear);
    const queryClient = new QueryClient();
    const cacheKeys = [
      roomMessagesQueryKey("tenant-northstar", room.id),
      roomRunStatusesQueryKey("tenant-northstar", room.id),
      tenantRoomActivityQueryKey("tenant-northstar"),
      [...teamHubQueryRoot, "tenant-northstar", "message-search"],
    ];
    for (const queryKey of cacheKeys) {
      queryClient.setQueryData(queryKey, { items: ["old history"] });
    }
    const onCleared = vi.fn();
    const onClose = vi.fn();

    renderDialog({ queryClient, onCleared, onClose, room, runtime });
    const dialog = screen.getByRole("dialog", {
      name: "Clear this chat's history?",
    });
    expect(dialog).toHaveTextContent(
      "The Agent, Room, and files will be kept.",
    );
    fireEvent.click(screen.getByRole("button", { name: "Clear chat history" }));

    await waitFor(() => expect(onCleared).toHaveBeenCalledWith(9));
    expect(onClose).toHaveBeenCalledOnce();
    expect(clear).toHaveBeenCalledOnce();
    expect(
      clear.mock.calls[0]![0].request.headers.get("Idempotency-Key"),
    ).toBeTruthy();
    for (const queryKey of cacheKeys) {
      expect(queryClient.getQueriesData({ queryKey })).toEqual([]);
    }
  });

  it("keeps the dialog open with the busy explanation on a 409", async () => {
    const runtime = createTestTeamHubRuntime();
    const room = await getRoom(runtime, "room-dm-codex");
    runtime.server.on("POST", "/v0/rooms/{roomId}/history-clear", () =>
      teamHubErrorResponse(409, "ROOM_HISTORY_CLEAR_BUSY"),
    );
    const onClose = vi.fn();

    renderDialog({
      queryClient: new QueryClient(),
      onClose,
      room,
      runtime,
    });
    fireEvent.click(screen.getByRole("button", { name: "Clear chat history" }));

    expect(
      await screen.findByText(
        "Wait for the current task to finish before clearing this chat.",
      ),
    ).toBeVisible();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("reuses the idempotency key when a failed attempt is retried", async () => {
    const runtime = createTestTeamHubRuntime();
    const room = await getRoom(runtime, "room-dm-codex");
    const clear = vi
      .fn<TestRouteHandler>()
      .mockImplementationOnce(() => teamHubErrorResponse(500, "INTERNAL"))
      .mockImplementationOnce(() => ({
        room_id: room.id,
        cleared_through_room_seq: 9,
      }));
    runtime.server.on("POST", "/v0/rooms/{roomId}/history-clear", clear);
    const onClose = vi.fn();

    renderDialog({
      queryClient: new QueryClient(),
      onClose,
      room,
      runtime,
    });
    const clearButton = screen.getByRole("button", {
      name: "Clear chat history",
    });
    fireEvent.click(clearButton);
    expect(
      await screen.findByText(
        "Could not clear this chat. Check the Room and try again.",
      ),
    ).toBeVisible();
    fireEvent.click(clearButton);

    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
    expect(clear).toHaveBeenCalledTimes(2);
    const firstKey =
      clear.mock.calls[0]![0].request.headers.get("Idempotency-Key");
    const secondKey =
      clear.mock.calls[1]![0].request.headers.get("Idempotency-Key");
    expect(firstKey).toBeTruthy();
    expect(secondKey).toBe(firstKey);
  });

  it("does not call the API when canceled", () => {
    const runtime = createTestTeamHubRuntime();
    const clear = vi.fn<TestRouteHandler>();
    runtime.server.on("POST", "/v0/rooms/{roomId}/history-clear", clear);
    const onClose = vi.fn();

    renderDialog({
      queryClient: new QueryClient(),
      onClose,
      room: {
        id: "room-dm-codex",
        kind: "direct",
        name: "Codex",
      } as TeamHubRoom,
      runtime,
    });
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    expect(clear).not.toHaveBeenCalled();
    expect(onClose).toHaveBeenCalledOnce();
  });
});

function renderDialog({
  queryClient,
  onCleared,
  onClose,
  room,
  runtime,
}: {
  queryClient: QueryClient;
  onCleared?: (clearedThroughRoomSeq: number) => void;
  onClose: () => void;
  room: TeamHubRoom;
  runtime: TeamHubRuntime;
}) {
  return render(
    <QueryClientProvider client={queryClient}>
      <TeamHubRuntimeProvider runtime={runtime}>
        <RoomHistoryClearDialog
          onCleared={onCleared}
          onClose={onClose}
          room={room}
          tenantId="tenant-northstar"
        />
      </TeamHubRuntimeProvider>
    </QueryClientProvider>,
  );
}

function getRoom(runtime: TestTeamHubRuntime, roomId: string) {
  return teamHubData(
    runtime.client.api.GET("/v0/rooms/{roomId}", {
      params: { path: { roomId } },
    }),
  );
}
