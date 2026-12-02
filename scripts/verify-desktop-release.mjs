import { createHash, createPublicKey, verify } from "node:crypto";
import { createReadStream, readFileSync } from "node:fs";
import { lstat, readdir, readFile } from "node:fs/promises";
import path from "node:path";
import process from "node:process";
import { fileURLToPath, pathToFileURL } from "node:url";

export const DEFAULT_RELEASE_REPO = "simplexai-labs/linger";
export const DEFAULT_GITHUB_API_BASE_URL = "https://api.github.com";
export const DEFAULT_REQUEST_TIMEOUT_MS = 120_000;
export const DESKTOP_TAG_PREFIX = "desktop-v";
export const SHELL_TAG_PREFIX = "shell-v";
const RELEASE_TAG_PREFIXES = [DESKTOP_TAG_PREFIX, SHELL_TAG_PREFIX];
export const CHECKSUMS_FILE = "SHA256SUMS.txt";
export const MANIFEST_FILE = "manifest.json";
export const SIGNATURE_FILE = "manifest.json.sig";

const repositoryRoot = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  "..",
);
export const DEFAULT_UPDATE_MANIFEST_PATH = path.join(
  repositoryRoot,
  "apps/desktop/src/main/update-manifest.ts",
);

const VERSION_PATTERN = /^\d+\.\d+\.\d+(-[0-9A-Za-z][0-9A-Za-z.-]*)?$/;
const REPO_PATTERN = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;
const SAFE_ASSET_NAME_PATTERN = /^[A-Za-z0-9._-]+$/;
const SHA256_HEX_PATTERN = /^[0-9a-f]{64}$/;
const SHA256_LINE_PATTERN = /^([0-9a-f]{64}) {2}([^\s]+)$/;
const STRICT_BASE64_PATTERN = /^[A-Za-z0-9+/]+={0,2}$/;
const MAX_METADATA_BYTES = 1024 * 1024;
const MAX_REDIRECTS = 5;
const MAX_RELEASE_LIST_PAGES = 5;
const LOOPBACK_HOSTS = new Set(["127.0.0.1", "localhost", "::1", "[::1]"]);

export class ReleaseVerificationError extends Error {
  constructor(code, message) {
    super(message);
    this.name = "ReleaseVerificationError";
    this.code = code;
  }
}

function fail(code, message) {
  throw new ReleaseVerificationError(code, message);
}

function assertSafeAssetName(name, context) {
  if (
    typeof name !== "string" ||
    name.length === 0 ||
    name.includes("/") ||
    name.includes("\\") ||
    name.includes("\0") ||
    name.includes("..") ||
    name.startsWith(".") ||
    name.startsWith("-") ||
    !SAFE_ASSET_NAME_PATTERN.test(name)
  ) {
    fail(
      "UNSAFE_ASSET_NAME",
      `Unsafe asset name in ${context}: ${JSON.stringify(name)}`,
    );
  }
}

