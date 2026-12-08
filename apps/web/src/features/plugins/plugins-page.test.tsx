import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { Suspense } from "react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";

import { AgentConnectors } from "@/features/apps/agent-connectors";
import { ConnectedAppsPage } from "@/features/apps/connected-apps-page";
import {
  hasAcpRuntimeCapability,
  resolveAgentAcpHarness,
} from "@/features/local-computer/acp-harness-brand";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import type {
  TeamHubLocalComputerAcpHarness,
  TeamHubLocalComputerPage,
} from "@/features/teamhub/teamhub-types";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";

import { PluginsPage } from "./plugins-page";

const dshIconSvg =
  '<svg viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><path d="M2 2h20v20H2z" fill="#4D6BFE"/></svg>';

const readyDshHarness: TeamHubLocalComputerAcpHarness = {
  id: "dsh",
  name: "DeepSeek Harness",
  plugin_version: "0.2.2",
  icon_svg: dshIconSvg,
  description:
    "DeepSeek coding agent harness (dsh) over Agent Client Protocol.",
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

describe("PluginsPage", () => {
  afterEach(() => {
    cleanup();
    delete (window as { lingerDesktop?: unknown }).lingerDesktop;
  });

  it("imports a zip plugin in Desktop, toggles unverified policy, and uninstalls", async () => {
    const fixture = createTestTeamHubRuntime();
    let allowUnverified = false;
    let harnesses: TeamHubLocalComputerAcpHarness[] = [];

    fixture.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers",
      (): TeamHubLocalComputerPage => ({
        items: [
          {
            computer_id: "comp_1",
            display_name: "Plugin Test Mac",
            status: "online",
            active_operations: 0,
            upgrade_required: false,
            acp_allow_unverified: allowUnverified,
            ...(harnesses.length > 0 ? { acp_harnesses: harnesses } : {}),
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
      harnessId: string;
      body: Record<string, unknown>;
    }> = [];

    fixture.server.on(
      "POST",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/acp-harnesses/{harnessId}",
      async ({ params, request }) => {
        const body = (await request.json()) as Record<string, unknown>;
        const harnessId = params.harnessId ?? "";
        configureCalls.push({ harnessId, body });

        if (harnessId === "local-policy") {
          allowUnverified = Boolean(body.allow_unverified);
          return {
            computer_id: "comp_1",
            viewer_is_owner: true,
            online: true,
            allow_unverified: allowUnverified,
            harness: {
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
          harnesses = [];
          return {
            computer_id: "comp_1",
            viewer_is_owner: true,
            online: true,
            harness: {
              ...readyDshHarness,
              enabled: false,
              installed: false,
              uninstalled: true,
              status: "not_installed",
              models: [],
            },
          };
        }

        harnesses = [
          {
            ...readyDshHarness,
            enabled:
              typeof body.enabled === "boolean"
                ? body.enabled
                : readyDshHarness.enabled,
          },
        ];
        return {
          computer_id: "comp_1",
          viewer_is_owner: true,
          online: true,
          harness: harnesses[0],
        };
      },
    );

    const importZip = vi.fn().mockResolvedValue({
      ok: true,
      harnessId: "dsh",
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

    render(
      <QueryClientProvider
        client={
          new QueryClient({
            defaultOptions: {
              queries: { retry: false },
              mutations: { retry: false },
            },
          })
        }
      >
        <TeamHubRuntimeProvider runtime={fixture}>
          <MemoryRouter
            initialEntries={["/t/tenant-northstar/settings/plugins"]}
          >
            <Suspense fallback={<div>Loading…</div>}>
              <Routes>
                <Route
                  element={<PluginsPage />}
                  path="/t/:tenantId/settings/plugins"
                />
              </Routes>
            </Suspense>
          </MemoryRouter>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );

    expect(await screen.findByText("No plugins installed yet")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Import plugin" }));

    expect(await screen.findByText("DeepSeek Harness")).toBeVisible();
    expect(screen.getByText("v0.2.2")).toBeVisible();
    expect(screen.getByText("ACP Harness")).toBeVisible();
    expect(
      screen.getByText("Models: DeepSeek Chat (V3.2), DeepSeek Reasoner (R1)"),
    ).toBeVisible();
    expect(importZip).toHaveBeenCalledTimes(1);
    expect(configureCalls[0]).toEqual({
      harnessId: "dsh",
      body: { enabled: true },
    });

    // Toggle Allow unverified local plugins
    const policySwitch = screen.getByRole("switch", {
      name: "Allow unverified local plugins",
    });
    expect(policySwitch).not.toBeChecked();
    fireEvent.click(policySwitch);
    await waitFor(() => expect(policySwitch).toBeChecked());
    expect(
      screen.getByText(
        "Enabled local plugins can run child processes on your Computer.",
      ),
    ).toBeVisible();

    // Uninstall DeepSeek Harness
    fireEvent.click(
      screen.getByRole("button", { name: "Uninstall DeepSeek Harness" }),
    );
    expect(await screen.findByText("No plugins installed yet")).toBeVisible();
  });

  it("renders composite Skill + Connector plugins and projects connectors without polluting runtime selectors", async () => {
    const fixture = createTestTeamHubRuntime();
    const compositePlugin: TeamHubLocalComputerAcpHarness = {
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
          tool_names: ["store_entity", "query_graph"],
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
      resolveAgentAcpHarness(
        { acp_harnesses: [compositePlugin] },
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
            display_name: "Plugin Test Mac",
            status: "online",
            active_operations: 0,
            upgrade_required: false,
            acp_allow_unverified: true,
            acp_harnesses: [compositePlugin],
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

    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    const { unmount } = render(
      <QueryClientProvider client={queryClient}>
        <TeamHubRuntimeProvider runtime={fixture}>
          <MemoryRouter
            initialEntries={["/t/tenant-northstar/settings/plugins"]}
          >
            <Suspense fallback={<div>Loading…</div>}>
              <Routes>
                <Route
                  element={<PluginsPage />}
                  path="/t/:tenantId/settings/plugins"
                />
              </Routes>
            </Suspense>
          </MemoryRouter>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Memory Kit")).toBeVisible();
    expect(screen.getByText("Connector")).toBeVisible();
    expect(screen.getByText("Skill")).toBeVisible();
    expect(screen.queryByText("ACP Harness")).not.toBeInTheDocument();
    expect(
      screen.getByText("Connectors: Memory Graph (2 tools)"),
    ).toBeVisible();
    expect(screen.getByText("Skills: /memory-curator")).toBeVisible();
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
    expect(
      screen.getByText("Connected \u00b7 2 tools \u00b7 Plugin Test Mac"),
    ).toBeVisible();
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
  });
});
