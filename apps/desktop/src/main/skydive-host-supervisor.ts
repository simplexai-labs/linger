import { spawn, type ChildProcess } from "node:child_process";
import {
  existsSync,
  mkdirSync,
  readFileSync,
  rmSync,
  watch,
  writeFileSync,
  type FSWatcher,
} from "node:fs";
import { connect, type Socket } from "node:net";
import path from "node:path";

import { privateDirectory } from "@linger/local-installation/private-files";
import { globalShortcut, shell } from "electron";

import type {
  SkydiveModelSourcePreference,
  SkydiveMode,
  SkydivePermissionAction,
  SkydivePermissionName,
  SkydivePermissionsStatus,
  SkydivePointerSpeedMode,
  SkydivePreferencesPatch,
  SkydiveStatus,
} from "../shared/api.js";
import type { Module, ModuleContext, StopReason } from "./modules.js";
import {
  resolveSkydiveProvision,
  toConfiguredModelSummary,
  type SkydiveHostProvisionPayload,
} from "./skydive-model-provisioner.js";

function defaultLauncherShortcutForPlatform(platform: NodeJS.Platform): string {
  return platform === "darwin" ? "Command+Shift+Space" : "Ctrl+Shift+Space";
}

const PREFS_FILENAME = "skydive-host-prefs.json";
const RPC_TIMEOUT_MS = 10_000;
const STARTUP_TIMEOUT_MS = 20_000;
const SHUTDOWN_GRACE_MS = 1_200;
const DEFAULT_RESTART_BASE_DELAY_MS = 1_000;
const MAX_RESTART_DELAY_MS = 15_000;
const HEALTHY_UPTIME_RESET_MS = 30_000;
const STATE_WATCH_DEBOUNCE_MS = 180;
const STALE_SENSEVOICE_ERROR = "Local SenseVoice STT sidecar is not running.";
const STALE_UNCONFIGURED_ADAPTER_ERROR =
  "OpenAICompatibleModelAdapter requires a baseUrl";

interface PersistedHostPrefs {
  enabled: boolean;
  mode: SkydiveMode;
  modelSource: SkydiveModelSourcePreference;
  localModelId?: string;
  speechEnabled: boolean;
  launcherShortcut: string;
  pointerSpeedMode: SkydivePointerSpeedMode;
  customInstructions: string;
}

const DEFAULT_PREFS: Omit<PersistedHostPrefs, "launcherShortcut"> = {
  enabled: true,
  mode: "drive",
  modelSource: "byok",
  speechEnabled: true,
  pointerSpeedMode: "balanced",
  customInstructions: "",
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
    readonly protocol?: "openai-chat" | "openai-responses" | "anthropic";
    readonly baseUrl: string;
    readonly model: string;
  };
  readonly capabilities?: readonly string[];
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
  readonly skipCompanionLaunch?: boolean;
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

  const runtimeEntry = path.join(bundleDir, "runtime", "linger-skydive.mjs");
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

function macPermissionSettingsUrl(
  permission: SkydivePermissionName,
  action?: SkydivePermissionAction,
): string {
  if (action === "open_sound_settings") {
    return "x-apple.systempreferences:com.apple.Sound-Settings.extension";
  }
  switch (permission) {
    case "screen_recording":
      return "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture";
    case "accessibility":
      return "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility";
    case "microphone":
      return "x-apple.systempreferences:com.apple.preference.security?Privacy_Microphone";
  }
}

function winPermissionSettingsUrl(
  permission: SkydivePermissionName,
  action: SkydivePermissionAction,
): "ms-settings:sound" | "ms-settings:privacy-microphone" | undefined {
  if (action === "open_sound_settings") {
    return "ms-settings:sound";
  }
  if (permission === "microphone") {
    return "ms-settings:privacy-microphone";
  }
  return undefined;
}

export class SkydiveHostSupervisorModule implements Module {
  readonly name = "Skydive";
  readonly dependsOn = ["Config", "ComputerDaemon", "BundleStore"] as const;

  readonly #options: SkydiveHostSupervisorOptions;
  readonly #prefsPath: string;
  readonly #storageDir: string;

