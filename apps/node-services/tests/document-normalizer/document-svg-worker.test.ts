import { expect, it } from "vitest";

import { WorkerDocumentNormalizer } from "../../src/document-normalizer/document-normalizer.js";
import {
  svgFixture,
  zipFixture,
} from "./fixtures/document-normalizer-fixtures.js";

it("converts SVG archives within the real worker memory limit", async () => {
  const normalizer = new WorkerDocumentNormalizer({ timeoutMs: 20_000 });
  const single = await normalizer.normalizeDocument({
    filename: "icon.svg",
    mediaType: "image/svg+xml",
    source: svgFixture("Visible"),
  });
  expect(new TextDecoder().decode(single)).toBe(
    "# icon.svg\n\nIcon\n\nVisible\n",
  );
  const entries = Array.from({ length: 400 }, (_, index) => ({
    name: `${String(index).padStart(4, "0")}.svg`,
    value: svgFixture(`diagram-${index}`),
  }));
  const result = new TextDecoder().decode(
    await normalizer.normalizeDocument({
      filename: "diagrams.zip",
      mediaType: "application/zip",
      source: zipFixture(entries),
    }),
  );
  expect(result.match(/diagram-\d+/gu)).toEqual(
    entries.map((_, index) => `diagram-${index}`),
  );
}, 30_000);
