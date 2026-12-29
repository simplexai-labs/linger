import {
  Alert02Icon,
  ArrowDown01Icon,
  ArrowRight01Icon,
  PlusSignIcon,
  Tick02Icon,
} from "@hugeicons/core-free-icons";
import { QueryClientContext, useQuery } from "@tanstack/react-query";
import {
  lazy,
  Suspense,
  type FormEvent,
  useCallback,
  useContext,
  useEffect,
  useId,
  useState,
} from "react";
import { Link, useParams } from "react-router";

import { AutoHeight } from "@/components/ui/auto-height";
import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { Select, SelectItem } from "@/components/ui/select";
import { useDesktopComputer } from "@/features/local-computer/desktop-computer";
import { parseByokFullUrl } from "@/features/local-models/byok-endpoint";
import {
  localModelsQueryKey,
  localModelsQueryOptions,
  type LocalModelsView,
} from "@/features/local-models/local-models-queries";
import { switchModelSource } from "@/features/local-models/model-source-queries";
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
import {
  updateVoiceSettings,
  voiceSettingsQueryKey,
} from "@/features/voice-settings/voice-settings-queries";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { skydiveSettingsMessages as m } from "./skydive-settings.messages";

const AddModelModal = lazy(async () => ({
  default: (await import("@/features/local-models/add-model-modal"))
    .AddModelModal,
}));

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

type AccordionKey = "byok" | "local" | "instructions" | "voice";

function StatusPill({
  dot,
  children,
}: {
  dot?: "success" | "warning";
  children: React.ReactNode;
}) {
  return (
    <span className="inline-flex h-6 items-center gap-1.5 rounded-full bg-muted/80 px-2.5 text-xs font-medium text-muted-foreground">
      {dot ? (
        <span
          aria-hidden
          className={cn(
            "size-1.5 rounded-full",
            dot === "success" ? "bg-app-success" : "bg-app-warning",
          )}
        />
      ) : null}
      <span className="max-w-44 truncate">{children}</span>
    </span>
  );
}

