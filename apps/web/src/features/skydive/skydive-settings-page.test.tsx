import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { createMemoryRouter, MemoryRouter, RouterProvider } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { publishVoiceMediaPolicy } from "@/features/rooms/voice-control/use-voice-media-policy";
import { cloudLiveStorageKey } from "@/features/rooms/voice-control/voice-control-storage";
import { SettingsLayout } from "@/features/settings/settings-page";
import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { setLanguage } from "@/i18n/language";
import zhCn from "@/i18n/locales/zh-CN.json";
import { defineGlobalProperty } from "@/test/global-properties";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";

import {
  SkydiveSettingsPage,
  type SkydiveDesktopBridge,
  type SkydivePlatform,
  type SkydiveStatus,
} from "./skydive-settings-page";

function makeStatus(overrides: Partial<SkydiveStatus> = {}): SkydiveStatus {
  const platform = overrides.platform ?? "darwin";
  const defaultShortcut =
    platform === "darwin" ? "Command+Shift+Space" : "Ctrl+Shift+Space";
  return {
    available: true,
    enabled: true,
    running: true,
    companionConnected: true,
    platform,
    defaultLauncherShortcut: defaultShortcut,
    state: "idle",
    mode: "drive",
    modelSource: "byok",
    modelStatus: "ready",
    configuredByok: {
      source: "byok",
      provider: "openai-compatible",
      protocol: "openai-chat",
      baseUrl: "https://api.openai.com/v1",
      model: "gpt-5.4",
    },
    configuredLocalVision: {
      source: "local-downloaded",
      provider: "openai-compatible",
      baseUrl: "http://127.0.0.1:11435/v1",
      model: "qwen4-35b-a3b",
      loaded: true,
    },
    configuredLocalVisionModels: [
      {
        source: "local-downloaded",
        provider: "openai-compatible",
        baseUrl: "http://127.0.0.1:11435/v1",
        model: "qwen4-35b-a3b",
        loaded: true,
      },
    ],
    activeModel: {
      source: "byok",
      provider: "openai-compatible",
      protocol: "openai-chat",
      baseUrl: "https://api.openai.com/v1",
      model: "gpt-5.4",
    },
    capabilities: ["capture", "input", "audio", "hotkey"],
    byokAvailable: true,
    localVisionAvailable: true,
    speechEnabled: true,
    speechReady: true,
    speechInstalled: true,
    sileroVadReady: true,
    configuredVoice: {
      sttModel: "sensevoice-small",
      sttRunning: true,
      sttInstalled: true,
      ttsModel: "kokoro-v1.0-int8",
      ttsVoice: "zm_yunxi",
      ttsRunning: false,
      ttsInstalled: true,
    },
    launcherShortcut: defaultShortcut,
    pointerSpeedMode: "balanced",
    customInstructions: "",
    permissions:
      platform === "win32"
        ? {
            screen_recording: "granted",
            accessibility: "granted",
            microphone: "granted",
            relaunch_required: false,
          }
        : {
            screen_recording: "granted",
            accessibility: "granted",
            microphone: "granted",
            relaunch_required: false,
          },
    bundleSource: "shell",
    bundleVersion: "0.3.1",
    ...overrides,
  };
}

function installDesktopMock(
  initialStatus: SkydiveStatus,
  platform: SkydivePlatform = initialStatus.platform ?? "darwin",
) {
  let current = initialStatus;
  const listeners = new Set<(next: SkydiveStatus) => void>();
  const relaunchAct = vi.fn(async () => {});

  const bridge: SkydiveDesktopBridge = {
    getStatus: vi.fn(async () => current),
    onStatus: (cb) => {
      listeners.add(cb);
      return () => {
        listeners.delete(cb);
      };
    },
    setEnabled: vi.fn(async (enabled) => {
      current = { ...current, enabled };
      return current;
    }),
    updatePreferences: vi.fn(async (patch) => {
      const nextSource = patch.modelSource ?? current.modelSource;
      const chosenLocal = patch.localModelId
        ? current.configuredLocalVisionModels?.find(
            (item) => (item.id ?? item.model) === patch.localModelId,
          )
        : undefined;
      const nextActive =
        nextSource === "local-downloaded"
          ? (chosenLocal ?? current.configuredLocalVision)
          : current.configuredByok;
      current = {
        ...current,
        ...(patch.mode ? { mode: patch.mode } : {}),
        ...(patch.modelSource ? { modelSource: patch.modelSource } : {}),
        ...(patch.localModelId
          ? { selectedLocalModelId: patch.localModelId }
          : {}),
        ...(chosenLocal ? { configuredLocalVision: chosenLocal } : {}),
        ...(patch.speechEnabled !== undefined
          ? { speechEnabled: patch.speechEnabled }
          : {}),
        ...(patch.launcherShortcut !== undefined
          ? {
              launcherShortcut:
                patch.launcherShortcut.trim() === "" ||
                patch.launcherShortcut.trim().toLowerCase() === "none"
                  ? "none"
                  : patch.launcherShortcut.trim(),
            }
          : {}),
        ...(patch.pointerSpeedMode
          ? { pointerSpeedMode: patch.pointerSpeedMode }
          : {}),
        ...(patch.customInstructions !== undefined
          ? { customInstructions: patch.customInstructions }
          : {}),
        ...(nextActive ? { activeModel: nextActive } : {}),
      };
      return current;
    }),
    requestPermission: vi.fn(async () => current.permissions),
    openTrigger: vi.fn(async () => current),
    hide: vi.fn(async () => current),
    stop: vi.fn(async () => current),
    clearMemory: vi.fn(async () => current),
  };

  Object.assign(window, {
    lingerDesktop: {
      platform,
      skydive: bridge,
      ...(platform === "darwin" ? { permissions: { act: relaunchAct } } : {}),
    },
  });

  return {
    bridge,
    emitStatus: (next: SkydiveStatus) => {
      current = next;
      for (const listener of listeners) listener(next);
    },
    relaunchAct,
  };
}

