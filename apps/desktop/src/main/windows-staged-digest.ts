import { createHash } from "node:crypto";
import { constants as fsConstants, type Stats } from "node:fs";
import { lstat, open, readdir } from "node:fs/promises";
import path from "node:path";

export const DEFAULT_WINDOWS_TREE_HASH_CONCURRENCY = 16;
const MAX_WINDOWS_TREE_HASH_CONCURRENCY = 64;
const HASH_IO_BUFFER_BYTES = 256 * 1024;
const OPEN_NOFOLLOW_FLAGS =
  process.platform === "win32"
    ? fsConstants.O_RDONLY
    : fsConstants.O_RDONLY | (fsConstants.O_NOFOLLOW ?? 0);

/**
 * Relative POSIX paths of the critical Windows boot/helper payload files
 * verified by Desktop in fast preflight before spawning `apply-windows-update`.
 * The detached Go apply helper verifies the full directory tree (`treeSha256`)
 * in parallel immediately before atomic promotion.
 */
export const WINDOWS_STAGED_HELPER_REL_PATH =
  "resources/computer/linger-computer-daemon.exe";
export const WINDOWS_STAGED_CRITICAL_FILES = [
  "Linger.exe",
  WINDOWS_STAGED_HELPER_REL_PATH,
  "resources/launcher/Linger.exe",
  "resources/app/package.json",
  "resources/app/dist/main/index.mjs",
] as const;

const CRITICAL_PARENT_DIRS = [
  "resources",
  "resources/computer",
  "resources/launcher",
  "resources/app",
  "resources/app/dist",
  "resources/app/dist/main",
] as const;

export interface WindowsStagedTreeHashOptions {
  readonly concurrency?: number;
}

export interface WindowsStagedDigests {
  readonly treeSha256: string;
  readonly criticalSha256: string;
  readonly helperSha256?: string;
  readonly fileCount: number;
  readonly totalBytes: number;
}

interface StagedTreeEntry {
  readonly kind: "dir" | "file";
  readonly rel: string;
  readonly fullPath: string;
  readonly size: number;
  readonly fileSlot: number;
}

const compareCodeUnits = (a: string, b: string): number =>
  a < b ? -1 : a > b ? 1 : 0;

function resolveTreeHashConcurrency(
  options?: WindowsStagedTreeHashOptions,
): number {
  const requested = options?.concurrency;
  if (
    typeof requested === "number" &&
    Number.isFinite(requested) &&
    requested >= 1
  ) {
    return Math.min(MAX_WINDOWS_TREE_HASH_CONCURRENCY, Math.floor(requested));
  }
  return DEFAULT_WINDOWS_TREE_HASH_CONCURRENCY;
}

async function hashFileSha256WithBuffer(
  filePath: string,
  expectedSize: number,
  entryRel: string,
  buffer: Buffer,
): Promise<string> {
  const fh = await open(filePath, OPEN_NOFOLLOW_FLAGS);
  try {
    const fdStat = await fh.stat();
    if (!fdStat.isFile()) {
      throw new Error(`Staged update contains unsupported entry: ${entryRel}`);
    }
    if (fdStat.size !== expectedSize) {
      throw new Error(`Staged update file changed while hashing: ${entryRel}`);
    }
    const hash = createHash("sha256");
    let totalBytes = 0;
    while (true) {
      const { bytesRead } = await fh.read(buffer, 0, buffer.length, null);
      if (bytesRead === 0) break;
      totalBytes += bytesRead;
      if (totalBytes > expectedSize) {
        throw new Error(
          `Staged update file changed while hashing: ${entryRel}`,
        );
      }
      hash.update(
        bytesRead === buffer.length ? buffer : buffer.subarray(0, bytesRead),
      );
    }
    if (totalBytes !== expectedSize) {
      throw new Error(`Staged update file changed while hashing: ${entryRel}`);
    }
    return hash.digest("hex");
  } finally {
    await fh.close();
  }
}

/**
 * Computes the SHA-256 digest of a single regular, non-symlink file.
 * Used to authenticate the copied Windows update helper immediately before
 * spawning it.
 */
export async function computeWindowsFileSha256(
  filePath: string,
): Promise<string> {
  const entryStat = await lstat(filePath);
  if (entryStat.isSymbolicLink() || !entryStat.isFile()) {
    throw new Error(`Staged update file is not a regular file: ${filePath}`);
  }
  const buffer = Buffer.allocUnsafe(HASH_IO_BUFFER_BYTES);
  return hashFileSha256WithBuffer(
    filePath,
    entryStat.size,
    path.basename(filePath),
    buffer,
  );
}

