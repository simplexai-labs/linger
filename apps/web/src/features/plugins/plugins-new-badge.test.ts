// @vitest-environment jsdom
import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { defineGlobalProperty } from "@/test/global-properties";

import {
  isPluginsEntrySeen,
  isPluginsMarketplacesSeen,
  markPluginsEntrySeen,
  markPluginsMarketplacesSeen,
  PLUGINS_ENTRY_SEEN_STORAGE_KEY,
  PLUGINS_MARKETPLACES_SEEN_STORAGE_KEY,
  resetPluginsNewBadgeStateForTest,
  usePluginsEntrySeen,
  usePluginsMarketplacesSeen,
} from "./plugins-new-badge";

function installMemoryLocalStorage() {
  const values = new Map<string, string>();
  defineGlobalProperty(window, "localStorage", {
    configurable: true,
    value: {
      clear: () => values.clear(),
      getItem: (key: string) => values.get(key) ?? null,
      key: (index: number) => [...values.keys()][index] ?? null,
      get length() {
        return values.size;
      },
      removeItem: (key: string) => values.delete(key),
      setItem: (key: string, value: string) => values.set(key, value),
    } satisfies Storage,
  });
}

describe("plugins-new-badge", () => {
  beforeEach(() => {
    installMemoryLocalStorage();
    resetPluginsNewBadgeStateForTest();
  });

  afterEach(() => {
    resetPluginsNewBadgeStateForTest();
  });

  it("reads, persists, and reacts synchronously when entry and marketplaces badges are marked seen", () => {
    const entry = renderHook(() => usePluginsEntrySeen());
    const markets = renderHook(() => usePluginsMarketplacesSeen());

    expect(entry.result.current).toBe(false);
    expect(markets.result.current).toBe(false);
    expect(isPluginsEntrySeen()).toBe(false);
    expect(isPluginsMarketplacesSeen()).toBe(false);

    act(() => markPluginsEntrySeen());
    expect(entry.result.current).toBe(true);
    expect(markets.result.current).toBe(false);
    expect(localStorage.getItem(PLUGINS_ENTRY_SEEN_STORAGE_KEY)).toBe("1");

    act(() => markPluginsMarketplacesSeen());
    expect(markets.result.current).toBe(true);
    expect(localStorage.getItem(PLUGINS_MARKETPLACES_SEEN_STORAGE_KEY)).toBe(
      "1",
    );
  });

  it("falls back to in-memory state when localStorage throws", () => {
    vi.spyOn(window.localStorage, "getItem").mockImplementation(() => {
      throw new DOMException("blocked", "SecurityError");
    });
    vi.spyOn(window.localStorage, "setItem").mockImplementation(() => {
      throw new DOMException("blocked", "SecurityError");
    });

    const { result } = renderHook(() => usePluginsEntrySeen());
    expect(result.current).toBe(false);

    act(() => markPluginsEntrySeen());
    expect(result.current).toBe(true);
    expect(isPluginsEntrySeen()).toBe(true);
  });
});
