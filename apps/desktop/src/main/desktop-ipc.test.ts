import { createHash, generateKeyPairSync, sign } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";

import { afterEach, describe, expect, it, vi } from "vitest";

import {
  IPC,
  type DesktopChangelogFeed,
  type DesktopSettings,
} from "../shared/api.js";
import { BundleStoreModule } from "./bundle-store.js";
import {
  BundleUpdaterModule,
  type BundleUpdaterState,
} from "./bundle-updater.js";
import type { ChangelogReader } from "./changelog.js";
import type { DesktopConfig } from "./config.js";
import type { ReleaseOrchestratorModule } from "./release-orchestrator.js";
import type { SetupTelemetryHost } from "./setup-telemetry.js";
import { compareVersions, type AppManifestV3 } from "./update-manifest.js";
import { handleCompatibleManifestShellState } from "./update-state.js";
import { UpdaterModule, type UpdateState } from "./updater.js";
import { WINDOWS_APPLY_RESULT_FILE } from "./windows-apply-recovery.js";

const handlers = vi.hoisted(
  () => new Map<string, (event: unknown, ...args: unknown[]) => unknown>(),
);
const listeners = vi.hoisted(
  () => new Map<string, Set<(event: unknown, ...args: unknown[]) => void>>(),
);
const focusApp = vi.hoisted(() => vi.fn());
vi.mock("electron", () => ({
  app: { focus: focusApp },
  ipcMain: {
    handle: (
      channel: string,
      handler: (event: unknown, ...args: unknown[]) => unknown,
    ) => handlers.set(channel, handler),
    removeHandler: (channel: string) => handlers.delete(channel),
    on: (
      channel: string,
      listener: (event: unknown, ...args: unknown[]) => void,
    ) => {
      let set = listeners.get(channel);
      if (!set) {
        set = new Set();
        listeners.set(channel, set);
      }
      set.add(listener);
    },
    off: (
      channel: string,
      listener: (event: unknown, ...args: unknown[]) => void,
    ) => {
      listeners.get(channel)?.delete(listener);
    },
  },
}));

const { DesktopIpcModule } = await import("./desktop-ipc.js");
const { LanguageModule } = await import("./language.js");
const { EventBus } = await import("./modules.js");
const { stubModule, testHost } = await import("./test-support.js");

const SERVER = "http://localhost:3000";
const PASSWORD = "a-private-password";

type OrchestratorState = ReturnType<ReleaseOrchestratorModule["state"]>;

const fixture = async (
  localServer: {
    ownsWindow?: () => Promise<boolean>;
    servesWindow?: () => Promise<boolean>;
    signInWithAccount?: () => Promise<void>;
    syncAccountEmail?: () => Promise<void>;
    syncAccountPassword?: (password: string) => Promise<void>;
  } = {},
  options: {
    config?: Partial<DesktopConfig>;
    withV2Updaters?: boolean;
    changelog?: ChangelogReader;
    setupTelemetry?: SetupTelemetryHost;
    shellVersion?: string;
    isLocalMode?: () => Promise<boolean> | boolean;
    bundleCurrentVersion?: string;
    withIMessage?: boolean;
    withSkydive?: boolean;
  } = {},
) => {
  const withIMessage = options.withIMessage ?? false;
  const withSkydive = options.withSkydive ?? false;
  const permissionCalls: string[] = [];
  const permissions = {
    permissions: {
      prompt: vi.fn(async (id: string) => {
        permissionCalls.push(`prompt:${id}`);
        return [];
      }),
      openSettings: vi.fn(async (id: string) => {
        permissionCalls.push(`open_settings:${id}`);
        return [];
      }),
    },
    openExternal: vi.fn(async (url: string) => {
      permissionCalls.push(`external:${url}`);
    }),
    relaunch: vi.fn(() => {
      permissionCalls.push("relaunch");
    }),
  };
  const local = {
    ...stubModule("LocalServer"),
    ownsWindow: vi.fn(localServer.ownsWindow ?? (async () => true)),
    servesWindow: vi.fn(localServer.servesWindow ?? (async () => true)),
    signInWithAccount: vi.fn(localServer.signInWithAccount ?? (async () => {})),
    syncAccountEmail: vi.fn(localServer.syncAccountEmail ?? (async () => {})),
    syncAccountPassword: vi.fn(
      localServer.syncAccountPassword ?? (async () => {}),
    ),
  };
  let updateState: UpdateState = { kind: "idle" };
  let shellProgress:
    | { version: string; bytesDownloaded: number; bytesTotal: number }
    | undefined;
  const updater = {
    ...stubModule("Updater"),
    state: () => updateState,
    downloadProgress: () => shellProgress,
    install: vi.fn(async () => {}),
    check: vi.fn(async () => {}),
  };
  let bundleState: BundleUpdaterState = { kind: "idle" };
  let bundleLastCheckSucceeded = false;
  let bundleManagesUpdates = false;
  const bundleUpdater = {
    ...stubModule("BundleUpdater"),
    state: () => bundleState,
    lastCheckSucceeded: () => bundleLastCheckSucceeded,
    shouldManageUpdates: () => bundleManagesUpdates,
    check: vi.fn(async () => {}),
  };
  const bundleStore = {
    ...stubModule("BundleStore"),
    readCurrent: vi.fn(async () =>
      options.bundleCurrentVersion
        ? {
            schema: 1 as const,
            appVersion: options.bundleCurrentVersion,
            releaseFile: `releases/${options.bundleCurrentVersion}/release.json`,
            committedAt: "2026-12-25T00:00:00Z",
          }
        : undefined,
    ),
  };
  let orchestratorState: OrchestratorState = { kind: "idle" };
  let completedUpdate:
    | { readonly version: string; readonly fromVersion?: string }
    | undefined;
  const orchestrator = {
    ...stubModule("ReleaseOrchestrator"),
    state: () => orchestratorState,
    applyStaged: vi.fn(async () => {}),
    rollbackNotice: () => undefined,
    dismissRollbackNotice: vi.fn(),
    completedUpdate: () => completedUpdate,
    dismissCompletedUpdate: vi.fn((version?: string) => {
      if (!completedUpdate) return;
      if (version && completedUpdate.version !== version) return;
      completedUpdate = undefined;
    }),
    waitForStaging: vi.fn(async () => {}),
  };
  const diagnostics = {
    ...stubModule("Diagnostics"),
    save: vi.fn(async () => "/Users/me/Downloads/linger-diagnostics.zip"),
  };
  let alwaysOn = false;
  const power = {
    ...stubModule("PowerGuard"),
    closedLid: undefined as DesktopSettings["closedLid"],
    alwaysOn: () => alwaysOn,
    active: () => alwaysOn,
    setAlwaysOn: vi.fn((on: boolean) => {
      alwaysOn = on;
      bus.emit("power.changed");
    }),
  };
  const daemon = {
    ...stubModule("ComputerDaemon"),
    connection: () => "online",
    state: () => "ready",
    running: () => 0,
  };
  const driverUpdater = {
    capabilities: vi.fn(() => ({
      platform: "win32" as const,
      nvidiaApp: "nvidia_app" as const,
      directInstallSupported: false,
    })),
    openNvidiaApp: vi.fn(async () => ({ ok: true as const })),
    openOfficialDownload: vi.fn(async () => ({ ok: true as const })),
    openGuide: vi.fn(async () => ({ ok: true as const })),
    installState: vi.fn(() => ({ phase: "idle" as const })),
    startInstall: vi.fn(async () => ({
      ok: false as const,
      reason: "unsupported" as const,
    })),
    clearInstallState: vi.fn(),
  };
  const localModelsStorage = {
    openFolder: vi.fn(async () => ({ ok: true as const })),
    revealPath: vi.fn(async () => ({ ok: true as const })),
    pickDirectory: vi.fn(async () => ({
      ok: true as const,
      path: "/Users/alice/Models",
    })),
    pickModelFile: vi.fn(async () => ({
      ok: true as const,
      path: "/Users/alice/Models/qwen.gguf",
    })),
  };
  const artifactFiles = {
    openWithDefaultApp: vi.fn(async () => ({
      ok: true as const,
      path: "/tmp/artifact-files/v-1/report.xlsx",
      cached: false,
    })),
    downloadFile: vi.fn(async () => ({
      ok: true as const,
      path: "/tmp/downloads/report.xlsx",
      sizeBytes: 128,
    })),
    revealInFolder: vi.fn(async () => ({
      ok: true as const,
      path: "/tmp/downloads/report.xlsx",
      redownloaded: false,
    })),
    dispose: vi.fn(),
  };
  const artifactFolders = {
    openFolder: vi.fn(async () => ({
      ok: true as const,
      path: "/tmp/artifact-folders/group_1/docs",
    })),
    downloadZip: vi.fn(async () => ({
      ok: true as const,
      path: "/tmp/downloads/docs.zip",
    })),
    revealZip: vi.fn(async () => ({
      ok: true as const,
      path: "/tmp/downloads/docs.zip",
      redownloaded: false,
    })),
    dispose: vi.fn(),
  };
  const piPrewarmer = {
    prewarm: vi.fn(),
  };
  const send = vi.fn();
  const mainFrame = { origin: SERVER };
  const webContentsListeners = new Map<
    string,
    Set<(...args: unknown[]) => void>
  >();
  let webContentsUrl = `${SERVER}/t/t1/rooms/r1`;
  let webContentsDestroyed = false;
  let webContentsLoading = false;
  const webContents = {
    send,
    mainFrame,
    getURL: () => webContentsUrl,
    isDestroyed: () => webContentsDestroyed,
    isLoading: () => webContentsLoading,
    on: (event: string, listener: (...args: unknown[]) => void) => {
      let set = webContentsListeners.get(event);
      if (!set) {
        set = new Set();
        webContentsListeners.set(event, set);
      }
      set.add(listener);
    },
    off: (event: string, listener: (...args: unknown[]) => void) => {
      webContentsListeners.get(event)?.delete(listener);
    },
  };
  const emitWebContentsEvent = (event: string, ...args: unknown[]) => {
    for (const listener of [...(webContentsListeners.get(event) ?? [])]) {
      listener(...args);
    }
  };
  let mainWindow: { isDestroyed: () => boolean } | undefined = {
    isDestroyed: () => false,
  };
  const windows = {
    ...stubModule("WindowManager"),
    window: () => mainWindow,
    webContents: () => webContents,
    show: vi.fn(),
  };
  const imessage = {
    ...stubModule("IMessage"),
    refresh: vi.fn(async () => ({ enabled: false })),
    set: vi.fn(() => ({ ok: true })),
    act: vi.fn(async () => ({ enabled: false })),
  };
  const skydiveStatusSample = {
    available: true,
    enabled: true,
    running: true,
    companionConnected: true,
    platform: "darwin" as const,
    state: "idle" as const,
    mode: "drive" as const,
    modelSource: "byok" as const,
    modelStatus: "ready" as const,
    byokAvailable: true,
    localVisionAvailable: false,
    speechEnabled: true,
    speechReady: true,
    speechInstalled: true,
    sileroVadReady: true,
    launcherShortcut: "CommandOrControl+Shift+Space",
    defaultLauncherShortcut: "CommandOrControl+Shift+Space",
    pointerSpeedMode: "balanced" as const,
    customInstructions: "",
    permissions: {
      screen_recording: "granted" as const,
      accessibility: "granted" as const,
      microphone: "not_determined" as const,
      relaunch_required: false,
    },
  };
  const skydive = {
    ...stubModule("Skydive"),
    getStatus: vi.fn(() => skydiveStatusSample),
    refreshStatus: vi.fn(async () => skydiveStatusSample),
    setEnabled: vi.fn(async () => skydiveStatusSample),
    updatePreferences: vi.fn(async () => skydiveStatusSample),
    requestPermission: vi.fn(async () => ({
      screen_recording: "granted" as const,
      accessibility: "granted" as const,
      microphone: "granted" as const,
      relaunch_required: false,
    })),
    openTrigger: vi.fn(async () => skydiveStatusSample),
    hide: vi.fn(async () => skydiveStatusSample),
    stopSession: vi.fn(async () => skydiveStatusSample),
    clearMemory: vi.fn(async () => skydiveStatusSample),
  };
  const desktopIpc = new DesktopIpcModule({
    defaultDisplayName: "Desk",
    ...(options.shellVersion ? { shellVersion: options.shellVersion } : {}),
    ...(options.isLocalMode ? { isLocalMode: options.isLocalMode } : {}),
    permissions,
    driverUpdater,
    localModelsStorage,
    artifactFiles,
    artifactFolders,
    piPrewarmer,
    ...(options.changelog ? { changelog: options.changelog } : {}),
    ...(options.setupTelemetry
      ? { setupTelemetry: options.setupTelemetry }
      : {}),
    imessage: withIMessage,
    skydive: withSkydive,
  });
  const bus = new EventBus();
  const language = new LanguageModule({ systemLanguages: () => ["en-US"] });
  const host = testHost(
    [
      stubModule("Config"),
      language,
      stubModule("Enrollment"),
      power as never,
      daemon as never,
      diagnostics as never,
      windows as never,
      stubModule("WorkspaceGrants"),
      updater as never,
      ...(options.withV2Updaters || options.bundleCurrentVersion
        ? [bundleStore as never, bundleUpdater as never, orchestrator as never]
        : []),
      local as never,
      ...(withIMessage ? [imessage as never] : []),
      ...(withSkydive ? [skydive as never] : []),
      desktopIpc,
    ],
    { serverUrl: SERVER, ...options.config },
    bus,
  );
  await host.start();
  const invoke = (channel: string, origin = SERVER, ...args: unknown[]) =>
    handlers.get(channel)!(
      {
        sender: webContents,
        senderFrame: origin === SERVER ? mainFrame : { origin },
      },
      ...args,
    );
  const invokeSubframe = (
    channel: string,
    origin = SERVER,
    ...args: unknown[]
  ) =>
    handlers.get(channel)!(
      {
        sender: webContents,
        senderFrame: { origin },
      },
      ...args,
    );
  const invokeOtherSender = (
    channel: string,
    origin = SERVER,
    ...args: unknown[]
  ) =>
    handlers.get(channel)!(
      {
        sender: { send: vi.fn(), mainFrame },
        senderFrame: origin === SERVER ? mainFrame : { origin },
      },
      ...args,
    );
  const setUpdate = (state: UpdateState) => {
    updateState = state;
    if (state.kind !== "downloading") shellProgress = undefined;
    bus.emit("update.changed", state.kind);
  };
  const setShellProgress = (progress: {
    version: string;
    bytesDownloaded: number;
    bytesTotal: number;
  }) => {
    shellProgress = progress;
    bus.emit("update.progress");
  };
  const setBundleUpdate = (state: BundleUpdaterState, succeeded?: boolean) => {
    bundleState = state;
    if (succeeded !== undefined) bundleLastCheckSucceeded = succeeded;
    bus.emit("bundle.update_changed", state.kind);
  };
  const setOrchestrator = (state: OrchestratorState) => {
    orchestratorState = state;
    bus.emit("bundle.update_changed", state.kind);
  };
  const setCompletedUpdate = (
    next:
      | { readonly version: string; readonly fromVersion?: string }
      | undefined,
  ) => {
    completedUpdate = next;
  };
  const setBundleManagesUpdates = (managed: boolean) => {
    bundleManagesUpdates = managed;
  };
  const sendIpc = (
    channel: string,
    origin = SERVER,
    isMainFrame = true,
    ...args: unknown[]
  ) => {
    for (const listener of [...(listeners.get(channel) ?? [])]) {
      listener(
        {
          sender: webContents,
          senderFrame:
            isMainFrame && origin === SERVER ? mainFrame : { origin },
        },
        ...args,
      );
    }
  };
  const setWebContentsState = (next: {
    url?: string;
    destroyed?: boolean;
    loading?: boolean;
  }) => {
    if (next.url !== undefined) webContentsUrl = next.url;
    if (next.destroyed !== undefined) webContentsDestroyed = next.destroyed;
    if (next.loading !== undefined) webContentsLoading = next.loading;
  };
  return {
    host,
    desktopIpc,
    bus,
    diagnostics,
    driverUpdater,
    localModelsStorage,
    artifactFiles,
    artifactFolders,
    piPrewarmer,
    permissionCalls,
    permissions,
    imessage,
    skydive,
    language,
    local,
    power,
    updater,
    bundleUpdater,
    orchestrator,
    send,
    sendIpc,
    emitWebContentsEvent,
    setWebContentsState,
    setUpdate,
    setShellProgress,
    setBundleUpdate,
    setOrchestrator,
    setCompletedUpdate,
    setBundleManagesUpdates,
    invoke,
    invokeSubframe,
    invokeOtherSender,
    windows,
    mainWindow,
    setMainWindow: (next: { isDestroyed: () => boolean } | undefined) => {
      mainWindow = next;
    },
  };
};

