import { existsSync, watch, type FSWatcher } from "node:fs";
import path from "node:path";

const STATE_WATCH_DEBOUNCE_MS = 180;

export class SkydiveStateWatcher {
  readonly #watchers = new Map<string, FSWatcher>();
  #debounceTimer: ReturnType<typeof setTimeout> | undefined;
  #closed = false;

  constructor(private readonly onDebouncedChange: () => void) {}

  sync(stateDir: string): void {
    if (this.#closed) return;
    const desiredDirs = new Set([
      stateDir,
      path.join(stateDir, "speech"),
      path.join(stateDir, "speech", "models"),
      path.join(stateDir, "speech", "run"),
      path.join(stateDir, "tts"),
      path.join(stateDir, "tts", "models"),
      path.join(stateDir, "tts", "run"),
      path.join(stateDir, "library"),
      path.join(stateDir, "library", "models"),
    ]);
    if (!existsSync(stateDir)) {
      const parentDir = path.dirname(stateDir);
      if (parentDir && parentDir !== stateDir && existsSync(parentDir)) {
        desiredDirs.add(parentDir);
      }
    }

    for (const [dir, watcher] of this.#watchers) {
      if (!desiredDirs.has(dir) || !existsSync(dir)) {
        try {
          watcher.close();
        } catch {
          // Ignore close errors.
        }
        this.#watchers.delete(dir);
      }
    }

    for (const dir of desiredDirs) {
      if (this.#watchers.has(dir) || !existsSync(dir)) continue;
      try {
        const watcher = watch(dir, { persistent: false }, () => {
          this.#scheduleSync();
        });
        watcher.on("error", () => {
          if (this.#watchers.get(dir) === watcher) {
            this.#watchers.delete(dir);
          }
          try {
            watcher.close();
          } catch {
            // Ignore close errors on failed watcher.
          }
        });
        this.#watchers.set(dir, watcher);
      } catch {
        // Best-effort watch; refreshStatus() and openTrigger() still re-read on demand.
      }
    }
  }

  reopen(): void {
    this.#closed = false;
  }

  close(): void {
    this.#closed = true;
    if (this.#debounceTimer) {
      clearTimeout(this.#debounceTimer);
      this.#debounceTimer = undefined;
    }
    for (const watcher of this.#watchers.values()) {
      try {
        watcher.close();
      } catch {
        // Ignore watcher teardown errors.
      }
    }
    this.#watchers.clear();
  }

  #scheduleSync(): void {
    if (this.#closed) return;
    if (this.#debounceTimer) {
      clearTimeout(this.#debounceTimer);
    }
    this.#debounceTimer = setTimeout(() => {
      this.#debounceTimer = undefined;
      if (this.#closed) return;
      this.onDebouncedChange();
    }, STATE_WATCH_DEBOUNCE_MS);
    this.#debounceTimer.unref?.();
  }
}
