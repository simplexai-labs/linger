import { execFileSync } from "node:child_process";
import {
  createHash,
  generateKeyPairSync,
  sign as cryptoSign,
  type KeyObject,
} from "node:crypto";
import {
  existsSync,
  mkdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";

import { tarCommand } from "@linger/local-installation/archive";
import {
  atomicPrivate,
  composeProject,
  instanceRoot,
  privateDirectory,
} from "@linger/local-installation/instance";
import {
  ACTIVE_KIT_RECORD_SCHEMA,
  currentKitTarget,
  writeActiveKitRecord,
} from "@linger/local-installation/localmodels-active";
import { BUNDLED_LOCALMODELS_KIT_FILENAME } from "@linger/local-installation/localmodels-tool";
import { describe, expect, it, vi } from "vitest";

import { NODE_RUNTIME_VERSION } from "../../../../scripts/local-computer-node-distributions.mjs";
import { ConfigStore } from "./config.js";
import { CredentialStore } from "./computer-credential.js";
import { EnrollmentModule } from "./enrollment.js";
import {
  isManagedLocalServerConfig,
  LocalServerModule,
  LocalServerUnverifiedError,
  type LocalServerIdentity,
} from "./local-server.js";
import { EventBus, ModuleHost } from "./modules.js";
import {
  fixtureNode,
  stubModule,
  tempDirectory,
  waitForInstaller,
} from "./test-support.js";

// These tests run the installer stub in real subprocesses.
vi.setConfig({ testTimeout: process.platform === "win32" ? 20_000 : 15_000 });

async function writeDesktopInstance(home: string, port: number): Promise<void> {
  const root = instanceRoot({ name: "desktop", home });
  await privateDirectory(root);
  await atomicPrivate(
    path.join(root, "instance.json"),
    JSON.stringify({
      schemaVersion: 1,
      name: "desktop",
      mode: "source-native",
      root,
      project: composeProject(root, "desktop"),
      origin: `http://localhost:${port}`,
      port,
      releaseDir: "/source",
      computerConfig: path.join(root, "computer", "config.json"),
      computerExecutable: "linger-computer",
    }) + "\n",
  );
}

// Writes the desktop instance and, unless pending, a native.env matching
// user.env, so a warm resume may take the fast-ready path.
function writeAppliedInstance(home: string, applied = true): void {
  const root = instanceRoot({ name: "desktop", home });
  mkdirSync(root, { recursive: true, mode: 0o700 });
  writeFileSync(
    path.join(root, "instance.json"),
    JSON.stringify({
      schemaVersion: 1,
      name: "desktop",
      mode: "source-native",
      root,
      project: composeProject(root, "desktop"),
      origin: "http://localhost:3000",
      port: 3000,
      releaseDir: "/source",
      computerConfig: path.join(root, "computer", "config.json"),
      computerExecutable: "linger-computer",
    }),
    { mode: 0o600 },
  );
  if (applied)
    writeFileSync(path.join(root, "native.env"), "", { mode: 0o600 });
}

function setupResumeFixture(
  installerScript: string,
  options: {
    home?: string;
    version?: string;
    platform?: NodeJS.Platform;
    arch?: string;
    sourceArchive?: { readonly url: string; readonly sha256: string };
    fetch?: typeof fetch;
    serverIdentity?: (
      home: string,
      origin: string,
    ) => Promise<LocalServerIdentity>;
    proveServer?: (server: LocalServerIdentity) => Promise<void>;
    resolveProxy?: (url: string) => Promise<string>;
    loginShellEnv?: Promise<Readonly<Record<string, string>> | undefined>;
    watchMs?: number;
    unreachableGraceMs?: number;
    withRecord?: boolean;
    // Leaves out native.env so user.env counts as not yet applied.
    userEnvironmentPending?: boolean;
    beforeResume?: () => Promise<void>;
    initialConfig?: Parameters<ConfigStore["update"]>[0];
    runtimeRefreshRetryDelaysMs?: readonly number[];
    kitPublicKeys?: Readonly<Record<string, KeyObject | string>>;
    onLog?: (entry: {
      level: string;
      event: string;
      fields?: Record<string, unknown>;
    }) => void;
  } = {},
) {
  const root = tempDirectory();
  const home = options.home ?? path.join(root, "home");
  const installerDirectory = path.join(root, "installer");
  mkdirSync(installerDirectory, { recursive: true });
  writeFileSync(path.join(installerDirectory, "installer.js"), installerScript);
  writeFileSync(
    path.join(installerDirectory, "package.json"),
    '{"type":"commonjs"}',
  );
  const platform = options.platform ?? "linux";
  const arch = options.arch ?? "x64";
  const node = path.join(home, "desktop", "node", `v${NODE_RUNTIME_VERSION}`);
  if (platform === "win32") {
    mkdirSync(node, { recursive: true });
    const binary = path.join(node, "node.exe");
    if (!existsSync(binary)) fixtureNode(binary);
  } else {
    mkdirSync(path.join(node, "bin"), { recursive: true });
    const binary = path.join(node, "bin", "node");
    if (!existsSync(binary)) fixtureNode(binary);
  }
  if (options.withRecord !== false) {
    mkdirSync(path.join(home, "desktop"), { recursive: true });
    writeFileSync(
      path.join(home, "desktop", "local-server.json"),
      JSON.stringify({
        home,
        repo: "/source",
        origin: "http://localhost:3000",
      }),
    );
    writeAppliedInstance(home, !options.userEnvironmentPending);
  }

  const logs: Array<{
    level: string;
    event: string;
    fields?: Record<string, unknown>;
  }> = [];
  const setServer = vi.fn(() => true);
  const hide = vi.fn();
  const loadServer = vi.fn();
  const showStarting = vi.fn();
  const showUpdating = vi.fn();
  const showStartFailed = vi.fn();
  const unenroll = vi.fn(async () => {});
  const bus = new EventBus();
  const config = new ConfigStore(path.join(root, "config.json"), {
    serverUrl: "http://localhost:3000",
    computerId: "cmp_1",
    ...options.initialConfig,
  });

  const module = new LocalServerModule({
    home,
    version: options.version ?? "0.16.20",
    installerDirectory,
    platform,
    arch,
    pollMs: 10,
    ...(options.sourceArchive ? { sourceArchive: options.sourceArchive } : {}),
    signIn: async () => {},
    ...(options.serverIdentity
      ? { serverIdentity: options.serverIdentity }
      : {}),
    ...(options.proveServer ? { proveServer: options.proveServer } : {}),
    fetch:
      options.fetch ??
      ((async () => {
        throw new Error("offline");
      }) as typeof fetch),
    resolveProxy: options.resolveProxy,
    ...(options.loginShellEnv ? { loginShellEnv: options.loginShellEnv } : {}),
    ...(options.watchMs ? { watchMs: options.watchMs } : {}),
    ...(options.unreachableGraceMs
      ? { unreachableGraceMs: options.unreachableGraceMs }
      : {}),
    ...(options.beforeResume ? { beforeResume: options.beforeResume } : {}),
    ...(options.runtimeRefreshRetryDelaysMs !== undefined
      ? { runtimeRefreshRetryDelaysMs: options.runtimeRefreshRetryDelaysMs }
      : {}),
    ...(options.kitPublicKeys ? { kitPublicKeys: options.kitPublicKeys } : {}),
  });

  const host = new ModuleHost(
    [
      {
        ...stubModule("WindowManager"),
        setServer,
        hide,
        loadServer,
        showStarting,
        showUpdating,
        showStartFailed,
      } as never,
      {
        ...stubModule("Enrollment"),
        unenroll,
      } as never,
      module,
    ],
    {
      config,
      bus,
      log: {
        info: (event, fields) => {
          const entry = { level: "info", event, fields };
          logs.push(entry);
          options.onLog?.(entry);
        },
        warn: (event, fields) => {
          const entry = { level: "warn", event, fields };
          logs.push(entry);
          options.onLog?.(entry);
        },
        error: (event, fields) => {
          const entry = { level: "error", event, fields };
          logs.push(entry);
          options.onLog?.(entry);
        },
      },
    },
  );

  return {
    home,
    installerDirectory,
    module,
    host,
    bus,
    config,
    logs,
    setServer,
    hide,
    loadServer,
    showStarting,
    showUpdating,
    showStartFailed,
  };
}

describe("LocalServerModule resume coordination", () => {
  it("passes resume_ready and emits structured stage logs", async () => {
    const f = setupResumeFixture(`
      setTimeout(() => {
        process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
      }, 40);
    `);

    await f.host.start();

    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    expect(f.showStarting).toHaveBeenCalledOnce();
    expect(f.setServer).toHaveBeenCalledWith(
      "http://localhost:3000",
      "http://localhost:3000",
      { reason: "resume_ready" },
    );

    const events = f.logs.map((entry) => entry.event);
    expect(events).toContain("local_server.resume_started");
    expect(events).toContain("local_server.resume_succeeded");
    const stages = f.logs
      .filter((entry) => entry.event === "local_server.resume_stage")
      .map((entry) => entry.fields?.stage);
    expect(stages).toEqual([
      "fast_ready_check",
      "ensure_node",
      "installer_resume",
    ]);

    const succeeded = f.logs.find(
      (entry) => entry.event === "local_server.resume_succeeded",
    );
    expect(typeof succeeded?.fields?.total_ms).toBe("number");
    expect(
      f.logs.find(
        (entry) => entry.event === "local_server.installer_resume_timings",
      ),
    ).toBeUndefined();
    await f.host.stop("quit");
  });

  it("logs valid warm and cold installer resumeTimings and ignores malformed shapes", async () => {
    const warm = setupResumeFixture(`
      process.stdout.write(JSON.stringify({
        code: 0,
        details: { origin: "http://localhost:3000" },
        resumeTimings: {
          path: "warm",
          probeMs: 42,
          totalMs: 185,
          restoreLocalModelsMs: 90,
          restoreByokGatewayMs: 12,
        },
      }) + "\\n");
    `);
    await warm.host.start();
    await waitForInstaller(() =>
      expect(warm.module.status().phase).toBe("ready"),
    );
    expect(
      warm.logs.find(
        (entry) => entry.event === "local_server.installer_resume_timings",
      ),
    ).toEqual({
      level: "info",
      event: "local_server.installer_resume_timings",
      fields: {
        instance: "desktop",
        path: "warm",
        probe_ms: 42,
        total_ms: 185,
        restore_local_models_ms: 90,
        restore_byok_gateway_ms: 12,
      },
    });
    await warm.host.stop("quit");

    const cold = setupResumeFixture(`
      process.stdout.write(JSON.stringify({
        code: 0,
        details: { origin: "http://localhost:3000" },
        resumeTimings: {
          path: "cold",
          probeMs: 15,
          coldStartMs: 2400,
          totalMs: 2450,
          restoreLocalModelsMs: -5,
        },
      }) + "\\n");
    `);
    await cold.host.start();
    await waitForInstaller(() =>
      expect(cold.module.status().phase).toBe("ready"),
    );
    expect(
      cold.logs.find(
        (entry) => entry.event === "local_server.installer_resume_timings",
      ),
    ).toEqual({
      level: "info",
      event: "local_server.installer_resume_timings",
      fields: {
        instance: "desktop",
        path: "cold",
        probe_ms: 15,
        total_ms: 2450,
        cold_start_ms: 2400,
      },
    });
    await cold.host.stop("quit");

    for (const invalid of [
      null,
      "warm",
      { path: "unknown", probeMs: 10, totalMs: 20 },
      { path: "warm", probeMs: -1, totalMs: 20 },
      { path: "warm", probeMs: 10 },
      { path: "cold", probeMs: 10, totalMs: "20" },
    ]) {
      const f = setupResumeFixture(`
        process.stdout.write(JSON.stringify({
          code: 0,
          details: { origin: "http://localhost:3000" },
          resumeTimings: ${JSON.stringify(invalid)},
        }) + "\\n");
      `);
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.installer_resume_timings",
        ),
      ).toBeUndefined();
      await f.host.stop("quit");
    }
  });

  it.each([
    ["PROXY 127.0.0.1:7890; DIRECT", "system", "http://127.0.0.1:7890"],
    ["DIRECT", "none", ""],
  ])(
    "passes the system proxy %s to the resume as LINGER_SYSTEM_HTTPS_PROXY",
    async (resolution, source, passed) => {
      vi.stubEnv("HTTPS_PROXY", undefined);
      vi.stubEnv("https_proxy", undefined);
      const resolveProxy = vi.fn(async () => resolution);
      const f = setupResumeFixture(
        `
      require("node:fs").writeFileSync(require("node:path").join(__dirname, "proxy.txt"), process.env.LINGER_SYSTEM_HTTPS_PROXY ?? "");
      process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
    `,
        { resolveProxy },
      );
      try {
        await f.host.start();
        await waitForInstaller(() =>
          expect(f.module.status().phase).toBe("ready"),
        );
        expect(resolveProxy).toHaveBeenCalledWith(
          "wss://stt-rt.soniox.com/transcribe-websocket",
        );
        expect(
          readFileSync(path.join(f.installerDirectory, "proxy.txt"), "utf8"),
        ).toBe(passed);
        expect(
          f.logs.find((entry) => entry.event === "local_server.system_proxy")
            ?.fields?.source,
        ).toBe(source);
        await f.host.stop("quit");
      } finally {
        vi.unstubAllEnvs();
      }
    },
  );

  it("passes login-shell HTTPS_PROXY and NO_PROXY to resume ahead of Chromium", async () => {
    vi.stubEnv("HTTPS_PROXY", undefined);
    vi.stubEnv("https_proxy", undefined);
    const resolveProxy = vi.fn(async () => "PROXY 127.0.0.1:9999");
    const f = setupResumeFixture(
      `
      require("node:fs").writeFileSync(
        require("node:path").join(__dirname, "proxy.json"),
        JSON.stringify({
          proxy: process.env.LINGER_SYSTEM_HTTPS_PROXY ?? "",
          noProxy: process.env.LINGER_SYSTEM_NO_PROXY ?? "",
        }),
      );
      process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
    `,
      {
        resolveProxy,
        loginShellEnv: Promise.resolve({
          HTTPS_PROXY: "http://127.0.0.1:7890",
          NO_PROXY: "corp.example, .internal",
        }),
      },
    );
    try {
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(resolveProxy).not.toHaveBeenCalled();
      expect(
        JSON.parse(
          readFileSync(path.join(f.installerDirectory, "proxy.json"), "utf8"),
        ),
      ).toEqual({
        proxy: "http://127.0.0.1:7890",
        noProxy: "corp.example,.internal",
      });
      expect(
        f.logs.find((entry) => entry.event === "local_server.system_proxy")
          ?.fields?.source,
      ).toBe("login shell");
      await f.host.stop("quit");
    } finally {
      vi.unstubAllEnvs();
    }
  });

  it("falls back to Chromium resolveProxy when loginShellEnv hangs during resume", async () => {
    vi.stubEnv("HTTPS_PROXY", undefined);
    vi.stubEnv("https_proxy", undefined);
    const resolveProxy = vi.fn(async () => "PROXY 127.0.0.1:7890");
    const f = setupResumeFixture(
      `
      require("node:fs").writeFileSync(require("node:path").join(__dirname, "proxy.txt"), process.env.LINGER_SYSTEM_HTTPS_PROXY ?? "");
      process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
    `,
      {
        resolveProxy,
        loginShellEnv: new Promise(() => undefined),
      },
    );
    try {
      await f.host.start();
      await vi.waitFor(() => expect(f.module.status().phase).toBe("ready"), {
        timeout: 5_000,
      });
      expect(resolveProxy).toHaveBeenCalledWith(
        "wss://stt-rt.soniox.com/transcribe-websocket",
      );
      expect(
        readFileSync(path.join(f.installerDirectory, "proxy.txt"), "utf8"),
      ).toBe("http://127.0.0.1:7890");
      expect(
        f.logs.find((entry) => entry.event === "local_server.system_proxy")
          ?.fields?.source,
      ).toBe("system");
      await f.host.stop("quit");
    } finally {
      vi.unstubAllEnvs();
    }
  });

  it("resumes without a proxy when resolving it hangs", async () => {
    vi.stubEnv("HTTPS_PROXY", undefined);
    vi.stubEnv("https_proxy", undefined);
    const f = setupResumeFixture(
      `
      process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
    `,
      { resolveProxy: () => new Promise<string>(() => undefined) },
    );
    try {
      await f.host.start();
      await vi.waitFor(() => expect(f.module.status().phase).toBe("ready"), {
        timeout: 5_000,
      });
      expect(
        f.logs.find((entry) => entry.event === "local_server.system_proxy")
          ?.fields?.source,
      ).toBe("unavailable");
      await f.host.stop("quit");
    } finally {
      vi.unstubAllEnvs();
    }
  });

  it("logs a BYOK gateway that did not come back and still resumes", async () => {
    const f = setupResumeFixture(`
      process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000", byokGateway: { code: "BYOK_UNREACHABLE", message: "Endpoint did not answer." } } }) + "\\n");
    `);

    await f.host.start();

    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    expect(f.showStartFailed).not.toHaveBeenCalled();
    expect(f.module.status().localModelsDegraded).toBeUndefined();
    expect(
      f.logs.find(
        (entry) => entry.event === "local_server.byok_gateway_unavailable",
      ),
    ).toEqual({
      level: "warn",
      event: "local_server.byok_gateway_unavailable",
      fields: { code: "BYOK_UNREACHABLE", message: "Endpoint did not answer." },
    });
    await f.host.stop("quit");
  });

  it("logs degraded local models and still resumes the workspace", async () => {
    const f = setupResumeFixture(`
      process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000", localModelsDegraded: { code: "LOCAL_MODELS_RECOVERY_REQUIRED", message: "The upstream tool could not verify the local stack binding.", reasons: ["binding-unavailable"] } } }) + "\\n");
    `);

    await f.host.start();

    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    expect(f.showStartFailed).not.toHaveBeenCalled();
    expect(f.module.status().localModelsDegraded).toEqual({
      code: "LOCAL_MODELS_RECOVERY_REQUIRED",
      message: "The upstream tool could not verify the local stack binding.",
      reasons: ["binding-unavailable"],
    });
    expect(
      f.logs.find(
        (entry) => entry.event === "local_server.local_models_unavailable",
      ),
    ).toEqual({
      level: "warn",
      event: "local_server.local_models_unavailable",
      fields: {
        code: "LOCAL_MODELS_RECOVERY_REQUIRED",
        message: "The upstream tool could not verify the local stack binding.",
        reasons: ["binding-unavailable"],
      },
    });
    await f.host.stop("quit");
  });

  it("does not emit computer.runtime when runtimeEnvironment is unchanged on resume", async () => {
    const f = setupResumeFixture(`
      process.stdout.write(JSON.stringify({
        code: 0,
        details: {
          origin: "http://localhost:3000",
        },
      }) + "\\n");
    `);
    const runtimeEvents = vi.fn();
    f.bus.on("computer.runtime", runtimeEvents);

    await f.host.start();

    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    expect(runtimeEvents).not.toHaveBeenCalled();
    await f.host.stop("quit");
  });

  it("emits computer.runtime once when resume updates runtimeEnvironment", async () => {
    const f = setupResumeFixture(`
      process.stdout.write(JSON.stringify({
        code: 0,
        details: {
          origin: "http://localhost:3000",
        },
        runtime: {
          setupChoice: "claude",
          environment: { LINGER_CLAUDE_PATH: "/mock/claude" },
        },
      }) + "\\n");
    `);
    const runtimeEvents = vi.fn();
    f.bus.on("computer.runtime", runtimeEvents);

    await f.host.start();

    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    expect(runtimeEvents).toHaveBeenCalledTimes(1);
    await f.host.stop("quit");
  });

  it("redacts query, hash, and secrets and bounds resume_failed errors to 500 chars", async () => {
    const longPadding = "x".repeat(600);
    const f = setupResumeFixture(`
      process.stdout.write(JSON.stringify({
        code: 1,
        message: "Failed at https://linger.example.com/auth?token=secret123#frag with Bearer super-secret-token-123 ${longPadding}"
      }) + "\\n");
    `);

    await f.host.start();
    await waitForInstaller(() =>
      expect(f.module.status().phase).toBe("failed"),
    );

    const failed = f.logs.find(
      (entry) => entry.event === "local_server.resume_failed",
    );
    expect(failed).toBeDefined();
    expect(failed?.fields?.stage).toBe("installer_resume");
    expect(typeof failed?.fields?.total_ms).toBe("number");
    const errorText = String(failed?.fields?.error ?? "");
    expect(errorText.length).toBeLessThanOrEqual(500);
    expect(errorText).not.toContain("token=secret123");
    expect(errorText).not.toContain("#frag");
    expect(errorText).not.toContain("super-secret-token-123");
    await f.host.stop("quit");
  });

  it("reports resumable() true for the resuming origin only, true for a valid matching record, and false for malformed or incomplete records", async () => {
    const f = setupResumeFixture(`
      setTimeout(() => {
        process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
      }, 60);
    `);

    await f.host.start();
    // An active resume vouches only for the origin it resumes, not for a
    // remote server the user switched to meanwhile.
    await expect(f.module.resumable("http://localhost:3000")).resolves.toBe(
      true,
    );
    await expect(f.module.resumable("http://localhost:9999")).resolves.toBe(
      false,
    );

    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    await expect(
      f.module.resumable("http://localhost:3000/rooms/1"),
    ).resolves.toBe(true);
    await expect(f.module.resumable("http://localhost:3001")).resolves.toBe(
      false,
    );

    const recordFile = path.join(f.home, "desktop", "local-server.json");
    writeFileSync(recordFile, "{not json");
    await expect(f.module.resumable("http://localhost:3000")).resolves.toBe(
      false,
    );

    writeFileSync(
      recordFile,
      JSON.stringify({ home: f.home, origin: "http://localhost:3000" }),
    );
    await expect(f.module.resumable("http://localhost:3000")).resolves.toBe(
      false,
    );
    await f.host.stop("quit");
  });

  it("completes cold reopen onto a new port even when a detached grandchild keeps stdout open", async () => {
    const f = setupResumeFixture(`
      const { spawn } = require("node:child_process");
      const { writeFileSync } = require("node:fs");
      const path = require("node:path");
      // Keep the write end of stdout open after the installer exits, as a
      // detached service on Windows can when inheriting pipe handles.
      const holder = spawn(process.execPath, ["-e", "setTimeout(() => {}, 30000)"], {
        detached: true,
        stdio: ["ignore", 1, "ignore"],
      });
      holder.unref();
      writeFileSync(path.join(process.env.LINGER_HOME, "holder.pid"), String(holder.pid));
      process.stdout.write(JSON.stringify({
        code: 0,
        details: { origin: "http://localhost:63009" },
      }) + "\\n", () => process.exit(0));
    `);

    try {
      await f.host.start();
      await vi.waitFor(() => expect(f.module.status().phase).toBe("ready"), {
        timeout: 5_000,
      });
      expect(f.setServer).toHaveBeenCalledWith(
        "http://localhost:63009",
        "http://localhost:3000",
        { reason: "resume_ready" },
      );
      const saved = JSON.parse(
        readFileSync(path.join(f.home, "desktop", "local-server.json"), "utf8"),
      ) as { origin: string };
      expect(saved.origin).toBe("http://localhost:63009");
      await expect(f.module.isStarting("http://localhost:63009")).resolves.toBe(
        false,
      );
    } finally {
      await f.host.stop("quit");
      const pidFile = path.join(f.home, "holder.pid");
      try {
        process.kill(Number(readFileSync(pidFile, "utf8")), "SIGKILL");
      } catch {
        // Already exited.
      }
    }
  });

  it("parses the installer outcome line even when a detached grandchild writes trailing non-JSON output", async () => {
    const f = setupResumeFixture(`
      const { spawn } = require("node:child_process");
      const { writeFileSync } = require("node:fs");
      const path = require("node:path");
      // Emit the installer outcome JSON, then have a detached grandchild write
      // both plain text and non-outcome JSON log lines while holding stdout open.
      const holder = spawn(
        process.execPath,
        [
          "-e",
          "process.stdout.write('service started\\n'); process.stdout.write(JSON.stringify({ level: 'info', msg: 'ready' }) + '\\n'); setTimeout(() => {}, 30000);",
        ],
        {
          detached: true,
          stdio: ["ignore", 1, "ignore"],
        },
      );
      holder.unref();
      writeFileSync(path.join(process.env.LINGER_HOME, "holder.pid"), String(holder.pid));
      process.stdout.write(JSON.stringify({
        code: 0,
        details: { origin: "http://localhost:63010" },
      }) + "\\n");
      setTimeout(() => process.exit(0), 60);
    `);

    try {
      await f.host.start();
      await vi.waitFor(() => expect(f.module.status().phase).toBe("ready"), {
        timeout: 5_000,
      });
      expect(f.setServer).toHaveBeenCalledWith(
        "http://localhost:63010",
        "http://localhost:3000",
        { reason: "resume_ready" },
      );
    } finally {
      await f.host.stop("quit");
      const pidFile = path.join(f.home, "holder.pid");
      try {
        process.kill(Number(readFileSync(pidFile, "utf8")), "SIGKILL");
      } catch {
        // Already exited.
      }
    }
  });

  it("adopts a verified live moved port from instance.json before showing Starting", async () => {
    const proved: LocalServerIdentity[] = [];
    const f = setupResumeFixture(
      `
        setTimeout(() => {
          process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:63009" } }) + "\\n");
        }, 40);
      `,
      {
        serverIdentity: async (_home, origin) => ({
          origin,
          teamhub: "http://127.0.0.1:8080",
          key: new Uint8Array([1, 2, 3]),
        }),
        proveServer: async (server) => {
          proved.push(server);
        },
        fetch: (async (input: string | URL | Request) => {
          const url = String(input);
          if (url.startsWith("http://localhost:63009"))
            return new Response(null, { status: 200 });
          throw new Error("connection refused");
        }) as typeof fetch,
      },
    );
    await writeDesktopInstance(f.home, 63009);

    await f.host.start();
    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    expect(proved).toEqual([
      expect.objectContaining({ origin: "http://localhost:63009" }),
    ]);
    expect(f.showStarting).not.toHaveBeenCalled();
    expect(f.setServer).toHaveBeenNthCalledWith(
      1,
      "http://localhost:63009",
      "http://localhost:3000",
      { reason: "port_moved" },
    );
    expect(f.setServer).toHaveBeenNthCalledWith(
      2,
      "http://localhost:63009",
      "http://localhost:63009",
      { reason: "resume_ready" },
    );
    await f.host.stop("quit");
  });

  it("does not adopt a moved port on the fast path when server identity verification fails", async () => {
    const f = setupResumeFixture(
      `
        setTimeout(() => {
          process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:63011" } }) + "\\n");
        }, 40);
      `,
      {
        serverIdentity: async (_home, origin) => ({
          origin,
          teamhub: "http://127.0.0.1:8080",
          key: new Uint8Array([1, 2, 3]),
        }),
        proveServer: async () => {
          throw new LocalServerUnverifiedError("proof_mismatch");
        },
        fetch: (async (input: string | URL | Request) => {
          const url = String(input);
          // Unrelated server answers 200 on the moved port.
          if (url.startsWith("http://localhost:63009"))
            return new Response(null, { status: 200 });
          throw new Error("connection refused");
        }) as typeof fetch,
      },
    );
    await writeDesktopInstance(f.home, 63009);

    await f.host.start();
    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    expect(f.showStarting).toHaveBeenCalledOnce();
    expect(f.setServer).toHaveBeenCalledExactlyOnceWith(
      "http://localhost:63011",
      "http://localhost:3000",
      { reason: "resume_ready" },
    );
    await f.host.stop("quit");
  });

  it("reports isStarting() true only while resuming and false once settled", async () => {
    const f = setupResumeFixture(`
      setTimeout(() => {
        process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
      }, 60);
    `);

    // Before start(), a valid matching record signals boot is about to resume.
    await expect(f.module.isStarting("http://localhost:3000")).resolves.toBe(
      true,
    );
    await f.host.start();
    await expect(f.module.isStarting("http://localhost:3000")).resolves.toBe(
      true,
    );
    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    await expect(f.module.isStarting("http://localhost:3000")).resolves.toBe(
      false,
    );
    await f.host.stop("quit");
  });

  describe("a ready server that stops answering", () => {
    // Counts its resumes, and succeeds at once.
    const counting = `
      if (process.argv.includes("--resume"))
        require("node:fs").appendFileSync(require("node:path").join(__dirname, "runs"), "x");
      process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
    `;
    const runs = (f: { installerDirectory: string }) => {
      try {
        return readFileSync(path.join(f.installerDirectory, "runs"), "utf8")
          .length;
      } catch {
        return 0;
      }
    };
    const answering = () => {
      const state = { up: true, unanswered: 0 };
      const probe = (async () => {
        if (!state.up) {
          state.unanswered++;
          throw new Error("offline");
        }
        return new Response(null, { status: 200 });
      }) as typeof fetch;
      return { state, fetch: probe };
    };
    const recoveries = (f: {
      logs: Array<{ event: string; fields?: unknown }>;
    }) =>
      f.logs
        .filter((entry) => entry.event === "local_server.unreachable_resume")
        .map((entry) => entry.fields);

    it("Retry resumes it again although the last resume succeeded", async () => {
      const server = answering();
      const f = setupResumeFixture(counting, { fetch: server.fetch });
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(runs(f)).toBe(1);
      server.state.up = false;
      f.bus.emit("local-server.retry");
      await waitForInstaller(() => expect(runs(f)).toBe(2));
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(recoveries(f)).toEqual([{ trigger: "retry" }]);
      expect(f.showStarting).toHaveBeenCalledOnce();
      await f.host.stop("quit");
    });

    it("Retry leaves a ready server that answers alone", async () => {
      const server = answering();
      const f = setupResumeFixture(counting, { fetch: server.fetch });
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      f.bus.emit("local-server.retry");
      await new Promise((resolve) => setTimeout(resolve, 200));
      expect(runs(f)).toBe(1);
      expect(recoveries(f)).toEqual([]);
      await f.host.stop("quit");
    });

    it("a failed load resumes it once its supervisor had time to restart it", async () => {
      const server = answering();
      const f = setupResumeFixture(counting, {
        fetch: server.fetch,
        unreachableGraceMs: 100,
      });
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      server.state.up = false;
      f.bus.emit("local-server.unreachable");
      // Further failed loads while it waits change nothing.
      f.bus.emit("local-server.unreachable");
      await new Promise((resolve) => setTimeout(resolve, 50));
      expect(runs(f)).toBe(1);
      await waitForInstaller(() => expect(runs(f)).toBe(2));
      // Three checks in a row went unanswered, then the resume's own one.
      expect(server.state.unanswered).toBeGreaterThanOrEqual(4);
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(recoveries(f)).toEqual([{ trigger: "load_failed" }]);
      await f.host.stop("quit");
    });

    it("a server its supervisor brings back within the grace is not resumed", async () => {
      const server = answering();
      const f = setupResumeFixture(counting, {
        fetch: server.fetch,
        unreachableGraceMs: 150,
      });
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      server.state.up = false;
      f.bus.emit("local-server.unreachable");
      setTimeout(() => {
        server.state.up = true;
      }, 50);
      await new Promise((resolve) => setTimeout(resolve, 400));
      expect(runs(f)).toBe(1);
      expect(recoveries(f)).toEqual([]);
      await f.host.stop("quit");
    });

    it("the watch resumes it while no window load fails, at most once a minute", async () => {
      const server = answering();
      const f = setupResumeFixture(counting, {
        fetch: server.fetch,
        watchMs: 30,
        unreachableGraceMs: 30,
      });
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      await new Promise((resolve) => setTimeout(resolve, 150));
      expect(runs(f)).toBe(1);
      server.state.up = false;
      await waitForInstaller(() => expect(runs(f)).toBe(2));
      await new Promise((resolve) => setTimeout(resolve, 400));
      expect(runs(f)).toBe(2);
      expect(recoveries(f)).toEqual([{ trigger: "watch" }]);
      await f.host.stop("quit");
    });

    it("a server that answers slower than the launch check is not taken for a stopped one", async () => {
      // Answers every check after 1.5 s, past the launch's 1 s fast check.
      const slow = (async (_input, init) => {
        if (init?.method !== "HEAD") throw new Error("offline");
        await new Promise<void>((resolve, reject) => {
          const timer = setTimeout(resolve, 1_500);
          init.signal?.addEventListener(
            "abort",
            () => {
              clearTimeout(timer);
              reject(new Error("timed out"));
            },
            { once: true },
          );
        });
        return new Response(null, { status: 200 });
      }) as typeof fetch;
      const f = setupResumeFixture(counting, {
        fetch: slow,
        watchMs: 30,
        unreachableGraceMs: 30,
      });
      await f.host.start();
      await vi.waitFor(() => expect(f.module.status().phase).toBe("ready"), {
        timeout: 5_000,
      });
      // The launch's fast check gave up on it, as before.
      expect(f.showStarting).toHaveBeenCalledOnce();
      f.bus.emit("local-server.unreachable");
      await new Promise((resolve) => setTimeout(resolve, 2_500));
      expect(runs(f)).toBe(1);
      expect(recoveries(f)).toEqual([]);
      expect(f.showStarting).toHaveBeenCalledOnce();
      await f.host.stop("quit");
    }, 15_000);

    it("a server that misses fewer checks in a row than required is not resumed", async () => {
      const server = answering();
      let misses = 0;
      const flaky = (async (input, init) => {
        if (init?.method === "HEAD" && misses > 0) {
          misses--;
          throw new Error("offline");
        }
        return server.fetch(input, init);
      }) as typeof fetch;
      const f = setupResumeFixture(counting, {
        fetch: flaky,
        unreachableGraceMs: 60,
      });
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      // Two of the three checks go unanswered, the last one answers.
      misses = 2;
      f.bus.emit("local-server.unreachable");
      await new Promise((resolve) => setTimeout(resolve, 300));
      expect(misses).toBe(0);
      expect(runs(f)).toBe(1);
      expect(recoveries(f)).toEqual([]);
      await f.host.stop("quit");
    });

    it("a stop ends the watch and a pending recovery", async () => {
      const server = answering();
      const f = setupResumeFixture(counting, {
        fetch: server.fetch,
        watchMs: 30,
        unreachableGraceMs: 100,
      });
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      server.state.up = false;
      f.bus.emit("local-server.unreachable");
      await f.host.stop("quit");
      await new Promise((resolve) => setTimeout(resolve, 300));
      expect(runs(f)).toBe(1);
    });

    it("suspends watch, unreachable, and retry recovery during V2 release transitions and resumes afterward", async () => {
      const server = answering();
      const f = setupResumeFixture(counting, {
        fetch: server.fetch,
        watchMs: 25,
        unreachableGraceMs: 25,
      });
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(runs(f)).toBe(1);

      const releaseOuter = await f.module.suspendRecovery(
        "apply:0.1.14-v2test.3",
      );
      const releaseNested = await f.module.suspendRecovery(
        "rollback:0.1.14-v2test.3",
      );

      // Server goes completely unreachable (simulating pre-backup stop and a
      // faulty new release crashing during the 60 s HealthWatchdog gate).
      server.state.up = false;
      f.bus.emit("local-server.unreachable");
      f.bus.emit("local-server.retry");
      await new Promise((resolve) => setTimeout(resolve, 180));
      expect(runs(f)).toBe(1);
      expect(recoveries(f)).toEqual([]);

      // Releasing one hold (and calling it twice idempotently) keeps recovery
      // suspended until every nested hold has released.
      releaseNested();
      releaseNested();
      f.bus.emit("local-server.retry");
      await new Promise((resolve) => setTimeout(resolve, 120));
      expect(runs(f)).toBe(1);
      expect(recoveries(f)).toEqual([]);

      // Releasing the final hold re-enables watch recovery.
      releaseOuter();
      await waitForInstaller(() => expect(runs(f)).toBe(2));
      expect(recoveries(f)).toEqual([{ trigger: "watch" }]);
      await f.host.stop("quit");
    });

    it("aborts an in-flight recovery grace wait immediately when suspendRecovery is called", async () => {
      const server = answering();
      const f = setupResumeFixture(counting, {
        fetch: server.fetch,
        watchMs: 25,
        unreachableGraceMs: 5_000,
      });
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(runs(f)).toBe(1);

      // Start an unreachable recovery grace wait, then immediately enter a V2
      // release transition before the grace window elapses.
      server.state.up = false;
      f.bus.emit("local-server.unreachable");
      await new Promise((resolve) => setTimeout(resolve, 40));

      const startedSuspend = Date.now();
      const release = await f.module.suspendRecovery("apply:0.1.14-v2test.3");
      const suspendMs = Date.now() - startedSuspend;
      expect(suspendMs).toBeLessThan(2_000);

      // Wait longer than a short watch cycle while suspended: recovery must
      // never revive the previous release.
      await new Promise((resolve) => setTimeout(resolve, 200));
      expect(runs(f)).toBe(1);
      expect(recoveries(f)).toEqual([]);

      release();
      await f.host.stop("quit");
    });

    it.each([502, 503])(
      "treats /readyz %i as unreachable during launch and watch even when / answers 200",
      async (degradedStatus) => {
        // /readyz stays degraded until this many resumes have run, so the
        // server turns healthy the moment the expected resume finishes and
        // the 30 ms watch cannot race the assertions into an extra recovery.
        let healthyAfterRuns = 1;
        const probe = vi.fn(async (input: string | URL | Request) => {
          const url = new URL(
            typeof input === "string" ? input : input.toString(),
          );
          if (url.pathname === "/readyz") {
            return new Response(null, {
              status: runs(f) >= healthyAfterRuns ? 200 : degradedStatus,
            });
          }
          return new Response(null, { status: 200 });
        }) as typeof fetch;
        const f = setupResumeFixture(counting, {
          fetch: probe,
          watchMs: 30,
          unreachableGraceMs: 30,
        });
        await f.host.start();
        await waitForInstaller(() =>
          expect(f.module.status().phase).toBe("ready"),
        );
        expect(f.showStarting).toHaveBeenCalledOnce();
        expect(runs(f)).toBe(1);

        await new Promise((resolve) => setTimeout(resolve, 100));
        expect(runs(f)).toBe(1);

        healthyAfterRuns = 2;
        await waitForInstaller(() => expect(runs(f)).toBe(2));
        expect(recoveries(f)).toEqual([{ trigger: "watch" }]);
        await f.host.stop("quit");
      },
    );

    it("falls back to HEAD / when an older server returns 404 for /readyz", async () => {
      const probe = vi.fn(async (input: string | URL | Request) => {
        const url = new URL(
          typeof input === "string" ? input : input.toString(),
        );
        if (url.pathname === "/readyz") {
          return new Response(null, { status: 404 });
        }
        return new Response(null, { status: 200 });
      }) as typeof fetch;
      const f = setupResumeFixture(counting, { fetch: probe });
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(f.showStarting).not.toHaveBeenCalled();
      expect(probe).toHaveBeenCalledWith(
        "http://localhost:3000/readyz",
        expect.objectContaining({ method: "HEAD" }),
      );
      expect(probe).toHaveBeenCalledWith(
        "http://localhost:3000",
        expect.objectContaining({ method: "HEAD" }),
      );
      await f.host.stop("quit");
    });

    it("passes resume_revived when fast_ready_check passed yet --resume reports a cold path", async () => {
      const probe = vi.fn(
        async () => new Response(null, { status: 200 }),
      ) as typeof fetch;
      const f = setupResumeFixture(
        `
          process.stdout.write(JSON.stringify({
            code: 0,
            details: { origin: "http://localhost:3000" },
            resumeTimings: {
              path: "cold",
              probeMs: 12,
              coldStartMs: 1500,
              totalMs: 1520,
            },
          }) + "\\n");
        `,
        { fetch: probe },
      );
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(f.showStarting).not.toHaveBeenCalled();
      expect(f.setServer).toHaveBeenCalledWith(
        "http://localhost:3000",
        "http://localhost:3000",
        { reason: "resume_revived" },
      );
      await f.host.stop("quit");
    });

    it("keeps resume_ready on warm resume", async () => {
      const probe = vi.fn(
        async () => new Response(null, { status: 200 }),
      ) as typeof fetch;
      const f = setupResumeFixture(
        `
          process.stdout.write(JSON.stringify({
            code: 0,
            details: {
              origin: "http://localhost:3000",
            },
            resumeTimings: {
              path: "warm",
              probeMs: 10,
              totalMs: 40,
            },
          }) + "\\n");
        `,
        { fetch: probe },
      );
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(f.showStarting).not.toHaveBeenCalled();
      expect(f.setServer).toHaveBeenCalledWith(
        "http://localhost:3000",
        "http://localhost:3000",
        { reason: "resume_ready" },
      );
      await f.host.stop("quit");
    });
  });

  describe("localServer config flag lifecycle", () => {
    const VALID_TOKEN = "sr1.payload." + "b".repeat(32);

    function startNextLaunch(options: {
      home: string;
      config: ConfigStore;
      credentials: CredentialStore;
      probe: typeof fetch;
    }) {
      const bus = new EventBus();
      const hide = vi.fn();
      const loadServer = vi.fn();
      const logs: Array<{
        level: string;
        event: string;
        fields?: Record<string, unknown>;
      }> = [];
      const local = new LocalServerModule({
        home: options.home,
        version: "0.16.20",
        installerDirectory: tempDirectory(),
        platform: "linux",
        arch: "x64",
        pollMs: 10,
        signIn: async () => {},
        fetch: options.probe,
      });
      const host = new ModuleHost(
        [
          stubModule("Config"),
          new EnrollmentModule({
            defaultDisplayName: "Desk",
            credentials: options.credentials,
            sessionCookie: async () => undefined,
          }),
          {
            ...stubModule("WindowManager"),
            setServer: vi.fn(() => true),
            hide,
            loadServer,
            showStarting: vi.fn(),
            showUpdating: vi.fn(),
            showStartFailed: vi.fn(),
          } as never,
          local,
        ],
        {
          config: options.config,
          bus,
          log: {
            info: (event, fields) =>
              logs.push({ level: "info", event, fields }),
            warn: (event, fields) =>
              logs.push({ level: "warn", event, fields }),
            error: (event, fields) =>
              logs.push({ level: "error", event, fields }),
          },
        },
      );
      return { host, bus, hide, loadServer, logs };
    }

    it("stamps localServer on resume, preserves it on server.moved, and sets it false on server.changed", async () => {
      const f = setupResumeFixture(`
        process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
      `);
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(f.config.get().localServer).toBe(true);

      // Moving ports for the same local server preserves localServer.
      f.bus.emit(
        "server.moved",
        "http://localhost:3000",
        "http://localhost:3001",
      );
      expect(f.config.get().localServer).toBe(true);

      // Switching to another server explicitly marks localServer false.
      f.bus.emit("server.changed", "https://team.example.com");
      expect(f.config.get().localServer).toBe(false);
      await f.host.stop("quit");
    });

    it("keeps preferredRuntime and runtimeEnvironment on reset and does not wipe an external localhost dev server after server.changed", async () => {
      const f = setupResumeFixture(
        `
          process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
        `,
        {
          initialConfig: {
            localServer: true,
            preferredRuntime: "pi",
            runtimeEnvironment: { LINGER_PI_PATH: "/home/.simplexai/bin/pi" },
          },
        },
      );
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );

      const opened = vi.fn();
      f.bus.on("setup.open", opened);
      f.bus.emit("local-server.reset");
      await waitForInstaller(() => expect(opened).toHaveBeenCalledOnce());
      expect(f.hide).toHaveBeenCalledOnce();
      expect(f.loadServer).toHaveBeenCalledOnce();
      expect(f.config.get().serverUrl).toBeUndefined();
      expect(f.config.get().localServer).toBeUndefined();
      expect(f.config.get().preferredRuntime).toBe("pi");
      expect(f.config.get().runtimeEnvironment).toEqual({
        LINGER_PI_PATH: "/home/.simplexai/bin/pi",
      });

      // User connects to an external localhost dev server instead; switching
      // servers emits server.changed, which explicitly marks localServer false.
      const credentials = new CredentialStore(
        path.join(tempDirectory(), "credential.json"),
      );
      credentials.write({
        computerId: "cmp_dev",
        gatewayUrl: "ws://127.0.0.1:5173/v1/runner-gateway",
        token: VALID_TOKEN,
      });
      f.config.update({
        serverUrl: "http://localhost:5173",
        computerId: "cmp_dev",
        ownerActorId: "act_dev",
      });
      f.bus.emit("server.changed", "http://localhost:5173");
      expect(f.config.get().localServer).toBe(false);
      await f.host.stop("quit");

      // Next launch with the external dev server stopped leaves it intact.
      const probe = vi.fn(async () => {
        throw new Error("ECONNREFUSED");
      }) as unknown as typeof fetch;
      const next = startNextLaunch({
        home: f.home,
        config: f.config,
        credentials,
        probe,
      });
      await next.host.start();
      expect(probe).not.toHaveBeenCalled();
      expect(f.config.get().serverUrl).toBe("http://localhost:5173");
      expect(f.config.get().computerId).toBe("cmp_dev");
      expect(f.config.get().preferredRuntime).toBe("pi");
      expect(f.config.get().runtimeEnvironment).toEqual({
        LINGER_PI_PATH: "/home/.simplexai/bin/pi",
      });
      expect(credentials.read()?.computerId).toBe("cmp_dev");
      await next.host.stop("quit");
    });

    it.each([
      { label: "modern localServer: true", localServer: true as const },
      { label: "legacy unset localServer", localServer: undefined },
    ])(
      "marks localServer false on server.changed ($label) so a stopped external localhost dev server is not wiped on next launch",
      async ({ localServer }) => {
        const f = setupResumeFixture(
          `
            process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
          `,
          {
            withRecord: localServer === true,
            initialConfig: {
              ...(localServer !== undefined ? { localServer } : {}),
              preferredRuntime: "claude",
              runtimeEnvironment: {
                LINGER_CLAUDE_PATH: "/home/.simplexai/bin/claude",
              },
            },
            fetch: (async () =>
              new Response(null, { status: 200 })) as typeof fetch,
          },
        );
        await f.host.start();
        if (localServer === true) {
          await waitForInstaller(() =>
            expect(f.module.status().phase).toBe("ready"),
          );
          rmSync(path.join(f.home, "desktop", "local-server.json"), {
            force: true,
          });
        }

        f.config.update({
          serverUrl: "http://localhost:5173",
          computerId: "cmp_dev",
          ownerActorId: "act_dev",
        });
        f.bus.emit("server.changed", "http://localhost:5173");
        expect(f.config.get().localServer).toBe(false);
        await f.host.stop("quit");

        const credentials = new CredentialStore(
          path.join(tempDirectory(), "credential.json"),
        );
        credentials.write({
          computerId: "cmp_dev",
          gatewayUrl: "ws://127.0.0.1:5173/v1/runner-gateway",
          token: VALID_TOKEN,
        });
        const probe = vi.fn(async () => {
          throw new Error("ECONNREFUSED");
        }) as unknown as typeof fetch;
        const next = startNextLaunch({
          home: f.home,
          config: f.config,
          credentials,
          probe,
        });
        await next.host.start();
        expect(probe).not.toHaveBeenCalled();
        expect(f.config.get().serverUrl).toBe("http://localhost:5173");
        expect(f.config.get().computerId).toBe("cmp_dev");
        expect(credentials.read()?.computerId).toBe("cmp_dev");
        await next.host.stop("quit");
      },
    );

    it("clears the active local origin on server.changed so local -> remote -> external localhost on the same port sets localServer false", async () => {
      const f = setupResumeFixture(
        `
          process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
        `,
        {
          initialConfig: {
            preferredRuntime: "codex",
          },
        },
      );
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(f.config.get().localServer).toBe(true);

      // Local -> remote clears both the tracked local origin and localServer.
      f.config.update({ serverUrl: "https://team.example.com" });
      f.bus.emit("server.changed", "https://team.example.com");
      expect(f.config.get().localServer).toBe(false);

      // Remove the local record and point manually at an external server on
      // the same loopback port; #origin was cleared so server.changed does not
      // treat it as Desktop's own local server.
      rmSync(path.join(f.home, "desktop", "local-server.json"), {
        force: true,
      });
      f.config.update({
        serverUrl: "http://localhost:3000",
        localServer: undefined,
      });
      f.bus.emit("server.changed", "http://localhost:3000");
      expect(f.config.get().localServer).toBe(false);
      await expect(f.module.ownsWindow()).resolves.toBe(false);
      await f.host.stop("quit");
    });
  });
});

