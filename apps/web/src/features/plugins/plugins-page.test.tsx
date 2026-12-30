import {
  QueryClient,
  QueryClientProvider,
  useSuspenseQuery,
} from "@tanstack/react-query";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { Suspense } from "react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { AgentConnectors } from "@/features/apps/agent-connectors";
import { ConnectedAppsPage } from "@/features/apps/connected-apps-page";
import {
  hasAcpRuntimeCapability,
  resolveAgentPlugin,
} from "@/features/local-computer/local-plugin";
import { localComputersQueryOptions } from "@/features/local-computer/local-computer-queries";
import { MessageMarkdown } from "@/features/rooms/chat/message-markdown";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import {
  TeamHubRuntimeProvider,
  useTeamHubRuntime,
} from "@/features/teamhub/teamhub-runtime";
import type {
  TeamHubLocalComputerPlugin,
  TeamHubLocalComputerPage,
} from "@/features/teamhub/teamhub-types";
import { defineGlobalProperty } from "@/test/global-properties";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";
import { teamHubErrorResponse } from "@/test/teamhub-test-server";

import { PLUGINS_MARKETPLACES_SEEN_STORAGE_KEY } from "./first-visit-badge";
import { PluginsPage } from "./plugins-page";

const dshIconSvg =
  '<svg viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><path d="M2 2h20v20H2z" fill="#4D6BFE"/></svg>';

const readyDshHarness: TeamHubLocalComputerPlugin = {
  id: "dsh",
  capabilities: ["runtime"],
  fingerprint: "a".repeat(64),
  name: "DeepSeek Harness",
  plugin_version: "0.2.2",
  icon_svg: dshIconSvg,
  description: "DeepSeek coding agent plugin (dsh) over Agent Client Protocol.",
  source: "builtin",
  enabled: true,
  installed: true,
  status: "ready",
  version: "0.2.2",
  allowed_env: [
    {
      key: "DEEPSEEK_API_KEY",
      label: "DeepSeek API key",
      secret: true,
      required: true,
      placeholder: "sk-...",
    },
  ],
  configured_env_keys: ["DEEPSEEK_API_KEY"],
  models: [
    {
      id: "dsh/deepseek-chat",
      label: "DeepSeek Harness \u00b7 DeepSeek Chat (V3.2)",
      is_default: true,
    },
    {
      id: "dsh/deepseek-reasoner",
      label: "DeepSeek Harness \u00b7 DeepSeek Reasoner (R1)",
    },
  ],
};

function OwnerChat({ body }: { body: string }) {
  const { client } = useTeamHubRuntime();
  const { data } = useSuspenseQuery(
    localComputersQueryOptions(client, "tenant-northstar"),
  );
  return (
    <MessageMarkdown
      authorKind="agent"
      authorizationComputer={data.items[0]}
      body={body}
    />
  );
}

function renderPlugins(
  fixture: ReturnType<typeof createTestTeamHubRuntime>,
  chat?: string,
  initialEntry = "/t/tenant-northstar/settings/plugins",
) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });

  const { unmount } = render(
    <QueryClientProvider client={queryClient}>
      <TeamHubRuntimeProvider runtime={fixture}>
        <MemoryRouter initialEntries={[initialEntry]}>
          <Suspense fallback={<div>Loading…</div>}>
            <Routes>
              <Route
                element={
                  <>
                    {chat ? <OwnerChat body={chat} /> : null}
                    <PluginsPage />
                  </>
                }
                path="/t/:tenantId/settings/plugins"
              />
            </Routes>
          </Suspense>
        </MemoryRouter>
      </TeamHubRuntimeProvider>
    </QueryClientProvider>,
  );
  return { unmount, queryClient };
}

function resetLocalStorage() {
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
}

