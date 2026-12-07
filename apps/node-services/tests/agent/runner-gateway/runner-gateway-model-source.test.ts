import type {
  AgentToDaemonEnvelope,
  CapabilityModelSource,
} from "@linger/wire-contracts/runner-gateway/types";
import { afterEach, describe, expect, it, vi } from "vitest";

import {
  DEFAULT_LOCAL_RUNTIME_MODELS,
  LocalComputerCapabilityError,
  runtimeModelCatalogForComputer,
  validateRuntimeModelCatalog,
} from "../../../src/agent/runner-gateway/local-computer-management.js";
import { type RunnerGatewayConnection } from "../../../src/agent/runner-gateway/runner-gateway.js";
import { createTestRunnerGateway } from "../test-support/runner-gateway.js";
import { runtimeDiagnostics } from "./runtime-diagnostics-fixture.js";
import {
  CURRENT_RUNNER_CAPABILITIES,
  currentRunnerIdentity,
} from "../test-support/runner-capabilities.js";

const connections: RunnerGatewayConnection[] = [];
afterEach(() => {
  for (const connection of connections.splice(0)) connection.disconnect();
});

const connect = async (daemonVersion: string) => {
  const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 60_000 });
  const sent: AgentToDaemonEnvelope[] = [];
  const connection = await gateway.acceptConnection(
    {
      runnerId: "computer-local",
      credentialGeneration: 0,
      tenantOwners: [{ tenantId: "tenant-1", ownerActorId: "actor-1" }],
    },
    {
      type: "runner.hello",
      platform: "darwin",
      protocol_version: "2",
      daemon_version: daemonVersion,
      ...currentRunnerIdentity(),
      capabilities: [...CURRENT_RUNNER_CAPABILITIES],
      runner_id: "computer-local",
      display_name: "Alice's Mac",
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
  return { gateway, connection, sent };
};

const isModelSourceCommand = (
  frame: AgentToDaemonEnvelope,
): frame is CapabilityModelSource =>
  frame.type === "execute" && frame.kind === "model_source";

const target = {
  computerId: "computer-local",
  tenantId: "tenant-1",
  ownerActorId: "actor-1",
} as const;

describe("Runner Gateway model source", () => {
  it.each(["dev", "0.54.0"])(
    "sends the command to Computer %s",
    async (version) => {
      const { gateway, connection, sent } = await connect(version);
      const reading = gateway.modelSource({ ...target, action: "status" });
      await vi.waitFor(() =>
        expect(sent.some(isModelSourceCommand)).toBe(true),
      );
      const request = sent.find(isModelSourceCommand);
      if (!request) throw new Error("Missing model source command");
      await connection.receive({
        type: "executed",
        kind: "model_source",
        outcome: "succeeded",
        protocol_version: request.protocol_version,
        command_id: request.command_id,
        runner_id: request.runner_id,
        tenant_id: request.tenant_id,
        owner_actor_id: request.owner_actor_id,
        connection_epoch: request.connection_epoch,
        expires_at: request.expires_at,
        action: "status",
      });
      await expect(reading).resolves.toEqual({});
    },
  );

  // An older Computer closes the connection on a command it cannot decode.
  it("refuses an older Computer before sending", async () => {
    const { gateway, sent } = await connect("0.53.0");
    await expect(
      gateway.modelSource({ ...target, action: "status" }),
    ).rejects.toBeInstanceOf(LocalComputerCapabilityError);
    expect(sent.some(isModelSourceCommand)).toBe(false);
  });

  // A Computer before 0.56.0 closes the connection on a BYOK path, endpoint
  // or protocol, so it gets only commands without a BYOK input.
  it("refuses a BYOK input to a Computer that predates BYOK paths", async () => {
    const { gateway, sent } = await connect("0.55.0");
    await expect(
      gateway.modelSource({
        ...target,
        action: "models",
        byok: {
          base_url: "https://open.bigmodel.cn",
          path: "/api/paas/v4",
          endpoint: "/chat/completions",
          protocol: "openai-chat",
        },
      }),
    ).rejects.toBeInstanceOf(LocalComputerCapabilityError);
    expect(sent.some(isModelSourceCommand)).toBe(false);
  });

  it("gates BYOK concurrency on Computer 0.77.0+ while still allowing plain BYOK on 0.56.0", async () => {
    // Daemons 0.75.0 and 0.76.0 reject BYOK input with explicit concurrency.
    for (const version of ["0.75.0", "0.76.0"]) {
      const older = await connect(version);
      await expect(
        older.gateway.modelSource({
          ...target,
          action: "apply",
          mode: "byok",
          byok: {
            base_url: "http://127.0.0.1:8000",
            path: "/v1",
            endpoint: "/chat/completions",
            protocol: "openai-chat",
            model_id: "vllm/qwen3-32b",
            concurrency: 4,
          },
        }),
      ).rejects.toBeInstanceOf(LocalComputerCapabilityError);
      expect(older.sent.some(isModelSourceCommand)).toBe(false);
    }

    // Daemon 0.56.0 still accepts BYOK without concurrency.
    const legacyByok = await connect("0.56.0");
    const legacyCall = legacyByok.gateway.modelSource({
      ...target,
      action: "apply",
      mode: "byok",
      byok: {
        base_url: "http://127.0.0.1:8000",
        path: "/v1",
        endpoint: "/chat/completions",
        protocol: "openai-chat",
        model_id: "vllm/qwen3-32b",
      },
    });
    await vi.waitFor(() =>
      expect(legacyByok.sent.some(isModelSourceCommand)).toBe(true),
    );
    const legacyReq = legacyByok.sent.find(isModelSourceCommand)!;
    expect(legacyReq.byok?.concurrency).toBeUndefined();
    await legacyByok.connection.receive({
      type: "executed",
      kind: "model_source",
      outcome: "succeeded",
      protocol_version: legacyReq.protocol_version,
      command_id: legacyReq.command_id,
      runner_id: legacyReq.runner_id,
      tenant_id: legacyReq.tenant_id,
      owner_actor_id: legacyReq.owner_actor_id,
      connection_epoch: legacyReq.connection_epoch,
      expires_at: legacyReq.expires_at,
      action: "apply",
    });
    await expect(legacyCall).resolves.toEqual({});

    // Daemon 0.77.0 and dev receive BYOK concurrency.
    for (const version of ["0.77.0", "dev"]) {
      const current = await connect(version);
      const pending = current.gateway.modelSource({
        ...target,
        action: "apply",
        mode: "byok",
        byok: {
          base_url: "http://127.0.0.1:8000",
          path: "/v1",
          endpoint: "/chat/completions",
          protocol: "openai-chat",
          model_id: "vllm/qwen3-32b",
          concurrency: 4,
        },
      });
      await vi.waitFor(() =>
        expect(current.sent.some(isModelSourceCommand)).toBe(true),
      );
      const req = current.sent.find(isModelSourceCommand)!;
      expect(req.byok?.concurrency).toBe(4);
      await current.connection.receive({
        type: "executed",
        kind: "model_source",
        outcome: "succeeded",
        protocol_version: req.protocol_version,
        command_id: req.command_id,
        runner_id: req.runner_id,
        tenant_id: req.tenant_id,
        owner_actor_id: req.owner_actor_id,
        connection_epoch: req.connection_epoch,
        expires_at: req.expires_at,
        action: "apply",
      });
      await expect(pending).resolves.toEqual({});
    }
  });

  it("reads RuntimeModel.concurrency as concurrencyFixed and prevents localModelsSnapshot from overwriting it", async () => {
    const { gateway, connection } = await connect("0.77.0");
    await connection.receive({
      type: "runner.runtime_diagnostics",
      protocol_version: "2",
      runner_id: "computer-local",
      revision: 1,
      sent_at: new Date().toISOString(),
      runtime_diagnostics: [
        {
          type: "pi",
          status: "ready",
          protocol: "rpc",
          checked_at: new Date().toISOString(),
          models: [
            {
              id: "localmodels-byok/vllm/qwen3-32b",
              label: "vllm/qwen3-32b",
              allowed_reasoning_effort: ["none"],
              default_reasoning_effort: "none",
              link: "api",
              is_default: true,
              concurrency: 4,
            },
            {
              id: "localmodels-lib-qwen3-4b/Qwen3-4B",
              label: "Qwen3 4B",
              allowed_reasoning_effort: ["none"],
              default_reasoning_effort: "none",
              link: "api",
            },
          ],
        },
      ],
    });
    await connection.receive({
      type: "runner.local_models",
      protocol_version: "2",
      runner_id: "computer-local",
      revision: 1,
      sent_at: new Date().toISOString(),
      local_models: {
        available: true,
        observed_at: new Date().toISOString(),
        tool_version: "0.77.0",
        models: [
          {
            id: "byok-collision:Q4_K_M",
            name: "Collision",
            description: "",
            quant: "Q4_K_M",
            context_tokens: 32_768,
            vision: false,
            download_bytes: 4_000,
            memory_bytes: 5_000,
            fit: "gpu",
            recommended: false,
            pi_model: "localmodels-byok/vllm/qwen3-32b",
            state: "loaded",
            concurrency: 1,
            availability: { downloadable: true },
          },
          {
            id: "qwen3-4b:Q4_K_M",
            name: "Qwen3 4B",
            description: "",
            quant: "Q4_K_M",
            context_tokens: 32_768,
            vision: false,
            download_bytes: 4_000,
            memory_bytes: 5_000,
            fit: "gpu",
            recommended: true,
            pi_model: "localmodels-lib-qwen3-4b/Qwen3-4B",
            state: "loaded",
            concurrency: 2,
            availability: { downloadable: true },
          },
        ],
        pools: [],
      },
    });

    const piModels = gateway.runtimeModels("computer-local", "pi");
    expect(piModels).toEqual([
      expect.objectContaining({
        id: "localmodels-byok/vllm/qwen3-32b",
        concurrency: 4,
        concurrencyFixed: true,
        isDefault: true,
      }),
      expect.objectContaining({
        id: "localmodels-lib-qwen3-4b/Qwen3-4B",
        concurrency: 2,
      }),
    ]);
    expect(piModels?.[1]?.concurrencyFixed).toBeUndefined();

    // Direct validation checks bounds on concurrency and boolean concurrencyFixed.
    const validCatalog = runtimeModelCatalogForComputer(
      {
        type: "runner.hello",
        platform: "darwin",
        protocol_version: "2",
        daemon_version: "0.77.0",
        ...currentRunnerIdentity(),
        capabilities: [...CURRENT_RUNNER_CAPABILITIES],
        runner_id: "computer-local",
        display_name: "Mac",
        connection_nonce: "nonce-2",
        sent_at: new Date().toISOString(),
        runtimes: ["pi"],
        runtime_diagnostics: [
          {
            type: "pi",
            status: "ready",
            protocol: "rpc",
            checked_at: new Date().toISOString(),
            models: [
              {
                id: "localmodels-byok/m",
                label: "m",
                allowed_reasoning_effort: [],
                concurrency: 32,
              },
            ],
          },
        ],
        workspace_grants: [],
        agent_runners: [],
        active_operations: [],
      },
      DEFAULT_LOCAL_RUNTIME_MODELS,
    );
    expect(validCatalog.pi[0]).toMatchObject({
      concurrency: 32,
      concurrencyFixed: true,
    });
    expect(() =>
      validateRuntimeModelCatalog({
        ...validCatalog,
        pi: [
          { id: "m", label: "m", allowedReasoningEffort: [], concurrency: 33 },
        ],
      }),
    ).toThrow(TypeError);
    expect(() =>
      validateRuntimeModelCatalog({
        ...validCatalog,
        pi: [
          { id: "m", label: "m", allowedReasoningEffort: [], concurrency: 0 },
        ],
      }),
    ).toThrow(TypeError);
  });
});
