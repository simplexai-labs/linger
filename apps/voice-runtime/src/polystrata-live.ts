import WebSocket from "ws";

import { validatePolystrataLiveUrl } from "./config.js";
import {
  LiveSessionError,
  type LiveAudioFrameMeta,
  type LiveEvent,
  type LiveFunctionCall,
  type LiveSession,
  type LiveSetup,
  type LiveVideoFrameMeta,
} from "./live-session.js";
import { createDetectorResampler } from "./voice-activity.js";

const binaryTagAudioUplink = 0x01;
const binaryTagVideoUplink = 0x02;
const binaryTagAudioDownlink = 0x11;
const audioDownlinkHeaderBytes = 9;
const maxVideoFrameBytes = 128 * 1024;
const maximumQueuedEvents = 2_048;
const maximumQueuedBytes = 8 << 20;
const maximumSendBuffer = 1 << 20;
const maxSeenAudioKeys = 2_048;
const defaultHandshakeTimeoutMs = 5_000;
const defaultSessionTimeoutMs = 15_000;
const defaultBargeInAckTimeoutMs = 3_000;
const idleSpeechSilenceClearMs = 1_500;
const listenStateSilenceClearMs = 800;
const maxHistoryMessages = 20;
const maxHistoryMessageChars = 600;

export interface PolystrataLiveOptions {
  readonly url: string;
  readonly apiKey?: string;
  readonly setup: LiveSetup | Promise<LiveSetup>;
  readonly handshakeTimeoutMs?: number;
  readonly sessionTimeoutMs?: number;
  readonly bargeInAckTimeoutMs?: number;
  readonly now?: () => number;
}

function parseUnitIndex(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) && value >= 0
    ? value
    : undefined;
}

function toBuffer(raw: WebSocket.RawData): Buffer {
  if (Buffer.isBuffer(raw)) return raw;
  if (Array.isArray(raw)) return Buffer.concat(raw);
  return Buffer.from(raw);
}

function isJpegFrame(bytes: Uint8Array): boolean {
  return (
    bytes.byteLength >= 4 &&
    bytes.byteLength <= maxVideoFrameBytes &&
    bytes[0] === 0xff &&
    bytes[1] === 0xd8
  );
}

function eventBytes(event: LiveEvent): number {
  if (event.type === "audio_delta") return event.pcm.byteLength;
  if (
    event.type === "text_delta" ||
    event.type === "transcript_delta" ||
    event.type === "transcript_completed"
  ) {
    return event.text.length * 2;
  }
  return 64;
}

function buildSystemPrompt(setup: LiveSetup): string {
  const base = setup.instructions.trim();
  const entries = setup.history
    .map((message) => ({
      role: message.role === "user" ? "User" : "Assistant",
      text: message.text.trim(),
    }))
    .filter((message) => message.text.length > 0)
    .slice(-maxHistoryMessages);
  if (entries.length === 0) return base;
  const lines = entries.map((entry) => {
    const clipped =
      entry.text.length > maxHistoryMessageChars
        ? `${entry.text.slice(0, maxHistoryMessageChars)}...`
        : entry.text;
    return `${entry.role}: ${clipped}`;
  });
  return `${base}\n\n## Recent Call History\nReference only from earlier in this call; do not recap unless asked.\n${lines.join("\n")}`;
}

/**
 * Full-duplex realtime adapter for PolyStrata `/v1/realtime` endpoints
 * (16 kHz PCM16 + JPEG uplink, 24 kHz PCM16 + JSON event downlink).
 */
