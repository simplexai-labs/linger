import { execFileSync, spawnSync } from "node:child_process";
import {
  createHash,
  createPublicKey,
  generateKeyPairSync,
  sign,
} from "node:crypto";
import {
  copyFileSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import path from "node:path";

import { afterEach, describe, expect, it } from "vitest";
import { parse as parseYaml } from "yaml";

import {
  ReleaseVerificationError,
  expectedReleaseAssets,
  loadUpdatePublicKey,
  parseDesktopTag,
  parseSha256Sums,
  verifyLocalReleaseDirectory,
  verifyPublishedRelease,
  verifyUpdateManifest,
} from "./verify-desktop-release.mjs";

const repoRoot = process.cwd();
const verifierScript = path.join(
  repoRoot,
  "scripts/verify-desktop-release.mjs",
);
const realUpdateManifestPath = path.join(
  repoRoot,
  "apps/desktop/src/main/update-manifest.ts",
);
const temporaryDirs: string[] = [];

function makeTempDir(prefix = "verify-desktop-release-"): string {
  const dir = mkdtempSync(path.join(tmpdir(), prefix));
  temporaryDirs.push(dir);
  return dir;
}

function sha256Hex(data: Buffer | string): string {
  return createHash("sha256").update(data).digest("hex");
}

interface SignedFixture {
  dir: string;
  tag: string;
  version: string;
  updateManifestPath: string;
  publicPem: string;
  privateKey: ReturnType<typeof generateKeyPairSync>["privateKey"];
  files: Map<string, Buffer>;
}

function createSignedReleaseFixture(
  options: {
    tag?: string;
    includeManifest?: boolean;
    manifestVersionOverride?: string;
    manifestSchemaOverride?: number;
    manifestMutator?: (manifest: Record<string, unknown>) => void;
  } = {},
): SignedFixture {
  const tag = options.tag ?? "desktop-v0.16.36";
  const version = tag.slice("desktop-v".length);
  const includeManifest = options.includeManifest ?? true;
  const dir = makeTempDir();
  const keyDir = makeTempDir("verify-desktop-key-");
  const { privateKey, publicKey } = generateKeyPairSync("ed25519");
  const publicPem = publicKey
    .export({ type: "spki", format: "pem" })
    .toString()
    .trim();
  const updateManifestPath = path.join(keyDir, "update-manifest.ts");
  writeFileSync(
    updateManifestPath,
    `export const UPDATE_PUBLIC_KEY = \`${publicPem}\`;\n`,
  );

  const files = new Map<string, Buffer>([
    [`Linger-${version}-macos-arm64.dmg`, Buffer.from(`dmg-${version}`)],
    [
      `Linger-${version}-macos-arm64.app.tar.gz`,
      Buffer.from(`app-tar-${version}`),
    ],
    [`Linger-${version}-linux-x64.tar.gz`, Buffer.from(`linux-tar-${version}`)],
    [
      `Linger-${version}-windows-x64-setup.exe`,
      Buffer.from(`win-setup-${version}`),
    ],
    [
      `Linger-${version}-windows-x64-portable.zip`,
      Buffer.from(`win-portable-${version}`),
    ],
  ]);

  if (includeManifest) {
    const manifestObj: Record<string, unknown> = {
      schema: options.manifestSchemaOverride ?? 2,
      version: options.manifestVersionOverride ?? version,
      packages: {
        "darwin-arm64": {
          file: `Linger-${version}-macos-arm64.app.tar.gz`,
          sha256: sha256Hex(
            files.get(`Linger-${version}-macos-arm64.app.tar.gz`)!,
          ),
          size: files.get(`Linger-${version}-macos-arm64.app.tar.gz`)!.length,
        },
        "linux-x64": {
          file: `Linger-${version}-linux-x64.tar.gz`,
          sha256: sha256Hex(files.get(`Linger-${version}-linux-x64.tar.gz`)!),
          size: files.get(`Linger-${version}-linux-x64.tar.gz`)!.length,
        },
        "win32-x64": {
          file: `Linger-${version}-windows-x64-setup.exe`,
          sha256: sha256Hex(
            files.get(`Linger-${version}-windows-x64-setup.exe`)!,
          ),
          size: files.get(`Linger-${version}-windows-x64-setup.exe`)!.length,
        },
        "win32-x64-archive": {
          file: `Linger-${version}-windows-x64-portable.zip`,
          sha256: sha256Hex(
            files.get(`Linger-${version}-windows-x64-portable.zip`)!,
          ),
          size: files.get(`Linger-${version}-windows-x64-portable.zip`)!.length,
        },
      },
    };
    options.manifestMutator?.(manifestObj);
    const manifestBytes = Buffer.from(
      `${JSON.stringify(manifestObj, null, 2)}\n`,
    );
    const sigText = `${sign(null, manifestBytes, privateKey).toString("base64")}\n`;
    files.set("manifest.json", manifestBytes);
    files.set("manifest.json.sig", Buffer.from(sigText, "utf8"));
  }

  const checksumLines = [...files.entries()]
    .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
    .map(([name, data]) => `${sha256Hex(data)}  ${name}\n`)
    .join("");
  files.set("SHA256SUMS.txt", Buffer.from(checksumLines, "utf8"));

  for (const [name, data] of files) {
    writeFileSync(path.join(dir, name), data);
  }

  return {
    dir,
    tag,
    version,
    updateManifestPath,
    publicPem,
    privateKey,
    files,
  };
}

interface MockGitHubReleaseOptions {
  tag: string;
  draft?: boolean;
  prerelease?: boolean;
  latestTag?: string | null;
  files: Map<string, Buffer>;
  digestOverrides?: Record<string, string | undefined>;
  omitApiDigests?: boolean;
  tamperDownloadAsset?: string;
}

async function startMockGitHubApi(options: MockGitHubReleaseOptions) {
  const server = createServer((req, res) => {
    const url = new URL(req.url ?? "/", "http://127.0.0.1");
    const baseUrl = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;

    const assetsPayload = [...options.files.entries()].map(
      ([name, data], index) => {
        const digestOverride =
          options.digestOverrides && name in options.digestOverrides
            ? options.digestOverrides[name]
            : undefined;
        const digest = options.omitApiDigests
          ? undefined
          : digestOverride !== undefined
            ? digestOverride
            : `sha256:${sha256Hex(data)}`;
        return {
          id: index + 1,
          name,
          size: data.length,
          ...(digest !== undefined ? { digest } : {}),
          url: `${baseUrl}/repos/simplexai-labs/linger/releases/assets/${index + 1}`,
          browser_download_url: `${baseUrl}/download/${encodeURIComponent(name)}`,
        };
      },
    );

    const releasePayload = {
      id: 100,
      tag_name: options.tag,
      draft: options.draft ?? false,
      prerelease: options.prerelease ?? false,
      assets: assetsPayload,
    };

    if (
      url.pathname ===
      `/repos/simplexai-labs/linger/releases/tags/${encodeURIComponent(options.tag)}`
    ) {
      if (releasePayload.draft) {
        res.writeHead(404, { "content-type": "application/json" });
        res.end(JSON.stringify({ message: "Not Found" }));
        return;
      }
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify(releasePayload));
      return;
    }

    if (url.pathname === "/repos/simplexai-labs/linger/releases") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify([releasePayload]));
      return;
    }

    if (url.pathname === "/repos/simplexai-labs/linger/releases/latest") {
      if (options.latestTag === null) {
        res.writeHead(404, { "content-type": "application/json" });
        res.end(JSON.stringify({ message: "Not Found" }));
        return;
      }
      res.writeHead(200, { "content-type": "application/json" });
      res.end(
        JSON.stringify({
          id: 100,
          tag_name: options.latestTag ?? options.tag,
          draft: false,
          prerelease: false,
        }),
      );
      return;
    }

    const assetMatch =
      /^\/repos\/simplexai-labs\/linger\/releases\/assets\/(\d+)$/.exec(
        url.pathname,
      );
    if (assetMatch) {
      const idx = Number(assetMatch[1]) - 1;
      const entries = [...options.files.entries()];
      const entry = entries[idx];
      if (!entry) {
        res.writeHead(404);
        res.end();
        return;
      }
      const [name, data] = entry;
      const payload =
        options.tamperDownloadAsset === name
          ? Buffer.concat([
              data.subarray(0, Math.max(0, data.length - 1)),
              Buffer.from([0xff]),
            ])
          : data;
      res.writeHead(200, { "content-type": "application/octet-stream" });
      res.end(payload);
      return;
    }

    res.writeHead(404, { "content-type": "application/json" });
    res.end(JSON.stringify({ message: "Not Found" }));
  });

  await new Promise<void>((resolve) => {
    server.listen(0, "127.0.0.1", () => resolve());
  });
  const port = (server.address() as AddressInfo).port;
  return {
    apiBaseUrl: `http://127.0.0.1:${port}`,
    close: () =>
      new Promise<void>((resolve, reject) =>
        server.close((err) => (err ? reject(err) : resolve())),
      ),
  };
}