afterEach(() => {
  handlers.clear();
  listeners.clear();
});

describe("DesktopIpcModule local account", () => {
  it("offers the account only for the installed server", async () => {
    const f = await fixture({ servesWindow: async () => false });
    expect(await f.invoke(IPC.localAccountAvailable)).toBe(false);
    f.local.servesWindow.mockResolvedValue(true);
    expect(await f.invoke(IPC.localAccountAvailable)).toBe(true);
    await f.host.stop("quit");
  });

  it("reports whether the window points at the installed local server", async () => {
    const f = await fixture({ ownsWindow: async () => false });
    expect(await f.invoke(IPC.localServerOwned)).toBe(false);
    f.local.ownsWindow.mockResolvedValue(true);
    expect(await f.invoke(IPC.localServerOwned)).toBe(true);
    expect(() =>
      f.invoke(IPC.localServerOwned, "https://evil.example.com"),
    ).toThrow("Not allowed");
    await f.host.stop("quit");
  });

  it("rejects pages from any other origin", async () => {
    const f = await fixture();
    expect(() =>
      f.invoke(IPC.localAccountSignIn, "https://evil.example.com"),
    ).toThrow("Not allowed");
    expect(() =>
      f.invoke(IPC.localAccountAvailable, "https://evil.example.com"),
    ).toThrow("Not allowed");
    expect(() =>
      f.invoke(IPC.localAccountSyncEmail, "https://evil.example.com"),
    ).toThrow("Not allowed");
    expect(() =>
      f.invoke(
        IPC.localAccountSyncPassword,
        "https://evil.example.com",
        "next-password-123",
      ),
    ).toThrow("Not allowed");
    expect(f.local.signInWithAccount).not.toHaveBeenCalled();
    expect(f.local.syncAccountEmail).not.toHaveBeenCalled();
    expect(f.local.syncAccountPassword).not.toHaveBeenCalled();
    await f.host.stop("quit");
  });

  it("syncs local account email without exposing credentials and swallows sync errors", async () => {
    const f = await fixture();
    expect(await f.invoke(IPC.localAccountSyncEmail)).toBeUndefined();
    expect(f.local.syncAccountEmail).toHaveBeenCalledOnce();
    f.local.syncAccountEmail.mockRejectedValueOnce(new Error("offline"));
    expect(await f.invoke(IPC.localAccountSyncEmail)).toBeUndefined();
    await f.host.stop("quit");
  });

  it("syncs local account password for valid strings and swallows sync errors", async () => {
    const f = await fixture();
    expect(
      await f.invoke(
        IPC.localAccountSyncPassword,
        undefined,
        "new-password-123",
      ),
    ).toBeUndefined();
    expect(f.local.syncAccountPassword).toHaveBeenCalledWith(
      "new-password-123",
    );
    expect(
      await f.invoke(IPC.localAccountSyncPassword, undefined, ""),
    ).toBeUndefined();
    expect(f.local.syncAccountPassword).toHaveBeenCalledTimes(1);
    f.local.syncAccountPassword.mockRejectedValueOnce(new Error("rejected"));
    expect(
      await f.invoke(
        IPC.localAccountSyncPassword,
        undefined,
        "another-password-123",
      ),
    ).toBeUndefined();
    await f.host.stop("quit");
  });

  it("signs in and returns no account data to the page", async () => {
    const f = await fixture();
    expect(await f.invoke(IPC.localAccountSignIn)).toEqual({ ok: true });
    expect(f.local.signInWithAccount).toHaveBeenCalledOnce();
    await f.host.stop("quit");
  });

  it("returns why signing in failed", async () => {
    const f = await fixture({
      signInWithAccount: async () => {
        throw new Error(
          "The local account file must be private and owned by the current user (chmod 600).",
        );
      },
    });
    const result = await f.invoke(IPC.localAccountSignIn);
    expect(result).toEqual({
      ok: false,
      message:
        "The local account file must be private and owned by the current user (chmod 600).",
    });
    expect(JSON.stringify(result)).not.toContain(PASSWORD);
    await f.host.stop("quit");
  });
});

describe("DesktopIpcModule diagnostics", () => {
  it("saves through the tray's save and returns no path to the page", async () => {
    const f = await fixture();
    expect(await f.invoke(IPC.diagnosticsSave)).toBeUndefined();
    expect(f.diagnostics.save).toHaveBeenCalledOnce();
    expect(() =>
      f.invoke(IPC.diagnosticsSave, "https://evil.example.com"),
    ).toThrow("Not allowed");
    expect(f.diagnostics.save).toHaveBeenCalledOnce();
    await f.host.stop("quit");
  });

  it("rejects when saving fails", async () => {
    const f = await fixture();
    f.diagnostics.save.mockRejectedValueOnce(new Error("disk full"));
    await expect(f.invoke(IPC.diagnosticsSave)).rejects.toThrow("disk full");
    await f.host.stop("quit");
  });
});