function AccordionRow({
  expanded,
  label,
  onToggle,
  status,
  children,
}: {
  expanded: boolean;
  label: string;
  onToggle: () => void;
  status: React.ReactNode;
  children: React.ReactNode;
}) {
  const panelId = useId();
  return (
    <section
      aria-label={label}
      className={cn(
        "overflow-hidden transition-colors duration-150 first:rounded-t-2xl last:rounded-b-2xl motion-reduce:transition-none",
        expanded ? "bg-muted/[0.14]" : "hover:bg-muted/30",
      )}
    >
      <button
        aria-controls={panelId}
        aria-expanded={expanded}
        className="flex min-h-13 w-full cursor-pointer items-center justify-between gap-3 px-4 py-3 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring"
        onClick={onToggle}
        type="button"
      >
        <span className="min-w-0 flex-1 truncate text-sm font-medium text-foreground">
          {label}
        </span>
        <span className="flex shrink-0 items-center gap-2">
          {status}
          <Icon
            className={cn(
              "text-muted-foreground/70 transition-transform duration-150 motion-reduce:transition-none",
              expanded && "rotate-180",
            )}
            icon={ArrowDown01Icon}
            size={15}
          />
        </span>
      </button>
      <AutoHeight open={expanded}>
        <div
          className="border-t border-border/40 bg-muted/20 px-4 py-3.5"
          id={panelId}
        >
          {children}
        </div>
      </AutoHeight>
    </section>
  );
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
  computerId,
  configuredByok,
  expanded,
  onSaved,
  onSelect,
  onToggle,
  tenantId,
}: {
  active: boolean;
  busy: boolean;
  computerId?: string;
  configuredByok?: SkydiveConfiguredModelSummary;
  expanded: boolean;
  onSaved: () => void;
  onSelect: () => void;
  onToggle: () => void;
  tenantId: string;
}) {
  const t = useT();
  const runtime = useOptionalTeamHubRuntime();
  const [editing, setEditing] = useState(false);
  const [apiUrl, setApiUrl] = useState(configuredByok?.baseUrl ?? "");
  const [apiKey, setApiKey] = useState("");
  const [modelName, setModelName] = useState(configuredByok?.model ?? "");
  const [saving, setSaving] = useState(false);
  const [formError, setFormError] = useState<string | null>(null);

  useEffect(() => {
    if (configuredByok && !editing) {
      setApiUrl(configuredByok.baseUrl ?? "");
      setModelName(configuredByok.model ?? "");
    }
  }, [configuredByok, editing]);

  const showForm = !configuredByok || editing;

  async function handleSave(event: FormEvent) {
    event.preventDefault();
    setFormError(null);
    const trimmedUrl = apiUrl.trim();
    const trimmedKey = apiKey.trim();
    const trimmedModel = modelName.trim();
    if (!trimmedUrl || !trimmedModel || (!trimmedKey && !configuredByok)) {
      setFormError(t(m.byokRequiredFields));
      return;
    }
    const parsed = parseByokFullUrl(trimmedUrl);
    if (!parsed) {
      setFormError(t(m.byokInvalidUrl));
      return;
    }
    if (!runtime || !tenantId || !computerId) {
      setFormError(t(m.byokComputerRequired));
      return;
    }
    setSaving(true);
    try {
      await switchModelSource(runtime.client, tenantId, computerId, {
        byok: {
          ...(trimmedKey ? { api_key: trimmedKey } : { reuse_saved_key: true }),
          base_url: parsed.baseUrl,
          endpoint: parsed.endpoint,
          model_id: trimmedModel,
          path: parsed.path,
          protocol: parsed.protocol,
        },
        mode: "byok",
        runtime: parsed.runtime,
      });
      setApiKey("");
      setEditing(false);
      onSaved();
    } catch (err) {
      setFormError(err instanceof Error ? err.message : String(err));
    } finally {
      setSaving(false);
    }
  }

  return (
    <AccordionRow
      expanded={expanded}
      label={t(m.sourceByok)}
      onToggle={onToggle}
      status={
        configuredByok ? (
          <StatusPill dot={active ? "success" : undefined}>
            {active ? t(m.byokReady) : configuredByok.model}
          </StatusPill>
        ) : (
          <StatusPill>{t(m.modelNotConfigured)}</StatusPill>
        )
      }
    >
      {showForm ? (
        <form
          className="space-y-3"
          onSubmit={(event) => void handleSave(event)}
        >
          <label className="grid gap-1.5">
            <span className="text-xs font-medium text-foreground">
              {t(m.byokBaseUrlLabel)}
            </span>
            <input
              className="h-9 w-full rounded-lg border border-[var(--app-field-border)] bg-[var(--app-field-surface)] px-3 text-xs text-foreground placeholder:text-muted-foreground/70 focus:border-[var(--app-field-focus)] focus:outline-none"
              disabled={saving}
              onChange={(event) => setApiUrl(event.target.value)}
              placeholder={t(m.byokUrlPlaceholder)}
              type="url"
              value={apiUrl}
            />
          </label>
          <label className="grid gap-1.5">
            <span className="text-xs font-medium text-foreground">
              {t(m.byokApiKeyLabel)}
            </span>
            <input
              autoComplete="off"
              className="h-9 w-full rounded-lg border border-[var(--app-field-border)] bg-[var(--app-field-surface)] px-3 text-xs text-foreground placeholder:text-muted-foreground/70 focus:border-[var(--app-field-focus)] focus:outline-none"
              disabled={saving}
              onChange={(event) => setApiKey(event.target.value)}
              placeholder={t(m.byokApiKeyPlaceholder)}
              type="password"
              value={apiKey}
            />
          </label>
          <label className="grid gap-1.5">
            <span className="text-xs font-medium text-foreground">
              {t(m.byokModelLabel)}
            </span>
            <input
              className="h-9 w-full rounded-lg border border-[var(--app-field-border)] bg-[var(--app-field-surface)] px-3 text-xs text-foreground placeholder:text-muted-foreground/70 focus:border-[var(--app-field-focus)] focus:outline-none"
              disabled={saving}
              onChange={(event) => setModelName(event.target.value)}
              placeholder={t(m.byokModelPlaceholder)}
              type="text"
              value={modelName}
            />
          </label>
          {formError ? (
            <FormFeedback tone="danger">{formError}</FormFeedback>
          ) : null}
          <div className="flex items-center justify-end gap-2">
            {configuredByok ? (
              <Button
                disabled={saving}
                onClick={() => {
                  setEditing(false);
                  setFormError(null);
                }}
                size="compact"
                tone="secondary"
              >
                {t(commonMessages.cancel)}
              </Button>
            ) : null}
            <Button
              disabled={saving}
              loading={saving}
              size="compact"
              tone="primary"
              type="submit"
            >
              {saving ? t(m.byokSaving) : t(m.byokSave)}
            </Button>
          </div>
        </form>
      ) : (
        <div className="space-y-3">
          <dl className="grid grid-cols-[auto_minmax(0,1fr)] items-baseline gap-x-4 gap-y-2 text-xs">
            {configuredByok.baseUrl ? (
              <>
                <dt className="font-medium text-muted-foreground">
                  {t(m.byokBaseUrlLabel)}
                </dt>
                <dd className="min-w-0 break-all font-mono text-foreground">
                  {configuredByok.baseUrl}
                </dd>
              </>
            ) : null}
            <dt className="font-medium text-muted-foreground">
              {t(m.byokModelLabel)}
            </dt>
            <dd className="min-w-0 break-all font-mono text-foreground">
              {configuredByok.model}
            </dd>
          </dl>
          <div className="flex items-center justify-end gap-2 border-t border-border/40 pt-2.5">
            <Button
              disabled={busy}
              onClick={() => setEditing(true)}
              size="compact"
              tone="subtle"
            >
              {t(m.byokEdit)}
            </Button>
            {active ? (
              <span className="inline-flex h-7 items-center gap-1 rounded-full bg-muted px-2.5 text-xs font-medium text-foreground">
                <Icon icon={Tick02Icon} size={13} />
                {t(m.inUse)}
              </span>
            ) : (
              <Button
                disabled={busy}
                onClick={onSelect}
                size="compact"
                tone="primary"
              >
                {t(m.modelUse)}
              </Button>
            )}
          </div>
        </div>
      )}
    </AccordionRow>
  );
}

