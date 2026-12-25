import { randomUUID } from "node:crypto";
import {
  lstat,
  mkdir,
  readFile,
  readdir,
  realpath,
  rm,
  writeFile,
} from "node:fs/promises";
import path from "node:path";

import { renameRetrying } from "@linger/local-installation/fs-retry";
import { sha256Hex } from "@linger/service-kit/node";

import {
  WINDOWS_CURRENT_POINTER_FILE,
  WINDOWS_LAUNCHER_REL_PARTS,
  WINDOWS_LEGACY_FLAT_RESOURCE_SUBDIRS,
  WINDOWS_LEGACY_INSTALLER_SCRIPT_REL_PARTS,
  WINDOWS_LEGACY_INSTALLER_STUB_CONTENT,
  isWindowsAppVersionDirName,
  isWindowsLegacyFlatRootCleanupCandidate,
  parseCurrentPointer,
} from "./windows-install-layout.js";

export interface WindowsVersionedGcLogger {
  info(event: string, fields?: Record<string, unknown>): void;
  warn(event: string, fields?: Record<string, unknown>): void;
}

export interface WindowsVersionedGcOptions {
  readonly installDir: string;
  readonly runningVersionDir?: string;
  readonly protectedDirs?: ReadonlySet<string>;
  readonly platform?: NodeJS.Platform;
  readonly renameFn?: (from: string, to: string) => Promise<void>;
  readonly log?: WindowsVersionedGcLogger;
}

export interface OuterLauncherSyncResult {
  readonly confirmed: boolean;
  readonly swapped: boolean;
}

function normalizePath(target: string, platform: NodeJS.Platform): string {
  const resolved = path.resolve(target);
  return platform === "win32" ? resolved.toLowerCase() : resolved;
}

function rmOptions(recursive = false): {
  recursive?: boolean;
  force: true;
  maxRetries: number;
  retryDelay: number;
} {
  return {
    ...(recursive ? { recursive: true } : {}),
    force: true,
    maxRetries: 4,
    retryDelay: 50,
  };
}

async function readRegularFileWithSha256(
  filePath: string,
  expectedSize?: number,
): Promise<{ readonly bytes: Buffer; readonly sha256: string } | undefined> {
  try {
    const info = await lstat(filePath);
    if (!info.isFile() || info.isSymbolicLink()) return undefined;
    // Avoid reading an ~180 MB legacy flat Electron binary into memory when
    // checking whether outer Linger.exe already matches the ~2-3 MB thin
    // launcher.
    if (expectedSize !== undefined && info.size !== expectedSize) {
      return undefined;
    }
    const bytes = await readFile(filePath);
    if (expectedSize !== undefined && bytes.length !== expectedSize) {
      return undefined;
    }
    return { bytes, sha256: sha256Hex(bytes) };
  } catch {
    return undefined;
  }
}

type SafeDirStatus = "ok" | "missing" | "unsafe";

async function inspectSafeDirSegment(
  dirPath: string,
  expectedRealPath: string,
  platform: NodeJS.Platform,
): Promise<SafeDirStatus> {
  let info;
  try {
    info = await lstat(dirPath);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return "missing";
    return "unsafe";
  }
  if (info.isSymbolicLink() || !info.isDirectory()) return "unsafe";
  try {
    const resolved = await realpath(dirPath);
    if (
      normalizePath(resolved, platform) !==
      normalizePath(expectedRealPath, platform)
    ) {
      return "unsafe";
    }
  } catch {
    return "unsafe";
  }
  return "ok";
}

async function isSafeRegularOrMissingFile(
  filePath: string,
  expectedParentRealPath: string,
  platform: NodeJS.Platform,
): Promise<boolean> {
  let info;
  try {
    info = await lstat(filePath);
  } catch (error) {
    return (error as NodeJS.ErrnoException).code === "ENOENT";
  }
  if (info.isSymbolicLink() || !info.isFile()) return false;
  try {
    const resolved = await realpath(filePath);
    return (
      normalizePath(path.dirname(resolved), platform) ===
      normalizePath(expectedParentRealPath, platform)
    );
  } catch {
    return false;
  }
}

