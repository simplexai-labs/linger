import { getDefaultResultOrder, setDefaultResultOrder } from "node:dns";
import {
  createHash,
  generateKeyPairSync,
  sign as cryptoSign,
  type KeyObject,
} from "node:crypto";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import * as fs from "node:fs";
import * as fsPromises from "node:fs/promises";
import * as childProcess from "node:child_process";
import http, { createServer, request, type Server } from "node:http";
import { createRequire } from "node:module";
import net, {
  createServer as createTCPServer,
  getDefaultAutoSelectFamilyAttemptTimeout,
  type AddressInfo,
} from "node:net";
import os from "node:os";
import path from "node:path";

import { buildSync } from "esbuild";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  ACTIVE_KIT_RECORD_SCHEMA,
  activeKitFilePath,
  currentKitTarget,
  localmodelsToolsRoot,
  writeActiveKitRecord,
} from "@linger/local-installation/localmodels-active";
import { localmodelsToolEnvironment } from "@linger/local-installation/localmodels-computer";
import * as localmodelsTool from "@linger/local-installation/localmodels-tool";

import { CredentialStore } from "./computer-credential.js";
import {
  ComputerDaemonModule,
  DAEMON_STOP_GRACE_MS,
  DAEMON_STOP_TIMEOUT_MS,
  TOKEN_ENV,
  connectionState,
  daemonConfig,
  daemonEnvironment,
  probeDaemonBrowserTakeoverBridgeSupport,
  restartDelay,
  spawnDaemon,
  terminateDaemonChild,
  type ComputerDaemonOptions,
  type DaemonChild,
} from "./computer-daemon.js";
import { ConfigStore } from "./config.js";
import { LocalServerModule } from "./local-server.js";
import { EventBus, type ModuleContext } from "./modules.js";
import { openDaemonProxy } from "./system-proxy.js";
import type {
  SystemPermission,
  SystemPermissionId,
} from "./system-permissions.js";

vi.mock("node:fs", { spy: true });
vi.mock("node:fs/promises", { spy: true });
vi.mock("node:child_process", { spy: true });
vi.mock("@linger/local-installation/localmodels-tool", { spy: true });

const TOKEN = "sr1.test-credential-0123456789abcdefghij";

class FakeChild implements DaemonChild {
  readonly exits: ((code: number | null, reason?: string) => void)[] = [];
  readonly lines: ((line: string) => void)[] = [];
  // Lines written to the daemon's stdin.
  readonly written: unknown[] = [];
  failWrites = false;
  stopped = false;
  killed = false;
  constructor(
    readonly configFile: string,
    readonly env: Record<string, string>,
  ) {}
  onExit(listener: (code: number | null, reason?: string) => void): void {
    this.exits.push(listener);
  }
  onLine(listener: (line: string) => void): void {
    this.lines.push(listener);
  }
  write(line: string): void {
    if (this.failWrites) throw new Error("EPIPE");
    this.written.push(JSON.parse(line));
  }
  send(message: object): void {
    for (const listener of this.lines) listener(JSON.stringify(message));
  }
  stop(): void {
    this.stopped = true;
    this.exit(0);
  }
  kill(): void {
    this.killed = true;
  }
  status(gateway: string, active = 0, modelInvokes?: number): void {
    const line = JSON.stringify({
      type: "status",
      gateway_state: gateway,
      active_operations: active,
      ...(modelInvokes !== undefined
        ? { active_model_invokes: modelInvokes }
        : {}),
    });
    for (const listener of this.lines) listener(line);
  }
  exit(code: number | null, reason?: string): void {
    for (const listener of this.exits.splice(0)) listener(code, reason);
  }
}