describe("DesktopIpcModule updates", () => {
  it("gives the page the update state without its release page URL", async () => {
    const f = await fixture();
    expect(await f.invoke(IPC.updateState)).toEqual({ kind: "idle" });
    f.setUpdate({
      kind: "available",
      version: "0.2.0",
      url: "https://github.com/example/linger/releases/tag/v0.2.0",
    });
    expect(await f.invoke(IPC.updateState)).toEqual({
      kind: "available",
      version: "0.2.0",
    });
    expect(f.send).toHaveBeenLastCalledWith(IPC.updateStateEvent, {
      kind: "available",
      version: "0.2.0",
    });
    await f.host.stop("quit");
  });

  it("pushes each change the tray shows", async () => {
    const f = await fixture();
    f.setUpdate({ kind: "downloading", version: "0.2.0" });
    f.setUpdate({ kind: "ready", version: "0.2.0" });
    f.setUpdate({ kind: "failed", error: "Update package does not match" });
    expect(f.send.mock.calls).toEqual([
      [IPC.updateStateEvent, { kind: "downloading", version: "0.2.0" }],
      [IPC.updateStateEvent, { kind: "ready", version: "0.2.0" }],
      [
        IPC.updateStateEvent,
        { kind: "failed", error: "Update package does not match" },
      ],
    ]);
    await f.host.stop("quit");
    f.setUpdate({ kind: "idle" });
    expect(f.send).toHaveBeenCalledTimes(3);
  });

  it("pushes live Shell download byte progress over update.progress", async () => {
    const f = await fixture();
    f.setUpdate({ kind: "downloading", version: "0.2.4-canary.2" });
    f.setShellProgress({
      version: "0.2.4-canary.2",
      bytesDownloaded: 180_000_000,
      bytesTotal: 360_000_000,
    });
    expect(await f.invoke(IPC.updateState)).toEqual({
      kind: "downloading",
      version: "0.2.4-canary.2",
      scope: "shell",
      progress: {
        bytesDownloaded: 180_000_000,
        bytesTotal: 360_000_000,
        changedModules: ["shell"],
      },
    });
    expect(f.send).toHaveBeenLastCalledWith(IPC.updateStateEvent, {
      kind: "downloading",
      version: "0.2.4-canary.2",
      scope: "shell",
      progress: {
        bytesDownloaded: 180_000_000,
        bytesTotal: 360_000_000,
        changedModules: ["shell"],
      },
    });
    await f.host.stop("quit");
  });

  it("installs and checks through the updater the tray uses", async () => {
    const f = await fixture();
    await f.invoke(IPC.updateInstall);
    await f.invoke(IPC.updateCheck);
    expect(f.updater.install).toHaveBeenCalledOnce();
    expect(f.updater.check).toHaveBeenCalledOnce();
    await f.host.stop("quit");
  });

  it("rejects update calls from any other origin", async () => {
    const f = await fixture();
    for (const channel of [IPC.updateState, IPC.updateInstall, IPC.updateCheck])
      expect(() => f.invoke(channel, "https://evil.example.com")).toThrow(
        "Not allowed",
      );
    expect(f.updater.install).not.toHaveBeenCalled();
    expect(f.updater.check).not.toHaveBeenCalled();
    await f.host.stop("quit");
  });

  it("never lets Shell failed or checking mask active V2 updates and routes install to orchestrator", async () => {
    const f = await fixture({}, { withV2Updaters: true });
    const diff = {
      changedModules: ["web"] as const,
      nodeDepsChanged: false,
      scope: "web" as const,
      action: "reload-page" as const,
      requiresDrain: false,
    };

    f.setUpdate({ kind: "failed", error: "TypeError: fetch failed" });

    // V2 downloading is visible even when Shell updater failed.
    f.setBundleUpdate({
      kind: "downloading",
      version: "0.2.15",
      changedModules: ["web"],
      bytesDownloaded: 500,
      bytesTotal: 1000,
    });
    expect(await f.invoke(IPC.updateState)).toEqual({
      kind: "downloading",
      version: "0.2.15",
      scope: "web",
      progress: {
        bytesDownloaded: 500,
        bytesTotal: 1000,
        changedModules: ["web"],
      },
    });

    // V2 ready wins over Shell failed and updateInstall calls applyStaged().
    f.setBundleUpdate(
      { kind: "staged", version: "0.2.15", changedModules: ["web"] },
      true,
    );
    f.setOrchestrator({ kind: "ready", version: "0.2.15", diff });
    expect(await f.invoke(IPC.updateState)).toEqual({
      kind: "ready",
      version: "0.2.15",
      scope: "web",
      action: "reload-page",
    });
    await f.invoke(IPC.updateInstall);
    expect(f.orchestrator.applyStaged).toHaveBeenCalledTimes(1);
    expect(f.updater.install).not.toHaveBeenCalled();

    // V2 waiting wins over Shell failed and updateInstall still calls applyStaged().
    f.setOrchestrator({ kind: "waiting", version: "0.2.15", diff });
    expect(await f.invoke(IPC.updateState)).toEqual({
      kind: "waiting",
      version: "0.2.15",
      scope: "web",
      action: "reload-page",
    });
    await f.invoke(IPC.updateInstall);
    expect(f.orchestrator.applyStaged).toHaveBeenCalledTimes(2);
    expect(f.updater.install).not.toHaveBeenCalled();

    // V2 applying maps to installing even while Shell failed.
    f.setOrchestrator({ kind: "applying", version: "0.2.15", diff });
    expect(await f.invoke(IPC.updateState)).toEqual({
      kind: "installing",
      version: "0.2.15",
      scope: "web",
      action: "reload-page",
    });

    // Shell checking also never masks V2 ready and routes install to orchestrator.
    f.setUpdate({ kind: "checking" });
    f.setOrchestrator({ kind: "ready", version: "0.2.15", diff });
    expect(await f.invoke(IPC.updateState)).toEqual({
      kind: "ready",
      version: "0.2.15",
      scope: "web",
      action: "reload-page",
    });
    await f.invoke(IPC.updateInstall);
    expect(f.orchestrator.applyStaged).toHaveBeenCalledTimes(3);
    expect(f.updater.install).not.toHaveBeenCalled();

    await f.host.stop("quit");
  });

  it("keeps actionable Shell updates prioritized over V2 updates", async () => {
    const f = await fixture({}, { withV2Updaters: true });
    const diff = {
      changedModules: ["web"] as const,
      nodeDepsChanged: false,
      scope: "web" as const,
      action: "reload-page" as const,
      requiresDrain: false,
    };
    f.setOrchestrator({ kind: "ready", version: "0.2.15", diff });

    f.setUpdate({ kind: "downloading", version: "0.3.0" });
    expect(await f.invoke(IPC.updateState)).toEqual({
      kind: "downloading",
      version: "0.3.0",
    });

    f.setUpdate({
      kind: "available",
      version: "0.3.0",
      url: "https://github.com/example/linger/releases/tag/v0.3.0",
    });
    expect(await f.invoke(IPC.updateState)).toEqual({
      kind: "available",
      version: "0.3.0",
    });
    await f.invoke(IPC.updateInstall);
    expect(f.updater.install).toHaveBeenCalledTimes(1);
    expect(f.orchestrator.applyStaged).not.toHaveBeenCalled();

    f.setUpdate({ kind: "ready", version: "0.3.0" });
    expect(await f.invoke(IPC.updateState)).toEqual({
      kind: "ready",
      version: "0.3.0",
    });
    await f.invoke(IPC.updateInstall);
    expect(f.updater.install).toHaveBeenCalledTimes(2);
    expect(f.orchestrator.applyStaged).not.toHaveBeenCalled();

    await f.host.stop("quit");
  });

  it("suppresses unrelated Shell failed only when custom V2 feed checked cleanly, while preserving production Shell failures", async () => {
    const prevFeed = process.env.LINGER_UPDATE_FEED_URL;
    delete process.env.LINGER_UPDATE_FEED_URL;
    try {
      // Production (no custom V2 feed): Shell failure stays visible when V2 is idle.
      const prod = await fixture({}, { withV2Updaters: true });
      prod.setBundleUpdate({ kind: "idle" }, true);
      prod.setUpdate({ kind: "failed", error: "GitHub unreachable" });
      expect(await prod.invoke(IPC.updateState)).toEqual({
        kind: "failed",
        error: "GitHub unreachable",
      });
      await prod.host.stop("quit");

      // Custom V2 feed: clean V2 check hides unrelated GitHub Shell failure.
      const custom = await fixture(
        {},
        {
          withV2Updaters: true,
          config: { updateFeedUrl: "http://127.0.0.1:18787" },
        },
      );
      custom.setUpdate({ kind: "failed", error: "TypeError: fetch failed" });
      custom.setBundleUpdate({ kind: "idle" }, true);
      expect(await custom.invoke(IPC.updateState)).toEqual({ kind: "idle" });

      // Custom V2 feed failure still surfaces the V2 error.
      custom.setBundleUpdate(
        { kind: "failed", error: "Local feed down" },
        false,
      );
      expect(await custom.invoke(IPC.updateState)).toEqual({
        kind: "failed",
        error: "Local feed down",
      });
      await custom.host.stop("quit");
    } finally {
      if (prevFeed === undefined) delete process.env.LINGER_UPDATE_FEED_URL;
      else process.env.LINGER_UPDATE_FEED_URL = prevFeed;
    }
  });
});

describe("DesktopIpcModule language", () => {
  it("keeps the page's choice and tells the shell once it changes", async () => {
    const f = await fixture();
    const changed = vi.fn();
    f.bus.on("language.changed", changed);
    expect(f.language.current()).toBe("en");
    await f.invoke(IPC.languageSet, SERVER, "zh-CN");
    expect(f.language.current()).toBe("zh-CN");
    expect(changed).toHaveBeenCalledExactlyOnceWith("zh-CN");
    // The page reports its language on every load; the same one is no news.
    await f.invoke(IPC.languageSet, SERVER, "zh-CN");
    expect(changed).toHaveBeenCalledOnce();
    await f.host.stop("quit");
  });

  it("accepts only the languages the shell speaks, from the server's page", async () => {
    const f = await fixture();
    expect(() => f.invoke(IPC.languageSet, SERVER, "fr")).toThrow();
    expect(() =>
      f.invoke(IPC.languageSet, "https://evil.example.com", "zh-CN"),
    ).toThrow("Not allowed");
    expect(f.language.current()).toBe("en");
    await f.host.stop("quit");
  });
});

describe("DesktopIpcModule settings", () => {
  it("publishes the native lid result without accepting it as a preference", async () => {
    const f = await fixture();
    f.power.closedLid = "starting";
    expect(
      await f.invoke(IPC.settingsSet, SERVER, { preventSleep: true }),
    ).toMatchObject({
      preventSleep: true,
      closedLid: "starting",
    });
    f.power.closedLid = "failed";
    f.bus.emit("power.changed");
    const state = await f.invoke(IPC.settingsGet);
    expect(state).toMatchObject({ preventSleep: true, closedLid: "failed" });
    expect(f.send).toHaveBeenCalledWith(IPC.settingsEvent, state);
    expect(() =>
      f.invoke(IPC.settingsSet, SERVER, { closedLid: "active" }),
    ).toThrow();
    await f.host.stop("quit");
  });

  it("reads, updates, and pushes preventSleep in sync with PowerGuard", async () => {
    const f = await fixture();
    expect(await f.invoke(IPC.settingsGet)).toEqual({
      serverUrl: SERVER,
      displayName: "Desk",
      preventSleep: false,
    });

    expect(
      await f.invoke(IPC.settingsSet, SERVER, { preventSleep: true }),
    ).toEqual({
      serverUrl: SERVER,
      displayName: "Desk",
      preventSleep: true,
    });
    expect(f.power.setAlwaysOn).toHaveBeenCalledWith(true);
    expect(f.send).toHaveBeenCalledWith(IPC.settingsEvent, {
      serverUrl: SERVER,
      displayName: "Desk",
      preventSleep: true,
    });

    // Changes triggered from the tray push updated settings back to the page.
    f.power.setAlwaysOn(false);
    expect(f.send).toHaveBeenLastCalledWith(IPC.settingsEvent, {
      serverUrl: SERVER,
      displayName: "Desk",
      preventSleep: false,
    });
    await f.host.stop("quit");
  });

  it("rejects cross-origin or invalid settings updates", async () => {
    const f = await fixture();
    expect(() =>
      f.invoke(IPC.settingsSet, "https://evil.example.com", {
        preventSleep: true,
      }),
    ).toThrow("Not allowed");
    expect(() =>
      f.invoke(IPC.settingsSet, SERVER, { serverUrl: "https://evil.example" }),
    ).toThrow();
    expect(f.power.setAlwaysOn).not.toHaveBeenCalled();
    await f.host.stop("quit");
  });
});

