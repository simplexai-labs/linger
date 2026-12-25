import { createHash } from "node:crypto";
import { constants as fsConstants, type Stats } from "node:fs";
import { lstat, open, readdir } from "node:fs/promises";
import path from "node:path";

import { translator, type Translate } from "../i18n/language.js";
import { windowsUpdateMessages } from "./windows-install-layout.messages.js";

export const WINDOWS_UNINSTALLER_FILE = "Uninstall Linger.exe";
export const WINDOWS_CURRENT_POINTER_FILE = "current.json";
export const WINDOWS_PENDING_LAUNCHER_SWAP_FILE = "pending-launcher-swap.json";
export const WINDOWS_APPLY_RESULT_FILE = "update-apply-result.json";
export const WINDOWS_LEGACY_EXE_PREFIX = ".linger-legacy-exe-";

const APP_VERSION_DIR_PATTERN = /^app-[0-9A-Za-z][0-9A-Za-z._-]*$/;
const PROMOTED_COLLISION_SUFFIX_PATTERN = /^-\d{10,}(?:-\d+)?$/;
const SHA256_HEX_PATTERN = /^[0-9a-f]{64}$/i;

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

export type WindowsInstallLayout =
  | {
      readonly layout: "versioned";
      readonly installDir: string;
      readonly versionDir: string;
      readonly launcherPath: string;
    }
  | {
      readonly layout: "flat";
      readonly installDir: string;
      readonly launcherPath: string;
    };

export interface WindowsCurrentPointer {
  readonly schema: 1;
  readonly version: string;
  readonly dir: string;
}

export interface WindowsPendingLauncherSwap {
  readonly schema: 1;
  readonly version: string;
  readonly sourceRel: string;
  readonly sha256: string;
}

export interface WindowsLockingProcess {
  readonly pid: number;
  readonly appName?: string;
  readonly serviceName?: string;
  readonly appType?: string;
}

export interface WindowsApplyFailureReceipt {
  readonly schema: 1;
  readonly version: string;
  readonly stage: string;
  readonly errorCode: "locked" | "disk_full" | "permission" | "unknown";
  readonly error: string;
  readonly lockingProcesses: readonly WindowsLockingProcess[];
  readonly occurredAt?: string;
  readonly logPath?: string;
  readonly stagedDir?: string;
  readonly archivePath?: string;
  readonly stagedSha256?: string;
  readonly stagedTreeSha256?: string;
  readonly rollbackFailed?: boolean;
  readonly rollbackError?: string;
}

/**
 * Reports whether `candidateDir` is a direct `app-<version>` (or timestamped
 * collision `app-<version>-<ts>[-<n>]`) child directory inside `installDir`
 * matching `version`.
 */
