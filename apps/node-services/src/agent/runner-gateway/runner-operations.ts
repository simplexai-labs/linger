import type { ModelLease } from "../../model-tasks.js";
import type {
  ActiveOperation,
  DaemonToAgentEnvelope,
  OperationPrepare,
  OperationPrepared,
  RunnerHello,
} from "@linger/wire-contracts/runner-gateway/types";
import { isRecord } from "@linger/service-kit";
import { isDeepStrictEqual } from "node:util";
import {
  INTERACTIVE_PRIORITY,
  runPriorities,
  RunPriority,
} from "../../model-tasks.js";
import { logAgentEvent } from "../observability/agent-log.js";
import {
  FIRST_PREVIOUS_SESSION_COMPUTER_VERSION,
  FIRST_STOP_HOOK_COMPUTER_VERSION,
  isComputerVersionAtLeast,
  LocalComputerOfflineError,
  resolveOperationModel,
} from "./local-computer-management.js";
import {
  createDelegatedModelLease,
  delegatedLeaseMeta,
  resolveQueueEndpoint,
  sameModelEndpoint,
  type ModelEndpoint,
} from "./model-queue.js";
import { isServingConnection } from "./runner-connections.js";
import type {
  CapacitySignal,
  ConnectedRunner,
  InvalidOperationFrame,
  RetiredOperationPreparation,
  RunnerGatewayContext,
  RunnerGatewayControllers,
  RunnerGatewayWriteGuard,
} from "./runner-gateway-context.js";
import type {
  RunnerCapacityPermit,
  RunnerCapacityTarget,
} from "./runner-operation.js";
import {
  acknowledgeDroppedOperationEvent,
  createOrphanCancel,
  isTerminalEnvelope,
  RunnerGatewayError,
  RunnerGatewayProtocolError,
  RunnerOperationState,
  type OperationEnvelope,
  type RunnerOperation,
  type RunnerOperationTarget,
} from "./runner-operation.js";

type ModelResponded = Extract<
  Extract<DaemonToAgentEnvelope, { type: "operation.event" }>["event"],
  { type: "model.responded" }
>;

/** Runtime failure codes that mean the model endpoint refused the work. */
const OVERLOAD_FAILURES = new Set(["rate_limited", "model_service_error"]);

// These events only change what the Room shows while a Run works; nothing the
// Run settles on reads them.
const DISPLAY_EVENT_TYPES = new Set([
  "status.changed",
  "plan.updated",
  "activity.started",
  "activity.updated",
  "activity.finished",
]);
const EVENT_KIND = /^[a-z_.]{1,64}$/;
const EVENT_FIELD = /^[a-z_]{1,64}$/;

/** The kind and field names of an invalid Run event, without values. */
const invalidEvent = (
  frame: OperationEnvelope,
): { kind: string; fields: string } | undefined => {
  if (frame.type !== "operation.event") return undefined;
  const event: unknown = (frame as { event?: unknown }).event;
  if (
    !isRecord(event) ||
    typeof event.type !== "string" ||
    !EVENT_KIND.test(event.type)
  )
    return undefined;
  return {
    kind: event.type,
    fields: Object.keys(event)
      .filter((key) => EVENT_FIELD.test(key))
      .slice(0, 16)
      .join(","),
  };
};

/**
 * The Runner Operations this Agent Service process started, kept in memory.
 * An Operation is admitted on the current connection of the Computer TeamHub
 * places its Agent on; anything a Computer reports for an Operation this
 * process does not hold is acknowledged and dropped.
 */
export class RunnerOperations {
  readonly #operations = new Map<string, RunnerOperationState>();

  // Retired Operations whose inputs still await a closed receipt from the
  // Daemon. They hold no capacity or lease; only receipts are routed to them.
  readonly #awaitingInputReceipts = new Map<string, RunnerOperationState>();

  // Each Operation's model place, keyed by operation id, held until it retires.
  readonly #leases = new Map<string, ModelLease>();

  // The exact queue endpoint each Operation acquired its lease from, so
  // observations and yields stay on the same lane even if model catalogs shift.
  readonly #leaseEndpoints = new Map<string, ModelEndpoint>();

  // Reconstructible reservations only: TeamHub remains the durable Run queue.
  readonly #capacityReservations = new Map<
    string,
    {
      target: RunnerCapacityTarget;
      connection: ConnectedRunner;
      operationId?: string;
    }
  >();

  // Unaccepted Operations whose start was dispatched and locally cancelled
  // without a Daemon terminal. They keep BOTH their Context and ModelLease
  // fenced until reconnect reconciliation proves the Daemon is not running them
  // (or an identity-verified orphan terminal arrives, or stop grace expires).
  readonly #unconfirmedCancelledOperations = new Map<
    string,
    {
      readonly runnerId: string;
      readonly tenantId: string;
      readonly executionContextKey: string;
      readonly endpoint: ModelEndpoint;
      readonly assertIdentity: (
        value: ActiveOperation | OperationEnvelope,
      ) => void;
      readonly matchesIdentity: (
        value: ActiveOperation | OperationEnvelope,
      ) => boolean;
      lease?: ModelLease;
      readonly timer?: ReturnType<typeof setTimeout>;
    }
  >();

  // Aborts deferred non-delegated replay acquisitions when an unaccepted
  // Operation retires or reconciles onto a newer connection. Keyed with
  // connectionEpoch so a superseded reconciliation can never abort a newer
  // connection's active replay waiter.
  readonly #pendingReplayAborts = new Map<
    string,
    { readonly connectionEpoch: number; readonly controller: AbortController }
  >();

  #capacitySignal = capacitySignal();

  constructor(
    private readonly context: RunnerGatewayContext,
    private readonly owners: Pick<
      RunnerGatewayControllers,
      "connections" | "lifecycle" | "preparation" | "queue"
    >,
  ) {}

  // Every change that can free capacity or end a wait calls this.
  wakeCapacityWaiters(): void {
    const { notify } = this.#capacitySignal;
    this.#capacitySignal = capacitySignal();
    notify();
  }

