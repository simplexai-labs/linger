import { onlineManager, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { Suspense } from "react";
import { MemoryRouter, useLocation } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { createAppQueryClient } from "@/app/query-client";
import { starterAgentMessages } from "@/features/teamhub/starter-agent.messages";
import { resetLanguageForTest, setLanguage } from "@/i18n/language";
import zhCN from "@/i18n/locales/zh-CN.json";
import {
  acceptDirectRooms,
  acceptRoomMembers,
  createTestTeamHubRuntime,
} from "@/test/teamhub-test-runtime";
import { teamHubErrorResponse } from "@/test/teamhub-test-server";
import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";

import {
  roomMembersQueryOptions,
  teamHubIdentityQueryOptions,
  tenantActorsQueryOptions,
  tenantRoomsQueryKey,
  tenantRoomsQueryOptions,
} from "../room-queries";

import { RoomMembersSection } from "./room-members-section";

describe("RoomMembersSection", () => {
  afterEach(() => {
    onlineManager.setOnline(true);
    resetLanguageForTest();
  });

  it("issues Add member when the browser connectivity manager reports offline", async () => {
    const runtime = await runtimeWithOnlyCurrentMember();

    await renderPanel(runtime);
    await screen.findByRole("region", { name: "Room members" });
    window.dispatchEvent(new Event("offline"));

    fireEvent.click(screen.getByRole("button", { name: "Add member" }));
    const dialog = screen.getByRole("dialog", { name: "Add Room member" });
    fireEvent.click(within(dialog).getByRole("button", { name: /Maya Chen/ }));

    await waitFor(() =>
      expect(
        runtime.server.requestsTo(
          "PUT",
          "/v0/rooms/{roomId}/members/{actorId}",
        ),
      ).toHaveLength(1),
    );
  });

  it("keeps an Add member failure visible inside the open dialog", async () => {
    const runtime = await runtimeWithOnlyCurrentMember();
    runtime.server.on("PUT", "/v0/rooms/{roomId}/members/{actorId}", () =>
      teamHubErrorResponse(
        409,
        "MEMBER_REJECTED",
        "TeamHub rejected this membership.",
      ),
    );

    await renderPanel(runtime);

    await screen.findByRole("region", { name: "Room members" });
    fireEvent.click(screen.getByRole("button", { name: "Add member" }));
    const dialog = screen.getByRole("dialog", { name: "Add Room member" });
    fireEvent.click(within(dialog).getByRole("button", { name: /Maya Chen/ }));

    expect(
      await screen.findByText("TeamHub rejected this membership."),
    ).toBeVisible();
    expect(
      screen.getByRole("dialog", { name: "Add Room member" }),
    ).toBeVisible();
  });

  it("keeps Human additions available when the Agent directory fails", async () => {
    const runtime = await runtimeWithOnlyCurrentMember();
    const listTenantAgents = vi
      .fn()
      .mockReturnValueOnce(
        teamHubErrorResponse(
          503,
          "AGENT_DIRECTORY_UNAVAILABLE",
          "Directory unavailable.",
        ),
      )
      .mockReturnValue({ items: [], page: { has_more: false } });
    runtime.server.on("GET", "/v0/tenants/{tenantId}/agents", listTenantAgents);

    await renderPanel(runtime);
    await screen.findByRole("region", { name: "Room members" });
    fireEvent.click(screen.getByRole("button", { name: "Add member" }));
    const dialog = screen.getByRole("dialog", { name: "Add Room member" });

    expect(
      within(dialog).getByRole("button", { name: /Maya Chen/ }),
    ).toBeVisible();
    expect(
      await within(dialog).findByText("Your agents are unavailable"),
    ).toBeVisible();
    fireEvent.click(within(dialog).getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(listTenantAgents).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(
        within(dialog).queryByText("Your agents are unavailable"),
      ).not.toBeInTheDocument(),
    );
  });

  it("keeps Agents listed without a status when Agent availability fails", async () => {
    const runtime = await runtimeWithOnlyCurrentMember();
    runtime.server.on("GET", "/v0/tenants/{tenantId}/agent-availability", () =>
      teamHubErrorResponse(
        503,
        "AGENT_AVAILABILITY_UNAVAILABLE",
        "Availability unavailable.",
      ),
    );

    await renderPanel(runtime);
    await screen.findByRole("region", { name: "Room members" });
    fireEvent.click(screen.getByRole("button", { name: "Add member" }));
    const dialog = screen.getByRole("dialog", { name: "Add Room member" });

    expect(
      await within(dialog).findByRole("button", { name: /Lev8 GTM/ }),
    ).toBeVisible();
    expect(
      within(dialog).queryByText("Your agents are unavailable"),
    ).not.toBeInTheDocument();
  });

  it("lets a non-owner add eligible members without exposing removal", async () => {
    const runtime = await runtimeWithOnlyCurrentMember("member");

    await renderPanel(runtime);

    await screen.findByRole("region", { name: "Room members" });
    expect(screen.getByRole("button", { name: "Add member" })).toBeVisible();
    expect(
      screen.queryByRole("button", { name: /Remove/ }),
    ).not.toBeInTheDocument();
  });

  it("requires owner confirmation before removing a Room member", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomMembers(runtime);

    const deleteRoomMember = () =>
      runtime.server.requestsTo(
        "DELETE",
        "/v0/rooms/{roomId}/members/{actorId}",
      );

    await renderPanel(runtime);
    await screen.findByRole("region", { name: "Room members" });
    fireEvent.click(screen.getByRole("button", { name: "Remove Codex" }));

    const confirmation = screen.getByRole("dialog", {
      name: "Remove Codex?",
    });
    expect(
      within(confirmation).getByText("They will lose access to this Room."),
    ).toBeVisible();
    fireEvent.click(
      within(confirmation).getByRole("button", { name: "Cancel" }),
    );
    expect(deleteRoomMember()).toHaveLength(0);

    fireEvent.click(screen.getByRole("button", { name: "Remove Codex" }));
    fireEvent.click(
      within(screen.getByRole("dialog", { name: "Remove Codex?" })).getByRole(
        "button",
        { name: "Remove" },
      ),
    );

    await waitFor(() => expect(deleteRoomMember()).toHaveLength(1));
    await waitFor(() =>
      expect(
        screen.queryByRole("button", { name: "Open Codex profile" }),
      ).not.toBeInTheDocument(),
    );
  });

  it("keeps a failed removal visible and prevents duplicate pending commands", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomMembers(runtime);

    let failRemoval!: (response: Response) => void;
    const deleteRoomMember = vi.fn(
      () =>
        new Promise<Response>((resolve) => {
          failRemoval = resolve;
        }),
    );
    runtime.server.on(
      "DELETE",
      "/v0/rooms/{roomId}/members/{actorId}",
      deleteRoomMember,
    );

    await renderPanel(runtime);
    await screen.findByRole("region", { name: "Room members" });
    fireEvent.click(screen.getByRole("button", { name: "Remove Codex" }));
    const confirmation = screen.getByRole("dialog", {
      name: "Remove Codex?",
    });
    const remove = within(confirmation).getByRole("button", { name: "Remove" });
    fireEvent.click(remove);

    await waitFor(() => expect(deleteRoomMember).toHaveBeenCalledOnce());
    await waitFor(() => expect(remove).toBeDisabled());
    fireEvent.click(remove);
    expect(deleteRoomMember).toHaveBeenCalledOnce();
    failRemoval(teamHubErrorResponse(500, "REMOVAL_FAILED", "Removal failed."));
    expect(
      await within(confirmation).findByText("Removal failed."),
    ).toBeVisible();
    expect(remove).toBeEnabled();
  });

  it("hands the selected Actor to the shared Room Profile surface", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomMembers(runtime);

    const onOpenProfile = vi.fn();

    await renderPanel(runtime, { onOpenProfile });

    fireEvent.click(
      await screen.findByRole("button", { name: "Open Codex profile" }),
    );
    expect(onOpenProfile).toHaveBeenCalledWith("actor-codex");
  });

  it("offers Tenant Humans, Workspace Agents whatever their availability, and the current Human's private Agents", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomMembers(runtime);

    const { unmount } = await renderPanel(runtime);
    await screen.findByRole("region", { name: "Room members" });
    fireEvent.click(await screen.findByRole("button", { name: "Add member" }));
    const fullRoomDialog = screen.getByRole("dialog", {
      name: "Add Room member",
    });
    expect(
      await within(fullRoomDialog).findByRole("button", {
        name: /Offline Local Reviewer.*Agent.*Offline/,
      }),
    ).toBeVisible();
    expect(
      within(fullRoomDialog).queryByText(
        "Every Tenant Actor is already in this Room.",
      ),
    ).not.toBeInTheDocument();

    unmount();
    await renderPanel(runtime, { roomId: "room-dm-codex" });
    fireEvent.click(await screen.findByRole("button", { name: "Add member" }));
    const dialog = screen.getByRole("dialog", { name: "Add Room member" });
    expect(
      within(dialog).getByRole("button", { name: /Maya Chen/ }),
    ).toBeVisible();
    expect(
      within(dialog).getByRole("button", { name: /Jenny's Delegate.*Agent/ }),
    ).toBeVisible();
    expect(
      within(dialog).getByRole("button", { name: /Lev8 GTM.*Agent/ }),
    ).toBeVisible();
    expect(
      await within(dialog).findByRole("button", {
        name: /Offline Local Reviewer.*Agent.*Offline/,
      }),
    ).toBeVisible();
    expect(
      within(dialog).queryByText("@jenny_delegate"),
    ).not.toBeInTheDocument();
  });

  it("localizes starter Agent member rows in zh-CN", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomMembers(runtime);
    const members = runtime.seed.membersByRoom.get("room-all")!;
    const agentMember = members.find((item) => item.actor.kind === "agent")!;
    runtime.server.on("GET", "/v0/rooms/{roomId}/members", () => ({
      items: [
        members[0]!,
        {
          ...agentMember,
          actor: {
            ...agentMember.actor,
            display_name: starterAgentMessages.researchName.source,
          },
        },
      ],
      page: { has_more: false },
    }));

    await renderPanel(runtime);
    await screen.findByText(starterAgentMessages.researchName.source);
    await act(() => setLanguage("zh-CN"));
    expect(screen.getByText(zhCN.starterAgent.researchName)).toBeVisible();
    expect(
      screen.queryByText(starterAgentMessages.researchName.source),
    ).not.toBeInTheDocument();
    expect(
      screen.getByRole("button", {
        name: zhCN.roomSettings.openDirectChatWith.replace(
          "{name}",
          zhCN.starterAgent.researchName,
        ),
      }),
    ).toBeVisible();
  });

  it("shows Open direct chat only for visible active Agents, never Humans or hidden Agents", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomMembers(runtime);
    const members = runtime.seed.membersByRoom.get("room-all")!;
    const hiddenAgent = {
      ...members[0]!,
      actor: {
        created_at: "2026-10-01T00:00:00Z",
        display_name: "Archived Agent",
        id: "actor-archived-agent",
        kind: "agent" as const,
        tenant_id: "tenant-northstar",
      },
      role: "member" as const,
    };
    runtime.server.on("GET", "/v0/rooms/{roomId}/members", () => ({
      items: [...members, hiddenAgent],
      page: { has_more: false },
    }));

    await renderPanel(runtime);
    await screen.findByRole("region", { name: "Room members" });

    expect(
      await screen.findByRole("button", {
        name: "Open direct chat with Codex",
      }),
    ).toBeVisible();
    expect(
      screen.queryByRole("button", {
        name: "Open direct chat with Maya Chen",
      }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole("button", {
        name: "Open direct chat with Archived Agent",
      }),
    ).not.toBeInTheDocument();
  });

  it("navigates directly with focusComposer when a Direct Room is cached, without calling POST or opening profile", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomMembers(runtime);
    acceptDirectRooms(runtime);
    const onOpenProfile = vi.fn();

    await renderPanel(runtime, { onOpenProfile, preloadRooms: true });
    const openChat = await screen.findByRole("button", {
      name: "Open direct chat with Codex",
    });
    fireEvent.click(openChat);

    await waitFor(() =>
      expect(screen.getByTestId("router-location")).toHaveTextContent(
        '/t/tenant-northstar/rooms/room-dm-codex/chat|{"focusComposer":true}',
      ),
    );
    expect(
      runtime.server.requestsTo("POST", "/v0/tenants/{tenantId}/direct-rooms"),
    ).toHaveLength(0);
    expect(onOpenProfile).not.toHaveBeenCalled();
  });

  it("creates a Direct Room on demand, disables only the clicked row while pending, invalidates rooms, and navigates", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomMembers(runtime);
    runtime.seed.rooms = runtime.seed.rooms.filter(
      (room) => room.id !== "room-dm-codex",
    );
    runtime.seed.directRoomIdByPeerActor.delete("actor-codex");

    let finishCreate!: (response: unknown) => void;
    const createDirectRoom = vi.fn(
      () =>
        new Promise((resolve) => {
          finishCreate = resolve;
        }),
    );
    runtime.server.on(
      "POST",
      "/v0/tenants/{tenantId}/direct-rooms",
      createDirectRoom,
    );

    const { queryClient } = await renderPanel(runtime, { preloadRooms: true });
    const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries");

    const openCodex = await screen.findByRole("button", {
      name: "Open direct chat with Codex",
    });
    const openOtherAgent = screen.getByRole("button", {
      name: "Open direct chat with Lev8 GTM",
    });

    fireEvent.click(openCodex);
    await waitFor(() => expect(createDirectRoom).toHaveBeenCalledOnce());
    expect(createDirectRoom).toHaveBeenCalledWith(
      expect.objectContaining({
        body: { peer_actor_id: "actor-codex" },
      }),
    );
    await waitFor(() => expect(openCodex).toBeDisabled());
    expect(openOtherAgent).toBeEnabled();

    fireEvent.click(openCodex);
    expect(createDirectRoom).toHaveBeenCalledOnce();

    finishCreate({
      id: "room-dm-new",
      kind: "direct",
      name: "Codex",
      tenant_id: "tenant-northstar",
    });

    await waitFor(() =>
      expect(invalidateSpy).toHaveBeenCalledWith({
        queryKey: tenantRoomsQueryKey("tenant-northstar"),
      }),
    );
    await waitFor(() =>
      expect(screen.getByTestId("router-location")).toHaveTextContent(
        '/t/tenant-northstar/rooms/room-dm-new/chat|{"focusComposer":true}',
      ),
    );
  });

  it("stays in the current Room and shows an alert when opening direct chat fails", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomMembers(runtime);
    runtime.seed.rooms = runtime.seed.rooms.filter(
      (room) => room.id !== "room-dm-codex",
    );
    runtime.seed.directRoomIdByPeerActor.delete("actor-codex");
    runtime.server.on("POST", "/v0/tenants/{tenantId}/direct-rooms", () =>
      teamHubErrorResponse(
        503,
        "DIRECT_ROOM_FAILED",
        "Could not open direct chat.",
      ),
    );

    await renderPanel(runtime, { preloadRooms: true });
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Open direct chat with Codex",
      }),
    );

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Could not open direct chat.",
    );
    expect(screen.getByTestId("router-location")).toHaveTextContent(
      "/t/tenant-northstar/rooms/room-all/chat|null",
    );
  });

  it("prevents a late uncached response from hijacking navigation or clearing the active lock when switching to another uncached Agent", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomMembers(runtime);
    const lev8ActorId = runtime.seed.actors.find(
      (actor) => actor.display_name === "Lev8 GTM",
    )!.id;
    runtime.seed.rooms = runtime.seed.rooms.filter(
      (room) =>
        !(
          room.kind === "direct" &&
          (room.direct_peer?.id === "actor-codex" ||
            room.direct_peer?.id === lev8ActorId)
        ),
    );
    runtime.seed.directRoomIdByPeerActor.delete("actor-codex");
    runtime.seed.directRoomIdByPeerActor.delete(lev8ActorId);

    const resolvers = new Map<string, (response: unknown) => void>();
    const createDirectRoom = vi.fn(({ body }: { body?: unknown }) => {
      const peerId = (body as { peer_actor_id: string }).peer_actor_id;
      return new Promise((resolve) => {
        resolvers.set(peerId, resolve);
      });
    });
    runtime.server.on(
      "POST",
      "/v0/tenants/{tenantId}/direct-rooms",
      createDirectRoom,
    );

    const { queryClient } = await renderPanel(runtime, { preloadRooms: true });
    const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries");

    const openCodex = await screen.findByRole("button", {
      name: "Open direct chat with Codex",
    });
    const openLev8 = screen.getByRole("button", {
      name: "Open direct chat with Lev8 GTM",
    });

    fireEvent.click(openCodex);
    await waitFor(() => expect(resolvers.has("actor-codex")).toBe(true));
    await waitFor(() => expect(openCodex).toBeDisabled());

    fireEvent.click(openLev8);
    await waitFor(() => expect(resolvers.has(lev8ActorId)).toBe(true));
    await waitFor(() => expect(openLev8).toBeDisabled());
    expect(openCodex).toBeEnabled();

    // First request resolves late: invalidates cache, but neither hijacks
    // navigation nor releases Lev8's active pending lock.
    resolvers.get("actor-codex")!({
      id: "room-dm-codex-late",
      kind: "direct",
      name: "Codex",
      tenant_id: "tenant-northstar",
    });
    await waitFor(() =>
      expect(invalidateSpy).toHaveBeenCalledWith({
        queryKey: tenantRoomsQueryKey("tenant-northstar"),
      }),
    );
    expect(screen.getByTestId("router-location")).toHaveTextContent(
      "/t/tenant-northstar/rooms/room-all/chat|null",
    );
    expect(openLev8).toBeDisabled();
    fireEvent.click(openLev8);
    expect(createDirectRoom).toHaveBeenCalledTimes(2);

    // Latest request resolves and navigates to Lev8's Direct Room.
    resolvers.get(lev8ActorId)!({
      id: "room-dm-lev8-new",
      kind: "direct",
      name: "Lev8 GTM",
      tenant_id: "tenant-northstar",
    });
    await waitFor(() =>
      expect(screen.getByTestId("router-location")).toHaveTextContent(
        '/t/tenant-northstar/rooms/room-dm-lev8-new/chat|{"focusComposer":true}',
      ),
    );
    expect(createDirectRoom).toHaveBeenNthCalledWith(
      1,
      expect.objectContaining({ body: { peer_actor_id: "actor-codex" } }),
    );
    expect(createDirectRoom).toHaveBeenNthCalledWith(
      2,
      expect.objectContaining({ body: { peer_actor_id: lev8ActorId } }),
    );
  });

  it("prevents a late in-flight response from hijacking navigation after clicking a cached Agent", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomMembers(runtime);
    const lev8ActorId = runtime.seed.actors.find(
      (actor) => actor.display_name === "Lev8 GTM",
    )!.id;
    runtime.seed.rooms = runtime.seed.rooms.filter(
      (room) =>
        !(room.kind === "direct" && room.direct_peer?.id === lev8ActorId),
    );
    runtime.seed.directRoomIdByPeerActor.delete(lev8ActorId);

    let finishLev8!: (response: unknown) => void;
    const createDirectRoom = vi.fn(
      () =>
        new Promise((resolve) => {
          finishLev8 = resolve;
        }),
    );
    runtime.server.on(
      "POST",
      "/v0/tenants/{tenantId}/direct-rooms",
      createDirectRoom,
    );

    const { queryClient } = await renderPanel(runtime, { preloadRooms: true });
    const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries");

    const openLev8 = await screen.findByRole("button", {
      name: "Open direct chat with Lev8 GTM",
    });
    const openCodex = screen.getByRole("button", {
      name: "Open direct chat with Codex",
    });

    fireEvent.click(openLev8);
    await waitFor(() => expect(createDirectRoom).toHaveBeenCalledOnce());
    await waitFor(() => expect(openLev8).toBeDisabled());

    // Codex already has a cached Direct Room, so clicking it navigates at once.
    fireEvent.click(openCodex);
    await waitFor(() =>
      expect(screen.getByTestId("router-location")).toHaveTextContent(
        '/t/tenant-northstar/rooms/room-dm-codex/chat|{"focusComposer":true}',
      ),
    );

    // Late resolution of Lev8 must invalidate cache without overriding navigation.
    finishLev8({
      id: "room-dm-lev8-late",
      kind: "direct",
      name: "Lev8 GTM",
      tenant_id: "tenant-northstar",
    });
    await waitFor(() =>
      expect(invalidateSpy).toHaveBeenCalledWith({
        queryKey: tenantRoomsQueryKey("tenant-northstar"),
      }),
    );
    expect(screen.getByTestId("router-location")).toHaveTextContent(
      '/t/tenant-northstar/rooms/room-dm-codex/chat|{"focusComposer":true}',
    );
  });

  it("does not navigate when an in-flight direct-room request resolves after unmount", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomMembers(runtime);
    runtime.seed.rooms = runtime.seed.rooms.filter(
      (room) => room.id !== "room-dm-codex",
    );
    runtime.seed.directRoomIdByPeerActor.delete("actor-codex");

    let finishCreate!: (response: unknown) => void;
    const createDirectRoom = vi.fn(
      () =>
        new Promise((resolve) => {
          finishCreate = resolve;
        }),
    );
    runtime.server.on(
      "POST",
      "/v0/tenants/{tenantId}/direct-rooms",
      createDirectRoom,
    );

    const { queryClient, unmountSection } = await renderPanel(runtime, {
      preloadRooms: true,
    });
    const invalidateSpy = vi.spyOn(queryClient, "invalidateQueries");

    fireEvent.click(
      await screen.findByRole("button", {
        name: "Open direct chat with Codex",
      }),
    );
    await waitFor(() => expect(createDirectRoom).toHaveBeenCalledOnce());

    unmountSection();

    finishCreate({
      id: "room-dm-after-unmount",
      kind: "direct",
      name: "Codex",
      tenant_id: "tenant-northstar",
    });
    await waitFor(() =>
      expect(invalidateSpy).toHaveBeenCalledWith({
        queryKey: tenantRoomsQueryKey("tenant-northstar"),
      }),
    );
    expect(screen.getByTestId("router-location")).toHaveTextContent(
      "/t/tenant-northstar/rooms/room-all/chat|null",
    );
  });
});

