import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { describe, expect, it, vi } from "vitest";

import { TeamHubError } from "@/features/teamhub/teamhub-error";
import {
  TeamHubRuntimeProvider,
  type TeamHubRuntime,
} from "@/features/teamhub/teamhub-runtime";

import * as clipboard from "@/lib/clipboard";

import { ChannelsSettingsPage } from "./channels-settings-page";

function renderPage(
  api: Record<string, ReturnType<typeof vi.fn>>,
  initialEntry = "/settings/channels",
  items: object[] = [],
) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const runtime = {
    client: { api, listTenantLocalComputers: async () => ({ items }) },
  } as unknown as TeamHubRuntime;
  return render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <Routes>
            <Route
              path="/t/:tenantId/settings/channels"
              element={<ChannelsSettingsPage />}
            />
            <Route
              path="/settings/channels"
              element={<ChannelsSettingsPage />}
            />
          </Routes>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>
    </MemoryRouter>,
  );
}

describe("ChannelsSettingsPage", () => {
  it.each([
    ["", "offline", "other"],
    ["", "online", "bound"],
    ["?open=plugin.demo.chat&computer=other", "online", "other"],
  ])(
    "turns a paused channel on for %s with its Computer %s",
    async (query, status, expected) => {
      const channel = (id: string) => ({
        id,
        source: "local",
        enabled: true,
        fingerprint: id + "-fp",
        channels: [{ id: "chat", name: id, status: "pairable" }],
      });
      const api = {
        GET: vi.fn(async () => ({
          data: {
            available: true,
            supported_providers: [],
            bindings: [
              {
                id: "binding",
                provider: "plugin.demo.chat",
                computer_id: "bound",
                fingerprint: "previous-package",
                enabled: false,
                runtime_status: "disconnected",
              },
            ],
          },
        })),
        POST: vi.fn(async () => ({
          data: {
            pairing_id: "p",
            status: "failed",
            provider: "plugin.demo.chat",
          },
        })),
        PATCH: vi.fn(async () => ({ data: {} })),
      };
      renderPage(api, "/t/test/settings/channels" + query, [
        {
          computer_id: "other",
          status: "online",
          local_plugins: [channel("demo")],
        },
        { computer_id: "bound", status, local_plugins: [channel("demo")] },
        {
          computer_id: "third",
          status: "online",
          local_plugins: [channel("separate")],
        },
      ]);
      expect(
        await screen.findByRole("switch", { name: "Use separate" }),
      ).toBeEnabled();
      fireEvent.click(screen.getByRole("switch", { name: "Use demo" }));
      if (expected === "bound") {
        // The Computer decides whether an updated plugin keeps its login.
        await waitFor(() =>
          expect(api.PATCH).toHaveBeenCalledWith("/v0/channels/{provider}", {
            params: { path: { provider: "plugin.demo.chat" } },
            body: { enabled: true },
          }),
        );
        expect(api.POST).not.toHaveBeenCalled();
        return;
      }
      await waitFor(() =>
        expect(api.POST).toHaveBeenCalledWith(
          "/v0/channels/{provider}/pairings",
          expect.objectContaining({
            params: {
              path: { provider: "plugin.demo.chat" },
              query: {
                computer_id: expected,
                fingerprint: "demo-fp",
                language: "en",
              },
            },
          }),
        ),
      );
    },
  );

  it("renders the plugin view and submits only the selected opaque response", async () => {
    vi.useFakeTimers();
    try {
      const view = (status: string, ...parts: object[]) => ({
        data: {
          pairing_id: "sample",
          provider: "sample",
          status,
          challenge: { type: "view", components: parts },
        },
      });
      const choice = {
        type: "confirm",
        label: "Continue?",
        value: "Target",
        options: [
          { label: "Use", value: "opaque-a" },
          { label: "Skip", value: "opaque-b" },
        ],
      };
      const steps = [
        view("waiting", {
          type: "notice",
          label: "Try another account",
          tone: "error",
        }),
        view("waiting_action", choice),
        view("waiting_action", {
          ...choice,
          options: [
            { label: "Use", value: "opaque-c" },
            { label: "Skip", value: "opaque-d" },
          ],
        }),
      ];
      const api = {
        GET: vi.fn(async (path: string) =>
          path.includes("/pairings/")
            ? steps.shift()
            : {
                data: {
                  available: true,
                  supported_providers: ["sample"],
                  bindings: [],
                },
              },
        ),
        POST: vi
          .fn()
          .mockResolvedValueOnce(
            view(
              "waiting",
              { type: "qr", value: "linked" },
              {
                type: "notice",
                label: "Default",
                translations: { en: "Scan here", "en-US": "Scan here" },
              },
            ),
          )
          .mockResolvedValueOnce(
            view("waiting", { type: "notice", label: "Waiting" }),
          )
          .mockResolvedValueOnce(
            view("waiting_action", {
              type: "select",
              label: "Workspace",
              options: [{ label: "Design", value: "ws-1" }],
            }),
          )
          .mockResolvedValueOnce(
            view("waiting_action", {
              type: "input",
              label: "Access token",
              secret: true,
            }),
          )
          .mockRejectedValueOnce(new Error("Offline"))
          .mockResolvedValueOnce({
            data: {
              pairing_id: "sample",
              provider: "sample",
              status: "confirmed",
            },
          }),
      };
      renderPage(api);
      const advance = (ms: number) =>
        act(async () => {
          await vi.advanceTimersByTimeAsync(ms);
        });
      const click = async (name: string) => {
        fireEvent.click(screen.getByRole("button", { name }));
        await advance(0);
      };
      await advance(0);
      fireEvent.click(screen.getByRole("switch", { name: "Use sample" }));
      await advance(0);
      expect(
        screen.getByRole("img", { name: "sample pairing QR code" }),
      ).toBeVisible();
      expect(screen.getByText("Scan here")).toBeVisible();
      await advance(1600);
      expect(screen.queryByRole("img")).toBeNull();
      expect(screen.getByText("Try another account")).toBeVisible();
      await advance(1600);
      expect(screen.getByText("Target")).toBeVisible();
      await click("Skip");
      expect(screen.getByText("Waiting")).toBeVisible();
      await advance(1600);
      await click("Use");
      fireEvent.change(screen.getByRole("combobox", { name: "Workspace" }), {
        target: { value: "ws-1" },
      });
      await click("Continue");
      const input = screen.getByLabelText("Access token");
      expect(input).toHaveAttribute("type", "password");
      expect(input).toHaveValue("");
      fireEvent.change(input, { target: { value: "  local-test-input  " } });
      await click("Continue");
      expect(input).toHaveValue("  local-test-input  ");
      await click("Continue");
      expect(
        api.POST.mock.calls.slice(1).map((call) => call[1].body.verify_code),
      ).toEqual([
        "opaque-b",
        "opaque-c",
        "ws-1",
        "  local-test-input  ",
        "  local-test-input  ",
      ]);
      expect(screen.queryByLabelText("Access token")).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it.each([
    {
      name: "a code only for scanning",
      parts: [{ type: "qr", value: "https://example.org/pair" }],
      env: [],
      copy: 0,
      settings: undefined,
    },
    {
      name: "a code with a link and a saved token",
      parts: [
        { type: "qr", value: "https://example.org/pair" },
        { type: "link", value: "https://example.org/pair" },
      ],
      env: [{ key: "DEMO_TOKEN" }],
      copy: 1,
      settings: "/t/test/settings/plugins?computer=mac&plugin=demo",
    },
  ])(
    "offers what a local plugin supports for $name",
    async ({ parts, env, copy, settings }) => {
      const provider = "plugin.demo.chat";
      const session = {
        pairing_id: "pair_demo",
        provider,
        status: "waiting",
        challenge: { type: "view", components: parts },
      };
      const api = {
        GET: vi.fn(async (path: string) => ({
          data: path.includes("/pairings/")
            ? session
            : { available: true, supported_providers: [], bindings: [] },
        })),
        POST: vi.fn(async () => ({ data: session })),
      };
      renderPage(api, "/t/test/settings/channels", [
        {
          computer_id: "mac",
          status: "online",
          local_plugins: [
            {
              id: "demo",
              source: "local",
              enabled: true,
              fingerprint: "demo-fp",
              allowed_env: env,
              channels: [{ id: "chat", name: "Demo", status: "pairable" }],
            },
          ],
        },
      ]);
      const toggle = await screen.findByRole("switch", { name: "Use Demo" });
      await waitFor(() => expect(toggle).toBeEnabled());
      fireEvent.click(toggle);
      await screen.findByRole("img", { name: "Demo pairing QR code" });
      expect(
        screen.queryAllByRole("button", { name: "Copy link" }),
      ).toHaveLength(copy);
      expect(
        screen
          .queryByRole("link", { name: "Plugin settings" })
          ?.getAttribute("href"),
      ).toBe(settings);
    },
  );

  it.each([
    { name: "alone", rest: [], retry: true },
    {
      name: "beside a link",
      rest: [{ type: "link", value: "https://example.org/pair" }],
      retry: false,
    },
    {
      name: "beside an input",
      rest: [{ type: "input", label: "Number" }],
      retry: false,
    },
  ])("offers a new attempt for an error $name: $retry", async (sample) => {
    const provider = "plugin.demo.chat";
    const view = (...components: object[]) => ({
      data: {
        pairing_id: "pair_demo",
        provider,
        status: "waiting",
        challenge: { type: "view", components },
      },
    });
    const refused = { type: "notice", tone: "error", label: "Refused" };
    const api = {
      GET: vi.fn(async (path: string) =>
        path.includes("/pairings/")
          ? view(refused, ...sample.rest)
          : {
              data: {
                available: true,
                supported_providers: [],
                bindings: [
                  {
                    id: "imc_demo",
                    provider,
                    computer_id: "mac",
                    enabled: true,
                    runtime_status: "connected",
                  },
                ],
              },
            },
      ),
      POST: vi
        .fn()
        .mockResolvedValueOnce(view(refused, ...sample.rest))
        .mockResolvedValue(view({ type: "notice", label: "Second attempt" })),
    };
    renderPage(api, `/t/test/settings/channels?open=${provider}`, [
      {
        computer_id: "mac",
        display_name: "Studio",
        status: "online",
        local_plugins: [
          {
            id: "demo",
            source: "local",
            enabled: true,
            fingerprint: "demo-fp",
            channels: [{ id: "chat", name: "Demo", status: "pairable" }],
          },
        ],
      },
    ]);
    expect(await screen.findByText("Pair again on Studio.")).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Reconnect" }));
    expect(await screen.findByText("Refused")).toBeVisible();
    const retry = screen.queryByRole("button", { name: "Try again" });
    expect(Boolean(retry)).toBe(sample.retry);
    if (!retry) return;
    fireEvent.click(retry);
    expect(await screen.findByText("Second attempt")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
  });

  it("renders an unknown server plugin and its browser challenge without opening it automatically", async () => {
    const api = {
      GET: vi.fn(async () => ({
        data: {
          available: true,
          supported_providers: ["sample"],
          plugins: [
            {
              id: "sample",
              name: "Test Inbox",
              capabilities: ["text", "file"],
              max_text_chars: 1024,
            },
          ],
          bindings: [],
        },
      })),
      POST: vi.fn(async () => ({
        data: {
          pairing_id: "session",
          provider: "sample",
          status: "waiting_browser",
          challenge: { type: "url", value: "https://example.org/login" },
        },
      })),
    };
    renderPage(api);
    fireEvent.click(
      await screen.findByRole("switch", { name: "Use Test Inbox" }),
    );
    expect(
      await screen.findByRole("link", { name: /example.org/ }),
    ).toHaveAttribute("href", "https://example.org/login");
    expect(screen.queryByRole("img")).toBeNull();
    expect(screen.queryByText("WeChat")).toBeNull();
  });
  it("shows both WeChat and iMessage cards together on desktop and lets users pair WeChat via QR", async () => {
    const win = window as unknown as { lingerDesktop?: unknown };
    const previous = Object.getOwnPropertyDescriptor(win, "lingerDesktop");
    win.lingerDesktop = {
      imessage: {
        getStatus: vi.fn(async () => ({
          enabled: true,
          handles: ["me@icloud.com"],
          runtime: "ready",
          fullDisk: "granted",
          messagesAutomation: "granted",
          iMessageSignedIn: "yes",
          iMessageAccount: "mac@icloud.com",
          ready: true,
          bridge: "running",
        })),
        onStatus: vi.fn(() => () => {}),
        set: vi.fn(),
        act: vi.fn(),
      },
    };
    const api = {
      GET: vi.fn(async () => ({
        data: {
          available: true,
          supported_providers: ["wechat"],
          plugins: [
            {
              id: "wechat",
              name: "WeChat",
              capabilities: ["text"],
              max_text_chars: 3800,
            },
          ],
          bindings: [],
        },
      })),
      POST: vi.fn(async () => ({
        data: {
          pairing_id: "pair_1",
          provider: "wechat",
          status: "waiting_scan",
          qr_code_url: "https://ilinkai.weixin.qq.com/qr/test",
        },
      })),
      PATCH: vi.fn(),
      DELETE: vi.fn(),
    };
    try {
      renderPage(api);
      expect(
        await screen.findByRole("heading", { name: "Channels" }),
      ).toBeVisible();
      expect(screen.getByText("WeChat")).toBeVisible();
      expect(
        await screen.findByRole("switch", { name: "Use iMessage" }),
      ).toBeChecked();
      expect(screen.getByText("mac@icloud.com")).toBeVisible();

      const expand = screen.getAllByRole("button", {
        name: /iMessage/i,
        expanded: false,
      })[0]!;
      fireEvent.click(expand);
      expect(expand).toHaveAttribute("aria-expanded", "true");
      expect(screen.getByText("me@icloud.com")).toBeInTheDocument();

      expect(screen.queryByRole("button", { name: "Connect" })).toBeNull();
      expect(screen.queryAllByRole("button", { name: /WeChat/i })).toEqual([]);

      const weChatSwitch = screen.getByRole("switch", { name: "Use WeChat" });
      expect(weChatSwitch).not.toBeChecked();
      await waitFor(() => expect(weChatSwitch).toBeEnabled());
      fireEvent.click(weChatSwitch);
      expect(
        await screen.findByRole("dialog", { name: "Connect WeChat" }),
      ).toBeVisible();
      expect(
        await screen.findByRole("img", { name: "WeChat pairing QR code" }),
      ).toBeVisible();
    } finally {
      if (previous) Object.defineProperty(win, "lingerDesktop", previous);
      else delete win.lingerDesktop;
    }
  });

  it("shows connected WeChat details and supports toggling and disconnecting", async () => {
    let enabled = true;
    const api = {
      GET: vi.fn(async () => ({
        data: {
          available: true,
          supported_providers: ["wechat"],
          plugins: [
            {
              id: "wechat",
              name: "WeChat",
              capabilities: ["text"],
              max_text_chars: 3800,
            },
          ],
          bindings: [
            {
              id: "imc_1",
              provider: "wechat",
              enabled,
              runtime_status: enabled ? "connected" : "disconnected",
              linked_account_id: "bot_9@im.bot",
              remote_user_id: "u_123@im.wechat",
            },
          ],
        },
      })),
      POST: vi.fn(),
      PATCH: vi.fn(async () => {
        enabled = false;
        return {
          data: {
            id: "imc_1",
            provider: "wechat",
            enabled: false,
            runtime_status: "disconnected",
            remote_user_id: "u_123@im.wechat",
          },
        };
      }),
      DELETE: vi.fn(async () => ({})),
    };

    renderPage(api);
    expect(await screen.findByText("Connected")).toBeVisible();
    const toggle = screen.getByRole("switch", { name: "Use WeChat" });
    expect(toggle).toBeChecked();

    const expand = screen.getAllByRole("button", {
      name: /WeChat/i,
      expanded: false,
    })[0]!;
    fireEvent.click(expand);
    expect(expand).toHaveAttribute("aria-expanded", "true");
    expect(expand).toHaveTextContent("bot_9@im.bot");
    for (const [label, id] of [
      ["Linger's account", "bot_9@im.bot"],
      ["Only accepts messages from", "u_123@im.wechat"],
    ])
      expect(screen.getByText(label!).nextElementSibling).toHaveTextContent(
        id!,
      );

    const disconnect = () =>
      fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
    disconnect();
    const confirmation = within(
      screen.getByRole("dialog", { name: "Disconnect WeChat?" }),
    );
    fireEvent.click(confirmation.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(api.DELETE).not.toHaveBeenCalled();
    disconnect();
    fireEvent.click(
      within(screen.getByRole("dialog")).getByRole("button", {
        name: "Disconnect",
      }),
    );
    await waitFor(() =>
      expect(api.DELETE).toHaveBeenCalledWith("/v0/channels/{provider}", {
        params: { path: { provider: "wechat" } },
      }),
    );

    fireEvent.click(toggle);
    await waitFor(() =>
      expect(api.PATCH).toHaveBeenCalledWith("/v0/channels/{provider}", {
        params: { path: { provider: "wechat" } },
        body: { enabled: false },
      }),
    );
    // Paused WeChat collapses on toggle-off but keeps its expand trigger so
    // the accounts, Reconnect, and Disconnect remain accessible while paused.
    await waitFor(() =>
      expect(
        screen.getAllByRole("button", { name: /WeChat/i, expanded: false }),
      ).not.toHaveLength(0),
    );
    fireEvent.click(
      screen.getAllByRole("button", { name: /WeChat/i, expanded: false })[0]!,
    );
    expect(screen.getByRole("button", { name: "Disconnect" })).toBeVisible();
  });

  it.each(["view", "legacy"])(
    "keeps the QR, copy link and form together after an invalid code (%s)",
    async (format) => {
      const api = {
        GET: vi.fn(async () => ({
          data: {
            available: true,
            supported_providers: ["wechat"],
            plugins: [
              {
                id: "wechat",
                name: "WeChat",
                pairing_hint: "scan",
                capabilities: ["text"],
                max_text_chars: 3800,
              },
            ],
            bindings: [
              {
                id: "imc_paused",
                provider: "wechat",
                enabled: false,
                runtime_status: "disconnected",
                remote_user_id: "u_paused@im.wechat",
              },
            ],
          },
        })),
        POST: vi.fn(async () => ({
          data: {
            pairing_id: "pair_verify",
            provider: "wechat",
            status: "need_verify_code",
            qr_code_url: "https://ilinkai.weixin.qq.com/qr/verify",
            ...(format === "view"
              ? {
                  challenge: {
                    type: "view",
                    components: [
                      {
                        type: "qr",
                        value: "https://ilinkai.weixin.qq.com/qr/verify",
                      },
                      { type: "input" },
                    ],
                  },
                }
              : {}),
          },
        })),
        PATCH: vi.fn(async () => {
          throw new TeamHubError({
            code: "INTERNAL",
            message: "Failed",
            status: 500,
          });
        }),
        DELETE: vi.fn(),
      };

      renderPage(api);
      const toggle = await screen.findByRole("switch", { name: "Use WeChat" });
      await waitFor(() => expect(toggle).toBeEnabled());
      // Expand while paused to access Reconnect.
      const expand = screen.getAllByRole("button", {
        name: /WeChat/i,
        expanded: false,
      })[0]!;
      fireEvent.click(expand);
      expect(expand).toHaveAttribute("aria-expanded", "true");
      fireEvent.click(toggle);
      expect(
        await screen.findByText("Could not update channel. Try again."),
      ).toBeVisible();

      // Open Reconnect modal in need_verify_code state and submit a wrong code:
      // QR and verify-code form stay visible with inline error feedback.
      fireEvent.click(screen.getByRole("button", { name: "Reconnect" }));
      const codeInput = await screen.findByPlaceholderText("Verification code");
      expect(codeInput).toHaveAccessibleName(
        "Enter the verification code shown in WeChat:",
      );
      expect(
        screen.getByText("Scan with WeChat on your phone to link to Linger."),
      ).toBeVisible();
      const qr = screen.getByRole("img", { name: "WeChat pairing QR code" });
      expect(screen.getByRole("button", { name: "Copy link" })).toBeVisible();
      fireEvent.change(codeInput, { target: { value: "000000" } });
      api.POST.mockRejectedValueOnce(new Error("Network unavailable"));
      const verify = screen.getByRole("button", { name: "Verify" });
      fireEvent.click(verify);
      await waitFor(() => expect(verify).toBeEnabled());
      expect(codeInput).toHaveValue("000000");
      fireEvent.click(verify);
      expect(
        await screen.findByText("Invalid verification code. Try again."),
      ).toBeVisible();
      expect(screen.getByRole("img", { name: "WeChat pairing QR code" })).toBe(
        qr,
      );
      expect(screen.getByRole("button", { name: "Copy link" })).toBeVisible();
      const write = vi
        .spyOn(clipboard, "writeClipboardText")
        .mockResolvedValue(undefined);
      try {
        fireEvent.click(screen.getByRole("button", { name: "Copy link" }));
        expect(
          await screen.findByRole("button", { name: "Copied" }),
        ).toBeVisible();
        expect(write).toHaveBeenCalledWith(
          "https://ilinkai.weixin.qq.com/qr/verify",
        );
      } finally {
        write.mockRestore();
      }
      expect(codeInput).toHaveValue("");
      fireEvent.change(codeInput, { target: { value: "1" } });
      expect(
        screen.queryByText("Invalid verification code. Try again."),
      ).toBeNull();
    },
  );

  it("hides stale QR code when polling fails with 404 and stops polling", async () => {
    vi.useFakeTimers();
    try {
      let pollCalls = 0;
      const api = {
        GET: vi.fn((path: string) => {
          if (path === "/v0/channels/pairings/{pairingId}") {
            pollCalls += 1;
            return Promise.reject(
              new TeamHubError({
                code: "NOT_FOUND",
                message: "Pairing not found",
                status: 404,
              }),
            );
          }
          return Promise.resolve({
            data: {
              available: true,
              supported_providers: ["sample"],
              plugins: [
                {
                  id: "sample",
                  name: "Example",
                  pairing_hint: "scan",
                  capabilities: ["text"],
                  max_text_chars: 3800,
                },
              ],
              bindings: [],
            },
          });
        }),
        POST: vi.fn(async () => ({
          data: {
            pairing_id: "pair_live",
            provider: "sample",
            status: "waiting_scan",
            qr_code_url: "https://ilinkai.weixin.qq.com/qr/live",
          },
        })),
        PATCH: vi.fn(),
        DELETE: vi.fn(),
      };

      renderPage(api);
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      fireEvent.click(screen.getByRole("switch", { name: "Use Example" }));
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(
        screen.getByRole("img", { name: "Example pairing QR code" }),
      ).toBeVisible();

      expect(
        screen.getByText("Scan with Example on your phone to link to Linger."),
      ).toBeVisible();
      expect(screen.queryByPlaceholderText("Verification code")).toBeNull();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1_600);
      });
      expect(pollCalls).toBe(1);
      // Dead QR code is hidden on failure so users cannot scan an expired/failed code.
      expect(
        screen.queryByRole("img", { name: "Example pairing QR code" }),
      ).toBeNull();
      expect(
        screen.getByText("Pairing failed. Refresh the QR code to try again."),
      ).toBeVisible();
      expect(
        screen.getByRole("button", { name: "Refresh QR code" }),
      ).toBeVisible();

      await act(async () => {
        await vi.advanceTimersByTimeAsync(10_000);
      });
      expect(pollCalls).toBe(1);
    } finally {
      vi.useRealTimers();
    }
  });
});
