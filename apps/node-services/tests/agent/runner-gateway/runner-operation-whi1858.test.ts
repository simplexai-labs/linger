import { afterEach, describe, expect, it, vi } from "vitest";
import type {
  AgentToDaemonEnvelope,
  OperationStart,
} from "@linger/wire-contracts/runner-gateway/types";
import {
  createDelegatedModelLease,
  isDelegatableLocalPiEndpoint,
} from "../../../src/agent/runner-gateway/model-queue.js";
import {
  type OperationEnvelope,
  RunnerGatewayProtocolError,
  RunnerOperationInputError,
  RunnerOperationState,
} from "../../../src/agent/runner-gateway/runner-operation.js";
import { createTestRunnerGateway } from "../test-support/runner-gateway.js";
import { readyContextScope } from "../test-support/ready-context-view.js";
import { runtimeDiagnostics } from "./runtime-diagnostics-fixture.js";
import {
  acceptReadyConnection,
  defaultAgentPlacement,
  event,
  hello,
  RecordingPeer,
  runTarget,
  sequenceIds,
  settlesWithin,
} from "./runner-gateway-fixtures.js";

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const opEvent = (
  start: OperationStart,
  seq: number,
  body: Record<string, unknown>,
): OperationEnvelope => event(start, seq, body) as OperationEnvelope;

const acceptStart = async (
  connection: Awaited<ReturnType<typeof acceptReadyConnection>>,
  start: OperationStart,
) => {
  await connection.receive(
    event(start, 1, {
      type: "operation.accepted",
      command_id: start.command_id,
      runner_pid: 100,
    }),
  );
};

const makeYieldable = async (
  connection: Awaited<ReturnType<typeof acceptReadyConnection>>,
  start: OperationStart,
  turnId = "turn-1",
) => {
  await connection.receive(
    event(start, 2, {
      type: "operation.event",
      event: {
        type: "run.started",
        turn_id: turnId,
        session: { threadId: "session-1", canYield: true },
      },
    }),
  );
  await connection.receive(
    event(start, 3, {
      type: "operation.event",
      event: {
        type: "tool.called",
        call_id: "call-1",
        tool_name: "read",
        input: {},
      },
    }),
  );
};

describe("WHI-1858: approval/interaction timeout and cleanup invariants", () => {
  it("expires a timed-out permission_review and immediately wakes waiting interactive runs (fake timers)", async () => {
    vi.useFakeTimers();
    const gateway = createTestRunnerGateway({
      createId: sequenceIds(),
      permissionReviewTimeoutMs: 5_000,
      runtimeHookTimeoutMs: 2_000,
    });
    const peer = new RecordingPeer();
    const connection = await acceptReadyConnection(gateway, peer, {
      ...hello([], 1),
      runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
    });
    try {
      const task = await gateway.startOperation({
        ...runTarget(),
        runKind: "task",
      });
      const start = peer.sent.find(
        (cmd): cmd is OperationStart => cmd.type === "operation.start",
      )!;
      await acceptStart(connection, start);
      await makeYieldable(connection, start);

      // Permission review arrives: blocks yield until settled or expired.
      await connection.receive(
        event(start, 4, {
          type: "operation.event",
          event: {
            type: "human_interaction.requested",
            request: {
              kind: "permission_review",
              request_id: "perm-timeout-1",
            },
          },
        }),
      );

      // Interactive chat queues behind the task; task cannot yield yet.
      const chatPromise = gateway.startOperation({
        ...runTarget(),
        ...readyContextScope("chat"),
        runKind: "chat",
      });
      await vi.advanceTimersByTimeAsync(4_999);
      expect(peer.sent.some((cmd) => cmd.type === "cancel")).toBe(false);

      // At 5_000 ms the bounded review expires and wakes yield recheck.
      await vi.advanceTimersByTimeAsync(1);
      expect(peer.sent.find((cmd) => cmd.type === "cancel")).toMatchObject({
        operation_id: start.operation_id,
        reason: "scheduler_yield",
      });

      const yielded = expect(task.result).rejects.toMatchObject({
        session: { threadId: "session-1" },
      });
      await connection.receive(
        event(start, 5, {
          type: "operation.cancelled",
          reason: "scheduler_yield",
        }),
      );
      await yielded;
      const chat = await chatPromise;
      void chat.result.catch(() => undefined);
    } finally {
      connection.disconnect();
    }
  });

  it("uses faster runtime_hook timeout while preserving indefinite human questions", async () => {
    vi.useFakeTimers();
    const onSchedulingChange = vi.fn();
    const op = new RunnerOperationState({
      target: { ...runTarget(), runKind: "task" },
      connectionEpoch: 1,
      runnerRevision: 1,
      createId: sequenceIds(),
      send: async () => {},
      cancelTimeoutMs: 1_000,
      permissionReviewTimeoutMs: 25_000,
      runtimeHookTimeoutMs: 1_500,
      onSchedulingChange,
      runtimeAssignment: { registrationId: "reg-1", assignmentRevision: 1 },
    });
    await op.receive(
      opEvent(op.start, 1, {
        type: "operation.accepted",
        command_id: op.start.command_id,
        runner_pid: 100,
      }),
    );
    await op.receive(
      opEvent(op.start, 2, {
        type: "operation.event",
        event: {
          type: "run.started",
          turn_id: "turn-1",
          session: { threadId: "thread-1", canYield: true },
        },
      }),
    );
    await op.receive(
      opEvent(op.start, 3, {
        type: "operation.event",
        event: {
          type: "tool.called",
          call_id: "call-1",
          tool_name: "read",
          input: {},
        },
      }),
    );
    // Stop hook arrives: expires at 1_500 ms.
    await op.receive(
      opEvent(op.start, 4, {
        type: "operation.event",
        event: {
          type: "human_interaction.requested",
          request: {
            kind: "runtime_hook",
            hook: "stop",
            request_id: "hook-1",
          },
        },
      }),
    );
    expect(op.yieldBlocker).toBe("interaction");
    await vi.advanceTimersByTimeAsync(1_500);
    expect(op.yieldBlocker).toBeUndefined();
    expect(onSchedulingChange).toHaveBeenCalledTimes(1);

    // Ordinary human question does NOT expire prematurely after 60s.
    await op.receive(
      opEvent(op.start, 5, {
        type: "operation.event",
        event: {
          type: "human_interaction.requested",
          request: { kind: "question", request_id: "human-q-1" },
        },
      }),
    );
    expect(op.yieldBlocker).toBe("interaction");
    await vi.advanceTimersByTimeAsync(60_000);
    expect(op.yieldBlocker).toBe("interaction");
    expect(op.pendingInteractionCount).toBe(1);
  });

  it("clears bounded interaction on rejected/closed runtime_response, preserves human question on non-no_active_turn rejection", async () => {
    vi.useFakeTimers();
    const sent: AgentToDaemonEnvelope[] = [];
    const onSchedulingChange = vi.fn();
    const op = new RunnerOperationState({
      target: { ...runTarget(), runKind: "task" },
      connectionEpoch: 1,
      runnerRevision: 1,
      createId: sequenceIds(),
      send: async (cmd) => {
        sent.push(cmd);
      },
      cancelTimeoutMs: 1_000,
      permissionReviewTimeoutMs: 10_000,
      onSchedulingChange,
      runtimeAssignment: { registrationId: "reg-1", assignmentRevision: 1 },
    });
    await op.receive(
      opEvent(op.start, 1, {
        type: "operation.accepted",
        command_id: op.start.command_id,
        runner_pid: 100,
      }),
    );
    await op.receive(
      opEvent(op.start, 2, {
        type: "operation.event",
        event: {
          type: "run.started",
          turn_id: "turn-1",
          session: { threadId: "thread-1", canYield: true },
        },
      }),
    );
    await op.receive(
      opEvent(op.start, 3, {
        type: "operation.event",
        event: {
          type: "tool.called",
          call_id: "call-1",
          tool_name: "read",
          input: {},
        },
      }),
    );
    // 1. Bounded permission review rejected by Daemon (e.g. Daemon already timed out).
    await op.receive(
      opEvent(op.start, 4, {
        type: "operation.event",
        event: {
          type: "human_interaction.requested",
          request: { kind: "permission_review", request_id: "perm-rej-1" },
        },
      }),
    );
    const respPromise = op
      .handle()
      .input({
        expectedTurnId: "turn-1",
        input: {
          type: "text",
          text: "",
          runtime_response: {
            request_id: "perm-rej-1",
            payload: { decision: "allow" },
          },
        },
      })
      .catch((err: unknown) => err);
    await vi.advanceTimersByTimeAsync(0);
    const inputCmd = sent.at(-1)!;
    if (inputCmd.type !== "operation.input")
      throw new Error("expected operation.input");
    await op.receive(
      opEvent(op.start, 5, {
        type: "operation.input_result",
        command_id: inputCmd.command_id,
        outcome: "rejected",
        expected_turn_id: "turn-1",
        effect: "definitely_not_applied",
        reason: "rejected",
        message: "review already timed out",
      }),
    );
    expect(await respPromise).toBeInstanceOf(RunnerOperationInputError);
    expect(op.pendingInteractionCount).toBe(0);
    expect(op.yieldBlocker).toBeUndefined();

    // 2. Indefinite human question rejected pre-delivery (not no_active_turn) stays tracked.
    await op.receive(
      opEvent(op.start, 6, {
        type: "operation.event",
        event: {
          type: "human_interaction.requested",
          request: { kind: "question", request_id: "human-q-2" },
        },
      }),
    );
    const qPromise = op
      .handle()
      .input({
        expectedTurnId: "turn-1",
        input: {
          type: "text",
          text: "",
          runtime_response: {
            request_id: "human-q-2",
            payload: { answer: "yes" },
          },
        },
      })
      .catch((err: unknown) => err);
    await vi.advanceTimersByTimeAsync(0);
    const qCmd = sent.at(-1)!;
    if (qCmd.type !== "operation.input")
      throw new Error("expected operation.input");
    await op.receive(
      opEvent(op.start, 7, {
        type: "operation.input_result",
        command_id: qCmd.command_id,
        outcome: "rejected",
        expected_turn_id: "turn-1",
        effect: "definitely_not_applied",
        reason: "rejected",
        message: "transient context view error",
      }),
    );
    expect(await qPromise).toBeInstanceOf(RunnerOperationInputError);
    expect(op.pendingInteractionCount).toBe(1);
    expect(op.yieldBlocker).toBe("interaction");
  });

  it("handles two overlapping reviews independently and unblocks pending_input when a response receipt is lost", async () => {
    vi.useFakeTimers();
    const sent: AgentToDaemonEnvelope[] = [];
    const onSchedulingChange = vi.fn();
    const op = new RunnerOperationState({
      target: { ...runTarget(), runKind: "task" },
      connectionEpoch: 1,
      runnerRevision: 1,
      createId: sequenceIds(),
      send: async (cmd) => {
        sent.push(cmd);
      },
      cancelTimeoutMs: 1_000,
      permissionReviewTimeoutMs: 4_000,
      onSchedulingChange,
      runtimeAssignment: { registrationId: "reg-1", assignmentRevision: 1 },
    });
    await op.receive(
      opEvent(op.start, 1, {
        type: "operation.accepted",
        command_id: op.start.command_id,
        runner_pid: 100,
      }),
    );
    await op.receive(
      opEvent(op.start, 2, {
        type: "operation.event",
        event: {
          type: "run.started",
          turn_id: "turn-1",
          session: { threadId: "thread-1", canYield: true },
        },
      }),
    );
    await op.receive(
      opEvent(op.start, 3, {
        type: "operation.event",
        event: {
          type: "tool.called",
          call_id: "call-1",
          tool_name: "read",
          input: {},
        },
      }),
    );

    // Review A arrives at t=0; response is sent, receipt is lost.
    await op.receive(
      opEvent(op.start, 4, {
        type: "operation.event",
        event: {
          type: "human_interaction.requested",
          request: { kind: "permission_review", request_id: "perm-A" },
        },
      }),
    );
    const respA = op
      .handle()
      .input({
        expectedTurnId: "turn-1",
        input: {
          type: "text",
          text: "",
          runtime_response: {
            request_id: "perm-A",
            payload: { decision: "allow" },
          },
        },
      })
      .catch((err: unknown) => err);
    await vi.advanceTimersByTimeAsync(0);
    const cmdA = sent.at(-1)!;
    if (cmdA.type !== "operation.input")
      throw new Error("expected operation.input");

    // Review B arrives at t=2_000.
    await vi.advanceTimersByTimeAsync(2_000);
    await op.receive(
      opEvent(op.start, 5, {
        type: "operation.event",
        event: {
          type: "human_interaction.requested",
          request: { kind: "permission_review", request_id: "perm-B" },
        },
      }),
    );

    // At t=4_000: Review A expires AND settles its unanswered response as uncertain.
    // Review B is STILL active, so yieldBlocker stays "interaction".
    await vi.advanceTimersByTimeAsync(2_000);
    expect(await respA).toMatchObject({
      name: "RunnerOperationInputError",
      effect: "uncertain",
      reason: "interaction_timeout",
    });
    expect(op.pendingInteractionCount).toBe(1);
    expect(op.yieldBlocker).toBe("interaction");
    expect(onSchedulingChange).not.toHaveBeenCalled();

    // Late input_result for A arrives at seq 6: advances lastSequence and ACKs cleanly!
    const lateAck = await op.receive(
      opEvent(op.start, 6, {
        type: "operation.input_result",
        command_id: cmdA.command_id,
        outcome: "accepted",
        turn_id: "turn-1",
      }),
    );
    expect(lateAck?.through_seq).toBe(6);
    expect(op.lastSequence).toBe(6);

    // At t=6_000: Review B expires too -> BOTH interaction & pending_input clear!
    await vi.advanceTimersByTimeAsync(2_000);
    expect(op.pendingInteractionCount).toBe(0);
    expect(op.yieldBlocker).toBeUndefined();
    expect(onSchedulingChange).toHaveBeenCalledTimes(1);

    // Late response after expiry MUST be rejected immediately without re-adding pending_input!
    await expect(
      op.handle().input({
        expectedTurnId: "turn-1",
        input: {
          type: "text",
          text: "",
          runtime_response: {
            request_id: "perm-B",
            payload: { decision: "allow" },
          },
        },
      }),
    ).rejects.toMatchObject({
      effect: "definitely_not_applied",
      reason: "no_active_turn",
    });
    expect(op.yieldBlocker).toBeUndefined();
  });

  it("rejects duplicate in-flight bounded responses and settles on expiry even if transport send stalls", async () => {
    vi.useFakeTimers();
    const stalledSend = new Promise<void>(() => {});
    const op = new RunnerOperationState({
      target: { ...runTarget(), runKind: "task" },
      connectionEpoch: 1,
      runnerRevision: 1,
      createId: sequenceIds(),
      send: () => stalledSend,
      cancelTimeoutMs: 1_000,
      permissionReviewTimeoutMs: 3_000,
      runtimeAssignment: { registrationId: "reg-1", assignmentRevision: 1 },
    });
    await op.receive(
      opEvent(op.start, 1, {
        type: "operation.accepted",
        command_id: op.start.command_id,
        runner_pid: 100,
      }),
    );
    await op.receive(
      opEvent(op.start, 2, {
        type: "operation.event",
        event: {
          type: "run.started",
          turn_id: "turn-1",
          session: { threadId: "thread-1", canYield: true },
        },
      }),
    );
    await op.receive(
      opEvent(op.start, 3, {
        type: "operation.event",
        event: {
          type: "tool.called",
          call_id: "call-1",
          tool_name: "read",
          input: {},
        },
      }),
    );
    await op.receive(
      opEvent(op.start, 4, {
        type: "operation.event",
        event: {
          type: "human_interaction.requested",
          request: { kind: "permission_review", request_id: "perm-stall" },
        },
      }),
    );
    // First response starts; its transport send stalls forever.
    const firstResp = op
      .handle()
      .input({
        expectedTurnId: "turn-1",
        input: {
          type: "text",
          text: "",
          runtime_response: {
            request_id: "perm-stall",
            payload: { decision: "allow" },
          },
        },
      })
      .catch((err: unknown) => err);
    await vi.advanceTimersByTimeAsync(0);

    // Duplicate response while first is still pending is rejected immediately.
    await expect(
      op.handle().input({
        expectedTurnId: "turn-1",
        input: {
          type: "text",
          text: "",
          runtime_response: {
            request_id: "perm-stall",
            payload: { decision: "allow" },
          },
        },
      }),
    ).rejects.toMatchObject({
      effect: "definitely_not_applied",
      reason: "rejected",
    });

    // At 3_000 ms, expiry settles firstResp despite the stalled transport send!
    await vi.advanceTimersByTimeAsync(3_000);
    expect(await firstResp).toMatchObject({
      name: "RunnerOperationInputError",
      effect: "uncertain",
      reason: "interaction_timeout",
    });
    expect(op.yieldBlocker).toBeUndefined();
  });
});

