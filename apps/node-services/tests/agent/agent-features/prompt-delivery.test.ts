import { mkdtemp, rm } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { describe, expect, it, vi } from "vitest";

import { createBuiltinAgentFeatures } from "../../../src/agent/agent-features/builtin.js";
import { composeContextFeatures } from "../../../src/agent/agent-features/compose.js";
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
} from "../../../src/agent/executor/activation.js";
import {
  encodeExecutionContextRef,
  type ContextPromptDeliveryState,
  type ExecutionContextRef,
} from "../../../src/agent/executor/context-ref.js";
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

    // Run 1 fails: watermark must not advance or persist.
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
    expect(persistState).not.toHaveBeenCalled();

    // Retry with the exact same messageId (requeueLocalRun) gets re-delivered AND re-arms offered.
    const retrySameId = composed.prepareInput({
      ...makeTestMessage("Hello"),
      messageId: "m-1",
    }).rawMessage;
    expect(retrySameId).toContain('<user-memory version="1">');
    expect(retrySameId).toContain("<context-resources>");
    composed.onRunTerminal({
      runId: "run-2",
      terminal: { type: "canceled" },
    });
    await composed.flush();
    expect(persistState).not.toHaveBeenCalled();

    // Run 3 succeeds: advances both watermarks and persists once.
    const attempt3 = composed.prepareInput({
      ...makeTestMessage("Try once more"),
      messageId: "m-3",
    }).rawMessage;
    expect(attempt3).toContain('<user-memory version="1">');
    expect(attempt3).toContain("<context-resources>");
    composed.onRunTerminal({
      runId: "run-3",
      terminal: { type: "succeeded" },
    });
    await composed.flush();
    expect(persistState).toHaveBeenCalledTimes(1);
    expect(persistState.mock.calls[0]![1]).toEqual({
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
      onRunInputDiscarded: (runId, messageIds) =>
        composed.onRunInputDiscarded({ runId, messageIds }),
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
      onRunInputDiscarded: (runId, messageIds) =>
        composedPreempt.onRunInputDiscarded({ runId, messageIds }),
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
      onRunInputDiscarded: (runId, messageIds) =>
        composed.onRunInputDiscarded({ runId, messageIds }),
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
      onRunInputDiscarded: (runId, messageIds) =>
        composed.onRunInputDiscarded({ runId, messageIds }),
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
      onRunInputDiscarded: (runId, messageIds) =>
        composed.onRunInputDiscarded({ runId, messageIds }),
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
      onRunInputDiscarded: (runId, messageIds) =>
        composed.onRunInputDiscarded({ runId, messageIds }),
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
      onRunInputDiscarded: (runId, messageIds) =>
        composed.onRunInputDiscarded({ runId, messageIds }),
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

    // Unrelated queued run cancellation must leave active run-1 intact.
    expect(ledger.finishRun("userMemory", "run-queued", false)).toBeUndefined();
    expect(ledger.offered("userMemory", "run-1")).toBe("sha-m1");

    // Completing run-1 promotes surviving v1 offers per channel and cleans up.
    expect(ledger.finishRun("userMemory", "run-1", true)).toBe("sha-m1");
    expect(ledger.offered("userMemory", "run-1")).toBeUndefined();
    expect(ledger.offered("contextResources", "run-1")).toBe("sha-r1");
    expect(ledger.finishRun("contextResources", "run-1", true)).toBe("sha-r1");
    expect(ledger.offered("contextResources", "run-1")).toBeUndefined();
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
    expect(ledger.finishRun("userMemory", "run-99", true)).toBe("sha-anon");
    expect(ledger.offered("userMemory")).toBeUndefined();

    // Failed anonymous run with null decision still clears its cached decision.
    const firstNull = vi.fn(() => null);
    expect(ledger.decide("userMemory", undefined, "m-retry", firstNull)).toBe(
      null,
    );
    expect(ledger.finishRun("userMemory", "run-fail", false)).toBeUndefined();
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
      readSnapshot: () => snapshot,
      persistState,
      onPersisted,
    });
    store.attachTrackBackground(trackBackground);
    store.attachTrackBackground(vi.fn());

    // Two synchronous schedules coalesce into one write with the latest snapshot.
    store.schedule();
    snapshot = { userMemorySha256: "sha-1", contextResourcesSha256: "res-1" };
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
    store.schedule();
    // Stale microtask from an earlier resetGeneration must not cancel the new schedule.
    store.resetGeneration();
    store.schedule();

    releaseFirst();
    await store.flush();

    expect(persistState).toHaveBeenCalledTimes(2);
    expect(onPersisted).toHaveBeenCalledTimes(1);
    expect(onPersisted).toHaveBeenCalledWith(metaRef, {
      userMemorySha256: "sha-2",
    });
    expect(store.hasPendingWork()).toBe(false);
  });

  it("retries 409 conflicts only on revision advance and preserves non-zero revision across transient retries", async () => {
    let revision = "3";
    let snapshot: ContextPromptDeliveryState | undefined = {
      userMemorySha256: "sha-conflict",
    };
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
      readSnapshot: () => snapshot,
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
    mode = "non_retryable";
    store.schedule();
    await vi.waitFor(() => expect(persistState).toHaveBeenCalledTimes(5));
    await store.flush();
    expect(persistState).toHaveBeenCalledTimes(5);
    expect(store.hasPendingWork()).toBe(false);

    snapshot = { userMemorySha256: "sha-after-not-found" };
    mode = "ok";
    store.schedule();
    await store.flush();
    expect(persistState).toHaveBeenCalledTimes(6);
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
