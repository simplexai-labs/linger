// Windows path normalization and built-in tool guards for the managed Pi
// extension (staged alongside extensions/pi-mcp.mjs).

import os from "node:os";
import { join, resolve, win32 } from "node:path";
import { fileURLToPath } from "node:url";

const UNICODE_SPACES_PATTERN = /[\u00A0\u2000-\u200A\u202F\u205F\u3000]/gu;
const WINDOWS_RESERVED_DEVICE_PATTERN =
  /^(?:con|conin\$|conout\$|prn|aux|nul|com[1-9]|lpt[1-9])$/iu;
const WINDOWS_DEVICE_NAMESPACE_PATTERN = /^[/\\]{2}\.[/\\]/u;
const WINDOWS_DEVICE_GUARDED_TOOLS = new Set([
  "read",
  "write",
  "edit",
  "grep",
  "find",
  "ls",
]);
const WINDOWS_SEARCH_GUARDED_TOOLS = new Set(["find", "grep"]);
const WINDOWS_DRIVE_PREFIX_PATTERN =
  /^\/(?:mnt[/\\]|cygdrive[/\\])?([A-Za-z])(?:[/\\](.*))?$/iu;
const WINDOWS_HOME_ENV_PREFIX_PATTERN =
  /^(?:\$(?:env:)?(?:USERPROFILE|HOME)|\$\{(?:env:)?(?:USERPROFILE|HOME)\}|%HOMEDRIVE%%HOMEPATH%|%(?:USERPROFILE|HOMEPATH|HOME)%)(?:([/\\])(.*))?$/iu;

export function normalizeRawToolPath(rawPath) {
  if (typeof rawPath !== "string") {
    return "";
  }
  let candidate = rawPath.replace(UNICODE_SPACES_PATTERN, " ").trim();
  if (candidate.startsWith("@")) {
    candidate = candidate.slice(1).trim();
  }
  return candidate;
}

function stripWin32ExtendedPrefix(value) {
  if (value.startsWith("\\\\?\\UNC\\") || value.startsWith("//?/UNC/")) {
    return `\\\\${value.slice(8)}`;
  }
  if (value.startsWith("\\\\?\\") || value.startsWith("//?/")) {
    return value.slice(4);
  }
  return value;
}

function isWindowsLikePath(value) {
  return (
    typeof value === "string" &&
    (/^[A-Za-z]:(?:[/\\]|$)/u.test(value) || value.startsWith("\\\\"))
  );
}

function decodeFileUrlPath(candidate, { allowPosixFallback = false } = {}) {
  if (!/^file:\/\//iu.test(candidate)) {
    return { path: candidate, isFileUrl: false, invalid: false };
  }
  try {
    return {
      path: fileURLToPath(candidate, { windows: true }),
      isFileUrl: true,
      invalid: false,
    };
  } catch {
    if (allowPosixFallback) {
      try {
        return {
          path: fileURLToPath(candidate, { windows: false }),
          isFileUrl: true,
          invalid: false,
        };
      } catch {
        // Fall through to invalid result below.
      }
    }
    return { path: candidate, isFileUrl: true, invalid: true };
  }
}

/**
 * Refuses Windows `read`, `write`, `edit`, `grep`, `find`, and `ls` calls
 * targeting Win32 reserved device paths (`CON`, `CONIN$`, `CONOUT$`, `PRN`,
 * `AUX`, `NUL`, `COM1`-`COM9`, `LPT1`-`LPT9`, including drive-relative forms
 * such as `C:CON` and with extensions/streams, or `\\.\` / `//./` /
 * mixed-slash device namespace paths) before execution so tool calls never
 * hang or error on OS devices.
 */
export function refuseWindowsReservedDevicePath(
  event,
  { platform = process.platform } = {},
) {
  if (
    platform !== "win32" ||
    !WINDOWS_DEVICE_GUARDED_TOOLS.has(event?.toolName)
  ) {
    return undefined;
  }
  const raw = normalizeRawToolPath(event?.input?.path);
  if (!raw) {
    return undefined;
  }
  const decoded = decodeFileUrlPath(raw);
  if (decoded.invalid) {
    return undefined;
  }
  const candidate = decoded.path;
  if (WINDOWS_DEVICE_NAMESPACE_PATTERN.test(candidate)) {
    return {
      block: true,
      reason:
        `Cannot access "${candidate}" with \`${event.toolName}\` because it targets the Windows Win32 device namespace. ` +
        "Use a normal workspace file path instead.",
    };
  }
  const stripped = stripWin32ExtendedPrefix(candidate);
  const segments = stripped.split(/[/\\]+/u);
  for (let index = 0; index < segments.length; index += 1) {
    let segment = segments[index];
    if (!segment) {
      continue;
    }
    if (index === 0 && /^[A-Za-z]:/u.test(segment)) {
      segment = segment.slice(2);
      if (!segment) {
        continue;
      }
    }
    const trimmed = segment.replace(/[. ]+$/u, "");
    if (!trimmed) {
      continue;
    }
    const stem = trimmed.split(/[.:]/u, 1)[0].trim();
    if (WINDOWS_RESERVED_DEVICE_PATTERN.test(stem)) {
      return {
        block: true,
        reason:
          `Cannot access "${candidate}" with \`${event.toolName}\` because "${segment}" resolves to a Windows reserved device name (${stem.toUpperCase()}), which hangs or fails on Windows. ` +
          "Use a normal workspace file path instead (or /dev/null / $null in shell commands).",
      };
    }
  }
  return undefined;
}

