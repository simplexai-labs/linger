import type {
  LocalAudioTrack,
  RemoteParticipant,
  RemoteTrack,
  RemoteTrackPublication,
  Room,
} from "livekit-client";

import { teamHubData } from "@/features/teamhub/teamhub-api";
import { type TeamHubClient } from "@/features/teamhub/teamhub-client";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import type {
  TeamHubVoiceLiveClientEvent,
  TeamHubVoiceLiveRuntimeEvent,
  TeamHubVoiceSession,
} from "@/features/teamhub/teamhub-types";
import {
  VoiceRequestScope,
  waitForVoiceDelay,
} from "@/features/teamhub/voice-request-scope";
import type {
  VoiceModeConnection,
  VoiceModeEvent,
  VoiceModeMicrophone,
} from "../voice-mode-controller";
import {
  acquireVoiceMicrophone,
  bounded,
  closeAbandonedVoiceSession,
  closeVoiceSessionQuietly,
  observeAudioLevel,
  sessionReadinessFailure,
  voiceMicrophoneOptions,
} from "../voice-media-room";
import { describeVoiceAsrFailure } from "@/features/rooms/voice-control/voice-asr-failure";
import { isMicrophoneRefused } from "@/features/rooms/voice-control/microphone-devices";
import {
  VoiceModeDisconnectedError,
  VoiceModeFailureError,
} from "../voice-mode-errors";
import {
  voiceLiveAudioBaseline,
  voiceLiveAudioStatsDelta,
  voiceLiveAudioStatsIntervalMs,
  voiceLiveAudioTotals,
} from "./voice-live-audio-stats";
import { translate } from "@/i18n/language";
import { voiceSessionMessages as m } from "../voice-session.messages";

export const voiceLiveTopic = "linger.voice.live";
export const voiceLiveReplyTrack = "linger-live-reply";
/** The browser's own identity; never a source of replies or events. */
const publisherPrefix = "publisher-";
/** The runtime's "0" while its provider session opens or reconnects. */
const providerReadyAttribute = "linger.voice_provider_ready";

export type VoiceLiveFailureCode =
  | "live_auth_failed"
  | "live_quota_exceeded"
  | "live_unavailable";

/** Maps raw server/runtime Live Voice codes into structured recovery codes. */
export function classifyLiveVoiceFailureCode(
  rawCode: string | undefined,
): VoiceLiveFailureCode {
  const normalized = (rawCode ?? "").trim().toLowerCase();
  if (
    normalized.includes("auth") ||
    normalized.includes("unauthorized") ||
    normalized.includes("forbidden") ||
    normalized.includes("invalid_key") ||
    normalized.includes("key_rejected") ||
    normalized.includes("permission_denied") ||
    normalized.includes("api_key") ||
    /(?:^|\D)(401|403)(?:\D|$)/.test(normalized)
  ) {
    return "live_auth_failed";
  }
  if (
    normalized.includes("quota") ||
    normalized.includes("balance") ||
    normalized.includes("rate_limit") ||
    normalized.includes("limit_exceeded") ||
    normalized.includes("insufficient") ||
    normalized.includes("payment") ||
    /(?:^|\D)(402|429)(?:\D|$)/.test(normalized)
  ) {
    return "live_quota_exceeded";
  }
  return "live_unavailable";
}

function normalizeLiveOpenError(error: unknown): unknown {
  if (
    error instanceof VoiceModeFailureError ||
    error instanceof VoiceModeDisconnectedError ||
    isMicrophoneRefused(error) ||
    (error instanceof DOMException && error.name === "AbortError")
  ) {
    return error;
  }
  if (error instanceof TeamHubError) {
    // Preserve TeamHub 4xx responses (400/401/403/404/409) and their own
    // messages; only provider-unavailable / 5xx responses map to xAI recovery.
    if (
      error.status >= 500 ||
      error.code === "VOICE_MEDIA_UNAVAILABLE" ||
      error.code === "VOICE_PROVIDER_UNAVAILABLE"
    ) {
      return new VoiceModeFailureError(
        describeVoiceAsrFailure("live_unavailable", translate),
        "live_unavailable",
      );
    }
    return error;
  }
  return error;
}

