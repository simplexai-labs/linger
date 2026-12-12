import type {
  TeamHubLocalSpeechErrorCode,
  TeamHubLocalSpeechFallbackReason,
  TeamHubLocalSpeechModel,
  TeamHubLocalSpeechView,
} from "@/features/teamhub/teamhub-types";
import type { Translate } from "@/i18n/language";
import type { Message } from "@/i18n/messages";
export {
  applySteadyDownload,
  steadyModelDownload,
  useSteadyModelDownload,
  useSteadyModelDownloads,
  type MonotonicDownloadInput,
  type SteadyModelDownload,
} from "@/features/local-models/steady-download";

import { voiceSettingsMessages as m } from "./voice-settings.messages";

const fallbackMessages: Record<
  TeamHubLocalSpeechFallbackReason,
  Message<string>
> = {
  cpu_optimal_for_int8: m.fallbackCpuOptimalForInt8,
  driver_update_required: m.fallbackDriverUpdateRequired,
  gpu_engine_unavailable: m.fallbackGpuEngineUnavailable,
  gpu_init_failed: m.fallbackGpuInitFailed,
  gpu_unsupported_platform: m.fallbackGpuUnsupportedPlatform,
  insufficient_unified_memory: m.fallbackInsufficientUnifiedMemory,
  insufficient_vram: m.fallbackInsufficientVram,
  memory_pressure_critical: m.fallbackMemoryPressureCritical,
  memory_pressure_warn: m.fallbackMemoryPressureWarn,
  no_supported_gpu: m.fallbackNoSupportedGpu,
  runtime_oom_fallback: m.fallbackRuntimeOomFallback,
  vulkan_unavailable: m.fallbackVulkanUnavailable,
  yielded_to_llm: m.fallbackYieldedToLlm,
};

const actionErrorMessages: Record<
  TeamHubLocalSpeechErrorCode,
  Message<string>
> = {
  LOCAL_COMPUTER_OFFLINE: m.errorComputerOffline,
  LOCAL_SPEECH_ACTION_FAILED: m.errorActionFailed,
  LOCAL_SPEECH_ACTION_FORBIDDEN: m.errorForbidden,
  LOCAL_SPEECH_ACTION_UNCONFIRMED: m.errorActionUnconfirmed,
  LOCAL_SPEECH_DISK_INSUFFICIENT: m.errorDiskInsufficient,
  LOCAL_SPEECH_INVALID_STATE: m.errorInvalidState,
  LOCAL_SPEECH_JOB_RUNNING: m.errorJobRunning,
  LOCAL_SPEECH_MEMORY_INSUFFICIENT: m.errorMemoryInsufficient,
  LOCAL_SPEECH_MODEL_UNKNOWN: m.errorModelUnknown,
  LOCAL_SPEECH_PLATFORM_UNSUPPORTED: m.errorPlatformUnsupported,
  LOCAL_SPEECH_SERVICE_UNAVAILABLE: m.errorServiceUnavailable,
  LOCAL_SPEECH_UNAVAILABLE: m.errorUnavailable,
};

type UnavailableCode = NonNullable<TeamHubLocalSpeechView["reason"]>["code"];

const unavailableMessages: Record<UnavailableCode, Message<string>> = {
  NOT_REPORTED: m.unavailableNotReported,
  SPEECH_UNSUPPORTED: m.unavailableSpeechUnsupported,
  TOOL_FAILED: m.unavailableToolFailed,
  TOOL_NOT_INSTALLED: m.unavailableToolNotInstalled,
};

const RUNTIME_LOAD_ERROR_CODES = new Set(["LOAD_FAILED", "RUNTIME_ERROR"]);
const NON_RUNTIME_CATALOG_ERROR_CODES = new Set([
  "CANCELLED",
  "CHECKSUM_MISMATCH",
  "DISK_INSUFFICIENT",
  "DOWNLOAD_FAILED",
  "MODEL_FILES_MISSING",
  "NETWORK_UNAVAILABLE",
]);

