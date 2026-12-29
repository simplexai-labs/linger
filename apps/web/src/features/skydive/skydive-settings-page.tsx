import {
  Alert02Icon,
  ArrowDown01Icon,
  ArrowRight01Icon,
} from "@hugeicons/core-free-icons";
import { QueryClientContext } from "@tanstack/react-query";
import { useCallback, useContext, useEffect, useId, useState } from "react";
import { Link, useParams } from "react-router";

import { Button, buttonClassName } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { Select, SelectItem } from "@/components/ui/select";
import {
  describeVoiceMediaError,
  discoverVoiceMicrophones,
  listVoiceMicrophones,
  type VoiceMicrophoneDevice,
} from "@/features/rooms/voice-control/microphone-devices";
import {
  changesVoicePolicy,
  publishVoiceMediaPolicy,
  subscribeSpeechConfigChanged,
  subscribeVoiceMediaPolicy,
  useVoiceMediaPolicy,
} from "@/features/rooms/voice-control/use-voice-media-policy";
import { useOptionalVoiceControl } from "@/features/rooms/voice-control/voice-control-context";
import {
  cloudLiveSelection,
  cloudLiveStorageKey,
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
import { cn } from "@/lib/cn";

import { skydiveSettingsMessages as m } from "./skydive-settings.messages";
import {
  InlineDownloadedSttPanel,
  InlineDownloadedTtsPanel,
  InlineLocalVisionPanel,
  SkydiveInlineByokForm,
} from "./skydive-inline-config";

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

const MAC_SHORTCUT_PRESETS = [
  "Command+Shift+Space",
  "Option+Space",
  "Control+Space",
  "Command+Space",
  "Control+Option+Space",
] as const;

const NON_MAC_SHORTCUT_PRESETS = [
  "Ctrl+Shift+Space",
  "Alt+Space",
  "Ctrl+Space",
  "Ctrl+Alt+Space",
  "Alt+Shift+Space",
] as const;

function canonicalizeShortcutForPlatform(
  shortcut: string,
  platform: SkydivePlatform,
): string {
  if (isShortcutDisabled(shortcut)) return "none";
  const parts = shortcut
    .split("+")
    .map((part) => part.trim())
    .filter(Boolean);
  if (parts.length === 0) return "none";
  const mapped = parts.map((token) => {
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
  });
  return mapped.join("+");
}

function ShortcutSelectorRow({
  busy,
  capabilities,
  companionConnected,
  onSaveShortcut,
  platform,
  running,
  shortcut,
}: {
  busy: boolean;
  capabilities?: readonly string[];
  companionConnected: boolean;
  onSaveShortcut: (nextShortcut: string) => void;
  platform: SkydivePlatform;
  running: boolean;
  shortcut: string;
}) {
  const t = useT();
  const presets: readonly string[] =
    platform === "darwin" ? MAC_SHORTCUT_PRESETS : NON_MAC_SHORTCUT_PRESETS;
  const currentValue = canonicalizeShortcutForPlatform(shortcut, platform);
  const disabled = currentValue === "none";
  const showWinHotkeyConflict =
    !disabled &&
    platform === "win32" &&
    running &&
    companionConnected &&
    Array.isArray(capabilities) &&
    !capabilities.includes("hotkey");

  const options =
    disabled || presets.includes(currentValue)
      ? presets
      : [currentValue, ...presets];

  return (
    <SettingRow
      footer={
        showWinHotkeyConflict ? (
          <div className="mt-2 flex flex-wrap items-center gap-2 text-xs">
            <SettingsStatusBadge tone="warning">
              {t(m.shortcutConflictBadge)}
            </SettingsStatusBadge>
          </div>
        ) : undefined
      }
      label={t(m.launcherShortcutLabel)}
    >
      <div className="min-w-0">
        <Select
          align="right"
          aria-label={t(m.launcherShortcutLabel)}
          disabled={busy}
          onValueChange={(value) => {
            if (value === currentValue) return;
            onSaveShortcut(value);
          }}
          value={currentValue}
          variant="pill"
        >
          {options.map((option) => (
            <SelectItem key={option} value={option}>
              {formatShortcutForDisplay(option, platform)}
            </SelectItem>
          ))}
          <SelectItem value="none">{t(m.disableShortcut)}</SelectItem>
        </Select>
      </div>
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

function localModelKey(item: SkydiveConfiguredModelSummary): string {
  return item.id ?? item.model;
}

function isLocalModelRunnable(
  item: SkydiveConfiguredModelSummary | undefined,
): boolean {
  return Boolean(item?.baseUrl) && item?.loaded !== false;
}

function SkydiveByokRow({
  active,
  busy,
  configuredByok,
  modelsByokConfigured,
  onResetOverride,
  onSaveOverride,
  onSelect,
}: {
  active: boolean;
  busy: boolean;
  configuredByok?: SkydiveConfiguredModelSummary;
  modelsByokConfigured: boolean;
  onResetOverride: () => Promise<boolean>;
  onSaveOverride: (patch: SkydiveByokOverridePatch) => Promise<boolean>;
  onSelect: () => void;
}) {
  const t = useT();
  const [expanded, setExpanded] = useState(false);
  const panelId = useId();

  return (
    <section
      aria-label={t(m.sourceByok)}
      className={cn(
        "overflow-hidden transition-colors duration-150 first:rounded-t-2xl last:rounded-b-2xl motion-reduce:transition-none",
        expanded ? "bg-muted/[0.14]" : "hover:bg-muted/30",
      )}
    >
      <div className="relative px-4 py-3">
        <div className="flex min-h-10 items-center justify-between gap-3">
          <button
            aria-controls={panelId}
            aria-expanded={expanded}
            className="flex min-w-0 flex-1 cursor-pointer flex-col rounded-md text-left after:absolute after:inset-0 after:z-[1] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
            onClick={() => setExpanded((prev) => !prev)}
            type="button"
          >
            <span className="text-sm font-medium text-foreground">
              {t(m.sourceByok)}
            </span>
            {!expanded && configuredByok ? (
              <span className="mt-0.5 block max-w-full truncate font-mono text-xs text-muted-foreground">
                {configuredByok.model}
              </span>
            ) : null}
          </button>
          <div className="flex shrink-0 items-center gap-2">
            {configuredByok ? (
              <>
                {!expanded ? (
                  <SettingsStatusBadge tone="neutral">
                    {protocolBadgeLabel(configuredByok)}
                  </SettingsStatusBadge>
                ) : null}
                <Button
                  aria-pressed={active}
                  className="relative z-10"
                  disabled={busy}
                  onClick={() => {
                    if (active) return;
                    onSelect();
                  }}
                  size="compact"
                  tone={active ? "primary" : "secondary"}
                >
                  {active ? t(m.modelActive) : t(m.modelUse)}
                </Button>
              </>
            ) : (
              <>
                <SettingsStatusBadge tone="neutral">
                  {t(m.modelNotConfigured)}
                </SettingsStatusBadge>
                {!expanded ? (
                  <span className="text-xs font-medium text-foreground">
                    {t(m.configureInModels)}
                  </span>
                ) : null}
              </>
            )}
            <span
              aria-hidden
              className="flex size-7 shrink-0 items-center justify-center rounded-md text-muted-foreground/60"
            >
              <Icon
                className={cn(
                  "transition-transform duration-150 motion-reduce:transition-none",
                  expanded ? "rotate-0" : "-rotate-90",
                )}
                icon={ArrowDown01Icon}
                size={14}
              />
            </span>
          </div>
        </div>
      </div>

      {expanded ? (
        <div
          className="border-t border-border/40 bg-muted/20 px-4 py-3.5"
          id={panelId}
        >
          <SkydiveInlineByokForm
            active={active}
            busy={busy}
            configuredByok={configuredByok}
            modelsByokConfigured={modelsByokConfigured}
            onResetOverride={onResetOverride}
            onSaveOverride={onSaveOverride}
          />
        </div>
      ) : null}
    </section>
  );
}

function SkydiveLocalModelsRow({
  activeLocalKey,
  activeSource,
  busy,
  canInlineConfig,
  configuredLocal,
  configuredLocalModels,
  modelsHref,
  onConfigChanged,
  onSelectLocalModel,
  tenantId,
}: {
  activeLocalKey?: string;
  activeSource?: "byok" | "local-downloaded";
  busy: boolean;
  canInlineConfig: boolean;
  configuredLocal?: SkydiveConfiguredModelSummary;
  configuredLocalModels: readonly SkydiveConfiguredModelSummary[];
  modelsHref: string;
  onConfigChanged: () => void;
  onSelectLocalModel: (localModelId: string) => void;
  tenantId: string;
}) {
  const t = useT();
  const [expanded, setExpanded] = useState(false);
  const panelId = useId();

  const hasConfiguredLocal = Boolean(
    configuredLocal && configuredLocalModels.length > 0,
  );
  const configuredLocalRunnable = isLocalModelRunnable(configuredLocal);
  const isLocalActive =
    activeSource === "local-downloaded" && configuredLocalRunnable;
  const primaryTitle = configuredLocal
    ? (configuredLocal.displayName ?? configuredLocal.model)
    : undefined;

  return (
    <section
      aria-label={t(m.sourceLocal)}
      className={cn(
        "overflow-hidden transition-colors duration-150 first:rounded-t-2xl last:rounded-b-2xl motion-reduce:transition-none",
        expanded ? "bg-muted/[0.14]" : "hover:bg-muted/30",
      )}
    >
      <div className="relative px-4 py-3">
        <div className="flex min-h-10 items-center justify-between gap-3">
          <button
            aria-controls={panelId}
            aria-expanded={expanded}
            className="flex min-w-0 flex-1 cursor-pointer flex-col rounded-md text-left after:absolute after:inset-0 after:z-[1] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
            onClick={() => setExpanded((prev) => !prev)}
            type="button"
          >
            <span className="text-sm font-medium text-foreground">
              {t(m.sourceLocal)}
            </span>
            {!expanded && primaryTitle ? (
              <span className="mt-0.5 flex max-w-full items-center gap-1.5 text-xs text-muted-foreground">
                <span className="truncate font-mono">{primaryTitle}</span>
                {configuredLocalModels.length > 1 ? (
                  <>
                    <span aria-hidden="true">·</span>
                    <span className="shrink-0">
                      {t(m.localModelsCount, {
                        count: configuredLocalModels.length,
                      })}
                    </span>
                  </>
                ) : null}
              </span>
            ) : null}
          </button>
          <div className="flex shrink-0 items-center gap-2">
            {hasConfiguredLocal && configuredLocal ? (
              configuredLocalRunnable ? (
                <Button
                  aria-pressed={isLocalActive}
                  className="relative z-10"
                  disabled={busy}
                  onClick={() => {
                    if (isLocalActive) return;
                    onSelectLocalModel(localModelKey(configuredLocal));
                  }}
                  size="compact"
                  tone={isLocalActive ? "primary" : "secondary"}
                >
                  {isLocalActive ? t(m.modelActive) : t(m.modelUse)}
                </Button>
              ) : (
                <>
                  <SettingsStatusBadge tone="neutral">
                    {t(m.modelNotLoaded)}
                  </SettingsStatusBadge>
                  {!expanded ? (
                    <span className="text-xs font-medium text-foreground">
                      {t(m.configureInModels)}
                    </span>
                  ) : null}
                </>
              )
            ) : (
              <>
                <SettingsStatusBadge tone="neutral">
                  {t(m.modelNotConfigured)}
                </SettingsStatusBadge>
                {!expanded ? (
                  <span className="text-xs font-medium text-foreground">
                    {t(m.configureInModels)}
                  </span>
                ) : null}
              </>
            )}
            <span
              aria-hidden
              className="flex size-7 shrink-0 items-center justify-center rounded-md text-muted-foreground/60"
            >
              <Icon
                className={cn(
                  "transition-transform duration-150 motion-reduce:transition-none",
                  expanded ? "rotate-0" : "-rotate-90",
                )}
                icon={ArrowDown01Icon}
                size={14}
              />
            </span>
          </div>
        </div>
      </div>

      {expanded ? (
        <div
          className="border-t border-border/40 bg-muted/20 px-4 py-3.5"
          id={panelId}
        >
          {canInlineConfig ? (
            <InlineLocalVisionPanel
              activeLocalKey={activeLocalKey}
              activeSource={activeSource}
              busy={busy}
              configuredLocalModels={configuredLocalModels}
              modelsHref={modelsHref}
              onConfigChanged={onConfigChanged}
              onSelectLocalModel={onSelectLocalModel}
              tenantId={tenantId}
            />
          ) : configuredLocalModels.length > 0 ? (
            <ul className="divide-y divide-border/40">
              {configuredLocalModels.map((item) => {
                const itemKey = localModelKey(item);
                const itemRunnable = isLocalModelRunnable(item);
                const itemActive =
                  activeSource === "local-downloaded" &&
                  itemRunnable &&
                  itemKey === activeLocalKey;
                const itemTitle = item.displayName ?? item.model;
                const showModelId =
                  Boolean(item.displayName) && item.displayName !== item.model;
                return (
                  <li
                    className="flex flex-wrap items-center justify-between gap-2 py-2 first:pt-0 last:pb-0"
                    key={itemKey}
                  >
                    <div className="min-w-0 flex-1">
                      <div className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5">
                        <span className="truncate text-xs font-medium text-foreground">
                          {itemTitle}
                        </span>
                        {showModelId ? (
                          <span className="truncate font-mono text-xs text-muted-foreground">
                            {item.model}
                          </span>
                        ) : null}
                      </div>
                      {itemRunnable && item.baseUrl ? (
                        <p className="mt-0.5 truncate font-mono text-xs text-muted-foreground">
                          {item.baseUrl}
                        </p>
                      ) : null}
                    </div>
                    <div className="flex shrink-0 items-center gap-2">
                      <SettingsStatusBadge tone="neutral">
                        {itemRunnable && item.loaded !== false
                          ? t(m.modelLoaded)
                          : t(m.modelNotLoaded)}
                      </SettingsStatusBadge>
                      {itemRunnable ? (
                        <Button
                          aria-label={
                            itemActive
                              ? t(m.modelActiveNamed, { name: itemTitle })
                              : t(m.modelUseNamed, { name: itemTitle })
                          }
                          aria-pressed={itemActive}
                          disabled={busy}
                          onClick={() => {
                            if (itemActive) return;
                            onSelectLocalModel(itemKey);
                          }}
                          size="compact"
                          tone={itemActive ? "primary" : "secondary"}
                        >
                          {itemActive ? t(m.modelActive) : t(m.modelUse)}
                        </Button>
                      ) : null}
                    </div>
                  </li>
                );
              })}
            </ul>
          ) : (
            <Link
              className="flex items-center justify-between gap-2 rounded-xl bg-card px-3.5 py-2.5 text-xs font-medium text-foreground shadow-outline transition-colors hover:bg-muted/30"
              to={modelsHref}
            >
              <span>{t(m.openModels)}</span>
              <Icon
                className="text-muted-foreground/70"
                icon={ArrowRight01Icon}
                size={14}
              />
            </Link>
          )}
        </div>
      ) : null}
    </section>
  );
}

function SkydiveVoiceSection({
  busy,
  canInlineConfig,
  onConfigChanged,
  onSetSpokenReplies,
  status,
  tenantId,
  voiceHref,
}: {
  busy: boolean;
  canInlineConfig: boolean;
  onConfigChanged: () => void;
  onSetSpokenReplies: (enabled: boolean) => Promise<boolean>;
  status: SkydiveStatus;
  tenantId: string;
  voiceHref: string;
}) {
  const t = useT();
  const [sttExpanded, setSttExpanded] = useState(false);
  const [ttsExpanded, setTtsExpanded] = useState(false);
  const sttPanelId = useId();
  const ttsPanelId = useId();
  const runtime = useOptionalTeamHubRuntime();
  const policy = useVoiceMediaPolicy(tenantId, Boolean(runtime && tenantId));
  const [voiceSettingsState, setVoiceSettingsState] = useState<{
    readonly tenantId: string;
    readonly settings: TeamHubVoiceSettings;
  } | null>(null);
  const [preferredCloudState, setPreferredCloudState] = useState<{
    readonly tenantId: string;
    readonly provider: "xai" | "openai";
  }>(() => ({
    tenantId,
    provider: tenantId ? readCloudLiveProvider(tenantId) : "xai",
  }));

  useEffect(() => {
    const syncPreferredCloud = () => {
      setPreferredCloudState({
        tenantId,
        provider: tenantId ? readCloudLiveProvider(tenantId) : "xai",
      });
    };
    const onStorage = (event: StorageEvent) => {
      if (
        event.key === null ||
        (tenantId && event.key === cloudLiveStorageKey(tenantId))
      ) {
        syncPreferredCloud();
      }
    };

    if (!runtime || !tenantId) {
      window.addEventListener("focus", syncPreferredCloud);
      window.addEventListener("storage", onStorage);
      return () => {
        window.removeEventListener("focus", syncPreferredCloud);
        window.removeEventListener("storage", onStorage);
      };
    }

    let active = true;
    let abort: AbortController | null = null;
    let ignoringOwnPolicyPublish = false;

    const load = (includePolicy = false) => {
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
      if (includePolicy) {
        void teamHubData(
          runtime.client.api.GET("/v0/tenants/{tenantId}/voice-media-policy", {
            params: { path: { tenantId } },
            signal: nextAbort.signal,
          }),
        ).then(
          (nextPolicy) => {
            if (active && !nextAbort.signal.aborted) {
              ignoringOwnPolicyPublish = true;
              try {
                publishVoiceMediaPolicy(tenantId, nextPolicy);
              } finally {
                ignoringOwnPolicyPublish = false;
              }
            }
          },
          () => undefined,
        );
      }
    };

    load(false);
    const offSpeech = subscribeSpeechConfigChanged((changedTenant) => {
      if (changedTenant === tenantId) {
        load(true);
        onConfigChanged();
      }
    });
    const offPolicy = subscribeVoiceMediaPolicy((changedTenant) => {
      if (changedTenant === tenantId && !ignoringOwnPolicyPublish) {
        load(false);
        onConfigChanged();
      }
    });
    const offSignals = runtime.events.subscribeSignals((signal) => {
      if (changesVoicePolicy(signal, tenantId)) {
        load(false);
        onConfigChanged();
      }
    });
    const onFocus = () => {
      syncPreferredCloud();
      load(true);
    };
    window.addEventListener("focus", onFocus);
    window.addEventListener("storage", onStorage);

    return () => {
      active = false;
      abort?.abort();
      offSpeech();
      offPolicy();
      offSignals();
      window.removeEventListener("focus", onFocus);
      window.removeEventListener("storage", onStorage);
    };
  }, [onConfigChanged, runtime, tenantId]);

  const handleCloudProviderChange = useCallback(() => {
    setPreferredCloudState({
      tenantId,
      provider: tenantId ? readCloudLiveProvider(tenantId) : "xai",
    });
    onConfigChanged();
  }, [onConfigChanged, tenantId]);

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

  const preferredCloud =
    preferredCloudState.tenantId === tenantId
      ? preferredCloudState.provider
      : tenantId
        ? readCloudLiveProvider(tenantId)
        : "xai";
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
  const cloudModeForced =
    voiceSettings?.speech_provider === "cloud" ||
    Boolean(policy && !localSpeechEnabled);
  const localModeForced =
    !cloudModeForced && voiceSettings?.speech_provider === "local";
  const localTtsAllowed = voiceSettings?.tts_engine !== "system";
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
  const hasLocalStt =
    !cloudModeForced && Boolean(sttModel || sttRunning || sttInstalled);

  let sttBadgeLabel: string;
  let sttDetail: string | undefined;
  let sttConfigured = true;
  if (teamHubVoiceSource === "cloud" && cloudProviderLabel) {
    sttBadgeLabel = t(m.voiceCloudSummary, { provider: cloudProviderLabel });
    sttDetail = sttBadgeLabel;
  } else if (cloudModeForced) {
    sttBadgeLabel = t(m.modelNotConfigured);
    sttConfigured = false;
  } else if (hasLocalStt) {
    sttBadgeLabel = sttRunning ? t(m.voiceReady) : t(m.voiceStandby);
    sttDetail = sttModel;
  } else if (!localModeForced && cloudProviderLabel) {
    sttBadgeLabel = t(m.voiceCloudSummary, { provider: cloudProviderLabel });
    sttDetail = sttBadgeLabel;
  } else {
    sttBadgeLabel = t(m.modelNotConfigured);
    sttConfigured = false;
  }

  const ttsModel = localTtsAllowed
    ? ((diskVoice?.ttsRunning ? diskVoice.ttsModel : undefined) ??
      voiceSettings?.tts_model_id ??
      diskVoice?.ttsModel)
    : undefined;
  const ttsInstalled =
    localTtsAllowed &&
    Boolean(
      ttsModel ||
      diskVoice?.ttsInstalled ||
      (diskVoice?.installedTtsModels &&
        diskVoice.installedTtsModels.length > 0),
    );
  const spokenRepliesEnabled =
    status.spokenRepliesEnabled ?? Boolean(ttsModel || diskVoice?.ttsRunning);

  let ttsBadgeLabel: string;
  let ttsConfigured = true;
  if (!ttsInstalled) {
    ttsBadgeLabel = t(m.modelNotConfigured);
    ttsConfigured = false;
  } else if (!spokenRepliesEnabled) {
    ttsBadgeLabel = t(m.voiceTtsOffBadge);
  } else {
    ttsBadgeLabel = t(m.voiceTtsOnBadge);
  }

  const rawInstalledTts = localTtsAllowed
    ? (diskVoice?.installedTtsModels ?? [])
    : [];
  const fallbackTtsModels = ttsModel
    ? rawInstalledTts.includes(ttsModel)
      ? rawInstalledTts
      : [ttsModel, ...rawInstalledTts]
    : rawInstalledTts;

  return (
    <SettingsSection
      actions={
        <Link
          className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
          to={voiceHref}
        >
          <span>{t(m.openVoiceSettings)}</span>
          <Icon icon={ArrowRight01Icon} size={13} />
        </Link>
      }
      title={t(m.voiceSectionTitle)}
    >
      <SettingsCard>
        <SkydiveMicrophoneRow tenantId={tenantId} />

        <section
          aria-label={t(m.voiceSttRowLabel)}
          className={cn(
            "overflow-hidden transition-colors duration-150 motion-reduce:transition-none",
            sttExpanded ? "bg-muted/[0.14]" : "hover:bg-muted/30",
          )}
        >
          <div className="relative px-4 py-3">
            <div className="flex min-h-8 items-center justify-between gap-3">
              <button
                aria-controls={sttPanelId}
                aria-expanded={sttExpanded}
                className="flex min-w-0 flex-1 cursor-pointer items-center rounded-md text-left after:absolute after:inset-0 after:z-[1] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                onClick={() => setSttExpanded((prev) => !prev)}
                type="button"
              >
                <span className="text-sm font-medium text-foreground">
                  {t(m.voiceSttRowLabel)}
                </span>
              </button>
              <div className="flex shrink-0 items-center gap-2">
                <SettingsStatusBadge tone="neutral">
                  {sttBadgeLabel}
                </SettingsStatusBadge>
                {!sttConfigured && !sttExpanded ? (
                  <span className="text-xs font-medium text-foreground">
                    {t(m.configureInModels)}
                  </span>
                ) : null}
                <span
                  aria-hidden
                  className="flex size-7 shrink-0 items-center justify-center rounded-md text-muted-foreground/60"
                >
                  <Icon
                    className={cn(
                      "transition-transform duration-150 motion-reduce:transition-none",
                      sttExpanded ? "rotate-0" : "-rotate-90",
                    )}
                    icon={ArrowDown01Icon}
                    size={14}
                  />
                </span>
              </div>
            </div>
          </div>

          {sttExpanded ? (
            <div
              className="border-t border-border/40 bg-muted/20 px-4 py-3.5"
              id={sttPanelId}
            >
              {canInlineConfig ? (
                <InlineDownloadedSttPanel
                  onCloudProviderChange={handleCloudProviderChange}
                  onConfigChanged={onConfigChanged}
                  tenantId={tenantId}
                  voiceHref={voiceHref}
                />
              ) : sttConfigured && sttDetail ? (
                <div className="rounded-xl bg-card px-3.5 py-2.5 text-xs font-medium text-foreground shadow-outline">
                  {sttDetail}
                </div>
              ) : (
                <Link
                  className="flex items-center justify-between gap-2 rounded-xl bg-card px-3.5 py-2.5 text-xs font-medium text-foreground shadow-outline transition-colors hover:bg-muted/30"
                  to={voiceHref}
                >
                  <span>{t(m.openVoiceSettings)}</span>
                  <Icon
                    className="text-muted-foreground/70"
                    icon={ArrowRight01Icon}
                    size={14}
                  />
                </Link>
              )}
            </div>
          ) : null}
        </section>

        <section
          aria-label={t(m.voiceTtsRowLabel)}
          className={cn(
            "overflow-hidden transition-colors duration-150 last:rounded-b-2xl motion-reduce:transition-none",
            ttsExpanded ? "bg-muted/[0.14]" : "hover:bg-muted/30",
          )}
        >
          <div className="relative px-4 py-3">
            <div className="flex min-h-8 items-center justify-between gap-3">
              <button
                aria-controls={ttsPanelId}
                aria-expanded={ttsExpanded}
                className="flex min-w-0 flex-1 cursor-pointer items-center rounded-md text-left after:absolute after:inset-0 after:z-[1] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                onClick={() => setTtsExpanded((prev) => !prev)}
                type="button"
              >
                <span className="text-sm font-medium text-foreground">
                  {t(m.voiceTtsRowLabel)}
                </span>
              </button>
              <div className="flex shrink-0 items-center gap-2">
                <SettingsStatusBadge tone="neutral">
                  {ttsBadgeLabel}
                </SettingsStatusBadge>
                {!ttsConfigured && !ttsExpanded ? (
                  <span className="text-xs font-medium text-foreground">
                    {t(m.configureInModels)}
                  </span>
                ) : null}
                <span
                  aria-hidden
                  className="flex size-7 shrink-0 items-center justify-center rounded-md text-muted-foreground/60"
                >
                  <Icon
                    className={cn(
                      "transition-transform duration-150 motion-reduce:transition-none",
                      ttsExpanded ? "rotate-0" : "-rotate-90",
                    )}
                    icon={ArrowDown01Icon}
                    size={14}
                  />
                </span>
              </div>
            </div>
          </div>

          {ttsExpanded ? (
            <div
              className="border-t border-border/40 bg-muted/20 px-4 py-3.5"
              id={ttsPanelId}
            >
              {canInlineConfig ? (
                <InlineDownloadedTtsPanel
                  busy={busy}
                  fallbackTtsModel={ttsModel}
                  fallbackTtsModels={fallbackTtsModels}
                  onConfigChanged={onConfigChanged}
                  onSetSpokenReplies={onSetSpokenReplies}
                  spokenRepliesEnabled={spokenRepliesEnabled}
                  tenantId={tenantId}
                  voiceHref={voiceHref}
                />
              ) : fallbackTtsModels.length > 0 ? (
                <div
                  aria-label={t(m.voiceTtsRowLabel)}
                  className="divide-inset overflow-hidden rounded-xl bg-card shadow-outline"
                  role="radiogroup"
                >
                  <button
                    aria-checked={!spokenRepliesEnabled}
                    className="flex w-full cursor-pointer items-center justify-between gap-3 px-3.5 py-2.5 text-left transition-colors hover:bg-muted/30"
                    disabled={busy}
                    onClick={() => {
                      if (spokenRepliesEnabled) {
                        void onSetSpokenReplies(false);
                      }
                    }}
                    role="radio"
                    type="button"
                  >
                    <span className="text-sm font-medium text-foreground">
                      {t(m.voiceTtsOffTitle)}
                    </span>
                  </button>
                  {fallbackTtsModels.map((modelId) => {
                    const checked =
                      spokenRepliesEnabled &&
                      (ttsModel === modelId || fallbackTtsModels.length === 1);
                    return (
                      <button
                        aria-checked={checked}
                        className="flex w-full cursor-pointer items-center justify-between gap-3 px-3.5 py-2.5 text-left transition-colors hover:bg-muted/30"
                        disabled={busy}
                        key={modelId}
                        onClick={() => {
                          if (!checked) void onSetSpokenReplies(true);
                        }}
                        role="radio"
                        type="button"
                      >
                        <span className="min-w-0 truncate text-sm font-medium text-foreground">
                          {modelId}
                        </span>
                        {checked ? (
                          <span className="text-xs font-medium text-app-success">
                            {t(m.voiceSttInUse)}
                          </span>
                        ) : null}
                      </button>
                    );
                  })}
                </div>
              ) : (
                <Link
                  className="flex items-center justify-between gap-2 rounded-xl bg-card px-3.5 py-2.5 text-xs font-medium text-foreground shadow-outline transition-colors hover:bg-muted/30"
                  to={voiceHref}
                >
                  <span>{t(m.openVoiceSettings)}</span>
                  <Icon
                    className="text-muted-foreground/70"
                    icon={ArrowRight01Icon}
                    size={14}
                  />
                </Link>
              )}
            </div>
          ) : null}
        </section>
      </SettingsCard>
    </SettingsSection>
  );
}

export function SkydiveSettingsPage() {
  const t = useT();
  const { tenantId = "" } = useParams();
  const teamHubRuntime = useOptionalTeamHubRuntime();
  const queryClient = useContext(QueryClientContext);
  const canInlineConfig = Boolean(teamHubRuntime && tenantId && queryClient);
  const shell = getDesktopShell();
  const bridge = shell?.skydive;
  const permissionsBridge = shell?.permissions;
  const [status, setStatus] = useState<SkydiveStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const refreshBridgeStatus = useCallback(() => {
    if (!bridge) return;
    void bridge
      .getStatus()
      .then((next) => {
        setStatus(next);
      })
      .catch(() => undefined);
  }, [bridge]);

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
      ? (configuredLocalModels.find(
          (item) =>
            isLocalModelRunnable(item) &&
            item.model === status.activeModel!.model &&
            item.baseUrl === status.activeModel!.baseUrl &&
            (!status.selectedLocalModelId ||
              localModelKey(item) === status.selectedLocalModelId),
        ) ??
        configuredLocalModels.find(
          (item) =>
            isLocalModelRunnable(item) &&
            item.model === status.activeModel!.model &&
            item.baseUrl === status.activeModel!.baseUrl,
        ))
      : undefined;
  const firstRunnableLocal = configuredLocalModels.find(isLocalModelRunnable);
  const configuredLocal: SkydiveConfiguredModelSummary | undefined =
    activeRunningLocal ??
    (isLocalModelRunnable(rawConfiguredLocal)
      ? rawConfiguredLocal
      : (firstRunnableLocal ?? rawConfiguredLocal));
  const configuredLocalRunnable = isLocalModelRunnable(configuredLocal);

  const activeSource: "byok" | "local-downloaded" | undefined =
    status?.activeModel?.source ??
    (status?.modelSource === "local-downloaded"
      ? configuredLocalRunnable
        ? "local-downloaded"
        : undefined
      : configuredByok
        ? "byok"
        : undefined);
  const activeLocalKey =
    activeSource === "local-downloaded" &&
    configuredLocalRunnable &&
    configuredLocal
      ? localModelKey(configuredLocal)
      : undefined;

  const pointerSpeedMode: SkydivePointerSpeedMode =
    status?.pointerSpeedMode ?? "balanced";
  const modelNotConfigured = Boolean(
    status?.available && status.modelStatus === "MODEL_NOT_CONFIGURED",
  );
  const localVisionInstalled = Boolean(
    status?.localVisionAvailable || configuredLocalModels.length > 0,
  );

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
            {modelNotConfigured ? (
              <div
                className="flex flex-wrap items-center justify-between gap-3 rounded-2xl bg-app-surface-soft px-4 py-2.5"
                data-skydive-model-callout=""
                role="status"
              >
                <div className="flex min-w-0 flex-1 items-center gap-2.5">
                  <span
                    aria-hidden="true"
                    className="flex size-6 shrink-0 items-center justify-center rounded-full bg-[var(--app-status-warning-surface)] text-app-warning"
                  >
                    <Icon icon={Alert02Icon} size={13} />
                  </span>
                  <p className="min-w-0 text-sm font-medium text-foreground">
                    {t(
                      localVisionInstalled
                        ? m.modelRequiredLocalTitle
                        : m.modelRequiredTitle,
                    )}
                  </p>
                </div>
                <Link
                  className={buttonClassName({
                    className: "shrink-0",
                    size: "compact",
                    tone: "surface",
                  })}
                  to={modelsHref}
                >
                  <span>{t(m.modelRequiredOpenModels)}</span>
                  <Icon icon={ArrowRight01Icon} size={13} />
                </Link>
              </div>
            ) : null}

            <SettingsCard>
              <SkydiveByokRow
                active={activeSource === "byok"}
                busy={busy}
                configuredByok={configuredByok}
                modelsByokConfigured={Boolean(status.modelsByokConfigured)}
                onResetOverride={() =>
                  runAction(() =>
                    bridge.updatePreferences({ byokOverride: null }),
                  )
                }
                onSaveOverride={(patch) =>
                  runAction(() =>
                    bridge.updatePreferences({
                      byokOverride: patch,
                      modelSource: "byok",
                    }),
                  )
                }
                onSelect={() => {
                  void runAction(() =>
                    bridge.updatePreferences({ modelSource: "byok" }),
                  );
                }}
              />

              <SkydiveLocalModelsRow
                activeLocalKey={activeLocalKey}
                activeSource={activeSource}
                busy={busy}
                canInlineConfig={canInlineConfig}
                configuredLocal={configuredLocal}
                configuredLocalModels={configuredLocalModels}
                modelsHref={modelsHref}
                onConfigChanged={refreshBridgeStatus}
                onSelectLocalModel={(localModelId) => {
                  void runAction(() =>
                    bridge.updatePreferences({
                      modelSource: "local-downloaded",
                      localModelId,
                    }),
                  );
                }}
                tenantId={tenantId}
              />
            </SettingsCard>
          </SettingsSection>

          <SkydiveVoiceSection
            busy={busy}
            canInlineConfig={canInlineConfig}
            onConfigChanged={refreshBridgeStatus}
            onSetSpokenReplies={(enabled) =>
              runAction(() =>
                bridge.updatePreferences({ spokenRepliesEnabled: enabled }),
              )
            }
            status={status}
            tenantId={tenantId}
            voiceHref={voiceHref}
          />

          <SettingsSection title={t(m.interactionSectionTitle)}>
            <SettingsCard>
              <ShortcutSelectorRow
                busy={busy}
                capabilities={status.capabilities}
                companionConnected={status.companionConnected}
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
        </>
      ) : null}
    </SettingsPage>
  );
}
