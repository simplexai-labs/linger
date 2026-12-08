#!/usr/bin/env node
// Stages and publishes Linger Canary desktop releases to Cloudflare R2
// (https://canary.heylinger.com) with GitHub-Releases-compatible update feed
// paths, migration/immutability guards, 4-version pruning, and a static portal.

import { spawnSync } from "node:child_process";
import { createHash, createPrivateKey, createPublicKey } from "node:crypto";
import { createReadStream, existsSync, readFileSync } from "node:fs";
import {
  copyFile,
  mkdir,
  readdir,
  readFile,
  rm,
  stat,
  writeFile,
} from "node:fs/promises";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

import { readStableUpdatePublicKey } from "../../apps/desktop/scripts/flavor.mjs";
import { buildChangelogFeed, compareSemver } from "./changelog.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(here, "../..");
const defaultDesktopDir = path.join(repoRoot, "apps/desktop");
const defaultChangelogSource = path.join(
  repoRoot,
  "docs/changelog/releases.json",
);

export const CANARY_VERSION_RE = /^\d+\.\d+\.\d+-canary\.(?:0|[1-9]\d*)$/;
const COMMIT_SHA_RE = /^[0-9a-f]{7,40}$/i;
const DOWNLOAD_VERSION_PREFIX_RE =
  /^download\/desktop-v(\d+\.\d+\.\d+-canary\.(?:0|[1-9]\d*))\/$/;
const DEFAULT_R2_KEEP_VERSIONS = 4;

const REQUIRED_INSTALLER_SUFFIXES = [
  "macos-arm64.dmg",
  "macos-arm64.app.tar.gz",
  "windows-x64-setup.exe",
  "linux-x64.tar.gz",
];
const IMMUTABLE_CACHE_CONTROL = "public, max-age=31536000, immutable";
const POINTER_CACHE_CONTROL = "no-cache, max-age=0, must-revalidate";

export function escapeHtml(value) {
  return String(value)
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;");
}

