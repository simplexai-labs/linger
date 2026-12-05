import { describe, expect, it } from "vitest";

import { clipText } from "./voice-text";

describe("clipText", () => {
  it("returns text at or under the limit untouched", () => {
    expect(clipText("hello", 120)).toBe("hello");
    expect(clipText("hello", 5)).toBe("hello");
  });

  it("cuts ASCII text exactly at the limit", () => {
    expect(clipText("a".repeat(130), 120)).toBe("a".repeat(120));
  });

  it("drops a surrogate pair the cut would split", () => {
    // The robot sits at units 119-120, so the cut at 120 splits it.
    const text = `${"a".repeat(119)}🤖tail`;
    expect(clipText(text, 120)).toBe("a".repeat(119));
  });

  it("keeps a surrogate pair that ends exactly at the cut", () => {
    const text = `${"a".repeat(118)}🤖b`;
    expect(clipText(text, 120)).toBe(`${"a".repeat(118)}🤖`);
  });

  it("cuts between characters inside a long emoji run", () => {
    expect(clipText("🤖".repeat(70), 120)).toBe("🤖".repeat(60));
  });

  it("clips to empty when the limit is zero or the cut lands before the pair", () => {
    expect(clipText("abc", 0)).toBe("");
    expect(clipText("🤖ab", 1)).toBe("");
  });
});
