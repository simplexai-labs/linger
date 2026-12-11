import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, expect, it } from "vitest";
import { FlashbackService } from "../../src/memory/flashback/service.js";

const roots: string[] = [];
afterEach(async () => {
  await Promise.all(
    roots
      .splice(0)
      .map((root) => fs.rm(root, { recursive: true, force: true })),
  );
});

const request = {
  tenant_id: "tenant_1",
  owner_actor_id: "human_1",
  room_id: "room_now",
  text: "How is Project Rollout progressing?",
};

async function service(closedMentions: number, openRoom = "room_supplier") {
  const root = await fs.mkdtemp(path.join(os.tmpdir(), "flashback-ranking-"));
  roots.push(root);
  const page = (key: string, content: string) => ({
    key,
    title: key,
    content,
    metadata: {},
  });
  const progress = [
    "Apollo Client approved the scope.",
    "Apollo Client supplied sample records.",
    "Apollo Client attended the kickoff.",
    "Apollo Client completed the review.",
    "Apollo Client accepted the result.",
    "Apollo Client signed the handover.",
  ];
  return new FlashbackService(root, {
    loadSubjects: async () => [
      {
        tenantId: "tenant_1",
        agentManagementId: "agent_1",
        memorySubjectKey: "agent_1",
        representedHumanActorId: "human_1",
      },
    ],
    readRevision: async () => "wiki-r1",
    readWiki: async () => ({
      revision: "wiki-r1",
      pages: [
        page("clients/apollo.md", "# Apollo Client\n"),
        page("clients/boreal.md", "# Boreal Client\n"),
        page(
          "projects/rollout.md",
          `# Project Rollout\n\n${progress.slice(0, closedMentions).join(" ")}\n\nBoreal Client proposed a trial. Boreal Client is waiting for legal review.\n`,
        ),
      ],
    }),
    readDailyRevision: async () => "daily-r1",
    readDailies: async () => ({
      revision: "daily-r1",
      reports: [
        {
          date: "2026-09-15",
          title: "Client follow-ups",
          content: `# Client follow-ups

## Resolved Items

- Apollo Client approved the delivery.

## Unresolved Items

- Boreal Client still needs a signed agreement [Supplier chat](teamhub://rooms/${openRoom}/messages).
`,
        },
      ],
    }),
    now: () => new Date("2026-10-06T00:00:00Z"),
  });
}

it.each([2, 3])(
  "scores the open Daily bridge before discarding it for %i closed-item mentions",
  async (closedMentions) => {
    // Real Wiki text produces the mention weights; the service also parses
    // the Daily and uses its default threshold and open-item bonus.
    const flashback = await service(closedMentions);
    await expect(flashback.suggest(request)).resolves.toMatchObject({
      reason: "suggested",
      suggestion: {
        episode: "daily/2026-09-15",
        bridge: { id: "clients/boreal", title: "Boreal Client" },
        completed: [],
        openItems: ["Boreal Client still needs a signed agreement."],
        strength: 0.185,
        score: 0.216,
      },
    });
  },
);

it("still selects completed work when its complete score is higher", async () => {
  const flashback = await service(6);
  await expect(flashback.suggest(request)).resolves.toMatchObject({
    reason: "suggested",
    suggestion: {
      bridge: { id: "clients/apollo", title: "Apollo Client" },
      completed: ["Apollo Client approved the delivery."],
      openItems: [],
    },
  });
});

it("does not award an open-item bonus to evidence excluded from the current Room", async () => {
  const flashback = await service(3, request.room_id);
  await expect(flashback.suggest(request)).resolves.toEqual({
    reason: "below_threshold",
  });
});
