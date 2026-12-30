import { mkdtemp, rm } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { describe, expect, it, vi } from "vitest";

import { createBuiltinAgentFeatures } from "../../../src/agent/agent-features/builtin.js";
import { composeContextFeatures } from "../../../src/agent/agent-features/compose.js";
import {
  defineFeature,
  type MaintenanceEvent,
} from "../../../src/agent/agent-features/contracts.js";
import { createContextInstructionsFeature } from "../../../src/agent/agent-features/context-instructions/index.js";
import {
  createContextResourcesTracker,
  createPromptDeliveryCoordinator,
  type PromptDeliveryCoordinatorOptions,
} from "../../../src/agent/agent-features/prompt-delivery.js";
import { createPromptDeliveryOfferLedger } from "../../../src/agent/agent-features/prompt-delivery-ledger.js";
import {
  createPromptDeliveryPersistenceStore,
  type PromptDeliveryPersistenceStoreOptions,
} from "../../../src/agent/agent-features/prompt-delivery-store.js";
import {
  computeUserMemorySha256,
  createUserMemoryFeature,
  createUserMemoryTracker,
} from "../../../src/agent/agent-features/user-memory/index.js";
import { createUserMemoryUpdateFeature } from "../../../src/agent/agent-features/user-memory-update/index.js";
import {
  createContextRuntimeActivator,
  createContextViewSessions,
  type ContextRuntimeActivator,
} from "../../../src/agent/executor/activation.js";
import { createSessionRevisionTracker } from "../../../src/agent/executor/application.js";
import { ContextExecutor } from "../../../src/agent/executor/context-executor.js";
import {
  encodeExecutionContextRef,
  type ContextPromptDeliveryState,
  type ExecutionContextRef,
} from "../../../src/agent/executor/context-ref.js";
import { createTeamHubContextRuntimeState } from "../../../src/agent/executor/context-runtime-state.js";
import {
  TeamHubExecutionContextStore,
  toWirePromptDeliveryState,
} from "../../../src/agent/executor/context-store.js";
import {
  ProviderRunStartError,
  type AgentInput,
  type AgentProvider,
  type AgentRun,
  type ExecutionSpec,
  type ProviderCompactResult,
  type RunEvent,
  type RunResult,
} from "../../../src/agent/executor/provider.js";
import { RunLoop } from "../../../src/agent/executor/run-loop.js";
import type { AgentEffectiveResources } from "../../../src/agent/executor/teamhub-context-resolvers.js";
import { TeamHubRuntimeStateError } from "../../../src/agent/executor/teamhub-runtime-state-client.js";
import type { AgentUserMemory } from "../../../src/agent/executor/types.js";
import { createAgentContextHost } from "../../../src/agent/executor/workspace.js";
import type { AgentLogger } from "../../../src/agent/observability/agent-log.js";
import {
  computeContextResourcesSha256,
  renderContextResourcesBody,
  REVOKED_CONTEXT_RESOURCES_BODY,
} from "../../../src/agent/prompt/index.js";
import { TestContextRuntimeState } from "../test-support/context-runtime-state.js";
import { createInMemoryTeamHubRuntimeState } from "../test-support/teamhub-runtime-state-client.js";
import { makeTestFeatureContext, makeTestMessage } from "./fixtures.js";

const silentLogger = (): AgentLogger => {
  const logger: AgentLogger = {
    log: vi.fn(),
    child: () => logger,
  };
  return logger;
};

const v1Memory: AgentUserMemory = {
  version: 1,
  markdown:
    "# Memory\n\n## Communication & Working Style\n- Keep updates concise [2026-11-01]\n",
};
const v2Memory: AgentUserMemory = {
  version: 2,
  markdown: `${v1Memory.markdown}- Prefer tables for quarterly numbers [2026-11-02]\n`,
};

const metaRef: ExecutionContextRef = {
  kind: "meta",
  agentId: "agent-1",
  roomId: "room-1",
};
const metaKey = encodeExecutionContextRef(metaRef);

const hostPorts = () => ({
  trackBackground: vi.fn(),
  timers: { set: vi.fn(), clear: vi.fn() },
});

const seedTestAgentConfig = (
  inMemory: ReturnType<typeof createInMemoryTeamHubRuntimeState>,
): void => {
  inMemory.putConfig({
    agent_id: "agent-1",
    tenant_id: "tenant-1",
    actor_id: "actor-1",
    configuration_revision: "1",
    runtime_configuration_revision: "1",
    content_hash: "prompt-delivery-test-config",
    permission_review: false,
    agent: {
      name: "Linger",
      instructions: "Be helpful.",
    },
    runtime: {
      type: "local",
      model: "test-model",
      placement: {
        computer_id: "computer-1",
        tenant_id: "tenant-1",
        owner_actor_id: "owner-1",
        runtime_type: "pi",
        workspace_grant_id: "grant-1",
        assignment_revision: "1",
      },
    },
    resources: { skills: [], mcp_servers: [] },
  });
};

