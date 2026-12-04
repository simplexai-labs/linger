// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { createHttpTeamHubClient } from "@/features/teamhub/teamhub-client";
import {
  TeamHubTestServer,
  type TestRouteHandler,
} from "@/test/teamhub-test-server";
import {
  openVoiceLive,
  voiceLiveReplyTrack,
  voiceLiveTopic,
} from "./voice-live-transport";

type Listener = (...args: unknown[]) => void;

const media = vi.hoisted(() => ({
  room: undefined as
    | undefined
    | {
        listeners: Map<string, Listener>;
        remoteParticipants: Map<string, unknown>;
      },
  mute: vi.fn(async () => undefined),
  unmute: vi.fn(async () => undefined),
  stop: vi.fn(),
  publishData: vi.fn(async () => undefined),
  micStats: vi.fn(async (): Promise<unknown> => undefined),
  disconnect: vi.fn(async () => undefined),
  present: [] as Array<{
    identity: string;
    trackPublications: Map<string, unknown>;
    isAgent?: boolean;
    attributes?: Record<string, string>;
  }>,
}));
vi.mock("livekit-client", () => ({
  RoomEvent: {
    ActiveSpeakersChanged: "active-speakers",
    AudioPlaybackStatusChanged: "audio-playback-status-changed",
    TrackPublished: "published",
    TrackSubscribed: "subscribed",
    DataReceived: "data",
    Disconnected: "disconnected",
    MediaDevicesError: "media-error",
    ParticipantDisconnected: "left",
    ParticipantAttributesChanged: "attributes",
  },
  Track: { Source: { Microphone: "microphone" } },
  createLocalAudioTrack: async () => ({
    mute: media.mute,
    unmute: media.unmute,
    stop: media.stop,
    mediaStreamTrack: new EventTarget(),
    getRTCStatsReport: media.micStats,
  }),
  Room: class {
    canPlaybackAudio = true;
    startAudio = vi.fn(async () => {
      this.canPlaybackAudio = true;
    });
    listeners = new Map<string, Listener>();
    remoteParticipants = new Map(
      media.present.map((participant) => [participant.identity, participant]),
    );
    localParticipant = {
      publishTrack: async () => ({ trackSid: "mic" }),
      unpublishTrack: async () => undefined,
      publishData: media.publishData,
    };
    constructor() {
      media.room = this;
    }
    on(name: string, listener: Listener) {
      this.listeners.set(name, listener);
    }
    async connect() {}
    disconnect = media.disconnect;
  },
}));

const publication = (trackName: string) => ({
  trackName,
  setSubscribed: vi.fn(),
});
const participant = (identity: string, ...publications: unknown[]) => ({
  identity,
  trackPublications: new Map(
    publications.map((item, index) => [`track-${index}`, item]),
  ),
});
const emit = (name: string, ...args: unknown[]) =>
  media.room!.listeners.get(name)!(...args);
const packet = (event: unknown) =>
  new TextEncoder().encode(JSON.stringify(event));

function fixture() {
  const routes = {
    createVoiceSession: vi.fn<TestRouteHandler>(() => ({
      id: "live-session",
      purpose: "chat_live",
    })),
    createVoiceSessionCredential: vi.fn<TestRouteHandler>(() => ({
      endpoint: "ws://fixture",
      credential: "fixture-only",
      generation: 1,
    })),
    getVoiceSession: vi.fn<TestRouteHandler>(() => ({
      id: "live-session",
      purpose: "chat_live",
      input_ready_generation: 1,
    })),
    closeVoiceSession: vi.fn<TestRouteHandler>(() => undefined),
  };
  const server = new TeamHubTestServer()
    .on("POST", "/v0/rooms/{roomId}/voice-sessions", routes.createVoiceSession)
    .on(
      "POST",
      "/v0/voice-sessions/{voiceSessionId}/connection-credentials",
      routes.createVoiceSessionCredential,
    )
    .on("GET", "/v0/voice-sessions/{voiceSessionId}", routes.getVoiceSession)
    .on(
      "DELETE",
      "/v0/voice-sessions/{voiceSessionId}",
      routes.closeVoiceSession,
    );
  const client = createHttpTeamHubClient({
    fetchRequest: server.fetch,
    onAuthenticationRequired: () => undefined,
  });
  const release = vi.fn(async () => undefined);
  const abort = new AbortController();
  const options = {
    client,
    roomId: "agent-room",
    acquireMicrophone: vi.fn(async () => release),
    receive: vi.fn(),
    runtime: vi.fn(),
    fail: vi.fn(),
    level: vi.fn(),
    microphone: vi.fn(),
    soundOff: false,
    signal: abort.signal,
  };
  return { abort, options, release, routes, server };
}

