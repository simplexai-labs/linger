import type postgres from "postgres";
import { expect, it, vi } from "vitest";
import type { MemoryModelChainRunner } from "../../src/memory/llm.js";
import { extractWindowBatch } from "../../src/memory/session-fact-extraction.js";
import { SessionFactIndex } from "../../src/memory/session-fact-index.js";

it.each([
  {
    label: "source dates",
    secondDate: "2026-09-30",
    secondOrigin: "pocket_note",
    calls: 2,
  },
  {
    label: "source origins",
    secondDate: "2026-09-29",
    secondOrigin: "recording",
    calls: 2,
  },
  {
    label: "shared context",
    secondDate: "2026-09-29",
    secondOrigin: "pocket_note",
    calls: 1,
  },
])(
  "keeps identical source text grounded in its own $label",
  async ({ secondDate, secondOrigin, calls }) => {
    const firstContext = "The user's own Pocket Note on 2026-09-29.";
    const secondContext =
      secondOrigin === "pocket_note"
        ? `The user's own Pocket Note on ${secondDate}.`
        : `Meeting recording transcript on ${secondDate}, recorded by the user. Speakers may be unlabeled and are unknown; attribute a statement, commitment or decision to the user only when the text identifies the user as its speaker.`;
    const sources = [
      { date: "2026-09-29", origin_kind: "pocket_note" },
      { date: secondDate, origin_kind: secondOrigin },
    ].map((source, index) => ({
      ...source,
      id: `source_${index}`,
      tenant_id: "tenant_a",
      owner_id: "owner_a",
      agent_id: "agent_a",
      active_sha256: "a".repeat(64),
      content: "An appointment is tomorrow.",
      mail_class: null,
      replied: false,
    }));
    const inserted: { source: unknown; text: unknown }[] = [];
    const sql = vi.fn(
      async (parts: TemplateStringsArray, ...values: unknown[]) => {
        const query = parts.join("?");
        if (query.includes("WITH candidate AS")) return sources;
        if (query.includes("INSERT INTO memory_index.session_facts("))
          inserted.push({ source: values[4], text: values[10] });
        return [];
      },
    );
    Object.assign(sql, {
      begin: (work: (transaction: typeof sql) => Promise<void>) => work(sql),
    });
    let invoked = 0;
    const runChain: MemoryModelChainRunner = (_spec, body) =>
      body({
        signal: new AbortController().signal,
        call: async (request) => {
          invoked += 1;
          const windows = [
            ...request.input.matchAll(
              /=== window_sha256: ([a-f0-9]+) ===\n([\s\S]*?)(?=\n\n=== window_sha256:|$)/gu,
            ),
          ].map((match) => ({
            window_sha256: match[1],
            facts: [
              {
                what: /^Context: (.+)$/mu.exec(match[2]!)![1],
                when: "N/A",
                where: "",
                who: "N/A",
                why: "N/A",
                fact_kind: "conversation",
                fact_type: "world",
                entities: [],
              },
            ],
          }));
          return { output: { windows }, model: "fixture" };
        },
        text: async () => {
          throw new Error("unused");
        },
        workspace: async () => {
          throw new Error("unused");
        },
      });
    const index = new SessionFactIndex({
      sql: sql as unknown as postgres.Sql,
      extract: (batch, owner) => extractWindowBatch(batch, owner, runChain),
    });
    expect(await index.syncAgent("agent_a")).toMatchObject({
      extracted: 2,
      failed: 0,
    });
    expect(invoked).toBe(calls);
    expect(
      inserted.sort((a, b) => String(a.source).localeCompare(String(b.source))),
    ).toEqual([
      { source: "source_0", text: firstContext },
      { source: "source_1", text: secondContext },
    ]);
  },
);