describe("WHI-1858: cancel path holds slot until engine confirms stop across ALL run kinds", () => {
  it.each(["chat", "routine", "follow_up", "task"] as const)(
    "holds slot and ModelLease for accepted %s until operation.cancelled arrives (zero oversubscription)",
    async (runKind) => {
      vi.useFakeTimers();
      const gateway = createTestRunnerGateway({
        createId: sequenceIds(),
        operationCancelTimeoutMs: 50,
        stoppedTaskGraceMs: 5_000,
      });
      const peer = new RecordingPeer();
      const connection = await acceptReadyConnection(gateway, peer, {
        ...hello([], 1),
        runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
      });
      try {
        const op = await gateway.startOperation({ ...runTarget(), runKind });
        const start = peer.sent.find(
          (cmd): cmd is OperationStart => cmd.type === "operation.start",
        )!;
        await acceptStart(connection, start);

        const opResult = op.result.catch((err: unknown) => err);
        const cancelPromise = op.cancel("user_stop");

        // Advance past cancelTimeoutMs (50ms) into stop grace (5_000ms).
        await vi.advanceTimersByTimeAsync(200);
        await cancelPromise;

        // A new chat in a different context AND same context MUST stay queued!
        let nextStarted = false;
        const nextOp = gateway
          .startOperation({
            ...runTarget(),
            ...readyContextScope("next"),
            runKind: "chat",
          })
          .then((handle) => {
            nextStarted = true;
            return handle;
          });
        await vi.advanceTimersByTimeAsync(500);
        expect(nextStarted).toBe(false);
        expect(
          peer.sent.filter((cmd) => cmd.type === "operation.start"),
        ).toHaveLength(1);

        // Late new input during cancel grace must be rejected immediately.
        await expect(
          op.input({
            expectedTurnId: "turn-1",
            input: { type: "text", text: "late approval" },
          }),
        ).rejects.toMatchObject({
          effect: "definitely_not_applied",
          reason: "no_active_turn",
        });

        // Engine confirms stop -> releases slot & lease, admits nextOp cleanly!
        await connection.receive(
          event(start, 2, {
            type: "operation.cancelled",
            reason: "user_stop",
          }),
        );
        expect(await opResult).toMatchObject({ code: "cancelled" });
        const admitted = await nextOp;
        expect(nextStarted).toBe(true);
        void admitted.result.catch(() => undefined);
      } finally {
        connection.disconnect();
      }
    },
  );

  it("handles late input_result during cancel grace cleanly while preserving protocol checks", async () => {
    vi.useFakeTimers();
    const sent: AgentToDaemonEnvelope[] = [];
    const op = new RunnerOperationState({
      target: { ...runTarget(), runKind: "chat" },
      connectionEpoch: 1,
      runnerRevision: 1,
      createId: sequenceIds(),
      send: async (cmd) => {
        sent.push(cmd);
      },
      cancelTimeoutMs: 50,
      stoppedTaskGraceMs: 5_000,
      runtimeAssignment: { registrationId: "reg-1", assignmentRevision: 1 },
    });
    await op.receive(
      opEvent(op.start, 1, {
        type: "operation.accepted",
        command_id: op.start.command_id,
        runner_pid: 100,
      }),
    );
    const inputOutcome = op
      .handle()
      .input({
        expectedTurnId: "turn-1",
        input: { type: "text", text: "steer" },
      })
      .catch((err: unknown) => err);
    await vi.advanceTimersByTimeAsync(0);
    const inputCmd = sent.at(-1)!;
    if (inputCmd.type !== "operation.input")
      throw new Error("expected operation.input");

    const cancelPromise = op.handle().cancel("user_stop");
    await vi.advanceTimersByTimeAsync(50);
    await cancelPromise;

    // Input became cancel_uncertain immediately at cancelTimeoutMs.
    expect(await inputOutcome).toMatchObject({
      name: "RunnerOperationInputError",
      effect: "uncertain",
      reason: "transport",
    });

    // Wrong turn id MUST still throw RunnerGatewayProtocolError!
    await expect(
      op.receive(
        opEvent(op.start, 2, {
          type: "operation.input_result",
          command_id: inputCmd.command_id,
          outcome: "accepted",
          turn_id: "wrong-turn",
        }),
      ),
    ).rejects.toBeInstanceOf(RunnerGatewayProtocolError);

    // Correct turn id & sequence advances lastSequence and ACKs cleanly!
    const ack = await op.receive(
      opEvent(op.start, 2, {
        type: "operation.input_result",
        command_id: inputCmd.command_id,
        outcome: "accepted",
        turn_id: "turn-1",
      }),
    );
    expect(ack?.through_seq).toBe(2);
    expect(op.lastSequence).toBe(2);

    // Subsequent terminal at seq 3 arrives without sequence gap.
    const terminalAck = await op.receive(
      opEvent(op.start, 3, {
        type: "operation.cancelled",
        reason: "user_stop",
      }),
    );
    expect(terminalAck?.through_seq).toBe(3);
    expect(op.terminal).toBe(true);
  });

  it("fences unaccepted cancelled start across reconnect until Daemon confirms absent or orphan terminal arrives", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 60_000,
      operationCancelTimeoutMs: 20,
      createId: sequenceIds(),
    });
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(gateway, peer1, {
      ...hello([], 1),
      runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
    });
    const op = await gateway.startOperation(runTarget());
    const start = peer1.sent.find(
      (cmd): cmd is OperationStart => cmd.type === "operation.start",
    )!;
    // Acceptance frame lost, connection drops, caller cancels.
    conn1.disconnect();
    await op.cancel("user_stop");
    await expect(op.result).rejects.toMatchObject({ code: "cancelled" });

    // Reconnect where Daemon reports it DID admit the lost-acceptance operation!
    const peer2 = new RecordingPeer();
    const conn2 = await acceptReadyConnection(gateway, peer2, {
      ...hello(
        [
          {
            tenant_id: start.tenant_id,
            runner_id: start.runner_id,
            protocol_version: start.protocol_version,
            host_access: start.host_access,
            registration_id: start.registration_id,
            assignment_revision: start.assignment_revision,
            execution_context_key: start.execution_context_key,
            runtime_instance_id: start.runtime_instance_id,
            context_view_ref: start.context_view_ref,
            agent_id: start.agent_id,
            operation_id: start.operation_id,
            connection_epoch: start.connection_epoch,
            runner_revision: start.runner_revision,
            generation: start.generation,
            execution_lease_id: start.execution_lease_id,
            workspace_grant_id: start.workspace_grant_id,
            runtime_type: start.runtime_type,
            kind: start.request.kind,
            last_emitted_seq: 1,
            last_acked_seq: 0,
          },
        ],
        1,
      ),
      runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
    });
    try {
      // Orphan cancel was sent and NO replay of operation.start!
      expect(peer2.sent.map((frame) => frame.type)).toEqual([
        "runner.welcome",
        "cancel",
      ]);
      // BOTH same-context AND another context on the same single-slot endpoint stay fenced!
      const nextSameContext = gateway.startOperation(runTarget());
      const nextOtherContext = gateway.startOperation({
        ...runTarget(),
        ...readyContextScope("other"),
      });
      expect(await settlesWithin(nextSameContext, 25)).toBe(false);
      expect(await settlesWithin(nextOtherContext, 25)).toBe(false);

      // Once Daemon emits orphan terminal stop, held ModelLease releases so
      // nextOtherContext starts immediately, and once it completes, nextSameContext
      // starts too (proving the Context fence was also cleared!).
      await conn2.receive(
        event(start, 2, {
          type: "operation.cancelled",
          reason: "Agent Service no longer owns this operation",
        }),
      );
      const otherStarted = await nextOtherContext;
      expect(otherStarted.operationId).not.toBe(start.operation_id);
      const otherStart = peer2.sent.find(
        (cmd): cmd is OperationStart =>
          cmd.type === "operation.start" &&
          cmd.operation_id === otherStarted.operationId,
      )!;
      await acceptStart(conn2, otherStart);
      await conn2.receive(
        event(otherStart, 2, {
          type: "operation.cancelled",
          reason: "done",
        }),
      );
      await otherStarted.result.catch(() => undefined);

      const sameStarted = await nextSameContext;
      expect(sameStarted.operationId).not.toBe(start.operation_id);
      expect(sameStarted.operationId).not.toBe(otherStarted.operationId);
      void sameStarted.result.catch(() => undefined);
    } finally {
      conn2.disconnect();
    }
  });

  it("settles an unaccepted cancellation cleanly during reconnect absence without leaving a stale Context fence", async () => {
    vi.useFakeTimers();
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 60_000,
      operationCancelTimeoutMs: 5_000,
      createId: sequenceIds(),
    });
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(gateway, peer1, {
      ...hello([], 1),
      runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
    });
    const op = await gateway.startOperation(runTarget());
    conn1.disconnect();

    // Cancel begins BEFORE reconnect, with a long cancel timeout (5s).
    const opResult = op.result.catch((err: unknown) => err);
    const cancelPromise = op.cancel("user_stop");

    // Reconnect BEFORE cancelTimeoutMs with empty active_operations (authoritative absence!).
    const peer2 = new RecordingPeer();
    const conn2 = await acceptReadyConnection(gateway, peer2, {
      ...hello([], 1),
      runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
    });
    try {
      expect(peer2.sent.map((f) => f.type)).toEqual(["runner.welcome"]);
      await cancelPromise;
      expect(await opResult).toMatchObject({ code: "cancelled" });

      // Same-Context admission succeeds immediately (no stale fence!).
      const next = await gateway.startOperation(runTarget());
      expect(next.operationId).not.toBe(op.operationId);
      void next.result.catch(() => undefined);
    } finally {
      conn2.disconnect();
    }
  });

  it("bounds backpressure cancellation through the connection handler without closing the shared WebSocket", async () => {
    vi.useFakeTimers();
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 60_000,
      operationCancelTimeoutMs: 50,
      stoppedTaskGraceMs: 200,
      createId: sequenceIds(),
    });
    const peer = new RecordingPeer();
    const connection = await acceptReadyConnection(gateway, peer, {
      ...hello([], 2),
      runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
    });
    try {
      const op = await gateway.startOperation({
        ...runTarget(),
        runKind: "chat",
      });
      const start = peer.sent.find(
        (cmd): cmd is OperationStart => cmd.type === "operation.start",
      )!;
      await acceptStart(connection, start);
      for (let seq = 2; seq <= 65; seq++) {
        await connection.receive(
          event(start, seq, {
            type: "operation.event",
            event: { type: "message.delta", message_id: "m1", delta: "x" },
          }),
        );
      }
      // Seq 66 blocks on AsyncValueQueue backpressure.
      const blockedReceive = connection.receive(
        event(start, 66, {
          type: "operation.event",
          event: { type: "message.delta", message_id: "m1", delta: "y" },
        }),
      );

      const cancelPromise = op.cancel("user_stop");
      expect(peer.sent.some((cmd) => cmd.type === "cancel")).toBe(true);
      await vi.advanceTimersByTimeAsync(50);
      await cancelPromise;

      // Grace expires -> #complete closes #events; blockedReceive resolves cleanly with ACK 66 and ZERO 1002 close!
      const outcome = op.result.catch((err: unknown) => err);
      await vi.advanceTimersByTimeAsync(200);
      await blockedReceive;
      expect(await outcome).toMatchObject({ code: "cancelled" });
      expect(peer.closed).toEqual([]);
      expect(
        peer.sent.filter((f) => f.type === "operation.ack").at(-1),
      ).toMatchObject({ through_seq: 66 });

      // An unrelated operation on the same connection still starts and completes cleanly!
      const sibling = await gateway.startOperation({
        ...runTarget(),
        ...readyContextScope("sibling"),
      });
      const sibStart = peer.sent
        .filter((cmd): cmd is OperationStart => cmd.type === "operation.start")
        .at(-1)!;
      await acceptStart(connection, sibStart);
      await connection.receive(
        event(sibStart, 2, {
          type: "operation.completed",
          result: { type: "run", final_response: "ok", session: {} },
        }),
      );
      await expect(sibling.result).resolves.toMatchObject({
        final_response: "ok",
      });
    } finally {
      connection.disconnect();
    }
  });

  it("does not re-acquire a suspended ModelLease on run.background_resumed after cancellation starts", async () => {
    vi.useFakeTimers();
    const gateway = createTestRunnerGateway({
      createId: sequenceIds(),
      operationCancelTimeoutMs: 50,
      stoppedTaskGraceMs: 1_000,
    });
    const peer = new RecordingPeer();
    const connection = await acceptReadyConnection(gateway, peer, {
      ...hello([], 1),
      runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
    });
    try {
      const op = await gateway.startOperation({
        ...runTarget(),
        runKind: "task",
      });
      const start = peer.sent.find(
        (cmd): cmd is OperationStart => cmd.type === "operation.start",
      )!;
      await acceptStart(connection, start);
      await connection.receive(
        event(start, 2, {
          type: "operation.event",
          event: {
            type: "run.background_waiting",
            observed_at_unix_ms: 1_000,
            tools: [
              {
                call_id: "bg-1",
                tool_name: "shell",
                started_at_unix_ms: 1_000,
              },
            ],
          },
        }),
      );
      // Cancel starts while suspended; a competing chat takes the single slot.
      const cancelPromise = op.cancel("user_stop");
      const chat = await gateway.startOperation({
        ...runTarget(),
        ...readyContextScope("chat"),
        runKind: "chat",
      });
      void chat.result.catch(() => undefined);

      // Late background_resumed arrives during cancel grace: must NOT re-queue lease!
      await connection.receive(
        event(start, 3, {
          type: "operation.event",
          event: {
            type: "run.background_resumed",
            observed_at_unix_ms: 1_100,
            trigger: "background_continuation",
          },
        }),
      );
      await vi.advanceTimersByTimeAsync(50);
      await cancelPromise;

      const opResult = op.result.catch((err: unknown) => err);
      await connection.receive(
        event(start, 4, {
          type: "operation.cancelled",
          reason: "user_stop",
        }),
      );
      expect(await opResult).toMatchObject({ code: "cancelled" });
    } finally {
      connection.disconnect();
    }
  });
});

