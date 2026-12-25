import { describe, expect, it, vi } from "vitest";

import {
  createDesktopLoginItemAdapter,
  isWindowsLegacyFlatRootCleanupCandidate,
  parseCurrentPointer,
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

describe("parseCurrentPointer", () => {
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
    expect(
      parseCurrentPointer(
        JSON.stringify({ schema: 2, version: "0.2.9", dir: "app-0.2.9" }),
      ),
    ).toBeUndefined();
    expect(parseCurrentPointer("{broken")).toBeUndefined();
  });
});

describe("isWindowsLegacyFlatRootCleanupCandidate", () => {
  it("sweeps only known legacy flat runtime files and displaced executables", () => {
    expect(isWindowsLegacyFlatRootCleanupCandidate("ffmpeg.dll")).toBe(true);
    expect(isWindowsLegacyFlatRootCleanupCandidate("locales")).toBe(true);
    expect(isWindowsLegacyFlatRootCleanupCandidate("swiftshader")).toBe(true);
    expect(
      isWindowsLegacyFlatRootCleanupCandidate("LICENSES.chromium.html"),
    ).toBe(true);
    expect(isWindowsLegacyFlatRootCleanupCandidate("version")).toBe(true);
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
