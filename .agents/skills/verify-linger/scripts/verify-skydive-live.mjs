#!/usr/bin/env node
// Cross-platform (macOS, Windows, Linux, Web) live verifier and Test Map helper
// for Linger Desktop's Skydive thin-host integration (features/skydive.md).
//
// Strict scope boundary:
//   - Verifies Linger Desktop thin-host integration, bundle integrity, host
//     BYOK/Local/Voice linkage, process hygiene, log health, secrecy, and
//     upgrade regressions ONLY.
//   - Model accuracy and grounding benchmarks (OSWorld-G, ScreenSpot-Pro,
//     Skydive-Arena, SkydiveCapBench) live exclusively in simplexai-labs/linger-skydive.

import { createHash } from "node:crypto";
import {
  accessSync,
  constants as fsConstants,
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  writeFileSync,
} from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import { parseArgs } from "node:util";

import { isDirectRun, listProcesses, redactObject } from "./host-helpers.mjs";
import { statPrivateFileOnly } from "./verify-models-setup-live.mjs";

// --- Authoritative 37-Case Permanent Skydive Test Map Inventory ------------

export const SKYDIVE_TEST_MAP_CASES = Object.freeze([
  // Boot, bundle integrity & post-daemon stability (SKY-BOOT-01..05)
  {
    id: "SKY-BOOT-01",
    group: "boot",
    title:
      "Surface availability & packaged/store bundle integrity (manifest.json, arch, SHA-256, executable companion)",
    platforms: {
      web: "required",
      linux: "required",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-BOOT-02",
    group: "boot",
    title:
      "Post-ComputerDaemon computer.runtime (>20 s) provision stability (zero models/state wipe or HTTP 401)",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-BOOT-03",
    group: "boot",
    title:
      "Space Rail bottom launcher state badges, click toggle & Settings sidebar bottom position",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-BOOT-04",
    group: "boot",
    title:
      "Mid-session ComputerDaemon restart / reload re-provisioning & subscription fail-closed guard",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-BOOT-05",
    group: "boot",
    title:
      "Custom installation home (local-server.json / LINGER_HOME) & non-ASCII + space user paths",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },

  // Host model linkage (SKY-MODEL-01..07)
  {
    id: "SKY-MODEL-01",
    group: "model",
    title:
      "BYOK linkage & click-to-expand row (openai-chat, openai-responses, custom-URL anthropic)",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-MODEL-02",
    group: "model",
    title:
      "Local vision model discovery (runtime-index.json + library/models/*.json) & multi-quant switching",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-MODEL-03",
    group: "model",
    title:
      "Live fs.watch hot-sync from Settings > Models & window-focus convergence without restart",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-MODEL-04",
    group: "model",
    title:
      "Unconfigured model guidance, stale adapter-error suppression & fail-closed BYOK removal",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-MODEL-05",
    group: "model",
    title:
      "Serialized host.update_provision concurrency & legacy auto model-source.json priority",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-MODEL-06",
    group: "model",
    title:
      "Model Settings deep link (/t/:tenantId/settings/models), pref preservation & return sync",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-MODEL-07",
    group: "model",
    title:
      "System proxy inheritance vs loopback bypass & offline local vision/voice inference under fault proxy",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },

  // Host voice & microphone linkage (SKY-VOICE-01..06)
  {
    id: "SKY-VOICE-01",
    group: "voice",
    title:
      "Local STT & TTS discovery precedence (speech/runtime.json & tts/config.json vs stale runtime-index)",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-VOICE-02",
    group: "voice",
    title:
      "Voice Ready vs Standby badge & zero spurious SenseVoice error when STT is stopped",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-VOICE-03",
    group: "voice",
    title:
      "Live fs.watch Voice sidecar start/stop sync pushing updated STT/TTS loopback endpoints",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-VOICE-04",
    group: "voice",
    title:
      "Cloud Voice (xAI/OpenAI/Soniox), explicit provider, LINGER_LOCAL_SPEECH=off & system TTS fidelity",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-VOICE-05",
    group: "voice",
    title:
      "Microphone selector parity with Live Call / Meeting (deviceStorageKey) & permission flow",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-VOICE-06",
    group: "voice",
    title:
      "Concurrent microphone coexistence (Live Call / Meeting Recording + Skydive voice) with clean release",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },

  // Preferences, hotkeys & task memory (SKY-PREF-01..04)
  {
    id: "SKY-PREF-01",
    group: "pref",
    title:
      "Platform Hotkey preset dropdown, custom retention, native hot-update & Windows conflict badge",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-PREF-02",
    group: "pref",
    title:
      "Mouse Speed selector (deliberate/balanced/fast) persistence & host.update_provision propagation",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-PREF-03",
    group: "pref",
    title:
      "Custom Instructions modal (save/edit/clear, 8,000-char limit), preview & child propagation",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-PREF-04",
    group: "pref",
    title:
      "Clear Task Memory (running RPC & offline skydive.sqlite3* + episodic-timeline.sqlite3* unlink)",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },

  // Floating capsule & live turn main flow (SKY-CAPSULE-01..06)
  {
    id: "SKY-CAPSULE-01",
    group: "capsule",
    title:
      "Floating capsule invoke & hide via native global hotkey and Space Rail launcher; None disables hotkey",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-CAPSULE-02",
    group: "capsule",
    title:
      "Real end-to-end text turn: HTTP 200, task_finished completed, non-zero tokens & zero 401",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-CAPSULE-03",
    group: "capsule",
    title:
      "Non-ASCII / CJK & IME composition safety in floating capsule without premature submit",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-CAPSULE-04",
    group: "capsule",
    title:
      "Safety confirmation (confirm.respond) & password/protected-app pause (input_nack)",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-CAPSULE-05",
    group: "capsule",
    title:
      "Mid-turn interruption (Esc / launcher Stop) & human takeover yield with clean next turn",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-CAPSULE-06",
    group: "capsule",
    title:
      "Multi-display mixed-DPI / negative-origin coordinate alignment, Esc x2 release & unplug bounds recovery",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },

  // OS permissions & platform boundaries (SKY-PERM-01..03)
  {
    id: "SKY-PERM-01",
    group: "perm",
    title:
      "macOS 3-TCC conditional card (hidden when all granted; missing-only rows, Allow, Settings, Relaunch)",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "na",
    },
  },
  {
    id: "SKY-PERM-02",
    group: "perm",
    title:
      "Windows zero-TCC native runtime (WGC/WDA_EXCLUDEFROMCAPTURE/Win32-UIA/WASAPI, allowlisted ms-settings)",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "na",
      win32: "required",
    },
  },
  {
    id: "SKY-PERM-03",
    group: "perm",
    title:
      "Web plain-browser Desktop-only notice & Linux hidden launcher / unavailable boundary",
    platforms: {
      web: "required",
      linux: "required",
      darwin: "na",
      win32: "na",
    },
  },

  // Recovery, hot-swap, upgrade regression & secrecy (SKY-UPG-01..06)
  {
    id: "SKY-UPG-01",
    group: "upg",
    title:
      "Child crash exponential-backoff auto-restart & explicit Quit leaving zero zombie companions",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-UPG-02",
    group: "upg",
    title:
      "Host sleep/wake & display reconfiguration recovery with live hotkey and fresh frame capture",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-UPG-03",
    group: "upg",
    title:
      "V2 BundleStore reloadBundle() live hot-swap & automatic rollback on broken/missing store bundle",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-UPG-04",
    group: "upg",
    title:
      "Previous-release Desktop upgrade preserving prefs, BYOK/Voice linkage, TCC, zero stale-path procs & turn",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-UPG-05",
    group: "upg",
    title:
      "Credential secrecy & privacy audit (0600/DACL, stdin/IPC only, zero API keys/tokens in argv/logs/zip)",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
  {
    id: "SKY-UPG-06",
    group: "upg",
    title:
      "Mid-turn V2 hot-swap / NSIS file-lock release, macOS codesign TeamID/DR TCC parity & IPC auth refusal",
    platforms: {
      web: "na",
      linux: "na",
      darwin: "required",
      win32: "required",
    },
  },
]);