function isPlainObject(value) {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function compareAscii(a, b) {
  return a < b ? -1 : a > b ? 1 : 0;
}

export function parseDesktopTag(tag) {
  const matchedPrefix =
    typeof tag === "string"
      ? RELEASE_TAG_PREFIXES.find((prefix) => tag.startsWith(prefix))
      : undefined;
  if (!matchedPrefix) {
    fail(
      "INVALID_TAG",
      `Desktop release tag must start with "${DESKTOP_TAG_PREFIX}" or "${SHELL_TAG_PREFIX}": ${JSON.stringify(tag)}`,
    );
  }
  const version = tag.slice(matchedPrefix.length);
  if (!VERSION_PATTERN.test(version)) {
    fail(
      "INVALID_TAG",
      `Desktop release tag does not hold a valid semver version: ${JSON.stringify(tag)}`,
    );
  }
  return {
    tag,
    version,
    isPrerelease: version.includes("-"),
  };
}

export function expectedUpdatePackages(version) {
  if (typeof version !== "string" || !VERSION_PATTERN.test(version)) {
    fail("INVALID_TAG", `Invalid desktop version: ${JSON.stringify(version)}`);
  }
  return {
    "darwin-arm64": `Linger-${version}-macos-arm64.app.tar.gz`,
    "linux-x64": `Linger-${version}-linux-x64.tar.gz`,
    "win32-x64": `Linger-${version}-windows-x64-setup.exe`,
    "win32-x64-archive": `Linger-${version}-windows-x64-portable.zip`,
  };
}

export function expectedReleaseAssets(version, options = {}) {
  if (typeof version !== "string" || !VERSION_PATTERN.test(version)) {
    fail("INVALID_TAG", `Invalid desktop version: ${JSON.stringify(version)}`);
  }
  const includeManifest = options.includeManifest ?? true;
  const assets = [
    `Linger-${version}-macos-arm64.dmg`,
    `Linger-${version}-macos-arm64.app.tar.gz`,
    `Linger-${version}-linux-x64.tar.gz`,
    `Linger-${version}-windows-x64-setup.exe`,
    `Linger-${version}-windows-x64-portable.zip`,
    CHECKSUMS_FILE,
  ];
  if (includeManifest) {
    assets.push(MANIFEST_FILE, SIGNATURE_FILE);
  }
  return assets.sort(compareAscii);
}

/**
 * Loads UPDATE_PUBLIC_KEY directly from apps/desktop/src/main/update-manifest.ts
 * so release verification never drifts from the public key shipped in the app.
 */
export function loadUpdatePublicKey(
  updateManifestPath = DEFAULT_UPDATE_MANIFEST_PATH,
) {
  let source;
  try {
    source = readFileSync(updateManifestPath, "utf8");
  } catch (error) {
    fail(
      "INVALID_PUBLIC_KEY",
      `Could not read update manifest source ${updateManifestPath}: ${error instanceof Error ? error.message : String(error)}`,
    );
  }
  const match =
    /export\s+const\s+UPDATE_PUBLIC_KEY\s*=\s*`(-----BEGIN PUBLIC KEY-----\r?\n[\s\S]+?\r?\n-----END PUBLIC KEY-----)`/.exec(
      source,
    );
  if (!match) {
    fail(
      "INVALID_PUBLIC_KEY",
      `Could not find exported UPDATE_PUBLIC_KEY PEM in ${updateManifestPath}`,
    );
  }
  const pem = match[1].replace(/\r\n/g, "\n").trim();
  let keyObject;
  try {
    keyObject = createPublicKey(pem);
  } catch (error) {
    fail(
      "INVALID_PUBLIC_KEY",
      `UPDATE_PUBLIC_KEY in ${updateManifestPath} is not a valid public key: ${error instanceof Error ? error.message : String(error)}`,
    );
  }
  if (keyObject.asymmetricKeyType !== "ed25519") {
    fail(
      "INVALID_PUBLIC_KEY",
      `UPDATE_PUBLIC_KEY in ${updateManifestPath} must be an Ed25519 key, got ${String(keyObject.asymmetricKeyType)}`,
    );
  }
  return pem;
}

export function parseSha256Sums(content) {
  if (typeof content !== "string" || content.length === 0) {
    fail("INVALID_SHA256SUMS", `${CHECKSUMS_FILE} is empty`);
  }
  if (content.includes("\r")) {
    fail(
      "INVALID_SHA256SUMS",
      `${CHECKSUMS_FILE} must use LF line endings without CR characters`,
    );
  }
  const trimmedTrailing = content.endsWith("\n")
    ? content.slice(0, -1)
    : content;
  if (trimmedTrailing.length === 0) {
    fail("INVALID_SHA256SUMS", `${CHECKSUMS_FILE} contains no entries`);
  }
  const entries = new Map();
  const lines = trimmedTrailing.split("\n");
  for (let index = 0; index < lines.length; index += 1) {
    const line = lines[index];
    const match = SHA256_LINE_PATTERN.exec(line);
    if (!match) {
      fail(
        "INVALID_SHA256SUMS",
        `Malformed ${CHECKSUMS_FILE} line ${index + 1}: ${JSON.stringify(line)}`,
      );
    }
    const [, digest, filename] = match;
    assertSafeAssetName(filename, `${CHECKSUMS_FILE} line ${index + 1}`);
    if (filename === CHECKSUMS_FILE) {
      fail(
        "INVALID_SHA256SUMS",
        `${CHECKSUMS_FILE} must not list itself (line ${index + 1})`,
      );
    }
    if (entries.has(filename)) {
      fail(
        "INVALID_SHA256SUMS",
        `Duplicate entry in ${CHECKSUMS_FILE} for ${filename} (line ${index + 1})`,
      );
    }
    entries.set(filename, digest);
  }
  return entries;
}

export function verifyUpdateManifest(manifestBytes, signatureText, options) {
  if (!Buffer.isBuffer(manifestBytes)) {
    fail("INVALID_MANIFEST", "Manifest payload must be a Buffer");
  }
  const { expectedVersion, publicKeyPem, assets } = options;
  if (typeof signatureText !== "string") {
    fail("INVALID_SIGNATURE", `${SIGNATURE_FILE} must be a string`);
  }
  const normalizedSig = signatureText.trim();
  if (
    normalizedSig.length === 0 ||
    normalizedSig.length % 4 !== 0 ||
    !STRICT_BASE64_PATTERN.test(normalizedSig)
  ) {
    fail("INVALID_SIGNATURE", `${SIGNATURE_FILE} is not valid base64`);
  }
  const signatureBytes = Buffer.from(normalizedSig, "base64");
  if (
    signatureBytes.length !== 64 ||
    signatureBytes.toString("base64") !== normalizedSig
  ) {
    fail(
      "INVALID_SIGNATURE",
      `${SIGNATURE_FILE} must be a 64-byte Ed25519 signature`,
    );
  }
  let publicKey;
  try {
    publicKey = createPublicKey(publicKeyPem);
  } catch (error) {
    fail(
      "INVALID_PUBLIC_KEY",
      `Invalid update public key: ${error instanceof Error ? error.message : String(error)}`,
    );
  }
  if (publicKey.asymmetricKeyType !== "ed25519") {
    fail(
      "INVALID_PUBLIC_KEY",
      `Update public key must be Ed25519, got ${String(publicKey.asymmetricKeyType)}`,
    );
  }
  const verified = verify(null, manifestBytes, publicKey, signatureBytes);
  if (!verified) {
    fail(
      "INVALID_SIGNATURE",
      `Ed25519 signature in ${SIGNATURE_FILE} does not match ${MANIFEST_FILE} under UPDATE_PUBLIC_KEY`,
    );
  }

  let parsed;
  try {
    parsed = JSON.parse(manifestBytes.toString("utf8"));
  } catch {
    fail("INVALID_MANIFEST", `${MANIFEST_FILE} is not valid JSON`);
  }
  if (!isPlainObject(parsed)) {
    fail("INVALID_MANIFEST", `${MANIFEST_FILE} root must be a JSON object`);
  }
  const rootKeys = Object.keys(parsed).sort(compareAscii);
  if (rootKeys.join(",") !== "packages,schema,version") {
    fail(
      "INVALID_MANIFEST",
      `${MANIFEST_FILE} has unexpected top-level keys: ${rootKeys.join(", ")}`,
    );
  }
  if (parsed.schema !== 2) {
    fail(
      "INVALID_MANIFEST",
      `${MANIFEST_FILE} schema must be 2, got ${JSON.stringify(parsed.schema)}`,
    );
  }
  if (parsed.version !== expectedVersion) {
    fail(
      "MANIFEST_VERSION_MISMATCH",
      `${MANIFEST_FILE} version ${JSON.stringify(parsed.version)} does not match release version ${expectedVersion}`,
    );
  }
  if (!isPlainObject(parsed.packages)) {
    fail("INVALID_MANIFEST", `${MANIFEST_FILE} packages must be an object`);
  }

  const expectedPackages = expectedUpdatePackages(expectedVersion);
  const actualTargets = Object.keys(parsed.packages).sort(compareAscii);
  const expectedTargets = Object.keys(expectedPackages).sort(compareAscii);
  if (actualTargets.join(",") !== expectedTargets.join(",")) {
    fail(
      "INVALID_MANIFEST",
      `${MANIFEST_FILE} package targets mismatch: expected [${expectedTargets.join(", ")}], got [${actualTargets.join(", ")}]`,
    );
  }

  for (const [target, expectedFile] of Object.entries(expectedPackages)) {
    const pkg = parsed.packages[target];
    if (!isPlainObject(pkg)) {
      fail(
        "INVALID_MANIFEST",
        `${MANIFEST_FILE} package ${target} must be an object`,
      );
    }
    const pkgKeys = Object.keys(pkg).sort(compareAscii);
    if (pkgKeys.join(",") !== "file,sha256,size") {
      fail(
        "INVALID_MANIFEST",
        `${MANIFEST_FILE} package ${target} has unexpected keys: ${pkgKeys.join(", ")}`,
      );
    }
    assertSafeAssetName(pkg.file, `${MANIFEST_FILE} packages.${target}.file`);
    if (pkg.file !== expectedFile) {
      fail(
        "INVALID_MANIFEST",
        `${MANIFEST_FILE} package ${target} file ${pkg.file} does not match expected ${expectedFile}`,
      );
    }
    if (
      typeof pkg.sha256 !== "string" ||
      !SHA256_HEX_PATTERN.test(pkg.sha256)
    ) {
      fail(
        "INVALID_MANIFEST",
        `${MANIFEST_FILE} package ${target} has invalid sha256: ${JSON.stringify(pkg.sha256)}`,
      );
    }
    if (!Number.isSafeInteger(pkg.size) || pkg.size <= 0) {
      fail(
        "INVALID_MANIFEST",
        `${MANIFEST_FILE} package ${target} has invalid size: ${JSON.stringify(pkg.size)}`,
      );
    }
    const verifiedAsset = assets.get(pkg.file);
    if (!verifiedAsset) {
      fail(
        "ASSET_SET_MISMATCH",
        `${MANIFEST_FILE} references missing release asset ${pkg.file}`,
      );
    }
    if (pkg.sha256 !== verifiedAsset.sha256) {
      fail(
        "SHA256_MISMATCH",
        `${MANIFEST_FILE} sha256 for ${pkg.file} (${pkg.sha256}) does not match verified asset (${verifiedAsset.sha256})`,
      );
    }
    if (pkg.size !== verifiedAsset.size) {
      fail(
        "INVALID_MANIFEST",
        `${MANIFEST_FILE} size for ${pkg.file} (${pkg.size}) does not match verified asset size (${verifiedAsset.size})`,
      );
    }
  }

  return parsed;
}

function verifyAssetSetCompleteness(
  actualNames,
  version,
  allowMissingManifest,
) {
  const actualSet = new Set();
  for (const name of actualNames) {
    assertSafeAssetName(name, "release asset list");
    if (actualSet.has(name)) {
      fail("ASSET_SET_MISMATCH", `Duplicate release asset: ${name}`);
    }
    actualSet.add(name);
  }
  const hasManifest = actualSet.has(MANIFEST_FILE);
  const hasSignature = actualSet.has(SIGNATURE_FILE);
  if (hasManifest !== hasSignature) {
    const missingPair = hasManifest ? SIGNATURE_FILE : MANIFEST_FILE;
    fail(
      "ASSET_SET_MISMATCH",
      `Incomplete update manifest pair: missing ${missingPair}`,
    );
  }
  const includeManifest = allowMissingManifest ? hasManifest : true;
  const expected = expectedReleaseAssets(version, { includeManifest });
  const expectedSet = new Set(expected);
  const missing = expected.filter((name) => !actualSet.has(name));
  const unexpected = [...actualSet]
    .filter((name) => !expectedSet.has(name))
    .sort(compareAscii);

  if (missing.length > 0 || unexpected.length > 0) {
    const parts = [];
    if (missing.length > 0) {
      parts.push(`missing expected assets: ${missing.join(", ")}`);
    }
    if (unexpected.length > 0) {
      parts.push(`unexpected stray assets: ${unexpected.join(", ")}`);
    }
    fail(
      "ASSET_SET_MISMATCH",
      `Release asset completeness failed (${parts.join("; ")})`,
    );
  }
  return { includeManifest, expected };
}

function verifyChecksumCoverage(checksumEntries, expectedAssets) {
  const expectedChecksums = expectedAssets.filter(
    (name) => name !== CHECKSUMS_FILE,
  );
  const expectedSet = new Set(expectedChecksums);
  const missing = expectedChecksums.filter(
    (name) => !checksumEntries.has(name),
  );
  const extra = [...checksumEntries.keys()]
    .filter((name) => !expectedSet.has(name))
    .sort(compareAscii);
  if (missing.length > 0 || extra.length > 0) {
    const parts = [];
    if (missing.length > 0) {
      parts.push(`missing from ${CHECKSUMS_FILE}: ${missing.join(", ")}`);
    }
    if (extra.length > 0) {
      parts.push(`unexpected in ${CHECKSUMS_FILE}: ${extra.join(", ")}`);
    }
    fail(
      "INVALID_SHA256SUMS",
      `${CHECKSUMS_FILE} coverage mismatch (${parts.join("; ")})`,
    );
  }
}

async function hashLocalFile(filePath) {
  const hash = createHash("sha256");
  let size = 0;
  for await (const chunk of createReadStream(filePath)) {
    hash.update(chunk);
    size += chunk.length;
  }
  return { sha256: hash.digest("hex"), size };
}

export async function verifyLocalReleaseDirectory(options) {
  const {
    dir,
    tag,
    allowMissingManifest = false,
    updateManifestPath = DEFAULT_UPDATE_MANIFEST_PATH,
  } = options;
  if (typeof dir !== "string" || dir.length === 0) {
    fail("INVALID_INPUT", "Local release directory path is required");
  }
  const { version, isPrerelease } = parseDesktopTag(tag);

  let dirEntries;
  try {
    dirEntries = await readdir(dir, { withFileTypes: true });
  } catch (error) {
    fail(
      "INVALID_INPUT",
      `Could not read release directory ${dir}: ${error instanceof Error ? error.message : String(error)}`,
    );
  }

  const actualNames = [];
  for (const entry of dirEntries) {
    const fullPath = path.join(dir, entry.name);
    const stat = await lstat(fullPath);
    if (stat.isSymbolicLink() || !stat.isFile()) {
      fail(
        "UNSAFE_ASSET_FILE",
        `Release entry ${entry.name} must be a regular non-symlink file`,
      );
    }
    actualNames.push(entry.name);
  }

  const { includeManifest, expected } = verifyAssetSetCompleteness(
    actualNames,
    version,
    allowMissingManifest,
  );

  const checksumsText = await readFile(path.join(dir, CHECKSUMS_FILE), "utf8");
  const checksumEntries = parseSha256Sums(checksumsText);
  verifyChecksumCoverage(checksumEntries, expected);

  const verifiedAssets = new Map();
  for (const [name, expectedDigest] of checksumEntries) {
    const actual = await hashLocalFile(path.join(dir, name));
    if (actual.sha256 !== expectedDigest) {
      fail(
        "SHA256_MISMATCH",
        `SHA-256 mismatch for ${name}: expected ${expectedDigest} from ${CHECKSUMS_FILE}, got ${actual.sha256}`,
      );
    }
    verifiedAssets.set(name, actual);
  }

  if (includeManifest) {
    const publicKeyPem = loadUpdatePublicKey(updateManifestPath);
    const manifestBytes = await readFile(path.join(dir, MANIFEST_FILE));
    const sigText = await readFile(path.join(dir, SIGNATURE_FILE), "utf8");
    verifyUpdateManifest(manifestBytes, sigText, {
      expectedVersion: version,
      publicKeyPem,
      assets: verifiedAssets,
    });
  }

  return {
    ok: true,
    mode: "local",
    tag,
    version,
    prerelease: isPrerelease,
    draft: false,
    latestChecked: false,
    manifestVerified: includeManifest,
    assetCount: expected.length,
    assets: expected,
  };
}

function assertAllowedUrl(rawUrl, allowLoopbackHttp) {
  let parsed;
  try {
    parsed = new URL(rawUrl);
  } catch {
    fail("GITHUB_API_ERROR", `Invalid URL: ${rawUrl}`);
  }
  if (parsed.protocol === "https:") return parsed;
  if (
    allowLoopbackHttp &&
    parsed.protocol === "http:" &&
    LOOPBACK_HOSTS.has(parsed.hostname)
  ) {
    return parsed;
  }
  fail(
    "GITHUB_API_ERROR",
    `Refusing non-HTTPS URL: ${parsed.origin}${parsed.pathname}`,
  );
}

function isTimeoutError(error) {
  return (
    error instanceof Error &&
    (error.name === "TimeoutError" || error.name === "AbortError")
  );
}

async function fetchWithSafeRedirects(rawUrl, options) {
  const {
    accept,
    token,
    apiOrigin,
    allowLoopbackHttp,
    fetchImpl,
    requestTimeoutMs = DEFAULT_REQUEST_TIMEOUT_MS,
  } = options;
  let currentUrl = assertAllowedUrl(rawUrl, allowLoopbackHttp);
  let leftApiOrigin = false;
  for (let hop = 0; hop <= MAX_REDIRECTS; hop += 1) {
    if (currentUrl.origin !== apiOrigin) {
      leftApiOrigin = true;
    }
    const headers = {
      accept,
      "user-agent": "linger-verify-desktop-release",
    };
    // Only send GitHub API credentials and version headers before leaving the
    // API origin; once redirected off apiOrigin, never re-attach them even if
    // a later hop bounces back to apiOrigin.
    if (!leftApiOrigin && currentUrl.origin === apiOrigin) {
      headers["x-github-api-version"] = "2022-11-28";
      if (token) {
        headers.authorization = `Bearer ${token}`;
      }
    }
    let response;
    try {
      response = await fetchImpl(currentUrl.toString(), {
        method: "GET",
        headers,
        redirect: "manual",
        signal: AbortSignal.timeout(requestTimeoutMs),
      });
    } catch (error) {
      if (isTimeoutError(error)) {
        fail(
          "GITHUB_API_ERROR",
          `Request timed out after ${requestTimeoutMs}ms while fetching ${currentUrl.origin}${currentUrl.pathname}`,
        );
      }
      fail(
        "GITHUB_API_ERROR",
        `Network error while fetching ${currentUrl.origin}${currentUrl.pathname}: ${error instanceof Error ? error.message : String(error)}`,
      );
    }
    if (
      response.status === 301 ||
      response.status === 302 ||
      response.status === 303 ||
      response.status === 307 ||
      response.status === 308
    ) {
      const location = response.headers.get("location");
      if (!location) {
        fail(
          "GITHUB_API_ERROR",
          `Redirect response (${response.status}) missing Location header`,
        );
      }
      // Drain unread redirect body to free sockets cleanly.
      await response.arrayBuffer().catch(() => undefined);
      currentUrl = assertAllowedUrl(
        new URL(location, currentUrl).toString(),
        allowLoopbackHttp,
      );
      continue;
    }
    return response;
  }
  fail("GITHUB_API_ERROR", `Too many redirects while fetching ${rawUrl}`);
}

async function fetchGitHubJson(url, ctx) {
  const response = await fetchWithSafeRedirects(url, {
    ...ctx,
    accept: "application/vnd.github+json",
  });
  if (response.status === 404) {
    await response.arrayBuffer().catch(() => undefined);
    return { status: 404, data: null };
  }
  if (!response.ok) {
    const body = await response.text().catch(() => "");
    fail(
      "GITHUB_API_ERROR",
      `GitHub API request failed (${response.status}) for ${url}: ${body.slice(0, 200)}`,
    );
  }
  try {
    const data = await response.json();
    return { status: response.status, data };
  } catch (error) {
    if (isTimeoutError(error)) {
      fail(
        "GITHUB_API_ERROR",
        `Request timed out after ${ctx.requestTimeoutMs}ms while reading JSON from ${url}`,
      );
    }
    fail(
      "GITHUB_API_ERROR",
      `Failed to read JSON from ${url}: ${error instanceof Error ? error.message : String(error)}`,
    );
  }
}

async function downloadAssetBytes(asset, ctx, maxBytes) {
  const url = asset.url || asset.browser_download_url;
  if (!url) {
    fail("GITHUB_API_ERROR", `Release asset ${asset.name} has no download URL`);
  }
  const response = await fetchWithSafeRedirects(url, {
    ...ctx,
    accept: "application/octet-stream",
  });
  if (!response.ok) {
    fail(
      "GITHUB_API_ERROR",
      `Failed to download asset ${asset.name} (HTTP ${response.status})`,
    );
  }
  const chunks = [];
  let total = 0;
  try {
    if (response.body) {
      for await (const chunk of response.body) {
        const buf = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk);
        total += buf.length;
        if (total > maxBytes) {
          fail(
            "GITHUB_API_ERROR",
            `Asset ${asset.name} exceeds maximum metadata size (${maxBytes} bytes)`,
          );
        }
        chunks.push(buf);
      }
    } else {
      const buf = Buffer.from(await response.arrayBuffer());
      total = buf.length;
      if (total > maxBytes) {
        fail(
          "GITHUB_API_ERROR",
          `Asset ${asset.name} exceeds maximum metadata size (${maxBytes} bytes)`,
        );
      }
      chunks.push(buf);
    }
  } catch (error) {
    if (error instanceof ReleaseVerificationError) throw error;
    if (isTimeoutError(error)) {
      fail(
        "GITHUB_API_ERROR",
        `Request timed out after ${ctx.requestTimeoutMs}ms while downloading ${asset.name}`,
      );
    }
    fail(
      "GITHUB_API_ERROR",
      `Failed while downloading ${asset.name}: ${error instanceof Error ? error.message : String(error)}`,
    );
  }
  const buffer = Buffer.concat(chunks, total);
  const sha256 = createHash("sha256").update(buffer).digest("hex");
  return { buffer, sha256, size: total };
}

