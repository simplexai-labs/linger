// @vitest-environment jsdom
import { describe, expect, it } from "vitest";

import { findComposerBareLinks } from "./composer-bare-links";
import { insertFormattedPaste } from "./rich-composer-editor";
import { looksLikeComposerMarkdown } from "./composer-markdown-clipboard";
import {
  composerClipboardSlice,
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

  it.each([
    "<mailto:first_last_@example.com>",
    "<ftp://host/a_b~1>",
    "<https://example.com/v1?a=b[0]>",
  ])("preserves an explicit autolink (%s)", (source) => {
    const doc = parseComposerMarkdown(source);
    const serialized = serializeComposerMarkdown(doc);
    expect(serialized).not.toContain("%5C");
    expect(parseComposerMarkdown(serialized).eq(doc)).toBe(true);
  });

  it.each([
    "@Alice 1. review this",
    "@Alice>hi",
    "https://example.com # notes",
    "| Person |\n| --- |\n| @Reviewer [one] |",
    "# Heading @Alice ",
    "* Item @Alice ",
    "1. Item @Alice ",
    "> Quote @Alice ",
  ])("preserves exactly the source of references and URLs (%s)", (source) => {
    const tokens = ["@Alice", "@Reviewer [one]"];
    expect(
      serializeComposerMarkdown(parseComposerMarkdown(source), tokens),
    ).toBe(source);
  });

  it.each([
    ['<b style="font-weight:normal;">Notes</b>', "Notes:\n\n[^todo]"],
    [
      '<a href="javascript:alert(1)"><b style="font-weight:normal;">Notes</b></a>',
      "Notes:\n\n[a](b",
    ],
    ["<a href='https://example.com'></a>", "Notes"],
  ])(
    "keeps unformatted or incomplete paste in the native textarea",
    (html, text) => {
      expect(composerClipboardSlice(html, text, true)).toBeNull();
    },
  );

  it.each([
    "\n\n**Start**",
    "# Heading\n",
    "# Heading\n\n",
    "* Item\n\n\n",
    "> Quote\n\n",
    "~~~\nCode\n~~~\n\n",
    "| Person |\n| --- |\n| Name |\n\n",
    "**Start**\r\n\r\n",
  ])("keeps boundary line breaks in a rich draft (%s)", (source) => {
    const rendered = serializeComposerMarkdown(parseComposerMarkdown(source));
    expect(rendered.replaceAll(String.fromCharCode(96), "~")).toBe(
      source.replace(/\r\n/g, "\n"),
    );
  });

  it.each(["See [1] ", "C:\\Users\\me ", "Read * now "])(
    "pastes formatting at the raw draft caret (%s)",
    (draft) => {
      const paste = insertFormattedPaste(
        draft,
        draft.length,
        draft.length,
        "<strong>New</strong>",
        "New",
      );
      expect(paste?.state.doc.textContent).toBe(draft + "New");
      expect(paste?.state.doc.lastChild?.lastChild?.marks[0]?.type.name).toBe(
        "strong",
      );
    },
  );

  it("replaces a raw selection after unescaped characters", () => {
    const draft = "See [1] and [2] tail";
    const from = draft.indexOf("[2]");
    const paste = insertFormattedPaste(
      draft,
      from,
      from + 3,
      "<strong>X</strong>",
      "X",
    );
    expect(paste?.state.doc.textContent).toBe("See [1] and X tail");
  });

  it.each(["See [1] ", "path\\to\\file", "1. hello"])(
    "replaces the whole draft when all source is selected (%s)",
    (draft) => {
      const paste = insertFormattedPaste(
        draft,
        0,
        draft.length,
        "<strong>New</strong>",
        "New",
      );
      expect(paste?.body).toBe("**New**");
    },
  );

  it.each([
    "<p><strong>Hello @Ali</strong></p>",
    "<p><em>Hello @Ali</em></p>",
    "<table><tr><th>Person</th></tr><tr><td>@Ali</td></tr></table>",
  ])("keeps the caret within the marked text or table cell (%s)", (html) => {
    const paste = insertFormattedPaste("", 0, 0, html, "");
    expect(paste?.body.slice(0, paste.caret)).toMatch(/@Ali$/);
  });

  it.each(["---", "# tag", "- item", "> quote", "1. item", "1) item", "==="])(
    "keeps a line after a pasted hard break literal (%s)",
    (line) => {
      const paste = insertFormattedPaste(
        "",
        0,
        0,
        "<p><strong>Hello</strong><br>" + line + "</p>",
        "",
      );
      const doc = parseComposerMarkdown(paste!.body);
      expect(doc.childCount).toBe(1);
      expect(doc.firstChild?.type.name).toBe("paragraph");
      expect(doc.firstChild?.lastChild?.text).toBe(line);
    },
  );

  it("maps text offsets inside opening marks to the selected text", () => {
    expect(
      insertFormattedPaste("**bold**", 2, 6, "<em>ital</em>", "ital")?.body,
    ).toBe("*ital*");
  });

  it("parses Markdown when neutral HTML has no formatting", () => {
    expect(
      composerClipboardSlice(
        '<b style="font-weight:normal;">**Hello**</b>',
        "**Hello**",
        true,
      )?.content.firstChild?.marks[0]?.type.name,
    ).toBe("strong");
  });

  it.each(["# Heading [^1]\n\n[^1]: Note", "Title\nSubtitle\n==="])(
    "retains heading content and structure (%s)",
    (source) => {
      const doc = parseComposerMarkdown(source);
      expect(doc.firstChild?.type.name).toBe("heading");
      expect(serializeComposerMarkdown(doc)).toBe(source);
    },
  );

  it.each([
    ["(https://example.com/a)", ["https://example.com/a"]],
    ["[Guide](https://example.com/guide)", ["https://example.com/guide"]],
    ["https://example.com/a_(b)", ["https://example.com/a_(b)"]],
    ["https://example.com/v1?a=b[0]", ["https://example.com/v1?a=b[0]"]],
    [
      "https://example.com/a\uFF5Ewww.example.org/b",
      ["https://example.com/a", "www.example.org/b"],
    ],
    ["www.info@example.com", []],
  ] as const)("highlights only the bare URL boundaries (%s)", (text, urls) => {
    expect(
      findComposerBareLinks(text).map(({ start, end }) =>
        text.slice(start, end),
      ),
    ).toEqual(urls);
  });

  it.each(["MAX_MESSAGE_LENGTH", "foo_bar_baz", "https://example.com/a_b_c"])(
    "does not treat an underscore inside plain text as emphasis (%s)",
    (source) => expect(looksLikeComposerMarkdown(source)).toBe(false),
  );
});
