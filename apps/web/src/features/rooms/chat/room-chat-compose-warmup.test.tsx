import { defineGlobalProperty } from "@/test/global-properties";
import {
  act,
  cleanup,
  fireEvent,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { teamHubData } from "@/features/teamhub/teamhub-api";
import type {
  TeamHubMessage,
  TeamHubRunStatus,
} from "@/features/teamhub/teamhub-types";

import { agentOpeningMessages as opening } from "../cards/agent-opening.messages";
import { readRoomComposerDraft, writeRoomComposerDraft } from "../room-drafts";
import { roomQueryOptions, tenantAgentsQueryOptions } from "../room-queries";
import { COMPOSE_WARMUP_DWELL_MS } from "../use-room-presence";
import { canNotifyRoomCardComposeIntent } from "./room-chat-timeline-section";
import type {
  VoiceModeEvent,
  VoiceModeMicrophone,
} from "./voice-mode/voice-mode-controller";

import {
  createTestStorage,
  createTestTeamHubRuntime,
  renderRoomChat,
  servePeerActive,
  testQueryClient,
} from "./room-chat.fixtures";

const voiceTransport = vi.hoisted(() => ({
  close: vi.fn<() => Promise<void>>(async () => undefined),
  commit: vi.fn<() => Promise<void>>(async () => undefined),
  level: undefined as undefined | ((level: number) => void),
  microphone: undefined as
    | undefined
    | ((microphone: VoiceModeMicrophone | undefined) => void),
  open: vi.fn<() => Promise<void>>(async () => undefined),
  receive: undefined as undefined | ((event: VoiceModeEvent) => void),
  setMuted: vi.fn<(muted: boolean) => Promise<void>>(async () => undefined),
}));

const voicePip = vi.hoisted(() => ({
  close: vi.fn(),
  open: vi.fn(async () => undefined),
}));

vi.mock("./voice-mode/voice-pip", () => ({
  closeVoicePip: voicePip.close,
  openVoicePip: voicePip.open,
}));

vi.mock("./voice-mode/voice-mode-transport", () => ({
  openVoiceMode: async (input: {
    receive: (event: VoiceModeEvent) => void;
    microphone: (microphone: VoiceModeMicrophone | undefined) => void;
    level: (level: number) => void;
  }) => {
    voiceTransport.receive = input.receive;
    voiceTransport.microphone = input.microphone;
    voiceTransport.level = input.level;
    await voiceTransport.open();
    return {
      close: voiceTransport.close,
      commit: voiceTransport.commit,
      setMuted: voiceTransport.setMuted,
    };
  },
}));

beforeEach(() => {
  defineGlobalProperty(window, "localStorage", {
    configurable: true,
    value: createTestStorage(),
  });
  defineGlobalProperty(window, "sessionStorage", {
    configurable: true,
    value: createTestStorage(),
  });
});

afterEach(async () => {
  vi.useRealTimers();
  cleanup();
  await act(async () => undefined);
  voiceTransport.receive = undefined;
  voiceTransport.microphone = undefined;
  voiceTransport.level = undefined;
  vi.clearAllMocks();
});

async function composePresenceRequests(
  fixture: ReturnType<typeof createTestTeamHubRuntime>,
) {
  const payloads = await Promise.all(
    fixture.server
      .requestsTo("POST", "/v0/rooms/{roomId}/presence")
      .map(async (request) => {
        const text = await request.clone().text();
        return {
          roomId: new URL(request.url).pathname.split("/")[3],
          body: text ? (JSON.parse(text) as { intent?: string }) : undefined,
        };
      }),
  );
  return payloads.filter((entry) => entry.body?.intent === "compose");
}

function setRoomMemberActors(
  fixture: ReturnType<typeof createTestTeamHubRuntime>,
  roomId: string,
  actorIds: readonly string[],
) {
  const existing = fixture.seed.membersByRoom.get("room-all") ?? [];
  const members = actorIds.map((actorId) => {
    const template = existing.find((member) => member.actor.id === actorId);
    if (!template) {
      throw new Error(`missing seed actor ${actorId}`);
    }
    return { ...template, room_id: roomId };
  });
  fixture.seed.membersByRoom.set(roomId, members);
}

function setDirectPeerOffline(
  fixture: ReturnType<typeof createTestTeamHubRuntime>,
) {
  const codex = fixture.seed.tenantAgents.find(
    (agent) => agent.actor.id === "actor-codex",
  );
  if (!codex) throw new Error("missing seed actor-codex");
  codex.availability = {
    active_task_count: 0,
    label: "Offline",
    status: "offline",
  };
  codex.local_runtime_status = {
    computer_id: "computer-offline-lab",
    computer_status: "offline",
    connection_status: "offline",
    display_name: "Offline Lab Mac",
    error_code: "LOCAL_COMPUTER_OFFLINE",
    message: "Local Computer is offline",
    runtime_type: "codex",
    status: "error",
  };
}

function setDirectPeerBlockedPlugin(
  fixture: ReturnType<typeof createTestTeamHubRuntime>,
) {
  const codex = fixture.seed.tenantAgents.find(
    (agent) => agent.actor.id === "actor-codex",
  );
  if (!codex) throw new Error("missing seed actor-codex");
  codex.runtime = {
    model: "demo/default",
    placement: {
      computer_id: "computer-jenny-mac",
      runtime_type: "acp",
      type: "local",
      workspace_grant_id: "grant-linger-workspace",
    },
  };
  const computer = fixture.seed.localComputers.find(
    (item) => item.computer_id === "computer-jenny-mac",
  );
  if (!computer) throw new Error("missing seed computer-jenny-mac");
  computer.status = "online";
  computer.local_plugins = [];
}

function priorConversationMessages(
  roomId: string,
  agent: { readonly display_name: string; readonly id: string },
): TeamHubMessage[] {
  const human = {
    display_name: "Jenny Bin",
    id: "actor-jenny",
    kind: "human" as const,
    tenant_id: "tenant-northstar",
  };
  const agentAuthor = {
    display_name: agent.display_name,
    id: agent.id,
    kind: "agent" as const,
    tenant_id: "tenant-northstar",
  };
  const turns = [
    {
      author: human,
      body: "Can you summarize yesterday's release checklist?",
      created_at: "2026-12-27T09:00:00Z",
      id: `msg-${roomId}-turn-1`,
    },
    {
      author: agentAuthor,
      body: "All release checks passed and the staging build is ready.",
      created_at: "2026-12-27T09:01:00Z",
      id: `msg-${roomId}-turn-2`,
    },
    {
      author: human,
      body: "Great, let's revisit the rollout notes tomorrow.",
      created_at: "2026-12-27T09:05:00Z",
      id: `msg-${roomId}-turn-3`,
    },
    {
      author: agentAuthor,
      body: "Sounds good, I will keep the checklist handy.",
      created_at: "2026-12-27T09:06:00Z",
      id: `msg-${roomId}-turn-4`,
    },
  ];
  return turns.map((turn) => ({
    attachments: [],
    author: turn.author,
    created_at: turn.created_at,
    id: turn.id,
    message_kind: "conversation",
    raw_message: turn.body,
    room_id: roomId,
    segments: [{ content: turn.body, type: "text" }],
    tenant_id: "tenant-northstar",
  }));
}

async function renderRoomAndType(
  fixture: ReturnType<typeof createTestTeamHubRuntime>,
  roomId: string,
  options?: {
    readonly messages?: TeamHubMessage[];
    readonly runStatuses?: TeamHubRunStatus[];
    readonly beforeType?: () => Promise<void>;
  },
) {
  if (options?.messages !== undefined) {
    fixture.seed.messagesByRoom.set(roomId, options.messages);
  }
  fixture.seed.runStatusesByRoom.set(roomId, options?.runStatuses ?? []);
  fixture.server.on("POST", "/v0/rooms/{roomId}/presence", () => undefined);

  const queryClient = testQueryClient();
  await queryClient.ensureQueryData(
    tenantAgentsQueryOptions(fixture.client, "tenant-northstar"),
  );
  await renderRoomChat(
    fixture,
    queryClient,
    `/t/tenant-northstar/rooms/${roomId}/chat`,
  );

  const composer = await screen.findByLabelText("Message Room");
  if (options?.beforeType) {
    await options.beforeType();
  }
  vi.useFakeTimers();
  act(() => {
    fireEvent.change(composer, { target: { value: "hi" } });
  });
  act(() => {
    vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS + 50);
  });
  vi.useRealTimers();
}