const setup = (
  options: {
    createEmbeddedDriver?: ComputerDaemonOptions["createEmbeddedDriver"];
    enrolled?: boolean;
    credential?: boolean;
    env?: Record<string, string> | Promise<Record<string, string>>;
    permissions?: ComputerDaemonOptions["permissions"];
    relaunch?: () => void;
    protect?: ComputerDaemonOptions["protect"];
    devLocalmodels?: ComputerDaemonOptions["devLocalmodels"];
    resolveProxy?: ComputerDaemonOptions["resolveProxy"];
    localmodelsKit?: ComputerDaemonOptions["localmodelsKit"];
    daemonExecutable?: ComputerDaemonOptions["daemonExecutable"];
    resolveBrowserTakeoverBridge?: ComputerDaemonOptions["resolveBrowserTakeoverBridge"];
    supportsBrowserTakeoverBridge?: ComputerDaemonOptions["supportsBrowserTakeoverBridge"];
    reconcileLocalmodelsRuntime?: ComputerDaemonOptions["reconcileLocalmodelsRuntime"];
  } = {},
) => {
  const directory = mkdtempSync(path.join(os.tmpdir(), "computer-daemon-"));
  const config = new ConfigStore(path.join(directory, "config.json"));
  if (options.enrolled !== false)
    config.update({
      computerId: "computer-1",
      tenantId: "tenant-1",
      displayName: "Studio Mac",
      workspaceGrants: [
        {
          grantId: "grant-1",
          path: "/Users/me/Linger",
          label: "Linger",
          access: "read_write",
          createdAt: "2026-11-01T00:00:00Z",
        },
      ],
    });
  const credentials = new CredentialStore(
    path.join(directory, "credential.json"),
  );
  if (options.credential !== false)
    credentials.write({
      computerId: "computer-1",
      gatewayUrl: "wss://linger.example/v1/runner-gateway",
      token: TOKEN,
    });
  const children: FakeChild[] = [];
  const bus = new EventBus();
  const ctx: ModuleContext = {
    config,
    bus,
    log: { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
    get: () => {
      throw new Error("unused");
    },
  };
  const spawn = vi.fn<ComputerDaemonOptions["spawn"]>((configFile, env) => {
    const child = new FakeChild(configFile, env);
    children.push(child);
    return child;
  });
  const daemon = new ComputerDaemonModule({
    spawn,
    createEmbeddedDriver: options.createEmbeddedDriver,
    credentials,
    directory: path.join(directory, "computer"),
    teamhubCliDirectory: "/Applications/Linger.app/teamhub-cli",
    env: options.env ?? { HOME: "/Users/me", LINGER_CODEX_PATH: "/opt/codex" },
    ...(options.permissions ? { permissions: options.permissions } : {}),
    ...(options.relaunch ? { relaunch: options.relaunch } : {}),
    ...(options.protect ? { protect: options.protect } : {}),
    ...(options.devLocalmodels
      ? { devLocalmodels: options.devLocalmodels }
      : {}),
    ...(options.resolveProxy ? { resolveProxy: options.resolveProxy } : {}),
    ...(options.localmodelsKit
      ? { localmodelsKit: options.localmodelsKit }
      : {}),
    ...(options.daemonExecutable
      ? { daemonExecutable: options.daemonExecutable }
      : {}),
    ...(options.resolveBrowserTakeoverBridge
      ? { resolveBrowserTakeoverBridge: options.resolveBrowserTakeoverBridge }
      : {}),
    ...(options.supportsBrowserTakeoverBridge
      ? { supportsBrowserTakeoverBridge: options.supportsBrowserTakeoverBridge }
      : {}),
    ...(options.reconcileLocalmodelsRuntime
      ? { reconcileLocalmodelsRuntime: options.reconcileLocalmodelsRuntime }
      : {}),
  });
  return { daemon, ctx, bus, config, children, credentials, directory, spawn };
};

afterEach(() => {
  vi.useRealTimers();
});

describe("ComputerDaemonModule", () => {
  const hostDriver = (socket = "/tmp/host/driver.sock") => ({
    socket,
    start: vi.fn(async () => {}),
    stop: vi.fn(async () => {}),
  });

  it.each([
    { enrolled: false, credential: true },
    { enrolled: true, credential: false },
  ])("does not create an idle driver for %o", async (options) => {
    const create = vi.fn(() => hostDriver());
    const { daemon, ctx, children } = setup({
      ...options,
      createEmbeddedDriver: create,
    });
    await daemon.start(ctx);
    expect(create).not.toHaveBeenCalled();
    expect(children).toHaveLength(0);
    await daemon.stop();
  });

  it("selects embedded from the first daemon and retires its driver on exit and unenrollment", async () => {
    const first = hostDriver(),
      second = hostDriver("/tmp/new/driver.sock");
    const create = vi
      .fn()
      .mockReturnValueOnce(first)
      .mockReturnValueOnce(second);
    const { daemon, ctx, bus, config, children } = setup({
      createEmbeddedDriver: create,
    });
    await daemon.start(ctx);
    await vi.waitFor(() => expect(children).toHaveLength(1));
    const desktop = () =>
      JSON.parse(readFileSync(children.at(-1)!.configFile, "utf8")).desktop;
    expect(desktop()).toMatchObject({ cua_socket: first.socket });
    children[0]!.exit(1);
    expect(first.stop).toHaveBeenCalledOnce();
    await vi.waitFor(() => expect(children).toHaveLength(2), { timeout: 3000 });
    expect(desktop()).toMatchObject({ cua_socket: second.socket });
    children[1]!.status("connected", 1);
    bus.emit("grants.changed");
    config.update({ computerId: undefined });
    bus.emit("computer.changed", undefined);
    await vi.waitFor(() => expect(second.stop).toHaveBeenCalledOnce());
    expect(create).toHaveBeenCalledTimes(2);
    await daemon.stop();
  });

  it("drops an in-flight driver startup when enrollment is cleared", async () => {
    let ready!: () => void;
    const driver = hostDriver();
    driver.start.mockImplementation(
      () =>
        new Promise<void>((resolve) => {
          ready = resolve;
        }),
    );
    const { daemon, ctx, children, bus, config } = setup({
      createEmbeddedDriver: () => driver,
    });
    await daemon.start(ctx);
    expect(driver.start).toHaveBeenCalledOnce();
    config.update({ computerId: undefined });
    bus.emit("computer.changed", undefined);
    await vi.waitFor(() => expect(driver.stop).toHaveBeenCalledOnce());
    ready();
    await new Promise((resolve) => setImmediate(resolve));
    expect(children).toHaveLength(0);
    await daemon.stop();
  });

  it("starts the daemon with its config and the credential in the environment", async () => {
    const { daemon, ctx, children } = setup();
    await daemon.start(ctx);
    expect(children).toHaveLength(1);
    const [child] = children;
    expect(child!.env).toEqual({
      HOME: "/Users/me",
      LINGER_CODEX_PATH: "/opt/codex",
      LINGER_LOCALMODELS_UPDATE_CHANNEL: "stable",
      [TOKEN_ENV]: TOKEN,
    });
    if (process.platform !== "win32")
      expect(statSync(child!.configFile).mode & 0o777).toBe(0o600);
    const written = readFileSync(child!.configFile, "utf8");
    // The credential stays out of the config file.
    expect(written).not.toContain(TOKEN);
    expect(JSON.parse(written)).toEqual({
      runner_id: "computer-1",
      display_name: "Studio Mac",
      gateway: {
        url: "wss://linger.example/v1/runner-gateway",
        token_env: TOKEN_ENV,
      },
      state_directory: path.join(path.dirname(child!.configFile), "state"),
      runtime_paths: { codex: "/opt/codex" },
      workspace_grants: [
        {
          grant_id: "grant-1",
          label: "Linger",
          tenant_id: "tenant-1",
          root_path: "/Users/me/Linger",
          mode: "workspace-write",
          scope: "owner",
        },
      ],
      desktop: {
        teamhub_cli_directory: "/Applications/Linger.app/teamhub-cli",
      },
    });
    expect(daemon.state()).toBe("starting");
    expect(daemon.connection()).toBe("connecting");
  });

  it("names no localmodels base directory before it starts or without a localmodels tool", async () => {
    const { daemon, ctx, config } = setup();
    expect(daemon.localmodelsBaseDirectory()).toBeUndefined();
    // A base directory alone does not make a localmodels tool for the daemon.
    config.update({
      runtimeEnvironment: { LINGER_LOCALMODELS_BASE_DIR: "/opt/models" },
    });
    await daemon.start(ctx);
    expect(daemon.localmodelsBaseDirectory()).toBeUndefined();
    await daemon.stop();
  });

  it("writes local_models from devLocalmodels even without Quick Install runtimeEnvironment", async () => {
    const devHome = mkdtempSync(path.join(os.tmpdir(), "desktop-dev-home-"));
    const devPython = path.join(devHome, "lab", ".venv", "bin", "python");
    const devModule = path.join(devHome, "lab");
    const stateDirectory = path.join(
      devHome,
      "runtime",
      "localmodels",
      "state",
    );
    const baseDirectory = path.join(
      devHome,
      "runtime",
      "localmodels",
      "models",
    );
    const { daemon, ctx, children } = setup({
      devLocalmodels: {
        python: devPython,
        moduleDirectory: devModule,
        stateDirectory,
        baseDirectory,
      },
    });
    try {
      await daemon.start(ctx);
      await vi.waitFor(() => expect(children).toHaveLength(1));
      const written = JSON.parse(readFileSync(children[0]!.configFile, "utf8"));
      expect(written.local_models).toEqual({
        python: devPython,
        module_directory: devModule,
        state_directory: stateDirectory,
        base_directory: baseDirectory,
      });
    } finally {
      await daemon.stop();
      rmSync(devHome, { recursive: true, force: true });
    }
  });

  it("overrides python and module_directory when devLocalmodels is active over an installed runtimeEnvironment", async () => {
    const devHome = mkdtempSync(path.join(os.tmpdir(), "desktop-dev-home-"));
    const customState = path.join(devHome, "custom-state");
    const customModels = path.join(devHome, "custom-models");
    const devPython = path.join(devHome, "lab", ".venv", "bin", "python");
    const devModule = path.join(devHome, "lab");
    const { daemon, ctx, config, children } = setup({
      devLocalmodels: {
        python: devPython,
        moduleDirectory: devModule,
        stateDirectory: path.join(devHome, "runtime", "localmodels", "state"),
        baseDirectory: path.join(devHome, "runtime", "localmodels", "models"),
      },
    });
    config.update({
      runtimeEnvironment: {
        LINGER_LOCALMODELS_PYTHON: path.join(devHome, "kit", "python"),
        LINGER_LOCALMODELS_MODULE_DIR: path.join(devHome, "kit", "mod"),
        LINGER_LOCALMODELS_STATE: customState,
        LINGER_LOCALMODELS_BASE_DIR: customModels,
      },
    });
    try {
      await daemon.start(ctx);
      await vi.waitFor(() => expect(children).toHaveLength(1));
      const written = JSON.parse(readFileSync(children[0]!.configFile, "utf8"));
      expect(written.local_models).toEqual({
        python: devPython,
        module_directory: devModule,
        state_directory: customState,
        base_directory: customModels,
      });
      // The Models page opens the folder the daemon actually runs with.
      expect(daemon.localmodelsBaseDirectory()).toBe(customModels);
    } finally {
      await daemon.stop();
      rmSync(devHome, { recursive: true, force: true });
    }
  });

  it("runs the runtime the local server's installer set up", async () => {
    const { daemon, ctx, bus, config, children } = setup();
    await daemon.start(ctx);
    // Saved before enrolling, whose computer change restarts the daemon.
    config.update({
      runtimeEnvironment: {
        LINGER_PI_PATH: "/home/me/.linger/runtime/pi/pi",
        PI_CODING_AGENT_DIR: "/home/me/.linger/runtime/pi-agent",
        CODEX_HOME: "relative/is/ignored",
      },
      preferredRuntime: "pi",
    });
    bus.emit("computer.changed", "computer-1");
    await vi.waitFor(() => expect(children).toHaveLength(2));
    const child = children[1]!;
    expect(child.env).toEqual({
      HOME: "/Users/me",
      LINGER_CODEX_PATH: "/opt/codex",
      LINGER_PI_PATH: "/home/me/.linger/runtime/pi/pi",
      PI_CODING_AGENT_DIR: "/home/me/.linger/runtime/pi-agent",
      LINGER_LOCALMODELS_UPDATE_CHANNEL: "stable",
      [TOKEN_ENV]: TOKEN,
    });
    const written = JSON.parse(readFileSync(child.configFile, "utf8"));
    expect(written.runtime_paths).toEqual({
      codex: "/opt/codex",
      pi: "/home/me/.linger/runtime/pi/pi",
    });
    expect(written.preferred_runtime).toBe("pi");
  });

  it("names the localmodels tool and restarts when the installer reports it", async () => {
    const { daemon, ctx, bus, config, children } = setup();
    await daemon.start(ctx);
    bus.emit("computer.changed", "computer-1");
    await vi.waitFor(() => expect(children).toHaveLength(2));
    expect(
      JSON.parse(readFileSync(children[1]!.configFile, "utf8")).local_models,
    ).toBeUndefined();
    config.update({
      runtimeEnvironment: {
        LINGER_LOCALMODELS_PYTHON:
          "/home/me/.linger/tools/localmodels/kit/python3",
        LINGER_LOCALMODELS_MODULE_DIR: "/home/me/.linger/tools/localmodels/kit",
        LINGER_LOCALMODELS_STATE: "/home/me/.linger/runtime/localmodels/state",
        LINGER_LOCALMODELS_BASE_DIR:
          "/home/me/.linger/runtime/localmodels/models",
      },
    });
    bus.emit("computer.runtime");
    await vi.waitFor(() => expect(children).toHaveLength(3));
    expect(
      JSON.parse(readFileSync(children[2]!.configFile, "utf8")).local_models,
    ).toEqual({
      python: "/home/me/.linger/tools/localmodels/kit/python3",
      module_directory: "/home/me/.linger/tools/localmodels/kit",
      state_directory: "/home/me/.linger/runtime/localmodels/state",
      base_directory: "/home/me/.linger/runtime/localmodels/models",
    });
  });

  it("takes Windows runtime paths and replaces inherited names in any case", () => {
    const env = daemonEnvironment(
      {
        Path: "C:\\Windows",
        Codex_Home: "C:\\Users\\me\\.codex",
        LINGER_CODEX_PATH: "C:\\old\\codex.exe",
      },
      {
        LINGER_CODEX_PATH: "C:\\Users\\me\\.linger\\runtime\\codex\\codex.exe",
        CODEX_HOME: "C:\\Users\\me\\.linger\\codex-home",
        LINGER_PI_PATH: "\\\\server\\share\\pi.exe",
        CLAUDE_CONFIG_DIR: "relative\\claude",
      },
      path.win32,
    );
    expect(env).toEqual({
      Path: "C:\\Windows",
      LINGER_CODEX_PATH: "C:\\Users\\me\\.linger\\runtime\\codex\\codex.exe",
      CODEX_HOME: "C:\\Users\\me\\.linger\\codex-home",
      LINGER_PI_PATH: "\\\\server\\share\\pi.exe",
    });
    const config = daemonConfig(
      new ConfigStore(
        path.join(mkdtempSync(path.join(os.tmpdir(), "cfg-")), "c.json"),
      ).get(),
      { computerId: "c", gatewayUrl: "wss://x", token: TOKEN },
      {
        directory: "C:\\Users\\me\\AppData\\Linger\\computer",
        env: {
          ...env,
          LINGER_CLAUDE_PATH: "claude.exe",
          LINGER_ANTIGRAVITY_PATH: "C:\\tools\\agy.exe",
        },
        platformPath: path.win32,
      },
    );
    expect(config.runtime_paths).toEqual({
      antigravity: "C:\\tools\\agy.exe",
      codex: "C:\\Users\\me\\.linger\\runtime\\codex\\codex.exe",
      pi: "\\\\server\\share\\pi.exe",
    });
    expect(config.state_directory).toBe(
      "C:\\Users\\me\\AppData\\Linger\\computer\\state",
    );
  });

  it("launches once the login shell environment is resolved", async () => {
    let resolve: (env: Record<string, string>) => void = () => {};
    const env = new Promise<Record<string, string>>((done) => (resolve = done));
    const { daemon, ctx, children } = setup({ env });
    await daemon.start(ctx);
    expect(children).toHaveLength(0);
    resolve({ HOME: "/Users/me", PATH: "/opt/homebrew/bin:/usr/bin" });
    await env;
    expect(children).toHaveLength(1);
    expect(children[0]!.env).toEqual({
      HOME: "/Users/me",
      PATH: "/opt/homebrew/bin:/usr/bin",
      LINGER_LOCALMODELS_UPDATE_CHANNEL: "stable",
      [TOKEN_ENV]: TOKEN,
    });
  });

  it("follows the status the daemon reports", async () => {
    const { daemon, ctx, bus, children } = setup();
    const activity: number[] = [];
    const modelActivity: number[] = [];
    bus.on("runtime.activity", (running) => activity.push(running));
    bus.on("runtime.model_activity", (running) => modelActivity.push(running));
    await daemon.start(ctx);
    children[0]!.status("connected", 2);
    expect(daemon.state()).toBe("ready");
    expect(daemon.connection()).toBe("online");
    expect(daemon.running()).toBe(2);
    // An older daemon that omits active_model_invokes defaults to 0.
    expect(daemon.modelInvokes()).toBe(0);
    children[0]!.status("connected", 2, 3);
    expect(daemon.running()).toBe(2);
    expect(daemon.modelInvokes()).toBe(3);
    children[0]!.status("upgrade-required", 0, 0);
    expect(daemon.connection()).toBe("upgrade_required");
    children[0]!.status("identity-conflict");
    expect(daemon.connection()).toBe("identity_conflict");
    expect(activity).toEqual([2, 0]);
    expect(modelActivity).toEqual([3, 0]);
  });

  it("resets background model activity when the daemon exits or stops", async () => {
    const { daemon, ctx, bus, children } = setup();
    const modelActivity: number[] = [];
    bus.on("runtime.model_activity", (running) => modelActivity.push(running));
    await daemon.start(ctx);
    children[0]!.status("connected", 0, 2);
    expect(daemon.modelInvokes()).toBe(2);
    children[0]!.exit(1);
    expect(daemon.modelInvokes()).toBe(0);
    expect(modelActivity).toEqual([2, 0]);
    await daemon.stop();
  });

  it("restarts on grant changes without waiting on background model invokes", async () => {
    const { daemon, ctx, bus, children } = setup();
    await daemon.start(ctx);
    children[0]!.status("connected", 0, 2);
    bus.emit("grants.changed");
    await vi.waitFor(() => expect(children).toHaveLength(2));
    expect(children[0]!.stopped).toBe(true);
    expect(daemon.modelInvokes()).toBe(0);
  });

  it("stays stopped until this computer is connected", async () => {
    const { daemon, ctx, children } = setup({ enrolled: false });
    await daemon.start(ctx);
    expect(children).toHaveLength(0);
    expect(daemon.connection()).toBe("disconnected");
  });

  it("asks to reconnect without a credential for this computer", async () => {
    const { daemon, ctx, children } = setup({ credential: false });
    await daemon.start(ctx);
    expect(children).toHaveLength(0);
    expect(daemon.connection()).toBe("auth_failed");
    expect(daemon.state()).toBe("stopped");
  });

  it("protects its directory before the first launch writes the config", async () => {
    let finish: () => void = () => {};
    const protect = vi.fn(
      () => new Promise<void>((resolve) => (finish = resolve)),
    );
    const { daemon, ctx, children, directory } = setup({ protect });
    await daemon.start(ctx);
    const computer = path.join(directory, "computer");
    expect(protect).toHaveBeenCalledWith([
      computer,
      path.join(computer, "state"),
    ]);
    expect(children).toHaveLength(0);
    expect(() => statSync(path.join(computer, "config.json"))).toThrow();
    finish();
    await vi.waitFor(() => expect(children).toHaveLength(1));
    expect(ctx.log.info).toHaveBeenCalledWith(
      "computer_daemon.protected",
      expect.anything(),
    );
  });

  it("still launches when protecting fails, so the daemon names the path", async () => {
    const protect = vi.fn(() => Promise.reject(new Error("access denied")));
    const { daemon, ctx, children } = setup({ protect });
    await daemon.start(ctx);
    await vi.waitFor(() => expect(children).toHaveLength(1));
    expect(ctx.log.warn).toHaveBeenCalledWith(
      "computer_daemon.protect_failed",
      {
        error: "Error: access denied",
      },
    );
  });

  it("reports why a daemon that cannot start keeps exiting", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    const { daemon, ctx, bus, children } = setup();
    const failures: (string | undefined)[] = [];
    bus.on("computer.failed", (reason) => failures.push(reason));
    await daemon.start(ctx);
    const reason =
      "read Computer config: private path grants access to another user (S-1-5-11)";
    for (let attempt = 1; attempt < 3; attempt++) {
      children.at(-1)!.exit(1, reason);
      expect(daemon.failure()).toBeUndefined();
      vi.advanceTimersByTime(restartDelay(attempt));
    }
    children.at(-1)!.exit(1, reason);
    expect(daemon.failure()).toBe(reason);
    expect(ctx.log.warn).toHaveBeenCalledWith("computer_daemon.exited", {
      code: 1,
      restart_in_ms: restartDelay(3),
      reason,
    });
    vi.advanceTimersByTime(restartDelay(3));
    children.at(-1)!.status("connected");
    expect(daemon.failure()).toBeUndefined();
    expect(failures).toEqual([reason, undefined]);
  });

  it("does not count exits of a daemon that ran", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    const { daemon, ctx, children } = setup();
    await daemon.start(ctx);
    for (let attempt = 1; attempt <= 3; attempt++) {
      children.at(-1)!.status("connected");
      children.at(-1)!.exit(1, "panic");
      vi.advanceTimersByTime(restartDelay(attempt));
    }
    expect(daemon.failure()).toBeUndefined();
  });

  it("retries after a restart whose launch could not read its credential", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    const { daemon, ctx, bus, children, credentials } = setup();
    await daemon.start(ctx);
    expect(children).toHaveLength(1);
    const read = vi.spyOn(credentials, "read").mockImplementation(() => {
      throw new Error("EACCES reading credential");
    });
    bus.emit("grants.changed");
    await new Promise((resolve) => setImmediate(resolve));
    expect(children).toHaveLength(1);
    expect(daemon.state()).toBe("crashed");
    expect(ctx.log.warn).toHaveBeenCalledWith(
      "computer_daemon.launch_failed",
      expect.objectContaining({ restart_in_ms: restartDelay(1) }),
    );
    read.mockRestore();
    vi.advanceTimersByTime(restartDelay(1));
    expect(children).toHaveLength(2);
    children[1]!.status("connected");
    expect(daemon.state()).toBe("ready");
  });

  it("reports why launches keep failing without a child", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    const { daemon, ctx, bus, children, credentials } = setup();
    await daemon.start(ctx);
    expect(children).toHaveLength(1);
    vi.spyOn(credentials, "read").mockImplementation(() => {
      throw new Error("EACCES reading credential");
    });
    bus.emit("computer.changed", "computer-1");
    await new Promise((resolve) => setImmediate(resolve));
    for (let attempt = 1; attempt <= 2; attempt++) {
      expect(daemon.failure()).toBeUndefined();
      vi.advanceTimersByTime(restartDelay(attempt));
      expect(children).toHaveLength(1);
    }
    expect(daemon.failure()).toContain("EACCES");
  });

  it("shares backoff and the startup failure threshold across spawn errors and exits", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    const { daemon, ctx, children, credentials, directory, spawn } = setup();
    const logs = path.join(directory, "logs");
    writeFileSync(logs, "");
    spawn.mockImplementationOnce(
      spawnDaemon(process.execPath, path.join(logs, "computer-daemon.log")),
    );
    try {
      await daemon.start(ctx);
      expect(children).toHaveLength(0);
      expect(daemon.state()).toBe("crashed");
      expect(daemon.connection()).toBe("disconnected");
      expect(daemon.failure()).toBeUndefined();
      expect(ctx.log.warn).toHaveBeenCalledWith(
        "computer_daemon.launch_failed",
        {
          error: expect.stringContaining(logs),
          restart_in_ms: restartDelay(1),
        },
      );
      vi.advanceTimersByTime(restartDelay(1));
      expect(children).toHaveLength(1);
      children[0]!.exit(1);
      expect(daemon.failure()).toBeUndefined();
      expect(ctx.log.warn).toHaveBeenCalledWith("computer_daemon.exited", {
        code: 1,
        restart_in_ms: restartDelay(2),
      });

      const credential = credentials.read()!;
      credentials.write({ ...credential, token: `${TOKEN}\0` });
      spawn.mockImplementationOnce(
        spawnDaemon(
          process.execPath,
          path.join(directory, "computer-daemon.log"),
        ),
      );
      vi.advanceTimersByTime(restartDelay(2));
      expect(children).toHaveLength(1);
      expect(daemon.state()).toBe("crashed");
      expect(daemon.failure()).toBe(
        "Invalid daemon launch argument (ERR_INVALID_ARG_VALUE)",
      );
      expect(ctx.log.warn).toHaveBeenCalledWith(
        "computer_daemon.launch_failed",
        {
          error: daemon.failure(),
          restart_in_ms: restartDelay(3),
        },
      );
      expect(JSON.stringify(vi.mocked(ctx.log.warn).mock.calls)).not.toContain(
        TOKEN,
      );

      credentials.write(credential);
      vi.advanceTimersByTime(restartDelay(3));
      expect(children).toHaveLength(2);
      children[1]!.status("connected");
      expect(daemon.connection()).toBe("online");
      expect(daemon.failure()).toBeUndefined();
    } finally {
      await daemon.stop();
      rmSync(logs);
    }
  });

  it("keeps only the latest backoff across queued restarts", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    const { daemon, ctx, bus, children, credentials } = setup();
    await daemon.start(ctx);
    const child = children[0]!;
    const stop = vi.spyOn(child, "stop").mockImplementation(() => {});
    bus.emit("grants.changed");
    await new Promise((resolve) => setImmediate(resolve));
    expect(stop).toHaveBeenCalledOnce();

    bus.emit("computer.changed", "computer-1");
    await new Promise((resolve) => setImmediate(resolve));
    const read = vi.spyOn(credentials, "read").mockImplementation(() => {
      throw new Error("EACCES reading credential");
    });
    child.exit(0);
    await new Promise((resolve) => setImmediate(resolve));
    expect(read).toHaveBeenCalledTimes(2);
    expect(daemon.state()).toBe("crashed");
    expect(vi.getTimerCount()).toBe(1);

    read.mockRestore();
    vi.advanceTimersByTime(restartDelay(1));
    expect(children).toHaveLength(1);
    vi.advanceTimersByTime(restartDelay(2) - restartDelay(1));
    expect(children).toHaveLength(2);
    children[1]!.status("connected");
    expect(daemon.connection()).toBe("online");
  });

  it("restarts a crashed daemon with backoff", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    const { daemon, ctx, children } = setup();
    await daemon.start(ctx);
    children[0]!.exit(1);
    expect(daemon.state()).toBe("crashed");
    vi.advanceTimersByTime(restartDelay(1));
    expect(children).toHaveLength(2);
    children[1]!.exit(1);
    vi.advanceTimersByTime(restartDelay(2) - 1);
    expect(children).toHaveLength(2);
    vi.advanceTimersByTime(1);
    expect(children).toHaveLength(3);
  });

  it("applies new folders once running tasks finish", async () => {
    const { daemon, ctx, bus, children } = setup();
    await daemon.start(ctx);
    children[0]!.status("connected", 1);
    bus.emit("grants.changed");
    await new Promise((resolve) => setImmediate(resolve));
    expect(children[0]!.stopped).toBe(false);
    children[0]!.status("connected", 0);
    await vi.waitFor(() => expect(children).toHaveLength(2));
    expect(children[0]!.stopped).toBe(true);
  });

  it("stops the daemon by closing its stdin", async () => {
    const { daemon, ctx, children } = setup();
    await daemon.start(ctx);
    await daemon.stop();
    expect(children[0]!.stopped).toBe(true);
    expect(children[0]!.killed).toBe(false);
    expect(daemon.state()).toBe("stopped");
    expect(daemon.connection()).toBe("disconnected");
  });
});