beforeEach(async () => {
  const values = new Map<string, string>();
  defineGlobalProperty(window, "localStorage", {
    configurable: true,
    value: {
      clear: () => values.clear(),
      getItem: (key: string) => values.get(key) ?? null,
      key: (index: number) => [...values.keys()][index] ?? null,
      get length() {
        return values.size;
      },
      removeItem: (key: string) => values.delete(key),
      setItem: (key: string, value: string) => values.set(key, value),
    } satisfies Storage,
  });
  await setLanguage("en");
});

afterEach(async () => {
  delete (window as { lingerDesktop?: unknown }).lingerDesktop;
  await setLanguage("en");
});

describe("SkydiveSettingsPage", () => {
  it("displays only already-configured BYOK & Local models from Models settings with links to configure, without inline API fields or removed clutter", async () => {
    const { bridge } = installDesktopMock(
      makeStatus({ platform: "win32" }),
      "win32",
    );

    render(
      <MemoryRouter>
        <SkydiveSettingsPage />
      </MemoryRouter>,
    );

    expect(
      await screen.findByRole("heading", { level: 1, name: "Skydive" }),
    ).toBeVisible();

    // Removed header Disable/Launch, Auto model source, inline API URL/Key form, Control Mode, and Desktop Runtime
    expect(screen.queryByRole("button", { name: "Disable" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Launch" })).toBeNull();
    expect(screen.queryByRole("button", { name: /auto/i })).toBeNull();
    expect(screen.queryByLabelText("API URL")).toBeNull();
    expect(screen.queryByLabelText("API Key")).toBeNull();
    expect(screen.queryByText("Control Mode")).toBeNull();
    expect(screen.queryByText("Desktop Runtime")).toBeNull();

    // Shows configured BYOK & Local models from Settings › Models and links to Model Settings
    expect(screen.getByText("gpt-5.4")).toBeVisible();
    expect(screen.getByText("qwen4-35b-a3b")).toBeVisible();
    expect(
      screen.getByRole("link", { name: /Model Settings/i }),
    ).toHaveAttribute("href", "/models");

    fireEvent.click(screen.getByRole("button", { name: "Use" }));

    await waitFor(() =>
      expect(bridge.updatePreferences).toHaveBeenCalledWith({
        modelSource: "local-downloaded",
        localModelId: "qwen4-35b-a3b",
      }),
    );
  });

  it("hides macOS TCC card when all 3 permissions are granted and shows only missing permissions when denied", async () => {
    // 1. All granted -> System Permissions completely hidden (identical to Windows)
    installDesktopMock(
      makeStatus({
        platform: "darwin",
        permissions: {
          screen_recording: "granted",
          accessibility: "granted",
          microphone: "granted",
          relaunch_required: false,
        },
      }),
      "darwin",
    );

    const grantedView = render(
      <MemoryRouter>
        <SkydiveSettingsPage />
      </MemoryRouter>,
    );
    expect(await screen.findByText("⌘ ⇧ Space")).toBeVisible();
    expect(
      screen.queryByRole("heading", { level: 2, name: "System Permissions" }),
    ).toBeNull();
    grantedView.unmount();

    // 2. Only Accessibility missing -> shows System Permissions with ONLY Accessibility row
    const { relaunchAct } = installDesktopMock(
      makeStatus({
        platform: "darwin",
        permissions: {
          screen_recording: "granted",
          accessibility: "denied",
          microphone: "granted",
          relaunch_required: true,
        },
      }),
      "darwin",
    );

    render(
      <MemoryRouter>
        <SkydiveSettingsPage />
      </MemoryRouter>,
    );

    expect(
      await screen.findByRole("heading", {
        level: 2,
        name: "System Permissions",
      }),
    ).toBeVisible();
    expect(screen.getByText("Accessibility")).toBeVisible();
    expect(screen.queryByText("Screen Recording")).toBeNull();
    expect(screen.getAllByRole("button", { name: "Allow" })).toHaveLength(1);

    fireEvent.click(screen.getByRole("button", { name: "Relaunch Linger" }));
    expect(relaunchAct).toHaveBeenCalledWith({
      action: "relaunch",
      subject: "linger",
    });
  });

  it("selects common Hotkey presets and None via dropdown, saves custom instructions, and clears task memory", async () => {
    const { bridge } = installDesktopMock(
      makeStatus({ platform: "win32" }),
      "win32",
    );

    render(
      <MemoryRouter>
        <SkydiveSettingsPage />
      </MemoryRouter>,
    );

    const hotkeySelect = await screen.findByRole("combobox", {
      name: "Hotkey",
    });
    expect(hotkeySelect).toHaveTextContent("Ctrl + Shift + Space");

    fireEvent.click(hotkeySelect);
    fireEvent.click(
      await screen.findByRole("option", { name: "Ctrl + Alt + Space" }),
    );
    await waitFor(() =>
      expect(bridge.updatePreferences).toHaveBeenCalledWith({
        launcherShortcut: "Ctrl+Alt+Space",
      }),
    );

    // Disable hotkey ("None")
    fireEvent.click(screen.getByRole("combobox", { name: "Hotkey" }));
    fireEvent.click(await screen.findByRole("option", { name: "None" }));
    await waitFor(() =>
      expect(bridge.updatePreferences).toHaveBeenCalledWith({
        launcherShortcut: "none",
      }),
    );
    expect(screen.getByRole("combobox", { name: "Hotkey" })).toHaveTextContent(
      "None",
    );

    // Restore default shortcut from dropdown
    fireEvent.click(screen.getByRole("combobox", { name: "Hotkey" }));
    fireEvent.click(
      await screen.findByRole("option", { name: "Ctrl + Shift + Space" }),
    );
    await waitFor(() =>
      expect(bridge.updatePreferences).toHaveBeenCalledWith({
        launcherShortcut: "Ctrl+Shift+Space",
      }),
    );

    // Custom instructions modal saves via updatePreferences
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const textarea = await screen.findByLabelText("Custom Instructions", {
      selector: "textarea",
    });
    fireEvent.change(textarea, {
      target: { value: "Prefer keyboard shortcuts." },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(bridge.updatePreferences).toHaveBeenCalledWith({
        customInstructions: "Prefer keyboard shortcuts.",
      }),
    );

    // Clear task memory calls bridge.clearMemory()
    fireEvent.click(screen.getByRole("button", { name: "Clear" }));
    await waitFor(() => expect(bridge.clearMemory).toHaveBeenCalledTimes(1));
    expect(await screen.findByText("Cleared")).toBeVisible();
  });

  it("places Skydive at the very bottom of the Settings left navigation on macOS/Windows and hides it on Linux", async () => {
    const runtime = createTestTeamHubRuntime();
    const renderNavForPlatform = (platform: SkydivePlatform) => {
      installDesktopMock(makeStatus({ platform }), platform);
      const queryClient = new QueryClient({
        defaultOptions: { queries: { retry: false } },
      });
      return render(
        <QueryClientProvider client={queryClient}>
          <TeamHubRuntimeProvider runtime={runtime}>
            <RouterProvider
              router={createMemoryRouter(
                [
                  {
                    children: [{ element: <p>Models</p>, path: "models" }],
                    element: <SettingsLayout />,
                    path: "/t/:tenantId/settings",
                  },
                ],
                { initialEntries: ["/t/tenant-northstar/settings/models"] },
              )}
            />
          </TeamHubRuntimeProvider>
        </QueryClientProvider>,
      );
    };

    const winNav = renderNavForPlatform("win32");
    const winSectionNav = await screen.findByRole("navigation", {
      name: "Settings sections",
    });
    const links = within(winSectionNav).getAllByRole("link");
    expect(links.at(-1)).toHaveAccessibleName("Skydive");
    winNav.unmount();

    const linuxNav = renderNavForPlatform("linux");
    const linuxSectionNav = await screen.findByRole("navigation", {
      name: "Settings sections",
    });
    expect(
      within(linuxSectionNav).queryByRole("link", { name: "Skydive" }),
    ).toBeNull();
    linuxNav.unmount();
  });

  it("displays configured local Voice STT & TTS summary, handles standby/unconfigured states, and reflects downloaded unloaded local models and live focus/onStatus updates", async () => {
    const { bridge, emitStatus } = installDesktopMock(
      makeStatus({
        configuredByok: {
          source: "byok",
          provider: "openai-compatible",
          protocol: "openai-chat",
          baseUrl: "http://192.168.10.118:3425/v1",
          model: "gpu3-qwen4/qwen4-35b-a3b-ud-q4_k_xl",
        },
        configuredLocalVision: {
          source: "local-downloaded",
          id: "qwen3.5-vl-7b:q4_k_m",
          displayName: "Qwen 3.5 VL 7B",
          provider: "openai-compatible",
          baseUrl: "",
          model: "qwen3.5-vl-7b",
          loaded: false,
        },
        configuredLocalVisionModels: [
          {
            source: "local-downloaded",
            id: "qwen3.5-vl-7b:q4_k_m",
            displayName: "Qwen 3.5 VL 7B",
            provider: "openai-compatible",
            baseUrl: "",
            model: "qwen3.5-vl-7b",
            loaded: false,
          },
        ],
        activeModel: {
          source: "byok",
          provider: "openai-compatible",
          protocol: "openai-chat",
          baseUrl: "http://192.168.10.118:3425/v1",
          model: "gpu3-qwen4/qwen4-35b-a3b-ud-q4_k_xl",
        },
        configuredVoice: {
          sttModel: "sensevoice-small",
          sttRunning: true,
          sttInstalled: true,
          ttsModel: "kokoro-v1.0-int8",
          ttsVoice: "zm_yunxi",
          ttsRunning: false,
          ttsInstalled: true,
        },
      }),
      "darwin",
    );

    render(
      <MemoryRouter>
        <SkydiveSettingsPage />
      </MemoryRouter>,
    );

    // Configured BYOK shows model ID in collapsed header and expands inline on click to show Protocol, API URL, Model + Manage link
    expect(
      await screen.findByText("gpu3-qwen4/qwen4-35b-a3b-ud-q4_k_xl"),
    ).toBeVisible();
    expect(screen.queryByText("http://192.168.10.118:3425/v1")).toBeNull();

    const byokToggle = screen.getByRole("button", {
      name: /BYOK/i,
      expanded: false,
    });
    fireEvent.click(byokToggle);
    expect(byokToggle).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByText("http://192.168.10.118:3425/v1")).toBeVisible();
    expect(screen.getByText("Protocol")).toBeVisible();
    expect(screen.getByText("API URL")).toBeVisible();
    expect(screen.queryByLabelText("API URL")).toBeNull();
    const byokRegion = screen.getByRole("region", { name: "BYOK" });
    expect(
      within(byokRegion).getByRole("link", { name: /Manage/i }),
    ).toHaveAttribute("href", "/models");
    // Clicking again collapses BYOK details
    fireEvent.click(byokToggle);
    expect(byokToggle).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByText("http://192.168.10.118:3425/v1")).toBeNull();

    // Downloaded-but-unloaded local vision model shows its name + "Not loaded" badge, and expands inline on click instead of jumping away
    expect(screen.getByText("Qwen 3.5 VL 7B")).toBeVisible();
    expect(screen.getByText("Not loaded")).toBeVisible();
    expect(screen.queryByText("Not configured")).toBeNull();
    const localToggle = screen.getByRole("button", {
      name: /Local/i,
      expanded: false,
    });
    fireEvent.click(localToggle);
    expect(localToggle).toHaveAttribute("aria-expanded", "true");
    const localRegion = screen.getByRole("region", { name: "Local" });
    expect(within(localRegion).getByText("Qwen 3.5 VL 7B")).toBeVisible();
    expect(within(localRegion).getByText("qwen3.5-vl-7b")).toBeVisible();
    expect(
      within(localRegion).getByRole("link", { name: /Manage/i }),
    ).toHaveAttribute("href", "/models");

    // Configured local Voice shows STT + TTS summary and "Ready" badge
    expect(
      screen.getByText(
        "STT: sensevoice-small · TTS: kokoro-v1.0-int8 (zm_yunxi)",
      ),
    ).toBeVisible();
    expect(screen.getByText("Ready")).toBeVisible();
    expect(
      screen.getByRole("link", { name: /Voice Settings/i }),
    ).toHaveAttribute("href", "/voice");

    // Live onStatus update transitions Voice to Standby when STT stops
    emitStatus(
      makeStatus({
        speechReady: false,
        configuredVoice: {
          sttModel: "sensevoice-small",
          sttRunning: false,
          sttInstalled: true,
          ttsRunning: false,
          ttsInstalled: false,
        },
      }),
    );
    expect(await screen.findByText("Standby")).toBeVisible();

    // Unconfigured voice shows Not configured + Configure link
    emitStatus(
      makeStatus({
        speechReady: false,
        speechInstalled: false,
        configuredVoice: {
          sttRunning: false,
          sttInstalled: false,
          ttsRunning: false,
          ttsInstalled: false,
        },
      }),
    );
    expect(await screen.findByText("Not configured")).toBeVisible();

    // Window focus triggers fresh getStatus() sync
    const callsBeforeFocus = vi.mocked(bridge.getStatus).mock.calls.length;
    fireEvent.focus(window);
    await waitFor(() =>
      expect(vi.mocked(bridge.getStatus).mock.calls.length).toBeGreaterThan(
        callsBeforeFocus,
      ),
    );
  });

  it("displays Cloud Voice configuration from TeamHub Voice settings when Cloud is active", async () => {
    installDesktopMock(
      makeStatus({
        speechReady: false,
        speechInstalled: false,
        configuredVoice: {
          sttRunning: false,
          sttInstalled: false,
          ttsRunning: false,
          ttsInstalled: false,
        },
      }),
      "darwin",
    );

    const runtime = createTestTeamHubRuntime();
    runtime.server.on("GET", "/v0/tenants/{tenantId}/voice-media-policy", () =>
      Response.json({
        active_speech_provider: "cloud",
        live_supported: true,
        local_speech_available: false,
        local_speech_enabled: true,
        openai_key: { can_save: true, source: "none" },
        soniox_key: { can_save: true, source: "none" },
        voice_media_supported: false,
        xai_key: { can_save: true, source: "tenant" },
      }),
    );
    runtime.server.on("GET", "/v0/tenants/{tenantId}/voice-settings", () =>
      Response.json({
        keep_loaded_seconds: 900,
        language: "auto",
        silence_timeout_seconds: 0,
        speech_provider: "cloud",
        tts_auto_read_reply: false,
        tts_coexist_policy: "yield_to_llm",
        tts_engine: "local",
        tts_show_read_button: true,
        tts_speed: 1,
        tts_volume: 100,
        use_gpu: true,
      }),
    );

    render(
      <TeamHubRuntimeProvider runtime={runtime}>
        <RouterProvider
          router={createMemoryRouter(
            [
              {
                element: <SkydiveSettingsPage />,
                path: "/t/:tenantId/settings/skydive",
              },
            ],
            { initialEntries: ["/t/tenant-northstar/settings/skydive"] },
          )}
        />
      </TeamHubRuntimeProvider>,
    );

    expect(await screen.findByText("Cloud · xAI (Grok)")).toBeVisible();
    expect(screen.getByText("Cloud")).toBeVisible();
  });

  it("respects explicit Cloud voice without keys, hides stale disk TTS when tts_engine is system, and aligns Local selection with activeModel", async () => {
    installDesktopMock(
      makeStatus({
        modelSource: "local-downloaded",
        configuredLocalVision: {
          source: "local-downloaded",
          id: "qwen2.5-vl-7b:q8_0",
          displayName: "Qwen 2.5 VL 7B (Q8_0)",
          provider: "openai-compatible",
          baseUrl: "",
          model: "qwen2.5-vl-7b",
          loaded: false,
        },
        configuredLocalVisionModels: [
          {
            source: "local-downloaded",
            id: "qwen2.5-vl-7b:q4_k_m",
            displayName: "Qwen 2.5 VL 7B (Q4_K_M)",
            provider: "openai-compatible",
            baseUrl: "http://127.0.0.1:11435/v1",
            model: "qwen2.5-vl-7b",
            loaded: true,
          },
          {
            source: "local-downloaded",
            id: "qwen2.5-vl-7b:q8_0",
            displayName: "Qwen 2.5 VL 7B (Q8_0)",
            provider: "openai-compatible",
            baseUrl: "",
            model: "qwen2.5-vl-7b",
            loaded: false,
          },
        ],
        activeModel: {
          source: "local-downloaded",
          provider: "openai-compatible",
          baseUrl: "http://127.0.0.1:11435/v1",
          model: "qwen2.5-vl-7b",
        },
        configuredVoice: {
          sttModel: "sensevoice-small",
          sttRunning: true,
          sttInstalled: true,
          ttsModel: "kokoro-v1.0-int8",
          ttsVoice: "zm_yunxi",
          ttsRunning: false,
          ttsInstalled: true,
        },
      }),
      "darwin",
    );

    // 1. Explicit Cloud selected in Voice settings with NO cloud key configured ->
    //    must show Not configured (never fall back to stale on-disk SenseVoice).
    const cloudNoKeyRuntime = createTestTeamHubRuntime();
    cloudNoKeyRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-media-policy",
      () =>
        Response.json({
          active_speech_provider: "cloud",
          live_supported: false,
          local_speech_available: true,
          local_speech_enabled: true,
          openai_key: { can_save: true, source: "none" },
          soniox_key: { can_save: true, source: "none" },
          voice_media_supported: false,
          xai_key: { can_save: true, source: "none" },
        }),
    );
    cloudNoKeyRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-settings",
      () =>
        Response.json({
          keep_loaded_seconds: 900,
          language: "auto",
          silence_timeout_seconds: 0,
          speech_provider: "cloud",
          tts_auto_read_reply: false,
          tts_coexist_policy: "yield_to_llm",
          tts_engine: "local",
          tts_show_read_button: true,
          tts_speed: 1,
          tts_volume: 100,
          use_gpu: true,
        }),
    );

    const cloudView = render(
      <TeamHubRuntimeProvider runtime={cloudNoKeyRuntime}>
        <RouterProvider
          router={createMemoryRouter(
            [
              {
                element: <SkydiveSettingsPage />,
                path: "/t/:tenantId/settings/skydive",
              },
            ],
            { initialEntries: ["/t/tenant-northstar/settings/skydive"] },
          )}
        />
      </TeamHubRuntimeProvider>,
    );

    // Active loaded local model stays displayed with Active button instead of hidden behind unloaded quant
    const localToggle = await screen.findByRole("button", {
      name: /Local/i,
      expanded: false,
    });
    expect(localToggle).toHaveTextContent("Qwen 2.5 VL 7B (Q4_K_M)");
    expect(localToggle).toHaveTextContent("2 models");
    const localRegion = screen.getByRole("region", { name: "Local" });
    expect(
      within(localRegion).getByRole("button", { name: "Active" }),
    ).toBeVisible();

    // Expanding Local reveals both quants with accurate Loaded/Active vs Not loaded state
    fireEvent.click(localToggle);
    expect(localToggle).toHaveAttribute("aria-expanded", "true");
    expect(
      within(localRegion).getByText("Qwen 2.5 VL 7B (Q4_K_M)"),
    ).toBeVisible();
    expect(
      within(localRegion).getByText("Qwen 2.5 VL 7B (Q8_0)"),
    ).toBeVisible();
    expect(within(localRegion).getByText("Loaded")).toBeVisible();
    expect(within(localRegion).getByText("Not loaded")).toBeVisible();
    expect(
      within(localRegion).getByRole("button", {
        name: "Qwen 2.5 VL 7B (Q4_K_M) (Active)",
      }),
    ).toHaveAttribute("aria-pressed", "true");

    // Voice shows Not configured rather than falling back to SenseVoice
    expect(await screen.findByText("Not configured")).toBeVisible();
    expect(screen.queryByText(/sensevoice-small/)).toBeNull();
    cloudView.unmount();

    // 2. Local Voice with tts_engine: "system" -> shows STT only, hides stale on-disk Kokoro TTS
    const localSystemTtsRuntime = createTestTeamHubRuntime();
    localSystemTtsRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-media-policy",
      () =>
        Response.json({
          active_speech_provider: "local",
          live_supported: false,
          local_speech_available: true,
          local_speech_enabled: true,
          openai_key: { can_save: true, source: "none" },
          soniox_key: { can_save: true, source: "none" },
          voice_media_supported: false,
          xai_key: { can_save: true, source: "none" },
        }),
    );
    localSystemTtsRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-settings",
      () =>
        Response.json({
          keep_loaded_seconds: 900,
          language: "auto",
          silence_timeout_seconds: 0,
          speech_provider: "local",
          tts_auto_read_reply: false,
          tts_coexist_policy: "yield_to_llm",
          tts_engine: "system",
          tts_show_read_button: true,
          tts_speed: 1,
          tts_volume: 100,
          use_gpu: true,
        }),
    );

    render(
      <TeamHubRuntimeProvider runtime={localSystemTtsRuntime}>
        <RouterProvider
          router={createMemoryRouter(
            [
              {
                element: <SkydiveSettingsPage />,
                path: "/t/:tenantId/settings/skydive",
              },
            ],
            { initialEntries: ["/t/tenant-northstar/settings/skydive"] },
          )}
        />
      </TeamHubRuntimeProvider>,
    );

    expect(await screen.findByText("STT: sensevoice-small")).toBeVisible();
    expect(screen.queryByText(/kokoro-v1\.0-int8/)).toBeNull();
  });

  it("expands multiple loaded local vision models for direct per-model switching, renders unconfigured links cleanly, and localizes zh-CN expanded views", async () => {
    const { bridge } = installDesktopMock(
      makeStatus({
        modelSource: "local-downloaded",
        selectedLocalModelId: "qwen2.5-vl-7b:q4_k_m",
        configuredLocalVision: {
          source: "local-downloaded",
          id: "qwen2.5-vl-7b:q4_k_m",
          displayName: "Qwen 2.5 VL 7B (Q4_K_M)",
          provider: "openai-compatible",
          baseUrl: "http://127.0.0.1:11435/v1",
          model: "qwen2.5-vl-7b",
          loaded: true,
        },
        configuredLocalVisionModels: [
          {
            source: "local-downloaded",
            id: "qwen2.5-vl-7b:q4_k_m",
            displayName: "Qwen 2.5 VL 7B (Q4_K_M)",
            provider: "openai-compatible",
            baseUrl: "http://127.0.0.1:11435/v1",
            model: "qwen2.5-vl-7b",
            loaded: true,
          },
          {
            source: "local-downloaded",
            id: "qwen4-35b-a3b:q4_k_xl",
            displayName: "Qwen 4 35B (Q4_K_XL)",
            provider: "openai-compatible",
            baseUrl: "http://127.0.0.1:11436/v1",
            model: "qwen4-35b-a3b",
            loaded: true,
          },
        ],
        activeModel: {
          source: "local-downloaded",
          provider: "openai-compatible",
          baseUrl: "http://127.0.0.1:11435/v1",
          model: "qwen2.5-vl-7b",
        },
      }),
      "darwin",
    );

    const view = render(
      <MemoryRouter>
        <SkydiveSettingsPage />
      </MemoryRouter>,
    );

    const localToggle = await screen.findByRole("button", {
      name: /Local/i,
      expanded: false,
    });
    fireEvent.click(localToggle);
    const localRegion = screen.getByRole("region", { name: "Local" });
    expect(
      within(localRegion).getByText("http://127.0.0.1:11435/v1"),
    ).toBeVisible();
    expect(
      within(localRegion).getByText("http://127.0.0.1:11436/v1"),
    ).toBeVisible();

    fireEvent.click(
      within(localRegion).getByRole("button", {
        name: "Use Qwen 4 35B (Q4_K_XL)",
      }),
    );
    await waitFor(() =>
      expect(bridge.updatePreferences).toHaveBeenCalledWith({
        modelSource: "local-downloaded",
        localModelId: "qwen4-35b-a3b:q4_k_xl",
      }),
    );
    expect(
      await within(localRegion).findByRole("button", {
        name: "Qwen 4 35B (Q4_K_XL) (Active)",
      }),
    ).toHaveAttribute("aria-pressed", "true");
    view.unmount();

    // Unconfigured BYOK & Local stay non-expandable and link directly to Settings › Models
    installDesktopMock(
      makeStatus({
        configuredByok: undefined,
        configuredLocalVision: undefined,
        configuredLocalVisionModels: [],
        activeModel: undefined,
        byokAvailable: false,
        localVisionAvailable: false,
        modelStatus: "MODEL_NOT_CONFIGURED",
      }),
      "darwin",
    );
    const emptyView = render(
      <MemoryRouter>
        <SkydiveSettingsPage />
      </MemoryRouter>,
    );
    expect(await screen.findAllByText("Not configured")).toHaveLength(2);
    expect(screen.getAllByRole("link", { name: /Configure/i })).toHaveLength(2);
    expect(screen.queryByRole("button", { name: /^BYOK/i })).toBeNull();
    expect(screen.queryByRole("button", { name: /^Local/i })).toBeNull();
    emptyView.unmount();

    // zh-CN locale verifies translated expand labels and details
    await setLanguage("zh-CN");
    installDesktopMock(
      makeStatus({
        configuredByok: {
          source: "byok",
          provider: "anthropic",
          protocol: "anthropic",
          baseUrl: "https://api.anthropic.com/v1",
          model: "claude-sonnet-4-20250514",
        },
        configuredLocalVisionModels: [
          {
            source: "local-downloaded",
            id: "qwen4-35b-a3b:q4_k_xl",
            displayName: "Qwen 4 35B",
            provider: "openai-compatible",
            baseUrl: "http://127.0.0.1:11435/v1",
            model: "qwen4-35b-a3b",
            loaded: true,
          },
          {
            source: "local-downloaded",
            id: "qwen3.5-vl-7b:q4_k_m",
            displayName: "Qwen 3.5 VL 7B",
            provider: "openai-compatible",
            baseUrl: "",
            model: "qwen3.5-vl-7b",
            loaded: false,
          },
        ],
      }),
      "darwin",
    );
    render(
      <MemoryRouter>
        <SkydiveSettingsPage />
      </MemoryRouter>,
    );
    const zhByokToggle = await screen.findByRole("button", {
      name: /BYOK/i,
      expanded: false,
    });
    fireEvent.click(zhByokToggle);
    expect(
      screen.getByText(zhCn.skydiveSettings.byokProtocolLabel),
    ).toBeVisible();
    expect(screen.getByText("API URL")).toBeVisible();
    expect(screen.getByText("Anthropic")).toBeVisible();
    expect(screen.getByText("https://api.anthropic.com/v1")).toBeVisible();

    const zhLocalToggle = screen.getByRole("button", {
      name: new RegExp(zhCn.skydiveSettings.sourceLocal, "i"),
      expanded: false,
    });
    expect(zhLocalToggle).toHaveTextContent(
      zhCn.skydiveSettings.localModelsCount.replace("{count}", "2"),
    );
    fireEvent.click(zhLocalToggle);
    expect(screen.getByText(zhCn.skydiveSettings.modelLoaded)).toBeVisible();
    expect(screen.getByText(zhCn.skydiveSettings.modelNotLoaded)).toBeVisible();
  });

  it("aligns localTtsAllowed with tts_engine !== 'system', blocks stale local voice when local_speech_enabled is false, and live-updates cloud voice preference on focus/storage", async () => {
    installDesktopMock(
      makeStatus({
        configuredVoice: {
          sttModel: "sensevoice-small",
          sttRunning: true,
          sttInstalled: true,
          ttsModel: "kokoro-v1.0-int8",
          ttsVoice: "zm_yunxi",
          ttsRunning: false,
          ttsInstalled: true,
        },
      }),
      "darwin",
    );

    // 1. Legacy tts_engine: "cloud" under local speech still allows local TTS (matches voice-tts-section.tsx: tts_engine !== "system")
    const legacyTtsRuntime = createTestTeamHubRuntime();
    legacyTtsRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-media-policy",
      () =>
        Response.json({
          active_speech_provider: "local",
          live_supported: false,
          local_speech_available: true,
          local_speech_enabled: true,
          openai_key: { can_save: true, source: "none" },
          soniox_key: { can_save: true, source: "none" },
          voice_media_supported: true,
          xai_key: { can_save: true, source: "none" },
        }),
    );
    legacyTtsRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-settings",
      () =>
        Response.json({
          keep_loaded_seconds: 900,
          language: "auto",
          silence_timeout_seconds: 0,
          speech_provider: "local",
          tts_auto_read_reply: false,
          tts_coexist_policy: "yield_to_llm",
          tts_engine: "cloud",
          tts_model_id: "kokoro-v1.0-int8",
          tts_show_read_button: true,
          tts_speed: 1,
          tts_voice: "zm_yunxi",
          tts_volume: 100,
          use_gpu: true,
        }),
    );
    const legacyTtsView = render(
      <TeamHubRuntimeProvider runtime={legacyTtsRuntime}>
        <RouterProvider
          router={createMemoryRouter(
            [
              {
                element: <SkydiveSettingsPage />,
                path: "/t/:tenantId/settings/skydive",
              },
            ],
            { initialEntries: ["/t/tenant-northstar/settings/skydive"] },
          )}
        />
      </TeamHubRuntimeProvider>,
    );
    expect(
      await screen.findByText(
        "STT: sensevoice-small · TTS: kokoro-v1.0-int8 (zm_yunxi)",
      ),
    ).toBeVisible();
    legacyTtsView.unmount();

    // 2. Server has local_speech_enabled: false and no cloud keys -> must NOT leak stale on-disk SenseVoice even when speech_provider is "auto"
    const cloudOnlyRuntime = createTestTeamHubRuntime();
    let xaiSource: "none" | "tenant" = "none";
    let openaiSource: "none" | "tenant" = "none";
    cloudOnlyRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-media-policy",
      () =>
        Response.json({
          active_speech_provider: xaiSource === "none" ? "none" : "cloud",
          live_supported: xaiSource !== "none" || openaiSource !== "none",
          local_speech_available: false,
          local_speech_enabled: false,
          openai_key: { can_save: true, source: openaiSource },
          soniox_key: { can_save: true, source: "none" },
          voice_media_supported: false,
          xai_key: { can_save: true, source: xaiSource },
        }),
    );
    cloudOnlyRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-settings",
      () =>
        Response.json({
          keep_loaded_seconds: 900,
          language: "auto",
          silence_timeout_seconds: 0,
          speech_provider: "auto",
          tts_auto_read_reply: false,
          tts_coexist_policy: "yield_to_llm",
          tts_engine: "local",
          tts_show_read_button: true,
          tts_speed: 1,
          tts_volume: 100,
          use_gpu: true,
        }),
    );
    render(
      <TeamHubRuntimeProvider runtime={cloudOnlyRuntime}>
        <RouterProvider
          router={createMemoryRouter(
            [
              {
                element: <SkydiveSettingsPage />,
                path: "/t/:tenantId/settings/skydive",
              },
            ],
            { initialEntries: ["/t/tenant-northstar/settings/skydive"] },
          )}
        />
      </TeamHubRuntimeProvider>,
    );
    expect(await screen.findByText("Not configured")).toBeVisible();
    expect(screen.queryByText(/sensevoice-small/)).toBeNull();

    // 3. Adding cloud keys and returning focus refreshes policy & live-updates to Cloud · xAI (Grok),
    //    and switching preferred provider in storage live-updates to Cloud · OpenAI.
    xaiSource = "tenant";
    openaiSource = "tenant";
    fireEvent.focus(window);
    expect(await screen.findByText("Cloud · xAI (Grok)")).toBeVisible();

    window.localStorage.setItem(
      cloudLiveStorageKey("tenant-northstar"),
      "openai",
    );
    window.dispatchEvent(
      new StorageEvent("storage", {
        key: cloudLiveStorageKey("tenant-northstar"),
      }),
    );
    expect(await screen.findByText("Cloud · OpenAI")).toBeVisible();
  });

  it("live-syncs TTS-only policy updates, blocks cloud leak under explicit local voice, avoids cross-model stale ttsVoice, and guards unloaded local rows + a11y", async () => {
    installDesktopMock(
      makeStatus({
        configuredLocalVision: {
          source: "local-downloaded",
          id: "qwen3.5-vl-7b:q4_k_m",
          displayName: "Qwen 3.5 VL 7B (Q4_K_M)",
          provider: "openai-compatible",
          baseUrl: "http://127.0.0.1:11499/v1",
          model: "qwen3.5-vl-7b",
          loaded: false,
        },
        configuredLocalVisionModels: [
          {
            source: "local-downloaded",
            id: "qwen3.5-vl-7b:q4_k_m",
            displayName: "Qwen 3.5 VL 7B (Q4_K_M)",
            provider: "openai-compatible",
            baseUrl: "http://127.0.0.1:11499/v1",
            model: "qwen3.5-vl-7b",
            loaded: false,
          },
        ],
        configuredVoice: {
          sttModel: "sensevoice-small",
          sttRunning: true,
          sttInstalled: true,
          ttsModel: "kokoro-v1.0-int8",
          ttsVoice: "zm_yunxi",
          ttsRunning: false,
          ttsInstalled: true,
        },
      }),
      "darwin",
    );

    let ttsModelId = "kokoro-v1.0-int8";
    let ttsVoice: string | null = "zm_yunxi";
    const ttsSyncRuntime = createTestTeamHubRuntime();
    const localPolicy = {
      active_speech_provider: "local" as const,
      live_supported: false,
      local_speech_available: true,
      local_speech_enabled: true,
      openai_key: { can_save: true, source: "none" as const },
      soniox_key: { can_save: true, source: "none" as const },
      voice_media_supported: true,
      xai_key: { can_save: true, source: "none" as const },
    };
    ttsSyncRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-media-policy",
      () => Response.json(localPolicy),
    );
    ttsSyncRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-settings",
      () =>
        Response.json({
          keep_loaded_seconds: 900,
          language: "auto",
          silence_timeout_seconds: 0,
          speech_provider: "local",
          tts_auto_read_reply: false,
          tts_coexist_policy: "yield_to_llm",
          tts_engine: "local",
          tts_model_id: ttsModelId,
          tts_show_read_button: true,
          tts_speed: 1,
          tts_voice: ttsVoice,
          tts_volume: 100,
          use_gpu: true,
        }),
    );

    const view1 = render(
      <TeamHubRuntimeProvider runtime={ttsSyncRuntime}>
        <RouterProvider
          router={createMemoryRouter(
            [
              {
                element: <SkydiveSettingsPage />,
                path: "/t/:tenantId/settings/skydive",
              },
            ],
            { initialEntries: ["/t/tenant-northstar/settings/skydive"] },
          )}
        />
      </TeamHubRuntimeProvider>,
    );

    // 1. Unloaded local model with stale baseUrl must NOT expose a Use button or stale URL,
    //    and expandable rows must not render aria-hidden <button> elements.
    expect(
      await screen.findByText(
        "STT: sensevoice-small · TTS: kokoro-v1.0-int8 (zm_yunxi)",
      ),
    ).toBeVisible();
    const localRegion = screen.getByRole("region", { name: "Local" });
    expect(
      within(localRegion).queryByRole("button", { name: "Use" }),
    ).toBeNull();
    expect(within(localRegion).getByText("Not loaded")).toBeVisible();
    expect(
      view1.container.querySelectorAll('button[aria-hidden="true"]'),
    ).toHaveLength(0);

    fireEvent.click(
      within(localRegion).getByRole("button", {
        name: /Local/i,
        expanded: false,
      }),
    );
    expect(
      within(localRegion).queryByText("http://127.0.0.1:11499/v1"),
    ).toBeNull();

    // 2. Switching to a different TTS model with null (model-default) voice and publishing policy
    //    (as VoiceSettingsPage does on TTS-only edits) refreshes SkydiveVoiceRow immediately
    //    WITHOUT leaking the previous model's disk voice ("zm_yunxi").
    ttsModelId = "moss-tts-nano-100m";
    ttsVoice = null;
    publishVoiceMediaPolicy("tenant-northstar", localPolicy);
    expect(
      await screen.findByText(
        "STT: sensevoice-small · TTS: moss-tts-nano-100m",
      ),
    ).toBeVisible();
    expect(screen.queryByText(/zm_yunxi/)).toBeNull();
    view1.unmount();

    // 3. Explicit speech_provider: "local" with no local voice configured must show Not configured
    //    instead of leaking a saved Cloud xAI key.
    installDesktopMock(
      makeStatus({
        speechReady: false,
        speechInstalled: false,
        configuredVoice: {
          sttRunning: false,
          sttInstalled: false,
          ttsRunning: false,
          ttsInstalled: false,
        },
      }),
      "darwin",
    );
    const localForcedRuntime = createTestTeamHubRuntime();
    localForcedRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-media-policy",
      () =>
        Response.json({
          active_speech_provider: "local",
          live_supported: true,
          local_speech_available: false,
          local_speech_enabled: true,
          openai_key: { can_save: true, source: "none" },
          soniox_key: { can_save: true, source: "none" },
          voice_media_supported: false,
          xai_key: { can_save: true, source: "tenant" },
        }),
    );
    localForcedRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-settings",
      () =>
        Response.json({
          keep_loaded_seconds: 900,
          language: "auto",
          silence_timeout_seconds: 0,
          speech_provider: "local",
          tts_auto_read_reply: false,
          tts_coexist_policy: "yield_to_llm",
          tts_engine: "local",
          tts_show_read_button: true,
          tts_speed: 1,
          tts_volume: 100,
          use_gpu: true,
        }),
    );
    render(
      <TeamHubRuntimeProvider runtime={localForcedRuntime}>
        <RouterProvider
          router={createMemoryRouter(
            [
              {
                element: <SkydiveSettingsPage />,
                path: "/t/:tenantId/settings/skydive",
              },
            ],
            { initialEntries: ["/t/tenant-northstar/settings/skydive"] },
          )}
        />
      </TeamHubRuntimeProvider>,
    );
    expect(await screen.findByText("Not configured")).toBeVisible();
    expect(screen.queryByText(/xAI/i)).toBeNull();
  });
});
