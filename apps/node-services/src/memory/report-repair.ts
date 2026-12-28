import fs from "node:fs/promises";
import path from "node:path";
import { isComputerOffline } from "../runtime-model-call.js";
import {
  collapsedReportResources,
  type CollapsedReport,
} from "./collapsed-report.js";
import {
  collectDaily,
  dailySourceCatalog,
  writeDailyReport,
} from "./daily-cli.js";
import {
  markMemoryChanged,
  readJsonFile,
  writeAtomicJsonFile,
} from "./fs-utils.js";
import { parseMemoryMarkdown } from "./markdown.js";
import { agentWorkspaceRoot, memoryFilePath } from "./paths.js";
import {
  loadPocketNote,
  pocketNoteSessionContent,
} from "./pocket-note-source.js";
import { weeklySourceCatalog } from "./report-source-references.js";
import { writeMemoryLog } from "./run-telemetry.js";
import type { MemoryScheduler } from "./scheduler.js";
import { contentHash } from "./search/source-store.js";
import {
  collectWeekly,
  hasCurrentWeekEvidence,
  writeWeeklyReport,
} from "./sync-runners.js";
import type { AnotherMeSubject, ExistingMemoryFile } from "./types.js";
import type { WikiIndex } from "./wiki-index.js";

const SHORT_RETRY_MS = 5 * 60_000;
const LONG_RETRY_MS = 60 * 60_000;

interface RepairRetry {
  hash: string;
  attempts: number;
  retryAt: number;
}

interface RepairRuntime {
  root: string;
  scheduler: Pick<MemoryScheduler, "enqueue">;
  index: Pick<WikiIndex, "indexReports" | "indexHold">;
  notify(subject: AnotherMeSubject): Promise<void>;
  signal: AbortSignal;
}

/** Reconciliation visits Dailies oldest first, then Weeklies. Yield the
 * subject lane between reports so normal calendar work can interleave. */
export function reportRepairHandler(runtime: RepairRuntime) {
  const running = new Set<string>();
  return async (subject: AnotherMeSubject, targets: CollapsedReport[]) => {
    const key = subject.memorySubjectKey;
    if (running.has(key)) return;
    running.add(key);
    try {
      for (const target of targets) {
        if (runtime.signal.aborted || runtime.index.indexHold(key)) return;
        await runtime.scheduler
          .enqueue(async () => {
            if (runtime.signal.aborted || runtime.index.indexHold(key)) return;
            await repairReport(runtime, subject, target);
          }, key)
          .catch(() =>
            writeMemoryLog(
              "memory.report_repair_failed",
              {
                memory_subject_key: key,
                collection: target.kind,
                date: target.date,
              },
              "ERROR",
            ),
          );
      }
    } finally {
      running.delete(key);
    }
  };
}

