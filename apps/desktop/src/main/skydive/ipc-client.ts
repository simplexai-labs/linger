import type { ChildProcess } from "node:child_process";
import { connect, type Socket } from "node:net";

import type {
  SkydiveMode,
  SkydivePermissionsStatus,
} from "../../shared/api.js";
import type { Logger } from "../log.js";

const RPC_TIMEOUT_MS = 10_000;
const CONNECT_TIMEOUT_MS = 10_000;
const STARTUP_TIMEOUT_MS = 20_000;

interface HostIpcPendingRequest {
  readonly resolve: (value: unknown) => void;
  readonly reject: (error: Error) => void;
  readonly timer: ReturnType<typeof setTimeout>;
}

export interface HostIpcStatusFromChild {
  readonly hostIpcProtocolVersion?: number;
  readonly state?: string;
  readonly buddyState?: string;
  readonly enabled?: boolean;
  readonly companionConnected?: boolean;
  readonly mode?: SkydiveMode;
  readonly launcherShortcut?: string;
  readonly activeModel?: {
    readonly source: "byok" | "local-downloaded";
    readonly provider: "openai-compatible" | "anthropic";
    readonly protocol?: "openai-chat" | "openai-responses" | "anthropic";
    readonly baseUrl: string;
    readonly model: string;
  };
  readonly capabilities?: readonly string[];
  readonly speechEnabled?: boolean;
  readonly speechReady?: boolean;
  readonly permissions?: SkydivePermissionsStatus;
  readonly lastError?: string;
}

export interface HostIpcReadyEvent {
  readonly host_ipc_socket?: string;
  readonly host_ipc_token?: string;
}

export function waitForSkydiveReadyLine(
  child: ChildProcess,
): Promise<HostIpcReadyEvent> {
  return new Promise((resolve, reject) => {
    let stdoutBuf = "";
    let settled = false;
    const finish = (fn: () => void) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      child.stdout?.off("data", onData);
      child.off("exit", onExit);
      child.off("error", onError);
      fn();
    };
    const timer = setTimeout(() => {
      finish(() =>
        reject(new Error("Timed out waiting for Skydive runtime ready event")),
      );
    }, STARTUP_TIMEOUT_MS);
    const onError = (err: Error) => finish(() => reject(err));
    const onExit = (code: number | null, signal: NodeJS.Signals | null) =>
      finish(() =>
        reject(
          new Error(
            `Skydive runtime exited before ready (code=${String(code)}, signal=${String(signal)})`,
          ),
        ),
      );
    const onData = (chunk: Buffer | string) => {
      stdoutBuf += typeof chunk === "string" ? chunk : chunk.toString("utf8");
      while (true) {
        const nl = stdoutBuf.indexOf("\n");
        if (nl < 0) break;
        const line = stdoutBuf.slice(0, nl).trim();
        stdoutBuf = stdoutBuf.slice(nl + 1);
        if (!line.startsWith("{")) continue;
        try {
          const parsed = JSON.parse(line) as Record<string, unknown>;
          if (parsed.event === "ready") {
            finish(() =>
              resolve({
                host_ipc_socket:
                  typeof parsed.host_ipc_socket === "string"
                    ? parsed.host_ipc_socket
                    : undefined,
                host_ipc_token:
                  typeof parsed.host_ipc_token === "string"
                    ? parsed.host_ipc_token
                    : undefined,
              }),
            );
            return;
          }
        } catch {
          // Ignore non-JSON lines on stdout.
        }
      }
    };

    child.stdout?.setEncoding("utf8");
    child.stdout?.on("data", onData);
    child.once("exit", onExit);
    child.once("error", onError);
  });
}

export function forwardSkydiveChildLogLine(
  log: Logger | undefined,
  line: string,
): void {
  if (!log) return;
  if (line.startsWith("{")) {
    try {
      const parsed = JSON.parse(line) as Record<string, unknown>;
      const event =
        typeof parsed.event === "string" ? parsed.event : "skydive.runtime.log";
      const level = parsed.level;
      const fields = { ...parsed };
      delete fields.ts;
      delete fields.level;
      delete fields.event;
      if (level === "error") {
        log.error(event, fields);
      } else if (level === "warn") {
        log.warn(event, fields);
      } else {
        log.info(event, fields);
      }
      return;
    } catch {
      // Fall through to plain log line.
    }
  }
  log.info("skydive.runtime.stderr", { text: line });
}

export class SkydiveHostIpcClient {
  #socket: Socket | undefined;
  #connected = false;
  #rpcSeq = 0;
  readonly #pendingRpc = new Map<string, HostIpcPendingRequest>();

