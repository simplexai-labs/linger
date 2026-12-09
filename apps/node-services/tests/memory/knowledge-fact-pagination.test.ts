import { describe, expect, it } from "vitest";
import type {
  PersonalKnowledgeQueryRequest,
  PersonalKnowledgeQueryResponse,
} from "@linger/wire-contracts/node-services-internal/client";
import { queryPersonalKnowledge } from "../../src/memory/knowledge-query.js";
import { documentRawSource } from "../../src/memory/search/source-store.js";
import { RawDatabaseFixture } from "./raw-database-fixture.js";

type Fact = NonNullable<PersonalKnowledgeQueryResponse["facts"]>[number];

const request: PersonalKnowledgeQueryRequest = {
  agent_id: "agent_1",
  agent_actor_id: "actor_1",
  tenant_id: "tenant_1",
  user_artifact_owner_actor_id: "human_1",
  query: "project schedule",
};

function fact(index: number, length = 40): Fact {
  return {
    text: `${index}: ${"Project schedule. ".repeat(length)}`,
    factType: "world",
    mentionedAt: "2026-09-15T01:00:00.000Z",
    evidenceId: "raw_0123456789abcdef_0123456789abcdef",
    sectionId: `section-${index}`,
  };
}

function search(
  facts: Fact[],
  page = 1,
  outputBudgetChars = 10_000,
  rawCount = 0,
) {
  const database = new RawDatabaseFixture();
  for (let index = 0; index < rawCount; index += 1) {
    const markdown = `# Project schedule ${index}\n\n${"Project schedule. ".repeat(100)}`;
    const source = documentRawSource({
      identity: request,
      documentId: `document_${index}`,
      textSourceKind: "file_version",
      textSourceId: `version_${index}`,
      title: "Project schedule",
      filename: `schedule-${index}.md`,
      mediaType: "text/markdown",
      date: "2026-09-15",
      markdown,
    });
    database.put(source, markdown);
  }
  return queryPersonalKnowledge(
    "unused",
    { ...request, page },
    {
      outputBudgetChars,
      chunkSearch: {
        search: database.search.bind(database),
        resolveRawSources: database.resolveRawSources.bind(database),
        readRawSource: database.readRawSource.bind(database),
        searchFacts: async () => facts,
      },
    },
  );
}

describe("Session fact search pages", () => {
  it("reports returned facts as grounded evidence without Raw matches", async () => {
    const facts = [fact(0, 1)];
    const result = await search(facts);
    expect(result).toMatchObject({
      status: "grounded",
      gaps: [],
      items: [],
      summaries: [],
      facts,
    });
    expect(result.nextPage).toBeUndefined();
  });

  it("continues budget-trimmed facts until each ranked fact has been returned once", async () => {
    const facts = Array.from({ length: 7 }, (_, index) => fact(index));
    const seen: Fact[] = [];
    let page = 1;
    for (;;) {
      const result = await search(facts, page);
      expect(JSON.stringify(result).length).toBeLessThanOrEqual(10_000);
      expect(result.facts?.length).toBeGreaterThan(0);
      expect(result.gaps).not.toContainEqual({ code: "no_relevant_evidence" });
      seen.push(...result.facts!);
      if (!result.nextPage) {
        expect(result.status).toBe("grounded");
        break;
      }
      expect(result.status).toBe("partial");
      expect(result.gaps).toContainEqual({ code: "results_trimmed" });
      expect(result.nextPage).toBe(page + 1);
      page = result.nextPage;
      expect(page).toBeLessThan(10);
    }
    expect(page).toBeGreaterThan(1);
    expect(seen).toEqual(facts);
  });

  it("reports a fact that cannot fit as trimmed without repeating an empty page", async () => {
    const result = await search([fact(0, 100)], 1, 1_000);
    expect(result).toMatchObject({
      status: "partial",
      gaps: [{ code: "results_trimmed" }],
    });
    expect(result.facts).toBeUndefined();
    expect(result.nextPage).toBeUndefined();
  });

  it("continues facts crowded out by the last page of Raw entries", async () => {
    const facts = [fact(0, 1), fact(1, 1), fact(2, 1)];
    const first = await search(facts, 1, 4_000, 3);
    expect(first.items).toHaveLength(3);
    expect(first.summaries).toEqual([]);
    expect(first.facts).toBeUndefined();
    expect(first.nextPage).toBe(2);
    const second = await search(facts, first.nextPage, 4_000, 3);
    expect(second).toMatchObject({
      items: [],
      summaries: [],
      facts,
      status: "grounded",
      gaps: [],
    });
    expect(second.nextPage).toBeUndefined();
    for (const result of [first, second])
      expect(JSON.stringify(result).length).toBeLessThanOrEqual(4_000);
  });

  it("does not advertise an empty continuation after a fitting fact", async () => {
    const small = fact(0, 1);
    const result = await search([small, fact(1, 100)], 1, 1_000);
    expect(result.facts).toEqual([small]);
    expect(result.status).toBe("partial");
    expect(result.gaps).toContainEqual({ code: "results_trimmed" });
    expect(result.nextPage).toBeUndefined();
  });

  it("keeps a genuinely empty search empty", async () => {
    const result = await search([]);
    expect(result).toMatchObject({
      status: "empty",
      gaps: [{ code: "no_relevant_evidence" }],
    });
    expect(result.nextPage).toBeUndefined();
  });
});
