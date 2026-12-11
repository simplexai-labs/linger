import { expect, it } from "vitest";
import {
  MemoryScheduler,
  type MemoryScheduledTask,
} from "../../src/memory/scheduler.js";
import { recordSubjectFailure } from "../../src/memory/run-telemetry.js";
import {
  COMPUTER_OFFLINE_MESSAGE,
  ModelCallError,
} from "../../src/runtime-model-call.js";
import { MemoryCalendarFixture } from "./scheduler-state-fixture.js";

const config = { concurrency: 1, weeklyDay: 1, timeZone: "Asia/Shanghai" };
const monday = new Date("2026-09-28T00:00:00+08:00");
const subject = "agent_offline";
const label = (task: MemoryScheduledTask) =>
  `${task.task}:${task.memorySubjectKey ?? "all"}${
    "heldMemorySubjectKeys" in task && task.heldMemorySubjectKeys?.length
      ? `-held:${task.heldMemorySubjectKeys.join(",")}`
      : ""
  }`;

async function tick(scheduler: MemoryScheduler, offset = 0) {
  scheduler.runDueTasks(new Date(monday.getTime() + offset));
  await scheduler.idle();
}

it.each(["wiki", "daily"] as const)(
  "keeps healthy subjects moving while one subject's %s waits offline",
  async (prerequisite) => {
    const calendar = new MemoryCalendarFixture();
    const calls: MemoryScheduledTask[] = [];
    let offline = true;
    const run = async (task: MemoryScheduledTask) => {
      calls.push(task);
      if (offline && task.task === prerequisite) {
        if (task.memorySubjectKey)
          throw new ModelCallError(
            "computer_offline",
            COMPUTER_OFFLINE_MESSAGE,
          );
        recordSubjectFailure({
          memory_subject_key: subject,
          error: COMPUTER_OFFLINE_MESSAGE,
        });
      }
    };
    const scheduler = new MemoryScheduler(config, run, undefined, calendar);
    await tick(scheduler);
    expect(calls.map(label)).toEqual([
      "wiki:all",
      prerequisite === "wiki" ? `daily:all-held:${subject}` : "daily:all",
      `weekly:all-held:${subject}`,
    ]);
    expect(calendar.saved?.pending).toContainEqual(
      expect.objectContaining({
        input: expect.objectContaining({ task: prerequisite }),
        attempts: 0,
        retrySubjects: [subject],
        offlineSince: monday.getTime(),
      }),
    );

    calls.length = 0;
    const restarted = new MemoryScheduler(config, run, undefined, calendar);
    await tick(restarted, 299_999);
    expect(calls).toEqual([]);
    offline = false;
    for (const offset of [300_000, 315_000, 330_000])
      await tick(restarted, offset);
    expect(calls.map(label)).toEqual(
      prerequisite === "wiki"
        ? [`wiki:${subject}`, `daily:${subject}`, `weekly:${subject}`]
        : [`daily:${subject}`, `weekly:${subject}`],
    );
    expect(calendar.saved?.pending).toEqual([]);
    expect(restarted.failures()).toEqual({
      exhausted: [],
      pending_retries: [],
    });
  },
);

it("holds all dependents when an offline failure has no subject attribution", async () => {
  const calls: MemoryScheduledTask[] = [];
  let offline = true;
  const scheduler = new MemoryScheduler(
    config,
    async (task) => {
      calls.push(task);
      if (offline && task.task === "wiki")
        throw new ModelCallError("computer_offline", COMPUTER_OFFLINE_MESSAGE);
    },
    undefined,
    new MemoryCalendarFixture(),
  );
  await tick(scheduler);
  expect(calls.map(label)).toEqual(["wiki:all"]);
  calls.length = 0;
  offline = false;
  for (const offset of [300_000, 315_000, 330_000])
    await tick(scheduler, offset);
  expect(calls.map(label)).toEqual(["wiki:all", "daily:all", "weekly:all"]);
});
