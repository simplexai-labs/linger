import { describe, expect, it, vi } from "vitest";
import {
  allowsPresencePreparation,
  createSessionRevisionTracker,
  redeliverQueuedWakeAfterResetConflict,
  supportsRoomContextPreparation,
} from "../../../src/agent/executor/application.js";
import {
  encodeExecutionContextRef,
  type ExecutionContextRecord,
  type ExecutionContextRef,
} from "../../../src/agent/executor/context-ref.js";
import type { LocalRuntimeSettings } from "../../../src/agent/runtime-settings.js";

describe("Room preparation Runtime eligibility", () => {
  const local: LocalRuntimeSettings = {
    type: "local",
    placement: {
      type: "local",
      computerId: "computer-ready",
      tenantId: "tenant-1",
      ownerActorId: "owner-1",
      runtimeType: "codex",
      workspaceGrantId: "grant-1",
      assignmentRevision: 1,
    },
  };

  it("prepares Local Codex only when its connected daemon guarantees durable empty sessions", () => {
    expect(supportsRoomContextPreparation(local)).toBe(false);
    expect(supportsRoomContextPreparation(local, {})).toBe(false);
    const supportsDurableCodexSession = vi.fn(() => false);
    expect(
      supportsRoomContextPreparation(local, { supportsDurableCodexSession }),
    ).toBe(false);
    supportsDurableCodexSession.mockReturnValue(true);
    expect(
      supportsRoomContextPreparation(local, { supportsDurableCodexSession }),
    ).toBe(true);
    expect(supportsDurableCodexSession).toHaveBeenLastCalledWith(
      "computer-ready",
    );
    expect(
      supportsRoomContextPreparation(
        { ...local, placement: { ...local.placement, runtimeType: "claude" } },
        { supportsDurableCodexSession },
      ),
    ).toBe(false);
  });

  it("allows presence activation only for Meta Contexts on an execution-ready Computer", () => {
    const meta = {
      kind: "meta",
      agentId: "agent-1",
      roomId: "room-1",
    } as const;
    const claude = {
      ...local,
      placement: { ...local.placement, runtimeType: "claude" as const },
    };
    const isLocalComputerExecutionReady = vi.fn(() => true);
    const gateway = { isLocalComputerExecutionReady };

    expect(
      allowsPresencePreparation({ ref: meta, runtime: claude }, gateway),
    ).toBe(true);
    expect(isLocalComputerExecutionReady).toHaveBeenLastCalledWith(
      "computer-ready",
    );
    // A non-Meta Context is never pre-activated.
    expect(
      allowsPresencePreparation(
        {
          ref: { kind: "alter_ego", agentId: "agent-1", taskId: "task-1" },
          runtime: claude,
        },
        gateway,
      ),
    ).toBe(false);
    // Codex defers its thread to the first run.start like every Runtime.
    expect(
      allowsPresencePreparation({ ref: meta, runtime: local }, gateway),
    ).toBe(true);
    // An offline Computer, or a gateway without the readiness check, is never woken.
    isLocalComputerExecutionReady.mockReturnValue(false);
    expect(
      allowsPresencePreparation({ ref: meta, runtime: claude }, gateway),
    ).toBe(false);
    expect(allowsPresencePreparation({ ref: meta, runtime: claude })).toBe(
      false,
    );
  });

  it("tracks session revisions only for Meta Contexts with owner-checked cleanup", () => {
    const tracker = createSessionRevisionTracker();
    const meta = {
      kind: "meta",
      agentId: "agent-1",
      roomId: "room-1",
    } as const;
    const alterEgo = {
      kind: "alter_ego",
      agentId: "agent-1",
      taskId: "task-1",
    } as const;

    const nonMetaBinding = tracker.bindOwner(alterEgo);
    nonMetaBinding.update("9");
    expect(tracker.read(alterEgo)).toBeUndefined();
    nonMetaBinding.release();

    const first = tracker.bindOwner(meta);
    first.update("1");
    expect(tracker.read(meta)).toBe("1");

    // Rebinding the key transfers ownership; closing the older instance must not evict it.
    const second = tracker.bindOwner(meta);
    second.update("2");
    first.release();
    expect(tracker.read(meta)).toBe("2");

    second.release();
    expect(tracker.read(meta)).toBeUndefined();

    const third = tracker.bindOwner(meta);
    third.update("3");
    tracker.clear();
    expect(tracker.read(meta)).toBeUndefined();
  });
});

describe("reset-conflict wake redelivery", () => {
  const ref: ExecutionContextRef = {
    kind: "meta",
    agentId: "agent-1",
    roomId: "room-1",
  };

  it("redelivers queued input when the refreshed Context reset generation changed", async () => {
    const refreshed: ExecutionContextRecord = {
      ref,
      resetGeneration: 2,
      targetResidency: "suspended",
    };
    const get = vi.fn(async () => refreshed);
    const wake = vi.fn();

    await redeliverQueuedWakeAfterResetConflict(
      { ref, resetGeneration: 1 },
      { get },
      { wake },
    );

    expect(get).toHaveBeenCalledWith(ref);
    expect(wake).toHaveBeenCalledExactlyOnceWith(
      encodeExecutionContextRef(ref),
      "queued",
    );
  });

  it("does not redeliver when the reset generation still matches", async () => {
    const refreshed: ExecutionContextRecord = {
      ref,
      resetGeneration: 1,
      targetResidency: "active",
    };
    const wake = vi.fn();

    await redeliverQueuedWakeAfterResetConflict(
      { ref, resetGeneration: 1 },
      { get: async () => refreshed },
      { wake },
    );

    expect(wake).not.toHaveBeenCalled();
  });

  it("does not redeliver for older TeamHub records without a reset fence", async () => {
    const refreshed: ExecutionContextRecord = {
      ref,
      resetGeneration: 2,
      targetResidency: "suspended",
    };
    const wake = vi.fn();

    await redeliverQueuedWakeAfterResetConflict(
      { ref },
      { get: async () => refreshed },
      { wake },
    );

    expect(wake).not.toHaveBeenCalled();
  });
});
