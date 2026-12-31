// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";

import type { TeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type { TeamHubVoiceLiveRuntimeEvent } from "@/features/teamhub/teamhub-types";
import type { VoiceModeEvent } from "./voice-mode-controller";
import type { VoiceModeSession } from "./voice-mode-session";
import { createVoiceModeSessionEngine } from "./voice-mode-session-engine";

interface Opened {
  receive: (event: VoiceModeEvent) => void;
  runtime?: (event: TeamHubVoiceLiveRuntimeEvent) => void;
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
  stopMediaListeners: new Set<() => void>(),
  connection: {
    voiceSessionId: "live-session",
    active: vi.fn(() => true),
    send: vi.fn(),
    sendVisionFrame: vi.fn(async () => true),
    onStopMedia: vi.fn((listener: () => void) => {
      live.stopMediaListeners.add(listener);
      return () => {
        live.stopMediaListeners.delete(listener);
      };
    }),
    setSoundOff: vi.fn(),
    setMuted: vi.fn(async () => undefined),
    commit: async () => undefined,
    close: vi.fn(async () => {
      for (const listener of [...live.stopMediaListeners]) listener();
      live.stopMediaListeners.clear();
    }),
  },
}));
const screenShareMock = vi.hoisted(() => ({
  start: vi.fn(),
}));
vi.mock("./live/voice-live-screen", () => ({
  startVoiceLiveScreenShare: (options: unknown) =>
    screenShareMock.start(options),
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

function start(
  modes: {
    dictation: boolean;
    live: boolean;
    liveEngine?: "xai" | "openai" | "cascaded" | "polystrata";
  } = { dictation: true, live: true },
) {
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
  engine.start(target, prefix, modes);
  return { engine, session: () => session };
}

afterEach(() => {
  vi.clearAllMocks();
  live.failToOpen = false;
  live.opened = undefined;
  live.providerReady = true;
  live.stopMediaListeners.clear();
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
      thinking: false,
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

  it("keeps the continued draft, subtitles and Room send in sync on a silent timeout", async () => {
    const { engine, session } = start();
    await vi.waitFor(() => expect(session()?.state.status).toBe("listening"));
    live.opened!.receive({
      kind: "turn",
      id: "a",
      text: "Call",
      endOffsetMs: 2,
      continuationOf: null,
    });
    const second = {
      kind: "turn",
      id: "b",
      text: "tomorrow",
      endOffsetMs: 4,
      continuationOf: "a",
    } as const;
    live.opened!.receive(second);
    live.opened!.receive(second);
    expect(session()?.state.text).toBe("Call tomorrow");
    live.opened!.runtime!({
      type: "reply_done",
      turn_id: "b",
      text: "",
      code: "timeout_before_tool",
    });
    await vi.waitFor(() =>
      expect(sender.sendVoiceTurnToRoom).toHaveBeenCalledOnce(),
    );
    expect(sender.sendVoiceTurnToRoom).toHaveBeenCalledWith(
      expect.objectContaining({
        text: "Call tomorrow",
        voiceLiveTurn: { voice_session_id: "live-session", turn_id: "b" },
      }),
    );
    expect(session()?.live?.transcript.map((line) => line.text)).toEqual([
      "Call tomorrow",
      "My reply timed out. I didn't take any action.",
    ]);
    expect(session()?.live?.thinking).toBe(false);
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
        live: {
          soundOff: true,
          thinking: false,
          transcript: [],
          waking: false,
        },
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

  it("exposes live thinking while waiting for the first reply delta", async () => {
    const { engine, session } = start();
    await vi.waitFor(() => expect(session()?.state.status).toBe("listening"));
    expect(session()?.live?.thinking).toBe(false);

    live.opened!.receive({
      kind: "turn",
      id: "lt_1",
      text: "Check my schedule",
      endOffsetMs: 2,
    });
    expect(session()?.live?.thinking).toBe(true);

    live.opened!.runtime!({
      type: "reply_delta",
      turn_id: "lt_1",
      text: "Sure.",
    });
    expect(session()?.live?.thinking).toBe(false);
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

  it("enables screen sharing only for polystrata live and stops tracks on stop, fallback, exit, and dispose", async () => {
    const stopHandle = vi.fn();
    let capturedOptions:
      | {
          sendFrame: (jpeg: Uint8Array) => boolean | Promise<boolean> | void;
          onStateChange?: (active: boolean) => void;
        }
      | undefined;
    screenShareMock.start.mockImplementation(
      async (options: {
        sendFrame: (jpeg: Uint8Array) => boolean | Promise<boolean> | void;
        onStateChange?: (active: boolean) => void;
      }) => {
        capturedOptions = options;
        let active = true;
        options.onStateChange?.(true);
        return {
          get active() {
            return active;
          },
          stop: () => {
            if (!active) return;
            active = false;
            stopHandle();
            options.onStateChange?.(false);
          },
        };
      },
    );

    // Non-polystrata live engines do not advertise or start screen sharing.
    const xai = start({ dictation: true, live: true, liveEngine: "xai" });
    await vi.waitFor(() =>
      expect(xai.session()?.state.status).toBe("listening"),
    );
    expect(xai.session()?.live?.screenShareSupported).toBeUndefined();
    await xai.engine.setScreenSharing(true);
    expect(screenShareMock.start).not.toHaveBeenCalled();
    xai.engine.dispose();

    // PolyStrata live advertises screenShareSupported and forwards JPEG frames.
    const poly = start({
      dictation: true,
      live: true,
      liveEngine: "polystrata",
    });
    await vi.waitFor(() =>
      expect(poly.session()?.state.status).toBe("listening"),
    );
    expect(poly.session()?.live).toEqual(
      expect.objectContaining({
        screenShareSupported: true,
        screenSharing: false,
      }),
    );

    await poly.engine.setScreenSharing(true);
    expect(screenShareMock.start).toHaveBeenCalledTimes(1);
    expect(poly.session()?.live?.screenSharing).toBe(true);

    const frame = new Uint8Array([0xff, 0xd8, 0xff, 0xd9]);
    expect(await capturedOptions!.sendFrame(frame)).toBe(true);
    expect(live.connection.sendVisionFrame).toHaveBeenCalledWith(frame);

    // Falling back to dictation stops screen sharing immediately.
    live.opened!.fail(new Error("polystrata_disconnected"));
    await vi.waitFor(() => expect(dictation.open).toHaveBeenCalledOnce());
    expect(stopHandle).toHaveBeenCalledTimes(1);
    expect(capturedOptions!.sendFrame(frame)).toBe(false);
    expect(poly.session()?.live).toBeUndefined();
    poly.engine.dispose();

    // Exiting Voice Mode stops screen sharing synchronously before shutdown completes.
    const polyExit = start({
      dictation: true,
      live: true,
      liveEngine: "polystrata",
    });
    await vi.waitFor(() =>
      expect(polyExit.session()?.state.status).toBe("listening"),
    );
    await polyExit.engine.setScreenSharing(true);
    expect(polyExit.session()?.live?.screenSharing).toBe(true);
    const exiting = polyExit.engine.exit();
    expect(stopHandle).toHaveBeenCalledTimes(2);
    await exiting;

    // Disposing while an OS picker is still pending immediately stops the late stream.
    let resolvePicker!: (share: { active: boolean; stop: () => void }) => void;
    const lateStop = vi.fn();
    screenShareMock.start.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolvePicker = resolve;
        }),
    );
    const polyDispose = start({
      dictation: true,
      live: true,
      liveEngine: "polystrata",
    });
    await vi.waitFor(() =>
      expect(polyDispose.session()?.state.status).toBe("listening"),
    );
    const pendingShare = polyDispose.engine.setScreenSharing(true);
    polyDispose.engine.dispose();
    resolvePicker({ active: true, stop: lateStop });
    await pendingShare;
    expect(lateStop).toHaveBeenCalledTimes(1);
  });

  it("treats cross-realm NotAllowedError and AbortError picker cancellations silently while rethrowing other capture errors", async () => {
    const poly = start({
      dictation: true,
      live: true,
      liveEngine: "polystrata",
    });
    await vi.waitFor(() =>
      expect(poly.session()?.state.status).toBe("listening"),
    );

    screenShareMock.start.mockRejectedValueOnce({
      name: "NotAllowedError",
      message: "Permission denied",
    });
    await expect(poly.engine.setScreenSharing(true)).resolves.toBeUndefined();
    expect(poly.session()?.live?.screenSharing).toBe(false);

    screenShareMock.start.mockRejectedValueOnce({
      name: "AbortError",
      message: "User cancelled",
    });
    await expect(poly.engine.setScreenSharing(true)).resolves.toBeUndefined();
    expect(poly.session()?.live?.screenSharing).toBe(false);

    const unreadable = {
      name: "NotReadableError",
      message: "Could not start video source",
    };
    screenShareMock.start.mockRejectedValueOnce(unreadable);
    await expect(poly.engine.setScreenSharing(true)).rejects.toBe(unreadable);
    expect(poly.session()?.live?.screenSharing).toBe(false);

    poly.engine.dispose();
  });
});
