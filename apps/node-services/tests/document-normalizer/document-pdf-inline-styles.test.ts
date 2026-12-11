import { readFile } from "node:fs/promises";

import { beforeAll, expect, it } from "vitest";

import { normalizeDocumentContent } from "../../src/document-normalizer/document-normalizer-core.js";
import { PDF_MEDIA_TYPE } from "../../src/document-normalizer/document-normalizer.js";

// ReportLab SimpleDocTemplate with BodyText Paragraphs separated by Spacer(0, 12):
// Product: ABC-<b>123</b>; Visit <b>Open</b>AI;
// Separate <b>words</b> remain separate. Its page header uses two drawString calls
// for "Positioned" and "words" with a 30 pt gap and no literal space.
// No mocked PDF.js text items.
it("preserves words and word separators across PDF font changes", async () => {
  const source = await readFile(
    new URL("./fixtures/inline-styles.pdf", import.meta.url),
  );
  const markdown = await normalizeDocumentContent({
    filename: "inline-styles.pdf",
    mediaType: PDF_MEDIA_TYPE,
    source,
  });

  expect(new TextDecoder().decode(markdown)).toBe(
    "Positioned words\nProduct: ABC-123\nVisit OpenAI\nSeparate words remain separate.\n",
  );
});

const boundaryCases = [
  {
    name: "separate Form XObject lines",
    page: 0,
    expected: "Header line\nBody line",
  },
  {
    name: "separate Form XObject columns",
    page: 1,
    expected: "LeftBox RightBox",
  },
  {
    name: "a transformed Form XObject after page text",
    page: 2,
    expected: "See diagram\nFigure label",
  },
  {
    name: "backward same-line placement",
    page: 3,
    expected: "$1,250.00 Total",
  },
  {
    name: "a tight line break after a larger font",
    page: 4,
    expected: "Title\nBody text",
  },
  { name: "adjacent Form XObject font fragments", page: 5, expected: "OpenAI" },
  { name: "overlapping kerning across fonts", page: 6, expected: "AV" },
  {
    name: "rotated Form XObject boundaries",
    page: 7,
    expected: "Rotated words\nNext line",
  },
  { name: "inline superscript font fragments", page: 8, expected: "m2X" },
  { name: "vertical font fragments", page: 9, expected: "ABCD" },
  {
    name: "adjacent right-to-left font fragments",
    page: 10,
    expected: "\u05d0\u05d1",
  },
  {
    name: "indented Form XObject lines with touching horizontal edges",
    page: 11,
    expected: "Note:\nIndented body line",
  },
  {
    name: "distant Form XObject lines with touching horizontal edges",
    page: 12,
    expected: "Note:\nConfidential footer",
  },
  {
    name: "backward Form XObject lines with touching horizontal edges",
    page: 13,
    expected: "$100.00\nSubtotal",
  },
  {
    name: "an edge-aligned Form XObject below page text",
    page: 14,
    expected: "Note:\nFigure caption",
  },
  {
    name: "edge-aligned page text below a Form XObject",
    page: 15,
    expected: "Note:\nPage body",
  },
];

let boundaryPages: string[];
beforeAll(async () => {
  // ReportLab Canvas pages use real Form XObjects, translated/rotated placement,
  // independent text objects, font changes, a text rise, and vertical CID fonts.
  // The RTL page embeds DejaVu Sans subsets so PDF.js reads actual Unicode text.
  const source = await readFile(
    new URL("./fixtures/text-boundaries.pdf", import.meta.url),
  );
  const markdown = await normalizeDocumentContent({
    filename: "text-boundaries.pdf",
    mediaType: PDF_MEDIA_TYPE,
    source,
  });
  boundaryPages = new TextDecoder().decode(markdown).trimEnd().split("\n\n");
  expect(boundaryPages).toHaveLength(boundaryCases.length);
});

it.each(boundaryCases)("preserves $name", ({ page, expected }) => {
  expect(boundaryPages[page]).toBe(expected);
});
