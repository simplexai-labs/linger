import type {
  AgentToDaemonEnvelope,
  SystemTelemetrySnapshot,
} from "@linger/wire-contracts/runner-gateway/types";
import { parseDaemonToAgentEnvelope } from "@linger/wire-contracts/runner-gateway/validator";
import { Hono } from "hono";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  LocalComputerHttpError,
  createLocalComputerRouteHandlers,
  registerLocalComputerSystemTelemetryRoutes,
} from "../../../src/agent/executor/http/local-computer-http.js";
import {
  LocalComputerNotFoundError,
  LocalComputerOfflineError,
} from "../../../src/agent/runner-gateway/local-computer-management.js";
import type { RunnerGatewayConnection } from "../../../src/agent/runner-gateway/runner-gateway.js";
import { SystemTelemetryUnsupportedError } from "../../../src/agent/runner-gateway/runner-system-telemetry.js";
import { createTestLocalComputerRegistry } from "../test-support/local-computer-registry.js";
import {
  CURRENT_RUNNER_CAPABILITIES,
  currentRunnerIdentity,
} from "../test-support/runner-capabilities.js";
import { createTestRunnerGateway } from "../test-support/runner-gateway.js";
import { runtimeDiagnostics } from "./runtime-diagnostics-fixture.js";

const connections: RunnerGatewayConnection[] = [];
afterEach(() => {
  vi.useRealTimers();
  for (const connection of connections.splice(0)) connection.disconnect();
});

const target = {
  computerId: "computer-telemetry",
  tenantId: "tenant-1",
  ownerActorId: "actor-1",
} as const;

const sampleSnapshot = (inFlight: number): SystemTelemetrySnapshot => ({
  schema: "localmodels.stack-view/v1",
  schema_version: "1.1",
  generated_at: "2026-11-26T10:00:00Z",
  source: "live",
  bottleneck: inFlight > 0 ? "memory_bw_bound" : "idle",
  in_flight: inFlight,
  effective_decode_bw_gb_s: {
    value: inFlight > 0 ? 480.5 : 0,
    basis: "measured",
    note: "decode * weights",
  },
});

const connect = async (
  daemonVersion = "0.75.0",
  onSend?: (envelope: AgentToDaemonEnvelope) => Promise<void> | void,
) => {
  const computerRegistry = createTestLocalComputerRegistry();
  computerRegistry.enroll({ ...target });
  const gateway = createTestRunnerGateway({
    heartbeatIntervalMs: 60_000,
    computerRegistry,
  });
  const sent: AgentToDaemonEnvelope[] = [];
  const connection = await gateway.acceptConnection(
    {
      runnerId: target.computerId,
      credentialGeneration: 0,
      tenantOwners: [
        { tenantId: target.tenantId, ownerActorId: target.ownerActorId },
      ],
    },
    {
      type: "runner.hello",
      platform: "linux",
      protocol_version: "2",
      daemon_version: daemonVersion,
      ...currentRunnerIdentity(),
      capabilities: [...CURRENT_RUNNER_CAPABILITIES],
      runner_id: target.computerId,
      display_name: "Studio",
      connection_nonce: "nonce-1",
      sent_at: new Date().toISOString(),
      runtimes: ["codex"],
      runtime_diagnostics: runtimeDiagnostics(),
      workspace_grants: [],
      agent_runners: [],
      active_operations: [],
    },
    {
      send: vi.fn(async (envelope: AgentToDaemonEnvelope) => {
        sent.push(envelope);
        await onSend?.(envelope);
      }),
      close: vi.fn(),
    },
  );
  connections.push(connection);
  const welcome = sent.find((frame) => frame.type === "runner.welcome");
  const epoch =
    welcome?.type === "runner.welcome" ? welcome.connection_epoch : 1;
  return { gateway, connection, sent, welcome, epoch };
};

