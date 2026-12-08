import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { LocalModelsSnapshot } from "@linger/wire-contracts/runner-gateway/types";
import { AdaptiveLimit } from "../../../src/agent/runner-gateway/adaptive-limit.js";
import {
  endpointConcurrency,
  INTERACTIVE_STALL_MS,
  ModelQueue,
  type ModelEndpoint,
} from "../../../src/agent/runner-gateway/model-queue.js";
import { setAgentLogOptions } from "../../../src/agent/observability/agent-log.js";
import {
  COMPACTION_PRIORITY,
  modelCallPolicies,
  runPriorities,
  RunPriority,
  type ModelCallKind,
  type ModelLease,
} from "../../../src/model-tasks.js";

const codex: ModelEndpoint = {
  computerId: "runner-local",
  runtimeType: "codex",
};
const claude: ModelEndpoint = {
  computerId: "runner-local",
  runtimeType: "claude",
};
const done = { outcome: "completed" };

const call = (kind: ModelCallKind, key: string = kind) => ({
  priority: modelCallPolicies[kind].priority,
  kind,
  key,
});
const run = (key = "run") => ({
  priority: runPriorities.chat,
  kind: "chat",
  key,
});
const compaction = {
  priority: COMPACTION_PRIORITY,
  kind: "compaction",
  key: "context",
};

/** Tracks whether an acquire has resolved without awaiting it. */
function track<T>(promise: Promise<T>) {
  const state: { value?: T; error?: unknown } = {};
  void promise.then(
    (value) => (state.value = value),
    (error: unknown) => (state.error = error),
  );
  return state;
}

const flush = () => vi.advanceTimersByTimeAsync(0);
const fixed = (limit: number) => ({ initial: limit, max: limit });
/** One finished Run request: so many ms per thousand prompt tokens. Time
 * stands still, so it is judged by the units running when it reports. */
const latency = (
  msPerThousand: number,
  source: "run" | "call" = "run",
  endedMsAgo = 0,
) => ({
  type: "latency" as const,
  source,
  latencyMs: msPerThousand * 4,
  endedMsAgo,
  workTokens: 4_000,
});
const callLatency = (msPerThousand: number) => latency(msPerThousand, "call");
const signal = new AbortController().signal;

describe("ModelQueue", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it("starts queued units by priority, then arrival, one at a time on a gateway endpoint", async () => {
    const queue = new ModelQueue(() => fixed(1));
    const first = await queue.acquire(codex, call("wiki", "w1"), signal);
    const wiki = track(queue.acquire(codex, call("wiki", "w2"), signal));
    const memory = track(queue.acquire(codex, call("memory"), signal));
    const pack = track(queue.acquire(codex, compaction, signal));
    const chat = track(queue.acquire(codex, run(), signal));
    await flush();
    expect([wiki, memory, pack, chat].map(({ value }) => value)).toEqual([
      undefined,
      undefined,
      undefined,
      undefined,
    ]);

    // A running unit is never interrupted; the Run goes next.
    first.release(done);
    await flush();
    expect(chat.value).toBeDefined();
    expect(pack.value).toBeUndefined();

    for (const [next, after] of [
      [chat, pack],
      [pack, memory],
      [memory, wiki],
    ] as const) {
      next.value!.release(done);
      await flush();
      expect(after.value).toBeDefined();
    }
  });

  it("runs as many units at once as the endpoint's concurrency, each endpoint on its own", async () => {
    const queue = new ModelQueue((endpoint) =>
      fixed(endpoint.runtimeType === "claude" ? 2 : 1),
    );
    await queue.acquire(codex, run("a"), signal);
    const codexWaits = track(queue.acquire(codex, run("b"), signal));
    const both = [
      track(queue.acquire(claude, run("c"), signal)),
      track(queue.acquire(claude, run("d"), signal)),
    ];
    const third = track(queue.acquire(claude, call("wiki"), signal));
    await flush();
    expect(codexWaits.value).toBeUndefined();
    expect(both.every(({ value }) => value)).toBe(true);
    expect(third.value).toBeUndefined();
  });

  it("drops a waiter whose caller stops waiting", async () => {
    const queue = new ModelQueue(() => fixed(1));
    const first = await queue.acquire(codex, call("memory"), signal);
    const stop = new AbortController();
    const dropped = track(queue.acquire(codex, call("memory"), stop.signal));
    const kept = track(queue.acquire(codex, call("wiki"), signal));
    stop.abort(new Error("caller left"));
    await flush();
    expect(dropped.error).toEqual(new Error("caller left"));

    first.release(done);
    await flush();
    expect(kept.value).toBeDefined();
  });

  it("rejects every waiter of a Computer that disconnects", async () => {
    const queue = new ModelQueue(() => fixed(1));
    await queue.acquire(codex, call("memory"), signal);
    await queue.acquire(claude, call("memory"), signal);
    const waiting = [
      track(queue.acquire(codex, run(), signal)),
      track(queue.acquire(claude, compaction, signal)),
    ];
    queue.rejectWaiters(codex.computerId, new Error("offline"));
    await flush();
    expect(waiting.map(({ error }) => error)).toEqual([
      new Error("offline"),
      new Error("offline"),
    ]);
  });

  it("frees a place once however often it is released", async () => {
    const queue = new ModelQueue(() => fixed(1));
    const first: ModelLease = await queue.acquire(codex, run(), signal);
    const second = track(queue.acquire(codex, call("wiki"), signal));
    const third = track(queue.acquire(codex, call("wiki"), signal));
    first.release(done);
    first.release(done);
    await flush();
    expect(second.value).toBeDefined();
    expect(third.value).toBeUndefined();
  });

  it("frees a slot while suspended and avoids double-decrementing if finished while suspended", async () => {
    const queue = new ModelQueue(() => fixed(1));
    const first = await queue.acquire(codex, run("r1"), signal);
    const second = track(queue.acquire(codex, run("r2"), signal));
    await flush();
    expect(second.value).toBeUndefined();

    // Suspending the sole active lease keeps endpoint state alive and admits r2.
    first.suspend();
    first.suspend();
    await flush();
    expect(second.value).toBeDefined();

    // Releasing r2 opens space for a third waiter; resuming r1 restores its occupancy without blocking.
    const third = track(queue.acquire(codex, run("r3"), signal));
    first.resume();
    first.resume();
    await flush();
    expect(third.value).toBeUndefined();

    second.value!.release(done);
    await flush();
    expect(third.value).toBeUndefined();

    first.release(done);
    await flush();
    expect(third.value).toBeDefined();
    third.value!.release(done);
    await flush();

    // Finishing while suspended must not underflow active count.
    const fourth = await queue.acquire(codex, run("r4"), signal);
    const fifth = track(queue.acquire(codex, run("r5"), signal));
    fourth.suspend();
    fourth.release(done);
    await flush();
    expect(fifth.value).toBeDefined();
    fifth.value!.release(done);
  });
});

