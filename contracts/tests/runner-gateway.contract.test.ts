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
    LocalTtsVoice: { properties: Record<string, unknown> };
  };
};

const runtimeTypes = [
  "codex",
  "claude",
  "pi",
  "antigravity",
  "dsh",
  "zcode",
  "stepcode",
] as const;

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
  const { runtime_diagnostics, ...diagnostics } = diagnosticsFrame(7);
  return {
    ...diagnostics,
    type: "runner.extended_runtime_snapshot",
    connection_epoch: 1,
    runtime_diagnostics,
    agent_runners: [],
    active_operations: [],
  };
}

describe("Runner Gateway runtime diagnostics contract", () => {
  it("bounds diagnostics to the supported Runtime count", () => {
    expect(schema.$defs.RuntimeDiagnostics).toMatchObject({
      minItems: 1,
      maxItems: 7,
    });
  });

  it("keeps RunnerHello fields out of LocalTtsVoice", () => {
    expect(Object.keys(schema.$defs.LocalTtsVoice.properties).sort()).toEqual([
      "gender",
      "id",
      "is_clone",
      "language",
      "name",
    ]);
  });

  it("accepts all seven Runtime diagnostics", () => {
    expect(parseDaemonToAgentEnvelope(diagnosticsFrame(7))).toMatchObject({
      type: "runner.runtime_diagnostics",
    });
  });

  it("rejects empty and oversized Runtime diagnostic arrays", () => {
    expect(() => parseDaemonToAgentEnvelope(diagnosticsFrame(0))).toThrow(
      /minItems|fewer than 1/,
    );
    expect(() => parseDaemonToAgentEnvelope(diagnosticsFrame(8))).toThrow(
      /maxItems|more than 7/,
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

  it("rejects an extended snapshot without its retained state", () => {
    const frame = extendedSnapshotFrame() as Record<string, unknown>;
    delete frame.agent_runners;
    expect(() => parseDaemonToAgentEnvelope(frame)).toThrow(/agent_runners/);
  });
});
