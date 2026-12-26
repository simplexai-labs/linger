import { configDefaults, defineConfig } from "vitest/config";
import { partitionTestFiles } from "./vitest.isolation.js";

// Memory's days follow the process time zone; pin TZ on the main thread before
// Vitest spawns worker_threads so ICU/glibc initializes in Asia/Shanghai even
// on UTC hosts (worker_threads ignore later per-thread process.env.TZ writes).
process.env.TZ = "Asia/Shanghai";

const root = import.meta.dirname;
const AGENT_PROCESS_TEST = "tests/agent/executor/agent-manager-process.test.ts";
// tests/document/main.test.ts asserts that starting the Document role does not
// leak DOM globals into the host thread, so it cannot share a worker with
// document tests that call installDocumentRuntimeDOM().
const DOCUMENT_MAIN_TEST = "tests/document/main.test.ts";

const agentFiles = partitionTestFiles(root, "tests/agent/**/*.test.ts", {
  exclude: [AGENT_PROCESS_TEST],
});
const documentFiles = partitionTestFiles(root, "tests/document/**/*.test.ts", {
  alwaysIsolated: [DOCUMENT_MAIN_TEST],
});
const rolesFiles = partitionTestFiles(root, "tests/**/*.test.ts", {
  exclude: [
    AGENT_PROCESS_TEST,
    ...agentFiles.shared,
    ...agentFiles.isolated,
    ...agentFiles.forks,
    ...documentFiles.shared,
    ...documentFiles.isolated,
    ...documentFiles.forks,
  ],
});

const forkFiles = [
  ...rolesFiles.forks,
  ...agentFiles.forks,
  ...documentFiles.forks,
];

export default defineConfig({
  root,
  test: {
    // Use 3 workers on 4-vCPU CI runners so nested worker_threads and
    // event-loop assertions keep 1 vCPU of headroom, while keeping local dev
    // at 2 so `pnpm dev` and real conversion workers stay responsive.
    maxWorkers: process.env.CI ? 3 : 2,
    // Threads share one process: lower fork/import overhead and system CPU.
    pool: "threads",
    // Files sharing a worker must not see each other's stubs, spies, or env.
    unstubGlobals: true,
    unstubEnvs: true,
    restoreMocks: true,
    testTimeout: 5_000,
    setupFiles: ["tests/wait-for-interval.ts"],
    environment: "node",
    // Memory's days follow the process time zone; pin one so dates in tests
    // hold on every machine. A test that needs another zone stubs TZ.
    env: { TZ: "Asia/Shanghai" },
    projects: [
      {
        extends: true,
        test: {
          name: "roles",
          include: rolesFiles.shared,
          exclude: [...configDefaults.exclude],
          isolate: false,
        },
      },
      ...(rolesFiles.isolated.length > 0
        ? [
            {
              extends: true as const,
              test: {
                name: "roles-isolated",
                include: rolesFiles.isolated,
                exclude: [...configDefaults.exclude],
              },
            },
          ]
        : []),
      ...(forkFiles.length > 0
        ? [
            {
              extends: true as const,
              test: {
                name: "roles-tz",
                pool: "forks" as const,
                include: forkFiles,
                exclude: [...configDefaults.exclude],
              },
            },
          ]
        : []),
      {
        extends: true,
        test: {
          name: "agent",
          include: agentFiles.shared,
          exclude: [...configDefaults.exclude, AGENT_PROCESS_TEST],
          isolate: false,
        },
      },
      ...(agentFiles.isolated.length > 0
        ? [
            {
              extends: true as const,
              test: {
                name: "agent-isolated",
                include: agentFiles.isolated,
                exclude: [...configDefaults.exclude, AGENT_PROCESS_TEST],
              },
            },
          ]
        : []),
      // Run document-isolated (main.test.ts) in groupOrder 0 alongside the
      // other isolated files so its ~7s thread-lifecycle suite does not sit
      // alone at the tail of groupOrder 1 after the shared document pool.
      ...(documentFiles.isolated.length > 0
        ? [
            {
              extends: true as const,
              test: {
                name: "document-isolated",
                include: documentFiles.isolated,
                exclude: [...configDefaults.exclude],
              },
            },
          ]
        : []),
      {
        // Document Runtime tests drive real WebSocket and HTTP servers on
        // ephemeral ports after the other roles' tests.
        extends: true,
        test: {
          name: "document",
          include: documentFiles.shared,
          exclude: [...configDefaults.exclude],
          isolate: false,
          sequence: { groupOrder: 1 },
        },
      },
      {
        // The real Agent Service process test runs alone, after every other
        // suite, so load from the parallel pool cannot delay its startup.
        extends: true,
        test: {
          name: "agent-process",
          include: [AGENT_PROCESS_TEST],
          fileParallelism: false,
          sequence: { groupOrder: 3 },
          maxConcurrency: process.env.CI ? 3 : 2,
        },
      },
    ],
  },
});
