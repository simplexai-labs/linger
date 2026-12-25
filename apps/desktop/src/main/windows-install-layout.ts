import path from "node:path";

export const WINDOWS_UNINSTALLER_FILE = "Uninstall Linger.exe";
export const WINDOWS_CURRENT_POINTER_FILE = "current.json";
export const WINDOWS_PENDING_LAUNCHER_SWAP_FILE = "pending-launcher-swap.json";
export const WINDOWS_APPLY_RESULT_FILE = "update-apply-result.json";
export const WINDOWS_LEGACY_EXE_PREFIX = ".linger-legacy-exe-";

const APP_VERSION_DIR_PATTERN = /^app-[0-9A-Za-z][0-9A-Za-z._-]*$/;
const SHA256_HEX_PATTERN = /^[0-9a-f]{64}$/i;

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
