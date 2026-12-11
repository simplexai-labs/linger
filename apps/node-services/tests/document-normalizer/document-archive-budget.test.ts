import { describe, expect, it, vi } from "vitest";

import { normalizeDocumentContent } from "../../src/document-normalizer/document-normalizer-core.js";
import * as pdf from "../../src/document-normalizer/document-pdf-extract.js";
import {
  pdfFixture,
  zipFixture,
} from "./fixtures/document-normalizer-fixtures.js";

describe("ZIP Markdown output budget", () => {
  it("stops converting later documents once the combined output is too large", async () => {
    const extractPdf = vi.spyOn(pdf, "extractPdfMarkdown");
    try {
      await expect(
        normalizeDocumentContent(
          {
            filename: "bundle.zip",
            mediaType: "application/zip",
            source: zipFixture([
              { name: "a.md", value: "a".repeat(60) },
              { name: "b.md", value: "b".repeat(60) },
              { name: "c.pdf", value: pdfFixture() },
            ]),
          },
          100,
        ),
      ).rejects.toMatchObject({ code: "DOCUMENT_MARKDOWN_TOO_LARGE" });
      // Observe the real converter; an already-rejected archive must not parse its tail.
      expect(extractPdf).not.toHaveBeenCalled();
    } finally {
      extractPdf.mockRestore();
    }
  });

  it("counts normalized UTF-8 headings, separators, and the final newline exactly", async () => {
    const input = {
      filename: "bundle.zip",
      mediaType: "application/zip",
      source: zipFixture([
        { name: "cafe\u0301.md", value: "Cafe\u0301" },
        { name: "z.md", value: "\u03b2" },
      ]),
    };
    const expected = "## caf\u00e9.md\n\nCaf\u00e9\n\n## z.md\n\n\u03b2\n";
    const limit = new TextEncoder().encode(expected).byteLength;
    await expect(
      normalizeDocumentContent(input, limit).then((value) =>
        new TextDecoder().decode(value),
      ),
    ).resolves.toBe(expected);
    await expect(
      normalizeDocumentContent(input, limit - 1),
    ).rejects.toMatchObject({
      code: "DOCUMENT_MARKDOWN_TOO_LARGE",
    });
  });
});