const emitSnapshot = async (
  connection: RunnerGatewayConnection,
  epoch: number,
  revision: number,
  inFlight: number,
) => {
  await connection.receive(
    parseDaemonToAgentEnvelope({
      type: "runner.system_telemetry",
      protocol_version: "2",
      runner_id: target.computerId,
      connection_epoch: epoch,
      sent_at: new Date().toISOString(),
      revision,
      status: "ok",
      snapshot: sampleSnapshot(inFlight),
    }),
  );
};

describe("RunnerSystemTelemetry", () => {
  it("multiplexes concurrent viewers into one lease and unsubscribes on last viewer close", async () => {
    const { gateway, connection, sent, welcome, epoch } =
      await connect("0.75.0");
    expect(welcome?.type).toBe("runner.welcome");
    if (welcome?.type === "runner.welcome") {
      expect(welcome.service_features).toContain("system_telemetry");
    }

    const sub1 = await gateway.subscribeSystemTelemetry(target);
    const sub2 = await gateway.subscribeSystemTelemetry(target);

    const subscribes = sent.filter(
      (frame) => frame.type === "capability.system_telemetry.subscribe",
    );
    expect(subscribes).toHaveLength(1);

    const iter1 = sub1.events[Symbol.asyncIterator]();
    const iter2 = sub2.events[Symbol.asyncIterator]();

    await emitSnapshot(connection, epoch, 1, 2);

    const [first1, first2] = await Promise.all([iter1.next(), iter2.next()]);
    expect(first1.done).toBe(false);
    expect(first2.done).toBe(false);
    if (first1.value?.type === "snapshot") {
      expect(first1.value.envelope.revision).toBe(1);
      expect(first1.value.envelope.snapshot.in_flight).toBe(2);
    }

    // Late joiner gets seeded immediately with the latest cached snapshot.
    const sub3 = await gateway.subscribeSystemTelemetry(target);
    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.subscribe"),
    ).toHaveLength(1);
    const first3 = await sub3.events[Symbol.asyncIterator]().next();
    expect(first3.value?.type).toBe("snapshot");

    // Closing 1st and 2nd viewers keeps the lease alive; closing 3rd unsubscribes immediately.
    sub1.close();
    sub2.close();
    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.unsubscribe"),
    ).toHaveLength(0);

    sub3.close();
    await Promise.resolve();
    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.unsubscribe"),
    ).toHaveLength(1);
  });

  it("coalesces stale ticks under slow viewers to O(1) latest snapshot", async () => {
    const { gateway, connection, epoch } = await connect("0.75.0");
    const sub = await gateway.subscribeSystemTelemetry(target);

    // Emit 4 ticks before the slow viewer drains anything.
    await emitSnapshot(connection, epoch, 1, 1);
    await emitSnapshot(connection, epoch, 2, 2);
    await emitSnapshot(connection, epoch, 3, 3);
    await emitSnapshot(connection, epoch, 4, 4);

    const iter = sub.events[Symbol.asyncIterator]();
    const next = await iter.next();
    expect(next.done).toBe(false);
    expect(next.value?.type).toBe("snapshot");
    if (next.value?.type === "snapshot") {
      expect(next.value.envelope.revision).toBe(4);
      expect(next.value.envelope.snapshot.in_flight).toBe(4);
    }
    sub.close();
  });

  it("rejects older daemons (< 0.75.0) and unsupported localmodels kits with SYSTEM_TELEMETRY_UNSUPPORTED", async () => {
    const oldConn = await connect("0.74.0");
    if (oldConn.welcome?.type === "runner.welcome") {
      expect(oldConn.welcome.service_features).not.toContain(
        "system_telemetry",
      );
    }
    await expect(
      oldConn.gateway.subscribeSystemTelemetry(target),
    ).rejects.toBeInstanceOf(SystemTelemetryUnsupportedError);
    await expect(
      oldConn.gateway.getSystemTelemetrySnapshot(target),
    ).rejects.toBeInstanceOf(SystemTelemetryUnsupportedError);
    oldConn.connection.disconnect();

    // Capable daemon (0.75.0) reporting older localmodels kit lacking --live-tick.
    const { gateway, connection, epoch } = await connect("0.75.0");
    const sub = await gateway.subscribeSystemTelemetry(target);
    const iter = sub.events[Symbol.asyncIterator]();

    await connection.receive(
      parseDaemonToAgentEnvelope({
        type: "runner.system_telemetry",
        protocol_version: "2",
        runner_id: target.computerId,
        connection_epoch: epoch,
        sent_at: new Date().toISOString(),
        revision: 1,
        status: "unsupported",
        reason: {
          code: "LIVE_TICK_UNSUPPORTED",
          detail: "localmodels binary predates --live-tick",
        },
      }),
    );

    const statusEvent = await iter.next();
    expect(statusEvent.value).toEqual({
      type: "status",
      computerId: target.computerId,
      status: "unsupported",
      code: "SYSTEM_TELEMETRY_UNSUPPORTED",
      message: "localmodels binary predates --live-tick",
    });
    expect((await iter.next()).done).toBe(true);

    // Subsequent calls on the same connection immediately fail with unsupported.
    await expect(
      gateway.getSystemTelemetrySnapshot(target),
    ).rejects.toBeInstanceOf(SystemTelemetryUnsupportedError);
  });

  it("enforces owner scope and handles offline computers cleanly", async () => {
    const { gateway, connection } = await connect("0.75.0");
    await expect(
      gateway.subscribeSystemTelemetry({
        ...target,
        ownerActorId: "actor-other",
      }),
    ).rejects.toBeInstanceOf(LocalComputerNotFoundError);

    const sub = await gateway.subscribeSystemTelemetry(target);
    const iter = sub.events[Symbol.asyncIterator]();
    connection.disconnect();

    const offlineEvent = await iter.next();
    expect(offlineEvent.value).toMatchObject({
      type: "status",
      status: "offline",
      code: "LOCAL_COMPUTER_OFFLINE",
    });
    await expect(
      gateway.getSystemTelemetrySnapshot(target),
    ).rejects.toBeInstanceOf(LocalComputerOfflineError);
  });

  it("acquires a brief lease for one-shot snapshot GET and unsubscribes immediately after first tick", async () => {
    const { gateway, connection, sent, epoch } = await connect("0.75.0");
    const pending = gateway.getSystemTelemetrySnapshot(target);

    // Wait a microtask for subscribe to be sent.
    await Promise.resolve();
    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.subscribe"),
    ).toHaveLength(1);

    await emitSnapshot(connection, epoch, 1, 3);
    const envelope = await pending;
    expect(envelope.revision).toBe(1);
    expect(envelope.snapshot.in_flight).toBe(3);

    await Promise.resolve();
    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.unsubscribe"),
    ).toHaveLength(1);
  });

  it("serves internal HTTP snapshot and SSE stream endpoints with proper headers and error codes", async () => {
    const { gateway, connection, epoch } = await connect("0.75.0");
    const app = new Hono();
    const handlers = createLocalComputerRouteHandlers({
      localComputerManagement: gateway,
      pathId: (context, name) => context.req.param(name) ?? "",
      readJsonBody: async (context) => context.req.json(),
    });
    registerLocalComputerSystemTelemetryRoutes(app, handlers);
    app.onError((error, context) => {
      if (error instanceof LocalComputerHttpError) {
        return context.json(
          { error: { code: error.errorCode, message: error.message } },
          error.status,
        );
      }
      return context.json({ error: { code: "internal_error" } }, 500);
    });

    const base = `/v1/tenants/${target.tenantId}/owners/${target.ownerActorId}/local-computers/${target.computerId}/system-telemetry`;
    const streamRes = await app.request(`${base}/stream`);
    expect(streamRes.status).toBe(200);
    expect(streamRes.headers.get("content-type")).toBe("text/event-stream");
    expect(streamRes.headers.get("x-accel-buffering")).toBe("no");

    const reader = streamRes.body!.getReader();
    await emitSnapshot(connection, epoch, 1, 5);
    const chunk = await reader.read();
    const text = new TextDecoder().decode(chunk.value);
    expect(text).toContain("event: telemetry.snapshot");
    expect(text).toContain('"in_flight":5');

    // One-shot GET reuses the fresh active snapshot immediately.
    const snapRes = await app.request(base);
    expect(snapRes.status).toBe(200);
    const snapJson = (await snapRes.json()) as {
      computer_id: string;
      revision: number;
      snapshot: { in_flight: number };
    };
    expect(snapJson.computer_id).toBe(target.computerId);
    expect(snapJson.revision).toBe(1);
    expect(snapJson.snapshot.in_flight).toBe(5);

    await reader.cancel();
    connection.disconnect();

    const offlineRes = await app.request(base);
    expect(offlineRes.status).toBe(503);
    const offlineJson = (await offlineRes.json()) as {
      error: { code: string };
    };
    expect(offlineJson.error.code).toBe("LOCAL_COMPUTER_OFFLINE");
  });

  it("validates and forwards Direct-Pi snapshots (without gateway) and additive v1.1 fields", async () => {
    const { gateway, connection, epoch } = await connect("0.75.0");
    const sub = await gateway.subscribeSystemTelemetry(target);
    const iter = sub.events[Symbol.asyncIterator]();

    await connection.receive(
      parseDaemonToAgentEnvelope({
        type: "runner.system_telemetry",
        protocol_version: "2",
        runner_id: target.computerId,
        connection_epoch: epoch,
        sent_at: new Date().toISOString(),
        revision: 1,
        status: "ok",
        snapshot: {
          schema: "localmodels.stack-view/v1",
          schema_version: "1.1",
          generated_at: "2026-12-02T14:00:00Z",
          source: "live",
          components: [
            {
              id: "library:qwen3.8-27b",
              library_id: "qwen3.8-27b",
              model: "qwen3.8-27b",
              endpoint: "http://127.0.0.1:18100",
              state: "serving",
              perf: {
                decode_tok_s: { value: 61.5, basis: "live" },
                spec_decode_acceptance_pct: 74.2,
                expert_cache_hit_pct: 91.8,
                pcie_share_pct: 15.4,
                counters: {
                  processing: 1,
                  prompt_tokens_cached: 2048,
                  n_tokens_max: 65536,
                  n_busy_slots_per_decode: 1.2,
                  spec_decode_drafts: 50,
                  spec_decode_draft_tokens: 200,
                  spec_decode_accepted_tokens: 148,
                  spec_decode_acceptance_pct: 74.2,
                  expert_cache_hit_pct: 91.8,
                  pcie_share_pct: 15.4,
                },
              },
              live_slots: [
                {
                  id: 0,
                  id_task: 77,
                  busy: true,
                  phase: "decoding",
                },
              ],
            },
          ],
          gpus: [
            {
              index: 0,
              name: "NVIDIA RTX 4090",
              total_bytes: 25_769_803_776,
              used_bytes: 12_884_901_888,
              wddm_shared_spill_bytes: 1_073_741_824,
            },
          ],
          gpu_load: [
            {
              index: 0,
              util_pct: 84,
              wddm_shared_spill_bytes: 1_073_741_824,
              basis: "live",
              source: "nvml",
            },
          ],
          effective_decode_bw_gb_s: { value: 615, basis: "measured" },
          spec_decode_acceptance_pct: { value: 74.2, basis: "live" },
          expert_cache_hit_pct: { value: 91.8, basis: "live" },
          pcie_share_pct: { value: 15.4, basis: "live" },
          bottleneck: "memory_bw_bound",
          in_flight: 1,
          client_lanes: { unknown: 1 },
        },
      }),
    );

    const first = await iter.next();
    expect(first.done).toBe(false);
    expect(first.value?.type).toBe("snapshot");
    if (first.value?.type === "snapshot") {
      expect(first.value.envelope.snapshot.gateway).toBeUndefined();
      const comp = first.value.envelope.snapshot.components?.[0];
      expect(comp?.id).toBe("library:qwen3.8-27b");
      expect(comp?.library_id).toBe("qwen3.8-27b");
      expect(comp?.live_slots?.[0]?.id_task).toBe(77);
      const perf = comp?.perf;
      expect(perf?.spec_decode_acceptance_pct).toBe(74.2);
      expect(perf?.expert_cache_hit_pct).toBe(91.8);
      expect(perf?.pcie_share_pct).toBe(15.4);
      expect(perf?.counters?.spec_decode_acceptance_pct).toBe(74.2);
      expect(perf?.counters?.prompt_tokens_cached).toBe(2048);
      expect(perf?.counters?.spec_decode_accepted_tokens).toBe(148);
      expect(
        first.value.envelope.snapshot.spec_decode_acceptance_pct?.value,
      ).toBe(74.2);
      expect(first.value.envelope.snapshot.expert_cache_hit_pct?.value).toBe(
        91.8,
      );
      expect(first.value.envelope.snapshot.pcie_share_pct?.value).toBe(15.4);
      expect(
        first.value.envelope.snapshot.gpus?.[0]?.wddm_shared_spill_bytes,
      ).toBe(1_073_741_824);
      expect(
        first.value.envelope.snapshot.gpu_load?.[0]?.wddm_shared_spill_bytes,
      ).toBe(1_073_741_824);
    }

    sub.close();
  });

  it("tears down and fails concurrent joiners when initial subscribe send rejects without leaving a zombie session", async () => {
    let failFirstSubscribe = true;
    let rejectFirstSubscribe!: (error: Error) => void;
    const { gateway, connection, sent, epoch } = await connect(
      "0.75.0",
      async (envelope) => {
        if (
          envelope.type === "capability.system_telemetry.subscribe" &&
          failFirstSubscribe
        ) {
          failFirstSubscribe = false;
          await new Promise<void>((_, reject) => {
            rejectFirstSubscribe = reject;
          });
        }
      },
    );

    const p1 = gateway.subscribeSystemTelemetry(target);
    const p2 = gateway.subscribeSystemTelemetry(target);
    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.subscribe"),
    ).toHaveLength(1);

    rejectFirstSubscribe(new Error("socket write failed"));

    await expect(p1).rejects.toBeInstanceOf(LocalComputerOfflineError);
    await expect(p2).rejects.toBeInstanceOf(LocalComputerOfflineError);

    // No zombie session remains: a fresh subscriber starts a clean lease and receives snapshots.
    const sub3 = await gateway.subscribeSystemTelemetry(target);
    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.subscribe"),
    ).toHaveLength(2);
    const iter3 = sub3.events[Symbol.asyncIterator]();
    await emitSnapshot(connection, epoch, 1, 4);
    const next = await iter3.next();
    expect(next.done).toBe(false);
    expect(next.value?.type).toBe("snapshot");
    if (next.value?.type === "snapshot") {
      expect(next.value.envelope.snapshot.in_flight).toBe(4);
    }
    sub3.close();
  });

  it("arms lease renewal when first subscriber aborts during initial subscribe while a second subscriber remains", async () => {
    vi.useFakeTimers();
    let resolveFirstSubscribe!: () => void;
    let interceptFirst = true;
    const { gateway, sent } = await connect("0.75.0", async (envelope) => {
      if (
        envelope.type === "capability.system_telemetry.subscribe" &&
        interceptFirst
      ) {
        interceptFirst = false;
        await new Promise<void>((resolve) => {
          resolveFirstSubscribe = resolve;
        });
      }
    });

    const controller1 = new AbortController();
    const p1 = gateway.subscribeSystemTelemetry({
      ...target,
      signal: controller1.signal,
    });
    const p2 = gateway.subscribeSystemTelemetry(target);

    controller1.abort(new Error("first viewer disconnected"));
    await expect(p1).rejects.toThrow("first viewer disconnected");

    resolveFirstSubscribe();
    const sub2 = await p2;

    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.subscribe"),
    ).toHaveLength(1);
    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.unsubscribe"),
    ).toHaveLength(0);

    await vi.advanceTimersByTimeAsync(10_500);
    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.subscribe"),
    ).toHaveLength(2);

    sub2.close();
    await Promise.resolve();
    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.unsubscribe"),
    ).toHaveLength(1);

    await vi.advanceTimersByTimeAsync(20_000);
    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.subscribe"),
    ).toHaveLength(2);
  });

  it("closes SSE subscription immediately and avoids keepalive or renewal when request aborts during subscribeSystemTelemetry", async () => {
    vi.useFakeTimers();
    const closeSpy = vi.fn();
    let resolveSubscribe!: () => void;
    const mockManagement = {
      getSystemTelemetrySnapshot: vi.fn(),
      subscribeSystemTelemetry: vi.fn(async () => {
        await new Promise<void>((resolve) => {
          resolveSubscribe = resolve;
        });
        return {
          events: {
            async *[Symbol.asyncIterator]() {
              // Empty stream; must never be consumed after abort.
            },
          },
          close: closeSpy,
        };
      }),
    };

    const app = new Hono();
    const handlers = createLocalComputerRouteHandlers({
      localComputerManagement: mockManagement as never,
      pathId: (context, name) => context.req.param(name) ?? "",
      readJsonBody: async (context) => context.req.json(),
    });
    registerLocalComputerSystemTelemetryRoutes(app, handlers);

    const base = `/v1/tenants/${target.tenantId}/owners/${target.ownerActorId}/local-computers/${target.computerId}/system-telemetry`;
    const controller = new AbortController();
    const responsePromise = app.request(`${base}/stream`, {
      signal: controller.signal,
    });

    await Promise.resolve();
    controller.abort(new Error("client disconnected"));
    resolveSubscribe();

    const response = await responsePromise;
    expect(response.status).toBe(499);
    expect(closeSpy).toHaveBeenCalledTimes(1);
    expect(vi.getTimerCount()).toBe(0);

    // Also verify end-to-end with live RunnerGateway: no lease renewal or keepalive leaks.
    let resolveGatewaySubscribe!: () => void;
    let holdSubscribe = true;
    const { gateway, sent } = await connect("0.75.0", async (envelope) => {
      if (
        envelope.type === "capability.system_telemetry.subscribe" &&
        holdSubscribe
      ) {
        holdSubscribe = false;
        await new Promise<void>((resolve) => {
          resolveGatewaySubscribe = resolve;
        });
      }
    });

    const liveApp = new Hono();
    const liveHandlers = createLocalComputerRouteHandlers({
      localComputerManagement: gateway,
      pathId: (context, name) => context.req.param(name) ?? "",
      readJsonBody: async (context) => context.req.json(),
    });
    registerLocalComputerSystemTelemetryRoutes(liveApp, liveHandlers);

    const liveController = new AbortController();
    const livePromise = liveApp.request(`${base}/stream`, {
      signal: liveController.signal,
    });

    await Promise.resolve();
    liveController.abort(new Error("client closed tab"));
    const liveResponse = await livePromise;
    expect(liveResponse.status).toBe(499);

    resolveGatewaySubscribe();
    await vi.advanceTimersByTimeAsync(0);

    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.subscribe"),
    ).toHaveLength(1);
    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.unsubscribe"),
    ).toHaveLength(1);

    await vi.advanceTimersByTimeAsync(35_000);
    expect(
      sent.filter((f) => f.type === "capability.system_telemetry.subscribe"),
    ).toHaveLength(1);
  });
});
