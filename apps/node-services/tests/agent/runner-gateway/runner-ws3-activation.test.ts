import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it, vi } from "vitest";
import type {
  AgentToDaemonEnvelope,
  ModelInvoke,
  OperationStart,
  SessionCompact,
} from "@linger/wire-contracts/runner-gateway/types";
import {
  FIRST_LOCAL_QUEUE_DELEGATION_COMPUTER_VERSION,
  isComputerVersionAtLeast,
} from "../../../src/agent/runner-gateway/local-computer-management.js";
import type { RunnerGatewayWriteGuard } from "../../../src/agent/runner-gateway/runner-gateway-context.js";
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

const LOCAL_PI_MODEL = "localmodels-lib-qwen4/qwen4-35b";
const REMOTE_KIT_MODEL =
  "localmodels-lib-remote.aabbccdd1122334455667788/qwen4-35b";
const BYOK_MODEL = "localmodels-byok/glm-4.5";

function piDiagnostics(extraModels: string[] = [LOCAL_PI_MODEL]) {
  const diagnostics = runtimeDiagnostics({ link: "api", ready: ["pi"] });
  const pi = diagnostics.find((entry) => entry.type === "pi")!;
  pi.models = [
    ...pi.models,
    ...extraModels.map((id) => ({
      id,
      label: id,
      allowed_reasoning_effort: [],
      link: "api" as const,
      concurrency: 1,
    })),
  ];
  return diagnostics;
}

function piHello(options?: {
  daemonVersion?: string;
  localQueueDelegation?: boolean;
  models?: string[];
  revision?: number;
  activeOperations?: Parameters<typeof hello>[0];
}) {
  return {
    ...hello(options?.activeOperations ?? [], options?.revision ?? 4),
    daemon_version: options?.daemonVersion ?? "dev",
    runtimes: ["pi" as const],
    runtime_diagnostics: piDiagnostics(options?.models),
    ...(options?.localQueueDelegation !== undefined
      ? { local_queue_delegation: options.localQueueDelegation }
      : {}),
  };
}