async function streamAssetDigest(asset, ctx) {
  const url = asset.url || asset.browser_download_url;
  if (!url) {
    fail("GITHUB_API_ERROR", `Release asset ${asset.name} has no download URL`);
  }
  const response = await fetchWithSafeRedirects(url, {
    ...ctx,
    accept: "application/octet-stream",
  });
  if (!response.ok) {
    fail(
      "GITHUB_API_ERROR",
      `Failed to stream asset ${asset.name} (HTTP ${response.status})`,
    );
  }
  const hash = createHash("sha256");
  let size = 0;
  try {
    if (response.body) {
      for await (const chunk of response.body) {
        const buf = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk);
        hash.update(buf);
        size += buf.length;
      }
    } else {
      const buf = Buffer.from(await response.arrayBuffer());
      hash.update(buf);
      size = buf.length;
    }
  } catch (error) {
    if (isTimeoutError(error)) {
      fail(
        "GITHUB_API_ERROR",
        `Request timed out after ${ctx.requestTimeoutMs}ms while streaming ${asset.name}`,
      );
    }
    fail(
      "GITHUB_API_ERROR",
      `Failed while streaming ${asset.name}: ${error instanceof Error ? error.message : String(error)}`,
    );
  }
  return { sha256: hash.digest("hex"), size };
}

