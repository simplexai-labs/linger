import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it } from "vitest";

import type {
  TeamHubLocalComputer,
  TeamHubLocalComputerPlugin,
  TeamHubRoom,
  TeamHubTenantAgent,
} from "@/features/teamhub/teamhub-types";

import { projectDirectPeerState, RoomComposerDock } from "./room-composer-dock";

const room = {
  id: "room",
  tenant_id: "tenant",
  kind: "direct",
  direct_peer: { id: "agent", kind: "agent" },
} as unknown as TeamHubRoom;
const agent = {
  actor: { id: "agent" },
  runtime: {
    model: "demo/default",
    placement: { type: "local", computer_id: "mac", runtime_type: "acp" },
  },
} as unknown as TeamHubTenantAgent;

function project(plugin?: Partial<TeamHubLocalComputerPlugin>) {
  const computer = {
    computer_id: "mac",
    status: "online",
    local_plugins: plugin ? [{ id: "demo", enabled: true, ...plugin }] : [],
  } as unknown as TeamHubLocalComputer;
  return projectDirectPeerState(room, [agent], undefined, [computer]);
}

afterEach(cleanup);

describe("direct chat with a runtime plugin", () => {
  it("allows sending only when the Computer can start the plugin", () => {
    expect(project({ status: "ready" }).blockedPlugin).toBeUndefined();
    const blocked = [
      undefined,
      { enabled: false, status: "ready" },
      { status: "authentication_required" },
      { status: "not_installed" },
      { status: "error" },
    ] satisfies (Partial<TeamHubLocalComputerPlugin> | undefined)[];
    for (const plugin of blocked)
      expect(project(plugin).blockedPlugin).toBeDefined();
  });

  it("links an enabled plugin that needs attention without telling the owner to enable it", () => {
    render(
      <MemoryRouter>
        <RoomComposerDock
          onRetry={() => {}}
          state={project({ status: "authentication_required" })}
        />
      </MemoryRouter>,
    );
    expect(screen.getByRole("status")).toHaveTextContent(
      /runtime plugin is not ready/,
    );
    expect(screen.getByRole("status")).not.toHaveTextContent(/enable/i);
    expect(
      screen.getByRole("link", { name: "Manage plugins" }),
    ).toHaveAttribute("href", "/t/tenant/settings/plugins?computer=mac");
  });
});