export const ALL_SKYDIVE_CASE_IDS = Object.freeze(
  SKYDIVE_TEST_MAP_CASES.map((item) => item.id),
);

const REGRESSION_PATTERNS = Object.freeze([
  {
    kind: "http_401",
    regex:
      /\bHTTP\s+401\b|no API key was sent|invalid[_ -]?api[_ -]?key|authentication failed/i,
  },
  {
    kind: "stale_unconfigured_adapter",
    regex: /OpenAICompatibleModelAdapter requires a baseUrl/i,
  },
  {
    kind: "stale_sensevoice_error",
    regex: /Local SenseVoice STT sidecar is not running\./i,
  },
]);

const HARD_FAILURE_EVENTS = new Set([
  "skydive.thin_host.start_failed",
  "skydive.thin_host.restart_failed",
  "skydive.thin_host.relaunch_restart_failed",
  "skydive.thin_host.bundle_reload_failed_rolling_back",
  "skydive.thin_host.store_bundle_failed_fallback_shell",
  "skydive.thin_host.refresh_provision_failed",
  "skydive.thin_host.save_prefs_failed",
]);

const GENERIC_LOG_CREDENTIAL_PATTERNS = Object.freeze([
  {
    reason: "host_ipc_auth_leaked",
    regex: /host_ipc_token["']?\s*[:=]\s*["']?[a-zA-Z0-9_-]{8,}/i,
  },
  {
    reason: "api_key_pattern_leaked",
    regex: /\bsk-(?:proj-|ant-|live-)?[a-zA-Z0-9_-]{20,}\b/,
  },
  {
    reason: "bearer_auth_leaked",
    regex: /\bBearer\s+[a-zA-Z0-9._-]{20,}\b/,
  },
  {
    reason: "x_api_key_header_leaked",
    regex: /\bx-api-key["']?\s*[:=]\s*["']?[a-zA-Z0-9._-]{16,}/i,
  },
]);

const PROCESS_SECRET_RE =
  /(?:--api[_-]?key(?:=|\s+)|host_ipc_token|sk-[a-zA-Z0-9_-]{16,}|Bearer\s+[a-zA-Z0-9._-]{16,})/i;

export function normalizePlatformName(platform = process.platform) {
  const raw = String(platform ?? "")
    .trim()
    .toLowerCase();
  if (raw === "macos" || raw === "mac" || raw === "osx") return "darwin";
  if (raw === "windows" || raw === "win") return "win32";
  if (raw === "linux" || raw === "darwin" || raw === "win32" || raw === "web") {
    return raw;
  }
  throw new Error(`Unsupported platform: ${platform}`);
}

export function filterSkydiveCasesForPlatform({
  platform = process.platform,
  filter = "all",
  includeNa = false,
} = {}) {
  const plat = normalizePlatformName(platform);
  const rawFilter = String(filter ?? "all")
    .trim()
    .toLowerCase();
  const allowedGroups = new Set([
    "boot",
    "model",
    "voice",
    "pref",
    "capsule",
    "perm",
    "upg",
  ]);
  const explicitIds =
    rawFilter !== "all" && !allowedGroups.has(rawFilter)
      ? new Set(
          rawFilter
            .split(",")
            .map((s) => s.trim().toUpperCase())
            .filter(Boolean),
        )
      : null;

  return SKYDIVE_TEST_MAP_CASES.filter((item) => {
    if (!includeNa && item.platforms[plat] === "na") return false;
    if (rawFilter === "all") return true;
    if (allowedGroups.has(rawFilter)) return item.group === rawFilter;
    return explicitIds ? explicitIds.has(item.id) : true;
  });
}

function readJsonSafe(filePath) {
  if (!filePath || !existsSync(filePath)) return null;
  try {
    const stat = lstatSync(filePath);
    if (!stat.isFile() || stat.isSymbolicLink()) return null;
    const parsed = JSON.parse(readFileSync(filePath, "utf8"));
    return parsed && typeof parsed === "object" ? parsed : null;
  } catch {
    return null;
  }
}

function readRegularSecretCanary(filePath, maxBytes = 4096) {
  if (!filePath || !existsSync(filePath)) return null;
  try {
    const stat = lstatSync(filePath);
    if (!stat.isFile() || stat.isSymbolicLink() || stat.size > maxBytes) {
      return null;
    }
    const raw = readFileSync(filePath, "utf8").trim();
    if (raw.length < 8) return null;
    // Skip raw binary key files containing NUL/control characters that cannot
    // meaningfully match UTF-8 log lines verbatim.
    for (let i = 0; i < raw.length; i += 1) {
      const code = raw.charCodeAt(i);
      if (code <= 8 || (code >= 14 && code <= 31)) return null;
    }
    return raw;
  } catch {
    return null;
  }
}

function canonicalizePathSafe(filePath) {
  const resolved = path.resolve(filePath);
  if (typeof realpathSync.native === "function") {
    try {
      return realpathSync.native(resolved);
    } catch {
      // Fall back to realpathSync below.
    }
  }
  try {
    return realpathSync(resolved);
  } catch {
    return resolved;
  }
}

function isPathInsideDir(rootDir, targetPath) {
  const rel = path.relative(rootDir, targetPath);
  return rel === "" || (!rel.startsWith("..") && !path.isAbsolute(rel));
}

export function checkOwnerOnlyFileMode(
  filePath,
  platform = process.platform,
  { enforceWindowsDacl = true, runCommandFn } = {},
) {
  const plat = normalizePlatformName(platform);
  if (!existsSync(filePath)) {
    return { path: filePath, exists: false, ok: true, modeOctal: null };
  }
  const stat = lstatSync(filePath);
  if (stat.isSymbolicLink() || !stat.isFile()) {
    return {
      path: filePath,
      exists: true,
      ok: false,
      modeOctal: null,
      error: "Expected regular non-symlink file",
    };
  }
  if (plat === "win32") {
    if (!enforceWindowsDacl) {
      return {
        path: filePath,
        exists: true,
        ok: true,
        modeOctal: "win32-appdata",
      };
    }
    const acl = statPrivateFileOnly(filePath, {
      platform: "win32",
      ...(runCommandFn ? { runCommandFn } : {}),
    });
    const ok = acl.ownerPrivate === true;
    const unexpected = acl.windowsAcl?.unexpectedAllowSids;
    const aclError =
      acl.windowsAcl?.error ??
      (Array.isArray(unexpected) && unexpected.length > 0
        ? `Unexpected Windows NTFS Allow SIDs: ${unexpected.join(", ")}`
        : "Insecure Windows NTFS ACL detected");
    return {
      path: filePath,
      exists: true,
      ok,
      modeOctal: "win32-dacl",
      ...(ok ? {} : { error: aclError }),
    };
  }
  const modeBits = stat.mode & 0o777;
  const modeOctal = `0${modeBits.toString(8)}`;
  const groupOrOther = modeBits & 0o077;
  return {
    path: filePath,
    exists: true,
    ok: groupOrOther === 0,
    modeOctal,
    ...(groupOrOther !== 0
      ? { error: `Expected owner-only 0600, found ${modeOctal}` }
      : {}),
  };
}

/**
 * Mirrors `BundleStore.activeSkydiveBundleDir()` (`apps/desktop/src/main/bundle-store.ts`):
 * resolves V2 `ReleasePointer` (`<lingerHome>/state/current.json` -> `releaseFile`
 * or `releases/<appVersion>/release.json`) `modules.skydive` (`source === "store"`)
 * ahead of the packaged shell baseline.
 */
export function resolveActiveSkydiveBundleDir({
  lingerHomeDir,
  shellBundleDir = null,
} = {}) {
  if (lingerHomeDir && existsSync(lingerHomeDir)) {
    const homeRoot = canonicalizePathSafe(lingerHomeDir);
    const current = readJsonSafe(
      path.join(lingerHomeDir, "state", "current.json"),
    );
    let releasePath = null;
    if (
      typeof current?.releaseFile === "string" &&
      current.releaseFile.trim()
    ) {
      const candidateRel = path.resolve(homeRoot, current.releaseFile.trim());
      if (existsSync(candidateRel)) {
        const canonicalRel = canonicalizePathSafe(candidateRel);
        if (isPathInsideDir(homeRoot, canonicalRel)) {
          releasePath = canonicalRel;
        }
      }
    }
    if (!releasePath) {
      const rawVer = current?.appVersion ?? current?.version;
      const version =
        typeof rawVer === "string" && rawVer.trim() ? rawVer.trim() : null;
      if (
        version &&
        !version.includes("/") &&
        !version.includes("\\") &&
        version !== ".."
      ) {
        const candidateRel = path.join(
          homeRoot,
          "releases",
          version,
          "release.json",
        );
        if (existsSync(candidateRel)) {
          const canonicalRel = canonicalizePathSafe(candidateRel);
          if (isPathInsideDir(homeRoot, canonicalRel)) {
            releasePath = canonicalRel;
          }
        }
      }
    }

    if (releasePath) {
      const release = readJsonSafe(releasePath);
      const entry = release?.modules?.skydive;
      if (
        entry &&
        entry.source === "store" &&
        typeof entry.path === "string" &&
        entry.path.trim()
      ) {
        const rawCandidate = path.resolve(homeRoot, entry.path.trim());
        if (existsSync(rawCandidate)) {
          const candidate = canonicalizePathSafe(rawCandidate);
          const runtimeFile = path.join(
            candidate,
            "runtime",
            "linger-skydive.mjs",
          );
          if (
            isPathInsideDir(homeRoot, candidate) &&
            existsSync(runtimeFile) &&
            isPathInsideDir(homeRoot, canonicalizePathSafe(runtimeFile))
          ) {
            return {
              bundleDir: candidate,
              source: "store",
              version:
                typeof entry.version === "string" && entry.version.trim()
                  ? entry.version.trim()
                  : null,
              artifactId:
                typeof entry.artifactId === "string" ? entry.artifactId : null,
            };
          }
        }
      }
    }
  }
  return {
    bundleDir: shellBundleDir,
    source: shellBundleDir ? "shell" : "none",
    version: null,
    artifactId: null,
  };
}

export function inspectSkydiveBundle(
  bundleDir,
  { platform = process.platform, arch = null } = {},
) {
  const plat = normalizePlatformName(platform);
  const issues = [];
  if (plat === "linux" && !bundleDir) {
    return {
      ok: true,
      skipped: true,
      reason: "Linux does not ship a default Skydive bundle",
      bundleDir: null,
      manifest: null,
      runtime: { exists: false, sha256: null, matchesManifest: false },
      companion: { exists: false, executable: false, path: null },
      issues: [],
    };
  }
  if (!bundleDir || !existsSync(bundleDir)) {
    return {
      ok: false,
      bundleDir: bundleDir ?? null,
      manifest: null,
      runtime: { exists: false, sha256: null, matchesManifest: false },
      companion: { exists: false, executable: false, path: null },
      issues: [`Skydive bundle directory missing: ${String(bundleDir)}`],
    };
  }

  const manifestPath = path.join(bundleDir, "manifest.json");
  const manifest = readJsonSafe(manifestPath);
  if (!manifest) {
    issues.push(`Missing or invalid manifest.json in ${bundleDir}`);
  } else {
    if (manifest.schemaVersion !== 1) {
      issues.push(
        `Unexpected manifest.schemaVersion: ${String(manifest.schemaVersion)}`,
      );
    }
    if (typeof manifest.version !== "string" || !manifest.version.trim()) {
      issues.push("manifest.json missing non-empty version");
    }
    if (
      (plat === "darwin" || plat === "win32") &&
      typeof manifest.target === "string" &&
      manifest.target.trim()
    ) {
      const targetNorm = manifest.target.trim().toLowerCase();
      if (!targetNorm.startsWith(`${plat}-`)) {
        issues.push(
          `Bundle target mismatch: expected ${plat}-*, got ${manifest.target}`,
        );
      } else if (
        arch &&
        targetNorm !== `${plat}-${String(arch).toLowerCase()}`
      ) {
        issues.push(
          `Bundle arch mismatch: expected ${plat}-${arch}, got ${manifest.target}`,
        );
      }
    }
  }

  const runtimeRel =
    typeof manifest?.runtime?.entry === "string" &&
    manifest.runtime.entry.trim()
      ? manifest.runtime.entry.trim()
      : path.join("runtime", "linger-skydive.mjs");
  const resolvedBundleRoot = path.resolve(bundleDir);
  const runtimePath = path.resolve(resolvedBundleRoot, runtimeRel);
  const runtimeInBundle = isPathInsideDir(resolvedBundleRoot, runtimePath);
  const runtimeExists = runtimeInBundle && existsSync(runtimePath);
  let actualSha256 = null;
  let matchesManifest = false;
  if (!runtimeInBundle) {
    issues.push(`Runtime entry escapes bundle directory: ${runtimeRel}`);
  } else if (!runtimeExists) {
    issues.push(`Missing runtime entry: ${runtimePath}`);
  } else {
    actualSha256 = createHash("sha256")
      .update(readFileSync(runtimePath))
      .digest("hex");
    const expectedSha =
      typeof manifest?.runtime?.sha256 === "string"
        ? manifest.runtime.sha256.trim().toLowerCase()
        : "";
    if (!expectedSha) {
      issues.push("manifest.json missing runtime.sha256");
    } else if (actualSha256 !== expectedSha) {
      issues.push(
        `Runtime SHA-256 mismatch: expected ${expectedSha}, got ${actualSha256}`,
      );
    } else {
      matchesManifest = true;
    }
  }

  let companionPath = null;
  let companionExists = false;
  let companionExecutable = false;
  if (plat === "darwin") {
    companionPath = path.join(
      resolvedBundleRoot,
      "native",
      "LingerSkydive.app",
      "Contents",
      "MacOS",
      "linger-skydive",
    );
    companionExists = existsSync(companionPath);
    if (!companionExists) {
      issues.push(`Missing macOS companion executable: ${companionPath}`);
    } else {
      try {
        accessSync(companionPath, fsConstants.X_OK);
        companionExecutable = true;
      } catch {
        issues.push(
          `macOS companion binary is not executable (missing +x): ${companionPath}`,
        );
      }
    }
  } else if (plat === "win32") {
    companionPath = path.join(
      resolvedBundleRoot,
      "native",
      "skydive-helper.exe",
    );
    companionExists = existsSync(companionPath);
    companionExecutable = companionExists;
    if (!companionExists) {
      issues.push(`Missing Windows companion executable: ${companionPath}`);
    }
  }

  return {
    ok: issues.length === 0,
    bundleDir,
    manifest: manifest
      ? {
          schemaVersion: manifest.schemaVersion,
          name: manifest.name ?? null,
          version: manifest.version ?? null,
          gitCommit: manifest.gitCommit ?? null,
          target: manifest.target ?? null,
          builtAt: manifest.builtAt ?? null,
        }
      : null,
    runtime: {
      path: runtimePath,
      exists: runtimeExists,
      sha256: actualSha256,
      matchesManifest,
    },
    companion: {
      path: companionPath,
      exists: companionExists,
      executable: companionExecutable,
    },
    issues,
  };
}

export function inspectSkydiveHostState({
  userDataDir,
  lingerHomeDir,
  localmodelsStateDir,
  allowMissingStateDir = false,
  runCommandFn,
  platform = process.platform,
} = {}) {
  const plat = normalizePlatformName(platform);
  const issues = [];
  const secretCanarySet = new Set();
  const addCanary = (val) => {
    if (typeof val === "string" && val.trim().length >= 8) {
      secretCanarySet.add(val.trim());
    }
  };

  const computerConfigPath = userDataDir
    ? path.join(userDataDir, "computer", "config.json")
    : null;
  const computerConfig = readJsonSafe(computerConfigPath);
  const configuredStateDir =
    typeof computerConfig?.local_models?.state_directory === "string" &&
    computerConfig.local_models.state_directory.trim()
      ? computerConfig.local_models.state_directory.trim()
      : null;

  const resolvedStateDir =
    localmodelsStateDir ||
    configuredStateDir ||
    (lingerHomeDir
      ? path.join(lingerHomeDir, "runtime", "localmodels", "state")
      : null);

  if (
    resolvedStateDir &&
    /[\\/]models[\\/]state$/i.test(resolvedStateDir.replace(/[\\/]+$/, ""))
  ) {
    issues.push(
      `Invalid legacy state directory detected (models/state): ${resolvedStateDir}`,
    );
  }
  if (
    !allowMissingStateDir &&
    (!resolvedStateDir || !existsSync(resolvedStateDir))
  ) {
    issues.push(
      `localmodels state directory not found: ${String(resolvedStateDir)}`,
    );
  }

  const prefsPath = userDataDir
    ? path.join(userDataDir, "skydive-host-prefs.json")
    : null;
  const prefs = readJsonSafe(prefsPath);
  const permissionChecks = [];
  if (prefsPath && existsSync(prefsPath)) {
    // On Windows, userData lives under %APPDATA%\Linger (non-secret UI prefs),
    // whereas Owner+SYSTEM DACL is enforced on byok.json, sidecar api-key files,
    // and <lingerHome>/skydive/ via windowsPrivatePath / privateDirectory.
    permissionChecks.push(
      checkOwnerOnlyFileMode(prefsPath, plat, {
        enforceWindowsDacl: false,
        runCommandFn,
      }),
    );
  }

  const skydiveStorageDir = lingerHomeDir
    ? path.join(lingerHomeDir, "skydive")
    : null;
  const sqliteFiles = [];
  if (skydiveStorageDir && existsSync(skydiveStorageDir)) {
    for (const entry of readdirSync(skydiveStorageDir).sort()) {
      const fullPath = path.join(skydiveStorageDir, entry);
      if (
        entry.endsWith(".key") ||
        entry.endsWith(".sqlite3") ||
        entry.endsWith(".sqlite")
      ) {
        sqliteFiles.push(entry);
        permissionChecks.push(
          checkOwnerOnlyFileMode(fullPath, plat, { runCommandFn }),
        );
        if (entry.endsWith(".key")) {
          addCanary(readRegularSecretCanary(fullPath));
        }
      }
    }
  }

  let byokSummary = null;
  let modelSourceMode = null;
  let voiceSummary = null;
  if (resolvedStateDir && existsSync(resolvedStateDir)) {
    const byokPath = path.join(resolvedStateDir, "byok.json");
    if (existsSync(byokPath)) {
      permissionChecks.push(
        checkOwnerOnlyFileMode(byokPath, plat, { runCommandFn }),
      );
      const rawByok = readJsonSafe(byokPath);
      if (rawByok) {
        const apiKey =
          typeof rawByok.api_key === "string" ? rawByok.api_key.trim() : "";
        addCanary(apiKey);
        byokSummary = {
          configured: true,
          protocol: rawByok.protocol ?? null,
          baseUrl: rawByok.base_url ?? null,
          model: rawByok.model_id ?? rawByok.model ?? null,
          keyConfigured: apiKey.length > 0,
        };
      }
    }

    // Harvest local speech/TTS sidecar API key files as log-leak canaries too.
    for (const kind of ["speech", "tts"]) {
      const sidecarKeyPath = path.join(resolvedStateDir, kind, "api-key");
      if (existsSync(sidecarKeyPath)) {
        permissionChecks.push(
          checkOwnerOnlyFileMode(sidecarKeyPath, plat, { runCommandFn }),
        );
        addCanary(readRegularSecretCanary(sidecarKeyPath));
      }
    }

    // Harvest loaded local model api_key_file canaries from runtime-index.json.
    const runtimeIndex = readJsonSafe(
      path.join(resolvedStateDir, "runtime-index.json"),
    );
    const rawModels = Array.isArray(runtimeIndex?.models)
      ? runtimeIndex.models
      : runtimeIndex?.models && typeof runtimeIndex.models === "object"
        ? Object.values(runtimeIndex.models)
        : [];
    for (const modelEntry of rawModels) {
      const keyFile =
        modelEntry?.api_key_file ?? modelEntry?.pi_spec?.api_key_file;
      if (typeof keyFile === "string" && keyFile.trim()) {
        const keyPath = path.resolve(resolvedStateDir, keyFile.trim());
        addCanary(readRegularSecretCanary(keyPath));
      }
    }

    const modelSource = readJsonSafe(
      path.join(resolvedStateDir, "model-source.json"),
    );
    if (typeof modelSource?.mode === "string") {
      modelSourceMode = modelSource.mode;
    }

    const speechRuntime = readJsonSafe(
      path.join(resolvedStateDir, "speech", "runtime.json"),
    );
    const speechConfig = readJsonSafe(
      path.join(resolvedStateDir, "speech", "config.json"),
    );
    const ttsRuntime = readJsonSafe(
      path.join(resolvedStateDir, "tts", "runtime.json"),
    );
    const ttsConfig = readJsonSafe(
      path.join(resolvedStateDir, "tts", "config.json"),
    );
    voiceSummary = {
      sttRunning: speechRuntime?.running === true,
      sttModel: speechRuntime?.active_model ?? speechConfig?.model_id ?? null,
      ttsRunning: ttsRuntime?.running === true,
      ttsModel: ttsRuntime?.active_model ?? ttsConfig?.model_id ?? null,
      ttsVoice:
        ttsRuntime?.default_voice ??
        ttsRuntime?.voice ??
        ttsConfig?.voice ??
        null,
    };
  }

  for (const check of permissionChecks) {
    if (!check.ok) {
      issues.push(
        `Insecure file permission on ${check.path}: ${check.error ?? check.modeOctal}`,
      );
    }
  }

  return {
    ok: issues.length === 0,
    paths: {
      userDataDir: userDataDir ?? null,
      lingerHomeDir: lingerHomeDir ?? null,
      localmodelsStateDir: resolvedStateDir,
      skydiveStorageDir,
    },
    prefs: prefs ? redactObject(prefs) : null,
    modelSourceMode,
    byok: byokSummary,
    voice: voiceSummary,
    sqliteFiles,
    permissionChecks,
    issues,
    // Internal helper array — never serialized into CLI/report output directly.
    _secretCanaries: [...secretCanarySet],
  };
}

export function auditSkydiveLogs(
  logFiles,
  {
    secretCanaries = [],
    sinceIso = null,
    latestSessionOnly = true,
    requireCompletedTurn = false,
    extraSecretScanFiles = [],
  } = {},
) {
  const files = (Array.isArray(logFiles) ? logFiles : [logFiles]).filter(
    (p) => typeof p === "string" && existsSync(p),
  );
  const extraFiles = (
    Array.isArray(extraSecretScanFiles)
      ? extraSecretScanFiles
      : [extraSecretScanFiles]
  ).filter((p) => typeof p === "string" && existsSync(p));
  const canaries = secretCanaries.filter(
    (s) => typeof s === "string" && s.trim().length >= 8,
  );

  const parsedLines = [];
  const logExposureFindings = [];
  let latestBoot = null;

  function scanLineForExposure(fileBase, lineNumber, line) {
    for (const canary of canaries) {
      if (line.includes(canary)) {
        logExposureFindings.push({
          file: fileBase,
          lineNumber,
          reason: "canary_leaked",
        });
      }
    }
    for (const pat of GENERIC_LOG_CREDENTIAL_PATTERNS) {
      if (pat.regex.test(line)) {
        logExposureFindings.push({
          file: fileBase,
          lineNumber,
          reason: pat.reason,
        });
      }
    }
  }

  for (let fileIndex = 0; fileIndex < files.length; fileIndex += 1) {
    const filePath = files[fileIndex];
    const fileBase = path.basename(filePath);
    const content = readFileSync(filePath, "utf8");
    const lines = content.split(/\r?\n/);
    for (let i = 0; i < lines.length; i += 1) {
      const line = lines[i];
      if (!line.trim()) continue;
      scanLineForExposure(fileBase, i + 1, line);

      let record = null;
      if (line.startsWith("{")) {
        try {
          record = JSON.parse(line);
        } catch {
          record = null;
        }
      }
      const ts = typeof record?.ts === "string" ? record.ts : null;
      const event = typeof record?.event === "string" ? record.event : null;
      if (event === "desktop.started" && ts) {
        if (!latestBoot || ts >= latestBoot.ts) {
          latestBoot = {
            ts,
            version: record.version ?? record.appVersion ?? null,
            file: fileBase,
            fileIndex,
            lineNumber: i + 1,
          };
        }
      }
      parsedLines.push({
        fileIndex,
        file: fileBase,
        lineNumber: i + 1,
        raw: line,
        ts,
        event,
        record,
      });
    }
  }

  // Scan companion daemon logs (e.g., computer-daemon.log) for secret leaks.
  for (const extraPath of extraFiles) {
    const fileBase = path.basename(extraPath);
    const content = readFileSync(extraPath, "utf8");
    const lines = content.split(/\r?\n/);
    for (let i = 0; i < lines.length; i += 1) {
      const line = lines[i];
      if (!line.trim()) continue;
      scanLineForExposure(fileBase, i + 1, line);
    }
  }

  const effectiveSince =
    sinceIso ?? (latestSessionOnly && latestBoot ? latestBoot.ts : null);

  const regressions = [];
  const hardErrors = [];
  let completedTurns = 0;
  let failedTurns = 0;
  let fastStepsWithUsage = 0;
  let inputNackCount = 0;
  let lastCompletedTurn = null;

  for (const entry of parsedLines) {
    // When scoped to latest boot session without an explicit --since override,
    // use the exact (fileIndex, lineNumber) cursor so un-timestamped pre-boot
    // plain-text lines cannot leak into the current session.
    if (!sinceIso && latestSessionOnly && latestBoot) {
      if (
        entry.fileIndex < latestBoot.fileIndex ||
        (entry.fileIndex === latestBoot.fileIndex &&
          entry.lineNumber < latestBoot.lineNumber)
      ) {
        continue;
      }
    } else if (effectiveSince && entry.ts && entry.ts < effectiveSince) {
      continue;
    }

    const isSkydiveRelated =
      (entry.event && entry.event.startsWith("skydive.")) ||
      /skydive|SenseVoice|OpenAICompatibleModelAdapter|no API key was sent/i.test(
        entry.raw,
      );
    if (!isSkydiveRelated) continue;

    for (const pattern of REGRESSION_PATTERNS) {
      if (pattern.regex.test(entry.raw)) {
        regressions.push({
          kind: pattern.kind,
          file: entry.file,
          lineNumber: entry.lineNumber,
          ts: entry.ts,
          event: entry.event,
        });
      }
    }

    if (entry.event && HARD_FAILURE_EVENTS.has(entry.event)) {
      hardErrors.push({
        file: entry.file,
        lineNumber: entry.lineNumber,
        ts: entry.ts,
        event: entry.event,
      });
    }

    if (entry.event === "skydive.live.fast_step") {
      const usage = entry.record?.usage;
      if (
        Number(usage?.promptTokens) > 0 &&
        Number(usage?.completionTokens) > 0
      ) {
        fastStepsWithUsage += 1;
      }
    }

    if (entry.event === "skydive.live.task_finished") {
      if (entry.record?.status === "completed") {
        completedTurns += 1;
        lastCompletedTurn = {
          ts: entry.ts,
          taskId: entry.record.taskId ?? null,
          steps: entry.record.steps ?? null,
          totalMs: entry.record.totalMs ?? null,
        };
      } else if (
        entry.record?.status === "failed" ||
        entry.record?.status === "error"
      ) {
        failedTurns += 1;
        hardErrors.push({
          file: entry.file,
          lineNumber: entry.lineNumber,
          ts: entry.ts,
          event: `skydive.live.task_finished:${String(entry.record.status)}`,
        });
      }
    }

    if (entry.event === "skydive.live.input_nack") {
      inputNackCount += 1;
    }
  }

  const missingRequiredTurn = requireCompletedTurn && completedTurns < 1;
  const ok =
    logExposureFindings.length === 0 &&
    regressions.length === 0 &&
    hardErrors.length === 0 &&
    !missingRequiredTurn;

  return {
    ok,
    scannedFiles: [...files, ...extraFiles].map((f) => path.basename(f)),
    latestBoot: latestBoot
      ? {
          ts: latestBoot.ts,
          version: latestBoot.version,
          file: latestBoot.file,
        }
      : null,
    effectiveSince,
    completedTurns,
    failedTurns,
    requireCompletedTurn,
    missingRequiredTurn,
    fastStepsWithUsage,
    inputNackCount,
    lastCompletedTurn,
    regressions,
    hardErrors,
    logExposureFindings,
  };
}

function normalizePathForMatch(value, platform) {
  const cleaned = String(value ?? "").replace(/\\/g, "/");
  return platform === "win32" ? cleaned.toLowerCase() : cleaned;
}

export function inspectSkydiveProcesses({
  processes = [],
  expectedBundleDir = null,
  expectStopped = false,
  requireRunning = false,
  secretCanaries = [],
  platform = process.platform,
} = {}) {
  const plat = normalizePlatformName(platform);
  const expectedNorm = expectedBundleDir
    ? normalizePathForMatch(canonicalizePathSafe(expectedBundleDir), plat)
    : null;
  const expectedRawNorm = expectedBundleDir
    ? normalizePathForMatch(path.resolve(expectedBundleDir), plat)
    : null;
  const canaries = secretCanaries.filter(
    (s) => typeof s === "string" && s.trim().length >= 8,
  );

  const runtimeProcs = [];
  const companionProcs = [];
  const stalePathProcs = [];
  const argvExposureFindings = [];

  for (const proc of processes) {
    const cmd = String(proc?.cmd ?? "");
    if (!cmd) continue;
    const normCmd = normalizePathForMatch(cmd, plat);
    const isRuntime = normCmd.includes("linger-skydive.mjs");
    const isCompanion =
      !isRuntime &&
      (normCmd.includes("lingerskydive.app/contents/macos/linger-skydive") ||
        normCmd.includes("LingerSkydive.app/Contents/MacOS/linger-skydive") ||
        normCmd.includes("skydive-helper.exe"));

    if (!isRuntime && !isCompanion) continue;

    const record = {
      pid: proc.pid,
      ppid: proc.ppid,
      role: isRuntime ? "runtime" : "companion",
      cmd,
    };
    if (isRuntime) runtimeProcs.push(record);
    if (isCompanion) companionProcs.push(record);

    if (
      expectedNorm &&
      !normCmd.includes(expectedNorm) &&
      (!expectedRawNorm || !normCmd.includes(expectedRawNorm))
    ) {
      stalePathProcs.push(record);
    }
    if (
      PROCESS_SECRET_RE.test(cmd) ||
      canaries.some((canary) => cmd.includes(canary))
    ) {
      argvExposureFindings.push({
        pid: proc.pid,
        role: record.role,
        reason: "credential_in_process_argv",
      });
    }
  }

  const issues = [];
  if (expectStopped) {
    if (runtimeProcs.length > 0 || companionProcs.length > 0) {
      issues.push(
        `Expected zero Skydive processes after quit, found ${runtimeProcs.length} runtime and ${companionProcs.length} companion`,
      );
    }
  } else {
    if (requireRunning) {
      if (runtimeProcs.length < 1) {
        issues.push("Expected 1 live linger-skydive runtime process, found 0");
      }
      if (
        (plat === "darwin" || plat === "win32") &&
        companionProcs.length < 1
      ) {
        issues.push(
          "Expected 1 live Skydive native companion process, found 0",
        );
      }
    }
    if (runtimeProcs.length > 1) {
      issues.push(
        `Duplicate linger-skydive runtime processes detected (${runtimeProcs.length})`,
      );
    }
    if (companionProcs.length > 1) {
      issues.push(
        `Duplicate Skydive native companion processes detected (${companionProcs.length})`,
      );
    }
    if (stalePathProcs.length > 0) {
      issues.push(
        `Stale Skydive process running outside expected bundle path (${stalePathProcs.length})`,
      );
    }
  }
  if (argvExposureFindings.length > 0) {
    issues.push(
      `Credential value detected in Skydive process argv (${argvExposureFindings.length})`,
    );
  }

  return {
    ok: issues.length === 0,
    expectStopped,
    requireRunning,
    runtimeCount: runtimeProcs.length,
    companionCount: companionProcs.length,
    runtimeProcs: runtimeProcs.map(({ pid, ppid, role }) => ({
      pid,
      ppid,
      role,
    })),
    companionProcs: companionProcs.map(({ pid, ppid, role }) => ({
      pid,
      ppid,
      role,
    })),
    stalePathPids: stalePathProcs.map((p) => p.pid),
    argvExposureFindings,
    issues,
  };
}

function resolveRelocatedHome(baseHomeDir) {
  if (!baseHomeDir) return baseHomeDir;
  const descriptor = readJsonSafe(
    path.join(baseHomeDir, "desktop", "local-server.json"),
  );
  // Production LocalRecord stores `{ home, repo, origin }` (`local-server.ts`);
  // fall back to `location.path` only for legacy synthetic test fixtures.
  const rawRelocated =
    typeof descriptor?.home === "string" && descriptor.home.trim()
      ? descriptor.home.trim()
      : typeof descriptor?.location?.path === "string" &&
          descriptor.location.path.trim()
        ? descriptor.location.path.trim()
        : null;
  if (rawRelocated && existsSync(rawRelocated)) {
    return rawRelocated;
  }
  return baseHomeDir;
}

function buildInstallLayoutForChannel({ channel, plat, homeDir, env }) {
  const isCanary = channel === "canary";
  const envHome = env?.LINGER_HOME?.trim();
  const envUserData = env?.LINGER_DESKTOP_USER_DATA?.trim();
  const appName = isCanary ? "Linger Canary" : "Linger";
  const defaultHome = path.join(
    homeDir,
    isCanary ? ".linger-canary" : ".simplexai",
  );
  const lingerHomeDir = resolveRelocatedHome(envHome || defaultHome);

  if (plat === "darwin") {
    const userDataDir =
      envUserData ||
      path.join(homeDir, "Library", "Application Support", appName);
    return {
      channel,
      shellBundleDir: path.join(
        "/Applications",
        `${appName}.app`,
        "Contents",
        "Resources",
        "skydive",
      ),
      userDataDir,
      lingerHomeDir,
      logsDir: path.join(userDataDir, "logs"),
    };
  }
  if (plat === "win32") {
    const appData = env?.APPDATA || path.join(homeDir, "AppData", "Roaming");
    const localAppData =
      env?.LOCALAPPDATA || path.join(homeDir, "AppData", "Local");
    const userDataDir = envUserData || path.join(appData, appName);
    return {
      channel,
      shellBundleDir: path.join(
        localAppData,
        "Programs",
        appName,
        "resources",
        "skydive",
      ),
      userDataDir,
      lingerHomeDir,
      logsDir: path.join(userDataDir, "logs"),
    };
  }
  const userDataDir = envUserData || path.join(homeDir, ".config", appName);
  return {
    channel,
    shellBundleDir: null,
    userDataDir,
    lingerHomeDir,
    logsDir: path.join(userDataDir, "logs"),
  };
}

export function resolveDefaultInstallPaths({
  channel = "auto",
  platform = process.platform,
  homeDir = homedir(),
  env = process.env,
  existsFn = existsSync,
  processes = null,
} = {}) {
  const plat = normalizePlatformName(platform);
  const mode = String(channel ?? "auto")
    .trim()
    .toLowerCase();

  if (mode === "stable" || mode === "canary") {
    const layout = buildInstallLayoutForChannel({
      channel: mode,
      plat,
      homeDir,
      env,
    });
    const active = resolveActiveSkydiveBundleDir({
      lingerHomeDir: layout.lingerHomeDir,
      shellBundleDir: layout.shellBundleDir,
    });
    return {
      ...layout,
      bundleDir: active.bundleDir,
      bundleSource: active.source,
    };
  }

  // Auto-detect: prefer whichever channel is actively running on this host,
  // falling back to whichever installation exists on disk (Stable on ties).
  const stable = buildInstallLayoutForChannel({
    channel: "stable",
    plat,
    homeDir,
    env,
  });
  const canary = buildInstallLayoutForChannel({
    channel: "canary",
    plat,
    homeDir,
    env,
  });

  const liveProcs = Array.isArray(processes) ? processes : [];
  const scoreLayout = (candidate) => {
    let score = 0;
    const activeForCandidate = resolveActiveSkydiveBundleDir({
      lingerHomeDir: candidate.lingerHomeDir,
      shellBundleDir: candidate.shellBundleDir,
    });
    const activeNorm = activeForCandidate.bundleDir
      ? normalizePathForMatch(
          canonicalizePathSafe(activeForCandidate.bundleDir),
          plat,
        )
      : null;
    if (
      activeNorm &&
      liveProcs.some((proc) =>
        normalizePathForMatch(proc?.cmd ?? "", plat).includes(activeNorm),
      )
    ) {
      score += 20;
    }
    if (candidate.shellBundleDir && existsFn(candidate.shellBundleDir)) {
      score += 4;
    }
    if (existsFn(path.join(candidate.userDataDir, "skydive-host-prefs.json"))) {
      score += 3;
    }
    if (existsFn(candidate.userDataDir)) {
      score += 2;
    }
    if (existsFn(candidate.lingerHomeDir)) {
      score += 1;
    }
    return score;
  };

  const chosen = scoreLayout(canary) > scoreLayout(stable) ? canary : stable;
  const active = resolveActiveSkydiveBundleDir({
    lingerHomeDir: chosen.lingerHomeDir,
    shellBundleDir: chosen.shellBundleDir,
  });
  return {
    ...chosen,
    bundleDir: active.bundleDir,
    bundleSource: active.source,
  };
}

export function formatSkydiveReportMarkdown({
  title = "Skydive Thin-Host Verification Report",
  metadata = {},
  audit = null,
  results = [],
  bugs = [],
} = {}) {
  const lines = [
    `# ${title}`,
    "",
    "## Run metadata",
    "",
    ...Object.entries(metadata).map(([k, v]) => `- **${k}:** ${String(v)}`),
  ];

  if (audit) {
    lines.push(
      `- **Overall Audit:** ${audit.ok ? "**PASS**" : "**FAIL**"}`,
      "",
      "## Automated Host Audit",
      "",
      "| Check | Status | Detail |",
      "| --- | --- | --- |",
      `| Bundle integrity & SHA-256 | ${audit.bundle?.ok ? "PASS" : "FAIL"} | source=${audit.bundleSource ?? "shell"}, version=${audit.bundle?.manifest?.version ?? "n/a"}, target=${audit.bundle?.manifest?.target ?? "n/a"}, companion=${audit.bundle?.companion?.exists ? "present" : "missing"} |`,
      `| Host state & 0600/DACL secrecy | ${audit.hostState?.ok ? "PASS" : "FAIL"} | stateDir=${audit.hostState?.paths?.localmodelsStateDir ?? "missing"}, byok=${audit.hostState?.byok?.configured ? audit.hostState.byok.model : "none"}, stt=${audit.hostState?.voice?.sttModel ?? "none"} |`,
      `| Live process hygiene | ${audit.processes?.ok ? "PASS" : "FAIL"} | runtime=${audit.processes?.runtimeCount ?? 0}, companion=${audit.processes?.companionCount ?? 0}, stale=${audit.processes?.stalePathPids?.length ?? 0} |`,
      `| Desktop & daemon log audit | ${audit.logs?.ok ? "PASS" : "FAIL"} | completedTurns=${audit.logs?.completedTurns ?? 0}, failedTurns=${audit.logs?.failedTurns ?? 0}, regressions=${audit.logs?.regressions?.length ?? 0}, logExposure=${audit.logs?.logExposureFindings?.length ?? 0} |`,
    );
  }

  if (results.length > 0) {
    const byId = new Map(results.map((row) => [row.id, row]));
    const counts = { PASS: 0, FAIL: 0, "VERIFIED-UNREACHABLE": 0, SKIP: 0 };
    for (const row of results) {
      if (row.status in counts) counts[row.status] += 1;
    }
    lines.push(
      "",
      `## Case results (PASS=${counts.PASS}, FAIL=${counts.FAIL}, VERIFIED-UNREACHABLE=${counts["VERIFIED-UNREACHABLE"]}, SKIP=${counts.SKIP})`,
      "",
      "| Case ID | Platform | Status | Metrics / Detail | Evidence |",
      "| --- | --- | --- | --- | --- |",
    );
    for (const spec of SKYDIVE_TEST_MAP_CASES) {
      const row = byId.get(spec.id);
      if (!row) continue;
      const esc = (value) =>
        String(value ?? "")
          .replace(/\|/g, "\\|")
          .replace(/\r?\n/g, " ");
      lines.push(
        `| \`${spec.id}\` | ${esc(row.platform ?? metadata.platform ?? "")} | **${esc(row.status)}** | ${esc(row.detail)} | ${esc(row.evidence ?? "")} |`,
      );
    }
  }

  if (bugs.length > 0) {
    lines.push("", "## Product gaps / regressions found", "");
    for (const bug of bugs) {
      lines.push(
        `- **[${bug.severity}] ${bug.title}** (${bug.caseIds?.join(", ") ?? "general"}): ${bug.summary}`,
      );
    }
  }
  lines.push("");
  return lines.join("\n");
}

function listRecentDesktopLogs(logsDir, maxFiles = 3) {
  if (!logsDir || !existsSync(logsDir)) return [];
  return readdirSync(logsDir)
    .filter((name) => /^desktop-\d{8}\.log$/.test(name))
    .sort()
    .slice(-maxFiles)
    .map((name) => path.join(logsDir, name));
}

function listExtraDaemonLogs(logsDir) {
  if (!logsDir || !existsSync(logsDir)) return [];
  const daemonLog = path.join(logsDir, "computer-daemon.log");
  return existsSync(daemonLog) ? [daemonLog] : [];
}

function printHelp() {
  process.stdout.write(
    [
      "Usage: node .agents/skills/verify-linger/scripts/verify-skydive-live.mjs --mode <mode> [options]",
      "",
      "Modes:",
      "  list-cases      Print permanent SKY-* Test Map Case IDs for a platform",
      "  inspect-bundle  Verify Skydive manifest.json, target arch, runtime SHA-256, and executable companion",
      "  audit-logs      Audit desktop-*.log and computer-daemon.log for 401s, stale SenseVoice errors, failed turns, and secret leaks",
      "  audit-live      Run full non-destructive live host audit (bundle + state/0600/DACL + processes + logs)",
      "  format-report   Render Markdown report from a JSON results/audit file",
      "",
      "Options:",
      "  --platform <darwin|win32|linux|web>  Target platform (default: process.platform)",
      "  --arch <arm64|x64>                   Target CPU arch for bundle target check (default: process.arch on matching platform)",
      "  --channel <auto|stable|canary>       Default install layout detection (default: auto)",
      "  --cases <all|boot|model|voice|pref|capsule|perm|upg|csv>  Filter for list-cases",
      "  --bundle-dir <dir>                   Explicit Skydive bundle directory (overrides V2 store & shell)",
      "  --user-data <dir>                    Explicit Desktop userData directory",
      "  --linger-home <dir>                  Explicit Linger home directory",
      "  --state-dir <dir>                    Explicit localmodels state directory",
      "  --logs-dir <dir>                     Explicit Desktop logs directory",
      "  --since <ISO>                        Override log audit start timestamp",
      "  --all-logs                           Audit entire log history instead of latest desktop.started session",
      "  --expect-stopped                     Assert zero live Skydive runtime/companion processes (post-Quit)",
      "  --allow-stopped                      Allow zero live processes without failing process hygiene",
      "  --require-completed-turn             Fail log audit unless >= 1 completed Skydive turn was recorded",
      "  --out-dir <dir>                      Write redacted audit JSON + Markdown report to directory",
      "  --results <file>                     Input JSON file for format-report",
      "  --out <file>                         Output file for format-report",
      "  --json                               Emit JSON output",
      "  --help                               Show this help text",
      "",
    ].join("\n"),
  );
}

async function main() {
  const { values } = parseArgs({
    options: {
      mode: { type: "string" },
      platform: { type: "string" },
      arch: { type: "string" },
      channel: { type: "string", default: "auto" },
      cases: { type: "string", default: "all" },
      "bundle-dir": { type: "string" },
      "user-data": { type: "string" },
      "linger-home": { type: "string" },
      "state-dir": { type: "string" },
      "logs-dir": { type: "string" },
      since: { type: "string" },
      "all-logs": { type: "boolean", default: false },
      "expect-stopped": { type: "boolean", default: false },
      "allow-stopped": { type: "boolean", default: false },
      "require-completed-turn": { type: "boolean", default: false },
      "out-dir": { type: "string" },
      results: { type: "string" },
      out: { type: "string" },
      json: { type: "boolean", default: false },
      help: { type: "boolean", short: "h", default: false },
    },
    allowPositionals: false,
  });

  if (values.help || !values.mode) {
    printHelp();
    process.exit(values.help ? 0 : 2);
  }

  const platform = normalizePlatformName(values.platform ?? process.platform);
  const arch =
    values.arch ?? (platform === process.platform ? process.arch : null);

  if (values.mode === "list-cases") {
    const filtered = filterSkydiveCasesForPlatform({
      platform,
      filter: values.cases,
    });
    if (values.json) {
      process.stdout.write(
        `${JSON.stringify({ platform, count: filtered.length, cases: filtered }, null, 2)}\n`,
      );
    } else {
      for (const item of filtered) {
        process.stdout.write(
          `${item.id}\t[${item.platforms[platform]}]\t${item.title}\n`,
        );
      }
    }
    return;
  }

  const liveProcesses =
    values.mode === "audit-live" || values.channel === "auto"
      ? listProcesses()
      : null;
  const defaults = resolveDefaultInstallPaths({
    channel: values.channel,
    platform,
    processes: liveProcesses,
  });
  const userDataDir = values["user-data"] ?? defaults.userDataDir;
  const lingerHomeDir = values["linger-home"] ?? defaults.lingerHomeDir;
  const logsDir = values["logs-dir"] ?? defaults.logsDir;
  const activeBundle = values["bundle-dir"]
    ? { bundleDir: values["bundle-dir"], source: "override" }
    : resolveActiveSkydiveBundleDir({
        lingerHomeDir,
        shellBundleDir: defaults.shellBundleDir,
      });
  const bundleDir = activeBundle.bundleDir;

  if (values.mode === "inspect-bundle") {
    const res = inspectSkydiveBundle(bundleDir, { platform, arch });
    process.stdout.write(`${JSON.stringify(res, null, 2)}\n`);
    process.exit(res.ok ? 0 : 1);
  }

  if (values.mode === "audit-logs") {
    const rawHostState = inspectSkydiveHostState({
      userDataDir,
      lingerHomeDir,
      localmodelsStateDir: values["state-dir"],
      allowMissingStateDir: true,
      platform,
    });
    const res = auditSkydiveLogs(listRecentDesktopLogs(logsDir), {
      secretCanaries: rawHostState._secretCanaries,
      sinceIso: values.since ?? null,
      latestSessionOnly: !values["all-logs"],
      requireCompletedTurn: Boolean(values["require-completed-turn"]),
      extraSecretScanFiles: listExtraDaemonLogs(logsDir),
    });
    process.stdout.write(`${JSON.stringify(res, null, 2)}\n`);
    process.exit(res.ok ? 0 : 1);
  }

  if (values.mode === "audit-live") {
    const isLinuxDefaultAbsent = platform === "linux" && !bundleDir;
    const bundle = inspectSkydiveBundle(bundleDir, { platform, arch });
    const rawHostState = inspectSkydiveHostState({
      userDataDir,
      lingerHomeDir,
      localmodelsStateDir: values["state-dir"],
      allowMissingStateDir:
        isLinuxDefaultAbsent ||
        Boolean(values["allow-stopped"]) ||
        Boolean(values["expect-stopped"]),
      platform,
    });
    const secretCanaries = rawHostState._secretCanaries;
    const hostState = { ...rawHostState };
    delete hostState._secretCanaries;

    const expectStopped = Boolean(
      values["expect-stopped"] || isLinuxDefaultAbsent,
    );
    const requireRunning =
      !expectStopped &&
      !values["allow-stopped"] &&
      hostState.prefs?.enabled !== false &&
      (platform === "darwin" || platform === "win32");

    const processes = inspectSkydiveProcesses({
      processes: liveProcesses ?? listProcesses(),
      expectedBundleDir: bundleDir,
      expectStopped,
      requireRunning,
      secretCanaries,
      platform,
    });
    const logs = auditSkydiveLogs(listRecentDesktopLogs(logsDir), {
      secretCanaries,
      sinceIso: values.since ?? null,
      latestSessionOnly: !values["all-logs"],
      requireCompletedTurn: Boolean(values["require-completed-turn"]),
      extraSecretScanFiles: listExtraDaemonLogs(logsDir),
    });

    const report = redactObject({
      capturedAt: new Date().toISOString(),
      platform,
      channel: defaults.channel,
      bundleSource: activeBundle.source,
      ok: bundle.ok && hostState.ok && processes.ok && logs.ok,
      bundle,
      hostState,
      processes,
      logs,
    });

    if (values["out-dir"]) {
      mkdirSync(values["out-dir"], { recursive: true });
      writeFileSync(
        path.join(values["out-dir"], "skydive-live-audit.json"),
        `${JSON.stringify(report, null, 2)}\n`,
        "utf8",
      );
      writeFileSync(
        path.join(values["out-dir"], "skydive-live-audit.md"),
        formatSkydiveReportMarkdown({
          metadata: {
            capturedAt: report.capturedAt,
            platform,
            channel: defaults.channel,
            bundleSource: activeBundle.source,
            desktopVersion: logs.latestBoot?.version ?? "unknown",
            skydiveBundleVersion: bundle.manifest?.version ?? "n/a",
          },
          audit: report,
        }),
        "utf8",
      );
    }

    process.stdout.write(`${JSON.stringify(report, null, 2)}\n`);
    process.exit(report.ok ? 0 : 1);
  }

  if (values.mode === "format-report") {
    if (!values.results) {
      throw new Error("--results <file> is required for format-report");
    }
    const raw = JSON.parse(readFileSync(values.results, "utf8"));
    const md = formatSkydiveReportMarkdown(raw);
    if (values.out) {
      mkdirSync(path.dirname(values.out), { recursive: true });
      writeFileSync(values.out, md, "utf8");
    } else {
      process.stdout.write(md);
    }
    return;
  }

  throw new Error(`Unsupported mode: ${values.mode}`);
}

if (isDirectRun(import.meta.url)) {
  main().catch((error) => {
    process.stderr.write(
      `${error instanceof Error ? error.message : String(error)}\n`,
    );
    process.exit(1);
  });
}
