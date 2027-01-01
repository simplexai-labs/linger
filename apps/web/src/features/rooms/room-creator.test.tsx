import { onlineManager, QueryClientProvider } from "@tanstack/react-query";
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { createAppQueryClient } from "@/app/query-client";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { defineGlobalProperty } from "@/test/global-properties";
import {
  acceptRoomCreation,
  acceptRoomMembers,
  acceptTenantAgentUpdates,
  createTestTeamHubRuntime,
  type TestTeamHubRuntime,
} from "@/test/teamhub-test-runtime";
import {
  teamHubErrorResponse,
  TeamHubTestServer,
  type TestRouteHandler,
} from "@/test/teamhub-test-server";

import { RoomAddMembersDialog } from "./members/room-add-members-dialog";
import { RoomCreator } from "./room-creator";
import {
  tenantAgentAvailabilityQueryKey,
  tenantAgentsQueryKey,
} from "./room-queries";

describe("Room creation", () => {
  beforeEach(() => {
    defineGlobalProperty(HTMLElement.prototype, "showPopover", {
      configurable: true,
      value: function (this: HTMLElement) {
        this.style.display = "flex";
      },
    });
    defineGlobalProperty(HTMLElement.prototype, "hidePopover", {
      configurable: true,
      value: function (this: HTMLElement) {
        this.style.display = "none";
      },
    });
    vi.stubGlobal(
      "ResizeObserver",
      class {
        observe() {}
        disconnect() {}
      },
    );
  });
  afterEach(() => {
    onlineManager.setOnline(true);
    vi.unstubAllGlobals();
  });

  it("creates a New Room right away and opens it for adding members", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomCreation(runtime);
    const onClose = vi.fn();

    renderCreator(runtime, onClose);

    expect(
      await screen.findByText("New Room room-created-1 opened"),
    ).toBeVisible();
    expect(onClose).toHaveBeenCalledOnce();
    expect(await postedNames(runtime)).toEqual(["New Room"]);
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("moves to the next numbered name when the default name is taken", async () => {
    const runtime = createTestTeamHubRuntime();
    const rooms = new TeamHubTestServer();
    acceptRoomCreation({ ...runtime, server: rooms });
    runtime.server.on(
      "POST",
      "/v0/tenants/{tenantId}/rooms",
      ({ body, request }) =>
        (body as { name: string }).name === "New Room"
          ? teamHubErrorResponse(409, "ROOM_NAME_TAKEN")
          : rooms.fetch(request),
    );

    renderCreator(runtime);

    expect(
      await screen.findByText("New Room room-created-1 opened"),
    ).toBeVisible();
    expect(await postedNames(runtime)).toEqual(["New Room", "New Room 2"]);
  });

  it("retries the same name after an unconfirmed failure and treats it taken as created", async () => {
    const runtime = createTestTeamHubRuntime();
    const createRoom = vi
      .fn<TestRouteHandler>()
      .mockImplementationOnce(() => {
        throw new Error("Connection closed before confirmation.");
      })
      .mockImplementationOnce(() =>
        teamHubErrorResponse(409, "ROOM_NAME_TAKEN"),
      );
    runtime.server.on("POST", "/v0/tenants/{tenantId}/rooms", createRoom);
    const onClose = vi.fn();

    renderCreator(runtime, onClose);

    const dialog = await screen.findByRole("dialog", {
      name: "Couldn't create the Room",
    });
    expect(
      within(dialog).getByText(/did not confirm whether this Room was created/),
    ).toBeVisible();
    fireEvent.click(within(dialog).getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
    expect(await postedNames(runtime)).toEqual(["New Room", "New Room"]);
    expect(screen.queryByText(/ opened$/)).toBeNull();
  });

  it("treats a gateway error as unconfirmed, so a taken retry makes no second Room", async () => {
    const runtime = createTestTeamHubRuntime();
    const createRoom = vi
      .fn<TestRouteHandler>()
      .mockImplementationOnce(() => new Response(null, { status: 504 }))
      .mockImplementationOnce(() =>
        teamHubErrorResponse(409, "ROOM_NAME_TAKEN"),
      );
    runtime.server.on("POST", "/v0/tenants/{tenantId}/rooms", createRoom);
    const onClose = vi.fn();

    renderCreator(runtime, onClose);

    const dialog = await screen.findByRole("dialog", {
      name: "Couldn't create the Room",
    });
    expect(
      within(dialog).getByText(/did not confirm whether this Room was created/),
    ).toBeVisible();
    fireEvent.click(within(dialog).getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
    expect(await postedNames(runtime)).toEqual(["New Room", "New Room"]);
  });

  it("shows a definite TeamHub error and tries again on Retry", async () => {
    const runtime = createTestTeamHubRuntime();
    const rooms = new TeamHubTestServer();
    acceptRoomCreation({ ...runtime, server: rooms });
    const createRoom = vi
      .fn<TestRouteHandler>(({ request }) => rooms.fetch(request))
      .mockImplementationOnce(() =>
        teamHubErrorResponse(
          403,
          "FORBIDDEN",
          "You cannot create Rooms in this Tenant.",
        ),
      );
    runtime.server.on("POST", "/v0/tenants/{tenantId}/rooms", createRoom);
    const onClose = vi.fn();

    renderCreator(runtime, onClose);

    const dialog = await screen.findByRole("dialog", {
      name: "Couldn't create the Room",
    });
    expect(
      within(dialog).getByText("You cannot create Rooms in this Tenant."),
    ).toBeVisible();
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.click(within(dialog).getByRole("button", { name: "Retry" }));

    expect(
      await screen.findByText("New Room room-created-1 opened"),
    ).toBeVisible();
    expect(onClose).toHaveBeenCalledOnce();
    expect(await postedNames(runtime)).toEqual(["New Room", "New Room"]);
  });

  it("adds Humans and Agents in a separate dialog after the Room already exists", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomCreation(runtime);
    acceptRoomMembers(runtime);

    const room = await createRoom(runtime, "Team launch");
    const onClose = vi.fn();
    render(
      <QueryClientProvider client={createAppQueryClient()}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <MemoryRouter>
            <RoomAddMembersDialog
              onClose={onClose}
              roomId={room.id}
              tenantId="tenant-northstar"
            />
          </MemoryRouter>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Choose existing members" }),
    );
    const picker = screen.getByRole("dialog", { name: "Choose members" });
    fireEvent.change(screen.getByLabelText("Search members"), {
      target: { value: "Maya" },
    });
    fireEvent.click(
      await within(picker).findByRole("button", { name: /Maya Chen/ }),
    );
    fireEvent.change(screen.getByLabelText("Search members"), {
      target: { value: "Codex" },
    });
    fireEvent.click(
      await within(picker).findByRole("button", { name: /Codex/ }),
    );
    const setup = await screen.findByRole("region", { name: "Agent setup" });
    expect(within(setup).getByText("Codex")).toBeVisible();
    const configure = within(setup).getByRole("button", {
      name: "Configure Codex",
    });
    expect(configure).toBeVisible();
    fireEvent.click(configure);
    const runtimeDialog = await screen.findByRole("dialog", {
      name: "Runtime settings",
    });
    fireEvent(runtimeDialog, new Event("cancel", { cancelable: true }));
    expect(
      screen.getByRole("dialog", { name: "Add Room members" }),
    ).toBeVisible();
    expect(
      within(setup).getByRole("button", { name: "Configure Codex" }),
    ).toBeVisible();
    fireEvent.keyDown(screen.getByLabelText("Search members"), {
      key: "Escape",
    });
    expect(onClose).not.toHaveBeenCalled();
    expect(
      screen.getByRole("button", { name: "Choose existing members" }),
    ).toHaveFocus();
    fireEvent.click(screen.getByRole("button", { name: "Remove Maya Chen" }));
    fireEvent.click(
      screen.getByRole("button", { name: "Choose existing members" }),
    );
    fireEvent.click(
      await screen.findByRole("button", { name: /Maya Chen avatar/ }),
    );
    fireEvent.keyDown(screen.getByLabelText("Search members"), {
      key: "Escape",
    });
    fireEvent.click(screen.getByRole("button", { name: "Add members" }));
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
    const members = await listRoomMembers(runtime, room.id);
    expect(members.items.map((member) => member.actor.display_name)).toEqual(
      expect.arrayContaining(["Maya Chen", "Codex"]),
    );
  });

  it("keeps successful additions and retries only failed members", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomCreation(runtime);
    acceptRoomMembers(runtime);

    const room = await createRoom(runtime, "Retry members");
    const members = new TeamHubTestServer();
    acceptRoomMembers({ ...runtime, server: members });
    let attempts = 0;
    runtime.server.on(
      "PUT",
      "/v0/rooms/{roomId}/members/{actorId}",
      ({ request }) => {
        attempts += 1;
        return attempts === 2
          ? Promise.reject(new Error("Temporary failure"))
          : members.fetch(request);
      },
    );
    const putActorIds = () =>
      runtime.server
        .requestsTo("PUT", "/v0/rooms/{roomId}/members/{actorId}")
        .map((request) => new URL(request.url).pathname.split("/").at(-1));
    const onClose = vi.fn();
    render(
      <QueryClientProvider client={createAppQueryClient()}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <MemoryRouter>
            <RoomAddMembersDialog
              roomId={room.id}
              tenantId="tenant-northstar"
              onClose={onClose}
            />
          </MemoryRouter>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Choose existing members" }),
    );
    fireEvent.click(
      await screen.findByRole("button", { name: /Maya Chen avatar/ }),
    );
    fireEvent.click(
      await screen.findByRole("button", { name: /Codex avatar/ }),
    );
    fireEvent.keyDown(screen.getByLabelText("Search members"), {
      key: "Escape",
    });
    fireEvent.click(screen.getByRole("button", { name: "Add members" }));
    await screen.findByRole("alert");
    expect(onClose).not.toHaveBeenCalled();
    expect(
      screen.queryByRole("button", { name: "Remove Maya Chen" }),
    ).toBeNull();
    expect(screen.getByRole("button", { name: "Remove Codex" })).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Add members" }));
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
    expect(putActorIds()).toHaveLength(3);
    expect(putActorIds()[2]).toBe(putActorIds()[1]);
    expect(
      (await listRoomMembers(runtime, room.id)).items.map(
        (item) => item.actor.display_name,
      ),
    ).toEqual(expect.arrayContaining(["Maya Chen", "Codex"]));
  });

  it("closes the second step directly without a skip confirmation", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomCreation(runtime);
    acceptRoomMembers(runtime);

    const room = await createRoom(runtime, "Skip confirmation");
    const onClose = vi.fn();
    render(
      <QueryClientProvider client={createAppQueryClient()}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <MemoryRouter>
            <RoomAddMembersDialog
              onClose={onClose}
              roomId={room.id}
              tenantId="tenant-northstar"
            />
          </MemoryRouter>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Choose existing members" }),
    );
    fireEvent.click(
      await screen.findByRole("button", { name: /Maya Chen avatar/ }),
    );
    fireEvent.keyDown(screen.getByLabelText("Search members"), {
      key: "Escape",
    });
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(onClose).toHaveBeenCalledOnce();
    expect((await getRoom(runtime, room.id)).name).toBe("Skip confirmation");
  });

  it("allows skipping members without removing the created Room", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomCreation(runtime);
    acceptRoomMembers(runtime);

    const room = await createRoom(runtime, "Skip members");
    const onClose = vi.fn();
    render(
      <QueryClientProvider client={createAppQueryClient()}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <MemoryRouter>
            <RoomAddMembersDialog
              onClose={onClose}
              roomId={room.id}
              tenantId="tenant-northstar"
            />
          </MemoryRouter>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    // Closing with nothing queued confirms first, so the Room owner sees where
    // members can be added later.
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.click(
      await screen.findByRole("button", { name: "Skip for now" }),
    );
    expect(onClose).toHaveBeenCalledOnce();
    expect(
      runtime.server.requestsTo("PUT", "/v0/rooms/{roomId}/members/{actorId}"),
    ).toHaveLength(0);
    expect((await getRoom(runtime, room.id)).name).toBe("Skip members");
  });

  it("attempts Room creation when the browser connectivity hint is offline", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomCreation(runtime);
    onlineManager.setOnline(false);

    renderCreator(runtime);

    expect(
      await screen.findByText("New Room room-created-1 opened"),
    ).toBeVisible();
    expect(await postedNames(runtime)).toEqual(["New Room"]);
  });

  it("rejects a created Room outside the active Tenant before navigation", async () => {
    const runtime = createTestTeamHubRuntime();
    const existingRoom = await getRoom(runtime, "room-all");
    runtime.server.on("POST", "/v0/tenants/{tenantId}/rooms", () => ({
      ...existingRoom,
      id: "room-foreign",
      tenant_id: "tenant-foreign",
    }));
    const onClose = vi.fn();

    renderCreator(runtime, onClose);

    await expect(
      screen.findByText("The requested TeamHub resource is unavailable."),
    ).resolves.toBeVisible();
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.queryByText(/ opened$/)).toBeNull();
  });
  it("saves a Runtime edit through the Agent setup Configure dialog", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomCreation(runtime);
    acceptRoomMembers(runtime);
    acceptTenantAgentUpdates(runtime);
    const room = await createRoom(runtime, "Team launch");
    const onClose = vi.fn();
    render(
      <QueryClientProvider client={createAppQueryClient()}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <MemoryRouter>
            <RoomAddMembersDialog
              onClose={onClose}
              roomId={room.id}
              tenantId="tenant-northstar"
            />
          </MemoryRouter>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Choose existing members" }),
    );
    const picker = screen.getByRole("dialog", { name: "Choose members" });
    fireEvent.change(screen.getByLabelText("Search members"), {
      target: { value: "Codex" },
    });
    fireEvent.click(
      await within(picker).findByRole("button", { name: /Codex/ }),
    );
    const setup = await screen.findByRole("region", { name: "Agent setup" });
    fireEvent.click(
      within(setup).getByRole("button", { name: "Configure Codex" }),
    );
    await screen.findByRole("dialog", { name: "Runtime settings" });
    const save = await screen.findByRole("button", { name: "Save Runtime" });
    await waitFor(() => expect(save).toBeEnabled());
    // An unchanged save must not detach a starter Agent from Another Me.
    fireEvent.click(save);
    await waitFor(() =>
      expect(
        screen.queryByRole("dialog", { name: "Runtime settings" }),
      ).toBeNull(),
    );
    expect(
      runtime.server.requestsTo(
        "PATCH",
        "/v0/tenants/{tenantId}/agents/{agentId}",
      ),
    ).toHaveLength(0);

    fireEvent.click(
      within(setup).getByRole("button", { name: "Configure Codex" }),
    );
    await screen.findByRole("dialog", { name: "Runtime settings" });
    const thinking = await screen.findByRole("combobox", {
      name: "Agent thinking depth",
    });
    await waitFor(() => expect(thinking).toBeEnabled());
    fireEvent.click(thinking);
    const list = await screen.findByRole("listbox");
    fireEvent.click(await within(list).findByRole("option", { name: /High/ }));
    await waitFor(() => expect(screen.queryByRole("listbox")).toBeNull());
    const saveChanged = await screen.findByRole("button", {
      name: "Save Runtime",
    });
    await waitFor(() => expect(saveChanged).toBeEnabled());
    fireEvent.click(saveChanged);
    await waitFor(() =>
      expect(
        runtime.server.requestsTo(
          "PATCH",
          "/v0/tenants/{tenantId}/agents/{agentId}",
        ),
      ).toHaveLength(1),
    );
    const request = runtime.server.requestsTo(
      "PATCH",
      "/v0/tenants/{tenantId}/agents/{agentId}",
    )[0]!;
    await expect(request.json()).resolves.toMatchObject({
      expected_configuration_revision: 1,
      runtime: { model: "openai/gpt-5.4", reasoning_effort: "high" },
    });
    await waitFor(() => expect(within(setup).getByText(/High/)).toBeVisible());
    expect(onClose).not.toHaveBeenCalled();
  });

  it("hides Configure for an Agent sponsored by another Human", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomCreation(runtime);
    acceptRoomMembers(runtime);
    const room = await createRoom(runtime, "Team launch");
    render(
      <QueryClientProvider client={createAppQueryClient()}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <MemoryRouter>
            <RoomAddMembersDialog
              onClose={vi.fn()}
              roomId={room.id}
              tenantId="tenant-northstar"
            />
          </MemoryRouter>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Choose existing members" }),
    );
    const picker = screen.getByRole("dialog", { name: "Choose members" });
    fireEvent.change(screen.getByLabelText("Search members"), {
      target: { value: "Lev8" },
    });
    fireEvent.click(
      await within(picker).findByRole("button", { name: /Lev8 GTM/ }),
    );
    const setup = await screen.findByRole("region", { name: "Agent setup" });
    expect(within(setup).getByText("Lev8 GTM")).toBeVisible();
    expect(
      within(setup).queryByRole("button", { name: "Configure Lev8 GTM" }),
    ).toBeNull();
  });
  it("blocks saving when the Agent changes elsewhere while Configure is open", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomCreation(runtime);
    acceptRoomMembers(runtime);
    acceptTenantAgentUpdates(runtime);
    const queryClient = createAppQueryClient();
    const room = await createRoom(runtime, "Team launch");
    render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <MemoryRouter>
            <RoomAddMembersDialog
              onClose={vi.fn()}
              roomId={room.id}
              tenantId="tenant-northstar"
            />
          </MemoryRouter>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Choose existing members" }),
    );
    const picker = screen.getByRole("dialog", { name: "Choose members" });
    fireEvent.change(screen.getByLabelText("Search members"), {
      target: { value: "Codex" },
    });
    fireEvent.click(
      await within(picker).findByRole("button", { name: /Codex/ }),
    );
    const setup = await screen.findByRole("region", { name: "Agent setup" });
    fireEvent.click(
      within(setup).getByRole("button", { name: "Configure Codex" }),
    );
    await screen.findByRole("dialog", { name: "Runtime settings" });
    // Another client changes the Agent while this form is open.
    const codex = runtime.seed.tenantAgents.find(
      (agent) => agent.actor.id === "actor-codex",
    )!;
    const models = runtime.seed.localComputers[0]!.runtimes[0]!.models;
    models.push({
      ...models[0]!,
      id: "openai/gpt-5.5",
      label: "GPT-5.5",
    });
    codex.runtime = { ...codex.runtime, model: "openai/gpt-5.5" };
    codex.configuration_revision = 2;
    await queryClient.invalidateQueries({
      queryKey: tenantAgentsQueryKey("tenant-northstar"),
    });
    await screen.findByText(/changed elsewhere/);
    const save = screen.getByRole("button", { name: "Save Runtime" });
    expect(save).toBeDisabled();
    await waitFor(() =>
      expect(within(setup).getByText(/GPT-5\.5/)).toBeVisible(),
    );
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() =>
      expect(
        screen.queryByRole("dialog", { name: "Runtime settings" }),
      ).toBeNull(),
    );
    expect(
      runtime.server.requestsTo(
        "PATCH",
        "/v0/tenants/{tenantId}/agents/{agentId}",
      ),
    ).toHaveLength(0);
  });

  it("disables Save while the Agent is busy and enables it when idle", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomCreation(runtime);
    acceptRoomMembers(runtime);
    acceptTenantAgentUpdates(runtime);
    const queryClient = createAppQueryClient();
    const room = await createRoom(runtime, "Team launch");
    const codex = runtime.seed.tenantAgents.find(
      (agent) => agent.actor.id === "actor-codex",
    )!;
    codex.availability.active_task_count = 1;
    render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <MemoryRouter>
            <RoomAddMembersDialog
              onClose={vi.fn()}
              roomId={room.id}
              tenantId="tenant-northstar"
            />
          </MemoryRouter>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Choose existing members" }),
    );
    const picker = screen.getByRole("dialog", { name: "Choose members" });
    fireEvent.change(screen.getByLabelText("Search members"), {
      target: { value: "Codex" },
    });
    fireEvent.click(
      await within(picker).findByRole("button", { name: /Codex/ }),
    );
    const setup = await screen.findByRole("region", { name: "Agent setup" });
    fireEvent.click(
      within(setup).getByRole("button", { name: "Configure Codex" }),
    );
    await screen.findByRole("dialog", { name: "Runtime settings" });
    await screen.findByText(
      "Wait for this Agent to finish before saving changes.",
    );
    const save = screen.getByRole("button", { name: "Save Runtime" });
    expect(save).toBeDisabled();
    codex.availability.active_task_count = 0;
    await queryClient.invalidateQueries({
      queryKey: tenantAgentAvailabilityQueryKey("tenant-northstar"),
    });
    await waitFor(() => expect(save).toBeEnabled());
  });
  it("disables Configure while adding members is in flight", async () => {
    const runtime = createTestTeamHubRuntime();
    acceptRoomCreation(runtime);
    const members = new TeamHubTestServer();
    acceptRoomMembers({ ...runtime, server: members });
    const room = await createRoom(runtime, "Pending add");
    let release!: () => void;
    let started!: () => void;
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    const startedAdding = new Promise<void>((resolve) => {
      started = resolve;
    });
    runtime.server.on(
      "PUT",
      "/v0/rooms/{roomId}/members/{actorId}",
      async ({ request }) => {
        started();
        await held;
        return members.fetch(request);
      },
    );
    const onClose = vi.fn();
    render(
      <QueryClientProvider client={createAppQueryClient()}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <MemoryRouter>
            <RoomAddMembersDialog
              onClose={onClose}
              roomId={room.id}
              tenantId="tenant-northstar"
            />
          </MemoryRouter>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Choose existing members" }),
    );
    const picker = screen.getByRole("dialog", { name: "Choose members" });
    fireEvent.change(screen.getByLabelText("Search members"), {
      target: { value: "Codex" },
    });
    fireEvent.click(
      await within(picker).findByRole("button", { name: /Codex/ }),
    );
    const setup = await screen.findByRole("region", { name: "Agent setup" });
    fireEvent.click(screen.getByRole("button", { name: "Add members" }));
    await startedAdding;
    await waitFor(() =>
      expect(
        within(setup).getByRole("button", { name: "Configure Codex" }),
      ).toBeDisabled(),
    );
    release();
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
  });
});