export type VoiceLiveConnection = VoiceModeConnection & {
  voiceSessionId: string;
  /** False once the session failed, is closing, or the Human left. */
  active(): boolean;
  send(event: TeamHubVoiceLiveClientEvent): void;
  /** Silences the reply speaker only; the microphone is unaffected. */
  setSoundOff(soundOff: boolean): void;
  /** Unlocks browser-blocked remote audio playback inside a user gesture. */
  unlockAudio(): Promise<void>;
  /** Immediately silences the current live reply until the next reply begins. */
  interruptReply(): void;
  /** Restores reply speaker routing for subsequent replies after a local interrupt. */
  resumeReplyPlayback(): void;
};

/**
 * Opens a live Voice Mode session: the Human's microphone goes up as today,
 * the live model's reply comes back as one audio track played in this page
 * (so the browser's echo cancellation hears it), and transcripts, subtitles
 * and tool requests arrive as reliable data packets.
 */
export async function openVoiceLive(input: {
  client: TeamHubClient;
  roomId: string;
  acquireMicrophone: () => Promise<() => Promise<void>>;
  deviceId?: string;
  /** Transcripts, in the dictation event shape the controller queues. */
  receive: (event: VoiceModeEvent) => void;
  /** Every other runtime event: replies and tool requests. */
  runtime: (event: TeamHubVoiceLiveRuntimeEvent) => void;
  fail: (error: unknown) => void;
  level: (level: number) => void;
  replyLevel?: (level: number) => void;
  onSilenceChange?: (silent: boolean) => void;
  onAudioPlaybackChanged?: (blocked: boolean) => void;
  onSpeakingChange?: (speaking: boolean) => void;
  microphone?: (microphone: VoiceModeMicrophone | undefined) => void;
  /** The data channel is usable, before runtime readiness completes. */
  channel?: (connection: VoiceLiveConnection) => void;
  /** The reply playback became audible after silence. */
  audible?: () => void;
  /**
   * Whether the live model itself is connected, once the call listens: false
   * while the runtime still opens or reconnects its provider session.
   */
  providerReady?: (ready: boolean) => void;
  /** Runs after capture and playback stop, before the session closes. */
  beforeClose?: () => Promise<void>;
  soundOff: boolean;
  signal: AbortSignal;
}): Promise<VoiceLiveConnection> {
  const requests = new VoiceRequestScope();
  const { client, signal } = input;
  signal.throwIfAborted();
  const livekitModulePromise = import("livekit-client");
  const release = await acquireVoiceMicrophone(input.acquireMicrophone, signal);
  let session: TeamHubVoiceSession | undefined;
  let creating: Promise<TeamHubVoiceSession> | undefined;
  let room: Room | undefined;
  let track: LocalAudioTrack | undefined;
  let meter: (() => void) | undefined;
  let replyTrack: RemoteTrack | undefined;
  let replyAudible = false;
  let replySuppressed = false;
  let audioPlaybackBlocked = false;
  let replyLevelTimer: ReturnType<typeof setInterval> | undefined;
  let audioStats: ReturnType<typeof setInterval> | undefined;
  let audio: HTMLAudioElement | undefined;
  let soundOff = input.soundOff;
  let closed = false;
  let stopping = false;
  let closing: Promise<void> | undefined;
  let activity = false;
  let turns = 0;
  let runtimeIdentity: string | undefined;
  const live = () => !closed && !stopping && !signal.aborted;
  const setAudioPlaybackBlocked = (blocked: boolean) => {
    if (blocked === audioPlaybackBlocked) return;
    audioPlaybackBlocked = blocked;
    input.onAudioPlaybackChanged?.(blocked);
  };
  const stopReplyLevelSampling = () => {
    if (replyLevelTimer !== undefined) {
      clearInterval(replyLevelTimer);
      replyLevelTimer = undefined;
    }
  };
  const startReplyLevelSampling = (fallbackLevel: number) => {
    stopReplyLevelSampling();
    if (!live() || replySuppressed || soundOff) {
      input.replyLevel?.(0);
      return;
    }
    let currentFallback = fallbackLevel > 0 ? fallbackLevel : 0.45;
    input.replyLevel?.(currentFallback);
    if (typeof replyTrack?.getRTCStatsReport !== "function") return;
    let polling = false;
    replyLevelTimer = setInterval(() => {
      if (polling || !live() || !replyAudible || replySuppressed || soundOff) {
        if (!replyAudible || replySuppressed || soundOff) {
          stopReplyLevelSampling();
          input.replyLevel?.(0);
        }
        return;
      }
      const activeReply = replyTrack;
      if (!activeReply) return;
      polling = true;
      void activeReply
        .getRTCStatsReport()
        .then((report) => {
          if (!live() || !replyAudible || replySuppressed || soundOff) return;
          let sampled: number | undefined;
          report?.forEach((stat: Record<string, unknown>) => {
            if (
              stat.type === "inbound-rtp" &&
              stat.kind === "audio" &&
              typeof stat.audioLevel === "number" &&
              Number.isFinite(stat.audioLevel)
            ) {
              sampled = Math.min(1, Math.max(0, stat.audioLevel));
            }
          });
          if (sampled !== undefined) {
            currentFallback = sampled > 0.02 ? sampled : currentFallback * 0.6;
            input.replyLevel?.(currentFallback);
          }
        })
        .catch(() => undefined)
        .finally(() => {
          polling = false;
        });
    }, 100);
  };
  const applyAudioMute = () => {
    if (audio) audio.muted = soundOff || replySuppressed;
  };
  const failed = (error: unknown) => {
    if (live()) input.fail(error);
  };
  // Leaving stops what the Human hears and says at once.
  const stopMedia = () => {
    meter?.();
    meter = undefined;
    track?.stop();
    input.level(0);
    input.replyLevel?.(0);
    input.onSilenceChange?.(false);
    input.onSpeakingChange?.(false);
    setAudioPlaybackBlocked(false);
    input.microphone?.(undefined);
    replyAudible = false;
    replySuppressed = false;
    stopReplyLevelSampling();
    clearInterval(audioStats);
    audioStats = undefined;
    replyTrack = undefined;
    if (audio) {
      audio.srcObject = null;
      audio.remove();
      audio = undefined;
    }
  };
  signal.addEventListener("abort", stopMedia, { once: true });
  const fromRuntime = (participant: RemoteParticipant | undefined) =>
    participant !== undefined &&
    !participant.identity.startsWith(publisherPrefix);
  const receiveData = (
    payload: Uint8Array,
    participant?: RemoteParticipant,
    _kind?: unknown,
    topic?: string,
  ) => {
    if (topic !== voiceLiveTopic || !fromRuntime(participant) || !live())
      return;
    let event: TeamHubVoiceLiveRuntimeEvent;
    try {
      event = JSON.parse(new TextDecoder().decode(payload));
    } catch {
      return;
    }
    if (typeof event?.type !== "string") return;
    activity = true;
    runtimeIdentity = participant!.identity;
    // Offsets only order partials against turns for the controller.
    if (event.type === "user_partial") {
      input.receive({
        kind: "partial",
        text: event.text ?? "",
        endOffsetMs: turns * 2 + 1,
      });
      input.runtime(event);
    } else if (event.type === "user_turn") {
      if (!event.turn_id) return;
      if (replySuppressed) {
        replySuppressed = false;
        applyAudioMute();
      }
      turns += 1;
      input.receive({
        kind: "turn",
        id: event.turn_id,
        text: event.text ?? "",
        endOffsetMs: turns * 2,
      });
    } else if (event.type === "session_failure") {
      if (event.code === "membership_revoked") {
        failed(new Error(translate(m.accessLost)));
        return;
      }
      const code = classifyLiveVoiceFailureCode(event.code);
      failed(
        new VoiceModeFailureError(
          describeVoiceAsrFailure(code, translate),
          code,
        ),
      );
    } else {
      if (
        replySuppressed &&
        (event.type === "playout_done" || event.type === "reply_interrupted")
      ) {
        replySuppressed = false;
        applyAudioMute();
      }
      input.runtime(event);
    }
  };
  const play = (remote: RemoteTrack, mediaRoom?: Room) => {
    if (!live()) return;
    if (!audio) {
      audio = document.createElement("audio");
      audio.autoplay = true;
      audio.hidden = true;
      document.body.append(audio);
    }
    applyAudioMute();
    remote.attach(audio);
    replyTrack = remote;
    replyAudible = false;
    if (mediaRoom?.canPlaybackAudio === false) {
      setAudioPlaybackBlocked(true);
    }
    if (typeof audio.play === "function") {
      void Promise.resolve(audio.play()).catch((err: unknown) => {
        if (!live()) return;
        const isNotAllowed =
          err instanceof Error && err.name === "NotAllowedError";
        if (isNotAllowed || mediaRoom?.canPlaybackAudio === false) {
          setAudioPlaybackBlocked(true);
        }
      });
    }
  };
  try {
    creating = teamHubData(
      client.api.POST("/v0/rooms/{roomId}/voice-sessions", {
        params: { path: { roomId: input.roomId } },
        body: { purpose: "chat_live" },
      }),
    );
    closeAbandonedVoiceSession(client, creating, () => !live());
    const { Room, RoomEvent, Track, createLocalAudioTrack } =
      await livekitModulePromise;
    const creatingTrack = createLocalAudioTrack(
      voiceMicrophoneOptions(input.deviceId),
    );
    void creatingTrack.then(
      (created) => {
        if (closed || signal.aborted) created.stop();
        else track = created;
      },
      () => undefined,
    );
    session = await bounded(creating, 10_000, signal);
    if (session.purpose !== "chat_live")
      throw new Error(translate(m.liveNotConfirmed));
    const sessionId = session.id;
    const credential = await bounded(
      teamHubData(
        client.api.POST(
          "/v0/voice-sessions/{voiceSessionId}/connection-credentials",
          { params: { path: { voiceSessionId: sessionId } } },
        ),
      ),
      5_000,
      signal,
    );
    signal.throwIfAborted();
    const media = new Room({
      adaptiveStream: false,
      disconnectOnPageLeave: true,
      dynacast: false,
    });
    room = media;
    // Only the live reply is ever subscribed; nothing else is heard.
    const subscribe = (
      publication: RemoteTrackPublication,
      participant: RemoteParticipant,
    ) => {
      if (
        publication.trackName === voiceLiveReplyTrack &&
        fromRuntime(participant)
      )
        publication.setSubscribed(true);
    };
    media.on(RoomEvent.TrackPublished, subscribe);
    media.on(RoomEvent.TrackSubscribed, (remote, publication, participant) => {
      if (
        publication.trackName === voiceLiveReplyTrack &&
        fromRuntime(participant)
      ) {
        runtimeIdentity = participant.identity;
        play(remote, media);
      }
    });
    if (RoomEvent.AudioPlaybackStatusChanged) {
      media.on(RoomEvent.AudioPlaybackStatusChanged, () => {
        if (!live()) return;
        setAudioPlaybackBlocked(media.canPlaybackAudio === false);
      });
    }
    // Detect audible reply transitions and remote audio levels from LiveKit's
    // server-computed RTP active-speaker updates plus inbound-rtp stats instead
    // of tapping the remote MediaStreamTrack with a second AudioContext, which
    // can disturb Chromium/macOS WebRTC echo cancellation reference routing.
    media.on(RoomEvent.ActiveSpeakersChanged, (speakers) => {
      if (!live()) return;
      const runtimeSpeaker = speakers.find((speaker) =>
        fromRuntime(speaker as RemoteParticipant),
      ) as (RemoteParticipant & { audioLevel?: number }) | undefined;
      const now = Boolean(runtimeSpeaker) && !replySuppressed;
      if (now && !replyAudible) input.audible?.();
      if (now !== replyAudible) {
        replyAudible = now;
        input.onSpeakingChange?.(now);
      }
      if (now) {
        const speakerLevel =
          typeof runtimeSpeaker?.audioLevel === "number" &&
          Number.isFinite(runtimeSpeaker.audioLevel)
            ? Math.min(1, Math.max(0, runtimeSpeaker.audioLevel))
            : 0.45;
        startReplyLevelSampling(speakerLevel);
      } else {
        stopReplyLevelSampling();
        input.replyLevel?.(0);
      }
    });
    media.on(RoomEvent.DataReceived, receiveData);
    media.on(RoomEvent.Disconnected, () =>
      failed(new VoiceModeDisconnectedError(translate(m.liveConnectionLost))),
    );
    media.on(RoomEvent.MediaDevicesError, failed);
    media.on(RoomEvent.ParticipantDisconnected, (participant) => {
      if (participant.identity === runtimeIdentity)
        failed(
          new VoiceModeFailureError(
            translate(m.liveRuntimeDisconnected),
            "live_unavailable",
          ),
        );
    });
    const [, createdTrack] = await Promise.all([
      bounded(
        media.connect(credential.endpoint, credential.credential, {
          autoSubscribe: false,
        }),
        15_000,
        signal,
      ),
      bounded(creatingTrack, 30_000, signal),
    ]);
    track = createdTrack;
    signal.throwIfAborted();
    if (media.canPlaybackAudio === false) {
      setAudioPlaybackBlocked(true);
    }
    for (const participant of media.remoteParticipants.values())
      for (const publication of participant.trackPublications.values())
        subscribe(publication, participant);
    track.mediaStreamTrack.addEventListener("ended", () =>
      failed(
        new VoiceModeDisconnectedError(translate(m.microphoneDisconnected)),
      ),
    );
    await bounded(
      media.localParticipant.publishTrack(track, {
        source: Track.Source.Microphone,
        dtx: false,
        red: true,
      }),
      10_000,
      signal,
    );
    signal.throwIfAborted();
    meter = observeAudioLevel(track.mediaStreamTrack, input.level, {
      onSilenceChange: input.onSilenceChange,
    });
    const microphone: VoiceModeMicrophone = {
      async setMuted(muted) {
        if (!live() || !track) return;
        if (muted) await track.mute();
        else await track.unmute();
      },
    };
    input.microphone?.(microphone);
    const encoder = new TextEncoder();
    const connection: VoiceLiveConnection = {
      voiceSessionId: sessionId,
      active: live,
      send(event) {
        if (!live()) return;
        void media.localParticipant
          .publishData(encoder.encode(JSON.stringify(event)), {
            reliable: true,
            topic: voiceLiveTopic,
          })
          .catch(() => undefined);
      },
      setSoundOff(next) {
        soundOff = next;
        if (!next) replySuppressed = false;
        applyAudioMute();
        if (next) {
          stopReplyLevelSampling();
          input.replyLevel?.(0);
        }
      },
      async unlockAudio() {
        if (!live()) return;
        let startSucceeded = true;
        if (typeof media.startAudio === "function") {
          try {
            await media.startAudio();
          } catch {
            startSucceeded = false;
          }
        }
        let playSucceeded = true;
        if (
          audio &&
          !soundOff &&
          !replySuppressed &&
          typeof audio.play === "function"
        ) {
          try {
            await audio.play();
          } catch {
            playSucceeded = false;
          }
        }
        setAudioPlaybackBlocked(
          !(
            startSucceeded &&
            playSucceeded &&
            media.canPlaybackAudio !== false
          ),
        );
      },
      interruptReply() {
        if (!live()) return;
        replySuppressed = true;
        if (replyAudible) {
          replyAudible = false;
          input.onSpeakingChange?.(false);
        }
        applyAudioMute();
        stopReplyLevelSampling();
        input.replyLevel?.(0);
      },
      resumeReplyPlayback() {
        if (!replySuppressed) return;
        replySuppressed = false;
        applyAudioMute();
      },
      // The live model ends turns itself; there is nothing to flush.
      async commit() {},
      setMuted: microphone.setMuted,
      close() {
        if (closing) return closing;
        stopping = true;
        stopMedia();
        closing = (async () => {
          try {
            if (track)
              await bounded(
                media.localParticipant
                  .unpublishTrack(track)
                  .then(() => undefined),
                3_000,
              ).catch(() => undefined);
            await input.beforeClose?.();
          } finally {
            closed = true;
            requests.cancel();
            signal.removeEventListener("abort", stopMedia);
            await bounded(media.disconnect(), 3_000).catch(() => undefined);
            try {
              await teamHubData(
                client.api.DELETE("/v0/voice-sessions/{voiceSessionId}", {
                  params: { path: { voiceSessionId: sessionId } },
                  signal: AbortSignal.timeout(5_000),
                  keepalive: true,
                }),
              );
            } finally {
              await bounded(release(), 3_000).catch(() => undefined);
            }
          }
        })();
        return closing;
      },
    };
    // The browser's view of the reply audio goes to the Live worker's log;
    // a reading that fails is skipped and never touches the call.
    let audioTotals = voiceLiveAudioTotals(Date.now(), undefined, undefined);
    // The tracks the previous reading came from: a replaced one starts at zero.
    let readReply: RemoteTrack | undefined;
    let readMicrophone: LocalAudioTrack | undefined;
    let readingStats = false;
    audioStats = setInterval(() => {
      if (readingStats || !live()) return;
      readingStats = true;
      const reply = replyTrack;
      const microphone = track;
      void (async () => {
        try {
          const [replyReport, microphoneReport] = await Promise.all([
            reply?.getRTCStatsReport(),
            microphone?.getRTCStatsReport(),
          ]);
          if (!live()) return;
          const current = voiceLiveAudioTotals(
            Date.now(),
            replyReport,
            microphoneReport,
          );
          const stats = voiceLiveAudioStatsDelta(
            voiceLiveAudioBaseline(audioTotals, {
              reply: reply !== readReply,
              microphone: microphone !== readMicrophone,
            }),
            current,
          );
          audioTotals = current;
          readReply = reply;
          readMicrophone = microphone;
          if (stats) connection.send({ type: "audio_stats", audio: stats });
        } catch {
          // Statistics are diagnostics only.
        } finally {
          readingStats = false;
        }
      })();
    }, voiceLiveAudioStatsIntervalMs);
    input.channel?.(connection);
    const readyDeadline = Date.now() + 15_000;
    // The live Runtime is a visible Agent participant, so its readiness
    // attribute ends the wait without another TeamHub poll. Readiness only
    // starts listening; it never authorizes anything.
    const generation = String(credential.generation);
    const runtimeReady = () =>
      [...media.remoteParticipants.values()].some(
        (participant) =>
          participant.isAgent &&
          participant.attributes["linger.voice_ready_generation"] ===
            generation,
      );
    let wakeReady: (() => void) | undefined;
    let listening = false;
    let providerReady: boolean | undefined;
    // A runtime that never reports its provider is taken as connected.
    const reportProvider = () => {
      const runtime = [...media.remoteParticipants.values()].find(
        (participant) =>
          participant.isAgent &&
          participant.attributes["linger.voice_ready_generation"] ===
            generation,
      );
      // Until the runtime shows here, nothing is known: listening may have
      // started on TeamHub's word before its attributes arrive.
      if (!runtime) return;
      const next = runtime.attributes[providerReadyAttribute] !== "0";
      if (next === providerReady || !live()) return;
      providerReady = next;
      input.providerReady?.(next);
    };
    media.on(RoomEvent.ParticipantAttributesChanged, () => {
      if (runtimeReady()) wakeReady?.();
      if (listening) reportProvider();
    });
    for (;;) {
      if (activity || runtimeReady()) break;
      const ready = new Promise<undefined>((resolve) => {
        wakeReady = () => resolve(undefined);
      });
      const current = await Promise.race([
        requests.run(
          (requestSignal) =>
            teamHubData(
              client.api.GET("/v0/voice-sessions/{voiceSessionId}", {
                params: { path: { voiceSessionId: sessionId } },
                signal: requestSignal,
              }),
            ),
          signal,
        ),
        ready,
      ]);
      if (!current) break;
      if (current.purpose !== "chat_live")
        throw new Error(translate(m.authorizationChanged));
      const failure = sessionReadinessFailure(current);
      if (failure) {
        if (failure === "membership_revoked") {
          throw new Error(translate(m.accessLost));
        }
        const code = classifyLiveVoiceFailureCode(failure);
        throw new VoiceModeFailureError(
          describeVoiceAsrFailure(code, translate),
          code,
        );
      }
      // An event from the runtime proves it is listening, like readiness.
      if (current.input_ready_generation === credential.generation || activity)
        break;
      if (Date.now() >= readyDeadline)
        throw new VoiceModeFailureError(
          translate(m.liveNotReady, { seconds: 15 }),
          "live_unavailable",
        );
      await waitForVoiceDelay(200, signal);
      signal.throwIfAborted();
    }
    listening = true;
    reportProvider();
    return connection;
  } catch (error) {
    closed = true;
    stopping = true;
    requests.cancel();
    stopMedia();
    if (room) await bounded(room.disconnect(), 3_000).catch(() => undefined);
    signal.removeEventListener("abort", stopMedia);
    try {
      // A live session that is still being created must be closed before the
      // caller falls back, because a Human may own only one active session.
      session ??= await bounded(
        creating ?? Promise.reject(new Error("Live session was not created")),
        10_000,
      ).catch(() => undefined);
      if (session) await closeVoiceSessionQuietly(client, session.id);
    } finally {
      await release();
    }
    throw normalizeLiveOpenError(error);
  }
}