const PERMISSIONS: SystemPermission[] = [
  { id: "screen_recording", state: "denied", relaunch_required: false },
  { id: "accessibility", state: "granted", relaunch_required: false },
];

const fakePermissions = () => {
  const calls: string[] = [];
  return {
    calls,
    permissions: {
      status: () => PERMISSIONS,
      prompt: async (id: SystemPermissionId) => {
        calls.push(`prompt ${id}`);
        return PERMISSIONS;
      },
      openSettings: async (id: SystemPermissionId) => {
        calls.push(`settings ${id}`);
        if (id === "accessibility") throw new Error("no handler");
        return PERMISSIONS;
      },
    },
  };
};

describe("ComputerDaemonModule permission requests", () => {
  const started = async (
    options: { relaunch?: () => void; permissions?: boolean } = {},
  ) => {
    const fake = fakePermissions();
    const context = setup({
      ...(options.permissions === false
        ? {}
        : { permissions: fake.permissions }),
      ...(options.relaunch ? { relaunch: options.relaunch } : {}),
    });
    await context.daemon.start(context.ctx);
    return { ...context, child: context.children[0]!, calls: fake.calls };
  };
  const answered = async (child: FakeChild, count: number) => {
    await vi.waitFor(() => expect(child.written).toHaveLength(count));
    return child.written;
  };

  it("prepares the desktop Kit only on explicit daemon request", async () => {
    const tool = { python: "/kit/python", module_dir: "/kit/module" };
    const prepareLocalmodelsKit = vi.fn(async () => tool);
    const home = path.resolve("quick-install");
    const { daemon, ctx, children } = setup({
      localmodelsKit: { home, prepareLocalmodelsKit },
      env: {
        LINGER_LOCALMODELS_STATE:
          localmodelsTool.localmodelsStateDirectory(home),
      },
    });
    await daemon.start(ctx);
    const child = children[0]!;
    expect(child.written).toEqual([
      { type: "hello", features: ["localmodels.prepare.v1"] },
    ]);
    expect(prepareLocalmodelsKit).not.toHaveBeenCalled();
    child.send({ type: "localmodels.prepare", id: "kit" });
    expect((await answered(child, 2))[1]).toEqual({
      type: "localmodels.prepared",
      id: "kit",
      ok: true,
      ...tool,
    });
  });

  it.each([
    undefined,
    path.resolve("other", "runtime", "localmodels", "state"),
  ])(
    "keeps the daemon's own Kit installer for a separate model state (%s)",
    async (state) => {
      const prepareLocalmodelsKit = vi.fn(async () => undefined);
      const { daemon, ctx, children } = setup({
        localmodelsKit: {
          home: path.resolve("quick-install"),
          prepareLocalmodelsKit,
        },
        env: state ? { LINGER_LOCALMODELS_STATE: state } : {},
      });
      await daemon.start(ctx);
      const child = children[0]!;
      expect(child.written).toEqual([]);
      child.send({ type: "localmodels.prepare", id: "kit" });
      expect(prepareLocalmodelsKit).not.toHaveBeenCalled();
    },
  );

  it("offers the permissions feature once after spawn", async () => {
    const { child } = await started();
    expect(child.written).toEqual([
      { type: "hello", features: ["permissions.v1"] },
    ]);
  });

  it("sends no hello without the app's permissions", async () => {
    const { child } = await started({ permissions: false });
    expect(child.written).toEqual([]);
    child.send({ type: "permission.request", id: "r1", op: "status" });
    expect((await answered(child, 1))[0]).toEqual({
      type: "permission.response",
      id: "r1",
      ok: false,
      error: "unsupported",
    });
  });

  it("answers each request with the current permissions", async () => {
    const { child, calls } = await started();
    child.send({ type: "permission.request", id: "r1", op: "status" });
    child.send({
      type: "permission.request",
      id: "r2",
      op: "prompt",
      permission: "screen_recording",
    });
    const written = await answered(child, 3);
    expect(written.slice(1)).toEqual([
      {
        type: "permission.response",
        id: "r1",
        ok: true,
        permissions: PERMISSIONS,
      },
      {
        type: "permission.response",
        id: "r2",
        ok: true,
        permissions: PERMISSIONS,
      },
    ]);
    expect(calls).toEqual(["prompt screen_recording"]);
  });

  it("reports failures and unknown requests with a short code", async () => {
    const { child } = await started();
    child.send({
      type: "permission.request",
      id: "r1",
      op: "open_settings",
      permission: "accessibility",
    });
    child.send({ type: "permission.request", id: "r2", op: "erase" });
    child.send({
      type: "permission.request",
      id: "r3",
      op: "prompt",
      permission: "camera",
    });
    child.send({ type: "permission.request", id: "r4", op: "relaunch" });
    const written = await answered(child, 5);
    expect(
      Object.fromEntries(
        written
          .slice(1)
          .map((m) => [
            (m as { id: string }).id,
            (m as { error: string }).error,
          ]),
      ),
    ).toEqual({
      r1: "failed",
      r2: "unsupported",
      r3: "invalid_permission",
      r4: "unsupported",
    });
  });

  it("relaunches only after answering", async () => {
    const order: string[] = [];
    const { child } = await started({
      relaunch: () => order.push(`relaunch after ${child.written.length}`),
    });
    child.send({ type: "permission.request", id: "r1", op: "relaunch" });
    await vi.waitFor(() => expect(order).toHaveLength(1));
    expect(child.written[1]).toEqual({
      type: "permission.response",
      id: "r1",
      ok: true,
      permissions: PERMISSIONS,
    });
    expect(order).toEqual(["relaunch after 2"]);
  });

  it("survives a daemon that no longer reads its stdin", async () => {
    const { child, daemon } = await started();
    child.failWrites = true;
    child.send({ type: "permission.request", id: "r1", op: "status" });
    await new Promise((resolve) => setImmediate(resolve));
    child.status("connected", 1);
    expect(daemon.connection()).toBe("online");
    expect(daemon.running()).toBe(1);
  });
});

describe("connectionState", () => {
  it("maps Gateway states to the status the web app reads", () => {
    expect(connectionState("connected")).toBe("online");
    expect(connectionState("connecting")).toBe("connecting");
    expect(connectionState("authentication-failed")).toBe("auth_failed");
    expect(connectionState("upgrade-required")).toBe("upgrade_required");
    expect(connectionState("identity-conflict")).toBe("identity_conflict");
  });
});

describe("restartDelay", () => {
  it("doubles up to a minute", () => {
    expect([1, 2, 3, 8].map(restartDelay)).toEqual([
      1_000, 2_000, 4_000, 60_000,
    ]);
  });
});

it("keeps handling daemon status after the log disk fills up", async () => {
  const directory = mkdtempSync(path.join(os.tmpdir(), "spawn-daemon-"));
  const log = path.join(directory, "computer-daemon.log");
  const { createWriteStream } = fs;
  const { spawn } = childProcess;
  const openLog = vi.spyOn(fs, "createWriteStream").mockImplementationOnce(() =>
    createWriteStream(log, {
      fs: {
        open: fs.open,
        close: fs.close,
        write: (_fd, _buffer, _offset, _length, _position, callback) => {
          callback(
            Object.assign(new Error("no space left"), { code: "ENOSPC" }),
            0,
          );
        },
      },
    }),
  );
  const launch = vi.spyOn(childProcess, "spawn").mockImplementationOnce(() =>
    spawn(process.execPath, [
      "-e",
      `process.stderr.write("daemon started\\n");
       process.stdin.once("data", () => console.log('{"type":"status"}'));`,
    ]),
  );
  try {
    const child = spawnDaemon(process.execPath, log)("config.json", {});
    const stream = openLog.mock.results[0]!.value;
    await new Promise<void>((resolve) => stream.once("close", resolve));
    const status = new Promise<string>((resolve) => child.onLine(resolve));
    const exit = new Promise<number | null>((resolve) => child.onExit(resolve));
    child.write("status");
    await expect(status).resolves.toBe('{"type":"status"}');
    child.stop();
    await expect(exit).resolves.toBe(0);
  } finally {
    launch.mockRestore();
    openLog.mockRestore();
    rmSync(directory, { recursive: true, force: true });
  }
});

const closeWriteStream = async (
  stream: fs.WriteStream | undefined,
): Promise<void> => {
  if (!stream || stream.closed) return;
  const closed = new Promise<void>((resolve) => stream.once("close", resolve));
  if (!stream.destroyed) stream.destroy();
  await closed;
};

it("drains more than 64 KiB of stderr after ENOSPC without deadlocking and still captures exit reason", async () => {
  const directory = mkdtempSync(path.join(os.tmpdir(), "spawn-daemon-"));
  const log = path.join(directory, "computer-daemon.log");
  const { createWriteStream } = fs;
  const { spawn } = childProcess;
  const openLog = vi.spyOn(fs, "createWriteStream").mockImplementationOnce(() =>
    createWriteStream(log, {
      fs: {
        open: fs.open,
        close: fs.close,
        write: (_fd, _buffer, _offset, _length, _position, callback) => {
          callback(
            Object.assign(new Error("no space left"), { code: "ENOSPC" }),
            0,
          );
        },
      },
    }),
  );
  const launch = vi.spyOn(childProcess, "spawn").mockImplementationOnce(() =>
    spawn(
      process.execPath,
      [
        "-e",
        `const readline = require("node:readline");
         process.stderr.write("daemon started\\n");
         const chunk = "2026/11/17 20:26:26 INFO " + "x".repeat(4070) + "\\n";
         readline.createInterface({ input: process.stdin }).on("line", async (line) => {
           if (line === "burst") {
             for (let i = 0; i < 64; i++) {
               await new Promise((resolve, reject) =>
                 process.stderr.write(chunk, (err) => (err ? reject(err) : resolve())),
               );
             }
             console.log('{"type":"status"}');
           } else if (line === "crash") {
             process.stderr.write("fatal: disk full exit\\n", () => process.exit(1));
           }
         });`,
      ],
      { detached: process.platform !== "win32", windowsHide: true },
    ),
  );
  let child: DaemonChild | undefined;
  let stream: fs.WriteStream | undefined;
  let exited = false;
  try {
    child = spawnDaemon(process.execPath, log)("config.json", {});
    const logStream: fs.WriteStream = openLog.mock.results[0]!.value;
    stream = logStream;
    if (!logStream.closed) {
      await new Promise<void>((resolve) => logStream.once("close", resolve));
    }
    const status = new Promise<string>((resolve) => child!.onLine(resolve));
    const exit = new Promise<[number | null, string?]>((resolve) =>
      child!.onExit((...result) => {
        exited = true;
        resolve(result);
      }),
    );
    child.write("burst");
    await expect(status).resolves.toBe('{"type":"status"}');
    child.write("crash");
    await expect(exit).resolves.toEqual([1, "fatal: disk full exit"]);
  } finally {
    if (!exited) child?.kill();
    await closeWriteStream(stream);
    launch.mockRestore();
    openLog.mockRestore();
    rmSync(directory, { recursive: true, force: true });
  }
});

it("does not pause stderr or buffer unboundedly when the log stream stalls under backpressure", async () => {
  const directory = mkdtempSync(path.join(os.tmpdir(), "spawn-daemon-"));
  const log = path.join(directory, "computer-daemon.log");
  const { createWriteStream, write: realWrite } = fs;
  const { spawn } = childProcess;
  let released = false;
  const pendingWrites: (() => void)[] = [];
  const releaseWrites = (): void => {
    released = true;
    for (const resume of pendingWrites.splice(0)) resume();
  };
  const openLog = vi.spyOn(fs, "createWriteStream").mockImplementationOnce(() =>
    createWriteStream(log, {
      fs: {
        open: fs.open,
        close: fs.close,
        write: (fd, buffer, offset, length, position, callback) => {
          if (released) {
            realWrite(fd, buffer, offset, length, position, callback);
            return;
          }
          pendingWrites.push(() =>
            realWrite(fd, buffer, offset, length, position, callback),
          );
        },
      },
    }),
  );
  const launch = vi.spyOn(childProcess, "spawn").mockImplementationOnce(() =>
    spawn(
      process.execPath,
      [
        "-e",
        `const readline = require("node:readline");
         const chunk = "2026/11/17 20:26:26 INFO " + "y".repeat(4070) + "\\n";
         readline.createInterface({ input: process.stdin }).on("line", (line) => {
           if (line === "recover") {
             process.stderr.write(
               "2026/11/17 20:26:27 INFO post-stall-recovered\\n",
               () => process.exit(0),
             );
           }
         });
         (async () => {
           for (let i = 0; i < 384; i++) {
             await new Promise((resolve, reject) =>
               process.stderr.write(chunk, (err) => (err ? reject(err) : resolve())),
             );
           }
           console.log('{"type":"status"}');
         })();`,
      ],
      { detached: process.platform !== "win32", windowsHide: true },
    ),
  );
  let child: DaemonChild | undefined;
  let stream: fs.WriteStream | undefined;
  let exited = false;
  try {
    child = spawnDaemon(process.execPath, log)("config.json", {});
    const logStream: fs.WriteStream = openLog.mock.results[0]!.value;
    stream = logStream;
    const status = new Promise<string>((resolve) => child!.onLine(resolve));
    const exit = new Promise<number | null>((resolve) =>
      child!.onExit((code) => {
        exited = true;
        resolve(code);
      }),
    );
    await expect(status).resolves.toBe('{"type":"status"}');
    expect(logStream.writableLength).toBeGreaterThanOrEqual(1024 * 1024);
    expect(logStream.writableLength).toBeLessThanOrEqual(
      1024 * 1024 + 64 * 1024,
    );
    const drained =
      logStream.writableLength === 0
        ? Promise.resolve()
        : new Promise<void>((resolve) => logStream.once("drain", resolve));
    releaseWrites();
    await drained;
    expect(logStream.writableLength).toBe(0);
    child.write("recover");
    await expect(exit).resolves.toBe(0);
    expect(readFileSync(log, "utf8")).toContain("post-stall-recovered\n");
  } finally {
    releaseWrites();
    if (!exited) child?.kill();
    await closeWriteStream(stream);
    launch.mockRestore();
    openLog.mockRestore();
    rmSync(directory, { recursive: true, force: true });
  }
});