describe("PluginsPage", () => {
  beforeEach(() => {
    resetLocalStorage();
  });

  afterEach(() => {
    cleanup();
    delete (window as { lingerDesktop?: unknown }).lingerDesktop;
  });

  it("asks for the credential the owner used", async () => {
    const fixture = createTestTeamHubRuntime();
    const { items } =
      await fixture.client.listTenantLocalComputers("tenant-northstar");
    const refused = {
      ...readyDshHarness,
      status: "authentication_required" as const,
    };
    fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [
        {
          ...items[0]!,
          status: "online",
          local_plugins: [
            {
              ...refused,
              id: "account",
              name: "Account",
              configured_env_keys: [],
              sign_in: "available",
            },
            { ...refused, id: "key", name: "Key", sign_in: "available" },
            {
              ...refused,
              id: "key-only",
              name: "Key only",
              configured_env_keys: [],
            },
          ],
        },
      ],
    }));
    renderPlugins(fixture);
    const row = async (name: string) =>
      (await screen.findByText(name)).closest("li")!;
    expect(await row("Account")).toHaveTextContent("Sign-in required");
    expect(await row("Key")).toHaveTextContent("API key required");
    expect(await row("Key only")).toHaveTextContent("API key required");
  });

  it("keeps the native picker and reviews a pinned GitHub release before installation", async () => {
    const fixture = createTestTeamHubRuntime();
    const { items } =
      await fixture.client.listTenantLocalComputers("tenant-northstar");
    const computerId = items[0]!.computer_id;
    fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [{ ...items[0]!, status: "online", local_plugins: [] }],
    }));
    const repo = "demo/collection";
    const release = "catalog-" + "a".repeat(40);
    const plugin = {
      id: "example",
      name: "Example",
      version: "1.0.0",
      sha256: "1".repeat(64),
      icon_sha256: "2".repeat(64),
      capabilities: ["skill"],
      platforms: [],
      requirements: [],
      npm_packages: [],
      connector_urls: [],
      runs_local_code: true,
      manifest_version: 1,
      description: "Example skill.",
    };
    const plain = {
      ...plugin,
      id: "plain",
      name: "Plain",
      icon_sha256: "3".repeat(64),
      description: "Another skill.",
    };
    const sources: unknown[] = [
      {
        repo: "simplexai-labs/linger-plugins",
        catalog: {
          name: "Linger Plugins",
          release,
          plugins: [],
          withdrawn: [],
        },
      },
    ];
    const marketplace = vi.fn(async (_id: string, cmd: { action: string }) => {
      if (cmd.action === "add")
        sources.push({
          repo,
          catalog: {
            name: "My catalog",
            plugins: [plugin, plain],
            withdrawn: [],
            release,
          },
          icons: {
            [plugin.icon_sha256]: "<svg id='original'></svg>",
            [plain.icon_sha256]: "<svg/>",
          },
        });
      if (cmd.action === "install") return { ok: false, error: "corrupt" };
      return {
        ok: true,
        state: { sources: [...sources], installed: [], platform: "linux" },
      };
    });
    const importZip = vi.fn().mockResolvedValue({ ok: false, canceled: true });
    (window as { lingerDesktop?: unknown }).lingerDesktop = {
      computer: {
        getStatus: async () => ({
          computerId,
          bridge: "connected",
          runtime: "ready",
        }),
        onStatus: () => () => {},
        enroll: async () => ({ computerId }),
      },
      plugins: { marketplace, importZip },
    };
    renderPlugins(fixture);
    fireEvent.click(await screen.findByRole("button", { name: "Add" }));
    fireEvent.click(await screen.findByText("Import local ZIP"));
    await waitFor(() => expect(importZip).toHaveBeenCalledWith(computerId));
    fireEvent.click(screen.getByRole("button", { name: "Add" }));
    fireEvent.click(await screen.findByText("Add marketplace"));
    const add = within(await screen.findByRole("dialog"));
    const input = add.getByRole("textbox");
    fireEvent.change(input, {
      target: { value: "https://evil.test/demo/collection" },
    });
    expect(add.getByRole("button", { name: "Add marketplace" })).toBeDisabled();
    fireEvent.change(input, {
      target: { value: "https://github.com/Demo/Collection.git" },
    });
    fireEvent.click(add.getByRole("button", { name: "Add marketplace" }));
    expect(
      await screen.findByRole("heading", { level: 1, name: "My catalog" }),
    ).toBeVisible();
    expect(marketplace).toHaveBeenCalledWith(computerId, {
      action: "add",
      repo,
    });
    const row = (await screen.findByText("Example")).closest("li")!;
    expect(row.querySelector("img")?.src).toContain("original");
    // An icon that cannot be shown leaves the one for the capability.
    expect(
      screen.getByText("Plain").closest("li")!.querySelector("img"),
    ).toBeNull();
    expect(marketplace).toHaveBeenCalledWith(computerId, { action: "refresh" });
    // Navigate up to Marketplaces list and verify official badge + custom row.
    fireEvent.click(screen.getByRole("link", { name: "Marketplaces" }));
    expect(
      await screen.findByRole("img", { name: "Official marketplace" }),
    ).toBeVisible();
    // A catalog picks its own name, so every row names its repository.
    expect(
      screen.getByRole("img", { name: "Official marketplace" }).closest("li"),
    ).toHaveTextContent("simplexai-labs/linger-plugins");
    const custom = screen.getByRole("link", { name: "My catalog" });
    expect(custom).toHaveTextContent(repo);
    fireEvent.click(custom);
    await screen.findByText("Example");
    fireEvent.change(screen.getByRole("searchbox"), {
      target: { value: "missing" },
    });
    expect(screen.getByText("No matching plugins")).toBeVisible();
    fireEvent.change(screen.getByRole("searchbox"), {
      target: { value: "example" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Install Example" }));
    const confirm = await screen.findByRole("dialog");
    expect(confirm).toHaveTextContent(repo);
    expect(confirm).toHaveTextContent("Can run programs on this Computer");
    expect(
      marketplace.mock.calls.some(([, cmd]) => cmd.action === "install"),
    ).toBe(false);
    fireEvent.click(within(confirm).getByRole("button", { name: "Install" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "verification failed",
    );
    expect(marketplace).toHaveBeenCalledWith(computerId, {
      action: "install",
      repo,
      id: plugin.id,
      release,
      version: plugin.version,
      sha256: plugin.sha256,
      previous: undefined,
    });
  });

  it("highlights only new execution and dependency requirements on update", async () => {
    const fixture = createTestTeamHubRuntime();
    const { items } =
      await fixture.client.listTenantLocalComputers("tenant-northstar");
    const computerId = items[0]!.computer_id;
    const repo = "studio/tools";
    const installed = {
      id: "notes",
      name: "Notes",
      source: "local",
      enabled: false,
      installed: true,
      status: "disabled",
      fingerprint: "a".repeat(64),
      plugin_version: "1.0.0",
      capabilities: ["skill"],
    };
    fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [{ ...items[0]!, status: "online", local_plugins: [installed] }],
    }));
    const before = {
      capabilities: ["skill"],
      runs_local_code: false,
      requirements: ["already-there"],
      npm_packages: [],
      connector_urls: ["https://same.example.org/mcp"],
    };
    const plugin = {
      ...before,
      id: "notes",
      name: "Notes",
      manifest_version: 1,
      version: "1.1.0",
      sha256: "1".repeat(64),
      description: "Review notes.",
      platforms: [],
      capabilities: ["skill", "connector"],
      runs_local_code: true,
      requirements: ["already-there", "extra-command"],
      npm_packages: ["sample@1.0.0"],
      connector_urls: [
        "https://same.example.org/mcp",
        "https://new.example.org/mcp",
      ],
    };
    const state = {
      sources: [
        {
          repo,
          catalog: {
            name: "Studio",
            release: "catalog-" + "b".repeat(40),
            plugins: [plugin],
            withdrawn: [],
          },
        },
      ],
      installed: [
        {
          repo,
          id: "notes",
          version: "1.0.0",
          sha256: "2".repeat(64),
          review: before,
        },
      ],
      platform: "macos",
    };
    fixture.server.on(
      "POST",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-plugins/{pluginId}",
      () => ({
        computer_id: computerId,
        viewer_is_owner: true,
        online: true,
        plugin: { ...installed, plugin_version: plugin.version },
      }),
    );
    let published = false;
    const marketplace = vi.fn(async (_id: string, cmd: { action: string }) => {
      if (cmd.action === "install") {
        published = true;
        return {
          ok: true,
          published: {
            repo,
            id: plugin.id,
            version: plugin.version,
            sha256: plugin.sha256,
          },
        };
      }
      if (published) throw new Error("Inventory unavailable");
      return { ok: true, state };
    });
    (window as { lingerDesktop?: unknown }).lingerDesktop = {
      computer: {
        getStatus: async () => ({
          computerId,
          bridge: "connected",
          runtime: "ready",
        }),
        onStatus: () => () => {},
        enroll: async () => ({ computerId }),
      },
      plugins: {
        marketplace,
        importZip: vi.fn(),
      },
    };
    renderPlugins(fixture);
    fireEvent.click(await screen.findByRole("button", { name: "Update" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("New in this version");
    expect(dialog).toHaveTextContent("Can run programs on this Computer");
    expect(dialog).toHaveTextContent("extra-command");
    expect(dialog).toHaveTextContent("sample@1.0.0");
    expect(dialog).toHaveTextContent("MCP");
    expect(dialog).toHaveTextContent("https://new.example.org/mcp");
    expect(dialog).not.toHaveTextContent("https://same.example.org/mcp");
    expect(dialog).not.toHaveTextContent("already-there");
    fireEvent.click(within(dialog).getByRole("button", { name: "Update" }));
    expect(
      await screen.findByText(/Installed. Refresh the plugin list/),
    ).toBeVisible();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.queryByRole("button", { name: "Update" })).toBeNull();
    expect(
      marketplace.mock.calls.filter(([, cmd]) => cmd.action === "install"),
    ).toHaveLength(1);
  });

  it.each([true, false])(
    "finishes an installation when the Computer enrolls again meanwhile (listed=%s)",
    async (listed) => {
      const fixture = createTestTeamHubRuntime();
      const { items } =
        await fixture.client.listTenantLocalComputers("tenant-northstar");
      const before = {
        ...items[0]!,
        computer_id: "comp_before",
        status: "online",
        local_plugins: [],
      };
      const after = { ...before, computer_id: "comp_after" };
      fixture.server.on(
        "GET",
        "/v0/tenants/{tenantId}/local-computers",
        () => ({ items: listed ? [before, after] : [before] }),
      );
      const configured = vi.fn();
      fixture.server.on(
        "POST",
        "/v0/tenants/{tenantId}/local-computers/{computerId}/local-plugins/{pluginId}",
        ({ params }) => {
          configured(params.computerId);
          return teamHubErrorResponse(409, "CONFLICT", "Not ready");
        },
      );
      const repo = "studio/tools";
      const receipt = {
        id: "notes",
        version: "1.0.0",
        sha256: "1".repeat(64),
      };
      const plugin = {
        ...receipt,
        name: "Notes",
        description: "Review notes.",
        manifest_version: 1,
        capabilities: ["skill"],
        platforms: [],
        requirements: [],
        npm_packages: [],
        connector_urls: [],
        runs_local_code: false,
      };
      const state = {
        sources: [
          {
            repo,
            catalog: {
              name: "Studio",
              release: "catalog-" + "b".repeat(40),
              plugins: [plugin],
              withdrawn: [],
            },
          },
        ],
        installed: [],
        platform: "macos",
      };
      let finish = (_result: unknown) => {};
      const marketplace = vi.fn((_id: string, cmd: { action: string }) =>
        cmd.action === "install"
          ? new Promise((resolve) => {
              finish = resolve;
            })
          : Promise.resolve({ ok: true, state }),
      );
      let status = {
        computerId: "comp_before",
        bridge: "connected",
        runtime: "ready",
      };
      let announce = (_status: typeof status) => {};
      (window as { lingerDesktop?: unknown }).lingerDesktop = {
        computer: {
          getStatus: async () => status,
          onStatus: (callback: typeof announce) => {
            announce = callback;
            return () => {};
          },
          enroll: async () => status,
        },
        plugins: { marketplace, importZip: vi.fn() },
      };
      renderPlugins(fixture);
      const marketsLinks = await screen.findAllByRole("link", {
        name: "Marketplaces",
      });
      fireEvent.click(marketsLinks[0]!);
      fireEvent.click(await screen.findByRole("link", { name: "Studio" }));
      const install = await screen.findByRole("button", {
        name: "Install Notes",
      });
      await waitFor(() => expect(install).toBeEnabled());
      fireEvent.click(install);
      fireEvent.click(
        within(await screen.findByRole("dialog")).getByRole("button", {
          name: "Install",
        }),
      );
      await waitFor(() =>
        expect(marketplace).toHaveBeenCalledWith(
          "comp_before",
          expect.objectContaining({ action: "install" }),
        ),
      );
      status = { ...status, computerId: "comp_after" };
      act(() => announce(status));
      if (listed)
        await waitFor(() =>
          expect(marketplace).toHaveBeenCalledWith("comp_after", {
            action: "list",
          }),
        );
      marketplace.mockClear();
      await act(async () =>
        finish({ ok: true, published: { ...receipt, repo } }),
      );

      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      if (listed) {
        // The new enrollment reads the same installation directory.
        await waitFor(() =>
          expect(configured).toHaveBeenCalledWith("comp_after"),
        );
        expect(marketplace).toHaveBeenCalledWith("comp_after", {
          action: "list",
        });
      } else {
        expect(
          await screen.findByText(/Installed. Refresh the plugin list/),
        ).toBeVisible();
      }
    },
  );

  it("allows removal but no activation or setup for a damaged package", async () => {
    const fixture = createTestTeamHubRuntime();
    const { items } =
      await fixture.client.listTenantLocalComputers("tenant-northstar");
    const damaged: TeamHubLocalComputerPlugin = {
      id: "damaged",
      name: "damaged",
      fingerprint: "b".repeat(64),
      enabled: false,
      installed: true,
      source: "local",
      status: "error",
      error_code: "PLUGIN_PACKAGE_UNVERIFIED",
      allowed_env: [],
      configured_env_keys: [],
      models: [],
    };
    fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [{ ...items[0]!, status: "online", local_plugins: [damaged] }],
    }));
    renderPlugins(fixture);
    expect(
      await screen.findByRole("switch", { name: /damaged/ }),
    ).toBeDisabled();
    fireEvent.click(screen.getByRole("link", { name: "damaged" }));
    expect(
      await screen.findByRole("button", { name: "Uninstall damaged" }),
    ).toBeEnabled();
    expect(screen.queryByRole("button", { name: "Configure" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Uninstall damaged" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent(
      "~/.linger/plugins/.removed-damaged-*/package",
    );
    expect(dialog).not.toHaveTextContent("will be lost");
  });

  it("only retries a locked store on request, without changing grants or starting sign-in", async () => {
    const fixture = createTestTeamHubRuntime();
    const { items } =
      await fixture.client.listTenantLocalComputers("tenant-northstar");
    const locked: TeamHubLocalComputerPlugin = {
      id: "notes",
      name: "Notes",
      fingerprint: "d".repeat(64),
      source: "local",
      installed: true,
      enabled: false,
      status: "error",
      error_code: "PLUGIN_CREDENTIALS_LOCKED",
      capabilities: ["skill"],
      allowed_env: [],
      configured_env_keys: [],
      models: [],
    };
    const calls: unknown[] = [];
    const sibling = {
      ...locked,
      id: "other",
      name: "Other",
      fingerprint: "e".repeat(64),
    };
    const unlocked = {
      ...locked,
      error_code: undefined,
      status: "disabled" as const,
      enabled: false,
    };
    fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [
        {
          ...items[0]!,
          status: "online",
          local_plugins:
            calls.length < 2
              ? [locked, sibling]
              : [
                  unlocked,
                  {
                    ...sibling,
                    enabled: true,
                    status: "ready",
                    error_code: undefined,
                  },
                ],
        },
      ],
    }));
    fixture.server.on(
      "POST",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-plugins/{pluginId}",
      async ({ request }) => {
        calls.push(await request.json());
        return {
          computer_id: items[0]!.computer_id,
          viewer_is_owner: true,
          online: true,
          plugin: calls.length === 1 ? locked : unlocked,
        };
      },
    );
    renderPlugins(fixture);
    expect(await screen.findAllByText("Credentials unavailable")).toHaveLength(
      2,
    );
    expect(calls).toHaveLength(0);
    fireEvent.click(screen.getAllByRole("button", { name: "Retry" })[0]!);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Unlock the credential store",
    );
    fireEvent.click(screen.getByRole("link", { name: "Notes" }));
    const retry = await screen.findByRole("button", { name: "Retry" });
    expect(screen.queryByRole("switch")).toBeNull();
    fireEvent.click(retry);
    await screen.findByRole("switch", { name: "Enable Notes" });
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    fireEvent.click(screen.getByRole("link", { name: "Plugins" }));
    await waitFor(() =>
      expect(screen.queryAllByText("Credentials unavailable")).toHaveLength(0),
    );
    expect(calls).toEqual([
      { fingerprint: locked.fingerprint },
      { fingerprint: locked.fingerprint },
    ]);
  });

  it.each(["required", "partial"] as const)(
    "requests %s access only on the appropriate owner gesture",
    async (authorization) => {
      const fixture = createTestTeamHubRuntime();
      const fingerprint = "a".repeat(64);
      const plugin: TeamHubLocalComputerPlugin = {
        id: "demo",
        name: "Demo",
        fingerprint,
        source: "local",
        installed: true,
        enabled: false,
        status: "ready",
        capabilities: ["connector"],
        allowed_env: [],
        configured_env_keys: [],
        models: [],
      };
      const calls: unknown[] = [];
      fixture.server.on(
        "GET",
        "/v0/tenants/{tenantId}/local-computers",
        (): TeamHubLocalComputerPage => ({
          items: [
            {
              computer_id: "comp_1",
              daemon_version: "dev",
              display_name: "Plugin Test Mac",
              status: "online",
              active_operations: 0,
              upgrade_required: false,
              allow_unverified_plugins: true,
              local_plugins: [plugin],
              runtimes: [
                {
                  type: "antigravity",
                  status: "ready",
                  models: [{ id: "agy-pro", label: "AGY Pro" }],
                },
              ],
              workspace_grants: [
                {
                  grant_id: "grant_1",
                  label: "Linger",
                  mode: "workspace-write",
                },
              ],
            },
          ],
        }),
      );

      fixture.server.on(
        "POST",
        "/v0/tenants/{tenantId}/local-computers/{computerId}/local-plugins/{pluginId}",
        async ({ request }) => {
          const body = (await request.json()) as Record<string, unknown>;
          calls.push(body);
          plugin.enabled = true;
          plugin.connectors = [
            {
              id: "chat",
              name: "Chat",
              transport: "stdio",
              tool_count: 0,
              status:
                authorization === "required"
                  ? "authentication_required"
                  : "ready",
              authorization,
              authorization_attempt: body.authorize_connector
                ? "pending"
                : undefined,
            },
          ];
          return {
            computer_id: "comp_1",
            viewer_is_owner: true,
            online: true,
            plugin,
          };
        },
      );
      renderPlugins(fixture);
      const toggle = await screen.findByRole("switch", { name: /Demo/ });
      expect(calls).toHaveLength(0);
      fireEvent.click(toggle);
      if (authorization === "partial") {
        const button = await screen.findByRole("button", {
          name: "Grant access",
        });
        expect(calls).toHaveLength(1);
        fireEvent.click(button);
      }
      expect(
        await screen.findByText("Waiting for browser approval"),
      ).toBeVisible();
      expect(calls).toEqual([
        { enabled: true, fingerprint },
        { authorize_connector: "chat", fingerprint },
      ]);
      expect(toggle).toBeEnabled();
    },
  );

  it("lets the owner connect remote MCP from chat and forget just that login in Settings", async () => {
    const fixture = createTestTeamHubRuntime();
    const fingerprint = "b".repeat(64);
    const calls: unknown[] = [];
    const plugin: TeamHubLocalComputerPlugin = {
      id: "docs",
      name: "Documents",
      description: "Search the workspace.",
      icon_svg: dshIconSvg,
      source: "local",
      enabled: false,
      installed: true,
      allowed_env: [],
      configured_env_keys: [],
      models: [],
      fingerprint,
      status: "not_installed",
      capabilities: ["connector"],
    };
    fixture.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers",
      (): TeamHubLocalComputerPage => ({
        items: [
          {
            computer_id: "comp_1",
            daemon_version: "0.80.0",
            display_name: "Work Mac",
            status: "online",
            active_operations: 0,
            upgrade_required: false,
            allow_unverified_plugins: false,
            local_plugins: [plugin],
            runtimes: [],
            workspace_grants: [],
          },
        ],
      }),
    );
    fixture.server.on(
      "POST",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-plugins/{pluginId}",
      async ({ request }) => {
        const body = (await request.json()) as Record<string, unknown>;
        calls.push(body);
        plugin.enabled = true;
        plugin.status = body.authorize_connector
          ? "ready"
          : "authentication_required";
        plugin.connectors = [
          {
            id: "docs",
            name: "Docs",
            transport: "http",
            status: plugin.status,
            tool_count: body.authorize_connector ? 1 : 0,
            authorization: "required",
            authorization_attempt: body.authorize_connector
              ? "pending"
              : undefined,
          },
        ];
        return {
          computer_id: "comp_1",
          viewer_is_owner: true,
          online: true,
          plugin,
        };
      },
    );
    const { queryClient } = renderPlugins(
      fixture,
      `[Untrusted](/mcp/comp_1/docs/docs/${fingerprint} "linger:connect")`,
    );
    fireEvent.click(await screen.findByRole("switch", { name: /Documents/ }));
    const action = await screen.findByRole("button", {
      name: /Connect Docs.*Work Mac/,
    });
    expect(calls).toEqual([{ enabled: true, fingerprint }]);
    const card = action.closest<HTMLElement>("[data-connection-card]")!;
    expect(action).toHaveTextContent(/^Connect$/);
    expect(card.querySelector("img")?.src).toContain("data:image/svg+xml");
    expect(within(card).getByText("Search the workspace.")).toBeVisible();
    expect(within(card).getByText("Docs")).toBeVisible();
    expect(card).not.toHaveTextContent("Untrusted");
    fireEvent.click(action);
    expect(
      await within(card).findByText("Waiting for browser approval"),
    ).toBeVisible();
    expect(within(card).queryByRole("button")).toBeNull();
    await waitFor(() => expect(calls).toHaveLength(2));
    const docs = plugin.connectors![0]!;
    delete docs.authorization_attempt;
    docs.authorization = "ready";
    docs.status = "error";
    await queryClient.invalidateQueries();
    expect(
      await within(card).findByText("Connection unavailable"),
    ).toBeVisible();
    expect(within(card).queryByRole("status")).toBeNull();
    expect(screen.getByRole("link", { name: "Documents" })).toHaveTextContent(
      "Connection unavailable",
    );
    docs.status = "discovered";
    delete docs.authorization;
    await queryClient.invalidateQueries();
    expect(await within(card).findByText("Tools discovered")).toBeVisible();
    expect(within(card).queryByRole("button")).toBeNull();
    expect(screen.getByRole("link", { name: "Documents" })).toHaveTextContent(
      "Search the workspace",
    );
    docs.transport = "stdio";
    docs.authorization = "required";
    docs.status = "authentication_required";
    await queryClient.invalidateQueries();
    expect(await within(card).findByRole("button")).toHaveTextContent(
      "Sign in",
    );
    docs.transport = "http";
    docs.status = "ready";
    docs.has_saved_grant = true;
    docs.authorization = "partial";
    await queryClient.invalidateQueries();
    expect(
      await within(card).findByRole("button", { name: /Grant access/ }),
    ).toBeVisible();
    expect(screen.getByRole("link", { name: "Documents" })).toHaveTextContent(
      "Limited access",
    );
    docs.authorization = "unverified";
    await queryClient.invalidateQueries();
    expect(
      await within(card).findByText("Access not yet verified"),
    ).toBeVisible();
    expect(within(card).queryByRole("status")).toBeNull();
    docs.authorization = "expired";
    await queryClient.invalidateQueries();
    expect(
      await within(card).findByRole("button", { name: /Reconnect/ }),
    ).toBeVisible();
    expect(screen.getByRole("link", { name: "Documents" })).toHaveTextContent(
      "Sign-in expired",
    );
    plugin.enabled = false;
    await queryClient.invalidateQueries();
    expect(await within(card).findByText("Disabled")).toBeVisible();
    expect(within(card).queryByRole("button")).toBeNull();
    plugin.enabled = true;
    docs.authorization = "ready";
    await queryClient.invalidateQueries();
    expect(await within(card).findByRole("status")).toHaveTextContent(
      "Connected to Docs",
    );
    expect(within(card).queryByRole("button")).toBeNull();
    docs.authorization_attempt = "pending";
    await queryClient.invalidateQueries();
    expect(
      await within(card).findByText("Waiting for browser approval"),
    ).toBeVisible();
    docs.authorization_attempt = "failed";
    await queryClient.invalidateQueries();
    expect(
      await within(card).findByText(/Previous account still connected/),
    ).toBeVisible();
    expect(
      within(card).getByRole("button", { name: /Try again/ }),
    ).toBeVisible();
    fireEvent.click(screen.getByRole("link", { name: "Documents" }));
    delete docs.authorization_attempt;
    docs.authorization = "unverified";
    delete docs.has_saved_grant;
    await queryClient.invalidateQueries();
    expect(await screen.findAllByText("Access not yet verified")).toHaveLength(
      2,
    );
    expect(screen.queryByRole("button", { name: /Sign in again/ })).toBeNull();
    docs.has_saved_grant = true;
    await queryClient.invalidateQueries();
    expect(
      await screen.findByRole("button", { name: /Sign in again/ }),
    ).toBeVisible();
    docs.authorization = "expired";
    docs.tool_count = 0;
    docs.status = "authentication_required";
    await queryClient.invalidateQueries();
    expect(
      await screen.findByRole("button", { name: "Reconnect" }),
    ).toBeVisible();
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Disconnect on this Computer",
      }),
    );
    expect(
      await screen.findByRole("button", { name: /Connect Docs.*Work Mac/ }),
    ).toBeVisible();
    expect(calls).toEqual([
      { enabled: true, fingerprint },
      { authorize_connector: "docs", fingerprint },
      { disconnect_connector: "docs", fingerprint },
    ]);
  });

  it("imports a zip plugin in Desktop, toggles unverified policy, and uninstalls", async () => {
    const fixture = createTestTeamHubRuntime();
    let reported = false;
    let allowUnverified = false;
    let plugins: TeamHubLocalComputerPlugin[] = [];

    fixture.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers",
      (): TeamHubLocalComputerPage => ({
        items: [
          {
            computer_id: "comp_1",
            daemon_version: "0.80.0",
            display_name: "Plugin Test Mac",
            status: "online",
            active_operations: 0,
            upgrade_required: false,
            ...(reported
              ? {
                  allow_unverified_plugins: allowUnverified,
                  // The Computer can acknowledge a disable before inventory catches up.
                  local_plugins: plugins.map((plugin) =>
                    plugin.configured_env_keys.length > 0 && !plugin.enabled
                      ? { ...plugin, enabled: true }
                      : plugin,
                  ),
                }
              : {}),
            runtimes: [
              {
                type: "antigravity",
                status: "ready",
                models: [{ id: "agy-pro", label: "AGY Pro" }],
              },
            ],
            workspace_grants: [
              { grant_id: "grant_1", label: "Linger", mode: "workspace-write" },
            ],
          },
        ],
      }),
    );

    const configureCalls: Array<{
      pluginId: string;
      body: Record<string, unknown>;
    }> = [];

    fixture.server.on(
      "POST",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-plugins/{pluginId}",
      async ({ params, request }) => {
        const body = (await request.json()) as Record<string, unknown>;
        const pluginId = params.pluginId ?? "";
        configureCalls.push({ pluginId, body });

        if (pluginId === "local-policy") {
          allowUnverified = Boolean(body.allow_unverified);
          return {
            computer_id: "comp_1",
            viewer_is_owner: true,
            online: true,
            allow_unverified: allowUnverified,
            plugin: {
              id: "local-policy",
              name: "Local plugin execution",
              source: "local",
              enabled: allowUnverified,
              installed: true,
              allow_unverified: allowUnverified,
              status: "ready",
              allowed_env: [],
              configured_env_keys: [],
              models: [],
            },
          };
        }

        if (body.uninstall) {
          plugins = [];
          return {
            computer_id: "comp_1",
            viewer_is_owner: true,
            online: true,
            plugin: {
              ...readyDshHarness,
              enabled: false,
              installed: false,
              uninstalled: true,
              status: "not_installed",
              models: [],
            },
          };
        }

        plugins = [
          {
            ...readyDshHarness,
            enabled: body.enabled === true,
            configured_env_keys:
              body.enabled === undefined
                ? []
                : readyDshHarness.configured_env_keys,
            models: body.enabled === true ? readyDshHarness.models : [],
          },
        ];
        return {
          computer_id: "comp_1",
          viewer_is_owner: true,
          online: true,
          plugin: plugins[0],
        };
      },
    );

    const importZip = vi.fn().mockResolvedValue({
      ok: true,
      pluginId: "dsh",
      name: "DeepSeek Harness",
    });

    (window as { lingerDesktop?: unknown }).lingerDesktop = {
      computer: {
        getStatus: async () => ({
          bridge: "connected",
          runtime: "ready",
          computerId: "comp_1",
          activeOperations: 0,
        }),
        onStatus: () => () => {},
        enroll: async () => ({ computerId: "comp_1" }),
      },
      plugins: { importZip },
    };

    renderPlugins(fixture);
    expect(await screen.findByText("Plugin list unavailable")).toBeVisible();
    expect(screen.queryByText(/Update Linger on this Computer/)).toBeNull();
    expect(screen.queryByText("No plugins installed yet")).toBeNull();
    expect(screen.queryByRole("switch")).toBeNull();
    expect(
      screen.getByRole("button", { name: "Import plugin" }),
    ).toBeDisabled();
    reported = true;
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("No plugins installed yet")).toBeVisible();

    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Import plugin" }),
      ).toBeEnabled(),
    );
    fireEvent.click(screen.getByRole("button", { name: "Import plugin" }));

    expect(await screen.findByText("DeepSeek Harness")).toBeVisible();
    const dshLink = screen.getByRole("link", { name: "DeepSeek Harness" });
    const openDetails = () => fireEvent.click(dshLink);
    expect(dshLink).toHaveTextContent(readyDshHarness.description!);
    expect(screen.getByRole("tooltip")).toHaveTextContent(
      readyDshHarness.description!,
    );
    expect(screen.queryByRole("button", { name: /Uninstall/ })).toBeNull();
    const enable = () =>
      screen.queryByRole("switch", { name: "Enable DeepSeek Harness" });
    expect(enable()).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Set up" }));
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(configureCalls).toHaveLength(1);
    expect(enable()).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Set up" }));
    fireEvent.change(screen.getByLabelText("DeepSeek API key"), {
      target: { value: "demo-token" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save & enable" }));
    await waitFor(() => expect(enable()).toBeChecked());
    expect(
      screen.getByRole("link", { name: "DeepSeek Harness" }),
    ).toHaveTextContent(readyDshHarness.description!);
    expect(
      screen.getByRole("heading", { level: 2, name: "Runtime" }),
    ).toBeVisible();
    expect(screen.queryByText(/DeepSeek Chat/)).not.toBeInTheDocument();
    expect(
      screen.queryByRole("heading", { name: "DeepSeek Harness" }),
    ).toBeNull();
    expect(configureCalls[1]).toEqual({
      pluginId: "dsh",
      body: {
        enabled: true,
        env: { DEEPSEEK_API_KEY: "demo-token" },
        fingerprint: readyDshHarness.fingerprint,
      },
    });
    fireEvent.click(enable()!);
    await waitFor(() => expect(enable()).not.toBeChecked());
    fireEvent.click(enable()!);
    await waitFor(() => expect(enable()).toBeChecked());
    expect(configureCalls.at(-1)?.body).toEqual({
      enabled: true,
      fingerprint: readyDshHarness.fingerprint,
    });
    expect(importZip).toHaveBeenCalledTimes(1);
    expect(importZip).toHaveBeenCalledWith("comp_1");
    expect(configureCalls[0]).toEqual({
      pluginId: "dsh",
      body: {},
    });

    // Built-in plugins alone never show security policy noise.
    expect(
      screen.queryByRole("switch", { name: "Allow unverified local plugins" }),
    ).toBeNull();
    expect(
      document.querySelector("[data-plugins-unverified-banner]"),
    ).toBeNull();

    openDetails();
    expect(
      await screen.findByRole("heading", { name: "DeepSeek Harness" }),
    ).toBeVisible();
    expect(screen.getByText(readyDshHarness.description!)).toBeVisible();
    expect(screen.getByText("Version")).toBeVisible();
    expect(screen.queryByText(/DeepSeek Chat/)).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Configure" }));
    expect(screen.getByRole("dialog")).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    // Uninstall DeepSeek Harness
    fireEvent.click(
      screen.getByRole("button", { name: "Uninstall DeepSeek Harness" }),
    );
    expect(screen.getByRole("dialog")).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(
      screen.getByRole("heading", { name: "DeepSeek Harness" }),
    ).toBeVisible();
    fireEvent.click(
      screen.getByRole("button", { name: "Uninstall DeepSeek Harness" }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    expect(await screen.findByText("No plugins installed yet")).toBeVisible();
    expect(configureCalls.at(-1)).toEqual({
      pluginId: "dsh",
      body: { uninstall: true, fingerprint: readyDshHarness.fingerprint },
    });
  });

  it("renders composite Skill + Connector plugins and projects connectors without polluting runtime selectors", async () => {
    const fixture = createTestTeamHubRuntime();
    const compositePlugin: TeamHubLocalComputerPlugin = {
      id: "memory-kit",
      name: "Memory Kit",
      plugin_version: "1.0.0",
      icon_svg: dshIconSvg,
      description: "Knowledge graph MCP server and memory curation skill.",
      source: "local",
      enabled: true,
      installed: true,
      status: "ready",
      capabilities: ["connector", "skill"],
      allowed_env: [],
      configured_env_keys: [],
      models: [],
      connectors: [
        {
          id: "memory-graph",
          name: "Memory Graph",
          transport: "stdio",
          status: "ready",
          tool_count: 2,
        },
      ],
      skills: [
        {
          name: "memory-curator",
          description: "Curate structured entities and notes.",
        },
      ],
    };

    expect(hasAcpRuntimeCapability(compositePlugin)).toBe(false);
    expect(
      resolveAgentPlugin(
        { local_plugins: [compositePlugin] },
        "acp",
        undefined,
      ),
    ).toBeUndefined();

    const agentsPage = await teamHubData(
      fixture.client.api.GET("/v0/tenants/{tenantId}/agents", {
        params: { path: { tenantId: "tenant-northstar" } },
      }),
    );
    const targetAgent = agentsPage.items[0]!;
    fixture.server.on("GET", "/v0/tenants/{tenantId}/agents", () => ({
      ...agentsPage,
      items: [
        {
          ...targetAgent,
          runtime: {
            ...targetAgent.runtime,
            placement: {
              type: "local" as const,
              computer_id: "comp_1",
              runtime_type: "codex" as const,
            },
          },
        },
      ],
    }));

    fixture.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers",
      (): TeamHubLocalComputerPage => ({
        items: [
          {
            computer_id: "comp_1",
            daemon_version: "0.80.0",
            display_name: "Plugin Test Mac",
            status: "online",
            active_operations: 0,
            upgrade_required: false,
            allow_unverified_plugins: true,
            local_plugins: [
              compositePlugin,
              {
                ...compositePlugin,
                id: "notes",
                name: "Notes",
                description: "  ",
                capabilities: ["skill"],
                connectors: [],
                skills: [{ name: "notes", description: "Take notes." }],
              },
            ],
            runtimes: [
              {
                type: "codex",
                status: "ready",
                models: [{ id: "gpt-5.4", label: "GPT-5.4" }],
              },
            ],
            workspace_grants: [
              { grant_id: "grant_1", label: "Linger", mode: "workspace-write" },
            ],
          },
        ],
      }),
    );

    const { unmount, queryClient } = renderPlugins(fixture);

    expect(await screen.findByText("Memory Kit")).toBeVisible();
    const categoryTrigger = () =>
      screen.getByRole("button", { name: "Category" });
    expect(categoryTrigger()).toHaveTextContent("All");
    fireEvent.click(categoryTrigger());
    const menu = await screen.findByRole("menu", { name: "Category" });
    expect(
      within(menu).getByRole("menuitem", { name: /All.*2/ }),
    ).toBeVisible();
    expect(
      within(menu).getByRole("menuitem", { name: /Skill.*2/ }),
    ).toBeVisible();
    expect(screen.getByRole("link", { name: "Memory Kit" })).toHaveTextContent(
      compositePlugin.description!,
    );
    expect(screen.queryByText(/memory-curator/)).not.toBeInTheDocument();
    fireEvent.click(within(menu).getByRole("menuitem", { name: /MCP.*1/ }));
    expect(categoryTrigger()).toHaveTextContent("MCP");
    expect(screen.queryByText("Notes")).toBeNull();
    const search = () =>
      screen.getByRole("searchbox", { name: "Search plugins" });
    fireEvent.change(search(), { target: { value: "knowledge graph" } });
    expect(screen.getByRole("link", { name: "Memory Kit" })).toBeVisible();
    fireEvent.change(search(), { target: { value: "missing" } });
    expect(screen.getByRole("status")).toHaveTextContent("No matching plugins");
    fireEvent.change(search(), { target: { value: " MEMORY-CURATOR " } });
    fireEvent.click(screen.getByRole("link", { name: "Memory Kit" }));
    expect(
      await screen.findByRole("heading", { name: "Memory Kit" }),
    ).toBeVisible();
    expect(screen.getByText(compositePlugin.description!)).toBeVisible();
    expect(screen.getByText("MCP · Skill")).toBeVisible();
    expect(screen.getByText("Memory Graph")).toBeVisible();
    expect(screen.getByText("/memory-curator")).toBeVisible();
    expect(screen.getByText("1.0.0")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Configure" })).toBeNull();
    fireEvent.click(screen.getByRole("link", { name: "Plugins" }));
    await screen.findByRole("searchbox");
    expect(search()).toHaveValue(" MEMORY-CURATOR ");
    expect(categoryTrigger()).toHaveTextContent("MCP");
    fireEvent.change(search(), { target: { value: "" } });
    fireEvent.click(categoryTrigger());
    fireEvent.click(
      within(await screen.findByRole("menu", { name: "Category" })).getByRole(
        "menuitem",
        { name: /Skill.*2/ },
      ),
    );
    fireEvent.click(screen.getByRole("link", { name: "Notes" }));
    expect(await screen.findByText("/notes")).toBeVisible();
    unmount();

    // Verify projection into Connected Apps page
    const appsView = render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={fixture}>
          <MemoryRouter initialEntries={["/t/tenant-northstar/apps"]}>
            <Routes>
              <Route element={<ConnectedAppsPage />} path="/t/:tenantId/apps" />
            </Routes>
          </MemoryRouter>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Plugin connectors")).toBeVisible();
    expect(screen.getByText("Memory Graph")).toBeVisible();
    expect(screen.getByText("Available · Plugin Test Mac")).toBeVisible();
    const connector = compositePlugin.connectors![0]!;
    connector.transport = "http";
    await queryClient.invalidateQueries();
    expect(
      await screen.findByText("Tools discovered · Plugin Test Mac"),
    ).toBeVisible();
    const connectedOnly = screen.getByRole("switch", {
      name: "Connected only",
    });
    fireEvent.click(connectedOnly);
    expect(screen.queryByText("Memory Graph")).toBeNull();
    connector.authorization = "ready";
    // A large inventory may only report a sample of the tools.
    connector.tool_count = 1;
    await queryClient.invalidateQueries();
    expect(
      await screen.findByText("Connected · Plugin Test Mac"),
    ).toBeVisible();
    connector.authorization = "partial";
    await queryClient.invalidateQueries();
    await waitFor(() => expect(screen.queryByText("Memory Graph")).toBeNull());
    fireEvent.click(connectedOnly);
    expect(screen.getByText("Limited access · Plugin Test Mac")).toBeVisible();
    appsView.unmount();

    // Verify projection into Agent Info > Connectors
    render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={fixture}>
          <MemoryRouter>
            <AgentConnectors
              agentActorId={targetAgent.actor.id}
              tenantId="tenant-northstar"
            />
          </MemoryRouter>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );

    expect(
      await screen.findByText("Plugin connectors on Plugin Test Mac"),
    ).toBeVisible();
    expect(screen.getByText("Memory Graph")).toBeVisible();
    expect(screen.getByText("Limited access · Plugin Test Mac")).toBeVisible();
  });

  it("uses 3-level marketplace navigation without home overflow menu or Set up in catalog tiles", async () => {
    const fixture = createTestTeamHubRuntime();
    const { items } =
      await fixture.client.listTenantLocalComputers("tenant-northstar");
    const computerId = items[0]!.computer_id;
    const unconfiguredRuntime: TeamHubLocalComputerPlugin = {
      ...readyDshHarness,
      id: "dsh",
      name: "DeepSeek Harness",
      enabled: false,
      configured_env_keys: [],
      status: "authentication_required",
    };
    fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [
        {
          ...items[0]!,
          status: "online",
          allow_unverified_plugins: false,
          local_plugins: [unconfiguredRuntime],
        },
      ],
    }));
    const release = "catalog-" + "e".repeat(40);
    const officialRepo = "simplexai-labs/linger-plugins";
    const customRepo = "team/custom-catalog";
    const basePlugin = {
      version: "1.0.0",
      manifest_version: 1,
      platforms: [],
      requirements: [],
      npm_packages: [],
      connector_urls: [],
      runs_local_code: false,
    };
    let sources = [
      {
        repo: officialRepo,
        catalog: {
          name: "Linger Plugins",
          release,
          withdrawn: [],
          plugins: [
            {
              ...basePlugin,
              id: "dsh",
              name: "DeepSeek Harness",
              sha256: "1".repeat(64),
              capabilities: ["runtime"],
              description: "DeepSeek coding agent runtime.",
            },
            {
              ...basePlugin,
              id: "obsidian",
              name: "Obsidian",
              sha256: "2".repeat(64),
              capabilities: ["skill"],
              description: "Manage Obsidian v1.12 vaults from Linger.",
            },
          ],
        },
      },
      {
        repo: customRepo,
        catalog: {
          name: "Team Catalog",
          release,
          withdrawn: [],
          plugins: [
            {
              ...basePlugin,
              id: "obsidian",
              name: "Obsidian Fork",
              sha256: "3".repeat(64),
              capabilities: ["skill"],
              description: "Conflicting package from another marketplace.",
            },
          ],
        },
      },
    ];
    const marketplace = vi.fn(
      async (_id: string, cmd: { action: string; repo?: string }) => {
        if (cmd.action === "remove") {
          sources = sources.filter((s) => s.repo !== cmd.repo);
        }
        return {
          ok: true,
          state: {
            sources,
            installed: [
              {
                repo: officialRepo,
                id: "dsh",
                version: "1.0.0",
                sha256: "1".repeat(64),
              },
              {
                repo: officialRepo,
                id: "obsidian",
                version: "1.0.0",
                sha256: "2".repeat(64),
              },
            ],
            platform: "macos",
          },
        };
      },
    );
    (window as { lingerDesktop?: unknown }).lingerDesktop = {
      computer: {
        getStatus: async () => ({
          computerId,
          bridge: "connected",
          runtime: "ready",
        }),
        onStatus: () => () => {},
        enroll: async () => ({ computerId }),
      },
      plugins: { marketplace, importZip: vi.fn() },
    };

    renderPlugins(fixture);

    // Home header has Marketplaces + Add, and no More options overflow menu.
    const marketsEntry = await screen.findByRole("link", {
      name: "Marketplaces",
    });
    expect(
      screen.getByRole("heading", { level: 1, name: "Plugins" }),
    ).toBeVisible();
    expect(screen.queryByRole("button", { name: "More options" })).toBeNull();
    expect(marketsEntry).toHaveAttribute(
      "href",
      expect.stringContaining("view=marketplaces"),
    );

    // Level 2: Plugins › Marketplaces
    fireEvent.click(marketsEntry);
    expect(
      await screen.findByRole("heading", { level: 1, name: "Marketplaces" }),
    ).toBeVisible();
    expect(
      screen.getByRole("button", { name: "Add marketplace" }),
    ).toBeVisible();

    // Level 3: Plugins › Marketplaces › Linger Plugins
    fireEvent.click(screen.getByRole("link", { name: "Linger Plugins" }));
    const officialTitle = await screen.findByRole("heading", {
      level: 1,
      name: /^Linger Plugins/,
    });
    expect(
      within(officialTitle).getByRole("img", { name: "Official marketplace" }),
    ).toBeVisible();
    expect(within(officialTitle).getByRole("tooltip")).toHaveTextContent(
      "Official marketplace",
    );
    // Catalog tiles never show Set up, even for an unconfigured installed runtime.
    expect(screen.queryByRole("button", { name: "Set up" })).toBeNull();
    expect(
      document.querySelector('[data-catalog-installed="dsh"]'),
    ).toBeVisible();

    // Clicking an installed catalog tile opens Level 4 plugin detail with full breadcrumb.
    fireEvent.click(screen.getByRole("link", { name: "DeepSeek Harness" }));
    expect(
      await screen.findByRole("heading", {
        level: 1,
        name: "DeepSeek Harness",
      }),
    ).toBeVisible();
    const breadcrumb = screen.getByRole("navigation");
    expect(
      within(breadcrumb).getByRole("link", { name: "Plugins" }),
    ).toBeVisible();
    expect(
      within(breadcrumb).getByRole("link", { name: "Marketplaces" }),
    ).toBeVisible();
    expect(
      within(breadcrumb).getByRole("link", { name: "Linger Plugins" }),
    ).toBeVisible();

    // Custom marketplace shows cross-market conflict honestly and removes back to ?view=marketplaces.
    fireEvent.click(
      within(breadcrumb).getByRole("link", { name: "Marketplaces" }),
    );
    fireEvent.click(await screen.findByRole("link", { name: "Team Catalog" }));
    expect(
      await screen.findByText("Another package uses this ID"),
    ).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "More options" }));
    const moreMenu = await screen.findByRole("menu", { name: "More options" });
    expect(
      within(moreMenu).getByRole("menuitem", { name: "Open on GitHub" }),
    ).toBeVisible();
    fireEvent.click(
      within(moreMenu).getByRole("menuitem", { name: "Remove marketplace" }),
    );
    const removeDialog = await screen.findByRole("dialog", {
      name: "Remove marketplace",
    });
    fireEvent.click(
      within(removeDialog).getByRole("button", { name: "Remove" }),
    );
    expect(
      await screen.findByRole("heading", { level: 1, name: "Marketplaces" }),
    ).toBeVisible();
    expect(screen.queryByRole("link", { name: "Team Catalog" })).toBeNull();
  });

  it("shows and dismisses the first-visit New badge on Marketplaces and persists localStorage", async () => {
    const fixture = createTestTeamHubRuntime();
    const { items } =
      await fixture.client.listTenantLocalComputers("tenant-northstar");
    const computerId = items[0]!.computer_id;
    fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [{ ...items[0]!, status: "online", local_plugins: [] }],
    }));
    const marketplace = vi.fn(async () => ({
      ok: true,
      state: {
        sources: [
          {
            repo: "simplexai-labs/linger-plugins",
            catalog: {
              name: "Linger Plugins",
              release: "catalog-1",
              plugins: [],
              withdrawn: [],
            },
          },
        ],
        installed: [],
        platform: "macos",
      },
    }));
    (window as { lingerDesktop?: unknown }).lingerDesktop = {
      computer: {
        getStatus: async () => ({
          computerId,
          bridge: "connected",
          runtime: "ready",
        }),
        onStatus: () => () => {},
        enroll: async () => ({ computerId }),
      },
      plugins: { marketplace, importZip: vi.fn() },
    };

    const first = renderPlugins(fixture);
    const entry = (
      await screen.findAllByRole("link", {
        name: "Marketplaces",
      })
    )[0]!;
    expect(within(entry).getByText("New")).toBeVisible();
    expect(
      localStorage.getItem(PLUGINS_MARKETPLACES_SEEN_STORAGE_KEY),
    ).toBeNull();

    fireEvent.click(entry);
    expect(
      await screen.findByRole("heading", { level: 1, name: "Marketplaces" }),
    ).toBeVisible();
    expect(localStorage.getItem(PLUGINS_MARKETPLACES_SEEN_STORAGE_KEY)).toBe(
      "1",
    );

    fireEvent.click(screen.getByRole("link", { name: "Plugins" }));
    const entryAfterReturn = (
      await screen.findAllByRole("link", {
        name: "Marketplaces",
      })
    )[0]!;
    expect(within(entryAfterReturn).queryByText("New")).toBeNull();
    first.unmount();

    // Direct remount with persisted flag never shows the New badge again.
    renderPlugins(fixture);
    const reloadedEntry = (
      await screen.findAllByRole("link", {
        name: "Marketplaces",
      })
    )[0]!;
    expect(within(reloadedEntry).queryByText("New")).toBeNull();
  });

  it("asks before allowing unverified plugins and lets the owner turn that off again", async () => {
    const fixture = createTestTeamHubRuntime();
    const { items } =
      await fixture.client.listTenantLocalComputers("tenant-northstar");
    const computerId = items[0]!.computer_id;
    let allowUnverified = false;
    const blockedPlugin: TeamHubLocalComputerPlugin = {
      id: "local-zip-runtime",
      name: "Local Runtime",
      description: "Runs a local Agent.",
      source: "local",
      enabled: false,
      installed: true,
      status: "disabled",
      fingerprint: "f".repeat(64),
      capabilities: ["runtime"],
      allowed_env: [],
      configured_env_keys: [],
      models: [],
    };
    const policyCalls: unknown[] = [];
    fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [
        {
          ...items[0]!,
          status: "online",
          allow_unverified_plugins: allowUnverified,
          local_plugins: [blockedPlugin],
        },
      ],
    }));
    fixture.server.on(
      "POST",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-plugins/{pluginId}",
      async ({ params, request }) => {
        const body = (await request.json()) as Record<string, unknown>;
        policyCalls.push({ pluginId: params.pluginId, body });
        if (params.pluginId === "local-policy") {
          allowUnverified = Boolean(body.allow_unverified);
          return {
            computer_id: computerId,
            viewer_is_owner: true,
            online: true,
            allow_unverified: allowUnverified,
            plugin: {
              ...blockedPlugin,
              id: "local-policy",
              allow_unverified: allowUnverified,
            },
          };
        }
        return {
          computer_id: computerId,
          viewer_is_owner: true,
          online: true,
          plugin: blockedPlugin,
        };
      },
    );

    renderPlugins(fixture);

    // Home shows on-demand warning banner and warning subtitle on blocked tile.
    expect(
      await screen.findByText(
        "Unverified local plugins cannot run programs on this Computer.",
      ),
    ).toBeVisible();
    expect(
      screen.getByText("Unverified local plugins are turned off."),
    ).toHaveClass("text-app-warning");

    // Clicking the blocked plugin switch opens the confirmation dialog instead of enabling.
    fireEvent.click(
      screen.getByRole("switch", { name: "Enable Local Runtime" }),
    );
    const dialog = await screen.findByRole("dialog", {
      name: "Allow unverified local plugins",
    });
    const cancel = within(dialog).getByRole("button", { name: "Cancel" });
    const confirm = within(dialog).getByRole("button", { name: "Allow" });
    expect(cancel).toHaveAttribute("data-voice-close");
    expect(confirm).toHaveAttribute("data-voice-risk", "never");
    expect(policyCalls).toHaveLength(0);
    fireEvent.click(cancel);
    expect(screen.queryByRole("dialog")).toBeNull();

    // Detail page also shows the on-demand banner; confirming enables policy and hides banner.
    fireEvent.click(screen.getByRole("link", { name: "Local Runtime" }));
    expect(
      await screen.findByRole("heading", { level: 1, name: "Local Runtime" }),
    ).toBeVisible();
    expect(
      document.querySelector("[data-plugins-unverified-banner]"),
    ).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Allow" }));
    const detailDialog = await screen.findByRole("dialog", {
      name: "Allow unverified local plugins",
    });
    fireEvent.click(
      within(detailDialog).getByRole("button", { name: "Allow" }),
    );

    await waitFor(() =>
      expect(
        document.querySelector("[data-plugins-unverified-banner]"),
      ).toBeNull(),
    );
    expect(policyCalls).toEqual([
      { pluginId: "local-policy", body: { allow_unverified: true } },
    ]);

    // The permission stays visible while it is on, and one click takes it back.
    fireEvent.click(screen.getByRole("link", { name: "Plugins" }));
    const allowed = await screen.findByRole("switch", {
      name: "Allow unverified local plugins",
    });
    expect(allowed).toBeChecked();
    fireEvent.click(allowed);
    await waitFor(() => expect(allowed).not.toBeInTheDocument());
    expect(policyCalls.at(-1)).toEqual({
      pluginId: "local-policy",
      body: { allow_unverified: false },
    });
    expect(
      screen.getByText(
        "Unverified local plugins cannot run programs on this Computer.",
      ),
    ).toBeVisible();
  });

  it("groups every installed plugin by capability and searches every marketplace", async () => {
    const fixture = createTestTeamHubRuntime();
    const { items } =
      await fixture.client.listTenantLocalComputers("tenant-northstar");
    const computerId = items[0]!.computer_id;
    const sevenPlugins: TeamHubLocalComputerPlugin[] = Array.from(
      { length: 7 },
      (_, idx) => ({
        ...readyDshHarness,
        id: `plugin-${idx + 1}`,
        name: `Plugin ${idx + 1}`,
        capabilities: idx < 4 ? ["skill"] : ["connector"],
        source: "builtin",
        allowed_env: [],
        configured_env_keys: [],
      }),
    );
    fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [
        {
          ...items[0]!,
          status: "online",
          allow_unverified_plugins: false,
          local_plugins: sevenPlugins,
        },
      ],
    }));
    const listing = (id: string, name: string) => ({
      id,
      name,
      version: "1.0.0",
      sha256: "9".repeat(64),
      description: "Works with vaults.",
      capabilities: ["skill"],
      platforms: [],
      requirements: [],
      npm_packages: [],
      connector_urls: [],
      runs_local_code: true,
      manifest_version: 1,
    });
    const catalog = (name: string, plugins: ReturnType<typeof listing>[]) => ({
      name,
      release: "catalog-1",
      withdrawn: [],
      plugins,
    });
    const marketplace = vi.fn(async () => ({
      ok: true,
      state: {
        sources: [
          {
            repo: "simplexai-labs/linger-plugins",
            catalog: catalog("Linger Plugins", [
              listing("obsidian", "Obsidian"),
            ]),
          },
          {
            repo: "acme/tools",
            catalog: catalog("Acme Tools", [
              listing("obsidian-sync", "Obsidian Sync"),
              listing("acme-lint", "Acme Lint"),
            ]),
          },
        ],
        installed: [],
        platform: "macos",
      },
    }));
    (window as { lingerDesktop?: unknown }).lingerDesktop = {
      computer: {
        getStatus: async () => ({
          computerId,
          bridge: "connected",
          runtime: "ready",
        }),
        onStatus: () => () => {},
        enroll: async () => ({ computerId }),
      },
      plugins: { marketplace, importZip: vi.fn() },
    };

    renderPlugins(fixture);

    expect(await screen.findByText("Plugin 7")).toBeVisible();
    const inGroup = (name: string) =>
      within(screen.getByRole("list", { name })).getAllByRole("listitem");
    expect(inGroup("Skill")).toHaveLength(4);
    expect(inGroup("MCP")).toHaveLength(3);

    // A search without installed matches continues in every marketplace.
    const search = screen.getByRole("searchbox", { name: "Search plugins" });
    fireEvent.change(search, { target: { value: "Obsidian" } });
    expect(screen.getByRole("button", { name: "Clear search" })).toBeVisible();
    fireEvent.click(
      screen.getByRole("link", { name: "Search in marketplaces" }),
    );

    expect(
      await screen.findByRole("heading", { level: 1, name: "Marketplaces" }),
    ).toBeVisible();
    expect(
      screen.getByRole("searchbox", { name: "Search plugins" }),
    ).toHaveValue("Obsidian");
    expect(
      within(
        await screen.findByRole("list", {
          name: "simplexai-labs/linger-plugins",
        }),
      ).getByRole("button", { name: "Obsidian" }),
    ).toBeVisible();
    expect(
      within(screen.getByRole("list", { name: "acme/tools" })).getByRole(
        "button",
        { name: "Obsidian Sync" },
      ),
    ).toBeVisible();
    expect(screen.queryByText("Acme Lint")).toBeNull();

    // Without a search the page lists the marketplaces themselves.
    fireEvent.click(screen.getByRole("button", { name: "Clear search" }));
    expect(screen.getByRole("link", { name: "Acme Tools" })).toBeVisible();
  });

  it("switches between Computers that share a name and marks the offline one", async () => {
    const fixture = createTestTeamHubRuntime();
    const { items } =
      await fixture.client.listTenantLocalComputers("tenant-northstar");
    const computer = (id: string, status: "online" | "offline") => ({
      ...items[0]!,
      computer_id: id,
      display_name: "Work Mac",
      status,
      local_plugins: [{ ...readyDshHarness, name: `Plugin on ${id}` }],
    });
    fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [computer("comp_1", "online"), computer("comp_2", "offline")],
    }));

    renderPlugins(fixture);

    expect(await screen.findByText("Plugin on comp_1")).toBeVisible();
    fireEvent.click(screen.getByRole("combobox", { name: "Computer" }));
    fireEvent.click(
      screen.getByRole("option", { name: "Work Mac \u00b7 Offline" }),
    );
    expect(await screen.findByText("Plugin on comp_2")).toBeVisible();
    expect(screen.queryByText("Plugin on comp_1")).toBeNull();
  });

  it("keeps equal IDs apart and reports a failed refresh over a saved catalog", async () => {
    const fixture = createTestTeamHubRuntime();
    const { items } =
      await fixture.client.listTenantLocalComputers("tenant-northstar");
    const computerId = items[0]!.computer_id;
    fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [
        {
          ...items[0]!,
          status: "online",
          // Imported from a ZIP, so no marketplace receipt names it.
          local_plugins: [
            { ...readyDshHarness, id: "vault", name: "My Vault" },
          ],
        },
      ],
    }));
    const listing = (id: string, name: string, digit: string) => ({
      id,
      name,
      version: "1.0.0",
      sha256: digit.repeat(64),
      description: "Works with vaults.",
      capabilities: ["skill"],
      platforms: [],
      requirements: [],
      npm_packages: [],
      connector_urls: [],
      runs_local_code: false,
      manifest_version: 1,
    });
    const release = "catalog-" + "e".repeat(40);
    const state = {
      sources: [
        {
          repo: "simplexai-labs/linger-plugins",
          failed: true,
          catalog: {
            name: "Linger Plugins",
            release,
            withdrawn: [],
            plugins: [
              listing("obsidian", "Obsidian", "1"),
              listing("vault", "Vault", "2"),
            ],
          },
        },
        {
          repo: "acme/tools",
          catalog: {
            name: "Acme Tools",
            release,
            withdrawn: [],
            plugins: [listing("obsidian", "Obsidian Fork", "3")],
          },
        },
      ],
      installed: [],
      platform: "macos",
    };
    const marketplace = vi.fn((_id: string, cmd: { action: string }) =>
      cmd.action === "install"
        ? new Promise(() => {})
        : Promise.resolve({ ok: true, state }),
    );
    (window as { lingerDesktop?: unknown }).lingerDesktop = {
      computer: {
        getStatus: async () => ({
          computerId,
          bridge: "connected",
          runtime: "ready",
        }),
        onStatus: () => () => {},
        enroll: async () => ({ computerId }),
      },
      plugins: { marketplace, importZip: vi.fn() },
    };

    renderPlugins(
      fixture,
      undefined,
      "/t/tenant-northstar/settings/plugins?view=marketplaces",
    );

    // The saved catalog stays usable, and the row says that it is not fresh.
    const official = (
      await screen.findByRole("link", { name: "Linger Plugins" })
    ).closest("li")!;
    expect(
      within(official).getByText(
        "Refresh failed. Showing the last saved catalog.",
      ),
    ).toBeVisible();
    expect(
      within(official).getByText("2 plugins · simplexai-labs/linger-plugins"),
    ).toBeVisible();

    fireEvent.change(
      screen.getByRole("searchbox", { name: "Search plugins" }),
      {
        target: { value: "vault" },
      },
    );
    const catalogRow = (repo: string, id: string) =>
      within(screen.getByRole("list", { hidden: true, name: repo }))
        .getAllByRole("listitem", { hidden: true })
        .find((row) => row.dataset.catalogRow === id)!;
    await screen.findByRole("list", { name: "acme/tools" });

    // The owner's own package holds this ID, so the catalog's is not installed.
    const taken = catalogRow("simplexai-labs/linger-plugins", "vault");
    expect(
      within(taken).getByText("Another package uses this ID"),
    ).toBeVisible();
    expect(within(taken).queryByRole("link")).toBeNull();

    // Only the package being installed shows progress.
    fireEvent.click(
      within(catalogRow("acme/tools", "obsidian")).getByRole("button", {
        name: "Obsidian Fork",
      }),
    );
    fireEvent.click(
      within(await screen.findByRole("dialog")).getByRole("button", {
        name: "Install",
      }),
    );
    await waitFor(() =>
      expect(
        within(catalogRow("acme/tools", "obsidian")).getByLabelText("Loading…"),
      ).toBeInTheDocument(),
    );
    const other = within(
      catalogRow("simplexai-labs/linger-plugins", "obsidian"),
    );
    expect(other.queryByLabelText("Loading…")).toBeNull();
    // A review cannot open until the running request ends.
    for (const button of other.getAllByRole("button", { hidden: true }))
      expect(button).toBeDisabled();
  });
});

