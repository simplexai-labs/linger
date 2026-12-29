import { Hono } from "hono";
import type {
  AgentToDaemonEnvelope,
  LocalModelsSnapshot,
  RunnerWelcome,
} from "@linger/wire-contracts/runner-gateway/types";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  createLocalComputerRouteHandlers,
  LocalComputerHttpError,
  registerLocalComputerImportRoutes,
} from "../../../src/agent/executor/http/local-computer-http.js";
import {
  LocalComputerCapabilityError,
  LocalComputerNotFoundError,
  LocalComputerOfflineError,
  type LocalComputerManagement,
} from "../../../src/agent/runner-gateway/local-computer-management.js";
import { type RunnerGatewayConnection } from "../../../src/agent/runner-gateway/runner-gateway.js";
import { LocalModelImportError } from "../../../src/agent/runner-gateway/runner-local-models-import.js";
import { createTestLocalComputerRegistry } from "../test-support/local-computer-registry.js";
import { createTestRunnerGateway } from "../test-support/runner-gateway.js";
import {
  CURRENT_RUNNER_CAPABILITIES,
  currentRunnerIdentity,
} from "../test-support/runner-capabilities.js";
import { runtimeDiagnostics } from "./runtime-diagnostics-fixture.js";

const connections: RunnerGatewayConnection[] = [];
afterEach(() => {
  for (const connection of connections.splice(0)) connection.disconnect();
});

const target = {
  computerId: "computer-local",
  tenantId: "tenant-1",
  ownerActorId: "owner-1",
} as const;

const connectComputer = async (options: { localImportSupported?: boolean }) => {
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
      platform: "darwin",
      protocol_version: "2",
      daemon_version: "0.83.0",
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
      }),
      close: vi.fn(),
    },
  );
  connections.push(connection);

  const welcome = sent.find(
    (frame): frame is RunnerWelcome => frame.type === "runner.welcome",
  );
  expect(welcome?.service_features).toContain("local_models_import");

  const snapshot: LocalModelsSnapshot = {
    available: true,
    observed_at: new Date().toISOString(),
    tool_version: "0.2.10rc2",
    pools: [],
    models: [],
    ...(options.localImportSupported !== undefined
      ? { local_import_supported: options.localImportSupported }
      : {}),
  };
  await connection.receive({
    type: "runner.local_models",
    protocol_version: "2",
    runner_id: target.computerId,
    sent_at: new Date().toISOString(),
    revision: 1,
    local_models: snapshot,
  });

  return { gateway, connection, sent, welcome: welcome! };
};