function LocationObserver() {
  const location = useLocation();
  return (
    <output data-testid="router-location">
      {`${location.pathname}|${JSON.stringify(location.state)}`}
    </output>
  );
}

async function runtimeWithOnlyCurrentMember(
  role: "member" | "owner" = "owner",
) {
  const runtime = createTestTeamHubRuntime();
  acceptRoomMembers(runtime);

  const members = runtime.seed.membersByRoom.get("room-all")!;
  runtime.server.on("GET", "/v0/rooms/{roomId}/members", () => ({
    items: [{ ...members[0]!, role }],
    page: { has_more: false },
  }));
  return runtime;
}

// Loading the suspending queries first skips React's Suspense reveal
// throttle, which otherwise costs every test a fixed delay.
async function renderPanel(
  runtime: ReturnType<typeof createTestTeamHubRuntime>,
  callbacks: {
    onOpenProfile?: (actorId: string) => void;
    preloadRooms?: boolean;
    roomId?: string;
  } = {},
) {
  const queryClient = createAppQueryClient();
  const roomId = callbacks.roomId ?? "room-all";
  const queries: Promise<unknown>[] = [
    queryClient.ensureQueryData(teamHubIdentityQueryOptions(runtime.client)),
    queryClient.ensureQueryData(
      roomMembersQueryOptions(runtime.client, "tenant-northstar", roomId),
    ),
    queryClient.ensureQueryData(
      tenantActorsQueryOptions(runtime.client, "tenant-northstar"),
    ),
  ];
  if (callbacks.preloadRooms) {
    queries.push(
      queryClient.ensureQueryData(
        tenantRoomsQueryOptions(runtime.client, "tenant-northstar"),
      ),
    );
  }
  await Promise.all(queries);
  const renderTree = (mounted: boolean) => (
    <QueryClientProvider client={queryClient}>
      <TeamHubRuntimeProvider runtime={runtime}>
        <MemoryRouter
          initialEntries={[`/t/tenant-northstar/rooms/${roomId}/chat`]}
        >
          {mounted ? (
            <Suspense fallback={<p>Loading members</p>}>
              <RoomMembersSection
                onOpenProfile={callbacks.onOpenProfile}
                roomId={roomId}
                tenantId="tenant-northstar"
              />
            </Suspense>
          ) : null}
          <LocationObserver />
        </MemoryRouter>
      </TeamHubRuntimeProvider>
    </QueryClientProvider>
  );
  const view = render(renderTree(true));
  return {
    ...view,
    queryClient,
    unmountSection: () => view.rerender(renderTree(false)),
  };
}
