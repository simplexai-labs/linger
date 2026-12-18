import { describe, expect, it } from "vitest";

import type { TeamHubDocumentPlacementNode } from "@/features/teamhub/teamhub-types";

import {
  groupByParent,
  compareTreeItems,
  documentAfterRemoval,
} from "./document-tree-order";

function folder(id: string, createdAt: string, parentId?: string) {
  return {
    created_at: createdAt,
    id,
    name: id,
    node_kind: "folder",
    parent_id: parentId,
    sort_key: id,
  } as unknown as TeamHubDocumentPlacementNode;
}

function file(documentId: string, createdAt: string, parentId?: string) {
  return {
    created_at: createdAt,
    document_id: documentId,
    id: `placement-${documentId}`,
    node_kind: "document",
    parent_id: parentId,
    sort_key: documentId,
  } as unknown as TeamHubDocumentPlacementNode;
}

describe("documentAfterRemoval", () => {
  it("sorts timestamps chronologically across fractional seconds and offsets", () => {
    expect(
      compareTreeItems(
        file("earlier", "2026-09-01T00:00:00Z"),
        file("later", "2026-09-01T00:00:00.1Z"),
      ),
    ).toBeLessThan(0);
    expect(
      compareTreeItems(
        folder("earlier", "2026-09-01T01:00:00+02:00"),
        folder("later", "2026-09-01T00:00:00Z"),
      ),
    ).toBeGreaterThan(0);
  });
  const items = [
    folder("folder-a", "2026-09-01"),
    file("in-folder", "2026-09-02", "folder-a"),
    file("first", "2026-09-03"),
    file("second", "2026-09-04"),
  ];

  it("opens the Document the tree lists next, across folders", () => {
    expect(documentAfterRemoval(items, "in-folder")).toBe("first");
    expect(documentAfterRemoval(items, "first")).toBe("second");
  });

  it("falls back to the one before, and to none when it was the only one", () => {
    expect(documentAfterRemoval(items, "second")).toBe("first");
    expect(documentAfterRemoval([file("only", "2026-09-01")], "only")).toBe(
      undefined,
    );
    expect(documentAfterRemoval(items, "missing")).toBe(undefined);
  });
});

it("groups placements without changing the input or sibling order", () => {
  const items = [
    file("a", "2026-01-01", "f"),
    folder("f", "2026-02-01"),
    file("b", "2026-03-01", "f"),
  ];
  const groups = groupByParent(items, (item) => item.parent_id);
  expect(groups.get("f")).toEqual([items[0], items[2]]);
  expect(groups.get(undefined)).toEqual([items[1]]);
});

it("walks deeply nested placements without using the call stack", () => {
  const items = Array.from({ length: 12000 }, (_, i) =>
    folder(String(i), "2026-01-01", i ? String(i - 1) : undefined),
  );
  items.push(file("deep", "2026-01-01", "11999"), file("root", "2026-01-02"));
  expect(documentAfterRemoval(items, "deep")).toBe("root");
});

it("does not sort an unrelated subtree after finding a successor", () => {
  const later = folder("later", "2026-01-01");
  const rows = [
    folder("first", "2026-01-02"),
    later,
    file("x", "2026-01-01", "first"),
    file("y", "2026-01-02", "first"),
    file("z", "2026-01-01", "later"),
    file("w", "2026-01-02", "later"),
  ];
  Object.defineProperty(rows[4], "created_at", {
    get() {
      throw Error("unrelated subtree");
    },
  });
  expect(documentAfterRemoval(rows, "x")).toBe("y");
});
