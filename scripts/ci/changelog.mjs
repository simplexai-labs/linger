// Validates docs/changelog/releases.json, emits the static client-consumable
// changelog.json feed, renders GitHub Release Markdown notes, and scaffolds
// pre-release changelog entries from git history.
//
// Usage:
//   node scripts/ci/changelog.mjs validate [--file docs/changelog/releases.json] [--require-version 0.2.1] [--allow-base-version]
//   node scripts/ci/changelog.mjs build [--file docs/changelog/releases.json] --out <path> [--version 0.2.1] [--max-entries 20]
//   node scripts/ci/changelog.mjs render-notes [--file docs/changelog/releases.json] --version 0.2.1 [--out <path>] [--prerelease] [--beta]
//   node scripts/ci/changelog.mjs scaffold --version <X.Y.Z> [--since <tag>] [--ref <git-ref>] [--date YYYY-MM-DD] [--file docs/changelog/releases.json] [--write]
import { execFileSync } from "node:child_process";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath } from "node:url";

const scriptsCiDir = path.dirname(fileURLToPath(import.meta.url));
const defaultRepoRoot = path.resolve(scriptsCiDir, "../..");
export const DEFAULT_CHANGELOG_SOURCE = path.join(
  defaultRepoRoot,
  "docs/changelog/releases.json",
);

export const CHANGELOG_SCHEMA = 1;
export const CHANGELOG_ICONS = Object.freeze([
  "sparkles",
  "zap",
  "message",
  "cpu",
  "shield",
  "wrench",
  "layout",
  "plug",
]);