export function isWindowsPromotedVersionDirFor(
  candidateDir: string,
  installDir: string,
  version: string,
  normalizePath: (value: string) => string = (value) =>
    path.resolve(value).toLowerCase(),
): boolean {
  if (!candidateDir || !installDir || !version) return false;
  const parent = path.dirname(candidateDir);
  if (normalizePath(parent) !== normalizePath(installDir)) return false;
  const name = path.basename(candidateDir);
  if (!isWindowsAppVersionDirName(name)) return false;
  const prefix = `app-${version}`;
  if (name === prefix) return true;
  if (!name.startsWith(prefix)) return false;
  return PROMOTED_COLLISION_SUFFIX_PATTERN.test(name.slice(prefix.length));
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

interface StagedTreeEntry {
  readonly kind: "dir" | "file";
  readonly rel: string;
  readonly fullPath: string;
  readonly size: number;
  readonly fileSlot: number;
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
      let dirStat: Awaited<ReturnType<typeof lstat>>;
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
      let entryStat: Awaited<ReturnType<typeof lstat>>;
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

export function isWindowsAppVersionDirName(name: string): boolean {
  if (!APP_VERSION_DIR_PATTERN.test(name)) return false;
  return !name.includes("..") && !name.includes("/") && !name.includes("\\");
}

/**
 * Resolves whether a Windows Electron executable belongs to a versioned
 * (`<installDir>\app-<version>\Linger.exe`) or legacy flat
 * (`<installDir>\Linger.exe`) NSIS installation. Portable zips have no
 * `Uninstall Linger.exe` and return `undefined`.
 */
export function parseWindowsInstallLayout(
  execPath: string,
  exists: (file: string) => boolean,
): WindowsInstallLayout | undefined {
  const execDir = path.win32.dirname(execPath);
  const execDirName = path.win32.basename(execDir);
  if (isWindowsAppVersionDirName(execDirName)) {
    const parentDir = path.win32.dirname(execDir);
    if (
      parentDir !== execDir &&
      exists(path.win32.join(parentDir, WINDOWS_UNINSTALLER_FILE))
    ) {
      return {
        layout: "versioned",
        installDir: parentDir,
        versionDir: execDir,
        launcherPath: path.win32.join(parentDir, "Linger.exe"),
      };
    }
  }
  if (exists(path.win32.join(execDir, WINDOWS_UNINSTALLER_FILE))) {
    return {
      layout: "flat",
      installDir: execDir,
      launcherPath: execPath,
    };
  }
  return undefined;
}

export function parseCurrentPointer(
  raw: string,
): WindowsCurrentPointer | undefined {
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown>;
    if (
      !parsed ||
      typeof parsed !== "object" ||
      parsed.schema !== 1 ||
      typeof parsed.version !== "string" ||
      !parsed.version.trim() ||
      typeof parsed.dir !== "string" ||
      !isWindowsAppVersionDirName(parsed.dir)
    ) {
      return undefined;
    }
    return {
      schema: 1,
      version: parsed.version.trim(),
      dir: parsed.dir,
    };
  } catch {
    return undefined;
  }
}

export function parsePendingLauncherSwap(
  raw: string,
): WindowsPendingLauncherSwap | undefined {
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown>;
    if (
      !parsed ||
      typeof parsed !== "object" ||
      parsed.schema !== 1 ||
      typeof parsed.version !== "string" ||
      !parsed.version.trim() ||
      typeof parsed.sourceRel !== "string" ||
      !parsed.sourceRel.trim() ||
      typeof parsed.sha256 !== "string" ||
      !SHA256_HEX_PATTERN.test(parsed.sha256.trim())
    ) {
      return undefined;
    }
    const rel = parsed.sourceRel.trim();
    if (path.win32.isAbsolute(rel) || rel.includes("..")) return undefined;
    const segments = rel.split(/[\\/]+/).filter(Boolean);
    if (segments.length < 2 || !isWindowsAppVersionDirName(segments[0]!)) {
      return undefined;
    }
    return {
      schema: 1,
      version: parsed.version.trim(),
      sourceRel: rel,
      sha256: parsed.sha256.trim().toLowerCase(),
    };
  } catch {
    return undefined;
  }
}

