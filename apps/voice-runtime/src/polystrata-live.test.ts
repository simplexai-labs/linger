import type { IncomingMessage } from "node:http";
import type { AddressInfo } from "node:net";

import { afterEach, describe, expect, it } from "vitest";
import { WebSocketServer, type WebSocket } from "ws";

import {
  LiveSessionError,
  type LiveEvent,
  type LiveSetup,
} from "./live-session.js";
import { PolystrataLiveSession } from "./polystrata-live.js";

interface ReceivedFrame {
  readonly isBinary: boolean;
  readonly data: Buffer;
}

interface MockPolystrataServer {
  readonly url: string;
  readonly received: ReceivedFrame[];
  readonly requests: IncomingMessage[];
  waitForConnection(): Promise<WebSocket>;
  waitForFrames(count: number): Promise<void>;
  close(): Promise<void>;
}

const baseSetup: LiveSetup = {
  instructions: "You are Linger on PolyStrata.",
  tools: [
    {
      name: "list_calendar",
      description: "Read upcoming events",
      parameters: { type: "object", properties: {} },
    },
  ],
  history: [
    { role: "user", text: "Earlier question" },
    { role: "assistant", text: "Earlier answer" },
  ],
  liveEngine: "polystrata",
};

function makeDownlinkAudioFrame(
  unitIndex: number,
  seq: number,
  samples: readonly number[],
): Buffer {
  const buf = Buffer.alloc(9 + samples.length * 2);
  buf[0] = 0x11;
  buf.writeUInt32LE(unitIndex, 1);
  buf.writeUInt32LE(seq, 5);
  for (let i = 0; i < samples.length; i += 1) {
    buf.writeInt16LE(samples[i]!, 9 + i * 2);
  }
  return buf;
}

async function syncWithClient(socket: WebSocket): Promise<void> {
  await new Promise<void>((resolve) => {
    socket.once("pong", () => resolve());
    socket.ping();
  });
}

async function startMockServer(options?: {
  autoReady?: boolean;
  readyPayload?: Record<string, unknown>;
  onConnection?: (socket: WebSocket) => void;
  onStart?: (socket: WebSocket, msg: Record<string, unknown>) => void;
}): Promise<MockPolystrataServer> {
  const autoReady = options?.autoReady ?? true;
  const received: ReceivedFrame[] = [];
  const requests: IncomingMessage[] = [];
  const frameWaiters: Array<() => void> = [];
  let activeSocket: WebSocket | undefined;
  let resolveConnection: ((socket: WebSocket) => void) | undefined;
  const connectionPromise = new Promise<WebSocket>((resolve) => {
    resolveConnection = resolve;
  });

  const server = new WebSocketServer({ host: "127.0.0.1", port: 0 });
  await new Promise<void>((resolve) => server.once("listening", resolve));
  const address = server.address() as AddressInfo;

  server.on("connection", (socket, request) => {
    activeSocket = socket;
    requests.push(request);
    resolveConnection?.(socket);
    options?.onConnection?.(socket);
    socket.on("message", (raw, isBinary) => {
      const data = Buffer.isBuffer(raw)
        ? raw
        : Array.isArray(raw)
          ? Buffer.concat(raw)
          : Buffer.from(raw);
      received.push({ isBinary, data });
      if (!isBinary) {
        try {
          const msg = JSON.parse(data.toString("utf8")) as Record<
            string,
            unknown
          >;
          if (msg.type === "session.start") {
            if (options?.onStart) options.onStart(socket, msg);
            else if (autoReady) {
              socket.send(
                JSON.stringify({
                  type: "session.ready",
                  ...options?.readyPayload,
                }),
              );
            }
          }
        } catch {
          /* ignore malformed frames in mock */
        }
      }
      for (const wake of frameWaiters.splice(0)) wake();
    });
  });

  return {
    url: `ws://127.0.0.1:${address.port}/v1/realtime`,
    received,
    requests,
    waitForConnection: () =>
      activeSocket ? Promise.resolve(activeSocket) : connectionPromise,
    waitForFrames: async (count: number) => {
      while (received.length < count) {
        await new Promise<void>((resolve) => frameWaiters.push(resolve));
      }
    },
    close: async () => {
      for (const client of server.clients) client.terminate();
      await new Promise<void>((resolve) => server.close(() => resolve()));
    },
  };
}

function createEventCollector(session: PolystrataLiveSession) {
  const events: LiveEvent[] = [];
  const waiters: Array<() => void> = [];
  let done = false;
  let error: unknown;

  const task = (async () => {
    try {
      for await (const event of session.events()) {
        events.push(event);
        for (const wake of waiters.splice(0)) wake();
      }
    } catch (caught) {
      error = caught;
    } finally {
      done = true;
      for (const wake of waiters.splice(0)) wake();
    }
  })();

  return {
    events,
    get error() {
      return error;
    },
    waitForCount: async (count: number) => {
      while (events.length < count && !done) {
        await new Promise<void>((resolve) => waiters.push(resolve));
      }
      expect(events.length).toBeGreaterThanOrEqual(count);
    },
    waitDone: () => task,
  };
}

const servers: MockPolystrataServer[] = [];

afterEach(async () => {
  for (const server of servers.splice(0)) {
    await server.close();
  }
});

