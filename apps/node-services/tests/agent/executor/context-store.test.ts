import { afterEach, describe, expect, it, vi } from "vitest";

import type { ExecutionContextRecord } from "../../../src/agent/executor/context-ref.js";
import {
  TeamHubExecutionContextStore,
  toWirePromptDeliveryState,
} from "../../../src/agent/executor/context-store.js";
import {
  TeamHubRuntimeStateError,
  type RuntimeContext,
} from "../../../src/agent/executor/teamhub-runtime-state-client.js";
import { createTeamHubRuntimeStateClientFake } from "../test-support/teamhub-runtime-state-client.js";

// Native Promise timers do not follow Vitest's global fake clock.
vi.mock("node:timers/promises", async (importOriginal) => {
  const timers = await importOriginal<typeof import("node:timers/promises")>();
  const { fakeTimerDelay } =
    await import("../test-support/fake-timer-delay.js");
  return {
    ...timers,
    setTimeout: fakeTimerDelay,
  };
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("TeamHub Execution Context store", () => {
  it("opens the epoch, reconciles and returns the Contexts with queued work", async () => {
    const calls: string[] = [];
    const client = createTeamHubRuntimeStateClientFake({
      startEpoch: async () => {
        calls.push("epoch");
        return {
          interrupted_run_ids: ["run-interrupted"],
          waiting_context_keys: [runtimeContext("suspended").context_key],
        };
      },
      reconcileContexts: async () => {
        calls.push("reconcile");
        return emptyReconciliation();
      },
    });
    const store = new TeamHubExecutionContextStore({ client });
    try {
      const startup = await store.start();
      expect(calls).toEqual(["epoch", "reconcile"]);
      expect(startup.waitingContextKeys).toEqual([
        runtimeContext("suspended").context_key,
      ]);
      expect(store.epoch).toBe(client.epoch);
      // Startup binds nothing: queued work binds through its wake.
      expect(await store.list()).toEqual([]);
    } finally {
      await store.close();
    }
  });

  it("retries temporary startup failures with a bounded budget", async () => {
    vi.useFakeTimers();
    let attempts = 0;
    const client = createTeamHubRuntimeStateClientFake({
      startEpoch: async () => {
        attempts += 1;
        if (attempts < 3)
          throw new TeamHubRuntimeStateError(503, "unavailable", undefined);
        return { interrupted_run_ids: [], waiting_context_keys: [] };
      },
      reconcileContexts: emptyReconciliation,
    });
    const store = new TeamHubExecutionContextStore({ client });
    try {
      const started = store.start();
      await vi.advanceTimersByTimeAsync(3_000);
      await started;
      expect(attempts).toBe(3);
    } finally {
      await store.close();
    }
  });

  it("does not retry a permanent startup error", async () => {
    const startEpoch = vi.fn(async () => {
      throw new TeamHubRuntimeStateError(400, "invalid", "INVALID_REQUEST");
    });
    const store = new TeamHubExecutionContextStore({
      client: createTeamHubRuntimeStateClientFake({ startEpoch }),
    });
    try {
      await expect(store.start()).rejects.toThrow("invalid");
      expect(startEpoch).toHaveBeenCalledOnce();
    } finally {
      await store.close();
    }
  });

  it("binds a Context for queued work and enumerates unheld ones without binding them", async () => {
    const context = runtimeContext("suspended");
    const getContext = vi.fn(async () => context);
    const store = await startedStore({
      getContext,
      listContexts: async () => [context],
    });
    const published: ExecutionContextRecord[] = [];
    store.subscribe((record) => published.push(record));
    try {
      expect(await store.listByAgent(roomRef.agentId)).toEqual([record()]);
      expect(await store.list()).toEqual([]);
      expect(await store.claimByKey(context.context_key)).toEqual(record());
      expect(await store.list()).toEqual([record()]);
      expect(published).toEqual([record()]);
      // A held record answers a work hint without another read.
      expect(await store.claimByKey(context.context_key)).toEqual(record());
      expect(getContext).toHaveBeenCalledOnce();
    } finally {
      await store.close();
    }
  });

  it("binds an unheld Context on a change hint only when its Room Meta Context never ran", async () => {
    let context = runtimeContext("suspended");
    const store = await startedStore({ getContext: async () => context });
    try {
      expect(store.isUnusedContext(roomRef)).toBe(false);
      expect(
        await store.claimByKey(context.context_key, true, "changed"),
      ).toEqual(record());
      expect(store.isUnusedContext(roomRef)).toBe(true);
      await store.releaseIfIdle(roomRef);
      context = {
        ...context,
        state_revision: "2",
        next_input_sequence: "4",
      };
      expect(
        await store.claimByKey(context.context_key, true, "changed"),
      ).toBeNull();
      expect(await store.list()).toEqual([]);
    } finally {
      await store.close();
    }
  });

  it("refreshes a held record only for a revision it has not seen", async () => {
    let context = runtimeContext("active");
    const getContext = vi.fn(async () => context);
    const store = await startedStore({ getContext });
    try {
      await store.claimByKey(context.context_key);
      await store.claimByKey(context.context_key, true, "changed", "1");
      expect(getContext).toHaveBeenCalledOnce();
      context = {
        ...context,
        state_revision: "2",
        target_residency: "suspended",
      };
      expect(
        (await store.claimByKey(context.context_key, true, "changed", "2"))
          ?.targetResidency,
      ).toBe("suspended");
      expect(getContext).toHaveBeenCalledTimes(2);
    } finally {
      await store.close();
    }
  });

  it.each(["1", "2"])(
    "observes a terminal change arriving during a work read at revision %s",
    async (firstRevision) => {
      const active = runtimeContext("active");
      const terminal: RuntimeContext = {
        ...active,
        state_revision: "2",
        terminal_reason: "context_deleted",
        target_residency: "suspended",
        terminated_at: "2026-11-03T00:00:00.000Z",
      };
      let finishRead!: (context: RuntimeContext) => void;
      const getContext = vi
        .fn(async () => terminal)
        .mockImplementationOnce(
          () =>
            new Promise((resolve) => {
              finishRead = resolve;
            }),
        );
      const store = await startedStore({ getContext });
      const published: ExecutionContextRecord[] = [];
      store.subscribe((value) => published.push(value));
      try {
        const work = store.claimByKey(active.context_key);
        const change = () =>
          store.claimByKey(active.context_key, true, "changed", "2");
        const hints = [change(), change()];
        finishRead(firstRevision === "1" ? active : terminal);
        await work;
        expect(await Promise.all(hints)).toEqual([null, null]);
        expect(await store.list()).toEqual([]);
        expect(published.map((value) => value.terminalReason)).toEqual(
          firstRevision === "1" ? [undefined, "context_deleted"] : [],
        );
        expect(getContext).toHaveBeenCalledTimes(firstRevision === "1" ? 2 : 1);
      } finally {
        await store.close();
      }
    },
  );

  it("binds a newly created unused Room when a work read already observed its absence", async () => {
    const context = runtimeContext("active");
    let failRead!: (reason: unknown) => void;
    const getContext = vi
      .fn(async () => context)
      .mockImplementationOnce(
        () =>
          new Promise((_, reject) => {
            failRead = reject;
          }),
      );
    const store = await startedStore({ getContext });
    try {
      const work = store.claimByKey(context.context_key);
      const changed = store.claimByKey(
        context.context_key,
        true,
        "changed",
        "1",
      );
      failRead(new TeamHubRuntimeStateError(404, "missing", undefined));
      expect(await work).toBeNull();
      expect((await changed)?.targetResidency).toBe("active");
      expect(await store.list()).toHaveLength(1);
      expect(getContext).toHaveBeenCalledTimes(2);
    } finally {
      await store.close();
    }
  });

  it("settles the newest revision when several change hints wait on a read", async () => {
    const initial = runtimeContext("active");
    const suspended: RuntimeContext = {
      ...initial,
      state_revision: "2",
      target_residency: "suspended",
    };
    const terminal: RuntimeContext = {
      ...suspended,
      state_revision: "3",
      terminal_reason: "context_deleted",
      terminated_at: "2026-11-03T00:00:00.000Z",
    };
    let finishOldest!: (context: RuntimeContext) => void;
    const oldest = new Promise<RuntimeContext>((resolve) => {
      finishOldest = resolve;
    });
    const getContext = vi
      .fn(async () => terminal)
      .mockReturnValueOnce(oldest)
      .mockResolvedValueOnce(suspended);
    const store = await startedStore({ getContext });
    try {
      const work = store.claimByKey(initial.context_key);
      const hints = ["2", "3", "2", "3"].map((revision) =>
        store.claimByKey(initial.context_key, true, "changed", revision),
      );
      finishOldest(initial);
      await work;
      await Promise.all(hints);
      expect(await store.list()).toEqual([]);
      expect(getContext).toHaveBeenCalledTimes(3);
    } finally {
      await store.close();
    }
  });

  it.each(["release", "close"])(
    "discards a queued revision check after %s",
    async (action) => {
      const context = runtimeContext("suspended");
      let finishRead!: (context: RuntimeContext) => void;
      const getContext = vi.fn(async () => context);
      const store = await startedStore({ getContext });
      try {
        await store.claimByKey(context.context_key);
        getContext.mockImplementationOnce(
          () =>
            new Promise((resolve) => {
              finishRead = resolve;
            }),
        );
        const read = store.claimByKey(context.context_key, true);
        const hint = store.claimByKey(
          context.context_key,
          true,
          "changed",
          "2",
        );
        const stop =
          action === "close" ? store.close() : store.releaseIfIdle(roomRef);
        finishRead(context);
        await stop;
        await read;
        expect(await hint).toBeNull();
        expect(getContext).toHaveBeenCalledTimes(2);
      } finally {
        await store.close();
      }
    },
  );

  it.each(["hint", "reconnect"] as const)(
    "refreshes after a stale read fails during %s",
    async (trigger) => {
      const context = runtimeContext("suspended");
      const terminal: RuntimeContext = {
        ...context,
        state_revision: "2",
        terminal_reason: "context_deleted",
        terminated_at: "2026-11-03T00:00:00.000Z",
      };
      let failRead!: (reason: Error) => void;
      const getContext = vi.fn(async () => context);
      const store = await startedStore({ getContext });
      try {
        await store.claimByKey(context.context_key);
        getContext
          .mockImplementationOnce(
            () => new Promise((_, reject) => (failRead = reject)),
          )
          .mockResolvedValueOnce(terminal);
        const read = store.claimByKey(context.context_key, true);
        const readFailure = expect(read).rejects.toThrow("stale read failed");
        const refresh =
          trigger === "hint"
            ? store.claimByKey(context.context_key, true, "changed", "2")
            : store.refreshAvailableContexts();

        failRead(new Error("stale read failed"));

        await readFailure;
        await refresh;
        expect(getContext).toHaveBeenCalledTimes(3);
        expect(await store.list()).toEqual([]);
      } finally {
        await store.close();
      }
    },
  );

  it("releases a suspended Context locally and notifies its unbind", async () => {
    let context = runtimeContext("active");
    const store = await startedStore({ getContext: async () => context });
    const unbound: unknown[] = [];
    store.subscribeUnbind((ref) => unbound.push(ref));
    try {
      await store.claimByKey(context.context_key);
      expect(await store.releaseIfIdle(roomRef)).toBe(false);
      context = {
        ...context,
        state_revision: "2",
        target_residency: "suspended",
      };
      await store.claimByKey(context.context_key, true);
      expect(await store.releaseIfIdle(roomRef)).toBe(true);
      expect(unbound).toEqual([roomRef]);
      expect(await store.list()).toEqual([]);

      // Detached maintenance re-binds the released suspended Context on demand.
      expect(await store.bind(roomRef)).toMatchObject({
        ref: roomRef,
        targetResidency: "suspended",
      });
      expect(await store.list()).toHaveLength(1);
    } finally {
      await store.close();
    }
  });

  it("unbinds a held Context TeamHub rebinds to a new Room membership", async () => {
    let context: RuntimeContext = {
      ...runtimeContext("active"),
      membership_epoch_id: "membership-1",
    };
    const store = await startedStore({ getContext: async () => context });
    const events: string[] = [];
    store.subscribeUnbind(() => events.push("unbind"));
    store.subscribe(() => events.push("publish"));
    try {
      await store.claimByKey(context.context_key);
      context = {
        ...context,
        state_revision: "3",
        membership_epoch_id: "membership-2",
      };
      await store.claimByKey(context.context_key, true);
      // What was prepared stops before the rebound record applies.
      expect(events).toEqual(["publish", "unbind", "publish"]);
      expect(await store.list()).toEqual([
        { ...record(), targetResidency: "active" },
      ]);
    } finally {
      await store.close();
    }
  });

  it("publishes a terminal Context once and stops holding it", async () => {
    let context = runtimeContext("active");
    const store = await startedStore({ getContext: async () => context });
    const published: ExecutionContextRecord[] = [];
    store.subscribe((value) => published.push(value));
    try {
      await store.claimByKey(context.context_key);
      context = {
        ...context,
        state_revision: "2",
        target_residency: "suspended",
        terminal_reason: "context_deleted",
        terminated_at: "2026-11-03T00:00:00.000Z",
      };
      expect(await store.claimByKey(context.context_key, true)).toBeNull();
      expect(await store.claimByKey(context.context_key, true)).toBeNull();
      expect(published.map((value) => value.terminalReason)).toEqual([
        undefined,
        "context_deleted",
      ]);
      expect(await store.list()).toEqual([]);
    } finally {
      await store.close();
    }
  });

  it("re-reads every held Context after hints may have been lost", async () => {
    const contexts = new Map(
      ["room-a", "room-b"].map((roomId) => {
        const context = runtimeContext("active", roomId);
        return [context.context_key, context] as const;
      }),
    );
    const getContext = vi.fn(async (key: string) => contexts.get(key)!);
    const store = await startedStore({ getContext });
    try {
      for (const key of contexts.keys()) await store.claimByKey(key);
      getContext.mockClear();
      await store.refreshAvailableContexts();
      expect(getContext).toHaveBeenCalledTimes(2);
    } finally {
      await store.close();
    }
  });

  it("applies an acceptance's committed state and follows its own Run claim revision", async () => {
    const context = runtimeContext("suspended");
    const getContext = vi.fn(async () => context);
    const store = await startedStore({ getContext });
    try {
      await store.claimByKey(context.context_key);
      store.observeCommittedState(roomRef, {
        state_revision: "4",
        target_residency: "active",
        next_input_sequence: "9",
      });
      expect(store.cached(roomRef)?.targetResidency).toBe("active");
      const advanced = store.trackOwnRevisionAdvance(roomRef);
      advanced();
      // The claim's own context.changed hint at revision 5 reads nothing.
      await store.claimByKey(context.context_key, true, "changed", "5");
      expect(getContext).toHaveBeenCalledOnce();
    } finally {
      await store.close();
    }
  });

  it("carries a trusted shared Task scope and rejects one for another Context", async () => {
    const scope = {
      version: 1 as const,
      tenant_id: "tenant-acme",
      agent_id: "agent-reviewer",
      origin_room_id: "room-review",
      role: "meta" as const,
    };
    let current: RuntimeContext = {
      ...runtimeContext("active"),
      shared_task_scope: scope,
    };
    const store = await startedStore({ getContext: async () => current });
    try {
      expect(
        (await store.claimByKey(current.context_key))?.sharedTaskScope,
      ).toEqual({
        version: 1,
        tenantId: "tenant-acme",
        agentId: "agent-reviewer",
        originRoomId: "room-review",
        role: "meta",
      });
      for (const forged of [
        { ...scope, origin_room_id: "room-other" },
        { ...scope, agent_id: "agent-other" },
        { ...scope, tenant_id: "tenant-other" },
        { ...scope, role: "alter_ego" as const, task_id: "task-1" },
      ]) {
        current = {
          ...current,
          state_revision: String(Number(current.state_revision) + 1),
          shared_task_scope: forged,
        };
        await expect(
          store.claimByKey(current.context_key, true),
        ).rejects.toThrow("Shared Task scope does not match its Context");
      }
    } finally {
      await store.close();
    }
  });

  it("holds an ensured Context and keeps its existing suspended residency", async () => {
    const existing = runtimeContext("suspended");
    const ensureContext = vi.fn(async () => ({
      created: false,
      context: existing,
    }));
    const store = await startedStore({ ensureContext });
    try {
      const ensured = await store.ensure(roomRef);
      expect(ensured).toEqual({ created: false, record: record() });
      expect(ensureContext).toHaveBeenCalledWith({
        ref: {
          kind: "meta",
          agent_id: "agent-reviewer",
          room_id: "room-review",
        },
        target_residency: "active",
      });
      expect(await store.list()).toEqual([record()]);
    } finally {
      await store.close();
    }
  });

  it("holds a Context whose residency it activates", async () => {
    let context = runtimeContext("suspended");
    const setContextResidency = vi.fn(async () => {
      context = {
        ...context,
        state_revision: "2",
        target_residency: "active",
      };
      return context;
    });
    const store = await startedStore({
      getContext: async () => context,
      setContextResidency,
    });
    try {
      expect(await store.setTargetResidency(roomRef, "active")).toBe("updated");
      expect(setContextResidency).toHaveBeenCalledWith({
        context_key: context.context_key,
        expected_revision: "1",
        target_residency: "active",
      });
      expect(await store.list()).toEqual([
        { ...record(), targetResidency: "active" },
      ]);
    } finally {
      await store.close();
    }
  });

  it("retries active residency 409 conflicts when state_revision advances concurrently", async () => {
    let context = runtimeContext("suspended");
    let attempts = 0;
    const setContextResidency = vi.fn(async (input) => {
      attempts += 1;
      if (attempts === 1) {
        // Simulate ClaimLocalRun advancing state_revision between GET and POST.
        context = { ...context, state_revision: "2" };
        throw Object.assign(new Error("conflict"), { status: 409 });
      }
      expect(input.expected_revision).toBe("2");
      context = {
        ...context,
        state_revision: "3",
        target_residency: "active",
      };
      return context;
    });
    const store = await startedStore({
      getContext: async () => context,
      setContextResidency,
    });
    try {
      expect(await store.setTargetResidency(roomRef, "active")).toBe("updated");
      expect(setContextResidency).toHaveBeenCalledTimes(2);
      expect(store.cached(roomRef)?.targetResidency).toBe("active");
      expect(await store.list()).toEqual([
        { ...record(), targetResidency: "active" },
      ]);
    } finally {
      await store.close();
    }
  });

  it("accepts and holds an active Context when a 409 refresh observes active residency", async () => {
    let context = runtimeContext("suspended");
    const setContextResidency = vi.fn(async () => {
      context = {
        ...context,
        state_revision: "2",
        target_residency: "active",
      };
      throw Object.assign(new Error("conflict"), { status: 409 });
    });
    const store = await startedStore({
      getContext: async () => context,
      setContextResidency,
    });
    try {
      expect(await store.setTargetResidency(roomRef, "active")).toBe("updated");
      expect(setContextResidency).toHaveBeenCalledTimes(1);
      expect(store.cached(roomRef)?.targetResidency).toBe("active");
      expect(await store.list()).toEqual([
        { ...record(), targetResidency: "active" },
      ]);
    } finally {
      await store.close();
    }
  });

  it("does not retry active residency 409 on terminal or non-revision conflicts, nor suspended 409", async () => {
    const conflict = Object.assign(new Error("conflict"), { status: 409 });

    // Terminal record after 409 stops immediately without a second write.
    let terminalContext: RuntimeContext = runtimeContext("suspended");
    const terminalWrite = vi.fn(async () => {
      terminalContext = {
        ...terminalContext,
        state_revision: "2",
        terminal_reason: "room_deleted",
      };
      throw conflict;
    });
    const terminalStore = await startedStore({
      getContext: async () => terminalContext,
      setContextResidency: terminalWrite,
    });
    try {
      await expect(
        terminalStore.setTargetResidency(roomRef, "active"),
      ).rejects.toBe(conflict);
      expect(terminalWrite).toHaveBeenCalledTimes(1);
    } finally {
      await terminalStore.close();
    }

    // Same state_revision after 409 (non-revision conflict) stops immediately.
    const unchangingContext = runtimeContext("suspended");
    const nonRevisionWrite = vi.fn(async () => {
      throw conflict;
    });
    const nonRevisionStore = await startedStore({
      getContext: async () => unchangingContext,
      setContextResidency: nonRevisionWrite,
    });
    try {
      await expect(
        nonRevisionStore.setTargetResidency(roomRef, "active"),
      ).rejects.toBe(conflict);
      expect(nonRevisionWrite).toHaveBeenCalledTimes(1);
    } finally {
      await nonRevisionStore.close();
    }

    // Suspended residency writes never retry 409 even when revision advances.
    let suspendedContext = runtimeContext("active");
    const suspendedWrite = vi.fn(async () => {
      suspendedContext = { ...suspendedContext, state_revision: "2" };
      throw conflict;
    });
    const suspendedStore = await startedStore({
      getContext: async () => suspendedContext,
      setContextResidency: suspendedWrite,
    });
    try {
      await expect(
        suspendedStore.setTargetResidency(roomRef, "suspended"),
      ).rejects.toBe(conflict);
      expect(suspendedWrite).toHaveBeenCalledTimes(1);
    } finally {
      await suspendedStore.close();
    }
  });

  it("hydrates and updates compactionState without emitting rebind listeners", async () => {
    const context = {
      ...runtimeContext("active"),
      compaction_state: {
        succeeded_runs: 2,
        period_started_at_ms: 1000,
        last_run_at_ms: 2000,
        notice_pending: true,
      },
    };
    const store = await startedStore({
      ensureContext: async () => ({ created: false, context }),
    });
    try {
      const listener = vi.fn();
      const unsubscribe = store.subscribe(listener);
      const { record: loaded } = await store.ensure(roomRef, "active");
      expect(loaded.compactionState).toEqual({
        succeededRuns: 2,
        periodStartedAtMs: 1000,
        lastRunAtMs: 2000,
        noticePending: true,
      });

      listener.mockClear();
      store.observeCompactionState(roomRef, {
        succeededRuns: 3,
        periodStartedAtMs: 1000,
        lastRunAtMs: 5000,
        noticePending: false,
      });
      expect(listener).not.toHaveBeenCalled();
      expect(store.cached(roomRef)?.compactionState).toEqual({
        succeededRuns: 3,
        periodStartedAtMs: 1000,
        lastRunAtMs: 5000,
        noticePending: false,
      });
      expect((await store.list())[0]?.compactionState).toEqual({
        succeededRuns: 3,
        periodStartedAtMs: 1000,
        lastRunAtMs: 5000,
        noticePending: false,
      });

      store.observeCompactionState(roomRef, undefined);
      expect(listener).not.toHaveBeenCalled();
      expect((await store.list())[0]?.compactionState).toBeUndefined();
      unsubscribe();
    } finally {
      await store.close();
    }
  });

  it("preserves newer compactionState across stale in-flight get, ensure, and list reads", async () => {
    let releaseGet!: (value: RuntimeContext) => void;
    let releaseEnsure!: (value: {
      created: boolean;
      context: RuntimeContext;
    }) => void;
    let releaseList!: (value: RuntimeContext[]) => void;

    const initialContext: RuntimeContext = {
      ...runtimeContext("active"),
      compaction_state: {
        succeeded_runs: 1,
        period_started_at_ms: 1000,
        last_run_at_ms: 2000,
        notice_pending: false,
      },
    };
    const newerState = {
      succeededRuns: 2,
      periodStartedAtMs: 1000,
      lastRunAtMs: 5000,
      noticePending: true,
      noticeMessageId: "msg-notice",
    };

    const store = await startedStore({
      ensureContext: () =>
        new Promise((resolve) => {
          releaseEnsure = resolve;
        }),
      getContext: () =>
        new Promise((resolve) => {
          releaseGet = resolve;
        }),
      listContexts: () =>
        new Promise((resolve) => {
          releaseList = resolve;
        }),
    });

    try {
      const pendingEnsure = store.ensure(roomRef, "active");
      const pendingGet = store.get(roomRef);
      const pendingList = store.listByAgent("agent-reviewer");

      store.observeCompactionState(roomRef, newerState);

      releaseEnsure({
        created: false,
        context: structuredClone(initialContext),
      });
      releaseGet(structuredClone(initialContext));
      releaseList([structuredClone(initialContext)]);

      expect((await pendingEnsure).record.compactionState).toEqual(newerState);
      expect((await pendingGet)?.compactionState).toEqual(newerState);
      expect((await pendingList)[0]?.compactionState).toEqual(newerState);
      expect(store.cached(roomRef)?.compactionState).toEqual(newerState);
    } finally {
      await store.close();
      expect(() =>
        store.observeCompactionState(roomRef, undefined),
      ).not.toThrow();
    }
  });

  it("hydrates and updates promptDeliveryState without emitting rebind listeners", async () => {
    const initialHashA = "a".repeat(64);
    const initialHashB = "b".repeat(64);
    const nextHashA = "c".repeat(64);
    const context = {
      ...runtimeContext("active"),
      last_claimed_run_id: "run-1",
      prompt_delivery_state: {
        user_memory_sha256: initialHashA,
        context_resources_sha256: initialHashB,
        confirmed_run_id: "run-1",
      },
    };
    const store = await startedStore({
      ensureContext: async () => ({ created: false, context }),
    });
    try {
      const listener = vi.fn();
      const unsubscribe = store.subscribe(listener);
      const { record: loaded } = await store.ensure(roomRef, "active");
      expect(loaded.lastClaimedRunId).toBe("run-1");
      expect(loaded.promptDeliveryState).toEqual({
        userMemorySha256: initialHashA,
        contextResourcesSha256: initialHashB,
        confirmedRunId: "run-1",
      });

      listener.mockClear();
      store.observeLastClaimedRunId(roomRef, "run-2");
      expect(listener).not.toHaveBeenCalled();
      expect(store.cached(roomRef)?.lastClaimedRunId).toBe("run-2");
      expect((await store.list())[0]?.lastClaimedRunId).toBe("run-2");

      store.observePromptDeliveryState(roomRef, {
        userMemorySha256: nextHashA,
        contextResourcesSha256: initialHashB,
        confirmedRunId: "run-2",
      });
      expect(listener).not.toHaveBeenCalled();
      expect(store.cached(roomRef)?.promptDeliveryState).toEqual({
        userMemorySha256: nextHashA,
        contextResourcesSha256: initialHashB,
        confirmedRunId: "run-2",
      });
      expect((await store.list())[0]?.promptDeliveryState).toEqual({
        userMemorySha256: nextHashA,
        contextResourcesSha256: initialHashB,
        confirmedRunId: "run-2",
      });

      store.observePromptDeliveryState(roomRef, {
        userMemoryResendRequired: true,
        contextResourcesSha256: initialHashB,
        confirmedRunId: "run-2",
      });
      expect(listener).not.toHaveBeenCalled();
      expect(store.cached(roomRef)?.promptDeliveryState).toEqual({
        userMemoryResendRequired: true,
        contextResourcesSha256: initialHashB,
        confirmedRunId: "run-2",
      });

      // False-only resend flags normalize to undefined (unless confirmedRunId is set),
      // and resendRequired clears any conflicting hash.
      store.observePromptDeliveryState(roomRef, {
        userMemorySha256: nextHashA,
        userMemoryResendRequired: true,
        contextResourcesResendRequired: false,
      });
      expect(store.cached(roomRef)?.promptDeliveryState).toEqual({
        userMemoryResendRequired: true,
      });

      store.observePromptDeliveryState(roomRef, {
        userMemoryResendRequired: false,
        contextResourcesResendRequired: false,
        confirmedRunId: "run-3",
      });
      expect(store.cached(roomRef)?.promptDeliveryState).toEqual({
        confirmedRunId: "run-3",
      });

      store.observePromptDeliveryState(roomRef, {
        userMemoryResendRequired: false,
        contextResourcesResendRequired: false,
      });
      expect(store.cached(roomRef)?.promptDeliveryState).toBeUndefined();
      expect(
        toWirePromptDeliveryState({
          userMemoryResendRequired: true,
          contextResourcesSha256: initialHashB,
          contextResourcesResendRequired: false,
          confirmedRunId: "run-2",
        }),
      ).toEqual({
        user_memory_resend_required: true,
        context_resources_sha256: initialHashB,
        confirmed_run_id: "run-2",
      });
      expect(
        toWirePromptDeliveryState({
          confirmedRunId: "run-3",
        }),
      ).toEqual({
        confirmed_run_id: "run-3",
      });
      expect(
        toWirePromptDeliveryState({
          userMemoryResendRequired: false,
          contextResourcesResendRequired: false,
        }),
      ).toBeUndefined();

      store.observePromptDeliveryState(roomRef, undefined);
      store.observeLastClaimedRunId(roomRef, undefined);
      expect(listener).not.toHaveBeenCalled();
      expect((await store.list())[0]?.promptDeliveryState).toBeUndefined();
      expect((await store.list())[0]?.lastClaimedRunId).toBeUndefined();
      unsubscribe();
    } finally {
      await store.close();
    }
  });

  it("preserves newer promptDeliveryState across stale in-flight get, ensure, and list reads", async () => {
    let releaseGet!: (value: RuntimeContext) => void;
    let releaseEnsure!: (value: {
      created: boolean;
      context: RuntimeContext;
    }) => void;
    let releaseList!: (value: RuntimeContext[]) => void;

    const initialContext: RuntimeContext = {
      ...runtimeContext("active"),
      last_claimed_run_id: "run-1",
      prompt_delivery_state: {
        user_memory_sha256: "1".repeat(64),
        confirmed_run_id: "run-1",
      },
    };
    const newerState = {
      userMemorySha256: "2".repeat(64),
      contextResourcesSha256: "3".repeat(64),
      confirmedRunId: "run-2",
    };

    const store = await startedStore({
      ensureContext: () =>
        new Promise((resolve) => {
          releaseEnsure = resolve;
        }),
      getContext: () =>
        new Promise((resolve) => {
          releaseGet = resolve;
        }),
      listContexts: () =>
        new Promise((resolve) => {
          releaseList = resolve;
        }),
    });

    try {
      const pendingEnsure = store.ensure(roomRef, "active");
      const pendingGet = store.get(roomRef);
      const pendingList = store.listByAgent("agent-reviewer");

      store.observeLastClaimedRunId(roomRef, "run-2");
      store.observePromptDeliveryState(roomRef, newerState);

      releaseEnsure({
        created: false,
        context: structuredClone(initialContext),
      });
      releaseGet(structuredClone(initialContext));
      releaseList([structuredClone(initialContext)]);

      expect((await pendingEnsure).record.promptDeliveryState).toEqual(
        newerState,
      );
      expect((await pendingEnsure).record.lastClaimedRunId).toBe("run-2");
      expect((await pendingGet)?.promptDeliveryState).toEqual(newerState);
      expect((await pendingGet)?.lastClaimedRunId).toBe("run-2");
      expect((await pendingList)[0]?.promptDeliveryState).toEqual(newerState);
      expect((await pendingList)[0]?.lastClaimedRunId).toBe("run-2");
      expect(store.cached(roomRef)?.promptDeliveryState).toEqual(newerState);
      expect(store.cached(roomRef)?.lastClaimedRunId).toBe("run-2");
    } finally {
      await store.close();
      expect(() =>
        store.observePromptDeliveryState(roomRef, undefined),
      ).not.toThrow();
      expect(() =>
        store.observeLastClaimedRunId(roomRef, undefined),
      ).not.toThrow();
    }
  });

  it("merges simultaneous in-flight overlays across observed fields independently and prunes them once observations end", async () => {
    const getResolvers: Array<(value: RuntimeContext) => void> = [];
    const store = await startedStore({
      getContext: () =>
        new Promise((resolve) => {
          getResolvers.push(resolve);
        }),
    });

    const staleCompaction = {
      succeeded_runs: 1,
      period_started_at_ms: 1000,
      last_run_at_ms: 1000,
      notice_pending: false,
    };
    const observedCompaction = {
      succeededRuns: 2,
      periodStartedAtMs: 1000,
      lastRunAtMs: 2000,
      noticePending: true,
      noticeMessageId: "msg-2",
    };
    const fresherServerCompaction = {
      succeeded_runs: 3,
      period_started_at_ms: 1000,
      last_run_at_ms: 3000,
      notice_pending: false,
    };
    const staleDelivery = {
      user_memory_sha256: "1".repeat(64),
      confirmed_run_id: "run-1",
    };
    const observedDelivery = {
      userMemorySha256: "2".repeat(64),
      confirmedRunId: "run-2",
    };
    const fresherServerDelivery = {
      user_memory_sha256: "3".repeat(64),
      confirmed_run_id: "run-3",
    };

    try {
      // Observation 1 starts before any local field observations.
      const pendingGet1 = store.get(roomRef);
      store.observeCompactionState(roomRef, observedCompaction);

      // Observation 2 starts after compaction_state, but before prompt_delivery_state and last_claimed_run_id.
      const pendingGet2 = store.get(roomRef);
      store.observePromptDeliveryState(roomRef, observedDelivery);
      store.observeLastClaimedRunId(roomRef, "run-2");

      // Observation 1 finishes with stale server values: all three observed fields overlay it,
      // and compaction_state is pruned for Observation 2 while the two newer fields remain.
      getResolvers[0]!({
        ...runtimeContext("active"),
        compaction_state: staleCompaction,
        prompt_delivery_state: staleDelivery,
        last_claimed_run_id: "run-1",
      });
      const record1 = await pendingGet1;
      expect(record1?.compactionState).toEqual(observedCompaction);
      expect(record1?.promptDeliveryState).toEqual(observedDelivery);
      expect(record1?.lastClaimedRunId).toBe("run-2");

      // Observation 2 finishes with fresher server compaction_state and stale delivery/run fields:
      // compaction_state stays at the server's newer value while delivery and run_id still overlay.
      getResolvers[1]!({
        ...runtimeContext("active"),
        compaction_state: fresherServerCompaction,
        prompt_delivery_state: staleDelivery,
        last_claimed_run_id: "run-1",
      });
      const record2 = await pendingGet2;
      expect(record2?.compactionState).toEqual({
        succeededRuns: 3,
        periodStartedAtMs: 1000,
        lastRunAtMs: 3000,
        noticePending: false,
      });
      expect(record2?.promptDeliveryState).toEqual(observedDelivery);
      expect(record2?.lastClaimedRunId).toBe("run-2");

      // All observations ended so overlays are pruned; a subsequent read applies server state directly.
      const pendingGet3 = store.get(roomRef);
      getResolvers[2]!({
        ...runtimeContext("active"),
        compaction_state: staleCompaction,
        prompt_delivery_state: fresherServerDelivery,
        last_claimed_run_id: "run-3",
      });
      const record3 = await pendingGet3;
      expect(record3?.compactionState).toEqual({
        succeededRuns: 1,
        periodStartedAtMs: 1000,
        lastRunAtMs: 1000,
        noticePending: false,
      });
      expect(record3?.promptDeliveryState).toEqual({
        userMemorySha256: "3".repeat(64),
        confirmedRunId: "run-3",
      });
      expect(record3?.lastClaimedRunId).toBe("run-3");
    } finally {
      await store.close();
    }
  });

  it("re-emits a cached held record on work claimByKey without another network read, while non-work claims stay quiet", async () => {
    const context = runtimeContext("suspended");
    const getContext = vi.fn(async () => context);
    const store = await startedStore({ getContext });
    const published: ExecutionContextRecord[] = [];
    store.subscribe((record) => published.push(record));

    try {
      await store.claimByKey(context.context_key, false, "work");
      expect(getContext).toHaveBeenCalledTimes(1);
      expect(published).toHaveLength(1);

      // A repeated work claim for an already-held Context re-emits the cached
      // record with zero extra network reads so a missing executor can recover.
      await store.claimByKey(context.context_key, false, "work");
      expect(getContext).toHaveBeenCalledTimes(1);
      expect(published).toHaveLength(2);
      expect(published[1]).toEqual(published[0]);

      // Non-work claims returning the cached record do not re-emit.
      await store.claimByKey(context.context_key, false, "changed", "1");
      await store.claimByKey(context.context_key, false, "ensure");
      expect(getContext).toHaveBeenCalledTimes(1);
      expect(published).toHaveLength(2);
    } finally {
      await store.close();
    }
  });

  it.each(["changed", "ensure"] as const)(
    "notifies listeners once when work wakes join a %s refresh with or without a revision change",
    async (refreshMode) => {
      const context = runtimeContext("suspended");
      let releaseRefresh: (() => void) | undefined;
      let calls = 0;
      const getContext = vi.fn(async () => {
        calls += 1;
        if (calls === 2) {
          await new Promise<void>((resolve) => {
            releaseRefresh = resolve;
          });
        }
        return context;
      });
      const store = await startedStore({ getContext });
      const published: ExecutionContextRecord[] = [];
      store.subscribe((record) => published.push(record));

      try {
        await store.claimByKey(context.context_key, false, "work");
        expect(getContext).toHaveBeenCalledTimes(1);
        expect(published).toHaveLength(1);

        // Start an in-flight non-work refresh for the already-held Context.
        const refreshing = store.claimByKey(
          context.context_key,
          true,
          refreshMode,
        );
        await vi.waitFor(() => expect(releaseRefresh).toBeDefined());

        // Two concurrent work wakes coalesce onto the in-flight refresh.
        const wake1 = store.claimByKey(context.context_key, false, "work");
        const wake2 = store.claimByKey(context.context_key, false, "work");

        releaseRefresh!();
        const [refreshed, woke1, woke2] = await Promise.all([
          refreshing,
          wake1,
          wake2,
        ]);

        expect(refreshed).toEqual(published[0]);
        expect(woke1).toEqual(published[0]);
        expect(woke2).toEqual(published[0]);
        expect(getContext).toHaveBeenCalledTimes(2);
        expect(published).toHaveLength(2);
        expect(published[1]).toEqual(published[0]);

        // A subsequent non-work refresh with unchanged state_revision and no
        // coalesced work wake stays quiet.
        await store.claimByKey(context.context_key, true, refreshMode);
        expect(getContext).toHaveBeenCalledTimes(3);
        expect(published).toHaveLength(2);

        // The revision change itself publishes the record to the listener.
        getContext.mockResolvedValueOnce({ ...context, state_revision: "2" });
        await Promise.all([
          store.claimByKey(context.context_key, true, refreshMode),
          store.claimByKey(context.context_key, false, "work"),
        ]);
        expect(published).toHaveLength(3);
      } finally {
        await store.close();
      }
    },
  );
});

const startedStore = async (
  overrides: Parameters<typeof createTeamHubRuntimeStateClientFake>[0],
): Promise<TeamHubExecutionContextStore> => {
  const store = new TeamHubExecutionContextStore({
    client: createTeamHubRuntimeStateClientFake({
      reconcileContexts: emptyReconciliation,
      ...overrides,
    }),
  });
  await store.start();
  return store;
};

const emptyReconciliation = async () => ({
  examined_count: 0,
  existing_count: 0,
  created_count: 0,
  created_context_keys: [],
});

const roomRef = {
  kind: "meta" as const,
  agentId: "agent-reviewer",
  roomId: "room-review",
};

const record = (): ExecutionContextRecord => ({
  ref: roomRef,
  roomKind: "collaboration",
  targetResidency: "suspended",
});

const runtimeContext = (
  targetResidency: RuntimeContext["target_residency"],
  roomId = "room-review",
): RuntimeContext => ({
  context_key: `["meta","agent-reviewer","room","${roomId}"]`,
  ref: { kind: "meta", agent_id: "agent-reviewer", room_id: roomId },
  tenant_id: "tenant-acme",
  agent_actor_id: "actor-reviewer",
  room_kind: "collaboration",
  target_residency: targetResidency,
  state_revision: "1",
  next_input_sequence: "0",
});