it("shows offline instead of a pairing error for a previously pairable channel", async () => {
  const fixture = createTestTeamHubRuntime();
  const { items } =
    await fixture.client.listTenantLocalComputers("tenant-northstar");
  const plugin: TeamHubLocalComputerPlugin = {
    id: "sample",
    name: "Sample",
    source: "local",
    installed: true,
    enabled: true,
    status: "ready",
    allowed_env: [],
    configured_env_keys: [],
    models: [],
    capabilities: ["channel"],
    channels: [{ id: "chat", name: "Sample chat", status: "pairable" }],
  };
  fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
    items: [{ ...items[0]!, status: "offline", local_plugins: [plugin] }],
  }));
  renderPlugins(fixture);
  fireEvent.click(await screen.findByRole("link", { name: "Sample" }));
  expect(await screen.findByText("Sample chat")).toBeVisible();
  expect(screen.getAllByText("Offline").length).toBeGreaterThan(0);
  expect(screen.queryByText("Needs attention")).toBeNull();
});

it("links the guide of a channel with no settings and warns that uninstalling disconnects it", async () => {
  const fixture = createTestTeamHubRuntime();
  const { items } =
    await fixture.client.listTenantLocalComputers("tenant-northstar");
  const plugin: TeamHubLocalComputerPlugin = {
    id: "sample",
    name: "Sample",
    source: "local",
    installed: true,
    enabled: true,
    status: "ready",
    docs_url: "https://example.org/guide",
    allowed_env: [],
    configured_env_keys: [],
    models: [],
    capabilities: ["channel"],
    channels: [{ id: "chat", name: "Sample chat", status: "pairable" }],
  };
  fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
    items: [{ ...items[0]!, status: "online", local_plugins: [plugin] }],
  }));
  renderPlugins(fixture);
  fireEvent.click(await screen.findByRole("link", { name: "Sample" }));
  expect(
    await screen.findByRole("link", { name: "Setup guide \u2197" }),
  ).toHaveAttribute("href", plugin.docs_url);
  expect(screen.queryByRole("button", { name: "Configure" })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Uninstall Sample" }));
  const dialog = screen.getByRole("dialog");
  expect(dialog).toHaveTextContent("Removes the plugin, settings");
  expect(dialog).toHaveTextContent("Its channels are disconnected too.");
});

