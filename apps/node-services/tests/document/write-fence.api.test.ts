import { mkdtempSync, rmSync, unlinkSync, writeFileSync } from "node:fs";
import http from "node:http";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { materializeRoomDocument } from "@linger/document-model";
import { isRecord } from "@linger/service-kit";
import type { JsonLogger } from "@linger/service-kit/node";
import type postgres from "postgres";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";

import { createDocumentRuntimeApp } from "../../src/document/app.js";
import {
  documentBodyStore,
  type DocumentBodySave,
} from "../../src/document/bodies.js";
import { DocumentChangeCoordinator } from "../../src/document/document-changes.js";
import { startDocumentService } from "../../src/document/main.js";
import { DocumentOrderingQueue } from "../../src/document/realtime-ordering.js";
import { installDocumentRuntimeDOM } from "../../src/document/server-dom.js";
import {
  createDocumentWriteFence,
  runAfterWriteFenceClears,
  WRITE_FENCE_ERROR_MESSAGE,
  WRITE_FENCE_RETRY_AFTER_MS,
  WRITE_FENCE_RETRY_AFTER_SECONDS,
  WriteFenceActiveError,
} from "../../src/document/write-fence.js";
import { useDocumentComputation } from "./computation-test-support.js";
import { documentDurability } from "./document-state-test-support.js";
import {
  appendToFirstText,
  connectRealtimeClient,
  documentId,
  memoryBodies,
  MemoryDocumentBodies,
  startRealtimeServer,
  wsUrl,
} from "./realtime-test-support.js";

const computation = useDocumentComputation();
const teamHubToken = "teamhub-to-runtime-fence-token";

const savedEnvironment = new Map<string, string | undefined>();
const tempDirs: string[] = [];

function createFenceFile(): string {
  const dir = mkdtempSync(join(tmpdir(), "doc-write-fence-"));
  tempDirs.push(dir);
  const fenceFile = join(dir, "upgrade-write-fence");
  writeFileSync(fenceFile, JSON.stringify({ appVersion: "0.2.0" }), "utf8");
  return fenceFile;
}

function setEnvironment(values: Record<string, string | undefined>): void {
  for (const [name, value] of Object.entries(values)) {
    if (!savedEnvironment.has(name)) {
      savedEnvironment.set(name, process.env[name]);
    }
    if (value === undefined) delete process.env[name];
    else process.env[name] = value;
  }
}

afterEach(() => {
  vi.useRealTimers();
  for (const [name, value] of savedEnvironment) {
    if (value === undefined) delete process.env[name];
    else process.env[name] = value;
  }
  savedEnvironment.clear();
  for (const dir of tempDirs.splice(0)) {
    rmSync(dir, { recursive: true, force: true });
  }
});

function hasAddrInUseCode(value: unknown): boolean {
  return isRecord(value) && value.code === "EADDRINUSE";
}

function isAddrInUseError(value: unknown): boolean {
  return (
    hasAddrInUseCode(value) ||
    (isRecord(value) && hasAddrInUseCode(value.cause))
  );
}

async function startWorkerWithFence(fenceFile: string) {
  for (let attempt = 1; attempt <= 3; attempt += 1) {
    const port = await freePort();
    setEnvironment({
      LINGER_SECRET_SEED: "test-seed-0123456789abcdef0123456789",
      TEAMHUB_DATABASE_URL: "postgres://teamhub@127.0.0.1:9/teamhub",
      DOCUMENT_RUNTIME_HTTP_ADDRESS: `127.0.0.1:${port}`,
      TEAMHUB_WRITE_FENCE_FILE: fenceFile,
    });
    const log = vi.fn<JsonLogger["log"]>();
    const logger: JsonLogger = { log, child: () => logger };
    const role = await startDocumentService({ logger });
    const failureCall = log.mock.calls.find(
      ([, event]) => event === "document.thread_failed",
    );
    if (failureCall === undefined) {
      return { port, role };
    }
    await role.stop();
    const failureError = (failureCall[2] as { error?: unknown } | undefined)
      ?.error;
    if (!isAddrInUseError(failureError) || attempt === 3) {
      throw failureError instanceof Error
        ? failureError
        : new Error("Document Runtime thread failed to start");
    }
  }
  throw new Error("Document Runtime thread failed to bind a free port");
}