describe("orphaned local server recovery during LocalServerModule.start()", () => {
  const VALID_TOKEN = "sr1.payload." + "a".repeat(32);

  function setupOrphanStart(
    initial: Parameters<ConfigStore["update"]>[0],
    options: {
      record?: "valid" | "corrupt" | "notdir" | "missing";
      reachable?: boolean;
    } = {},
  ) {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const installerDirectory = path.join(root, "installer");
    mkdirSync(installerDirectory, { recursive: true });
    writeFileSync(
      path.join(installerDirectory, "installer.js"),
      `process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");`,
    );
    writeFileSync(
      path.join(installerDirectory, "package.json"),
      '{"type":"commonjs"}',
    );
    const config = new ConfigStore(path.join(root, "config.json"), {
      ownerActorId: "act_1",
      ...initial,
    });
    const credentials = new CredentialStore(path.join(root, "credential.json"));
    credentials.write({
      computerId: initial.computerId ?? "cmp_1",
      gatewayUrl: "ws://127.0.0.1:4100/v1/runner-gateway",
      token: VALID_TOKEN,
    });
    if (options.record === "valid" || options.record === "corrupt") {
      mkdirSync(path.join(home, "desktop"), { recursive: true });
      if (options.record === "valid") {
        const node = path.join(
          home,
          "desktop",
          "node",
          `v${NODE_RUNTIME_VERSION}`,
        );
        mkdirSync(path.join(node, "bin"), { recursive: true });
        fixtureNode(path.join(node, "bin", "node"));
        writeFileSync(
          path.join(home, "desktop", "local-server.json"),
          JSON.stringify({
            home,
            repo: "/source",
            origin: initial.serverUrl ?? "http://localhost:3000",
          }),
        );
      } else {
        writeFileSync(
          path.join(home, "desktop", "local-server.json"),
          "{not json",
        );
      }
    } else if (options.record === "notdir") {
      mkdirSync(home, { recursive: true });
      // Putting a file where the desktop directory belongs triggers ENOTDIR.
      writeFileSync(path.join(home, "desktop"), "not-a-dir");
    }
    const logs: Array<{
      level: string;
      event: string;
      fields?: Record<string, unknown>;
    }> = [];
    const probe = vi.fn(async () => {
      if (options.reachable) return new Response(null, { status: 200 });
      throw new Error("ECONNREFUSED");
    }) as unknown as typeof fetch;
    const hide = vi.fn();
    const loadServer = vi.fn();
    const bus = new EventBus();
    const setupOpened = vi.fn();
    const computerChanged = vi.fn();
    bus.on("setup.open", setupOpened);
    bus.on("computer.changed", computerChanged);

    const enrollment = new EnrollmentModule({
      defaultDisplayName: "Desk",
      credentials,
      sessionCookie: async () => undefined,
    });
    const module = new LocalServerModule({
      home,
      version: "0.16.20",
      installerDirectory,
      platform: "linux",
      arch: "x64",
      pollMs: 10,
      signIn: async () => {},
      fetch: probe,
    });
    const host = new ModuleHost(
      [
        stubModule("Config"),
        enrollment,
        {
          ...stubModule("WindowManager"),
          setServer: vi.fn(() => true),
          hide,
          loadServer,
          showStarting: vi.fn(),
          showUpdating: vi.fn(),
          showStartFailed: vi.fn(),
        } as never,
        module,
      ],
      {
        config,
        bus,
        log: {
          info: (event, fields) => logs.push({ level: "info", event, fields }),
          warn: (event, fields) => logs.push({ level: "warn", event, fields }),
          error: (event, fields) =>
            logs.push({ level: "error", event, fields }),
        },
      },
    );
    return {
      home,
      config,
      credentials,
      logs,
      probe,
      hide,
      loadServer,
      setupOpened,
      computerChanged,
      host,
      module,
    };
  }

  it("resets stale local config via Enrollment.unenroll() and hides the main window when local-server.json is ENOENT and localhost is unreachable", async () => {
    const f = setupOrphanStart({
      serverUrl: "http://localhost:3000",
      localServer: true,
      computerId: "cmp_1",
      tenantId: "ten_1",
      ownerActorId: "act_1",
      daemonId: "dmn_1",
      preferredRuntime: "pi",
      runtimeEnvironment: { LINGER_PI_PATH: "/home/.simplexai/bin/pi" },
      language: "zh-CN",
      preventSleep: true,
      permissionsAsked: ["folders"],
      updateFeedUrl: "https://updates.example.com/releases",
      diagnosticsUploadUrl: "https://diagnostics.example.com/upload",
      window: { x: 10, y: 20, width: 1200, height: 800 },
    });

    await f.host.start();

    expect(f.credentials.read()).toBeUndefined();
    expect(f.computerChanged).toHaveBeenCalledWith(undefined);
    expect(f.hide).toHaveBeenCalledOnce();
    expect(f.loadServer).toHaveBeenCalledOnce();
    expect(f.setupOpened).toHaveBeenCalledOnce();
    expect(f.config.get()).toMatchObject({
      serverUrl: undefined,
      localServer: undefined,
      computerId: undefined,
      tenantId: undefined,
      ownerActorId: undefined,
      daemonId: undefined,
      preferredRuntime: "pi",
      runtimeEnvironment: { LINGER_PI_PATH: "/home/.simplexai/bin/pi" },
      language: "zh-CN",
      preventSleep: true,
      permissionsAsked: ["folders"],
      updateFeedUrl: "https://updates.example.com/releases",
      diagnosticsUploadUrl: "https://diagnostics.example.com/upload",
      window: { x: 10, y: 20, width: 1200, height: 800 },
    });
    expect(f.logs).toContainEqual({
      level: "warn",
      event: "local_server.orphaned_config_reset",
      fields: { server_url: "http://localhost:3000" },
    });
    expect(f.logs).toContainEqual({
      level: "info",
      event: "enrollment.cleared",
      fields: undefined,
    });
    await f.host.stop("quit");
  });

  it.each([
    {
      label: "preferredRuntime",
      extra: { preferredRuntime: "claude" as const },
    },
    {
      label: "runtimeEnvironment",
      extra: { runtimeEnvironment: { LINGER_CODEX_PATH: "/opt/codex" } },
    },
  ])(
    "recovers legacy local configs without localServer flag when $label is set",
    async ({ extra }) => {
      const f = setupOrphanStart({
        serverUrl: "http://127.0.0.1:3000",
        computerId: "cmp_legacy",
        ...extra,
      });

      await f.host.start();

      expect(f.config.get().computerId).toBeUndefined();
      expect(f.config.get().serverUrl).toBeUndefined();
      expect(f.credentials.read()).toBeUndefined();
      expect(f.setupOpened).toHaveBeenCalledOnce();
      await f.host.stop("quit");
    },
  );

  it("does not reset an external localhost developer server config", async () => {
    const f = setupOrphanStart({
      serverUrl: "http://localhost:3000",
      computerId: "cmp_dev",
    });

    await f.host.start();

    expect(f.probe).not.toHaveBeenCalled();
    expect(f.setupOpened).not.toHaveBeenCalled();
    expect(f.config.get().computerId).toBe("cmp_dev");
    expect(f.config.get().serverUrl).toBe("http://localhost:3000");
    expect(f.credentials.read()?.computerId).toBe("cmp_dev");
    await f.host.stop("quit");
  });

  it("does not reset an external localhost config explicitly marked localServer: false", async () => {
    const f = setupOrphanStart({
      serverUrl: "http://localhost:3000",
      localServer: false,
      computerId: "cmp_dev",
      preferredRuntime: "codex",
      runtimeEnvironment: { LINGER_CODEX_PATH: "/opt/codex" },
    });

    await f.host.start();

    expect(f.probe).not.toHaveBeenCalled();
    expect(f.setupOpened).not.toHaveBeenCalled();
    expect(f.config.get().computerId).toBe("cmp_dev");
    expect(f.credentials.read()?.computerId).toBe("cmp_dev");
    await f.host.stop("quit");
  });

  it("does not reset a remote team server config", async () => {
    const f = setupOrphanStart({
      serverUrl: "https://team.example.com",
      computerId: "cmp_team",
      preferredRuntime: "codex",
    });

    await f.host.start();

    expect(f.probe).not.toHaveBeenCalled();
    expect(f.setupOpened).not.toHaveBeenCalled();
    expect(f.config.get().computerId).toBe("cmp_team");
    expect(f.credentials.read()?.computerId).toBe("cmp_team");
    await f.host.stop("quit");
  });

  it("does not reset when the localhost server still answers even if local-server.json is missing", async () => {
    const f = setupOrphanStart(
      {
        serverUrl: "http://localhost:3000",
        localServer: true,
        computerId: "cmp_alive",
      },
      { reachable: true },
    );

    await f.host.start();

    expect(f.probe).toHaveBeenCalledOnce();
    expect(f.probe).toHaveBeenCalledWith(
      "http://localhost:3000",
      expect.objectContaining({ method: "HEAD" }),
    );
    expect(f.setupOpened).not.toHaveBeenCalled();
    expect(f.config.get().computerId).toBe("cmp_alive");
    expect(f.credentials.read()?.computerId).toBe("cmp_alive");
    await f.host.stop("quit");
  });

  it("does not reset when local-server.json still exists (valid or corrupt)", async () => {
    const valid = setupOrphanStart(
      {
        serverUrl: "http://localhost:3000",
        localServer: true,
        computerId: "cmp_1",
      },
      { record: "valid", reachable: false },
    );
    await valid.host.start();
    await waitForInstaller(() =>
      expect(valid.module.status().phase).toBe("ready"),
    );
    expect(valid.setupOpened).not.toHaveBeenCalled();
    expect(valid.config.get().computerId).toBe("cmp_1");
    expect(valid.credentials.read()?.computerId).toBe("cmp_1");
    await valid.host.stop("quit");

    const corrupt = setupOrphanStart(
      {
        serverUrl: "http://localhost:3000",
        localServer: true,
        computerId: "cmp_corrupt",
      },
      { record: "corrupt", reachable: false },
    );
    await corrupt.host.start();
    expect(corrupt.probe).not.toHaveBeenCalled();
    expect(corrupt.setupOpened).not.toHaveBeenCalled();
    expect(corrupt.config.get().computerId).toBe("cmp_corrupt");
    expect(corrupt.credentials.read()?.computerId).toBe("cmp_corrupt");
    await corrupt.host.stop("quit");
  });

  it("does not reset when reading local-server.json fails with a non-ENOENT error", async () => {
    const f = setupOrphanStart(
      {
        serverUrl: "http://localhost:3000",
        localServer: true,
        computerId: "cmp_notdir",
      },
      { record: "notdir" },
    );

    await f.host.start();

    expect(f.probe).not.toHaveBeenCalled();
    expect(f.setupOpened).not.toHaveBeenCalled();
    expect(f.config.get().computerId).toBe("cmp_notdir");
    expect(f.credentials.read()?.computerId).toBe("cmp_notdir");
    await f.host.stop("quit");
  });

  it("recognizes IPv6 loopback hosts in isManagedLocalServerConfig", () => {
    expect(
      isManagedLocalServerConfig({
        serverUrl: "http://[::1]:3000",
        localServer: true,
      }),
    ).toBe(true);
    expect(
      isManagedLocalServerConfig({
        serverUrl: "http://[::1]:3000",
        localServer: false,
        preferredRuntime: "codex",
      }),
    ).toBe(false);
  });
});

