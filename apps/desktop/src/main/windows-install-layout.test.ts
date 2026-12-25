import { describe, expect, it, vi } from "vitest";

import {
  createDesktopLoginItemAdapter,
  extractWindowsLockingAppNames,
  isWindowsLegacyFlatRootCleanupCandidate,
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

  it("parses structured failure receipts and extracts deduplicated locking app names", () => {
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
    expect(receipt!.rollbackError).toBe("rename failed: sharing violation");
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
});

describe("createDesktopLoginItemAdapter", () => {
  it("models Windows single-slot AppUserModelID Run key so reconcile() overwrites in place without deleting the entry", () => {
    const versionedExe =
      "C:\\Users\\alice\\AppData\\Local\\Programs\\Linger\\app-0.2.9\\Linger.exe";
    const stableLauncher =
      "C:\\Users\\alice\\AppData\\Local\\Programs\\Linger\\Linger.exe";

    // Faithful model of Electron's Windows Run registry value keyed solely by
    // AppUserModelID: openAtLogin:false deletes the single value regardless of
    // `path`, and openAtLogin:true overwrites it in place with the new `path`.
    let runEntry: { path: string; args: readonly string[] } | undefined = {
      path: versionedExe,
      args: ["--background"],
    };

    const app = {
      getLoginItemSettings: vi.fn(
        (opts?: { readonly path?: string; readonly args?: string[] }) => {
          const queryPath = opts?.path ?? versionedExe;
          const queryArgs = opts?.args ?? [];
          const matches =
            runEntry !== undefined &&
            runEntry.path.toLowerCase() === queryPath.toLowerCase() &&
            runEntry.args.join(" ") === queryArgs.join(" ");
          return { openAtLogin: matches };
        },
      ),
      setLoginItemSettings: vi.fn(
        (settings: {
          readonly openAtLogin: boolean;
          readonly path?: string;
          readonly args?: string[];
        }) => {
          if (!settings.openAtLogin) {
            runEntry = undefined;
            return;
          }
          runEntry = {
            path: settings.path ?? versionedExe,
            args: settings.args ?? [],
          };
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
    // Single setLoginItemSettings({ openAtLogin: true, path: stableLauncher })
    // replaced the value in place; a follow-up openAtLogin:false would have
    // deleted the entire Run key.
    expect(app.setLoginItemSettings).toHaveBeenCalledTimes(1);
    expect(runEntry).toEqual({
      path: stableLauncher,
      args: ["--background"],
    });
    expect(adapter.get()).toBe(true);

    // Reconcile is idempotent once migrated.
    expect(adapter.reconcile()).toBe(false);

    // Toggling off clears the single Run value; toggling on pins stableLauncher.
    adapter.set(false);
    expect(runEntry).toBeUndefined();
    expect(adapter.get()).toBe(false);

    adapter.set(true);
    expect(runEntry).toEqual({
      path: stableLauncher,
      args: ["--background"],
    });
    expect(adapter.get()).toBe(true);
  });
});