it("asks the owner to review a plugin that changed while its setup was open", async () => {
  const fixture = createTestTeamHubRuntime();
  const { items } =
    await fixture.client.listTenantLocalComputers("tenant-northstar");
  let plugin = readyDshHarness;
  const calls: unknown[] = [];
  fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
    items: [{ ...items[0]!, status: "online", local_plugins: [plugin] }],
  }));
  fixture.server.on(
    "POST",
    "/v0/tenants/{tenantId}/local-computers/{computerId}/local-plugins/{pluginId}",
    async ({ request }) => {
      calls.push(await request.json());
      if (plugin.fingerprint === readyDshHarness.fingerprint) {
        plugin = { ...plugin, fingerprint: "c".repeat(64) };
        return teamHubErrorResponse(400, "LOCAL_PLUGIN_INVALID_CONFIG", "");
      }
      return {
        computer_id: items[0]!.computer_id,
        viewer_is_owner: true,
        online: true,
        plugin,
      };
    },
  );
  renderPlugins(fixture);
  fireEvent.click(await screen.findByRole("link", { name: plugin.name }));
  const typeKeyAndSave = async () => {
    fireEvent.click(await screen.findByRole("button", { name: "Configure" }));
    fireEvent.change(screen.getByLabelText("DeepSeek API key"), {
      target: { value: "typed-key" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save & check" }));
  };
  await typeKeyAndSave();
  expect(await screen.findByRole("alert")).toHaveTextContent(
    "This plugin changed on the computer.",
  );
  expect(screen.getByLabelText("DeepSeek API key")).toHaveValue("typed-key");
  const save = screen.getByRole("button", { name: "Save & check" });
  expect(save).toBeDisabled();
  fireEvent.submit(
    save.closest("dialog, [role=dialog]")!.querySelector("form")!,
  );
  expect(calls).toHaveLength(1);

  fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
  await typeKeyAndSave();
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(calls).toEqual(
    [readyDshHarness.fingerprint, plugin.fingerprint].map((fingerprint) => ({
      enabled: true,
      env: { DEEPSEEK_API_KEY: "typed-key" },
      fingerprint,
    })),
  );
});

it("shows why a plugin or connector is unavailable", async () => {
  const fixture = createTestTeamHubRuntime();
  const { items } =
    await fixture.client.listTenantLocalComputers("tenant-northstar");
  const base: TeamHubLocalComputerPlugin = {
    id: "tools",
    name: "Tools",
    source: "local",
    installed: true,
    enabled: true,
    status: "error",
    allowed_env: [],
    configured_env_keys: [],
    models: [],
    capabilities: ["connector"],
    connectors: [
      {
        id: "files",
        name: "Files",
        transport: "stdio",
        status: "error",
        tool_count: 0,
        message: "Connector reason",
      },
    ],
  };
  const skill: TeamHubLocalComputerPlugin = {
    ...base,
    id: "scripts",
    name: "Scripts",
    capabilities: ["skill"],
    connectors: undefined,
    message: "Skill reason",
  };
  const mixed: TeamHubLocalComputerPlugin = {
    ...skill,
    id: "mixed",
    name: "Mixed",
    capabilities: ["connector", "skill"],
    connectors: [
      {
        id: "search",
        name: "Search",
        transport: "http",
        status: "discovered",
        tool_count: 1,
      },
    ],
  };
  fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
    items: [
      { ...items[0]!, status: "online", local_plugins: [base, skill, mixed] },
    ],
  }));
  renderPlugins(fixture);
  fireEvent.click(await screen.findByRole("link", { name: "Tools" }));
  expect(await screen.findByText("Connector reason")).toBeVisible();
  fireEvent.click(screen.getByRole("link", { name: "Plugins" }));
  fireEvent.click(await screen.findByRole("link", { name: "Scripts" }));
  expect(await screen.findByText("Skill reason")).toBeVisible();
  fireEvent.click(screen.getByRole("link", { name: "Plugins" }));
  const row = await screen.findByRole("link", { name: "Mixed" });
  expect(row).toHaveAccessibleDescription("Needs attention");
  // Buttons wrap below the name instead of squeezing it.
  expect(row.closest("li")!.firstElementChild).toHaveClass("basis-48");
  fireEvent.click(row);
  expect(await screen.findByText("Skill reason")).toBeVisible();
  expect(screen.getByText("Tools discovered")).toBeVisible();
});

