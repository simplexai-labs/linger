import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";

import { afterEach, describe, expect, it, vi } from "vitest";

import {
  WINDOWS_CURRENT_POINTER_FILE,
  WINDOWS_LAUNCHER_REL_PARTS,
  WINDOWS_LEGACY_INSTALLER_SCRIPT_REL_PARTS,
  WINDOWS_LEGACY_INSTALLER_STUB_CONTENT,
} from "./windows-install-layout.js";
import {
  cleanupVersionedWindowsInstall,
  syncOuterWindowsLauncher,
} from "./windows-versioned-gc.js";

const tempDirs: string[] = [];

function mkInstallDir(): string {
  const dir = mkdtempSync(path.join(os.tmpdir(), "linger-win-gc-"));
  tempDirs.push(dir);
  return dir;
}

function seedVersion(
  installDir: string,
  dirName: string,
  options: { readonly launcherBytes?: Buffer } = {},
): string {
  const versionDir = path.join(installDir, dirName);
  mkdirSync(versionDir, { recursive: true });
  writeFileSync(path.join(versionDir, "Linger.exe"), `electron-${dirName}`);
  if (options.launcherBytes !== undefined) {
    const launcherPath = path.join(versionDir, ...WINDOWS_LAUNCHER_REL_PARTS);
    mkdirSync(path.dirname(launcherPath), { recursive: true });
    writeFileSync(launcherPath, options.launcherBytes);
  }
  return versionDir;
}

function seedLegacyFlatFiles(installDir: string): void {
  writeFileSync(path.join(installDir, "ffmpeg.dll"), "dll");
  writeFileSync(path.join(installDir, "icudtl.dat"), "icu");
  writeFileSync(path.join(installDir, "resources.pak"), "pak");
  writeFileSync(path.join(installDir, "LICENSES.chromium.html"), "lic");
  writeFileSync(path.join(installDir, "version"), "0.2.8");
  mkdirSync(path.join(installDir, "locales"), { recursive: true });
  writeFileSync(path.join(installDir, "locales", "en-US.pak"), "en");
  mkdirSync(path.join(installDir, "swiftshader"), { recursive: true });
  mkdirSync(path.join(installDir, "resources", "cli"), { recursive: true });
  mkdirSync(path.join(installDir, "resources", "computer"), {
    recursive: true,
  });
  mkdirSync(path.join(installDir, "resources", "runtime"), { recursive: true });
  mkdirSync(path.join(installDir, "resources", "launcher"), {
    recursive: true,
  });
  writeFileSync(path.join(installDir, "resources", "linger.ico"), "ico");
  // Compatibility markers preserved for pre-versioned NSIS uninstallers.
  writeFileSync(path.join(installDir, "resources", "stops-services"), "");
  // Pre-versioned flat resources/app bloat (hundreds of MB in real installs)
  // alongside the full legacy installer.js.
  mkdirSync(
    path.join(installDir, "resources", "app", "dist", "installer", "native"),
    { recursive: true },
  );
  writeFileSync(
    path.join(
      installDir,
      "resources",
      "app",
      "dist",
      "installer",
      "native",
      "postgres.tar.zst",
    ),
    "heavy-native-archive",
  );
  writeFileSync(
    path.join(installDir, "resources", "app", "package.json"),
    '{"name":"legacy-flat"}',
  );
  writeFileSync(
    path.join(installDir, ...WINDOWS_LEGACY_INSTALLER_SCRIPT_REL_PARTS),
    "// large legacy flat installer script\n".repeat(10),
  );
  writeFileSync(path.join(installDir, "Uninstall Linger.exe"), "nsis");
}

afterEach(() => {
  for (const dir of tempDirs.splice(0)) {
    rmSync(dir, { recursive: true, force: true });
  }
});