async function renderColdRoomAndType(
  fixture: ReturnType<typeof createTestTeamHubRuntime>,
  roomId: string,
) {
  await renderRoomAndType(fixture, roomId, { messages: [] });
}

describe("RoomChat compose warm-up trigger scope", () => {
  it("enables compose warm-up for a cold Direct Room with 1 Agent", async () => {
    const fixture = createTestTeamHubRuntime();
    await renderColdRoomAndType(fixture, "room-dm-codex");

    expect(await composePresenceRequests(fixture)).toEqual([
      { roomId: "room-dm-codex", body: { intent: "compose" } },
    ]);
  });

  it("disables compose warm-up for a non-direct group Room with 1 ordinary general Agent", async () => {
    const fixture = createTestTeamHubRuntime();
    setRoomMemberActors(fixture, "room-enterprise-readiness", [
      "actor-jenny",
      "actor-codex",
    ]);
    await renderColdRoomAndType(fixture, "room-enterprise-readiness");

    expect(await composePresenceRequests(fixture)).toEqual([]);
  });

  it("enables compose warm-up for a non-direct group Room with 1 Another Me Agent", async () => {
    const fixture = createTestTeamHubRuntime();
    setRoomMemberActors(fixture, "room-enterprise-readiness", [
      "actor-jenny",
      "actor-delegate",
    ]);
    await renderColdRoomAndType(fixture, "room-enterprise-readiness");

    expect(await composePresenceRequests(fixture)).toEqual([
      { roomId: "room-enterprise-readiness", body: { intent: "compose" } },
    ]);
  });

  it("disables compose warm-up for a non-direct group Room with 2 Agents even if one is Another Me", async () => {
    const fixture = createTestTeamHubRuntime();
    setRoomMemberActors(fixture, "room-enterprise-readiness", [
      "actor-jenny",
      "actor-delegate",
      "actor-codex",
    ]);
    await renderColdRoomAndType(fixture, "room-enterprise-readiness");

    expect(await composePresenceRequests(fixture)).toEqual([]);
  });

  it("sends compose warm-up in an old Direct Room with prior turns only after active typing", async () => {
    const fixture = createTestTeamHubRuntime();
    fixture.seed.messagesByRoom.set(
      "room-dm-codex",
      priorConversationMessages("room-dm-codex", {
        display_name: "Codex",
        id: "actor-codex",
      }),
    );
    fixture.seed.runStatusesByRoom.set("room-dm-codex", []);
    fixture.server.on("POST", "/v0/rooms/{roomId}/presence", () => undefined);

    const queryClient = testQueryClient();
    await queryClient.ensureQueryData(
      tenantAgentsQueryOptions(fixture.client, "tenant-northstar"),
    );
    await renderRoomChat(
      fixture,
      queryClient,
      "/t/tenant-northstar/rooms/room-dm-codex/chat",
    );

    const composer = await screen.findByLabelText("Message Room");
    vi.useFakeTimers();
    act(() => {
      vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 4);
    });
    expect(await composePresenceRequests(fixture)).toEqual([]);

    act(() => {
      fireEvent.change(composer, { target: { value: "hi" } });
    });
    act(() => {
      vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS);
    });
    vi.useRealTimers();

    expect(await composePresenceRequests(fixture)).toEqual([
      { roomId: "room-dm-codex", body: { intent: "compose" } },
    ]);
  });

  it("enables compose warm-up for a non-direct group Room with existing history and 1 Another Me Agent", async () => {
    const fixture = createTestTeamHubRuntime();
    setRoomMemberActors(fixture, "room-enterprise-readiness", [
      "actor-jenny",
      "actor-delegate",
    ]);
    await renderRoomAndType(fixture, "room-enterprise-readiness", {
      messages: priorConversationMessages("room-enterprise-readiness", {
        display_name: "Another Me",
        id: "actor-delegate",
      }),
    });

    expect(await composePresenceRequests(fixture)).toEqual([
      { roomId: "room-enterprise-readiness", body: { intent: "compose" } },
    ]);
  });

  it("does not send compose warm-up on mount for an old Direct Room with a restored localStorage draft", async () => {
    const fixture = createTestTeamHubRuntime();
    fixture.seed.messagesByRoom.set(
      "room-dm-codex",
      priorConversationMessages("room-dm-codex", {
        display_name: "Codex",
        id: "actor-codex",
      }),
    );
    fixture.seed.runStatusesByRoom.set("room-dm-codex", []);
    fixture.server.on("POST", "/v0/rooms/{roomId}/presence", () => undefined);
    writeRoomComposerDraft(
      {
        accountId: "account-jenny",
        roomId: "room-dm-codex",
        tenantId: "tenant-northstar",
      },
      {
        body: "Restored draft from earlier",
        documentContexts: [],
        documentReferences: [],
        mentions: [],
        skillReferences: [],
      },
    );

    const queryClient = testQueryClient();
    await queryClient.ensureQueryData(
      tenantAgentsQueryOptions(fixture.client, "tenant-northstar"),
    );
    await renderRoomChat(
      fixture,
      queryClient,
      "/t/tenant-northstar/rooms/room-dm-codex/chat",
    );

    const composer = await screen.findByLabelText("Message Room");
    expect(composer).toHaveValue("Restored draft from earlier");

    vi.useFakeTimers();
    act(() => {
      vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 4);
    });
    vi.useRealTimers();

    expect(await composePresenceRequests(fixture)).toEqual([]);
  });

  it("skips compose warm-up in an old Direct Room while an Agent Run is actively working", async () => {
    const fixture = createTestTeamHubRuntime();
    await renderRoomAndType(fixture, "room-dm-codex", {
      beforeType: async () => {
        await screen.findByRole("button", { name: "Stop Codex's task" });
      },
      messages: priorConversationMessages("room-dm-codex", {
        display_name: "Codex",
        id: "actor-codex",
      }),
      runStatuses: [
        {
          agent: {
            display_name: "Codex",
            id: "actor-codex",
            kind: "agent",
          },
          created_at: "2026-12-28T10:00:00Z",
          id: "run-status-working",
          replied: false,
          revision: 1,
          room_id: "room-dm-codex",
          run_id: "run-working",
          status: "active",
          updated_at: "2026-12-28T10:00:00Z",
        },
      ],
    });

    expect(await composePresenceRequests(fixture)).toEqual([]);
  });

  it("skips compose warm-up in an old Direct Room when the direct peer is deleted", async () => {
    const deletedFixture = createTestTeamHubRuntime();
    deletedFixture.seed.messagesByRoom.set(
      "room-dm-codex",
      priorConversationMessages("room-dm-codex", {
        display_name: "Codex",
        id: "actor-codex",
      }),
    );
    deletedFixture.seed.runStatusesByRoom.set("room-dm-codex", []);
    deletedFixture.server.on(
      "POST",
      "/v0/rooms/{roomId}/presence",
      () => undefined,
    );
    servePeerActive(deletedFixture, false);

    const deletedQueryClient = testQueryClient();
    await deletedQueryClient.ensureQueryData(
      tenantAgentsQueryOptions(deletedFixture.client, "tenant-northstar"),
    );
    await renderRoomChat(
      deletedFixture,
      deletedQueryClient,
      "/t/tenant-northstar/rooms/room-dm-codex/chat",
    );
    await screen.findByText("Sounds good, I will keep the checklist handy.");
    expect(screen.queryByLabelText("Message Room")).toBeNull();

    vi.useFakeTimers();
    act(() => {
      vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 4);
    });
    vi.useRealTimers();
    expect(await composePresenceRequests(deletedFixture)).toEqual([]);
    cleanup();

    // Also cancels a pending compose dwell if the direct peer becomes deleted mid-dwell.
    const midDwellFixture = createTestTeamHubRuntime();
    midDwellFixture.seed.messagesByRoom.set(
      "room-dm-codex",
      priorConversationMessages("room-dm-codex", {
        display_name: "Codex",
        id: "actor-codex",
      }),
    );
    midDwellFixture.seed.runStatusesByRoom.set("room-dm-codex", []);
    midDwellFixture.server.on(
      "POST",
      "/v0/rooms/{roomId}/presence",
      () => undefined,
    );

    const midDwellQueryClient = testQueryClient();
    await midDwellQueryClient.ensureQueryData(
      tenantAgentsQueryOptions(midDwellFixture.client, "tenant-northstar"),
    );
    await renderRoomChat(
      midDwellFixture,
      midDwellQueryClient,
      "/t/tenant-northstar/rooms/room-dm-codex/chat",
    );
    const composer = await screen.findByLabelText("Message Room");
    const roomQuery = roomQueryOptions(
      midDwellFixture.client,
      "tenant-northstar",
      "room-dm-codex",
    );
    const currentRoom = midDwellQueryClient.getQueryData(roomQuery.queryKey);
    expect(currentRoom).toBeDefined();

    vi.useFakeTimers();
    act(() => {
      fireEvent.change(composer, { target: { value: "hi" } });
    });
    act(() => {
      vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS - 100);
    });
    act(() => {
      midDwellQueryClient.setQueryData(roomQuery.queryKey, {
        ...currentRoom!,
        direct_peer_active: false,
      });
      // Flush TanStack Query's scheduled notification before the dwell expires.
      vi.advanceTimersByTime(0);
    });
    expect(screen.queryByLabelText("Message Room")).toBeNull();
    act(() => {
      vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 2);
    });
    vi.useRealTimers();

    expect(await composePresenceRequests(midDwellFixture)).toEqual([]);
  });

  it("skips compose warm-up in a Direct Room when the direct peer's Computer is offline", async () => {
    const fixture = createTestTeamHubRuntime();
    setDirectPeerOffline(fixture);
    await renderRoomAndType(fixture, "room-dm-codex", {
      beforeType: async () => {
        await screen.findByText("Offline Lab Mac is offline.");
      },
      messages: priorConversationMessages("room-dm-codex", {
        display_name: "Codex",
        id: "actor-codex",
      }),
    });

    expect(await composePresenceRequests(fixture)).toEqual([]);
  });

  it("skips compose warm-up in a Direct Room when the direct peer's runtime plugin is blocked", async () => {
    const fixture = createTestTeamHubRuntime();
    setDirectPeerBlockedPlugin(fixture);
    await renderRoomAndType(fixture, "room-dm-codex", {
      beforeType: async () => {
        await screen.findByRole("link", { name: "Manage plugins" });
      },
      messages: priorConversationMessages("room-dm-codex", {
        display_name: "Codex",
        id: "actor-codex",
      }),
    });

    expect(await composePresenceRequests(fixture)).toEqual([]);
  });

  it("skips compose warm-up in a multi-Agent group Room with existing conversation history", async () => {
    const fixture = createTestTeamHubRuntime();
    setRoomMemberActors(fixture, "room-enterprise-readiness", [
      "actor-jenny",
      "actor-delegate",
      "actor-codex",
    ]);
    await renderRoomAndType(fixture, "room-enterprise-readiness", {
      messages: priorConversationMessages("room-enterprise-readiness", {
        display_name: "Codex",
        id: "actor-codex",
      }),
    });

    expect(await composePresenceRequests(fixture)).toEqual([]);
  });
});