describe("append-only prompt delivery and watermark persistence", () => {
  it("keeps messages[0] byte-identical across reactivation while delivering memory and resource updates", async () => {
    const root = await mkdtemp(
      path.join(os.tmpdir(), "linger-prompt-delivery-"),
    );
    const viewSessions = createContextViewSessions();
    try {
      const inMemory = createInMemoryTeamHubRuntimeState();
      inMemory.putConfig({
        agent_id: "agent-1",
        tenant_id: "tenant-1",
        actor_id: "actor-1",
        configuration_revision: "1",
        runtime_configuration_revision: "1",
        content_hash: "prompt-delivery-reactivation",
        permission_review: false,
        agent: {
          name: "Linger",
          instructions: "Be helpful.",
        },
        runtime: {
          type: "local",
          model: "test-model",
          placement: {
            computer_id: "computer-1",
            tenant_id: "tenant-1",
            owner_actor_id: "owner-1",
            runtime_type: "pi",
            workspace_grant_id: "grant-1",
            assignment_revision: "1",
          },
        },
        resources: { skills: [], mcp_servers: [] },
      });

      const contextStore = new TeamHubExecutionContextStore({
        client: inMemory.client,
      });
      await contextStore.start();
      await contextStore.ensure(metaRef, "active");
      const session = await inMemory.client.checkpointSession({
        context_key: metaKey,
        epoch: inMemory.client.epoch,
        checkpoint: {
          expected_revision: "0",
          provider_kind: "local",
          schema_version: "1",
          session: { threadId: "thread-1" },
          thread_id: "thread-1",
          configuration_revision: "1",
        },
      });
      let currentSessionRevision = session.revision;

      let servedMemory: AgentUserMemory | undefined = v1Memory;
      let servedResources: AgentEffectiveResources = {
        effectiveSha256: "e".repeat(64),
        skills: [],
        connectedApps: true,
        connectedAppKeys: ["gmail"],
        connectableAppKeys: ["gmail", "slack"],
        webSearchKeyBackends: ["tavily"],
      };

      const persistCalls: Array<{
        readonly state: ContextPromptDeliveryState | undefined;
        readonly expectedSessionRevision: string | undefined;
      }> = [];
      const userMemories = createUserMemoryTracker();
      const contextResources = createContextResourcesTracker();
      const promptDelivery = createPromptDeliveryCoordinator({
        logger: silentLogger(),
        readSessionRevision: () => currentSessionRevision,
        persistState: async (ref, state, expectedSessionRevision) => {
          persistCalls.push({ state, expectedSessionRevision });
          const wireState = toWirePromptDeliveryState(state);
          await inMemory.client.setContextPromptDeliveryState({
            context_key: encodeExecutionContextRef(ref),
            epoch: inMemory.client.epoch,
            ...(expectedSessionRevision !== undefined
              ? { expected_session_revision: expectedSessionRevision }
              : {}),
            ...(wireState ? { prompt_delivery_state: wireState } : {}),
          });
        },
        onPersisted: (ref, state) =>
          contextStore.observePromptDeliveryState(ref, state),
      });

      const features = createBuiltinAgentFeatures({
        services: {
          logger: silentLogger(),
          userMemories,
          resolveUserMemory: async () => servedMemory,
          contextResources,
          promptDelivery,
        },
      });

      const capturedDeveloperInstructions: string[] = [];
      const fakeProvider: AgentProvider = {
        createSession: async () => ({ threadId: "thread-1" }),
        resumeSession: async (prev) => prev,
        startRun: async () => {
          throw new Error("unused");
        },
        steer: async () => ({ turnId: "unused" }),
        close: async () => undefined,
      };
      const contextHost = await createAgentContextHost({ rootPath: root });
      const activator = createContextRuntimeActivator<{
        readonly type: string;
      }>({
        features,
        contextHost,
        viewSessions,
        resolveBackend: () => ({
          activate: async (request) => {
            capturedDeveloperInstructions.push(
              request.agent.developerInstructions ?? "",
            );
            return {
              provider: fakeProvider,
              runtimeName: "fake",
              sessionSpec: {
                workingDirectory: "/workspace",
                threadName: request.agent.name,
                sandboxMode: "workspace-write",
                resources: { mcpServers: [] },
              },
              setActiveRunContext() {},
              async synchronize() {},
              async deactivate() {},
            };
          },
        }),
        agentResourcesResolver: {
          resolve: async () => servedResources,
        },
        contextResources,
        logger: silentLogger(),
      });

      const mountExecutorContext = async () => {
        const record = (await contextStore.get(metaRef))!;
        const { context } = makeTestFeatureContext({
          ref: metaRef,
          roomKind: "direct",
          identity: {
            actorId: "actor-1",
            agentType: "anotherme",
            representedHuman: { actorId: "owner-1", displayName: "Owner" },
            sponsor: { actorId: "owner-1", displayName: "Owner" },
          },
          agentName: "Linger",
          agent: { name: "Linger", instructions: "Be helpful." },
          ...(record.promptDeliveryState
            ? { promptDeliveryState: record.promptDeliveryState }
            : {}),
          ...(record.lastClaimedRunId
            ? { lastClaimedRunId: record.lastClaimedRunId }
            : {}),
        });
        const composed = features.composeContext({
          context,
          host: hostPorts(),
        });
        await composed.bindSources({ bootstrap: "new" });
        return composed;
      };

      const recordClaim = (runId: string) => {
        inMemory.recordClaimedRun(
          { kind: "meta", agent_id: metaRef.agentId, room_id: metaRef.roomId },
          runId,
        );
        contextStore.observeLastClaimedRunId(metaRef, runId);
      };

      // Activation 1 (Run 1): delivers initial <user-memory> and <context-resources>.
      const composed1 = await mountExecutorContext();
      const active1 = await activator.activate({
        ref: metaRef,
        tenantId: "tenant-1",
        actorId: "actor-1",
        agentType: "anotherme",
        mode: "start",
        renderDeveloperInstructions: (facts) =>
          composed1.contextInstructions(facts),
        agent: { name: "Linger", instructions: "Be helpful." },
        runtime: { type: "fake" },
        resources: { skills: [], mcpServers: [] },
      });

      recordClaim("run-1");
      const turn0 = composed1.prepareInput(
        {
          ...makeTestMessage("Check my inbox"),
          messageId: "m-1",
        },
        { runId: "run-1" },
      ).rawMessage;
      expect(turn0).toContain('<user-memory version="1">');
      expect(turn0).toContain("Keep updates concise");
      expect(turn0).toContain("<context-resources>");
      expect(turn0).toContain("these apps had an account you can use: gmail");
      expect(turn0).toContain("connected tavily");

      composed1.onRunTerminal({
        runId: "run-1",
        terminal: { type: "succeeded" },
      });
      await composed1.flush();

      // Both watermarks coalesce into a single TeamHub persist write.
      expect(persistCalls).toHaveLength(1);
      const persistedAfterRun1 = (await inMemory.client.getContext(metaKey))
        .prompt_delivery_state;
      expect(persistedAfterRun1).toEqual({
        user_memory_sha256: computeUserMemorySha256(v1Memory, "full"),
        context_resources_sha256: computeContextResourcesSha256(
          renderContextResourcesBody(
            {
              connectedApps: true,
              connectedAppKeys: ["gmail"],
              connectableAppKeys: ["gmail", "slack"],
              webSearchKeyBackends: ["tavily"],
            },
            { contextKind: "meta", tier: "full" },
          )!,
          { contextKind: "meta", tier: "full" },
        ),
        confirmed_run_id: "run-1",
      });

      // Suspend / deactivate Context 1.
      await active1.deactivate();
      await composed1.release();

      // Scenario 2: Reactivate with UNCHANGED memory and resources -> 0 tokens injected.
      const composedUnchanged = await mountExecutorContext();
      const activeUnchanged = await activator.activate({
        ref: metaRef,
        tenantId: "tenant-1",
        actorId: "actor-1",
        agentType: "anotherme",
        mode: "resume",
        previousSession: { threadId: "thread-1" },
        renderDeveloperInstructions: (facts) =>
          composedUnchanged.contextInstructions(facts),
        agent: { name: "Linger", instructions: "Be helpful." },
        runtime: { type: "fake" },
        resources: { skills: [], mcpServers: [] },
      });
      expect(capturedDeveloperInstructions[1]).toBe(
        capturedDeveloperInstructions[0],
      );
      recordClaim("run-unchanged");
      expect(
        composedUnchanged.prepareInput(
          {
            ...makeTestMessage("Still here"),
            messageId: "m-unchanged",
          },
          { runId: "run-unchanged" },
        ).rawMessage,
      ).toBe("Still here");
      composedUnchanged.onRunTerminal({
        runId: "run-unchanged",
        terminal: { type: "succeeded" },
      });
      await composedUnchanged.flush();
      expect(persistCalls).toHaveLength(2);
      expect(persistCalls[1]?.state?.confirmedRunId).toBe("run-unchanged");
      await activeUnchanged.deactivate();
      await composedUnchanged.release();

      // Scenario 1: Update memory.md, connectedAppKeys, and webSearchKeyBackends during sleep.
      servedMemory = v2Memory;
      servedResources = {
        ...servedResources,
        connectedAppKeys: ["gmail", "slack"],
        webSearchKeyBackends: ["exa"],
      };
      currentSessionRevision = (
        await inMemory.client.checkpointSession({
          context_key: metaKey,
          epoch: inMemory.client.epoch,
          checkpoint: {
            expected_revision: currentSessionRevision,
            provider_kind: "local",
            schema_version: "1",
            session: { threadId: "thread-1" },
            thread_id: "thread-1",
            configuration_revision: "1",
          },
        })
      ).revision;

      const composed2 = await mountExecutorContext();
      const active2 = await activator.activate({
        ref: metaRef,
        tenantId: "tenant-1",
        actorId: "actor-1",
        agentType: "anotherme",
        mode: "resume",
        previousSession: { threadId: "thread-1" },
        renderDeveloperInstructions: (facts) =>
          composed2.contextInstructions(facts),
        agent: { name: "Linger", instructions: "Be helpful." },
        runtime: { type: "fake" },
        resources: { skills: [], mcpServers: [] },
      });

      // Core prefix-stability invariant: messages[0] is byte-identical before and after reactivation.
      expect(capturedDeveloperInstructions[2]).toBe(
        capturedDeveloperInstructions[0],
      );
      expect(capturedDeveloperInstructions[2]).not.toContain("<user-memory");
      expect(capturedDeveloperInstructions[2]).not.toContain(
        "<connected-app-sources>",
      );

      recordClaim("run-2");
      const turn1 = composed2.prepareInput(
        {
          ...makeTestMessage("Summarize Slack"),
          messageId: "m-2",
        },
        { runId: "run-2" },
      ).rawMessage;
      expect(turn1).toContain('<user-memory-update version="2">');
      expect(turn1).toContain("Prefer tables for quarterly numbers");
      expect(turn1).toContain("<context-resources-update>");
      expect(turn1).toContain("gmail, slack");
      expect(turn1).toContain("connected exa");

      composed2.onRunTerminal({
        runId: "run-2",
        terminal: { type: "succeeded" },
      });
      await composed2.flush();
      expect(persistCalls).toHaveLength(3);
      expect(
        (await inMemory.client.getContext(metaKey)).prompt_delivery_state
          ?.user_memory_sha256,
      ).toBe(computeUserMemorySha256(v2Memory, "full"));
      expect(
        (await inMemory.client.getContext(metaKey)).prompt_delivery_state
          ?.confirmed_run_id,
      ).toBe("run-2");

      await active2.deactivate();
      await composed2.release();
      await contextStore.close();
    } finally {
      viewSessions.close();
      await rm(root, { recursive: true, force: true });
    }
  });

  it("delivers live resource changes and full revocation without restarting the active Runtime", async () => {
    const root = await mkdtemp(path.join(os.tmpdir(), "linger-prompt-live-"));
    const viewSessions = createContextViewSessions();
    try {
      let servedResources: AgentEffectiveResources = {
        effectiveSha256: "f".repeat(64),
        skills: [],
        connectedApps: true,
        connectedAppKeys: ["gmail"],
        connectableAppKeys: ["gmail", "slack"],
        webSearchKeyBackends: ["tavily"],
      };
      const contextResources = createContextResourcesTracker();
      const promptDelivery = createPromptDeliveryCoordinator();
      const features = createBuiltinAgentFeatures({
        services: {
          logger: silentLogger(),
          contextResources,
          promptDelivery,
        },
      });
      const fakeProvider: AgentProvider = {
        createSession: async () => ({ threadId: "thread-live" }),
        resumeSession: async (prev) => prev,
        startRun: async () => {
          throw new Error("unused");
        },
        steer: async () => ({ turnId: "unused" }),
        close: async () => undefined,
      };
      const activator = createContextRuntimeActivator<{
        readonly type: string;
      }>({
        features,
        contextHost: await createAgentContextHost({ rootPath: root }),
        viewSessions,
        resolveBackend: () => ({
          activate: async (request) => ({
            provider: fakeProvider,
            runtimeName: "fake",
            sessionSpec: {
              workingDirectory: "/workspace",
              threadName: request.agent.name,
              sandboxMode: "workspace-write",
              resources: { mcpServers: [] },
            },
            setActiveRunContext() {},
            async synchronize() {},
            async deactivate() {},
          }),
        }),
        agentResourcesResolver: {
          resolve: async () => servedResources,
        },
        contextResources,
        logger: silentLogger(),
      });

      const { context } = makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
      });
      const composed = features.composeContext({ context, host: hostPorts() });
      await composed.bindSources({ bootstrap: "new" });
      const active = await activator.activate({
        ref: metaRef,
        tenantId: "tenant-1",
        actorId: "actor-1",
        agentType: "anotherme",
        mode: "start",
        agent: { name: "Linger", instructions: "Be helpful." },
        runtime: { type: "fake" },
        resources: { skills: [], mcpServers: [] },
      });

      const first = composed.prepareInput({
        ...makeTestMessage("Turn 1"),
        messageId: "m-1",
      }).rawMessage;
      expect(first).toContain("<context-resources>");
      expect(first).toContain("gmail");
      composed.onRunTerminal({ runId: "r-1", terminal: { type: "succeeded" } });

      // Add Slack & swap web search key while active -> prepareNextRun returns true!
      servedResources = {
        ...servedResources,
        connectedAppKeys: ["gmail", "slack"],
        webSearchKeyBackends: ["exa"],
      };
      expect(await active.prepareNextRun!(new AbortController().signal)).toBe(
        true,
      );

      const second = composed.prepareInput({
        ...makeTestMessage("Turn 2"),
        messageId: "m-2",
      }).rawMessage;
      expect(second).toContain("<context-resources-update>");
      expect(second).toContain("gmail, slack");
      expect(second).toContain("exa");
      composed.onRunTerminal({ runId: "r-2", terminal: { type: "succeeded" } });

      // Revoke ALL apps and remove ALL web search keys while active -> explicit revocation notice!
      servedResources = {
        effectiveSha256: "f".repeat(64),
        skills: [],
        connectedApps: false,
        connectedAppKeys: [],
        connectableAppKeys: [],
        webSearchKeyBackends: [],
      };
      expect(await active.prepareNextRun!(new AbortController().signal)).toBe(
        true,
      );

      const revoked = composed.prepareInput({
        ...makeTestMessage("Turn 3"),
        messageId: "m-3",
      }).rawMessage;
      expect(revoked).toContain("<context-resources-update>");
      expect(revoked).toContain(
        "- Connected apps: no app currently has an account you can use.",
      );
      composed.onRunTerminal({ runId: "r-3", terminal: { type: "succeeded" } });

      // Subsequent turn while still revoked sends nothing.
      expect(
        composed.prepareInput({
          ...makeTestMessage("Turn 4"),
          messageId: "m-4",
        }).rawMessage,
      ).toBe("Turn 4");

      await active.deactivate();
      await composed.release();
    } finally {
      viewSessions.close();
      await rm(root, { recursive: true, force: true });
    }
  });

  it("delivers live alter_ego resource changes and full revocation via prepareNextRun without recycling the active Runtime", async () => {
    const alterEgoRef: ExecutionContextRef = {
      kind: "alter_ego",
      agentId: "agent-1",
      taskId: "task-live-1",
    };
    const root = await mkdtemp(
      path.join(os.tmpdir(), "linger-prompt-alter-ego-"),
    );
    const viewSessions = createContextViewSessions();
    try {
      let servedResources: AgentEffectiveResources = {
        effectiveSha256: "e".repeat(64),
        skills: [],
        connectedApps: true,
        connectedAppKeys: ["gmail"],
        connectableAppKeys: ["gmail"],
        webSearchKeyBackends: ["tavily"],
      };
      const contextResources = createContextResourcesTracker();
      const promptDelivery = createPromptDeliveryCoordinator();
      const features = createBuiltinAgentFeatures({
        services: {
          logger: silentLogger(),
          contextResources,
          promptDelivery,
        },
      });
      const capturedDeveloperInstructions: string[] = [];
      const fakeProvider: AgentProvider = {
        createSession: async () => ({ threadId: "thread-alter-ego-live" }),
        resumeSession: async (prev) => prev,
        startRun: async () => {
          throw new Error("unused");
        },
        steer: async () => ({ turnId: "unused" }),
        close: async () => undefined,
      };
      const activator = createContextRuntimeActivator<{
        readonly type: string;
      }>({
        features,
        contextHost: await createAgentContextHost({ rootPath: root }),
        viewSessions,
        resolveBackend: () => ({
          activate: async (request) => {
            capturedDeveloperInstructions.push(
              request.agent.developerInstructions ?? "",
            );
            return {
              provider: fakeProvider,
              runtimeName: "fake",
              sessionSpec: {
                workingDirectory: "/workspace",
                threadName: request.agent.name,
                sandboxMode: "workspace-write",
                resources: { mcpServers: [] },
              },
              setActiveRunContext() {},
              async synchronize() {},
              async deactivate() {},
            };
          },
        }),
        agentResourcesResolver: {
          resolve: async () => servedResources,
        },
        contextResources,
        logger: silentLogger(),
      });

      const { context } = makeTestFeatureContext({ ref: alterEgoRef });
      const composed = features.composeContext({ context, host: hostPorts() });
      await composed.bindSources({ bootstrap: "new" });
      const active = await activator.activate({
        ref: alterEgoRef,
        tenantId: "tenant-1",
        actorId: "actor-1",
        agentType: "anotherme",
        mode: "start",
        renderDeveloperInstructions: (facts) =>
          composed.contextInstructions(facts),
        agent: { name: "Linger", instructions: "Be helpful." },
        runtime: { type: "fake" },
        resources: { skills: [], mcpServers: [] },
      });

      expect(capturedDeveloperInstructions[0]).not.toContain(
        "<connected-app-sources>",
      );
      expect(capturedDeveloperInstructions[0]).not.toContain("tavily");

      const turn1 = composed.prepareInput({
        ...makeTestMessage("Turn 1"),
        messageId: "m-1",
      }).rawMessage;
      expect(turn1).toContain("<context-resources>");
      expect(turn1).toContain("<connected-app-sources>");
      expect(turn1).toContain("gmail");
      expect(turn1).toContain("connected tavily");
      composed.onRunTerminal({ runId: "r-1", terminal: { type: "succeeded" } });

      // Remove gmail, switch tavily -> exa, and change effectiveSha256 while active.
      servedResources = {
        effectiveSha256: "f".repeat(64),
        skills: [],
        connectedApps: true,
        connectedAppKeys: [],
        connectableAppKeys: [],
        webSearchKeyBackends: ["exa"],
      };
      expect(await active.prepareNextRun!(new AbortController().signal)).toBe(
        true,
      );

      const turn2 = composed.prepareInput({
        ...makeTestMessage("Turn 2"),
        messageId: "m-2",
      }).rawMessage;
      expect(turn2).toContain("<context-resources-update>");
      expect(turn2).toContain("connected exa");
      expect(turn2).not.toContain("gmail");
      expect(turn2).not.toContain("<connected-app-sources>");
      composed.onRunTerminal({ runId: "r-2", terminal: { type: "succeeded" } });

      // Revoke exa as well -> prepareNextRun returns true and Turn 3 emits explicit revocation notice.
      servedResources = {
        effectiveSha256: "0".repeat(64),
        skills: [],
        connectedApps: true,
        connectedAppKeys: [],
        connectableAppKeys: [],
        webSearchKeyBackends: [],
      };
      expect(await active.prepareNextRun!(new AbortController().signal)).toBe(
        true,
      );

      const turn3 = composed.prepareInput({
        ...makeTestMessage("Turn 3"),
        messageId: "m-3",
      }).rawMessage;
      expect(turn3).toContain("<context-resources-update>");
      expect(turn3).toContain(
        "- Connected apps: no app currently has an account you can use.",
      );
      composed.onRunTerminal({ runId: "r-3", terminal: { type: "succeeded" } });

      // Reactivation keeps messages[0] byte-identical after resource mutations.
      await active.deactivate();
      const reactivated = await activator.activate({
        ref: alterEgoRef,
        tenantId: "tenant-1",
        actorId: "actor-1",
        agentType: "anotherme",
        mode: "resume",
        previousSession: { threadId: "thread-alter-ego-live" },
        renderDeveloperInstructions: (facts) =>
          composed.contextInstructions(facts),
        agent: { name: "Linger", instructions: "Be helpful." },
        runtime: { type: "fake" },
        resources: { skills: [], mcpServers: [] },
      });
      expect(capturedDeveloperInstructions[1]).toBe(
        capturedDeveloperInstructions[0],
      );

      await reactivated.deactivate();
      await composed.release();
    } finally {
      viewSessions.close();
      await rm(root, { recursive: true, force: true });
    }
  });

  it("delivers explicit revocation notice in alter_ego when all connected apps and keys are removed", async () => {
    const alterEgoRef: ExecutionContextRef = {
      kind: "alter_ego",
      agentId: "agent-1",
      taskId: "task-1",
    };
    const contextResources = createContextResourcesTracker();
    const coordinator = createPromptDeliveryCoordinator();
    contextResources.record("agent-1", {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: alterEgoRef }).context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });
    expect(
      composed.prepareInput({ ...makeTestMessage("Start"), messageId: "m-1" })
        .rawMessage,
    ).toContain("<context-resources>");
    composed.onRunTerminal({ runId: "r-1", terminal: { type: "succeeded" } });

    contextResources.record("agent-1", {
      connectedApps: true,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    });
    const revoked = composed.prepareInput({
      ...makeTestMessage("Next"),
      messageId: "m-2",
    }).rawMessage;
    expect(revoked).toContain("<context-resources-update>");
    expect(revoked).toContain(
      "- Connected apps: no app currently has an account you can use.",
    );
    await composed.release();
  });

  it("retries delivery after failed or canceled Runs without advancing persisted watermarks", async () => {
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    });
    const persistState = vi.fn<
      NonNullable<PromptDeliveryCoordinatorOptions["persistState"]>
    >(async () => undefined);
    const coordinator = createPromptDeliveryCoordinator({ persistState });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    // Run 1 fails ambiguously after offering: persists resend_required without confirming hashes.
    const attempt1 = composed.prepareInput({
      ...makeTestMessage("Hello"),
      messageId: "m-1",
    }).rawMessage;
    expect(attempt1).toContain('<user-memory version="1">');
    expect(attempt1).toContain("<context-resources>");
    composed.onRunTerminal({
      runId: "run-1",
      terminal: { type: "failed", error: "provider" },
    });
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(1);
    expect(persistState.mock.calls[0]![1]).toEqual({
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
      confirmedRunId: "run-1",
    });

    // Retry with the exact same messageId (requeueLocalRun) delivers authoritative updates
    // AND re-arms offered; canceling advances confirmedRunId while keeping resend_required (no hashes).
    const retrySameId = composed.prepareInput({
      ...makeTestMessage("Hello"),
      messageId: "m-1",
    }).rawMessage;
    expect(retrySameId).toContain('<user-memory-update version="1">');
    expect(retrySameId).toContain("<context-resources-update>");
    composed.onRunTerminal({
      runId: "run-2",
      terminal: { type: "canceled" },
    });
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(2);
    expect(persistState.mock.calls[1]![1]).toEqual({
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
      confirmedRunId: "run-2",
    });

    // Run 3 succeeds: promotes confirmed watermarks, clears resend_required, and persists once.
    const attempt3 = composed.prepareInput({
      ...makeTestMessage("Try once more"),
      messageId: "m-3",
    }).rawMessage;
    expect(attempt3).toContain('<user-memory-update version="1">');
    expect(attempt3).toContain("<context-resources-update>");
    composed.onRunTerminal({
      runId: "run-3",
      terminal: { type: "succeeded" },
    });
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(3);
    expect(persistState.mock.calls[2]![1]).toEqual({
      userMemorySha256: expect.stringMatching(/^[0-9a-f]{64}$/u),
      contextResourcesSha256: expect.stringMatching(/^[0-9a-f]{64}$/u),
      confirmedRunId: "run-3",
    });

    // Run 4 with unchanged data injects nothing.
    expect(
      composed.prepareInput({
        ...makeTestMessage("All good"),
        messageId: "m-4",
      }).rawMessage,
    ).toBe("All good");
    await composed.release();
  });

  it("retains resend_required on maintenance and in-run compaction, and resets to absent only on session clear", async () => {
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: [],
    });
    const persistState = vi.fn<
      NonNullable<PromptDeliveryCoordinatorOptions["persistState"]>
    >(async () => undefined);
    const coordinator = createPromptDeliveryCoordinator({ persistState });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    // Path B1: Turn 0 offers memory & resources, mid-Run 1 auto-compaction succeeds
    // BEFORE onRunTerminal -> marks active offers compacted and persists
    // *_resend_required: true so onRunTerminal(succeeded) does NOT promote
    // pre-compaction offers and never clears to NULL!
    const run1Input = composed.prepareInput({
      ...makeTestMessage("Start"),
      messageId: "m-1",
    }).rawMessage;
    expect(run1Input).toContain('<user-memory version="1">');
    expect(run1Input).toContain("<context-resources>");
    expect(
      composed.onRunEvent({
        type: "activity.started",
        activityId: "compact-1",
        kind: "recovery",
        title: "context_compaction",
      }),
    ).toEqual([]);
    expect(
      composed.onRunEvent({
        type: "activity.finished",
        activityId: "compact-1",
        outcome: "succeeded",
      }),
    ).toEqual([]);
    composed.onRunTerminal({
      runId: "run-1",
      terminal: { type: "succeeded" },
    });
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(1);
    expect(persistState.mock.calls[0]![1]).toEqual({
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
      confirmedRunId: "run-1",
    });

    // Run 2 Turn 0 sees resend_required: true and re-injects authoritative updates.
    const run2Input = composed.prepareInput({
      ...makeTestMessage("After mid-run compact"),
      messageId: "m-2",
    }).rawMessage;
    expect(run2Input).toContain('<user-memory-update version="1">');
    expect(run2Input).toContain("<context-resources-update>");
    composed.onRunTerminal({
      runId: "run-2",
      terminal: { type: "succeeded" },
    });
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(2);
    expect(persistState.mock.calls[1]![1]).toEqual({
      userMemorySha256: expect.stringMatching(/^[0-9a-f]{64}$/u),
      contextResourcesSha256: expect.stringMatching(/^[0-9a-f]{64}$/u),
      confirmedRunId: "run-2",
    });

    // Failed in-run compaction must NOT reset held watermarks.
    composed.onRunEvent({
      type: "activity.started",
      activityId: "compact-fail",
      kind: "recovery",
      title: "context_compaction",
    });
    composed.onRunEvent({
      type: "activity.finished",
      activityId: "compact-fail",
      outcome: "failed",
    });
    expect(
      composed.prepareInput({
        ...makeTestMessage("After failed compact"),
        messageId: "m-2b",
      }).rawMessage,
    ).toBe("After failed compact");

    // Path B2: In-run compaction succeeds while watermarks are held -> flips to
    // *_resend_required: true (NEVER NULL!).
    composed.onRunEvent({
      type: "activity.started",
      activityId: "compact-2",
      kind: "recovery",
      title: "context_compaction",
    });
    composed.onRunEvent({
      type: "activity.finished",
      activityId: "compact-2",
      outcome: "succeeded",
    });
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(3);
    expect(persistState.mock.calls[2]![1]).toEqual({
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
      confirmedRunId: "run-2",
    });

    const afterInRunCompact = composed.prepareInput({
      ...makeTestMessage("Reinject after in-run compact"),
      messageId: "m-3",
    }).rawMessage;
    expect(afterInRunCompact).toContain('<user-memory-update version="1">');
    expect(afterInRunCompact).toContain("<context-resources-update>");
    composed.onRunTerminal({
      runId: "run-3",
      terminal: { type: "succeeded" },
    });
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(4);

    // Path A: Idle maintenance compaction completes directly (without prior
    // prepareForCompaction) -> flips held channels to *_resend_required: true (NEVER NULL!).
    composed.onMaintenance({
      phase: "finished",
      trigger: { kind: "idle_suspend" },
      action: { kind: "compact", reason: "since_last_compaction" },
      outcome: { status: "completed" },
    });
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(5);
    expect(persistState.mock.calls[4]![1]).toEqual({
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
      confirmedRunId: "run-3",
    });

    const afterMaintCompact = composed.prepareInput({
      ...makeTestMessage("Reinject after maint compact"),
      messageId: "m-4",
    }).rawMessage;
    expect(afterMaintCompact).toContain('<user-memory-update version="1">');
    expect(afterMaintCompact).toContain("<context-resources-update>");
    composed.onRunTerminal({
      runId: "run-4",
      terminal: { type: "succeeded" },
    });
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(6);

    // Session clear is the ONLY unconditional reset to absent/NULL (without issuing another TeamHub write).
    composed.onSessionCleared();
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(6);
    const afterClear = composed.prepareInput({
      ...makeTestMessage("Fresh session"),
      messageId: "m-5",
    }).rawMessage;
    expect(afterClear).toContain('<user-memory version="1">');
    expect(afterClear).toContain("<context-resources>");
    await composed.release();
  });

  it.each([
    {
      label: "404 unmounted route",
      error: new TeamHubRuntimeStateError(404, "Not Found"),
    },
    {
      label: "405 method not allowed",
      error: new TeamHubRuntimeStateError(405, "Method Not Allowed"),
    },
    {
      label: "501 not implemented",
      error: new TeamHubRuntimeStateError(
        501,
        "Not Implemented",
        undefined,
        true,
      ),
    },
  ])(
    "degrades gracefully to in-memory tracking on $label from older TeamHub",
    async ({ error }) => {
      const memories = createUserMemoryTracker();
      memories.record("agent-1", v1Memory);
      const persistState = vi.fn(async () => {
        throw error;
      });
      const logger = silentLogger();
      const coordinator = createPromptDeliveryCoordinator({
        persistState,
        logger,
      });
      const composed = composeContextFeatures({
        context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
          .context,
        features: [
          createUserMemoryUpdateFeature({
            memories,
            promptDelivery: coordinator,
          }),
        ],
      });
      await composed.bindSources({ bootstrap: "new" });

      expect(
        composed.prepareInput({ ...makeTestMessage("Hi"), messageId: "m-1" })
          .rawMessage,
      ).toContain('<user-memory version="1">');
      composed.onRunTerminal({
        runId: "run-1",
        terminal: { type: "succeeded" },
      });
      await expect(composed.flush()).resolves.toBeUndefined();
      expect(persistState).toHaveBeenCalledTimes(1);

      // Subsequent updates keep working in memory without spamming the older server.
      memories.record("agent-1", v2Memory);
      expect(
        composed.prepareInput({ ...makeTestMessage("Next"), messageId: "m-2" })
          .rawMessage,
      ).toContain('<user-memory-update version="2">');
      composed.onRunTerminal({
        runId: "run-2",
        terminal: { type: "succeeded" },
      });
      await expect(composed.flush()).resolves.toBeUndefined();
      expect(persistState).toHaveBeenCalledTimes(1);
      await composed.release();
    },
  );

  it("retries 409 AGENT_RUNTIME_CONFLICT on flush once session revision advances", async () => {
    const memories = createUserMemoryTracker();
    memories.record("agent-1", v1Memory);
    let sessionRevision = "1";
    let attempts = 0;
    const persistState = vi.fn(async () => {
      attempts += 1;
      if (attempts === 1) {
        throw new TeamHubRuntimeStateError(
          409,
          "conflict",
          "AGENT_RUNTIME_CONFLICT",
          false,
        );
      }
    });
    const coordinator = createPromptDeliveryCoordinator({
      readSessionRevision: () => sessionRevision,
      persistState,
      logger: silentLogger(),
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    composed.prepareInput({ ...makeTestMessage("Hi"), messageId: "m-1" });
    composed.onRunTerminal({
      runId: "run-1",
      terminal: { type: "succeeded" },
    });
    // First flush catches the 409; revision has not advanced so no retry yet.
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(1);
    expect(persistState).toHaveBeenLastCalledWith(
      metaRef,
      expect.any(Object),
      "1",
    );

    // Once session revision advances, flush retries cleanly under revision "2".
    sessionRevision = "2";
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(2);
    expect(persistState).toHaveBeenLastCalledWith(
      metaRef,
      expect.any(Object),
      "2",
    );
    await composed.release();
  });

  it("skips redundant delivery when user-memory activation feature runs without adding developerInstructions", async () => {
    const memories = createUserMemoryTracker();
    const feature = createUserMemoryFeature({
      memories,
      resolveUserMemory: async () => v1Memory,
    });
    const handlers = feature.activation!.create({
      ref: metaRef,
      runtime: {},
      agentId: "agent-1",
      actorId: "actor-1",
      tenantId: "tenant-1",
      agentType: "anotherme",
    });
    const prepared = await handlers.prepareRuntime!(
      {
        ref: metaRef,
        runtime: {},
        agentId: "agent-1",
        actorId: "actor-1",
        tenantId: "tenant-1",
        agentType: "anotherme",
      },
      { signal: new AbortController().signal, instructionTier: "full" },
    );
    expect(prepared.developerInstructions).toBeUndefined();
    expect(memories.latest("agent-1")).toEqual(v1Memory);
  });

  it("does not invoke onPersisted when an in-flight persist resolves after onSessionCleared", async () => {
    const memories = createUserMemoryTracker();
    memories.record("agent-1", v1Memory);

    let releaseFirstPersist!: () => void;
    let calls = 0;
    const persistState = vi.fn<
      NonNullable<PromptDeliveryCoordinatorOptions["persistState"]>
    >(async () => {
      calls += 1;
      if (calls === 1) {
        await new Promise<void>((resolve) => {
          releaseFirstPersist = resolve;
        });
      }
    });
    const onPersisted =
      vi.fn<NonNullable<PromptDeliveryCoordinatorOptions["onPersisted"]>>();
    const coordinator = createPromptDeliveryCoordinator({
      persistState,
      onPersisted,
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    // Start Run 1 and enqueue a persist that stays in flight.
    composed.prepareInput({ ...makeTestMessage("First"), messageId: "m-1" });
    composed.onRunTerminal({
      runId: "run-1",
      terminal: { type: "succeeded" },
    });
    await vi.waitFor(() => expect(persistState).toHaveBeenCalledTimes(1));

    // Session clears while the first persist is still in flight.
    composed.onSessionCleared();
    releaseFirstPersist();
    await composed.flush();

    // The stale pre-clear persist must NOT resurrect watermarks via onPersisted.
    expect(onPersisted).not.toHaveBeenCalled();

    // A fresh Run after session clear persists and invokes onPersisted normally.
    expect(
      composed.prepareInput({ ...makeTestMessage("Fresh"), messageId: "m-2" })
        .rawMessage,
    ).toContain('<user-memory version="1">');
    composed.onRunTerminal({
      runId: "run-2",
      terminal: { type: "succeeded" },
    });
    await composed.flush();

    expect(persistState).toHaveBeenCalledTimes(2);
    expect(onPersisted).toHaveBeenCalledTimes(1);
    expect(onPersisted).toHaveBeenCalledWith(metaRef, {
      userMemorySha256: computeUserMemorySha256(v1Memory, "full"),
      confirmedRunId: "run-2",
    });
    await composed.release();
  });

  it("rolls back unstarted Run offers on ProviderRunStartError and LocalRunPreemptedError via RunLoop", async () => {
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail", "slack"],
      webSearchKeyBackends: ["tavily"],
    });
    const persistedSnapshots: Array<ContextPromptDeliveryState | undefined> =
      [];
    const coordinator = createPromptDeliveryCoordinator({
      persistState: async (_ref, state) => {
        persistedSnapshots.push(state);
      },
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    const startedInputs: string[] = [];
    let startAttempts = 0;
    const provider: AgentProvider = {
      createSession: async () => ({ threadId: "thread-p0-start" }),
      resumeSession: async (prev) => prev,
      startRun: async (_session, input) => {
        startAttempts += 1;
        startedInputs.push(input.text);
        if (startAttempts === 1) {
          // Update memory before the requeued Run 1 retries so we prove the
          // stale attempt-1 offer and decided entry were rolled back.
          memories.record("agent-1", v2Memory);
          throw new ProviderRunStartError(
            "definitely_not_started",
            "transient admission rejection",
          );
        }
        return completedAgentRun();
      },
      steer: async () => ({ turnId: "unused" }),
      close: async () => undefined,
    };

    const state = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const runLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider,
      runtimeName: "codex",
      runtimeSession: { threadId: "thread-p0-start" },
      state,
      prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
      onRunInputDiscarded: (runId, messageIds, outcome) =>
        composed.onRunInputDiscarded({
          runId,
          messageIds,
          ...(outcome ? { outcome } : {}),
        }),
      onRunEvent: (event) => composed.onRunEvent(event),
      onRunTerminal: (runId, terminal) =>
        composed.onRunTerminal({ runId, terminal }),
    });

    const run1Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("First"), messageId: "m-1" },
    ]);
    runLoop.start();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
    );
    await composed.flush();

    expect(startedInputs).toHaveLength(2);
    expect(startedInputs[0]).toContain('<user-memory version="1">');
    expect(startedInputs[0]).toContain("<context-resources>");
    // Retry attempt 2 re-evaluated cleanly after rollback and delivered v2.
    expect(startedInputs[1]).toContain('<user-memory version="2">');
    expect(startedInputs[1]).toContain("<context-resources>");
    expect(persistedSnapshots).toEqual([
      {
        userMemorySha256: computeUserMemorySha256(v2Memory, "full"),
        contextResourcesSha256: expect.stringMatching(/^[0-9a-f]{64}$/u),
        confirmedRunId: run1Id,
      },
    ]);

    await runLoop.drain({ cancelActive: true });
    await composed.release();

    // Also prove preempted unstarted Run 1 does not block Run 2 from injecting.
    const memoriesPreempt = createUserMemoryTracker();
    const resourcesPreempt = createContextResourcesTracker();
    memoriesPreempt.record("agent-1", v1Memory);
    resourcesPreempt.record("agent-1", {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: [],
    });
    const persistedPreempt: Array<ContextPromptDeliveryState | undefined> = [];
    const coordinatorPreempt = createPromptDeliveryCoordinator({
      persistState: async (_ref, stateSnapshot) => {
        persistedPreempt.push(stateSnapshot);
      },
    });
    const composedPreempt = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources: resourcesPreempt,
          promptDelivery: coordinatorPreempt,
        }),
        createUserMemoryUpdateFeature({
          memories: memoriesPreempt,
          promptDelivery: coordinatorPreempt,
        }),
      ],
    });
    await composedPreempt.bindSources({ bootstrap: "new" });

    let releaseStartGate!: () => void;
    let preemptedOnce = false;
    const preemptInputs: string[] = [];
    const preemptProvider: AgentProvider = {
      createSession: async () => ({ threadId: "thread-preempt" }),
      resumeSession: async (prev) => prev,
      startRun: async (_session, input, spec) => {
        preemptInputs.push(input.text);
        if (!preemptedOnce) {
          preemptedOnce = true;
          await new Promise<void>((resolve, reject) => {
            releaseStartGate = resolve;
            spec?.preemptSignal?.addEventListener(
              "abort",
              () => reject(spec.preemptSignal!.reason),
              { once: true },
            );
          });
        }
        return completedAgentRun();
      },
      steer: async () => ({ turnId: "unused" }),
      close: async () => undefined,
    };

    const preemptState = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const preemptLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider: preemptProvider,
      runtimeName: "codex",
      runtimeSession: { threadId: "thread-preempt" },
      state: preemptState,
      prepareInput: (msg, ctx) => composedPreempt.prepareInput(msg, ctx),
      onRunInputDiscarded: (runId, messageIds, outcome) =>
        composedPreempt.onRunInputDiscarded({
          runId,
          messageIds,
          ...(outcome ? { outcome } : {}),
        }),
      onRunEvent: (event) => composedPreempt.onRunEvent(event),
      onRunTerminal: (runId, terminal) =>
        composedPreempt.onRunTerminal({ runId, terminal }),
    });

    const bgRunId = preemptState.enqueueTrustedTurn([
      {
        ...makeTestMessage("Routine check"),
        messageId: "m-bg",
        sourceInboxIds: ["room:room-1"],
      },
    ]);
    preemptLoop.start();
    await vi.waitFor(() => expect(preemptInputs).toHaveLength(1));

    // Human chat preempts the unstarted follow-up Run and becomes Run 2.
    const chatMsg = {
      ...makeTestMessage("Urgent question"),
      messageId: "m-chat",
      sourceInboxIds: ["thread:thread-1"],
      acceptedNotification: {
        inboxId: "thread:thread-1",
        after: "0",
        through: "1",
        messages: [
          {
            id: "m-chat-msg",
            body: "Urgent question",
            author: "Owner",
            authorType: "user",
            messageKind: "conversation",
          },
        ],
      },
    } as ReturnType<typeof makeTestMessage>;
    const steerGroup = preemptState.openSteerGroup([chatMsg]);
    await preemptLoop.steer(
      steerGroup.groupId,
      steerGroup.messages,
      new AbortController().signal,
      "thread:thread-1",
    );
    releaseStartGate?.();

    await vi.waitFor(() =>
      expect(preemptState.getLocalRun(bgRunId)?.status).toBe("succeeded"),
    );
    await composedPreempt.flush();

    // Run 1 (preempted before start) injected v1, chat Run 2 also received v1
    // cleanly, and Run 1's subsequent retry saw v1 already held.
    expect(preemptInputs).toHaveLength(3);
    expect(preemptInputs[0]).toContain('<user-memory version="1">');
    expect(preemptInputs[1]).toContain("Urgent question");
    expect(preemptInputs[1]).toContain('<user-memory version="1">');
    expect(preemptInputs[1]).toContain("<context-resources>");
    expect(preemptInputs[2]).not.toContain("<user-memory");
    expect(persistedPreempt).toHaveLength(2);
    expect(persistedPreempt[1]?.userMemorySha256).toBe(
      persistedPreempt[0]?.userMemorySha256,
    );
    expect(persistedPreempt[1]?.confirmedRunId).toBe(bgRunId);

    await preemptLoop.drain({ cancelActive: true });
    await composedPreempt.release();
  });

  it("rolls back an unapplied steer offer so Run 1 promotes only v1 and fallback Run 2 delivers v2", async () => {
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail", "slack"],
      webSearchKeyBackends: ["tavily"],
    });
    const persistedSnapshots: Array<ContextPromptDeliveryState | undefined> =
      [];
    const coordinator = createPromptDeliveryCoordinator({
      persistState: async (_ref, stateSnapshot) => {
        persistedSnapshots.push(stateSnapshot);
      },
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    let finishRun1!: () => void;
    const startedInputs: string[] = [];
    const steeredInputs: string[] = [];
    let starts = 0;
    const provider: AgentProvider = {
      createSession: async () => ({ threadId: "thread-steer" }),
      resumeSession: async (prev) => prev,
      startRun: async (_session, input) => {
        starts += 1;
        startedInputs.push(input.text);
        if (starts === 1) {
          return controllableAgentRun((resolve) => {
            finishRun1 = resolve;
          });
        }
        return completedAgentRun();
      },
      steer: async (_run, options: { readonly input: AgentInput }) => {
        steeredInputs.push(options.input.text);
        throw Object.assign(new Error("steer rejected"), {
          effect: "definitely_not_applied" as const,
        });
      },
      close: async () => undefined,
    };

    const state = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const runLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider,
      runtimeName: "codex",
      runtimeSession: { threadId: "thread-steer" },
      state,
      prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
      onRunInputDiscarded: (runId, messageIds, outcome) =>
        composed.onRunInputDiscarded({
          runId,
          messageIds,
          ...(outcome ? { outcome } : {}),
        }),
      onRunEvent: (event) => composed.onRunEvent(event),
      onRunTerminal: (runId, terminal) =>
        composed.onRunTerminal({ runId, terminal }),
    });

    const run1Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Initial work"), messageId: "m-1" },
    ]);
    runLoop.start();
    await vi.waitFor(() => expect(startedInputs).toHaveLength(1));
    expect(startedInputs[0]).toContain('<user-memory version="1">');
    expect(startedInputs[0]).toContain("gmail");

    // Memory and resources update while Run 1 is active; steer fails definitely_not_applied.
    memories.record("agent-1", v2Memory);
    contextResources.record("agent-1", {
      connectedApps: true,
      connectedAppKeys: ["gmail", "slack"],
      connectableAppKeys: ["gmail", "slack"],
      webSearchKeyBackends: ["exa"],
    });
    const steerGroup = state.openSteerGroup([
      { ...makeTestMessage("Also check Slack"), messageId: "m-steer" },
    ]);
    await runLoop.steer(
      steerGroup.groupId,
      steerGroup.messages,
      new AbortController().signal,
    );
    expect(steeredInputs).toHaveLength(1);
    expect(steeredInputs[0]).toContain('<user-memory-update version="2">');
    expect(steeredInputs[0]).toContain("<context-resources-update>");

    // Complete Run 1 -> must promote ONLY v1 (not v2!) and fallback Run 2 must deliver v2.
    finishRun1();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
    );
    await vi.waitFor(() => expect(startedInputs).toHaveLength(2));
    expect(startedInputs[1]).toContain("Also check Slack");
    expect(startedInputs[1]).toContain('<user-memory-update version="2">');
    expect(startedInputs[1]).toContain("<context-resources-update>");
    expect(startedInputs[1]).toContain("gmail, slack");
    expect(startedInputs[1]).toContain("exa");

    await vi.waitFor(() => expect(persistedSnapshots).toHaveLength(2));
    await composed.flush();
    expect(persistedSnapshots[0]?.userMemorySha256).toBe(
      computeUserMemorySha256(v1Memory, "full"),
    );
    expect(persistedSnapshots[1]?.userMemorySha256).toBe(
      computeUserMemorySha256(v2Memory, "full"),
    );

    await runLoop.drain({ cancelActive: true });
    await composed.release();
  });

  it("ignores terminal cancellation of a queued runId without clobbering the active Run's offers", async () => {
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    });
    const persistedSnapshots: Array<ContextPromptDeliveryState | undefined> =
      [];
    const coordinator = createPromptDeliveryCoordinator({
      persistState: async (_ref, stateSnapshot) => {
        persistedSnapshots.push(stateSnapshot);
      },
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    // run-1 prepares input and is active.
    const run1Text = composed.prepareInput(
      { ...makeTestMessage("Active run"), messageId: "m-1" },
      { runId: "run-1" },
    ).rawMessage;
    expect(run1Text).toContain('<user-memory version="1">');
    expect(run1Text).toContain("<context-resources>");

    // A separate queued run-2 is canceled before ever preparing input.
    composed.onRunTerminal({
      runId: "run-2",
      terminal: { type: "canceled" },
    });
    await composed.flush();
    expect(persistedSnapshots).toHaveLength(0);

    // run-1 succeeds -> must still promote and persist v1 watermarks.
    composed.onRunTerminal({
      runId: "run-1",
      terminal: { type: "succeeded" },
    });
    await composed.flush();
    expect(persistedSnapshots).toEqual([
      {
        userMemorySha256: computeUserMemorySha256(v1Memory, "full"),
        contextResourcesSha256: expect.stringMatching(/^[0-9a-f]{64}$/u),
        confirmedRunId: "run-1",
      },
    ]);
    await composed.release();
  });

  it("resets prompt-delivery watermarks when pre-start auto-compaction finishes before run.started", async () => {
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    });
    const persistedSnapshots: Array<ContextPromptDeliveryState | undefined> =
      [];
    const coordinator = createPromptDeliveryCoordinator({
      persistState: async (_ref, stateSnapshot) => {
        persistedSnapshots.push(stateSnapshot);
      },
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    const startedInputs: string[] = [];
    let runNumber = 0;
    const provider: AgentProvider = {
      createSession: async () => ({ threadId: "thread-prestart-compact" }),
      resumeSession: async (prev) => prev,
      startRun: async (_session, input, spec?: ExecutionSpec) => {
        runNumber += 1;
        startedInputs.push(input.text);
        if (runNumber === 2) {
          // Pre-start auto-compaction starts and completes before run.started.
          spec?.onPreStartStatus?.({
            type: "status.changed",
            status: "queued",
            stage: "compacting_context",
          });
          spec?.onPreStartStatus?.({
            type: "status.changed",
            status: "working",
          });
        }
        return completedAgentRun();
      },
      steer: async () => ({ turnId: "unused" }),
      close: async () => undefined,
    };

    const state = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const runLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider,
      runtimeName: "codex",
      runtimeSession: { threadId: "thread-prestart-compact" },
      state,
      prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
      onRunInputDiscarded: (runId, messageIds, outcome) =>
        composed.onRunInputDiscarded({
          runId,
          messageIds,
          ...(outcome ? { outcome } : {}),
        }),
      onRunEvent: (event) => composed.onRunEvent(event),
      onRunTerminal: (runId, terminal) =>
        composed.onRunTerminal({ runId, terminal }),
    });

    const run1Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 1"), messageId: "m-1" },
    ]);
    runLoop.start();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(startedInputs[0]).toContain('<user-memory version="1">');
    expect(startedInputs[0]).toContain("<context-resources>");

    // Run 2 triggers pre-start compaction -> finishes before run.started -> retains resend_required (never NULL).
    const run2Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 2"), messageId: "m-2" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run2Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(startedInputs[1]).not.toContain("<user-memory");
    expect(startedInputs[1]).not.toContain("<context-resources");
    expect(persistedSnapshots.at(-1)).toEqual({
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
      confirmedRunId: run2Id,
    });

    // Run 3 re-delivers authoritative <user-memory-update> and <context-resources-update>.
    const run3Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 3"), messageId: "m-3" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run3Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(startedInputs[2]).toContain('<user-memory-update version="1">');
    expect(startedInputs[2]).toContain("<context-resources-update>");

    await runLoop.drain({ cancelActive: true });
    await composed.release();
  });

  it("binds a single lifecycle source across both features and single-flights concurrent flushes", async () => {
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: [],
    });

    let attempts = 0;
    let releaseRetry!: () => void;
    const persistState = vi.fn<
      NonNullable<PromptDeliveryCoordinatorOptions["persistState"]>
    >(async () => {
      attempts += 1;
      if (attempts === 1) {
        throw new TeamHubRuntimeStateError(503, "Service Unavailable");
      }
      if (attempts === 2) {
        await new Promise<void>((resolve) => {
          releaseRetry = resolve;
        });
      }
    });
    const coordinator = createPromptDeliveryCoordinator({
      persistState,
      logger: silentLogger(),
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    composed.prepareInput(
      { ...makeTestMessage("Hi"), messageId: "m-1" },
      { runId: "run-1" },
    );
    composed.onRunTerminal({
      runId: "run-1",
      terminal: { type: "succeeded" },
    });
    // Wait for initial scheduled microtask persist to fail with 503.
    await vi.waitFor(() => expect(persistState).toHaveBeenCalledTimes(1));

    // Concurrent flush() + flush() + release() must issue exactly ONE retry attempt.
    const pending = Promise.all([
      composed.flush(),
      composed.flush(),
      composed.release(),
    ]);
    await vi.waitFor(() => expect(persistState).toHaveBeenCalledTimes(2));
    releaseRetry();
    await pending;

    expect(persistState).toHaveBeenCalledTimes(2);
  });

  it("resets held watermarks when pre-start compacting_context hands off directly to run.started without native compaction events", async () => {
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    });
    const persistedSnapshots: Array<ContextPromptDeliveryState | undefined> =
      [];
    const coordinator = createPromptDeliveryCoordinator({
      persistState: async (_ref, stateSnapshot) => {
        persistedSnapshots.push(stateSnapshot);
      },
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    const startedInputs: string[] = [];
    let runNumber = 0;
    const provider: AgentProvider = {
      createSession: async () => ({ threadId: "thread-direct-handoff" }),
      resumeSession: async (prev) => prev,
      startRun: async (_session, input, spec?: ExecutionSpec) => {
        runNumber += 1;
        startedInputs.push(input.text);
        if (runNumber === 2) {
          // Pre-start compaction without status: "working" and without native
          // activity.started(recovery, context_compaction) after run.started.
          spec?.onPreStartStatus?.({
            type: "status.changed",
            status: "queued",
            stage: "compacting_context",
          });
          return agentRunWithEvents([
            { type: "run.started" },
            { type: "message.delta", messageId: "out-2", delta: "ok" },
            { type: "run.completed" },
          ]);
        }
        return completedAgentRun();
      },
      steer: async () => ({ turnId: "unused" }),
      close: async () => undefined,
    };

    const state = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const runLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider,
      runtimeName: "codex",
      runtimeSession: { threadId: "thread-direct-handoff" },
      state,
      prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
      onRunInputDiscarded: (runId, messageIds, outcome) =>
        composed.onRunInputDiscarded({
          runId,
          messageIds,
          ...(outcome ? { outcome } : {}),
        }),
      onRunEvent: (event) => composed.onRunEvent(event),
      onRunTerminal: (runId, terminal) =>
        composed.onRunTerminal({ runId, terminal }),
    });

    const run1Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 1"), messageId: "m-1" },
    ]);
    runLoop.start();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(startedInputs[0]).toContain('<user-memory version="1">');
    expect(startedInputs[0]).toContain("<context-resources>");
    expect(persistedSnapshots).toHaveLength(1);

    const run2Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 2"), messageId: "m-2" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run2Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(startedInputs[1]).not.toContain("<user-memory");
    expect(startedInputs[1]).not.toContain("<context-resources");
    expect(persistedSnapshots.at(-1)).toEqual({
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
      confirmedRunId: run2Id,
    });

    // Run 3 re-delivers authoritative <user-memory-update> and <context-resources-update>.
    const run3Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 3"), messageId: "m-3" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run3Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(startedInputs[2]).toContain('<user-memory-update version="1">');
    expect(startedInputs[2]).toContain("<context-resources-update>");

    await runLoop.drain({ cancelActive: true });
    await composed.release();
  });

  it("resets held watermarks when pre-start compacting_context hands off directly to a clean stream end", async () => {
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: [],
    });
    const persistedSnapshots: Array<ContextPromptDeliveryState | undefined> =
      [];
    const coordinator = createPromptDeliveryCoordinator({
      persistState: async (_ref, stateSnapshot) => {
        persistedSnapshots.push(stateSnapshot);
      },
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    const startedInputs: string[] = [];
    let runNumber = 0;
    const provider: AgentProvider = {
      createSession: async () => ({ threadId: "thread-clean-end" }),
      resumeSession: async (prev) => prev,
      startRun: async (_session, input, spec?: ExecutionSpec) => {
        runNumber += 1;
        startedInputs.push(input.text);
        if (runNumber === 2) {
          spec?.onPreStartStatus?.({
            type: "status.changed",
            status: "queued",
            stage: "compacting_context",
          });
          return agentRunWithEvents([{ type: "run.started" }]);
        }
        return completedAgentRun();
      },
      steer: async () => ({ turnId: "unused" }),
      close: async () => undefined,
    };

    const state = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const runLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider,
      runtimeName: "codex",
      runtimeSession: { threadId: "thread-clean-end" },
      state,
      prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
      onRunInputDiscarded: (runId, messageIds, outcome) =>
        composed.onRunInputDiscarded({
          runId,
          messageIds,
          ...(outcome ? { outcome } : {}),
        }),
      onRunEvent: (event) => composed.onRunEvent(event),
      onRunTerminal: (runId, terminal) =>
        composed.onRunTerminal({ runId, terminal }),
    });

    const run1Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 1"), messageId: "m-1" },
    ]);
    runLoop.start();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
    );
    await composed.flush();

    const run2Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 2"), messageId: "m-2" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run2Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(persistedSnapshots.at(-1)).toEqual({
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
      confirmedRunId: run2Id,
    });

    const run3Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 3"), messageId: "m-3" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run3Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(startedInputs[2]).toContain('<user-memory-update version="1">');
    expect(startedInputs[2]).toContain("<context-resources-update>");

    await runLoop.drain({ cancelActive: true });
    await composed.release();
  });

  it("preserves held watermarks when pre-start compacting_context hands off to a failed native compaction activity", async () => {
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    });
    const persistedSnapshots: Array<ContextPromptDeliveryState | undefined> =
      [];
    const coordinator = createPromptDeliveryCoordinator({
      persistState: async (_ref, stateSnapshot) => {
        persistedSnapshots.push(stateSnapshot);
      },
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    const startedInputs: string[] = [];
    let runNumber = 0;
    const provider: AgentProvider = {
      createSession: async () => ({ threadId: "thread-failed-compact" }),
      resumeSession: async (prev) => prev,
      startRun: async (_session, input, spec?: ExecutionSpec) => {
        runNumber += 1;
        startedInputs.push(input.text);
        if (runNumber === 2) {
          spec?.onPreStartStatus?.({
            type: "status.changed",
            status: "queued",
            stage: "compacting_context",
          });
          return agentRunWithEvents([
            { type: "run.started" },
            {
              type: "activity.started",
              activityId: "native-compact-failed",
              kind: "recovery",
              title: "context_compaction",
            },
            {
              type: "activity.finished",
              activityId: "native-compact-failed",
              outcome: "failed",
            },
            { type: "message.delta", messageId: "out-2", delta: "ok" },
            { type: "run.completed" },
          ]);
        }
        return completedAgentRun();
      },
      steer: async () => ({ turnId: "unused" }),
      close: async () => undefined,
    };

    const state = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const runLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider,
      runtimeName: "codex",
      runtimeSession: { threadId: "thread-failed-compact" },
      state,
      prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
      onRunInputDiscarded: (runId, messageIds, outcome) =>
        composed.onRunInputDiscarded({
          runId,
          messageIds,
          ...(outcome ? { outcome } : {}),
        }),
      onRunEvent: (event) => composed.onRunEvent(event),
      onRunTerminal: (runId, terminal) =>
        composed.onRunTerminal({ runId, terminal }),
    });

    const run1Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 1"), messageId: "m-1" },
    ]);
    runLoop.start();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(persistedSnapshots).toHaveLength(1);

    const run2Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 2"), messageId: "m-2" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run2Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    // Failed pre-start compaction preserves held watermarks while advancing confirmedRunId.
    expect(persistedSnapshots.at(-1)).toEqual({
      userMemorySha256: persistedSnapshots[0]?.userMemorySha256,
      contextResourcesSha256: persistedSnapshots[0]?.contextResourcesSha256,
      confirmedRunId: run2Id,
    });

    const run3Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 3"), messageId: "m-3" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run3Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(startedInputs[2]).not.toContain("<user-memory");
    expect(startedInputs[2]).not.toContain("<context-resources");

    await runLoop.drain({ cancelActive: true });
    await composed.release();
  });

  it("escalates to resend_required (never NULL) when pre-start compacting_context hands off to a failed or canceled Run", async () => {
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    };
    const emptyResourcesSnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    };

    for (const failureMode of [
      "clean_close_failed",
      "run_failed_event",
      "user_stop_canceled",
    ] as const) {
      const memories = createUserMemoryTracker();
      const contextResources = createContextResourcesTracker();
      memories.record("agent-1", v1Memory);
      contextResources.record("agent-1", gmailSnapshot);

      const runtimeState = createInMemoryTeamHubRuntimeState();
      seedTestAgentConfig(runtimeState);
      const contextStore = new TeamHubExecutionContextStore({
        client: runtimeState.client,
      });
      await contextStore.start();
      await contextStore.ensure(metaRef, "active");

      const persistedWirePayloads: Array<
        ContextPromptDeliveryState | undefined
      > = [];
      const coordinator = createPromptDeliveryCoordinator({
        persistState: async (ref, stateSnapshot, expectedSessionRevision) => {
          persistedWirePayloads.push(stateSnapshot);
          const wireState = toWirePromptDeliveryState(stateSnapshot);
          await runtimeState.client.setContextPromptDeliveryState({
            context_key: encodeExecutionContextRef(ref),
            epoch: runtimeState.client.epoch,
            ...(expectedSessionRevision !== undefined
              ? { expected_session_revision: expectedSessionRevision }
              : {}),
            ...(wireState ? { prompt_delivery_state: wireState } : {}),
          });
        },
      });
      const composed = composeContextFeatures({
        context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
          .context,
        features: [
          createContextInstructionsFeature({
            contextResources,
            promptDelivery: coordinator,
          }),
          createUserMemoryUpdateFeature({
            memories,
            promptDelivery: coordinator,
          }),
        ],
      });
      await composed.bindSources({ bootstrap: "new" });

      const startedInputs: string[] = [];
      let runNumber = 0;
      let releaseCancelRun!: () => void;
      const run2Started = new Promise<void>((resolve) => {
        releaseCancelRun = resolve;
      });
      const provider: AgentProvider = {
        createSession: async () => ({
          threadId: `thread-prestart-fail-${failureMode}`,
        }),
        resumeSession: async (prev) => prev,
        startRun: async (_session, input, spec?: ExecutionSpec) => {
          runNumber += 1;
          startedInputs.push(input.text);
          if (runNumber === 2) {
            spec?.onPreStartStatus?.({
              type: "status.changed",
              status: "queued",
              stage: "compacting_context",
            });
            if (failureMode === "clean_close_failed") {
              // Mirrors RunnerOperation.#complete(): events stream closes
              // cleanly after run.started before run.wait() rejects.
              return {
                events: (async function* (): AsyncIterable<RunEvent> {
                  yield { type: "run.started" };
                })(),
                wait: async () => {
                  throw new Error("operation.failed after startup compaction");
                },
                cancel: () => undefined,
              };
            }
            if (failureMode === "run_failed_event") {
              return {
                events: (async function* (): AsyncIterable<RunEvent> {
                  yield { type: "run.started" };
                  yield { type: "run.failed", message: "provider crashed" };
                })(),
                wait: async () => {
                  throw new Error("provider crashed");
                },
                cancel: () => undefined,
              };
            }
            // user_stop_canceled: clean event stream close on cancel, then
            // run.wait() rejects with signal abort reason.
            let finishStream!: () => void;
            const streamDone = new Promise<void>((resolve) => {
              finishStream = resolve;
            });
            return {
              events: (async function* (): AsyncIterable<RunEvent> {
                yield { type: "run.started" };
                releaseCancelRun();
                await streamDone;
              })(),
              wait: async () => {
                await streamDone;
                throw (
                  spec?.signal?.reason ?? new Error("canceled by user_stop")
                );
              },
              cancel: () => {
                finishStream();
              },
            };
          }
          return completedAgentRun();
        },
        steer: async () => ({ turnId: "unused" }),
        close: async () => undefined,
      };

      const state = new TestContextRuntimeState({
        databasePath: ":memory:",
        ref: metaRef,
      });
      const runLoop = new RunLoop({
        executionContextRef: metaRef,
        logger: silentLogger(),
        provider,
        runtimeName: "codex",
        runtimeSession: { threadId: `thread-prestart-fail-${failureMode}` },
        state,
        prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
        onRunInputDiscarded: (runId, messageIds, outcome) =>
          composed.onRunInputDiscarded({
            runId,
            messageIds,
            ...(outcome ? { outcome } : {}),
          }),
        onRunEvent: (event) => composed.onRunEvent(event),
        onRunTerminal: (runId, terminal) =>
          composed.onRunTerminal({ runId, terminal }),
      });

      const run1Id = state.enqueueTrustedTurn([
        { ...makeTestMessage("Turn 1"), messageId: "m-1" },
      ]);
      runLoop.start();
      await vi.waitFor(() =>
        expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
      );
      await composed.flush();

      // Revoke memory and apps before Run 2, which triggers pre-start
      // compacting_context and then fails or is canceled.
      memories.record("agent-1", { version: 2, markdown: "" });
      contextResources.record("agent-1", emptyResourcesSnapshot);
      persistedWirePayloads.length = 0;

      const run2Id = state.enqueueTrustedTurn([
        { ...makeTestMessage("Turn 2"), messageId: "m-2" },
      ]);
      runLoop.notifyWorkAvailable();
      if (failureMode === "user_stop_canceled") {
        await run2Started;
        await runLoop.requestCancellation(run2Id);
        await vi.waitFor(() =>
          expect(state.getLocalRun(run2Id)?.status).toBe("canceled"),
        );
      } else {
        await vi.waitFor(() =>
          expect(state.getLocalRun(run2Id)?.status).toBe("failed"),
        );
      }
      await composed.flush();

      // Never persisted NULL/undefined; TeamHub persists resend_required: true.
      expect(persistedWirePayloads).not.toContain(undefined);
      expect(
        (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
      ).toEqual({
        user_memory_resend_required: true,
        context_resources_resend_required: true,
        confirmed_run_id: run2Id,
      });

      // Run 3 delivers explicit revocation/empty updates instead of dropping them.
      const run3Id = state.enqueueTrustedTurn([
        { ...makeTestMessage("Turn 3"), messageId: "m-3" },
      ]);
      runLoop.notifyWorkAvailable();
      await vi.waitFor(() =>
        expect(state.getLocalRun(run3Id)?.status).toBe("succeeded"),
      );
      await composed.flush();
      expect(startedInputs[2]).toContain("<user-memory-update");
      expect(startedInputs[2]).toContain("No memory yet.");
      expect(startedInputs[2]).toContain("<context-resources-update>");
      expect(startedInputs[2]).toContain(REVOKED_CONTEXT_RESOURCES_BODY);

      await runLoop.drain({ cancelActive: true });
      await composed.release();
      await contextStore.close();
    }
  });

  it("escalates held channels to resend_required when pre-start compacting_context fails with no Run 2 offers or ambiguously before run.started, leaving absent channels untouched", async () => {
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    };
    const emptyResourcesSnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    };

    for (const scenario of [
      "no_offers_then_unchanged",
      "no_offers_then_revoked",
      "ambiguous_start_error",
    ] as const) {
      const memories = createUserMemoryTracker();
      const contextResources = createContextResourcesTracker();
      memories.record("agent-1", v1Memory);
      contextResources.record("agent-1", gmailSnapshot);

      const runtimeState = createInMemoryTeamHubRuntimeState();
      seedTestAgentConfig(runtimeState);
      const contextStore = new TeamHubExecutionContextStore({
        client: runtimeState.client,
      });
      await contextStore.start();
      await contextStore.ensure(metaRef, "active");

      const coordinator = createPromptDeliveryCoordinator({
        persistState: async (ref, stateSnapshot, expectedSessionRevision) => {
          const wireState = toWirePromptDeliveryState(stateSnapshot);
          await runtimeState.client.setContextPromptDeliveryState({
            context_key: encodeExecutionContextRef(ref),
            epoch: runtimeState.client.epoch,
            ...(expectedSessionRevision !== undefined
              ? { expected_session_revision: expectedSessionRevision }
              : {}),
            ...(wireState ? { prompt_delivery_state: wireState } : {}),
          });
        },
      });
      const composed = composeContextFeatures({
        context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
          .context,
        features: [
          createContextInstructionsFeature({
            contextResources,
            promptDelivery: coordinator,
          }),
          createUserMemoryUpdateFeature({
            memories,
            promptDelivery: coordinator,
          }),
        ],
      });
      await composed.bindSources({ bootstrap: "new" });

      const startedInputs: string[] = [];
      let runNumber = 0;
      const provider: AgentProvider = {
        createSession: async () => ({
          threadId: `thread-no-offer-${scenario}`,
        }),
        resumeSession: async (prev) => prev,
        startRun: async (_session, input, spec?: ExecutionSpec) => {
          runNumber += 1;
          startedInputs.push(input.text);
          if (runNumber === 2) {
            spec?.onPreStartStatus?.({
              type: "status.changed",
              status: "queued",
              stage: "compacting_context",
            });
            if (scenario === "ambiguous_start_error") {
              throw new Error("transport dropped during pre-start compaction");
            }
            return {
              events: (async function* (): AsyncIterable<RunEvent> {
                yield { type: "run.started" };
              })(),
              wait: async () => {
                throw new Error("operation.failed with no Run 2 offers");
              },
              cancel: () => undefined,
            };
          }
          return completedAgentRun();
        },
        steer: async () => ({ turnId: "unused" }),
        close: async () => undefined,
      };

      const state = new TestContextRuntimeState({
        databasePath: ":memory:",
        ref: metaRef,
      });
      const runLoop = new RunLoop({
        executionContextRef: metaRef,
        logger: silentLogger(),
        provider,
        runtimeName: "codex",
        runtimeSession: { threadId: `thread-no-offer-${scenario}` },
        state,
        prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
        onRunInputDiscarded: (runId, messageIds, outcome) =>
          composed.onRunInputDiscarded({
            runId,
            messageIds,
            ...(outcome ? { outcome } : {}),
          }),
        onRunEvent: (event) => composed.onRunEvent(event),
        onRunTerminal: (runId, terminal) =>
          composed.onRunTerminal({ runId, terminal }),
      });

      const run1Id = state.enqueueTrustedTurn([
        { ...makeTestMessage("Turn 1"), messageId: "m-1" },
      ]);
      runLoop.start();
      await vi.waitFor(() =>
        expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
      );
      await composed.flush();

      // Run 2 has unchanged resources & memory (zero offers), yet pre-start
      // compacting_context fails -> held channels must escalate to resend_required.
      const run2Id = state.enqueueTrustedTurn([
        { ...makeTestMessage("Turn 2"), messageId: "m-2" },
      ]);
      runLoop.notifyWorkAvailable();
      await vi.waitFor(() =>
        expect(state.getLocalRun(run2Id)?.status).toBe("failed"),
      );
      await composed.flush();
      expect(startedInputs[1]).toBe("Turn 2");
      expect(
        (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
      ).toEqual({
        user_memory_resend_required: true,
        context_resources_resend_required: true,
        confirmed_run_id: run2Id,
      });

      if (scenario === "no_offers_then_revoked") {
        memories.record("agent-1", { version: 2, markdown: "" });
        contextResources.record("agent-1", emptyResourcesSnapshot);
      }

      const run3Id = state.enqueueTrustedTurn([
        { ...makeTestMessage("Turn 3"), messageId: "m-3" },
      ]);
      runLoop.notifyWorkAvailable();
      await vi.waitFor(() =>
        expect(state.getLocalRun(run3Id)?.status).toBe("succeeded"),
      );
      await composed.flush();
      expect(startedInputs[2]).toContain("<user-memory-update");
      expect(startedInputs[2]).toContain("<context-resources-update>");
      if (scenario === "no_offers_then_revoked") {
        expect(startedInputs[2]).toContain("No memory yet.");
        expect(startedInputs[2]).toContain(REVOKED_CONTEXT_RESOURCES_BODY);
      } else {
        expect(startedInputs[2]).toContain("Keep updates concise");
        expect(startedInputs[2]).toContain("gmail");
      }

      await runLoop.drain({ cancelActive: true });
      await composed.release();
      await contextStore.close();
    }

    // Verify definitely_not_started pre-start failure does NOT mark held
    // watermarks resend_required, and canceled compaction leaves absent
    // channels untouched while escalating only the held channel.
    const dnsMemories = createUserMemoryTracker();
    const dnsResources = createContextResourcesTracker();
    dnsMemories.record("agent-1", v1Memory);
    dnsResources.record("agent-1", gmailSnapshot);
    const dnsPersists: Array<ContextPromptDeliveryState | undefined> = [];
    const dnsCoordinator = createPromptDeliveryCoordinator({
      persistState: async (_ref, stateSnapshot) => {
        dnsPersists.push(stateSnapshot);
      },
    });
    const dnsComposed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources: dnsResources,
          promptDelivery: dnsCoordinator,
        }),
        createUserMemoryUpdateFeature({
          memories: dnsMemories,
          promptDelivery: dnsCoordinator,
        }),
      ],
    });
    await dnsComposed.bindSources({ bootstrap: "new" });
    let dnsRunNumber = 0;
    const dnsState = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const dnsLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider: {
        createSession: async () => ({ threadId: "thread-dns-prestart" }),
        resumeSession: async (prev) => prev,
        startRun: async (_session, _input, spec?: ExecutionSpec) => {
          dnsRunNumber += 1;
          if (dnsRunNumber >= 2) {
            spec?.onPreStartStatus?.({
              type: "status.changed",
              status: "queued",
              stage: "compacting_context",
            });
            throw new ProviderRunStartError(
              "definitely_not_started",
              "rejected before start",
            );
          }
          return completedAgentRun();
        },
        steer: async () => ({ turnId: "unused" }),
        close: async () => undefined,
      },
      runtimeName: "codex",
      runtimeSession: { threadId: "thread-dns-prestart" },
      state: dnsState,
      prepareInput: (msg, ctx) => dnsComposed.prepareInput(msg, ctx),
      onRunInputDiscarded: (runId, messageIds, outcome) =>
        dnsComposed.onRunInputDiscarded({
          runId,
          messageIds,
          ...(outcome ? { outcome } : {}),
        }),
      onRunEvent: (event) => dnsComposed.onRunEvent(event),
      onRunTerminal: (runId, terminal) =>
        dnsComposed.onRunTerminal({ runId, terminal }),
    });
    const dnsRun1 = dnsState.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 1"), messageId: "m-dns-1" },
    ]);
    dnsLoop.start();
    await vi.waitFor(() =>
      expect(dnsState.getLocalRun(dnsRun1)?.status).toBe("succeeded"),
    );
    await dnsComposed.flush();
    expect(dnsPersists).toHaveLength(1);
    const dnsRun2 = dnsState.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 2"), messageId: "m-dns-2" },
    ]);
    dnsLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(dnsState.getLocalRun(dnsRun2)?.status).toBe("failed"),
    );
    await dnsComposed.flush();
    // Held watermarks stay confirmed (never resendRequired) while confirmedRunId advances.
    expect(dnsPersists.at(-1)).toEqual({
      userMemorySha256: dnsPersists[0]?.userMemorySha256,
      contextResourcesSha256: dnsPersists[0]?.contextResourcesSha256,
      confirmedRunId: dnsRun2,
    });
    await dnsLoop.drain({ cancelActive: true });
    await dnsComposed.release();

    const partialPersists: Array<ContextPromptDeliveryState | undefined> = [];
    const partialCoordinator = createPromptDeliveryCoordinator({
      persistState: async (_ref, stateSnapshot) => {
        partialPersists.push(stateSnapshot);
      },
    });
    const partialSlot = partialCoordinator.forContext(
      makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        lastClaimedRunId: "run-1",
        promptDeliveryState: {
          userMemorySha256: "sha-m1",
          confirmedRunId: "run-1",
        },
      }).context,
    );
    partialSlot.observeRunEvent({
      type: "activity.started",
      activityId: "compact-partial",
      kind: "recovery",
      title: "context_compaction",
    });
    partialSlot.observeRunEvent({
      type: "activity.finished",
      activityId: "compact-partial",
      outcome: "canceled",
    });
    await partialSlot.flush();
    expect(partialSlot.heldUserMemorySha256).toBeUndefined();
    expect(partialSlot.userMemoryResendRequired).toBe(true);
    expect(partialSlot.heldContextResourcesSha256).toBeUndefined();
    expect(partialSlot.contextResourcesResendRequired).toBe(false);
    expect(partialPersists).toEqual([
      { userMemoryResendRequired: true, confirmedRunId: "run-1" },
    ]);
  });

  it("preserves active Run offers across pre-start and mid-run compaction so ambiguous failure escalates to resend_required and post-compaction steer promotes cleanly", async () => {
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail", "slack", "notion"],
      webSearchKeyBackends: ["tavily"],
    };
    const slackSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["slack"],
      connectableAppKeys: ["gmail", "slack", "notion"],
      webSearchKeyBackends: ["tavily"],
    };
    const notionSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["notion"],
      connectableAppKeys: ["gmail", "slack", "notion"],
      webSearchKeyBackends: ["tavily"],
    };
    const emptyResourcesSnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    };
    const v3Memory: AgentUserMemory = {
      version: 3,
      markdown: `${v2Memory.markdown}- Post-compaction steer preference\n`,
    };

    // 1) Pre-start compacting_context -> working OR run.started -> message.delta
    // clears held watermarks while preserving Run 2's prepared offers as
    // compacted; when Run 2 then fails ambiguously, TeamHub persists
    // resend_required (NOT NULL) so Run 3 emits explicit revocations.
    for (const compactMode of [
      "prestart_working",
      "poststart_delta",
    ] as const) {
      const memories = createUserMemoryTracker();
      const contextResources = createContextResourcesTracker();
      memories.record("agent-1", v1Memory);
      contextResources.record("agent-1", gmailSnapshot);

      const runtimeState = createInMemoryTeamHubRuntimeState();
      seedTestAgentConfig(runtimeState);
      const contextStore = new TeamHubExecutionContextStore({
        client: runtimeState.client,
      });
      await contextStore.start();
      await contextStore.ensure(metaRef, "active");

      const coordinator = createPromptDeliveryCoordinator({
        persistState: async (ref, stateSnapshot, expectedSessionRevision) => {
          const wireState = toWirePromptDeliveryState(stateSnapshot);
          await runtimeState.client.setContextPromptDeliveryState({
            context_key: encodeExecutionContextRef(ref),
            epoch: runtimeState.client.epoch,
            ...(expectedSessionRevision !== undefined
              ? { expected_session_revision: expectedSessionRevision }
              : {}),
            ...(wireState ? { prompt_delivery_state: wireState } : {}),
          });
        },
      });
      const composed = composeContextFeatures({
        context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
          .context,
        features: [
          createContextInstructionsFeature({
            contextResources,
            promptDelivery: coordinator,
          }),
          createUserMemoryUpdateFeature({
            memories,
            promptDelivery: coordinator,
          }),
        ],
      });
      await composed.bindSources({ bootstrap: "new" });

      const startedInputs: string[] = [];
      let runNumber = 0;
      const provider: AgentProvider = {
        createSession: async () => ({
          threadId: `thread-compacted-offer-${compactMode}`,
        }),
        resumeSession: async (prev) => prev,
        startRun: async (_session, input, spec?: ExecutionSpec) => {
          runNumber += 1;
          startedInputs.push(input.text);
          if (runNumber === 2) {
            spec?.onPreStartStatus?.({
              type: "status.changed",
              status: "queued",
              stage: "compacting_context",
            });
            if (compactMode === "prestart_working") {
              spec?.onPreStartStatus?.({
                type: "status.changed",
                status: "working",
              });
              return {
                events: (async function* (): AsyncIterable<RunEvent> {
                  yield { type: "run.started" };
                })(),
                wait: async () => {
                  throw new Error("failed after prestart compaction");
                },
                cancel: () => undefined,
              };
            }
            return {
              events: (async function* (): AsyncIterable<RunEvent> {
                yield { type: "run.started" };
                yield {
                  type: "message.delta",
                  messageId: "out-2",
                  delta: "hi",
                };
              })(),
              wait: async () => {
                throw new Error("failed after delta resolved compaction");
              },
              cancel: () => undefined,
            };
          }
          return completedAgentRun();
        },
        steer: async () => ({ turnId: "unused" }),
        close: async () => undefined,
      };

      const state = new TestContextRuntimeState({
        databasePath: ":memory:",
        ref: metaRef,
      });
      const runLoop = new RunLoop({
        executionContextRef: metaRef,
        logger: silentLogger(),
        provider,
        runtimeName: "codex",
        runtimeSession: { threadId: `thread-compacted-offer-${compactMode}` },
        state,
        prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
        onRunInputDiscarded: (runId, messageIds, outcome) =>
          composed.onRunInputDiscarded({
            runId,
            messageIds,
            ...(outcome ? { outcome } : {}),
          }),
        onRunEvent: (event) => composed.onRunEvent(event),
        onRunTerminal: (runId, terminal) =>
          composed.onRunTerminal({ runId, terminal }),
      });

      const run1Id = state.enqueueTrustedTurn([
        { ...makeTestMessage("Turn 1"), messageId: "m-1" },
      ]);
      runLoop.start();
      await vi.waitFor(() =>
        expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
      );
      await composed.flush();

      // Run 2 prepares v2Memory + slackSnapshot offers, compacts, then fails.
      memories.record("agent-1", v2Memory);
      contextResources.record("agent-1", slackSnapshot);
      const run2Id = state.enqueueTrustedTurn([
        { ...makeTestMessage("Turn 2"), messageId: "m-2" },
      ]);
      runLoop.notifyWorkAvailable();
      await vi.waitFor(() =>
        expect(state.getLocalRun(run2Id)?.status).toBe("failed"),
      );
      await composed.flush();
      expect(startedInputs[1]).toContain('<user-memory-update version="2">');
      expect(startedInputs[1]).toContain("slack");
      expect(
        (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
      ).toEqual({
        user_memory_resend_required: true,
        context_resources_resend_required: true,
        confirmed_run_id: run2Id,
      });

      // Full revocation before Run 3 must deliver explicit revocation/empty updates.
      memories.record("agent-1", { version: 3, markdown: "" });
      contextResources.record("agent-1", emptyResourcesSnapshot);
      const run3Id = state.enqueueTrustedTurn([
        { ...makeTestMessage("Turn 3"), messageId: "m-3" },
      ]);
      runLoop.notifyWorkAvailable();
      await vi.waitFor(() =>
        expect(state.getLocalRun(run3Id)?.status).toBe("succeeded"),
      );
      await composed.flush();
      expect(startedInputs[2]).toContain("<user-memory-update");
      expect(startedInputs[2]).toContain("No memory yet.");
      expect(startedInputs[2]).toContain("<context-resources-update>");
      expect(startedInputs[2]).toContain(REVOKED_CONTEXT_RESOURCES_BODY);

      await runLoop.drain({ cancelActive: true });
      await composed.release();
      await contextStore.close();
    }

    // 2) Mid-run native compaction followed by a post-compaction steer inside
    // a succeeded Run delivers fresh initial blocks on the steer and promotes
    // the steer's watermarks cleanly on terminal success.
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", gmailSnapshot);

    const runtimeState = createInMemoryTeamHubRuntimeState();
    seedTestAgentConfig(runtimeState);
    const contextStore = new TeamHubExecutionContextStore({
      client: runtimeState.client,
    });
    await contextStore.start();
    await contextStore.ensure(metaRef, "active");

    const coordinator = createPromptDeliveryCoordinator({
      persistState: async (ref, stateSnapshot, expectedSessionRevision) => {
        const wireState = toWirePromptDeliveryState(stateSnapshot);
        await runtimeState.client.setContextPromptDeliveryState({
          context_key: encodeExecutionContextRef(ref),
          epoch: runtimeState.client.epoch,
          ...(expectedSessionRevision !== undefined
            ? { expected_session_revision: expectedSessionRevision }
            : {}),
          ...(wireState ? { prompt_delivery_state: wireState } : {}),
        });
      },
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    const startedInputs: string[] = [];
    const steeredInputs: string[] = [];
    let runNumber = 0;
    let signalCompacted!: () => void;
    const compactedObserved = new Promise<void>((resolve) => {
      signalCompacted = resolve;
    });
    let completeRun2!: () => void;
    const run2Done = new Promise<void>((resolve) => {
      completeRun2 = resolve;
    });

    const provider: AgentProvider = {
      createSession: async () => ({ threadId: "thread-midrun-steer" }),
      resumeSession: async (prev) => prev,
      startRun: async (_session, input) => {
        runNumber += 1;
        startedInputs.push(input.text);
        if (runNumber === 2) {
          return {
            events: (async function* (): AsyncIterable<RunEvent> {
              yield { type: "run.started" };
              yield {
                type: "activity.started",
                activityId: "midrun-compact-1",
                kind: "recovery",
                title: "context_compaction",
              };
              yield {
                type: "activity.finished",
                activityId: "midrun-compact-1",
                outcome: "succeeded",
              };
              signalCompacted();
              await run2Done;
              yield { type: "run.completed" };
            })(),
            wait: async () => {
              await run2Done;
              return { finalResponse: "done" };
            },
            cancel: () => completeRun2(),
          };
        }
        return completedAgentRun();
      },
      steer: async (_run, options) => {
        steeredInputs.push(options.input.text);
        return { turnId: "steer-turn-1" };
      },
      close: async () => undefined,
    };

    const state = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const runLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider,
      runtimeName: "codex",
      runtimeSession: { threadId: "thread-midrun-steer" },
      state,
      prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
      onRunInputDiscarded: (runId, messageIds, outcome) =>
        composed.onRunInputDiscarded({
          runId,
          messageIds,
          ...(outcome ? { outcome } : {}),
        }),
      onRunEvent: (event) => composed.onRunEvent(event),
      onRunTerminal: (runId, terminal) =>
        composed.onRunTerminal({ runId, terminal }),
    });

    const run1Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 1"), messageId: "m-1" },
    ]);
    runLoop.start();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
    );
    await composed.flush();

    memories.record("agent-1", v2Memory);
    contextResources.record("agent-1", slackSnapshot);
    const run2Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 2"), messageId: "m-2" },
    ]);
    runLoop.notifyWorkAvailable();
    await compactedObserved;
    await vi.waitFor(async () => {
      await composed.flush();
      expect(
        (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
      ).toEqual({
        user_memory_resend_required: true,
        context_resources_resend_required: true,
        confirmed_run_id: run1Id,
      });
    });

    // Post-compaction steer sees resend_required: true and compacted pre-steer offer,
    // so it injects authoritative <user-memory-update> and <context-resources-update> blocks.
    memories.record("agent-1", v3Memory);
    contextResources.record("agent-1", notionSnapshot);
    const steerGroup = state.openSteerGroup([
      { ...makeTestMessage("Steer after compact"), messageId: "m-steer" },
    ]);
    await runLoop.steer(
      steerGroup.groupId,
      steerGroup.messages,
      new AbortController().signal,
    );
    expect(steeredInputs).toHaveLength(1);
    expect(steeredInputs[0]).toContain('<user-memory-update version="3">');
    expect(steeredInputs[0]).toContain("<context-resources-update>");
    expect(steeredInputs[0]).toContain("notion");

    completeRun2();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run2Id)?.status).toBe("succeeded"),
    );
    await composed.flush();

    // Confirmed watermarks match the post-compaction steer's v3Memory + notionSnapshot.
    expect(
      (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
    ).toEqual({
      user_memory_sha256: computeUserMemorySha256(v3Memory, "full"),
      context_resources_sha256: computeContextResourcesSha256(
        renderContextResourcesBody(notionSnapshot, {
          contextKind: "meta",
          tier: "full",
        })!,
        { contextKind: "meta", tier: "full" },
      ),
      confirmed_run_id: run2Id,
    });

    // Run 3 with unchanged v3Memory + notionSnapshot sends plain text.
    const run3Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 3"), messageId: "m-3" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run3Id)?.status).toBe("succeeded"),
    );
    expect(startedInputs[2]).toBe("Turn 3");

    await runLoop.drain({ cancelActive: true });
    await composed.release();
    await contextStore.close();
  });

  it("converges A -> failed B -> A and A -> failed B -> retry B across same session and sleep/reactivation", async () => {
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail", "slack"],
      webSearchKeyBackends: ["tavily"],
    };
    const slackSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["slack"],
      connectableAppKeys: ["gmail", "slack"],
      webSearchKeyBackends: ["exa"],
    };
    const shaMemA = computeUserMemorySha256(v1Memory, "full");
    const shaMemB = computeUserMemorySha256(v2Memory, "full");
    const shaResGmail = computeContextResourcesSha256(
      renderContextResourcesBody(gmailSnapshot, {
        contextKind: "meta",
        tier: "full",
      })!,
      { contextKind: "meta", tier: "full" },
    );
    const shaResSlack = computeContextResourcesSha256(
      renderContextResourcesBody(slackSnapshot, {
        contextKind: "meta",
        tier: "full",
      })!,
      { contextKind: "meta", tier: "full" },
    );

    // Part 1: Same session A -> failed B -> A.
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", gmailSnapshot);
    const runtimeState = createInMemoryTeamHubRuntimeState();
    seedTestAgentConfig(runtimeState);
    const contextStore = new TeamHubExecutionContextStore({
      client: runtimeState.client,
    });
    await contextStore.start();
    await contextStore.ensure(metaRef, "active");

    const buildCoordinator = () =>
      createPromptDeliveryCoordinator({
        persistState: async (ref, state, expectedSessionRevision) => {
          const wireState = toWirePromptDeliveryState(state);
          await runtimeState.client.setContextPromptDeliveryState({
            context_key: encodeExecutionContextRef(ref),
            epoch: runtimeState.client.epoch,
            ...(expectedSessionRevision !== undefined
              ? { expected_session_revision: expectedSessionRevision }
              : {}),
            ...(wireState ? { prompt_delivery_state: wireState } : {}),
          });
        },
        onInvalidated: (ref, state) =>
          contextStore.observePromptDeliveryState(ref, state),
        onPersisted: (ref, state) =>
          contextStore.observePromptDeliveryState(ref, state),
      });

    const coordinator1 = buildCoordinator();
    const composed1 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: contextStore.cached(metaRef)?.promptDeliveryState,
      }).context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator1,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator1,
        }),
      ],
    });
    await composed1.bindSources({ bootstrap: "new" });

    // Run 1: A & Gmail succeed -> confirmed.
    const run1 = composed1.prepareInput(
      { ...makeTestMessage("Turn 1"), messageId: "m-1" },
      { runId: "run-1" },
    ).rawMessage;
    expect(run1).toContain('<user-memory version="1">');
    expect(run1).toContain("<context-resources>");
    composed1.onRunTerminal({
      runId: "run-1",
      terminal: { type: "succeeded" },
    });
    await composed1.flush();
    expect(contextStore.cached(metaRef)?.promptDeliveryState).toEqual({
      userMemorySha256: shaMemA,
      contextResourcesSha256: shaResGmail,
      confirmedRunId: "run-1",
    });

    // Run 2: B & Slack offered, then Run 2 fails ambiguously -> resend_required persisted.
    memories.record("agent-1", v2Memory);
    contextResources.record("agent-1", slackSnapshot);
    const run2 = composed1.prepareInput(
      { ...makeTestMessage("Turn 2"), messageId: "m-2" },
      { runId: "run-2" },
    ).rawMessage;
    expect(run2).toContain('<user-memory-update version="2">');
    expect(run2).toContain("slack");
    composed1.onRunTerminal({
      runId: "run-2",
      terminal: { type: "failed", error: "http 400" },
    });
    await composed1.flush();
    expect(contextStore.cached(metaRef)?.promptDeliveryState).toEqual({
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
      confirmedRunId: "run-2",
    });

    // Revert back to A & Gmail in the same session (monotonic rollback version
    // with identical markdown hash): Run 3 MUST emit authoritative updates!
    memories.record("agent-1", { version: 3, markdown: v1Memory.markdown });
    contextResources.record("agent-1", gmailSnapshot);
    const run3 = composed1.prepareInput(
      { ...makeTestMessage("Turn 3"), messageId: "m-3" },
      { runId: "run-3" },
    ).rawMessage;
    expect(run3).toContain('<user-memory-update version="3">');
    expect(run3).toContain("<context-resources-update>");
    expect(run3).toContain("these apps had an account you can use: gmail.");
    expect(run3).not.toContain("these apps had an account you can use: slack");
    // A steer inside Run 3 with unchanged A & Gmail is suppressed within Run 3.
    const run3Steer = composed1.prepareInput(
      { ...makeTestMessage("Turn 3 steer"), messageId: "m-3-steer" },
      { runId: "run-3" },
    ).rawMessage;
    expect(run3Steer).toBe("Turn 3 steer");

    composed1.onRunTerminal({
      runId: "run-3",
      terminal: { type: "succeeded" },
    });
    await composed1.flush();
    expect(contextStore.cached(metaRef)?.promptDeliveryState).toEqual({
      userMemorySha256: shaMemA,
      contextResourcesSha256: shaResGmail,
      confirmedRunId: "run-3",
    });

    // Run 4 unchanged sends nothing.
    expect(
      composed1.prepareInput(
        { ...makeTestMessage("Turn 4"), messageId: "m-4" },
        { runId: "run-4" },
      ).rawMessage,
    ).toBe("Turn 4");

    // Part 2: Across sleep/reactivation (A -> failed B -> release -> rebind -> A).
    memories.record("agent-1", { version: 4, markdown: v2Memory.markdown });
    contextResources.record("agent-1", slackSnapshot);
    runtimeState.recordClaimedRun(
      { kind: "meta", agent_id: metaRef.agentId, room_id: metaRef.roomId },
      "run-5",
    );
    composed1.prepareInput(
      { ...makeTestMessage("Turn 5"), messageId: "m-5" },
      { runId: "run-5" },
    );
    composed1.onRunTerminal({
      runId: "run-5",
      terminal: { type: "canceled" },
    });
    await composed1.flush();
    await composed1.release();

    // Simulate process restart / reactivation with a brand-new store & coordinator reading TeamHub.
    const freshStore = new TeamHubExecutionContextStore({
      client: runtimeState.client,
    });
    await freshStore.start();
    const rehydrated = await freshStore.get(metaRef);
    expect(rehydrated?.promptDeliveryState).toEqual({
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
      confirmedRunId: "run-5",
    });
    const coordinator2 = createPromptDeliveryCoordinator({
      persistState: async (ref, state) => {
        const wireState = toWirePromptDeliveryState(state);
        await runtimeState.client.setContextPromptDeliveryState({
          context_key: encodeExecutionContextRef(ref),
          epoch: runtimeState.client.epoch,
          ...(wireState ? { prompt_delivery_state: wireState } : {}),
        });
      },
      onInvalidated: (ref, state) =>
        freshStore.observePromptDeliveryState(ref, state),
      onPersisted: (ref, state) =>
        freshStore.observePromptDeliveryState(ref, state),
    });
    const composed2 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: rehydrated?.promptDeliveryState,
        lastClaimedRunId: rehydrated?.lastClaimedRunId,
      }).context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator2,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator2,
        }),
      ],
    });
    await composed2.bindSources({ bootstrap: "restored" });

    // Revert back to A & Gmail after reactivation -> MUST still emit updates!
    memories.record("agent-1", { version: 5, markdown: v1Memory.markdown });
    contextResources.record("agent-1", gmailSnapshot);
    const afterWake = composed2.prepareInput(
      { ...makeTestMessage("After wake"), messageId: "m-6" },
      { runId: "run-6" },
    ).rawMessage;
    expect(afterWake).toContain('<user-memory-update version="5">');
    expect(afterWake).toContain("<context-resources-update>");
    expect(afterWake).toContain("gmail");
    composed2.onRunTerminal({
      runId: "run-6",
      terminal: { type: "succeeded" },
    });
    await composed2.flush();
    expect((await freshStore.get(metaRef))?.promptDeliveryState).toEqual({
      userMemorySha256: shaMemA,
      contextResourcesSha256: shaResGmail,
      confirmedRunId: "run-6",
    });

    // Run 7 unchanged sends nothing.
    expect(
      composed2.prepareInput(
        { ...makeTestMessage("Quiet"), messageId: "m-7" },
        { runId: "run-7" },
      ).rawMessage,
    ).toBe("Quiet");

    // Part 3: A -> failed B -> retry B still converges cleanly.
    memories.record("agent-1", { version: 6, markdown: v2Memory.markdown });
    contextResources.record("agent-1", slackSnapshot);
    composed2.prepareInput(
      { ...makeTestMessage("Fail B"), messageId: "m-8" },
      { runId: "run-8" },
    );
    composed2.onRunTerminal({
      runId: "run-8",
      terminal: { type: "failed", error: "timeout" },
    });
    await composed2.flush();

    const retryB = composed2.prepareInput(
      { ...makeTestMessage("Retry B"), messageId: "m-9" },
      { runId: "run-9" },
    ).rawMessage;
    expect(retryB).toContain('<user-memory-update version="6">');
    expect(retryB).toContain("<context-resources-update>");
    expect(retryB).toContain("slack");
    composed2.onRunTerminal({
      runId: "run-9",
      terminal: { type: "succeeded" },
    });
    await composed2.flush();
    expect((await freshStore.get(metaRef))?.promptDeliveryState).toEqual({
      userMemorySha256: shaMemB,
      contextResourcesSha256: shaResSlack,
      confirmedRunId: "run-9",
    });
    expect(
      composed2.prepareInput(
        { ...makeTestMessage("Still B"), messageId: "m-10" },
        { runId: "run-10" },
      ).rawMessage,
    ).toBe("Still B");

    await composed2.release();
    await contextStore.close();
    await freshStore.close();
  });

  it("converges empty -> failed B -> empty (revoked) in same session and across reactivation", async () => {
    const slackSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["slack"],
      connectableAppKeys: ["slack"],
      webSearchKeyBackends: ["exa"],
    };
    const emptyResourcesSnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    };
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    const runtimeState = createInMemoryTeamHubRuntimeState();
    seedTestAgentConfig(runtimeState);
    const contextStore = new TeamHubExecutionContextStore({
      client: runtimeState.client,
    });
    await contextStore.start();
    await contextStore.ensure(metaRef, "active");

    const persistToTeamHub: NonNullable<
      PromptDeliveryCoordinatorOptions["persistState"]
    > = async (ref, state) => {
      const wireState = toWirePromptDeliveryState(state);
      await runtimeState.client.setContextPromptDeliveryState({
        context_key: encodeExecutionContextRef(ref),
        epoch: runtimeState.client.epoch,
        ...(wireState ? { prompt_delivery_state: wireState } : {}),
      });
    };

    // Part 1: Same session empty -> failed B -> empty.
    const coordinator1 = createPromptDeliveryCoordinator({
      persistState: persistToTeamHub,
      onInvalidated: (ref, state) =>
        contextStore.observePromptDeliveryState(ref, state),
      onPersisted: (ref, state) =>
        contextStore.observePromptDeliveryState(ref, state),
    });
    const composed1 = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator1,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator1,
        }),
      ],
    });
    await composed1.bindSources({ bootstrap: "new" });

    // Start empty: nothing delivered; completed run persists confirmedRunId anchor.
    contextResources.record("agent-1", emptyResourcesSnapshot);
    expect(
      composed1.prepareInput(
        { ...makeTestMessage("Empty start"), messageId: "m-0" },
        { runId: "run-0" },
      ).rawMessage,
    ).toBe("Empty start");
    composed1.onRunTerminal({
      runId: "run-0",
      terminal: { type: "succeeded" },
    });
    await composed1.flush();
    expect((await contextStore.get(metaRef))?.promptDeliveryState).toEqual({
      confirmedRunId: "run-0",
    });

    // Run 1 offers B & Slack, then fails ambiguously.
    memories.record("agent-1", v2Memory);
    contextResources.record("agent-1", slackSnapshot);
    const failedOffer = composed1.prepareInput(
      { ...makeTestMessage("Offer B"), messageId: "m-1" },
      { runId: "run-1" },
    ).rawMessage;
    expect(failedOffer).toContain('<user-memory version="2">');
    expect(failedOffer).toContain("<context-resources>");
    composed1.onRunTerminal({
      runId: "run-1",
      terminal: { type: "failed", error: "provider" },
    });
    await composed1.flush();
    expect((await contextStore.get(metaRef))?.promptDeliveryState).toEqual({
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
      confirmedRunId: "run-1",
    });

    // Revoke everything back to empty -> Run 2 MUST emit explicit empty/revocation updates!
    memories.record("agent-1", { version: 3, markdown: "" });
    contextResources.record("agent-1", emptyResourcesSnapshot);
    const sameSessionEmpty = composed1.prepareInput(
      { ...makeTestMessage("Revoked same session"), messageId: "m-2" },
      { runId: "run-2" },
    ).rawMessage;
    expect(sameSessionEmpty).toContain("<user-memory-update");
    expect(sameSessionEmpty).toContain("No memory yet.");
    expect(sameSessionEmpty).toContain("<context-resources-update>");
    expect(sameSessionEmpty).toContain(REVOKED_CONTEXT_RESOURCES_BODY);

    // Part 2: Fail Run 2 ambiguously as well, release, and reactivate with a fresh store/coordinator.
    runtimeState.recordClaimedRun(
      { kind: "meta", agent_id: metaRef.agentId, room_id: metaRef.roomId },
      "run-2",
    );
    composed1.onRunTerminal({
      runId: "run-2",
      terminal: { type: "canceled" },
    });
    await composed1.flush();
    await composed1.release();

    const freshStore = new TeamHubExecutionContextStore({
      client: runtimeState.client,
    });
    await freshStore.start();
    const rehydrated = await freshStore.get(metaRef);
    expect(rehydrated?.promptDeliveryState).toEqual({
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
      confirmedRunId: "run-2",
    });

    const coordinator2 = createPromptDeliveryCoordinator({
      persistState: persistToTeamHub,
      onInvalidated: (ref, state) =>
        freshStore.observePromptDeliveryState(ref, state),
      onPersisted: (ref, state) =>
        freshStore.observePromptDeliveryState(ref, state),
    });
    const composed2 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: rehydrated?.promptDeliveryState,
        lastClaimedRunId: rehydrated?.lastClaimedRunId,
      }).context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator2,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator2,
        }),
      ],
    });
    await composed2.bindSources({ bootstrap: "restored" });

    const afterWakeEmpty = composed2.prepareInput(
      { ...makeTestMessage("Revoked after wake"), messageId: "m-3" },
      { runId: "run-3" },
    ).rawMessage;
    expect(afterWakeEmpty).toContain("<user-memory-update");
    expect(afterWakeEmpty).toContain("No memory yet.");
    expect(afterWakeEmpty).toContain("<context-resources-update>");
    expect(afterWakeEmpty).toContain(REVOKED_CONTEXT_RESOURCES_BODY);
    composed2.onRunTerminal({
      runId: "run-3",
      terminal: { type: "succeeded" },
    });
    await composed2.flush();

    const persistedEmpty = (await freshStore.get(metaRef))?.promptDeliveryState;
    expect(persistedEmpty?.userMemoryResendRequired).toBeUndefined();
    expect(persistedEmpty?.contextResourcesResendRequired).toBeUndefined();
    expect(persistedEmpty?.userMemorySha256).toMatch(/^[0-9a-f]{64}$/u);
    expect(persistedEmpty?.contextResourcesSha256).toMatch(/^[0-9a-f]{64}$/u);

    // Run 4 still empty sends nothing.
    expect(
      composed2.prepareInput(
        { ...makeTestMessage("Still empty"), messageId: "m-4" },
        { runId: "run-4" },
      ).rawMessage,
    ).toBe("Still empty");

    await composed2.release();
    await contextStore.close();
    await freshStore.close();
  });

  it("keeps untouched channel confirmed when only the other channel fails ambiguously", async () => {
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    };
    const shaResGmail = computeContextResourcesSha256(
      renderContextResourcesBody(gmailSnapshot, {
        contextKind: "meta",
        tier: "full",
      })!,
      { contextKind: "meta", tier: "full" },
    );
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", gmailSnapshot);
    const persistedSnapshots: Array<ContextPromptDeliveryState | undefined> =
      [];
    const coordinator = createPromptDeliveryCoordinator({
      persistState: async (_ref, state) => {
        persistedSnapshots.push(state);
      },
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    // Run 1 confirms both channels.
    composed.prepareInput(
      { ...makeTestMessage("Turn 1"), messageId: "m-1" },
      { runId: "run-1" },
    );
    composed.onRunTerminal({
      runId: "run-1",
      terminal: { type: "succeeded" },
    });
    await composed.flush();

    // Only userMemory changes to B; contextResources stays Gmail (not offered on Run 2).
    memories.record("agent-1", v2Memory);
    const run2Input = composed.prepareInput(
      { ...makeTestMessage("Turn 2"), messageId: "m-2" },
      { runId: "run-2" },
    ).rawMessage;
    expect(run2Input).toContain('<user-memory-update version="2">');
    expect(run2Input).not.toContain("<context-resources");

    composed.onRunTerminal({
      runId: "run-2",
      terminal: { type: "failed", error: "provider" },
    });
    await composed.flush();

    expect(persistedSnapshots).toHaveLength(2);
    expect(persistedSnapshots[1]).toEqual({
      userMemoryResendRequired: true,
      contextResourcesSha256: shaResGmail,
      confirmedRunId: "run-2",
    });

    // Reverting userMemory to A re-emits ONLY userMemory; contextResources stays suppressed.
    memories.record("agent-1", { version: 3, markdown: v1Memory.markdown });
    const run3Input = composed.prepareInput(
      { ...makeTestMessage("Turn 3"), messageId: "m-3" },
      { runId: "run-3" },
    ).rawMessage;
    expect(run3Input).toContain('<user-memory-update version="3">');
    expect(run3Input).not.toContain("<context-resources");

    await composed.release();
  });

  it("does not mark resend_required when RunLoop exhausts definitely_not_started retries, and marks uncertain steers ambiguous", async () => {
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail", "slack"],
      webSearchKeyBackends: ["tavily"],
    };
    const slackSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["slack"],
      connectableAppKeys: ["gmail", "slack"],
      webSearchKeyBackends: ["exa"],
    };
    const shaMemA = computeUserMemorySha256(v1Memory, "full");
    const shaResGmail = computeContextResourcesSha256(
      renderContextResourcesBody(gmailSnapshot, {
        contextKind: "meta",
        tier: "full",
      })!,
      { contextKind: "meta", tier: "full" },
    );

    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", gmailSnapshot);

    const persistedSnapshots: Array<ContextPromptDeliveryState | undefined> =
      [];
    const coordinator = createPromptDeliveryCoordinator({
      persistState: async (_ref, state) => {
        persistedSnapshots.push(state);
      },
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    let mode: "ok" | "not_started" | "uncertain_steer" = "ok";
    let finishSteeredRun!: () => void;
    const startedInputs: string[] = [];
    const provider: AgentProvider = {
      createSession: async () => ({ threadId: "thread-discard" }),
      resumeSession: async (prev) => prev,
      startRun: async (_session, input) => {
        startedInputs.push(input.text);
        if (mode === "not_started") {
          throw new ProviderRunStartError(
            "definitely_not_started",
            "permanent pre-start failure",
          );
        }
        if (mode === "uncertain_steer") {
          return controllableAgentRun((resolve) => {
            finishSteeredRun = resolve;
          });
        }
        return completedAgentRun();
      },
      steer: async () => {
        throw new Error("transport dropped mid-steer");
      },
      close: async () => undefined,
    };

    const state = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const runLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider,
      runtimeName: "codex",
      runtimeSession: { threadId: "thread-discard" },
      state,
      prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
      onRunInputDiscarded: (runId, messageIds, outcome) =>
        composed.onRunInputDiscarded({
          runId,
          messageIds,
          ...(outcome ? { outcome } : {}),
        }),
      onRunEvent: (event) => composed.onRunEvent(event),
      onRunTerminal: (runId, terminal) =>
        composed.onRunTerminal({ runId, terminal }),
    });

    // Run 1 confirms A & Gmail.
    const run1Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Confirm A"), messageId: "m-1" },
    ]);
    runLoop.start();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(persistedSnapshots).toEqual([
      {
        userMemorySha256: shaMemA,
        contextResourcesSha256: shaResGmail,
        confirmedRunId: run1Id,
      },
    ]);

    // Update to B & Slack, then exhaust ALL start retry attempts with definitely_not_started.
    memories.record("agent-1", v2Memory);
    contextResources.record("agent-1", slackSnapshot);
    mode = "not_started";
    const run2Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Exhaust start retries"), messageId: "m-2" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run2Id)?.status).toBe("failed"),
    );
    await composed.flush();

    // Must NOT persist resend_required; A & Gmail remain cleanly confirmed with confirmedRunId advanced.
    expect(persistedSnapshots.at(-1)).toEqual({
      userMemorySha256: shaMemA,
      contextResourcesSha256: shaResGmail,
      confirmedRunId: run2Id,
    });
    memories.record("agent-1", { version: 3, markdown: v1Memory.markdown });
    contextResources.record("agent-1", gmailSnapshot);
    mode = "ok";
    const run3Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Back to A"), messageId: "m-3" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run3Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    // Run 3 saw A & Gmail still confirmed and injected neither tag.
    expect(startedInputs[startedInputs.length - 1]).not.toContain(
      "<user-memory",
    );
    expect(startedInputs[startedInputs.length - 1]).not.toContain(
      "<context-resources",
    );
    expect(persistedSnapshots.at(-1)).toEqual({
      userMemorySha256: shaMemA,
      contextResourcesSha256: shaResGmail,
      confirmedRunId: run3Id,
    });

    // Uncertain steer on userMemory ONLY during a succeeding Run marks ONLY userMemory resend_required.
    mode = "uncertain_steer";
    const run4Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Run with uncertain steer"), messageId: "m-4" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() => expect(finishSteeredRun).toBeDefined());

    memories.record("agent-1", { version: 4, markdown: v2Memory.markdown });
    const steerGroup = state.openSteerGroup([
      { ...makeTestMessage("Steer memory v2"), messageId: "m-4-steer" },
    ]);
    await runLoop.steer(
      steerGroup.groupId,
      steerGroup.messages,
      new AbortController().signal,
    );
    finishSteeredRun();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run4Id)?.status).toBe("succeeded"),
    );
    await composed.flush();

    expect(persistedSnapshots.at(-1)).toEqual({
      userMemoryResendRequired: true,
      contextResourcesSha256: shaResGmail,
      confirmedRunId: run4Id,
    });

    // Reverting memory to A on Run 5 forces authoritative resend of userMemory, not contextResources.
    memories.record("agent-1", { version: 5, markdown: v1Memory.markdown });
    mode = "ok";
    const run5Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Recover after uncertain steer"), messageId: "m-5" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run5Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    const run5Text = startedInputs[startedInputs.length - 1]!;
    expect(run5Text).toContain('<user-memory-update version="5">');
    expect(run5Text).not.toContain("<context-resources");

    await runLoop.drain({ cancelActive: true });
    await composed.release();
  });

  it("aborts idle maintenance compaction on 503 pre-compact failure and retains durable resend_required across skipped, failed, and completed compaction", async () => {
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    };
    const emptyResourcesSnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    };
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", gmailSnapshot);

    const runtimeState = createInMemoryTeamHubRuntimeState();
    seedTestAgentConfig(runtimeState);
    const contextStore = new TeamHubExecutionContextStore({
      client: runtimeState.client,
    });
    await contextStore.start();
    await contextStore.ensure(metaRef, "active");

    let failResendWith503 = false;
    const callOrder: string[] = [];
    const coordinator = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      persistState: async (ref, state, expectedSessionRevision) => {
        const label =
          state === undefined
            ? "persist:clear"
            : state.userMemoryResendRequired ||
                state.contextResourcesResendRequired
              ? "persist:resend_required"
              : "persist:set";
        callOrder.push(label);
        if (label === "persist:resend_required" && failResendWith503) {
          throw new TeamHubRuntimeStateError(
            503,
            "Service Unavailable",
            undefined,
            true,
          );
        }
        const wireState = toWirePromptDeliveryState(state);
        await runtimeState.client.setContextPromptDeliveryState({
          context_key: encodeExecutionContextRef(ref),
          epoch: runtimeState.client.epoch,
          ...(expectedSessionRevision !== undefined
            ? { expected_session_revision: expectedSessionRevision }
            : {}),
          ...(wireState ? { prompt_delivery_state: wireState } : {}),
        });
      },
      onInvalidated: (ref, state) =>
        contextStore.observePromptDeliveryState(ref, state),
      onPersisted: (ref, state) =>
        contextStore.observePromptDeliveryState(ref, state),
    });

    const maintenanceEvents: MaintenanceEvent[] = [];
    const triggerFeature = defineFeature({
      id: "test-compact-trigger",
      context: {
        ports: {
          decideMaintenance: {},
          onMaintenance: {},
        },
        create: () => ({
          decideMaintenance: (_view, trigger) =>
            trigger.kind === "timer" && trigger.name === "compact-now"
              ? { kind: "compact", reason: "test" }
              : null,
          onMaintenance: (_bound, event) => {
            maintenanceEvents.push(event);
          },
        }),
      },
    });

    let compactMode: "compacted" | "nothing_to_compact" | "throw" = "compacted";
    const compactSession = vi.fn(async (): Promise<ProviderCompactResult> => {
      callOrder.push("compactSession");
      if (compactMode === "throw") {
        throw new Error("compaction boom");
      }
      return { status: compactMode };
    });
    const provider: AgentProvider = {
      createSession: async () => ({ threadId: "thread-maint" }),
      resumeSession: async (prev) => prev,
      startRun: async () => completedAgentRun(),
      steer: async () => ({ turnId: "unused" }),
      compactSession,
      close: async () => undefined,
    };

    const state = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const activator: ContextRuntimeActivator<{ readonly type: "codex" }> = {
      activate: async () => ({
        ref: metaRef,
        provider,
        runtimeName: "codex",
        runtimeSession: { threadId: "thread-maint" },
        sessionSpec: {
          workingDirectory: "/workspace",
          threadName: "Linger",
          sandboxMode: "workspace-write" as const,
          resources: { mcpServers: [] },
        },
        instructionTier: "full" as const,
        prepareNextRun: async () => true,
        setActiveRunContext: () => undefined,
        deactivate: async () => undefined,
      }),
    };

    let boundComposed!: ReturnType<typeof composeContextFeatures>;
    const executor = new ContextExecutor({
      host: {
        owns: () => true,
        holds: () => true,
        isClosing: () => false,
        isDeletingAgent: () => false,
        isTerminal: () => false,
        hasLazyRestore: () => false,
        clearLazyRestore: () => undefined,
        runContext: (_ref, op) => op(),
        duringOpen: (op) => op(),
        trackBackground: (op) => {
          void op.catch(() => undefined);
        },
        withConfigTiming: (_ref, _phase, op) => op(),
        persistTargetResidency: async () => undefined,
        releaseIdleContext: async () => undefined,
        assertAgentAvailable: () => undefined,
        assertActivationReady: async () => undefined,
        checkActivationOrDefer: async () => undefined,
        isRecoverableRestoreFailure: () => false,
        shouldSuspendRestoreFailure: () => false,
        retryActivationLater: async () => undefined,
        canRunMaintenance: () => true,
        isSuperseded: async () => false,
        takeUpQueuedInputSlow: async () => undefined,
      },
      services: {
        activator,
        stateFactory: async () => state,
      },
      features: {
        composeContext: ({ context }) => {
          boundComposed = composeContextFeatures({
            context,
            features: [
              triggerFeature,
              createContextInstructionsFeature({
                contextResources,
                promptDelivery: coordinator,
              }),
              createUserMemoryUpdateFeature({
                memories,
                promptDelivery: coordinator,
              }),
            ],
          });
          return boundComposed;
        },
      },
      record: {
        ref: metaRef,
        roomKind: "direct",
        targetResidency: "active",
      },
      bootstrap: "new",
      ghost: {
        agentId: "agent-1",
        actorId: "actor-1",
        tenantId: "tenant-1",
        revision: "1",
        agent: { name: "Linger", instructions: "Help." },
        runtime: { type: "codex" },
        resources: { skills: [], mcpServers: [] },
      },
      identity: {
        actorId: "actor-1",
        agentType: "anotherme",
        sponsor: { actorId: "sponsor-1", displayName: "Owner" },
        representedHuman: { actorId: "sponsor-1", displayName: "Owner" },
      },
      logger: silentLogger(),
    });

    await executor.open();
    await executor.bindSources();
    executor.publish();
    await executor.requestActive("input", false);

    // Run 1 confirms and persists watermarks.
    const run1Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Initial"), messageId: "m-1" },
    ]);
    executor.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
    );
    await boundComposed.flush();
    expect(
      (await contextStore.get(metaRef))?.promptDeliveryState?.userMemorySha256,
    ).toBe(computeUserMemorySha256(v1Memory, "full"));

    // 1) TeamHub 503 on pre-compact resend_required -> maintenance aborts BEFORE compactSession.
    failResendWith503 = true;
    await executor.runMaintenance({ kind: "timer", name: "compact-now" });
    expect(compactSession).not.toHaveBeenCalled();
    expect(
      maintenanceEvents.find((event) => event.phase === "finished"),
    ).toMatchObject({
      phase: "finished",
      outcome: { status: "failed" },
    });
    // Watermarks remain intact because compaction never ran.
    expect(
      boundComposed.prepareInput(
        { ...makeTestMessage("No compact happened"), messageId: "m-2" },
        { runId: "run-2" },
      ).rawMessage,
    ).toBe("No compact happened");

    // 2) Once 503 clears, if compactSession skips (nothing_to_compact) or throws,
    // both memory and TeamHub retain *_resend_required: true (NOT NULL), so empty/revoked
    // state on the next turn still delivers authoritative revocation updates!
    failResendWith503 = false;
    compactMode = "nothing_to_compact";
    callOrder.length = 0;
    maintenanceEvents.length = 0;
    await executor.runMaintenance({ kind: "timer", name: "compact-now" });
    await boundComposed.flush();
    expect(callOrder).toEqual(["persist:resend_required", "compactSession"]);
    expect(
      (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
    ).toEqual({
      user_memory_resend_required: true,
      context_resources_resend_required: true,
      confirmed_run_id: run1Id,
    });
    // Also verify throwing compaction retains *_resend_required: true without issuing extra HTTP write.
    compactMode = "throw";
    callOrder.length = 0;
    await executor.runMaintenance({ kind: "timer", name: "compact-now" });
    await boundComposed.flush();
    expect(callOrder).toEqual(["compactSession"]);
    expect(
      (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
    ).toEqual({
      user_memory_resend_required: true,
      context_resources_resend_required: true,
      confirmed_run_id: run1Id,
    });

    // Next turn with empty memory & revoked apps emits explicit revocation updates!
    memories.record("agent-1", { version: 2, markdown: "" });
    contextResources.record("agent-1", emptyResourcesSnapshot);
    const revokedAfterSkippedCompact = boundComposed.prepareInput(
      { ...makeTestMessage("After skipped compact"), messageId: "m-2b" },
      { runId: "run-2b" },
    ).rawMessage;
    expect(revokedAfterSkippedCompact).toContain("<user-memory-update");
    expect(revokedAfterSkippedCompact).toContain("No memory yet.");
    expect(revokedAfterSkippedCompact).toContain("<context-resources-update>");
    expect(revokedAfterSkippedCompact).toContain(
      REVOKED_CONTEXT_RESOURCES_BODY,
    );
    // Clean up run-2b offer and restore v1/gmail before testing successful completion.
    boundComposed.onRunInputDiscarded({
      runId: "run-2b",
      messageIds: ["m-2b"],
    });
    memories.record("agent-1", { version: 3, markdown: v1Memory.markdown });
    contextResources.record("agent-1", gmailSnapshot);

    // 3) When compactSession succeeds, onMaintenance(completed) retains durable
    // *_resend_required: true without issuing any persist:clear to NULL!
    compactMode = "compacted";
    callOrder.length = 0;
    maintenanceEvents.length = 0;
    await executor.runMaintenance({ kind: "timer", name: "compact-now" });
    await boundComposed.flush();
    expect(callOrder).toEqual(["compactSession"]);
    expect(
      maintenanceEvents.find((event) => event.phase === "finished"),
    ).toMatchObject({
      phase: "finished",
      outcome: { status: "completed" },
    });

    // Stored row in TeamHub retains *_resend_required: true across cold restart,
    // so rebinding delivers authoritative update blocks (and explicit removals when cleared).
    runtimeState.recordClaimedRun(
      { kind: "meta", agent_id: metaRef.agentId, room_id: metaRef.roomId },
      run1Id,
    );
    const freshStore = new TeamHubExecutionContextStore({
      client: runtimeState.client,
    });
    await freshStore.start();
    const rehydrated = await freshStore.get(metaRef);
    expect(rehydrated?.promptDeliveryState).toEqual({
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
      confirmedRunId: run1Id,
    });

    const freshCoordinator = createPromptDeliveryCoordinator();
    const rehydratedComposed = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: rehydrated?.promptDeliveryState,
        lastClaimedRunId: rehydrated?.lastClaimedRunId,
      }).context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: freshCoordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: freshCoordinator,
        }),
      ],
    });
    await rehydratedComposed.bindSources({ bootstrap: "restored" });
    const afterRebind = rehydratedComposed.prepareInput(
      { ...makeTestMessage("Post-compact"), messageId: "m-3" },
      { runId: "run-3" },
    ).rawMessage;
    expect(afterRebind).toContain('<user-memory-update version="3">');
    expect(afterRebind).toContain("<context-resources-update>");

    await rehydratedComposed.release();
    await executor.stop();
    await contextStore.close();
    await freshStore.close();
  });

  it("retains durable resend_required across completed idle maintenance and in-run compaction so post-restart cleared memory and revoked Tavily emit explicit removals", async () => {
    const tavilyOnlySnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: ["tavily"],
    };
    const emptyResourcesSnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    };
    const metaWireRef = {
      kind: "meta" as const,
      agent_id: metaRef.agentId,
      room_id: metaRef.roomId,
    };

    for (const mode of [
      "idle_maintenance",
      "in_run_with_held",
      "in_run_turn0_offer",
    ] as const) {
      const memories = createUserMemoryTracker();
      const contextResources = createContextResourcesTracker();
      memories.record("agent-1", v1Memory);
      contextResources.record("agent-1", tavilyOnlySnapshot);

      const runtimeState = createInMemoryTeamHubRuntimeState();
      seedTestAgentConfig(runtimeState);
      const contextStore = new TeamHubExecutionContextStore({
        client: runtimeState.client,
      });
      await contextStore.start();
      await contextStore.ensure(metaRef, "active");
      const initialSession = await runtimeState.client.checkpointSession({
        context_key: metaKey,
        epoch: runtimeState.client.epoch,
        checkpoint: {
          expected_revision: "0",
          provider_kind: "local",
          schema_version: "1",
          session: { threadId: `thread-p1-${mode}` },
          thread_id: `thread-p1-${mode}`,
          configuration_revision: "1",
        },
      });
      const sessionRevision = initialSession.revision;

      const persistToTeamHub: NonNullable<
        PromptDeliveryCoordinatorOptions["persistState"]
      > = async (ref, stateSnapshot, expectedSessionRevision) => {
        const wireState = toWirePromptDeliveryState(stateSnapshot);
        await runtimeState.client.setContextPromptDeliveryState({
          context_key: encodeExecutionContextRef(ref),
          epoch: runtimeState.client.epoch,
          ...(expectedSessionRevision !== undefined
            ? { expected_session_revision: expectedSessionRevision }
            : {}),
          ...(wireState ? { prompt_delivery_state: wireState } : {}),
        });
      };

      const coordinator1 = createPromptDeliveryCoordinator({
        logger: silentLogger(),
        readSessionRevision: () => sessionRevision,
        persistState: persistToTeamHub,
        onInvalidated: (ref, stateSnapshot) =>
          contextStore.observePromptDeliveryState(ref, stateSnapshot),
        onPersisted: (ref, stateSnapshot) =>
          contextStore.observePromptDeliveryState(ref, stateSnapshot),
      });

      const triggerFeature = defineFeature({
        id: `test-p1-compact-${mode}`,
        context: {
          ports: { decideMaintenance: {} },
          create: () => ({
            decideMaintenance: (_view, trigger) =>
              trigger.kind === "timer" && trigger.name === "compact-now"
                ? { kind: "compact", reason: "test" }
                : null,
          }),
        },
      });

      const compactSession = vi.fn(
        async (): Promise<ProviderCompactResult> => ({ status: "compacted" }),
      );
      let runNumber = 0;
      const provider: AgentProvider = {
        createSession: async () => ({ threadId: `thread-p1-${mode}` }),
        resumeSession: async (prev) => prev,
        startRun: async () => {
          runNumber += 1;
          if (
            (mode === "in_run_turn0_offer" && runNumber === 1) ||
            (mode === "in_run_with_held" && runNumber === 2)
          ) {
            return agentRunWithEvents([
              { type: "run.started" },
              {
                type: "activity.started",
                activityId: `compact-${mode}`,
                kind: "recovery",
                title: "context_compaction",
              },
              {
                type: "activity.finished",
                activityId: `compact-${mode}`,
                outcome: "succeeded",
              },
              { type: "run.completed" },
            ]);
          }
          return completedAgentRun();
        },
        steer: async () => ({ turnId: "unused" }),
        compactSession,
        close: async () => undefined,
      };

      const state = new TestContextRuntimeState({
        databasePath: ":memory:",
        ref: metaRef,
      });
      const activator: ContextRuntimeActivator<{ readonly type: "codex" }> = {
        activate: async () => ({
          ref: metaRef,
          provider,
          runtimeName: "codex",
          runtimeSession: { threadId: `thread-p1-${mode}` },
          sessionSpec: {
            workingDirectory: "/workspace",
            threadName: "Linger",
            sandboxMode: "workspace-write" as const,
            resources: { mcpServers: [] },
          },
          instructionTier: "full" as const,
          prepareNextRun: async () => true,
          setActiveRunContext: () => undefined,
          deactivate: async () => undefined,
        }),
      };

      let boundComposed!: ReturnType<typeof composeContextFeatures>;
      const executor = new ContextExecutor({
        host: {
          owns: () => true,
          holds: () => true,
          isClosing: () => false,
          isDeletingAgent: () => false,
          isTerminal: () => false,
          hasLazyRestore: () => false,
          clearLazyRestore: () => undefined,
          runContext: (_ref, op) => op(),
          duringOpen: (op) => op(),
          trackBackground: (op) => {
            void op.catch(() => undefined);
          },
          withConfigTiming: (_ref, _phase, op) => op(),
          persistTargetResidency: async () => undefined,
          releaseIdleContext: async () => undefined,
          assertAgentAvailable: () => undefined,
          assertActivationReady: async () => undefined,
          checkActivationOrDefer: async () => undefined,
          isRecoverableRestoreFailure: () => false,
          shouldSuspendRestoreFailure: () => false,
          retryActivationLater: async () => undefined,
          canRunMaintenance: () => true,
          isSuperseded: async () => false,
          takeUpQueuedInputSlow: async () => undefined,
        },
        services: {
          activator,
          stateFactory: async () => state,
        },
        features: {
          composeContext: ({ context }) => {
            boundComposed = composeContextFeatures({
              context,
              features: [
                triggerFeature,
                createContextInstructionsFeature({
                  contextResources,
                  promptDelivery: coordinator1,
                }),
                createUserMemoryUpdateFeature({
                  memories,
                  promptDelivery: coordinator1,
                }),
              ],
            });
            return boundComposed;
          },
        },
        record: {
          ref: metaRef,
          roomKind: "direct",
          targetResidency: "active",
        },
        bootstrap: "new",
        ghost: {
          agentId: "agent-1",
          actorId: "actor-1",
          tenantId: "tenant-1",
          revision: "1",
          agent: { name: "Linger", instructions: "Help." },
          runtime: { type: "codex" },
          resources: { skills: [], mcpServers: [] },
        },
        identity: {
          actorId: "actor-1",
          agentType: "anotherme",
          sponsor: { actorId: "sponsor-1", displayName: "Owner" },
          representedHuman: { actorId: "sponsor-1", displayName: "Owner" },
        },
        logger: silentLogger(),
      });

      await executor.open();
      await executor.bindSources();
      executor.publish();
      await executor.requestActive("input", false);

      const run1Id = state.enqueueTrustedTurn([
        { ...makeTestMessage("Turn 1"), messageId: "m-1" },
      ]);
      runtimeState.recordClaimedRun(metaWireRef, run1Id);
      executor.notifyWorkAvailable();
      await vi.waitFor(() =>
        expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
      );
      await boundComposed.flush();

      let latestRunId = run1Id;
      if (mode === "idle_maintenance") {
        await executor.runMaintenance({ kind: "timer", name: "compact-now" });
        await boundComposed.flush();
        expect(compactSession).toHaveBeenCalledTimes(1);
      } else if (mode === "in_run_with_held") {
        const run2Id = state.enqueueTrustedTurn([
          { ...makeTestMessage("Turn 2 compact"), messageId: "m-2" },
        ]);
        runtimeState.recordClaimedRun(metaWireRef, run2Id);
        latestRunId = run2Id;
        executor.notifyWorkAvailable();
        await vi.waitFor(() =>
          expect(state.getLocalRun(run2Id)?.status).toBe("succeeded"),
        );
        await boundComposed.flush();
      }

      // TeamHub MUST retain durable *_resend_required: true (never NULL) after
      // successful compaction across all three modes.
      expect(
        (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
      ).toEqual({
        user_memory_resend_required: true,
        context_resources_resend_required: true,
        confirmed_run_id: latestRunId,
      });

      await executor.stop();
      await contextStore.close();

      // Simulate cold process restart: brand-new store & brand-new coordinator
      // hydrated strictly from TeamHub, while memory is cleared and Tavily is removed.
      const restartStore = new TeamHubExecutionContextStore({
        client: runtimeState.client,
      });
      await restartStore.start();
      const rehydrated = await restartStore.get(metaRef);
      expect(rehydrated?.lastClaimedRunId).toBe(latestRunId);
      expect(rehydrated?.promptDeliveryState).toEqual({
        userMemoryResendRequired: true,
        contextResourcesResendRequired: true,
        confirmedRunId: latestRunId,
      });

      const restartMemories = createUserMemoryTracker();
      const restartResources = createContextResourcesTracker();
      restartMemories.record("agent-1", { version: 2, markdown: "" });
      restartResources.record("agent-1", emptyResourcesSnapshot);

      const restartCoordinator = createPromptDeliveryCoordinator({
        logger: silentLogger(),
        readSessionRevision: () => sessionRevision,
        persistState: persistToTeamHub,
        onInvalidated: (ref, stateSnapshot) =>
          restartStore.observePromptDeliveryState(ref, stateSnapshot),
        onPersisted: (ref, stateSnapshot) =>
          restartStore.observePromptDeliveryState(ref, stateSnapshot),
      });
      const restartComposed = composeContextFeatures({
        context: makeTestFeatureContext({
          ref: metaRef,
          roomKind: "direct",
          promptDeliveryState: rehydrated?.promptDeliveryState,
          lastClaimedRunId: rehydrated?.lastClaimedRunId,
        }).context,
        features: [
          createContextInstructionsFeature({
            contextResources: restartResources,
            promptDelivery: restartCoordinator,
          }),
          createUserMemoryUpdateFeature({
            memories: restartMemories,
            promptDelivery: restartCoordinator,
          }),
        ],
      });
      await restartComposed.bindSources({ bootstrap: "restored" });

      // Next ordinary turn MUST emit both "No memory yet." and REVOKED_CONTEXT_RESOURCES_BODY!
      const nextRunId = "run-after-compact";
      runtimeState.recordClaimedRun(metaWireRef, nextRunId);
      const nextTurn = restartComposed.prepareInput(
        { ...makeTestMessage("Check search"), messageId: "m-next" },
        { runId: nextRunId },
      ).rawMessage;
      expect(nextTurn).toContain("<user-memory-update");
      expect(nextTurn).toContain("No memory yet.");
      expect(nextTurn).toContain("<context-resources-update>");
      expect(nextTurn).toContain(REVOKED_CONTEXT_RESOURCES_BODY);

      // Completing that Run clears *_resend_required and confirms the empty/revoked hashes.
      restartComposed.onRunTerminal({
        runId: nextRunId,
        terminal: { type: "succeeded" },
      });
      await restartComposed.flush();
      expect(
        (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
      ).toEqual({
        user_memory_sha256: computeUserMemorySha256(
          { version: 2, markdown: "" },
          "full",
        ),
        context_resources_sha256: computeContextResourcesSha256(
          REVOKED_CONTEXT_RESOURCES_BODY,
          { contextKind: "meta", tier: "full" },
        ),
        confirmed_run_id: nextRunId,
      });

      // Subsequent unchanged turn emits 0 bytes.
      expect(
        restartComposed.prepareInput(
          { ...makeTestMessage("Still empty"), messageId: "m-quiet" },
          { runId: "run-quiet" },
        ).rawMessage,
      ).toBe("Still empty");

      await restartComposed.release();
      await restartStore.close();
    }
  });

  it("marks post-start non-terminal exits (resumable stop) resend_required while pre-start requeue/stop keeps held watermarks", async () => {
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    };
    const shaMemA = computeUserMemorySha256(v1Memory, "full");
    const shaResGmail = computeContextResourcesSha256(
      renderContextResourcesBody(gmailSnapshot, {
        contextKind: "meta",
        tier: "full",
      })!,
      { contextKind: "meta", tier: "full" },
    );

    // Part A: Resumable process restart after provider.startRun was called with B over held A.
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", gmailSnapshot);

    const persistedSnapshots: Array<ContextPromptDeliveryState | undefined> =
      [];
    const coordinator = createPromptDeliveryCoordinator({
      persistState: async (_ref, stateSnapshot) => {
        persistedSnapshots.push(stateSnapshot);
      },
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    let run2Started!: () => void;
    const run2StartedPromise = new Promise<void>((resolve) => {
      run2Started = resolve;
    });
    let starts = 0;
    const startedInputs: string[] = [];
    const provider: AgentProvider = {
      createSession: async () => ({ threadId: "thread-resumable" }),
      resumeSession: async (prev) => prev,
      startRun: async (_session, input, spec) => {
        starts += 1;
        startedInputs.push(input.text);
        if (starts === 2) {
          run2Started();
          return {
            events: (async function* (): AsyncIterable<RunEvent> {
              yield { type: "run.started" };
              await new Promise<void>((_resolve, reject) => {
                spec?.signal?.addEventListener(
                  "abort",
                  () => reject(spec.signal!.reason),
                  { once: true },
                );
              });
            })(),
            wait: async () => {
              await new Promise<void>((_resolve, reject) => {
                spec?.signal?.addEventListener(
                  "abort",
                  () => reject(spec.signal!.reason),
                  { once: true },
                );
              });
              return { finalResponse: "unused" };
            },
            cancel: () => undefined,
          };
        }
        return completedAgentRun();
      },
      steer: async () => ({ turnId: "unused" }),
      close: async () => undefined,
    };

    const state = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const runLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider,
      runtimeName: "codex",
      runtimeSession: { threadId: "thread-resumable" },
      state,
      prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
      onRunInputDiscarded: (runId, messageIds, outcome) =>
        composed.onRunInputDiscarded({
          runId,
          messageIds,
          ...(outcome ? { outcome } : {}),
        }),
      onRunEvent: (event) => composed.onRunEvent(event),
      onRunTerminal: (runId, terminal) =>
        composed.onRunTerminal({ runId, terminal }),
    });

    // Run 1 confirms A & Gmail.
    const run1Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 1"), messageId: "m-1" },
    ]);
    runLoop.start();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(persistedSnapshots).toEqual([
      {
        userMemorySha256: shaMemA,
        contextResourcesSha256: shaResGmail,
        confirmedRunId: run1Id,
      },
    ]);

    // Update memory to B; start Run 2 and interrupt with resumable process stop.
    memories.record("agent-1", v2Memory);
    const run2Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 2 interrupted"), messageId: "m-2" },
    ]);
    runLoop.notifyWorkAvailable();
    await run2StartedPromise;
    runLoop.requestDrain({ cancelActive: true, resumable: true });
    await runLoop.drain({ cancelActive: true });
    await composed.flush();
    await composed.release();

    // Run 2 was requeued (not terminal): userMemory persisted resend_required: true
    // and confirmedRunId stayed at run1Id (abandoned_uncertain must NEVER claim run2Id).
    expect(state.getLocalRun(run2Id)?.status).toBe("queued");
    expect(persistedSnapshots).toHaveLength(2);
    expect(persistedSnapshots[1]).toEqual({
      userMemoryResendRequired: true,
      contextResourcesSha256: shaResGmail,
      confirmedRunId: run1Id,
    });

    // Post-restart process hydrates from persisted state + lastClaimedRunId=run2Id;
    // reverting memory to A forces resend!
    memories.record("agent-1", { version: 3, markdown: v1Memory.markdown });
    const restartedCoordinator = createPromptDeliveryCoordinator();
    const restartedComposed = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: persistedSnapshots[1],
        lastClaimedRunId: run2Id,
      }).context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: restartedCoordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: restartedCoordinator,
        }),
      ],
    });
    await restartedComposed.bindSources({ bootstrap: "restored" });
    const restartedRunLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider,
      runtimeName: "codex",
      runtimeSession: { threadId: "thread-resumable" },
      state,
      prepareInput: (msg, ctx) => restartedComposed.prepareInput(msg, ctx),
      onRunInputDiscarded: (runId, messageIds, outcome) =>
        restartedComposed.onRunInputDiscarded({
          runId,
          messageIds,
          ...(outcome ? { outcome } : {}),
        }),
      onRunEvent: (event) => restartedComposed.onRunEvent(event),
      onRunTerminal: (runId, terminal) =>
        restartedComposed.onRunTerminal({ runId, terminal }),
    });
    restartedRunLoop.start();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run2Id)?.status).toBe("succeeded"),
    );
    const resumedInput = startedInputs[startedInputs.length - 1]!;
    expect(resumedInput).toContain('<user-memory-update version="3">');
    expect(resumedInput).toContain("<context-resources-update>");
    await restartedRunLoop.drain({ cancelActive: true });
    await restartedComposed.release();

    // Part B: Contrast — pre-start definitely_not_started requeue and pre-start stop keep held A.
    const memoriesPre = createUserMemoryTracker();
    const resourcesPre = createContextResourcesTracker();
    memoriesPre.record("agent-1", v1Memory);
    resourcesPre.record("agent-1", gmailSnapshot);
    const persistedPre: Array<ContextPromptDeliveryState | undefined> = [];
    const coordinatorPre = createPromptDeliveryCoordinator({
      persistState: async (_ref, stateSnapshot) => {
        persistedPre.push(stateSnapshot);
      },
    });
    const composedPre = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources: resourcesPre,
          promptDelivery: coordinatorPre,
        }),
        createUserMemoryUpdateFeature({
          memories: memoriesPre,
          promptDelivery: coordinatorPre,
        }),
      ],
    });
    await composedPre.bindSources({ bootstrap: "new" });

    const preInputs: string[] = [];
    let preStarts = 0;
    let releaseBeforeStart!: () => void;
    let blockBeforeStart = false;
    let enteredBeforeStart!: () => void;
    const enteredBeforeStartPromise = new Promise<void>((resolve) => {
      enteredBeforeStart = resolve;
    });
    const preProvider: AgentProvider = {
      createSession: async () => ({ threadId: "thread-pre" }),
      resumeSession: async (prev) => prev,
      startRun: async (_session, input) => {
        preStarts += 1;
        preInputs.push(input.text);
        if (preStarts === 2) {
          // Revert memory back to A before retry attempt 2 runs.
          memoriesPre.record("agent-1", {
            version: 3,
            markdown: v1Memory.markdown,
          });
          throw new ProviderRunStartError(
            "definitely_not_started",
            "transient pre-start error",
          );
        }
        return completedAgentRun();
      },
      steer: async () => ({ turnId: "unused" }),
      close: async () => undefined,
    };

    const preState = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const preLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider: preProvider,
      runtimeName: "codex",
      runtimeSession: { threadId: "thread-pre" },
      state: preState,
      beforeStartRun: async () => {
        if (!blockBeforeStart) return;
        enteredBeforeStart();
        await new Promise<void>((resolve) => {
          releaseBeforeStart = resolve;
        });
      },
      prepareInput: (msg, ctx) => composedPre.prepareInput(msg, ctx),
      onRunInputDiscarded: (runId, messageIds, outcome) =>
        composedPre.onRunInputDiscarded({
          runId,
          messageIds,
          ...(outcome ? { outcome } : {}),
        }),
      onRunEvent: (event) => composedPre.onRunEvent(event),
      onRunTerminal: (runId, terminal) =>
        composedPre.onRunTerminal({ runId, terminal }),
    });

    const preRun1 = preState.enqueueTrustedTurn([
      { ...makeTestMessage("Confirm A"), messageId: "p-1" },
    ]);
    preLoop.start();
    await vi.waitFor(() =>
      expect(preState.getLocalRun(preRun1)?.status).toBe("succeeded"),
    );
    await composedPre.flush();
    expect(persistedPre).toHaveLength(1);

    // Run 2 fails definitely_not_started on attempt 1 with B, reverts to A before attempt 2 ->
    // attempt 2 sees A still confirmed and emits NO update.
    memoriesPre.record("agent-1", v2Memory);
    const preRun2 = preState.enqueueTrustedTurn([
      { ...makeTestMessage("Retry after pre-start fail"), messageId: "p-2" },
    ]);
    preLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(preState.getLocalRun(preRun2)?.status).toBe("succeeded"),
    );
    await composedPre.flush();
    expect(preInputs[preInputs.length - 1]).not.toContain("<user-memory");
    expect(persistedPre.at(-1)).toEqual({
      userMemorySha256: shaMemA,
      contextResourcesSha256: shaResGmail,
      confirmedRunId: preRun2,
    });

    // Run 3 stops resumably during beforeStartRun (before provider.startRun is ever called) ->
    // must NOT set resend_required.
    memoriesPre.record("agent-1", { version: 4, markdown: v2Memory.markdown });
    blockBeforeStart = true;
    const preRun3 = preState.enqueueTrustedTurn([
      { ...makeTestMessage("Stopped before startRun"), messageId: "p-3" },
    ]);
    preLoop.notifyWorkAvailable();
    await enteredBeforeStartPromise;
    preLoop.requestDrain({ cancelActive: true, resumable: true });
    const draining = preLoop.drain({ cancelActive: true });
    releaseBeforeStart();
    await draining;
    await composedPre.flush();
    expect(preState.getLocalRun(preRun3)?.status).toBe("queued");
    expect(persistedPre.at(-1)).toEqual({
      userMemorySha256: shaMemA,
      contextResourcesSha256: shaResGmail,
      confirmedRunId: preRun2,
    });

    await composedPre.release();
  });

  it("clears both prompt_delivery_state and last_claimed_run_id on ClearRuntimeSession, and preserves empty completed Run coverage across restart", async () => {
    const emptyResourcesSnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    };
    const metaWireRef = {
      kind: "meta" as const,
      agent_id: metaRef.agentId,
      room_id: metaRef.roomId,
    };

    const runtimeState = createInMemoryTeamHubRuntimeState();
    seedTestAgentConfig(runtimeState);
    const store1 = new TeamHubExecutionContextStore({
      client: runtimeState.client,
    });
    await store1.start();
    await store1.ensure(metaRef, "active");
    await runtimeState.client.checkpointSession({
      context_key: metaKey,
      epoch: runtimeState.client.epoch,
      checkpoint: {
        expected_revision: "0",
        provider_kind: "local",
        schema_version: "1",
        session: { threadId: "t-clear-empty" },
        thread_id: "t-clear-empty",
        configuration_revision: "1",
      },
    });

    const persistToTeamHub: NonNullable<
      PromptDeliveryCoordinatorOptions["persistState"]
    > = async (ref, stateSnapshot, expectedSessionRevision) => {
      const wireState = toWirePromptDeliveryState(stateSnapshot);
      await runtimeState.client.setContextPromptDeliveryState({
        context_key: encodeExecutionContextRef(ref),
        epoch: runtimeState.client.epoch,
        ...(expectedSessionRevision !== undefined
          ? { expected_session_revision: expectedSessionRevision }
          : {}),
        ...(wireState ? { prompt_delivery_state: wireState } : {}),
      });
    };

    // Part A: Empty completed Run 1 persists { confirmed_run_id: "run-empty-1" };
    // after cold restart with last_claimed_run_id === "run-empty-1", unchanged empty
    // state emits 0 bytes (no spurious "No memory yet." or revocation).
    const memories = createUserMemoryTracker();
    const resources = createContextResourcesTracker();
    resources.record("agent-1", emptyResourcesSnapshot);
    const coord1 = createPromptDeliveryCoordinator({
      readSessionRevision: () => "1",
      persistState: persistToTeamHub,
    });
    const composed1 = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources: resources,
          promptDelivery: coord1,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coord1,
        }),
      ],
    });
    await composed1.bindSources({ bootstrap: "new" });
    runtimeState.recordClaimedRun(metaWireRef, "run-empty-1");
    expect(
      composed1.prepareInput(
        { ...makeTestMessage("Hello empty"), messageId: "m-e1" },
        { runId: "run-empty-1" },
      ).rawMessage,
    ).toBe("Hello empty");
    composed1.onRunTerminal({
      runId: "run-empty-1",
      terminal: { type: "succeeded" },
    });
    await composed1.flush();
    await composed1.release();

    const store2 = new TeamHubExecutionContextStore({
      client: runtimeState.client,
    });
    await store2.start();
    const recordAfterEmpty = await store2.get(metaRef);
    expect(recordAfterEmpty?.lastClaimedRunId).toBe("run-empty-1");
    expect(recordAfterEmpty?.promptDeliveryState).toEqual({
      confirmedRunId: "run-empty-1",
    });

    const coord2 = createPromptDeliveryCoordinator({
      readSessionRevision: () => "1",
      persistState: persistToTeamHub,
    });
    const composed2 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: recordAfterEmpty?.promptDeliveryState,
        lastClaimedRunId: recordAfterEmpty?.lastClaimedRunId,
      }).context,
      features: [
        createContextInstructionsFeature({
          contextResources: resources,
          promptDelivery: coord2,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coord2,
        }),
      ],
    });
    await composed2.bindSources({ bootstrap: "restored" });
    expect(
      composed2.prepareInput(
        { ...makeTestMessage("Still empty"), messageId: "m-e2" },
        { runId: "run-empty-2" },
      ).rawMessage,
    ).toBe("Still empty");
    await composed2.release();

    // Part B: ClearRuntimeSession atomically clears prompt_delivery_state AND
    // last_claimed_run_id; reopening delivers fresh initial <user-memory> (not update).
    await runtimeState.client.clearSession({
      context_key: metaKey,
      epoch: runtimeState.client.epoch,
      configuration_revision: "1",
    });
    const recordAfterClear = await store2.get(metaRef);
    expect(recordAfterClear?.promptDeliveryState).toBeUndefined();
    expect(recordAfterClear?.lastClaimedRunId).toBeUndefined();

    memories.record("agent-1", v1Memory);
    const coord3 = createPromptDeliveryCoordinator();
    const composed3 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: recordAfterClear?.promptDeliveryState,
        lastClaimedRunId: recordAfterClear?.lastClaimedRunId,
      }).context,
      features: [
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coord3,
        }),
      ],
    });
    await composed3.bindSources({ bootstrap: "restored" });
    const freshTurn = composed3.prepareInput(
      { ...makeTestMessage("Fresh after clear"), messageId: "m-e3" },
      { runId: "run-fresh-1" },
    ).rawMessage;
    expect(freshTurn).toContain('<user-memory version="1">');
    expect(freshTurn).not.toContain("<user-memory-update");

    await composed3.release();
    await store1.close();
    await store2.close();
  });

  it("runs beforeCompact inside RunLoop #maintenance lock: skips early exits, aborts on arriving input without wiping the new Run, and aborts compaction on 503", async () => {
    const state = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const beforeCompact = vi.fn(async () => undefined);

    // (a) unsupported (no compactSession) never calls beforeCompact.
    const unsupportedLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider: {
        createSession: async () => ({ threadId: "t-1" }),
        resumeSession: async (prev) => prev,
        startRun: async () => completedAgentRun(),
        steer: async () => ({ turnId: "unused" }),
        close: async () => undefined,
      },
      runtimeName: "codex",
      runtimeSession: { threadId: "t-1" },
      state,
      prepareInput: (msg) => msg,
      onRunEvent: () => [],
    });
    expect(
      await unsupportedLoop.compactSession({
        beforeCompact,
        signal: new AbortController().signal,
      }),
    ).toEqual({ status: "unsupported" });
    expect(beforeCompact).not.toHaveBeenCalled();

    // (a) nothing_to_compact (unborn session) never calls beforeCompact.
    const compactProviderFn = vi.fn(async () => ({
      status: "compacted" as const,
    }));
    const unbornLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider: {
        createSession: async () => ({ threadId: "" }),
        resumeSession: async (prev) => prev,
        startRun: async () => completedAgentRun(),
        steer: async () => ({ turnId: "unused" }),
        compactSession: compactProviderFn,
        close: async () => undefined,
      },
      runtimeName: "codex",
      runtimeSession: { threadId: "" },
      state,
      prepareInput: (msg) => msg,
      onRunEvent: () => [],
    });
    expect(
      await unbornLoop.compactSession({
        beforeCompact,
        signal: new AbortController().signal,
      }),
    ).toEqual({ status: "nothing_to_compact" });
    expect(beforeCompact).not.toHaveBeenCalled();

    // (a) busy (pending work) never calls beforeCompact.
    const busyState = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    busyState.enqueueTrustedTurn([
      { ...makeTestMessage("Queued"), messageId: "q-1" },
    ]);
    const busyLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider: {
        createSession: async () => ({ threadId: "t-busy" }),
        resumeSession: async (prev) => prev,
        startRun: async () => completedAgentRun(),
        steer: async () => ({ turnId: "unused" }),
        compactSession: compactProviderFn,
        close: async () => undefined,
      },
      runtimeName: "codex",
      runtimeSession: { threadId: "t-busy" },
      state: busyState,
      prepareInput: (msg) => msg,
      onRunEvent: () => [],
    });
    expect(
      await busyLoop.compactSession({
        beforeCompact,
        signal: new AbortController().signal,
      }),
    ).toEqual({ status: "busy" });
    expect(beforeCompact).not.toHaveBeenCalled();

    // (b) Arriving user input while beforeCompact (prepareMaintenance) is blocked on HTTP
    // aborts beforeCompact's signal, returns input_arrived, skips provider.compactSession,
    // and executes the new Run cleanly without wiping its ledger/state.
    const memories = createUserMemoryTracker();
    memories.record("agent-1", v1Memory);
    let blockPersist = false;
    let enteredBlockedPersist!: () => void;
    const enteredBlockedPersistPromise = new Promise<void>((resolve) => {
      enteredBlockedPersist = resolve;
    });
    let failPersistWith503 = false;
    const persistCalls: Array<ContextPromptDeliveryState | undefined> = [];
    const coordinator = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      persistState: async (_ref, stateSnapshot, _rev, signal) => {
        persistCalls.push(stateSnapshot);
        if (failPersistWith503) {
          throw new TeamHubRuntimeStateError(
            503,
            "Service Unavailable",
            undefined,
            true,
          );
        }
        if (blockPersist) {
          enteredBlockedPersist();
          await new Promise<void>((_resolve, reject) => {
            if (signal?.aborted) {
              reject(signal.reason);
              return;
            }
            signal?.addEventListener("abort", () => reject(signal.reason), {
              once: true,
            });
          });
        }
      },
    });
    const composed = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    const runState = new TestContextRuntimeState({
      databasePath: ":memory:",
      ref: metaRef,
    });
    const startedInputs: string[] = [];
    const liveCompact = vi.fn(async () => ({ status: "compacted" as const }));
    const liveLoop = new RunLoop({
      executionContextRef: metaRef,
      logger: silentLogger(),
      provider: {
        createSession: async () => ({ threadId: "t-live" }),
        resumeSession: async (prev) => prev,
        startRun: async (_session, input) => {
          startedInputs.push(input.text);
          return completedAgentRun();
        },
        steer: async () => ({ turnId: "unused" }),
        compactSession: liveCompact,
        close: async () => undefined,
      },
      runtimeName: "codex",
      runtimeSession: { threadId: "t-live" },
      state: runState,
      prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
      onRunInputDiscarded: (runId, messageIds, outcome) =>
        composed.onRunInputDiscarded({
          runId,
          messageIds,
          ...(outcome ? { outcome } : {}),
        }),
      onRunEvent: (event) => composed.onRunEvent(event),
      onRunTerminal: (runId, terminal) =>
        composed.onRunTerminal({ runId, terminal }),
    });

    // Confirm v1 in Run 1.
    const r1 = runState.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 1"), messageId: "m-1" },
    ]);
    liveLoop.start();
    await vi.waitFor(() =>
      expect(runState.getLocalRun(r1)?.status).toBe("succeeded"),
    );
    await composed.flush();

    // Start compaction with beforeCompact blocked on TeamHub HTTP; new user input arrives mid-flight.
    blockPersist = true;
    const compacting = liveLoop.compactSession({
      beforeCompact: (signal) =>
        composed.prepareMaintenance({
          trigger: { kind: "idle_suspend" },
          action: { kind: "compact", reason: "test" },
          signal,
        }),
      signal: new AbortController().signal,
    });
    await enteredBlockedPersistPromise;

    memories.record("agent-1", v2Memory);
    const r2 = runState.enqueueTrustedTurn([
      { ...makeTestMessage("Urgent arriving turn"), messageId: "m-2" },
    ]);
    liveLoop.notifyWorkAvailable();

    expect(await compacting).toEqual({ status: "input_arrived" });
    expect(liveCompact).not.toHaveBeenCalled();

    // Arriving Run 2 executes cleanly and promotes v2!
    blockPersist = false;
    await vi.waitFor(() =>
      expect(runState.getLocalRun(r2)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(startedInputs[1]).toContain('<user-memory-update version="2">');
    expect(persistCalls[persistCalls.length - 1]).toEqual({
      userMemorySha256: computeUserMemorySha256(v2Memory, "full"),
      confirmedRunId: r2,
    });

    // (c) TeamHub 503 in beforeCompact propagates and aborts before provider.compactSession.
    failPersistWith503 = true;
    await expect(
      liveLoop.compactSession({
        beforeCompact: (signal) =>
          composed.prepareMaintenance({
            trigger: { kind: "idle_suspend" },
            action: { kind: "compact", reason: "test" },
            signal,
          }),
        signal: new AbortController().signal,
      }),
    ).rejects.toThrow("Service Unavailable");
    expect(liveCompact).not.toHaveBeenCalled();

    await liveLoop.drain({ cancelActive: true });
    await composed.release();
  });

  it("hydrates lastClaimedRunId coverage through ContextExecutor.open() and resets cleanly after external clearSession", async () => {
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    };
    const metaWireRef = {
      kind: "meta" as const,
      agent_id: metaRef.agentId,
      room_id: metaRef.roomId,
    };
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", gmailSnapshot);

    const runtimeState = createInMemoryTeamHubRuntimeState();
    seedTestAgentConfig(runtimeState);
    const contextStore = new TeamHubExecutionContextStore({
      client: runtimeState.client,
    });
    await contextStore.start();
    await contextStore.ensure(metaRef, "active");
    await runtimeState.client.checkpointSession({
      context_key: metaKey,
      epoch: runtimeState.client.epoch,
      checkpoint: {
        expected_revision: "0",
        provider_kind: "local",
        schema_version: "1",
        session: { threadId: "t-open-coverage" },
        thread_id: "t-open-coverage",
        configuration_revision: "1",
      },
    });
    const sessionRevisions = createSessionRevisionTracker();
    let failWith503 = false;
    const onInvalidated =
      vi.fn<NonNullable<PromptDeliveryCoordinatorOptions["onInvalidated"]>>();

    const buildCoordinator = () =>
      createPromptDeliveryCoordinator({
        logger: silentLogger(),
        readSessionRevision: (ref) => sessionRevisions.read(ref),
        readLastClaimedRunId: (ref) =>
          contextStore.cached(ref)?.lastClaimedRunId,
        persistState: async (ref, stateSnapshot, expectedSessionRevision) => {
          if (failWith503) {
            throw new TeamHubRuntimeStateError(
              503,
              "Service Unavailable",
              undefined,
              true,
            );
          }
          const wireState = toWirePromptDeliveryState(stateSnapshot);
          await runtimeState.client.setContextPromptDeliveryState({
            context_key: encodeExecutionContextRef(ref),
            epoch: runtimeState.client.epoch,
            ...(expectedSessionRevision !== undefined
              ? { expected_session_revision: expectedSessionRevision }
              : {}),
            ...(wireState ? { prompt_delivery_state: wireState } : {}),
          });
        },
        onInvalidated: (ref, stateSnapshot) => {
          onInvalidated(ref, stateSnapshot);
          contextStore.observePromptDeliveryState(ref, stateSnapshot);
        },
        onPersisted: (ref, stateSnapshot) =>
          contextStore.observePromptDeliveryState(ref, stateSnapshot),
      });

    const makeExecutor = (
      record: ConstructorParameters<typeof ContextExecutor>[0]["record"],
      coordinator: ReturnType<typeof createPromptDeliveryCoordinator>,
    ) => {
      let composed!: ReturnType<typeof composeContextFeatures>;
      const executor = new ContextExecutor({
        host: {
          owns: () => true,
          holds: () => true,
          isClosing: () => false,
          isDeletingAgent: () => false,
          isTerminal: () => false,
          hasLazyRestore: () => false,
          clearLazyRestore: () => undefined,
          runContext: (_ref, op) => op(),
          duringOpen: (op) => op(),
          trackBackground: (op) => {
            void op.catch(() => undefined);
          },
          withConfigTiming: (_ref, _phase, op) => op(),
          persistTargetResidency: async () => undefined,
          releaseIdleContext: async () => undefined,
          assertAgentAvailable: () => undefined,
          assertActivationReady: async () => undefined,
          checkActivationOrDefer: async () => undefined,
          isRecoverableRestoreFailure: () => false,
          shouldSuspendRestoreFailure: () => false,
          retryActivationLater: async () => undefined,
          canRunMaintenance: () => true,
          isSuperseded: async () => false,
          takeUpQueuedInputSlow: async () => undefined,
        },
        services: {
          activator: {
            activate: async () => {
              throw new Error("unused");
            },
          },
          stateFactory: async ({ ref, configurationRevision }) => {
            const binding = sessionRevisions.bindOwner(ref);
            return createTeamHubContextRuntimeState({
              client: runtimeState.client,
              ref,
              configurationRevision,
              providerKind: "local",
              onSessionRevisionChanged: binding.update,
              onClose: binding.release,
            });
          },
        },
        features: {
          composeContext: ({ context }) => {
            composed = composeContextFeatures({
              context,
              features: [
                createContextInstructionsFeature({
                  contextResources,
                  promptDelivery: coordinator,
                }),
                createUserMemoryUpdateFeature({
                  memories,
                  promptDelivery: coordinator,
                }),
              ],
            });
            return composed;
          },
        },
        record,
        bootstrap: "restored",
        ghost: {
          agentId: "agent-1",
          actorId: "actor-1",
          tenantId: "tenant-1",
          revision: "1",
          agent: { name: "Linger", instructions: "Help." },
          runtime: { type: "codex" },
          resources: { skills: [], mcpServers: [] },
        },
        identity: {
          actorId: "actor-1",
          agentType: "anotherme",
          sponsor: { actorId: "sponsor-1", displayName: "Owner" },
          representedHuman: { actorId: "sponsor-1", displayName: "Owner" },
        },
        logger: silentLogger(),
      });
      return { executor, getComposed: () => composed };
    };

    // Context 1 confirms Run 1, then Run 2 fails under 503 so TeamHub keeps
    // confirmed_run_id="run-1" while last_claimed_run_id="run-2".
    const first = makeExecutor(
      { ref: metaRef, roomKind: "direct", targetResidency: "active" },
      buildCoordinator(),
    );
    await first.executor.open();
    await first.executor.bindSources();
    expect(sessionRevisions.read(metaRef)).toBe("1");

    runtimeState.recordClaimedRun(metaWireRef, "run-1");
    contextStore.observeLastClaimedRunId(metaRef, "run-1");
    first
      .getComposed()
      .prepareInput(
        { ...makeTestMessage("Turn 1"), messageId: "m-1" },
        { runId: "run-1" },
      );
    first.getComposed().onRunTerminal({
      runId: "run-1",
      terminal: { type: "succeeded" },
    });
    await first.getComposed().flush();

    failWith503 = true;
    memories.record("agent-1", v2Memory);
    runtimeState.recordClaimedRun(metaWireRef, "run-2");
    contextStore.observeLastClaimedRunId(metaRef, "run-2");
    first
      .getComposed()
      .prepareInput(
        { ...makeTestMessage("Turn 2 fail"), messageId: "m-2" },
        { runId: "run-2" },
      );
    first.getComposed().onRunTerminal({
      runId: "run-2",
      terminal: { type: "failed", error: "provider" },
    });
    await first.getComposed().flush();
    await first.executor.stop();

    // Context 2 opens with a fresh coordinator from TeamHub's stored record:
    // lastClaimedRunId ("run-2") !== confirmedRunId ("run-1") triggers conservative resend!
    failWith503 = false;
    onInvalidated.mockClear();
    const recordMismatch = (await contextStore.get(metaRef))!;
    expect(recordMismatch.lastClaimedRunId).toBe("run-2");
    expect(recordMismatch.promptDeliveryState?.confirmedRunId).toBe("run-1");
    const second = makeExecutor(recordMismatch, buildCoordinator());
    await second.executor.open();
    await second.executor.bindSources();
    expect(onInvalidated).toHaveBeenCalledWith(metaRef, {
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
    });
    memories.record("agent-1", { version: 3, markdown: v1Memory.markdown });
    const conservativeTurn = second
      .getComposed()
      .prepareInput(
        { ...makeTestMessage("Revert after outage"), messageId: "m-3" },
        { runId: "run-3" },
      ).rawMessage;
    expect(conservativeTurn).toContain('<user-memory-update version="3">');
    expect(conservativeTurn).toContain("<context-resources-update>");
    await second.executor.stop();

    // External session clear wipes both prompt_delivery_state and last_claimed_run_id;
    // Context 3 opens cleanly with fresh initial delivery.
    await runtimeState.client.clearSession({
      context_key: metaKey,
      epoch: runtimeState.client.epoch,
      configuration_revision: "1",
    });
    onInvalidated.mockClear();
    const recordCleared = (await contextStore.get(metaRef))!;
    expect(recordCleared.promptDeliveryState).toBeUndefined();
    expect(recordCleared.lastClaimedRunId).toBeUndefined();
    const third = makeExecutor(recordCleared, buildCoordinator());
    await third.executor.open();
    await third.executor.bindSources();
    expect(sessionRevisions.read(metaRef)).toBe("0");
    expect(onInvalidated).not.toHaveBeenCalled();
    const freshTurn = third
      .getComposed()
      .prepareInput(
        { ...makeTestMessage("Fresh after clear"), messageId: "m-4" },
        { runId: "run-4" },
      ).rawMessage;
    expect(freshTurn).toContain('<user-memory version="3">');
    expect(freshTurn).not.toContain("<user-memory-update");
    expect(freshTurn).toContain("<context-resources>");
    expect(freshTurn).not.toContain("<context-resources-update");
    await third.executor.stop();
    await contextStore.close();
  });

  it("fences in-flight W1 during confirmState drain so W1 cannot fire onPersisted, overwrite cache, or clear version 2 on 503", async () => {
    const memories = createUserMemoryTracker();
    memories.record("agent-1", v1Memory);

    let releaseW1!: () => void;
    let callCount = 0;
    let failWith503 = false;
    const persistCalls: Array<ContextPromptDeliveryState | undefined> = [];
    const onInvalidated =
      vi.fn<NonNullable<PromptDeliveryCoordinatorOptions["onInvalidated"]>>();
    const onPersisted =
      vi.fn<NonNullable<PromptDeliveryCoordinatorOptions["onPersisted"]>>();
    const cachedStates: Array<ContextPromptDeliveryState | undefined> = [];

    const coordinator = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      persistState: async (_ref, stateSnapshot) => {
        callCount += 1;
        persistCalls.push(stateSnapshot);
        if (callCount === 1) {
          await new Promise<void>((resolve) => {
            releaseW1 = resolve;
          });
          return;
        }
        if (failWith503) {
          throw new TeamHubRuntimeStateError(
            503,
            "Service Unavailable",
            undefined,
            true,
          );
        }
      },
      onInvalidated: (ref, stateSnapshot) => {
        onInvalidated(ref, stateSnapshot);
        cachedStates.push(stateSnapshot);
      },
      onPersisted: (ref, stateSnapshot) => {
        onPersisted(ref, stateSnapshot);
        cachedStates.push(stateSnapshot);
      },
    });

    const composed1 = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed1.bindSources({ bootstrap: "new" });

    // Start Run 1 -> W1 (H1, version 1) is in flight.
    composed1.prepareInput(
      { ...makeTestMessage("Turn 1"), messageId: "m-1" },
      { runId: "run-1" },
    );
    composed1.onRunTerminal({
      runId: "run-1",
      terminal: { type: "succeeded" },
    });
    await vi.waitFor(() => expect(callCount).toBe(1));

    // While W1 is in flight, Run 2 ambiguously fails (version 2) -> sets resendRequired and schedules persist.
    // onInvalidated strictly omits unpersisted confirmedRunId until persist returns 200 OK.
    memories.record("agent-1", v2Memory);
    composed1.prepareInput(
      { ...makeTestMessage("Turn 2"), messageId: "m-2" },
      { runId: "run-2" },
    );
    composed1.onRunTerminal({
      runId: "run-2",
      terminal: { type: "failed", error: "provider" },
    });
    expect(cachedStates[cachedStates.length - 1]).toEqual({
      userMemoryResendRequired: true,
    });

    // prepareMaintenance calls confirmState while W1 is still in flight; W1 resolves HTTP 200 during drain,
    // then confirmState fails with 503.
    failWith503 = true;
    const preparing = composed1.prepareMaintenance({
      trigger: { kind: "idle_suspend" },
      action: { kind: "compact", reason: "test" },
      signal: new AbortController().signal,
    });
    releaseW1();
    await expect(preparing).rejects.toThrow("Service Unavailable");

    // W1 must NOT have invoked onPersisted or overwritten cachedStates back to H1!
    expect(onPersisted).not.toHaveBeenCalled();
    expect(cachedStates[cachedStates.length - 1]).toEqual({
      userMemoryResendRequired: true,
    });

    // Pending work for version 2 was restored, so once 503 clears, flush() persists resendRequired!
    failWith503 = false;
    await composed1.flush();
    expect(onPersisted).toHaveBeenCalledTimes(1);
    expect(onPersisted).toHaveBeenLastCalledWith(metaRef, {
      userMemoryResendRequired: true,
      confirmedRunId: "run-2",
    });

    await composed1.release();
  });

  it("proves durable coverage via last_claimed_run_id vs confirmed_run_id across 503 outage and cold process restart (A -> B (503) -> restart -> A) with successful-write control, fresh-session 503, and unanchored legacy hash", async () => {
    const shaA = computeUserMemorySha256(v1Memory, "full");
    const shaB = computeUserMemorySha256(v2Memory, "full");
    const emptyResourcesSnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    };
    const metaWireRef = {
      kind: "meta" as const,
      agent_id: metaRef.agentId,
      room_id: metaRef.roomId,
    };

    // 1) Core A -> B (503) -> cold restart -> A regression AND successful-write control
    // with a FIXED session_revision across the entire lifecycle.
    for (const arm of ["run2_503_outage", "run2_persist_control"] as const) {
      const runtimeState = createInMemoryTeamHubRuntimeState();
      seedTestAgentConfig(runtimeState);
      const store1 = new TeamHubExecutionContextStore({
        client: runtimeState.client,
      });
      await store1.start();
      await store1.ensure(metaRef, "active");
      const fixedSession = await runtimeState.client.checkpointSession({
        context_key: metaKey,
        epoch: runtimeState.client.epoch,
        checkpoint: {
          expected_revision: "0",
          provider_kind: "local",
          schema_version: "1",
          session: { threadId: `thread-p2-${arm}` },
          thread_id: `thread-p2-${arm}`,
          configuration_revision: "1",
        },
      });
      // session_revision remains FIXED ("1") across Run 1, Run 2, and Process 2 restart!
      const fixedSessionRevision = fixedSession.revision;

      let failRun2With503 = false;
      const persistCalls: Array<ContextPromptDeliveryState | undefined> = [];
      const makePersist = (): NonNullable<
        PromptDeliveryCoordinatorOptions["persistState"]
      > => {
        return async (ref, stateSnapshot, expectedSessionRevision) => {
          persistCalls.push(stateSnapshot);
          if (failRun2With503) {
            throw new TeamHubRuntimeStateError(
              503,
              "Service Unavailable",
              undefined,
              true,
            );
          }
          const wireState = toWirePromptDeliveryState(stateSnapshot);
          await runtimeState.client.setContextPromptDeliveryState({
            context_key: encodeExecutionContextRef(ref),
            epoch: runtimeState.client.epoch,
            ...(expectedSessionRevision !== undefined
              ? { expected_session_revision: expectedSessionRevision }
              : {}),
            ...(wireState ? { prompt_delivery_state: wireState } : {}),
          });
        };
      };

      const memories1 = createUserMemoryTracker();
      memories1.record("agent-1", v1Memory);
      const coord1 = createPromptDeliveryCoordinator({
        logger: silentLogger(),
        readSessionRevision: () => fixedSessionRevision,
        readLastClaimedRunId: (ref) => store1.cached(ref)?.lastClaimedRunId,
        persistState: makePersist(),
        onInvalidated: (ref, stateSnapshot) =>
          store1.observePromptDeliveryState(ref, stateSnapshot),
        onPersisted: (ref, stateSnapshot) =>
          store1.observePromptDeliveryState(ref, stateSnapshot),
      });
      const composed1 = composeContextFeatures({
        context: makeTestFeatureContext({
          ref: metaRef,
          roomKind: "direct",
          promptDeliveryState: store1.cached(metaRef)?.promptDeliveryState,
          lastClaimedRunId: store1.cached(metaRef)?.lastClaimedRunId,
        }).context,
        features: [
          createUserMemoryUpdateFeature({
            memories: memories1,
            promptDelivery: coord1,
          }),
        ],
      });
      await composed1.bindSources({ bootstrap: "new" });

      // Process 1, Run 1: delivers memory A (v1) and flushes successfully.
      runtimeState.recordClaimedRun(metaWireRef, "run-1");
      store1.observeLastClaimedRunId(metaRef, "run-1");
      expect(
        composed1.prepareInput(
          { ...makeTestMessage("Turn 1"), messageId: "p2-m1" },
          { runId: "run-1" },
        ).rawMessage,
      ).toContain('<user-memory version="1">');
      composed1.onRunTerminal({
        runId: "run-1",
        terminal: { type: "succeeded" },
      });
      await composed1.flush();
      expect(await runtimeState.client.getContext(metaKey)).toMatchObject({
        last_claimed_run_id: "run-1",
        prompt_delivery_state: {
          user_memory_sha256: shaA,
          confirmed_run_id: "run-1",
        },
      });

      // Process 1, Run 2: delivers memory B (v2). Under the outage arm, BOTH
      // the scheduled write and the flush retry fail with HTTP 503.
      failRun2With503 = arm === "run2_503_outage";
      memories1.record("agent-1", v2Memory);
      runtimeState.recordClaimedRun(metaWireRef, "run-2");
      store1.observeLastClaimedRunId(metaRef, "run-2");
      expect(
        composed1.prepareInput(
          { ...makeTestMessage("Turn 2"), messageId: "p2-m2" },
          { runId: "run-2" },
        ).rawMessage,
      ).toContain('<user-memory-update version="2">');
      composed1.onRunTerminal({
        runId: "run-2",
        terminal: { type: "succeeded" },
      });
      await composed1.flush();
      await composed1.release();
      await store1.close();

      // Verify TeamHub state before Process 2 starts (session_revision still "1").
      expect(
        (await runtimeState.client.getSession(metaKey)).session?.revision,
      ).toBe(fixedSessionRevision);
      const storedBeforeRestart = await runtimeState.client.getContext(metaKey);
      expect(storedBeforeRestart.last_claimed_run_id).toBe("run-2");
      if (arm === "run2_503_outage") {
        expect(storedBeforeRestart.prompt_delivery_state).toEqual({
          user_memory_sha256: shaA,
          confirmed_run_id: "run-1",
        });
      } else {
        expect(storedBeforeRestart.prompt_delivery_state).toEqual({
          user_memory_sha256: shaB,
          confirmed_run_id: "run-2",
        });
      }

      // Process 2 (cold restart: brand-new store & coordinator) reopens Context.
      failRun2With503 = false;
      const store2 = new TeamHubExecutionContextStore({
        client: runtimeState.client,
      });
      await store2.start();
      const rehydrated = (await store2.get(metaRef))!;
      const memories2 = createUserMemoryTracker();
      const coord2 = createPromptDeliveryCoordinator({
        logger: silentLogger(),
        readSessionRevision: () => fixedSessionRevision,
        readLastClaimedRunId: (ref) => store2.cached(ref)?.lastClaimedRunId,
        persistState: makePersist(),
        onInvalidated: (ref, stateSnapshot) =>
          store2.observePromptDeliveryState(ref, stateSnapshot),
        onPersisted: (ref, stateSnapshot) =>
          store2.observePromptDeliveryState(ref, stateSnapshot),
      });
      const composed2 = composeContextFeatures({
        context: makeTestFeatureContext({
          ref: metaRef,
          roomKind: "direct",
          promptDeliveryState: rehydrated.promptDeliveryState,
          lastClaimedRunId: rehydrated.lastClaimedRunId,
        }).context,
        features: [
          createUserMemoryUpdateFeature({
            memories: memories2,
            promptDelivery: coord2,
          }),
        ],
      });
      await composed2.bindSources({ bootstrap: "restored" });

      if (arm === "run2_503_outage") {
        // Restore memory A as v3: Process 2 MUST NOT suppress it against stale shaA!
        memories2.record("agent-1", {
          version: 3,
          markdown: v1Memory.markdown,
        });
        runtimeState.recordClaimedRun(metaWireRef, "run-3");
        store2.observeLastClaimedRunId(metaRef, "run-3");
        const turn3 = composed2.prepareInput(
          { ...makeTestMessage("Turn 3 revert A"), messageId: "p2-m3" },
          { runId: "run-3" },
        ).rawMessage;
        expect(turn3).toContain('<user-memory-update version="3">');
        expect(turn3).toContain("Keep updates concise");
        composed2.onRunTerminal({
          runId: "run-3",
          terminal: { type: "succeeded" },
        });
        await composed2.flush();
        expect(
          (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
        ).toEqual({
          user_memory_sha256: shaA,
          context_resources_resend_required: true,
          confirmed_run_id: "run-3",
        });

        // Run 4 with unchanged memory A emits 0 bytes!
        runtimeState.recordClaimedRun(metaWireRef, "run-4");
        store2.observeLastClaimedRunId(metaRef, "run-4");
        expect(
          composed2.prepareInput(
            { ...makeTestMessage("Turn 4 quiet"), messageId: "p2-m4" },
            { runId: "run-4" },
          ).rawMessage,
        ).toBe("Turn 4 quiet");
      } else {
        // Control arm: Process 2 with unchanged B emits 0 bytes, and rollback to A (v3) emits update!
        memories2.record("agent-1", v2Memory);
        runtimeState.recordClaimedRun(metaWireRef, "run-3");
        store2.observeLastClaimedRunId(metaRef, "run-3");
        expect(
          composed2.prepareInput(
            { ...makeTestMessage("Turn 3 unchanged B"), messageId: "p2-m3" },
            { runId: "run-3" },
          ).rawMessage,
        ).toBe("Turn 3 unchanged B");
        composed2.onRunTerminal({
          runId: "run-3",
          terminal: { type: "succeeded" },
        });
        await composed2.flush();

        memories2.record("agent-1", {
          version: 3,
          markdown: v1Memory.markdown,
        });
        runtimeState.recordClaimedRun(metaWireRef, "run-4");
        store2.observeLastClaimedRunId(metaRef, "run-4");
        const turn4 = composed2.prepareInput(
          { ...makeTestMessage("Turn 4 rollback A"), messageId: "p2-m4" },
          { runId: "run-4" },
        ).rawMessage;
        expect(turn4).toContain('<user-memory-update version="3">');
        expect(turn4).toContain("Keep updates concise");
      }

      await composed2.release();
      await store2.close();
    }

    // 2) Fresh-session Turn 1 503 + cold restart + empty/revoked state:
    // TeamHub holds last_claimed_run_id="run-1" and prompt_delivery_state=NULL;
    // Process 2 MUST conservatively emit "No memory yet." and REVOKED_CONTEXT_RESOURCES_BODY!
    const freshRuntime = createInMemoryTeamHubRuntimeState();
    seedTestAgentConfig(freshRuntime);
    const freshStore1 = new TeamHubExecutionContextStore({
      client: freshRuntime.client,
    });
    await freshStore1.start();
    await freshStore1.ensure(metaRef, "active");
    freshRuntime.recordClaimedRun(metaWireRef, "run-1");
    await freshStore1.close();

    const freshStore2 = new TeamHubExecutionContextStore({
      client: freshRuntime.client,
    });
    await freshStore2.start();
    const freshRehydrated = (await freshStore2.get(metaRef))!;
    expect(freshRehydrated.lastClaimedRunId).toBe("run-1");
    expect(freshRehydrated.promptDeliveryState).toBeUndefined();

    const emptyMemories = createUserMemoryTracker();
    const emptyResources = createContextResourcesTracker();
    emptyMemories.record("agent-1", { version: 2, markdown: "" });
    emptyResources.record("agent-1", emptyResourcesSnapshot);
    const freshRestartCoord = createPromptDeliveryCoordinator();
    const freshRestartComposed = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: freshRehydrated.promptDeliveryState,
        lastClaimedRunId: freshRehydrated.lastClaimedRunId,
      }).context,
      features: [
        createContextInstructionsFeature({
          contextResources: emptyResources,
          promptDelivery: freshRestartCoord,
        }),
        createUserMemoryUpdateFeature({
          memories: emptyMemories,
          promptDelivery: freshRestartCoord,
        }),
      ],
    });
    await freshRestartComposed.bindSources({ bootstrap: "restored" });
    const freshTurn = freshRestartComposed.prepareInput(
      { ...makeTestMessage("After Turn 1 crash"), messageId: "m-fresh-crash" },
      { runId: "run-2" },
    ).rawMessage;
    expect(freshTurn).toContain("<user-memory-update");
    expect(freshTurn).toContain("No memory yet.");
    expect(freshTurn).toContain("<context-resources-update>");
    expect(freshTurn).toContain(REVOKED_CONTEXT_RESOURCES_BODY);
    await freshRestartComposed.release();
    await freshStore2.close();

    // 3) Unanchored legacy hash without lastClaimedRunId refuses to suppress
    // and resends once, then confirms with confirmedRunId.
    const legacyMemories = createUserMemoryTracker();
    legacyMemories.record("agent-1", v1Memory);
    const legacyPersists: Array<ContextPromptDeliveryState | undefined> = [];
    const legacyCoord = createPromptDeliveryCoordinator({
      persistState: async (_ref, stateSnapshot) => {
        legacyPersists.push(stateSnapshot);
      },
    });
    const legacyComposed = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: { userMemorySha256: shaA },
      }).context,
      features: [
        createUserMemoryUpdateFeature({
          memories: legacyMemories,
          promptDelivery: legacyCoord,
        }),
      ],
    });
    await legacyComposed.bindSources({ bootstrap: "restored" });
    const legacyTurn = legacyComposed.prepareInput(
      { ...makeTestMessage("Legacy row"), messageId: "m-legacy-1" },
      { runId: "run-legacy-1" },
    ).rawMessage;
    expect(legacyTurn).toContain('<user-memory-update version="1">');
    legacyComposed.onRunTerminal({
      runId: "run-legacy-1",
      terminal: { type: "succeeded" },
    });
    await legacyComposed.flush();
    expect(legacyPersists).toEqual([
      {
        userMemorySha256: shaA,
        contextResourcesResendRequired: true,
        confirmedRunId: "run-legacy-1",
      },
    ]);
    await legacyComposed.release();
  });

  it("recovers across 409 AGENT_RUNTIME_CONFLICT via last_claimed_run_id mismatch and abandons permanent 405, 404 NOT_FOUND, 409 CONTEXT_TERMINAL, and 400 errors cleanly", async () => {
    const shaA = computeUserMemorySha256(v1Memory, "full");
    const memories = createUserMemoryTracker();
    memories.record("agent-1", v1Memory);

    // Part A: 409 AGENT_RUNTIME_CONFLICT leaves TeamHub at confirmed_run_id="run-1"
    // while last_claimed_run_id="run-2"; cold rebind detects mismatch and resends cleanly.
    const tracker = createSessionRevisionTracker();
    const owner = tracker.bindOwner(metaRef);
    owner.update("5");
    const serverRevision = "6";
    const calls409: Array<{
      readonly state: ContextPromptDeliveryState | undefined;
      readonly revision: string | undefined;
    }> = [];
    const coord409 = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      readSessionRevision: (ref) => tracker.read(ref),
      persistState: async (_ref, stateSnapshot, expectedSessionRevision) => {
        calls409.push({
          state: stateSnapshot,
          revision: expectedSessionRevision,
        });
        if (expectedSessionRevision !== serverRevision) {
          throw new TeamHubRuntimeStateError(
            409,
            "stale expected_session_revision",
            "AGENT_RUNTIME_CONFLICT",
            false,
          );
        }
      },
    });
    const composed409 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        lastClaimedRunId: "run-1",
        promptDeliveryState: {
          userMemorySha256: shaA,
          confirmedRunId: "run-1",
        },
      }).context,
      features: [
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coord409,
        }),
      ],
    });
    await composed409.bindSources({ bootstrap: "restored" });
    memories.record("agent-1", v2Memory);
    composed409.prepareInput(
      { ...makeTestMessage("Turn 2"), messageId: "m-409-2" },
      { runId: "run-2" },
    );
    composed409.onRunTerminal({
      runId: "run-2",
      terminal: { type: "failed", error: "provider" },
    });
    await composed409.flush();
    await composed409.release();
    expect(calls409).toEqual([
      {
        state: { userMemoryResendRequired: true, confirmedRunId: "run-2" },
        revision: "5",
      },
    ]);

    // Cold rebind with updated session_revision="6" and TeamHub still holding
    // confirmed_run_id="run-1" vs last_claimed_run_id="run-2" resends even when reverted to A!
    owner.update("6");
    memories.record("agent-1", { version: 3, markdown: v1Memory.markdown });
    const rebound409 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        lastClaimedRunId: "run-2",
        promptDeliveryState: {
          userMemorySha256: shaA,
          confirmedRunId: "run-1",
        },
      }).context,
      features: [
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: createPromptDeliveryCoordinator({
            logger: silentLogger(),
            readSessionRevision: (ref) => tracker.read(ref),
            persistState: async (_ref, stateSnapshot, rev) => {
              calls409.push({ state: stateSnapshot, revision: rev });
            },
          }),
        }),
      ],
    });
    await rebound409.bindSources({ bootstrap: "restored" });
    const recoveredTurn = rebound409.prepareInput(
      { ...makeTestMessage("After 409 wake"), messageId: "m-409-3" },
      { runId: "run-3" },
    ).rawMessage;
    expect(recoveredTurn).toContain('<user-memory-update version="3">');
    rebound409.onRunTerminal({
      runId: "run-3",
      terminal: { type: "succeeded" },
    });
    await rebound409.flush();
    expect(calls409.at(-1)).toEqual({
      state: {
        userMemorySha256: shaA,
        contextResourcesResendRequired: true,
        confirmedRunId: "run-3",
      },
      revision: "6",
    });
    await rebound409.release();

    // Part B: Permanent 405, 404 NOT_FOUND, 409 CONTEXT_TERMINAL, and 400
    // abandon pending writes cleanly without looping on subsequent flush().
    for (const permanent of [
      new TeamHubRuntimeStateError(405, "Method Not Allowed"),
      new TeamHubRuntimeStateError(404, "missing", "NOT_FOUND", false),
      new TeamHubRuntimeStateError(409, "terminal", "CONTEXT_TERMINAL", false),
      new TeamHubRuntimeStateError(400, "invalid", "INVALID_REQUEST", false),
    ]) {
      const persistFn = vi.fn(async () => {
        throw permanent;
      });
      const coord = createPromptDeliveryCoordinator({
        logger: silentLogger(),
        persistState: persistFn,
      });
      const composed = composeContextFeatures({
        context: makeTestFeatureContext({
          ref: metaRef,
          roomKind: "direct",
        }).context,
        features: [
          createUserMemoryUpdateFeature({
            memories,
            promptDelivery: coord,
          }),
        ],
      });
      await composed.bindSources({ bootstrap: "new" });
      composed.prepareInput(
        { ...makeTestMessage("Permanent error turn"), messageId: "m-perm" },
        { runId: "run-perm" },
      );
      composed.onRunTerminal({
        runId: "run-perm",
        terminal: { type: "canceled" },
      });
      await composed.flush();
      // Calling flush() a second time must NOT retry abandoned permanent errors.
      await composed.flush();
      expect(persistFn).toHaveBeenCalledTimes(1);
      await composed.release();
    }
  });

  it("lets in-flight W1 at current slotVersion fire onPersisted during confirmState drain before abort or 503", async () => {
    const memories = createUserMemoryTracker();
    const v1Sha = computeUserMemorySha256(v1Memory, "full");
    memories.record("agent-1", v1Memory);

    for (const interruption of ["abort_during_drain", "confirm_503"] as const) {
      const ref: ExecutionContextRef = {
        kind: "meta",
        agentId: "agent-1",
        roomId: `room-confirm-drain-${interruption}`,
      };
      let releaseW1!: () => void;
      let callCount = 0;
      const persistedSnapshots: Array<ContextPromptDeliveryState | undefined> =
        [];
      const onPersisted =
        vi.fn<NonNullable<PromptDeliveryCoordinatorOptions["onPersisted"]>>();
      const onInvalidated =
        vi.fn<NonNullable<PromptDeliveryCoordinatorOptions["onInvalidated"]>>();
      const coordinator = createPromptDeliveryCoordinator({
        logger: silentLogger(),
        persistState: async (_ref, stateSnapshot) => {
          callCount += 1;
          persistedSnapshots.push(stateSnapshot);
          if (callCount === 1) {
            await new Promise<void>((resolve) => {
              releaseW1 = resolve;
            });
            return;
          }
          if (interruption === "confirm_503") {
            throw new TeamHubRuntimeStateError(
              503,
              "Service Unavailable",
              undefined,
              true,
            );
          }
        },
        onPersisted,
        onInvalidated,
      });

      const composed = composeContextFeatures({
        context: makeTestFeatureContext({ ref, roomKind: "direct" }).context,
        features: [
          createUserMemoryUpdateFeature({
            memories,
            promptDelivery: coordinator,
          }),
        ],
      });
      await composed.bindSources({ bootstrap: "new" });

      // Run 1 promotes H1 (version 1); W1 is in flight with no newer schedule.
      composed.prepareInput(
        { ...makeTestMessage("Turn 1"), messageId: "m-1" },
        { runId: "run-1" },
      );
      composed.onRunTerminal({
        runId: "run-1",
        terminal: { type: "succeeded" },
      });
      await vi.waitFor(() => expect(callCount).toBe(1));

      // prepareMaintenance calls confirmState while W1 is in flight.
      const abortController = new AbortController();
      const preparing = composed.prepareMaintenance({
        trigger: { kind: "idle_suspend" },
        action: { kind: "compact", reason: "test" },
        signal: abortController.signal,
      });
      if (interruption === "abort_during_drain") {
        // Arriving user input aborts confirmState while W1 resolves HTTP 200.
        abortController.abort(new Error("input_arrived"));
        releaseW1();
        await expect(preparing).rejects.toThrow("input_arrived");
        expect(callCount).toBe(1);
      } else {
        // W1 resolves HTTP 200 during drain, then confirmState hits 503.
        releaseW1();
        await expect(preparing).rejects.toThrow("Service Unavailable");
        expect(callCount).toBe(2);
      }

      // W1 succeeded at the current slotVersion, so onPersisted fired for H1
      // without spurious re-scheduling of W1.
      expect(onPersisted).toHaveBeenCalledTimes(1);
      expect(onPersisted).toHaveBeenCalledWith(ref, {
        userMemorySha256: v1Sha,
        confirmedRunId: "run-1",
      });
      await composed.release();
      expect(callCount).toBe(interruption === "abort_during_drain" ? 1 : 2);

      // Rebinding loads H1 anchored at run-1 cleanly without triggering resend.
      onInvalidated.mockClear();
      const rebound = coordinator.forContext(
        makeTestFeatureContext({
          ref,
          roomKind: "direct",
          lastClaimedRunId: "run-1",
          promptDeliveryState: {
            userMemorySha256: v1Sha,
            confirmedRunId: "run-1",
          },
        }).context,
      );
      await rebound.flush();
      expect(onInvalidated).not.toHaveBeenCalled();
      expect(rebound.heldUserMemorySha256).toBe(v1Sha);
      expect(rebound.userMemoryResendRequired).toBe(false);
    }
  });

  it("escalates active offers to resend_required on canceled mid-run compaction and stream-failed pre-start handoff even when the Run succeeds", async () => {
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    };
    const slackSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail", "slack"],
      connectableAppKeys: ["gmail", "slack"],
      webSearchKeyBackends: ["tavily"],
    };
    const emptyResourcesSnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    };

    for (const scenario of ["turn0_initial", "turn2_with_held"] as const) {
      for (const trigger of [
        "mid_run_canceled",
        "prestart_stream_failed",
      ] as const) {
        for (const nextTurnMutation of ["unchanged", "revoked"] as const) {
          const memories = createUserMemoryTracker();
          const contextResources = createContextResourcesTracker();
          memories.record("agent-1", v1Memory);
          contextResources.record("agent-1", gmailSnapshot);

          const runtimeState = createInMemoryTeamHubRuntimeState();
          seedTestAgentConfig(runtimeState);
          const contextStore = new TeamHubExecutionContextStore({
            client: runtimeState.client,
          });
          await contextStore.start();
          await contextStore.ensure(metaRef, "active");

          const persistedWirePayloads: Array<
            ContextPromptDeliveryState | undefined
          > = [];
          const coordinator = createPromptDeliveryCoordinator({
            persistState: async (
              ref,
              stateSnapshot,
              expectedSessionRevision,
            ) => {
              persistedWirePayloads.push(stateSnapshot);
              const wireState = toWirePromptDeliveryState(stateSnapshot);
              await runtimeState.client.setContextPromptDeliveryState({
                context_key: encodeExecutionContextRef(ref),
                epoch: runtimeState.client.epoch,
                ...(expectedSessionRevision !== undefined
                  ? { expected_session_revision: expectedSessionRevision }
                  : {}),
                ...(wireState ? { prompt_delivery_state: wireState } : {}),
              });
            },
          });
          const composed = composeContextFeatures({
            context: makeTestFeatureContext({
              ref: metaRef,
              roomKind: "direct",
            }).context,
            features: [
              createContextInstructionsFeature({
                contextResources,
                promptDelivery: coordinator,
              }),
              createUserMemoryUpdateFeature({
                memories,
                promptDelivery: coordinator,
              }),
            ],
          });
          await composed.bindSources({ bootstrap: "new" });

          const targetRunNumber = scenario === "turn0_initial" ? 1 : 2;
          const startedInputs: string[] = [];
          let runNumber = 0;
          const provider: AgentProvider = {
            createSession: async () => ({
              threadId: `thread-uncertain-ok-${scenario}-${trigger}-${nextTurnMutation}`,
            }),
            resumeSession: async (prev) => prev,
            startRun: async (_session, input, spec?: ExecutionSpec) => {
              runNumber += 1;
              startedInputs.push(input.text);
              if (runNumber === targetRunNumber) {
                if (trigger === "mid_run_canceled") {
                  return agentRunWithEvents([
                    { type: "run.started" },
                    {
                      type: "activity.started",
                      kind: "recovery",
                      activityId: "comp-canceled-1",
                      title: "context_compaction",
                    },
                    {
                      type: "activity.finished",
                      activityId: "comp-canceled-1",
                      outcome: "canceled",
                    },
                    { type: "run.completed" },
                  ]);
                }
                spec?.onPreStartStatus?.({
                  type: "status.changed",
                  status: "queued",
                  stage: "compacting_context",
                });
                return {
                  events: (async function* (): AsyncIterable<RunEvent> {
                    yield { type: "run.started" };
                    throw new Error("event stream dropped mid-run");
                  })(),
                  wait: async (): Promise<RunResult> => ({
                    finalResponse: "done",
                  }),
                  cancel: () => undefined,
                };
              }
              return completedAgentRun();
            },
            steer: async () => ({ turnId: "unused" }),
            close: async () => undefined,
          };

          const state = new TestContextRuntimeState({
            databasePath: ":memory:",
            ref: metaRef,
          });
          const runLoop = new RunLoop({
            executionContextRef: metaRef,
            logger: silentLogger(),
            provider,
            runtimeName: "codex",
            runtimeSession: {
              threadId: `thread-uncertain-ok-${scenario}-${trigger}-${nextTurnMutation}`,
            },
            state,
            prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
            onRunInputDiscarded: (runId, messageIds, outcome) =>
              composed.onRunInputDiscarded({
                runId,
                messageIds,
                ...(outcome ? { outcome } : {}),
              }),
            onRunEvent: (event) => composed.onRunEvent(event),
            onRunTerminal: (runId, terminal) =>
              composed.onRunTerminal({ runId, terminal }),
          });

          runLoop.start();
          if (scenario === "turn2_with_held") {
            const run1Id = state.enqueueTrustedTurn([
              { ...makeTestMessage("Turn 1"), messageId: "m-1" },
            ]);
            runLoop.notifyWorkAvailable();
            await vi.waitFor(() =>
              expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
            );
            await composed.flush();
            memories.record("agent-1", v2Memory);
            contextResources.record("agent-1", slackSnapshot);
          }

          persistedWirePayloads.length = 0;
          const targetRunId = state.enqueueTrustedTurn([
            { ...makeTestMessage("Target Turn"), messageId: "m-target" },
          ]);
          runLoop.notifyWorkAvailable();
          await vi.waitFor(() =>
            expect(state.getLocalRun(targetRunId)?.status).toBe("succeeded"),
          );
          await composed.flush();

          // Succeeded Run must NOT promote offered hashes or clear to NULL.
          expect(persistedWirePayloads).not.toContain(undefined);
          expect(
            (await runtimeState.client.getContext(metaKey))
              .prompt_delivery_state,
          ).toEqual({
            user_memory_resend_required: true,
            context_resources_resend_required: true,
            confirmed_run_id: targetRunId,
          });

          if (nextTurnMutation === "revoked") {
            memories.record("agent-1", { version: 3, markdown: "" });
            contextResources.record("agent-1", emptyResourcesSnapshot);
          }
          const nextRunId = state.enqueueTrustedTurn([
            { ...makeTestMessage("Next Turn"), messageId: "m-next" },
          ]);
          runLoop.notifyWorkAvailable();
          await vi.waitFor(() =>
            expect(state.getLocalRun(nextRunId)?.status).toBe("succeeded"),
          );
          await composed.flush();

          const nextInput = startedInputs[startedInputs.length - 1]!;
          expect(nextInput).toContain("<user-memory-update");
          expect(nextInput).toContain("<context-resources-update>");
          if (nextTurnMutation === "revoked") {
            expect(nextInput).toContain("No memory yet.");
            expect(nextInput).toContain(REVOKED_CONTEXT_RESOURCES_BODY);
          } else {
            expect(nextInput).toContain("Keep updates concise");
            expect(nextInput).toContain(
              scenario === "turn0_initial" ? "gmail" : "slack",
            );
          }

          await runLoop.drain({ cancelActive: true });
          await composed.release();
          await contextStore.close();
        }
      }
    }
  });

  it("escalates unclosed native context_compaction when run.events closes or throws early, and ignores unrelated queued-run cancellation", async () => {
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    };
    const emptyResourcesSnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    };

    // Part A: RunLoop closes any unclosed native context_compaction as canceled
    // when run.events ends or throws before activity.finished.
    for (const streamEnd of ["early_close", "stream_throw"] as const) {
      for (const offerState of [
        "turn0_active_offers",
        "turn2_no_offers",
      ] as const) {
        const memories = createUserMemoryTracker();
        const contextResources = createContextResourcesTracker();
        memories.record("agent-1", v1Memory);
        contextResources.record("agent-1", gmailSnapshot);

        const runtimeState = createInMemoryTeamHubRuntimeState();
        seedTestAgentConfig(runtimeState);
        const contextStore = new TeamHubExecutionContextStore({
          client: runtimeState.client,
        });
        await contextStore.start();
        await contextStore.ensure(metaRef, "active");

        const coordinator = createPromptDeliveryCoordinator({
          persistState: async (ref, stateSnapshot, expectedSessionRevision) => {
            const wireState = toWirePromptDeliveryState(stateSnapshot);
            await runtimeState.client.setContextPromptDeliveryState({
              context_key: encodeExecutionContextRef(ref),
              epoch: runtimeState.client.epoch,
              ...(expectedSessionRevision !== undefined
                ? { expected_session_revision: expectedSessionRevision }
                : {}),
              ...(wireState ? { prompt_delivery_state: wireState } : {}),
            });
          },
        });
        const composed = composeContextFeatures({
          context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
            .context,
          features: [
            createContextInstructionsFeature({
              contextResources,
              promptDelivery: coordinator,
            }),
            createUserMemoryUpdateFeature({
              memories,
              promptDelivery: coordinator,
            }),
          ],
        });
        await composed.bindSources({ bootstrap: "new" });

        const targetRunNumber = offerState === "turn0_active_offers" ? 1 : 2;
        const startedInputs: string[] = [];
        let runNumber = 0;
        const provider: AgentProvider = {
          createSession: async () => ({
            threadId: `thread-unclosed-${streamEnd}-${offerState}`,
          }),
          resumeSession: async (prev) => prev,
          startRun: async (_session, input) => {
            runNumber += 1;
            startedInputs.push(input.text);
            if (runNumber === targetRunNumber) {
              return {
                events: (async function* (): AsyncIterable<RunEvent> {
                  yield { type: "run.started" };
                  yield {
                    type: "activity.started",
                    kind: "recovery",
                    activityId: "native-unclosed-1",
                    title: "context_compaction",
                  };
                  if (streamEnd === "stream_throw") {
                    throw new Error("stream terminated during compaction");
                  }
                })(),
                wait: async (): Promise<RunResult> => ({
                  finalResponse: "done",
                }),
                cancel: () => undefined,
              };
            }
            return completedAgentRun();
          },
          steer: async () => ({ turnId: "unused" }),
          close: async () => undefined,
        };

        const state = new TestContextRuntimeState({
          databasePath: ":memory:",
          ref: metaRef,
        });
        const runLoop = new RunLoop({
          executionContextRef: metaRef,
          logger: silentLogger(),
          provider,
          runtimeName: "codex",
          runtimeSession: {
            threadId: `thread-unclosed-${streamEnd}-${offerState}`,
          },
          state,
          prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
          onRunInputDiscarded: (runId, messageIds, outcome) =>
            composed.onRunInputDiscarded({
              runId,
              messageIds,
              ...(outcome ? { outcome } : {}),
            }),
          onRunEvent: (event) => composed.onRunEvent(event),
          onRunTerminal: (runId, terminal) =>
            composed.onRunTerminal({ runId, terminal }),
        });

        runLoop.start();
        if (offerState === "turn2_no_offers") {
          const run1Id = state.enqueueTrustedTurn([
            { ...makeTestMessage("Turn 1"), messageId: "m-1" },
          ]);
          runLoop.notifyWorkAvailable();
          await vi.waitFor(() =>
            expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
          );
          await composed.flush();
        }

        const targetRunId = state.enqueueTrustedTurn([
          { ...makeTestMessage("Unclosed Run"), messageId: "m-unclosed" },
        ]);
        runLoop.notifyWorkAvailable();
        await vi.waitFor(() =>
          expect(state.getLocalRun(targetRunId)?.status).toBe("succeeded"),
        );
        await composed.flush();

        expect(
          (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
        ).toEqual({
          user_memory_resend_required: true,
          context_resources_resend_required: true,
          confirmed_run_id: targetRunId,
        });

        // A subsequent clean Run receives authoritative updates and promotes
        // normally without re-escalating a stale compaction activity.
        if (offerState === "turn2_no_offers") {
          memories.record("agent-1", { version: 2, markdown: "" });
          contextResources.record("agent-1", emptyResourcesSnapshot);
        }
        const followUpRunId = state.enqueueTrustedTurn([
          { ...makeTestMessage("Follow-up Run"), messageId: "m-followup" },
        ]);
        runLoop.notifyWorkAvailable();
        await vi.waitFor(() =>
          expect(state.getLocalRun(followUpRunId)?.status).toBe("succeeded"),
        );
        await composed.flush();

        const followUpInput = startedInputs[startedInputs.length - 1]!;
        expect(followUpInput).toContain("<user-memory-update");
        expect(followUpInput).toContain("<context-resources-update>");
        if (offerState === "turn2_no_offers") {
          expect(followUpInput).toContain("No memory yet.");
          expect(followUpInput).toContain(REVOKED_CONTEXT_RESOURCES_BODY);
          expect(
            (await runtimeState.client.getContext(metaKey))
              .prompt_delivery_state,
          ).toEqual({
            user_memory_sha256: computeUserMemorySha256(
              { version: 2, markdown: "" },
              "full",
            ),
            context_resources_sha256: computeContextResourcesSha256(
              REVOKED_CONTEXT_RESOURCES_BODY,
              { contextKind: "meta", tier: "full" },
            ),
            confirmed_run_id: followUpRunId,
          });
        } else {
          expect(
            (await runtimeState.client.getContext(metaKey))
              .prompt_delivery_state,
          ).toEqual({
            user_memory_sha256: computeUserMemorySha256(v1Memory, "full"),
            context_resources_sha256: computeContextResourcesSha256(
              renderContextResourcesBody(gmailSnapshot, {
                contextKind: "meta",
                tier: "full",
              })!,
              { contextKind: "meta", tier: "full" },
            ),
            confirmed_run_id: followUpRunId,
          });
        }

        await runLoop.drain({ cancelActive: true });
        await composed.release();
        await contextStore.close();
      }
    }

    // Part B: Direct composed feature callers escalate unclosed compaction on
    // finishChannelRun without letting an unrelated queued-run cancellation
    // prematurely clear or escalate the active Run's compaction.
    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", gmailSnapshot);

    const persistedSnapshots: Array<ContextPromptDeliveryState | undefined> =
      [];
    const coordinator = createPromptDeliveryCoordinator({
      persistState: async (_ref, stateSnapshot) => {
        persistedSnapshots.push(stateSnapshot);
      },
    });
    const featureContext = makeTestFeatureContext({
      ref: metaRef,
      roomKind: "direct",
    }).context;
    const composed = composeContextFeatures({
      context: featureContext,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });
    const slot = coordinator.forContext(featureContext);

    composed.prepareInput(
      { ...makeTestMessage("Active Run"), messageId: "m-active" },
      { runId: "run-active" },
    );
    const v1MemSha = computeUserMemorySha256(v1Memory, "full");
    const gmailSha = computeContextResourcesSha256(
      renderContextResourcesBody(gmailSnapshot, {
        contextKind: "meta",
        tier: "full",
      })!,
      { contextKind: "meta", tier: "full" },
    );
    expect(slot.offeredUserMemorySha256("run-active")).toBe(v1MemSha);
    expect(slot.offeredContextResourcesSha256("run-active")).toBe(gmailSha);

    composed.onRunEvent({
      type: "activity.started",
      kind: "recovery",
      activityId: "direct-open-comp-1",
      title: "context_compaction",
    });

    // Canceling an unrelated queued Run must NOT escalate or clear the open compaction.
    composed.onRunTerminal({
      runId: "run-queued",
      terminal: { type: "canceled" },
    });
    await composed.flush();
    expect(slot.offeredUserMemorySha256("run-active")).toBe(v1MemSha);
    expect(slot.offeredContextResourcesSha256("run-active")).toBe(gmailSha);
    expect(slot.userMemoryResendRequired).toBe(false);
    expect(slot.contextResourcesResendRequired).toBe(false);
    expect(persistedSnapshots).toEqual([]);

    // When run-active finishes succeeded with the compaction still unclosed,
    // both channels escalate to resend_required and clear the open activity.
    composed.onRunTerminal({
      runId: "run-active",
      terminal: { type: "succeeded" },
    });
    await composed.flush();
    expect(slot.userMemoryResendRequired).toBe(true);
    expect(slot.contextResourcesResendRequired).toBe(true);
    expect(persistedSnapshots).toEqual([
      {
        userMemoryResendRequired: true,
        contextResourcesResendRequired: true,
        confirmedRunId: "run-active",
      },
    ]);

    // A subsequent clean Run promotes normally without re-escalating.
    const nextPrepared = composed.prepareInput(
      { ...makeTestMessage("Next Clean Run"), messageId: "m-clean" },
      { runId: "run-clean" },
    );
    expect(nextPrepared.rawMessage).toContain("<user-memory-update");
    expect(nextPrepared.rawMessage).toContain("<context-resources-update>");
    composed.onRunTerminal({
      runId: "run-clean",
      terminal: { type: "succeeded" },
    });
    await composed.flush();
    expect(slot.heldUserMemorySha256).toBe(v1MemSha);
    expect(slot.heldContextResourcesSha256).toBe(gmailSha);
    expect(slot.userMemoryResendRequired).toBe(false);
    expect(slot.contextResourcesResendRequired).toBe(false);
    await composed.release();
  });

  it("escalates pre-start compacting_context to resend_required when displaced by retrying_model or non-working status instead of confirming compaction", async () => {
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    };
    const slackSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail", "slack"],
      connectableAppKeys: ["gmail", "slack"],
      webSearchKeyBackends: ["tavily"],
    };
    const emptyResourcesSnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    };

    for (const displacedBy of [
      "retrying_model",
      "loading_local_model",
    ] as const) {
      for (const run2Offers of ["new_offers", "no_offers"] as const) {
        const memories = createUserMemoryTracker();
        const contextResources = createContextResourcesTracker();
        memories.record("agent-1", v1Memory);
        contextResources.record("agent-1", gmailSnapshot);

        const runtimeState = createInMemoryTeamHubRuntimeState();
        seedTestAgentConfig(runtimeState);
        const contextStore = new TeamHubExecutionContextStore({
          client: runtimeState.client,
        });
        await contextStore.start();
        await contextStore.ensure(metaRef, "active");

        const persistedWirePayloads: Array<
          ContextPromptDeliveryState | undefined
        > = [];
        const coordinator = createPromptDeliveryCoordinator({
          persistState: async (ref, stateSnapshot, expectedSessionRevision) => {
            persistedWirePayloads.push(stateSnapshot);
            const wireState = toWirePromptDeliveryState(stateSnapshot);
            await runtimeState.client.setContextPromptDeliveryState({
              context_key: encodeExecutionContextRef(ref),
              epoch: runtimeState.client.epoch,
              ...(expectedSessionRevision !== undefined
                ? { expected_session_revision: expectedSessionRevision }
                : {}),
              ...(wireState ? { prompt_delivery_state: wireState } : {}),
            });
          },
        });
        const composed = composeContextFeatures({
          context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
            .context,
          features: [
            createContextInstructionsFeature({
              contextResources,
              promptDelivery: coordinator,
            }),
            createUserMemoryUpdateFeature({
              memories,
              promptDelivery: coordinator,
            }),
          ],
        });
        await composed.bindSources({ bootstrap: "new" });

        const startedInputs: string[] = [];
        let runNumber = 0;
        const provider: AgentProvider = {
          createSession: async () => ({
            threadId: `thread-prestart-displaced-${displacedBy}-${run2Offers}`,
          }),
          resumeSession: async (prev) => prev,
          startRun: async (_session, input, spec?: ExecutionSpec) => {
            runNumber += 1;
            startedInputs.push(input.text);
            if (runNumber === 2) {
              spec?.onPreStartStatus?.({
                type: "status.changed",
                status: "queued",
                stage: "compacting_context",
              });
              if (displacedBy === "retrying_model") {
                spec?.onPreStartStatus?.({
                  type: "status.changed",
                  status: "queued",
                  stage: "retrying_model",
                });
              } else {
                spec?.onPreStartStatus?.({
                  type: "status.changed",
                  status: "queued",
                  stage: "loading_local_model",
                });
              }
            }
            return completedAgentRun();
          },
          steer: async () => ({ turnId: "unused" }),
          close: async () => undefined,
        };

        const state = new TestContextRuntimeState({
          databasePath: ":memory:",
          ref: metaRef,
        });
        const runLoop = new RunLoop({
          executionContextRef: metaRef,
          logger: silentLogger(),
          provider,
          runtimeName: "codex",
          runtimeSession: {
            threadId: `thread-prestart-displaced-${displacedBy}-${run2Offers}`,
          },
          state,
          prepareInput: (msg, ctx) => composed.prepareInput(msg, ctx),
          onRunInputDiscarded: (runId, messageIds, outcome) =>
            composed.onRunInputDiscarded({
              runId,
              messageIds,
              ...(outcome ? { outcome } : {}),
            }),
          onRunEvent: (event) => composed.onRunEvent(event),
          onRunTerminal: (runId, terminal) =>
            composed.onRunTerminal({ runId, terminal }),
        });

        const run1Id = state.enqueueTrustedTurn([
          { ...makeTestMessage("Turn 1"), messageId: "m-1" },
        ]);
        runLoop.start();
        await vi.waitFor(() =>
          expect(state.getLocalRun(run1Id)?.status).toBe("succeeded"),
        );
        await composed.flush();

        if (run2Offers === "new_offers") {
          memories.record("agent-1", v2Memory);
          contextResources.record("agent-1", slackSnapshot);
        }
        persistedWirePayloads.length = 0;

        const run2Id = state.enqueueTrustedTurn([
          { ...makeTestMessage("Turn 2"), messageId: "m-2" },
        ]);
        runLoop.notifyWorkAvailable();
        await vi.waitFor(() =>
          expect(state.getLocalRun(run2Id)?.status).toBe("succeeded"),
        );
        await composed.flush();

        // Must NOT confirm compaction (NULL) and must NOT promote new offers.
        expect(persistedWirePayloads).not.toContain(undefined);
        expect(
          (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
        ).toEqual({
          user_memory_resend_required: true,
          context_resources_resend_required: true,
          confirmed_run_id: run2Id,
        });

        // Emptying memory and revoking all apps before Run 3 must still emit
        // explicit revocation and empty-memory updates.
        memories.record("agent-1", { version: 3, markdown: "" });
        contextResources.record("agent-1", emptyResourcesSnapshot);
        const run3Id = state.enqueueTrustedTurn([
          { ...makeTestMessage("Turn 3"), messageId: "m-3" },
        ]);
        runLoop.notifyWorkAvailable();
        await vi.waitFor(() =>
          expect(state.getLocalRun(run3Id)?.status).toBe("succeeded"),
        );
        await composed.flush();

        expect(startedInputs[2]).toContain("<user-memory-update");
        expect(startedInputs[2]).toContain("No memory yet.");
        expect(startedInputs[2]).toContain("<context-resources-update>");
        expect(startedInputs[2]).toContain(REVOKED_CONTEXT_RESOURCES_BODY);

        await runLoop.drain({ cancelActive: true });
        await composed.release();
        await contextStore.close();
      }
    }
  });

  it("omits unpersisted confirmedRunId from onInvalidated and waits for sibling channels before advancing confirmedRunId, while preserving confirmedRunId on 200 OK prepareForCompaction", async () => {
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail", "slack"],
      webSearchKeyBackends: ["tavily"],
    };
    const slackSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail", "slack"],
      connectableAppKeys: ["gmail", "slack"],
      webSearchKeyBackends: ["tavily"],
    };
    const shaA = computeUserMemorySha256(v1Memory, "full");
    const shaB = computeUserMemorySha256(v2Memory, "full");
    const shaX = computeContextResourcesSha256(
      renderContextResourcesBody(gmailSnapshot, {
        contextKind: "meta",
        tier: "full",
      })!,
      { contextKind: "meta", tier: "full" },
    );
    const metaWireRef = {
      kind: "meta" as const,
      agent_id: metaRef.agentId,
      room_id: metaRef.roomId,
    };

    for (const arm of ["persist_503", "persist_200"] as const) {
      const runtimeState = createInMemoryTeamHubRuntimeState();
      seedTestAgentConfig(runtimeState);
      const contextStore = new TeamHubExecutionContextStore({
        client: runtimeState.client,
      });
      await contextStore.start();
      await contextStore.ensure(metaRef, "active");
      await runtimeState.client.checkpointSession({
        context_key: metaKey,
        epoch: runtimeState.client.epoch,
        checkpoint: {
          expected_revision: "0",
          provider_kind: "local",
          schema_version: "1",
          session: { threadId: `thread-sibling-${arm}` },
          thread_id: `thread-sibling-${arm}`,
          configuration_revision: "1",
        },
      });

      let failRun2With503 = false;
      const invalidatedSnapshots: Array<
        ContextPromptDeliveryState | undefined
      > = [];
      const coordinator = createPromptDeliveryCoordinator({
        logger: silentLogger(),
        readSessionRevision: () => "1",
        readLastClaimedRunId: (ref) =>
          contextStore.cached(ref)?.lastClaimedRunId,
        persistState: async (ref, stateSnapshot, expectedSessionRevision) => {
          if (failRun2With503) {
            throw new TeamHubRuntimeStateError(
              503,
              "Service Unavailable",
              undefined,
              true,
            );
          }
          const wireState = toWirePromptDeliveryState(stateSnapshot);
          await runtimeState.client.setContextPromptDeliveryState({
            context_key: encodeExecutionContextRef(ref),
            epoch: runtimeState.client.epoch,
            ...(expectedSessionRevision !== undefined
              ? { expected_session_revision: expectedSessionRevision }
              : {}),
            ...(wireState ? { prompt_delivery_state: wireState } : {}),
          });
        },
        onInvalidated: (ref, stateSnapshot) => {
          invalidatedSnapshots.push(stateSnapshot);
          contextStore.observePromptDeliveryState(ref, stateSnapshot);
        },
        onPersisted: (ref, stateSnapshot) =>
          contextStore.observePromptDeliveryState(ref, stateSnapshot),
      });

      const memories = createUserMemoryTracker();
      const contextResources = createContextResourcesTracker();
      memories.record("agent-1", v1Memory);
      contextResources.record("agent-1", gmailSnapshot);

      const bindComposed = async (bootstrap: "new" | "restored") => {
        const cached = contextStore.cached(metaRef)!;
        const composed = composeContextFeatures({
          context: makeTestFeatureContext({
            ref: metaRef,
            roomKind: "direct",
            promptDeliveryState: cached.promptDeliveryState,
            lastClaimedRunId: cached.lastClaimedRunId,
          }).context,
          // context-instructions runs BEFORE user-memory-update on onRunTerminal.
          features: [
            createContextInstructionsFeature({
              contextResources,
              promptDelivery: coordinator,
            }),
            createUserMemoryUpdateFeature({
              memories,
              promptDelivery: coordinator,
            }),
          ],
        });
        await composed.bindSources({ bootstrap });
        return composed;
      };

      const composed1 = await bindComposed("new");

      // Run 1: delivers Memory A + Resources X and commits cleanly.
      runtimeState.recordClaimedRun(metaWireRef, "run-1");
      contextStore.observeLastClaimedRunId(metaRef, "run-1");
      composed1.prepareInput(
        { ...makeTestMessage("Turn 1"), messageId: "s-m1" },
        { runId: "run-1" },
      );
      composed1.onRunTerminal({
        runId: "run-1",
        terminal: { type: "succeeded" },
      });
      await composed1.flush();
      expect(contextStore.cached(metaRef)?.promptDeliveryState).toEqual({
        userMemorySha256: shaA,
        contextResourcesSha256: shaX,
        confirmedRunId: "run-1",
      });

      // Run 2: delivers Memory B and an uncertain Resources steer Y.
      invalidatedSnapshots.length = 0;
      failRun2With503 = arm === "persist_503";
      memories.record("agent-1", v2Memory);
      runtimeState.recordClaimedRun(metaWireRef, "run-2");
      contextStore.observeLastClaimedRunId(metaRef, "run-2");
      composed1.prepareInput(
        { ...makeTestMessage("Turn 2"), messageId: "s-m2" },
        { runId: "run-2" },
      );
      contextResources.record("agent-1", slackSnapshot);
      composed1.prepareInput(
        { ...makeTestMessage("Steer 2"), messageId: "s-m2-steer" },
        { runId: "run-2" },
      );
      composed1.onRunInputDiscarded({
        runId: "run-2",
        messageIds: ["s-m2-steer"],
        outcome: "uncertain",
      });
      composed1.onRunTerminal({
        runId: "run-2",
        terminal: { type: "succeeded" },
      });

      // onInvalidated fired during context-instructions settlement must omit confirmedRunId.
      expect(invalidatedSnapshots).toEqual([
        {
          userMemorySha256: shaA,
          contextResourcesResendRequired: true,
        },
      ]);

      await composed1.flush();
      await composed1.release();

      if (arm === "persist_503") {
        // Without a 200 OK persist, cached state must never carry confirmedRunId: "run-2".
        expect(contextStore.cached(metaRef)?.promptDeliveryState).toEqual({
          userMemorySha256: shaA,
          contextResourcesResendRequired: true,
        });

        // Memory rolls back B -> A; in-process rebind MUST NOT suppress A against stale shaA.
        failRun2With503 = false;
        memories.record("agent-1", { version: 3, markdown: v1Memory.markdown });
        const composed2 = await bindComposed("restored");
        runtimeState.recordClaimedRun(metaWireRef, "run-3");
        contextStore.observeLastClaimedRunId(metaRef, "run-3");
        const rollbackTurn = composed2.prepareInput(
          { ...makeTestMessage("Turn 3 rollback"), messageId: "s-m3" },
          { runId: "run-3" },
        ).rawMessage;
        expect(rollbackTurn).toContain('<user-memory-update version="3">');
        expect(rollbackTurn).toContain("<context-resources-update>");
        await composed2.release();
      } else {
        // Control path: 200 OK persist caches shaB + contextResourcesResendRequired + confirmedRunId: "run-2".
        expect(contextStore.cached(metaRef)?.promptDeliveryState).toEqual({
          userMemorySha256: shaB,
          contextResourcesResendRequired: true,
          confirmedRunId: "run-2",
        });

        const composed2 = await bindComposed("restored");
        runtimeState.recordClaimedRun(metaWireRef, "run-3");
        contextStore.observeLastClaimedRunId(metaRef, "run-3");
        const nextTurn = composed2.prepareInput(
          { ...makeTestMessage("Turn 3 unchanged B"), messageId: "s-m3" },
          { runId: "run-3" },
        ).rawMessage;
        expect(nextTurn).not.toContain("<user-memory");
        expect(nextTurn).toContain("<context-resources-update>");
        composed2.onRunTerminal({
          runId: "run-3",
          terminal: { type: "succeeded" },
        });
        await composed2.flush();

        // prepareMaintenance 200 OK preserves confirmedRunId in contextStore (no trailing onInvalidated wipe).
        invalidatedSnapshots.length = 0;
        await composed2.prepareMaintenance({
          trigger: { kind: "idle_suspend" },
          action: { kind: "compact", reason: "test" },
          signal: new AbortController().signal,
        });
        expect(invalidatedSnapshots).toEqual([]);
        expect(contextStore.cached(metaRef)?.promptDeliveryState).toEqual({
          userMemoryResendRequired: true,
          contextResourcesResendRequired: true,
          confirmedRunId: "run-3",
        });
        await composed2.release();
      }

      await contextStore.close();
    }
  });

  it("fences unclaimed queued-run cancellations via readLastClaimedRunId across fresh, idle, and active offer-less runs", async () => {
    const emptyResourcesSnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    };
    const shaA = computeUserMemorySha256(v1Memory, "full");
    const metaWireRef = {
      kind: "meta" as const,
      agent_id: metaRef.agentId,
      room_id: metaRef.roomId,
    };

    const runtimeState = createInMemoryTeamHubRuntimeState();
    seedTestAgentConfig(runtimeState);
    const contextStore = new TeamHubExecutionContextStore({
      client: runtimeState.client,
    });
    await contextStore.start();
    await contextStore.ensure(metaRef, "active");
    await runtimeState.client.checkpointSession({
      context_key: metaKey,
      epoch: runtimeState.client.epoch,
      checkpoint: {
        expected_revision: "0",
        provider_kind: "local",
        schema_version: "1",
        session: { threadId: "thread-unclaimed-cancel" },
        thread_id: "thread-unclaimed-cancel",
        configuration_revision: "1",
      },
    });

    const persistCalls: Array<ContextPromptDeliveryState | undefined> = [];
    const coordinator = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      readSessionRevision: () => "1",
      readLastClaimedRunId: (ref) => contextStore.cached(ref)?.lastClaimedRunId,
      persistState: async (ref, stateSnapshot, expectedSessionRevision) => {
        persistCalls.push(stateSnapshot);
        const wireState = toWirePromptDeliveryState(stateSnapshot);
        await runtimeState.client.setContextPromptDeliveryState({
          context_key: encodeExecutionContextRef(ref),
          epoch: runtimeState.client.epoch,
          ...(expectedSessionRevision !== undefined
            ? { expected_session_revision: expectedSessionRevision }
            : {}),
          ...(wireState ? { prompt_delivery_state: wireState } : {}),
        });
      },
      onInvalidated: (ref, stateSnapshot) =>
        contextStore.observePromptDeliveryState(ref, stateSnapshot),
      onPersisted: (ref, stateSnapshot) =>
        contextStore.observePromptDeliveryState(ref, stateSnapshot),
    });

    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", emptyResourcesSnapshot);

    const bindComposed = async (bootstrap: "new" | "restored") => {
      const cached = contextStore.cached(metaRef)!;
      const composed = composeContextFeatures({
        context: makeTestFeatureContext({
          ref: metaRef,
          roomKind: "direct",
          promptDeliveryState: cached.promptDeliveryState,
          lastClaimedRunId: cached.lastClaimedRunId,
        }).context,
        features: [
          createContextInstructionsFeature({
            contextResources,
            promptDelivery: coordinator,
          }),
          createUserMemoryUpdateFeature({
            memories,
            promptDelivery: coordinator,
          }),
        ],
      });
      await composed.bindSources({ bootstrap });
      return composed;
    };

    const composed1 = await bindComposed("new");

    // 1) Fresh Context with zero claimed Runs: canceling unclaimed queued run must be a no-op.
    composed1.onRunTerminal({
      runId: "run-queued-fresh",
      terminal: { type: "canceled" },
    });
    await composed1.flush();
    expect(persistCalls).toEqual([]);
    expect(contextStore.cached(metaRef)?.promptDeliveryState).toBeUndefined();

    // 2) Claimed run-1 succeeds with Memory A and empty resources.
    runtimeState.recordClaimedRun(metaWireRef, "run-1");
    contextStore.observeLastClaimedRunId(metaRef, "run-1");
    composed1.prepareInput(
      { ...makeTestMessage("Turn 1"), messageId: "u-m1" },
      { runId: "run-1" },
    );
    composed1.onRunTerminal({
      runId: "run-1",
      terminal: { type: "succeeded" },
    });
    await composed1.flush();
    expect(contextStore.cached(metaRef)?.promptDeliveryState).toEqual({
      userMemorySha256: shaA,
      confirmedRunId: "run-1",
    });

    // 3) Idle Context: canceling unclaimed queued run-2 must not overwrite confirmedRunId or persist.
    persistCalls.length = 0;
    composed1.onRunTerminal({
      runId: "run-2",
      terminal: { type: "canceled" },
    });
    await composed1.flush();
    expect(persistCalls).toEqual([]);
    expect(contextStore.cached(metaRef)?.promptDeliveryState).toEqual({
      userMemorySha256: shaA,
      confirmedRunId: "run-1",
    });

    // Rebinding after idle queued-run cancellation preserves shaA without spurious updates.
    await composed1.release();
    const composed2 = await bindComposed("restored");

    // 4) Offer-less active claimed run-3 with an in-flight compaction activity:
    // canceling unclaimed queued run-4 must not escalate run-3's compaction or overwrite confirmedRunId.
    runtimeState.recordClaimedRun(metaWireRef, "run-3");
    contextStore.observeLastClaimedRunId(metaRef, "run-3");
    const quietTurn = composed2.prepareInput(
      { ...makeTestMessage("Turn 2 quiet"), messageId: "u-m2" },
      { runId: "run-3" },
    ).rawMessage;
    expect(quietTurn).not.toContain("<user-memory");
    expect(quietTurn).not.toContain("<context-resources");

    composed2.onRunEvent({
      type: "activity.started",
      activityId: "cmp-active",
      kind: "recovery",
      title: "context_compaction",
    });
    composed2.onRunTerminal({
      runId: "run-4",
      terminal: { type: "canceled" },
    });
    await composed2.flush();
    expect(persistCalls).toEqual([]);
    expect(contextStore.cached(metaRef)?.promptDeliveryState).toEqual({
      userMemorySha256: shaA,
      confirmedRunId: "run-1",
    });

    // When run-3's compaction finishes failed (no compaction) and run-3 succeeds, shaA stays confirmed.
    composed2.onRunEvent({
      type: "activity.finished",
      activityId: "cmp-active",
      outcome: "failed",
    });
    composed2.onRunTerminal({
      runId: "run-3",
      terminal: { type: "succeeded" },
    });
    await composed2.flush();
    expect(persistCalls).toEqual([
      {
        userMemorySha256: shaA,
        confirmedRunId: "run-3",
      },
    ]);
    expect(contextStore.cached(metaRef)?.promptDeliveryState).toEqual({
      userMemorySha256: shaA,
      confirmedRunId: "run-3",
    });

    await composed2.release();
    await contextStore.close();
  });

  it("escalates unclosed compaction on an offer-less failed claimed run and clears compactionActivityIds before subsequent runs", async () => {
    const emptyResourcesSnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    };
    const shaA = computeUserMemorySha256(v1Memory, "full");
    const metaWireRef = {
      kind: "meta" as const,
      agent_id: metaRef.agentId,
      room_id: metaRef.roomId,
    };

    const runtimeState = createInMemoryTeamHubRuntimeState();
    seedTestAgentConfig(runtimeState);
    const contextStore = new TeamHubExecutionContextStore({
      client: runtimeState.client,
    });
    await contextStore.start();
    await contextStore.ensure(metaRef, "active");
    await runtimeState.client.checkpointSession({
      context_key: metaKey,
      epoch: runtimeState.client.epoch,
      checkpoint: {
        expected_revision: "0",
        provider_kind: "local",
        schema_version: "1",
        session: { threadId: "thread-offerless-unclosed-compact" },
        thread_id: "thread-offerless-unclosed-compact",
        configuration_revision: "1",
      },
    });

    const coordinator = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      readSessionRevision: () => "1",
      readLastClaimedRunId: (ref) => contextStore.cached(ref)?.lastClaimedRunId,
      persistState: async (ref, stateSnapshot, expectedSessionRevision) => {
        const wireState = toWirePromptDeliveryState(stateSnapshot);
        await runtimeState.client.setContextPromptDeliveryState({
          context_key: encodeExecutionContextRef(ref),
          epoch: runtimeState.client.epoch,
          ...(expectedSessionRevision !== undefined
            ? { expected_session_revision: expectedSessionRevision }
            : {}),
          ...(wireState ? { prompt_delivery_state: wireState } : {}),
        });
      },
      onInvalidated: (ref, stateSnapshot) =>
        contextStore.observePromptDeliveryState(ref, stateSnapshot),
      onPersisted: (ref, stateSnapshot) =>
        contextStore.observePromptDeliveryState(ref, stateSnapshot),
    });

    const memories = createUserMemoryTracker();
    const contextResources = createContextResourcesTracker();
    memories.record("agent-1", v1Memory);
    contextResources.record("agent-1", emptyResourcesSnapshot);

    const composed = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
      }).context,
      features: [
        createContextInstructionsFeature({
          contextResources,
          promptDelivery: coordinator,
        }),
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed.bindSources({ bootstrap: "new" });

    // Run 1 establishes Memory A (shaA).
    runtimeState.recordClaimedRun(metaWireRef, "run-1");
    contextStore.observeLastClaimedRunId(metaRef, "run-1");
    composed.prepareInput(
      { ...makeTestMessage("Turn 1"), messageId: "oc-m1" },
      { runId: "run-1" },
    );
    composed.onRunTerminal({
      runId: "run-1",
      terminal: { type: "succeeded" },
    });
    await composed.flush();
    expect(
      (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
    ).toEqual({
      user_memory_sha256: shaA,
      confirmed_run_id: "run-1",
    });

    // Run 2 is claimed with zero new offers, starts compaction "cmp-1", and fails without activity.finished.
    runtimeState.recordClaimedRun(metaWireRef, "run-2");
    contextStore.observeLastClaimedRunId(metaRef, "run-2");
    const run2Input = composed.prepareInput(
      { ...makeTestMessage("Turn 2 unchanged"), messageId: "oc-m2" },
      { runId: "run-2" },
    ).rawMessage;
    expect(run2Input).not.toContain("<user-memory");
    composed.onRunEvent({
      type: "activity.started",
      activityId: "cmp-1",
      kind: "recovery",
      title: "context_compaction",
    });
    composed.onRunTerminal({
      runId: "run-2",
      terminal: { type: "failed", error: "stream_closed" },
    });
    await composed.flush();

    expect(
      (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
    ).toEqual({
      user_memory_resend_required: true,
      confirmed_run_id: "run-2",
    });
    expect(contextStore.cached(metaRef)?.promptDeliveryState).toEqual({
      userMemoryResendRequired: true,
      confirmedRunId: "run-2",
    });

    // Run 3 resends Memory A and succeeds cleanly; "cmp-1" was cleared and must not falsely invalidate run-3.
    runtimeState.recordClaimedRun(metaWireRef, "run-3");
    contextStore.observeLastClaimedRunId(metaRef, "run-3");
    const run3Input = composed.prepareInput(
      { ...makeTestMessage("Turn 3 resend"), messageId: "oc-m3" },
      { runId: "run-3" },
    ).rawMessage;
    expect(run3Input).toContain('<user-memory-update version="1">');
    composed.onRunTerminal({
      runId: "run-3",
      terminal: { type: "succeeded" },
    });
    await composed.flush();

    expect(
      (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
    ).toEqual({
      user_memory_sha256: shaA,
      confirmed_run_id: "run-3",
    });

    await composed.release();
    await contextStore.close();
  });

  it("hydrates cleanly as absent when session_revision is 0 even if lastClaimedRunId is set from a pre-session crash", async () => {
    const emptyResourcesSnapshot = {
      connectedApps: false,
      connectedAppKeys: [],
      connectableAppKeys: [],
      webSearchKeyBackends: [],
    };
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
    };

    for (const mode of ["empty_turn1", "nonempty_turn1"] as const) {
      const onInvalidated =
        vi.fn<NonNullable<PromptDeliveryCoordinatorOptions["onInvalidated"]>>();
      const coordinator = createPromptDeliveryCoordinator({
        logger: silentLogger(),
        readSessionRevision: () => "0",
        onInvalidated,
      });

      const memories = createUserMemoryTracker();
      const contextResources = createContextResourcesTracker();
      if (mode === "empty_turn1") {
        memories.record("agent-1", { version: 1, markdown: "" });
        contextResources.record("agent-1", emptyResourcesSnapshot);
      } else {
        memories.record("agent-1", v1Memory);
        contextResources.record("agent-1", gmailSnapshot);
      }

      const featureContext = makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        lastClaimedRunId: "run-pre-session-crash",
        promptDeliveryState: undefined,
      }).context;

      const composed = composeContextFeatures({
        context: featureContext,
        features: [
          createContextInstructionsFeature({
            contextResources,
            promptDelivery: coordinator,
          }),
          createUserMemoryUpdateFeature({
            memories,
            promptDelivery: coordinator,
          }),
        ],
      });
      await composed.bindSources({ bootstrap: "restored" });

      expect(onInvalidated).not.toHaveBeenCalled();
      const slot = coordinator.forContext(featureContext);
      expect(slot.userMemoryResendRequired).toBe(false);
      expect(slot.contextResourcesResendRequired).toBe(false);

      const turn1 = composed.prepareInput(
        { ...makeTestMessage("Turn 1"), messageId: `s0-${mode}` },
        { runId: "run-2" },
      ).rawMessage;

      if (mode === "empty_turn1") {
        expect(turn1).not.toContain("<user-memory");
        expect(turn1).not.toContain("<context-resources");
      } else {
        expect(turn1).toContain('<user-memory version="1">');
        expect(turn1).not.toContain("<user-memory-update");
        expect(turn1).toContain("<context-resources>");
        expect(turn1).not.toContain("<context-resources-update");
      }

      await composed.release();
    }
  });
});

