import { describe, expect, it } from "vitest";

import { composeContextFeatures } from "../../../src/agent/agent-features/compose.js";
import {
  assembleExecutionContextDeveloperInstructions,
  createContextInstructionsFeature,
  type ExecutionContextDeveloperInstructionsInput,
} from "../../../src/agent/agent-features/context-instructions/index.js";
import {
  STATIC_PREFIX_END_MARKER,
  shellDialectFromPlatform,
  type ShellDialect,
} from "../../../src/agent/prompt/index.js";
import { createToolApprovalFeature } from "../../../src/agent/agent-features/tool-approval/index.js";
import type { AgentCapability } from "../../../src/agent/executor/types.js";
import type { ExecutionContextRef } from "../../../src/agent/executor/context-ref.js";
import { makeTestFeatureContext } from "./fixtures.js";

const sponsor = { actorId: "actor:sponsor", displayName: "Test Sponsor" };
const representedHuman = {
  actorId: "actor:human",
  displayName: "Memory Owner",
  memory: {
    version: 7,
    markdown: "# Memory\n- Prefers evidence. [2026-11-01]",
  },
};

type Scene = Pick<ExecutionContextDeveloperInstructionsInput, "agentType"> &
  (
    | {
        readonly contextKind: "meta";
        readonly roomId: string;
        readonly roomKind: "direct" | "collaboration";
      }
    | { readonly contextKind: "alter_ego"; readonly taskId: string }
    | { readonly contextKind: "document" }
  );

/** TeamHub sends the app catalog with or without a Composio key. */
const catalogAppKeys = ["gmail", "google_calendar", "linear"];

const render = (scene: Scene): string => {
  const sections = assembleExecutionContextDeveloperInstructions({
    agentName: "Research Partner",
    agentActorId: "actor:agent-1",
    sponsor,
    connectedApps: true,
    connectedAppKeys: ["gmail", "google_calendar"],
    connectableAppKeys: catalogAppKeys,
    compactInstructions: false,
    ...(scene.agentType === "anotherme" ? { representedHuman } : {}),
    ...scene,
  });
  return [sections.static, sections.dynamic].filter(Boolean).join("\n\n");
};

/** The Context instructions an Agent reads, as the composed features build them. */
interface Deployment {
  readonly capabilities: readonly AgentCapability[];
  readonly connectedApps: boolean;
  readonly connectedAppKeys: readonly string[];
  readonly connectableAppKeys: readonly string[];
  /** The placed model's context window is at most 128K tokens. */
  readonly compactInstructions?: boolean;
  /** Prompt shell syntax dialect for the connected Computer OS. */
  readonly shellDialect?: ShellDialect;
}

/** `.env.example`: a permission judge and no Composio key. */
const defaultDeployment: Deployment = {
  capabilities: ["permissionReview"],
  connectedApps: false,
  connectedAppKeys: [],
  connectableAppKeys: catalogAppKeys,
};
const fullDeployment: Deployment = {
  capabilities: ["permissionReview"],
  connectedApps: true,
  connectedAppKeys: ["gmail", "google_calendar"],
  connectableAppKeys: catalogAppKeys,
};
const unconfiguredDeployment: Deployment = {
  capabilities: [],
  connectedApps: false,
  connectedAppKeys: [],
  connectableAppKeys: catalogAppKeys,
};
const compactDeployment: Deployment = {
  ...fullDeployment,
  compactInstructions: true,
};

const renderComposed = (
  scene: Scene,
  deployment: Deployment,
): string | undefined => {
  const ref: ExecutionContextRef =
    scene.contextKind === "meta"
      ? { kind: "meta", agentId: "agent-1", roomId: scene.roomId }
      : scene.contextKind === "alter_ego"
        ? { kind: "alter_ego", agentId: "agent-1", taskId: scene.taskId }
        : { kind: "document", agentId: "agent-1", documentId: "document-1" };
  const { context } = makeTestFeatureContext({
    ref,
    ...(scene.contextKind === "meta" ? { roomKind: scene.roomKind } : {}),
    identity: {
      actorId: "actor:agent-1",
      agentType: scene.agentType,
      sponsor,
      ...(scene.agentType === "anotherme" ? { representedHuman } : {}),
    },
    agentName: "Research Partner",
    agent: { name: "Research Partner", instructions: "unused" },
    capabilities: deployment.capabilities,
  });
  return composeContextFeatures({
    context,
    features: [createContextInstructionsFeature(), createToolApprovalFeature()],
  }).contextInstructions({
    connectedApps: deployment.connectedApps,
    connectedAppKeys: deployment.connectedAppKeys,
    connectableAppKeys: deployment.connectableAppKeys,
    compactInstructions: deployment.compactInstructions === true,
    ...(deployment.shellDialect
      ? { shellDialect: deployment.shellDialect }
      : {}),
  });
};

