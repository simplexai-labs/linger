import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { it, expect, vi } from "vitest";

import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";
import { BackgroundUsagePage } from "./background-usage-page";

it("pauses with the displayed revision, locks the native model and keeps missing totals distinct from zero", async () => {
  const runtime = createTestTeamHubRuntime();
  const wiki = {
    task_kind: "wiki",
    source: "another_me",
    effective_model: "wiki-model",
    override_supported: true,
    paused: false,
    revision: 3,
  };
  const patch = vi.fn(() => ({ ...wiki, paused: true, revision: 4 }));
  runtime.server.on("GET", "/v0/tenants/{tenantId}/background-models", () => ({
    items: [
      wiki,
      {
        ...wiki,
        task_kind: "context_compaction",
        source: "native_session_locked",
        effective_model: "",
        override_supported: false,
      },
    ],
    bindings: [],
  }));
  runtime.server.on(
    "PATCH",
    "/v0/tenants/{tenantId}/background-models/{taskKind}",
    patch,
  );
  runtime.server.on("GET", "/v0/tenants/{tenantId}/usage", () => ({
    summary: {
      attempts: 2,
      measured_tokens: 0,
      estimated_tokens: null,
      unknown_count: 1,
    },
    buckets: [],
    events: [],
  }));
  renderSettings(runtime);
  expect(
    await screen.findByLabelText("Model for Context compaction"),
  ).toBeDisabled();
  expect(
    screen.getByRole("switch", { name: "Enable Context compaction" }),
  ).toBeEnabled();
  fireEvent.click(screen.getByRole("switch", { name: "Enable Wiki refresh" }));
  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith(
      expect.objectContaining({
        body: { expected_revision: 3, paused: true },
        params: { tenantId: "tenant-northstar", taskKind: "wiki" },
      }),
    ),
  );
  fireEvent.click(screen.getByRole("tab", { name: "Token usage" }));
  expect((await screen.findByText("Measured")).parentElement).toHaveTextContent(
    "0",
  );
  expect(screen.getByText("Estimated").parentElement).toHaveTextContent("—");
  expect(screen.getByText("Unknown").parentElement).toHaveTextContent("1");
});
function renderSettings(runtime: ReturnType<typeof createTestTeamHubRuntime>) {
  render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <TeamHubRuntimeProvider runtime={runtime}>
        <MemoryRouter initialEntries={["/t/tenant-northstar"]}>
          <Routes>
            <Route path="/t/:tenantId" element={<BackgroundUsagePage />} />
          </Routes>
        </MemoryRouter>
      </TeamHubRuntimeProvider>
    </QueryClientProvider>,
  );
}

it("keeps sibling choices available when filtering shrinks the result", async () => {
  const runtime = createTestTeamHubRuntime();
  const agents = ["First", "Second"].map((name) => ({
    agent_actor_id: name,
    name,
    model: "",
  }));
  const items = ["wiki", "tracking_items"].map((task_kind) => ({
    task_kind,
    source: "another_me",
    effective_model: "",
    paused: false,
    revision: 0,
    override_supported: true,
  }));
  runtime.server.on("GET", "/v0/tenants/{tenantId}/background-models", () => ({
    items,
    bindings: agents,
  }));
  const summary = {
    attempts: 1,
    measured_tokens: 5,
    estimated_tokens: null,
    unknown_count: 0,
  };
  let first = true;
  const get = vi.fn(() => ({
    summary,
    events: [],
    buckets: [
      {
        ...summary,
        execution_class: "background",
        task_kind: "wiki",
        agent_actor_id: "First",
        day: "2026-01-01",
        provider: "openai",
        model: "first-model",
      },
      ...(first
        ? [
            {
              ...summary,
              execution_class: "foreground",
              task_kind: "chat",
              agent_actor_id: "retired",
              day: "2026-01-01",
              provider: "openai",
              model: "second-model",
            },
          ]
        : []),
    ],
  }));
  runtime.server.on("GET", "/v0/tenants/{tenantId}/usage", get);
  renderSettings(runtime);
  await screen.findByLabelText("Enable Wiki refresh");
  fireEvent.click(screen.getByRole("tab", { name: "Token usage" }));
  await screen.findAllByText("Measured");
  first = false;
  for (const [name, current, other] of [
    ["All activity", "Background", "Foreground"],
    ["All tasks", "Wiki refresh", "Tracking items"],
    ["All Agents", "First", "Second"],
    ["All models", "first-model", "second-model"],
  ] as const) {
    const select = screen.getByLabelText(name);
    const before = get.mock.calls.length;
    fireEvent.click(select);
    fireEvent.click(await screen.findByRole("option", { name: current }));
    await waitFor(() => expect(get.mock.calls.length).toBeGreaterThan(before));
    fireEvent.click(select);
    expect(await screen.findByRole("option", { name: other })).toBeVisible();
    fireEvent.click(select);
  }
});

it("only offers ready models on the target Computer and common choices for Agent memory", async () => {
  const runtime = createTestTeamHubRuntime();
  const tenant_id = "tenant-northstar";
  const agents = ["one", "two"].map((id) => ({
    actor: { id, tenant_id },
    created_by: { tenant_id },
    agent_type: id === "one" ? "anotherme" : "agent",
    runtime: { placement: { computer_id: id } },
  }));
  runtime.server.on("GET", "/v0/tenants/{tenantId}/agents", () => ({
    items: agents,
    page: { has_more: false },
  }));
  runtime.server.on("GET", "/v0/tenants/{tenantId}/background-models", () => ({
    items: ["wiki", "agent_memory"].map((task_kind) => ({
      task_kind,
      source: "another_me",
      effective_model: "",
      paused: false,
      revision: 0,
      override_supported: true,
    })),
    bindings: agents.map(({ actor }) => ({
      agent_actor_id: actor.id,
      name: actor.id,
      model: "",
    })),
  }));
  runtime.server.on("GET", "/v0/tenants/{tenantId}/local-computers", () => ({
    items: ["one", "two"].map((computer_id) => ({
      computer_id,
      status: "online",
      daemon_version: computer_id === "one" ? "dev" : "1.0.0",
      runtimes: [
        { type: "codex", status: "ready", models: [{ id: "codex-default" }] },
        {
          type: "claude",
          status: "ready",
          models: [{ id: "shared" }, { id: computer_id }],
        },
        { type: "pi", status: "error", models: [{ id: "unavailable" }] },
        { type: "acp", status: "ready", models: [{ id: "unsupported" }] },
      ],
    })),
  }));
  renderSettings(runtime);
  const wiki = await screen.findByLabelText("Model for Wiki refresh");
  await waitFor(() => expect(wiki).toBeEnabled());
  fireEvent.click(wiki);
  expect(await screen.findByRole("option", { name: "one" })).toBeVisible();
  expect(screen.getAllByRole("option")).toHaveLength(3);
  fireEvent.click(wiki);
  fireEvent.click(screen.getByLabelText("Model for Agent memory"));
  expect(await screen.findByRole("option", { name: "shared" })).toBeVisible();
  expect(screen.getAllByRole("option")).toHaveLength(2);
});