describe("PolystrataLiveSession", () => {
  it("sends session.start with omni config, bearer auth, no forged Origin, and history summary", async () => {
    const server = await startMockServer();
    servers.push(server);

    const session = await PolystrataLiveSession.open({
      url: server.url,
      apiKey: "ps-token-123",
      setup: baseSetup,
    });

    await server.waitForFrames(1);
    expect(server.requests[0]?.headers.authorization).toBe(
      "Bearer ps-token-123",
    );
    expect(server.requests[0]?.headers.origin).toBeUndefined();

    const startMsg = JSON.parse(
      server.received[0]!.data.toString("utf8"),
    ) as Record<string, unknown>;
    expect(startMsg).toMatchObject({
      type: "session.start",
      input_mode: "omni",
      enable_thinking: false,
      kv_slide_enabled: true,
      vision_dedup: true,
      async_acoustic: true,
      tools: [
        {
          type: "function",
          name: "list_calendar",
          description: "Read upcoming events",
          parameters: { type: "object", properties: {} },
        },
      ],
    });
    expect(String(startMsg.system_prompt)).toContain(
      "You are Linger on PolyStrata.",
    );
    expect(String(startMsg.system_prompt)).toContain("User: Earlier question");
    expect(String(startMsg.system_prompt)).toContain(
      "Assistant: Earlier answer",
    );

    const collector = createEventCollector(session);
    await session.close();
    await collector.waitDone();
    expect(collector.error).toBeUndefined();

    await server.waitForFrames(2);
    expect(JSON.parse(server.received[1]!.data.toString("utf8"))).toEqual({
      type: "session.close",
    });
  });

  it("throws a transient timeout error when session.ready never arrives", async () => {
    const server = await startMockServer({ autoReady: false });
    servers.push(server);

    await expect(
      PolystrataLiveSession.open({
        url: server.url,
        setup: baseSetup,
        sessionTimeoutMs: 60,
      }),
    ).rejects.toMatchObject({
      name: "LiveSessionError",
      code: "polystrata_session_timeout",
      transient: true,
    });
  });

  it("streams 0x01 PCM16 uplink with zero resampling, emits shared_vad speech_started, and respects mute", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const collector = createEventCollector(session);

    const pcm24k = new Int16Array(480).fill(500);
    const pcm16k = new Int16Array([100, -200, 300, -400]);
    session.appendAudio(pcm24k, {
      pcm16k,
      vadActivities: [{ speech: true, throughSample: 320, levelDb: -20 }],
    });
    // Second VAD frame on the same open user turn must not emit a duplicate speech_started.
    session.appendAudio(pcm24k, {
      pcm16k: new Int16Array([50, 60]),
      vadActivities: [{ speech: true, throughSample: 640, levelDb: -20 }],
    });
    session.mute();
    session.appendAudio(pcm24k, {
      pcm16k: new Int16Array([70, 80]),
      vadActivities: [{ speech: true, throughSample: 960, levelDb: -20 }],
    });
    session.unmute();
    // Without meta.pcm16k, falls back to downsampling 24 kHz -> 16 kHz cleanly.
    session.appendAudio(new Int16Array(30).fill(1000));

    await server.waitForFrames(4);
    expect(server.received[1]!.isBinary).toBe(true);
    expect(server.received[1]!.data[0]).toBe(0x01);
    const alignedEcho = new Uint8Array(server.received[1]!.data.subarray(1));
    const echoed = new Int16Array(
      alignedEcho.buffer,
      alignedEcho.byteOffset,
      4,
    );
    expect(Array.from(echoed)).toEqual([100, -200, 300, -400]);

    // Fallback resampled frame has 20 samples (30 * 2 / 3) * 2 bytes + 1 tag byte.
    expect(server.received[3]!.isBinary).toBe(true);
    expect(server.received[3]!.data[0]).toBe(0x01);
    expect(server.received[3]!.data.byteLength).toBe(1 + 20 * 2);

    await collector.waitForCount(1);
    expect(collector.events).toEqual([
      { type: "speech_started", itemId: "ps-turn-1", source: "shared_vad" },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("validates and sends 0x02 JPEG uplink video frames", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });

    // Invalid frames are dropped silently.
    session.appendVideoFrame(new Uint8Array([0xff, 0xd8, 0xff])); // < 4 bytes
    session.appendVideoFrame(new Uint8Array([0x89, 0x50, 0x4e, 0x47])); // PNG
    const oversized = new Uint8Array(128 * 1024 + 1);
    oversized[0] = 0xff;
    oversized[1] = 0xd8;
    session.appendVideoFrame(oversized);

    const validJpeg = new Uint8Array([0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10]);
    session.appendVideoFrame(validJpeg, { width: 640, height: 360 });

    await server.waitForFrames(2);
    expect(server.received[1]!.isBinary).toBe(true);
    expect(server.received[1]!.data[0]).toBe(0x02);
    expect(Array.from(server.received[1]!.data.subarray(1))).toEqual(
      Array.from(validJpeg),
    );

    await session.close();
  });

  it("anchors user turn before reply, filters think channel, and holds audio_done until trailing 0x11 after turn.eos", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // User speaks first (opens ps-turn-1).
    session.appendAudio(new Int16Array(480), {
      pcm16k: new Int16Array(320),
      vadActivities: [{ speech: true, throughSample: 320, levelDb: -18 }],
    });

    // Think channel must be ignored and must not open a reply prematurely.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "think",
        text: "internal reasoning",
      }),
    );
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "Hello there!",
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tts.codes",
        unit_index: 1,
        codes: [11, 22],
        eos: false,
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 1,
        seq: 0,
        sample_rate: 24_000,
        channels: 1,
        samples: 3,
        eos: false,
      }),
    );
    socket.send(makeDownlinkAudioFrame(1, 0, [1000, -1000, 2000]));

    // With async_acoustic: true, turn.eos and queued unit.state can arrive BEFORE
    // the final tts.audio { eos: true } and its paired 0x11 binary chunk!
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 1,
        action: "listen",
        acoustic_queued: 1,
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 1,
        seq: 1,
        sample_rate: 24_000,
        channels: 1,
        samples: 2,
        eos: true,
      }),
    );

    await collector.waitForCount(6);
    expect(collector.events.map((e) => e.type)).toEqual([
      "speech_started",
      "transcript_completed",
      "response_started",
      "text_delta",
      "audio_started",
      "audio_delta",
    ]);

    // Now the final paired 0x11 chunk arrives; it must emit audio_delta BEFORE audio_done + response_finished.
    socket.send(makeDownlinkAudioFrame(1, 1, [3000, -3000]));
    await collector.waitForCount(9);

    expect(collector.events.map((e) => e.type)).toEqual([
      "speech_started",
      "transcript_completed",
      "response_started",
      "text_delta",
      "audio_started",
      "audio_delta",
      "audio_delta",
      "audio_done",
      "response_finished",
    ]);
    expect(collector.events[1]).toEqual({
      type: "transcript_completed",
      itemId: "ps-turn-1",
      text: "(Voice input)",
      continuationOf: null,
    });
    expect(collector.events[3]).toEqual({
      type: "text_delta",
      text: "Hello there!",
      update: false,
    });
    expect(
      Array.from(
        (collector.events[5] as Extract<LiveEvent, { type: "audio_delta" }>)
          .pcm,
      ),
    ).toEqual([1000, -1000, 2000]);
    expect(
      Array.from(
        (collector.events[6] as Extract<LiveEvent, { type: "audio_delta" }>)
          .pcm,
      ),
    ).toEqual([3000, -3000]);
    expect(collector.events[8]).toEqual({
      type: "response_finished",
      canceled: false,
    });

    await session.close();
    await collector.waitDone();
  });

  it("allocates a fresh turn anchor for proactive model speech and finishes on unit.state fallback or text-only turn.eos", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Proactive turn 1: audio arrives without prior VAD; ends via unit.state fallback after turn.eos.
    socket.send(makeDownlinkAudioFrame(1, 0, [42, -42]));
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 1,
        action: "listen",
        acoustic_queued: 0,
      }),
    );

    await collector.waitForCount(6);
    expect(collector.events.map((e) => e.type)).toEqual([
      "transcript_completed",
      "response_started",
      "audio_started",
      "audio_delta",
      "audio_done",
      "response_finished",
    ]);
    expect(collector.events[0]).toEqual({
      type: "transcript_completed",
      itemId: "ps-turn-1",
      text: "(Voice input)",
      continuationOf: null,
    });

    // Turn 2: text-only response closes cleanly on turn.eos + unit.state(listen) without audio_done.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 2,
        channel: "speak",
        text: "Text only",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 2 }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 2,
        action: "listen",
        acoustic_queued: false,
      }),
    );

    await collector.waitForCount(10);
    expect(collector.events.slice(6).map((e) => e.type)).toEqual([
      "transcript_completed",
      "response_started",
      "text_delta",
      "response_finished",
    ]);
    expect(collector.events[6]).toEqual({
      type: "transcript_completed",
      itemId: "ps-turn-2",
      text: "(Voice input)",
      continuationOf: null,
    });

    await session.close();
    await collector.waitDone();
  });

  it("correlates PolyStrata tool_call_id across multi-tool rounds and keeps response open across silent follow-up units", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 1,
        tool_call_id: "call_a1b2c3d4e5f6",
        name: "list_calendar",
        arguments: { day: "today" },
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 1,
        tool_call_id: "call_second_99",
        name: "list_calendar",
        arguments: '{"day":"tomorrow"}',
      }),
    );
    // turn.eos / unit.state while awaiting tool results must NOT close the reply.
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 1,
        action: "listen",
        acoustic_queued: false,
      }),
    );

    await collector.waitForCount(4);
    expect(collector.events).toEqual([
      {
        type: "transcript_completed",
        itemId: "ps-turn-1",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      {
        type: "function_calls",
        calls: [
          {
            callId: "call_a1b2c3d4e5f6",
            name: "list_calendar",
            arguments: '{"day":"today"}',
          },
        ],
        update: false,
      },
      {
        type: "function_calls",
        calls: [
          {
            callId: "call_second_99",
            name: "list_calendar",
            arguments: '{"day":"tomorrow"}',
          },
        ],
        update: false,
      },
    ]);

    // Answering only the first tool call must NOT commit yet.
    session.sendToolResults([
      { callId: "call_a1b2c3d4e5f6", output: '{"events":[]}' },
    ]);
    await server.waitForFrames(2);
    expect(JSON.parse(server.received[1]!.data.toString("utf8"))).toEqual({
      type: "input.tool_result",
      tool_call_id: "call_a1b2c3d4e5f6",
      content: '{"events":[]}',
    });
    expect(server.received).toHaveLength(2);

    // Answering the second tool call echoes its exact tool_call_id and sends unit.commit.
    session.sendToolResults([
      { callId: "call_second_99", output: '{"events":["standup"]}' },
    ]);
    await server.waitForFrames(4);
    expect(JSON.parse(server.received[2]!.data.toString("utf8"))).toEqual({
      type: "input.tool_result",
      tool_call_id: "call_second_99",
      content: '{"events":["standup"]}',
    });
    expect(JSON.parse(server.received[3]!.data.toString("utf8"))).toEqual({
      type: "unit.commit",
    });

    // Silence Unit 3 finishing listen BEFORE post-tool turn.eos must NOT close the response!
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 3,
        action: "listen",
        acoustic_queued: false,
      }),
    );

    // Unit 4 post-tool answer continues on the SAME turn without a second transcript_completed.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 4,
        channel: "speak",
        text: "Your calendar is clear today, with standup tomorrow.",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 4 }));
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 4,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(4, 0, [500, -500]));

    await collector.waitForCount(9);
    expect(collector.events.slice(4)).toEqual([
      {
        type: "text_delta",
        text: "Your calendar is clear today, with standup tomorrow.",
        update: false,
      },
      { type: "audio_started", update: false },
      { type: "audio_delta", pcm: new Int16Array([500, -500]) },
      { type: "audio_done" },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("drops stale reply frames between cancel() and barge_in.ack while preserving the new user turn", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Reply 1 begins speaking.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "Reply one",
      }),
    );
    await collector.waitForCount(3);

    // User barges in (opens ps-turn-2) and worker cancels Reply 1.
    session.appendAudio(new Int16Array(480), {
      pcm16k: new Int16Array(320),
      vadActivities: [{ speech: true, throughSample: 320, levelDb: -18 }],
    });
    session.cancel({ playedMs: 250 });
    await collector.waitForCount(5);
    expect(collector.events.slice(3)).toEqual([
      { type: "speech_started", itemId: "ps-turn-2", source: "shared_vad" },
      { type: "response_finished", canceled: true },
    ]);

    // Stale in-flight frames from Reply 1 arrive BEFORE barge_in.ack: all must be dropped!
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "stale text",
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 1,
        tool_call_id: "call_stale",
        name: "list_calendar",
        arguments: {},
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 1,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(1, 0, [999, -999]));
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 1,
        action: "listen",
        acoustic_queued: false,
      }),
    );

    // Now barge_in.ack arrives, followed by Reply 2.
    socket.send(
      JSON.stringify({
        type: "barge_in.ack",
        played_ms: 250,
        replayed_tokens: 2,
        restored: true,
      }),
    );
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 2,
        channel: "speak",
        text: "Reply two",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 2 }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 2,
        action: "listen",
        acoustic_queued: false,
      }),
    );

    await collector.waitForCount(9);
    expect(collector.events.slice(5)).toEqual([
      {
        type: "transcript_completed",
        itemId: "ps-turn-2",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      { type: "text_delta", text: "Reply two", update: false },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("keeps response open across per-unit listen while an earlier async acoustic unit is still in flight", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Unit 1 produces text + turn.eos and queues async acoustic synthesis.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "Async answer",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 1,
        action: "speak",
        acoustic_queued: true,
      }),
    );
    // Unit 2 transitions to listen with acoustic_queued=false while Unit 1 is still synthesizing!
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 2,
        action: "listen",
        acoustic_queued: false,
      }),
    );
    // Unit 1's async audio finally lands: must belong to ps-turn-1 with ZERO ghost second turn!
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 1,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(1, 0, [777, -777]));

    await collector.waitForCount(7);
    expect(collector.events).toEqual([
      {
        type: "transcript_completed",
        itemId: "ps-turn-1",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      { type: "text_delta", text: "Async answer", update: false },
      { type: "audio_started", update: false },
      { type: "audio_delta", pcm: new Int16Array([777, -777]) },
      { type: "audio_done" },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("closes cleanly when has_t2w is false or final tts.audio has bytes === 0", async () => {
    const serverNoT2w = await startMockServer({
      readyPayload: { has_t2w: false },
    });
    servers.push(serverNoT2w);
    const sessionNoT2w = await PolystrataLiveSession.open({
      url: serverNoT2w.url,
      setup: baseSetup,
    });
    const socketNoT2w = await serverNoT2w.waitForConnection();
    const collectorNoT2w = createEventCollector(sessionNoT2w);

    socketNoT2w.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "Text mode reply",
      }),
    );
    socketNoT2w.send(
      JSON.stringify({
        type: "tts.codes",
        unit_index: 1,
        codes: [1, 2, 3],
        eos: true,
      }),
    );
    socketNoT2w.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    await collectorNoT2w.waitForCount(4);
    expect(collectorNoT2w.events.map((e) => e.type)).toEqual([
      "transcript_completed",
      "response_started",
      "text_delta",
      "response_finished",
    ]);
    await sessionNoT2w.close();
    await collectorNoT2w.waitDone();

    // Now test tts.audio { eos: true, bytes: 0 } closing an audio turn cleanly without a trailing 0x11.
    const serverZeroBytes = await startMockServer();
    servers.push(serverZeroBytes);
    const sessionZeroBytes = await PolystrataLiveSession.open({
      url: serverZeroBytes.url,
      setup: baseSetup,
    });
    const socketZeroBytes = await serverZeroBytes.waitForConnection();
    const collectorZeroBytes = createEventCollector(sessionZeroBytes);

    socketZeroBytes.send(makeDownlinkAudioFrame(1, 0, [100, -100]));
    socketZeroBytes.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    socketZeroBytes.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 1,
        action: "speak",
        acoustic_queued: true,
      }),
    );
    socketZeroBytes.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 1,
        seq: 1,
        bytes: 0,
        samples: 0,
        eos: true,
      }),
    );

    await collectorZeroBytes.waitForCount(6);
    expect(collectorZeroBytes.events.map((e) => e.type)).toEqual([
      "transcript_completed",
      "response_started",
      "audio_started",
      "audio_delta",
      "audio_done",
      "response_finished",
    ]);
    await sessionZeroBytes.close();
    await collectorZeroBytes.waitDone();
  });

  it("preserves early session_busy error arriving while setupPromise is still pending", async () => {
    const server = await startMockServer({
      autoReady: false,
      onConnection: (socket) => {
        socket.send(
          JSON.stringify({
            type: "error",
            code: "session_busy",
            message: "Another duplex session is already active",
          }),
        );
        socket.close(1008, "busy");
      },
    });
    servers.push(server);

    const slowSetup = new Promise<LiveSetup>((resolve) => {
      setTimeout(() => resolve(baseSetup), 5_000);
    });

    const startedAt = Date.now();
    await expect(
      PolystrataLiveSession.open({
        url: server.url,
        setup: slowSetup,
        sessionTimeoutMs: 15_000,
      }),
    ).rejects.toMatchObject({
      name: "LiveSessionError",
      code: "session_busy",
      transient: false,
      detail: "Another duplex session is already active",
    });
    expect(Date.now() - startedAt).toBeLessThan(2_000);
  });

  it("clears idle speech_started with empty transcript_completed after silence + listen so updates are never starved", async () => {
    const server = await startMockServer();
    servers.push(server);
    let nowMs = 1_000;
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
      now: () => nowMs,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Brief cough triggers shared_vad speech_started.
    session.appendAudio(new Int16Array(480), {
      pcm16k: new Int16Array(320),
      vadActivities: [{ speech: true, throughSample: 320, levelDb: -24 }],
    });
    // Goes silent at t=1100.
    nowMs = 1_100;
    session.appendAudio(new Int16Array(480), {
      pcm16k: new Int16Array(320),
      vadActivities: [{ speech: false, throughSample: 640, levelDb: -60 }],
    });
    // At t=1600 (500 ms silence < 800 ms), unit.state(listen) keeps the turn open.
    nowMs = 1_600;
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 1,
        action: "listen",
        acoustic_queued: false,
      }),
    );
    await collector.waitForCount(1);
    expect(collector.events).toEqual([
      { type: "speech_started", itemId: "ps-turn-1", source: "shared_vad" },
    ]);

    // At t=1950 (850 ms silence >= 800 ms), unit.state(listen) clears hearing with text: "".
    nowMs = 1_950;
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 2,
        action: "listen",
        acoustic_queued: false,
      }),
    );
    await collector.waitForCount(2);
    expect(collector.events[1]).toEqual({
      type: "transcript_completed",
      itemId: "ps-turn-1",
      text: "",
    });

    // Also verify pure gated silence clears after 1500 ms even without unit.state.
    nowMs = 3_000;
    session.appendAudio(new Int16Array(480), {
      pcm16k: new Int16Array(320),
      vadActivities: [{ speech: true, throughSample: 960, levelDb: -22 }],
    });
    nowMs = 3_100;
    session.appendAudio(new Int16Array(480), {
      pcm16k: new Int16Array(320),
      gatedSilence: true,
    });
    nowMs = 4_600;
    session.appendAudio(new Int16Array(480), {
      pcm16k: new Int16Array(320),
      gatedSilence: true,
    });
    await collector.waitForCount(4);
    expect(collector.events.slice(2)).toEqual([
      { type: "speech_started", itemId: "ps-turn-2", source: "shared_vad" },
      { type: "transcript_completed", itemId: "ps-turn-2", text: "" },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("maps cancel, note, tell, respond, setSpeed, provider errors, and disconnects cleanly", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    expect(session.setSpeed(1.2)).toBe(false);

    // Start a response and barge in.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "Long explanation...",
      }),
    );
    await collector.waitForCount(3);
    session.cancel({ playedMs: 312.6 });
    await collector.waitForCount(4);
    expect(collector.events[3]).toEqual({
      type: "response_finished",
      canceled: true,
    });
    await server.waitForFrames(2);
    expect(JSON.parse(server.received[1]!.data.toString("utf8"))).toEqual({
      type: "control.barge_in",
      played_ms: 313,
    });

    // Telemetry events are ignored cleanly.
    socket.send(
      JSON.stringify({
        type: "barge_in.ack",
        played_ms: 313,
        replayed_tokens: 4,
        restored: true,
      }),
    );
    socket.send(
      JSON.stringify({
        type: "context.slid",
        keep_prefix: 128,
        drop_end: 512,
        dropped: 384,
        pos: 600,
        ms: 1.2,
      }),
    );

    // note(), respond(), tell() map to exact wire frames.
    session.note("Background context");
    session.respond();
    session.tell("Task done", false, "upd-7");
    await server.waitForFrames(6);
    expect(JSON.parse(server.received[2]!.data.toString("utf8"))).toEqual({
      type: "input.text",
      text: "Background context",
    });
    expect(JSON.parse(server.received[3]!.data.toString("utf8"))).toEqual({
      type: "unit.commit",
    });
    expect(JSON.parse(server.received[4]!.data.toString("utf8"))).toEqual({
      type: "input.text",
      text: "Task done",
    });
    expect(JSON.parse(server.received[5]!.data.toString("utf8"))).toEqual({
      type: "unit.commit",
    });

    // Update reply carries update: true and updateId without creating a fake user turn.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 2,
        channel: "speak",
        text: "Your task finished.",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 2 }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 2,
        action: "listen",
        acoustic_queued: false,
      }),
    );
    socket.send(
      JSON.stringify({
        type: "error",
        code: "model_busy",
        message: "Queue saturated",
      }),
    );

    await collector.waitForCount(8);
    expect(collector.events.slice(4)).toEqual([
      { type: "update_accepted", id: "upd-7" },
      { type: "text_delta", text: "Your task finished.", update: true },
      { type: "response_finished", canceled: false, updateId: "upd-7" },
      {
        type: "provider_error",
        code: "model_busy",
        detail: "Queue saturated",
      },
    ]);

    // Unexpected server close surfaces a transient LiveSessionError.
    socket.close(1011, "server restart");
    await collector.waitDone();
    expect(collector.error).toBeInstanceOf(LiveSessionError);
    expect(collector.error).toMatchObject({
      code: "polystrata_disconnected",
      transient: true,
    });
  });

  it("completes multi-unit speech replies where earlier units emit eos: false", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Unit 0 streams with eos: false.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 0,
        channel: "speak",
        text: "First part, ",
      }),
    );
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 0,
        action: "speak",
        acoustic_queued: true,
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 0,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: false,
      }),
    );
    socket.send(makeDownlinkAudioFrame(0, 0, [111, -111]));

    // Unit 1 finishes the spoken reply with eos: true.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "second part.",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 1,
        action: "speak",
        acoustic_queued: true,
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 1,
        seq: 1,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(1, 1, [222, -222]));

    await collector.waitForCount(9);
    expect(collector.events).toEqual([
      {
        type: "transcript_completed",
        itemId: "ps-turn-1",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      { type: "text_delta", text: "First part, ", update: false },
      { type: "audio_started", update: false },
      { type: "audio_delta", pcm: new Int16Array([111, -111]) },
      { type: "text_delta", text: "second part.", update: false },
      { type: "audio_delta", pcm: new Int16Array([222, -222]) },
      { type: "audio_done" },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("clears 0-byte intermediate units on FIFO eos and recovers from a 0-byte final t2w_step after 2 post-EOS listen units", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Turn 1: Unit 0 queues acoustic work but produces 0 PCM bytes (no tts.audio for Unit 0).
    // Unit 1's eos: true clears Unit 0 as well via FIFO Thread-3 ordering.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 0,
        channel: "speak",
        text: "Hello ",
      }),
    );
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 0,
        action: "speak",
        acoustic_queued: true,
      }),
    );
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "world.",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 1,
        action: "speak",
        acoustic_queued: true,
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 1,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(1, 0, [333, -333]));

    await collector.waitForCount(8);
    expect(collector.events.map((e) => e.type)).toEqual([
      "transcript_completed",
      "response_started",
      "text_delta",
      "text_delta",
      "audio_started",
      "audio_delta",
      "audio_done",
      "response_finished",
    ]);

    // Turn 2: Unit 2 plays audio, Unit 3 queues final t2w_step that produces 0 bytes
    // (no tts.audio emitted for Unit 3). One post-EOS listen unit keeps response open;
    // the second consecutive post-EOS listen unit closes it cleanly.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 2,
        channel: "speak",
        text: "Tail ",
      }),
    );
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 2,
        action: "speak",
        acoustic_queued: true,
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 2,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: false,
      }),
    );
    socket.send(makeDownlinkAudioFrame(2, 0, [444, -444]));
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 3 }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 3,
        action: "speak",
        acoustic_queued: true,
      }),
    );
    // 1st post-EOS listen unit (unit 4) must NOT close prematurely.
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 4,
        action: "listen",
        acoustic_queued: false,
      }),
    );
    await collector.waitForCount(13);
    expect(collector.events.slice(8).map((e) => e.type)).toEqual([
      "transcript_completed",
      "response_started",
      "text_delta",
      "audio_started",
      "audio_delta",
    ]);

    // 2nd consecutive post-EOS listen unit (unit 5) drains and closes cleanly.
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 5,
        action: "listen",
        acoustic_queued: false,
      }),
    );
    await collector.waitForCount(15);
    expect(collector.events.slice(13)).toEqual([
      { type: "audio_done" },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("coalesces back-to-back cancel() calls before barge_in.ack so a single ack unblocks Reply 2", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "Reply one",
      }),
    );
    await collector.waitForCount(3);

    // Rapid duplicate cancel() calls before barge_in.ack must send only ONE control.barge_in.
    session.cancel({ playedMs: 180 });
    session.cancel({ playedMs: 210 });
    await server.waitForFrames(2);
    const bargeIns = server.received
      .filter((frame) => !frame.isBinary)
      .map(
        (frame) =>
          JSON.parse(frame.data.toString("utf8")) as {
            type?: string;
            played_ms?: number;
          },
      )
      .filter((msg) => msg.type === "control.barge_in");
    expect(bargeIns).toEqual([{ type: "control.barge_in", played_ms: 180 }]);

    // Single coalesced barge_in.ack unblocks Reply 2 completely.
    socket.send(
      JSON.stringify({
        type: "barge_in.ack",
        played_ms: 180,
        replayed_tokens: 1,
        restored: true,
      }),
    );
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 2,
        channel: "speak",
        text: "Reply two",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 2 }));
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 2,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(2, 0, [555, -555]));

    await collector.waitForCount(11);
    expect(collector.events.slice(3)).toEqual([
      { type: "response_finished", canceled: true },
      {
        type: "transcript_completed",
        itemId: "ps-turn-2",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      { type: "text_delta", text: "Reply two", update: false },
      { type: "audio_started", update: false },
      { type: "audio_delta", pcm: new Int16Array([555, -555]) },
      { type: "audio_done" },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("drops stale sendToolResults after barge-in without closing Reply 2 or sending input.tool_result", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Reply 1 invokes a tool call.
    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 1,
        tool_call_id: "old",
        name: "list_calendar",
        arguments: {},
      }),
    );
    await collector.waitForCount(3);

    // User barges in and cancels Reply 1 before the tool finishes.
    session.cancel({ playedMs: 120 });
    await collector.waitForCount(4);
    await server.waitForFrames(2);
    socket.send(
      JSON.stringify({
        type: "barge_in.ack",
        played_ms: 120,
        replayed_tokens: 1,
        restored: true,
      }),
    );

    // Reply 2 begins and queues async audio.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 2,
        channel: "speak",
        text: "Reply two",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 2 }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 2,
        action: "speak",
        acoustic_queued: true,
      }),
    );
    await collector.waitForCount(7);

    // Stale tool results from Reply 1 arrive during Reply 2: must be dropped completely.
    session.sendToolResults([{ callId: "old", output: '{"ok":true}' }], {
      reply: false,
    });
    session.sendToolResults([{ callId: "old", output: '{"ok":true}' }]);

    // Reply 2 stays open until its async audio lands.
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 2,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(2, 0, [100, -100]));
    await collector.waitForCount(11);

    expect(collector.events.slice(4)).toEqual([
      {
        type: "transcript_completed",
        itemId: "ps-turn-2",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      { type: "text_delta", text: "Reply two", update: false },
      { type: "audio_started", update: false },
      { type: "audio_delta", pcm: new Int16Array([100, -100]) },
      { type: "audio_done" },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
    await server.waitForFrames(3);
    const clientTypes = server.received
      .filter((frame) => !frame.isBinary)
      .map(
        (frame) =>
          (JSON.parse(frame.data.toString("utf8")) as { type?: string }).type,
      );
    expect(clientTypes).toEqual([
      "session.start",
      "control.barge_in",
      "session.close",
    ]);
  });

  it("waits for turn.eos and 0x11 audio on sendToolResults(reply: false), or finishes immediately when already complete", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Turn 1: sendToolResults(reply: false) arrives while TTS audio is still streaming.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "Starting that now.",
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 1,
        tool_call_id: "c1",
        name: "list_calendar",
        arguments: {},
      }),
    );
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 1,
        action: "speak",
        acoustic_queued: true,
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 1,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: false,
      }),
    );
    socket.send(makeDownlinkAudioFrame(1, 0, [10, -10]));
    await collector.waitForCount(6);

    session.sendToolResults(
      [{ callId: "c1", output: '{"status":"started"}' }],
      {
        reply: false,
      },
    );
    await server.waitForFrames(2);
    expect(JSON.parse(server.received[1]!.data.toString("utf8"))).toEqual({
      type: "input.tool_result",
      tool_call_id: "c1",
      content: '{"status":"started"}',
    });
    // Must not close before turn.eos + final 0x11 arrive.
    expect(collector.events).toHaveLength(6);

    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 1,
        seq: 1,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(1, 1, [20, -20]));
    await collector.waitForCount(9);
    expect(collector.events.slice(6)).toEqual([
      { type: "audio_delta", pcm: new Int16Array([20, -20]) },
      { type: "audio_done" },
      { type: "response_finished", canceled: false },
    ]);

    // Turn 2: turn.eos + final 0x11 audio already completed before sendToolResults(reply: false).
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 2,
        channel: "speak",
        text: "Done queuing.",
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 2,
        tool_call_id: "c2",
        name: "list_calendar",
        arguments: {},
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 2 }));
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 2,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(2, 0, [30, -30]));
    await collector.waitForCount(16);
    expect(collector.events.slice(9).map((e) => e.type)).toEqual([
      "transcript_completed",
      "response_started",
      "text_delta",
      "function_calls",
      "audio_started",
      "audio_delta",
      "audio_done",
    ]);

    session.sendToolResults(
      [{ callId: "c2", output: '{"status":"started"}' }],
      {
        reply: false,
      },
    );
    await collector.waitForCount(17);
    expect(collector.events[16]).toEqual({
      type: "response_finished",
      canceled: false,
    });

    await session.close();
    await collector.waitDone();
    await server.waitForFrames(4);
    const clientTypes = server.received
      .filter((frame) => !frame.isBinary)
      .map(
        (frame) =>
          (JSON.parse(frame.data.toString("utf8")) as { type?: string }).type,
      );
    expect(clientTypes).toEqual([
      "session.start",
      "input.tool_result",
      "input.tool_result",
      "session.close",
    ]);
  });

  it("fails transiently with polystrata_barge_in_timeout when barge_in.ack never arrives", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
      bargeInAckTimeoutMs: 60,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "Talking...",
      }),
    );
    await collector.waitForCount(3);

    session.cancel({ playedMs: 100 });
    await collector.waitForCount(4);
    expect(collector.events[3]).toEqual({
      type: "response_finished",
      canceled: true,
    });

    await collector.waitDone();
    expect(collector.error).toBeInstanceOf(LiveSessionError);
    expect(collector.error).toMatchObject({
      code: "polystrata_barge_in_timeout",
      transient: true,
    });
  });

  it("finishes silent tell() updates on empty turn.eos and on cancel()", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Silent update ending with an empty turn.eos (no text, audio, or tools).
    session.tell("Task progress update", false, "upd-silent-eos");
    await server.waitForFrames(3);
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    await collector.waitForCount(2);
    expect(collector.events).toEqual([
      { type: "update_accepted", id: "upd-silent-eos" },
      {
        type: "response_finished",
        canceled: false,
        updateId: "upd-silent-eos",
      },
    ]);

    // Silent update canceled before any output arrives.
    session.tell("Another quiet update", false, "upd-silent-cancel");
    await server.waitForFrames(5);
    session.cancel({ playedMs: 0 });
    await collector.waitForCount(4);
    expect(collector.events.slice(2)).toEqual([
      { type: "update_accepted", id: "upd-silent-cancel" },
      {
        type: "response_finished",
        canceled: true,
        updateId: "upd-silent-cancel",
      },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("marks consecutive synthetic (Voice input) turn anchors with continuationOf: null", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    for (const unitIndex of [1, 2]) {
      socket.send(
        JSON.stringify({
          type: "text.delta",
          unit_index: unitIndex,
          channel: "speak",
          text: `Reply ${unitIndex}`,
        }),
      );
      socket.send(JSON.stringify({ type: "turn.eos", unit_index: unitIndex }));
      socket.send(
        JSON.stringify({
          type: "unit.state",
          unit_index: unitIndex,
          action: "listen",
          acoustic_queued: false,
        }),
      );
    }

    await collector.waitForCount(8);
    const transcripts = collector.events.filter(
      (event) => event.type === "transcript_completed",
    );
    expect(transcripts).toEqual([
      {
        type: "transcript_completed",
        itemId: "ps-turn-1",
        text: "(Voice input)",
        continuationOf: null,
      },
      {
        type: "transcript_completed",
        itemId: "ps-turn-2",
        text: "(Voice input)",
        continuationOf: null,
      },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("ignores trailing Round 1 completion frames when fast sendToolResults({ reply: true }) precedes Round 1 turn.eos", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Round 1 emits opening text and a fast tool call on Unit 1.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "Let me check.",
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 1,
        tool_call_id: "fast-1",
        name: "list_calendar",
        arguments: {},
      }),
    );
    await collector.waitForCount(4);

    // Client resolves the fast tool immediately before Round 1 turn.eos arrives.
    // unit.commit must be deferred until Round 1 turn.eos arrives.
    session.sendToolResults([{ callId: "fast-1", output: '{"ok":true}' }], {
      reply: true,
    });
    await server.waitForFrames(2);
    await syncWithClient(socket);
    expect(server.received).toHaveLength(2);
    expect(JSON.parse(server.received[1]!.data.toString("utf8"))).toEqual({
      type: "input.tool_result",
      tool_call_id: "fast-1",
      content: '{"ok":true}',
    });

    // Round 1 turn.eos triggers the deferred unit.commit; trailing Round 1 audio
    // still streams filler PCM while completion signals are ignored.
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    await server.waitForFrames(3);
    expect(JSON.parse(server.received[2]!.data.toString("utf8"))).toEqual({
      type: "unit.commit",
    });
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 1,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(1, 0, [111, -111]));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 1,
        action: "listen",
        acoustic_queued: false,
      }),
    );

    // Round 2 begins on Unit 2 and must stay inside the same turn.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 2,
        channel: "speak",
        text: " You are free today.",
      }),
    );
    await collector.waitForCount(7);
    expect(
      collector.events.filter((event) => event.type === "response_finished"),
    ).toHaveLength(0);
    expect(
      collector.events.filter((event) => event.type === "transcript_completed"),
    ).toHaveLength(1);

    // Round 2 finishes on Unit 2 and emits exactly one response_finished after Unit 2 audio lands.
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 2 }));
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 2,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(2, 0, [222, -222]));
    await collector.waitForCount(10);

    expect(collector.events).toEqual([
      {
        type: "transcript_completed",
        itemId: "ps-turn-1",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      { type: "text_delta", text: "Let me check.", update: false },
      {
        type: "function_calls",
        calls: [{ callId: "fast-1", name: "list_calendar", arguments: "{}" }],
        update: false,
      },
      { type: "audio_started", update: false },
      { type: "audio_delta", pcm: new Int16Array([111, -111]) },
      { type: "text_delta", text: " You are free today.", update: false },
      { type: "audio_delta", pcm: new Int16Array([222, -222]) },
      { type: "audio_done" },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("prevents delayed Round 1 tts.audio(eos: true) after sendToolResults from cutting off Round 2 async audio", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Round 1 finishes text + tool.call + turn.eos before sendToolResults,
    // while its async Token2Wav audio is still queued.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "Checking now.",
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 1,
        tool_call_id: "async-tts-1",
        name: "list_calendar",
        arguments: {},
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 1,
        action: "speak",
        acoustic_queued: true,
      }),
    );
    await collector.waitForCount(4);

    session.sendToolResults(
      [{ callId: "async-tts-1", output: '{"events":["sync"]}' }],
      { reply: true },
    );
    await server.waitForFrames(3);

    // Round 1's async tts.audio(eos: true) + 0x11 arrive AFTER sendToolResults.
    // This must NOT poison Round 2's sawTtsAudioEos flag.
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 1,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(1, 0, [101, -101]));

    // Round 2 emits text + turn.eos BEFORE its own final 0x11 audio lands.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 2,
        channel: "speak",
        text: " You have sync today.",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 2 }));
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 2,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: false,
      }),
    );
    socket.send(makeDownlinkAudioFrame(2, 0, [201, -201]));

    // Wait for Round 2's first audio chunk after turn.eos(2): response must still be open.
    await collector.waitForCount(8);
    expect(
      collector.events.filter((event) => event.type === "response_finished"),
    ).toHaveLength(0);
    expect(
      collector.events.filter((event) => event.type === "transcript_completed"),
    ).toHaveLength(1);

    // Now Round 2's final tts.audio(eos: true) + 0x11 land and finish the turn cleanly.
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 2,
        seq: 1,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(2, 1, [202, -202]));
    await collector.waitForCount(11);

    expect(collector.events).toEqual([
      {
        type: "transcript_completed",
        itemId: "ps-turn-1",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      { type: "text_delta", text: "Checking now.", update: false },
      {
        type: "function_calls",
        calls: [
          { callId: "async-tts-1", name: "list_calendar", arguments: "{}" },
        ],
        update: false,
      },
      { type: "audio_started", update: false },
      { type: "audio_delta", pcm: new Int16Array([101, -101]) },
      { type: "text_delta", text: " You have sync today.", update: false },
      { type: "audio_delta", pcm: new Int16Array([201, -201]) },
      { type: "audio_delta", pcm: new Int16Array([202, -202]) },
      { type: "audio_done" },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("advances toolReplyFloorUnitIndex across chained fast tool rounds without closing prematurely", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Round 1 (Unit 1): fast tool call 1.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "Step one.",
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 1,
        tool_call_id: "chain-1",
        name: "list_calendar",
        arguments: { step: 1 },
      }),
    );
    await collector.waitForCount(4);

    session.sendToolResults([{ callId: "chain-1", output: '{"step":1}' }], {
      reply: true,
    });
    await server.waitForFrames(2);
    await syncWithClient(socket);
    expect(server.received).toHaveLength(2);
    expect(JSON.parse(server.received[1]!.data.toString("utf8"))).toEqual({
      type: "input.tool_result",
      tool_call_id: "chain-1",
      content: '{"step":1}',
    });

    // Unit 1 turn.eos triggers the deferred first unit.commit; trailing Unit 1 frames are ignored.
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    await server.waitForFrames(3);
    expect(JSON.parse(server.received[2]!.data.toString("utf8"))).toEqual({
      type: "unit.commit",
    });
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 1,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(1, 0, [11, -11]));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 1,
        action: "listen",
        acoustic_queued: false,
      }),
    );

    // Round 2 (Unit 2): chained fast tool call 2.
    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 2,
        tool_call_id: "chain-2",
        name: "list_calendar",
        arguments: { step: 2 },
      }),
    );
    await collector.waitForCount(7);
    expect(
      collector.events.filter((event) => event.type === "response_finished"),
    ).toHaveLength(0);

    session.sendToolResults([{ callId: "chain-2", output: '{"step":2}' }], {
      reply: true,
    });
    await server.waitForFrames(4);
    await syncWithClient(socket);
    expect(server.received).toHaveLength(4);
    expect(JSON.parse(server.received[3]!.data.toString("utf8"))).toEqual({
      type: "input.tool_result",
      tool_call_id: "chain-2",
      content: '{"step":2}',
    });

    // Unit 2 turn.eos triggers the deferred second unit.commit; trailing Unit 2 frames are ignored.
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 2 }));
    await server.waitForFrames(5);
    expect(JSON.parse(server.received[4]!.data.toString("utf8"))).toEqual({
      type: "unit.commit",
    });
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 2,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(2, 0, [22, -22]));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 2,
        action: "listen",
        acoustic_queued: false,
      }),
    );

    // Round 3 (Unit 3): final spoken answer.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 3,
        channel: "speak",
        text: " All done.",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 3 }));
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 3,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(3, 0, [33, -33]));
    await collector.waitForCount(12);

    expect(collector.events).toEqual([
      {
        type: "transcript_completed",
        itemId: "ps-turn-1",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      { type: "text_delta", text: "Step one.", update: false },
      {
        type: "function_calls",
        calls: [
          {
            callId: "chain-1",
            name: "list_calendar",
            arguments: '{"step":1}',
          },
        ],
        update: false,
      },
      { type: "audio_started", update: false },
      { type: "audio_delta", pcm: new Int16Array([11, -11]) },
      {
        type: "function_calls",
        calls: [
          {
            callId: "chain-2",
            name: "list_calendar",
            arguments: '{"step":2}',
          },
        ],
        update: false,
      },
      { type: "audio_delta", pcm: new Int16Array([22, -22]) },
      { type: "text_delta", text: " All done.", update: false },
      { type: "audio_delta", pcm: new Int16Array([33, -33]) },
      { type: "audio_done" },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("defers unit.commit until final unit turn.eos in multi-unit Round 1 with fast tool", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Unit 0 emits opening text and a fast tool call before Round 1 finishes on Unit 1.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 0,
        channel: "speak",
        text: "Checking ",
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 0,
        tool_call_id: "multi-unit-1",
        name: "list_calendar",
        arguments: {},
      }),
    );
    await collector.waitForCount(4);

    session.sendToolResults(
      [{ callId: "multi-unit-1", output: '{"ok":true}' }],
      { reply: true },
    );
    await server.waitForFrames(2);
    await syncWithClient(socket);
    expect(server.received).toHaveLength(2);
    expect(JSON.parse(server.received[1]!.data.toString("utf8"))).toEqual({
      type: "input.tool_result",
      tool_call_id: "multi-unit-1",
      content: '{"ok":true}',
    });

    // Unit 0 keeps speaking while Unit 1 completes Round 1 with turn.eos(1).
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 0,
        action: "speak",
        acoustic_queued: true,
      }),
    );
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "your schedule.",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    await server.waitForFrames(3);
    expect(JSON.parse(server.received[2]!.data.toString("utf8"))).toEqual({
      type: "unit.commit",
    });

    // Trailing Unit 1 audio/state frames arrive after floor is frozen at 1.
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 1,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(1, 0, [111, -111]));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 1,
        action: "listen",
        acoustic_queued: false,
      }),
    );
    await syncWithClient(socket);
    expect(
      collector.events.filter((event) => event.type === "response_finished"),
    ).toHaveLength(0);
    expect(
      collector.events.filter((event) => event.type === "transcript_completed"),
    ).toHaveLength(1);

    // Round 2 on Unit 2 completes inside the same ps-turn-1 without a spurious turn.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 2,
        channel: "speak",
        text: " You are free at 3 PM.",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 2 }));
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 2,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(2, 0, [222, -222]));
    await collector.waitForCount(11);

    expect(collector.events).toEqual([
      {
        type: "transcript_completed",
        itemId: "ps-turn-1",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      { type: "text_delta", text: "Checking ", update: false },
      {
        type: "function_calls",
        calls: [
          { callId: "multi-unit-1", name: "list_calendar", arguments: "{}" },
        ],
        update: false,
      },
      { type: "text_delta", text: "your schedule.", update: false },
      { type: "audio_started", update: false },
      { type: "audio_delta", pcm: new Int16Array([111, -111]) },
      { type: "text_delta", text: " You are free at 3 PM.", update: false },
      { type: "audio_delta", pcm: new Int16Array([222, -222]) },
      { type: "audio_done" },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("defers unit.commit when a fast first tool resolves before a second tool.call arrives", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // First tool call arrives and resolves before the second tool.call is emitted.
    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 1,
        tool_call_id: "c1",
        name: "list_calendar",
        arguments: { day: "today" },
      }),
    );
    await collector.waitForCount(3);

    session.sendToolResults([{ callId: "c1", output: '{"events":[]}' }], {
      reply: true,
    });
    await server.waitForFrames(2);
    await syncWithClient(socket);
    expect(server.received).toHaveLength(2);
    expect(JSON.parse(server.received[1]!.data.toString("utf8"))).toEqual({
      type: "input.tool_result",
      tool_call_id: "c1",
      content: '{"events":[]}',
    });

    // Second tool call arrives followed by turn.eos(1); unit.commit must still wait for c2.
    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 1,
        tool_call_id: "c2",
        name: "list_calendar",
        arguments: { day: "tomorrow" },
      }),
    );
    await collector.waitForCount(4);
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    await syncWithClient(socket);
    expect(server.received).toHaveLength(2);

    // Resolving c2 sends input.tool_result and a single unit.commit.
    session.sendToolResults(
      [{ callId: "c2", output: '{"events":["standup"]}' }],
      { reply: true },
    );
    await server.waitForFrames(4);
    await syncWithClient(socket);
    expect(server.received).toHaveLength(4);
    expect(JSON.parse(server.received[2]!.data.toString("utf8"))).toEqual({
      type: "input.tool_result",
      tool_call_id: "c2",
      content: '{"events":["standup"]}',
    });
    expect(JSON.parse(server.received[3]!.data.toString("utf8"))).toEqual({
      type: "unit.commit",
    });

    // Round 2 on Unit 2 completes cleanly in the same turn.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 2,
        channel: "speak",
        text: "Today is free and tomorrow has standup.",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 2 }));
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 2,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(2, 0, [300, -300]));
    await collector.waitForCount(9);

    expect(collector.events).toEqual([
      {
        type: "transcript_completed",
        itemId: "ps-turn-1",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      {
        type: "function_calls",
        calls: [
          {
            callId: "c1",
            name: "list_calendar",
            arguments: '{"day":"today"}',
          },
        ],
        update: false,
      },
      {
        type: "function_calls",
        calls: [
          {
            callId: "c2",
            name: "list_calendar",
            arguments: '{"day":"tomorrow"}',
          },
        ],
        update: false,
      },
      {
        type: "text_delta",
        text: "Today is free and tomorrow has standup.",
        update: false,
      },
      { type: "audio_started", update: false },
      { type: "audio_delta", pcm: new Int16Array([300, -300]) },
      { type: "audio_done" },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("defers unit.commit until turn.eos when Round 1 omits unit_index so trailing listen does not close Round 2", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Round 1 omits unit_index on all frames.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        channel: "speak",
        text: "Looking that up.",
      }),
    );
    socket.send(
      JSON.stringify({
        type: "tool.call",
        tool_call_id: "no-idx-1",
        name: "list_calendar",
        arguments: {},
      }),
    );
    await collector.waitForCount(4);

    session.sendToolResults([{ callId: "no-idx-1", output: '{"ok":true}' }], {
      reply: true,
    });
    await server.waitForFrames(2);
    await syncWithClient(socket);
    expect(server.received).toHaveLength(2);
    expect(JSON.parse(server.received[1]!.data.toString("utf8"))).toEqual({
      type: "input.tool_result",
      tool_call_id: "no-idx-1",
      content: '{"ok":true}',
    });

    // turn.eos without unit_index triggers unit.commit and resets sawTurnEos,
    // so trailing unit.state(listen) without unit_index does not close Round 2.
    socket.send(JSON.stringify({ type: "turn.eos" }));
    await server.waitForFrames(3);
    expect(JSON.parse(server.received[2]!.data.toString("utf8"))).toEqual({
      type: "unit.commit",
    });
    socket.send(
      JSON.stringify({
        type: "unit.state",
        action: "listen",
        acoustic_queued: false,
      }),
    );
    await syncWithClient(socket);
    expect(
      collector.events.filter((event) => event.type === "response_finished"),
    ).toHaveLength(0);
    expect(
      collector.events.filter((event) => event.type === "transcript_completed"),
    ).toHaveLength(1);

    // Round 2 finishes cleanly in the same ps-turn-1.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        channel: "speak",
        text: " All clear.",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos" }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        action: "listen",
        acoustic_queued: false,
      }),
    );
    await collector.waitForCount(6);

    expect(collector.events).toEqual([
      {
        type: "transcript_completed",
        itemId: "ps-turn-1",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      { type: "text_delta", text: "Looking that up.", update: false },
      {
        type: "function_calls",
        calls: [{ callId: "no-idx-1", name: "list_calendar", arguments: "{}" }],
        update: false,
      },
      { type: "text_delta", text: " All clear.", update: false },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("commits silent non-spoken tool calls without turn.eos for both fast and slow results", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    // Turn 1: fast tool result arrives before unit.state(listen) (no turn.eos).
    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 0,
        tool_call_id: "silent-fast",
        name: "list_calendar",
        arguments: { mode: "fast" },
      }),
    );
    await collector.waitForCount(3);

    session.sendToolResults(
      [{ callId: "silent-fast", output: '{"fast":true}' }],
      { reply: true },
    );
    await server.waitForFrames(2);
    await syncWithClient(socket);
    expect(server.received).toHaveLength(2);
    expect(JSON.parse(server.received[1]!.data.toString("utf8"))).toEqual({
      type: "input.tool_result",
      tool_call_id: "silent-fast",
      content: '{"fast":true}',
    });

    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 0,
        action: "listen",
        acoustic_queued: false,
      }),
    );
    await server.waitForFrames(3);
    expect(JSON.parse(server.received[2]!.data.toString("utf8"))).toEqual({
      type: "unit.commit",
    });

    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 1,
        channel: "speak",
        text: "Fast silent done.",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 1 }));
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 1,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(1, 0, [400, -400]));
    await collector.waitForCount(8);

    // Turn 2: slow tool result arrives after unit.state(listen) (no turn.eos).
    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 2,
        tool_call_id: "silent-slow",
        name: "list_calendar",
        arguments: { mode: "slow" },
      }),
    );
    await collector.waitForCount(11);

    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 2,
        action: "listen",
        acoustic_queued: false,
      }),
    );
    await syncWithClient(socket);
    expect(server.received).toHaveLength(3);
    expect(
      collector.events.filter((event) => event.type === "response_finished"),
    ).toHaveLength(1);

    session.sendToolResults(
      [{ callId: "silent-slow", output: '{"slow":true}' }],
      { reply: true },
    );
    await server.waitForFrames(5);
    expect(JSON.parse(server.received[3]!.data.toString("utf8"))).toEqual({
      type: "input.tool_result",
      tool_call_id: "silent-slow",
      content: '{"slow":true}',
    });
    expect(JSON.parse(server.received[4]!.data.toString("utf8"))).toEqual({
      type: "unit.commit",
    });

    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 3,
        channel: "speak",
        text: "Slow silent done.",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 3 }));
    socket.send(
      JSON.stringify({
        type: "tts.audio",
        unit_index: 3,
        seq: 0,
        bytes: 4,
        samples: 2,
        eos: true,
      }),
    );
    socket.send(makeDownlinkAudioFrame(3, 0, [500, -500]));
    await collector.waitForCount(16);

    expect(collector.events).toEqual([
      {
        type: "transcript_completed",
        itemId: "ps-turn-1",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      {
        type: "function_calls",
        calls: [
          {
            callId: "silent-fast",
            name: "list_calendar",
            arguments: '{"mode":"fast"}',
          },
        ],
        update: false,
      },
      { type: "text_delta", text: "Fast silent done.", update: false },
      { type: "audio_started", update: false },
      { type: "audio_delta", pcm: new Int16Array([400, -400]) },
      { type: "audio_done" },
      { type: "response_finished", canceled: false },
      {
        type: "transcript_completed",
        itemId: "ps-turn-2",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      {
        type: "function_calls",
        calls: [
          {
            callId: "silent-slow",
            name: "list_calendar",
            arguments: '{"mode":"slow"}',
          },
        ],
        update: false,
      },
      { type: "text_delta", text: "Slow silent done.", update: false },
      { type: "audio_started", update: false },
      { type: "audio_delta", pcm: new Int16Array([500, -500]) },
      { type: "audio_done" },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
  });

  it("clears armed deferred tool reply commit on cancel() so later turn.eos after barge_in.ack never sends unit.commit", async () => {
    const server = await startMockServer();
    servers.push(server);
    const session = await PolystrataLiveSession.open({
      url: server.url,
      setup: baseSetup,
    });
    const socket = await server.waitForConnection();
    const collector = createEventCollector(session);

    socket.send(
      JSON.stringify({
        type: "tool.call",
        unit_index: 1,
        tool_call_id: "cancel-fast",
        name: "list_calendar",
        arguments: {},
      }),
    );
    await collector.waitForCount(3);

    // Arm #pendingToolReplyCommit before Round 1 turn.eos arrives.
    session.sendToolResults(
      [{ callId: "cancel-fast", output: '{"ok":true}' }],
      { reply: true },
    );
    await server.waitForFrames(2);
    await syncWithClient(socket);
    expect(server.received).toHaveLength(2);

    // Cancel while deferred commit is armed.
    session.cancel({ playedMs: 0 });
    await collector.waitForCount(4);
    expect(collector.events[3]).toEqual({
      type: "response_finished",
      canceled: true,
    });
    await server.waitForFrames(3);

    // After barge_in.ack, a stray turn.eos must NOT trigger unit.commit.
    socket.send(
      JSON.stringify({
        type: "barge_in.ack",
        played_ms: 0,
        replayed_tokens: 0,
        restored: true,
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 2 }));
    await syncWithClient(socket);
    expect(server.received).toHaveLength(3);

    // A subsequent normal reply also completes cleanly without any stray unit.commit.
    socket.send(
      JSON.stringify({
        type: "text.delta",
        unit_index: 3,
        channel: "speak",
        text: "Fresh reply.",
      }),
    );
    socket.send(JSON.stringify({ type: "turn.eos", unit_index: 3 }));
    socket.send(
      JSON.stringify({
        type: "unit.state",
        unit_index: 3,
        action: "listen",
        acoustic_queued: false,
      }),
    );
    await collector.waitForCount(8);
    expect(collector.events.slice(4)).toEqual([
      {
        type: "transcript_completed",
        itemId: "ps-turn-2",
        text: "(Voice input)",
        continuationOf: null,
      },
      { type: "response_started" },
      { type: "text_delta", text: "Fresh reply.", update: false },
      { type: "response_finished", canceled: false },
    ]);

    await session.close();
    await collector.waitDone();
    await server.waitForFrames(4);
    const clientTypes = server.received
      .filter((frame) => !frame.isBinary)
      .map(
        (frame) =>
          (JSON.parse(frame.data.toString("utf8")) as { type?: string }).type,
      );
    expect(clientTypes).toEqual([
      "session.start",
      "input.tool_result",
      "control.barge_in",
      "session.close",
    ]);
  });
});
