import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { describe, expect, it, vi } from "vitest";

import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";
import {
  gb,
  gpuPool,
  labView,
  localModel,
  modelView,
} from "@/features/local-models/local-models-test-support";
import { type TestRouteHandler } from "@/test/teamhub-test-server";
import type {
  TeamHubTenantAgent,
  TeamHubTenantAgentUpdateInput,
} from "@/features/teamhub/teamhub-types";

import { DirectAgentModelSwitch } from "./direct-agent-model-switch";

const runtimeModels = [
  {
    allowed_reasoning_effort: ["low", "medium", "high"],
    id: "gpt-5.4",
    label: "5.4 Sol",
  },
  {
    allowed_reasoning_effort: ["low", "high"],
    id: "gpt-5.4-luna",
    label: "5.4 Luna",
  },
];

describe("Direct Agent runtime settings", () => {
  it("hides the entry from another Agent sponsor", () => {
    renderSwitch({ currentActorId: "someone-else" });
    expect(screen.queryByRole("button")).toBeNull();
  });
  it("keeps one summary entry and saves only after confirming the full dialog", async () => {
    const updateTenantAgent = vi.fn(({ body }: { body: unknown }) => ({
      ...localAgent(),
      runtime: (body as TeamHubTenantAgentUpdateInput).runtime!,
      configuration_revision: 5,
    }));
    renderSwitch({ updateTenantAgent });
    fireEvent.click(
      await screen.findByRole("button", { name: "5.4 Sol Medium" }),
    );
    expect(
      await screen.findByRole("dialog", { name: "Runtime settings" }),
    ).toBeVisible();
    await waitFor(() =>
      expect(
        screen.getByRole("combobox", { name: "Agent runtime" }),
      ).toHaveTextContent("Codex"),
    );
    fireEvent.click(screen.getByRole("combobox", { name: "Agent model" }));
    fireEvent.click(await screen.findByRole("option", { name: "5.4 Luna" }));
    fireEvent.click(
      screen.getByRole("combobox", { name: "Agent reasoning effort" }),
    );
    fireEvent.click(await screen.findByRole("option", { name: "High" }));
    expect(updateTenantAgent).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Save Runtime" }));
    await waitFor(() =>
      expect(updateTenantAgent).toHaveBeenCalledWith(
        expect.objectContaining({
          params: { tenantId: "tenant-northstar", agentId: "actor-sol" },
          body: {
            expected_configuration_revision: 4,
            runtime: {
              model: "gpt-5.4-luna",
              reasoning_effort: "high",
              placement: {
                type: "local",
                computer_id: "computer-1",
                workspace_grant_id: "grant-1",
                runtime_type: "codex",
              },
            },
          },
        }),
      ),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });
  it("keeps the effort outside the model label that shortens", async () => {
    renderSwitch({});
    const trigger = await screen.findByRole("button", {
      name: "5.4 Sol Medium",
    });
    const label = within(trigger).getByText("5.4 Sol");
    expect(label).toHaveClass("agent-model-switch-trigger-label");
    expect(label).not.toHaveTextContent("Medium");
    expect(within(trigger).getByText("Medium")).toHaveClass(
      "agent-model-switch-trigger-effort",
    );
  });
  it("allows inspecting while busy but disables saving", async () => {
    const updateTenantAgent = vi.fn();
    renderSwitch({ updateTenantAgent, busy: true });
    fireEvent.click(
      await screen.findByRole("button", { name: "5.4 Sol Medium" }),
    );
    // The settings dialog is a lazy chunk on its first open.
    expect(
      await screen.findByRole("button", { name: "Save Runtime" }),
    ).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(updateTenantAgent).not.toHaveBeenCalled();
  });

  it("resolves Bifrost localmodels-library model names from local-models before Pi lists them", async () => {
    const base = localAgent();
    const piAgent: TeamHubTenantAgent = {
      ...base,
      runtime: {
        model: "localmodels-library/qwen3-coder-30b",
        placement: {
          computer_id: "computer-1",
          runtime_type: "pi",
          type: "local",
          workspace_grant_id: "grant-1",
        },
      },
    };
    const runtime = createTestTeamHubRuntime();
    runtime.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [
        {
          computer_id: "computer-1",
          display_name: "Computer",
          runtimes: [{ models: [], status: "ready", type: "pi" }],
          status: "online",
          workspace_grants: [
            {
              grant_id: "grant-1",
              label: "Workspace",
              mode: "workspace-write",
            },
          ],
        },
      ],
    }));
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models",
      () => labView(),
    );

    render(
      <MemoryRouter>
        <QueryClientProvider
          client={
            new QueryClient({
              defaultOptions: { queries: { retry: false } },
            })
          }
        >
          <DirectAgentModelSwitch
            client={runtime.client}
            currentActorId="actor-jenny"
            registration={piAgent}
            tenantId="tenant-northstar"
          />
        </QueryClientProvider>
      </MemoryRouter>,
    );

    expect(
      await screen.findByRole("button", { name: "Qwen3 Coder 30B" }),
    ).toBeVisible();
  });

  it("lets Another Me save Runtime=Pi when its saved workspace grant is stale", async () => {
    const anotherMe: TeamHubTenantAgent = {
      ...localAgent(),
      actor: {
        ...localAgent().actor,
        display_name: "Linger",
        id: "actor-another-me",
      },
      agent_type: "anotherme",
      runtime: {
        model: "gpt-5.6-terra",
        placement: {
          computer_id: "computer-1",
          runtime_type: "codex",
          type: "local",
          workspace_grant_id: "grant-stale",
        },
        reasoning_effort: "medium",
      },
    };
    const updateTenantAgent = vi.fn(({ body }: { body: unknown }) => ({
      ...anotherMe,
      runtime: (body as TeamHubTenantAgentUpdateInput).runtime!,
      configuration_revision: 5,
    }));
    const runtime = createTestTeamHubRuntime();
    runtime.server.on(
      "PATCH",
      "/v0/tenants/{tenantId}/agents/{agentId}",
      updateTenantAgent,
    );
    runtime.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [
        {
          computer_id: "computer-1",
          display_name: "Windows PC",
          status: "online",
          runtimes: [
            { type: "codex", status: "ready", models: runtimeModels },
            {
              type: "pi",
              status: "ready",
              models: [
                {
                  id: "qwen3.8-flash-next-nvfp4-nvfp4-qad",
                  label: "qwen3.8-flash-next-nvfp4-nvfp4-qad",
                  allowed_reasoning_effort: ["low", "medium"],
                  default_reasoning_effort: "medium",
                },
              ],
            },
          ],
          workspace_grants: [
            {
              grant_id: "grant-current",
              label: "Linger",
              mode: "workspace-write",
            },
          ],
        },
      ],
    }));
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models",
      () => labView(),
    );

    render(
      <MemoryRouter>
        <QueryClientProvider
          client={
            new QueryClient({
              defaultOptions: { queries: { retry: false } },
            })
          }
        >
          <DirectAgentModelSwitch
            client={runtime.client}
            currentActorId="actor-jenny"
            registration={anotherMe}
            tenantId="tenant-northstar"
          />
        </QueryClientProvider>
      </MemoryRouter>,
    );

    fireEvent.click(
      await screen.findByRole("button", { name: "gpt-5.6-terra Medium" }),
    );
    expect(
      await screen.findByRole("dialog", { name: "Runtime settings" }),
    ).toBeVisible();
    await waitFor(() =>
      expect(
        screen.getByRole("combobox", { name: "Agent model" }),
      ).toHaveTextContent("gpt-5.6-terra · Unavailable"),
    );
    expect(
      screen.queryByText("Runtime options are unavailable."),
    ).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("combobox", { name: "Agent runtime" }));
    fireEvent.click(await screen.findByRole("option", { name: /Pi/ }));
    await waitFor(() =>
      expect(
        screen.getByRole("combobox", { name: "Agent model" }),
      ).toHaveTextContent("qwen3.8-flash-next-nvfp4-nvfp4-qad"),
    );

    const save = screen.getByRole("button", { name: "Save Runtime" });
    expect(save).toBeEnabled();
    fireEvent.click(save);
    await waitFor(() =>
      expect(updateTenantAgent).toHaveBeenCalledWith(
        expect.objectContaining({
          params: { tenantId: "tenant-northstar", agentId: "actor-another-me" },
          body: {
            expected_configuration_revision: 4,
            runtime: {
              model: "qwen3.8-flash-next-nvfp4-nvfp4-qad",
              reasoning_effort: "medium",
              placement: {
                type: "local",
                computer_id: "computer-1",
                workspace_grant_id: "grant-current",
                runtime_type: "pi",
              },
            },
          },
        }),
      ),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it.each([
    { expectedTitle: "Loading", state: "loading" as const },
    { expectedTitle: "Standby", state: "idle" as const },
    { expectedTitle: "Couldn't load", state: "failed" as const },
  ])(
    "shows a subtle readiness indicator on the trigger when the bound local Pi model is $state",
    async ({ expectedTitle, state }) => {
      const piAgent: TeamHubTenantAgent = {
        ...localAgent(),
        runtime: {
          model: "localmodels-library/qwen3-coder-30b",
          placement: {
            computer_id: "computer-1",
            runtime_type: "pi",
            type: "local",
            workspace_grant_id: "grant-1",
          },
        },
      };
      const runtime = createTestTeamHubRuntime();
      runtime.server.on(
        "GET",
        "/v0/tenants/{tenantId}/local-computers",
        () => ({
          items: [
            {
              computer_id: "computer-1",
              display_name: "Computer",
              runtimes: [
                {
                  models: [
                    {
                      id: "localmodels-library/qwen3-coder-30b",
                      label: "Qwen3 Coder 30B",
                    },
                  ],
                  status: "ready",
                  type: "pi",
                },
              ],
              status: "online",
              workspace_grants: [
                {
                  grant_id: "grant-1",
                  label: "Workspace",
                  mode: "workspace-write",
                },
              ],
            },
          ],
        }),
      );
      const baseView = labView();
      runtime.server.on(
        "GET",
        "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models",
        () => ({
          ...baseView,
          models: baseView.models.map((item) =>
            item.model.pi_model === "localmodels-library/qwen3-coder-30b"
              ? { ...item, model: { ...item.model, state } }
              : item,
          ),
        }),
      );

      render(
        <MemoryRouter>
          <QueryClientProvider
            client={
              new QueryClient({
                defaultOptions: { queries: { retry: false } },
              })
            }
          >
            <DirectAgentModelSwitch
              client={runtime.client}
              currentActorId="actor-jenny"
              registration={piAgent}
              tenantId="tenant-northstar"
            />
          </QueryClientProvider>
        </MemoryRouter>,
      );

      const trigger = await screen.findByRole("button", {
        name: "Qwen3 Coder 30B",
      });
      await waitFor(() =>
        expect(
          trigger.querySelector(`[data-local-model-status="${state}"]`),
        ).not.toBeNull(),
      );
      expect(trigger).toHaveAttribute("title", expectedTitle);
    },
  );

  it("suppresses stale readiness indicators when the local computer is offline", async () => {
    const piAgent: TeamHubTenantAgent = {
      ...localAgent(),
      runtime: {
        model: "localmodels-library/qwen3-coder-30b",
        placement: {
          computer_id: "computer-1",
          runtime_type: "pi",
          type: "local",
          workspace_grant_id: "grant-1",
        },
      },
    };
    const runtime = createTestTeamHubRuntime();
    runtime.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [
        {
          computer_id: "computer-1",
          display_name: "Computer",
          runtimes: [
            {
              models: [
                {
                  id: "localmodels-library/qwen3-coder-30b",
                  label: "Qwen3 Coder 30B",
                },
              ],
              status: "ready",
              type: "pi",
            },
          ],
          status: "offline",
          workspace_grants: [
            {
              grant_id: "grant-1",
              label: "Workspace",
              mode: "workspace-write",
            },
          ],
        },
      ],
    }));
    const baseView = labView();
    const localModelsHandler = vi.fn(() => ({
      ...baseView,
      computer: {
        ...baseView.computer,
        computer_id: "computer-1",
        status: "offline" as const,
      },
      models: baseView.models.map((item) =>
        item.model.pi_model === "localmodels-library/qwen3-coder-30b"
          ? { ...item, model: { ...item.model, state: "loading" as const } }
          : item,
      ),
    }));
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models",
      localModelsHandler,
    );

    render(
      <MemoryRouter>
        <QueryClientProvider
          client={
            new QueryClient({
              defaultOptions: { queries: { retry: false } },
            })
          }
        >
          <DirectAgentModelSwitch
            client={runtime.client}
            currentActorId="actor-jenny"
            registration={piAgent}
            tenantId="tenant-northstar"
          />
        </QueryClientProvider>
      </MemoryRouter>,
    );

    const trigger = await screen.findByRole("button", {
      name: "Qwen3 Coder 30B",
    });
    await waitFor(() => expect(localModelsHandler).toHaveBeenCalled());
    expect(trigger.querySelector("[data-local-model-status]")).toBeNull();
    expect(trigger).not.toHaveAttribute("title");
  });

  it.each([
    {
      label: "Claude Sonnet 4.6",
      model: "anthropic/claude-sonnet-4-6",
      name: "cloud Pi",
    },
    {
      label: "DeepSeek Chat",
      model: "localmodels/localmodels-byok",
      name: "Bifrost BYOK Pi",
    },
    {
      label: "DeepSeek Chat",
      model: "localmodels-byok/deepseek-chat",
      name: "direct BYOK Pi",
    },
  ])(
    "does not query local-models for $name Agents on the trigger",
    async ({ label, model }) => {
      const piAgent: TeamHubTenantAgent = {
        ...localAgent(),
        runtime: {
          model,
          placement: {
            computer_id: "computer-1",
            runtime_type: "pi",
            type: "local",
            workspace_grant_id: "grant-1",
          },
        },
      };
      const runtime = createTestTeamHubRuntime();
      runtime.server.on(
        "GET",
        "/v0/tenants/{tenantId}/local-computers",
        () => ({
          items: [
            {
              computer_id: "computer-1",
              display_name: "Computer",
              runtimes: [
                {
                  models: [{ id: model, label }],
                  status: "ready",
                  type: "pi",
                },
              ],
              status: "online",
              workspace_grants: [
                {
                  grant_id: "grant-1",
                  label: "Workspace",
                  mode: "workspace-write",
                },
              ],
            },
          ],
        }),
      );
      const localModelsHandler = vi.fn(() => labView());
      runtime.server.on(
        "GET",
        "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models",
        localModelsHandler,
      );

      render(
        <MemoryRouter>
          <QueryClientProvider
            client={
              new QueryClient({
                defaultOptions: { queries: { retry: false } },
              })
            }
          >
            <DirectAgentModelSwitch
              client={runtime.client}
              currentActorId="actor-jenny"
              registration={piAgent}
              tenantId="tenant-northstar"
            />
          </QueryClientProvider>
        </MemoryRouter>,
      );

      const trigger = await screen.findByRole("button", { name: label });
      expect(localModelsHandler).not.toHaveBeenCalled();
      expect(trigger.querySelector("[data-local-model-status]")).toBeNull();
      expect(trigger).not.toHaveAttribute("title");
    },
  );

  it("queries local-models and renders readiness for direct-Pi local library model IDs", async () => {
    const directPiModel = "localmodels-lib-qwen3-coder-30b/Qwen3-Coder-30B";
    const piAgent: TeamHubTenantAgent = {
      ...localAgent(),
      runtime: {
        model: directPiModel,
        placement: {
          computer_id: "computer-1",
          runtime_type: "pi",
          type: "local",
          workspace_grant_id: "grant-1",
        },
      },
    };
    const runtime = createTestTeamHubRuntime();
    runtime.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [
        {
          computer_id: "computer-1",
          display_name: "Computer",
          runtimes: [
            {
              models: [{ id: directPiModel, label: "Qwen3 Coder 30B" }],
              status: "ready",
              type: "pi",
            },
          ],
          status: "online",
          workspace_grants: [
            {
              grant_id: "grant-1",
              label: "Workspace",
              mode: "workspace-write",
            },
          ],
        },
      ],
    }));
    const baseView = labView();
    const localModelsHandler = vi.fn(() => ({
      ...baseView,
      models: baseView.models.map((item) =>
        item.model.pi_model === "localmodels-library/qwen3-coder-30b"
          ? {
              ...item,
              model: {
                ...item.model,
                pi_model: directPiModel,
                state: "idle" as const,
              },
            }
          : item,
      ),
    }));
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models",
      localModelsHandler,
    );

    render(
      <MemoryRouter>
        <QueryClientProvider
          client={
            new QueryClient({
              defaultOptions: { queries: { retry: false } },
            })
          }
        >
          <DirectAgentModelSwitch
            client={runtime.client}
            currentActorId="actor-jenny"
            registration={piAgent}
            tenantId="tenant-northstar"
          />
        </QueryClientProvider>
      </MemoryRouter>,
    );

    const trigger = await screen.findByRole("button", {
      name: "Qwen3 Coder 30B",
    });
    await waitFor(() =>
      expect(
        trigger.querySelector('[data-local-model-status="idle"]'),
      ).not.toBeNull(),
    );
    expect(localModelsHandler).toHaveBeenCalledTimes(1);
    expect(trigger).toHaveAttribute("title", "Standby");
  });

  it("matches legacy localmodels-library/ Agent selectors against direct-Pi snapshots", async () => {
    const directPiModel = "localmodels-lib-qwen3-coder-30b/Qwen3-Coder-30B";
    const legacyPiModel = `localmodels-library/${directPiModel}`;
    const piAgent: TeamHubTenantAgent = {
      ...localAgent(),
      runtime: {
        model: legacyPiModel,
        placement: {
          computer_id: "computer-1",
          runtime_type: "pi",
          type: "local",
          workspace_grant_id: "grant-1",
        },
      },
    };
    const runtime = createTestTeamHubRuntime();
    runtime.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [
        {
          computer_id: "computer-1",
          display_name: "Computer",
          runtimes: [
            {
              models: [{ id: directPiModel, label: "Qwen3 Coder 30B" }],
              status: "ready",
              type: "pi",
            },
          ],
          status: "online",
          workspace_grants: [
            {
              grant_id: "grant-1",
              label: "Workspace",
              mode: "workspace-write",
            },
          ],
        },
      ],
    }));
    const baseView = labView();
    const localModelsHandler = vi.fn(() => ({
      ...baseView,
      models: baseView.models.map((item) =>
        item.model.pi_model === "localmodels-library/qwen3-coder-30b"
          ? {
              ...item,
              model: {
                ...item.model,
                pi_model: directPiModel,
                state: "idle" as const,
              },
            }
          : item,
      ),
    }));
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models",
      localModelsHandler,
    );

    render(
      <MemoryRouter>
        <QueryClientProvider
          client={
            new QueryClient({
              defaultOptions: { queries: { retry: false } },
            })
          }
        >
          <DirectAgentModelSwitch
            client={runtime.client}
            currentActorId="actor-jenny"
            registration={piAgent}
            tenantId="tenant-northstar"
          />
        </QueryClientProvider>
      </MemoryRouter>,
    );

    const trigger = await screen.findByRole("button", {
      name: "Qwen3 Coder 30B",
    });
    await waitFor(() =>
      expect(
        trigger.querySelector('[data-local-model-status="idle"]'),
      ).not.toBeNull(),
    );
    expect(localModelsHandler).toHaveBeenCalledTimes(1);
    expect(trigger).toHaveAttribute("title", "Standby");
  });

  it("unloads loaded model and switches Pi agent end to end, and refuses without PATCH on 409", async () => {
    const piAgent: TeamHubTenantAgent = {
      ...localAgent(),
      runtime: {
        model: "localmodels-library/loaded-20b",
        placement: {
          computer_id: "computer-1",
          runtime_type: "pi",
          type: "local",
          workspace_grant_id: "grant-1",
        },
        reasoning_effort: "medium",
      },
    };
    const runtime = createTestTeamHubRuntime();
    const order: string[] = [];
    let failLoad = true;
    const actionHandler = vi.fn(({ body }: { body: unknown }) => {
      order.push("action");
      if (failLoad) {
        return Response.json(
          {
            error: {
              code: "LOCAL_MODEL_NO_ROOM",
              details: [
                { field: "need_bytes", reason: String(gb(12)) },
                { field: "free_bytes", reason: String(gb(4)) },
                { field: "shortfall_bytes", reason: String(gb(8)) },
              ],
              message: "Not enough free memory",
              request_id: "test-local-model-no-room",
            },
          },
          { status: 409 },
        );
      }
      return {
        action: (body as { action: string }).action,
        outcome: "accepted",
      };
    });
    const patchHandler = vi.fn(({ body }: { body: unknown }) => {
      order.push("patch");
      return {
        ...piAgent,
        configuration_revision: 5,
        runtime: (body as TeamHubTenantAgentUpdateInput).runtime!,
      };
    });
    runtime.server.on(
      "POST",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models/{modelId}/actions",
      actionHandler,
    );
    runtime.server.on(
      "PATCH",
      "/v0/tenants/{tenantId}/agents/{agentId}",
      patchHandler,
    );
    runtime.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
      items: [
        {
          computer_id: "computer-1",
          display_name: "Studio Mac",
          runtimes: [
            {
              models: [
                {
                  allowed_reasoning_effort: ["none", "low", "medium", "high"],
                  default_reasoning_effort: "medium",
                  id: "localmodels-library/loaded-20b",
                  label: "Loaded 20B",
                },
                {
                  allowed_reasoning_effort: ["none", "low", "high"],
                  default_reasoning_effort: "high",
                  id: "localmodels-library/spark-x2.6-4b",
                  label: "Spark X2.6 4B",
                },
              ],
              status: "ready",
              type: "pi",
            },
          ],
          status: "online",
          workspace_grants: [
            {
              grant_id: "grant-1",
              label: "Workspace",
              mode: "workspace-write",
            },
          ],
        },
      ],
    }));
    const loaded20b = localModel({
      id: "loaded-20b:Q4_K_M",
      memory_bytes: gb(20),
      name: "Loaded 20B",
      pi_model: "localmodels-library/loaded-20b",
      pool: "gpu:0",
      state: "loaded",
    });
    const spark4b = localModel({
      id: "spark-x2.6-4b:Q8_0",
      memory_bytes: gb(12),
      name: "Spark X2.6 4B",
      pi_model: "localmodels-library/spark-x2.6-4b",
      pool: "gpu:0",
      state: "idle",
    });
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models",
      () =>
        labView({
          computer: {
            computer_id: "computer-1",
            display_name: "Studio Mac",
            status: "online",
          },
          models: [modelView(loaded20b, ["Sol"]), modelView(spark4b)],
          pools: [
            gpuPool(0, 24, [
              { gb: 20, id: loaded20b.id, name: loaded20b.name },
            ]),
          ],
          viewer_is_owner: true,
        }),
    );

    render(
      <MemoryRouter>
        <QueryClientProvider
          client={
            new QueryClient({
              defaultOptions: { queries: { retry: false } },
            })
          }
        >
          <DirectAgentModelSwitch
            client={runtime.client}
            currentActorId="actor-jenny"
            registration={piAgent}
            tenantId="tenant-northstar"
          />
        </QueryClientProvider>
      </MemoryRouter>,
    );

    fireEvent.click(
      await screen.findByRole("button", { name: "Loaded 20B Medium" }),
    );
    expect(
      await screen.findByRole("dialog", { name: "Runtime settings" }),
    ).toBeVisible();
    await waitFor(() =>
      expect(
        screen.getByRole("combobox", { name: "Agent model" }),
      ).toHaveTextContent(/Loaded 20B.*Loaded/),
    );
    fireEvent.click(screen.getByRole("combobox", { name: "Agent model" }));
    fireEvent.click(
      await screen.findByRole("option", { name: /Spark X2\.6 4B.*Standby/ }),
    );

    // First attempt is refused with 409: dialog stays open and PATCH is never called.
    fireEvent.click(screen.getByRole("button", { name: "Unload & switch" }));
    expect(
      await screen.findByText(
        "Needs 8 GB more free memory (4 GB free, 12 GB minimum required).",
      ),
    ).toBeVisible();
    expect(patchHandler).not.toHaveBeenCalled();

    // Retry succeeds: action runs before PATCH with unload_first and closes dialog.
    failLoad = false;
    fireEvent.click(screen.getByRole("button", { name: "Unload & switch" }));
    await waitFor(() => expect(patchHandler).toHaveBeenCalledTimes(1));
    expect(actionHandler).toHaveBeenLastCalledWith(
      expect.objectContaining({
        body: {
          action: "load",
          unload_first: ["loaded-20b:Q4_K_M"],
        },
        params: {
          computerId: "computer-1",
          modelId: "spark-x2.6-4b:Q8_0",
          tenantId: "tenant-northstar",
        },
      }),
    );
    expect(patchHandler).toHaveBeenCalledWith(
      expect.objectContaining({
        body: expect.objectContaining({
          runtime: expect.objectContaining({
            model: "localmodels-library/spark-x2.6-4b",
            reasoning_effort: "high",
          }),
        }),
      }),
    );
    expect(order).toEqual(["action", "action", "patch"]);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });
});