const meta = (
  agentType: Scene["agentType"],
  roomKind: "direct" | "collaboration",
): Scene => ({ agentType, contextKind: "meta", roomId: "room-1", roomKind });

// Each snapshot is the full prompt one identity reads; review prompt changes as
// diffs of these files rather than as substring assertions.
const scenes: readonly (readonly [string, Scene])[] = [
  ["meta-anotherme-direct", meta("anotherme", "direct")],
  ["meta-anotherme-collaboration", meta("anotherme", "collaboration")],
  ["meta-general-direct", meta("general", "direct")],
  ["meta-general-collaboration", meta("general", "collaboration")],
  [
    "alter-ego-anotherme",
    { agentType: "anotherme", contextKind: "alter_ego", taskId: "task-1" },
  ],
  [
    "alter-ego-general",
    { agentType: "general", contextKind: "alter_ego", taskId: "task-1" },
  ],
  ["document-anotherme", { agentType: "anotherme", contextKind: "document" }],
  ["document-general", { agentType: "general", contextKind: "document" }],
];

describe("execution Context instructions", () => {
  // The fully configured deployment (permission judge and Composio key).
  it.each(scenes)("renders the %s prompt", async (name, scene) => {
    await expect(renderComposed(scene, fullDeployment)).toMatchFileSnapshot(
      `./__snapshots__/context-instructions/${name}.txt`,
    );
  });

  // Neither a permission judge nor a Composio key.
  it.each(scenes)(
    "renders the %s prompt without optional features",
    async (name, scene) => {
      await expect(
        renderComposed(scene, unconfiguredDeployment),
      ).toMatchFileSnapshot(
        `./__snapshots__/context-instructions/${name}-unconfigured.txt`,
      );
    },
  );

  // A small-context model, such as a local model, reads the compact version
  // of every section.
  it.each(scenes)("renders the compact %s prompt", async (name, scene) => {
    const compact = renderComposed(scene, compactDeployment)!;
    expect(compact.length).toBeLessThan(
      renderComposed(scene, fullDeployment)!.length / 2,
    );
    await expect(compact).toMatchFileSnapshot(
      `./__snapshots__/context-instructions/${name}-compact.txt`,
    );
  });

  // Without a permission judge only the tool approval protocol is left out.
  it.each(scenes)(
    "leaves the tool approval protocol out of %s without a judge",
    (_, scene) => {
      const reviewed = renderComposed(scene, fullDeployment)!;
      const unreviewed = renderComposed(scene, {
        ...fullDeployment,
        capabilities: [],
      })!;
      expect(unreviewed).not.toContain("<tool-approval-protocol>");
      expect(unreviewed).toBe(
        reviewed.replace(
          /\n\n<tool-approval-protocol>[\s\S]*<\/tool-approval-protocol>/u,
          "",
        ),
      );
    },
  );

  // Without a Composio key a Room conversation still names the catalog and
  // routes a request about one of its apps to teamhub apps connect, which asks
  // for the key first; other contexts teach no connected app command.
  it.each(scenes)(
    "routes catalog apps to an authorization card in %s even without a Composio key",
    (_, scene) => {
      const withApps = renderComposed(scene, fullDeployment)!;
      const withoutApps = renderComposed(scene, defaultDeployment)!;
      if (scene.contextKind === "meta") {
        expect(withoutApps).toContain(
          "Apps the Human can connect: gmail, google_calendar, linear.",
        );
        expect(withoutApps).toContain("run teamhub apps connect <app-key>");
      } else {
        for (const text of [
          "Connected app",
          "Connected Apps",
          "teamhub apps",
        ]) {
          expect(withoutApps).not.toContain(text);
        }
      }
      expect(withApps).toContain("Connected app");
      if (scene.contextKind !== "document") {
        expect(withoutApps).toContain("<tool-approval-protocol>");
      }
      if (scene.contextKind === "meta") {
        expect(withoutApps).toContain("- Routines:");
      }
    },
  );

  // The personal context sources name only the apps the Agent can query, so it
  // never runs a command for an app without a granted account. Document
  // contexts carry no personal context method.
  it.each(scenes.filter(([, scene]) => scene.contextKind !== "document"))(
    "lists only the connected app sources in %s",
    (_, scene) => {
      const gmailOnly = renderComposed(scene, {
        ...fullDeployment,
        connectedAppKeys: ["gmail"],
      })!;
      expect(gmailOnly).toContain("- mail (teamhub gmail list / read)");
      if (scene.contextKind === "meta") {
        expect(gmailOnly).toContain(
          "when this Run started, these apps had an account you can use: gmail",
        );
      }
      expect(gmailOnly).not.toContain("teamhub gcal");
      expect(gmailOnly).not.toContain("teamhub slack");
      expect(gmailOnly).not.toContain("other connected apps");
      const outlookOnly = renderComposed(scene, {
        ...fullDeployment,
        connectedAppKeys: ["outlook"],
      })!;
      expect(outlookOnly).toContain(
        "- calendar (teamhub outlook-calendar list / free / read)",
      );
      expect(outlookOnly).toContain("- mail (teamhub outlook list / read)");
      const outlookCalendar = renderComposed(scene, {
        ...fullDeployment,
        connectedAppKeys: ["outlook_calendar"],
      })!;
      expect(outlookCalendar).toContain(
        "- other connected apps (outlook_calendar): find a tool with teamhub apps search",
      );
      const both = renderComposed(scene, fullDeployment)!;
      expect(both).toContain("- calendar (teamhub gcal list / free / read)");
      const none = renderComposed(scene, defaultDeployment)!;
      expect(none).not.toContain("teamhub gmail");
      expect(none).toContain("- Tracking Items (teamhub tracking-items list)");
    },
  );

  it.each(scenes)(
    "leaves memory.md to the user-memory feature for %s",
    (_, scene) => {
      const prompt = render(scene);
      expect(prompt).not.toContain("Prefers evidence");
      expect(prompt).not.toContain("profile-data");
    },
  );
});