/**
 * Normalizes a raw Windows built-in tool path (`@` prefix, `file://` URLs,
 * `\\?\` extended prefixes, MSYS/WSL/Cygwin `/c`, `/mnt/c`, `/cygdrive/c`
 * drive prefixes, `~`, and unexpanded Windows/POSIX home environment
 * references) into a normalized path form shared by both the wide-search guard
 * and `grep`'s path resolver.
 */
export function normalizeWindowsSearchPath(
  rawValue,
  homedir = os.homedir(),
  { allowPosixFileUrl = false, pathOps } = {},
) {
  const raw = normalizeRawToolPath(rawValue);
  if (!raw) {
    return {
      path: "",
      isMsysRoot: false,
      isHomeRootOrAbove: false,
      invalidFileUrl: false,
    };
  }
  const decoded = decodeFileUrlPath(raw, {
    allowPosixFallback: allowPosixFileUrl,
  });
  if (decoded.invalid) {
    return {
      path: raw,
      isMsysRoot: false,
      isHomeRootOrAbove: false,
      invalidFileUrl: true,
    };
  }
  let candidate = stripWin32ExtendedPrefix(decoded.path);
  const isUnc = candidate.startsWith("\\\\") || candidate.startsWith("//");
  const slashed = candidate.replace(/\\+/gu, "/").replace(/\/+/gu, "/");
  if (
    slashed === "/" ||
    (!isUnc && (slashed === "/proc" || slashed.startsWith("/proc/")))
  ) {
    return {
      path: "/",
      isMsysRoot: true,
      isHomeRootOrAbove: false,
      invalidFileUrl: false,
    };
  }
  const useWinJoin = pathOps === win32 || isWindowsLikePath(homedir);
  const joinFn = pathOps?.join ?? (useWinJoin ? win32.join : join);
  let homeRest;
  if (candidate === "~") {
    homeRest = "";
  } else if (candidate.startsWith("~/") || candidate.startsWith("~\\")) {
    homeRest = candidate.slice(2);
  } else {
    const homeEnvMatch = WINDOWS_HOME_ENV_PREFIX_PATTERN.exec(candidate);
    if (homeEnvMatch) {
      homeRest = homeEnvMatch[2] ?? "";
    }
  }
  let isHomeRootOrAbove = false;
  if (homeRest !== undefined) {
    const normalizedRest = win32.normalize(homeRest || ".");
    isHomeRootOrAbove =
      normalizedRest === "." ||
      normalizedRest === ".." ||
      normalizedRest.startsWith("..\\");
    if (homedir) {
      const effectiveRest = useWinJoin
        ? homeRest
        : homeRest.replace(/\\+/gu, "/");
      candidate = effectiveRest ? joinFn(homedir, effectiveRest) : homedir;
    }
  }
  if (!isUnc) {
    const drivePrefix = WINDOWS_DRIVE_PREFIX_PATTERN.exec(candidate);
    if (drivePrefix) {
      const drive = drivePrefix[1].toUpperCase();
      const rest = (drivePrefix[2] ?? "").replace(/\//gu, "\\");
      candidate = `${drive}:\\${rest}`;
    } else if (/^[A-Za-z]:$/u.test(candidate)) {
      candidate = `${candidate.toUpperCase()}\\`;
    }
  }
  return {
    path: candidate,
    isMsysRoot: false,
    isHomeRootOrAbove,
    invalidFileUrl: false,
  };
}

/**
 * Resolves a built-in tool path against `baseCwd` using the same normalization
 * rules as `refuseWindowsWideBuiltinSearch` (`file://`, `/mnt/<drive>`,
 * `/cygdrive/<drive>`, `/<drive>`, `~`, and home env references).
 */
export function resolveWindowsBuiltinPath(
  rawPath,
  baseCwd,
  { homedir = os.homedir(), windowsPaths } = {},
) {
  const effectiveRaw = normalizeRawToolPath(rawPath || ".") || ".";
  const useWindowsBase =
    typeof windowsPaths === "boolean"
      ? windowsPaths
      : process.platform === "win32" || isWindowsLikePath(baseCwd);
  const normalized = normalizeWindowsSearchPath(effectiveRaw, homedir, {
    allowPosixFileUrl: !useWindowsBase,
    pathOps: useWindowsBase ? win32 : { join, resolve },
  });
  if (normalized.invalidFileUrl) {
    return effectiveRaw;
  }
  const target = normalized.path || ".";
  const useWin32 = useWindowsBase || isWindowsLikePath(target);
  return useWin32 ? win32.resolve(baseCwd, target) : resolve(baseCwd, target);
}

function trimWinTrailingSlashes(p) {
  const cleaned = stripWin32ExtendedPrefix(p);
  if (/^[A-Za-z]:\\?$/u.test(cleaned)) {
    return `${cleaned[0].toUpperCase()}:\\`;
  }
  if (cleaned === "\\" || cleaned === "/") {
    return "\\";
  }
  return cleaned.replace(/[\\/]+$/u, "");
}

/**
 * Refuses Windows built-in `find` and `grep` calls targeting MSYS root (`/`),
 * a Windows drive root (`C:\`, `/mnt/c`, `/cygdrive/c`, `file:///C:/`),
 * `<drive>:\Users`, `<drive>:\Users\<user>`, or the user home directory
 * (including `~`, `$USERPROFILE`, `%USERPROFILE%`, `$HOME`, `%HOMEPATH%`, and
 * `$env:USERPROFILE`), which can traverse AppData and NTFS junctions.
 * Workspace directories, `./playground/<taskId>`, and explicit subdirectories
 * like `~/Downloads` or `$USERPROFILE/Desktop/project` are allowed.
 */
export function refuseWindowsWideBuiltinSearch(
  event,
  {
    platform = process.platform,
    cwd = process.cwd(),
    homedir = os.homedir(),
  } = {},
) {
  if (
    platform !== "win32" ||
    !WINDOWS_SEARCH_GUARDED_TOOLS.has(event?.toolName)
  ) {
    return undefined;
  }
  const effectiveCwdNorm = normalizeWindowsSearchPath(cwd, homedir, {
    pathOps: win32,
  });
  const effectiveCwd = effectiveCwdNorm.path || cwd || ".";
  const normalizedHome = homedir
    ? trimWinTrailingSlashes(
        win32.resolve(
          effectiveCwd,
          normalizeWindowsSearchPath(homedir, homedir, { pathOps: win32 })
            .path || homedir,
        ),
      ).toLowerCase()
    : "";
  const inputPath = event?.input?.path;
  const parsed =
    typeof inputPath === "string" && inputPath.trim() !== ""
      ? normalizeWindowsSearchPath(inputPath, homedir, { pathOps: win32 })
      : {
          path: "",
          isMsysRoot: effectiveCwdNorm.isMsysRoot,
          isHomeRootOrAbove: effectiveCwdNorm.isHomeRootOrAbove,
          invalidFileUrl: false,
        };
  if (parsed.isMsysRoot) {
    return {
      block: true,
      reason:
        `Refused \`${event.toolName}\` on "/" on Windows because searching the root filesystem can hang on MSYS2 /proc/registry or NTFS junctions. ` +
        'Pass an explicit workspace path or subdirectory (for example ".", "./playground/<task>", or "~/Downloads").',
    };
  }
  if (parsed.isHomeRootOrAbove && !homedir) {
    return {
      block: true,
      reason:
        `Refused \`${event.toolName}\` on "${parsed.path}" on Windows because searching the user home root can hang on NTFS junctions and AppData. ` +
        'Scope `path` to "." or an explicit subdirectory (for example "./playground/<task>" or "~/Downloads").',
    };
  }
  if (parsed.invalidFileUrl) {
    return undefined;
  }
  const resolved = trimWinTrailingSlashes(
    parsed.path
      ? win32.resolve(effectiveCwd, parsed.path)
      : win32.resolve(effectiveCwd),
  );
  const isBlocked =
    parsed.isHomeRootOrAbove ||
    resolved === "\\" ||
    /^[A-Za-z]:\\$/u.test(resolved) ||
    /^[A-Za-z]:\\users$/iu.test(resolved) ||
    /^[A-Za-z]:\\users\\[^\\]+$/iu.test(resolved) ||
    (normalizedHome !== "" && resolved.toLowerCase() === normalizedHome);
  if (!isBlocked) {
    return undefined;
  }
  return {
    block: true,
    reason:
      `Refused \`${event.toolName}\` on "${resolved}" on Windows because searching a drive root, Users directory, or user home root can hang on NTFS junctions and AppData. ` +
      'Scope `path` to "." or an explicit subdirectory (for example "./playground/<task>" or "~/Downloads").',
  };
}