function formatBytes(bytes) {
  if (bytes >= 1024 ** 3) return `${(bytes / 1024 ** 3).toFixed(2)} GB`;
  if (bytes >= 1024 ** 2) return `${(bytes / 1024 ** 2).toFixed(1)} MB`;
  if (bytes >= 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${bytes} B`;
}

async function sha256File(filePath) {
  const hash = createHash("sha256");
  for await (const chunk of createReadStream(filePath)) hash.update(chunk);
  return hash.digest("hex");
}

export function parseSha256Sums(content) {
  const entries = new Map();
  for (const rawLine of content.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line) continue;
    const match = /^([0-9a-f]{64})\s+(.+)$/.exec(line);
    if (!match) throw new Error(`Invalid SHA256SUMS.txt line: ${line}`);
    const filename = match[2].trim();
    if (
      filename.includes("/") ||
      filename.includes("\\") ||
      filename === "." ||
      filename === ".."
    ) {
      throw new Error(`Unsafe filename in SHA256SUMS.txt: ${filename}`);
    }
    entries.set(filename, match[1]);
  }
  return entries;
}

function normalizePublishedAt(publishedAt) {
  if (publishedAt === undefined || publishedAt === "") {
    return new Date().toISOString();
  }
  const trimmed = String(publishedAt).trim();
  const epochMs = Date.parse(trimmed);
  if (!trimmed || !Number.isFinite(epochMs)) {
    throw new Error(
      `Invalid ISO-8601 publishedAt timestamp: "${String(publishedAt)}"`,
    );
  }
  return new Date(epochMs).toISOString();
}

export function deriveCanaryPublicKey({
  privateKeyPem,
  desktopDir = defaultDesktopDir,
}) {
  if (!privateKeyPem?.trim()) {
    throw new Error("Canary update private key PEM is required");
  }
  const privateKey = createPrivateKey(privateKeyPem);
  if (privateKey.asymmetricKeyType !== "ed25519") {
    throw new Error(
      `Canary update private key must be Ed25519 (got ${privateKey.asymmetricKeyType ?? "unknown"})`,
    );
  }
  const derivedPem = createPublicKey(privateKey)
    .export({ type: "spki", format: "pem" })
    .toString()
    .trim();
  const stablePem = readStableUpdatePublicKey(desktopDir);
  if (derivedPem === stablePem) {
    throw new Error(
      "Canary update signing key cannot match the stable UPDATE_PUBLIC_KEY",
    );
  }
  return derivedPem;
}

export function buildCanaryChangelog({
  version,
  publishedAt,
  commit = "",
  notes = "",
  commits = [],
  baseChangelogPath = defaultChangelogSource,
}) {
  const resolvedPublishedAt = normalizePublishedAt(publishedAt);
  if (!CANARY_VERSION_RE.test(version)) {
    throw new Error(
      `Canary version must match X.Y.Z-canary.<N> (got "${version}")`,
    );
  }
  const summaryLines = [
    notes.trim(),
    commit ? `Built from commit ${commit.slice(0, 8)}.` : "",
  ].filter(Boolean);
  if (summaryLines.length === 0) {
    summaryLines.push(
      "Pre-release internal test build installed side-by-side with stable Linger.",
    );
  }
  const localeBlock = {
    headline: `Linger Canary ${version}`,
    highlights: [
      {
        icon: "sparkles",
        title: "Canary Pre-Release Build",
        summary: summaryLines.join(" ").slice(0, 980),
      },
    ],
    fixes: commits
      .map((line) => line.trim())
      .filter(Boolean)
      .slice(0, 30)
      .map((line) => line.slice(0, 480)),
  };
  let priorReleases = [];
  if (baseChangelogPath && existsSync(baseChangelogPath)) {
    try {
      const raw = JSON.parse(readFileSync(baseChangelogPath, "utf8"));
      priorReleases = buildChangelogFeed(raw, {
        maxEntries: 19,
      }).releases.filter((entry) => entry.version !== version);
    } catch {
      priorReleases = [];
    }
  }
  return {
    schema: 1,
    generatedAt: resolvedPublishedAt,
    releases: [
      {
        version,
        publishedAt: resolvedPublishedAt.slice(0, 10),
        en: localeBlock,
        zh: localeBlock,
      },
      ...priorReleases,
    ],
  };
}

export function renderCanaryIndexHtml(metadata) {
  const {
    version,
    publishedAt,
    commit,
    branch,
    notes,
    commits,
    feedUrl,
    downloads,
  } = metadata;
  const shortCommit = commit ? commit.slice(0, 8) : "unknown";
  const baseUrl = feedUrl.replace(/\/+$/, "");
  const cardsHtml = downloads
    .map(
      (item) => `<article class="card">
        <div class="card-head"><div><p class="platform">${escapeHtml(item.platform)}</p><h3>${escapeHtml(item.label)}</h3></div><span class="size">${escapeHtml(formatBytes(item.size))}</span></div>
        <p class="hint">${escapeHtml(item.description)}</p>
        <a class="btn${item.primary ? " btn-primary" : ""}" href="${escapeHtml(item.relativePath)}" download>Download ${escapeHtml(item.filename)}</a>
        <div class="sha"><span>SHA-256</span><code>${escapeHtml(item.sha256)}</code></div>
      </article>`,
    )
    .join("\n");
  const notesHtml = notes.trim()
    ? `<section class="panel notes"><h2>QA Focus Notes</h2><p>${escapeHtml(notes.trim())}</p></section>`
    : "";
  const commitsHtml =
    commits.length > 0
      ? `<section class="panel"><h2>Included Changes</h2><ul class="commits">${commits.map((line) => `<li>${escapeHtml(line)}</li>`).join("")}</ul></section>`
      : "";

  return `<!doctype html>
<html lang="en">
  <head>
    <meta charset="utf-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1" />
    <title>Linger Canary ${escapeHtml(version)} — Pre-Release Downloads</title>
    <style>
      :root { --bg:#0f1115; --panel:#161922; --border:#262b38; --text:#f4f5f7; --muted:#9ca3af; --accent:#f59e0b; --accent-soft:rgba(245,158,11,.14); --accent-ink:#111318; }
      @media (prefers-color-scheme: light) { :root { --bg:#fafaf8; --panel:#fff; --border:#e5e7eb; --text:#111827; --muted:#4b5563; --accent:#d97706; --accent-ink:#fff; } }
      * { box-sizing:border-box; }
      body { margin:0; font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif; background:var(--bg); color:var(--text); line-height:1.55; }
      main { max-width:960px; margin:0 auto; padding:40px 20px 64px; }
      .badge { display:inline-flex; align-items:center; gap:8px; padding:4px 12px; border-radius:999px; background:var(--accent-soft); color:var(--accent); font-weight:700; font-size:12px; letter-spacing:.08em; text-transform:uppercase; }
      .dot { width:8px; height:8px; border-radius:50%; background:var(--accent); }
      h1 { margin:10px 0 6px; font-size:clamp(28px,4vw,38px); line-height:1.15; }
      .meta { color:var(--muted); font-size:14px; }
      .meta code { padding:2px 6px; border-radius:6px; background:var(--panel); border:1px solid var(--border); }
      .grid { display:grid; grid-template-columns:repeat(auto-fit,minmax(260px,1fr)); gap:16px; margin:24px 0; }
      .card, .panel { background:var(--panel); border:1px solid var(--border); border-radius:14px; padding:20px; }
      .card { display:flex; flex-direction:column; }
      .panel { margin-top:16px; }
      .panel h2 { margin:0 0 10px; font-size:16px; }
      .panel p { margin:0; color:var(--muted); font-size:14px; }
      .notes p { white-space:pre-wrap; }
      .card-head { display:flex; justify-content:space-between; align-items:flex-start; gap:12px; }
      .platform { margin:0; font-size:12px; font-weight:600; text-transform:uppercase; letter-spacing:.06em; color:var(--accent); }
      .card h3 { margin:4px 0 0; font-size:18px; }
      .size { font-size:12px; color:var(--muted); white-space:nowrap; }
      .hint { color:var(--muted); font-size:14px; margin:10px 0 16px; }
      .btn { display:inline-block; width:100%; margin-top:auto; text-align:center; text-decoration:none; padding:10px 14px; border-radius:10px; font-weight:600; font-size:14px; border:1px solid var(--border); color:var(--text); word-break:break-all; }
      .btn-primary { background:var(--accent); border-color:var(--accent); color:var(--accent-ink); }
      .sha { margin-top:12px; font-size:11px; color:var(--muted); }
      .sha code { display:block; margin-top:4px; word-break:break-all; font-family:ui-monospace,SFMono-Regular,Menlo,monospace; }
      .commits { margin:0; padding-left:18px; color:var(--muted); font-size:14px; }
      .commits li { margin:4px 0; }
      .isolation { display:grid; grid-template-columns:repeat(auto-fit,minmax(220px,1fr)); gap:10px; margin-top:10px; font-size:13px; color:var(--muted); }
      .isolation code { color:var(--text); }
      footer { margin-top:28px; font-size:13px; color:var(--muted); display:flex; flex-wrap:wrap; gap:16px; }
      footer a { color:var(--accent); }
    </style>
  </head>
  <body>
    <main>
      <header>
        <span class="badge"><span class="dot"></span>Linger Canary</span>
        <h1>Version ${escapeHtml(version)}</h1>
        <p class="meta">Published ${escapeHtml(publishedAt)} &middot; Commit <code>${escapeHtml(shortCommit)}</code>${branch ? ` &middot; Branch <code>${escapeHtml(branch)}</code>` : ""}</p>
      </header>
      <section class="panel">
        <h2>Side-by-Side Isolated Test Build</h2>
        <p>Linger Canary installs alongside stable Linger with its own app icon, data directory, local PostgreSQL database, ports, session cookie, and independent auto-updater.</p>
        <div class="isolation">
          <div>Data home: <code>~/.linger-canary</code></div>
          <div>Workspace: <code>~/Linger Canary</code></div>
          <div>Web port: <code>3100+</code> (LAN <code>:7797</code>)</div>
          <div>Update feed: <code>${escapeHtml(baseUrl)}</code></div>
        </div>
      </section>
      ${notesHtml}
      <section class="grid" aria-label="Installers">${cardsHtml}</section>
      ${commitsHtml}
      <footer>
        <a href="./latest/download/SHA256SUMS.txt">SHA256SUMS.txt</a>
        <a href="./latest/download/manifest.json">manifest.json</a>
        <a href="./latest/download/manifest.json.sig">manifest.json.sig</a>
        <a href="./changelog.json">changelog.json</a>
        <a href="./releases.json">releases.json</a>
      </footer>
    </main>
  </body>
</html>
`;
}

const DOWNLOAD_SPECS = [
  {
    platform: "macOS (Apple Silicon)",
    label: "macOS Installer",
    description:
      "Signed & notarized Apple Silicon image (macOS 14+). Drag Linger Canary.app to Applications.",
    suffix: "macos-arm64.dmg",
    primary: true,
  },
  {
    platform: "Windows (x64)",
    label: "Windows Installer",
    description:
      "Per-user installer (no administrator rights required). Installs to LocalAppData\\Programs\\Linger Canary.",
    suffix: "windows-x64-setup.exe",
    primary: true,
  },
  {
    platform: "Windows (x64)",
    label: "Windows Portable Archive",
    description:
      "Portable zip for isolated QA runs without modifying Start Menu shortcuts.",
    suffix: "windows-x64-portable.zip",
    primary: false,
    optional: true,
  },
  {
    platform: "Linux (x64)",
    label: "Linux Archive",
    description:
      "glibc 2.35+ (Ubuntu 22.04 / Debian 12+). Extract and launch ./linger.",
    suffix: "linux-x64.tar.gz",
    primary: true,
  },
];

export async function stageCanaryR2Release({
  assetsDir,
  version,
  outDir,
  commit = "",
  branch = "",
  notes = "",
  commits = [],
  baseChangelogPath = defaultChangelogSource,
  feedUrl = "https://canary.heylinger.com",
  artifactPrefix = "Linger-Canary",
  publishedAt,
  previousPublishedVersions = [],
  previousLatestVersion = null,
}) {
  const resolvedPublishedAt = normalizePublishedAt(publishedAt);
  if (!CANARY_VERSION_RE.test(version)) {
    throw new Error(
      `Canary version must match X.Y.Z-canary.<N> (got "${version}")`,
    );
  }
  if (
    previousLatestVersion &&
    CANARY_VERSION_RE.test(previousLatestVersion) &&
    compareSemver(version, previousLatestVersion) < 0
  ) {
    throw new Error(
      `Refusing to stage older Canary version ${version} behind published ${previousLatestVersion}.`,
    );
  }
  const sumsPath = path.join(assetsDir, "SHA256SUMS.txt");
  if (!existsSync(sumsPath)) {
    throw new Error(`Missing SHA256SUMS.txt in ${assetsDir}`);
  }
  const sums = parseSha256Sums(await readFile(sumsPath, "utf8"));
  const requiredFiles = [
    ...REQUIRED_INSTALLER_SUFFIXES.map(
      (suffix) => `${artifactPrefix}-${version}-${suffix}`,
    ),
    "manifest.json",
    "manifest.json.sig",
  ];

  const verified = new Set();
  for (const filename of requiredFiles) {
    const filePath = path.join(assetsDir, filename);
    if (!existsSync(filePath)) {
      throw new Error(`Missing required Canary release file: ${filename}`);
    }
    const expectedHash = sums.get(filename);
    if (!expectedHash) {
      throw new Error(`SHA256SUMS.txt does not cover ${filename}`);
    }
    const actualHash = await sha256File(filePath);
    if (actualHash !== expectedHash) {
      throw new Error(
        `SHA-256 mismatch for ${filename}: expected ${expectedHash}, got ${actualHash}`,
      );
    }
    verified.add(filename);
  }
  for (const [filename, expectedHash] of sums.entries()) {
    if (verified.has(filename)) continue;
    const filePath = path.join(assetsDir, filename);
    if (!existsSync(filePath)) {
      throw new Error(`SHA256SUMS.txt lists missing file: ${filename}`);
    }
    const actualHash = await sha256File(filePath);
    if (actualHash !== expectedHash) {
      throw new Error(
        `SHA-256 mismatch for ${filename}: expected ${expectedHash}, got ${actualHash}`,
      );
    }
  }

  const versionDirName = `desktop-v${version}`;
  const downloadDir = path.join(outDir, "download", versionDirName);
  const latestDownloadDir = path.join(outDir, "latest", "download");
  await rm(outDir, { recursive: true, force: true });
  await mkdir(downloadDir, { recursive: true });
  await mkdir(latestDownloadDir, { recursive: true });

  // Stage every verified file covered by SHA256SUMS.txt plus SHA256SUMS.txt itself.
  const assetsToStage = new Set([...sums.keys(), "SHA256SUMS.txt"]);
  for (const filename of assetsToStage) {
    await copyFile(
      path.join(assetsDir, filename),
      path.join(downloadDir, filename),
    );
  }

  const existingChangelog = path.join(assetsDir, "changelog.json");
  const changelogText = existsSync(existingChangelog)
    ? await readFile(existingChangelog, "utf8")
    : `${JSON.stringify(
        buildCanaryChangelog({
          version,
          publishedAt: resolvedPublishedAt,
          commit,
          notes,
          commits,
          baseChangelogPath,
        }),
        null,
        2,
      )}\n`;
  if (!assetsToStage.has("changelog.json")) {
    await writeFile(path.join(downloadDir, "changelog.json"), changelogText);
  }
  await writeFile(
    path.join(latestDownloadDir, "changelog.json"),
    changelogText,
  );
  await writeFile(path.join(outDir, "changelog.json"), changelogText);

  for (const pointerFile of [
    "manifest.json",
    "manifest.json.sig",
    "SHA256SUMS.txt",
  ]) {
    await copyFile(
      path.join(assetsDir, pointerFile),
      path.join(latestDownloadDir, pointerFile),
    );
  }

  const downloads = [];
  for (const spec of DOWNLOAD_SPECS) {
    const filename = `${artifactPrefix}-${version}-${spec.suffix}`;
    const fullPath = path.join(downloadDir, filename);
    if (!existsSync(fullPath)) {
      if (spec.optional) continue;
      throw new Error(`Missing staged download asset: ${filename}`);
    }
    const info = await stat(fullPath);
    downloads.push({
      platform: spec.platform,
      label: spec.label,
      description: spec.description,
      primary: spec.primary,
      filename,
      relativePath: `./download/${versionDirName}/${filename}`,
      size: info.size,
      sha256: sums.get(filename) ?? (await sha256File(fullPath)),
    });
  }

  const publishedVersions = Array.from(
    new Set([
      ...previousPublishedVersions
        .map((entry) => (typeof entry === "string" ? entry.trim() : ""))
        .filter((entry) => CANARY_VERSION_RE.test(entry)),
      version,
    ]),
  );
  const metadata = {
    schema: 1,
    flavor: "canary",
    version,
    publishedVersions,
    publishedAt: resolvedPublishedAt,
    commit,
    branch,
    notes: notes.trim(),
    commits: commits.map((line) => line.trim()).filter(Boolean),
    feedUrl,
    downloads,
  };
  await writeFile(
    path.join(outDir, "releases.json"),
    `${JSON.stringify(metadata, null, 2)}\n`,
  );
  await writeFile(
    path.join(outDir, "index.html"),
    renderCanaryIndexHtml(metadata),
  );
  return metadata;
}

export function buildR2UploadPlan({ stageDir, version, bucket, endpoint }) {
  if (!CANARY_VERSION_RE.test(version)) {
    throw new Error(
      `Canary version must match X.Y.Z-canary.<N> (got "${version}")`,
    );
  }
  if (!bucket?.trim()) throw new Error("R2 bucket name is required");
  if (!endpoint?.trim()) throw new Error("R2 endpoint URL is required");
  const versionDir = `download/desktop-v${version}`;
  const fullVersionDir = path.join(stageDir, versionDir);
  if (!existsSync(fullVersionDir)) {
    throw new Error(`Staged version directory missing: ${fullVersionDir}`);
  }
  const latestDir = path.join(stageDir, "latest", "download");
  if (!existsSync(latestDir)) {
    throw new Error(`Staged latest/download directory missing: ${latestDir}`);
  }

  // 1. Upload binary packages (and changelog.json) first, excluding metadata
  // commit markers so an interrupted binary upload remains retryable.
  const commands = [
    {
      phase: "versioned-binaries",
      args: [
        "s3",
        "sync",
        fullVersionDir,
        `s3://${bucket}/${versionDir}`,
        "--exclude",
        "manifest.json",
        "--exclude",
        "manifest.json.sig",
        "--exclude",
        "SHA256SUMS.txt",
        "--endpoint-url",
        endpoint,
        "--cache-control",
        IMMUTABLE_CACHE_CONTROL,
      ],
    },
  ];

  // 2. Commit versioned metadata explicitly in order, with manifest.json last.
  for (const [file, contentType] of [
    ["manifest.json.sig", "text/plain; charset=utf-8"],
    ["SHA256SUMS.txt", "text/plain; charset=utf-8"],
    ["manifest.json", "application/json; charset=utf-8"],
  ]) {
    const localPath = path.join(fullVersionDir, file);
    if (!existsSync(localPath)) {
      throw new Error(`Staged versioned file missing: ${localPath}`);
    }
    commands.push({
      phase: "versioned-commit",
      args: [
        "s3",
        "cp",
        localPath,
        `s3://${bucket}/${versionDir}/${file}`,
        "--endpoint-url",
        endpoint,
        "--cache-control",
        IMMUTABLE_CACHE_CONTROL,
        "--content-type",
        contentType,
      ],
    });
  }

  // 3. Update latest/download/* pointers via explicit ordered `s3 cp` (never
  // `s3 sync`, whose size+mtime heuristic can skip fixed-length 89-byte .sig
  // files), publishing manifest.json last after its matching .sig lands.
  for (const [file, contentType] of [
    ["SHA256SUMS.txt", "text/plain; charset=utf-8"],
    ["changelog.json", "application/json; charset=utf-8"],
    ["manifest.json.sig", "text/plain; charset=utf-8"],
    ["manifest.json", "application/json; charset=utf-8"],
  ]) {
    const localPath = path.join(latestDir, file);
    if (!existsSync(localPath)) {
      throw new Error(`Staged latest pointer missing: ${localPath}`);
    }
    commands.push({
      phase: "latest-pointers",
      args: [
        "s3",
        "cp",
        localPath,
        `s3://${bucket}/latest/download/${file}`,
        "--endpoint-url",
        endpoint,
        "--cache-control",
        POINTER_CACHE_CONTROL,
        "--content-type",
        contentType,
      ],
    });
  }

  // 4. Update root portal & metadata pointers last.
  for (const [file, contentType] of [
    ["changelog.json", "application/json; charset=utf-8"],
    ["releases.json", "application/json; charset=utf-8"],
    ["index.html", "text/html; charset=utf-8"],
  ]) {
    const localPath = path.join(stageDir, file);
    if (!existsSync(localPath)) {
      throw new Error(`Staged root pointer missing: ${localPath}`);
    }
    commands.push({
      phase: "root-pointers",
      args: [
        "s3",
        "cp",
        localPath,
        `s3://${bucket}/${file}`,
        "--endpoint-url",
        endpoint,
        "--cache-control",
        POINTER_CACHE_CONTROL,
        "--content-type",
        contentType,
      ],
    });
  }
  return commands;
}

function normalizeFeedBaseUrl(feedUrl) {
  const trimmed = typeof feedUrl === "string" ? feedUrl.trim() : "";
  let parsed;
  try {
    parsed = new URL(trimmed);
  } catch (error) {
    throw new Error(`Invalid Canary feed URL "${trimmed}"`, { cause: error });
  }
  if (parsed.protocol !== "https:" && parsed.protocol !== "http:") {
    throw new Error(`Canary feed URL must use http(s): "${trimmed}"`);
  }
  return trimmed.replace(/\/+$/, "");
}

export async function fetchPublishedCanaryState({
  feedUrl,
  fetchFn = fetch,
  timeoutMs = 15_000,
}) {
  const url = `${normalizeFeedBaseUrl(feedUrl)}/releases.json`;
  let response;
  try {
    response = await fetchFn(url, {
      method: "GET",
      headers: { "cache-control": "no-cache" },
      signal: AbortSignal.timeout(timeoutMs),
    });
  } catch (error) {
    throw new Error(
      `Failed to fetch ${url} (${error instanceof Error ? error.message : String(error)}); refusing to skip migration and version checks`,
      { cause: error },
    );
  }
  if (response.status === 404) return { exists: false, latest: null };
  if (!response.ok) {
    throw new Error(
      `Failed to fetch ${url}: HTTP ${response.status}; refusing to skip migration and version checks`,
    );
  }
  let parsed;
  try {
    parsed = await response.json();
  } catch (error) {
    throw new Error(
      `Invalid JSON in ${url}; refusing to skip migration and version checks`,
      { cause: error },
    );
  }
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
    throw new Error(
      `Invalid ${url}: expected a JSON object; refusing to skip migration and version checks`,
    );
  }
  const version =
    typeof parsed.version === "string" ? parsed.version.trim() : "";
  const commit = typeof parsed.commit === "string" ? parsed.commit.trim() : "";
  if (!CANARY_VERSION_RE.test(version) || !COMMIT_SHA_RE.test(commit)) {
    throw new Error(
      `Invalid ${url}: expected valid Canary version and git commit SHA (got version="${version}", commit="${commit}")`,
    );
  }
  const rawHistory = Array.isArray(parsed.publishedVersions)
    ? parsed.publishedVersions
    : [];
  const publishedVersions = Array.from(
    new Set([
      ...rawHistory
        .map((entry) => (typeof entry === "string" ? entry.trim() : ""))
        .filter((entry) => CANARY_VERSION_RE.test(entry)),
      version,
    ]),
  );
  return { exists: true, latest: { version, commit, publishedVersions } };
}