it("fires onExit after flush timeout when the log stream stays stalled on exit", async () => {
  const directory = mkdtempSync(path.join(os.tmpdir(), "spawn-daemon-"));
  const log = path.join(directory, "computer-daemon.log");
  const { createWriteStream } = fs;
  const { spawn } = childProcess;
  let released = false;
  const pendingWrites: (() => void)[] = [];
  const releaseWrites = (): void => {
    released = true;
    for (const resume of pendingWrites.splice(0)) resume();
  };
  const openLog = vi.spyOn(fs, "createWriteStream").mockImplementationOnce(() =>
    createWriteStream(log, {
      fs: {
        open: fs.open,
        close: fs.close,
        write: (_fd, _buffer, _offset, length, _position, callback) => {
          if (released) {
            process.nextTick(() => callback(null, length));
            return;
          }
          pendingWrites.push(() => callback(null, length));
        },
      },
    }),
  );
  const launch = vi.spyOn(childProcess, "spawn").mockImplementationOnce(() =>
    spawn(
      process.execPath,
      [
        "-e",
        `process.stderr.write("2026/11/17 20:26:26 INFO stalled\\n");
         process.stderr.write("fatal: stalled log exit\\n", () => process.exit(1));`,
      ],
      { detached: process.platform !== "win32", windowsHide: true },
    ),
  );
  let child: DaemonChild | undefined;
  let stream: fs.WriteStream | undefined;
  let exited = false;
  let exitCalls = 0;
  try {
    child = spawnDaemon(process.execPath, log, { logFlushTimeoutMs: 50 })(
      "config.json",
      {},
    );
    const logStream: fs.WriteStream = openLog.mock.results[0]!.value;
    stream = logStream;
    const exit = new Promise<[number | null, string?]>((resolve) =>
      child!.onExit((...result) => {
        exited = true;
        exitCalls += 1;
        resolve(result);
      }),
    );
    await expect(exit).resolves.toEqual([1, "fatal: stalled log exit"]);
    expect(logStream.destroyed).toBe(true);
    releaseWrites();
    await closeWriteStream(logStream);
    expect(exitCalls).toBe(1);
  } finally {
    releaseWrites();
    if (!exited) child?.kill();
    await closeWriteStream(stream);
    launch.mockRestore();
    openLog.mockRestore();
    rmSync(directory, { recursive: true, force: true });
  }
});

describe.skipIf(process.platform === "win32")("spawnDaemon", () => {
  it("reports the last stderr line as the exit reason", async () => {
    const directory = mkdtempSync(path.join(os.tmpdir(), "spawn-daemon-"));
    const executable = path.join(directory, "daemon");
    writeFileSync(
      executable,
      '#!/bin/sh\necho "starting" >&2\necho "read Computer config: denied" >&2\necho >&2\nexit 1\n',
    );
    chmodSync(executable, 0o755);
    const log = path.join(directory, "logs", "computer-daemon.log");
    const child = spawnDaemon(executable, log)("config.json", {});
    const [code, reason] = await new Promise<[number | null, string?]>(
      (resolve) => child.onExit((...exit) => resolve(exit)),
    );
    expect(code).toBe(1);
    expect(reason).toBe("read Computer config: denied");
    expect(readFileSync(log, "utf8")).toContain("starting\n");
  });

  const exitOf = async (script: string) => {
    const directory = mkdtempSync(path.join(os.tmpdir(), "spawn-daemon-"));
    const executable = path.join(directory, "daemon");
    writeFileSync(executable, `#!/bin/sh\n${script}`);
    chmodSync(executable, 0o755);
    const log = path.join(directory, "logs", "computer-daemon.log");
    const child = spawnDaemon(executable, log)("config.json", {});
    return new Promise<[number | null, string?]>((resolve) =>
      child.onExit((...exit) => resolve(exit)),
    );
  };

  it("never takes a log record for the exit reason", async () => {
    const [code, reason] = await exitOf(
      [
        'echo "2026/11/17 20:26:26 INFO local_models.job_finished action=download exit_code=0" >&2',
        'echo "2026/11/17 20:29:38 WARN runtime.diagnostic type=pi status=ready" >&2',
        "kill -9 $$",
      ].join("\n"),
    );
    expect(code).toBeNull();
    expect(reason).toBeUndefined();
  });

  it("keeps the error the daemon printed when log records follow it", async () => {
    const [, reason] = await exitOf(
      [
        'echo "2026/11/17 20:26:26 INFO daemon.started" >&2',
        'echo "read Computer config: private path is not owned by the current user" >&2',
        'echo "2026/11/17 20:26:27 INFO runner.shutdown phase=completed" >&2',
        "exit 1",
      ].join("\n"),
    );
    expect(reason).toBe(
      "read Computer config: private path is not owned by the current user",
    );
  });

  it("reports a Go panic by its panic line, not its stack trace", async () => {
    const [code, reason] = await exitOf(
      [
        'echo "panic: assignment to entry in nil map" >&2',
        "echo >&2",
        'echo "goroutine 1 [running]:" >&2',
        'echo "main.main()" >&2',
        'echo "\t/src/main.go:10 +0x1d" >&2',
        "exit 2",
      ].join("\n"),
    );
    expect(code).toBe(2);
    expect(reason).toBe("panic: assignment to entry in nil map");
  });
});

describe("terminateDaemonChild and daemon shutdown options", () => {
  it("aligns stop grace and module stop timeout above Pi stopTree budget", () => {
    expect(DAEMON_STOP_GRACE_MS).toBeGreaterThanOrEqual(8_000);
    expect(DAEMON_STOP_TIMEOUT_MS).toBeGreaterThan(DAEMON_STOP_GRACE_MS);
  });

  it("uses taskkill /PID /T /F on Windows and falls back to child.kill on spawn error", () => {
    const handlers = new Map<string, () => void>();
    const spawnFn = vi.fn(() => ({
      once: (event: string, listener: () => void) => {
        handlers.set(event, listener);
      },
    }));
    const childKill = vi.fn(() => true);
    terminateDaemonChild(
      { pid: 4321, exitCode: null, signalCode: null, kill: childKill },
      {
        platform: "win32",
        systemRoot: "C:\\Windows",
        spawnFn: spawnFn as unknown as typeof childProcess.spawn,
      },
    );
    expect(spawnFn).toHaveBeenCalledWith(
      "C:\\Windows\\System32\\taskkill.exe",
      ["/PID", "4321", "/T", "/F"],
      { shell: false, windowsHide: true, stdio: "ignore" },
    );
    expect(childKill).not.toHaveBeenCalled();

    // If taskkill fails to launch, fall back to direct SIGKILL.
    handlers.get("error")?.();
    expect(childKill).toHaveBeenCalledWith("SIGKILL");
  });

  it("kills the negative process group on POSIX", () => {
    const processKill = vi.fn();
    const childKill = vi.fn(() => true);
    terminateDaemonChild(
      { pid: 9876, exitCode: null, signalCode: null, kill: childKill },
      { platform: "darwin", processKill },
    );
    expect(processKill).toHaveBeenCalledWith(-9876, "SIGKILL");
    expect(childKill).not.toHaveBeenCalled();
  });

  it("signals stop_managed_services only on explicit quit and preserves them on update", async () => {
    const writtenQuit: string[] = [];
    const writtenUpdate: string[] = [];

    const makeStubChild = (sink: string[]): DaemonChild => {
      let exitListener: ((code: number | null) => void) | undefined;
      return {
        onExit: (listener) => {
          exitListener = listener;
        },
        onLine: () => {},
        write: (line) => {
          sink.push(line);
        },
        stop: () => {
          exitListener?.(0);
        },
        kill: () => {
          exitListener?.(null);
        },
      };
    };

    const runWithReason = async (
      reason: "quit" | "update",
      sink: string[],
    ): Promise<void> => {
      const dir = mkdtempSync(path.join(os.tmpdir(), "daemon-stop-reason-"));
      try {
        const config = new ConfigStore(path.join(dir, "config.json"), {
          computerId: "cmp-1",
          tenantId: "t-1",
          serverUrl: "http://127.0.0.1:3000",
        });
        const credentials = new CredentialStore(
          path.join(dir, "credential.json"),
        );
        credentials.write({
          computerId: "cmp-1",
          token: "t".repeat(32),
          gatewayUrl: "ws://127.0.0.1:4000",
        });
        const daemon = new ComputerDaemonModule({
          spawn: () => makeStubChild(sink),
          credentials,
          directory: dir,
        });
        expect(daemon.stopTimeoutMs).toBe(DAEMON_STOP_TIMEOUT_MS);
        const ctx: ModuleContext = {
          config,
          log: {
            info: vi.fn(),
            warn: vi.fn(),
            error: vi.fn(),
          },
          bus: new EventBus(),
          get: () => {
            throw new Error("unused");
          },
        };
        await daemon.start(ctx);
        await daemon.stop(reason);
      } finally {
        rmSync(dir, { recursive: true, force: true });
      }
    };

    await runWithReason("quit", writtenQuit);
    await runWithReason("update", writtenUpdate);

    expect(
      writtenQuit.some((line) => {
        const parsed = JSON.parse(line) as Record<string, unknown>;
        return (
          parsed.type === "shutdown" && parsed.stop_managed_services === true
        );
      }),
    ).toBe(true);
    expect(
      writtenUpdate.some((line) => {
        const parsed = JSON.parse(line) as Record<string, unknown>;
        return parsed.type === "shutdown";
      }),
    ).toBe(false);
  });
});

describe("ComputerDaemonModule Computer Use tracking", () => {
  it("tracks computer_use_apps from status lines, sends stop commands, and clears on exit", async () => {
    const { daemon, ctx, bus, children } = setup();
    const events: unknown[] = [];
    bus.on("computer_use.changed", (apps) => events.push(apps));

    await daemon.start(ctx);
    expect(children).toHaveLength(1);
    const child = children[0]!;
    expect(daemon.computerUseApps()).toEqual([]);

    child.send({
      type: "status",
      gateway_state: "connected",
      active_operations: 1,
      computer_use_apps: [
        {
          bundle_id: "com.apple.Notes",
          app_name: "Notes",
          pid: 101,
          window_ids: [42, 43],
        },
        {
          bundle_id: "com.apple.Safari",
          app_name: "Safari",
          pid: 202,
          window_ids: [77],
        },
      ],
    });
    expect(daemon.computerUseApps()).toEqual([
      {
        bundleId: "com.apple.Notes",
        appName: "Notes",
        pid: 101,
        windowIds: [42, 43],
      },
      {
        bundleId: "com.apple.Safari",
        appName: "Safari",
        pid: 202,
        windowIds: [77],
      },
    ]);
    expect(events).toHaveLength(1);

    // Repeating an identical snapshot does not emit a duplicate event.
    child.send({
      type: "status",
      gateway_state: "connected",
      active_operations: 1,
      computer_use_apps: [
        {
          bundle_id: "com.apple.Notes",
          app_name: "Notes",
          pid: 101,
          window_ids: [42, 43],
        },
        {
          bundle_id: "com.apple.Safari",
          app_name: "Safari",
          pid: 202,
          window_ids: [77],
        },
      ],
    });
    expect(events).toHaveLength(1);

    daemon.stopComputerUseApp({ bundleId: "com.apple.Notes", pid: 101 });
    daemon.stopAllComputerUse();
    expect(child.written).toContainEqual({
      type: "computer_use.stop_app",
      bundle_id: "com.apple.Notes",
      pid: 101,
    });
    expect(child.written).toContainEqual({ type: "computer_use.stop_all" });

    // Daemon exit clears active Computer Use apps immediately.
    child.exit(1);
    expect(daemon.computerUseApps()).toEqual([]);
    expect(events).toHaveLength(2);
    expect(events[1]).toEqual([]);

    await daemon.stop();
  });
});

async function listen(server: Server): Promise<number> {
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  return (server.address() as AddressInfo).port;
}

function proxyRequest(
  proxy: URL,
  target: string,
  authenticated = true,
): Promise<number> {
  return new Promise((resolve, reject) => {
    const auth = Buffer.from(`${proxy.username}:${proxy.password}`).toString(
      "base64",
    );
    const req = request({
      hostname: proxy.hostname,
      port: proxy.port,
      method: target.startsWith("http://") ? "GET" : "CONNECT",
      path: target,
      headers: authenticated ? { "Proxy-Authorization": "Basic " + auth } : {},
      agent: false,
    });
    req.on("error", reject);
    req.on("response", (res) => {
      res.resume();
      resolve(res.statusCode!);
    });
    req.on("connect", (res, socket) => {
      socket.destroy();
      resolve(res.statusCode!);
    });
    req.end();
  });
}