async function repairReport(
  runtime: RepairRuntime,
  subject: AnotherMeSubject,
  target: CollapsedReport,
) {
  const { root, signal } = runtime;
  const { kind, date, hash } = target;
  const key = subject.memorySubjectKey;
  const state = path.join(
    agentWorkspaceRoot(root, key),
    "memory-state",
    "report-repair-v2",
    kind + "-" + date + ".json",
  );
  const prior = await readJsonFile<RepairRetry>(state).catch(
    (error: NodeJS.ErrnoException) => {
      if (error.code !== "ENOENT") throw error;
      return undefined;
    },
  );
  const retry =
    prior?.hash === hash ? prior : { hash, attempts: 0, retryAt: 0 };
  if (retry.attempts >= 3 || Date.now() < retry.retryAt) return;
  const report = (base: string) =>
    memoryFilePath(base, key, "timeline", kind, date + ".md");
  const file = report(root);
  const unchanged = async () =>
    (await fs.lstat(file)).isFile() &&
    contentHash(await fs.readFile(file, "utf8")) === hash;
  if (!(await unchanged())) return;

  // Keep temporary prompts and candidates in the existing retention tree.
  // Only the final validated report crosses into the reader's directory.
  const work = path.join(root, "updates", kind, date, key);
  await fs.mkdir(work, { recursive: true });
  const staging = await fs.mkdtemp(path.join(work, "repair-"));
  const fields = { memory_subject_key: key, collection: kind, date };
  try {
    const result = await regenerate(root, staging, subject, target);
    if (signal.aborted || runtime.index.indexHold(key) || !(await unchanged()))
      return;
    if (result !== "written") {
      writeMemoryLog("memory.report_repair_waiting_for_evidence", fields);
      await writeAtomicJsonFile(state, {
        ...retry,
        retryAt:
          Date.now() +
          (result === "waiting_for_daily" ? SHORT_RETRY_MS : LONG_RETRY_MS),
      });
      return;
    }
    // The new generator version in the file is the durable success receipt.
    await fs.rename(report(staging), file);
  } catch (error) {
    if (signal.aborted) return;
    const attempts = retry.attempts + (isComputerOffline(error) ? 0 : 1);
    await writeAtomicJsonFile(state, {
      hash,
      attempts,
      retryAt: Date.now() + (attempts > 1 ? LONG_RETRY_MS : SHORT_RETRY_MS),
    });
    writeMemoryLog(
      "memory.report_repair_deferred",
      { ...fields, attempts, exhausted: attempts >= 3 },
      "ERROR",
    );
    return;
  } finally {
    await fs.rm(staging, { recursive: true, force: true });
  }
  // A missed hint or failed index must never replay a successful model call.
  await Promise.all([
    markMemoryChanged(root, key),
    runtime.index.indexReports(key, kind, date),
    fs.rm(state, { force: true }),
  ]);
  writeMemoryLog("memory.report_repaired", fields);
  await runtime
    .notify(subject)
    .catch(() =>
      writeMemoryLog("memory.report_repair_notify_failed", fields, "ERROR"),
    );
}

/** Use report-only writers. Replaying a night would also edit memory.md,
 * reconcile tracking items and run proactive work. */
async function regenerate(
  root: string,
  staging: string,
  subject: AnotherMeSubject,
  target: CollapsedReport,
): Promise<"written" | "missing" | "waiting_for_daily"> {
  const { kind, date, resources } = target;
  const key = subject.memorySubjectKey;
  const options = {
    date,
    memoryRoot: root,
    memorySubjectKey: key,
    concurrency: 1,
    subject,
  };
  const covers = (catalog: { resource: string }[]) =>
    resources.every((resource) =>
      catalog.some((item) => item.resource === resource),
    );
  const collapsed = (file: ExistingMemoryFile) =>
    collapsedReportResources(
      file.path.includes("/timeline/daily/") ? "daily" : "weekly",
      path.basename(file.path, ".md"),
      key,
      file.content,
      parseMemoryMarkdown(file.content).metadata,
    );
  if (kind === "daily") {
    const collection = await collectDaily(options, false);
    const notePath = "teamhub://pocket-notes/" + date;
    if (resources.includes(notePath)) {
      const note = (await loadPocketNote(subject, date))?.trim();
      if (!note) return "missing";
      collection.sessionFiles.push({
        path: notePath,
        content: pocketNoteSessionContent(date, note),
      });
    }
    if (!covers(dailySourceCatalog(collection.sessionFiles))) return "missing";
    // Yesterday is optional. Never use a failed repair as a comparison.
    collection.previousDailyFiles = collection.previousDailyFiles.filter(
      (file) => !collapsed(file),
    );
    const output = await writeDailyReport(
      { ...options, memoryRoot: staging },
      collection,
    );
    return output ? "written" : "missing";
  }
  const collection = await collectWeekly({ ...options, weekStart: date }, key);
  // Current-week Dailies are primary evidence. An uncited previous
  // Weekly is an optional baseline and can be omitted like yesterday.
  const usable: ExistingMemoryFile[] = [];
  for (const file of collection.existingMemoryFiles) {
    if (!collapsed(file)) usable.push(file);
    else if (file.path.includes("/timeline/daily/")) return "waiting_for_daily";
  }
  collection.existingMemoryFiles = usable;
  if (
    !hasCurrentWeekEvidence(collection) ||
    !covers(weeklySourceCatalog(collection))
  )
    return "missing";
  const output = await writeWeeklyReport(
    "run",
    { ...options, weekStart: date, memoryRoot: staging },
    subject,
    collection,
  );
  return output ? "written" : "missing";
}
