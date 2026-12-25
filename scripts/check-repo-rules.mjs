// Offline static repository-rule gate enforcing documented conventions from
// AGENTS.md, apps/AGENTS.md, and skills/AGENTS.md. Runs in <1s as part of
// `make check-docs` and `make check-repository-gate`.
import { execFileSync } from "node:child_process";
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const repositoryRoot = fileURLToPath(new URL("..", import.meta.url));

const BUILTIN_PNPM_SUBCOMMANDS = new Set([
  "add",
  "approve-builds",
  "audit",
  "config",
  "create",
  "dlx",
  "env",
  "exec",
  "i",
  "init",
  "install",
  "list",
  "ls",
  "outdated",
  "pack",
  "prune",
  "publish",
  "rebuild",
  "remove",
  "rm",
  "run",
  "start",
  "store",
  "test",
  "up",
  "update",
  "vitest",
  "why",
]);

const STATIC_ASSET_EXTENSIONS = new Set([
  ".css",
  ".gif",
  ".ico",
  ".jpeg",
  ".jpg",
  ".json",
  ".png",
  ".svg",
  ".webp",
  ".woff",
  ".woff2",
]);

const APP_CHECK_TARGET_OVERRIDES = {
  "linger-installer": "check-installer",
};

export const DEFAULT_AGENTS_DOC_BUDGET = {
  maxLines: 250,
  maxBytes: 20_000,
};

// Explicit per-file ceilings: root AGENTS.md stays compact, and existing large
// app AGENTS.md files are ratcheted at their current size so prose cannot grow
// unboundedly without extracting focused documentation under docs/.
export const AGENTS_DOC_BUDGET_OVERRIDES = {
  "AGENTS.md": { maxLines: 185, maxBytes: 12_000 },
  "apps/desktop/AGENTS.md": { maxLines: 1791, maxBytes: 128_000 },
  "apps/teamhub/AGENTS.md": { maxLines: 1000, maxBytes: 71_700 },
  "apps/web/AGENTS.md": { maxLines: 935, maxBytes: 71_100 },
  "apps/computer/AGENTS.md": { maxLines: 903, maxBytes: 64_300 },
  "packages/local-installation/AGENTS.md": { maxLines: 903, maxBytes: 63_200 },
  "apps/node-services/src/agent/AGENTS.md": { maxLines: 632, maxBytes: 43_400 },
  "apps/voice-runtime/AGENTS.md": { maxLines: 87, maxBytes: 41_100 },
};

const SAFE_HOME_PATH_USERS = new Set([
  "admin",
  "alice",
  "bob",
  "dev",
  "example",
  "linger",
  "linuxbrew",
  "me",
  "name",
  "node",
  "owner",
  "runner",
  "ubuntu",
  "user",
  "username",
  "you",
]);

const ALLOWED_DOC_PRIVATE_IPS = new Map([
  ["docs/self-hosting.md", new Set(["192.168.1.10"])],
]);

const CJK_IDEOGRAPH_PATTERN = /[\u3400-\u4DBF\u4E00-\u9FFF\uF900-\uFAFF]/;
const PERSONAL_HOME_PATH_PATTERN =
  /(?:\/Users\/|\/home\/|[A-Za-z]:\\Users\\)([a-zA-Z0-9._-]+)[/\\]/g;
const PRIVATE_IPV4_PATTERN =
  /\b(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3})\b(?!\/(?:8|12|16|24)\b)/g;