function renderSwitch({
  busy = false,
  currentActorId = "actor-jenny",
  registration = localAgent(),
  updateTenantAgent = vi.fn(),
}: {
  busy?: boolean;
  currentActorId?: string;
  registration?: TeamHubTenantAgent;
  updateTenantAgent?: TestRouteHandler;
}) {
  const runtime = createTestTeamHubRuntime();
  runtime.server.on(
    "PATCH",
    "/v0/tenants/{tenantId}/agents/{agentId}",
    updateTenantAgent,
  );
  runtime.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
    items: [
      {
        computer_id: "computer-1",
        display_name: "Computer",
        status: "online",
        runtimes: [{ type: "codex", status: "ready", models: runtimeModels }],
        workspace_grants: [
          {
            grant_id: "grant-1",
            label: "Workspace",
            mode: "workspace-write",
          },
        ],
      },
    ],
  }));
  render(
    <MemoryRouter>
      <QueryClientProvider
        client={
          new QueryClient({
            defaultOptions: { queries: { retry: false } },
          })
        }
      >
        <DirectAgentModelSwitch
          busy={busy}
          client={runtime.client}
          currentActorId={currentActorId}
          registration={registration}
          tenantId="tenant-northstar"
        />
      </QueryClientProvider>
    </MemoryRouter>,
  );
}

function localAgent(): TeamHubTenantAgent {
  const timestamp = "2026-09-22T08:00:00Z";
  return {
    actor: {
      created_at: timestamp,
      display_name: "Sol",
      handle: "@sol",
      id: "actor-sol",
      kind: "agent",
      tenant_id: "tenant-northstar",
    },
    agent_management_id: "agent-sol",
    agent_type: "general",
    configuration_revision: 4,
    created_at: timestamp,
    created_by: {
      display_name: "Jenny",
      id: "actor-jenny",
      kind: "human",
      tenant_id: "tenant-northstar",
    },
    description: "",
    instructions: "",
    runtime: {
      model: "gpt-5.4",
      placement: {
        type: "local",
        computer_id: "computer-1",
        workspace_grant_id: "grant-1",
        runtime_type: "codex",
      },
      reasoning_effort: "medium",
    },
    skill_bindings: [],
    updated_at: timestamp,
    visibility_scope: "sponsor",
  };
}