function SkydiveLocalModelsRow({
  activeLocalKey,
  activeSource,
  busy,
  canAddModel,
  configuredLocal,
  configuredLocalModels,
  expanded,
  onAddModel,
  onSelectLocalModel,
  onToggle,
}: {
  activeLocalKey?: string;
  activeSource?: "byok" | "local-downloaded";
  busy: boolean;
  canAddModel: boolean;
  configuredLocal?: SkydiveConfiguredModelSummary;
  configuredLocalModels: readonly SkydiveConfiguredModelSummary[];
  expanded: boolean;
  onAddModel?: () => void;
  onSelectLocalModel: (localModelId: string) => void;
  onToggle: () => void;
}) {
  const t = useT();
  const configuredLocalRunnable = isLocalModelRunnable(configuredLocal);
  const isLocalActive =
    activeSource === "local-downloaded" && configuredLocalRunnable;
  const primaryTitle = configuredLocal?.displayName ?? configuredLocal?.model;

  return (
    <AccordionRow
      expanded={expanded}
      label={t(m.sourceLocal)}
      onToggle={onToggle}
      status={
        isLocalActive && primaryTitle ? (
          <StatusPill dot="success">{primaryTitle}</StatusPill>
        ) : primaryTitle ? (
          <StatusPill>{primaryTitle}</StatusPill>
        ) : (
          <StatusPill>{t(m.modelNotConfigured)}</StatusPill>
        )
      }
    >
      {configuredLocalModels.length > 0 ? (
        <div className="space-y-3">
          <ul className="divide-y divide-border/50 rounded-xl border border-border/60 bg-card">
            {configuredLocalModels.map((item) => {
              const itemKey = localModelKey(item);
              const itemRunnable = isLocalModelRunnable(item);
              const itemActive =
                activeSource === "local-downloaded" &&
                itemRunnable &&
                itemKey === activeLocalKey;
              const itemTitle = item.displayName ?? item.model;
              return (
                <li
                  className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5"
                  key={itemKey}
                >
                  <div className="min-w-0 flex-1">
                    <span className="block truncate text-sm font-medium text-foreground">
                      {itemTitle}
                    </span>
                    {!itemRunnable ? (
                      <span className="text-xs text-muted-foreground">
                        {t(m.modelNotLoaded)}
                      </span>
                    ) : null}
                  </div>
                  <div className="flex shrink-0 items-center gap-2">
                    {itemActive ? (
                      <span className="inline-flex h-7 items-center gap-1 rounded-full bg-muted px-2.5 text-xs font-medium text-foreground">
                        <Icon icon={Tick02Icon} size={13} />
                        {t(m.inUse)}
                      </span>
                    ) : itemRunnable ? (
                      <Button
                        aria-label={t(m.modelUseNamed, { name: itemTitle })}
                        disabled={busy}
                        onClick={() => onSelectLocalModel(itemKey)}
                        size="compact"
                        tone="secondary"
                      >
                        {t(m.modelUse)}
                      </Button>
                    ) : (
                      <SettingsStatusBadge tone="neutral">
                        {t(m.modelNotLoaded)}
                      </SettingsStatusBadge>
                    )}
                  </div>
                </li>
              );
            })}
          </ul>
          {canAddModel && onAddModel ? (
            <div>
              <Button
                data-skydive-add-model=""
                onClick={onAddModel}
                size="compact"
                tone="subtle"
              >
                <Icon icon={PlusSignIcon} size={13} />
                {t(m.addModel)}
              </Button>
            </div>
          ) : null}
        </div>
      ) : (
        <div className="flex flex-wrap items-center justify-between gap-3">
          <span className="text-xs text-muted-foreground">
            {t(m.noLocalModelsYet)}
          </span>
          {canAddModel && onAddModel ? (
            <Button
              data-skydive-add-model=""
              onClick={onAddModel}
              size="compact"
              tone="primary"
            >
              {t(m.addModel)}
            </Button>
          ) : null}
        </div>
      )}
    </AccordionRow>
  );
}

