import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { createServer } from "node:net";
import os from "node:os";
import path from "node:path";
import { pathToFileURL } from "node:url";

import { afterEach, describe, expect, it, vi } from "vitest";

vi.mock("electron", () => ({
  globalShortcut: {
    register: () => true,
    unregister: () => {},
  },
  shell: {
    openExternal: async () => {},
  },
}));

import { excludedFromDiagnostics } from "./diagnostics.js";
import { EventBus, type ModuleContext } from "./modules.js";
import { normalizeLoopbackV1Url } from "./skydive/fs-helpers.js";
import { spawnSkydiveChild } from "./skydive/child-process.js";
import { SkydiveHostIpcClient } from "./skydive/ipc-client.js";
import {
  discoverLocalModelsInventory,
  resolveSkydiveProvision,
} from "./skydive-model-provisioner.js";
import { resolveSkydiveBundlePaths } from "./skydive/bundle-paths.js";
import { SkydiveHostSupervisorModule } from "./skydive-host-supervisor.js";

const tempDirs: string[] = [];

function makeTempDir(prefix: string): string {
  const dir = mkdtempSync(path.join(os.tmpdir(), prefix));
  tempDirs.push(dir);
  return dir;
}

function makeEnabledUserData(prefix: string): string {
  const dir = makeTempDir(prefix);
  writeFileSync(
    path.join(dir, "skydive-host-prefs.json"),
    JSON.stringify({ enabled: true }),
    "utf8",
  );
  return dir;
}

function makeConfiguredHomeDir(prefix: string): string {
  const home = makeTempDir(prefix);
  const stateDir = path.join(home, "runtime", "localmodels", "state");
  mkdirSync(stateDir, { recursive: true });
  writeFileSync(
    path.join(stateDir, "byok.json"),
    JSON.stringify({
      protocol: "openai-chat",
      base_url: "http://127.0.0.1:11435",
      path: "/v1",
      api_key: "test-byok-key",
      model_id: "vision-test-model",
    }),
    "utf8",
  );
  return home;
}

afterEach(() => {
  while (tempDirs.length > 0) {
    rmSync(tempDirs.pop()!, { recursive: true, force: true });
  }
});