  constructor(
    private readonly handlers: {
      readonly onEvent: (event: string, data: unknown) => void;
      readonly onClose?: () => void;
      readonly onSocketError: (message: string) => void;
    },
  ) {}

  get connected(): boolean {
    return Boolean(this.#connected && this.#socket && !this.#socket.destroyed);
  }

  connect(socketPath: string, authToken: string): Promise<void> {
    this.close();
    return new Promise((resolve, reject) => {
      const sock = connect(socketPath);
      sock.setEncoding("utf8");
      this.#socket = sock;
      this.#connected = false;
      let buf = "";
      let settled = false;

      const settleResolve = () => {
        if (settled) return;
        settled = true;
        clearTimeout(connectTimer);
        sock.off("error", onInitialError);
        resolve();
      };
      const settleReject = (err: Error) => {
        if (settled) return;
        settled = true;
        clearTimeout(connectTimer);
        sock.off("error", onInitialError);
        if (this.#socket === sock) {
          this.#socket = undefined;
          this.#connected = false;
        }
        if (!sock.destroyed) {
          sock.destroy();
        }
        reject(err);
      };

      const connectTimer = setTimeout(() => {
        settleReject(new Error("Timed out connecting to Skydive Host IPC"));
      }, CONNECT_TIMEOUT_MS);

      const onInitialError = (err: Error) => {
        settleReject(err);
      };
      sock.once("error", onInitialError);
      sock.once("connect", () => {
        if (this.#socket !== sock) {
          settleReject(new Error("Skydive Host IPC closed"));
          return;
        }
        sock.write(`${authToken}\n`);
        this.#connected = true;
        settleResolve();
      });

      sock.on("data", (chunk: string) => {
        if (this.#socket !== sock) return;
        buf += chunk;
        while (true) {
          const nl = buf.indexOf("\n");
          if (nl < 0) break;
          const line = buf.slice(0, nl);
          buf = buf.slice(nl + 1);
          if (line.trim()) this.#handleLine(line);
        }
      });

      sock.on("close", () => {
        if (!settled) {
          settleReject(new Error("Skydive Host IPC closed while connecting"));
          return;
        }
        if (this.#socket !== sock) return;
        this.#socket = undefined;
        this.#connected = false;
        for (const [id, pending] of this.#pendingRpc) {
          clearTimeout(pending.timer);
          pending.reject(new Error("Host IPC socket closed"));
          this.#pendingRpc.delete(id);
        }
        this.handlers.onClose?.();
      });

      sock.on("error", (err) => {
        if (!settled || this.#socket !== sock) return;
        this.handlers.onSocketError(err.message);
      });
    });
  }

  callRpc(method: string, params: Record<string, unknown>): Promise<unknown> {
    const sock = this.#socket;
    if (!this.#connected || !sock || sock.destroyed) {
      return Promise.reject(new Error("Skydive Host IPC is not connected"));
    }
    const id = `rpc-${++this.#rpcSeq}`;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.#pendingRpc.delete(id);
        reject(new Error(`Skydive RPC timed out: ${method}`));
      }, RPC_TIMEOUT_MS);
      this.#pendingRpc.set(id, { resolve, reject, timer });
      sock.write(`${JSON.stringify({ id, method, params })}\n`);
    });
  }

  sendShutdown(): boolean {
    const sock = this.#socket;
    if (!this.#connected || !sock || sock.destroyed) return false;
    try {
      sock.write(
        `${JSON.stringify({ id: "rpc-shutdown", method: "host.shutdown", params: {} })}\n`,
      );
      return true;
    } catch {
      return false;
    }
  }

  close(): void {
    const sock = this.#socket;
    this.#socket = undefined;
    this.#connected = false;
    for (const [id, pending] of this.#pendingRpc) {
      clearTimeout(pending.timer);
      pending.reject(new Error("Skydive Host IPC closed"));
      this.#pendingRpc.delete(id);
    }
    if (sock && !sock.destroyed) {
      sock.destroy();
    }
  }

  #handleLine(line: string): void {
    let parsed: Record<string, unknown>;
    try {
      parsed = JSON.parse(line) as Record<string, unknown>;
    } catch {
      return;
    }

    if (typeof parsed.event === "string") {
      this.handlers.onEvent(parsed.event, parsed.data);
      return;
    }

    const id =
      parsed.id !== undefined && parsed.id !== null ? String(parsed.id) : "";
    const pending = this.#pendingRpc.get(id);
    if (!pending) return;
    clearTimeout(pending.timer);
    this.#pendingRpc.delete(id);
    if (parsed.ok === true) {
      pending.resolve(parsed.result);
    } else {
      pending.reject(
        new Error(
          typeof parsed.error === "string" ? parsed.error : "host_ipc_error",
        ),
      );
    }
  }
}