function SkydiveCustomInstructionsRow({
  busy,
  expanded,
  instructions,
  onSave,
  onToggle,
}: {
  busy: boolean;
  expanded: boolean;
  instructions: string;
  onSave: (value: string) => Promise<void>;
  onToggle: () => void;
}) {
  const t = useT();
  const [draft, setDraft] = useState(instructions);

  useEffect(() => {
    setDraft(instructions);
  }, [instructions]);

  const hasInstructions = instructions.trim().length > 0;

  return (
    <AccordionRow
      expanded={expanded}
      label={t(m.customInstructionsLabel)}
      onToggle={onToggle}
      status={
        <StatusPill>
          {hasInstructions
            ? t(m.customInstructionsSet)
            : t(m.customInstructionsNotSet)}
        </StatusPill>
      }
    >
      <div className="space-y-3">
        <textarea
          aria-label={t(m.customInstructionsLabel)}
          className="w-full resize-y rounded-lg border border-[var(--app-field-border)] bg-[var(--app-field-surface)] p-3 text-sm text-foreground placeholder:text-muted-foreground/70 focus:border-[var(--app-field-focus)] focus:outline-none"
          disabled={busy}
          onChange={(event) => setDraft(event.target.value)}
          placeholder={t(m.customInstructionsPlaceholder)}
          rows={4}
          value={draft}
        />
        <div className="flex justify-end">
          <Button
            disabled={busy}
            loading={busy}
            onClick={() => void onSave(draft.trim())}
            size="compact"
            tone="primary"
          >
            {t(m.customInstructionsSave)}
          </Button>
        </div>
      </div>
    </AccordionRow>
  );
}

