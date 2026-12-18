/** Keyword helpers shared by the global search dialog: one case-insensitive substring, no ranking. */

import { formatLocale, type Translate, translate } from "@/i18n/language";

import { searchMessages as m } from "./global-search.messages";

export function normalizeSearchQuery(raw: string) {
  return raw.trim().toLocaleLowerCase();
}

export function matchesSearchQuery(
  query: string,
  values: ReadonlyArray<string | null | undefined>,
) {
  if (!query) return false;
  return values.some((value) =>
    value ? value.toLocaleLowerCase().includes(query) : false,
  );
}

const graphemes = new Intl.Segmenter(undefined, { granularity: "grapheme" });

/** Source spans for matches in the same locale-folded string as the result filter. */
export function* searchSpans(text: string, query: string) {
  if (!query) return;
  const lower = text.toLocaleLowerCase();
  // Casing can expand a single source letter into multiple UTF-16 units.
  const segments =
    lower.length === text.length
      ? undefined
      : graphemes.segment(text)[Symbol.iterator]();
  let source = 0,
    folded = 0;
  let previousEnd = 0;
  for (
    let index = lower.indexOf(query);
    index >= 0;
    index = lower.indexOf(query, index + query.length)
  ) {
    if (!segments) {
      yield { start: index, end: index + query.length };
      continue;
    }
    let start = source;
    while (folded < index + query.length) {
      const next = segments.next();
      if (next.done) return;
      if (folded <= index) start = source;
      source += next.value.segment.length;
      folded += next.value.segment.toLocaleLowerCase().length;
    }
    if (source > previousEnd) {
      yield { start: Math.max(previousEnd, start), end: source };
      previousEnd = source;
    }
  }
}

/** Keep an upper bound without returning part of a grapheme. */
export function searchPrefix(text: string, limit: number) {
  if (text.length <= limit) return text;
  return text.slice(
    0,
    graphemes.segment(text).containing(limit)?.index ?? limit,
  );
}

/**
 * The passage around the first match: `before` characters ahead of it and
 * `radius` after, so a narrow line can open close to the match and keep the
 * highlighted word in view.
 */
export function snippetAround(
  text: string,
  query: string,
  radius = 60,
  before = radius,
) {
  const flat = text.replace(/\s+/g, " ").trim();

  const match = searchSpans(flat, query).next().value;
  if (!match) return searchPrefix(flat, radius * 2);
  const segments = graphemes.segment(flat);
  const start =
    segments.containing(Math.max(0, match.start - before))?.index ?? 0;
  const last = segments.containing(
    Math.min(flat.length, match.end + radius) - 1,
  );
  const end = last ? last.index + last.segment.length : flat.length;
  return `${start > 0 ? "…" : ""}${flat.slice(start, end)}${end < flat.length ? "…" : ""}`;
}

/** Compact relative age for result rows: 5m, 3h, 2d, then a short date. */
export function relativeTimeLabel(
  iso: string,
  t: Translate = translate,
  now = Date.now(),
) {
  const time = Date.parse(iso);
  if (!Number.isFinite(time)) return "";
  const elapsed = Math.max(0, now - time);
  const minute = 60_000;
  if (elapsed < minute) return t(m.ageNow);
  if (elapsed < 60 * minute) {
    return t(m.ageMinutes, { value: Math.floor(elapsed / minute) });
  }
  if (elapsed < 24 * 60 * minute) {
    return t(m.ageHours, { value: Math.floor(elapsed / (60 * minute)) });
  }
  if (elapsed < 7 * 24 * 60 * minute) {
    return t(m.ageDays, { value: Math.floor(elapsed / (24 * 60 * minute)) });
  }
  return new Date(time).toLocaleDateString(formatLocale(), {
    day: "numeric",
    month: "short",
    year: "numeric",
  });
}
