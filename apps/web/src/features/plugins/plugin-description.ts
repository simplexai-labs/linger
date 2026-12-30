const WIDE_CHAR_RE = /[\u2E80-\u9FFF\uF900-\uFAFF\uFE30-\uFE4F\uFF00-\uFFEF]/;

const EN_DANGLING_WORDS = new Set([
  "a",
  "an",
  "the",
  "and",
  "or",
  "but",
  "for",
  "nor",
  "so",
  "yet",
  "to",
  "of",
  "in",
  "on",
  "at",
  "by",
  "with",
  "from",
  "as",
  "via",
  "into",
  "onto",
  "over",
  "under",
  "through",
  "inside",
  "within",
  "without",
  "about",
  "this",
  "that",
  "these",
  "those",
  "your",
  "my",
  "its",
  "our",
  "their",
  "is",
  "are",
  "be",
  "linked",
]);

// Common Chinese structural/prepositional particles that read as cut off at the end of a phrase.
const ZH_DANGLING_CHARS = new Set([
  "\u7684",
  "\u548c",
  "\u4e0e",
  "\u5e76",
  "\u53ca",
  "\u5728",
  "\u5411",
  "\u5bf9",
  "\u4e3a",
  "\u5c06",
  "\u628a",
  "\u7ed9",
]);

const FIRST_SENTENCE_RE = /^[\s\S]*?(?:[\u3002\uff01\uff1f]|[.!?](?=\s|$))/;
const TRAILING_PERIOD_RE = /[.\u3002]+$/;
const TRAILING_PUNCTUATION_RE =
  /[,;:\uff1a\uff1b\uff0c\u3001\-\u2013\u2014([\uff08]+$/;

function charVisualWidth(ch: string): number {
  return WIDE_CHAR_RE.test(ch) ? 2 : 1;
}

/**
 * Produces a concise single-line summary for arbitrary plugin descriptions:
 * prefers the first sentence (without splitting version numbers such as v1.12),
 * enforces a CJK/Latin visual-width budget, keeps Latin words intact, and
 * trims trailing punctuation, unclosed parentheses, and dangling function words.
 */
export function summarizePluginDescription(
  raw: string | undefined,
  maxUnits = 36,
): string | undefined {
  const text = raw?.trim().replace(/\s+/g, " ");
  if (!text) return undefined;

  const sentenceMatch = text.match(FIRST_SENTENCE_RE);
  let first = (sentenceMatch ? sentenceMatch[0] : text)
    .trim()
    .replace(TRAILING_PERIOD_RE, "")
    .trim();
  if (!first) first = text;

  let totalUnits = 0;
  for (const ch of first) totalUnits += charVisualWidth(ch);
  if (totalUnits <= maxUnits) return first;

  const limit = maxUnits - 1;
  let units = 0;
  let cutIdx = 0;
  const chars = [...first];
  for (let i = 0; i < chars.length; i++) {
    const width = charVisualWidth(chars[i]!);
    if (units + width > limit) break;
    units += width;
    cutIdx = i + 1;
  }

  let slice = chars.slice(0, cutIdx).join("");
  const nextChar = chars[cutIdx] ?? "";
  if (/[A-Za-z0-9'-]/.test(nextChar) && /[A-Za-z0-9'-]$/.test(slice)) {
    const lastSpace = slice.lastIndexOf(" ");
    if (lastSpace > 0) slice = slice.slice(0, lastSpace);
  }

  let prev = "";
  while (slice !== prev) {
    prev = slice;
    slice = slice.trim().replace(TRAILING_PUNCTUATION_RE, "").trim();

    const openEn = slice.lastIndexOf("(");
    const closeEn = slice.lastIndexOf(")");
    if (openEn > closeEn && slice.slice(0, openEn).trim().length > 0) {
      slice = slice.slice(0, openEn).trim();
    }

    const openZh = slice.lastIndexOf("\uff08");
    const closeZh = slice.lastIndexOf("\uff09");
    if (openZh > closeZh && slice.slice(0, openZh).trim().length > 0) {
      slice = slice.slice(0, openZh).trim();
    }

    const words = slice.split(" ");
    if (words.length >= 2) {
      const rawLast = words[words.length - 1]!;
      if (
        /^[A-Za-z']+$/.test(rawLast) &&
        EN_DANGLING_WORDS.has(rawLast.toLowerCase())
      ) {
        slice = words.slice(0, -1).join(" ").trim();
      }
    }

    const sliceChars = [...slice];
    if (
      sliceChars.length >= 4 &&
      ZH_DANGLING_CHARS.has(sliceChars[sliceChars.length - 1]!)
    ) {
      slice = sliceChars.slice(0, -1).join("").trim();
    }
  }

  if (!slice) slice = chars.slice(0, Math.max(1, cutIdx)).join("").trim();
  return `${slice}\u2026`;
}
