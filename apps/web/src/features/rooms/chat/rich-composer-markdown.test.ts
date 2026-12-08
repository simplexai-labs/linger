import { describe, expect, it } from "vitest";

import { looksLikeComposerMarkdown } from "./composer-markdown-clipboard";
import {
  parseComposerMarkdown,
  serializeComposerMarkdown,
} from "./rich-composer-markdown";

describe("rich composer Markdown", () => {
  it.each([
    "https://example.com/_internal/doc",
    "https://example.com/~alice",
    "https://example.com/v1?a[]=1",
    "https://de.wikipedia.org/wiki/Die_\u00c4rzte",
  ])("round-trips a bare URL (%s)", (url) => {
    const source = "**Read** " + url;
    expect(serializeComposerMarkdown(parseComposerMarkdown(source))).toBe(
      source,
    );
  });

  it("round-trips reference text and leaves its separator editable", () => {
    const tokens = ["@Caf\u00e9_Notes", "@Reviewer [one]"];
    const source = "**Hello** " + tokens.join(" ") + " ";
    expect(
      serializeComposerMarkdown(parseComposerMarkdown(source), tokens),
    ).toBe(source);
  });

  it.each(["# Heading [^1]\n\n[^1]: Note", "Title\nSubtitle\n==="])(
    "retains heading content and structure (%s)",
    (source) => {
      const doc = parseComposerMarkdown(source);
      expect(doc.firstChild?.type.name).toBe("heading");
      expect(serializeComposerMarkdown(doc)).toBe(source);
    },
  );

  it.each(["MAX_MESSAGE_LENGTH", "foo_bar_baz", "https://example.com/a_b_c"])(
    "does not treat an underscore inside plain text as emphasis (%s)",
    (source) => expect(looksLikeComposerMarkdown(source)).toBe(false),
  );
});