function createValidRepo(root: string): string {
  const repo = path.join(root, "valid-repo");
  mkdirSync(path.join(repo, "scripts"), { recursive: true });
  writeFileSync(
    path.join(repo, "package.json"),
    JSON.stringify({ name: "linger" }),
  );
  writeFileSync(path.join(repo, "scripts", "source-native.mjs"), "// stub\n");
  return repo;
}

describe("LocalServerModule warm restart fast path", () => {
  it("reaches ready immediately while reconciling in the background and adopting runtime updates", async () => {
    const root = tempDirectory();
    const repo = createValidRepo(root);
    const gateFile = path.join(root, "release-resume.flag");
    const home = path.join(root, "home");
    const installerDirectory = path.join(root, "installer");
    mkdirSync(installerDirectory, { recursive: true });
    writeFileSync(
      path.join(installerDirectory, "package.json"),
      '{"type":"commonjs"}',
    );
    writeFileSync(
      path.join(installerDirectory, "installer.js"),
      `
        const fs = require("node:fs");
        const gate = ${JSON.stringify(gateFile)};
        const timer = setInterval(() => {
          if (!fs.existsSync(gate)) return;
          clearInterval(timer);
          process.stdout.write(JSON.stringify({
            code: 0,
            details: {
              origin: "http://localhost:3000",
            },
            runtime: {
              environment: {
                LINGER_LOCALMODELS_BIN: "/tools/localmodels-new",
                CODEX_HOME: "/home/codex",
              },
            },
          }) + "\\n");
        }, 20);
      `,
    );
    const node = path.join(home, "desktop", "node", `v${NODE_RUNTIME_VERSION}`);
    mkdirSync(path.join(node, "bin"), { recursive: true });
    fixtureNode(path.join(node, "bin", "node"));
    mkdirSync(path.join(home, "desktop"), { recursive: true });
    writeFileSync(
      path.join(home, "desktop", "local-server.json"),
      JSON.stringify({
        home,
        repo,
        origin: "http://localhost:3000",
        version: "0.16.20",
      }),
    );
    writeAppliedInstance(home);

    const logs: Array<{
      level: string;
      event: string;
      fields?: Record<string, unknown>;
    }> = [];
    const setServer = vi.fn(() => true);
    const showStarting = vi.fn();
    const showStartFailed = vi.fn();
    const bus = new EventBus();
    const runtimeEvents = vi.fn();
    bus.on("computer.runtime", runtimeEvents);
    const config = new ConfigStore(path.join(root, "config.json"), {
      serverUrl: "http://localhost:3000",
      computerId: "cmp_1",
      runtimeEnvironment: {
        LINGER_LOCALMODELS_BIN: "/tools/localmodels-old",
      },
    });
    const module = new LocalServerModule({
      home,
      version: "0.16.20",
      installerDirectory,
      platform: "linux",
      arch: "x64",
      pollMs: 10,
      signIn: async () => {},
      serverIdentity: async () => ({
        origin: "http://localhost:3000",
        teamhub: "http://127.0.0.1:8080",
        key: new Uint8Array(32),
      }),
      proveServer: async () => {},
      fetch: (async () => new Response("", { status: 200 })) as typeof fetch,
    });
    const host = new ModuleHost(
      [
        {
          ...stubModule("WindowManager"),
          setServer,
          hide: vi.fn(),
          loadServer: vi.fn(),
          showStarting,
          showUpdating: vi.fn(),
          showStartFailed,
        } as never,
        {
          ...stubModule("Enrollment"),
          unenroll: vi.fn(async () => {}),
        } as never,
        module,
      ],
      {
        config,
        bus,
        log: {
          info: (event, fields) => logs.push({ level: "info", event, fields }),
          warn: (event, fields) => logs.push({ level: "warn", event, fields }),
          error: (event, fields) =>
            logs.push({ level: "error", event, fields }),
        },
      },
    );

    await host.start();

    // Ready BEFORE the background installer is released.
    await waitForInstaller(() => expect(module.status().phase).toBe("ready"));
    expect(showStarting).not.toHaveBeenCalled();
    expect(setServer).toHaveBeenCalledWith(
      "http://localhost:3000",
      "http://localhost:3000",
      { reason: "resume_ready" },
    );
    const fastLog = logs.find(
      (entry) => entry.event === "local_server.resume_fast_ready",
    );
    expect(typeof fastLog?.fields?.ms).toBe("number");
    expect(
      logs.find((entry) => entry.event === "local_server.resume_succeeded"),
    ).toBeUndefined();

    // Release background reconcile and verify runtime update.
    writeFileSync(gateFile, "go");
    await waitForInstaller(() =>
      expect(
        logs.find((entry) => entry.event === "local_server.resume_succeeded"),
      ).toMatchObject({
        fields: { background: true },
      }),
    );
    expect(config.get().runtimeEnvironment).toEqual({
      LINGER_LOCALMODELS_BIN: "/tools/localmodels-new",
      CODEX_HOME: "/home/codex",
    });
    expect(runtimeEvents).toHaveBeenCalled();
    expect(showStartFailed).not.toHaveBeenCalled();
    await host.stop("quit");
  });

  it("keeps the ready window intact if background reconciliation fails transiently", async () => {
    const root = tempDirectory();
    const repo = createValidRepo(root);
    const f = setupResumeFixture(
      `
        setTimeout(() => {
          process.stdout.write(JSON.stringify({ code: 1, message: "transient model probe failure" }) + "\\n");
        }, 60);
      `,
      {
        fetch: (async () => new Response("", { status: 200 })) as typeof fetch,
        serverIdentity: async () => ({
          origin: "http://localhost:3000",
          teamhub: "http://127.0.0.1:8080",
          key: new Uint8Array(32),
        }),
        proveServer: async () => {},
        initialConfig: {
          runtimeEnvironment: { LINGER_LOCALMODELS_BIN: "/tools/localmodels" },
        },
      },
    );
    writeFileSync(
      path.join(f.home, "desktop", "local-server.json"),
      JSON.stringify({
        home: f.home,
        repo,
        origin: "http://localhost:3000",
        version: "0.16.20",
      }),
    );

    await f.host.start();
    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    await waitForInstaller(() =>
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.resume_background_failed",
        ),
      ).toBeDefined(),
    );
    expect(f.module.status().phase).toBe("ready");
    expect(f.showStartFailed).not.toHaveBeenCalled();
    await f.host.stop("quit");
  });

  it("aborts in-flight background reconciliation cleanly on stop", async () => {
    const root = tempDirectory();
    const repo = createValidRepo(root);
    const f = setupResumeFixture(`setInterval(() => {}, 1000);`, {
      fetch: (async () => new Response("", { status: 200 })) as typeof fetch,
      serverIdentity: async () => ({
        origin: "http://localhost:3000",
        teamhub: "http://127.0.0.1:8080",
        key: new Uint8Array(32),
      }),
      proveServer: async () => {},
      initialConfig: {
        runtimeEnvironment: { LINGER_LOCALMODELS_BIN: "/tools/localmodels" },
      },
    });
    writeFileSync(
      path.join(f.home, "desktop", "local-server.json"),
      JSON.stringify({
        home: f.home,
        repo,
        origin: "http://localhost:3000",
        version: "0.16.20",
      }),
    );

    await f.host.start();
    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    await f.host.stop("quit");
    expect(
      f.logs.find(
        (entry) => entry.event === "local_server.resume_background_failed",
      ),
    ).toBeUndefined();
  });

  it("falls back to blocking resume when server identity check fails or runtimeEnvironment is empty", async () => {
    const root = tempDirectory();
    const repo = createValidRepo(root);

    // 1. Empty runtimeEnvironment -> blocking resume.
    const emptyEnv = setupResumeFixture(
      `
        setTimeout(() => {
          process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
        }, 40);
      `,
      {
        fetch: (async () => new Response("", { status: 200 })) as typeof fetch,
        serverIdentity: async () => ({
          origin: "http://localhost:3000",
          teamhub: "http://127.0.0.1:8080",
          key: new Uint8Array(32),
        }),
        proveServer: async () => {},
        initialConfig: { runtimeEnvironment: {} },
      },
    );
    writeFileSync(
      path.join(emptyEnv.home, "desktop", "local-server.json"),
      JSON.stringify({
        home: emptyEnv.home,
        repo,
        origin: "http://localhost:3000",
        version: "0.16.20",
      }),
    );
    await emptyEnv.host.start();
    await waitForInstaller(() =>
      expect(emptyEnv.module.status().phase).toBe("ready"),
    );
    expect(
      emptyEnv.logs.find(
        (entry) => entry.event === "local_server.resume_fast_ready",
      ),
    ).toBeUndefined();
    await emptyEnv.host.stop("quit");

    // 2. Identity proof fails -> blocking resume.
    const unverified = setupResumeFixture(
      `
        setTimeout(() => {
          process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
        }, 40);
      `,
      {
        fetch: (async () => new Response("", { status: 200 })) as typeof fetch,
        serverIdentity: async () => ({
          origin: "http://localhost:3000",
          teamhub: "http://127.0.0.1:8080",
          key: new Uint8Array(32),
        }),
        proveServer: async () => {
          throw new LocalServerUnverifiedError("mismatch");
        },
        initialConfig: {
          runtimeEnvironment: { LINGER_LOCALMODELS_BIN: "/tools/localmodels" },
        },
      },
    );
    writeFileSync(
      path.join(unverified.home, "desktop", "local-server.json"),
      JSON.stringify({
        home: unverified.home,
        repo,
        origin: "http://localhost:3000",
        version: "0.16.20",
      }),
    );
    await unverified.host.start();
    await waitForInstaller(() =>
      expect(unverified.module.status().phase).toBe("ready"),
    );
    expect(
      unverified.logs.find(
        (entry) => entry.event === "local_server.resume_fast_ready",
      ),
    ).toBeUndefined();
    await unverified.host.stop("quit");
  });

  it("suppresses fast-ready when update is true or legacy source keys are adopted", async () => {
    // 1. Legacy source .env keys present -> adopts keys and stays on blocking resume.
    const root = tempDirectory();
    const repo = createValidRepo(root);
    const keysFixture = setupResumeFixture(
      `
        setTimeout(() => {
          process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
        }, 40);
      `,
      {
        fetch: (async () => new Response("", { status: 200 })) as typeof fetch,
        serverIdentity: async () => ({
          origin: "http://localhost:3000",
          teamhub: "http://127.0.0.1:8080",
          key: new Uint8Array(32),
        }),
        proveServer: async () => {},
        initialConfig: {
          runtimeEnvironment: { LINGER_LOCALMODELS_BIN: "/tools/localmodels" },
        },
      },
    );
    writeFileSync(
      path.join(keysFixture.home, "desktop", "local-server.json"),
      JSON.stringify({
        home: keysFixture.home,
        repo,
        origin: "http://localhost:3000",
        version: "0.16.20",
      }),
    );
    const legacySourceDir = path.join(
      keysFixture.home,
      "desktop",
      "source",
      "legacy-prev",
    );
    mkdirSync(legacySourceDir, { recursive: true });
    writeFileSync(
      path.join(legacySourceDir, ".env"),
      "COMPOSIO_API_KEY=cmp_adopted_secret\n",
    );
    await keysFixture.host.start();
    await waitForInstaller(() =>
      expect(keysFixture.module.status().phase).toBe("ready"),
    );
    expect(
      keysFixture.logs.find(
        (entry) => entry.event === "local_server.resume_fast_ready",
      ),
    ).toBeUndefined();
    expect(
      keysFixture.logs.find(
        (entry) => entry.event === "local_server.keys_moved",
      ),
    ).toBeDefined();
    await keysFixture.host.stop("quit");

    // 2. Source update pending (`sourceArchive` sha differs from `repo` basename) -> blocking update resume.
    const updateRoot = tempDirectory();
    const updateHome = path.join(updateRoot, "home");
    const updateRepo = createValidRepo(updateRoot);
    const installerDirectory = path.join(updateRoot, "installer");
    mkdirSync(installerDirectory, { recursive: true });
    writeFileSync(
      path.join(installerDirectory, "package.json"),
      '{"type":"commonjs"}',
    );
    writeFileSync(
      path.join(installerDirectory, "installer.js"),
      `process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");`,
    );
    const node = path.join(
      updateHome,
      "desktop",
      "node",
      `v${NODE_RUNTIME_VERSION}`,
    );
    mkdirSync(path.join(node, "bin"), { recursive: true });
    fixtureNode(path.join(node, "bin", "node"));
    mkdirSync(path.join(updateHome, "desktop"), { recursive: true });
    writeFileSync(
      path.join(updateHome, "desktop", "local-server.json"),
      JSON.stringify({
        home: updateHome,
        repo: updateRepo,
        origin: "http://localhost:3000",
        version: "0.16.19",
      }),
    );
    const updateLogs: Array<{ event: string }> = [];
    const showUpdating = vi.fn();
    const updateModule = new LocalServerModule({
      home: updateHome,
      version: "0.16.20",
      installerDirectory,
      platform: "linux",
      arch: "x64",
      pollMs: 10,
      sourceArchive: {
        url: "https://example.invalid/source.tar.gz",
        sha256: "a".repeat(64),
      },
      signIn: async () => {},
      serverIdentity: async () => ({
        origin: "http://localhost:3000",
        teamhub: "http://127.0.0.1:8080",
        key: new Uint8Array(32),
      }),
      proveServer: async () => {},
      fetch: (async () => new Response("", { status: 200 })) as typeof fetch,
    });
    const updateHost = new ModuleHost(
      [
        {
          ...stubModule("WindowManager"),
          setServer: vi.fn(() => true),
          hide: vi.fn(),
          loadServer: vi.fn(),
          showStarting: vi.fn(),
          showUpdating,
          showStartFailed: vi.fn(),
        } as never,
        {
          ...stubModule("Enrollment"),
          unenroll: vi.fn(async () => {}),
        } as never,
        updateModule,
      ],
      {
        config: new ConfigStore(path.join(updateRoot, "config.json"), {
          serverUrl: "http://localhost:3000",
          computerId: "cmp_1",
          runtimeEnvironment: { LINGER_LOCALMODELS_BIN: "/tools/localmodels" },
        }),
        bus: new EventBus(),
        log: {
          info: (event) => updateLogs.push({ event }),
          warn: (event) => updateLogs.push({ event }),
          error: (event) => updateLogs.push({ event }),
        },
      },
    );
    await updateHost.start();
    await waitForInstaller(() => expect(showUpdating).toHaveBeenCalledOnce());
    expect(
      updateLogs.find(
        (entry) => entry.event === "local_server.resume_fast_ready",
      ),
    ).toBeUndefined();
    await updateHost.stop("quit");
  });

  it("does not restart ComputerDaemon on background resume when runtimeEnvironment is unchanged", async () => {
    const root = tempDirectory();
    const repo = createValidRepo(root);
    const unchangedEnv = { LINGER_LOCALMODELS_BIN: "/tools/localmodels" };
    const f = setupResumeFixture(
      `
        setTimeout(() => {
          process.stdout.write(JSON.stringify({
            code: 0,
            details: {
              origin: "http://localhost:3000",
            },
            runtime: {
              environment: ${JSON.stringify(unchangedEnv)},
            },
          }) + "\\n");
        }, 40);
      `,
      {
        fetch: (async () => new Response("", { status: 200 })) as typeof fetch,
        serverIdentity: async () => ({
          origin: "http://localhost:3000",
          teamhub: "http://127.0.0.1:8080",
          key: new Uint8Array(32),
        }),
        proveServer: async () => {},
        initialConfig: { runtimeEnvironment: unchangedEnv },
      },
    );
    writeFileSync(
      path.join(f.home, "desktop", "local-server.json"),
      JSON.stringify({
        home: f.home,
        repo,
        origin: "http://localhost:3000",
        version: "0.16.20",
      }),
    );
    const runtimeEvents = vi.fn();
    f.bus.on("computer.runtime", runtimeEvents);

    await f.host.start();
    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    await waitForInstaller(() =>
      expect(
        f.logs.find((entry) => entry.event === "local_server.resume_succeeded"),
      ).toMatchObject({ fields: { background: true } }),
    );
    expect(runtimeEvents).not.toHaveBeenCalled();
    await f.host.stop("quit");
  });

  it("aborts in-flight background reconciliation on server.changed without applying late runtime updates", async () => {
    const root = tempDirectory();
    const repo = createValidRepo(root);
    const gateFile = path.join(root, "release-server-changed.flag");
    const f = setupResumeFixture(
      `
        const fs = require("node:fs");
        const gate = ${JSON.stringify(gateFile)};
        const timer = setInterval(() => {
          if (!fs.existsSync(gate)) return;
          clearInterval(timer);
          process.stdout.write(JSON.stringify({
            code: 0,
            details: { origin: "http://localhost:3001" },
            runtime: { environment: { LINGER_LOCALMODELS_BIN: "/tools/late" } },
          }) + "\\n");
        }, 20);
      `,
      {
        fetch: (async () => new Response("", { status: 200 })) as typeof fetch,
        serverIdentity: async () => ({
          origin: "http://localhost:3000",
          teamhub: "http://127.0.0.1:8080",
          key: new Uint8Array(32),
        }),
        proveServer: async () => {},
        initialConfig: {
          runtimeEnvironment: { LINGER_LOCALMODELS_BIN: "/tools/initial" },
        },
      },
    );
    writeFileSync(
      path.join(f.home, "desktop", "local-server.json"),
      JSON.stringify({
        home: f.home,
        repo,
        origin: "http://localhost:3000",
        version: "0.16.20",
      }),
    );

    await f.host.start();
    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    // User switches to a remote team server while background reconcile is in flight.
    f.bus.emit("server.changed", "https://team.example.com");
    writeFileSync(gateFile, "go");
    await new Promise((resolve) => setTimeout(resolve, 120));
    expect(f.config.get().runtimeEnvironment).toEqual({
      LINGER_LOCALMODELS_BIN: "/tools/initial",
    });
    expect(
      f.logs.find((entry) => entry.event === "local_server.origin_moved"),
    ).toBeUndefined();
    expect(
      f.logs.find(
        (entry) => entry.event === "local_server.resume_background_failed",
      ),
    ).toBeUndefined();
    await f.host.stop("quit");
  });

  it("aborts in-flight background reconciliation when a new installation begins", async () => {
    const root = tempDirectory();
    const repo = createValidRepo(root);
    const gateFile = path.join(root, "release-install-abort.flag");
    const startedFile = path.join(root, "resume-started.flag");
    const home = path.join(root, "home");
    const installerDirectory = path.join(root, "installer");
    mkdirSync(installerDirectory, { recursive: true });
    writeFileSync(
      path.join(installerDirectory, "package.json"),
      '{"type":"commonjs"}',
    );
    writeFileSync(
      path.join(installerDirectory, "distribution.json"),
      JSON.stringify({
        platform: "linux",
        arch: "x64",
        nativeSources: [{ target: "linux-x64" }],
      }),
    );
    writeFileSync(
      path.join(installerDirectory, "installer.js"),
      `
        const fs = require("node:fs");
        if (!process.argv.includes("--resume")) process.exit(1);
        fs.writeFileSync(${JSON.stringify(startedFile)}, "started");
        const gate = ${JSON.stringify(gateFile)};
        const timer = setInterval(() => {
          if (!fs.existsSync(gate)) return;
          clearInterval(timer);
          process.stdout.write(JSON.stringify({
            code: 0,
            details: { origin: "http://localhost:3001" },
            runtime: { environment: { LINGER_LOCALMODELS_BIN: "/tools/stale" } },
          }) + "\\n");
        }, 20);
      `,
    );
    const node = path.join(home, "desktop", "node", `v${NODE_RUNTIME_VERSION}`);
    mkdirSync(path.join(node, "bin"), { recursive: true });
    fixtureNode(path.join(node, "bin", "node"));
    mkdirSync(path.join(home, "desktop"), { recursive: true });
    writeFileSync(
      path.join(home, "desktop", "local-server.json"),
      JSON.stringify({
        home,
        repo,
        origin: "http://localhost:3000",
        version: "0.16.20",
      }),
    );
    writeAppliedInstance(home);

    const logs: Array<{ event: string }> = [];
    const config = new ConfigStore(path.join(root, "config.json"), {
      serverUrl: "http://localhost:3000",
      computerId: "cmp_1",
      runtimeEnvironment: { LINGER_LOCALMODELS_BIN: "/tools/initial" },
    });
    const module = new LocalServerModule({
      home,
      version: "0.16.20",
      installerDirectory,
      checkout: repo,
      platform: "linux",
      arch: "x64",
      pollMs: 10,
      freeBytes: Number.MAX_SAFE_INTEGER,
      signIn: async () => {},
      serverIdentity: async () => ({
        origin: "http://localhost:3000",
        teamhub: "http://127.0.0.1:8080",
        key: new Uint8Array(32),
      }),
      proveServer: async () => {},
      fetch: (async () => new Response("", { status: 200 })) as typeof fetch,
    });
    const host = new ModuleHost(
      [
        {
          ...stubModule("WindowManager"),
          setServer: vi.fn(() => true),
          hide: vi.fn(),
          loadServer: vi.fn(),
          showStarting: vi.fn(),
          showUpdating: vi.fn(),
          showStartFailed: vi.fn(),
        } as never,
        {
          ...stubModule("Enrollment"),
          unenroll: vi.fn(async () => {}),
        } as never,
        module,
      ],
      {
        config,
        bus: new EventBus(),
        log: {
          info: (event) => logs.push({ event }),
          warn: (event) => logs.push({ event }),
          error: (event) => logs.push({ event }),
        },
      },
    );

    await host.start();
    await waitForInstaller(() => expect(module.status().phase).toBe("ready"));
    await waitForInstaller(() => expect(existsSync(startedFile)).toBe(true));
    expect(module.status().available).toBe(true);
    // Starting an install cancels the in-flight background reconcile immediately.
    await module.begin().catch(() => undefined);
    writeFileSync(gateFile, "go");
    await new Promise((resolve) => setTimeout(resolve, 120));
    expect(config.get().runtimeEnvironment).toEqual({
      LINGER_LOCALMODELS_BIN: "/tools/initial",
    });
    expect(
      logs.find((entry) => entry.event === "local_server.resume_succeeded"),
    ).toBeUndefined();
    expect(
      logs.find(
        (entry) => entry.event === "local_server.resume_background_failed",
      ),
    ).toBeUndefined();
    await host.stop("quit");
  });

  const warmOptions = {
    serverIdentity: async () => ({
      origin: "http://localhost:3000",
      teamhub: "http://127.0.0.1:8080",
      key: new Uint8Array(32),
    }),
    proveServer: async () => {},
    initialConfig: {
      runtimeEnvironment: { LINGER_LOCALMODELS_BIN: "/tools/localmodels" },
    },
  };
  const writeWarmRecord = (home: string, repo: string) =>
    writeFileSync(
      path.join(home, "desktop", "local-server.json"),
      JSON.stringify({
        home,
        repo,
        origin: "http://localhost:3000",
        version: "0.16.20",
      }),
    );

  it("leaves a background reconcile alone while the services it restarts do not answer", async () => {
    const root = tempDirectory();
    const repo = createValidRepo(root);
    const gate = path.join(root, "release-resume.flag");
    const server = { up: true };
    // Each --resume counts itself and waits for the gate before succeeding.
    const f = setupResumeFixture(
      `
        const fs = require("node:fs");
        fs.appendFileSync(require("node:path").join(__dirname, "runs"), "x");
        const timer = setInterval(() => {
          if (!fs.existsSync(${JSON.stringify(gate)})) return;
          clearInterval(timer);
          process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
        }, 10);
      `,
      {
        ...warmOptions,
        fetch: (async () => {
          if (!server.up) throw new Error("offline");
          return new Response("", { status: 200 });
        }) as typeof fetch,
        watchMs: 30,
        unreachableGraceMs: 30,
      },
    );
    writeWarmRecord(f.home, repo);
    const runs = () => {
      try {
        return readFileSync(path.join(f.installerDirectory, "runs"), "utf8")
          .length;
      } catch {
        return 0;
      }
    };

    await f.host.start();
    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    await waitForInstaller(() => expect(runs()).toBe(1));
    server.up = false;
    await new Promise((resolve) => setTimeout(resolve, 400));
    expect(runs()).toBe(1);
    expect(
      f.logs.filter(
        (entry) => entry.event === "local_server.unreachable_resume",
      ),
    ).toEqual([]);

    // Once the reconcile settles, the watch recovers the server again.
    writeFileSync(gate, "");
    await waitForInstaller(() =>
      expect(
        f.logs.find((entry) => entry.event === "local_server.resume_succeeded"),
      ).toMatchObject({ fields: { background: true } }),
    );
    expect(
      f.logs.find(
        (entry) => entry.event === "local_server.resume_background_failed",
      ),
    ).toBeUndefined();
    await waitForInstaller(() => expect(runs()).toBe(2));
    expect(
      f.logs
        .filter((entry) => entry.event === "local_server.unreachable_resume")
        .map((entry) => entry.fields),
    ).toEqual([{ trigger: "watch" }]);
    await f.host.stop("quit");
  });

  it("resumes in the foreground while user.env holds keys the services have not taken", async () => {
    const root = tempDirectory();
    const repo = createValidRepo(root);
    const f = setupResumeFixture(
      `process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");`,
      {
        ...warmOptions,
        fetch: (async () => new Response("", { status: 200 })) as typeof fetch,
        userEnvironmentPending: true,
      },
    );
    writeWarmRecord(f.home, repo);

    await f.host.start();
    await waitForInstaller(() => expect(f.module.status().phase).toBe("ready"));
    expect(
      f.logs.find((entry) => entry.event === "local_server.resume_fast_ready"),
    ).toBeUndefined();
    expect(
      f.logs.find((entry) => entry.event === "local_server.resume_succeeded"),
    ).not.toMatchObject({ fields: { background: true } });
    await f.host.stop("quit");
  });

  it("refuses to call #resume when beforeResume rejects and re-checks beforeResume on retry", async () => {
    let shouldFail = true;
    let beforeResumeCalls = 0;
    const f = setupResumeFixture(
      `
        const fs = require("node:fs");
        fs.appendFileSync(require("node:path").join(__dirname, "resume-ran"), "x");
        process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
      `,
      {
        beforeResume: async () => {
          beforeResumeCalls += 1;
          if (shouldFail) {
            throw new Error("manual recovery required");
          }
        },
      },
    );
    const resumeRuns = () => {
      try {
        return readFileSync(
          path.join(f.installerDirectory, "resume-ran"),
          "utf8",
        ).length;
      } catch {
        return 0;
      }
    };

    await f.host.start();
    try {
      expect(beforeResumeCalls).toBe(1);
      expect(f.module.status()).toMatchObject({
        phase: "failed",
        message: "manual recovery required",
      });
      expect(f.showStartFailed).toHaveBeenCalledWith(
        "manual recovery required",
      );
      await new Promise((resolve) => setTimeout(resolve, 60));
      expect(resumeRuns()).toBe(0);

      // Retry while recovery is still failing keeps #resume blocked.
      f.bus.emit("local-server.retry");
      await waitForInstaller(() => expect(beforeResumeCalls).toBe(2));
      await new Promise((resolve) => setTimeout(resolve, 60));
      expect(resumeRuns()).toBe(0);

      // Once manual recovery succeeds, Retry re-runs beforeResume and resumes normally.
      shouldFail = false;
      f.bus.emit("local-server.retry");
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(beforeResumeCalls).toBe(3);
      expect(resumeRuns()).toBe(1);
    } finally {
      await f.host.stop("quit");
    }
  });

  it("blocks watch/unreachable recovery and shows start-failed when blockForManualRecovery is called live", async () => {
    let beforeResumeCalls = 0;
    let serverHealthy = true;
    const f = setupResumeFixture(
      `
        const fs = require("node:fs");
        fs.appendFileSync(require("node:path").join(__dirname, "live-resume-ran"), "x");
        process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
      `,
      {
        // Keep the probe healthy until manual recovery is triggered so the
        // 25 ms watch loop cannot start a second resume before the live block.
        fetch: (async () => {
          if (!serverHealthy) throw new Error("offline");
          return new Response("", { status: 200 });
        }) as typeof fetch,
        watchMs: 25,
        unreachableGraceMs: 25,
        beforeResume: async () => {
          beforeResumeCalls += 1;
          if (beforeResumeCalls > 1) {
            throw new Error("manual recovery still required");
          }
        },
      },
    );
    const resumeRuns = () => {
      try {
        return readFileSync(
          path.join(f.installerDirectory, "live-resume-ran"),
          "utf8",
        ).length;
      } catch {
        return 0;
      }
    };

    await f.host.start();
    try {
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(resumeRuns()).toBe(1);

      // Simulate a live non-rollbackSafe rollback whose DB restore failed.
      serverHealthy = false;
      f.module.blockForManualRecovery("live manual recovery required");
      expect(f.module.status()).toMatchObject({
        phase: "failed",
        message: "live manual recovery required",
      });
      expect(f.showStartFailed).toHaveBeenCalledWith(
        "live manual recovery required",
      );

      // Watch ticks and unreachable events must NOT auto-resume V1.
      f.bus.emit("local-server.unreachable");
      await new Promise((resolve) => setTimeout(resolve, 120));
      expect(resumeRuns()).toBe(1);

      // Retry must re-run beforeResume() and stay blocked while it rejects.
      f.bus.emit("local-server.retry");
      await waitForInstaller(() => expect(beforeResumeCalls).toBe(2));
      await new Promise((resolve) => setTimeout(resolve, 60));
      expect(resumeRuns()).toBe(1);
    } finally {
      await f.host.stop("quit");
    }
  });

  it("suspendRecovery waits for an in-flight startup resume to finish before yielding", async () => {
    const f = setupResumeFixture(
      `
        const fs = require("node:fs");
        const path = require("node:path");
        fs.writeFileSync(path.join(__dirname, "resume-started"), "1");
        setTimeout(() => {
          fs.writeFileSync(path.join(__dirname, "resume-finished"), "1");
          process.stdout.write(JSON.stringify({ code: 0, details: { origin: "http://localhost:3000" } }) + "\\n");
        }, 180);
      `,
    );
    await f.host.start();
    try {
      await waitForInstaller(() =>
        expect(
          existsSync(path.join(f.installerDirectory, "resume-started")),
        ).toBe(true),
      );
      expect(
        existsSync(path.join(f.installerDirectory, "resume-finished")),
      ).toBe(false);

      const release = await f.module.suspendRecovery("apply:0.2.0");
      try {
        // suspendRecovery must have awaited the in-flight startup resume so
        // installer commands will not race its operation.sqlite lock.
        expect(
          existsSync(path.join(f.installerDirectory, "resume-finished")),
        ).toBe(true);
      } finally {
        release();
      }
    } finally {
      await f.host.stop("quit");
    }
  });
});

