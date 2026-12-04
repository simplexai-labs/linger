import { translate, type Translate } from "@/i18n/language";
import type { Message } from "@/i18n/messages";
import type { VoiceLivePhase } from "./live/voice-live-arbiter";
import type { VoiceModeState } from "./voice-mode-controller";
import { voiceModeMessages } from "./voice-mode.messages";
import { voiceWindowMessages } from "./voice-window.messages";

export const VOICE_MODE_MAX_RECOVERY_ATTEMPTS = 3;

export interface VoiceModePresentation {
  entered: boolean;
  text: string;
  status?: VoiceModeState["status"];
  sending?: boolean;
  flushing?: boolean;
  microphoneActive?: boolean;
  microphoneSilent?: boolean;
  speechLoading?: boolean;
  muted?: boolean;
  mode?: "live" | "dictation";
  livePhase?: VoiceLivePhase;
  recoveryAttempt?: number;
  audioPlaybackBlocked?: boolean;
  error?: string;
  errorCode?: string;
  expectedText?: string;
  sourceId?: string;
  /** The draft that preceded dictation; lets a remounted composer resume. */
  prefix?: string;
}

/**
 * Describes actual state only; the browser does not invent a VAD countdown.
 * Defaults to the active UI language translator so callers that omit `t` stay
 * localized in non-English sessions.
 */
export function voiceModeStatusLabel(
  state: VoiceModePresentation,
  t: Translate = translate,
): string {
  if (state.error) return state.error;
  if (state.status === "closing") return t(voiceModeMessages.statusClosing);
  if (state.status === "connecting") {
    if (state.recoveryAttempt && state.recoveryAttempt > 0) {
      return t(voiceModeMessages.statusReconnecting, {
        attempt: state.recoveryAttempt,
        max: VOICE_MODE_MAX_RECOVERY_ATTEMPTS,
      });
    }
    return state.microphoneActive
      ? t(voiceModeMessages.statusConnectingTranscription)
      : t(voiceModeMessages.statusConnectingMicrophone);
  }
  if (state.status === "error") return t(voiceModeMessages.statusStopped);
  if (!state.entered || state.status === "paused")
    return t(voiceModeMessages.statusPaused);
  if (state.audioPlaybackBlocked)
    return t(voiceModeMessages.statusAutoplayBlocked);
  if (state.muted) return t(voiceModeMessages.statusMuted);
  if (state.flushing) return t(voiceModeMessages.statusFlushing);
  if (state.sending) return t(voiceModeMessages.statusSending);
  if (state.speechLoading) return t(voiceModeMessages.statusLoadingSpeech);
  if (state.microphoneSilent)
    return t(voiceModeMessages.statusSilentMicrophone);
  if (state.mode === "live") {
    if (state.livePhase === "thinking")
      return t(voiceModeMessages.statusLiveThinking);
    if (state.livePhase === "speaking")
      return t(voiceModeMessages.statusLiveSpeaking);
    return t(voiceModeMessages.statusLiveListening);
  }
  return t(voiceModeMessages.statusListening);
}

export interface VoiceWindowCallState {
  muted: boolean;
  silent?: boolean;
  waking?: boolean;
  livePhase?: VoiceLivePhase;
  recoveryAttempt?: number;
}

/**
 * The window's one-line state. A live call says it is waking up until the
 * live model itself is connected, though the microphone may already be heard,
 * and dictation says so while its local speech model loads.
 */
export function voiceWindowStatus(
  state: VoiceModePresentation,
  call: VoiceWindowCallState,
): Message<string> {
  if (state.error || state.status === "error")
    return voiceWindowMessages.statusStopped;
  if (state.status === "closing") return voiceWindowMessages.statusFinishing;
  const recoveryAttempt = call.recoveryAttempt ?? state.recoveryAttempt ?? 0;
  if (state.status === "connecting" && recoveryAttempt > 0)
    return voiceWindowMessages.statusReconnecting;
  if (state.status === "connecting" || state.status === "idle" || call.waking)
    return voiceWindowMessages.statusWakingUp;
  if (!state.entered || state.status === "paused")
    return voiceWindowMessages.statusPaused;
  if (state.speechLoading) return voiceWindowMessages.statusWakingUp;
  if (call.muted) return voiceWindowMessages.statusMicOff;
  if (call.livePhase === "speaking") return voiceWindowMessages.statusSpeaking;
  if (call.livePhase === "thinking") return voiceWindowMessages.statusThinking;
  if (state.sending || state.flushing) return voiceWindowMessages.statusSending;
  if (call.silent) return voiceWindowMessages.statusNoMicAudio;
  return voiceWindowMessages.statusListening;
}

/** Formats `voiceWindowStatus` with attempt interpolation when reconnecting. */
export function formatVoiceWindowStatus(
  state: VoiceModePresentation,
  call: VoiceWindowCallState,
  t: Translate = translate,
): string {
  const message = voiceWindowStatus(state, call);
  if (message === voiceWindowMessages.statusReconnecting) {
    const attempt = call.recoveryAttempt ?? state.recoveryAttempt ?? 1;
    return t(voiceWindowMessages.statusReconnecting, {
      attempt,
      max: VOICE_MODE_MAX_RECOVERY_ATTEMPTS,
    });
  }
  return t(message);
}
