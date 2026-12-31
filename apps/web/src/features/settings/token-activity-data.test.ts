import { describe, expect, it } from "vitest";

import {
  ACTIVITY_WEEKS,
  activityWeeks,
  monthStarts,
} from "./token-activity-data";

const today = new Date(2026, 11, 29, 12);
const iso = (date: Date) => date.toISOString().slice(0, 10);

describe("activityWeeks", () => {
  // Off UTC, one of these is a different day there.
  it.each([
    ["early", 0],
    ["late", 23],
  ])("covers 53 weeks from a Sunday to today, %s in the day", (_, hour) => {
    const weeks = activityWeeks([], new Date(2026, 11, 29, hour, 30));
    expect(weeks).toHaveLength(ACTIVITY_WEEKS);
    expect(iso(weeks[0]!.days[0]!.date)).toBe("2025-12-28");
    expect(weeks[0]!.days).toHaveLength(7);
    expect(weeks.at(-1)!.days.map((day) => iso(day.date))).toEqual([
      "2026-12-27",
      "2026-12-28",
      "2026-12-29",
    ]);
    expect(weeks.flatMap((week) => week.days).every((day) => !day.level)).toBe(
      true,
    );
  });

  it("shades active days by rank so one huge day hides none", () => {
    const weeks = activityWeeks(
      [
        { date: "2026-12-20", tokens: 0 },
        { date: "2026-12-21", tokens: 10 },
        { date: "2026-12-22", tokens: 20 },
        { date: "2026-12-23", tokens: 30 },
        { date: "2026-12-24", tokens: 9_000_000 },
      ],
      today,
    );
    expect(weeks.at(-2)!.days.map((day) => day.level)).toEqual([
      0, 1, 2, 3, 4, 0, 0,
    ]);
    expect(
      activityWeeks([{ date: "2026-12-29", tokens: 5 }], today)
        .at(-1)!
        .days.at(-1)!.level,
    ).toBe(4);
  });

  it("sums weeks and carries earlier years into the running total only", () => {
    const weeks = activityWeeks(
      [
        { date: "2024-05-01", tokens: 1000 },
        { date: "2025-12-28", tokens: 1 },
        { date: "2026-12-26", tokens: 20 },
        { date: "2026-12-27", tokens: 300 },
      ],
      today,
    );
    expect([0, 1, 51, 52].map((week) => weeks[week]!.tokens)).toEqual([
      1, 0, 20, 300,
    ]);
    expect([0, 1, 51, 52].map((week) => weeks[week]!.cumulative)).toEqual([
      1001, 1001, 1021, 1321,
    ]);
  });

  it("labels the week each month begins in", () => {
    const starts = monthStarts(activityWeeks([], today));
    expect(starts.map(({ date }) => iso(date).slice(0, 7))).toEqual(
      Array.from(
        { length: 12 },
        (_, month) => `2026-${String(month + 1).padStart(2, "0")}`,
      ),
    );
    expect(starts[0]!.column).toBe(0);
  });
});