describe("ModelQueue limit", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it("leaves the last place to a Run once background work could take it", async () => {
    const queue = new ModelQueue(() => fixed(2));
    await queue.acquire(codex, call("wiki", "w1"), signal);
    const wiki = track(queue.acquire(codex, call("wiki", "w2"), signal));
    const chat = track(queue.acquire(codex, run(), signal));
    await flush();
    expect(wiki.value).toBeUndefined();
    expect(chat.value).toBeDefined();

    // With one place, background work still runs.
    const single = new ModelQueue(() => fixed(1));
    expect(await single.acquire(claude, call("wiki"), signal)).toBeDefined();
  });

  it("admits only interactive work above soft, including when chat occupies an ordinary place", async () => {
    const queue = new ModelQueue(() => fixed(3));
    const routine = await queue.acquire(
      codex,
      { kind: "routine", priority: runPriorities.routine, key: "r" },
      signal,
    );
    const chat = await queue.acquire(codex, run(), signal);
    const task = track(
      queue.acquire(
        codex,
        { kind: "task", priority: runPriorities.task, key: "t" },
        signal,
      ),
    );
    const doc = track(
      queue.acquire(
        codex,
        { kind: "document", priority: runPriorities.document, key: "d" },
        signal,
      ),
    );
    const ask = await queue.acquire(codex, call("voice_ask"), signal);
    const next = track(queue.acquire(codex, run(), signal));
    await flush();
    expect([task.value, doc.value, next.value]).toEqual([
      undefined,
      undefined,
      undefined,
    ]);
    ask.release(done);
    await flush();
    expect(next.value).toBeDefined();
    chat.release(done);
    await flush();
    expect(task.value).toBeUndefined();
    routine.release(done);
    await flush();
    expect(task.value).toBeDefined();
    expect(doc.value).toBeUndefined();
  });

  it("asks a lower Run to yield whenever interactive work first in line cannot start", async () => {
    const asked = vi.fn();
    const queue = new ModelQueue(() => fixed(2), Date.now, asked);
    const task = await queue.acquire(
      codex,
      { kind: "task", priority: runPriorities.task, key: "t" },
      signal,
    );
    const chat = await queue.acquire(codex, run(), signal);
    const wiki = track(queue.acquire(codex, call("wiki"), signal));
    await flush();
    expect(asked).not.toHaveBeenCalled();
    const notes = track(queue.acquire(codex, call("meeting_notes"), signal));
    await flush();
    expect(asked).toHaveBeenLastCalledWith(
      codex,
      modelCallPolicies.meeting_notes.priority,
      1,
    );
    task.release(done);
    await flush();
    expect(notes.value).toBeDefined();
    expect(wiki.value).toBeUndefined();
    asked.mockClear();
    notes.value!.release(done);
    chat.release(done);
    await flush();
    expect(wiki.value).toBeDefined();
    expect(asked).not.toHaveBeenCalled();
  });

  it("lets every Meta Run take the last place before Tasks and Documents", async () => {
    const asked = vi.fn();
    const queue = new ModelQueue(() => fixed(2), Date.now, asked);
    await queue.acquire(
      codex,
      { kind: "task", priority: runPriorities.task, key: "t1" },
      signal,
    );
    const task = track(
      queue.acquire(
        codex,
        { kind: "task", priority: runPriorities.task, key: "t2" },
        signal,
      ),
    );
    const followUp = track(
      queue.acquire(
        codex,
        { kind: "follow_up", priority: runPriorities.follow_up, key: "f" },
        signal,
      ),
    );
    await flush();
    expect(task.value).toBeUndefined();
    expect(followUp.value).toBeDefined();
    const routine = track(
      queue.acquire(
        codex,
        { kind: "routine", priority: runPriorities.routine, key: "r" },
        signal,
      ),
    );
    await flush();
    expect(routine.value).toBeUndefined();
    // Waiting Meta work asks for a yield; only a lower Run gives one.
    expect(asked).toHaveBeenLastCalledWith(codex, runPriorities.routine, 1);
  });

  it("moves a waiting Run up when its priority rises, in arrival order within it", async () => {
    const asked = vi.fn();
    const queue = new ModelQueue(() => fixed(1), Date.now, asked);
    const holder = await queue.acquire(
      codex,
      { kind: "proactive", priority: runPriorities.proactive, key: "p" },
      signal,
    );
    const routine = track(
      queue.acquire(
        codex,
        { kind: "routine", priority: runPriorities.routine, key: "r" },
        signal,
      ),
    );
    const priority = new RunPriority(runPriorities.follow_up);
    const followUp = track(
      queue.acquire(codex, { kind: "follow_up", priority, key: "f" }, signal),
    );
    const chat = track(queue.acquire(codex, run("c"), signal));
    await flush();
    expect(asked).toHaveBeenLastCalledWith(codex, runPriorities.chat, 1);
    asked.mockClear();

    priority.raise(runPriorities.chat);
    expect(asked).toHaveBeenLastCalledWith(codex, runPriorities.chat, 1);
    holder.release(done);
    await flush();
    expect(followUp.value).toBeDefined();
    expect([routine.value, chat.value]).toEqual([undefined, undefined]);
    followUp.value!.release(done);
    await flush();
    expect(chat.value).toBeDefined();
    expect(routine.value).toBeUndefined();

    // A raise after admission changes nothing in the queue.
    priority.raise(0);
    chat.value!.release(done);
    await flush();
    expect(routine.value).toBeDefined();
  });

  it("logs once who holds the places when interactive work waits too long", async () => {
    vi.stubEnv("AGENT_LOG_LEVEL", "info");
    setAgentLogOptions({ format: "json" });
    const output = vi.spyOn(console, "warn").mockImplementation(() => {});
    const holders = [{ operation_id: "op-task", yield_blocker: "interaction" }];
    const queue = new ModelQueue(
      () => fixed(1),
      Date.now,
      () => undefined,
      () => holders,
    );
    try {
      const task = await queue.acquire(
        codex,
        { kind: "task", priority: runPriorities.task, key: "t" },
        signal,
      );
      const priority = new RunPriority(runPriorities.task);
      const waiting = track(
        queue.acquire(codex, { kind: "task", priority, key: "w" }, signal),
      );
      await vi.advanceTimersByTimeAsync(INTERACTIVE_STALL_MS);
      const stalls = () =>
        output.mock.calls
          .map(([line]) => JSON.parse(String(line)))
          .filter((entry) => entry.event === "model_queue.interactive_waiting");
      expect(stalls()).toEqual([]);
      priority.raise(runPriorities.chat);
      await vi.advanceTimersByTimeAsync(INTERACTIVE_STALL_MS * 3);
      expect(stalls()).toEqual([
        expect.objectContaining({
          kind: "task",
          priority: runPriorities.chat,
          waited_ms: INTERACTIVE_STALL_MS * 2,
          active: 1,
          holders,
        }),
      ]);
      task.release(done);
      await flush();
      waiting.value!.release(done);
    } finally {
      setAgentLogOptions();
      vi.unstubAllEnvs();
      output.mockRestore();
    }
  });

  it("promotes confirmed concurrency only through silent background probes, never on interactive work alone", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 3 }),
      () => now,
    );
    // Interactive work alone stays at the confirmed limit of one.
    const chatA = await queue.acquire(codex, run("a"), signal);
    const chatB = track(queue.acquire(codex, run("b"), signal));
    for (let i = 0; i < 4; i++) {
      now += 10_000;
      queue.observe(codex, latency(500));
    }
    await flush();
    expect(chatB.value).toBeUndefined();
    chatA.release(done);
    await flush();
    chatB.value!.release(done);
    await flush();

    // Three lone background calls establish the baseline.
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("wiki", `b${i}`), signal);
      now += 10_000;
      queue.observe(codex, callLatency(500));
      bg.release(done);
    }

    // Two waiting background calls trigger a silent probe for two and promote
    // once both stay within raiseAtMost(2) (1.6x) of the baseline.
    const p1 = await queue.acquire(codex, call("wiki", "p1"), signal);
    const p2 = track(queue.acquire(codex, call("wiki", "p2"), signal));
    await flush();
    expect(p2.value).toBeDefined();
    now += 10_000;
    queue.observe(codex, callLatency(550));
    p1.release(done);
    queue.observe(codex, callLatency(580));
    p2.value!.release(done);
    await flush();

    // Confirmed limit is now two: background alone still leaves the last place
    // free for chat, and chat starts right alongside one running background call.
    const bg1 = await queue.acquire(codex, call("wiki", "s1"), signal);
    const bg2 = track(queue.acquire(codex, call("wiki", "s2"), signal));
    const chat = track(queue.acquire(codex, run("c"), signal));
    await flush();
    expect(bg2.value).toBeUndefined();
    expect(chat.value).toBeDefined();
    bg1.release(done);
    await flush();
    // While chat holds the single slot at confirmed limit 2, background waits.
    expect(bg2.value).toBeUndefined();
    chat.value!.release(done);
    await flush();
    expect(bg2.value).toBeDefined();
    bg2.value!.release(done);
  });

  it("fast-fails a slow probe and keeps confirmed concurrency at one for a single-concurrency endpoint", async () => {
    let now = 0;
    const asked = vi.fn();
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 4 }),
      () => now,
      asked,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("memory", `b${i}`), signal);
      now += 10_000;
      queue.observe(codex, callLatency(500));
      bg.release(done);
    }

    // Probe for two starts with two background calls.
    const p1 = await queue.acquire(codex, call("memory", "p1"), signal);
    const p2 = track(queue.acquire(codex, call("memory", "p2"), signal));
    const p3 = track(queue.acquire(codex, call("memory", "p3"), signal));
    await flush();
    expect(p2.value).toBeDefined();
    expect(p3.value).toBeUndefined();

    // First sample > 1.8x fails the probe immediately without waiting for more.
    now += 20_000;
    queue.observe(codex, callLatency(1_000));
    p1.release(done);
    await flush();
    // p3 does not start while p2 drains because the probe failed back to one.
    expect(p3.value).toBeUndefined();
    p2.value!.release(done);
    await flush();
    expect(p3.value).toBeDefined();

    // Chat arriving while p3 runs sees confirmed limit 1 and asks p3 to yield.
    const chat = track(queue.acquire(codex, run("chat"), signal));
    await flush();
    expect(chat.value).toBeUndefined();
    expect(asked).toHaveBeenLastCalledWith(codex, runPriorities.chat, 1);
  });

  it("records a ceiling on a two-call FIFO burst where the second call drains alone at mean 1.5", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 3 }),
      () => now,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("memory", `b${i}`), signal);
      now += 3_000;
      queue.observe(codex, {
        type: "latency",
        source: "call",
        latencyMs: 3_000,
        endedMsAgo: 0,
        workTokens: 3_000,
      });
      bg.release(done);
    }

    // Two calls start together on a single-slot FIFO server: the first finishes
    // fast at t=3s (mean 2.0), the second waits 3s then runs alone 3s (mean 1.5, 2.0x).
    const p1 = await queue.acquire(codex, call("memory", "p1"), signal);
    const p2 = track(queue.acquire(codex, call("memory", "p2"), signal));
    await flush();
    expect(p2.value).toBeDefined();
    now += 3_000;
    queue.observe(codex, {
      type: "latency",
      source: "call",
      latencyMs: 3_000,
      endedMsAgo: 0,
      workTokens: 3_000,
    });
    p1.release(done);
    now += 3_000;
    queue.observe(codex, {
      type: "latency",
      source: "call",
      latencyMs: 6_000,
      endedMsAgo: 0,
      workTokens: 3_000,
    });
    p2.value!.release(done);
    await flush();

    // Ceiling 2 must be recorded so the very next burst does not immediately re-probe.
    const next1 = await queue.acquire(codex, call("memory", "n1"), signal);
    const next2 = track(queue.acquire(codex, call("memory", "n2"), signal));
    await flush();
    expect(next2.value).toBeUndefined();
    next1.release(done);
  });

  it("rejects a gray-zone probe (1.6x to 1.8x) so confirmed concurrency stays at one", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 3 }),
      () => now,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("memory", `b${i}`), signal);
      now += 10_000;
      queue.observe(codex, callLatency(500));
      bg.release(done);
    }

    const p1 = await queue.acquire(codex, call("memory", "p1"), signal);
    const p2 = track(queue.acquire(codex, call("memory", "p2"), signal));
    await flush();
    expect(p2.value).toBeDefined();
    // Both samples are 1.7x slower (between 1.6 and 1.8): probe fails.
    now += 17_000;
    queue.observe(codex, callLatency(850));
    p1.release(done);
    queue.observe(codex, callLatency(850));
    p2.value!.release(done);
    await flush();

    // Confirmed limit stays one: two chats serialize.
    const c1 = await queue.acquire(codex, run("c1"), signal);
    const c2 = track(queue.acquire(codex, run("c2"), signal));
    await flush();
    expect(c2.value).toBeUndefined();
    c1.release(done);
  });

  it("promotes a batched 1 -> 2 probe at 1.45x with full overlap while still fast-failing 2.0x FIFO", async () => {
    let now = 0;
    const batched = new ModelQueue(
      () => ({ initial: 1, max: 4 }),
      () => now,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await batched.acquire(codex, call("wiki", `b${i}`), signal);
      now += 10_000;
      batched.observe(codex, callLatency(500));
      bg.release(done);
    }

    // Both concurrent calls run at 1.45x baseline (725 ms/1k) with 100% overlap:
    // aggregate throughput gain is 2 / 1.45 = 1.38x >= 1.25x, so limit promotes to 2.
    const p1 = await batched.acquire(codex, call("wiki", "p1"), signal);
    const p2 = track(batched.acquire(codex, call("wiki", "p2"), signal));
    await flush();
    expect(p2.value).toBeDefined();
    now += 14_500;
    batched.observe(codex, callLatency(725));
    p1.release(done);
    batched.observe(codex, callLatency(725));
    p2.value!.release(done);
    await flush();

    const r1 = await batched.acquire(codex, run("r1"), signal);
    const r2 = track(batched.acquire(codex, run("r2"), signal));
    await flush();
    expect(r2.value).toBeDefined();
    r1.release(done);
    r2.value!.release(done);

    // 1-slot FIFO server at 2.0x still fast-fails back to 1.
    let nowFifo = 0;
    const fifo = new ModelQueue(
      () => ({ initial: 1, max: 4 }),
      () => nowFifo,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await fifo.acquire(codex, call("wiki", `f${i}`), signal);
      nowFifo += 10_000;
      fifo.observe(codex, callLatency(500));
      bg.release(done);
    }
    const f1 = await fifo.acquire(codex, call("wiki", "fp1"), signal);
    const f2 = track(fifo.acquire(codex, call("wiki", "fp2"), signal));
    await flush();
    expect(f2.value).toBeDefined();
    nowFifo += 10_000;
    fifo.observe(codex, callLatency(500));
    f1.release(done);
    nowFifo += 10_000;
    fifo.observe(codex, callLatency(1_000));
    f2.value!.release(done);
    await flush();

    const c1 = await fifo.acquire(codex, run("c1"), signal);
    const c2 = track(fifo.acquire(codex, run("c2"), signal));
    await flush();
    expect(c2.value).toBeUndefined();
    c1.release(done);
  });

  it("keeps confirmed limit 4 stable at 2.3x steady-state ratio and demotes to 3 above 3.1x", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 4, max: 8 }),
      () => now,
    );
    // Establish lone-unit run baseline (500 ms/1k).
    const r1 = await queue.acquire(codex, run("r1"), signal);
    for (let i = 0; i < 3; i++) {
      now += 10_000;
      queue.observe(codex, latency(500));
    }

    // Ramp up to 4 concurrent runs at 2.3x baseline (1150 ms/1k < lowerAbove(4) = 3.1x):
    // confirmed limit must stay at 4.
    const r2 = await queue.acquire(codex, run("r2"), signal);
    const r3 = await queue.acquire(codex, run("r3"), signal);
    const r4 = await queue.acquire(codex, run("r4"), signal);
    for (let i = 0; i < 4; i++) {
      now += 10_000;
      queue.observe(codex, latency(1_150));
    }
    r4.release(done);
    const r4Replacement = track(queue.acquire(codex, run("r4-next"), signal));
    await flush();
    expect(r4Replacement.value).toBeDefined();

    // Genuine thrashing above 3.1x (3.2x = 1600 ms/1k) demotes limit from 4 to 3.
    for (let i = 0; i < 4; i++) {
      now += 10_000;
      queue.observe(codex, latency(1_600));
    }
    r4Replacement.value!.release(done);
    const blockedFourth = track(queue.acquire(codex, run("r5"), signal));
    await flush();
    expect(blockedFourth.value).toBeUndefined();

    // Releasing one more brings active count to 2 (< 3), admitting the waiter.
    r3.release(done);
    await flush();
    expect(blockedFourth.value).toBeDefined();
    r1.release(done);
    r2.release(done);
    blockedFourth.value!.release(done);
  });

  it("aborts a probe at once when interactive work arrives and asks all extra probing calls to yield", async () => {
    let now = 0;
    const asked = vi.fn();
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 3 }),
      () => now,
      asked,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("memory", `b${i}`), signal);
      now += 10_000;
      queue.observe(codex, callLatency(500));
      bg.release(done);
    }

    const p1 = await queue.acquire(codex, call("memory", "p1"), signal);
    const p2 = track(queue.acquire(codex, call("memory", "p2"), signal));
    await flush();
    expect(p2.value).toBeDefined();

    // Interactive chat arrives mid-probe: both probing calls are asked to yield.
    const chat = track(queue.acquire(codex, run("chat"), signal));
    await flush();
    expect(chat.value).toBeUndefined();
    expect(asked).toHaveBeenLastCalledWith(codex, runPriorities.chat, 2);

    p1.release(done);
    await flush();
    expect(chat.value).toBeUndefined();
    p2.value!.release(done);
    await flush();
    expect(chat.value).toBeDefined();
    chat.value!.release(done);
    await flush();

    // Aborting for interactive work sets no ceiling, so background can probe right after.
    const q1 = await queue.acquire(codex, call("memory", "q1"), signal);
    const q2 = track(queue.acquire(codex, call("memory", "q2"), signal));
    await flush();
    expect(q2.value).toBeDefined();
    q1.release(done);
    q2.value!.release(done);
  });

  it("aborts a probe and trims calls above the confirmed limit when a Task or compaction arrives", async () => {
    let now = 0;
    const asked = vi.fn();
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 3 }),
      () => now,
      asked,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("memory", `b${i}`), signal);
      now += 10_000;
      queue.observe(codex, callLatency(500));
      bg.release(done);
    }

    const p1 = await queue.acquire(codex, call("memory", "p1"), signal);
    const p2 = track(queue.acquire(codex, call("memory", "p2"), signal));
    await flush();
    expect(p2.value).toBeDefined();

    // Task (priority 12) aborts the probe and trims the one excess probing call,
    // leaving one call at the confirmed limit of one.
    const task = track(
      queue.acquire(
        codex,
        { kind: "task", priority: runPriorities.task, key: "t1" },
        signal,
      ),
    );
    await flush();
    expect(task.value).toBeUndefined();
    expect(asked).toHaveBeenLastCalledWith(codex, runPriorities.task, 1);

    asked.mockClear();
    p2.value!.release(done);
    await flush();
    // At the confirmed limit of one, Task waits for the remaining call without yielding it.
    expect(task.value).toBeUndefined();
    expect(asked).not.toHaveBeenCalled();

    p1.release(done);
    await flush();
    expect(task.value).toBeDefined();
    task.value!.release(done);
    await flush();

    // Promote confirmed limit to 2, then abort a probe for 3 with a Task:
    // steady-state cap at confirmed 2 is softLimit(2) = 1, so two excess
    // probing calls are trimmed and Task enters once the single remaining call finishes.
    const a1 = await queue.acquire(codex, call("memory", "a1"), signal);
    const a2 = track(queue.acquire(codex, call("memory", "a2"), signal));
    await flush();
    now += 10_000;
    queue.observe(codex, callLatency(500));
    a1.release(done);
    queue.observe(codex, callLatency(500));
    a2.value!.release(done);
    await flush();

    const r1 = await queue.acquire(codex, call("wiki", "r1"), signal);
    const r2 = track(queue.acquire(codex, call("wiki", "r2"), signal));
    const r3 = track(queue.acquire(codex, call("wiki", "r3"), signal));
    await flush();
    expect(r2.value).toBeDefined();
    expect(r3.value).toBeDefined();

    asked.mockClear();
    const task2 = track(
      queue.acquire(
        codex,
        { kind: "task", priority: runPriorities.task, key: "t2" },
        signal,
      ),
    );
    await flush();
    expect(task2.value).toBeUndefined();
    expect(asked).toHaveBeenLastCalledWith(codex, runPriorities.task, 2);

    asked.mockClear();
    r3.value!.release(done);
    await flush();
    expect(asked).toHaveBeenLastCalledWith(codex, runPriorities.task, 1);

    asked.mockClear();
    r2.value!.release(done);
    await flush();
    expect(task2.value).toBeUndefined();
    expect(asked).not.toHaveBeenCalled();

    r1.release(done);
    await flush();
    expect(task2.value).toBeDefined();
    task2.value!.release(done);
  });

  it("scales past two on pure background work via sequential probes and skips probing when calls cannot yield", async () => {
    let now = 0;
    const cannotYield = new ModelQueue(
      () => ({ initial: 1, max: 4 }),
      () => now,
      undefined,
      undefined,
      () => false,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await cannotYield.acquire(
        codex,
        call("wiki", `n${i}`),
        signal,
      );
      now += 10_000;
      cannotYield.observe(codex, callLatency(500));
      bg.release(done);
    }
    const n1 = await cannotYield.acquire(codex, call("wiki", "x1"), signal);
    const n2 = track(cannotYield.acquire(codex, call("wiki", "x2"), signal));
    await flush();
    expect(n2.value).toBeUndefined();
    n1.release(done);

    // When background calls can yield, pure background probes 1 -> 2 -> 3.
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 4 }),
      () => now,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("wiki", `b${i}`), signal);
      now += 10_000;
      queue.observe(codex, callLatency(500));
      bg.release(done);
    }
    // Probe 2 passes.
    const w1 = await queue.acquire(codex, call("wiki", "w1"), signal);
    const w2 = track(queue.acquire(codex, call("wiki", "w2"), signal));
    await flush();
    expect(w2.value).toBeDefined();
    now += 10_000;
    queue.observe(codex, callLatency(520));
    w1.release(done);
    queue.observe(codex, callLatency(520));
    w2.value!.release(done);
    await flush();

    // Probe 3 starts with three background calls and passes.
    const t1 = await queue.acquire(codex, call("wiki", "t1"), signal);
    const t2 = track(queue.acquire(codex, call("wiki", "t2"), signal));
    const t3 = track(queue.acquire(codex, call("wiki", "t3"), signal));
    await flush();
    expect(t2.value).toBeDefined();
    expect(t3.value).toBeDefined();
    now += 10_000;
    queue.observe(codex, callLatency(540));
    t1.release(done);
    queue.observe(codex, callLatency(540));
    t2.value!.release(done);
    queue.observe(codex, callLatency(540));
    t3.value!.release(done);
    await flush();

    // Confirmed limit is now 3: three interactive Runs start at once.
    const r1 = await queue.acquire(codex, run("r1"), signal);
    const r2 = track(queue.acquire(codex, run("r2"), signal));
    const r3 = track(queue.acquire(codex, run("r3"), signal));
    await flush();
    expect(r2.value).toBeDefined();
    expect(r3.value).toBeDefined();
    r1.release(done);
    r2.value!.release(done);
    r3.value!.release(done);
  });

  it("gives a place back when confirmed concurrency slows down and halves it when refused", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 2, max: 8 }),
      () => now,
    );
    // Establish run baseline at concurrency 1.
    const first = await queue.acquire(codex, run("a"), signal);
    for (let i = 0; i < 3; i++) {
      now += 10_000;
      queue.observe(codex, latency(500));
    }
    const second = await queue.acquire(codex, run("b"), signal);
    // Two at once take three times as long: back to one.
    for (let i = 0; i < 4; i++) {
      now += 10_000;
      queue.observe(codex, latency(1_500));
    }
    first.release(done);
    const third = track(queue.acquire(codex, run("c"), signal));
    await flush();
    expect(third.value).toBeUndefined();

    second.release(done);
    await flush();
    expect(third.value).toBeDefined();

    const busy = new ModelQueue(() => fixed(10));
    const held = await Promise.all(
      Array.from({ length: 5 }, (_, i) =>
        busy.acquire(claude, run(`h${i}`), signal),
      ),
    );
    busy.observe(claude, { type: "overload" });
    const refused = track(busy.acquire(claude, run("r"), signal));
    await flush();
    // Halved to five, all of them running.
    expect(refused.value).toBeUndefined();
    held[0]!.release(done);
    await flush();
    expect(refused.value).toBeDefined();
  });

  it("judges a lower limit only once the units above it have finished, placing each Run sample by when it was timed", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 3, max: 4 }),
      () => now,
    );
    const a = await queue.acquire(codex, run("a"), signal);
    for (let i = 0; i < 3; i++) {
      now += 10_000;
      queue.observe(codex, latency(500));
    }
    const b = await queue.acquire(codex, run("b"), signal);
    const c = await queue.acquire(codex, run("c"), signal);
    // A late-reporting Run timed before b and c started does not count at 3.
    now += 10_000;
    queue.observe(codex, latency(1_500, "run", 10_000));
    // Three at once are slow: drops to two. Three still run, so later slow
    // samples at concurrency 3 say nothing about two.
    for (let i = 0; i < 8; i++) {
      now += 10_000;
      queue.observe(codex, latency(1_500));
    }
    a.release(done);
    b.release(done);
    const d = track(queue.acquire(codex, run("d"), signal));
    await flush();
    expect(d.value).toBeDefined();
    c.release(done);
    d.value!.release(done);
  });

  it("keeps a failed probe as the ceiling and retries it later, waiting longer after each failed retry", async () => {
    let now = 0;
    const minutes = (count: number) => (now += count * 60_000);
    const seconds = (count: number) => (now += count * 1_000);
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 4 }),
      () => now,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("wiki", `b${i}`), signal);
      seconds(10);
      queue.observe(codex, callLatency(500));
      bg.release(done);
    }

    // First probe of two is slow -> ceiling = 2, wait 5 minutes.
    const a = await queue.acquire(codex, call("wiki", "a"), signal);
    const b = track(queue.acquire(codex, call("wiki", "b"), signal));
    await flush();
    expect(b.value).toBeDefined();
    seconds(10);
    queue.observe(codex, callLatency(1_500));
    a.release(done);
    b.value!.release(done);
    await flush();

    // Before five minutes, waiting background calls stay at one.
    const c1 = await queue.acquire(codex, call("wiki", "c1"), signal);
    const c2 = track(queue.acquire(codex, call("wiki", "c2"), signal));
    await flush();
    expect(c2.value).toBeUndefined();
    minutes(5);
    seconds(10);
    queue.observe(codex, callLatency(500));
    await flush();
    expect(c2.value).toBeDefined();

    // Retry fails too: the next retry waits ten minutes.
    seconds(10);
    queue.observe(codex, callLatency(1_500));
    c1.release(done);
    c2.value!.release(done);
    await flush();

    const d1 = await queue.acquire(codex, call("wiki", "d1"), signal);
    const d2 = track(queue.acquire(codex, call("wiki", "d2"), signal));
    minutes(5);
    seconds(10);
    queue.observe(codex, callLatency(500));
    await flush();
    expect(d2.value).toBeUndefined();
    minutes(5);
    seconds(10);
    queue.observe(codex, callLatency(500));
    await flush();
    expect(d2.value).toBeDefined();

    // This retry holds: ceiling clears, confirmed becomes 2, and 3 can be probed.
    seconds(10);
    queue.observe(codex, callLatency(500));
    d1.release(done);
    queue.observe(codex, callLatency(500));
    d2.value!.release(done);
    await flush();

    const e1 = await queue.acquire(codex, call("wiki", "e1"), signal);
    const e2 = track(queue.acquire(codex, call("wiki", "e2"), signal));
    const e3 = track(queue.acquire(codex, call("wiki", "e3"), signal));
    await flush();
    expect(e2.value).toBeDefined();
    expect(e3.value).toBeDefined();
    e1.release(done);
    e2.value!.release(done);
    e3.value!.release(done);
  });

  it("keeps a learned limit while the endpoint is idle and starts over when its link changes", async () => {
    let now = 0;
    let range = { initial: 1, max: 4 };
    const queue = new ModelQueue(
      () => range,
      () => now,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("wiki", `b${i}`), signal);
      now += 10_000;
      queue.observe(codex, callLatency(500));
      bg.release(done);
    }
    const first = await queue.acquire(codex, call("wiki", "p1"), signal);
    const second = track(queue.acquire(codex, call("wiki", "p2"), signal));
    await flush();
    now += 10_000;
    queue.observe(codex, callLatency(500));
    first.release(done);
    queue.observe(codex, callLatency(500));
    second.value!.release(done);
    await flush();

    const again = await queue.acquire(codex, run("c"), signal);
    const alongside = track(queue.acquire(codex, run("d"), signal));
    await flush();
    expect(alongside.value).toBeDefined();
    again.release(done);
    alongside.value!.release(done);

    range = { initial: 1, max: 8 };
    await queue.acquire(codex, run("e"), signal);
    const reset = track(queue.acquire(codex, run("f"), signal));
    await flush();
    expect(reset.value).toBeUndefined();
  });

  it("refreshes waiters when refreshEndpoint raises endpoint concurrency and skips background probing when fixed at 1", async () => {
    const minutes = (n: number) => vi.advanceTimersByTime(n * 60_000);
    const seconds = (n: number) => vi.advanceTimersByTime(n * 1_000);
    const pi: ModelEndpoint = { computerId: "runner-local", runtimeType: "pi" };
    let range = { initial: 1, max: 1 };
    const queue = new ModelQueue(
      () => range,
      () => Date.now(),
    );

    // Fast background calls with fixed range { initial: 1, max: 1 } never probe above 1.
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(pi, call("wiki", `b${i}`), signal);
      seconds(10);
      queue.observe(pi, callLatency(200));
      bg.release(done);
    }

    const first = await queue.acquire(pi, call("wiki", "w1"), signal);
    const second = track(queue.acquire(pi, run("r2"), signal));
    await flush();
    expect(second.value).toBeUndefined();

    // Even after waiting longer than probe idle time, probing remains disabled when max is 1.
    minutes(1);
    expect(second.value).toBeUndefined();

    // Once probed concurrency rises to 2 and refreshEndpoint fires, interactive waiter is admitted at once.
    range = { initial: 2, max: 8 };
    queue.refreshEndpoint(pi);
    await flush();
    expect(second.value).toBeDefined();
    first.release(done);
    second.value!.release(done);
  });

  it("grows adaptively above probed concurrency 2 and preserves learned limit while another model loads", async () => {
    const seconds = (n: number) => vi.advanceTimersByTime(n * 1_000);
    const pi: ModelEndpoint = { computerId: "runner-local", runtimeType: "pi" };
    const piModelA = "localmodels-library/qwen3/Qwen3-4B";
    const piModelB = "localmodels-library/qwen3/Qwen3-8B";
    let snapshot = localModelsSnapshot([
      baseModel({ pi_model: piModelA, state: "loaded", concurrency: 2 }),
      baseModel({
        id: "qwen3-8b:Q4_K_M",
        pi_model: piModelB,
        state: "idle",
      }),
    ]);
    const queue = new ModelQueue(
      () =>
        endpointConcurrency(
          [
            { id: piModelA, link: "api", concurrency: 2 },
            { id: piModelB, link: "api" },
          ],
          snapshot,
        ),
      () => Date.now(),
    );

    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(pi, call("wiki", `b${i}`), signal);
      seconds(10);
      queue.observe(pi, callLatency(500));
      bg.release(done);
    }

    // Probe 3 starts immediately from initial=2 and promotes confirmed limit to 3.
    const p1 = await queue.acquire(pi, call("wiki", "p1"), signal);
    const p2 = track(queue.acquire(pi, call("wiki", "p2"), signal));
    const p3 = track(queue.acquire(pi, call("wiki", "p3"), signal));
    await flush();
    expect(p2.value).toBeDefined();
    expect(p3.value).toBeDefined();
    seconds(10);
    queue.observe(pi, callLatency(520));
    p1.release(done);
    queue.observe(pi, callLatency(520));
    p2.value!.release(done);
    queue.observe(pi, callLatency(520));
    p3.value!.release(done);
    await flush();

    // Loading a second model does not change the range or reset learned concurrency 3.
    snapshot = localModelsSnapshot([
      baseModel({ pi_model: piModelA, state: "loaded", concurrency: 2 }),
      baseModel({
        id: "qwen3-8b:Q4_K_M",
        pi_model: piModelB,
        state: "loading",
        concurrency_probing: true,
      }),
    ]);
    queue.refreshEndpoint(pi);

    const r1 = await queue.acquire(pi, run("r1"), signal);
    const r2 = track(queue.acquire(pi, run("r2"), signal));
    const r3 = track(queue.acquire(pi, run("r3"), signal));
    await flush();
    expect(r2.value).toBeDefined();
    expect(r3.value).toBeDefined();
    r1.release(done);
    r2.value!.release(done);
    r3.value!.release(done);
  });

  it("reports queue-ahead positions to waiting acquires without notifying immediate admissions", async () => {
    const queue = new ModelQueue(() => fixed(1));
    const immediateCounts: number[] = [];
    const first = await queue.acquire(codex, run("r1"), signal, (ahead) =>
      immediateCounts.push(ahead),
    );
    expect(immediateCounts).toEqual([]);

    const secondCounts: number[] = [];
    const thirdCounts: number[] = [];
    const thirdAc = new AbortController();
    const second = track(
      queue.acquire(codex, run("r2"), signal, (ahead) =>
        secondCounts.push(ahead),
      ),
    );
    const third = track(
      queue.acquire(codex, call("wiki", "w1"), thirdAc.signal, (ahead) =>
        thirdCounts.push(ahead),
      ),
    );
    await flush();
    expect(secondCounts).toEqual([1]);
    expect(thirdCounts).toEqual([2]);

    first.release(done);
    await flush();
    expect(second.value).toBeDefined();
    expect(secondCounts).toEqual([1, 0]);
    expect(thirdCounts).toEqual([2, 1]);

    thirdAc.abort();
    await flush();
    expect(third.error).toBeDefined();
    second.value!.release(done);
  });

  it("never false-promotes a two-slot local model past two when fast slots finish before a queued third background call", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 8 }),
      () => now,
    );
    const sample = (latencyMs: number, workTokens: number) => ({
      type: "latency" as const,
      source: "call" as const,
      latencyMs,
      endedMsAgo: 0,
      workTokens,
    });

    // Establish lone-unit baseline of 1,000 ms per 1k tokens.
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(
        codex,
        call("memory", `base-${i}`),
        signal,
      );
      now += 10_000;
      queue.observe(codex, sample(10_000, 10_000));
      bg.release(done);
    }

    // Two real slots pass the concurrency-2 probe cleanly.
    const p1 = await queue.acquire(codex, call("memory", "p1"), signal);
    const p2 = track(queue.acquire(codex, call("wiki", "p2"), signal));
    await flush();
    expect(p2.value).toBeDefined();
    now += 10_000;
    queue.observe(codex, sample(10_500, 10_000));
    p1.release(done);
    queue.observe(codex, sample(10_500, 10_000));
    p2.value!.release(done);
    await flush();

    // Confirmed limit is 2. A burst of four background Memory/Wiki calls starts
    // probing 3 on the two-slot server: m1 and m2 take the two real slots (10s),
    // while w1 queues behind them (waits 10s, then runs 18s alone = 28s = 1.56x).
    const m1 = await queue.acquire(codex, call("memory", "m1"), signal);
    const m2 = track(queue.acquire(codex, call("memory", "m2"), signal));
    const w1 = track(queue.acquire(codex, call("wiki", "w1"), signal));
    const w2 = track(queue.acquire(codex, call("wiki", "w2"), signal));
    await flush();
    expect(m2.value).toBeDefined();
    expect(w1.value).toBeDefined();
    expect(w2.value).toBeUndefined();

    // Fast slots finish at t=10s. The fourth queued call must NOT refill the
    // probe wave before w1 settles, so fast slots cannot promote past w1.
    now += 10_000;
    queue.observe(codex, sample(10_000, 10_000));
    m1.release(done);
    queue.observe(codex, sample(10_000, 10_000));
    m2.value!.release(done);
    await flush();
    expect(w2.value).toBeUndefined();

    // w1 finishes at t=28s after queueing 10s behind m1/m2 (1.56x, exceeding
    // marginal gain over 2-way prevBase = 1050 ms/1k). Probe 3 must fail fast
    // and record ceiling 3 instead of promoting to 3 or re-probing immediately.
    now += 18_000;
    queue.observe(codex, sample(28_000, 18_000));
    w1.value!.release(done);
    await flush();
    expect(w2.value).toBeDefined();

    // Ceiling 3 is recorded: a fresh burst of 3 background calls must NOT
    // immediately re-probe 3 (only softLimit(2) = 1 runs).
    const retryA = track(queue.acquire(codex, call("wiki", "retry-a"), signal));
    const retryB = track(queue.acquire(codex, call("wiki", "retry-b"), signal));
    await flush();
    expect(retryA.value).toBeUndefined();
    expect(retryB.value).toBeUndefined();

    // Confirmed limit remains 2: only one background call runs in steady state,
    // leaving the second slot free for an interactive Room Run with zero wait.
    const chat = track(queue.acquire(codex, run("room-chat"), signal));
    await flush();
    expect(chat.value).toBeDefined();

    w2.value!.release(done);
    chat.value!.release(done);
    await flush();
    expect(retryA.value).toBeDefined();
    expect(retryB.value).toBeUndefined();
    retryA.value!.release(done);
    await flush();
    expect(retryB.value).toBeDefined();
    retryB.value!.release(done);
  });

  it("fast-fails a 2-slot FIFO server probing 3 on equal-length calls and records ceiling 3 without looping", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 8 }),
      () => now,
    );
    const sample = (latencyMs: number, workTokens: number) => ({
      type: "latency" as const,
      source: "call" as const,
      latencyMs,
      endedMsAgo: 0,
      workTokens,
    });

    // Establish lone baseline of 1,000 ms/1k.
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("wiki", `b${i}`), signal);
      now += 10_000;
      queue.observe(codex, sample(10_000, 10_000));
      bg.release(done);
    }

    // Promote 1 -> 2 cleanly (1.0x).
    const p1 = await queue.acquire(codex, call("wiki", "p1"), signal);
    const p2 = track(queue.acquire(codex, call("wiki", "p2"), signal));
    await flush();
    expect(p2.value).toBeDefined();
    now += 10_000;
    queue.observe(codex, sample(10_000, 10_000));
    p1.release(done);
    queue.observe(codex, sample(10_000, 10_000));
    p2.value!.release(done);
    await flush();

    // Probe 3 with 3 equal-length 10k-token calls on a 2-slot FIFO server:
    // slots 1 & 2 finish at t=10s (1.0x), queued call 3 finishes at t=20s (2.0x).
    const q1 = await queue.acquire(codex, call("wiki", "q1"), signal);
    const q2 = track(queue.acquire(codex, call("wiki", "q2"), signal));
    const q3 = track(queue.acquire(codex, call("wiki", "q3"), signal));
    await flush();
    expect(q2.value).toBeDefined();
    expect(q3.value).toBeDefined();

    now += 10_000;
    queue.observe(codex, sample(10_000, 10_000));
    q1.release(done);
    queue.observe(codex, sample(10_000, 10_000));
    q2.value!.release(done);
    now += 10_000;
    queue.observe(codex, sample(20_000, 10_000));
    q3.value!.release(done);
    await flush();

    // Ceiling 3 must block immediate re-probing (no infinite probe restart loop).
    const n1 = await queue.acquire(codex, call("wiki", "n1"), signal);
    const n2 = track(queue.acquire(codex, call("wiki", "n2"), signal));
    const n3 = track(queue.acquire(codex, call("wiki", "n3"), signal));
    await flush();
    expect(n2.value).toBeUndefined();
    expect(n3.value).toBeUndefined();
    n1.release(done);
    await flush();
    expect(n2.value).toBeDefined();
    expect(n3.value).toBeUndefined();
    n2.value!.release(done);
    await flush();
    expect(n3.value).toBeDefined();
    n3.value!.release(done);
  });

  it("fast-fails a 4-slot server probing 5 and records ceiling 5 to prevent runaway promotion", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 4, max: 8 }),
      () => now,
    );
    const sample = (latencyMs: number, workTokens: number) => ({
      type: "latency" as const,
      source: "call" as const,
      latencyMs,
      endedMsAgo: 0,
      workTokens,
    });

    // Establish lone baseline of 500 ms/1k.
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("wiki", `b${i}`), signal);
      now += 10_000;
      queue.observe(codex, sample(5_000, 10_000));
      bg.release(done);
    }

    // Record a full steady WINDOW (4 samples) of 4-way call latency at 2.0x
    // baseline (1,000 ms/1k) using 2 waves of (2 background calls + 2 runs)
    // so mean = 4 with no probe started and limitRatios.get(4) = 2.0 is calibrated.
    for (let wave = 0; wave < 2; wave++) {
      const s1 = await queue.acquire(codex, call("wiki", `s${wave}-1`), signal);
      const s2 = await queue.acquire(codex, call("wiki", `s${wave}-2`), signal);
      const r1 = await queue.acquire(codex, run(`r${wave}-1`), signal);
      const r2 = await queue.acquire(codex, run(`r${wave}-2`), signal);
      now += 10_000;
      queue.observe(codex, sample(10_000, 10_000));
      s1.release(done);
      queue.observe(codex, sample(10_000, 10_000));
      s2.release(done);
      r1.release(done);
      r2.release(done);
      await flush();
    }

    // Background burst of 5 triggers probe 5: 4 slots finish at 2.0x (1,000 ms/1k),
    // queued 5th finishes at 2.8x (1,400 ms/1k > marginal cap 1,116 ms/1k).
    const w1 = await queue.acquire(codex, call("wiki", "w1"), signal);
    const w2 = track(queue.acquire(codex, call("wiki", "w2"), signal));
    const w3 = track(queue.acquire(codex, call("wiki", "w3"), signal));
    const w4 = track(queue.acquire(codex, call("wiki", "w4"), signal));
    const w5 = track(queue.acquire(codex, call("wiki", "w5"), signal));
    await flush();
    expect(w2.value).toBeDefined();
    expect(w3.value).toBeDefined();
    expect(w4.value).toBeDefined();
    expect(w5.value).toBeDefined();

    now += 10_000;
    queue.observe(codex, sample(10_000, 10_000));
    w1.release(done);
    queue.observe(codex, sample(10_000, 10_000));
    w2.value!.release(done);
    queue.observe(codex, sample(10_000, 10_000));
    w3.value!.release(done);
    queue.observe(codex, sample(10_000, 10_000));
    w4.value!.release(done);
    now += 4_000;
    queue.observe(codex, sample(14_000, 10_000));
    w5.value!.release(done);
    await flush();

    // Ceiling 5 must block immediate re-probing: at confirmed limit 4, softLimit(4) = 3
    // background calls start while calls 4 and 5 stay queued.
    const next = [
      track(queue.acquire(codex, call("wiki", "n1"), signal)),
      track(queue.acquire(codex, call("wiki", "n2"), signal)),
      track(queue.acquire(codex, call("wiki", "n3"), signal)),
      track(queue.acquire(codex, call("wiki", "n4"), signal)),
      track(queue.acquire(codex, call("wiki", "n5"), signal)),
    ];
    await flush();
    expect(next.slice(0, 3).every(({ value }) => value)).toBe(true);
    expect(next[3]!.value).toBeUndefined();
    expect(next[4]!.value).toBeUndefined();
    for (const item of next.slice(0, 3)) item.value!.release(done);
    await flush();
    expect(next[3]!.value).toBeDefined();
    expect(next[4]!.value).toBeDefined();
    next[3]!.value!.release(done);
    next[4]!.value!.release(done);
  });

  it("grows a real 4-slot batched server smoothly 1 -> 2 -> 3 -> 4 and stays stable at 2.3x steady state", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 8 }),
      () => now,
    );
    // Establish lone baseline of 500 ms/1k.
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("wiki", `b${i}`), signal);
      now += 10_000;
      queue.observe(codex, callLatency(500));
      bg.release(done);
    }

    // Step 1 -> 2 at 1.40x (700 ms/1k, aggregate gain 1.43x).
    const a1 = await queue.acquire(codex, call("wiki", "a1"), signal);
    const a2 = track(queue.acquire(codex, call("wiki", "a2"), signal));
    await flush();
    expect(a2.value).toBeDefined();
    now += 10_000;
    queue.observe(codex, callLatency(700));
    a1.release(done);
    queue.observe(codex, callLatency(700));
    a2.value!.release(done);
    await flush();

    // Step 2 -> 3 at 1.80x (900 ms/1k, marginal gain 1.17x over 2-way).
    const b1 = await queue.acquire(codex, call("wiki", "b1"), signal);
    const b2 = track(queue.acquire(codex, call("wiki", "b2"), signal));
    const b3 = track(queue.acquire(codex, call("wiki", "b3"), signal));
    await flush();
    expect(b2.value).toBeDefined();
    expect(b3.value).toBeDefined();
    now += 10_000;
    queue.observe(codex, callLatency(900));
    b1.release(done);
    queue.observe(codex, callLatency(900));
    b2.value!.release(done);
    queue.observe(codex, callLatency(900));
    b3.value!.release(done);
    await flush();

    // Step 3 -> 4 at 2.10x (1,050 ms/1k, marginal gain 1.14x over 3-way).
    const c1 = await queue.acquire(codex, call("wiki", "c1"), signal);
    const c2 = track(queue.acquire(codex, call("wiki", "c2"), signal));
    const c3 = track(queue.acquire(codex, call("wiki", "c3"), signal));
    const c4 = track(queue.acquire(codex, call("wiki", "c4"), signal));
    await flush();
    expect(c2.value).toBeDefined();
    expect(c3.value).toBeDefined();
    expect(c4.value).toBeDefined();
    now += 10_000;
    queue.observe(codex, callLatency(1_050));
    c1.release(done);
    queue.observe(codex, callLatency(1_050));
    c2.value!.release(done);
    queue.observe(codex, callLatency(1_050));
    c3.value!.release(done);
    queue.observe(codex, callLatency(1_050));
    c4.value!.release(done);
    await flush();

    // Confirmed limit is now 4: establish run baseline (500 ms/1k) and verify
    // 4 concurrent interactive Runs stay stable at 2.3x (1,150 ms/1k < 3.1x).
    const r1 = await queue.acquire(codex, run("r1"), signal);
    for (let i = 0; i < 3; i++) {
      now += 10_000;
      queue.observe(codex, latency(500));
    }
    const r2 = await queue.acquire(codex, run("r2"), signal);
    const r3 = await queue.acquire(codex, run("r3"), signal);
    const r4 = await queue.acquire(codex, run("r4"), signal);
    for (let i = 0; i < 4; i++) {
      now += 10_000;
      queue.observe(codex, latency(1_150));
    }
    r4.release(done);
    const r5 = track(queue.acquire(codex, run("r5"), signal));
    await flush();
    expect(r5.value).toBeDefined();
    r1.release(done);
    r2.release(done);
    r3.release(done);
    r5.value!.release(done);
  });

  it("tracks dimensionless limit ratios across upward and downward baseline drift", async () => {
    // 1. Upward drift (500 -> 1000 ms/1k) after 1 -> 2 promotion must NOT block
    // a genuine 3-slot server running at 1.0x of the new baseline (1000 ms/1k).
    let nowUp = 0;
    const driftUp = new ModelQueue(
      () => ({ initial: 1, max: 8 }),
      () => nowUp,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await driftUp.acquire(codex, call("wiki", `u-b${i}`), signal);
      nowUp += 10_000;
      driftUp.observe(codex, callLatency(500));
      bg.release(done);
    }
    const u1 = await driftUp.acquire(codex, call("wiki", "u-p1"), signal);
    const u2 = track(driftUp.acquire(codex, call("wiki", "u-p2"), signal));
    await flush();
    nowUp += 10_000;
    driftUp.observe(codex, callLatency(500));
    u1.release(done);
    driftUp.observe(codex, callLatency(500));
    u2.value!.release(done);
    await flush();

    // Baseline drifts up to 1,000 ms/1k (6 lone calls shift median over the 3 old 500s).
    for (let i = 0; i < 6; i++) {
      const bg = await driftUp.acquire(
        codex,
        call("wiki", `u-slow-${i}`),
        signal,
      );
      nowUp += 10_000;
      driftUp.observe(codex, callLatency(1_000));
      bg.release(done);
    }
    const q1 = await driftUp.acquire(codex, call("wiki", "u-q1"), signal);
    const q2 = track(driftUp.acquire(codex, call("wiki", "u-q2"), signal));
    const q3 = track(driftUp.acquire(codex, call("wiki", "u-q3"), signal));
    await flush();
    expect(q2.value).toBeDefined();
    expect(q3.value).toBeDefined();
    nowUp += 10_000;
    driftUp.observe(codex, callLatency(1_000));
    q1.release(done);
    driftUp.observe(codex, callLatency(1_000));
    q2.value!.release(done);
    driftUp.observe(codex, callLatency(1_000));
    q3.value!.release(done);
    await flush();

    const r1 = await driftUp.acquire(codex, run("r1"), signal);
    const r2 = track(driftUp.acquire(codex, run("r2"), signal));
    const r3 = track(driftUp.acquire(codex, run("r3"), signal));
    await flush();
    expect(r2.value).toBeDefined();
    expect(r3.value).toBeDefined();
    r1.release(done);
    r2.value!.release(done);
    r3.value!.release(done);

    // 2. Downward drift (1000 -> 500 ms/1k) after 1 -> 2 promotion must STILL
    // fast-fail a 2-slot FIFO server probing 3 at 2.0x new baseline (1000 ms/1k)
    // and record ceiling 3 (no probe loop).
    let nowDown = 0;
    const driftDown = new ModelQueue(
      () => ({ initial: 1, max: 8 }),
      () => nowDown,
    );
    const sample = (latencyMs: number, workTokens: number) => ({
      type: "latency" as const,
      source: "call" as const,
      latencyMs,
      endedMsAgo: 0,
      workTokens,
    });
    for (let i = 0; i < 3; i++) {
      const bg = await driftDown.acquire(
        codex,
        call("wiki", `d-b${i}`),
        signal,
      );
      nowDown += 10_000;
      driftDown.observe(codex, sample(10_000, 10_000));
      bg.release(done);
    }
    const d1 = await driftDown.acquire(codex, call("wiki", "d-p1"), signal);
    const d2 = track(driftDown.acquire(codex, call("wiki", "d-p2"), signal));
    await flush();
    nowDown += 10_000;
    driftDown.observe(codex, sample(10_000, 10_000));
    d1.release(done);
    driftDown.observe(codex, sample(10_000, 10_000));
    d2.value!.release(done);
    await flush();

    // Baseline drifts down to 500 ms/1k (6 lone calls shift median over the 3 old 1000s).
    for (let i = 0; i < 6; i++) {
      const bg = await driftDown.acquire(
        codex,
        call("wiki", `d-fast-${i}`),
        signal,
      );
      nowDown += 5_000;
      driftDown.observe(codex, sample(5_000, 10_000));
      bg.release(done);
    }
    const f1 = await driftDown.acquire(codex, call("wiki", "d-f1"), signal);
    const f2 = track(driftDown.acquire(codex, call("wiki", "d-f2"), signal));
    const f3 = track(driftDown.acquire(codex, call("wiki", "d-f3"), signal));
    await flush();
    expect(f2.value).toBeDefined();
    expect(f3.value).toBeDefined();
    nowDown += 5_000;
    driftDown.observe(codex, sample(5_000, 10_000));
    f1.release(done);
    driftDown.observe(codex, sample(5_000, 10_000));
    f2.value!.release(done);
    nowDown += 5_000;
    driftDown.observe(codex, sample(10_000, 10_000));
    f3.value!.release(done);
    await flush();

    // Ceiling 3 must block immediate re-probing (only softLimit(2) = 1 starts).
    const n1 = await driftDown.acquire(codex, call("wiki", "d-n1"), signal);
    const n2 = track(driftDown.acquire(codex, call("wiki", "d-n2"), signal));
    const n3 = track(driftDown.acquire(codex, call("wiki", "d-n3"), signal));
    await flush();
    expect(n2.value).toBeUndefined();
    expect(n3.value).toBeUndefined();
    n1.release(done);
    await flush();
    n2.value!.release(done);
    await flush();
    n3.value!.release(done);
  });

  it("ignores a single steady-state slow glitch sample when calibrating limit ratios and guards zero-latency overlap", async () => {
    // 1. After promoting 1 -> 2 at 1.0x, a single 1.8x steady-state glitch
    // (window.length === 1 < WINDOW) must NOT poison limitRatios[2] or prevent
    // a subsequent 2-slot FIFO probe of 3 (at 2.0x) from recording ceiling 3.
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 8 }),
      () => now,
    );
    const sample = (latencyMs: number, workTokens: number) => ({
      type: "latency" as const,
      source: "call" as const,
      latencyMs,
      endedMsAgo: 0,
      workTokens,
    });
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("wiki", `b${i}`), signal);
      now += 5_000;
      queue.observe(codex, sample(5_000, 10_000));
      bg.release(done);
    }
    const p1 = await queue.acquire(codex, call("wiki", "p1"), signal);
    const p2 = track(queue.acquire(codex, call("wiki", "p2"), signal));
    await flush();
    now += 5_000;
    queue.observe(codex, sample(5_000, 10_000));
    p1.release(done);
    queue.observe(codex, sample(5_000, 10_000));
    p2.value!.release(done);
    await flush();

    // One steady-state glitch sample at concurrency 2 (1.8x = 900 ms/1k).
    const glitchCall = await queue.acquire(codex, call("wiki", "g1"), signal);
    const glitchRun = await queue.acquire(codex, run("g-run"), signal);
    now += 9_000;
    queue.observe(codex, sample(9_000, 10_000));
    glitchCall.release(done);
    glitchRun.release(done);
    await flush();

    // 2-slot FIFO probe of 3 (2.0x = 1000 ms/1k) must still fail fast and set ceiling 3.
    const q1 = await queue.acquire(codex, call("wiki", "q1"), signal);
    const q2 = track(queue.acquire(codex, call("wiki", "q2"), signal));
    const q3 = track(queue.acquire(codex, call("wiki", "q3"), signal));
    await flush();
    expect(q2.value).toBeDefined();
    expect(q3.value).toBeDefined();
    now += 5_000;
    queue.observe(codex, sample(5_000, 10_000));
    q1.release(done);
    queue.observe(codex, sample(5_000, 10_000));
    q2.value!.release(done);
    now += 5_000;
    queue.observe(codex, sample(10_000, 10_000));
    q3.value!.release(done);
    await flush();

    const c1 = await queue.acquire(codex, call("wiki", "c1"), signal);
    const c2 = track(queue.acquire(codex, call("wiki", "c2"), signal));
    const c3 = track(queue.acquire(codex, call("wiki", "c3"), signal));
    await flush();
    expect(c2.value).toBeUndefined();
    expect(c3.value).toBeUndefined();
    c1.release(done);
    await flush();
    c2.value!.release(done);
    await flush();
    c3.value!.release(done);

    // 2. Zero-latency synthetic samples (baseline = 0) must NOT produce NaN and
    // bypass requiredOverlap on low-overlap probe samples.
    const limit = new AdaptiveLimit({ initial: 1, max: 4 });
    const zeroCall = {
      type: "latency" as const,
      source: "call" as const,
      latencyMs: 0,
      endedMsAgo: 0,
      workTokens: 1_000,
    };
    for (let i = 0; i < 3; i++) {
      limit.observe(zeroCall, {
        concurrency: { mean: 1, peak: 1 },
        saturated: false,
        now: i * 1_000,
      });
    }
    expect(limit.startProbe()).toBe(2);
    for (let i = 0; i < 2; i++) {
      const obs = limit.observe(zeroCall, {
        concurrency: { mean: 1.1, peak: 2, targetOverlap: 0.1 },
        saturated: true,
        now: 10_000 + i * 1_000,
      });
      expect(obs.change).toBeUndefined();
      expect(obs.probeFailure).toBeUndefined();
    }
    expect(limit.value).toBe(1);
  });

  it("fails a concurrency-3 probe when one of three colliding calls slows past 2.2x instead of hiding it behind the median", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 8 }),
      () => now,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("memory", `b${i}`), signal);
      now += 10_000;
      queue.observe(codex, callLatency(500));
      bg.release(done);
    }

    // Promote confirmed limit to 2.
    const p1 = await queue.acquire(codex, call("memory", "p1"), signal);
    const p2 = track(queue.acquire(codex, call("memory", "p2"), signal));
    await flush();
    now += 10_000;
    queue.observe(codex, callLatency(500));
    p1.release(done);
    queue.observe(codex, callLatency(500));
    p2.value!.release(done);
    await flush();

    // Probe 3: two calls finish fast (1.0x), third slows to 2.3x (above raiseAtMost(3) = 2.2x, below lowerAbove(3) = 2.4x).
    const q1 = await queue.acquire(codex, call("wiki", "q1"), signal);
    const q2 = track(queue.acquire(codex, call("wiki", "q2"), signal));
    const q3 = track(queue.acquire(codex, call("wiki", "q3"), signal));
    await flush();
    expect(q2.value).toBeDefined();
    expect(q3.value).toBeDefined();
    now += 10_000;
    queue.observe(codex, callLatency(500));
    q1.release(done);
    queue.observe(codex, callLatency(500));
    q2.value!.release(done);
    queue.observe(codex, callLatency(1_150));
    q3.value!.release(done);
    await flush();

    // Confirmed limit must stay at 2: two background calls serialize and leave
    // the second slot free for interactive work.
    const bg1 = await queue.acquire(codex, call("memory", "s1"), signal);
    const bg2 = track(queue.acquire(codex, call("wiki", "s2"), signal));
    const chat = track(queue.acquire(codex, run("chat"), signal));
    await flush();
    expect(bg2.value).toBeUndefined();
    expect(chat.value).toBeDefined();
    bg1.release(done);
    chat.value!.release(done);
    await flush();
    expect(bg2.value).toBeDefined();
    bg2.value!.release(done);
  });

  it("aborts an inconclusive probe wave cleanly when its last call completes without a valid concurrent sample", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 8 }),
      () => now,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(codex, call("memory", `b${i}`), signal);
      now += 10_000;
      queue.observe(codex, callLatency(500));
      bg.release(done);
    }

    // Promote to 2.
    const p1 = await queue.acquire(codex, call("memory", "p1"), signal);
    const p2 = track(queue.acquire(codex, call("memory", "p2"), signal));
    await flush();
    now += 10_000;
    queue.observe(codex, callLatency(500));
    p1.release(done);
    queue.observe(codex, callLatency(500));
    p2.value!.release(done);
    await flush();

    // Start probe 3: first two finish fast, third fails without reporting usage.
    const q1 = await queue.acquire(codex, call("wiki", "q1"), signal);
    const q2 = track(queue.acquire(codex, call("wiki", "q2"), signal));
    const q3 = track(queue.acquire(codex, call("wiki", "q3"), signal));
    await flush();
    now += 10_000;
    queue.observe(codex, callLatency(500));
    q1.release(done);
    queue.observe(codex, callLatency(500));
    q2.value!.release(done);
    q3.value!.release({ outcome: "failed" });
    await flush();

    // Confirmed limit stays 2 (did not promote on two samples).
    const bg1 = await queue.acquire(codex, call("memory", "after1"), signal);
    const bg2 = track(queue.acquire(codex, call("wiki", "after2"), signal));
    await flush();
    expect(bg2.value).toBeUndefined();
    bg1.release(done);
    await flush();
    expect(bg2.value).toBeDefined();
    bg2.value!.release(done);
  });

  it("promotes a fixed probe wave with uneven call lengths when every colliding call stays at baseline speed", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 4 }),
      () => now,
    );
    const sample = (latencyMs: number, workTokens: number) => ({
      type: "latency" as const,
      source: "call" as const,
      latencyMs,
      endedMsAgo: 0,
      workTokens,
    });

    // Establish lone-unit baseline of 1,000 ms per 1k tokens.
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(
        codex,
        call("memory", `base-${i}`),
        signal,
      );
      now += 10_000;
      queue.observe(codex, sample(10_000, 10_000));
      bg.release(done);
    }

    // Fixed wave of two uneven calls starts together while a third queues.
    const p1 = await queue.acquire(codex, call("memory", "p1"), signal);
    const p2 = track(queue.acquire(codex, call("wiki", "p2"), signal));
    const p3 = track(queue.acquire(codex, call("wiki", "p3"), signal));
    await flush();
    expect(p2.value).toBeDefined();
    expect(p3.value).toBeUndefined();

    // p1 finishes at 10s (1.0x); p3 does not refill the fixed wave.
    now += 10_000;
    queue.observe(codex, sample(10_000, 10_000));
    p1.release(done);
    await flush();
    expect(p3.value).toBeUndefined();

    // p2 drains alone for 11s and finishes at 21s at 1.0x (mean 1.48 < 1.5,
    // overlap 47.6% >= minProbeOverlapFraction(2) = 45.5%, peak 2). Even though
    // mean concurrency dropped below 1.5, the wave collided cleanly at 2 and
    // must promote the confirmed limit to 2.
    now += 11_000;
    queue.observe(codex, sample(21_000, 21_000));
    p2.value!.release(done);
    await flush();
    expect(p3.value).toBeDefined();

    // Confirmed limit is now 2: chat runs immediately alongside p3 while a
    // second background call waits for the soft limit of 1.
    const bgExtra = track(
      queue.acquire(codex, call("memory", "extra"), signal),
    );
    const chat = track(queue.acquire(codex, run("chat"), signal));
    await flush();
    expect(bgExtra.value).toBeUndefined();
    expect(chat.value).toBeDefined();
    p3.value!.release(done);
    chat.value!.release(done);
    await flush();
    expect(bgExtra.value).toBeDefined();
    bgExtra.value!.release(done);
  });

  it("fails a fixed probe wave with uneven call lengths when the longer tail call slows past 1.6x", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 4 }),
      () => now,
    );
    const sample = (latencyMs: number, workTokens: number) => ({
      type: "latency" as const,
      source: "call" as const,
      latencyMs,
      endedMsAgo: 0,
      workTokens,
    });

    // Establish lone-unit baseline of 1,000 ms per 1k tokens.
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(
        codex,
        call("memory", `base-${i}`),
        signal,
      );
      now += 10_000;
      queue.observe(codex, sample(10_000, 10_000));
      bg.release(done);
    }

    // Two uneven calls collide on a single-slot server while a third waits.
    const p1 = await queue.acquire(codex, call("memory", "p1"), signal);
    const p2 = track(queue.acquire(codex, call("wiki", "p2"), signal));
    const p3 = track(queue.acquire(codex, call("wiki", "p3"), signal));
    await flush();
    expect(p2.value).toBeDefined();
    expect(p3.value).toBeUndefined();

    // p1 finishes at 10s (1.0x).
    now += 10_000;
    queue.observe(codex, sample(10_000, 10_000));
    p1.release(done);
    await flush();
    expect(p3.value).toBeUndefined();

    // p2 waited 10s behind p1, then ran 15s alone (25s for 15k tokens = 1.67x,
    // mean 1.40, peak 2): probe fails and records ceiling 2.
    now += 15_000;
    queue.observe(codex, sample(25_000, 15_000));
    p2.value!.release(done);
    await flush();
    expect(p3.value).toBeDefined();

    // Ceiling 2 is recorded: a second queued background call does not re-probe,
    // and confirmed limit remains 1 (two chats serialize).
    const p4 = track(queue.acquire(codex, call("memory", "p4"), signal));
    await flush();
    expect(p4.value).toBeUndefined();
    p3.value!.release(done);
    await flush();
    expect(p4.value).toBeDefined();
    p4.value!.release(done);
    await flush();

    const c1 = await queue.acquire(codex, run("c1"), signal);
    const c2 = track(queue.acquire(codex, run("c2"), signal));
    await flush();
    expect(c2.value).toBeUndefined();
    c1.release(done);
  });

  it("stays conservative and backs off when a noisy API endpoint exceeds 1.6x during a probe wave", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 1, max: 8 }),
      () => now,
    );
    const sample = (latencyMs: number) => ({
      type: "latency" as const,
      source: "call" as const,
      latencyMs,
      endedMsAgo: 0,
      workTokens: 1_000,
    });

    // Noisy lone baseline [800, 1000, 1250] ms/1k -> median 1000 ms/1k.
    for (const [idx, latencyMs] of [800, 1_000, 1_250].entries()) {
      const lease = await queue.acquire(codex, call("wiki", `b${idx}`), signal);
      now += latencyMs;
      queue.observe(codex, sample(latencyMs));
      lease.release(done);
      await flush();
    }

    // Probe wave at P=2: one call finishes at 1650 ms/1k (1.65x median), which
    // intentionally fails the probe and records a ceiling with 5-minute backoff.
    const p1 = await queue.acquire(codex, call("wiki", "p1"), signal);
    const p2 = track(queue.acquire(codex, call("wiki", "p2"), signal));
    await flush();
    expect(p2.value).toBeDefined();

    now += 1_000;
    queue.observe(codex, sample(1_000));
    p1.release(done);
    await flush();

    now += 650;
    queue.observe(codex, sample(1_650));
    p2.value!.release(done);
    await flush();

    // Limit stays at 1 and does not immediately re-probe while backed off.
    const c1 = await queue.acquire(codex, call("wiki", "c1"), signal);
    const c2 = track(queue.acquire(codex, call("wiki", "c2"), signal));
    await flush();
    expect(c2.value).toBeUndefined();
    c1.release(done);
    await flush();
    c2.value!.release(done);
    await flush();

    // After the 5-minute ceiling retry wait, a clean wave promotes to 2.
    now += 5 * 60_000;
    const r1 = await queue.acquire(codex, call("wiki", "r1"), signal);
    const r2 = track(queue.acquire(codex, call("wiki", "r2"), signal));
    await flush();
    expect(r2.value).toBeDefined();
    now += 1_000;
    queue.observe(codex, sample(1_000));
    r1.release(done);
    now += 100;
    queue.observe(codex, sample(1_100));
    r2.value!.release(done);
    await flush();

    const g1 = await queue.acquire(codex, run("g1"), signal);
    const g2 = track(queue.acquire(codex, run("g2"), signal));
    await flush();
    expect(g2.value).toBeDefined();
    g1.release(done);
    g2.value!.release(done);
  });

  it("aborts a staggered probe wave with brief overlap instead of false-promoting a two-slot server", async () => {
    let now = 0;
    const queue = new ModelQueue(
      () => ({ initial: 2, max: 8 }),
      () => now,
    );
    const sample = (latencyMs: number, workTokens: number) => ({
      type: "latency" as const,
      source: "call" as const,
      latencyMs,
      endedMsAgo: 0,
      workTokens,
    });

    // Establish lone-unit baseline of 1,000 ms per 1k tokens.
    for (let i = 0; i < 3; i++) {
      const bg = await queue.acquire(
        codex,
        call("memory", `base-${i}`),
        signal,
      );
      now += 10_000;
      queue.observe(codex, sample(10_000, 10_000));
      bg.release(done);
    }

    // w1 (10k tokens, 10s) starts on slot 1 at t=0.
    const w1 = await queue.acquire(codex, call("wiki", "w1"), signal);
    now += 8_000;

    // At t=8s (only 2s left on w1), m1 and m2 arrive and sweep w1 into a P=3 wave.
    const m1 = track(queue.acquire(codex, call("memory", "m1"), signal));
    const m2 = track(queue.acquire(codex, call("memory", "m2"), signal));
    await flush();
    expect(m1.value).toBeDefined();
    expect(m2.value).toBeDefined();

    // w1 finishes at t=10s (1.00x, 20% overlap at concurrency 3).
    now += 2_000;
    queue.observe(codex, sample(10_000, 10_000));
    w1.release(done);
    await flush();

    // m1 runs on slot 2 for 10s (1.00x, 20% overlap at concurrency 3).
    now += 8_000;
    queue.observe(codex, sample(10_000, 10_000));
    m1.value!.release(done);
    await flush();

    // m2 queued 2s behind w1 then ran 10s on slot 1 (1.20x <= 1.3x, 16.7% overlap).
    // Brief overlap must abort inconclusively instead of promoting to 3.
    now += 2_000;
    queue.observe(codex, sample(12_000, 10_000));
    m2.value!.release(done);
    await flush();

    // Confirmed limit stays 2: only one steady-state background call runs,
    // leaving slot 2 free for an interactive Room Run.
    const bg1 = await queue.acquire(codex, call("wiki", "s1"), signal);
    const bg2 = track(queue.acquire(codex, call("wiki", "s2"), signal));
    const chat = track(queue.acquire(codex, run("room-chat"), signal));
    await flush();
    expect(bg2.value).toBeUndefined();
    expect(chat.value).toBeDefined();
    bg1.release(done);
    chat.value!.release(done);
    await flush();
    expect(bg2.value).toBeDefined();
    bg2.value!.release(done);
    await flush();

    // Because the brief wave aborted without setting a ceiling, a clean
    // full-overlap wave of 3 can still probe immediately (e.g. if 3 slots exist).
    const c1 = await queue.acquire(codex, call("wiki", "c1"), signal);
    const c2 = track(queue.acquire(codex, call("wiki", "c2"), signal));
    const c3 = track(queue.acquire(codex, call("wiki", "c3"), signal));
    await flush();
    expect(c2.value).toBeDefined();
    expect(c3.value).toBeDefined();
    c1.release(done);
    c2.value!.release(done);
    c3.value!.release(done);
  });

  it("aborts simultaneous short-plus-long probe waves instead of false-promoting single- and multi-slot servers", async () => {
    const sample = (latencyMs: number, workTokens: number) => ({
      type: "latency" as const,
      source: "call" as const,
      latencyMs,
      endedMsAgo: 0,
      workTokens,
    });

    // 1-slot server probing 2 with 3s + 20s simultaneous calls (queued call waits 3s -> 1.15x).
    let now1 = 0;
    const single = new ModelQueue(
      () => ({ initial: 1, max: 4 }),
      () => now1,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await single.acquire(codex, call("memory", `b1-${i}`), signal);
      now1 += 10_000;
      single.observe(codex, sample(10_000, 10_000));
      bg.release(done);
    }

    const s1 = await single.acquire(codex, call("memory", "short"), signal);
    const l1 = track(single.acquire(codex, call("wiki", "long"), signal));
    await flush();
    expect(l1.value).toBeDefined();

    now1 += 3_000;
    single.observe(codex, sample(3_000, 3_000));
    s1.release(done);
    await flush();

    now1 += 20_000;
    single.observe(codex, sample(23_000, 20_000));
    l1.value!.release(done);
    await flush();

    // Confirmed limit stays 1: two interactive Runs still serialize.
    const r1 = await single.acquire(codex, run("r1"), signal);
    const r2 = track(single.acquire(codex, run("r2"), signal));
    await flush();
    expect(r2.value).toBeUndefined();
    r1.release(done);
    await flush();
    expect(r2.value).toBeDefined();
    r2.value!.release(done);

    // 2-slot server probing 3 with 3s + 20s + 20s simultaneous calls (queued call waits 3s -> 1.15x).
    let now2 = 0;
    const dual = new ModelQueue(
      () => ({ initial: 2, max: 8 }),
      () => now2,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await dual.acquire(codex, call("memory", `b2-${i}`), signal);
      now2 += 10_000;
      dual.observe(codex, sample(10_000, 10_000));
      bg.release(done);
    }

    const dShort = await dual.acquire(codex, call("memory", "d-short"), signal);
    const dLong1 = track(dual.acquire(codex, call("wiki", "d-long-1"), signal));
    const dLong2 = track(dual.acquire(codex, call("wiki", "d-long-2"), signal));
    await flush();
    expect(dLong1.value).toBeDefined();
    expect(dLong2.value).toBeDefined();

    now2 += 3_000;
    dual.observe(codex, sample(3_000, 3_000));
    dShort.release(done);
    await flush();

    now2 += 17_000;
    dual.observe(codex, sample(20_000, 20_000));
    dLong1.value!.release(done);
    await flush();

    now2 += 3_000;
    dual.observe(codex, sample(23_000, 20_000));
    dLong2.value!.release(done);
    await flush();

    // Confirmed limit stays 2: steady-state soft limit holds at 1 while interactive takes slot 2.
    const bgA = await dual.acquire(codex, call("wiki", "after-1"), signal);
    const bgB = track(dual.acquire(codex, call("wiki", "after-2"), signal));
    const chat = track(dual.acquire(codex, run("chat"), signal));
    await flush();
    expect(bgB.value).toBeUndefined();
    expect(chat.value).toBeDefined();
    bgA.release(done);
    chat.value!.release(done);
    await flush();
    expect(bgB.value).toBeDefined();
    bgB.value!.release(done);
  });

  it("defers launching a new probe wave on observe({ deferDrain: true }) until the finishing lease releases", async () => {
    const sample = (latencyMs: number, workTokens: number) => ({
      type: "latency" as const,
      source: "call" as const,
      latencyMs,
      endedMsAgo: 0,
      workTokens,
    });

    // Scenario A: queued backlog across the 3rd baseline call and across 1 -> 2
    // promotion with exactly 2 waiters (must NOT start a phantom P=3 wave).
    let nowA = 0;
    const queueA = new ModelQueue(
      () => ({ initial: 1, max: 8 }),
      () => nowA,
    );
    for (let i = 0; i < 2; i++) {
      const bg = await queueA.acquire(codex, call("memory", `b${i}`), signal);
      nowA += 10_000;
      queueA.observe(codex, sample(10_000, 10_000), { deferDrain: true });
      bg.release(done);
    }
    const base3 = await queueA.acquire(codex, call("memory", "b2"), signal);
    const p1 = track(queueA.acquire(codex, call("memory", "p1"), signal));
    const p2 = track(queueA.acquire(codex, call("memory", "p2"), signal));
    const t1 = track(queueA.acquire(codex, call("wiki", "t1"), signal));
    const t2 = track(queueA.acquire(codex, call("wiki", "t2"), signal));
    await flush();
    expect(p1.value).toBeUndefined();

    // Completing the 3rd baseline with deferDrain: true must not sweep base3
    // into a P=2 wave; releasing base3 admits BOTH p1 and p2 as a full wave.
    nowA += 10_000;
    queueA.observe(codex, sample(10_000, 10_000), { deferDrain: true });
    await flush();
    expect(p1.value).toBeUndefined();
    expect(p2.value).toBeUndefined();

    base3.release(done);
    await flush();
    expect(p1.value).toBeDefined();
    expect(p2.value).toBeDefined();
    expect(t1.value).toBeUndefined();

    // p1 and p2 promote 1 -> 2 while only 2 waiters [t1, t2] are queued.
    // Releasing p2 must NOT launch a phantom P=3 wave: only t1 starts under
    // softLimit(2) = 1 while t2 stays queued and chat gets slot 2 immediately.
    nowA += 10_000;
    queueA.observe(codex, sample(10_000, 10_000), { deferDrain: true });
    p1.value!.release(done);
    queueA.observe(codex, sample(10_000, 10_000), { deferDrain: true });
    await flush();
    expect(t1.value).toBeUndefined();
    expect(t2.value).toBeUndefined();

    p2.value!.release(done);
    await flush();
    expect(t1.value).toBeDefined();
    expect(t2.value).toBeUndefined();

    const chat = track(queueA.acquire(codex, run("chat"), signal));
    await flush();
    expect(chat.value).toBeDefined();
    t1.value!.release(done);
    chat.value!.release(done);
    await flush();
    expect(t2.value).toBeDefined();
    t2.value!.release(done);

    // Scenario B: 3 waiters [q1, q2, q3] queued across 1 -> 2 promotion must
    // ALL enter a genuine P=3 probe wave once p2 releases, promoting to 3.
    let nowB = 0;
    const queueB = new ModelQueue(
      () => ({ initial: 1, max: 8 }),
      () => nowB,
    );
    for (let i = 0; i < 3; i++) {
      const bg = await queueB.acquire(codex, call("memory", `b${i}`), signal);
      nowB += 10_000;
      queueB.observe(codex, sample(10_000, 10_000), { deferDrain: true });
      bg.release(done);
    }
    const w1 = await queueB.acquire(codex, call("memory", "w1"), signal);
    const w2 = track(queueB.acquire(codex, call("memory", "w2"), signal));
    const q1 = track(queueB.acquire(codex, call("wiki", "q1"), signal));
    const q2 = track(queueB.acquire(codex, call("wiki", "q2"), signal));
    const q3 = track(queueB.acquire(codex, call("wiki", "q3"), signal));
    await flush();
    expect(w2.value).toBeDefined();
    expect(q1.value).toBeUndefined();

    nowB += 10_000;
    queueB.observe(codex, sample(10_000, 10_000), { deferDrain: true });
    w1.release(done);
    queueB.observe(codex, sample(10_000, 10_000), { deferDrain: true });
    w2.value!.release(done);
    await flush();
    expect(q1.value).toBeDefined();
    expect(q2.value).toBeDefined();
    expect(q3.value).toBeDefined();

    nowB += 10_000;
    queueB.observe(codex, sample(10_000, 10_000), { deferDrain: true });
    q1.value!.release(done);
    queueB.observe(codex, sample(10_000, 10_000), { deferDrain: true });
    q2.value!.release(done);
    queueB.observe(codex, sample(10_000, 10_000), { deferDrain: true });
    q3.value!.release(done);
    await flush();

    // Confirmed limit is now 3: three interactive Runs start concurrently.
    const r1 = await queueB.acquire(codex, run("r1"), signal);
    const r2 = track(queueB.acquire(codex, run("r2"), signal));
    const r3 = track(queueB.acquire(codex, run("r3"), signal));
    await flush();
    expect(r2.value).toBeDefined();
    expect(r3.value).toBeDefined();
    r1.release(done);
    r2.value!.release(done);
    r3.value!.release(done);
  });
});