describe("context-instructions feature", () => {
  it("contributes assembled instructions through the composed port", () => {
    const { context } = makeTestFeatureContext({
      roomKind: "direct",
      agent: { name: "Research Partner", instructions: "be helpful" },
    });
    const composed = composeContextFeatures({
      context,
      features: [createContextInstructionsFeature()],
    });
    expect(
      composed.contextInstructions({
        connectedApps: true,
        connectedAppKeys: [],
        connectableAppKeys: [],
        compactInstructions: false,
      }),
    ).toContain('"display_name":"Research Partner"');
  });
});

function staticPrefixBeforeMarker(instructions: string): string {
  const index = instructions.indexOf(STATIC_PREFIX_END_MARKER);
  expect(index).toBeGreaterThan(0);
  return instructions.slice(0, index + STATIC_PREFIX_END_MARKER.length);
}

describe("static prompt prefix stability", () => {
  const composedFor = (input: {
    readonly contextKind: "meta" | "alter_ego" | "document";
    readonly agentType: "anotherme" | "general";
    readonly agentName: string;
    readonly agentActorId: string;
    readonly roomId?: string;
    readonly roomKind?: "direct" | "collaboration";
    readonly taskId?: string;
    readonly humanActorId?: string;
    readonly connectedAppKeys: readonly string[];
    readonly connectableAppKeys: readonly string[];
    readonly compactInstructions: boolean;
    readonly shellDialect?: ShellDialect;
  }): string => {
    const ref: ExecutionContextRef =
      input.contextKind === "meta"
        ? {
            kind: "meta",
            agentId: input.agentActorId,
            roomId: input.roomId ?? "room-a",
          }
        : input.contextKind === "alter_ego"
          ? {
              kind: "alter_ego",
              agentId: input.agentActorId,
              taskId: input.taskId ?? "task-a",
            }
          : {
              kind: "document",
              agentId: input.agentActorId,
              documentId: "doc-a",
            };
    const { context } = makeTestFeatureContext({
      ref,
      ...(input.contextKind === "meta"
        ? { roomKind: input.roomKind ?? "direct" }
        : {}),
      identity: {
        actorId: input.agentActorId,
        agentType: input.agentType,
        sponsor: { actorId: "actor:sponsor-x", displayName: "Sponsor X" },
        ...(input.agentType === "anotherme"
          ? {
              representedHuman: {
                actorId: input.humanActorId ?? "actor:human-x",
                displayName: "Human X",
                memory: { version: 1, markdown: "" },
              },
            }
          : {}),
      },
      agentName: input.agentName,
      agent: { name: input.agentName, instructions: "per-agent base prompt" },
      capabilities: ["permissionReview"],
    });
    return composeContextFeatures({
      context,
      features: [
        createContextInstructionsFeature(),
        createToolApprovalFeature(),
      ],
    }).contextInstructions({
      connectedApps: true,
      connectedAppKeys: input.connectedAppKeys,
      connectableAppKeys: input.connectableAppKeys,
      compactInstructions: input.compactInstructions,
      ...(input.shellDialect ? { shellDialect: input.shellDialect } : {}),
    })!;
  };

  it.each([false, true])(
    "shares an identical static prefix across all Meta agents, humans, rooms, and connected apps (compact=%s)",
    (compactInstructions) => {
      const baseline = staticPrefixBeforeMarker(
        composedFor({
          contextKind: "meta",
          agentType: "anotherme",
          agentName: "Alpha",
          agentActorId: "actor:alpha",
          roomId: "room-alpha",
          roomKind: "direct",
          humanActorId: "human-1",
          connectedAppKeys: ["gmail", "slack"],
          connectableAppKeys: ["gmail", "slack", "notion"],
          compactInstructions,
        }),
      );
      expect(baseline).toContain("<tool-approval-protocol>");

      for (const variant of [
        {
          agentType: "anotherme" as const,
          agentName: "Beta",
          agentActorId: "actor:beta",
          roomId: "room-beta",
          roomKind: "collaboration" as const,
          humanActorId: "human-2",
          connectedAppKeys: ["feishu_mail"],
          connectableAppKeys: ["feishu_mail", "linear"],
        },
        {
          agentType: "general" as const,
          agentName: "Researcher",
          agentActorId: "actor:spec-1",
          roomId: "room-gamma",
          roomKind: "direct" as const,
          connectedAppKeys: [],
          connectableAppKeys: ["github"],
        },
        {
          agentType: "general" as const,
          agentName: "Reviewer",
          agentActorId: "actor:spec-2",
          roomId: "room-delta",
          roomKind: "collaboration" as const,
          connectedAppKeys: ["outlook", "github"],
          connectableAppKeys: [],
        },
      ]) {
        const rendered = composedFor({
          contextKind: "meta",
          compactInstructions,
          ...variant,
        });
        expect(staticPrefixBeforeMarker(rendered)).toBe(baseline);
      }

      const specialistDirect = composedFor({
        contextKind: "meta",
        agentType: "general",
        agentName: "Researcher",
        agentActorId: "actor:spec-1",
        roomId: "room-gamma",
        roomKind: "direct",
        connectedAppKeys: [],
        connectableAppKeys: ["github"],
        compactInstructions,
      });
      expect(specialistDirect).toContain(
        compactInstructions
          ? "Don't create Rooms or dispatch other Agents"
          : "Don't create collaboration Rooms or dispatch other Agents.",
      );
      expect(specialistDirect).not.toContain("teamhub room handoff");
      expect(specialistDirect).not.toContain("you orchestrate work");
    },
  );

  it.each([false, true])(
    "shares an identical static prefix across AlterEgo agents, tasks, and connected apps (compact=%s)",
    (compactInstructions) => {
      const a = composedFor({
        contextKind: "alter_ego",
        agentType: "anotherme",
        agentName: "Alpha",
        agentActorId: "actor:alpha",
        taskId: "task-111",
        humanActorId: "human-1",
        connectedAppKeys: ["gmail"],
        connectableAppKeys: ["gmail"],
        compactInstructions,
      });
      const b = composedFor({
        contextKind: "alter_ego",
        agentType: "general",
        agentName: "Worker",
        agentActorId: "actor:worker",
        taskId: "task-222",
        connectedAppKeys: ["outlook", "github"],
        connectableAppKeys: [],
        compactInstructions,
      });
      expect(staticPrefixBeforeMarker(a)).toBe(staticPrefixBeforeMarker(b));
      expect(a).toContain("./playground/task-111/");
      expect(b).toContain("./playground/task-222/");
      expect(staticPrefixBeforeMarker(a)).not.toContain("task-111");
    },
  );

  it.each([false, true])(
    "shares an identical static prefix across Document agents (compact=%s)",
    (compactInstructions) => {
      const a = composedFor({
        contextKind: "document",
        agentType: "anotherme",
        agentName: "Alpha",
        agentActorId: "actor:alpha",
        humanActorId: "human-1",
        connectedAppKeys: ["gmail"],
        connectableAppKeys: ["gmail"],
        compactInstructions,
      });
      const b = composedFor({
        contextKind: "document",
        agentType: "general",
        agentName: "Reviewer",
        agentActorId: "actor:reviewer",
        connectedAppKeys: [],
        connectableAppKeys: [],
        compactInstructions,
      });
      expect(staticPrefixBeforeMarker(a)).toBe(staticPrefixBeforeMarker(b));
    },
  );

  it.each([false, true])(
    "allows authorization and connection cards in AlterEgo prompts (compact=%s)",
    (compactInstructions) => {
      const prompt = composedFor({
        contextKind: "alter_ego",
        agentType: "general",
        agentName: "Worker",
        agentActorId: "actor:worker",
        taskId: "task-1",
        connectedAppKeys: [],
        connectableAppKeys: [],
        compactInstructions,
      });
      expect(prompt).toContain("teamhub browser connect");
      expect(prompt).toContain("teamhub computer permissions request");
      expect(prompt).toMatch(/authorization and connection cards/i);
      expect(prompt).toMatch(/not chat messages|not chatting with people/i);
    },
  );

  it("keeps static prefixes stable across Windows Meta variants", () => {
    const windowsBase = composedFor({
      contextKind: "meta",
      agentType: "anotherme",
      agentName: "Alpha",
      agentActorId: "actor:alpha",
      roomId: "room-alpha",
      roomKind: "direct",
      humanActorId: "human-1",
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      compactInstructions: false,
      shellDialect: "windows",
    });
    const windowsCollab = composedFor({
      contextKind: "meta",
      agentType: "general",
      agentName: "Reviewer",
      agentActorId: "actor:reviewer",
      roomId: "room-beta",
      roomKind: "collaboration",
      connectedAppKeys: ["outlook"],
      connectableAppKeys: [],
      compactInstructions: false,
      shellDialect: "windows",
    });
    const posixBase = composedFor({
      contextKind: "meta",
      agentType: "anotherme",
      agentName: "Alpha",
      agentActorId: "actor:alpha",
      roomId: "room-alpha",
      roomKind: "direct",
      humanActorId: "human-1",
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      compactInstructions: false,
      shellDialect: "posix",
    });
    expect(staticPrefixBeforeMarker(windowsBase)).toBe(
      staticPrefixBeforeMarker(windowsCollab),
    );
    expect(staticPrefixBeforeMarker(windowsBase)).not.toBe(
      staticPrefixBeforeMarker(posixBase),
    );
  });
});

