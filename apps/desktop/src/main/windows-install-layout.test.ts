import {
  mkdirSync,
  mkdtempSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";

import { afterEach, describe, expect, it, vi } from "vitest";

import { translator } from "../i18n/language.js";
import {
  computeWindowsFileSha256,
  computeWindowsStagedCriticalSha256,
  computeWindowsStagedDigests,
  computeWindowsStagedTreeSha256,
  createDesktopLoginItemAdapter,
  formatWindowsApplyFailureMessage,
  isWindowsLegacyFlatRootCleanupCandidate,
  isWindowsPromotedVersionDirFor,
  parseApplyFailureReceipt,
  parseCurrentPointer,
  parsePendingLauncherSwap,
  parseWindowsInstallLayout,
} from "./windows-install-layout.js";

describe("parseWindowsInstallLayout", () => {
  const root = "C:\\Users\\alice\\AppData\\Local\\Programs\\Linger";
  const uninstaller = `${root}\\Uninstall Linger.exe`;

  it("recognizes versioned app-<version>\\Linger.exe installations", () => {
    const execPath = `${root}\\app-0.2.9\\Linger.exe`;
    expect(
      parseWindowsInstallLayout(
        execPath,
        (file) => file.toLowerCase() === uninstaller.toLowerCase(),
      ),
    ).toEqual({
      layout: "versioned",
      installDir: root,
      versionDir: `${root}\\app-0.2.9`,
      launcherPath: `${root}\\Linger.exe`,
    });
  });

  it("recognizes legacy flat Linger.exe installations", () => {
    const execPath = `${root}\\Linger.exe`;
    expect(
      parseWindowsInstallLayout(
        execPath,
        (file) => file.toLowerCase() === uninstaller.toLowerCase(),
      ),
    ).toEqual({
      layout: "flat",
      installDir: root,
      launcherPath: execPath,
    });
  });

  it("returns undefined for portable zips without Uninstall Linger.exe", () => {
    expect(
      parseWindowsInstallLayout(
        "C:\\Portable\\app-0.2.9\\Linger.exe",
        () => false,
      ),
    ).toBeUndefined();
  });
});

describe("pointer, pending swap, and failure receipt parsing", () => {
  it("validates current.json strictly", () => {
    expect(
      parseCurrentPointer(
        JSON.stringify({ schema: 1, version: "0.2.9", dir: "app-0.2.9" }),
      ),
    ).toEqual({ schema: 1, version: "0.2.9", dir: "app-0.2.9" });
    expect(
      parseCurrentPointer(
        JSON.stringify({ schema: 1, version: "0.2.9", dir: "../evil" }),
      ),
    ).toBeUndefined();
    expect(parseCurrentPointer("{broken")).toBeUndefined();
  });

  it("validates pending-launcher-swap.json strictly", () => {
    const hash = "a".repeat(64);
    expect(
      parsePendingLauncherSwap(
        JSON.stringify({
          schema: 1,
          version: "0.2.9",
          sourceRel: "app-0.2.9\\resources\\launcher\\Linger.exe",
          sha256: hash,
        }),
      ),
    ).toEqual({
      schema: 1,
      version: "0.2.9",
      sourceRel: "app-0.2.9\\resources\\launcher\\Linger.exe",
      sha256: hash,
    });
    expect(
      parsePendingLauncherSwap(
        JSON.stringify({
          schema: 1,
          version: "0.2.9",
          sourceRel: "C:\\Windows\\System32\\cmd.exe",
          sha256: hash,
        }),
      ),
    ).toBeUndefined();
  });

  it("formats localized friendly failure messages without leaking raw OS errors", () => {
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
    expect(receipt!.rollbackError).toBe("rename failed: sharing violation");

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

    const en = formatWindowsApplyFailureMessage(receipt!, translator("en"));
    expect(en).toContain("0.2.9");
    expect(en).toContain("Google Chrome, Microsoft Edge");
    expect(en).not.toContain("Access is denied");
    expect(en).not.toContain("C:\\Users");

    const zh = formatWindowsApplyFailureMessage(receipt!, translator("zh-CN"));
    expect(zh).toContain("0.2.9");
    expect(zh).toContain("Google Chrome, Microsoft Edge");
    expect(zh).not.toContain("Access is denied");
  });
});

describe("isWindowsLegacyFlatRootCleanupCandidate", () => {
  it("sweeps only known legacy flat runtime files and displaced executables", () => {
    expect(isWindowsLegacyFlatRootCleanupCandidate("ffmpeg.dll")).toBe(true);
    expect(isWindowsLegacyFlatRootCleanupCandidate("locales")).toBe(true);
    expect(
      isWindowsLegacyFlatRootCleanupCandidate(".Linger-legacy-exe-12345"),
    ).toBe(true);
    expect(isWindowsLegacyFlatRootCleanupCandidate("Linger.exe")).toBe(false);
    expect(
      isWindowsLegacyFlatRootCleanupCandidate("Uninstall Linger.exe"),
    ).toBe(false);
    expect(isWindowsLegacyFlatRootCleanupCandidate("current.json")).toBe(false);
    expect(isWindowsLegacyFlatRootCleanupCandidate("app-0.2.9")).toBe(false);
    expect(isWindowsLegacyFlatRootCleanupCandidate("resources")).toBe(false);
  });

  it("matches only direct app-<version> promoted directories inside installDir", () => {
    const installDir = path.resolve("/tmp/Programs/Linger");
    expect(
      isWindowsPromotedVersionDirFor(
        path.join(installDir, "app-0.2.9"),
        installDir,
        "0.2.9",
      ),
    ).toBe(true);
    expect(
      isWindowsPromotedVersionDirFor(
        path.join(installDir, "app-0.2.9-1700000000000"),
        installDir,
        "0.2.9",
      ),
    ).toBe(true);
    expect(
      isWindowsPromotedVersionDirFor(
        path.join(installDir, "app-0.2.9-canary.1-1700000000000-2"),
        installDir,
        "0.2.9-canary.1",
      ),
    ).toBe(true);
    expect(
      isWindowsPromotedVersionDirFor(
        path.join(installDir, "app-0.2.9-rc.1"),
        installDir,
        "0.2.9",
      ),
    ).toBe(false);
    expect(
      isWindowsPromotedVersionDirFor(
        path.join(installDir, "app-0.2.8"),
        installDir,
        "0.2.9",
      ),
    ).toBe(false);
    expect(
      isWindowsPromotedVersionDirFor(installDir, installDir, "0.2.9"),
    ).toBe(false);
    expect(
      isWindowsPromotedVersionDirFor(
        path.join(installDir, "nested", "app-0.2.9"),
        installDir,
        "0.2.9",
      ),
    ).toBe(false);
  });
});

describe("createDesktopLoginItemAdapter", () => {
  it("pins Windows versioned login item to the outer thin launcher and migrates stale app-<ver> entries", () => {
    const entries = new Map<string, boolean>();
    const versionedExe =
      "C:\\Users\\alice\\AppData\\Local\\Programs\\Linger\\app-0.2.9\\Linger.exe";
    const stableLauncher =
      "C:\\Users\\alice\\AppData\\Local\\Programs\\Linger\\Linger.exe";
    entries.set(versionedExe, true);

    const app = {
      getLoginItemSettings: vi.fn(
        (opts?: { readonly path?: string; readonly args?: string[] }) => ({
          openAtLogin: entries.get(opts?.path ?? versionedExe) ?? false,
        }),
      ),
      setLoginItemSettings: vi.fn(
        (settings: {
          readonly openAtLogin: boolean;
          readonly path?: string;
          readonly args?: string[];
        }) => {
          entries.set(settings.path ?? versionedExe, settings.openAtLogin);
        },
      ),
    };

    const adapter = createDesktopLoginItemAdapter({
      platform: "win32",
      execPath: versionedExe,
      stableLauncherPath: stableLauncher,
      app,
    });

    expect(adapter.get()).toBe(true);
    expect(adapter.reconcile()).toBe(true);
    expect(entries.get(stableLauncher)).toBe(true);
    expect(entries.get(versionedExe)).toBe(false);

    // Reconcile is idempotent once migrated.
    expect(adapter.reconcile()).toBe(false);

    // Toggling off updates the stable launcher path.
    adapter.set(false);
    expect(entries.get(stableLauncher)).toBe(false);
  });
});

describe("computeWindowsStagedTreeSha256", () => {
  const dirs: string[] = [];
  const makeTempDir = (): string => {
    const dir = mkdtempSync(path.join(os.tmpdir(), "linger-win-tree-"));
    dirs.push(dir);
    return dir;
  };
  afterEach(() => {
    for (const dir of dirs.splice(0)) {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it("produces deterministic digests and detects content edits or added files", async () => {
    const dirA = makeTempDir();
    const dirB = makeTempDir();
    for (const dir of [dirA, dirB]) {
      mkdirSync(path.join(dir, "resources", "computer"), { recursive: true });
      writeFileSync(path.join(dir, "Linger.exe"), "MZ-linger-payload");
      writeFileSync(
        path.join(dir, "resources", "computer", "linger-computer-daemon.exe"),
        "MZ-daemon-payload",
      );
      writeFileSync(path.join(dir, "resources", "a&b.txt"), "amp");
    }

    const digestA = await computeWindowsStagedTreeSha256(dirA);
    const digestB = await computeWindowsStagedTreeSha256(dirB);
    // Must match Go winupdate.ComputeStagedTreeSHA256 byte-for-byte.
    expect(digestA).toBe(
      "85fd1bb2dd304c9129fbb9cf7eaa61f8bc7ce2b9fd001d5ea4d7fed6ebfefcce",
    );
    expect(digestA).toBe(digestB);

    // Modifying a binary in place changes the tree digest.
    writeFileSync(path.join(dirA, "Linger.exe"), "MZ-tampered-payload");
    expect(await computeWindowsStagedTreeSha256(dirA)).not.toBe(digestB);

    // Adding an extra file inside resources changes the tree digest.
    writeFileSync(path.join(dirB, "resources", "extra.dll"), "injected");
    expect(await computeWindowsStagedTreeSha256(dirB)).not.toBe(digestB);
  });

  it("fails closed when the staged directory or root contains a symbolic link", async () => {
    const dir = makeTempDir();
    const external = makeTempDir();
    writeFileSync(path.join(external, "evil.exe"), "evil");
    writeFileSync(path.join(dir, "Linger.exe"), "ok");
    symlinkSync(path.join(external, "evil.exe"), path.join(dir, "linked.exe"));

    await expect(computeWindowsStagedTreeSha256(dir)).rejects.toThrow(
      /symbolic link/i,
    );

    const rootLink = path.join(makeTempDir(), "link-root");
    symlinkSync(external, rootLink);
    await expect(computeWindowsStagedTreeSha256(rootLink)).rejects.toThrow(
      /not a real directory/i,
    );
  });

  it("matches across serial and bounded-concurrency workers and aligns critical preflight with single-pass digests", async () => {
    const dir = makeTempDir();
    mkdirSync(path.join(dir, "resources", "computer"), { recursive: true });
    mkdirSync(path.join(dir, "resources", "launcher"), { recursive: true });
    mkdirSync(path.join(dir, "resources", "app", "dist", "main"), {
      recursive: true,
    });
    writeFileSync(path.join(dir, "Linger.exe"), "MZ-electron-shell");
    writeFileSync(
      path.join(dir, "resources", "computer", "linger-computer-daemon.exe"),
      "MZ-daemon-helper",
    );
    writeFileSync(
      path.join(dir, "resources", "launcher", "Linger.exe"),
      "MZ-thin-launcher",
    );
    writeFileSync(
      path.join(dir, "resources", "app", "package.json"),
      '{"main":"dist/main/index.mjs"}',
    );
    writeFileSync(
      path.join(dir, "resources", "app", "dist", "main", "index.mjs"),
      "console.log('main');",
    );
    for (let d = 0; d < 6; d++) {
      const sub = path.join(dir, "resources", "runtime", `pkg-${d}`);
      mkdirSync(sub, { recursive: true });
      for (let f = 0; f < 10; f++) {
        writeFileSync(
          path.join(sub, `mod-${f}.js`),
          `export const v = "${d}-${f}-${"x".repeat(f * 256)}";`,
        );
      }
    }

    const serial = await computeWindowsStagedTreeSha256(dir, {
      concurrency: 1,
    });
    const parallel = await computeWindowsStagedTreeSha256(dir, {
      concurrency: 16,
    });
    const digests = await computeWindowsStagedDigests(dir, { concurrency: 16 });
    expect(parallel).toBe(serial);
    expect(digests.treeSha256).toBe(serial);
    expect(digests.fileCount).toBe(65);
    expect(digests.helperSha256).toBe(
      await computeWindowsFileSha256(
        path.join(dir, "resources", "computer", "linger-computer-daemon.exe"),
      ),
    );
    expect(await computeWindowsStagedCriticalSha256(dir)).toBe(
      digests.criticalSha256,
    );

    // Non-critical runtime edit changes full treeSha256 (caught by Go helper)
    // while leaving fast criticalSha256 unchanged.
    writeFileSync(
      path.join(dir, "resources", "runtime", "pkg-0", "mod-0.js"),
      "tampered-runtime",
    );
    expect(await computeWindowsStagedCriticalSha256(dir)).toBe(
      digests.criticalSha256,
    );
    expect(await computeWindowsStagedTreeSha256(dir)).not.toBe(
      digests.treeSha256,
    );

    // Editing or removing a critical boot binary immediately changes criticalSha256.
    writeFileSync(
      path.join(dir, "resources", "launcher", "Linger.exe"),
      "tampered-launcher",
    );
    expect(await computeWindowsStagedCriticalSha256(dir)).not.toBe(
      digests.criticalSha256,
    );

    // Replacing a critical parent dir with a symlink fails closed.
    const outside = makeTempDir();
    writeFileSync(path.join(outside, "Linger.exe"), "outside-launcher");
    rmSync(path.join(dir, "resources", "launcher"), {
      recursive: true,
      force: true,
    });
    symlinkSync(outside, path.join(dir, "resources", "launcher"), "dir");
    await expect(computeWindowsStagedCriticalSha256(dir)).rejects.toThrow(
      /invalid directory/i,
    );
  });
});
