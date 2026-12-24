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

vi.mock("electron", () => ({
  globalShortcut: {
    register: () => true,
    unregister: () => {},
  },
  shell: {
    openExternal: async () => {},
  },
}));

import { EventBus, type ModuleContext } from "./modules.js";
import {
  discoverLocalModelsInventory,
  resolveSkydiveProvision,
} from "./skydive-model-provisioner.js";
import {
  resolveSkydiveBundlePaths,
  SkydiveHostSupervisorModule,
} from "./skydive-host-supervisor.js";

const tempDirs: string[] = [];

function makeTempDir(prefix: string): string {
  const dir = mkdtempSync(path.join(os.tmpdir(), prefix));
  tempDirs.push(dir);
  return dir;
}

afterEach(() => {
  while (tempDirs.length > 0) {
    rmSync(tempDirs.pop()!, { recursive: true, force: true });
  }
});

describe("skydive thin-host model provisioner", () => {
  it("prefers BYOK over local downloaded vision model in auto mode and sets idleCaptureHibernateMs to 0", () => {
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
    expect(autoRes.payload.preferences.idleCaptureHibernateMs).toBe(0);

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
      "/Applications/Linger.app/Contents/Resources/skydive/runtime/open-skydive.mjs",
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

  it("spawns standalone open-skydive.mjs with --provision-stdin --host-ipc and hot-updates preferences", async () => {
    const stagedBundle = path.resolve(
      import.meta.dirname,
      "../../dist/skydive/darwin-arm64",
    );
    if (!existsSync(path.join(stagedBundle, "runtime", "open-skydive.mjs"))) {
      return;
    }

    const userData = makeTempDir("linger-skydive-userdata-");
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
      // Use linux platform so the test exercises the real open-skydive.mjs child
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
});