describe("cleanupVersionedWindowsInstall", () => {
  it("sweeps superseded app-* folders and legacy flat files when outer Linger.exe already matches active thin launcher", async () => {
    const installDir = mkInstallDir();
    const thinBytes = Buffer.from("thin-launcher-0.2.9");
    const activeDir = seedVersion(installDir, "app-0.2.9", {
      launcherBytes: thinBytes,
    });
    const oldDir = seedVersion(installDir, "app-0.2.8", {
      launcherBytes: Buffer.from("thin-launcher-0.2.8"),
    });
    seedLegacyFlatFiles(installDir);
    writeFileSync(path.join(installDir, "Linger.exe"), thinBytes);
    writeFileSync(
      path.join(installDir, WINDOWS_CURRENT_POINTER_FILE),
      JSON.stringify({ schema: 1, version: "0.2.9", dir: "app-0.2.9" }),
    );

    const result = await cleanupVersionedWindowsInstall({
      installDir,
      runningVersionDir: activeDir,
    });

    expect(result).toEqual({
      ran: true,
      outerConfirmed: true,
      sweptLegacyFlat: true,
    });
    expect(existsSync(activeDir)).toBe(true);
    expect(existsSync(oldDir)).toBe(false);
    expect(existsSync(path.join(installDir, "ffmpeg.dll"))).toBe(false);
    expect(existsSync(path.join(installDir, "locales"))).toBe(false);
    expect(existsSync(path.join(installDir, "swiftshader"))).toBe(false);
    expect(existsSync(path.join(installDir, "LICENSES.chromium.html"))).toBe(
      false,
    );
    expect(existsSync(path.join(installDir, "version"))).toBe(false);
    expect(existsSync(path.join(installDir, "resources", "computer"))).toBe(
      false,
    );
    expect(existsSync(path.join(installDir, "resources", "launcher"))).toBe(
      false,
    );
    expect(existsSync(path.join(installDir, "resources", "linger.ico"))).toBe(
      false,
    );
    // Legacy flat resources/app bloat is swept and replaced with the 1-line stub.
    expect(
      existsSync(
        path.join(
          installDir,
          "resources",
          "app",
          "dist",
          "installer",
          "native",
          "postgres.tar.zst",
        ),
      ),
    ).toBe(false);
    expect(
      existsSync(path.join(installDir, "resources", "app", "package.json")),
    ).toBe(false);
    // Preserved invariants.
    expect(existsSync(path.join(installDir, "Linger.exe"))).toBe(true);
    expect(existsSync(path.join(installDir, "Uninstall Linger.exe"))).toBe(
      true,
    );
    expect(existsSync(path.join(installDir, "current.json"))).toBe(true);
    expect(
      existsSync(path.join(installDir, "resources", "stops-services")),
    ).toBe(true);
    expect(
      readFileSync(
        path.join(installDir, ...WINDOWS_LEGACY_INSTALLER_SCRIPT_REL_PARTS),
        "utf8",
      ),
    ).toBe(WINDOWS_LEGACY_INSTALLER_STUB_CONTENT);
  });

  it("directly detects and replaces a legacy flat outer Linger.exe by SHA-256 without any sidecar marker before sweeping flat DLLs", async () => {
    const installDir = mkInstallDir();
    const thinBytes = Buffer.from("thin-launcher-0.2.9");
    const activeDir = seedVersion(installDir, "app-0.2.9", {
      launcherBytes: thinBytes,
    });
    seedLegacyFlatFiles(installDir);
    // Outer Linger.exe is still the old flat Electron binary and NO sidecar exists.
    writeFileSync(
      path.join(installDir, "Linger.exe"),
      Buffer.from("legacy-flat-electron-0.2.8"),
    );
    writeFileSync(
      path.join(installDir, WINDOWS_CURRENT_POINTER_FILE),
      JSON.stringify({ schema: 1, version: "0.2.9", dir: "app-0.2.9" }),
    );
    const info = vi.fn();

    const result = await cleanupVersionedWindowsInstall({
      installDir,
      runningVersionDir: activeDir,
      log: { info, warn: vi.fn() },
    });

    expect(result).toEqual({
      ran: true,
      outerConfirmed: true,
      sweptLegacyFlat: true,
    });
    expect(readFileSync(path.join(installDir, "Linger.exe"))).toEqual(
      thinBytes,
    );
    expect(existsSync(path.join(installDir, "ffmpeg.dll"))).toBe(false);
    expect(info).toHaveBeenCalledWith("update.outer_launcher_swapped", {
      version: "0.2.9",
    });
  });

  it("never sweeps legacy flat DLLs/resources when outer Linger.exe swap fails, and restores displaced outer Linger.exe", async () => {
    const installDir = mkInstallDir();
    const thinBytes = Buffer.from("thin-launcher-0.2.9");
    const legacyExeBytes = Buffer.from("legacy-flat-electron-0.2.8");
    const activeDir = seedVersion(installDir, "app-0.2.9", {
      launcherBytes: thinBytes,
    });
    const oldDir = seedVersion(installDir, "app-0.2.8", {
      launcherBytes: Buffer.from("thin-launcher-0.2.8"),
    });
    seedLegacyFlatFiles(installDir);
    const outerExe = path.join(installDir, "Linger.exe");
    writeFileSync(outerExe, legacyExeBytes);
    writeFileSync(
      path.join(installDir, WINDOWS_CURRENT_POINTER_FILE),
      JSON.stringify({ schema: 1, version: "0.2.9", dir: "app-0.2.9" }),
    );

    // First rename displaces outer Linger.exe; second rename promoting the new
    // thin launcher fails; third rename restores displaced outer Linger.exe.
    let calls = 0;
    const { rename } = await import("node:fs/promises");
    const result = await cleanupVersionedWindowsInstall({
      installDir,
      runningVersionDir: activeDir,
      renameFn: async (from, to) => {
        calls += 1;
        if (calls === 2) {
          throw Object.assign(new Error("EBUSY"), { code: "EBUSY" });
        }
        await rename(from, to);
      },
      log: { info: vi.fn(), warn: vi.fn() },
    });

    expect(result).toEqual({
      ran: true,
      outerConfirmed: false,
      sweptLegacyFlat: false,
    });
    expect(readFileSync(outerExe)).toEqual(legacyExeBytes);
    // Flat runtime files stay intact so legacy outer Linger.exe still launches.
    expect(existsSync(path.join(installDir, "ffmpeg.dll"))).toBe(true);
    expect(existsSync(path.join(installDir, "locales", "en-US.pak"))).toBe(
      true,
    );
    expect(existsSync(path.join(installDir, "resources", "computer"))).toBe(
      true,
    );
    expect(
      existsSync(
        path.join(
          installDir,
          "resources",
          "app",
          "dist",
          "installer",
          "native",
          "postgres.tar.zst",
        ),
      ),
    ).toBe(true);
    // Superseded app-* folder can still be safely removed.
    expect(existsSync(oldDir)).toBe(false);
  });

  it("refuses to sweep legacy flat files when bundled thin launcher is missing or a symlink", async () => {
    const installDir = mkInstallDir();
    const activeDir = seedVersion(installDir, "app-0.2.9");
    seedLegacyFlatFiles(installDir);
    writeFileSync(path.join(installDir, "Linger.exe"), "legacy-flat");
    writeFileSync(
      path.join(installDir, WINDOWS_CURRENT_POINTER_FILE),
      JSON.stringify({ schema: 1, version: "0.2.9", dir: "app-0.2.9" }),
    );

    const missingResult = await cleanupVersionedWindowsInstall({
      installDir,
      runningVersionDir: activeDir,
    });
    expect(missingResult).toEqual({
      ran: true,
      outerConfirmed: false,
      sweptLegacyFlat: false,
    });
    expect(existsSync(path.join(installDir, "ffmpeg.dll"))).toBe(true);

    // Also reject a symlinked bundled launcher.
    const outsideFile = path.join(mkInstallDir(), "evil.exe");
    writeFileSync(outsideFile, "evil");
    const launcherPath = path.join(activeDir, ...WINDOWS_LAUNCHER_REL_PARTS);
    mkdirSync(path.dirname(launcherPath), { recursive: true });
    try {
      symlinkSync(outsideFile, launcherPath);
    } catch {
      return;
    }
    const symlinkResult = await cleanupVersionedWindowsInstall({
      installDir,
      runningVersionDir: activeDir,
    });
    expect(symlinkResult.outerConfirmed).toBe(false);
    expect(symlinkResult.sweptLegacyFlat).toBe(false);
    expect(existsSync(path.join(installDir, "ffmpeg.dll"))).toBe(true);
  });

  it("preserves caller-protected and running version directories and skips GC when current.json is corrupt", async () => {
    const installDir = mkInstallDir();
    const thinBytes = Buffer.from("thin-launcher-0.2.9");
    const activeDir = seedVersion(installDir, "app-0.2.9", {
      launcherBytes: thinBytes,
    });
    const runningDir = seedVersion(installDir, "app-0.2.8", {
      launcherBytes: thinBytes,
    });
    const protectedDir = seedVersion(installDir, "app-0.2.10", {
      launcherBytes: thinBytes,
    });
    const staleDir = seedVersion(installDir, "app-0.2.7", {
      launcherBytes: thinBytes,
    });
    writeFileSync(path.join(installDir, "Linger.exe"), thinBytes);

    // Corrupt current.json aborts GC without touching anything.
    writeFileSync(
      path.join(installDir, WINDOWS_CURRENT_POINTER_FILE),
      "{not-json",
    );
    const skipped = await cleanupVersionedWindowsInstall({
      installDir,
      runningVersionDir: runningDir,
    });
    expect(skipped).toEqual({
      ran: false,
      outerConfirmed: false,
      sweptLegacyFlat: false,
    });
    expect(existsSync(staleDir)).toBe(true);

    // Valid current.json sweeps only staleDir while preserving active, running, and protected dirs.
    writeFileSync(
      path.join(installDir, WINDOWS_CURRENT_POINTER_FILE),
      JSON.stringify({ schema: 1, version: "0.2.9", dir: "app-0.2.9" }),
    );
    const ran = await cleanupVersionedWindowsInstall({
      installDir,
      runningVersionDir: runningDir,
      protectedDirs: new Set([protectedDir]),
    });
    expect(ran.ran).toBe(true);
    expect(ran.outerConfirmed).toBe(true);
    expect(ran.sweptLegacyFlat).toBe(false);
    expect(existsSync(activeDir)).toBe(true);
    expect(existsSync(runningDir)).toBe(true);
    expect(existsSync(protectedDir)).toBe(true);
    expect(existsSync(staleDir)).toBe(false);
  });

  it("aborts GC completely when installDir itself is a symlink or junction, leaving outside launcher, DLLs, and resources untouched", async () => {
    for (const linkType of ["junction", "dir"] as const) {
      const outsideInstall = mkInstallDir();
      const thinBytes = Buffer.from("thin-launcher-0.2.9");
      const legacyOuterBytes = Buffer.from("outside-legacy-flat-exe");
      const activeDir = seedVersion(outsideInstall, "app-0.2.9", {
        launcherBytes: thinBytes,
      });
      const oldDir = seedVersion(outsideInstall, "app-0.2.8", {
        launcherBytes: Buffer.from("thin-launcher-0.2.8"),
      });
      seedLegacyFlatFiles(outsideInstall);
      const outsideStub = path.join(
        outsideInstall,
        ...WINDOWS_LEGACY_INSTALLER_SCRIPT_REL_PARTS,
      );
      writeFileSync(outsideStub, "DO-NOT-OVERWRITE-ROOT");
      writeFileSync(path.join(outsideInstall, "Linger.exe"), legacyOuterBytes);
      writeFileSync(
        path.join(outsideInstall, WINDOWS_CURRENT_POINTER_FILE),
        JSON.stringify({ schema: 1, version: "0.2.9", dir: "app-0.2.9" }),
      );

      const linkParent = mkInstallDir();
      const installLink = path.join(linkParent, "Linger");
      try {
        symlinkSync(outsideInstall, installLink, linkType);
      } catch (error) {
        if (
          linkType === "dir" &&
          (error as NodeJS.ErrnoException).code === "EPERM"
        ) {
          continue;
        }
        throw error;
      }

      const warn = vi.fn();
      const result = await cleanupVersionedWindowsInstall({
        installDir: installLink,
        runningVersionDir: activeDir,
        log: { info: vi.fn(), warn },
      });

      expect(result).toEqual({
        ran: false,
        outerConfirmed: false,
        sweptLegacyFlat: false,
      });
      // Outer launcher, legacy DLLs, older app-*, and resources inside outsideInstall are all untouched.
      expect(readFileSync(path.join(outsideInstall, "Linger.exe"))).toEqual(
        legacyOuterBytes,
      );
      expect(existsSync(path.join(outsideInstall, "ffmpeg.dll"))).toBe(true);
      expect(existsSync(oldDir)).toBe(true);
      expect(existsSync(path.join(outsideInstall, "resources", "cli"))).toBe(
        true,
      );
      expect(readFileSync(outsideStub, "utf8")).toBe("DO-NOT-OVERWRITE-ROOT");
      expect(warn).toHaveBeenCalledWith("update.cleanup_skipped_unsafe_path", {
        path: ".",
      });

      // Calling syncOuterWindowsLauncher directly with a symlinked installDir
      // must also refuse without writing or swapping outside Linger.exe.
      const directSync = await syncOuterWindowsLauncher({
        installDir: installLink,
        activeVersionDir: activeDir,
        version: "0.2.9",
        log: { info: vi.fn(), warn },
      });
      expect(directSync).toEqual({ confirmed: false, swapped: false });
      expect(readFileSync(path.join(outsideInstall, "Linger.exe"))).toEqual(
        legacyOuterBytes,
      );
    }
  });

  it("refuses to sweep or write compat stub through a symlink or junction at resources, dist, installer, or installer.js", async () => {
    const setupVersioned = () => {
      const installDir = mkInstallDir();
      const thinBytes = Buffer.from("thin-launcher-0.2.9");
      const activeDir = seedVersion(installDir, "app-0.2.9", {
        launcherBytes: thinBytes,
      });
      writeFileSync(path.join(installDir, "Linger.exe"), thinBytes);
      writeFileSync(
        path.join(installDir, WINDOWS_CURRENT_POINTER_FILE),
        JSON.stringify({ schema: 1, version: "0.2.9", dir: "app-0.2.9" }),
      );
      return { installDir, activeDir };
    };

    // 1. resources/app/dist symlink/junction pointing outside installDir
    //    (covers both existing outside installer.js and non-existent installer/ dir).
    //    Keep "junction" unconditional and guard "dir" on unprivileged Windows EPERM.
    for (const linkType of ["junction", "dir"] as const) {
      const { installDir, activeDir } = setupVersioned();
      const outside = mkInstallDir();
      mkdirSync(path.join(outside, "installer"), { recursive: true });
      const outsideStub = path.join(outside, "installer", "installer.js");
      const outsideSecret = path.join(outside, "keep-me.txt");
      writeFileSync(outsideStub, "DO-NOT-OVERWRITE");
      writeFileSync(outsideSecret, "intact");

      mkdirSync(path.join(installDir, "resources", "app"), { recursive: true });
      const siblingBloat = path.join(
        installDir,
        "resources",
        "app",
        "package.json",
      );
      writeFileSync(siblingBloat, '{"name":"bloat"}');
      try {
        symlinkSync(
          outside,
          path.join(installDir, "resources", "app", "dist"),
          linkType,
        );
      } catch (error) {
        if (
          linkType === "dir" &&
          (error as NodeJS.ErrnoException).code === "EPERM"
        ) {
          continue;
        }
        throw error;
      }

      const res = await cleanupVersionedWindowsInstall({
        installDir,
        runningVersionDir: activeDir,
        log: { info: vi.fn(), warn: vi.fn() },
      });

      expect(res).toEqual({
        ran: true,
        outerConfirmed: true,
        sweptLegacyFlat: false,
      });
      expect(readFileSync(outsideStub, "utf8")).toBe("DO-NOT-OVERWRITE");
      expect(readFileSync(outsideSecret, "utf8")).toBe("intact");
      // Preflight aborts the entire resources/app sweep when any chain segment is unsafe.
      expect(existsSync(siblingBloat)).toBe(true);
    }

    // 2. resources/app/dist junction into empty outside dir must NOT create outside/installer/installer.js.
    {
      const { installDir, activeDir } = setupVersioned();
      const outsideEmpty = mkInstallDir();
      mkdirSync(path.join(installDir, "resources", "app"), { recursive: true });
      symlinkSync(
        outsideEmpty,
        path.join(installDir, "resources", "app", "dist"),
        "junction",
      );

      const res = await cleanupVersionedWindowsInstall({
        installDir,
        runningVersionDir: activeDir,
      });

      expect(res.sweptLegacyFlat).toBe(false);
      expect(existsSync(path.join(outsideEmpty, "installer"))).toBe(false);
    }

    // 3. resources/app/dist/installer/installer.js as a file symlink pointing outside installDir.
    {
      const { installDir, activeDir } = setupVersioned();
      const outside = mkInstallDir();
      const outsideTarget = path.join(outside, "target.js");
      writeFileSync(outsideTarget, "ORIGINAL-OUTSIDE-FILE");
      const installerDir = path.join(
        installDir,
        "resources",
        "app",
        "dist",
        "installer",
      );
      mkdirSync(installerDir, { recursive: true });
      let fileLinkCreated = false;
      try {
        symlinkSync(outsideTarget, path.join(installerDir, "installer.js"));
        fileLinkCreated = true;
      } catch {
        // File symlinks may require Developer Mode on unprivileged Windows hosts.
      }
      if (fileLinkCreated) {
        const res = await cleanupVersionedWindowsInstall({
          installDir,
          runningVersionDir: activeDir,
        });

        expect(res.sweptLegacyFlat).toBe(false);
        expect(readFileSync(outsideTarget, "utf8")).toBe(
          "ORIGINAL-OUTSIDE-FILE",
        );
      }
    }

    // 4. resources itself as a junction/symlink pointing outside installDir.
    {
      const { installDir, activeDir } = setupVersioned();
      const outsideResources = mkInstallDir();
      mkdirSync(path.join(outsideResources, "cli"), { recursive: true });
      writeFileSync(path.join(outsideResources, "cli", "tool.exe"), "keep");
      symlinkSync(
        outsideResources,
        path.join(installDir, "resources"),
        "junction",
      );

      const res = await cleanupVersionedWindowsInstall({
        installDir,
        runningVersionDir: activeDir,
      });

      expect(res).toEqual({
        ran: true,
        outerConfirmed: true,
        sweptLegacyFlat: false,
      });
      expect(
        readFileSync(path.join(outsideResources, "cli", "tool.exe"), "utf8"),
      ).toBe("keep");
    }
  });
});