  async acquireOperationCapacity(
    target: RunnerCapacityTarget,
    signal: AbortSignal,
    onQueueWait?: (queueAhead: number) => void,
  ): Promise<RunnerCapacityPermit> {
    let notifiedCapacityWait = false;
    for (;;) {
      signal.throwIfAborted();
      // Taken before any read, so a change during the reads still wakes us.
      const { changed } = this.#capacitySignal;
      const connection = this.owners
        .connections()
        .getConnection(target.runnerId);
      if (!isServingConnection(connection)) {
        // Waiting for capacity is not waiting for connectivity: an offline
        // Computer fails the Run visibly.
        throw new LocalComputerOfflineError(
          "Local Computer is offline or not yet reconciled",
        );
      }
      const sameContext = (other: RunnerCapacityTarget) =>
        other.runnerId === target.runnerId &&
        other.tenantId === target.tenantId &&
        other.executionContextKey === target.executionContextKey;
      const busy =
        this.activeOperations(target.runnerId).some(
          ({ start }) =>
            start.tenant_id === target.tenantId &&
            start.execution_context_key === target.executionContextKey,
        ) ||
        [...this.#unconfirmedCancelledOperations.values()].some(
          (entry) =>
            entry.runnerId === target.runnerId &&
            entry.tenantId === target.tenantId &&
            entry.executionContextKey === target.executionContextKey,
        ) ||
        [...this.#capacityReservations.values()].some(
          (reservation) =>
            !reservation.operationId && sameContext(reservation.target),
        );
      if (!busy) {
        if (notifiedCapacityWait) {
          onQueueWait?.(0);
        }
        const id = this.context.createId();
        this.#capacityReservations.set(id, { target, connection });
        return {
          id,
          release: () => {
            if (this.#capacityReservations.delete(id))
              this.wakeCapacityWaiters();
          },
        };
      }
      if (!notifiedCapacityWait) {
        notifiedCapacityWait = true;
        onQueueWait?.(1);
      }
      await waitForCapacityChange(changed, signal);
    }
  }

  async startOperation(
    target: RunnerOperationTarget,
  ): Promise<RunnerOperation> {
    // Readiness is checked once, after any capacity wait.
    const priority =
      target.priority ??
      new RunPriority(runPriorities[target.runKind ?? "chat"]);
    const signal = target.signal ?? new AbortController().signal;
    const waitSignal = target.preemptSignal
      ? AbortSignal.any([signal, target.preemptSignal])
      : signal;
    const permit =
      target.capacityPermit ??
      (await this.acquireOperationCapacity(
        target,
        waitSignal,
        target.onQueueWait,
      ));
    try {
      // Holding this Context excludes a second Operation in the same session.
      const endpoint = resolveQueueEndpoint(
        target.runnerId,
        target.request.runtime.type,
        target.request.runtime.model,
        this.owners.preparation().runtimeModelsForComputer(target.runnerId),
      );
      const lease = await this.owners.queue().acquire(
        endpoint,
        {
          priority,
          kind: target.runKind ?? "chat",
          key: target.request.run_context.execution_run_ref,
          affinity: JSON.stringify([
            "run",
            target.tenantId,
            target.agentId,
            target.executionContextKey,
            target.request.session.sessionId ?? target.request.session.threadId,
          ]),
        },
        waitSignal,
        target.onQueueWait,
      );
      try {
        if (target.beforeYieldResume) await target.beforeYieldResume();
        waitSignal.throwIfAborted();
        const reservation = this.#capacityReservations.get(permit.id);
        if (
          !reservation ||
          reservation.operationId ||
          reservation.target.runnerId !== target.runnerId ||
          reservation.target.agentId !== target.agentId ||
          reservation.target.executionContextKey !==
            target.executionContextKey ||
          reservation.connection !==
            this.owners.connections().getConnection(target.runnerId)
        ) {
          throw new RunnerGatewayError(
            "Operation capacity reservation is no longer valid",
          );
        }
        return await this.#startReservedOperation(
          { ...target, priority },
          permit.id,
          lease,
          endpoint,
        );
      } catch (error) {
        lease.release({ outcome: "not_sent" });
        throw error;
      }
    } finally {
      permit.release();
    }
  }

