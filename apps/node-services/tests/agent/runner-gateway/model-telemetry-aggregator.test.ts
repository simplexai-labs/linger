import { Hono } from "hono";
import type { ModelInvoke } from "@linger/wire-contracts/runner-gateway/types";
import { describe, expect, it } from "vitest";

import { ModelQueue } from "../../../src/agent/runner-gateway/model-queue.js";
import {
  ModelTelemetryAggregator,
  percentile,
} from "../../../src/agent/runner-gateway/model-telemetry-aggregator.js";
import {
  createLocalComputerRouteHandlers,
  registerLocalComputerModelTelemetryRoutes,
} from "../../../src/agent/executor/http/local-computer-http.js";
import { modelCallPolicies } from "../../../src/model-tasks.js";
import { CURRENT_RUNNER_CAPABILITIES } from "../test-support/runner-capabilities.js";
import { createTestRunnerGateway } from "../test-support/runner-gateway.js";
import {
  acceptReadyConnection,
  contextHello,
  contextRunTarget,
  defaultAgentPlacement,
  event,
  hello,
  localContextViewIdentity,
  RecordingPeer,
  sequenceIds,
} from "./runner-gateway-fixtures.js";
import { runtimeDiagnostics } from "./runtime-diagnostics-fixture.js";

describe("ModelTelemetryAggregator", () => {
  it("computes TTFT percentiles, thinking/visible split, delta-only decode TPS, cache hit %, and error/timeout rates", () => {
    let now = 1_700_000_000_000;
    const agg = new ModelTelemetryAggregator({ now: () => now });

    // Delta-granularity responses with thinking -> visible text split.
    agg.recordModelResponse({
      computerId: "comp-1",
      runtimeType: "pi",
      model: "localmodels-direct/qwen3-4b",
      granularity: "delta",
      startedAtUnixMs: 1_000,
      firstItemAtUnixMs: 1_100,
      firstThinkingAtUnixMs: 1_100,
      firstTextAtUnixMs: 1_300,
      respondedAtUnixMs: 2_100, // 1.0s decode -> 40 tok/s
      inputTokens: 200,
      cacheReadTokens: 800,
      outputTokens: 40,
    });
    now += 1_000;
    agg.recordModelResponse({
      computerId: "comp-1",
      runtimeType: "pi",
      model: "localmodels-direct/qwen3-4b",
      granularity: "delta",
      startedAtUnixMs: 2_000,
      firstItemAtUnixMs: 2_200,
      firstThinkingAtUnixMs: 2_200,
      firstTextAtUnixMs: 2_500,
      respondedAtUnixMs: 3_200, // 1.0s decode -> 80 tok/s
      inputTokens: 400,
      cacheReadTokens: 600,
      outputTokens: 80,
    });
    now += 1_000;
    // Delta response with < 4 output tokens must be excluded from decode TPS.
    agg.recordModelResponse({
      computerId: "comp-1",
      runtimeType: "pi",
      model: "localmodels-direct/qwen3-4b",
      granularity: "delta",
      startedAtUnixMs: 3_000,
      firstItemAtUnixMs: 3_300,
      firstTextAtUnixMs: 3_300,
      respondedAtUnixMs: 3_310, // would be 200 tok/s if not filtered out
      inputTokens: 100,
      cacheReadTokens: 100,
      outputTokens: 2,
    });
    now += 1_000;
    // One failed and one timed-out model_invoke on the same model.
    agg.recordModelInvoke({
      computerId: "comp-1",
      runtimeType: "pi",
      model: "localmodels-direct/qwen3-4b",
      outcome: "error",
    });
    now += 1_000;
    agg.recordModelInvoke({
      computerId: "comp-1",
      runtimeType: "pi",
      model: "localmodels-direct/qwen3-4b",
      outcome: "timeout",
    });

    // Block-granularity response (e.g. Claude) must NEVER produce p50_decode_tok_s.
    agg.recordModelResponse({
      computerId: "comp-1",
      runtimeType: "claude",
      model: "claude-sonnet-4-5",
      granularity: "block",
      startedAtUnixMs: 5_000,
      firstItemAtUnixMs: 5_400,
      firstThinkingAtUnixMs: 5_400,
      firstTextAtUnixMs: 6_000,
      respondedAtUnixMs: 7_400,
      inputTokens: 500,
      cacheReadTokens: 1_500,
      outputTokens: 120,
    });

    const snapshot = agg.snapshotComputer("comp-1");
    expect(snapshot).toHaveLength(2);

    const claude = snapshot.find((row) => row.runtime === "claude")!;
    expect(claude.granularity).toBe("block");
    expect(claude.p50_ttft_ms).toBe(400);
    expect(claude.p50_thinking_ttft_ms).toBe(400);
    expect(claude.p50_visible_ttft_ms).toBe(1000);
    expect(claude.p50_decode_tok_s).toBeUndefined();
    expect(claude.prefix_cache_hit_pct).toBe(75);
    expect(claude.error_rate_pct).toBe(0);
    expect(claude.timeout_rate_pct).toBe(0);

    const pi = snapshot.find((row) => row.runtime === "pi")!;
    expect(pi.granularity).toBe("delta");
    expect(pi.sample_count).toBe(5);
    // TTFTs are [100, 200, 300] -> p50 = 200, p95 = 290.
    expect(pi.p50_ttft_ms).toBe(200);
    expect(pi.p95_ttft_ms).toBe(290);
    // Thinking TTFTs are [100, 200] -> p50 = 150.
    expect(pi.p50_thinking_ttft_ms).toBe(150);
    // Visible TTFTs are [300, 500, 300] -> sorted [300, 300, 500] -> p50 = 300.
    expect(pi.p50_visible_ttft_ms).toBe(300);
    // Decode TPS from valid delta samples only: [40, 80] -> p50 = 60.
    expect(pi.p50_decode_tok_s).toBe(60);
    // Cache reads: 800+600+100 = 1500, uncached inputs: 200+400+100 = 700 -> 1500/2200 = 68.2%.
    expect(pi.prefix_cache_hit_pct).toBe(68.2);
    // 2 errors (1 error + 1 timeout) out of 5 = 40%; 1 timeout out of 5 = 20%.
    expect(pi.error_rate_pct).toBe(40);
    expect(pi.timeout_rate_pct).toBe(20);
  });

  it("enforces per-key sample cap, per-computer key cap, 60-minute window expiry, and disconnect eviction", () => {
    let now = 1_700_000_000_000;
    const agg = new ModelTelemetryAggregator({
      now: () => now,
      windowMs: 60 * 60 * 1000,
      maxSamplesPerKey: 5,
      maxKeysPerComputer: 3,
      maxComputers: 2,
    });

    // Insert 7 samples on one key -> oldest 2 must drop, leaving TTFTs 30..70.
    for (let i = 1; i <= 7; i += 1) {
      now += 100;
      agg.recordModelResponse({
        computerId: "comp-1",
        runtimeType: "pi",
        model: "m-1",
        granularity: "delta",
        startedAtUnixMs: 1_000,
        firstItemAtUnixMs: 1_000 + i * 10,
        respondedAtUnixMs: 2_000,
        inputTokens: 100,
        cacheReadTokens: 0,
        outputTokens: 20,
      });
    }
    let rows = agg.snapshotComputer("comp-1");
    expect(rows).toHaveLength(1);
    expect(rows[0]?.sample_count).toBe(5);
    expect(rows[0]?.p50_ttft_ms).toBe(50);

    // Exceed maxKeysPerComputer (3): inserting m-2, m-3, m-4 evicts oldest key m-1.
    for (const model of ["m-2", "m-3", "m-4"]) {
      now += 100;
      agg.recordRunFailure({
        computerId: "comp-1",
        runtimeType: "pi",
        model,
        timedOut: false,
      });
    }
    rows = agg.snapshotComputer("comp-1");
    expect(rows.map((r) => r.model).sort()).toEqual(["m-2", "m-3", "m-4"]);

    // Exceed maxComputers (2): adding comp-2 and comp-3 evicts oldest comp-1.
    now += 100;
    agg.recordRunFailure({
      computerId: "comp-2",
      runtimeType: "codex",
      model: "gpt-5",
      timedOut: true,
    });
    now += 100;
    agg.recordRunFailure({
      computerId: "comp-3",
      runtimeType: "claude",
      model: "claude-sonnet",
      timedOut: false,
    });
    expect(agg.snapshotComputer("comp-1")).toEqual([]);
    expect(agg.snapshotComputer("comp-2")).toHaveLength(1);
    expect(agg.snapshotComputer("comp-3")).toHaveLength(1);

    // Disconnect eviction removes computer immediately.
    agg.evictComputer("comp-2");
    expect(agg.snapshotComputer("comp-2")).toEqual([]);

    // Rolling 60m window expiry removes stale samples.
    now += 60 * 60 * 1000 + 1;
    expect(agg.snapshotComputer("comp-3")).toEqual([]);
  });

  it("snapshots ModelQueue state without mutating limits and exposes baseline_ms_per_thousand", async () => {
    let now = 10_000;
    const queue = new ModelQueue(
      () => ({ initial: 2, max: 6 }),
      () => now,
    );
    const endpoint = { computerId: "comp-1", runtimeType: "pi" as const };
    const ac = new AbortController();

    // Acquire two leases and suspend one.
    const lease1 = await queue.acquire(
      endpoint,
      { priority: 1, kind: "chat", key: "run-1" },
      ac.signal,
    );
    const lease2 = await queue.acquire(
      endpoint,
      { priority: 1, kind: "chat", key: "run-2" },
      ac.signal,
    );
    lease2.suspend();

    // Feed 3 lone-unit baseline samples on codex to populate baseline_ms_per_thousand.
    const codexEndpoint = {
      computerId: "comp-1",
      runtimeType: "codex" as const,
    };
    for (const ms of [100, 120, 140]) {
      now += 1_000;
      queue.observe(codexEndpoint, {
        type: "latency",
        source: "run",
        latencyMs: ms,
        endedMsAgo: 0,
        workTokens: 1_000,
      });
    }

    const snap = queue.snapshotComputer("comp-1", ["pi", "codex", "claude"]);
    expect(snap).toEqual([
      {
        runtime: "claude",
        active: 0,
        suspended: 0,
        waiting: 0,
        limit: 2,
      },
      {
        runtime: "codex",
        active: 0,
        suspended: 0,
        waiting: 0,
        limit: 2,
        baseline_ms_per_thousand: 120,
      },
      {
        runtime: "pi",
        active: 1,
        suspended: 1,
        waiting: 0,
        limit: 2,
      },
    ]);

    lease1.release({ outcome: "completed" });
    lease2.release({ outcome: "completed" });
  });

  it("serves GET /v1/.../model-telemetry via local computer HTTP routes with offline degradation", async () => {
    const app = new Hono();
    const handlers = createLocalComputerRouteHandlers({
      localComputerManagement: {
        removeLocalComputer: async () => undefined,
        runLocalComputerMutation: async (_id, op) => op(),
        requireLocalPlacement: () => {
          throw new Error("unused");
        },
        readLocalComputerModelTelemetry: ({
          tenantId,
          ownerActorId,
          computerId,
        }) => ({
          computer_id: computerId,
          observed_at: "2026-12-02T10:00:00.000Z",
          online: tenantId === "tenant-1" && ownerActorId === "actor-1",
          window_seconds: 3600,
          runtimes:
            tenantId === "tenant-1" && ownerActorId === "actor-1"
              ? [
                  {
                    runtime: "pi",
                    active: 1,
                    suspended: 0,
                    waiting: 0,
                    limit: 2,
                  },
                ]
              : [],
          live_models: [],
        }),
      },
      pathId: (context, name) => context.req.param(name) ?? "",
      readJsonBody: async () => ({}),
    });
    registerLocalComputerModelTelemetryRoutes(app, handlers);

    const okResp = await app.request(
      "http://localhost/v1/tenants/tenant-1/owners/actor-1/local-computers/comp-1/model-telemetry",
    );
    expect(okResp.status).toBe(200);
    const okJson = await okResp.json();
    expect(okJson).toMatchObject({
      computer_id: "comp-1",
      online: true,
      window_seconds: 3600,
      runtimes: [{ runtime: "pi", active: 1, limit: 2 }],
      live_models: [],
    });

    const crossTenantResp = await app.request(
      "http://localhost/v1/tenants/tenant-2/owners/actor-2/local-computers/comp-1/model-telemetry",
    );
    expect(crossTenantResp.status).toBe(200);
    const crossTenantJson = await crossTenantResp.json();
    expect(crossTenantJson.online).toBe(false);
    expect(crossTenantJson.runtimes).toEqual([]);
  });

  it("computes linear-interpolated percentiles safely", () => {
    expect(percentile([], 0.5)).toBeUndefined();
    expect(percentile([42], 0.95)).toBe(42);
    expect(percentile([10, 20, 30, 40], 0.5)).toBe(25);
    expect(percentile([10, 20, 30, 40, 50], 0.95)).toBe(48);
  });

  it("records operation.failed errors and timeouts through RunnerOperations into live_models", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      createId: sequenceIds(),
    });
    const placement = defaultAgentPlacement({
      workspaceGrantId: "grant-owner",
    });
    const peer = new RecordingPeer();
    const connection = await acceptReadyConnection(
      gateway,
      peer,
      contextHello(),
      placement,
    );
    const context = localContextViewIdentity();

    const startAndReceive = async (
      terminal:
        | {
            readonly type: "operation.completed";
            readonly result: {
              readonly type: "run";
              readonly final_response: string;
              readonly session: { readonly thread_id: string };
            };
          }
        | {
            readonly type: "operation.failed";
            readonly error: {
              readonly code: string;
              readonly message: string;
              readonly retryable: boolean;
              readonly failure: {
                readonly code: "model_service_error" | "timeout";
                readonly runtime_type: "codex";
              };
            };
          },
      withModelResponse = false,
    ) => {
      const target = contextRunTarget(context);
      const operation = await gateway.startOperation({
        ...target,
        request: {
          ...target.request,
          runtime: {
            ...target.request.runtime,
            model: "codex-default",
          },
        },
      });
      const start = peer.sent
        .filter((command) => command.type === "operation.start")
        .at(-1);
      if (start?.type !== "operation.start") {
        throw new Error("Expected operation.start");
      }
      await connection.receive(
        event(start, 1, {
          type: "operation.accepted",
          command_id: start.command_id,
          runner_pid: 100,
        }),
      );
      let seq = 2;
      if (withModelResponse) {
        await connection.receive(
          event(start, seq++, {
            type: "operation.event",
            event: {
              type: "model.responded",
              granularity: "delta",
              started_at_unix_ms: 1_000,
              first_item_at_unix_ms: 1_120,
              first_text_at_unix_ms: 1_120,
              responded_at_unix_ms: 1_620,
              usage: {
                input: 100,
                cache_read: 300,
                cache_write: 0,
                output: 20,
              },
            },
          }),
        );
      }
      await connection.receive(event(start, seq, terminal));
      await operation.result.catch(() => undefined);
    };

    await startAndReceive(
      {
        type: "operation.completed",
        result: {
          type: "run",
          final_response: "ok",
          session: { thread_id: "thread-ok" },
        },
      },
      true,
    );
    await startAndReceive({
      type: "operation.failed",
      error: {
        code: "model_service_error",
        message: "upstream 500",
        retryable: true,
        failure: { code: "model_service_error", runtime_type: "codex" },
      },
    });
    await startAndReceive({
      type: "operation.failed",
      error: {
        code: "timeout",
        message: "request timed out",
        retryable: true,
        failure: { code: "timeout", runtime_type: "codex" },
      },
    });

    const telemetry = gateway.readLocalComputerModelTelemetry({
      tenantId: placement.tenantId,
      ownerActorId: "actor-alice",
      computerId: placement.computerId,
    });
    expect(telemetry.online).toBe(true);
    expect(telemetry.live_models).toHaveLength(1);
    expect(telemetry.live_models[0]).toMatchObject({
      runtime: "codex",
      model: "codex-default",
      sample_count: 3,
      error_rate_pct: 66.7,
      timeout_rate_pct: 33.3,
    });
  });

  it("excludes standby model_invoke unavailable deferrals and cancels from error_rate_pct", async () => {
    const gateway = createTestRunnerGateway({
      createId: sequenceIds(),
    });
    const placement = defaultAgentPlacement();
    const peer = new RecordingPeer();
    const connection = await acceptReadyConnection(
      gateway,
      peer,
      {
        ...hello(),
        runtimes: ["codex", "pi"],
        capabilities: [...CURRENT_RUNNER_CAPABILITIES],
        runtime_diagnostics: runtimeDiagnostics({
          link: "api",
          ready: ["codex", "pi"],
        }),
      },
      placement,
    );

    const invokeOnce = async (
      outcome: "completed" | "unavailable" | "canceled" | "failed",
    ) => {
      const pending = gateway.invokeModel(placement.computerId, {
        tenantId: placement.tenantId,
        ownerActorId: "actor-alice",
        agentId: placement.agentId,
        runtimeType: "pi",
        model: "localmodels-direct/qwen3-4b",
        mode: "structured",
        reasoningEffort: "low",
        instructions: "Summarize.",
        input: "Notes",
        outputSchema: { type: "object" },
        timeoutMs: 60_000,
        queue: {
          priority: modelCallPolicies.memory.priority,
          kind: "memory",
          key: `memory:${outcome}`,
        },
        signal: new AbortController().signal,
      });
      await new Promise((resolve) => setTimeout(resolve, 10));
      const cmd = peer.sent
        .filter(
          (envelope): envelope is ModelInvoke =>
            envelope.type === "execute" && envelope.kind === "model_invoke",
        )
        .at(-1);
      if (!cmd) throw new Error("Expected model_invoke command");
      await connection.receive({
        type: "executed",
        kind: "model_invoke",
        command_id: cmd.command_id,
        runner_id: placement.computerId,
        invoke_id: cmd.invoke_id,
        outcome,
        model: "localmodels-direct/qwen3-4b",
        ...(outcome === "completed" ? { text: '{"summary":"ok"}' } : {}),
        duration_ms: 400,
        ...(outcome === "completed"
          ? {
              usage: {
                input_tokens: 100,
                cached_input_tokens: 300,
                output_tokens: 40,
                input_includes_cached: false,
              },
            }
          : {}),
      });
      return pending;
    };

    await expect(invokeOnce("completed")).resolves.toMatchObject({
      outcome: "completed",
    });
    // Standby local model deferral (wake_local_model: false) must not inflate error_rate_pct.
    await expect(invokeOnce("unavailable")).resolves.toMatchObject({
      outcome: "unavailable",
    });
    await expect(invokeOnce("canceled")).resolves.toMatchObject({
      outcome: "canceled",
    });

    let telemetry = gateway.readLocalComputerModelTelemetry({
      tenantId: placement.tenantId,
      ownerActorId: "actor-alice",
      computerId: placement.computerId,
    });
    expect(telemetry.live_models).toHaveLength(1);
    expect(telemetry.live_models[0]).toMatchObject({
      runtime: "pi",
      model: "localmodels-direct/qwen3-4b",
      sample_count: 1,
      error_rate_pct: 0,
      timeout_rate_pct: 0,
      prefix_cache_hit_pct: 75,
    });

    // A genuine invocation failure still increments error_rate_pct.
    await expect(invokeOnce("failed")).resolves.toMatchObject({
      outcome: "failed",
    });
    telemetry = gateway.readLocalComputerModelTelemetry({
      tenantId: placement.tenantId,
      ownerActorId: "actor-alice",
      computerId: placement.computerId,
    });
    expect(telemetry.live_models[0]).toMatchObject({
      sample_count: 2,
      error_rate_pct: 50,
      timeout_rate_pct: 0,
    });
  });
});
