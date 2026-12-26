// Baseline manifest validation and comparability checks for memory-benchmark
// reports. Compares dataset_sha256 and case_ids (as sets) before deltas are
// displayed so subset or dataset mismatches are flagged explicitly.
import fs from "node:fs/promises";
import path from "node:path";

import { isNodeError, isRecord } from "@linger/service-kit";

export interface BaselineScope {
  dataset_sha256: string;
  case_ids: readonly string[];
}

export interface BaselineManifestOk {
  status: "ok";
  scope: BaselineScope;
}

export interface BaselineManifestMissing {
  status: "missing";
}

export interface BaselineManifestInvalid {
  status: "invalid";
  reason: string;
}

export type BaselineManifestRead =
  | BaselineManifestOk
  | BaselineManifestMissing
  | BaselineManifestInvalid;

export interface CaseSetDiff {
  current_count: number;
  baseline_count: number;
  shared_count: number;
  added_count: number;
  missing_count: number;
  added_case_ids: string[];
  missing_case_ids: string[];
}

export type BaselineComparisonStatus = "comparable" | "mismatch" | "unverified";

export interface BaselineComparison {
  status: BaselineComparisonStatus;
  manifest_status: BaselineManifestRead["status"];
  dataset_sha256_match: boolean | null;
  current_dataset_sha256: string;
  baseline_dataset_sha256: string | null;
  case_set_match: boolean | null;
  case_set_diff: CaseSetDiff | null;
  warnings: string[];
}

export interface BaselineArmSummary {
  mean: number;
  min: number;
  max: number;
  by_type?: Record<string, number>;
}

/** Parses an untrusted manifest.json payload into a validated BaselineScope. */
export function parseBaselineManifest(raw: unknown): BaselineManifestRead {
  if (!isRecord(raw))
    return { status: "invalid", reason: "manifest root must be an object" };
  const { fixed } = raw;
  if (!isRecord(fixed))
    return { status: "invalid", reason: "manifest.fixed must be an object" };
  const datasetSha = fixed.dataset_sha256;
  if (typeof datasetSha !== "string" || datasetSha.trim().length === 0)
    return {
      status: "invalid",
      reason: "fixed.dataset_sha256 must be a non-empty string",
    };
  const caseIds = fixed.case_ids;
  if (
    !Array.isArray(caseIds) ||
    !caseIds.every(
      (id): id is string => typeof id === "string" && id.trim().length > 0,
    )
  )
    return {
      status: "invalid",
      reason: "fixed.case_ids must be an array of non-empty strings",
    };
  return {
    status: "ok",
    scope: {
      dataset_sha256: datasetSha,
      case_ids: caseIds,
    },
  };
}

/** Reads and validates `<baselineDir>/manifest.json` without failing the run. */
export async function readBaselineManifest(
  baselineDir: string,
): Promise<BaselineManifestRead> {
  const manifestPath = path.join(baselineDir, "manifest.json");
  let rawText: string;
  try {
    rawText = await fs.readFile(manifestPath, "utf8");
  } catch (error) {
    if (isNodeError(error, "ENOENT")) return { status: "missing" };
    return {
      status: "invalid",
      reason: error instanceof Error ? error.message : String(error),
    };
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(rawText);
  } catch (error) {
    return {
      status: "invalid",
      reason: `invalid JSON (${error instanceof Error ? error.message : String(error)})`,
    };
  }
  return parseBaselineManifest(parsed);
}

/**
 * Compares the current run's dataset hash and question set against a baseline
 * manifest read result. Question order is ignored; set differences are counted.
 */
