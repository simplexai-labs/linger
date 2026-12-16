import { execFileSync, spawnSync } from "node:child_process";
import {
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";

import { afterEach, describe, expect, it } from "vitest";

import {
  CHANGELOG_ICONS,
  DEFAULT_CHANGELOG_SOURCE,
  buildChangelogFeed,
  compareSemver,
  prependChangelogEntry,
  renderReleaseNotes,
  sanitizeCommitSubject,
  scaffoldChangelogEntry,
  validateChangelogData,
  type ChangelogSourceFile,
} from "./changelog.mjs";

const tempDirs: string[] = [];
const scriptPath = path.join(process.cwd(), "scripts/ci/changelog.mjs");

function makeTempDir() {
  const dir = mkdtempSync(path.join(tmpdir(), "linger-changelog-"));
  tempDirs.push(dir);
  return dir;
}

afterEach(() => {
  for (const dir of tempDirs.splice(0)) {
    rmSync(dir, { recursive: true, force: true });
  }
});

const sampleData: ChangelogSourceFile = {
  schema: 1,
  releases: [
    {
      version: "0.2.2",
      publishedAt: "2026-12-05",
      zh: {
        headline: "v0.2.2 headline",
        highlights: [
          {
            icon: "sparkles",
            title: "Highlight A",
            summary: "Summary A",
          },
        ],
        fixes: ["Fix A"],
      },
      en: {
        headline: "Faster page refresh",
        highlights: [
          {
            icon: "sparkles",
            title: "Instant web refresh",
            summary: "Web updates apply without restarting local services.",
          },
        ],
        fixes: ["Fixed copy button feedback"],
      },
    },
    {
      version: "0.2.1",
      publishedAt: "2026-12-03",
      zh: {
        headline: "v0.2.1 headline",
        highlights: [
          {
            icon: "zap",
            title: "Highlight B",
            summary: "Summary B",
            image: "https://cdn.example.com/linger/0.2.1.png",
          },
        ],
        fixes: [],
      },
      en: {
        headline: "Incremental service updates",
        highlights: [
          {
            icon: "zap",
            title: "Modular backend updates",
            summary: "Only changed service modules are downloaded.",
            image: "https://cdn.example.com/linger/0.2.1.png",
          },
        ],
        fixes: [],
      },
    },
  ],
};

describe("scripts/ci/changelog.mjs", () => {
  it("validates the repository docs/changelog/releases.json across 0.2.0-0.2.5, builds feeds, and renders 0.2.4 notes", () => {
    const raw = JSON.parse(
      readFileSync(DEFAULT_CHANGELOG_SOURCE, "utf8"),
    ) as ChangelogSourceFile;
    expect(validateChangelogData(raw)).toEqual({ valid: true, errors: [] });

    for (const version of [
      "0.2.5",
      "0.2.4",
      "0.2.3",
      "0.2.2",
      "0.2.1",
      "0.2.0",
    ]) {
      expect(validateChangelogData(raw, { requireVersion: version })).toEqual({
        valid: true,
        errors: [],
      });
    }

    const allFeed = buildChangelogFeed(raw, {
      generatedAt: "2026-12-11T00:00:00.000Z",
    });
    expect(allFeed.releases.map((r) => r.version)).toEqual([
      "0.2.5",
      "0.2.4",
      "0.2.3",
      "0.2.2",
      "0.2.1",
      "0.2.0",
    ]);

    const feed024 = buildChangelogFeed(raw, {
      version: "0.2.4",
      generatedAt: "2026-12-11T00:00:00.000Z",
    });
    expect(feed024.releases.map((r) => r.version)).toEqual([
      "0.2.4",
      "0.2.3",
      "0.2.2",
      "0.2.1",
      "0.2.0",
    ]);

    const notes024 = renderReleaseNotes(raw, { version: "0.2.4" });
    expect(notes024).toContain("## iMessage and WeChat channels");
    expect(notes024).toContain("### Highlights");
    expect(notes024).toContain("### Fixes");
    expect(notes024).toContain("SHA256SUMS.txt");
    expect(notes024).not.toMatch(/\bWHI-\d+\b|(?<!\w)#\d+\b|apps\//);
  });

  it("rejects unknown icons, duplicate versions, non-https images, and missing required versions", () => {
    expect(CHANGELOG_ICONS).toContain("sparkles");
    const broken = structuredClone(sampleData) as unknown as {
      schema: number;
      releases: Array<Record<string, unknown>>;
    };
    broken.releases[0]!.version = "0.2.1";
    broken.releases[0]!.publishedAt = "2026-02-30";
    (
      broken.releases[0]!.en as { highlights: Array<Record<string, unknown>> }
    ).highlights[0]!.icon = "unknown-icon";
    (
      broken.releases[0]!.en as { highlights: Array<Record<string, unknown>> }
    ).highlights[0]!.image = "http://insecure.example.com/x.png";

    const result = validateChangelogData(broken, { requireVersion: "0.9.0" });
    expect(result.valid).toBe(false);
    expect(result.errors.join("\n")).toContain("duplicate version");
    expect(result.errors.join("\n")).toContain("YYYY-MM-DD");
    expect(result.errors.join("\n")).toContain("icon must be one of");
    expect(result.errors.join("\n")).toContain("https://");
    expect(result.errors.join("\n")).toContain("missing changelog entry");
  });

  it("supports prerelease base-version matching when allowBaseVersion is enabled", () => {
    expect(
      validateChangelogData(sampleData, {
        requireVersion: "0.2.2-beta.1",
        allowBaseVersion: false,
      }).valid,
    ).toBe(false);
    expect(
      validateChangelogData(sampleData, {
        requireVersion: "0.2.2-beta.1",
        allowBaseVersion: true,
      }).valid,
    ).toBe(true);
  });

  it("orders SemVer cleanly and filters future entries during feed build", () => {
    expect(compareSemver("0.2.2", "0.2.1")).toBeGreaterThan(0);
    expect(compareSemver("0.2.2", "0.2.2-rc.1")).toBeGreaterThan(0);
    expect(compareSemver("0.2.2-rc.2", "0.2.2-rc.1")).toBeGreaterThan(0);

    const feed = buildChangelogFeed(sampleData, {
      version: "0.2.1",
      maxEntries: 10,
      generatedAt: "2026-12-03T00:00:00.000Z",
    });
    expect(feed.schema).toBe(1);
    expect(feed.releases.map((r) => r.version)).toEqual(["0.2.1"]);
  });

  it("renders markdown release notes and runs CLI subcommands cleanly", () => {
    const dir = makeTempDir();
    const src = path.join(dir, "releases.json");
    const outFeed = path.join(dir, "changelog.json");
    const outNotes = path.join(dir, "notes.md");
    writeFileSync(src, JSON.stringify(sampleData, null, 2));

    const validateRun = spawnSync(
      process.execPath,
      [scriptPath, "validate", "--file", src, "--require-version", "0.2.2"],
      { encoding: "utf8" },
    );
    expect(validateRun.status).toBe(0);

    const buildRun = spawnSync(
      process.execPath,
      [
        scriptPath,
        "build",
        "--file",
        src,
        "--version",
        "0.2.2",
        "--out",
        outFeed,
      ],
      { encoding: "utf8" },
    );
    expect(buildRun.status).toBe(0);
    const built = JSON.parse(readFileSync(outFeed, "utf8")) as {
      releases: Array<{ version: string }>;
    };
    expect(built.releases.map((r) => r.version)).toEqual(["0.2.2", "0.2.1"]);

    const notesRun = spawnSync(
      process.execPath,
      [
        scriptPath,
        "render-notes",
        "--file",
        src,
        "--version",
        "0.2.2",
        "--out",
        outNotes,
      ],
      { encoding: "utf8" },
    );
    expect(notesRun.status).toBe(0);
    const notes = readFileSync(outNotes, "utf8");
    expect(notes).toContain("Faster page refresh");
    expect(notes).toContain("Instant web refresh");
    expect(notes).toContain("Fixed copy button feedback");
    expect(notes).toContain("https://testflight.apple.com/join/vgz851MA");
    expect(notes).toContain(
      "https://github.com/simplexai-labs/linger/releases/download/mobile-latest/Linger-android-latest.apk",
    );
    expect(notes).toContain("SHA256SUMS.txt");

    const preNotes = renderReleaseNotes(sampleData, {
      version: "0.2.2-beta.1",
      prerelease: true,
    });
    expect(preNotes).toContain("Prerelease");
    expect(preNotes).toContain("Faster page refresh");
  });

  it("filters internal commits, strips PR/Linear IDs, and rejects forbidden content in scaffoldChangelogEntry", () => {
    expect(sanitizeCommitSubject("add quick search (#123) (WHI-456)")).toBe(
      "Add quick search",
    );
    expect(sanitizeCommitSubject("fix apps/web/src/app.tsx crash")).toBeNull();
    expect(sanitizeCommitSubject("honor TEAMHUB_MOBILE_ENABLED")).toBeNull();
    expect(sanitizeCommitSubject("TODO finish modal")).toBeNull();
    expect(
      sanitizeCommitSubject("preserve todo checkboxes in meeting notes"),
    ).toBe("Preserve todo checkboxes in meeting notes");
    expect(
      sanitizeCommitSubject("sync from simplex-localmodels on 192.168.1.10"),
    ).toBeNull();
    expect(
      sanitizeCommitSubject("ask user to quit & reopen after grant"),
    ).toBeNull();

    const entry = scaffoldChangelogEntry({
      version: "0.2.6",
      publishedAt: "2026-12-12",
      localmodelsBump: { from: "0.1.0.dev113", to: "0.2.0" },
      commits: [
        "test(web): add unit coverage",
        "ci: speed up cache",
        "refactor(teamhub): extract helper",
        "docs(readme): update install note",
        "style(web): tweak padding",
        "chore(deps): bump lockfile",
        "build: tweak esbuild target",
        "feat(voice): add cascaded live voice (#412) (WHI-1500)",
        "perf(web): speed up room list scroll (WHI-1501)",
        "feat(web): add TODO placeholder in apps/web/src/foo.tsx",
        "fix(desktop): prevent duplicate replies (#418) (WHI-1502)",
        "fix(teamhub): respect LINGER_DEBUG_PORT flag",
      ],
    });

    expect(entry.version).toBe("0.2.6");
    expect(entry.publishedAt).toBe("2026-12-12");
    expect(entry.en.highlights).toHaveLength(3);
    expect(entry.en.highlights[0]?.icon).toBe("cpu");
    expect(entry.en.highlights[0]?.summary).toContain("0.1.0.dev113 to 0.2.0");
    expect(entry.en.highlights[1]?.icon).toBe("message");
    expect(entry.en.highlights[1]?.title).toBe("Add cascaded live voice");
    expect(entry.en.highlights[2]?.icon).toBe("zap");
    expect(entry.en.highlights[2]?.title).toBe("Speed up room list scroll");
    expect(entry.en.fixes).toEqual(["Prevent duplicate replies"]);
    expect(JSON.stringify(entry)).not.toMatch(
      /WHI-|#412|#418|TODO|LINGER_DEBUG_PORT|apps\/web/,
    );
    expect(
      validateChangelogData(
        { schema: 1, releases: [entry] },
        {
          requireVersion: "0.2.6",
        },
      ),
    ).toEqual({ valid: true, errors: [] });
  });

  it("rejects duplicate or non-newer versions when prepending and supports CLI scaffold --write round-trip", () => {
    const existingEntry = scaffoldChangelogEntry({
      version: "0.2.2",
      publishedAt: "2026-12-12",
      commits: ["fix(web): tighten alignment"],
    });
    expect(() => prependChangelogEntry(sampleData, existingEntry)).toThrow(
      /duplicate version/i,
    );
    const olderEntry = scaffoldChangelogEntry({
      version: "0.2.1-rc.1",
      publishedAt: "2026-12-12",
      commits: ["fix(web): tighten alignment"],
    });
    expect(() => prependChangelogEntry(sampleData, olderEntry)).toThrow(
      /strictly newer/i,
    );

    const repoDir = makeTempDir();
    const git = (args: string[]) =>
      execFileSync("git", args, {
        cwd: repoDir,
        env: {
          ...process.env,
          GIT_AUTHOR_NAME: "Test",
          GIT_AUTHOR_EMAIL: "test@example.com",
          GIT_COMMITTER_NAME: "Test",
          GIT_COMMITTER_EMAIL: "test@example.com",
        },
        stdio: ["ignore", "pipe", "pipe"],
      });

    git(["init"]);
    mkdirSync(path.join(repoDir, "apps/desktop/distribution"), {
      recursive: true,
    });
    mkdirSync(path.join(repoDir, "docs/changelog"), { recursive: true });
    writeFileSync(
      path.join(repoDir, "apps/desktop/distribution/darwin-arm64.json"),
      JSON.stringify({ localmodelsTool: { version: "0.2.0" } }, null, 2),
    );
    const relPath = path.join(repoDir, "docs/changelog/releases.json");
    writeFileSync(relPath, `${JSON.stringify(sampleData, null, 2)}\n`);
    git(["add", "."]);
    git(["commit", "-m", "chore: baseline"]);
    git(["tag", "desktop-v0.2.2"]);

    writeFileSync(
      path.join(repoDir, "apps/desktop/distribution/darwin-arm64.json"),
      JSON.stringify({ localmodelsTool: { version: "0.2.1" } }, null, 2),
    );
    git(["add", "."]);
    git([
      "commit",
      "-m",
      "feat(models): improve model download recovery (#901) (WHI-1539)",
    ]);
    writeFileSync(path.join(repoDir, "note.txt"), "ok\n");
    git(["add", "."]);
    git([
      "commit",
      "-m",
      "fix(web): preserve mention tab selection (WHI-1540)",
    ]);
    writeFileSync(path.join(repoDir, "note.txt"), "ok2\n");
    git(["add", "."]);
    git(["commit", "-m", "test(web): add regression check"]);

    const dryRun = spawnSync(
      process.execPath,
      [scriptPath, "scaffold", "--version", "0.2.3", "--date", "2026-12-12"],
      { cwd: path.join(repoDir, "docs"), encoding: "utf8" },
    );
    expect(dryRun.status).toBe(0);
    const preview = JSON.parse(dryRun.stdout) as {
      version: string;
      publishedAt: string;
      en: { highlights: Array<{ title: string }>; fixes: string[] };
    };
    expect(preview.version).toBe("0.2.3");
    expect(preview.publishedAt).toBe("2026-12-12");
    expect(preview.en.highlights.map((h) => h.title)).toEqual([
      "Local models runtime updated to 0.2.1",
      "Improve model download recovery",
    ]);
    expect(preview.en.fixes).toEqual(["Preserve mention tab selection"]);

    // Adding a new platform manifest pinned to the same localmodels version must not report a bump.
    git(["tag", "desktop-v0.2.3"]);
    writeFileSync(
      path.join(repoDir, "apps/desktop/distribution/win32-arm64.json"),
      JSON.stringify({ localmodelsTool: { version: "0.2.1" } }, null, 2),
    );
    git(["add", "."]);
    git(["commit", "-m", "feat(desktop): add win32-arm64 manifest"]);
    const noBumpRun = spawnSync(
      process.execPath,
      [scriptPath, "scaffold", "--version", "0.2.4", "--date", "2026-12-12"],
      { cwd: repoDir, encoding: "utf8" },
    );
    expect(noBumpRun.status).toBe(0);
    const noBumpPreview = JSON.parse(noBumpRun.stdout) as {
      en: { highlights: Array<{ title: string }> };
    };
    expect(noBumpPreview.en.highlights.map((h) => h.title)).toEqual([
      "Add win32-arm64 manifest",
    ]);

    // Reset back to desktop-v0.2.3 for the --write tests below.
    git(["reset", "--hard", "desktop-v0.2.3"]);
    git(["tag", "-d", "desktop-v0.2.3"]);

    const dupWrite = spawnSync(
      process.execPath,
      [
        scriptPath,
        "scaffold",
        "--version",
        "0.2.2",
        "--date",
        "2026-12-12",
        "--file",
        relPath,
        "--write",
      ],
      { cwd: repoDir, encoding: "utf8" },
    );
    expect(dupWrite.status).toBe(1);
    expect(dupWrite.stderr).toMatch(/duplicate version/i);

    const writeRun = spawnSync(
      process.execPath,
      [
        scriptPath,
        "scaffold",
        "--version",
        "0.2.3",
        "--date",
        "2026-12-12",
        "--file",
        relPath,
        "--write",
      ],
      { cwd: repoDir, encoding: "utf8" },
    );
    expect(writeRun.status).toBe(0);
    expect(writeRun.stdout).toContain("desktop-v0.2.2..HEAD");

    const updated = JSON.parse(
      readFileSync(relPath, "utf8"),
    ) as ChangelogSourceFile;
    expect(updated.releases.map((r) => r.version)).toEqual([
      "0.2.3",
      "0.2.2",
      "0.2.1",
    ]);

    const roundTrip = spawnSync(
      process.execPath,
      [scriptPath, "validate", "--file", relPath, "--require-version", "0.2.3"],
      { cwd: repoDir, encoding: "utf8" },
    );
    expect(roundTrip.status).toBe(0);
    expect(roundTrip.stdout).toContain("includes 0.2.3");
  });
});
