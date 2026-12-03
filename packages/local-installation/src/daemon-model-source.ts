import { resolveDaemonExecutable } from "./daemon-executable.js";
import { runProcess } from "./process.js";
import {
  applyProcessProxyEnvironment,
  systemProxyConfig,
} from "./service-proxy.js";

export interface DaemonModelSourceOptions {
  readonly daemonExecutable?: string;
  readonly env?: NodeJS.ProcessEnv;
  readonly platform?: NodeJS.Platform;
  readonly signal?: AbortSignal;
  readonly timeoutMs?: number;
  readonly idleTimeoutMs?: number;
  readonly input?: string;
  readonly run?: typeof runProcess;
}

// Pre-direct-Pi linger-computer-daemon binaries reject the `model-source`
// subcommand with empty stdout and an argument/config error on stderr.
const UNSUPPORTED_MODEL_SOURCE_SUBCOMMAND =
  /requires --config|unknown command|flag provided but not defined/i;

function isByokModelSourceCommand(args: readonly string[]): boolean {
  const command = args[0];
  if (command === "check" || command === "models") return true;
  if (command !== "apply") return false;
  for (let index = 1; index < args.length; index += 1) {
    const arg = args[index];
    if (arg === "--mode") return args[index + 1] === "byok";
    if (arg?.startsWith("--mode=")) {
      return arg.slice("--mode=".length) === "byok";
    }
  }
  return false;
}

/**
 * Delegates stateless model-source operations (`status`, `check`, `models`,
 * `apply`) to `linger-computer-daemon model-source ...`, avoiding Python and
 * Bifrost on BYOK and subscription paths. Returns `null` when no compatible
 * daemon executable is available in this environment.
 */
export async function runDaemonModelSource(
  args: string[],
  options: DaemonModelSourceOptions = {},
): Promise<Awaited<ReturnType<typeof runProcess>> | null> {
  options.signal?.throwIfAborted();
  const platform = options.platform ?? process.platform;
  const baseEnv = options.env ?? process.env;
  const daemon = options.run
    ? (options.daemonExecutable ?? baseEnv.LINGER_COMPUTER_DAEMON ?? null)
    : resolveDaemonExecutable(baseEnv, options.daemonExecutable, platform);
  if (!daemon) return null;

  const env = isByokModelSourceCommand(args)
    ? applyProcessProxyEnvironment(
        baseEnv,
        systemProxyConfig(baseEnv, { includeHttpProxy: true }),
      )
    : baseEnv;
  const run = options.run ?? runProcess;
  const result = await run(daemon, ["model-source", ...args], {
    env,
    signal: options.signal,
    ...(options.timeoutMs === undefined
      ? {}
      : { timeoutMs: options.timeoutMs }),
    ...(options.idleTimeoutMs === undefined
      ? {}
      : { idleTimeoutMs: options.idleTimeoutMs }),
    ...(options.input === undefined ? {} : { input: options.input }),
  });
  if (
    result.code !== 0 &&
    !result.stdout.trim() &&
    UNSUPPORTED_MODEL_SOURCE_SUBCOMMAND.test(result.stderr)
  ) {
    return null;
  }
  return result;
}