describe("ComputerDaemonModule system proxy", () => {
  it("routes each new connection using the requested origin, including after a PAC change", async () => {
    const targets: string[] = [];
    const upstreams = [createServer(), createServer()];
    for (const [index, server] of upstreams.entries()) {
      server.on("connect", (req, socket) => {
        targets.push(`${index}:${req.url}`);
        expect(req.headers["proxy-authorization"]).toBeUndefined();
        socket.end("HTTP/1.1 200 Connection Established\r\n\r\n");
      });
    }
    const [first, second] = await Promise.all(upstreams.map(listen));
    const direct = createServer();
    const directPort = await listen(direct);
    let providerPort = first;
    const resolveProxy = vi.fn(async (url: string) => {
      if (url.startsWith("wss:")) return "SOCKS5 127.0.0.1:1";
      if (url === "https://provider.example")
        return `PROXY 127.0.0.1:${providerPort}`;
      if (url === "https://custom.example:8443")
        return `PROXY 127.0.0.1:${second}`;
      return "DIRECT";
    });
    const { daemon, ctx, children, bus } = setup({ resolveProxy });
    try {
      await daemon.start(ctx);
      await vi.waitFor(() => expect(children).toHaveLength(1));
      const childEnv = children[0]!.env;
      expect(childEnv.HTTPS_PROXY).toBeUndefined();
      expect(childEnv.HTTP_PROXY).toBeUndefined();
      const proxy = new URL(childEnv.LINGER_RUNTIME_HTTPS_PROXY!);
      expect(childEnv.LINGER_RUNTIME_HTTP_PROXY).toBe(
        childEnv.LINGER_RUNTIME_HTTPS_PROXY,
      );
      expect(proxy.hostname).toBe("127.0.0.1");
      expect(proxy.password).not.toBe("");
      expect(await proxyRequest(proxy, "provider.example:443", false)).toBe(
        407,
      );
      expect(
        await Promise.all([
          proxyRequest(proxy, "provider.example:443"),
          proxyRequest(proxy, "custom.example:8443"),
        ]),
      ).toEqual([200, 200]);
      providerPort = second;
      expect(await proxyRequest(proxy, "provider.example:443")).toBe(200);
      expect(await proxyRequest(proxy, `127.0.0.1:${directPort}`)).toBe(200);
      expect(targets.sort()).toEqual([
        "0:provider.example:443",
        "1:custom.example:8443",
        "1:provider.example:443",
      ]);
      bus.emit("computer.runtime");
      await vi.waitFor(() => expect(children).toHaveLength(2));
      await expect(
        proxyRequest(proxy, "provider.example:443"),
      ).rejects.toThrow();
      expect(children[1]!.env.LINGER_RUNTIME_HTTPS_PROXY).not.toBe(
        childEnv.LINGER_RUNTIME_HTTPS_PROXY,
      );
    } finally {
      await daemon.stop();
      direct.close();
      for (const server of upstreams) server.close();
    }
  });

  it("uses IPv6 SOCKS5 addresses for both the proxy and CONNECT target", async () => {
    const requests: Buffer[] = [];
    const socks = createTCPServer((socket) => {
      socket.once("data", () => {
        socket.write(Buffer.from([5, 0]));
        socket.once("data", (bytes) => {
          requests.push(Buffer.from(bytes));
          socket.write(Buffer.from([5, 0, 0, 1, 127, 0, 0, 1, 0, 0]));
          socket.once("data", () =>
            socket.end("HTTP/1.1 204 No Content\r\n\r\n"),
          );
        });
      });
    });
    await new Promise<void>((resolve, reject) =>
      socks.once("error", reject).listen(0, "::1", resolve),
    );
    const { port } = socks.address() as AddressInfo;
    const relay = await openDaemonProxy(
      {},
      async () => `SOCKS5 [::1]:${port}`,
      [],
    );
    try {
      const proxy = new URL(relay.env.LINGER_RUNTIME_HTTPS_PROXY!);
      expect(await proxyRequest(proxy, "[2001:db8::1]:443")).toBe(200);
      expect(await proxyRequest(proxy, "http://service.example/")).toBe(204);
      expect(requests[0]?.toString("hex")).toBe(
        "0501000420010db800000000000000000000000101bb",
      );
    } finally {
      relay.close?.();
      socks.close();
    }
  });

  it("gives only its own direct connections ten seconds per address", async () => {
    const target = createServer((_req, res) => res.writeHead(204).end());
    const port = await listen(target);
    const processDefault = getDefaultAutoSelectFamilyAttemptTimeout();
    const connect = vi.spyOn(net, "createConnection");
    const send = vi.spyOn(http, "request");
    const relay = await openDaemonProxy({}, async () => "DIRECT", []);
    try {
      const proxy = new URL(relay.env.LINGER_RUNTIME_HTTPS_PROXY!);
      expect(await proxyRequest(proxy, `127.0.0.1:${port}`)).toBe(200);
      expect(await proxyRequest(proxy, `http://127.0.0.1:${port}/`)).toBe(204);
      const patient = expect.objectContaining({
        autoSelectFamilyAttemptTimeout: 10_000,
      });
      expect(connect).toHaveBeenCalledWith(patient, expect.any(Function));
      expect(send).toHaveBeenCalledWith(
        `http://127.0.0.1:${port}/`,
        patient,
        expect.any(Function),
      );
      expect(getDefaultAutoSelectFamilyAttemptTimeout()).toBe(processDefault);
    } finally {
      connect.mockRestore();
      send.mockRestore();
      relay.close?.();
      target.close();
    }
  });

  it("uses IPv4 for SOCKS4 HTTP and CONNECT even when DNS prefers IPv6", async () => {
    const packets: Buffer[] = [];
    const socks = createTCPServer((socket) => {
      socket.once("data", (bytes) => {
        packets.push(Buffer.from(bytes));
        socket.write(Buffer.from([0, 90, 0, 0, 0, 0, 0, 0]));
        socket.once("data", () =>
          socket.end("HTTP/1.1 204 No Content\r\n\r\n"),
        );
      });
    });
    await new Promise<void>((resolve, reject) =>
      socks.once("error", reject).listen(0, "127.0.0.1", resolve),
    );
    const { port } = socks.address() as AddressInfo;
    const relay = await openDaemonProxy(
      {},
      async () => `SOCKS 127.0.0.1:${port}`,
      [],
    );
    const order = getDefaultResultOrder();
    try {
      setDefaultResultOrder("ipv6first");
      const proxy = new URL(relay.env.LINGER_RUNTIME_HTTPS_PROXY!);
      expect(await proxyRequest(proxy, "localhost:443")).toBe(200);
      expect(await proxyRequest(proxy, "http://localhost/")).toBe(204);
      expect(await proxyRequest(proxy, "[::1]:443")).toBe(502);
      expect(await proxyRequest(proxy, "http://[::1]/")).toBe(502);
      expect(packets).toHaveLength(2);
      for (const packet of packets) {
        expect(packet.subarray(4, 8)).toEqual(Buffer.from([127, 0, 0, 1]));
      }
    } finally {
      setDefaultResultOrder(order);
      relay.close?.();
      socks.close();
    }
  });

  it("preserves proxy errors after bundling", async ({ onTestFinished }) => {
    const dir = mkdtempSync(path.join(os.tmpdir(), "bundled-proxy-"));
    onTestFinished(() => rmSync(dir, { recursive: true, force: true }));
    const outfile = path.join(dir, "system-proxy.cjs");
    buildSync({
      entryPoints: [path.join(import.meta.dirname, "system-proxy.ts")],
      bundle: true,
      platform: "node",
      outfile,
    });
    const bundled = createRequire(import.meta.url)(
      outfile,
    ) as typeof import("./system-proxy.js");
    const relay = await bundled.openDaemonProxy({}, async () => "UNKNOWN", []);
    onTestFinished(() => relay.close?.());
    const proxy = new URL(relay.env.LINGER_RUNTIME_HTTPS_PROXY!);
    expect(await proxyRequest(proxy, "provider.example:443", false)).toBe(407);
    expect(await proxyRequest(proxy, "provider.example:443")).toBe(502);
  });

  it("does not bypass PAC on errors or cache a failed lookup", async () => {
    const resolve = vi
      .fn<(url: string) => Promise<string>>()
      .mockResolvedValueOnce("DIRECT")
      .mockRejectedValueOnce(new Error("no session"))
      .mockImplementationOnce(() => new Promise(() => {}))
      .mockResolvedValueOnce("UNKNOWN proxy.invalid:1234")
      .mockResolvedValue("DIRECT");
    const target = createServer();
    const port = await listen(target);
    const relay = await openDaemonProxy({}, resolve, [], 25);
    try {
      const proxy = new URL(relay.env.LINGER_RUNTIME_HTTPS_PROXY!);
      const host = `127.0.0.1:${port}`;
      for (let i = 0; i < 3; i++)
        expect(await proxyRequest(proxy, host)).toBe(502);
      expect(await proxyRequest(proxy, host)).toBe(200);
    } finally {
      relay.close?.();
      target.close();
    }
  });

  it("propagates OS system proxy to the spawned daemon and bypasses OS-DIRECT LAN gateway/server hosts", async () => {
    const resolveProxy = vi.fn(async (url: string) =>
      url.includes("192.168.1.2") || url.includes("linger.corp.internal")
        ? "DIRECT"
        : "PROXY 127.0.0.1:7890",
    );
    const { daemon, ctx, config, credentials, children } = setup({
      env: { PATH: "/usr/bin", No_Proxy: "corp.internal" },
      resolveProxy,
    });
    config.update({ serverUrl: "https://linger.corp.internal" });
    credentials.write({
      computerId: "computer-1",
      gatewayUrl: "ws://192.168.1.2:3000/v1/runner-gateway",
      token: TOKEN,
    });
    await daemon.start(ctx);
    await vi.waitFor(() => expect(children).toHaveLength(1));
    expect(children[0]!.env.HTTPS_PROXY).toBe("http://127.0.0.1:7890");
    expect(children[0]!.env.LINGER_RUNTIME_HTTPS_PROXY).not.toBe(
      children[0]!.env.HTTPS_PROXY,
    );
    expect(children[0]!.env.HTTP_PROXY).toBe(children[0]!.env.HTTPS_PROXY);
    expect(children[0]!.env.No_Proxy).toBe(
      "corp.internal,localhost,127.0.0.1,::1,192.168.1.2,linger.corp.internal",
    );
    expect(children[0]!.env.NO_PROXY).toBeUndefined();
    await daemon.stop();
  });

  it("maps Desktop updateChannel to LINGER_LOCALMODELS_UPDATE_CHANNEL and restarts cleanly when idle on channel changes", async () => {
    const { daemon, ctx, bus, config, children } = setup();
    await daemon.start(ctx);
    expect(children).toHaveLength(1);
    expect(children[0]!.env.LINGER_LOCALMODELS_UPDATE_CHANNEL).toBe("stable");

    // Busy operations defer the restart until idle.
    children[0]!.status("connected", 1);
    config.update({ updateChannel: "beta" });
    bus.emit("update.channel_changed", "beta");
    await new Promise((resolve) => setImmediate(resolve));
    expect(children).toHaveLength(1);
    expect(children[0]!.stopped).toBe(false);

    // Once active operations drop to 0, daemon restarts on "next".
    children[0]!.status("connected", 0);
    await vi.waitFor(() => expect(children).toHaveLength(2));
    expect(children[0]!.stopped).toBe(true);
    expect(children[1]!.env.LINGER_LOCALMODELS_UPDATE_CHANNEL).toBe("next");

    // Switching beta -> canary keeps the same effective kit channel ("next"), so no restart.
    config.update({ updateChannel: "canary" });
    bus.emit("update.channel_changed", "canary");
    await new Promise((resolve) => setImmediate(resolve));
    expect(children).toHaveLength(2);

    // Switching back canary -> stable restarts daemon back onto "stable".
    config.update({ updateChannel: "stable" });
    bus.emit("update.channel_changed", "stable");
    await vi.waitFor(() => expect(children).toHaveLength(3));
    expect(children[2]!.env.LINGER_LOCALMODELS_UPDATE_CHANNEL).toBe("stable");
    await daemon.stop();
  });

  it("honors explicit LINGER_LOCALMODELS_UPDATE_CHANNEL and LINGER_UPDATE_CHANNEL env overrides", async () => {
    const { daemon, ctx, config, children } = setup({
      env: {
        HOME: "/Users/me",
        LINGER_LOCALMODELS_UPDATE_CHANNEL: "stable",
        LINGER_UPDATE_CHANNEL: "canary",
      },
    });
    config.update({ updateChannel: "canary" });
    await daemon.start(ctx);
    expect(children).toHaveLength(1);
    expect(children[0]!.env.LINGER_LOCALMODELS_UPDATE_CHANNEL).toBe("stable");
    await daemon.stop();

    const envFallback = setup({
      env: { HOME: "/Users/me", LINGER_UPDATE_CHANNEL: "beta" },
    });
    await envFallback.daemon.start(envFallback.ctx);
    expect(envFallback.children).toHaveLength(1);
    expect(envFallback.children[0]!.env.LINGER_LOCALMODELS_UPDATE_CHANNEL).toBe(
      "next",
    );
    await envFallback.daemon.stop();
  });

  const sha256Hex = (body: string) =>
    createHash("sha256").update(body).digest("hex");

  // Verification seals Kit directories on macOS. Reopen only the disposable
  // fixture directories so teardown can unlink the read-only files.
  const reopenKitFixture = (dir: string) => {
    if (process.platform === "win32" || !existsSync(dir)) return;
    chmodSync(dir, 0o700);
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
      if (entry.isDirectory()) reopenKitFixture(path.join(dir, entry.name));
    }
  };

  const stageVerifiedKit = (
    toolsRoot: string,
    shaHex: string,
    version: string,
    sourceCommit: string,
  ) => {
    const kitDir = path.join(toolsRoot, shaHex);
    const pythonRel =
      process.platform === "win32" ? "python/python.exe" : "python/bin/python3";
    const moduleRel = "modules";
    const python = path.join(kitDir, ...pythonRel.split("/"));
    const moduleDir = path.join(kitDir, moduleRel);
    mkdirSync(path.dirname(python), { recursive: true });
    mkdirSync(path.join(moduleDir, "localmodels"), { recursive: true });
    const pythonBody = "#!/bin/sh\necho ok\n";
    const initBody = `__version__ = "${version}"\n`;
    writeFileSync(python, pythonBody, { mode: 0o700 });
    writeFileSync(path.join(moduleDir, "localmodels", "__init__.py"), initBody);
    writeFileSync(
      path.join(moduleDir, "localmodels", "inference.py"),
      "# adapter",
    );
    writeFileSync(
      path.join(moduleDir, "localmodels", "engine-update-policy.json"),
      "{}",
    );
    writeFileSync(
      path.join(kitDir, "package.json"),
      JSON.stringify({ name: "@simplex/localmodels", version }),
    );
    const toolJsonRaw = JSON.stringify({
      schemaVersion: 1,
      platform: process.platform,
      arch: process.arch,
      sourceCommit,
      python: pythonRel,
      moduleDir: moduleRel,
      assets: {
        [pythonRel]: sha256Hex(pythonBody),
        "modules/localmodels/__init__.py": sha256Hex(initBody),
        "modules/localmodels/inference.py": sha256Hex("# adapter"),
        "modules/localmodels/engine-update-policy.json": sha256Hex("{}"),
      },
    });
    const manifestSha256 = sha256Hex(toolJsonRaw);
    writeFileSync(path.join(kitDir, "tool.json"), toolJsonRaw, {
      mode: 0o600,
    });
    return {
      kitDir,
      python,
      moduleDir,
      manifestSha256,
      toolSource: {
        url: `https://downloads.example.com/kits/${version}/${currentKitTarget()}.tgz`,
        sha256: shaHex,
        bytes: 102400,
        version,
        sourceCommit,
        manifestSha256,
        runtimeBaselines: {
          claude: "2.1.282",
          codex: "0.166.0",
          pi: "1.2.0",
        },
      },
    };
  };

  const writeSignedActiveKit = async (
    toolsRoot: string,
    kit: ReturnType<typeof stageVerifiedKit>,
    options: {
      channel?: "next" | "stable";
      npmVersion?: string;
      minLingerVersion?: string;
      keyPair?: { privateKey: KeyObject; publicKey: KeyObject };
      keyId?: string;
      sequence?: number;
      write?: boolean;
    } = {},
  ) => {
    const { privateKey, publicKey } =
      options.keyPair ?? generateKeyPairSync("ed25519");
    const keyId = options.keyId ?? "linger-kit-test";
    const target = currentKitTarget();
    const channel = options.channel ?? "next";
    const manifestRaw = `${JSON.stringify(
      {
        schema: 2,
        keyId,
        channel,
        sequence: options.sequence ?? 201,
        publishedAt: "2026-12-06T01:02:03Z",
        version: kit.toolSource.version,
        npmVersion: options.npmVersion ?? "0.2.11-rc.1",
        sourceCommit: kit.toolSource.sourceCommit,
        compatibility: {
          cliContract: "3.1",
          archiveLayout: "npm-package-v1",
          minLingerVersion: options.minLingerVersion ?? "0.2.2",
          maxLingerVersion: null,
          minDaemonVersion: "0.2.2",
          kitPythonMinor: "3.12",
          maxCatalogModels: 256,
          diskSchemas: {
            runtimeIndex: "localmodels.runtime-index/v1",
            libraryStatus: "localmodels.library-status/v1",
            libraryJob: "localmodels.library-job/v1",
            speechStatus: "localmodels.speech-status/v1",
            ttsStatus: "localmodels.tts-status/v1",
          },
          httpContracts: {
            speechSidecar: 1,
            ttsSidecar: 1,
          },
        },
        capabilities: {
          library: "2.1",
          speech: "1.1",
          tts: "1.0",
        },
        rollout: {
          percent: 100,
          salt: kit.toolSource.version,
        },
        runtimeVersions: {
          claude: "2.1.290",
          codex: "0.170.0",
          pi: "1.3.0",
        },
        runtimeBaselines: kit.toolSource.runtimeBaselines,
        kits: {
          [target]: {
            url: kit.toolSource.url,
            sha256: kit.toolSource.sha256,
            bytes: kit.toolSource.bytes,
            sourceCommit: kit.toolSource.sourceCommit,
            manifestSha256: kit.manifestSha256,
          },
        },
      },
      null,
      2,
    )}\n`;
    const signature = cryptoSign(
      null,
      Buffer.from(manifestRaw, "utf8"),
      privateKey,
    ).toString("base64");
    const record = {
      schema: ACTIVE_KIT_RECORD_SCHEMA,
      manifestRaw,
      signature,
      target,
      kitDir: kit.kitDir,
      updatedAt: "2026-12-06T01:02:03Z",
    } as const;
    if (options.write !== false) {
      await writeActiveKitRecord(toolsRoot, record);
    }
    return { keyId, publicKey, recordJson: JSON.stringify(record) };
  };

  it.each([true, false])(
    "reconciles signed Kit on restart (Desktop paths %s) before restart so beta->stable never resurrects a retired next kit across two consecutive daemon restarts",
    async (withPaths) => {
      const tempDir = mkdtempSync(
        path.join(os.tmpdir(), "linger-channel-reconcile-"),
      );
      const home = path.join(tempDir, "home");
      const installerDirectory = path.join(tempDir, "installer");
      mkdirSync(home, { recursive: true });
      mkdirSync(installerDirectory, { recursive: true });
      const toolsRoot = localmodelsToolsRoot(home);
      const bundledSha = "a".repeat(64);
      const nextSha = "b".repeat(64);
      const bundledKit = stageVerifiedKit(
        toolsRoot,
        bundledSha,
        "0.2.10",
        "1".repeat(40),
      );
      const nextKit = stageVerifiedKit(
        toolsRoot,
        nextSha,
        "0.2.11rc1",
        "2".repeat(40),
      );
      writeFileSync(
        path.join(installerDirectory, "distribution.json"),
        JSON.stringify({
          platform: process.platform,
          arch: process.arch,
          localmodelsTool: bundledKit.toolSource,
        }),
      );
      const { keyId, publicKey } = await writeSignedActiveKit(
        toolsRoot,
        nextKit,
      );

      const localServer = new LocalServerModule({
        home,
        version: "0.2.5",
        installerDirectory,
        signIn: async () => {},
        kitPublicKeys: { [keyId]: publicKey },
      });
      const { daemon, ctx, bus, config, children } = setup({
        reconcileLocalmodelsRuntime: async (reconcileCtx, env) => {
          await localServer.reconcileLocalmodelsRuntimeEnvironment({
            ctx: reconcileCtx,
            env,
          });
        },
      });

      const stateDirectory = path.join(home, "runtime", "localmodels");
      const baseDirectory = path.join(home, "runtime", "localmodels", "models");
      config.update({
        updateChannel: "beta",
        runtimeEnvironment: withPaths
          ? localmodelsToolEnvironment({
              python: nextKit.python,
              moduleDirectory: nextKit.moduleDir,
              stateDirectory,
              baseDirectory,
            })
          : {},
      });

      try {
        // Mirror index.ts module order: ComputerDaemon starts before LocalServer.
        await daemon.start(ctx);
        await vi.waitFor(() => expect(children).toHaveLength(1), {
          timeout: 5_000,
        });
        expect(children[0]!.env.LINGER_LOCALMODELS_UPDATE_CHANNEL).toBe("next");
        const betaDaemonConfig = JSON.parse(
          readFileSync(children[0]!.configFile, "utf8"),
        ) as { local_models?: { python?: string; module_directory?: string } };
        expect(betaDaemonConfig.local_models?.python).toBe(nextKit.python);
        expect(betaDaemonConfig.local_models?.module_directory).toBe(
          nextKit.moduleDir,
        );
        expect(existsSync(activeKitFilePath(toolsRoot))).toBe(true);

        await localServer.start(ctx);

        // Switch Desktop beta -> stable: Restart #1 must retire active.json and
        // rewrite config.runtimeEnvironment + computer/config.json to bundled 0.2.10.
        config.update({ updateChannel: "stable" });
        bus.emit("update.channel_changed", "stable");
        await vi.waitFor(() => expect(children).toHaveLength(2), {
          timeout: 5_000,
        });
        expect(existsSync(activeKitFilePath(toolsRoot))).toBe(false);
        expect(config.get().runtimeEnvironment?.LINGER_LOCALMODELS_PYTHON).toBe(
          bundledKit.python,
        );
        expect(
          config.get().runtimeEnvironment?.LINGER_LOCALMODELS_MODULE_DIR,
        ).toBe(bundledKit.moduleDir);
        expect(children[1]!.env.LINGER_LOCALMODELS_UPDATE_CHANNEL).toBe(
          "stable",
        );
        const stableRestart1Config = JSON.parse(
          readFileSync(children[1]!.configFile, "utf8"),
        ) as { local_models?: { python?: string; module_directory?: string } };
        expect(stableRestart1Config.local_models?.python).toBe(
          bundledKit.python,
        );
        expect(stableRestart1Config.local_models?.module_directory).toBe(
          bundledKit.moduleDir,
        );

        // Trigger Restart #2 (e.g., workspace grant change): steady-state bundled
        // launch must keep bundled 0.2.10, never resurrect nextSha, and skip
        // redundant installedPinnedTool verification.
        vi.mocked(localmodelsTool.installedPinnedTool).mockClear();
        bus.emit("grants.changed");
        await vi.waitFor(() => expect(children).toHaveLength(3), {
          timeout: 5_000,
        });
        expect(localmodelsTool.installedPinnedTool).not.toHaveBeenCalled();
        expect(config.get().runtimeEnvironment?.LINGER_LOCALMODELS_PYTHON).toBe(
          bundledKit.python,
        );
        expect(
          config.get().runtimeEnvironment?.LINGER_LOCALMODELS_MODULE_DIR,
        ).toBe(bundledKit.moduleDir);
        const stableRestart2Config = JSON.parse(
          readFileSync(children[2]!.configFile, "utf8"),
        ) as { local_models?: { python?: string; module_directory?: string } };
        expect(stableRestart2Config.local_models?.python).toBe(
          bundledKit.python,
        );
        expect(stableRestart2Config.local_models?.module_directory).toBe(
          bundledKit.moduleDir,
        );
        expect(existsSync(activeKitFilePath(toolsRoot))).toBe(false);
      } finally {
        await daemon.stop();
        await localServer.stop("quit");
        reopenKitFixture(toolsRoot);
        rmSync(tempDir, { recursive: true, force: true });
      }
    },
  );

  it("preserves existing working kit paths on Shell upgrade when distribution.json pins a not-yet-unpacked kit", async () => {
    const tempDir = mkdtempSync(
      path.join(os.tmpdir(), "linger-shell-upgrade-preserve-"),
    );
    const home = path.join(tempDir, "home");
    const installerDirectory = path.join(tempDir, "installer");
    mkdirSync(home, { recursive: true });
    mkdirSync(installerDirectory, { recursive: true });
    const toolsRoot = localmodelsToolsRoot(home);
    const oldKit = stageVerifiedKit(
      toolsRoot,
      "c".repeat(64),
      "0.2.10",
      "3".repeat(40),
    );
    const newSha = "d".repeat(64);
    // distribution.json points to a newer kit whose directory is not yet unpacked.
    writeFileSync(
      path.join(installerDirectory, "distribution.json"),
      JSON.stringify({
        platform: process.platform,
        arch: process.arch,
        localmodelsTool: {
          url: `https://downloads.example.com/kits/0.2.11/${currentKitTarget()}.tgz`,
          sha256: newSha,
          bytes: 102400,
          version: "0.2.11",
          sourceCommit: "4".repeat(40),
          manifestSha256: "e".repeat(64),
          runtimeBaselines: {
            claude: "2.1.282",
            codex: "0.166.0",
            pi: "1.2.0",
          },
        },
      }),
    );

    const localServer = new LocalServerModule({
      home,
      version: "0.2.8",
      installerDirectory,
      signIn: async () => {},
    });
    const { daemon, ctx, config, children } = setup({
      reconcileLocalmodelsRuntime: async (reconcileCtx, env) => {
        await localServer.reconcileLocalmodelsRuntimeEnvironment({
          ctx: reconcileCtx,
          env,
        });
      },
    });
    const stateDirectory = path.join(home, "runtime", "localmodels");
    const baseDirectory = path.join(home, "runtime", "localmodels", "models");
    config.update({
      updateChannel: "stable",
      runtimeEnvironment: localmodelsToolEnvironment({
        python: oldKit.python,
        moduleDirectory: oldKit.moduleDir,
        stateDirectory,
        baseDirectory,
      }),
    });

    try {
      await expect(
        localServer.reconcileLocalmodelsRuntimeEnvironment({ ctx }),
      ).resolves.toBe(false);
      expect(config.get().runtimeEnvironment?.LINGER_LOCALMODELS_PYTHON).toBe(
        oldKit.python,
      );
      expect(
        config.get().runtimeEnvironment?.LINGER_LOCALMODELS_MODULE_DIR,
      ).toBe(oldKit.moduleDir);

      // Launching ComputerDaemon before LocalServer must keep oldKit in computer/config.json.
      await daemon.start(ctx);
      await vi.waitFor(() => expect(children).toHaveLength(1), {
        timeout: 5_000,
      });
      const daemonCfg = JSON.parse(
        readFileSync(children[0]!.configFile, "utf8"),
      ) as { local_models?: { python?: string; module_directory?: string } };
      expect(daemonCfg.local_models?.python).toBe(oldKit.python);
      expect(daemonCfg.local_models?.module_directory).toBe(oldKit.moduleDir);
    } finally {
      await daemon.stop();
      await localServer.stop("quit");
      rmSync(tempDir, { recursive: true, force: true });
    }
  });

  it("defers channel reconciliation until after a busy daemon stops and keeps next active across beta->stable->beta while busy", async () => {
    const tempDir = mkdtempSync(
      path.join(os.tmpdir(), "linger-channel-busy-defer-"),
    );
    const home = path.join(tempDir, "home");
    const installerDirectory = path.join(tempDir, "installer");
    mkdirSync(home, { recursive: true });
    mkdirSync(installerDirectory, { recursive: true });
    const toolsRoot = localmodelsToolsRoot(home);
    const bundledKit = stageVerifiedKit(
      toolsRoot,
      "1".repeat(64),
      "0.2.10",
      "1".repeat(40),
    );
    const nextKit = stageVerifiedKit(
      toolsRoot,
      "2".repeat(64),
      "0.2.11rc1",
      "2".repeat(40),
    );
    writeFileSync(
      path.join(installerDirectory, "distribution.json"),
      JSON.stringify({
        platform: process.platform,
        arch: process.arch,
        localmodelsTool: bundledKit.toolSource,
      }),
    );
    const { keyId, publicKey } = await writeSignedActiveKit(toolsRoot, nextKit);

    const localServer = new LocalServerModule({
      home,
      version: "0.2.5",
      installerDirectory,
      signIn: async () => {},
      kitPublicKeys: { [keyId]: publicKey },
    });
    const order: string[] = [];
    const { daemon, ctx, bus, config, children } = setup({
      reconcileLocalmodelsRuntime: async (reconcileCtx, env) => {
        order.push(`reconcile:stopped=${children.at(-1)?.stopped ?? "none"}`);
        await localServer.reconcileLocalmodelsRuntimeEnvironment({
          ctx: reconcileCtx,
          env,
        });
      },
    });
    const stateDirectory = path.join(home, "runtime", "localmodels");
    const baseDirectory = path.join(home, "runtime", "localmodels", "models");
    config.update({
      updateChannel: "beta",
      runtimeEnvironment: localmodelsToolEnvironment({
        python: nextKit.python,
        moduleDirectory: nextKit.moduleDir,
        stateDirectory,
        baseDirectory,
      }),
    });

    try {
      await daemon.start(ctx);
      await localServer.start(ctx);
      await vi.waitFor(() => expect(children).toHaveLength(1), {
        timeout: 5_000,
      });

      // Mark daemon busy with an active Agent Run.
      children[0]!.status("connected", 1);

      // Switching beta -> stable while busy must not delete active.json or mutate config.
      config.update({ updateChannel: "stable" });
      bus.emit("update.channel_changed", "stable");
      await new Promise((resolve) => setImmediate(resolve));
      expect(children).toHaveLength(1);
      expect(children[0]!.stopped).toBe(false);
      expect(existsSync(activeKitFilePath(toolsRoot))).toBe(true);
      expect(config.get().runtimeEnvironment?.LINGER_LOCALMODELS_PYTHON).toBe(
        nextKit.python,
      );

      // Toggling back stable -> beta while still busy keeps active.json and nextKit intact.
      config.update({ updateChannel: "beta" });
      bus.emit("update.channel_changed", "beta");
      await new Promise((resolve) => setImmediate(resolve));
      children[0]!.status("connected", 0);
      await vi.waitFor(() => expect(children).toHaveLength(2), {
        timeout: 5_000,
      });
      expect(existsSync(activeKitFilePath(toolsRoot))).toBe(true);
      expect(config.get().runtimeEnvironment?.LINGER_LOCALMODELS_PYTHON).toBe(
        nextKit.python,
      );
      expect(children[1]!.env.LINGER_LOCALMODELS_UPDATE_CHANNEL).toBe("next");
      const betaRestartCfg = JSON.parse(
        readFileSync(children[1]!.configFile, "utf8"),
      ) as { local_models?: { python?: string } };
      expect(betaRestartCfg.local_models?.python).toBe(nextKit.python);

      // Now switch beta -> stable while children[1] is busy and let work drain:
      // reconciliation must run strictly after children[1] stops and before #writeConfig.
      order.length = 0;
      children[1]!.status("connected", 1);
      config.update({ updateChannel: "stable" });
      bus.emit("update.channel_changed", "stable");
      await new Promise((resolve) => setImmediate(resolve));
      expect(order).toEqual([]);
      expect(existsSync(activeKitFilePath(toolsRoot))).toBe(true);
      expect(config.get().runtimeEnvironment?.LINGER_LOCALMODELS_PYTHON).toBe(
        nextKit.python,
      );

      children[1]!.status("connected", 0);
      await vi.waitFor(() => expect(children).toHaveLength(3), {
        timeout: 5_000,
      });
      expect(order).toEqual(["reconcile:stopped=true"]);
      expect(existsSync(activeKitFilePath(toolsRoot))).toBe(false);
      expect(config.get().runtimeEnvironment?.LINGER_LOCALMODELS_PYTHON).toBe(
        bundledKit.python,
      );
      expect(children[2]!.env.LINGER_LOCALMODELS_UPDATE_CHANNEL).toBe("stable");
      const stableRestartCfg = JSON.parse(
        readFileSync(children[2]!.configFile, "utf8"),
      ) as { local_models?: { python?: string; module_directory?: string } };
      expect(stableRestartCfg.local_models?.python).toBe(bundledKit.python);
      expect(stableRestartCfg.local_models?.module_directory).toBe(
        bundledKit.moduleDir,
      );
    } finally {
      await daemon.stop();
      await localServer.stop("quit");
      reopenKitFixture(toolsRoot);
      rmSync(tempDir, { recursive: true, force: true });
    }
  });

  it("fast-paths steady-state bundled launches without calling installedPinnedTool", async () => {
    const tempDir = mkdtempSync(
      path.join(os.tmpdir(), "linger-bundled-fastpath-"),
    );
    const home = path.join(tempDir, "home");
    const installerDirectory = path.join(tempDir, "installer");
    mkdirSync(home, { recursive: true });
    mkdirSync(installerDirectory, { recursive: true });
    const toolsRoot = localmodelsToolsRoot(home);
    const bundledKit = stageVerifiedKit(
      toolsRoot,
      "f".repeat(64),
      "0.2.10",
      "5".repeat(40),
    );
    writeFileSync(
      path.join(installerDirectory, "distribution.json"),
      JSON.stringify({
        platform: process.platform,
        arch: process.arch,
        localmodelsTool: bundledKit.toolSource,
      }),
    );

    const localServer = new LocalServerModule({
      home,
      version: "0.2.5",
      installerDirectory,
      signIn: async () => {},
    });
    const { daemon, ctx, config, children } = setup({
      reconcileLocalmodelsRuntime: async (reconcileCtx, env) => {
        await localServer.reconcileLocalmodelsRuntimeEnvironment({
          ctx: reconcileCtx,
          env,
        });
      },
    });
    const stateDirectory = path.join(home, "runtime", "localmodels");
    const baseDirectory = path.join(home, "runtime", "localmodels", "models");
    config.update({
      updateChannel: "stable",
      runtimeEnvironment: localmodelsToolEnvironment({
        python: bundledKit.python,
        moduleDirectory: bundledKit.moduleDir,
        stateDirectory,
        baseDirectory,
      }),
    });

    try {
      vi.mocked(localmodelsTool.installedPinnedTool).mockClear();
      await expect(
        localServer.reconcileLocalmodelsRuntimeEnvironment({ ctx }),
      ).resolves.toBe(false);
      expect(localmodelsTool.installedPinnedTool).not.toHaveBeenCalled();

      await daemon.start(ctx);
      await vi.waitFor(() => expect(children).toHaveLength(1), {
        timeout: 5_000,
      });
      expect(localmodelsTool.installedPinnedTool).not.toHaveBeenCalled();
      const daemonCfg = JSON.parse(
        readFileSync(children[0]!.configFile, "utf8"),
      ) as { local_models?: { python?: string; module_directory?: string } };
      expect(daemonCfg.local_models?.python).toBe(bundledKit.python);
      expect(daemonCfg.local_models?.module_directory).toBe(
        bundledKit.moduleDir,
      );
    } finally {
      await daemon.stop();
      await localServer.stop("quit");
      rmSync(tempDir, { recursive: true, force: true });
    }
  });

  it("preserves active.json, bundled.json, and prior hot-updated kit paths on Shell upgrade when bundled_overtook_active before the new bundled kit is unpacked", async () => {
    const tempDir = mkdtempSync(
      path.join(os.tmpdir(), "linger-bundled-overtook-preserve-"),
    );
    const home = path.join(tempDir, "home");
    const installerDirectory = path.join(tempDir, "installer");
    mkdirSync(home, { recursive: true });
    mkdirSync(installerDirectory, { recursive: true });
    const toolsRoot = localmodelsToolsRoot(home);
    const priorBundledKit = stageVerifiedKit(
      toolsRoot,
      "6".repeat(64),
      "0.2.10",
      "6".repeat(40),
    );
    const hotUpdatedKit = stageVerifiedKit(
      toolsRoot,
      "7".repeat(64),
      "0.2.11",
      "7".repeat(40),
    );
    const bundledJsonPath = path.join(toolsRoot, "bundled.json");
    writeFileSync(
      bundledJsonPath,
      JSON.stringify({
        schema: "linger.localmodels-bundled/v1",
        kitDir: priorBundledKit.kitDir,
        python: priorBundledKit.python,
        moduleDirectory: priorBundledKit.moduleDir,
        version: "0.2.10",
        updatedAt: "2026-12-05T00:00:00Z",
      }),
      { mode: 0o600 },
    );
    const { keyId, publicKey } = await writeSignedActiveKit(
      toolsRoot,
      hotUpdatedKit,
      { channel: "stable", npmVersion: "0.2.11" },
    );
    // Shell upgrade ships distribution.json pinning 0.2.12, not yet unpacked on disk.
    writeFileSync(
      path.join(installerDirectory, "distribution.json"),
      JSON.stringify({
        platform: process.platform,
        arch: process.arch,
        localmodelsTool: {
          url: `https://downloads.example.com/kits/0.2.12/${currentKitTarget()}.tgz`,
          sha256: "8".repeat(64),
          bytes: 102400,
          version: "0.2.12",
          sourceCommit: "8".repeat(40),
          manifestSha256: "9".repeat(64),
          runtimeBaselines: {
            claude: "2.1.282",
            codex: "0.166.0",
            pi: "1.2.0",
          },
        },
      }),
    );

    const localServer = new LocalServerModule({
      home,
      version: "0.2.9",
      installerDirectory,
      signIn: async () => {},
      kitPublicKeys: { [keyId]: publicKey },
    });
    const { daemon, ctx, config, children } = setup({
      reconcileLocalmodelsRuntime: async (reconcileCtx, env) => {
        await localServer.reconcileLocalmodelsRuntimeEnvironment({
          ctx: reconcileCtx,
          env,
        });
      },
    });
    const stateDirectory = path.join(home, "runtime", "localmodels");
    const baseDirectory = path.join(home, "runtime", "localmodels", "models");
    config.update({
      updateChannel: "stable",
      runtimeEnvironment: localmodelsToolEnvironment({
        python: hotUpdatedKit.python,
        moduleDirectory: hotUpdatedKit.moduleDir,
        stateDirectory,
        baseDirectory,
      }),
    });

    try {
      await expect(
        localServer.reconcileLocalmodelsRuntimeEnvironment({ ctx }),
      ).resolves.toBe(false);
      // bundled_overtook_active must not delete active.json or overwrite
      // bundled.json until 0.2.12 is verified on disk, keeping working 0.2.11
      // kit paths preserved for offline startup.
      expect(existsSync(activeKitFilePath(toolsRoot))).toBe(true);
      const preservedBundled = JSON.parse(
        readFileSync(bundledJsonPath, "utf8"),
      ) as { kitDir: string; version?: string };
      expect(preservedBundled.kitDir).toBe(priorBundledKit.kitDir);
      expect(preservedBundled.version).toBe("0.2.10");
      expect(config.get().runtimeEnvironment?.LINGER_LOCALMODELS_PYTHON).toBe(
        hotUpdatedKit.python,
      );
      expect(
        config.get().runtimeEnvironment?.LINGER_LOCALMODELS_MODULE_DIR,
      ).toBe(hotUpdatedKit.moduleDir);

      await daemon.start(ctx);
      await vi.waitFor(() => expect(children).toHaveLength(1), {
        timeout: 5_000,
      });
      const daemonCfg = JSON.parse(
        readFileSync(children[0]!.configFile, "utf8"),
      ) as { local_models?: { python?: string; module_directory?: string } };
      expect(daemonCfg.local_models?.python).toBe(hotUpdatedKit.python);
      expect(daemonCfg.local_models?.module_directory).toBe(
        hotUpdatedKit.moduleDir,
      );
    } finally {
      await daemon.stop();
      await localServer.stop("quit");
      rmSync(tempDir, { recursive: true, force: true });
    }
  });

  it.each(
    [
      {
        name: "active_channel_disallowed",
        channel: "next" as const,
        npmVersion: "0.2.11-rc.1",
        minLingerVersion: "0.2.2",
      },
      {
        name: "active_incompatible",
        channel: "stable" as const,
        npmVersion: "0.2.11",
        minLingerVersion: "9.0.0",
      },
    ].flatMap((kit) => [false, true].map((locked) => ({ ...kit, locked }))),
  )(
    "clears $name paths and keeps the Kit eligible for repair (active.json locked: $locked)",
    async ({ name, channel, npmVersion, minLingerVersion, locked }) => {
      const tempDir = mkdtempSync(
        path.join(os.tmpdir(), `linger-clear-locked-${name}-`),
      );
      const home = path.join(tempDir, "home");
      const installerDirectory = path.join(tempDir, "installer");
      mkdirSync(home, { recursive: true });
      mkdirSync(installerDirectory, { recursive: true });
      const toolsRoot = localmodelsToolsRoot(home);
      const staleKit = stageVerifiedKit(
        toolsRoot,
        "4".repeat(64),
        channel === "next" ? "0.2.11rc1" : "0.2.11",
        "4".repeat(40),
      );
      const { keyId, publicKey } = await writeSignedActiveKit(
        toolsRoot,
        staleKit,
        { channel, npmVersion, minLingerVersion },
      );
      // Bundled 0.2.10 is not unpacked on disk so installedPinnedTool returns undefined.
      writeFileSync(
        path.join(installerDirectory, "distribution.json"),
        JSON.stringify({
          platform: process.platform,
          arch: process.arch,
          localmodelsTool: {
            url: `https://downloads.example.com/kits/0.2.10/${currentKitTarget()}.tgz`,
            sha256: "5".repeat(64),
            bytes: 102400,
            version: "0.2.10",
            sourceCommit: "5".repeat(40),
            manifestSha256: "6".repeat(64),
            runtimeBaselines: {
              claude: "2.1.282",
              codex: "0.166.0",
              pi: "1.2.0",
            },
          },
        }),
      );

      const options = {
        home,
        version: "0.2.5",
        installerDirectory,
        isOnline: () => false,
        signIn: async () => {},
        kitPublicKeys: { [keyId]: publicKey },
      };
      let localServer = new LocalServerModule(options);
      const { ctx, config, directory } = setup();
      const stateDirectory = path.join(home, "runtime", "localmodels");
      const baseDirectory = path.join(home, "runtime", "localmodels", "models");
      config.update({
        updateChannel: "stable",
        runtimeEnvironment: localmodelsToolEnvironment({
          python: staleKit.python,
          moduleDirectory: staleKit.moduleDir,
          stateDirectory,
          baseDirectory,
        }),
      });

      const mode = channel === "next" ? "byok" : "subscription";
      const state = path.join(stateDirectory, "state");
      mkdirSync(state, { recursive: true });
      writeFileSync(
        path.join(state, "model-source.json"),
        JSON.stringify({
          schema: "localmodels.model-source/v1",
          mode,
          runtime: mode === "byok" ? "pi" : "codex",
          environment: {},
        }),
        { mode: 0o600 },
      );
      const activePath = activeKitFilePath(toolsRoot);
      const originalRm = fsPromises.rm;
      const rmSpy = locked
        ? vi
            .spyOn(fsPromises, "rm")
            .mockImplementation(async (target, opts) => {
              if (String(target) === activePath) {
                throw Object.assign(new Error("EBUSY"), { code: "EBUSY" });
              }
              return originalRm(target, opts);
            })
        : undefined;

      try {
        await expect(
          localServer.reconcileLocalmodelsRuntimeEnvironment({ ctx }),
        ).resolves.toBe(true);
        expect(existsSync(activePath)).toBe(locked);
        expect(await localServer.maintainsLocalModels(home)).toBe(true);
        expect(
          config.get().runtimeEnvironment?.LINGER_LOCALMODELS_PYTHON,
        ).toBeUndefined();
        expect(
          config.get().runtimeEnvironment?.LINGER_LOCALMODELS_MODULE_DIR,
        ).toBeUndefined();
        expect(ctx.log.info).toHaveBeenCalledWith(
          "local_server.runtime_tool_cleared_stale",
          expect.objectContaining({
            reason: name,
            retiredStale: !locked,
          }),
        );
        await localServer.stop("quit");
        localServer = new LocalServerModule(options);
        await localServer.start({
          ...ctx,
          config: new ConfigStore(path.join(directory, "config.json")),
        });
        expect(await localServer.maintainsLocalModels(home)).toBe(true);
        expect(
          await localServer.maintainsLocalModels(
            path.join(tempDir, "other-home"),
          ),
        ).toBe(false);
      } finally {
        rmSpy?.mockRestore();
        await localServer.stop("quit");
        rmSync(tempDir, { recursive: true, force: true });
      }
    },
  );

  it.each(["active_to_active", "active_to_bundled"] as const)(
    "bails out without writing stale paths when active.json transitions (%s) during reconcileLocalmodelsRuntimeEnvironment",
    async (transition) => {
      const tempDir = mkdtempSync(
        path.join(os.tmpdir(), `linger-reconcile-race-${transition}-`),
      );
      const home = path.join(tempDir, "home");
      const installerDirectory = path.join(tempDir, "installer");
      mkdirSync(home, { recursive: true });
      mkdirSync(installerDirectory, { recursive: true });
      const toolsRoot = localmodelsToolsRoot(home);

      const bundledKit = stageVerifiedKit(
        toolsRoot,
        "1".repeat(64),
        "0.2.10",
        "1".repeat(40),
      );
      const activeA1 = stageVerifiedKit(
        toolsRoot,
        "2".repeat(64),
        "0.2.11",
        "2".repeat(40),
      );
      const activeA2 = stageVerifiedKit(
        toolsRoot,
        "3".repeat(64),
        "0.2.12",
        "3".repeat(40),
      );
      const keyPair = generateKeyPairSync("ed25519");
      const keyId = "linger-kit-shared-race";
      const { publicKey } = await writeSignedActiveKit(toolsRoot, activeA1, {
        channel: "stable",
        npmVersion: "0.2.11",
        keyPair,
        keyId,
        sequence: 201,
      });
      const { recordJson: sharedA2Json } = await writeSignedActiveKit(
        toolsRoot,
        activeA2,
        {
          channel: "stable",
          npmVersion: "0.2.12",
          keyPair,
          keyId,
          sequence: 202,
          write: false,
        },
      );
      writeFileSync(
        path.join(installerDirectory, "distribution.json"),
        JSON.stringify({
          platform: process.platform,
          arch: process.arch,
          localmodelsTool: bundledKit.toolSource,
        }),
      );

      const localServer = new LocalServerModule({
        home,
        version: "0.2.9",
        installerDirectory,
        signIn: async () => {},
        kitPublicKeys: { [keyId]: publicKey },
      });
      const { ctx, config } = setup();
      config.update({
        updateChannel: "stable",
        runtimeEnvironment: localmodelsToolEnvironment({
          python: bundledKit.python,
          moduleDirectory: bundledKit.moduleDir,
          stateDirectory: path.join(home, "runtime", "localmodels"),
          baseDirectory: path.join(home, "runtime", "localmodels", "models"),
        }),
      });

      const activePath = activeKitFilePath(toolsRoot);
      const actualFs =
        await vi.importActual<typeof import("node:fs/promises")>(
          "node:fs/promises",
        );
      let activeReads = 0;
      const readSpy = vi
        .spyOn(fsPromises, "readFile")
        .mockImplementation((async (
          target: Parameters<typeof actualFs.readFile>[0],
          options?: Parameters<typeof actualFs.readFile>[1],
        ) => {
          const result = await actualFs.readFile(target, options as never);
          if (String(target) === activePath && ++activeReads === 1) {
            if (transition === "active_to_active") {
              writeFileSync(activePath, sharedA2Json, { mode: 0o600 });
            } else {
              rmSync(activePath, { force: true });
            }
          }
          return result;
        }) as typeof fsPromises.readFile);

      try {
        await expect(
          localServer.reconcileLocalmodelsRuntimeEnvironment({ ctx }),
        ).resolves.toBe(false);
        expect(activeReads).toBe(transition === "active_to_active" ? 2 : 1);
        expect(existsSync(activePath)).toBe(transition === "active_to_active");
        expect(config.get().runtimeEnvironment?.LINGER_LOCALMODELS_PYTHON).toBe(
          bundledKit.python,
        );
        expect(
          config.get().runtimeEnvironment?.LINGER_LOCALMODELS_MODULE_DIR,
        ).toBe(bundledKit.moduleDir);
        expect(ctx.log.info).not.toHaveBeenCalledWith(
          "local_server.runtime_tool_reconciled",
          expect.anything(),
        );
      } finally {
        readSpy.mockRestore();
        await localServer.stop("quit");
        rmSync(tempDir, { recursive: true, force: true });
      }
    },
  );

  it("bails out without overwriting runtimeEnvironment when a concurrent valid active.json appears after active_channel_disallowed retirement during reconcileLocalmodelsRuntimeEnvironment", async () => {
    const tempDir = mkdtempSync(
      path.join(os.tmpdir(), "linger-reconcile-disallowed-race-"),
    );
    const home = path.join(tempDir, "home");
    const installerDirectory = path.join(tempDir, "installer");
    mkdirSync(home, { recursive: true });
    mkdirSync(installerDirectory, { recursive: true });
    const toolsRoot = localmodelsToolsRoot(home);

    const bundledKit = stageVerifiedKit(
      toolsRoot,
      "1".repeat(64),
      "0.2.10",
      "1".repeat(40),
    );
    const disallowedNext = stageVerifiedKit(
      toolsRoot,
      "2".repeat(64),
      "0.2.11rc1",
      "2".repeat(40),
    );
    const concurrentStable = stageVerifiedKit(
      toolsRoot,
      "3".repeat(64),
      "0.2.12",
      "3".repeat(40),
    );
    const keyPair = generateKeyPairSync("ed25519");
    const keyId = "linger-kit-disallowed-race";
    const { publicKey } = await writeSignedActiveKit(
      toolsRoot,
      disallowedNext,
      {
        channel: "next",
        npmVersion: "0.2.11-rc.1",
        keyPair,
        keyId,
        sequence: 201,
      },
    );
    const { recordJson: stableActiveJson } = await writeSignedActiveKit(
      toolsRoot,
      concurrentStable,
      {
        channel: "stable",
        npmVersion: "0.2.12",
        keyPair,
        keyId,
        sequence: 202,
        write: false,
      },
    );
    writeFileSync(
      path.join(installerDirectory, "distribution.json"),
      JSON.stringify({
        platform: process.platform,
        arch: process.arch,
        localmodelsTool: bundledKit.toolSource,
      }),
    );

    const localServer = new LocalServerModule({
      home,
      version: "0.2.9",
      installerDirectory,
      signIn: async () => {},
      kitPublicKeys: { [keyId]: publicKey },
    });
    const { ctx, config } = setup();
    config.update({
      updateChannel: "stable",
      runtimeEnvironment: localmodelsToolEnvironment({
        python: disallowedNext.python,
        moduleDirectory: disallowedNext.moduleDir,
        stateDirectory: path.join(home, "runtime", "localmodels"),
        baseDirectory: path.join(home, "runtime", "localmodels", "models"),
      }),
    });

    const activePath = activeKitFilePath(toolsRoot);
    const origInstalled = localmodelsTool.installedPinnedTool;
    const installedSpy = vi
      .mocked(localmodelsTool.installedPinnedTool)
      .mockImplementationOnce(async (...args) => {
        const result = await origInstalled(...args);
        writeFileSync(activePath, stableActiveJson, { mode: 0o600 });
        return result;
      });

    try {
      await expect(
        localServer.reconcileLocalmodelsRuntimeEnvironment({ ctx }),
      ).resolves.toBe(false);
      expect(existsSync(activePath)).toBe(true);
      expect(config.get().runtimeEnvironment?.LINGER_LOCALMODELS_PYTHON).toBe(
        disallowedNext.python,
      );
      expect(ctx.log.info).toHaveBeenCalledWith(
        "local_server.background_tool_superseded",
        expect.objectContaining({
          initial_origin: "bundled",
          final_origin: "active",
          final_sha256: "3".repeat(12),
        }),
      );
      expect(ctx.log.info).not.toHaveBeenCalledWith(
        "local_server.runtime_tool_reconciled",
        expect.anything(),
      );
    } finally {
      installedSpy.mockRestore();
      await localServer.stop("quit");
      rmSync(tempDir, { recursive: true, force: true });
    }
  });

  it("injects browser takeover bridge env only for local server enrollments", async () => {
    const bridgeEnv = {
      LINGER_BROWSER_TAKEOVER_SOCKET: "/tmp/lgr-bt-test/s",
      LINGER_BROWSER_TAKEOVER_SECRET: "a".repeat(64),
    };
    const resolveBrowserTakeoverBridge = vi.fn(async () => bridgeEnv);

    const local = setup({
      env: {
        LINGER_BROWSER_TAKEOVER_SOCKET: "/tmp/stale.sock",
        LINGER_BROWSER_TAKEOVER_SECRET: "stale",
      },
      resolveBrowserTakeoverBridge,
    });
    local.config.update({ localServer: true });
    try {
      await local.daemon.start(local.ctx);
      await vi.waitFor(() => expect(local.children).toHaveLength(1));
      expect(resolveBrowserTakeoverBridge).toHaveBeenCalledTimes(1);
      expect(local.children[0]!.env.LINGER_BROWSER_TAKEOVER_SOCKET).toBe(
        bridgeEnv.LINGER_BROWSER_TAKEOVER_SOCKET,
      );
      expect(local.children[0]!.env.LINGER_BROWSER_TAKEOVER_SECRET).toBe(
        bridgeEnv.LINGER_BROWSER_TAKEOVER_SECRET,
      );
    } finally {
      await local.daemon.stop();
    }

    resolveBrowserTakeoverBridge.mockClear();
    const remote = setup({
      env: {
        LINGER_BROWSER_TAKEOVER_SOCKET: "/tmp/stale.sock",
        LINGER_BROWSER_TAKEOVER_SECRET: "stale",
      },
      resolveBrowserTakeoverBridge,
    });
    remote.config.update({ localServer: false });
    try {
      await remote.daemon.start(remote.ctx);
      await vi.waitFor(() => expect(remote.children).toHaveLength(1));
      expect(resolveBrowserTakeoverBridge).not.toHaveBeenCalled();
      expect(
        remote.children[0]!.env.LINGER_BROWSER_TAKEOVER_SOCKET,
      ).toBeUndefined();
      expect(
        remote.children[0]!.env.LINGER_BROWSER_TAKEOVER_SECRET,
      ).toBeUndefined();
    } finally {
      await remote.daemon.stop();
    }

    const winPipeBridgeEnv = {
      LINGER_BROWSER_TAKEOVER_SOCKET:
        "\\\\.\\pipe\\linger-bt-0123456789abcdef0123456789abcdef",
      LINGER_BROWSER_TAKEOVER_SECRET: "b".repeat(64),
    };
    const resolveWinBridge = vi.fn(async () => winPipeBridgeEnv);
    const localWin = setup({
      resolveBrowserTakeoverBridge: resolveWinBridge,
    });
    localWin.config.update({ localServer: true });
    try {
      await localWin.daemon.start(localWin.ctx);
      await vi.waitFor(() => expect(localWin.children).toHaveLength(1));
      expect(resolveWinBridge).toHaveBeenCalledTimes(1);
      expect(localWin.children[0]!.env.LINGER_BROWSER_TAKEOVER_SOCKET).toBe(
        winPipeBridgeEnv.LINGER_BROWSER_TAKEOVER_SOCKET,
      );
      expect(localWin.children[0]!.env.LINGER_BROWSER_TAKEOVER_SECRET).toBe(
        winPipeBridgeEnv.LINGER_BROWSER_TAKEOVER_SECRET,
      );
    } finally {
      await localWin.daemon.stop();
    }
  });

  it("omits takeover bridge env for incompatible legacy daemons and re-probes across reloadBinary", async () => {
    const bridgeEnv = {
      LINGER_BROWSER_TAKEOVER_SOCKET:
        "\\\\.\\pipe\\linger-bt-0123456789abcdef0123456789abcdef",
      LINGER_BROWSER_TAKEOVER_SECRET: "c".repeat(64),
    };
    const resolveBrowserTakeoverBridge = vi.fn(async () => bridgeEnv);
    const supportsBrowserTakeoverBridge = vi.fn(async (exe: string) =>
      exe.includes("v2-new"),
    );

    const env = setup({
      daemonExecutable: "/opt/linger/v1-legacy/linger-computer-daemon",
      resolveBrowserTakeoverBridge,
      supportsBrowserTakeoverBridge,
    });
    env.config.update({ localServer: true });
    try {
      await env.daemon.start(env.ctx);
      await vi.waitFor(() => expect(env.children).toHaveLength(1));
      expect(supportsBrowserTakeoverBridge).toHaveBeenCalledWith(
        "/opt/linger/v1-legacy/linger-computer-daemon",
      );
      expect(resolveBrowserTakeoverBridge).not.toHaveBeenCalled();
      expect(
        env.children[0]!.env.LINGER_BROWSER_TAKEOVER_SOCKET,
      ).toBeUndefined();
      expect(
        env.children[0]!.env.LINGER_BROWSER_TAKEOVER_SECRET,
      ).toBeUndefined();

      // Upgrade via reloadBinary to a compatible daemon binary.
      env.daemon.reloadBinary({
        spawn: env.spawn,
        daemonExecutable: "/opt/linger/v2-new/linger-computer-daemon",
        whenIdle: false,
      });
      await vi.waitFor(() => expect(env.children).toHaveLength(2));
      expect(supportsBrowserTakeoverBridge).toHaveBeenCalledWith(
        "/opt/linger/v2-new/linger-computer-daemon",
      );
      expect(resolveBrowserTakeoverBridge).toHaveBeenCalledTimes(1);
      expect(env.children[1]!.env.LINGER_BROWSER_TAKEOVER_SOCKET).toBe(
        bridgeEnv.LINGER_BROWSER_TAKEOVER_SOCKET,
      );
      expect(env.children[1]!.env.LINGER_BROWSER_TAKEOVER_SECRET).toBe(
        bridgeEnv.LINGER_BROWSER_TAKEOVER_SECRET,
      );

      // Rollback via reloadBinary to the older daemon binary omits bridge env again.
      env.daemon.reloadBinary({
        spawn: env.spawn,
        daemonExecutable: "/opt/linger/v1-legacy/linger-computer-daemon",
        whenIdle: false,
      });
      await vi.waitFor(() => expect(env.children).toHaveLength(3));
      expect(
        env.children[2]!.env.LINGER_BROWSER_TAKEOVER_SOCKET,
      ).toBeUndefined();
      expect(
        env.children[2]!.env.LINGER_BROWSER_TAKEOVER_SECRET,
      ).toBeUndefined();
    } finally {
      await env.daemon.stop();
    }
  });

  it("probes daemon capabilities CLI cleanly for modern vs legacy binaries", async () => {
    const dir = mkdtempSync(path.join(os.tmpdir(), "daemon-caps-"));
    try {
      const modernPath = path.join(dir, "modern-daemon.sh");
      writeFileSync(
        modernPath,
        `#!/bin/sh\nif [ "$1" = "capabilities" ]; then printf '{"browserTakeoverBridge":["darwin","linux","windows"]}\\n'; exit 0; fi\nexit 1\n`,
      );
      chmodSync(modernPath, 0o755);

      const legacyPath = path.join(dir, "legacy-daemon.sh");
      writeFileSync(
        legacyPath,
        `#!/bin/sh\necho "linger-computer-daemon requires --config <path>" >&2\nexit 1\n`,
      );
      chmodSync(legacyPath, 0o755);

      const flakyPath = path.join(dir, "flaky-daemon.sh");
      const markerPath = path.join(dir, "flaky.ran");
      writeFileSync(
        flakyPath,
        `#!/bin/sh\nif [ ! -f ${JSON.stringify(markerPath)} ]; then touch ${JSON.stringify(markerPath)}; exit 1; fi\nprintf '{"browserTakeoverBridge":["darwin","linux","windows"]}\\n'\nexit 0\n`,
      );
      chmodSync(flakyPath, 0o755);

      if (process.platform !== "win32") {
        expect(
          await probeDaemonBrowserTakeoverBridgeSupport(modernPath, "linux"),
        ).toBe(true);
        expect(
          await probeDaemonBrowserTakeoverBridgeSupport(modernPath, "win32"),
        ).toBe(true);
        expect(
          await probeDaemonBrowserTakeoverBridgeSupport(legacyPath, "linux"),
        ).toBe(false);
        expect(
          await probeDaemonBrowserTakeoverBridgeSupport(legacyPath, "win32"),
        ).toBe(false);
        // Transient probe failure must not poison subsequent retries.
        expect(
          await probeDaemonBrowserTakeoverBridgeSupport(flakyPath, "linux"),
        ).toBe(false);
        expect(
          await probeDaemonBrowserTakeoverBridgeSupport(flakyPath, "linux"),
        ).toBe(true);
      }
      expect(
        await probeDaemonBrowserTakeoverBridgeSupport(legacyPath, "darwin"),
      ).toBe(true);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });
});

