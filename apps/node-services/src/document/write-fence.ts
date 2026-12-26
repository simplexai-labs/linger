import { existsSync } from "node:fs";
import type { Duplex } from "node:stream";

export const WRITE_FENCE_RETRY_AFTER_SECONDS = "5";
export const WRITE_FENCE_RETRY_AFTER_MS = 5_000;
export const WRITE_FENCE_ERROR_MESSAGE =
  "Service upgrade in progress; please retry shortly";
export const DEFAULT_WRITE_FENCE_POLL_MS = 100;

/**
 * Thrown when a database write is attempted while TEAMHUB_WRITE_FENCE_FILE
 * exists on disk during a non-rollbackSafe upgrade window.
 */
export class WriteFenceActiveError extends Error {
  constructor(message = WRITE_FENCE_ERROR_MESSAGE) {
    super(message);
    this.name = "WriteFenceActiveError";
  }
}

/**
 * Guards Document Runtime mutations and background database writers while an
 * upgrade write-fence file exists on disk.
 */
export interface DocumentWriteFence {
  readonly fenceFile: string | undefined;
  isActive(): boolean;
}

export interface WaitForWriteFenceOptions {
  writeFence: DocumentWriteFence;
  signal: AbortSignal;
  pollIntervalMs?: number;
}

export interface DeferredWriteFenceTaskOptions extends WaitForWriteFenceOptions {
  onDeferred?: (fenceFile: string) => void;
  run: () => Promise<void>;
}

export function readWriteFenceFile(
  env: NodeJS.ProcessEnv = process.env,
): string | undefined {
  const value = env.TEAMHUB_WRITE_FENCE_FILE?.trim();
  return value ? value : undefined;
}

/**
 * Creates a file-backed write fence matching TeamHub's writeFenceActive
 * semantics. When no fence path is configured, isActive() returns false with
 * zero filesystem overhead.
 */
export function createDocumentWriteFence(
  fenceFile?: string,
): DocumentWriteFence {
  const normalized = fenceFile?.trim() || undefined;
  return {
    fenceFile: normalized,
    isActive(): boolean {
      if (normalized === undefined) return false;
      return existsSync(normalized);
    },
  };
}

/**
 * Polls until the write fence file is removed or the signal aborts, without
 * busy-spinning. Returns true once the fence is clear and the signal is still
 * active, or false if aborted first.
 */
export function waitForWriteFenceClear(
  options: WaitForWriteFenceOptions,
): Promise<boolean> {
  const { writeFence, signal } = options;
  const pollIntervalMs = Math.max(
    1,
    options.pollIntervalMs ?? DEFAULT_WRITE_FENCE_POLL_MS,
  );
  if (signal.aborted) return Promise.resolve(false);
  if (!writeFence.isActive()) return Promise.resolve(true);

  return new Promise<boolean>((resolve) => {
    let timer: ReturnType<typeof setTimeout> | undefined;
    const finish = (cleared: boolean): void => {
      if (timer !== undefined) {
        clearTimeout(timer);
        timer = undefined;
      }
      signal.removeEventListener("abort", onAbort);
      resolve(cleared);
    };
    const onAbort = (): void => finish(false);
    const poll = (): void => {
      timer = undefined;
      if (signal.aborted) {
        finish(false);
        return;
      }
      if (!writeFence.isActive()) {
        finish(true);
        return;
      }
      timer = setTimeout(poll, pollIntervalMs);
      timer.unref();
    };
    signal.addEventListener("abort", onAbort, { once: true });
    timer = setTimeout(poll, pollIntervalMs);
    timer.unref();
  });
}

/**
 * Runs a startup or background database task immediately when unfenced, or
 * defers it until the write-fence file is removed unless aborted first.
 */
export async function runAfterWriteFenceClears(
  options: DeferredWriteFenceTaskOptions,
): Promise<boolean> {
  if (options.signal.aborted) return false;
  if (options.writeFence.isActive()) {
    options.onDeferred?.(options.writeFence.fenceFile ?? "");
    const cleared = await waitForWriteFenceClear(options);
    if (!cleared || options.signal.aborted) return false;
  }
  await options.run();
  return true;
}

/**
 * Rejects an incoming WebSocket upgrade with HTTP 503 Service Unavailable and
 * Retry-After while the upgrade write fence is active.
 */
export function writeFencedUpgradeResponse(socket: Duplex): void {
  if (socket.destroyed) return;
  const body = JSON.stringify({
    code: "runtime_unavailable",
    message: WRITE_FENCE_ERROR_MESSAGE,
    retryable: true,
    retry_after_ms: WRITE_FENCE_RETRY_AFTER_MS,
  });
  const response =
    "HTTP/1.1 503 Service Unavailable\r\n" +
    `Retry-After: ${WRITE_FENCE_RETRY_AFTER_SECONDS}\r\n` +
    "Content-Type: application/json\r\n" +
    `Content-Length: ${Buffer.byteLength(body)}\r\n` +
    "Connection: close\r\n" +
    "\r\n" +
    body;
  socket.end(response);
}