export class PolystrataLiveSession implements LiveSession {
  readonly #socket: WebSocket;
  readonly #now: () => number;
  readonly #bargeInAckTimeoutMs: number;
  readonly #queue: LiveEvent[] = [];
  readonly #waiters: Array<() => void> = [];
  readonly #pendingToolCallIds = new Set<string>();
  readonly #pendingAcousticUnits = new Set<number>();
  readonly #completedAcousticUnits = new Set<number>();
  readonly #pendingAudioKeys = new Map<
    string,
    { readonly unitIndex: number; readonly eos: boolean }
  >();
  readonly #seenAudioKeys = new Set<string>();
  #queuedBytes = 0;
  #ended = false;
  #closing = false;
  #opened = false;
  #muted = false;
  #ready = false;
  #hasT2w = true;
  #failure?: LiveSessionError;
  #resampler?: (frame: Int16Array) => Int16Array;
  #turnSeq = 0;
  #callSeq = 0;
  #activeUserItemId?: string;
  #userSpeaking = false;
  #silenceSinceMs?: number;
  #activeUpdateId?: string;
  #awaitingBargeInAck = false;
  #bargeInAckTimer?: ReturnType<typeof setTimeout>;
  #responseOpen = false;
  #audioStarted = false;
  #sawTurnEos = false;
  #turnEosUnitIndex?: number;
  #postEosListenUnits = 0;
  #sawTtsAudioEos = false;
  #responseMaxUnitIndex?: number;
  #toolReplyFloorUnitIndex?: number;
  #pendingToolReplyCommit = false;
  #sawToolRoundListen = false;
  #resolveOpen?: () => void;
  #rejectOpen?: (error: LiveSessionError) => void;
  #resolveReady?: () => void;
  #rejectReady?: (error: LiveSessionError) => void;
  #rejectEarly?: (error: LiveSessionError) => void;

  private constructor(
    socket: WebSocket,
    now: () => number,
    bargeInAckTimeoutMs: number,
  ) {
    this.#socket = socket;
    this.#now = now;
    this.#bargeInAckTimeoutMs = bargeInAckTimeoutMs;
    socket.once("open", () => {
      this.#opened = true;
      const resolve = this.#resolveOpen;
      this.#resolveOpen = undefined;
      this.#rejectOpen = undefined;
      resolve?.();
    });
    socket.once("unexpected-response", (_request, response) => {
      const status = response.statusCode ?? 0;
      response.resume();
      this.#fail(`polystrata_http_${status}`, status === 429 || status >= 500);
    });
    socket.on("message", (raw, isBinary) => {
      if (this.#ended || this.#closing) return;
      const buf = toBuffer(raw);
      if (isBinary) {
        this.#handleBinary(buf);
        return;
      }
      let parsed: unknown;
      try {
        parsed = JSON.parse(buf.toString("utf8"));
      } catch {
        this.#fail("polystrata_invalid_frame", false);
        return;
      }
      if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
        this.#fail("polystrata_invalid_frame", false);
        return;
      }
      this.#handleJson(parsed as Record<string, unknown>);
    });
    socket.on("close", (code: number, reason: Buffer) => {
      if (this.#closing) {
        this.#end();
        return;
      }
      const detail =
        `${code} ${reason.toString("utf8").replace(/\s+/g, " ").slice(0, 120)}`.trim();
      this.#fail(
        this.#opened ? "polystrata_disconnected" : "polystrata_connect_failed",
        true,
        detail,
      );
    });
    socket.on("error", (error: Error) => {
      if (this.#closing) return;
      const code = this.#opened
        ? "polystrata_disconnected"
        : /timed? ?out/i.test(error.message)
          ? "polystrata_connect_timeout"
          : "polystrata_connect_failed";
      this.#fail(code, true, error.message.replace(/\s+/g, " ").slice(0, 120));
    });
  }

  static async open(
    options: PolystrataLiveOptions,
  ): Promise<PolystrataLiveSession> {
    const validatedUrl = validatePolystrataLiveUrl(options.url);
    const apiKey = options.apiKey?.trim() || undefined;
    const setupPromise = Promise.resolve(options.setup);
    // Avoid unhandled rejection if the WebSocket fails before setup resolves.
    setupPromise.catch(() => undefined);

    const socket = new WebSocket(validatedUrl, {
      ...(apiKey ? { headers: { Authorization: `Bearer ${apiKey}` } } : {}),
      handshakeTimeout: options.handshakeTimeoutMs ?? defaultHandshakeTimeoutMs,
      perMessageDeflate: false,
      maxPayload: 8 << 20,
    });

    // Attach message/close/error listeners synchronously before the handshake
    // resolves so an immediate server error frame (e.g. session_busy) arriving
    // in the same TCP read as HTTP 101 is never lost.
    const session = new PolystrataLiveSession(
      socket,
      options.now ?? (() => Date.now()),
      options.bargeInAckTimeoutMs ?? defaultBargeInAckTimeoutMs,
    );
    const opened = new Promise<void>((resolve, reject) => {
      session.#resolveOpen = resolve;
      session.#rejectOpen = reject;
    });

    try {
      await opened;
      const earlyAbort = new Promise<never>((_resolve, reject) => {
        session.#rejectEarly = reject;
      });
      earlyAbort.catch(() => undefined);
      if (session.#failure) throw session.#failure;
      if (session.#ended || socket.readyState !== WebSocket.OPEN) {
        throw new LiveSessionError("polystrata_disconnected", true);
      }
      const setup = await Promise.race([setupPromise, earlyAbort]);
      session.#rejectEarly = undefined;
      await session.#start(
        setup,
        options.sessionTimeoutMs ?? defaultSessionTimeoutMs,
      );
    } catch (error) {
      session.#resolveOpen = undefined;
      session.#rejectOpen = undefined;
      session.#rejectEarly = undefined;
      session.#closing = true;
      session.#end();
      socket.terminate();
      throw error;
    }
    return session;
  }