describe("ComputerDaemonModule external foreground lease", () => {
  it("propagates external foreground lease commands, status events, and clears on daemon exit", async () => {
    const { daemon, ctx, bus, children } = setup();
    const leaseEvents: unknown[] = [];
    bus.on("foreground_lease.changed", (next) => leaseEvents.push(next));

    await daemon.start(ctx);
    const child = children[0]!;
    daemon.acquireForegroundLease({
      holderId: "live-skydive-1",
      ownerKind: "skydive",
      mode: "drive",
      ttlMs: 15_000,
      deferLocalUnifiedMemory: true,
    });
    expect(child.written).toContainEqual({
      type: "desktop.foreground_lease",
      action: "acquire",
      holder_id: "live-skydive-1",
      owner_kind: "skydive",
      mode: "drive",
      ttl_ms: 15_000,
      defer_local_unified_memory: true,
    });

    child.send({
      type: "status",
      gateway_state: "connected",
      active_operations: 0,
      active_model_invokes: 0,
      foreground_lease: {
        active: true,
        holder_id: "live-skydive-1",
        owner_kind: "skydive",
        mode: "drive",
        defer_local_unified_memory: true,
        expires_at: "2026-12-26T12:00:15Z",
      },
    });
    expect(daemon.foregroundLease()).toEqual({
      active: true,
      holderId: "live-skydive-1",
      ownerKind: "skydive",
      mode: "drive",
      deferLocalUnifiedMemory: true,
      expiresAt: "2026-12-26T12:00:15Z",
    });

    // Explicit empty or whitespace holderId must be a strict no-op and never
    // escalate to release_all.
    const writtenBeforeBlankRelease = child.written.length;
    daemon.releaseForegroundLease("");
    daemon.releaseForegroundLease("   ");
    expect(child.written.length).toBe(writtenBeforeBlankRelease);

    daemon.releaseForegroundLease("live-skydive-1");
    expect(child.written).toContainEqual({
      type: "desktop.foreground_lease",
      action: "release",
      holder_id: "live-skydive-1",
    });

    // Omitting holderId (undefined) explicitly requests release_all.
    daemon.releaseForegroundLease();
    expect(child.written).toContainEqual({
      type: "desktop.foreground_lease",
      action: "release_all",
    });

    // Daemon exit clears any reported lease immediately.
    child.exit(1, "boom");
    expect(daemon.foregroundLease()).toBeUndefined();
    expect(leaseEvents).toEqual([
      {
        active: true,
        holderId: "live-skydive-1",
        ownerKind: "skydive",
        mode: "drive",
        deferLocalUnifiedMemory: true,
        expiresAt: "2026-12-26T12:00:15Z",
      },
      undefined,
    ]);
    await daemon.stop("quit");

    // Explicit stop (#terminate) also clears an active lease immediately.
    const {
      daemon: stopDaemon,
      ctx: stopCtx,
      bus: stopBus,
      children: stopChildren,
    } = setup();
    const stopLeaseEvents: unknown[] = [];
    stopBus.on("foreground_lease.changed", (next) =>
      stopLeaseEvents.push(next),
    );
    await stopDaemon.start(stopCtx);
    stopChildren[0]!.send({
      type: "status",
      gateway_state: "connected",
      active_operations: 0,
      active_model_invokes: 0,
      foreground_lease: {
        active: true,
        holder_id: "live-skydive-stop",
        owner_kind: "skydive",
        mode: "drive",
        defer_local_unified_memory: false,
      },
    });
    expect(stopDaemon.foregroundLease()?.holderId).toBe("live-skydive-stop");
    await stopDaemon.stop("quit");
    expect(stopDaemon.foregroundLease()).toBeUndefined();
    expect(stopLeaseEvents).toEqual([
      {
        active: true,
        holderId: "live-skydive-stop",
        ownerKind: "skydive",
        mode: "drive",
        deferLocalUnifiedMemory: false,
      },
      undefined,
    ]);
  });
});