  #ctx: ModuleContext | undefined;
  #prefs: PersistedHostPrefs;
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
  #lastPushedProvisionJson: string | undefined;
  #lastEmittedStatusJson: string | undefined;
  #lastError: string | undefined;
  #lastPermissionPromptAt = 0;
  #childStartedAt = 0;
  #restartAttempts = 0;
  #restartTimer: ReturnType<typeof setTimeout> | undefined;
  #startGeneration = 0;
  #startInFlight: Promise<void> | undefined;
  #provisionSyncInFlight: Promise<void> | undefined;
  #provisionSyncQueued = false;
  #provisionSyncForceQueued = false;
  readonly #stateWatchers = new Map<string, FSWatcher>();
  #stateWatchDebounceTimer: ReturnType<typeof setTimeout> | undefined;
  readonly #unsubscribe: Array<() => void> = [];

  constructor(options: SkydiveHostSupervisorOptions) {
    this.#options = options;
    this.#prefsPath = path.join(options.userData, PREFS_FILENAME);
    this.#storageDir = path.join(options.lingerHomeDir, "skydive");
    this.#prefs = {
      ...DEFAULT_PREFS,
      launcherShortcut: this.#defaultShortcut(),
    };
  }

  #resolvedPlatform(): "darwin" | "win32" | "linux" {
    const raw = this.#options.platform ?? process.platform;
    return raw === "darwin" || raw === "win32" ? raw : "linux";
  }

  #defaultShortcut(): string {
    return defaultLauncherShortcutForPlatform(
      this.#options.platform ?? process.platform,
    );
  }

  #defaultPermissions(): SkydivePermissionsStatus {
    if (this.#resolvedPlatform() === "win32") {
      return {
        screen_recording: "granted",
        accessibility: "granted",
        microphone: "not_determined",
        relaunch_required: false,
      };
    }
    return {
      screen_recording: "not_determined",
      accessibility: "denied",
      microphone: "not_determined",
      relaunch_required: false,
    };
  }

  #isBundleAvailable(
    paths: ReturnType<typeof resolveSkydiveBundlePaths>,
  ): boolean {
    if (!existsSync(paths.runtimeEntry)) return false;
    if (this.#options.bundleDirOverride) return true;
    const platform = this.#options.platform ?? process.platform;
    if (platform === "darwin") {
      return Boolean(
        paths.macAppPath &&
        existsSync(
          path.join(paths.macAppPath, "Contents", "MacOS", "linger-skydive"),
        ),
      );
    }
    if (platform === "win32") {
      return Boolean(paths.winHelperPath && existsSync(paths.winHelperPath));
    }
    return false;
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
      this.#isBundleAvailable(
        resolveSkydiveBundlePaths({
          bundleDirOverride: storeBundle.dir,
          isPackaged: this.#options.isPackaged,
          resourcesPath: this.#options.resourcesPath,
          mainDir: this.#options.mainDir,
          platform: this.#options.platform,
          arch: this.#options.arch,
        }),
      )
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
    this.#available = this.#isBundleAvailable(paths);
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
        this.#syncStateWatchers();
        void this.#handleExternalStateChange();
      }),
    );
    this.#syncStateWatchers();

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
    const candidatePaths = resolveSkydiveBundlePaths({
      bundleDirOverride: bundleDir,
      isPackaged: this.#options.isPackaged,
      resourcesPath: this.#options.resourcesPath,
      mainDir: this.#options.mainDir,
      platform: this.#options.platform,
      arch: this.#options.arch,
    });
    if (!this.#isBundleAvailable(candidatePaths)) {
      return {
        ok: false,
        error: `Hot-updated Skydive bundle missing runtime/linger-skydive.mjs or native companion: ${bundleDir}`,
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
    this.#startGeneration += 1;
    await this.#stopChild();
    await this.#startInFlight?.catch(() => undefined);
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
      this.#available = this.#isBundleAvailable(this.#currentBundlePaths());
      if (this.#available && this.#prefs.enabled) {
        await this.#ensureChildStarted().catch(() => undefined);
      }
      this.#emitStatusChanged();
      return { ok: false, error: reason };
    }
  }

  async stop(_reason: StopReason): Promise<void> {
    this.#stopped = true;
    this.#startGeneration += 1;
    this.#clearRestartTimer();
    this.#closeStateWatchers();
    for (const off of this.#unsubscribe.splice(0)) off();
    this.#unregisterGlobalShortcut();
    await this.#stopChild();
    await this.#startInFlight?.catch(() => undefined);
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
    const speechReady =
      this.#prefs.speechEnabled && Boolean(resolved.inventory.stt);
    const childLastError =
      (child?.lastError === STALE_SENSEVOICE_ERROR &&
        (speechReady || !resolved.payload.speech.enabled)) ||
      (child?.lastError === STALE_UNCONFIGURED_ADAPTER_ERROR &&
        resolved.modelStatus === "MODEL_NOT_CONFIGURED")
        ? undefined
        : child?.lastError;

    return {
      available: this.#available,
      enabled: this.#prefs.enabled,
      running: this.#running,
      companionConnected: Boolean(this.#running && child?.companionConnected),
      platform: this.#resolvedPlatform(),
      defaultLauncherShortcut: this.#defaultShortcut(),
      state,
      mode: this.#prefs.mode,
      modelSource: this.#prefs.modelSource,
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
            configuredLocalVisionModels:
              resolved.inventory.localVisionModels.map(
                toConfiguredModelSummary,
              ),
          }
        : {}),
      ...(this.#prefs.localModelId
        ? { selectedLocalModelId: this.#prefs.localModelId }
        : {}),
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
      ...(this.#running && Array.isArray(child?.capabilities)
        ? { capabilities: child.capabilities }
        : {}),
      byokAvailable: Boolean(resolved.inventory.byok),
      localVisionAvailable: Boolean(resolved.inventory.localVision),
      speechEnabled: this.#prefs.speechEnabled,
      speechReady,
      speechInstalled: resolved.inventory.speechInstalled,
      sileroVadReady: Boolean(resolved.inventory.sileroVadPath),
      configuredVoice: resolved.inventory.configuredVoice,
      launcherShortcut: this.#prefs.launcherShortcut,
      pointerSpeedMode: this.#prefs.pointerSpeedMode,
      customInstructions: this.#prefs.customInstructions,
      permissions: child?.permissions ?? this.#defaultPermissions(),
      bundleSource: this.#activeBundleSource,
      ...(this.#activeBundleVersion
        ? { bundleVersion: this.#activeBundleVersion }
        : {}),
      ...(this.#lastError || childLastError
        ? { lastError: this.#lastError ?? childLastError }
        : {}),
    };
  }

  async #syncProvisionSerialized(force: boolean): Promise<void> {
    if (!this.#ipcSocket || this.#ipcSocket.destroyed || this.#stopped) return;
    if (this.#provisionSyncInFlight) {
      this.#provisionSyncQueued = true;
      if (force) this.#provisionSyncForceQueued = true;
      await this.#provisionSyncInFlight;
      return;
    }
    let nextForce = force;
    const run = async () => {
      while (true) {
        this.#provisionSyncQueued = false;
        const runForce = nextForce;
        nextForce = false;
        if (!this.#ipcSocket || this.#ipcSocket.destroyed || this.#stopped) {
          return;
        }
        const { payload } = this.#resolveProvision();
        const nextJson = JSON.stringify(payload);
        if (runForce || nextJson !== this.#lastPushedProvisionJson) {
          const res = (await this.#callRpc("host.update_provision", {
            provision: payload,
          })) as HostIpcStatusFromChild | undefined;
          this.#lastPushedProvisionJson = nextJson;
          if (res) {
            this.#lastChildStatus = res;
            this.#lastError = undefined;
            if (this.#running) {
              this.#emitStatusChanged();
            }
          }
        }
        if (!this.#provisionSyncQueued || this.#stopped) return;
        nextForce = this.#provisionSyncForceQueued;
        this.#provisionSyncForceQueued = false;
      }
    };
    const promise = run().finally(() => {
      if (this.#provisionSyncInFlight === promise) {
        this.#provisionSyncInFlight = undefined;
        this.#provisionSyncQueued = false;
        this.#provisionSyncForceQueued = false;
      }
    });
    this.#provisionSyncInFlight = promise;
    await promise;
  }

  async #syncProvisionIfChanged(): Promise<void> {
    if (!this.#running || !this.#ipcSocket) return;
    await this.#syncProvisionSerialized(false);
  }

  async refreshStatus(): Promise<SkydiveStatus> {
    this.#syncStateWatchers();
    if (this.#running && this.#ipcSocket) {
      try {
        await this.#syncProvisionIfChanged();
      } catch {
        // Keep last known provision state when child is busy or reconnecting.
      }
      try {
        const perms = (await this.#callRpc(
          "permissions.query",
          {},
        )) as SkydivePermissionsStatus;
        if (perms) {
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
      this.#startGeneration += 1;
      this.#clearRestartTimer();
      this.#unregisterGlobalShortcut();
      this.#lastError = undefined;
      if (this.#lastChildStatus?.lastError) {
        const { lastError: _dropped, ...rest } = this.#lastChildStatus;
        this.#lastChildStatus = rest;
      }
      await this.#stopChild();
      await this.#startInFlight?.catch(() => undefined);
      await this.#stopChild();
    }
    this.#emitStatusChanged();
    return this.getStatus();
  }

  async updatePreferences(
    patch: SkydivePreferencesPatch,
  ): Promise<SkydiveStatus> {
    const normalizedPatchShortcut =
      patch.launcherShortcut !== undefined
        ? patch.launcherShortcut.trim() === "" ||
          patch.launcherShortcut.trim().toLowerCase() === "none"
          ? "none"
          : patch.launcherShortcut.trim()
        : undefined;
    const shortcutChanged =
      normalizedPatchShortcut !== undefined &&
      normalizedPatchShortcut !== this.#prefs.launcherShortcut;

    if (patch.mode !== undefined) {
      this.#prefs.mode = patch.mode;
    }
    if (patch.modelSource !== undefined) {
      this.#prefs.modelSource = patch.modelSource;
    }
    if (patch.localModelId !== undefined) {
      const trimmed = patch.localModelId.trim();
      if (trimmed) {
        this.#prefs.localModelId = trimmed;
      } else {
        delete this.#prefs.localModelId;
      }
    }
    if (patch.speechEnabled !== undefined) {
      this.#prefs.speechEnabled = patch.speechEnabled;
    }
    if (normalizedPatchShortcut !== undefined) {
      this.#prefs.launcherShortcut = normalizedPatchShortcut;
    }
    if (patch.pointerSpeedMode !== undefined) {
      this.#prefs.pointerSpeedMode = patch.pointerSpeedMode;
    }
    if (patch.customInstructions !== undefined) {
      this.#prefs.customInstructions = patch.customInstructions
        .trim()
        .slice(0, 8_000);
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
    await this.#syncProvisionSerialized(true);
  }

  async openTrigger(): Promise<SkydiveStatus> {
    if (!this.#available) return this.getStatus();
    if (!this.#prefs.enabled) {
      await this.setEnabled(true);
    }
    if (!this.#running) {
      await this.#ensureChildStarted();
    } else if (this.#ipcSocket) {
      await this.#syncProvisionIfChanged().catch((error) => {
        this.#ctx?.log.warn("skydive.thin_host.refresh_provision_failed", {
          error: String(error),
        });
      });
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

  async clearMemory(): Promise<SkydiveStatus> {
    if (this.#running && this.#ipcSocket) {
      const res = (await this.#callRpc("session.clear_memory", {})) as
        | HostIpcStatusFromChild
        | undefined;
      if (res) this.#lastChildStatus = res;
    } else {
      for (const name of [
        "skydive.sqlite3",
        "skydive.sqlite3-wal",
        "skydive.sqlite3-shm",
        "episodic-timeline.sqlite3",
        "episodic-timeline.sqlite3-wal",
        "episodic-timeline.sqlite3-shm",
        "episodic-timeline.sqlite",
        "episodic-timeline.sqlite-wal",
        "episodic-timeline.sqlite-shm",
      ]) {
        try {
          rmSync(path.join(this.#storageDir, name), { force: true });
        } catch {
          // Best-effort offline SQLite cleanup when child is stopped.
        }
      }
    }
    this.#emitStatusChanged();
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
    action: SkydivePermissionAction = "prompt",
  ): Promise<SkydivePermissionsStatus> {
    const platform = this.#resolvedPlatform();
    const opener =
      this.#options.openExternal ?? ((url: string) => shell.openExternal(url));

    if (platform === "win32") {
      const winUrl = winPermissionSettingsUrl(permission, action);
      if (
        winUrl &&
        (action === "open_settings" ||
          action === "open_sound_settings" ||
          permission === "microphone")
      ) {
        await opener(winUrl).catch(() => {});
      }
      if (this.#running && this.#ipcSocket) {
        try {
          const perms = (await this.#callRpc(
            "permissions.query",
            {},
          )) as SkydivePermissionsStatus;
          if (perms) {
            this.#lastChildStatus = {
              ...this.#lastChildStatus,
              permissions: perms,
            };
          }
        } catch {
          // Keep current permissions snapshot if child is busy.
        }
      }
      this.#emitStatusChanged();
      return this.getStatus().permissions;
    }

    if (action === "open_sound_settings") {
      if (platform === "darwin") {
        await opener(macPermissionSettingsUrl(permission, action)).catch(
          () => {},
        );
      }
      if (this.#running && this.#ipcSocket) {
        try {
          const perms = (await this.#callRpc(
            "permissions.query",
            {},
          )) as SkydivePermissionsStatus;
          if (perms) {
            this.#lastChildStatus = {
              ...this.#lastChildStatus,
              permissions: perms,
            };
          }
        } catch {
          // Ignore transient query errors.
        }
      }
      this.#emitStatusChanged();
      return this.getStatus().permissions;
    }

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
    if (platform === "darwin") {
      await opener(macPermissionSettingsUrl(permission, action)).catch(
        () => {},
      );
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
      ...(this.#prefs.localModelId
        ? { selectedLocalModelId: this.#prefs.localModelId }
        : {}),
      speechEnabled: this.#prefs.speechEnabled,
      mode: this.#prefs.mode,
      launcherShortcut: this.#prefs.launcherShortcut,
      pointerSpeedMode: this.#prefs.pointerSpeedMode,
      customInstructions: this.#prefs.customInstructions,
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
        if (this.#isBundleAvailable(shellPaths)) {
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
    if (this.#stopped || !this.#prefs.enabled) return;
    this.#clearRestartTimer();
    const startGen = this.#startGeneration;

    const initialPaths = this.#currentBundlePaths();
    if (!existsSync(initialPaths.runtimeEntry)) {
      throw new Error(
        `Missing Skydive runtime bundle: ${initialPaths.runtimeEntry}`,
      );
    }

    await privateDirectory(this.#storageDir);
    if (
      this.#stopped ||
      !this.#prefs.enabled ||
      startGen !== this.#startGeneration
    ) {
      throw new Error("Skydive startup cancelled");
    }

    const paths = this.#currentBundlePaths();
    if (!existsSync(paths.runtimeEntry)) {
      throw new Error(`Missing Skydive runtime bundle: ${paths.runtimeEntry}`);
    }
    const { payload } = this.#resolveProvision();

    const args = [
      paths.runtimeEntry,
      "serve",
      "--provision-stdin",
      "--host-ipc",
    ];
    if (!this.#options.skipCompanionLaunch) {
      if (paths.macAppPath && existsSync(paths.macAppPath)) {
        args.push("--launch", paths.macAppPath);
      } else if (paths.winHelperPath && existsSync(paths.winHelperPath)) {
        args.push("--launch-win", paths.winHelperPath);
      }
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
        this.#lastPushedProvisionJson = undefined;
        this.#closeIpcSocket();
        this.#emitStatusChanged();
        if (this.#prefs.enabled && !this.#stopped) {
          this.#scheduleAutoRestart();
        }
      }
    });

    try {
      // Write provision payload once over private stdin (never argv/logs).
      const provisionJson = JSON.stringify(payload);
      this.#lastPushedProvisionJson = provisionJson;
      child.stdin?.on("error", () => {});
      child.stdin?.end(`${provisionJson}\n`, "utf8");

      const ready = await this.#waitForReadyLine(child);
      if (this.#child !== child || this.#stopped || !this.#prefs.enabled) {
        throw new Error("Skydive startup cancelled");
      }
      if (!ready.host_ipc_socket || !ready.host_ipc_token) {
        throw new Error(
          "Skydive runtime ready event missing host_ipc credentials",
        );
      }
      await this.#connectHostIpc(ready.host_ipc_socket, ready.host_ipc_token);
      if (this.#child !== child || this.#stopped || !this.#prefs.enabled) {
        throw new Error("Skydive startup cancelled");
      }
      this.#childStartedAt = Date.now();
      const status = (await this.#callRpc(
        "host.get_status",
        {},
      )) as HostIpcStatusFromChild;
      if (this.#child !== child || this.#stopped || !this.#prefs.enabled) {
        throw new Error("Skydive startup cancelled");
      }
      this.#lastChildStatus = status;
      // Re-sync provision before marking running in case computer.runtime or
      // disk state changed during the child startup window before Host IPC connected.
      await this.#syncProvisionSerialized(false).catch(() => undefined);
      if (this.#child !== child || this.#stopped || !this.#prefs.enabled) {
        throw new Error("Skydive startup cancelled");
      }
      this.#running = true;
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
          void this.#stopChild()
            .then(() => {
              if (this.#prefs.enabled && !this.#stopped) {
                return this.#ensureChildStarted();
              }
              return undefined;
            })
            .catch((error) => {
              this.#lastError =
                error instanceof Error ? error.message : String(error);
              this.#ctx?.log.warn("skydive.thin_host.relaunch_restart_failed", {
                error: this.#lastError,
              });
              this.#emitStatusChanged();
              if (this.#prefs.enabled && !this.#stopped) {
                this.#scheduleAutoRestart();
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
    const child = this.#child;
    const sock = this.#ipcSocket;
    this.#child = undefined;
    this.#running = false;
    this.#lastPushedProvisionJson = undefined;

    if (!child || child.exitCode !== null || child.signalCode !== null) {
      this.#closeIpcSocket();
      return;
    }

    if (sock && !sock.destroyed && child.exitCode === null) {
      await new Promise<void>((resolve) => {
        let settled = false;
        const done = () => {
          if (settled) return;
          settled = true;
          clearTimeout(timer);
          child.off("exit", done);
          resolve();
        };
        const timer = setTimeout(done, SHUTDOWN_GRACE_MS);
        child.once("exit", done);
        try {
          sock.write(
            `${JSON.stringify({ id: "rpc-shutdown", method: "host.shutdown", params: {} })}\n`,
          );
        } catch {
          done();
        }
      });
    }

    this.#closeIpcSocket();
    if (child.exitCode !== null || child.signalCode !== null) return;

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
    // Both macOS (LingerSkydive.app Carbon HotKeyManager) and Windows
    // (skydive-helper.exe RegisterHotKey) register and hot-update
    // launcherShortcut natively; skip Electron globalShortcut on both to
    // prevent self-conflicts.
    const platform = this.#resolvedPlatform();
    if (platform === "darwin" || platform === "win32") return;
    const accelerator = this.#prefs.launcherShortcut;
    if (!accelerator || accelerator === "none") return;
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

  #resolvedStateDir(): string {
    return (
      this.#options.localmodelsStateDir?.() ??
      path.join(this.#options.lingerHomeDir, "runtime", "localmodels", "state")
    );
  }

  #syncStateWatchers(): void {
    if (this.#stopped) return;
    const stateDir = this.#resolvedStateDir();
    const desiredDirs = new Set([
      stateDir,
      path.join(stateDir, "speech"),
      path.join(stateDir, "speech", "models"),
      path.join(stateDir, "speech", "run"),
      path.join(stateDir, "tts"),
      path.join(stateDir, "tts", "models"),
      path.join(stateDir, "tts", "run"),
      path.join(stateDir, "library"),
      path.join(stateDir, "library", "models"),
    ]);
    if (!existsSync(stateDir)) {
      const parentDir = path.dirname(stateDir);
      if (parentDir && parentDir !== stateDir && existsSync(parentDir)) {
        desiredDirs.add(parentDir);
      }
    }

    for (const [dir, watcher] of this.#stateWatchers) {
      if (!desiredDirs.has(dir) || !existsSync(dir)) {
        try {
          watcher.close();
        } catch {
          // Ignore close errors.
        }
        this.#stateWatchers.delete(dir);
      }
    }

    for (const dir of desiredDirs) {
      if (this.#stateWatchers.has(dir) || !existsSync(dir)) continue;
      try {
        const watcher = watch(dir, { persistent: false }, () => {
          this.#scheduleStateWatchSync();
        });
        watcher.on("error", () => {
          if (this.#stateWatchers.get(dir) === watcher) {
            this.#stateWatchers.delete(dir);
          }
          try {
            watcher.close();
          } catch {
            // Ignore close errors on failed watcher.
          }
        });
        this.#stateWatchers.set(dir, watcher);
      } catch {
        // Best-effort watch; refreshStatus() and openTrigger() still re-read on demand.
      }
    }
  }

  #scheduleStateWatchSync(): void {
    if (this.#stopped) return;
    if (this.#stateWatchDebounceTimer) {
      clearTimeout(this.#stateWatchDebounceTimer);
    }
    this.#stateWatchDebounceTimer = setTimeout(() => {
      this.#stateWatchDebounceTimer = undefined;
      if (this.#stopped) return;
      this.#syncStateWatchers();
      void this.#handleExternalStateChange();
    }, STATE_WATCH_DEBOUNCE_MS);
    this.#stateWatchDebounceTimer.unref?.();
  }

  async #handleExternalStateChange(): Promise<void> {
    if (this.#stopped) return;
    const beforeEmitted = this.#lastEmittedStatusJson;
    if (this.#running && this.#ipcSocket) {
      try {
        await this.#syncProvisionIfChanged();
      } catch (error) {
        this.#ctx?.log.warn("skydive.thin_host.refresh_provision_failed", {
          error: String(error),
        });
      }
    }
    if (this.#stopped) return;
    const nextStatus = this.getStatus();
    const nextJson = JSON.stringify(nextStatus);
    if (
      nextJson !== beforeEmitted &&
      nextJson !== this.#lastEmittedStatusJson
    ) {
      this.#emitStatusChanged(nextStatus);
    }
  }

  #closeStateWatchers(): void {
    if (this.#stateWatchDebounceTimer) {
      clearTimeout(this.#stateWatchDebounceTimer);
      this.#stateWatchDebounceTimer = undefined;
    }
    for (const watcher of this.#stateWatchers.values()) {
      try {
        watcher.close();
      } catch {
        // Ignore watcher teardown errors.
      }
    }
    this.#stateWatchers.clear();
  }

  #emitStatusChanged(precomputed?: SkydiveStatus): void {
    const next = precomputed ?? this.getStatus();
    this.#lastEmittedStatusJson = JSON.stringify(next);
    this.#ctx?.bus.emit("skydive.changed", next);
  }

  #loadPrefs(): PersistedHostPrefs {
    const defaultShortcut = this.#defaultShortcut();
    try {
      if (!existsSync(this.#prefsPath)) {
        return { ...DEFAULT_PREFS, launcherShortcut: defaultShortcut };
      }
      const parsed = JSON.parse(readFileSync(this.#prefsPath, "utf8")) as {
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
        this.#prefs = next;
        this.#savePrefs();
      }
      return next;
    } catch {
      return { ...DEFAULT_PREFS, launcherShortcut: defaultShortcut };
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
