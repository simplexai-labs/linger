import { expect, it, vi } from "vitest";
import {
  COMPUTER_OFFLINE_MESSAGE,
  ModelCallError,
} from "../../src/runtime-model-call.js";
import { MemoryScheduler } from "../../src/memory/scheduler.js";
import { MemoryCalendarFixture } from "./scheduler-state-fixture.js";

it("gives a manually retried offline task a fresh wait window across restart", async () => {
  const config = { concurrency: 1, weeklyDay: 1, timeZone: "Asia/Shanghai" };
  const calendar = new MemoryCalendarFixture();
  const start = new Date("2026-09-30T00:00:00+08:00");
  const retryAt = new Date(start.getTime() + 24 * 3_600_000);
  let offline = true;
  const run = vi.fn<ConstructorParameters<typeof MemoryScheduler>[1]>(
    async (task) => {
      if (task.task === "daily" && task.date === "2026-09-29" && offline)
        throw new ModelCallError("computer_offline", COMPUTER_OFFLINE_MESSAGE);
    },
  );
  const scheduler = new MemoryScheduler(config, run, undefined, calendar);
  scheduler.runDueTasks(start);
  await scheduler.idle();
  scheduler.runDueTasks(retryAt);
  await scheduler.idle();
  const key = "daily:2026-09-29";
  expect(scheduler.failures().exhausted.map((task) => task.key)).toContain(key);

  expect(await scheduler.retryFailed([key])).toEqual([key]);
  scheduler.runDueTasks(retryAt);
  await scheduler.idle();
  expect(scheduler.failures().exhausted).toEqual([]);
  expect(calendar.saved?.pending).toContainEqual(
    expect.objectContaining({
      input: expect.objectContaining({ task: "daily", date: "2026-09-29" }),
      attempts: 0,
      offlineSince: retryAt.getTime(),
      nextAttemptAt: retryAt.getTime() + 300_000,
    }),
  );

  const restored = new MemoryScheduler(config, run, undefined, calendar);
  run.mockClear();
  restored.runDueTasks(new Date(retryAt.getTime() + 299_999));
  await restored.idle();
  expect(run).not.toHaveBeenCalled();
  offline = false;
  restored.runDueTasks(new Date(retryAt.getTime() + 300_000));
  await restored.idle();
  expect(run).toHaveBeenCalledOnce();
  expect(restored.failures().exhausted).toEqual([]);
  expect(calendar.saved?.pending).toEqual([]);
});
