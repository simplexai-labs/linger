import type { ModelLease } from "../../model-tasks.js";
import type {
  SessionCompact,
  SessionCompacted,
} from "@linger/wire-contracts/runner-gateway/types";
import {
  RUNNER_GATEWAY_PROTOCOL_VERSION,
  parseAgentToDaemonEnvelope,
} from "@linger/wire-contracts/runner-gateway/validator";
import { COMPACTION_PRIORITY } from "../../model-tasks.js";
import { LocalComputerOfflineError } from "./local-computer-management.js";
import {
  delegatedLeaseMeta,
  resolveQueueEndpoint,
  type ModelEndpoint,
} from "./model-queue.js";
import type {
  ConnectedRunner,
  RunnerGatewayContext,
  RunnerGatewayControllers,
} from "./runner-gateway-context.js";
import {
  RunnerGatewayError,
  RunnerGatewayProtocolError,
  type RunnerSessionCompactOptions,
  type RunnerSessionCompactOutcome,
  type RunnerSessionCompactTarget,
} from "./runner-operation.js";
import { buildSessionCompactSchedulingMetadata } from "./scheduling-metadata.js";

/**
 * How long a sent compaction keeps its receipt registration after the caller's
 * wait signal aborts so a late `session_compact` receipt from the Daemon still
 * reports spent tokens before releasing its place.
 */
const SESSION_COMPACT_REPLY_GRACE_MS = 30_000;

interface CompactionDispatchState {
  sent: boolean;
  canceled: boolean;
  cancelReason: string;
  sessionId?: string;
}

interface InFlightCompaction {
  readonly runnerId: string;
  readonly connectionEpoch: number;
  readonly runtimeType: SessionCompact["runtime_type"];
  readonly executionContextKey: string;
  readonly endpoint: ModelEndpoint;
  /** Single-owner ModelLease transferred on registration and released at most once
   * (immediately on abort so the slot frees, or on terminal receipt/error). */
  lease?: ModelLease;
  readonly dispatch: CompactionDispatchState;
  readonly fallbackModel?: string;
  graceTimer?: NodeJS.Timeout;
  waiter?: {
    readonly signal: AbortSignal;
    readonly onAbort: () => void;
    resolve(outcome: SessionCompacted): void;
    reject(error: unknown): void;
  };
}

export class RunnerSessionCompaction {
  // Keyed by compact id. Only the caller's signal bounds a wait: compaction
  // runs as long as the Runtime needs, while an aborted wait keeps the in-flight
  // entry under a bounded reply-grace timer so late receipts still account usage.
  readonly #inFlight = new Map<string, InFlightCompaction>();

  constructor(
    private readonly context: RunnerGatewayContext,
    private readonly owners: Pick<
      RunnerGatewayControllers,
      "connections" | "lifecycle" | "preparation" | "queue"
    >,
  ) {}

  /**
   * Asks the Daemon to compact the process it keeps parked for this Context,
   * once the model queue admits it. The Daemon never starts a process for
   * it, and it interrupts the compaction itself when the Context's next work
   * arrives, so aborting the signal only stops waiting and sends nothing.
   */
  async compactParkedSession(
    target: RunnerSessionCompactTarget,
    options: RunnerSessionCompactOptions,
  ): Promise<RunnerSessionCompactOutcome> {
    options.signal.throwIfAborted();
    const unavailable = {
      outcome: "no_process",
      reason: "computer_unavailable",
    } as const;
    if (!this.#available(target, options)) return unavailable;
    let lease: ModelLease;
    const endpoint = resolveQueueEndpoint(
      target.runnerId,
      options.runtimeType,
      options.fallbackModel,
      this.owners.preparation().runtimeModelsForComputer(target.runnerId),
    );
    const work = {
      priority: COMPACTION_PRIORITY,
      kind: "compaction" as const,
      key: target.executionContextKey,
    };
    try {
      lease = await this.owners.queue().acquire(endpoint, work, options.signal);
    } catch (error) {
      if (error instanceof LocalComputerOfflineError) return unavailable;
      throw error;
    }
    let handedOff = false;
    try {
      let connection: ConnectedRunner | undefined;
      // Loop-revalidate delegated lease epoch/policy across connection
      // replacements before dispatching session_compact onto the current peer.
      for (;;) {
        if (!this.#available(target, options)) {
          return unavailable;
        }
        if (options.signal.aborted) {
          options.signal.throwIfAborted();
        }
        connection = this.owners.connections().getConnection(target.runnerId);
        if (!connection || !connection.connected) {
          return unavailable;
        }
        const delegatedMeta = delegatedLeaseMeta(lease);
        const needsReacquire =
          delegatedMeta !== undefined &&
          (!this.owners.queue().isDelegated(endpoint) ||
            delegatedMeta.connectionEpoch !== connection.connectionEpoch);
        if (!needsReacquire) break;
        lease.release({ outcome: "not_sent" });
        const waitSignal = AbortSignal.any([
          options.signal,
          connection.disconnectSignal,
        ]);
        try {
          lease = await this.owners.queue().acquire(endpoint, work, waitSignal);
        } catch (error) {
          if (
            error instanceof LocalComputerOfflineError ||
            (!options.signal.aborted && connection.disconnectSignal.aborted)
          ) {
            return unavailable;
          }
          throw error;
        }
      }
      return await this.#compact(
        target,
        options,
        connection,
        endpoint,
        lease,
        () => {
          handedOff = true;
        },
      );
    } finally {
      if (!handedOff) {
        lease.release({ outcome: "not_sent" });
      }
    }
  }