  /** The running Operations on an endpoint, and why each cannot yield, for
   * the log of a stalled interactive wait. */
  describeHolders(endpoint: ModelEndpoint): Record<string, unknown>[] {
    return this.activeOperations(endpoint.computerId)
      .filter((operation) =>
        sameModelEndpoint(this.#operationEndpoint(operation), endpoint),
      )
      .map((operation) => ({
        operation_id: operation.start.operation_id,
        execution_context_key: operation.start.execution_context_key,
        runtime_type: operation.start.runtime_type,
        priority: operation.priority,
        phase: operation.phase,
        ...(operation.phase === "waiting_background"
          ? {
              background_tools: operation.backgroundTools.map((tool) => ({
                call_id: tool.callId,
                tool_name: tool.toolName,
                started_at_unix_ms: tool.startedAtUnixMs,
              })),
            }
          : {}),
        yield_blocker: operation.yieldBlocker ?? null,
      }));
  }

  /** Interactive work waiting on the endpoint swaps out a lower Run there. */
  yieldFor(endpoint: ModelEndpoint, priority: number): void {
    if (this.owners.queue().isDelegated(endpoint)) return;
    yieldLowerRun(
      this.activeOperations(endpoint.computerId).filter(
        (operation) =>
          sameModelEndpoint(this.#operationEndpoint(operation), endpoint) &&
          !this.#leases.get(operation.start.operation_id)?.suspended,
      ),
      priority,
    );
  }

  /** Pins the reviewed Operation's place until its approval has settled. */
  borrowModelPlace(operationId: string | undefined, endpoint: ModelEndpoint) {
    if (!operationId) return undefined;
    const operation = this.#operations.get(operationId);
    if (
      operation &&
      sameModelEndpoint(this.#operationEndpoint(operation), endpoint)
    ) {
      const lease = this.#leases.get(operationId);
      const meta = delegatedLeaseMeta(lease);
      if (meta) {
        const currentEpoch = this.owners
          .connections()
          .getConnection(endpoint.computerId)?.connectionEpoch;
        if (
          !this.owners.queue().isDelegated(endpoint) ||
          (meta.connectionEpoch !== undefined &&
            currentEpoch !== meta.connectionEpoch)
        ) {
          return undefined;
        }
      }
      return lease?.borrow();
    }
    return undefined;
  }

  /**
   * Admits an Operation on the Computer's current connection. Admission needs
   * the ready Agent Runner of the placement TeamHub's registration row named
   * for this Run: the Runner's revision and the connection epoch fence the
   * Operation on the Computer, so a Runner or connection replaced later ends
   * it there.
   */
  async #startReservedOperation(
    target: RunnerOperationTarget,
    capacityPermitId: string,
    lease: ModelLease,
    leaseEndpoint: ModelEndpoint,
  ): Promise<RunnerOperation> {
    const model = this.owners
      .preparation()
      .requireEligibleRunner(target, target.request.runtime);
    const resolvedTarget = resolveOperationModel(target, model);
    const desiredRunner = this.owners.lifecycle().desiredAssertOperation(
      {
        computerId: resolvedTarget.runnerId,
        tenantId: resolvedTarget.tenantId,
        agentId: resolvedTarget.agentId,
        runtime: resolvedTarget.request.runtime,
        workspaceGrantId: resolvedTarget.workspaceGrantId,
      },
      model,
    );
    const connection = this.owners
      .connections()
      .getConnection(resolvedTarget.runnerId);
    if (!isServingConnection(connection)) {
      throw new RunnerGatewayError(
        `Runner "${resolvedTarget.runnerId}" is not ready`,
      );
    }
    if (!resolvedTarget.ownerActorId) {
      throw new RunnerGatewayError("Operation target lacks the Computer owner");
    }
    const reservation = this.#capacityReservations.get(capacityPermitId);
    if (!reservation)
      throw new RunnerGatewayError(
        "Operation reservation was released before admission",
      );
    const delegatedMeta = delegatedLeaseMeta(lease);
    if (
      delegatedMeta &&
      (!this.owners.queue().isDelegated(leaseEndpoint) ||
        delegatedMeta.connectionEpoch !== connection.connectionEpoch)
    ) {
      throw new RunnerGatewayError(
        "Delegated model lease no longer matches the current Runner connection",
      );
    }
    const targetForDaemon = filterOperationTargetForDaemon(
      resolvedTarget,
      connection.hello.daemon_version,
    );
    const operation: RunnerOperationState = new RunnerOperationState({
      target: targetForDaemon,
      connectionEpoch: connection.connectionEpoch,
      runnerRevision: desiredRunner.runnerRevision,
      createId: this.context.createId,
      send: (command) =>
        this.owners.connections().sendToCurrentRunner(
          command,
          command.type === "operation.input"
            ? async (write) => {
                if (operation.shouldSendReconnectCommand(command)) write();
              }
            : undefined,
        ),
      cancelTimeoutMs: this.context.operationCancelTimeoutMs,
      yieldDeadlineMs: this.context.operationYieldDeadlineMs,
      stoppedTaskGraceMs: this.context.stoppedTaskGraceMs,
      permissionReviewTimeoutMs: this.context.permissionReviewTimeoutMs,
      runtimeHookTimeoutMs: this.context.runtimeHookTimeoutMs,
      supportsScheduling: this.owners
        .connections()
        .supportsSchedulingMetadata(
          resolvedTarget.runnerId,
          connection.connectionEpoch,
        ),
      onSchedulingChange: () => this.#schedulingChanged(operation),
      runtimeAssignment: {
        registrationId: desiredRunner.registrationId,
        assignmentRevision: desiredRunner.assignmentRevision,
      },
    });
    this.#operations.set(operation.start.operation_id, operation);
    this.#leases.set(operation.start.operation_id, lease);
    this.#leaseEndpoints.set(operation.start.operation_id, leaseEndpoint);
    reservation.operationId = operation.start.operation_id;
    const prepare = operation.prepareCommand();
    try {
      if (prepare) await this.owners.connections().send(connection, prepare);
      // Admission was validated against this exact connection.
      await this.owners.connections().send(connection, operation.start);
    } catch (error) {
      if (prepare) retireOperationPreparation(connection, prepare);
      this.#operations.delete(operation.start.operation_id);
      this.#releaseLease(operation, "not_sent");
      if (reservation.operationId === operation.start.operation_id)
        reservation.operationId = undefined;
      this.wakeCapacityWaiters();
      throw error;
    }
    this.#recordRunOperation(operation);
    return operation.handle();
  }

  /**
   * Records a run.start Operation on its Run, the Runtime turn it started, and
   * its usage once it ends. Message activities and usage totals read the
   * record; the Run's own outcome never waits for it.
   */
  #recordRunOperation(operation: RunnerOperationState): void {
    const record = this.context.options.recordRunOperation;
    const epoch = operation.epoch;
    if (!record || !epoch || operation.start.request.kind !== "run.start")
      return;
    const usage = operation.terminal ? operation.usage : undefined;
    if (operation.terminal && !usage) return;
    // The turn goes with run.started and usage goes alone, so a TeamHub
    // that rejects the turn field during a rolling deploy still lands usage.
    const turnId = operation.terminal ? undefined : operation.turnId;
    void record({
      contextKey: operation.start.execution_context_key,
      epoch,
      runId: operation.start.request.run_context.execution_run_ref,
      operationId: operation.start.operation_id,
      runtimeType: operation.start.runtime_type,
      ...(turnId ? { turnId } : {}),
      ...(usage ? { usage } : {}),
    }).catch((error: unknown) =>
      logAgentEvent("warn", "runner.operation.record_failed", {
        operationId: operation.start.operation_id,
        terminal: operation.terminal,
        error,
      }),
    );
  }

  // One invalid event must not close every later connection: the Daemon
  // would replay it on each one. A frame whose identity matches a known
  // Operation fails that Operation; either way it is acknowledged. An invalid
  // display event of a running Operation is dropped instead: the Run goes on
  // and the Room keeps the last valid status.
  async receiveInvalidOperation(
    connection: ConnectedRunner,
    { frame, details }: InvalidOperationFrame,
  ): Promise<void> {
    this.owners.connections().assertCurrentConnection(connection);
    if (frame.runner_id !== connection.runnerId) {
      throw new RunnerGatewayProtocolError("Invalid Runner Gateway envelope");
    }
    const operation = this.#operations.get(frame.operation_id);
    operation?.assertIdentity(frame);
    const event = invalidEvent(frame);
    if (
      operation &&
      !operation.terminal &&
      event &&
      DISPLAY_EVENT_TYPES.has(event.kind)
    ) {
      const acknowledgement = await operation.receiveUnapplied(frame);
      logAgentEvent("error", "runner.operation.invalid_display_event_dropped", {
        runnerId: connection.runnerId,
        operationId: frame.operation_id,
        sequence: frame.seq,
        eventKind: event.kind,
        eventFields: event.fields,
        schemaErrors: details,
      });
      await this.owners.connections().send(connection, acknowledgement);
      return;
    }
    const failedActive = operation?.terminal === false;
    if (operation) {
      await operation.failInvalidEvent(frame.seq);
      this.#retireOperation(operation);
    }
    logAgentEvent("error", "runner.operation.invalid_event_rejected", {
      runnerId: connection.runnerId,
      operationId: frame.operation_id,
      eventType: frame.type,
      eventKind: event?.kind,
      eventFields: event?.fields,
      sequence: frame.seq,
      failedActiveOperation: failedActive,
      schemaErrors: details,
    });
    await this.owners
      .connections()
      .send(
        connection,
        acknowledgeDroppedOperationEvent(frame, this.context.createId()),
      );
  }

  /**
   * Synchronously converts pass-through delegated leases on retained active,
   * cancelling, suspended, or fenced operations into real Node ModelQueue
   * leases as soon as a replacement connection is registered (BEFORE welcome
   * completes), eliminating any window where external model calls can slip
   * ahead of retained Daemon work during reconciliation.
   *
   * Note on suspended (`waiting_background`) operations: per ModelQueue's
   * background-suspension semantics, adopted suspended leases increment
   * `state.suspended` rather than holding an active inference slot while
   * waiting on background tools, and queue in Node ModelQueue upon `resume()`.
   */
  adoptRetainedLeasesOnReconnect(connection: ConnectedRunner): void {
    const retainedByDaemon = new Set(
      connection.reportedActiveOperations.map(
        (operation) => operation.operation_id,
      ),
    );
    for (const [operationId, entry] of this.#unconfirmedCancelledOperations) {
      if (entry.runnerId !== connection.runnerId) continue;
      const retained = connection.reportedActiveOperations.some(
        (active) =>
          active.operation_id === operationId && entry.matchesIdentity(active),
      );
      if (!retained) continue;
      const meta = delegatedLeaseMeta(entry.lease);
      if (!meta) continue;
      if (!this.owners.queue().isDelegated(entry.endpoint)) {
        const oldLease = entry.lease;
        entry.lease = this.owners.queue().adoptRetained(entry.endpoint, {
          priority: INTERACTIVE_PRIORITY,
          kind: "chat",
          key: operationId,
        });
        oldLease?.release({ outcome: "rebound" });
      } else if (meta.connectionEpoch !== connection.connectionEpoch) {
        const oldLease = entry.lease;
        entry.lease = createDelegatedModelLease(
          new AbortController().signal,
          undefined,
          {
            endpoint: entry.endpoint,
            connectionEpoch: connection.connectionEpoch,
          },
        );
        oldLease?.release({ outcome: "rebound" });
      }
    }
    for (const operation of this.retainedOperations(connection.runnerId)) {
      if (operation.terminal) continue;
      const opId = operation.start.operation_id;
      const isRetained = operation.accepted || retainedByDaemon.has(opId);
      if (!isRetained) continue;
      const lease = this.#leases.get(opId);
      const meta = delegatedLeaseMeta(lease);
      if (!meta) continue;
      const endpoint = this.#operationEndpoint(operation);
      if (!this.owners.queue().isDelegated(endpoint)) {
        const isSuspended = Boolean(
          lease?.suspended || operation.phase === "waiting_background",
        );
        const adopted = this.owners.queue().adoptRetained(
          endpoint,
          {
            priority: operation.priority,
            kind: "chat",
            key: operation.start.request.run_context.execution_run_ref,
            affinity: JSON.stringify([
              "run",
              operation.start.tenant_id,
              operation.start.agent_id,
              operation.start.execution_context_key,
              operation.start.request.session.sessionId ??
                operation.start.request.session.threadId,
            ]),
          },
          { suspended: isSuspended },
        );
        this.#leases.set(opId, adopted);
        lease?.release({ outcome: "rebound" });
      } else if (meta.connectionEpoch !== connection.connectionEpoch) {
        const refreshed = createDelegatedModelLease(
          new AbortController().signal,
          undefined,
          {
            endpoint,
            connectionEpoch: connection.connectionEpoch,
          },
        );
        if (lease?.suspended) refreshed.suspend();
        this.#leases.set(opId, refreshed);
        lease?.release({ outcome: "rebound" });
      }
    }
  }

  /**
   * Synchronously converts pass-through delegated leases on live operations
   * and unconfirmed cancellation fences into real Node ModelQueue leases when
   * a connected Computer transitions `local_queue_delegation` from true -> false
   * mid-connection, preventing new Node-queued calls from bypassing live work.
   */
  rebindDelegatedLeasesOnDelegationDisabled(connection: ConnectedRunner): void {
    for (const [operationId, entry] of this.#unconfirmedCancelledOperations) {
      if (entry.runnerId !== connection.runnerId) continue;
      const meta = delegatedLeaseMeta(entry.lease);
      if (!meta || this.owners.queue().isDelegated(entry.endpoint)) continue;
      const oldLease = entry.lease;
      entry.lease = this.owners.queue().adoptRetained(entry.endpoint, {
        priority: INTERACTIVE_PRIORITY,
        kind: "chat",
        key: operationId,
      });
      oldLease?.release({ outcome: "rebound" });
    }
    for (const operation of this.retainedOperations(connection.runnerId)) {
      if (operation.terminal) continue;
      const opId = operation.start.operation_id;
      // An unaccepted operation already waiting in #replayUnacceptedAfterNonDelegatedAcquire
      // is queued to acquire a real Node ModelQueue slot itself; adopting a slot
      // for it here would occupy the lane behind its own pending acquire and deadlock.
      if (this.#pendingReplayAborts.has(opId)) continue;
      const lease = this.#leases.get(opId);
      const meta = delegatedLeaseMeta(lease);
      if (!meta) continue;
      const endpoint = this.#operationEndpoint(operation);
      if (this.owners.queue().isDelegated(endpoint)) continue;
      const isSuspended = Boolean(
        lease?.suspended || operation.phase === "waiting_background",
      );
      const adopted = this.owners.queue().adoptRetained(
        endpoint,
        {
          priority: operation.priority,
          kind: "chat",
          key: operation.start.request.run_context.execution_run_ref,
          affinity: JSON.stringify([
            "run",
            operation.start.tenant_id,
            operation.start.agent_id,
            operation.start.execution_context_key,
            operation.start.request.session.sessionId ??
              operation.start.request.session.threadId,
          ]),
        },
        { suspended: isSuspended },
      );
      this.#leases.set(opId, adopted);
      lease?.release({ outcome: "rebound" });
    }
  }

  /**
   * Runs once the connection's Agent Runners match the registration rows.
   * Operations of an Agent no longer placed on this Computer end here and
   * are cancelled there; the others resume by operation_id. An Operation the
   * Computer reports that this process does not hold is cancelled.
   */
  async completeOperationReconciliation(
    connection: ConnectedRunner,
  ): Promise<void> {
    this.owners.connections().assertCurrentConnection(connection);
    if (!connection.operationReconciled) {
      const abandoned = new Set<string>();
      for (const operation of this.retainedOperations(connection.runnerId)) {
        this.owners.connections().assertCurrentConnection(connection);
        if (
          operation.terminal ||
          this.owners
            .lifecycle()
            .places(
              connection.runnerId,
              operation.start.tenant_id,
              operation.start.agent_id,
            )
        )
          continue;
        await operation.abandon(
          "agent_moved",
          "The Agent no longer runs on this Computer",
        );
        abandoned.add(operation.start.operation_id);
        this.#retireOperation(operation);
      }
      this.owners.connections().assertCurrentConnection(connection);
      const retainedByDaemon = new Set(
        connection.reportedActiveOperations.map(
          (operation) => operation.operation_id,
        ),
      );
      // 1. Reconcile unconfirmed cancelled fences: clear authoritatively absent
      //    entries and ensure any retained fences/operations have adopted real
      //    Node ModelQueue leases (idempotent with #replaceConnection adoption).
      let clearedUnconfirmedFence = false;
      for (const [operationId, entry] of this.#unconfirmedCancelledOperations) {
        if (entry.runnerId !== connection.runnerId) continue;
        const retained = connection.reportedActiveOperations.some(
          (active) =>
            active.operation_id === operationId &&
            entry.matchesIdentity(active),
        );
        if (!retained) {
          this.#clearUnconfirmedCancelFence(operationId, "reconciled_absent");
          clearedUnconfirmedFence = true;
        }
      }
      if (clearedUnconfirmedFence) this.wakeCapacityWaiters();
      this.adoptRetainedLeasesOnReconnect(connection);

      const retainedOps = this.retainedOperations(connection.runnerId);
      // 2. Reconcile commands: retained/accepted ops and already-admitted ops
      //    replay immediately (revalidating connection ownership and command
      //    liveness before every async write); unaccepted fresh starts whose
      //    delegated lease cannot carry onto a non-delegated legacy connection
      //    MUST acquire a real Node ModelQueue slot before replaying start.
      for (const operation of retainedOps) {
        this.owners.connections().assertCurrentConnection(connection);
        if (operation.terminal) continue;
        const opId = operation.start.operation_id;
        const wasTerminal = operation.terminal;
        const isRetained = retainedByDaemon.has(opId);
        const lease = this.#leases.get(opId);
        const meta = delegatedLeaseMeta(lease);
        const endpoint = this.#operationEndpoint(operation);
        if (
          !operation.accepted &&
          !isRetained &&
          !operation.cancelling &&
          meta &&
          !this.owners.queue().isDelegated(endpoint)
        ) {
          void this.#replayUnacceptedAfterNonDelegatedAcquire(
            connection,
            operation,
            endpoint,
          );
          continue;
        }
        if (
          meta &&
          this.owners.queue().isDelegated(endpoint) &&
          meta.connectionEpoch !== connection.connectionEpoch
        ) {
          const refreshed = createDelegatedModelLease(
            new AbortController().signal,
            undefined,
            {
              endpoint,
              connectionEpoch: connection.connectionEpoch,
            },
          );
          if (lease?.suspended) refreshed.suspend();
          this.#leases.set(opId, refreshed);
          lease?.release({ outcome: "rebound" });
        }
        const supportsScheduling = this.owners
          .connections()
          .supportsSchedulingMetadata(
            connection.runnerId,
            connection.connectionEpoch,
          );
        for (const command of operation.reconnectCommands({
          connectionEpoch: connection.connectionEpoch,
          retainedByDaemon: isRetained,
          supportsScheduling,
        })) {
          this.owners.connections().assertCurrentConnection(connection);
          if (!operation.shouldSendReconnectCommand(command)) continue;
          const guardWrite: RunnerGatewayWriteGuard | undefined =
            command.type === "operation.input"
              ? async (write) => {
                  if (
                    connection.connected &&
                    this.owners
                      .connections()
                      .isCurrentConnection(
                        connection.runnerId,
                        connection.connectionEpoch,
                      ) &&
                    operation.shouldSendReconnectCommand(command)
                  ) {
                    write();
                  }
                }
              : undefined;
          await this.owners.connections().send(connection, command, guardWrite);
        }
        // An unaccepted start past its re-send bound or cleanly cancelled ends here.
        if (!wasTerminal && operation.terminal)
          this.#retireOperation(operation);
      }
      for (const orphan of connection.reportedActiveOperations) {
        this.owners.connections().assertCurrentConnection(connection);
        if (
          !this.#operations.has(orphan.operation_id) &&
          !abandoned.has(orphan.operation_id)
        ) {
          await this.owners
            .connections()
            .send(
              connection,
              createOrphanCancel(orphan, this.context.createId()),
            );
        }
      }
      connection.operationReconciled = true;
    }
    this.owners.connections().assertCurrentConnection(connection);
    // Later Agent Runner changes call this again; the Computer is already ready.
    if (connection.phase === "ready") return;
    // Disconnect drops queued resumes. Try them again before new work can take a slot.
    const active = this.activeOperations(connection.runnerId).sort(
      (a, b) => a.priority - b.priority,
    );
    for (const operation of active) {
      if (operation.phase === "running" && !operation.cancelling) {
        void this.#resumeModelLease(operation);
      }
    }
    await this.context.computerRegistry?.touch(connection.runnerId, {
      status: "online",
      seenAt: new Date().toISOString(),
      activeOperations: this.activeOperations(connection.runnerId).length,
    });
    connection.phase = "ready";
    this.owners.connections().notifyLocalComputerReady(connection.runnerId);
    await this.owners.connections().send(connection, {
      type: "runner.reconciled",
      protocol_version: connection.hello.protocol_version,
      runner_id: connection.runnerId,
      connection_epoch: connection.connectionEpoch,
    });
    this.owners.connections().armHeartbeat(connection);
  }

  retainedOperations(runnerId: string): RunnerOperationState[] {
    return [...this.#operations.values()].filter(
      (operation) => operation.start.runner_id === runnerId,
    );
  }

  activeOperations(runnerId: string): RunnerOperationState[] {
    return this.retainedOperations(runnerId).filter(
      (operation) => !operation.terminal,
    );
  }

  /**
   * The Computer's connection closed or was replaced. A receipt answers on
   * the connection that carried its input, and a terminal Operation never
   * resends one, so its inputs still awaiting a receipt are uncertain now.
   */
  expireInputReceipts(runnerId: string): void {
    for (const operation of this.#awaitingInputReceipts.values())
      if (operation.start.runner_id === runnerId)
        operation.expireInputReceipts();
  }

  /** A Run that has just become able to yield, or whose yield is overdue,
   * lets the work waiting on its endpoint ask again. */
  #recheckYields(operation: RunnerOperationState): void {
    this.owners
      .queue()
      .recheckInteractiveWait(this.#operationEndpoint(operation));
    this.wakeCapacityWaiters();
  }

  #schedulingChanged(operation: RunnerOperationState): void {
    if (operation.terminal) this.#retireOperation(operation);
    else this.#recheckYields(operation);
  }

  #retireOperation(operation: RunnerOperationState): void {
    const operationId = operation.start.operation_id;
    if (this.#operations.get(operationId) !== operation) {
      return;
    }
    this.#pendingReplayAborts.get(operationId)?.controller.abort();
    this.#pendingReplayAborts.delete(operationId);
    const holdFence = operation.unconfirmedLocalCancel;
    let fencedLease: ModelLease | undefined;
    if (holdFence) {
      fencedLease = this.#leases.get(operationId);
      const endpoint = this.#operationEndpoint(operation);
      const timer = setTimeout(() => {
        if (
          this.#clearUnconfirmedCancelFence(operationId, "stop_unconfirmed")
        ) {
          this.wakeCapacityWaiters();
        }
      }, this.context.stoppedTaskGraceMs);
      timer.unref?.();
      this.#unconfirmedCancelledOperations.set(operationId, {
        runnerId: operation.start.runner_id,
        tenantId: operation.start.tenant_id,
        executionContextKey: operation.start.execution_context_key,
        endpoint,
        assertIdentity: (frame) => operation.assertIdentity(frame),
        matchesIdentity: (frame) => operation.matchesIdentity(frame),
        ...(fencedLease ? { lease: fencedLease } : {}),
        timer,
      });
    }
    // A terminal Operation no longer counts against capacity (unless fenced
    // above as an unconfirmed local cancellation of a dispatched start).
    this.wakeCapacityWaiters();
    this.#recordRunOperation(operation);
    const prepare = operation.prepareCommand();
    const connection = this.owners
      .connections()
      .getConnection(operation.start.runner_id);
    // Preparation can finish after the terminal wins the transport race.
    // Keep only its authenticated identity; the terminal owns measurement.
    if (prepare && connection) retireOperationPreparation(connection, prepare);
    this.#operations.delete(operationId);
    if (holdFence && fencedLease) {
      // Lease ownership transferred to #unconfirmedCancelledOperations until
      // reconnect confirms absence, orphan terminal arrives, or grace expires.
      this.#leases.delete(operationId);
      this.#leaseEndpoints.delete(operationId);
    } else {
      this.#releaseLease(
        operation,
        operation.yielded ? "yielded" : (operation.outcomeType ?? "retired"),
      );
    }
    const receipts = operation.inputReceipts();
    if (receipts) {
      this.#awaitingInputReceipts.set(operationId, operation);
      void receipts.then(() => {
        if (this.#awaitingInputReceipts.get(operationId) === operation)
          this.#awaitingInputReceipts.delete(operationId);
      });
    }
  }

  #releaseLease(operation: RunnerOperationState, outcome: string): void {
    const operationId = operation.start.operation_id;
    const usage = operation.usage;
    const failureCode = operation.failureCode;
    if (failureCode && OVERLOAD_FAILURES.has(failureCode))
      this.owners.queue().observe(this.#operationEndpoint(operation), {
        type: "overload",
        reason: failureCode === "rate_limited" ? "rate_limit" : "transient",
      });
    this.#leases.get(operationId)?.release({
      outcome,
      ...(usage ? { usage } : {}),
    });
    this.#leases.delete(operationId);
    this.#leaseEndpoints.delete(operationId);
  }

  #clearUnconfirmedCancelFence(operationId: string, outcome: string): boolean {
    const fenced = this.#unconfirmedCancelledOperations.get(operationId);
    if (!fenced) return false;
    this.#unconfirmedCancelledOperations.delete(operationId);
    clearTimeout(fenced.timer);
    fenced.lease?.release({ outcome });
    return true;
  }

  async #replayUnacceptedAfterNonDelegatedAcquire(
    connection: ConnectedRunner,
    operation: RunnerOperationState,
    endpoint: ModelEndpoint,
  ): Promise<void> {
    const operationId = operation.start.operation_id;
    // Reject obsolete reconciliation before touching replay ownership so a
    // superseded connection can never abort a newer connection's active waiter.
    if (
      !connection.connected ||
      !this.owners
        .connections()
        .isCurrentConnection(connection.runnerId, connection.connectionEpoch)
    ) {
      return;
    }
    const existingWaiter = this.#pendingReplayAborts.get(operationId);
    if (
      existingWaiter &&
      existingWaiter.connectionEpoch > connection.connectionEpoch
    ) {
      return;
    }
    existingWaiter?.controller.abort();
    const replayAbort = new AbortController();
    const waiterEntry = {
      connectionEpoch: connection.connectionEpoch,
      controller: replayAbort,
    };
    this.#pendingReplayAborts.set(operationId, waiterEntry);
    const waitSignal = AbortSignal.any([
      connection.disconnectSignal,
      replayAbort.signal,
    ]);
    try {
      const replacement = await this.owners.queue().acquire(
        endpoint,
        {
          priority: operation.priority,
          kind: "chat",
          key: operation.start.request.run_context.execution_run_ref,
          affinity: JSON.stringify([
            "run",
            operation.start.tenant_id,
            operation.start.agent_id,
            operation.start.execution_context_key,
            operation.start.request.session.sessionId ??
              operation.start.request.session.threadId,
          ]),
        },
        waitSignal,
      );
      const repMeta = delegatedLeaseMeta(replacement);
      if (
        !connection.connected ||
        !this.owners
          .connections()
          .isCurrentConnection(
            connection.runnerId,
            connection.connectionEpoch,
          ) ||
        operation.terminal ||
        this.#operations.get(operationId) !== operation ||
        (repMeta &&
          (!this.owners.queue().isDelegated(endpoint) ||
            repMeta.connectionEpoch !== connection.connectionEpoch))
      ) {
        replacement.release({ outcome: "not_sent" });
        return;
      }
      const supportsScheduling = this.owners
        .connections()
        .supportsSchedulingMetadata(
          connection.runnerId,
          connection.connectionEpoch,
        );
      if (operation.cancelling) {
        replacement.release({ outcome: "not_sent" });
        operation.reconnectCommands({
          connectionEpoch: connection.connectionEpoch,
          retainedByDaemon: false,
          supportsScheduling,
        });
        if (operation.terminal) this.#retireOperation(operation);
        return;
      }
      const oldLease = this.#leases.get(operationId);
      this.#leases.set(operationId, replacement);
      oldLease?.release({ outcome: "rebound" });
      const wasTerminal = operation.terminal;
      try {
        for (const command of operation.reconnectCommands({
          connectionEpoch: connection.connectionEpoch,
          retainedByDaemon: false,
          supportsScheduling,
        })) {
          if (
            !connection.connected ||
            !this.owners
              .connections()
              .isCurrentConnection(
                connection.runnerId,
                connection.connectionEpoch,
              )
          ) {
            return;
          }
          if (!operation.shouldSendReconnectCommand(command)) continue;
          const guardWrite: RunnerGatewayWriteGuard | undefined =
            command.type === "operation.input"
              ? async (write) => {
                  if (
                    connection.connected &&
                    this.owners
                      .connections()
                      .isCurrentConnection(
                        connection.runnerId,
                        connection.connectionEpoch,
                      ) &&
                    operation.shouldSendReconnectCommand(command)
                  ) {
                    write();
                  }
                }
              : undefined;
          await this.owners.connections().send(connection, command, guardWrite);
        }
      } catch (sendError) {
        // Transport write failed after acquiring the replacement lease: tear
        // down the broken connection so gateway availability clears and the
        // next reconnect reconciles uncertain execution ownership cleanly.
        logAgentEvent("warn", "runner.operation.deferred_replay_send_failed", {
          operation_id: operationId,
          computer_id: connection.runnerId,
          connection_epoch: connection.connectionEpoch,
          error: sendError,
        });
        if (connection.connected) {
          this.owners.connections().disconnect(connection);
        }
        return;
      }
      if (!wasTerminal && operation.terminal) {
        this.#retireOperation(operation);
      }
    } catch (error) {
      if (
        error instanceof LocalComputerOfflineError ||
        replayAbort.signal.aborted ||
        connection.disconnectSignal.aborted
      ) {
        return;
      }
      logAgentEvent("warn", "runner.operation.model_lease_reacquire_failed", {
        operation_id: operationId,
        error,
      });
    } finally {
      if (this.#pendingReplayAborts.get(operationId) === waiterEntry) {
        this.#pendingReplayAborts.delete(operationId);
      }
    }
  }

  async #resumeModelLease(operation: RunnerOperationState): Promise<void> {
    if (operation.terminal || operation.cancelling) return;
    const operationId = operation.start.operation_id;
    try {
      await this.#leases.get(operationId)?.resume(undefined, (queueAhead) => {
        operation.pushLeaseQueueStatus(queueAhead);
      });
      if (!operation.terminal && !operation.cancelling) {
        operation.clearLeaseQueueStatus();
      }
    } catch (error) {
      if (error instanceof LocalComputerOfflineError) return;
      logAgentEvent("warn", "runner.operation.model_lease_resume_failed", {
        operation_id: operationId,
        error,
      });
    }
  }

  /** A hello must report this process's Operations (including retired
   * unconfirmed cancellation fences) with their own exact identity. */
  validateReconciliationInventory(hello: RunnerHello): void {
    for (const active of hello.active_operations) {
      this.#operations.get(active.operation_id)?.assertIdentity(active);
      const fenced = this.#unconfirmedCancelledOperations.get(
        active.operation_id,
      );
      if (fenced && fenced.runnerId === hello.runner_id) {
        fenced.assertIdentity(active);
      }
    }
  }

  async receiveOperation(
    connection: ConnectedRunner,
    envelope: Extract<DaemonToAgentEnvelope, { operation_id: string }>,
  ): Promise<void> {
    if (
      envelope.type === "operation.input_result" &&
      envelope.outcome === "closed"
    ) {
      // An input closed by an Operation this process no longer holds needs
      // no answer.
      await (
        this.#operations.get(envelope.operation_id) ??
        this.#awaitingInputReceipts.get(envelope.operation_id)
      )?.receiveClosedInput(envelope);
      return;
    }
    if (envelope.type === "prepared") {
      const operation = this.#operations.get(envelope.operation_id);
      if (!operation) {
        const retired = connection.retiredOperationPreparations.get(
          envelope.operation_id,
        );
        if (retired) {
          if (!operationPreparedMatches(retired, envelope)) {
            throw new RunnerGatewayProtocolError(
              "Runner emitted an unmatched Operation MCP prepare outcome",
            );
          }
          return;
        }
        throw new RunnerGatewayProtocolError(
          "Runner MCP prepare outcome targets an unknown operation",
        );
      }
      await operation.receivePrepared(envelope);
      return;
    }
    const operation = this.#operations.get(envelope.operation_id);
    if (!operation || operation.start.runner_id !== connection.runnerId) {
      if (isTerminalEnvelope(envelope)) {
        const fenced = this.#unconfirmedCancelledOperations.get(
          envelope.operation_id,
        );
        if (
          fenced &&
          fenced.runnerId === connection.runnerId &&
          fenced.matchesIdentity(envelope)
        ) {
          this.#clearUnconfirmedCancelFence(
            envelope.operation_id,
            envelope.type,
          );
          this.wakeCapacityWaiters();
        }
      }
      logAgentEvent("warn", "runner.operation.late_event_dropped", {
        runnerId: connection.runnerId,
        operationId: envelope.operation_id,
        agentId: envelope.agent_id,
        eventType: envelope.type,
        sequence: envelope.seq,
      });
      await this.owners
        .connections()
        .send(
          connection,
          acknowledgeDroppedOperationEvent(envelope, this.context.createId()),
        );
      return;
    }
    const wasYieldable = operation.yieldBlocker === undefined;
    const previousPhase = operation.phase;
    const acknowledgement = await operation.receive(envelope);
    if (!operation.terminal && operation.phase !== previousPhase) {
      const lease = this.#leases.get(operation.start.operation_id);
      if (operation.phase === "waiting_background") {
        lease?.suspend();
      } else if (!operation.cancelling) {
        // The terminal event can free a place while the lease is waiting.
        void this.#resumeModelLease(operation);
      }
    }
    if (
      envelope.type === "operation.event" &&
      envelope.event.type === "model.responded"
    )
      this.#observeModelResponse(operation, envelope.event);
    // The turn is recorded as soon as it starts, so a live Run's activities
    // can already read it.
    if (
      envelope.type === "operation.event" &&
      envelope.event.type === "run.started" &&
      operation.turnId !== undefined &&
      !operation.terminal
    )
      this.#recordRunOperation(operation);
    if (
      !operation.terminal &&
      !wasYieldable &&
      operation.yieldBlocker === undefined
    )
      this.#recheckYields(operation);
    if (operation.terminal) this.#retireOperation(operation);
    if (acknowledgement)
      await this.owners.connections().send(connection, acknowledgement);
  }

  /** Time to the first item covers queueing and prompt processing, which is
   * where a busy endpoint shows; later items depend on what the model wrote.
   * Work counts only fresh prompt tokens: a hosted model writes its prompt
   * cache at no visible cost, and local servers report no cache writes. */
  #observeModelResponse(
    operation: RunnerOperationState,
    response: ModelResponded,
  ): void {
    if (response.first_item_at_unix_ms === undefined) return;
    this.owners.queue().observe(this.#operationEndpoint(operation), {
      type: "latency",
      source: "run",
      latencyMs: response.first_item_at_unix_ms - response.started_at_unix_ms,
      // The report arrives once the whole response is written.
      endedMsAgo: Math.max(
        0,
        response.responded_at_unix_ms - response.first_item_at_unix_ms,
      ),
      workTokens: response.usage.input,
    });
  }

  #operationEndpoint(operation: RunnerOperationState): ModelEndpoint {
    return (
      this.#leaseEndpoints.get(operation.start.operation_id) ??
      operationEndpoint(operation)
    );
  }

  getOperation(operationId: string): RunnerOperationState | undefined {
    return this.#operations.get(operationId);
  }

  allOperations(): IterableIterator<RunnerOperationState> {
    return this.#operations.values();
  }
}

