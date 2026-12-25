import { useCallback, useEffect, useState } from "react";
import { Link } from "react-router";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import {
  SettingRow,
  SettingsCard,
  SettingsPage,
  SettingsSection,
  SettingsStatusBadge,
} from "@/features/settings/settings-ui";
import { useT } from "@/i18n/use-translation";

import { skydiveSettingsMessages as m } from "./skydive-settings.messages";

export type SkydiveMode = "drive" | "guide";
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
  readonly launcherShortcut: string;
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
    speechEnabled?: boolean;
    launcherShortcut?: string;
  }): Promise<SkydiveStatus>;
  requestPermission(
    permission: SkydivePermissionName,
    action?: SkydivePermissionAction,
  ): Promise<SkydiveStatus["permissions"]>;
  openTrigger(): Promise<SkydiveStatus>;
  hide?(): Promise<SkydiveStatus>;
  stop(): Promise<SkydiveStatus>;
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

  const showWinHotkeyConflict =
    platform === "win32" &&
    running &&
    companionConnected &&
    Array.isArray(capabilities) &&
    !capabilities.includes("hotkey");

  const isCustomShortcut = shortcut !== defaultShortcut;

  return (
    <SettingRow
      description={t(m.launcherShortcutDescription)}
      footer={
        validationHint || showWinHotkeyConflict ? (
          <div className="mt-2 flex flex-wrap items-center gap-2 text-xs">
            {showWinHotkeyConflict ? (
              <>
                <SettingsStatusBadge tone="warning">
                  {t(m.shortcutConflictBadge)}
                </SettingsStatusBadge>
                <span className="text-muted-foreground">
                  {t(m.shortcutConflictHint)}
                </span>
              </>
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
      <kbd className="inline-flex h-7 items-center rounded-md border border-border bg-muted/60 px-2.5 font-mono text-xs text-foreground">
        {formatShortcutForDisplay(shortcut, platform)}
      </kbd>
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
      {isCustomShortcut ? (
        <Button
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

export function SkydiveSettingsPage() {
  const t = useT();
  const shell = getDesktopShell();
  const bridge = shell?.skydive;
  const permissionsBridge = shell?.permissions;
  const [status, setStatus] = useState<SkydiveStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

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
    return () => {
      active = false;
      off();
    };
  }, [bridge]);

  const runAction = useCallback(async (fn: () => Promise<SkydiveStatus>) => {
    setBusy(true);
    setError(null);
    try {
      const next = await fn();
      setStatus(next);
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }, []);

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

  const headerActions = status ? (
    <>
      {status.bundleVersion ? (
        <SettingsStatusBadge className="font-mono">
          {t(
            status.bundleSource === "store"
              ? m.versionBadgeHotUpdated
              : m.versionBadge,
            { version: status.bundleVersion },
          )}
        </SettingsStatusBadge>
      ) : null}
      <Button
        disabled={busy || !status.available}
        onClick={() => {
          void runAction(() => bridge.setEnabled(!status.enabled));
        }}
        size="compact"
        tone={status.enabled ? "secondary" : "primary"}
      >
        {status.enabled ? t(m.disable) : t(m.enable)}
      </Button>
      {status.enabled && status.available ? (
        <Button
          disabled={busy}
          onClick={() => {
            void runAction(() =>
              status.state === "working" ? bridge.stop() : bridge.openTrigger(),
            );
          }}
          size="compact"
          tone="primary"
        >
          {status.state === "working" ? t(m.stop) : t(m.launch)}
        </Button>
      ) : null}
    </>
  ) : undefined;

  const autoLabel =
    status?.activeModelSourceMode === "local"
      ? t(m.sourceAutoLocalFirst)
      : t(m.sourceAutoByokFirst);

  const sttStatusText = status?.speechReady
    ? t(m.sttRunning)
    : status?.speechInstalled
      ? t(m.sttInstalledStopped)
      : t(m.sttNotInstalled);
  const vadStatusText = status?.sileroVadReady
    ? t(m.vadReady)
    : t(m.vadEnergyFallback);
  const hasAec3 = Boolean(
    status?.capabilities?.includes("audio.aec3_verified_v1"),
  );

  return (
    <SettingsPage actions={headerActions} title={t(m.title)}>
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
            description={t(m.visionSectionDescription)}
            meta={
              status.modelStatus === "ready" ? (
                <SettingsStatusBadge>{t(m.modelConnected)}</SettingsStatusBadge>
              ) : (
                <SettingsStatusBadge tone="warning">
                  {t(m.modelNotConfigured)}
                </SettingsStatusBadge>
              )
            }
            title={t(m.visionSectionTitle)}
          >
            <SettingsCard>
              <SettingRow
                description={t(m.modelSourceRowDescription)}
                label={t(m.modelSourceRowLabel)}
              >
                {(
                  [
                    { id: "auto", label: autoLabel },
                    { id: "byok", label: t(m.sourceByok) },
                    {
                      id: "local-downloaded",
                      label: t(m.sourceLocalDownloaded),
                    },
                  ] as const
                ).map((option) => (
                  <Button
                    disabled={busy}
                    key={option.id}
                    onClick={() => {
                      void runAction(() =>
                        bridge.updatePreferences({ modelSource: option.id }),
                      );
                    }}
                    size="compact"
                    tone={
                      status.modelSource === option.id ? "primary" : "secondary"
                    }
                  >
                    {option.label}
                  </Button>
                ))}
              </SettingRow>

              {status.activeModel ? (
                <SettingRow
                  description={
                    <span className="font-mono break-all">
                      {status.activeModel.source === "byok"
                        ? t(m.activeModelSourceByok)
                        : t(m.activeModelSourceLocal)}
                      {status.activeModel.protocol
                        ? ` · ${status.activeModel.protocol}`
                        : ""}
                      {` · ${status.activeModel.baseUrl}`}
                    </span>
                  }
                  label={t(m.activeModelLabel)}
                >
                  <span className="font-mono text-xs text-foreground">
                    {status.activeModel.model}
                  </span>
                </SettingRow>
              ) : (
                <SettingRow
                  description={t(m.noVisionModelConfigured)}
                  label={t(m.activeModelLabel)}
                >
                  <Link
                    className="text-xs font-medium text-foreground underline underline-offset-2"
                    to="/settings/models"
                  >
                    {t(m.configureModels)}
                  </Link>
                </SettingRow>
              )}
            </SettingsCard>
          </SettingsSection>

          <SettingsSection
            description={t(m.speechSectionDescription)}
            meta={
              hasAec3 ? (
                <SettingsStatusBadge>{t(m.aec3Badge)}</SettingsStatusBadge>
              ) : undefined
            }
            title={t(m.speechSectionTitle)}
          >
            <SettingsCard>
              <SettingRow
                description={
                  <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
                    <span>
                      {t(m.sttStatusLabel, { status: sttStatusText })}
                    </span>
                    <span aria-hidden="true">·</span>
                    <span>
                      {t(m.vadStatusLabel, { status: vadStatusText })}
                    </span>
                    {hasAec3 ? (
                      <>
                        <span aria-hidden="true">·</span>
                        <span>{t(m.aec3Badge)}</span>
                      </>
                    ) : null}
                  </span>
                }
                footer={
                  status.speechEnabled && !status.speechReady ? (
                    <div className="mt-2 flex flex-wrap items-center justify-between gap-3 rounded-lg bg-muted/50 px-3 py-2 text-xs text-muted-foreground">
                      <span>{t(m.speechStartHint)}</span>
                      <Link
                        className="font-medium text-foreground underline underline-offset-2"
                        to="/settings/models"
                      >
                        {t(m.openModels)}
                      </Link>
                    </div>
                  ) : undefined
                }
                label={t(m.voiceInputLabel)}
              >
                <Button
                  disabled={busy}
                  onClick={() => {
                    void runAction(() =>
                      bridge.updatePreferences({
                        speechEnabled: !status.speechEnabled,
                      }),
                    );
                  }}
                  size="compact"
                  tone={status.speechEnabled ? "primary" : "secondary"}
                >
                  {status.speechEnabled ? t(m.voiceOn) : t(m.voiceOff)}
                </Button>
              </SettingRow>
            </SettingsCard>
          </SettingsSection>

          <SettingsSection
            description={t(m.controlSectionDescription)}
            title={t(m.controlSectionTitle)}
          >
            <SettingsCard>
              <SettingRow
                description={t(m.controlModeDescription)}
                label={t(m.controlModeLabel)}
              >
                {(
                  [
                    { id: "drive", label: t(m.modeDrive) },
                    { id: "guide", label: t(m.modeGuide) },
                  ] as const
                ).map((modeOption) => (
                  <Button
                    disabled={busy}
                    key={modeOption.id}
                    onClick={() => {
                      void runAction(() =>
                        bridge.updatePreferences({ mode: modeOption.id }),
                      );
                    }}
                    size="compact"
                    tone={
                      status.mode === modeOption.id ? "primary" : "secondary"
                    }
                  >
                    {modeOption.label}
                  </Button>
                ))}
              </SettingRow>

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
            </SettingsCard>
          </SettingsSection>

          {platform === "win32" ? (
            <SettingsSection
              actions={
                <Button
                  disabled={busy}
                  onClick={() => {
                    void runAction(() => bridge.getStatus());
                  }}
                  size="compact"
                  tone="ghost"
                >
                  {t(m.refresh)}
                </Button>
              }
              description={t(m.winRuntimeDescription)}
              title={t(m.winRuntimeTitle)}
            >
              <SettingsCard>
                <SettingRow
                  description={t(m.winScreenCaptureDescription)}
                  label={t(m.winScreenCaptureLabel)}
                >
                  <SettingsStatusBadge>{t(m.statusReady)}</SettingsStatusBadge>
                </SettingRow>

                <SettingRow
                  description={t(m.winDesktopInputDescription)}
                  label={t(m.winDesktopInputLabel)}
                >
                  <SettingsStatusBadge>{t(m.statusReady)}</SettingsStatusBadge>
                </SettingRow>

                <SettingRow
                  description={t(m.winMicrophoneDescription)}
                  label={t(m.winMicrophoneLabel)}
                >
                  {status.permissions.microphone === "granted" ? (
                    <SettingsStatusBadge>
                      {t(m.statusReady)}
                    </SettingsStatusBadge>
                  ) : status.speechEnabled ? (
                    <SettingsStatusBadge tone="warning">
                      {t(m.winMicCheckPrivacy)}
                    </SettingsStatusBadge>
                  ) : (
                    <SettingsStatusBadge>{t(m.voiceOff)}</SettingsStatusBadge>
                  )}
                  <Button
                    disabled={busy}
                    onClick={() => {
                      void runPermissionRequest("microphone", "open_settings");
                    }}
                    size="compact"
                    tone="secondary"
                  >
                    {t(m.winMicrophonePrivacy)}
                  </Button>
                  <Button
                    disabled={busy}
                    onClick={() => {
                      void runPermissionRequest(
                        "microphone",
                        "open_sound_settings",
                      );
                    }}
                    size="compact"
                    tone="ghost"
                  >
                    {t(m.winSoundSettings)}
                  </Button>
                </SettingRow>
              </SettingsCard>
            </SettingsSection>
          ) : (
            <SettingsSection
              actions={
                <>
                  <Button
                    disabled={busy}
                    onClick={() => {
                      void runAction(() => bridge.getStatus());
                    }}
                    size="compact"
                    tone="ghost"
                  >
                    {t(m.refresh)}
                  </Button>
                  {(status.permissions.relaunch_required ||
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
                  ) : null}
                </>
              }
              description={t(m.macPermissionsDescription)}
              title={t(m.macPermissionsTitle)}
            >
              <SettingsCard>
                {(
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
                ).map((perm) => (
                  <SettingRow key={perm.id} label={perm.label}>
                    <SettingsStatusBadge
                      tone={perm.value === "denied" ? "warning" : "neutral"}
                    >
                      {perm.value === "granted"
                        ? t(m.permGranted)
                        : perm.value === "denied"
                          ? t(m.permRequired)
                          : t(m.permNotDetermined)}
                    </SettingsStatusBadge>
                    {perm.value !== "granted" ? (
                      <>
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
                      </>
                    ) : null}
                  </SettingRow>
                ))}
              </SettingsCard>
            </SettingsSection>
          )}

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
