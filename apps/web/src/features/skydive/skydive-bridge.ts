export type SkydiveMode = "drive" | "guide";
export type SkydivePointerSpeedMode = "deliberate" | "balanced" | "fast";
export type SkydiveModelSource = "auto" | "byok" | "local-downloaded";
export type SkydivePermissionValue = "granted" | "denied" | "not_determined";
export type SkydivePermissionName =
  | "screen_recording"
  | "accessibility"
  | "microphone";
export type SkydivePermissionAction =
  | "prompt"
  | "open_settings"
  | "open_sound_settings";
export type SkydivePlatform = "darwin" | "win32" | "linux";

export interface SkydiveConfiguredModelSummary {
  readonly source: "byok" | "local-downloaded";
  readonly id?: string;
  readonly displayName?: string;
  readonly provider: "openai-compatible" | "anthropic";
  readonly protocol?: "openai-chat" | "openai-responses" | "anthropic";
  readonly baseUrl: string;
  readonly endpoint?: string;
  readonly model: string;
  readonly loaded?: boolean;
  readonly apiKeySaved?: boolean;
  readonly isOverride?: boolean;
}

export interface SkydiveConfiguredVoiceSummary {
  readonly sttModel?: string;
  readonly sttRunning: boolean;
  readonly sttInstalled: boolean;
  readonly installedSttModels?: readonly string[];
  readonly ttsModel?: string;
  readonly ttsVoice?: string;
  readonly ttsRunning: boolean;
  readonly ttsInstalled: boolean;
  readonly installedTtsModels?: readonly string[];
}

export interface SkydiveByokOverridePatch {
  readonly protocol?: "openai-chat" | "openai-responses" | "anthropic";
  readonly baseUrl: string;
  readonly endpoint?: string;
  readonly model: string;
  readonly apiKey?: string;
  readonly reuseSavedKey?: boolean;
}

export interface SkydiveModelRequiredEvent {
  readonly localVisionInstalled: boolean;
}

export interface SkydiveStatus {
  readonly available: boolean;
  readonly enabled: boolean;
  readonly running: boolean;
  readonly companionConnected: boolean;
  readonly platform?: SkydivePlatform;
  readonly defaultLauncherShortcut?: string;
  readonly state:
    | "unavailable"
    | "disabled"
    | "stopped"
    | "idle"
    | "visible"
    | "working";
  readonly mode: SkydiveMode;
  readonly modelSource: SkydiveModelSource;
  readonly activeModelSourceMode?: "local" | "byok" | "subscription";
  readonly modelStatus: "ready" | "MODEL_NOT_CONFIGURED";
  readonly configuredByok?: SkydiveConfiguredModelSummary;
  readonly configuredLocalVision?: SkydiveConfiguredModelSummary;
  readonly configuredLocalVisionModels?: readonly SkydiveConfiguredModelSummary[];
  readonly selectedLocalModelId?: string;
  readonly activeModel?: {
    readonly source: "byok" | "local-downloaded";
    readonly provider: "openai-compatible" | "anthropic";
    readonly protocol?: "openai-chat" | "openai-responses" | "anthropic";
    readonly baseUrl: string;
    readonly model: string;
  };
  readonly capabilities?: readonly string[];
  readonly byokAvailable: boolean;
  readonly modelsByokConfigured?: boolean;
  readonly localVisionAvailable: boolean;
  readonly speechEnabled: boolean;
  readonly spokenRepliesEnabled?: boolean;
  readonly speechReady: boolean;
  readonly speechInstalled: boolean;
  readonly sileroVadReady: boolean;
  readonly configuredVoice?: SkydiveConfiguredVoiceSummary;
  readonly launcherShortcut: string;
  readonly pointerSpeedMode?: SkydivePointerSpeedMode;
  readonly customInstructions?: string;
  readonly permissions: {
    readonly screen_recording: SkydivePermissionValue;
    readonly accessibility: "granted" | "denied";
    readonly microphone: SkydivePermissionValue;
    readonly relaunch_required: boolean;
  };
  readonly bundleSource?: "store" | "shell";
  readonly bundleVersion?: string;
  readonly lastError?: string;
}

export interface SkydiveDesktopBridge {
  getStatus(): Promise<SkydiveStatus>;
  onStatus(cb: (status: SkydiveStatus) => void): () => void;
  onModelRequired?(cb: (event: SkydiveModelRequiredEvent) => void): () => void;
  setEnabled(enabled: boolean): Promise<SkydiveStatus>;
  updatePreferences(patch: {
    mode?: SkydiveMode;
    modelSource?: SkydiveModelSource;
    localModelId?: string;
    byokOverride?: SkydiveByokOverridePatch | null;
    speechEnabled?: boolean;
    spokenRepliesEnabled?: boolean;
    launcherShortcut?: string;
    pointerSpeedMode?: SkydivePointerSpeedMode;
    customInstructions?: string;
  }): Promise<SkydiveStatus>;
  requestPermission(
    permission: SkydivePermissionName,
    action?: SkydivePermissionAction,
  ): Promise<SkydiveStatus["permissions"]>;
  openTrigger(): Promise<SkydiveStatus>;
  hide?(): Promise<SkydiveStatus>;
  stop(): Promise<SkydiveStatus>;
  clearMemory?(): Promise<SkydiveStatus>;
}

