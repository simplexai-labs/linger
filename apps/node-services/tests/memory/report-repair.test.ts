import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import type postgres from "postgres";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  collapsedReportResources,
  type CollapsedReport,
} from "../../src/memory/collapsed-report.js";
import { renderDailyReport } from "../../src/memory/daily-report.js";
import { setMemoryModelCall } from "../../src/memory/llm.js";
import { parseMemoryMarkdown } from "../../src/memory/markdown.js";
import { memoryFilePath } from "../../src/memory/paths.js";
import * as notes from "../../src/memory/pocket-note-source.js";
import { reportRepairHandler } from "../../src/memory/report-repair.js";
import { MemoryScheduler } from "../../src/memory/scheduler.js";
import { renderWeeklyReport } from "../../src/memory/weekly-report.js";
import { WikiIndex } from "../../src/memory/wiki-index.js";
import {
  ModelCallError,
  type ModelCallRequest,
} from "../../src/runtime-model-call.js";
import { stubModelCall } from "../model-call-stub.js";

const key = "agent_alice";
const subject = {
  tenantId: "tenant_1",
  agentManagementId: key,
  agentActorId: key,
  agentDisplayName: "Another Me",
  representedHumanActorId: "alice",
  representedHumanDisplayName: "Alice",
  representedHumanAccountId: "owner",
  memorySubjectKey: key,
};
const date = "2026-12-25";
const week = "2026-12-21";
const now = new Date("2026-12-26T00:00:00Z");
const room = {
  title: "Chat",
  sourceRef: "room_a",
  resource: "teamhub://rooms/room_a/messages",
};
const daily = {
  title: "L",
  description: "L",
  source_refs: [room.sourceRef],
  daily_work: [{ topic: "L", text: "L" }],
  resolved_items: [],
  unresolved_items: [],
  tomorrow_focus: [],
  changes_compared_to_yesterday: [],
  pattern: [],
};
const weekly = {
  description: "W",
  source_refs: ["daily_" + date],
  closed_works: ["Z"],
  ongoing_works: [],
  open_works: [],
  big_change: [],
  work_intensity: "I",
  pattern: [],
};
const nextDaily = {
  ...daily,
  title: "Release",
  description: "Published a build.",
  daily_work: [{ topic: "Build", text: "Release ready [[source:room_a]]" }],
};
const nextWeekly = {
  ...weekly,
  description: "Completed a release.",
  closed_works: ["Published a build."],
  work_intensity: "One active day.",
};

function legacy(markdown: string) {
  return markdown.replace("by: linger-memory/2", "by: linger-memory/1");
}
function dayReport(day = date, report = daily) {
  return legacy(
    renderDailyReport(report, {
      date: day,
      memorySubjectKey: key,
      hasYesterdayBaseline: false,
      catalog: [room],
      now,
    }),
  );
}
function weekReport(report = weekly) {
  return legacy(
    renderWeeklyReport(report, {
      weekStart: week,
      memorySubjectKey: key,
      hasPreviousWeekly: false,
      catalog: [
        {
          title: "Daily " + date,
          resource: "memory://timeline/daily/" + date + ".md",
          sourceRef: "daily_" + date,
        },
      ],
      now,
    }),
  );
}
function detect(content: string, kind: CollapsedReport["kind"] = "daily") {
  return collapsedReportResources(
    kind,
    kind === "weekly" ? week : date,
    key,
    content,
    parseMemoryMarkdown(content).metadata,
  );
}

afterEach(() => {
  setMemoryModelCall(() => undefined);
  vi.restoreAllMocks();
});

