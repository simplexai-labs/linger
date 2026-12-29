import { runPriorities, RunPriority, type RunKind } from "../../model-tasks.js";
import { EventEmitter, once } from "node:events";
import { isDeepStrictEqual } from "node:util";

import {
  isSupportedLocalRuntimeType,
  LOCAL_RUNTIME_TRAITS,
} from "./local-computer-management.js";
import { logAgentEvent } from "../observability/agent-log.js";
import {
  formatRuntimeFailureDiagnostics,
  RuntimeExecutionError,
  ProviderRunYieldedError,
  runtimeSessionAwaitsFirstRun,
  sanitizeRuntimeFailureDetail,
} from "../executor/provider.js";
import type { ProviderSteerAck } from "../executor/provider.js";
import type {
  ActiveOperation,
  AgentToDaemonEnvelope,
  ContextViewRef,
  DaemonToAgentEnvelope,
  OperationAck,
  OperationCancel,
  OperationInput,
  OperationInputClosed,
  OperationPrepare,
  OperationPrepared,
  NativeResumeMeasurement,
  OperationResult,
  OperationStart,
  OpaqueObject,
  ProviderPrepareRunContext,
  RuntimeConfig,
  RuntimeOperationRequest,
  RunEvent,
  SchedulingMetadata,
  SessionCompact,
  SessionCompacted,
  SessionOptions,
} from "@linger/wire-contracts/runner-gateway/types";
import {
  RUNNER_GATEWAY_PROTOCOL_VERSION,
  parseAgentToDaemonEnvelope,
} from "@linger/wire-contracts/runner-gateway/validator";
import {
  buildOperationSchedulingMetadata,
  type RunnerSchedulingMetadata,
} from "./scheduling-metadata.js";

export type { RunnerSchedulingMetadata } from "./scheduling-metadata.js";

interface RunnerOperationTargetBase {
  /** The Agent Service epoch whose Run this Operation executes. */
  readonly executionEpoch?: string;
  /** What queued the Run. Absent, chat. */
  readonly runKind?: RunKind;
  /** The Run's live queue priority. Absent, its kind's. */
  readonly priority?: RunPriority;
  /** Optional WS3 host-wide local queue scheduling metadata overrides. */
  readonly scheduling?: RunnerSchedulingMetadata;
  readonly beforeYieldResume?: () => Promise<void>;
  /** Stops the Run waiting for its turn in the model queue. */
  readonly signal?: AbortSignal;
  /** Stops the waits only, up to the moment the start is sent. */
  readonly preemptSignal?: AbortSignal;
  /** Called while waiting behind active or queued work before start. */
  readonly onQueueWait?: (queueAhead: number) => void;
  readonly tenantId: string;
  readonly ownerActorId?: string;
  readonly runnerId: string;
  readonly agentId: string;
  readonly workspaceGrantId: string;
  readonly request: RuntimeOperationRequest;
  readonly capacityPermit?: RunnerCapacityPermit;
}

export interface RunnerOperationScope {
  readonly executionContextKey: string;
  readonly runtimeInstanceId: string;
  readonly contextViewRef: ContextViewRef;
}

export type RunnerOperationTarget = RunnerOperationTargetBase &
  RunnerOperationScope;

export interface RunnerOperationInput {
  readonly expectedTurnId: string;
  readonly input: OperationInput["input"];
  readonly contextViewRef?: ContextViewRef;
}

export interface BackgroundWaitTool {
  readonly callId: string;
  readonly toolName: string;
  readonly startedAtUnixMs: number;
}

export type RunnerOperationPhase = "running" | "waiting_background";

export type RunnerOperationEvent =
  | RunEvent
  | {
      readonly type: "status.changed";
      readonly status: "queued";
      readonly queue_ahead: number;
    };

export interface RunnerOperation {
  readonly operationId: string;
  readonly events: AsyncIterable<RunnerOperationEvent>;
  readonly result: Promise<OperationResult>;
  input(options: RunnerOperationInput): Promise<ProviderSteerAck>;
  cancel(reason: string): Promise<void>;
}

export type RunnerCapacityTarget = Pick<
  RunnerOperationTarget,
  "runnerId" | "tenantId" | "agentId" | "executionContextKey"
>;

export interface RunnerCapacityPermit {
  readonly id: string;
  release(): void;
}

/** Context identity for a Provider prepare. It never names an Operation. */
export interface RunnerProviderPrepareTarget {
  readonly tenantId: string;
  readonly ownerActorId?: string;
  readonly runnerId: string;
  readonly agentId: string;
  readonly workspaceGrantId: string;
  readonly executionContextKey: string;
  readonly runtimeInstanceId: string;
}

/** The exact run.start inputs the Daemon resolves for a prepared resume. */
export interface RunnerProviderPrepareOptions {
  readonly runtime: RuntimeConfig;
  readonly sessionOptions: SessionOptions;
  readonly session: OpaqueObject;
  readonly contextViewRef: ContextViewRef;
  /** The reviewed run's authorization flags, so the pre-start argv matches the run's. */
  readonly runContext?: ProviderPrepareRunContext;
  /** Requests ephemeral cold-Room prefix warm-up when the Computer supports it. */
  readonly warmPrefix?: boolean;
}

/** The Context whose parked native process a session compaction compacts. */
export type RunnerSessionCompactTarget = Pick<
  RunnerProviderPrepareTarget,
  "runnerId" | "agentId" | "executionContextKey"
>;

export interface RunnerSessionCompactOptions {
  readonly runtimeType: SessionCompact["runtime_type"];
  /** Primary session model fallback used when SessionCompacted omits model. */
  readonly fallbackModel?: string;
  /** Optional runtime session id associated with this compaction for cancel routing. */
  readonly sessionId?: string;
  readonly instructions?: string;
  /** Optional WS3 host-wide local queue scheduling metadata overrides. */
  readonly scheduling?: RunnerSchedulingMetadata;
  /** Aborting stops waiting and, on Daemons >= 0.84.0, sends `cancel:session_compact`. */
  readonly signal: AbortSignal;
}

export type RunnerSessionCompactOutcome = Pick<
  SessionCompacted,
  "outcome" | "pre_tokens" | "model" | "usage" | "usage_entries" | "reason"
>;

export interface RunnerOperationDispatcher {
  /**
   * Fire-and-forget Codex resume ahead of run.start. Returns undefined when the
   * Computer cannot take it; never acquires capacity or creates an Operation.
   */
  prepareProvider?(
    target: RunnerProviderPrepareTarget,
    options: RunnerProviderPrepareOptions,
  ): { readonly prepareId: string } | undefined;
  /**
   * Compacts the session of the native process the Computer keeps parked for
   * this Context. Answers no_process locally when the Computer cannot take it.
   */
  compactParkedSession?(
    target: RunnerSessionCompactTarget,
    options: RunnerSessionCompactOptions,
  ): Promise<RunnerSessionCompactOutcome>;
  acquireOperationCapacity?(
    target: RunnerCapacityTarget,
    signal: AbortSignal,
    onQueueWait?: (queueAhead: number) => void,
  ): Promise<RunnerCapacityPermit>;
  supportsDurableCodexSession?(runnerId: string): boolean;
  startOperation(target: RunnerOperationTarget): Promise<RunnerOperation>;
}

export class RunnerGatewayError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "RunnerGatewayError";
  }
}

export class RunnerGatewayProtocolError extends RunnerGatewayError {
  constructor(message: string) {
    super(message);
    this.name = "RunnerGatewayProtocolError";
  }
}

export class RunnerUpgradeRequiredError extends RunnerGatewayError {
  readonly code = "upgrade_required";

  constructor(
    message = "This Local Computer must be upgraded before it can connect to Agent Service",
  ) {
    super(message);
    this.name = "RunnerUpgradeRequiredError";
  }
}

export class RunnerDaemonIdentityInUseError extends RunnerGatewayError {
  readonly code = "daemon_identity_in_use";

  constructor(
    message = "Daemon Identity is already bound to another Local Computer",
  ) {
    super(message);
    this.name = "RunnerDaemonIdentityInUseError";
  }
}

export class RunnerOperationError extends RunnerGatewayError {
  constructor(
    readonly code: string,
    message: string,
    readonly retryable: boolean,
  ) {
    super(message);
    this.name = "RunnerOperationError";
  }
}

export class RunnerOperationInputError extends RunnerGatewayError {
  constructor(
    message: string,
    readonly effect: "definitely_not_applied" | "uncertain",
    readonly reason: string,
  ) {
    super(message);
    this.name = "RunnerOperationInputError";
  }
}

type CommandSender = (command: AgentToDaemonEnvelope) => Promise<void>;
const MAX_OPERATION_PREPARE_MCP_RELAYS = 64;
// An unaccepted start re-sent this many times across reconnects without an
// acceptance or terminal is ended instead of re-sent again: its outcome on the
// Computer cannot be learned, and re-sending it forever keeps the Run running.
const MAX_UNACCEPTED_START_RESENDS = 3;
export const OPERATION_OUTCOME_UNKNOWN = "OPERATION_OUTCOME_UNKNOWN";

export type OperationEnvelope = Extract<
  DaemonToAgentEnvelope,
  { readonly operation_id: string; readonly seq: number }
