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
        });
        const composed = features.composeContext({
          context,
          host: hostPorts(),
        });
        await composed.bindSources({ bootstrap: "new" });
        return composed;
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

      const turn0 = composed1.prepareInput({
        ...makeTestMessage("Check my inbox"),
        messageId: "m-1",
      }).rawMessage;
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
      expect(
        composedUnchanged.prepareInput({
          ...makeTestMessage("Still here"),
          messageId: "m-unchanged",
        }).rawMessage,
      ).toBe("Still here");
      composedUnchanged.onRunTerminal({
        runId: "run-unchanged",
        terminal: { type: "succeeded" },
      });
      await composedUnchanged.flush();
      expect(persistCalls).toHaveLength(1);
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

      const turn1 = composed2.prepareInput({
        ...makeTestMessage("Summarize Slack"),
        messageId: "m-2",
      }).rawMessage;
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
      expect(persistCalls).toHaveLength(2);
      expect(
        (await inMemory.client.getContext(metaKey)).prompt_delivery_state
          ?.user_memory_sha256,
      ).toBe(computeUserMemorySha256(v2Memory, "full"));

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
    });

    // Retry with the exact same messageId (requeueLocalRun) delivers authoritative updates
    // AND re-arms offered; canceling while already resend_required issues no duplicate write.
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
    expect(persistState).toHaveBeenCalledTimes(1);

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
    expect(persistState).toHaveBeenCalledTimes(2);
    expect(persistState.mock.calls[1]![1]).toEqual({
      userMemorySha256: expect.stringMatching(/^[0-9a-f]{64}$/u),
      contextResourcesSha256: expect.stringMatching(/^[0-9a-f]{64}$/u),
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

  it("resets both held and offered watermarks on maintenance compaction, in-run compaction, and session clear", async () => {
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
    // BEFORE onRunTerminal -> offered MUST be cleared so onRunTerminal(succeeded)
    // does NOT mark them held post-compaction!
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
    expect(persistState).not.toHaveBeenCalled();

    // Run 2 Turn 0 must re-inject fresh <user-memory> and <context-resources>.
    const run2Input = composed.prepareInput({
      ...makeTestMessage("After mid-run compact"),
      messageId: "m-2",
    }).rawMessage;
    expect(run2Input).toContain('<user-memory version="1">');
    expect(run2Input).toContain("<context-resources>");
    composed.onRunTerminal({
      runId: "run-2",
      terminal: { type: "succeeded" },
    });
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(1);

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

    // Path B2: In-run compaction succeeds while watermarks are held -> clears & persists NULL.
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
    expect(persistState).toHaveBeenCalledTimes(2);
    expect(persistState.mock.calls[1]![1]).toBeUndefined();

    const afterInRunCompact = composed.prepareInput({
      ...makeTestMessage("Reinject after in-run compact"),
      messageId: "m-3",
    }).rawMessage;
    expect(afterInRunCompact).toContain('<user-memory version="1">');
    expect(afterInRunCompact).toContain("<context-resources>");
    composed.onRunTerminal({
      runId: "run-3",
      terminal: { type: "succeeded" },
    });
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(3);

    // Path A: Idle maintenance compaction completes -> clears & persists NULL.
    composed.onMaintenance({
      phase: "finished",
      trigger: { kind: "idle_suspend" },
      action: { kind: "compact", reason: "since_last_compaction" },
      outcome: { status: "completed" },
    });
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(4);
    expect(persistState.mock.calls[3]![1]).toBeUndefined();

    const afterMaintCompact = composed.prepareInput({
      ...makeTestMessage("Reinject after maint compact"),
      messageId: "m-4",
    }).rawMessage;
    expect(afterMaintCompact).toContain('<user-memory version="1">');
    expect(afterMaintCompact).toContain("<context-resources>");
    composed.onRunTerminal({
      runId: "run-4",
      terminal: { type: "succeeded" },
    });
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(5);

    // Session clear resets in-memory watermarks WITHOUT issuing another TeamHub write.
    composed.onSessionCleared();
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(5);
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
    expect(persistedPreempt).toHaveLength(1);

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

    // Run 2 triggers pre-start compaction -> finishes before run.started -> resets watermarks.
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
    expect(persistedSnapshots.at(-1)).toBeUndefined();

    // Run 3 re-delivers full <user-memory> and <context-resources>.
    const run3Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 3"), messageId: "m-3" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run3Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(startedInputs[2]).toContain('<user-memory version="1">');
    expect(startedInputs[2]).toContain("<context-resources>");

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
    expect(persistedSnapshots).toHaveLength(2);
    expect(persistedSnapshots[1]).toBeUndefined();

    // Run 3 re-delivers full <user-memory> and <context-resources>.
    const run3Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 3"), messageId: "m-3" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run3Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(startedInputs[2]).toContain('<user-memory version="1">');
    expect(startedInputs[2]).toContain("<context-resources>");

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
    expect(persistedSnapshots.at(-1)).toBeUndefined();

    const run3Id = state.enqueueTrustedTurn([
      { ...makeTestMessage("Turn 3"), messageId: "m-3" },
    ]);
    runLoop.notifyWorkAvailable();
    await vi.waitFor(() =>
      expect(state.getLocalRun(run3Id)?.status).toBe("succeeded"),
    );
    await composed.flush();
    expect(startedInputs[2]).toContain('<user-memory version="1">');
    expect(startedInputs[2]).toContain("<context-resources>");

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
    // Failed pre-start compaction must not clear held watermarks or persist NULL.
    expect(persistedSnapshots).toHaveLength(1);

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

    // Start empty: nothing delivered.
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
    expect(
      (await contextStore.get(metaRef))?.promptDeliveryState,
    ).toBeUndefined();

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
      { userMemorySha256: shaMemA, contextResourcesSha256: shaResGmail },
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

    // Must NOT persist resend_required; A & Gmail remain cleanly confirmed!
    expect(persistedSnapshots).toHaveLength(1);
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
    expect(persistedSnapshots).toHaveLength(1);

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

    expect(persistedSnapshots).toHaveLength(2);
    expect(persistedSnapshots[1]).toEqual({
      userMemoryResendRequired: true,
      contextResourcesSha256: shaResGmail,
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

  it("aborts idle maintenance compaction on 503 pre-compact failure, preserves resend_required on skipped/failed compaction, and clears to NULL only on completion", async () => {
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

    // 3) When compactSession succeeds, onMaintenance(completed) clears TeamHub to NULL!
    compactMode = "compacted";
    callOrder.length = 0;
    maintenanceEvents.length = 0;
    await executor.runMaintenance({ kind: "timer", name: "compact-now" });
    await boundComposed.flush();
    expect(callOrder).toEqual(["compactSession", "persist:clear"]);
    expect(
      maintenanceEvents.find((event) => event.phase === "finished"),
    ).toMatchObject({
      phase: "finished",
      outcome: { status: "completed" },
    });

    // Stored row in TeamHub is NULL; rebinding a brand-new coordinator/store delivers full snapshots.
    const freshStore = new TeamHubExecutionContextStore({
      client: runtimeState.client,
    });
    await freshStore.start();
    const rehydrated = await freshStore.get(metaRef);
    expect(rehydrated?.promptDeliveryState).toBeUndefined();

    const freshCoordinator = createPromptDeliveryCoordinator();
    const rehydratedComposed = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: rehydrated?.promptDeliveryState,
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
    expect(afterRebind).toContain('<user-memory version="3">');
    expect(afterRebind).toContain("<context-resources>");

    await rehydratedComposed.release();
    await executor.stop();
    await contextStore.close();
    await freshStore.close();
  });

  it("retains unpersisted in-run compaction and ambiguous-failure invalidations across 503, flush, release, and rebind", async () => {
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

    let failWith503 = false;
    const persistState = vi.fn<
      NonNullable<PromptDeliveryCoordinatorOptions["persistState"]>
    >(async (ref, state) => {
      if (failWith503) {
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
        ...(wireState ? { prompt_delivery_state: wireState } : {}),
      });
    });

    const coordinator = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      persistState,
      onInvalidated: (ref, state) =>
        contextStore.observePromptDeliveryState(ref, state),
      onPersisted: (ref, state) =>
        contextStore.observePromptDeliveryState(ref, state),
    });

    // Part A: In-run compaction during 503 outage survives flush + release + rebind against stale Postgres row.
    const composed1 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: contextStore.cached(metaRef)?.promptDeliveryState,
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
    await composed1.bindSources({ bootstrap: "new" });
    composed1.prepareInput(
      { ...makeTestMessage("Turn 1"), messageId: "m-1" },
      { runId: "run-1" },
    );
    composed1.onRunTerminal({
      runId: "run-1",
      terminal: { type: "succeeded" },
    });
    await composed1.flush();
    expect(
      contextStore.cached(metaRef)?.promptDeliveryState?.userMemorySha256,
    ).toBe(computeUserMemorySha256(v1Memory, "full"));

    // Outage starts; in-run compaction completes -> local cache is invalidated IMMEDIATELY before HTTP 200.
    failWith503 = true;
    composed1.onRunEvent({
      type: "activity.started",
      activityId: "compact-outage",
      kind: "recovery",
      title: "context_compaction",
    });
    composed1.onRunEvent({
      type: "activity.finished",
      activityId: "compact-outage",
      outcome: "succeeded",
    });
    expect(contextStore.cached(metaRef)?.promptDeliveryState).toBeUndefined();

    // Flush retries and fails with 503; release drops the context from TeamHubExecutionContextStore.
    await composed1.flush();
    await composed1.release();
    await contextStore.setTargetResidency(metaRef, "suspended");
    await contextStore.releaseIfIdle(metaRef);

    // Rebinding fetches the STALE Postgres row (still holding v1 hashes!).
    const staleRebound = await contextStore.claimByKey(metaKey, true, "work");
    expect(staleRebound?.promptDeliveryState?.userMemorySha256).toBe(
      computeUserMemorySha256(v1Memory, "full"),
    );

    // TeamHub recovers before rebind persists; coordinator MUST ignore stale row,
    // immediately correct local cache, retry persisting NULL, and deliver full snapshots!
    failWith503 = false;
    const composed2 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: staleRebound?.promptDeliveryState,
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
    await composed2.bindSources({ bootstrap: "restored" });
    expect(contextStore.cached(metaRef)?.promptDeliveryState).toBeUndefined();
    await composed2.flush();
    expect(
      (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
    ).toBeUndefined();

    const afterRebindCompact = composed2.prepareInput(
      { ...makeTestMessage("After outage compact"), messageId: "m-2" },
      { runId: "run-2" },
    ).rawMessage;
    expect(afterRebindCompact).toContain('<user-memory version="1">');
    expect(afterRebindCompact).toContain("<context-resources>");
    composed2.onRunTerminal({
      runId: "run-2",
      terminal: { type: "succeeded" },
    });
    await composed2.flush();

    // Part B: Ambiguous failure during 503 outage survives flush + release + rebind against stale Postgres row.
    failWith503 = true;
    memories.record("agent-1", v2Memory);
    contextResources.record("agent-1", slackSnapshot);
    composed2.prepareInput(
      { ...makeTestMessage("Fail B under 503"), messageId: "m-3" },
      { runId: "run-3" },
    );
    composed2.onRunTerminal({
      runId: "run-3",
      terminal: { type: "failed", error: "provider" },
    });
    // Local cache immediately reflects resend_required before HTTP 200.
    expect(contextStore.cached(metaRef)?.promptDeliveryState).toEqual({
      userMemoryResendRequired: true,
      contextResourcesResendRequired: true,
    });
    await composed2.flush();
    await composed2.release();
    await contextStore.setTargetResidency(metaRef, "suspended");
    await contextStore.releaseIfIdle(metaRef);

    // Rebinding fetches the STALE Postgres row (still holding v1 / gmail hashes!).
    const staleAfterAmbiguous = await contextStore.claimByKey(
      metaKey,
      true,
      "work",
    );
    expect(staleAfterAmbiguous?.promptDeliveryState?.userMemorySha256).toBe(
      computeUserMemorySha256(v1Memory, "full"),
    );

    failWith503 = false;
    const composed3 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: staleAfterAmbiguous?.promptDeliveryState,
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
    await composed3.bindSources({ bootstrap: "restored" });
    await composed3.flush();
    expect(
      (await runtimeState.client.getContext(metaKey)).prompt_delivery_state,
    ).toEqual({
      user_memory_resend_required: true,
      context_resources_resend_required: true,
    });

    // Reverting to v1 / gmail STILL emits authoritative updates!
    memories.record("agent-1", { version: 3, markdown: v1Memory.markdown });
    contextResources.record("agent-1", gmailSnapshot);
    const recoveredInput = composed3.prepareInput(
      { ...makeTestMessage("Revert after outage"), messageId: "m-4" },
      { runId: "run-4" },
    ).rawMessage;
    expect(recoveredInput).toContain('<user-memory-update version="3">');
    expect(recoveredInput).toContain("<context-resources-update>");
    expect(recoveredInput).toContain("gmail");

    await composed3.release();
    await contextStore.close();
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
      { userMemorySha256: shaMemA, contextResourcesSha256: shaResGmail },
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

    // Run 2 was requeued (not terminal), yet userMemory persisted resend_required: true.
    expect(state.getLocalRun(run2Id)?.status).toBe("queued");
    expect(persistedSnapshots).toHaveLength(2);
    expect(persistedSnapshots[1]).toEqual({
      userMemoryResendRequired: true,
      contextResourcesSha256: shaResGmail,
    });

    // Post-restart process hydrates from persisted state; reverting memory to A forces resend!
    memories.record("agent-1", { version: 3, markdown: v1Memory.markdown });
    const restartedCoordinator = createPromptDeliveryCoordinator();
    const restartedComposed = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: persistedSnapshots[1],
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
    expect(resumedInput).not.toContain("<context-resources");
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
    expect(persistedPre).toHaveLength(1);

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
    expect(persistedPre).toHaveLength(1);

    await composedPre.release();
  });

  it("preserves expectedSessionRevision fence on pendingInvalidations rebind retry and drops obsolete invalidations on cleared sessions", async () => {
    const memories = createUserMemoryTracker();
    memories.record("agent-1", v1Memory);

    // Part A: Teardown clears sessionRevisions (readSessionRevision -> undefined),
    // yet rebind retry still fences persistState with captured revision "5".
    let currentRevision: string | undefined = "5";
    let failWith503 = false;
    const persistCalls: Array<{
      readonly state: ContextPromptDeliveryState | undefined;
      readonly expectedSessionRevision: string | undefined;
    }> = [];
    const onInvalidated =
      vi.fn<NonNullable<PromptDeliveryCoordinatorOptions["onInvalidated"]>>();

    const coordinator = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      readSessionRevision: () => currentRevision,
      persistState: async (_ref, stateSnapshot, expectedSessionRevision) => {
        persistCalls.push({ state: stateSnapshot, expectedSessionRevision });
        if (failWith503) {
          throw new TeamHubRuntimeStateError(
            503,
            "Service Unavailable",
            undefined,
            true,
          );
        }
      },
      onInvalidated,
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
    composed1.prepareInput(
      { ...makeTestMessage("Turn 1"), messageId: "m-1" },
      { runId: "run-1" },
    );
    composed1.onRunTerminal({
      runId: "run-1",
      terminal: { type: "succeeded" },
    });
    await composed1.flush();
    expect(persistCalls).toHaveLength(1);
    expect(persistCalls[0]!.expectedSessionRevision).toBe("5");

    // Outage begins; ambiguous failure records pendingInvalidation with expectedSessionRevision "5".
    failWith503 = true;
    memories.record("agent-1", v2Memory);
    composed1.prepareInput(
      { ...makeTestMessage("Turn 2"), messageId: "m-2" },
      { runId: "run-2" },
    );
    composed1.onRunTerminal({
      runId: "run-2",
      terminal: { type: "failed", error: "provider" },
    });
    await composed1.flush();
    await composed1.release();

    // Context teardown releases revision tracker before rebind activates the session.
    currentRevision = undefined;
    failWith503 = false;
    const callsBeforeRebind = persistCalls.length;
    const composed2 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: {
          userMemorySha256: computeUserMemorySha256(v1Memory, "full"),
        },
      }).context,
      features: [
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await composed2.bindSources({ bootstrap: "restored" });
    await composed2.flush();

    expect(persistCalls).toHaveLength(callsBeforeRebind + 1);
    expect(persistCalls[persistCalls.length - 1]).toEqual({
      state: { userMemoryResendRequired: true },
      expectedSessionRevision: "5",
    });
    await composed2.release();

    // Part B: Session cleared externally while unbound (readSessionRevision -> "0")
    // drops the obsolete pendingInvalidation from revision "5".
    let revB: string | undefined = "5";
    let failB = false;
    const persistCallsB: Array<{
      readonly state: ContextPromptDeliveryState | undefined;
      readonly expectedSessionRevision: string | undefined;
    }> = [];
    const onInvalidatedB =
      vi.fn<NonNullable<PromptDeliveryCoordinatorOptions["onInvalidated"]>>();

    const coordinatorB = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      readSessionRevision: () => revB,
      persistState: async (_ref, stateSnapshot, expectedSessionRevision) => {
        persistCallsB.push({ state: stateSnapshot, expectedSessionRevision });
        if (failB) {
          throw new TeamHubRuntimeStateError(
            503,
            "Service Unavailable",
            undefined,
            true,
          );
        }
      },
      onInvalidated: onInvalidatedB,
    });
    const memoriesB = createUserMemoryTracker();
    memoriesB.record("agent-1", v1Memory);

    const slotB1 = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createUserMemoryUpdateFeature({
          memories: memoriesB,
          promptDelivery: coordinatorB,
        }),
      ],
    });
    await slotB1.bindSources({ bootstrap: "new" });
    slotB1.prepareInput(
      { ...makeTestMessage("Seed"), messageId: "b-1" },
      { runId: "b-run-1" },
    );
    slotB1.onRunTerminal({
      runId: "b-run-1",
      terminal: { type: "succeeded" },
    });
    await slotB1.flush();

    // Ambiguous failure under 503 captures pendingInvalidation at revision "5".
    failB = true;
    memoriesB.record("agent-1", v2Memory);
    slotB1.prepareInput(
      { ...makeTestMessage("Fail B"), messageId: "b-2" },
      { runId: "b-run-2" },
    );
    slotB1.onRunTerminal({
      runId: "b-run-2",
      terminal: { type: "failed", error: "provider" },
    });
    await slotB1.flush();
    await slotB1.release();

    // External session clear resets revision to "0" and clears stored prompt_delivery_state.
    revB = "0";
    failB = false;
    onInvalidatedB.mockClear();
    const callsBeforeClearedRebind = persistCallsB.length;

    const slotB2 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: undefined,
      }).context,
      features: [
        createUserMemoryUpdateFeature({
          memories: memoriesB,
          promptDelivery: coordinatorB,
        }),
      ],
    });
    await slotB2.bindSources({ bootstrap: "restored" });
    await slotB2.flush();

    // Obsolete invalidation was dropped: no stale write, no onInvalidated call, fresh initial delivery.
    expect(onInvalidatedB).not.toHaveBeenCalled();
    expect(persistCallsB).toHaveLength(callsBeforeClearedRebind);
    const freshInput = slotB2.prepareInput(
      { ...makeTestMessage("Fresh session"), messageId: "b-3" },
      { runId: "b-run-3" },
    ).rawMessage;
    expect(freshInput).toContain('<user-memory version="2">');
    expect(freshInput).not.toContain("<user-memory-update");

    await slotB2.release();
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

  it("drops obsolete pendingInvalidations via ContextExecutor.open() state-first ordering and never resurrects hashes on conservative merge", async () => {
    const gmailSnapshot = {
      connectedApps: true,
      connectedAppKeys: ["gmail"],
      connectableAppKeys: ["gmail"],
      webSearchKeyBackends: ["tavily"],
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
        session: { threadId: "t-rev5" },
        thread_id: "t-rev5",
        configuration_revision: "1",
      },
    });
    const sessionRevisions = createSessionRevisionTracker();
    let failWith503 = false;
    const persistCalls: Array<ContextPromptDeliveryState | undefined> = [];
    const onInvalidated =
      vi.fn<NonNullable<PromptDeliveryCoordinatorOptions["onInvalidated"]>>();
    const coordinator = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      readSessionRevision: (ref) => sessionRevisions.read(ref),
      persistState: async (ref, stateSnapshot, expectedSessionRevision) => {
        persistCalls.push(stateSnapshot);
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

    // Part A: Context 1 confirms H1 & R1 at session revision "1", then userMemory fails under 503 and tears down.
    const first = makeExecutor({
      ref: metaRef,
      roomKind: "direct",
      targetResidency: "active",
    });
    await first.executor.open();
    await first.executor.bindSources();
    expect(sessionRevisions.read(metaRef)).toBe("1");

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
    expect(sessionRevisions.read(metaRef)).toBeUndefined();

    // Session is cleared externally (now getSession returns available: false -> revision "0", promptDeliveryState undefined).
    await runtimeState.client.clearSession({
      context_key: metaKey,
      epoch: runtimeState.client.epoch,
      configuration_revision: "1",
    });
    failWith503 = false;
    onInvalidated.mockClear();
    const callsBeforeReopen = persistCalls.length;

    // Context 2 opens via ContextExecutor.open() -> stateFactory initializes revision "0" BEFORE
    // composeContext runs, so the obsolete revision-"1" pendingInvalidation is dropped!
    const second = makeExecutor({
      ref: metaRef,
      roomKind: "direct",
      targetResidency: "active",
      promptDeliveryState: undefined,
    });
    await second.executor.open();
    await second.executor.bindSources();
    await second.getComposed().flush();

    expect(sessionRevisions.read(metaRef)).toBe("0");
    expect(onInvalidated).not.toHaveBeenCalled();
    expect(persistCalls).toHaveLength(callsBeforeReopen);
    const freshTurn = second
      .getComposed()
      .prepareInput(
        { ...makeTestMessage("Fresh after clear"), messageId: "m-3" },
        { runId: "run-3" },
      ).rawMessage;
    expect(freshTurn).toContain('<user-memory version="2">');
    expect(freshTurn).not.toContain("<user-memory-update");
    expect(freshTurn).toContain("<context-resources>");
    expect(freshTurn).not.toContain("<context-resources-update");
    await second.executor.stop();

    // Part B: Conservative merge when readSessionRevision is unavailable (undefined):
    // userMemory invalidation on a fresh record NEVER resurrects R1 for contextResources!
    let failNoRev = false;
    const coordNoRev = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      persistState: async () => {
        if (failNoRev) {
          throw new TeamHubRuntimeStateError(
            503,
            "Service Unavailable",
            undefined,
            true,
          );
        }
      },
    });
    const memNoRev = createUserMemoryTracker();
    const resNoRev = createContextResourcesTracker();
    memNoRev.record("agent-1", v1Memory);
    resNoRev.record("agent-1", gmailSnapshot);

    const slot1 = composeContextFeatures({
      context: makeTestFeatureContext({ ref: metaRef, roomKind: "direct" })
        .context,
      features: [
        createContextInstructionsFeature({
          contextResources: resNoRev,
          promptDelivery: coordNoRev,
        }),
        createUserMemoryUpdateFeature({
          memories: memNoRev,
          promptDelivery: coordNoRev,
        }),
      ],
    });
    await slot1.bindSources({ bootstrap: "new" });
    slot1.prepareInput(
      { ...makeTestMessage("Confirm both"), messageId: "nr-1" },
      { runId: "nr-run-1" },
    );
    slot1.onRunTerminal({
      runId: "nr-run-1",
      terminal: { type: "succeeded" },
    });
    await slot1.flush();

    // Only userMemory fails ambiguously under 503.
    failNoRev = true;
    memNoRev.record("agent-1", v2Memory);
    slot1.prepareInput(
      { ...makeTestMessage("Fail mem only"), messageId: "nr-2" },
      { runId: "nr-run-2" },
    );
    slot1.onRunTerminal({
      runId: "nr-run-2",
      terminal: { type: "failed", error: "provider" },
    });
    await slot1.flush();
    await slot1.release();

    // Rebind against fresh context.promptDeliveryState = undefined (no sessionRevision available).
    failNoRev = false;
    const slot2 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: undefined,
      }).context,
      features: [
        createContextInstructionsFeature({
          contextResources: resNoRev,
          promptDelivery: coordNoRev,
        }),
        createUserMemoryUpdateFeature({
          memories: memNoRev,
          promptDelivery: coordNoRev,
        }),
      ],
    });
    await slot2.bindSources({ bootstrap: "restored" });
    const mergedTurn = slot2.prepareInput(
      { ...makeTestMessage("After merge"), messageId: "nr-3" },
      { runId: "nr-run-3" },
    ).rawMessage;
    // userMemory forces update, while contextResources stays absent (initial <context-resources>, NOT suppressed as R1!).
    expect(mergedTurn).toContain('<user-memory-update version="2">');
    expect(mergedTurn).toContain("<context-resources>");
    expect(mergedTurn).not.toContain("<context-resources-update>");

    await slot2.release();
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
    });

    await composed1.release();
  });

  it("protects unpersisted successful promotions during 503 across release/rebind (A -> succeeded B (503) -> rebind -> A) while normal promotes clear cleanly", async () => {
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

    let failWith503 = false;
    const coordinator = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      persistState: async (ref, stateSnapshot) => {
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
          ...(wireState ? { prompt_delivery_state: wireState } : {}),
        });
      },
      onInvalidated: (ref, stateSnapshot) =>
        contextStore.observePromptDeliveryState(ref, stateSnapshot),
      onPersisted: (ref, stateSnapshot) =>
        contextStore.observePromptDeliveryState(ref, stateSnapshot),
    });

    // Turn 1 confirms A & Gmail and persists to TeamHub.
    const composed1 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: contextStore.cached(metaRef)?.promptDeliveryState,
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
    await composed1.bindSources({ bootstrap: "new" });
    composed1.prepareInput(
      { ...makeTestMessage("Turn 1"), messageId: "p2-1" },
      { runId: "p2-run-1" },
    );
    composed1.onRunTerminal({
      runId: "p2-run-1",
      terminal: { type: "succeeded" },
    });
    await composed1.flush();

    // Outage starts: Turn 2 promotes B & Slack successfully, but TeamHub 503 fails persistence.
    failWith503 = true;
    memories.record("agent-1", v2Memory);
    contextResources.record("agent-1", slackSnapshot);
    const turn2 = composed1.prepareInput(
      { ...makeTestMessage("Turn 2"), messageId: "p2-2" },
      { runId: "p2-run-2" },
    ).rawMessage;
    expect(turn2).toContain('<user-memory-update version="2">');
    expect(turn2).toContain("these apps had an account you can use: slack.");
    composed1.onRunTerminal({
      runId: "p2-run-2",
      terminal: { type: "succeeded" },
    });
    // Live Turn 2b in the SAME slot with unchanged B & Slack does NOT resend!
    expect(
      composed1.prepareInput(
        { ...makeTestMessage("Turn 2b live"), messageId: "p2-2b" },
        { runId: "p2-run-2b" },
      ).rawMessage,
    ).toBe("Turn 2b live");
    composed1.onRunTerminal({
      runId: "p2-run-2b",
      terminal: { type: "succeeded" },
    });

    // Teardown during 503: flush fails, TeamHub Postgres still holds stale A & Gmail!
    await composed1.flush();
    await composed1.release();
    await contextStore.setTargetResidency(metaRef, "suspended");
    await contextStore.releaseIfIdle(metaRef);

    // TeamHub recovers (still storing A & Gmail) and Context rebinds on same session.
    failWith503 = false;
    const staleRebound = await contextStore.claimByKey(metaKey, true, "work");
    expect(staleRebound?.promptDeliveryState?.userMemorySha256).toBe(
      computeUserMemorySha256(v1Memory, "full"),
    );

    const composed2 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: staleRebound?.promptDeliveryState,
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
    await composed2.bindSources({ bootstrap: "restored" });

    // Turn 3 reverts back to A & Gmail -> MUST emit authoritative updates instead of suppressing!
    memories.record("agent-1", { version: 3, markdown: v1Memory.markdown });
    contextResources.record("agent-1", gmailSnapshot);
    const turn3 = composed2.prepareInput(
      { ...makeTestMessage("Turn 3 revert"), messageId: "p2-3" },
      { runId: "p2-run-3" },
    ).rawMessage;
    expect(turn3).toContain('<user-memory-update version="3">');
    expect(turn3).toContain("<context-resources-update>");
    expect(turn3).toContain("these apps had an account you can use: gmail.");
    composed2.onRunTerminal({
      runId: "p2-run-3",
      terminal: { type: "succeeded" },
    });
    await composed2.flush();
    await composed2.release();

    // Contrast: Normal non-503 promote clears pendingInvalidations on onPersisted,
    // so clean release + rebind with unchanged A & Gmail does NOT resend!
    await contextStore.setTargetResidency(metaRef, "suspended");
    await contextStore.releaseIfIdle(metaRef);
    const cleanRebound = await contextStore.claimByKey(metaKey, true, "work");
    const composed3 = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: metaRef,
        roomKind: "direct",
        promptDeliveryState: cleanRebound?.promptDeliveryState,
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
    await composed3.bindSources({ bootstrap: "restored" });
    expect(
      composed3.prepareInput(
        { ...makeTestMessage("Clean rebind"), messageId: "p2-4" },
        { runId: "p2-run-4" },
      ).rawMessage,
    ).toBe("Clean rebind");

    await composed3.release();
    await contextStore.close();
  });

  it("retains pending invalidations across >512 contexts during a TeamHub 503 outage without evicting the oldest context", async () => {
    const memories = createUserMemoryTracker();
    const v1Sha = computeUserMemorySha256(v1Memory);
    const v2Sha = computeUserMemorySha256(v2Memory);
    memories.record("agent-1", v2Memory);

    let outage = true;
    const persistCalls: Array<{
      readonly roomId: string;
      readonly state: ContextPromptDeliveryState | undefined;
    }> = [];
    const coordinator = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      persistState: async (ref, state) => {
        if (ref.kind === "meta") {
          persistCalls.push({ roomId: ref.roomId, state });
        }
        if (outage) {
          throw new TeamHubRuntimeStateError(
            503,
            "Service Unavailable",
            undefined,
            true,
          );
        }
      },
    });

    const contextCount = 600;
    for (let i = 0; i < contextCount; i += 1) {
      const ref: ExecutionContextRef = {
        kind: "meta",
        agentId: "agent-1",
        roomId: `room-${i}`,
      };
      const { context, scope } = makeTestFeatureContext({
        ref,
        roomKind: "direct",
        promptDeliveryState: { userMemorySha256: v1Sha },
      });
      const slot = coordinator.forContext(context);
      slot.decideUserMemory(`run-${i}`, `msg-${i}`, () => ({
        text: "v2",
        sha256: v2Sha,
      }));
      slot.finishUserMemoryRun(`run-${i}`, false);
      await slot.flush();
      scope.abort();
    }

    // Outage recovers; oldest context #0 rebinds with stale DB hash v1Sha
    // and memory reverted back to v1 -> pending invalidation must still be
    // present and force an authoritative resend!
    outage = false;
    persistCalls.length = 0;
    memories.record("agent-1", { version: 3, markdown: v1Memory.markdown });
    const oldestRef: ExecutionContextRef = {
      kind: "meta",
      agentId: "agent-1",
      roomId: "room-0",
    };
    const rebound = composeContextFeatures({
      context: makeTestFeatureContext({
        ref: oldestRef,
        roomKind: "direct",
        promptDeliveryState: { userMemorySha256: v1Sha },
      }).context,
      features: [
        createUserMemoryUpdateFeature({
          memories,
          promptDelivery: coordinator,
        }),
      ],
    });
    await rebound.bindSources({ bootstrap: "restored" });
    await rebound.flush();
    expect(persistCalls).toEqual([
      { roomId: "room-0", state: { userMemoryResendRequired: true } },
    ]);

    const turn = rebound.prepareInput(
      { ...makeTestMessage("Turn after outage"), messageId: "m-rebind" },
      { runId: "run-rebind" },
    ).rawMessage;
    expect(turn).toContain('<user-memory-update version="3">');
    expect(turn).toContain("Keep updates concise");
    await rebound.release();
  });

  it("abandons pending invalidations cleanly on 405 unsupported TeamHub and 404 NOT_FOUND deleted Context without lingering entries", async () => {
    const memories = createUserMemoryTracker();
    const v1Sha = computeUserMemorySha256(v1Memory);
    const v2Sha = computeUserMemorySha256(v2Memory);
    memories.record("agent-1", v2Memory);

    // Part A: 405 unsupported older TeamHub drops the initial pending entry
    // and skips adding new pending entries on subsequent turns.
    const unsupportedPersists: Array<ContextPromptDeliveryState | undefined> =
      [];
    const unsupportedInvalidations =
      vi.fn<NonNullable<PromptDeliveryCoordinatorOptions["onInvalidated"]>>();
    const unsupportedCoordinator = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      persistState: async (_ref, state) => {
        unsupportedPersists.push(state);
        throw new TeamHubRuntimeStateError(405, "Method Not Allowed");
      },
      onInvalidated: unsupportedInvalidations,
    });

    const ref405: ExecutionContextRef = {
      kind: "meta",
      agentId: "agent-1",
      roomId: "room-405",
    };
    const ctx405 = makeTestFeatureContext({
      ref: ref405,
      roomKind: "direct",
      promptDeliveryState: { userMemorySha256: v1Sha },
    });
    const slot405 = unsupportedCoordinator.forContext(ctx405.context);
    slot405.decideUserMemory("run-1", "m-1", () => ({
      text: "v2",
      sha256: v2Sha,
    }));
    slot405.finishUserMemoryRun("run-1", false);
    await slot405.flush();
    expect(unsupportedPersists).toHaveLength(1);

    // Subsequent promote, ambiguous failure, and compaction on the unsupported
    // slot must issue zero HTTP calls and leave no pending invalidation.
    slot405.decideUserMemory("run-2", "m-2", () => ({
      text: "v2",
      sha256: v2Sha,
    }));
    slot405.finishUserMemoryRun("run-2", true);
    slot405.decideUserMemory("run-3", "m-3", () => ({
      text: "v1",
      sha256: v1Sha,
    }));
    slot405.finishUserMemoryRun("run-3", false);
    slot405.onCompactionCompleted();
    await slot405.flush();
    expect(unsupportedPersists).toHaveLength(1);
    ctx405.scope.abort();

    // Rebinding on the same coordinator sees no lingering pending invalidation.
    unsupportedInvalidations.mockClear();
    const rebound405 = unsupportedCoordinator.forContext(
      makeTestFeatureContext({
        ref: ref405,
        roomKind: "direct",
        promptDeliveryState: { userMemorySha256: v1Sha },
      }).context,
    );
    await rebound405.flush();
    expect(unsupportedInvalidations).not.toHaveBeenCalled();
    expect(unsupportedPersists).toHaveLength(1);
    expect(rebound405.heldUserMemorySha256).toBe(v1Sha);
    expect(rebound405.userMemoryResendRequired).toBe(false);

    // Part B: 404 NOT_FOUND (deleted Context) removes the pending invalidation
    // cleanly so it does not linger in-process.
    const notFoundPersists: Array<ContextPromptDeliveryState | undefined> = [];
    const notFoundInvalidations =
      vi.fn<NonNullable<PromptDeliveryCoordinatorOptions["onInvalidated"]>>();
    const notFoundCoordinator = createPromptDeliveryCoordinator({
      logger: silentLogger(),
      persistState: async (_ref, state) => {
        notFoundPersists.push(state);
        throw new TeamHubRuntimeStateError(404, "missing", "NOT_FOUND", false);
      },
      onInvalidated: notFoundInvalidations,
    });

    const ref404: ExecutionContextRef = {
      kind: "meta",
      agentId: "agent-1",
      roomId: "room-404",
    };
    const ctx404 = makeTestFeatureContext({
      ref: ref404,
      roomKind: "direct",
      promptDeliveryState: { userMemorySha256: v1Sha },
    });
    const slot404 = notFoundCoordinator.forContext(ctx404.context);
    slot404.decideUserMemory("run-1", "m-1", () => ({
      text: "v2",
      sha256: v2Sha,
    }));
    slot404.finishUserMemoryRun("run-1", false);
    await slot404.flush();
    expect(notFoundPersists).toHaveLength(1);
    ctx404.scope.abort();

    // Rebinding observes no lingering invalidation and issues no retry write.
    notFoundInvalidations.mockClear();
    const rebound404 = notFoundCoordinator.forContext(
      makeTestFeatureContext({
        ref: ref404,
        roomKind: "direct",
        promptDeliveryState: { userMemorySha256: v1Sha },
      }).context,
    );
    await rebound404.flush();
    expect(notFoundInvalidations).not.toHaveBeenCalled();
    expect(notFoundPersists).toHaveLength(1);
    expect(rebound404.heldUserMemorySha256).toBe(v1Sha);
    expect(rebound404.userMemoryResendRequired).toBe(false);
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

    // Start an in-flight write, then call confirmState while it is running.
    // The fenced in-flight write must NOT invoke onPersisted during drain.
    store.schedule();
    await vi.waitFor(() => expect(calls).toHaveLength(1));
    mode = "503";
    const resendState: ContextPromptDeliveryState = {
      userMemoryResendRequired: true,
    };
    const failingConfirm = store.confirmState(resendState, 2);
    releaseFirst();
    await expect(failingConfirm).rejects.toThrow("unavailable");
    expect(onPersisted).not.toHaveBeenCalled();
    expect(calls).toEqual([{ userMemorySha256: "sha-1" }, resendState]);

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

  it("invokes onPersistenceAbandoned on 405 unsupported (including queued newer version) and 404 NOT_FOUND, but never on 409 or 503", async () => {
    let releaseBlocked!: () => void;
    let mode: "block_405" | "404_not_found" | "409" | "503" = "503";
    let snapshot: ContextPromptDeliveryState | undefined = {
      userMemorySha256: "sha-1",
    };
    let version = 1;
    const onPersistenceAbandoned =
      vi.fn<
        NonNullable<
          PromptDeliveryPersistenceStoreOptions["onPersistenceAbandoned"]
        >
      >();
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
      onPersistenceAbandoned,
      logger: silentLogger(),
    });

    // 503 and 409 must NEVER abandon pending invalidations.
    store.schedule();
    await vi.waitFor(() => expect(persistState).toHaveBeenCalledTimes(1));
    expect(onPersistenceAbandoned).not.toHaveBeenCalled();

    mode = "409";
    await expect(
      store.confirmState({ userMemoryResendRequired: true }, 1),
    ).rejects.toThrow("conflict");
    expect(onPersistenceAbandoned).not.toHaveBeenCalled();

    // 404 NOT_FOUND in confirmState aborts compaction, abandons version, and
    // does not leave pending work scheduled against the deleted Context.
    mode = "404_not_found";
    await expect(
      store.confirmState({ userMemoryResendRequired: true }, 2),
    ).rejects.toThrow("missing");
    expect(onPersistenceAbandoned).toHaveBeenCalledTimes(1);
    expect(onPersistenceAbandoned).toHaveBeenLastCalledWith(metaRef, 2);
    expect(store.hasPendingWork()).toBe(false);
    expect(store.isUnsupported()).toBe(false);

    // 405 unsupported arriving while a newer version (version 4) is queued
    // abandons up through the latest snapshot version and clears pending work.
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
    expect(onPersistenceAbandoned).toHaveBeenCalledTimes(2);
    expect(onPersistenceAbandoned).toHaveBeenLastCalledWith(metaRef, 4);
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