afterEach(() => {
  for (const dir of temporaryDirs.splice(0)) {
    rmSync(dir, { recursive: true, force: true });
  }
});

describe("parseDesktopTag and expectedReleaseAssets", () => {
  it("parses stable and prerelease desktop and shell tags", () => {
    expect(parseDesktopTag("desktop-v0.16.36")).toEqual({
      tag: "desktop-v0.16.36",
      version: "0.16.36",
      isPrerelease: false,
    });
    expect(parseDesktopTag("desktop-v0.16.36-rc.1")).toEqual({
      tag: "desktop-v0.16.36-rc.1",
      version: "0.16.36-rc.1",
      isPrerelease: true,
    });
    expect(parseDesktopTag("shell-v0.2.0")).toEqual({
      tag: "shell-v0.2.0",
      version: "0.2.0",
      isPrerelease: false,
    });
    expect(parseDesktopTag("shell-v0.2.0-rc.1")).toEqual({
      tag: "shell-v0.2.0-rc.1",
      version: "0.2.0-rc.1",
      isPrerelease: true,
    });
  });

  it.each([
    "",
    "0.16.36",
    "v0.16.36",
    "cli-v0.16.36",
    "desktop-v0.16",
    "desktop-v0.16.36-",
    "desktop-v0.16.36/../evil",
  ])("rejects invalid tag %j", (badTag) => {
    expect(() => parseDesktopTag(badTag)).toThrow(ReleaseVerificationError);
  });

  it("returns exact expected asset list with and without manifest", () => {
    expect(expectedReleaseAssets("0.16.36", { includeManifest: true })).toEqual(
      [
        "Linger-0.16.36-linux-x64.tar.gz",
        "Linger-0.16.36-macos-arm64.app.tar.gz",
        "Linger-0.16.36-macos-arm64.dmg",
        "Linger-0.16.36-windows-x64-portable.zip",
        "Linger-0.16.36-windows-x64-setup.exe",
        "SHA256SUMS.txt",
        "manifest.json",
        "manifest.json.sig",
      ],
    );
    expect(
      expectedReleaseAssets("0.16.36", { includeManifest: false }),
    ).toEqual([
      "Linger-0.16.36-linux-x64.tar.gz",
      "Linger-0.16.36-macos-arm64.app.tar.gz",
      "Linger-0.16.36-macos-arm64.dmg",
      "Linger-0.16.36-windows-x64-portable.zip",
      "Linger-0.16.36-windows-x64-setup.exe",
      "SHA256SUMS.txt",
    ]);
  });
});

describe("loadUpdatePublicKey", () => {
  it("loads the real UPDATE_PUBLIC_KEY from apps/desktop/src/main/update-manifest.ts without hardcoding", () => {
    const loaded = loadUpdatePublicKey(realUpdateManifestPath);
    const source = readFileSync(realUpdateManifestPath, "utf8");
    expect(source).toContain(loaded);

    const parsedKey = createPublicKey(loaded);
    expect(parsedKey.asymmetricKeyType).toBe("ed25519");

    const verifierSource = readFileSync(verifierScript, "utf8");
    const keyBody = loaded
      .split("\n")
      .filter((line) => !line.startsWith("-----"))
      .join("");
    expect(verifierSource).not.toContain(keyBody);
  });

  it("fails when update-manifest.ts lacks a valid Ed25519 UPDATE_PUBLIC_KEY", () => {
    const dir = makeTempDir();
    const missingFile = path.join(dir, "missing-key.ts");
    writeFileSync(missingFile, "export const OTHER = 1;\n");
    expect(() => loadUpdatePublicKey(missingFile)).toThrow(
      ReleaseVerificationError,
    );

    const rsaKey = generateKeyPairSync("rsa", { modulusLength: 2048 });
    const rsaFile = path.join(dir, "rsa-key.ts");
    writeFileSync(
      rsaFile,
      `export const UPDATE_PUBLIC_KEY = \`${rsaKey.publicKey.export({ type: "spki", format: "pem" }).toString().trim()}\`;\n`,
    );
    expect(() => loadUpdatePublicKey(rsaFile)).toThrow(
      ReleaseVerificationError,
    );
  });
});

