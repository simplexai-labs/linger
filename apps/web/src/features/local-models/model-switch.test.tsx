import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, expect, it } from "vitest";

import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";
import { teamHubErrorResponse } from "@/test/teamhub-test-server";

import { ModelSwitch } from "./model-switch";

afterEach(cleanup);

it("freezes reviewed revisions, protects unselected followers and retries only failed items", async () => {
  const runtime = createTestTeamHubRuntime();
  const computer = runtime.seed.localComputers[0]!;
  computer.status = "offline";
  computer.runtimes.push(
    {
      type: "pi",
      status: "authentication_required",
      models: [{ id: "byok", label: "BYOK Model" }],
    },
    {
      type: "claude",
      status: "not_installed",
      models: [{ id: "claude-default", label: "Claude default" }],
    },
  );
  const [first, other, me] = runtime.seed.tenantAgents;
  other!.runtime.model = "independent";
  const target = {
    runtime_type: "codex",
    runtime_model: "openai/gpt-5.4",
    reasoning_effort: "high",
  };
  const items = [first!, me!].map((a, i) => ({
    agent_id: a.actor.id,
    name: a.actor.display_name,
    before: { ...target, reasoning_effort: "low" },
    target,
    status: i ? "ready" : "busy",
    reason: i ? "eligible" : "active_work",
    expected_configuration_revision: i + 7,
    retryable: !i,
  }));
  const path = "/v0/tenants/{tenantId}/agents/batch-model-switch";
  const requests: unknown[] = [];
  let preview;
  runtime.server
    .on("POST", `${path}/preview`, ({ body }) => {
      preview = body;
      return {
        target,
        items,
        unselected_followers: [
          { agent_id: other!.actor.id, name: "Unselected writer" },
        ],
      };
    })
    .on("POST", `${path}/apply`, ({ body }) => {
      requests.push(body);
      if (requests.length === 1)
        return teamHubErrorResponse(503, "SERVICE_UNAVAILABLE");
      const retry = requests.length === 3;
      return {
        batch_id: (body as { batch_id: string }).batch_id,
        target,
        items: (retry ? items.slice(0, 1) : items).map((item) =>
          item.retryable && !retry
            ? item
            : {
                ...item,
                status: "applied",
                reason: "updated",
                retryable: false,
                after: target,
              },
        ),
      };
    });
  render(
    <QueryClientProvider client={new QueryClient()}>
      <TeamHubRuntimeProvider runtime={runtime}>
        <ModelSwitch computer={computer} tenantId="tenant-northstar" />
      </TeamHubRuntimeProvider>
    </QueryClientProvider>,
  );
  const click = async (name: string) =>
    fireEvent.click(await screen.findByRole("button", { name }));
  await click("Switch agent models");
  await screen.findAllByRole("checkbox");
  const select = async (name: string) =>
    fireEvent.click(await screen.findByRole("combobox", { name }));
  await select("Current model");
  fireEvent.click(
    await screen.findByRole("option", { name: "openai/gpt-5.4" }),
  );
  expect(screen.getAllByRole("checkbox")).toHaveLength(2);
  await click("Select all");
  await select("New model");
  const ready = await screen.findByRole("option", { name: /GPT-5.4/u });
  expect(screen.getAllByRole("option")).toEqual([ready]);
  fireEvent.click(ready);
  await select("Reasoning effort");
  fireEvent.click(await screen.findByRole("option", { name: "high" }));
  await click("Preview changes");
  await screen.findByText("Unselected writer");
  expect(preview).toEqual({ target, agent_ids: items.map((i) => i.agent_id) });
  expect(requests).toHaveLength(0);
  await click("Apply changes");
  await screen.findByRole("alert");
  await click("Apply changes");
  await screen.findByText("Updated");
  expect(requests[0]).toEqual(requests[1]);
  const batch = (requests[0] as { batch_id: string }).batch_id;
  expect(requests[0]).toEqual({
    batch_id: batch,
    target,
    items: items.map(({ agent_id, expected_configuration_revision }) => ({
      agent_id,
      expected_configuration_revision,
    })),
  });
  await click("Retry failed items");
  await waitFor(() => expect(screen.getAllByText("Updated")).toHaveLength(2));
  expect(requests[2]).toEqual({
    batch_id: expect.not.stringMatching(batch),
    retry_batch_id: batch,
  });
  expect(screen.queryByText("Retry failed items")).toBeNull();
});
