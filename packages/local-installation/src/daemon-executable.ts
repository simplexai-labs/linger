import { readFileSync, realpathSync, statSync } from "node:fs";
import path from "node:path";

export function isAbsoluteForPlatform(
  candidate: string,
  platform: NodeJS.Platform,
): boolean {
  return platform === "win32"
    ? path.win32.isAbsolute(candidate)
    : path.isAbsolute(candidate);
}

function isExecutableFile(
  candidate: string,
  platform: NodeJS.Platform,
): string | null {
  if (!candidate || !isAbsoluteForPlatform(candidate, platform)) return null;
  try {
    const resolved = realpathSync(candidate);
    const info = statSync(resolved);
    if (!info.isFile()) return null;
    if (platform !== "win32" && (info.mode & 0o111) === 0) return null;
    return resolved;
  } catch {
    return null;
  }
}

function envValue(
  env: NodeJS.ProcessEnv,
  name: string,
  platform: NodeJS.Platform,
): string | undefined {
  if (platform !== "win32") return env[name];
  if (env[name] !== undefined) return env[name];
  const upper = name.toUpperCase();
  return Object.entries(env).find(([key]) => key.toUpperCase() === upper)?.[1];
}

function isElectronRunAsNode(env: NodeJS.ProcessEnv): boolean {
  return Object.entries(env).some(
    ([key, value]) =>
      key.toUpperCase() === "ELECTRON_RUN_AS_NODE" && value?.trim() === "1",
  );
}

function bundledDaemonCandidate(
  env: NodeJS.ProcessEnv,
  platform: NodeJS.Platform,
  execPath: string,
  binary: string,
): string | null {
  const trimmed = execPath.trim();
  if (!trimmed || !isAbsoluteForPlatform(trimmed, platform)) return null;
  if (platform !== "win32" && !isElectronRunAsNode(env)) return null;
  const pathApi =
    trimmed.includes("\\") || /^[a-zA-Z]:/.test(trimmed) ? path.win32 : path;
  return pathApi.join(
    pathApi.dirname(trimmed),
    "resources",
    "computer",
    binary,
  );
}

/**
 * Resolves the bundled or explicitly configured `linger-computer-daemon` binary.
 * Order: explicit option -> `LINGER_COMPUTER_DAEMON` -> packaged Electron
 * sibling (`resources/computer/<binary>` beside `execPath`) -> PATH lookup.
 */
export function resolveDaemonExecutable(
  env: NodeJS.ProcessEnv = process.env,
  explicitPath?: string,
  platform: NodeJS.Platform = process.platform,
  execPath: string = process.execPath,
): string | null {
  const configured = envValue(env, "LINGER_COMPUTER_DAEMON", platform);
  for (const candidate of [explicitPath, configured]) {
    const trimmed = candidate?.trim();
    if (!trimmed) continue;
    const resolved = isExecutableFile(trimmed, platform);
    if (resolved) return resolved;
  }
  const binary =
    platform === "win32"
      ? "linger-computer-daemon.exe"
      : "linger-computer-daemon";
  const bundled = bundledDaemonCandidate(env, platform, execPath, binary);
  if (bundled) {
    const resolved = isExecutableFile(bundled, platform);
    if (resolved) return resolved;
  }
  const delimiter = platform === "win32" ? ";" : ":";
  const pathValue = envValue(env, "PATH", platform) ?? "";
  for (const directory of pathValue.split(delimiter).filter(Boolean)) {
    if (!isAbsoluteForPlatform(directory, platform)) continue;
    const candidate =
      platform === "win32"
        ? path.win32.join(directory, binary)
        : path.join(directory, binary);
    const resolved = isExecutableFile(candidate, platform);
    if (resolved) return resolved;
  }
  return null;
}

/**
 * Resolves `linger-computer-daemon` for a source installation: checks explicit
 * `LINGER_COMPUTER_DAEMON` first, then this instance's active release bundle
 * under `<instance.root>/computer/release` and sibling locations beside
 * `instance.computerExecutable`, then packaged Electron resources beside
 * `execPath`, and finally falls back to `PATH`.
 */
export function resolveSourceDaemonExecutable(
  instance: { root: string; computerExecutable?: string },
  env: NodeJS.ProcessEnv = process.env,
  platform: NodeJS.Platform = process.platform,
  execPath: string = process.execPath,
): string | undefined {
  const explicitEnv = envValue(env, "LINGER_COMPUTER_DAEMON", platform)?.trim();
  if (explicitEnv) {
    const resolved = isExecutableFile(explicitEnv, platform);
    if (resolved) return resolved;
  }
  const binary =
    platform === "win32"
      ? "linger-computer-daemon.exe"
      : "linger-computer-daemon";
  const pathApi = platform === "win32" ? path.win32 : path;
  const candidates: string[] = [];
  const releaseDir = pathApi.join(instance.root, "computer", "release");
  try {
    const activeBundle = readFileSync(
      pathApi.join(releaseDir, "active-bundle"),
      "utf8",
    ).trim();
    if (
      activeBundle &&
      !activeBundle.includes("/") &&
      !activeBundle.includes("\\") &&
      activeBundle !== "." &&
      activeBundle !== ".."
    ) {
      candidates.push(pathApi.join(releaseDir, activeBundle, "daemon", binary));
    }
  } catch {
    // Active release bundle has not been installed yet.
  }
  const computerExe = instance.computerExecutable?.trim();
  if (computerExe && isAbsoluteForPlatform(computerExe, platform)) {
    const exeDir = pathApi.dirname(computerExe);
    candidates.push(
      pathApi.join(exeDir, "..", "daemon", binary),
      pathApi.join(exeDir, binary),
    );
  }
  for (const candidate of candidates) {
    const resolved = isExecutableFile(candidate, platform);
    if (resolved) return resolved;
  }
  return (
    resolveDaemonExecutable(env, undefined, platform, execPath) ?? undefined
  );
}