>;

type InputDisposition =
  | "pending"
  | "accepted"
  | "rejected"
  | "closed"
  | "cancel_uncertain"
  | "interaction_expired"
  | "receipt_expired";

interface PendingInput {
  readonly command: OperationInput;
  readonly outcome: Deferred<ProviderSteerAck>;
  disposition: InputDisposition;
  readonly interaction?: PendingInteraction;
}

type InteractionKind = "permission_review" | "runtime_hook" | "human";

interface PendingInteraction {
  readonly requestId: string;
  readonly kind: InteractionKind;
  readonly responseCommandIds: Set<string>;
  readonly settled: Deferred<"settled" | "expired" | "cleared">;
  settledReason?: "settled" | "expired" | "cleared";
  timer?: ReturnType<typeof setTimeout>;
}

/** Node.js maximum 32-bit signed setTimeout delay in milliseconds. */
export const MAX_OPERATION_TIMER_MS = 2_147_483_647;
/** How long a yield may stay unconfirmed before the Run stops counting as
 * yielding. */
export const DEFAULT_OPERATION_YIELD_DEADLINE_MS = 90_000;
/** How long a stopped Operation keeps its place after the cancel timeout. Longer
 * than the Computer's own stop waits: a stop hook gets 15 s and a Runtime
 * process 5 s more to exit. */
export const DEFAULT_STOPPED_TASK_GRACE_MS = 45_000;
/** Fallback expiry for bounded permission reviews (above the Daemon's 20 s
 * review timeout and Agent Service's 18 s judge timeout). */
export const DEFAULT_PERMISSION_REVIEW_TIMEOUT_MS = 25_000;
/** Fallback expiry for bounded runtime hooks such as stop hooks (above the
 * Daemon's 8 s stop-hook timeout). */
export const DEFAULT_RUNTIME_HOOK_TIMEOUT_MS = 12_000;

/**
 * One Runner Operation as this Agent Service process sees it. It lives only
 * in memory: a Computer that reconnects resumes it by operation_id, and a new
 * Agent Service process interrupts its Run instead of adopting it. Each event
 * is acknowledged once it is applied.
 */
export class RunnerOperationState {
  start: OperationStart;
  readonly #events = new AsyncValueQueue<RunnerOperationEvent>();
  readonly #outcome = deferred<OperationResult>();
  readonly #pendingInputs = new Map<string, PendingInput>();
  readonly #createId: () => string;
  readonly #send: CommandSender;
  readonly #cancelTimeoutMs: number;
  readonly #yieldDeadlineMs: number;
  readonly #stoppedTaskGraceMs: number;
  readonly #permissionReviewTimeoutMs: number;
  readonly #runtimeHookTimeoutMs: number;
  readonly #onSchedulingChange: (() => void) | undefined;
  readonly #epoch: string | undefined;
  #lastSequence = 0;
  #outcomeEnvelope:
    | Extract<
        OperationEnvelope,
        {
          type:
            | "operation.completed"
            | "operation.failed"
            | "operation.cancelled";
        }
      >
    | undefined;
  readonly #acceptance = new EventEmitter();
  #accepted = false;
  #terminal = false;
  #cancelCommand?: OperationCancel;
  #unconfirmedLocalCancel = false;
  readonly #priority: RunPriority;
  readonly #scheduling?: SchedulingMetadata;
  #yieldSessionId?: string;
  #yieldRequested = false;
  #yielded = false;
  #yieldOverdue = false;
  #yieldTimer: ReturnType<typeof setTimeout> | undefined;
  #stopTimer: ReturnType<typeof setTimeout> | undefined;
  #observedNativeWork = false;
  readonly #interactions = new Map<string, PendingInteraction>();
  readonly #settledBoundedInteractions = new Map<
    string,
    "expired" | "settled"
  >();
  readonly #cancelNotifier = deferred<void>();
  #prepareCommand?: OperationPrepare;
  #prepareResumeObserved = false;
  #currentContextViewRef: ContextViewRef;
  #receiveTail: Promise<void> = Promise.resolve();
  readonly #createdAt: number;
  #lastStartSentAt: number | undefined;
  #startSentCount = 0;
  #unacceptedStartResends = 0;
  // Every connection epoch the start was sent with. A Daemon may report an
  // Operation it recorded on an earlier connection, before the start was
  // rebased, under that connection's epoch.
  readonly #sentEpochs = new Set<number>();
  #inputReceiptTimer: ReturnType<typeof setTimeout> | undefined;
  #inputReceipts: Deferred<void> | undefined;
  #turnId: string | undefined;
  #phase: RunnerOperationPhase = "running";
  #leaseQueued = false;
  #backgroundTools: readonly BackgroundWaitTool[] = [];

  // Called after the operation.start frame is written to the Computer peer.
  // Replays on reconnect are later writes of the same frame.
  noteStartSent(): void {
    const now = performance.now();
    const replay = this.#startSentCount > 0;
    this.#startSentCount++;
    this.#lastStartSentAt = now;
    logAgentEvent("info", "runner.operation.sent", {
      operationId: this.start.operation_id,
      computerId: this.start.runner_id,
      agentId: this.start.agent_id,
      executionContextKey: this.start.execution_context_key,
      kind: this.start.request.kind,
      connectionEpoch: this.start.connection_epoch,
      sinceCreatedMs: now - this.#createdAt,
      replay,
    });
  }