beforeEach(() => {
  vi.clearAllMocks();
  media.present = [];
  vi.stubGlobal("AudioContext", undefined);
});
afterEach(() => {
  vi.unstubAllGlobals();
  document.body.replaceChildren();
});

describe("live Voice Mode transport", () => {
  it("starts listening on the runtime readiness attribute without waiting for TeamHub", async () => {
    media.present = [
      {
        ...participant("agent-runtime"),
        isAgent: true,
        attributes: { "linger.voice_ready_generation": "1" },
      },
    ];
    const f = fixture();
    f.routes.getVoiceSession.mockReturnValue(new Promise(() => {}));
    await openVoiceLive(f.options);
    // A readiness read would reach the server within one task.
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(
      f.server.requestsTo("GET", "/v0/voice-sessions/{voiceSessionId}"),
    ).toEqual([]);
  });

  it("reports the live model as waking up until the runtime's provider opens", async () => {
    const runtime = {
      ...participant("agent-runtime"),
      isAgent: true,
      attributes: {
        "linger.voice_ready_generation": "1",
        "linger.voice_provider_ready": "0",
      } as Record<string, string>,
    };
    media.present = [runtime];
    const f = fixture();
    const providerReady = vi.fn();
    await openVoiceLive({ ...f.options, providerReady });
    expect(providerReady.mock.calls).toEqual([[false]]);

    runtime.attributes = {
      ...runtime.attributes,
      "linger.voice_provider_ready": "1",
    };
    emit("attributes");
    emit("attributes");
    // A provider reconnect wakes it up again.
    runtime.attributes = {
      ...runtime.attributes,
      "linger.voice_provider_ready": "0",
    };
    emit("attributes");
    expect(providerReady.mock.calls).toEqual([[false], [true], [false]]);
  });

  it("reports nothing about the provider until it sees the runtime", async () => {
    // TeamHub says the call listens before the runtime's attributes arrive.
    const f = fixture();
    const providerReady = vi.fn();
    await openVoiceLive({ ...f.options, providerReady });
    expect(providerReady).not.toHaveBeenCalled();
    media.room!.remoteParticipants.set("agent-runtime", {
      ...participant("agent-runtime"),
      isAgent: true,
      attributes: {
        "linger.voice_ready_generation": "1",
        "linger.voice_provider_ready": "0",
      },
    });
    emit("attributes");
    // Waking up from the start, never a Listening that flips back.
    expect(providerReady.mock.calls).toEqual([[false]]);
  });

  it("takes a runtime that never reports its provider as connected", async () => {
    media.present = [
      {
        ...participant("agent-runtime"),
        isAgent: true,
        attributes: { "linger.voice_ready_generation": "1" },
      },
    ];
    const f = fixture();
    const providerReady = vi.fn();
    await openVoiceLive({ ...f.options, providerReady });
    expect(providerReady.mock.calls).toEqual([[true]]);
  });

  it("opens a chat_live session and subscribes only to the runtime's live reply", async () => {
    const early = publication(voiceLiveReplyTrack);
    const otherTrack = publication("linger-other");
    const ownReply = publication(voiceLiveReplyTrack);
    media.present = [
      participant("agent-runtime", early, otherTrack),
      participant("publisher-live-session", ownReply),
    ];
    const f = fixture();
    await openVoiceLive(f.options);
    expect(f.routes.createVoiceSession).toHaveBeenCalledWith(
      expect.objectContaining({
        params: { roomId: "agent-room" },
        body: { purpose: "chat_live" },
      }),
    );
    expect(early.setSubscribed).toHaveBeenCalledWith(true);
    expect(otherTrack.setSubscribed).not.toHaveBeenCalled();
    expect(ownReply.setSubscribed).not.toHaveBeenCalled();

    const late = publication(voiceLiveReplyTrack);
    emit("published", late, participant("agent-runtime"));
    expect(late.setSubscribed).toHaveBeenCalledWith(true);
  });

  it("plays the reply in a page audio element; sound off never mutes the microphone", async () => {
    const f = fixture();
    const audible = vi.fn();
    const connection = await openVoiceLive({ ...f.options, audible });
    const attach = vi.fn();
    emit(
      "subscribed",
      { attach, mediaStreamTrack: new EventTarget() },
      publication(voiceLiveReplyTrack),
      participant("agent-runtime"),
    );
    const audio = document.body.querySelector("audio")!;
    expect(attach).toHaveBeenCalledWith(audio);
    expect(audio.muted).toBe(false);

    // Audibility tracks LiveKit active speakers without opening a remote AudioContext.
    emit("active-speakers", [participant("publisher-live-session")]);
    expect(audible).not.toHaveBeenCalled();
    emit("active-speakers", [participant("agent-runtime")]);
    emit("active-speakers", [participant("agent-runtime")]);
    expect(audible).toHaveBeenCalledOnce();
    emit("active-speakers", []);
    emit("active-speakers", [participant("agent-runtime")]);
    expect(audible).toHaveBeenCalledTimes(2);

    connection.setSoundOff(true);
    expect(audio.muted).toBe(true);
    expect(media.mute).not.toHaveBeenCalled();

    connection.setSoundOff(false);
    await connection.setMuted!(true);
    expect(media.mute).toHaveBeenCalledOnce();
    expect(audio.muted).toBe(false);

    await connection.close();
    // Exit stops playback at once and closes the live session.
    expect(document.body.querySelector("audio")).toBeNull();
    expect(media.stop).toHaveBeenCalled();
    expect(f.routes.closeVoiceSession).toHaveBeenCalledOnce();
    expect(f.release).toHaveBeenCalledOnce();
  });

  it("turns runtime data packets into transcripts and runtime events", async () => {
    const f = fixture();
    const connection = await openVoiceLive(f.options);
    const runtime = participant("agent-runtime");
    emit(
      "data",
      packet({ type: "user_partial", text: "Weather" }),
      runtime,
      undefined,
      voiceLiveTopic,
    );
    emit(
      "data",
      packet({ type: "user_turn", turn_id: "lt_1", text: "Weather today" }),
      runtime,
      undefined,
      voiceLiveTopic,
    );
    emit(
      "data",
      packet({ type: "reply_delta", turn_id: "lt_1", text: "Sunny" }),
      runtime,
      undefined,
      voiceLiveTopic,
    );
    // Never from the browser's own identity or another topic.
    emit(
      "data",
      packet({ type: "user_turn", turn_id: "lt_x", text: "Forged" }),
      participant("publisher-live-session"),
      undefined,
      voiceLiveTopic,
    );
    emit(
      "data",
      packet({ type: "user_turn", turn_id: "lt_y", text: "Other" }),
      runtime,
      undefined,
      "other",
    );
    const [[partial], [turn]] = f.options.receive.mock.calls as [
      [{ endOffsetMs: number }],
      [{ endOffsetMs: number }],
    ];
    expect(partial).toEqual(
      expect.objectContaining({ kind: "partial", text: "Weather" }),
    );
    expect(turn).toEqual(
      expect.objectContaining({
        kind: "turn",
        id: "lt_1",
        text: "Weather today",
      }),
    );
    // A later partial never hides behind the finished turn.
    expect(turn.endOffsetMs).toBeGreaterThan(partial.endOffsetMs);
    expect(f.options.receive).toHaveBeenCalledTimes(2);
    // Partials also reach the arbiter, which shows them.
    expect(f.options.runtime.mock.calls).toEqual([
      [{ type: "user_partial", text: "Weather" }],
      [{ type: "reply_delta", turn_id: "lt_1", text: "Sunny" }],
    ]);

    connection.send({ type: "tool_result", call_id: "c1", text: "{}" });
    const [[data, options]] = media.publishData.mock.calls as unknown as [
      [Uint8Array, unknown],
    ];
    expect(JSON.parse(new TextDecoder().decode(data))).toEqual({
      type: "tool_result",
      call_id: "c1",
      text: "{}",
    });
    expect(options).toEqual({ reliable: true, topic: voiceLiveTopic });

    emit(
      "data",
      packet({ type: "session_failure", code: "provider_idle" }),
      runtime,
      undefined,
      voiceLiveTopic,
    );
    expect(f.options.fail).toHaveBeenCalledOnce();
  });

  it("keeps waiting while TeamHub has not yet seen a slow publisher join", async () => {
    const f = fixture();
    f.routes.getVoiceSession
      .mockReturnValueOnce({
        id: "live-session",
        purpose: "chat_live",
        input_ready_generation: 0,
        last_failure_code: "publisher_absent",
      })
      .mockReturnValue({
        id: "live-session",
        purpose: "chat_live",
        input_ready_generation: 1,
      });
    await openVoiceLive(f.options);
    expect(
      f.server.requestsTo("GET", "/v0/voice-sessions/{voiceSessionId}"),
    ).toHaveLength(2);
    expect(f.routes.closeVoiceSession).not.toHaveBeenCalled();
  });

  it("fails, cleaning up, when the server is not live-ready in time", async () => {
    vi.useFakeTimers();
    const f = fixture();
    f.routes.getVoiceSession.mockReturnValue({
      id: "live-session",
      purpose: "chat_live",
      input_ready_generation: 0,
    });
    const opening = openVoiceLive(f.options).catch((error: unknown) => error);
    await vi.advanceTimersByTimeAsync(15_500);
    expect(await opening).toEqual(
      expect.objectContaining({
        message: expect.stringContaining("did not become ready"),
      }),
    );
    expect(f.routes.closeVoiceSession).toHaveBeenCalledOnce();
    expect(f.release).toHaveBeenCalledOnce();
    vi.useRealTimers();
  });

  it("reports reply audio stats as deltas and skips a failed reading", async () => {
    vi.useFakeTimers();
    const f = fixture();
    const connection = await openVoiceLive(f.options);
    const replyStats = vi.fn();
    emit(
      "subscribed",
      {
        attach: vi.fn(),
        mediaStreamTrack: new EventTarget(),
        getRTCStatsReport: replyStats,
      },
      publication(voiceLiveReplyTrack),
      participant("agent-runtime"),
    );
    const inbound = (stats: Record<string, number>) =>
      new Map([["in", { type: "inbound-rtp", kind: "audio", ...stats }]]);
    const outbound = (packetsSent: number) =>
      new Map([["out", { type: "outbound-rtp", kind: "audio", packetsSent }]]);
    const reports = () =>
      media.publishData.mock.calls.map(
        (call) =>
          JSON.parse(
            new TextDecoder().decode((call as unknown[])[0] as Uint8Array),
          ) as unknown,
      );

    replyStats.mockResolvedValueOnce(
      inbound({
        concealedSamples: 100,
        jitterBufferDelay: 2,
        jitterBufferEmittedCount: 100,
        packetsLost: 1,
      }),
    );
    media.micStats.mockResolvedValueOnce(outbound(500));
    await vi.advanceTimersByTimeAsync(10_000);
    replyStats.mockRejectedValueOnce(new Error("stats unavailable"));
    await vi.advanceTimersByTimeAsync(10_000);
    replyStats.mockResolvedValueOnce(
      inbound({
        concealedSamples: 160,
        jitterBufferDelay: 3,
        jitterBufferEmittedCount: 200,
        packetsLost: 1,
      }),
    );
    media.micStats.mockResolvedValueOnce(outbound(1_000));
    await vi.advanceTimersByTimeAsync(10_000);
    expect(reports()).toEqual([
      {
        type: "audio_stats",
        audio: {
          interval_ms: 10_000,
          concealed_samples: 100,
          jitter_buffer_delay_ms: 20,
          packets_lost: 1,
          packets_sent: 500,
        },
      },
      {
        type: "audio_stats",
        audio: {
          interval_ms: 20_000,
          concealed_samples: 60,
          jitter_buffer_delay_ms: 10,
          packets_lost: 0,
          packets_sent: 500,
        },
      },
    ]);

    // A resubscribed reply track counts from zero; the microphone keeps going.
    const resubscribedStats = vi.fn();
    emit(
      "subscribed",
      {
        attach: vi.fn(),
        mediaStreamTrack: new EventTarget(),
        getRTCStatsReport: resubscribedStats,
      },
      publication(voiceLiveReplyTrack),
      participant("agent-runtime"),
    );
    resubscribedStats.mockResolvedValueOnce(inbound({ concealedSamples: 200 }));
    media.micStats.mockResolvedValueOnce(outbound(1_400));
    await vi.advanceTimersByTimeAsync(10_000);
    expect(reports().at(-1)).toEqual({
      type: "audio_stats",
      audio: { interval_ms: 10_000, concealed_samples: 200, packets_sent: 400 },
    });

    await connection.close();
    await vi.advanceTimersByTimeAsync(10_000);
    expect(media.publishData).toHaveBeenCalledTimes(3);
    vi.useRealTimers();
  });

  it("detects browser autoplay block, handles startAudio/play rejection, and only unlocks once playback succeeds", async () => {
    const f = fixture();
    const onAudioPlaybackChanged = vi.fn();
    const connection = await openVoiceLive({
      ...f.options,
      onAudioPlaybackChanged,
    });

    const room = media.room as unknown as {
      canPlaybackAudio: boolean;
      startAudio: ReturnType<typeof vi.fn>;
    };
    room.canPlaybackAudio = false;
    emit("audio-playback-status-changed");
    expect(onAudioPlaybackChanged).toHaveBeenLastCalledWith(true);

    // A failing startAudio() must not reject unhandled or clear blocked state.
    room.startAudio.mockRejectedValueOnce(new Error("still blocked"));
    await expect(connection.unlockAudio()).resolves.toBeUndefined();
    expect(onAudioPlaybackChanged).toHaveBeenLastCalledWith(true);

    // Succeeding startAudio() clears the blocked state when no audio element blocks play().
    await connection.unlockAudio();
    expect(room.startAudio).toHaveBeenCalledTimes(2);
    expect(onAudioPlaybackChanged).toHaveBeenLastCalledWith(false);

    const notAllowed = new Error("user gesture required");
    notAllowed.name = "NotAllowedError";
    const playSpy = vi
      .spyOn(HTMLMediaElement.prototype, "play")
      .mockRejectedValueOnce(notAllowed)
      .mockRejectedValueOnce(notAllowed)
      .mockResolvedValueOnce(undefined);
    try {
      emit(
        "subscribed",
        {
          attach: vi.fn(),
          mediaStreamTrack: new EventTarget(),
        },
        publication(voiceLiveReplyTrack),
        participant("agent-runtime"),
      );
      await Promise.resolve();
      await Promise.resolve();
      expect(onAudioPlaybackChanged).toHaveBeenLastCalledWith(true);

      // If audio.play() fails again during unlockAudio(), stay blocked.
      await connection.unlockAudio();
      expect(onAudioPlaybackChanged).toHaveBeenLastCalledWith(true);

      // Once audio.play() succeeds, clear the blocked state.
      await connection.unlockAudio();
      expect(onAudioPlaybackChanged).toHaveBeenLastCalledWith(false);
    } finally {
      playSpy.mockRestore();
    }
    await connection.close();
  });

  it("classifies xAI runtime 401/403/429 and 503 provider failures without rewriting TeamHub 4xx or membership_revoked", async () => {
    const { TeamHubError } = await import("@/features/teamhub/teamhub-error");
    const { VoiceModeFailureError } = await import("../voice-mode-errors");
    const { classifyLiveVoiceFailureCode } =
      await import("./voice-live-transport");

    expect(classifyLiveVoiceFailureCode("live_http_401")).toBe(
      "live_auth_failed",
    );
    expect(classifyLiveVoiceFailureCode("live_http_403")).toBe(
      "live_auth_failed",
    );
    expect(classifyLiveVoiceFailureCode("live_http_429")).toBe(
      "live_quota_exceeded",
    );

    // TeamHub 503 VOICE_MEDIA_UNAVAILABLE normalizes to live_unavailable.
    const f503 = fixture();
    f503.routes.createVoiceSession.mockImplementationOnce(
      () =>
        new Response(
          JSON.stringify({
            error: {
              code: "VOICE_MEDIA_UNAVAILABLE",
              message: "Voice media provider is temporarily unavailable",
            },
          }),
          { status: 503, headers: { "content-type": "application/json" } },
        ),
    );
    const err503 = await openVoiceLive(f503.options).catch((c: unknown) => c);
    expect(err503).toBeInstanceOf(VoiceModeFailureError);
    expect((err503 as InstanceType<typeof VoiceModeFailureError>).code).toBe(
      "live_unavailable",
    );

    // TeamHub 401/403/404/409 responses stay TeamHubError with TeamHub's own wording.
    for (const [status, code, message] of [
      [401, "UNAUTHORIZED", "Session expired"],
      [403, "FORBIDDEN", "Not a Room member"],
      [404, "NOT_FOUND", "Voice media resource was not found"],
      [409, "LIVE_SESSION_ACTIVE", "Live is already active in this Room"],
      [409, "LIVE_UNAVAILABLE", "Live requires an active Room Agent"],
    ] as const) {
      const f = fixture();
      f.routes.createVoiceSession.mockImplementationOnce(
        () =>
          new Response(JSON.stringify({ error: { code, message } }), {
            status,
            headers: { "content-type": "application/json" },
          }),
      );
      const err = await openVoiceLive(f.options).catch((c: unknown) => c);
      expect(err).toBeInstanceOf(TeamHubError);
      expect(err).not.toBeInstanceOf(VoiceModeFailureError);
      expect((err as InstanceType<typeof TeamHubError>).code).toBe(code);
    }

    // Runtime readiness failure live_http_401 maps to live_auth_failed.
    const fAuth = fixture();
    fAuth.routes.getVoiceSession.mockReturnValue({
      id: "live-session",
      purpose: "chat_live",
      input_ready_generation: 0,
      last_failure_code: "live_http_401",
    });
    const errAuth = await openVoiceLive(fAuth.options).catch((c: unknown) => c);
    expect(errAuth).toBeInstanceOf(VoiceModeFailureError);
    expect((errAuth as InstanceType<typeof VoiceModeFailureError>).code).toBe(
      "live_auth_failed",
    );

    // TeamHub membership_revoked must not become an xAI recovery error.
    const fRevoked = fixture();
    fRevoked.routes.getVoiceSession.mockReturnValue({
      id: "live-session",
      purpose: "chat_live",
      input_ready_generation: 0,
      last_failure_code: "membership_revoked",
    });
    const errRevoked = await openVoiceLive(fRevoked.options).catch(
      (c: unknown) => c,
    );
    expect(errRevoked).toBeInstanceOf(Error);
    expect(errRevoked).not.toBeInstanceOf(VoiceModeFailureError);
  });
});
