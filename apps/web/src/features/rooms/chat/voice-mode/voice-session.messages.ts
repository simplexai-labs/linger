import { defineMessages } from "@/i18n/messages";

/** Why a Voice Mode session stopped or could not start, as shown to the person. */
export const voiceSessionMessages = defineMessages("voiceSession", {
  // The session as a whole.
  sessionLimit: "Voice Mode reached its session limit. Exit and start again.",
  inputAhead:
    "Voice input is ahead of message delivery. Your draft is kept; retry or exit to review it.",
  couldNotContinue: "Voice Mode could not continue. Your text has been kept.",
  microphoneOtherTab: "The microphone is active in another tab.",
  authorizationChanged: "Voice Mode authorization changed.",

  // Dictation.
  transcriptionUnavailable: "Voice transcription is unavailable.",
  dictationNotConfirmed:
    "The server did not confirm a chat-only voice session.",
  connectionLost: "Voice connection was lost. Your unsent text is kept.",
  recognitionDisconnected:
    "Voice recognition disconnected. Your unsent text is kept.",
  microphoneDisconnectedKept:
    "Microphone disconnected. Your unsent text is kept.",
  accessLost: "Voice access was lost. Your unsent text is kept.",
  runtimeUnavailable:
    "Voice service is temporarily unavailable. Check your connection or speech settings and try again.",
  runtimeNotReady:
    "Voice service did not become ready within {seconds} seconds. Check your connection or speech settings, then try again.",
  finalTextMissing:
    "Final voice text did not arrive. Your draft is kept; try again.",
  shutdownUnconfirmed:
    "Voice shutdown could not confirm the last words. Your draft is kept.",
  identityChanged:
    "Voice input identity changed during shutdown. Your draft is kept.",

  // Live voice.
  liveNotConfirmed: "The server did not confirm a live voice session.",
  liveConnectionLost: "Live voice connection was lost.",
  liveRuntimeDisconnected: "Live voice disconnected.",
  microphoneDisconnected: "Microphone disconnected.",
  liveNotReady: "Live voice did not become ready within {seconds} seconds.",
  continuingAsDictation:
    "Live voice is unavailable right now — switched to voice dictation.",
  continuingAsDictationWithReason: "{reason} Switched to voice dictation.",
});