function parseGitHubAssetApiDigest(asset) {
  if (asset.digest === undefined || asset.digest === null) return null;
  if (typeof asset.digest !== "string") {
    fail(
      "SHA256_MISMATCH",
      `Invalid GitHub API digest format for ${asset.name}: ${JSON.stringify(asset.digest)}`,
    );
  }
  const match = /^sha256:([0-9a-f]{64})$/.exec(asset.digest);
  if (!match) {
    fail(
      "SHA256_MISMATCH",
      `Unsupported GitHub API digest for ${asset.name}: ${asset.digest}`,
    );
  }
  return match[1];
}

async function findReleaseByTag(repo, tag, allowDraft, ctx, apiBase) {
  const byTagUrl = `${apiBase}/repos/${repo}/releases/tags/${encodeURIComponent(tag)}`;
  const byTag = await fetchGitHubJson(byTagUrl, ctx);
  if (byTag.status === 200 && byTag.data) {
    return byTag.data;
  }
  if (!allowDraft) {
    fail(
      "GITHUB_API_ERROR",
      `Published GitHub Release ${tag} not found in ${repo}`,
    );
  }
  // Draft releases are not returned by /releases/tags/{tag}; scan recent
  // releases so post-upload verification can inspect a newly created draft.
  for (let page = 1; page <= MAX_RELEASE_LIST_PAGES; page += 1) {
    const listUrl = `${apiBase}/repos/${repo}/releases?per_page=100&page=${page}`;
    const list = await fetchGitHubJson(listUrl, ctx);
    if (list.status !== 200 || !Array.isArray(list.data)) {
      fail("GITHUB_API_ERROR", `Could not list releases in ${repo}`);
    }
    const found = list.data.find((entry) => entry?.tag_name === tag);
    if (found) return found;
    if (list.data.length < 100) break;
  }
  fail("GITHUB_API_ERROR", `GitHub Release ${tag} not found in ${repo}`);
}