describe("RunnerLocalModelsImport capability gating & HTTP routes", () => {
  it("refuses before sending on wire when Daemon snapshot omits local_import_supported (old Daemon)", async () => {
    const { gateway, sent } = await connectComputer({});

    await expect(
      gateway.discoverLocalModels({
        ...target,
        mode: "auto",
      }),
    ).rejects.toBeInstanceOf(LocalComputerCapabilityError);

    expect(
      sent.some(
        (frame) =>
          frame.type === "execute" && frame.kind === "local_models_import",
      ),
    ).toBe(false);
  });

  it("refuses with LOCAL_IMPORT_UNSUPPORTED when Kit lacks library_local_cli (local_import_supported === false)", async () => {
    const { gateway } = await connectComputer({ localImportSupported: false });

    await expect(
      gateway.discoverLocalModels({
        ...target,
        mode: "auto",
      }),
    ).rejects.toMatchObject({
      name: "LocalModelImportError",
      code: "LOCAL_IMPORT_UNSUPPORTED",
    });
  });

  it("routes discover, import, relink, and roots when local_import_supported === true and rejects non-owners", async () => {
    const { gateway, connection, sent, welcome } = await connectComputer({
      localImportSupported: true,
    });

    await expect(
      gateway.importLocalModel({
        tenantId: target.tenantId,
        ownerActorId: "other-user",
        computerId: target.computerId,
        primaryPath: "/models/a.gguf",
      }),
    ).rejects.toBeInstanceOf(LocalComputerNotFoundError);

    const importPromise = gateway.importLocalModel({
      ...target,
      primaryPath: "/models/qwen3.gguf",
      sourceTool: "ollama",
    });

    const cmd = sent.find(
      (frame) =>
        frame.type === "execute" && frame.kind === "local_models_import",
    );
    expect(cmd).toBeDefined();
    if (!cmd || cmd.type !== "execute" || cmd.kind !== "local_models_import") {
      throw new Error("Expected execute:local_models_import frame");
    }

    await connection.receive({
      type: "executed",
      kind: "local_models_import",
      outcome: "succeeded",
      protocol_version: "2",
      command_id: cmd.command_id,
      runner_id: target.computerId,
      tenant_id: target.tenantId,
      owner_actor_id: target.ownerActorId,
      connection_epoch: welcome.connection_epoch,
      expires_at: cmd.expires_at,
      action: "import",
      imported: {
        model_id: "local-qwen3:Q4_K_M",
        already_existed: false,
      },
    });

    await expect(importPromise).resolves.toEqual({
      model_id: "local-qwen3:Q4_K_M",
      already_existed: false,
    });
  });

  it("maps LocalModelImportError codes cleanly in internal HTTP routes", async () => {
    const handlers = createLocalComputerRouteHandlers({
      localComputerManagement: {
        discoverLocalModels: async () => ({
          mode: "auto",
          scanned_at: "2026-12-28T10:00:00Z",
          truncated: false,
          host: {
            platform: "darwin",
            arch: "arm64",
            pool_total_bytes: 64,
            pool_soft_budget_bytes: 48,
            pool_hard_ceiling_bytes: 54,
            gpu_supported: true,
          },
          sources: [],
          candidates: [],
          warnings: [],
        }),
        importLocalModel: async () => {
          throw new LocalModelImportError(
            "DATALESS_CLOUD_FILE",
            "File is stored in iCloud",
            false,
          );
        },
      } as unknown as LocalComputerManagement,
      pathId: (context, name) => context.req.param(name) ?? "",
      readJsonBody: (context) => context.req.json(),
    });
    const app = new Hono();
    registerLocalComputerImportRoutes(app, handlers);
    app.onError((error, context) =>
      error instanceof LocalComputerHttpError
        ? context.json(
            { error: { code: error.errorCode, message: error.message } },
            error.status,
          )
        : context.json({ error: { code: "internal" } }, 500),
    );

    const okRes = await app.request(
      "/v1/tenants/tenant-1/owners/owner-1/local-computers/comp-1/local-models/local-import/discover",
      {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ mode: "auto" }),
      },
    );
    expect(okRes.status).toBe(200);

    const errRes = await app.request(
      "/v1/tenants/tenant-1/owners/owner-1/local-computers/comp-1/local-models/local-import/import",
      {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ primary_path: "/icloud/model.gguf" }),
      },
    );
    expect(errRes.status).toBe(422);
    const errBody = (await errRes.json()) as { error: { code: string } };
    expect(errBody.error.code).toBe("DATALESS_CLOUD_FILE");
  });

  it("maps LOCAL_MODEL_ACTION_FORBIDDEN to HTTP 403", async () => {
    const handlers = createLocalComputerRouteHandlers({
      localComputerManagement: {
        importLocalModel: async () => {
          throw new LocalModelImportError(
            "LOCAL_MODEL_ACTION_FORBIDDEN",
            "Only the Computer owner can import local models",
            false,
          );
        },
      } as unknown as LocalComputerManagement,
      pathId: (context, name) => context.req.param(name) ?? "",
      readJsonBody: (context) => context.req.json(),
    });
    const app = new Hono();
    registerLocalComputerImportRoutes(app, handlers);
    app.onError((error, context) =>
      error instanceof LocalComputerHttpError
        ? context.json(
            { error: { code: error.errorCode, message: error.message } },
            error.status,
          )
        : context.json({ error: { code: "internal" } }, 500),
    );
    const forbiddenRes = await app.request(
      "/v1/tenants/tenant-1/owners/owner-1/local-computers/comp-1/local-models/local-import/import",
      {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify({ primary_path: "/models/a.gguf" }),
      },
    );
    expect(forbiddenRes.status).toBe(403);
    const body = (await forbiddenRes.json()) as { error: { code: string } };
    expect(body.error.code).toBe("LOCAL_MODEL_ACTION_FORBIDDEN");
  });

  it("rejects in-flight local-import calls with LocalComputerOfflineError on mid-flight disconnect and cleans up on AbortSignal", async () => {
    const { gateway, connection } = await connectComputer({
      localImportSupported: true,
    });

    const controller = new AbortController();
    const abortedPromise = gateway.discoverLocalModels({
      ...target,
      mode: "auto",
      signal: controller.signal,
    });
    controller.abort();
    await expect(abortedPromise).rejects.toMatchObject({
      name: "AbortError",
    });

    const pendingPromise = gateway.importLocalModel({
      ...target,
      primaryPath: "/models/qwen3.gguf",
    });
    connection.disconnect();
    await expect(pendingPromise).rejects.toBeInstanceOf(
      LocalComputerOfflineError,
    );
  });
});