function stripFencedCode(markdown) {
  const kept = [];
  let fence = null;
  for (const line of markdown.split("\n")) {
    const match = /^ {0,3}(`{3,}|~{3,})/.exec(line);
    if (fence) {
      if (
        match &&
        match[1][0] === fence.char &&
        match[1].length >= fence.length &&
        line.trim() === match[1]
      ) {
        fence = null;
      }
      continue;
    }
    if (match) {
      fence = { char: match[1][0], length: match[1].length };
      continue;
    }
    kept.push(line);
  }
  return kept.join("\n");
}

function stripJsComments(source) {
  // Preserve string and template literals while removing // and /* */ comments.
  return source.replace(
    /"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`|\/\/[^\n]*|\/\*[\s\S]*?\*\//g,
    (match) => {
      if (match.startsWith("//") || match.startsWith("/*")) {
        return match.replace(/[^\n]/g, " ");
      }
      return match;
    },
  );
}

export function parseMakefileTargets(makefileText) {
  const targets = new Set();
  for (const match of makefileText.matchAll(/^([a-zA-Z0-9_.-]+)\s*:(?!=)/gm)) {
    targets.add(match[1]);
  }
  return targets;
}

export function parseMakefileCheckLanes(makefileText) {
  const joined = makefileText.replace(/\\\r?\n/g, " ");
  const lanes = new Set();
  for (const lane of ["FAST_CHECKS", "HEAVY_CHECKS"]) {
    const match = new RegExp(`^${lane}\\s*:=\\s*(.*)$`, "m").exec(joined);
    if (!match) continue;
    for (const token of match[1].trim().split(/\s+/)) {
      if (token) lanes.add(token);
    }
  }
  return lanes;
}

/**
 * Rule 1 (doc-command-references): every root `make <target>` and `pnpm <script>`
 * command cited in inline code inside agent/product docs must resolve to a real
 * Makefile target or package.json script.
 */
export function checkDocCommandReferences({
  makefileText,
  packageScripts,
  documents,
}) {
  const makeTargets = parseMakefileTargets(makefileText);
  const pnpmScripts = new Set(Object.keys(packageScripts));
  const violations = [];

  for (const { file, content } of documents) {
    const text = stripFencedCode(content);

    for (const match of text.matchAll(/`make\s+([^`\n]+)`/g)) {
      const cleaned = match[1].replace(/\[[^\]]*\]/g, " ").trim();
      if (cleaned.startsWith("-")) continue;
      for (const token of cleaned.split(/\s+/)) {
        if (!token) continue;
        if (
          token === "&&" ||
          token === "||" ||
          token === ";" ||
          token === "|"
        ) {
          break;
        }
        if (
          token.startsWith("-") ||
          token.includes("=") ||
          /[<>{}$*]/.test(token)
        ) {
          continue;
        }
        if (!makeTargets.has(token)) {
          violations.push(
            `[doc-command-references] ${file}: unknown root make target "${token}" in ${match[0]}`,
          );
        }
      }
    }

    for (const match of text.matchAll(/`pnpm\s+([^`\n]+)`/g)) {
      const cleaned = match[1].replace(/\[[^\]]*\]/g, " ").trim();
      const first = cleaned.split(/\s+/)[0] ?? "";
      if (
        !first ||
        first.startsWith("-") ||
        /[<>{}$*]/.test(first) ||
        BUILTIN_PNPM_SUBCOMMANDS.has(first)
      ) {
        continue;
      }
      if (!pnpmScripts.has(first)) {
        violations.push(
          `[doc-command-references] ${file}: unknown root pnpm script "${first}" in ${match[0]}`,
        );
      }
    }
  }

  return violations;
}

/**
 * Rule 2 (cross-app-source-imports): non-test TS/JS files under `apps/<app>/src/`
 * must not import source code from another `apps/*` directory or app package.
 */