export async function verifyPublishedRelease(options) {
  const {
    repo = DEFAULT_RELEASE_REPO,
    tag,
    token,
    allowDraft = false,
    allowMissingManifest = false,
    digestMode = "download",
    apiBaseUrl = DEFAULT_GITHUB_API_BASE_URL,
    updateManifestPath = DEFAULT_UPDATE_MANIFEST_PATH,
    fetchImpl = fetch,
    requestTimeoutMs = DEFAULT_REQUEST_TIMEOUT_MS,
  } = options;

  if (typeof repo !== "string" || !REPO_PATTERN.test(repo)) {
    fail(
      "INVALID_REPO",
      `Repository must be owner/name: ${JSON.stringify(repo)}`,
    );
  }
  if (digestMode !== "download" && digestMode !== "api") {
    fail(
      "INVALID_INPUT",
      `digestMode must be "download" or "api": ${JSON.stringify(digestMode)}`,
    );
  }
  if (!Number.isSafeInteger(requestTimeoutMs) || requestTimeoutMs <= 0) {
    fail(
      "INVALID_INPUT",
      `requestTimeoutMs must be a positive integer: ${JSON.stringify(requestTimeoutMs)}`,
    );
  }
  const { version, isPrerelease } = parseDesktopTag(tag);

  let parsedApiBase;
  try {
    parsedApiBase = new URL(apiBaseUrl);
  } catch {
    fail("INVALID_INPUT", `Invalid apiBaseUrl: ${JSON.stringify(apiBaseUrl)}`);
  }
  const allowLoopbackHttp =
    parsedApiBase.protocol === "http:" &&
    LOOPBACK_HOSTS.has(parsedApiBase.hostname);
  assertAllowedUrl(apiBaseUrl, allowLoopbackHttp);
  const normalizedApiBase = apiBaseUrl.replace(/\/+$/, "");

  const ctx = {
    token: token || undefined,
    apiOrigin: parsedApiBase.origin,
    allowLoopbackHttp,
    fetchImpl,
    requestTimeoutMs,
  };

  const release = await findReleaseByTag(
    repo,
    tag,
    allowDraft,
    ctx,
    normalizedApiBase,
  );
  if (release.tag_name !== tag) {
    fail(
      "GITHUB_API_ERROR",
      `Release tag mismatch: expected ${tag}, got ${JSON.stringify(release.tag_name)}`,
    );
  }
  const isDraft = Boolean(release.draft);
  if (isDraft && !allowDraft) {
    fail("RELEASE_IS_DRAFT", `Release ${tag} in ${repo} is still a draft`);
  }
  const releasePrerelease = Boolean(release.prerelease);
  if (releasePrerelease !== isPrerelease) {
    fail(
      "PRERELEASE_FLAG_MISMATCH",
      `Release ${tag} prerelease flag is ${releasePrerelease}, expected ${isPrerelease}`,
    );
  }

  let latestChecked = false;
  if (!isDraft) {
    const latestUrl = `${normalizedApiBase}/repos/${repo}/releases/latest`;
    const latest = await fetchGitHubJson(latestUrl, ctx);
    if (!isPrerelease) {
      if (latest.status !== 200 || !latest.data) {
        fail(
          "LATEST_MISMATCH",
          `releases/latest in ${repo} did not resolve (HTTP ${latest.status}); expected ${tag}`,
        );
      }
      if (
        latest.data.tag_name !== tag ||
        Boolean(latest.data.draft) ||
        Boolean(latest.data.prerelease)
      ) {
        fail(
          "LATEST_MISMATCH",
          `releases/latest in ${repo} resolved to ${JSON.stringify(latest.data.tag_name)} (draft=${Boolean(latest.data.draft)}, prerelease=${Boolean(latest.data.prerelease)}), expected stable ${tag}`,
        );
      }
      latestChecked = true;
    } else if (latest.status === 200 && latest.data?.tag_name === tag) {
      fail(
        "PRERELEASE_IS_LATEST",
        `Prerelease ${tag} must not be published as releases/latest in ${repo}`,
      );
    }
  }

  if (!Array.isArray(release.assets)) {
    fail("GITHUB_API_ERROR", `Release ${tag} response is missing assets array`);
  }
  const assetsByName = new Map();
  const actualNames = [];
  for (const asset of release.assets) {
    if (!asset || typeof asset.name !== "string") {
      fail("ASSET_SET_MISMATCH", "Release contains an asset without a name");
    }
    actualNames.push(asset.name);
    if (!assetsByName.has(asset.name)) {
      assetsByName.set(asset.name, asset);
    }
  }

  const { includeManifest, expected } = verifyAssetSetCompleteness(
    actualNames,
    version,
    allowMissingManifest,
  );

  const checksumsAsset = assetsByName.get(CHECKSUMS_FILE);
  const checksumsApiDigest = parseGitHubAssetApiDigest(checksumsAsset);
  const checksumsDownloaded = await downloadAssetBytes(
    checksumsAsset,
    ctx,
    MAX_METADATA_BYTES,
  );
  if (
    typeof checksumsAsset.size === "number" &&
    checksumsDownloaded.size !== checksumsAsset.size
  ) {
    fail(
      "SHA256_MISMATCH",
      `Downloaded size for ${CHECKSUMS_FILE} (${checksumsDownloaded.size}) does not match release metadata (${checksumsAsset.size})`,
    );
  }
  if (
    checksumsApiDigest !== null &&
    checksumsApiDigest !== checksumsDownloaded.sha256
  ) {
    fail(
      "SHA256_MISMATCH",
      `GitHub API digest for ${CHECKSUMS_FILE} (${checksumsApiDigest}) disagrees with downloaded bytes (${checksumsDownloaded.sha256})`,
    );
  }
  const checksumEntries = parseSha256Sums(
    checksumsDownloaded.buffer.toString("utf8"),
  );
  verifyChecksumCoverage(checksumEntries, expected);

  const verifiedAssets = new Map();
  let manifestBytes = null;
  let signatureText = null;

  for (const [name, expectedDigest] of checksumEntries) {
    const asset = assetsByName.get(name);
    const apiDigest = parseGitHubAssetApiDigest(asset);
    const isManifestMetadata =
      name === MANIFEST_FILE || name === SIGNATURE_FILE;

    if (isManifestMetadata) {
      const downloaded = await downloadAssetBytes(
        asset,
        ctx,
        MAX_METADATA_BYTES,
      );
      if (typeof asset.size === "number" && downloaded.size !== asset.size) {
        fail(
          "SHA256_MISMATCH",
          `Downloaded size for ${name} (${downloaded.size}) does not match release metadata (${asset.size})`,
        );
      }
      if (apiDigest !== null && apiDigest !== downloaded.sha256) {
        fail(
          "SHA256_MISMATCH",
          `GitHub API digest for ${name} (${apiDigest}) disagrees with downloaded bytes (${downloaded.sha256})`,
        );
      }
      if (downloaded.sha256 !== expectedDigest) {
        fail(
          "SHA256_MISMATCH",
          `SHA-256 mismatch for ${name}: expected ${expectedDigest} from ${CHECKSUMS_FILE}, got ${downloaded.sha256}`,
        );
      }
      verifiedAssets.set(name, {
        sha256: downloaded.sha256,
        size: downloaded.size,
      });
      if (name === MANIFEST_FILE) manifestBytes = downloaded.buffer;
      if (name === SIGNATURE_FILE)
        signatureText = downloaded.buffer.toString("utf8");
      continue;
    }

    if (digestMode === "api") {
      if (apiDigest === null) {
        fail(
          "SHA256_MISMATCH",
          `GitHub API did not report a sha256 digest for ${name}; rerun with --digest-mode download`,
        );
      }
      if (!Number.isSafeInteger(asset.size) || asset.size <= 0) {
        fail(
          "SHA256_MISMATCH",
          `GitHub API did not report a valid size for ${name}`,
        );
      }
      if (apiDigest !== expectedDigest) {
        fail(
          "SHA256_MISMATCH",
          `SHA-256 mismatch for ${name}: expected ${expectedDigest} from ${CHECKSUMS_FILE}, got API digest ${apiDigest}`,
        );
      }
      verifiedAssets.set(name, { sha256: apiDigest, size: asset.size });
      continue;
    }

    const streamed = await streamAssetDigest(asset, ctx);
    if (typeof asset.size === "number" && streamed.size !== asset.size) {
      fail(
        "SHA256_MISMATCH",
        `Downloaded size for ${name} (${streamed.size}) does not match release metadata (${asset.size})`,
      );
    }
    if (apiDigest !== null && apiDigest !== streamed.sha256) {
      fail(
        "SHA256_MISMATCH",
        `GitHub API digest for ${name} (${apiDigest}) disagrees with downloaded bytes (${streamed.sha256})`,
      );
    }
    if (streamed.sha256 !== expectedDigest) {
      fail(
        "SHA256_MISMATCH",
        `SHA-256 mismatch for ${name}: expected ${expectedDigest} from ${CHECKSUMS_FILE}, got ${streamed.sha256}`,
      );
    }
    verifiedAssets.set(name, streamed);
  }

  if (includeManifest) {
    const publicKeyPem = loadUpdatePublicKey(updateManifestPath);
    verifyUpdateManifest(manifestBytes, signatureText, {
      expectedVersion: version,
      publicKeyPem,
      assets: verifiedAssets,
    });
  }

  return {
    ok: true,
    mode: "published",
    repo,
    tag,
    version,
    prerelease: isPrerelease,
    draft: isDraft,
    latestChecked,
    manifestVerified: includeManifest,
    digestMode,
    assetCount: expected.length,
    assets: expected,
  };
}

