import type { TeamHubTokenUsageDay } from "@/features/teamhub/teamhub-types";

export const ACTIVITY_WEEKS = 53;
const DAY_MS = 86_400_000;

export interface ActivityDay {
  /** Midnight UTC of the calendar day, so formatting it needs no time zone. */
  date: Date;
  tokens: number;
  /** 0 without usage, then 1 to 4 by the day's rank among the active days. */
  level: number;
}

export interface ActivityWeek {
  /** Sunday first; the current week ends today. */
  days: readonly ActivityDay[];
  tokens: number;
  /** Everything used up to the end of this week, earlier years included. */
  cumulative: number;
}

/** The 53 weeks up to `today`, a calendar day in the reader's time zone. */
export function activityWeeks(
  usage: readonly TeamHubTokenUsageDay[],
  today: Date,
): ActivityWeek[] {
  const end = Date.UTC(today.getFullYear(), today.getMonth(), today.getDate());
  const start =
    end - (new Date(end).getUTCDay() + (ACTIVITY_WEEKS - 1) * 7) * DAY_MS;
  const tokensByDay = new Map(
    usage.map((day) => [Date.parse(day.date), day.tokens]),
  );
  // Ranks, not shares of the busiest day: one huge day would otherwise leave
  // every other day in the palest shade.
  const ranked = [...tokensByDay]
    .filter(([time, tokens]) => time >= start && tokens > 0)
    .map(([, tokens]) => tokens)
    .sort((a, b) => a - b);
  const level = (tokens: number) =>
    tokens > 0
      ? Math.ceil(((ranked.lastIndexOf(tokens) + 1) / ranked.length) * 4)
      : 0;

  let cumulative = 0;
  for (const [time, tokens] of tokensByDay) {
    if (time < start) cumulative += tokens;
  }
  return Array.from({ length: ACTIVITY_WEEKS }, (_, week) => {
    const days: ActivityDay[] = [];
    for (let weekday = 0; weekday < 7; weekday += 1) {
      const time = start + (week * 7 + weekday) * DAY_MS;
      if (time > end) break;
      const tokens = tokensByDay.get(time) ?? 0;
      days.push({ date: new Date(time), level: level(tokens), tokens });
    }
    const tokens = days.reduce((sum, day) => sum + day.tokens, 0);
    cumulative += tokens;
    return { cumulative, days, tokens };
  });
}

/** The columns where a month begins, for the labels under the chart. */
export function monthStarts(
  weeks: readonly ActivityWeek[],
): { column: number; date: Date }[] {
  return weeks.flatMap((week, column) => {
    const first = week.days.find((day) => day.date.getUTCDate() === 1);
    return first ? [{ column, date: first.date }] : [];
  });
}
