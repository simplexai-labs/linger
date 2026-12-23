import { describe, expect, it } from "vitest";

import {
  EpisodicTimelineVault,
  FullDuplexSessionOrchestrator,
  GeminiLiveVoiceProvider,
  PrefixLedger,
  getSkydiveFullDuplexCapabilities,
  resolveDesktopTargetOs,
} from "./skydive.js";

describe("Linger Desktop full-duplex Skydive capabilities (macOS & Windows)", () => {
  it("resolves macOS and Windows desktop targets only", () => {
    expect(resolveDesktopTargetOs("darwin")).toBe("macos");
    expect(resolveDesktopTargetOs("win32")).toBe("windows");
    expect(resolveDesktopTargetOs("linux")).toBeUndefined();
    expect(resolveDesktopTargetOs("android")).toBeUndefined();
  });

  it("reports provider-aware full-duplex capabilities for local and cloud endpoints", () => {
    const localMac = getSkydiveFullDuplexCapabilities({
      platform: "darwin",
      provider: "openai-compatible",
      baseUrl: "http://127.0.0.1:8000/v1",
    });
    expect(localMac).toBeDefined();
    expect(localMac?.targetOs).toBe("macos");
    expect(localMac?.supportsDualGear).toBe(true);
    expect(localMac?.supportsEncryptedEpisodicTimeline).toBe(true);
    expect(localMac?.supportsGeminiLive).toBe(true);
    expect(localMac?.supportsSpeculativePartial).toBe(true);
    expect(localMac?.supportsProactiveWatch).toBe(true);
    expect(localMac?.systemPromptChars).toBeGreaterThan(200);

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
    expect(typeof FullDuplexSessionOrchestrator).toBe("function");
    expect(typeof EpisodicTimelineVault).toBe("function");
    expect(typeof PrefixLedger).toBe("function");
    expect(typeof GeminiLiveVoiceProvider).toBe("function");
  });
});
