import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";

import { afterEach, describe, expect, it, vi } from "vitest";

import {
  STAGED_METADATA_FILE,
  resolveConfinedDownloadFile,
} from "./staged-update-store.js";
import {
  WINDOWS_APPLY_RESULT_FILE,
  consumeWindowsApplyFailureReceipt,
  extractWindowsLockingAppNames,
  parseApplyFailureReceipt,
  verifyRetainedWindowsArchive,
} from "./windows-apply-recovery.js";

const tempDirs: string[] = [];

function mkDir(): string {
  const dir = mkdtempSync(path.join(os.tmpdir(), "linger-win-recovery-"));
  tempDirs.push(dir);
  return dir;
}

afterEach(() => {
  for (const dir of tempDirs.splice(0)) {
    rmSync(dir, { recursive: true, force: true });
  }
});

describe("parseApplyFailureReceipt and extractWindowsLockingAppNames", () => {
  it("parses structured failure receipts and extracts up to 3 deduplicated locking app names", () => {
    const hash = "b".repeat(64);
    const treeHash = "c".repeat(64);
    const receipt = parseApplyFailureReceipt(
      JSON.stringify({
        schema: 1,
        version: "0.2.9",
        stage: "promote_staged",
        errorCode: "locked",
        error: "rename C:\\Users\\alice\\Linger: Access is denied.",
        lockingProcesses: [
          { pid: 100, appName: "Google Chrome" },
          { pid: 101, appName: "google chrome" },
          { pid: 200, appName: "Microsoft Edge" },
          { pid: 300, serviceName: "WinDefend" },
          { pid: 400, appName: "Fourth App" },
        ],
        stagedDir:
          "C:\\Users\\alice\\AppData\\Local\\Programs\\.Linger-update-0.2.9\\Linger",
        archivePath:
          "C:\\Users\\alice\\AppData\\Roaming\\Linger\\updates\\Linger-0.2.9-windows-x64.zip",
        stagedSha256: hash,
        stagedTreeSha256: treeHash.toUpperCase(),
        rollbackFailed: true,
        rollbackError: "rename failed: sharing violation",
      }),
    );
    expect(receipt).toBeDefined();
    expect(receipt!.archivePath).toBe(
      "C:\\Users\\alice\\AppData\\Roaming\\Linger\\updates\\Linger-0.2.9-windows-x64.zip",
    );
    expect(receipt!.stagedSha256).toBe(hash);
    expect(receipt!.stagedTreeSha256).toBe(treeHash);
    expect(receipt!.rollbackFailed).toBe(true);
    expect(extractWindowsLockingAppNames(receipt!)).toEqual([
      "Google Chrome",
      "Microsoft Edge",
      "WinDefend",
    ]);

    const badTreeReceipt = parseApplyFailureReceipt(
      JSON.stringify({
        schema: 1,
        version: "0.2.9",
        stage: "promote_staged",
        errorCode: "locked",
        error: "locked",
        stagedTreeSha256: "not-a-valid-sha256",
      }),
    );
    expect(badTreeReceipt?.stagedTreeSha256).toBeUndefined();
  });
});