describe("Legacy report recognition", () => {
  it("requires multiple collapsed model fields and accepts different Unicode code points", () => {
    expect(detect(dayReport())).toEqual([room.resource]);
    expect(detect(dayReport().replace("**L**: L", "**😀**: é"))).toBeDefined();
    expect(detect(weekReport(), "weekly")).toBeDefined();
    expect(
      detect(weekReport({ ...weekly, work_intensity: "Light" }), "weekly"),
    ).toBeUndefined();
    expect(
      detect(weekReport({ ...weekly, closed_works: [] }), "weekly"),
    ).toBeUndefined();
  });
  it("excludes normal, edited, sparse, unrelated and current reports", () => {
    const old = dayReport();
    for (const text of [
      dayReport(date, nextDaily),
      dayReport(date, { ...daily, daily_work: [] }),
      old.replace("description: L", "description: OK"),
      old.replace("title: L", "title: Release"),
      old.replace("**L**: L", "**L**: Release"),
      old.replace("## Pattern", "## Extra"),
      old.replace("status: stable", "status: draft"),
      old.replace("linger-memory/1", "linger-memory/2"),
      old.replace("linger-memory/1", "different"),
      old.replace(key, "agent_other"),
      old.replace("date: " + date, "date: 2026-12-24"),
      old.replace("None observed.", "A custom paragraph."),
      old + "\nPlease keep this note.\n",
      old.replace("status: stable", "status: stable\nreviewed: true"),
      old.replace("# L\n", "Editor's note.\n# L\n"),
      old.replace("  at:", "  modified:"),
      old.replace("[Chat]", "[Updated title]"),
    ])
      expect(detect(text)).toBeUndefined();
  });
});

async function fixture(cleanup: (fn: () => Promise<void>) => void) {
  const root = await fs.mkdtemp(path.join(os.tmpdir(), "report-repair-"));
  cleanup(() => fs.rm(root, { recursive: true, force: true }));
  const file = (kind: string, day: string) =>
    memoryFilePath(root, key, "timeline", kind, day + ".md");
  async function put(dest: string, content: string) {
    await fs.mkdir(path.dirname(dest), { recursive: true });
    await fs.writeFile(dest, content);
  }
  const evidence = (day: string) =>
    put(
      memoryFilePath(root, key, "evidence", day, "sessions", "room_a.md"),
      "---\ntype: Session Evidence\ntitle: Chat\nsources:\n  - resource: " +
        room.resource +
        "\n---\n\n# Chat\n\nPublished a build.",
    );
  await put(path.join(root, key, "memory-state/wiki-file-paths.json"), "[]");
  const dailyFile = file("daily", date),
    weeklyFile = file("weekly", week);
  await put(dailyFile, dayReport());
  const chunks = {
    indexDatabaseSource: vi.fn(async () => true),
    retireDatabaseSources: vi.fn(async () => 0),
  };
  const index = new WikiIndex(
    chunks,
    root,
    { baseUrl: "http://teamhub.test", token: "fixture" },
    {} as postgres.Sql,
    async () => [subject],
  );
  const scheduler = new MemoryScheduler(
    { concurrency: 1, timeZone: "UTC", weeklyDay: 1 },
    async () => {
      throw new Error("No calendar replay");
    },
  );
  const notify = vi.fn(async () => {});
  const controller = new AbortController();
  const runtime = { root, index, scheduler, notify, signal: controller.signal };
  const repair = reportRepairHandler(runtime);
  const scan = async (handler = repair) => {
    let job: Promise<void> | undefined;
    index.onCollapsedReports = (owner, targets) => {
      job = handler(owner, targets);
    };
    await index.reconcile();
    await job;
  };
  const call = vi.fn(async (request: ModelCallRequest) => ({
    model: "test",
    output: Object.hasOwn(
      request.outputSchema.properties as object,
      "closed_works",
    )
      ? nextWeekly
      : nextDaily,
  }));
  setMemoryModelCall(() => stubModelCall({ call }));
  return {
    file,
    put,
    dailyFile,
    weeklyFile,
    call,
    scan,
    evidence,
    notify,
    index,
    runtime,
    controller,
    chunks,
  };
}

