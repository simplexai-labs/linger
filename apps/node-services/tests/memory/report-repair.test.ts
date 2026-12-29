import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { collapsedReportResources } from "../../src/memory/collapsed-report.js";
import {
  renderDailyReport,
  type DailyReportOutput,
} from "../../src/memory/daily-report.js";
import { setMemoryModelCall } from "../../src/memory/llm.js";
import { memoryFilePath } from "../../src/memory/paths.js";
import * as notes from "../../src/memory/pocket-note-source.js";
import { migrateCollapsedReports } from "../../src/memory/report-repair.js";
import { memoryLogger } from "../../src/memory/run-telemetry.js";
import { MemoryScheduler } from "../../src/memory/scheduler.js";
import { contentHash } from "../../src/memory/search/source-store.js";
import { renderWeeklyReport } from "../../src/memory/weekly-report.js";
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
const previousWeek = "2026-12-14";
const baselineRef = "previous_week_" + previousWeek;
const now = new Date("2026-12-26T00:00:00Z");
const room = {
  title: "Chat",
  sourceRef: "room_a",
  resource: "teamhub://rooms/room_a/messages",
};
const daily: DailyReportOutput = {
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
const sparseDaily = { ...daily, title: "1", description: "1", daily_work: [] };
const sparseWeekly = {
  ...weekly,
  description: "\u672c",
  closed_works: [],
  work_intensity: ".",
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

function dayReport(day = date, report = daily, source = room) {
  return renderDailyReport(report, {
    date: day,
    memorySubjectKey: key,
    hasYesterdayBaseline: false,
    catalog: [source],
    now,
  });
}
function weekReport(report = weekly) {
  return renderWeeklyReport(report, {
    weekStart: week,
    memorySubjectKey: key,
    hasPreviousWeekly: report.source_refs.includes(baselineRef),
    catalog: [
      {
        title: "Daily " + date,
        resource: "memory://timeline/daily/" + date + ".md",
        sourceRef: "daily_" + date,
      },
      {
        title: "Previous Weekly baseline " + previousWeek,
        resource: "memory://timeline/weekly/" + previousWeek + ".md",
        sourceRef: baselineRef,
      },
    ],
    now,
  });
}
function detect(content: string, kind: "daily" | "weekly" = "daily") {
  return collapsedReportResources(
    kind,
    kind === "weekly" ? week : date,
    key,
    content,
  );
}

afterEach(() => {
  setMemoryModelCall(() => undefined);
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("Legacy report recognition", () => {
  it("recognizes single-character prose even without list items", () => {
    expect(detect(dayReport())).toEqual([room.resource]);
    expect(detect(dayReport().replace("**L**: L", "**😀**: é"))).toBeDefined();
    expect(detect(weekReport(), "weekly")).toBeDefined();
    expect(detect(dayReport(date, sparseDaily))).toEqual([room.resource]);
    expect(detect(weekReport(sparseWeekly), "weekly")).toEqual([
      "memory://timeline/daily/" + date + ".md",
    ]);
  });
  it("recognizes a numeric summary with one or more single-character items", () => {
    const report = { ...sparseDaily, title: "2", description: "2" };
    expect(
      detect(dayReport(date, { ...report, resolved_items: ["\u7aef"] })),
    ).toBeDefined();
    expect(
      detect(
        dayReport(date, {
          ...report,
          daily_work: [
            { topic: "\u56fd", text: "X" },
            { topic: "A", text: "Y" },
          ],
          tomorrow_focus: [{ text: "L", suggested: true }],
        }),
      ),
    ).toBeDefined();
  });
  it("keeps heading-like lines inside generated source links", () => {
    const text = dayReport(date, sparseDaily, {
      ...room,
      title: "Planning\n## Notes",
    });
    expect(detect(text)).toEqual([room.resource]);
    expect(
      detect(text.replace("## Sources", "## Extra\n\n## Sources")),
    ).toBeUndefined();
    expect(detect(text.replace("## Notes]", "## Edited]"))).toBeUndefined();
  });
  it("excludes normal, edited and unknown reports, including quiet periods", () => {
    expect(
      detect(
        weekReport({ ...sparseWeekly, work_intensity: "Light" }),
        "weekly",
      ),
    ).toBeUndefined();
    expect(
      detect(
        weekReport({ ...sparseWeekly, description: "Quiet week." }),
        "weekly",
      ),
    ).toBeUndefined();
    const old = dayReport();
    for (const text of [
      dayReport(date, nextDaily),
      dayReport(date, { ...sparseDaily, description: "Quiet day." }),
      dayReport(date, { ...sparseDaily, title: "Break" }),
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
  const dailyFile = file("daily", date),
    weeklyFile = file("weekly", week);
  await put(dailyFile, dayReport());
  const scheduler = new MemoryScheduler(
    { concurrency: 1, timeZone: "UTC", weeklyDay: 1 },
    async () => {
      throw new Error("No calendar replay");
    },
  );
  const stateDir = path.join(root, key, "memory-state");
  const state = path.join(stateDir, "single-character-reports-v2.json");
  const pending = async () =>
    Object.keys(JSON.parse(await fs.readFile(state, "utf8"))).sort();
  const start = (signal = new AbortController().signal) =>
    migrateCollapsedReports(root, subject, scheduler, signal);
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
    legacyState: path.join(stateDir, "single-character-reports.json"),
    call,
    start,
    evidence,
    pending,
    scheduler,
  };
}

describe("One-time report migration", () => {
  it("rescans a completed inventory once and repairs the sparse Daily before its Weekly", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    await f.put(f.legacyState, "{}");
    await f.put(f.dailyFile, dayReport(date, sparseDaily));
    await f.put(f.weeklyFile, weekReport(sparseWeekly));
    await f.evidence(date);
    await f.start();
    expect(f.call).toHaveBeenCalledTimes(2);
    expect(f.call.mock.calls[1]![0].input).toContain("Release ready");
    expect(await fs.readFile(f.weeklyFile, "utf8")).toContain(
      nextWeekly.description,
    );
    expect(await f.pending()).toEqual([]);
    const readDir = vi.spyOn(fs, "readdir");
    await f.start();
    expect(readDir).not.toHaveBeenCalled();
    expect(f.call).toHaveBeenCalledTimes(2);
  });

  it("respects edits to pending reports across the inventory upgrade", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    await f.put(
      f.legacyState,
      JSON.stringify({ ["daily/" + date + ".md"]: contentHash(dayReport()) }),
    );
    const edited = dayReport().replace("**L**: L", "**X**: X");
    await f.put(f.dailyFile, edited);
    await f.evidence(date);
    await f.start();
    expect(f.call).not.toHaveBeenCalled();
    expect(await fs.readFile(f.dailyFile, "utf8")).toBe(edited);
    expect(await f.pending()).toEqual([]);
  });

  it("repairs Dailies before the Weekly and skips the inventory on every subsequent start", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    const healthy = f.file("daily", "2026-12-24");
    await f.put(healthy, dayReport("2026-12-24", nextDaily));
    const stat = await fs.stat(healthy);
    await f.put(f.file("daily", "2026-12-26"), dayReport("2026-12-26"));
    await f.evidence(date);
    await f.evidence("2026-12-26");
    await f.put(f.weeklyFile, weekReport());
    await f.start();
    expect(f.call).toHaveBeenCalledTimes(3);
    const inputs = f.call.mock.calls.map(([req]) => req.input);
    expect(inputs[1]).toContain("Release ready");
    expect(inputs[2]).toContain("Release ready");
    expect(inputs[2]).not.toContain("**L**: L");
    expect(await fs.readFile(f.dailyFile, "utf8")).toContain(
      nextDaily.description,
    );
    expect(await fs.readFile(f.weeklyFile, "utf8")).toContain(
      nextWeekly.description,
    );
    expect((await fs.stat(healthy)).mtimeMs).toBe(stat.mtimeMs);
    expect(await f.pending()).toEqual([]);
    const readDir = vi.spyOn(fs, "readdir");
    await f.start();
    await f.start();
    expect(readDir).not.toHaveBeenCalled();
    expect(f.call).toHaveBeenCalledTimes(3);
  });

  it("records a clean first scan and leaves later files outside this migration", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    await f.put(f.dailyFile, dayReport(date, nextDaily));
    await f.put(f.weeklyFile, weekReport(nextWeekly));
    const stat = await fs.stat(f.weeklyFile);
    await f.start();
    expect(await f.pending()).toEqual([]);
    expect((await fs.stat(f.weeklyFile)).mtimeMs).toBe(stat.mtimeMs);
    await f.put(f.dailyFile, dayReport());
    await f.evidence(date);
    const readDir = vi.spyOn(fs, "readdir");
    await f.start();
    expect(readDir).not.toHaveBeenCalled();
    expect(f.call).not.toHaveBeenCalled();
  });

  it("retries only the original pending files on restart, including a dependent Weekly", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    await f.put(f.weeklyFile, weekReport());
    await f.start();
    expect(f.call).not.toHaveBeenCalled();
    const targets = ["daily/" + date + ".md", "weekly/" + week + ".md"];
    expect(await f.pending()).toEqual(targets);
    await f.evidence(date);
    const extra = f.file("daily", "2026-12-14");
    await f.put(extra, dayReport("2026-12-14"));
    await f.evidence("2026-12-14");
    f.call.mockResolvedValueOnce({ model: "test", output: daily });
    const dirs = vi.spyOn(fs, "readdir");
    await f.start();
    expect(f.call).toHaveBeenCalledOnce();
    expect(await fs.readFile(f.dailyFile, "utf8")).toBe(dayReport());
    expect(await fs.readFile(f.weeklyFile, "utf8")).toBe(weekReport());
    expect(await f.pending()).toEqual(targets);
    await f.start();
    expect(f.call).toHaveBeenCalledTimes(3);
    expect(await f.pending()).toEqual([]);
    expect(await fs.readFile(extra, "utf8")).toBe(dayReport("2026-12-14"));
    expect(
      dirs.mock.calls.some(([dir]) => String(dir).includes("timeline")),
    ).toBe(false);
  });

  it.for(["collapsed", "missing"])(
    "repairs this week even when the cited previous Weekly is %s",
    async (baseline, { onTestFinished }) => {
      const f = await fixture(onTestFinished);
      await f.put(f.dailyFile, dayReport(date, nextDaily));
      const previous = f.file("weekly", previousWeek);
      if (baseline === "collapsed")
        await f.put(
          previous,
          weekReport()
            .replaceAll(week, previousWeek)
            .replaceAll(date, "2026-12-18"),
        );
      await f.put(
        f.weeklyFile,
        weekReport({
          ...weekly,
          source_refs: [...weekly.source_refs, baselineRef],
        }),
      );
      await f.start();
      expect(f.call).toHaveBeenCalledOnce();
      expect(f.call.mock.calls[0]![0].input).not.toContain(baselineRef);
      expect(await fs.readFile(f.weeklyFile, "utf8")).toContain(
        nextWeekly.description,
      );
      expect(await f.pending()).toEqual(
        baseline === "collapsed" ? ["weekly/" + previousWeek + ".md"] : [],
      );
    },
  );

  it("still requires a cited Daily even with other current-week evidence", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    await fs.unlink(f.dailyFile);
    const other = "2026-12-26";
    await f.put(f.file("daily", other), dayReport(other, nextDaily));
    await f.put(f.weeklyFile, weekReport());
    await f.start();
    expect(f.call).not.toHaveBeenCalled();
    expect(await f.pending()).toEqual(["weekly/" + week + ".md"]);
  });

  it("retires a report deleted during generation without restoring it or logging a failure", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    const log = vi.spyOn(memoryLogger(), "log");
    await f.evidence(date);
    f.call.mockImplementationOnce(async () => {
      await fs.unlink(f.dailyFile);
      return { model: "test", output: nextDaily };
    });
    await f.start();
    expect(f.call).toHaveBeenCalledOnce();
    await expect(fs.stat(f.dailyFile)).rejects.toMatchObject({
      code: "ENOENT",
    });
    expect(await f.pending()).toEqual([]);
    expect(log).not.toHaveBeenCalledWith(
      expect.anything(),
      "memory.report_repair_deferred",
      expect.anything(),
    );
  });

  it("resumes a repair interrupted by shutdown without logging a failure", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    await f.evidence(date);
    const log = vi.spyOn(memoryLogger(), "log");
    const controller = new AbortController();
    f.call.mockImplementationOnce(async () => {
      controller.abort();
      throw new DOMException("Model call interrupted", "AbortError");
    });
    await f.start(controller.signal);
    expect(log).not.toHaveBeenCalledWith(
      expect.anything(),
      "memory.report_repair_deferred",
      expect.anything(),
    );
    expect(await fs.readFile(f.dailyFile, "utf8")).toBe(dayReport());
    expect(await f.pending()).toEqual(["daily/" + date + ".md"]);
    await f.start();
    expect(await f.pending()).toEqual([]);
    expect(await fs.readFile(f.dailyFile, "utf8")).toContain(
      nextDaily.description,
    );
  });

  it("logs the repair error and keeps the original for the next start", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    const log = vi.spyOn(memoryLogger(), "log");
    const error = new Error("Generation failed");
    await f.evidence(date);
    f.call.mockRejectedValueOnce(error);
    await f.start();
    expect(log).toHaveBeenCalledWith(
      "error",
      "memory.report_repair_deferred",
      expect.objectContaining({ date, collection: "daily", error }),
    );
    expect(await f.pending()).toEqual(["daily/" + date + ".md"]);
    expect(await fs.readFile(f.dailyFile, "utf8")).toBe(dayReport());
  });

  it("keeps only the unfinished item and drops an edited file without regenerating it", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    await f.put(f.file("daily", "2026-12-26"), dayReport("2026-12-26"));
    await f.evidence("2026-12-26");
    await f.start();
    expect(
      JSON.parse(f.call.mock.calls[0]![0].input).previousDailyFiles,
    ).toEqual([]);
    expect(await f.pending()).toEqual(["daily/" + date + ".md"]);
    const edit = dayReport().replace("**L**: L", "**X**: X");
    await f.put(f.dailyFile, edit);
    await f.evidence(date);
    await f.start();
    expect(await f.pending()).toEqual([]);
    expect(await fs.readFile(f.dailyFile, "utf8")).toBe(edit);
    expect(f.call).toHaveBeenCalledOnce();
  });

  it("preserves the original during a rebuild, shutdown or concurrent edit", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    await f.evidence(date);
    vi.spyOn(f.scheduler, "rebuildHolds").mockReturnValueOnce(new Set([key]));
    await f.start();
    expect(f.call).not.toHaveBeenCalled();
    const controller = new AbortController();
    f.call.mockImplementationOnce(async () => {
      controller.abort();
      return { model: "test", output: nextDaily };
    });
    await f.start(controller.signal);
    expect(await fs.readFile(f.dailyFile, "utf8")).toBe(dayReport());
    expect(await f.pending()).toHaveLength(1);
    f.call.mockImplementationOnce(async () => {
      await f.put(f.dailyFile, "Concurrent edit");
      return { model: "test", output: nextDaily };
    });
    await f.start();
    expect(await fs.readFile(f.dailyFile, "utf8")).toBe("Concurrent edit");
    expect(await f.pending()).toEqual([]);
  });

  it("allows a late Computer connection once and never polls or retries in the same process", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    await f.evidence(date);
    const log = vi.spyOn(memoryLogger(), "log");
    const offline = new ModelCallError("computer_offline", "offline");
    const contextWindow = vi.fn().mockRejectedValueOnce(offline);
    f.call.mockRejectedValueOnce(offline);
    setMemoryModelCall(() => stubModelCall({ contextWindow, call: f.call }));
    vi.useFakeTimers();
    const first = f.start();
    await vi.waitFor(() => expect(contextWindow).toHaveBeenCalledOnce());
    expect(f.call).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(30_000);
    await first;
    expect(log).toHaveBeenCalledWith(
      "info",
      "memory.report_repair_deferred",
      expect.objectContaining({ error: offline, computer_offline: true }),
    );
    await vi.advanceTimersByTimeAsync(3_600_000);
    expect(f.call).toHaveBeenCalledOnce();
    expect(contextWindow).toHaveBeenCalledOnce();
    expect(await f.pending()).toHaveLength(1);
    await f.start();
    expect(await f.pending()).toEqual([]);
    await f.start();
    expect(contextWindow).toHaveBeenCalledTimes(2);
    expect(f.call).toHaveBeenCalledTimes(2);
  });

  it("requires the cited Pocket Note and uses the live page", async ({
    onTestFinished,
  }) => {
    const f = await fixture(onTestFinished);
    vi.spyOn(notes, "loadPocketNote")
      .mockResolvedValueOnce(undefined)
      .mockResolvedValue("Current note text");
    const original = dayReport().replaceAll(
      room.resource,
      "teamhub://pocket-notes/" + date,
    );
    await f.put(f.dailyFile, original);
    await f.start();
    expect(f.call).not.toHaveBeenCalled();
    expect(await fs.readFile(f.dailyFile, "utf8")).toBe(original);
    f.call.mockResolvedValueOnce({
      model: "test",
      output: {
        ...nextDaily,
        source_refs: ["pocket-note"],
        daily_work: [{ topic: "Release", text: "Published." }],
      },
    });
    await f.start();
    expect(f.call.mock.calls[0]![0].input).toContain("Current note text");
    expect(await f.pending()).toEqual([]);
  });
});