export async function checkPublishedVersionImmutability({
  feedUrl,
  version,
  publishedState = null,
  fetchFn = fetch,
  timeoutMs = 15_000,
}) {
  if (!CANARY_VERSION_RE.test(version)) {
    throw new Error(
      `Canary version must match X.Y.Z-canary.<N> (got "${version}")`,
    );
  }
  if (publishedState?.latest) {
    if (
      publishedState.latest.version === version ||
      publishedState.latest.publishedVersions?.includes(version)
    ) {
      throw new Error(
        `Canary version ${version} was already published (recorded in releases.json). Bump the canary suffix instead of overwriting an immutable release.`,
      );
    }
    if (compareSemver(version, publishedState.latest.version) <= 0) {
      throw new Error(
        `Canary version ${version} must be strictly newer than currently published ${publishedState.latest.version}.`,
      );
    }
  }
  const manifestUrl = `${normalizeFeedBaseUrl(feedUrl)}/download/desktop-v${version}/manifest.json`;
  let response;
  try {
    response = await fetchFn(manifestUrl, {
      method: "HEAD",
      headers: { "cache-control": "no-cache" },
      signal: AbortSignal.timeout(timeoutMs),
    });
  } catch (error) {
    throw new Error(
      `Failed to verify version immutability at ${manifestUrl} (${error instanceof Error ? error.message : String(error)})`,
      { cause: error },
    );
  }
  if (response.status === 404) return { available: true };
  if (response.ok) {
    throw new Error(
      `Canary version ${version} already exists at ${manifestUrl}. Bump the canary suffix instead of overwriting an immutable release.`,
    );
  }
  throw new Error(
    `Failed to verify version immutability at ${manifestUrl}: HTTP ${response.status}`,
  );
}