function pendingOpeningCardMessages(roomId: string): TeamHubMessage[] {
  const agent = {
    display_name: "Codex",
    id: "actor-codex",
    kind: "agent" as const,
    tenant_id: "tenant-northstar",
  };
  const greeting = opening.blankGreeting.source.replace("{name}", "Jenny");
  return [
    {
      attachments: [],
      author: agent,
      created_at: "2026-12-28T10:00:00Z",
      id: "msg-opening-greeting",
      message_kind: "conversation",
      raw_message: greeting,
      room_id: roomId,
      segments: [{ content: greeting, type: "text" }],
      tenant_id: "tenant-northstar",
    },
    {
      attachments: [],
      author: agent,
      card: {
        card_type: "personal_notice",
        decision_id: "decision-opening-1",
        decision_owner: {
          display_name: "Jenny",
          id: "actor-jenny",
          kind: "human",
        },
        intent: "decision_requested",
        kind: "question",
        question: {
          questions: [
            {
              id: "q1",
              input: "radio",
              options: [
                {
                  id: "opening_review_code",
                  label: opening.opening_review_code.source,
                },
                {
                  id: "opening_research_topic",
                  label: opening.opening_research_topic.source,
                },
                {
                  id: "opening_draft_writing",
                  label: opening.opening_draft_writing.source,
                },
              ],
              prompt: opening.question.source,
            },
          ],
        },
        requester: {
          display_name: agent.display_name,
          id: agent.id,
          kind: agent.kind,
        },
        status: "pending",
        title: opening.title.source,
        version: 1,
      },
      created_at: "2026-12-28T10:00:01Z",
      id: "msg-opening-card",
      message_kind: "conversation",
      raw_message: opening.title.source,
      room_id: roomId,
      segments: [{ content: opening.title.source, type: "text" }],
      tenant_id: "tenant-northstar",
    },
  ];
}

