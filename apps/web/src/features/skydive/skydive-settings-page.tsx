import { ArrowRight01Icon, Cancel01Icon } from "@hugeicons/core-free-icons";
import { useCallback, useEffect, useState } from "react";
import { Link, useParams } from "react-router";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { Select, SelectItem } from "@/components/ui/select";
import {
  describeVoiceMediaError,
  discoverVoiceMicrophones,
  listVoiceMicrophones,
  type VoiceMicrophoneDevice,
} from "@/features/rooms/voice-control/microphone-devices";
import {
  changesVoicePolicy,
  subscribeSpeechConfigChanged,
  useVoiceMediaPolicy,
} from "@/features/rooms/voice-control/use-voice-media-policy";
import { useOptionalVoiceControl } from "@/features/rooms/voice-control/voice-control-context";
import {
  cloudLiveSelection,
  deviceStorageKey,
  readCloudLiveProvider,
  readDeviceBinding,
  removeStorage,
  writeStorage,
} from "@/features/rooms/voice-control/voice-control-storage";
import {
  SettingRow,
  SettingsCard,
  SettingsPage,
  SettingsSection,
  SettingsStatusBadge,
} from "@/features/settings/settings-ui";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { useOptionalTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type { TeamHubVoiceSettings } from "@/features/teamhub/teamhub-types";
import { useT } from "@/i18n/use-translation";

import { skydiveSettingsMessages as m } from "./skydive-settings.messages";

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
  readonly model: string;
  readonly loaded?: boolean;
}