const capacitySignal = (): CapacitySignal => {
  let notify!: () => void;
  const changed = new Promise<void>((resolve) => {
    notify = resolve;
  });
  return { changed, notify };
};

// A missed wake costs at most this long.
const CAPACITY_RECHECK_INTERVAL_MS = 5_000;

const waitForCapacityChange = (
  changed: Promise<void>,
  signal: AbortSignal,
): Promise<void> =>
  new Promise<void>((resolve, reject) => {
    if (signal.aborted) {
      reject(signal.reason);
      return;
    }
    const finish = () => {
      clearTimeout(timer);
      signal.removeEventListener("abort", abort);
    };
    const abort = () => {
      finish();
      reject(signal.reason);
    };
    const timer = setTimeout(() => {
      finish();
      resolve();
    }, CAPACITY_RECHECK_INTERVAL_MS);
    signal.addEventListener("abort", abort, { once: true });
    void changed.then(() => {
      finish();
      resolve();
    });
  });

const MAX_RETIRED_OPERATION_PREPARATIONS = 1_024;

const retireOperationPreparation = (
  connection: ConnectedRunner,
  prepare: OperationPrepare,
): void => {
  const retired = connection.retiredOperationPreparations;
  if (
    retired.size >= MAX_RETIRED_OPERATION_PREPARATIONS &&
    !retired.has(prepare.operation_id)
  ) {
    const oldestOperationId = retired.keys().next().value;
    if (oldestOperationId !== undefined) retired.delete(oldestOperationId);
  }
  retired.set(prepare.operation_id, {
    commandId: prepare.command_id,
    identity: operationMCPPrepareIdentity(prepare),
  });
};

