import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { describe, expect, it } from "vitest";

import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";

import { AgentProfileContent } from "./actor-profile";

async function renderAgentProfile(agentName: string) {
  const runtime = createTestTeamHubRuntime();
  const actor = runtime.seed.actors.find(
    (candidate) => candidate.display_name === agentName,
  )!;
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const rendered = render(
    <QueryClientProvider client={queryClient}>
      <TeamHubRuntimeProvider runtime={runtime}>
        <MemoryRouter>
          <AgentProfileContent
            actor={actor}
            roomId="room-dm-codex"
            tenantId="tenant-northstar"
          />
        </MemoryRouter>
      </TeamHubRuntimeProvider>
    </QueryClientProvider>,
  );
  await screen.findByRole("tab", { name: "Details" });
  await waitFor(() => expect(queryClient.isFetching()).toBe(0));
  return rendered;
}

describe("Agent Profile history clearing", () => {
  it("offers history clearing for the Direct Room peer", async () => {
    await renderAgentProfile("Codex");

    expect(
      await screen.findByRole("button", { name: "Clear chat history" }),
    ).toBeVisible();
  });

  it("does not offer history clearing for another Agent in the Direct Room", async () => {
    await renderAgentProfile("Lev8 GTM");

    expect(
      screen.queryByRole("button", { name: "Clear chat history" }),
    ).not.toBeInTheDocument();
  });

  it("keeps bottom padding when no profile actions apply", async () => {
    const { container } = await renderAgentProfile("Lev8 GTM");
    (await screen.findByRole("tab", { name: "Details" })).click();

    expect(container.querySelector(".agent-settings-column")).toHaveClass(
      "pb-6",
    );
  });
});