describe("PromptDeliveryOfferLedger", () => {
  it("tracks channels independently, caches decisions per run/message, and rolls back discarded inputs", () => {
    const ledger = createPromptDeliveryOfferLedger();
    const computeMem1 = vi.fn(() => ({ text: "mem-v1", sha256: "sha-m1" }));
    const computeRes1 = vi.fn(() => ({ text: "res-v1", sha256: "sha-r1" }));

    expect(ledger.decide("userMemory", "run-1", "m-1", computeMem1)).toBe(
      "mem-v1",
    );
    expect(ledger.decide("userMemory", "run-1", "m-1", computeMem1)).toBe(
      "mem-v1",
    );
    expect(computeMem1).toHaveBeenCalledTimes(1);

    expect(ledger.decide("contextResources", "run-1", "m-1", computeRes1)).toBe(
      "res-v1",
    );
    expect(ledger.offered("userMemory", "run-1")).toBe("sha-m1");
    expect(ledger.offered("contextResources", "run-1")).toBe("sha-r1");

    // A later steer offers v2 on both channels, then gets discarded before apply.
    expect(
      ledger.decide("userMemory", "run-1", "m-steer", () => ({
        text: "mem-v2",
        sha256: "sha-m2",
      })),
    ).toBe("mem-v2");
    expect(
      ledger.decide("contextResources", "run-1", "m-steer", () => ({
        text: "res-v2",
        sha256: "sha-r2",
      })),
    ).toBe("res-v2");
    expect(ledger.offered("userMemory", "run-1")).toBe("sha-m2");

    ledger.discardRunInputs("run-1", ["m-steer"]);
    expect(ledger.offered("userMemory", "run-1")).toBe("sha-m1");
    expect(ledger.offered("contextResources", "run-1")).toBe("sha-r1");

    // Discarded messageId can be re-evaluated cleanly on retry.
    const recomputeSteer = vi.fn(() => null);
    expect(
      ledger.decide("userMemory", "run-1", "m-steer", recomputeSteer),
    ).toBeNull();
    expect(recomputeSteer).toHaveBeenCalledTimes(1);

    // Unrelated queued run cancellation must leave active run-1 intact and report none.
    expect(ledger.finishRun("userMemory", "run-queued", false)).toEqual({
      outcome: "none",
    });
    expect(ledger.offered("userMemory", "run-1")).toBe("sha-m1");

    // Completing run-1 promotes surviving v1 offers per channel and cleans up.
    expect(ledger.finishRun("userMemory", "run-1", true)).toEqual({
      outcome: "promoted",
      sha256: "sha-m1",
    });
    expect(ledger.offered("userMemory", "run-1")).toBeUndefined();
    expect(ledger.offered("contextResources", "run-1")).toBe("sha-r1");
    expect(ledger.finishRun("contextResources", "run-1", true)).toEqual({
      outcome: "promoted",
      sha256: "sha-r1",
    });
    expect(ledger.offered("contextResources", "run-1")).toBeUndefined();

    // Failed run with an offer reports ambiguous on the offered channel and none on the untouched one.
    ledger.decide("userMemory", "run-2", "m-2", () => ({
      text: "mem-v2",
      sha256: "sha-m2",
    }));
    expect(ledger.finishRun("userMemory", "run-2", false)).toEqual({
      outcome: "ambiguous",
    });
    expect(ledger.finishRun("contextResources", "run-2", false)).toEqual({
      outcome: "none",
    });

    // Uncertain steer marks the channel ambiguous even when the Run succeeds.
    ledger.decide("userMemory", "run-3", "m-3", () => ({
      text: "mem-v3",
      sha256: "sha-m3",
    }));
    ledger.markRunInputsUncertain("run-3", ["m-3"]);
    expect(ledger.offered("userMemory", "run-3")).toBeUndefined();
    expect(ledger.isOfferedUncertain("userMemory", "run-3")).toBe(true);
    expect(ledger.finishRun("userMemory", "run-3", true)).toEqual({
      outcome: "ambiguous",
    });
  });

  it("supports anonymous runId fallback, bounded decision cache, and full clear", () => {
    const ledger = createPromptDeliveryOfferLedger();
    expect(
      ledger.decide("userMemory", undefined, "m-anon", () => ({
        text: "anon-v1",
        sha256: "sha-anon",
      })),
    ).toBe("anon-v1");
    expect(ledger.offered("userMemory")).toBe("sha-anon");
    expect(ledger.finishRun("userMemory", "run-99", true)).toEqual({
      outcome: "promoted",
      sha256: "sha-anon",
    });
    expect(ledger.offered("userMemory")).toBeUndefined();

    // Failed anonymous run with null decision still clears its cached decision and reports none.
    const firstNull = vi.fn(() => null);
    expect(ledger.decide("userMemory", undefined, "m-retry", firstNull)).toBe(
      null,
    );
    expect(ledger.finishRun("userMemory", "run-fail", false)).toEqual({
      outcome: "none",
    });
    const secondTry = vi.fn(() => ({ text: "now-ready", sha256: "sha-now" }));
    expect(ledger.decide("userMemory", undefined, "m-retry", secondTry)).toBe(
      "now-ready",
    );
    expect(secondTry).toHaveBeenCalledTimes(1);

    // Filling beyond 256 decided entries evicts the oldest entry.
    for (let i = 0; i < 260; i += 1) {
      ledger.decide("contextResources", "run-cap", `msg-${i}`, () => null);
    }
    const recomputeOldest = vi.fn(() => ({ text: "evicted", sha256: "sha-e" }));
    expect(
      ledger.decide("contextResources", "run-cap", "msg-0", recomputeOldest),
    ).toBe("evicted");
    expect(recomputeOldest).toHaveBeenCalledTimes(1);

    ledger.clear();
    expect(ledger.offered("userMemory")).toBeUndefined();
    expect(ledger.offered("contextResources", "run-cap")).toBeUndefined();
  });

  it("marks active offers compacted across markCompacted() so failed runs stay ambiguous while succeeded runs only promote post-compaction steers", () => {
    const ledger = createPromptDeliveryOfferLedger();

    // 1) Pre-compaction offer (even if uncertain) is hidden from offered() and
    // isOfferedUncertain() after markCompacted(), clears cached decisions, and
    // does NOT promote on a succeeded Run.
    const compute1 = vi.fn(() => ({ text: "mem-v1", sha256: "sha-m1" }));
    expect(ledger.decide("userMemory", "run-1", "m-1", compute1)).toBe(
      "mem-v1",
    );
    ledger.markRunInputsUncertain("run-1", ["m-1"]);
    expect(ledger.isOfferedUncertain("userMemory", "run-1")).toBe(true);

    ledger.markCompacted();
    expect(ledger.offered("userMemory", "run-1")).toBeUndefined();
    expect(ledger.isOfferedUncertain("userMemory", "run-1")).toBe(false);
    expect(ledger.finishRun("userMemory", "run-1", true)).toEqual({
      outcome: "none",
    });

    // 2) Failed Run after markCompacted() still reports ambiguous because the
    // prepared input may have landed in the compacted session.
    ledger.decide("userMemory", "run-2", "m-2", () => ({
      text: "mem-v2",
      sha256: "sha-m2",
    }));
    ledger.decide("contextResources", "run-2", "m-2", () => ({
      text: "res-v2",
      sha256: "sha-r2",
    }));
    ledger.markCompacted();
    expect(ledger.finishRun("userMemory", "run-2", false)).toEqual({
      outcome: "ambiguous",
    });
    expect(ledger.finishRun("contextResources", "run-2", false)).toEqual({
      outcome: "ambiguous",
    });

    // 3) Post-compaction steer supersedes compacted offers and promotes on
    // success (or reports ambiguous if the post-compaction steer is uncertain).
    ledger.decide("userMemory", "run-3", "m-3", () => ({
      text: "mem-pre",
      sha256: "sha-pre",
    }));
    ledger.markCompacted();
    const recomputeSameId = vi.fn(() => ({
      text: "mem-post",
      sha256: "sha-post",
    }));
    expect(
      ledger.decide("userMemory", "run-3", "m-steer", recomputeSameId),
    ).toBe("mem-post");
    expect(ledger.offered("userMemory", "run-3")).toBe("sha-post");
    expect(ledger.finishRun("userMemory", "run-3", true)).toEqual({
      outcome: "promoted",
      sha256: "sha-post",
    });

    ledger.decide("contextResources", "run-3b", "m-3b", () => ({
      text: "res-pre",
      sha256: "sha-rpre",
    }));
    ledger.markCompacted();
    ledger.decide("contextResources", "run-3b", "m-3b-steer", () => ({
      text: "res-post",
      sha256: "sha-rpost",
    }));
    ledger.markRunInputsUncertain("run-3b", ["m-3b-steer"]);
    expect(ledger.isOfferedUncertain("contextResources", "run-3b")).toBe(true);
    expect(ledger.finishRun("contextResources", "run-3b", true)).toEqual({
      outcome: "ambiguous",
    });

    // 4) Discarding compacted inputs (e.g. definitely_not_started) removes them
    // cleanly so terminal failure reports none instead of ambiguous.
    ledger.decide("userMemory", "run-4", "m-4", () => ({
      text: "mem-discarded",
      sha256: "sha-discarded",
    }));
    ledger.markCompacted();
    ledger.discardRunInputs("run-4", ["m-4"]);
    expect(ledger.finishRun("userMemory", "run-4", false)).toEqual({
      outcome: "none",
    });
  });

  it("marks active offers uncertain across markUncertain() and reports active buckets via hasRun()", () => {
    const ledger = createPromptDeliveryOfferLedger();

    expect(ledger.hasRun("run-1")).toBe(false);
    expect(ledger.hasAnyOffer("userMemory")).toBe(false);
    expect(ledger.hasAnyOffer("contextResources")).toBe(false);
    expect(ledger.hasOtherRun("run-1")).toBe(false);
    const computeMem = vi.fn(() => ({ text: "mem-v1", sha256: "sha-m1" }));
    expect(ledger.decide("userMemory", "run-1", "m-1", computeMem)).toBe(
      "mem-v1",
    );
    expect(ledger.hasAnyOffer("userMemory")).toBe(true);
    expect(ledger.hasAnyOffer("contextResources")).toBe(false);
    expect(ledger.hasOtherRun("run-1")).toBe(false);
    expect(ledger.hasOtherRun("run-queued")).toBe(true);
    expect(
      ledger.decide("contextResources", "run-1", "m-1", () => ({
        text: "res-v1",
        sha256: "sha-r1",
      })),
    ).toBe("res-v1");
    expect(ledger.hasAnyOffer("contextResources")).toBe(true);
    expect(ledger.hasRun("run-1")).toBe(true);
    expect(ledger.hasRun("run-other")).toBe(false);

    // markUncertain() hides offered hashes, reports uncertain=true, clears
    // cached decisions, and turns finishRun(..., true) into ambiguous.
    ledger.markUncertain();
    expect(ledger.offered("userMemory", "run-1")).toBeUndefined();
    expect(ledger.offered("contextResources", "run-1")).toBeUndefined();
    expect(ledger.isOfferedUncertain("userMemory", "run-1")).toBe(true);
    expect(ledger.isOfferedUncertain("contextResources", "run-1")).toBe(true);
    expect(ledger.finishRun("userMemory", "run-1", true)).toEqual({
      outcome: "ambiguous",
    });
    // Bucket stays present until all channels drain.
    expect(ledger.hasRun("run-1")).toBe(true);
    expect(ledger.finishRun("contextResources", "run-1", true)).toEqual({
      outcome: "ambiguous",
    });
    expect(ledger.hasRun("run-1")).toBe(false);

    // A fresh post-compaction steer supersedes uncertain offers and promotes.
    ledger.decide("userMemory", "run-2", "m-2", () => ({
      text: "mem-pre",
      sha256: "sha-pre",
    }));
    ledger.markUncertain();
    const recomputeSameId = vi.fn(() => ({
      text: "mem-post",
      sha256: "sha-post",
    }));
    expect(ledger.decide("userMemory", "run-2", "m-2", recomputeSameId)).toBe(
      "mem-post",
    );
    expect(recomputeSameId).toHaveBeenCalledTimes(1);
    expect(ledger.offered("userMemory", "run-2")).toBe("sha-post");
    expect(ledger.isOfferedUncertain("userMemory", "run-2")).toBe(false);
    expect(ledger.finishRun("userMemory", "run-2", true)).toEqual({
      outcome: "promoted",
      sha256: "sha-post",
    });
    expect(ledger.hasRun("run-2")).toBe(false);

    // Discarding all inputs clears hasRun().
    ledger.decide("userMemory", "run-3", "m-3", () => ({
      text: "mem-discard",
      sha256: "sha-d",
    }));
    expect(ledger.hasRun("run-3")).toBe(true);
    ledger.discardRunInputs("run-3", ["m-3"]);
    expect(ledger.hasRun("run-3")).toBe(false);
  });
});