describe("DesktopIpcModule driverUpdate", () => {
  it("forwards driver update queries and actions from the server origin", async () => {
    const f = await fixture();
    expect(await f.invoke(IPC.driverUpdateCapabilities)).toEqual({
      platform: "win32",
      nvidiaApp: "nvidia_app",
      directInstallSupported: false,
    });
    expect(await f.invoke(IPC.driverUpdateOpenNvidiaApp)).toEqual({ ok: true });
    expect(await f.invoke(IPC.driverUpdateOpenDownload)).toEqual({ ok: true });
    expect(await f.invoke(IPC.driverUpdateOpenGuide)).toEqual({ ok: true });
    expect(await f.invoke(IPC.driverUpdateInstallState)).toEqual({
      phase: "idle",
    });
    expect(
      await f.invoke(IPC.driverUpdateStartInstall, SERVER, {
        gpuName: "NVIDIA GeForce RTX 5060",
        requiredCuda: "13.0",
        resumeModelId: "inkling-2-mini-q3-poly:UD-Q3_K_XL",
      }),
    ).toEqual({ ok: false, reason: "unsupported" });
    expect(f.driverUpdater.openNvidiaApp).toHaveBeenCalledOnce();
    expect(f.driverUpdater.openOfficialDownload).toHaveBeenCalledOnce();
    expect(f.driverUpdater.openGuide).toHaveBeenCalledOnce();
    expect(f.driverUpdater.startInstall).toHaveBeenCalledWith({
      gpuName: "NVIDIA GeForce RTX 5060",
      requiredCuda: "13.0",
      resumeModelId: "inkling-2-mini-q3-poly:UD-Q3_K_XL",
    });

    await f.invoke(IPC.driverUpdateClearState);
    expect(f.driverUpdater.clearInstallState).toHaveBeenCalledOnce();

    f.driverUpdater.installState.mockReturnValue({
      phase: "verifying",
      version: "621.24",
    } as never);
    f.bus.emit("driver-update.changed");
    expect(f.send).toHaveBeenCalledWith(IPC.driverUpdateInstallStateEvent, {
      phase: "verifying",
      version: "621.24",
    });
    await f.host.stop("quit");
  });

  it("rejects untrusted origins and invalid startInstall payloads", async () => {
    const f = await fixture();
    for (const channel of [
      IPC.driverUpdateCapabilities,
      IPC.driverUpdateOpenNvidiaApp,
      IPC.driverUpdateOpenDownload,
      IPC.driverUpdateOpenGuide,
      IPC.driverUpdateInstallState,
      IPC.driverUpdateStartInstall,
      IPC.driverUpdateClearState,
    ]) {
      expect(() => f.invoke(channel, "https://evil.example.com")).toThrow(
        "Not allowed",
      );
    }
    expect(() =>
      f.invoke(IPC.driverUpdateStartInstall, SERVER, {
        requiredCuda: "bad;rm -rf /",
      }),
    ).toThrow();
    expect(f.driverUpdater.startInstall).not.toHaveBeenCalled();
    await f.host.stop("quit");
  });
});

describe("DesktopIpcModule localModelsStorage", () => {
  it("opens and reveals paths only from the trusted main frame", async () => {
    const f = await fixture();
    expect(await f.invoke(IPC.localModelsStorageOpenFolder)).toEqual({
      ok: true,
    });
    expect(
      await f.invoke(
        IPC.localModelsStorageRevealPath,
        SERVER,
        "/Users/alice/.simplexai/runtime/localmodels/models/models/qwen.gguf",
      ),
    ).toEqual({ ok: true });
    expect(f.localModelsStorage.openFolder).toHaveBeenCalledOnce();
    expect(f.localModelsStorage.revealPath).toHaveBeenCalledExactlyOnceWith(
      "/Users/alice/.simplexai/runtime/localmodels/models/models/qwen.gguf",
    );

    expect(
      await f.invoke(IPC.localModelsStorageRevealPath, SERVER, ""),
    ).toEqual({ ok: false, code: "INVALID_PATH" });
    expect(
      await f.invoke(IPC.localModelsStorageRevealPath, SERVER, "/tmp/\0bad"),
    ).toEqual({ ok: false, code: "INVALID_PATH" });
    expect(f.localModelsStorage.revealPath).toHaveBeenCalledOnce();
    await f.host.stop("quit");
  });

  it("picks folders and GGUF files from the trusted main frame with parent window binding", async () => {
    const f = await fixture();
    expect(await f.invoke(IPC.localModelsStoragePickDirectory)).toEqual({
      ok: true,
      path: "/Users/alice/Models",
    });
    expect(f.localModelsStorage.pickDirectory).toHaveBeenCalledExactlyOnceWith(
      f.mainWindow,
    );

    expect(await f.invoke(IPC.localModelsStoragePickModelFile)).toEqual({
      ok: true,
      path: "/Users/alice/Models/qwen.gguf",
    });
    expect(f.localModelsStorage.pickModelFile).toHaveBeenCalledExactlyOnceWith(
      f.mainWindow,
    );

    // Destroyed or missing windows pass undefined so showOpenDialog runs detached.
    f.setMainWindow({ isDestroyed: () => true });
    await f.invoke(IPC.localModelsStoragePickDirectory);
    expect(f.localModelsStorage.pickDirectory).toHaveBeenLastCalledWith(
      undefined,
    );
    f.setMainWindow(undefined);
    await f.invoke(IPC.localModelsStoragePickModelFile);
    expect(f.localModelsStorage.pickModelFile).toHaveBeenLastCalledWith(
      undefined,
    );
    await f.host.stop("quit");
  });

  it("rejects cross-origin, subframe, and non-main webContents calls", async () => {
    const f = await fixture();
    for (const channel of [
      IPC.localModelsStorageOpenFolder,
      IPC.localModelsStorageRevealPath,
      IPC.localModelsStoragePickDirectory,
      IPC.localModelsStoragePickModelFile,
    ]) {
      expect(() => f.invoke(channel, "https://evil.example.com")).toThrow(
        "Not allowed",
      );
      expect(() => f.invokeSubframe(channel, SERVER)).toThrow("Not allowed");
      expect(() => f.invokeOtherSender(channel, SERVER)).toThrow("Not allowed");
    }
    expect(f.localModelsStorage.openFolder).not.toHaveBeenCalled();
    expect(f.localModelsStorage.revealPath).not.toHaveBeenCalled();
    expect(f.localModelsStorage.pickDirectory).not.toHaveBeenCalled();
    expect(f.localModelsStorage.pickModelFile).not.toHaveBeenCalled();
    await f.host.stop("quit");
  });
});

describe("DesktopIpcModule artifactFolders", () => {
  it("validates requests, forwards trusted main-frame opens, and disposes on stop", async () => {
    const f = await fixture();
    expect(
      await f.invoke(IPC.artifactFoldersOpen, SERVER, {
        publicationGroupId: "document_publication_group_1",
        roomId: "room_1",
        rootPath: "linger-test-map-v3.8",
      }),
    ).toEqual({ ok: true, path: "/tmp/artifact-folders/group_1/docs" });
    expect(f.artifactFolders.openFolder).toHaveBeenCalledExactlyOnceWith({
      publicationGroupId: "document_publication_group_1",
      roomId: "room_1",
      rootPath: "linger-test-map-v3.8",
    });

    expect(
      await f.invoke(IPC.artifactFoldersOpen, SERVER, {
        publicationGroupId: "../evil",
        rootPath: "docs",
      }),
    ).toEqual({ code: "INVALID_REQUEST", ok: false });
    expect(
      await f.invoke(IPC.artifactFoldersOpen, SERVER, {
        publicationGroupId: "group_1",
        rootPath: "docs",
        extra: true,
      }),
    ).toEqual({ code: "INVALID_REQUEST", ok: false });
    expect(f.artifactFolders.openFolder).toHaveBeenCalledOnce();

    expect(() =>
      f.invoke(IPC.artifactFoldersOpen, "https://evil.example.com", {
        publicationGroupId: "group_1",
        rootPath: "docs",
      }),
    ).toThrow("Not allowed");
    expect(() =>
      f.invokeSubframe(IPC.artifactFoldersOpen, SERVER, {
        publicationGroupId: "group_1",
        rootPath: "docs",
      }),
    ).toThrow("Not allowed");

    await f.host.stop("quit");
    expect(f.artifactFolders.dispose).toHaveBeenCalledOnce();
  });

  it("validates artifactFiles IPC requests, enforces main-frame origin, and disposes on stop", async () => {
    const f = await fixture();
    expect(
      await f.invoke(IPC.artifactFilesOpenDefault, SERVER, {
        documentId: "doc_1",
        versionId: "ver_1",
        filename: "report.xlsx",
      }),
    ).toEqual({
      ok: true,
      path: "/tmp/artifact-files/v-1/report.xlsx",
      cached: false,
    });
    expect(
      await f.invoke(IPC.artifactFilesDownload, SERVER, {
        documentId: "doc_1",
        filename: "report.xlsx",
        saveCopy: true,
      }),
    ).toEqual({
      ok: true,
      path: "/tmp/downloads/report.xlsx",
      sizeBytes: 128,
    });
    expect(
      await f.invoke(IPC.artifactFilesReveal, SERVER, {
        documentId: "doc_1",
        filename: "report.xlsx",
      }),
    ).toEqual({
      ok: true,
      path: "/tmp/downloads/report.xlsx",
      redownloaded: false,
    });

    // Reject traversal IDs and unknown properties.
    expect(
      await f.invoke(IPC.artifactFilesOpenDefault, SERVER, {
        documentId: "../evil",
        filename: "report.xlsx",
      }),
    ).toEqual({ code: "INVALID_REQUEST", ok: false });
    expect(
      await f.invoke(IPC.artifactFilesReveal, SERVER, {
        documentId: "doc_1",
        filename: "report.xlsx",
        extra: 1,
      }),
    ).toEqual({ code: "INVALID_REQUEST", ok: false });

    // Reject untrusted origins and subframes on every artifact file channel.
    for (const channel of [
      IPC.artifactFilesOpenDefault,
      IPC.artifactFilesDownload,
      IPC.artifactFilesReveal,
      IPC.artifactFoldersDownloadZip,
      IPC.artifactFoldersRevealZip,
    ]) {
      expect(() => f.invoke(channel, "https://evil.example.com", {})).toThrow(
        "Not allowed",
      );
      expect(() => f.invokeSubframe(channel, SERVER, {})).toThrow(
        "Not allowed",
      );
    }

    await f.host.stop("quit");
    expect(f.artifactFiles.dispose).toHaveBeenCalledOnce();
  });
});

