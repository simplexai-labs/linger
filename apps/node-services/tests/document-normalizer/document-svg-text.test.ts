import { describe, expect, it } from "vitest";

import { normalizeDocumentContent } from "../../src/document-normalizer/document-normalizer-core.js";

async function convert(source: string): Promise<string> {
  return new TextDecoder().decode(
    await normalizeDocumentContent({
      filename: "chart.svg",
      mediaType: "image/svg+xml",
      source: new TextEncoder().encode(source),
    }),
  );
}

describe("SVG text extraction", () => {
  it("preserves CDATA and decodes character references once", async () => {
    await expect(
      convert(
        '<svg xmlns="http://www.w3.org/2000/svg"><title>Chart &amp; data</title><text><![CDATA[x < 5 & y > 2]]></text><text>&amp;lt;</text></svg>',
      ),
    ).resolves.toBe("# chart.svg\n\nChart & data\n\nx < 5 & y > 2\n\n&lt;\n");
  });

  it("does not index element-like strings in comments or scripts", async () => {
    await expect(
      convert(
        '<svg xmlns="http://www.w3.org/2000/svg"><!-- <text>Old label</text> --><script><![CDATA[const sample = "<text>Script template</text>";]]></script><script><text>Script child</text></script><style><text>Style child</text></style><text>Actual label</text></svg>',
      ),
    ).resolves.toBe("# chart.svg\n\nActual label\n");
  });

  it("recognizes SVG elements with a namespace prefix", async () => {
    await expect(
      convert(
        '<s:svg xmlns:s="http://www.w3.org/2000/svg"><s:title>Chart</s:title><s:text>Revenue</s:text></s:svg>',
      ),
    ).resolves.toBe("# chart.svg\n\nChart\n\nRevenue\n");
  });

  it("retains punctuation adjacent to inline text spans", async () => {
    await expect(
      convert("<svg><text>Hello <tspan>world</tspan>!</text></svg>"),
    ).resolves.toBe("# chart.svg\n\nHello world!\n");
  });

  it("keeps nested accessibility text separate from visible labels", async () => {
    await expect(
      convert(
        '<svg xmlns="http://www.w3.org/2000/svg"><text><title>Tip</title>Label<tspan><desc>Details</desc>!</tspan></text><text><title>Other tip</title>Next</text></svg>',
      ),
    ).resolves.toBe(
      "# chart.svg\n\nTip\n\nOther tip\n\nDetails\n\nLabel!\n\nNext\n",
    );
  });

  it.each(['dy="20"', 'y="20"'])(
    "keeps a word boundary for vertically positioned spans: %s",
    async (position) => {
      await expect(
        convert(
          `<svg><text><tspan x="0" dy="0">First</tspan><tspan x="0" ${position}>Second</tspan></text></svg>`,
        ),
      ).resolves.toBe("# chart.svg\n\nFirst Second\n");
    },
  );

  it("rejects truncated XML instead of extracting a partial label", async () => {
    await expect(
      convert("<svg><text>Partial label</text>"),
    ).rejects.toMatchObject({
      code: "DOCUMENT_SOURCE_INVALID",
    });
  });
});