async function freePort(): Promise<number> {
  const server = createServer();
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const address = server.address();
  await new Promise<void>((resolve) => server.close(() => resolve()));
  if (address === null || typeof address === "string") {
    throw new Error("expected a TCP address");
  }
  return address.port;
}

function requestUpgrade(port: number): Promise<{
  statusCode: number;
  retryAfter: string | undefined;
  body: string;
}> {
  return new Promise((resolve, reject) => {
    const req = http.request({
      host: "127.0.0.1",
      port,
      path: "/",
      method: "GET",
      headers: {
        Connection: "Upgrade",
        Upgrade: "websocket",
        "Sec-WebSocket-Key": Buffer.from("0123456789abcdef").toString("base64"),
        "Sec-WebSocket-Version": "13",
      },
    });
    req.once("upgrade", (_res, socket) => {
      socket.destroy();
      resolve({ statusCode: 101, retryAfter: undefined, body: "" });
    });
    req.once("response", (res) => {
      let body = "";
      res.setEncoding("utf8");
      res.on("data", (chunk: string) => {
        body += chunk;
      });
      res.once("end", () => {
        resolve({
          statusCode: res.statusCode ?? 0,
          retryAfter:
            typeof res.headers["retry-after"] === "string"
              ? res.headers["retry-after"]
              : undefined,
          body,
        });
      });
    });
    req.once("error", reject);
    req.end();
  });
}

function scriptedSql(answers: Array<unknown[] | Error>) {
  const statements: string[] = [];
  const query = (parts: TemplateStringsArray) => {
    statements.push(parts.join("$").replaceAll(/\s+/g, " ").trim());
    const answer = answers.shift();
    if (answer === undefined) throw new Error("Unexpected statement");
    return answer instanceof Error
      ? Promise.reject(answer)
      : Promise.resolve(answer);
  };
  const sql = Object.assign(query, {
    json: (value: unknown) => value,
    begin: async (run: (sql: unknown) => Promise<unknown>) => {
      statements.push("BEGIN");
      const result = await run(query);
      statements.push("COMMIT");
      return result;
    },
    end: async () => undefined,
  }) as unknown as postgres.Sql;
  return { sql, statements };
}

const sampleSave: DocumentBodySave = {
  documentId: "document_fence_unit",
  baseSeq: 4,
  state: Uint8Array.from([1, 2, 3]),
  stateVector: Uint8Array.from([9]),
  assetIds: [],
  threadIds: [],
  editorIds: ["actor_a"],
  historyPoints: false,
};