describe("Wave 3.3: default-off endpoint-scoped local Pi queue delegation", () => {
  it("identifies only concrete managed-local Pi models as delegatable", () => {
    expect(
      isDelegatableLocalPiEndpoint({
        computerId: "c1",
        runtimeType: "pi",
        model: "localmodels-lib-qwen4/qwen4-35b",
      }),
    ).toBe(true);
    expect(
      isDelegatableLocalPiEndpoint({
        computerId: "c1",
        runtimeType: "pi",
        model: "localmodels-library/localmodels-lib-qwen4/qwen4-35b",
      }),
    ).toBe(true);
    expect(
      isDelegatableLocalPiEndpoint({
        computerId: "c1",
        runtimeType: "pi",
        model: "localmodels/localmodels-agent",
      }),
    ).toBe(false);
    expect(
      isDelegatableLocalPiEndpoint({
        computerId: "c1",
        runtimeType: "pi",
        model: "localmodels-byok/gpt-4.1",
      }),
    ).toBe(false);
    expect(
      isDelegatableLocalPiEndpoint({
        computerId: "c1",
        runtimeType: "codex",
        model: "localmodels-lib-qwen4/qwen4-35b",
      }),
    ).toBe(false);
  });

  it("createDelegatedModelLease satisfies ModelLease borrow/suspend/resume/release invariants", async () => {
    const released: string[] = [];
    const controller = new AbortController();
    const lease = createDelegatedModelLease(controller.signal, (outcome) => {
      released.push(outcome.outcome);
    });
    expect(lease.suspended).toBe(false);
    lease.suspend();
    expect(lease.suspended).toBe(true);
    const aborted = new AbortController();
    aborted.abort(new Error("resume aborted"));
    await expect(lease.resume(aborted.signal)).rejects.toThrow(
      "resume aborted",
    );
    await lease.resume();
    expect(lease.suspended).toBe(false);

    const borrowed = lease.borrow();
    lease.release({ outcome: "completed" });
    // Still held by borrower until borrower releases.
    expect(released).toEqual([]);
    expect(() => lease.borrow()).toThrow("released");
    borrowed.release({ outcome: "completed" });
    borrowed.release({ outcome: "completed" }); // idempotent
    lease.release({ outcome: "completed" }); // idempotent
    expect(released).toEqual(["completed"]);
  });

  it("bypasses Node ModelQueue for delegated concrete local Pi while preserving BYOK/Codex limits", async () => {
    const localModel = "localmodels-lib-qwen4/qwen4-35b";
    const gateway = createTestRunnerGateway({
      createId: sequenceIds(),
      isLocalQueueDelegated: (endpoint) =>
        endpoint.computerId === "runner-local" &&
        endpoint.runtimeType === "pi" &&
        endpoint.model === localModel,
    });
    const peer = new RecordingPeer();
    const connection = await acceptReadyConnection(
      gateway,
      peer,
      {
        ...hello([], 4),
        runtimes: ["pi", "codex"],
        runtime_diagnostics: runtimeDiagnostics({
          link: "api",
          ready: ["pi", "codex"],
        }),
      },
      { ...defaultAgentPlacement(), runtime: { type: "pi" } },
    );
    try {
      const ac = new AbortController();
      // 3 concurrent leases on delegated concrete local Pi admit immediately without Node blocking.
      const l1 = await gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: localModel,
        },
        { kind: "chat", priority: 10, key: "k1" },
        ac.signal,
      );
      const l2 = await gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: localModel,
        },
        { kind: "chat", priority: 10, key: "k2" },
        ac.signal,
      );
      const l3 = await gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: localModel,
        },
        { kind: "chat", priority: 10, key: "k3" },
        ac.signal,
      );
      l1.release({ outcome: "completed" });
      l2.release({ outcome: "completed" });
      l3.release({ outcome: "completed" });

      // BYOK Pi still enforces Node ModelQueue limit of 1.
      const b1 = await gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: "localmodels-byok/gpt-4.1",
        },
        { kind: "chat", priority: 10, key: "b1" },
        ac.signal,
      );
      const b2 = gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: "localmodels-byok/gpt-4.1",
        },
        { kind: "chat", priority: 10, key: "b2" },
        ac.signal,
      );
      expect(await settlesWithin(b2, 20)).toBe(false);
      b1.release({ outcome: "completed" });
      (await b2).release({ outcome: "completed" });

      // Codex (non-delegated) still enforces its Node ModelQueue limit of 1.
      const c1 = await gateway.acquireModelCall(
        { computerId: "runner-local", runtimeType: "codex" },
        { kind: "chat", priority: 10, key: "c1" },
        ac.signal,
      );
      const c2 = gateway.acquireModelCall(
        { computerId: "runner-local", runtimeType: "codex" },
        { kind: "chat", priority: 10, key: "c2" },
        ac.signal,
      );
      expect(await settlesWithin(c2, 20)).toBe(false);
      c1.release({ outcome: "completed" });
      (await c2).release({ outcome: "completed" });
    } finally {
      connection.disconnect();
    }
  });

  it("revalidates borrowed delegated leases across reconnect onto a non-delegated legacy connection", async () => {
    const localModel = "localmodels-lib-qwen4/qwen4-35b";
    let delegatedEpoch = 1;
    const gateway = createTestRunnerGateway({
      createId: sequenceIds(),
      isLocalQueueDelegated: (endpoint, epoch) =>
        epoch === delegatedEpoch &&
        endpoint.computerId === "runner-local" &&
        endpoint.runtimeType === "pi" &&
        endpoint.model === localModel,
    });
    const piHello = () => ({
      ...hello([], 4),
      daemon_version: "0.78.0",
      runtimes: ["pi" as const],
      runtime_diagnostics: runtimeDiagnostics({
        link: "api",
        ready: ["pi"],
      }),
    });
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(gateway, peer1, piHello(), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi" },
    });
    const ac = new AbortController();
    // Acquire delegated lease on connection epoch 1.
    const delegatedLease = await gateway.acquireModelCall(
      { computerId: "runner-local", runtimeType: "pi", model: localModel },
      { kind: "chat", priority: 10, key: "k-epoch-1" },
      ac.signal,
    );

    // Replace connection with epoch 2 (non-delegated!).
    conn1.disconnect();
    delegatedEpoch = -1;
    const peer2 = new RecordingPeer();
    const conn2 = await acceptReadyConnection(gateway, peer2, piHello(), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi" },
    });
    try {
      // Occupy epoch 2's single Node ModelQueue slot for localModel.
      const holder = await gateway.acquireModelCall(
        { computerId: "runner-local", runtimeType: "pi", model: localModel },
        { kind: "chat", priority: 10, key: "holder-epoch-2" },
        ac.signal,
      );
      // Invoke using the stale borrowed delegatedLease from epoch 1: MUST NOT bypass Node ModelQueue on epoch 2!
      const invokePromise = gateway.invokeModel("runner-local", {
        tenantId: "tenant-acme",
        ownerActorId: "actor-alice",
        agentId: "agent-reviewer",
        runtimeType: "pi",
        model: localModel,
        mode: "text",
        reasoningEffort: "low",
        input: "hello",
        timeoutMs: 5_000,
        callLease: delegatedLease,
        queue: { kind: "chat", priority: 10, key: "inv-epoch-2" },
        signal: ac.signal,
      });
      expect(await settlesWithin(invokePromise, 25)).toBe(false);
      expect(
        peer2.sent.filter(
          (f) => f.type === "execute" && f.kind === "model_invoke",
        ),
      ).toHaveLength(0);

      // Releasing holder allows invokePromise to acquire a real epoch-2 lease and dispatch!
      holder.release({ outcome: "completed" });
      await vi.waitFor(() =>
        expect(
          peer2.sent.filter(
            (f) => f.type === "execute" && f.kind === "model_invoke",
          ),
        ).toHaveLength(1),
      );
      delegatedLease.release({ outcome: "completed" });
      ac.abort();
      await invokePromise.catch(() => undefined);
    } finally {
      conn2.disconnect();
    }
  });

  it("does not clear an unconfirmed cancellation fence when a terminal carries a mismatched execution_lease_id", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 60_000,
      operationCancelTimeoutMs: 20,
      stoppedTaskGraceMs: 5_000,
      createId: sequenceIds(),
    });
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(gateway, peer1, {
      ...hello([], 1),
      runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
    });
    const op = await gateway.startOperation(runTarget());
    const start = peer1.sent.find(
      (cmd): cmd is OperationStart => cmd.type === "operation.start",
    )!;
    conn1.disconnect();
    await op.cancel("user_stop");
    await expect(op.result).rejects.toMatchObject({ code: "cancelled" });

    const peer2 = new RecordingPeer();
    const conn2 = await acceptReadyConnection(gateway, peer2, {
      ...hello(
        [
          {
            tenant_id: start.tenant_id,
            runner_id: start.runner_id,
            protocol_version: start.protocol_version,
            host_access: start.host_access,
            registration_id: start.registration_id,
            assignment_revision: start.assignment_revision,
            execution_context_key: start.execution_context_key,
            runtime_instance_id: start.runtime_instance_id,
            context_view_ref: start.context_view_ref,
            agent_id: start.agent_id,
            operation_id: start.operation_id,
            connection_epoch: start.connection_epoch,
            runner_revision: start.runner_revision,
            generation: start.generation,
            execution_lease_id: start.execution_lease_id,
            workspace_grant_id: start.workspace_grant_id,
            runtime_type: start.runtime_type,
            kind: start.request.kind,
            last_emitted_seq: 1,
            last_acked_seq: 0,
          },
        ],
        1,
      ),
      runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
    });
    try {
      const nextSameContext = gateway.startOperation(runTarget());
      expect(await settlesWithin(nextSameContext, 25)).toBe(false);

      // Spoofed/mismatched terminal with same operation_id but DIFFERENT execution_lease_id MUST NOT release the fence!
      await conn2.receive(
        event({ ...start, execution_lease_id: "wrong-lease-id" }, 2, {
          type: "operation.cancelled",
          reason: "Agent Service no longer owns this operation",
        }),
      );
      expect(await settlesWithin(nextSameContext, 25)).toBe(false);

      // Matching identity terminal DOES release the fence.
      await conn2.receive(
        event(start, 2, {
          type: "operation.cancelled",
          reason: "Agent Service no longer owns this operation",
        }),
      );
      const started = await nextSameContext;
      expect(started.operationId).not.toBe(start.operation_id);
      void started.result.catch(() => undefined);
    } finally {
      conn2.disconnect();
    }
  });

  it("rejects duplicate bounded responses after accepted or rejected receipts, settles behind backpressure, and never sends input after cancel", async () => {
    vi.useFakeTimers();
    const sent: AgentToDaemonEnvelope[] = [];
    const op = new RunnerOperationState({
      target: { ...runTarget(), runKind: "task" },
      connectionEpoch: 1,
      runnerRevision: 1,
      createId: sequenceIds(),
      send: async (cmd) => {
        sent.push(cmd);
      },
      cancelTimeoutMs: 50,
      stoppedTaskGraceMs: 200,
      permissionReviewTimeoutMs: 100,
      runtimeAssignment: { registrationId: "reg-1", assignmentRevision: 1 },
    });
    const start = op.start;
    await op.receive(
      opEvent(start, 1, {
        type: "operation.accepted",
        command_id: start.command_id,
        runner_pid: 42,
      }),
    );
    await op.receive(
      opEvent(start, 2, {
        type: "operation.event",
        event: {
          type: "run.started",
          turn_id: "turn-1",
          session: { threadId: "session-1", canYield: true },
        },
      }),
    );
    await op.receive(
      opEvent(start, 3, {
        type: "operation.event",
        event: {
          type: "tool.called",
          call_id: "call-1",
          tool_name: "read",
          input: {},
        },
      }),
    );
    // 1. Duplicate response after accepted receipt must be rejected with zero pending_input blocker.
    await op.receive(
      opEvent(start, 4, {
        type: "operation.event",
        event: {
          type: "human_interaction.requested",
          request: { kind: "permission_review", request_id: "perm-acc" },
        },
      }),
    );
    const handle = op.handle();
    const p1 = handle.input({
      expectedTurnId: "turn-1",
      input: {
        type: "text",
        text: "",
        runtime_response: {
          request_id: "perm-acc",
          payload: { decision: "allow" },
        },
      },
    });
    await vi.advanceTimersByTimeAsync(0);
    expect(sent.filter((c) => c.type === "operation.input")).toHaveLength(1);
    const cmd1 = sent.find((c) => c.type === "operation.input")!;
    await op.receive(
      opEvent(start, 5, {
        type: "operation.input_result",
        outcome: "accepted",
        command_id: cmd1.command_id,
        turn_id: "turn-1",
      }),
    );
    await expect(p1).resolves.toEqual({ turnId: "turn-1" });
    expect(op.yieldBlocker).toBeUndefined();

    await expect(
      handle.input({
        expectedTurnId: "turn-1",
        input: {
          type: "text",
          text: "",
          runtime_response: {
            request_id: "perm-acc",
            payload: { decision: "allow" },
          },
        },
      }),
    ).rejects.toMatchObject({
      effect: "definitely_not_applied",
      reason: "rejected",
    });
    expect(op.yieldBlocker).toBeUndefined();
    expect(
      op.reconnectCommands().filter((c) => c.type === "operation.input"),
    ).toHaveLength(0);

    // 2. Duplicate response after rejected receipt must also be rejected with zero pending_input blocker.
    await op.receive(
      opEvent(start, 6, {
        type: "operation.event",
        event: {
          type: "human_interaction.requested",
          request: { kind: "permission_review", request_id: "perm-rej" },
        },
      }),
    );
    const p2 = handle.input({
      expectedTurnId: "turn-1",
      input: {
        type: "text",
        text: "",
        runtime_response: {
          request_id: "perm-rej",
          payload: { decision: "deny" },
        },
      },
    });
    await vi.advanceTimersByTimeAsync(0);
    expect(sent.filter((c) => c.type === "operation.input")).toHaveLength(2);
    const cmd2 = sent.filter((c) => c.type === "operation.input")[1]!;
    const p2Err = p2.catch((e: unknown) => e);
    await op.receive(
      opEvent(start, 7, {
        type: "operation.input_result",
        outcome: "rejected",
        command_id: cmd2.command_id,
        expected_turn_id: "turn-1",
        effect: "definitely_not_applied",
        reason: "turn_mismatch",
        message: "already handled",
      }),
    );
    expect(await p2Err).toBeInstanceOf(RunnerOperationInputError);
    await expect(
      handle.input({
        expectedTurnId: "turn-1",
        input: {
          type: "text",
          text: "",
          runtime_response: {
            request_id: "perm-rej",
            payload: { decision: "deny" },
          },
        },
      }),
    ).rejects.toMatchObject({
      effect: "definitely_not_applied",
      reason: "rejected",
    });
    expect(op.yieldBlocker).toBeUndefined();

    // 3. Response submitted behind a backpressured event still expires on schedule!
    // 4 prior events are already buffered (seq 2, 3, 4, 6), so 60 more fill the 64-item queue.
    for (let seq = 8; seq <= 67; seq++) {
      await op.receive(
        opEvent(start, seq, {
          type: "operation.event",
          event: { type: "message.delta", message_id: "m1", delta: "x" },
        }),
      );
    }
    // Seq 68 registers perm-bp synchronously before blocking on AsyncValueQueue backpressure.
    const blockedReceive = op.receive(
      opEvent(start, 68, {
        type: "operation.event",
        event: {
          type: "human_interaction.requested",
          request: { kind: "permission_review", request_id: "perm-bp" },
        },
      }),
    );
    await Promise.resolve();
    const bpInput = handle.input({
      expectedTurnId: "turn-1",
      input: {
        type: "text",
        text: "",
        runtime_response: {
          request_id: "perm-bp",
          payload: { decision: "allow" },
        },
      },
    });
    const bpErr = bpInput.catch((e: unknown) => e);
    await vi.advanceTimersByTimeAsync(100);
    expect(await bpErr).toMatchObject({
      effect: "definitely_not_applied",
      reason: "no_active_turn",
    });

    // 4. Cancel while another input is queued behind backpressure: cancel MUST go on wire with zero trailing operation.input!
    const sentBeforeCancel = sent.length;
    const queuedInput = handle.input({
      expectedTurnId: "turn-1",
      input: { type: "text", text: "late steer" },
    });
    const queuedErr = queuedInput.catch((e: unknown) => e);
    const cancelP = handle.cancel("user_stop");
    expect(await queuedErr).toMatchObject({
      effect: "definitely_not_applied",
      reason: "no_active_turn",
    });
    const postCancelTypes = sent.slice(sentBeforeCancel).map((c) => c.type);
    expect(postCancelTypes).toEqual(["cancel"]);
    // Complete via grace so blockedReceive unwinds cleanly.
    await vi.advanceTimersByTimeAsync(60_000);
    await cancelP;
    await blockedReceive;
    await op.handle().result.catch(() => undefined);
  });

  it("settles an unaccepted cancelled operation as cancelled (not OPERATION_OUTCOME_UNKNOWN) even after reaching resend limit", async () => {
    const op = new RunnerOperationState({
      target: runTarget(),
      connectionEpoch: 1,
      runnerRevision: 1,
      createId: sequenceIds(),
      send: async () => undefined,
      cancelTimeoutMs: 5_000,
      runtimeAssignment: { registrationId: "reg-1", assignmentRevision: 1 },
    });
    // Exhaust all 3 unaccepted start resends.
    for (let epoch = 2; epoch <= 4; epoch++) {
      expect(
        op.reconnectCommands({
          connectionEpoch: epoch,
          retainedByDaemon: false,
        }),
      ).toHaveLength(1);
    }
    const outcome = op.handle().result.catch((e: unknown) => e);
    op.retainCancellation("user_stop");
    // Reconnect #5 authoritatively proves Daemon does not hold the operation: must settle as cancelled!
    expect(
      op.reconnectCommands({ connectionEpoch: 5, retainedByDaemon: false }),
    ).toEqual([]);
    expect(await outcome).toMatchObject({ code: "cancelled" });
  });

  it("serializes two unaccepted delegated starts replayed onto a single-slot non-delegated legacy endpoint", async () => {
    const localModel = "localmodels-lib-qwen4/qwen4-35b";
    let delegatedEpoch = 1;
    const gateway = createTestRunnerGateway({
      createId: sequenceIds(),
      isLocalQueueDelegated: (endpoint, epoch) =>
        epoch === delegatedEpoch &&
        endpoint.computerId === "runner-local" &&
        endpoint.runtimeType === "pi" &&
        endpoint.model === localModel,
    });
    const piHello = () => {
      const diagnostics = runtimeDiagnostics({ link: "api", ready: ["pi"] });
      diagnostics[2].models = [
        ...diagnostics[2].models,
        {
          id: localModel,
          label: "Qwen4 Local",
          allowed_reasoning_effort: [],
          link: "api",
          concurrency: 1,
        },
      ];
      return {
        ...hello([], 4),
        daemon_version: "0.78.0",
        runtimes: ["pi" as const],
        runtime_diagnostics: diagnostics,
      };
    };
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(gateway, peer1, piHello(), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi", model: localModel },
    });
    const baseTarget = runTarget();
    const piTarget = (scope: string) => ({
      ...baseTarget,
      ...readyContextScope(scope),
      request: {
        ...baseTarget.request,
        runtime: { type: "pi" as const, model: localModel },
      },
    });
    const op1 = await gateway.startOperation(piTarget("ctx-1"));
    const op2 = await gateway.startOperation(piTarget("ctx-2"));
    // Both dispatched concurrently on delegated epoch 1, neither accepted yet.
    expect(peer1.sent.filter((f) => f.type === "operation.start")).toHaveLength(
      2,
    );

    // Replace with non-delegated legacy epoch 2 (single slot for localModel).
    conn1.disconnect();
    delegatedEpoch = -1;
    const peer2 = new RecordingPeer();
    const conn2 = await acceptReadyConnection(gateway, peer2, piHello(), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi", model: localModel },
    });
    try {
      await vi.waitFor(() =>
        expect(
          peer2.sent.filter((f) => f.type === "operation.start"),
        ).toHaveLength(1),
      );
      // Second unaccepted start MUST wait behind first start on the 1-slot legacy endpoint!
      await new Promise((r) => setTimeout(r, 25));
      expect(
        peer2.sent.filter((f) => f.type === "operation.start"),
      ).toHaveLength(1);

      // Finish the first replayed start -> second start replays immediately!
      const replayed1 = peer2.sent.find(
        (f): f is OperationStart => f.type === "operation.start",
      )!;
      await acceptStart(conn2, replayed1);
      await conn2.receive(
        event(replayed1, 2, {
          type: "operation.cancelled",
          reason: "done",
        }),
      );
      await vi.waitFor(() =>
        expect(
          peer2.sent.filter((f) => f.type === "operation.start"),
        ).toHaveLength(2),
      );
      void op1.result.catch(() => undefined);
      void op2.result.catch(() => undefined);
    } finally {
      conn2.disconnect();
    }
  });

  it("adopts a real Node ModelQueue slot for a retained orphan delegated cancellation fence on non-delegated reconnect", async () => {
    const localModel = "localmodels-lib-qwen4/qwen4-35b";
    let delegatedEpoch = 1;
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 60_000,
      operationCancelTimeoutMs: 20,
      stoppedTaskGraceMs: 5_000,
      createId: sequenceIds(),
      isLocalQueueDelegated: (endpoint, epoch) =>
        epoch === delegatedEpoch &&
        endpoint.computerId === "runner-local" &&
        endpoint.runtimeType === "pi" &&
        endpoint.model === localModel,
    });
    const piHello = (
      activeOps: ReturnType<typeof hello>["active_operations"],
    ) => {
      const diagnostics = runtimeDiagnostics({ link: "api", ready: ["pi"] });
      diagnostics[2].models = [
        ...diagnostics[2].models,
        {
          id: localModel,
          label: "Qwen4 Local",
          allowed_reasoning_effort: [],
          link: "api",
          concurrency: 1,
        },
      ];
      return {
        ...hello(activeOps, 4),
        daemon_version: "0.78.0",
        runtimes: ["pi" as const],
        runtime_diagnostics: diagnostics,
      };
    };
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(gateway, peer1, piHello([]), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi", model: localModel },
    });
    const baseTarget = runTarget();
    const piTarget = (scope: string) => ({
      ...baseTarget,
      ...readyContextScope(scope),
      request: {
        ...baseTarget.request,
        runtime: { type: "pi" as const, model: localModel },
      },
    });
    const op = await gateway.startOperation(piTarget("ctx-orphan"));
    const start = peer1.sent.find(
      (cmd): cmd is OperationStart => cmd.type === "operation.start",
    )!;
    conn1.disconnect();
    await op.cancel("user_stop");
    await expect(op.result).rejects.toMatchObject({ code: "cancelled" });

    // Reconnect as NON-DELEGATED epoch 2 reporting the orphan STILL active!
    delegatedEpoch = -1;
    const peer2 = new RecordingPeer();
    const conn2 = await acceptReadyConnection(
      gateway,
      peer2,
      piHello([
        {
          tenant_id: start.tenant_id,
          runner_id: start.runner_id,
          protocol_version: start.protocol_version,
          host_access: start.host_access,
          registration_id: start.registration_id,
          assignment_revision: start.assignment_revision,
          execution_context_key: start.execution_context_key,
          runtime_instance_id: start.runtime_instance_id,
          context_view_ref: start.context_view_ref,
          agent_id: start.agent_id,
          operation_id: start.operation_id,
          connection_epoch: start.connection_epoch,
          runner_revision: start.runner_revision,
          generation: start.generation,
          execution_lease_id: start.execution_lease_id,
          workspace_grant_id: start.workspace_grant_id,
          runtime_type: start.runtime_type,
          kind: start.request.kind,
          last_emitted_seq: 1,
          last_acked_seq: 0,
        },
      ]),
      {
        ...defaultAgentPlacement(),
        runtime: { type: "pi", model: localModel },
      },
    );
    try {
      // A competing operation in ANOTHER context on the same 1-slot legacy model MUST block!
      const competing = gateway.startOperation(piTarget("ctx-other"));
      expect(await settlesWithin(competing, 25)).toBe(false);

      // Once the matching orphan terminal arrives, the adopted slot releases and competing starts!
      await conn2.receive(
        event(start, 2, {
          type: "operation.cancelled",
          reason: "Agent Service no longer owns this operation",
        }),
      );
      const started = await competing;
      expect(started.operationId).not.toBe(start.operation_id);
      void started.result.catch(() => undefined);
    } finally {
      conn2.disconnect();
    }
  });

  it("blocks session compaction on non-delegated policy transition or replacement after acquiring a delegated lease", async () => {
    const localModel = "localmodels-lib-qwen4/qwen4-35b";
    let delegated = true;
    const peer1 = new RecordingPeer();
    const gateway = createTestRunnerGateway({
      createId: sequenceIds(),
      isLocalQueueDelegated: (endpoint) =>
        delegated &&
        endpoint.computerId === "runner-local" &&
        endpoint.runtimeType === "pi" &&
        endpoint.model === localModel,
    });
    const piHello = () => {
      const diagnostics = runtimeDiagnostics({ link: "api", ready: ["pi"] });
      diagnostics[2].models = [
        ...diagnostics[2].models,
        {
          id: localModel,
          label: "Qwen4 Local",
          allowed_reasoning_effort: [],
          link: "api",
          concurrency: 1,
        },
      ];
      return {
        ...hello([], 4),
        daemon_version: "0.78.0",
        runtimes: ["pi" as const],
        runtime_diagnostics: diagnostics,
      };
    };
    const conn1 = await acceptReadyConnection(gateway, peer1, piHello(), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi" },
    });

    const ac = new AbortController();
    // 1. compactParkedSession synchronously acquires a delegated pass-through lease.
    const compactPromise = gateway.compactParkedSession(
      {
        runnerId: "runner-local",
        agentId: "agent-reviewer",
        executionContextKey: "ctx-compact",
      },
      {
        runtimeType: "pi",
        fallbackModel: localModel,
        signal: ac.signal,
      },
    );
    // 2. Before compactPromise resumes to dispatch, delegation disables and a real
    //    Node ModelQueue holder occupies the single legacy slot!
    delegated = false;
    const holder = await gateway.acquireModelCall(
      { computerId: "runner-local", runtimeType: "pi", model: localModel },
      { kind: "wiki", priority: 50, key: "holder-compact-legacy" },
      ac.signal,
    );
    try {
      // Compaction MUST re-acquire through Node ModelQueue and block behind holder!
      await new Promise((r) => setTimeout(r, 25));
      expect(
        peer1.sent.filter(
          (f) => f.type === "execute" && f.kind === "session_compact",
        ),
      ).toHaveLength(0);

      // Releasing holder allows compaction to acquire the real slot and dispatch!
      holder.release({ outcome: "completed" });
      await vi.waitFor(() =>
        expect(
          peer1.sent.filter(
            (f) => f.type === "execute" && f.kind === "session_compact",
          ),
        ).toHaveLength(1),
      );
      ac.abort();
      await compactPromise.catch(() => undefined);
    } finally {
      conn1.disconnect();
    }
  });

  it("aborts obsolete invocation reacquisition waiter on a second connection replacement without dispatching on occupied slot", async () => {
    const localModel = "localmodels-lib-qwen4/qwen4-35b";
    let delegatedEpoch = 1;
    const gateway = createTestRunnerGateway({
      createId: sequenceIds(),
      isLocalQueueDelegated: (endpoint, epoch) =>
        epoch === delegatedEpoch &&
        endpoint.computerId === "runner-local" &&
        endpoint.runtimeType === "pi" &&
        endpoint.model === localModel,
    });
    const piHello = () => ({
      ...hello([], 4),
      daemon_version: "0.78.0",
      runtimes: ["pi" as const],
      runtime_diagnostics: runtimeDiagnostics({
        link: "api",
        ready: ["pi"],
      }),
    });
    const peer1 = new RecordingPeer();
    await acceptReadyConnection(gateway, peer1, piHello(), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi" },
    });
    const ac = new AbortController();
    const leaseEpoch1 = await gateway.acquireModelCall(
      { computerId: "runner-local", runtimeType: "pi", model: localModel },
      { kind: "chat", priority: 10, key: "k-1" },
      ac.signal,
    );

    // Replace epoch 1 -> non-delegated epoch 2 with occupied slot.
    delegatedEpoch = -1;
    const peer2 = new RecordingPeer();
    await acceptReadyConnection(gateway, peer2, piHello(), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi" },
    });
    const holder2 = await gateway.acquireModelCall(
      { computerId: "runner-local", runtimeType: "pi", model: localModel },
      { kind: "chat", priority: 10, key: "holder-epoch-2" },
      ac.signal,
    );
    const invokePromise = gateway.invokeModel("runner-local", {
      tenantId: "tenant-acme",
      ownerActorId: "actor-alice",
      agentId: "agent-reviewer",
      runtimeType: "pi",
      model: localModel,
      mode: "text",
      reasoningEffort: "low",
      input: "hello",
      timeoutMs: 5_000,
      callLease: leaseEpoch1,
      queue: { kind: "chat", priority: 10, key: "inv-epoch-2" },
      signal: ac.signal,
    });
    const invokeErr = invokePromise.catch((e: unknown) => e);
    expect(await settlesWithin(invokePromise, 20)).toBe(false);

    // Second connection replacement while invokePromise is blocked in reacquisition!
    const peer3 = new RecordingPeer();
    const conn3 = await acceptReadyConnection(gateway, peer3, piHello(), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi" },
    });
    try {
      expect(await invokeErr).toBeInstanceOf(Error);
      holder2.release({ outcome: "completed" });
      await new Promise((r) => setTimeout(r, 20));
      expect(
        peer2.sent.filter(
          (f) => f.type === "execute" && f.kind === "model_invoke",
        ),
      ).toHaveLength(0);
      expect(
        peer3.sent.filter(
          (f) => f.type === "execute" && f.kind === "model_invoke",
        ),
      ).toHaveLength(0);
      leaseEpoch1.release({ outcome: "completed" });
    } finally {
      conn3.disconnect();
    }
  });

  it("rejects inconsistent reconnect hello inventory for a fenced cancellation without releasing the fence", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 60_000,
      operationCancelTimeoutMs: 20,
      stoppedTaskGraceMs: 5_000,
      createId: sequenceIds(),
    });
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(gateway, peer1, {
      ...hello([], 1),
      runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
    });
    const op = await gateway.startOperation(runTarget());
    const start = peer1.sent.find(
      (cmd): cmd is OperationStart => cmd.type === "operation.start",
    )!;
    conn1.disconnect();
    await op.cancel("user_stop");
    await expect(op.result).rejects.toMatchObject({ code: "cancelled" });

    // Reconnect hello reporting the fenced operation_id with a MISMATCHED execution_lease_id MUST be rejected!
    const badPeer = new RecordingPeer();
    await expect(
      acceptReadyConnection(gateway, badPeer, {
        ...hello(
          [
            {
              tenant_id: start.tenant_id,
              runner_id: start.runner_id,
              protocol_version: start.protocol_version,
              host_access: start.host_access,
              registration_id: start.registration_id,
              assignment_revision: start.assignment_revision,
              execution_context_key: start.execution_context_key,
              runtime_instance_id: start.runtime_instance_id,
              context_view_ref: start.context_view_ref,
              agent_id: start.agent_id,
              operation_id: start.operation_id,
              connection_epoch: start.connection_epoch,
              runner_revision: start.runner_revision,
              generation: start.generation,
              execution_lease_id: "mismatched-lease-id",
              workspace_grant_id: start.workspace_grant_id,
              runtime_type: start.runtime_type,
              kind: start.request.kind,
              last_emitted_seq: 1,
              last_acked_seq: 0,
            },
          ],
          1,
        ),
        runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
      }),
    ).rejects.toBeInstanceOf(RunnerGatewayProtocolError);

    // Subsequent valid reconnect reporting the true fenced operation STILL holds the fence until valid terminal!
    const goodPeer = new RecordingPeer();
    const conn2 = await acceptReadyConnection(gateway, goodPeer, {
      ...hello(
        [
          {
            tenant_id: start.tenant_id,
            runner_id: start.runner_id,
            protocol_version: start.protocol_version,
            host_access: start.host_access,
            registration_id: start.registration_id,
            assignment_revision: start.assignment_revision,
            execution_context_key: start.execution_context_key,
            runtime_instance_id: start.runtime_instance_id,
            context_view_ref: start.context_view_ref,
            agent_id: start.agent_id,
            operation_id: start.operation_id,
            connection_epoch: start.connection_epoch,
            runner_revision: start.runner_revision,
            generation: start.generation,
            execution_lease_id: start.execution_lease_id,
            workspace_grant_id: start.workspace_grant_id,
            runtime_type: start.runtime_type,
            kind: start.request.kind,
            last_emitted_seq: 1,
            last_acked_seq: 0,
          },
        ],
        1,
      ),
      runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
    });
    try {
      const blocked = gateway.startOperation(runTarget());
      expect(await settlesWithin(blocked, 25)).toBe(false);
      await conn2.receive(
        event(start, 2, {
          type: "operation.cancelled",
          reason: "Agent Service no longer owns this operation",
        }),
      );
      const started = await blocked;
      expect(started.operationId).not.toBe(start.operation_id);
      void started.result.catch(() => undefined);
    } finally {
      conn2.disconnect();
    }
  });

  it("never replays a snapshotted permission response after cancellation or expiry during a delayed start write", async () => {
    for (const trigger of ["cancel", "expire"] as const) {
      vi.useFakeTimers();
      const gateway = createTestRunnerGateway({
        heartbeatIntervalMs: 60_000,
        operationCancelTimeoutMs: 500,
        stoppedTaskGraceMs: 2_000,
        permissionReviewTimeoutMs: 100,
        createId: sequenceIds(),
      });
      const peer1 = new RecordingPeer();
      const conn1 = await acceptReadyConnection(gateway, peer1, {
        ...hello([], 2),
        runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
      });
      const op = await gateway.startOperation(runTarget());
      const start = peer1.sent.find(
        (f): f is OperationStart => f.type === "operation.start",
      )!;
      await acceptStart(conn1, start);
      await makeYieldable(conn1, start);
      await conn1.receive(
        event(start, 4, {
          type: "operation.event",
          event: {
            type: "human_interaction.requested",
            request: { kind: "permission_review", request_id: "perm-replay" },
          },
        }),
      );
      const inputPromise = op.input({
        expectedTurnId: "turn-1",
        input: {
          type: "text",
          text: "",
          runtime_response: {
            request_id: "perm-replay",
            payload: { decision: "allow" },
          },
        },
      });
      const inputOutcome = inputPromise.catch((e: unknown) => e);
      await vi.advanceTimersByTimeAsync(0);
      conn1.disconnect();

      // Reconnect peer delays the replayed operation.start write while cancel/expiry happens!
      let releaseStartWrite!: () => void;
      let markStartEntered!: () => void;
      const enteredP = new Promise<void>((r) => {
        markStartEntered = r;
      });
      class DelayedStartReplayPeer extends RecordingPeer {
        override async send(envelope: AgentToDaemonEnvelope): Promise<void> {
          if (envelope.type === "operation.start") {
            markStartEntered();
            await new Promise<void>((r) => {
              releaseStartWrite = r;
            });
          }
          await super.send(envelope);
        }
      }
      const peer2 = new DelayedStartReplayPeer();
      const conn2P = acceptReadyConnection(gateway, peer2, {
        ...hello(
          [
            {
              tenant_id: start.tenant_id,
              runner_id: start.runner_id,
              protocol_version: start.protocol_version,
              host_access: start.host_access,
              registration_id: start.registration_id,
              assignment_revision: start.assignment_revision,
              execution_context_key: start.execution_context_key,
              runtime_instance_id: start.runtime_instance_id,
              context_view_ref: start.context_view_ref,
              agent_id: start.agent_id,
              operation_id: start.operation_id,
              connection_epoch: start.connection_epoch,
              runner_revision: start.runner_revision,
              generation: start.generation,
              execution_lease_id: start.execution_lease_id,
              workspace_grant_id: start.workspace_grant_id,
              runtime_type: start.runtime_type,
              kind: start.request.kind,
              last_emitted_seq: 4,
              last_acked_seq: 4,
            },
          ],
          2,
        ),
        runtime_diagnostics: runtimeDiagnostics({ link: "api" }),
      });
      await enteredP;
      if (trigger === "cancel") {
        void op.cancel("user_stop");
      } else {
        await vi.advanceTimersByTimeAsync(100);
      }
      releaseStartWrite();
      const conn2 = await conn2P;
      try {
        expect(
          peer2.sent.filter((f) => f.type === "operation.input"),
        ).toHaveLength(0);
        if (trigger === "expire") {
          expect(await inputOutcome).toMatchObject({
            effect: "uncertain",
            reason: "interaction_timeout",
          });
        }
      } finally {
        conn2.disconnect();
        void op.cancel("cleanup");
        await vi.advanceTimersByTimeAsync(5_000);
        await op.result.catch(() => undefined);
        await inputOutcome;
        vi.useRealTimers();
      }
    }
  });

  it("preserves authoritative accepted receipt when cancel races immediately after synchronous input dispatch", async () => {
    const sent: AgentToDaemonEnvelope[] = [];
    const op = new RunnerOperationState({
      target: runTarget(),
      connectionEpoch: 1,
      runnerRevision: 1,
      createId: sequenceIds(),
      send: async (cmd) => {
        sent.push(cmd);
      },
      cancelTimeoutMs: 500,
      stoppedTaskGraceMs: 2_000,
      runtimeAssignment: { registrationId: "reg-1", assignmentRevision: 1 },
    });
    await op.receive(
      opEvent(op.start, 1, {
        type: "operation.accepted",
        command_id: op.start.command_id,
        runner_pid: 99,
      }),
    );
    const handle = op.handle();
    const inputPromise = handle.input({
      expectedTurnId: "turn-1",
      input: { type: "text", text: "steer" },
    });
    // Let #serialize run and synchronously dispatch operation.input, then cancel
    // BEFORE inputPromise's outer Promise.race continuation runs!
    await Promise.resolve();
    const inputCmd = sent.find((c) => c.type === "operation.input");
    expect(inputCmd).toBeDefined();
    const cancelP = handle.cancel("user_stop");
    await op.receive(
      opEvent(op.start, 2, {
        type: "operation.input_result",
        outcome: "accepted",
        command_id: inputCmd!.command_id,
        turn_id: "turn-1",
      }),
    );
    await expect(inputPromise).resolves.toEqual({ turnId: "turn-1" });
    await op.receive(
      opEvent(op.start, 3, {
        type: "operation.cancelled",
        reason: "user_stop",
      }),
    );
    await cancelP;
    await handle.result.catch(() => undefined);
  });

  it("blocks external acquireModelCall during replacement welcome and adopts retained active and suspended delegated operations", async () => {
    const localModel = "localmodels-lib-qwen4/qwen4-35b";
    let delegatedEpoch = 1;
    const gateway = createTestRunnerGateway({
      createId: sequenceIds(),
      isLocalQueueDelegated: (endpoint, epoch) =>
        epoch === delegatedEpoch &&
        endpoint.computerId === "runner-local" &&
        endpoint.runtimeType === "pi" &&
        endpoint.model === localModel,
    });
    const piHello = (
      activeOps: ReturnType<typeof hello>["active_operations"],
    ) => {
      const diagnostics = runtimeDiagnostics({ link: "api", ready: ["pi"] });
      diagnostics[2].models = [
        ...diagnostics[2].models,
        {
          id: localModel,
          label: "Qwen4 Local",
          allowed_reasoning_effort: [],
          link: "api",
          concurrency: 1,
        },
      ];
      return {
        ...hello(activeOps, 4),
        daemon_version: "0.78.0",
        runtimes: ["pi" as const],
        runtime_diagnostics: diagnostics,
      };
    };
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(gateway, peer1, piHello([]), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi", model: localModel },
    });
    const baseTarget = runTarget();
    const piTarget = (scope: string) => ({
      ...baseTarget,
      ...readyContextScope(scope),
      request: {
        ...baseTarget.request,
        runtime: { type: "pi" as const, model: localModel },
      },
    });
    const op = await gateway.startOperation(piTarget("ctx-retained"));
    const start = peer1.sent.find(
      (f): f is OperationStart => f.type === "operation.start",
    )!;
    await acceptStart(conn1, start);

    // Block welcome write on non-delegated replacement epoch 2.
    delegatedEpoch = -1;
    let releaseWelcome!: () => void;
    let markWelcomeBlocked!: () => void;
    const welcomeBlocked = new Promise<void>((r) => {
      markWelcomeBlocked = r;
    });
    class BlockingWelcomePeer extends RecordingPeer {
      override async send(envelope: AgentToDaemonEnvelope): Promise<void> {
        if (envelope.type === "runner.welcome") {
          markWelcomeBlocked();
          await new Promise<void>((r) => {
            releaseWelcome = r;
          });
        }
        await super.send(envelope);
      }
    }
    const peer2 = new BlockingWelcomePeer();
    const conn2P = acceptReadyConnection(
      gateway,
      peer2,
      piHello([
        {
          tenant_id: start.tenant_id,
          runner_id: start.runner_id,
          protocol_version: start.protocol_version,
          host_access: start.host_access,
          registration_id: start.registration_id,
          assignment_revision: start.assignment_revision,
          execution_context_key: start.execution_context_key,
          runtime_instance_id: start.runtime_instance_id,
          context_view_ref: start.context_view_ref,
          agent_id: start.agent_id,
          operation_id: start.operation_id,
          connection_epoch: start.connection_epoch,
          runner_revision: start.runner_revision,
          generation: start.generation,
          execution_lease_id: start.execution_lease_id,
          workspace_grant_id: start.workspace_grant_id,
          runtime_type: start.runtime_type,
          kind: start.request.kind,
          last_emitted_seq: 1,
          last_acked_seq: 1,
        },
      ]),
      {
        ...defaultAgentPlacement(),
        runtime: { type: "pi", model: localModel },
      },
    );
    await welcomeBlocked;
    const ac = new AbortController();
    // During replacement welcome (phase === "reconciling"), acquireModelCall MUST fail offline!
    await expect(
      gateway.acquireModelCall(
        { computerId: "runner-local", runtimeType: "pi", model: localModel },
        { kind: "chat", priority: 10, key: "during-welcome" },
        ac.signal,
      ),
    ).rejects.toThrow(/offline|not yet reconciled/i);

    releaseWelcome();
    const conn2 = await conn2P;
    try {
      // After reconciliation completes, the retained accepted operation holds the single legacy slot!
      const competing = gateway.acquireModelCall(
        { computerId: "runner-local", runtimeType: "pi", model: localModel },
        { kind: "chat", priority: 10, key: "after-welcome" },
        ac.signal,
      );
      expect(await settlesWithin(competing, 25)).toBe(false);

      // Once retained operation finishes, competing acquires the slot cleanly!
      await conn2.receive(
        event(start, 2, {
          type: "operation.cancelled",
          reason: "done",
        }),
      );
      await op.result.catch(() => undefined);
      const lease = await competing;
      lease.release({ outcome: "completed" });
    } finally {
      conn2.disconnect();
    }
  });

  it("disconnects a broken connection on failed deferred replay write instead of stranding the lease and availability", async () => {
    const localModel = "localmodels-lib-qwen4/qwen4-35b";
    let delegatedEpoch = 1;
    const gateway = createTestRunnerGateway({
      createId: sequenceIds(),
      isLocalQueueDelegated: (endpoint, epoch) =>
        epoch === delegatedEpoch &&
        endpoint.computerId === "runner-local" &&
        endpoint.runtimeType === "pi" &&
        endpoint.model === localModel,
    });
    const piHello = () => {
      const diagnostics = runtimeDiagnostics({ link: "api", ready: ["pi"] });
      diagnostics[2].models = [
        ...diagnostics[2].models,
        {
          id: localModel,
          label: "Qwen4 Local",
          allowed_reasoning_effort: [],
          link: "api",
          concurrency: 1,
        },
      ];
      return {
        ...hello([], 4),
        daemon_version: "0.78.0",
        runtimes: ["pi" as const],
        runtime_diagnostics: diagnostics,
      };
    };
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(gateway, peer1, piHello(), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi", model: localModel },
    });
    const baseTarget = runTarget();
    const op = await gateway.startOperation({
      ...baseTarget,
      ...readyContextScope("ctx-fail-replay"),
      request: {
        ...baseTarget.request,
        runtime: { type: "pi" as const, model: localModel },
      },
    });
    conn1.disconnect();

    // Non-delegated replacement peer fails ONLY the deferred operation.start write!
    delegatedEpoch = -1;
    class FailingReplayPeer extends RecordingPeer {
      override async send(envelope: AgentToDaemonEnvelope): Promise<void> {
        if (envelope.type === "operation.start") {
          throw new Error("socket write reset");
        }
        await super.send(envelope);
      }
    }
    const peer2 = new FailingReplayPeer();
    await acceptReadyConnection(gateway, peer2, piHello(), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi", model: localModel },
    });
    // Failed deferred write MUST tear down the broken connection so gateway stops reporting availability!
    await vi.waitFor(() =>
      expect(gateway.supportsModelInvoke("runner-local", "pi")).toBe(false),
    );
    // Clean reconnect on epoch 3 reconciles and replays the preserved operation cleanly!
    const peer3 = new RecordingPeer();
    const conn3 = await acceptReadyConnection(gateway, peer3, piHello(), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi", model: localModel },
    });
    try {
      await vi.waitFor(() =>
        expect(
          peer3.sent.filter((f) => f.type === "operation.start"),
        ).toHaveLength(1),
      );
      const replayed = peer3.sent.find(
        (f): f is OperationStart => f.type === "operation.start",
      )!;
      await acceptStart(conn3, replayed);
      await conn3.receive(
        event(replayed, 2, {
          type: "operation.cancelled",
          reason: "done",
        }),
      );
      await op.result.catch(() => undefined);
    } finally {
      conn3.disconnect();
    }
  });

  it("converts a delegated waiting_background operation into a real Node suspended lease whose resume queues behind active legacy holders", async () => {
    const localModel = "localmodels-lib-qwen4/qwen4-35b";
    let delegatedEpoch = 1;
    const gateway = createTestRunnerGateway({
      createId: sequenceIds(),
      isLocalQueueDelegated: (endpoint, epoch) =>
        epoch === delegatedEpoch &&
        endpoint.computerId === "runner-local" &&
        endpoint.runtimeType === "pi" &&
        endpoint.model === localModel,
    });
    const piHello = (
      activeOps: ReturnType<typeof hello>["active_operations"],
    ) => {
      const diagnostics = runtimeDiagnostics({ link: "api", ready: ["pi"] });
      diagnostics[2].models = [
        ...diagnostics[2].models,
        {
          id: localModel,
          label: "Qwen4 Local",
          allowed_reasoning_effort: [],
          link: "api",
          concurrency: 1,
        },
      ];
      return {
        ...hello(activeOps, 4),
        daemon_version: "0.78.0",
        runtimes: ["pi" as const],
        runtime_diagnostics: diagnostics,
      };
    };
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(gateway, peer1, piHello([]), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi", model: localModel },
    });
    const baseTarget = runTarget();
    const op = await gateway.startOperation({
      ...baseTarget,
      ...readyContextScope("ctx-bg-suspended"),
      request: {
        ...baseTarget.request,
        runtime: { type: "pi" as const, model: localModel },
      },
    });
    const start = peer1.sent.find(
      (f): f is OperationStart => f.type === "operation.start",
    )!;
    await acceptStart(conn1, start);
    await conn1.receive(
      event(start, 2, {
        type: "operation.event",
        event: {
          type: "run.background_waiting",
          observed_at_unix_ms: 1_000,
          tools: [
            {
              call_id: "bg-1",
              tool_name: "shell",
              started_at_unix_ms: 1_000,
            },
          ],
        },
      }),
    );

    // Reconnect as non-delegated legacy epoch 2 while op is still waiting_background.
    conn1.disconnect();
    delegatedEpoch = -1;
    const peer2 = new RecordingPeer();
    const conn2 = await acceptReadyConnection(
      gateway,
      peer2,
      piHello([
        {
          tenant_id: start.tenant_id,
          runner_id: start.runner_id,
          protocol_version: start.protocol_version,
          host_access: start.host_access,
          registration_id: start.registration_id,
          assignment_revision: start.assignment_revision,
          execution_context_key: start.execution_context_key,
          runtime_instance_id: start.runtime_instance_id,
          context_view_ref: start.context_view_ref,
          agent_id: start.agent_id,
          operation_id: start.operation_id,
          connection_epoch: start.connection_epoch,
          runner_revision: start.runner_revision,
          generation: start.generation,
          execution_lease_id: start.execution_lease_id,
          workspace_grant_id: start.workspace_grant_id,
          runtime_type: start.runtime_type,
          kind: start.request.kind,
          last_emitted_seq: 2,
          last_acked_seq: 2,
        },
      ]),
      {
        ...defaultAgentPlacement(),
        runtime: { type: "pi", model: localModel },
      },
    );
    try {
      const ac = new AbortController();
      // While suspended, another call CAN use the single legacy slot (matching ModelQueue convention).
      const holder = await gateway.acquireModelCall(
        { computerId: "runner-local", runtimeType: "pi", model: localModel },
        { kind: "chat", priority: 10, key: "holder-while-suspended" },
        ac.signal,
      );
      const events: unknown[] = [];
      const drainEvents = (async () => {
        for await (const ev of op.events) {
          events.push(ev);
        }
      })();
      // When background finishes on legacy epoch 2, op's adopted suspended lease
      // MUST queue behind holder (emitting status.changed queued) instead of bypassing!
      await conn2.receive(
        event(start, 3, {
          type: "operation.event",
          event: {
            type: "run.background_resumed",
            observed_at_unix_ms: 1_100,
            trigger: "background_continuation",
          },
        }),
      );
      await vi.waitFor(() =>
        expect(events).toContainEqual(
          expect.objectContaining({
            type: "status.changed",
            status: "queued",
          }),
        ),
      );
      // Releasing holder admits op's resumed real lease (transitioning to working)!
      holder.release({ outcome: "completed" });
      await vi.waitFor(() =>
        expect(events).toContainEqual(
          expect.objectContaining({
            type: "status.changed",
            status: "working",
          }),
        ),
      );
      await conn2.receive(
        event(start, 4, {
          type: "operation.cancelled",
          reason: "done",
        }),
      );
      await op.result.catch(() => undefined);
      await drainEvents;
    } finally {
      conn2.disconnect();
    }
  });

  it("ignores superseded reconciliation after a newer connection takes ownership (no premature cancel settlement)", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 60_000,
      operationCancelTimeoutMs: 500,
      stoppedTaskGraceMs: 5_000,
      createId: sequenceIds(),
    });
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(gateway, peer1, {
      ...hello([], 4),
      runtime_diagnostics: runtimeDiagnostics({ link: "subscription" }),
    });
    const opA = await gateway.startOperation({
      ...runTarget(),
      ...readyContextScope("ctx-a"),
    });
    const startA = peer1.sent.find(
      (f): f is OperationStart =>
        f.type === "operation.start" && f.operation_id === opA.operationId,
    )!;
    await acceptStart(conn1, startA);

    const opB = await gateway.startOperation({
      ...runTarget(),
      ...readyContextScope("ctx-b"),
    });
    const startB = peer1.sent.find(
      (f): f is OperationStart =>
        f.type === "operation.start" && f.operation_id === opB.operationId,
    )!;
    conn1.disconnect();

    // Conn 2 reports A, omits B, and stalls while replaying A!
    let releaseConn2ReplayA!: () => void;
    let markConn2ReplayA!: () => void;
    const conn2ReplayAEntered = new Promise<void>((r) => {
      markConn2ReplayA = r;
    });
    class StallingReplayPeer extends RecordingPeer {
      override async send(envelope: AgentToDaemonEnvelope): Promise<void> {
        if (
          envelope.type === "operation.start" &&
          envelope.operation_id === startA.operation_id
        ) {
          markConn2ReplayA();
          await new Promise<void>((r) => {
            releaseConn2ReplayA = r;
          });
        }
        await super.send(envelope);
      }
    }
    const activeA = {
      tenant_id: startA.tenant_id,
      runner_id: startA.runner_id,
      protocol_version: startA.protocol_version,
      host_access: startA.host_access,
      registration_id: startA.registration_id,
      assignment_revision: startA.assignment_revision,
      execution_context_key: startA.execution_context_key,
      runtime_instance_id: startA.runtime_instance_id,
      context_view_ref: startA.context_view_ref,
      agent_id: startA.agent_id,
      operation_id: startA.operation_id,
      connection_epoch: startA.connection_epoch,
      runner_revision: startA.runner_revision,
      generation: startA.generation,
      execution_lease_id: startA.execution_lease_id,
      workspace_grant_id: startA.workspace_grant_id,
      runtime_type: startA.runtime_type,
      kind: startA.request.kind,
      last_emitted_seq: 1,
      last_acked_seq: 1,
    };
    const peer2 = new StallingReplayPeer();
    const conn2P = acceptReadyConnection(gateway, peer2, {
      ...hello([activeA], 4),
      runtime_diagnostics: runtimeDiagnostics({ link: "subscription" }),
    });
    await conn2ReplayAEntered;

    // Conn 3 replaces conn 2 cleanly and replays B!
    const peer3 = new RecordingPeer();
    const conn3 = await acceptReadyConnection(gateway, peer3, {
      ...hello([activeA], 4),
      runtime_diagnostics: runtimeDiagnostics({ link: "subscription" }),
    });
    try {
      const replayedB = peer3.sent.find(
        (f): f is OperationStart =>
          f.type === "operation.start" && f.operation_id === opB.operationId,
      )!;
      expect(replayedB).toBeDefined();

      // Caller starts cancelling B on conn 3 (before acceptance arrives on conn 3).
      const cancelBP = opB.cancel("user_stop");
      // Now conn 2's delayed write for A succeeds! Its obsolete reconciliation
      // MUST abort on assertCurrentConnection and MUST NOT settle/release B!
      releaseConn2ReplayA();
      await conn2P.catch(() => undefined);

      // A competing operation on ctx-b MUST STILL BE BLOCKED while B is active on conn 3!
      const competingB = gateway.startOperation({
        ...runTarget(),
        ...readyContextScope("ctx-b"),
      });
      expect(await settlesWithin(competingB, 40)).toBe(false);

      // B's acceptance & terminal on conn 3 are honored cleanly, then competingB starts!
      await acceptStart(conn3, replayedB);
      await conn3.receive(
        event(replayedB, 2, {
          type: "operation.cancelled",
          reason: "user_stop",
        }),
      );
      await cancelBP;
      await opB.result.catch(() => undefined);
      const startedCompeting = await competingB;
      expect(startedCompeting.operationId).not.toBe(startB.operation_id);
      void startedCompeting.result.catch(() => undefined);
      void opA.result.catch(() => undefined);
    } finally {
      conn3.disconnect();
    }
  });

  it("ignores superseded reconciliation instead of aborting the current connection's deferred replay waiter", async () => {
    const localModel = "localmodels-lib-qwen4/qwen4-35b";
    let delegatedEpoch = 1;
    const gateway = createTestRunnerGateway({
      createId: sequenceIds(),
      isLocalQueueDelegated: (endpoint, epoch) =>
        epoch === delegatedEpoch &&
        endpoint.computerId === "runner-local" &&
        endpoint.runtimeType === "pi" &&
        endpoint.model === localModel,
    });
    const piHello = (
      activeOps: ReturnType<typeof hello>["active_operations"],
    ) => {
      const diagnostics = runtimeDiagnostics({ link: "api", ready: ["pi"] });
      diagnostics[2].models = [
        ...diagnostics[2].models,
        {
          id: localModel,
          label: "Qwen4 Local",
          allowed_reasoning_effort: [],
          link: "api",
          concurrency: 1,
        },
      ];
      return {
        ...hello(activeOps, 4),
        daemon_version: "0.78.0",
        runtimes: ["pi" as const],
        runtime_diagnostics: diagnostics,
      };
    };
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(gateway, peer1, piHello([]), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi", model: localModel },
    });
    const baseTarget = runTarget();
    const piTarget = (scope: string) => ({
      ...baseTarget,
      ...readyContextScope(scope),
      request: {
        ...baseTarget.request,
        runtime: { type: "pi" as const, model: localModel },
      },
    });
    const opA = await gateway.startOperation(piTarget("ctx-a"));
    const startA = peer1.sent.find(
      (f): f is OperationStart =>
        f.type === "operation.start" && f.operation_id === opA.operationId,
    )!;
    await acceptStart(conn1, startA);
    const opB = await gateway.startOperation(piTarget("ctx-b"));
    conn1.disconnect();

    // Non-delegated conn 2 reports A active, omits unaccepted B, and stalls while replaying A!
    delegatedEpoch = -1;
    let releaseConn2ReplayA!: () => void;
    let markConn2ReplayA!: () => void;
    const conn2ReplayAEntered = new Promise<void>((r) => {
      markConn2ReplayA = r;
    });
    class StallingReplayPeer extends RecordingPeer {
      override async send(envelope: AgentToDaemonEnvelope): Promise<void> {
        if (
          envelope.type === "operation.start" &&
          envelope.operation_id === startA.operation_id
        ) {
          markConn2ReplayA();
          await new Promise<void>((r) => {
            releaseConn2ReplayA = r;
          });
        }
        await super.send(envelope);
      }
    }
    const activeA = {
      tenant_id: startA.tenant_id,
      runner_id: startA.runner_id,
      protocol_version: startA.protocol_version,
      host_access: startA.host_access,
      registration_id: startA.registration_id,
      assignment_revision: startA.assignment_revision,
      execution_context_key: startA.execution_context_key,
      runtime_instance_id: startA.runtime_instance_id,
      context_view_ref: startA.context_view_ref,
      agent_id: startA.agent_id,
      operation_id: startA.operation_id,
      connection_epoch: startA.connection_epoch,
      runner_revision: startA.runner_revision,
      generation: startA.generation,
      execution_lease_id: startA.execution_lease_id,
      workspace_grant_id: startA.workspace_grant_id,
      runtime_type: startA.runtime_type,
      kind: startA.request.kind,
      last_emitted_seq: 1,
      last_acked_seq: 1,
    };
    const peer2 = new StallingReplayPeer();
    const conn2P = acceptReadyConnection(gateway, peer2, piHello([activeA]), {
      ...defaultAgentPlacement(),
      runtime: { type: "pi", model: localModel },
    });
    await conn2ReplayAEntered;

    // Non-delegated conn 3 replaces conn 2, adopts A, and queues deferred replay waiter for B behind A!
    const peer3 = new RecordingPeer();
    const conn3 = await acceptReadyConnection(
      gateway,
      peer3,
      piHello([activeA]),
      {
        ...defaultAgentPlacement(),
        runtime: { type: "pi", model: localModel },
      },
    );
    try {
      // Now conn 2's stalled write completes! Its superseded reconciliation MUST NOT abort conn 3's replay waiter for B!
      releaseConn2ReplayA();
      await conn2P.catch(() => undefined);

      // Finish A on conn 3 -> B MUST acquire the freed slot and replay onto conn 3!
      await conn3.receive(
        event(startA, 2, {
          type: "operation.cancelled",
          reason: "done",
        }),
      );
      await opA.result.catch(() => undefined);
      await vi.waitFor(() =>
        expect(
          peer3.sent.filter(
            (f) =>
              f.type === "operation.start" &&
              f.operation_id === opB.operationId,
          ),
        ).toHaveLength(1),
      );
      void opB.result.catch(() => undefined);
    } finally {
      conn3.disconnect();
    }
  });
});