function sha256Hex(content: string | Buffer): string {
  return createHash("sha256").update(content).digest("hex");
}

function createSourceArchive(root: string): {
  bytes: Buffer;
  sha256: string;
} {
  const tree = path.join(root, "source-archive-stage", "linger-0.2.2");
  mkdirSync(path.join(tree, "scripts"), { recursive: true });
  writeFileSync(path.join(tree, "scripts", "source-native.mjs"), "");
  writeFileSync(
    path.join(tree, "package.json"),
    JSON.stringify({ name: "linger", version: "0.2.2" }),
  );
  const archivePath = path.join(root, "source.tar.gz");
  execFileSync(tarCommand(), [
    "-czf",
    archivePath,
    "-C",
    path.join(root, "source-archive-stage"),
    "linger-0.2.2",
  ]);
  const bytes = readFileSync(archivePath);
  return { bytes, sha256: sha256Hex(bytes) };
}

function kitRuntimeEnvironment(
  home: string,
  sha256: string,
): {
  LINGER_LOCALMODELS_PYTHON: string;
  LINGER_LOCALMODELS_MODULE_DIR: string;
  LINGER_LOCALMODELS_STATE: string;
  LINGER_LOCALMODELS_BASE_DIR: string;
} {
  const kitDir = path.join(home, "tools", "localmodels", sha256);
  const pythonRel =
    process.platform === "win32"
      ? path.join("python", "python.exe")
      : path.join("python", "bin", "python3.12");
  return {
    LINGER_LOCALMODELS_PYTHON: path.join(kitDir, pythonRel),
    LINGER_LOCALMODELS_MODULE_DIR: path.join(kitDir, "modules"),
    LINGER_LOCALMODELS_STATE: path.join(
      home,
      "runtime",
      "localmodels",
      "state",
    ),
    LINGER_LOCALMODELS_BASE_DIR: path.join(
      home,
      "runtime",
      "localmodels",
      "models",
    ),
  };
}

