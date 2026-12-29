import type { ChildProcess } from "node:child_process";
import { existsSync } from "node:fs";
import path from "node:path";

import { privateDirectory } from "@linger/local-installation/private-files";

import type {
  SkydiveModelRequiredEvent,
  SkydivePermissionAction,
  SkydivePermissionName,
  SkydivePermissionsStatus,
  SkydivePreferencesPatch,
  SkydiveStatus,
} from "../shared/api.js";
import type { Module, ModuleContext, StopReason } from "./modules.js";
import {
  isSkydiveBundleAvailable,
  readSkydiveBundleVersion,
  resolveSkydiveBundlePaths,
} from "./skydive/bundle-paths.js";
import {
  spawnSkydiveChild,
  stopOrphanSkydiveChild,
  stopSkydiveChild,
} from "./skydive/child-process.js";
import {
  SkydiveHostIpcClient,
  waitForSkydiveReadyLine,
  type HostIpcStatusFromChild,
} from "./skydive/ipc-client.js";
import {
  applyChildPermissionsUpdate,
  routeSkydiveIpcEvent,
} from "./skydive/ipc-events.js";
import {
  dispatchSkydivePermissionRequest,
  GlobalShortcutBridge,
} from "./skydive/os-bridge.js";
import {
  applyPreferencesPatch,
  DEFAULT_PREFS,
  defaultLauncherShortcutForPlatform,
  loadHostPrefs,
  PREFS_FILENAME,
  saveHostPrefs,
  type PersistedHostPrefs,
} from "./skydive/prefs.js";
import { SkydiveProvisionSyncQueue } from "./skydive/provision-sync.js";
import { SkydiveRestartScheduler } from "./skydive/restart-policy.js";
import { SkydiveStateWatcher } from "./skydive/state-watcher.js";
import {
  clearOfflineSkydiveMemory,
  shapeSkydiveStatus,
} from "./skydive/status-shaper.js";
import type { SkydiveHostSupervisorOptions } from "./skydive/types.js";
import { discoverByok } from "./skydive/vision-discovery.js";
import {
  resolveSkydiveProvision,
  type SkydiveHostProvisionPayload,
} from "./skydive-model-provisioner.js";
import { resolveToolsNodePath } from "./v2-runtime-helpers.js";

class SkydiveStartupCancelledError extends Error {
  constructor() {
    super("Skydive startup cancelled");
    this.name = "SkydiveStartupCancelledError";
  }
}

export { resolveSkydiveBundlePaths, type SkydiveHostSupervisorOptions };

export class SkydiveHostSupervisorModule implements Module {
  readonly name = "Skydive";
  readonly dependsOn = ["Config", "ComputerDaemon"] as const;

  readonly #options: SkydiveHostSupervisorOptions;
  readonly #prefsPath: string;
  readonly #shortcuts: GlobalShortcutBridge;
  readonly #ipc: SkydiveHostIpcClient;
  readonly #stateWatcher: SkydiveStateWatcher;
  readonly #provisionSync = new SkydiveProvisionSyncQueue();
  readonly #restarts: SkydiveRestartScheduler;

  #ctx: ModuleContext | undefined;
  #prefs: PersistedHostPrefs;
  #child: ChildProcess | undefined;
  #available = false;
  #running = false;
  #stopped = false;
  #activeBundleVersion: string | undefined;
  #lastChildStatus: HostIpcStatusFromChild | undefined;
  #lastEmittedStatusJson: string | undefined;
  #lastError: string | undefined;
  #lastPermissionPromptAt = 0;
  #lastModelPromptAt = 0;
  #childStartedAt = 0;
  #startGeneration = 0;
  #startInFlight: Promise<void> | undefined;
  #lifecycleChain: Promise<void> = Promise.resolve();
  #watchersAttached = false;
  readonly #unsubscribe: Array<() => void> = [];
  readonly #rawStatusListeners = new Set<
    (snapshot: {
      readonly running: boolean;
      readonly childPid: number | undefined;
      readonly status: HostIpcStatusFromChild | undefined;
    }) => void
  >();
  readonly #hybridEventListeners = new Set<
    (event: string, data: unknown) => void
  >();

