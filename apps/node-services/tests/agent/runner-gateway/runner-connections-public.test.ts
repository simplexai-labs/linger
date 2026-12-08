import { testComputerRelease } from "../test-support/runner-gateway.js";
import { computerTargetRelease } from "../../../src/agent/runner-gateway/computer-release.js";
import { describe, expect, it, vi } from "vitest";
import type {
  AgentRunnerSnapshot,
  AgentToDaemonEnvelope,
  OperationStart,
  RunnerHello,
} from "@linger/wire-contracts/runner-gateway/types";
import {
  FIRST_EXTENDED_LOCAL_RUNTIMES_COMPUTER_VERSION,
  isComputerVersionAtLeast,
  LocalComputerOfflineError,
  MINIMUM_CURRENT_COMPUTER_VERSION,
} from "../../../src/agent/runner-gateway/local-computer-management.js";
import {
  RunnerDaemonIdentityInUseError,
  RunnerGateway,
  RunnerUpgradeRequiredError,
  type RunnerGatewayConnection,
} from "../../../src/agent/runner-gateway/runner-gateway.js";
import { createTeamHubLocalComputerRegistry } from "../../../src/agent/runner-gateway/local-computer-registry.js";
import {
  createTestRunnerGateway,
  testRegistrationId,
  testRegistryOf,
} from "../test-support/runner-gateway.js";
import { TeamHubRuntimeStateError } from "../../../src/agent/executor/teamhub-runtime-state-client.js";
import { renderStaticPrefixBundle } from "../../../src/agent/prompt/index.js";
import { runtimeDiagnostics } from "./runtime-diagnostics-fixture.js";

import {
  hello,
  contextHello,
  authenticatedPrincipal,
  RecordingPeer,
  defaultAgentPlacement,
  orphanActiveOperation,
  localContextViewIdentity,
  acknowledgeEnsuredAgent,
  acknowledgeRemovedAgent,
  acceptReadyConnection,
  sendExtendedRuntimeSnapshot,
  BlockingWelcomePeer,
  sessionTarget,
  runTarget,
  contextRunTarget,
  event,
  sequenceIds,
  waitFor,
  placeAgent,
  settledWithTimers,
  TestDeferred,
} from "./runner-gateway-fixtures.js";

class BlockingRegistrationSnapshotPeer extends RecordingPeer {
  readonly snapshotStarted = new TestDeferred();
  readonly releaseSnapshot = new TestDeferred();
  private registrationSnapshotCount = 0;

  override async send(envelope: AgentToDaemonEnvelope): Promise<void> {
    await super.send(envelope);
    if (
      envelope.type === "runtime.registration.snapshot" &&
      ++this.registrationSnapshotCount === 2
    ) {
      this.snapshotStarted.resolve(undefined);
      await this.releaseSnapshot.promise;
    }
  }
}