function writeDistributionTool(
  installerDirectory: string,
  tool: {
    version: string;
    sha256: string;
    url?: string;
    bytes?: number;
    manifestSha256?: string;
  },
): void {
  writeFileSync(
    path.join(installerDirectory, "distribution.json"),
    JSON.stringify({
      platform: process.platform,
      arch: process.arch,
      localmodelsTool: {
        url: tool.url ?? `https://cdn.example/kits/${tool.version}/kit.tgz`,
        sha256: tool.sha256,
        bytes: tool.bytes ?? 1024,
        version: tool.version,
        sourceCommit: "a".repeat(40),
        manifestSha256: tool.manifestSha256 ?? "d".repeat(64),
      },
    }),
  );
}

function writeGlobalRegion(home: string): void {
  mkdirSync(home, { recursive: true });
  writeFileSync(
    path.join(home, "region.json"),
    JSON.stringify({
      schema: 1,
      region: "global",
      resolved_at: new Date().toISOString(),
      method: "probe",
    }),
  );
}

function buildLocalmodelsArchive(
  root: string,
  tag = "kit",
): {
  bytes: Buffer;
  sha256: string;
  manifestSha256: string;
} {
  const pkg = path.join(root, `localmodels-${tag}`, "package");
  mkdirSync(path.join(pkg, "python"), { recursive: true });
  mkdirSync(path.join(pkg, "modules", "localmodels"), { recursive: true });
  const pythonBody = `py-${tag}`;
  const initBody = `kit-${tag}`;
  writeFileSync(path.join(pkg, "python", "python"), pythonBody, {
    mode: 0o755,
  });
  writeFileSync(
    path.join(pkg, "modules", "localmodels", "__init__.py"),
    initBody,
  );
  const manifestBody = JSON.stringify({
    schemaVersion: 1,
    platform: process.platform,
    arch: process.arch,
    sourceCommit: "a".repeat(40),
    python: "python/python",
    moduleDir: "modules",
    assets: {
      "python/python": sha256Hex(pythonBody),
      "modules/localmodels/__init__.py": sha256Hex(initBody),
    },
  });
  writeFileSync(path.join(pkg, "tool.json"), manifestBody);
  const tgz = path.join(root, `localmodels-${tag}.tgz`);
  execFileSync(
    tarCommand(),
    ["-czf", tgz, "-C", path.join(root, `localmodels-${tag}`), "package"],
    { env: { ...process.env, COPYFILE_DISABLE: "1" } },
  );
  const bytes = readFileSync(tgz);
  return {
    bytes,
    sha256: sha256Hex(bytes),
    manifestSha256: sha256Hex(manifestBody),
  };
}

