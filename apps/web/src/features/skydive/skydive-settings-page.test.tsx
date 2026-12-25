import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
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
    modelSource: "auto",
    activeModelSourceMode: "byok",
    modelStatus: "ready",
    activeModel: {
      source: "byok",
      provider: "anthropic",
      protocol: "anthropic",
      baseUrl: "https://anthropic-proxy.example.com",
      model: "claude-sonnet-4-6",
    },
    capabilities: ["capture", "input", "audio", "hotkey"],
    byokAvailable: true,
    localVisionAvailable: true,
    speechEnabled: true,
    speechReady: true,
    speechInstalled: true,
    sileroVadReady: true,
    launcherShortcut: defaultShortcut,
    permissions:
      platform === "win32"
        ? {
            screen_recording: "granted",
            accessibility: "granted",
            microphone: "not_determined",
            relaunch_required: false,
          }
        : {
            screen_recording: "denied",
            accessibility: "denied",
            microphone: "not_determined",
            relaunch_required: true,
          },
    bundleSource: "store",
    bundleVersion: "0.4.0",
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
      current = {
        ...current,
        ...(patch.mode ? { mode: patch.mode } : {}),
        ...(patch.modelSource ? { modelSource: patch.modelSource } : {}),
        ...(patch.speechEnabled !== undefined
          ? { speechEnabled: patch.speechEnabled }
          : {}),
        ...(patch.launcherShortcut
          ? { launcherShortcut: patch.launcherShortcut }
          : {}),
      };
      return current;
    }),
    requestPermission: vi.fn(async () => current.permissions),
    openTrigger: vi.fn(async () => current),
    hide: vi.fn(async () => current),
    stop: vi.fn(async () => current),
  };

  Object.assign(window, {
    lingerDesktop: {
      platform,
      skydive: bridge,
      ...(platform === "darwin" ? { permissions: { act: relaunchAct } } : {}),
    },
  });

  return { bridge, relaunchAct };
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
  it("renders macOS TCC permissions, Relaunch Linger, 2-mode Drive/Guide (no Dry-run), and activeModelSourceMode Auto label", async () => {
    const { bridge, relaunchAct } = installDesktopMock(
      makeStatus({
        platform: "darwin",
        activeModelSourceMode: "local",
      }),
      "darwin",
    );

    render(
      <MemoryRouter>
        <SkydiveSettingsPage />
      </MemoryRouter>,
    );

    expect(
      await screen.findByRole("heading", { level: 1, name: "Skydive" }),
    ).toBeVisible();
    expect(screen.getByText("v0.4.0 · hot-updated")).toBeVisible();
    expect(
      screen.getByRole("button", { name: "Auto (Local → BYOK)" }),
    ).toBeVisible();
    expect(screen.getByText(/BYOK · anthropic ·/)).toBeVisible();

    // Only Drive & Guide modes (Dry-run removed)
    expect(screen.getByRole("button", { name: "Drive" })).toBeVisible();
    expect(screen.getByRole("button", { name: "Guide" })).toBeVisible();
    expect(screen.queryByRole("button", { name: /dry-run/i })).toBeNull();

    // macOS formatted shortcut + TCC permissions + Relaunch Linger
    expect(screen.getByText("⌘ ⇧ Space")).toBeVisible();
    expect(
      screen.getByRole("heading", { level: 2, name: "System Permissions" }),
    ).toBeVisible();
    expect(screen.getByText("Screen Recording")).toBeVisible();
    expect(screen.getByText("Accessibility")).toBeVisible();
    expect(screen.getAllByRole("button", { name: "Request" })).toHaveLength(3);

    fireEvent.click(screen.getByRole("button", { name: "Relaunch Linger" }));
    expect(relaunchAct).toHaveBeenCalledWith({
      action: "relaunch",
      subject: "linger",
    });

    fireEvent.click(screen.getByRole("button", { name: "Guide" }));
    await waitFor(() =>
      expect(bridge.updatePreferences).toHaveBeenCalledWith({ mode: "guide" }),
    );
  });

  it("renders Windows Desktop Runtime (WGC, Win32/UIA UIPI, WASAPI ms-settings links, AEC3 badge) without Relaunch Linger or TCC Request", async () => {
    const { bridge } = installDesktopMock(
      makeStatus({
        platform: "win32",
        capabilities: [
          "capture",
          "input",
          "audio",
          "audio.aec3_verified_v1",
          // omit "hotkey" to verify conflict badge
        ],
      }),
      "win32",
    );

    render(
      <MemoryRouter>
        <SkydiveSettingsPage />
      </MemoryRouter>,
    );

    expect(
      await screen.findByRole("heading", { level: 2, name: "Desktop Runtime" }),
    ).toBeVisible();
    expect(
      screen.queryByRole("button", { name: "Relaunch Linger" }),
    ).toBeNull();
    expect(screen.queryByRole("button", { name: "Request" })).toBeNull();

    expect(screen.getByText("Screen Capture (WGC)")).toBeVisible();
    expect(screen.getByText("Desktop Input (Win32 / UIA)")).toBeVisible();
    expect(
      screen.getByText(/Administrator \/ UAC-elevated windows/i),
    ).toBeVisible();
    expect(screen.getByText("Microphone (WASAPI 24kHz)")).toBeVisible();
    expect(screen.getByText("Check privacy or device")).toBeVisible();
    expect(screen.getAllByText("WebRTC AEC3").length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText("Ctrl + Shift + Space")).toBeVisible();
    expect(screen.getByText("Shortcut conflict")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Microphone Privacy" }));
    await waitFor(() =>
      expect(bridge.requestPermission).toHaveBeenCalledWith(
        "microphone",
        "open_settings",
      ),
    );

    fireEvent.click(screen.getByRole("button", { name: "Sound Settings" }));
    await waitFor(() =>
      expect(bridge.requestPermission).toHaveBeenCalledWith(
        "microphone",
        "open_sound_settings",
      ),
    );
  });

  it("captures Ctrl+Alt+Space, cancels on Escape, rejects bare keys, and resets to default in ShortcutRecorder", async () => {
    const { bridge } = installDesktopMock(
      makeStatus({ platform: "win32" }),
      "win32",
    );

    render(
      <MemoryRouter>
        <SkydiveSettingsPage />
      </MemoryRouter>,
    );

    const recordBtn = await screen.findByRole("button", {
      name: "Record Shortcut",
    });
    fireEvent.click(recordBtn);
    expect(
      screen.getByRole("button", { name: /Press keys… \(Esc to cancel\)/ }),
    ).toBeVisible();

    // Bare key without modifier is rejected
    fireEvent.keyDown(window, { key: "k", code: "KeyK" });
    expect(bridge.updatePreferences).not.toHaveBeenCalled();
    expect(screen.getByText(/Include Command, Ctrl, or Alt/i)).toBeVisible();

    // Escape cancels recording
    fireEvent.keyDown(window, { key: "Escape" });
    expect(
      screen.getByRole("button", { name: "Record Shortcut" }),
    ).toBeVisible();
    expect(screen.queryByRole("button", { name: "Reset" })).toBeNull();

    // Record Ctrl+Alt+Space
    fireEvent.click(screen.getByRole("button", { name: "Record Shortcut" }));
    fireEvent.keyDown(window, {
      key: " ",
      code: "Space",
      ctrlKey: true,
      altKey: true,
    });

    await waitFor(() =>
      expect(bridge.updatePreferences).toHaveBeenCalledWith({
        launcherShortcut: "Ctrl+Alt+Space",
      }),
    );
    expect(await screen.findByText("Ctrl + Alt + Space")).toBeVisible();

    // Reset restores Ctrl+Shift+Space
    const resetBtn = screen.getByRole("button", { name: "Reset" });
    fireEvent.click(resetBtn);
    await waitFor(() =>
      expect(bridge.updatePreferences).toHaveBeenCalledWith({
        launcherShortcut: "Ctrl+Shift+Space",
      }),
    );
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Reset" })).toBeNull(),
    );
  });

  it("localizes Windows Desktop Runtime in zh-CN and hides Settings › Skydive nav link on Linux", async () => {
    installDesktopMock(makeStatus({ platform: "win32" }), "win32");
    await act(() => setLanguage("zh-CN"));

    const view = render(
      <MemoryRouter>
        <SkydiveSettingsPage />
      </MemoryRouter>,
    );

    expect(
      await screen.findByRole("heading", { level: 2, name: "桌面运行环境" }),
    ).toBeVisible();
    expect(screen.getByText("屏幕采集（WGC）")).toBeVisible();
    expect(
      screen.getByText(/受系统 UIPI 保护会自动暂停输入并对密码框涂黑脱敏/),
    ).toBeVisible();
    expect(screen.getByRole("button", { name: "麦克风隐私" })).toBeVisible();
    expect(screen.getByRole("button", { name: "声音设置" })).toBeVisible();
    view.unmount();

    await act(() => setLanguage("en"));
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
    expect(
      within(winSectionNav).getByRole("link", { name: "Skydive" }),
    ).toBeVisible();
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
});
