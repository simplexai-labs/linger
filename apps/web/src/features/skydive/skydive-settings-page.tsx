import { useCallback, useEffect, useState } from "react";
import { Link } from "react-router";

import { Button } from "@/components/ui/button";

type SkydiveMode = "drive" | "guide" | "dry-run";
type SkydiveModelSource = "auto" | "byok" | "local-downloaded";
type SkydivePermissionValue = "granted" | "denied" | "not_determined";
type SkydivePermissionName =
  | "screen_recording"
  | "accessibility"
  | "microphone";

interface SkydiveStatus {
  readonly available: boolean;
  readonly enabled: boolean;
  readonly running: boolean;
  readonly companionConnected: boolean;
  readonly state:
    | "unavailable"
    | "disabled"
    | "stopped"
    | "idle"
    | "visible"
    | "working";
  readonly mode: SkydiveMode;
  readonly modelSource: SkydiveModelSource;
  readonly modelStatus: "ready" | "MODEL_NOT_CONFIGURED";
  readonly activeModel?: {
    readonly source: "byok" | "local-downloaded";
    readonly provider: "openai-compatible" | "anthropic";
    readonly baseUrl: string;
    readonly model: string;
  };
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

interface SkydiveDesktopBridge {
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
    action?: "prompt" | "open_settings",
  ): Promise<SkydiveStatus["permissions"]>;
  openTrigger(): Promise<SkydiveStatus>;
  stop(): Promise<SkydiveStatus>;
}

function getSkydiveBridge(): SkydiveDesktopBridge | undefined {
  if (typeof window === "undefined") return undefined;
  return (window as { lingerDesktop?: { skydive?: SkydiveDesktopBridge } })
    .lingerDesktop?.skydive;
}

function getPermissionsBridge():
  | {
      act(step: { action: "relaunch"; subject: "linger" }): Promise<void>;
    }
  | undefined {
  if (typeof window === "undefined") return undefined;
  return (
    window as {
      lingerDesktop?: {
        permissions?: {
          act(step: { action: "relaunch"; subject: "linger" }): Promise<void>;
        };
      };
    }
  ).lingerDesktop?.permissions;
}

function permissionBadge(value: SkydivePermissionValue): {
  label: string;
  className: string;
} {
  if (value === "granted") {
    return {
      label: "Granted",
      className:
        "bg-emerald-500/15 text-emerald-700 dark:text-emerald-300 border-emerald-500/30",
    };
  }
  if (value === "denied") {
    return {
      label: "Required",
      className:
        "bg-amber-500/15 text-amber-700 dark:text-amber-300 border-amber-500/30",
    };
  }
  return {
    label: "Not determined",
    className: "bg-muted text-muted-foreground border-border",
  };
}

