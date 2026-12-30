import { existsSync, readFileSync } from "node:fs";
import path from "node:path";

export interface ResolvedSkydiveBundlePaths {
  readonly bundleDir: string;
  readonly runtimeEntry: string;
  readonly macAppPath?: string;
  readonly winHelperPath?: string;
}

export function resolveSkydiveBundlePaths(options: {
  readonly bundleDirOverride?: string;
  readonly isPackaged: boolean;
  readonly resourcesPath?: string;
  readonly mainDir: string;
  readonly platform?: NodeJS.Platform;
  readonly arch?: string;
}): ResolvedSkydiveBundlePaths {
  const platform = options.platform ?? process.platform;
  const arch = options.arch ?? process.arch;
  const envOverride = process.env.LINGER_SKYDIVE_BUNDLE_DIR?.trim();
  const bundleDir =
    options.bundleDirOverride ??
    (envOverride ? path.resolve(envOverride) : undefined) ??
    (options.isPackaged && options.resourcesPath
      ? path.join(options.resourcesPath, "skydive")
      : path.join(options.mainDir, "../skydive", `${platform}-${arch}`));

  const runtimeEntry = path.join(bundleDir, "runtime", "linger-skydive.mjs");
  const macAppPath =
    platform === "darwin"
      ? path.join(bundleDir, "native", "LingerSkydive.app")
      : undefined;
  const winHelperPath =
    platform === "win32"
      ? path.join(bundleDir, "native", "skydive-helper.exe")
      : undefined;

  return {
    bundleDir,
    runtimeEntry,
    ...(macAppPath ? { macAppPath } : {}),
    ...(winHelperPath ? { winHelperPath } : {}),
  };
}

export function isSkydiveBundleAvailable(
  paths: ResolvedSkydiveBundlePaths,
  options: {
    readonly bundleDirOverride?: string;
    readonly platform?: NodeJS.Platform;
  },
): boolean {
  if (!existsSync(paths.runtimeEntry)) return false;
  if (options.bundleDirOverride) return true;
  const platform = options.platform ?? process.platform;
  if (platform === "darwin") {
    return Boolean(
      paths.macAppPath &&
      existsSync(
        path.join(paths.macAppPath, "Contents", "MacOS", "linger-skydive"),
      ),
    );
  }
  if (platform === "win32") {
    return Boolean(paths.winHelperPath && existsSync(paths.winHelperPath));
  }
  return false;
}

export function readSkydiveBundleVersion(
  bundleDir: string,
): string | undefined {
  try {
    const manifestPath = path.join(bundleDir, "manifest.json");
    if (!existsSync(manifestPath)) return undefined;
    const parsed = JSON.parse(readFileSync(manifestPath, "utf8")) as {
      version?: unknown;
    };
    return typeof parsed.version === "string" && parsed.version.trim()
      ? parsed.version.trim()
      : undefined;
  } catch {
    return undefined;
  }
}
