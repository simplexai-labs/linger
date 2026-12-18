import { describe, expect, it } from "vitest";

import { formatLocale, translate } from "@/i18n/language";

import {
  relativeTimeLabel,
  snippetAround,
  searchSpans,
  searchPrefix,
} from "./search-text";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

describe("relativeTimeLabel", () => {
  const now = Date.UTC(2026, 9, 22, 12, 0, 0);
  const ago = (ms: number) => new Date(now - ms).toISOString();

  it("truncates elapsed minutes, hours, and days toward zero at unit boundaries", () => {
    expect(relativeTimeLabel(ago(0), translate, now)).toBe("now");
    expect(relativeTimeLabel(ago(30_000), translate, now)).toBe("now");
    expect(relativeTimeLabel(ago(59_999), translate, now)).toBe("now");
    expect(relativeTimeLabel(ago(60_000), translate, now)).toBe("1m");
    expect(relativeTimeLabel(ago(59.6 * MINUTE), translate, now)).toBe("59m");
    expect(relativeTimeLabel(ago(60 * MINUTE), translate, now)).toBe("1h");
    expect(relativeTimeLabel(ago(23.6 * HOUR), translate, now)).toBe("23h");
    expect(relativeTimeLabel(ago(24 * HOUR), translate, now)).toBe("1d");
    expect(relativeTimeLabel(ago(6.9 * DAY), translate, now)).toBe("6d");
  });

  it("formats timestamps seven or more days old as a short date", () => {
    const sevenDaysAgo = now - 7 * DAY;
    const expected = new Date(sevenDaysAgo).toLocaleDateString(formatLocale(), {
      day: "numeric",
      month: "short",
      year: "numeric",
    });
    expect(
      relativeTimeLabel(new Date(sevenDaysAgo).toISOString(), translate, now),
    ).toBe(expected);
  });

  it("returns empty for invalid timestamps and now for future timestamps", () => {
    expect(relativeTimeLabel("not-a-date", translate, now)).toBe("");
    expect(
      relativeTimeLabel(
        new Date(now + 5 * MINUTE).toISOString(),
        translate,
        now,
      ),
    ).toBe("now");
  });
});

it("keeps the snippet centered after expanding case conversions", () => {
  expect(snippetAround("İİİ word done", "word", 0)).toBe("…word…");
  expect([...searchSpans("İXİ", "i")]).toEqual([
    { start: 0, end: 1 },
    { start: 2, end: 3 },
  ]);
});

it("keeps emoji and combining marks whole on both snippet edges", () => {
  expect(snippetAround("a😀Xe\u0301b", "x", 1)).toBe("…😀Xe\u0301…");
  expect(snippetAround("a😀b", "missing", 1)).toBe("a");
});

it("does not leave a partial family emoji at the preview limit", () => {
  const prefix = "a".repeat(299);
  expect(searchPrefix(prefix + "👩‍👧", 300)).toBe(prefix);
});

it("keeps the room highlight parameter URI encodable", () => {
  const prefix = "a".repeat(199);
  expect(encodeURIComponent(searchPrefix(prefix + "😀", 200))).toBe(prefix);
});