describe("Wave 3.4B: WS3 capability negotiation, delegation activation, scheduling metadata, and cancel:session_compact", () => {
  it("automatically activates local Pi queue delegation ONLY after negotiating local_queue_delegation: true, never for remote Kit / BYOK / non-WS3", async () => {
    const gateway = createTestRunnerGateway({ createId: sequenceIds() });
    const peer = new RecordingPeer();
    const models = [LOCAL_PI_MODEL, REMOTE_KIT_MODEL, BYOK_MODEL];
    const conn = await acceptReadyConnection(
      gateway,
      peer,
      piHello({ models }),
      { ...defaultAgentPlacement(), runtime: { type: "pi" } },
    );
    try {
      // 1. Before post-welcome local_queue_delegation=true, local Pi stays on Node ModelQueue (limit=1).
      const ac = new AbortController();
      const lease1 = await gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: LOCAL_PI_MODEL,
        },
        { kind: "chat", priority: 10, key: "k1" },
        ac.signal,
      );
      const blockedBefore = gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: LOCAL_PI_MODEL,
        },
        { kind: "chat", priority: 10, key: "k2" },
        ac.signal,
      );
      expect(await settlesWithin(blockedBefore, 20)).toBe(false);
      lease1.release({ outcome: "completed" });
      (await blockedBefore).release({ outcome: "completed" });

      // 2. Daemon advertises local_queue_delegation: true via post-welcome runtime_diagnostics.
      await conn.receive({
        type: "runner.runtime_diagnostics",
        protocol_version: "2",
        runner_id: "runner-local",
        sent_at: "2026-10-28T00:00:01.000Z",
        revision: 1,
        local_queue_delegation: true,
        runtime_diagnostics: piDiagnostics(models),
      });

      // On-device local Pi endpoint now delegates cleanly (concurrent pass-through leases).
      const d1 = await gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: LOCAL_PI_MODEL,
        },
        { kind: "chat", priority: 10, key: "d1" },
        ac.signal,
      );
      const d2 = await gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: LOCAL_PI_MODEL,
        },
        { kind: "chat", priority: 10, key: "d2" },
        ac.signal,
      );
      d1.release({ outcome: "completed" });
      d2.release({ outcome: "completed" });

      // Remote Kit and BYOK MUST stay strictly on Node ModelQueue (never delegated!).
      for (const nonLocalModel of [REMOTE_KIT_MODEL, BYOK_MODEL]) {
        const l1 = await gateway.acquireModelCall(
          {
            computerId: "runner-local",
            runtimeType: "pi",
            model: nonLocalModel,
          },
          { kind: "wiki", priority: 50, key: "nl-1" },
          ac.signal,
        );
        const l2 = gateway.acquireModelCall(
          {
            computerId: "runner-local",
            runtimeType: "pi",
            model: nonLocalModel,
          },
          { kind: "wiki", priority: 50, key: "nl-2" },
          ac.signal,
        );
        expect(await settlesWithin(l2, 20)).toBe(false);
        l1.release({ outcome: "completed" });
        (await l2).release({ outcome: "completed" });
      }
    } finally {
      conn.disconnect();
    }
  });

  it("honors explicit options.isLocalQueueDelegated override even when Daemon negotiates local_queue_delegation: true", async () => {
    const gateway = createTestRunnerGateway({
      createId: sequenceIds(),
      isLocalQueueDelegated: () => false,
    });
    const peer = new RecordingPeer();
    const conn = await acceptReadyConnection(
      gateway,
      peer,
      piHello({ localQueueDelegation: true }),
      { ...defaultAgentPlacement(), runtime: { type: "pi" } },
    );
    try {
      const ac = new AbortController();
      const l1 = await gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: LOCAL_PI_MODEL,
        },
        { kind: "wiki", priority: 50, key: "o1" },
        ac.signal,
      );
      const l2 = gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: LOCAL_PI_MODEL,
        },
        { kind: "wiki", priority: 50, key: "o2" },
        ac.signal,
      );
      expect(await settlesWithin(l2, 20)).toBe(false);
      l1.release({ outcome: "completed" });
      (await l2).release({ outcome: "completed" });
    } finally {
      conn.disconnect();
    }
  });

  it("rebinds active delegated leases on operations, model_invoke, and session_compact when local_queue_delegation drops true -> false mid-connection", async () => {
    const gateway = createTestRunnerGateway({ createId: sequenceIds() });
    const peer = new RecordingPeer();
    const conn = await acceptReadyConnection(
      gateway,
      peer,
      piHello({ localQueueDelegation: true }),
      { ...defaultAgentPlacement(), runtime: { type: "pi" } },
    );
    try {
      const ac = new AbortController();
      // Start an in-flight delegated model_invoke on the single-slot local Pi model.
      const invokePromise = gateway.invokeModel("runner-local", {
        tenantId: "tenant-acme",
        ownerActorId: "owner-1",
        agentId: "agent-reviewer",
        runtimeType: "pi",
        model: LOCAL_PI_MODEL,
        mode: "text",
        reasoningEffort: "low",
        input: "hello",
        timeoutMs: 30_000,
        queue: { kind: "wiki", priority: 50, key: "inv-1" },
        signal: ac.signal,
      });
      await vi.waitFor(() =>
        expect(
          peer.sent.some(
            (frame) =>
              frame.type === "execute" && frame.kind === "model_invoke",
          ),
        ).toBe(true),
      );
      const invokeCmd = peer.sent.find(
        (frame): frame is ModelInvoke =>
          frame.type === "execute" && frame.kind === "model_invoke",
      )!;

      // Delegation flips true -> false mid-connection: in-flight invoke lease is adopted into Node ModelQueue!
      await conn.receive({
        type: "runner.runtime_diagnostics",
        protocol_version: "2",
        runner_id: "runner-local",
        sent_at: "2026-10-28T00:00:02.000Z",
        revision: 1,
        local_queue_delegation: false,
        runtime_diagnostics: piDiagnostics(),
      });

      // A competing call on the same 1-slot endpoint MUST block until the adopted invoke finishes!
      const competing = gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: LOCAL_PI_MODEL,
        },
        { kind: "wiki", priority: 50, key: "competing" },
        ac.signal,
      );
      expect(await settlesWithin(competing, 25)).toBe(false);

      // Finishing the in-flight invoke releases the adopted Node ModelQueue slot!
      await conn.receive({
        type: "executed",
        kind: "model_invoke",
        command_id: invokeCmd.command_id,
        runner_id: "runner-local",
        invoke_id: invokeCmd.invoke_id,
        outcome: "completed",
        text: "done",
        duration_ms: 50,
      });
      await expect(invokePromise).resolves.toMatchObject({
        outcome: "completed",
      });
      (await competing).release({ outcome: "completed" });
    } finally {
      conn.disconnect();
    }
  });

  it("resets negotiated localQueueDelegation across reconnect epochs", async () => {
    const gateway = createTestRunnerGateway({ createId: sequenceIds() });
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(
      gateway,
      peer1,
      piHello({ localQueueDelegation: true }),
      { ...defaultAgentPlacement(), runtime: { type: "pi" } },
    );
    conn1.disconnect();

    // Reconnect WITHOUT local_queue_delegation=true -> must stay on Node ModelQueue.
    const peer2 = new RecordingPeer();
    const conn2 = await acceptReadyConnection(
      gateway,
      peer2,
      piHello({ daemonVersion: "0.83.0" }),
      { ...defaultAgentPlacement(), runtime: { type: "pi" } },
    );
    try {
      const ac = new AbortController();
      const l1 = await gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: LOCAL_PI_MODEL,
        },
        { kind: "wiki", priority: 50, key: "e2-1" },
        ac.signal,
      );
      const l2 = gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: LOCAL_PI_MODEL,
        },
        { kind: "wiki", priority: 50, key: "e2-2" },
        ac.signal,
      );
      expect(await settlesWithin(l2, 20)).toBe(false);
      l1.release({ outcome: "completed" });
      (await l2).release({ outcome: "completed" });
    } finally {
      conn2.disconnect();
    }
  });

  it("propagates scheduling metadata on Pi operation.start, model_invoke (including approval blocking_parent_call_id), and session_compact on >=0.84.0, and omits/strips on <0.84.0", async () => {
    const gateway = createTestRunnerGateway({ createId: sequenceIds() });
    const peer = new RecordingPeer();
    const conn = await acceptReadyConnection(
      gateway,
      peer,
      piHello({ daemonVersion: "0.84.0", localQueueDelegation: true }),
      {
        ...defaultAgentPlacement(),
        runtime: { type: "pi", model: LOCAL_PI_MODEL },
      },
    );
    try {
      // 1. Pi operation.start carries scheduling metadata + meta-room room_id.
      const metaRoomKey = JSON.stringify([
        "meta",
        "agent-reviewer",
        "room",
        "room-42",
      ]);
      const op = await gateway.startOperation({
        ...runTarget(),
        ...readyContextScope("meta-room-42"),
        executionContextKey: metaRoomKey,
        runKind: "task",
        request: {
          ...runTarget().request,
          runtime: { type: "pi", model: LOCAL_PI_MODEL },
        },
      });
      const start = peer.sent.find(
        (frame): frame is OperationStart => frame.type === "operation.start",
      )!;
      expect(start.scheduling).toEqual({
        tier: "background",
        priority: 12,
        room_id: "room-42",
        run_kind: "task",
        session_key: metaRoomKey,
      });

      // 2. Pi approval model_invoke omits blocking_parent_call_id by default
      //    (never referencing a completed Operation parent on ModelServer),
      //    while forwarding explicit blockingParentCallId when caller supplies one.
      const ac = new AbortController();
      const approvalPromise = gateway.invokeModel("runner-local", {
        tenantId: "tenant-acme",
        ownerActorId: "owner-1",
        agentId: "agent-reviewer",
        runtimeType: "pi",
        model: LOCAL_PI_MODEL,
        mode: "structured",
        reasoningEffort: "low",
        input: "review tool",
        outputSchema: { type: "object" },
        timeoutMs: 15_000,
        sessionKey: "approval:ctx",
        queue: {
          kind: "approval",
          priority: 10,
          key: "approval-1",
          runOperationId: op.operationId,
        },
        signal: ac.signal,
      });
      await vi.waitFor(() =>
        expect(
          peer.sent.some(
            (frame) =>
              frame.type === "execute" && frame.kind === "model_invoke",
          ),
        ).toBe(true),
      );
      const invokeCmd = peer.sent.find(
        (frame): frame is ModelInvoke =>
          frame.type === "execute" && frame.kind === "model_invoke",
      )!;
      expect(invokeCmd.scheduling).toEqual({
        tier: "interactive",
        priority: 10,
        session_key: "approval:ctx",
      });
      expect(invokeCmd.scheduling?.blocking_parent_call_id).toBeUndefined();

      const explicitParentPromise = gateway.invokeModel("runner-local", {
        tenantId: "tenant-acme",
        ownerActorId: "owner-1",
        agentId: "agent-reviewer",
        runtimeType: "pi",
        model: LOCAL_PI_MODEL,
        mode: "text",
        reasoningEffort: "low",
        input: "explicit parent call",
        timeoutMs: 15_000,
        scheduling: { blockingParentCallId: "queue-parent-99" },
        queue: { kind: "approval", priority: 10, key: "approval-2" },
        signal: ac.signal,
      });
      await vi.waitFor(() =>
        expect(
          peer.sent.filter(
            (frame) =>
              frame.type === "execute" && frame.kind === "model_invoke",
          ),
        ).toHaveLength(2),
      );
      const explicitInvokeCmd = peer.sent.filter(
        (frame): frame is ModelInvoke =>
          frame.type === "execute" && frame.kind === "model_invoke",
      )[1]!;
      expect(explicitInvokeCmd.scheduling?.blocking_parent_call_id).toBe(
        "queue-parent-99",
      );
      void explicitParentPromise.catch(() => undefined);

      // 3. Pi session_compact carries background/compact scheduling metadata.
      const compactPromise = gateway.compactParkedSession(
        {
          runnerId: "runner-local",
          agentId: "agent-reviewer",
          executionContextKey: metaRoomKey,
        },
        {
          runtimeType: "pi",
          fallbackModel: LOCAL_PI_MODEL,
          sessionId: "pi-sess-1",
          signal: ac.signal,
        },
      );
      await vi.waitFor(() =>
        expect(
          peer.sent.some(
            (frame) =>
              frame.type === "execute" && frame.kind === "session_compact",
          ),
        ).toBe(true),
      );
      const compactCmd = peer.sent.find(
        (frame): frame is SessionCompact =>
          frame.type === "execute" && frame.kind === "session_compact",
      )!;
      expect(compactCmd.scheduling).toEqual({
        tier: "background",
        priority: 20,
        room_id: "room-42",
        run_kind: "compact",
        session_key: metaRoomKey,
      });

      // 4. Explicit cancelSessionCompaction sends cancel:session_compact with compact_id + session_id.
      const sent = await gateway.cancelSessionCompaction(
        "runner-local",
        compactCmd.compact_id,
        "user_preempted",
        "pi-sess-1",
      );
      expect(sent).toBe(true);
      expect(peer.sent.at(-1)).toMatchObject({
        type: "cancel",
        target: "session_compact",
        compact_id: compactCmd.compact_id,
        execution_context_key: metaRoomKey,
        session_id: "pi-sess-1",
        reason: "user_preempted",
      });

      // 5. Reconnecting unaccepted start onto a legacy 0.83.0 Daemon MUST strip scheduling!
      void approvalPromise.catch(() => undefined);
      void compactPromise.catch(() => undefined);
      conn.disconnect();

      const legacyPeer = new RecordingPeer();
      const legacyConn = await acceptReadyConnection(
        gateway,
        legacyPeer,
        piHello({ daemonVersion: "0.83.0" }),
        {
          ...defaultAgentPlacement(),
          runtime: { type: "pi", model: LOCAL_PI_MODEL },
        },
      );
      try {
        await vi.waitFor(() =>
          expect(
            legacyPeer.sent.some((frame) => frame.type === "operation.start"),
          ).toBe(true),
        );
        const replayedStart = legacyPeer.sent.find(
          (frame): frame is OperationStart => frame.type === "operation.start",
        )!;
        expect(replayedStart.scheduling).toBeUndefined();

        // Explicit cancelSessionCompaction on <0.84.0 returns false without sending.
        const countBefore = legacyPeer.sent.length;
        expect(
          await gateway.cancelSessionCompaction(
            "runner-local",
            "compact-legacy",
            "aborted",
          ),
        ).toBe(false);
        expect(legacyPeer.sent).toHaveLength(countBefore);

        await legacyConn.receive(
          event(replayedStart, 1, {
            type: "operation.accepted",
            command_id: replayedStart.command_id,
            runner_pid: 42,
          }),
        );
        await legacyConn.receive(
          event(replayedStart, 2, {
            type: "operation.cancelled",
            reason: "done",
          }),
        );
        await op.result.catch(() => undefined);
      } finally {
        legacyConn.disconnect();
      }
    } finally {
      conn.disconnect();
    }
  });

  it("packaged @linger/computer version meets FIRST_LOCAL_QUEUE_DELEGATION_COMPUTER_VERSION and <0.84.0 never activates delegation", async () => {
    const pkg = JSON.parse(
      readFileSync(
        path.resolve(import.meta.dirname, "../../../../computer/package.json"),
        "utf8",
      ),
    ) as { version: string };
    expect(
      isComputerVersionAtLeast(
        pkg.version,
        FIRST_LOCAL_QUEUE_DELEGATION_COMPUTER_VERSION,
      ),
    ).toBe(true);

    const gateway = createTestRunnerGateway({ createId: sequenceIds() });
    const peer = new RecordingPeer();
    const conn = await acceptReadyConnection(
      gateway,
      peer,
      piHello({ daemonVersion: "0.83.0", localQueueDelegation: true }),
      {
        ...defaultAgentPlacement(),
        runtime: { type: "pi", model: LOCAL_PI_MODEL },
      },
    );
    try {
      const ac = new AbortController();
      const l1 = await gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: LOCAL_PI_MODEL,
        },
        { kind: "wiki", priority: 50, key: "v83-1" },
        ac.signal,
      );
      const l2 = gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: LOCAL_PI_MODEL,
        },
        { kind: "wiki", priority: 50, key: "v83-2" },
        ac.signal,
      );
      expect(await settlesWithin(l2, 20)).toBe(false);
      l1.release({ outcome: "completed" });
      (await l2).release({ outcome: "completed" });
    } finally {
      conn.disconnect();
    }
  });

  it("strips scheduling on accepted/retained operation replay when downgraded to <0.84.0", async () => {
    const gateway = createTestRunnerGateway({ createId: sequenceIds() });
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(
      gateway,
      peer1,
      piHello({ daemonVersion: "0.84.0", localQueueDelegation: true }),
      {
        ...defaultAgentPlacement(),
        runtime: { type: "pi", model: LOCAL_PI_MODEL },
      },
    );
    const op = await gateway.startOperation({
      ...runTarget(),
      ...readyContextScope("accepted-downgrade"),
      request: {
        ...runTarget().request,
        runtime: { type: "pi", model: LOCAL_PI_MODEL },
      },
    });
    const start1 = peer1.sent.find(
      (frame): frame is OperationStart => frame.type === "operation.start",
    )!;
    expect(start1.scheduling).toBeDefined();
    await conn1.receive(
      event(start1, 1, {
        type: "operation.accepted",
        command_id: start1.command_id,
        runner_pid: 100,
      }),
    );
    conn1.disconnect();

    const peer2 = new RecordingPeer();
    const conn2 = await acceptReadyConnection(
      gateway,
      peer2,
      piHello({ daemonVersion: "0.83.0" }),
      {
        ...defaultAgentPlacement(),
        runtime: { type: "pi", model: LOCAL_PI_MODEL },
      },
    );
    try {
      await vi.waitFor(() =>
        expect(
          peer2.sent.some((frame) => frame.type === "operation.start"),
        ).toBe(true),
      );
      const replayed = peer2.sent.find(
        (frame): frame is OperationStart => frame.type === "operation.start",
      )!;
      expect(replayed.scheduling).toBeUndefined();
      expect(replayed.connection_epoch).toBe(start1.connection_epoch);
      await conn2.receive(
        event(start1, 2, {
          type: "operation.cancelled",
          reason: "done",
        }),
      );
      await op.result.catch(() => undefined);
    } finally {
      conn2.disconnect();
    }
  });

  it("does not delegate the legacy generic Pi selector localmodels/localmodels-agent even when catalog resolves it to a concrete local model", async () => {
    const gateway = createTestRunnerGateway({ createId: sequenceIds() });
    const peer = new RecordingPeer();
    const conn = await acceptReadyConnection(
      gateway,
      peer,
      piHello({ daemonVersion: "0.84.0", localQueueDelegation: true }),
      {
        ...defaultAgentPlacement(),
        runtime: { type: "pi", model: LOCAL_PI_MODEL },
      },
    );
    try {
      const ac = new AbortController();
      const l1 = await gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: "localmodels/localmodels-agent",
        },
        { kind: "wiki", priority: 50, key: "gen-1" },
        ac.signal,
      );
      const l2 = gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: "localmodels/localmodels-agent",
        },
        { kind: "wiki", priority: 50, key: "gen-2" },
        ac.signal,
      );
      expect(await settlesWithin(l2, 20)).toBe(false);
      l1.release({ outcome: "completed" });
      (await l2).release({ outcome: "completed" });
    } finally {
      conn.disconnect();
    }
  });

  it("rebinds external borrowed callLease invocations on true -> false delegation downgrade", async () => {
    const gateway = createTestRunnerGateway({ createId: sequenceIds() });
    const peer = new RecordingPeer();
    const conn = await acceptReadyConnection(
      gateway,
      peer,
      piHello({ daemonVersion: "0.84.0", localQueueDelegation: true }),
      {
        ...defaultAgentPlacement(),
        runtime: { type: "pi", model: LOCAL_PI_MODEL },
      },
    );
    try {
      const ac = new AbortController();
      const outerLease = await gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: LOCAL_PI_MODEL,
        },
        { kind: "wiki", priority: 50, key: "outer" },
        ac.signal,
      );
      const invokePromise = gateway.invokeModel("runner-local", {
        tenantId: "tenant-acme",
        ownerActorId: "owner-1",
        agentId: "agent-reviewer",
        runtimeType: "pi",
        model: LOCAL_PI_MODEL,
        mode: "text",
        reasoningEffort: "low",
        input: "borrowed call",
        timeoutMs: 30_000,
        callLease: outerLease,
        queue: { kind: "wiki", priority: 50, key: "borrowed-1" },
        signal: ac.signal,
      });
      await vi.waitFor(() =>
        expect(
          peer.sent.some(
            (frame) =>
              frame.type === "execute" && frame.kind === "model_invoke",
          ),
        ).toBe(true),
      );
      const invokeCmd = peer.sent.find(
        (frame): frame is ModelInvoke =>
          frame.type === "execute" && frame.kind === "model_invoke",
      )!;

      // Delegation drops true -> false while borrowed call is in flight.
      await conn.receive({
        type: "runner.runtime_diagnostics",
        protocol_version: "2",
        runner_id: "runner-local",
        sent_at: "2026-10-28T00:00:03.000Z",
        revision: 1,
        local_queue_delegation: false,
        runtime_diagnostics: piDiagnostics(),
      });

      // Competing call MUST block behind the rebound borrowed invocation!
      const competing = gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: LOCAL_PI_MODEL,
        },
        { kind: "wiki", priority: 50, key: "competing-after-borrow" },
        ac.signal,
      );
      expect(await settlesWithin(competing, 25)).toBe(false);

      await conn.receive({
        type: "executed",
        kind: "model_invoke",
        command_id: invokeCmd.command_id,
        runner_id: "runner-local",
        invoke_id: invokeCmd.invoke_id,
        outcome: "completed",
        text: "done",
        duration_ms: 40,
      });
      await expect(invokePromise).resolves.toMatchObject({
        outcome: "completed",
      });
      outerLease.release({ outcome: "completed" });
      (await competing).release({ outcome: "completed" });
    } finally {
      conn.disconnect();
    }
  });

  it("does not leak an adopted ModelQueue slot when an aborted delegated compaction sees true -> false during usage grace, and handles abort during pending send cleanly", async () => {
    const gateway = createTestRunnerGateway({ createId: sequenceIds() });
    let holdNextSend: (() => void) | undefined;
    class DelayedPeer extends RecordingPeer {
      override async send(
        envelope: AgentToDaemonEnvelope,
        guardWrite?: RunnerGatewayWriteGuard,
      ): Promise<void> {
        if (
          envelope.type === "execute" &&
          envelope.kind === "session_compact"
        ) {
          await new Promise<void>((resolve) => {
            holdNextSend = resolve;
          });
        }
        let allowed = true;
        if (guardWrite) {
          allowed = false;
          await guardWrite(() => {
            allowed = true;
          });
        }
        if (allowed) {
          await super.send(envelope);
        }
      }
    }
    const peer = new DelayedPeer();
    const conn = await acceptReadyConnection(
      gateway,
      peer,
      piHello({ daemonVersion: "0.84.0", localQueueDelegation: true }),
      {
        ...defaultAgentPlacement(),
        runtime: { type: "pi", model: LOCAL_PI_MODEL },
      },
    );
    try {
      // Part A: abort while session_compact send is pending -> no unhandled rejection and write skipped.
      const pendingAc = new AbortController();
      const pendingCompact = gateway.compactParkedSession(
        {
          runnerId: "runner-local",
          agentId: "agent-reviewer",
          executionContextKey: "ctx-pending-send",
        },
        {
          runtimeType: "pi",
          fallbackModel: LOCAL_PI_MODEL,
          signal: pendingAc.signal,
        },
      );
      await vi.waitFor(() => expect(holdNextSend).toBeDefined());
      pendingAc.abort(new Error("aborted while sending"));
      // Flush microtasks while send is still pending: must NOT trigger unhandledRejection.
      await new Promise((r) => setTimeout(r, 15));
      holdNextSend!();
      holdNextSend = undefined;
      await expect(pendingCompact).rejects.toThrow("aborted while sending");
      expect(
        peer.sent.filter(
          (frame) =>
            frame.type === "execute" && frame.kind === "session_compact",
        ),
      ).toHaveLength(0);

      // Part B: dispatched delegated compaction aborted, then delegation flips true -> false during grace.
      const ac2 = new AbortController();
      const compact2 = gateway.compactParkedSession(
        {
          runnerId: "runner-local",
          agentId: "agent-reviewer",
          executionContextKey: "ctx-grace-downgrade",
        },
        {
          runtimeType: "pi",
          fallbackModel: LOCAL_PI_MODEL,
          signal: ac2.signal,
        },
      );
      await vi.waitFor(() => expect(holdNextSend).toBeDefined());
      holdNextSend!();
      holdNextSend = undefined;
      await vi.waitFor(() =>
        expect(
          peer.sent.some(
            (frame) =>
              frame.type === "execute" && frame.kind === "session_compact",
          ),
        ).toBe(true),
      );
      const compactCmd = peer.sent.find(
        (frame): frame is SessionCompact =>
          frame.type === "execute" && frame.kind === "session_compact",
      )!;
      ac2.abort(new Error("new turn"));
      await expect(compact2).rejects.toThrow("new turn");

      // Flip delegation true -> false during 30s receipt grace window.
      await conn.receive({
        type: "runner.runtime_diagnostics",
        protocol_version: "2",
        runner_id: "runner-local",
        sent_at: "2026-10-28T00:00:04.000Z",
        revision: 1,
        local_queue_delegation: false,
        runtime_diagnostics: piDiagnostics(),
      });

      // Late receipt arrives.
      await conn.receive({
        type: "executed",
        kind: "session_compact",
        command_id: compactCmd.command_id,
        runner_id: "runner-local",
        compact_id: compactCmd.compact_id,
        execution_context_key: compactCmd.execution_context_key,
        outcome: "canceled",
        duration_ms: 10,
      });

      // Single-slot ModelQueue MUST NOT be leaked/blocked!
      const nextLease = await gateway.acquireModelCall(
        {
          computerId: "runner-local",
          runtimeType: "pi",
          model: LOCAL_PI_MODEL,
        },
        { kind: "wiki", priority: 50, key: "after-aborted-compact" },
        new AbortController().signal,
      );
      nextLease.release({ outcome: "completed" });
    } finally {
      conn.disconnect();
    }
  });

  it("does not deadlock a deferred unaccepted operation replay if delegation toggles true -> false while awaiting a single-slot queue", async () => {
    const gateway = createTestRunnerGateway({ createId: sequenceIds() });
    const peer1 = new RecordingPeer();
    const conn1 = await acceptReadyConnection(
      gateway,
      peer1,
      piHello({ daemonVersion: "0.84.0", localQueueDelegation: true }),
      {
        ...defaultAgentPlacement(),
        runtime: { type: "pi", model: LOCAL_PI_MODEL },
      },
    );
    // Start op1 (accepted) and op2 (unaccepted) concurrently on delegated conn1.
    const baseTarget = runTarget();
    const op1 = await gateway.startOperation({
      ...baseTarget,
      ...readyContextScope("deferred-replay-holder"),
      request: {
        ...baseTarget.request,
        run_context: {
          ...baseTarget.request.run_context,
          execution_run_ref: "run-holder-1",
        },
        runtime: { type: "pi", model: LOCAL_PI_MODEL },
      },
    });
    const op2 = await gateway.startOperation({
      ...baseTarget,
      ...readyContextScope("deferred-replay-toggle"),
      request: {
        ...baseTarget.request,
        run_context: {
          ...baseTarget.request.run_context,
          execution_run_ref: "run-unaccepted-2",
        },
        runtime: { type: "pi", model: LOCAL_PI_MODEL },
      },
    });
    const starts1 = peer1.sent.filter(
      (frame): frame is OperationStart => frame.type === "operation.start",
    );
    expect(starts1).toHaveLength(2);
    const start1 = starts1[0]!;
    const start2 = starts1[1]!;
    // Accept only op1; leave op2 unaccepted before disconnect.
    await conn1.receive(
      event(start1, 1, {
        type: "operation.accepted",
        command_id: start1.command_id,
        runner_pid: 101,
      }),
    );
    conn1.disconnect();

    // Reconnect with delegation disabled: accepted op1 adopts the single Node
    // ModelQueue slot immediately while unaccepted op2 queues behind it in
    // #replayUnacceptedAfterNonDelegatedAcquire (#pendingReplayAborts).
    const peer2 = new RecordingPeer();
    const conn2 = await acceptReadyConnection(
      gateway,
      peer2,
      piHello({
        daemonVersion: "0.84.0",
        localQueueDelegation: false,
        activeOperations: [
          {
            protocol_version: start1.protocol_version,
            host_access: start1.host_access,
            tenant_id: start1.tenant_id,
            registration_id: start1.registration_id,
            assignment_revision: start1.assignment_revision,
            runner_id: start1.runner_id,
            execution_context_key: start1.execution_context_key,
            runtime_instance_id: start1.runtime_instance_id,
            context_view_ref: start1.context_view_ref,
            agent_id: start1.agent_id,
            operation_id: start1.operation_id,
            connection_epoch: start1.connection_epoch,
            runner_revision: start1.runner_revision,
            generation: start1.generation,
            execution_lease_id: start1.execution_lease_id,
            workspace_grant_id: start1.workspace_grant_id,
            runtime_type: "pi",
            kind: "run.start",
            last_emitted_seq: 1,
            last_acked_seq: 1,
          },
        ],
      }),
      {
        ...defaultAgentPlacement(),
        runtime: { type: "pi", model: LOCAL_PI_MODEL },
      },
    );
    try {
      // Unaccepted op2 must NOT have replayed yet because op1 holds the lane.
      expect(
        peer2.sent.some(
          (frame) =>
            frame.type === "operation.start" &&
            frame.operation_id === start2.operation_id,
        ),
      ).toBe(false);

      // Toggle delegation true -> false while unaccepted op2 is still awaiting
      // its own ModelQueue acquire in #pendingReplayAborts.
      await conn2.receive({
        type: "runner.runtime_diagnostics",
        protocol_version: "2",
        runner_id: "runner-local",
        sent_at: "2026-10-28T00:00:05.000Z",
        revision: 1,
        local_queue_delegation: true,
        runtime_diagnostics: piDiagnostics(),
      });
      await conn2.receive({
        type: "runner.runtime_diagnostics",
        protocol_version: "2",
        runner_id: "runner-local",
        sent_at: "2026-10-28T00:00:06.000Z",
        revision: 2,
        local_queue_delegation: false,
        runtime_diagnostics: piDiagnostics(),
      });

      // Completing op1 releases the slot and MUST unblock op2's deferred replay
      // immediately (no self-deadlock!).
      await conn2.receive(
        event(start1, 2, {
          type: "operation.cancelled",
          reason: "holder_done",
        }),
      );
      await op1.result.catch(() => undefined);

      await vi.waitFor(() =>
        expect(
          peer2.sent.some(
            (frame) =>
              frame.type === "operation.start" &&
              frame.operation_id === start2.operation_id,
          ),
        ).toBe(true),
      );
      const replayed = peer2.sent.find(
        (frame): frame is OperationStart =>
          frame.type === "operation.start" &&
          frame.operation_id === start2.operation_id,
      )!;
      await conn2.receive(
        event(replayed, 1, {
          type: "operation.accepted",
          command_id: replayed.command_id,
          runner_pid: 202,
        }),
      );
      await conn2.receive(
        event(replayed, 2, {
          type: "operation.cancelled",
          reason: "done",
        }),
      );
      await op2.result.catch(() => undefined);
    } finally {
      conn2.disconnect();
    }
  });
});