export function checkCrossAppSourceImports({ files, appPackages }) {
  const violations = [];
  const importPattern =
    /(?:import|export)\s+(?:[^"'`]*?\s+from\s+)?["']([^"']+)["']|\b(?:import|require)\(\s*["']([^"']+)["']\s*\)/g;

  for (const { file, content } of files) {
    const normalizedFile = file.replace(/\\/g, "/");
    const appMatch = /^apps\/([^/]+)\/src\//.exec(normalizedFile);
    if (!appMatch) continue;
    const currentApp = appMatch[1];
    const stripped = stripJsComments(content);

    for (const match of stripped.matchAll(importPattern)) {
      const specifier = match[1] ?? match[2] ?? "";
      if (!specifier) continue;

      if (specifier.startsWith(".")) {
        const resolved = path.posix.normalize(
          path.posix.join(path.posix.dirname(normalizedFile), specifier),
        );
        const targetMatch = /^apps\/([^/]+)\//.exec(resolved);
        if (!targetMatch || targetMatch[1] === currentApp) continue;
        const extension = path.posix.extname(resolved).toLowerCase();
        if (STATIC_ASSET_EXTENSIONS.has(extension)) continue;
        violations.push(
          `[cross-app-source-imports] ${normalizedFile}: imports "${specifier}" across app boundary into apps/${targetMatch[1]}`,
        );
        continue;
      }

      for (const [packageName, targetApp] of Object.entries(appPackages)) {
        if (targetApp === currentApp) continue;
        if (
          specifier === packageName ||
          specifier.startsWith(`${packageName}/`)
        ) {
          violations.push(
            `[cross-app-source-imports] ${normalizedFile}: imports app package "${specifier}" across app boundary into apps/${targetApp}`,
          );
          break;
        }
      }
    }
  }

  return violations;
}

/**
 * Rule 3 (app-boundary-registration): every deployable directory under `apps/*`
 * must have `AGENTS.md`, a root Makefile check target in FAST_CHECKS or
 * HEAVY_CHECKS, and a matching `scripts/check-plan.mjs` target entry.
 */
export function checkAppBoundaryRegistration({
  deployableApps,
  agentsFiles,
  makefileText,
  checkPlanText,
}) {
  const makeTargets = parseMakefileTargets(makefileText);
  const checkLanes = parseMakefileCheckLanes(makefileText);
  const planTargets = new Set(
    [...checkPlanText.matchAll(/target:\s*["']([^"']+)["']/g)].map(
      (match) => match[1],
    ),
  );
  const agentsSet = new Set(agentsFiles);
  const violations = [];

  for (const app of deployableApps) {
    const expectedAgents = `apps/${app}/AGENTS.md`;
    if (!agentsSet.has(expectedAgents)) {
      violations.push(
        `[app-boundary-registration] apps/${app}: missing ${expectedAgents}`,
      );
    }
    const target = APP_CHECK_TARGET_OVERRIDES[app] ?? `check-${app}`;
    if (!makeTargets.has(target)) {
      violations.push(
        `[app-boundary-registration] apps/${app}: missing root Makefile target "${target}"`,
      );
    }
    if (!checkLanes.has(target)) {
      violations.push(
        `[app-boundary-registration] apps/${app}: target "${target}" is not listed in FAST_CHECKS or HEAVY_CHECKS`,
      );
    }
    if (!planTargets.has(target)) {
      violations.push(
        `[app-boundary-registration] apps/${app}: target "${target}" is not registered in scripts/check-plan.mjs`,
      );
    }
  }

  return violations;
}

export function parseFrontmatterField(markdown, fieldName) {
  const frontmatter = /^---\r?\n([\s\S]*?)\r?\n---/.exec(markdown);
  if (!frontmatter) return null;
  const match = new RegExp(
    `^${fieldName}:\\s*(?:["']([^"'\\r\\n]+)["']|([^\\r\\n]+))\\s*$`,
    "m",
  ).exec(frontmatter[1]);
  if (!match) return null;
  return (match[1] ?? match[2] ?? "").trim();
}

/**
 * Rule 4 (skill-catalog-and-frontmatter): built-in Skill versions on disk must
 * match `skills/builtin/catalog.yaml` 1:1, and both built-in Skills and repo
 * `.agents/skills/*` must keep SKILL.md frontmatter `name` aligned with their
 * directory name.
 */
