// @vitest-environment jsdom
import { describe, expect, it } from "vitest";

import { loadHanFont, prefersSimplifiedChinese } from "@/app/han-font";

describe("prefersSimplifiedChinese", () => {
  it.each([
    ["zh"],
    ["zh-CN"],
    ["zh-cn"],
    ["zh-SG"],
    ["zh-Hans"],
    ["zh-Hans-HK"],
  ])("loads the font for %s", (tag) => {
    expect(prefersSimplifiedChinese([tag])).toBe(true);
  });

  it.each([
    ["zh-TW"],
    ["zh-HK"],
    ["zh-Hant"],
    ["zh-Hant-CN"],
    ["ja"],
    ["en-US"],
    ["zhx"],
  ])("keeps the OS fallback for %s", (tag) => {
    expect(prefersSimplifiedChinese([tag])).toBe(false);
  });

  it("looks past the first preferred language", () => {
    expect(prefersSimplifiedChinese(["en-US", "zh-CN"])).toBe(true);
    expect(prefersSimplifiedChinese([])).toBe(false);
  });
});

describe("loadHanFont", () => {
  it("clears Chinese reading mode when switching back to English", () => {
    loadHanFont(["zh-CN", "en-US"]);
    expect(document.documentElement.dataset.hanFont).toBe("sc");
    loadHanFont(["en", "en-US"]);
    expect(document.documentElement.dataset.hanFont).toBeUndefined();
    loadHanFont(["zh-CN", "en-US"]);
    expect(document.documentElement.dataset.hanFont).toBe("sc");
  });

  it("retains Chinese reading mode when the browser still prefers it", () => {
    loadHanFont(["en", "zh-CN"]);
    expect(document.documentElement.dataset.hanFont).toBe("sc");
  });
});