describe("Report repair during reconciliation", () => {
  it("repairs in date order, indexes and notifies, without rewriting healthy reports or repeating after restart", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    const healthy = f.file("daily", "2026-12-24");
    await f.put(healthy, dayReport("2026-12-24", nextDaily));
    const otherWeek = f.file("weekly", "2026-12-14");
    const goodWeek = weekReport(nextWeekly)
      .replaceAll(week, "2026-12-14")
      .replaceAll(date, "2026-12-18");
    await f.put(otherWeek, goodWeek);
    const weekStat = await fs.stat(otherWeek);
    const stat = await fs.stat(healthy);
    await f.put(f.file("daily", "2026-12-26"), dayReport("2026-12-26"));
    await f.evidence(date);
    await f.evidence("2026-12-26");
    await f.put(f.weeklyFile, weekReport());
    await f.scan();
    expect(f.call).toHaveBeenCalledTimes(3);
    const inputs = f.call.mock.calls.map(([req]) => req.input);
    expect(inputs[0]).toContain(date);
    expect(inputs[1]).toContain("Release ready");
    expect(inputs[2]).toContain("Release ready");
    expect(inputs[2]).not.toContain("**L**: L");
    expect(await fs.readFile(f.dailyFile, "utf8")).toContain(
      "by: linger-memory/2",
    );
    expect(await fs.readFile(f.weeklyFile, "utf8")).toContain(
      nextWeekly.description,
    );
    expect(f.chunks.indexDatabaseSource).toHaveBeenCalledWith(
      expect.objectContaining({ date: week }),
      expect.stringContaining(nextWeekly.description),
    );
    expect(f.chunks.indexDatabaseSource).toHaveBeenCalledTimes(8);
    expect(f.chunks.retireDatabaseSources).toHaveBeenCalledTimes(2);
    expect(f.notify).toHaveBeenCalledTimes(3);
    expect(f.notify).toHaveBeenCalledWith(subject);
    await f.scan(reportRepairHandler(f.runtime));
    expect(f.call).toHaveBeenCalledTimes(3);
    expect(await fs.readFile(healthy, "utf8")).toBe(
      dayReport("2026-12-24", nextDaily),
    );
    expect((await fs.stat(healthy)).mtimeMs).toBe(stat.mtimeMs);
    expect(await fs.readFile(otherWeek, "utf8")).toBe(goodWeek);
    expect((await fs.stat(otherWeek)).mtimeMs).toBe(weekStat.mtimeMs);
  });
  it("preserves both reports while evidence is missing or the Daily fails validation and resumes after backoff", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    let clock = now.getTime();
    vi.spyOn(Date, "now").mockImplementation(() => clock);
    await f.put(f.weeklyFile, weekReport());
    await f.scan();
    expect(f.call).not.toHaveBeenCalled();
    await f.evidence(date);
    clock += 3_600_001;
    f.call.mockResolvedValueOnce({ model: "test", output: daily });
    await f.scan();
    await f.scan(reportRepairHandler(f.runtime));
    expect(f.call).toHaveBeenCalledTimes(1);
    expect(await fs.readFile(f.dailyFile, "utf8")).toBe(dayReport());
    expect(await fs.readFile(f.weeklyFile, "utf8")).toBe(weekReport());
    expect(f.notify).not.toHaveBeenCalled();
    clock += 300_001;
    await f.scan();
    expect(f.call).toHaveBeenCalledTimes(3);
    expect(f.notify).toHaveBeenCalledTimes(2);
  });
  it("omits a broken comparison when the preceding day cannot be repaired", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    const later = f.file("daily", "2026-12-26");
    await f.put(later, dayReport("2026-12-26"));
    await f.evidence("2026-12-26");
    await f.scan();
    expect(f.call).toHaveBeenCalledOnce();
    expect(
      JSON.parse(f.call.mock.calls[0]![0].input).previousDailyFiles,
    ).toEqual([]);
    expect(await fs.readFile(f.dailyFile, "utf8")).toBe(dayReport());
    expect(await fs.readFile(later, "utf8")).toContain(nextDaily.description);
  });
  it("skips rebuilds and never overwrites a file changed during generation", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    await f.evidence(date);
    f.index.indexHold = () => true;
    await f.scan();
    expect(f.call).not.toHaveBeenCalled();
    f.index.indexHold = () => false;
    f.call.mockImplementationOnce(async () => {
      await f.put(f.dailyFile, dayReport(date, nextDaily));
      return { model: "test", output: nextDaily };
    });
    await f.scan();
    expect(f.call).toHaveBeenCalledOnce();
    expect(await fs.readFile(f.dailyFile, "utf8")).toBe(
      dayReport(date, nextDaily),
    );
    expect(f.notify).not.toHaveBeenCalled();
  });
  it("requires the cited Pocket Note and uses its live text instead of a stale copy", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    let clock = now.getTime();
    vi.spyOn(Date, "now").mockImplementation(() => clock);
    const note = vi
      .spyOn(notes, "loadPocketNote")
      .mockResolvedValueOnce(undefined)
      .mockResolvedValue("Current note text");
    const noteReport = dayReport().replaceAll(
      room.resource,
      "teamhub://pocket-notes/" + date,
    );
    await f.put(f.dailyFile, noteReport);
    await f.put(
      memoryFilePath(
        f.runtime.root,
        key,
        "evidence",
        date,
        "sessions",
        "pocket-note.md",
      ),
      notes.pocketNoteSessionContent(date, "Stale note text"),
    );
    await f.scan();
    expect(f.call).not.toHaveBeenCalled();
    expect(await fs.readFile(f.dailyFile, "utf8")).toBe(noteReport);
    clock += 3_600_001;
    f.call.mockResolvedValueOnce({
      model: "test",
      output: {
        ...nextDaily,
        source_refs: ["pocket-note"],
        daily_work: [{ topic: "Release", text: "Published." }],
      },
    });
    await f.scan();
    expect(note).toHaveBeenCalledWith(subject, date);
    expect(f.call.mock.calls[0]![0].input).toContain("Current note text");
    expect(f.call.mock.calls[0]![0].input).not.toContain("Stale note text");
    expect(f.notify).toHaveBeenCalledOnce();
  });
  it("discards a candidate when the service stops and coalesces overlapping scans", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    await f.evidence(date);
    f.call.mockImplementationOnce(async () => {
      await f.scan();
      f.controller.abort();
      return { model: "test", output: nextDaily };
    });
    await f.scan();
    expect(f.call).toHaveBeenCalledOnce();
    expect(await fs.readFile(f.dailyFile, "utf8")).toBe(dayReport());
    expect(f.notify).not.toHaveBeenCalled();
  });
  it("never replays the model if the owner's stream cannot be notified", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    await f.evidence(date);
    f.notify.mockRejectedValueOnce(new Error("unavailable"));
    await f.scan();
    await f.scan(reportRepairHandler(f.runtime));
    expect(f.notify).toHaveBeenCalledOnce();
    expect(f.call).toHaveBeenCalledOnce();
    expect(await fs.readFile(f.dailyFile, "utf8")).toContain(
      nextDaily.description,
    );
  });
  it("limits unsuccessful attempts across restarts without counting an offline Computer", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    await f.evidence(date);
    let clock = now.getTime();
    vi.spyOn(Date, "now").mockImplementation(() => clock);
    f.call
      .mockRejectedValueOnce(new ModelCallError("computer_offline", "offline"))
      .mockRejectedValue(new Error("failed"));
    for (let i = 0; i < 6; i++) {
      await f.scan(reportRepairHandler(f.runtime));
      clock += 3_600_001;
    }
    expect(f.call).toHaveBeenCalledTimes(4);
    expect(await fs.readFile(f.dailyFile, "utf8")).toBe(dayReport());
    expect(f.notify).not.toHaveBeenCalled();
  });
});
