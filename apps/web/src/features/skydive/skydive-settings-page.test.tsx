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
      const nextActive =
        nextSource === "local-downloaded"
          ? current.configuredLocalVision
          : current.configuredByok;
      current = {
        ...current,
        ...(patch.mode ? { mode: patch.mode } : {}),
        ...(patch.modelSource ? { modelSource: patch.modelSource } : {}),
        ...(patch.localModelId
          ? { selectedLocalModelId: patch.localModelId }
          : {}),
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
      name: "Record",
    });
    fireEvent.click(recordBtn);
    expect(
      screen.getByRole("button", { name: /Press keys… \(Esc to cancel\)/ }),
    ).toBeVisible();

    fireEvent.keyDown(window, { key: "k", code: "KeyK" });
    expect(bridge.updatePreferences).not.toHaveBeenCalled();
    expect(screen.getByText(/Include Command, Ctrl, or Alt/i)).toBeVisible();

    fireEvent.keyDown(window, { key: "Escape" });
    expect(screen.getByRole("button", { name: "Record" })).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Record" }));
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

    // Disable hotkey ("None")
    fireEvent.click(screen.getByRole("button", { name: "None" }));
    await waitFor(() =>
      expect(bridge.updatePreferences).toHaveBeenCalledWith({
        launcherShortcut: "none",
      }),
    );
    expect(await screen.findByText("None")).toBeVisible();

    // Reset restores default shortcut
    fireEvent.click(screen.getByRole("button", { name: "Reset" }));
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
});