it("keeps a finished import and a confirmed execution switch when the list is behind", async () => {
  resetLocalStorage();
  const fixture = createTestTeamHubRuntime();
  const { items } =
    await fixture.client.listTenantLocalComputers("tenant-northstar");
  const localUnverified: TeamHubLocalComputerPlugin = {
    ...readyDshHarness,
    id: "custom-tool",
    name: "Custom Tool",
    source: "local",
    enabled: false,
    status: "disabled",
    capabilities: ["skill"],
    allowed_env: [],
    configured_env_keys: [],
    models: [],
  };
  // The Computer has not sent its inventory event yet.
  const listComputers = vi.fn(() => ({
    items: [
      {
        ...items[0]!,
        status: "online" as const,
        allow_unverified_plugins: false,
        local_plugins: [localUnverified],
      },
    ],
  }));
  fixture.server.on(
    "GET",
    "/v0/tenants/{tenantId}/local-computers",
    listComputers,
  );
  fixture.server.on(
    "POST",
    "/v0/tenants/{tenantId}/local-computers/{computerId}/local-plugins/{pluginId}",
    ({ params }) =>
      params.pluginId === "local-policy"
        ? {
            computer_id: items[0]!.computer_id,
            viewer_is_owner: true,
            online: true,
            allow_unverified: true,
            plugin: {
              ...readyDshHarness,
              id: "local-policy",
              fingerprint: undefined,
            },
          }
        : teamHubErrorResponse(503, "LOCAL_COMPUTER_OFFLINE", "Not refreshed"),
  );
  const importZip = vi.fn().mockResolvedValue({ ok: true, pluginId: "dsh" });
  const computerId = items[0]!.computer_id;
  (window as { lingerDesktop?: unknown }).lingerDesktop = {
    computer: {
      getStatus: async () => ({
        bridge: "connected",
        runtime: "ready",
        computerId,
        activeOperations: 0,
      }),
      onStatus: () => () => {},
      enroll: async () => ({ computerId }),
    },
    plugins: { importZip },
  };
  try {
    renderPlugins(fixture);
    const importButton = () =>
      screen.getByRole("button", { name: "Import plugin" });
    await waitFor(() => expect(importButton()).toBeEnabled());
    listComputers.mockClear();
    fireEvent.click(importButton());
    // The page reads the list again once the import has settled.
    await waitFor(() => expect(listComputers).toHaveBeenCalled());
    await waitFor(() => expect(importButton()).toBeEnabled());
    expect(importZip).toHaveBeenCalledOnce();
    expect(screen.queryByRole("alert")).toBeNull();

    // Confirm enabling unverified policy via the on-demand banner & dialog.
    expect(
      document.querySelector("[data-plugins-unverified-banner]"),
    ).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: "Allow" }));
    const confirmDialog = await screen.findByRole("dialog", {
      name: "Allow unverified local plugins",
    });
    fireEvent.click(
      within(confirmDialog).getByRole("button", { name: "Allow" }),
    );
    await waitFor(() =>
      expect(
        document.querySelector("[data-plugins-unverified-banner]"),
      ).toBeNull(),
    );
  } finally {
    cleanup();
    delete (window as { lingerDesktop?: unknown }).lingerDesktop;
  }
});