export function parseCliArguments(argv) {
  const options = {
    repo: DEFAULT_RELEASE_REPO,
    tag: undefined,
    dir: undefined,
    allowDraft: false,
    allowMissingManifest: false,
    digestMode: "download",
    apiBaseUrl: DEFAULT_GITHUB_API_BASE_URL,
    updateManifestPath: DEFAULT_UPDATE_MANIFEST_PATH,
    json: false,
  };
  let remoteOnlyFlag = null;
  for (let index = 0; index < argv.length; index += 1) {
    const arg = argv[index];
    const nextValue = () => {
      index += 1;
      if (index >= argv.length) {
        throw new Error(`${arg} requires a value`);
      }
      return argv[index];
    };
    if (arg === "--tag") options.tag = nextValue();
    else if (arg === "--repo") {
      options.repo = nextValue();
      remoteOnlyFlag = "--repo";
    } else if (arg === "--dir") options.dir = nextValue();
    else if (arg === "--digest-mode") {
      options.digestMode = nextValue();
      remoteOnlyFlag = "--digest-mode";
    } else if (arg === "--api-base-url") {
      options.apiBaseUrl = nextValue();
      remoteOnlyFlag = "--api-base-url";
    } else if (arg === "--update-manifest")
      options.updateManifestPath = nextValue();
    else if (arg === "--allow-draft") {
      options.allowDraft = true;
      remoteOnlyFlag = "--allow-draft";
    } else if (arg === "--allow-missing-manifest")
      options.allowMissingManifest = true;
    else if (arg === "--json") options.json = true;
    else throw new Error(`Unknown argument: ${arg}`);
  }
  if (!options.tag) {
    throw new Error("--tag desktop-v<version> is required");
  }
  if (options.dir && remoteOnlyFlag) {
    throw new Error(`--dir cannot be combined with ${remoteOnlyFlag}`);
  }
  return options;
}

