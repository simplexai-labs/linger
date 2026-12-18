import { expect, it } from "vitest";
import type { TeamHubDocumentPlacementNode } from "@/features/teamhub/teamhub-types";
import { folderSubtree, isFolderMoveCycle } from "./my-documents-tree-helpers";

function folder(id: string, parent_id?: string): TeamHubDocumentPlacementNode {
  return {
    id,
    name: id,
    parent_id,
    node_kind: "folder",
    sort_key: id,
    created_at: "2026-01-01",
  } as TeamHubDocumentPlacementNode;
}
it("rejects a move into a pre-existing cycle outside the source", () => {
  const items = [folder("a", "b"), folder("b", "a"), folder("other")];
  expect(isFolderMoveCycle("other", "b", items)).toBe(true);
  expect(isFolderMoveCycle("a", "other", items)).toBe(false);
});

it("excludes deep descendants but leaves siblings available", () => {
  const items = Array.from({ length: 6000 }, (_, i) =>
    folder(String(i), i ? String(i - 1) : undefined),
  );
  items.push(folder("sibling"));
  const ids = folderSubtree("0", items);
  expect(ids.size).toBe(6000);
  expect(ids.has("5999")).toBe(true);
  expect(ids.has("sibling")).toBe(false);
});

it("visits a shared placement loop just once", () => {
  expect(
    folderSubtree("a", [folder("a", "b"), folder("b", "a"), folder("c", "b")]),
  ).toEqual(new Set(["a", "b", "c"]));
});