it("keeps the parts that need no program usable before an install", async () => {
  resetLocalStorage();
  const fixture = createTestTeamHubRuntime();
  const { items } =
    await fixture.client.listTenantLocalComputers("tenant-northstar");
  const mail: TeamHubLocalComputerPlugin = {
    ...readyDshHarness,
    id: "mail",
    name: "Mail",
    source: "local",
    enabled: false,
    installed: false,
    status: "disabled",
    capabilities: ["connector"],
    // The Computer accepts this comment, but the page cannot show the icon.
    icon_svg: "<!-- Exported --><svg></svg>",
    allowed_env: [],
    install: { state: "available", packages: ["mail@1.0.0"] },
  };
  const notes: TeamHubLocalComputerPlugin = {
    ...mail,
    id: "notes",
    name: "Notes",
    capabilities: ["connector", "skill"],
  };
  const docs: TeamHubLocalComputerPlugin = {
    ...mail,
    id: "docs",
    name: "Docs",
    enabled: true,
    status: "ready",
    connectors: [
      {
        id: "docs",
        name: "Docs",
        transport: "http",
        status: "authentication_required",
        authorization: "required",
        tool_count: 0,
      },
    ],
  };
  fixture.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
    items: [
      {
        ...items[0]!,
        status: "online",
        allow_unverified_plugins: false,
        local_plugins: [mail, notes, docs],
      },
    ],
  }));
  const configure = vi.fn(() => ({
    computer_id: items[0]!.computer_id,
    viewer_is_owner: true,
    online: true,
    plugin: { ...notes, enabled: true },
  }));
  fixture.server.on(
    "POST",
    "/v0/tenants/{tenantId}/local-computers/{computerId}/local-plugins/{pluginId}",
    async ({ params, request }) => {
      expect(params.pluginId).toBe("notes");
      expect(await request.json()).toEqual({
        enabled: true,
        fingerprint: notes.fingerprint,
      });
      return configure();
    },
  );
  renderPlugins(fixture);
  const row = (await screen.findByRole("link", { name: "Mail" })).closest(
    "li",
  )!;
  expect(row.querySelector("img")).toBeNull();
  expect(within(row).queryByRole("switch")).toBeNull();
  fireEvent.click(within(row).getByRole("button", { name: "Set up" }));
  expect(screen.getByRole("button", { name: "Install" })).toBeDisabled();
  fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
  // A pending sign-in hides neither the missing program nor the switch.
  const signInRow = within(
    screen.getByRole("link", { name: "Docs" }).closest("li")!,
  );
  expect(signInRow.getByRole("button", { name: "Connect" })).toBeEnabled();
  expect(signInRow.getByRole("button", { name: "Configure" })).toBeEnabled();
  expect(signInRow.getByRole("switch", { name: "Enable Docs" })).toBeChecked();
  // The Skill runs nothing, so neither the missing program nor the execution
  // policy holds it back.
  fireEvent.click(screen.getByRole("switch", { name: "Enable Notes" }));
  await waitFor(() => expect(configure).toHaveBeenCalledOnce());
  expect(screen.queryByRole("alert")).toBeNull();
});