describe("DesktopIpcModule permissions", () => {
  it("accepts microphone permission steps and rejects unknown permissions", async () => {
    const f = await fixture();
    await f.invoke(IPC.permissionAct, SERVER, {
      action: "prompt",
      subject: "linger",
      permission: "microphone",
    });
    await f.invoke(IPC.permissionAct, SERVER, {
      action: "open_settings",
      subject: "linger",
      permission: "microphone",
    });
    expect(f.permissionCalls).toEqual([
      "prompt:microphone",
      "open_settings:microphone",
    ]);
    expect(() =>
      f.invoke(IPC.permissionAct, SERVER, {
        action: "open_settings",
        subject: "linger",
        permission: "camera",
      }),
    ).toThrow();
    await f.host.stop("quit");
  });
});

describe("DesktopIpcModule piRuntime", () => {
  it("accepts byok, local, and pi reasons from the trusted main frame", async () => {
    const f = await fixture();
    expect(
      await f.invoke(IPC.piRuntimePrewarm, SERVER, "byok"),
    ).toBeUndefined();
    expect(
      await f.invoke(IPC.piRuntimePrewarm, SERVER, "local"),
    ).toBeUndefined();
    expect(await f.invoke(IPC.piRuntimePrewarm, SERVER, "pi")).toBeUndefined();
    expect(f.piPrewarmer.prewarm.mock.calls).toEqual([
      ["settings:byok"],
      ["settings:local"],
      ["settings:pi"],
    ]);
    await f.host.stop("quit");
  });

  it("rejects invalid reasons, cross-origin callers, and subframes", async () => {
    const f = await fixture();
    for (const bad of ["codex", "claude", "subscription", "", 123, null]) {
      expect(() => f.invoke(IPC.piRuntimePrewarm, SERVER, bad)).toThrow();
    }
    expect(() =>
      f.invoke(IPC.piRuntimePrewarm, "https://evil.example.com", "byok"),
    ).toThrow("Not allowed");
    expect(() =>
      f.invokeSubframe(IPC.piRuntimePrewarm, SERVER, "byok"),
    ).toThrow("Not allowed");
    expect(f.piPrewarmer.prewarm).not.toHaveBeenCalled();
    await f.host.stop("quit");
  });
});

describe("DesktopIpcModule changelog", () => {
  const sampleFeed: DesktopChangelogFeed = {
    schema: 1,
    generatedAt: "2026-12-02T00:00:00Z",
    releases: [
      {
        version: "0.1.17",
        publishedAt: "2026-12-02",
        zh: {
          headline: "Release 0.1.17",
          highlights: [
            {
              icon: "sparkles",
              title: "Faster reload",
              summary: "Incremental bundle refresh.",
            },
          ],
          fixes: [],
        },
        en: {
          headline: "Release 0.1.17",
          highlights: [
            {
              icon: "sparkles",
              title: "Faster reload",
              summary: "Incremental bundle refresh.",
            },
          ],
          fixes: [],
        },
      },
    ],
  };

  it("fetches channel changelog, persists lastSeenChangelogVersion, and surfaces it on update.info", async () => {
    const getChangelog = vi.fn(async () => sampleFeed);
    const f = await fixture(
      {},
      {
        shellVersion: "0.1.16",
        config: {
          updateFeedUrl: "https://cdn.example.com/linger",
          updateChannel: "beta",
        },
        changelog: { getChangelog },
      },
    );

    expect(await f.invoke(IPC.updateChangelog)).toEqual(sampleFeed);
    expect(getChangelog).toHaveBeenCalledExactlyOnceWith({
      feedUrl: "https://cdn.example.com/linger",
      channel: "beta",
    });

    const before = await f.invoke(IPC.updateInfo);
    expect(before).toEqual({
      shellVersion: "0.1.16",
      appVersion: "0.1.16",
      channel: "beta",
    });

    const marked = await f.invoke(
      IPC.updateMarkChangelogSeen,
      SERVER,
      "0.1.17",
    );
    expect(marked).toEqual({
      shellVersion: "0.1.16",
      appVersion: "0.1.16",
      channel: "beta",
      lastSeenChangelogVersion: "0.1.17",
    });
    expect(await f.invoke(IPC.updateInfo)).toEqual(marked);

    await expect(
      f.invoke(IPC.updateMarkChangelogSeen, SERVER, "not-a-semver"),
    ).rejects.toThrow();
    expect(await f.invoke(IPC.updateInfo)).toEqual(marked);

    await f.host.stop("quit");
  });

  it("rejects cross-origin changelog IPC calls", async () => {
    const getChangelog = vi.fn(async () => sampleFeed);
    const f = await fixture(
      {},
      { shellVersion: "0.1.16", changelog: { getChangelog } },
    );

    for (const channel of [IPC.updateChangelog, IPC.updateMarkChangelogSeen]) {
      expect(() =>
        f.invoke(channel, "https://evil.example.com", "0.1.17"),
      ).toThrow("Not allowed");
    }
    expect(getChangelog).not.toHaveBeenCalled();
    await f.host.stop("quit");
  });

  it("exposes one-time completedUpdate in updateInfo and clears it via markChangelogSeen", async () => {
    const f = await fixture(
      {},
      { withV2Updaters: true, shellVersion: "0.2.5" },
    );
    f.setCompletedUpdate({ version: "0.2.6", fromVersion: "0.2.5" });
    expect(await f.invoke(IPC.updateInfo)).toMatchObject({
      shellVersion: "0.2.5",
      completedUpdate: { version: "0.2.6", fromVersion: "0.2.5" },
    });

    const afterSeen = await f.invoke(
      IPC.updateMarkChangelogSeen,
      SERVER,
      "0.2.6",
    );
    expect(f.orchestrator.dismissCompletedUpdate).toHaveBeenCalledWith("0.2.6");
    expect(afterSeen).toMatchObject({ lastSeenChangelogVersion: "0.2.6" });
    expect(afterSeen).not.toHaveProperty("completedUpdate");
    await f.host.stop("quit");
  });

  it("ignores stale or remote local bundle current.json in updateInfo and falls back to shellVersion", async () => {
    // 1. Remote server mode: ignore local state/current.json even if newer or older.
    const remoteOlder = await fixture(
      {},
      {
        shellVersion: "0.2.8",
        isLocalMode: () => false,
        bundleCurrentVersion: "0.2.6",
      },
    );
    expect(await remoteOlder.invoke(IPC.updateInfo)).toMatchObject({
      shellVersion: "0.2.8",
      appVersion: "0.2.8",
    });
    await remoteOlder.host.stop("quit");

    const remoteNewer = await fixture(
      {},
      {
        shellVersion: "0.2.8",
        isLocalMode: () => false,
        bundleCurrentVersion: "0.2.9",
      },
    );
    remoteNewer.setCompletedUpdate({ version: "0.2.9", fromVersion: "0.2.8" });
    const remoteInfo = await remoteNewer.invoke(IPC.updateInfo);
    expect(remoteInfo).toMatchObject({
      shellVersion: "0.2.8",
      appVersion: "0.2.8",
    });
    expect(remoteInfo).not.toHaveProperty("completedUpdate");
    await remoteNewer.host.stop("quit");

    // 2. Local mode with stale current.json (< shellVersion): fall back to shellVersion.
    const localStale = await fixture(
      {},
      {
        shellVersion: "0.2.8",
        isLocalMode: () => true,
        bundleCurrentVersion: "0.2.6",
      },
    );
    expect(await localStale.invoke(IPC.updateInfo)).toMatchObject({
      shellVersion: "0.2.8",
      appVersion: "0.2.8",
    });
    await localStale.host.stop("quit");

    // 3. Local mode with active V2 bundle (>= shellVersion): surface bundle appVersion.
    const localActive = await fixture(
      {},
      {
        shellVersion: "0.2.8",
        isLocalMode: () => true,
        bundleCurrentVersion: "0.2.9",
      },
    );
    expect(await localActive.invoke(IPC.updateInfo)).toMatchObject({
      shellVersion: "0.2.8",
      appVersion: "0.2.9",
    });
    await localActive.host.stop("quit");
  });

  it("gates updateState, updateInstall, updateCheck, and push events on isLocalMode across local -> remote switches", async () => {
    let localMode = true;
    const f = await fixture(
      {},
      {
        withV2Updaters: true,
        shellVersion: "0.2.8",
        isLocalMode: async () => localMode,
      },
    );
    const diff = {
      changedModules: ["backend"] as const,
      nodeDepsChanged: false,
      scope: "backend" as const,
      action: "restart-services" as const,
      requiresDrain: true,
    };

    // In local mode: staged/waiting local V2 updates are visible and installed via orchestrator.
    f.setBundleManagesUpdates(true);
    f.setBundleUpdate(
      { kind: "staged", version: "0.2.9", changedModules: ["backend"] },
      true,
    );
    f.setOrchestrator({ kind: "waiting", version: "0.2.9", diff });
    expect(await f.invoke(IPC.updateState)).toEqual({
      kind: "waiting",
      version: "0.2.9",
      scope: "backend",
      action: "restart-services",
    });

    // Switch local -> remote in the same process while orchestrator/bundle still hold old local states.
    localMode = false;
    f.send.mockClear();
    f.bus.emit("server.changed", "https://team.example.com");

    await vi.waitFor(() =>
      expect(f.send).toHaveBeenLastCalledWith(IPC.updateStateEvent, {
        kind: "idle",
      }),
    );
    expect(await f.invoke(IPC.updateState)).toEqual({ kind: "idle" });

    // updateInstall must NOT call orchestrator.applyStaged() in remote mode.
    await f.invoke(IPC.updateInstall);
    expect(f.orchestrator.applyStaged).not.toHaveBeenCalled();
    expect(f.updater.install).toHaveBeenCalledOnce();

    // updateCheck must route to Shell updater and skip bundleUpdater + orchestrator.waitForStaging.
    await f.invoke(IPC.updateCheck);
    expect(f.updater.check).toHaveBeenCalledOnce();
    expect(f.bundleUpdater.check).not.toHaveBeenCalled();
    expect(f.orchestrator.waitForStaging).not.toHaveBeenCalled();

    // updateSetChannel must not trigger local bundleUpdater.check() in remote mode.
    await f.invoke(IPC.updateSetChannel, SERVER, "beta");
    expect(f.bundleUpdater.check).not.toHaveBeenCalled();

    // Stale bundle shell-required state also must not bleed into remote mode.
    f.setOrchestrator({ kind: "idle" });
    f.setBundleUpdate(
      { kind: "shell-required", version: "0.2.9", minShellVersion: "0.2.9" },
      true,
    );
    expect(await f.invoke(IPC.updateState)).toEqual({ kind: "idle" });

    // Real Shell updates still surface and install normally in remote mode.
    f.setUpdate({ kind: "ready", version: "0.2.9" });
    expect(await f.invoke(IPC.updateState)).toEqual({
      kind: "ready",
      version: "0.2.9",
    });
    await f.invoke(IPC.updateInstall);
    expect(f.updater.install).toHaveBeenCalledTimes(2);
    expect(f.orchestrator.applyStaged).not.toHaveBeenCalled();

    await f.host.stop("quit");
  });

  it("waits for ReleaseOrchestrator staging before resolving updateCheck", async () => {
    const f = await fixture(
      {},
      { withV2Updaters: true, shellVersion: "0.2.5" },
    );
    let resolveStaging!: () => void;
    f.orchestrator.waitForStaging.mockImplementationOnce(
      () =>
        new Promise<void>((resolve) => {
          resolveStaging = resolve;
        }),
    );

    let settled = false;
    const checkPromise = Promise.resolve(f.invoke(IPC.updateCheck)).then(() => {
      settled = true;
    });
    await vi.waitFor(() =>
      expect(f.orchestrator.waitForStaging).toHaveBeenCalledOnce(),
    );
    expect(settled).toBe(false);

    resolveStaging();
    await checkPromise;
    expect(settled).toBe(true);
    await f.host.stop("quit");
  });

  it("routes updateCheck through BundleUpdater when active", async () => {
    const f = await fixture(
      {},
      { withV2Updaters: true, shellVersion: "0.2.5" },
    );
    f.setBundleManagesUpdates(true);
    await f.invoke(IPC.updateCheck);
    expect(f.bundleUpdater.check).toHaveBeenCalledOnce();
    expect(f.updater.check).not.toHaveBeenCalled();
    await f.host.stop("quit");
  });

  it("emits update.channel_changed on IPC.updateSetChannel only when the channel changes", async () => {
    const f = await fixture({}, { shellVersion: "0.2.5" });
    const events: string[] = [];
    f.bus.on("update.channel_changed", (ch) => events.push(ch));

    // Setting the already-active default channel ("stable") does not emit.
    await f.invoke(IPC.updateSetChannel, SERVER, "stable");
    expect(events).toEqual([]);

    // Switching stable -> beta persists config and emits once.
    const betaInfo = await f.invoke(IPC.updateSetChannel, SERVER, "beta");
    expect(betaInfo).toMatchObject({ channel: "beta" });
    expect(f.host.ctx.config.get().updateChannel).toBe("beta");
    expect(events).toEqual(["beta"]);

    // Switching beta -> canary emits; repeating canary does not.
    await f.invoke(IPC.updateSetChannel, SERVER, "canary");
    await f.invoke(IPC.updateSetChannel, SERVER, "canary");
    expect(events).toEqual(["beta", "canary"]);

    await f.host.stop("quit");
  });
});

