import { wallTimeToInstant } from "./connector-calendar.js";
import { resolveOutlookTimeZone } from "./connector-outlook-calendar.js";
import { freeSlotsFromBusy } from "./connector-calendar.js";
import type { ConnectorRuntime } from "./connector-runtime.js";
import { executeOutlookCalendar } from "./connector-outlook-calendar.js";
import { outlookBusyFromEvents } from "./connector-outlook-calendar.js";
import { outlookBusyFromSchedule } from "./connector-outlook-calendar.js";
import { expect, it } from "vitest";
import { commonFreeSlots } from "./connector-calendar.js";
const from = "2026-11-20T10:00:00Z",
  to = "2026-11-20T12:00:00Z";
const start = Date.parse(from),
  end = Date.parse(to);
const calendars = { primary: { busy: [] } };

it("requires Google coverage of both ends of the window", () => {
  for (const bounds of [{ timeMin: to }, { timeMax: from }]) {
    expect(() =>
      commonFreeSlots({ ...bounds, calendars }, ["primary"], from, to, 10),
    ).toThrow(/unknown/);
  }
  expect(
    commonFreeSlots(
      { timeMin: from, timeMax: to, calendars },
      ["primary"],
      from,
      to,
      10,
    ),
  ).toHaveLength(1);
});

it("does not accept malformed group expansions", () => {
  expect(() =>
    commonFreeSlots(
      { groups: "incomplete", calendars },
      ["primary"],
      from,
      to,
      10,
    ),
  ).toThrow(/unknown/);
});

it("prevents an empty schedule from overwriting an error for the same attendee", () => {
  expect(() =>
    outlookBusyFromSchedule(
      {
        value: [
          { scheduleId: "A@example.org", error: {} },
          { scheduleId: "a@example.org", scheduleItems: [] },
        ],
      },
      ["a@example.org"],
      start,
      end,
    ),
  ).toThrow(/unknown/);
});

it("requires a zone for naive busy times but accepts explicit instants", () => {
  expect(() =>
    outlookBusyFromEvents(
      [{ start: { dateTime: from.slice(0, -1) }, end: { dateTime: to } }],
      start,
      end,
    ),
  ).toThrow(/time zone/);
  expect(
    outlookBusyFromEvents(
      [{ start: { dateTime: from }, end: { dateTime: to } }],
      start,
      end,
    ),
  ).toEqual([[start, end]]);
});
it("stops cyclic calendar views before the page cap", async () => {
  let calls = 0;
  const runtime = {
    call: async () => ({ value: [], next_page_token: ++calls % 2 ? "a" : "b" }),
  } as unknown as ConnectorRuntime;
  await expect(
    executeOutlookCalendar(
      "free",
      { calendarIds: ["primary"], from, to, durationMinutes: 10 },
      runtime,
    ),
  ).rejects.toThrow(/repeated/);
  expect(calls).toBe(3);
});
it("does not treat a corrupt cursor as the last free page", async () => {
  const runtime = {
    call: async () => ({ value: [], next_page_token: false }),
  } as unknown as ConnectorRuntime;
  await expect(
    executeOutlookCalendar(
      "free",
      { calendarIds: ["primary"], from, to, durationMinutes: 10 },
      runtime,
    ),
  ).rejects.toThrow(/continuation/);
});

it("clips the complement even when a later meeting lies outside the request", () => {
  expect(
    freeSlotsFromBusy([[end + 900000, end + 1800000]], start, end, 30),
  ).toEqual([{ start: from, end: to, durationMinutes: 120 }]);
});

it("merges nested busy windows in either order without mutating inputs", () => {
  const rows: [number, number][] = [
    [start, start + 3600000],
    [start + 60000, start + 120000],
  ];
  const reversed = rows.toReversed();
  expect(freeSlotsFromBusy(rows, start, end, 30)).toEqual(
    freeSlotsFromBusy(reversed, start, end, 30),
  );
  expect(reversed[0]).toEqual(rows[1]);
});

it("keeps invalid zones out of the single entry validation cache", () => {
  expect(resolveOutlookTimeZone("Pacific Standard Time")).toBe(
    "America/Los_Angeles",
  );
  for (let i = 0; i < 2; i++)
    expect(() => resolveOutlookTimeZone("Invalid/Invalid")).toThrow();
  expect(resolveOutlookTimeZone("America/Los_Angeles")).toBe(
    "America/Los_Angeles",
  );
});

it("reuses formatting rules without caching seasonal offsets", () => {
  for (const [date, hour] of [
    ["2026-01-01", "18"],
    ["2026-07-01", "17"],
  ] as const) {
    expect(wallTimeToInstant(date + "T10:00:00", "America/Los_Angeles")).toBe(
      Date.parse(date + "T" + hour + ":00:00Z"),
    );
  }
  expect(wallTimeToInstant("2026-11-20T10:00:00", "UTC")).toBe(start);
});
