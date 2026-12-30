import { spawn, type ChildProcess } from "node:child_process";
import { existsSync } from "node:fs";

import { windowsTreeTermination } from "@linger/local-installation/process";

import type { Logger } from "../log.js";
import type { ResolvedSkydiveBundlePaths } from "./bundle-paths.js";
import {
  forwardSkydiveChildLogLine,
  type SkydiveHostIpcClient,
} from "./ipc-client.js";

const SHUTDOWN_GRACE_MS = 1_200;
const FORCE_KILL_GRACE_MS = 3_000;

export function spawnSkydiveChild(options: {
  readonly paths: ResolvedSkydiveBundlePaths;
  readonly nodeExecPath?: string;
  readonly electronExecPath?: string;
  readonly hostAppPath?: string;
  readonly skipCompanionLaunch?: boolean;
  readonly log: Logger | undefined;
  readonly onExit: (
    child: ChildProcess,
    code: number | null,
    signal: NodeJS.Signals | null,
  ) => void;
}): ChildProcess {
  const args = [
    options.paths.runtimeEntry,
    "serve",
    "--provision-stdin",
    "--host-ipc",
  ];
  if (!options.skipCompanionLaunch) {
    if (options.paths.macAppPath && existsSync(options.paths.macAppPath)) {
      args.push("--launch", options.paths.macAppPath);
    } else if (
      options.paths.winHelperPath &&
      existsSync(options.paths.winHelperPath)
    ) {
      args.push("--launch-win", options.paths.winHelperPath);
    }
  }

  // The packaged Node binary can load native voice modules on signed macOS builds.
  const node =
    !options.electronExecPath &&
    options.nodeExecPath &&
    existsSync(options.nodeExecPath)
      ? options.nodeExecPath
      : undefined;
  const env: NodeJS.ProcessEnv = {
    ...process.env,
    SKYDIVE_SETTINGS_ENABLED: "1",
    SKYDIVE_HOST_APP_PATH: options.hostAppPath,
  };
  for (const key of Object.keys(env)) {
    if (key.toUpperCase() === "ELECTRON_RUN_AS_NODE") delete env[key];
  }
  if (!node) env.ELECTRON_RUN_AS_NODE = "1";
  const child = spawn(
    node ?? options.electronExecPath ?? process.execPath,
    args,
    {
      stdio: ["pipe", "pipe", "pipe"],
      windowsHide: true,
      env,
    },
  );

  child.stderr?.setEncoding("utf8");
  let stderrBuf = "";
  child.stderr?.on("data", (chunk: string) => {
    stderrBuf += chunk;
    while (true) {
      const nl = stderrBuf.indexOf("\n");
      if (nl < 0) break;
      const line = stderrBuf.slice(0, nl).trim();
      stderrBuf = stderrBuf.slice(nl + 1);
      if (line) forwardSkydiveChildLogLine(options.log, line);
    }
  });

  child.once("exit", (code, signal) => {
    options.onExit(child, code, signal);
  });

  return child;
}

function forceTerminateChildTree(child: ChildProcess): void {
  if (process.platform === "win32") {
    const invocation = windowsTreeTermination(child);
    if (invocation) {
      try {
        const cleanup = spawn(invocation.command, invocation.args, {
          shell: false,
          windowsHide: true,
          stdio: "ignore",
        });
        cleanup.once("error", () => {
          try {
            child.kill("SIGKILL");
          } catch {
            // Already exited.
          }
        });
        return;
      } catch {
        // Fall through to direct kill.
      }
    }
  }
  try {
    child.kill("SIGKILL");
  } catch {
    // Already exited.
  }
}

export async function stopOrphanSkydiveChild(
  child: ChildProcess | undefined,
): Promise<void> {
  if (!child || child.exitCode !== null || child.signalCode !== null) {
    return;
  }

  await new Promise<void>((resolve) => {
    let settled = false;
    const done = () => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      child.off("exit", done);
      resolve();
    };
    const timer = setTimeout(() => {
      forceTerminateChildTree(child);
      done();
    }, FORCE_KILL_GRACE_MS);
    child.once("exit", done);
    if (process.platform === "win32") {
      // On Windows, child.kill("SIGTERM") terminates only the Node wrapper
      // and leaves skydive-helper.exe orphaned; terminate the tree directly.
      forceTerminateChildTree(child);
      return;
    }
    try {
      child.kill("SIGTERM");
    } catch {
      done();
    }
  });
}

export async function stopSkydiveChild(
  child: ChildProcess | undefined,
  ipc: SkydiveHostIpcClient,
): Promise<void> {
  const wasConnected = ipc.connected;

  if (!child || child.exitCode !== null || child.signalCode !== null) {
    ipc.close();
    return;
  }

  if (wasConnected && child.exitCode === null) {
    await new Promise<void>((resolve) => {
      let settled = false;
      const done = () => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        child.off("exit", done);
        resolve();
      };
      const timer = setTimeout(done, SHUTDOWN_GRACE_MS);
      child.once("exit", done);
      if (!ipc.sendShutdown()) {
        done();
      }
    });
  }

  ipc.close();
  await stopOrphanSkydiveChild(child);
}