const operationPreparedMatches = (
  prepare: RetiredOperationPreparation,
  outcome: OperationPrepared,
): boolean =>
  outcome.command_id === prepare.commandId &&
  outcome.prepare_command_id === prepare.commandId &&
  isDeepStrictEqual(operationMCPPrepareIdentity(outcome), prepare.identity);

export const operationMCPPrepareIdentity = (
  value: OperationPrepare | OperationPrepared,
) => ({
  protocol_version: value.protocol_version,
  host_access: value.host_access,
  tenant_id: value.tenant_id,
  registration_id: value.registration_id,
  assignment_revision: value.assignment_revision,
  runner_id: value.runner_id,
  execution_context_key: value.execution_context_key,
  runtime_instance_id: value.runtime_instance_id,
  context_view_ref: value.context_view_ref,
  agent_id: value.agent_id,
  operation_id: value.operation_id,
  connection_epoch: value.connection_epoch,
  runner_revision: value.runner_revision,
  generation: value.generation,
  execution_lease_id: value.execution_lease_id,
  workspace_grant_id: value.workspace_grant_id,
  runtime_type: value.runtime_type,
});

function operationEndpoint(operation: RunnerOperationState): ModelEndpoint {
  const model = operation.start.request.runtime.model;
  return {
    computerId: operation.start.runner_id,
    runtimeType: operation.start.runtime_type,
    ...(model ? { model } : {}),
  };
}