  #available(
    target: RunnerSessionCompactTarget,
    options: RunnerSessionCompactOptions,
  ): boolean {
    const connections = this.owners.connections();
    return (
      connections.getConnection(target.runnerId) !== undefined &&
      connections.supportsSessionCompaction(
        target.runnerId,
        options.runtimeType,
      )
    );
  }

  async #compact(
    target: RunnerSessionCompactTarget,
    options: RunnerSessionCompactOptions,
    connection: ConnectedRunner,
    endpoint: ModelEndpoint,
    lease: ModelLease,
    onLeaseHandedOff: () => void,
  ): Promise<SessionCompacted> {
    const connections = this.owners.connections();
    const scheduling =
      connections.supportsSchedulingMetadata(
        target.runnerId,
        connection.connectionEpoch,
      ) &&
      (options.runtimeType === "pi" || options.scheduling !== undefined)
        ? buildSessionCompactSchedulingMetadata({
            explicit: options.scheduling,
            priority: COMPACTION_PRIORITY,
            executionContextKey: target.executionContextKey,
          })
        : undefined;
    const command = parseAgentToDaemonEnvelope({
      type: "execute",
      kind: "session_compact",
      protocol_version: RUNNER_GATEWAY_PROTOCOL_VERSION,
      command_id: this.context.createId(),
      compact_id: this.context.createId(),
      runner_id: target.runnerId,
      connection_epoch: connection.connectionEpoch,
      agent_id: target.agentId,
      runtime_type: options.runtimeType,
      execution_context_key: target.executionContextKey,
      ...(options.instructions ? { instructions: options.instructions } : {}),
      ...(scheduling ? { scheduling } : {}),
    });
    if (command.type !== "execute" || command.kind !== "session_compact") {
      throw new RunnerGatewayProtocolError(
        "Invalid session compaction command",
      );
    }
    const dispatch: CompactionDispatchState = {
      sent: false,
      canceled: false,
      cancelReason: "aborted",
      ...(options.sessionId ? { sessionId: options.sessionId } : {}),
    };
    const outcome = this.#wait(command, options, endpoint, lease, dispatch);
    // Transfer lease ownership to #inFlight immediately and observe outcome so
    // an abort while sendToCurrentRunner is pending never raises unhandledRejection.
    onLeaseHandedOff();
    outcome.catch(() => undefined);
    let skippedWrite = false;
    try {
      await connections.sendToCurrentRunner(command, async (write) => {
        if (
          dispatch.canceled ||
          options.signal.aborted ||
          !this.#inFlight.has(command.compact_id)
        ) {
          skippedWrite = true;
          return;
        }
        write();
      });
      if (skippedWrite) {
        this.#finish(
          command.compact_id,
          {
            error:
              options.signal.reason ??
              new Error("Session compaction was abandoned"),
          },
          "not_sent",
        );
      } else {
        dispatch.sent = true;
        if (
          dispatch.canceled &&
          connections.supportsSessionCompactCancel(
            command.runner_id,
            command.connection_epoch,
          )
        ) {
          void this.#sendCancelEnvelope(
            command.compact_id,
            command.runner_id,
            command.connection_epoch,
            command.execution_context_key,
            dispatch.cancelReason,
            dispatch.sessionId,
          );
        }
      }
    } catch (error) {
      this.#finish(command.compact_id, { error }, "not_sent");
    }
    return outcome;
  }

  /**
   * Sends `cancel:session_compact` to a connected Computer (>= 0.84.0) for an
   * in-flight or out-of-order compaction id. Returns whether a cancel command
   * was sent or scheduled.
   */
  async cancelSessionCompaction(
    computerId: string,
    compactId: string,
    reason = "cancelled",
    sessionId?: string,
  ): Promise<boolean> {
    const connections = this.owners.connections();
    const entry = this.#inFlight.get(compactId);
    if (entry && entry.runnerId === computerId) {
      if (
        !connections.supportsSessionCompactCancel(
          entry.runnerId,
          entry.connectionEpoch,
        )
      ) {
        return false;
      }
      if (entry.dispatch.canceled) return true;
      entry.dispatch.canceled = true;
      entry.dispatch.cancelReason = reason;
      if (sessionId) entry.dispatch.sessionId = sessionId;
      if (entry.dispatch.sent) {
        await this.#sendCancelEnvelope(
          compactId,
          entry.runnerId,
          entry.connectionEpoch,
          entry.executionContextKey,
          reason,
          entry.dispatch.sessionId,
        );
      }
      return true;
    }
    const connection = connections.getConnection(computerId);
    if (
      !connection ||
      !connection.connected ||
      !connections.supportsSessionCompactCancel(
        computerId,
        connection.connectionEpoch,
      )
    ) {
      return false;
    }
    const cancelCommand = parseAgentToDaemonEnvelope({
      type: "cancel",
      target: "session_compact",
      protocol_version: RUNNER_GATEWAY_PROTOCOL_VERSION,
      command_id: this.context.createId(),
      compact_id: compactId,
      runner_id: computerId,
      connection_epoch: connection.connectionEpoch,
      ...(sessionId ? { session_id: sessionId } : {}),
      reason,
    });
    try {
      await connections.sendToCurrentRunner(cancelCommand);
      return true;
    } catch {
      return false;
    }
  }

  /**
   * Converts in-flight pass-through delegated leases into real Node ModelQueue
   * leases when `local_queue_delegation` transitions true -> false mid-epoch.
   * Skips aborted entries whose lease was already released on abort.
   */
  rebindDelegatedLeasesOnDelegationDisabled(connection: ConnectedRunner): void {
    for (const [, entry] of this.#inFlight) {
      if (
        entry.runnerId !== connection.runnerId ||
        entry.connectionEpoch !== connection.connectionEpoch ||
        !entry.lease
      ) {
        continue;
      }
      const meta = delegatedLeaseMeta(entry.lease);
      if (!meta || this.owners.queue().isDelegated(entry.endpoint)) continue;
      const oldLease = entry.lease;
      entry.lease = this.owners.queue().adoptRetained(entry.endpoint, {
        priority: COMPACTION_PRIORITY,
        kind: "compaction",
        key: entry.executionContextKey,
      });
      oldLease.release({ outcome: "rebound" });
    }
  }

  /**
   * Accounts usage once per matched receipt before resolving or dropping an
   * aborted waiter; unmatched or duplicate receipts are ignored.
   */
  receiveSessionCompacted(runnerId: string, envelope: SessionCompacted): void {
    const entry = this.#inFlight.get(envelope.compact_id);
    if (entry?.runnerId !== runnerId) return;
    if (envelope.execution_context_key !== entry.executionContextKey) {
      this.#finish(envelope.compact_id, {
        error: new RunnerGatewayProtocolError(
          "Session compaction outcome identity mismatch",
        ),
      });
      return;
    }
    if (
      envelope.outcome === "compacted" ||
      envelope.usage !== undefined ||
      (envelope.usage_entries?.length ?? 0) > 0
    ) {
      try {
        const model = envelope.model?.trim() || entry.fallbackModel?.trim();
        this.context.options.onSessionCompactUsage?.({
          runtimeType: entry.runtimeType,
          outcome: envelope.outcome,
          ...(model ? { model } : {}),
          ...(envelope.usage !== undefined ? { usage: envelope.usage } : {}),
          ...(envelope.usage_entries !== undefined &&
          envelope.usage_entries.length > 0
            ? { usageEntries: envelope.usage_entries }
            : {}),
        });
      } catch {
        // Usage reporting is fire-and-forget and never alters compaction outcomes.
      }
    }
    this.#finish(envelope.compact_id, { outcome: envelope });
  }

  rejectWaitersForComputer(connection: ConnectedRunner): void {
    for (const [compactId, entry] of this.#inFlight) {
      if (
        entry.runnerId !== connection.runnerId ||
        entry.connectionEpoch !== connection.connectionEpoch
      ) {
        continue;
      }
      this.#finish(compactId, { error: new LocalComputerOfflineError() });
    }
  }

  #wait(
    command: SessionCompact,
    options: RunnerSessionCompactOptions,
    endpoint: ModelEndpoint,
    lease: ModelLease,
    dispatch: CompactionDispatchState,
  ): Promise<SessionCompacted> {
    return new Promise<SessionCompacted>((resolve, reject) => {
      const onAbort = () => {
        const entry = this.#inFlight.get(command.compact_id);
        if (!entry?.waiter) return;
        const waiter = entry.waiter;
        entry.waiter = undefined;
        // Release ModelQueue lease immediately on abort so competing work is
        // unblocked and a later delegation downgrade cannot adopt a zombie slot.
        const heldLease = entry.lease;
        entry.lease = undefined;
        heldLease?.release({ outcome: "aborted" });
        entry.graceTimer = setTimeout(
          () =>
            this.#finish(command.compact_id, {
              error: new RunnerGatewayError(
                "Local Computer did not answer the session compaction",
              ),
            }),
          SESSION_COMPACT_REPLY_GRACE_MS,
        );
        entry.graceTimer.unref();
        waiter.reject(
          options.signal.reason ??
            new Error("Session compaction was abandoned"),
        );
        if (
          !entry.dispatch.canceled &&
          this.owners
            .connections()
            .supportsSessionCompactCancel(entry.runnerId, entry.connectionEpoch)
        ) {
          entry.dispatch.canceled = true;
          entry.dispatch.cancelReason = "aborted";
          if (entry.dispatch.sent) {
            void this.#sendCancelEnvelope(
              command.compact_id,
              entry.runnerId,
              entry.connectionEpoch,
              entry.executionContextKey,
              "aborted",
              entry.dispatch.sessionId,
            );
          }
        }
      };
      this.#inFlight.set(command.compact_id, {
        runnerId: command.runner_id,
        connectionEpoch: command.connection_epoch,
        runtimeType: command.runtime_type,
        executionContextKey: command.execution_context_key,
        endpoint,
        lease,
        dispatch,
        ...(options.fallbackModel !== undefined
          ? { fallbackModel: options.fallbackModel }
          : {}),
        waiter: { signal: options.signal, onAbort, resolve, reject },
      });
      options.signal.addEventListener("abort", onAbort, { once: true });
      if (options.signal.aborted) onAbort();
    });
  }

  async #sendCancelEnvelope(
    compactId: string,
    runnerId: string,
    connectionEpoch: number,
    executionContextKey: string,
    reason: string,
    sessionId?: string,
  ): Promise<void> {
    const cancelCommand = parseAgentToDaemonEnvelope({
      type: "cancel",
      target: "session_compact",
      protocol_version: RUNNER_GATEWAY_PROTOCOL_VERSION,
      command_id: this.context.createId(),
      compact_id: compactId,
      runner_id: runnerId,
      connection_epoch: connectionEpoch,
      execution_context_key: executionContextKey,
      ...(sessionId ? { session_id: sessionId } : {}),
      reason,
    });
    await this.owners
      .connections()
      .sendToCurrentRunner(cancelCommand)
      .catch(() => undefined);
  }

  #finish(
    compactId: string,
    result:
      | { readonly outcome: SessionCompacted }
      | { readonly error: unknown },
    explicitLeaseOutcome?: string,
  ): void {
    const entry = this.#inFlight.get(compactId);
    if (!entry) return;
    this.#inFlight.delete(compactId);
    if (entry.graceTimer) clearTimeout(entry.graceTimer);
    const heldLease = entry.lease;
    entry.lease = undefined;
    heldLease?.release({
      outcome:
        explicitLeaseOutcome ??
        ("outcome" in result ? result.outcome.outcome : "lost"),
    });
    const waiter = entry.waiter;
    if (!waiter) return;
    entry.waiter = undefined;
    waiter.signal.removeEventListener("abort", waiter.onAbort);
    if ("outcome" in result) waiter.resolve(result.outcome);
    else waiter.reject(result.error);
  }
}
