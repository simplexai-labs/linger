import { expect, it } from "vitest";

import { markdownPlainText, stripMarkdownForTts } from "./markdown-plain-text";

it("recognize code fence boundaries in carriage-return messages", () => {
  const input = "Intro\r~~~js\rskip\r~~~\rEnd";
  expect(markdownPlainText(input)).toBe("Intro\nskip\nEnd");
  expect(stripMarkdownForTts(input)).toBe("Intro End");
});

it("keep tab-indented samples from opening message fences", () => {
  const input = "\t~~~\nAfter";
  expect(markdownPlainText(input)).toBe("~~~\nAfter");
  expect(stripMarkdownForTts(input)).toBe("~~~ After");
});

it("require a standalone closing fence before resuming speech", () => {
  const input = "~~~\n~~~js\ncode\n~~~  \nEnd";
  expect(markdownPlainText(input)).toBe("~~~js\ncode\nEnd");
  expect(stripMarkdownForTts(input)).toBe("End");
});

it("keep backticks in invalid fence info from hiding later prose", () => {
  const input = "```ts```\nVisible";
  expect(markdownPlainText(input)).toBe("ts\nVisible");
  expect(stripMarkdownForTts(input)).toBe("ts Visible");
});

it("end table mode when a fenced block interrupts a table", () => {
  const input = "a|b\n-| -\n1|2\n~~~\nx\n~~~\na | b";
  expect(markdownPlainText(input)).toBe("a · b\n1 · 2\nx\na | b");
  expect(stripMarkdownForTts(input)).toBe("a, b. 1, 2. a | b");
});
