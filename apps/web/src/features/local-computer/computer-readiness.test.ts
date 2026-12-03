import { describe, expect, it } from "vitest";

import type {
  TeamHubLocalComputerPage,
  TeamHubTenantAgent,
} from "@/features/teamhub/teamhub-types";

import {
  appSupported,
  computerReadiness,
  preferredComputerRuntime,
} from "./computer-readiness";

type LocalComputer = TeamHubLocalComputerPage["items"][number];

function computer(
  runtimes: LocalComputer["runtimes"],
  overrides: Partial<LocalComputer> = {},
): LocalComputer {
  return {
    active_operations: 0,
    computer_id: "computer-a",
    display_name: "Computer A",
    runtimes,
    status: "online",
    upgrade_required: false,
    workspace_grants: [],
    ...overrides,
  };
}

describe("computerReadiness", () => {
  it("is ready as soon as one AI app is, whatever the others report", () => {
    expect(
      computerReadiness(
        computer([
          { models: [], status: "authentication_required", type: "claude" },
          { models: [], status: "ready", type: "codex" },
          { models: [], status: "not_installed", type: "pi" },
        ]),
        "online",
      ),
    ).toEqual({ app: "codex", kind: "ready" });
  });

  it("asks to sign in before suggesting a new app", () => {
    expect(
      computerReadiness(
        computer([
          { models: [], status: "not_installed", type: "claude" },
          { models: [], status: "authentication_required", type: "pi" },
        ]),
        "online",
      ),
    ).toEqual({ app: "pi", kind: "signIn" });
    expect(computerReadiness(computer([]), "online")).toEqual({
      app: "claude",
      kind: "setUp",
    });
  });

  it("points at an installed app that is outdated or unchecked before suggesting a new one", () => {
    expect(
      computerReadiness(
        computer([
          { models: [], status: "unknown", type: "claude" },
          { models: [], status: "incompatible", type: "codex" },
        ]),
        "online",
      ),
    ).toEqual({ app: "codex", kind: "updateApp" });
    expect(
      computerReadiness(
        computer([
          { models: [], status: "unknown", type: "claude" },
          { models: [], status: "error", type: "pi" },
        ]),
        "online",
      ),
    ).toEqual({ app: "pi", kind: "check" });
    expect(
      computerReadiness(
        computer([{ models: [], status: "unknown", type: "codex" }]),
        "online",
      ),
    ).toEqual({ app: "codex", kind: "check" });
  });

  it("puts a required update ahead of being offline, and reconnecting ahead of both", () => {
    const outdated = computer([], {
      status: "offline",
      upgrade_required: true,
    });
    expect(computerReadiness(outdated, "offline")).toEqual({ kind: "update" });
    expect(computerReadiness(outdated, "reconnecting")).toEqual({
      kind: "reconnecting",
    });
    expect(
      computerReadiness(computer([], { status: "offline" }), "offline"),
    ).toEqual({ kind: "offline" });
  });

  it("prefers the Computer's active model-source runtime when multiple AI apps are ready", () => {
    const multiReady = computer([
      { models: [], status: "ready", type: "claude" },
      { models: [], status: "ready", type: "codex" },
      { models: [], status: "ready", type: "pi" },
    ]);
    expect(computerReadiness(multiReady, "online")).toEqual({
      app: "claude",
      kind: "ready",
    });
    expect(computerReadiness(multiReady, "online", "pi")).toEqual({
      app: "pi",
      kind: "ready",
    });
    expect(
      computerReadiness(
        computer([
          { models: [], status: "ready", type: "claude" },
          { models: [], status: "not_installed", type: "pi" },
        ]),
        "online",
        "pi",
      ),
    ).toEqual({ app: "claude", kind: "ready" });
  });

  it("resolves preferredComputerRuntime from model-source first, then Another Me and local Agents", () => {
    const agent = (
      runtimeType:
        | "claude"
        | "codex"
        | "pi"
        | "antigravity"
        | "dsh"
        | "zcode"
        | "stepcode",
      agentType: "anotherme" | "general" = "general",
    ) =>
      ({
        agent_type: agentType,
        runtime: {
          model: "localmodels-byok",
          placement: {
            computer_id: "computer-a",
            runtime_type: runtimeType,
            type: "local",
            workspace_grant_id: "grant-1",
          },
        },
      }) as TeamHubTenantAgent;

    expect(
      preferredComputerRuntime([agent("claude"), agent("claude")], "pi"),
    ).toBe("pi");
    expect(
      preferredComputerRuntime([agent("claude"), agent("pi", "anotherme")]),
    ).toBe("pi");
    expect(
      preferredComputerRuntime([agent("claude"), agent("pi"), agent("pi")]),
    ).toBe("pi");
    expect(preferredComputerRuntime([agent("dsh", "anotherme")])).toBe("dsh");
    expect(preferredComputerRuntime([agent("zcode", "anotherme")])).toBe(
      "zcode",
    );
    expect(preferredComputerRuntime([agent("stepcode", "anotherme")])).toBe(
      "stepcode",
    );
    expect(preferredComputerRuntime([])).toBeUndefined();
  });

  it("offers DSH only on Computer 0.72.0 or a build that already reports it", () => {
    expect(
      appSupported(computer([], { daemon_version: "0.71.0" }), "dsh"),
    ).toBe(false);
    expect(
      appSupported(computer([], { daemon_version: "0.72.0" }), "dsh"),
    ).toBe(true);
    expect(
      appSupported(
        computer([{ models: [], status: "ready", type: "dsh" }], {
          daemon_version: "0.71.0",
        }),
        "dsh",
      ),
    ).toBe(true);
    expect(appSupported(computer([]), "dsh")).toBe(true);
  });

  it("offers ZCode only on Computer 0.73.0 or a build that already reports it", () => {
    expect(
      appSupported(computer([], { daemon_version: "0.72.0" }), "zcode"),
    ).toBe(false);
    expect(
      appSupported(computer([], { daemon_version: "0.73.0" }), "zcode"),
    ).toBe(true);
    expect(
      appSupported(
        computer([{ models: [], status: "ready", type: "zcode" }], {
          daemon_version: "0.72.0",
        }),
        "zcode",
      ),
    ).toBe(true);
    expect(appSupported(computer([]), "zcode")).toBe(true);
  });

  it("offers Stepcode only on Computer 0.74.0 or a build that already reports it", () => {
    expect(
      appSupported(computer([], { daemon_version: "0.73.0" }), "stepcode"),
    ).toBe(false);
    expect(
      appSupported(computer([], { daemon_version: "0.74.0" }), "stepcode"),
    ).toBe(true);
    expect(
      appSupported(
        computer([{ models: [], status: "ready", type: "stepcode" }], {
          daemon_version: "0.73.0",
        }),
        "stepcode",
      ),
    ).toBe(true);
    expect(appSupported(computer([]), "stepcode")).toBe(true);
  });

  it("offers Antigravity only on a Computer whose Linger can run it", () => {
    const old = computer([], { daemon_version: "0.52.0" });
    expect(appSupported(old, "antigravity")).toBe(false);
    expect(appSupported(old, "codex")).toBe(true);
    expect(
      appSupported(computer([], { daemon_version: "0.56.0" }), "antigravity"),
    ).toBe(true);
    // A current Computer leaves Antigravity out until agy is installed.
    expect(
      appSupported(computer([], { daemon_version: "0.64.0" }), "antigravity"),
    ).toBe(true);
    expect(
      appSupported(
        computer([{ models: [], status: "ready", type: "antigravity" }], {
          daemon_version: "0.55.0",
        }),
        "antigravity",
      ),
    ).toBe(true);
    expect(appSupported(computer([]), "antigravity")).toBe(true);
  });
});