function SkydiveVoiceRow({
  expanded,
  onToggle,
  status,
  tenantId,
  voiceHref,
}: {
  expanded: boolean;
  onToggle: () => void;
  status: SkydiveStatus;
  tenantId: string;
  voiceHref: string;
}) {
  const t = useT();
  const runtime = useOptionalTeamHubRuntime();
  const queryClient = useContext(QueryClientContext);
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
  const [savingVoice, setSavingVoice] = useState(false);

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
      if (changedTenant === tenantId) load(true);
    });
    const offPolicy = subscribeVoiceMediaPolicy((changedTenant) => {
      if (changedTenant === tenantId && !ignoringOwnPolicyPublish) {
        load(false);
      }
    });
    const offSignals = runtime.events.subscribeSignals((signal) => {
      if (changesVoicePolicy(signal, tenantId)) load(false);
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
  const ttsModel = localTtsAllowed
    ? ((diskVoice?.ttsRunning ? diskVoice.ttsModel : undefined) ??
      voiceSettings?.tts_model_id ??
      diskVoice?.ttsModel)
    : undefined;
  const hasLocalVoice =
    !cloudModeForced &&
    Boolean(sttModel || ttsModel || sttRunning || sttInstalled);

  const badge =
    teamHubVoiceSource === "cloud" && cloudProviderLabel ? (
      <StatusPill dot="success">{t(m.voiceCloudBadge)}</StatusPill>
    ) : hasLocalVoice ? (
      <StatusPill dot={sttRunning ? "success" : undefined}>
        {sttRunning ? t(m.voiceReady) : t(m.voiceStandby)}
      </StatusPill>
    ) : teamHubVoiceSource !== "local" && cloudProviderLabel ? (
      <StatusPill dot="success">{t(m.voiceCloudBadge)}</StatusPill>
    ) : (
      <StatusPill>{t(m.modelNotConfigured)}</StatusPill>
    );

  async function patchVoice(patch: {
    speech_provider?: "auto" | "cloud" | "local";
    tts_engine?: "local" | "system";
  }) {
    if (!runtime || !tenantId) return;
    setSavingVoice(true);
    try {
      const updated = await updateVoiceSettings(
        runtime.client,
        tenantId,
        patch,
      );
      setVoiceSettingsState({ tenantId, settings: updated });
      queryClient?.setQueryData(voiceSettingsQueryKey(tenantId), updated);
    } finally {
      setSavingVoice(false);
    }
  }

  const speechProviderValue = voiceSettings?.speech_provider ?? "auto";
  const ttsEngineValue = voiceSettings?.tts_engine ?? "local";

  return (
    <AccordionRow
      expanded={expanded}
      label={t(m.voiceRowLabel)}
      onToggle={onToggle}
      status={badge}
    >
      <div className="space-y-3">
        <div className="divide-y divide-border/50 rounded-xl border border-border/60 bg-card">
          <SettingRow label={t(m.voiceSttLabel)}>
            {runtime && tenantId ? (
              <Select
                align="right"
                aria-label={t(m.voiceSttLabel)}
                disabled={savingVoice}
                onValueChange={(value) => {
                  if (
                    value === "auto" ||
                    value === "local" ||
                    value === "cloud"
                  ) {
                    void patchVoice({ speech_provider: value });
                  }
                }}
                value={speechProviderValue}
                variant="pill"
              >
                <SelectItem value="auto">{t(m.voiceProviderAuto)}</SelectItem>
                <SelectItem value="local">{t(m.voiceProviderLocal)}</SelectItem>
                <SelectItem value="cloud">{t(m.voiceProviderCloud)}</SelectItem>
              </Select>
            ) : (
              <span className="text-xs text-muted-foreground">
                {cloudProviderLabel ??
                  (hasLocalVoice
                    ? t(m.voiceProviderLocal)
                    : t(m.modelNotConfigured))}
              </span>
            )}
          </SettingRow>

          <SettingRow label={t(m.voiceTtsLabel)}>
            {runtime && tenantId ? (
              <Select
                align="right"
                aria-label={t(m.voiceTtsLabel)}
                disabled={savingVoice}
                onValueChange={(value) => {
                  if (value === "local" || value === "system") {
                    void patchVoice({ tts_engine: value });
                  }
                }}
                value={ttsEngineValue}
                variant="pill"
              >
                <SelectItem value="local">{t(m.voiceTtsLocal)}</SelectItem>
                <SelectItem value="system">{t(m.voiceTtsSystem)}</SelectItem>
              </Select>
            ) : (
              <span className="text-xs text-muted-foreground">
                {ttsModel ? t(m.voiceTtsLocal) : t(m.voiceTtsSystem)}
              </span>
            )}
          </SettingRow>
        </div>

        <div className="flex justify-end">
          <Link
            className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground"
            to={voiceHref}
          >
            <span>{t(m.openVoiceSettings)}</span>
            <Icon icon={ArrowRight01Icon} size={13} />
          </Link>
        </div>
      </div>
    </AccordionRow>
  );
}

function SkydiveLocalModelsQueryBridge({
  computerId,
  onData,
  tenantId,
}: {
  computerId: string;
  onData: (view: LocalModelsView | undefined) => void;
  tenantId: string;
}) {
  const runtime = useOptionalTeamHubRuntime();
  const queryClient = useContext(QueryClientContext);
  const query = useQuery<LocalModelsView>({
    enabled: Boolean(runtime && tenantId && computerId && queryClient),
    queryKey: localModelsQueryKey(tenantId, computerId),
    queryFn: async ({ signal }) => {
      const opts = localModelsQueryOptions(
        runtime!.client,
        tenantId,
        computerId,
      );
      return opts.queryFn!({
        client: queryClient!,
        meta: undefined,
        queryKey: opts.queryKey,
        signal,
      });
    },
    retry: false,
  });
  useEffect(() => {
    onData(query.data);
  }, [onData, query.data]);
  return null;
}

export function SkydiveSettingsPage() {
  const t = useT();
  const { tenantId = "" } = useParams();
  const runtime = useOptionalTeamHubRuntime();
  const queryClient = useContext(QueryClientContext);
  const desktopComputer = useDesktopComputer();
  const thisComputerId = desktopComputer?.status?.computerId;
  const shell = getDesktopShell();
  const bridge = shell?.skydive;
  const permissionsBridge = shell?.permissions;

  const [status, setStatus] = useState<SkydiveStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [openRow, setOpenRow] = useState<AccordionKey | null>(null);
  const [addModelOpen, setAddModelOpen] = useState(false);
  const [clearMemoryConfirm, setClearMemoryConfirm] = useState(false);
  const [localModelsView, setLocalModelsView] = useState<
    LocalModelsView | undefined
  >(undefined);

  const fetchStatus = useCallback(() => {
    if (!bridge) return;
    void bridge
      .getStatus()
      .then((next) => setStatus(next))
      .catch((err: unknown) =>
        setError(err instanceof Error ? err.message : String(err)),
      );
  }, [bridge]);

  useEffect(() => {
    if (!bridge) return;
    let active = true;
    void bridge
      .getStatus()
      .then((next) => {
        if (active) setStatus(next);
      })
      .catch((err: unknown) => {
        if (active) setError(err instanceof Error ? err.message : String(err));
      });
    const off = bridge.onStatus((next) => {
      if (active) setStatus(next);
    });
    const onFocus = () => fetchStatus();
    window.addEventListener("focus", onFocus);
    return () => {
      active = false;
      off();
      window.removeEventListener("focus", onFocus);
    };
  }, [bridge, fetchStatus]);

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

  const toggleRow = (key: AccordionKey) =>
    setOpenRow((prev) => (prev === key ? null : key));

  return (
    <SettingsPage title={t(m.title)}>
      {queryClient && runtime && tenantId && thisComputerId ? (
        <SkydiveLocalModelsQueryBridge
          computerId={thisComputerId}
          onData={setLocalModelsView}
          tenantId={tenantId}
        />
      ) : null}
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
                className="flex flex-wrap items-start justify-between gap-3 rounded-xl border border-[var(--app-status-warning-border)] bg-[var(--app-status-warning-surface)] px-4 py-3"
                data-skydive-model-callout=""
                role="status"
              >
                <div className="flex min-w-0 flex-1 items-start gap-2.5">
                  <Icon
                    className="mt-0.5 shrink-0 text-app-warning"
                    icon={Alert02Icon}
                    size={16}
                  />
                  <div className="min-w-0">
                    <p className="text-sm font-medium text-foreground">
                      {t(
                        localVisionInstalled
                          ? m.modelRequiredLocalTitle
                          : m.modelRequiredTitle,
                      )}
                    </p>
                    <p className="mt-0.5 text-xs leading-5 text-muted-foreground">
                      {t(
                        localVisionInstalled
                          ? m.modelRequiredLocalDescription
                          : m.modelRequiredDescription,
                      )}
                    </p>
                  </div>
                </div>
              </div>
            ) : null}

            <SettingsCard>
              <SkydiveByokRow
                active={activeSource === "byok"}
                busy={busy}
                computerId={thisComputerId}
                configuredByok={configuredByok}
                expanded={openRow === "byok"}
                onSaved={() => {
                  void runAction(() =>
                    bridge.updatePreferences({ modelSource: "byok" }),
                  ).then((ok) => {
                    if (ok) setOpenRow(null);
                    fetchStatus();
                  });
                }}
                onSelect={() => {
                  void runAction(() =>
                    bridge.updatePreferences({ modelSource: "byok" }),
                  );
                }}
                onToggle={() => toggleRow("byok")}
                tenantId={tenantId}
              />

              <SkydiveLocalModelsRow
                activeLocalKey={activeLocalKey}
                activeSource={activeSource}
                busy={busy}
                canAddModel={Boolean(localModelsView?.available)}
                configuredLocal={configuredLocal}
                configuredLocalModels={configuredLocalModels}
                expanded={openRow === "local"}
                onAddModel={() => setAddModelOpen(true)}
                onSelectLocalModel={(localModelId) => {
                  void runAction(() =>
                    bridge.updatePreferences({
                      modelSource: "local-downloaded",
                      localModelId,
                    }),
                  );
                }}
                onToggle={() => toggleRow("local")}
              />
            </SettingsCard>
          </SettingsSection>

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

              <SkydiveCustomInstructionsRow
                busy={busy}
                expanded={openRow === "instructions"}
                instructions={status.customInstructions ?? ""}
                onSave={async (nextInstructions) => {
                  const ok = await runAction(() =>
                    bridge.updatePreferences({
                      customInstructions: nextInstructions,
                    }),
                  );
                  if (ok) setOpenRow(null);
                }}
                onToggle={() => toggleRow("instructions")}
              />

              <SkydiveMicrophoneRow tenantId={tenantId} />

              <SkydiveVoiceRow
                expanded={openRow === "voice"}
                onToggle={() => toggleRow("voice")}
                status={status}
                tenantId={tenantId}
                voiceHref={voiceHref}
              />

              {bridge.clearMemory ? (
                <SettingRow label={t(m.clearTaskMemoryLabel)}>
                  <Button
                    disabled={busy}
                    onClick={() => setClearMemoryConfirm(true)}
                    size="compact"
                    tone="subtle"
                  >
                    {t(m.clearAction)}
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
        </>
      ) : null}

      {addModelOpen && localModelsView && tenantId ? (
        <Suspense fallback={null}>
          <AddModelModal
            canImportLocal={localModelsView.local_import_supported !== false}
            isLocalDesktop
            offline={localModelsView.computer.status !== "online"}
            onClose={() => {
              setAddModelOpen(false);
              fetchStatus();
            }}
            tenantId={tenantId}
            view={localModelsView}
          />
        </Suspense>
      ) : null}

      {clearMemoryConfirm && bridge.clearMemory ? (
        <ModalDialog
          closeOnBackdrop
          footer={
            <>
              <Button
                onClick={() => setClearMemoryConfirm(false)}
                size="compact"
                tone="secondary"
              >
                {t(commonMessages.cancel)}
              </Button>
              <Button
                disabled={busy}
                onClick={() => {
                  setClearMemoryConfirm(false);
                  void runAction(() => bridge.clearMemory!());
                }}
                size="compact"
                tone="danger"
              >
                {t(m.clearAction)}
              </Button>
            </>
          }
          onClose={() => setClearMemoryConfirm(false)}
          size="sm"
          title={t(m.clearTaskMemoryTitle)}
        >
          <p className="px-5 py-3 text-sm text-muted-foreground">
            {t(m.clearTaskMemoryBody)}
          </p>
        </ModalDialog>
      ) : null}
    </SettingsPage>
  );
}
