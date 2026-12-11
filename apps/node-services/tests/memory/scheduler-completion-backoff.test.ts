import { afterEach, expect, it, vi } from "vitest";
import { MemoryScheduler } from "../../src/memory/scheduler.js";
import { MemoryCalendarFixture } from "./scheduler-state-fixture.js";

afterEach(() => vi.useRealTimers());

it("starts a live task's retry delay when the failed attempt settles", async () => {
  const start = new Date("2026-09-29T10:30:00+08:00");
  vi.useFakeTimers({ now: start });
  const calendar = new MemoryCalendarFixture();
  let fail!: (error: Error) => void;
  const daily = vi
    .fn<() => Promise<void>>()
    .mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          fail = reject;
        }),
    )
    .mockRejectedValue(new Error("provider unavailable"));
  const scheduler = new MemoryScheduler(
    { concurrency: 1, weeklyDay: 1, timeZone: "Asia/Shanghai" },
    async (task) => {
      if (task.task === "daily") await daily();
    },
    [],
    calendar,
  );
  try {
    scheduler.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(daily).toHaveBeenCalledOnce();
    await vi.advanceTimersByTimeAsync(20_000);
    fail(new Error("provider unavailable"));
    await scheduler.idle();
    expect(calendar.saved?.pending).toContainEqual(
      expect.objectContaining({
        input: expect.objectContaining({ task: "daily" }),
        nextAttemptAt: start.getTime() + 35_000,
      }),
    );
    await vi.advanceTimersByTimeAsync(14_999);
    expect(daily).toHaveBeenCalledOnce();
    await vi.advanceTimersByTimeAsync(1);
    expect(daily).toHaveBeenCalledTimes(2);
  } finally {
    scheduler.stop();
  }
});
