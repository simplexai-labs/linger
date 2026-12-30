import type {
  AgentToDaemonEnvelope,
  CapabilityModelSource,
} from "@linger/wire-contracts/runner-gateway/types";
import { afterEach, describe, expect, it, vi } from "vitest";

import {
  LocalComputerCapabilityError,
  type LocalModelSourceCommand,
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

  it.each(["0.81.0", "0.82.0", "0.83.0", "dev"])(
    "negotiates independent endpoints with Computer %s",
    async (version) => {
      const { gateway, sent, connection } = await connect(version);
      const welcome = sent.find((frame) => frame.type === "runner.welcome");
      const features =
        welcome && "service_features" in welcome
          ? welcome.service_features
          : [];
      const input = {
        base_url: "https://studio.example.org",
        path: "/v1",
        endpoint: "/chat/completions",
        protocol: "openai-chat",
        model_id: "qwen",
      } as const;
      const pending = gateway.modelSource({
        ...target,
        action: "apply",
        mode: "local",
        runtime: "pi",
        selfHosted: input,
        kitAudio: false,
      });
      if (version === "0.81.0" || version === "0.82.0") {
        expect(features).not.toContain("self_hosted_models");
        await expect(pending).rejects.toBeInstanceOf(
          LocalComputerCapabilityError,
        );
        expect(sent.some(isModelSourceCommand)).toBe(false);
        return;
      }
      expect(features).toContain("self_hosted_models");
      await vi.waitFor(() =>
        expect(sent.some(isModelSourceCommand)).toBe(true),
      );
      const request = sent.find(isModelSourceCommand);
      if (!request) throw new Error("Missing model source command");
      expect(request.self_hosted).toEqual(input);
      expect(request.kit_audio).toBe(false);
      expect(request.byok).toBeUndefined();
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
        action: "apply",
      });
      await expect(pending).resolves.toEqual({});
    },
  );

  it("negotiates removing a saved endpoint without sending any credentials", async () => {
    for (const version of ["0.82.0", "0.83.0"]) {
      const { gateway, sent, connection } = await connect(version);
      const pending = gateway.modelSource({
        ...target,
        action: "apply",
        mode: "byok",
        forgetSelfHosted: true,
      });
      if (version === "0.82.0") {
        await expect(pending).rejects.toBeInstanceOf(
          LocalComputerCapabilityError,
        );
        expect(sent.some(isModelSourceCommand)).toBe(false);
        continue;
      }
      await vi.waitFor(() =>
        expect(sent.some(isModelSourceCommand)).toBe(true),
      );
      const request = sent.find(isModelSourceCommand);
      if (!request) throw new Error("Missing removal command");
      expect(request.forget_self_hosted).toBe(true);
      expect(request.byok).toBeUndefined();
      expect(request.self_hosted).toBeUndefined();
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
        action: "apply",
      });
      await expect(pending).resolves.toEqual({});
    }
  });

  it.each(["0.83.0", "0.84.0", "dev"])(
    "names a saved BYOK endpoint only to a Computer that keeps several: %s",
    async (version) => {
      const { gateway, sent, connection } = await connect(version);
      const pending = gateway.modelSource({
        ...target,
        action: "remove_byok_endpoint",
        byokEndpointId: "0a1b2c3d",
      });
      if (version === "0.83.0") {
        await expect(pending).rejects.toBeInstanceOf(
          LocalComputerCapabilityError,
        );
        expect(sent.some(isModelSourceCommand)).toBe(false);
        return;
      }
      const welcome = sent.find((frame) => frame.type === "runner.welcome");
      expect(
        welcome && "service_features" in welcome
          ? welcome.service_features
          : [],
      ).toContain("multiple_byok_endpoints");
      await vi.waitFor(() =>
        expect(sent.some(isModelSourceCommand)).toBe(true),
      );
      const request = sent.find(isModelSourceCommand);
      if (!request) throw new Error("Missing model source command");
      expect(request).toMatchObject({
        action: "remove_byok_endpoint",
        byok_endpoint_id: "0a1b2c3d",
      });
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
        action: "remove_byok_endpoint",
      });
      await expect(pending).resolves.toEqual({});
    },
  );

  // An older Computer closes the connection on a field it cannot decode.
  it("sends several models of one BYOK endpoint only to Computer 0.84.0 or later", async () => {
    const apply: LocalModelSourceCommand = {
      ...target,
      action: "apply",
      mode: "byok",
      runtime: "pi",
      byok: {
        base_url: "https://openrouter.ai",
        path: "/api/v1",
        endpoint: "/chat/completions",
        protocol: "openai-chat",
        model_id: "openai/gpt",
        other_model_ids: ["deepseek/chat"],
      },
    };
    const older = await connect("0.83.0");
    await expect(older.gateway.modelSource(apply)).rejects.toBeInstanceOf(
      LocalComputerCapabilityError,
    );
    expect(older.sent.some(isModelSourceCommand)).toBe(false);

    const current = await connect("0.84.0");
    const pending = current.gateway.modelSource(apply);
    await vi.waitFor(() =>
      expect(current.sent.find(isModelSourceCommand)?.byok).toEqual(apply.byok),
    );
    current.connection.disconnect();
    await expect(pending).rejects.toBeDefined();
  });

  it("advertises byok_concurrency in runner.welcome and gates byok.concurrency at 0.77.0", async () => {
    const legacy = await connect("0.76.0");
    const legacyWelcome = legacy.sent.find(
      (frame) => frame.type === "runner.welcome",
    );
    expect(
      legacyWelcome && "service_features" in legacyWelcome
        ? legacyWelcome.service_features
        : [],
    ).toContain("byok_concurrency");

    await expect(
      legacy.gateway.modelSource({
        ...target,
        action: "apply",
        mode: "byok",
        runtime: "pi",
        byok: {
          base_url: "http://127.0.0.1:8080",
          path: "/v1",
          endpoint: "/chat/completions",
          protocol: "openai-chat",
          model_id: "demo",
          concurrency: 4,
        },
      }),
    ).rejects.toBeInstanceOf(LocalComputerCapabilityError);
    expect(legacy.sent.some(isModelSourceCommand)).toBe(false);

    for (const version of ["0.77.0", "dev"]) {
      const current = await connect(version);
      const pending = current.gateway.modelSource({
        ...target,
        action: "apply",
        mode: "byok",
        runtime: "pi",
        byok: {
          base_url: "http://127.0.0.1:8080",
          path: "/v1",
          endpoint: "/chat/completions",
          protocol: "openai-chat",
          model_id: "demo",
          concurrency: 4,
        },
      });
      await vi.waitFor(() =>
        expect(current.sent.some(isModelSourceCommand)).toBe(true),
      );
      const request = current.sent.find(isModelSourceCommand);
      if (!request) throw new Error("Missing model source command");
      expect(request.byok?.concurrency).toBe(4);
      await current.connection.receive({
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
        action: "apply",
      });
      await expect(pending).resolves.toEqual({});
    }
  });

  it("advertises antigravity_model_source in runner.welcome and gates runtime antigravity at 0.79.0", async () => {
    const legacy = await connect("0.78.0");
    const legacyWelcome = legacy.sent.find(
      (frame) => frame.type === "runner.welcome",
    );
    expect(
      legacyWelcome && "service_features" in legacyWelcome
        ? legacyWelcome.service_features
        : [],
    ).toContain("antigravity_model_source");

    await expect(
      legacy.gateway.modelSource({
        ...target,
        action: "apply",
        mode: "subscription",
        runtime: "antigravity",
      }),
    ).rejects.toBeInstanceOf(LocalComputerCapabilityError);
    expect(legacy.sent.some(isModelSourceCommand)).toBe(false);

    for (const version of ["0.79.0", "dev"]) {
      const current = await connect(version);
      const pending = current.gateway.modelSource({
        ...target,
        action: "apply",
        mode: "subscription",
        runtime: "antigravity",
      });
      await vi.waitFor(() =>
        expect(current.sent.some(isModelSourceCommand)).toBe(true),
      );
      const request = current.sent.find(isModelSourceCommand);
      if (!request) throw new Error("Missing model source command");
      expect(request.runtime).toBe("antigravity");
      await current.connection.receive({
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
        action: "apply",
        status: {
          mode: "subscription",
          runtime: "antigravity",
          runtime_model: "",
          byok: { configured: false, key_saved: false },
        },
      });
      await expect(pending).resolves.toMatchObject({
        status: { mode: "subscription", runtime: "antigravity" },
      });
    }
  });
});
