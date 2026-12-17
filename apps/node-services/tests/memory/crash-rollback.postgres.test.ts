import os from "node:os";
import fs from "node:fs/promises";
import path from "node:path";
import postgres from "postgres";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { MemoryChunkIndex } from "../../src/memory/chunk-index.js";
import {
  contentHash,
  wikiPageRawSource,
} from "../../src/memory/search/source-store.js";

// Crash-injection proof for U7: kill the index pool's backend with
// pg_terminate_backend while its publish transaction is open, then verify the
// database keeps the previous version whole and a re-sync converges.
const testDatabase = process.env.MEMORY_SOURCE_TEST_DATABASE_URL;

const identity = {
  agent_id: "agent_crash",
  tenant_id: "tenant_1",
  user_artifact_owner_actor_id: "human_1",
};

function page(title: string, sections: number) {
  const body = Array.from(
    { length: sections },
    (_, i) => `## Section ${i}\n\nCrashneedle${title} sentence ${i}.`,
  ).join("\n\n");
  return `# ${title}\n\n${body}\n`;
}

function source(markdown: string) {
  return wikiPageRawSource({
    identity,
    pageKey: "pages/crash.md",
    title: "Crash Page",
    documentId: "doc_crash_1",
    documentVersionId: "dov_crash_1",
    publishedAt: "2026-12-08T00:00:00Z",
    revision: "rev_1",
    markdown,
  });
}

describe.runIf(Boolean(testDatabase))(
  "chunk index publish survives a mid-transaction backend kill",
  () => {
    let sql: postgres.Sql;
    let admin: postgres.Sql;
    let index: MemoryChunkIndex;
    let dataRoot: string;

    beforeAll(async () => {
      const url = new URL(testDatabase!);
      if (
        url.pathname !== "/memory_source_test" ||
        !["127.0.0.1", "localhost"].includes(url.hostname)
      )
        throw new Error(
          "Use an isolated localhost memory_source_test database",
        );
      sql = postgres(testDatabase!, { max: 1, onnotice: () => undefined });
      admin = postgres(testDatabase!, { max: 2, onnotice: () => undefined });
      dataRoot = await fs.mkdtemp(path.join(os.tmpdir(), "mem-crash-"));
      index = new MemoryChunkIndex({ dataRoot, sql });
    });

    afterAll(async () => {
      await index.close();
      await sql?.end({ timeout: 5 });
      await admin?.end({ timeout: 5 });
      await fs.rm(dataRoot, { recursive: true, force: true });
    });

    async function snapshot() {
      const [row] = await admin<
        { active_sha256: string | null; chunks: number; versions: number }[]
      >`
        SELECT source.active_sha256,
          (SELECT count(*)::int FROM memory_index.chunks chunk
            WHERE chunk.source_id = source.id) AS chunks,
          (SELECT count(*)::int FROM memory_index.source_versions version
            WHERE version.source_id = source.id) AS versions
        FROM memory_index.sources source
        WHERE source.agent_id = ${identity.agent_id}
      `;
      return row ?? { active_sha256: null, chunks: 0, versions: 0 };
    }

    async function poolBackendPid() {
      const [row] = await sql<
        { pid: number }[]
      >`SELECT pg_backend_pid() AS pid`;
      return row!.pid;
    }

    it("rolls the killed publish back whole and re-sync converges", async () => {
      await admin`DELETE FROM memory_index.sources WHERE agent_id = ${identity.agent_id}`;

      const v1 = page("Alpha", 8);
      expect(await index.indexDatabaseSource(source(v1), v1)).toBe(true);
      const afterV1 = await snapshot();
      expect(afterV1.active_sha256).toBe(contentHash(v1));
      expect(afterV1.chunks).toBeGreaterThan(0);

      const v2 = page("Beta", 300);
      const pid = await poolBackendPid();
      const publishing = index.indexDatabaseSource(source(v2), v2);

      // Wait until the publish backend sits inside an open transaction, then
      // destroy the client socket: the equivalent of the process dying at
      // kill -9 before commit.
      let inTransaction = false;
      const deadline = Date.now() + 30_000;
      while (Date.now() < deadline && !inTransaction) {
        const [victim] = await admin<{ in_xact: boolean }[]>`
          SELECT xact_start IS NOT NULL AS in_xact
          FROM pg_stat_activity
          WHERE pid = ${pid} AND pid <> pg_backend_pid()
        `;
        inTransaction = victim?.in_xact ?? false;
        if (!inTransaction)
          await new Promise((resolve) => setTimeout(resolve, 2));
      }
      expect(inTransaction, "publish transaction never opened").toBe(true);
      await sql.end({ timeout: 0 });
      await expect(publishing).rejects.toThrow();

      // The old version stays whole: same active pointer, same chunk set,
      // exactly one stored version, and no row for the killed content.
      const afterCrash = await snapshot();
      expect(afterCrash).toEqual(afterV1);
      const orphans = await admin<
        { n: number }[]
      >`SELECT count(*)::int AS n FROM memory_index.source_versions
        WHERE sha256 = ${contentHash(v2)}`;
      expect(orphans[0]!.n).toBe(0);

      // Re-sync converges to v2 and drops the superseded version.
      sql = postgres(testDatabase!, { max: 1, onnotice: () => undefined });
      index = new MemoryChunkIndex({ dataRoot, sql });
      expect(await index.indexDatabaseSource(source(v2), v2)).toBe(true);
      const afterRetry = await snapshot();
      expect(afterRetry.active_sha256).toBe(contentHash(v2));
      expect(afterRetry.versions).toBe(1);
      const hits = await index.search({
        ...identity,
        query: "CrashneedleBeta",
      });
      expect(hits.length).toBeGreaterThan(0);
    }, 60_000);
  },
);