describe("canNotifyRoomCardComposeIntent", () => {
  const workingRun = {
    replied: false,
    status: "active",
  } as TeamHubRunStatus;
  const completedRun = {
    replied: true,
    status: "active",
  } as TeamHubRunStatus;

  it("allows active Rooms and blocks left, channel, working, and deleted direct peer Rooms", () => {
    expect(
      canNotifyRoomCardComposeIntent({
        channel: undefined,
        direct: true,
        directPeerDeleted: false,
        participation: "joined",
        runStatuses: [completedRun],
      }),
    ).toBe(true);

    expect(
      canNotifyRoomCardComposeIntent({
        channel: undefined,
        direct: true,
        directPeerDeleted: false,
        participation: "left",
        runStatuses: [],
      }),
    ).toBe(false);

    expect(
      canNotifyRoomCardComposeIntent({
        channel: "imessage",
        direct: true,
        directPeerDeleted: false,
        participation: "joined",
        runStatuses: [],
      }),
    ).toBe(false);

    expect(
      canNotifyRoomCardComposeIntent({
        channel: undefined,
        direct: true,
        directPeerDeleted: false,
        participation: "joined",
        runStatuses: [workingRun],
      }),
    ).toBe(false);

    expect(
      canNotifyRoomCardComposeIntent({
        channel: undefined,
        direct: true,
        directPeerDeleted: true,
        participation: "joined",
        runStatuses: [],
      }),
    ).toBe(false);

    expect(
      canNotifyRoomCardComposeIntent({
        channel: undefined,
        direct: true,
        directPeerDeleted: false,
        directPeerOffline: true,
        participation: "joined",
        runStatuses: [],
      }),
    ).toBe(false);

    expect(
      canNotifyRoomCardComposeIntent({
        channel: undefined,
        direct: true,
        directPeerBlockedPlugin: true,
        directPeerDeleted: false,
        participation: "joined",
        runStatuses: [],
      }),
    ).toBe(false);

    // Non-direct Room is unaffected by direct-peer flags.
    expect(
      canNotifyRoomCardComposeIntent({
        channel: undefined,
        direct: false,
        directPeerBlockedPlugin: true,
        directPeerDeleted: true,
        directPeerOffline: true,
        participation: "joined",
        runStatuses: [],
      }),
    ).toBe(true);
  });
});

