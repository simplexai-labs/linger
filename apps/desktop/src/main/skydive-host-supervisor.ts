import { spawn, type ChildProcess } from "node:child_process";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { connect, type Socket } from "node:net";
import path from "node:path";

import { globalShortcut, shell } from "electron";

import type {
  SkydiveModelSourcePreference,
  SkydiveMode,
  SkydivePermissionName,
  SkydivePermissionsStatus,
  SkydivePreferencesPatch,
  SkydiveStatus,
} from "../shared/api.js";
import type { Module, ModuleContext, StopReason } from "./modules.js";
import {
  resolveSkydiveProvision,
  type SkydiveHostProvisionPayload,
} from "./skydive-model-provisioner.js";

const DEFAULT_SHORTCUT =
  process.platform === "darwin" ? "Command+Shift+Space" : "Ctrl+Shift+Space";
const PREFS_FILENAME = "skydive-host-prefs.json";
const RPC_TIMEOUT_MS = 10_000;
const STARTUP_TIMEOUT_MS = 20_000;
const DEFAULT_RESTART_BASE_DELAY_MS = 1_000;
const MAX_RESTART_DELAY_MS = 15_000;
const HEALTHY_UPTIME_RESET_MS = 30_000;

interface PersistedHostPrefs {
  enabled: boolean;
  mode: SkydiveMode;
  modelSource: SkydiveModelSourcePreference;
  speechEnabled: boolean;
  launcherShortcut: string;
}

const DEFAULT_PREFS: PersistedHostPrefs = {
  enabled: true,
  mode: "drive",
  modelSource: "auto",
  speechEnabled: true,
  launcherShortcut: DEFAULT_SHORTCUT,
};

interface HostIpcPendingRequest {
  readonly resolve: (value: unknown) => void;
  readonly reject: (error: Error) => void;
  readonly timer: ReturnType<typeof setTimeout>;
}

interface HostIpcStatusFromChild {
  readonly state?: string;
  readonly buddyState?: string;
  readonly enabled?: boolean;
  readonly companionConnected?: boolean;
  readonly mode?: SkydiveMode;
  readonly launcherShortcut?: string;
  readonly activeModel?: {
    readonly source: "byok" | "local-downloaded";
    readonly provider: "openai-compatible" | "anthropic";
    readonly baseUrl: string;
    readonly model: string;
  };
  readonly speechEnabled?: boolean;
  readonly speechReady?: boolean;
  readonly permissions?: SkydivePermissionsStatus;
  readonly lastError?: string;
}

export interface SkydiveHostSupervisorOptions {
  readonly userData: string;
  readonly lingerHomeDir: string;
  readonly localmodelsStateDir?: () => string | undefined;
  readonly isPackaged: boolean;
  readonly resourcesPath?: string;
  readonly mainDir: string;
  readonly electronExecPath?: string;
  readonly hostAppPath?: string;
  readonly relaunchHost?: () => void;
  readonly bundleDirOverride?: string;
  /**
   * Optional V2 BundleStore resolver returning the active hot-updated Skydive
   * bundle directory under `<home>/store/skydive/<artifactId>/`. Takes priority
   * over the offline shell baseline (`Resources/skydive/`).
   */
  readonly resolveStoreBundleDir?: () =>
    | Promise<{ readonly dir: string; readonly version?: string } | undefined>
    | { readonly dir: string; readonly version?: string }
    | undefined;
  readonly platform?: NodeJS.Platform;
  readonly arch?: string;
  readonly registerShortcut?: (accelerator: string, cb: () => void) => boolean;
  readonly unregisterShortcut?: (accelerator: string) => void;
  readonly openExternal?: (url: string) => Promise<void>;
  readonly restartBaseDelayMs?: number;
}

export function resolveSkydiveBundlePaths(options: {
  readonly bundleDirOverride?: string;
  readonly isPackaged: boolean;
  readonly resourcesPath?: string;
  readonly mainDir: string;
  readonly platform?: NodeJS.Platform;
  readonly arch?: string;
}): {
  readonly bundleDir: string;
  readonly runtimeEntry: string;
  readonly macAppPath?: string;
  readonly winHelperPath?: string;
} {
  const platform = options.platform ?? process.platform;
  const arch = options.arch ?? process.arch;
  const envOverride = process.env.LINGER_SKYDIVE_BUNDLE_DIR?.trim();
  const bundleDir =
    options.bundleDirOverride ??
    (envOverride ? path.resolve(envOverride) : undefined) ??
    (options.isPackaged && options.resourcesPath
      ? path.join(options.resourcesPath, "skydive")
      : path.join(options.mainDir, "../skydive", `${platform}-${arch}`));

  const runtimeEntry = path.join(bundleDir, "runtime", "open-skydive.mjs");
  const macAppPath =
    platform === "darwin"
      ? path.join(bundleDir, "native", "LingerSkydive.app")
      : undefined;
  const winHelperPath =
    platform === "win32"
      ? path.join(bundleDir, "native", "skydive-helper.exe")
      : undefined;

  return {
    bundleDir,
    runtimeEntry,
    ...(macAppPath ? { macAppPath } : {}),
    ...(winHelperPath ? { winHelperPath } : {}),
  };
}