describe("Document Runtime HTTP write fence", () => {
  beforeAll(() => installDocumentRuntimeDOM());

  it("keeps /healthz 200, rejects /readyz and /apply with 503 and zero saves while fenced, then unblocks after fence removal", async () => {
    const fenceFile = createFenceFile();
    const writeFence = createDocumentWriteFence(fenceFile);
    const state = await materializeRoomDocument({
      materializationId: "00000000-0000-4000-8000-000000000091",
      schemaVersion: 1,
      sourceKind: "plain_text",
      sourceBytes: Buffer.from("Before"),
    });
    const bodies = new MemoryDocumentBodies();
    bodies.put(state, { documentId });
    const app = createDocumentRuntimeApp({
      computation,
      teamHubToken,
      writeFence,
      changes: new DocumentChangeCoordinator({
        durability: documentDurability(bodies),
        ordering: new DocumentOrderingQueue(),
        bodies,
        getResidentDocument: () => undefined,
      }),
    });

    const applyBody = JSON.stringify({
      operation_id: "document_change_fence_01",
      actor_id: "actor_agent_01",
      change: {
        kind: "semantic",
        schema_version: "blocknote-semantic-v1",
        current_title: "Before",
        allowed_document_asset_ids: [],
        operations: [{ kind: "set_title", title: "After" }],
      },
    });
    const postApply = () =>
      app.request(`/internal/v1/documents/${documentId}/apply`, {
        method: "POST",
        headers: {
          authorization: `Bearer ${teamHubToken}`,
          "content-type": "application/json",
        },
        body: applyBody,
      });

    expect((await app.request("/healthz")).status).toBe(200);
    expect((await app.request("/healthz", { method: "HEAD" })).status).toBe(
      200,
    );

    const fencedReady = await app.request("/readyz");
    expect(fencedReady.status).toBe(503);
    expect(fencedReady.headers.get("retry-after")).toBe(
      WRITE_FENCE_RETRY_AFTER_SECONDS,
    );

    const fencedApply = await postApply();
    expect(fencedApply.status).toBe(503);
    expect(fencedApply.headers.get("retry-after")).toBe(
      WRITE_FENCE_RETRY_AFTER_SECONDS,
    );
    await expect(fencedApply.json()).resolves.toEqual({
      code: "runtime_unavailable",
      message: WRITE_FENCE_ERROR_MESSAGE,
      retryable: true,
      retry_after_ms: WRITE_FENCE_RETRY_AFTER_MS,
    });
    expect(bodies.saves).toHaveLength(0);

    unlinkSync(fenceFile);

    expect((await app.request("/readyz")).status).toBe(200);
    const unfencedApply = await postApply();
    expect(unfencedApply.status).toBe(200);
    await expect(unfencedApply.json()).resolves.toMatchObject({
      status: "applied",
      seq: 1,
      title: "After",
    });
    expect(bodies.saves).toHaveLength(1);
  });

  it("maps mid-flight WriteFenceActiveError from body save to 503 with Retry-After", async () => {
    const state = await materializeRoomDocument({
      materializationId: "00000000-0000-4000-8000-000000000092",
      schemaVersion: 1,
      sourceKind: "plain_text",
      sourceBytes: Buffer.from("Before"),
    });
    const bodies = new MemoryDocumentBodies();
    bodies.put(state, { documentId });
    bodies.beforeSave = () => {
      throw new WriteFenceActiveError();
    };
    const app = createDocumentRuntimeApp({
      computation,
      teamHubToken,
      changes: new DocumentChangeCoordinator({
        durability: documentDurability(bodies),
        ordering: new DocumentOrderingQueue(),
        bodies,
        getResidentDocument: () => undefined,
      }),
    });

    const response = await app.request(
      `/internal/v1/documents/${documentId}/apply`,
      {
        method: "POST",
        headers: {
          authorization: `Bearer ${teamHubToken}`,
          "content-type": "application/json",
        },
        body: JSON.stringify({
          operation_id: "document_change_fence_midflight",
          actor_id: "actor_agent_01",
          change: {
            kind: "semantic",
            schema_version: "blocknote-semantic-v1",
            current_title: "Before",
            allowed_document_asset_ids: [],
            operations: [{ kind: "set_title", title: "After" }],
          },
        }),
      },
    );

    expect(response.status).toBe(503);
    expect(response.headers.get("retry-after")).toBe(
      WRITE_FENCE_RETRY_AFTER_SECONDS,
    );
    await expect(response.json()).resolves.toEqual({
      code: "runtime_unavailable",
      message: WRITE_FENCE_ERROR_MESSAGE,
      retryable: true,
      retry_after_ms: WRITE_FENCE_RETRY_AFTER_MS,
    });
    expect(bodies.rows.get(documentId)!.seq).toBe(0);
  });
});

