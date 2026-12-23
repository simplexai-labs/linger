import { mkdtempSync, rmSync } from "node:fs";
import os from "node:os";
import path from "node:path";

import { createSkydiveSettingsState } from "@open-skydive/core";
import { describe, expect, it } from "vitest";

import {
  EpisodicTimelineVault,
  GeminiLiveVoiceProvider,
  LiveLedger,
  LiveLoop,
  LiveSkydiveHost,
  getSkydiveFullDuplexCapabilities,
  resolveDesktopTargetOs,
  resolveSkydiveExecutablePath,
} from "./skydive.js";
import {
  SkydiveModelBridge,
  SkydiveSecretStore,
} from "./skydive-model-bridge.js";

function createInMemoryCipher() {
  return {
    isEncryptionAvailable: () => true,
    encryptString: (s: string) => Buffer.from(s, "utf8"),
    decryptString: (b: Buffer) => b.toString("utf8"),
  };
}

describe("Linger Desktop full-duplex Skydive capabilities (macOS & Windows)", () => {
  it("resolves macOS and Windows desktop targets only", () => {
    expect(resolveDesktopTargetOs("darwin")).toBe("macos");
    expect(resolveDesktopTargetOs("win32")).toBe("windows");
    expect(resolveDesktopTargetOs("linux")).toBeUndefined();
    expect(resolveDesktopTargetOs("android")).toBeUndefined();
  });

  it("resolves packaged and dev Skydive helper paths on both macOS and Windows", () => {
    const winPackaged = resolveSkydiveExecutablePath({
      isPackaged: true,
      resourcesPath: "C:\\Program Files\\Linger\\resources",
      mainDir: "C:\\Program Files\\Linger\\resources\\app\\dist\\main",
      platform: "win32",
      arch: "x64",
    });
    expect(winPackaged).toContain("skydive-helper.exe");

    const macPackaged = resolveSkydiveExecutablePath({
      isPackaged: true,
      resourcesPath: "/Applications/Linger.app/Contents/Resources",
      mainDir: "/Applications/Linger.app/Contents/Resources/app/dist/main",
      platform: "darwin",
      arch: "arm64",
    });
    expect(macPackaged).toContain("LingerSkydive.app");
  });

  it("resolves Gemini Live, OpenAI GPT-Live, and auto-cascade cloud realtime voice configs", async () => {
    const dir = mkdtempSync(path.join(os.tmpdir(), "skydive-voice-providers-"));
    try {
      const store = new SkydiveSecretStore(
        path.join(dir, "secrets.enc"),
        createInMemoryCipher(),
      );
      const bridge = new SkydiveModelBridge({
        secretStore: store,
        home: () => dir,
        platform: "darwin",
        arch: "arm64",
      });

      // Explicit gemini without key reports gemini_missing_api_key
      const missingGemini = bridge.resolveVoiceConfig(
        createSkydiveSettingsState({ voiceMode: "xai-live" }),
        { cloudProvider: "gemini" },
      );
      expect(missingGemini.configError).toBe("gemini_missing_api_key");

      // Saving Gemini key satisfies both explicit gemini and auto-cascade
      store.setSecret("gemini", "AIza-gemini-voice-key");
      const explicitGemini = bridge.resolveVoiceConfig(
        createSkydiveSettingsState({ voiceMode: "xai-live" }),
        { cloudProvider: "gemini" },
      );
      expect(explicitGemini.configError).toBeUndefined();
      expect(explicitGemini.realtimeConfig?.provider).toBe("gemini");
      expect(explicitGemini.realtimeConfig?.apiKey).toBe(
        "AIza-gemini-voice-key",
      );

      const autoCascadeGemini = bridge.resolveVoiceConfig(
        createSkydiveSettingsState({ voiceMode: "xai-live" }),
      );
      expect(autoCascadeGemini.realtimeConfig?.provider).toBe("gemini");

      // Safe no-op when no local speech model is installed
      expect(await bridge.ensureLocalSpeechSidecarRunning(1000)).toBe(false);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it("reports provider-aware full-duplex capabilities for local and cloud endpoints", () => {
    const localMac = getSkydiveFullDuplexCapabilities({
      platform: "darwin",
      provider: "openai-compatible",
      baseUrl: "http://127.0.0.1:8000/v1",
    });
    expect(localMac).toBeDefined();
    expect(localMac?.targetOs).toBe("macos");
    expect(localMac?.providerProfile.key).toBe("local-vllm");
    expect(localMac?.supportsDualGear).toBe(true);
    expect(localMac?.supportsEncryptedEpisodicTimeline).toBe(true);
    expect(localMac?.supportsGeminiLive).toBe(true);
    expect(localMac?.supportsSpeculativePartial).toBe(true);
    expect(localMac?.supportsProactiveWatch).toBe(true);
    expect(localMac?.systemPromptChars).toBeGreaterThan(200);

    const lanGpuMac = getSkydiveFullDuplexCapabilities({
      platform: "darwin",
      provider: "openai-compatible",
      baseUrl: "http://192.168.10.118:3425/v1",
    });
    expect(lanGpuMac?.providerProfile.key).toBe("local-vllm");
    expect(lanGpuMac?.providerProfile.supportsDualTemplatePrefill).toBe(true);
    expect(lanGpuMac?.providerProfile.maxInlineFrames).toBe(16);
    expect(lanGpuMac?.supportsProactiveWatch).toBe(true);

    const cloudWin = getSkydiveFullDuplexCapabilities({
      platform: "win32",
      provider: "openai",
      baseUrl: "https://api.openai.com/v1",
    });
    expect(cloudWin).toBeDefined();
    expect(cloudWin?.targetOs).toBe("windows");
    expect(cloudWin?.supportsProactiveWatch).toBe(false);
    expect(cloudWin?.providerProfile.pruneImagesAfterTask).toBe(true);
  });

  it("exports core clean-room classes for Electron main bundle retention", () => {
    expect(typeof LiveSkydiveHost).toBe("function");
    expect(typeof LiveLoop).toBe("function");
    expect(typeof LiveLedger).toBe("function");
    expect(typeof EpisodicTimelineVault).toBe("function");
    expect(typeof GeminiLiveVoiceProvider).toBe("function");
  });
});