function macPermissionSettingsUrl(permission: SkydivePermissionName): string {
  switch (permission) {
    case "screen_recording":
      return "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture";
    case "accessibility":
      return "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility";
    case "microphone":
      return "x-apple.systempreferences:com.apple.preference.security?Privacy_Microphone";
  }
}

export class SkydiveHostSupervisorModule implements Module {
  readonly name = "Skydive";
  readonly dependsOn = ["Config", "ComputerDaemon", "BundleStore"] as const;

  readonly #options: SkydiveHostSupervisorOptions;
  readonly #prefsPath: string;
  readonly #storageDir: string;

  #ctx: ModuleContext | undefined;
  #prefs: PersistedHostPrefs = { ...DEFAULT_PREFS };
  #child: ChildProcess | undefined;
  #ipcSocket: Socket | undefined;
  #ipcBuf = "";
  #rpcSeq = 0;
  readonly #pendingRpc = new Map<string, HostIpcPendingRequest>();
  #registeredShortcut: string | undefined;
  #available = false;
  #running = false;
  #stopped = false;
  #activeStoreBundleDir: string | undefined;
  #activeBundleSource: "store" | "shell" = "shell";
  #activeBundleVersion: string | undefined;
  #lastChildStatus: HostIpcStatusFromChild | undefined;
  #lastError: string | undefined;
  #lastPermissionPromptAt = 0;
  #childStartedAt = 0;
  #restartAttempts = 0;
  #restartTimer: ReturnType<typeof setTimeout> | undefined;
  #startInFlight: Promise<void> | undefined;
  readonly #unsubscribe: Array<() => void> = [];

  constructor(options: SkydiveHostSupervisorOptions) {
    this.#options = options;
    this.#prefsPath = path.join(options.userData, PREFS_FILENAME);
    this.#storageDir = path.join(options.lingerHomeDir, "skydive");
  }

  async start(ctx: ModuleContext): Promise<void> {
    this.#ctx = ctx;
    this.#stopped = false;
    this.#prefs = this.#loadPrefs();

    const storeBundle = await Promise.resolve(
      this.#options.resolveStoreBundleDir?.(),
    ).catch(() => undefined);
    if (
      storeBundle &&
      existsSync(path.join(storeBundle.dir, "runtime", "open-skydive.mjs"))
    ) {
      this.#activeStoreBundleDir = storeBundle.dir;
      this.#activeBundleSource = "store";
      this.#activeBundleVersion =
        storeBundle.version ?? this.#readBundleVersion(storeBundle.dir);
    } else {
      this.#activeStoreBundleDir = undefined;
      this.#activeBundleSource = "shell";
    }

    const paths = this.#currentBundlePaths();
    this.#available = existsSync(paths.runtimeEntry);
    if (this.#available && !this.#activeBundleVersion) {
      this.#activeBundleVersion = this.#readBundleVersion(paths.bundleDir);
    }
    if (!this.#available) {
      ctx.log.info("skydive.thin_host.bundle_missing", {
        runtimeEntry: paths.runtimeEntry,
      });
      this.#emitStatusChanged();
      return;
    }

    this.#unsubscribe.push(
      ctx.bus.on("computer.runtime", () => {
        void this.refreshProvision().catch((error) => {
          ctx.log.warn("skydive.thin_host.refresh_provision_failed", {
            error: String(error),
          });
        });
      }),
    );

