import {
  chmod,
  mkdir,
  mkdtemp,
  realpath,
  rm,
  writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { afterEach, describe, expect, it } from "vitest";
import {
  resolveDaemonExecutable,
  resolveSourceDaemonExecutable,
} from "./daemon-executable.js";

const roots: string[] = [];

afterEach(async () => {
  await Promise.all(
    roots.splice(0).map((root) => rm(root, { recursive: true, force: true })),
  );
});

async function writeFakeBinary(filePath: string): Promise<void> {
  await mkdir(path.dirname(filePath), { recursive: true });
  await writeFile(filePath, "#!/bin/sh\n");
  if (process.platform !== "win32") {
    await chmod(filePath, 0o755);
  }
}

describe("daemon-executable packaged Electron resolution", () => {
  it("resolves resources/computer/linger-computer-daemon.exe beside execPath on win32 before PATH", async () => {
    const dir = await mkdtemp(path.join(tmpdir(), "daemon-exe-win-"));
    roots.push(dir);
    const appDir = path.join(dir, "Linger");
    const execPath = path.join(appDir, "Linger.exe");
    const bundledDaemon = path.join(
      appDir,
      "resources",
      "computer",
      "linger-computer-daemon.exe",
    );
    const pathDir = path.join(dir, "path-bin");
    const pathDaemon = path.join(pathDir, "linger-computer-daemon.exe");
    const envDaemon = path.join(dir, "env", "linger-computer-daemon.exe");
    await Promise.all([
      writeFakeBinary(execPath),
      writeFakeBinary(bundledDaemon),
      writeFakeBinary(pathDaemon),
      writeFakeBinary(envDaemon),
    ]);

    const [expectedBundled, expectedEnv] = await Promise.all([
      realpath(bundledDaemon),
      realpath(envDaemon),
    ]);

    // Bundled daemon beside Linger.exe beats PATH even without ELECTRON_RUN_AS_NODE.
    expect(
      resolveDaemonExecutable({ PATH: pathDir }, undefined, "win32", execPath),
    ).toBe(expectedBundled);

    // Also works when invoked by NSIS/Desktop with ELECTRON_RUN_AS_NODE=1.
    expect(
      resolveDaemonExecutable(
        { ELECTRON_RUN_AS_NODE: "1", PATH: pathDir },
        undefined,
        "win32",
        execPath,
      ),
    ).toBe(expectedBundled);

    // Explicit LINGER_COMPUTER_DAEMON still wins over bundled resources.
    expect(
      resolveDaemonExecutable(
        {
          ELECTRON_RUN_AS_NODE: "1",
          LINGER_COMPUTER_DAEMON: envDaemon,
          PATH: pathDir,
        },
        undefined,
        "win32",
        execPath,
      ),
    ).toBe(expectedEnv);
  });

  it.skipIf(process.platform === "win32")(
    "resolves packaged Electron daemon beside execPath when ELECTRON_RUN_AS_NODE=1 on POSIX",
    async () => {
      const dir = await mkdtemp(path.join(tmpdir(), "daemon-exe-posix-"));
      roots.push(dir);
      const appDir = path.join(dir, "app");
      const execPath = path.join(appDir, "linger");
      const bundledDaemon = path.join(
        appDir,
        "resources",
        "computer",
        "linger-computer-daemon",
      );
      const pathDir = path.join(dir, "path-bin");
      const pathDaemon = path.join(pathDir, "linger-computer-daemon");
      await Promise.all([
        writeFakeBinary(execPath),
        writeFakeBinary(bundledDaemon),
        writeFakeBinary(pathDaemon),
      ]);

      const [expectedBundled, expectedPath] = await Promise.all([
        realpath(bundledDaemon),
        realpath(pathDaemon),
      ]);

      expect(
        resolveDaemonExecutable(
          { ELECTRON_RUN_AS_NODE: "1", PATH: pathDir },
          undefined,
          "linux",
          execPath,
        ),
      ).toBe(expectedBundled);

      // Without ELECTRON_RUN_AS_NODE on POSIX, PATH is used.
      expect(
        resolveDaemonExecutable(
          { PATH: pathDir },
          undefined,
          "linux",
          execPath,
        ),
      ).toBe(expectedPath);
    },
  );

  it("resolveSourceDaemonExecutable falls back to packaged Electron daemon when instance.computerExecutable is stale", async () => {
    const dir = await mkdtemp(path.join(tmpdir(), "daemon-source-win-"));
    roots.push(dir);
    const instanceRoot = path.join(dir, "instance");
    const appDir = path.join(dir, "Linger");
    const execPath = path.join(appDir, "Linger.exe");
    const bundledDaemon = path.join(
      appDir,
      "resources",
      "computer",
      "linger-computer-daemon.exe",
    );
    await Promise.all([
      mkdir(instanceRoot, { recursive: true }),
      writeFakeBinary(execPath),
      writeFakeBinary(bundledDaemon),
    ]);

    const resolved = resolveSourceDaemonExecutable(
      {
        root: instanceRoot,
        computerExecutable: path.join(dir, "missing", "linger-computer.exe"),
      },
      { ELECTRON_RUN_AS_NODE: "1", PATH: "" },
      "win32",
      execPath,
    );
    expect(resolved).toBe(await realpath(bundledDaemon));
  });
});
