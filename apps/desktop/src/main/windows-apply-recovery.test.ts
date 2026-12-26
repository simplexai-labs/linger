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
import { stubModule, testHost } from "./test-support.js";
import { UpdaterModule } from "./updater.js";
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

describe("UpdaterModule.clearFailure", () => {
  it("preserves non-transient Windows install failures across clearFailure while still clearing check network/server failures", async () => {
    for (const errorCode of [
      "locked",
      "disk_full",
      "permission",
      "unknown",
    ] as const) {
      const root = mkDir();
      const installDir = path.join(root, "Linger Canary");
      const versionDir = path.join(installDir, "app-0.2.10-canary.1");
      const downloads = path.join(root, "updates");
      mkdirSync(versionDir, { recursive: true });
      mkdirSync(downloads, { recursive: true });
      const archiveBytes = Buffer.from("signed-archive-bytes");
      const archiveSha = createHash("sha256")
        .update(archiveBytes)
        .digest("hex");
      const archivePath = path.join(
        downloads,
        "Linger-Canary-0.2.10-canary.2-windows-x64-portable.zip",
      );
      writeFileSync(archivePath, archiveBytes);
      writeFileSync(
        path.join(downloads, WINDOWS_APPLY_RESULT_FILE),
        JSON.stringify({
          schema: 1,
          version: "0.2.10-canary.2",
          stage: "promote_staged",
          errorCode,
          error: "Access is denied.",
          ...(errorCode === "locked"
            ? {
                lockingProcesses: [
                  { pid: 46112, appName: "Windows PowerShell 5.1" },
                ],
              }
            : {}),
          archivePath,
          stagedSha256: archiveSha,
        }),
      );

      const updater = new UpdaterModule({
        version: "0.2.10-canary.1",
        platform: "win32",
        arch: "x64",
        install: {
          kind: "windows-setup",
          installDir,
          versionDir,
          layout: "versioned",
        },
        downloadDirectory: downloads,
        logDirectory: path.join(root, "logs"),
        restart: async () => {},
        quit: async () => {},
        openExternal: async () => {},
        checkDelayMs: 60 * 60_000,
        cleanupDelayMs: 60 * 60_000,
      });
      const host = testHost([
        stubModule("Config"),
        stubModule("ComputerDaemon"),
        updater,
      ]);
      await host.start();
      try {
        const expected = {
          kind: "failed",
          error: `Windows update 0.2.10-canary.2 failed (${errorCode})`,
          phase: "install",
          errorCode,
          ...(errorCode === "locked"
            ? { lockingApps: ["Windows PowerShell 5.1"] }
            : {}),
          failedVersion: "0.2.10-canary.2",
        };
        expect(updater.state(), `before clearFailure (${errorCode})`).toEqual(
          expected,
        );
        updater.clearFailure();
        expect(updater.state(), `after clearFailure (${errorCode})`).toEqual(
          expected,
        );
        expect(existsSync(archivePath)).toBe(true);

        // Generic force-clear resets the failure banner to idle while keeping
        // the retained archive available for subsequent 0-byte Shell retries.
        updater.clearFailure({ force: true });
        expect(
          updater.state(),
          `after force clearFailure (${errorCode})`,
        ).toEqual({ kind: "idle" });
        expect(
          updater.retainedFailedWindowsVersion(),
          `retained kept after force clearFailure (${errorCode})`,
        ).toBe("0.2.10-canary.2");

        // Terminal clearRetainedStage (used on release.committed) releases it.
        updater.clearFailure({ force: true, clearRetainedStage: true });
        expect(
          updater.retainedFailedWindowsVersion(),
          `retained cleared on terminal clear (${errorCode})`,
        ).toBeUndefined();
      } finally {
        await host.stop("quit");
      }
    }

    // Transient network and server check failures still clear to idle.
    for (const [label, mockFetch] of [
      [
        "network",
        (async () => {
          throw new Error("net::ERR_INTERNET_DISCONNECTED");
        }) as unknown as typeof fetch,
      ],
      [
        "server",
        (async () =>
          new Response("service unavailable", {
            status: 503,
          })) as unknown as typeof fetch,
      ],
    ] as const) {
      const root = mkDir();
      const installDir = path.join(root, "Linger Canary");
      const versionDir = path.join(installDir, "app-0.2.10-canary.1");
      const downloads = path.join(root, "updates");
      mkdirSync(versionDir, { recursive: true });
      mkdirSync(downloads, { recursive: true });
      const updater = new UpdaterModule({
        version: "0.2.10-canary.1",
        platform: "win32",
        arch: "x64",
        install: {
          kind: "windows-setup",
          installDir,
          versionDir,
          layout: "versioned",
        },
        downloadDirectory: downloads,
        logDirectory: path.join(root, "logs"),
        restart: async () => {},
        quit: async () => {},
        openExternal: async () => {},
        fetch: mockFetch,
        checkDelayMs: 60 * 60_000,
        cleanupDelayMs: 60 * 60_000,
      });
      const host = testHost([
        stubModule("Config"),
        stubModule("ComputerDaemon"),
        updater,
      ]);
      await host.start();
      try {
        await updater.check();
        expect(updater.state(), label).toMatchObject({
          kind: "failed",
          phase: "check",
          errorCode: label,
        });
        updater.clearFailure();
        expect(updater.state(), `${label} cleared`).toEqual({ kind: "idle" });
      } finally {
        await host.stop("quit");
      }
    }
  });
});
