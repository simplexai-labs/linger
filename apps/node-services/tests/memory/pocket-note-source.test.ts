import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { agentWorkspaceRoot } from "../../src/memory/paths.js";
import { stagePocketNote } from "../../src/memory/pocket-note-source.js";
import {
  listRawSourcesForAgent,
  withdrawPocketNoteSource,
} from "../../src/memory/search/source-store.js";
import { MemoryChunkIndex } from "../../src/memory/chunk-index.js";

const date = "2026-10-01";
const subject = {
  agentManagementId: "agent_alice",
  memorySubjectKey: "agent_alice",
  representedHumanActorId: "actor_alice",
  tenantId: "tenant_acme",
};

describe("Pocket Note Raw source", () => {
  let root: string;
  let anchor: string;
  beforeEach(async () => {
    root = await fs.mkdtemp(path.join(os.tmpdir(), "pocket-note-source-"));
    anchor = path.join(
      root,
      subject.memorySubjectKey,
      "memory-state/evidence",
      date,
      "sessions/pocket-note.md",
    );
  });
  afterEach(async () => {
    vi.restoreAllMocks();
    await fs.rm(root, { recursive: true, force: true });
  });

  it("stages the day's note as current Raw evidence", async () => {
    await expect(
      stagePocketNote(root, subject, date, async () => "first draft"),
    ).resolves.toBe(true);
    await expect(
      stagePocketNote(root, subject, date, async () => "  buy milk\n"),
    ).resolves.toBe(true);

    expect(await fs.readFile(anchor, "utf8")).toContain(
      "source_kind: pocket_note",
    );
    const sources = await listRawSourcesForAgent(
      agentWorkspaceRoot(root, subject.agentManagementId),
      subject.agentManagementId,
    );
    expect(sources).toHaveLength(1);
    expect(sources[0]).toMatchObject({
      date,
      identity: {
        agent_id: "agent_alice",
        tenant_id: "tenant_acme",
        user_artifact_owner_actor_id: "actor_alice",
      },
      originKind: "pocket_note",
      // Not a Room or recording Session, so never a Wiki Session source.
      sourceKind: "pocket_note",
      sourceUri: `teamhub://pocket-notes/${date}`,
    });
    const rawDirectory = path.join(
      root,
      subject.agentManagementId,
      "memory-state/raw/2026/10/01/pocket-note",
    );
    const snapshots = (await fs.readdir(rawDirectory)).filter(
      (name) => name !== "manifest.json",
    );
    expect(snapshots).toHaveLength(1);
    expect(
      await fs.readFile(path.join(rawDirectory, snapshots[0]!), "utf8"),
    ).toBe("buy milk");
  });

  it("withdraws the Session when the page is empty and skips failures", async () => {
    const stderr = vi
      .spyOn(process.stderr, "write")
      .mockImplementation(() => true);
    await stagePocketNote(root, subject, date, async () => "keep me");

    await expect(
      stagePocketNote(root, subject, date, async () => {
        throw new Error("TeamHub database unavailable");
      }),
    ).resolves.toBe(false);
    expect(await fs.readFile(anchor, "utf8")).toContain("keep me");
    expect(
      await listRawSourcesForAgent(
        agentWorkspaceRoot(root, subject.agentManagementId),
        subject.agentManagementId,
      ),
    ).toHaveLength(1);
    expect(stderr).toHaveBeenCalledWith(
      expect.stringContaining("memory.pocket_note_skipped"),
    );

    await expect(
      stagePocketNote(root, subject, date, async () => undefined),
    ).resolves.toBe(false);
    await expect(fs.access(anchor)).rejects.toThrow();
    await expect(
      stagePocketNote(root, subject, date, async () => "   "),
    ).resolves.toBe(false);
  });

  it.each([undefined, "   "])(
    "does not leave an unindexable Raw projection after withdrawal (%j)",
    async (empty) => {
      await stagePocketNote(root, subject, date, async () => "old draft");
      await stagePocketNote(root, subject, date, async () => empty);

      const sql = vi.fn().mockResolvedValue([]);
      const index = new MemoryChunkIndex({ dataRoot: root, sql: sql as never });
      try {
        await expect(
          index.syncRawSources(subject.agentManagementId),
        ).resolves.toBe(0);
        expect(
          await listRawSourcesForAgent(
            agentWorkspaceRoot(root, subject.agentManagementId),
            subject.agentManagementId,
          ),
        ).toEqual([]);
      } finally {
        await index.close();
      }
    },
  );

  it("withdraws only the selected local note projection", async () => {
    const otherDate = "2026-09-30";
    const otherSubject = {
      ...subject,
      agentManagementId: "agent_bob",
      memorySubjectKey: "agent_bob",
      representedHumanActorId: "actor_bob",
    };
    await stagePocketNote(root, subject, date, async () => "old draft");
    await stagePocketNote(root, subject, otherDate, async () => "past note");
    await stagePocketNote(root, otherSubject, date, async () => "other owner");

    await stagePocketNote(root, subject, date, async () => undefined);

    expect(
      (
        await listRawSourcesForAgent(
          agentWorkspaceRoot(root, subject.agentManagementId),
          subject.agentManagementId,
        )
      ).map((source) => source.date),
    ).toEqual([otherDate]);
    expect(
      await listRawSourcesForAgent(
        agentWorkspaceRoot(root, otherSubject.agentManagementId),
        otherSubject.agentManagementId,
      ),
    ).toHaveLength(1);
  });
  it.each([
    { scope: "tenant", other: { ...subject, tenantId: "tenant_other" } },
    {
      scope: "owner",
      other: { ...subject, representedHumanActorId: "actor_other" },
    },
  ])(
    "keeps the same Agent's note when the $scope does not match",
    async ({ other }) => {
      const stderr = vi
        .spyOn(process.stderr, "write")
        .mockImplementation(() => true);
      await expect(
        stagePocketNote(
          root,
          subject,
          date,
          async () => "keep the owner's note",
        ),
      ).resolves.toBe(true);
      const anchorBefore = await fs.readFile(anchor, "utf8");
      const workspace = agentWorkspaceRoot(root, subject.agentManagementId);
      const rawBefore = await listRawSourcesForAgent(
        workspace,
        subject.agentManagementId,
      );
      expect(rawBefore).toHaveLength(1);

      await expect(withdrawPocketNoteSource(root, other, date)).rejects.toThrow(
        "Invalid Pocket Note source destination identity",
      );
      await expect(
        stagePocketNote(root, other, date, async () => undefined),
      ).resolves.toBe(false);

      expect(await fs.readFile(anchor, "utf8")).toBe(anchorBefore);
      expect(
        await listRawSourcesForAgent(workspace, subject.agentManagementId),
      ).toEqual(rawBefore);
      expect(stderr).toHaveBeenCalledWith(
        expect.stringContaining("memory.pocket_note_skipped"),
      );
    },
  );
});