function r2AwsEnv(env = process.env) {
  return {
    ...env,
    AWS_PAGER: "",
    AWS_DEFAULT_REGION: env.AWS_DEFAULT_REGION || "auto",
    // AWS CLI v2.23+ defaults checksum calculation to when_supported, which
    // Cloudflare R2 rejects on S3-compatible PutObject requests.
    AWS_REQUEST_CHECKSUM_CALCULATION:
      env.AWS_REQUEST_CHECKSUM_CALCULATION || "when_required",
    AWS_RESPONSE_CHECKSUM_VALIDATION:
      env.AWS_RESPONSE_CHECKSUM_VALIDATION || "when_required",
  };
}

function runAwsJson(args, { exec, env, failurePrefix }) {
  const result = exec("aws", args, { encoding: "utf8", env });
  if (result.error) throw result.error;
  if (result.status !== 0) {
    const detail = [result.stderr, result.stdout]
      .filter(Boolean)
      .join("\n")
      .trim();
    throw new Error(
      `${failurePrefix} (exit ${result.status})${detail ? `: ${detail}` : ""}`,
    );
  }
  const raw = (result.stdout || "").trim();
  if (!raw) return {};
  try {
    return JSON.parse(raw);
  } catch (error) {
    throw new Error(`Invalid JSON from aws ${args.slice(0, 2).join(" ")}`, {
      cause: error,
    });
  }
}