function formatCriticalDigestFromMap(
  entries: ReadonlyMap<
    string,
    { readonly size: number; readonly sha256: string }
  >,
): { readonly criticalSha256: string; readonly helperSha256?: string } {
  const criticalHash = createHash("sha256");
  let helperSha256: string | undefined;
  for (const rel of WINDOWS_STAGED_CRITICAL_FILES) {
    const match =
      entries.get(rel) ??
      (process.platform === "win32"
        ? entries.get(rel.toLowerCase())
        : undefined);
    if (match) {
      criticalHash.update(
        `F\t${JSON.stringify(rel)}\t${match.size}\t${match.sha256}\n`,
      );
      if (rel === WINDOWS_STAGED_HELPER_REL_PATH) {
        helperSha256 = match.sha256;
      }
    } else {
      criticalHash.update(`M\t${JSON.stringify(rel)}\n`);
    }
  }
  return {
    criticalSha256: criticalHash.digest("hex"),
    ...(helperSha256 ? { helperSha256 } : {}),
  };
}

/**
 * Computes in a single bounded-concurrency pass:
 * - `treeSha256`: deterministic SHA-256 covering the full directory tree and
 *   every file's contents (exact canonical wire format shared with Go's
 *   `winupdate.ComputeStagedTreeSHA256`),
 * - `criticalSha256`: deterministic SHA-256 covering the critical boot/helper
 *   entrypoints (`WINDOWS_STAGED_CRITICAL_FILES`) for fast apply-time preflight,
 * - `helperSha256`: SHA-256 of `resources/computer/linger-computer-daemon.exe`.
 *
 * Fails closed on any symlink/reparse point, unsupported entry, or mid-hash
 * size change.
 */
export async function computeWindowsStagedDigests(
  rootDir: string,
  options?: WindowsStagedTreeHashOptions,
): Promise<WindowsStagedDigests> {
  const rootStat = await lstat(rootDir);
  if (rootStat.isSymbolicLink() || !rootStat.isDirectory()) {
    throw new Error(`Staged update root is not a real directory: ${rootDir}`);
  }
  const concurrency = resolveTreeHashConcurrency(options);
  const orderedEntries: StagedTreeEntry[] = [];
  const fileEntries: StagedTreeEntry[] = [];
  let totalBytes = 0;

  const walk = async (dir: string, relPrefix: string): Promise<void> => {
    const dirents = await readdir(dir, { withFileTypes: true });
    dirents.sort((a, b) => compareCodeUnits(a.name, b.name));
    const stats = new Array<Stats>(dirents.length);
    let nextStat = 0;
    const statWorkers = Math.min(concurrency, dirents.length);
    const runStatWorker = async (): Promise<void> => {
      while (true) {
        const idx = nextStat++;
        if (idx >= dirents.length) return;
        const dirent = dirents[idx]!;
        const entryRel = relPrefix
          ? `${relPrefix}/${dirent.name}`
          : dirent.name;
        if (dirent.isSymbolicLink()) {
          throw new Error(`Staged update contains symbolic link: ${entryRel}`);
        }
        const entryStat = await lstat(path.join(dir, dirent.name));
        if (entryStat.isSymbolicLink()) {
          throw new Error(`Staged update contains symbolic link: ${entryRel}`);
        }
        stats[idx] = entryStat;
      }
    };
    if (statWorkers > 0) {
      await Promise.all(
        Array.from({ length: statWorkers }, () => runStatWorker()),
      );
    }

    for (let i = 0; i < dirents.length; i++) {
      const name = dirents[i]!.name;
      const fullPath = path.join(dir, name);
      const entryRel = relPrefix ? `${relPrefix}/${name}` : name;
      const entryStat = stats[i]!;
      if (entryStat.isDirectory()) {
        orderedEntries.push({
          kind: "dir",
          rel: entryRel,
          fullPath,
          size: 0,
          fileSlot: -1,
        });
        await walk(fullPath, entryRel);
      } else if (entryStat.isFile()) {
        const fileSlot = fileEntries.length;
        const entry: StagedTreeEntry = {
          kind: "file",
          rel: entryRel,
          fullPath,
          size: entryStat.size,
          fileSlot,
        };
        orderedEntries.push(entry);
        fileEntries.push(entry);
        totalBytes += entryStat.size;
      } else {
        throw new Error(
          `Staged update contains unsupported entry: ${entryRel}`,
        );
      }
    }
  };
  await walk(rootDir, "");

  const fileHashes = new Array<string>(fileEntries.length);
  let nextFile = 0;
  let firstError: unknown;
  const workerCount = Math.min(concurrency, fileEntries.length);
  const runHashWorker = async (): Promise<void> => {
    const buffer = Buffer.allocUnsafe(HASH_IO_BUFFER_BYTES);
    while (firstError === undefined) {
      const idx = nextFile++;
      if (idx >= fileEntries.length) return;
      const entry = fileEntries[idx]!;
      try {
        fileHashes[idx] = await hashFileSha256WithBuffer(
          entry.fullPath,
          entry.size,
          entry.rel,
          buffer,
        );
      } catch (error) {
        if (firstError === undefined) firstError = error;
        return;
      }
    }
  };
  if (workerCount > 0) {
    await Promise.all(
      Array.from({ length: workerCount }, () => runHashWorker()),
    );
  }
  if (firstError !== undefined) {
    throw firstError;
  }

  const criticalRelSet = new Set<string>(
    process.platform === "win32"
      ? WINDOWS_STAGED_CRITICAL_FILES.map((rel) => rel.toLowerCase())
      : WINDOWS_STAGED_CRITICAL_FILES,
  );
  const criticalEntries = new Map<
    string,
    { readonly size: number; readonly sha256: string }
  >();
  const treeHash = createHash("sha256");
  for (const entry of orderedEntries) {
    if (entry.kind === "dir") {
      treeHash.update(`D\t${JSON.stringify(entry.rel)}\n`);
    } else {
      const fileSha256 = fileHashes[entry.fileSlot]!;
      treeHash.update(
        `F\t${JSON.stringify(entry.rel)}\t${entry.size}\t${fileSha256}\n`,
      );
      const key =
        process.platform === "win32" ? entry.rel.toLowerCase() : entry.rel;
      if (criticalRelSet.has(key)) {
        criticalEntries.set(entry.rel, {
          size: entry.size,
          sha256: fileSha256,
        });
        if (process.platform === "win32") {
          criticalEntries.set(key, { size: entry.size, sha256: fileSha256 });
        }
      }
    }
  }

  const { criticalSha256, helperSha256 } =
    formatCriticalDigestFromMap(criticalEntries);
  return {
    treeSha256: treeHash.digest("hex"),
    criticalSha256,
    ...(helperSha256 ? { helperSha256 } : {}),
    fileCount: fileEntries.length,
    totalBytes,
  };
}