async function verifyInstallDirRoot(
  installDir: string,
  platform: NodeJS.Platform,
): Promise<string | undefined> {
  const resolvedInstall = path.resolve(installDir);
  const parentDir = path.dirname(resolvedInstall);
  if (parentDir === resolvedInstall) return undefined;
  let info;
  try {
    info = await lstat(resolvedInstall);
  } catch {
    return undefined;
  }
  if (info.isSymbolicLink() || !info.isDirectory()) return undefined;
  try {
    const [parentReal, realInstallDir] = await Promise.all([
      realpath(parentDir),
      realpath(resolvedInstall),
    ]);
    const expectedReal = path.join(parentReal, path.basename(resolvedInstall));
    if (
      normalizePath(realInstallDir, platform) !==
      normalizePath(expectedReal, platform)
    ) {
      return undefined;
    }
    return realInstallDir;
  } catch {
    return undefined;
  }
}

async function sweepLegacyResourcesApp(
  installDir: string,
  platform: NodeJS.Platform,
  log?: WindowsVersionedGcLogger,
): Promise<boolean> {
  const realInstallDir = await verifyInstallDirRoot(installDir, platform);
  if (!realInstallDir) {
    log?.warn("update.cleanup_skipped_unsafe_path", { path: "." });
    return false;
  }

  // Dir chain from installDir -> resources -> app -> dist -> installer.
  const dirSegments = WINDOWS_LEGACY_INSTALLER_SCRIPT_REL_PARTS.slice(0, -1);
  const stubName =
    WINDOWS_LEGACY_INSTALLER_SCRIPT_REL_PARTS[
      WINDOWS_LEGACY_INSTALLER_SCRIPT_REL_PARTS.length - 1
    ]!;

  // Phase 1: verify every existing segment from installDir -> dirname(stubPath)
  // (and stubPath itself if present) is a real non-symlink/non-junction entry
  // resolving inside realInstallDir. Abort the entire cleanup on any symlink,
  // junction, or reparse redirect so GC can never delete or write outside
  // installDir.
  let cur = installDir;
  let expectedReal = realInstallDir;
  for (let i = 0; i < dirSegments.length; i++) {
    const segment = dirSegments[i]!;
    cur = path.join(cur, segment);
    expectedReal = path.join(expectedReal, segment);
    const status = await inspectSafeDirSegment(cur, expectedReal, platform);
    if (status === "unsafe") {
      log?.warn("update.cleanup_skipped_unsafe_path", {
        path: path.relative(installDir, cur),
      });
      return false;
    }
    if (status === "missing") {
      // If `resources` or `resources/app` does not exist, there is no legacy
      // flat `resources/app` tree to sweep.
      if (i < 2) return true;
      break;
    }
  }

  const stubParent = path.join(installDir, ...dirSegments);
  const expectedStubParentReal = path.join(realInstallDir, ...dirSegments);
  const stubPath = path.join(stubParent, stubName);
  const parentStatusBefore = await inspectSafeDirSegment(
    stubParent,
    expectedStubParentReal,
    platform,
  );
  if (parentStatusBefore === "unsafe") return false;
  if (
    parentStatusBefore === "ok" &&
    !(await isSafeRegularOrMissingFile(
      stubPath,
      expectedStubParentReal,
      platform,
    ))
  ) {
    log?.warn("update.cleanup_skipped_unsafe_path", {
      path: path.relative(installDir, stubPath),
    });
    return false;
  }

  // Phase 2: sweep every child along resources/app -> dist -> installer except
  // the 1-line uninstaller compatibility stub path.
  const keepChain = WINDOWS_LEGACY_INSTALLER_SCRIPT_REL_PARTS.slice(2);
  let cursor = path.join(installDir, "resources", "app");
  let expectedCursorReal = path.join(realInstallDir, "resources", "app");
  for (const keepSegment of keepChain) {
    const status = await inspectSafeDirSegment(
      cursor,
      expectedCursorReal,
      platform,
    );
    if (status === "unsafe") return false;
    if (status === "missing") break;
    const children = await readdir(cursor).catch(() => [] as string[]);
    for (const child of children) {
      if (child.toLowerCase() === keepSegment.toLowerCase()) continue;
      const target = path.join(cursor, child);
      await rm(target, rmOptions(true)).catch((error) => {
        if ((error as NodeJS.ErrnoException).code !== "ENOENT") {
          log?.warn("update.cleanup_failed", {
            path: path.relative(installDir, target),
            error: String(error),
          });
        }
      });
    }
    cursor = path.join(cursor, keepSegment);
    expectedCursorReal = path.join(expectedCursorReal, keepSegment);
  }

  // Phase 3: ensure each directory segment from installDir -> dirname(stubPath)
  // exists without following symlinks/junctions (creating one level at a time
  // and immediately re-verifying), then replace any oversized legacy flat
  // installer.js with the 1-line compat stub.
  cur = installDir;
  expectedReal = realInstallDir;
  for (const segment of dirSegments) {
    cur = path.join(cur, segment);
    expectedReal = path.join(expectedReal, segment);
    let status = await inspectSafeDirSegment(cur, expectedReal, platform);
    if (status === "unsafe") return false;
    if (status === "missing") {
      try {
        await mkdir(cur);
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "EEXIST") {
          log?.warn("update.cleanup_failed", {
            path: path.relative(installDir, cur),
            error: String(error),
          });
          return false;
        }
      }
      status = await inspectSafeDirSegment(cur, expectedReal, platform);
      if (status !== "ok") return false;
    }
  }

  if (
    !(await isSafeRegularOrMissingFile(
      stubPath,
      expectedStubParentReal,
      platform,
    ))
  ) {
    return false;
  }
  const currentStub = await readFile(stubPath, "utf8").catch(() => undefined);
  if (currentStub === WINDOWS_LEGACY_INSTALLER_STUB_CONTENT) return true;
  try {
    if (
      (await inspectSafeDirSegment(
        stubParent,
        expectedStubParentReal,
        platform,
      )) !== "ok" ||
      !(await isSafeRegularOrMissingFile(
        stubPath,
        expectedStubParentReal,
        platform,
      ))
    ) {
      return false;
    }
    await writeFile(stubPath, WINDOWS_LEGACY_INSTALLER_STUB_CONTENT, {
      mode: 0o600,
    });
  } catch (error) {
    log?.warn("update.cleanup_failed", {
      path: path.relative(installDir, stubPath),
      error: String(error),
    });
    return false;
  }
  return true;
}

