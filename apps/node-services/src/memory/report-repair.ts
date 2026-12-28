import fs from "node:fs/promises";
import path from "node:path";
import { isNodeError, sleep } from "@linger/service-kit";
import { isComputerOffline } from "../runtime-model-call.js";
import { collapsedReportResources } from "./collapsed-report.js";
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
import { memoryContextWindow } from "./llm.js";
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

async function findReports(root: string, key: string) {
  const pending: Record<string, string> = {};
  for (const kind of ["daily", "weekly"] as const) {
    const dir = memoryFilePath(root, key, "timeline", kind);
    const files = await fs
      .readdir(dir, { withFileTypes: true })
      .catch((error: unknown) => {
        if (isNodeError(error, "ENOENT")) return [];
        throw error;
      });
    for (const file of files) {
      if (!file.isFile() || !/^\d{4}-\d{2}-\d{2}\.md$/u.test(file.name))
        continue;
      const content = await fs.readFile(path.join(dir, file.name), "utf8");
      if (collapsedReportResources(kind, file.name.slice(0, 10), key, content))
        pending[kind + "/" + file.name] = contentHash(content);
    }
  }
  return pending;
}

/** Run once at service startup for each subject. Absence means unscanned,
 * an empty object means complete. Persist the inventory before any model call. */
export async function migrateCollapsedReports(
  root: string,
  subject: AnotherMeSubject,
  scheduler: Pick<MemoryScheduler, "enqueue" | "rebuildHolds">,
  signal: AbortSignal,
) {
  const key = subject.memorySubjectKey;
  const paused = () => signal.aborted || scheduler.rebuildHolds().has(key);
  if (paused()) return;
  const state = path.join(
    agentWorkspaceRoot(root, key),
    "memory-state",
    "single-character-reports.json",
  );
  const pending = await readJsonFile<Record<string, string>>(state).catch(
    async (error: unknown) => {
      if (!isNodeError(error, "ENOENT")) throw error;
      const found = await findReports(root, key);
      await writeAtomicJsonFile(state, found);
      return found;
    },
  );
  const names = Object.keys(pending).sort();
  if (!names.length || paused()) return;

  // The desktop daemon can connect after the roles start. Give it a single
  // startup grace period before taking the subject's lane, without polling.
  await memoryContextWindow({
    tenantId: subject.tenantId,
    ownerActorId: subject.representedHumanActorId,
  }).catch((error: unknown) => {
    if (!isComputerOffline(error)) throw error;
    return sleep(30_000, signal);
  });

  // Lexical order puts Dailies before Weeklies, oldest first within each.
  for (const name of names) {
    if (paused()) return;
    const match = /^(daily|weekly)\/(\d{4}-\d{2}-\d{2})\.md$/u.exec(name);
    if (!match) continue;
    const kind = match[1] === "daily" ? "daily" : "weekly";
    const date = match[2]!;
    const report = (base: string) =>
      memoryFilePath(base, key, "timeline", kind, date + ".md");
    const file = report(root);
    const fields = { memory_subject_key: key, collection: kind, date };
    const done = await scheduler
      .enqueue(async () => {
        if (paused()) return false;
        const original = await fs.lstat(file).catch((error: unknown) => {
          if (!isNodeError(error, "ENOENT")) throw error;
          return undefined;
        });
        if (!original?.isFile()) return true;
        const content = await fs.readFile(file, "utf8");
        if (contentHash(content) !== pending[name]) return true;
        const resources = collapsedReportResources(kind, date, key, content);
        if (!resources) return true;

        const work = path.join(root, "updates", kind, date, key);
        await fs.mkdir(work, { recursive: true });
        const staging = await fs.mkdtemp(path.join(work, "repair-"));
        try {
          const written = await regenerate(
            root,
            staging,
            subject,
            kind,
            date,
            resources,
          );
          if (!written) return false;
          if (
            !(await fs.lstat(file)).isFile() ||
            (await fs.readFile(file, "utf8")) !== content
          )
            return true;
          if (paused()) return false;
          await fs.rename(report(staging), file);
          await markMemoryChanged(root, key);
          writeMemoryLog("memory.report_repaired", fields);
          return true;
        } finally {
          await fs.rm(staging, { recursive: true, force: true });
        }
      }, key)
      .catch(() => {
        writeMemoryLog("memory.report_repair_deferred", fields, "ERROR");
        return false;
      });
    if (done) {
      delete pending[name];
      await writeAtomicJsonFile(state, pending);
    }
  }
}

/** Use report-only writers. Replaying a night would also edit memory.md,
 * reconcile tracking items and run proactive work. */
async function regenerate(
  root: string,
  staging: string,
  subject: AnotherMeSubject,
  kind: "daily" | "weekly",
  date: string,
  resources: string[],
) {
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
    );
  if (kind === "daily") {
    const collection = await collectDaily(options, false);
    const notePath = "teamhub://pocket-notes/" + date;
    if (resources.includes(notePath)) {
      const note = (await loadPocketNote(subject, date))?.trim();
      if (!note) return;
      collection.sessionFiles.push({
        path: notePath,
        content: pocketNoteSessionContent(date, note),
      });
    }
    if (!covers(dailySourceCatalog(collection.sessionFiles))) return;
    // Yesterday is optional. Never use a failed repair as a comparison.
    collection.previousDailyFiles = collection.previousDailyFiles.filter(
      (file) => !collapsed(file),
    );
    return writeDailyReport({ ...options, memoryRoot: staging }, collection);
  }
  const collection = await collectWeekly({ ...options, weekStart: date }, key);
  // Current-week Dailies are primary evidence. An uncited previous
  // Weekly is an optional baseline and can be omitted like yesterday.
  const usable: ExistingMemoryFile[] = [];
  for (const file of collection.existingMemoryFiles) {
    if (!collapsed(file)) usable.push(file);
    else if (file.path.includes("/timeline/daily/")) return;
  }
  collection.existingMemoryFiles = usable;
  if (
    !hasCurrentWeekEvidence(collection) ||
    !covers(weeklySourceCatalog(collection))
  )
    return;
  return writeWeeklyReport(
    "run",
    { ...options, weekStart: date, memoryRoot: staging },
    subject,
    collection,
  );
}
