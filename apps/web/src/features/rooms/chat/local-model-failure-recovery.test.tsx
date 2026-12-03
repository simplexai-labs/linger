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

import {
  gb,
  gpuPool,
  labView,
  localModel,
  modelView,
} from "@/features/local-models/local-models-test-support";
import type {
  TeamHubRunStatus,
  TeamHubRuntimePresentationEventRecord,
  TeamHubTenantAgent,
  TeamHubTenantAgentUpdateInput,
} from "@/features/teamhub/teamhub-types";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";

import {
  AgentStreamingStatusDock,
  AgentTerminalRunNotices,
} from "./message-timeline";

const timestamp = "2026-12-01T04:00:00Z";

function piAgent(): TeamHubTenantAgent {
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
      model: "localmodels-library/spark-x2.6-4b",
      placement: {
        computer_id: "computer-1",
        runtime_type: "pi",
        type: "local",
        workspace_grant_id: "grant-1",
      },
      reasoning_effort: "high",
    },
    skill_bindings: [],
    updated_at: timestamp,
    visibility_scope: "sponsor",
  };
}

function runStatus(
  overrides: Partial<TeamHubRunStatus> = {},
): TeamHubRunStatus {
  return {
    agent: {
      display_name: "Sol",
      id: "actor-sol",
      kind: "agent",
    },
    created_at: timestamp,
    id: "run-status-1",
    replied: false,
    revision: 1,
    room_id: "room-1",
    run_id: "run-1",
    status: "aborted",
    updated_at: timestamp,
    visibility_kind: "foreground",
    ...overrides,
  };
}

function failedEvents(
  code: "local_model_no_room" | "local_model_unavailable",
): Readonly<Record<string, readonly TeamHubRuntimePresentationEventRecord[]>> {
  return {
    "run-status-1": [
      {
        event: {
          failure: {
            code,
            detail:
              "local model spark-x2.6-4b:Q8_0 could not be loaded on this Computer (LOAD_NO_ROOM)",
            runtime_type: "pi",
          },
          outcome: "failed",
          status: "stopped",
          type: "status.changed",
        },
        event_ordinal: "1",
        segment_id: "segment-1",
      },
    ],
  };
}

function tightLocalModelsView(options?: {
  status?: "online" | "offline";
  viewerIsOwner?: boolean;
}) {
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
  return labView({
    computer: {
      computer_id: "computer-1",
      display_name: "Studio Mac",
      status: options?.status ?? "online",
    },
    models: [modelView(loaded20b, ["Reviewer"]), modelView(spark4b, ["Sol"])],
    pools: [
      gpuPool(0, 24, [{ gb: 20, id: loaded20b.id, name: loaded20b.name }]),
    ],
    viewer_is_owner: options?.viewerIsOwner ?? true,
  });
}