function renderCreator(runtime: TestTeamHubRuntime, onClose = vi.fn()) {
  render(
    <QueryClientProvider client={createAppQueryClient()}>
      <TeamHubRuntimeProvider runtime={runtime}>
        <MemoryRouter>
          <Routes>
            <Route
              path="/"
              element={
                <RoomCreator onClose={onClose} tenantId="tenant-northstar" />
              }
            />
            <Route
              path="/t/:tenantId/rooms/:roomId/chat"
              element={<OpenedRoomProbe />}
            />
          </Routes>
        </MemoryRouter>
      </TeamHubRuntimeProvider>
    </QueryClientProvider>,
  );
}

/** Stands in for the Room shell, which opens add-members from `newRoomId`. */
function OpenedRoomProbe() {
  const location = useLocation();
  const state = location.state as { newRoomId?: string } | null;
  return <p>New Room {state?.newRoomId} opened</p>;
}

function postedNames(runtime: TestTeamHubRuntime) {
  return Promise.all(
    runtime.server
      .requestsTo("POST", "/v0/tenants/{tenantId}/rooms")
      .map(
        async (request) => ((await request.json()) as { name: string }).name,
      ),
  );
}

function createRoom(runtime: TestTeamHubRuntime, name: string) {
  return teamHubData(
    runtime.client.api.POST("/v0/tenants/{tenantId}/rooms", {
      params: { path: { tenantId: "tenant-northstar" } },
      body: { name },
    }),
  );
}

function getRoom(runtime: TestTeamHubRuntime, roomId: string) {
  return teamHubData(
    runtime.client.api.GET("/v0/rooms/{roomId}", {
      params: { path: { roomId } },
    }),
  );
}

function listRoomMembers(runtime: TestTeamHubRuntime, roomId: string) {
  return teamHubData(
    runtime.client.api.GET("/v0/rooms/{roomId}/members", {
      params: { path: { roomId } },
    }),
  );
}
