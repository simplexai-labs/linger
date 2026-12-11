import { describe, expect, it } from "vitest";
import {
  decodeInlineEscapes,
  parseActorReferences,
} from "./content-segments.js";

describe("Markdown bodies with many code spans", () => {
  it("decodes escapes immediately after each code range while preserving code", () => {
    const rows = Array.from({ length: 512 }, (_, index) => index);
    const source = rows.map((index) => `\`code${index}\\n\`\\n`).join("\n");
    const expected = rows.map((index) => `\`code${index}\\n\`\n`).join("\n");
    expect(decodeInlineEscapes(source)).toBe(expected);
  });

  it("keeps literal code and the reference immediately after it in source order", () => {
    const rows = Array.from({ length: 512 }, (_, index) => index);
    const source = rows
      .map(
        (index) =>
          `\`[@Literal](user:literal_${index})\`[@User](user:actor_${index})`,
      )
      .join("\n");
    expect(parseActorReferences(source)).toEqual(
      rows.flatMap((index) => [
        {
          type: "text",
          content: `${index ? "\n" : ""}\`[@Literal](user:literal_${index})\``,
        },
        {
          type: "reference",
          target: `actor_${index}`,
          target_type: "user",
          content: "User",
        },
      ]),
    );
  });
});