describe("In-chat local model loading progress and failure recovery", () => {
  it("renders Loading local model live in the status dock and transitions once the Run thinks", () => {
    vi.useFakeTimers();
    try {
      const activeRun = runStatus({
        status: "active",
        visibility_kind: "starting",
      });
      const loadingEvent: TeamHubRuntimePresentationEventRecord = {
        event: {
          stage: "loading_local_model",
          status: "queued",
          type: "status.changed",
        },
        event_ordinal: "1",
        segment_id: "segment-1",
      };
      const thinkingEvent: TeamHubRuntimePresentationEventRecord = {
        event: {
          status: "thinking",
          type: "status.changed",
        },
        event_ordinal: "2",
        segment_id: "segment-1",
      };
      const { rerender } = render(
        <QueryClientProvider client={new QueryClient()}>
          <AgentStreamingStatusDock
            runStatuses={[activeRun]}
            runtimePresentationEventsByRunStatusId={{
              "run-status-1": [loadingEvent],
            }}
          />
        </QueryClientProvider>,
      );
      expect(screen.getByText("Loading local model…")).toBeVisible();

      rerender(
        <QueryClientProvider client={new QueryClient()}>
          <AgentStreamingStatusDock
            runStatuses={[
              { ...activeRun, revision: 2, visibility_kind: "foreground" },
            ]}
            runtimePresentationEventsByRunStatusId={{
              "run-status-1": [loadingEvent, thinkingEvent],
            }}
          />
        </QueryClientProvider>,
      );
      act(() => {
        vi.advanceTimersByTime(1_600);
      });
      expect(screen.getByText("Thinking")).toBeVisible();
    } finally {
      vi.useRealTimers();
    }
  });

  it("gives the online owner Make room and Settings › Models recovery on local_model_no_room and completes unload-and-save inline", async () => {
    const runtime = createTestTeamHubRuntime();
    const agent = piAgent();
    const order: string[] = [];
    const actionHandler = vi.fn(({ body }: { body: unknown }) => {
      order.push("action");
      return {
        action: (body as { action: string }).action,
        outcome: "accepted",
      };
    });
    const patchHandler = vi.fn(({ body }: { body: unknown }) => {
      order.push("patch");
      return {
        ...agent,
        configuration_revision: 5,
        runtime: (body as TeamHubTenantAgentUpdateInput).runtime!,
      };
    });
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models",
      () => tightLocalModelsView(),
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

    render(
      <MemoryRouter>
        <QueryClientProvider
          client={
            new QueryClient({
              defaultOptions: { queries: { retry: false } },
            })
          }
        >
          <AgentTerminalRunNotices
            localModelRecovery={{
              agents: [agent],
              client: runtime.client,
              currentActorId: "actor-jenny",
              tenantId: "tenant-northstar",
            }}
            runStatuses={[runStatus()]}
            runtimePresentationEventsByRunStatusId={failedEvents(
              "local_model_no_room",
            )}
          />
        </QueryClientProvider>
      </MemoryRouter>,
    );

    expect(screen.getByRole("alert")).toHaveTextContent(
      "Sol: Couldn't finish. Not enough memory to load its local model.",
    );
    const modelsLink = await screen.findByRole("link", {
      name: "Open Settings › Models for Sol",
    });
    expect(modelsLink).toHaveAttribute(
      "href",
      "/t/tenant-northstar/settings/models?computer=computer-1",
    );
    const makeRoomButton = screen.getByRole("button", {
      name: "Make room for Sol's local model",
    });
    fireEvent.click(makeRoomButton);

    expect(
      await screen.findByRole("dialog", { name: "Runtime settings" }),
    ).toBeVisible();
    expect(
      await screen.findByText(
        "Spark X2.6 4B needs 12 GB on GPU 0; 4 GB is free.",
      ),
    ).toBeVisible();
    expect(
      screen.getByText(
        "Reviewer will move to standby and load on next message once memory is free.",
      ),
    ).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: "Unload & switch" }));
    await waitFor(() => expect(patchHandler).toHaveBeenCalledTimes(1));
    expect(actionHandler).toHaveBeenCalledWith(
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
    expect(order).toEqual(["action", "patch"]);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("offers Settings › Models without Make room for legacy local_model_unavailable failures", async () => {
    const runtime = createTestTeamHubRuntime();
    runtime.server.on(
      "GET",
      "/v0/tenants/{tenantId}/local-computers/{computerId}/local-models",
      () => tightLocalModelsView(),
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
          <AgentTerminalRunNotices
            localModelRecovery={{
              agents: [piAgent()],
              client: runtime.client,
              currentActorId: "actor-jenny",
              tenantId: "tenant-northstar",
            }}
            runStatuses={[runStatus()]}
            runtimePresentationEventsByRunStatusId={failedEvents(
              "local_model_unavailable",
            )}
          />
        </QueryClientProvider>
      </MemoryRouter>,
    );

    expect(
      await screen.findByRole("link", {
        name: "Open Settings › Models for Sol",
      }),
    ).toHaveAttribute(
      "href",
      "/t/tenant-northstar/settings/models?computer=computer-1",
    );
    expect(
      screen.queryByRole("button", { name: /Make room/ }),
    ).not.toBeInTheDocument();
  });

  it("hides recovery controls and skips local-models requests for a non-owner viewer", () => {
    const runtime = createTestTeamHubRuntime();
    const localModelsHandler = vi.fn(() => tightLocalModelsView());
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
          <AgentTerminalRunNotices
            localModelRecovery={{
              agents: [piAgent()],
              client: runtime.client,
              currentActorId: "actor-someone-else",
              tenantId: "tenant-northstar",
            }}
            runStatuses={[runStatus()]}
            runtimePresentationEventsByRunStatusId={failedEvents(
              "local_model_no_room",
            )}
          />
        </QueryClientProvider>
      </MemoryRouter>,
    );

    expect(screen.getByRole("alert")).toHaveTextContent(
      "Sol: Couldn't finish. Not enough memory to load its local model.",
    );
    expect(screen.queryByRole("button", { name: /Make room/ })).toBeNull();
    expect(
      screen.queryByRole("link", { name: /Settings › Models/ }),
    ).toBeNull();
    expect(localModelsHandler).not.toHaveBeenCalled();
  });

  it.each([
    {
      name: "TeamHub marks viewer_is_owner false",
      view: tightLocalModelsView({ status: "online", viewerIsOwner: false }),
    },
    {
      name: "the computer is offline",
      view: tightLocalModelsView({ status: "offline", viewerIsOwner: true }),
    },
  ])("hides recovery controls when $name", async ({ view }) => {
    const runtime = createTestTeamHubRuntime();
    const localModelsHandler = vi.fn(() => view);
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
          <AgentTerminalRunNotices
            localModelRecovery={{
              agents: [piAgent()],
              client: runtime.client,
              currentActorId: "actor-jenny",
              tenantId: "tenant-northstar",
            }}
            runStatuses={[runStatus()]}
            runtimePresentationEventsByRunStatusId={failedEvents(
              "local_model_no_room",
            )}
          />
        </QueryClientProvider>
      </MemoryRouter>,
    );

    await waitFor(() => expect(localModelsHandler).toHaveBeenCalled());
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Sol: Couldn't finish. Not enough memory to load its local model.",
    );
    expect(screen.queryByRole("button", { name: /Make room/ })).toBeNull();
    expect(
      screen.queryByRole("link", { name: /Settings › Models/ }),
    ).toBeNull();
  });

  it("opens Make room cleanly for a legacy Agent selector on a direct-Pi Computer", async () => {
    const directLoaded = "localmodels-lib-loaded-20b/Loaded-20B";
    const directSpark = "localmodels-lib-spark-x2-6-4b/Spark-X2.6-4B";
    const legacySpark = `localmodels-library/${directSpark}`;
    const agent: TeamHubTenantAgent = {
      ...piAgent(),
      runtime: {
        ...piAgent().runtime,
        model: legacySpark,
      },
    };
    const loaded20b = localModel({
      id: "loaded-20b:Q4_K_M",
      memory_bytes: gb(20),
      name: "Loaded 20B",
      pi_model: directLoaded,
      pool: "gpu:0",
      state: "loaded",
    });
    const spark4b = localModel({
      id: "spark-x2.6-4b:Q8_0",
      memory_bytes: gb(12),
      name: "Spark X2.6 4B",
      pi_model: directSpark,
      pool: "gpu:0",
      state: "idle",
    });
    const runtime = createTestTeamHubRuntime();
    const actionHandler = vi.fn(({ body }: { body: unknown }) => ({
      action: (body as { action: string }).action,
      outcome: "accepted",
    }));
    const patchHandler = vi.fn(({ body }: { body: unknown }) => ({
      ...agent,
      configuration_revision: 5,
      runtime: (body as TeamHubTenantAgentUpdateInput).runtime!,
    }));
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
          models: [
            modelView(loaded20b, ["Reviewer"]),
            modelView(spark4b, ["Sol"]),
          ],
          pools: [
            gpuPool(0, 24, [
              { gb: 20, id: loaded20b.id, name: loaded20b.name },
            ]),
          ],
          viewer_is_owner: true,
        }),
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
                  id: directLoaded,
                  label: "Loaded 20B",
                },
                {
                  allowed_reasoning_effort: ["none", "low", "high"],
                  default_reasoning_effort: "high",
                  id: directSpark,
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

    render(
      <MemoryRouter>
        <QueryClientProvider
          client={
            new QueryClient({
              defaultOptions: { queries: { retry: false } },
            })
          }
        >
          <AgentTerminalRunNotices
            localModelRecovery={{
              agents: [agent],
              client: runtime.client,
              currentActorId: "actor-jenny",
              tenantId: "tenant-northstar",
            }}
            runStatuses={[runStatus()]}
            runtimePresentationEventsByRunStatusId={failedEvents(
              "local_model_no_room",
            )}
          />
        </QueryClientProvider>
      </MemoryRouter>,
    );

    fireEvent.click(
      await screen.findByRole("button", {
        name: "Make room for Sol's local model",
      }),
    );
    expect(
      await screen.findByRole("dialog", { name: "Runtime settings" }),
    ).toBeVisible();
    const unloadSwitch = await screen.findByRole("button", {
      name: "Unload & switch",
    });
    expect(unloadSwitch).toBeEnabled();
    fireEvent.click(unloadSwitch);

    await waitFor(() => expect(actionHandler).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(patchHandler).toHaveBeenCalledWith(
        expect.objectContaining({
          body: expect.objectContaining({
            runtime: expect.objectContaining({
              model: directSpark,
            }),
          }),
        }),
      ),
    );
  });
});