describe("skydive thin-host model provisioner", () => {
  it("prefers BYOK over local downloaded vision model in auto mode and sets idleCaptureHibernateMs to 15000", () => {
    const home = makeTempDir("linger-skydive-prov-");
    const stateDir = path.join(home, "runtime", "localmodels", "state");
    mkdirSync(path.join(stateDir, "speech"), { recursive: true });

    writeFileSync(
      path.join(stateDir, "byok.json"),
      JSON.stringify({
        protocol: "openai-chat",
        base_url: "http://192.168.10.118:3425",
        path: "/v1",
        api_key: "byok-secret",
        model_id: "gpu3-qwen4/qwen4-35b-a3b-ud-q4_k_xl",
      }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "runtime-index.json"),
      JSON.stringify({
        models: [
          {
            id: "qwen4-local",
            base_url: "http://127.0.0.1:11435",
            supports_vision: true,
            state: "loaded",
          },
        ],
        sidecars: {
          speech: {
            base_url: "http://127.0.0.1:18101",
            model_id: "sensevoice-small",
            state: "running",
          },
        },
      }),
      "utf8",
    );

    const autoRes = resolveSkydiveProvision({
      lingerHomeDir: home,
      storageDir: path.join(home, "skydive"),
      modelSourcePreference: "auto",
      speechEnabled: true,
      mode: "drive",
      launcherShortcut: "CommandOrControl+Shift+Space",
    });

    expect(autoRes.modelStatus).toBe("ready");
    expect(autoRes.payload.visionModel?.source).toBe("byok");
    expect(autoRes.payload.visionModel?.baseUrl).toBe(
      "http://192.168.10.118:3425/v1",
    );
    expect(autoRes.payload.visionModel?.apiKey).toBe("byok-secret");
    expect(autoRes.payload.speech.stt?.baseUrl).toBe(
      "http://127.0.0.1:18101/v1",
    );
    expect(autoRes.payload.speech.stt?.model).toBe("sensevoice-small");
    expect(autoRes.payload.preferences.idleCaptureHibernateMs).toBe(15_000);

    const localRes = resolveSkydiveProvision({
      lingerHomeDir: home,
      storageDir: path.join(home, "skydive"),
      modelSourcePreference: "local-downloaded",
      speechEnabled: false,
      mode: "guide",
      launcherShortcut: "Alt+Shift+Space",
    });

    expect(localRes.modelStatus).toBe("ready");
    expect(localRes.payload.visionModel?.source).toBe("local-downloaded");
    expect(localRes.payload.visionModel?.model).toBe("qwen4-local");
    expect(localRes.payload.speech.enabled).toBe(false);
    expect(localRes.payload.speech.stt).toBeUndefined();
  });

  it("reports MODEL_NOT_CONFIGURED when neither BYOK nor local vision model exists", () => {
    const home = makeTempDir("linger-skydive-empty-");
    const res = resolveSkydiveProvision({
      lingerHomeDir: home,
      storageDir: path.join(home, "skydive"),
      modelSourcePreference: "auto",
      speechEnabled: true,
      mode: "drive",
      launcherShortcut: "CommandOrControl+Shift+Space",
    });

    expect(res.modelStatus).toBe("MODEL_NOT_CONFIGURED");
    expect(res.payload.visionModel).toBeUndefined();
    expect(res.inventory.speechInstalled).toBe(false);
  });

  it("resolves cross-platform bundle paths for packaged macOS and Windows builds", () => {
    const mac = resolveSkydiveBundlePaths({
      isPackaged: true,
      resourcesPath: "/Applications/Linger.app/Contents/Resources",
      mainDir: "/unused",
      platform: "darwin",
      arch: "arm64",
    });
    expect(mac.runtimeEntry).toBe(
      "/Applications/Linger.app/Contents/Resources/skydive/runtime/linger-skydive.mjs",
    );
    expect(mac.macAppPath).toBe(
      "/Applications/Linger.app/Contents/Resources/skydive/native/LingerSkydive.app",
    );

    const win = resolveSkydiveBundlePaths({
      isPackaged: true,
      resourcesPath: "C:\\Linger\\resources",
      mainDir: "/unused",
      platform: "win32",
      arch: "x64",
    });
    expect(win.winHelperPath).toContain("skydive-helper.exe");

    // Empty home inventory sanity check
    const inv = discoverLocalModelsInventory({
      lingerHomeDir: makeTempDir("linger-skydive-inv-"),
    });
    expect(inv.byok).toBeUndefined();
    expect(inv.localVision).toBeUndefined();
  });

  it("spawns standalone linger-skydive.mjs with --provision-stdin --host-ipc and hot-updates preferences", async () => {
    const stagedBundle = path.resolve(
      import.meta.dirname,
      "../../dist/skydive/darwin-arm64",
    );
    if (!existsSync(path.join(stagedBundle, "runtime", "linger-skydive.mjs"))) {
      return;
    }

    const userData = makeEnabledUserData("linger-skydive-userdata-");
    const home = makeTempDir("linger-skydive-home-");
    const stateDir = path.join(home, "runtime", "localmodels", "state");
    mkdirSync(stateDir, { recursive: true });
    writeFileSync(
      path.join(stateDir, "byok.json"),
      JSON.stringify({
        protocol: "openai-chat",
        base_url: "http://127.0.0.1:11435",
        path: "/v1",
        api_key: "test-key",
        model_id: "qwen4-test",
      }),
      "utf8",
    );

    const bus = new EventBus();
    const log = {
      info: vi.fn(),
      warn: vi.fn(),
      error: vi.fn(),
    };
    const ctx = {
      bus,
      log,
      config: {} as ModuleContext["config"],
      get: (() => {
        throw new Error("unused");
      }) as ModuleContext["get"],
    };

    const supervisor = new SkydiveHostSupervisorModule({
      userData,
      lingerHomeDir: home,
      isPackaged: false,
      mainDir: import.meta.dirname,
      bundleDirOverride: stagedBundle,
      electronExecPath: process.execPath,
      // Use linux platform so the test exercises the real linger-skydive.mjs child
      // without launching the macOS overlay GUI app inside vitest.
      platform: "linux",
      registerShortcut: () => true,
      unregisterShortcut: () => {},
    });

    await supervisor.start(ctx);
    try {
      // Wait for async child startup & host-ipc connection.
      const deadline = Date.now() + 8_000;
      while (!supervisor.getStatus().running && Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 50));
      }
      const initial = supervisor.getStatus();
      expect(initial.available).toBe(true);
      expect(initial.running).toBe(true);
      expect(initial.mode).toBe("drive");
      expect(initial.activeModel?.model).toBe("qwen4-test");

      const updated = await supervisor.updatePreferences({
        mode: "guide",
        speechEnabled: false,
      });
      expect(updated.mode).toBe("guide");
      expect(updated.speechEnabled).toBe(false);
    } finally {
      await supervisor.stop("quit");
    }
    expect(supervisor.getStatus().running).toBe(false);
  });

  it("defaults to enabled=false on fresh userData without spawning child or registering shortcuts until openTrigger()", async () => {
    const bundleDir = makeTempDir("linger-skydive-default-off-");
    mkdirSync(path.join(bundleDir, "runtime"), { recursive: true });
    const sockPath = path.join(
      os.tmpdir(),
      `sk-defoff-${process.pid}-${Math.random().toString(36).slice(2, 8)}.sock`,
    );
    const tracePath = path.join(bundleDir, "trace.json");
    tempDirs.push(sockPath);

    writeFileSync(
      path.join(bundleDir, "runtime", "linger-skydive.mjs"),
      `import fs from "node:fs";
import net from "node:net";
const sockPath = ${JSON.stringify(sockPath)};
const tracePath = ${JSON.stringify(tracePath)};
const token = "defoff-token";
const rpcs = [];
const save = () => fs.writeFileSync(tracePath, JSON.stringify({ spawned: true, rpcs }));
save();
process.stdin.resume();
process.stdin.on("end", () => {
  try { fs.unlinkSync(sockPath); } catch {}
  const server = net.createServer((conn) => {
    conn.setEncoding("utf8");
    let authed = false;
    let buf = "";
    conn.on("data", (chunk) => {
      buf += chunk;
      while (true) {
        const nl = buf.indexOf("\\n");
        if (nl < 0) break;
        const line = buf.slice(0, nl).trim();
        buf = buf.slice(nl + 1);
        if (!line) continue;
        if (!authed) { authed = line === token; continue; }
        const msg = JSON.parse(line);
        rpcs.push(msg.method);
        save();
        if (msg.method === "host.shutdown") {
          conn.end(JSON.stringify({ id: msg.id, ok: true, result: {} }) + "\\n", () => {
            server.close(() => process.exit(0));
          });
        } else {
          conn.write(JSON.stringify({ id: msg.id, ok: true, result: { hostIpcProtocolVersion: 2, state: "idle", companionConnected: true } }) + "\\n");
        }
      }
    });
  });
  server.listen(sockPath, () => {
    process.stdout.write(JSON.stringify({ event: "ready", host_ipc_socket: sockPath, host_ipc_token: token }) + "\\n");
  });
});
`,
      "utf8",
    );

    const registerShortcut = vi.fn(() => true);
    const supervisor = new SkydiveHostSupervisorModule({
      userData: makeTempDir("linger-skydive-defoff-ud-"),
      lingerHomeDir: makeConfiguredHomeDir("linger-skydive-defoff-home-"),
      isPackaged: false,
      mainDir: import.meta.dirname,
      bundleDirOverride: bundleDir,
      electronExecPath: process.execPath,
      // Use linux platform so GlobalShortcutBridge exercises Electron globalShortcut registration
      // (macOS/Windows delegate hotkeys to the native companion).
      platform: "linux",
      skipCompanionLaunch: true,
      registerShortcut,
      unregisterShortcut: () => {},
    });

    const daemon = { running: () => 0 };
    await supervisor.start({
      bus: new EventBus(),
      log: { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
      config: {} as ModuleContext["config"],
      get: (() => daemon) as ModuleContext["get"],
    });
    try {
      await new Promise((r) => setTimeout(r, 60));
      expect(supervisor.getStatus()).toMatchObject({
        available: true,
        enabled: false,
        running: false,
        bundleSource: "shell",
      });
      expect(registerShortcut).not.toHaveBeenCalled();
      expect(existsSync(tracePath)).toBe(false);

      // Calling openTrigger() enables Skydive, starts the child, and sends session.open_launcher.
      const triggered = await supervisor.openTrigger();
      expect(triggered.enabled).toBe(true);
      expect(triggered.running).toBe(true);
      expect(registerShortcut).toHaveBeenCalledTimes(1);
      const trace = JSON.parse(readFileSync(tracePath, "utf8")) as {
        spawned: boolean;
        rpcs: string[];
      };
      expect(trace.spawned).toBe(true);
      expect(trace.rpcs).toContain("session.open_launcher");
      expect(trace.rpcs.indexOf("host.client_hello")).toBeGreaterThan(0);
      expect(trace.rpcs.indexOf("host.client_hello")).toBeLessThan(
        trace.rpcs.indexOf("session.open_launcher"),
      );
      expect(trace.rpcs).not.toContain("host.update_background_state");
    } finally {
      await supervisor.stop("quit");
    }
  });

  it("confines local-vision and voice sidecar api_key_file and deploy_dir reads to canonical allowed roots", () => {
    const home = makeTempDir("linger-skydive-confinement-home-");
    const stateDir = path.join(home, "runtime", "localmodels", "state");
    const customBaseDir = makeTempDir("linger-skydive-confinement-base-");
    const outsideDir = makeTempDir("linger-skydive-confinement-outside-");
    mkdirSync(path.join(stateDir, "speech"), { recursive: true });
    mkdirSync(path.join(stateDir, "tts"), { recursive: true });
    mkdirSync(path.join(stateDir, "library", "models"), { recursive: true });

    const outsideSecretPath = path.join(outsideDir, "protected-secret.txt");
    writeFileSync(outsideSecretPath, "OUTSIDE-TCC-SECRET\n", "utf8");

    // Ancestor directory symlink inside stateDir pointing to outsideDir
    const escapedSubdir = path.join(stateDir, "escaped-dir");
    symlinkSync(outsideDir, escapedSubdir, "dir");
    // Leaf symlink inside stateDir/speech pointing to outsideSecretPath
    const leafSymlink = path.join(stateDir, "speech", "symlink-key");
    symlinkSync(outsideSecretPath, leafSymlink);

    // Valid custom baseDir deployment api-key
    const validDeployDir = path.join(customBaseDir, "deployments", "qwen-vl");
    mkdirSync(validDeployDir, { recursive: true });
    writeFileSync(
      path.join(validDeployDir, "api-key"),
      "valid-base-dir-key\n",
      "utf8",
    );

    // 1. Escape attempts via runtime-index, library deploy_dir, and speech/tts sidecar keys all fail closed.
    writeFileSync(
      path.join(stateDir, "runtime-index.json"),
      JSON.stringify({
        models: [
          {
            id: "escaped-runtime-model",
            state: "loaded",
            supports_vision: true,
            base_url: "http://127.0.0.1:18110",
            api_key_file: path.relative(
              stateDir,
              path.join(escapedSubdir, "protected-secret.txt"),
            ),
          },
        ],
        sidecars: {
          speech: {
            running: true,
            base_url: "http://127.0.0.1:18111",
            active_model: "sensevoice-small",
            api_key_file: "speech/symlink-key",
          },
          tts: {
            running: true,
            base_url: "http://127.0.0.1:18112",
            active_model: "kokoro",
            api_key_file: outsideSecretPath,
          },
        },
      }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "library", "models", "escaped-lib.json"),
      JSON.stringify({
        id: "escaped-lib-model",
        state: "loaded",
        supports_vision: true,
        last_deploy_dir: outsideDir,
        plan: {
          endpoint: {
            base_url: "http://127.0.0.1:18113",
            model: "escaped-lib-model",
          },
        },
      }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "library", "models", "valid-base.json"),
      JSON.stringify({
        id: "valid-base-model",
        state: "loaded",
        supports_vision: true,
        last_deploy_dir: validDeployDir,
        plan: {
          endpoint: {
            base_url: "http://127.0.0.1:18114",
            model: "valid-base-model",
          },
        },
      }),
      "utf8",
    );

    const inv = discoverLocalModelsInventory({
      lingerHomeDir: home,
      localmodelsStateDir: stateDir,
      localmodelsBaseDir: customBaseDir,
    });
    const byId = new Map(inv.localVisionModels.map((m) => [m.model, m]));
    expect(byId.get("escaped-runtime-model")?.apiKey).toBeUndefined();
    expect(byId.get("escaped-lib-model")?.apiKey).toBeUndefined();
    expect(byId.get("valid-base-model")?.apiKey).toBe("valid-base-dir-key");
    expect(inv.stt?.apiKey).toBeUndefined();
    expect(inv.tts?.apiKey).toBeUndefined();

    // Without customBaseDir passed, even validDeployDir (outside home & stateDir) is rejected.
    const invWithoutBase = discoverLocalModelsInventory({
      lingerHomeDir: home,
      localmodelsStateDir: stateDir,
    });
    const byIdWithoutBase = new Map(
      invWithoutBase.localVisionModels.map((m) => [m.model, m]),
    );
    expect(byIdWithoutBase.get("valid-base-model")?.apiKey).toBeUndefined();
  });

  it("supports anthropic (empty path) and openai-responses BYOK protocols and respects model-source.json priority in auto mode", () => {
    const home = makeTempDir("linger-skydive-byok-proto-");
    const stateDir = path.join(home, "runtime", "localmodels", "state");
    mkdirSync(stateDir, { recursive: true });

    // 1. Anthropic with custom base_url and explicit empty path: "" (must NOT force /v1)
    writeFileSync(
      path.join(stateDir, "byok.json"),
      JSON.stringify({
        protocol: "anthropic",
        base_url: "https://anthropic-gateway.example.com/api/anthropic",
        path: "",
        api_key: "anth-secret",
        model_id: "claude-sonnet-4-6",
      }),
      "utf8",
    );
    const anthRes = resolveSkydiveProvision({
      lingerHomeDir: home,
      storageDir: path.join(home, "skydive"),
      modelSourcePreference: "auto",
      speechEnabled: false,
      mode: "drive",
      launcherShortcut: "Command+Shift+Space",
    });
    expect(anthRes.payload.visionModel).toEqual({
      source: "byok",
      provider: "anthropic",
      protocol: "anthropic",
      baseUrl: "https://anthropic-gateway.example.com/api/anthropic",
      endpoint: "/messages",
      model: "claude-sonnet-4-6",
      apiKey: "anth-secret",
      supportsVision: true,
    });

    // 2. OpenAI Responses protocol (+ strips pasted /responses suffix from base_url)
    writeFileSync(
      path.join(stateDir, "byok.json"),
      JSON.stringify({
        protocol: "openai-responses",
        base_url: "https://api.openai.com/v1/responses",
        api_key: "oai-secret",
        model_id: "gpt-5.4-mini",
      }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "runtime-index.json"),
      JSON.stringify({
        models: [
          {
            id: "qwen4-vl-other",
            base_url: "http://127.0.0.1:11435",
            supports_vision: true,
            state: "loaded",
          },
          {
            id: "qwen4-vl-selected",
            base_url: "http://127.0.0.1:11436",
            supports_vision: true,
            state: "loaded",
          },
        ],
      }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "model-source.json"),
      JSON.stringify({
        schema: "localmodels.model-source/v1",
        mode: "local",
        runtime_model: "local/qwen4-vl-selected",
      }),
      "utf8",
    );

    // When model-source.json mode === "local", Auto prefers localVision matching runtime_model!
    const localPriorityRes = resolveSkydiveProvision({
      lingerHomeDir: home,
      storageDir: path.join(home, "skydive"),
      modelSourcePreference: "auto",
      speechEnabled: false,
      mode: "guide",
      launcherShortcut: "Ctrl+Shift+Space",
    });
    expect(localPriorityRes.inventory.activeSourceMode).toBe("local");
    expect(localPriorityRes.payload.visionModel?.source).toBe(
      "local-downloaded",
    );
    expect(localPriorityRes.payload.visionModel?.model).toBe(
      "qwen4-vl-selected",
    );
    expect(localPriorityRes.payload.visionModel?.baseUrl).toBe(
      "http://127.0.0.1:11436/v1",
    );

    // When model-source.json mode === "byok", Auto prefers BYOK (openai-responses)!
    writeFileSync(
      path.join(stateDir, "model-source.json"),
      JSON.stringify({
        schema: "localmodels.model-source/v1",
        mode: "byok",
      }),
      "utf8",
    );
    const byokPriorityRes = resolveSkydiveProvision({
      lingerHomeDir: home,
      storageDir: path.join(home, "skydive"),
      modelSourcePreference: "auto",
      speechEnabled: false,
      mode: "drive",
      launcherShortcut: "Ctrl+Shift+Space",
    });
    expect(byokPriorityRes.inventory.activeSourceMode).toBe("byok");
    expect(byokPriorityRes.payload.visionModel).toEqual({
      source: "byok",
      provider: "openai-compatible",
      protocol: "openai-responses",
      baseUrl: "https://api.openai.com/v1",
      endpoint: "/responses",
      model: "gpt-5.4-mini",
      apiKey: "oai-secret",
      supportsVision: true,
    });
  });

  it("hides Linux without bundleDirOverride, migrates legacy dry-run to guide, skips win32 globalShortcut, and opens allowlisted ms-settings URIs", async () => {
    const log = { info: vi.fn(), warn: vi.fn(), error: vi.fn() };
    const makeCtx = (): ModuleContext => ({
      bus: new EventBus(),
      log,
      config: {} as ModuleContext["config"],
      get: (() => {
        throw new Error("unused");
      }) as ModuleContext["get"],
    });

    // 1. Linux without bundleDirOverride returns available: false even when runtime file exists
    const linuxResources = makeTempDir("linger-skydive-linux-res-");
    mkdirSync(path.join(linuxResources, "skydive", "runtime"), {
      recursive: true,
    });
    writeFileSync(
      path.join(linuxResources, "skydive", "runtime", "linger-skydive.mjs"),
      "export {};\n",
      "utf8",
    );
    const linuxSupervisor = new SkydiveHostSupervisorModule({
      userData: makeTempDir("linger-skydive-linux-ud-"),
      lingerHomeDir: makeTempDir("linger-skydive-linux-home-"),
      isPackaged: true,
      resourcesPath: linuxResources,
      mainDir: import.meta.dirname,
      platform: "linux",
      arch: "x64",
    });
    await linuxSupervisor.start(makeCtx());
    expect(linuxSupervisor.getStatus().available).toBe(false);
    expect(linuxSupervisor.getStatus().platform).toBe("linux");
    await linuxSupervisor.stop("quit");

    // 2. Windows: migrates persisted "dry-run" -> "guide", skips registerShortcut, and opens ms-settings URIs
    const winResources = makeTempDir("linger-skydive-win-res-");
    mkdirSync(path.join(winResources, "skydive", "runtime"), {
      recursive: true,
    });
    mkdirSync(path.join(winResources, "skydive", "native"), {
      recursive: true,
    });
    // Minimal exit-resistant mock script not needed when enabled: false initially
    writeFileSync(
      path.join(winResources, "skydive", "runtime", "linger-skydive.mjs"),
      "export {};\n",
      "utf8",
    );
    writeFileSync(
      path.join(winResources, "skydive", "native", "skydive-helper.exe"),
      "MZ",
      "utf8",
    );

    const winUserData = makeTempDir("linger-skydive-win-ud-");
    const prefsFile = path.join(winUserData, "skydive-host-prefs.json");
    writeFileSync(
      prefsFile,
      JSON.stringify({
        enabled: false,
        mode: "dry-run",
        modelSource: "auto",
        speechEnabled: true,
      }),
      "utf8",
    );

    const registerShortcut = vi.fn(() => true);
    const openedUrls: string[] = [];
    const winSupervisor = new SkydiveHostSupervisorModule({
      userData: winUserData,
      lingerHomeDir: makeTempDir("linger-skydive-win-home-"),
      isPackaged: true,
      resourcesPath: winResources,
      mainDir: import.meta.dirname,
      platform: "win32",
      arch: "x64",
      registerShortcut,
      openExternal: async (url) => {
        openedUrls.push(url);
      },
    });
    await winSupervisor.start(makeCtx());
    const winStatus = winSupervisor.getStatus();
    expect(winStatus.available).toBe(true);
    expect(winStatus.platform).toBe("win32");
    expect(winStatus.defaultLauncherShortcut).toBe("Ctrl+Shift+Space");
    expect(winStatus.mode).toBe("guide");
    expect(JSON.parse(readFileSync(prefsFile, "utf8")).mode).toBe("guide");
    expect(winStatus.permissions).toEqual({
      screen_recording: "granted",
      accessibility: "granted",
      microphone: "not_determined",
      relaunch_required: false,
    });

    await winSupervisor.requestPermission("microphone", "open_settings");
    await winSupervisor.requestPermission("microphone", "open_sound_settings");
    expect(openedUrls).toEqual([
      "ms-settings:privacy-microphone",
      "ms-settings:sound",
    ]);

    // Even when enabled on win32, Electron registerShortcut must NOT be called
    const winShortcutSupervisor = new SkydiveHostSupervisorModule({
      userData: makeEnabledUserData("linger-skydive-win-ud2-"),
      lingerHomeDir: makeTempDir("linger-skydive-win-home2-"),
      isPackaged: false,
      mainDir: import.meta.dirname,
      bundleDirOverride: path.join(winResources, "skydive"),
      platform: "win32",
      arch: "x64",
      skipCompanionLaunch: true,
      registerShortcut,
    });
    // Start will fail child ready (stub script exits immediately), but #registerGlobalShortcut runs synchronously before child start
    await winShortcutSupervisor.start(makeCtx());
    expect(registerShortcut).not.toHaveBeenCalled();
    await winShortcutSupervisor.stop("quit");
    await winSupervisor.stop("quit");
  });

  it("auto-syncs provision changes on refreshStatus() and gracefully stops child via host.shutdown RPC", async () => {
    const bundleDir = makeTempDir("linger-skydive-mock-bundle-");
    mkdirSync(path.join(bundleDir, "runtime"), { recursive: true });
    const socketPath = path.join(
      os.tmpdir(),
      `skydive-test-${process.pid}-${Date.now()}.sock`,
    );
    const tracePath = path.join(bundleDir, "rpc-trace.json");
    tempDirs.push(socketPath);

    writeFileSync(
      path.join(bundleDir, "runtime", "linger-skydive.mjs"),
      `import fs from "node:fs";
import net from "node:net";

const socketPath = ${JSON.stringify(socketPath)};
const tracePath = ${JSON.stringify(tracePath)};
const token = "test-ipc-token";
const rpcs = [];
let lastProvision = null;

function saveTrace(extra = {}) {
  fs.writeFileSync(tracePath, JSON.stringify({ rpcs, lastProvision, ...extra }));
}

let stdinBuf = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk) => { stdinBuf += chunk; });
process.stdin.on("end", () => {
  lastProvision = JSON.parse(stdinBuf.trim());
  saveTrace();
  try { fs.unlinkSync(socketPath); } catch {}
  const server = net.createServer((conn) => {
    conn.setEncoding("utf8");
    let authed = false;
    let buf = "";
    conn.on("data", (chunk) => {
      buf += chunk;
      while (true) {
        const nl = buf.indexOf("\\n");
        if (nl < 0) break;
        const line = buf.slice(0, nl).trim();
        buf = buf.slice(nl + 1);
        if (!line) continue;
        if (!authed) {
          if (line !== token) { conn.destroy(); return; }
          authed = true;
          continue;
        }
        const msg = JSON.parse(line);
        rpcs.push(msg.method);
        if (msg.method === "host.update_provision") {
          lastProvision = msg.params.provision;
          saveTrace();
          conn.write(JSON.stringify({ id: msg.id, ok: true, result: { state: "idle", companionConnected: true, capabilities: ["capture", "input", "audio", "audio.aec3_verified_v1"] } }) + "\\n");
        } else if (msg.method === "host.get_status") {
          conn.write(JSON.stringify({ id: msg.id, ok: true, result: { state: "idle", companionConnected: true, capabilities: ["capture", "input", "audio", "audio.aec3_verified_v1"] } }) + "\\n");
        } else if (msg.method === "permissions.query") {
          conn.write(JSON.stringify({ id: msg.id, ok: true, result: { screen_recording: "granted", accessibility: "granted", microphone: "granted", relaunch_required: false } }) + "\\n");
        } else if (msg.method === "host.shutdown") {
          saveTrace({ gracefulShutdown: true });
          conn.end(JSON.stringify({ id: msg.id, ok: true, result: {} }) + "\\n", () => {
            server.close(() => process.exit(0));
          });
        } else {
          conn.write(JSON.stringify({ id: msg.id, ok: true, result: {} }) + "\\n");
        }
      }
    });
  });
  server.listen(socketPath, () => {
    process.stdout.write(JSON.stringify({ event: "ready", host_ipc_socket: socketPath, host_ipc_token: token }) + "\\n");
  });
});
`,
      "utf8",
    );

    const home = makeTempDir("linger-skydive-graceful-home-");
    const stateDir = path.join(home, "runtime", "localmodels", "state");
    mkdirSync(stateDir, { recursive: true });
    writeFileSync(
      path.join(stateDir, "byok.json"),
      JSON.stringify({
        protocol: "openai-chat",
        base_url: "http://127.0.0.1:11435",
        api_key: "k1",
        model_id: "model-v1",
      }),
      "utf8",
    );

    const supervisor = new SkydiveHostSupervisorModule({
      userData: makeEnabledUserData("linger-skydive-graceful-ud-"),
      lingerHomeDir: home,
      isPackaged: false,
      mainDir: import.meta.dirname,
      bundleDirOverride: bundleDir,
      electronExecPath: process.execPath,
      platform: "win32",
      skipCompanionLaunch: true,
    });
    const ctx: ModuleContext = {
      bus: new EventBus(),
      log: { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
      config: {} as ModuleContext["config"],
      get: (() => {
        throw new Error("unused");
      }) as ModuleContext["get"],
    };

    await supervisor.start(ctx);
    const deadline = Date.now() + 5_000;
    while (!supervisor.getStatus().running && Date.now() < deadline) {
      await new Promise((r) => setTimeout(r, 25));
    }
    expect(supervisor.getStatus().running).toBe(true);
    expect(supervisor.getStatus().capabilities).toContain(
      "audio.aec3_verified_v1",
    );
    expect(supervisor.getStatus().activeModel?.model).toBe("model-v1");

    // Mutate byok.json on disk and call refreshStatus() -> must auto-push host.update_provision!
    writeFileSync(
      path.join(stateDir, "byok.json"),
      JSON.stringify({
        protocol: "anthropic",
        base_url: "https://claude-proxy.example.com",
        path: "",
        api_key: "k2",
        model_id: "claude-sonnet-4-6",
      }),
      "utf8",
    );
    const refreshed = await supervisor.refreshStatus();
    expect(refreshed.activeModel).toEqual({
      source: "byok",
      provider: "anthropic",
      protocol: "anthropic",
      baseUrl: "https://claude-proxy.example.com",
      model: "claude-sonnet-4-6",
    });

    await supervisor.clearMemory();
    await supervisor.stop("quit");
    const trace = JSON.parse(readFileSync(tracePath, "utf8")) as {
      rpcs: string[];
      gracefulShutdown?: boolean;
      lastProvision?: { visionModel?: { model?: string; protocol?: string } };
    };
    expect(trace.rpcs).toContain("host.update_provision");
    expect(trace.rpcs).toContain("session.clear_memory");
    expect(trace.rpcs).toContain("host.shutdown");
    expect(trace.gracefulShutdown).toBe(true);
    expect(trace.lastProvision?.visionModel?.model).toBe("claude-sonnet-4-6");
    expect(trace.lastProvision?.visionModel?.protocol).toBe("anthropic");
  });

  it("defaults modelSource to byok, exposes configured Models settings BYOK & local vision models, and lets users select among them", async () => {
    const home = makeTempDir("linger-skydive-models-home-");
    const stateDir = path.join(home, "runtime", "localmodels", "state");
    mkdirSync(stateDir, { recursive: true });
    writeFileSync(
      path.join(stateDir, "byok.json"),
      JSON.stringify({
        protocol: "anthropic",
        base_url: "https://claude-gateway.example.com/api/anthropic",
        path: "",
        api_key: "sk-ant-secret",
        model_id: "claude-sonnet-4-6",
      }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "runtime-index.json"),
      JSON.stringify({
        models: [
          {
            id: "qwen4-vl-35b",
            base_url: "http://127.0.0.1:11435",
            supports_vision: true,
            state: "loaded",
          },
          {
            id: "qwen4-vl-8b",
            base_url: "http://127.0.0.1:11436",
            supports_vision: true,
            state: "loaded",
          },
        ],
      }),
      "utf8",
    );

    const userData = makeTempDir("linger-skydive-models-ud-");
    const winResources = makeTempDir("linger-skydive-models-res-");
    mkdirSync(path.join(winResources, "skydive", "runtime"), {
      recursive: true,
    });
    mkdirSync(path.join(winResources, "skydive", "native"), {
      recursive: true,
    });
    writeFileSync(
      path.join(winResources, "skydive", "runtime", "linger-skydive.mjs"),
      "export {};\n",
      "utf8",
    );
    writeFileSync(
      path.join(winResources, "skydive", "native", "skydive-helper.exe"),
      "MZ",
      "utf8",
    );
    writeFileSync(
      path.join(userData, "skydive-host-prefs.json"),
      JSON.stringify({ enabled: false }),
      "utf8",
    );

    const supervisor = new SkydiveHostSupervisorModule({
      userData,
      lingerHomeDir: home,
      isPackaged: true,
      resourcesPath: winResources,
      mainDir: import.meta.dirname,
      platform: "win32",
      arch: "x64",
    });
    await supervisor.start({
      bus: new EventBus(),
      log: { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
      config: {} as ModuleContext["config"],
      get: (() => {
        throw new Error("unused");
      }) as ModuleContext["get"],
    });

    const initial = supervisor.getStatus();
    expect(initial.modelSource).toBe("byok");
    expect(initial.configuredByok).toEqual({
      source: "byok",
      provider: "anthropic",
      protocol: "anthropic",
      baseUrl: "https://claude-gateway.example.com/api/anthropic",
      endpoint: "/messages",
      model: "claude-sonnet-4-6",
      apiKeySaved: true,
      isOverride: false,
    });
    expect(initial.configuredLocalVision?.model).toBe("qwen4-vl-35b");
    expect(initial.configuredLocalVisionModels?.map((m) => m.model)).toEqual([
      "qwen4-vl-35b",
      "qwen4-vl-8b",
    ]);
    expect(initial.activeModel?.source).toBe("byok");

    // Switch to a specific configured local vision model
    const switched = await supervisor.updatePreferences({
      modelSource: "local-downloaded",
      localModelId: "qwen4-vl-8b",
    });
    expect(switched.activeModel).toEqual({
      source: "local-downloaded",
      provider: "openai-compatible",
      baseUrl: "http://127.0.0.1:11436/v1",
      model: "qwen4-vl-8b",
    });
    expect(switched.configuredLocalVision?.model).toBe("qwen4-vl-8b");

    // Verify new mouse speed, custom instructions, and disabled hotkey ('none')
    const tuned = await supervisor.updatePreferences({
      launcherShortcut: "",
      pointerSpeedMode: "fast",
      customInstructions: "Always confirm before sending email.",
    });
    expect(tuned.launcherShortcut).toBe("none");
    expect(tuned.pointerSpeedMode).toBe("fast");
    expect(tuned.customInstructions).toBe(
      "Always confirm before sending email.",
    );

    await supervisor.stop("quit");
  });

  it("extracts Windows backslash-separator prebuilt zip archives cleanly on POSIX", async () => {
    // PowerShell Compress-Archive writes backslashes into ZIP entry names,
    // causing Info-ZIP `unzip` on Linux/macOS to emit a warning and exit 1.
    const scriptUrl = pathToFileURL(
      path.resolve(
        import.meta.dirname,
        "../../scripts/fetch-skydive-prebuilt.mjs",
      ),
    ).href;
    const { fetchSkydivePrebuilt } = (await import(scriptUrl)) as {
      fetchSkydivePrebuilt: (options: {
        target: string;
        localArchive?: string;
        manifestPath?: string;
        destDir: string;
        force?: boolean;
        allowUnpinnedLocal?: boolean;
      }) => Promise<{ source: string; destDir: string; target: string }>;
    };
    const scratch = makeTempDir("linger-skydive-winzip-");
    const zipPath = path.join(scratch, "win32-x64.zip");
    const destDir = path.join(scratch, "out");

    const crcTable = new Uint32Array(256);
    for (let i = 0; i < 256; i += 1) {
      let c = i;
      for (let k = 0; k < 8; k += 1) {
        c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
      }
      crcTable[i] = c >>> 0;
    }
    const crc32 = (buf: Buffer): number => {
      let c = 0xffffffff;
      for (const byte of buf) {
        c = crcTable[(c ^ byte) & 0xff]! ^ (c >>> 8);
      }
      return (c ^ 0xffffffff) >>> 0;
    };

    const entries: Array<[string, Buffer]> = [
      [
        "manifest.json",
        Buffer.from(JSON.stringify({ version: "0.3.1", target: "win32-x64" })),
      ],
      ["runtime\\linger-skydive.mjs", Buffer.from("console.log('ok');\n")],
      ["native\\skydive-helper.exe", Buffer.from("MZ-fake-exe")],
    ];

    const localParts: Buffer[] = [];
    const centralParts: Buffer[] = [];
    let offset = 0;
    for (const [name, data] of entries) {
      const nameBuf = Buffer.from(name, "utf8");
      const crc = crc32(data);
      const local = Buffer.alloc(30);
      local.writeUInt32LE(0x04034b50, 0);
      local.writeUInt16LE(20, 4);
      local.writeUInt32LE(crc, 14);
      local.writeUInt32LE(data.length, 18);
      local.writeUInt32LE(data.length, 22);
      local.writeUInt16LE(nameBuf.length, 26);
      localParts.push(local, nameBuf, data);

      const central = Buffer.alloc(46);
      central.writeUInt32LE(0x02014b50, 0);
      central.writeUInt16LE(20, 4);
      central.writeUInt16LE(20, 6);
      central.writeUInt32LE(crc, 16);
      central.writeUInt32LE(data.length, 20);
      central.writeUInt32LE(data.length, 24);
      central.writeUInt16LE(nameBuf.length, 28);
      central.writeUInt32LE(offset, 42);
      centralParts.push(central, nameBuf);

      offset += local.length + nameBuf.length + data.length;
    }
    const centralSize = centralParts.reduce((sum, b) => sum + b.length, 0);
    const eocd = Buffer.alloc(22);
    eocd.writeUInt32LE(0x06054b50, 0);
    eocd.writeUInt16LE(entries.length, 8);
    eocd.writeUInt16LE(entries.length, 10);
    eocd.writeUInt32LE(centralSize, 12);
    eocd.writeUInt32LE(offset, 16);
    writeFileSync(
      zipPath,
      Buffer.concat([...localParts, ...centralParts, eocd]),
    );

    const result = await fetchSkydivePrebuilt({
      target: "win32-x64",
      localArchive: zipPath,
      destDir,
      allowUnpinnedLocal: true,
    });
    expect(result.source).toBe("local-archive");
    expect(existsSync(path.join(destDir, "manifest.json"))).toBe(true);
    expect(
      existsSync(path.join(destDir, "runtime", "linger-skydive.mjs")),
    ).toBe(true);
    expect(existsSync(path.join(destDir, "native", "skydive-helper.exe"))).toBe(
      true,
    );

    const evilDir = path.dirname(zipPath);
    const evilManifestPath = path.join(evilDir, "evil-skydive-manifest.json");
    writeFileSync(
      evilManifestPath,
      JSON.stringify({
        schemaVersion: 1,
        version: "0.3.5",
        repo: "simplexai-labs/linger-skydive",
        targets: {
          "linux-x64": {
            archive: "linger-skydive-v0.3.5-linux-x64.tar.gz",
            url: "https://evil.example.com/simplexai-labs/linger-skydive/releases/download/v0.3.5/linger-skydive-v0.3.5-linux-x64.tar.gz",
            sha256: "a".repeat(64),
          },
        },
      }),
      "utf8",
    );
    await expect(
      fetchSkydivePrebuilt({
        target: "linux-x64",
        manifestPath: evilManifestPath,
        destDir: path.join(evilDir, "evil-dest"),
        force: true,
      }),
    ).rejects.toThrow(/Disallowed skydive-manifest\.json URL origin\/path/);
  });

  it("discovers real localmodels v2 state (BYOK, pi_spec & idle library vision models, SenseVoice runtime.json, and Kokoro TTS config)", () => {
    const root = makeTempDir("linger-skydive-realstate-");
    const stateDir = path.join(root, "runtime", "localmodels", "state");
    mkdirSync(path.join(stateDir, "speech", "models"), { recursive: true });
    mkdirSync(path.join(stateDir, "tts", "models"), { recursive: true });
    mkdirSync(path.join(stateDir, "library", "models"), { recursive: true });

    writeFileSync(
      path.join(stateDir, "byok.json"),
      JSON.stringify({
        schema: "localmodels.byok-credentials/v2",
        protocol: "openai-chat",
        base_url: "http://192.168.10.118:3425",
        path: "/v1",
        endpoint: "/chat/completions",
        api_key: "magpie-live-key",
        model_id: "gpu3-qwen4/qwen4-35b-a3b-ud-q4_k_xl",
      }),
      "utf8",
    );
    const speechKeyPath = path.join(stateDir, "speech", "api-key");
    writeFileSync(speechKeyPath, "speech-secret-token\n", "utf8");
    writeFileSync(
      path.join(stateDir, "speech", "config.json"),
      JSON.stringify({
        schema: "localmodels.speech-config-store/v1",
        model_id: "sensevoice-small",
        language: "auto",
      }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "speech", "runtime.json"),
      JSON.stringify({
        schema: "localmodels.speech-runtime-record/v1",
        running: true,
        state: "loaded",
        base_url: "http://127.0.0.1:18464",
        key_file: speechKeyPath,
        active_model: "sensevoice-small",
        updated_at: "2026-12-26T03:33:44+00:00",
      }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "tts", "config.json"),
      JSON.stringify({
        schema: "localmodels.tts-config-store/v1",
        model_id: "kokoro-v1.0-int8",
        voice: "zm_yunxi",
      }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "tts", "models", "kokoro-v1.0-int8.json"),
      JSON.stringify({ id: "kokoro-v1.0-int8", state: "idle" }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "runtime-index.json"),
      JSON.stringify({
        schema: "localmodels.runtime-index/v1",
        updated_at: "2026-12-26T03:33:44Z",
        models: [
          {
            id: "gemma4-26b-a4b:iq4_xs",
            state: "loaded",
            base_url: "http://127.0.0.1:11435",
            pi_spec: {
              model: "gemma4-26b-served",
              name: "Gemma 4 26B · IQ4_XS",
              vision: true,
            },
          },
        ],
        sidecars: {
          speech: {
            runtime_file: path.join(stateDir, "speech", "runtime.json"),
            base_url: "http://127.0.0.1:18464",
            api_key_file: speechKeyPath,
          },
          tts: null,
        },
      }),
      "utf8",
    );
    // Downloaded-but-unloaded local vision model in library/models/*.json
    writeFileSync(
      path.join(stateDir, "library", "models", "qwen3.5-vl-7b.json"),
      JSON.stringify({
        schema: "localmodels.library-model/v2",
        id: "qwen3.5-vl-7b:q4_k_m",
        state: "idle",
        plan: {
          launch: { vision: "gpu" },
          model: {
            model_id: "qwen3.5-vl-7b",
            display_name: "Qwen 3.5 VL 7B",
          },
          endpoint: {
            base_url: "http://127.0.0.1:11439",
            model: "qwen3.5-vl-7b",
          },
        },
      }),
      "utf8",
    );
    // Text-only downloaded model (vision: "off") must be excluded
    writeFileSync(
      path.join(stateDir, "library", "models", "qwen-text-only.json"),
      JSON.stringify({
        schema: "localmodels.library-model/v2",
        id: "qwen-text-only:q4_k_m",
        state: "idle",
        plan: {
          launch: { vision: "off" },
          model: { model_id: "qwen-text-only", display_name: "Text Only" },
        },
      }),
      "utf8",
    );

    const res = resolveSkydiveProvision({
      lingerHomeDir: makeTempDir("linger-skydive-unused-home-"),
      localmodelsStateDir: stateDir,
      storageDir: path.join(root, "skydive"),
      modelSourcePreference: "byok",
      speechEnabled: true,
      mode: "drive",
      launcherShortcut: "Command+Shift+Space",
    });

    expect(res.modelStatus).toBe("ready");
    expect(res.payload.visionModel).toEqual({
      source: "byok",
      provider: "openai-compatible",
      protocol: "openai-chat",
      baseUrl: "http://192.168.10.118:3425/v1",
      endpoint: "/chat/completions",
      model: "gpu3-qwen4/qwen4-35b-a3b-ud-q4_k_xl",
      apiKey: "magpie-live-key",
      supportsVision: true,
    });
    expect(res.inventory.localVisionModels).toEqual([
      expect.objectContaining({
        id: "gemma4-26b-a4b:iq4_xs",
        displayName: "Gemma 4 26B · IQ4_XS",
        model: "gemma4-26b-served",
        baseUrl: "http://127.0.0.1:11435/v1",
        loaded: true,
      }),
      expect.objectContaining({
        id: "qwen3.5-vl-7b:q4_k_m",
        displayName: "Qwen 3.5 VL 7B",
        model: "qwen3.5-vl-7b",
        baseUrl: "",
        loaded: false,
      }),
    ]);
    expect(res.payload.speech.enabled).toBe(true);
    expect(res.payload.speech.stt).toEqual({
      baseUrl: "http://127.0.0.1:18464/v1",
      model: "sensevoice-small",
      apiKey: "speech-secret-token",
    });
    expect(res.inventory.configuredVoice).toEqual({
      sttModel: "sensevoice-small",
      sttRunning: true,
      sttInstalled: true,
      ttsModel: "kokoro-v1.0-int8",
      ttsVoice: "zm_yunxi",
      ttsRunning: false,
      ttsInstalled: true,
      installedTtsModels: ["kokoro-v1.0-int8"],
    });

    // When SenseVoice is stopped (sidecars.speech: null & runtime.json stopped),
    // speech.enabled becomes false (no spurious error) while configuredVoice keeps standby state.
    writeFileSync(
      path.join(stateDir, "speech", "runtime.json"),
      JSON.stringify({
        running: false,
        state: "stopped",
        updated_at: "2026-12-26T04:00:00+00:00",
      }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "runtime-index.json"),
      JSON.stringify({
        schema: "localmodels.runtime-index/v1",
        updated_at: "2026-12-26T04:00:00Z",
        models: [],
        sidecars: { speech: null, tts: null },
      }),
      "utf8",
    );
    const standby = resolveSkydiveProvision({
      lingerHomeDir: makeTempDir("linger-skydive-unused-home2-"),
      localmodelsStateDir: stateDir,
      storageDir: path.join(root, "skydive"),
      modelSourcePreference: "local-downloaded",
      selectedLocalModelId: "qwen3.5-vl-7b",
      speechEnabled: true,
      mode: "drive",
      launcherShortcut: "Command+Shift+Space",
    });
    // Unloaded library-only model must NOT be provisioned with empty baseUrl -> falls back to BYOK.
    expect(standby.payload.visionModel?.source).toBe("byok");
    expect(standby.payload.speech.enabled).toBe(false);
    expect(standby.payload.speech.stt).toBeUndefined();
    expect(standby.inventory.configuredVoice).toEqual({
      sttModel: "sensevoice-small",
      sttRunning: false,
      sttInstalled: true,
      ttsModel: "kokoro-v1.0-int8",
      ttsVoice: "zm_yunxi",
      ttsRunning: false,
      ttsInstalled: true,
      installedTtsModels: ["kokoro-v1.0-int8"],
    });
  });

  it("auto-syncs live fs changes in localmodelsStateDir and suppresses stale SenseVoice error when STT recovers", async () => {
    const bundleDir = makeTempDir("linger-skydive-watch-bundle-");
    mkdirSync(path.join(bundleDir, "runtime"), { recursive: true });
    const socketPath = path.join(
      os.tmpdir(),
      `skydive-watch-${process.pid}-${Date.now()}.sock`,
    );
    const tracePath = path.join(bundleDir, "trace.json");
    tempDirs.push(socketPath);

    writeFileSync(
      path.join(bundleDir, "runtime", "linger-skydive.mjs"),
      `import fs from "node:fs";
import net from "node:net";

const socketPath = ${JSON.stringify(socketPath)};
const tracePath = ${JSON.stringify(tracePath)};
const token = "watch-ipc-token";
const provisions = [];

function save() {
  fs.writeFileSync(tracePath, JSON.stringify({ provisions }));
}

let stdinBuf = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk) => { stdinBuf += chunk; });
process.stdin.on("end", () => {
  provisions.push(JSON.parse(stdinBuf.trim()));
  save();
  try { fs.unlinkSync(socketPath); } catch {}
  const server = net.createServer((conn) => {
    conn.setEncoding("utf8");
    let authed = false;
    let buf = "";
    conn.on("data", (chunk) => {
      buf += chunk;
      while (true) {
        const nl = buf.indexOf("\\n");
        if (nl < 0) break;
        const line = buf.slice(0, nl).trim();
        buf = buf.slice(nl + 1);
        if (!line) continue;
        if (!authed) { if (line !== token) { conn.destroy(); return; } authed = true; continue; }
        const msg = JSON.parse(line);
        if (msg.method === "host.update_provision") {
          provisions.push(msg.params.provision);
          save();
          const speechEnabled = Boolean(msg.params.provision?.speech?.enabled);
          conn.write(JSON.stringify({
            id: msg.id,
            ok: true,
            result: {
              state: "idle",
              companionConnected: true,
              ...(speechEnabled ? {} : { lastError: "local_voice_sidecar_unavailable" }),
            },
          }) + "\\n");
        } else if (msg.method === "host.get_status") {
          conn.write(JSON.stringify({
            id: msg.id,
            ok: true,
            result: {
              state: "idle",
              companionConnected: true,
              lastError: "local_voice_sidecar_unavailable",
            },
          }) + "\\n");
        } else if (msg.method === "host.shutdown") {
          conn.end(JSON.stringify({ id: msg.id, ok: true, result: {} }) + "\\n", () => {
            server.close(() => process.exit(0));
          });
        } else {
          conn.write(JSON.stringify({ id: msg.id, ok: true, result: {} }) + "\\n");
        }
      }
    });
  });
  server.listen(socketPath, () => {
    process.stdout.write(JSON.stringify({ event: "ready", host_ipc_socket: socketPath, host_ipc_token: token }) + "\\n");
  });
});
`,
      "utf8",
    );

    const stateDir = makeTempDir("linger-skydive-watch-state-");
    mkdirSync(path.join(stateDir, "speech"), { recursive: true });
    const home = makeTempDir("linger-skydive-watch-home-");
    const bus = new EventBus();
    const emitted: Array<{
      activeModel?: { model: string };
      speechReady: boolean;
      lastError?: string;
    }> = [];
    bus.on("skydive.changed", (next: unknown) => {
      emitted.push(
        next as {
          activeModel?: { model: string };
          speechReady: boolean;
          lastError?: string;
        },
      );
    });

    const supervisor = new SkydiveHostSupervisorModule({
      userData: makeEnabledUserData("linger-skydive-watch-ud-"),
      lingerHomeDir: home,
      localmodelsStateDir: () => stateDir,
      isPackaged: false,
      mainDir: import.meta.dirname,
      bundleDirOverride: bundleDir,
      electronExecPath: process.execPath,
      platform: "win32",
      skipCompanionLaunch: true,
    });

    await supervisor.start({
      bus,
      log: { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
      config: {} as ModuleContext["config"],
      get: (() => {
        throw new Error("unused");
      }) as ModuleContext["get"],
    });

    try {
      const deadline = Date.now() + 5_000;
      while (!supervisor.getStatus().running && Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 25));
      }
      expect(supervisor.getStatus().running).toBe(true);
      // Stale SenseVoice error suppressed when speech is standby/disabled.
      expect(supervisor.getStatus().lastError).toBeUndefined();

      // Simulate Settings › Models saving BYOK and Settings › Voice starting SenseVoice on disk.
      writeFileSync(
        path.join(stateDir, "byok.json"),
        JSON.stringify({
          protocol: "openai-chat",
          base_url: "http://192.168.10.118:3425",
          path: "/v1",
          api_key: "live-byok-key",
          model_id: "qwen4-watched",
        }),
        "utf8",
      );
      writeFileSync(
        path.join(stateDir, "speech", "runtime.json"),
        JSON.stringify({
          running: true,
          state: "loaded",
          base_url: "http://127.0.0.1:18464",
          active_model: "sensevoice-small",
        }),
        "utf8",
      );

      // Wait for fs.watch debounce -> auto host.update_provision + skydive.changed emission.
      const watchDeadline = Date.now() + 5_000;
      while (Date.now() < watchDeadline) {
        const cur = supervisor.getStatus();
        const trace = JSON.parse(readFileSync(tracePath, "utf8")) as {
          provisions: Array<{
            visionModel?: { model?: string; apiKey?: string };
            speech?: { enabled?: boolean; stt?: { baseUrl?: string } };
          }>;
        };
        const latest = trace.provisions.at(-1);
        const sawEmitted = emitted.some(
          (snap) =>
            snap.activeModel?.model === "qwen4-watched" && snap.speechReady,
        );
        if (
          cur.activeModel?.model === "qwen4-watched" &&
          cur.speechReady &&
          latest?.visionModel?.model === "qwen4-watched" &&
          latest?.speech?.enabled === true &&
          sawEmitted
        ) {
          break;
        }
        await new Promise((r) => setTimeout(r, 40));
      }

      const finalStatus = supervisor.getStatus();
      expect(finalStatus.activeModel?.model).toBe("qwen4-watched");
      expect(finalStatus.speechReady).toBe(true);
      expect(finalStatus.configuredVoice?.sttModel).toBe("sensevoice-small");
      expect(finalStatus.configuredVoice?.sttRunning).toBe(true);
      expect(finalStatus.lastError).toBeUndefined();
      expect(
        emitted.some(
          (snap) =>
            snap.activeModel?.model === "qwen4-watched" && snap.speechReady,
        ),
      ).toBe(true);
    } finally {
      await supervisor.stop("quit");
    }
  });

  it("preserves multiple local vision quants with the same served model, honors pi_spec vision/api_key_file, rejects failed/false-vision models, and detects newer stopped sidecars & tts default_voice", () => {
    const root = makeTempDir("linger-skydive-multiquant-");
    const stateDir = path.join(root, "runtime", "localmodels", "state");
    mkdirSync(path.join(stateDir, "library", "models"), { recursive: true });
    mkdirSync(path.join(stateDir, "speech"), { recursive: true });
    mkdirSync(path.join(stateDir, "tts"), { recursive: true });

    const piKeyFile = path.join(stateDir, "library", "pi-spec-api-key");
    writeFileSync(piKeyFile, "pi-spec-local-secret\n", "utf8");
    writeFileSync(
      path.join(stateDir, "tts", "api-key"),
      "tts-local-secret\n",
      "utf8",
    );

    // runtime-index.json has:
    // - one loaded quant of qwen2.5-vl-7b
    // - one failed entry (must be ignored)
    // - one entry with string vision: "off" (must be ignored)
    // - stale sidecars.speech pointing to a port that speech/runtime.json has since stopped
    // - live sidecars.tts with default_voice from tts/runtime.json
    writeFileSync(
      path.join(stateDir, "runtime-index.json"),
      JSON.stringify({
        schema: "localmodels.runtime-index/v1",
        updated_at: "2026-12-26T05:00:00Z",
        models: [
          {
            id: "qwen2.5-vl-7b:q4_k_m",
            state: "loaded",
            base_url: "http://127.0.0.1:11435",
            pi_spec: {
              model: "qwen2.5-vl-7b",
              name: "Qwen 2.5 VL 7B (Q4_K_M)",
              vision: true,
            },
          },
          {
            id: "broken-vl:q4",
            state: "failed",
            base_url: "http://127.0.0.1:11436",
            supports_vision: true,
          },
          {
            id: "text-only-str:q4",
            state: "loaded",
            base_url: "http://127.0.0.1:11437",
            vision: "off",
          },
        ],
        sidecars: {
          speech: {
            base_url: "http://127.0.0.1:18464",
          },
          tts: {
            base_url: "http://127.0.0.1:18465",
          },
        },
      }),
      "utf8",
    );

    // Newer speech/runtime.json marks STT explicitly stopped -> overrides stale runtime-index.json
    writeFileSync(
      path.join(stateDir, "speech", "runtime.json"),
      JSON.stringify({
        running: false,
        state: "stopped",
        updated_at: "2026-12-26T05:05:00+00:00",
      }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "speech", "config.json"),
      JSON.stringify({ model_id: "sensevoice-small" }),
      "utf8",
    );

    // tts/runtime.json carries default_voice (as written by localmodels)
    writeFileSync(
      path.join(stateDir, "tts", "runtime.json"),
      JSON.stringify({
        running: true,
        state: "loaded",
        base_url: "http://127.0.0.1:18465",
        active_model: "kokoro-v1.0-int8",
        default_voice: "af_heart",
        updated_at: "2026-12-26T05:05:00+00:00",
      }),
      "utf8",
    );

    // Second quant of the SAME served model name ("qwen2.5-vl-7b") in library/models/*.json
    writeFileSync(
      path.join(stateDir, "library", "models", "qwen2.5-vl-7b-q8.json"),
      JSON.stringify({
        schema: "localmodels.library-model/v2",
        id: "qwen2.5-vl-7b:q8_0",
        state: "idle",
        plan: {
          launch: { vision: "mmproj" },
          model: {
            display_name: "Qwen 2.5 VL 7B",
            quant: "Q8_0",
            model_id: "qwen2.5-vl-7b",
          },
          endpoint: { model: "qwen2.5-vl-7b" },
        },
      }),
      "utf8",
    );

    // Newer-kit library record where launch.vision is "off" but pi_spec.vision is true + api_key_file
    writeFileSync(
      path.join(stateDir, "library", "models", "qwen3-pi-spec.json"),
      JSON.stringify({
        schema: "localmodels.library-model/v2",
        id: "qwen3-vl:iq4_xs",
        state: "loaded",
        plan: {
          launch: { vision: "off" },
          model: { display_name: "Qwen3 VL", quant: "IQ4_XS" },
        },
        pi_spec: {
          model: "qwen3-vl-served",
          name: "Qwen3 VL Vision",
          base_url: "http://127.0.0.1:11440/v1",
          vision: true,
          api_key_file: piKeyFile,
        },
      }),
      "utf8",
    );

    // Text-only library record with string vision: "false" must be excluded
    writeFileSync(
      path.join(stateDir, "library", "models", "text-false.json"),
      JSON.stringify({
        schema: "localmodels.library-model/v2",
        id: "llama-text:q4",
        state: "idle",
        plan: {
          launch: { vision: "false" },
          model: { display_name: "Llama Text", model_id: "llama-text" },
        },
      }),
      "utf8",
    );

    const res = resolveSkydiveProvision({
      lingerHomeDir: makeTempDir("linger-skydive-mq-home-"),
      localmodelsStateDir: stateDir,
      storageDir: path.join(root, "skydive"),
      modelSourcePreference: "local-downloaded",
      selectedLocalModelId: "qwen3-vl:iq4_xs",
      speechEnabled: true,
      mode: "drive",
      launcherShortcut: "Command+Shift+Space",
    });

    // Both quants of qwen2.5-vl-7b AND qwen3-vl are preserved; failed/false-vision/off models excluded
    expect(res.inventory.localVisionModels.map((m) => m.id)).toEqual([
      "qwen2.5-vl-7b:q4_k_m",
      "qwen3-vl:iq4_xs",
      "qwen2.5-vl-7b:q8_0",
    ]);
    const q8Entry = res.inventory.localVisionModels.find(
      (m) => m.id === "qwen2.5-vl-7b:q8_0",
    );
    expect(q8Entry?.displayName).toBe("Qwen 2.5 VL 7B (Q8_0)");
    expect(q8Entry?.loaded).toBe(false);
    expect(q8Entry?.baseUrl).toBe("");

    // Selected pi_spec loaded model supplies its baseUrl & apiKey from pi_spec.api_key_file
    expect(res.payload.visionModel).toEqual({
      source: "local-downloaded",
      provider: "openai-compatible",
      baseUrl: "http://127.0.0.1:11440/v1",
      model: "qwen3-vl-served",
      apiKey: "pi-spec-local-secret",
      supportsVision: true,
    });

    // Newer stopped speech/runtime.json overrides stale runtime-index.json sidecars.speech
    expect(res.payload.speech.enabled).toBe(false);
    expect(res.payload.speech.stt).toBeUndefined();
    expect(res.inventory.configuredVoice).toEqual({
      sttModel: "sensevoice-small",
      sttRunning: false,
      sttInstalled: true,
      ttsModel: "kokoro-v1.0-int8",
      ttsVoice: "af_heart",
      ttsRunning: true,
      ttsInstalled: true,
    });
  });

  it("serializes concurrent host.update_provision calls and arms watchers when localmodelsStateDir is created after startup", async () => {
    const bundleDir = makeTempDir("linger-skydive-serial-bundle-");
    const runtimeDir = path.join(bundleDir, "runtime");
    mkdirSync(runtimeDir, { recursive: true });
    const tracePath = path.join(bundleDir, "trace.json");

    // Fake runtime with an artificial 60ms delay on host.update_provision to
    // detect any overlapping/concurrent RPCs on the wire.
    writeFileSync(
      path.join(runtimeDir, "linger-skydive.mjs"),
      `
import { createServer } from "node:net";
import { writeFileSync } from "node:fs";
import path from "node:path";
import os from "node:os";

let stdinBuf = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (c) => { stdinBuf += c; });
process.stdin.on("end", () => {
  const trace = {
    provisions: [JSON.parse(stdinBuf.trim())],
    maxConcurrentUpdates: 0,
  };
  let inFlightUpdates = 0;
  const save = () => writeFileSync(${JSON.stringify(tracePath)}, JSON.stringify(trace));
  save();

  const token = "serial-token";
  const socketPath = process.platform === "win32"
    ? "\\\\\\\\.\\\\pipe\\\\skydive-serial-" + process.pid + "-" + Date.now()
    : path.join(os.tmpdir(), "sk-ser-" + process.pid + "-" + Math.random().toString(36).slice(2, 8) + ".sock");

  const server = createServer((conn) => {
    let authed = false;
    let buf = "";
    conn.setEncoding("utf8");
    conn.on("data", (chunk) => {
      buf += chunk;
      while (true) {
        const nl = buf.indexOf("\\n");
        if (nl < 0) break;
        const line = buf.slice(0, nl).trim();
        buf = buf.slice(nl + 1);
        if (!line) continue;
        if (!authed) { authed = line === token; continue; }
        const msg = JSON.parse(line);
        if (msg.method === "host.update_provision") {
          inFlightUpdates += 1;
          if (inFlightUpdates > trace.maxConcurrentUpdates) {
            trace.maxConcurrentUpdates = inFlightUpdates;
          }
          const payload = msg.params.provision;
          setTimeout(() => {
            trace.provisions.push(payload);
            inFlightUpdates -= 1;
            save();
            conn.write(JSON.stringify({
              id: msg.id,
              ok: true,
              result: { state: "idle", companionConnected: true },
            }) + "\\n");
          }, 60);
        } else if (msg.method === "host.get_status") {
          conn.write(JSON.stringify({
            id: msg.id,
            ok: true,
            result: { state: "idle", companionConnected: true },
          }) + "\\n");
        } else if (msg.method === "host.shutdown") {
          conn.end(JSON.stringify({ id: msg.id, ok: true, result: {} }) + "\\n", () => {
            server.close(() => process.exit(0));
          });
        } else {
          conn.write(JSON.stringify({ id: msg.id, ok: true, result: {} }) + "\\n");
        }
      }
    });
  });
  server.listen(socketPath, () => {
    process.stdout.write(JSON.stringify({ event: "ready", host_ipc_socket: socketPath, host_ipc_token: token }) + "\\n");
  });
});
`,
      "utf8",
    );

    const parentDir = makeTempDir("linger-skydive-parent-");
    const stateDir = path.join(parentDir, "state"); // does NOT exist yet at startup
    const home = makeTempDir("linger-skydive-serial-home-");
    const supervisor = new SkydiveHostSupervisorModule({
      userData: makeEnabledUserData("linger-skydive-serial-ud-"),
      lingerHomeDir: home,
      localmodelsStateDir: () => stateDir,
      isPackaged: false,
      mainDir: import.meta.dirname,
      bundleDirOverride: bundleDir,
      electronExecPath: process.execPath,
      platform: "win32",
      skipCompanionLaunch: true,
    });

    await supervisor.start({
      bus: new EventBus(),
      log: { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
      config: {} as ModuleContext["config"],
      get: (() => {
        throw new Error("unused");
      }) as ModuleContext["get"],
    });

    try {
      const deadline = Date.now() + 5_000;
      while (!supervisor.getStatus().running && Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 25));
      }
      expect(supervisor.getStatus().running).toBe(true);
      expect(supervisor.getStatus().companionConnected).toBe(true);

      // Fire 3 concurrent updatePreferences calls -> must serialize (maxConcurrentUpdates === 1)
      // and final pushed preferences must reflect the last update ("fast").
      await Promise.all([
        supervisor.updatePreferences({ pointerSpeedMode: "deliberate" }),
        supervisor.updatePreferences({ pointerSpeedMode: "balanced" }),
        supervisor.updatePreferences({ pointerSpeedMode: "fast" }),
      ]);

      const afterPrefs = JSON.parse(readFileSync(tracePath, "utf8")) as {
        provisions: Array<{
          preferences?: { pointerSpeedMode?: string };
          visionModel?: { model?: string };
        }>;
        maxConcurrentUpdates: number;
      };
      expect(afterPrefs.maxConcurrentUpdates).toBe(1);
      expect(afterPrefs.provisions.at(-1)?.preferences?.pointerSpeedMode).toBe(
        "fast",
      );

      // Now create stateDir AFTER startup and write byok.json -> parent watcher
      // must detect creation, arm stateDir watcher, and push the new BYOK model.
      mkdirSync(stateDir, { recursive: true });
      writeFileSync(
        path.join(stateDir, "byok.json"),
        JSON.stringify({
          protocol: "openai-chat",
          base_url: "http://192.168.10.118:3425",
          path: "/v1",
          api_key: "late-byok-key",
          model_id: "qwen4-late-created",
        }),
        "utf8",
      );

      const createDeadline = Date.now() + 5_000;
      while (Date.now() < createDeadline) {
        const trace = JSON.parse(readFileSync(tracePath, "utf8")) as {
          provisions: Array<{ visionModel?: { model?: string } }>;
          maxConcurrentUpdates: number;
        };
        if (
          trace.provisions.at(-1)?.visionModel?.model === "qwen4-late-created"
        ) {
          break;
        }
        await new Promise((r) => setTimeout(r, 40));
      }

      const finalTrace = JSON.parse(readFileSync(tracePath, "utf8")) as {
        provisions: Array<{ visionModel?: { model?: string } }>;
        maxConcurrentUpdates: number;
      };
      expect(finalTrace.maxConcurrentUpdates).toBe(1);
      expect(finalTrace.provisions.at(-1)?.visionModel?.model).toBe(
        "qwen4-late-created",
      );
    } finally {
      await supervisor.stop("quit");
    }
  });

  it("ignores stale base_url on unloaded runtime-index models, skips failed/downloading sidecar records, and suppresses unconfigured adapter error banner", async () => {
    const home = makeTempDir("linger-skydive-idle-guard-");
    const stateDir = path.join(home, "runtime", "localmodels", "state");
    mkdirSync(path.join(stateDir, "library", "models"), { recursive: true });
    mkdirSync(path.join(stateDir, "speech", "models"), { recursive: true });
    mkdirSync(path.join(stateDir, "tts", "models"), { recursive: true });

    // runtime-index.json has an unloaded (state: "idle") vision model carrying a stale base_url
    writeFileSync(
      path.join(stateDir, "runtime-index.json"),
      JSON.stringify({
        schema: "localmodels.runtime-index/v1",
        updated_at: "2026-12-26T06:00:00Z",
        models: [
          {
            id: "qwen3.5-vl-7b:q4_k_m",
            state: "idle",
            base_url: "http://127.0.0.1:11499",
            supports_vision: true,
          },
        ],
      }),
      "utf8",
    );
    // Matching library record carries display_name + quant for the idle model
    writeFileSync(
      path.join(stateDir, "library", "models", "qwen3.5-vl-7b__q4_k_m.json"),
      JSON.stringify({
        id: "qwen3.5-vl-7b:q4_k_m",
        state: "idle",
        plan: {
          model: {
            display_name: "Qwen 3.5 VL 7B",
            quant: "Q4_K_M",
            model_id: "qwen3.5-vl-7b",
          },
          launch: { vision: true },
        },
      }),
      "utf8",
    );
    // Failed / downloading sidecar records must not count as installed voice
    writeFileSync(
      path.join(stateDir, "speech", "models", "sensevoice-small.json"),
      JSON.stringify({ id: "sensevoice-small", state: "failed" }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "tts", "models", "kokoro-v1.0-int8.json"),
      JSON.stringify({ id: "kokoro-v1.0-int8", state: "downloading" }),
      "utf8",
    );

    const res = resolveSkydiveProvision({
      lingerHomeDir: home,
      localmodelsStateDir: stateDir,
      storageDir: path.join(home, "skydive"),
      modelSourcePreference: "local-downloaded",
      speechEnabled: true,
      mode: "drive",
      launcherShortcut: "Command+Shift+Space",
    });

    expect(res.modelStatus).toBe("MODEL_NOT_CONFIGURED");
    expect(res.payload.visionModel).toBeUndefined();
    expect(res.inventory.runnableLocalVision).toBeUndefined();
    expect(res.inventory.localVisionModels).toHaveLength(1);
    expect(res.inventory.localVisionModels[0]).toMatchObject({
      id: "qwen3.5-vl-7b:q4_k_m",
      displayName: "Qwen 3.5 VL 7B (Q4_K_M)",
      baseUrl: "",
      loaded: false,
    });
    expect(res.inventory.speechInstalled).toBe(false);
    expect(res.inventory.configuredVoice).toEqual({
      sttRunning: false,
      sttInstalled: false,
      ttsRunning: false,
      ttsInstalled: false,
    });

    // Also verify supervisor suppresses stale unconfigured-adapter child error when MODEL_NOT_CONFIGURED
    const bundleDir = makeTempDir("linger-skydive-err-filter-");
    const runtimeDir = path.join(bundleDir, "runtime");
    mkdirSync(runtimeDir, { recursive: true });
    writeFileSync(
      path.join(runtimeDir, "linger-skydive.mjs"),
      `
import { createServer } from "node:net";
import path from "node:path";
import os from "node:os";

let stdinBuf = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (c) => { stdinBuf += c; });
process.stdin.on("end", () => {
  const token = "err-filter-token";
  const socketPath = process.platform === "win32"
    ? "\\\\\\\\.\\\\pipe\\\\skydive-errf-" + process.pid + "-" + Date.now()
    : path.join(os.tmpdir(), "sk-errf-" + process.pid + "-" + Math.random().toString(36).slice(2, 8) + ".sock");
  const server = createServer((conn) => {
    let authed = false;
    let buf = "";
    conn.setEncoding("utf8");
    conn.on("data", (chunk) => {
      buf += chunk;
      while (true) {
        const nl = buf.indexOf("\\n");
        if (nl < 0) break;
        const line = buf.slice(0, nl).trim();
        buf = buf.slice(nl + 1);
        if (!line) continue;
        if (!authed) { authed = line === token; continue; }
        const msg = JSON.parse(line);
        if (msg.method === "host.get_status") {
          conn.write(JSON.stringify({
            id: msg.id,
            ok: true,
            result: {
              state: "idle",
              companionConnected: true,
              lastError: "OpenAICompatibleModelAdapter requires a baseUrl",
            },
          }) + "\\n");
        } else if (msg.method === "session.hide") {
          conn.write(JSON.stringify({
            id: msg.id,
            ok: true,
            result: {
              state: "idle",
              companionConnected: true,
              lastError: "screen_recording_denied",
            },
          }) + "\\n");
        } else if (msg.method === "host.shutdown") {
          conn.end(JSON.stringify({ id: msg.id, ok: true, result: {} }) + "\\n", () => {
            server.close(() => process.exit(0));
          });
        } else {
          conn.write(JSON.stringify({ id: msg.id, ok: true, result: {} }) + "\\n");
        }
      }
    });
  });
  server.listen(socketPath, () => {
    process.stdout.write(JSON.stringify({ event: "ready", host_ipc_socket: socketPath, host_ipc_token: token }) + "\\n");
  });
});
`,
      "utf8",
    );

    const supervisor = new SkydiveHostSupervisorModule({
      userData: makeEnabledUserData("linger-skydive-errf-ud-"),
      lingerHomeDir: home,
      localmodelsStateDir: () => stateDir,
      isPackaged: false,
      mainDir: import.meta.dirname,
      bundleDirOverride: bundleDir,
      electronExecPath: process.execPath,
      platform: "win32",
      skipCompanionLaunch: true,
    });
    await supervisor.start({
      bus: new EventBus(),
      log: { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
      config: {} as ModuleContext["config"],
      get: (() => {
        throw new Error("unused");
      }) as ModuleContext["get"],
    });
    try {
      const deadline = Date.now() + 5_000;
      while (!supervisor.getStatus().running && Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 25));
      }
      expect(supervisor.getStatus().modelStatus).toBe("MODEL_NOT_CONFIGURED");
      expect(supervisor.getStatus().lastError).toBeUndefined();
      // Non-model permission machine codes from v0.3.1 must still surface even when MODEL_NOT_CONFIGURED.
      await supervisor.hide();
      expect(supervisor.getStatus().lastError).toBe("screen_recording_denied");
    } finally {
      await supervisor.stop("quit");
    }
  });

  it("refuses offline memory clearing and excludes Skydive databases from diagnostics", async () => {
    const home = makeTempDir("linger-skydive-offline-clear-");
    const storageDir = path.join(home, "skydive");
    mkdirSync(storageDir, { recursive: true });
    const dbFiles = [
      "skydive.sqlite3",
      "skydive.sqlite3-wal",
      "skydive.sqlite3-shm",
      "episodic-timeline.sqlite3",
      "episodic-timeline.sqlite3-wal",
      "episodic-timeline.sqlite3-shm",
    ];
    for (const file of dbFiles) {
      writeFileSync(path.join(storageDir, file), "db-bytes");
    }
    const keyFile = path.join(storageDir, "skydive.sqlite3.key");
    writeFileSync(keyFile, "key-bytes");

    const supervisor = new SkydiveHostSupervisorModule({
      userData: makeTempDir("linger-skydive-offline-clear-ud-"),
      lingerHomeDir: home,
      isPackaged: false,
      mainDir: import.meta.dirname,
      platform: "darwin",
      skipCompanionLaunch: true,
    });
    await expect(supervisor.clearMemory()).rejects.toThrow("must be running");

    for (const file of dbFiles) {
      expect(existsSync(path.join(storageDir, file)), file).toBe(true);
    }
    expect(existsSync(keyFile)).toBe(true);
    expect(excludedFromDiagnostics("skydive/skydive.sqlite3")).toBe(true);
    expect(excludedFromDiagnostics("skydive/skydive.sqlite3-wal")).toBe(true);
    expect(
      excludedFromDiagnostics("skydive/episodic-timeline.sqlite3-shm"),
    ).toBe(true);
  });

  it("pins valid 64-hex SHA-256 digests for all 4 targets in apps/desktop/skydive-manifest.json and cancels in-flight startup cleanly on immediate stop", async () => {
    const manifestPath = path.resolve(
      import.meta.dirname,
      "../../skydive-manifest.json",
    );
    const manifest = JSON.parse(readFileSync(manifestPath, "utf8")) as {
      schemaVersion: number;
      targets: Record<string, { archive: string; url: string; sha256: string }>;
    };
    expect(manifest.schemaVersion).toBe(1);
    for (const target of [
      "darwin-arm64",
      "darwin-x64",
      "win32-x64",
      "linux-x64",
    ]) {
      expect(manifest.targets[target]?.sha256, target).toMatch(
        /^[0-9a-f]{64}$/,
      );
    }

    const bundleDir = makeTempDir("linger-skydive-immediate-stop-");
    const markerFile = path.join(bundleDir, "spawned.marker");
    mkdirSync(path.join(bundleDir, "runtime"), { recursive: true });
    writeFileSync(
      path.join(bundleDir, "runtime", "linger-skydive.mjs"),
      `import { writeFileSync } from "node:fs"; writeFileSync(${JSON.stringify(markerFile)}, "1"); setTimeout(() => {}, 5000);\n`,
      "utf8",
    );
    const supervisor = new SkydiveHostSupervisorModule({
      userData: makeEnabledUserData("linger-skydive-immstop-ud-"),
      lingerHomeDir: makeTempDir("linger-skydive-immstop-home-"),
      isPackaged: false,
      mainDir: import.meta.dirname,
      bundleDirOverride: bundleDir,
      electronExecPath: process.execPath,
      platform: "darwin",
      skipCompanionLaunch: true,
    });
    const stopLog = { info: vi.fn(), warn: vi.fn(), error: vi.fn() };
    await supervisor.start({
      bus: new EventBus(),
      log: stopLog,
      config: {} as ModuleContext["config"],
      get: (() => {
        throw new Error("unused");
      }) as ModuleContext["get"],
    });
    await supervisor.stop("quit");
    // Wait a tick for the fire-and-forget start() catch handler to settle.
    await new Promise((r) => setTimeout(r, 25));
    expect(supervisor.getStatus().running).toBe(false);
    expect(supervisor.getStatus().lastError).toBeUndefined();
    expect(stopLog.warn).not.toHaveBeenCalled();
    expect(existsSync(markerFile)).toBe(false);
  });

  it("cancels stalled startup deterministically on setEnabled(false) and terminates never-ready openTrigger() child well under ModuleHost stop timeout", async () => {
    const bundleDir = makeTempDir("linger-skydive-race-bundle-");
    mkdirSync(path.join(bundleDir, "runtime"), { recursive: true });
    const startedMarker = path.join(bundleDir, "started.marker");
    writeFileSync(
      path.join(bundleDir, "runtime", "linger-skydive.mjs"),
      `import fs from "node:fs";
const marker = ${JSON.stringify(startedMarker)};
process.stdin.resume();
process.stdin.on("end", () => {
  fs.appendFileSync(marker, String(process.pid) + "\\n");
  // Never emit ready; simulate a companion stuck on an OS dialog for 30s.
  setTimeout(() => {}, 30_000);
});
`,
      "utf8",
    );

    const waitForSpawnCount = async (expectedCount: number) => {
      const deadline = Date.now() + 5_000;
      while (Date.now() < deadline) {
        if (existsSync(startedMarker)) {
          const lines = readFileSync(startedMarker, "utf8")
            .trim()
            .split("\n")
            .filter(Boolean);
          if (lines.length >= expectedCount) {
            return Number(lines[expectedCount - 1]);
          }
        }
        await new Promise((r) => setTimeout(r, 15));
      }
      throw new Error(`Timed out waiting for child spawn #${expectedCount}`);
    };

    // 1. setEnabled(false) while initial child is spawned and never prints `ready`
    //    must terminate it promptly without logging start_failed.
    const log = { info: vi.fn(), warn: vi.fn(), error: vi.fn() };
    const supervisor = new SkydiveHostSupervisorModule({
      userData: makeEnabledUserData("linger-skydive-race-ud-"),
      lingerHomeDir: makeConfiguredHomeDir("linger-skydive-race-home-"),
      isPackaged: false,
      mainDir: import.meta.dirname,
      bundleDirOverride: bundleDir,
      electronExecPath: process.execPath,
      platform: "darwin",
      skipCompanionLaunch: true,
    });
    await supervisor.start({
      bus: new EventBus(),
      log,
      config: {} as ModuleContext["config"],
      get: (() => {
        throw new Error("unused");
      }) as ModuleContext["get"],
    });
    try {
      await waitForSpawnCount(1);
      const tDisable = Date.now();
      const disabled = await supervisor.setEnabled(false);
      expect(Date.now() - tDisable).toBeLessThan(2_500);
      expect(disabled.enabled).toBe(false);
      expect(disabled.running).toBe(false);
      expect(disabled.lastError).toBeUndefined();
      expect(log.warn).not.toHaveBeenCalled();

      // 2. openTrigger() spawns a child that never prints `ready` inside #enqueueLifecycle;
      //    stop("quit") must kill that in-flight child immediately and resolve well under 5s.
      const triggerPromise = supervisor.openTrigger();
      await waitForSpawnCount(2);
      const tStop = Date.now();
      await supervisor.stop("quit");
      const stopElapsedMs = Date.now() - tStop;
      const triggerStatus = await triggerPromise;
      expect(stopElapsedMs).toBeLessThan(2_500);
      expect(triggerStatus.running).toBe(false);
      expect(supervisor.getStatus().running).toBe(false);
      expect(supervisor.getStatus().lastError).toBeUndefined();
    } finally {
      await supervisor.stop("quit");
    }
  });

  it("surfaces real child speech errors when speech is enabled and resolves dynamic lingerHomeDir getter live", async () => {
    const homeA = makeTempDir("linger-skydive-dynhome-a-");
    const homeB = makeTempDir("linger-skydive-dynhome-b-");
    let currentHome = homeA;

    const platformBinding: Record<string, { pkg: string[]; file: string }> = {
      "darwin-arm64": {
        pkg: ["@livekit", "local-inference-darwin-arm64"],
        file: "local-inference.darwin-arm64.node",
      },
      "darwin-x64": {
        pkg: ["@livekit", "local-inference-darwin-x64"],
        file: "local-inference.darwin-x64.node",
      },
      "win32-x64": {
        pkg: ["@livekit", "local-inference-win32-x64-msvc"],
        file: "local-inference.win32-x64-msvc.node",
      },
      "linux-x64": {
        pkg: ["@livekit", "local-inference-linux-x64-gnu"],
        file: "local-inference.linux-x64-gnu.node",
      },
    };
    const binding = platformBinding[`${process.platform}-${process.arch}`];
    if (binding) {
      const vadDir = path.join(homeB, "models", "node_modules", ...binding.pkg);
      mkdirSync(vadDir, { recursive: true });
      writeFileSync(path.join(vadDir, binding.file), "vad-bin");
    }

    const stateDirB = path.join(homeB, "runtime", "localmodels", "state");
    mkdirSync(path.join(stateDirB, "speech"), { recursive: true });
    writeFileSync(
      path.join(stateDirB, "speech", "runtime.json"),
      JSON.stringify({
        running: true,
        state: "loaded",
        base_url: "http://127.0.0.1:18464",
        active_model: "sensevoice-small",
      }),
      "utf8",
    );

    const bundleDir = makeTempDir("linger-skydive-speecherr-");
    mkdirSync(path.join(bundleDir, "runtime"), { recursive: true });
    const sockPath = path.join(
      os.tmpdir(),
      `sk-serr-${process.pid}-${Math.random().toString(36).slice(2, 8)}.sock`,
    );
    tempDirs.push(sockPath);
    writeFileSync(
      path.join(bundleDir, "runtime", "linger-skydive.mjs"),
      `import fs from "node:fs";
import net from "node:net";
const sockPath = ${JSON.stringify(sockPath)};
const token = "serr-token";
process.stdin.resume();
process.stdin.on("end", () => {
  try { fs.unlinkSync(sockPath); } catch {}
  const server = net.createServer((conn) => {
    conn.setEncoding("utf8");
    let authed = false;
    let buf = "";
    conn.on("data", (chunk) => {
      buf += chunk;
      while (true) {
        const nl = buf.indexOf("\\n");
        if (nl < 0) break;
        const line = buf.slice(0, nl).trim();
        buf = buf.slice(nl + 1);
        if (!line) continue;
        if (!authed) { authed = line === token; continue; }
        const msg = JSON.parse(line);
        if (msg.method === "host.get_status" || msg.method === "host.update_provision") {
          conn.write(JSON.stringify({
            id: msg.id,
            ok: true,
            result: {
              state: "idle",
              companionConnected: true,
              lastError: "local_voice_sidecar_unavailable",
            },
          }) + "\\n");
        } else if (msg.method === "host.shutdown") {
          conn.end(JSON.stringify({ id: msg.id, ok: true, result: {} }) + "\\n", () => {
            server.close(() => process.exit(0));
          });
        } else {
          conn.write(JSON.stringify({ id: msg.id, ok: true, result: {} }) + "\\n");
        }
      }
    });
  });
  server.listen(sockPath, () => {
    process.stdout.write(JSON.stringify({ event: "ready", host_ipc_socket: sockPath, host_ipc_token: token }) + "\\n");
  });
});
`,
      "utf8",
    );

    const bus = new EventBus();
    const supervisor = new SkydiveHostSupervisorModule({
      userData: makeEnabledUserData("linger-skydive-dynhome-ud-"),
      lingerHomeDir: () => currentHome,
      isPackaged: false,
      mainDir: import.meta.dirname,
      bundleDirOverride: bundleDir,
      electronExecPath: process.execPath,
      platform: "win32",
      skipCompanionLaunch: true,
    });
    await supervisor.start({
      bus,
      log: { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
      config: {} as ModuleContext["config"],
      get: (() => {
        throw new Error("unused");
      }) as ModuleContext["get"],
    });
    try {
      const deadline = Date.now() + 5_000;
      while (!supervisor.getStatus().running && Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 25));
      }
      // Under homeA, no STT sidecar is running -> speech.enabled is false ->
      // v0.3.1 standby voice code local_voice_sidecar_unavailable is suppressed.
      expect(supervisor.getStatus().speechReady).toBe(false);
      expect(supervisor.getStatus().sileroVadReady).toBe(false);
      expect(supervisor.getStatus().lastError).toBeUndefined();

      // Switch lingerHomeDir dynamically to homeB (simulating custom Setup home)
      // and emit local-server.changed: Silero VAD + STT sidecar are now active,
      // and local_voice_sidecar_unavailable MUST be surfaced (no tautology).
      currentHome = homeB;
      bus.emit("local-server.changed");
      await supervisor.refreshStatus();
      expect(supervisor.getStatus().speechReady).toBe(true);
      if (binding) {
        expect(supervisor.getStatus().sileroVadReady).toBe(true);
      }
      expect(supervisor.getStatus().lastError).toBe(
        "local_voice_sidecar_unavailable",
      );
    } finally {
      await supervisor.stop("quit");
    }
  });

  it("keeps SkydiveHostIpcClient.connected false mid-connect, decodes split multi-byte UTF-8 RPC chunks intact, normalizes IPv6 loopback URLs, and honors stopped speech runtime.json without run-dir fallback", async () => {
    // 1. Closing IPC client before connect completes must report connected=false mid-connect and reject promptly.
    const client = new SkydiveHostIpcClient({
      onEvent: () => {},
      onSocketError: () => {},
    });
    const pendingConnect = client.connect(
      path.join(
        os.tmpdir(),
        `sk-nonexistent-${process.pid}-${Date.now()}.sock`,
      ),
      "tok",
    );
    expect(client.connected).toBe(false);
    client.close();
    await expect(pendingConnect).rejects.toThrow(/closed|ENOENT/i);

    // 2. Multi-byte UTF-8 JSON line split mid-character across socket chunks must decode without U+FFFD.
    const utf8Sock =
      process.platform === "win32"
        ? `\\\\.\\pipe\\sk-utf8-${process.pid}-${Date.now()}`
        : path.join(
            os.tmpdir(),
            `sk-utf8-${process.pid}-${Math.random().toString(36).slice(2, 8)}.sock`,
          );
    if (process.platform !== "win32") tempDirs.push(utf8Sock);
    const expectedText = "\u4f60\u597d\u4e16\u754c";
    const utf8Server = createServer((conn) => {
      let authed = false;
      let ibuf = "";
      conn.setEncoding("utf8");
      conn.on("data", (chunk: string) => {
        ibuf += chunk;
        while (true) {
          const nl = ibuf.indexOf("\n");
          if (nl < 0) break;
          const line = ibuf.slice(0, nl).trim();
          ibuf = ibuf.slice(nl + 1);
          if (!line) continue;
          if (!authed) {
            authed = line === "utf8-tok";
            continue;
          }
          const msg = JSON.parse(line) as { id: string };
          const payloadBuf = Buffer.from(
            `${JSON.stringify({ id: msg.id, ok: true, result: { greeting: expectedText } })}\n`,
            "utf8",
          );
          // Split right inside the first 3-byte UTF-8 character (0xe4 0xbd 0xa0).
          const splitIndex = payloadBuf.indexOf(0xe4) + 1;
          conn.write(payloadBuf.subarray(0, splitIndex));
          setTimeout(() => {
            conn.write(payloadBuf.subarray(splitIndex));
          }, 10);
        }
      });
    });
    await new Promise<void>((resolve) => utf8Server.listen(utf8Sock, resolve));
    const utf8Client = new SkydiveHostIpcClient({
      onEvent: () => {},
      onSocketError: () => {},
    });
    try {
      await utf8Client.connect(utf8Sock, "utf8-tok");
      expect(utf8Client.connected).toBe(true);
      const res = (await utf8Client.callRpc("echo", {})) as {
        greeting: string;
      };
      expect(res.greeting).toBe(expectedText);
      expect(res.greeting).not.toContain("\uFFFD");
    } finally {
      utf8Client.close();
      await new Promise<void>((resolve) => utf8Server.close(() => resolve()));
    }

    // 3. IPv6 loopback URLs must normalize cleanly.
    expect(normalizeLoopbackV1Url("http://[::1]:11435")).toBe(
      "http://[::1]:11435/v1",
    );
    expect(normalizeLoopbackV1Url("http://127.0.0.1:11435/v1")).toBe(
      "http://127.0.0.1:11435/v1",
    );
    expect(normalizeLoopbackV1Url("http://192.168.1.5:11435")).toBeUndefined();

    // 4. Stopped speech/runtime.json without runtime-index.json must not fall through to stale run/*.json.
    const home = makeTempDir("linger-skydive-stopped-rt-");
    const stateDir = path.join(home, "runtime", "localmodels", "state");
    mkdirSync(path.join(stateDir, "speech", "run"), { recursive: true });
    writeFileSync(
      path.join(stateDir, "speech", "runtime.json"),
      JSON.stringify({ running: false, state: "stopped" }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "speech", "run", "stale.json"),
      JSON.stringify({ base_url: "http://127.0.0.1:18464", model: "stale" }),
      "utf8",
    );
    const inv = discoverLocalModelsInventory({
      lingerHomeDir: home,
      localmodelsStateDir: stateDir,
    });
    expect(inv.stt).toBeUndefined();
    expect(inv.configuredVoice.sttRunning).toBe(false);
  });

  it("serializes rapid setEnabled(false) -> setEnabled(true) toggles and makes openTrigger() a no-op after stop()", async () => {
    const bundleDir = makeTempDir("linger-skydive-toggle-");
    mkdirSync(path.join(bundleDir, "runtime"), { recursive: true });
    const sockPath = path.join(
      os.tmpdir(),
      `sk-tog-${process.pid}-${Math.random().toString(36).slice(2, 8)}.sock`,
    );
    tempDirs.push(sockPath);
    writeFileSync(
      path.join(bundleDir, "runtime", "linger-skydive.mjs"),
      `import fs from "node:fs";
import net from "node:net";
const sockPath = ${JSON.stringify(sockPath)};
const token = "tog-token";
process.stdin.resume();
process.stdin.on("end", () => {
  try { fs.unlinkSync(sockPath); } catch {}
  const server = net.createServer((conn) => {
    conn.setEncoding("utf8");
    let authed = false;
    let buf = "";
    conn.on("data", (chunk) => {
      buf += chunk;
      while (true) {
        const nl = buf.indexOf("\\n");
        if (nl < 0) break;
        const line = buf.slice(0, nl).trim();
        buf = buf.slice(nl + 1);
        if (!line) continue;
        if (!authed) { authed = line === token; continue; }
        const msg = JSON.parse(line);
        if (msg.method === "host.get_status" || msg.method === "host.update_provision") {
          conn.write(JSON.stringify({ id: msg.id, ok: true, result: { state: "idle", companionConnected: true } }) + "\\n");
        } else if (msg.method === "host.shutdown") {
          setTimeout(() => {
            conn.end(JSON.stringify({ id: msg.id, ok: true, result: {} }) + "\\n", () => {
              server.close(() => process.exit(0));
            });
          }, 80);
        } else {
          conn.write(JSON.stringify({ id: msg.id, ok: true, result: {} }) + "\\n");
        }
      }
    });
  });
  server.listen(sockPath, () => {
    process.stdout.write(JSON.stringify({ event: "ready", host_ipc_socket: sockPath, host_ipc_token: token }) + "\\n");
  });
});
`,
      "utf8",
    );

    const log = { info: vi.fn(), warn: vi.fn(), error: vi.fn() };
    const supervisor = new SkydiveHostSupervisorModule({
      userData: makeEnabledUserData("linger-skydive-tog-ud-"),
      lingerHomeDir: makeTempDir("linger-skydive-tog-home-"),
      isPackaged: false,
      mainDir: import.meta.dirname,
      bundleDirOverride: bundleDir,
      electronExecPath: process.execPath,
      platform: "darwin",
      skipCompanionLaunch: true,
    });
    await supervisor.start({
      bus: new EventBus(),
      log,
      config: {} as ModuleContext["config"],
      get: (() => {
        throw new Error("unused");
      }) as ModuleContext["get"],
    });
    try {
      const deadline = Date.now() + 5_000;
      while (!supervisor.getStatus().running && Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 25));
      }
      expect(supervisor.getStatus().running).toBe(true);

      // Fire disable then immediately re-enable while child1 is still exiting.
      const pOff = supervisor.setEnabled(false);
      const pOn = supervisor.setEnabled(true);
      await Promise.all([pOff, pOn]);
      expect(supervisor.getStatus().enabled).toBe(true);
      expect(supervisor.getStatus().running).toBe(true);
      expect(supervisor.getStatus().lastError).toBeUndefined();
    } finally {
      await supervisor.stop("quit");
    }

    // openTrigger() after stop() must be a clean no-op without starting a child.
    const afterStop = await supervisor.openTrigger();
    expect(afterStop.running).toBe(false);
    expect(afterStop.lastError).toBeUndefined();
  });

  it("blocks openTrigger() without spawning child when neither BYOK nor local vision is configured, and distinguishes installed-but-unloaded local vision", async () => {
    const bundleDir = makeTempDir("linger-skydive-nomodel-bundle-");
    mkdirSync(path.join(bundleDir, "runtime"), { recursive: true });
    const spawnMarker = path.join(bundleDir, "spawned.marker");
    writeFileSync(
      path.join(bundleDir, "runtime", "linger-skydive.mjs"),
      `import { writeFileSync } from "node:fs"; writeFileSync(${JSON.stringify(spawnMarker)}, "1");`,
      "utf8",
    );

    // Case 1: Neither BYOK nor local vision model exists.
    const bus1 = new EventBus();
    const busEvents1: Array<{ localVisionInstalled: boolean }> = [];
    bus1.on("skydive.model_required", (ev) => busEvents1.push(ev));
    const onModelNotConfigured1 = vi.fn();
    const supervisor1 = new SkydiveHostSupervisorModule({
      userData: makeTempDir("linger-skydive-nomodel-ud1-"),
      lingerHomeDir: makeTempDir("linger-skydive-nomodel-home1-"),
      isPackaged: false,
      mainDir: import.meta.dirname,
      bundleDirOverride: bundleDir,
      electronExecPath: process.execPath,
      platform: "darwin",
      skipCompanionLaunch: true,
      onModelNotConfigured: onModelNotConfigured1,
    });
    await supervisor1.start({
      bus: bus1,
      log: { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
      config: {} as ModuleContext["config"],
      get: (() => {
        throw new Error("unused");
      }) as ModuleContext["get"],
    });
    try {
      const status1 = await supervisor1.openTrigger();
      expect(status1.modelStatus).toBe("MODEL_NOT_CONFIGURED");
      expect(status1.enabled).toBe(false);
      expect(status1.running).toBe(false);
      expect(existsSync(spawnMarker)).toBe(false);
      expect(busEvents1).toEqual([{ localVisionInstalled: false }]);
      expect(onModelNotConfigured1).toHaveBeenCalledTimes(1);
      expect(onModelNotConfigured1).toHaveBeenCalledWith({
        localVisionInstalled: false,
      });
    } finally {
      await supervisor1.stop("quit");
    }

    // Case 2: A local vision model is installed (in runtime-index) but not loaded.
    const home2 = makeTempDir("linger-skydive-nomodel-home2-");
    const stateDir2 = path.join(home2, "runtime", "localmodels", "state");
    mkdirSync(stateDir2, { recursive: true });
    writeFileSync(
      path.join(stateDir2, "runtime-index.json"),
      JSON.stringify({
        models: [
          {
            id: "qwen4-local-unloaded",
            base_url: "http://127.0.0.1:11435",
            supports_vision: true,
            state: "stopped",
          },
        ],
      }),
      "utf8",
    );
    const bus2 = new EventBus();
    const busEvents2: Array<{ localVisionInstalled: boolean }> = [];
    bus2.on("skydive.model_required", (ev) => busEvents2.push(ev));
    const onModelNotConfigured2 = vi.fn();
    const supervisor2 = new SkydiveHostSupervisorModule({
      userData: makeTempDir("linger-skydive-nomodel-ud2-"),
      lingerHomeDir: home2,
      isPackaged: false,
      mainDir: import.meta.dirname,
      bundleDirOverride: bundleDir,
      electronExecPath: process.execPath,
      platform: "darwin",
      skipCompanionLaunch: true,
      onModelNotConfigured: onModelNotConfigured2,
    });
    await supervisor2.start({
      bus: bus2,
      log: { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
      config: {} as ModuleContext["config"],
      get: (() => {
        throw new Error("unused");
      }) as ModuleContext["get"],
    });
    try {
      const status2 = await supervisor2.openTrigger();
      expect(status2.modelStatus).toBe("MODEL_NOT_CONFIGURED");
      expect(status2.localVisionAvailable).toBe(true);
      expect(status2.running).toBe(false);
      expect(existsSync(spawnMarker)).toBe(false);
      expect(busEvents2).toEqual([{ localVisionInstalled: true }]);
      expect(onModelNotConfigured2).toHaveBeenCalledTimes(1);
      expect(onModelNotConfigured2).toHaveBeenCalledWith({
        localVisionInstalled: true,
      });
    } finally {
      await supervisor2.stop("quit");
    }
  });

  it("auto-hides native capsule and debounces onModelNotConfigured when running child becomes visible without a configured model", async () => {
    const bundleDir = makeTempDir("linger-skydive-autohide-bundle-");
    mkdirSync(path.join(bundleDir, "runtime"), { recursive: true });
    const sockPath =
      process.platform === "win32"
        ? `\\\\.\\pipe\\sk-ah-${process.pid}-${Math.random().toString(36).slice(2, 8)}`
        : path.join(
            os.tmpdir(),
            `sk-ah-${process.pid}-${Math.random().toString(36).slice(2, 8)}.sock`,
          );
    const rpcsFile = path.join(bundleDir, "rpcs.json");
    if (process.platform !== "win32") tempDirs.push(sockPath);

    writeFileSync(
      path.join(bundleDir, "runtime", "linger-skydive.mjs"),
      `import fs from "node:fs";
import net from "node:net";
const sockPath = ${JSON.stringify(sockPath)};
const rpcsFile = ${JSON.stringify(rpcsFile)};
const token = "ah-token";
const rpcs = [];
const save = () => {
  const tmp = rpcsFile + ".tmp";
  fs.writeFileSync(tmp, JSON.stringify(rpcs));
  fs.renameSync(tmp, rpcsFile);
};
save();
process.stdin.resume();
process.stdin.on("end", () => {
  try { fs.unlinkSync(sockPath); } catch {}
  const server = net.createServer((conn) => {
    conn.setEncoding("utf8");
    let authed = false;
    let buf = "";
    conn.on("data", (chunk) => {
      buf += chunk;
      while (true) {
        const nl = buf.indexOf("\\n");
        if (nl < 0) break;
        const line = buf.slice(0, nl).trim();
        buf = buf.slice(nl + 1);
        if (!line) continue;
        if (!authed) { authed = line === token; continue; }
        const msg = JSON.parse(line);
        rpcs.push(msg.method);
        save();
        if (msg.method === "host.get_status") {
          conn.write(JSON.stringify({ id: msg.id, ok: true, result: { state: "idle", companionConnected: true } }) + "\\n");
          setTimeout(() => {
            conn.write(JSON.stringify({ event: "event.status_changed", data: { state: "visible", companionConnected: true } }) + "\\n");
            conn.write(JSON.stringify({ event: "event.status_changed", data: { state: "visible", companionConnected: true } }) + "\\n");
          }, 40);
        } else if (msg.method === "session.hide") {
          conn.write(JSON.stringify({ id: msg.id, ok: true, result: { state: "idle", companionConnected: true } }) + "\\n");
        } else if (msg.method === "host.shutdown") {
          conn.end(JSON.stringify({ id: msg.id, ok: true, result: {} }) + "\\n", () => {
            server.close(() => process.exit(0));
          });
        } else {
          conn.write(JSON.stringify({ id: msg.id, ok: true, result: { state: "idle", companionConnected: true } }) + "\\n");
        }
      }
    });
  });
  server.listen(sockPath, () => {
    process.stdout.write(JSON.stringify({ event: "ready", host_ipc_socket: sockPath, host_ipc_token: token }) + "\\n");
  });
});
`,
      "utf8",
    );

    const bus = new EventBus();
    const busEvents: Array<{ localVisionInstalled: boolean }> = [];
    bus.on("skydive.model_required", (ev) => busEvents.push(ev));
    const onModelNotConfigured = vi.fn();

    const supervisor = new SkydiveHostSupervisorModule({
      userData: makeEnabledUserData("linger-skydive-autohide-ud-"),
      lingerHomeDir: makeTempDir("linger-skydive-autohide-home-"),
      isPackaged: false,
      mainDir: import.meta.dirname,
      bundleDirOverride: bundleDir,
      electronExecPath: process.execPath,
      platform: "darwin",
      skipCompanionLaunch: true,
      onModelNotConfigured,
    });
    await supervisor.start({
      bus,
      log: { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
      config: {} as ModuleContext["config"],
      get: (() => {
        throw new Error("unused");
      }) as ModuleContext["get"],
    });
    try {
      const deadline = Date.now() + 5_000;
      let seen: string[] = [];
      while (Date.now() < deadline) {
        if (existsSync(rpcsFile)) {
          try {
            seen = JSON.parse(readFileSync(rpcsFile, "utf8")) as string[];
          } catch {
            // Retry if observed mid-update.
          }
          if (
            seen.includes("session.hide") &&
            supervisor.getStatus().state === "idle"
          ) {
            break;
          }
        }
        await new Promise((r) => setTimeout(r, 25));
      }
      expect(seen).toContain("session.hide");
      expect(onModelNotConfigured).toHaveBeenCalledTimes(1);
      expect(onModelNotConfigured).toHaveBeenCalledWith({
        localVisionInstalled: false,
      });
      expect(busEvents).toEqual([{ localVisionInstalled: false }]);
      expect(supervisor.getStatus().state).toBe("idle");
    } finally {
      await supervisor.stop("quit");
    }
  });

  it("uses bundled Node for native modules and falls back to Electron", async () => {
    const dir = makeTempDir("linger-skydive-nodeexec-");
    const entryPath = path.join(dir, "cli.mjs");
    writeFileSync(
      entryPath,
      `process.stdout.write(JSON.stringify({ execPath: process.execPath, envFlag: process.env.ELECTRON_RUN_AS_NODE ?? null }) + "\\n");\n`,
      "utf8",
    );
    const run = async (nodeExecPath: string, electronExecPath?: string) => {
      const child = spawnSkydiveChild({
        paths: { bundleDir: dir, runtimeEntry: entryPath },
        skipCompanionLaunch: true,
        nodeExecPath,
        electronExecPath,
        log: undefined,
        onExit: () => {},
      });
      let output = "";
      for await (const chunk of child.stdout!.setEncoding("utf8"))
        output += String(chunk);
      return (JSON.parse(output) as { envFlag: string | null }).envFlag;
    };
    vi.stubEnv("ELECTRON_RUN_AS_NODE", "1");
    try {
      expect(await run(process.execPath)).toBeNull();
      expect(await run(path.join(dir, "missing"))).toBe("1");
      expect(await run(process.execPath, process.execPath)).toBe("1");
    } finally {
      vi.unstubAllEnvs();
    }
  });

  it("supports decoupled Skydive BYOK override, rejects unsafe endpoints, writes private prefs, and gates TTS on active speech for pinned v0.3.6", async () => {
    const home = makeTempDir("linger-skydive-byok-tts-");
    const stateDir = path.join(home, "runtime", "localmodels", "state");
    mkdirSync(path.join(stateDir, "speech", "models"), { recursive: true });
    mkdirSync(path.join(stateDir, "tts", "models"), { recursive: true });
    const byokPath = path.join(stateDir, "byok.json");
    const originalByokJson = JSON.stringify({
      protocol: "openai-chat",
      base_url: "https://api.example.com",
      path: "/v1",
      api_key: "models-secret-key",
      model_id: "models-default-vlm",
    });
    writeFileSync(byokPath, originalByokJson, "utf8");
    writeFileSync(
      path.join(stateDir, "tts", "runtime.json"),
      JSON.stringify({
        running: true,
        state: "loaded",
        base_url: "http://127.0.0.1:18102",
        active_model: "kokoro-v1.0-int8",
        default_voice: "zm_yunxi",
      }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "tts", "models", "kokoro-v1.0-int8.json"),
      JSON.stringify({ id: "kokoro-v1.0-int8", state: "loaded" }),
      "utf8",
    );

    const { applyPreferencesPatch, DEFAULT_PREFS, saveHostPrefs } =
      await import("./skydive/prefs.js");
    const { discoverByok, normalizeByokEndpoint } =
      await import("./skydive/vision-discovery.js");
    const { toConfiguredModelSummary } =
      await import("./skydive-model-provisioner.js");

    // 1. Default inherits Models BYOK; on pinned v0.3.6 without active STT, speech.tts is gated off
    const withoutStt = resolveSkydiveProvision({
      lingerHomeDir: home,
      storageDir: path.join(home, "skydive"),
      modelSourcePreference: "byok",
      speechEnabled: true,
      mode: "drive",
      launcherShortcut: "Command+Shift+Space",
    });
    expect(withoutStt.payload.visionModel?.model).toBe("models-default-vlm");
    expect(withoutStt.payload.visionModel?.apiKey).toBe("models-secret-key");
    expect(withoutStt.inventory.modelsByokConfigured).toBe(true);
    const inheritedSummary = toConfiguredModelSummary(
      withoutStt.inventory.byok!,
    );
    expect(inheritedSummary.isOverride).toBe(false);
    expect(inheritedSummary.apiKeySaved).toBe(true);
    expect("apiKey" in inheritedSummary).toBe(false);
    expect(withoutStt.payload.speech.enabled).toBe(false);
    expect(withoutStt.payload.speech.tts).toBeUndefined();
    expect(withoutStt.inventory.configuredVoice.installedTtsModels).toEqual([
      "kokoro-v1.0-int8",
    ]);

    // Once local STT is running, speech.tts is provisioned by default
    writeFileSync(
      path.join(stateDir, "speech", "runtime.json"),
      JSON.stringify({
        running: true,
        state: "loaded",
        base_url: "http://127.0.0.1:18101",
        active_model: "sensevoice-small",
      }),
      "utf8",
    );
    writeFileSync(
      path.join(stateDir, "speech", "models", "sensevoice-small.json"),
      JSON.stringify({ id: "sensevoice-small", state: "loaded" }),
      "utf8",
    );
    const withStt = resolveSkydiveProvision({
      lingerHomeDir: home,
      storageDir: path.join(home, "skydive"),
      modelSourcePreference: "byok",
      speechEnabled: true,
      mode: "drive",
      launcherShortcut: "Command+Shift+Space",
    });
    expect(withStt.payload.speech.enabled).toBe(true);
    expect(withStt.payload.speech.tts?.baseUrl).toBe(
      "http://127.0.0.1:18102/v1",
    );
    expect(withStt.payload.speech.tts?.model).toBe("kokoro-v1.0-int8");
    expect(withStt.payload.speech.tts?.voice).toBe("zm_yunxi");
    expect(withStt.inventory.configuredVoice.installedSttModels).toEqual([
      "sensevoice-small",
    ]);

    // 2. Same-origin Skydive BYOK override reuses Models' key without modifying byok.json
    const prefs = { ...DEFAULT_PREFS, launcherShortcut: "Command+Shift+Space" };
    applyPreferencesPatch(
      prefs,
      {
        byokOverride: {
          baseUrl: "https://api.example.com/v1/responses",
          model: "skydive-fast-vlm",
          reuseSavedKey: true,
        },
        spokenRepliesEnabled: false,
      },
      { inheritedByok: discoverByok(stateDir) },
    );
    expect(readFileSync(byokPath, "utf8")).toBe(originalByokJson);

    const sameOriginRes = resolveSkydiveProvision({
      lingerHomeDir: home,
      storageDir: path.join(home, "skydive"),
      modelSourcePreference: "byok",
      byokOverride: prefs.byokOverride,
      speechEnabled: true,
      spokenRepliesEnabled: prefs.spokenRepliesEnabled,
      mode: "drive",
      launcherShortcut: "Command+Shift+Space",
    });
    expect(sameOriginRes.payload.visionModel?.model).toBe("skydive-fast-vlm");
    expect(sameOriginRes.payload.visionModel?.protocol).toBe(
      "openai-responses",
    );
    expect(sameOriginRes.payload.visionModel?.apiKey).toBe("models-secret-key");
    expect(
      toConfiguredModelSummary(sameOriginRes.inventory.byok!).isOverride,
    ).toBe(true);
    // Explicit spokenRepliesEnabled=false suppresses TTS while keeping STT active
    expect(sameOriginRes.payload.speech.enabled).toBe(true);
    expect(sameOriginRes.payload.speech.tts).toBeUndefined();

    // 3. Cross-origin Skydive BYOK override with reuseSavedKey=true MUST NOT leak Models' key
    applyPreferencesPatch(
      prefs,
      {
        byokOverride: {
          baseUrl: "https://other-provider.example.org/v1",
          model: "other-vlm",
          reuseSavedKey: true,
        },
      },
      { inheritedByok: discoverByok(stateDir) },
    );
    const crossOriginRes = resolveSkydiveProvision({
      lingerHomeDir: home,
      storageDir: path.join(home, "skydive"),
      modelSourcePreference: "byok",
      byokOverride: prefs.byokOverride,
      speechEnabled: true,
      mode: "drive",
      launcherShortcut: "Command+Shift+Space",
    });
    expect(crossOriginRes.payload.visionModel?.baseUrl).toBe(
      "https://other-provider.example.org/v1",
    );
    expect(crossOriginRes.payload.visionModel?.apiKey).toBeUndefined();

    // 4. Clearing override (byokOverride: null) reverts cleanly to Models BYOK
    applyPreferencesPatch(prefs, { byokOverride: null });
    expect(prefs.byokOverride).toBeUndefined();

    // 5. Rejects query strings, fragments, protocol-relative paths, and dot-segments
    expect(() =>
      applyPreferencesPatch(prefs, {
        byokOverride: {
          baseUrl: "https://api.example.com/v1?api-version=2025",
          model: "gpt-5.4",
        },
      }),
    ).toThrow("Invalid BYOK API URL");
    expect(() =>
      applyPreferencesPatch(prefs, {
        byokOverride: {
          baseUrl: "https://api.example.com/v1#frag",
          model: "gpt-5.4",
        },
      }),
    ).toThrow("Invalid BYOK API URL");
    expect(() =>
      applyPreferencesPatch(prefs, {
        byokOverride: {
          baseUrl: "https://api.example.com/v1/../secret",
          model: "gpt-5.4",
        },
      }),
    ).toThrow("Invalid BYOK API URL");
    expect(
      normalizeByokEndpoint("//attacker.example/v1/chat", "openai-chat"),
    ).toBe("/chat/completions");
    expect(normalizeByokEndpoint("/v1/../secret", "openai-chat")).toBe(
      "/chat/completions",
    );
    expect(normalizeByokEndpoint("/custom/chat", "openai-chat")).toBe(
      "/custom/chat",
    );

    // 6. shapeSkydiveStatus keeps spokenRepliesEnabled tied to user preference while
    //    local TTS is installed-but-idle (so UI shows Standby + Load instead of snapping Off)
    const { shapeSkydiveStatus } = await import("./skydive/status-shaper.js");
    writeFileSync(
      path.join(stateDir, "tts", "runtime.json"),
      JSON.stringify({
        running: false,
        state: "idle",
        active_model: "kokoro-v1.0-int8",
      }),
      "utf8",
    );
    const idleTtsPrefs = {
      ...DEFAULT_PREFS,
      enabled: true,
      speechEnabled: true,
      launcherShortcut: "Command+Shift+Space",
    };
    const idleTtsResolved = resolveSkydiveProvision({
      lingerHomeDir: home,
      storageDir: path.join(home, "skydive"),
      modelSourcePreference: "byok",
      speechEnabled: idleTtsPrefs.speechEnabled,
      mode: "drive",
      launcherShortcut: idleTtsPrefs.launcherShortcut,
    });
    expect(idleTtsResolved.payload.speech.enabled).toBe(true);
    expect(idleTtsResolved.payload.speech.tts).toBeUndefined();
    const idleTtsStatus = shapeSkydiveStatus({
      available: true,
      running: true,
      platform: "darwin",
      defaultLauncherShortcut: "Command+Shift+Space",
      prefs: idleTtsPrefs,
      resolved: idleTtsResolved,
      child: undefined,
      bundleSource: "shell",
      bundleVersion: "0.3.6",
      hostLastError: undefined,
    });
    expect(idleTtsStatus.speechReady).toBe(true);
    expect(idleTtsStatus.spokenRepliesEnabled).toBe(true);
    expect(idleTtsStatus.configuredVoice?.ttsInstalled).toBe(true);
    expect(idleTtsStatus.configuredVoice?.ttsRunning).toBe(false);

    const offTtsStatus = shapeSkydiveStatus({
      available: true,
      running: true,
      platform: "darwin",
      defaultLauncherShortcut: "Command+Shift+Space",
      prefs: { ...idleTtsPrefs, spokenRepliesEnabled: false },
      resolved: idleTtsResolved,
      child: undefined,
      bundleSource: "shell",
      bundleVersion: "0.3.6",
      hostLastError: undefined,
    });
    expect(offTtsStatus.spokenRepliesEnabled).toBe(false);

    // 7. saveHostPrefs writes atomically with owner-only permissions even over an existing file
    const prefsFile = path.join(home, "skydive-host-prefs.json");
    writeFileSync(prefsFile, "{}\n", { mode: 0o644 });
    await saveHostPrefs(prefsFile, prefs);
    if (process.platform !== "win32") {
      const { statSync } = await import("node:fs");
      expect(statSync(prefsFile).mode & 0o077).toBe(0);
    }
  });
});
