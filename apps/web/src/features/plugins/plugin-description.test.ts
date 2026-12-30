import { describe, expect, it } from "vitest";

import { summarizePluginDescription } from "./plugin-description";

describe("summarizePluginDescription", () => {
  it("returns undefined for empty or whitespace-only descriptions", () => {
    expect(summarizePluginDescription(undefined)).toBeUndefined();
    expect(summarizePluginDescription("")).toBeUndefined();
    expect(summarizePluginDescription("   \n\t  ")).toBeUndefined();
  });

  it("keeps short descriptions clean without adding an ellipsis", () => {
    expect(summarizePluginDescription("Search the workspace.")).toBe(
      "Search the workspace",
    );
    expect(
      summarizePluginDescription("  Manage   local   notes  and  tasks.  "),
    ).toBe("Manage local notes and tasks");
  });

  it("prefers the first sentence while protecting version numbers like v1.12", () => {
    expect(
      summarizePluginDescription(
        "Manage Obsidian v1.12 vaults. Supports daily notes and graph search.",
      ),
    ).toBe("Manage Obsidian v1.12 vaults");

    expect(
      summarizePluginDescription(
        "Requires Obsidian Desktop v1.12 or later to index local vaults. Extra details follow.",
      ),
    ).toBe("Requires Obsidian Desktop v1.12\u2026");
  });

  it("respects Latin word boundaries without splitting words mid-token", () => {
    expect(
      summarizePluginDescription(
        "Connects workspace repositories and automates continuous deployments",
      ),
    ).toBe("Connects workspace repositories\u2026");
  });

  it("strips trailing punctuation, unclosed parentheses, and English dangling words", () => {
    expect(
      summarizePluginDescription(
        "DeepSeek coding agent plugin (dsh) over Agent Client Protocol.",
      ),
    ).toBe("DeepSeek coding agent plugin (dsh)\u2026");

    expect(
      summarizePluginDescription(
        "Knowledge workspace plugin (requires local binary installation and setup)",
      ),
    ).toBe("Knowledge workspace plugin\u2026");

    expect(
      summarizePluginDescription(
        "Automates release workflows, issues, and pull requests for your team",
      ),
    ).toBe("Automates release workflows, issues\u2026");
  });

  it("applies double visual width to CJK characters and trims Chinese sentence breaks, unclosed parens, and dangling particles", () => {
    // 11 CJK chars (22 units) + full-width period + second sentence
    const twoSentences =
      "\u7ba1\u7406\u672c\u5730\u77e5\u8bc6\u5e93\u4e0e\u7b14\u8bb0\u3002\u652f\u6301\u53cc\u5411\u94fe\u63a5\u548c\u5168\u6587\u68c0\u7d22\u3002";
    expect(summarizePluginDescription(twoSentences)).toBe(
      "\u7ba1\u7406\u672c\u5730\u77e5\u8bc6\u5e93\u4e0e\u7b14\u8bb0",
    );

    // Long CJK phrase ending at a dangling particle (\u7684) within budget (maxUnits = 12 -> 5 CJK chars max = 10 units, 5th char is \u7684)
    const danglingParticle =
      "\u672c\u5730\u7b14\u8bb0\u7684\u81ea\u52a8\u5316\u6574\u7406\u5de5\u5177";
    expect(summarizePluginDescription(danglingParticle, 12)).toBe(
      "\u672c\u5730\u7b14\u8bb0\u2026",
    );

    // Unclosed full-width parenthesis (\uff08) stripped cleanly before ellipsis
    const unclosedZhParen =
      "\u672c\u5730\u77e5\u8bc6\u5e93\uff08\u9700\u8981\u684c\u9762\u7aef\u547d\u4ee4\u884c\u5de5\u5177\u652f\u6301\uff09";
    expect(summarizePluginDescription(unclosedZhParen, 18)).toBe(
      "\u672c\u5730\u77e5\u8bc6\u5e93\u2026",
    );
  });
});