interface SignedActiveKitFixtureOptions {
  keyId: string;
  minLingerVersion: string;
  activeSha?: string;
}

interface SignedActiveKitFixture {
  activeSha: string;
  activeEnv: Record<string, string>;
  toolsRoot: string;
  publicKey: KeyObject;
}

async function writeSignedActiveKitFixture(
  home: string,
  options: SignedActiveKitFixtureOptions,
): Promise<SignedActiveKitFixture> {
  const activeSha = options.activeSha ?? "c".repeat(64);
  const activeCommit = "e".repeat(40);
  const target = currentKitTarget();
  const toolsRoot = path.join(home, "tools", "localmodels");
  const activeKitDir = path.join(toolsRoot, activeSha);
  const pythonRel =
    process.platform === "win32"
      ? "python/python.exe"
      : "python/bin/python3.12";
  const pythonBody = "#!/bin/sh\necho ok\n";
  const initBody = "# localmodels\n";
  mkdirSync(path.dirname(path.join(activeKitDir, ...pythonRel.split("/"))), {
    recursive: true,
  });
  mkdirSync(path.join(activeKitDir, "modules", "localmodels"), {
    recursive: true,
  });
  writeFileSync(path.join(activeKitDir, ...pythonRel.split("/")), pythonBody, {
    mode: 0o700,
  });
  writeFileSync(
    path.join(activeKitDir, "modules", "localmodels", "__init__.py"),
    initBody,
  );
  const toolJsonRaw = JSON.stringify({
    schemaVersion: 1,
    platform: process.platform,
    arch: process.arch,
    sourceCommit: activeCommit,
    python: pythonRel,
    moduleDir: "modules",
    assets: {
      [pythonRel]: sha256Hex(pythonBody),
      "modules/localmodels/__init__.py": sha256Hex(initBody),
    },
  });
  const manifestSha256 = sha256Hex(toolJsonRaw);
  writeFileSync(path.join(activeKitDir, "tool.json"), toolJsonRaw, {
    mode: 0o600,
  });

  const { publicKey, privateKey } = generateKeyPairSync("ed25519");
  const manifestRaw = `${JSON.stringify(
    {
      schema: 2,
      keyId: options.keyId,
      channel: "next",
      sequence: 115,
      publishedAt: "2026-12-06T00:00:00Z",
      version: "0.1.0.dev115",
      npmVersion: "0.1.0-dev.115",
      sourceCommit: activeCommit,
      compatibility: {
        cliContract: "3.1",
        archiveLayout: "npm-package-v1",
        minLingerVersion: options.minLingerVersion,
        maxLingerVersion: null,
        minDaemonVersion: "0.2.0",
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
      rollout: { percent: 100, salt: "0.1.0.dev115" },
      runtimeVersions: {
        claude: "2.1.290",
        codex: "0.170.0",
        pi: "1.3.0",
      },
      runtimeBaselines: {
        claude: "2.1.282",
        codex: "0.166.0",
        pi: "1.2.0",
      },
      kits: {
        [target]: {
          url: `https://downloads.example.com/kits/0.1.0.dev115/${target}.tgz`,
          sha256: activeSha,
          bytes: 102400,
          sourceCommit: activeCommit,
          manifestSha256,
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
  await writeActiveKitRecord(toolsRoot, {
    schema: ACTIVE_KIT_RECORD_SCHEMA,
    manifestRaw,
    signature,
    target,
    kitDir: activeKitDir,
    updatedAt: "2026-12-06T00:00:00Z",
  });

  return {
    activeSha,
    activeEnv: kitRuntimeEnvironment(home, activeSha),
    toolsRoot,
    publicKey,
  };
}