export function verifyR2VersionImmutability({
  stageDir,
  version,
  bucket,
  endpoint,
  exec = spawnSync,
  env = process.env,
}) {
  const prefix = `download/desktop-v${version}/`;
  const listed = runAwsJson(
    [
      "s3api",
      "list-objects-v2",
      "--bucket",
      bucket,
      "--prefix",
      prefix,
      "--no-paginate",
      "--output",
      "json",
      "--endpoint-url",
      endpoint,
    ],
    {
      exec,
      env,
      failurePrefix: `Failed to inspect R2 prefix s3://${bucket}/${prefix} before upload`,
    },
  );
  const keys = new Set(
    (listed.Contents ?? [])
      .map((entry) => (typeof entry?.Key === "string" ? entry.Key : ""))
      .filter(Boolean),
  );
  if (keys.size === 0) return { existed: false };

  // `manifest.json` is uploaded last in `versioned-commit`. If a prior run
  // failed mid-binary-upload before committing `manifest.json`, allow retry.
  if (!keys.has(`${prefix}manifest.json`)) {
    return { existed: true, uncommittedRetry: true };
  }

  const localSumsPath = path.join(stageDir, prefix, "SHA256SUMS.txt");
  if (!existsSync(localSumsPath)) {
    throw new Error(`Staged SHA256SUMS.txt missing: ${localSumsPath}`);
  }
  const localSums = readFileSync(localSumsPath, "utf8").trim();
  const remoteSumsResult = exec(
    "aws",
    [
      "s3",
      "cp",
      `s3://${bucket}/${prefix}SHA256SUMS.txt`,
      "-",
      "--endpoint-url",
      endpoint,
    ],
    { encoding: "utf8", env },
  );
  if (
    remoteSumsResult.error ||
    remoteSumsResult.status !== 0 ||
    (remoteSumsResult.stdout || "").trim() !== localSums
  ) {
    throw new Error(
      `Refusing to overwrite immutable Canary version ${version} in s3://${bucket}/${prefix}. Bump the canary version suffix instead.`,
    );
  }
  return { existed: true, identicalRetry: true };
}

