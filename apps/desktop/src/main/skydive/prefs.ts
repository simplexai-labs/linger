import { existsSync, readFileSync } from "node:fs";
import { mkdir } from "node:fs/promises";
import path from "node:path";

import { atomicPrivate } from "@linger/local-installation/private-files";

import type {
  SkydiveMode,
  SkydiveModelSourcePreference,
  SkydivePointerSpeedMode,
  SkydivePreferencesPatch,
} from "../../shared/api.js";
import type { SkydiveByokWireProtocol } from "../skydive-model-provisioner.js";
import {
  normalizeByokBaseUrl,
  normalizeByokEndpoint,
  resolveByokProtocol,
  sameHttpOrigin,
} from "./vision-discovery.js";

export const PREFS_FILENAME = "skydive-host-prefs.json";

export interface PersistedSkydiveByokOverride {
  readonly provider: "openai-compatible" | "anthropic";
  readonly protocol: SkydiveByokWireProtocol;
  readonly baseUrl: string;
  readonly endpoint: string;
  readonly model: string;
  readonly apiKey?: string;
  readonly reuseInheritedKey?: boolean;
}

export interface PersistedHostPrefs {
  enabled: boolean;
  mode: SkydiveMode;
  modelSource: SkydiveModelSourcePreference;
  localModelId?: string;
  byokOverride?: PersistedSkydiveByokOverride;
  speechEnabled: boolean;
  spokenRepliesEnabled?: boolean;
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

export async function saveHostPrefs(
  prefsPath: string,
  prefs: PersistedHostPrefs,
  onWarn?: (error: string) => void,
): Promise<void> {
  try {
    await mkdir(path.dirname(prefsPath), { recursive: true });
    await atomicPrivate(prefsPath, `${JSON.stringify(prefs, null, 2)}\n`);
  } catch (error) {
    onWarn?.(String(error));
  }
}

function parsePersistedByokOverride(
  raw: unknown,
): PersistedSkydiveByokOverride | undefined {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return undefined;
  const obj = raw as Record<string, unknown>;
  const baseUrl =
    typeof obj.baseUrl === "string"
      ? normalizeByokBaseUrl(obj.baseUrl)
      : undefined;
  const model = typeof obj.model === "string" ? obj.model.trim() : "";
  if (!baseUrl || !model) return undefined;
  const protocol = resolveByokProtocol(obj.protocol, obj.endpoint, obj.baseUrl);
  const provider: "openai-compatible" | "anthropic" =
    protocol === "anthropic" ? "anthropic" : "openai-compatible";
  const endpoint = normalizeByokEndpoint(obj.endpoint, protocol);
  const apiKey =
    typeof obj.apiKey === "string" && obj.apiKey.trim()
      ? obj.apiKey.trim()
      : undefined;
  const reuseInheritedKey =
    !apiKey && obj.reuseInheritedKey === true ? true : undefined;
  return {
    provider,
    protocol,
    baseUrl,
    endpoint,
    model,
    ...(apiKey ? { apiKey } : {}),
    ...(reuseInheritedKey ? { reuseInheritedKey } : {}),
  };
}

export async function loadHostPrefs(
  prefsPath: string,
  defaultShortcut: string,
  onWarn?: (error: string) => void,
): Promise<PersistedHostPrefs> {
  try {
    if (!existsSync(prefsPath)) {
      return { ...DEFAULT_PREFS, launcherShortcut: defaultShortcut };
    }
    const parsed = JSON.parse(readFileSync(prefsPath, "utf8")) as {
      enabled?: unknown;
      mode?: unknown;
      modelSource?: unknown;
      localModelId?: unknown;
      byokOverride?: unknown;
      speechEnabled?: unknown;
      spokenRepliesEnabled?: unknown;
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
    const byokOverride = parsePersistedByokOverride(parsed.byokOverride);
    const spokenRepliesEnabled =
      typeof parsed.spokenRepliesEnabled === "boolean"
        ? parsed.spokenRepliesEnabled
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
      ...(byokOverride ? { byokOverride } : {}),
      speechEnabled:
        typeof parsed.speechEnabled === "boolean"
          ? parsed.speechEnabled
          : DEFAULT_PREFS.speechEnabled,
      ...(spokenRepliesEnabled !== undefined ? { spokenRepliesEnabled } : {}),
      launcherShortcut,
      pointerSpeedMode,
      customInstructions,
    };
    if (migratedDryRun) {
      await saveHostPrefs(prefsPath, next, onWarn);
    }
    return next;
  } catch {
    return { ...DEFAULT_PREFS, launcherShortcut: defaultShortcut };
  }
}

export function applyPreferencesPatch(
  prefs: PersistedHostPrefs,
  patch: SkydivePreferencesPatch,
  context?: {
    readonly inheritedByok?: {
      readonly baseUrl: string;
      readonly apiKey?: string;
    };
  },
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

  let nextByokOverride: PersistedSkydiveByokOverride | null | undefined;
  if (patch.byokOverride === null) {
    nextByokOverride = null;
  } else if (patch.byokOverride !== undefined) {
    const rawUrl = patch.byokOverride.baseUrl.trim();
    const baseUrl = normalizeByokBaseUrl(rawUrl);
    if (!baseUrl) {
      throw new Error("Invalid BYOK API URL");
    }
    const model = patch.byokOverride.model.trim();
    if (!model) {
      throw new Error("Model ID is required");
    }
    const protocol = resolveByokProtocol(
      patch.byokOverride.protocol,
      patch.byokOverride.endpoint,
      rawUrl,
    );
    const provider: "openai-compatible" | "anthropic" =
      protocol === "anthropic" ? "anthropic" : "openai-compatible";
    const endpoint = normalizeByokEndpoint(
      patch.byokOverride.endpoint,
      protocol,
    );
    const typedKey = patch.byokOverride.apiKey?.trim() || undefined;
    let apiKey: string | undefined = typedKey;
    let reuseInheritedKey: boolean | undefined;
    if (!apiKey && patch.byokOverride.reuseSavedKey) {
      if (
        prefs.byokOverride?.apiKey &&
        sameHttpOrigin(prefs.byokOverride.baseUrl, baseUrl)
      ) {
        apiKey = prefs.byokOverride.apiKey;
      } else if (
        context?.inheritedByok?.apiKey &&
        sameHttpOrigin(context.inheritedByok.baseUrl, baseUrl)
      ) {
        reuseInheritedKey = true;
      }
    }
    nextByokOverride = {
      provider,
      protocol,
      baseUrl,
      endpoint,
      model,
      ...(apiKey ? { apiKey } : {}),
      ...(reuseInheritedKey ? { reuseInheritedKey } : {}),
    };
  }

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
  if (nextByokOverride === null) {
    delete prefs.byokOverride;
  } else if (nextByokOverride !== undefined) {
    prefs.byokOverride = nextByokOverride;
  }
  if (patch.speechEnabled !== undefined) {
    prefs.speechEnabled = patch.speechEnabled;
  }
  if (patch.spokenRepliesEnabled !== undefined) {
    prefs.spokenRepliesEnabled = patch.spokenRepliesEnabled;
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