describe("LocalServerModule resume runtime error and localmodels kit refresh", () => {
  it("logs runtimeError on upgrade, marks runtimeRefreshPending, and recovers via bounded background retry", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const archive = createSourceArchive(root);
    const oldSha = "a".repeat(64);
    const newSha = "b".repeat(64);
    const oldEnv = kitRuntimeEnvironment(home, oldSha);
    const newEnv = kitRuntimeEnvironment(home, newSha);
    const gateFile = path.join(root, "allow-retry.flag");
    const counterFile = path.join(root, "runs.txt");

    const f = setupResumeFixture(
      `
        const fs = require("node:fs");
        const args = process.argv.slice(2);
        const repo = args[args.indexOf("--source-repo") + 1];
        const count = fs.existsSync(${JSON.stringify(counterFile)})
          ? Number(fs.readFileSync(${JSON.stringify(counterFile)}, "utf8")) + 1
          : 1;
        fs.writeFileSync(${JSON.stringify(counterFile)}, String(count));
        if (count === 1) {
          process.stdout.write(JSON.stringify({
            code: 0,
            details: { origin: "http://localhost:3000", source: repo },
            runtimeError: "Download failed for https://cdn.example/kit.tgz?token=secret123#frag",
          }) + "\\n");
        } else {
          const timer = setInterval(() => {
            if (!fs.existsSync(${JSON.stringify(gateFile)})) return;
            clearInterval(timer);
            process.stdout.write(JSON.stringify({
              code: 0,
              details: { origin: "http://localhost:3000", source: repo },
              runtime: {
                setupChoice: "local-models",
                environment: ${JSON.stringify(newEnv)},
              },
            }) + "\\n");
          }, 15);
        }
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        sourceArchive: {
          url: "https://cdn.example/linger.tar.gz",
          sha256: archive.sha256,
        },
        fetch: (async (input: string | URL | Request) => {
          const url = String(input instanceof Request ? input.url : input);
          if (url.startsWith("https://cdn.example/"))
            return new Response(new Uint8Array(archive.bytes), { status: 200 });
          return new Response("", { status: 200 });
        }) as typeof fetch,
        initialConfig: { runtimeEnvironment: oldEnv },
        runtimeRefreshRetryDelaysMs: [30, 100],
      },
    );
    const prevRepo = path.join(home, "desktop", "source", "previous");
    mkdirSync(path.join(prevRepo, "scripts"), { recursive: true });
    writeFileSync(path.join(prevRepo, "scripts", "source-native.mjs"), "");
    writeFileSync(
      path.join(home, "desktop", "local-server.json"),
      JSON.stringify({
        home,
        repo: prevRepo,
        origin: "http://localhost:3000",
        version: "0.2.1",
      }),
    );
    writeDistributionTool(f.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: newSha,
    });

    const runtimeEvents = vi.fn();
    f.bus.on("computer.runtime", runtimeEvents);

    await f.host.start();
    try {
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(f.showUpdating).toHaveBeenCalledOnce();
      expect(f.showStartFailed).not.toHaveBeenCalled();

      const runtimeWarn = f.logs.find(
        (entry) => entry.event === "local_server.resume_runtime_failed",
      );
      expect(runtimeWarn).toEqual({
        level: "warn",
        event: "local_server.resume_runtime_failed",
        fields: {
          error: "Download failed for https://cdn.example/kit.tgz",
          expected_kit_sha256: newSha.slice(0, 12),
          expected_kit_version: "0.1.0.dev113",
          expected_kit_origin: "bundled",
          active_kit_sha256: oldSha.slice(0, 12),
          kit_mismatch: true,
        },
      });
      expect(f.config.get().runtimeEnvironment).toEqual(oldEnv);
      expect(runtimeEvents).not.toHaveBeenCalled();

      const movedRepo = path.join(
        home,
        "desktop",
        "source",
        archive.sha256.slice(0, 16),
      );
      expect(
        JSON.parse(
          readFileSync(path.join(home, "desktop", "local-server.json"), "utf8"),
        ),
      ).toEqual({
        home,
        repo: movedRepo,
        origin: "http://localhost:3000",
        version: "0.2.2",
        runtimeRefreshPending: true,
      });

      await waitForInstaller(() =>
        expect(
          f.logs.find(
            (entry) =>
              entry.event === "local_server.runtime_refresh_retry_scheduled",
          ),
        ).toMatchObject({
          fields: { attempt: 1, max_attempts: 2 },
        }),
      );

      // Unblock the bounded retry so the new kit is adopted.
      writeFileSync(gateFile, "go");
      await waitForInstaller(() =>
        expect(f.config.get().runtimeEnvironment).toEqual(newEnv),
      );
      expect(runtimeEvents).toHaveBeenCalledTimes(1);
      await waitForInstaller(() =>
        expect(
          JSON.parse(
            readFileSync(
              path.join(home, "desktop", "local-server.json"),
              "utf8",
            ),
          ),
        ).toEqual({
          home,
          repo: movedRepo,
          origin: "http://localhost:3000",
          version: "0.2.2",
        }),
      );
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.runtime_refresh_recovered",
        ),
      ).toEqual({
        level: "info",
        event: "local_server.runtime_refresh_recovered",
        fields: {
          kit_sha256: newSha.slice(0, 12),
          kit_version: "0.1.0.dev113",
          kit_origin: "bundled",
        },
      });
    } finally {
      await f.host.stop("quit");
    }
  });

  it("exhausts bounded retries cleanly and preserves runtimeRefreshPending for the next launch without blocking fast-ready", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const repo = createValidRepo(root);
    const oldSha = "a".repeat(64);
    const newSha = "b".repeat(64);
    const oldEnv = kitRuntimeEnvironment(home, oldSha);
    const newEnv = kitRuntimeEnvironment(home, newSha);
    const counterFile = path.join(root, "launch1-runs.txt");

    // Launch 1: initial resume + 2 bounded retries all fail runtime lookup.
    const first = setupResumeFixture(
      `
        const fs = require("node:fs");
        const count = fs.existsSync(${JSON.stringify(counterFile)})
          ? Number(fs.readFileSync(${JSON.stringify(counterFile)}, "utf8")) + 1
          : 1;
        fs.writeFileSync(${JSON.stringify(counterFile)}, String(count));
        process.stdout.write(JSON.stringify({
          code: 0,
          details: { origin: "http://localhost:3000" },
          runtimeError: "network unreachable",
        }) + "\\n");
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        initialConfig: { runtimeEnvironment: oldEnv },
        runtimeRefreshRetryDelaysMs: [15, 15],
      },
    );
    writeFileSync(
      path.join(home, "desktop", "local-server.json"),
      JSON.stringify({
        home,
        repo,
        origin: "http://localhost:3000",
        version: "0.2.2",
      }),
    );
    writeDistributionTool(first.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: newSha,
    });

    await first.host.start();
    try {
      await waitForInstaller(() =>
        expect(
          first.logs.find(
            (entry) =>
              entry.event === "local_server.runtime_refresh_retry_exhausted",
          ),
        ).toEqual({
          level: "warn",
          event: "local_server.runtime_refresh_retry_exhausted",
          fields: { attempts: 2 },
        }),
      );
      expect(Number(readFileSync(counterFile, "utf8"))).toBe(3);
      expect(
        JSON.parse(
          readFileSync(path.join(home, "desktop", "local-server.json"), "utf8"),
        ),
      ).toMatchObject({ runtimeRefreshPending: true });
    } finally {
      await first.host.stop("quit");
    }

    // Launch 2: services already answer (warm fast-ready), background reconcile
    // adopts the new kit without blocking startup and clears runtimeRefreshPending.
    const second = setupResumeFixture(
      `
        process.stdout.write(JSON.stringify({
          code: 0,
          details: { origin: "http://localhost:3000" },
          runtime: {
            setupChoice: "local-models",
            environment: ${JSON.stringify(newEnv)},
          },
        }) + "\\n");
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        withRecord: false,
        fetch: (async () => new Response("", { status: 200 })) as typeof fetch,
        serverIdentity: async () => ({
          origin: "http://localhost:3000",
          teamhub: "http://127.0.0.1:8080",
          key: new Uint8Array(32),
        }),
        proveServer: async () => {},
        initialConfig: { runtimeEnvironment: oldEnv },
        runtimeRefreshRetryDelaysMs: [15],
      },
    );
    writeDistributionTool(second.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: newSha,
    });
    const runtimeEvents = vi.fn();
    second.bus.on("computer.runtime", runtimeEvents);

    await second.host.start();
    try {
      await waitForInstaller(() =>
        expect(second.module.status().phase).toBe("ready"),
      );
      expect(second.showStarting).not.toHaveBeenCalled();
      expect(
        second.logs.find(
          (entry) => entry.event === "local_server.resume_fast_ready",
        ),
      ).toMatchObject({
        fields: { runtime_refresh_pending: true },
      });
      await waitForInstaller(() =>
        expect(second.config.get().runtimeEnvironment).toEqual(newEnv),
      );
      expect(runtimeEvents).toHaveBeenCalledTimes(1);
      await waitForInstaller(() =>
        expect(
          JSON.parse(
            readFileSync(
              path.join(home, "desktop", "local-server.json"),
              "utf8",
            ),
          ),
        ).toEqual({
          home,
          repo,
          origin: "http://localhost:3000",
          version: "0.2.2",
        }),
      );
      expect(
        second.logs.find(
          (entry) => entry.event === "local_server.runtime_refresh_recovered",
        ),
      ).toBeDefined();
    } finally {
      await second.host.stop("quit");
    }
  });

  it("detects a stale localmodels kit even when an older installer omits runtime and runtimeError", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const oldSha = "a".repeat(64);
    const newSha = "b".repeat(64);
    const f = setupResumeFixture(
      `
        process.stdout.write(JSON.stringify({
          code: 0,
          details: { origin: "http://localhost:3000" },
        }) + "\\n");
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        initialConfig: {
          runtimeEnvironment: kitRuntimeEnvironment(home, oldSha),
        },
        runtimeRefreshRetryDelaysMs: [],
      },
    );
    writeDistributionTool(f.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: newSha,
    });

    await f.host.start();
    try {
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.resume_runtime_failed",
        ),
      ).toEqual({
        level: "warn",
        event: "local_server.resume_runtime_failed",
        fields: {
          error:
            "Resume omitted runtime environment before adopting the expected localmodels kit.",
          expected_kit_sha256: newSha.slice(0, 12),
          expected_kit_version: "0.1.0.dev113",
          expected_kit_origin: "bundled",
          active_kit_sha256: oldSha.slice(0, 12),
          kit_mismatch: true,
        },
      });
      expect(
        JSON.parse(
          readFileSync(path.join(home, "desktop", "local-server.json"), "utf8"),
        ),
      ).toMatchObject({ runtimeRefreshPending: true });
    } finally {
      await f.host.stop("quit");
    }
  });

  it("respects a newer signed active.json kit and does not warn, retry, or downgrade it", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const bundledSha = "b".repeat(64);
    const keyId = "test-ed25519-key";
    const { activeEnv, toolsRoot, publicKey } =
      await writeSignedActiveKitFixture(home, {
        keyId,
        minLingerVersion: "0.2.0",
      });
    const f = setupResumeFixture(
      `
        process.stdout.write(JSON.stringify({
          code: 0,
          details: { origin: "http://localhost:3000" },
          runtime: {
            setupChoice: "local-models",
            environment: ${JSON.stringify(activeEnv)},
          },
        }) + "\\n");
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        initialConfig: { runtimeEnvironment: activeEnv },
        runtimeRefreshRetryDelaysMs: [20],
        kitPublicKeys: { [keyId]: publicKey },
      },
    );
    writeDistributionTool(f.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: bundledSha,
    });
    const runtimeEvents = vi.fn();
    f.bus.on("computer.runtime", runtimeEvents);

    await f.host.start();
    try {
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.resume_runtime_failed",
        ),
      ).toBeUndefined();
      expect(
        f.logs.find(
          (entry) =>
            entry.event === "local_server.runtime_refresh_retry_scheduled",
        ),
      ).toBeUndefined();
      expect(f.config.get().runtimeEnvironment).toEqual(activeEnv);
      expect(runtimeEvents).not.toHaveBeenCalled();
      expect(existsSync(path.join(toolsRoot, "active.json"))).toBe(true);
      expect(
        JSON.parse(
          readFileSync(path.join(home, "desktop", "local-server.json"), "utf8"),
        ),
      ).not.toHaveProperty("runtimeRefreshPending");
    } finally {
      await f.host.stop("quit");
    }
  });

  it("adopts the bundled localmodels kit cleanly on normal resume without warning or pending flag", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const oldSha = "a".repeat(64);
    const newSha = "b".repeat(64);
    const oldEnv = kitRuntimeEnvironment(home, oldSha);
    const newEnv = kitRuntimeEnvironment(home, newSha);

    const f = setupResumeFixture(
      `
        process.stdout.write(JSON.stringify({
          code: 0,
          details: { origin: "http://localhost:3000" },
          runtime: {
            setupChoice: "local-models",
            environment: ${JSON.stringify(newEnv)},
          },
        }) + "\\n");
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        initialConfig: { runtimeEnvironment: oldEnv },
        runtimeRefreshRetryDelaysMs: [20],
      },
    );
    writeDistributionTool(f.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: newSha,
    });
    const runtimeEvents = vi.fn();
    f.bus.on("computer.runtime", runtimeEvents);

    await f.host.start();
    try {
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      expect(f.config.get().runtimeEnvironment).toEqual(newEnv);
      expect(runtimeEvents).toHaveBeenCalledTimes(1);
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.resume_runtime_failed",
        ),
      ).toBeUndefined();
      expect(
        f.logs.find(
          (entry) =>
            entry.event === "local_server.runtime_refresh_retry_scheduled",
        ),
      ).toBeUndefined();
      expect(
        JSON.parse(
          readFileSync(path.join(home, "desktop", "local-server.json"), "utf8"),
        ),
      ).not.toHaveProperty("runtimeRefreshPending");
    } finally {
      await f.host.stop("quit");
    }
  });

  it("skips localmodels kit mismatch checks when LINGER_LOCALMODELS_DEV_* override is active", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const devPython = path.join(root, "dev-python");
    const devModules = path.join(root, "dev-modules");
    vi.stubEnv("LINGER_LOCALMODELS_DEV_PYTHON", devPython);
    vi.stubEnv("LINGER_LOCALMODELS_DEV_MODULE_DIR", devModules);
    try {
      const devEnv = {
        LINGER_LOCALMODELS_PYTHON: devPython,
        LINGER_LOCALMODELS_MODULE_DIR: devModules,
      };
      const f = setupResumeFixture(
        `
          process.stdout.write(JSON.stringify({
            code: 0,
            details: { origin: "http://localhost:3000" },
            runtime: { environment: ${JSON.stringify(devEnv)} },
          }) + "\\n");
        `,
        {
          home,
          version: "0.2.2",
          platform: process.platform,
          arch: process.arch,
          initialConfig: { runtimeEnvironment: devEnv },
          runtimeRefreshRetryDelaysMs: [20],
        },
      );
      writeDistributionTool(f.installerDirectory, {
        version: "0.1.0.dev113",
        sha256: "b".repeat(64),
      });

      await f.host.start();
      try {
        await waitForInstaller(() =>
          expect(f.module.status().phase).toBe("ready"),
        );
        expect(
          f.logs.find(
            (entry) => entry.event === "local_server.resume_runtime_failed",
          ),
        ).toBeUndefined();
        expect(
          JSON.parse(
            readFileSync(
              path.join(home, "desktop", "local-server.json"),
              "utf8",
            ),
          ),
        ).not.toHaveProperty("runtimeRefreshPending");
      } finally {
        await f.host.stop("quit");
      }
    } finally {
      vi.unstubAllEnvs();
    }
  });

  it("pauses a scheduled runtime refresh retry across suspendRecovery and runs it once resumed", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const oldSha = "a".repeat(64);
    const newSha = "b".repeat(64);
    const oldEnv = kitRuntimeEnvironment(home, oldSha);
    const newEnv = kitRuntimeEnvironment(home, newSha);
    const counterFile = path.join(root, "suspend-runs.txt");
    let resolveScheduled!: () => void;
    const retryScheduled = new Promise<void>((resolve) => {
      resolveScheduled = resolve;
    });

    const f = setupResumeFixture(
      `
        const fs = require("node:fs");
        const count = fs.existsSync(${JSON.stringify(counterFile)})
          ? Number(fs.readFileSync(${JSON.stringify(counterFile)}, "utf8")) + 1
          : 1;
        fs.writeFileSync(${JSON.stringify(counterFile)}, String(count));
        if (count === 1) {
          process.stdout.write(JSON.stringify({
            code: 0,
            details: { origin: "http://localhost:3000" },
            runtimeError: "temporary kit error",
          }) + "\\n");
        } else {
          process.stdout.write(JSON.stringify({
            code: 0,
            details: { origin: "http://localhost:3000" },
            runtime: {
              setupChoice: "local-models",
              environment: ${JSON.stringify(newEnv)},
            },
          }) + "\\n");
        }
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        initialConfig: { runtimeEnvironment: oldEnv },
        runtimeRefreshRetryDelaysMs: [200],
        onLog: (entry) => {
          if (entry.event === "local_server.runtime_refresh_retry_scheduled") {
            resolveScheduled();
          }
        },
      },
    );
    writeDistributionTool(f.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: newSha,
    });

    await f.host.start();
    try {
      await retryScheduled;
      const release = await f.module.suspendRecovery("apply:0.2.3");
      try {
        await new Promise((resolve) => setTimeout(resolve, 260));
        expect(Number(readFileSync(counterFile, "utf8"))).toBe(1);
      } finally {
        release();
      }
      await waitForInstaller(() =>
        expect(f.config.get().runtimeEnvironment).toEqual(newEnv),
      );
      expect(Number(readFileSync(counterFile, "utf8"))).toBe(2);
      await waitForInstaller(() =>
        expect(
          JSON.parse(
            readFileSync(
              path.join(home, "desktop", "local-server.json"),
              "utf8",
            ),
          ),
        ).not.toHaveProperty("runtimeRefreshPending"),
      );
    } finally {
      await f.host.stop("quit");
    }
  });

  it("clears pending reconcile flag when an in-flight runtime-refresh reconcile is cancelled", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const repo = createValidRepo(root);
    const oldSha = "a".repeat(64);
    const oldEnv = kitRuntimeEnvironment(home, oldSha);
    const startedFile = path.join(root, "reconcile-started.flag");
    const gateFile = path.join(root, "reconcile-gate.flag");

    const f = setupResumeFixture(
      `
        const fs = require("node:fs");
        fs.writeFileSync(${JSON.stringify(startedFile)}, "1");
        const timer = setInterval(() => {
          if (!fs.existsSync(${JSON.stringify(gateFile)})) return;
          clearInterval(timer);
          process.stdout.write(JSON.stringify({
            code: 0,
            details: { origin: "http://localhost:3000" },
          }) + "\\n");
        }, 20);
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        fetch: (async () => new Response("", { status: 200 })) as typeof fetch,
        serverIdentity: async () => ({
          origin: "http://localhost:3000",
          teamhub: "http://127.0.0.1:8080",
          key: new Uint8Array(32),
        }),
        proveServer: async () => {},
        initialConfig: { runtimeEnvironment: oldEnv },
        runtimeRefreshRetryDelaysMs: [20],
      },
    );
    writeFileSync(
      path.join(home, "desktop", "local-server.json"),
      JSON.stringify({
        home,
        repo,
        origin: "http://localhost:3000",
        version: "0.2.2",
        runtimeRefreshPending: true,
      }),
    );

    await f.host.start();
    try {
      await waitForInstaller(() => expect(existsSync(startedFile)).toBe(true));
      // Switch to a remote server while the runtime-refresh reconcile is in flight.
      f.bus.emit("server.changed", "https://team.example.com");
      const release = await f.module.suspendRecovery("check");
      release();
      await new Promise((resolve) => setTimeout(resolve, 80));
      expect(
        f.logs.find(
          (entry) =>
            entry.event === "local_server.runtime_refresh_retry_scheduled",
        ),
      ).toBeUndefined();
    } finally {
      await f.host.stop("quit");
    }
  });

  it("honors LINGER_APP_VERSION environment overrides when checking active.json compatibility", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const bundledSha = "b".repeat(64);
    const keyId = "test-ed25519-env-override";
    const { activeEnv, publicKey } = await writeSignedActiveKitFixture(home, {
      keyId,
      minLingerVersion: "0.2.5",
    });

    vi.stubEnv("LINGER_APP_VERSION", "0.2.6");
    try {
      const f = setupResumeFixture(
        `
          process.stdout.write(JSON.stringify({
            code: 0,
            details: { origin: "http://localhost:3000" },
            runtime: {
              setupChoice: "local-models",
              environment: ${JSON.stringify(activeEnv)},
            },
          }) + "\\n");
        `,
        {
          home,
          version: "0.2.0",
          platform: process.platform,
          arch: process.arch,
          initialConfig: { runtimeEnvironment: activeEnv },
          runtimeRefreshRetryDelaysMs: [20],
          kitPublicKeys: { [keyId]: publicKey },
        },
      );
      writeDistributionTool(f.installerDirectory, {
        version: "0.1.0.dev113",
        sha256: bundledSha,
      });

      await f.host.start();
      try {
        await waitForInstaller(() =>
          expect(f.module.status().phase).toBe("ready"),
        );
        expect(
          f.logs.find(
            (entry) => entry.event === "local_server.resume_runtime_failed",
          ),
        ).toBeUndefined();
        expect(
          JSON.parse(
            readFileSync(
              path.join(home, "desktop", "local-server.json"),
              "utf8",
            ),
          ),
        ).not.toHaveProperty("runtimeRefreshPending");
      } finally {
        await f.host.stop("quit");
      }
    } finally {
      vi.unstubAllEnvs();
    }
  });

  it("does not warn or retry --resume on intentional BYOK deferral and stages the kit in the background", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const tool = buildLocalmodelsArchive(root, "byok-fresh");
    const toolUrl = "https://cdn.example/kits/0.1.0.dev113/byok-fresh.tgz";
    const counterFile = path.join(root, "byok-runs.txt");
    let downloadStartedResolve!: () => void;
    const downloadStarted = new Promise<void>((resolve) => {
      downloadStartedResolve = resolve;
    });
    let downloadGateResolve!: () => void;
    const downloadGate = new Promise<void>((resolve) => {
      downloadGateResolve = resolve;
    });
    let fetchCalls = 0;

    const piEnv = {
      LINGER_PI_PATH: "/home/runtime/bundled-pi/bin/pi",
      LINGER_LOCALMODELS_STATE: path.join(
        home,
        "runtime",
        "localmodels",
        "state",
      ),
    };
    const f = setupResumeFixture(
      `
        const fs = require("node:fs");
        const count = fs.existsSync(${JSON.stringify(counterFile)})
          ? Number(fs.readFileSync(${JSON.stringify(counterFile)}, "utf8")) + 1
          : 1;
        fs.writeFileSync(${JSON.stringify(counterFile)}, String(count));
        process.stdout.write(JSON.stringify({
          code: 0,
          details: { origin: "http://localhost:3000" },
          runtime: {
            setupChoice: "pi",
            environment: ${JSON.stringify(piEnv)},
          },
          localmodelsToolDeferred: true,
        }) + "\\n");
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        initialConfig: { runtimeEnvironment: piEnv },
        runtimeRefreshRetryDelaysMs: [15, 15],
        fetch: (async (input: string | URL | Request) => {
          const url = String(input instanceof Request ? input.url : input);
          if (url === toolUrl) {
            fetchCalls += 1;
            downloadStartedResolve();
            await downloadGate;
            return new Response(new Uint8Array(tool.bytes), {
              status: 200,
              headers: { "content-length": String(tool.bytes.length) },
            });
          }
          return new Response(null, { status: 404 });
        }) as typeof fetch,
      },
    );
    writeGlobalRegion(home);
    writeDistributionTool(f.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: tool.sha256,
      url: toolUrl,
      bytes: tool.bytes.length,
      manifestSha256: tool.manifestSha256,
    });

    const runtimeEvents = vi.fn();
    f.bus.on("computer.runtime", runtimeEvents);

    await f.host.start();
    try {
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      await downloadStarted;
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.resume_runtime_failed",
        ),
      ).toBeUndefined();
      expect(
        f.logs.find(
          (entry) =>
            entry.event === "local_server.runtime_refresh_retry_scheduled",
        ),
      ).toBeUndefined();
      expect(
        JSON.parse(
          readFileSync(path.join(home, "desktop", "local-server.json"), "utf8"),
        ),
      ).not.toHaveProperty("runtimeRefreshPending");

      downloadGateResolve();
      await waitForInstaller(() =>
        expect(
          f.config.get().runtimeEnvironment?.LINGER_LOCALMODELS_MODULE_DIR,
        ).toBe(path.join(home, "tools", "localmodels", tool.sha256, "modules")),
      );
      expect(f.config.get().runtimeEnvironment?.LINGER_PI_PATH).toBe(
        piEnv.LINGER_PI_PATH,
      );
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.background_tool_ready",
        ),
      ).toMatchObject({
        fields: {
          sha256: tool.sha256.slice(0, 12),
          version: "0.1.0.dev113",
          origin: "bundled",
        },
      });
      expect(runtimeEvents).toHaveBeenCalledTimes(1);
      await new Promise((resolve) => setTimeout(resolve, 60));
      expect(Number(readFileSync(counterFile, "utf8"))).toBe(1);
      expect(fetchCalls).toBe(1);
    } finally {
      downloadGateResolve();
      await f.host.stop("quit");
    }
  });

  it("stages the environment-pinned localmodels kit instead of a mismatched bundled archive", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const distributionTool = buildLocalmodelsArchive(root, "distribution-kit");
    const pinnedTool = buildLocalmodelsArchive(root, "env-override-kit");
    const pinnedUrl =
      "https://cdn.example/kits/0.1.0.dev116/env-override-kit.tgz";
    const counterFile = path.join(root, "env-override-runs.txt");
    let fetchCalls = 0;
    const piEnv = {
      LINGER_PI_PATH: "/home/runtime/bundled-pi/bin/pi",
      LINGER_LOCALMODELS_STATE: path.join(
        home,
        "runtime",
        "localmodels",
        "state",
      ),
    };
    const f = setupResumeFixture(
      `
        const fs = require("node:fs");
        const count = fs.existsSync(${JSON.stringify(counterFile)})
          ? Number(fs.readFileSync(${JSON.stringify(counterFile)}, "utf8")) + 1
          : 1;
        fs.writeFileSync(${JSON.stringify(counterFile)}, String(count));
        process.stdout.write(JSON.stringify({
          code: 0,
          details: { origin: "http://localhost:3000" },
          runtime: {
            setupChoice: "pi",
            environment: ${JSON.stringify(piEnv)},
          },
          localmodelsToolDeferred: true,
        }) + "\\n");
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        initialConfig: { runtimeEnvironment: piEnv },
        runtimeRefreshRetryDelaysMs: [15, 15],
        fetch: (async (input: string | URL | Request) => {
          const url = String(input instanceof Request ? input.url : input);
          if (url === pinnedUrl) {
            fetchCalls += 1;
            return new Response(new Uint8Array(pinnedTool.bytes), {
              status: 200,
              headers: { "content-length": String(pinnedTool.bytes.length) },
            });
          }
          return new Response(null, { status: 404 });
        }) as typeof fetch,
      },
    );
    writeGlobalRegion(home);
    writeDistributionTool(f.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: distributionTool.sha256,
      url: "https://cdn.example/kits/0.1.0.dev113/kit.tgz",
      bytes: distributionTool.bytes.length,
      manifestSha256: distributionTool.manifestSha256,
    });
    // Packaged Windows and Linux builds ship this archive beside
    // distribution.json; it only matches the distribution-pinned tool.
    writeFileSync(
      path.join(f.installerDirectory, BUNDLED_LOCALMODELS_KIT_FILENAME),
      distributionTool.bytes,
    );
    vi.stubEnv("LINGER_LOCALMODELS_DEV_PYTHON", undefined);
    vi.stubEnv("LINGER_LOCALMODELS_DEV_MODULE_DIR", undefined);
    vi.stubEnv("LINGER_LOCALMODELS_TOOL_ARCHIVE", undefined);
    vi.stubEnv(
      "LINGER_LOCALMODELS_TOOL_JSON",
      JSON.stringify({
        url: pinnedUrl,
        sha256: pinnedTool.sha256,
        bytes: pinnedTool.bytes.length,
        version: "0.1.0.dev116",
        sourceCommit: "a".repeat(40),
        manifestSha256: pinnedTool.manifestSha256,
      }),
    );

    try {
      await f.host.start();
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      await waitForInstaller(() =>
        expect(
          f.config.get().runtimeEnvironment?.LINGER_LOCALMODELS_MODULE_DIR,
        ).toBe(
          path.join(home, "tools", "localmodels", pinnedTool.sha256, "modules"),
        ),
      );
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.background_tool_failed",
        ),
      ).toBeUndefined();
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.background_tool_ready",
        ),
      ).toMatchObject({
        fields: {
          sha256: pinnedTool.sha256.slice(0, 12),
          version: "0.1.0.dev116",
          origin: "bundled",
        },
      });
      expect(fetchCalls).toBe(1);
    } finally {
      vi.unstubAllEnvs();
      await f.host.stop("quit");
    }
  });

  it("detects BYOK deferral from model-source.json for older installers that omit localmodelsToolDeferred", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const tool = buildLocalmodelsArchive(root, "byok-legacy-installer");
    const toolUrl = "https://cdn.example/kits/0.1.0.dev113/legacy-byok.tgz";
    const counterFile = path.join(root, "legacy-byok-runs.txt");
    const piEnv = {
      LINGER_PI_PATH: "/home/runtime/bundled-pi/bin/pi",
      LINGER_LOCALMODELS_STATE: path.join(
        home,
        "runtime",
        "localmodels",
        "state",
      ),
    };
    const f = setupResumeFixture(
      `
        const fs = require("node:fs");
        const count = fs.existsSync(${JSON.stringify(counterFile)})
          ? Number(fs.readFileSync(${JSON.stringify(counterFile)}, "utf8")) + 1
          : 1;
        fs.writeFileSync(${JSON.stringify(counterFile)}, String(count));
        process.stdout.write(JSON.stringify({
          code: 0,
          details: { origin: "http://localhost:3000" },
          runtime: {
            setupChoice: "local-models",
            environment: ${JSON.stringify(piEnv)},
          },
        }) + "\\n");
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        initialConfig: { runtimeEnvironment: piEnv },
        runtimeRefreshRetryDelaysMs: [15],
        fetch: (async (input: string | URL | Request) => {
          const url = String(input instanceof Request ? input.url : input);
          if (url === toolUrl) {
            return new Response(new Uint8Array(tool.bytes), {
              status: 200,
              headers: { "content-length": String(tool.bytes.length) },
            });
          }
          return new Response(null, { status: 404 });
        }) as typeof fetch,
      },
    );
    writeGlobalRegion(home);
    mkdirSync(path.join(home, "runtime", "localmodels", "state"), {
      recursive: true,
    });
    writeFileSync(
      path.join(home, "runtime", "localmodels", "state", "model-source.json"),
      JSON.stringify({
        schema: "localmodels.model-source/v1",
        mode: "byok",
        runtime: "pi",
        runtime_model: "openai/gpt-5",
      }),
      { mode: 0o600 },
    );
    writeDistributionTool(f.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: tool.sha256,
      url: toolUrl,
      bytes: tool.bytes.length,
      manifestSha256: tool.manifestSha256,
    });

    await f.host.start();
    try {
      await waitForInstaller(() =>
        expect(
          f.config.get().runtimeEnvironment?.LINGER_LOCALMODELS_MODULE_DIR,
        ).toBe(path.join(home, "tools", "localmodels", tool.sha256, "modules")),
      );
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.resume_runtime_failed",
        ),
      ).toBeUndefined();
      expect(
        f.logs.find(
          (entry) =>
            entry.event === "local_server.runtime_refresh_retry_scheduled",
        ),
      ).toBeUndefined();
      expect(
        JSON.parse(
          readFileSync(path.join(home, "desktop", "local-server.json"), "utf8"),
        ),
      ).not.toHaveProperty("runtimeRefreshPending");
      await new Promise((resolve) => setTimeout(resolve, 60));
      expect(Number(readFileSync(counterFile, "utf8"))).toBe(1);
    } finally {
      await f.host.stop("quit");
    }
  });

  it("preserves an older kit across a deferred BYOK upgrade, stays clean offline, and upgrades in the background once online", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const repo = createValidRepo(root);
    const oldSha = "a".repeat(64);
    const tool = buildLocalmodelsArchive(root, "byok-upgrade");
    const toolUrl = "https://cdn.example/kits/0.1.0.dev113/byok-upgrade.tgz";
    const signedRedirectUrl =
      "https://cdn.example/signed/byok-upgrade.tgz?token=secret123";
    const oldEnv = {
      LINGER_PI_PATH: "/home/runtime/bundled-pi/bin/pi",
      ...kitRuntimeEnvironment(home, oldSha),
    };
    const deferredResumeEnv = {
      LINGER_PI_PATH: "/home/runtime/bundled-pi/bin/pi",
      LINGER_LOCALMODELS_STATE: oldEnv.LINGER_LOCALMODELS_STATE,
    };
    const launch1Counter = path.join(root, "byok-upgrade-l1.txt");
    let launch1FetchCalls = 0;

    // Launch 1 (offline): BYOK upgrade preserves the working older kit, logs
    // a redacted background_tool_failed warning, and does not loop or set
    // runtimeRefreshPending.
    const first = setupResumeFixture(
      `
        const fs = require("node:fs");
        const count = fs.existsSync(${JSON.stringify(launch1Counter)})
          ? Number(fs.readFileSync(${JSON.stringify(launch1Counter)}, "utf8")) + 1
          : 1;
        fs.writeFileSync(${JSON.stringify(launch1Counter)}, String(count));
        process.stdout.write(JSON.stringify({
          code: 0,
          details: { origin: "http://localhost:3000" },
          runtime: {
            setupChoice: "pi",
            environment: ${JSON.stringify(deferredResumeEnv)},
          },
          localmodelsToolDeferred: true,
        }) + "\\n");
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        initialConfig: { runtimeEnvironment: oldEnv },
        runtimeRefreshRetryDelaysMs: [15, 15],
        fetch: (async (input: string | URL | Request) => {
          const url = String(input instanceof Request ? input.url : input);
          if (url === toolUrl) {
            launch1FetchCalls += 1;
            return new Response(null, {
              status: 302,
              headers: { location: signedRedirectUrl },
            });
          }
          if (url === signedRedirectUrl) {
            return new Response("not found", { status: 404 });
          }
          return new Response(null, { status: 404 });
        }) as typeof fetch,
      },
    );
    writeGlobalRegion(home);
    writeFileSync(
      path.join(home, "desktop", "local-server.json"),
      JSON.stringify({
        home,
        repo,
        origin: "http://localhost:3000",
        version: "0.2.2",
      }),
    );
    writeDistributionTool(first.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: tool.sha256,
      url: toolUrl,
      bytes: tool.bytes.length,
      manifestSha256: tool.manifestSha256,
    });
    const firstRuntimeEvents = vi.fn();
    first.bus.on("computer.runtime", firstRuntimeEvents);

    await first.host.start();
    try {
      await waitForInstaller(() =>
        expect(first.module.status().phase).toBe("ready"),
      );
      await waitForInstaller(() =>
        expect(
          first.logs.find(
            (entry) => entry.event === "local_server.background_tool_failed",
          ),
        ).toBeDefined(),
      );
      const bgFailed = first.logs.find(
        (entry) => entry.event === "local_server.background_tool_failed",
      );
      expect(String(bgFailed?.fields?.error ?? "")).not.toContain("secret123");
      expect(String(bgFailed?.fields?.error ?? "")).not.toContain("#frag");
      expect(first.config.get().runtimeEnvironment).toEqual(oldEnv);
      expect(firstRuntimeEvents).not.toHaveBeenCalled();
      expect(
        first.logs.find(
          (entry) => entry.event === "local_server.resume_runtime_failed",
        ),
      ).toBeUndefined();
      expect(
        first.logs.find(
          (entry) =>
            entry.event === "local_server.runtime_refresh_retry_scheduled",
        ),
      ).toBeUndefined();
      expect(
        JSON.parse(
          readFileSync(path.join(home, "desktop", "local-server.json"), "utf8"),
        ),
      ).not.toHaveProperty("runtimeRefreshPending");
      await new Promise((resolve) => setTimeout(resolve, 60));
      expect(Number(readFileSync(launch1Counter, "utf8"))).toBe(1);
      expect(launch1FetchCalls).toBe(1);
    } finally {
      await first.host.stop("quit");
    }

    // Launch 2 (online): fast-ready returns immediately while background
    // reconcile triggers background staging, which upgrades oldSha to tool.sha256
    // and emits computer.runtime once.
    const second = setupResumeFixture(
      `
        process.stdout.write(JSON.stringify({
          code: 0,
          details: { origin: "http://localhost:3000" },
          runtime: {
            setupChoice: "pi",
            environment: ${JSON.stringify(deferredResumeEnv)},
          },
          localmodelsToolDeferred: true,
        }) + "\\n");
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        withRecord: false,
        initialConfig: { runtimeEnvironment: oldEnv },
        runtimeRefreshRetryDelaysMs: [15],
        fetch: (async (input: string | URL | Request) => {
          const url = String(input instanceof Request ? input.url : input);
          if (url === toolUrl) {
            return new Response(new Uint8Array(tool.bytes), {
              status: 200,
              headers: { "content-length": String(tool.bytes.length) },
            });
          }
          return new Response("", { status: 200 });
        }) as typeof fetch,
        serverIdentity: async () => ({
          origin: "http://localhost:3000",
          teamhub: "http://127.0.0.1:8080",
          key: new Uint8Array(32),
        }),
        proveServer: async () => {},
      },
    );
    writeDistributionTool(second.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: tool.sha256,
      url: toolUrl,
      bytes: tool.bytes.length,
      manifestSha256: tool.manifestSha256,
    });
    const secondRuntimeEvents = vi.fn();
    second.bus.on("computer.runtime", secondRuntimeEvents);

    await second.host.start();
    try {
      await waitForInstaller(() =>
        expect(second.module.status().phase).toBe("ready"),
      );
      expect(second.showStarting).not.toHaveBeenCalled();
      await waitForInstaller(() =>
        expect(
          second.config.get().runtimeEnvironment?.LINGER_LOCALMODELS_MODULE_DIR,
        ).toBe(path.join(home, "tools", "localmodels", tool.sha256, "modules")),
      );
      expect(second.config.get().runtimeEnvironment?.LINGER_PI_PATH).toBe(
        oldEnv.LINGER_PI_PATH,
      );
      expect(secondRuntimeEvents).toHaveBeenCalledTimes(1);
      expect(
        second.logs.find(
          (entry) => entry.event === "local_server.background_tool_ready",
        ),
      ).toMatchObject({
        fields: {
          sha256: tool.sha256.slice(0, 12),
          version: "0.1.0.dev113",
          origin: "bundled",
        },
      });
      expect(
        second.logs.find(
          (entry) => entry.event === "local_server.resume_runtime_failed",
        ),
      ).toBeUndefined();
    } finally {
      await second.host.stop("quit");
    }
  });

  it("repairs a missing expected kit on BYOK deferral instead of preserving broken expected-kit paths", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const tool = buildLocalmodelsArchive(root, "byok-repair");
    const toolUrl = "https://cdn.example/kits/0.1.0.dev113/byok-repair.tgz";
    // Config still points to tool.sha256, but the kit is missing on disk so
    // instanceRuntime deferred it.
    const staleMatchingEnv = {
      LINGER_PI_PATH: "/home/runtime/bundled-pi/bin/pi",
      ...kitRuntimeEnvironment(home, tool.sha256),
    };
    const deferredEnv = {
      LINGER_PI_PATH: "/home/runtime/bundled-pi/bin/pi",
      LINGER_LOCALMODELS_STATE: staleMatchingEnv.LINGER_LOCALMODELS_STATE,
    };
    let fetchCalls = 0;

    const f = setupResumeFixture(
      `
        process.stdout.write(JSON.stringify({
          code: 0,
          details: { origin: "http://localhost:3000" },
          runtime: {
            setupChoice: "pi",
            environment: ${JSON.stringify(deferredEnv)},
          },
          localmodelsToolDeferred: true,
        }) + "\\n");
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        initialConfig: { runtimeEnvironment: staleMatchingEnv },
        fetch: (async (input: string | URL | Request) => {
          const url = String(input instanceof Request ? input.url : input);
          if (url === toolUrl) {
            fetchCalls += 1;
            return new Response(new Uint8Array(tool.bytes), {
              status: 200,
              headers: { "content-length": String(tool.bytes.length) },
            });
          }
          return new Response(null, { status: 404 });
        }) as typeof fetch,
      },
    );
    writeGlobalRegion(home);
    writeDistributionTool(f.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: tool.sha256,
      url: toolUrl,
      bytes: tool.bytes.length,
      manifestSha256: tool.manifestSha256,
    });

    await f.host.start();
    try {
      await waitForInstaller(() =>
        expect(
          f.logs.find(
            (entry) => entry.event === "local_server.background_tool_ready",
          ),
        ).toBeDefined(),
      );
      expect(fetchCalls).toBe(1);
      expect(
        f.config.get().runtimeEnvironment?.LINGER_LOCALMODELS_MODULE_DIR,
      ).toBe(path.join(home, "tools", "localmodels", tool.sha256, "modules"));
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.resume_runtime_failed",
        ),
      ).toBeUndefined();
    } finally {
      await f.host.stop("quit");
    }
  });

  it("clears stale runtimeRefreshPending without logging recovery when a local-models install switches to BYOK", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const repo = createValidRepo(root);
    const oldSha = "a".repeat(64);
    const tool = buildLocalmodelsArchive(root, "switch-to-byok");
    const toolUrl = "https://cdn.example/kits/0.1.0.dev113/switch-byok.tgz";
    const oldEnv = {
      LINGER_PI_PATH: "/home/runtime/bundled-pi/bin/pi",
      ...kitRuntimeEnvironment(home, oldSha),
    };
    const deferredEnv = {
      LINGER_PI_PATH: "/home/runtime/bundled-pi/bin/pi",
      LINGER_LOCALMODELS_STATE: oldEnv.LINGER_LOCALMODELS_STATE,
    };

    const f = setupResumeFixture(
      `
        process.stdout.write(JSON.stringify({
          code: 0,
          details: { origin: "http://localhost:3000" },
          runtime: {
            setupChoice: "pi",
            environment: ${JSON.stringify(deferredEnv)},
          },
          localmodelsToolDeferred: true,
        }) + "\\n");
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        initialConfig: { runtimeEnvironment: oldEnv },
        runtimeRefreshRetryDelaysMs: [15],
        fetch: (async (input: string | URL | Request) => {
          const url = String(input instanceof Request ? input.url : input);
          if (url === toolUrl) {
            return new Response(new Uint8Array(tool.bytes), {
              status: 200,
              headers: { "content-length": String(tool.bytes.length) },
            });
          }
          return new Response(null, { status: 404 });
        }) as typeof fetch,
      },
    );
    writeGlobalRegion(home);
    writeFileSync(
      path.join(home, "desktop", "local-server.json"),
      JSON.stringify({
        home,
        repo,
        origin: "http://localhost:3000",
        version: "0.2.2",
        runtimeRefreshPending: true,
      }),
    );
    writeDistributionTool(f.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: tool.sha256,
      url: toolUrl,
      bytes: tool.bytes.length,
      manifestSha256: tool.manifestSha256,
    });

    await f.host.start();
    try {
      await waitForInstaller(() =>
        expect(
          f.config.get().runtimeEnvironment?.LINGER_LOCALMODELS_MODULE_DIR,
        ).toBe(path.join(home, "tools", "localmodels", tool.sha256, "modules")),
      );
      expect(
        JSON.parse(
          readFileSync(path.join(home, "desktop", "local-server.json"), "utf8"),
        ),
      ).not.toHaveProperty("runtimeRefreshPending");
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.runtime_refresh_recovered",
        ),
      ).toBeUndefined();
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.resume_runtime_failed",
        ),
      ).toBeUndefined();
      expect(
        f.logs.find(
          (entry) =>
            entry.event === "local_server.runtime_refresh_retry_scheduled",
        ),
      ).toBeUndefined();
    } finally {
      await f.host.stop("quit");
    }
  });

  it("pauses in-flight background localmodelsTool staging across suspendRecovery and resumes it once released", async () => {
    const root = tempDirectory();
    const home = path.join(root, "home");
    const tool = buildLocalmodelsArchive(root, "suspend-bg");
    const toolUrl = "https://cdn.example/kits/0.1.0.dev113/suspend-bg.tgz";
    const piEnv = {
      LINGER_PI_PATH: "/home/runtime/bundled-pi/bin/pi",
      LINGER_LOCALMODELS_STATE: path.join(
        home,
        "runtime",
        "localmodels",
        "state",
      ),
    };
    let firstDownloadStartedResolve!: () => void;
    const firstDownloadStarted = new Promise<void>((resolve) => {
      firstDownloadStartedResolve = resolve;
    });
    const observedSignals: AbortSignal[] = [];
    let fetchCalls = 0;

    const f = setupResumeFixture(
      `
        process.stdout.write(JSON.stringify({
          code: 0,
          details: { origin: "http://localhost:3000" },
          runtime: {
            setupChoice: "pi",
            environment: ${JSON.stringify(piEnv)},
          },
          localmodelsToolDeferred: true,
        }) + "\\n");
      `,
      {
        home,
        version: "0.2.2",
        platform: process.platform,
        arch: process.arch,
        initialConfig: { runtimeEnvironment: piEnv },
        fetch: (async (input: string | URL | Request, init?: RequestInit) => {
          const url = String(input instanceof Request ? input.url : input);
          if (url === toolUrl) {
            fetchCalls += 1;
            const signal = init?.signal;
            if (signal) observedSignals.push(signal);
            if (fetchCalls === 1) {
              firstDownloadStartedResolve();
              await new Promise<never>((_resolve, reject) => {
                if (signal?.aborted) {
                  reject(signal.reason ?? new Error("aborted"));
                  return;
                }
                signal?.addEventListener(
                  "abort",
                  () => reject(signal.reason ?? new Error("aborted")),
                  { once: true },
                );
              });
            }
            return new Response(new Uint8Array(tool.bytes), {
              status: 200,
              headers: { "content-length": String(tool.bytes.length) },
            });
          }
          return new Response(null, { status: 404 });
        }) as typeof fetch,
      },
    );
    writeGlobalRegion(home);
    writeDistributionTool(f.installerDirectory, {
      version: "0.1.0.dev113",
      sha256: tool.sha256,
      url: toolUrl,
      bytes: tool.bytes.length,
      manifestSha256: tool.manifestSha256,
    });

    await f.host.start();
    try {
      await waitForInstaller(() =>
        expect(f.module.status().phase).toBe("ready"),
      );
      await firstDownloadStarted;
      expect(observedSignals[0]?.aborted).toBe(false);

      const release = await f.module.suspendRecovery("apply:0.2.3");
      try {
        expect(observedSignals[0]?.aborted).toBe(true);
        await new Promise((resolve) => setTimeout(resolve, 60));
        expect(fetchCalls).toBe(1);
      } finally {
        release();
      }

      await waitForInstaller(() =>
        expect(
          f.config.get().runtimeEnvironment?.LINGER_LOCALMODELS_MODULE_DIR,
        ).toBe(path.join(home, "tools", "localmodels", tool.sha256, "modules")),
      );
      expect(fetchCalls).toBe(2);
      expect(
        f.logs.find(
          (entry) => entry.event === "local_server.background_tool_ready",
        ),
      ).toBeDefined();
    } finally {
      await f.host.stop("quit");
    }
  });
});