describe("parseSha256Sums", () => {
  const digestA = "a".repeat(64);
  const digestB = "b".repeat(64);

  it("parses valid sha256sum lines", () => {
    const parsed = parseSha256Sums(
      `${digestA}  Linger-0.16.36-linux-x64.tar.gz\n${digestB}  manifest.json\n`,
    );
    expect(parsed.get("Linger-0.16.36-linux-x64.tar.gz")).toBe(digestA);
    expect(parsed.get("manifest.json")).toBe(digestB);
    expect(parsed.size).toBe(2);
  });

  it.each([
    ["empty file", ""],
    ["single space separator", `${digestA} Linger-0.16.36-linux-x64.tar.gz\n`],
    ["uppercase hex", `${"A".repeat(64)}  Linger-0.16.36-linux-x64.tar.gz\n`],
    ["short digest", `${"a".repeat(63)}  Linger-0.16.36-linux-x64.tar.gz\n`],
    ["binary mode prefix", `${digestA}  *Linger-0.16.36-linux-x64.tar.gz\n`],
    [
      "blank line inside",
      `${digestA}  manifest.json\n\n${digestB}  manifest.json.sig\n`,
    ],
    ["CRLF line endings", `${digestA}  manifest.json\r\n`],
    [
      "parent path traversal",
      `${digestA}  ../Linger-0.16.36-linux-x64.tar.gz\n`,
    ],
    ["windows traversal", `${digestA}  ..\\Linger-0.16.36-linux-x64.tar.gz\n`],
    [
      "nested slash path",
      `${digestA}  subdir/Linger-0.16.36-linux-x64.tar.gz\n`,
    ],
    ["absolute path", `${digestA}  /etc/passwd\n`],
    ["double dot segment", `${digestA}  Linger..dmg\n`],
    ["hidden file", `${digestA}  .env\n`],
    [
      "duplicate filename",
      `${digestA}  manifest.json\n${digestB}  manifest.json\n`,
    ],
    ["self reference", `${digestA}  SHA256SUMS.txt\n`],
  ])("rejects %s", (_label, content) => {
    expect(() => parseSha256Sums(content)).toThrow(ReleaseVerificationError);
  });
});

describe("verifyUpdateManifest", () => {
  it("rejects malformed base64 and wrong-length signatures", () => {
    const fixture = createSignedReleaseFixture();
    const manifestBytes = fixture.files.get("manifest.json")!;
    const assetStats = new Map(
      [...fixture.files.entries()].map(([name, buf]) => [
        name,
        { sha256: sha256Hex(buf), size: buf.length },
      ]),
    );

    expect(() =>
      verifyUpdateManifest(manifestBytes, "not-valid-base64!!!", {
        expectedVersion: fixture.version,
        publicKeyPem: fixture.publicPem,
        assets: assetStats,
      }),
    ).toThrow(ReleaseVerificationError);

    expect(() =>
      verifyUpdateManifest(
        manifestBytes,
        Buffer.alloc(32, 1).toString("base64"),
        {
          expectedVersion: fixture.version,
          publicKeyPem: fixture.publicPem,
          assets: assetStats,
        },
      ),
    ).toThrow(ReleaseVerificationError);
  });
});