export function selectCanaryVersionsToPrune({
  versions,
  currentVersion,
  protectedVersions = [],
  keep = DEFAULT_R2_KEEP_VERSIONS,
}) {
  if (!CANARY_VERSION_RE.test(currentVersion)) {
    throw new Error(
      `Canary version must match X.Y.Z-canary.<N> (got "${currentVersion}")`,
    );
  }
  if (!Number.isSafeInteger(keep) || keep < 1) {
    throw new Error(`--keep must be a positive integer (got "${keep}")`);
  }
  const unique = Array.from(
    new Set(
      (versions ?? [])
        .map((value) => (typeof value === "string" ? value.trim() : ""))
        .filter((value) => CANARY_VERSION_RE.test(value)),
    ),
  );
  const newestFirst = [...unique].sort((a, b) => compareSemver(b, a));
  const keptSet = new Set([
    currentVersion,
    ...protectedVersions
      .map((value) => (typeof value === "string" ? value.trim() : ""))
      .filter((value) => CANARY_VERSION_RE.test(value)),
  ]);
  for (const version of newestFirst) {
    if (keptSet.size >= keep) break;
    keptSet.add(version);
  }
  const kept = Array.from(keptSet).sort((a, b) => compareSemver(b, a));
  const prune = newestFirst
    .filter((version) => !keptSet.has(version))
    .reverse();
  return { kept, prune };
}

export function listR2CanaryVersions({
  bucket,
  endpoint,
  exec = spawnSync,
  env = process.env,
}) {
  if (!bucket?.trim()) throw new Error("R2 bucket name is required");
  if (!endpoint?.trim()) throw new Error("R2 endpoint URL is required");
  const awsEnv = r2AwsEnv(env);
  const versions = [];
  let continuationToken = "";
  const seenTokens = new Set();
  for (let page = 0; page < 100; page++) {
    const args = [
      "s3api",
      "list-objects-v2",
      "--bucket",
      bucket,
      "--prefix",
      "download/",
      "--delimiter",
      "/",
      "--no-paginate",
      "--output",
      "json",
      "--endpoint-url",
      endpoint,
      ...(continuationToken ? ["--continuation-token", continuationToken] : []),
    ];
    const parsed = runAwsJson(args, {
      exec,
      env: awsEnv,
      failurePrefix: `Failed to list R2 Canary versions in s3://${bucket}/download/`,
    });
    for (const entry of parsed.CommonPrefixes ?? []) {
      const match = DOWNLOAD_VERSION_PREFIX_RE.exec(entry?.Prefix ?? "");
      if (match) versions.push(match[1]);
    }
    if (!parsed.IsTruncated || !parsed.NextContinuationToken) break;
    const next = String(parsed.NextContinuationToken);
    if (seenTokens.has(next)) {
      throw new Error(
        "R2 list-objects-v2 returned a repeated continuation token",
      );
    }
    seenTokens.add(next);
    continuationToken = next;
  }
  return Array.from(new Set(versions));
}

function fetchLiveR2LatestVersion({
  bucket,
  endpoint,
  exec,
  env,
  action = "pruning",
}) {
  const res = exec(
    "aws",
    [
      "s3",
      "cp",
      `s3://${bucket}/latest/download/manifest.json`,
      "-",
      "--endpoint-url",
      endpoint,
    ],
    { encoding: "utf8", env },
  );
  if (res.error) throw res.error;
  if (res.status !== 0) {
    const stderr = `${res.stderr || ""}\n${res.stdout || ""}`;
    if (/404|NoSuchKey|does not exist/i.test(stderr)) return null;
    throw new Error(
      `Failed to inspect live latest/download/manifest.json before ${action} (exit ${res.status}): ${stderr.trim()}`,
    );
  }
  const raw = (res.stdout || "").trim();
  if (!raw) return null;
  let parsed;
  try {
    parsed = JSON.parse(raw);
  } catch (error) {
    throw new Error(
      `Invalid JSON in live s3://${bucket}/latest/download/manifest.json`,
      { cause: error },
    );
  }
  const version =
    typeof parsed?.version === "string" ? parsed.version.trim() : "";
  if (!CANARY_VERSION_RE.test(version)) {
    throw new Error(
      `Invalid Canary version "${version}" in live s3://${bucket}/latest/download/manifest.json`,
    );
  }
  return version;
}

export function pruneOldCanaryR2Versions({
  currentVersion,
  bucket,
  endpoint,
  keep = DEFAULT_R2_KEEP_VERSIONS,
  dryRun = false,
  exec = spawnSync,
  env = process.env,
}) {
  const awsEnv = r2AwsEnv(env);
  const liveLatest = fetchLiveR2LatestVersion({
    bucket,
    endpoint,
    exec,
    env: awsEnv,
  });
  const { kept, prune } = selectCanaryVersionsToPrune({
    versions: listR2CanaryVersions({ bucket, endpoint, exec, env: awsEnv }),
    currentVersion,
    protectedVersions: liveLatest ? [liveLatest] : [],
    keep,
  });
  for (const version of prune) {
    const args = [
      "s3",
      "rm",
      `s3://${bucket}/download/desktop-v${version}/`,
      "--recursive",
      "--endpoint-url",
      endpoint,
    ];
    if (dryRun) {
      console.log(`[dry-run:prune] aws ${args.join(" ")}`);
      continue;
    }
    const result = exec("aws", args, { stdio: "inherit", env: awsEnv });
    if (result.error) throw result.error;
    if (result.status !== 0) {
      throw new Error(
        `aws s3 rm failed while pruning download/desktop-v${version}/ with exit code ${result.status}`,
      );
    }
  }
  return { kept, pruned: prune };
}

export function uploadCanaryR2Stage({
  stageDir,
  version,
  bucket,
  endpoint,
  dryRun = false,
  exec = spawnSync,
  env = process.env,
}) {
  const plan = buildR2UploadPlan({ stageDir, version, bucket, endpoint });
  const uploadEnv = r2AwsEnv(env);
  if (!dryRun) {
    const immutability = verifyR2VersionImmutability({
      stageDir,
      version,
      bucket,
      endpoint,
      exec,
      env: uploadEnv,
    });
    const liveLatest = fetchLiveR2LatestVersion({
      bucket,
      endpoint,
      exec,
      env: uploadEnv,
      action: "uploading",
    });
    if (liveLatest !== null) {
      const cmp = compareSemver(version, liveLatest);
      if (cmp < 0) {
        throw new Error(
          `Refusing to downgrade live Canary release ${liveLatest} to older version ${version}.`,
        );
      }
      if (cmp === 0 && !immutability.identicalRetry) {
        throw new Error(
          `Canary version ${version} is already live on R2 without a matching committed SHA256SUMS.txt; refusing to overwrite.`,
        );
      }
    }
  }
  for (const step of plan) {
    if (dryRun) {
      console.log(`[dry-run:${step.phase}] aws ${step.args.join(" ")}`);
      continue;
    }
    const result = exec("aws", step.args, { stdio: "inherit", env: uploadEnv });
    if (result.error) throw result.error;
    if (result.status !== 0) {
      throw new Error(
        `aws ${step.args.slice(0, 2).join(" ")} failed during ${step.phase} with exit code ${result.status}`,
      );
    }
  }
  return plan;
}

