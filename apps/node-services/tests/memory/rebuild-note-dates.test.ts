import { beforeEach, expect, it, vi } from "vitest";
import { discoverRebuildSessionDates } from "../../src/memory/rebuild.js";
import { MemoryScheduler } from "../../src/memory/scheduler.js";
import { MemoryCalendarFixture } from "./scheduler-state-fixture.js";

const database = vi.hoisted(() => ({ sql: vi.fn() }));
vi.mock("../../src/memory/database.js", () => ({
  memoryDatabase: () => database.sql,
}));

const subject = {
  tenantId: "tenant_a",
  agentActorId: "actor_agent_a",
  agentManagementId: "agent_a",
  memorySubjectKey: "agent_a",
  representedHumanActorId: "human_a",
};

beforeEach(() => {
  database.sql.mockReset();
  database.sql.mockImplementation(async (parts: TemplateStringsArray) =>
    parts.join("").includes("memory_source.pocket_notes")
      ? [{ date: "2026-09-22" }]
      : [],
  );
});

it("rebuilds Daily and Weekly reports for a day whose only evidence is a Pocket Note", async () => {
  const scheduler = new MemoryScheduler(
    { concurrency: 1, weeklyDay: 1, timeZone: "Asia/Shanghai" },
    async () => {},
    undefined,
    new MemoryCalendarFixture(),
  );
  const now = new Date("2026-09-30T12:00:00+08:00");
  scheduler.runDueTasks(now);
  await scheduler.idle();

  const result = await scheduler.enqueueRebuild(
    {
      memorySubjectKey: subject.memorySubjectKey,
      sessionDates: await discoverRebuildSessionDates(subject),
    },
    undefined,
    now,
  );

  expect(result.task_keys).toContain("daily:rebuild:agent_a:2026-09-22");
  expect(result.task_keys).toContain("weekly:rebuild:agent_a:2026-09-21");
  const noteRead = database.sql.mock.calls.find(([parts]) =>
    parts.join("").includes("memory_source.pocket_notes"),
  );
  expect(noteRead?.slice(1)).toEqual([
    subject.tenantId,
    subject.representedHumanActorId,
  ]);
});

it("merges and deduplicates note dates with the existing conversation dates", async () => {
  database.sql.mockImplementation(async (parts: TemplateStringsArray) => {
    const query = parts.join("");
    if (query.includes("memory_source.pocket_notes"))
      return [{ date: "2026-09-24" }, { date: "2026-09-22" }];
    if (query.includes("memory_source.conversation_messages"))
      return [
        {
          room_id: "room_1",
          id: "message_1",
          created_at: new Date("2026-09-24T05:00:00Z"),
          last_activity_at: new Date("2026-09-24T05:00:00Z"),
        },
      ];
    return [];
  });

  expect(await discoverRebuildSessionDates(subject)).toEqual([
    "2026-09-22",
    "2026-09-24",
  ]);
});

it("fails discovery when the authoritative note dates cannot be read", async () => {
  database.sql.mockImplementation(async (parts: TemplateStringsArray) => {
    if (parts.join("").includes("memory_source.pocket_notes"))
      throw new Error("note inventory unavailable");
    return [];
  });

  await expect(discoverRebuildSessionDates(subject)).rejects.toThrow(
    "note inventory unavailable",
  );
});
