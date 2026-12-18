// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";

import { applySearchTermHighlight } from "./search-term-highlight";

class FakeHighlight {
  readonly ranges: Range[];
  constructor(...ranges: Range[]) {
    this.ranges = ranges;
  }
  add(range: Range) {
    this.ranges.push(range);
  }
}

const scope = globalThis as {
  CSS?: { highlights?: Map<string, unknown> };
  Highlight?: unknown;
};

describe("applySearchTermHighlight", () => {
  it("highlights a match after Unicode case conversion changes length", () => {
    const registry = new Map<string, unknown>();
    scope.CSS = { highlights: registry };
    scope.Highlight = FakeHighlight;
    document.body.innerHTML = "<p>İstanbul kraken</p>";
    applySearchTermHighlight(document.body.firstElementChild!, "kraken");
    const highlight = registry.get("search-term") as FakeHighlight | undefined;
    expect(highlight?.ranges.map((range) => range.toString())).toEqual([
      "kraken",
    ]);
  });
  afterEach(() => {
    delete scope.CSS;
    delete scope.Highlight;
    document.body.innerHTML = "";
  });

  it("registers one range per case-insensitive match and removes it on cleanup", () => {
    const registry = new Map<string, unknown>();
    scope.CSS = { highlights: registry };
    scope.Highlight = FakeHighlight;
    document.body.innerHTML =
      '<div class="message-row-body"><p>Kraken rollout plan, <strong>kraken</strong> retro</p></div>';
    const root = document.body.firstElementChild!;

    const cleanup = applySearchTermHighlight(root, " kraken ");

    const highlight = registry.get("search-term") as FakeHighlight;
    expect(highlight.ranges.map((range) => range.toString())).toEqual([
      "Kraken",
      "kraken",
    ]);
    cleanup();
    expect(registry.has("search-term")).toBe(false);
  });

  it("does nothing without a match or without browser support", () => {
    const registry = new Map<string, unknown>();
    scope.CSS = { highlights: registry };
    scope.Highlight = FakeHighlight;
    document.body.innerHTML =
      '<div class="message-row-body">nothing here</div>';
    applySearchTermHighlight(document.body.firstElementChild!, "kraken")();
    expect(registry.size).toBe(0);

    delete scope.Highlight;
    document.body.innerHTML = '<div class="message-row-body">kraken</div>';
    applySearchTermHighlight(document.body.firstElementChild!, "kraken")();
    expect(registry.size).toBe(0);
  });
  it("leaves a newer room highlight registered during stale cleanup", () => {
    const registry = new Map<string, unknown>();
    scope.CSS = { highlights: registry };
    scope.Highlight = FakeHighlight;
    document.body.innerHTML = "<p>first second</p>";
    const root = document.body.firstElementChild!;
    const cleanup = applySearchTermHighlight(root, "first");
    const latest = applySearchTermHighlight(root, "second");
    cleanup();
    expect(registry.has("search-term")).toBe(true);
    latest();
    expect(registry.size).toBe(0);
  });
  it("adds dense hits without a variadic constructor", () => {
    const registry = new Map<string, unknown>();
    scope.CSS = { highlights: registry };
    scope.Highlight = FakeHighlight;
    document.body.innerHTML = "<p></p>";
    const root = document.body.firstElementChild!;
    root.textContent = "a".repeat(512);
    scope.Highlight = class extends FakeHighlight {
      constructor(...ranges: Range[]) {
        super();
        expect(ranges).toHaveLength(0);
      }
    };
    applySearchTermHighlight(root, "a");
    expect((registry.get("search-term") as FakeHighlight).ranges).toHaveLength(
      512,
    );
  });
  it("ignores hidden copies and stylesheet text", () => {
    const registry = new Map<string, unknown>();
    scope.CSS = { highlights: registry };
    scope.Highlight = FakeHighlight;
    document.body.innerHTML =
      "<div><div hidden><em>word</em></div><style>.word{}</style>word</div>";
    const root = document.body.firstElementChild!;
    applySearchTermHighlight(root, "word");
    expect((registry.get("search-term") as FakeHighlight).ranges).toHaveLength(
      1,
    );
  });
});