describe("RunnerGateway", () => {
  it("answers an outdated Computer only with the release to update to", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    const touch = vi.spyOn(testRegistryOf(gateway), "touch");
    const welcome = await gateway.acceptOutdatedComputer(
      authenticatedPrincipal(),
      { protocolVersion: "1.2", daemonVersion: "0.42.0" },
    );
    expect(welcome).toMatchObject({
      type: "runner.welcome",
      protocol_version: "1.2",
      runner_id: "runner-local",
      reconcile_operation_ids: [],
      target_release: computerTargetRelease(testComputerRelease),
    });
    expect(touch).toHaveBeenCalledWith(
      "runner-local",
      expect.objectContaining({
        status: "offline",
        daemonVersion: "0.42.0",
        recommendedVersion: testComputerRelease.version,
      }),
    );
    expect(gateway.isLocalComputerExecutionReady("runner-local")).toBe(false);
    await expect(gateway.startOperation(runTarget())).rejects.toThrow();
  });

  it("has no update answer when this image ships no Computer release", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      computerRelease: undefined,
    });
    await expect(
      gateway.acceptOutdatedComputer(authenticatedPrincipal(), {
        protocolVersion: "1.2",
        daemonVersion: "0.42.0",
      }),
    ).rejects.toBeInstanceOf(RunnerUpgradeRequiredError);
  });

  it("refuses a release below the current floor as a Runner connection", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    await expect(
      gateway.acceptConnection(
        authenticatedPrincipal(),
        { ...hello(), daemon_version: "0.42.0" },
        new RecordingPeer(),
      ),
    ).rejects.toBeInstanceOf(RunnerUpgradeRequiredError);
  });

  it("waits for the extended snapshot before reconciling a retained Pi Runner", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    const placement = defaultAgentPlacement({
      runtime: { type: "pi" },
      registrationId: testRegistrationId("pi"),
    });
    placeAgent(gateway, placement);
    const legacyHello: RunnerHello = {
      ...hello(),
      daemon_version: "0.77.0",
      runtimes: ["codex"],
      runtime_diagnostics: runtimeDiagnostics({ ready: ["codex"] }),
    };
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      legacyHello,
      peer,
    );
    expect(
      peer.sent.filter(
        (command) =>
          command.type === "agent_runner.ensure" &&
          command.runtime.type === "pi",
      ),
    ).toHaveLength(0);
    const retained: AgentRunnerSnapshot = {
      runner_id: "runner-local",
      tenant_id: "tenant-acme",
      agent_id: placement.agentId,
      runner_revision: 2,
      state: "ready",
      runtime: { type: "pi" },
      workspace_grant_id: placement.workspaceGrantId,
      runner_pid: 303,
      registration_id: placement.registrationId,
      assignment_revision: placement.assignmentRevision,
    };
    await sendExtendedRuntimeSnapshot(connection, peer, {
      ...legacyHello,
      runtimes: ["codex", "pi"],
      runtime_diagnostics: runtimeDiagnostics({ ready: ["codex", "pi"] }),
      agent_runners: [retained],
    });
    await vi.waitFor(() => {
      expect(
        peer.sent.filter(
          (command) =>
            command.type === "agent_runner.ensure" &&
            command.runtime.type === "pi",
        ),
      ).toHaveLength(0);
    });
    connection.disconnect();
  });

  it("defers every current Computer until the extended snapshot arrives", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    placeAgent(gateway, defaultAgentPlacement());
    const value: RunnerHello = {
      ...hello(),
      daemon_version: "0.77.0",
    };
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      value,
      peer,
    );
    expect(gateway.isLocalComputerExecutionReady("runner-local")).toBe(false);
    expect(
      peer.sent.filter((command) => command.type === "agent_runner.ensure"),
    ).toHaveLength(0);

    await sendExtendedRuntimeSnapshot(connection, peer, value);
    expect(
      peer.sent.filter((command) => command.type === "agent_runner.ensure"),
    ).toHaveLength(1);
    await acknowledgeEnsuredAgent(connection, peer);
    expect(gateway.isLocalComputerExecutionReady("runner-local")).toBe(true);
    connection.disconnect();
  });

  it("reconciles a Computer 0.76.0 from its hello without an extended Runtime snapshot", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    placeAgent(gateway, defaultAgentPlacement());
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      { ...hello(), daemon_version: "0.76.0" },
      peer,
    );
    expect(gateway.isLocalComputerExecutionReady("runner-local")).toBe(false);
    expect(
      peer.sent.filter((command) => command.type === "agent_runner.ensure"),
    ).toHaveLength(1);
    await acknowledgeEnsuredAgent(connection, peer);
    expect(gateway.isLocalComputerExecutionReady("runner-local")).toBe(true);
    connection.disconnect();
  });

  it("waits for the initial snapshot before ensuring a live Agent Runner", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    const placement = defaultAgentPlacement({
      workspaceGrantId: "grant-owner",
    });
    placeAgent(gateway, placement);
    const value: RunnerHello = {
      ...contextHello(),
      daemon_version: "0.77.0",
    };
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      value,
      peer,
    );
    const readiness = gateway.ensureReadyLocalAgentRunner({
      placement: {
        type: "local",
        tenantId: placement.tenantId,
        ownerActorId: "actor-alice",
        computerId: placement.computerId,
        runtimeType: "codex",
        workspaceGrantId: placement.workspaceGrantId,
        assignmentRevision: placement.assignmentRevision,
      },
      modelId: "codex-default",
      agentId: placement.agentId,
    });
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(
      peer.sent.filter((command) => command.type === "agent_runner.ensure"),
    ).toHaveLength(0);

    await sendExtendedRuntimeSnapshot(connection, peer, value);
    await vi.waitFor(() => {
      expect(
        peer.sent.filter((command) => command.type === "agent_runner.ensure"),
      ).toHaveLength(1);
    });
    const command = peer.sent.find(
      (candidate) => candidate.type === "agent_runner.ensure",
    );
    if (command?.type !== "agent_runner.ensure")
      throw new Error("Expected ensure");
    await acknowledgeEnsuredAgent(connection, peer);
    await expect(readiness).resolves.toBe(command.runner_revision);
    connection.disconnect();
  });

  it("rejects a pre-snapshot Agent Runner wait when the connection disconnects", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    const placement = defaultAgentPlacement();
    placeAgent(gateway, placement);
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      { ...hello(), daemon_version: "0.77.0" },
      new RecordingPeer(),
    );
    const readiness = gateway.ensureReadyLocalAgentRunner({
      placement: {
        type: "local",
        tenantId: placement.tenantId,
        ownerActorId: "actor-alice",
        computerId: placement.computerId,
        runtimeType: "codex",
        workspaceGrantId: placement.workspaceGrantId,
        assignmentRevision: placement.assignmentRevision,
      },
      modelId: "codex-default",
      agentId: placement.agentId,
    });
    connection.disconnect();
    await expect(readiness).rejects.toBeInstanceOf(LocalComputerOfflineError);
  });

  it("times out a pre-snapshot Agent Runner wait when no snapshot arrives", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      localComputerReconnectWaitMs: 50,
    });
    const placement = defaultAgentPlacement({
      workspaceGrantId: "grant-owner",
    });
    placeAgent(gateway, placement);
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      { ...contextHello(), daemon_version: "0.77.0" },
      new RecordingPeer(),
    );
    const readiness = gateway.ensureReadyLocalAgentRunner({
      placement: {
        type: "local",
        tenantId: placement.tenantId,
        ownerActorId: "actor-alice",
        computerId: placement.computerId,
        runtimeType: "codex",
        workspaceGrantId: placement.workspaceGrantId,
        assignmentRevision: placement.assignmentRevision,
      },
      modelId: "codex-default",
      agentId: placement.agentId,
    });
    await expect(readiness).rejects.toThrow(
      "did not start before the deadline",
    );
    connection.disconnect();
  });

  it("uses live placements when a pre-snapshot deletion removes a retained Runner", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    const placement = defaultAgentPlacement();
    placeAgent(gateway, placement);
    const value: RunnerHello = {
      ...hello(),
      daemon_version: "0.77.0",
    };
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      value,
      peer,
    );
    await gateway.finalizeDeletedLocalAgentRunner(placement.agentId);
    const retained: AgentRunnerSnapshot = {
      runner_id: "runner-local",
      tenant_id: "tenant-acme",
      agent_id: placement.agentId,
      runner_revision: 2,
      state: "ready",
      runtime: { type: "codex" },
      workspace_grant_id: placement.workspaceGrantId,
      runner_pid: 303,
      registration_id: placement.registrationId,
      assignment_revision: placement.assignmentRevision,
    };
    await sendExtendedRuntimeSnapshot(connection, peer, {
      ...value,
      agent_runners: [retained],
    });
    expect(
      peer.sent.filter(
        (command) =>
          command.type === "agent_runner.ensure" &&
          command.agent_id === placement.agentId,
      ),
    ).toHaveLength(0);
    expect(
      peer.sent.filter(
        (command) =>
          command.type === "agent_runner.remove" &&
          command.agent_id === placement.agentId,
      ),
    ).toHaveLength(1);
    await acknowledgeRemovedAgent(connection, peer);
    connection.disconnect();
  });

  it("rejects an extended Runtime snapshot from a pre-0.77 Computer", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    // 0.76.0 is main's release: it never sends the snapshot, and one sent in
    // its name is refused.
    const value: RunnerHello = { ...hello(), daemon_version: "0.76.0" };
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      value,
      peer,
    );
    await expect(
      sendExtendedRuntimeSnapshot(connection, peer, value),
    ).rejects.toThrow("not valid for this connection");
    connection.disconnect();
  });

  it("rejects a second extended Runtime snapshot on the same connection", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    const value: RunnerHello = {
      ...hello(),
      daemon_version: "0.77.0",
    };
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      value,
      peer,
    );
    await sendExtendedRuntimeSnapshot(connection, peer, value);
    await expect(
      sendExtendedRuntimeSnapshot(connection, peer, value),
    ).rejects.toThrow("not valid for this connection");
    connection.disconnect();
  });

  it("keeps a 0.77 Computer offline and fences a stale snapshot after diagnostics", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    placeAgent(
      gateway,
      defaultAgentPlacement({ workspaceGrantId: "grant-owner" }),
    );
    const value: RunnerHello = {
      ...contextHello(),
      daemon_version: "0.77.0",
    };
    const stalePeer = new BlockingRegistrationSnapshotPeer();
    const staleConnection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      value,
      stalePeer,
    );
    const staleReceive = expect(
      sendExtendedRuntimeSnapshot(staleConnection, stalePeer, value),
    ).rejects.toThrow("no longer current");
    await stalePeer.snapshotStarted.promise;
    expect(testRegistryOf(gateway).recorded("runner-local")?.status).toBe(
      "offline",
    );

    const replacementPeer = new RecordingPeer();
    const replacement = await gateway.acceptConnection(
      authenticatedPrincipal(),
      value,
      replacementPeer,
    );
    await sendExtendedRuntimeSnapshot(replacement, replacementPeer, value);
    expect(
      replacementPeer.sent.some(({ type }) => type === "agent_runner.ensure"),
    ).toBe(true);

    stalePeer.releaseSnapshot.resolve(undefined);
    await staleReceive;
    expect(
      stalePeer.sent.some(({ type }) =>
        ["agent_runner.ensure", "agent_runner.remove"].includes(type),
      ),
    ).toBe(false);
    await acknowledgeEnsuredAgent(replacement, replacementPeer);
    expect(
      gateway.readReadyLocalAgentRunnerRevision({
        agentId: "agent-reviewer",
        modelId: "codex-default",
        placement: {
          type: "local",
          tenantId: "tenant-acme",
          ownerActorId: "actor-alice",
          computerId: "runner-local",
          runtimeType: "codex",
          workspaceGrantId: "grant-owner",
          assignmentRevision: 1,
        },
      }),
    ).toBe(1);
    replacement.disconnect();
  });

  it("fences a stale diagnostics update before refreshing placements", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    placeAgent(gateway, defaultAgentPlacement());
    const value: RunnerHello = { ...hello(), daemon_version: "0.76.0" };
    const stalePeer = new BlockingRegistrationSnapshotPeer();
    const staleConnection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      value,
      stalePeer,
    );
    const staleReceive = expect(
      staleConnection.receive({
        type: "runner.runtime_diagnostics",
        protocol_version: "2",
        runner_id: value.runner_id,
        sent_at: "2026-07-29T00:00:15.000Z",
        revision: 2,
        runtime_diagnostics: runtimeDiagnostics({ ready: ["codex"] }),
      }),
    ).rejects.toThrow("no longer current");
    await stalePeer.snapshotStarted.promise;

    const replacementPeer = new RecordingPeer();
    const replacement = await gateway.acceptConnection(
      authenticatedPrincipal(),
      value,
      replacementPeer,
    );
    stalePeer.releaseSnapshot.resolve(undefined);
    await staleReceive;
    replacement.disconnect();
  });

  it.each(["agent_runners", "active_operations"] as const)(
    "rejects a snapshot whose %s exceed authenticated Tenant scope",
    async (field) => {
      const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
      const value: RunnerHello = {
        ...hello(),
        daemon_version: "0.77.0",
      };
      const peer = new RecordingPeer();
      const connection = await gateway.acceptConnection(
        authenticatedPrincipal(),
        value,
        peer,
      );
      const foreignRunner: AgentRunnerSnapshot = {
        runner_id: "runner-local",
        tenant_id: "tenant-other",
        agent_id: "agent-foreign",
        runner_revision: 1,
        state: "ready",
        runtime: { type: "pi" },
        workspace_grant_id: "grant-repo",
        runner_pid: 303,
        registration_id: testRegistrationId("pi"),
        assignment_revision: 1,
      };
      const snapshot =
        field === "agent_runners"
          ? { ...value, agent_runners: [foreignRunner] }
          : {
              ...value,
              active_operations: [
                { ...orphanActiveOperation(), tenant_id: "tenant-other" },
              ],
            };
      await expect(
        sendExtendedRuntimeSnapshot(connection, peer, snapshot),
      ).rejects.toThrow("Tenant scope");
      connection.disconnect();
    },
  );

  it("rejects a snapshot Agent Runner retained for another Computer", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    const value: RunnerHello = {
      ...hello(),
      daemon_version: "0.77.0",
    };
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      value,
      peer,
    );
    const foreignRunner: AgentRunnerSnapshot = {
      runner_id: "runner-other",
      tenant_id: "tenant-acme",
      agent_id: "agent-foreign",
      runner_revision: 1,
      state: "ready",
      runtime: { type: "pi" },
      workspace_grant_id: "grant-repo",
      runner_pid: 303,
      registration_id: testRegistrationId("pi"),
      assignment_revision: 1,
    };
    await expect(
      sendExtendedRuntimeSnapshot(connection, peer, {
        ...value,
        agent_runners: [foreignRunner],
      }),
    ).rejects.toThrow("Agent Runner snapshot runner_id does not match");
    connection.disconnect();
  });

  it("removes an extended Runner that disappeared while the Daemon was offline", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    const legacyHello: RunnerHello = {
      ...hello(),
      daemon_version: "0.77.0",
      runtimes: ["codex"],
      runtime_diagnostics: runtimeDiagnostics({ ready: ["codex"] }),
    };
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      legacyHello,
      peer,
    );
    const retained: AgentRunnerSnapshot = {
      runner_id: "runner-local",
      tenant_id: "tenant-acme",
      agent_id: "agent-deleted",
      runner_revision: 2,
      state: "ready",
      runtime: { type: "claude" },
      workspace_grant_id: "grant-repo",
      runner_pid: 303,
      registration_id: testRegistrationId("claude"),
      assignment_revision: 1,
    };
    await sendExtendedRuntimeSnapshot(connection, peer, {
      ...legacyHello,
      runtimes: ["codex", "claude"],
      runtime_diagnostics: runtimeDiagnostics({ ready: ["codex", "claude"] }),
      agent_runners: [retained],
      active_operations: [orphanActiveOperation()],
    });
    await vi.waitFor(() => {
      expect(
        peer.sent.filter(
          (command) =>
            command.type === "agent_runner.remove" &&
            command.agent_id === "agent-deleted",
        ),
      ).toHaveLength(1);
    });
    await acknowledgeRemovedAgent(connection, peer);
    await vi.waitFor(() => {
      expect(
        peer.sent.filter(
          (command) =>
            command.type === "cancel" &&
            command.target === "operation" &&
            command.operation_id === "operation-orphan",
        ),
      ).toHaveLength(1);
    });
    connection.disconnect();
  });

  it.each([
    [MINIMUM_CURRENT_COMPUTER_VERSION, true],
    ["dev", true],
  ])(
    "prepares durable empty sessions on a current release (%s)",
    async (daemonVersion, supported) => {
      const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 60_000 });
      const peer = new RecordingPeer();
      let connection: RunnerGatewayConnection | undefined;
      try {
        expect(gateway.supportsDurableCodexSession("runner-local")).toBe(false);
        const value: RunnerHello = {
          ...hello(),
          daemon_version: daemonVersion,
          capabilities: [...hello().capabilities],
        };
        connection = await gateway.acceptConnection(
          authenticatedPrincipal(),
          value,
          peer,
        );
        if (
          isComputerVersionAtLeast(
            daemonVersion,
            FIRST_EXTENDED_LOCAL_RUNTIMES_COMPUTER_VERSION,
          )
        ) {
          await sendExtendedRuntimeSnapshot(connection, peer, value);
        }
        expect(gateway.supportsDurableCodexSession("runner-local")).toBe(
          supported,
        );
        connection.disconnect();
        expect(gateway.supportsDurableCodexSession("runner-local")).toBe(false);
      } finally {
        connection?.disconnect();
      }
    },
  );

  it("requires current ready authentication before preparing a durable session", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 60_000 });
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      {
        ...hello(),
        daemon_version: MINIMUM_CURRENT_COMPUTER_VERSION,
        runtime_diagnostics: runtimeDiagnostics({
          authenticationRequired: ["codex"],
          ready: [],
        }),
      },
      new RecordingPeer(),
    );
    try {
      expect(gateway.supportsDurableCodexSession("runner-local")).toBe(false);
      await connection.receive({
        type: "runner.runtime_diagnostics",
        protocol_version: "2",
        runner_id: "runner-local",
        sent_at: "2026-07-29T00:00:15.000Z",
        revision: 2,
        runtime_diagnostics: runtimeDiagnostics(),
      });
      expect(gateway.supportsDurableCodexSession("runner-local")).toBe(true);
      await connection.receive({
        type: "runner.runtime_diagnostics",
        protocol_version: "2",
        runner_id: "runner-local",
        sent_at: "2026-07-29T00:00:30.000Z",
        revision: 3,
        runtime_diagnostics: runtimeDiagnostics({
          authenticationRequired: ["codex"],
          ready: [],
        }),
      });
      expect(gateway.supportsDurableCodexSession("runner-local")).toBe(false);
    } finally {
      connection.disconnect();
    }
  });

  it("admits no Computer until the Agent Service epoch starts, then ensures its placed Agents", async () => {
    const gateway = createTestRunnerGateway({ openConnectionsLater: true });
    placeAgent(gateway, defaultAgentPlacement());
    await expect(
      gateway.acceptConnection(
        authenticatedPrincipal(),
        hello(),
        new RecordingPeer(),
      ),
    ).rejects.toThrow("Agent Service is starting");
    gateway.openConnections();
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      hello(),
      peer,
    );
    expect(peer.sent).toContainEqual(
      expect.objectContaining({
        type: "agent_runner.ensure",
        agent_id: "agent-reviewer",
        runner_revision: 1,
        registration_id: testRegistrationId("codex"),
      }),
    );
    connection.disconnect();
  });

  it("registers a Runtime that first appears in a diagnostics update", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 60_000 });
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      {
        ...hello(),
        runtime_registrations: [
          {
            tenant_id: "tenant-acme",
            owner_actor_id: "actor-alice",
            provider_type: "codex",
            status: "online",
            revision: 1,
            capabilities: ["turn"],
            runtime_diagnostics: { status: "ready" },
          },
        ],
      },
      peer,
    );
    try {
      // The Computer left Antigravity out until agy was installed.
      await connection.receive({
        type: "runner.runtime_diagnostics",
        protocol_version: "2",
        runner_id: "runner-local",
        sent_at: "2026-07-29T00:00:15.000Z",
        revision: 2,
        runtime_diagnostics: runtimeDiagnostics({
          ready: ["codex", "antigravity"],
        }),
      });
      const registrations = peer.registrationSnapshots.at(-1)!.registrations;
      expect(
        registrations.find(
          ({ registration_id }) =>
            registration_id === testRegistrationId("antigravity"),
        ),
      ).toMatchObject({
        observation: {
          tenant_id: "tenant-acme",
          owner_actor_id: "actor-alice",
          provider_type: "antigravity",
          status: "online",
          revision: 2,
          capabilities: ["turn"],
        },
      });
      expect(
        registrations.filter(
          ({ observation }) => observation.provider_type === "codex",
        ),
      ).toHaveLength(1);
    } finally {
      connection.disconnect();
    }
  });

  it("records a Runtime update at the Gateway's time, not the Computer's", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 60_000 });
    const touch = vi.spyOn(testRegistryOf(gateway), "touch");
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      hello(),
      new RecordingPeer(),
    );
    try {
      const before = Date.now();
      // A Computer whose clock runs behind stamps an older time than the
      // Gateway's last heartbeat, which TeamHub would ignore.
      await connection.receive({
        type: "runner.runtime_diagnostics",
        protocol_version: "2",
        runner_id: "runner-local",
        sent_at: "2001-01-01T00:00:00.000Z",
        revision: 2,
        runtime_diagnostics: runtimeDiagnostics({
          ready: ["codex", "antigravity"],
        }),
      });
      const recorded = touch.mock.calls
        .map(([, update]) => update)
        .filter((update) => update.runtimeDiagnostics !== undefined)
        .at(-1);
      expect(Date.parse(recorded?.seenAt ?? "")).toBeGreaterThanOrEqual(before);
    } finally {
      connection.disconnect();
    }
  });

  it("proves the Daemon Identity and names Runtime Registrations on every hello", async () => {
    const verify = vi.fn();
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      computerDaemonIdentityVerifier: { verify },
    });
    const value: RunnerHello = {
      ...hello(),
      runtime_registrations: [
        {
          tenant_id: "tenant-acme",
          owner_actor_id: "actor-alice",
          provider_type: "codex",
          status: "online",
          revision: 1,
          capabilities: ["turn"],
          runtime_diagnostics: { status: "ready" },
        },
      ],
    };
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      value,
      peer,
    );

    expect(verify).toHaveBeenCalledWith({
      computerId: "runner-local",
      hello: value,
    });
    expect(peer.registrationSnapshots).toMatchObject([
      {
        runner_id: "runner-local",
        registrations: [{ registration_id: testRegistrationId("codex") }],
      },
    ]);
    const snapshot = peer.registrationSnapshots[0]!;
    await expect(
      connection.receive({
        type: "runtime.registration.observed",
        protocol_version: snapshot.protocol_version,
        command_id: snapshot.command_id,
        runner_id: snapshot.runner_id,
        connection_epoch: snapshot.connection_epoch,
        observed_count: 1,
      }),
    ).resolves.toBeUndefined();
    await expect(
      connection.receive({
        type: "runner.runtime_diagnostics",
        protocol_version: "2",
        runner_id: "runner-local",
        sent_at: "2026-07-29T00:00:15.000Z",
        revision: 2,
        runtime_diagnostics: runtimeDiagnostics({
          authenticationRequired: ["codex"],
          ready: [],
        }),
      }),
    ).resolves.toBeUndefined();
    expect(peer.registrationSnapshots[1]).toMatchObject({
      registrations: [
        {
          registration_id: testRegistrationId("codex"),
          observation: {
            revision: 2,
            runtime_diagnostics: { status: "authentication_required" },
          },
        },
      ],
    });
    connection.disconnect();
  });

  it("advances registration revisions monotonically when diagnostics carry a lower revision than hello", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 60_000 });
    const peer = new RecordingPeer();
    const initialClockRevision = 1_760_000_000_000;
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      {
        ...hello(),
        runtimes: ["codex"],
        runtime_diagnostics: runtimeDiagnostics({ ready: ["codex"] }),
        runtime_registrations: [
          {
            tenant_id: "tenant-acme",
            owner_actor_id: "actor-alice",
            provider_type: "codex",
            status: "online",
            revision: initialClockRevision,
            capabilities: ["turn"],
            runtime_diagnostics: { status: "ready" },
          },
          {
            tenant_id: "tenant-acme",
            owner_actor_id: "actor-alice",
            provider_type: "pi",
            status: "unavailable",
            revision: initialClockRevision,
            capabilities: [],
            runtime_diagnostics: { status: "not_installed" },
          },
        ],
      },
      peer,
    );
    try {
      await connection.receive({
        type: "runner.runtime_diagnostics",
        protocol_version: "2",
        runner_id: "runner-local",
        sent_at: "2026-07-29T00:00:15.000Z",
        revision: 2,
        runtime_diagnostics: runtimeDiagnostics({ ready: ["codex", "pi"] }),
      });
      const firstUpdate = peer.registrationSnapshots.at(-1)!.registrations;
      expect(
        firstUpdate.find(
          ({ registration_id }) => registration_id === testRegistrationId("pi"),
        ),
      ).toMatchObject({
        observation: {
          provider_type: "pi",
          status: "online",
          revision: initialClockRevision + 1,
          capabilities: ["turn"],
        },
      });
      expect(
        firstUpdate.find(
          ({ registration_id }) =>
            registration_id === testRegistrationId("codex"),
        ),
      ).toMatchObject({
        observation: {
          provider_type: "codex",
          status: "online",
          revision: initialClockRevision + 1,
        },
      });

      await connection.receive({
        type: "runner.runtime_diagnostics",
        protocol_version: "2",
        runner_id: "runner-local",
        sent_at: "2026-07-29T00:00:30.000Z",
        revision: 3,
        runtime_diagnostics: runtimeDiagnostics({
          ready: ["codex"],
          authenticationRequired: ["pi"],
        }),
      });
      const secondUpdate = peer.registrationSnapshots.at(-1)!.registrations;
      expect(
        secondUpdate.find(
          ({ registration_id }) => registration_id === testRegistrationId("pi"),
        ),
      ).toMatchObject({
        observation: {
          provider_type: "pi",
          status: "online",
          revision: initialClockRevision + 2,
        },
      });
    } finally {
      connection.disconnect();
    }
  });

  it("accepts a receipt for a snapshot that a newer snapshot overtook", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      hello(),
      peer,
    );
    await connection.receive({
      type: "runner.runtime_diagnostics",
      protocol_version: "2",
      runner_id: "runner-local",
      sent_at: "2026-07-29T00:00:15.000Z",
      revision: 2,
      runtime_diagnostics: runtimeDiagnostics({
        authenticationRequired: ["codex"],
        ready: [],
      }),
    });
    expect(peer.registrationSnapshots).toHaveLength(2);
    const receipt = (snapshot: (typeof peer.registrationSnapshots)[number]) =>
      connection.receive({
        type: "runtime.registration.observed",
        protocol_version: snapshot.protocol_version,
        command_id: snapshot.command_id,
        runner_id: snapshot.runner_id,
        connection_epoch: snapshot.connection_epoch,
        observed_count: 1,
      });
    // The Daemon acknowledges the first snapshot after the second was sent.
    await expect(
      receipt(peer.registrationSnapshots[0]!),
    ).resolves.toBeUndefined();
    await expect(
      receipt(peer.registrationSnapshots[1]!),
    ).resolves.toBeUndefined();
    // A receipt for a snapshot never sent, or sent twice, is still a violation.
    await expect(receipt(peer.registrationSnapshots[0]!)).rejects.toThrow(
      "Local Runtime Registration receipt identity mismatch",
    );
    expect(peer.closed).toContainEqual({
      code: 1002,
      reason: "Runner protocol violation",
    });
  });

  it("omits target_release when this image ships no Computer release", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      computerRelease: undefined,
    });
    const peer = new RecordingPeer();
    await acceptReadyConnection(gateway, peer, {
      ...hello(),
      capabilities: [...hello().capabilities],
    });
    expect(peer.sent[0]).toMatchObject({ type: "runner.welcome" });
    expect(peer.sent[0]).not.toHaveProperty("target_release");
  });

  it("settles Local waiters when the Computer disconnect write fails", async () => {
    const gateway = createTestRunnerGateway();
    const computerRegistry = testRegistryOf(gateway);
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      {
        ...hello(),
        capabilities: [...hello().capabilities],
      },
      peer,
    );
    const controller = new AbortController();
    const scanning = gateway
      .scanLocalSkills({
        tenantId: "tenant-acme",
        ownerActorId: "actor-alice",
        computerId: "runner-local",
        commandId: "disconnect-skill-scan-command",
        scanId: "disconnect-skill-scan",
        runtimeType: "codex",
        expiresAt: "2099-08-17T09:10:00.000Z",
        signal: controller.signal,
      })
      .catch((error: unknown) => error);
    const disconnect = vi
      .spyOn(computerRegistry, "touch")
      .mockRejectedValue(new LocalComputerOfflineError());
    try {
      expect(() => connection.disconnect()).not.toThrow();
      expect(disconnect).toHaveBeenCalledTimes(1);
      await expect(scanning).resolves.toBeInstanceOf(LocalComputerOfflineError);
      expect(() => connection.disconnect()).not.toThrow();
      expect(disconnect).toHaveBeenCalledTimes(1);
    } finally {
      controller.abort();
      disconnect.mockRestore();
      connection.disconnect();
      await scanning;
    }
  });

  it("keeps an online Computer online while peer close synchronously disconnects the replaced connection", async () => {
    const gateway = createTestRunnerGateway();
    const placement = defaultAgentPlacement({
      workspaceGrantId: "grant-owner",
    });
    const firstPeer = new RecordingPeer();
    const first = await acceptReadyConnection(
      gateway,
      firstPeer,
      contextHello(),
      placement,
    );
    firstPeer.onClose = () => first.disconnect();

    const secondPeer = new RecordingPeer();
    const second = await gateway.acceptConnection(
      authenticatedPrincipal(),
      contextHello(),
      secondPeer,
    );

    expect(firstPeer.closed).toEqual([
      { code: 1012, reason: "Runner connection replaced" },
    ]);
    first.disconnect();
    await acknowledgeEnsuredAgent(second, secondPeer);
    second.disconnect();
  });

  it("requires explicit Tenant-owner claims from the authenticated principal", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });

    await expect(
      gateway.acceptConnection(
        {
          runnerId: "runner-local",
          credentialGeneration: 0,
          tenantOwners: [{ tenantId: "tenant-acme", ownerActorId: "" }],
        },
        hello(),
        new RecordingPeer(),
      ),
    ).rejects.toThrow("Authenticated Runner principal is invalid");
  });

  it("persists Computer liveness on heartbeat rather than every operation frame", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      createId: sequenceIds(),
    });
    const touch = vi.spyOn(testRegistryOf(gateway), "touch");
    const peer = new RecordingPeer();
    const connection = await acceptReadyConnection(gateway, peer);
    touch.mockClear();

    const operation = await gateway.startOperation(sessionTarget());
    const start = peer.sent[1] as OperationStart;
    await connection.receive(
      event(start, 1, {
        type: "operation.accepted",
        command_id: start.command_id,
        runner_pid: 100,
      }),
    );
    expect(touch).not.toHaveBeenCalled();

    await connection.receive({
      type: "runner.heartbeat",
      protocol_version: "2",
      runner_id: "runner-local",
      sent_at: "2026-07-29T00:00:01.000Z",
      active_operation_ids: [start.operation_id],
    });
    expect(touch).toHaveBeenCalledTimes(1);

    await connection.receive(
      event(start, 2, {
        type: "operation.completed",
        result: {
          type: "run",
          final_response: "",
          session: { thread_id: "thread-1" },
        },
      }),
    );
    await expect(operation.result).resolves.toMatchObject({ type: "run" });
    expect(touch).toHaveBeenCalledTimes(1);
  });

  it("writes Computer liveness at most every 20 seconds of heartbeats", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 60_000,
      createId: sequenceIds(),
    });
    const touch = vi.spyOn(testRegistryOf(gateway), "touch");
    const connection = await acceptReadyConnection(
      gateway,
      new RecordingPeer(),
    );
    touch.mockClear();
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      for (let second = 0; second <= 40; second += 5) {
        await connection.receive({
          type: "runner.heartbeat",
          protocol_version: "2",
          runner_id: "runner-local",
          sent_at: new Date().toISOString(),
          active_operation_ids: [],
        });
        vi.advanceTimersByTime(5_000);
      }
    } finally {
      vi.useRealTimers();
      connection.disconnect();
    }
    // Heartbeats at 0..40s write at 0s, 20s and 40s.
    expect(
      touch.mock.calls.filter(([, write]) => write.status === "online"),
    ).toHaveLength(3);
  });

  it("keeps the Runner connected when a heartbeat liveness write fails transiently but disconnects a removed Computer", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      createId: sequenceIds(),
    });
    const touch = vi.spyOn(testRegistryOf(gateway), "touch");
    const peer = new RecordingPeer();
    const connection = await acceptReadyConnection(gateway, peer);
    touch.mockClear();
    const heartbeat = () =>
      connection.receive({
        type: "runner.heartbeat",
        protocol_version: "2",
        runner_id: "runner-local",
        sent_at: "2026-07-29T00:00:01.000Z",
        active_operation_ids: [],
      });

    // A failed write is retried on the next heartbeat, not after 20 seconds.
    for (const error of [
      new TeamHubRuntimeStateError(503, "TeamHub unavailable"),
      new TeamHubRuntimeStateError(429, "TeamHub rate limited"),
      new TeamHubRuntimeStateError(null, "TeamHub request failed"),
    ]) {
      touch.mockRejectedValueOnce(error);
      await expect(heartbeat()).resolves.toBeUndefined();
    }
    expect(touch).toHaveBeenCalledTimes(3);
    expect(peer.closed).toEqual([]);

    touch.mockRejectedValueOnce(
      new TeamHubRuntimeStateError(404, "Local Computer not found"),
    );
    await expect(heartbeat()).rejects.toThrow("Local Computer not found");
    expect(peer.closed).toEqual([
      { code: 1011, reason: "Runner service failure" },
    ]);
  });

  it("rejects a reconnect that reports an Operation under another identity", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1000,
      createId: sequenceIds(),
    });
    const capableHello = contextHello();
    const peer = new RecordingPeer();
    const first = await acceptReadyConnection(
      gateway,
      peer,
      capableHello,
      defaultAgentPlacement({ workspaceGrantId: "grant-owner" }),
    );
    const context = localContextViewIdentity();
    const operation = await gateway.startOperation(
      contextRunTarget(context, []),
    );
    const start = peer.sent.at(-1);
    if (start?.type !== "operation.start") throw new Error("Expected start");
    await first.receive(
      event(start, 1, {
        type: "operation.accepted",
        command_id: start.command_id,
        runner_pid: 100,
      }),
    );
    first.disconnect();
    const {
      request: _request,
      type: _type,
      command_id: _command,
      ...identity
    } = start;
    const reconnectHello = contextHello([
      {
        ...identity,
        execution_lease_id: "wrong-lease",
        kind: "run.start",
        last_emitted_seq: 3,
        last_acked_seq: 1,
      },
    ]);
    reconnectHello.capabilities = capableHello.capabilities;
    await expect(
      acceptReadyConnection(
        gateway,
        new RecordingPeer(),
        reconnectHello,
        defaultAgentPlacement({ workspaceGrantId: "grant-owner" }),
      ),
    ).rejects.toThrow("identity mismatch");
    // The failed connection leaves the existing handle available for retry.
    void operation.result.catch(() => undefined);
  });

  it("rejects an extended snapshot that changes a retained Operation identity", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      createId: sequenceIds(),
    });
    const capableHello = contextHello();
    const peer = new RecordingPeer();
    const first = await acceptReadyConnection(
      gateway,
      peer,
      capableHello,
      defaultAgentPlacement({ workspaceGrantId: "grant-owner" }),
    );
    const context = localContextViewIdentity();
    const operation = await gateway.startOperation(
      contextRunTarget(context, []),
    );
    const start = peer.sent.at(-1);
    if (start?.type !== "operation.start") throw new Error("Expected start");
    await first.receive(
      event(start, 1, {
        type: "operation.accepted",
        command_id: start.command_id,
        runner_pid: 100,
      }),
    );
    first.disconnect();
    const {
      request: _request,
      type: _type,
      command_id: _command,
      ...identity
    } = start;
    const wrongActive = {
      ...identity,
      execution_lease_id: "wrong-lease",
      kind: "run.start" as const,
      last_emitted_seq: 3,
      last_acked_seq: 1,
    };
    const extendedHello: RunnerHello = {
      ...contextHello(),
      daemon_version: "0.77.0",
    };
    const snapshotPeer = new RecordingPeer();
    const second = await gateway.acceptConnection(
      authenticatedPrincipal(),
      extendedHello,
      snapshotPeer,
    );
    await expect(
      sendExtendedRuntimeSnapshot(second, snapshotPeer, {
        ...extendedHello,
        active_operations: [wrongActive],
      }),
    ).rejects.toThrow("identity mismatch");
    second.disconnect();
    void operation.result.catch(() => undefined);
  });

  it("rejects admission until Runner reconciliation is complete", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      heartbeatTimeoutMs: 20,
      createId: sequenceIds(),
    });
    const peer = new BlockingWelcomePeer();
    placeAgent(gateway, defaultAgentPlacement());
    const accepting = gateway.acceptConnection(
      authenticatedPrincipal(),
      hello(),
      peer,
    );
    await peer.welcomeStarted.promise;

    await expect(gateway.startOperation(sessionTarget())).rejects.toThrow(
      "not yet reconciled",
    );
    await new Promise((resolve) => setTimeout(resolve, 40));
    expect(peer.closed).toEqual([]);

    peer.releaseWelcome.resolve(undefined);
    const connection = await accepting;
    await acknowledgeEnsuredAgent(connection, peer);
  });

  it("treats valid operation traffic as Runner liveness", async () => {
    vi.useFakeTimers();
    try {
      const gateway = createTestRunnerGateway({
        heartbeatIntervalMs: 1_000,
        heartbeatTimeoutMs: 30,
        createId: sequenceIds(),
      });
      const peer = new RecordingPeer();
      const connection = await acceptReadyConnection(gateway, peer);
      await gateway.startOperation(sessionTarget());
      const start = peer.sent[1] as OperationStart;

      await vi.advanceTimersByTimeAsync(15);
      await connection.receive(
        event(start, 1, {
          type: "operation.accepted",
          command_id: start.command_id,
          runner_pid: 100,
        }),
      );
      await vi.advanceTimersByTimeAsync(16);

      expect(peer.closed).toEqual([]);
      await vi.advanceTimersByTimeAsync(14);
      expect(peer.closed).toEqual([
        { code: 1001, reason: "Runner heartbeat timed out" },
      ]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("expires a stale Runner connection after the heartbeat deadline", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      heartbeatTimeoutMs: 20,
      createId: sequenceIds(),
    });
    const peer = new RecordingPeer();
    await gateway.acceptConnection(authenticatedPrincipal(), hello(), peer);

    await waitFor(() => peer.closed.length > 0);
    expect(peer.closed).toEqual([
      { code: 1001, reason: "Runner heartbeat timed out" },
    ]);
  });
});

