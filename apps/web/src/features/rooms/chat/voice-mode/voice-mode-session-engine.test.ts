// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";

import type { TeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type { VoiceModeEvent } from "./voice-mode-controller";
import type { VoiceModeSession } from "./voice-mode-session";
import { createVoiceModeSessionEngine } from "./voice-mode-session-engine";

interface Opened {
  receive: (event: VoiceModeEvent) => void;
  fail: (error: unknown) => void;
  onSilenceChange?: (silent: boolean) => void;
  microphone?: (microphone: {
    setMuted: (muted: boolean) => Promise<void>;
  }) => void;
  onConnection?: (connection: unknown) => void;
  channel?: (connection: unknown) => void;
  providerReady?: (ready: boolean) => void;
}

const live = vi.hoisted(() => ({
  failToOpen: false,
  providerReady: true,
  opened: undefined as undefined | Opened,
  connection: {
    voiceSessionId: "live-session",
    active: vi.fn(() => true),
    send: vi.fn(),
    setSoundOff: vi.fn(),
    setMuted: vi.fn(async () => undefined),
    commit: async () => undefined,
    close: vi.fn(async () => undefined),
  },
}));
vi.mock("./live/voice-live-transport", () => ({
  openVoiceLive: async (input: Opened) => {
    live.opened = input;
    if (live.failToOpen) throw new Error("LIVE_UNAVAILABLE");
    input.channel?.(live.connection);
    input.providerReady?.(live.providerReady);
    return live.connection;
  },
}));
const dictation = vi.hoisted(() => ({
  opened: undefined as undefined | Opened,
  open: vi.fn(),
  close: vi.fn(async () => undefined),
  setSoundOff: vi.fn(),
  speakReply: vi.fn(),
  cancelReplySpeech: vi.fn(),
}));
vi.mock("./voice-mode-transport", () => ({
  openVoiceMode: async (input: Opened) => {
    dictation.opened = input;
    dictation.open();
    const conn = {
      close: dictation.close,
      commit: async () => undefined,
      setMuted: async () => undefined,
      setSoundOff: dictation.setSoundOff,
      speakReply: dictation.speakReply,
      cancelReplySpeech: dictation.cancelReplySpeech,
    };
    input.onConnection?.(conn);
    return conn;
  },
}));
vi.mock("./commands/voice-turn-runner", () => ({
  handleVoiceTurn: async () => "chat",
  voiceTurnSends: (outcome: string) => outcome === "chat",
}));
const sender = vi.hoisted(() => ({
  keepUnsentVoiceText: vi.fn(),
  sendVoiceTurnToRoom: vi.fn<(input: unknown) => Promise<void>>(
    async () => undefined,
  ),
}));
vi.mock("./voice-mode-room-sender", () => sender);

const target = {
  accountId: "account-1",
  roomId: "room-voice",
  roomName: "Codex",
  tenantId: "tenant-northstar",
};
const prefix = { body: "", documentReferences: [], mentions: [] };

function start() {
  let session: VoiceModeSession | undefined;
  const engine = createVoiceModeSessionEngine({
    bindings: new Map(),
    deps: () => ({
      hardware: null,
      queryClient: undefined,
      runtime: {
        client: {},
        composition: { kind: "plain" },
      } as unknown as TeamHubRuntime,
    }),
    publish: (next) => {
      session = next;
    },
    publishLevel: vi.fn(),
  });
  engine.start(target, prefix, { dictation: true, live: true });
  return { engine, session: () => session };
}

afterEach(() => {
  vi.clearAllMocks();
  live.failToOpen = false;
  live.opened = undefined;
  live.providerReady = true;
  dictation.opened = undefined;
  live.connection.active.mockReturnValue(true);
});

describe("Voice Mode session engine live mode", () => {
  it("falls back to dictation when the live session cannot open", async () => {
    live.failToOpen = true;
    const { engine, session } = start();
    await vi.waitFor(() => expect(dictation.open).toHaveBeenCalledOnce());
    await vi.waitFor(() => expect(session()?.state.status).toBe("listening"));
    expect(session()?.live).toBeUndefined();
    engine.dispose();
  });

  it("falls back once the live session fails, keeping unsent words and sending them once", async () => {
    const { engine, session } = start();
    await vi.waitFor(() => expect(session()?.state.status).toBe("listening"));
    expect(session()?.live).toEqual({
      soundOff: false,
      transcript: [],
      waking: false,
    });

    live.opened!.receive({
      kind: "partial",
      text: "Not done yet",
      endOffsetMs: 1,
    });
    // Heard, but the live session dies before its verdict reaches it.
    live.connection.active.mockReturnValue(false);
    live.opened!.receive({
      kind: "turn",
      id: "lt_1",
      text: "Summarize it for me",
      endOffsetMs: 2,
    });
    live.opened!.receive({ kind: "partial", text: "Going on", endOffsetMs: 3 });
    live.opened!.fail(new Error("session_failure"));

    await vi.waitFor(() => expect(dictation.open).toHaveBeenCalledOnce());
    expect(live.connection.close).toHaveBeenCalled();
    expect(session()?.live).toBeUndefined();
    await vi.waitFor(() =>
      expect(sender.sendVoiceTurnToRoom).toHaveBeenCalledOnce(),
    );
    // An ordinary Message the Agent answers: no live marker.
    expect(sender.sendVoiceTurnToRoom).toHaveBeenCalledWith(
      expect.objectContaining({
        eventId: "lt_1",
        text: "Summarize it for me",
        voiceLiveTurn: undefined,
      }),
    );
    // The words still being spoken carry over into dictation.
    await vi.waitFor(() => expect(session()?.state.text).toBe("Going on"));
    engine.dispose();
  });

  it("stays waking up while it listens until the live model is connected", async () => {
    live.providerReady = false;
    const { engine, session } = start();
    await vi.waitFor(() => expect(session()?.state.status).toBe("listening"));
    expect(session()?.live?.waking).toBe(true);
    live.opened!.providerReady!(true);
    expect(session()?.live?.waking).toBe(false);
    // A provider reconnect wakes it up again.
    live.opened!.providerReady!(false);
    expect(session()?.live?.waking).toBe(true);
    engine.dispose();
  });

  it("turns the reply sound off without muting the microphone", async () => {
    const { engine, session } = start();
    await vi.waitFor(() => expect(session()?.state.status).toBe("listening"));

    engine.setSoundOff(true);
    expect(live.connection.setSoundOff).toHaveBeenCalledWith(true);
    expect(session()).toEqual(
      expect.objectContaining({
        live: { soundOff: true, transcript: [], waking: false },
        muted: false,
      }),
    );
    expect(live.connection.setMuted).not.toHaveBeenCalled();

    await engine.setMuted(true);
    expect(live.connection.setMuted).toHaveBeenCalledWith(true);
    expect(session()?.live?.soundOff).toBe(true);
    expect(live.connection.setSoundOff).toHaveBeenCalledOnce();
    engine.dispose();
  });

  it("tracks sustained microphone silence and clears it when muted or falling back", async () => {
    const { engine, session } = start();
    await vi.waitFor(() => expect(session()?.state.status).toBe("listening"));
    expect(session()?.microphoneSilent).toBe(false);

    live.opened!.onSilenceChange?.(true);
    expect(session()?.microphoneSilent).toBe(true);

    // Muting clears the warning immediately and ignores silent updates while muted.
    await engine.setMuted(true);
    expect(session()?.microphoneSilent).toBe(false);
    live.opened!.onSilenceChange?.(true);
    expect(session()?.microphoneSilent).toBe(false);

    await engine.setMuted(false);
    live.opened!.onSilenceChange?.(true);
    expect(session()?.microphoneSilent).toBe(true);

    // Falling back to dictation clears the live silence flag.
    live.opened!.fail(new Error("session_failure"));
    await vi.waitFor(() => expect(dictation.open).toHaveBeenCalledOnce());
    expect(session()?.microphoneSilent).toBe(false);

    // Dictation also forwards silence updates.
    dictation.opened!.onSilenceChange?.(true);
    expect(session()?.microphoneSilent).toBe(true);
    dictation.opened!.onSilenceChange?.(false);
    expect(session()?.microphoneSilent).toBe(false);
    engine.dispose();
  });

  it("keeps a dictation turn visible until queued and tracks its committed message ID", async () => {
    let session: VoiceModeSession | undefined;
    let queueTurn!: () => void;
    let commitTurn!: (messageId: string) => void;
    let finishTurn!: () => void;
    const bindings = new Map();
    bindings.set(target.roomId, {
      onChange: vi.fn(),
      prepareSend:
        () =>
        (
          _voiceLiveTurn?: unknown,
          onQueued?: () => void,
          onCommitted?: (messageId: string) => void,
        ) =>
          new Promise<void>((resolve) => {
            queueTurn = () => onQueued?.();
            commitTurn = (messageId) => onCommitted?.(messageId);
            finishTurn = resolve;
          }),
    });
    const engine = createVoiceModeSessionEngine({
      bindings,
      deps: () => ({
        hardware: null,
        queryClient: undefined,
        runtime: {
          client: {},
          composition: { kind: "plain" },
        } as unknown as TeamHubRuntime,
      }),
      publish: (next) => {
        session = next;
      },
      publishLevel: vi.fn(),
    });
    engine.start(target, prefix, { dictation: true, live: false });
    await vi.waitFor(() => expect(session?.state.status).toBe("listening"));

    dictation.opened!.receive({
      kind: "turn",
      id: "dt_1",
      text: "Check the schedule",
      endOffsetMs: 1_000,
    });
    await vi.waitFor(() => expect(queueTurn).toBeDefined());
    expect(session?.state.text).toBe("Check the schedule");
    expect(session?.state.sendingText).toBeUndefined();
    expect(session?.state.sendingMessageId).toBeUndefined();

    queueTurn();
    expect(session?.state.text).toBe("");
    expect(session?.state.sendingText).toBe("Check the schedule");
    expect(session?.state.sendingMessageId).toBeUndefined();

    commitTurn("msg-42");
    expect(session?.state.sendingText).toBe("Check the schedule");
    expect(session?.state.sendingMessageId).toBe("msg-42");

    finishTurn();
    await vi.waitFor(() => expect(session?.state.sendingText).toBeUndefined());
    expect(session?.state.sendingMessageId).toBeUndefined();
    expect(dictation.cancelReplySpeech).toHaveBeenCalledWith("user_turn");
    engine.dispose();
  });

  it("exposes replySoundOff in non-Live Voice Mode and forwards setSoundOff without muting the microphone", async () => {
    let session: VoiceModeSession | undefined;
    const engine = createVoiceModeSessionEngine({
      bindings: new Map(),
      deps: () => ({
        hardware: null,
        queryClient: undefined,
        runtime: {
          client: {},
          composition: { kind: "plain" },
        } as unknown as TeamHubRuntime,
      }),
      publish: (next) => {
        session = next;
      },
      publishLevel: vi.fn(),
    });
    engine.start(target, prefix, { dictation: true, live: false });
    await vi.waitFor(() => expect(session?.state.status).toBe("listening"));
    expect(session?.live).toBeUndefined();
    expect(session?.replySoundOff).toBe(false);

    engine.setSoundOff(true);
    expect(dictation.setSoundOff).toHaveBeenCalledWith(true);
    expect(session?.replySoundOff).toBe(true);
    expect(session?.muted).toBe(false);
    engine.dispose();
  });

  it("stops dictation reply watcher after terminal error and resets cleanly across consecutive sessions", async () => {
    const { QueryClient } = await import("@tanstack/react-query");
    const { roomMessagesQueryKey } =
      await import("@/features/rooms/room-queries");
    const { voiceSettingsQueryKey } =
      await import("@/features/voice-settings/voice-settings-queries");
    const queryClient = new QueryClient();
    queryClient.setQueryData(voiceSettingsQueryKey(target.tenantId), {
      keep_loaded_seconds: 900,
      language: "auto",
      silence_timeout_seconds: 0,
      speech_provider: "auto",
      tts_auto_read_reply: true,
      tts_coexist_policy: "yield_to_llm",
      tts_engine: "local",
      tts_show_read_button: true,
      tts_speed: 1,
      tts_volume: 100,
      use_gpu: true,
    });
    const messagesKey = roomMessagesQueryKey(target.tenantId, target.roomId);
    queryClient.setQueryData(messagesKey, {
      pageParams: [undefined],
      pages: [{ items: [] }],
    });

    let session: VoiceModeSession | undefined;
    const engine = createVoiceModeSessionEngine({
      bindings: new Map(),
      deps: () => ({
        hardware: null,
        queryClient,
        runtime: {
          client: {},
          composition: { kind: "plain" },
        } as unknown as TeamHubRuntime,
      }),
      publish: (next) => {
        session = next;
      },
      publishLevel: vi.fn(),
    });

    engine.start(target, prefix, { dictation: true, live: false });
    await vi.waitFor(() => expect(session?.state.status).toBe("listening"));

    // Terminal failure stops dictation reply playback from watching new replies.
    dictation.opened!.fail(new Error("Local ASR unavailable"));
    await vi.waitFor(() => expect(session?.state.status).toBe("error"));
    queryClient.setQueryData(messagesKey, {
      pageParams: [undefined],
      pages: [
        {
          items: [
            {
              attachments: [],
              author: {
                display_name: "Codex",
                id: "actor-codex",
                kind: "agent",
                tenant_id: target.tenantId,
              },
              created_at: new Date(Date.now() + 5_000).toISOString(),
              id: "msg-after-terminal-error",
              message_kind: "conversation",
              raw_message: "Reply after error",
              room_id: target.roomId,
              segments: [{ content: "Reply after error", type: "text" }],
              tenant_id: target.tenantId,
            },
          ],
        },
      ],
    });
    await Promise.resolve();
    await Promise.resolve();
    expect(dictation.speakReply).not.toHaveBeenCalled();

    // Dispose mid-closing must clear entered and closing flags so a subsequent
    // session starts cleanly without lingering closing=true.
    void engine.exit();
    expect(session?.closing).toBe(true);
    engine.dispose();

    engine.start(target, prefix, { dictation: true, live: false });
    expect(session?.closing).toBe(false);
    expect(session?.entered).toBe(true);
    await vi.waitFor(() => expect(session?.state.status).toBe("listening"));
    await engine.exit();
    expect(session).toBeUndefined();
  });
});
