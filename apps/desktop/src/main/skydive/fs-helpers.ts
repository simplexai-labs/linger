import { lstatSync, readFileSync, realpathSync } from "node:fs";

import { isPathWithinRoot } from "../local-models-storage.js";

export const MAX_STATE_BYTES = 512 * 1024;
export const MAX_KEY_BYTES = 4 * 1024;
export const MAX_LIBRARY_MODEL_FILES = 128;

export function readContainedRegularUtf8(
  filePath: string,
  maxBytes: number,
  allowedRoots: readonly (string | undefined)[],
): string | undefined {
  if (!filePath || filePath.includes("\0")) return undefined;
  const resolvedRoots: string[] = [];
  for (const root of allowedRoots) {
    if (!root || root.includes("\0")) continue;
    try {
      resolvedRoots.push(realpathSync(root));
    } catch {
      // Missing optional roots are ignored; at least one real root must exist.
    }
  }
  if (resolvedRoots.length === 0) return undefined;

  try {
    const leafStat = lstatSync(filePath);
    if (
      !leafStat.isFile() ||
      leafStat.isSymbolicLink() ||
      leafStat.size > maxBytes
    ) {
      return undefined;
    }
    const targetReal = realpathSync(filePath);
    if (
      !resolvedRoots.some((rootReal) =>
        isPathWithinRoot(rootReal, targetReal, process.platform),
      )
    ) {
      return undefined;
    }
    const realStat = lstatSync(targetReal);
    if (
      !realStat.isFile() ||
      realStat.isSymbolicLink() ||
      realStat.size > maxBytes
    ) {
      return undefined;
    }
    return readFileSync(targetReal, "utf8");
  } catch {
    return undefined;
  }
}

export function readJsonObject(
  filePath: string,
  allowedRoots: readonly (string | undefined)[],
): Record<string, unknown> | undefined {
  const raw = readContainedRegularUtf8(filePath, MAX_STATE_BYTES, allowedRoots);
  if (!raw) return undefined;
  try {
    const parsed: unknown = JSON.parse(raw);
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
      return parsed as Record<string, unknown>;
    }
    return undefined;
  } catch {
    return undefined;
  }
}

export function nonEmptyString(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() ? value.trim() : undefined;
}

export function asRecord(value: unknown): Record<string, unknown> | undefined {
  return value && typeof value === "object" && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

export function normalizeLoopbackV1Url(rawUrl: string): string | undefined {
  try {
    const url = new URL(rawUrl.trim());
    if (url.protocol !== "http:") return undefined;
    if (url.username || url.password) return undefined;
    const host = url.hostname.toLowerCase();
    if (
      host !== "127.0.0.1" &&
      host !== "localhost" &&
      host !== "::1" &&
      host !== "[::1]"
    ) {
      return undefined;
    }
    const cleanPath = url.pathname.replace(/\/+$/, "");
    url.pathname = cleanPath.endsWith("/v1")
      ? cleanPath
      : `${cleanPath}/v1`.replace(/\/+/g, "/");
    return url.toString().replace(/\/+$/, "");
  } catch {
    return undefined;
  }
}
