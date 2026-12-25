import {
  mkdirSync,
  mkdtempSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";

import { afterEach, describe, expect, it } from "vitest";

import { parsePersistedStagedUpdate } from "./staged-update-store.js";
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
});
