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
import type { ComputerDaemonModule } from "./computer-daemon.js";
import { SkydiveInputGuard } from "./skydive/input-guard.js";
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
import { shapeSkydiveStatus } from "./skydive/status-shaper.js";
import {
  applyChildPermissionsUpdate,
  extractPermissionBlockedUpdate,
  type SkydiveHostSupervisorOptions,
} from "./skydive/types.js";
import { discoverByok } from "./skydive/vision-discovery.js";
import { resolveSkydiveProvision } from "./skydive-model-provisioner.js";

import { resolveToolsNodePath } from "./v2-runtime-helpers.js";

class SkydiveStartupCancelledError extends Error {
  constructor() {
    super("Skydive startup cancelled");
    this.name = "SkydiveStartupCancelledError";
  }
}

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

  #input: SkydiveInputGuard | undefined;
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
  #prefsSaveChain: Promise<void> = Promise.resolve();
  #watchersAttached = false;
  readonly #unsubscribe: Array<() => void> = [];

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
      onClose: () => {
        // A disconnected child has no way to arbitrate physical input.
        if (this.#child) void stopOrphanSkydiveChild(this.#child);
      },
      onSocketError: (message) => {
        this.#ctx?.log.warn("skydive.thin_host.ipc_error", { error: message });
      },
    });
    this.#stateWatcher = new SkydiveStateWatcher(
      () => void this.#handleExternalStateChange(),
    );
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
    const onExternalStateChange = () => void this.#handleExternalStateChange();
    this.#unsubscribe.push(
      this.#ctx.bus.on("runtime.activity", () => this.#input?.syncActivity()),
      this.#ctx.bus.on("runtime.state", (state) => {
        if (state === "ready") this.#input?.daemonReady();
      }),
      this.#ctx.bus.on("computer.runtime", onExternalStateChange),
      this.#ctx.bus.on("local-server.changed", onExternalStateChange),
    );
    this.#stateWatcher.sync(this.#resolvedStateDir());
  }

  async start(ctx: ModuleContext): Promise<void> {
    this.#ctx = ctx;
    this.#stopped = false;
    this.#lastEmittedStatusJson = undefined;
    this.#stateWatcher.reopen();
    this.#prefs = await loadHostPrefs(
      this.#prefsPath,
      this.#defaultShortcut(),
      (error) => ctx.log.warn("skydive.thin_host.save_prefs_failed", { error }),
    );

    const paths = resolveSkydiveBundlePaths(this.#options);
    this.#available = isSkydiveBundleAvailable(paths, this.#options);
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
        await this.#syncProvisionSerialized(false);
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
    await this.#savePrefs();
    if (!this.#available) {
      return this.#emitStatusChanged();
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
    return this.#emitStatusChanged();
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
    await this.#savePrefs();

    if (shortcutChanged && this.#prefs.enabled) {
      this.#shortcuts.unregister();
      this.#registerGlobalShortcut();
    }

    if (this.#running) await this.#syncProvisionSerialized(true);
    return this.#emitStatusChanged();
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
        await this.#syncProvisionSerialized(false).catch((error) => {
          this.#ctx?.log.warn("skydive.thin_host.refresh_provision_failed", {
            error: String(error),
          });
        });
      }
      return !this.#stopped && this.#running && this.#ipc.connected;
    });
    if (!ready) return this.getStatus();
    return this.#callStatusRpc("session.open_launcher");
  }

  async hide(): Promise<SkydiveStatus> {
    return this.#callStatusRpc("session.hide");
  }

  async stopSession(): Promise<SkydiveStatus> {
    const child = this.#child;
    try {
      return await this.#callStatusRpc("session.stop");
    } catch (error) {
      if (child === this.#child) await stopOrphanSkydiveChild(child);
      throw error;
    }
  }

  async #callStatusRpc(method: string): Promise<SkydiveStatus> {
    if (!this.#ipc.connected) return this.getStatus();
    const res = (await this.#ipc.callRpc(method, {})) as
      | HostIpcStatusFromChild
      | undefined;
    if (res) this.#lastChildStatus = res;
    return this.#emitStatusChanged();
  }

  async clearMemory(): Promise<SkydiveStatus> {
    // The engine owns the database and can clear history without erasing settings.
    if (!this.#running || !this.#ipc.connected)
      throw new Error("Skydive must be running to clear memory");
    return this.#callStatusRpc("session.clear_memory");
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
            this.#emitStatusChanged();
          }
        }
      },
    });
  }

  #resolveProvision(): ReturnType<typeof resolveSkydiveProvision> {
    const lingerHomeDir = this.#resolvedLingerHomeDir();

    const localmodelsBaseDir = this.#options.localmodelsBaseDir?.();
    return resolveSkydiveProvision({
      lingerHomeDir,
      localmodelsStateDir: this.#resolvedStateDir(),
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

    await privateDirectory(this.#resolvedStorageDir());
    if (this.#isStartupCancelled(startGen)) {
      throw new SkydiveStartupCancelledError();
    }

    const paths = resolveSkydiveBundlePaths(this.#options);
    if (!existsSync(paths.runtimeEntry)) {
      throw new Error(`Missing Skydive runtime bundle: ${paths.runtimeEntry}`);
    }
    const { payload } = this.#resolveProvision();
    const {
      electronExecPath,
      hostAppPath,
      skipCompanionLaunch,
      isPackaged,
      resourcesPath,
    } = this.#options;
    const nodeExecPath = electronExecPath
      ? undefined
      : resolveToolsNodePath({
          home: this.#resolvedLingerHomeDir(),
          resourcesPath,
          isPackaged,
          platform: this.#resolvedPlatform(),
        });
    const child = spawnSkydiveChild({
      paths,
      nodeExecPath,
      electronExecPath,
      hostAppPath,
      skipCompanionLaunch,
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
          this.#closeInput();
          this.#ipc.close();
          if (wasRunning) {
            this.#restarts.noteHealthyUptime(startedAt);
          }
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
      if (this.#ctx && (status.hostIpcProtocolVersion ?? 1) >= 2) {
        this.#input = new SkydiveInputGuard(
          this.#ctx.get<ComputerDaemonModule>("ComputerDaemon"),
          this.#ipc,
          (method) =>
            this.#ctx?.log.warn("skydive.input_control_failed", { method }),
          () =>
            void this.stopSession().catch(() =>
              this.#ctx?.log.warn("skydive.stop_failed"),
            ),
        );
        this.#input.update(status);
      }
      // Re-sync provision before marking running in case computer.runtime or
      // disk state changed during the child startup window before Host IPC connected.
      await this.#syncProvisionSerialized(false).catch(() => undefined);
      if (this.#isStartupCancelled(startGen)) {
        throw new SkydiveStartupCancelledError();
      }
      this.#running = true;
      this.#publishChildStatus();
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
    if (
      event === "event.global_brake" ||
      event === "event.request_foreground_lease"
    ) {
      void this.#input?.handle(event, data);
      return;
    }
    if (event === "event.status_changed" && data && typeof data === "object") {
      this.#lastChildStatus = data as HostIpcStatusFromChild;
      this.#publishChildStatus();
      return;
    }
    if (event === "event.relaunch_requested") {
      if (this.#options.relaunchHost) return this.#options.relaunchHost();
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
      return;
    }
    if (event === "event.permission_blocked" && data) {
      const { permissions, promptPermission, promptAction } =
        extractPermissionBlockedUpdate(data);
      this.#lastChildStatus = applyChildPermissionsUpdate(
        this.#lastChildStatus,
        permissions,
      );
      const now = Date.now();
      if (promptPermission && now - this.#lastPermissionPromptAt > 5_000) {
        this.#lastPermissionPromptAt = now;
        void this.requestPermission(promptPermission, promptAction).catch(
          () => {},
        );
      }
      this.#emitStatusChanged();
    }
  }

  #publishChildStatus(): void {
    const status = this.getStatus();
    if (
      !this.#stopped &&
      status.enabled &&
      this.#lastChildStatus?.state === "visible" &&
      status.modelStatus === "MODEL_NOT_CONFIGURED"
    ) {
      void this.hide().catch(() => undefined);
      this.#notifyModelNotConfigured(status.localVisionAvailable);
    }
    this.#emitStatusChanged(status);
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

  #closeInput(): void {
    this.#input?.close();
    this.#input = undefined;
  }

  async #stopChild(): Promise<void> {
    const child = this.#child;
    this.#child = undefined;
    this.#running = false;
    this.#childStartedAt = 0;
    this.#provisionSync.resetLastPushed();
    try {
      await stopSkydiveChild(child, this.#ipc);
    } finally {
      this.#closeInput();
    }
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
    this.#stateWatcher.sync(this.#resolvedStateDir());
    if (this.#running && this.#ipc.connected) {
      try {
        await this.#syncProvisionSerialized(false);
      } catch (error) {
        this.#ctx?.log.warn("skydive.thin_host.refresh_provision_failed", {
          error: String(error),
        });
      }
    }
    if (this.#stopped) return;
    this.#emitStatusChanged();
  }

  #emitStatusChanged(next = this.getStatus()): SkydiveStatus {
    if (this.#lastChildStatus) this.#input?.update(this.#lastChildStatus);
    const json = JSON.stringify(next);
    if (json !== this.#lastEmittedStatusJson) {
      this.#lastEmittedStatusJson = json;
      this.#ctx?.bus.emit("skydive.changed", next);
    }
    return next;
  }

  #savePrefs(): Promise<void> {
    const snapshot: PersistedHostPrefs = {
      ...this.#prefs,
      ...(this.#prefs.byokOverride
        ? { byokOverride: { ...this.#prefs.byokOverride } }
        : {}),
    };
    const next = this.#prefsSaveChain.then(() =>
      saveHostPrefs(this.#prefsPath, snapshot, (error) => {
        this.#ctx?.log.warn("skydive.thin_host.save_prefs_failed", { error });
      }),
    );
    this.#prefsSaveChain = next.then(
      () => undefined,
      () => undefined,
    );
    return next;
  }
}
