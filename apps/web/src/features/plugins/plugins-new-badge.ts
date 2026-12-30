import { useSyncExternalStore } from "react";

export const PLUGINS_ENTRY_SEEN_STORAGE_KEY = "linger.plugins.entry_seen.v1";
export const PLUGINS_MARKETPLACES_SEEN_STORAGE_KEY =
  "linger.plugins.marketplaces_seen.v1";

type SeenKey =
  | typeof PLUGINS_ENTRY_SEEN_STORAGE_KEY
  | typeof PLUGINS_MARKETPLACES_SEEN_STORAGE_KEY;

// In-memory fallback so same-page dismissal still works when localStorage is unavailable.
const memoryFallback = new Set<SeenKey>();
const listeners = new Set<() => void>();

function notify(): void {
  for (const listener of listeners) {
    listener();
  }
}

function readSeen(key: SeenKey): boolean {
  if (memoryFallback.has(key)) return true;
  if (typeof window === "undefined") return false;
  try {
    return window.localStorage.getItem(key) === "1";
  } catch {
    return false;
  }
}

function writeSeen(key: SeenKey): void {
  const already = readSeen(key);
  let persisted = false;
  if (typeof window !== "undefined") {
    try {
      window.localStorage.setItem(key, "1");
      persisted = true;
    } catch {
      memoryFallback.add(key);
    }
  } else {
    memoryFallback.add(key);
  }
  if (!already || !persisted) {
    notify();
  }
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  if (typeof window === "undefined") {
    return () => {
      listeners.delete(listener);
    };
  }
  const onStorage = (event: StorageEvent) => {
    if (
      event.key === null ||
      event.key === PLUGINS_ENTRY_SEEN_STORAGE_KEY ||
      event.key === PLUGINS_MARKETPLACES_SEEN_STORAGE_KEY
    ) {
      listener();
    }
  };
  window.addEventListener("storage", onStorage);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", onStorage);
  };
}

export function isPluginsEntrySeen(): boolean {
  return readSeen(PLUGINS_ENTRY_SEEN_STORAGE_KEY);
}

export function markPluginsEntrySeen(): void {
  writeSeen(PLUGINS_ENTRY_SEEN_STORAGE_KEY);
}

export function isPluginsMarketplacesSeen(): boolean {
  return readSeen(PLUGINS_MARKETPLACES_SEEN_STORAGE_KEY);
}

export function markPluginsMarketplacesSeen(): void {
  writeSeen(PLUGINS_MARKETPLACES_SEEN_STORAGE_KEY);
}

export function usePluginsEntrySeen(): boolean {
  return useSyncExternalStore(subscribe, isPluginsEntrySeen, () => true);
}

export function usePluginsMarketplacesSeen(): boolean {
  return useSyncExternalStore(subscribe, isPluginsMarketplacesSeen, () => true);
}

export function resetPluginsNewBadgeStateForTest(): void {
  memoryFallback.clear();
  notify();
}