/**
 * Ensures `<installDir>\Linger.exe` matches the active version directory's
 * bundled thin launcher (`<activeVersionDir>\resources\launcher\Linger.exe`)
 * by direct SHA-256 comparison — never relying on sidecar marker files.
 *
 * Returns `confirmed: true` ONLY when `<installDir>\Linger.exe` is positively
 * verified to have the exact same SHA-256 as the active thin launcher. Callers
 * must gate legacy flat DLL/resource cleanup strictly on `confirmed === true`
 * so a flat Electron binary is never stranded without its runtime files.
 */
export async function syncOuterWindowsLauncher(options: {
  readonly installDir: string;
  readonly activeVersionDir: string;
  readonly version: string;
  readonly platform?: NodeJS.Platform;
  readonly renameFn?: (from: string, to: string) => Promise<void>;
  readonly log?: WindowsVersionedGcLogger;
}): Promise<OuterLauncherSyncResult> {
  const platform = options.platform ?? process.platform;
  if (
    !(await verifyInstallDirRoot(options.installDir, platform)) ||
    !(await verifyInstallDirRoot(options.activeVersionDir, platform))
  ) {
    options.log?.warn("update.cleanup_skipped_unsafe_path", { path: "." });
    return { confirmed: false, swapped: false };
  }
  const doRename =
    options.renameFn ??
    ((from: string, to: string) => renameRetrying(from, to, { platform }));

  const sourcePath = path.join(
    options.activeVersionDir,
    ...WINDOWS_LAUNCHER_REL_PARTS,
  );
  const source = await readRegularFileWithSha256(sourcePath);
  if (!source) {
    options.log?.warn("update.outer_launcher_source_unavailable", {
      version: options.version,
      source: path.basename(options.activeVersionDir),
    });
    return { confirmed: false, swapped: false };
  }

  const destPath = path.join(options.installDir, "Linger.exe");
  const currentOuter = await readRegularFileWithSha256(
    destPath,
    source.bytes.length,
  );
  if (currentOuter && currentOuter.sha256 === source.sha256) {
    return { confirmed: true, swapped: false };
  }

  const tempPath = path.join(
    options.installDir,
    `.Linger-launcher-gc-${randomUUID().slice(0, 8)}.exe`,
  );
  const displacedPath = path.join(
    options.installDir,
    `.Linger-legacy-exe-${Date.now()}`,
  );
  let displaced = false;

  try {
    await writeFile(tempPath, source.bytes, { mode: 0o755 });
    try {
      await doRename(destPath, displacedPath);
      displaced = true;
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    }
    await doRename(tempPath, destPath);
  } catch (error) {
    await rm(tempPath, rmOptions()).catch(() => undefined);
    if (displaced) {
      try {
        await doRename(displacedPath, destPath);
      } catch (restoreError) {
        options.log?.warn("update.outer_launcher_restore_failed", {
          version: options.version,
          error: String(restoreError),
        });
      }
    }
    options.log?.warn("update.outer_launcher_swap_failed", {
      version: options.version,
      error: String(error),
    });
    return { confirmed: false, swapped: false };
  }

  if (displaced) {
    await rm(displacedPath, rmOptions()).catch(() => undefined);
  }

  const verifiedOuter = await readRegularFileWithSha256(
    destPath,
    source.bytes.length,
  );
  if (!verifiedOuter || verifiedOuter.sha256 !== source.sha256) {
    options.log?.warn("update.outer_launcher_verify_failed", {
      version: options.version,
    });
    return { confirmed: false, swapped: false };
  }

  options.log?.info("update.outer_launcher_swapped", {
    version: options.version,
  });
  return { confirmed: true, swapped: true };
}