describe("Document Runtime WebSocket write fence", () => {
  it("rejects WS upgrades with HTTP 503 while fenced with zero DB reads/writes/ACKs, then allows edits and Durable ACK once removed", async () => {
    const fenceFile = createFenceFile();
    const writeFence = createDocumentWriteFence(fenceFile);
    const { bodies } = await memoryBodies();
    const realtime = await startRealtimeServer(bodies, { writeFence });
    try {
      const upgrade = await requestUpgrade(realtime.address.port);
      expect(upgrade.statusCode).toBe(503);
      expect(upgrade.retryAfter).toBe(WRITE_FENCE_RETRY_AFTER_SECONDS);
      expect(JSON.parse(upgrade.body)).toEqual({
        code: "runtime_unavailable",
        message: WRITE_FENCE_ERROR_MESSAGE,
        retryable: true,
        retry_after_ms: WRITE_FENCE_RETRY_AFTER_MS,
      });
      expect(bodies.loads).toEqual([]);
      expect(bodies.saves).toEqual([]);

      unlinkSync(fenceFile);

      const acks: Array<{ type: string; head?: { persisted_seq: number } }> =
        [];
      const client = await connectRealtimeClient({
        token: "editor_after_fence",
        url: wsUrl(realtime.address),
        onStateless: (payload) => {
          acks.push(
            JSON.parse(payload) as {
              type: string;
              head?: { persisted_seq: number };
            },
          );
        },
      });
      try {
        appendToFirstText(client.document, " saved");
        await vi.waitFor(() => {
          expect(bodies.saves).toHaveLength(1);
          expect(
            acks.some(
              (ack) =>
                ack.type === "durability_ack" && ack.head?.persisted_seq === 1,
            ),
          ).toBe(true);
        });
      } finally {
        client.provider.destroy();
      }
    } finally {
      await realtime.destroy();
    }
  });

  it("blocks edits and emits no Durable ACK if the write fence appears on an already-connected WS client", async () => {
    const dir = mkdtempSync(join(tmpdir(), "doc-write-fence-live-"));
    tempDirs.push(dir);
    const fenceFile = join(dir, "upgrade-write-fence");
    const writeFence = createDocumentWriteFence(fenceFile);
    const { bodies } = await memoryBodies();
    const realtime = await startRealtimeServer(bodies, { writeFence });
    const acks: Array<{ type: string; head?: { persisted_seq: number } }> = [];
    const closeEvents: Array<{ code: number; reason: string }> = [];
    const client = await connectRealtimeClient({
      token: "editor_preconnected",
      url: wsUrl(realtime.address),
      onStateless: (payload) => {
        acks.push(
          JSON.parse(payload) as {
            type: string;
            head?: { persisted_seq: number };
          },
        );
      },
      onClose: (event) => closeEvents.push(event),
    });
    try {
      await vi.waitFor(() => {
        expect(acks).toHaveLength(1);
      });
      writeFileSync(fenceFile, "1", "utf8");
      appendToFirstText(client.document, " must not persist");
      await vi.waitFor(() => {
        expect(closeEvents.length).toBeGreaterThan(0);
      });
      expect(bodies.saves).toHaveLength(0);
      expect(
        acks.some(
          (ack) =>
            ack.type === "durability_ack" && (ack.head?.persisted_seq ?? 0) > 0,
        ),
      ).toBe(false);
    } finally {
      client.provider.destroy();
      await realtime.destroy();
    }
  });
});

describe("Document body store write fence deferral", () => {
  it("rejects body saves and defers recordUnrecordedPoints and idle history-point DB writes until fence removal", async () => {
    const fenceFile = createFenceFile();
    const writeFence = createDocumentWriteFence(fenceFile);
    const { sql, statements } = scriptedSql([
      [{ document_id: "document_idle", unrecorded_age_ms: "45000" }],
      [{ point: "document_revision_idle", wait_ms: "0" }],
      [{ seq: "5" }],
    ]);
    const rules = { idleAfterMs: 30_000, continuousAfterMs: 300_000 };
    const store = documentBodyStore(sql, rules, () => Date.now(), {
      writeFence,
      writeFencePollIntervalMs: 10,
    });
    const abort = new AbortController();
    const deferred: string[] = [];
    let recordedCount = -1;

    try {
      await expect(store.save(sampleSave)).rejects.toThrow(
        WriteFenceActiveError,
      );
      expect(statements).toEqual([]);

      const startupTask = runAfterWriteFenceClears({
        writeFence,
        signal: abort.signal,
        pollIntervalMs: 10,
        onDeferred: (file) => deferred.push(file),
        run: async () => {
          recordedCount = await store.recordUnrecordedPoints();
        },
      });

      await new Promise((resolve) => setTimeout(resolve, 40));
      expect(deferred).toEqual([fenceFile]);
      expect(recordedCount).toBe(-1);
      expect(statements).toEqual([]);

      unlinkSync(fenceFile);

      await expect(startupTask).resolves.toBe(true);
      expect(recordedCount).toBe(1);
      await vi.waitFor(() => {
        expect(statements).toHaveLength(2);
      });
      expect(statements[0]).toContain("cardinality(body.last_editor_ids)>0");
      expect(statements[1]).toContain("record_document_history_point");

      await expect(store.save(sampleSave)).resolves.toEqual({
        kind: "saved",
        seq: 5,
      });
    } finally {
      abort.abort();
      await store.close();
    }
  });

  it("defers an armed idle history-point timer while fenced and fires once the fence is removed", async () => {
    const dir = mkdtempSync(join(tmpdir(), "doc-write-fence-idle-"));
    tempDirs.push(dir);
    const fenceFile = join(dir, "upgrade-write-fence");
    const writeFence = createDocumentWriteFence(fenceFile);
    const { sql, statements } = scriptedSql([
      [
        {
          permission_count: "1",
          seq: "4",
          state: Buffer.from([1]),
          state_vector: Buffer.from([2]),
          asset_ids: [],
          thread_ids: [],
          point_age_ms: "600000",
          unrecorded_age_ms: "29990",
        },
      ],
      [{ point: "document_revision_idle", wait_ms: "0" }],
    ]);
    const rules = { idleAfterMs: 30_000, continuousAfterMs: 300_000 };
    const store = documentBodyStore(sql, rules, () => Date.now(), {
      writeFence,
      writeFencePollIntervalMs: 10,
    });
    try {
      writeFileSync(fenceFile, "1", "utf8");
      await store.load("document_fence_idle");
      expect(statements).toHaveLength(1);

      // The 10 ms idle timer fires while the fence exists and must NOT write.
      await new Promise((resolve) => setTimeout(resolve, 50));
      expect(statements).toHaveLength(1);

      // Removing the fence releases the deferred idle point write.
      unlinkSync(fenceFile);
      await vi.waitFor(() => {
        expect(statements).toHaveLength(2);
      });
      expect(statements[1]).toContain("record_document_history_point");
    } finally {
      await store.close();
    }
  });

  it("cancels deferred startup and idle waiters cleanly on abort/close without executing SQL", async () => {
    const fenceFile = createFenceFile();
    const writeFence = createDocumentWriteFence(fenceFile);
    const { sql, statements } = scriptedSql([
      [
        {
          permission_count: "1",
          seq: "4",
          state: Buffer.from([1]),
          state_vector: Buffer.from([2]),
          asset_ids: [],
          thread_ids: [],
          point_age_ms: "600000",
          unrecorded_age_ms: "45000",
        },
      ],
    ]);
    const rules = { idleAfterMs: 30_000, continuousAfterMs: 300_000 };
    const store = documentBodyStore(sql, rules, () => Date.now(), {
      writeFence,
      writeFencePollIntervalMs: 10,
    });
    const abort = new AbortController();
    let ranStartup = false;

    const startupTask = runAfterWriteFenceClears({
      writeFence,
      signal: abort.signal,
      pollIntervalMs: 10,
      run: async () => {
        ranStartup = true;
      },
    });
    await store.load("document_fence_close");
    await new Promise((resolve) => setTimeout(resolve, 30));

    abort.abort();
    await store.close();
    await expect(startupTask).resolves.toBe(false);
    expect(ranStartup).toBe(false);

    unlinkSync(fenceFile);
    await new Promise((resolve) => setTimeout(resolve, 40));
    expect(statements).toHaveLength(1);
  });
});