function verifyMigrationsAgainstRef({
  repoDir,
  priorRef,
  candidateRef,
  requireAllFiles,
  exec,
}) {
  const scriptPath = path.join(
    repoDir,
    "apps/teamhub/scripts/check-migration-history.sh",
  );
  if (!existsSync(scriptPath)) {
    throw new Error(`Missing migration history checker: ${scriptPath}`);
  }
  const check = exec(
    "bash",
    [
      scriptPath,
      ...(requireAllFiles ? ["--require-target-files"] : []),
      priorRef,
      candidateRef,
    ],
    {
      cwd: repoDir,
      encoding: "utf8",
    },
  );
  if (check.error) throw check.error;
  if (check.status !== 0) {
    const detail = [check.stderr, check.stdout]
      .filter(Boolean)
      .join("\n")
      .trim();
    return { ok: false, detail: detail || "non-zero exit" };
  }
  return { ok: true, detail: "" };
}

export function checkCanaryMigrations({
  repoDir = repoRoot,
  baseRef = "origin/main",
  candidateRef = "HEAD",
  previousRef = "",
  requireFullBase = true,
  allowPreviousReset = false,
  exec = spawnSync,
}) {
  if (!baseRef?.trim()) {
    throw new Error("check-migrations requires --base <ref>");
  }
  const trimmedBase = baseRef.trim();
  const candidate = candidateRef.trim() || "HEAD";
  const baseCheck = verifyMigrationsAgainstRef({
    repoDir,
    priorRef: trimmedBase,
    candidateRef: candidate,
    requireAllFiles: requireFullBase,
    exec,
  });
  if (!baseCheck.ok) {
    throw new Error(
      `Migration history check against ${trimmedBase} failed: ${baseCheck.detail}`,
    );
  }

  const trimmedPrev = previousRef?.trim() ?? "";
  if (!trimmedPrev) {
    return {
      ok: true,
      checkedBase: trimmedBase,
      checkedPrevious: null,
      warning: null,
    };
  }
  const hasCommit = () => {
    const r = exec(
      "git",
      ["-C", repoDir, "cat-file", "-e", `${trimmedPrev}^{commit}`],
      { encoding: "utf8" },
    );
    return !r.error && r.status === 0;
  };
  if (!hasCommit() && COMMIT_SHA_RE.test(trimmedPrev)) {
    exec("git", ["-C", repoDir, "fetch", "--no-tags", "origin", trimmedPrev], {
      encoding: "utf8",
    });
  }
  if (!hasCommit()) {
    const message = `Previous Canary commit ${trimmedPrev} is unreachable in git history (branch may have been reset or force-pushed)`;
    if (allowPreviousReset) {
      return {
        ok: true,
        checkedBase: trimmedBase,
        checkedPrevious: null,
        warning: `${message}. Continuing because allow_migration_reset=true; existing Canary testers with conflicting schema must reset ~/.linger-canary.`,
      };
    }
    throw new Error(
      `${message}. Fetch the commit or re-run with allow_migration_reset=true after notifying Canary testers.`,
    );
  }

  const prevCheck = verifyMigrationsAgainstRef({
    repoDir,
    priorRef: trimmedPrev,
    candidateRef: candidate,
    requireAllFiles: true,
    exec,
  });
  if (!prevCheck.ok) {
    const message = `Migration history diverged from previous Canary commit ${trimmedPrev}: ${prevCheck.detail}`;
    if (allowPreviousReset) {
      return {
        ok: true,
        checkedBase: trimmedBase,
        checkedPrevious: trimmedPrev,
        warning: `${message}. Continuing because allow_migration_reset=true; existing Canary testers with conflicting schema must reset ~/.linger-canary.`,
      };
    }
    throw new Error(
      `${message}. Restore linear migrations or re-run with allow_migration_reset=true after notifying Canary testers.`,
    );
  }
  return {
    ok: true,
    checkedBase: trimmedBase,
    checkedPrevious: trimmedPrev,
    warning: null,
  };
}

async function resolveNotesAndCommits(values) {
  const notes = values["notes-file"]
    ? await readFile(values["notes-file"], "utf8")
    : (values.notes ?? "");
  const commits = values["commits-file"]
    ? (await readFile(values["commits-file"], "utf8"))
        .split(/\r?\n/)
        .map((line) => line.trim())
        .filter(Boolean)
    : [];
  return { notes, commits };
}

function normalizeCliArgs(args) {
  const out = [];
  for (let i = 0; i < args.length; i += 1) {
    if (args[i] === "--notes" && i + 1 < args.length) {
      out.push(`--notes=${args[i + 1]}`);
      i += 1;
      continue;
    }
    out.push(args[i]);
  }
  return out;
}

