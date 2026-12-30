import type { SkydiveHostProvisionPayload } from "../skydive-model-provisioner.js";
import type {
  HostIpcStatusFromChild,
  SkydiveHostIpcClient,
} from "./ipc-client.js";

/**
 * Serializes `host.update_provision` RPC calls so overlapping `fs.watch` and
 * preference updates coalesce to the latest snapshot without racing on the
 * child Host IPC socket.
 */
export class SkydiveProvisionSyncQueue {
  #lastPushedJson: string | undefined;
  #inFlight: Promise<void> | undefined;
  #queued = false;
  #forceQueued = false;

  resetLastPushed(json?: string): void {
    this.#lastPushedJson = json;
  }

  async sync(options: {
    readonly force: boolean;
    readonly ipc: SkydiveHostIpcClient;
    readonly isStopped: () => boolean;
    readonly resolvePayload: () => SkydiveHostProvisionPayload;
    readonly onUpdated: (res: HostIpcStatusFromChild | undefined) => void;
  }): Promise<void> {
    if (!options.ipc.connected || options.isStopped()) return;
    if (this.#inFlight) {
      this.#queued = true;
      if (options.force) this.#forceQueued = true;
      await this.#inFlight;
      return;
    }
    let nextForce = options.force;
    const run = async () => {
      while (true) {
        this.#queued = false;
        const runForce = nextForce;
        nextForce = false;
        if (!options.ipc.connected || options.isStopped()) return;
        const payload = options.resolvePayload();
        const nextJson = JSON.stringify(payload);
        if (runForce || nextJson !== this.#lastPushedJson) {
          const res = (await options.ipc.callRpc("host.update_provision", {
            provision: payload,
          })) as HostIpcStatusFromChild | undefined;
          this.#lastPushedJson = nextJson;
          options.onUpdated(res);
        }
        if (!this.#queued || options.isStopped()) return;
        nextForce = this.#forceQueued;
        this.#forceQueued = false;
      }
    };
    const promise = run().finally(() => {
      if (this.#inFlight === promise) {
        this.#inFlight = undefined;
        this.#queued = false;
        this.#forceQueued = false;
      }
    });
    this.#inFlight = promise;
    await promise;
  }
}
