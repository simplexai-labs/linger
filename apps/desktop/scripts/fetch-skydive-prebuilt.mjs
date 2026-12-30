#!/usr/bin/env node
/**
 * Fetch and verify the pinned linger-skydive prebuilt bundle for a desktop target.
 *
 * Resolution order:
 * 1. LINGER_SKYDIVE_PREBUILT_DIR  — local unpacked bundle directory (dev / local packaging)
 * 2. LINGER_SKYDIVE_ARCHIVE_FILE  — local .tar.gz / .zip archive
 * 3. apps/desktop/skydive-manifest.json download URL + SHA-256 verification
 *
 * Output layout:
 *   apps/desktop/dist/skydive/<target>/
 *   ├── manifest.json
 *   ├── runtime/linger-skydive.mjs
 *   └── native/ (LingerSkydive.app | skydive-helper.exe)
 */
import { createHash } from "node:crypto";
import { execFileSync } from "node:child_process";
import {
  cpSync,
  existsSync,
  mkdirSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const DESKTOP = path.resolve(HERE, "..");
const MANIFEST_PATH = path.join(DESKTOP, "skydive-manifest.json");

export const SKYDIVE_NATIVE_TARGETS = new Set([
  "darwin-arm64",
  "darwin-x64",
  "win32-x64",
]);

function sha256File(filePath) {
  const hash = createHash("sha256");
  hash.update(readFileSync(filePath));
  return hash.digest("hex");
}

function verifyExtractedBundle(destDir, target) {
  const manifestFile = path.join(destDir, "manifest.json");
  const runtimeEntry = path.join(destDir, "runtime", "linger-skydive.mjs");
  if (!existsSync(manifestFile)) {
    throw new Error(
      `Skydive prebuilt bundle missing manifest.json: ${destDir}`,
    );
  }
  if (!existsSync(runtimeEntry)) {
    throw new Error(
      `Skydive prebuilt bundle missing runtime/linger-skydive.mjs: ${destDir}`,
    );
  }
  if (target.startsWith("darwin-")) {
    const macExec = path.join(
      destDir,
      "native",
      "LingerSkydive.app",
      "Contents",
      "MacOS",
      "linger-skydive",
    );
    if (!existsSync(macExec)) {
      throw new Error(`Skydive macOS bundle missing executable: ${macExec}`);
    }
  } else if (target === "win32-x64") {
    const winExe = path.join(destDir, "native", "skydive-helper.exe");
    if (!existsSync(winExe)) {
      throw new Error(`Skydive Windows bundle missing executable: ${winExe}`);
    }
  }
}

function extractArchive(archivePath, destDir, target) {
  rmSync(destDir, { recursive: true, force: true });
  mkdirSync(destDir, { recursive: true });
  if (target.startsWith("win32-") || archivePath.endsWith(".zip")) {
    if (process.platform === "win32") {
      execFileSync(
        "powershell",
        [
          "-NoProfile",
          "-NonInteractive",
          "-Command",
          "Expand-Archive -LiteralPath $env:_SKYDIVE_ARCHIVE_PATH -DestinationPath $env:_SKYDIVE_DEST_DIR -Force",
        ],
        {
          stdio: "inherit",
          env: {
            ...process.env,
            _SKYDIVE_ARCHIVE_PATH: archivePath,
            _SKYDIVE_DEST_DIR: destDir,
          },
        },
      );
    } else {
      try {
        execFileSync("unzip", ["-oq", archivePath, "-d", destDir], {
          stdio: "inherit",
        });
      } catch (err) {
        // Info-ZIP exits 1 on non-fatal warnings such as Windows backslash
        // separators created by PowerShell Compress-Archive; verifyExtractedBundle
        // immediately verifies every required file unpacked cleanly.
        if (err?.status !== 1) throw err;
      }
    }
  } else {
    execFileSync("tar", ["-xzf", archivePath, "-C", destDir], {
      stdio: "inherit",
    });
  }
}

export async function fetchSkydivePrebuilt(options = {}) {
  const target = options.target ?? `${process.platform}-${process.arch}`;
  const destDir =
    options.destDir ?? path.join(DESKTOP, "dist", "skydive", target);
  const manifestPath = options.manifestPath ?? MANIFEST_PATH;
  const manifest = JSON.parse(readFileSync(manifestPath, "utf8"));
  const targetEntry = manifest.targets?.[target];
  if (!targetEntry) {
    throw new Error(`Target "${target}" not listed in ${manifestPath}`);
  }

  const localDir =
    options.localDir ?? process.env.LINGER_SKYDIVE_PREBUILT_DIR?.trim();
  if (localDir) {
    const resolved = path.resolve(localDir);
    verifyExtractedBundle(resolved, target);
    rmSync(destDir, { recursive: true, force: true });
    mkdirSync(path.dirname(destDir), { recursive: true });
    cpSync(resolved, destDir, { recursive: true, verbatimSymlinks: true });
    verifyExtractedBundle(destDir, target);
    return { source: "local-dir", destDir, target };
  }

  const localArchive =
    options.localArchive ?? process.env.LINGER_SKYDIVE_ARCHIVE_FILE?.trim();
  if (localArchive) {
    const resolved = path.resolve(localArchive);
    if (!existsSync(resolved)) {
      throw new Error(
        `LINGER_SKYDIVE_ARCHIVE_FILE does not exist: ${resolved}`,
      );
    }
    const actualSha = sha256File(resolved);
    if (
      targetEntry.sha256 &&
      !/^0+$/.test(targetEntry.sha256) &&
      !options.allowUnpinnedLocal &&
      actualSha !== targetEntry.sha256
    ) {
      throw new Error(
        `SHA-256 mismatch for ${resolved}: expected ${targetEntry.sha256}, got ${actualSha}`,
      );
    }
    extractArchive(resolved, destDir, target);
    verifyExtractedBundle(destDir, target);
    return { source: "local-archive", destDir, target, sha256: actualSha };
  }

  // Already staged and matches expected manifest version?
  const existingManifest = path.join(destDir, "manifest.json");
  if (existsSync(existingManifest) && !options.force) {
    try {
      const staged = JSON.parse(readFileSync(existingManifest, "utf8"));
      if (staged.version === manifest.version && staged.target === target) {
        verifyExtractedBundle(destDir, target);
        return { source: "cached", destDir, target };
      }
    } catch {
      // Re-fetch on corrupt manifest
    }
  }

  if (
    (!targetEntry.sha256 || !targetEntry.sha256.trim()) &&
    process.env.LINGER_SKIP_SKYDIVE_PREBUILT === "1"
  ) {
    return { source: "skipped", destDir, target, skipped: true };
  }

  if (!targetEntry.url) {
    throw new Error(`Invalid skydive-manifest.json URL for ${target}`);
  }
  let parsedUrl;
  try {
    parsedUrl = new URL(targetEntry.url);
  } catch {
    throw new Error(`Invalid skydive-manifest.json URL for ${target}`);
  }
  const allowedPrefix = "/simplexai-labs/linger-skydive/releases/download/";
  if (
    parsedUrl.protocol !== "https:" ||
    parsedUrl.username !== "" ||
    parsedUrl.password !== "" ||
    parsedUrl.search !== "" ||
    parsedUrl.hash !== "" ||
    parsedUrl.hostname !== "github.com" ||
    !parsedUrl.pathname.startsWith(allowedPrefix)
  ) {
    throw new Error(
      `Disallowed skydive-manifest.json URL origin/path for ${target}: ${targetEntry.url}`,
    );
  }
  if (!targetEntry.sha256 || !/^[0-9a-f]{64}$/.test(targetEntry.sha256)) {
    throw new Error(
      `skydive-manifest.json is missing a pinned 64-hex sha256 for ${target} (set LINGER_SKYDIVE_PREBUILT_DIR for local dev)`,
    );
  }

  const cacheDir = path.join(DESKTOP, ".cache", "skydive");
  mkdirSync(cacheDir, { recursive: true });
  const archivePath = path.join(cacheDir, targetEntry.archive);

  if (
    !existsSync(archivePath) ||
    sha256File(archivePath) !== targetEntry.sha256
  ) {
    const res = await fetch(targetEntry.url, { redirect: "follow" });
    if (!res.ok) {
      throw new Error(
        `Failed to download ${targetEntry.url}: HTTP ${res.status}`,
      );
    }
    const bytes = new Uint8Array(await res.arrayBuffer());
    const partPath = `${archivePath}.${process.pid}.part`;
    writeFileSync(partPath, bytes);
    const actualSha = sha256File(partPath);
    if (actualSha !== targetEntry.sha256) {
      rmSync(partPath, { force: true });
      throw new Error(
        `Downloaded archive SHA-256 mismatch for ${target}: expected ${targetEntry.sha256}, got ${actualSha}`,
      );
    }
    renameSync(partPath, archivePath);
  }

  extractArchive(archivePath, destDir, target);
  verifyExtractedBundle(destDir, target);
  return {
    source: "remote",
    destDir,
    target,
    sha256: targetEntry.sha256,
  };
}

if (
  process.argv[1] &&
  path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  const args = process.argv.slice(2);
  let target;
  let force = false;
  let allowUnpinnedLocal = false;
  for (let i = 0; i < args.length; i += 1) {
    if (args[i] === "--target" && args[i + 1]) {
      target = args[++i];
    } else if (args[i] === "--force") {
      force = true;
    } else if (args[i] === "--allow-unpinned-local") {
      allowUnpinnedLocal = true;
    }
  }
  const result = await fetchSkydivePrebuilt({
    target,
    force,
    allowUnpinnedLocal,
  });
  console.log(JSON.stringify(result));
}
