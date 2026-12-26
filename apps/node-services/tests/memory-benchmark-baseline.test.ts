import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";

import { afterEach, describe, expect, it } from "vitest";

import {
  compareBaselineScope,
  formatBaselineComparisonSection,
  formatBaselineWarningLines,
  parseBaselineManifest,
  readBaselineManifest,
} from "../scripts/memory-benchmark/baseline.js";

const LOCOMO_SHA =
  "79fa87e90f04081343b8c8debecb80a9a6842b76a7aa537dc9fdf651ea698ff4";
const LONGMEMEVAL_SHA =
  "d6f21ea9d60a0d56f34a05b609c79c88a451d2ae03597821ea3d5a9678c3a442";
const VALIDATE7_IDS = [
  "conv-26:11",
  "conv-26:39",
  "conv-26:49",
  "conv-26:67",
  "conv-26:2",
  "conv-26:50",
  "conv-26:88",
];

const tempDirs: string[] = [];

async function makeTempDir(): Promise<string> {
  const dir = await mkdtemp(path.join(tmpdir(), "memory-benchmark-baseline-"));
  tempDirs.push(dir);
  return dir;
}

afterEach(async () => {
  while (tempDirs.length > 0) {
    const dir = tempDirs.pop()!;
    await rm(dir, { recursive: true, force: true });
  }
});