const voiceModelDownloadErrorMessages: Readonly<
  Record<string, Message<string>>
> = {
  CANCELLED: m.downloadErrorCancelled,
  CHECKSUM_MISMATCH: m.downloadErrorChecksumMismatch,
  DISK_INSUFFICIENT: m.downloadErrorDiskInsufficient,
  DOWNLOAD_FAILED: m.downloadErrorFailed,
  ENGINE_START_FAILED: m.downloadErrorEngineUnavailable,
  ENGINE_UNAVAILABLE: m.downloadErrorEngineUnavailable,
  INSUFFICIENT_MEMORY: m.downloadErrorMemoryInsufficient,
  INVALID_STATE: m.downloadErrorInvalidState,
  JOB_RUNNING: m.downloadErrorJobRunning,
  LOAD_FAILED: m.modelErrorLoadFailed,
  MEMORY_INSUFFICIENT: m.downloadErrorMemoryInsufficient,
  MODEL_FILES_MISSING: m.downloadErrorFilesMissing,
  MODEL_UNKNOWN: m.downloadErrorModelUnknown,
  NETWORK_UNAVAILABLE: m.downloadErrorNetworkUnavailable,
  OUT_OF_MEMORY: m.downloadErrorMemoryInsufficient,
  PLATFORM_UNSUPPORTED: m.downloadErrorUnsupported,
  RUNTIME_ERROR: m.modelErrorLoadFailed,
  SPEECH_UNSUPPORTED: m.downloadErrorUnsupported,
  TTS_UNSUPPORTED: m.downloadErrorUnsupported,
  UNSUPPORTED: m.downloadErrorUnsupported,
};

export interface VoiceLocalModelErrorInput {
  readonly code?: string | null;
  readonly message?: string | null;
}

export interface VoiceLocalModelErrorOptions {
  readonly fallback?: "download" | "load";
}

/**
 * True when `error.code` identifies a runtime load failure on an already
 * downloaded model rather than a download failure.
 */
export function isVoiceLocalModelRuntimeError(
  error: VoiceLocalModelErrorInput | null | undefined,
): boolean {
  const normalizedCode = error?.code?.trim().toUpperCase() ?? "";
  return RUNTIME_LOAD_ERROR_CODES.has(normalizedCode);
}

/**
 * True when `error.code` identifies a catalog or download error rather than an
 * active runtime load failure, mirroring the daemon's
 * `isNonRuntimeCatalogErrorCode`.
 */
export function isVoiceLocalModelCatalogError(
  error: VoiceLocalModelErrorInput | null | undefined,
): boolean {
  const normalizedCode = error?.code?.trim().toUpperCase() ?? "";
  return NON_RUNTIME_CATALOG_ERROR_CODES.has(normalizedCode);
}

/**
 * Maps a local speech or TTS model error to localized user-facing copy by
 * structured `error.code` only. Missing, `UNKNOWN_ERROR`, or unrecognized
 * codes fall back directly to generic localized copy so raw transport, SSL,
 * or traceback strings never leak onto the row.
 */
export function getVoiceLocalModelErrorMessage(
  error: VoiceLocalModelErrorInput | null | undefined,
  t: Translate,
  options?: VoiceLocalModelErrorOptions,
): string {
  const normalizedCode = error?.code?.trim().toUpperCase() ?? "";
  if (
    normalizedCode &&
    Object.hasOwn(voiceModelDownloadErrorMessages, normalizedCode)
  ) {
    return t(voiceModelDownloadErrorMessages[normalizedCode]!);
  }
  return t(
    options?.fallback === "load"
      ? m.modelErrorLoadFailed
      : m.downloadErrorFailed,
  );
}

export function fallbackReasonCopy(
  reason: TeamHubLocalSpeechFallbackReason,
  t: Translate,
): string {
  return t(fallbackMessages[reason]);
}

