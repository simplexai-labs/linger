import { describe, expect, it, vi } from "vitest";
import {
  refreshPocketNoteTrackingItems,
  updateTrackingItems,
  type TrackingItem,
  type TrackingItemStore,
} from "../../src/memory/tracking-items.js";

const owner = { tenantId: "tenant_acme", ownerActorId: "actor_alice" };
const date = "2026-10-17";
const notePath = `evidence/${date}/sessions/pocket-note.md`;
const fields = {
  kind: "todo" as const,
  content: "Old task",
  due_at: null,
  due_text: null,
  source_ref: notePath,
  source_date: date,
  source_timezone: "Asia/Shanghai",
};
const item = (i: number): TrackingItem => ({
  ...fields,
  id: `ti_${i.toString(16).padStart(32, "0")}`,
  status: "open",
  revision: 3,
  routines: [],
  created_at: `${date}T00:00:00Z`,
  updated_at: `${date}T00:00:00Z`,
});

function service(initial: TrackingItem[]) {
  const current = new Map(initial.map((entry) => [entry.id, entry]));
  const apply = vi.fn<TrackingItemStore["apply"]>(async (_owner, changes) => {
    // TrackingService.Apply rejects a combined mutation count over 200.
    if (
      changes.create.length + changes.update.length + changes.delete.length >
      200
    )
      throw new Error("Tracking Item command failed: 400");
    const changed: TrackingItem[] = [];
    for (const create of changes.create) {
      const next: TrackingItem = {
        ...item(0),
        ...create,
        id: `ti_${create.idempotency_key}`,
        revision: 1,
      };
      current.set(next.id, next);
      changed.push(next);
    }
    for (const update of changes.update) {
      const before = current.get(update.id)!;
      expect(update.expected_revision).toBe(before.revision);
      const next = { ...before, ...update, revision: before.revision + 1 };
      current.set(next.id, next);
      changed.push(next);
    }
    const deleted = changes.delete.map((entry) => {
      expect(entry.expected_revision).toBe(current.get(entry.id)!.revision);
      current.delete(entry.id);
      return entry.id;
    });
    return { items: changed, deleted };
  });
  const plan = vi.fn<TrackingItemStore["plan"]>().mockResolvedValue();
  return {
    current,
    apply,
    plan,
    store: { list: async () => [...current.values()], apply, plan },
  };
}
const candidates = (count: number) =>
  Array.from({ length: count }, (_, i) => ({
    kind: "todo",
    content: `New task ${i}`,
    due_at: null,
    due_text: null,
    source_ref: "S1",
  }));
const count = (changes: Parameters<TrackingItemStore["apply"]>[1]) =>
  changes.create.length + changes.update.length + changes.delete.length;

describe("Tracking Item mutation batches", () => {
  it("refreshes a note that replaces 150 old items with 150 new items", async () => {
    const old = Array.from({ length: 150 }, (_, i) => item(i));
    const { current, store, apply, plan } = service(old);
    const result = await refreshPocketNoteTrackingItems(
      { owner, humanName: "Alice", date, note: "Replace the old task list." },
      store,
      async ({ user }) =>
        JSON.parse(user).phase === "retract"
          ? { retract: old.map((entry) => entry.id) }
          : { create: candidates(150) },
    );

    expect(apply.mock.calls.map(([, changes]) => count(changes))).toEqual([
      200, 100,
    ]);
    expect(apply.mock.calls.every(([, changes]) => !changes.prune)).toBe(true);
    expect(old.some((entry) => current.has(entry.id))).toBe(false);
    expect(current.size).toBe(150);
    expect(result).toEqual({
      created: 150,
      updated: 0,
      deleted: 150,
      planned: 150,
    });
    expect(plan.mock.calls.flatMap(([, ids]) => ids)).toHaveLength(150);
  });

  it("clears more than one batch of note items while retaining other sources", async () => {
    const old = Array.from({ length: 201 }, (_, i) => item(i));
    const other = {
      ...item(1000),
      source_ref: `evidence/${date}/sessions/room_1.md`,
    };
    const { current, store, apply, plan } = service([...old, other]);
    const model = vi.fn();
    const result = await refreshPocketNoteTrackingItems(
      { owner, humanName: "Alice", date, note: undefined },
      store,
      model,
    );

    expect(model).not.toHaveBeenCalled();
    expect(apply.mock.calls.map(([, changes]) => count(changes))).toEqual([
      200, 1,
    ]);
    expect([...current.keys()]).toEqual([other.id]);
    expect(result).toEqual({
      created: 0,
      updated: 0,
      deleted: 201,
      planned: 0,
    });
    expect(plan).not.toHaveBeenCalled();
  });

  it("counts creates, updates and deletions together and prunes only after the last batch", async () => {
    const removed = item(0);
    const edited = item(1);
    const { current, store, apply, plan } = service([removed, edited]);
    const result = await updateTrackingItems(
      {
        owner,
        humanName: "Alice",
        date,
        sessions: [
          { path: notePath, content: "New tasks and revised pricing." },
        ],
        retract: [removed],
      },
      store,
      async ({ user }) =>
        JSON.parse(user).phase === "extract"
          ? { create: candidates(200) }
          : {
              matched: [],
              update: [
                {
                  ...candidates(1)[0],
                  id: edited.id,
                  content: "Revised pricing",
                  status: "open",
                },
              ],
            },
    );

    expect(apply.mock.calls.map(([, changes]) => count(changes))).toEqual([
      200, 2,
    ]);
    expect(apply.mock.calls.map(([, changes]) => changes.prune)).toEqual([
      false,
      true,
    ]);
    expect(current.has(removed.id)).toBe(false);
    expect(current.get(edited.id)?.content).toBe("Revised pricing");
    expect(result).toEqual({
      created: 200,
      updated: 1,
      deleted: 1,
      planned: 201,
    });
    expect(plan.mock.calls.map(([, ids]) => ids.length)).toEqual([200, 1]);
  });
});