const ICON_SET = new Set(CHANGELOG_ICONS);
const VERSION_RE = /^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z][0-9A-Za-z.-]*))?$/;
const DATE_RE = /^\d{4}-\d{2}-\d{2}$/;
const IGNORED_TYPES = new Set(
  "test ci refactor docs style chore build".split(" "),
);
const COMMIT_RE = /^([a-zA-Z]+)(?:\(([^)]+)\))?(!)?:\s*(.+)$/;
const FORBIDDEN_RE =
  /(?:^|[\s(`'"])(?:\.?\.?\/)?(?:apps|packages|scripts|docs|contracts|skills|\.github|\.agents)\/[\w./-]+|(?:^|[\s(`'"])\/(?:Applications|Users|home|etc|var|tmp|opt|usr)\/[\w./-]+|\b(?:simplex-localmodels|llm-inference-lab)\b|\b(?:192\.168|10\.\d+|172\.(?:1[6-9]|2\d|3[01]))\.\d+\.\d+\b|\b(?:quit\s*&\s*reopen|restart\s+(?:the\s+)?(?:app|linger|desktop|daemon|service))\b|\(#\d+\)|(?<!\w)#\d+\b|\b(?:WHI|LIN)-\d+\b/i;
const FORBIDDEN_UPPER_RE =
  /\b(?:(?:LINGER|TEAMHUB|SIMPLEX|NODE|VITE|POSTGRES|LIVEKIT|SONIOX|COMPOSIO|AGENT|RUNNER|ELECTRON|CI|GITHUB|DATABASE)_[A-Z0-9_]+|TODO|FIXME|TBD|XXX)\b/;
const hasForbiddenContent = (s) =>
  FORBIDDEN_RE.test(s) || FORBIDDEN_UPPER_RE.test(s);
const SCOPE_ICONS = [
  [/^(?:localmodels|models?|computer|daemon|runtime|inference|node)$/, "cpu"],
  [
    /^(?:voice|tts|asr|speech|chat|rooms?|channels|imessage|wechat|feishu|live)$/,
    "message",
  ],
  [
    /^(?:web|ui|ux|layout|settings|wiki|profile|activity|sidebar|meetings|library)$/,
    "layout",
  ],
  [/^(?:perf|speed|startup)$/, "zap"],
  [/^(?:security|auth|privacy|permissions|guard)$/, "shield"],
  [
    /^(?:installer|desktop|mobile|phones|integrations|connectors|mcp|cli)$/,
    "plug",
  ],
];

function isValidIsoDate(value) {
  if (typeof value !== "string" || !DATE_RE.test(value)) return false;
  const parsed = new Date(`${value}T00:00:00Z`);
  return (
    !Number.isNaN(parsed.getTime()) && parsed.toISOString().startsWith(value)
  );
}

function isHttpsUrl(value) {
  if (typeof value !== "string") return false;
  try {
    return new URL(value).protocol === "https:";
  } catch {
    return false;
  }
}

export function compareSemver(a, b) {
  const ma = VERSION_RE.exec(a);
  const mb = VERSION_RE.exec(b);
  if (!ma || !mb) return a.localeCompare(b);
  for (let i = 1; i <= 3; i += 1) {
    const diff = Number(ma[i]) - Number(mb[i]);
    if (diff !== 0) return diff;
  }
  const pa = ma[4];
  const pb = mb[4];
  if (pa === pb) return 0;
  if (pa === undefined) return 1;
  if (pb === undefined) return -1;
  const aParts = pa.split(".");
  const bParts = pb.split(".");
  const len = Math.max(aParts.length, bParts.length);
  for (let i = 0; i < len; i += 1) {
    const x = aParts[i];
    const y = bParts[i];
    if (x === undefined) return -1;
    if (y === undefined) return 1;
    const xNum = /^\d+$/.test(x);
    const yNum = /^\d+$/.test(y);
    if (xNum && yNum) {
      const diff = Number(x) - Number(y);
      if (diff !== 0) return diff;
    } else if (xNum !== yNum) {
      return xNum ? -1 : 1;
    } else {
      const diff = x.localeCompare(y);
      if (diff !== 0) return diff;
    }
  }
  return 0;
}

export function baseSemverOf(version) {
  const match = VERSION_RE.exec(version);
  return match ? `${match[1]}.${match[2]}.${match[3]}` : version;
}

function validateLocaleBlock(block, label, errors) {
  if (!block || typeof block !== "object" || Array.isArray(block)) {
    errors.push(`${label} must be an object`);
    return;
  }
  if (
    typeof block.headline !== "string" ||
    block.headline.trim().length === 0
  ) {
    errors.push(`${label}.headline must be a non-empty string`);
  }
  if (
    !Array.isArray(block.highlights) ||
    block.highlights.length < 1 ||
    block.highlights.length > 3
  ) {
    errors.push(`${label}.highlights must contain 1 to 3 items`);
  } else {
    block.highlights.forEach((item, index) => {
      const prefix = `${label}.highlights[${index}]`;
      if (!item || typeof item !== "object" || Array.isArray(item)) {
        errors.push(`${prefix} must be an object`);
        return;
      }
      if (typeof item.icon !== "string" || !ICON_SET.has(item.icon)) {
        errors.push(
          `${prefix}.icon must be one of: ${CHANGELOG_ICONS.join(", ")}`,
        );
      }
      if (typeof item.title !== "string" || item.title.trim().length === 0) {
        errors.push(`${prefix}.title must be a non-empty string`);
      }
      if (
        typeof item.summary !== "string" ||
        item.summary.trim().length === 0
      ) {
        errors.push(`${prefix}.summary must be a non-empty string`);
      }
      if (item.image !== undefined && !isHttpsUrl(item.image)) {
        errors.push(`${prefix}.image must be a valid https:// URL`);
      }
    });
  }
  if (block.fixes !== undefined) {
    if (!Array.isArray(block.fixes) || block.fixes.length > 8) {
      errors.push(`${label}.fixes must be an array of at most 8 items`);
    } else {
      block.fixes.forEach((fix, index) => {
        if (typeof fix !== "string" || fix.trim().length === 0) {
          errors.push(`${label}.fixes[${index}] must be a non-empty string`);
        }
      });
    }
  }
}

export function validateChangelogData(data, options = {}) {
  const errors = [];
  if (!data || typeof data !== "object" || Array.isArray(data)) {
    return { valid: false, errors: ["changelog root must be a JSON object"] };
  }
  if (data.schema !== CHANGELOG_SCHEMA) {
    errors.push(`schema must be ${CHANGELOG_SCHEMA}`);
  }
  if (!Array.isArray(data.releases) || data.releases.length === 0) {
    errors.push("releases must be a non-empty array");
    return { valid: false, errors };
  }

  const seenVersions = new Set();
  data.releases.forEach((entry, index) => {
    const prefix = `releases[${index}]`;
    if (!entry || typeof entry !== "object" || Array.isArray(entry)) {
      errors.push(`${prefix} must be an object`);
      return;
    }
    if (typeof entry.version !== "string" || !VERSION_RE.test(entry.version)) {
      errors.push(`${prefix}.version must be a valid SemVer string`);
    } else if (seenVersions.has(entry.version)) {
      errors.push(`duplicate version entry: ${entry.version}`);
    } else {
      seenVersions.add(entry.version);
    }
    if (!isValidIsoDate(entry.publishedAt)) {
      errors.push(`${prefix}.publishedAt must be a valid YYYY-MM-DD date`);
    }
    validateLocaleBlock(entry.zh, `${prefix}.zh`, errors);
    validateLocaleBlock(entry.en, `${prefix}.en`, errors);
  });

  if (options.requireVersion) {
    const found = findReleaseEntry(data, options.requireVersion, {
      allowBaseVersion: options.allowBaseVersion === true,
    });
    if (!found) {
      errors.push(
        `missing changelog entry for version ${options.requireVersion} in docs/changelog/releases.json`,
      );
    }
  }

  return { valid: errors.length === 0, errors };
}

export function findReleaseEntry(
  data,
  version,
  { allowBaseVersion = false } = {},
) {
  if (!data || !Array.isArray(data.releases)) return null;
  const exact = data.releases.find((entry) => entry.version === version);
  if (exact) return exact;
  if (allowBaseVersion) {
    const base = baseSemverOf(version);
    if (base !== version) {
      return data.releases.find((entry) => entry.version === base) ?? null;
    }
  }
  return null;
}

export function buildChangelogFeed(
  data,
  {
    version = null,
    maxEntries = 20,
    generatedAt = new Date().toISOString(),
  } = {},
) {
  const check = validateChangelogData(data);
  if (!check.valid) {
    throw new Error(
      `Invalid changelog source:\n- ${check.errors.join("\n- ")}`,
    );
  }
  const sorted = [...data.releases].sort((a, b) =>
    compareSemver(b.version, a.version),
  );
  const filtered = version
    ? sorted.filter((entry) => {
        if (entry.version === version) return true;
        if (compareSemver(entry.version, version) <= 0) return true;
        // Include matching base entry for prerelease versions like 0.2.1-rc.1.
        return entry.version === baseSemverOf(version);
      })
    : sorted;
  const limit =
    Number.isInteger(maxEntries) && maxEntries > 0 ? maxEntries : 20;
  return {
    schema: CHANGELOG_SCHEMA,
    generatedAt,
    releases: filtered.slice(0, limit).map((entry) => ({
      version: entry.version,
      publishedAt: entry.publishedAt,
      zh: {
        headline: entry.zh.headline,
        highlights: entry.zh.highlights.map((h) => ({
          icon: h.icon,
          title: h.title,
          summary: h.summary,
          ...(h.image ? { image: h.image } : {}),
        })),
        fixes: entry.zh.fixes ?? [],
      },
      en: {
        headline: entry.en.headline,
        highlights: entry.en.highlights.map((h) => ({
          icon: h.icon,
          title: h.title,
          summary: h.summary,
          ...(h.image ? { image: h.image } : {}),
        })),
        fixes: entry.en.fixes ?? [],
      },
    })),
  };
}

export function renderReleaseNotes(
  data,
  {
    version,
    prerelease = false,
    beta = true,
    allowBaseVersion = true,
    fallbackSha = null,
  } = {},
) {
  if (!version || !VERSION_RE.test(version)) {
    throw new Error(`Invalid version: ${version}`);
  }
  const check = validateChangelogData(data);
  if (!check.valid) {
    throw new Error(
      `Invalid changelog source:\n- ${check.errors.join("\n- ")}`,
    );
  }
  const entry = findReleaseEntry(data, version, { allowBaseVersion });
  const lines = [];
  if (prerelease) {
    lines.push(`> **Prerelease** for testing, not for general use.`, "");
  } else if (beta) {
    lines.push(
      `> **Beta release**: Linger Desktop ${version} is in active Beta.`,
      "",
    );
  }

  if (!entry) {
    lines.push(
      `Linger ${version}${fallbackSha ? ` (built from \`${fallbackSha.slice(0, 12)}\`)` : ""}.`,
      "",
      "Verify downloads against `SHA256SUMS.txt`.",
      "",
    );
    return lines.join("\n");
  }

  lines.push(`## ${entry.en.headline}`, "");
  lines.push("### Highlights", "");
  for (const h of entry.en.highlights) {
    lines.push(`- **${h.title}**: ${h.summary}`);
  }
  if (entry.en.fixes?.length) {
    lines.push("", "### Fixes", "");
    for (const fix of entry.en.fixes) {
      lines.push(`- ${fix}`);
    }
  }

  lines.push("", "---", "", `## ${entry.zh.headline}`, "");
  for (const h of entry.zh.highlights) {
    lines.push(`- **${h.title}**：${h.summary}`);
  }
  if (entry.zh.fixes?.length) {
    lines.push("");
    for (const fix of entry.zh.fixes) {
      lines.push(`- ${fix}`);
    }
  }

  lines.push(
    "",
    "---",
    "",
    "### Mobile app (Beta)",
    "",
    "- **iOS (TestFlight)**: [Join TestFlight Beta](https://testflight.apple.com/join/vgz851MA)",
    "- **Android (APK)**: [Linger-android-latest.apk](https://github.com/simplexai-labs/linger/releases/download/mobile-latest/Linger-android-latest.apk) ([SHA256SUMS.txt](https://github.com/simplexai-labs/linger/releases/download/mobile-latest/SHA256SUMS.txt))",
    "",
    "Verify downloads against `SHA256SUMS.txt`.",
    "",
  );
  return lines.join("\n");
}

function defaultGitExec(args, opts = {}) {
  try {
    return execFileSync("git", args, {
      cwd: opts.cwd ?? process.cwd(),
      encoding: "utf8",
      stdio: ["ignore", "pipe", "pipe"],
      maxBuffer: 16 * 1024 * 1024,
    }).trim();
  } catch (error) {
    if (opts.allowFailure) return "";
    throw error;
  }
}

const trimMax = (s, n) =>
  s.length <= n ? s : `${s.slice(0, n - 3).trimEnd()}...`;
const asSentence = (s) => (/[.!?]$/.test(s) ? s : `${s}.`);

export function sanitizeCommitSubject(subject) {
  if (typeof subject !== "string") return null;
  const cleaned = subject
    .replace(
      /\s*\(\s*(?:#\d+|(?:WHI|LIN)-\d+)(?:[,\s]+(?:#\d+|(?:WHI|LIN)-\d+))*\s*\)/gi,
      "",
    )
    .replace(/\s*\b(?:fixes|closes|refs|resolves)\s+#\d+\b/gi, "")
    .replace(/(?<!\w)#\d+\b|\b(?:WHI|LIN)-\d+\b/gi, "")
    .replace(/\(\s*[,;:/-]*\s*\)/g, "")
    .replace(/\s+/g, " ")
    .replace(/^[\s,;:/-]+|[\s,;:/-]+$/g, "")
    .trim();
  if (!cleaned || hasForbiddenContent(cleaned)) return null;
  const keepCase = /^(?:macOS|iOS|iMessage|iPadOS|llama\.cpp|xAI)\b/;
  return /^[a-z]/.test(cleaned) && !keepCase.test(cleaned)
    ? cleaned[0].toUpperCase() + cleaned.slice(1)
    : cleaned;
}

function iconForCommit(scope, type) {
  if (type === "perf") return "zap";
  for (const token of (scope ?? "").toLowerCase().split(/[^a-z0-9]+/)) {
    const found = SCOPE_ICONS.find(([re]) => re.test(token));
    if (found) return found[1];
  }
  return type === "fix" ? "wrench" : "sparkles";
}

function readLocalmodelsVersion(rawJson) {
  try {
    const tool = rawJson ? JSON.parse(rawJson)?.localmodelsTool : null;
    return (
      (typeof tool?.version === "string" && tool.version.trim()) ||
      /\/cli\/localmodels\/([^/]+)\//.exec(tool?.url ?? "")?.[1] ||
      null
    );
  } catch {
    return null;
  }
}

function detectLocalmodelsBump(git, since, ref) {
  if (!since) return null;
  const listDist = (r) =>
    git([
      "ls-tree",
      "--full-tree",
      "--name-only",
      r,
      "apps/desktop/distribution/",
    ])
      .split("\n")
      .filter((f) => f.endsWith(".json"));
  const baselineVersions = new Set(
    listDist(since)
      .map((f) => readLocalmodelsVersion(git(["show", `${since}:${f}`])))
      .filter(Boolean),
  );
  for (const file of listDist(ref)) {
    const to = readLocalmodelsVersion(git(["show", `${ref}:${file}`]));
    if (!to) continue;
    const from = readLocalmodelsVersion(git(["show", `${since}:${file}`]));
    if (from && to !== from) return { from, to };
    if (!from && !baselineVersions.has(to)) {
      return {
        from: baselineVersions.size === 1 ? [...baselineVersions][0] : null,
        to,
      };
    }
  }
  return null;
}

function detectBaselineTag(git, version, ref) {
  return (
    git(["tag", "--merged", ref, "-l", "desktop-v*", "app-v*"])
      .split("\n")
      .map((t) => /^(?:desktop|app)-v(\d+\.\d+\.\d+)$/.exec(t.trim()))
      .filter((m) => m && (!version || compareSemver(m[1], version) < 0))
      .sort((a, b) => compareSemver(b[1], a[1]))[0]?.[0] ?? null
  );
}

export function scaffoldChangelogEntry({
  version,
  publishedAt = new Date().toISOString().slice(0, 10),
  commits = [],
  localmodelsBump = null,
}) {
  if (typeof version !== "string" || !VERSION_RE.test(version)) {
    throw new Error(`Invalid version: ${version}`);
  }
  if (!isValidIsoDate(publishedAt)) {
    throw new Error(`Invalid date (expected YYYY-MM-DD): ${publishedAt}`);
  }

  const features = [];
  const fixesRaw = [];
  const seen = new Set();
  for (const raw of commits) {
    const trimmed = typeof raw === "string" ? raw.trim() : "";
    if (!trimmed) continue;
    const m = COMMIT_RE.exec(trimmed);
    const type = m ? m[1].toLowerCase() : "fix";
    if (m && IGNORED_TYPES.has(type)) continue;
    const clean = sanitizeCommitSubject(m ? m[4] : trimmed);
    if (!clean || seen.has(clean.toLowerCase())) continue;
    seen.add(clean.toLowerCase());
    if (type === "feat" || type === "perf") {
      features.push({
        scope: (m?.[2] ?? "").toLowerCase(),
        icon: iconForCommit(m?.[2], type),
        text: clean,
      });
    } else fixesRaw.push(clean);
  }

  const highlights = [];
  if (localmodelsBump?.to && !hasForbiddenContent(localmodelsBump.to)) {
    const from =
      localmodelsBump.from && !hasForbiddenContent(localmodelsBump.from)
        ? ` from ${localmodelsBump.from}`
        : "";
    highlights.push({
      icon: "cpu",
      title: trimMax(
        `Local models runtime updated to ${localmodelsBump.to}`,
        120,
      ),
      summary: `Updates the bundled local models runtime${from} to ${localmodelsBump.to}.`,
    });
  }
  const seenScopes = new Set();
  const primary = [];
  const secondary = [];
  for (const f of features) {
    if (f.scope && seenScopes.has(f.scope)) secondary.push(f);
    else {
      if (f.scope) seenScopes.add(f.scope);
      primary.push(f);
    }
  }
  for (const f of [...primary, ...secondary].slice(0, 3 - highlights.length)) {
    highlights.push({
      icon: f.icon,
      title: trimMax(f.text, 120),
      summary: asSentence(trimMax(f.text, 400)),
    });
  }
  if (highlights.length === 0) {
    highlights.push(
      fixesRaw.length > 0
        ? {
            icon: "wrench",
            title: "Reliability and bug fixes",
            summary: asSentence(trimMax(fixesRaw.slice(0, 2).join("; "), 400)),
          }
        : {
            icon: "sparkles",
            title: `Linger ${version} updates`,
            summary: `Includes stability and quality improvements for Linger ${version}.`,
          },
    );
  }

  const fixes = fixesRaw.slice(0, 8).map((item) => trimMax(item, 400));
  const combined =
    highlights.length >= 2
      ? `${highlights[0].title} and ${highlights[1].title}`
      : highlights[0].title;
  const en = {
    headline: trimMax(
      combined.length <= 140 ? combined : highlights[0].title,
      160,
    ),
    highlights,
    fixes,
  };
  return { version, publishedAt, zh: structuredClone(en), en };
}

export function prependChangelogEntry(data, entry) {
  const existing = validateChangelogData(data);
  if (!existing.valid)
    throw new Error(
      `Invalid changelog source:\n- ${existing.errors.join("\n- ")}`,
    );
  if (typeof entry?.version !== "string" || !VERSION_RE.test(entry.version))
    throw new Error(`Invalid version: ${entry?.version}`);
  if (data.releases.some((item) => item.version === entry.version)) {
    throw new Error(
      `duplicate version entry: ${entry.version} already exists in docs/changelog/releases.json`,
    );
  }
  const top = data.releases[0];
  if (top && compareSemver(entry.version, top.version) <= 0) {
    throw new Error(
      `version ${entry.version} must be strictly newer than top entry ${top.version}`,
    );
  }
  const next = { ...data, releases: [entry, ...data.releases] };
  const checked = validateChangelogData(next, {
    requireVersion: entry.version,
  });
  if (!checked.valid)
    throw new Error(
      `Scaffolded entry failed validation:\n- ${checked.errors.join("\n- ")}`,
    );
  return next;
}

export function scaffoldChangelogFromGit({
  version,
  since,
  ref = "HEAD",
  date = new Date().toISOString().slice(0, 10),
  cwd = process.cwd(),
  gitExec = defaultGitExec,
}) {
  if (typeof version !== "string" || !VERSION_RE.test(version))
    throw new Error(
      `scaffold requires a valid SemVer --version (got ${version})`,
    );
  if (!isValidIsoDate(date))
    throw new Error(`Invalid --date "${date}". Expected YYYY-MM-DD.`);
  const git = (args) => gitExec(args, { cwd, allowFailure: true });
  if (!git(["rev-parse", "--verify", `${ref}^{commit}`]))
    throw new Error(`Unknown git ref: ${ref}`);
  const sinceTag = since ?? detectBaselineTag(git, version, ref);
  if (since && !git(["rev-parse", "--verify", `${since}^{commit}`]))
    throw new Error(`Unknown --since ref: ${since}`);
  const logOut = git([
    "log",
    "--no-merges",
    "--format=%s",
    sinceTag ? `${sinceTag}..${ref}` : ref,
  ]);
  const commits = logOut ? logOut.split("\n").filter(Boolean) : [];
  const localmodelsBump = detectLocalmodelsBump(git, sinceTag, ref);
  const entry = scaffoldChangelogEntry({
    version,
    publishedAt: date,
    commits,
    localmodelsBump,
  });
  return { entry, sinceTag, ref, commitCount: commits.length, localmodelsBump };
}

async function runCli(argv) {
  const [command, ...rest] = argv;
  const flag = (name) => {
    const idx = rest.indexOf(name);
    if (idx < 0) return undefined;
    const value = rest[idx + 1];
    if (value === undefined || value.startsWith("--")) {
      throw new Error(`Flag ${name} requires a value`);
    }
    return value;
  };
  const has = (name) => rest.includes(name);
  const filePath = path.resolve(flag("--file") ?? DEFAULT_CHANGELOG_SOURCE);

  if (command === "scaffold") {
    const version = flag("--version");
    if (!version) throw new Error("scaffold requires --version <semver>");
    const result = scaffoldChangelogFromGit({
      version,
      since: flag("--since"),
      ref: flag("--ref") ?? "HEAD",
      date: flag("--date") ?? new Date().toISOString().slice(0, 10),
      cwd: process.cwd(),
    });
    if (has("--write")) {
      const data = JSON.parse(await readFile(filePath, "utf8"));
      const next = prependChangelogEntry(data, result.entry);
      await writeFile(filePath, `${JSON.stringify(next, null, 2)}\n`, "utf8");
      const rangeLabel = result.sinceTag
        ? `${result.sinceTag}..${result.ref}`
        : result.ref;
      process.stdout.write(
        `changelog: scaffolded ${version} into ${filePath} (${result.commitCount} commit(s) from ${rangeLabel})\n`,
      );
    } else {
      process.stdout.write(`${JSON.stringify(result.entry, null, 2)}\n`);
    }
    return;
  }

  const raw = await readFile(filePath, "utf8");
  const data = JSON.parse(raw);

  if (command === "validate") {
    const requireVersion = flag("--require-version");
    const allowBaseVersion = has("--allow-base-version");
    const result = validateChangelogData(data, {
      ...(requireVersion ? { requireVersion } : {}),
      allowBaseVersion,
    });
    if (!result.valid) {
      process.stderr.write(
        `changelog validation failed (${filePath}):\n- ${result.errors.join("\n- ")}\n`,
      );
      process.exit(1);
    }
    process.stdout.write(
      `changelog: valid (${data.releases.length} release(s)${requireVersion ? `, includes ${requireVersion}` : ""})\n`,
    );
    return;
  }

  if (command === "build") {
    const outPath = flag("--out");
    if (!outPath) throw new Error("build requires --out <path>");
    const version = flag("--version") ?? null;
    const maxEntries = flag("--max-entries")
      ? Number(flag("--max-entries"))
      : 20;
    const feed = buildChangelogFeed(data, { version, maxEntries });
    const absOut = path.resolve(outPath);
    await mkdir(path.dirname(absOut), { recursive: true });
    await writeFile(absOut, `${JSON.stringify(feed, null, 2)}\n`, "utf8");
    process.stdout.write(
      `changelog: wrote ${absOut} (${feed.releases.length} release(s))\n`,
    );
    return;
  }

  if (command === "render-notes") {
    const version = flag("--version");
    if (!version) throw new Error("render-notes requires --version <semver>");
    const markdown = renderReleaseNotes(data, {
      version,
      prerelease: has("--prerelease") || version.includes("-"),
      beta: !has("--no-beta"),
      allowBaseVersion: !has("--exact-version"),
      fallbackSha: flag("--sha") ?? null,
    });
    const outPath = flag("--out");
    if (outPath) {
      const absOut = path.resolve(outPath);
      await mkdir(path.dirname(absOut), { recursive: true });
      await writeFile(absOut, markdown, "utf8");
      process.stdout.write(`changelog: wrote notes to ${absOut}\n`);
    } else {
      process.stdout.write(markdown);
    }
    return;
  }

  throw new Error(
    `Unknown command: ${command ?? "(none)"}. Use validate, build, render-notes, or scaffold.`,
  );
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  runCli(process.argv.slice(2)).catch((error) => {
    process.stderr.write(
      `changelog: ${error instanceof Error ? error.message : String(error)}\n`,
    );
    process.exit(1);
  });
}
