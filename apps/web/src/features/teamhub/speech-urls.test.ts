import { expect, it } from "vitest";

import { markdownPlainText, stripMarkdownForTts } from "./markdown-plain-text";

it("stop spoken URLs at CJK prose punctuation", () => {
  const input = "See https://example.org/a\u3002\u7ee7\u7eed";
  expect(markdownPlainText(input)).toBe(
    "See https://example.org/a\u3002\u7ee7\u7eed",
  );
  expect(stripMarkdownForTts(input)).toBe("See example.org\u3002\u7ee7\u7eed");
});

it("retain surrounding quotation marks in spoken links", () => {
  const input = "\u201chttps://example.org/path\u201d next";
  expect(markdownPlainText(input)).toBe(
    "\u201chttps://example.org/path\u201d next",
  );
  expect(stripMarkdownForTts(input)).toBe("\u201cexample.org\u201d next");
});

it("consume balanced parentheses inside spoken link paths", () => {
  const input = "(https://example.org/wiki/Book_(novel)/more).";
  expect(markdownPlainText(input)).toBe(
    "(https://example.org/wiki/Book_(novel)/more).",
  );
  expect(stripMarkdownForTts(input)).toBe("(example.org).");
});

it("keep bracketed IPv6 hosts intact in spoken URLs", () => {
  const input = "Go https://[2001:db8::1]/a";
  expect(markdownPlainText(input)).toBe("Go https://[2001:db8::1]/a");
  expect(stripMarkdownForTts(input)).toBe("Go [2001:db8::1]");
});

it("leave closing emphasis outside spoken URL replacements", () => {
  const input = "See **https://example.org/page** today";
  expect(markdownPlainText(input)).toBe("See https://example.org/page today");
  expect(stripMarkdownForTts(input)).toBe("See example.org today");
});