export function parseApplyFailureReceipt(
  raw: string,
): WindowsApplyFailureReceipt | undefined {
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown>;
    if (
      !parsed ||
      typeof parsed !== "object" ||
      parsed.schema !== 1 ||
      typeof parsed.version !== "string" ||
      !parsed.version.trim() ||
      typeof parsed.stage !== "string" ||
      !parsed.stage.trim()
    ) {
      return undefined;
    }
    const rawCode =
      typeof parsed.errorCode === "string" ? parsed.errorCode : "unknown";
    const errorCode: WindowsApplyFailureReceipt["errorCode"] =
      rawCode === "locked" ||
      rawCode === "disk_full" ||
      rawCode === "permission"
        ? rawCode
        : "unknown";
    const lockingProcesses: WindowsLockingProcess[] = [];
    if (Array.isArray(parsed.lockingProcesses)) {
      for (const item of parsed.lockingProcesses) {
        if (!item || typeof item !== "object") continue;
        const record = item as Record<string, unknown>;
        const pid = typeof record.pid === "number" ? record.pid : 0;
        const appName =
          typeof record.appName === "string" ? record.appName.trim() : "";
        const serviceName =
          typeof record.serviceName === "string"
            ? record.serviceName.trim()
            : "";
        const appType =
          typeof record.appType === "string" ? record.appType.trim() : "";
        if (pid > 0 || appName || serviceName) {
          lockingProcesses.push({
            pid,
            ...(appName ? { appName } : {}),
            ...(serviceName ? { serviceName } : {}),
            ...(appType ? { appType } : {}),
          });
        }
      }
    }
    const stagedDir =
      typeof parsed.stagedDir === "string" && parsed.stagedDir.trim()
        ? parsed.stagedDir.trim()
        : undefined;
    const archivePath =
      typeof parsed.archivePath === "string" && parsed.archivePath.trim()
        ? parsed.archivePath.trim()
        : undefined;
    const stagedSha256 =
      typeof parsed.stagedSha256 === "string" &&
      SHA256_HEX_PATTERN.test(parsed.stagedSha256.trim())
        ? parsed.stagedSha256.trim().toLowerCase()
        : undefined;
    const stagedTreeSha256 =
      typeof parsed.stagedTreeSha256 === "string" &&
      SHA256_HEX_PATTERN.test(parsed.stagedTreeSha256.trim())
        ? parsed.stagedTreeSha256.trim().toLowerCase()
        : undefined;
    const rollbackFailed = parsed.rollbackFailed === true;
    const rollbackError =
      typeof parsed.rollbackError === "string" && parsed.rollbackError.trim()
        ? parsed.rollbackError.trim()
        : undefined;
    return {
      schema: 1,
      version: parsed.version.trim(),
      stage: parsed.stage.trim(),
      errorCode,
      error: typeof parsed.error === "string" ? parsed.error : "",
      lockingProcesses,
      ...(typeof parsed.occurredAt === "string"
        ? { occurredAt: parsed.occurredAt }
        : {}),
      ...(typeof parsed.logPath === "string" && parsed.logPath.trim()
        ? { logPath: parsed.logPath.trim() }
        : {}),
      ...(stagedDir ? { stagedDir } : {}),
      ...(archivePath ? { archivePath } : {}),
      ...(stagedSha256 ? { stagedSha256 } : {}),
      ...(stagedTreeSha256 ? { stagedTreeSha256 } : {}),
      ...(rollbackFailed ? { rollbackFailed: true } : {}),
      ...(rollbackError ? { rollbackError } : {}),
    };
  } catch {
    return undefined;
  }
}

export function formatWindowsApplyFailureMessage(
  receipt: WindowsApplyFailureReceipt,
  t: Translate = translator("en"),
): string {
  const version = receipt.version;
  if (receipt.errorCode === "disk_full") {
    return t(windowsUpdateMessages.applyFailedDiskFull, { version });
  }
  if (receipt.errorCode === "locked") {
    const names: string[] = [];
    const seen = new Set<string>();
    for (const proc of receipt.lockingProcesses) {
      const label = (proc.appName || proc.serviceName || "").trim();
      if (!label) continue;
      const key = label.toLowerCase();
      if (seen.has(key)) continue;
      seen.add(key);
      names.push(label);
      if (names.length >= 3) break;
    }
    if (names.length > 0) {
      return t(windowsUpdateMessages.applyFailedLockedWithApps, {
        version,
        apps: names.join(", "),
      });
    }
    return t(windowsUpdateMessages.applyFailedLocked, { version });
  }
  if (receipt.errorCode === "permission") {
    return t(windowsUpdateMessages.applyFailedPermission, { version });
  }
  return t(windowsUpdateMessages.applyFailedGeneric, { version });
}