describe("RunnerGateway local Computer reconnect wait", () => {
  const localRequirement = () => ({
    type: "local" as const,
    computerId: "runner-local",
    tenantId: "tenant-acme",
    ownerActorId: "actor-alice",
    workspaceGrantId: "grant-owner",
    runtimeType: "codex" as const,
    assignmentRevision: 1,
  });
  const acceptRestoredConnection = async (
    gateway: RunnerGateway,
    peer: RecordingPeer,
  ) => {
    placeAgent(
      gateway,
      defaultAgentPlacement({ workspaceGrantId: "grant-owner" }),
    );
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      contextHello(),
      peer,
    );
    await acknowledgeEnsuredAgent(connection, peer);
    return connection;
  };
  const settled = async (promise: Promise<void>) => {
    let done = false;
    void promise.then(
      () => (done = true),
      () => (done = true),
    );
    await new Promise((resolve) => setTimeout(resolve, 0));
    return done;
  };

  it("reports execution readiness only for an execution-ready connection", async () => {
    const gateway = createTestRunnerGateway({ heartbeatIntervalMs: 1_000 });
    expect(gateway.isLocalComputerExecutionReady("runner-local")).toBe(false);
    await acceptReadyConnection(gateway, new RecordingPeer());
    expect(gateway.isLocalComputerExecutionReady("runner-local")).toBe(true);
    expect(gateway.isLocalComputerExecutionReady("runner-other")).toBe(false);
  });

  it("returns immediately when the Computer is already execution-ready", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      localComputerReconnectWaitMs: 1_000,
    });
    await acceptReadyConnection(gateway, new RecordingPeer());

    await expect(
      gateway.awaitLocalComputerReconnect(
        "runner-local",
        new AbortController().signal,
      ),
    ).resolves.toBeUndefined();
  });

  it("resolves on the ready event when the Computer reconnects inside the startup window", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      localComputerReconnectWaitMs: 5_000,
    });
    const waiting = gateway.awaitLocalComputerReconnect(
      "runner-local",
      new AbortController().signal,
    );
    expect(await settled(waiting)).toBe(false);

    await acceptRestoredConnection(gateway, new RecordingPeer());
    await waiting;
    expect(() =>
      gateway.requireLocalPlacement(localRequirement(), "codex-default"),
    ).not.toThrow();
  });

  it("resolves at the deadline when the Computer never connects", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      localComputerReconnectWaitMs: 30,
    });
    await gateway.awaitLocalComputerReconnect(
      "runner-local",
      new AbortController().signal,
    );
    expect(() =>
      gateway.requireLocalPlacement(localRequirement(), "codex-default"),
    ).toThrow(LocalComputerOfflineError);
  });

  it("does not wait once the startup window has closed", async () => {
    vi.useFakeTimers();
    try {
      const gateway = createTestRunnerGateway({
        heartbeatIntervalMs: 1_000,
        localComputerReconnectWaitMs: 100,
      });
      await vi.advanceTimersByTimeAsync(150);
      const waiting = gateway.awaitLocalComputerReconnect(
        "runner-local",
        new AbortController().signal,
      );
      expect(await settledWithTimers(waiting)).toBe(true);
    } finally {
      vi.useRealTimers();
    }
  });

  it("rejects with the abort reason and removes the waiter", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      localComputerReconnectWaitMs: 5_000,
    });
    const controller = new AbortController();
    const waiting = gateway.awaitLocalComputerReconnect(
      "runner-local",
      controller.signal,
    );
    const reason = new Error("activation stopped");
    controller.abort(reason);

    await expect(waiting).rejects.toBe(reason);
    await acceptReadyConnection(gateway, new RecordingPeer());
  });

  it("wakes every waiter for the Computer and leaves other Computers waiting", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      localComputerReconnectWaitMs: 5_000,
    });
    const first = gateway.awaitLocalComputerReconnect(
      "runner-local",
      new AbortController().signal,
    );
    const second = gateway.awaitLocalComputerReconnect(
      "runner-local",
      new AbortController().signal,
    );
    const otherController = new AbortController();
    const other = gateway.awaitLocalComputerReconnect(
      "runner-other",
      otherController.signal,
    );
    const otherSettled = other.then(
      () => "resolved",
      () => "rejected",
    );

    await acceptReadyConnection(gateway, new RecordingPeer());
    await Promise.all([first, second]);
    expect(await settled(other)).toBe(false);
    otherController.abort();
    await expect(otherSettled).resolves.toBe("rejected");
  });

  it("opens a fresh window from the Computer's disconnect time", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      localComputerReconnectWaitMs: 40,
    });
    const connection = await acceptReadyConnection(
      gateway,
      new RecordingPeer(),
    );
    await new Promise((resolve) => setTimeout(resolve, 60));
    connection.disconnect();

    const waiting = gateway.awaitLocalComputerReconnect(
      "runner-local",
      new AbortController().signal,
    );
    expect(await settled(waiting)).toBe(false);
    await acceptReadyConnection(gateway, new RecordingPeer());
    await waiting;
  });

  it("passes an old Computer's reported limit through to a mixed-version TeamHub", async () => {
    const connectLocalComputer = vi.fn().mockResolvedValue({ placements: [] });
    const registry = createTeamHubLocalComputerRegistry({
      getLocalComputer: vi.fn(),
      connectLocalComputer,
      touchLocalComputer: vi.fn(),
      removeLocalComputer: vi.fn(),
      recordLocalModels: vi.fn(),
    });
    const connection = {
      computerId: "computer-local",
      owner: { tenantId: "tenant-acme", ownerActorId: "actor-alice" },
      credentialGeneration: 0,
      status: "offline" as const,
    };
    await registry.connect({ ...connection, hello: hello([], 5) });
    await registry.connect({ ...connection, hello: hello([], null) });
    expect(connectLocalComputer.mock.calls[0]![0]).toHaveProperty(
      "capacity",
      5,
    );
    expect(connectLocalComputer.mock.calls[1]![0]).not.toHaveProperty(
      "capacity",
    );
  });

  it("maps DAEMON_IDENTITY_IN_USE from TeamHub connect to RunnerDaemonIdentityInUseError", async () => {
    const connectLocalComputer = vi
      .fn()
      .mockRejectedValueOnce(
        new TeamHubRuntimeStateError(
          409,
          "Daemon Identity is already bound to another Local Computer",
          "DAEMON_IDENTITY_IN_USE",
          false,
        ),
      )
      .mockRejectedValueOnce(
        new TeamHubRuntimeStateError(
          409,
          "Agent Runtime State conflicts with the request",
          "AGENT_RUNTIME_CONFLICT",
          false,
        ),
      );
    const registry = createTeamHubLocalComputerRegistry({
      getLocalComputer: vi.fn(),
      connectLocalComputer,
      touchLocalComputer: vi.fn(),
      removeLocalComputer: vi.fn(),
      recordLocalModels: vi.fn(),
    });
    const connection = {
      computerId: "computer-local",
      owner: { tenantId: "tenant-acme", ownerActorId: "actor-alice" },
      credentialGeneration: 0,
      hello: hello(),
      status: "offline" as const,
    };
    await expect(registry.connect(connection)).rejects.toBeInstanceOf(
      RunnerDaemonIdentityInUseError,
    );
    await expect(registry.connect(connection)).rejects.toMatchObject({
      code: "AGENT_RUNTIME_CONFLICT",
    });
  });

  it("keeps seen_at strictly monotonic across same-ms connect and touch and clears on remove", async () => {
    const fixedNow = Date.parse("2026-11-25T12:00:00.000Z");
    const nowSpy = vi.spyOn(Date, "now").mockReturnValue(fixedNow);
    try {
      const connectLocalComputer = vi
        .fn()
        .mockResolvedValue({ placements: [] });
      const touchLocalComputer = vi.fn().mockResolvedValue(undefined);
      const removeLocalComputer = vi
        .fn()
        .mockResolvedValueOnce({ status: "has_agents" })
        .mockResolvedValueOnce({ status: "removed" })
        .mockResolvedValueOnce({ status: "already_removed" });
      const registry = createTeamHubLocalComputerRegistry({
        getLocalComputer: vi.fn(),
        connectLocalComputer,
        touchLocalComputer,
        removeLocalComputer,
        recordLocalModels: vi.fn(),
      });
      const owner = { tenantId: "tenant-acme", ownerActorId: "actor-alice" };
      await registry.connect({
        computerId: "computer-mono",
        owner,
        credentialGeneration: 0,
        hello: hello(),
        status: "offline",
      });
      await registry.touch("computer-mono", {
        status: "online",
        seenAt: new Date(fixedNow).toISOString(),
      });
      await registry.touch("computer-mono", {
        status: "online",
        seenAt: new Date(fixedNow).toISOString(),
      });
      const connectSeenAt = connectLocalComputer.mock.calls[0]?.[0]?.seen_at;
      const firstTouchSeenAt = touchLocalComputer.mock.calls[0]?.[0]?.seen_at;
      const secondTouchSeenAt = touchLocalComputer.mock.calls[1]?.[0]?.seen_at;
      expect(Date.parse(connectSeenAt)).toBe(fixedNow);
      expect(Date.parse(firstTouchSeenAt)).toBe(fixedNow + 1);
      expect(Date.parse(secondTouchSeenAt)).toBe(fixedNow + 2);

      // Failed removal keeps monotonic state; removed/already_removed clears it.
      await expect(
        registry.remove({ ...owner, computerId: "computer-mono" }),
      ).resolves.toBe("has-agents");
      await registry.touch("computer-mono", {
        status: "online",
        seenAt: new Date(fixedNow).toISOString(),
      });
      expect(Date.parse(touchLocalComputer.mock.calls[2]?.[0]?.seen_at)).toBe(
        fixedNow + 3,
      );

      await expect(
        registry.remove({ ...owner, computerId: "computer-mono" }),
      ).resolves.toBe("removed");
      await registry.connect({
        computerId: "computer-mono",
        owner,
        credentialGeneration: 1,
        hello: hello(),
        status: "offline",
      });
      expect(Date.parse(connectLocalComputer.mock.calls[1]?.[0]?.seen_at)).toBe(
        fixedNow,
      );

      await registry.touch("computer-mono", {
        status: "online",
        seenAt: new Date(fixedNow).toISOString(),
      });
      await expect(
        registry.remove({ ...owner, computerId: "computer-mono" }),
      ).resolves.toBe("already-removed");
      await registry.connect({
        computerId: "computer-mono",
        owner,
        credentialGeneration: 2,
        hello: hello(),
        status: "offline",
      });
      expect(Date.parse(connectLocalComputer.mock.calls[2]?.[0]?.seen_at)).toBe(
        fixedNow,
      );
    } finally {
      nowSpy.mockRestore();
    }
  });

  it("propagates TeamHub connect prompt feature flags to served static prefixes", async () => {
    let flags = { connectedApps: false, permissionReview: true };
    const inner = testRegistryOf(
      createTestRunnerGateway({ heartbeatIntervalMs: 1_000 }),
    );
    const registry = {
      ...inner,
      connect: async (input: Parameters<typeof inner.connect>[0]) => ({
        ...(await inner.connect(input)),
        ...flags,
      }),
    };
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      computerRegistry: registry,
      contextContent: {
        publicOrigin: "https://agent.example",
        signingKey: "k".repeat(32),
      },
    });

    const fetchPrefixes = async (epoch: number, query = "") => {
      const content = gateway.contextViewContent;
      expect(content).toBeDefined();
      const baseUrl = content!.contentUrl("runner-local", epoch);
      const token = baseUrl.slice(baseUrl.lastIndexOf("/") + 1);
      const response = await content!.handle(
        token,
        "static-prefixes",
        "v1",
        new Request(`${baseUrl}/static-prefixes/v1${query}`),
      );
      expect(response.status).toBe(200);
      return (await response.json()) as {
        prefixes: {
          meta: { full: string; compact: string; minimal: string };
          alter_ego: { full: string; compact: string; minimal: string };
        };
      };
    };

    const conn1 = await acceptReadyConnection(gateway, new RecordingPeer());
    const first = await fetchPrefixes(1);
    expect(first.prefixes).toEqual(
      renderStaticPrefixBundle({
        connectedApps: false,
        permissionReview: true,
        shellDialect: "posix",
      }).prefixes,
    );
    expect(first.prefixes.meta.full).toContain("<tool-approval-protocol>");
    conn1.disconnect();

    flags = { connectedApps: true, permissionReview: false };
    const conn2 = await acceptReadyConnection(gateway, new RecordingPeer());
    const second = await fetchPrefixes(2);
    expect(second.prefixes).toEqual(
      renderStaticPrefixBundle({
        connectedApps: true,
        permissionReview: false,
        shellDialect: "posix",
      }).prefixes,
    );
    expect(second.prefixes.meta.full).not.toContain("<tool-approval-protocol>");
    expect(second.prefixes.meta.full).not.toBe(first.prefixes.meta.full);
    conn2.disconnect();

    const winConn = await acceptReadyConnection(gateway, new RecordingPeer(), {
      ...hello(),
      platform: "win32",
    });
    const windowsFallback = await fetchPrefixes(3);
    expect(windowsFallback.prefixes).toEqual(
      renderStaticPrefixBundle({
        connectedApps: true,
        permissionReview: false,
        shellDialect: "windows-pi",
      }).prefixes,
    );
    expect(windowsFallback.prefixes.meta.full).toContain("powershell");
    expect(windowsFallback.prefixes.meta.full).not.toContain("<<'EOF'");
    winConn.disconnect();

    const winBashPeer = new RecordingPeer();
    const winBashConn = await acceptReadyConnection(gateway, winBashPeer, {
      ...hello(),
      platform: "win32",
    });
    const welcome = winBashPeer.sent.find(
      (frame) => frame.type === "runner.welcome",
    );
    expect(welcome?.service_features).toContain("windows_git_bash");
    const beforeBashReport = await fetchPrefixes(4);
    expect(beforeBashReport.prefixes).toEqual(
      renderStaticPrefixBundle({
        connectedApps: true,
        permissionReview: false,
        shellDialect: "windows-pi",
      }).prefixes,
    );
    // Warm-up requests carrying ?windows_git_bash=1 never race WebSocket diagnostics.
    const explicitQueryDualShell = await fetchPrefixes(
      4,
      "?windows_git_bash=1",
    );
    expect(explicitQueryDualShell.prefixes).toEqual(
      renderStaticPrefixBundle({
        connectedApps: true,
        permissionReview: false,
        shellDialect: "posix",
      }).prefixes,
    );
    await winBashConn.receive({
      type: "runner.runtime_diagnostics",
      protocol_version: "2",
      runner_id: "runner-local",
      sent_at: "2026-07-29T00:00:15.000Z",
      revision: 1,
      runtime_diagnostics: runtimeDiagnostics({ ready: ["pi"] }),
      windows_git_bash: true,
    });
    const windowsDualShell = await fetchPrefixes(4);
    expect(windowsDualShell.prefixes).toEqual(
      renderStaticPrefixBundle({
        connectedApps: true,
        permissionReview: false,
        shellDialect: "posix",
      }).prefixes,
    );
    expect(windowsDualShell.prefixes.meta.full).toContain("<<'EOF'");
    expect(windowsDualShell.prefixes.alter_ego.minimal).toContain("find -L");
    winBashConn.disconnect();

    // Reconnecting the same Windows Computer preserves windowsGitBash immediately.
    const reconnectedWinBash = await acceptReadyConnection(
      gateway,
      new RecordingPeer(),
      {
        ...hello(),
        platform: "win32",
      },
    );
    expect(gateway.localComputerHasWindowsGitBash("runner-local")).toBe(true);
    const reconnectedPrefixes = await fetchPrefixes(5);
    expect(reconnectedPrefixes.prefixes).toEqual(windowsDualShell.prefixes);
    // Warm-up requests carrying ?windows_git_bash=0 override cached true immediately.
    const explicitQueryFallback = await fetchPrefixes(5, "?windows_git_bash=0");
    expect(explicitQueryFallback.prefixes).toEqual(beforeBashReport.prefixes);
    // Post-welcome windows_git_bash=false resets both the live connection and cached value.
    await reconnectedWinBash.receive({
      type: "runner.runtime_diagnostics",
      protocol_version: "2",
      runner_id: "runner-local",
      sent_at: "2026-07-29T00:00:25.000Z",
      revision: 1,
      runtime_diagnostics: runtimeDiagnostics({ ready: ["pi"] }),
      windows_git_bash: false,
    });
    expect(gateway.localComputerHasWindowsGitBash("runner-local")).toBe(false);
    const resetPrefixes = await fetchPrefixes(5);
    expect(resetPrefixes.prefixes).toEqual(beforeBashReport.prefixes);
    reconnectedWinBash.disconnect();

    // Subsequent same-version reconnect retains the reset false value.
    const afterResetReconnect = await acceptReadyConnection(
      gateway,
      new RecordingPeer(),
      {
        ...hello(),
        platform: "win32",
      },
    );
    expect(gateway.localComputerHasWindowsGitBash("runner-local")).toBe(false);
    const afterResetPrefixes = await fetchPrefixes(6);
    expect(afterResetPrefixes.prefixes).toEqual(beforeBashReport.prefixes);
    afterResetReconnect.disconnect();
  });

  it("reads windows_git_bash from the extended Runtime snapshot of a Computer 0.77.0+", async () => {
    const gateway = createTestRunnerGateway({
      heartbeatIntervalMs: 1_000,
      contextContent: {
        publicOrigin: "https://agent.example",
        signingKey: "k".repeat(32),
      },
    });
    const fetchPrefixes = async (epoch: number) => {
      const content = gateway.contextViewContent;
      expect(content).toBeDefined();
      const baseUrl = content!.contentUrl("runner-local", epoch);
      const token = baseUrl.slice(baseUrl.lastIndexOf("/") + 1);
      const response = await content!.handle(
        token,
        "static-prefixes",
        "v1",
        new Request(`${baseUrl}/static-prefixes/v1`),
      );
      expect(response.status).toBe(200);
      return (
        (await response.json()) as {
          prefixes: { meta: { full: string } };
        }
      ).prefixes;
    };
    const windowsHello = () => ({
      ...hello(),
      platform: "win32" as const,
      daemon_version: FIRST_EXTENDED_LOCAL_RUNTIMES_COMPUTER_VERSION,
    });
    const connectionEpochOf = (frames: RecordingPeer["sent"]) => {
      const welcome = [...frames]
        .reverse()
        .find((frame) => frame.type === "runner.welcome");
      if (welcome?.type !== "runner.welcome") {
        throw new Error("Expected runner.welcome");
      }
      return welcome.connection_epoch;
    };

    // An extended Agent Service is never sent the post-welcome
    // runner.runtime_diagnostics frame that otherwise carries the report.
    const peer = new RecordingPeer();
    const connection = await gateway.acceptConnection(
      authenticatedPrincipal(),
      windowsHello(),
      peer,
    );
    const welcome = peer.sent.find((frame) => frame.type === "runner.welcome");
    expect(welcome?.service_features).toContain("extended_local_runtimes");
    expect(welcome?.service_features).toContain("windows_git_bash");
    const epoch = connectionEpochOf(peer.sent);
    expect((await fetchPrefixes(epoch)).meta.full).not.toContain("<<'EOF'");
    await sendExtendedRuntimeSnapshot(connection, peer, windowsHello(), {
      windows_git_bash: true,
    });
    expect(gateway.localComputerHasWindowsGitBash("runner-local")).toBe(true);
    const dualShell = await fetchPrefixes(epoch);
    expect(dualShell.meta.full).toContain("<<'EOF'");
    connection.disconnect();

    // A same-version reconnect keeps the snapshot's report, and a later
    // snapshot reporting false resets both the live connection and the cache.
    const reconnectedPeer = new RecordingPeer();
    const reconnected = await gateway.acceptConnection(
      authenticatedPrincipal(),
      windowsHello(),
      reconnectedPeer,
    );
    const reconnectedEpoch = connectionEpochOf(reconnectedPeer.sent);
    expect(reconnectedEpoch).toBeGreaterThan(epoch);
    expect(gateway.localComputerHasWindowsGitBash("runner-local")).toBe(true);
    await sendExtendedRuntimeSnapshot(
      reconnected,
      reconnectedPeer,
      windowsHello(),
      { windows_git_bash: false },
    );
    expect(gateway.localComputerHasWindowsGitBash("runner-local")).toBe(false);
    const powerShellOnly = await fetchPrefixes(reconnectedEpoch);
    expect(powerShellOnly.meta.full).not.toContain("<<'EOF'");
    reconnected.disconnect();
  });
});
