// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import {
  clearGlobalSearchQueries,
  recordGlobalSearchQuery,
  readGlobalSearchStore,
} from "./global-search-recent";
const key = "global-search-recent.v2:tenant";
function seed(queries: unknown[]) {
  localStorage.setItem(key, JSON.stringify({ queries }));
}
afterEach(() => {
  vi.restoreAllMocks();
  localStorage.removeItem(key);
});
it("trims restored entries and stops at the history cap", () => {
  seed([
    null,
    42,
    " ",
    " first ",
    ...Array.from({ length: 30 }, (_, i) => String(i)),
  ]);
  expect(readGlobalSearchStore("tenant").queries).toEqual([
    "first",
    "0",
    "1",
    "2",
    "3",
    "4",
    "5",
    "6",
  ]);
});

it("retains the newest spelling before applying the cap", () => {
  seed(["A", "a", "b", "c", "d", "e", "f", "g", "h"]);
  expect(readGlobalSearchStore("tenant").queries).toEqual([
    "A",
    "b",
    "c",
    "d",
    "e",
    "f",
    "g",
    "h",
  ]);
});

it("avoids repeated synchronous writes for an unchanged head", () => {
  seed(["one"]);
  const write = vi.spyOn(Storage.prototype, "setItem");
  recordGlobalSearchQuery("tenant", " one ");
  expect(write).not.toHaveBeenCalled();
  recordGlobalSearchQuery("tenant", "ONE");
  expect(write).toHaveBeenCalledOnce();
});

it("clears only the active tenant without rewriting a full store", () => {
  seed(["one"]);
  const write = vi
    .spyOn(Storage.prototype, "setItem")
    .mockImplementation(() => {
      throw Error("quota");
    });
  expect(clearGlobalSearchQueries("tenant").queries).toEqual([]);
  expect(localStorage.getItem(key)).toBeNull();
  expect(write).not.toHaveBeenCalled();
});