    if (this.#prefs.enabled) {
      this.#registerGlobalShortcut();
      void this.#ensureChildStartedWithFallback().catch((error) => {
        this.#lastError =
          error instanceof Error ? error.message : String(error);
        ctx.log.warn("skydive.thin_host.start_failed", {
          error: this.#lastError,
        });
        this.#emitStatusChanged();
      });
    } else {
      this.#emitStatusChanged();
    }
  }

  /**
   * Hot-swaps Skydive to a newly staged V2 store bundle without restarting
   * Electron, web, or backend services. Automatically rolls back to the
   * previous bundle (or shell baseline) if the new bundle fails to reach ready.
   */
  async reloadBundle(
    bundleDir: string,
    version?: string,
  ): Promise<{
    readonly ok: boolean;
    readonly version?: string;
    readonly error?: string;
  }> {
    const runtimeEntry = path.join(bundleDir, "runtime", "open-skydive.mjs");
    if (!existsSync(runtimeEntry)) {
      return {
        ok: false,
        error: `Hot-updated Skydive bundle missing runtime/open-skydive.mjs: ${bundleDir}`,
      };
    }

    const prevStoreDir = this.#activeStoreBundleDir;
    const prevSource = this.#activeBundleSource;
    const prevVersion = this.#activeBundleVersion;

    this.#activeStoreBundleDir = bundleDir;
    this.#activeBundleSource = "store";
    this.#activeBundleVersion = version ?? this.#readBundleVersion(bundleDir);
    this.#available = true;

    if (!this.#prefs.enabled) {
      this.#emitStatusChanged();
      return {
        ok: true,
        ...(this.#activeBundleVersion
          ? { version: this.#activeBundleVersion }
          : {}),
      };
    }

    this.#clearRestartTimer();
    await this.#stopChild();
    try {
      await this.#ensureChildStarted();
      this.#ctx?.log.info("skydive.thin_host.bundle_reloaded", {
        bundleDir,
        version: this.#activeBundleVersion,
      });
      this.#emitStatusChanged();
      return {
        ok: true,
        ...(this.#activeBundleVersion
          ? { version: this.#activeBundleVersion }
          : {}),
      };
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error);
      this.#ctx?.log.warn(
        "skydive.thin_host.bundle_reload_failed_rolling_back",
        {
          bundleDir,
          version: this.#activeBundleVersion,
          error: reason,
        },
      );
      await this.#stopChild();
      this.#activeStoreBundleDir = prevStoreDir;
      this.#activeBundleSource = prevSource;
      this.#activeBundleVersion = prevVersion;
      this.#available = existsSync(this.#currentBundlePaths().runtimeEntry);
      if (this.#available && this.#prefs.enabled) {
        await this.#ensureChildStarted().catch(() => undefined);
      }
      this.#emitStatusChanged();
      return { ok: false, error: reason };
    }
  }

  async stop(_reason: StopReason): Promise<void> {
    this.#stopped = true;
    this.#clearRestartTimer();
    for (const off of this.#unsubscribe.splice(0)) off();
    this.#unregisterGlobalShortcut();
    await this.#stopChild();
  }

  getStatus(): SkydiveStatus {
    const resolved = this.#resolveProvision();
    const child = this.#lastChildStatus;
    const state = !this.#available
      ? "unavailable"
      : !this.#prefs.enabled
        ? "disabled"
        : !this.#running
          ? "stopped"
          : child?.state === "working" || child?.buddyState === "working"
            ? "working"
            : child?.state === "visible"
              ? "visible"
              : "idle";

    return {
      available: this.#available,
      enabled: this.#prefs.enabled,
      running: this.#running,
      companionConnected: Boolean(child?.companionConnected),
      state,
      mode: this.#prefs.mode,
      modelSource: this.#prefs.modelSource,
      modelStatus: resolved.modelStatus,
      ...(resolved.payload.visionModel
        ? {
            activeModel: {
              source: resolved.payload.visionModel.source,
              provider: resolved.payload.visionModel.provider,
              baseUrl: resolved.payload.visionModel.baseUrl,
              model: resolved.payload.visionModel.model,
            },
          }
        : {}),
      byokAvailable: Boolean(resolved.inventory.byok),
      localVisionAvailable: Boolean(resolved.inventory.localVision),
      speechEnabled: this.#prefs.speechEnabled,
      speechReady: this.#prefs.speechEnabled && Boolean(resolved.inventory.stt),
      speechInstalled: resolved.inventory.speechInstalled,
      sileroVadReady: Boolean(resolved.inventory.sileroVadPath),
      launcherShortcut: this.#prefs.launcherShortcut,
      permissions: child?.permissions ?? {
        screen_recording: "not_determined",
        accessibility: "denied",
        microphone: "not_determined",
        relaunch_required: false,
      },
      bundleSource: this.#activeBundleSource,
      ...(this.#activeBundleVersion
        ? { bundleVersion: this.#activeBundleVersion }
        : {}),
      ...(this.#lastError || child?.lastError
        ? { lastError: this.#lastError ?? child?.lastError }
        : {}),
    };
  }

  async refreshStatus(): Promise<SkydiveStatus> {
    if (this.#running && this.#ipcSocket) {
      try {
        const perms = (await this.#callRpc(
          "permissions.query",
          {},
        )) as SkydivePermissionsStatus;
        if (perms && this.#lastChildStatus) {
          this.#lastChildStatus = {
            ...this.#lastChildStatus,
            permissions: perms,
          };
        }
      } catch {
        // Keep last known status when child is busy or reconnecting.
      }
    }
    return this.getStatus();
  }

  async setEnabled(enabled: boolean): Promise<SkydiveStatus> {
    this.#prefs.enabled = enabled;
    this.#savePrefs();
    if (!this.#available) {
      this.#emitStatusChanged();
      return this.getStatus();
    }
    if (enabled) {
      this.#clearRestartTimer();
      this.#restartAttempts = 0;
      this.#registerGlobalShortcut();
      await this.#ensureChildStarted();
      await this.#callRpc("host.set_enabled", { enabled: true }).catch(
        () => {},
      );
    } else {
      this.#clearRestartTimer();
      this.#unregisterGlobalShortcut();
      await this.#stopChild();
    }
    this.#emitStatusChanged();
    return this.getStatus();
  }

  async updatePreferences(
    patch: SkydivePreferencesPatch,
  ): Promise<SkydiveStatus> {
    const shortcutChanged =
      patch.launcherShortcut !== undefined &&
      patch.launcherShortcut.trim() !== this.#prefs.launcherShortcut;

    if (patch.mode !== undefined) {
      this.#prefs.mode = patch.mode;
    }
    if (patch.modelSource !== undefined) {
      this.#prefs.modelSource = patch.modelSource;
    }
    if (patch.speechEnabled !== undefined) {
      this.#prefs.speechEnabled = patch.speechEnabled;
    }
    if (patch.launcherShortcut !== undefined && patch.launcherShortcut.trim()) {
      this.#prefs.launcherShortcut = patch.launcherShortcut.trim();
    }
    this.#savePrefs();

    if (shortcutChanged && this.#prefs.enabled) {
      this.#unregisterGlobalShortcut();
      this.#registerGlobalShortcut();
    }

    if (this.#running) {
      await this.refreshProvision();
    }
    this.#emitStatusChanged();
    return this.getStatus();
  }

  async refreshProvision(): Promise<void> {
    if (!this.#running || !this.#ipcSocket) return;
    const { payload } = this.#resolveProvision();
    const res = (await this.#callRpc("host.update_provision", {
      provision: payload,
    })) as HostIpcStatusFromChild | undefined;
    if (res) {
      this.#lastChildStatus = res;
      this.#lastError = undefined;
      this.#emitStatusChanged();
    }
  }

  async openTrigger(): Promise<SkydiveStatus> {
    if (!this.#available) return this.getStatus();
    if (!this.#prefs.enabled) {
      await this.setEnabled(true);
    }
    if (!this.#running) {
      await this.#ensureChildStarted();
    }
    const res = (await this.#callRpc("session.open_launcher", {})) as
      | HostIpcStatusFromChild
      | undefined;
    if (res) this.#lastChildStatus = res;
    this.#emitStatusChanged();
    return this.getStatus();
  }

  async hide(): Promise<SkydiveStatus> {
    if (this.#running) {
      const res = (await this.#callRpc("session.hide", {})) as
        | HostIpcStatusFromChild
        | undefined;
      if (res) this.#lastChildStatus = res;
      this.#emitStatusChanged();
    }
    return this.getStatus();
  }

  async stopSession(): Promise<SkydiveStatus> {
    if (this.#running) {
      const res = (await this.#callRpc("session.stop", {})) as
        | HostIpcStatusFromChild
        | undefined;
      if (res) this.#lastChildStatus = res;
      this.#emitStatusChanged();
    }
    return this.getStatus();
  }

  async runTurn(prompt: string): Promise<unknown> {
    if (!this.#available) {
      throw new Error("Skydive bundle is unavailable");
    }
    if (!this.#running) {
      await this.#ensureChildStarted();
    }
    return await this.#callRpc("session.run_turn", { prompt });
  }

  async requestPermission(
    permission: SkydivePermissionName,
    action: "prompt" | "open_settings" = "prompt",
  ): Promise<SkydivePermissionsStatus> {
    if (this.#running) {
      try {
        const res = (await this.#callRpc("permissions.request", {
          permission,
          action,
        })) as SkydivePermissionsStatus;
        if (this.#lastChildStatus) {
          this.#lastChildStatus = {
            ...this.#lastChildStatus,
            permissions: res,
          };
        }
        this.#emitStatusChanged();
        return res;
      } catch (error) {
        this.#ctx?.log.warn("skydive.thin_host.permission_rpc_failed", {
          permission,
          action,
          error: String(error),
        });
      }
    }
    if ((this.#options.platform ?? process.platform) === "darwin") {
      const opener =
        this.#options.openExternal ??
        ((url: string) => shell.openExternal(url));
      await opener(macPermissionSettingsUrl(permission)).catch(() => {});
    }
    return this.getStatus().permissions;
  }

  #resolveProvision(): ReturnType<typeof resolveSkydiveProvision> {
    return resolveSkydiveProvision({
      lingerHomeDir: this.#options.lingerHomeDir,
      ...(this.#options.localmodelsStateDir?.()
        ? { localmodelsStateDir: this.#options.localmodelsStateDir() }
        : {}),
      storageDir: this.#storageDir,
      modelSourcePreference: this.#prefs.modelSource,
      speechEnabled: this.#prefs.speechEnabled,
      mode: this.#prefs.mode,
      launcherShortcut: this.#prefs.launcherShortcut,
    });
  }

  #currentBundlePaths(): ReturnType<typeof resolveSkydiveBundlePaths> {
    return resolveSkydiveBundlePaths({
      bundleDirOverride:
        this.#options.bundleDirOverride ?? this.#activeStoreBundleDir,
      isPackaged: this.#options.isPackaged,
      resourcesPath: this.#options.resourcesPath,
      mainDir: this.#options.mainDir,
      platform: this.#options.platform,
      arch: this.#options.arch,
    });
  }

  #readBundleVersion(bundleDir: string): string | undefined {
    try {
      const manifestPath = path.join(bundleDir, "manifest.json");
      if (!existsSync(manifestPath)) return undefined;
      const parsed = JSON.parse(readFileSync(manifestPath, "utf8")) as {
        version?: unknown;
      };
      return typeof parsed.version === "string" && parsed.version.trim()
        ? parsed.version.trim()
        : undefined;
    } catch {
      return undefined;
    }
  }

  async #ensureChildStartedWithFallback(): Promise<void> {
    try {
      await this.#ensureChildStarted();
    } catch (error) {
      if (this.#activeStoreBundleDir && !this.#options.bundleDirOverride) {
        this.#ctx?.log.warn(
          "skydive.thin_host.store_bundle_failed_fallback_shell",
          {
            storeDir: this.#activeStoreBundleDir,
            error: error instanceof Error ? error.message : String(error),
          },
        );
        await this.#stopChild();
        this.#activeStoreBundleDir = undefined;
        this.#activeBundleSource = "shell";
        const shellPaths = this.#currentBundlePaths();
        this.#activeBundleVersion = this.#readBundleVersion(
          shellPaths.bundleDir,
        );
        if (existsSync(shellPaths.runtimeEntry)) {
          await this.#ensureChildStarted();
          return;
        }
      }
      throw error;
    }
  }

  async #ensureChildStarted(): Promise<void> {
    if (this.#running && this.#child && this.#ipcSocket) return;
    if (this.#stopped) return;
    if (this.#startInFlight) return this.#startInFlight;
    const run = this.#startChildInternal().finally(() => {
      if (this.#startInFlight === run) this.#startInFlight = undefined;
    });
    this.#startInFlight = run;
    return run;
  }

  async #startChildInternal(): Promise<void> {
    if (this.#running && this.#child && this.#ipcSocket) return;
    if (this.#stopped) return;
    this.#clearRestartTimer();

    const paths = this.#currentBundlePaths();
    if (!existsSync(paths.runtimeEntry)) {
      throw new Error(`Missing Skydive runtime bundle: ${paths.runtimeEntry}`);
    }

    mkdirSync(this.#storageDir, { recursive: true, mode: 0o700 });
    const { payload } = this.#resolveProvision();

    const args = [
      paths.runtimeEntry,
      "serve",
      "--provision-stdin",
      "--host-ipc",
    ];
    if (paths.macAppPath && existsSync(paths.macAppPath)) {
      args.push("--launch", paths.macAppPath);
    } else if (paths.winHelperPath && existsSync(paths.winHelperPath)) {
      args.push("--launch-win", paths.winHelperPath);
    }

    const execPath = this.#options.electronExecPath ?? process.execPath;
    const child = spawn(execPath, args, {
      stdio: ["pipe", "pipe", "pipe"],
      windowsHide: true,
      env: {
        ...process.env,
        ELECTRON_RUN_AS_NODE: "1",
        SKYDIVE_SETTINGS_ENABLED: "1",
        ...(this.#options.hostAppPath
          ? { SKYDIVE_HOST_APP_PATH: this.#options.hostAppPath }
          : {}),
      },
    });
    this.#child = child;
    this.#lastError = undefined;

    child.stderr?.setEncoding("utf8");
    let stderrBuf = "";
    child.stderr?.on("data", (chunk: string) => {
      stderrBuf += chunk;
      while (true) {
        const nl = stderrBuf.indexOf("\n");
        if (nl < 0) break;
        const line = stderrBuf.slice(0, nl).trim();
        stderrBuf = stderrBuf.slice(nl + 1);
        if (line) this.#forwardChildLogLine(line);
      }
    });

    child.once("exit", (code, signal) => {
      const wasActiveChild = this.#child === child;
      this.#ctx?.log.info("skydive.thin_host.child_exited", {
        code: code ?? undefined,
        signal: signal ?? undefined,
      });
      if (wasActiveChild) {
        this.#child = undefined;
        this.#running = false;
        this.#closeIpcSocket();
        this.#emitStatusChanged();
        if (this.#prefs.enabled && !this.#stopped) {
          this.#scheduleAutoRestart();
        }
      }
    });

    try {
      // Write provision payload once over private stdin (never argv/logs).
      child.stdin?.on("error", () => {});
      child.stdin?.end(`${JSON.stringify(payload)}\n`, "utf8");

      const ready = await this.#waitForReadyLine(child);
      if (!ready.host_ipc_socket || !ready.host_ipc_token) {
        throw new Error(
          "Skydive runtime ready event missing host_ipc credentials",
        );
      }
      await this.#connectHostIpc(ready.host_ipc_socket, ready.host_ipc_token);
      this.#running = true;
      this.#childStartedAt = Date.now();
      const status = (await this.#callRpc(
        "host.get_status",
        {},
      )) as HostIpcStatusFromChild;
      this.#lastChildStatus = status;
      this.#emitStatusChanged();
    } catch (error) {
      await this.#stopChild();
      throw error;
    }
  }

  #clearRestartTimer(): void {
    if (this.#restartTimer) {
      clearTimeout(this.#restartTimer);
      this.#restartTimer = undefined;
    }
  }

  #scheduleAutoRestart(): void {
    this.#clearRestartTimer();
    if (this.#stopped || !this.#prefs.enabled || !this.#available) return;
    if (
      this.#childStartedAt > 0 &&
      Date.now() - this.#childStartedAt >= HEALTHY_UPTIME_RESET_MS
    ) {
      this.#restartAttempts = 0;
    }
    const baseDelay =
      this.#options.restartBaseDelayMs ?? DEFAULT_RESTART_BASE_DELAY_MS;
    const delayMs = Math.min(
      MAX_RESTART_DELAY_MS,
      baseDelay * Math.pow(2, Math.min(this.#restartAttempts, 4)),
    );
    this.#restartAttempts += 1;
    this.#ctx?.log.info("skydive.thin_host.restart_scheduled", {
      attempt: this.#restartAttempts,
      delayMs,
    });
    this.#restartTimer = setTimeout(() => {
      this.#restartTimer = undefined;
      if (this.#stopped || !this.#prefs.enabled) return;
      void this.#ensureChildStarted().catch((error) => {
        this.#lastError =
          error instanceof Error ? error.message : String(error);
        this.#ctx?.log.warn("skydive.thin_host.restart_failed", {
          attempt: this.#restartAttempts,
          error: this.#lastError,
        });
        this.#emitStatusChanged();
        this.#scheduleAutoRestart();
      });
    }, delayMs);
    this.#restartTimer.unref?.();
  }

  #waitForReadyLine(child: ChildProcess): Promise<{
    readonly host_ipc_socket?: string;
    readonly host_ipc_token?: string;
    readonly companion_pid?: number;
  }> {
    return new Promise((resolve, reject) => {
      let stdoutBuf = "";
      let settled = false;
      const finish = (fn: () => void) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        child.stdout?.off("data", onData);
        child.off("exit", onExit);
        child.off("error", onError);
        fn();
      };
      const timer = setTimeout(() => {
        finish(() =>
          reject(
            new Error("Timed out waiting for Skydive runtime ready event"),
          ),
        );
      }, STARTUP_TIMEOUT_MS);
      const onError = (err: Error) => finish(() => reject(err));
      const onExit = (code: number | null, signal: NodeJS.Signals | null) =>
        finish(() =>
          reject(
            new Error(
              `Skydive runtime exited before ready (code=${String(code)}, signal=${String(signal)})`,
            ),
          ),
        );
      const onData = (chunk: Buffer | string) => {
        stdoutBuf += chunk.toString("utf8");
        while (true) {
          const nl = stdoutBuf.indexOf("\n");
          if (nl < 0) break;
          const line = stdoutBuf.slice(0, nl).trim();
          stdoutBuf = stdoutBuf.slice(nl + 1);
          if (!line.startsWith("{")) continue;
          try {
            const parsed = JSON.parse(line) as Record<string, unknown>;
            if (parsed.event === "ready") {
              finish(() =>
                resolve({
                  host_ipc_socket:
                    typeof parsed.host_ipc_socket === "string"
                      ? parsed.host_ipc_socket
                      : undefined,
                  host_ipc_token:
                    typeof parsed.host_ipc_token === "string"
                      ? parsed.host_ipc_token
                      : undefined,
                  companion_pid:
                    typeof parsed.companion_pid === "number"
                      ? parsed.companion_pid
                      : undefined,
                }),
              );
              return;
            }
          } catch {
            // Ignore non-JSON lines on stdout
          }
        }
      };

      child.stdout?.on("data", onData);
      child.once("exit", onExit);
      child.once("error", onError);
    });
  }

  #connectHostIpc(socketPath: string, authToken: string): Promise<void> {
    this.#closeIpcSocket();
    return new Promise((resolve, reject) => {
      const sock = connect(socketPath);
      this.#ipcSocket = sock;
      this.#ipcBuf = "";
      sock.setEncoding("utf8");

      const onInitialError = (err: Error) => {
        reject(err);
      };
      sock.once("error", onInitialError);
      sock.once("connect", () => {
        sock.off("error", onInitialError);
        sock.write(`${authToken}\n`);
        resolve();
      });

      sock.on("data", (chunk: string) => {
        this.#ipcBuf += chunk;
        while (true) {
          const nl = this.#ipcBuf.indexOf("\n");
          if (nl < 0) break;
          const line = this.#ipcBuf.slice(0, nl);
          this.#ipcBuf = this.#ipcBuf.slice(nl + 1);
          if (line.trim()) this.#handleIpcLine(line);
        }
      });

      sock.on("close", () => {
        if (this.#ipcSocket === sock) {
          this.#ipcSocket = undefined;
        }
        for (const [id, pending] of this.#pendingRpc) {
          clearTimeout(pending.timer);
          pending.reject(new Error("Host IPC socket closed"));
          this.#pendingRpc.delete(id);
        }
      });

      sock.on("error", (err) => {
        this.#ctx?.log.warn("skydive.thin_host.ipc_error", {
          error: err.message,
        });
      });
    });
  }

  #handleIpcLine(line: string): void {
    let parsed: Record<string, unknown>;
    try {
      parsed = JSON.parse(line) as Record<string, unknown>;
    } catch {
      return;
    }

    if (typeof parsed.event === "string") {
      if (parsed.event === "event.status_changed" && parsed.data) {
        this.#lastChildStatus = parsed.data as HostIpcStatusFromChild;
        this.#emitStatusChanged();
      } else if (parsed.event === "event.relaunch_requested") {
        this.#ctx?.log.info("skydive.thin_host.relaunch_requested", {
          detail: parsed.data,
        });
        if (this.#options.relaunchHost) {
          this.#options.relaunchHost();
        } else {
          void this.#stopChild().then(() => {
            if (this.#prefs.enabled && !this.#stopped) {
              return this.#ensureChildStarted();
            }
          });
        }
      } else if (parsed.event === "event.permission_blocked" && parsed.data) {
        this.#ctx?.log.warn("skydive.thin_host.permission_blocked", {
          detail: parsed.data,
        });
        const info = parsed.data as {
          missing?: SkydivePermissionName[];
          permissions?: SkydivePermissionsStatus;
        };
        if (info.permissions && this.#lastChildStatus) {
          this.#lastChildStatus = {
            ...this.#lastChildStatus,
            permissions: info.permissions,
          };
        }
        const firstMissing = info.missing?.[0];
        const now = Date.now();
        if (firstMissing && now - this.#lastPermissionPromptAt > 5_000) {
          this.#lastPermissionPromptAt = now;
          const statusVal = info.permissions?.[firstMissing];
          const action = statusVal === "denied" ? "open_settings" : "prompt";
          void this.requestPermission(firstMissing, action).catch(() => {});
        }
        this.#emitStatusChanged();
      }
      return;
    }

    const id =
      parsed.id !== undefined && parsed.id !== null ? String(parsed.id) : "";
    const pending = this.#pendingRpc.get(id);
    if (!pending) return;
    clearTimeout(pending.timer);
    this.#pendingRpc.delete(id);
    if (parsed.ok === true) {
      pending.resolve(parsed.result);
    } else {
      pending.reject(
        new Error(
          typeof parsed.error === "string" ? parsed.error : "host_ipc_error",
        ),
      );
    }
  }

  #callRpc(method: string, params: Record<string, unknown>): Promise<unknown> {
    const sock = this.#ipcSocket;
    if (!sock || sock.destroyed) {
      return Promise.reject(new Error("Skydive Host IPC is not connected"));
    }
    const id = `rpc-${++this.#rpcSeq}`;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.#pendingRpc.delete(id);
        reject(new Error(`Skydive RPC timed out: ${method}`));
      }, RPC_TIMEOUT_MS);
      this.#pendingRpc.set(id, { resolve, reject, timer });
      sock.write(`${JSON.stringify({ id, method, params })}\n`);
    });
  }

  #closeIpcSocket(): void {
    const sock = this.#ipcSocket;
    this.#ipcSocket = undefined;
    if (sock && !sock.destroyed) {
      sock.destroy();
    }
    for (const [id, pending] of this.#pendingRpc) {
      clearTimeout(pending.timer);
      pending.reject(new Error("Skydive Host IPC closed"));
      this.#pendingRpc.delete(id);
    }
  }

  async #stopChild(): Promise<void> {
    this.#closeIpcSocket();
    const child = this.#child;
    this.#child = undefined;
    this.#running = false;
    if (!child || child.exitCode !== null || child.signalCode !== null) return;
    await new Promise<void>((resolve) => {
      let settled = false;
      const done = () => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        resolve();
      };
      const timer = setTimeout(() => {
        try {
          child.kill("SIGKILL");
        } catch {
          // Ignore already exited child.
        }
        done();
      }, 3_000);
      child.once("exit", done);
      try {
        child.kill("SIGTERM");
      } catch {
        done();
      }
    });
  }

  #forwardChildLogLine(line: string): void {
    if (!this.#ctx) return;
    if (line.startsWith("{")) {
      try {
        const parsed = JSON.parse(line) as Record<string, unknown>;
        const event =
          typeof parsed.event === "string"
            ? parsed.event
            : "skydive.runtime.log";
        const level = parsed.level;
        const fields = { ...parsed };
        delete fields.ts;
        delete fields.level;
        delete fields.event;
        if (level === "error") {
          this.#ctx.log.error(event, fields);
        } else if (level === "warn") {
          this.#ctx.log.warn(event, fields);
        } else {
          this.#ctx.log.info(event, fields);
        }
        return;
      } catch {
        // Fall through to plain log line.
      }
    }
    this.#ctx.log.info("skydive.runtime.stderr", { text: line });
  }

  #registerGlobalShortcut(): void {
    // On macOS, LingerSkydive.app natively registers the global hotkey via Carbon
    // HotKeyManager; skip Electron globalShortcut there to avoid a self-conflict.
    if ((this.#options.platform ?? process.platform) === "darwin") return;
    const accelerator = this.#prefs.launcherShortcut;
    if (!accelerator) return;
    try {
      const register =
        this.#options.registerShortcut ??
        ((acc: string, cb: () => void) => globalShortcut.register(acc, cb));
      if (
        register(accelerator, () => {
          void this.openTrigger().catch((error) => {
            this.#ctx?.log.warn("skydive.thin_host.shortcut_trigger_failed", {
              error: String(error),
            });
          });
        })
      ) {
        this.#registeredShortcut = accelerator;
      }
    } catch (error) {
      this.#ctx?.log.warn("skydive.thin_host.shortcut_register_failed", {
        accelerator,
        error: String(error),
      });
    }
  }

  #unregisterGlobalShortcut(): void {
    const acc = this.#registeredShortcut;
    this.#registeredShortcut = undefined;
    if (!acc) return;
    try {
      const unregister =
        this.#options.unregisterShortcut ??
        ((key: string) => globalShortcut.unregister(key));
      unregister(acc);
    } catch {
      // Ignore shortcut teardown errors.
    }
  }

  #emitStatusChanged(): void {
    this.#ctx?.bus.emit("skydive.changed", this.getStatus());
  }

  #loadPrefs(): PersistedHostPrefs {
    try {
      if (!existsSync(this.#prefsPath)) return { ...DEFAULT_PREFS };
      const parsed = JSON.parse(
        readFileSync(this.#prefsPath, "utf8"),
      ) as Partial<PersistedHostPrefs>;
      return {
        enabled:
          typeof parsed.enabled === "boolean"
            ? parsed.enabled
            : DEFAULT_PREFS.enabled,
        mode:
          parsed.mode === "drive" ||
          parsed.mode === "guide" ||
          parsed.mode === "dry-run"
            ? parsed.mode
            : DEFAULT_PREFS.mode,
        modelSource:
          parsed.modelSource === "auto" ||
          parsed.modelSource === "byok" ||
          parsed.modelSource === "local-downloaded"
            ? parsed.modelSource
            : DEFAULT_PREFS.modelSource,
        speechEnabled:
          typeof parsed.speechEnabled === "boolean"
            ? parsed.speechEnabled
            : DEFAULT_PREFS.speechEnabled,
        launcherShortcut:
          typeof parsed.launcherShortcut === "string" &&
          parsed.launcherShortcut.trim()
            ? parsed.launcherShortcut.trim()
            : DEFAULT_PREFS.launcherShortcut,
      };
    } catch {
      return { ...DEFAULT_PREFS };
    }
  }

  #savePrefs(): void {
    try {
      mkdirSync(path.dirname(this.#prefsPath), { recursive: true });
      writeFileSync(
        this.#prefsPath,
        `${JSON.stringify(this.#prefs, null, 2)}\n`,
        { encoding: "utf8", mode: 0o600 },
      );
    } catch (error) {
      this.#ctx?.log.warn("skydive.thin_host.save_prefs_failed", {
        error: String(error),
      });
    }
  }
}

export type { SkydiveHostProvisionPayload };
