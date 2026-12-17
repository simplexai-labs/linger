import { expect, it } from "vitest";

import { markdownPlainText, stripMarkdownForTts } from "./markdown-plain-text";

it("match complete backtick runs in message previews", () => {
  const input = "a ``b```c`` d";
  expect(markdownPlainText(input)).toBe("a b```c d");
  expect(stripMarkdownForTts(input)).toBe("a b```c d");
});

it("trim one padding space around nonblank code spans", () => {
  const input = "a ` x ` and `   ` b";
  expect(markdownPlainText(input)).toBe("a x and     b");
  expect(stripMarkdownForTts(input)).toBe("a x and b");
});

it("keep escaped delimiters from consuming a later code span", () => {
  const input = "Use \\` here and `**x**`";
  expect(markdownPlainText(input)).toBe("Use ` here and **x**");
  expect(stripMarkdownForTts(input)).toBe("Use ` here and **x**");
});

it("index matching delimiter runs once for long inline messages", () => {
  const input = "ab ```` c ``de`` f `g`";
  expect(markdownPlainText(input)).toBe("ab ```` c de f g");
  expect(stripMarkdownForTts(input)).toBe("ab ```` c de f g");
});

it("allow a code opener after a literal escaped backtick", () => {
  const input = "Use \\``**x**`";
  expect(markdownPlainText(input)).toBe("Use `**x**");
  expect(stripMarkdownForTts(input)).toBe("Use `**x**");
});