export function checkSkillCatalogAndFrontmatter({
  catalogYaml,
  builtinSkillDirs,
  builtinSkillDocs,
  agentSkillDocs,
}) {
  const violations = [];
  const catalogPaths = [
    ...catalogYaml.matchAll(/^\s*package_path:\s*(\S+)\s*$/gm),
  ].map((match) => match[1]);
  const catalogSet = new Set(catalogPaths);
  const diskSet = new Set(builtinSkillDirs);

  for (const packagePath of catalogPaths) {
    if (!diskSet.has(packagePath)) {
      violations.push(
        `[skill-catalog-and-frontmatter] skills/builtin/catalog.yaml: package_path "${packagePath}" does not exist on disk`,
      );
      continue;
    }
    const content = builtinSkillDocs.get(packagePath);
    if (content === undefined) {
      violations.push(
        `[skill-catalog-and-frontmatter] skills/${packagePath}: missing SKILL.md`,
      );
      continue;
    }
    const expectedName = packagePath.split("/")[1];
    const actualName = parseFrontmatterField(content, "name");
    if (actualName !== expectedName) {
      violations.push(
        `[skill-catalog-and-frontmatter] skills/${packagePath}/SKILL.md: frontmatter name "${actualName ?? "<missing>"}" must match directory "${expectedName}"`,
      );
    }
  }

  for (const diskPath of builtinSkillDirs) {
    if (!catalogSet.has(diskPath)) {
      violations.push(
        `[skill-catalog-and-frontmatter] skills/${diskPath}: version directory is not listed in skills/builtin/catalog.yaml`,
      );
    }
  }

  for (const [skillName, content] of agentSkillDocs.entries()) {
    if (content === null) {
      violations.push(
        `[skill-catalog-and-frontmatter] .agents/skills/${skillName}: missing SKILL.md`,
      );
      continue;
    }
    const actualName = parseFrontmatterField(content, "name");
    if (actualName !== skillName) {
      violations.push(
        `[skill-catalog-and-frontmatter] .agents/skills/${skillName}/SKILL.md: frontmatter name "${actualName ?? "<missing>"}" must match directory "${skillName}"`,
      );
    }
    const description = parseFrontmatterField(content, "description");
    if (!description) {
      violations.push(
        `[skill-catalog-and-frontmatter] .agents/skills/${skillName}/SKILL.md: frontmatter description is required`,
      );
    }
  }

  return violations;
}

/**
 * Rule 5 (agents-doc-budget): every `AGENTS.md` (and `CLAUDE.md`) stays within
 * its line and byte ceiling so agent context windows do not silently bloat.
 */
export function checkAgentsDocBudget({
  documents,
  defaultBudget = DEFAULT_AGENTS_DOC_BUDGET,
  overrides = AGENTS_DOC_BUDGET_OVERRIDES,
}) {
  const violations = [];
  for (const { file, content } of documents) {
    const budget = overrides[file] ?? defaultBudget;
    const lines =
      content === "" ? 0 : content.replace(/\r?\n$/, "").split(/\r?\n/).length;
    const bytes = Buffer.byteLength(content, "utf8");
    if (lines > budget.maxLines) {
      violations.push(
        `[agents-doc-budget] ${file}: ${lines} lines exceeds budget of ${budget.maxLines} lines`,
      );
    }
    if (bytes > budget.maxBytes) {
      violations.push(
        `[agents-doc-budget] ${file}: ${bytes} bytes exceeds budget of ${budget.maxBytes} bytes`,
      );
    }
  }
  return violations;
}

/**
 * Rule 6 (public-docs-hygiene): tracked non-exempt Markdown docs and skills
 * stay English-only (no CJK ideographs), free of personal home-directory paths,
 * and free of non-example RFC1918 private IPv4 addresses.
 */