  async #start(setup: LiveSetup, timeoutMs: number): Promise<void> {
    if (this.#failure) throw this.#failure;
    if (this.#ended || this.#socket.readyState !== WebSocket.OPEN) {
      throw new LiveSessionError("polystrata_disconnected", true);
    }
    const ready = new Promise<void>((resolve, reject) => {
      this.#resolveReady = resolve;
      this.#rejectReady = reject;
    });
    const timer = setTimeout(() => {
      this.#rejectStart(
        new LiveSessionError("polystrata_session_timeout", true),
      );
    }, timeoutMs);
    try {
      this.#sendJson({
        type: "session.start",
        input_mode: "omni",
        system_prompt: buildSystemPrompt(setup),
        tools: setup.tools.map((tool) => ({
          type: "function",
          name: tool.name,
          description: tool.description,
          parameters: tool.parameters,
        })),
        enable_thinking: false,
        kv_slide_enabled: true,
        vision_dedup: true,
        async_acoustic: true,
      });
      await ready;
    } finally {
      clearTimeout(timer);
      this.#resolveReady = undefined;
      this.#rejectReady = undefined;
    }
  }

  #rejectStart(error: LiveSessionError) {
    const rejectOpen = this.#rejectOpen;
    const rejectEarly = this.#rejectEarly;
    const rejectReady = this.#rejectReady;
    this.#resolveOpen = undefined;
    this.#rejectOpen = undefined;
    this.#rejectEarly = undefined;
    this.#resolveReady = undefined;
    this.#rejectReady = undefined;
    rejectOpen?.(error);
    rejectEarly?.(error);
    rejectReady?.(error);
  }

  appendAudio(frame: Int16Array, meta?: LiveAudioFrameMeta): void {
    if (this.#muted || this.#ended || this.#closing) return;
    if (meta?.vadActivities && meta.vadActivities.length > 0) {
      const hasSpeech = meta.vadActivities.some((activity) => activity.speech);
      if (hasSpeech) {
        this.#userSpeaking = true;
        this.#silenceSinceMs = undefined;
        if (this.#activeUserItemId === undefined) {
          this.#turnSeq += 1;
          const itemId = `ps-turn-${this.#turnSeq}`;
          this.#activeUserItemId = itemId;
          this.#push({
            type: "speech_started",
            itemId,
            source: "shared_vad",
          });
        }
      } else {
        this.#userSpeaking = false;
        this.#silenceSinceMs ??= this.#now();
        this.#maybeClearIdleSpeech(idleSpeechSilenceClearMs);
      }
    } else if (meta?.gatedSilence) {
      this.#userSpeaking = false;
      this.#silenceSinceMs ??= this.#now();
      this.#maybeClearIdleSpeech(idleSpeechSilenceClearMs);
    }
    if (this.#socket.readyState !== WebSocket.OPEN) return;
    const pcm16k =
      meta?.pcm16k ?? (this.#resampler ??= createDetectorResampler())(frame);
    if (pcm16k.length === 0) return;
    if (this.#socket.bufferedAmount > maximumSendBuffer) {
      this.#fail("polystrata_input_backlog", true);
      return;
    }
    const packet = Buffer.allocUnsafe(1 + pcm16k.byteLength);
    packet[0] = binaryTagAudioUplink;
    Buffer.from(pcm16k.buffer, pcm16k.byteOffset, pcm16k.byteLength).copy(
      packet,
      1,
    );
    this.#socket.send(packet, { binary: true });
  }

  appendVideoFrame(jpeg: Uint8Array, _meta?: LiveVideoFrameMeta): void {
    if (
      this.#ended ||
      this.#closing ||
      this.#socket.readyState !== WebSocket.OPEN ||
      !isJpegFrame(jpeg)
    ) {
      return;
    }
    // Drop video frames when the socket send buffer is congested so audio stays live.
    if (this.#socket.bufferedAmount > maximumSendBuffer) return;
    const packet = Buffer.allocUnsafe(1 + jpeg.byteLength);
    packet[0] = binaryTagVideoUplink;
    packet.set(jpeg, 1);
    this.#socket.send(packet, { binary: true });
  }

  mute(): void {
    this.#muted = true;
    this.#userSpeaking = false;
    this.#silenceSinceMs ??= this.#now();
  }

  unmute(): void {
    this.#muted = false;
  }

  cancel(options?: { playedMs?: number; localSpeech?: boolean }): void {
    const playedMs = Math.max(0, Math.round(options?.playedMs ?? 0));
    if (!this.#ended && !this.#awaitingBargeInAck) {
      if (this.#sendJson({ type: "control.barge_in", played_ms: playedMs })) {
        this.#awaitingBargeInAck = true;
        this.#clearBargeInAckTimer();
        this.#bargeInAckTimer = setTimeout(() => {
          if (!this.#ended && this.#awaitingBargeInAck) {
            this.#bargeInAckTimer = undefined;
            this.#fail("polystrata_barge_in_timeout", true);
          }
        }, this.#bargeInAckTimeoutMs);
        this.#bargeInAckTimer.unref?.();
      }
    }
    this.#pendingToolCallIds.clear();
    this.#pendingAcousticUnits.clear();
    this.#completedAcousticUnits.clear();
    this.#pendingAudioKeys.clear();
    this.#sawTurnEos = false;
    this.#turnEosUnitIndex = undefined;
    this.#postEosListenUnits = 0;
    this.#sawTtsAudioEos = false;
    this.#responseMaxUnitIndex = undefined;
    this.#toolReplyFloorUnitIndex = undefined;
    this.#pendingToolReplyCommit = false;
    this.#sawToolRoundListen = false;
    if (this.#responseOpen) {
      this.#finishResponse(true);
    } else if (this.#activeUpdateId !== undefined) {
      const updateId = this.#activeUpdateId;
      this.#activeUpdateId = undefined;
      this.#push({ type: "response_finished", canceled: true, updateId });
    }
  }

  respond(): void {
    this.#sendJson({ type: "unit.commit" });
  }

  note(text: string): void {
    this.#sendJson({ type: "input.text", text });
  }

  tell(cue: string, _allowTools: boolean, id: string): void {
    this.#activeUpdateId = id;
    this.#push({ type: "update_accepted", id });
    this.#sendJson({ type: "input.text", text: cue });
    this.#sendJson({ type: "unit.commit" });
  }

  repeatUpdate(id: string, _allowTools: boolean): void {
    this.#activeUpdateId = id;
    this.#push({ type: "update_accepted", id });
    this.#sendJson({ type: "unit.commit" });
  }

  sendToolResults(
    results: Array<{ callId: string; output: string }>,
    options?: { reply?: boolean },
  ): void {
    const matched = results.filter((result) =>
      this.#pendingToolCallIds.has(result.callId),
    );
    if (matched.length === 0) return;
    for (const result of matched) {
      if (!this.#pendingToolCallIds.delete(result.callId)) continue;
      this.#sendJson({
        type: "input.tool_result",
        tool_call_id: result.callId,
        content: result.output,
      });
    }
    if (this.#pendingToolCallIds.size > 0) return;
    if (options?.reply === false) {
      this.#pendingToolReplyCommit = false;
      this.#maybeFinishResponse();
      return;
    }
    if (this.#sawTurnEos || this.#sawToolRoundListen) {
      this.#commitToolReply();
    } else {
      this.#pendingToolReplyCommit = true;
    }
  }

  setSpeed(_speed: number): boolean {
    return false;
  }

  abandon(code: string): void {
    this.#fail(code, true);
  }

  async *events(): AsyncIterable<LiveEvent> {
    for (;;) {
      const event = this.#queue.shift();
      if (event) {
        this.#queuedBytes -= eventBytes(event);
        yield event;
        continue;
      }
      if (this.#ended) break;
      await new Promise<void>((resolve) => this.#waiters.push(resolve));
    }
    if (this.#failure) throw this.#failure;
  }

  async close(): Promise<void> {
    if (this.#closing || this.#ended) return;
    this.#closing = true;
    this.#clearBargeInAckTimer();
    if (this.#socket.readyState === WebSocket.OPEN) {
      this.#sendJson({ type: "session.close" });
      this.#socket.close(1000);
    } else if (this.#socket.readyState === WebSocket.CONNECTING) {
      this.#socket.terminate();
    }
    this.#end();
  }

  #clearBargeInAckTimer() {
    if (this.#bargeInAckTimer !== undefined) {
      clearTimeout(this.#bargeInAckTimer);
      this.#bargeInAckTimer = undefined;
    }
  }

  #sendJson(payload: object): boolean {
    if (this.#ended || this.#socket.readyState !== WebSocket.OPEN) return false;
    if (this.#socket.bufferedAmount > maximumSendBuffer) {
      this.#fail("polystrata_input_backlog", true);
      return false;
    }
    this.#socket.send(JSON.stringify(payload));
    return true;
  }

  #push(event: LiveEvent) {
    if (this.#ended) return;
    const bytes = eventBytes(event);
    if (
      this.#queue.length >= maximumQueuedEvents ||
      this.#queuedBytes + bytes > maximumQueuedBytes
    ) {
      this.#fail("polystrata_output_backlog", true);
      return;
    }
    this.#queue.push(event);
    this.#queuedBytes += bytes;
    this.#wake();
  }

  #wake() {
    for (const resolve of this.#waiters.splice(0)) resolve();
  }

  #fail(code: string, transient: boolean, detail = "") {
    this.#clearBargeInAckTimer();
    if (this.#ended) return;
    const error = new LiveSessionError(code, transient, detail);
    this.#failure ??= error;
    this.#rejectStart(this.#failure);
    this.#end();
    this.#socket.terminate();
  }

  #end() {
    this.#clearBargeInAckTimer();
    if (this.#ended) return;
    this.#ended = true;
    this.#wake();
  }

  #recordAudioKey(key: string) {
    if (this.#seenAudioKeys.size >= maxSeenAudioKeys) {
      const oldest = this.#seenAudioKeys.values().next().value;
      if (oldest !== undefined) this.#seenAudioKeys.delete(oldest);
    }
    this.#seenAudioKeys.add(key);
  }

  #maybeClearIdleSpeech(minSilenceMs: number) {
    if (
      this.#activeUserItemId === undefined ||
      this.#responseOpen ||
      this.#userSpeaking ||
      this.#silenceSinceMs === undefined
    ) {
      return;
    }
    if (this.#now() - this.#silenceSinceMs < minSilenceMs) return;
    const itemId = this.#activeUserItemId;
    this.#activeUserItemId = undefined;
    this.#silenceSinceMs = undefined;
    this.#push({ type: "transcript_completed", itemId, text: "" });
  }

  /**
   * Anchors a user turn before the model's first response output so TeamHub
   * receives a persisted user turn marker before SaveReply runs.
   */
  #ensureResponseStarted(): boolean {
    const isUpdate = this.#activeUpdateId !== undefined;
    if (this.#responseOpen) return isUpdate;
    if (!isUpdate) {
      if (this.#activeUserItemId === undefined) {
        this.#turnSeq += 1;
        this.#activeUserItemId = `ps-turn-${this.#turnSeq}`;
      }
      const itemId = this.#activeUserItemId;
      this.#activeUserItemId = undefined;
      this.#silenceSinceMs = undefined;
      this.#push({
        type: "transcript_completed",
        itemId,
        text: "(Voice input)",
        continuationOf: null,
      });
      this.#push({ type: "response_started" });
    }
    this.#responseOpen = true;
    this.#audioStarted = false;
    this.#sawTurnEos = false;
    this.#turnEosUnitIndex = undefined;
    this.#postEosListenUnits = 0;
    this.#sawTtsAudioEos = false;
    this.#responseMaxUnitIndex = undefined;
    this.#toolReplyFloorUnitIndex = undefined;
    this.#pendingToolReplyCommit = false;
    this.#sawToolRoundListen = false;
    return isUpdate;
  }

  #resetResponseState() {
    this.#responseOpen = false;
    this.#audioStarted = false;
    this.#sawTurnEos = false;
    this.#turnEosUnitIndex = undefined;
    this.#postEosListenUnits = 0;
    this.#sawTtsAudioEos = false;
    this.#responseMaxUnitIndex = undefined;
    this.#toolReplyFloorUnitIndex = undefined;
    this.#pendingToolReplyCommit = false;
    this.#sawToolRoundListen = false;
    this.#pendingAcousticUnits.clear();
    this.#completedAcousticUnits.clear();
    this.#pendingAudioKeys.clear();
    this.#activeUpdateId = undefined;
    this.#seenAudioKeys.clear();
  }

  #noteUnitIndex(unitIndex: number | undefined) {
    if (
      unitIndex === undefined ||
      !Number.isFinite(unitIndex) ||
      unitIndex < 0
    ) {
      return;
    }
    this.#responseMaxUnitIndex =
      this.#responseMaxUnitIndex === undefined
        ? unitIndex
        : Math.max(this.#responseMaxUnitIndex, unitIndex);
  }

  #isStaleToolRoundUnit(unitIndex: number | undefined): boolean {
    return (
      unitIndex !== undefined &&
      unitIndex >= 0 &&
      this.#toolReplyFloorUnitIndex !== undefined &&
      unitIndex <= this.#toolReplyFloorUnitIndex
    );
  }

  #commitToolReply(): void {
    this.#pendingToolReplyCommit = false;
    this.#sawToolRoundListen = false;
    if (this.#responseMaxUnitIndex !== undefined) {
      this.#toolReplyFloorUnitIndex =
        this.#toolReplyFloorUnitIndex === undefined
          ? this.#responseMaxUnitIndex
          : Math.max(this.#toolReplyFloorUnitIndex, this.#responseMaxUnitIndex);
    }
    this.#sawTurnEos = false;
    this.#turnEosUnitIndex = undefined;
    this.#postEosListenUnits = 0;
    this.#sawTtsAudioEos = false;
    this.#pendingAcousticUnits.clear();
    this.#completedAcousticUnits.clear();
    this.#pendingAudioKeys.clear();
    this.#seenAudioKeys.clear();
    this.#sendJson({ type: "unit.commit" });
  }

  #clearAcousticUnitsThrough(unitIndex: number) {
    for (const unit of this.#pendingAcousticUnits) {
      if (unit <= unitIndex) {
        this.#pendingAcousticUnits.delete(unit);
        this.#completedAcousticUnits.add(unit);
      }
    }
    this.#completedAcousticUnits.add(unitIndex);
  }

  #completeAudioUnit(unitIndex: number, eos: boolean) {
    if (unitIndex >= 0) {
      if (eos) {
        this.#clearAcousticUnitsThrough(unitIndex);
      } else {
        this.#pendingAcousticUnits.delete(unitIndex);
        this.#completedAcousticUnits.add(unitIndex);
      }
    }
    if (eos) {
      this.#sawTtsAudioEos = true;
    }
    this.#maybeFinishResponse();
  }

  #finishResponse(canceled: boolean) {
    if (!this.#responseOpen) return;
    const hadAudio = this.#audioStarted;
    const updateId = this.#activeUpdateId;
    this.#resetResponseState();
    if (!canceled && hadAudio) {
      this.#push({ type: "audio_done" });
    }
    this.#push({
      type: "response_finished",
      canceled,
      ...(updateId ? { updateId } : {}),
    });
  }

  #maybeFinishResponse(allowListenFallback = false) {
    if (!this.#responseOpen) return;
    const audioPending =
      this.#pendingAcousticUnits.size > 0 || this.#pendingAudioKeys.size > 0;
    if (this.#pendingToolCallIds.size > 0) {
      if (this.#audioStarted && this.#sawTtsAudioEos && !audioPending) {
        this.#audioStarted = false;
        this.#push({ type: "audio_done" });
      }
      return;
    }
    if (this.#pendingToolReplyCommit) return;
    if (!this.#sawTurnEos) return;
    if (audioPending) return;
    if (!allowListenFallback && this.#hasT2w && !this.#sawTtsAudioEos) {
      return;
    }
    this.#finishResponse(false);
  }

  #handleBinary(buf: Buffer) {
    if (this.#awaitingBargeInAck) return;
    if (
      buf.byteLength < audioDownlinkHeaderBytes ||
      buf[0] !== binaryTagAudioDownlink ||
      (buf.byteLength - audioDownlinkHeaderBytes) % 2 !== 0
    ) {
      return;
    }
    const unitIndex = buf.readUInt32LE(1);
    const seq = buf.readUInt32LE(5);
    const key = `${unitIndex}:${seq}`;
    const pcmBytes = buf.byteLength - audioDownlinkHeaderBytes;
    if (pcmBytes > 0) {
      // Header is 9 bytes (odd offset), so copy PCM16 payload into an aligned buffer.
      const aligned = new Uint8Array(pcmBytes);
      aligned.set(buf.subarray(audioDownlinkHeaderBytes));
      const pcm = new Int16Array(
        aligned.buffer,
        aligned.byteOffset,
        pcmBytes / 2,
      );
      const isUpdate = this.#ensureResponseStarted();
      if (!this.#audioStarted) {
        this.#audioStarted = true;
        this.#push({ type: "audio_started", update: isUpdate });
      }
      this.#push({ type: "audio_delta", pcm });
    }
    if (this.#isStaleToolRoundUnit(unitIndex)) return;
    if (this.#responseOpen) this.#noteUnitIndex(unitIndex);
    this.#recordAudioKey(key);
    const entry = this.#pendingAudioKeys.get(key);
    if (entry !== undefined) {
      this.#pendingAudioKeys.delete(key);
      this.#completeAudioUnit(entry.unitIndex, entry.eos);
    } else {
      this.#pendingAcousticUnits.delete(unitIndex);
      this.#completedAcousticUnits.add(unitIndex);
      this.#maybeFinishResponse();
    }
  }

  #handleJson(msg: Record<string, unknown>) {
    const type = typeof msg.type === "string" ? msg.type : "";
    switch (type) {
      case "session.ready": {
        if (msg.has_t2w === false || msg.has_tts === false) {
          this.#hasT2w = false;
        }
        if (!this.#ready) {
          this.#ready = true;
          const resolve = this.#resolveReady;
          this.#resolveReady = undefined;
          this.#rejectReady = undefined;
          resolve?.();
        }
        return;
      }
      case "barge_in.ack": {
        this.#awaitingBargeInAck = false;
        this.#clearBargeInAckTimer();
        return;
      }
      case "context.slid":
        return;
      case "session.closed": {
        if (this.#closing) {
          this.#end();
          return;
        }
        const reason =
          typeof msg.reason === "string"
            ? msg.reason.slice(0, 120)
            : "session_closed";
        this.#fail("polystrata_disconnected", true, reason);
        return;
      }
      case "error": {
        const code =
          typeof msg.code === "string" && msg.code.trim()
            ? msg.code.trim()
            : "polystrata_error";
        const detail =
          typeof msg.message === "string" ? msg.message.slice(0, 256) : "";
        if (!this.#ready) {
          const error = new LiveSessionError(code, false, detail);
          this.#failure ??= error;
          this.#rejectStart(this.#failure);
          this.#end();
          this.#socket.terminate();
          return;
        }
        this.#push({ type: "provider_error", code, detail });
        return;
      }
    }

    if (this.#awaitingBargeInAck) return;

    switch (type) {
      case "text.delta": {
        const channel =
          typeof msg.channel === "string" ? msg.channel : undefined;
        if (channel === "think") return;
        if (channel !== undefined && channel !== "speak") return;
        const text = typeof msg.text === "string" ? msg.text : "";
        if (!text) return;
        const isUpdate = this.#ensureResponseStarted();
        this.#sawToolRoundListen = false;
        this.#noteUnitIndex(parseUnitIndex(msg.unit_index));
        this.#push({ type: "text_delta", text, update: isUpdate });
        return;
      }
      case "tool.call": {
        const name = typeof msg.name === "string" ? msg.name.trim() : "";
        if (!name) return;
        const callId =
          typeof msg.tool_call_id === "string" && msg.tool_call_id.trim()
            ? msg.tool_call_id.trim()
            : typeof msg.call_id === "string" && msg.call_id.trim()
              ? msg.call_id.trim()
              : typeof msg.id === "string" && msg.id.trim()
                ? msg.id.trim()
                : `ps-call-${++this.#callSeq}`;
        const args =
          typeof msg.arguments === "string"
            ? msg.arguments
            : JSON.stringify(msg.arguments ?? {});
        const call: LiveFunctionCall = { callId, name, arguments: args };
        const isUpdate = this.#ensureResponseStarted();
        this.#sawToolRoundListen = false;
        this.#noteUnitIndex(parseUnitIndex(msg.unit_index));
        this.#pendingToolCallIds.add(callId);
        this.#push({
          type: "function_calls",
          calls: [call],
          update: isUpdate,
        });
        return;
      }
      case "tts.codes":
        return;
      case "tts.audio": {
        const rawUnitIndex = parseUnitIndex(msg.unit_index);
        if (this.#isStaleToolRoundUnit(rawUnitIndex)) return;
        if (this.#responseOpen) this.#noteUnitIndex(rawUnitIndex);
        const unitIndex = rawUnitIndex ?? -1;
        const seq =
          typeof msg.seq === "number" && Number.isFinite(msg.seq)
            ? msg.seq
            : -1;
        const eos = msg.eos === true;
        const hasBinary =
          typeof msg.bytes === "number"
            ? msg.bytes > 0
            : typeof msg.samples === "number"
              ? msg.samples > 0
              : true;
        const key = `${unitIndex}:${seq}`;
        if (
          !hasBinary ||
          unitIndex < 0 ||
          seq < 0 ||
          this.#seenAudioKeys.has(key)
        ) {
          this.#pendingAudioKeys.delete(key);
          this.#completeAudioUnit(unitIndex, eos);
        } else {
          this.#pendingAudioKeys.set(key, { unitIndex, eos });
        }
        return;
      }
      case "turn.eos": {
        const unitIndex = parseUnitIndex(msg.unit_index);
        if (this.#isStaleToolRoundUnit(unitIndex)) return;
        if (!this.#responseOpen && this.#activeUpdateId !== undefined) {
          const updateId = this.#activeUpdateId;
          this.#activeUpdateId = undefined;
          this.#push({ type: "response_finished", canceled: false, updateId });
          return;
        }
        if (this.#responseOpen) this.#noteUnitIndex(unitIndex);
        this.#sawTurnEos = true;
        this.#turnEosUnitIndex = unitIndex;
        this.#postEosListenUnits = 0;
        this.#sawToolRoundListen = false;
        if (
          this.#pendingToolReplyCommit &&
          this.#pendingToolCallIds.size === 0
        ) {
          this.#commitToolReply();
          return;
        }
        this.#maybeFinishResponse();
        return;
      }
      case "unit.state": {
        const unitIndex = parseUnitIndex(msg.unit_index);
        if (this.#isStaleToolRoundUnit(unitIndex)) return;
        if (this.#responseOpen) this.#noteUnitIndex(unitIndex);
        const action = typeof msg.action === "string" ? msg.action : undefined;
        const acousticQueued =
          msg.acoustic_queued === true ||
          (typeof msg.acoustic_queued === "number" && msg.acoustic_queued > 0);
        if (
          this.#hasT2w &&
          acousticQueued &&
          unitIndex !== undefined &&
          !this.#completedAcousticUnits.has(unitIndex)
        ) {
          this.#pendingAcousticUnits.add(unitIndex);
          return;
        }
        if (action === "listen" && !acousticQueued) {
          if (this.#responseOpen) {
            if (this.#sawTurnEos && this.#pendingToolCallIds.size === 0) {
              if (
                this.#pendingAcousticUnits.size === 0 &&
                this.#pendingAudioKeys.size === 0
              ) {
                this.#maybeFinishResponse(true);
              } else if (
                this.#turnEosUnitIndex === undefined ||
                (unitIndex !== undefined && unitIndex > this.#turnEosUnitIndex)
              ) {
                this.#postEosListenUnits += 1;
                if (this.#postEosListenUnits >= 2) {
                  this.#pendingAcousticUnits.clear();
                  this.#pendingAudioKeys.clear();
                  this.#maybeFinishResponse(true);
                }
              }
            } else if (!this.#sawTurnEos) {
              if (
                this.#pendingToolReplyCommit &&
                this.#pendingToolCallIds.size === 0
              ) {
                this.#commitToolReply();
              } else if (this.#pendingToolCallIds.size > 0) {
                this.#sawToolRoundListen = true;
              }
            }
          } else {
            this.#maybeClearIdleSpeech(listenStateSilenceClearMs);
          }
        }
        return;
      }
    }
  }
}
