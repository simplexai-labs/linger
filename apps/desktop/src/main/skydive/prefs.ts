import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";

import type {
  SkydiveMode,
  SkydiveModelSourcePreference,
  SkydivePointerSpeedMode,
  SkydivePreferencesPatch,
} from "../../shared/api.js";

export const PREFS_FILENAME = "skydive-host-prefs.json";

export interface PersistedHostPrefs {
  enabled: boolean;
  mode: SkydiveMode;
  modelSource: SkydiveModelSourcePreference;
  localModelId?: string;
  speechEnabled: boolean;
  launcherShortcut: string;
  pointerSpeedMode: SkydivePointerSpeedMode;
  customInstructions: string;
}

export const DEFAULT_PREFS: Omit<PersistedHostPrefs, "launcherShortcut"> = {
  enabled: false,
  mode: "drive",
  modelSource: "byok",
  speechEnabled: true,
  pointerSpeedMode: "balanced",
  customInstructions: "",
};

export function defaultLauncherShortcutForPlatform(
  platform: NodeJS.Platform,
): string {
  return platform === "darwin" ? "Command+Shift+Space" : "Ctrl+Shift+Space";
}

export function saveHostPrefs(
  prefsPath: string,
  prefs: PersistedHostPrefs,
  onWarn?: (error: string) => void,
): void {
  try {
    mkdirSync(path.dirname(prefsPath), { recursive: true });
    writeFileSync(prefsPath, `${JSON.stringify(prefs, null, 2)}\n`, {
      encoding: "utf8",
      mode: 0o600,
    });
  } catch (error) {
    onWarn?.(String(error));
  }
}

export function loadHostPrefs(
  prefsPath: string,
  defaultShortcut: string,
  onWarn?: (error: string) => void,
): PersistedHostPrefs {
  try {
    if (!existsSync(prefsPath)) {
      return { ...DEFAULT_PREFS, launcherShortcut: defaultShortcut };
    }
    const parsed = JSON.parse(readFileSync(prefsPath, "utf8")) as {
      enabled?: unknown;
      mode?: unknown;
      modelSource?: unknown;
      localModelId?: unknown;
      speechEnabled?: unknown;
      launcherShortcut?: unknown;
      pointerSpeedMode?: unknown;
      customInstructions?: unknown;
    };
    const migratedDryRun = parsed.mode === "dry-run";
    const mode: SkydiveMode =
      parsed.mode === "drive" || parsed.mode === "guide"
        ? parsed.mode
        : migratedDryRun
          ? "guide"
          : DEFAULT_PREFS.mode;
    const localModelId =
      typeof parsed.localModelId === "string" && parsed.localModelId.trim()
        ? parsed.localModelId.trim()
        : undefined;
    const rawShortcut =
      typeof parsed.launcherShortcut === "string"
        ? parsed.launcherShortcut.trim()
        : undefined;
    const launcherShortcut =
      rawShortcut === undefined
        ? defaultShortcut
        : rawShortcut === "" || rawShortcut.toLowerCase() === "none"
          ? "none"
          : rawShortcut;
    const pointerSpeedMode: SkydivePointerSpeedMode =
      parsed.pointerSpeedMode === "deliberate" ||
      parsed.pointerSpeedMode === "balanced" ||
      parsed.pointerSpeedMode === "fast"
        ? parsed.pointerSpeedMode
        : DEFAULT_PREFS.pointerSpeedMode;
    const customInstructions =
      typeof parsed.customInstructions === "string"
        ? parsed.customInstructions.trim().slice(0, 8_000)
        : DEFAULT_PREFS.customInstructions;
    const next: PersistedHostPrefs = {
      enabled:
        typeof parsed.enabled === "boolean"
          ? parsed.enabled
          : DEFAULT_PREFS.enabled,
      mode,
      modelSource:
        parsed.modelSource === "auto" ||
        parsed.modelSource === "byok" ||
        parsed.modelSource === "local-downloaded"
          ? parsed.modelSource
          : DEFAULT_PREFS.modelSource,
      ...(localModelId ? { localModelId } : {}),
      speechEnabled:
        typeof parsed.speechEnabled === "boolean"
          ? parsed.speechEnabled
          : DEFAULT_PREFS.speechEnabled,
      launcherShortcut,
      pointerSpeedMode,
      customInstructions,
    };
    if (migratedDryRun) {
      saveHostPrefs(prefsPath, next, onWarn);
    }
    return next;
  } catch {
    return { ...DEFAULT_PREFS, launcherShortcut: defaultShortcut };
  }
}

export function applyPreferencesPatch(
  prefs: PersistedHostPrefs,
  patch: SkydivePreferencesPatch,
): { readonly shortcutChanged: boolean } {
  const normalizedPatchShortcut =
    patch.launcherShortcut !== undefined
      ? patch.launcherShortcut.trim() === "" ||
        patch.launcherShortcut.trim().toLowerCase() === "none"
        ? "none"
        : patch.launcherShortcut.trim()
      : undefined;
  const shortcutChanged =
    normalizedPatchShortcut !== undefined &&
    normalizedPatchShortcut !== prefs.launcherShortcut;

  if (patch.mode !== undefined) {
    prefs.mode = patch.mode;
  }
  if (patch.modelSource !== undefined) {
    prefs.modelSource = patch.modelSource;
  }
  if (patch.localModelId !== undefined) {
    const trimmed = patch.localModelId.trim();
    if (trimmed) {
      prefs.localModelId = trimmed;
    } else {
      delete prefs.localModelId;
    }
  }
  if (patch.speechEnabled !== undefined) {
    prefs.speechEnabled = patch.speechEnabled;
  }
  if (normalizedPatchShortcut !== undefined) {
    prefs.launcherShortcut = normalizedPatchShortcut;
  }
  if (patch.pointerSpeedMode !== undefined) {
    prefs.pointerSpeedMode = patch.pointerSpeedMode;
  }
  if (patch.customInstructions !== undefined) {
    prefs.customInstructions = patch.customInstructions.trim().slice(0, 8_000);
  }
  return { shortcutChanged };
}