describe("Windows shell dialect and Meta-AlterEgo path guardrails", () => {
  it("maps Local Computer platforms and runtime types to prompt shell dialects", () => {
    expect(shellDialectFromPlatform("win32")).toBe("windows");
    expect(shellDialectFromPlatform("windows")).toBe("windows");
    expect(shellDialectFromPlatform("win32", "pi")).toBe("windows");
    expect(shellDialectFromPlatform("windows", "codex")).toBe("windows");
    expect(shellDialectFromPlatform("win32", "claude")).toBe("posix");
    expect(shellDialectFromPlatform("windows", "claude")).toBe("posix");
    expect(shellDialectFromPlatform("darwin", "pi")).toBe("posix");
    expect(shellDialectFromPlatform("linux", "codex")).toBe("posix");
    expect(shellDialectFromPlatform(undefined, "pi")).toBe("posix");
    expect(shellDialectFromPlatform(undefined)).toBe("posix");
  });

  it.each(scenes)(
    "omits Unix-only examples and enforces Meta-AlterEgo guardrails for %s on Windows",
    (_, scene) => {
      const full = renderComposed(scene, {
        ...fullDeployment,
        shellDialect: "windows",
      })!;
      const compact = renderComposed(scene, {
        ...compactDeployment,
        shellDialect: "windows",
      })!;
      expect(compact.length).toBeLessThan(full.length / 2);

      for (const prompt of [full, compact]) {
        expect(prompt).not.toContain("find -L");
        expect(prompt).not.toContain("<<'EOF'");
        expect(prompt).not.toContain('NODE_PATH="$(pwd)');
        expect(prompt).not.toContain("bash -lc");
        expect(prompt).not.toContain("command -v");
        expect(prompt).not.toContain("./agent/node_modules/.bin/");
        expect(prompt).not.toContain("tar --no-same-owner");
        expect(prompt).toContain("Get-Command");
        if (scene.contextKind === "meta" || scene.contextKind === "document") {
          expect(prompt).toContain("Get-ChildItem -LiteralPath");
        }
        if (scene.contextKind === "meta") {
          expect(prompt).toContain("--file <path>");
          expect(prompt).toContain("./playground/<room-id>/");
          expect(prompt).toContain("never create ./playground/<task-id>");
        } else if (scene.contextKind === "alter_ego") {
          expect(prompt).toContain(`./playground/${scene.taskId}/`);
          expect(prompt).toContain("./playground/room_.../");
        }
      }
      if (
        scene.contextKind !== "document" ||
        full.includes("agent/node_modules")
      ) {
        expect(full).toContain("$env:NODE_PATH");
      }
    },
  );
});
