import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, expect, it, vi } from "vitest";
import { FlashbackService } from "../../src/memory/flashback/service.js";

const roots: string[] = [];
const now = new Date("2026-10-06T08:00:00Z");
const previous = [
  { episode: "daily/2026-10-01", roomId: "room_1", at: now.toISOString() },
];
const request = {
  tenant_id: "tenant_1",
  owner_actor_id: "human_1",
  room_id: "room_1",
  text: "What happened?",
};
const record = {
  ...request,
  episode: "daily/2026-10-02",
  cue_id: "projects/atlas",
};

afterEach(async () => {
  vi.restoreAllMocks();
  await Promise.all(
    roots
      .splice(0)
      .map((root) => fs.rm(root, { recursive: true, force: true })),
  );
});

async function fixture() {
  const root = await fs.mkdtemp(path.join(os.tmpdir(), "flashback-history-"));
  roots.push(root);
  const history = path.join(
    root,
    "agent_1",
    "memory",
    "flashback-history.json",
  );
  await fs.mkdir(path.dirname(history), { recursive: true });
  await fs.writeFile(history, JSON.stringify(previous));
  const service = new FlashbackService(root, {
    now: () => now,
    loadSubjects: async () => [
      {
        tenantId: "tenant_1",
        agentManagementId: "agent_1",
        memorySubjectKey: "agent_1",
        representedHumanActorId: "human_1",
      },
    ],
    readRevision: async () => "wiki-r1",
    readWiki: async () => ({
      revision: "wiki-r1",
      pages: [
        {
          key: "projects/atlas.md",
          title: "Atlas",
          content: "# Atlas",
          metadata: {},
        },
      ],
    }),
    readDailyRevision: async () => undefined,
    readDailies: async () => ({ reports: [] }),
  });
  return { history, service };
}

it("keeps the recorded cooldown visible while the next history write is incomplete", async () => {
  const { history, service } = await fixture();
  const started = deferred();
  const finish = deferred();
  const writeFile = fs.writeFile;
  vi.spyOn(fs, "writeFile").mockImplementation(async (file, data, options) => {
    if (typeof file !== "string" || !file.startsWith(history))
      return writeFile(file, data, options);
    if (typeof data !== "string") throw new Error("Expected JSON text");
    const handle = await fs.open(file, "w", 0o600);
    try {
      await handle.writeFile(data.slice(0, 1));
      started.resolve();
      await finish.promise;
      await handle.writeFile(data.slice(1));
    } finally {
      await handle.close();
    }
  });
  const pending = service.record(record);
  try {
    await started.promise;
    const result = await service.suggest(request);
    finish.resolve();
    await pending;
    expect(result).toEqual({ reason: "room_cooldown" });
    expect(JSON.parse(await fs.readFile(history, "utf8"))).toHaveLength(2);
  } finally {
    finish.resolve();
    await pending;
  }
});

function deferred() {
  let resolve!: () => void;
  const promise = new Promise<void>((done) => {
    resolve = done;
  });
  return { promise, resolve };
}

it("preserves previous usage and removes staging files when a history write fails", async () => {
  const { history, service } = await fixture();
  const failure = new Error("disk write failed");
  const writeFile = fs.writeFile;
  vi.spyOn(fs, "writeFile").mockImplementation(async (file, data, options) => {
    if (typeof file !== "string" || !file.startsWith(history))
      return writeFile(file, data, options);
    await writeFile(file, "[");
    throw failure;
  });
  await expect(service.record(record)).rejects.toBe(failure);
  expect(JSON.parse(await fs.readFile(history, "utf8"))).toEqual(previous);
  expect(await fs.readdir(path.dirname(history))).toEqual([
    "flashback-history.json",
  ]);
  await expect(service.suggest(request)).resolves.toEqual({
    reason: "room_cooldown",
  });
});