  constructor(options: SkydiveHostSupervisorOptions) {
    this.#options = options;
    this.#prefsPath = path.join(options.userData, PREFS_FILENAME);
    this.#prefs = {
      ...DEFAULT_PREFS,
      launcherShortcut: this.#defaultShortcut(),
    };
    this.#restarts = new SkydiveRestartScheduler(options.restartBaseDelayMs);
    this.#shortcuts = new GlobalShortcutBridge({
      platform: this.#resolvedPlatform(),
      ...(options.registerShortcut
        ? { registerShortcut: options.registerShortcut }
        : {}),
      ...(options.unregisterShortcut
        ? { unregisterShortcut: options.unregisterShortcut }
        : {}),
    });
    this.#ipc = new SkydiveHostIpcClient({
      onEvent: (event, data) => this.#handleIpcEvent(event, data),
      onSocketError: (message) => {
        this.#ctx?.log.warn("skydive.thin_host.ipc_error", { error: message });
      },
    });
    this.#stateWatcher = new SkydiveStateWatcher(() => {
      if (this.#stopped) return;
      this.#stateWatcher.sync(this.#resolvedStateDir());
      void this.#handleExternalStateChange();
    });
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

  #resolvedLingerHomeDir(): string {
    return typeof this.#options.lingerHomeDir === "function"
      ? this.#options.lingerHomeDir()
      : this.#options.lingerHomeDir;
  }

  #resolvedStorageDir(): string {
    return path.join(this.#resolvedLingerHomeDir(), "skydive");
  }

  #resolvedStateDir(): string {
    return (
      this.#options.localmodelsStateDir?.() ??
      path.join(
        this.#resolvedLingerHomeDir(),
        "runtime",
        "localmodels",
        "state",
      )
    );
  }

  #isBundleAvailable(
    paths: ReturnType<typeof resolveSkydiveBundlePaths>,
  ): boolean {
    return isSkydiveBundleAvailable(paths, {
      ...(this.#options.bundleDirOverride
        ? { bundleDirOverride: this.#options.bundleDirOverride }
        : {}),
      ...(this.#options.platform ? { platform: this.#options.platform } : {}),
    });
  }

  #enqueueLifecycle<T>(fn: () => Promise<T>): Promise<T> {
    const next = this.#lifecycleChain.then(fn, fn);
    this.#lifecycleChain = next.then(
      () => undefined,
      () => undefined,
    );
    return next;
  }

  #ensureExternalWatchersAttached(): void {
    if (this.#watchersAttached || this.#stopped || !this.#ctx) return;
    this.#watchersAttached = true;
    const onExternalStateChange = () => {
      this.#stateWatcher.sync(this.#resolvedStateDir());
      void this.#handleExternalStateChange();
    };
    this.#unsubscribe.push(
      this.#ctx.bus.on("computer.runtime", onExternalStateChange),
      this.#ctx.bus.on("local-server.changed", onExternalStateChange),
    );
    this.#stateWatcher.sync(this.#resolvedStateDir());
  }

  async start(ctx: ModuleContext): Promise<void> {
    this.#ctx = ctx;
    this.#stopped = false;
    this.#stateWatcher.reopen();
    this.#prefs = loadHostPrefs(
      this.#prefsPath,
      this.#defaultShortcut(),
      (error) => ctx.log.warn("skydive.thin_host.save_prefs_failed", { error }),
    );

    const paths = this.#currentBundlePaths();
    this.#available = this.#isBundleAvailable(paths);
    this.#activeBundleVersion = this.#available
      ? readSkydiveBundleVersion(paths.bundleDir)
      : undefined;
    if (!this.#available) {
      ctx.log.info("skydive.thin_host.bundle_missing", {
        runtimeEntry: paths.runtimeEntry,
      });
      this.#emitStatusChanged();
      return;
    }

    this.#ensureExternalWatchersAttached();

    if (this.#prefs.enabled) {
      this.#registerGlobalShortcut();
      const startGen = this.#startGeneration;
      void this.#ensureChildStarted().catch((error) => {
        if (
          error instanceof SkydiveStartupCancelledError ||
          this.#isStartupCancelled(startGen)
        ) {
          return;
        }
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

  async stop(_reason: StopReason): Promise<void> {
    this.#stopped = true;
    this.#startGeneration += 1;
    this.#clearRestartTimer();
    this.#stateWatcher.close();
    this.#watchersAttached = false;
    for (const off of this.#unsubscribe.splice(0)) off();
    this.#shortcuts.unregister();
    // Terminate any in-flight starting child before queuing on #enqueueLifecycle
    // so stop() never stalls behind openTrigger() / setEnabled(true) waiting up
    // to STARTUP_TIMEOUT_MS (20s) for `ready`, while preserving graceful
    // host.shutdown for already-running children.
    if (!this.#running && this.#startInFlight) {
      await this.#stopChild();
    }
    await this.#enqueueLifecycle(async () => {
      await this.#stopChild();
      await this.#startInFlight?.catch(() => undefined);
      await this.#stopChild();
    });
  }

  getStatus(): SkydiveStatus {
    return shapeSkydiveStatus({
      available: this.#available,
      running: this.#running,
      platform: this.#resolvedPlatform(),
      defaultLauncherShortcut: this.#defaultShortcut(),
      prefs: this.#prefs,
      resolved: this.#resolveProvision(),
      child: this.#lastChildStatus,
      bundleSource: "shell",
      bundleVersion: this.#activeBundleVersion,
      hostLastError: this.#lastError,
    });
  }

  async refreshStatus(): Promise<SkydiveStatus> {
    this.#stateWatcher.sync(this.#resolvedStateDir());
    if (this.#running && this.#ipc.connected) {
      try {
        await this.#syncProvisionIfChanged();
      } catch {
        // Keep last known provision state when child is busy or reconnecting.
      }
      await this.#queryChildPermissionsBestEffort();
    }
    return this.getStatus();
  }

  async setEnabled(enabled: boolean): Promise<SkydiveStatus> {
    return await this.#enqueueLifecycle(() => this.#setEnabledLocked(enabled));
  }

  async #setEnabledLocked(enabled: boolean): Promise<SkydiveStatus> {
    if (this.#stopped) return this.getStatus();
    this.#prefs.enabled = enabled;
    this.#savePrefs();
    if (!this.#available) {
      this.#emitStatusChanged();
      return this.getStatus();
    }
    if (enabled) {
      this.#restarts.clear();
      this.#restarts.reset();
      this.#registerGlobalShortcut();
      try {
        await this.#ensureChildStarted();
      } catch (error) {
        if (error instanceof SkydiveStartupCancelledError) {
          return this.getStatus();
        }
        throw error;
      }
      await this.#ipc
        .callRpc("host.set_enabled", { enabled: true })
        .catch(() => {});
    } else {
      this.#startGeneration += 1;
      this.#clearRestartTimer();
      this.#shortcuts.unregister();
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
    const inheritedByok =
      patch.byokOverride !== undefined && patch.byokOverride !== null
        ? discoverByok(this.#resolvedStateDir())
        : undefined;
    const { shortcutChanged } = applyPreferencesPatch(this.#prefs, patch, {
      ...(inheritedByok ? { inheritedByok } : {}),
    });
    this.#savePrefs();

    if (shortcutChanged && this.#prefs.enabled) {
      this.#shortcuts.unregister();
      this.#registerGlobalShortcut();
    }

    if (this.#running) {
      await this.refreshProvision();
    }
    this.#emitStatusChanged();
    return this.getStatus();
  }

  async refreshProvision(): Promise<void> {
    if (!this.#running || !this.#ipc.connected) return;
    await this.#syncProvisionSerialized(true);
  }

  async openTrigger(): Promise<SkydiveStatus> {
    const ready = await this.#enqueueLifecycle(async () => {
      if (this.#stopped || !this.#available) return false;
      const resolved = this.#resolveProvision();
      if (resolved.modelStatus === "MODEL_NOT_CONFIGURED") {
        this.#notifyModelNotConfigured(Boolean(resolved.inventory.localVision));
        this.#emitStatusChanged();
        return false;
      }
      if (!this.#prefs.enabled) {
        await this.#setEnabledLocked(true);
      } else if (!this.#running) {
        try {
          await this.#ensureChildStarted();
        } catch (error) {
          if (error instanceof SkydiveStartupCancelledError) return false;
          throw error;
        }
      } else if (this.#ipc.connected) {
        await this.#syncProvisionIfChanged().catch((error) => {
          this.#ctx?.log.warn("skydive.thin_host.refresh_provision_failed", {
            error: String(error),
          });
        });
      }
      return !this.#stopped && this.#running && this.#ipc.connected;
    });
    if (!ready) return this.getStatus();
    await this.#callStatusRpc("session.open_launcher");
    return this.getStatus();
  }

  async hide(): Promise<SkydiveStatus> {
    if (this.#ipc.connected) await this.#callStatusRpc("session.hide");
    return this.getStatus();
  }

  async stopSession(options?: {
    readonly origin?: "skydive" | "desktop_brake";
    readonly reason?: string;
  }): Promise<SkydiveStatus> {
    if (this.#running && this.#ipc.connected) {
      const params: Record<string, unknown> = {};
      if (options?.origin) params.origin = options.origin;
      if (options?.reason) params.reason = options.reason;
      const res = (await this.#ipc.callRpc("session.stop", params)) as
        | HostIpcStatusFromChild
        | undefined;
      if (res) {
        this.#lastChildStatus = res;
        this.#notifyRawStatus();
      }
      this.#emitStatusChanged();
    }
    return this.getStatus();
  }

  rawChildStatus(): HostIpcStatusFromChild | undefined {
    return this.#lastChildStatus;
  }

  childPid(): number | undefined {
    return this.#child?.pid;
  }

  isRunning(): boolean {
    return this.#running && this.#ipc.connected;
  }

  onRawStatus(
    listener: (snapshot: {
      readonly running: boolean;
      readonly childPid: number | undefined;
      readonly status: HostIpcStatusFromChild | undefined;
    }) => void,
  ): () => void {
    this.#rawStatusListeners.add(listener);
    return () => {
      this.#rawStatusListeners.delete(listener);
    };
  }

  onHybridEvent(listener: (event: string, data: unknown) => void): () => void {
    this.#hybridEventListeners.add(listener);
    return () => {
      this.#hybridEventListeners.delete(listener);
    };
  }

  async callHybridRpc(
    method: string,
    params: Record<string, unknown>,
    timeoutMs?: number,
  ): Promise<unknown> {
    if (!this.#running || !this.#ipc.connected) {
      throw new Error("Skydive Host IPC is not connected");
    }
    return await this.#ipc.callRpc(method, params, timeoutMs);
  }

  #notifyRawStatus(): void {
    const payload = {
      running: this.#running && this.#ipc.connected,
      childPid: this.#child?.pid,
      status: this.#lastChildStatus,
    };
    for (const listener of this.#rawStatusListeners) {
      try {
        listener(payload);
      } catch (error) {
        this.#ctx?.log.warn("skydive.thin_host.raw_status_listener_failed", {
          error: error instanceof Error ? error.message : String(error),
        });
      }
    }
  }

  async #callStatusRpc(method: string): Promise<void> {
    const res = (await this.#ipc.callRpc(method, {})) as
      | HostIpcStatusFromChild
      | undefined;
    if (res) {
      this.#lastChildStatus = res;
      this.#notifyRawStatus();
    }
    this.#emitStatusChanged();
  }

  async clearMemory(): Promise<SkydiveStatus> {
    if (this.#running && this.#ipc.connected) {
      const res = (await this.#ipc.callRpc("session.clear_memory", {})) as
        | HostIpcStatusFromChild
        | undefined;
      if (res) {
        this.#lastChildStatus = res;
        this.#notifyRawStatus();
      }
    } else {
      clearOfflineSkydiveMemory(this.#resolvedStorageDir());
    }
    this.#emitStatusChanged();
    return this.getStatus();
  }

  async requestPermission(
    permission: SkydivePermissionName,
    action: SkydivePermissionAction = "prompt",
  ): Promise<SkydivePermissionsStatus> {
    const result = await dispatchSkydivePermissionRequest({
      platform: this.#resolvedPlatform(),
      permission,
      action,
      running: this.#running,
      ...(this.#options.openExternal
        ? { openExternal: this.#options.openExternal }
        : {}),
      queryChildPermissions: () => this.#queryChildPermissionsBestEffort(),
      requestChildPermission: (perm, act) =>
        this.#ipc.callRpc("permissions.request", {
          permission: perm,
          action: act,
        }) as Promise<SkydivePermissionsStatus>,
      onRpcFailed: (error) => {
        this.#ctx?.log.warn("skydive.thin_host.permission_rpc_failed", {
          permission,
          action,
          error,
        });
      },
    });
    if (result.updated && this.#lastChildStatus) {
      this.#lastChildStatus = {
        ...this.#lastChildStatus,
        permissions: result.updated,
      };
    }
    if (result.emitStatus) {
      this.#emitStatusChanged();
    }
    return result.updated ?? this.getStatus().permissions;
  }

  async #queryChildPermissionsBestEffort(): Promise<void> {
    if (!this.#running || !this.#ipc.connected) return;
    try {
      const perms = (await this.#ipc.callRpc(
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

  async #syncProvisionSerialized(force: boolean): Promise<void> {
    await this.#provisionSync.sync({
      force,
      ipc: this.#ipc,
      isStopped: () => this.#stopped,
      resolvePayload: () => this.#resolveProvision().payload,
      onUpdated: (res) => {
        this.#lastError = undefined;
        if (res) {
          this.#lastChildStatus = res;
          if (this.#running) {
            this.#notifyRawStatus();
            this.#emitStatusChanged();
          }
        }
      },
    });
  }

  async #syncProvisionIfChanged(): Promise<void> {
    if (!this.#running || !this.#ipc.connected) return;
    await this.#syncProvisionSerialized(false);
  }

  #resolveProvision(): ReturnType<typeof resolveSkydiveProvision> {
    const lingerHomeDir = this.#resolvedLingerHomeDir();
    const localmodelsStateDir = this.#options.localmodelsStateDir?.();
    const localmodelsBaseDir = this.#options.localmodelsBaseDir?.();
    return resolveSkydiveProvision({
      lingerHomeDir,
      ...(localmodelsStateDir ? { localmodelsStateDir } : {}),
      ...(localmodelsBaseDir ? { localmodelsBaseDir } : {}),
      storageDir: this.#resolvedStorageDir(),
      modelSourcePreference: this.#prefs.modelSource,
      ...(this.#prefs.localModelId
        ? { selectedLocalModelId: this.#prefs.localModelId }
        : {}),
      ...(this.#prefs.byokOverride
        ? { byokOverride: this.#prefs.byokOverride }
        : {}),
      speechEnabled: this.#prefs.speechEnabled,
      ...(this.#prefs.spokenRepliesEnabled !== undefined
        ? { spokenRepliesEnabled: this.#prefs.spokenRepliesEnabled }
        : {}),
      mode: this.#prefs.mode,
      launcherShortcut: this.#prefs.launcherShortcut,
      pointerSpeedMode: this.#prefs.pointerSpeedMode,
      customInstructions: this.#prefs.customInstructions,
    });
  }

  #currentBundlePaths(): ReturnType<typeof resolveSkydiveBundlePaths> {
    return resolveSkydiveBundlePaths({
      bundleDirOverride: this.#options.bundleDirOverride,
      isPackaged: this.#options.isPackaged,
      resourcesPath: this.#options.resourcesPath,
      mainDir: this.#options.mainDir,
      platform: this.#options.platform,
      arch: this.#options.arch,
    });
  }

  async #ensureChildStarted(): Promise<void> {
    if (this.#running && this.#child && this.#ipc.connected) return;
    if (this.#stopped) return;
    if (this.#startInFlight) return this.#startInFlight;
    const run = this.#startChildInternal().finally(() => {
      if (this.#startInFlight === run) this.#startInFlight = undefined;
    });
    this.#startInFlight = run;
    return run;
  }

  #isStartupCancelled(startGen: number): boolean {
    return (
      this.#stopped ||
      !this.#prefs.enabled ||
      startGen !== this.#startGeneration
    );
  }

  async #startChildInternal(): Promise<void> {
    if (this.#running && this.#child && this.#ipc.connected) return;
    if (this.#stopped || !this.#prefs.enabled) return;
    this.#clearRestartTimer();
    const startGen = this.#startGeneration;

    const initialPaths = this.#currentBundlePaths();
    if (!existsSync(initialPaths.runtimeEntry)) {
      throw new Error(
        `Missing Skydive runtime bundle: ${initialPaths.runtimeEntry}`,
      );
    }

    await privateDirectory(this.#resolvedStorageDir());
    if (this.#isStartupCancelled(startGen)) {
      throw new SkydiveStartupCancelledError();
    }

    const paths = this.#currentBundlePaths();
    if (!existsSync(paths.runtimeEntry)) {
      throw new Error(`Missing Skydive runtime bundle: ${paths.runtimeEntry}`);
    }
    const { payload } = this.#resolveProvision();
    const standaloneNodePath = this.#options.electronExecPath
      ? undefined
      : resolveToolsNodePath({
          home: this.#resolvedLingerHomeDir(),
          resourcesPath: this.#options.resourcesPath,
          isPackaged: this.#options.isPackaged,
          platform: this.#resolvedPlatform(),
        });
    const child = spawnSkydiveChild({
      paths,
      ...(standaloneNodePath ? { nodeExecPath: standaloneNodePath } : {}),
      ...(this.#options.electronExecPath
        ? { electronExecPath: this.#options.electronExecPath }
        : {}),
      ...(this.#options.hostAppPath
        ? { hostAppPath: this.#options.hostAppPath }
        : {}),
      ...(this.#options.skipCompanionLaunch !== undefined
        ? { skipCompanionLaunch: this.#options.skipCompanionLaunch }
        : {}),
      log: this.#ctx?.log,
      onExit: (exitedChild, code, signal) => {
        const wasActiveChild = this.#child === exitedChild;
        const wasRunning = this.#running;
        const startedAt = this.#childStartedAt;
        this.#ctx?.log.info("skydive.thin_host.child_exited", {
          code: code ?? undefined,
          signal: signal ?? undefined,
        });
        if (wasActiveChild) {
          this.#child = undefined;
          this.#running = false;
          this.#childStartedAt = 0;
          this.#provisionSync.resetLastPushed();
          this.#ipc.close();
          if (wasRunning) {
            this.#restarts.noteHealthyUptime(startedAt);
          }
          this.#notifyRawStatus();
          this.#emitStatusChanged();
          // Only schedule an automatic restart from onExit if the child had
          // already reached ready; startup crashes are handled by the caller
          // without double-incrementing #restartAttempts.
          if (wasRunning && this.#prefs.enabled && !this.#stopped) {
            this.#scheduleAutoRestart();
          }
        }
      },
    });
    this.#child = child;
    this.#lastError = undefined;

    try {
      // Write provision payload once over private stdin (never argv/logs).
      const provisionJson = JSON.stringify(payload);
      this.#provisionSync.resetLastPushed(provisionJson);
      child.stdin?.on("error", () => {});
      child.stdin?.end(`${provisionJson}\n`, "utf8");

      const ready = await waitForSkydiveReadyLine(child);
      if (this.#isStartupCancelled(startGen)) {
        throw new SkydiveStartupCancelledError();
      }
      if (!ready.host_ipc_socket || !ready.host_ipc_token) {
        throw new Error(
          "Skydive runtime ready event missing host_ipc credentials",
        );
      }
      await this.#ipc.connect(ready.host_ipc_socket, ready.host_ipc_token);
      if (this.#isStartupCancelled(startGen)) {
        throw new SkydiveStartupCancelledError();
      }
      this.#childStartedAt = Date.now();
      const status = (await this.#ipc.callRpc(
        "host.get_status",
        {},
      )) as HostIpcStatusFromChild;
      if (this.#isStartupCancelled(startGen)) {
        throw new SkydiveStartupCancelledError();
      }
      this.#lastChildStatus = status;
      // Re-sync provision before marking running in case computer.runtime or
      // disk state changed during the child startup window before Host IPC connected.
      await this.#syncProvisionSerialized(false).catch(() => undefined);
      if (this.#isStartupCancelled(startGen)) {
        throw new SkydiveStartupCancelledError();
      }
      this.#running = true;
      if (this.#lastChildStatus?.state === "visible") {
        this.#guardVisibleWithoutModel();
      }
      this.#notifyRawStatus();
      this.#emitStatusChanged();
    } catch (error) {
      if (this.#child === child) {
        await this.#stopChild();
      } else {
        await stopOrphanSkydiveChild(child);
      }
      if (this.#isStartupCancelled(startGen)) {
        throw new SkydiveStartupCancelledError();
      }
      throw error;
    }
  }

  #clearRestartTimer(): void {
    this.#restarts.clear();
  }

  #scheduleAutoRestart(): void {
    const scheduledGen = this.#startGeneration;
    const isStillActive = () =>
      !this.#stopped &&
      this.#prefs.enabled &&
      this.#available &&
      scheduledGen === this.#startGeneration;
    this.#restarts.schedule({
      canRun: isStillActive,
      onScheduled: (attempt, delayMs) => {
        this.#ctx?.log.info("skydive.thin_host.restart_scheduled", {
          attempt,
          delayMs,
        });
      },
      onFire: (attempt) => {
        void this.#ensureChildStarted().catch((error) => {
          if (error instanceof SkydiveStartupCancelledError || !isStillActive())
            return;
          this.#lastError =
            error instanceof Error ? error.message : String(error);
          this.#ctx?.log.warn("skydive.thin_host.restart_failed", {
            attempt,
            error: this.#lastError,
          });
          this.#emitStatusChanged();
          this.#scheduleAutoRestart();
        });
      },
    });
  }

  #handleIpcEvent(event: string, data: unknown): void {
    routeSkydiveIpcEvent(event, data, {
      log: this.#ctx?.log,
      hasRelaunchHost: Boolean(this.#options.relaunchHost),
      relaunchHost: () => this.#options.relaunchHost?.(),
      onStatusChanged: (status) => {
        this.#lastChildStatus = status;
        if (status.state === "visible") {
          this.#guardVisibleWithoutModel();
        }
        this.#notifyRawStatus();
        this.#emitStatusChanged();
      },
      onHybridEvent: (evt, payload) => {
        for (const listener of this.#hybridEventListeners) {
          try {
            listener(evt, payload);
          } catch (error) {
            this.#ctx?.log.warn(
              "skydive.thin_host.hybrid_event_listener_failed",
              {
                event: evt,
                error: error instanceof Error ? error.message : String(error),
              },
            );
          }
        }
      },
      onRelaunchRequested: () => {
        const relaunchGen = this.#startGeneration;
        void this.#enqueueLifecycle(async () => {
          if (this.#isStartupCancelled(relaunchGen)) return;
          await this.#stopChild();
          if (this.#isStartupCancelled(relaunchGen)) return;
          await this.#ensureChildStarted();
        }).catch((error) => {
          if (
            error instanceof SkydiveStartupCancelledError ||
            this.#isStartupCancelled(relaunchGen)
          ) {
            return;
          }
          this.#lastError =
            error instanceof Error ? error.message : String(error);
          this.#ctx?.log.warn("skydive.thin_host.relaunch_restart_failed", {
            error: this.#lastError,
          });
          this.#emitStatusChanged();
          this.#scheduleAutoRestart();
        });
      },
      onPermissionBlocked: (permissions, prompt) => {
        this.#lastChildStatus = applyChildPermissionsUpdate(
          this.#lastChildStatus,
          permissions,
        );
        const now = Date.now();
        if (prompt && now - this.#lastPermissionPromptAt > 5_000) {
          this.#lastPermissionPromptAt = now;
          void this.requestPermission(prompt.permission, prompt.action).catch(
            () => {},
          );
        }
        this.#emitStatusChanged();
      },
    });
  }

  #guardVisibleWithoutModel(): void {
    if (this.#stopped || !this.#prefs.enabled) return;
    const resolved = this.#resolveProvision();
    if (resolved.modelStatus !== "MODEL_NOT_CONFIGURED") return;
    if (this.#ipc.connected) {
      void this.#callStatusRpc("session.hide").catch(() => undefined);
    }
    this.#notifyModelNotConfigured(Boolean(resolved.inventory.localVision));
  }

  #notifyModelNotConfigured(localVisionInstalled: boolean): void {
    if (this.#stopped) return;
    const now = Date.now();
    if (now - this.#lastModelPromptAt < 1_500) return;
    this.#lastModelPromptAt = now;
    const event: SkydiveModelRequiredEvent = { localVisionInstalled };
    this.#ctx?.log.info("skydive.thin_host.open_blocked_model_not_configured", {
      localVisionInstalled,
    });
    this.#ctx?.bus.emit("skydive.model_required", event);
    if (this.#options.onModelNotConfigured) {
      void Promise.resolve(this.#options.onModelNotConfigured(event)).catch(
        (error) => {
          this.#ctx?.log.warn(
            "skydive.thin_host.model_required_handler_failed",
            { error: String(error) },
          );
        },
      );
    }
  }

  async #stopChild(): Promise<void> {
    const child = this.#child;
    this.#child = undefined;
    this.#running = false;
    this.#childStartedAt = 0;
    this.#provisionSync.resetLastPushed();
    this.#notifyRawStatus();
    await stopSkydiveChild(child, this.#ipc);
  }

  #registerGlobalShortcut(): void {
    this.#shortcuts.register(
      this.#prefs.launcherShortcut,
      () => {
        void this.openTrigger().catch((error) => {
          this.#ctx?.log.warn("skydive.thin_host.shortcut_trigger_failed", {
            error: String(error),
          });
        });
      },
      (error) => {
        this.#ctx?.log.warn("skydive.thin_host.shortcut_register_failed", {
          accelerator: this.#prefs.launcherShortcut,
          error,
        });
      },
    );
  }

  async #handleExternalStateChange(): Promise<void> {
    if (this.#stopped) return;
    const beforeEmitted = this.#lastEmittedStatusJson;
    if (this.#running && this.#ipc.connected) {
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

  #emitStatusChanged(precomputed?: SkydiveStatus): void {
    const next = precomputed ?? this.getStatus();
    this.#lastEmittedStatusJson = JSON.stringify(next);
    this.#ctx?.bus.emit("skydive.changed", next);
  }

  #savePrefs(): void {
    saveHostPrefs(this.#prefsPath, this.#prefs, (error) => {
      this.#ctx?.log.warn("skydive.thin_host.save_prefs_failed", { error });
    });
  }
}

export type { SkydiveHostProvisionPayload };
