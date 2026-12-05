import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { useState } from "react";
import {
  createMemoryRouter,
  Link,
  RouterProvider,
  useBlocker,
  useLocation,
  useSearchParams,
} from "react-router";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { defineGlobalProperty } from "@/test/global-properties";

import {
  createTestTeamHubRuntime,
  type TestTeamHubRuntime,
} from "@/test/teamhub-test-runtime";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";

import { AccountSettingsPage } from "./account-settings-page";
import { SettingsLayout } from "./settings-page";
import {
  readSettingsReturnState,
  safeSettingsReturnTo,
} from "./settings-return-to";

// The dialog imports its sections lazily, so pay that cost before the first
// assertion instead of racing a dynamic import inside a findBy timeout.
beforeAll(async () => {
  await Promise.all([
    import("./account-settings-page"),
    import("@/features/local-computer/computers-page"),
  ]);
});

beforeEach(() => {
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
});

describe("Settings surfaces", () => {
  it("saves the display name through a modal dialog without changing the overview", async () => {
    const runtime = await testRuntime();
    const before = await runtime.client.getPersonalProfile("tenant-northstar");
    const saved = {
      ...(await accountProfile(runtime)),
      name: "Jenny Card",
      name_user_managed: true,
    };
    const patch = vi.fn(() => saved);
    runtime.server.on("PATCH", "/v0/tenants/{tenantId}/account-profile", patch);
    renderSettings(runtime);
    fireEvent.click(await screen.findByRole("button", { name: "Edit name" }));
    const dialog = screen.getByRole("dialog", { name: "Edit name" });
    const nameField = within(dialog).getByRole("textbox", {
      name: "Display name",
    });
    const saveButton = within(dialog).getByRole("button", { name: "Save" });
    // Unchanged value keeps Save disabled.
    expect(saveButton).toBeDisabled();
    fireEvent.change(nameField, { target: { value: "   " } });
    expect(saveButton).toBeDisabled();
    fireEvent.change(nameField, { target: { value: "Jenny Card" } });
    expect(saveButton).toBeEnabled();
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/account-profile",
      () => saved,
    );
    fireEvent.submit(nameField.closest("form")!);
    await waitFor(() =>
      expect(
        screen.queryByRole("dialog", { name: "Edit name" }),
      ).not.toBeInTheDocument(),
    );
    expect(patch).toHaveBeenCalledWith(
      expect.objectContaining({
        body: { name: "Jenny Card" },
        params: { tenantId: "tenant-northstar" },
      }),
    );
    expect(
      screen.getByRole("heading", { level: 2, name: "Jenny Card" }),
    ).toBeVisible();
    expect(await screen.findByText("Display name updated")).toBeVisible();
    expect(await runtime.client.getPersonalProfile("tenant-northstar")).toEqual(
      before,
    );
  });

  it("switches Settings sections through their own addresses", async () => {
    const runtime = await testRuntime();
    renderSettings(runtime, "/t/tenant-northstar/settings/language");

    fireEvent.click(
      within(
        await screen.findByRole("navigation", { name: "Settings sections" }),
      ).getByRole("link", { name: "Account" }),
    );

    expect(
      await screen.findByRole("button", { name: "Change password" }),
    ).toBeVisible();
    expect(screen.getByTestId("location")).toHaveTextContent(
      "/t/tenant-northstar/settings/account",
    );
    expect(screen.getByRole("link", { name: "Account" })).toHaveAttribute(
      "aria-current",
      "page",
    );
  });

  it("presents Account as the profile card, the password and the API keys", async () => {
    const runtime = await testRuntime();
    renderSettings(runtime);

    expect(
      await screen.findByRole("heading", { level: 1, name: "Settings" }),
    ).toBeVisible();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    const settingsNav = screen.getByRole("complementary", {
      name: "Settings navigation",
    });
    expect(
      within(settingsNav)
        .getAllByRole("link")
        .map((link) => link.textContent?.replace(/\s+/g, " ").trim()),
    ).toEqual([
      "Account",
      "Computers",
      "Models",
      "Phones",
      "Voice",
      "Language",
    ]);
    expect(
      screen.getByRole("heading", { level: 1, name: "Account" }),
    ).toBeVisible();
    const profile = await accountProfile(runtime);
    expect(
      await screen.findByRole("heading", { level: 2, name: profile.name }),
    ).toBeVisible();
    expect(screen.getByRole("button", { name: "Edit name" })).toBeVisible();
    expect(screen.getByRole("button", { name: "Change cover" })).toBeVisible();
    expect(
      screen.getAllByRole("button", { name: "Upload profile photo" }),
    ).toHaveLength(1);
    expect(screen.getByText("jenny@northstar.example")).toBeVisible();
    expect(
      screen.getByRole("button", { name: "Copy sign-in account" }),
    ).toBeVisible();
    expect(
      screen.getByRole("button", { name: "Change account" }),
    ).toBeVisible();
    expect(
      screen.getByRole("button", { name: "Change password" }),
    ).toBeVisible();
    expect(screen.queryByText("Default")).toBeNull();
    expect(await screen.findByText("Composio")).toBeVisible();
    expect(screen.queryByLabelText("Bio")).toBeNull();
    expect(screen.queryByLabelText("Organization")).toBeNull();
    expect(screen.queryByRole("heading", { name: "Insights" })).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Log out" }),
    ).not.toBeInTheDocument();
  });

  it("shows Default tags only for default name and email and guards Enter during IME composition", async () => {
    const runtime = await testRuntime();
    const initial = {
      ...(await accountProfile(runtime)),
      email: "admin@gmail.com",
      name: "owner",
      name_user_managed: false,
    };
    const saved = {
      ...initial,
      name: "Alex Chen",
      name_user_managed: true,
    };
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/account-profile",
      () => initial,
    );
    const patch = vi.fn(() => saved);
    runtime.server.on("PATCH", "/v0/tenants/{tenantId}/account-profile", patch);
    renderSettings(runtime);

    expect(await screen.findAllByText("Default")).toHaveLength(2);
    fireEvent.click(screen.getByRole("button", { name: "Edit name" }));
    const dialog = screen.getByRole("dialog", { name: "Edit name" });
    const nameField = within(dialog).getByRole("textbox", {
      name: "Display name",
    });
    fireEvent.change(nameField, { target: { value: "Alex Chen" } });

    // Enter during IME composition must be prevented from submitting.
    const imeEvent = new KeyboardEvent("keydown", {
      bubbles: true,
      cancelable: true,
      isComposing: true,
      key: "Enter",
    });
    nameField.dispatchEvent(imeEvent);
    expect(imeEvent.defaultPrevented).toBe(true);
    expect(patch).not.toHaveBeenCalled();

    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/account-profile",
      () => saved,
    );
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Display name updated")).toBeVisible();
    expect(
      screen.queryByRole("dialog", { name: "Edit name" }),
    ).not.toBeInTheDocument();
    expect(patch).toHaveBeenCalledWith(
      expect.objectContaining({
        body: { name: "Alex Chen" },
      }),
    );
    // Only the default email tag remains once display name is customized.
    expect(screen.getAllByText("Default")).toHaveLength(1);
  });

  it("submits a valid password change from Account settings", async () => {
    const runtime = await testRuntime();
    const change = vi.fn(() => undefined);
    runtime.server.on("POST", "/v0/account/password", change);
    renderSettings(runtime);

    fireEvent.click(
      await screen.findByRole("button", { name: "Change password" }),
    );
    const dialog = screen.getByRole("dialog", { name: "Change password" });
    const submit = within(dialog).getByRole("button", {
      name: "Change password",
    });
    expect(submit).toBeDisabled();

    fireEvent.change(within(dialog).getByLabelText("Current password"), {
      target: { value: "linger-v0" },
    });
    fireEvent.change(within(dialog).getByLabelText("New password"), {
      target: { value: "linger-v1" },
    });
    fireEvent.change(within(dialog).getByLabelText("Confirm new password"), {
      target: { value: "different-password" },
    });
    expect(within(dialog).getByRole("alert")).toHaveTextContent(
      "Passwords do not match.",
    );
    expect(submit).toBeDisabled();

    fireEvent.change(within(dialog).getByLabelText("Confirm new password"), {
      target: { value: "linger-v1" },
    });
    fireEvent.click(submit);

    expect(await screen.findByText("Password changed")).toBeVisible();
    expect(change).toHaveBeenCalledWith(
      expect.objectContaining({
        body: { current_password: "linger-v0", new_password: "linger-v1" },
      }),
    );
    expect(
      screen.queryByRole("dialog", { name: "Change password" }),
    ).not.toBeInTheDocument();
  });

  it("uses a single-row horizontally scrollable mobile Settings nav and omits Save diagnostics from the sidebar", async () => {
    (window as { lingerDesktop?: unknown }).lingerDesktop = {
      diagnostics: { save: vi.fn(async () => ({ saved: true })) },
    };
    try {
      const runtime = await testRuntime();
      renderSettings(runtime);

      const nav = await screen.findByRole("navigation", {
        name: "Settings sections",
      });
      expect(nav).toHaveClass("flex-nowrap", "overflow-x-auto");
      expect(nav).not.toHaveClass("flex-wrap");

      const links = within(nav).getAllByRole("link");
      expect(
        links.map((link) => link.textContent?.replace(/\s+/g, " ").trim()),
      ).toEqual([
        "Account",
        "Computers",
        "Models",
        "Phones",
        "Voice",
        "Language",
      ]);
      for (const link of links) {
        expect(link).toHaveClass("shrink-0", "whitespace-nowrap");
      }
      expect(
        screen.queryByRole("button", { name: "Save diagnostics…" }),
      ).toBeNull();
    } finally {
      delete (window as { lingerDesktop?: unknown }).lingerDesktop;
    }
  });

  it("renders a contextual Back bar from safe returnTo state, preserves it across sections, and rejects unsafe targets", async () => {
    const runtime = await testRuntime();
    renderSettings(runtime, {
      pathname: "/t/tenant-northstar/settings/account",
      state: {
        returnLabel: "Product Review",
        returnTo: "/t/tenant-northstar/rooms/room-1/chat",
      },
    });

    const backLink = await screen.findByRole("link", {
      name: "Back to Product Review",
    });
    expect(backLink).toHaveAttribute(
      "href",
      "/t/tenant-northstar/rooms/room-1/chat",
    );

    // Switching sibling Settings sections keeps the return bar alive.
    fireEvent.click(screen.getByRole("link", { name: "Language" }));
    expect(await screen.findByText("Language page")).toBeVisible();
    expect(
      screen.getByRole("link", { name: "Back to Product Review" }),
    ).toBeVisible();

    fireEvent.click(
      screen.getByRole("link", { name: "Back to Product Review" }),
    );
    expect(await screen.findByText("Room destination")).toBeVisible();

    // Rejects external, protocol-relative, dot-normalized protocol-relative, backslash, and /login variants.
    expect(safeSettingsReturnTo("https://evil.example/phish")).toBeNull();
    expect(safeSettingsReturnTo("//evil.example/phish")).toBeNull();
    expect(safeSettingsReturnTo("/.//evil.example")).toBeNull();
    expect(safeSettingsReturnTo("/a/../..//evil.example")).toBeNull();
    expect(safeSettingsReturnTo("/\\evil.example")).toBeNull();
    expect(safeSettingsReturnTo("javascript:alert(1)")).toBeNull();
    expect(safeSettingsReturnTo("/login")).toBeNull();
    expect(safeSettingsReturnTo("/login/")).toBeNull();
    expect(safeSettingsReturnTo("/LOGIN")).toBeNull();
    expect(safeSettingsReturnTo("/t/tenant-northstar/rooms/room-1/chat")).toBe(
      "/t/tenant-northstar/rooms/room-1/chat",
    );
    expect(readSettingsReturnState(null)).toBeNull();
  });

  it("clears retained return link on single-computer sidebar return and keeps it when navigation is blocked", async () => {
    const runtime = await testRuntime();
    renderSettings(runtime, "/t/tenant-northstar/settings/computers");

    expect(await screen.findByText("Computers page")).toBeVisible();
    fireEvent.click(
      screen.getByRole("link", { name: "Manage single-computer models" }),
    );
    expect(await screen.findByText("Models page")).toBeVisible();
    expect(
      screen.getByRole("link", { name: "Back to Studio Mac" }),
    ).toHaveAttribute("href", "/t/tenant-northstar/settings/computers");

    // Child search-param update drops router state, while a blocked Back click keeps retainedReturn intact.
    fireEvent.click(screen.getByRole("button", { name: "Switch computer" }));
    expect(screen.getByTestId("location")).toHaveTextContent(
      "/t/tenant-northstar/settings/models?computer=mac-2",
    );
    fireEvent.click(screen.getByRole("button", { name: "Block navigation" }));
    fireEvent.click(screen.getByRole("link", { name: "Back to Studio Mac" }));
    expect(await screen.findByRole("button", { name: "Stay" })).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Stay" }));
    expect(screen.getByText("Models page")).toBeVisible();
    expect(
      screen.getByRole("link", { name: "Back to Studio Mac" }),
    ).toBeVisible();

    // Unblock and return via the Settings sidebar Computers link (which forwards returnState).
    fireEvent.click(screen.getByRole("button", { name: "Allow navigation" }));
    fireEvent.click(
      within(
        screen.getByRole("navigation", { name: "Settings sections" }),
      ).getByRole("link", { name: "Computers" }),
    );
    expect(await screen.findByText("Computers page")).toBeVisible();
    expect(
      screen.queryByRole("link", { name: "Back to Studio Mac" }),
    ).toBeNull();

    // Moving to Account afterward must not resurrect the cleared Back link.
    fireEvent.click(screen.getByRole("link", { name: "Account" }));
    expect(
      await screen.findByRole("button", { name: "Change password" }),
    ).toBeVisible();
    expect(
      screen.queryByRole("link", { name: "Back to Studio Mac" }),
    ).toBeNull();
  });

  it("clears retained in-Settings return links after clicking Back and ignores query-string returnTo", async () => {
    const runtime = await testRuntime();
    renderSettings(
      runtime,
      "/t/tenant-northstar/settings/computers?computer=mac-1&returnTo=%2Ft%2Ftenant-northstar%2Frooms%2Froom-1%2Fchat&returnLabel=Injected",
    );

    expect(await screen.findByText("Computers page")).toBeVisible();
    // Query-string returnTo / returnLabel are ignored to prevent URL chrome spoofing.
    expect(
      screen.queryByRole("link", { name: /Back to Injected/i }),
    ).toBeNull();

    fireEvent.click(screen.getByRole("link", { name: "Manage local models" }));
    expect(await screen.findByText("Models page")).toBeVisible();
    const backToMac = screen.getByRole("link", { name: "Back to Studio Mac" });
    expect(backToMac).toHaveAttribute(
      "href",
      "/t/tenant-northstar/settings/computers?computer=mac-1",
    );

    // Clicking Back returns to Computers inside the same SettingsLayout and clears retainedReturn.
    fireEvent.click(backToMac);
    expect(await screen.findByText("Computers page")).toBeVisible();
    expect(
      screen.queryByRole("link", { name: "Back to Studio Mac" }),
    ).toBeNull();

    // Navigating to another Settings section must not resurrect the stale Back link.
    fireEvent.click(screen.getByRole("link", { name: "Account" }));
    expect(
      await screen.findByRole("button", { name: "Change password" }),
    ).toBeVisible();
    expect(
      screen.queryByRole("link", { name: "Back to Studio Mac" }),
    ).toBeNull();
  });
});

