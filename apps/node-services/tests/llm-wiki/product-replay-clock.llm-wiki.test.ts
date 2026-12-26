import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { AgentWikiBackend } from "../../src/llm-wiki/agent-wiki-backend.js";
import type {
  ModelCall,
  ModelChainCallRequest,
} from "../../src/runtime-model-call.js";
import type { Corpus } from "../../scripts/memory-benchmark/datasets.js";
import type { MemoryWorkspace } from "../../scripts/memory-benchmark/knowledge.js";
import { stubModelCall } from "../model-call-stub.js";

const indexedPages: Array<{ key: string; content: string }> = [];

vi.mock("../../src/memory/day-read.js", () => ({
  runDayRead: vi.fn(async () => ({
    dailyPath: undefined,
    memory: { changed: false, edits: 0, dropped: 0 },
    merged: true,
  })),
}));

vi.mock("../../scripts/memory-benchmark/knowledge.js", async () => {
  const actual = await vi.importActual<
    typeof import("../../scripts/memory-benchmark/knowledge.js")
  >("../../scripts/memory-benchmark/knowledge.js");
  return {
    ...actual,
    openMemoryWorkspace: vi.fn(
      async (options: { modelCall: ModelCall }): Promise<MemoryWorkspace> => ({
        sql: {} as MemoryWorkspace["sql"],
        index: {
          syncAgent: vi.fn(async () => ({
            indexed: 1,
            retired: 0,
            unchanged: 0,
          })),
        } as unknown as MemoryWorkspace["index"],
        facts: {
          syncAgent: vi.fn(async () => ({
            windows: 0,
            extracted: 0,
            facts: 0,
            failed: 0,
          })),
        } as unknown as MemoryWorkspace["facts"],
        wikiBackend: new AgentWikiBackend({
          modelCall: () => options.modelCall,
        }),
        search: vi.fn(async () => {
          throw new Error("unused in prepare");
        }),
        read: vi.fn(async () => {
          throw new Error("unused in prepare");
        }),
        close: vi.fn(async () => undefined),
      }),
    ),
    indexWikiPages: vi.fn(
      async (
        _index: unknown,
        _scope: unknown,
        pages: readonly { key: string; content: string }[],
      ) => {
        indexedPages.push(...pages);
        return pages.length;
      },
    ),
    indexReports: vi.fn(async () => 0),
  };
});

import { openProduct } from "../../scripts/memory-benchmark/product.js";

function replayModelCall(): ModelCall {
  const call = vi.fn(async (request: ModelChainCallRequest) => {
    const refs = [
      ...request.input.matchAll(/\[\[source:(raw:S[0-9a-f]+)\]\]/gu),
    ].map((match) => match[1]!);
    if (request.instructions?.includes("Write the durable Wiki pages")) {
      const ref = refs[0]!;
      return {
        model: "test",
        output: {
          actions: [
            {
              tool: "propose",
              object: "wiki.client.new",
              target: "clients/acme-robotics.md",
              payload: {
                title: "Acme Robotics",
                description: "Client running a pilot.",
                fields: {
                  client_name: "Acme Robotics",
                  organization: "Acme Robotics",
                  aliases: ["Acme"],
                },
                sections: {
                  "Basic Info": {
                    text: `Signed as a client. [[source:${ref}]]`,
                    reason: "The contract was signed.",
                  },
                  "Collaboration Style": {
                    text: "Works through a pilot led by its CTO.",
                    reason: "The CTO leads the pilot.",
                  },
                  "Needs And Constraints": {
                    text: "Needs a successful pilot.",
                    reason: "The pilot decides the deal.",
                  },
                  Related: [],
                  "Open Items": [
                    { text: `Pilot in progress. [[source:${ref}]]` },
                  ],
                  "Closed Items": [],
                },
                source_refs: [ref],
                relations: [],
              },
            },
            { tool: "finish", summary: "written" },
          ],
        },
      };
    }
    return {
      model: "test",
      output: {
        actions: [
          {
            tool: "add_todo",
            arguments: {
              type: "client",
              page: null,
              name: "Acme Robotics",
              slug: "acme-robotics",
              refs: [refs[0]!],
              note: "Signed pilot.",
            },
          },
          { tool: "finish", summary: "routed" },
        ],
      },
    };
  });
  return stubModelCall({
    chain: (_spec, body) =>
      body({
        signal: new AbortController().signal,
        call,
        text: () => Promise.reject(new Error("unused")),
        workspace: () => Promise.reject(new Error("unused")),
      }),
  });
}

describe("benchmark nightly product replay clock", () => {
  const dirs: string[] = [];

  afterEach(async () => {
    indexedPages.length = 0;
    await Promise.all(
      dirs.splice(0).map((dir) => fs.rm(dir, { recursive: true, force: true })),
    );
  });

  it("threads each replayed historical date into AgentWikiBackend.generate", async () => {
    const dataRoot = await fs.mkdtemp(
      path.join(os.tmpdir(), "product-replay-clock-"),
    );
    dirs.push(dataRoot);
    const corpus: Corpus = {
      id: "historical-corpus-2023",
      sessions: [
        {
          id: "session-1",
          date: "1:56 pm on 12 May, 2023",
          turns: [
            {
              role: "user",
              speaker: "Alice",
              text: "Acme Robotics signed our pilot today.",
            },
          ],
        },
      ],
    };
    const product = await openProduct({
      dataRoot,
      databaseUrl: "postgres://unused:unused@127.0.0.1:5432/memory_chunk_test",
      modelCall: replayModelCall(),
      nightly: true,
      nightlyConcurrency: 1,
    });
    try {
      const prepared = await product.prepare(corpus);
      expect(prepared.failed_wiki_nights).toBe(0);
    } finally {
      await product.close();
    }
    const clientPage = indexedPages.find(
      (page) => page.key === "clients/acme-robotics.md",
    );
    expect(clientPage?.content).toContain('"at": "2023-05-12T15:00:00.000Z"');
    expect(clientPage?.content).toContain("- 2023-05-12 Created.");
  });
});
