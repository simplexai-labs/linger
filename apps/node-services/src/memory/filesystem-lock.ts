import { AsyncLocalStorage } from "node:async_hooks";
import fs from "node:fs/promises";
import path from "node:path";
import lockfile from "proper-lockfile";

const ownership = new AsyncLocalStorage<{ error?: Error }>();

/** Fence publication if a heartbeat discovers that another process owns the lock. */
export function assertDirectoryLock(): void {
  const error = ownership.getStore()?.error;
  if (error) throw error;
}

const operations = new Map<string, Promise<unknown>>();

function comparablePath(value: string): string {
  return process.platform === "win32" ? value.toLowerCase() : value;
}

/** Resolve a directory only when the entry itself is real and stays in its canonical parent. */
export async function canonicalRealDirectory(
  candidate: string,
  errorMessage: string,
): Promise<string> {
  const metadata = await fs.lstat(candidate);
  if (!metadata.isDirectory() || metadata.isSymbolicLink()) {
    throw new Error(errorMessage);
  }
  try {
    // Some Windows reparse points report isSymbolicLink=false.
    await fs.readlink(candidate);
    throw new Error(errorMessage);
  } catch (error) {
    if (
      !(error instanceof Error && "code" in error && error.code === "EINVAL")
    ) {
      throw error;
    }
  }
  const canonicalParent = await fs.realpath(path.dirname(candidate));
  const canonical = await fs.realpath(candidate);
  // Compare only the target entry's canonical parent. Ancestor symlinks,
  // platform aliases such as macOS /var, and Windows 8.3 names are not escapes.
  if (
    comparablePath(path.dirname(canonical)) !== comparablePath(canonicalParent)
  ) {
    throw new Error(errorMessage);
  }
  return canonical;
}

/** One lock protocol for HTTP workers and standalone Wiki/Raw CLIs. */
export async function withDirectoryLock<T>(
  directory: string,
  operation: () => Promise<T>,
): Promise<T> {
  const key = path.resolve(directory);
  const previous = operations.get(key) ?? Promise.resolve();
  const current = previous
    .catch(() => undefined)
    .then(async () => {
      await fs.mkdir(key, { recursive: true });
      const canonical = await canonicalRealDirectory(
        key,
        "A Wiki write directory cannot be a symbolic link",
      );
      const state: { error?: Error } = {};
      const release = await lockfile.lock(canonical, {
        stale: 120_000,
        update: 10_000,
        retries: {
          retries: 3_600,
          factor: 1,
          minTimeout: 1_000,
          maxTimeout: 1_000,
        },
        onCompromised: (error) => {
          state.error = error;
        },
      });
      try {
        return await ownership.run(state, async () => {
          const result = await operation();
          assertDirectoryLock();
          return result;
        });
      } finally {
        if (!state.error) await release();
      }
    });
  operations.set(key, current);
  try {
    return await current;
  } finally {
    if (operations.get(key) === current) operations.delete(key);
  }
}