const LEGACY_FLAT_ROOT_ENTRIES = new Set([
  "locales",
  "swiftshader",
  "chrome_100_percent.pak",
  "chrome_200_percent.pak",
  "d3dcompiler_47.dll",
  "ffmpeg.dll",
  "icudtl.dat",
  "libegl.dll",
  "libglesv2.dll",
  "license",
  "resources.pak",
  "snapshot_blob.bin",
  "v8_context_snapshot.bin",
  "vk_swiftshader.dll",
  "vk_swiftshader_icd.json",
  "vulkan-1.dll",
]);

export const WINDOWS_LEGACY_FLAT_RESOURCE_SUBDIRS = [
  "cli",
  "computer",
  "runtime",
  "launcher",
  "linger.ico",
] as const;

export function isWindowsLegacyFlatRootCleanupCandidate(name: string): boolean {
  const lower = name.toLowerCase();
  if (lower.startsWith(WINDOWS_LEGACY_EXE_PREFIX)) return true;
  if (LEGACY_FLAT_ROOT_ENTRIES.has(lower)) return true;
  return (
    lower.endsWith(".dll") ||
    lower.endsWith(".pak") ||
    lower.endsWith(".bin") ||
    lower.endsWith(".dat")
  );
}

export interface LoginItemController {
  getLoginItemSettings(options?: {
    readonly path?: string;
    readonly args?: string[];
  }): { readonly openAtLogin: boolean };
  setLoginItemSettings(settings: {
    readonly openAtLogin: boolean;
    readonly path?: string;
    readonly args?: string[];
  }): void;
}

export interface DesktopLoginItemAdapter {
  readonly get: () => boolean;
  readonly set: (on: boolean) => void;
  readonly reconcile: () => boolean;
}

/**
 * Pins Windows "Open at login" (HKCU\...\Run) to the stable outer thin
 * launcher (`<installDir>\Linger.exe`) on versioned installations so auto-start
 * never breaks after an old `app-<version>` directory is garbage-collected.
 */
export function createDesktopLoginItemAdapter(options: {
  readonly platform: NodeJS.Platform;
  readonly execPath: string;
  readonly stableLauncherPath?: string;
  readonly app: LoginItemController;
}): DesktopLoginItemAdapter {
  const args = ["--background"];
  const useStablePath =
    options.platform === "win32" &&
    options.stableLauncherPath !== undefined &&
    options.stableLauncherPath.toLowerCase() !== options.execPath.toLowerCase();
  const targetPath = useStablePath ? options.stableLauncherPath : undefined;

  return {
    get: () =>
      targetPath
        ? options.app.getLoginItemSettings({ path: targetPath, args })
            .openAtLogin ||
          options.app.getLoginItemSettings({ path: options.execPath, args })
            .openAtLogin
        : options.app.getLoginItemSettings().openAtLogin,
    set: (on) => {
      if (targetPath) {
        options.app.setLoginItemSettings({
          openAtLogin: on,
          path: targetPath,
          args,
        });
        // Clear any stale per-version app-<ver>\Linger.exe Run entry.
        if (
          options.app.getLoginItemSettings({ path: options.execPath, args })
            .openAtLogin
        ) {
          options.app.setLoginItemSettings({
            openAtLogin: false,
            path: options.execPath,
            args,
          });
        }
        return;
      }
      options.app.setLoginItemSettings({ openAtLogin: on, args });
    },
    reconcile: () => {
      if (!targetPath) return false;
      const stale = options.app.getLoginItemSettings({
        path: options.execPath,
        args,
      }).openAtLogin;
      if (!stale) return false;
      options.app.setLoginItemSettings({
        openAtLogin: true,
        path: targetPath,
        args,
      });
      options.app.setLoginItemSettings({
        openAtLogin: false,
        path: options.execPath,
        args,
      });
      return true;
    },
  };
}