export function checkPublicDocsHygiene({ documents }) {
  const violations = [];
  for (const { file, content } of documents) {
    const allowedIps = ALLOWED_DOC_PRIVATE_IPS.get(file);
    const lines = content.split(/\r?\n/);
    for (let index = 0; index < lines.length; index += 1) {
      const line = lines[index];
      const lineNumber = index + 1;
      if (CJK_IDEOGRAPH_PATTERN.test(line)) {
        violations.push(
          `[public-docs-hygiene] ${file}:${lineNumber}: contains CJK ideographs (repository docs are English-only)`,
        );
      }
      for (const match of line.matchAll(PERSONAL_HOME_PATH_PATTERN)) {
        const user = match[1].toLowerCase();
        if (!SAFE_HOME_PATH_USERS.has(user)) {
          violations.push(
            `[public-docs-hygiene] ${file}:${lineNumber}: contains personal home path "${match[0]}"`,
          );
        }
      }
      for (const match of line.matchAll(PRIVATE_IPV4_PATTERN)) {
        if (allowedIps?.has(match[0])) continue;
        violations.push(
          `[public-docs-hygiene] ${file}:${lineNumber}: contains non-example private IPv4 address "${match[0]}"`,
        );
      }
    }
  }
  return violations;
}

function listTrackedFiles(root, pathspecs = []) {
  return execFileSync("git", ["ls-files", "-z", ...pathspecs], {
    cwd: root,
    encoding: "utf8",
    maxBuffer: 64 * 1024 * 1024,
  })
    .split("\0")
    .filter((file) => file !== "" && existsSync(path.join(root, file)));
}

function isNonTestAppSource(file) {
  if (!/^apps\/[^/]+\/src\/.+\.(?:ts|tsx|mts|cts|js|mjs|cjs|jsx)$/.test(file)) {
    return false;
  }
  if (
    file.endsWith(".d.ts") ||
    /\.(?:test|spec)\.[^/]+$/.test(file) ||
    /\/(?:tests|e2e|fixtures)\//.test(file)
  ) {
    return false;
  }
  return true;
}

