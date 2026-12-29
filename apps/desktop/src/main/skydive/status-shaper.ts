import { rmSync } from "node:fs";
import path from "node:path";

import type { SkydiveStatus } from "../../shared/api.js";
import {
  toConfiguredModelSummary,
  type ProvisionResolution,
} from "../skydive-model-provisioner.js";
import type { HostIpcStatusFromChild } from "./ipc-client.js";
import { defaultPermissionsForPlatform } from "./os-bridge.js";
import type { PersistedHostPrefs } from "./prefs.js";

const OFFLINE_MEMORY_DB_FILES = [
  "skydive.sqlite3",
  "skydive.sqlite3-wal",
  "skydive.sqlite3-shm",
  "episodic-timeline.sqlite3",
  "episodic-timeline.sqlite3-wal",
  "episodic-timeline.sqlite3-shm",
  "episodic-timeline.sqlite",
  "episodic-timeline.sqlite-wal",
  "episodic-timeline.sqlite-shm",
] as const;

export function clearOfflineSkydiveMemory(storageDir: string): void {
  for (const name of OFFLINE_MEMORY_DB_FILES) {
    try {
      rmSync(path.join(storageDir, name), { force: true });
    } catch {
      // Best-effort offline SQLite cleanup when child is stopped.
    }
  }
}

// Machine error codes emitted directly on `HostIpcStatusSnapshot.lastError` by
// the pinned `linger-skydive` runtime (`v0.3.6` carries `lastError?: string`
// only). Standby local-voice codes are suppressed only when host speech is off;
// non-model runtime/permission codes stay visible even when no vision model is
// configured, while the startup unconfigured-adapter error is superseded by the
// explicit `modelStatus: "MODEL_NOT_CONFIGURED"` field.
const STANDBY_VOICE_ERROR_CODES = new Set([
  "local_voice_sidecar_unavailable",
  "ptt_stt_unconfigured",
]);
const NON_MODEL_CHILD_ERROR_CODES = new Set([
  "screen_recording_denied",
  "accessibility_denied",
  "microphone_denied",
  "tcc_denied",
  "local_voice_transcription_failed",
  "voice_request_too_long",
  "voice_hold_too_long",
]);

export function shapeSkydiveStatus(input: {
  readonly available: boolean;
  readonly running: boolean;
  readonly platform: "darwin" | "win32" | "linux";
  readonly defaultLauncherShortcut: string;
  readonly prefs: PersistedHostPrefs;
  readonly resolved: ProvisionResolution;
  readonly child: HostIpcStatusFromChild | undefined;
  readonly bundleSource: "store" | "shell";
  readonly bundleVersion: string | undefined;
  readonly hostLastError: string | undefined;
}): SkydiveStatus {
  const {
    available,
    running,
    platform,
    defaultLauncherShortcut,
    prefs,
    resolved,
    child,
    bundleSource,
    bundleVersion,
    hostLastError,
  } = input;

  const state = !available
    ? "unavailable"
    : !prefs.enabled
      ? "disabled"
      : !running
        ? "stopped"
        : child?.state === "working" || child?.buddyState === "working"
          ? "working"
          : child?.state === "visible"
            ? "visible"
            : "idle";
  const speechReady = prefs.speechEnabled && Boolean(resolved.inventory.stt);
  const rawChildError = child?.lastError;
  const childLastError = !rawChildError
    ? undefined
    : STANDBY_VOICE_ERROR_CODES.has(rawChildError)
      ? resolved.payload.speech.enabled
        ? rawChildError
        : undefined
      : resolved.modelStatus === "MODEL_NOT_CONFIGURED" &&
          !NON_MODEL_CHILD_ERROR_CODES.has(rawChildError)
        ? undefined
        : rawChildError;

  return {
    available,
    enabled: prefs.enabled,
    running,
    companionConnected: Boolean(running && child?.companionConnected),
    platform,
    defaultLauncherShortcut,
    state,
    mode: prefs.mode,
    modelSource: prefs.modelSource,
    ...(resolved.inventory.activeSourceMode
      ? { activeModelSourceMode: resolved.inventory.activeSourceMode }
      : {}),
    modelStatus: resolved.modelStatus,
    ...(resolved.inventory.byok
      ? { configuredByok: toConfiguredModelSummary(resolved.inventory.byok) }
      : {}),
    ...(resolved.inventory.localVision
      ? {
          configuredLocalVision: toConfiguredModelSummary(
            resolved.inventory.localVision,
          ),
        }
      : {}),
    ...(resolved.inventory.localVisionModels.length > 0
      ? {
          configuredLocalVisionModels: resolved.inventory.localVisionModels.map(
            toConfiguredModelSummary,
          ),
        }
      : {}),
    ...(prefs.localModelId ? { selectedLocalModelId: prefs.localModelId } : {}),
    ...(resolved.payload.visionModel
      ? {
          activeModel: {
            source: resolved.payload.visionModel.source,
            provider: resolved.payload.visionModel.provider,
            ...(resolved.payload.visionModel.protocol
              ? { protocol: resolved.payload.visionModel.protocol }
              : {}),
            baseUrl: resolved.payload.visionModel.baseUrl,
            model: resolved.payload.visionModel.model,
          },
        }
      : {}),
    ...(running && Array.isArray(child?.capabilities)
      ? { capabilities: child.capabilities }
      : {}),
    byokAvailable: Boolean(resolved.inventory.byok),
    modelsByokConfigured: Boolean(resolved.inventory.modelsByokConfigured),
    localVisionAvailable: Boolean(resolved.inventory.localVision),
    speechEnabled: prefs.speechEnabled,
    spokenRepliesEnabled:
      prefs.spokenRepliesEnabled ??
      Boolean(
        resolved.inventory.tts || resolved.inventory.configuredVoice.ttsModel,
      ),
    speechReady,
    speechInstalled: resolved.inventory.speechInstalled,
    sileroVadReady: Boolean(resolved.inventory.sileroVadPath),
    configuredVoice: resolved.inventory.configuredVoice,
    launcherShortcut: prefs.launcherShortcut,
    pointerSpeedMode: prefs.pointerSpeedMode,
    customInstructions: prefs.customInstructions,
    permissions: child?.permissions ?? defaultPermissionsForPlatform(platform),
    bundleSource,
    ...(bundleVersion ? { bundleVersion } : {}),
    ...(hostLastError || childLastError
      ? { lastError: hostLastError ?? childLastError }
      : {}),
  };
}
