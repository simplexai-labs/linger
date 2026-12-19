import type {
  AgentToDaemonEnvelope,
  AcpHarnessDiagnostic,
  CapabilityAcpHarness,
} from "@linger/wire-contracts/runner-gateway/types";
import { afterEach, describe, expect, it, vi } from "vitest";

import { type RunnerGatewayConnection } from "../../../src/agent/runner-gateway/runner-gateway.js";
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
  ownerActorId: "actor-1",
} as const;

async function connect() {
  const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 60_000 });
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
      daemon_version: "0.78.0",
      ...currentRunnerIdentity(),
      capabilities: [...CURRENT_RUNNER_CAPABILITIES],
      runner_id: target.computerId,
      display_name: "WorkBuddy test computer",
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
  const command = async (): Promise<CapabilityAcpHarness> => {
    await vi.waitFor(() =>
      expect(
        sent.some(
          (frame) => frame.type === "execute" && frame.kind === "acp_harness",
        ),
      ).toBe(true),
    );
    const value = [...sent]
      .reverse()
      .find(
        (frame) => frame.type === "execute" && frame.kind === "acp_harness",
      );
    if (value?.type !== "execute" || value.kind !== "acp_harness") {
      throw new Error("Missing ACP harness command");
    }
    return value;
  };
  return { gateway, connection, command };
}

function diagnostic(id: string): AcpHarnessDiagnostic {
  return {
    id,
    name: id,
    source: "builtin",
    enabled: true,
    installed: true,
    status: "ready",
    allowed_env: [],
    configured_env_keys: [],
    models: [],
  };
}

describe("Runner Gateway ACP harness authentication budget", () => {
  it("extends only the curated WorkBuddy interactive login timeout", async () => {
    const { gateway, connection, command } = await connect();
    for (const [harnessId, expectedTimeout] of [
      ["workbuddy", 180_000],
      ["dsh", 45_000],
    ] as const) {
      const before = Date.now();
      const configuring = gateway.configureAcpHarness({
        ...target,
        harnessId,
        enabled: true,
      });
      const request = await command();
      const budget = Date.parse(request.expires_at) - before;
      expect(budget).toBeGreaterThanOrEqual(expectedTimeout);
      expect(budget).toBeLessThan(expectedTimeout + 2_000);
      expect(request.harness_id).toBe(harnessId);
      await connection.receive({
        type: "executed",
        kind: "acp_harness",
        outcome: "succeeded",
        protocol_version: request.protocol_version,
        command_id: request.command_id,
        runner_id: request.runner_id,
        tenant_id: request.tenant_id,
        owner_actor_id: request.owner_actor_id,
        connection_epoch: request.connection_epoch,
        expires_at: request.expires_at,
        action: "configure",
        harness: diagnostic(harnessId),
      });
      await expect(configuring).resolves.toMatchObject({ id: harnessId });
    }
  });
});
