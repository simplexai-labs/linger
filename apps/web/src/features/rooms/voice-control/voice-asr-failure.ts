import type { TeamHubVoiceMediaPolicy } from "@/features/teamhub/teamhub-types";
import { translate, type Translate } from "@/i18n/language";

import { recordingMessages as m } from "./recording.messages";
import { canOfferSwitchToLocalSpeech } from "./voice-speech-switch";

export interface VoiceAsrFailure {
  readonly code: string;
  readonly terminal: boolean;
}

const terminalAsrFailureCodes = new Set([
  "asr_auth_rejected",
  "asr_balance_exhausted",
  "asr_permission_denied",
]);

const liveSwitchableFailureCodes = new Set([
  "live_auth_failed",
  "live_quota_exceeded",
  "live_unavailable",
]);

/** Whether a structured Live Voice failure can recover via Local Speech. */
export function isSwitchableLiveVoiceFailure(
  code: string | undefined,
): boolean {
  return Boolean(code && liveSwitchableFailureCodes.has(code));
}

/**
 * Capability gate for offering local-speech recovery on either cloud ASR
 * failures or structured Live Voice failures.
 */
export function canOfferLocalSpeechRecovery(
  policy: TeamHubVoiceMediaPolicy | undefined,
  errorCode: string | undefined,
): boolean {
  if (canOfferSwitchToLocalSpeech(policy, errorCode)) return true;
  return Boolean(
    policy?.local_speech_enabled &&
    policy.local_speech_available &&
    policy.active_speech_provider !== "local" &&
    isSwitchableLiveVoiceFailure(errorCode),
  );
}

/**
 * Whether an ASR failure code is inherently terminal even when reported by a
 * runtime that predates the explicit terminal attribute.
 */
export function isTerminalVoiceAsrFailureCode(code: string) {
  return (
    terminalAsrFailureCodes.has(code) || code.startsWith("local_asr_model_")
  );
}

/**
 * Resolves whether an ASR failure is terminal, honoring an explicit runtime
 * flag ("true"/"false" attribute or boolean field) and falling back to
 * `isTerminalVoiceAsrFailureCode` only when the flag is absent or empty.
 */
export function resolveVoiceAsrFailureTerminal(
  code: string,
  explicit: boolean | string | undefined,
): boolean {
  if (typeof explicit === "boolean") return explicit;
  if (explicit === "true") return true;
  if (explicit === "false") return false;
  return isTerminalVoiceAsrFailureCode(code);
}

export function isSameVoiceAsrFailure(
  left: VoiceAsrFailure | undefined,
  right: VoiceAsrFailure | undefined,
) {
  return left?.code === right?.code && left?.terminal === right?.terminal;
}

/**
 * Structured ASR provider or runtime readiness failure so callers inspect the
 * code directly instead of matching translated prose or treating it as a
 * microphone error.
 */
export class VoiceAsrFailureError extends Error {
  readonly code: string;
  readonly terminal: boolean;

  constructor(code: string, terminal: boolean) {
    super(describeVoiceAsrFailure(code, translate));
    this.name = "VoiceAsrFailureError";
    this.code = code;
    this.terminal = terminal;
  }
}

export function describeVoiceAsrFailure(
  code: string | undefined,
  t: Translate = translate,
): string {
  const normalized = code?.trim() ?? "";
  if (normalized === "asr_balance_exhausted") return t(m.asrBalanceExhausted);
  if (normalized === "asr_auth_rejected") return t(m.asrKeyRejected);
  if (normalized === "asr_permission_denied") return t(m.asrKeyNotPermitted);
  if (normalized === "local_asr_local_computer_offline")
    return t(m.asrLocalComputerOffline);
  if (normalized.startsWith("local_asr_model_"))
    return t(m.asrLocalModelFailed);
  if (normalized.startsWith("local_asr_"))
    return t(m.asrLocalSpeechUnavailable);
  if (normalized.startsWith("network_") || normalized === "asr_connect_timeout")
    return t(m.asrUnreachable);
  if (normalized === "live_auth_failed") return t(m.liveAuthFailed);
  if (normalized === "live_quota_exceeded") return t(m.liveQuotaExceeded);
  if (normalized === "live_unavailable") return t(m.liveUnavailable);
  if (
    normalized === "runtime_dispatch_unavailable" ||
    normalized === "provider_unavailable"
  )
    return t(m.runtimeUnavailable);
  if (!normalized || normalized === "unknown") return t(m.asrStopped);
  return t(m.asrFailedWithCode);
}