describe("Document Runtime worker thread write fence", () => {
  it("rejects WS upgrades and HTTP writes while TEAMHUB_WRITE_FENCE_FILE exists and drains cleanly", async () => {
    const fenceFile = createFenceFile();
    const { port, role } = await startWorkerWithFence(fenceFile);
    try {
      const health = await fetch(`http://127.0.0.1:${port}/healthz`);
      expect(health.status).toBe(200);

      const ready = await fetch(`http://127.0.0.1:${port}/readyz`);
      expect(ready.status).toBe(503);
      expect(ready.headers.get("retry-after")).toBe(
        WRITE_FENCE_RETRY_AFTER_SECONDS,
      );

      const apply = await fetch(
        `http://127.0.0.1:${port}/internal/v1/documents/document_1/apply`,
        {
          method: "POST",
          headers: { "content-type": "application/json" },
          body: "{}",
        },
      );
      expect(apply.status).toBe(503);
      expect(apply.headers.get("retry-after")).toBe(
        WRITE_FENCE_RETRY_AFTER_SECONDS,
      );

      const upgrade = await requestUpgrade(port);
      expect(upgrade.statusCode).toBe(503);
      expect(upgrade.retryAfter).toBe(WRITE_FENCE_RETRY_AFTER_SECONDS);

      unlinkSync(fenceFile);
      await vi.waitFor(async () => {
        const readyAfter = await fetch(`http://127.0.0.1:${port}/readyz`);
        expect(readyAfter.status).toBe(200);
      });
      const upgradeAfter = await requestUpgrade(port);
      expect(upgradeAfter.statusCode).toBe(101);
    } finally {
      await role.stop();
    }
  }, 15_000);

  it("shuts down cleanly while the write fence is still active", async () => {
    const fenceFile = createFenceFile();
    const { port, role } = await startWorkerWithFence(fenceFile);
    try {
      const ready = await fetch(`http://127.0.0.1:${port}/readyz`);
      expect(ready.status).toBe(503);
    } finally {
      await role.stop();
    }
  }, 15_000);
});
