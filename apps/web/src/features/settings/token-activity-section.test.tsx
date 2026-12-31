import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { createTestTeamHubRuntime } from "@/test/teamhub-test-runtime";
import { teamHubErrorResponse } from "@/test/teamhub-test-server";

import { TokenActivitySection } from "./token-activity-section";

const path = "/v0/tenants/{tenantId}/token-usage";

beforeEach(() => {
  vi.useFakeTimers({ now: new Date(2026, 11, 29, 12), toFake: ["Date"] });
});
afterEach(() => vi.useRealTimers());

function renderSection(
  runtime = createTestTeamHubRuntime(),
  queries = new QueryClient(),
) {
  return render(
    <QueryClientProvider client={queries}>
      <TeamHubRuntimeProvider runtime={runtime}>
        <TokenActivitySection tenantId="tenant-northstar" />
      </TeamHubRuntimeProvider>
    </QueryClientProvider>,
  );
}

describe("TokenActivitySection", () => {
  it("shows the past year by day, by week and as a running total", async () => {
    const runtime = createTestTeamHubRuntime();
    runtime.server.on("GET", path, () => ({
      days: [
        { date: "2024-01-01", tokens: 5_000_000 },
        { date: "2026-12-28", tokens: 1_000_000 },
        { date: "2026-12-29", tokens: 1_500_000 },
      ],
    }));
    const { container } = renderSection(runtime);

    expect(
      await screen.findByRole("img", { name: "2.5M tokens in the past year" }),
    ).toBeVisible();
    expect(container.querySelectorAll("[data-tip]")).toHaveLength(52 * 7 + 3);
    fireEvent.pointerOver(
      container.querySelector('[data-tip^="Dec 29, 2026"]')!,
    );
    expect(screen.getByText("Dec 29, 2026: 1.5M tokens")).toBeVisible();

    fireEvent.click(screen.getByRole("tab", { name: "Weekly" }));
    expect(container.querySelectorAll("[data-tip]")).toHaveLength(53);
    expect(
      container.querySelector('[data-tip="Week of Dec 27, 2026: 2.5M tokens"]'),
    ).not.toBeNull();

    fireEvent.click(screen.getByRole("tab", { name: "Cumulative" }));
    expect(
      screen.getByRole("img", { name: "7.5M tokens in total" }),
    ).toBeVisible();
  });

  it("stays away on a TeamHub without the route and says when reading fails", async () => {
    const older = createTestTeamHubRuntime();
    older.server.on("GET", path, () => teamHubErrorResponse(404, "NOT_FOUND"));
    const { container, unmount } = renderSection(older);
    await waitFor(() => expect(container).toBeEmptyDOMElement());
    unmount();

    const failing = createTestTeamHubRuntime();
    failing.server.on("GET", path, () => teamHubErrorResponse(500, "INTERNAL"));
    renderSection(failing);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Token activity is unavailable right now.",
    );
  });

  it("keeps the chart when a later refresh fails", async () => {
    const runtime = createTestTeamHubRuntime();
    runtime.server.on("GET", path, () => ({
      days: [{ date: "2026-12-29", tokens: 1 }],
    }));
    const queries = new QueryClient();
    renderSection(runtime, queries);
    const name = "1 token in the past year";
    await screen.findByRole("img", { name });
    expect(screen.getByRole("listitem")).toHaveTextContent(
      "Week of Dec 27, 2026: 1 token",
    );

    runtime.server.on("GET", path, () => teamHubErrorResponse(500, "INTERNAL"));
    await queries.refetchQueries();
    expect(queries.getQueryCache().getAll()[0]?.state.status).toBe("error");
    expect(screen.getByRole("img", { name })).toBeVisible();
    expect(screen.queryByRole("alert")).toBeNull();
  });
});