describe("PromptDeliveryPersistenceStore", () => {
  it("coalesces synchronous schedule calls, fences generation resets, and persists same-tick reschedules", async () => {
    let snapshot: ContextPromptDeliveryState | undefined = {
      userMemorySha256: "sha-1",
    };
    let version = 1;
    let releaseFirst!: () => void;
    const persistedCalls: Array<ContextPromptDeliveryState | undefined> = [];
    const persistState = vi.fn<
      NonNullable<PromptDeliveryPersistenceStoreOptions["persistState"]>
    >(async (_ref, state) => {
      persistedCalls.push(state);
      if (persistedCalls.length === 1) {
        await new Promise<void>((resolve) => {
          releaseFirst = resolve;
        });
      }
    });
    const onPersisted =
      vi.fn<
        NonNullable<PromptDeliveryPersistenceStoreOptions["onPersisted"]>
      >();
    const trackBackground = vi.fn();

    const store = createPromptDeliveryPersistenceStore({
      ref: metaRef,
      readSnapshot: () => ({ state: snapshot, version }),
      persistState,
      onPersisted,
    });
    store.attachTrackBackground(trackBackground);
    store.attachTrackBackground(vi.fn());

    // Two synchronous schedules coalesce into one write with the latest snapshot.
    store.schedule();
    snapshot = { userMemorySha256: "sha-1", contextResourcesSha256: "res-1" };
    version = 2;
    store.schedule();
    expect(store.hasPendingWork()).toBe(true);

    await vi.waitFor(() => expect(persistState).toHaveBeenCalledTimes(1));
    expect(trackBackground).toHaveBeenCalledTimes(1);
    expect(persistedCalls[0]).toEqual({
      userMemorySha256: "sha-1",
      contextResourcesSha256: "res-1",
    });

    // Reset generation while write 1 is in flight, then schedule a new write
    // immediately before microtasks drain.
    store.resetGeneration();
    expect(store.hasPendingWork()).toBe(false);
    snapshot = { userMemorySha256: "sha-2" };
    version = 3;
    store.schedule();
    // Stale microtask from an earlier resetGeneration must not cancel the new schedule.
    store.resetGeneration();
    store.schedule();

    releaseFirst();
    await store.flush();

    expect(persistState).toHaveBeenCalledTimes(2);
    expect(onPersisted).toHaveBeenCalledTimes(1);
    expect(onPersisted).toHaveBeenCalledWith(
      metaRef,
      { userMemorySha256: "sha-2" },
      3,
    );
    expect(store.hasPendingWork()).toBe(false);
  });

  it("retries 409 conflicts only on revision advance and preserves non-zero revision across transient retries", async () => {
    let revision = "3";
    let snapshot: ContextPromptDeliveryState | undefined = {
      userMemorySha256: "sha-conflict",
    };
    let version = 1;
    let mode: "conflict" | "transient" | "non_retryable" | "ok" = "conflict";
    const persistState = vi.fn<
      NonNullable<PromptDeliveryPersistenceStoreOptions["persistState"]>
    >(async () => {
      if (mode === "conflict") {
        throw new TeamHubRuntimeStateError(
          409,
          "conflict",
          "AGENT_RUNTIME_CONFLICT",
          false,
        );
      }
      if (mode === "transient") {
        throw new TeamHubRuntimeStateError(503, "unavailable", undefined, true);
      }
      if (mode === "non_retryable") {
        throw new TeamHubRuntimeStateError(404, "missing", "NOT_FOUND", false);
      }
    });

    const store = createPromptDeliveryPersistenceStore({
      ref: metaRef,
      readSnapshot: () => ({ state: snapshot, version }),
      readSessionRevision: () => revision,
      persistState,
      logger: silentLogger(),
    });

    store.schedule();
    await store.flush();
    expect(persistState).toHaveBeenCalledTimes(1);
    expect(persistState).toHaveBeenLastCalledWith(metaRef, snapshot, "3");

    // Unchanged revision or cleared "0" must not retry a 409 conflict.
    revision = "0";
    await store.flush();
    expect(persistState).toHaveBeenCalledTimes(1);

    // Strictly higher revision retries once and succeeds.
    revision = "4";
    mode = "ok";
    await store.flush();
    expect(persistState).toHaveBeenCalledTimes(2);
    expect(persistState).toHaveBeenLastCalledWith(metaRef, snapshot, "4");

    // Transient 503 captures revision "4"; if revision later becomes "0",
    // flush retry still sends "4" so TeamHub rejects pre-clear resurrection.
    snapshot = { userMemorySha256: "sha-transient" };
    version = 2;
    mode = "transient";
    store.schedule();
    await vi.waitFor(() => expect(persistState).toHaveBeenCalledTimes(3));
    revision = "0";
    mode = "ok";
    await store.flush();
    expect(persistState).toHaveBeenCalledTimes(4);
    expect(persistState).toHaveBeenLastCalledWith(metaRef, snapshot, "4");

    // Domain 404 NOT_FOUND (non-retryable) drops dirtyPersist without disabling
    // future writes on the Context.
    snapshot = { userMemorySha256: "sha-not-found" };
    version = 3;
    mode = "non_retryable";
    store.schedule();
    await vi.waitFor(() => expect(persistState).toHaveBeenCalledTimes(5));
    await store.flush();
    expect(persistState).toHaveBeenCalledTimes(5);
    expect(store.hasPendingWork()).toBe(false);

    snapshot = { userMemorySha256: "sha-after-not-found" };
    version = 4;
    mode = "ok";
    store.schedule();
    await store.flush();
    expect(persistState).toHaveBeenCalledTimes(6);
  });

  it("confirmState fences and drains in-flight writes, throws on 503/409, and resolves on unsupported 404/405/501", async () => {
    let releaseFirst!: () => void;
    let mode: "block_then_ok" | "503" | "409" | "405" | "ok" = "block_then_ok";
    const calls: Array<ContextPromptDeliveryState | undefined> = [];
    const persistState = vi.fn<
      NonNullable<PromptDeliveryPersistenceStoreOptions["persistState"]>
    >(async (_ref, state) => {
      calls.push(state);
      if (mode === "block_then_ok" && calls.length === 1) {
        await new Promise<void>((resolve) => {
          releaseFirst = resolve;
        });
        return;
      }
      if (mode === "503") {
        throw new TeamHubRuntimeStateError(503, "unavailable", undefined, true);
      }
      if (mode === "409") {
        throw new TeamHubRuntimeStateError(
          409,
          "conflict",
          "AGENT_RUNTIME_CONFLICT",
          false,
        );
      }
      if (mode === "405") {
        throw new TeamHubRuntimeStateError(405, "Method Not Allowed");
      }
    });
    const onPersisted =
      vi.fn<
        NonNullable<PromptDeliveryPersistenceStoreOptions["onPersisted"]>
      >();
    const store = createPromptDeliveryPersistenceStore({
      ref: metaRef,
      readSnapshot: () => ({
        state: { userMemorySha256: "sha-1" },
        version: 1,
      }),
      persistState,
      onPersisted,
      logger: silentLogger(),
    });

    // Start an in-flight write with no newer schedule pending, then call
    // confirmState while it is running. Because W1 succeeded at the current
    // version during drain before confirmState hit 503, onPersisted fires for
    // W1 (version 1) and NOT for the failed resendState (version 2).
    store.schedule();
    await vi.waitFor(() => expect(calls).toHaveLength(1));
    mode = "503";
    const resendState: ContextPromptDeliveryState = {
      userMemoryResendRequired: true,
    };
    const failingConfirm = store.confirmState(resendState, 2);
    releaseFirst();
    await expect(failingConfirm).rejects.toThrow("unavailable");
    expect(onPersisted).toHaveBeenCalledTimes(1);
    expect(onPersisted).toHaveBeenCalledWith(
      metaRef,
      { userMemorySha256: "sha-1" },
      1,
    );
    expect(calls).toEqual([{ userMemorySha256: "sha-1" }, resendState]);

    // When a newer schedule IS pending during drain, the superseded in-flight
    // write must NOT invoke onPersisted.
    onPersisted.mockClear();
    let releaseSuperseded!: () => void;
    const supersededCalls: Array<ContextPromptDeliveryState | undefined> = [];
    const supersededOnPersisted =
      vi.fn<
        NonNullable<PromptDeliveryPersistenceStoreOptions["onPersisted"]>
      >();
    let supersededSnapshot: ContextPromptDeliveryState = {
      userMemorySha256: "sha-stale",
    };
    let supersededVersion = 1;
    const supersededStore = createPromptDeliveryPersistenceStore({
      ref: metaRef,
      readSnapshot: () => ({
        state: supersededSnapshot,
        version: supersededVersion,
      }),
      persistState: async (_ref, state) => {
        supersededCalls.push(state);
        if (supersededCalls.length === 1) {
          await new Promise<void>((resolve) => {
            releaseSuperseded = resolve;
          });
          return;
        }
        throw new TeamHubRuntimeStateError(503, "unavailable", undefined, true);
      },
      onPersisted: supersededOnPersisted,
      logger: silentLogger(),
    });
    supersededStore.schedule();
    await vi.waitFor(() => expect(supersededCalls).toHaveLength(1));
    supersededSnapshot = { userMemoryResendRequired: true };
    supersededVersion = 2;
    supersededStore.schedule();
    const supersededConfirm = supersededStore.confirmState(resendState, 2);
    releaseSuperseded();
    await expect(supersededConfirm).rejects.toThrow("unavailable");
    expect(supersededOnPersisted).not.toHaveBeenCalled();

    // 409 conflict also throws so compaction aborts.
    mode = "409";
    await expect(store.confirmState(resendState, 2)).rejects.toThrow(
      "conflict",
    );

    // Clean success invokes onPersisted(ref, resendState, version) and clears pending work.
    mode = "ok";
    await expect(store.confirmState(resendState, 2)).resolves.toBeUndefined();
    expect(onPersisted).toHaveBeenLastCalledWith(metaRef, resendState, 2);
    expect(store.hasPendingWork()).toBe(false);

    // Older TeamHub 405 resolves cleanly and disables further writes.
    mode = "405";
    await expect(store.confirmState(resendState, 3)).resolves.toBeUndefined();
    const callsAfterUnsupported = calls.length;
    await expect(store.confirmState(resendState, 4)).resolves.toBeUndefined();
    expect(calls).toHaveLength(callsAfterUnsupported);
  });

  it("clears pending work on 405 unsupported and 404 NOT_FOUND while retaining pending work on 503 and 409 AGENT_RUNTIME_CONFLICT", async () => {
    let releaseBlocked!: () => void;
    let mode: "block_405" | "404_not_found" | "409" | "503" = "503";
    let snapshot: ContextPromptDeliveryState | undefined = {
      userMemorySha256: "sha-1",
    };
    let version = 1;
    const persistState = vi.fn<
      NonNullable<PromptDeliveryPersistenceStoreOptions["persistState"]>
    >(async () => {
      if (mode === "503") {
        throw new TeamHubRuntimeStateError(503, "unavailable", undefined, true);
      }
      if (mode === "409") {
        throw new TeamHubRuntimeStateError(
          409,
          "conflict",
          "AGENT_RUNTIME_CONFLICT",
          false,
        );
      }
      if (mode === "404_not_found") {
        throw new TeamHubRuntimeStateError(404, "missing", "NOT_FOUND", false);
      }
      if (mode === "block_405") {
        await new Promise<void>((resolve) => {
          releaseBlocked = resolve;
        });
        throw new TeamHubRuntimeStateError(405, "Method Not Allowed");
      }
    });

    const store = createPromptDeliveryPersistenceStore({
      ref: metaRef,
      readSnapshot: () => ({ state: snapshot, version }),
      persistState,
      logger: silentLogger(),
    });

    // 503 and 409 retain pending work for retry.
    store.schedule();
    await vi.waitFor(() => expect(persistState).toHaveBeenCalledTimes(1));
    expect(store.hasPendingWork()).toBe(true);

    mode = "409";
    await expect(
      store.confirmState({ userMemoryResendRequired: true }, 1),
    ).rejects.toThrow("conflict");
    expect(store.hasPendingWork()).toBe(true);

    // 404 NOT_FOUND in confirmState aborts compaction and clears pending work
    // without disabling the store for future Contexts.
    mode = "404_not_found";
    await expect(
      store.confirmState({ userMemoryResendRequired: true }, 2),
    ).rejects.toThrow("missing");
    expect(store.hasPendingWork()).toBe(false);
    expect(store.isUnsupported()).toBe(false);

    // 405 unsupported arriving while a newer version (version 4) is queued
    // marks the store unsupported and clears pending work cleanly.
    mode = "block_405";
    version = 3;
    snapshot = { userMemorySha256: "sha-3" };
    const callsBefore405 = persistState.mock.calls.length;
    store.schedule();
    await vi.waitFor(() =>
      expect(persistState).toHaveBeenCalledTimes(callsBefore405 + 1),
    );
    version = 4;
    snapshot = { userMemorySha256: "sha-4" };
    store.schedule();
    releaseBlocked();
    await store.flush();
    expect(store.isUnsupported()).toBe(true);
    expect(store.hasPendingWork()).toBe(false);
  });

  it("retries 409 AGENT_RUNTIME_CONFLICT immediately via microtask when session_revision already advanced before 409 returns, and on flush once revision advances later", async () => {
    // Case A: revision already advanced to "6" while the rev-"5" write was in
    // flight and before the 409 response arrived.
    const trackerA = createSessionRevisionTracker();
    const ownerA = trackerA.bindOwner(metaRef);
    ownerA.update("5");
    let releaseFirstA!: () => void;
    const callsA: Array<{
      readonly state: ContextPromptDeliveryState | undefined;
      readonly revision: string | undefined;
    }> = [];
    const onPersistedA =
      vi.fn<
        NonNullable<PromptDeliveryPersistenceStoreOptions["onPersisted"]>
      >();
    const persistStateA = vi.fn<
      NonNullable<PromptDeliveryPersistenceStoreOptions["persistState"]>
    >(async (_ref, state, expectedSessionRevision) => {
      callsA.push({ state, revision: expectedSessionRevision });
      if (callsA.length === 1) {
        await new Promise<void>((resolve) => {
          releaseFirstA = resolve;
        });
        throw new TeamHubRuntimeStateError(
          409,
          "stale session revision",
          "AGENT_RUNTIME_CONFLICT",
          false,
        );
      }
    });

    const storeA = createPromptDeliveryPersistenceStore({
      ref: metaRef,
      readSnapshot: () => ({ state: undefined, version: 1 }),
      readSessionRevision: (ref) => trackerA.read(ref),
      persistState: persistStateA,
      onPersisted: onPersistedA,
      logger: silentLogger(),
    });

    storeA.schedule();
    await vi.waitFor(() => expect(callsA).toHaveLength(1));
    expect(callsA[0]).toEqual({ state: undefined, revision: "5" });

    // finishLocalRun advances session_revision to "6" BEFORE 409 returns.
    ownerA.update("6");
    releaseFirstA();

    // Without calling flush(), store automatically retries at "6" via microtask.
    await vi.waitFor(() => expect(callsA).toHaveLength(2));
    expect(callsA[1]).toEqual({ state: undefined, revision: "6" });
    await vi.waitFor(() => expect(onPersistedA).toHaveBeenCalledTimes(1));
    expect(onPersistedA).toHaveBeenCalledWith(metaRef, undefined, 1);
    expect(storeA.hasPendingWork()).toBe(false);

    // Case B: 409 arrives while revision is still "5" (must NOT spin-retry or
    // retry on reset "0"), then flush() retries once revision advances to "6".
    const trackerB = createSessionRevisionTracker();
    const ownerB = trackerB.bindOwner(metaRef);
    ownerB.update("5");
    const callsB: Array<string | undefined> = [];
    let failWith409 = true;
    const onPersistedB =
      vi.fn<
        NonNullable<PromptDeliveryPersistenceStoreOptions["onPersisted"]>
      >();
    const persistStateB = vi.fn<
      NonNullable<PromptDeliveryPersistenceStoreOptions["persistState"]>
    >(async (_ref, _state, expectedSessionRevision) => {
      callsB.push(expectedSessionRevision);
      if (failWith409) {
        throw new TeamHubRuntimeStateError(
          409,
          "stale session revision",
          "AGENT_RUNTIME_CONFLICT",
          false,
        );
      }
    });

    const storeB = createPromptDeliveryPersistenceStore({
      ref: metaRef,
      readSnapshot: () => ({
        state: { userMemorySha256: "sha-v2" },
        version: 2,
      }),
      readSessionRevision: (ref) => trackerB.read(ref),
      persistState: persistStateB,
      onPersisted: onPersistedB,
      logger: silentLogger(),
    });

    storeB.schedule();
    await vi.waitFor(() => expect(callsB).toEqual(["5"]));
    await new Promise((resolve) => setTimeout(resolve, 10));
    expect(callsB).toEqual(["5"]);

    ownerB.update("0");
    await storeB.flush();
    expect(callsB).toEqual(["5"]);

    failWith409 = false;
    ownerB.update("6");
    await storeB.flush();
    expect(callsB).toEqual(["5", "6"]);
    expect(onPersistedB).toHaveBeenCalledTimes(1);
    expect(onPersistedB).toHaveBeenCalledWith(
      metaRef,
      { userMemorySha256: "sha-v2" },
      2,
    );
    expect(storeB.hasPendingWork()).toBe(false);
  });
});

function agentRunWithEvents(events: readonly RunEvent[]): AgentRun {
  return {
    events: (async function* (): AsyncIterable<RunEvent> {
      for (const event of events) {
        yield event;
      }
    })(),
    wait: async (): Promise<RunResult> => ({ finalResponse: "done" }),
    cancel: () => undefined,
  };
}

function completedAgentRun(): AgentRun {
  return agentRunWithEvents([
    { type: "run.started" },
    { type: "run.completed" },
  ]);
}

function controllableAgentRun(
  onReady: (complete: () => void) => void,
): AgentRun {
  let resolveDone!: () => void;
  const done = new Promise<void>((resolve) => {
    resolveDone = resolve;
  });
  onReady(resolveDone);
  return {
    events: (async function* (): AsyncIterable<RunEvent> {
      yield { type: "run.started" };
      await done;
      yield { type: "run.completed" };
    })(),
    wait: async (): Promise<RunResult> => {
      await done;
      return { finalResponse: "done" };
    },
    cancel: () => resolveDone(),
  };
}