describe("consumeWindowsApplyFailureReceipt", () => {
  it("consumes receipt, surfaces typed lockingApps/failedVersion, retains confined archive, and protects rollback-failed app-* dir", async () => {
    const root = mkDir();
    const installDir = path.join(root, "Linger");
    const downloads = path.join(root, "updates");
    const promotedDir = path.join(installDir, "app-0.2.9");
    mkdirSync(promotedDir, { recursive: true });
    mkdirSync(downloads, { recursive: true });
    const archiveBytes = Buffer.from("signed-archive-bytes");
    const archiveSha = createHash("sha256").update(archiveBytes).digest("hex");
    const archivePath = path.join(downloads, "Linger-0.2.9-windows-x64.zip");
    writeFileSync(archivePath, archiveBytes);

    const receiptPath = path.join(downloads, WINDOWS_APPLY_RESULT_FILE);
    writeFileSync(
      receiptPath,
      JSON.stringify({
        schema: 1,
        version: "0.2.9",
        stage: "write_pointer",
        errorCode: "locked",
        error: "Access is denied.",
        lockingProcesses: [{ pid: 42, appName: "Windows Defender" }],
        stagedDir: promotedDir,
        archivePath,
        stagedSha256: archiveSha,
        rollbackFailed: true,
        rollbackError: "sharing violation",
      }),
    );

    const warn = vi.fn();
    const consumed = await consumeWindowsApplyFailureReceipt({
      currentVersion: "0.2.8",
      downloadDirectory: downloads,
      installDir,
      platform: process.platform,
      log: { warn },
    });

    expect(existsSync(receiptPath)).toBe(false);
    expect(consumed).toEqual({
      failedState: {
        kind: "failed",
        error: "Windows update 0.2.9 failed (locked)",
        phase: "install",
        errorCode: "locked",
        lockingApps: ["Windows Defender"],
        failedVersion: "0.2.9",
      },
      retainedArchive: {
        version: "0.2.9",
        archivePath,
        sha256: archiveSha,
      },
      rollbackProtectedDir: promotedDir,
    });
    expect(consumed!.failedState.error).not.toContain("Access is denied");
    expect(warn).toHaveBeenCalledTimes(1);
    expect(warn).toHaveBeenCalledWith(
      "update.windows_apply_failed_recovered",
      expect.objectContaining({ rawError: "Access is denied." }),
    );

    // Confinement helper rejects both updater state files and out-of-dir paths.
    expect(
      resolveConfinedDownloadFile({
        filePath: path.join(downloads, STAGED_METADATA_FILE),
        downloadDirectory: downloads,
        platform: process.platform,
      }),
    ).toBeUndefined();
    expect(
      resolveConfinedDownloadFile({
        filePath: receiptPath,
        downloadDirectory: downloads,
        platform: process.platform,
      }),
    ).toBeUndefined();
    expect(
      resolveConfinedDownloadFile({
        filePath: path.join(root, "outside.zip"),
        downloadDirectory: downloads,
        platform: process.platform,
      }),
    ).toBeUndefined();

    expect(
      await verifyRetainedWindowsArchive({
        archivePath,
        pkg: {
          file: "Linger-0.2.9-windows-x64.zip",
          size: archiveBytes.length,
          sha256: archiveSha,
        },
        downloadDirectory: downloads,
        platform: process.platform,
      }),
    ).toBe(true);

    // Tampering invalidates retained archive verification.
    writeFileSync(archivePath, "tampered");
    expect(
      await verifyRetainedWindowsArchive({
        archivePath,
        pkg: {
          file: "Linger-0.2.9-windows-x64.zip",
          size: archiveBytes.length,
          sha256: archiveSha,
        },
        downloadDirectory: downloads,
        platform: process.platform,
      }),
    ).toBe(false);
  });

  it("discards obsolete receipts once the target version is already running", async () => {
    const root = mkDir();
    const installDir = path.join(root, "Linger");
    const downloads = path.join(root, "updates");
    mkdirSync(installDir, { recursive: true });
    mkdirSync(downloads, { recursive: true });
    const receiptPath = path.join(downloads, WINDOWS_APPLY_RESULT_FILE);
    writeFileSync(
      receiptPath,
      JSON.stringify({
        schema: 1,
        version: "0.2.8",
        stage: "promote_staged",
        errorCode: "locked",
        error: "Access is denied.",
      }),
    );

    const consumed = await consumeWindowsApplyFailureReceipt({
      currentVersion: "0.2.8",
      downloadDirectory: downloads,
      installDir,
      platform: process.platform,
    });
    expect(consumed).toBeUndefined();
    expect(existsSync(receiptPath)).toBe(false);
  });

  it("rejects malformed non-SemVer receipt versions without leaking text or wedging polling", async () => {
    const root = mkDir();
    const installDir = path.join(root, "Linger");
    const downloads = path.join(root, "updates");
    mkdirSync(installDir, { recursive: true });
    mkdirSync(downloads, { recursive: true });
    const receiptPath = path.join(downloads, WINDOWS_APPLY_RESULT_FILE);

    for (const badVersion of ["not-a-version", "v0.2.9", "1.2.3/../../evil"]) {
      const payload = JSON.stringify({
        schema: 1,
        version: badVersion,
        stage: "promote_staged",
        errorCode: "locked",
        error: "Access is denied.",
      });
      expect(parseApplyFailureReceipt(payload)).toBeUndefined();
      writeFileSync(receiptPath, payload);
      const consumed = await consumeWindowsApplyFailureReceipt({
        currentVersion: "0.2.8",
        downloadDirectory: downloads,
        installDir,
        platform: process.platform,
      });
      expect(consumed).toBeUndefined();
      expect(existsSync(receiptPath)).toBe(false);
    }
  });
});