export function speechActionErrorCopy(
  code: string | undefined,
  t: Translate,
): string {
  if (code && Object.hasOwn(actionErrorMessages, code)) {
    return t(actionErrorMessages[code as TeamHubLocalSpeechErrorCode]);
  }
  return t(m.errorActionFailed);
}

export function speechUnavailableMessage(
  code: UnavailableCode | undefined,
): Message<string> {
  if (code && Object.hasOwn(unavailableMessages, code)) {
    return unavailableMessages[code];
  }
  return m.unavailableToolNotInstalled;
}

export function formatSpeechSize(bytes: number, t: Translate): string {
  const kb = Math.max(1, Math.round(bytes / 1024));
  // On a slow link the first megabyte and the speed stay below 1 MB.
  if (kb < 1024) {
    return t(m.sizeKb, { kb });
  }
  const mb = bytes / (1024 * 1024);
  const roundedMb = Math.round(mb);
  if (roundedMb < 1024) {
    return t(m.sizeMb, { mb: roundedMb });
  }
  return t(m.sizeGb, { gb: (mb / 1024).toFixed(1) });
}

/** Match TeamHub dispatch, including a configured model that has unloaded while idle. */
export function resolveSelectedSpeechModel(
  models: readonly TeamHubLocalSpeechModel[],
  preferredModelId?: string | null,
  configuredModelId?: string | null,
): TeamHubLocalSpeechModel | undefined {
  const downloaded = models.filter(
    (model) =>
      model.state === "idle" ||
      model.state === "loading" ||
      model.state === "loaded",
  );
  if (preferredModelId) {
    return downloaded.find((model) => model.id === preferredModelId);
  }
  return (
    downloaded.find((model) => model.id === configuredModelId) ?? downloaded[0]
  );
}

export function formatSpeechDownloadPercent(
  download: TeamHubLocalSpeechModel["download"],
): number {
  if (!download) return 0;
  if (download.step === "verify" && download.total_bytes === 0) return 100;
  if (download.total_bytes <= 0) return 0;
  return Math.min(
    100,
    Math.max(0, Math.round((download.done_bytes / download.total_bytes) * 100)),
  );
}

/**
 * Throttles screen-reader live download announcements to milestone buckets
 * (starting, 25% steps, 100%) instead of reading every 1.5s poll.
 */
export function formatDownloadLiveAnnouncement({
  displayName,
  download,
  isDownloading,
  progressPercent,
  statusDownloadingText,
}: {
  readonly displayName: string;
  readonly download: TeamHubLocalSpeechModel["download"];
  readonly isDownloading: boolean;
  readonly progressPercent: number;
  readonly statusDownloadingText: string;
}): string {
  if (!isDownloading) return "";
  if (download?.step === "verify") {
    return `${displayName}: 100%`;
  }
  if (download && download.done_bytes > 0) {
    const bucket = Math.floor(progressPercent / 25) * 25;
    return `${displayName}: ${bucket}%`;
  }
  return `${displayName}: ${statusDownloadingText}`;
}

export interface SelectOption<T extends string | number = string> {
  label: string;
  value: T;
}

export function speechLanguageOptions(t: Translate): readonly SelectOption[] {
  return [
    { label: t(m.languageAuto), value: "auto" },
    { label: t(m.languageZh), value: "zh" },
    { label: t(m.languageEn), value: "en" },
    { label: t(m.languageJa), value: "ja" },
    { label: t(m.languageKo), value: "ko" },
    { label: t(m.languageYue), value: "yue" },
    { label: t(m.languageEs), value: "es" },
    { label: t(m.languageFr), value: "fr" },
    { label: t(m.languageDe), value: "de" },
    { label: t(m.languagePt), value: "pt" },
    { label: t(m.languageRu), value: "ru" },
    { label: t(m.languageAr), value: "ar" },
    { label: t(m.languageHi), value: "hi" },
  ];
}
