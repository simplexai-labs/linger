import { randomUUID } from "node:crypto";

import type { ComputerDaemonModule } from "../computer-daemon.js";
import type {
  HostIpcStatusFromChild,
  SkydiveHostIpcClient,
} from "./ipc-client.js";

type InputDaemon = Pick<
  ComputerDaemonModule,
  | "acquireForegroundLeaseAsync"
  | "releaseForegroundLease"
  | "stopAllComputerUse"
  | "running"
  | "state"
>;

// A holder belongs to one uninterrupted drive interval, never to the app.
export class SkydiveInputGuard {
  #holder?: string;
  #renewal?: NodeJS.Timeout;
  #pending?: Promise<number>;
  #activeCount = 0;
  #listening = false;
  #closed = false;

  constructor(
    private readonly daemon: InputDaemon,
    private readonly ipc: Pick<SkydiveHostIpcClient, "callRpc">,
    private readonly onFailure: (method: string) => void,
    private readonly stopSession: () => void,
  ) {
    this.#send("host.client_hello", {
      protocolVersion: 2,
      features: [
        "client_hello_v1",
        "oob_control_v1",
        "global_brake_v1",
        "foreground_lease_barrier_v1",
        "background_state_v1",
      ],
    });
  }

  #send(method: string, params: Record<string, unknown>): void {
    if (!this.#closed)
      void this.ipc.callRpc(method, params).catch(() => {
        if (!this.#closed) this.onFailure(method);
      });
  }

  update(status: HostIpcStatusFromChild): void {
    if (this.#closed) return;
    const available =
      status.mode === "drive" &&
      status.enabled !== false &&
      status.companionConnected !== false;
    this.#listening = available && status.buddyState === "listening";
    if (
      !available ||
      !(
        status.buddyState === "thinking" ||
        status.buddyState === "working" ||
        status.state === "working"
      )
    ) {
      this.#release();
      this.syncActivity();
      return;
    }
    if (this.#holder) return;
    this.#holder = "skydive:" + randomUUID();
    this.syncActivity();
    void this.#acquire(this.#holder);
  }

  // v0.3.6 checks for competing operations only while activeCount > 0.
  // Prime on speech start. Never send a task, summary or nonzero idle update.
  syncActivity(): void {
    const activeCount =
      this.#holder || this.#listening ? this.daemon.running() : 0;
    if (activeCount === this.#activeCount) return;
    this.#activeCount = activeCount;
    this.#send("host.update_background_state", { activeCount });
  }

  daemonReady(): void {
    if (this.#holder) void this.#acquire(this.#holder);
  }

  #acquire(holderId: string): Promise<number> {
    if (this.#pending) return this.#pending;
    clearTimeout(this.#renewal);
    this.#pending = this.daemon
      .acquireForegroundLeaseAsync({ holderId, mode: "drive", ttlMs: 15_000 })
      .then(({ ok, lease }) => {
        if (this.#holder !== holderId) return 0;
        this.#pending = undefined;
        const until = Date.parse(lease?.expiresAt ?? "");
        if (
          !ok ||
          !lease?.active ||
          lease.holderId !== holderId ||
          lease.mode !== "drive" ||
          lease.ownerKind !== "skydive" ||
          !(until > Date.now())
        ) {
          // An online daemon can deny input even with zero operations, e.g.
          // after an unconfirmed action. Keep any prior lease until stopped.
          if (this.daemon.state() === "ready") this.stopSession();
          return 0;
        }
        this.#renewal = setTimeout(
          () => {
            if (this.#holder === holderId) void this.#acquire(holderId);
          },
          Math.min(5_000, (until - Date.now()) / 2),
        );
        this.#renewal.unref?.();
        return until;
      });
    return this.#pending;
  }

  async handle(event: string, data: unknown): Promise<void> {
    if (this.#closed || !data || typeof data !== "object") return;
    const msg = data as Record<string, unknown>;
    if (event === "event.global_brake" && msg.origin === "skydive") {
      this.#listening = false;
      this.#release();
      if (msg.reason === "double_escape") this.daemon.stopAllComputerUse();
      return;
    }
    if (event !== "event.request_foreground_lease") return;
    const { requestId, mode, timestampMs } = msg;
    if (typeof requestId !== "string" || !requestId) return;
    const holderId = this.#holder;
    const age =
      typeof timestampMs === "number" ? Date.now() - timestampMs : Infinity;
    const until =
      holderId && mode === "drive" && age < 300
        ? await this.#acquire(holderId)
        : 0;
    const granted = holderId === this.#holder && until > Date.now();
    this.#send("host.resolve_foreground_lease", {
      requestId,
      granted,
      // The engine subtracts 1s before reusing a grant. Require another
      // check after a restart or lost renewal, even if the daemon TTL is longer.
      ...(granted
        ? { holderId, expiresAtMs: Math.min(until, Date.now() + 1000) }
        : { error: "lease_unavailable" }),
    });
  }

  #release(): void {
    const holderId = this.#holder;
    if (!holderId) return;
    this.#holder = undefined;
    this.#pending = undefined;
    clearTimeout(this.#renewal);
    this.daemon.releaseForegroundLease(holderId);
    this.syncActivity();
  }

  close(): void {
    this.#closed = true;
    this.#release();
  }
}