export function SkydiveSettingsPage() {
  const bridge = getSkydiveBridge();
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

  if (!bridge) {
    return (
      <div className="max-w-2xl space-y-3">
        <h2 className="text-base font-medium">Skydive</h2>
        <p className="text-sm text-muted-foreground">
          Skydive desktop control is only available inside the Linger Desktop
          app.
        </p>
      </div>
    );
  }

  return (
    <div className="max-w-2xl space-y-6">
      <div className="flex items-start justify-between gap-4">
        <div className="space-y-1">
          <h2 className="text-base font-medium">
            Skydive
            {status?.bundleVersion && (
              <span className="ml-2 rounded-full border border-border px-2 py-0.5 font-mono text-[11px] font-normal text-muted-foreground">
                v{status.bundleVersion}
                {status.bundleSource === "store" ? " · hot-updated" : ""}
              </span>
            )}
          </h2>
          <p className="text-sm text-muted-foreground">
            Real-time screen guidance and hands-free desktop control powered by
            your Linger BYOK or local Qwen4 model and SenseVoice speech.
          </p>
        </div>
        {status && (
          <div className="flex items-center gap-2">
            <Button
              disabled={busy || !status.available}
              onClick={() => {
                void runAction(() => bridge.setEnabled(!status.enabled));
              }}
              size="compact"
              tone={status.enabled ? "secondary" : "primary"}
            >
              {status.enabled ? "Disable" : "Enable"}
            </Button>
            {status.enabled && status.available && (
              <Button
                disabled={busy}
                onClick={() => {
                  void runAction(() =>
                    status.state === "working"
                      ? bridge.stop()
                      : bridge.openTrigger(),
                  );
                }}
                size="compact"
                tone="primary"
              >
                {status.state === "working" ? "Stop" : "Launch"}
              </Button>
            )}
          </div>
        )}
      </div>

      {error && (
        <div className="rounded-lg border border-destructive/40 bg-destructive/10 px-3.5 py-2.5 text-sm text-destructive">
          {error}
        </div>
      )}

      {status && !status.available && (
        <div className="rounded-lg border border-border bg-muted/40 px-4 py-3 text-sm text-muted-foreground">
          Prebuilt Skydive runtime bundle is not installed in this build.
        </div>
      )}

      {status && (
        <>
          <section className="space-y-3 rounded-xl border border-border p-4">
            <div className="flex items-center justify-between gap-2">
              <div>
                <h3 className="text-sm font-medium">Vision Model Source</h3>
                <p className="text-xs text-muted-foreground">
                  Reuses Linger&apos;s configured BYOK or downloaded local
                  vision model (Qwen4).
                </p>
              </div>
              <span className="rounded-full border border-border px-2.5 py-0.5 text-xs">
                {status.modelStatus === "ready"
                  ? "Connected"
                  : "Not configured"}
              </span>
            </div>

            <div className="flex flex-wrap gap-2">
              {(
                [
                  { id: "auto", label: "Auto (BYOK → Local)" },
                  { id: "byok", label: "Linger BYOK" },
                  { id: "local-downloaded", label: "Local Downloaded (Qwen4)" },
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
            </div>

            {status.activeModel ? (
              <div className="rounded-lg bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
                Active:{" "}
                <span className="font-mono text-foreground">
                  {status.activeModel.model}
                </span>{" "}
                ({status.activeModel.source} · {status.activeModel.baseUrl})
              </div>
            ) : (
              <div className="flex items-center justify-between gap-3 rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs">
                <span>
                  No BYOK or local vision model is configured in Linger yet.
                </span>
                <Link
                  className="font-medium underline underline-offset-2"
                  to="/settings/models"
                >
                  Configure Models
                </Link>
              </div>
            )}
          </section>

          <section className="space-y-3 rounded-xl border border-border p-4">
            <div className="flex items-center justify-between gap-2">
              <div>
                <h3 className="text-sm font-medium">Local Speech</h3>
                <p className="text-xs text-muted-foreground">
                  Uses Linger&apos;s local SenseVoice STT and Silero VAD with no
                  external voice keys.
                </p>
              </div>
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
                {status.speechEnabled ? "Voice On" : "Voice Off"}
              </Button>
            </div>
            <div className="flex flex-wrap gap-3 text-xs text-muted-foreground">
              <span>
                SenseVoice STT:{" "}
                <strong className="text-foreground">
                  {status.speechReady
                    ? "Running"
                    : status.speechInstalled
                      ? "Installed (stopped)"
                      : "Not installed"}
                </strong>
              </span>
              <span>
                Silero VAD:{" "}
                <strong className="text-foreground">
                  {status.sileroVadReady ? "Ready" : "Energy fallback"}
                </strong>
              </span>
            </div>
            {status.speechEnabled && !status.speechReady && (
              <div className="flex items-center justify-between gap-3 rounded-lg bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
                <span>
                  Start SenseVoice in Linger Models to enable live voice input.
                  Text &amp; shortcut triggers still work.
                </span>
                <Link
                  className="font-medium text-foreground underline underline-offset-2"
                  to="/settings/models"
                >
                  Open Models
                </Link>
              </div>
            )}
          </section>

          <section className="space-y-3 rounded-xl border border-border p-4">
            <div className="flex items-center justify-between gap-2">
              <div>
                <h3 className="text-sm font-medium">
                  Control Mode &amp; Shortcut
                </h3>
                <p className="text-xs text-muted-foreground">
                  Drive executes clicks and typing; Guide draws visual overlays
                  without touching input.
                </p>
              </div>
              <span className="font-mono text-xs text-muted-foreground">
                {status.launcherShortcut}
              </span>
            </div>
            <div className="flex flex-wrap gap-2">
              {(
                [
                  { id: "drive", label: "Drive" },
                  { id: "guide", label: "Guide" },
                  { id: "dry-run", label: "Dry-run" },
                ] as const
              ).map((m) => (
                <Button
                  disabled={busy}
                  key={m.id}
                  onClick={() => {
                    void runAction(() =>
                      bridge.updatePreferences({ mode: m.id }),
                    );
                  }}
                  size="compact"
                  tone={status.mode === m.id ? "primary" : "secondary"}
                >
                  {m.label}
                </Button>
              ))}
            </div>
          </section>

          <section className="space-y-3 rounded-xl border border-border p-4">
            <div className="flex items-start justify-between gap-3">
              <div>
                <h3 className="text-sm font-medium">System Permissions</h3>
                <p className="text-xs text-muted-foreground">
                  Screen Recording and Accessibility are required before Skydive
                  can inspect or act on desktop windows. On macOS, relaunch
                  Linger after enabling Screen Recording.
                </p>
              </div>
              <div className="flex shrink-0 items-center gap-1.5">
                <Button
                  disabled={busy}
                  onClick={() => {
                    void runAction(() => bridge.getStatus());
                  }}
                  size="compact"
                  tone="ghost"
                >
                  Refresh
                </Button>
                {(status.permissions.relaunch_required ||
                  status.permissions.screen_recording !== "granted") &&
                  getPermissionsBridge() && (
                    <Button
                      disabled={busy}
                      onClick={() => {
                        void getPermissionsBridge()?.act({
                          action: "relaunch",
                          subject: "linger",
                        });
                      }}
                      size="compact"
                      tone="secondary"
                    >
                      Relaunch Linger
                    </Button>
                  )}
              </div>
            </div>
            <div className="divide-y divide-border">
              {(
                [
                  {
                    id: "screen_recording",
                    label: "Screen Recording",
                    value: status.permissions.screen_recording,
                  },
                  {
                    id: "accessibility",
                    label: "Accessibility",
                    value: status.permissions.accessibility,
                  },
                  {
                    id: "microphone",
                    label: "Microphone",
                    value: status.permissions.microphone,
                  },
                ] as const
              ).map((perm) => {
                const badge = permissionBadge(perm.value);
                return (
                  <div
                    className="flex items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
                    key={perm.id}
                  >
                    <div className="flex items-center gap-2.5">
                      <span className="text-sm">{perm.label}</span>
                      <span
                        className={`rounded-full border px-2 py-0.5 text-[11px] ${badge.className}`}
                      >
                        {badge.label}
                      </span>
                    </div>
                    {perm.value !== "granted" && (
                      <div className="flex items-center gap-1.5">
                        <Button
                          disabled={busy}
                          onClick={() => {
                            void bridge.requestPermission(perm.id, "prompt");
                          }}
                          size="compact"
                          tone="secondary"
                        >
                          Request
                        </Button>
                        <Button
                          disabled={busy}
                          onClick={() => {
                            void bridge.requestPermission(
                              perm.id,
                              "open_settings",
                            );
                          }}
                          size="compact"
                          tone="ghost"
                        >
                          Open Settings
                        </Button>
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          </section>

          {status.lastError && (
            <div className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3.5 py-2 text-xs text-amber-800 dark:text-amber-200">
              Runtime status: {status.lastError}
            </div>
          )}
        </>
      )}
    </div>
  );
}