const localModelsSnapshot = (
  models: LocalModelsSnapshot["models"],
): LocalModelsSnapshot => ({
  available: true,
  observed_at: "2026-11-24T00:00:00.000Z",
  pools: [],
  models,
});

const baseModel = (
  overrides: Partial<LocalModelsSnapshot["models"][number]>,
): LocalModelsSnapshot["models"][number] => ({
  id: "qwen3-4b:Q4_K_M",
  name: "Qwen3 4B",
  description: "",
  quant: "Q4_K_M",
  context_tokens: 32_768,
  vision: false,
  download_bytes: 4_000,
  memory_bytes: 5_000,
  fit: "gpu",
  recommended: false,
  availability: { downloadable: true },
  state: "loaded",
  ...overrides,
});

describe("endpointConcurrency", () => {
  it("starts high only when every model is on the signed-in account", () => {
    const subscription = { initial: 10, max: 10 };
    const api = { initial: 1, max: 8 };
    expect(
      endpointConcurrency([{ link: "subscription" }, { link: "subscription" }]),
    ).toEqual(subscription);
    expect(
      endpointConcurrency([{ link: "subscription" }, { link: "api" }]),
    ).toEqual(api);
    expect(endpointConcurrency([{}])).toEqual(api);
    expect(endpointConcurrency([])).toEqual(api);
    expect(endpointConcurrency(undefined)).toEqual(api);
  });

  it("caps single-slot verified models at 1, allows adaptive growth from 2, and leaves loaded concurrency intact while another model loads", () => {
    const piModel = "localmodels-library/qwen3/Qwen3-4B";
    expect(
      endpointConcurrency([{ id: piModel, link: "api", concurrency: 2 }]),
    ).toEqual({ initial: 2, max: 8 });
    expect(
      endpointConcurrency([
        { id: piModel, link: "api", concurrency: 2 },
        { id: "other", link: "api", concurrency: 1 },
      ]),
    ).toEqual({ initial: 1, max: 1 });

    const probingSnapshot = localModelsSnapshot([
      baseModel({
        pi_model: piModel,
        state: "loading",
        concurrency_probing: true,
      }),
    ]);
    expect(
      endpointConcurrency([{ id: piModel, link: "api" }], probingSnapshot),
    ).toEqual({ initial: 1, max: 8 });
    expect(
      endpointConcurrency(
        [{ id: "byok/gpt-4o", link: "api" }],
        probingSnapshot,
      ),
    ).toEqual({ initial: 1, max: 8 });
    expect(endpointConcurrency(undefined, probingSnapshot)).toEqual({
      initial: 1,
      max: 8,
    });

    const mixedSnapshot = localModelsSnapshot([
      baseModel({
        pi_model: piModel,
        state: "loaded",
        concurrency: 2,
      }),
      baseModel({
        id: "qwen3-8b:Q4_K_M",
        pi_model: "localmodels-library/qwen3/Qwen3-8B",
        state: "loading",
      }),
    ]);
    expect(
      endpointConcurrency(
        [
          { id: piModel, link: "api", concurrency: 2 },
          { id: "localmodels-library/qwen3/Qwen3-8B", link: "api" },
        ],
        mixedSnapshot,
      ),
    ).toEqual({ initial: 2, max: 8 });
    expect(endpointConcurrency(undefined, mixedSnapshot)).toEqual({
      initial: 2,
      max: 8,
    });

    const loadedTwoSnapshot = localModelsSnapshot([
      baseModel({
        pi_model: piModel,
        state: "loaded",
        concurrency: 2,
      }),
    ]);
    expect(endpointConcurrency(undefined, loadedTwoSnapshot)).toEqual({
      initial: 2,
      max: 8,
    });

    const legacyLoadedSnapshot = localModelsSnapshot([
      baseModel({
        pi_model: piModel,
        state: "loaded",
      }),
    ]);
    expect(
      endpointConcurrency([{ id: piModel, link: "api" }], legacyLoadedSnapshot),
    ).toEqual({ initial: 1, max: 8 });
  });
});