export interface SkydiveConfiguredVoiceSummary {
  readonly sttModel?: string;
  readonly sttRunning: boolean;
  readonly sttInstalled: boolean;
  readonly ttsModel?: string;
  readonly ttsVoice?: string;
  readonly ttsRunning: boolean;
  readonly ttsInstalled: boolean;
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
  readonly localVisionAvailable: boolean;
  readonly speechEnabled: boolean;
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
  setEnabled(enabled: boolean): Promise<SkydiveStatus>;
  updatePreferences(patch: {
    mode?: SkydiveMode;
    modelSource?: SkydiveModelSource;
    localModelId?: string;
    speechEnabled?: boolean;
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

interface DesktopShellShape {
  readonly platform?: SkydivePlatform;
  readonly skydive?: SkydiveDesktopBridge;
  readonly permissions?: {
    act(step: { action: "relaunch"; subject: "linger" }): Promise<void>;
  };
}

function getDesktopShell(): DesktopShellShape | undefined {
  if (typeof window === "undefined") return undefined;
  return (window as { lingerDesktop?: DesktopShellShape }).lingerDesktop;
}

function isShortcutDisabled(shortcut: string): boolean {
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
    const mapped = parts.map((token) => {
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
    });
    return mapped.join(" ");
  }

  const mapped = parts.map((token) => {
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
  });
  return mapped.join(" + ");
}

const MODIFIER_ONLY_KEYS = new Set([
  "Meta",
  "Control",
  "Alt",
  "Shift",
  "OS",
  "Super",
  "AltGraph",
  "CapsLock",
  "Fn",
]);

const CODE_TO_PUNCTUATION: Record<string, string> = {
  Backquote: "`",
  Minus: "-",
  Equal: "=",
  BracketLeft: "[",
  BracketRight: "]",
  Backslash: "\\",
  Semicolon: ";",
  Quote: "'",
  Comma: ",",
  Period: ".",
  Slash: "/",
};

const ALLOWED_PUNCTUATION = new Set(Object.values(CODE_TO_PUNCTUATION));

type ParsedShortcutKey =
  | { readonly kind: "cancel" }
  | { readonly kind: "modifier_only" }
  | { readonly kind: "missing_modifier" }
  | { readonly kind: "unsupported_key" }
  | { readonly kind: "recorded"; readonly accelerator: string };

function resolveMainKey(event: KeyboardEvent): string | undefined {
  if (
    event.key === " " ||
    event.key === "Spacebar" ||
    event.key === "Space" ||
    event.code === "Space"
  ) {
    return "Space";
  }
  if (/^F([1-9]|1[0-2])$/i.test(event.key)) {
    return event.key.toUpperCase();
  }
  if (event.code && /^F([1-9]|1[0-2])$/i.test(event.code)) {
    return event.code.toUpperCase();
  }
  if (event.code && /^Key([A-Z])$/.test(event.code)) {
    return event.code.slice(3);
  }
  if (/^[a-zA-Z]$/.test(event.key)) {
    return event.key.toUpperCase();
  }
  if (event.code && /^Digit([0-9])$/.test(event.code)) {
    return event.code.slice(5);
  }
  if (/^[0-9]$/.test(event.key)) {
    return event.key;
  }
  if (event.code && CODE_TO_PUNCTUATION[event.code]) {
    return CODE_TO_PUNCTUATION[event.code];
  }
  if (ALLOWED_PUNCTUATION.has(event.key)) {
    return event.key;
  }
  return undefined;
}

export function parseShortcutKeyEvent(
  event: KeyboardEvent,
  platform: SkydivePlatform,
): ParsedShortcutKey {
  if (event.key === "Escape") {
    return { kind: "cancel" };
  }
  if (MODIFIER_ONLY_KEYS.has(event.key)) {
    return { kind: "modifier_only" };
  }
  const mainKey = resolveMainKey(event);
  if (!mainKey) {
    return { kind: "unsupported_key" };
  }
  const isFunctionKey = /^F([1-9]|1[0-2])$/.test(mainKey);
  const mods: string[] = [];
  if (platform === "darwin" && event.metaKey) {
    mods.push("Command");
  }
  if (event.ctrlKey) {
    mods.push("Ctrl");
  }
  if (event.altKey) {
    mods.push("Alt");
  }
  const hasPrimaryModifier = mods.length > 0;
  if (event.shiftKey) {
    mods.push("Shift");
  }
  if (!hasPrimaryModifier && !isFunctionKey) {
    return { kind: "missing_modifier" };
  }
  return {
    kind: "recorded",
    accelerator: [...mods, mainKey].join("+"),
  };
}

function ShortcutRecorderRow({
  busy,
  capabilities,
  companionConnected,
  defaultShortcut,
  onSaveShortcut,
  platform,
  running,
  shortcut,
}: {
  busy: boolean;
  capabilities?: readonly string[];
  companionConnected: boolean;
  defaultShortcut: string;
  onSaveShortcut: (nextShortcut: string) => void;
  platform: SkydivePlatform;
  running: boolean;
  shortcut: string;
}) {
  const t = useT();
  const [recording, setRecording] = useState(false);
  const [validationHint, setValidationHint] = useState<string | null>(null);

  useEffect(() => {
    if (!recording) return;

    const handleKeyDown = (event: KeyboardEvent) => {
      event.preventDefault();
      event.stopPropagation();
      const parsed = parseShortcutKeyEvent(event, platform);
      if (parsed.kind === "modifier_only") return;
      if (parsed.kind === "cancel") {
        setRecording(false);
        setValidationHint(null);
        return;
      }
      if (parsed.kind === "missing_modifier") {
        setValidationHint(t(m.shortcutNeedsModifier));
        return;
      }
      if (parsed.kind === "unsupported_key") {
        setValidationHint(t(m.shortcutUnsupportedKey));
        return;
      }
      setRecording(false);
      setValidationHint(null);
      onSaveShortcut(parsed.accelerator);
    };

    window.addEventListener("keydown", handleKeyDown, true);
    return () => {
      window.removeEventListener("keydown", handleKeyDown, true);
    };
  }, [onSaveShortcut, platform, recording, t]);

  const disabled = isShortcutDisabled(shortcut);
  const showWinHotkeyConflict =
    !disabled &&
    platform === "win32" &&
    running &&
    companionConnected &&
    Array.isArray(capabilities) &&
    !capabilities.includes("hotkey");

  const isCustomShortcut = shortcut !== defaultShortcut;

  return (
    <SettingRow
      footer={
        validationHint || showWinHotkeyConflict ? (
          <div className="mt-2 flex flex-wrap items-center gap-2 text-xs">
            {showWinHotkeyConflict ? (
              <SettingsStatusBadge tone="warning">
                {t(m.shortcutConflictBadge)}
              </SettingsStatusBadge>
            ) : null}
            {validationHint ? (
              <span className="text-app-warning" role="status">
                {validationHint}
              </span>
            ) : null}
          </div>
        ) : undefined
      }
      label={t(m.launcherShortcutLabel)}
    >
      {disabled ? (
        <SettingsStatusBadge tone="neutral">
          {t(m.shortcutDisabledBadge)}
        </SettingsStatusBadge>
      ) : (
        <kbd className="inline-flex h-7 items-center rounded-md border border-border bg-muted/60 px-2.5 font-mono text-xs text-foreground">
          {formatShortcutForDisplay(shortcut, platform)}
        </kbd>
      )}
      <Button
        disabled={busy}
        onClick={() => {
          setValidationHint(null);
          setRecording((prev) => !prev);
        }}
        size="compact"
        tone={recording ? "primary" : "secondary"}
      >
        {recording ? t(m.recordingShortcutPrompt) : t(m.recordShortcut)}
      </Button>
      {!disabled ? (
        <Button
          disabled={busy}
          onClick={() => {
            setRecording(false);
            setValidationHint(null);
            onSaveShortcut("none");
          }}
          size="compact"
          tone="ghost"
        >
          {t(m.disableShortcut)}
        </Button>
      ) : null}
      {isCustomShortcut ? (
        <Button
          data-voice-risk="confirm"
          disabled={busy}
          onClick={() => {
            setRecording(false);
            setValidationHint(null);
            onSaveShortcut(defaultShortcut);
          }}
          size="compact"
          tone="ghost"
        >
          {t(m.resetShortcut)}
        </Button>
      ) : null}
    </SettingRow>
  );
}

const SYSTEM_DEFAULT_DEVICE_VALUE = "__system_default__";

function SkydiveMicrophoneRow({ tenantId }: { tenantId: string }) {
  const t = useT();
  const voiceControl = useOptionalVoiceControl();

  const [localDevices, setLocalDevices] = useState<VoiceMicrophoneDevice[]>([]);
  const [storedDeviceId, setStoredDeviceId] = useState<string>(() =>
    tenantId ? (readDeviceBinding(tenantId)?.deviceId ?? "") : "",
  );
  const [permissionNeeded, setPermissionNeeded] = useState(false);
  const [grantingAccess, setGrantingAccess] = useState(false);
  const [deviceError, setDeviceError] = useState<string | null>(null);

  const devices = voiceControl?.devices.length
    ? voiceControl.devices
    : localDevices;
  const selectedDeviceId =
    voiceControl?.boundDevice?.deviceId ??
    voiceControl?.selectedDeviceId ??
    storedDeviceId;

  const refreshDeviceList = useCallback(async () => {
    if (!navigator.mediaDevices?.enumerateDevices) {
      setLocalDevices([]);
      return;
    }
    try {
      const raw = await navigator.mediaDevices.enumerateDevices();
      const audioInputs = raw.filter((device) => device.kind === "audioinput");
      const hasLabeled = audioInputs.some(
        (device) =>
          Boolean(device.deviceId) &&
          device.deviceId !== "default" &&
          device.deviceId !== "communications" &&
          device.label.trim() !== "",
      );
      if (!hasLabeled && audioInputs.length > 0) {
        setPermissionNeeded(true);
        setLocalDevices([]);
        return;
      }
      setPermissionNeeded(false);
      const listed = await listVoiceMicrophones(navigator.mediaDevices);
      setLocalDevices(listed);
    } catch {
      setLocalDevices([]);
    }
  }, []);

  useEffect(() => {
    void refreshDeviceList();
    if (!navigator.mediaDevices?.addEventListener) return;
    const onChange = () => {
      void refreshDeviceList();
    };
    navigator.mediaDevices.addEventListener("devicechange", onChange);
    return () =>
      navigator.mediaDevices.removeEventListener("devicechange", onChange);
  }, [refreshDeviceList]);

  async function handleGrantAccess() {
    setDeviceError(null);
    setGrantingAccess(true);
    try {
      if (voiceControl?.discoverDevices) {
        const discovered = await voiceControl.discoverDevices();
        setLocalDevices(discovered);
      } else {
        const result = await discoverVoiceMicrophones({
          preferredDeviceId: selectedDeviceId || undefined,
        });
        setLocalDevices(result.devices);
      }
      setPermissionNeeded(false);
    } catch (cause) {
      setDeviceError(describeVoiceMediaError(cause));
    } finally {
      setGrantingAccess(false);
    }
  }

  async function handleSelectDevice(nextValue: string) {
    setDeviceError(null);
    if (nextValue === SYSTEM_DEFAULT_DEVICE_VALUE) {
      setStoredDeviceId("");
      if (tenantId) removeStorage(deviceStorageKey(tenantId));
      await voiceControl?.clearDeviceBinding?.().catch(() => undefined);
      return;
    }
    const chosen = devices.find((item) => item.deviceId === nextValue);
    if (!chosen) return;
    setStoredDeviceId(chosen.deviceId);
    if (voiceControl?.selectDevice) {
      try {
        await voiceControl.selectDevice(chosen.deviceId, { manual: true });
      } catch (cause) {
        setDeviceError(describeVoiceMediaError(cause));
      }
    } else if (tenantId) {
      writeStorage(
        deviceStorageKey(tenantId),
        JSON.stringify({ ...chosen, manual: true }),
      );
    }
  }

  const selectValue =
    selectedDeviceId &&
    devices.some((device) => device.deviceId === selectedDeviceId)
      ? selectedDeviceId
      : SYSTEM_DEFAULT_DEVICE_VALUE;

  return (
    <SettingRow
      footer={
        deviceError ? (
          <div className="mt-2.5">
            <FormFeedback tone="danger">{deviceError}</FormFeedback>
          </div>
        ) : undefined
      }
      label={t(m.microphoneLabel)}
    >
      {permissionNeeded && devices.length === 0 ? (
        <Button
          loading={grantingAccess}
          onClick={() => void handleGrantAccess()}
          size="compact"
          tone="subtle"
        >
          {t(m.microphoneGrantAccess)}
        </Button>
      ) : (
        <div className="min-w-0 sm:max-w-64">
          <Select
            align="right"
            aria-label={t(m.microphoneLabel)}
            onValueChange={(value) => void handleSelectDevice(value)}
            value={selectValue}
            variant="pill"
          >
            <SelectItem value={SYSTEM_DEFAULT_DEVICE_VALUE}>
              {t(m.microphoneSystemDefault)}
            </SelectItem>
            {devices.map((device) => (
              <SelectItem key={device.deviceId} value={device.deviceId}>
                {device.label}
              </SelectItem>
            ))}
          </Select>
        </div>
      )}
    </SettingRow>
  );
}

function protocolBadgeLabel(model: SkydiveConfiguredModelSummary): string {
  if (model.provider === "anthropic" || model.protocol === "anthropic") {
    return "Anthropic";
  }
  if (model.protocol === "openai-responses") {
    return "OpenAI Responses";
  }
  return "OpenAI";
}

function SkydiveVoiceRow({
  status,
  tenantId,
  voiceHref,
}: {
  status: SkydiveStatus;
  tenantId: string;
  voiceHref: string;
}) {
  const t = useT();
  const runtime = useOptionalTeamHubRuntime();
  const policy = useVoiceMediaPolicy(tenantId, Boolean(runtime && tenantId));
  const [voiceSettingsState, setVoiceSettingsState] = useState<{
    readonly tenantId: string;
    readonly settings: TeamHubVoiceSettings;
  } | null>(null);

  useEffect(() => {
    if (!runtime || !tenantId) return;
    let active = true;
    let abort: AbortController | null = null;

    const load = () => {
      abort?.abort();
      const nextAbort = new AbortController();
      abort = nextAbort;
      void teamHubData(
        runtime.client.api.GET("/v0/tenants/{tenantId}/voice-settings", {
          params: { path: { tenantId } },
          signal: nextAbort.signal,
        }),
      ).then(
        (settings) => {
          if (active && !nextAbort.signal.aborted) {
            setVoiceSettingsState({ tenantId, settings });
          }
        },
        () => undefined,
      );
    };

    load();
    const offSpeech = subscribeSpeechConfigChanged((changedTenant) => {
      if (changedTenant === tenantId) load();
    });
    const offSignals = runtime.events.subscribeSignals((signal) => {
      if (changesVoicePolicy(signal, tenantId)) load();
    });
    const onFocus = () => {
      load();
    };
    window.addEventListener("focus", onFocus);

    return () => {
      active = false;
      abort?.abort();
      offSpeech();
      offSignals();
      window.removeEventListener("focus", onFocus);
    };
  }, [runtime, tenantId]);

  const voiceSettings =
    voiceSettingsState?.tenantId === tenantId
      ? voiceSettingsState.settings
      : undefined;

  const localSpeechEnabled = policy?.local_speech_enabled === true;
  const teamHubVoiceSource: "local" | "cloud" | undefined =
    policy || voiceSettings
      ? !localSpeechEnabled && policy
        ? "cloud"
        : voiceSettings?.speech_provider === "local"
          ? "local"
          : voiceSettings?.speech_provider === "cloud"
            ? "cloud"
            : policy?.active_speech_provider === "local"
              ? "local"
              : policy?.active_speech_provider === "cloud" ||
                  policy?.live_supported
                ? "cloud"
                : policy?.local_speech_available
                  ? "local"
                  : undefined
      : undefined;

  const preferredCloud = tenantId ? readCloudLiveProvider(tenantId) : "xai";
  const { selected: selectedCloudProvider } = cloudLiveSelection(
    policy,
    preferredCloud,
  );
  const sonioxConfigured = (policy?.soniox_key?.source ?? "none") !== "none";
  const cloudProviderLabel =
    selectedCloudProvider === "xai"
      ? "xAI (Grok)"
      : selectedCloudProvider === "openai"
        ? "OpenAI"
        : sonioxConfigured
          ? "Soniox"
          : undefined;

  const diskVoice = status.configuredVoice;
  const explicitCloud = voiceSettings?.speech_provider === "cloud";
  const localTtsAllowed =
    voiceSettings?.tts_engine === undefined ||
    voiceSettings.tts_engine === "local";
  const sttRunning = diskVoice ? diskVoice.sttRunning : status.speechReady;
  const sttInstalled = diskVoice
    ? diskVoice.sttInstalled
    : status.speechInstalled;
  const sttModel =
    (sttRunning ? diskVoice?.sttModel : undefined) ??
    (teamHubVoiceSource === "local"
      ? voiceSettings?.local_model_id
      : undefined) ??
    diskVoice?.sttModel;
  const ttsModel = localTtsAllowed
    ? ((diskVoice?.ttsRunning ? diskVoice.ttsModel : undefined) ??
      voiceSettings?.tts_model_id ??
      diskVoice?.ttsModel)
    : undefined;
  const ttsVoice = localTtsAllowed
    ? ((diskVoice?.ttsRunning ? diskVoice.ttsVoice : undefined) ??
      (voiceSettings?.tts_voice || undefined) ??
      diskVoice?.ttsVoice)
    : undefined;
  const hasLocalVoice =
    !explicitCloud &&
    Boolean(sttModel || ttsModel || sttRunning || sttInstalled);

  if (teamHubVoiceSource === "cloud" && cloudProviderLabel) {
    return (
      <SettingRow
        description={t(m.voiceCloudSummary, { provider: cloudProviderLabel })}
        label={t(m.voiceRowLabel)}
      >
        <SettingsStatusBadge tone="neutral">
          {t(m.voiceCloudBadge)}
        </SettingsStatusBadge>
        <Link
          className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
          to={voiceHref}
        >
          <span>{t(m.openVoiceSettings)}</span>
          <Icon icon={ArrowRight01Icon} size={13} />
        </Link>
      </SettingRow>
    );
  }

  if (explicitCloud) {
    return (
      <SettingRow label={t(m.voiceRowLabel)}>
        <SettingsStatusBadge tone="neutral">
          {t(m.modelNotConfigured)}
        </SettingsStatusBadge>
        <Link
          className="inline-flex items-center gap-1 text-xs font-medium text-foreground hover:underline"
          to={voiceHref}
        >
          <span>{t(m.configureInModels)}</span>
          <Icon icon={ArrowRight01Icon} size={13} />
        </Link>
      </SettingRow>
    );
  }

  if (hasLocalVoice) {
    const summaryParts: string[] = [];
    if (sttModel) {
      summaryParts.push(t(m.voiceSttSummary, { model: sttModel }));
    }
    if (ttsModel) {
      summaryParts.push(
        ttsVoice
          ? t(m.voiceTtsWithVoiceSummary, {
              model: ttsModel,
              voice: ttsVoice,
            })
          : t(m.voiceTtsSummary, { model: ttsModel }),
      );
    }
    return (
      <SettingRow
        description={
          summaryParts.length > 0 ? summaryParts.join(" · ") : undefined
        }
        label={t(m.voiceRowLabel)}
      >
        <SettingsStatusBadge tone="neutral">
          {sttRunning ? t(m.voiceReady) : t(m.voiceStandby)}
        </SettingsStatusBadge>
        <Link
          className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
          to={voiceHref}
        >
          <span>{t(m.openVoiceSettings)}</span>
          <Icon icon={ArrowRight01Icon} size={13} />
        </Link>
      </SettingRow>
    );
  }

  if (cloudProviderLabel) {
    return (
      <SettingRow
        description={t(m.voiceCloudSummary, { provider: cloudProviderLabel })}
        label={t(m.voiceRowLabel)}
      >
        <SettingsStatusBadge tone="neutral">
          {t(m.voiceCloudBadge)}
        </SettingsStatusBadge>
        <Link
          className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
          to={voiceHref}
        >
          <span>{t(m.openVoiceSettings)}</span>
          <Icon icon={ArrowRight01Icon} size={13} />
        </Link>
      </SettingRow>
    );
  }

  return (
    <SettingRow label={t(m.voiceRowLabel)}>
      <SettingsStatusBadge tone="neutral">
        {t(m.modelNotConfigured)}
      </SettingsStatusBadge>
      <Link
        className="inline-flex items-center gap-1 text-xs font-medium text-foreground hover:underline"
        to={voiceHref}
      >
        <span>{t(m.configureInModels)}</span>
        <Icon icon={ArrowRight01Icon} size={13} />
      </Link>
    </SettingRow>
  );
}

export function SkydiveSettingsPage() {
  const t = useT();
  const { tenantId = "" } = useParams();
  const shell = getDesktopShell();
  const bridge = shell?.skydive;
  const permissionsBridge = shell?.permissions;
  const [status, setStatus] = useState<SkydiveStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [instructionsOpen, setInstructionsOpen] = useState(false);
  const [instructionsDraft, setInstructionsDraft] = useState("");
  const [memoryCleared, setMemoryCleared] = useState(false);

  useEffect(() => {
    if (!bridge) return;
    let active = true;
    const fetchStatus = () => {
      void bridge
        .getStatus()
        .then((next) => {
          if (active) setStatus(next);
        })
        .catch((err: unknown) => {
          if (active)
            setError(err instanceof Error ? err.message : String(err));
        });
    };
    fetchStatus();
    const off = bridge.onStatus((next) => {
      if (active) setStatus(next);
    });
    const onFocus = () => {
      fetchStatus();
    };
    window.addEventListener("focus", onFocus);
    return () => {
      active = false;
      off();
      window.removeEventListener("focus", onFocus);
    };
  }, [bridge]);

  const runAction = useCallback(
    async (fn: () => Promise<SkydiveStatus>): Promise<boolean> => {
      setBusy(true);
      setError(null);
      try {
        const next = await fn();
        setStatus(next);
        return true;
      } catch (err: unknown) {
        setError(err instanceof Error ? err.message : String(err));
        return false;
      } finally {
        setBusy(false);
      }
    },
    [],
  );

  const runPermissionRequest = useCallback(
    async (
      permission: SkydivePermissionName,
      action: SkydivePermissionAction,
    ) => {
      if (!bridge) return;
      setBusy(true);
      setError(null);
      try {
        const nextPermissions = await bridge.requestPermission(
          permission,
          action,
        );
        setStatus((prev) =>
          prev ? { ...prev, permissions: nextPermissions } : prev,
        );
      } catch (err: unknown) {
        setError(err instanceof Error ? err.message : String(err));
      } finally {
        setBusy(false);
      }
    },
    [bridge],
  );

  if (!bridge) {
    return (
      <SettingsPage title={t(m.title)}>
        <SettingsCard
          className="px-4 py-6 text-sm text-muted-foreground"
          divided={false}
        >
          {t(m.desktopOnly)}
        </SettingsCard>
      </SettingsPage>
    );
  }

  const platform: SkydivePlatform =
    status?.platform ?? shell?.platform ?? "darwin";
  const defaultShortcut =
    status?.defaultLauncherShortcut ??
    (platform === "darwin" ? "Command+Shift+Space" : "Ctrl+Shift+Space");

  const configuredByok: SkydiveConfiguredModelSummary | undefined =
    status?.configuredByok ??
    (status?.activeModel?.source === "byok" ? status.activeModel : undefined);
  const configuredLocalModels: readonly SkydiveConfiguredModelSummary[] =
    status?.configuredLocalVisionModels &&
    status.configuredLocalVisionModels.length > 0
      ? status.configuredLocalVisionModels
      : status?.configuredLocalVision
        ? [status.configuredLocalVision]
        : status?.activeModel?.source === "local-downloaded"
          ? [status.activeModel]
          : [];
  const rawConfiguredLocal: SkydiveConfiguredModelSummary | undefined =
    status?.configuredLocalVision ?? configuredLocalModels[0];
  const activeRunningLocal =
    status?.activeModel?.source === "local-downloaded"
      ? configuredLocalModels.find(
          (item) =>
            Boolean(item.baseUrl) &&
            item.model === status.activeModel!.model &&
            item.baseUrl === status.activeModel!.baseUrl,
        )
      : undefined;
  const configuredLocal: SkydiveConfiguredModelSummary | undefined =
    rawConfiguredLocal && !rawConfiguredLocal.baseUrl && activeRunningLocal
      ? activeRunningLocal
      : rawConfiguredLocal;
  const configuredLocalRunnable = Boolean(configuredLocal?.baseUrl);

  const activeSource: "byok" | "local-downloaded" | undefined =
    status?.activeModel?.source ??
    (status?.modelSource === "local-downloaded"
      ? configuredLocalRunnable
        ? "local-downloaded"
        : undefined
      : configuredByok
        ? "byok"
        : undefined);

  const pointerSpeedMode: SkydivePointerSpeedMode =
    status?.pointerSpeedMode ?? "balanced";
  const customInstructions = (status?.customInstructions ?? "").trim();

  const missingMacPermissions =
    platform === "darwin" && status
      ? (
          [
            {
              id: "screen_recording",
              label: t(m.permScreenRecording),
              value: status.permissions.screen_recording,
            },
            {
              id: "accessibility",
              label: t(m.permAccessibility),
              value: status.permissions.accessibility,
            },
            {
              id: "microphone",
              label: t(m.permMicrophone),
              value: status.permissions.microphone,
            },
          ] as const
        ).filter((perm) => perm.value !== "granted")
      : [];

  const showMacPermissionsCard =
    platform === "darwin" &&
    Boolean(
      status &&
      (missingMacPermissions.length > 0 ||
        status.permissions.relaunch_required),
    );

  const modelsHref = tenantId ? `/t/${tenantId}/settings/models` : "../models";
  const voiceHref = tenantId ? `/t/${tenantId}/settings/voice` : "../voice";

  return (
    <SettingsPage title={t(m.title)}>
      {error ? <FormFeedback tone="danger">{error}</FormFeedback> : null}

      {status && !status.available ? (
        <SettingsCard
          className="px-4 py-6 text-sm text-muted-foreground"
          divided={false}
        >
          {t(m.bundleUnavailable)}
        </SettingsCard>
      ) : null}

      {status ? (
        <>
          <SettingsSection
            actions={
              <Link
                className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
                to={modelsHref}
              >
                <span>{t(m.openModels)}</span>
                <Icon icon={ArrowRight01Icon} size={13} />
              </Link>
            }
            title={t(m.modelSectionTitle)}
          >
            <SettingsCard>
              <SettingRow
                description={
                  configuredByok ? (
                    <span className="inline-flex max-w-full flex-wrap items-center gap-x-1.5 gap-y-0.5">
                      <span className="truncate font-mono text-foreground">
                        {configuredByok.model}
                      </span>
                      {configuredByok.baseUrl ? (
                        <>
                          <span aria-hidden="true">·</span>
                          <span className="truncate">
                            {configuredByok.baseUrl}
                          </span>
                        </>
                      ) : null}
                    </span>
                  ) : undefined
                }
                label={t(m.sourceByok)}
              >
                {configuredByok ? (
                  <>
                    <SettingsStatusBadge tone="neutral">
                      {protocolBadgeLabel(configuredByok)}
                    </SettingsStatusBadge>
                    <Button
                      aria-pressed={activeSource === "byok"}
                      disabled={busy}
                      onClick={() => {
                        if (activeSource === "byok") return;
                        void runAction(() =>
                          bridge.updatePreferences({ modelSource: "byok" }),
                        );
                      }}
                      size="compact"
                      tone={activeSource === "byok" ? "primary" : "secondary"}
                    >
                      {activeSource === "byok"
                        ? t(m.modelActive)
                        : t(m.modelUse)}
                    </Button>
                  </>
                ) : (
                  <>
                    <SettingsStatusBadge tone="neutral">
                      {t(m.modelNotConfigured)}
                    </SettingsStatusBadge>
                    <Link
                      className="inline-flex items-center gap-1 text-xs font-medium text-foreground hover:underline"
                      to={modelsHref}
                    >
                      <span>{t(m.configureInModels)}</span>
                      <Icon icon={ArrowRight01Icon} size={13} />
                    </Link>
                  </>
                )}
              </SettingRow>

              <SettingRow
                description={
                  configuredLocal && configuredLocalModels.length === 1 ? (
                    <span className="inline-flex max-w-full flex-wrap items-center gap-x-1.5 gap-y-0.5">
                      <span className="truncate font-mono text-foreground">
                        {configuredLocal.displayName ?? configuredLocal.model}
                      </span>
                      {configuredLocal.displayName &&
                      configuredLocal.displayName !== configuredLocal.model ? (
                        <>
                          <span aria-hidden="true">·</span>
                          <span className="truncate font-mono">
                            {configuredLocal.model}
                          </span>
                        </>
                      ) : null}
                    </span>
                  ) : configuredLocal?.baseUrl ? (
                    <span className="truncate">{configuredLocal.baseUrl}</span>
                  ) : undefined
                }
                label={t(m.sourceLocal)}
              >
                {configuredLocal ? (
                  <>
                    {configuredLocalModels.length > 1 ? (
                      <div className="min-w-0 sm:max-w-56">
                        <Select
                          align="right"
                          aria-label={t(m.sourceLocal)}
                          disabled={busy}
                          onValueChange={(value) => {
                            const chosen = configuredLocalModels.find(
                              (item) => (item.id ?? item.model) === value,
                            );
                            void runAction(() =>
                              bridge.updatePreferences(
                                chosen?.baseUrl
                                  ? {
                                      modelSource: "local-downloaded",
                                      localModelId: value,
                                    }
                                  : { localModelId: value },
                              ),
                            );
                          }}
                          value={configuredLocal.id ?? configuredLocal.model}
                          variant="pill"
                        >
                          {configuredLocalModels.map((item) => {
                            const itemKey = item.id ?? item.model;
                            const label = item.displayName ?? item.model;
                            return (
                              <SelectItem
                                disabled={!item.baseUrl}
                                key={itemKey}
                                value={itemKey}
                              >
                                {item.loaded === false
                                  ? `${label} (${t(m.modelNotLoaded)})`
                                  : label}
                              </SelectItem>
                            );
                          })}
                        </Select>
                      </div>
                    ) : null}
                    {configuredLocalRunnable ? (
                      <>
                        {configuredLocal.loaded === false &&
                        configuredLocalModels.length === 1 ? (
                          <SettingsStatusBadge tone="neutral">
                            {t(m.modelNotLoaded)}
                          </SettingsStatusBadge>
                        ) : null}
                        <Button
                          aria-pressed={activeSource === "local-downloaded"}
                          disabled={busy}
                          onClick={() => {
                            if (activeSource === "local-downloaded") return;
                            void runAction(() =>
                              bridge.updatePreferences({
                                modelSource: "local-downloaded",
                                localModelId:
                                  configuredLocal.id ?? configuredLocal.model,
                              }),
                            );
                          }}
                          size="compact"
                          tone={
                            activeSource === "local-downloaded"
                              ? "primary"
                              : "secondary"
                          }
                        >
                          {activeSource === "local-downloaded"
                            ? t(m.modelActive)
                            : t(m.modelUse)}
                        </Button>
                      </>
                    ) : (
                      <>
                        <SettingsStatusBadge tone="neutral">
                          {t(m.modelNotLoaded)}
                        </SettingsStatusBadge>
                        <Link
                          className="inline-flex items-center gap-1 text-xs font-medium text-foreground hover:underline"
                          to={modelsHref}
                        >
                          <span>{t(m.openModels)}</span>
                          <Icon icon={ArrowRight01Icon} size={13} />
                        </Link>
                      </>
                    )}
                  </>
                ) : (
                  <>
                    <SettingsStatusBadge tone="neutral">
                      {t(m.modelNotConfigured)}
                    </SettingsStatusBadge>
                    <Link
                      className="inline-flex items-center gap-1 text-xs font-medium text-foreground hover:underline"
                      to={modelsHref}
                    >
                      <span>{t(m.configureInModels)}</span>
                      <Icon icon={ArrowRight01Icon} size={13} />
                    </Link>
                  </>
                )}
              </SettingRow>
            </SettingsCard>
          </SettingsSection>

          <SettingsSection title={t(m.interactionSectionTitle)}>
            <SettingsCard>
              <ShortcutRecorderRow
                busy={busy}
                capabilities={status.capabilities}
                companionConnected={status.companionConnected}
                defaultShortcut={defaultShortcut}
                onSaveShortcut={(nextShortcut) => {
                  void runAction(() =>
                    bridge.updatePreferences({
                      launcherShortcut: nextShortcut,
                    }),
                  );
                }}
                platform={platform}
                running={status.running}
                shortcut={status.launcherShortcut}
              />

              <SettingRow label={t(m.mouseSpeedLabel)}>
                <div className="min-w-0">
                  <Select
                    align="right"
                    aria-label={t(m.mouseSpeedLabel)}
                    disabled={busy}
                    onValueChange={(value) => {
                      if (
                        value === "deliberate" ||
                        value === "balanced" ||
                        value === "fast"
                      ) {
                        void runAction(() =>
                          bridge.updatePreferences({ pointerSpeedMode: value }),
                        );
                      }
                    }}
                    value={pointerSpeedMode}
                    variant="pill"
                  >
                    <SelectItem value="deliberate">
                      {t(m.mouseSpeedDeliberate)}
                    </SelectItem>
                    <SelectItem value="balanced">
                      {t(m.mouseSpeedBalanced)}
                    </SelectItem>
                    <SelectItem value="fast">{t(m.mouseSpeedFast)}</SelectItem>
                  </Select>
                </div>
              </SettingRow>

              <SettingRow label={t(m.customInstructionsLabel)}>
                {customInstructions ? (
                  <span className="max-w-56 truncate text-xs text-muted-foreground">
                    {customInstructions}
                  </span>
                ) : (
                  <SettingsStatusBadge tone="neutral">
                    {t(m.customInstructionsNotSet)}
                  </SettingsStatusBadge>
                )}
                <Button
                  disabled={busy}
                  onClick={() => {
                    setInstructionsDraft(status.customInstructions ?? "");
                    setInstructionsOpen(true);
                  }}
                  size="compact"
                  tone="secondary"
                >
                  {t(m.customInstructionsEdit)}
                </Button>
              </SettingRow>

              <SkydiveMicrophoneRow tenantId={tenantId} />

              <SkydiveVoiceRow
                status={status}
                tenantId={tenantId}
                voiceHref={voiceHref}
              />

              {bridge.clearMemory ? (
                <SettingRow label={t(m.clearTaskMemoryLabel)}>
                  {memoryCleared ? (
                    <SettingsStatusBadge tone="neutral">
                      {t(m.clearTaskMemoryDone)}
                    </SettingsStatusBadge>
                  ) : null}
                  <Button
                    disabled={busy}
                    onClick={() => {
                      setMemoryCleared(false);
                      void runAction(() => bridge.clearMemory!()).then((ok) => {
                        if (ok) setMemoryCleared(true);
                      });
                    }}
                    size="compact"
                    tone="secondary"
                  >
                    <Icon icon={Cancel01Icon} size={13} />
                    <span>{t(m.clearTaskMemoryAction)}</span>
                  </Button>
                </SettingRow>
              ) : null}
            </SettingsCard>
          </SettingsSection>

          {showMacPermissionsCard ? (
            <SettingsSection
              actions={
                (status.permissions.relaunch_required ||
                  status.permissions.screen_recording !== "granted") &&
                permissionsBridge ? (
                  <Button
                    disabled={busy}
                    onClick={() => {
                      void permissionsBridge.act({
                        action: "relaunch",
                        subject: "linger",
                      });
                    }}
                    size="compact"
                    tone="secondary"
                  >
                    {t(m.relaunchLinger)}
                  </Button>
                ) : undefined
              }
              title={t(m.macPermissionsTitle)}
            >
              <SettingsCard>
                {missingMacPermissions.map((perm) => (
                  <SettingRow key={perm.id} label={perm.label}>
                    <SettingsStatusBadge
                      tone={perm.value === "denied" ? "warning" : "neutral"}
                    >
                      {perm.value === "denied"
                        ? t(m.permRequired)
                        : t(m.permNotDetermined)}
                    </SettingsStatusBadge>
                    <Button
                      disabled={busy}
                      onClick={() => {
                        void runPermissionRequest(perm.id, "prompt");
                      }}
                      size="compact"
                      tone="secondary"
                    >
                      {t(m.requestPermission)}
                    </Button>
                    <Button
                      disabled={busy}
                      onClick={() => {
                        void runPermissionRequest(perm.id, "open_settings");
                      }}
                      size="compact"
                      tone="ghost"
                    >
                      {t(m.openSettings)}
                    </Button>
                  </SettingRow>
                ))}
              </SettingsCard>
            </SettingsSection>
          ) : null}

          {status.lastError ? (
            <FormFeedback tone="warning">
              {t(m.runtimeStatusError, { error: status.lastError })}
            </FormFeedback>
          ) : null}

          {instructionsOpen ? (
            <ModalDialog
              closeOnBackdrop
              footer={
                <>
                  <Button
                    disabled={busy}
                    onClick={() => setInstructionsOpen(false)}
                    size="compact"
                    tone="ghost"
                  >
                    {t(m.customInstructionsCancel)}
                  </Button>
                  <Button
                    disabled={busy}
                    onClick={() => {
                      void runAction(() =>
                        bridge.updatePreferences({
                          customInstructions: instructionsDraft.trim(),
                        }),
                      ).then((ok) => {
                        if (ok) setInstructionsOpen(false);
                      });
                    }}
                    size="compact"
                    tone="primary"
                  >
                    {t(m.customInstructionsSave)}
                  </Button>
                </>
              }
              onClose={() => setInstructionsOpen(false)}
              size="md"
              title={t(m.customInstructionsDialogTitle)}
            >
              <textarea
                aria-label={t(m.customInstructionsLabel)}
                className="ui-field-control min-h-32 w-full resize-y px-3 py-2 text-sm"
                data-autofocus
                disabled={busy}
                maxLength={8000}
                onChange={(event) => setInstructionsDraft(event.target.value)}
                placeholder={t(m.customInstructionsPlaceholder)}
                rows={5}
                value={instructionsDraft}
              />
            </ModalDialog>
          ) : null}
        </>
      ) : null}
    </SettingsPage>
  );
}
