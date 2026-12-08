import { randomUUID } from "node:crypto";
import {
  mkdir,
  readFile,
  readdir,
  rename,
  rm,
  stat,
  writeFile,
} from "node:fs/promises";
import path from "node:path";
import { setTimeout as delay } from "node:timers/promises";

// A filesystem bakery lock: each contender owns a unique, never reused claim.
// Publishing the directory announces ticket selection before publishing its ticket.
// Dead claims can be removed concurrently without unlinking a new owner's lock.
export async function acquireManagedToolsLock(root, timeoutMs = 30_000) {
  const directory = path.join(root, ".locks");
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const identity = `${process.pid}-${randomUUID()}`;
  const claim = path.join(directory, identity);
  await mkdir(claim, { mode: 0o700 });
  const deadline = Date.now() + timeoutMs;
  try {
    const claims = await readClaims(directory, identity);
    const ticket = Math.max(0, ...claims.map((entry) => entry.ticket ?? 0)) + 1;
    await writeFile(path.join(claim, ".ticket"), String(ticket), {
      flag: "wx",
      mode: 0o600,
    });
    await rename(path.join(claim, ".ticket"), path.join(claim, "ticket"));
    while (true) {
      const others = await readClaims(directory, identity);
      if (
        !others.some(
          (entry) =>
            entry.ticket === null ||
            entry.ticket < ticket ||
            (entry.ticket === ticket && entry.identity < identity),
        )
      ) {
        return () => rm(claim, { recursive: true, force: true });
      }
      if (Date.now() >= deadline)
        throw new Error(
          "Timed out waiting for managed tools installation lock",
        );
      await delay(20);
    }
  } catch (error) {
    await rm(claim, { recursive: true, force: true });
    throw error;
  }
}

async function readClaims(directory, identity) {
  const claims = [];
  for (const other of await readdir(directory)) {
    if (other === identity) continue;
    const match = /^(\d+)-[0-9a-f-]{36}$/u.exec(other);
    if (!match) throw new Error("Invalid managed tools lock claim");
    const claim = path.join(directory, other);
    try {
      process.kill(Number(match[1]), 0);
    } catch (error) {
      if (error.code === "ESRCH") {
        await rm(claim, { recursive: true, force: true });
        continue;
      }
      if (error.code !== "EPERM") throw error;
      // EPERM means the PID exists but belongs to another user. The lock
      // directory and every claim in it are this user's (0o700), so a
      // foreign-UID PID can only be one of our own stale claims whose PID
      // the kernel has since reused: reclaim it on POSIX. On Windows libuv
      // maps an OpenProcess ERROR_ACCESS_DENIED to EPERM, which also happens
      // for a *live* process the caller cannot open (e.g. this user's own
      // elevated "Run as administrator" run holding the lock while a
      // non-elevated run contends), so we must not reclaim an EPERM claim
      // there: leave it contended and fall through to the bakery timeout to
      // preserve mutual exclusion. A foreign-owned claim directory, should
      // one exist, is left in place and just keeps the lock contended.
      const claimStat = await stat(claim).catch(() => undefined);
      if (
        claimStat !== undefined &&
        // Windows has no process.getuid at all; the typeof guard keeps it on
        // the contended path above instead of crashing on the uid check.
        typeof process.getuid === "function" &&
        claimStat.uid === process.getuid()
      ) {
        await rm(claim, { recursive: true, force: true });
        continue;
      }
    }
    let ticket;
    try {
      ticket = Number(await readFile(path.join(claim, "ticket"), "utf8"));
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
      // The claim may have finished since readdir, or still be selecting.
      try {
        await readdir(claim);
      } catch (error) {
        if (error.code === "ENOENT") continue;
        throw error;
      }
      ticket = null;
    }
    if (ticket !== null && (!Number.isSafeInteger(ticket) || ticket < 1))
      throw new Error("Invalid managed tools lock ticket");
    claims.push({ identity: other, ticket });
  }
  return claims;
}