describe("verifyLocalReleaseDirectory", () => {
  it("verifies a complete signed stable and prerelease directory", async () => {
    const stable = createSignedReleaseFixture({ tag: "desktop-v0.16.36" });
    const stableResult = await verifyLocalReleaseDirectory({
      dir: stable.dir,
      tag: stable.tag,
      updateManifestPath: stable.updateManifestPath,
    });
    expect(stableResult.ok).toBe(true);
    expect(stableResult.version).toBe("0.16.36");
    expect(stableResult.prerelease).toBe(false);
    expect(stableResult.manifestVerified).toBe(true);
    expect(stableResult.assetCount).toBe(8);

    const rc = createSignedReleaseFixture({ tag: "desktop-v0.16.36-rc.1" });
    const rcResult = await verifyLocalReleaseDirectory({
      dir: rc.dir,
      tag: rc.tag,
      updateManifestPath: rc.updateManifestPath,
    });
    expect(rcResult.ok).toBe(true);
    expect(rcResult.prerelease).toBe(true);
    expect(rcResult.manifestVerified).toBe(true);
  });

  it("rejects tampered manifest signature", async () => {
    const fixture = createSignedReleaseFixture();
    const sigBuf = Buffer.from(
      fixture.files.get("manifest.json.sig")!.toString("utf8").trim(),
      "base64",
    );
    sigBuf[0] = (sigBuf[0] ?? 0) ^ 0xff;
    const tamperedSig = `${sigBuf.toString("base64")}\n`;
    writeFileSync(path.join(fixture.dir, "manifest.json.sig"), tamperedSig);
    // Recompute SHA256SUMS.txt so only the Ed25519 signature fails.
    const updatedFiles = new Map(fixture.files);
    updatedFiles.set("manifest.json.sig", Buffer.from(tamperedSig, "utf8"));
    updatedFiles.delete("SHA256SUMS.txt");
    const sums = [...updatedFiles.entries()]
      .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
      .map(([name, data]) => `${sha256Hex(data)}  ${name}\n`)
      .join("");
    writeFileSync(path.join(fixture.dir, "SHA256SUMS.txt"), sums);

    await expect(
      verifyLocalReleaseDirectory({
        dir: fixture.dir,
        tag: fixture.tag,
        updateManifestPath: fixture.updateManifestPath,
      }),
    ).rejects.toThrow(/signature/i);
  });

  it("rejects manifest signed by a different Ed25519 key", async () => {
    const fixture = createSignedReleaseFixture();
    const otherKey = generateKeyPairSync("ed25519");
    const otherManifestPath = path.join(makeTempDir(), "update-manifest.ts");
    writeFileSync(
      otherManifestPath,
      `export const UPDATE_PUBLIC_KEY = \`${otherKey.publicKey.export({ type: "spki", format: "pem" }).toString().trim()}\`;\n`,
    );

    await expect(
      verifyLocalReleaseDirectory({
        dir: fixture.dir,
        tag: fixture.tag,
        updateManifestPath: otherManifestPath,
      }),
    ).rejects.toThrow(/signature/i);
  });

  it("rejects tampered asset bytes against SHA256SUMS.txt", async () => {
    const fixture = createSignedReleaseFixture();
    writeFileSync(
      path.join(fixture.dir, `Linger-${fixture.version}-macos-arm64.dmg`),
      "corrupted-dmg",
    );

    await expect(
      verifyLocalReleaseDirectory({
        dir: fixture.dir,
        tag: fixture.tag,
        updateManifestPath: fixture.updateManifestPath,
      }),
    ).rejects.toThrow(/sha-?256|digest/i);
  });

  it("rejects path traversal inside SHA256SUMS.txt", async () => {
    const fixture = createSignedReleaseFixture();
    const sumsPath = path.join(fixture.dir, "SHA256SUMS.txt");
    const current = readFileSync(sumsPath, "utf8");
    writeFileSync(sumsPath, `${current}${"a".repeat(64)}  ../escape.bin\n`);

    await expect(
      verifyLocalReleaseDirectory({
        dir: fixture.dir,
        tag: fixture.tag,
        updateManifestPath: fixture.updateManifestPath,
      }),
    ).rejects.toThrow(/unsafe|traversal|SHA256SUMS/i);
  });

  it("rejects missing platform asset and extra stray asset", async () => {
    const missing = createSignedReleaseFixture();
    rmSync(
      path.join(
        missing.dir,
        `Linger-${missing.version}-windows-x64-portable.zip`,
      ),
    );
    await expect(
      verifyLocalReleaseDirectory({
        dir: missing.dir,
        tag: missing.tag,
        updateManifestPath: missing.updateManifestPath,
      }),
    ).rejects.toThrow(/missing/i);

    const stray = createSignedReleaseFixture();
    writeFileSync(path.join(stray.dir, "install.sh"), "#!/bin/sh\n");
    await expect(
      verifyLocalReleaseDirectory({
        dir: stray.dir,
        tag: stray.tag,
        updateManifestPath: stray.updateManifestPath,
      }),
    ).rejects.toThrow(/unexpected|stray/i);
  });

  it("rejects version mismatch and invalid manifest structure even when validly signed", async () => {
    const wrongVersion = createSignedReleaseFixture({
      tag: "desktop-v0.16.36",
      manifestVersionOverride: "0.16.35",
    });
    await expect(
      verifyLocalReleaseDirectory({
        dir: wrongVersion.dir,
        tag: wrongVersion.tag,
        updateManifestPath: wrongVersion.updateManifestPath,
      }),
    ).rejects.toThrow(/version/i);

    const wrongSchema = createSignedReleaseFixture({
      tag: "desktop-v0.16.36",
      manifestSchemaOverride: 1,
    });
    await expect(
      verifyLocalReleaseDirectory({
        dir: wrongSchema.dir,
        tag: wrongSchema.tag,
        updateManifestPath: wrongSchema.updateManifestPath,
      }),
    ).rejects.toThrow(/schema/i);

    const wrongSize = createSignedReleaseFixture({
      tag: "desktop-v0.16.36",
      manifestMutator: (manifest) => {
        const pkgs = manifest.packages as Record<string, { size: number }>;
        pkgs["linux-x64"].size += 1;
      },
    });
    await expect(
      verifyLocalReleaseDirectory({
        dir: wrongSize.dir,
        tag: wrongSize.tag,
        updateManifestPath: wrongSize.updateManifestPath,
      }),
    ).rejects.toThrow(/size/i);
  });

  it("rejects symlink assets and nested subdirectories", async () => {
    const fixture = createSignedReleaseFixture();
    const dmgName = `Linger-${fixture.version}-macos-arm64.dmg`;
    const externalFile = path.join(makeTempDir(), "real.dmg");
    writeFileSync(externalFile, fixture.files.get(dmgName)!);
    rmSync(path.join(fixture.dir, dmgName));
    symlinkSync(externalFile, path.join(fixture.dir, dmgName));

    await expect(
      verifyLocalReleaseDirectory({
        dir: fixture.dir,
        tag: fixture.tag,
        updateManifestPath: fixture.updateManifestPath,
      }),
    ).rejects.toThrow(/symlink|regular file/i);

    const withSubdir = createSignedReleaseFixture();
    mkdirSync(path.join(withSubdir.dir, "nested"));
    await expect(
      verifyLocalReleaseDirectory({
        dir: withSubdir.dir,
        tag: withSubdir.tag,
        updateManifestPath: withSubdir.updateManifestPath,
      }),
    ).rejects.toThrow(/regular.*file/i);
  });

  it("verifies artifacts produced end-to-end by desktop-release.sh manifest and checksums", async () => {
    const version = "0.16.36";
    const tag = `desktop-v${version}`;
    const checkoutRoot = makeTempDir("verify-desktop-e2e-repo-");
    const releaseDir = makeTempDir("verify-desktop-e2e-assets-");
    const keyDir = makeTempDir("verify-desktop-e2e-key-");
    const { privateKey, publicKey } = generateKeyPairSync("ed25519");

    mkdirSync(path.join(checkoutRoot, "scripts/ci"), { recursive: true });
    mkdirSync(path.join(checkoutRoot, "apps/desktop/src/main"), {
      recursive: true,
    });
    copyFileSync(
      path.join(repoRoot, "scripts/ci/desktop-release.sh"),
      path.join(checkoutRoot, "scripts/ci/desktop-release.sh"),
    );
    const updateManifestPath = path.join(
      checkoutRoot,
      "apps/desktop/src/main/update-manifest.ts",
    );
    writeFileSync(
      updateManifestPath,
      `export const UPDATE_PUBLIC_KEY = \`${publicKey.export({ type: "spki", format: "pem" }).toString().trim()}\`;\n`,
    );
    const keyFile = path.join(keyDir, "update.pem");
    writeFileSync(
      keyFile,
      privateKey.export({ type: "pkcs8", format: "pem" }).toString(),
    );

    for (const file of [
      `Linger-${version}-macos-arm64.dmg`,
      `Linger-${version}-macos-arm64.app.tar.gz`,
      `Linger-${version}-linux-x64.tar.gz`,
      `Linger-${version}-windows-x64-setup.exe`,
      `Linger-${version}-windows-x64-portable.zip`,
    ]) {
      writeFileSync(path.join(releaseDir, file), `payload:${file}`);
    }

    const scriptCopy = path.join(checkoutRoot, "scripts/ci/desktop-release.sh");
    const manifestRun = spawnSync(
      "bash",
      [scriptCopy, "manifest", releaseDir, version],
      {
        encoding: "utf8",
        env: {
          PATH: process.env.PATH ?? "",
          HOME: tmpdir(),
          DESKTOP_UPDATE_KEY: keyFile,
        },
      },
    );
    expect(manifestRun.status, manifestRun.stderr).toBe(0);

    const checksumRun = spawnSync(
      "bash",
      [scriptCopy, "checksums", releaseDir, version],
      {
        encoding: "utf8",
        env: { PATH: process.env.PATH ?? "", HOME: tmpdir() },
      },
    );
    expect(checksumRun.status, checksumRun.stderr).toBe(0);

    const verified = await verifyLocalReleaseDirectory({
      dir: releaseDir,
      tag,
      updateManifestPath,
    });
    expect(verified.ok).toBe(true);
    expect(verified.manifestVerified).toBe(true);
    expect(verified.assetCount).toBe(8);
  });

  it("handles allowMissingManifest strictly (both absent ok, one present rejected)", async () => {
    const withoutManifest = createSignedReleaseFixture({
      includeManifest: false,
    });

    await expect(
      verifyLocalReleaseDirectory({
        dir: withoutManifest.dir,
        tag: withoutManifest.tag,
        updateManifestPath: withoutManifest.updateManifestPath,
      }),
    ).rejects.toThrow(/missing/i);

    const allowed = await verifyLocalReleaseDirectory({
      dir: withoutManifest.dir,
      tag: withoutManifest.tag,
      updateManifestPath: withoutManifest.updateManifestPath,
      allowMissingManifest: true,
    });
    expect(allowed.ok).toBe(true);
    expect(allowed.manifestVerified).toBe(false);

    // Half-present manifest must still fail even with allowMissingManifest.
    const half = createSignedReleaseFixture({ includeManifest: true });
    rmSync(path.join(half.dir, "manifest.json.sig"));
    await expect(
      verifyLocalReleaseDirectory({
        dir: half.dir,
        tag: half.tag,
        updateManifestPath: half.updateManifestPath,
        allowMissingManifest: true,
      }),
    ).rejects.toThrow(/missing/i);
  });
});

