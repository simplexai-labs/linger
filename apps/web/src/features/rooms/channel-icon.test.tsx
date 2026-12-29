import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { expect, it, vi } from "vitest";

import {
  TeamHubRuntimeProvider,
  type TeamHubRuntime,
} from "@/features/teamhub/teamhub-runtime";

import { ChannelBrandIcon } from "./channel-icon";

it("shows the icon that a channel plugin ships, or a generic one", async () => {
  const listTenantLocalComputers = vi.fn(async () => ({
    items: [
      { local_plugins: undefined },
      {
        local_plugins: [
          { id: "plain" },
          { id: "demo", icon_svg: "<svg><title>demo</title></svg>" },
        ],
      },
    ],
  }));
  const runtime = {
    client: { listTenantLocalComputers },
  } as unknown as TeamHubRuntime;
  const { container } = render(
    <MemoryRouter initialEntries={["/t/tenant-a/rooms"]}>
      <QueryClientProvider client={new QueryClient()}>
        <TeamHubRuntimeProvider runtime={runtime}>
          <Routes>
            <Route
              path="/t/:tenantId/rooms"
              element={
                <>
                  <ChannelBrandIcon channel="plugin.demo.chat" />
                  <ChannelBrandIcon channel="plugin.plain.chat" />
                </>
              }
            />
          </Routes>
        </TeamHubRuntimeProvider>
      </QueryClientProvider>
    </MemoryRouter>,
  );

  await waitFor(() =>
    expect(container.querySelector("img")?.src).toContain("demo"),
  );
  expect(container.querySelectorAll("img")).toHaveLength(1);
  expect(container.querySelectorAll("span[aria-hidden=true]")).toHaveLength(1);
  expect(listTenantLocalComputers).toHaveBeenCalledOnce();
});
