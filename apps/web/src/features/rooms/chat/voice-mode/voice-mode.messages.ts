import { defineMessages } from "@/i18n/messages";

/** Voice Mode in the composer. */
export const voiceModeMessages = defineMessages("voiceMode", {
  // The composer button before Voice Mode starts.
  start: "Start Voice Mode",
  finishing: "Finishing Voice Mode",
  finishingHint: "Finishing last words and releasing the microphone",
  onInRoom: "Voice Mode is on in {room}",
  onInAnotherRoom: "Voice Mode is on in another Room",
  liveHint: "Voice Mode: live voice conversation",
  dictationHint: "Voice Mode: sends when you finish speaking",
  keyHint: "Voice Mode: add a Soniox or xAI key to start",
  localSpeechKeyHint:
    "Voice Mode: enable free Local Speech or add an API key to start",
  recordingActiveHint:
    "Meeting recording is active — click to choose whether to switch to Voice Mode",
  waitingForLocalSpeech: "Waiting for speech recognition on this computer…",
  unableToStart: "Unable to start Voice Mode",
  dismissNotice: "Dismiss notice",

  // Confirmation before switching from an active Meeting Recording.
  confirmSwitchRecordingTitle: "Meeting recording in progress",
  confirmSwitchRecordingTitleWithDuration:
    "Meeting recording in progress ({duration})",
  confirmSwitchRecordingBody:
    "Starting Voice Mode will save and end the current meeting recording.",
  keepRecording: "Keep recording",
  endRecordingAndStartVoice: "End recording & start Voice Mode",

  // The bar that replaces the composer toolbar while Voice Mode is on.
  controls: "Voice Mode controls",
  voiceInput: "Voice input",
  liveVoice: "Live voice",
  elapsedDuration: "Voice Mode duration",
  sendNow: "Send now",
  sendNowHint: "Send what you've said now",
  retry: "Retry voice message",
  retryHint: "Retry the same voice message",
  reconnect: "Try again",
  reconnectHint: "Reconnect Voice Mode",
  interruptReply: "Interrupt reply",
  interruptReplyHint: "Interrupt reply (Space)",
  mute: "Mute microphone",
  muteHint: "Mute microphone (M)",
  unmute: "Unmute microphone",
  unmuteHint: "Unmute microphone (M)",
  replySoundOn: "Turn reply sound on",
  replySoundOff: "Turn reply sound off",
  exit: "Exit Voice Mode",
  exitHint: "Exit Voice Mode (Esc)",

  // Short visible dictation/live status chips in the composer bar.
  shortConnectingMic: "Connecting mic…",
  shortConnectingSpeech: "Connecting…",
  shortLoadingSpeech: "Loading speech model…",
  shortSilentMic: "No audio — check mic",
  shortMuted: "Mic off",
  shortThinking: "Thinking…",
  shortSpeaking: "Speaking",
  shortReconnecting: "Reconnecting ({attempt}/{max})…",
  shortAutoplayBlocked: "Audio blocked",
  enableAudio: "Click to enable audio",

  // What Voice Mode is doing, read to screen readers.
  statusClosing: "Microphone off · Finishing last words…",
  statusConnectingTranscription: "Connecting transcription…",
  statusConnectingMicrophone: "Connecting microphone…",
  statusReconnecting: "Reconnecting Voice Mode ({attempt}/{max})…",
  statusStopped: "Voice input stopped · Exit to review your draft",
  statusPaused: "Microphone off · Draft kept",
  statusMuted: "Microphone muted",
  statusAutoplayBlocked: "Audio playback blocked · Click to enable audio",
  statusFlushing: "Finishing this message… You can keep speaking",
  statusSending: "Sending message… You can keep speaking",
  statusListening: "Listening · Sends when you finish speaking",
  statusLiveListening: "Live voice · Listening",
  statusLiveThinking: "Live voice · Thinking…",
  statusLiveSpeaking: "Live voice · Replying",
  statusLoadingSpeech:
    "Loading speech model… Keep speaking; your words appear once it is ready",
  statusSilentMicrophone:
    "No microphone audio detected · Check microphone permission or restart Linger",
});