describe("RoomChat timeline question-card compose warm-up wiring", () => {
  it("posts compose presence once when selecting a pending Getting started option", async () => {
    const fixture = createTestTeamHubRuntime();
    fixture.seed.messagesByRoom.set(
      "room-dm-codex",
      pendingOpeningCardMessages("room-dm-codex"),
    );
    fixture.seed.runStatusesByRoom.set("room-dm-codex", []);
    fixture.server.on("POST", "/v0/rooms/{roomId}/presence", () => undefined);

    await renderRoomChat(
      fixture,
      testQueryClient(),
      "/t/tenant-northstar/rooms/room-dm-codex/chat",
    );

    const firstOption = await screen.findByRole("button", {
      name: opening.opening_review_code.source,
    });
    expect(await composePresenceRequests(fixture)).toEqual([]);

    fireEvent.click(firstOption);
    await waitFor(async () => {
      expect(await composePresenceRequests(fixture)).toEqual([
        { roomId: "room-dm-codex", body: { intent: "compose" } },
      ]);
    });

    // Clicking another option on the same decision does not refire.
    fireEvent.click(
      screen.getByRole("button", {
        name: opening.opening_research_topic.source,
      }),
    );
    expect(await composePresenceRequests(fixture)).toHaveLength(1);
  });

  it("skips card compose presence when the document is hidden or the direct peer is deleted", async () => {
    const visibility = vi
      .spyOn(document, "visibilityState", "get")
      .mockReturnValue("hidden");
    try {
      const hiddenFixture = createTestTeamHubRuntime();
      hiddenFixture.seed.messagesByRoom.set(
        "room-dm-codex",
        pendingOpeningCardMessages("room-dm-codex"),
      );
      hiddenFixture.seed.runStatusesByRoom.set("room-dm-codex", []);
      hiddenFixture.server.on(
        "POST",
        "/v0/rooms/{roomId}/presence",
        () => undefined,
      );

      await renderRoomChat(
        hiddenFixture,
        testQueryClient(),
        "/t/tenant-northstar/rooms/room-dm-codex/chat",
      );
      fireEvent.click(
        await screen.findByRole("button", {
          name: opening.opening_review_code.source,
        }),
      );
      expect(await composePresenceRequests(hiddenFixture)).toEqual([]);
      cleanup();
    } finally {
      visibility.mockRestore();
    }

    const deletedFixture = createTestTeamHubRuntime();
    deletedFixture.seed.messagesByRoom.set(
      "room-dm-codex",
      pendingOpeningCardMessages("room-dm-codex"),
    );
    deletedFixture.seed.runStatusesByRoom.set("room-dm-codex", []);
    deletedFixture.server.on(
      "POST",
      "/v0/rooms/{roomId}/presence",
      () => undefined,
    );
    const directRoom = await teamHubData(
      deletedFixture.client.api.GET("/v0/rooms/{roomId}", {
        params: { path: { roomId: "room-dm-codex" } },
      }),
    );
    deletedFixture.server.on("GET", "/v0/rooms/{roomId}", () => ({
      ...directRoom,
      direct_peer_active: false,
    }));

    await renderRoomChat(
      deletedFixture,
      testQueryClient(),
      "/t/tenant-northstar/rooms/room-dm-codex/chat",
    );
    fireEvent.click(
      await screen.findByRole("button", {
        name: opening.opening_review_code.source,
      }),
    );
    expect(await composePresenceRequests(deletedFixture)).toEqual([]);
  });

  it("skips card compose presence when the direct peer is offline or has a blocked runtime plugin", async () => {
    const offlineFixture = createTestTeamHubRuntime();
    setDirectPeerOffline(offlineFixture);
    offlineFixture.seed.messagesByRoom.set(
      "room-dm-codex",
      pendingOpeningCardMessages("room-dm-codex"),
    );
    offlineFixture.seed.runStatusesByRoom.set("room-dm-codex", []);
    offlineFixture.server.on(
      "POST",
      "/v0/rooms/{roomId}/presence",
      () => undefined,
    );

    const offlineQueryClient = testQueryClient();
    await offlineQueryClient.ensureQueryData(
      tenantAgentsQueryOptions(offlineFixture.client, "tenant-northstar"),
    );
    await renderRoomChat(
      offlineFixture,
      offlineQueryClient,
      "/t/tenant-northstar/rooms/room-dm-codex/chat",
    );
    await screen.findByText("Offline Lab Mac is offline.");
    fireEvent.click(
      await screen.findByRole("button", {
        name: opening.opening_review_code.source,
      }),
    );
    expect(await composePresenceRequests(offlineFixture)).toEqual([]);
    cleanup();

    const blockedFixture = createTestTeamHubRuntime();
    setDirectPeerBlockedPlugin(blockedFixture);
    blockedFixture.seed.messagesByRoom.set(
      "room-dm-codex",
      pendingOpeningCardMessages("room-dm-codex"),
    );
    blockedFixture.seed.runStatusesByRoom.set("room-dm-codex", []);
    blockedFixture.server.on(
      "POST",
      "/v0/rooms/{roomId}/presence",
      () => undefined,
    );

    const blockedQueryClient = testQueryClient();
    await blockedQueryClient.ensureQueryData(
      tenantAgentsQueryOptions(blockedFixture.client, "tenant-northstar"),
    );
    await renderRoomChat(
      blockedFixture,
      blockedQueryClient,
      "/t/tenant-northstar/rooms/room-dm-codex/chat",
    );
    await screen.findByRole("link", { name: "Manage plugins" });
    fireEvent.click(
      await screen.findByRole("button", {
        name: opening.opening_review_code.source,
      }),
    );
    expect(await composePresenceRequests(blockedFixture)).toEqual([]);
  });
});

