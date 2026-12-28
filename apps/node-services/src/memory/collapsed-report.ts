import {
  DAILY_REPORT_SECTIONS,
  EMPTY_SECTION_TEXT,
  SUGGESTED_FOCUS_LABEL,
  WEEKLY_REPORT_SECTIONS,
} from "@linger/knowledge-format/sections";
import { isRecord } from "@linger/service-kit";
import { NO_YESTERDAY_BASELINE_TEXT } from "./daily-report.js";
import { renderReportMarkdown, type ReportSection } from "./report-render.js";
import { NO_PREVIOUS_WEEKLY_TEXT } from "./weekly-report.js";

export interface CollapsedReport {
  kind: "daily" | "weekly";
  date: string;
  hash: string;
  resources: string[];
}

function single(value: unknown): boolean {
  return typeof value === "string" && /^\S$/u.test(value);
}

/**
 * The affected decoder constrained every prose field to one code point.
 * Require the complete generated layout and independent body fields. A
 * legitimate short title, sparse day or unrecognized layout is insufficient.
 */
export function collapsedReportResources(
  kind: CollapsedReport["kind"],
  date: string,
  subject: string,
  content: string,
  metadata: Record<string, unknown>,
): string[] | undefined {
  const daily = kind === "daily";
  if (
    !single(metadata.description) ||
    !isRecord(metadata.generated) ||
    metadata.generated.by !== "linger-memory/1" ||
    typeof metadata.generated.at !== "string" ||
    !Number.isFinite(Date.parse(metadata.generated.at)) ||
    typeof metadata.title !== "string" ||
    metadata.status !== "stable" ||
    metadata.memory_subject_key !== subject ||
    metadata.type !== (daily ? "Daily Memory" : "Weekly User Dynamic Memory") ||
    (daily ? metadata.date : metadata.week_start) !== date ||
    (daily
      ? !single(metadata.title)
      : metadata.title !== `User Dynamic: ${date}`) ||
    !Array.isArray(metadata.sources) ||
    !metadata.sources.length
  )
    return;
  const sources = [];
  for (const source of metadata.sources) {
    if (
      !isRecord(source) ||
      typeof source.title !== "string" ||
      typeof source.resource !== "string" ||
      !source.resource
    )
      return;
    sources.push({ title: source.title, resource: source.resource });
  }

  const sections = Object.values(
    daily ? DAILY_REPORT_SECTIONS : WEEKLY_REPORT_SECTIONS,
  );
  const blocks = content.split(/^## /mu);
  if (blocks.length !== sections.length + 2) return;
  const rendered: ReportSection[] = [];
  let fields = 0;
  for (const [index, section] of sections.entries()) {
    const [heading, ...lines] = blocks[index + 1]!.trimEnd().split("\n");
    if (heading !== section || lines.shift() !== "" || !lines.length) return;
    rendered.push({ heading, body: lines.join("\n") });
    if (section === WEEKLY_REPORT_SECTIONS.workIntensity) {
      if (lines.length !== 1 || !single(lines[0])) return;
      fields++;
      continue;
    }
    if (
      lines.length === 1 &&
      (lines[0] === EMPTY_SECTION_TEXT ||
        (section === DAILY_REPORT_SECTIONS.changesComparedToYesterday &&
          lines[0] === NO_YESTERDAY_BASELINE_TEXT) ||
        (section === WEEKLY_REPORT_SECTIONS.bigChange &&
          lines[0] === NO_PREVIOUS_WEEKLY_TEXT))
    )
      continue;
    for (const line of lines) {
      if (section === DAILY_REPORT_SECTIONS.dailyWork) {
        if (!/^- \*\*\S\*\*: \S$/u.test(line)) return;
        fields += 2;
      } else {
        if (!line.startsWith("- ")) return;
        const prefix = SUGGESTED_FOCUS_LABEL + ": ";
        const text = line.slice(2);
        if (
          !single(
            section === DAILY_REPORT_SECTIONS.tomorrowFocus &&
              text.startsWith(prefix)
              ? text.slice(prefix.length)
              : text,
          )
        )
          return;
        fields++;
      }
    }
  }
  if (fields < 2) return;
  // Require a byte-for-byte match, including the generated source links.
  // A hand-written annotation anywhere in the file disqualifies it.
  const canonical = renderReportMarkdown({
    frontmatter: {
      type: metadata.type,
      title: metadata.title,
      description: metadata.description,
      [daily ? "date" : "week_start"]: date,
      memory_subject_key: subject,
      status: "stable",
      generated: { by: metadata.generated.by, at: metadata.generated.at },
    },
    title: metadata.title,
    sections: rendered,
    sources,
  });
  if (canonical === content) return sources.map(({ resource }) => resource);
}