export async function runCli(argv) {
  const [command, ...rawRest] = argv;
  const rest = normalizeCliArgs(rawRest);
  if (command === "check-migrations") {
    const { values } = parseArgs({
      args: rest,
      options: {
        base: { type: "string", default: "origin/main" },
        candidate: { type: "string", default: "HEAD" },
        previous: { type: "string", default: "" },
        "previous-from-feed": { type: "string", default: "" },
        "check-version": { type: "string", default: "" },
        "pr-base-only": { type: "boolean", default: false },
        "allow-previous-reset": { type: "boolean", default: false },
      },
    });
    let previousRef = values.previous ?? "";
    if (values["previous-from-feed"]) {
      const publishedState = await fetchPublishedCanaryState({
        feedUrl: values["previous-from-feed"],
      });
      if (!previousRef && publishedState.latest) {
        previousRef = publishedState.latest.commit;
      }
      if (values["check-version"]) {
        await checkPublishedVersionImmutability({
          feedUrl: values["previous-from-feed"],
          version: values["check-version"],
          publishedState,
        });
      }
    }
    const outcome = checkCanaryMigrations({
      baseRef: values.base ?? "origin/main",
      candidateRef: values.candidate ?? "HEAD",
      previousRef,
      requireFullBase: !values["pr-base-only"],
      allowPreviousReset: Boolean(values["allow-previous-reset"]),
    });
    if (outcome.warning) console.warn(`::warning::${outcome.warning}`);
    console.log(
      `canary-r2-publish: migration history check passed (base=${outcome.checkedBase}${outcome.checkedPrevious ? `, previous=${outcome.checkedPrevious}` : ""}${values["check-version"] ? `, version=${values["check-version"]}` : ""})`,
    );
    return;
  }

  if (command === "derive-public-key") {
    const { values } = parseArgs({
      args: rest,
      options: { "key-file": { type: "string" } },
    });
    const pem = values["key-file"]
      ? await readFile(values["key-file"], "utf8")
      : (process.env.DESKTOP_CANARY_UPDATE_KEY_PEM ?? "");
    process.stdout.write(`${deriveCanaryPublicKey({ privateKeyPem: pem })}\n`);
    return;
  }

  if (command === "write-changelog") {
    const { values } = parseArgs({
      args: rest,
      options: {
        version: { type: "string" },
        out: { type: "string" },
        commit: { type: "string", default: "" },
        "published-at": { type: "string", default: "" },
        notes: { type: "string", default: "" },
        "notes-file": { type: "string" },
        "commits-file": { type: "string" },
        "base-changelog": { type: "string" },
      },
    });
    if (!values.version || !values.out) {
      throw new Error("write-changelog requires --version and --out");
    }
    const { notes, commits } = await resolveNotesAndCommits(values);
    const changelog = buildCanaryChangelog({
      version: values.version,
      publishedAt: values["published-at"] || undefined,
      commit: values.commit ?? "",
      notes,
      commits,
      baseChangelogPath: values["base-changelog"] ?? defaultChangelogSource,
    });
    const target = path.resolve(values.out);
    await mkdir(path.dirname(target), { recursive: true });
    await writeFile(target, `${JSON.stringify(changelog, null, 2)}\n`);
    return;
  }

  if (command === "stage") {
    const { values } = parseArgs({
      args: rest,
      options: {
        assets: { type: "string" },
        version: { type: "string" },
        out: { type: "string" },
        commit: { type: "string", default: "" },
        branch: { type: "string", default: "" },
        "published-at": { type: "string", default: "" },
        notes: { type: "string", default: "" },
        "notes-file": { type: "string" },
        "commits-file": { type: "string" },
        "base-changelog": { type: "string" },
        "previous-releases-from-feed": { type: "string", default: "" },
        "feed-url": { type: "string", default: "https://canary.heylinger.com" },
        "artifact-prefix": { type: "string", default: "Linger-Canary" },
      },
    });
    if (!values.assets || !values.version || !values.out) {
      throw new Error("stage requires --assets, --version, and --out");
    }
    const publishedState = values["previous-releases-from-feed"]
      ? await fetchPublishedCanaryState({
          feedUrl: values["previous-releases-from-feed"],
        })
      : null;
    const previousPublishedVersions =
      publishedState?.latest?.publishedVersions ?? [];
    const previousLatestVersion = publishedState?.latest?.version ?? null;
    const { notes, commits } = await resolveNotesAndCommits(values);
    const metadata = await stageCanaryR2Release({
      assetsDir: path.resolve(values.assets),
      version: values.version,
      outDir: path.resolve(values.out),
      commit: values.commit ?? "",
      branch: values.branch ?? "",
      publishedAt: values["published-at"] || undefined,
      notes,
      commits,
      baseChangelogPath: values["base-changelog"] ?? defaultChangelogSource,
      feedUrl: values["feed-url"] ?? "https://canary.heylinger.com",
      artifactPrefix: values["artifact-prefix"] ?? "Linger-Canary",
      previousPublishedVersions,
      previousLatestVersion,
    });
    const files = await readdir(
      path.join(
        path.resolve(values.out),
        "download",
        `desktop-v${values.version}`,
      ),
    );
    console.log(
      `canary-r2-publish: staged ${metadata.version} (${files.length} versioned files) into ${values.out}`,
    );
    return;
  }

  if (command === "upload") {
    const { values } = parseArgs({
      args: rest,
      options: {
        stage: { type: "string" },
        version: { type: "string" },
        bucket: { type: "string" },
        endpoint: { type: "string" },
        "dry-run": { type: "boolean", default: false },
      },
    });
    if (
      !values.stage ||
      !values.version ||
      !values.bucket ||
      !values.endpoint
    ) {
      throw new Error(
        "upload requires --stage, --version, --bucket, and --endpoint",
      );
    }
    uploadCanaryR2Stage({
      stageDir: path.resolve(values.stage),
      version: values.version,
      bucket: values.bucket,
      endpoint: values.endpoint,
      dryRun: Boolean(values["dry-run"]),
    });
    return;
  }

  if (command === "prune") {
    const { values } = parseArgs({
      args: rest,
      options: {
        "current-version": { type: "string" },
        bucket: { type: "string" },
        endpoint: { type: "string" },
        keep: { type: "string", default: String(DEFAULT_R2_KEEP_VERSIONS) },
        "dry-run": { type: "boolean", default: false },
      },
    });
    if (!values["current-version"] || !values.bucket || !values.endpoint) {
      throw new Error(
        "prune requires --current-version, --bucket, and --endpoint",
      );
    }
    const rawKeep = values.keep ?? String(DEFAULT_R2_KEEP_VERSIONS);
    if (!/^\d+$/.test(rawKeep)) {
      throw new Error(`--keep must be a positive integer (got "${rawKeep}")`);
    }
    const outcome = pruneOldCanaryR2Versions({
      currentVersion: values["current-version"],
      bucket: values.bucket,
      endpoint: values.endpoint,
      keep: Number.parseInt(rawKeep, 10),
      dryRun: Boolean(values["dry-run"]),
    });
    console.log(
      `canary-r2-publish: pruned ${outcome.pruned.length} old version(s), kept ${outcome.kept.length} (${outcome.kept.join(", ")})`,
    );
    return;
  }

  throw new Error(
    `Unknown command "${command ?? ""}". Expected check-migrations, derive-public-key, write-changelog, stage, upload, or prune.`,
  );
}

const isDirect =
  process.argv[1] &&
  path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);

if (isDirect) {
  runCli(process.argv.slice(2)).catch((error) => {
    console.error(
      `canary-r2-publish: ${error instanceof Error ? error.message : String(error)}`,
    );
    process.exit(1);
  });
}
