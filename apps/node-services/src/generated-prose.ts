import { Converter } from "opencc-js/t2cn";

const closingQuote = new Map([
  ['"', '"'],
  ["'", "'"],
  ["\u2018", "\u2019"],
  ["\u201c", "\u201d"],
  ["\u300c", "\u300d"],
  ["\u300e", "\u300f"],
  ["\u00ab", "\u00bb"],
  ["\u2039", "\u203a"],
  ["\uff02", "\uff02"],
  ["\uff07", "\uff07"],
]);
// Match Markdown first so punctuation inside it cannot open or close a quote.
const token =
  /\[\[[^\]\n]+\]\]|`+[^`\n]+`+|\[[^\]\n]*\]\([^)\n]*\)|\b[a-z][a-z0-9+.-]*:\/\/[^\s<>`\p{Pe}\p{Quotation_Mark}\u3000-\u303f\uff00-\uffef]+|\p{Quotation_Mark}/giu;
// A quote between two ideographs can delimit a quotation without spaces.
const word = /(?!\p{Ideographic})[\p{L}\p{N}]/u;
let toSimplified: ((text: string) => string) | undefined;

function simplifyLine(text: string): string {
  const convert = (toSimplified ??= Converter({ from: "t", to: "cn" }));
  const quotes: { close: string; start: number; spans: number }[] = [];
  const spans: [number, number][] = [];
  for (const match of text.matchAll(token)) {
    const value = match[0];
    const index = match.index;
    if (
      (value === "'" || value === "\u2019") &&
      word.test(text.charAt(index - 1)) &&
      word.test(text.charAt(index + 1))
    )
      continue;
    const open = quotes.at(-1);
    if (open?.close === value) {
      // Only a matched pair protects its contents, including any nested spans.
      quotes.pop();
      spans.length = open.spans;
      spans.push([open.start, index + value.length]);
    } else {
      const close = closingQuote.get(value);
      if (close) quotes.push({ close, start: index, spans: spans.length });
      else if (value.length > 1) spans.push([index, index + value.length]);
    }
  }
  let result = "";
  let cursor = 0;
  for (const [start, end] of spans) {
    result += convert(text.slice(cursor, start)) + text.slice(start, end);
    cursor = end;
  }
  return result + convert(text.slice(cursor));
}

/** A Wiki rewrite can carry old paragraphs alongside newly authored prose. */
export function proseForLanguage(language?: string) {
  return (text: string, previous?: unknown) => {
    if (language !== "zh-CN" || text === previous) return text;
    if (!text.includes("\n")) return simplifyLine(text);
    const kept = new Set(
      typeof previous === "string" ? previous.split("\n") : [],
    );
    return text
      .split(/(```[\s\S]*?```|~~~[\s\S]*?~~~|\n)/u)
      .map((line, i) => (i % 2 || kept.has(line) ? line : simplifyLine(line)))
      .join("");
  };
}