describe("DesktopIpcModule voiceWindow", () => {
  it("shows and focuses the main window for same-origin main-frame requests only", async () => {
    const f = await fixture();
    await f.invoke(IPC.voiceWindowShowMain, SERVER);
    expect(f.windows.show).toHaveBeenCalledOnce();
    expect(() =>
      f.invoke(IPC.voiceWindowShowMain, "https://evil.example.com"),
    ).toThrow("Not allowed");
    expect(() => f.invokeSubframe(IPC.voiceWindowShowMain, SERVER)).toThrow(
      "Not allowed",
    );
    expect(f.windows.show).toHaveBeenCalledOnce();
    await f.host.stop("quit");
  });
});

describe("DesktopIpcModule iMessage", () => {
  it("registers no iMessage channels without the module", async () => {
    const f = await fixture();
    expect(handlers.has(IPC.imessageStatus)).toBe(false);
    expect(handlers.has(IPC.imessageSet)).toBe(false);
    await f.host.stop("quit");
  });

  it("rejects other origins and bad input", async () => {
    const f = await fixture({}, { withIMessage: true });
    const evil = "https://evil.example.com";
    expect(() => f.invoke(IPC.imessageStatus, evil)).toThrow("Not allowed");
    expect(() => f.invoke(IPC.imessageSet, evil, { enabled: true })).toThrow(
      "Not allowed",
    );
    expect(() => f.invoke(IPC.imessageAct, evil, "retry_install")).toThrow(
      "Not allowed",
    );
    expect(() =>
      f.invoke(IPC.imessageSet, SERVER, { enabled: "yes" }),
    ).toThrow();
    expect(() => f.invoke(IPC.imessageSet, SERVER, { extra: 1 })).toThrow();
    expect(() => f.invoke(IPC.imessageSet, SERVER, { handles: [1] })).toThrow();
    expect(() => f.invoke(IPC.imessageAct, SERVER, "run_shell")).toThrow();
    expect(f.imessage.set).not.toHaveBeenCalled();
    expect(f.imessage.act).not.toHaveBeenCalled();
    await f.host.stop("quit");
  });

  it("passes valid calls to the module and pushes its changes", async () => {
    const f = await fixture({}, { withIMessage: true });
    await f.invoke(IPC.imessageStatus);
    expect(f.imessage.refresh).toHaveBeenCalledOnce();
    f.invoke(IPC.imessageSet, SERVER, { enabled: true, handles: ["a@b.co"] });
    expect(f.imessage.set).toHaveBeenCalledWith({
      enabled: true,
      handles: ["a@b.co"],
    });
    await f.invoke(IPC.imessageAct, SERVER, "request_automation");
    expect(f.imessage.act).toHaveBeenCalledWith("request_automation");
    f.bus.emit("imessage.changed", { enabled: true } as never);
    expect(f.send).toHaveBeenLastCalledWith(IPC.imessageStatusEvent, {
      enabled: true,
    });
    await f.host.stop("quit");
  });
});

describe("DesktopIpcModule Skydive", () => {
  it("registers no Skydive channels without the module", async () => {
    const f = await fixture();
    expect(handlers.has(IPC.skydiveStatus)).toBe(false);
    expect(handlers.has(IPC.skydiveUpdatePreferences)).toBe(false);
    await f.host.stop("quit");
  });

  it("enforces mainFrame, sameOrigin, and Zod validation on all Skydive channels", async () => {
    const f = await fixture({}, { withSkydive: true });
    const evil = "https://evil.example.com";

    for (const channel of [
      IPC.skydiveStatus,
      IPC.skydiveSetEnabled,
      IPC.skydiveUpdatePreferences,
      IPC.skydiveRequestPermission,
      IPC.skydiveOpenTrigger,
      IPC.skydiveHide,
      IPC.skydiveStop,
      IPC.skydiveClearMemory,
    ]) {
      expect(() => f.invoke(channel, evil)).toThrow("Not allowed");
      expect(() => f.invokeSubframe(channel, SERVER)).toThrow("Not allowed");
    }

    expect(() => f.invoke(IPC.skydiveSetEnabled, SERVER, "yes")).toThrow();
    expect(() =>
      f.invoke(IPC.skydiveUpdatePreferences, SERVER, {
        pointerSpeedMode: "turbo",
      }),
    ).toThrow();
    expect(() =>
      f.invoke(IPC.skydiveRequestPermission, SERVER, "microphone", "kill"),
    ).toThrow();

    expect(f.skydive.setEnabled).not.toHaveBeenCalled();
    expect(f.skydive.updatePreferences).not.toHaveBeenCalled();
    await f.host.stop("quit");
  });

  it("forwards valid Skydive IPC calls and emits status events", async () => {
    const f = await fixture({}, { withSkydive: true });
    await f.invoke(IPC.skydiveStatus);
    expect(f.skydive.refreshStatus).toHaveBeenCalledOnce();

    await f.invoke(IPC.skydiveSetEnabled, SERVER, true);
    expect(f.skydive.setEnabled).toHaveBeenCalledWith(true);

    await f.invoke(IPC.skydiveUpdatePreferences, SERVER, {
      mode: "guide",
      pointerSpeedMode: "fast",
      customInstructions: "Prefer shortcuts",
      launcherShortcut: "none",
    });
    expect(f.skydive.updatePreferences).toHaveBeenCalledWith({
      mode: "guide",
      pointerSpeedMode: "fast",
      customInstructions: "Prefer shortcuts",
      launcherShortcut: "none",
    });

    await f.invoke(
      IPC.skydiveRequestPermission,
      SERVER,
      "microphone",
      "prompt",
    );
    expect(f.skydive.requestPermission).toHaveBeenCalledWith(
      "microphone",
      "prompt",
    );

    await f.invoke(IPC.skydiveOpenTrigger);
    await f.invoke(IPC.skydiveHide);
    await f.invoke(IPC.skydiveStop);
    await f.invoke(IPC.skydiveClearMemory);
    expect(f.skydive.openTrigger).toHaveBeenCalledOnce();
    expect(f.skydive.hide).toHaveBeenCalledOnce();
    expect(f.skydive.stopSession).toHaveBeenCalledOnce();
    expect(f.skydive.clearMemory).toHaveBeenCalledOnce();

    const workingStatus = {
      ...f.skydive.getStatus(),
      state: "working" as const,
      mode: "guide" as const,
    };
    f.bus.emit("skydive.changed", workingStatus);
    expect(f.send).toHaveBeenLastCalledWith(
      IPC.skydiveStatusEvent,
      workingStatus,
    );

    await f.host.stop("quit");
  });
});

describe("DesktopIpcModule setupTelemetry", () => {
  it("records baseline on start and enforces same-origin main-frame and decision validation", async () => {
    const setupTelemetry = {
      recordBaselineIfMissing: vi.fn(async () => {}),
      getState: vi.fn(async () => ({ eligible: true })),
      respond: vi.fn(async () => {}),
    };
    const f = await fixture({}, { setupTelemetry });

    expect(setupTelemetry.recordBaselineIfMissing).toHaveBeenCalledOnce();
    expect(await f.invoke(IPC.setupTelemetryState, SERVER)).toEqual({
      eligible: true,
    });
    await f.invoke(IPC.setupTelemetryRespond, SERVER, "share");
    expect(setupTelemetry.respond).toHaveBeenCalledWith("share");
    await f.invoke(IPC.setupTelemetryRespond, SERVER, "dismiss");
    expect(setupTelemetry.respond).toHaveBeenCalledWith("dismiss");

    expect(() =>
      f.invoke(IPC.setupTelemetryState, "https://evil.example.com"),
    ).toThrow("Not allowed");
    expect(() => f.invokeSubframe(IPC.setupTelemetryState, SERVER)).toThrow(
      "Not allowed",
    );
    expect(() =>
      f.invoke(IPC.setupTelemetryRespond, "https://evil.example.com", "share"),
    ).toThrow("Not allowed");
    expect(() =>
      f.invokeSubframe(IPC.setupTelemetryRespond, SERVER, "share"),
    ).toThrow("Not allowed");
    expect(() =>
      f.invoke(IPC.setupTelemetryRespond, SERVER, "invalid"),
    ).toThrow();
    expect(setupTelemetry.respond).toHaveBeenCalledTimes(2);

    await f.host.stop("quit");
  });
});

