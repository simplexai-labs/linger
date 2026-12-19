import { mkdir, mkdtemp, readdir, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";

import { acquireManagedToolsLock } from "./managed-tools-lock.mjs";

const roots: string[] = [];

afterEach(async () => {
  vi.restoreAllMocks();
  await Promise.all(
    roots.splice(0).map((root) => rm(root, { recursive: true, force: true })),
  );
});

const foreignClaim = async (root: string, pid: number, ticket: number) => {
  const claim = path.join(
    root,
    ".locks",
    `${pid}-11111111-1111-4111-8111-111111111111`,
  );
  await mkdir(claim, { recursive: true });
  await writeFile(path.join(claim, "ticket"), String(ticket));
  return claim;
};

const mockKill = (code: string) => {
  const realKill = process.kill.bind(process);
  vi.spyOn(process, "kill").mockImplementation(((pid: number) => {
    if (pid === 999999) throw Object.assign(new Error(code), { code });
    return realKill(pid, 0);
  }) as typeof process.kill);
};

describe("acquireManagedToolsLock", () => {
  it("reclaims a claim whose process is gone", async () => {
    const root = await mkdtemp(path.join(os.tmpdir(), "managed-tools-lock-"));
    roots.push(root);
    await foreignClaim(root, 999999, 2);
    mockKill("ESRCH");
    const unlock = await acquireManagedToolsLock(root, 30_000);
    expect(typeof unlock).toBe("function");
    await unlock();
    // The stale claim was reclaimed and our own claim released.
    expect(await readdir(path.join(root, ".locks"))).toEqual([]);
  });

  it("reclaims a claim whose PID another user's process has reused", async () => {
    const root = await mkdtemp(path.join(os.tmpdir(), "managed-tools-lock-"));
    roots.push(root);
    await foreignClaim(root, 999999, 2);
    mockKill("EPERM");
    // Every claim in the 0o700 lock directory is ours, so a PID that now
    // belongs to another user can only be a reused PID from a stale claim:
    // reclaim it instead of wedging every operation behind it.
    const unlock = await acquireManagedToolsLock(root, 30_000);
    expect(typeof unlock).toBe("function");
    await unlock();
    // The stale claim was reclaimed and our own claim released.
    expect(await readdir(path.join(root, ".locks"))).toEqual([]);
  });

  it("reclaims a dead claim even where getuid is missing, as on Windows", async () => {
    const root = await mkdtemp(path.join(os.tmpdir(), "managed-tools-lock-"));
    roots.push(root);
    await foreignClaim(root, 999999, 2);
    mockKill("ESRCH");
    const realGetuid = process.getuid;
    (process as { getuid?: typeof process.getuid }).getuid = undefined;
    try {
      // Windows has no process.getuid: a dead claim must still be reclaimed
      // without touching UID ownership at all.
      const unlock = await acquireManagedToolsLock(root, 30_000);
      expect(typeof unlock).toBe("function");
      await unlock();
    } finally {
      process.getuid = realGetuid;
    }
    expect(await readdir(path.join(root, ".locks"))).toEqual([]);
  });
});
