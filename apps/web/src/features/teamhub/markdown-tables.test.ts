import { expect, it } from "vitest";

import { markdownPlainText, stripMarkdownForTts } from "./markdown-plain-text";

it("keep pipes in prose above a horizontal rule", () => {
  const input = "A | B\n---\nEnd";
  expect(markdownPlainText(input)).toBe("A | B\nEnd");
  expect(stripMarkdownForTts(input)).toBe("A | B End");
});

it("require matching header and delimiter widths in previews", () => {
  const input = "one | two | three\n---|---";
  expect(markdownPlainText(input)).toBe("one | two | three\n---|---");
  expect(stripMarkdownForTts(input)).toBe("one | two | three");
});

it("split table cells after paired backslashes", () => {
  const input = "a|b\n-|-\nC:\\\\|ok";
  expect(markdownPlainText(input)).toBe("a · b\nC:\\ · ok");
  expect(stripMarkdownForTts(input)).toBe("a, b. C:\\, ok.");
});

it("omit excess body cells outside the declared table width", () => {
  const input = "a|b\n-|-\n1|2|3";
  expect(markdownPlainText(input)).toBe("a · b\n1 · 2");
  expect(stripMarkdownForTts(input)).toBe("a, b. 1, 2.");
});

it("preserve dash-valued cells in table bodies", () => {
  const input = "a|b\n-|-\n-|-";
  expect(markdownPlainText(input)).toBe("a · b\n- · -");
  expect(stripMarkdownForTts(input)).toBe("a, b. -, -.");
});