async function main() {
  let cli;
  try {
    cli = parseCliArguments(process.argv.slice(2));
  } catch (error) {
    process.stderr.write(
      `verify-desktop-release: ${error instanceof Error ? error.message : String(error)}\n` +
        `Usage: node scripts/verify-desktop-release.mjs --tag desktop-v<version> [--dir <path> | --repo <owner/name>] [--allow-draft] [--allow-missing-manifest] [--digest-mode download|api] [--update-manifest <path>] [--json]\n`,
    );
    process.exit(2);
  }

  try {
    const result = cli.dir
      ? await verifyLocalReleaseDirectory({
          dir: cli.dir,
          tag: cli.tag,
          allowMissingManifest: cli.allowMissingManifest,
          updateManifestPath: cli.updateManifestPath,
        })
      : await verifyPublishedRelease({
          repo: cli.repo,
          tag: cli.tag,
          token: process.env.GH_TOKEN || process.env.GITHUB_TOKEN || undefined,
          allowDraft: cli.allowDraft,
          allowMissingManifest: cli.allowMissingManifest,
          digestMode: cli.digestMode,
          apiBaseUrl: cli.apiBaseUrl,
          updateManifestPath: cli.updateManifestPath,
        });
    if (cli.json) {
      process.stdout.write(`${JSON.stringify(result, null, 2)}\n`);
    } else {
      const targetLabel =
        result.mode === "local"
          ? `local directory ${cli.dir}`
          : `${result.repo} (${result.draft ? "draft" : result.prerelease ? "prerelease" : "stable/latest"})`;
      process.stdout.write(
        `verify-desktop-release: OK ${result.tag} in ${targetLabel} ` +
          `(${result.assetCount} assets, sha256 verified, manifest=${result.manifestVerified ? "ed25519-verified" : "absent"})\n`,
      );
    }
  } catch (error) {
    const code =
      error instanceof ReleaseVerificationError ? `[${error.code}] ` : "";
    process.stderr.write(
      `verify-desktop-release: FAILED ${code}${error instanceof Error ? error.message : String(error)}\n`,
    );
    process.exit(1);
  }
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? "").href) {
  await main();
}