describe("memory-benchmark baseline comparison", () => {
  it("treats identical case_ids in a different order as comparable with no warnings", () => {
    const comparison = compareBaselineScope(
      {
        dataset_sha256: LOCOMO_SHA,
        case_ids: ["conv-26:49", "conv-26:11", "conv-26:39"],
      },
      {
        status: "ok",
        scope: {
          dataset_sha256: LOCOMO_SHA,
          case_ids: ["conv-26:11", "conv-26:39", "conv-26:49"],
        },
      },
    );

    expect(comparison).toEqual({
      status: "comparable",
      manifest_status: "ok",
      dataset_sha256_match: true,
      current_dataset_sha256: LOCOMO_SHA,
      baseline_dataset_sha256: LOCOMO_SHA,
      case_set_match: true,
      case_set_diff: {
        current_count: 3,
        baseline_count: 3,
        shared_count: 3,
        added_count: 0,
        missing_count: 0,
        added_case_ids: [],
        missing_case_ids: [],
      },
      warnings: [],
    });
    expect(formatBaselineWarningLines(comparison)).toEqual([]);
    expect(formatBaselineWarningLines(undefined)).toEqual([]);

    const section = formatBaselineComparisonSection({
      baselineDir: "/runs/baseline",
      currentArms: {
        none: { mean: 0.7, min: 0.6, max: 0.8, by_type: { "1": 0.7 } },
        product: { mean: 0.9, min: 0.85, max: 0.95, by_type: { "1": 0.9 } },
      },
      baselineArms: {
        none: { mean: 0.65, min: 0.6, max: 0.7, by_type: { "1": 0.65 } },
      },
      comparison,
      formatPercent: (value) => `${(value * 100).toFixed(1)}%`,
    }).join("\n");
    expect(section).not.toContain("> **Warning:**");
    expect(section).toContain(
      "| none | 70.0% | 65.0% | 5.0 pt | 60.0%–70.0% |",
    );
    expect(section).toContain("| product | 90.0% | — | — | — |");
  });

  it("flags --limit subset mismatch before showing the delta table (2/3 vs 3/7 scenario)", () => {
    const comparison = compareBaselineScope(
      {
        dataset_sha256: LOCOMO_SHA,
        case_ids: VALIDATE7_IDS,
      },
      {
        status: "ok",
        scope: {
          dataset_sha256: LOCOMO_SHA,
          case_ids: VALIDATE7_IDS.slice(0, 3),
        },
      },
    );

    expect(comparison.status).toBe("mismatch");
    expect(comparison.dataset_sha256_match).toBe(true);
    expect(comparison.case_set_match).toBe(false);
    expect(comparison.case_set_diff).toEqual({
      current_count: 7,
      baseline_count: 3,
      shared_count: 3,
      added_count: 4,
      missing_count: 0,
      added_case_ids: VALIDATE7_IDS.slice(3),
      missing_case_ids: [],
    });
    expect(comparison.warnings).toHaveLength(1);
    expect(comparison.warnings[0]).toContain("7 questions vs baseline 3");
    expect(comparison.warnings[0]).toContain(
      "3 shared, 4 added in this run, 0 missing from this run",
    );

    const section = formatBaselineComparisonSection({
      baselineDir: "/runs/limit3",
      currentArms: {
        none: {
          mean: 3 / 7,
          min: 3 / 7,
          max: 3 / 7,
          by_type: { "1": 3 / 7 },
        },
      },
      baselineArms: {
        none: {
          mean: 2 / 3,
          min: 2 / 3,
          max: 2 / 3,
          by_type: { "1": 2 / 3 },
        },
      },
      comparison,
      formatPercent: (value) => `${(value * 100).toFixed(1)}%`,
    }).join("\n");

    const warningIndex = section.indexOf("> **Warning:**");
    const tableIndex = section.indexOf("| Arm | This run | Baseline |");
    expect(warningIndex).toBeGreaterThan(-1);
    expect(tableIndex).toBeGreaterThan(warningIndex);
    expect(section).toContain(
      "| none | 42.9% | 66.7% | -23.8 pt | 66.7%–66.7% |",
    );
  });

  it("catches equal-size question sets that differ in membership", () => {
    const comparison = compareBaselineScope(
      {
        dataset_sha256: LOCOMO_SHA,
        case_ids: ["conv-26:11", "conv-26:67", "conv-26:2"],
      },
      {
        status: "ok",
        scope: {
          dataset_sha256: LOCOMO_SHA,
          case_ids: ["conv-26:11", "conv-26:39", "conv-26:49"],
        },
      },
    );

    expect(comparison.status).toBe("mismatch");
    expect(comparison.case_set_match).toBe(false);
    expect(comparison.case_set_diff).toEqual({
      current_count: 3,
      baseline_count: 3,
      shared_count: 1,
      added_count: 2,
      missing_count: 2,
      added_case_ids: ["conv-26:67", "conv-26:2"],
      missing_case_ids: ["conv-26:39", "conv-26:49"],
    });
  });

  it("handles current-as-subset, disjoint sets, and duplicate case_ids via set deduplication", () => {
    const subset = compareBaselineScope(
      {
        dataset_sha256: LOCOMO_SHA,
        case_ids: VALIDATE7_IDS.slice(0, 3),
      },
      {
        status: "ok",
        scope: {
          dataset_sha256: LOCOMO_SHA,
          case_ids: VALIDATE7_IDS,
        },
      },
    );
    expect(subset.status).toBe("mismatch");
    expect(subset.case_set_diff).toEqual({
      current_count: 3,
      baseline_count: 7,
      shared_count: 3,
      added_count: 0,
      missing_count: 4,
      added_case_ids: [],
      missing_case_ids: VALIDATE7_IDS.slice(3),
    });

    const disjoint = compareBaselineScope(
      {
        dataset_sha256: LOCOMO_SHA,
        case_ids: ["q1", "q1", "q2"],
      },
      {
        status: "ok",
        scope: {
          dataset_sha256: LOCOMO_SHA,
          case_ids: ["q3", "q4", "q4"],
        },
      },
    );
    expect(disjoint.status).toBe("mismatch");
    expect(disjoint.case_set_diff).toEqual({
      current_count: 2,
      baseline_count: 2,
      shared_count: 0,
      added_count: 2,
      missing_count: 2,
      added_case_ids: ["q1", "q2"],
      missing_case_ids: ["q3", "q4"],
    });
  });

  it("flags dataset_sha256 mismatches both alone and alongside question set mismatches", () => {
    const datasetOnly = compareBaselineScope(
      {
        dataset_sha256: LONGMEMEVAL_SHA,
        case_ids: ["q1", "q2"],
      },
      {
        status: "ok",
        scope: {
          dataset_sha256: LOCOMO_SHA,
          case_ids: ["q1", "q2"],
        },
      },
    );

    expect(datasetOnly.status).toBe("mismatch");
    expect(datasetOnly.dataset_sha256_match).toBe(false);
    expect(datasetOnly.case_set_match).toBe(true);
    expect(datasetOnly.warnings).toHaveLength(1);
    expect(datasetOnly.warnings[0]).toContain(LONGMEMEVAL_SHA);
    expect(datasetOnly.warnings[0]).toContain(LOCOMO_SHA);

    const both = compareBaselineScope(
      {
        dataset_sha256: LONGMEMEVAL_SHA,
        case_ids: ["q1", "q3"],
      },
      {
        status: "ok",
        scope: {
          dataset_sha256: LOCOMO_SHA,
          case_ids: ["q1", "q2"],
        },
      },
    );

    expect(both.status).toBe("mismatch");
    expect(both.dataset_sha256_match).toBe(false);
    expect(both.case_set_match).toBe(false);
    expect(both.warnings).toHaveLength(2);
    const warningLines = formatBaselineWarningLines(both);
    expect(warningLines).toEqual([
      `> **Warning:** ${both.warnings[0]}`,
      "",
      `> **Warning:** ${both.warnings[1]}`,
      "",
    ]);
  });

  it("marks older baselines without manifest.json as unverified instead of throwing", async () => {
    const baselineDir = await makeTempDir();
    await writeFile(
      path.join(baselineDir, "summary.json"),
      JSON.stringify({ arms: {} }),
    );

    const manifest = await readBaselineManifest(baselineDir);
    expect(manifest).toEqual({ status: "missing" });

    const comparison = compareBaselineScope(
      { dataset_sha256: LOCOMO_SHA, case_ids: VALIDATE7_IDS },
      manifest,
    );
    expect(comparison).toEqual({
      status: "unverified",
      manifest_status: "missing",
      dataset_sha256_match: null,
      current_dataset_sha256: LOCOMO_SHA,
      baseline_dataset_sha256: null,
      case_set_match: null,
      case_set_diff: null,
      warnings: [
        "Baseline comparability could not be verified: baseline manifest.json is missing, so dataset_sha256 and case_ids were not checked.",
      ],
    });
  });

  it("reads valid manifest.json from disk and rejects malformed or unreadable manifests cleanly", async () => {
    const validDir = await makeTempDir();
    await writeFile(
      path.join(validDir, "manifest.json"),
      JSON.stringify({
        fixed: {
          dataset_sha256: LOCOMO_SHA,
          case_ids: VALIDATE7_IDS.slice(0, 3),
        },
      }),
    );
    expect(await readBaselineManifest(validDir)).toEqual({
      status: "ok",
      scope: {
        dataset_sha256: LOCOMO_SHA,
        case_ids: VALIDATE7_IDS.slice(0, 3),
      },
    });

    const corruptJsonDir = await makeTempDir();
    await writeFile(path.join(corruptJsonDir, "manifest.json"), "{not json");
    const corrupt = await readBaselineManifest(corruptJsonDir);
    expect(corrupt.status).toBe("invalid");

    const dirManifest = await makeTempDir();
    await mkdir(path.join(dirManifest, "manifest.json"));
    const unreadable = await readBaselineManifest(dirManifest);
    expect(unreadable.status).toBe("invalid");

    expect(parseBaselineManifest(null).status).toBe("invalid");
    expect(parseBaselineManifest({}).status).toBe("invalid");
    expect(
      parseBaselineManifest({ fixed: { dataset_sha256: "  ", case_ids: [] } })
        .status,
    ).toBe("invalid");
    expect(
      parseBaselineManifest({
        fixed: { dataset_sha256: LOCOMO_SHA, case_ids: ["ok", "   "] },
      }).status,
    ).toBe("invalid");
    expect(
      parseBaselineManifest({
        fixed: { dataset_sha256: LOCOMO_SHA, case_ids: [] },
      }),
    ).toEqual({
      status: "ok",
      scope: { dataset_sha256: LOCOMO_SHA, case_ids: [] },
    });

    const unverified = compareBaselineScope(
      { dataset_sha256: LOCOMO_SHA, case_ids: VALIDATE7_IDS },
      corrupt,
    );
    expect(unverified.status).toBe("unverified");
    expect(unverified.manifest_status).toBe("invalid");
    expect(unverified.warnings[0]).toContain("manifest.json is invalid");
  });
});
