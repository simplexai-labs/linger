import { createReadStream } from "node:fs";
import { lstat, readFile, rm } from "node:fs/promises";
import path from "node:path";

import { DESKTOP_APP_VERSION_PATTERN } from "@linger/local-installation/desktop-app-manifest";

import {
  WINDOWS_APPLY_RESULT_FILE,
  normalizeCleanupPath,
  resolveConfinedDownloadFile,
  rmOptionsForPlatform,
  verifyPackageStream,
} from "./staged-update-store.js";
import type { UpdateFailureCode } from "./update-error.js";
import { compareVersions, type UpdatePackage } from "./update-manifest.js";
import { isWindowsAppVersionDirName } from "./windows-install-layout.js";

export { WINDOWS_APPLY_RESULT_FILE };

const SHA256_HEX_PATTERN = /^[0-9a-f]{64}$/i;
const RECEIPT_MAX_BYTES = 64 * 1024;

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

export interface RetainedWindowsStage {
  readonly version: string;
  readonly archivePath: string;
  readonly sha256: string;
}

export interface ConsumedWindowsApplyFailure {
  readonly failedState: {
    readonly kind: "failed";
    readonly error: string;
    readonly phase: "install";
    readonly errorCode: UpdateFailureCode;
    readonly lockingApps?: readonly string[];
    readonly failedVersion: string;
  };
  readonly retainedArchive?: RetainedWindowsStage;
  readonly rollbackProtectedDir?: string;
}

export interface WindowsApplyRecoveryLogger {
  warn(event: string, fields?: Record<string, unknown>): void;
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
      !DESKTOP_APP_VERSION_PATTERN.test(parsed.version.trim()) ||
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

/**
 * Extracts up to 3 deduplicated, user-readable locking application/service
 * display names from a Windows apply failure receipt for structured UI state.
 */
export function extractWindowsLockingAppNames(
  receipt: Pick<WindowsApplyFailureReceipt, "lockingProcesses">,
): readonly string[] {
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
  return names;
}

/**
 * Confines a candidate retained archive path strictly inside `downloadDirectory`
 * (non-symlink regular file, never `staged-update.json` or the receipt itself).
 */
async function validateRetainedArchivePath(options: {
  readonly archivePath: string;
  readonly downloadDirectory: string;
  readonly platform: string;
}): Promise<string | undefined> {
  const resolved = resolveConfinedDownloadFile({
    filePath: options.archivePath,
    downloadDirectory: options.downloadDirectory,
    platform: options.platform,
  });
  if (!resolved) return undefined;
  const info = await lstat(resolved).catch(() => undefined);
  if (!info?.isFile() || info.isSymbolicLink()) return undefined;
  return resolved;
}

/**
 * Authenticates a retained signed Windows archive against the signed manifest's
 * exact byte size and SHA-256 before reusing it with 0 bytes downloaded.
 */
export async function verifyRetainedWindowsArchive(options: {
  readonly archivePath: string;
  readonly pkg: UpdatePackage;
  readonly downloadDirectory: string;
  readonly platform: string;
}): Promise<boolean> {
  const validated = await validateRetainedArchivePath({
    archivePath: options.archivePath,
    downloadDirectory: options.downloadDirectory,
    platform: options.platform,
  });
  if (!validated) return false;
  try {
    await verifyPackageStream(createReadStream(validated), options.pkg);
    return true;
  } catch {
    return false;
  }
}

/**
 * Consumes `update-apply-result.json` written by `apply-windows-update` on
 * startup, returning structured UI failure state, an optional retained signed
 * archive for 0-byte retry, and an optional rollback-failed `app-*` directory
 * that startup GC must protect. Always removes the consumed receipt file so a
 * subsequent launch does not replay a stale error.
 */
export async function consumeWindowsApplyFailureReceipt(options: {
  readonly currentVersion: string;
  readonly downloadDirectory: string;
  readonly installDir: string;
  readonly platform: string;
  readonly log?: WindowsApplyRecoveryLogger;
}): Promise<ConsumedWindowsApplyFailure | undefined> {
  const receiptPath = path.join(
    options.downloadDirectory,
    WINDOWS_APPLY_RESULT_FILE,
  );
  const receiptStat = await lstat(receiptPath).catch(() => undefined);
  if (!receiptStat) return undefined;
  const raw =
    receiptStat.isFile() &&
    !receiptStat.isSymbolicLink() &&
    receiptStat.size <= RECEIPT_MAX_BYTES
      ? await readFile(receiptPath, "utf8").catch(() => undefined)
      : undefined;
  await rm(receiptPath, rmOptionsForPlatform(options.platform, false)).catch(
    () => undefined,
  );
  if (!raw) return undefined;

  const receipt = parseApplyFailureReceipt(raw);
  if (!receipt) return undefined;

  // Discard obsolete or non-newer receipts (inverted > 0 check also fails
  // closed on NaN if compareVersions ever sees an unexpected string).
  try {
    if (!(compareVersions(receipt.version, options.currentVersion) > 0)) {
      return undefined;
    }
  } catch {
    return undefined;
  }

  const lockingApps = extractWindowsLockingAppNames(receipt);
  options.log?.warn("update.windows_apply_failed_recovered", {
    version: receipt.version,
    stage: receipt.stage,
    errorCode: receipt.errorCode,
    lockingApps,
    rollbackFailed: receipt.rollbackFailed === true,
    ...(receipt.error ? { rawError: receipt.error } : {}),
    ...(receipt.logPath ? { logPath: receipt.logPath } : {}),
  });

  let retainedArchive: RetainedWindowsStage | undefined;
  if (receipt.archivePath && receipt.stagedSha256) {
    const validatedArchive = await validateRetainedArchivePath({
      archivePath: receipt.archivePath,
      downloadDirectory: options.downloadDirectory,
      platform: options.platform,
    });
    if (validatedArchive) {
      retainedArchive = {
        version: receipt.version,
        archivePath: validatedArchive,
        sha256: receipt.stagedSha256,
      };
    }
  }

  let rollbackProtectedDir: string | undefined;
  if (
    receipt.rollbackFailed &&
    receipt.stagedDir &&
    path.isAbsolute(receipt.stagedDir)
  ) {
    const resolvedStaged = path.resolve(receipt.stagedDir);
    if (
      normalizeCleanupPath(options.platform, path.dirname(resolvedStaged)) ===
        normalizeCleanupPath(options.platform, options.installDir) &&
      isWindowsAppVersionDirName(path.basename(resolvedStaged))
    ) {
      rollbackProtectedDir = resolvedStaged;
    }
  }

  // Keep raw OS errors and filesystem paths in desktop/apply logs only; expose
  // a sanitized, path-free summary across DesktopIpc to renderer origins.
  return {
    failedState: {
      kind: "failed",
      error: `Windows update ${receipt.version} failed (${receipt.errorCode})`,
      phase: "install",
      errorCode: receipt.errorCode,
      ...(lockingApps.length > 0 ? { lockingApps } : {}),
      failedVersion: receipt.version,
    },
    ...(retainedArchive ? { retainedArchive } : {}),
    ...(rollbackProtectedDir ? { rollbackProtectedDir } : {}),
  };
}
