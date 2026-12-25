import path from "node:path";

export const WINDOWS_UNINSTALLER_FILE = "Uninstall Linger.exe";
export const WINDOWS_CURRENT_POINTER_FILE = "current.json";
export const WINDOWS_LEGACY_EXE_PREFIX = ".linger-legacy-exe-";
export const WINDOWS_LAUNCHER_REL_PARTS = [
  "resources",
  "launcher",
  "Linger.exe",
] as const;
export const WINDOWS_LEGACY_INSTALLER_SCRIPT_REL_PARTS = [
  "resources",
  "app",
  "dist",
  "installer",
  "installer.js",
] as const;
export const WINDOWS_LEGACY_INSTALLER_STUB_CONTENT =
  "// Forwarded by Linger thin launcher to the active app-<version> installer.\n";

const APP_VERSION_DIR_PATTERN = /^app-[0-9A-Za-z][0-9A-Za-z._-]*$/;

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
  "licenses.chromium.html",
  "resources.pak",
  "snapshot_blob.bin",
  "v8_context_snapshot.bin",
  "version",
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
 * Pins Windows "Open at login" (HKCU\...\Run\<AppUserModelID>) to the stable
 * outer thin launcher (`<installDir>\Linger.exe`) on versioned installations
 * so auto-start never breaks after an old `app-<version>` directory is swept.
 *
 * Note: Electron's Windows `setLoginItemSettings` writes or deletes a single
 * registry value keyed by `AppUserModelID` (ignoring `path` when
 * `openAtLogin: false`). Writing `openAtLogin: true` with `targetPath`
 * overwrites any stale per-version `app-<ver>\Linger.exe` value in place, so
 * callers must NOT follow it with `openAtLogin: false`.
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
      return true;
    },
  };
}