/**
 * Asks the lowest-priority Run below priority that can yield to do so. One
 * yield at a time: the place it frees goes to the waiter that asked.
 */
function yieldLowerRun(
  operations: readonly RunnerOperationState[],
  priority: number,
): void {
  if (operations.some((operation) => operation.yielding)) return;
  const lower = operations
    .filter((operation) => operation.priority > priority)
    .sort((a, b) => b.priority - a.priority);
  for (const operation of lower) if (operation.requestYield()) return;
}

function filterOperationTargetForDaemon(
  target: RunnerOperationTarget,
  daemonVersion: string,
): RunnerOperationTarget {
  const stripStopHook =
    !isComputerVersionAtLeast(
      daemonVersion,
      FIRST_STOP_HOOK_COMPUTER_VERSION,
    ) && target.request.run_context.stop_hook !== undefined;
  const stripPreviousSession =
    !isComputerVersionAtLeast(
      daemonVersion,
      FIRST_PREVIOUS_SESSION_COMPUTER_VERSION,
    ) && target.request.previous_session !== undefined;
  if (!stripStopHook && !stripPreviousSession) {
    return target;
  }
  const filteredRequest = { ...target.request };
  if (stripStopHook) {
    const filteredRunContext = { ...filteredRequest.run_context };
    delete filteredRunContext.stop_hook;
    filteredRequest.run_context = filteredRunContext;
  }
  if (stripPreviousSession) {
    delete filteredRequest.previous_session;
  }
  return {
    ...target,
    request: filteredRequest,
  };
}
