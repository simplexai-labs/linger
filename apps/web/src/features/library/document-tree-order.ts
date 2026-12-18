import type { TeamHubDocumentPlacementNode } from "@/features/teamhub/teamhub-types";

/** Sidebar order: folders first, newest folder on top, Documents oldest first. */
export function compareTreeItems(
  left: TeamHubDocumentPlacementNode,
  right: TeamHubDocumentPlacementNode,
) {
  if (left.node_kind !== right.node_kind) {
    return left.node_kind === "folder" ? -1 : 1;
  }
  const createdOrder =
    Date.parse(left.created_at) - Date.parse(right.created_at);
  if (createdOrder !== 0) {
    return left.node_kind === "folder" ? -createdOrder : createdOrder;
  }
  const sortKeyOrder = left.sort_key.localeCompare(right.sort_key);
  return left.node_kind === "folder" ? -sortKeyOrder : sortKeyOrder;
}

export function groupByParent<T>(
  items: readonly T[],
  parentOf: (item: T) => string | undefined,
) {
  const children = new Map<string | undefined, T[]>();
  for (const item of items) {
    const parent = parentOf(item);
    const group = children.get(parent);
    if (group) group.push(item);
    else children.set(parent, [item]);
  }
  return children;
}

function* documentOrder(items: readonly TeamHubDocumentPlacementNode[]) {
  const children = groupByParent(items, (item) => item.parent_id);

  const pending = (children.get(undefined) ?? [])
    .sort(compareTreeItems)
    .reverse();
  while (pending.length) {
    const item = pending.pop()!;
    if (item.node_kind === "document") yield item.document_id;
    else {
      const siblings = children.get(item.id);
      if (!siblings) continue;
      siblings.sort(compareTreeItems);
      for (let i = siblings.length - 1; i >= 0; i--) pending.push(siblings[i]!);
    }
  }
}

/**
 * The Document to open once `documentId` leaves the tree: the one listed after
 * it, else the one before it, else none.
 */
export function documentAfterRemoval(
  items: readonly TeamHubDocumentPlacementNode[],
  documentId: string,
): string | undefined {
  let previous: string | undefined;
  let found = false;
  for (const id of documentOrder(items)) {
    if (found) return id;
    if (id === documentId) found = true;
    else previous = id;
  }
  return found ? previous : undefined;
}