describe("RoomChat Voice Mode compose warm-up wiring", () => {
  function enableDictationVoicePolicy(
    fixture: ReturnType<typeof createTestTeamHubRuntime>,
  ) {
    fixture.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-media-policy",
      () => ({
        active_speech_provider: "cloud" as const,
        live_supported: false,
        speech_provider: "cloud" as const,
        voice_available: true,
        voice_media_supported: true,
      }),
    );
  }

  it("posts compose presence immediately on Start Voice Mode in an old Direct Room and suppresses duplicate compose on subsequent draft updates", async () => {
    const fixture = createTestTeamHubRuntime();
    enableDictationVoicePolicy(fixture);
    fixture.seed.messagesByRoom.set(
      "room-dm-codex",
      priorConversationMessages("room-dm-codex", {
        display_name: "Codex",
        id: "actor-codex",
      }),
    );
    fixture.seed.runStatusesByRoom.set("room-dm-codex", []);
    fixture.server.on("POST", "/v0/rooms/{roomId}/presence", () => undefined);

    const queryClient = testQueryClient();
    await queryClient.ensureQueryData(
      tenantAgentsQueryOptions(fixture.client, "tenant-northstar"),
    );
    await renderRoomChat(
      fixture,
      queryClient,
      "/t/tenant-northstar/rooms/room-dm-codex/chat",
    );

    const composer = await screen.findByLabelText("Message Room");
    expect(composer).toHaveValue("");
    const startVoice = await screen.findByRole("button", {
      name: "Start Voice Mode",
    });
    await waitFor(() => expect(startVoice).toBeEnabled());
    expect(await composePresenceRequests(fixture)).toEqual([]);

    fireEvent.click(startVoice);
    await waitFor(async () => {
      expect(await composePresenceRequests(fixture)).toEqual([
        { roomId: "room-dm-codex", body: { intent: "compose" } },
      ]);
    });
    await waitFor(() => expect(voiceTransport.open).toHaveBeenCalledOnce());
    await screen.findByRole("group", { name: "Voice Mode controls" });

    // A subsequent ASR transcript arriving within cooldown updates the draft
    // without sending a duplicate compose presence request.
    vi.useFakeTimers();
    act(() => {
      voiceTransport.receive?.({
        endOffsetMs: 100,
        kind: "partial",
        text: "Hello from voice dictation",
      });
    });
    expect(
      readRoomComposerDraft({
        accountId: "account-jenny",
        roomId: "room-dm-codex",
        tenantId: "tenant-northstar",
      }).body,
    ).toBe("Hello from voice dictation");
    act(() => {
      vi.advanceTimersByTime(COMPOSE_WARMUP_DWELL_MS * 2);
    });
    vi.useRealTimers();

    expect(await composePresenceRequests(fixture)).toEqual([
      { roomId: "room-dm-codex", body: { intent: "compose" } },
    ]);
  });

  it("skips compose presence on Start Voice Mode in a multi-Agent group Room", async () => {
    const fixture = createTestTeamHubRuntime();
    enableDictationVoicePolicy(fixture);
    setRoomMemberActors(fixture, "room-enterprise-readiness", [
      "actor-jenny",
      "actor-delegate",
      "actor-codex",
    ]);
    fixture.seed.messagesByRoom.set(
      "room-enterprise-readiness",
      priorConversationMessages("room-enterprise-readiness", {
        display_name: "Codex",
        id: "actor-codex",
      }),
    );
    fixture.seed.runStatusesByRoom.set("room-enterprise-readiness", []);
    fixture.server.on("POST", "/v0/rooms/{roomId}/presence", () => undefined);

    const queryClient = testQueryClient();
    await queryClient.ensureQueryData(
      tenantAgentsQueryOptions(fixture.client, "tenant-northstar"),
    );
    await renderRoomChat(
      fixture,
      queryClient,
      "/t/tenant-northstar/rooms/room-enterprise-readiness/chat",
    );

    const startVoice = await screen.findByRole("button", {
      name: "Start Voice Mode",
    });
    await waitFor(() => expect(startVoice).toBeEnabled());

    fireEvent.click(startVoice);
    await waitFor(() => expect(voiceTransport.open).toHaveBeenCalledOnce());
    expect(await composePresenceRequests(fixture)).toEqual([]);
  });

  it("skips compose presence on Start Voice Mode in an old Direct Room with an active working Agent Run", async () => {
    const fixture = createTestTeamHubRuntime();
    enableDictationVoicePolicy(fixture);
    fixture.seed.messagesByRoom.set(
      "room-dm-codex",
      priorConversationMessages("room-dm-codex", {
        display_name: "Codex",
        id: "actor-codex",
      }),
    );
    fixture.seed.runStatusesByRoom.set("room-dm-codex", [
      {
        agent: {
          display_name: "Codex",
          id: "actor-codex",
          kind: "agent",
        },
        created_at: "2026-12-28T10:00:00Z",
        id: "run-status-working",
        replied: false,
        revision: 1,
        room_id: "room-dm-codex",
        run_id: "run-working",
        status: "active",
        updated_at: "2026-12-28T10:00:00Z",
      },
    ]);
    fixture.server.on("POST", "/v0/rooms/{roomId}/presence", () => undefined);

    const queryClient = testQueryClient();
    await queryClient.ensureQueryData(
      tenantAgentsQueryOptions(fixture.client, "tenant-northstar"),
    );
    await renderRoomChat(
      fixture,
      queryClient,
      "/t/tenant-northstar/rooms/room-dm-codex/chat",
    );

    await screen.findByRole("button", { name: "Stop Codex's task" });
    const startVoice = await screen.findByRole("button", {
      name: "Start Voice Mode",
    });
    await waitFor(() => expect(startVoice).toBeEnabled());

    fireEvent.click(startVoice);
    await waitFor(() => expect(voiceTransport.open).toHaveBeenCalledOnce());
    expect(await composePresenceRequests(fixture)).toEqual([]);
  });

  it("skips compose presence on Start Voice Mode in a Direct Room when the direct peer is offline", async () => {
    const fixture = createTestTeamHubRuntime();
    enableDictationVoicePolicy(fixture);
    setDirectPeerOffline(fixture);
    fixture.seed.messagesByRoom.set(
      "room-dm-codex",
      priorConversationMessages("room-dm-codex", {
        display_name: "Codex",
        id: "actor-codex",
      }),
    );
    fixture.seed.runStatusesByRoom.set("room-dm-codex", []);
    fixture.server.on("POST", "/v0/rooms/{roomId}/presence", () => undefined);

    const queryClient = testQueryClient();
    await queryClient.ensureQueryData(
      tenantAgentsQueryOptions(fixture.client, "tenant-northstar"),
    );
    await renderRoomChat(
      fixture,
      queryClient,
      "/t/tenant-northstar/rooms/room-dm-codex/chat",
    );

    await screen.findByText("Offline Lab Mac is offline.");
    const startVoice = await screen.findByRole("button", {
      name: "Start Voice Mode",
    });
    await waitFor(() => expect(startVoice).toBeEnabled());

    fireEvent.click(startVoice);
    await waitFor(() => expect(voiceTransport.open).toHaveBeenCalledOnce());
    expect(await composePresenceRequests(fixture)).toEqual([]);
  });
});
