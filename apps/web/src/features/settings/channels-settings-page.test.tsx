import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { describe, expect, it, vi } from "vitest";

import { TeamHubError } from "@/features/teamhub/teamhub-error";
import {
  TeamHubRuntimeProvider,
  type TeamHubRuntime,
} from "@/features/teamhub/teamhub-runtime";

import { ChannelsSettingsPage } from "./channels-settings-page";

function renderPage(
  api: Record<string, ReturnType<typeof vi.fn>>,
  initialEntry = "/settings/channels",
) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const runtime = {
    client: { api },
  } as unknown as TeamHubRuntime;
  return render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <ChannelsSettingsPage />
        </TeamHubRuntimeProvider>
      </QueryClientProvider>
    </MemoryRouter>,
  );
}

describe("ChannelsSettingsPage", () => {
  it("shows both WeChat and iMessage cards together and lets users connect WeChat via QR", async () => {
    const win = window as unknown as { lingerDesktop?: unknown };
    const previous = win.lingerDesktop;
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

      fireEvent.click(screen.getByRole("button", { name: "Connect" }));
      expect(
        await screen.findByRole("dialog", { name: "Connect WeChat" }),
      ).toBeVisible();
      expect(
        await screen.findByRole("img", { name: "WeChat pairing QR code" }),
      ).toBeVisible();
    } finally {
      win.lingerDesktop = previous;
    }
  });

  it("shows connected WeChat details and supports toggling and disconnecting", async () => {
    const api = {
      GET: vi.fn(async () => ({
        data: {
          available: true,
          supported_providers: ["wechat"],
          bindings: [
            {
              id: "imc_1",
              provider: "wechat",
              enabled: true,
              runtime_status: "connected",
              remote_user_id: "u_123@im.wechat",
            },
          ],
        },
      })),
      POST: vi.fn(),
      PATCH: vi.fn(async () => ({
        data: {
          id: "imc_1",
          provider: "wechat",
          enabled: false,
          runtime_status: "disconnected",
          remote_user_id: "u_123@im.wechat",
        },
      })),
      DELETE: vi.fn(async () => ({})),
    };

    renderPage(api);
    const toggle = await screen.findByRole("switch", { name: "Use WeChat" });
    expect(toggle).toBeChecked();
    expect(screen.getByText("Connected")).toBeVisible();

    fireEvent.click(toggle);
    await waitFor(() =>
      expect(api.PATCH).toHaveBeenCalledWith("/v0/channels/{provider}", {
        params: { path: { provider: "wechat" } },
        body: { enabled: false },
      }),
    );

    const expand = screen.getAllByRole("button", {
      name: /WeChat/i,
      expanded: false,
    })[0]!;
    fireEvent.click(expand);
    expect(expand).toHaveAttribute("aria-expanded", "true");

    fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
    await waitFor(() =>
      expect(api.DELETE).toHaveBeenCalledWith("/v0/channels/{provider}", {
        params: { path: { provider: "wechat" } },
      }),
    );
  });

  it("auto-expands WeChat card when an errored binding loads or a switch toggle fails", async () => {
    const api = {
      GET: vi.fn(async () => ({
        data: {
          available: true,
          supported_providers: ["wechat"],
          bindings: [
            {
              id: "imc_err",
              provider: "wechat",
              enabled: true,
              runtime_status: "conflict",
              runtime_error_code: "WECHAT_CONFLICT",
              remote_user_id: "u_err@im.wechat",
            },
          ],
        },
      })),
      POST: vi.fn(),
      PATCH: vi.fn(),
      DELETE: vi.fn(),
    };

    const { unmount } = renderPage(api);
    await waitFor(() => {
      const expand = screen.getAllByRole("button", { name: /WeChat/i })[0]!;
      expect(expand).toHaveAttribute("aria-expanded", "true");
    });
    expect(
      screen.getByText(
        "Another client is using this WeChat connection. Stop it or reconnect.",
      ),
    ).toBeInTheDocument();
    unmount();

    const failingToggleApi = {
      GET: vi.fn(async () => ({
        data: {
          available: true,
          supported_providers: ["wechat"],
          bindings: [
            {
              id: "imc_ok",
              provider: "wechat",
              enabled: true,
              runtime_status: "connected",
              remote_user_id: "u_ok@im.wechat",
            },
          ],
        },
      })),
      POST: vi.fn(),
      PATCH: vi.fn(async () => {
        throw new TeamHubError({
          code: "INTERNAL",
          message: "Failed",
          status: 500,
        });
      }),
      DELETE: vi.fn(),
    };

    renderPage(failingToggleApi);
    const toggle = await screen.findByRole("switch", { name: "Use WeChat" });
    const expandBefore = screen.getAllByRole("button", {
      name: /WeChat/i,
    })[0]!;
    expect(expandBefore).toHaveAttribute("aria-expanded", "false");

    fireEvent.click(toggle);
    await waitFor(() =>
      expect(expandBefore).toHaveAttribute("aria-expanded", "true"),
    );
    expect(
      screen.getByText("Could not update channel. Try again."),
    ).toBeInTheDocument();
  });

  it("keeps an in-flight WeChat pairing poll alive across parent re-renders and stops on 404", async () => {
    vi.useFakeTimers();
    try {
      let resolveFirstPoll!: (value: unknown) => void;
      const firstPoll = new Promise((resolve) => {
        resolveFirstPoll = resolve;
      });
      let pollCalls = 0;

      const api = {
        GET: vi.fn((path: string) => {
          if (path === "/v0/channels/pairings/{pairingId}") {
            pollCalls += 1;
            if (pollCalls === 1) return firstPoll;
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
              supported_providers: ["wechat"],
              bindings: [
                {
                  id: "imc_starting",
                  provider: "wechat",
                  enabled: true,
                  runtime_status: "starting",
                  remote_user_id: "u_old@im.wechat",
                },
              ],
            },
          });
        }),
        POST: vi.fn(async () => ({
          data: {
            pairing_id: "pair_live",
            provider: "wechat",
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

      const expand = screen.getAllByRole("button", { name: /WeChat/i })[0]!;
      fireEvent.click(expand);
      fireEvent.click(screen.getByRole("button", { name: "Reconnect" }));
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(
        screen.getByRole("dialog", { name: "Connect WeChat" }),
      ).toBeVisible();

      // Advance past the first poll timer and trigger a parent channelsQuery refetch while poll 1 is still pending.
      await act(async () => {
        await vi.advanceTimersByTimeAsync(3_100);
      });
      expect(pollCalls).toBe(1);

      // Resolving the in-flight poll should still be accepted even though the parent re-rendered.
      await act(async () => {
        resolveFirstPoll({
          data: {
            pairing_id: "pair_live",
            provider: "wechat",
            status: "scanned",
            qr_code_url: "https://ilinkai.weixin.qq.com/qr/live",
          },
        });
        await Promise.resolve();
      });
      expect(screen.getByText("Confirm on your phone…")).toBeVisible();

      // Next poll gets a terminal 404 and must stop polling instead of looping forever.
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1_600);
      });
      expect(pollCalls).toBe(2);
      expect(
        screen.getByText("Pairing failed. Refresh the QR code to try again."),
      ).toBeVisible();
      expect(
        screen.getByRole("button", { name: "Refresh QR code" }),
      ).toBeVisible();

      await act(async () => {
        await vi.advanceTimersByTimeAsync(10_000);
      });
      expect(pollCalls).toBe(2);
    } finally {
      vi.useRealTimers();
    }
  });
});