export function compareBaselineScope(
  current: BaselineScope,
  baselineManifest: BaselineManifestRead,
): BaselineComparison {
  if (baselineManifest.status === "missing") {
    return {
      status: "unverified",
      manifest_status: "missing",
      dataset_sha256_match: null,
      current_dataset_sha256: current.dataset_sha256,
      baseline_dataset_sha256: null,
      case_set_match: null,
      case_set_diff: null,
      warnings: [
        "Baseline comparability could not be verified: baseline manifest.json is missing, so dataset_sha256 and case_ids were not checked.",
      ],
    };
  }
  if (baselineManifest.status === "invalid") {
    return {
      status: "unverified",
      manifest_status: "invalid",
      dataset_sha256_match: null,
      current_dataset_sha256: current.dataset_sha256,
      baseline_dataset_sha256: null,
      case_set_match: null,
      case_set_diff: null,
      warnings: [
        `Baseline comparability could not be verified: baseline manifest.json is invalid (${baselineManifest.reason}), so dataset_sha256 and case_ids were not checked.`,
      ],
    };
  }

  const baseline = baselineManifest.scope;
  const datasetMatch = current.dataset_sha256 === baseline.dataset_sha256;
  const currentSet = new Set(current.case_ids);
  const baselineSet = new Set(baseline.case_ids);
  const addedCaseIds = [...currentSet].filter((id) => !baselineSet.has(id));
  const missingCaseIds = [...baselineSet].filter((id) => !currentSet.has(id));
  const sharedCount = currentSet.size - addedCaseIds.length;
  const caseSetMatch = addedCaseIds.length === 0 && missingCaseIds.length === 0;

  const warnings: string[] = [];
  if (!datasetMatch) {
    warnings.push(
      `Baseline dataset mismatch: this run uses dataset_sha256 \`${current.dataset_sha256}\` vs baseline \`${baseline.dataset_sha256}\`; aggregate deltas are not directly comparable.`,
    );
  }
  if (!caseSetMatch) {
    warnings.push(
      `Baseline question set mismatch: this run has ${currentSet.size} questions vs baseline ${baselineSet.size} (${sharedCount} shared, ${addedCaseIds.length} added in this run, ${missingCaseIds.length} missing from this run); aggregate deltas are not directly comparable.`,
    );
  }

  return {
    status: datasetMatch && caseSetMatch ? "comparable" : "mismatch",
    manifest_status: "ok",
    dataset_sha256_match: datasetMatch,
    current_dataset_sha256: current.dataset_sha256,
    baseline_dataset_sha256: baseline.dataset_sha256,
    case_set_match: caseSetMatch,
    case_set_diff: {
      current_count: currentSet.size,
      baseline_count: baselineSet.size,
      shared_count: sharedCount,
      added_count: addedCaseIds.length,
      missing_count: missingCaseIds.length,
      added_case_ids: addedCaseIds,
      missing_case_ids: missingCaseIds,
    },
    warnings,
  };
}

/** Markdown warning callouts rendered before any table showing baseline metrics. */
export function formatBaselineWarningLines(
  comparison: BaselineComparison | undefined,
): string[] {
  if (!comparison || comparison.warnings.length === 0) return [];
  return comparison.warnings.flatMap((warning) => [
    `> **Warning:** ${warning}`,
    "",
  ]);
}

/** Renders the `## Against <baselineDir>` markdown section with any mismatch warnings first. */
export function formatBaselineComparisonSection(options: {
  baselineDir: string;
  currentArms: Record<string, BaselineArmSummary>;
  baselineArms: Record<string, BaselineArmSummary>;
  comparison: BaselineComparison;
  formatPercent: (value: number) => string;
}): string[] {
  const { baselineDir, currentArms, baselineArms, comparison, formatPercent } =
    options;
  return [
    "",
    `## Against ${baselineDir}`,
    "",
    ...formatBaselineWarningLines(comparison),
    "| Arm | This run | Baseline | Difference | Baseline min–max |",
    "| --- | --- | --- | --- | --- |",
    ...Object.entries(currentArms).map(([arm, value]) => {
      const other = baselineArms[arm];
      return other
        ? `| ${arm} | ${formatPercent(value.mean)} | ${formatPercent(other.mean)} | ${((value.mean - other.mean) * 100).toFixed(1)} pt | ${formatPercent(other.min)}–${formatPercent(other.max)} |`
        : `| ${arm} | ${formatPercent(value.mean)} | — | — | — |`;
    }),
  ];
}