/**
 * Computes a deterministic SHA-256 digest covering the full directory tree and
 * file contents of a staged Windows update directory using bounded concurrency.
 * Fails closed on any symlink/reparse point or unsupported entry so locally
 * modified or substituted files inside `stagedDir` can never be promoted.
 */
export async function computeWindowsStagedTreeSha256(
  rootDir: string,
  options?: WindowsStagedTreeHashOptions,
): Promise<string> {
  return (await computeWindowsStagedDigests(rootDir, options)).treeSha256;
}

/**
 * Computes the fast critical-boot preflight SHA-256 covering only
 * `WINDOWS_STAGED_CRITICAL_FILES` (<= 5 files) without scanning runtime trees.
 * Matches `computeWindowsStagedDigests(rootDir).criticalSha256` exactly and
 * fails closed on symlinks along the root, intermediate directories, or target
 * files.
 */
export async function computeWindowsStagedCriticalSha256(
  rootDir: string,
): Promise<string> {
  const rootStat = await lstat(rootDir);
  if (rootStat.isSymbolicLink() || !rootStat.isDirectory()) {
    throw new Error(`Staged update root is not a real directory: ${rootDir}`);
  }
  await Promise.all(
    CRITICAL_PARENT_DIRS.map(async (relDir) => {
      const fullDir = path.join(rootDir, ...relDir.split("/"));
      let dirStat: Stats;
      try {
        dirStat = await lstat(fullDir);
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code === "ENOENT") return;
        throw error;
      }
      if (dirStat.isSymbolicLink() || !dirStat.isDirectory()) {
        throw new Error(`Staged update contains invalid directory: ${relDir}`);
      }
    }),
  );

  const criticalEntries = new Map<
    string,
    { readonly size: number; readonly sha256: string }
  >();
  await Promise.all(
    WINDOWS_STAGED_CRITICAL_FILES.map(async (rel) => {
      const fullPath = path.join(rootDir, ...rel.split("/"));
      let entryStat: Stats;
      try {
        entryStat = await lstat(fullPath);
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code === "ENOENT") return;
        throw error;
      }
      if (entryStat.isSymbolicLink()) {
        throw new Error(`Staged update contains symbolic link: ${rel}`);
      }
      if (!entryStat.isFile()) {
        throw new Error(`Staged update contains unsupported entry: ${rel}`);
      }
      const buffer = Buffer.allocUnsafe(HASH_IO_BUFFER_BYTES);
      const sha256 = await hashFileSha256WithBuffer(
        fullPath,
        entryStat.size,
        rel,
        buffer,
      );
      criticalEntries.set(rel, { size: entryStat.size, sha256 });
    }),
  );
  return formatCriticalDigestFromMap(criticalEntries).criticalSha256;
}