export function runRepoRuleChecks({ root = repositoryRoot } = {}) {
  const makefileText = readFileSync(path.join(root, "Makefile"), "utf8");
  const packageJson = JSON.parse(
    readFileSync(path.join(root, "package.json"), "utf8"),
  );
  const checkPlanText = readFileSync(
    path.join(root, "scripts/check-plan.mjs"),
    "utf8",
  );
  const catalogYaml = readFileSync(
    path.join(root, "skills/builtin/catalog.yaml"),
    "utf8",
  );

  const allTrackedMd = listTrackedFiles(root, ["*.md"]).filter(
    (file) =>
      !file.startsWith("skills/builtin/") &&
      !file.startsWith("apps/web/src/i18n/locales/") &&
      !file.startsWith("apps/desktop/src/i18n/locales/"),
  );

  const mdCache = new Map();
  const readMd = (file) => {
    if (!mdCache.has(file)) {
      mdCache.set(file, readFileSync(path.join(root, file), "utf8"));
    }
    return mdCache.get(file);
  };

  const commandDocs = allTrackedMd
    .filter(
      (file) =>
        file === "AGENTS.md" ||
        file.endsWith("/AGENTS.md") ||
        file === "README.md" ||
        file === "CONTRIBUTING.md" ||
        file.startsWith("docs/") ||
        file.startsWith(".agents/skills/"),
    )
    .map((file) => ({ file, content: readMd(file) }));

  const agentsDocs = allTrackedMd
    .filter(
      (file) =>
        file === "AGENTS.md" ||
        file.endsWith("/AGENTS.md") ||
        file === "CLAUDE.md" ||
        file.endsWith("/CLAUDE.md"),
    )
    .map((file) => ({ file, content: readMd(file) }));

  const hygieneDocs = allTrackedMd.map((file) => ({
    file,
    content: readMd(file),
  }));

  // Discover deployable apps and app package names.
  const appsRoot = path.join(root, "apps");
  const deployableApps = [];
  const appPackages = {};
  for (const entry of readdirSync(appsRoot, { withFileTypes: true })) {
    if (!entry.isDirectory()) continue;
    const appDir = path.join(appsRoot, entry.name);
    const pkgPath = path.join(appDir, "package.json");
    const hasPkg = existsSync(pkgPath);
    const hasGo =
      existsSync(path.join(appDir, "go.mod")) ||
      existsSync(path.join(appDir, "local-daemon/go.mod"));
    if (hasPkg || hasGo) {
      deployableApps.push(entry.name);
    }
    if (hasPkg) {
      const pkg = JSON.parse(readFileSync(pkgPath, "utf8"));
      if (pkg.name) appPackages[pkg.name] = entry.name;
    }
  }
  deployableApps.sort();

  const appSourceFiles = listTrackedFiles(root, ["apps/"])
    .filter(isNonTestAppSource)
    .map((file) => ({
      file,
      content: readFileSync(path.join(root, file), "utf8"),
    }));

  // Built-in skill directories and SKILL.md docs.
  const builtinRoot = path.join(root, "skills/builtin");
  const builtinSkillDirs = [];
  const builtinSkillDocs = new Map();
  for (const skillEntry of readdirSync(builtinRoot, { withFileTypes: true })) {
    if (!skillEntry.isDirectory()) continue;
    const skillDir = path.join(builtinRoot, skillEntry.name);
    for (const verEntry of readdirSync(skillDir, { withFileTypes: true })) {
      if (!verEntry.isDirectory()) continue;
      const packagePath = `builtin/${skillEntry.name}/${verEntry.name}`;
      builtinSkillDirs.push(packagePath);
      const skillMd = path.join(skillDir, verEntry.name, "SKILL.md");
      if (existsSync(skillMd)) {
        builtinSkillDocs.set(packagePath, readFileSync(skillMd, "utf8"));
      }
    }
  }
  builtinSkillDirs.sort();

  // Repo agent skills under .agents/skills/.
  const agentSkillsRoot = path.join(root, ".agents/skills");
  const agentSkillDocs = new Map();
  if (existsSync(agentSkillsRoot) && statSync(agentSkillsRoot).isDirectory()) {
    for (const entry of readdirSync(agentSkillsRoot, { withFileTypes: true })) {
      if (!entry.isDirectory()) continue;
      const skillMd = path.join(agentSkillsRoot, entry.name, "SKILL.md");
      agentSkillDocs.set(
        entry.name,
        existsSync(skillMd) ? readFileSync(skillMd, "utf8") : null,
      );
    }
  }

  const violations = [
    ...checkDocCommandReferences({
      makefileText,
      packageScripts: packageJson.scripts ?? {},
      documents: commandDocs,
    }),
    ...checkCrossAppSourceImports({
      files: appSourceFiles,
      appPackages,
    }),
    ...checkAppBoundaryRegistration({
      deployableApps,
      agentsFiles: agentsDocs.map((doc) => doc.file),
      makefileText,
      checkPlanText,
    }),
    ...checkSkillCatalogAndFrontmatter({
      catalogYaml,
      builtinSkillDirs,
      builtinSkillDocs,
      agentSkillDocs,
    }),
    ...checkAgentsDocBudget({ documents: agentsDocs }),
    ...checkPublicDocsHygiene({ documents: hygieneDocs }),
  ];

  return {
    violations,
    summary: {
      commandDocs: commandDocs.length,
      appSourceFiles: appSourceFiles.length,
      deployableApps: deployableApps.length,
      builtinSkills: builtinSkillDirs.length,
      agentSkills: agentSkillDocs.size,
      agentsDocs: agentsDocs.length,
      hygieneDocs: hygieneDocs.length,
    },
  };
}

function main() {
  const { violations, summary } = runRepoRuleChecks();
  if (violations.length > 0) {
    for (const violation of violations) {
      console.error(violation);
    }
    console.error(`${violations.length} repository rule violation(s)`);
    process.exit(1);
  }
  console.log(
    `Checked repository rules (${summary.commandDocs} command docs, ${summary.appSourceFiles} app sources, ${summary.deployableApps} apps, ${summary.builtinSkills} built-in skills, ${summary.agentSkills} agent skills, ${summary.agentsDocs} AGENTS.md budgets, ${summary.hygieneDocs} hygiene docs): all pass`,
  );
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? "").href) main();