describe("DesktopIpcModule V2 Windows 0-byte Try Again retry", () => {
  const tempDirs: string[] = [];
  afterEach(() => {
    while (tempDirs.length > 0) {
      rmSync(tempDirs.pop()!, { recursive: true, force: true });
    }
  });

  const createRealTryAgainFixture = async (options: {
    readonly initialManifestMode:
      | "compatible-with-shell-upgrade"
      | "compatible-rolled-back"
      | "compatible-without-shell-legacy-v2";
  }) => {
    const root = mkdtempSync(path.join(os.tmpdir(), "linger-ipc-retry-"));
    tempDirs.push(root);
    const home = path.join(root, "home");
    const programs = path.join(root, "Programs");
    const installDir = path.join(programs, "Linger");
    const versionDir = path.join(installDir, "app-0.2.10-canary.1");
    const downloads = path.join(root, "updates");
    mkdirSync(versionDir, { recursive: true });
    mkdirSync(downloads, { recursive: true });
    mkdirSync(path.join(home, "state"), { recursive: true });
    writeFileSync(path.join(installDir, "Linger.exe"), "thin-launcher");
    writeFileSync(path.join(versionDir, "Linger.exe"), "electron");
    writeFileSync(
      path.join(home, "state", "current.json"),
      JSON.stringify({
        appVersion: "0.2.10-canary.1",
        releaseFile: "releases/0.2.10-canary.1/release.json",
        updatedAt: "2026-12-26T00:00:00Z",
      }),
    );

    const archiveFile = "Linger-0.2.10-canary.2-windows-x64-portable.zip";
    const archivePath = path.join(downloads, archiveFile);
    const archiveBytes = Buffer.from("signed-windows-portable-archive-v2");
    writeFileSync(archivePath, archiveBytes);
    const archiveSha = createHash("sha256").update(archiveBytes).digest("hex");

    writeFileSync(
      path.join(downloads, WINDOWS_APPLY_RESULT_FILE),
      JSON.stringify({
        schema: 1,
        version: "0.2.10-canary.2",
        stage: "promote_staged",
        errorCode: "locked",
        error: "Access is denied.",
        lockingProcesses: [{ pid: 46112, appName: "Windows PowerShell 5.1" }],
        archivePath,
        stagedSha256: archiveSha,
      }),
    );

    const { privateKey, publicKey } = generateKeyPairSync("ed25519");
    const publicPem = publicKey
      .export({ type: "spki", format: "pem" })
      .toString();
    const signBuf = (bytes: Buffer): Buffer =>
      Buffer.from(sign(null, bytes, privateKey).toString("base64"));

    const feedUrl = "https://canary.heylinger.com";
    const archiveUrl = `${feedUrl}/download/desktop-v0.2.10-canary.2/${archiveFile}`;
    const nodeDepsHash = `sha256:${"a".repeat(64)}`;
    const makeManifestV3 = (
      mode:
        | "compatible-with-shell-upgrade"
        | "compatible-rolled-back"
        | "compatible-without-shell-legacy-v2",
      rolloutPercent = 100,
    ): AppManifestV3 => {
      const base: AppManifestV3 = {
        schema: 3,
        channel: "stable",
        releaseId: "0.2.10-canary.1-20261226",
        appVersion: "0.2.10-canary.1",
        publishedAt: "2026-12-26T00:00:00Z",
        rollout: { percent: rolloutPercent },
        compat: {
          minShellVersion: "0.2.10-canary.1",
          minNativeDepsHash: nodeDepsHash,
          runnerGatewayProtocol: 1,
          dbSchemaEpoch: 936,
          rollbackSafe: true,
        },
        bundles: {
          web: {
            arch: "noarch",
            originAppVersion: "0.2.10-canary.1",
            inputHash: "1".repeat(64),
            artifact: {
              artifactId: "web-111111111111",
              format: "tar.zst",
              url: `${feedUrl}/web.tar.zst`,
              sha256: "1".repeat(64),
              size: 64,
            },
          },
          backend: {
            arch: "per-target",
            originAppVersion: "0.2.10-canary.1",
            inputHash: "2".repeat(64),
            nativeDepsHash: nodeDepsHash,
            targets: {
              "win32-x64": {
                artifactId: "backend-222222222222",
                format: "tar.zst",
                url: `${feedUrl}/backend.tar.zst`,
                sha256: "2".repeat(64),
                size: 64,
              },
            },
          },
          "node-native-deps": {
            arch: "per-target",
            originAppVersion: "0.2.10-canary.1",
            inputHash: "3".repeat(64),
            targets: {
              "win32-x64": {
                artifactId: "deps-333333333333",
                format: "tar.zst",
                url: `${feedUrl}/deps.tar.zst`,
                sha256: "3".repeat(64),
                size: 64,
              },
            },
          },
        },
      };
      if (mode === "compatible-with-shell-upgrade") {
        return {
          ...base,
          shell: {
            version: "0.2.10-canary.2",
            packages: {
              "win32-x64-archive": {
                file: archiveFile,
                url: archiveUrl,
                sha256: archiveSha,
                size: archiveBytes.length,
              },
            },
          },
        };
      }
      if (mode === "compatible-rolled-back") {
        return {
          ...base,
          shell: {
            version: "0.2.10-canary.1",
            packages: {
              "win32-x64-archive": {
                file: "Linger-0.2.10-canary.1-windows-x64-portable.zip",
                url: `${feedUrl}/download/desktop-v0.2.10-canary.1/Linger-0.2.10-canary.1-windows-x64-portable.zip`,
                sha256: "b".repeat(64),
                size: 128,
              },
            },
          },
        };
      }
      return base;
    };

    let currentMode = options.initialManifestMode;
    let currentRolloutPercent = 100;
    let failLegacyV2Manifest = false;
    let archiveDownloadRequests = 0;
    const legacyV2ManifestBytes = Buffer.from(
      JSON.stringify({
        schema: 2,
        version: "0.2.10-canary.2",
        packages: {
          "win32-x64-archive": {
            file: archiveFile,
            sha256: archiveSha,
            size: archiveBytes.length,
          },
        },
      }),
    );
    const legacyV2SigBytes = signBuf(legacyV2ManifestBytes);

    const mockFetch = (async (input: string | URL | Request) => {
      const url = input.toString();
      if (url.endsWith(".zip")) {
        archiveDownloadRequests += 1;
        return new Response("unexpected archive download", { status: 500 });
      }
      if (url === `${feedUrl}/channels/stable/app-manifest.json`) {
        const bytes = Buffer.from(
          JSON.stringify(makeManifestV3(currentMode, currentRolloutPercent)),
        );
        return new Response(new Uint8Array(bytes), { status: 200 });
      }
      if (url === `${feedUrl}/channels/stable/app-manifest.json.sig`) {
        const bytes = Buffer.from(
          JSON.stringify(makeManifestV3(currentMode, currentRolloutPercent)),
        );
        return new Response(new Uint8Array(signBuf(bytes)), { status: 200 });
      }
      if (
        currentMode === "compatible-without-shell-legacy-v2" &&
        url === `${feedUrl}/latest/download/manifest.json`
      ) {
        if (failLegacyV2Manifest) {
          throw new Error("net::ERR_INTERNET_DISCONNECTED");
        }
        return new Response(new Uint8Array(legacyV2ManifestBytes), {
          status: 200,
        });
      }
      if (
        currentMode === "compatible-without-shell-legacy-v2" &&
        url === `${feedUrl}/latest/download/manifest.json.sig`
      ) {
        return new Response(new Uint8Array(legacyV2SigBytes), { status: 200 });
      }
      return new Response("not found", { status: 404 });
    }) as unknown as typeof fetch;

    const bus = new EventBus();
    const store = new BundleStoreModule({ home, target: "win32-x64" });
    const daemon = {
      ...stubModule("ComputerDaemon"),
      connection: () => "online",
      state: () => "ready",
      running: () => 0,
    };
    const bundleUpdaterRef: { current?: BundleUpdaterModule } = {};
    const updater = new UpdaterModule({
      version: "0.2.10-canary.1",
      platform: "win32",
      arch: "x64",
      install: {
        kind: "windows-setup",
        installDir,
        versionDir,
        layout: "versioned",
      },
      downloadDirectory: downloads,
      logDirectory: path.join(root, "logs"),
      restart: async () => {},
      quit: async () => {},
      openExternal: async () => {},
      fetch: mockFetch,
      publicKey: publicPem,
      checkDelayMs: 60 * 60_000,
      cleanupDelayMs: 60 * 60_000,
      extract: async (_archive, dest) => {
        mkdirSync(path.join(dest, "resources", "app"), { recursive: true });
        mkdirSync(path.join(dest, "resources", "computer"), {
          recursive: true,
        });
        mkdirSync(path.join(dest, "resources", "launcher"), {
          recursive: true,
        });
        writeFileSync(path.join(dest, "Linger.exe"), "electron-v2");
        writeFileSync(
          path.join(dest, "resources", "launcher", "Linger.exe"),
          "thin-launcher-v2",
        );
        writeFileSync(
          path.join(
            dest,
            "resources",
            "computer",
            "linger-computer-daemon.exe",
          ),
          "daemon-v2",
        );
        writeFileSync(
          path.join(dest, "resources", "app", "package.json"),
          "{}",
        );
      },
      isManagedByBundleUpdater: () =>
        bundleUpdaterRef.current?.shouldManageUpdates() ?? false,
    });
    const bundleUpdater = new BundleUpdaterModule({
      shellVersion: "0.2.10-canary.1",
      target: "win32-x64",
      enabled: true,
      isLocalMode: () => true,
      checkDelayMs: 60 * 60_000,
      fetch: mockFetch,
      publicKey: publicPem,
      onShellUpgradeRequired: async ({ manifest, background }) => {
        if (
          manifest.shell &&
          compareVersions(manifest.shell.version, "0.2.10-canary.1") > 0
        ) {
          await updater.applyVerifiedShell(manifest.shell, { background });
          return { failed: updater.lastCheckFailed() };
        }
        await updater.check({ background });
        return { failed: updater.lastCheckFailed() };
      },
      onCompatibleManifest: ({
        channel,
        background,
        manifest,
        shellRetryAllowed,
      }) =>
        handleCompatibleManifestShellState({
          updater,
          shellVersion: "0.2.10-canary.1",
          channel,
          background,
          manifest,
          hasCustomV2Feed: true,
          shellRetryAllowed,
        }),
    });
    bundleUpdaterRef.current = bundleUpdater;

    const orchestrator = {
      ...stubModule("ReleaseOrchestrator"),
      state: () => ({ kind: "idle" as const }),
      applyStaged: vi.fn(async () => true),
      rollbackNotice: () => undefined,
      dismissRollbackNotice: vi.fn(),
      completedUpdate: () => undefined,
      dismissCompletedUpdate: vi.fn(),
      waitForStaging: vi.fn(async () => {}),
    };
    const send = vi.fn();
    const mainFrame = { origin: SERVER };
    const webContents = { send, mainFrame };
    const host = testHost(
      [
        stubModule("Config"),
        new LanguageModule({ systemLanguages: () => ["en-US"] }),
        stubModule("Enrollment"),
        {
          ...stubModule("PowerGuard"),
          alwaysOn: () => false,
          active: () => false,
          setAlwaysOn: vi.fn(),
        } as never,
        daemon as never,
        { ...stubModule("Diagnostics"), save: vi.fn() } as never,
        {
          ...stubModule("WindowManager"),
          webContents: () => webContents,
          show: vi.fn(),
        } as never,
        stubModule("WorkspaceGrants"),
        store,
        bundleUpdater,
        updater,
        orchestrator as never,
        {
          ...stubModule("LocalServer"),
          ownsWindow: vi.fn(async () => true),
          servesWindow: vi.fn(async () => true),
          signInWithAccount: vi.fn(async () => {}),
          syncAccountEmail: vi.fn(async () => {}),
          syncAccountPassword: vi.fn(async () => {}),
        } as never,
        new DesktopIpcModule({
          defaultDisplayName: "Desk",
          shellVersion: "0.2.10-canary.1",
          isLocalMode: () => true,
          permissions: {
            permissions: {
              prompt: vi.fn(async () => []),
              openSettings: vi.fn(async () => []),
            },
            openExternal: vi.fn(async () => {}),
            relaunch: vi.fn(),
          },
          driverUpdater: {
            capabilities: vi.fn(() => ({
              platform: "win32" as const,
              nvidiaApp: "nvidia_app" as const,
              directInstallSupported: false,
            })),
            openNvidiaApp: vi.fn(async () => ({ ok: true as const })),
            openOfficialDownload: vi.fn(async () => ({ ok: true as const })),
            openGuide: vi.fn(async () => ({ ok: true as const })),
            installState: vi.fn(() => ({ phase: "idle" as const })),
            startInstall: vi.fn(async () => ({
              ok: false as const,
              reason: "unsupported" as const,
            })),
            clearInstallState: vi.fn(),
          },
          localModelsStorage: {
            openFolder: vi.fn(async () => ({ ok: true as const })),
            revealPath: vi.fn(async () => ({ ok: true as const })),
            pickDirectory: vi.fn(async () => ({
              ok: false as const,
              code: "CANCELLED" as const,
            })),
            pickModelFile: vi.fn(async () => ({
              ok: false as const,
              code: "CANCELLED" as const,
            })),
          },
          artifactFiles: {
            openWithDefaultApp: vi.fn(async () => ({
              ok: true as const,
              path: "",
              cached: false,
            })),
            downloadFile: vi.fn(async () => ({
              ok: true as const,
              path: "",
              sizeBytes: 0,
            })),
            revealInFolder: vi.fn(async () => ({
              ok: true as const,
              path: "",
              redownloaded: false,
            })),
            dispose: vi.fn(),
          },
          artifactFolders: {
            openFolder: vi.fn(async () => ({ ok: true as const, path: "" })),
            downloadZip: vi.fn(async () => ({ ok: true as const, path: "" })),
            revealZip: vi.fn(async () => ({
              ok: true as const,
              path: "",
              redownloaded: false,
            })),
            dispose: vi.fn(),
          },
          piPrewarmer: { prewarm: vi.fn() },
        }),
      ],
      {
        serverUrl: SERVER,
        updateChannel: "stable",
        updateFeedUrl: feedUrl,
        installId: "ipc-try-again-install",
      },
      bus,
    );
    await host.start();
    const invoke = (channel: string) =>
      handlers.get(channel)!({
        sender: webContents,
        senderFrame: mainFrame,
      });
    return {
      host,
      store,
      updater,
      bundleUpdater,
      invoke,
      archivePath,
      getArchiveDownloadRequests: () => archiveDownloadRequests,
      setMode: (
        next:
          | "compatible-with-shell-upgrade"
          | "compatible-rolled-back"
          | "compatible-without-shell-legacy-v2",
      ) => {
        currentMode = next;
      },
      setRolloutPercent: (percent: number) => {
        currentRolloutPercent = percent;
      },
      setFailLegacyV2Manifest: (fail: boolean) => {
        failLegacyV2Manifest = fail;
      },
    };
  };

  it("routes UI IPC.updateCheck Try Again through BundleUpdater to 0-byte retained archive reuse on compatible feeds with newer manifest.shell", async () => {
    const f = await createRealTryAgainFixture({
      initialManifestMode: "compatible-with-shell-upgrade",
    });
    try {
      expect(await f.invoke(IPC.updateState)).toEqual({
        kind: "failed",
        error: "Windows update 0.2.10-canary.2 failed (locked)",
        phase: "install",
        errorCode: "locked",
        lockingApps: ["Windows PowerShell 5.1"],
        failedVersion: "0.2.10-canary.2",
      });
      expect(f.updater.retainedFailedWindowsVersion()).toBe("0.2.10-canary.2");

      // UI clicks Try Again -> IPC.updateCheck -> BundleUpdater -> handleCompatibleManifestShellState -> 0-byte reuse -> ready.
      await f.invoke(IPC.updateCheck);
      expect(f.getArchiveDownloadRequests()).toBe(0);
      expect(existsSync(f.archivePath)).toBe(true);
      expect(f.updater.retainedFailedWindowsVersion()).toBeUndefined();
      expect(await f.invoke(IPC.updateState)).toEqual({
        kind: "ready",
        version: "0.2.10-canary.2",
      });
    } finally {
      await f.host.stop("quit");
    }
  });

  it("clears stale banner on rolled-back compatible feed without discarding retained archive so a subsequent IPC.updateCheck still reuses 0 bytes", async () => {
    const f = await createRealTryAgainFixture({
      initialManifestMode: "compatible-rolled-back",
    });
    try {
      // 1. Feed is temporarily rolled back -> manual Try Again clears the
      //    stale locked banner to idle without discarding retained archive.
      await f.invoke(IPC.updateCheck);
      expect(await f.invoke(IPC.updateState)).toEqual({ kind: "idle" });
      expect(f.updater.retainedFailedWindowsVersion()).toBe("0.2.10-canary.2");
      expect(existsSync(f.archivePath)).toBe(true);

      // 2. Feed re-publishes 0.2.10-canary.2 -> next IPC.updateCheck still
      //    matches retained archive and stages ready with 0 bytes downloaded.
      f.setMode("compatible-with-shell-upgrade");
      await f.invoke(IPC.updateCheck);
      expect(f.getArchiveDownloadRequests()).toBe(0);
      expect(await f.invoke(IPC.updateState)).toEqual({
        kind: "ready",
        version: "0.2.10-canary.2",
      });
    } finally {
      await f.host.stop("quit");
    }
  });

  it("routes UI IPC.updateCheck Try Again to legacy manifest.json for 0-byte reuse when compatible app-manifest.json omits shell", async () => {
    const f = await createRealTryAgainFixture({
      initialManifestMode: "compatible-without-shell-legacy-v2",
    });
    try {
      await f.invoke(IPC.updateCheck);
      expect(f.getArchiveDownloadRequests()).toBe(0);
      expect(await f.invoke(IPC.updateState)).toEqual({
        kind: "ready",
        version: "0.2.10-canary.2",
      });
    } finally {
      await f.host.stop("quit");
    }
  });

  it("propagates delegated Shell retry network failures instead of masking them as idle on custom V2 feeds", async () => {
    const f = await createRealTryAgainFixture({
      initialManifestMode: "compatible-without-shell-legacy-v2",
    });
    try {
      f.setFailLegacyV2Manifest(true);
      await f.invoke(IPC.updateCheck);
      expect(f.bundleUpdater.lastCheckSucceeded()).toBe(false);
      expect(await f.invoke(IPC.updateState)).toMatchObject({
        kind: "failed",
        phase: "check",
        errorCode: "network",
      });
    } finally {
      await f.host.stop("quit");
    }
  });

  it("respects rollout kill-switch and BundleStore denylist on compatible-manifest Shell retries while preserving retained archive", async () => {
    const f = await createRealTryAgainFixture({
      initialManifestMode: "compatible-with-shell-upgrade",
    });
    try {
      // 1. Rollout paused at 0% -> Try Again must NOT stage the halted Shell;
      //    clears stale failure banner to idle while keeping retained archive.
      f.setRolloutPercent(0);
      await f.invoke(IPC.updateCheck);
      expect(await f.invoke(IPC.updateState)).toEqual({ kind: "idle" });
      expect(f.updater.retainedFailedWindowsVersion()).toBe("0.2.10-canary.2");
      expect(f.getArchiveDownloadRequests()).toBe(0);

      // 2. Denylisting the Shell version also blocks retry even at 100% rollout.
      f.setRolloutPercent(100);
      await f.store.addDenylist({
        appVersion: "0.2.10-canary.2",
        failedAt: "2026-12-26T00:00:00Z",
        stage: "healthcheck",
        reason: "boot failed",
      });
      await f.invoke(IPC.updateCheck);
      expect(await f.invoke(IPC.updateState)).toEqual({ kind: "idle" });
      expect(f.updater.retainedFailedWindowsVersion()).toBe("0.2.10-canary.2");
    } finally {
      await f.host.stop("quit");
    }
  });
});