export interface SkydivePermissionsBridge {
  act(step: { action: "relaunch"; subject: "linger" }): Promise<void>;
}

interface DesktopShellShape {
  readonly platform?: SkydivePlatform;
  readonly skydive?: SkydiveDesktopBridge;
  readonly permissions?: SkydivePermissionsBridge;
}

export interface SkydiveDesktopContext {
  readonly bridge?: SkydiveDesktopBridge;
  readonly permissions?: SkydivePermissionsBridge;
  readonly platform?: SkydivePlatform;
}

/**
 * Returns the Desktop Skydive IPC bridge only on supported non-Linux Desktop
 * platforms (macOS and Windows). Always returns `{ bridge: undefined }` in
 * browsers and on Linux so route, navigation, and launcher gating match.
 */
export function getSkydiveDesktopBridge(): SkydiveDesktopContext {
  if (typeof window === "undefined") return {};
  const desktop = (window as { lingerDesktop?: DesktopShellShape })
    .lingerDesktop;
  if (!desktop?.skydive || desktop.platform === "linux") {
    return { platform: desktop?.platform };
  }
  return {
    bridge: desktop.skydive,
    permissions: desktop.permissions,
    platform: desktop.platform,
  };
}

export function hasSkydiveDesktopBridge(): boolean {
  return Boolean(getSkydiveDesktopBridge().bridge);
}

export function localModelKey(item: SkydiveConfiguredModelSummary): string {
  return item.id ?? item.model;
}

export function isLocalModelRunnable(
  item: SkydiveConfiguredModelSummary | undefined,
): boolean {
  return Boolean(item?.baseUrl) && item?.loaded !== false;
}

export function isShortcutDisabled(shortcut: string): boolean {
  const trimmed = shortcut.trim().toLowerCase();
  return trimmed === "" || trimmed === "none";
}

export function formatShortcutForDisplay(
  accelerator: string,
  platform: SkydivePlatform,
): string {
  const parts = accelerator
    .split("+")
    .map((part) => part.trim())
    .filter(Boolean);
  if (parts.length === 0) return accelerator;

  if (platform === "darwin") {
    return parts
      .map((token) => {
        switch (token.toLowerCase()) {
          case "command":
          case "cmd":
          case "commandorcontrol":
          case "cmdorctrl":
          case "meta":
          case "super":
            return "⌘";
          case "control":
          case "ctrl":
            return "⌃";
          case "alt":
          case "option":
            return "⌥";
          case "shift":
            return "⇧";
          case "space":
            return "Space";
          default:
            return token.length === 1 ? token.toUpperCase() : token;
        }
      })
      .join(" ");
  }

  return parts
    .map((token) => {
      switch (token.toLowerCase()) {
        case "commandorcontrol":
        case "cmdorctrl":
        case "control":
        case "ctrl":
          return "Ctrl";
        case "command":
        case "cmd":
        case "meta":
        case "super":
          return "Win";
        case "alt":
        case "option":
          return "Alt";
        case "shift":
          return "Shift";
        case "space":
          return "Space";
        default:
          return token.length === 1 ? token.toUpperCase() : token;
      }
    })
    .join(" + ");
}

export function canonicalizeShortcutForPlatform(
  shortcut: string,
  platform: SkydivePlatform,
): string {
  if (isShortcutDisabled(shortcut)) return "none";
  const parts = shortcut
    .split("+")
    .map((part) => part.trim())
    .filter(Boolean);
  if (parts.length === 0) return "none";
  return parts
    .map((token) => {
      switch (token.toLowerCase()) {
        case "command":
        case "cmd":
        case "meta":
        case "super":
          return platform === "darwin" ? "Command" : "Win";
        case "commandorcontrol":
        case "cmdorctrl":
          return platform === "darwin" ? "Command" : "Ctrl";
        case "control":
        case "ctrl":
          return platform === "darwin" ? "Control" : "Ctrl";
        case "alt":
        case "option":
        case "opt":
          return platform === "darwin" ? "Option" : "Alt";
        case "shift":
          return "Shift";
        case "space":
          return "Space";
        default:
          return token.length === 1 ? token.toUpperCase() : token;
      }
    })
    .join("+");
}
