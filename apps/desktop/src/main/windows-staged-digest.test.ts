import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";

import { afterEach, describe, expect, it, vi } from "vitest";

import {
  STAGED_METADATA_FILE,
  isValidStagedPrefix,
  parsePersistedStagedUpdate,
  restorePersistedStagedUpdate,
} from "./staged-update-store.js";
import { stubModule, testHost } from "./test-support.js";
import { UpdaterModule } from "./updater.js";
import {
  computeWindowsFileSha256,
  computeWindowsStagedCriticalSha256,
  computeWindowsStagedDigests,
  computeWindowsStagedTreeSha256,
} from "./windows-staged-digest.js";

describe("windows-staged-digest", () => {
  const dirs: string[] = [];
  const makeTempDir = (): string => {
    const dir = mkdtempSync(path.join(os.tmpdir(), "linger-win-tree-"));
    dirs.push(dir);
    return dir;
  };
  afterEach(() => {
    for (const dir of dirs.splice(0)) {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it("produces deterministic digests and detects content edits or added files", async () => {
    const dirA = makeTempDir();
    const dirB = makeTempDir();
    for (const dir of [dirA, dirB]) {
      mkdirSync(path.join(dir, "resources", "computer"), { recursive: true });
      writeFileSync(path.join(dir, "Linger.exe"), "MZ-linger-payload");
      writeFileSync(
        path.join(dir, "resources", "computer", "linger-computer-daemon.exe"),
        "MZ-daemon-payload",
      );
      writeFileSync(path.join(dir, "resources", "a&b.txt"), "amp");
    }

    const digestA = await computeWindowsStagedTreeSha256(dirA);
    const digestB = await computeWindowsStagedTreeSha256(dirB);
    // Must match Go winupdate.ComputeStagedTreeSHA256 byte-for-byte.
    expect(digestA).toBe(
      "85fd1bb2dd304c9129fbb9cf7eaa61f8bc7ce2b9fd001d5ea4d7fed6ebfefcce",
    );
    expect(digestA).toBe(digestB);

    // Modifying a binary in place changes the tree digest.
    writeFileSync(path.join(dirA, "Linger.exe"), "MZ-tampered-payload");
    expect(await computeWindowsStagedTreeSha256(dirA)).not.toBe(digestB);

    // Adding an extra file inside resources changes the tree digest.
    writeFileSync(path.join(dirB, "resources", "extra.dll"), "injected");
    expect(await computeWindowsStagedTreeSha256(dirB)).not.toBe(digestB);
  });

  it("fails closed when the staged directory or root contains a symbolic link", async () => {
    const dir = makeTempDir();
    const external = makeTempDir();
    writeFileSync(path.join(external, "evil.exe"), "evil");
    writeFileSync(path.join(dir, "Linger.exe"), "ok");
    symlinkSync(path.join(external, "evil.exe"), path.join(dir, "linked.exe"));

    await expect(computeWindowsStagedTreeSha256(dir)).rejects.toThrow(
      /symbolic link/i,
    );

    const rootLink = path.join(makeTempDir(), "link-root");
    symlinkSync(external, rootLink);
    await expect(computeWindowsStagedTreeSha256(rootLink)).rejects.toThrow(
      /not a real directory/i,
    );
  });

  it("matches across serial and bounded-concurrency workers and aligns critical preflight with single-pass digests", async () => {
    const dir = makeTempDir();
    mkdirSync(path.join(dir, "resources", "computer"), { recursive: true });
    mkdirSync(path.join(dir, "resources", "launcher"), { recursive: true });
    mkdirSync(path.join(dir, "resources", "app", "dist", "main"), {
      recursive: true,
    });
    writeFileSync(path.join(dir, "Linger.exe"), "MZ-electron-shell");
    writeFileSync(
      path.join(dir, "resources", "computer", "linger-computer-daemon.exe"),
      "MZ-daemon-helper",
    );
    writeFileSync(
      path.join(dir, "resources", "launcher", "Linger.exe"),
      "MZ-thin-launcher",
    );
    writeFileSync(
      path.join(dir, "resources", "app", "package.json"),
      '{"main":"dist/main/index.mjs"}',
    );
    writeFileSync(
      path.join(dir, "resources", "app", "dist", "main", "index.mjs"),
      "console.log('main');",
    );
    for (let d = 0; d < 6; d++) {
      const sub = path.join(dir, "resources", "runtime", `pkg-${d}`);
      mkdirSync(sub, { recursive: true });
      for (let f = 0; f < 10; f++) {
        writeFileSync(
          path.join(sub, `mod-${f}.js`),
          `export const v = "${d}-${f}-${"x".repeat(f * 256)}";`,
        );
      }
    }

    const serial = await computeWindowsStagedTreeSha256(dir, {
      concurrency: 1,
    });
    const parallel = await computeWindowsStagedTreeSha256(dir, {
      concurrency: 16,
    });
    const digests = await computeWindowsStagedDigests(dir, { concurrency: 16 });
    expect(parallel).toBe(serial);
    expect(digests.treeSha256).toBe(serial);
    expect(digests.fileCount).toBe(65);
    expect(digests.helperSha256).toBe(
      await computeWindowsFileSha256(
        path.join(dir, "resources", "computer", "linger-computer-daemon.exe"),
      ),
    );
    expect(await computeWindowsStagedCriticalSha256(dir)).toBe(
      digests.criticalSha256,
    );

    // Non-critical runtime edit changes full treeSha256 (caught by Go helper)
    // while leaving fast criticalSha256 unchanged.
    writeFileSync(
      path.join(dir, "resources", "runtime", "pkg-0", "mod-0.js"),
      "tampered-runtime",
    );
    expect(await computeWindowsStagedCriticalSha256(dir)).toBe(
      digests.criticalSha256,
    );
    expect(await computeWindowsStagedTreeSha256(dir)).not.toBe(
      digests.treeSha256,
    );

    // Editing or removing a critical boot binary immediately changes criticalSha256.
    writeFileSync(
      path.join(dir, "resources", "launcher", "Linger.exe"),
      "tampered-launcher",
    );
    expect(await computeWindowsStagedCriticalSha256(dir)).not.toBe(
      digests.criticalSha256,
    );

    // Replacing a critical parent dir with a symlink fails closed.
    const outside = makeTempDir();
    writeFileSync(path.join(outside, "Linger.exe"), "outside-launcher");
    rmSync(path.join(dir, "resources", "launcher"), {
      recursive: true,
      force: true,
    });
    symlinkSync(outside, path.join(dir, "resources", "launcher"), "dir");
    await expect(computeWindowsStagedCriticalSha256(dir)).rejects.toThrow(
      /invalid directory/i,
    );
  });

  it("validates persisted staged digest fields in parsePersistedStagedUpdate", () => {
    const programs = makeTempDir();
    const installDir = path.join(programs, "Linger");
    const stagedPath = path.join(programs, ".Linger-update-0.17.0", "Linger");
    const downloadDirectory = path.join(makeTempDir(), "updates");
    const sha = (ch: string) => ch.repeat(64);
    const baseRecord = {
      schema: 1,
      mode: "windows-archive",
      version: "0.17.0",
      path: stagedPath,
      installDir,
      pkg: {
        file: "Linger-0.17.0-windows-x64.zip",
        sha256: sha("a"),
        size: 123,
      },
    };
    const parse = (extra: Record<string, unknown>) =>
      parsePersistedStagedUpdate({
        raw: { ...baseRecord, ...extra },
        currentVersion: "0.16.0",
        platform: "win32",
        downloadDirectory,
        install: { kind: "windows-setup", installDir },
      });

    // Accepts full two-layer digests and legacy treeSha256-only records.
    expect(
      parse({
        treeSha256: sha("b"),
        criticalSha256: sha("c"),
        helperSha256: sha("d"),
      }),
    ).toMatchObject({
      treeSha256: sha("b"),
      criticalSha256: sha("c"),
      helperSha256: sha("d"),
    });
    expect(parse({ treeSha256: sha("b") })).toMatchObject({
      treeSha256: sha("b"),
    });

    // Rejects malformed digest strings or partial digests without treeSha256.
    expect(parse({ treeSha256: "not-hex" })).toBeUndefined();
    expect(
      parse({ treeSha256: sha("b"), helperSha256: "1234" }),
    ).toBeUndefined();
    expect(parse({ criticalSha256: sha("c") })).toBeUndefined();
    expect(parse({ helperSha256: sha("d") })).toBeUndefined();
  });

  it("threads flavor-specific stagedPrefix through persisted staged-update restore and UpdaterModule startup", async () => {
    const sha = (ch: string) => ch.repeat(64);
    const root = makeTempDir();
    const programsDir = path.join(root, "Programs");
    const installDir = path.join(programsDir, "Linger Canary");
    const versionDir = path.join(installDir, "app-0.2.10-canary.1");
    const downloadDirectory = path.join(root, "updates");
    const canaryPrefix = ".Linger-canary-update-";
    const canaryWrapper = path.join(
      programsDir,
      `${canaryPrefix}0.2.10-canary.2`,
    );
    const canaryStagedApp = path.join(canaryWrapper, "Linger");
    mkdirSync(versionDir, { recursive: true });
    mkdirSync(path.join(canaryStagedApp, "resources", "app"), {
      recursive: true,
    });
    mkdirSync(path.join(canaryStagedApp, "resources", "computer"), {
      recursive: true,
    });
    mkdirSync(path.join(canaryStagedApp, "resources", "launcher"), {
      recursive: true,
    });
    mkdirSync(downloadDirectory, { recursive: true });
    writeFileSync(path.join(canaryStagedApp, "Linger.exe"), "electron");
    writeFileSync(
      path.join(canaryStagedApp, "resources", "launcher", "Linger.exe"),
      "thin-launcher",
    );
    writeFileSync(
      path.join(canaryStagedApp, "resources", "app", "package.json"),
      "{}",
    );
    writeFileSync(
      path.join(
        canaryStagedApp,
        "resources",
        "computer",
        "linger-computer-daemon.exe",
      ),
      "daemon",
    );

    const canaryRecord = {
      schema: 1,
      mode: "windows-archive",
      version: "0.2.10-canary.2",
      path: canaryStagedApp,
      installDir,
      pkg: {
        file: "Linger-Canary-0.2.10-canary.2-windows-x64-portable.zip",
        sha256: sha("a"),
        size: 1024,
      },
    };

    // Default stable prefix rejects Canary wrapper; explicit Canary prefix accepts it.
    expect(
      parsePersistedStagedUpdate({
        raw: canaryRecord,
        currentVersion: "0.2.10-canary.1",
        platform: "win32",
        downloadDirectory,
        install: { kind: "windows-setup", installDir },
      }),
    ).toBeUndefined();
    expect(
      parsePersistedStagedUpdate({
        raw: canaryRecord,
        currentVersion: "0.2.10-canary.1",
        platform: "win32",
        downloadDirectory,
        install: { kind: "windows-setup", installDir },
        stagedPrefix: canaryPrefix,
      }),
    ).toMatchObject({
      mode: "windows-archive",
      version: "0.2.10-canary.2",
      path: path.resolve(canaryStagedApp),
    });

    // Rejects path-traversal / unsafe prefixes and out-of-parent wrappers.
    for (const badPrefix of [
      "",
      "Linger-update-",
      ".Linger-update",
      "../evil-",
      ".a/b-",
      ".a\\b-",
      "..-",
    ]) {
      expect(isValidStagedPrefix(badPrefix), badPrefix).toBe(false);
      expect(
        parsePersistedStagedUpdate({
          raw: canaryRecord,
          currentVersion: "0.2.10-canary.1",
          platform: "win32",
          downloadDirectory,
          install: { kind: "windows-setup", installDir },
          stagedPrefix: badPrefix,
        }),
        badPrefix,
      ).toBeUndefined();
    }
    expect(
      parsePersistedStagedUpdate({
        raw: {
          ...canaryRecord,
          path: path.join(root, `${canaryPrefix}0.2.10-canary.2`, "Linger"),
        },
        currentVersion: "0.2.10-canary.1",
        platform: "win32",
        downloadDirectory,
        install: { kind: "windows-setup", installDir },
        stagedPrefix: canaryPrefix,
      }),
    ).toBeUndefined();

    // End-to-end restorePersistedStagedUpdate + UpdaterModule startup preserves
    // staged-update.json and transitions directly to `ready` across restarts.
    const metaPath = path.join(downloadDirectory, STAGED_METADATA_FILE);
    writeFileSync(metaPath, JSON.stringify(canaryRecord));
    const restored = await restorePersistedStagedUpdate({
      currentVersion: "0.2.10-canary.1",
      downloadDirectory,
      platform: "win32",
      install: { kind: "windows-setup", installDir },
      stagedPrefix: canaryPrefix,
    });
    expect(restored).toMatchObject({
      mode: "windows-archive",
      version: "0.2.10-canary.2",
    });
    expect(existsSync(metaPath)).toBe(true);

    // Invalid stagedPrefix fails closed in UpdaterModule constructor.
    expect(
      () =>
        new UpdaterModule({
          version: "0.2.10-canary.1",
          platform: "win32",
          arch: "x64",
          install: {
            kind: "windows-setup",
            installDir,
            versionDir,
            layout: "versioned",
          },
          downloadDirectory,
          logDirectory: path.join(root, "logs"),
          stagedPrefix: "../escape-",
          restart: async () => {},
          quit: async () => {},
          openExternal: async () => {},
        }),
    ).toThrow(RangeError);

    const staleSibling = path.join(
      programsDir,
      `${canaryPrefix}0.2.10-canary.0`,
    );
    mkdirSync(staleSibling, { recursive: true });
    writeFileSync(path.join(staleSibling, "stale.txt"), "old");

    const updater = new UpdaterModule({
      version: "0.2.10-canary.1",
      platform: "win32",
      arch: "x64",
      install: {
        kind: "windows-setup",
        installDir,
        versionDir,
        layout: "versioned",
      },
      downloadDirectory,
      logDirectory: path.join(root, "logs"),
      stagedPrefix: canaryPrefix,
      restart: async () => {},
      quit: async () => {},
      openExternal: async () => {},
      checkDelayMs: 60 * 60_000,
      cleanupDelayMs: 0,
    });
    const host = testHost([
      stubModule("Config"),
      stubModule("ComputerDaemon"),
      updater,
    ]);
    await host.start();
    try {
      expect(updater.state()).toEqual({
        kind: "ready",
        version: "0.2.10-canary.2",
      });
      await vi.waitFor(() => {
        expect(existsSync(staleSibling)).toBe(false);
      });
      expect(existsSync(metaPath)).toBe(true);
      expect(existsSync(canaryStagedApp)).toBe(true);
    } finally {
      await host.stop("quit");
    }
  });
});