/**
 * Performs idle startup garbage collection for Windows versioned
 * (`app-<version>`) installations:
 * 1. Validates `current.json` and confirms the active version directory exists
 *    on disk (aborting GC if absent or corrupt so nothing is swept blindly).
 * 2. Directly verifies outer `Linger.exe` against the active version's bundled
 *    thin launcher by SHA-256 and swaps it if outdated or still legacy flat.
 * 3. Sweeps superseded `app-*` folders (always preserving the active pointer
 *    directory, the currently running directory, and any caller-protected dirs).
 * 4. Sweeps legacy flat root files, `resources/{cli,computer,runtime,
 *    launcher,linger.ico}`, and pre-versioned `resources/app` payloads (keeping
 *    only the 1-line `resources/app/dist/installer/installer.js` compat stub)
 *    ONLY after outer `Linger.exe` is positively confirmed to match the active
 *    thin launcher.
 */
export async function cleanupVersionedWindowsInstall(
  options: WindowsVersionedGcOptions,
): Promise<{
  readonly ran: boolean;
  readonly outerConfirmed: boolean;
  readonly sweptLegacyFlat: boolean;
}> {
  const platform = options.platform ?? process.platform;
  // Guard installDir itself BEFORE reading current.json, syncing outer
  // Linger.exe, or running any readdir/rm so a symlinked/junctioned installDir
  // can never redirect writes or deletions outside the real install root.
  const realInstallDir = await verifyInstallDirRoot(
    options.installDir,
    platform,
  );
  if (!realInstallDir) {
    options.log?.warn("update.cleanup_skipped_unsafe_path", { path: "." });
    return { ran: false, outerConfirmed: false, sweptLegacyFlat: false };
  }

  const pointerPath = path.join(
    options.installDir,
    WINDOWS_CURRENT_POINTER_FILE,
  );
  const pointerStat = await lstat(pointerPath).catch(() => undefined);
  if (!pointerStat?.isFile() || pointerStat.isSymbolicLink()) {
    return { ran: false, outerConfirmed: false, sweptLegacyFlat: false };
  }
  const pointerRaw = await readFile(pointerPath, "utf8").catch(() => undefined);
  if (!pointerRaw) {
    return { ran: false, outerConfirmed: false, sweptLegacyFlat: false };
  }
  const pointer = parseCurrentPointer(pointerRaw);
  if (!pointer) {
    return { ran: false, outerConfirmed: false, sweptLegacyFlat: false };
  }

  const activeDirPath = path.join(options.installDir, pointer.dir);
  const activeDirStatus = await inspectSafeDirSegment(
    activeDirPath,
    path.join(realInstallDir, pointer.dir),
    platform,
  );
  if (activeDirStatus !== "ok") {
    return { ran: false, outerConfirmed: false, sweptLegacyFlat: false };
  }
  const activeExe = await lstat(path.join(activeDirPath, "Linger.exe")).catch(
    () => undefined,
  );
  if (!activeExe?.isFile() || activeExe.isSymbolicLink()) {
    return { ran: false, outerConfirmed: false, sweptLegacyFlat: false };
  }

  const protectedDirs = new Set<string>([
    normalizePath(activeDirPath, platform),
  ]);
  if (options.runningVersionDir) {
    protectedDirs.add(normalizePath(options.runningVersionDir, platform));
  }
  if (options.protectedDirs) {
    for (const dir of options.protectedDirs) {
      protectedDirs.add(normalizePath(dir, platform));
    }
  }

  const launcherSync = await syncOuterWindowsLauncher({
    installDir: options.installDir,
    activeVersionDir: activeDirPath,
    version: pointer.version,
    platform,
    ...(options.renameFn ? { renameFn: options.renameFn } : {}),
    ...(options.log ? { log: options.log } : {}),
  });

  const entries = await readdir(options.installDir).catch(() => [] as string[]);
  for (const name of entries) {
    const full = path.join(options.installDir, name);
    const normalized = normalizePath(full, platform);
    if (isWindowsAppVersionDirName(name)) {
      if (protectedDirs.has(normalized)) continue;
      await rm(full, rmOptions(true)).catch((error) => {
        options.log?.warn("update.cleanup_failed", {
          path: name,
          error: String(error),
        });
      });
      continue;
    }
    if (
      launcherSync.confirmed &&
      isWindowsLegacyFlatRootCleanupCandidate(name)
    ) {
      await rm(full, rmOptions(true)).catch((error) => {
        options.log?.warn("update.cleanup_failed", {
          path: name,
          error: String(error),
        });
      });
    }
  }

  if (!launcherSync.confirmed) {
    return { ran: true, outerConfirmed: false, sweptLegacyFlat: false };
  }

  const legacyResources = path.join(options.installDir, "resources");
  const resourcesStatus = await inspectSafeDirSegment(
    legacyResources,
    path.join(realInstallDir, "resources"),
    platform,
  );
  if (resourcesStatus !== "ok") {
    if (resourcesStatus === "unsafe") {
      options.log?.warn("update.cleanup_skipped_unsafe_path", {
        path: "resources",
      });
    }
    return { ran: true, outerConfirmed: true, sweptLegacyFlat: false };
  }

  for (const sub of WINDOWS_LEGACY_FLAT_RESOURCE_SUBDIRS) {
    const target = path.join(legacyResources, sub);
    await rm(target, rmOptions(true)).catch((error) => {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") {
        options.log?.warn("update.cleanup_failed", {
          path: `resources/${sub}`,
          error: String(error),
        });
      }
    });
  }
  const sweptResourcesApp = await sweepLegacyResourcesApp(
    options.installDir,
    platform,
    options.log,
  );

  return {
    ran: true,
    outerConfirmed: true,
    sweptLegacyFlat: sweptResourcesApp,
  };
}