  constructor(options: {
    readonly target: RunnerOperationTarget;
    readonly connectionEpoch: number;
    readonly runnerRevision: number;
    readonly createId: () => string;
    readonly send: CommandSender;
    readonly cancelTimeoutMs: number;
    readonly yieldDeadlineMs?: number;
    readonly stoppedTaskGraceMs?: number;
    readonly permissionReviewTimeoutMs?: number;
    readonly runtimeHookTimeoutMs?: number;
    readonly supportsScheduling?: boolean;
    /** Called when the Run stops counting as yielding, or ends here after a
     * stop its Computer never confirmed. */
    readonly onSchedulingChange?: () => void;
    readonly runtimeAssignment: {
      readonly registrationId: string;
      readonly assignmentRevision: number;
    };
  }) {
    this.#epoch = options.target.executionEpoch;
    this.#priority =
      options.target.priority ??
      new RunPriority(runPriorities[options.target.runKind ?? "chat"]);
    this.#scheduling =
      options.target.request.runtime.type === "pi" ||
      options.target.scheduling !== undefined
        ? buildOperationSchedulingMetadata({
            explicit: options.target.scheduling,
            priority: this.#priority.value,
            runKind: options.target.runKind,
            executionContextKey: options.target.executionContextKey,
          })
        : undefined;
    this.#createId = options.createId;
    this.#send = options.send;
    this.#cancelTimeoutMs = assertValidTimerMs(
      options.cancelTimeoutMs,
      "cancelTimeoutMs",
    );
    this.#yieldDeadlineMs = assertValidTimerMs(
      options.yieldDeadlineMs ?? DEFAULT_OPERATION_YIELD_DEADLINE_MS,
      "yieldDeadlineMs",
    );
    this.#stoppedTaskGraceMs = assertValidTimerMs(
      options.stoppedTaskGraceMs ?? DEFAULT_STOPPED_TASK_GRACE_MS,
      "stoppedTaskGraceMs",
    );
    this.#permissionReviewTimeoutMs = assertValidTimerMs(
      options.permissionReviewTimeoutMs ?? DEFAULT_PERMISSION_REVIEW_TIMEOUT_MS,
      "permissionReviewTimeoutMs",
    );
    this.#runtimeHookTimeoutMs = assertValidTimerMs(
      options.runtimeHookTimeoutMs ?? DEFAULT_RUNTIME_HOOK_TIMEOUT_MS,
      "runtimeHookTimeoutMs",
    );
    this.#onSchedulingChange = options.onSchedulingChange;
    const start = parseAgentToDaemonEnvelope({
      type: "operation.start",
      protocol_version: RUNNER_GATEWAY_PROTOCOL_VERSION,
      command_id: this.#createId(),
      tenant_id: options.target.tenantId,
      registration_id: options.runtimeAssignment.registrationId,
      assignment_revision: options.runtimeAssignment.assignmentRevision,
      runner_id: options.target.runnerId,
      execution_context_key: options.target.executionContextKey,
      runtime_instance_id: options.target.runtimeInstanceId,
      context_view_ref: options.target.contextViewRef,
      agent_id: options.target.agentId,
      operation_id: this.#createId(),
      connection_epoch: options.connectionEpoch,
      runner_revision: options.runnerRevision,
      generation: 1,
      execution_lease_id: this.#createId(),
      workspace_grant_id: options.target.workspaceGrantId,
      runtime_type: options.target.request.runtime.type,
      host_access: "trusted",
      request: options.target.request,
      ...(options.supportsScheduling && this.#scheduling
        ? { scheduling: this.#scheduling }
        : {}),
    });
    if (start.type !== "operation.start") {
      throw new RunnerGatewayProtocolError("Invalid operation start command");
    }
    this.#createdAt = performance.now();
    logAgentEvent("info", "runner.operation.created", {
      operationId: start.operation_id,
      commandId: start.command_id,
      computerId: start.runner_id,
      agentId: start.agent_id,
      tenantId: start.tenant_id,
      executionContextKey: start.execution_context_key,
      kind: start.request.kind,
      executionRunRef: start.request.run_context.execution_run_ref,
      viewDigest: start.context_view_ref.view_digest,
      createdAtUnixMs: Date.now(),
    });
    // Callers update Session checkpoints in place. Retain the original wire
    // command independently so reconnect never changes an admitted request.
    this.start = structuredClone({ ...start, ...operationIdentity(start) });
    this.#sentEpochs.add(this.start.connection_epoch);
    this.#currentContextViewRef = this.start.context_view_ref;
  }

  /** The Agent Service epoch whose Run this Operation executes. */
  get epoch(): string | undefined {
    return this.#epoch;
  }

  /** The terminal envelope type, once the Operation ended. */
  get outcomeType(): string | undefined {
    return this.#outcomeEnvelope?.type;
  }

  /** Whether the Operation ended via an accepted scheduler yield. */
  get yielded(): boolean {
    return this.#yielded;
  }

  /** The Runtime's failure code, when the Operation failed with one. */
  get failureCode(): string | undefined {
    const outcome = this.#outcomeEnvelope;
    return outcome?.type === "operation.failed"
      ? outcome.error.failure?.code
      : undefined;
  }

  /** The Runtime turn the Operation started, once the Daemon reports it. */
  get turnId(): string | undefined {
    return this.#turnId;
  }

  /** Whether the Run is actively executing or waiting on background tools. */
  get phase(): RunnerOperationPhase {
    return this.#phase;
  }

  /** Native background tools currently keeping the Run open while idle. */
  get backgroundTools(): readonly BackgroundWaitTool[] {
    return this.#backgroundTools;
  }

  /** The usage the Daemon reported with the terminal, when it reported one. */
  get usage(): readonly Record<string, unknown>[] | undefined {
    const outcome = this.#outcomeEnvelope;
    if (!outcome) return undefined;
    const usage =
      outcome.type === "operation.completed"
        ? outcome.result.usage
        : outcome.usage;
    return usage === undefined ? undefined : usage;
  }

  get prepareDispatched(): boolean {
    return this.#prepareCommand !== undefined;
  }

  prepareCommand(): OperationPrepare | undefined {
    if (this.#prepareCommand) return this.#prepareCommand;
    if (this.#terminal || this.#accepted) return undefined;
    const request = this.start.request;
    if (
      request.run_resources.mcp_servers.length === 0 ||
      request.run_resources.mcp_servers.length >
        MAX_OPERATION_PREPARE_MCP_RELAYS
    ) {
      return undefined;
    }
    // The Daemon accepts prepare only for a Codex Run that resumes a retained
    // thread; a first Run's session is still pending and has no thread yet.
    const threadId = (request.session as { readonly threadId?: unknown })
      .threadId;
    if (
      request.runtime.type !== "codex" ||
      typeof threadId !== "string" ||
      threadId === "" ||
      runtimeSessionAwaitsFirstRun(request.session)
    ) {
      return undefined;
    }
    const command = parseAgentToDaemonEnvelope({
      ...operationIdentity(this.start),
      type: "prepare",
      target: "operation",
      command_id: this.#createId(),
      runtime: request.runtime,
      session_options: request.session_options,
      session: request.session,
      // The Daemon prepares the same hooks and MCP config the Run will use.
      ...(request.run_context.permission_review === true
        ? { permission_review: true as const }
        : {}),
      ...(request.run_context.stop_hook === true
        ? { stop_hook: true as const }
        : {}),
      mcp_relays: request.run_resources.mcp_servers,
    });
    if (command.type !== "prepare" || command.target !== "operation") {
      throw new RunnerGatewayProtocolError(
        "Invalid Operation MCP prepare command",
      );
    }
    this.#prepareCommand = command;
    return command;
  }

  async receivePrepared(envelope: OperationPrepared): Promise<void> {
    assertOperationIdentity(this.start, envelope);
    if (
      !this.#prepareCommand ||
      envelope.prepare_command_id !== this.#prepareCommand.command_id ||
      envelope.command_id !== this.#prepareCommand.command_id
    ) {
      throw new RunnerGatewayProtocolError(
        "Runner emitted an unmatched Operation MCP prepare outcome",
      );
    }
    const measurement = envelope.prepare_native_resume;
    if (measurement) this.#observePrepareResume(measurement);
    logAgentEvent(
      envelope.outcome === "ready" ? "info" : "warn",
      "runner.operation.mcp_prepared",
      {
        operationId: this.start.operation_id,
        commandId: envelope.command_id,
        outcome: envelope.outcome,
        prepared: envelope.prepared,
        durationMs: envelope.duration_ms,
        reason: envelope.reason,
      },
    );
  }

  #observePrepareResume(measurement: NativeResumeMeasurement): void {
    if (this.#prepareResumeObserved) return;
    this.#prepareResumeObserved = true;
    this.#observeNativeResume(measurement);
  }

  #observeNativeResume(measurement: NativeResumeMeasurement): void {
    // The metadata log filter drops `result` as a payload key; the bounded
    // enum is logged as `outcome`.
    const { result, ...timing } = measurement;
    logAgentEvent("info", "agent_runtime_measurement", {
      execution_backend: "local",
      stage: "native_resume",
      ...timing,
      outcome: result,
      operation_id: this.start.operation_id,
    });
  }

  get terminal(): boolean {
    return this.#terminal;
  }

  get accepted(): boolean {
    return this.#accepted;
  }

  /** Whether cancellation or yield has already been requested. */
  get cancelling(): boolean {
    return this.#cancelCommand !== undefined;
  }

  /** True when the Gateway ended an unaccepted Operation locally after its
   * start was sent without receiving a Daemon terminal; reconnect must fence
   * until the Daemon confirms the Operation is not active. */
  get unconfirmedLocalCancel(): boolean {
    return this.#unconfirmedLocalCancel;
  }

  /** Number of pending human/approval interactions currently tracked. */
  get pendingInteractionCount(): number {
    return this.#interactions.size;
  }

  async waitForAcceptance(signal: AbortSignal): Promise<void> {
    signal.throwIfAborted();
    if (!this.#accepted && !this.#terminal) {
      await once(this.#acceptance, "settled", { signal });
    }
    if (!this.#accepted || this.#terminal) {
      throw new RunnerGatewayError("Local MCP Relay Operation is not active");
    }
  }

  get lastSequence(): number {
    return this.#lastSequence;
  }

  get currentContextViewRef(): ContextViewRef | undefined {
    return this.#currentContextViewRef;
  }

  handle(): RunnerOperation {
    return {
      operationId: this.start.operation_id,
      events: this.#events,
      result: this.#outcome.promise,
      input: (options) => this.#input(options),
      cancel: (reason) => this.#cancel(reason),
    };
  }

  /** Surfaces model-queue admission waits after a suspended lease resumes. */
  pushLeaseQueueStatus(queueAhead: number): void {
    if (this.#terminal || this.#phase !== "running") return;
    if (queueAhead > 0) {
      this.#leaseQueued = true;
      void this.#events
        .push({
          type: "status.changed",
          status: "queued",
          queue_ahead: queueAhead,
        })
        .catch(() => undefined);
      return;
    }
    this.#leaseQueued = false;
    void this.#events
      .push({ type: "status.changed", status: "working" })
      .catch(() => undefined);
  }

  /**
   * Clears an outstanding lease-queue status after a resume completes without
   * emitting an admission callback (for example, reconnecting after the slot
   * became free).
   */
  clearLeaseQueueStatus(): void {
    if (!this.#leaseQueued || this.#terminal || this.#phase !== "running")
      return;
    this.#leaseQueued = false;
    void this.#events
      .push({ type: "status.changed", status: "working" })
      .catch(() => undefined);
  }

  reconnectCommands(options?: {
    readonly connectionEpoch: number;
    readonly retainedByDaemon: boolean;
    readonly supportsScheduling?: boolean;
  }): readonly AgentToDaemonEnvelope[] {
    if (this.#terminal) return [];
    // Never replay a fresh operation.start for an unaccepted cancelled Operation
    // that the Daemon does not report active: replaying could start work that
    // had never begun, and the Daemon's hello just authoritatively proved the
    // Operation is absent, so settle cleanly as cancelled even if earlier
    // reconnects had reached the resend ceiling.
    if (
      this.#cancelCommand &&
      !this.#accepted &&
      options &&
      !options.retainedByDaemon
    ) {
      this.#unconfirmedLocalCancel = false;
      const reason = this.#cancelCommand.reason;
      this.#complete(() =>
        this.#outcome.reject(
          new RunnerOperationError("cancelled", reason, false),
        ),
      );
      return [];
    }
    // A Daemon that reports the Operation active still holds it and replays
    // its acceptance, so only a start it does not report counts as a re-send.
    if (options && !this.#accepted && !options.retainedByDaemon) {
      if (this.#unacceptedStartResends >= MAX_UNACCEPTED_START_RESENDS) {
        logAgentEvent("error", "runner.operation.outcome_unknown", {
          operationId: this.start.operation_id,
          computerId: this.start.runner_id,
          agentId: this.start.agent_id,
          resendCount: this.#unacceptedStartResends,
        });
        this.#complete(() =>
          this.#outcome.reject(
            new RunnerOperationError(
              OPERATION_OUTCOME_UNKNOWN,
              "The Computer never confirmed the Operation start; its outcome is unknown",
              false,
            ),
          ),
        );
        return [];
      }
      this.#unacceptedStartResends++;
      if (
        this.start.connection_epoch !== options.connectionEpoch ||
        (options.supportsScheduling === false &&
          this.start.scheduling !== undefined) ||
        (options.supportsScheduling === true &&
          this.start.scheduling === undefined &&
          this.#scheduling !== undefined)
      ) {
        this.#rebaseConnectionEpoch(
          options.connectionEpoch,
          options.supportsScheduling,
        );
      }
    }
    // Project every replayed operation.start onto the receiving Computer's
    // supported fields independently of epoch rebasing so accepted/retained
    // replays onto an older Computer (< 0.84.0) never leak unknown scheduling
    // metadata while keeping the retained Operation's original identity intact.
    let startForReplay: OperationStart = this.start;
    if (
      options?.supportsScheduling === false &&
      this.start.scheduling !== undefined
    ) {
      const { scheduling: _omitted, ...withoutScheduling } = this.start;
      startForReplay = withoutScheduling;
    }
    const commands: AgentToDaemonEnvelope[] = [
      startForReplay,
      ...[...this.#pendingInputs.values()]
        .filter(
          (pending) =>
            pending.disposition === "pending" && !this.#cancelCommand,
        )
        .map((pending) => pending.command),
    ];
    if (this.#cancelCommand) {
      commands.push(this.#cancelCommand);
    }
    return commands;
  }

  /**
   * Revalidates a command snapshotted by reconnectCommands() right before each
   * asynchronous transport write so cancellation or interaction expiry that
   * happened while an earlier replayed frame (such as operation.start) was
   * still writing can never send a stale operation.input onto the wire.
   */
  shouldSendReconnectCommand(command: AgentToDaemonEnvelope): boolean {
    if (this.#terminal) return false;
    if (command.type === "operation.input") {
      if (this.#cancelCommand || this.#yieldRequested) return false;
      const pending = this.#pendingInputs.get(command.command_id);
      if (!pending || pending.disposition !== "pending") return false;
      if (pending.interaction) {
        const current = this.#interactions.get(pending.interaction.requestId);
        if (current !== pending.interaction) return false;
      }
      return true;
    }
    if (command.type === "operation.start") {
      if (!this.#accepted && this.#cancelCommand) return false;
    }
    return true;
  }

  #rebaseConnectionEpoch(
    connectionEpoch: number,
    supportsScheduling?: boolean,
  ): void {
    const { scheduling: existingScheduling, ...startWithoutScheduling } =
      this.start;
    const nextScheduling =
      supportsScheduling === false
        ? undefined
        : supportsScheduling === true
          ? (this.#scheduling ?? existingScheduling)
          : existingScheduling;
    const start = parseAgentToDaemonEnvelope({
      ...startWithoutScheduling,
      connection_epoch: connectionEpoch,
      ...(nextScheduling ? { scheduling: nextScheduling } : {}),
    });
    if (start.type !== "operation.start") {
      throw new RunnerGatewayProtocolError(
        "Failed to rebase pending Operation start",
      );
    }
    this.start = start;
    this.#sentEpochs.add(connectionEpoch);
    for (const [commandId, pending] of this.#pendingInputs) {
      const command = parseAgentToDaemonEnvelope({
        ...pending.command,
        connection_epoch: connectionEpoch,
      });
      if (command.type !== "operation.input") {
        throw new RunnerGatewayProtocolError(
          "Failed to rebase pending Operation input",
        );
      }
      this.#pendingInputs.set(commandId, { ...pending, command });
    }
    if (this.#cancelCommand) {
      const cancel = parseAgentToDaemonEnvelope({
        ...this.#cancelCommand,
        connection_epoch: connectionEpoch,
      });
      if (cancel.type !== "cancel" || cancel.target !== "operation") {
        throw new RunnerGatewayProtocolError(
          "Failed to rebase pending Operation cancellation",
        );
      }
      this.#cancelCommand = cancel;
    }
  }

  /** The Run's current queue priority; smaller goes first. */
  get priority(): number {
    return this.#priority.value;
  }

  /** A yield was asked, is not yet overdue, and the Computer has not
   * reported its terminal. */
  get yielding(): boolean {
    return this.#yieldRequested && !this.#yieldOverdue && !this.#terminal;
  }

  /** Why the Run cannot be asked to yield now; undefined when it can. */
  get yieldBlocker():
    | "terminal"
    | "yielding"
    | "yield_overdue"
    | "cancel"
    | "not_resumable"
    | "no_native_work"
    | "interaction"
    | "pending_input"
    | undefined {
    if (this.#terminal) return "terminal";
    if (this.#yieldRequested)
      return this.#yieldOverdue ? "yield_overdue" : "yielding";
    if (this.#cancelCommand) return "cancel";
    if (!this.#yieldSessionId) return "not_resumable";
    // Model output, thinking included, comes after the Runtime recorded the
    // Run's input, so only then can its session resume the Run: Codex and
    // Antigravity announce their session before that, and an Antigravity
    // session with no prompt yet cannot be loaded at all. It also means each
    // start or resume does some model work before it can be swapped out
    // again, so repeated swaps cannot keep a Run from progressing.
    if (!this.#observedNativeWork) return "no_native_work";
    if (this.#interactions.size) return "interaction";
    if (
      [...this.#pendingInputs.values()].some(
        (input) => input.disposition === "pending",
      )
    )
      return "pending_input";
    return undefined;
  }

  /** Only a native terminal can hand a running Run's place to another
   * caller. Answers whether this call asked the Run to yield. */
  requestYield(): boolean {
    if (this.yieldBlocker) return false;
    this.#yieldRequested = true;
    this.#cancelCommand = createCancel(
      this.start,
      this.#createId(),
      "scheduler_yield",
    );
    this.#cancelNotifier.resolve();
    // Reconciliation resends this exact command if the Computer disconnected.
    void this.#send(this.#cancelCommand).catch(() => undefined);
    this.#yieldTimer = setTimeout(
      () => this.#markYieldOverdue(),
      this.#yieldDeadlineMs,
    );
    return true;
  }

  // A yield the Computer never finishes must not stop every later swap on
  // its endpoint: the Run stops counting as yielding and is not asked again.
  #markYieldOverdue(): void {
    this.#yieldTimer = undefined;
    if (this.#terminal || !this.#yieldRequested) return;
    this.#yieldOverdue = true;
    logAgentEvent("warn", "runner.operation.yield_overdue", {
      operationId: this.start.operation_id,
      computerId: this.start.runner_id,
      agentId: this.start.agent_id,
      executionContextKey: this.start.execution_context_key,
      runtimeType: this.start.runtime_type,
      deadlineMs: this.#yieldDeadlineMs,
    });
    this.#onSchedulingChange?.();
  }

  retainCancellation(reason: string): void {
    if (this.#terminal) {
      return;
    }
    // Any other cancellation after a yield request stops the Run. The
    // Computer may have declined the yield, so resending it would not stop
    // the Run, and a yield terminal would resume it.
    if (this.#yieldRequested && reason !== "scheduler_yield") {
      this.#yieldRequested = false;
      this.#yieldOverdue = false;
      clearTimeout(this.#yieldTimer);
      this.#yieldTimer = undefined;
      this.#cancelCommand = createCancel(this.start, this.#createId(), reason);
      this.#cancelNotifier.resolve();
      return;
    }
    this.#cancelCommand ??= createCancel(this.start, this.#createId(), reason);
    this.#cancelNotifier.resolve();
  }

  /**
   * Ends the Operation here without waiting for its Computer: its Agent is no
   * longer placed there, so nothing it reports later is applied. The Computer
   * is asked to cancel it once.
   */
  async abandon(code: string, message: string): Promise<void> {
    await this.#serialize(async () => {
      if (this.#terminal) return;
      this.#complete(() =>
        this.#outcome.reject(new RunnerOperationError(code, message, false)),
      );
      void this.#send(createCancel(this.start, this.#createId(), code)).catch(
        () => undefined,
      );
    });
  }

  // The Daemon sent an event for this Operation that fails the Runner contract.
  // The Operation fails explicitly instead of closing the connection, because
  // the Daemon would replay the same event on every reconnect.
  async failInvalidEvent(sequence: number): Promise<void> {
    await this.#serialize(async () => {
      if (this.#terminal) return;
      this.#lastSequence = Math.max(this.#lastSequence, sequence);
      this.#complete(() =>
        this.#outcome.reject(
          new RunnerOperationError(
            "runner_event_invalid",
            "The Computer sent an Operation event that breaks the Runner protocol",
            false,
          ),
        ),
      );
      void this.#send(
        createCancel(this.start, this.#createId(), "runner_event_invalid"),
      ).catch(() => undefined);
    });
  }

  assertIdentity(
    value: ActiveOperation | OperationEnvelope | OperationInputClosed,
  ): void {
    assertOperationIdentity(this.#identityAt(value.connection_epoch), value);
  }

  matchesIdentity(
    value: ActiveOperation | OperationEnvelope | OperationInputClosed,
  ): boolean {
    try {
      this.assertIdentity(value);
      return true;
    } catch {
      return false;
    }
  }

  // The start's identity under an epoch it was sent with; any other epoch
  // keeps the current one and so fails the identity check.
  #identityAt(connectionEpoch: number): OperationStart {
    return this.#sentEpochs.has(connectionEpoch)
      ? { ...this.start, connection_epoch: connectionEpoch }
      : this.start;
  }

  async receive(
    envelope: OperationEnvelope,
  ): Promise<OperationAck | undefined> {
    return this.#serialize(() => this.#receive(envelope));
  }

  // A display event that fails the Runner contract is consumed in sequence
  // like any other, so the Daemon ledger clears and the Run goes on, but it is
  // never pushed: the presentation keeps its last valid state.
  async receiveUnapplied(envelope: OperationEnvelope): Promise<OperationAck> {
    return this.#serialize(() => this.#receive(envelope, false));
  }

  async receiveClosedInput(envelope: OperationInputClosed): Promise<void> {
    return this.#serialize(async () => {
      this.assertIdentity(envelope);
      const pending = this.#pendingInputs.get(envelope.command_id);
      // The Daemon answers each input once from its ledger, and it never
      // commits a terminal while it holds an unanswered input, so a receipt
      // after the terminal is still the input's authoritative outcome. Late
      // duplicates of an input already settled are expected and ignored.
      if (this.#terminal && (!pending || pending.disposition !== "pending"))
        return;
      if (
        !pending ||
        pending.command.expected_turn_id !== envelope.expected_turn_id
      ) {
        throw new RunnerGatewayProtocolError(
          "Runner emitted an unmatched closed input receipt",
        );
      }
      if (pending.disposition !== "pending") return;
      const wasYieldable = this.yieldBlocker === undefined;
      this.#settleInput(
        envelope.command_id,
        envelope.expected_turn_id,
        "closed",
        () => {
          throw new RunnerOperationInputError(
            "Previous Runtime operation has ended",
            envelope.effect,
            "no_active_turn",
          );
        },
      );
      this.#notifyIfYieldable(wasYieldable);
    });
  }

  #serialize<T>(action: () => Promise<T>): Promise<T> {
    const received = this.#receiveTail.then(action);
    this.#receiveTail = received.then(
      () => undefined,
      () => undefined,
    );
    return received;
  }

  async #receive(
    envelope: OperationEnvelope,
    apply = true,
  ): Promise<OperationAck> {
    this.assertIdentity(envelope);
    const ack = (throughSequence: number) =>
      this.#ack(throughSequence, envelope.connection_epoch);
    // A restarted Daemon keeps no Operation: it numbers the terminal it
    // reports for one it lost from 1. This Operation has seen no terminal, so
    // the frame is not a replay; it ends the Operation.
    const restartedTerminal =
      envelope.seq <= this.#lastSequence &&
      !this.#terminal &&
      isTerminalEnvelope(envelope);
    // A Computer that reconnects replays every event it has not seen
    // acknowledged; the ones already applied only need the acknowledgement.
    if (envelope.seq <= this.#lastSequence && !restartedTerminal)
      return ack(this.#lastSequence);
    if (this.#terminal) {
      // A Gateway-local terminal (cancel timeout, abandoned placement) does
      // not stop the Daemon from finishing the Operation it was asked to
      // cancel. Acknowledge its late in-order frames without applying them;
      // rejecting them closes the connection and the Daemon replays them on
      // every reconnect.
      if (!this.#outcomeEnvelope && envelope.seq === this.#lastSequence + 1) {
        this.#lastSequence = envelope.seq;
        return ack(this.#lastSequence);
      }
      throw new RunnerGatewayProtocolError(
        "Runner emitted after terminal state",
      );
    }
    if (!restartedTerminal && envelope.seq !== this.#lastSequence + 1) {
      throw new RunnerGatewayProtocolError(
        "Runner event sequence contains a gap",
      );
    }
    if (envelope.type === "operation.input_result") {
      const pending = this.#pendingInputs.get(envelope.command_id);
      const turnId =
        envelope.outcome === "accepted"
          ? envelope.turn_id
          : envelope.expected_turn_id;
      if (!pending || pending.command.expected_turn_id !== turnId)
        throw new RunnerGatewayProtocolError(
          "Runner emitted an unmatched input outcome",
        );
      if (pending.disposition !== "pending") {
        // An input already settled locally as uncertain during cancellation
        // grace or bounded interaction expiry may still receive its sequenced
        // Daemon receipt before the terminal arrives; advance #lastSequence and
        // ACK cleanly without double-settling or failing the connection.
        if (
          pending.disposition === "cancel_uncertain" ||
          pending.disposition === "interaction_expired"
        ) {
          this.#acceptEnvelope(envelope);
          this.#lastSequence = envelope.seq;
          return ack(this.#lastSequence);
        }
        throw new RunnerGatewayProtocolError(
          "Runner emitted an unmatched input outcome",
        );
      }
    }
    this.#acceptEnvelope(envelope);
    if (
      envelope.type === "operation.completed" ||
      envelope.type === "operation.failed" ||
      envelope.type === "operation.cancelled"
    )
      this.#outcomeEnvelope = envelope;
    const nativeResume =
      envelope.type === "operation.completed"
        ? envelope.result.native_resume
        : envelope.type === "operation.failed" ||
            envelope.type === "operation.cancelled"
          ? envelope.native_resume
          : undefined;
    if (nativeResume) this.#observeNativeResume(nativeResume);
    const prepareResume =
      envelope.type === "operation.completed"
        ? envelope.result.prepare_native_resume
        : envelope.type === "operation.failed" ||
            envelope.type === "operation.cancelled"
          ? envelope.prepare_native_resume
          : undefined;
    if (prepareResume) this.#observePrepareResume(prepareResume);
    if (apply) await this.#applyEnvelope(envelope);
    // After a restarted Daemon's terminal the sequence is that Daemon's, so
    // its replays of the terminal are acknowledged at the same sequence.
    this.#lastSequence = envelope.seq;
    return ack(this.#lastSequence);
  }

  #acceptEnvelope(envelope: OperationEnvelope): void {
    if (envelope.type === "operation.failed" && !this.#accepted) {
      return;
    }
    if (envelope.type === "operation.accepted") {
      if (this.#accepted || envelope.command_id !== this.start.command_id) {
        throw new RunnerGatewayProtocolError(
          "Runner operation acceptance is invalid",
        );
      }
      this.#accepted = true;
      const now = performance.now();
      logAgentEvent("info", "runner.operation.accepted_received", {
        operationId: this.start.operation_id,
        computerId: this.start.runner_id,
        agentId: this.start.agent_id,
        executionContextKey: this.start.execution_context_key,
        kind: this.start.request.kind,
        sinceCreatedMs: now - this.#createdAt,
        sinceSentMs:
          this.#lastStartSentAt === undefined
            ? undefined
            : now - this.#lastStartSentAt,
      });
      this.#acceptance.emit("settled");
      return;
    }
    if (!this.#accepted) {
      throw new RunnerGatewayProtocolError(
        "Runner emitted before operation acceptance",
      );
    }
  }

  async #applyEnvelope(envelope: OperationEnvelope): Promise<void> {
    switch (envelope.type) {
      case "operation.accepted":
        break;
      case "operation.event":
        if (envelope.event.type === "run.started") {
          this.#turnId = envelope.event.turn_id;
          const threadId = envelope.event.session?.threadId;
          if (
            envelope.event.session?.canYield === true &&
            typeof threadId === "string" &&
            threadId.trim()
          )
            this.#yieldSessionId = threadId;
        }
        if (envelope.event.type === "run.background_waiting") {
          this.#phase = "waiting_background";
          this.#leaseQueued = false;
          this.#backgroundTools = envelope.event.tools.map((tool) => ({
            callId: tool.call_id,
            toolName: tool.tool_name,
            startedAtUnixMs: tool.started_at_unix_ms,
          }));
        }
        if (envelope.event.type === "run.background_resumed") {
          this.#phase = "running";
          this.#backgroundTools = [];
        }
        // Pi can stream a tool call before any thinking or working status.
        // Clearing a prestart stage can also emit working before run.started,
        // and Claude can emit it during session initialization.
        if (
          envelope.event.type === "tool.called" ||
          envelope.event.type === "tool.returned" ||
          envelope.event.type === "model.responded" ||
          envelope.event.type === "message.delta" ||
          (envelope.event.type === "status.changed" &&
            envelope.event.status === "thinking") ||
          (this.start.runtime_type === "pi" &&
            ((envelope.event.type === "activity.started" &&
              envelope.event.kind === "tool") ||
              (envelope.event.type === "status.changed" &&
                envelope.event.status === "working" &&
                this.#yieldSessionId !== undefined)))
        )
          this.#observedNativeWork = true;
        if (envelope.event.type === "human_interaction.requested") {
          // A prompt in transit belongs to the retiring Operation and cannot be answered on its successor.
          if (this.#yieldRequested || this.#cancelCommand || this.#terminal)
            break;
          const rawRequestId = envelope.event.request.request_id;
          const requestId =
            typeof rawRequestId === "string" ? rawRequestId.trim() : "";
          if (requestId) {
            this.#registerInteraction(
              requestId,
              classifyInteractionKind(envelope.event.request),
            );
          }
        }
        await this.#events.push(envelope.event);
        break;
      case "operation.input_result":
        if (envelope.outcome === "accepted") {
          const turnId = envelope.turn_id;
          this.#settleInput(envelope.command_id, turnId, "accepted", () => ({
            turnId,
          }));
          break;
        } else {
          const rejected = envelope;
          this.#settleInput(
            rejected.command_id,
            rejected.expected_turn_id,
            "rejected",
            () => {
              throw new RunnerOperationInputError(
                rejected.message,
                rejected.effect,
                rejected.reason,
              );
            },
            rejected.reason,
          );
          break;
        }
      case "operation.completed":
        this.#complete(() => this.#outcome.resolve(envelope.result), true);
        break;
      case "operation.failed":
        logAgentEvent("error", "runner.operation.failed", {
          operationId: this.start.operation_id,
          computerId: this.start.runner_id,
          agentId: this.start.agent_id,
          tenantId: this.start.tenant_id,
          executionContextKey: this.start.execution_context_key,
          kind: this.start.request.kind,
          runId: this.start.request.run_context.execution_run_ref,
          stage: envelope.stage,
          errorCode: envelope.error.code,
          errorMessage: envelope.error.message,
          ...envelope.error.diagnostics,
          failureCode: envelope.error.failure?.code,
          runtimeType: this.start.runtime_type,
          runtimeVersion: envelope.error.failure?.runtime_version,
        });
        this.#complete(() => {
          if (envelope.error.failure) {
            const { detail: rawDetail, ...baseFailure } =
              envelope.error.failure;
            const detail =
              rawDetail !== undefined
                ? sanitizeRuntimeFailureDetail(rawDetail)
                : formatRuntimeFailureDiagnostics(envelope.error.diagnostics);
            const failure = detail ? { ...baseFailure, detail } : baseFailure;
            this.#outcome.reject(
              new RuntimeExecutionError(failure, {
                diagnostics: envelope.error.diagnostics,
              }),
            );
            return;
          }
          this.#outcome.reject(
            new RunnerOperationError(
              envelope.error.code,
              envelope.error.message,
              envelope.error.retryable,
            ),
          );
        }, true);
        break;
      case "operation.cancelled": {
        const id = this.#yieldSessionId;
        const runtime = this.start.runtime_type;
        const yielded = Boolean(
          this.#yieldRequested && id && envelope.reason === "scheduler_yield",
        );
        if (yielded) this.#yielded = true;
        const error = yielded
          ? new ProviderRunYieldedError(
              namesOwnSession(runtime)
                ? { threadId: id! }
                : {
                    provider: runtime,
                    sessionId: id!,
                    lingerMaterialized: true,
                  },
            )
          : new RunnerOperationError("cancelled", envelope.reason, false);
        this.#complete(() => this.#outcome.reject(error), true);
        break;
      }
      default:
        assertNever(envelope);
    }
  }

  async #input(options: RunnerOperationInput): Promise<ProviderSteerAck> {
    const rawResponseId = options.input.runtime_response?.request_id;
    const responseRequestId =
      typeof rawResponseId === "string" ? rawResponseId.trim() : "";
    const rejectUnavailable = (): never => {
      if (responseRequestId) {
        const wasYieldable = this.yieldBlocker === undefined;
        if (this.#forgetInteraction(responseRequestId, undefined, "cleared")) {
          this.#notifyIfYieldable(wasYieldable);
        }
      }
      throw new RunnerOperationInputError(
        "No active Runtime run",
        "definitely_not_applied",
        "no_active_turn",
      );
    };
    const rejectSettledBounded = (state: "expired" | "settled"): never => {
      if (state === "expired") {
        throw new RunnerOperationInputError(
          "Runtime interaction already expired",
          "definitely_not_applied",
          "no_active_turn",
        );
      }
      throw new RunnerOperationInputError(
        "Runtime interaction already settled",
        "definitely_not_applied",
        "rejected",
      );
    };
    if (
      !this.#accepted ||
      this.#terminal ||
      this.#yieldRequested ||
      this.#cancelCommand !== undefined
    ) {
      rejectUnavailable();
    }
    if (responseRequestId) {
      const settledState =
        this.#settledBoundedInteractions.get(responseRequestId);
      if (settledState) rejectSettledBounded(settledState);
    }
    const capturedInteraction = responseRequestId
      ? this.#interactions.get(responseRequestId)
      : undefined;
    let waitAborted = false;
    let dispatchedPending: PendingInput | undefined;
    const serializePromise = this.#serialize(
      async (): Promise<PendingInput | undefined> => {
        if (waitAborted) return undefined;
        if (
          !this.#accepted ||
          this.#terminal ||
          this.#yieldRequested ||
          this.#cancelCommand !== undefined
        ) {
          rejectUnavailable();
        }
        if (responseRequestId) {
          const settledState =
            this.#settledBoundedInteractions.get(responseRequestId);
          if (settledState) rejectSettledBounded(settledState);
          const existing = this.#interactions.get(responseRequestId);
          if (
            capturedInteraction &&
            capturedInteraction.kind !== "human" &&
            existing !== capturedInteraction
          ) {
            throw new RunnerOperationInputError(
              "Runtime interaction is no longer active",
              "definitely_not_applied",
              "rejected",
            );
          }
          if (
            existing &&
            existing.kind !== "human" &&
            [...existing.responseCommandIds].some(
              (id) => this.#pendingInputs.get(id)?.disposition === "pending",
            )
          ) {
            throw new RunnerOperationInputError(
              "Runtime interaction already has a response in flight",
              "definitely_not_applied",
              "rejected",
            );
          }
        }
        const command = parseAgentToDaemonEnvelope({
          ...operationIdentity(this.start),
          type: "operation.input",
          command_id: this.#createId(),
          expected_turn_id: options.expectedTurnId,
          input_context_view_ref:
            options.contextViewRef ?? this.#currentContextViewRef,
          input: options.input,
        });
        if (command.type !== "operation.input") {
          throw new RunnerGatewayProtocolError(
            "Invalid operation input command",
          );
        }
        const boundInteraction = responseRequestId
          ? this.#interactions.get(responseRequestId)
          : undefined;
        const pending: PendingInput = {
          command,
          outcome: deferred<ProviderSteerAck>(),
          disposition: "pending",
          ...(boundInteraction ? { interaction: boundInteraction } : {}),
        };
        this.#currentContextViewRef = command.input_context_view_ref;
        this.#pendingInputs.set(command.command_id, pending);
        if (boundInteraction && boundInteraction.kind !== "human") {
          boundInteraction.responseCommandIds.add(command.command_id);
        }
        // Record dispatchedPending synchronously right as we insert & write
        // so a concurrent cancellation/expiry winning the outer Promise.race
        // can NEVER misclassify an already-dispatched input as
        // definitely_not_applied.
        dispatchedPending = pending;
        // Dispatch synchronously in the same turn as pending insertion (with
        // zero microtask gap) so cancellation can never overtake operation.input
        // on the wire, while still never blocking settlement on a stalled send.
        if (
          !this.#terminal &&
          !this.#cancelCommand &&
          !this.#yieldRequested &&
          pending.disposition === "pending"
        ) {
          void this.#send(pending.command).catch(() => undefined);
        }
        return pending;
      },
    );
    type SerializeRace =
      | {
          readonly kind: "serialized";
          readonly pending: PendingInput | undefined;
        }
      | { readonly kind: "cancelled" }
      | {
          readonly kind: "interaction_settled";
          readonly reason: "settled" | "expired" | "cleared";
        };
    const racers: Promise<SerializeRace>[] = [
      serializePromise.then((pending) => ({ kind: "serialized", pending })),
      this.#cancelNotifier.promise.then(() => ({ kind: "cancelled" })),
    ];
    if (capturedInteraction && capturedInteraction.kind !== "human") {
      racers.push(
        capturedInteraction.settled.promise.then((reason) => ({
          kind: "interaction_settled",
          reason,
        })),
      );
    }
    const raced = await Promise.race(racers);
    if (dispatchedPending) {
      return dispatchedPending.outcome.promise;
    }
    if (raced.kind === "cancelled") {
      waitAborted = true;
      void serializePromise.catch(() => undefined);
      return rejectUnavailable();
    }
    if (raced.kind === "interaction_settled") {
      waitAborted = true;
      void serializePromise.catch(() => undefined);
      if (raced.reason === "expired") return rejectSettledBounded("expired");
      if (raced.reason === "settled") return rejectSettledBounded("settled");
      return rejectUnavailable();
    }
    if (!raced.pending) {
      return rejectUnavailable();
    }
    return raced.pending.outcome.promise;
  }

  async #cancel(reason: string): Promise<void> {
    const message = `Runner operation "${this.start.operation_id}" cancellation was not confirmed`;
    // Apply cancellation state synchronously so event-buffer backpressure in
    // #receive/#events.push cannot block cancellation from starting or timing out.
    if (this.#terminal) return;
    this.retainCancellation(reason);
    this.#clearAllInteractions();
    const command = this.#cancelCommand;
    if (!command) return;
    const sendPromise = this.#send(command).catch(() => undefined);
    try {
      await settleWithin(
        Promise.all([
          sendPromise,
          this.#outcome.promise.then(
            () => undefined,
            () => undefined,
          ),
        ]),
        this.#cancelTimeoutMs,
        message,
      );
    } catch {
      if (this.#terminal) return;
      if (this.#accepted) {
        // An accepted Operation of ANY kind (chat, task, routine, follow_up)
        // keeps its Context capacity and ModelLease across reconnects until the
        // Computer confirms stop or the bounded stop grace expires, preventing
        // oversubscription while the underlying engine is still stopping.
        this.#boundStoppedOperation(message);
        return;
      }
      // Never confirmed accepted: settle locally so reconnect will not replay
      // operation.start, notify RunnerOperations to retire cleanly without
      // leaking its ModelLease, and mark unconfirmed if start was dispatched.
      this.#unconfirmedLocalCancel = this.#startSentCount > 0;
      this.#complete(() =>
        this.#outcome.reject(
          new RunnerOperationError("cancelled", message, false),
        ),
      );
      this.#onSchedulingChange?.();
    }
  }

  // A Computer that never confirms the stop must not hold the place for good,
  // while an accepted Operation holds its slot/lease through stop confirmation.
  #boundStoppedOperation(message: string): void {
    this.#clearAllInteractions();
    this.#settlePendingInputsAsCancelUncertain();
    if (this.#stopTimer) return;
    this.#stopTimer = setTimeout(() => {
      this.#stopTimer = undefined;
      if (this.#terminal) return;
      logAgentEvent("warn", "runner.operation.stop_unconfirmed_released", {
        operationId: this.start.operation_id,
        computerId: this.start.runner_id,
        agentId: this.start.agent_id,
        executionContextKey: this.start.execution_context_key,
        runtimeType: this.start.runtime_type,
        waitedMs: this.#cancelTimeoutMs + this.#stoppedTaskGraceMs,
      });
      this.#complete(() =>
        this.#outcome.reject(
          new RunnerOperationError("cancelled", message, false),
        ),
      );
      this.#onSchedulingChange?.();
    }, this.#stoppedTaskGraceMs);
    this.#stopTimer.unref?.();
  }

  #settlePendingInputsAsCancelUncertain(): void {
    for (const pending of this.#pendingInputs.values()) {
      if (pending.disposition !== "pending") continue;
      pending.disposition = "cancel_uncertain";
      pending.outcome.reject(
        new RunnerOperationInputError(
          "Runtime operation cancellation was not confirmed before input settled",
          "uncertain",
          "transport",
        ),
      );
    }
  }

  #registerInteraction(requestId: string, kind: InteractionKind): void {
    // Do not overwrite or extend an existing interaction's deadline on replay,
    // and never resurrect an already-settled or expired bounded interaction.
    if (this.#interactions.has(requestId)) return;
    if (kind !== "human" && this.#settledBoundedInteractions.has(requestId))
      return;
    const entry: PendingInteraction = {
      requestId,
      kind,
      responseCommandIds: new Set(),
      settled: deferred<"settled" | "expired" | "cleared">(),
    };
    if (kind === "permission_review" || kind === "runtime_hook") {
      const timeoutMs =
        kind === "permission_review"
          ? this.#permissionReviewTimeoutMs
          : this.#runtimeHookTimeoutMs;
      entry.timer = setTimeout(() => this.#expireInteraction(entry), timeoutMs);
      entry.timer.unref?.();
    }
    this.#interactions.set(requestId, entry);
  }

  #forgetInteraction(
    requestId: string,
    expected?: PendingInteraction,
    reason: "settled" | "expired" | "cleared" = "settled",
  ): boolean {
    const current = this.#interactions.get(requestId);
    if (!current || (expected && current !== expected)) return false;
    clearTimeout(current.timer);
    current.timer = undefined;
    this.#interactions.delete(requestId);
    current.settledReason = reason;
    current.settled.resolve(reason);
    return true;
  }

  #clearAllInteractions(): void {
    for (const entry of this.#interactions.values()) {
      clearTimeout(entry.timer);
      entry.timer = undefined;
      entry.settledReason = "cleared";
      entry.settled.resolve("cleared");
    }
    this.#interactions.clear();
  }

  #expireInteraction(entry: PendingInteraction): void {
    entry.timer = undefined;
    if (this.#terminal) return;
    const wasYieldable = this.yieldBlocker === undefined;
    if (entry.kind !== "human") {
      this.#settledBoundedInteractions.set(entry.requestId, "expired");
    }
    if (!this.#forgetInteraction(entry.requestId, entry, "expired")) return;
    for (const commandId of entry.responseCommandIds) {
      const pending = this.#pendingInputs.get(commandId);
      if (
        pending &&
        pending.disposition === "pending" &&
        pending.interaction === entry
      ) {
        pending.disposition = "interaction_expired";
        pending.outcome.reject(
          new RunnerOperationInputError(
            "Runtime interaction timed out before confirming response",
            "uncertain",
            "interaction_timeout",
          ),
        );
      }
    }
    logAgentEvent("warn", "runner.operation.interaction_expired", {
      operationId: this.start.operation_id,
      computerId: this.start.runner_id,
      agentId: this.start.agent_id,
      executionContextKey: this.start.execution_context_key,
      runtimeType: this.start.runtime_type,
      requestId: entry.requestId,
      kind: entry.kind,
    });
    this.#notifyIfYieldable(wasYieldable);
  }

  #notifyIfYieldable(wasYieldable: boolean): void {
    if (!this.#terminal && !wasYieldable && this.yieldBlocker === undefined) {
      this.#onSchedulingChange?.();
    }
  }

  #settleInput(
    commandId: string,
    expectedTurnId: string,
    disposition: "accepted" | "rejected" | "closed",
    outcome: () => ProviderSteerAck,
    rejectedReason?: string,
  ): void {
    const pending = this.#pendingInputs.get(commandId);
    if (
      !pending ||
      pending.disposition !== "pending" ||
      pending.command.expected_turn_id !== expectedTurnId
    ) {
      throw new RunnerGatewayProtocolError(
        "Runner emitted an unmatched input outcome",
      );
    }
    pending.disposition = disposition;
    const rawRequestId = pending.command.input.runtime_response?.request_id;
    const requestId =
      typeof rawRequestId === "string" ? rawRequestId.trim() : "";
    if (requestId) {
      const interaction =
        pending.interaction ?? this.#interactions.get(requestId);
      if (
        interaction &&
        (disposition === "accepted" ||
          disposition === "closed" ||
          interaction.kind !== "human" ||
          rejectedReason === "no_active_turn")
      ) {
        if (interaction.kind !== "human") {
          this.#settledBoundedInteractions.set(requestId, "settled");
        }
        this.#forgetInteraction(requestId, interaction, "settled");
      }
    }
    try {
      const accepted = outcome();
      pending.outcome.resolve(accepted);
    } catch (error) {
      pending.outcome.reject(error);
    }
    this.#noteInputSettled();
  }

  /**
   * Resolves once every input still unanswered at the terminal is settled;
   * undefined when none is. The Operation must stay reachable for its
   * closed-input receipts until then.
   */
  inputReceipts(): Promise<void> | undefined {
    return this.#inputReceipts?.promise;
  }

  /**
   * Settles every input still awaiting its receipt after the terminal as
   * uncertain: no receipt can arrive any more. A terminal Operation never
   * resends an input, because a restarted Daemon fails the connection on an
   * input for an Operation it no longer knows.
   */
  expireInputReceipts(): void {
    if (!this.#terminal) return;
    for (const pending of this.#pendingInputs.values()) {
      if (pending.disposition !== "pending") continue;
      pending.disposition = "receipt_expired";
      pending.outcome.reject(
        new RunnerOperationInputError(
          "Runtime operation terminated before confirming input",
          "uncertain",
          "transport",
        ),
      );
    }
    this.#noteInputSettled();
  }

  #noteInputSettled(): void {
    if (!this.#terminal || !this.#inputReceipts) return;
    for (const pending of this.#pendingInputs.values())
      if (pending.disposition === "pending") return;
    clearTimeout(this.#inputReceiptTimer);
    this.#inputReceiptTimer = undefined;
    this.#inputReceipts.resolve();
  }

  /**
   * Ends the Operation. Only a terminal the Daemon reported awaits the
   * receipts of inputs still in flight: the Daemon never commits a terminal
   * while it holds an unanswered input, so it either never received them or
   * answers each with a closed receipt. A Gateway-local terminal leaves the
   * Daemon possibly still running the input, and its sequenced outcome is no
   * longer applied, so those inputs are uncertain at once.
   */
  #complete(settle: () => void, awaitInputReceipts = false): void {
    if (this.#terminal) return;
    this.#terminal = true;
    clearTimeout(this.#yieldTimer);
    clearTimeout(this.#stopTimer);
    this.#yieldTimer = this.#stopTimer = undefined;
    this.#clearAllInteractions();
    this.#settledBoundedInteractions.clear();
    this.#cancelNotifier.resolve();
    this.#acceptance.emit("settled");
    this.#events.close();
    if (
      awaitInputReceipts &&
      [...this.#pendingInputs.values()].some(
        (pending) => pending.disposition === "pending",
      )
    ) {
      this.#inputReceipts = deferred<void>();
      this.#inputReceiptTimer = setTimeout(
        () => this.expireInputReceipts(),
        this.#cancelTimeoutMs,
      );
    } else {
      this.expireInputReceipts();
    }
    settle();
  }

  // A frame recorded under an earlier epoch of the start is acknowledged
  // under that epoch, the identity the Daemon's ledger holds it by.
  #ack(throughSequence: number, connectionEpoch: number): OperationAck {
    return createOperationAck(
      this.#identityAt(connectionEpoch),
      this.#createId(),
      throughSequence,
    );
  }
}

/**
 * Acknowledges an event of an Operation this process does not hold: one that
 * an earlier Agent Service process started, or that this process ended. The
 * event is dropped; the acknowledgement only clears the Daemon's buffer.
 */
export const isTerminalEnvelope = (envelope: OperationEnvelope): boolean =>
  envelope.type === "operation.completed" ||
  envelope.type === "operation.failed" ||
  envelope.type === "operation.cancelled";

const classifyInteractionKind = (request: OpaqueObject): InteractionKind => {
  if (request.kind === "permission_review") return "permission_review";
  if (request.kind === "runtime_hook") return "runtime_hook";
  return "human";
};

const assertValidTimerMs = (value: number, name: string): number => {
  if (
    !Number.isSafeInteger(value) ||
    value <= 0 ||
    value > MAX_OPERATION_TIMER_MS
  ) {
    throw new RangeError(
      `RunnerOperationState ${name} must be a positive safe integer <= ${MAX_OPERATION_TIMER_MS}`,
    );
  }
  return value;
};

export const acknowledgeDroppedOperationEvent = (
  envelope: OperationEnvelope,
  commandId: string,
): OperationAck => createOperationAck(envelope, commandId, envelope.seq);

export const createOrphanCancel = (
  active: ActiveOperation,
  commandId: string,
): OperationCancel =>
  createCancel(
    active,
    commandId,
    "Agent Service no longer owns this operation",
  );

// Provider prepare sends the View ref in the same field order the admitted
// operation identity uses (see operationIdentity).
export const contextViewRefIdentity = (
  value: ContextViewRef,
): ContextViewRef => ({ view_digest: value.view_digest });

const operationIdentity = (
  value:
    | OperationStart
    | ActiveOperation
    | OperationInput
    | OperationPrepared
    | OperationEnvelope
    | OperationInputClosed,
): Omit<OperationAck, "type" | "command_id" | "through_seq"> => ({
  protocol_version: value.protocol_version,
  host_access: value.host_access,
  tenant_id: value.tenant_id,
  registration_id: value.registration_id,
  assignment_revision: value.assignment_revision,
  runner_id: value.runner_id,
  execution_context_key: value.execution_context_key,
  runtime_instance_id: value.runtime_instance_id,
  // Go Computer 0.2.0 retains this object as a JSON string in its identity.
  // Snapshot/jsonb key order differs from LocalContextRuntimeBackend's
  // admitted start. Restore those bytes for ACK, cancel, and input while
  // keeping every authority field and the semantic identity checks.
  context_view_ref: { view_digest: value.context_view_ref.view_digest },
  agent_id: value.agent_id,
  operation_id: value.operation_id,
  connection_epoch: value.connection_epoch,
  runner_revision: value.runner_revision,
  generation: value.generation,
  execution_lease_id: value.execution_lease_id,
  workspace_grant_id: value.workspace_grant_id,
  runtime_type: value.runtime_type,
});

const createCancel = (
  value: OperationStart | ActiveOperation,
  commandId: string,
  reason: string,
): OperationCancel => {
  const command = parseAgentToDaemonEnvelope({
    ...operationIdentity(value),
    type: "cancel",
    target: "operation",
    command_id: commandId,
    reason,
  });
  if (command.type !== "cancel" || command.target !== "operation") {
    throw new RunnerGatewayProtocolError("Invalid operation cancellation");
  }
  return command;
};

const createOperationAck = (
  value: OperationStart | ActiveOperation | OperationEnvelope,
  commandId: string,
  throughSequence: number,
): OperationAck => {
  const ack = parseAgentToDaemonEnvelope({
    ...operationIdentity(value),
    type: "operation.ack",
    command_id: commandId,
    through_seq: throughSequence,
  });
  if (ack.type !== "operation.ack") {
    throw new RunnerGatewayProtocolError("Invalid operation acknowledgement");
  }
  return ack;
};

const assertOperationIdentity = (
  expected: OperationStart | ActiveOperation,
  actual:
    | ActiveOperation
    | OperationEnvelope
    | OperationInputClosed
    | OperationPrepared,
): void => {
  const expectedIdentity = operationIdentity(expected);
  const actualIdentity = operationIdentity(actual);
  for (const key of Object.keys({
    ...expectedIdentity,
    ...actualIdentity,
  }) as Array<keyof typeof expectedIdentity>) {
    if (!isDeepStrictEqual(expectedIdentity[key], actualIdentity[key])) {
      throw new RunnerGatewayProtocolError(
        `Runner operation identity mismatch at ${key}`,
      );
    }
  }
};

interface Deferred<T> {
  readonly promise: Promise<T>;
  resolve(value: T): void;
  reject(error: unknown): void;
}

const deferred = <T>(): Deferred<T> => {
  let resolve!: (value: T) => void;
  let reject!: (error: unknown) => void;
  const promise = new Promise<T>((resolvePromise, rejectPromise) => {
    resolve = resolvePromise;
    reject = rejectPromise;
  });
  void promise.catch(() => undefined);
  return { promise, resolve, reject };
};

const MAX_QUEUED_EVENTS = 64;
const MAX_QUEUED_EVENT_BYTES = 4 * 1024 * 1024;

class AsyncValueQueue<T> implements AsyncIterable<T> {
  readonly #values: Array<{ readonly value: T; readonly bytes: number }> = [];
  readonly #waiters: Array<() => void> = [];
  readonly #spaceWaiters: Array<() => void> = [];
  #bytes = 0;
  #closed = false;
  #claimed = false;

  async push(value: T): Promise<boolean> {
    if (this.#closed) {
      return false;
    }
    const bytes = encodedBytes(value);
    if (bytes > MAX_QUEUED_EVENT_BYTES) {
      throw new RunnerGatewayProtocolError(
        "Operation event exceeds the Agent buffer limit",
      );
    }
    while (
      !this.#closed &&
      (this.#values.length >= MAX_QUEUED_EVENTS ||
        this.#bytes + bytes > MAX_QUEUED_EVENT_BYTES)
    ) {
      await new Promise<void>((resolve) => this.#spaceWaiters.push(resolve));
    }
    if (this.#closed) {
      return false;
    }
    this.#values.push({ value, bytes });
    this.#bytes += bytes;
    this.#notify();
    return true;
  }

  close(): void {
    this.#closed = true;
    this.#notify();
    this.#notifySpace();
  }

  async *[Symbol.asyncIterator](): AsyncIterator<T> {
    if (this.#claimed) {
      throw new RunnerGatewayProtocolError(
        "Operation events support exactly one consumer",
      );
    }
    this.#claimed = true;
    while (this.#values.length > 0 || !this.#closed) {
      const retained = this.#values.shift();
      if (retained !== undefined) {
        this.#bytes -= retained.bytes;
        this.#notifySpace();
        yield retained.value;
        continue;
      }
      await new Promise<void>((resolve) => this.#waiters.push(resolve));
    }
  }

  #notify(): void {
    for (const waiter of this.#waiters.splice(0)) {
      waiter();
    }
  }

  #notifySpace(): void {
    for (const waiter of this.#spaceWaiters.splice(0)) {
      waiter();
    }
  }
}

const encodedBytes = (value: unknown): number => {
  try {
    return Buffer.byteLength(JSON.stringify(value), "utf8");
  } catch {
    throw new RunnerGatewayProtocolError(
      "Operation event cannot be buffered safely",
    );
  }
};

// Codex and Antigravity name their own sessions and keep them as a thread
// id; Claude and Pi run a session id that Linger materialized.
function namesOwnSession(runtime: string): boolean {
  return (
    isSupportedLocalRuntimeType(runtime) &&
    LOCAL_RUNTIME_TRAITS[runtime].sessionIdentityMode === "server_assigned"
  );
}

const assertNever = (value: never): never => {
  throw new RunnerGatewayProtocolError(
    `Unsupported Runner envelope: ${JSON.stringify(value)}`,
  );
};

const settleWithin = <T>(
  promise: Promise<T>,
  timeoutMs: number,
  message: string,
): Promise<T> =>
  new Promise((resolve, reject) => {
    const timer = setTimeout(
      () => reject(new RunnerGatewayError(message)),
      timeoutMs,
    );
    void promise.then(
      (value) => {
        clearTimeout(timer);
        resolve(value);
      },
      (error: unknown) => {
        clearTimeout(timer);
        reject(error);
      },
    );
  });