describe("Voice API keys", () => {
  it("shows where each voice key comes from and saves one", async () => {
    const runtime = await testRuntime();
    let saved = false;
    runtime.server
      .on("GET", "/v0/tenants/{tenantId}/voice-media-policy", () => ({
        voice_available: true,
        voice_media_supported: saved,
        live_supported: true,
        soniox_key: saved
          ? { source: "stored", can_save: true }
          : { source: "none", can_save: true },
        xai_key: { source: "environment", can_save: false },
      }))
      .on("PUT", "/v0/voice-provider-keys/{provider}", ({ params }) => {
        expect(params.provider).toBe("soniox");
        saved = true;
        return { source: "stored", can_save: true };
      });
    renderSettings(runtime);

    const addSoniox = await screen.findByRole("button", {
      name: "Add Soniox key",
    });
    expect(
      screen.getByText(/Enables real-time two-way Live Voice conversations/u),
    ).toHaveTextContent("Set with XAI_API_KEY on the server.");
    expect(screen.getByText("Set by your server")).toBeVisible();
    expect(screen.queryByRole("button", { name: /xAI key/u })).toBeNull();
    const voiceLinks = screen.getAllByRole("link", { name: "Voice settings" });
    expect(voiceLinks.map((link) => link.getAttribute("href"))).toEqual([
      "/t/tenant-northstar/settings/voice?tab=cloud",
      "/t/tenant-northstar/settings/voice",
    ]);

    fireEvent.click(addSoniox);
    const dialog = await screen.findByRole("dialog", { name: "Soniox key" });
    fireEvent.change(within(dialog).getByLabelText("Soniox API key"), {
      target: { value: "soniox-key" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save key" }));

    expect(await screen.findByText("Soniox key saved")).toBeVisible();
    expect(screen.queryByRole("dialog", { name: "Soniox key" })).toBeNull();
    expect(
      screen.getByRole("button", { name: "Replace Soniox key" }),
    ).toBeVisible();
  });

  it("hides the voice rows where the deployment cannot run voice", async () => {
    const runtime = await testRuntime();
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/voice-media-policy",
      () => ({ voice_available: false, voice_media_supported: false }),
    );
    renderSettings(runtime);

    expect(await screen.findByText("Composio")).toBeVisible();
    await act(async () => undefined);
    expect(screen.queryByText("Soniox")).toBeNull();
    expect(screen.queryByText("xAI")).toBeNull();
  });
});

async function testRuntime() {
  const runtime = createTestTeamHubRuntime();

  return runtime;
}

function renderSettings(
  runtime: ReturnType<typeof createTestTeamHubRuntime>,
  initialEntry:
    | string
    | {
        pathname: string;
        search?: string;
        state?: unknown;
      } = "/t/tenant-northstar/settings/account",
  queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  }),
) {
  const view = render(
    <QueryClientProvider client={queryClient}>
      <TeamHubRuntimeProvider runtime={runtime}>
        <RouterProvider
          router={createMemoryRouter(
            [
              { element: <p>Signed out</p>, path: "/login" },
              {
                element: <p>Room destination</p>,
                path: "/t/:tenantId/rooms/:roomId/chat",
              },
              {
                children: [
                  { element: <AccountSettingsPage />, path: "account" },
                  {
                    element: (
                      <div>
                        <p>Computers page</p>
                        <Link
                          state={{
                            returnLabel: "Studio Mac",
                            returnTo:
                              "/t/tenant-northstar/settings/computers?computer=mac-1",
                          }}
                          to="/t/tenant-northstar/settings/models?computer=mac-1"
                        >
                          Manage local models
                        </Link>
                        <Link
                          state={{
                            returnLabel: "Studio Mac",
                            returnTo: "/t/tenant-northstar/settings/computers",
                          }}
                          to="/t/tenant-northstar/settings/models?computer=mac-1"
                        >
                          Manage single-computer models
                        </Link>
                      </div>
                    ),
                    path: "computers",
                  },
                  { element: <ModelsStubPage />, path: "models" },
                  { element: <p>Language page</p>, path: "language" },
                ],
                element: (
                  <>
                    <SettingsLayout />
                    <LocationProbe />
                  </>
                ),
                path: "/t/:tenantId/settings",
              },
            ],
            { initialEntries: [initialEntry] },
          )}
        />
      </TeamHubRuntimeProvider>
    </QueryClientProvider>,
  );

  return { queryClient, unmount: view.unmount };
}

function ModelsStubPage() {
  const [, setSearchParams] = useSearchParams();
  const [block, setBlock] = useState(false);
  const blocker = useBlocker(block);
  return (
    <div>
      <p>Models page</p>
      <button
        onClick={() =>
          setSearchParams({ computer: "mac-2" }, { replace: true })
        }
        type="button"
      >
        Switch computer
      </button>
      <button onClick={() => setBlock(true)} type="button">
        Block navigation
      </button>
      <button onClick={() => setBlock(false)} type="button">
        Allow navigation
      </button>
      {blocker.state === "blocked" ? (
        <button onClick={() => blocker.reset()} type="button">
          Stay
        </button>
      ) : null}
    </div>
  );
}

function LocationProbe() {
  const location = useLocation();
  return (
    <output data-testid="location">{`${location.pathname}${location.search}`}</output>
  );
}

function accountProfile(runtime: TestTeamHubRuntime) {
  return teamHubData(
    runtime.client.api.GET("/v0/tenants/{tenantId}/account-profile", {
      params: { path: { tenantId: "tenant-northstar" } },
    }),
  );
}