describe("verifyPublishedRelease (mock GitHub Releases API)", () => {
  it("verifies a published stable release when releases/latest resolves to the expected tag", async () => {
    const fixture = createSignedReleaseFixture({ tag: "desktop-v0.16.36" });
    const mock = await startMockGitHubApi({
      tag: fixture.tag,
      draft: false,
      prerelease: false,
      latestTag: fixture.tag,
      files: fixture.files,
    });
    try {
      const result = await verifyPublishedRelease({
        repo: "simplexai-labs/linger",
        tag: fixture.tag,
        apiBaseUrl: mock.apiBaseUrl,
        updateManifestPath: fixture.updateManifestPath,
      });
      expect(result.ok).toBe(true);
      expect(result.latestChecked).toBe(true);
      expect(result.manifestVerified).toBe(true);
      expect(result.assetCount).toBe(8);

      const apiMode = await verifyPublishedRelease({
        repo: "simplexai-labs/linger",
        tag: fixture.tag,
        apiBaseUrl: mock.apiBaseUrl,
        updateManifestPath: fixture.updateManifestPath,
        digestMode: "api",
      });
      expect(apiMode.ok).toBe(true);
    } finally {
      await mock.close();
    }
  });

  it("rejects a published stable release when releases/latest points to another tag", async () => {
    const fixture = createSignedReleaseFixture({ tag: "desktop-v0.16.36" });
    const mock = await startMockGitHubApi({
      tag: fixture.tag,
      draft: false,
      prerelease: false,
      latestTag: "desktop-v0.16.35",
      files: fixture.files,
    });
    try {
      await expect(
        verifyPublishedRelease({
          repo: "simplexai-labs/linger",
          tag: fixture.tag,
          apiBaseUrl: mock.apiBaseUrl,
          updateManifestPath: fixture.updateManifestPath,
        }),
      ).rejects.toThrow(/latest/i);
    } finally {
      await mock.close();
    }
  });

  it("verifies a -rc prerelease without requiring releases/latest and rejects if prerelease became latest", async () => {
    const fixture = createSignedReleaseFixture({
      tag: "desktop-v0.16.36-rc.1",
    });
    const okMock = await startMockGitHubApi({
      tag: fixture.tag,
      draft: false,
      prerelease: true,
      latestTag: "desktop-v0.16.35",
      files: fixture.files,
    });
    try {
      const result = await verifyPublishedRelease({
        repo: "simplexai-labs/linger",
        tag: fixture.tag,
        apiBaseUrl: okMock.apiBaseUrl,
        updateManifestPath: fixture.updateManifestPath,
      });
      expect(result.ok).toBe(true);
      expect(result.prerelease).toBe(true);
      expect(result.latestChecked).toBe(false);
    } finally {
      await okMock.close();
    }

    const noLatestMock = await startMockGitHubApi({
      tag: fixture.tag,
      draft: false,
      prerelease: true,
      latestTag: null,
      files: fixture.files,
    });
    try {
      const result = await verifyPublishedRelease({
        repo: "simplexai-labs/linger",
        tag: fixture.tag,
        apiBaseUrl: noLatestMock.apiBaseUrl,
        updateManifestPath: fixture.updateManifestPath,
      });
      expect(result.ok).toBe(true);
    } finally {
      await noLatestMock.close();
    }

    const badLatestMock = await startMockGitHubApi({
      tag: fixture.tag,
      draft: false,
      prerelease: true,
      latestTag: fixture.tag,
      files: fixture.files,
    });
    try {
      await expect(
        verifyPublishedRelease({
          repo: "simplexai-labs/linger",
          tag: fixture.tag,
          apiBaseUrl: badLatestMock.apiBaseUrl,
          updateManifestPath: fixture.updateManifestPath,
        }),
      ).rejects.toThrow(/prerelease.*latest/i);
    } finally {
      await badLatestMock.close();
    }
  });

  it("rejects draft releases by default and verifies them when allowDraft is true", async () => {
    const fixture = createSignedReleaseFixture({ tag: "desktop-v0.16.36" });
    const mock = await startMockGitHubApi({
      tag: fixture.tag,
      draft: true,
      prerelease: false,
      latestTag: "desktop-v0.16.35",
      files: fixture.files,
    });
    try {
      await expect(
        verifyPublishedRelease({
          repo: "simplexai-labs/linger",
          tag: fixture.tag,
          apiBaseUrl: mock.apiBaseUrl,
          updateManifestPath: fixture.updateManifestPath,
        }),
      ).rejects.toThrow(ReleaseVerificationError);

      const draftResult = await verifyPublishedRelease({
        repo: "simplexai-labs/linger",
        tag: fixture.tag,
        apiBaseUrl: mock.apiBaseUrl,
        updateManifestPath: fixture.updateManifestPath,
        allowDraft: true,
      });
      expect(draftResult.ok).toBe(true);
      expect(draftResult.draft).toBe(true);
      expect(draftResult.latestChecked).toBe(false);
    } finally {
      await mock.close();
    }
  });

  it("detects tampered downloaded asset bytes even when GitHub API digest claims to match", async () => {
    const fixture = createSignedReleaseFixture({ tag: "desktop-v0.16.36" });
    const mock = await startMockGitHubApi({
      tag: fixture.tag,
      draft: false,
      prerelease: false,
      latestTag: fixture.tag,
      files: fixture.files,
      tamperDownloadAsset: `Linger-${fixture.version}-linux-x64.tar.gz`,
    });
    try {
      await expect(
        verifyPublishedRelease({
          repo: "simplexai-labs/linger",
          tag: fixture.tag,
          apiBaseUrl: mock.apiBaseUrl,
          updateManifestPath: fixture.updateManifestPath,
        }),
      ).rejects.toThrow(/sha-?256|digest/i);
    } finally {
      await mock.close();
    }
  });

  it("rejects api digestMode when API asset digests are missing", async () => {
    const fixture = createSignedReleaseFixture({ tag: "desktop-v0.16.36" });
    const mock = await startMockGitHubApi({
      tag: fixture.tag,
      draft: false,
      prerelease: false,
      latestTag: fixture.tag,
      files: fixture.files,
      omitApiDigests: true,
    });
    try {
      await expect(
        verifyPublishedRelease({
          repo: "simplexai-labs/linger",
          tag: fixture.tag,
          apiBaseUrl: mock.apiBaseUrl,
          updateManifestPath: fixture.updateManifestPath,
          digestMode: "api",
        }),
      ).rejects.toThrow(/digest/i);
    } finally {
      await mock.close();
    }
  });

  it("rejects prerelease flag mismatch on the GitHub Release", async () => {
    const fixture = createSignedReleaseFixture({ tag: "desktop-v0.16.36" });
    const mock = await startMockGitHubApi({
      tag: fixture.tag,
      draft: false,
      prerelease: true,
      latestTag: "desktop-v0.16.35",
      files: fixture.files,
    });
    try {
      await expect(
        verifyPublishedRelease({
          repo: "simplexai-labs/linger",
          tag: fixture.tag,
          apiBaseUrl: mock.apiBaseUrl,
          updateManifestPath: fixture.updateManifestPath,
        }),
      ).rejects.toThrow(/prerelease/i);
    } finally {
      await mock.close();
    }
  });

  it("strips Authorization and GitHub API version headers on cross-origin redirect and never re-attaches them on bounce-back", async () => {
    const fixture = createSignedReleaseFixture({ tag: "desktop-v0.16.36" });
    const cdnHeaders: Array<{
      authorization: string | undefined;
      apiVersion: string | undefined;
    }> = [];
    const apiHeaders: Array<{
      path: string;
      authorization: string | undefined;
      apiVersion: string | undefined;
    }> = [];
    let bouncedToApiCount = 0;

    const apiServer = createServer((req, res) => {
      const url = new URL(req.url ?? "/", "http://127.0.0.1");
      apiHeaders.push({
        path: url.pathname,
        authorization: req.headers.authorization,
        apiVersion: req.headers["x-github-api-version"] as string | undefined,
      });
      const apiBase = `http://127.0.0.1:${(apiServer.address() as AddressInfo).port}`;
      const entries = [...fixture.files.entries()];
      if (
        url.pathname ===
          "/repos/simplexai-labs/linger/releases/tags/desktop-v0.16.36" ||
        url.pathname === "/repos/simplexai-labs/linger/releases/latest"
      ) {
        res.writeHead(200, { "content-type": "application/json" });
        res.end(
          JSON.stringify({
            id: 1,
            tag_name: fixture.tag,
            draft: false,
            prerelease: false,
            assets: entries.map(([name, data], index) => ({
              id: index + 1,
              name,
              size: data.length,
              digest: `sha256:${sha256Hex(data)}`,
              url: `${apiBase}/assets/${index + 1}`,
            })),
          }),
        );
        return;
      }
      const match = /^\/assets\/(\d+)$/.exec(url.pathname);
      if (match) {
        const entry = entries[Number(match[1]) - 1];
        if (entry) {
          res.writeHead(302, {
            location: `http://127.0.0.1:${cdnPort}/cdn/${encodeURIComponent(entry[0])}`,
          });
          res.end();
          return;
        }
      }
      const bounceMatch = /^\/bounced\/(.+)$/.exec(url.pathname);
      if (bounceMatch) {
        bouncedToApiCount += 1;
        const name = decodeURIComponent(bounceMatch[1]);
        const data = fixture.files.get(name);
        if (data) {
          res.writeHead(200, { "content-type": "application/octet-stream" });
          res.end(data);
          return;
        }
      }
      res.writeHead(404);
      res.end();
    });
    await new Promise<void>((resolve) =>
      apiServer.listen(0, "127.0.0.1", () => resolve()),
    );
    const apiPort = (apiServer.address() as AddressInfo).port;

    const cdnServer = createServer((req, res) => {
      cdnHeaders.push({
        authorization: req.headers.authorization,
        apiVersion: req.headers["x-github-api-version"] as string | undefined,
      });
      const name = decodeURIComponent((req.url ?? "/").replace(/^\/cdn\//, ""));
      if (name === "SHA256SUMS.txt") {
        // Redirect back to apiOrigin to verify leftApiOrigin latch prevents re-attaching credentials.
        res.writeHead(302, {
          location: `http://127.0.0.1:${apiPort}/bounced/${encodeURIComponent(name)}`,
        });
        res.end();
        return;
      }
      const data = fixture.files.get(name);
      if (!data) {
        res.writeHead(404);
        res.end();
        return;
      }
      res.writeHead(200, { "content-type": "application/octet-stream" });
      res.end(data);
    });
    await new Promise<void>((resolve) =>
      cdnServer.listen(0, "127.0.0.1", () => resolve()),
    );
    const cdnPort = (cdnServer.address() as AddressInfo).port;

    try {
      const result = await verifyPublishedRelease({
        repo: "simplexai-labs/linger",
        tag: fixture.tag,
        token: "secret-test-token",
        apiBaseUrl: `http://127.0.0.1:${apiPort}`,
        updateManifestPath: fixture.updateManifestPath,
      });
      expect(result.ok).toBe(true);
      const initialApiCalls = apiHeaders.filter(
        (h) => !h.path.startsWith("/bounced/"),
      );
      const bouncedApiCalls = apiHeaders.filter((h) =>
        h.path.startsWith("/bounced/"),
      );
      expect(initialApiCalls.length).toBeGreaterThan(0);
      expect(
        initialApiCalls.every(
          (h) =>
            h.authorization === "Bearer secret-test-token" &&
            h.apiVersion === "2022-11-28",
        ),
      ).toBe(true);
      expect(cdnHeaders.length).toBe(8);
      expect(
        cdnHeaders.every(
          (h) => h.authorization === undefined && h.apiVersion === undefined,
        ),
      ).toBe(true);
      expect(bouncedToApiCount).toBe(1);
      expect(bouncedApiCalls).toHaveLength(1);
      expect(bouncedApiCalls[0]?.authorization).toBeUndefined();
      expect(bouncedApiCalls[0]?.apiVersion).toBeUndefined();
    } finally {
      await new Promise<void>((resolve, reject) =>
        apiServer.close((e) => (e ? reject(e) : resolve())),
      );
      await new Promise<void>((resolve, reject) =>
        cdnServer.close((e) => (e ? reject(e) : resolve())),
      );
    }
  });

  it("rejects mismatched GitHub API digest on SHA256SUMS.txt itself", async () => {
    const fixture = createSignedReleaseFixture({ tag: "desktop-v0.16.36" });
    const mock = await startMockGitHubApi({
      tag: fixture.tag,
      draft: false,
      prerelease: false,
      latestTag: fixture.tag,
      files: fixture.files,
      digestOverrides: { "SHA256SUMS.txt": `sha256:${"0".repeat(64)}` },
    });
    try {
      await expect(
        verifyPublishedRelease({
          repo: "simplexai-labs/linger",
          tag: fixture.tag,
          apiBaseUrl: mock.apiBaseUrl,
          updateManifestPath: fixture.updateManifestPath,
        }),
      ).rejects.toThrow(/SHA256SUMS\.txt.*disagrees|digest/i);
    } finally {
      await mock.close();
    }
  });

  it("times out stalled GitHub API requests promptly", async () => {
    const fixture = createSignedReleaseFixture({ tag: "desktop-v0.16.36" });
    const sockets = new Set<import("node:net").Socket>();
    const stalledServer = createServer((_req, _res) => {
      // Intentionally hang without responding to prove per-request timeout.
    });
    stalledServer.on("connection", (socket) => {
      sockets.add(socket);
      socket.on("close", () => sockets.delete(socket));
    });
    await new Promise<void>((resolve) =>
      stalledServer.listen(0, "127.0.0.1", () => resolve()),
    );
    const port = (stalledServer.address() as AddressInfo).port;
    try {
      await expect(
        verifyPublishedRelease({
          repo: "simplexai-labs/linger",
          tag: fixture.tag,
          apiBaseUrl: `http://127.0.0.1:${port}`,
          updateManifestPath: fixture.updateManifestPath,
          requestTimeoutMs: 75,
        }),
      ).rejects.toThrow(/timed out|timeout/i);
    } finally {
      for (const socket of sockets) socket.destroy();
      await new Promise<void>((resolve, reject) =>
        stalledServer.close((e) => (e ? reject(e) : resolve())),
      );
    }
  });
});

describe("verify-desktop-release CLI", () => {
  it("runs cleanly on a valid local directory and exits non-zero on failure", () => {
    const fixture = createSignedReleaseFixture({ tag: "desktop-v0.16.36" });
    const output = execFileSync(
      process.execPath,
      [
        verifierScript,
        "--dir",
        fixture.dir,
        "--tag",
        fixture.tag,
        "--update-manifest",
        fixture.updateManifestPath,
        "--json",
      ],
      { encoding: "utf8" },
    );
    const parsed = JSON.parse(output) as { ok: boolean; version: string };
    expect(parsed.ok).toBe(true);
    expect(parsed.version).toBe("0.16.36");

    writeFileSync(
      path.join(fixture.dir, `Linger-${fixture.version}-linux-x64.tar.gz`),
      "tampered",
    );
    expect(() =>
      execFileSync(
        process.execPath,
        [
          verifierScript,
          "--dir",
          fixture.dir,
          "--tag",
          fixture.tag,
          "--update-manifest",
          fixture.updateManifestPath,
        ],
        { encoding: "utf8", stdio: "pipe" },
      ),
    ).toThrow();
  });
});

describe("desktop-release.yml supply-chain and signing workflow contract", () => {
  const workflowPath = path.join(
    repoRoot,
    ".github/workflows/desktop-release.yml",
  );
  const desktopBuildActionPath = path.join(
    repoRoot,
    ".github/actions/desktop-build/action.yml",
  );
  const docsPath = path.join(repoRoot, "docs/desktop-release.md");

  it("pins every external GitHub Action in desktop-release.yml and desktop-build/action.yml to a 40-char commit SHA with version comment", () => {
    const filesToAudit = [
      {
        label: ".github/workflows/desktop-release.yml",
        file: workflowPath,
        minExternal: 1,
      },
      {
        label: ".github/actions/desktop-build/action.yml",
        file: desktopBuildActionPath,
        minExternal: 17,
      },
    ];

    for (const { label, file, minExternal } of filesToAudit) {
      const raw = readFileSync(file, "utf8");
      const usesLines = raw
        .split("\n")
        .map((line, index) => ({ line: line.trim(), number: index + 1 }))
        .filter(({ line }) => /^-?\s*uses:\s*/.test(line));

      let externalCount = 0;
      for (const { line, number } of usesLines) {
        const match = /uses:\s*([^\s#]+)(?:\s+#\s*(.+))?$/.exec(line);
        expect(match, `${label}:${number}: ${line}`).not.toBeNull();
        const target = match![1];
        if (target.startsWith("./")) continue;
        externalCount += 1;
        expect(
          target,
          `${label}:${number}: external action must be pinned to 40-char SHA`,
        ).toMatch(
          /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+(?:\/[A-Za-z0-9_.-]+)*@[0-9a-f]{40}$/,
        );
        expect(
          match![2] ?? "",
          `${label}:${number}: pinned action must carry version comment`,
        ).toMatch(/^v\d+\.\d+\.\d+/);
      }
      expect(
        externalCount,
        `${label} external action count`,
      ).toBeGreaterThanOrEqual(minExternal);
    }
  });

  it("scopes id-token: write and attestations: write strictly to the release job and runs actions/attest-build-provenance", () => {
    const raw = readFileSync(workflowPath, "utf8");
    const workflow = parseYaml(raw) as {
      on?: Record<string, unknown>;
      permissions?: Record<string, string>;
      jobs: Record<
        string,
        {
          if?: string;
          needs?: string[] | string;
          permissions?: Record<string, string>;
          steps?: Array<{
            name?: string;
            uses?: string;
            run?: string;
            env?: Record<string, string>;
            with?: Record<string, unknown>;
          }>;
        }
      >;
    };

    expect(workflow.permissions).toEqual({ contents: "read" });
    expect(workflow.jobs.release?.permissions).toEqual({
      contents: "write",
      "id-token": "write",
      attestations: "write",
    });

    for (const [jobName, job] of Object.entries(workflow.jobs)) {
      if (jobName === "release") continue;
      expect(job.permissions?.["id-token"]).toBeUndefined();
      expect(job.permissions?.attestations).toBeUndefined();
    }

    const attestSteps = (workflow.jobs.release?.steps ?? []).filter((step) =>
      step.uses?.startsWith("actions/attest-build-provenance@"),
    );
    expect(attestSteps).toHaveLength(1);
    const attestStep = attestSteps[0]!;
    expect(attestStep.uses).toMatch(
      /^actions\/attest-build-provenance@[0-9a-f]{40}$/,
    );
    const subjectPath = String(attestStep.with?.["subject-path"] ?? "");
    expect(subjectPath).toContain(
      "release/Linger-${{ needs.prepare.outputs.version }}-*",
    );
    expect(subjectPath).toContain("release/SHA256SUMS.txt");
    expect(subjectPath).toContain("release/manifest.json*");
    // Must attest both stable and -rc prereleases (no !prerelease gate on step).
    expect((attestStep as { if?: string }).if).toBeUndefined();
  });

  it("verifies uploaded stable drafts under release contents:write and scopes contents:read verify-published strictly to published releases", () => {
    const raw = readFileSync(workflowPath, "utf8");
    const workflow = parseYaml(raw) as {
      on?: {
        release?: { types?: string[] };
      };
      jobs: Record<
        string,
        {
          if?: string;
          needs?: string[] | string;
          permissions?: Record<string, string>;
          steps?: Array<{
            name?: string;
            if?: string;
            run?: string;
            env?: Record<string, string>;
          }>;
        }
      >;
    };

    expect(workflow.on?.release?.types).toContain("published");
    expect(workflow.jobs.prepare?.if).toContain(
      "github.event_name != 'release'",
    );
    expect(workflow.jobs.prepare?.if).toContain("-v2test");
    expect(workflow.jobs["v2-signed-test-pack"]).toBeDefined();

    const releaseSteps = workflow.jobs.release?.steps ?? [];
    const githubReleaseIndex = releaseSteps.findIndex((step) =>
      (step.run ?? "").includes("desktop-release.sh github-release"),
    );
    const draftVerifyIndex = releaseSteps.findIndex(
      (step) =>
        (step.run ?? "").includes("scripts/verify-desktop-release.mjs") &&
        (step.run ?? "").includes("--allow-draft"),
    );
    expect(githubReleaseIndex).toBeGreaterThan(-1);
    expect(draftVerifyIndex).toBeGreaterThan(githubReleaseIndex);
    expect(releaseSteps[draftVerifyIndex]?.if).toContain(
      "needs.prepare.outputs.prerelease != 'true'",
    );

    const verifyJob = workflow.jobs["verify-published"];
    expect(verifyJob).toBeDefined();
    expect(verifyJob?.permissions).toEqual({ contents: "read" });
    expect(verifyJob?.needs).toEqual(["prepare", "release"]);
    expect(verifyJob?.if).toContain("github.event_name == 'release'");
    expect(verifyJob?.if).toContain("desktop-v");
    expect(verifyJob?.if).toContain("shell-v");
    expect(verifyJob?.if).toContain(
      "needs.prepare.outputs.prerelease == 'true'",
    );
    expect(verifyJob?.if).toContain("needs.release.result == 'success'");

    const verifyRuns = (verifyJob?.steps ?? [])
      .map((step) => step.run ?? "")
      .join("\n");
    expect(verifyRuns).toContain("scripts/verify-desktop-release.mjs");
    expect(verifyRuns).not.toContain("--allow-draft");
  });

  it("wires strict signing preflight in prepare and Windows signing requirement in build-win32", () => {
    const raw = readFileSync(workflowPath, "utf8");
    const workflow = parseYaml(raw) as {
      jobs: Record<
        string,
        {
          steps?: Array<{
            run?: string;
            env?: Record<string, string>;
            with?: Record<string, unknown>;
          }>;
        }
      >;
    };

    const prepareStep = (workflow.jobs.prepare?.steps ?? []).find((step) =>
      (step.run ?? "").includes("desktop-release.sh"),
    );
    expect(prepareStep).toBeDefined();
    expect(prepareStep?.run).toContain("check-signing");
    expect(prepareStep?.env?.HAS_MACOS_DEVELOPER_ID_P12).toContain(
      "MACOS_DEVELOPER_ID_P12_BASE64",
    );
    expect(prepareStep?.env?.HAS_MACOS_DEVELOPER_ID_PASSWORD).toContain(
      "MACOS_DEVELOPER_ID_PASSWORD",
    );
    expect(prepareStep?.env?.HAS_WINDOWS_SIGNING_P12).toContain(
      "WINDOWS_SIGNING_P12_BASE64",
    );
    expect(prepareStep?.env?.HAS_WINDOWS_SIGNING_PASSWORD).toContain(
      "WINDOWS_SIGNING_PASSWORD",
    );
    expect(prepareStep?.env?.REQUIRE_SIGNED_STABLE_RELEASE).toContain(
      "REQUIRE_SIGNED_STABLE_RELEASE",
    );

    const winBuildStep = (workflow.jobs["build-win32"]?.steps ?? []).find(
      (step) => step.with && "require-windows-signing" in step.with,
    );
    expect(winBuildStep).toBeDefined();
  });

  it("documents gh attestation verify, cross-repo provenance target, verify-desktop-release.mjs, and REQUIRE_SIGNED_STABLE_RELEASE", () => {
    const docs = readFileSync(docsPath, "utf8");
    expect(docs).toContain(
      "gh attestation verify <asset> --repo simplexai-labs/linger",
    );
    expect(docs).toContain("scripts/verify-desktop-release.mjs");
    expect(docs).toContain("REQUIRE_SIGNED_STABLE_RELEASE");
    expect(docs).toMatch(/RELEASE_REPO[\s\S]*github\.repository/);
  });
});
