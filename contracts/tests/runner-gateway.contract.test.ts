import { readFile } from "node:fs/promises";
import { resolve } from "node:path";

import { parseDaemonToAgentEnvelope } from "@linger/wire-contracts/runner-gateway/validator";
import { describe, expect, it } from "vitest";

const schema = JSON.parse(
  await readFile(
    resolve(import.meta.dirname, "../runner-gateway/envelope.schema.json"),
    "utf8",
  ),
) as {
  $defs: {
    RuntimeDiagnostics: Record<string, unknown>;
  };
};

const runtimeTypes = ["codex", "claude", "pi", "antigravity"] as const;

function diagnosticsFrame(count: number) {
  return {
    type: "runner.runtime_diagnostics",
    protocol_version: "2",
    runner_id: "runner-1",
    sent_at: "2026-12-05T00:00:00.000Z",
    revision: 1,
    runtime_diagnostics: Array.from({ length: count }, (_, index) => ({
      type: runtimeTypes[index % runtimeTypes.length],
      status: "not_installed",
      protocol: "acp",
      checked_at: "2026-12-05T00:00:00.000Z",
      models: [],
    })),
  };
}

function extendedSnapshotFrame() {
  const { runtime_diagnostics, ...diagnostics } = diagnosticsFrame(4);
  return {
    ...diagnostics,
    type: "runner.extended_runtime_snapshot",
    connection_epoch: 1,
    runtime_diagnostics,
    agent_runners: [],
    active_operations: [],
  };
}

function activeOperation() {
  return {
    protocol_version: "2",
    host_access: "trusted",
    execution_context_key: "context-1",
    runtime_instance_id: "runtime-1",
    context_view_ref: { view_digest: "a".repeat(64) },
    tenant_id: "tenant-1",
    registration_id: "registration-1",
    assignment_revision: 1,
    runner_id: "runner-1",
    agent_id: "agent-1",
    operation_id: "operation-1",
    connection_epoch: 1,
    runner_revision: 1,
    generation: 1,
    execution_lease_id: "lease-1",
    workspace_grant_id: "grant-1",
    runtime_type: "codex",
    kind: "run.start",
    last_emitted_seq: 1,
    last_acked_seq: 0,
  };
}

function agentRunner(agentId = "agent-1") {
  return {
    runner_id: "runner-1",
    tenant_id: "tenant-1",
    agent_id: agentId,
    runner_revision: 1,
    state: "removed",
  };
}

describe("Runner Gateway runtime diagnostics contract", () => {
  it("bounds diagnostics to the supported Runtime count", () => {
    expect(schema.$defs.RuntimeDiagnostics).toMatchObject({
      minItems: 1,
      maxItems: 4,
    });
  });

  it("accepts all four Runtime diagnostics", () => {
    expect(parseDaemonToAgentEnvelope(diagnosticsFrame(4))).toMatchObject({
      type: "runner.runtime_diagnostics",
    });
  });

  it("rejects empty and oversized Runtime diagnostic arrays", () => {
    expect(() => parseDaemonToAgentEnvelope(diagnosticsFrame(0))).toThrow(
      /minItems|fewer than 1/,
    );
    expect(() => parseDaemonToAgentEnvelope(diagnosticsFrame(5))).toThrow(
      /maxItems|more than 4/,
    );
  });

  it("accepts a post-welcome extended Runtime snapshot", () => {
    expect(parseDaemonToAgentEnvelope(extendedSnapshotFrame())).toMatchObject({
      type: "runner.extended_runtime_snapshot",
      connection_epoch: 1,
      agent_runners: [],
      active_operations: [],
    });
  });

  it("accepts an extended snapshot before any Runtime is installed", () => {
    const frame = extendedSnapshotFrame() as Record<string, unknown>;
    frame.runtime_diagnostics = [];
    expect(parseDaemonToAgentEnvelope(frame)).toMatchObject({
      type: "runner.extended_runtime_snapshot",
      runtime_diagnostics: [],
    });
  });

  it("rejects an extended snapshot active Operation for another Runner", () => {
    const frame = extendedSnapshotFrame() as Record<string, unknown>;
    frame.active_operations = [{ ...activeOperation(), runner_id: "runner-2" }];
    expect(() => parseDaemonToAgentEnvelope(frame)).toThrow(
      /active operation runner_id does not match/,
    );
  });

  it("rejects an extended snapshot Agent Runner for another Runner", () => {
    const frame = extendedSnapshotFrame() as Record<string, unknown>;
    frame.agent_runners = [{ ...agentRunner(), runner_id: "runner-2" }];
    expect(() => parseDaemonToAgentEnvelope(frame)).toThrow(
      /Agent Runner snapshot runner_id does not match/,
    );
  });

  it("rejects duplicate Agent Runner identities in an extended snapshot", () => {
    const frame = extendedSnapshotFrame() as Record<string, unknown>;
    frame.agent_runners = [agentRunner(), agentRunner()];
    expect(() => parseDaemonToAgentEnvelope(frame)).toThrow(
      /duplicate tenant and agent identity/,
    );
  });

  it("rejects an extended snapshot acknowledgement ahead of its emission", () => {
    const frame = extendedSnapshotFrame() as Record<string, unknown>;
    frame.active_operations = [
      { ...activeOperation(), last_emitted_seq: 1, last_acked_seq: 2 },
    ];
    expect(() => parseDaemonToAgentEnvelope(frame)).toThrow(
      /last_acked_seq exceeds last_emitted_seq/,
    );
  });

  it("rejects an extended snapshot without its retained state", () => {
    const frame = extendedSnapshotFrame() as Record<string, unknown>;
    delete frame.agent_runners;
    expect(() => parseDaemonToAgentEnvelope(frame)).toThrow(/agent_runners/);
  });

  it("carries the negotiated windows_git_bash state on an extended snapshot", () => {
    for (const windows_git_bash of [true, false]) {
      const frame = extendedSnapshotFrame() as Record<string, unknown>;
      frame.windows_git_bash = windows_git_bash;
      expect(parseDaemonToAgentEnvelope(frame)).toMatchObject({
        type: "runner.extended_runtime_snapshot",
        windows_git_bash,
      });
    }
  });

  it("rejects a non-boolean windows_git_bash on an extended snapshot", () => {
    const frame = extendedSnapshotFrame() as Record<string, unknown>;
    frame.windows_git_bash = "yes";
    expect(() => parseDaemonToAgentEnvelope(frame)).toThrow(/windows_git_bash/);
  });
});