describe("DesktopIpcModule skydive model-required", () => {
  it("tracks trusted main-frame subscribers, tolerates subresource/iframe loads, and clears on committed did-navigate, crash, or origin change", async () => {
    const f = await fixture({}, { withSkydive: true });

    // Before subscribing, bus event is not forwarded and listener reports false.
    expect(f.desktopIpc.hasSkydiveModelRequiredListener()).toBe(false);
    f.bus.emit("skydive.model_required", { localVisionInstalled: false });
    expect(f.send).not.toHaveBeenCalledWith(
      IPC.skydiveModelRequired,
      expect.anything(),
    );

    // Cross-origin and subframe subscriptions are ignored.
    f.sendIpc(
      IPC.skydiveModelRequiredSubscribe,
      "https://evil.example.com",
      true,
      true,
    );
    f.sendIpc(IPC.skydiveModelRequiredSubscribe, SERVER, false, true);
    expect(f.desktopIpc.hasSkydiveModelRequiredListener()).toBe(false);

    // Same-origin main-frame subscription activates forwarding even while a
    // subframe or subresource makes webContents.isLoading() true.
    f.sendIpc(IPC.skydiveModelRequiredSubscribe, SERVER, true, true);
    f.setWebContentsState({ loading: true });
    expect(f.desktopIpc.hasSkydiveModelRequiredListener()).toBe(true);
    f.bus.emit("skydive.model_required", { localVisionInstalled: true });
    expect(f.send).toHaveBeenLastCalledWith(IPC.skydiveModelRequired, {
      localVisionInstalled: true,
    });
    f.setWebContentsState({ loading: false });

    // Non-committing did-start-navigation (e.g. file download) leaves subscription intact;
    // committed main-frame did-navigate clears it.
    f.emitWebContentsEvent(
      "did-start-navigation",
      {},
      `${SERVER}/download.zip`,
      false,
      true,
    );
    expect(f.desktopIpc.hasSkydiveModelRequiredListener()).toBe(true);
    f.emitWebContentsEvent("did-navigate", {}, `${SERVER}/login`);
    expect(f.desktopIpc.hasSkydiveModelRequiredListener()).toBe(false);

    // Renderer crash or origin mismatch invalidates forwarding.
    f.sendIpc(IPC.skydiveModelRequiredSubscribe, SERVER, true, true);
    f.setWebContentsState({ url: "https://other.example.com/t/t1" });
    expect(f.desktopIpc.hasSkydiveModelRequiredListener()).toBe(false);
    f.setWebContentsState({ url: `${SERVER}/t/t1/rooms/r1` });
    expect(f.desktopIpc.hasSkydiveModelRequiredListener()).toBe(true);
    f.emitWebContentsEvent("render-process-gone");
    expect(f.desktopIpc.hasSkydiveModelRequiredListener()).toBe(false);

    // Re-subscribe and verify ref-counted unsubscribe.
    f.sendIpc(IPC.skydiveModelRequiredSubscribe, SERVER, true, true);
    f.sendIpc(IPC.skydiveModelRequiredSubscribe, SERVER, true, true);
    f.sendIpc(IPC.skydiveModelRequiredSubscribe, SERVER, true, false);
    expect(f.desktopIpc.hasSkydiveModelRequiredListener()).toBe(true);
    f.sendIpc(IPC.skydiveModelRequiredSubscribe, SERVER, true, false);
    expect(f.desktopIpc.hasSkydiveModelRequiredListener()).toBe(false);

    // Destroyed webContents is rejected safely without throwing.
    f.setWebContentsState({ destroyed: true });
    f.sendIpc(IPC.skydiveModelRequiredSubscribe, SERVER, true, true);
    expect(f.desktopIpc.hasSkydiveModelRequiredListener()).toBe(false);

    await f.host.stop("quit");
  });
});
