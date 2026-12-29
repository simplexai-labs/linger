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

import { SettingsLayout } from "@/features/settings/settings-page";
import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { setLanguage } from "@/i18n/language";
import zhCN from "@/i18n/locales/zh-CN.json";
import { defineGlobalProperty } from "@/test/global-properties";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";

import type {
  SkydiveDesktopBridge,
  SkydivePlatform,
  SkydiveStatus,
} from "./skydive-bridge";
import { SkydiveLauncherEntry } from "./skydive-launcher-entry";
import { SkydiveSettingsPage } from "./skydive-settings-page";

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
    spokenRepliesEnabled: true,
    speechReady: true,
    speechInstalled: true,
    sileroVadReady: true,
    configuredVoice: {
      sttModel: "sensevoice-small",
      sttRunning: true,
      sttInstalled: true,
      ttsModel: "kokoro-v1.0-int8",
      ttsVoice: "zm_yunxi",
      ttsRunning: true,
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
  const modelRequiredListeners = new Set<
    (event: { readonly localVisionInstalled: boolean }) => void
  >();
  const relaunchAct = vi.fn(async () => {});

  const bridge: SkydiveDesktopBridge & {
    onModelRequired: (
      cb: (event: { readonly localVisionInstalled: boolean }) => void,
    ) => () => void;
  } = {
    getStatus: vi.fn(async () => current),
    onStatus: (cb) => {
      listeners.add(cb);
      return () => {
        listeners.delete(cb);
      };
    },
    onModelRequired: (cb) => {
      modelRequiredListeners.add(cb);
      return () => {
        modelRequiredListeners.delete(cb);
      };
    },
    setEnabled: vi.fn(async (enabled) => {
      current = { ...current, enabled };
      return current;
    }),
    updatePreferences: vi.fn(async (patch) => {
      const nextSource = patch.modelSource ?? current.modelSource;
      const nextByok =
        patch.byokOverride === null
          ? initialStatus.configuredByok
          : patch.byokOverride
            ? {
                source: "byok" as const,
                provider:
                  patch.byokOverride.protocol === "anthropic"
                    ? ("anthropic" as const)
                    : ("openai-compatible" as const),
                protocol:
                  patch.byokOverride.protocol ?? ("openai-chat" as const),
                baseUrl: patch.byokOverride.baseUrl,
                ...(patch.byokOverride.endpoint
                  ? { endpoint: patch.byokOverride.endpoint }
                  : {}),
                model: patch.byokOverride.model,
                apiKeySaved: Boolean(
                  patch.byokOverride.apiKey || patch.byokOverride.reuseSavedKey,
                ),
                isOverride: true,
              }
            : current.configuredByok;
      const chosenLocal = patch.localModelId
        ? current.configuredLocalVisionModels?.find(
            (item) => (item.id ?? item.model) === patch.localModelId,
          )
        : undefined;
      const nextActive =
        nextSource === "local-downloaded"
          ? (chosenLocal ?? current.configuredLocalVision)
          : nextByok;
      current = {
        ...current,
        ...(patch.mode ? { mode: patch.mode } : {}),
        ...(patch.modelSource ? { modelSource: patch.modelSource } : {}),
        ...(patch.localModelId
          ? { selectedLocalModelId: patch.localModelId }
          : {}),
        ...(patch.byokOverride !== undefined
          ? {
              configuredByok: nextByok,
              byokAvailable: Boolean(nextByok),
              modelStatus: nextActive ? "ready" : "MODEL_NOT_CONFIGURED",
            }
          : {}),
        ...(chosenLocal ? { configuredLocalVision: chosenLocal } : {}),
        ...(patch.speechEnabled !== undefined
          ? {
              speechEnabled: patch.speechEnabled,
              speechReady:
                patch.speechEnabled &&
                Boolean(current.configuredVoice?.sttRunning),
            }
          : {}),
        ...(patch.spokenRepliesEnabled !== undefined
          ? { spokenRepliesEnabled: patch.spokenRepliesEnabled }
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
    emitModelRequired: (event: { readonly localVisionInstalled: boolean }) => {
      for (const listener of modelRequiredListeners) listener(event);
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

  it("selects common Hotkey presets and None via dropdown and hides removed Custom Instructions and Clear Task Memory rows", async () => {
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

    // Custom Instructions and Clear Task Memory rows are removed from Settings UI.
    expect(screen.queryByText("Custom Instructions")).toBeNull();
    expect(screen.queryByText("Clear Task Memory")).toBeNull();
  });

  it("shows a proactive missing-model setup callout in Settings when neither BYOK nor local vision is active, and tailors copy for installed-but-unloaded local vision", async () => {
    const { emitStatus } = installDesktopMock(
      makeStatus({
        modelStatus: "MODEL_NOT_CONFIGURED",
        configuredByok: undefined,
        configuredLocalVision: undefined,
        configuredLocalVisionModels: [],
        activeModel: undefined,
        byokAvailable: false,
        localVisionAvailable: false,
      }),
      "darwin",
    );

    render(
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
      />,
    );

    expect(
      await screen.findByText("Configure a vision model to use Skydive"),
    ).toBeVisible();
    const callout = document.querySelector("[data-skydive-model-callout]");
    expect(callout).not.toBeNull();
    expect(
      within(callout as HTMLElement).getByRole("link", {
        name: "Open Model Settings",
      }),
    ).toHaveAttribute("href", "/t/tenant-northstar/settings/models");

    // Installed-but-unloaded local vision model switches to load-local guidance.
    emitStatus(
      makeStatus({
        modelStatus: "MODEL_NOT_CONFIGURED",
        configuredByok: undefined,
        configuredLocalVision: {
          source: "local-downloaded",
          provider: "openai-compatible",
          baseUrl: "http://127.0.0.1:11435/v1",
          model: "qwen4-35b-a3b",
          loaded: false,
        },
        configuredLocalVisionModels: [
          {
            source: "local-downloaded",
            provider: "openai-compatible",
            baseUrl: "http://127.0.0.1:11435/v1",
            model: "qwen4-35b-a3b",
            loaded: false,
          },
        ],
        activeModel: undefined,
        byokAvailable: false,
        localVisionAvailable: true,
      }),
    );
    expect(
      await screen.findByText("Load a local vision model or add an API key"),
    ).toBeVisible();

    // Once a model becomes ready, the setup callout disappears cleanly.
    emitStatus(makeStatus({ modelStatus: "ready" }));
    await waitFor(() =>
      expect(document.querySelector("[data-skydive-model-callout]")).toBeNull(),
    );
  });

  it("prompts to configure a vision model from SkydiveLauncherEntry on click or main-process model-required event and navigates to Skydive Settings", async () => {
    const { bridge, emitStatus, emitModelRequired } = installDesktopMock(
      makeStatus({
        modelStatus: "MODEL_NOT_CONFIGURED",
        configuredByok: undefined,
        configuredLocalVision: undefined,
        configuredLocalVisionModels: [],
        activeModel: undefined,
        byokAvailable: false,
        localVisionAvailable: false,
      }),
      "darwin",
    );

    const router = createMemoryRouter(
      [
        {
          element: <SkydiveLauncherEntry />,
          path: "/t/:tenantId/rooms/:roomId",
        },
        {
          element: <h1>Skydive Settings Route</h1>,
          path: "/t/:tenantId/settings/skydive",
        },
      ],
      { initialEntries: ["/t/tenant-northstar/rooms/room-1"] },
    );

    render(<RouterProvider router={router} />);

    const launcher = await screen.findByRole("button", {
      name: "Open Skydive — Configure a vision model first",
    });
    expect(launcher.querySelector(".bg-app-warning")).not.toBeNull();

    // Clicking launcher when unconfigured opens modal portaled to document.body without calling openTrigger().
    fireEvent.click(launcher);
    const dialog = await screen.findByRole("dialog", {
      name: "Configure a vision model to use Skydive",
    });
    expect(dialog).toBeVisible();
    expect(dialog.parentElement).toBe(document.body);
    expect(dialog).not.toHaveTextContent(/\bbelow\b/i);
    expect(bridge.openTrigger).not.toHaveBeenCalled();

    // Dismissing then receiving main-process hotkey model-required event opens tailored local modal.
    fireEvent.click(screen.getByRole("button", { name: "Later" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    emitModelRequired({ localVisionInstalled: true });
    const localDialog = await screen.findByRole("dialog", {
      name: "Load a local vision model or add an API key",
    });
    expect(localDialog).toBeVisible();
    expect(localDialog).not.toHaveTextContent(/\bbelow\b/i);

    // Clicking Open Skydive Settings closes modal and navigates straight to /t/:tenantId/settings/skydive.
    fireEvent.click(
      screen.getByRole("button", { name: "Open Skydive Settings" }),
    );
    expect(
      await screen.findByRole("heading", { name: "Skydive Settings Route" }),
    ).toBeVisible();

    // Re-entering workspace and receiving modelStatus=ready auto-closes any open modal.
    await router.navigate("/t/tenant-northstar/rooms/room-1");
    await screen.findByRole("button", {
      name: "Open Skydive — Configure a vision model first",
    });
    emitModelRequired({ localVisionInstalled: false });
    expect(
      await screen.findByRole("dialog", {
        name: "Configure a vision model to use Skydive",
      }),
    ).toBeVisible();
    emitStatus(makeStatus({ modelStatus: "ready" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    // Clicking launcher after model becomes ready calls openTrigger().
    fireEvent.click(screen.getByRole("button", { name: "Open Skydive" }));
    await waitFor(() => expect(bridge.openTrigger).toHaveBeenCalledTimes(1));
  });

  it("places Skydive at the very bottom of the Settings left navigation on macOS/Windows and gates both nav and direct /settings/skydive route on Linux", async () => {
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

    // Direct navigation to /settings/skydive on Linux is also gated off.
    installDesktopMock(makeStatus({ platform: "linux" }), "linux");
    const linuxPage = render(
      <MemoryRouter>
        <SkydiveSettingsPage />
      </MemoryRouter>,
    );
    expect(
      screen.getByText("Skydive is only available in the Linger Desktop app."),
    ).toBeVisible();
    expect(screen.queryByRole("region", { name: "BYOK" })).toBeNull();
    linuxPage.unmount();
  });

  it("displays configured local Voice STT & TTS summary, handles standby/unconfigured states, and reflects downloaded unloaded local models and live focus/onStatus updates", async () => {
    const { bridge, emitStatus } = installDesktopMock(
      makeStatus({
        configuredByok: {
          source: "byok",
          provider: "openai-compatible",
          protocol: "openai-chat",
          baseUrl: "http://192.0.2.10:3425/v1",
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
          baseUrl: "http://192.0.2.10:3425/v1",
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

    // Configured BYOK shows model ID in collapsed header and expands inline editable form on click
    expect(
      await screen.findByText("gpu3-qwen4/qwen4-35b-a3b-ud-q4_k_xl"),
    ).toBeVisible();
    expect(screen.queryByDisplayValue("http://192.0.2.10:3425/v1")).toBeNull();

    const byokToggle = screen.getByRole("button", {
      name: /BYOK/i,
      expanded: false,
    });
    fireEvent.click(byokToggle);
    expect(byokToggle).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByDisplayValue("http://192.0.2.10:3425/v1")).toBeVisible();
    expect(screen.getByText("Protocol")).toBeVisible();
    expect(screen.getByLabelText("API URL")).toBeVisible();
    const byokRegion = screen.getByRole("region", { name: "BYOK" });
    expect(
      within(byokRegion).queryByRole("link", { name: /Manage/i }),
    ).toBeNull();
    // Clicking again collapses BYOK details
    fireEvent.click(byokToggle);
    expect(byokToggle).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByDisplayValue("http://192.0.2.10:3425/v1")).toBeNull();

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
      within(localRegion).queryByRole("link", { name: /Manage/i }),
    ).toBeNull();

    // Voice section shows local Speech Input (STT) and Voice Reply (TTS) rows without a browser Microphone row
    expect(screen.queryByText("Microphone")).toBeNull();
    const sttRegion = screen.getByRole("region", {
      name: "Speech Input (STT)",
    });
    const ttsRegion = screen.getByRole("region", {
      name: "Voice Reply (TTS)",
    });
    expect(within(sttRegion).getByText("Ready")).toBeVisible();
    expect(within(sttRegion).getByText("sensevoice-small")).toBeVisible();
    // Installed-but-idle local TTS shows Standby (not On / In use) while staying selected
    expect(within(ttsRegion).getByText("Standby")).toBeVisible();
    expect(within(ttsRegion).getByText("kokoro-v1.0-int8")).toBeVisible();
    expect(
      screen.getByRole("link", { name: /Voice Settings/i }),
    ).toHaveAttribute("href", "/voice");

    // Expanding STT and TTS reveals active/standby models cleanly
    fireEvent.click(
      within(sttRegion).getByRole("button", {
        name: /Speech Input/i,
        expanded: false,
      }),
    );
    expect(
      within(sttRegion).getByRole("radio", { name: /sensevoice-small/i }),
    ).toHaveAttribute("aria-checked", "true");
    fireEvent.click(
      within(ttsRegion).getByRole("button", {
        name: /Voice Reply/i,
        expanded: false,
      }),
    );
    const ttsRadio = within(ttsRegion).getByRole("radio", {
      name: /kokoro-v1\.0-int8/i,
    });
    expect(ttsRadio).toHaveAttribute("aria-checked", "true");
    expect(within(ttsRegion).queryByText("In use")).toBeNull();

    // Live onStatus update transitions STT to Standby and gates TTS on speechReady for pinned v0.3.6
    emitStatus(
      makeStatus({
        speechReady: false,
        spokenRepliesEnabled: false,
        configuredVoice: {
          sttModel: "sensevoice-small",
          sttRunning: false,
          sttInstalled: true,
          ttsModel: "kokoro-v1.0-int8",
          ttsRunning: true,
          ttsInstalled: true,
        },
      }),
    );
    await waitFor(() =>
      expect(within(sttRegion).getAllByText("Standby").length).toBeGreaterThan(
        0,
      ),
    );
    expect(within(ttsRegion).getByText("Needs speech input")).toBeVisible();
    expect(
      within(ttsRegion).getByText(
        "Enable a local speech input model first to use spoken replies.",
      ),
    ).toBeVisible();
    expect(within(ttsRegion).queryByRole("radio")).toBeNull();

    // Unconfigured voice shows Not configured
    emitStatus(
      makeStatus({
        speechReady: false,
        speechInstalled: false,
        spokenRepliesEnabled: false,
        configuredVoice: {
          sttRunning: false,
          sttInstalled: false,
          ttsRunning: false,
          ttsInstalled: false,
        },
      }),
    );
    await waitFor(() =>
      expect(screen.getAllByText("Not configured")).toHaveLength(2),
    );

    // Window focus triggers fresh getStatus() sync
    const callsBeforeFocus = vi.mocked(bridge.getStatus).mock.calls.length;
    fireEvent.focus(window);
    await waitFor(() =>
      expect(vi.mocked(bridge.getStatus).mock.calls.length).toBeGreaterThan(
        callsBeforeFocus,
      ),
    );
  });

  it("ignores Cloud Voice policy/settings and aligns Local selection with activeModel", async () => {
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
        speechReady: false,
        speechInstalled: false,
        spokenRepliesEnabled: false,
        configuredVoice: {
          sttRunning: false,
          sttInstalled: false,
          ttsRunning: false,
          ttsInstalled: false,
        },
      }),
      "darwin",
    );

    const cloudRuntime = createTestTeamHubRuntime();
    cloudRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-media-policy",
      () =>
        Response.json({
          active_speech_provider: "cloud",
          live_supported: true,
          local_speech_available: false,
          local_speech_enabled: false,
          openai_key: { can_save: true, source: "tenant" },
          soniox_key: { can_save: true, source: "none" },
          voice_media_supported: false,
          xai_key: { can_save: true, source: "tenant" },
        }),
    );

    render(
      <TeamHubRuntimeProvider runtime={cloudRuntime}>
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

    // Cloud voice keys never surface in Skydive (which only uses local loopback sidecars)
    const sttRegion = screen.getByRole("region", {
      name: "Speech Input (STT)",
    });
    expect(within(sttRegion).getByText("Not configured")).toBeVisible();
    expect(within(sttRegion).queryByText(/xAI|OpenAI/i)).toBeNull();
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

    // Unconfigured BYOK & Local expand inline instead of jumping away to Settings › Models,
    // while top-right Model Settings remains a full-page link.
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
    await waitFor(() =>
      expect(screen.getAllByText("Not configured")).toHaveLength(2),
    );
    expect(screen.queryByRole("link", { name: /Configure/i })).toBeNull();
    expect(
      screen.getByRole("link", { name: /^Model Settings$/i }),
    ).toBeVisible();
    const unconfiguredByokToggle = screen.getByRole("button", {
      name: /BYOK/i,
      expanded: false,
    });
    const unconfiguredLocalToggle = screen.getByRole("button", {
      name: /Local/i,
      expanded: false,
    });
    fireEvent.click(unconfiguredByokToggle);
    expect(unconfiguredByokToggle).toHaveAttribute("aria-expanded", "true");
    fireEvent.click(unconfiguredLocalToggle);
    expect(unconfiguredLocalToggle).toHaveAttribute("aria-expanded", "true");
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
      screen.getByText(zhCN.skydiveSettings.byokProtocolLabel),
    ).toBeVisible();
    expect(screen.getByLabelText("API URL")).toBeVisible();
    expect(
      screen.getByDisplayValue("https://api.anthropic.com/v1"),
    ).toBeVisible();

    const zhLocalToggle = screen.getByRole("button", {
      name: new RegExp(zhCN.skydiveSettings.sourceLocal, "i"),
      expanded: false,
    });
    expect(zhLocalToggle).toHaveTextContent(
      zhCN.skydiveSettings.localModelsCount.replace("{count}", "2"),
    );
    fireEvent.click(zhLocalToggle);
    expect(screen.getByText(zhCN.skydiveSettings.modelLoaded)).toBeVisible();
    expect(screen.getByText(zhCN.skydiveSettings.modelNotLoaded)).toBeVisible();
  });

  it("guards unloaded local rows against stale baseUrl and preserves collapsible row a11y", async () => {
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
          ttsRunning: true,
          ttsInstalled: true,
        },
      }),
      "darwin",
    );

    const view1 = render(
      <MemoryRouter>
        <SkydiveSettingsPage />
      </MemoryRouter>,
    );

    const syncSttRegion = await screen.findByRole("region", {
      name: "Speech Input (STT)",
    });
    const syncTtsRegion = screen.getByRole("region", {
      name: "Voice Reply (TTS)",
    });
    expect(await within(syncSttRegion).findByText("Ready")).toBeVisible();
    expect(within(syncTtsRegion).getByText("On")).toBeVisible();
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
    view1.unmount();
  });

  it("edits decoupled Skydive BYOK inline without mutating Models, shows only downloaded Local/STT/TTS models, and enables spokenRepliesEnabled when a TTS model is selected", async () => {
    const { bridge } = installDesktopMock(
      makeStatus({
        configuredByok: {
          source: "byok",
          provider: "openai-compatible",
          protocol: "openai-chat",
          baseUrl: "https://api.example.com/v1",
          endpoint: "/chat/completions",
          model: "models-default-vlm",
          apiKeySaved: true,
          isOverride: false,
        },
        modelsByokConfigured: true,
        configuredLocalVision: undefined,
        configuredLocalVisionModels: [],
        localVisionAvailable: false,
        spokenRepliesEnabled: false,
      }),
      "darwin",
    );

    const actionCalls: Array<{ modelId: string; body: unknown }> = [];
    const modelSourceWrites: unknown[] = [];
    const voiceSettingsPatches: unknown[] = [];
    const ttsLoadCalls: unknown[] = [];
    const runtime = createTestTeamHubRuntime();
    runtime.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () =>
      Response.json({
        items: [
          {
            computer_id: "comp-mac-1",
            display_name: "Mac Studio",
            platform: "darwin",
            runtimes: [{ status: "ready", type: "pi" }],
            status: "online",
          },
        ],
      }),
    );
    runtime.server.on(
      "PUT",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/model-source",
      async ({ request }) => {
        modelSourceWrites.push(await request.json());
        return Response.json({ ok: true });
      },
    );
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models",
      () =>
        Response.json({
          available: true,
          computer: {
            computer_id: "comp-mac-1",
            display_name: "Mac Studio",
            status: "online",
          },
          models: [
            {
              model: {
                availability: { downloadable: true },
                capabilities: ["vision", "tool_use"],
                display_name: "Qwen 4 35B VL",
                fit: "unified",
                id: "qwen4-35b-vl:q4_k_xl",
                name: "Qwen 4 35B VL",
                quant: "Q4_K_XL",
                recommended: true,
                state: "idle",
                vision: true,
              },
            },
            {
              model: {
                availability: { downloadable: true },
                capabilities: ["vision"],
                display_name: "Gemma 3 12B VL",
                fit: "unified",
                id: "gemma3-12b-vl:q4_k_m",
                name: "Gemma 3 12B VL",
                quant: "Q4_K_M",
                recommended: false,
                state: "absent",
                vision: true,
              },
            },
            {
              model: {
                availability: { downloadable: true },
                capabilities: ["coding"],
                display_name: "Text Only Coder",
                fit: "unified",
                id: "coder-text-only:q4",
                name: "Text Only Coder",
                quant: "Q4",
                recommended: false,
                state: "idle",
                vision: false,
              },
            },
          ],
          observed_at: "2026-12-29T00:00:00Z",
          viewer_is_owner: true,
        }),
    );
    runtime.server.on(
      "POST",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/{modelId}/actions",
      async ({ params, request }) => {
        actionCalls.push({
          body: await request.json(),
          modelId: params.modelId ?? "",
        });
        return Response.json({ accepted: true });
      },
    );
    runtime.server.on("GET", "/v0/tenants/{tenantId}/voice-media-policy", () =>
      Response.json({
        active_speech_provider: "local",
        live_supported: true,
        local_speech_available: true,
        local_speech_enabled: true,
        openai_key: { can_save: true, source: "none" },
        soniox_key: { can_save: true, source: "none" },
        voice_media_supported: false,
        xai_key: { can_save: true, source: "none" },
      }),
    );
    runtime.server.on("GET", "/v0/tenants/{tenantId}/voice-settings", () =>
      Response.json({
        keep_loaded_seconds: 900,
        language: "auto",
        local_computer_id: "comp-mac-1",
        local_model_id: "sensevoice-small",
        silence_timeout_seconds: 0,
        speech_provider: "local",
        tts_auto_read_reply: false,
        tts_coexist_policy: "yield_to_llm",
        tts_engine: "local",
        tts_model_id: "kokoro-v1.0-int8",
        tts_show_read_button: true,
        tts_speed: 1,
        tts_voice: "zm_yunxi",
        tts_volume: 100,
        use_gpu: true,
      }),
    );
    runtime.server.on(
      "PUT",
      "/v0/tenants/{tenantId}/voice-settings",
      async ({ request }) => {
        const patch = (await request.json()) as Record<string, unknown>;
        voiceSettingsPatches.push(patch);
        return Response.json({
          keep_loaded_seconds: 900,
          language: "auto",
          local_computer_id: "comp-mac-1",
          local_model_id: "sensevoice-small",
          silence_timeout_seconds: 0,
          speech_provider: "local",
          tts_auto_read_reply: false,
          tts_coexist_policy: "yield_to_llm",
          tts_engine: "local",
          tts_model_id: "kokoro-v1.0-int8",
          tts_show_read_button: true,
          tts_speed: 1,
          tts_voice: "zm_yunxi",
          tts_volume: 100,
          use_gpu: true,
          ...patch,
        });
      },
    );
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-speech",
      () =>
        Response.json({
          available: true,
          computer: {
            computer_id: "comp-mac-1",
            display_name: "Mac Studio",
            status: "online",
          },
          models: [
            {
              active: true,
              disk_size_bytes: 240 * 1024 * 1024,
              gpu_supported: false,
              id: "sensevoice-small",
              language_count: 5,
              languages: ["zh", "en", "ja", "ko", "yue"],
              name: "SenseVoice Small",
              quality_rating: "fast-cjk",
              state: "loaded",
            },
            {
              active: false,
              disk_size_bytes: 1_500_000_000,
              gpu_supported: true,
              id: "whisper-large-v3-turbo",
              language_count: 99,
              name: "Whisper Large V3 Turbo",
              quality_rating: "high-multilingual",
              state: "absent",
            },
          ],
          remote: false,
          viewer_is_owner: true,
        }),
    );
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-tts",
      () =>
        Response.json({
          available: true,
          computer: {
            computer_id: "comp-mac-1",
            display_name: "Mac Studio",
            status: "online",
          },
          models: [
            {
              active: true,
              default_voice: "zm_yunxi",
              disk_size_bytes: 180 * 1024 * 1024,
              gpu_supported: false,
              id: "kokoro-v1.0-int8",
              language_count: 2,
              languages: ["en", "zh"],
              name: "Kokoro v1.0",
              quality_rating: "fast-cjk",
              state: "idle",
              voices: [
                { id: "zm_yunxi", language: "zh-CN", name: "Yunxi" },
                { id: "af_heart", language: "en-US", name: "Heart" },
              ],
            },
            {
              active: false,
              disk_size_bytes: 800 * 1024 * 1024,
              gpu_supported: true,
              id: "undownloaded-tts",
              language_count: 10,
              name: "Undownloaded TTS",
              quality_rating: "high-multilingual",
              state: "absent",
            },
          ],
          remote: false,
          viewer_is_owner: true,
        }),
    );
    runtime.server.on(
      "POST",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-tts/actions",
      async ({ request }) => {
        ttsLoadCalls.push(await request.json());
        return Response.json({ accepted: true });
      },
    );

    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    render(
      <QueryClientProvider client={queryClient}>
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
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );

    // Top-right Model Settings and Voice Settings links stay intact as escape hatches.
    expect(
      await screen.findByRole("link", { name: /^Model Settings$/i }),
    ).toHaveAttribute("href", "/t/tenant-northstar/settings/models");
    expect(
      screen.getByRole("link", { name: /^Voice Settings$/i }),
    ).toHaveAttribute("href", "/t/tenant-northstar/settings/voice");

    // 1. Expand BYOK inline -> pre-filled from Models, rejects query/hash URLs, editable & saves to Skydive prefs ONLY (never writes /model-source).
    fireEvent.click(
      screen.getByRole("button", { name: /BYOK/i, expanded: false }),
    );
    const byokRegion = screen.getByRole("region", { name: "BYOK" });
    const urlInput = within(byokRegion).getByLabelText("API URL");
    fireEvent.change(urlInput, {
      target: { value: "https://api.example.com/v1?foo=bar" },
    });
    expect(
      within(byokRegion).getByText(
        /Enter a valid http:\/\/ or https:\/\/ URL/i,
      ),
    ).toBeVisible();
    expect(
      within(byokRegion).getByRole("button", { name: "Save" }),
    ).toBeDisabled();
    fireEvent.change(urlInput, {
      target: { value: "https://api.example.com/v1/chat/completions" },
    });

    const modelInput = within(byokRegion).getByLabelText("Model");
    expect(modelInput).toHaveValue("models-default-vlm");
    fireEvent.change(modelInput, { target: { value: "skydive-custom-vlm" } });
    fireEvent.click(within(byokRegion).getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(bridge.updatePreferences).toHaveBeenCalledWith({
        byokOverride: {
          baseUrl: "https://api.example.com/v1",
          endpoint: "/chat/completions",
          model: "skydive-custom-vlm",
          protocol: "openai-chat",
          reuseSavedKey: true,
        },
        modelSource: "byok",
      }),
    );
    expect(modelSourceWrites).toEqual([]);

    // Reset to Model Settings clears override cleanly
    fireEvent.click(
      await within(byokRegion).findByRole("button", {
        name: "Reset to Model Settings",
      }),
    );
    await waitFor(() =>
      expect(bridge.updatePreferences).toHaveBeenCalledWith({
        byokOverride: null,
      }),
    );

    // 2. Expand Local inline -> shows ONLY downloaded vision models (excludes undownloaded Gemma 3 & text-only Coder), no Download/Unload buttons.
    fireEvent.click(
      screen.getByRole("button", { name: /Local/i, expanded: false }),
    );
    const localRegion = screen.getByRole("region", { name: "Local" });
    expect(await within(localRegion).findByText("Qwen 4 35B VL")).toBeVisible();
    expect(within(localRegion).queryByText("Gemma 3 12B VL")).toBeNull();
    expect(within(localRegion).queryByText("Text Only Coder")).toBeNull();
    expect(
      within(localRegion).queryByRole("button", { name: "Download" }),
    ).toBeNull();

    fireEvent.click(within(localRegion).getByRole("button", { name: "Load" }));
    await waitFor(() =>
      expect(actionCalls).toEqual([
        { body: { action: "load" }, modelId: "qwen4-35b-vl:q4_k_xl" },
      ]),
    );

    // 3. Expand Speech Input (STT) -> shows ONLY downloaded STT model (excludes undownloaded Whisper), zero Download/Delete buttons.
    fireEvent.click(
      screen.getByRole("button", { name: /Speech Input/i, expanded: false }),
    );
    const sttRegion = screen.getByRole("region", {
      name: "Speech Input (STT)",
    });
    expect(
      await within(sttRegion).findByText("SenseVoice Small"),
    ).toBeVisible();
    expect(within(sttRegion).queryByText(/Whisper Large/i)).toBeNull();
    expect(
      within(sttRegion).queryByRole("button", { name: /Download/i }),
    ).toBeNull();

    // 4. Expand Voice Reply (TTS) -> shows Off + ONLY downloaded TTS model (excludes undownloaded-tts).
    //    Selecting Kokoro activates it, loads it, AND enables spokenRepliesEnabled: true!
    fireEvent.click(
      screen.getByRole("button", { name: /Voice Reply/i, expanded: false }),
    );
    const ttsRegion = screen.getByRole("region", {
      name: "Voice Reply (TTS)",
    });
    const kokoroRadio = await within(ttsRegion).findByRole("radio", {
      name: /Kokoro v1\.0/i,
    });
    expect(within(ttsRegion).queryByText(/Undownloaded TTS/i)).toBeNull();
    expect(
      within(ttsRegion).queryByRole("button", { name: /Download/i }),
    ).toBeNull();
    fireEvent.click(kokoroRadio);
    await waitFor(() =>
      expect(bridge.updatePreferences).toHaveBeenCalledWith({
        spokenRepliesEnabled: true,
      }),
    );
    expect(voiceSettingsPatches.length).toBeGreaterThan(0);
    expect(ttsLoadCalls).toContainEqual({
      action: "load",
      model_id: "kokoro-v1.0-int8",
      use_gpu: true,
    });
    // Because kokoro-v1.0-int8 is still reported as idle while selected, Load button stays reachable
    expect(
      await within(ttsRegion).findByRole("button", { name: "Load" }),
    ).toBeVisible();
  });

  it("never falls back to a remote workstation when desktop computer bridge is unenrolled, and enforces pi_model active matching and owner gating", async () => {
    // Part 1: Desktop computer bridge is present and settled with no enrolled computerId,
    // while a remote online workstation exists in the tenant. Inline panels must NOT target comp-remote-1.
    installDesktopMock(
      makeStatus({
        configuredByok: {
          source: "byok",
          provider: "openai-compatible",
          protocol: "openai-chat",
          baseUrl: "https://api.example.com/v1",
          model: "gpt-5.4",
        },
        configuredLocalVision: undefined,
        configuredLocalVisionModels: [],
        speechReady: true,
        spokenRepliesEnabled: true,
        configuredVoice: {
          sttModel: "sensevoice-small",
          sttRunning: true,
          sttInstalled: true,
          ttsModel: "kokoro-v1.0-int8",
          ttsRunning: true,
          ttsInstalled: true,
          installedTtsModels: ["kokoro-v1.0-int8", "moss-tts-nano-100m"],
        },
      }),
      "darwin",
    );
    Object.assign(
      (window as { lingerDesktop?: Record<string, unknown> }).lingerDesktop!,
      {
        computer: {
          getStatus: vi.fn(async () => ({
            activeOperations: 0,
            bridge: "disconnected",
            computerId: undefined,
            runtime: "stopped",
          })),
          onStatus: () => () => {},
        },
      },
    );

    const targetedRemoteComputers: string[] = [];
    const remoteGuardRuntime = createTestTeamHubRuntime();
    remoteGuardRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers",
      () =>
        Response.json({
          items: [
            {
              computer_id: "comp-remote-1",
              display_name: "Remote Workstation",
              platform: "win32",
              runtimes: [{ status: "ready", type: "pi" }],
              status: "online",
            },
          ],
        }),
    );
    remoteGuardRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models",
      ({ params }) => {
        targetedRemoteComputers.push(params.computerId ?? "");
        return Response.json({
          available: true,
          computer: {
            computer_id: params.computerId,
            display_name: "Remote Workstation",
            status: "online",
          },
          models: [],
          observed_at: "2026-12-29T00:00:00Z",
          viewer_is_owner: true,
        });
      },
    );
    remoteGuardRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-speech",
      ({ params }) => {
        targetedRemoteComputers.push(params.computerId ?? "");
        return Response.json({
          available: true,
          computer: {
            computer_id: params.computerId,
            display_name: "Remote Workstation",
            status: "online",
          },
          models: [],
          remote: false,
          viewer_is_owner: true,
        });
      },
    );
    remoteGuardRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-tts",
      ({ params }) => {
        targetedRemoteComputers.push(params.computerId ?? "");
        return Response.json({
          available: true,
          computer: {
            computer_id: params.computerId,
            display_name: "Remote Workstation",
            status: "online",
          },
          models: [],
          remote: false,
          viewer_is_owner: true,
        });
      },
    );
    remoteGuardRuntime.server.on(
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
    remoteGuardRuntime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-settings",
      () =>
        Response.json({
          keep_loaded_seconds: 900,
          language: "auto",
          local_computer_id: "comp-remote-1",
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

    const guardView = render(
      <QueryClientProvider
        client={
          new QueryClient({ defaultOptions: { queries: { retry: false } } })
        }
      >
        <TeamHubRuntimeProvider runtime={remoteGuardRuntime}>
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
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );

    expect(
      await screen.findByRole("heading", { level: 1, name: "Skydive" }),
    ).toBeVisible();
    fireEvent.click(
      screen.getByRole("button", { name: /BYOK/i, expanded: false }),
    );
    // BYOK form works locally without touching comp-remote-1
    expect(
      await screen.findByDisplayValue("https://api.example.com/v1"),
    ).toBeVisible();

    fireEvent.click(
      screen.getByRole("button", { name: /Local/i, expanded: false }),
    );
    const guardLocalRegion = screen.getByRole("region", { name: "Local" });
    expect(
      await within(guardLocalRegion).findByRole("link", {
        name: "Model Settings",
      }),
    ).toHaveAttribute("href", "/t/tenant-northstar/settings/models");

    // Expanding Speech Input (STT) and Voice Reply (TTS) while unenrolled MUST NOT touch comp-remote-1,
    // and fallback TTS exposes only Off + active model (never fake switching radios for other installed models) + Voice Settings link!
    fireEvent.click(
      screen.getByRole("button", { name: /Speech Input/i, expanded: false }),
    );
    const guardSttRegion = screen.getByRole("region", {
      name: "Speech Input (STT)",
    });
    expect(
      await within(guardSttRegion).findByRole("radio", {
        name: /sensevoice-small/i,
      }),
    ).toBeVisible();

    fireEvent.click(
      screen.getByRole("button", { name: /Voice Reply/i, expanded: false }),
    );
    const guardTtsRegion = screen.getByRole("region", {
      name: "Voice Reply (TTS)",
    });
    expect(
      await within(guardTtsRegion).findByRole("radio", { name: /^Off/i }),
    ).toBeVisible();
    expect(
      within(guardTtsRegion).getByRole("radio", { name: /kokoro-v1\.0-int8/i }),
    ).toBeVisible();
    expect(
      within(guardTtsRegion).queryByRole("radio", {
        name: /moss-tts-nano-100m/i,
      }),
    ).toBeNull();
    expect(
      within(guardTtsRegion).getByRole("link", { name: "Voice Settings" }),
    ).toHaveAttribute("href", "/t/tenant-northstar/settings/voice");
    expect(targetedRemoteComputers).toEqual([]);
    guardView.unmount();

    // Part 2: Enrolled local desktop computer, viewer_is_owner=false, active local model matches short pi_model.
    installDesktopMock(
      makeStatus({
        modelSource: "local-downloaded",
        selectedLocalModelId: "qwen4-35b-vl",
        configuredLocalVision: {
          source: "local-downloaded",
          id: "qwen4-35b-vl",
          displayName: "Qwen 4 35B VL",
          provider: "openai-compatible",
          baseUrl: "http://127.0.0.1:11435/v1",
          model: "qwen4-35b-vl",
          loaded: true,
        },
        configuredLocalVisionModels: [
          {
            source: "local-downloaded",
            id: "qwen4-35b-vl",
            displayName: "Qwen 4 35B VL",
            provider: "openai-compatible",
            baseUrl: "http://127.0.0.1:11435/v1",
            model: "qwen4-35b-vl",
            loaded: true,
          },
        ],
        activeModel: {
          source: "local-downloaded",
          provider: "openai-compatible",
          baseUrl: "http://127.0.0.1:11435/v1",
          model: "qwen4-35b-vl",
        },
        speechReady: false,
        speechInstalled: false,
        spokenRepliesEnabled: false,
        configuredVoice: {
          sttRunning: false,
          sttInstalled: false,
          ttsRunning: false,
          ttsInstalled: false,
        },
      }),
      "darwin",
    );
    Object.assign(
      (window as { lingerDesktop?: Record<string, unknown> }).lingerDesktop!,
      {
        computer: {
          getStatus: vi.fn(async () => ({
            activeOperations: 0,
            bridge: "connected",
            computerId: "comp-local-mac",
            runtime: "ready",
          })),
          onStatus: () => () => {},
        },
      },
    );

    const runtime = createTestTeamHubRuntime();
    runtime.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () =>
      Response.json({
        items: [
          {
            computer_id: "comp-local-mac",
            display_name: "This Mac",
            platform: "darwin",
            runtimes: [{ status: "ready", type: "pi" }],
            status: "online",
          },
        ],
      }),
    );
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models",
      () =>
        Response.json({
          available: true,
          computer: {
            computer_id: "comp-local-mac",
            display_name: "This Mac",
            status: "online",
          },
          models: [
            {
              model: {
                availability: { downloadable: true },
                capabilities: ["vision"],
                display_name: "Qwen 4 35B VL",
                fit: "unified",
                id: "qwen4-35b-vl:q4_k_xl",
                name: "Qwen 4 35B VL",
                pi_model: "local/qwen4-35b-vl",
                quant: "Q4_K_XL",
                recommended: true,
                state: "loaded",
                vision: true,
              },
            },
            {
              model: {
                availability: { downloadable: true },
                capabilities: ["vision"],
                display_name: "Gemma 3 12B VL",
                fit: "unified",
                id: "gemma3-12b-vl:q4_k_m",
                name: "Gemma 3 12B VL",
                quant: "Q4_K_M",
                recommended: false,
                state: "idle",
                vision: true,
              },
            },
          ],
          observed_at: "2026-12-29T00:00:00Z",
          viewer_is_owner: false,
        }),
    );

    render(
      <QueryClientProvider
        client={
          new QueryClient({ defaultOptions: { queries: { retry: false } } })
        }
      >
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
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );

    // Local row expands: pi_model short ID matches Active, and non-owner hides Load buttons
    fireEvent.click(
      await screen.findByRole("button", { name: /Local/i, expanded: false }),
    );
    const localRegion = screen.getByRole("region", { name: "Local" });
    expect(
      await within(localRegion).findByRole("button", {
        name: "Qwen 4 35B VL (Active)",
      }),
    ).toHaveAttribute("aria-pressed", "true");
    expect(
      within(localRegion).queryByRole("button", { name: "Unload" }),
    ).toBeNull();
    expect(
      within(localRegion).queryByRole("button", { name: "Load" }),
    ).toBeNull();
  });

  it("exposes Load button for idle local STT models and Loading state while starting", async () => {
    const { bridge } = installDesktopMock(
      makeStatus({
        speechEnabled: true,
        speechReady: false,
        speechInstalled: true,
        spokenRepliesEnabled: true,
        configuredVoice: {
          sttModel: "sensevoice-small",
          sttRunning: false,
          sttInstalled: true,
          installedSttModels: ["sensevoice-small"],
          ttsModel: "kokoro-v1.0-int8",
          ttsRunning: false,
          ttsInstalled: true,
          installedTtsModels: ["kokoro-v1.0-int8"],
        },
      }),
      "darwin",
    );

    let sttModelState: "idle" | "loading" = "idle";
    const sttActionCalls: unknown[] = [];
    const runtime = createTestTeamHubRuntime();
    runtime.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () =>
      Response.json({
        items: [
          {
            computer_id: "comp-mac-1",
            display_name: "Mac Studio",
            platform: "darwin",
            runtimes: [{ status: "ready", type: "pi" }],
            status: "online",
          },
        ],
      }),
    );
    runtime.server.on("GET", "/v0/tenants/{tenantId}/voice-settings", () =>
      Response.json({
        keep_loaded_seconds: 900,
        language: "auto",
        local_computer_id: "comp-mac-1",
        local_model_id: "sensevoice-small",
        silence_timeout_seconds: 0,
        speech_provider: "local",
        tts_auto_read_reply: false,
        tts_coexist_policy: "yield_to_llm",
        tts_engine: "local",
        tts_model_id: "kokoro-v1.0-int8",
        tts_show_read_button: true,
        tts_speed: 1,
        tts_voice: "zm_yunxi",
        tts_volume: 100,
        use_gpu: true,
      }),
    );
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-speech",
      () =>
        Response.json({
          available: true,
          computer: {
            computer_id: "comp-mac-1",
            display_name: "Mac Studio",
            status: "online",
          },
          config: { model_id: "sensevoice-small" },
          models: [
            {
              active: true,
              disk_size_bytes: 240 * 1024 * 1024,
              gpu_supported: false,
              id: "sensevoice-small",
              language_count: 5,
              languages: ["zh", "en", "ja", "ko", "yue"],
              name: "SenseVoice Small",
              quality_rating: "fast-cjk",
              state: sttModelState,
            },
          ],
          remote: false,
          viewer_is_owner: true,
        }),
    );
    runtime.server.on(
      "POST",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-speech/actions",
      async ({ request }) => {
        sttActionCalls.push(await request.json());
        sttModelState = "loading";
        return Response.json({ accepted: true });
      },
    );

    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    render(
      <QueryClientProvider client={queryClient}>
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
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );

    const sttRegion = await screen.findByRole("region", {
      name: "Speech Input (STT)",
    });
    const ttsRegion = screen.getByRole("region", {
      name: "Voice Reply (TTS)",
    });
    expect(within(sttRegion).getByText("Standby")).toBeVisible();
    expect(within(ttsRegion).getByText("Needs speech input")).toBeVisible();

    fireEvent.click(
      within(sttRegion).getByRole("button", {
        name: /Speech Input/i,
        expanded: false,
      }),
    );
    const sttRadio = await within(sttRegion).findByRole("radio", {
      name: /SenseVoice Small/i,
    });
    expect(sttRadio).toHaveAttribute("aria-checked", "true");
    const loadButton = within(sttRegion).getByRole("button", { name: "Load" });
    expect(loadButton).toBeVisible();

    fireEvent.click(loadButton);
    await waitFor(() =>
      expect(sttActionCalls).toEqual([
        { action: "load", model_id: "sensevoice-small", use_gpu: true },
      ]),
    );
    expect(bridge.updatePreferences).toHaveBeenCalledWith({
      speechEnabled: true,
    });
    expect(await within(sttRegion).findByText("Loading…")).toBeVisible();
  });
});
