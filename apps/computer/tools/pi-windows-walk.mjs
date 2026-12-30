// Bounded offline glob matching, workspace ignore handling, cycle/junction-safe
// directory walking, and Windows built-in `find` override for the managed Pi
// extension (staged alongside extensions/pi-mcp.mjs).

import { AsyncLocalStorage } from "node:async_hooks";
import { constants as fsConstants } from "node:fs";
import {
  access,
  lstat,
  readdir,
  readFile,
  realpath,
  stat,
} from "node:fs/promises";
import { basename, join } from "node:path";
import { resolveWindowsBuiltinPath } from "./pi-windows-path-guards.mjs";

const DEFAULT_FIND_LIMIT = 1000;
export const MAX_WALK_ENTRIES = 100_000;
const MAX_WALK_DEPTH = 64;
const MAX_IGNORE_FILE_BYTES = 256 * 1024;

const findCallStorage = new AsyncLocalStorage();

export function escapeRegExp(text) {
  return text.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&");
}

function findMatchingBrace(pattern, openIndex) {
  let depth = 0;
  for (let i = openIndex; i < pattern.length; i += 1) {
    if (pattern[i] === "{") {
      depth += 1;
    } else if (pattern[i] === "}") {
      depth -= 1;
      if (depth === 0) {
        return i;
      }
    }
  }
  return -1;
}

function splitTopLevelBraceAlternatives(body) {
  const parts = [];
  let start = 0;
  let depth = 0;
  for (let i = 0; i < body.length; i += 1) {
    if (body[i] === "{") {
      depth += 1;
    } else if (body[i] === "}") {
      if (depth > 0) depth -= 1;
    } else if (body[i] === "," && depth === 0) {
      parts.push(body.slice(start, i));
      start = i + 1;
    }
  }
  parts.push(body.slice(start));
  return parts;
}

function escapeCharClassAtom(ch) {
  if (ch === "\\" || ch === "[" || ch === "]" || ch === "-" || ch === "^") {
    return `\\${ch}`;
  }
  return ch;
}

// Validates and escapes a glob `[...]` class for Unicode-mode RegExp so
// inverted ranges like `[a-Z]`, `[z-a]`, or `[9-0]` never raise SyntaxError.
function compileCharClass(body) {
  if (!body || body === "!" || body === "^") {
    return null;
  }
  let negated = false;
  let raw = body;
  if (raw.startsWith("!") || raw.startsWith("^")) {
    negated = true;
    raw = raw.slice(1);
  }
  if (!raw) {
    return null;
  }
  const chars = Array.from(raw);
  let out = "";
  let idx = 0;
  while (idx < chars.length) {
    if (idx + 2 < chars.length && chars[idx + 1] === "-") {
      const startCp = chars[idx].codePointAt(0);
      const endCp = chars[idx + 2].codePointAt(0);
      if (startCp === undefined || endCp === undefined || startCp > endCp) {
        return null;
      }
      out += `${escapeCharClassAtom(chars[idx])}-${escapeCharClassAtom(chars[idx + 2])}`;
      idx += 3;
      continue;
    }
    out += escapeCharClassAtom(chars[idx]);
    idx += 1;
  }
  return `[${negated ? "^" : ""}${out}]`;
}

function globPatternToRegexSource(pattern) {
  let out = "";
  for (let i = 0; i < pattern.length; i += 1) {
    const ch = pattern[i];
    if (ch === "*") {
      if (pattern[i + 1] === "*") {
        if (pattern[i + 2] === "/") {
          out += "(?:.*/)?";
          i += 2;
        } else {
          out += ".*";
          i += 1;
        }
      } else {
        out += "[^/]*";
      }
      continue;
    }
    if (ch === "?") {
      out += "[^/]";
      continue;
    }
    if (ch === "[") {
      const close = pattern.indexOf("]", i + 1);
      if (close > i + 1) {
        const compiledClass = compileCharClass(pattern.slice(i + 1, close));
        if (compiledClass !== null) {
          out += compiledClass;
          i = close;
          continue;
        }
      }
      out += "\\[";
      continue;
    }
    if (ch === "{") {
      const close = findMatchingBrace(pattern, i);
      if (close > i + 1) {
        const parts = splitTopLevelBraceAlternatives(
          pattern.slice(i + 1, close),
        );
        if (parts.length >= 2) {
          out += `(?:${parts.map(globPatternToRegexSource).join("|")})`;
          i = close;
          continue;
        }
      }
      out += "\\{";
      continue;
    }
    if (/[.+^$()|\\[\]{}]/u.test(ch)) {
      out += `\\${ch}`;
      continue;
    }
    out += ch;
  }
  return out;
}

/**
 * Compiles a glob pattern into a case-insensitive matcher without ever
 * throwing on unmatched brackets/braces or inverted character-class ranges.
 */
export function compileGlobMatcher(rawPattern) {
  let normalized = String(rawPattern ?? "")
    .replace(/\\/gu, "/")
    .trim();
  while (normalized.startsWith("./")) {
    normalized = normalized.slice(2);
  }
  let matchDirs = false;
  if (normalized.endsWith("/") && normalized.length > 1) {
    matchDirs = true;
    normalized = normalized.replace(/\/+$/u, "");
  }
  const matchBasename = !normalized.includes("/");
  if (!matchBasename && normalized.startsWith("/")) {
    normalized = normalized.slice(1);
  }
  let matcher;
  try {
    const regex = new RegExp(`^${globPatternToRegexSource(normalized)}$`, "iu");
    matcher = (candidate) => regex.test(candidate);
  } catch {
    try {
      const literalRegex = new RegExp(`^${escapeRegExp(normalized)}$`, "iu");
      matcher = (candidate) => literalRegex.test(candidate);
    } catch {
      const expectedLower = normalized.toLowerCase();
      matcher = (candidate) => candidate.toLowerCase() === expectedLower;
    }
  }
  return {
    matchBasename,
    matchDirs,
    test(relPosix, entryName) {
      return matcher(matchBasename ? entryName : relPosix);
    },
  };
}

function canonicalRealpathKey(p) {
  return process.platform === "win32" ? p.toLowerCase() : p;
}

function isDefaultIgnoredDir(lowerName) {
  return lowerName === ".git" || lowerName === "node_modules";
}

async function classifyDirent(entry, fullPath) {
  if (entry.isSymbolicLink()) return "symlink";
  if (entry.isDirectory()) return "directory";
  if (entry.isFile()) return "file";
  // Windows OneDrive Files On-Demand, reparse points, and some SMB/NTFS
  // volumes return UV_DIRENT_UNKNOWN where all Dirent predicates are false.
  try {
    const info = await lstat(fullPath);
    if (info.isSymbolicLink()) return "symlink";
    if (info.isDirectory()) return "directory";
    if (info.isFile()) return "file";
  } catch {
    return "other";
  }
  return "other";
}

function parseIgnoreRule(rawLine, { fromExtraIgnore = false } = {}) {
  const trimmed = String(rawLine ?? "").trim();
  if (!trimmed || (!fromExtraIgnore && trimmed.startsWith("#"))) {
    return undefined;
  }
  let negated = false;
  let body = trimmed;
  if (!fromExtraIgnore && body.startsWith("!")) {
    negated = true;
    body = body.slice(1).trim();
  }
  if (!body) {
    return undefined;
  }
  body = body.replace(/\\/gu, "/");
  let dirOnly = false;
  if (body.endsWith("/") && body.length > 1) {
    dirOnly = true;
    body = body.replace(/\/+$/u, "");
  }
  const hasTrailingGlobstar = body.endsWith("/**") && body.length > 3;
  const dirPrunePattern = hasTrailingGlobstar ? body.slice(0, -3) : body;
  const fileMatcher = compileGlobMatcher(body);
  const dirMatcher = hasTrailingGlobstar
    ? compileGlobMatcher(dirPrunePattern)
    : fileMatcher;
  return {
    negated,
    dirOnly,
    matches(relPosix, entryName, isDir) {
      if (dirOnly && !isDir) {
        return false;
      }
      if (isDir) {
        return (
          dirMatcher.test(relPosix, entryName) ||
          fileMatcher.test(relPosix, entryName)
        );
      }
      return fileMatcher.test(relPosix, entryName);
    },
  };
}

/**
 * Loads root `.gitignore`, `.ignore`, and `.fdignore` rules plus optional
 * extra ignore globs, skipping any malformed rule so one invalid ignore line
 * never breaks `find` or `grep`.
 */
export async function loadWorkspaceIgnoreMatcher(
  searchPath,
  extraIgnores = [],
) {
  const rules = [];
  for (const item of extraIgnores) {
    try {
      const rule = parseIgnoreRule(item, { fromExtraIgnore: true });
      if (rule) {
        rules.push(rule);
      }
    } catch {
      // Skip malformed ignore entries instead of failing the search.
    }
  }
  for (const filename of [".gitignore", ".ignore", ".fdignore"]) {
    const ignoreFile = join(searchPath, filename);
    let info;
    try {
      info = await stat(ignoreFile);
    } catch {
      continue;
    }
    if (!info.isFile() || info.size > MAX_IGNORE_FILE_BYTES) {
      continue;
    }
    let content;
    try {
      content = await readFile(ignoreFile, "utf-8");
    } catch {
      continue;
    }
    for (const line of content.split(/\r?\n/u)) {
      try {
        const rule = parseIgnoreRule(line);
        if (rule) {
          rules.push(rule);
        }
      } catch {
        // Skip malformed ignore lines so search remains resilient.
      }
    }
  }
  return {
    isIgnored(relPosix, entryName, isDir) {
      let ignored = false;
      for (const rule of rules) {
        if (rule.matches(relPosix, entryName, isDir)) {
          ignored = !rule.negated;
        }
      }
      return ignored;
    },
  };
}

export function formatWalkTruncatedNotice(maxWalkEntries) {
  return `Search stopped after ${maxWalkEntries} entries limit; narrow path or pattern`;
}

/**
 * Bounded cycle-safe pure-Node directory walker that ignores `.git`,
 * `node_modules`, and root `.gitignore`/`.ignore`/`.fdignore` rules, handles
 * `UV_DIRENT_UNKNOWN` via `lstat`, and follows first-level
 * `./playground/<entry>` symlinks / NTFS junctions without global symlink
 * traversal.
 */
export async function walkWorkspaceEntries(
  searchPath,
  {
    signal,
    ignorePatterns = [],
    maxWalkEntries = MAX_WALK_ENTRIES,
    readdirImpl = readdir,
    onFile,
    onDir,
    shouldStop,
  },
) {
  const visitedRealpaths = new Set();
  try {
    visitedRealpaths.add(canonicalRealpathKey(await realpath(searchPath)));
  } catch {
    // Proceed even if realpath fails on a synthetic path.
  }
  const ignoreMatcher = await loadWorkspaceIgnoreMatcher(
    searchPath,
    ignorePatterns,
  );
  const rootIsPlayground = basename(searchPath).toLowerCase() === "playground";
  let scanned = 0;
  let truncated = false;

  async function descendDir(fullPath, relPosix, name, depth) {
    let real;
    try {
      real = await realpath(fullPath);
    } catch {
      return;
    }
    const key = canonicalRealpathKey(real);
    if (visitedRealpaths.has(key)) {
      return;
    }
    visitedRealpaths.add(key);
    if (onDir) {
      await onDir(fullPath, relPosix, name);
    }
    if (!shouldStop()) {
      await visit(fullPath, relPosix, depth + 1);
    }
  }

  async function visit(absDir, relDir, depth) {
    if (signal?.aborted) {
      throw new Error("Operation aborted");
    }
    if (depth > MAX_WALK_DEPTH || shouldStop()) {
      return;
    }
    if (scanned >= maxWalkEntries) {
      truncated = true;
      return;
    }
    let entries;
    try {
      entries = await readdirImpl(absDir, { withFileTypes: true });
    } catch {
      return;
    }
    entries.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
    const allowChildJunctions =
      (relDir === "" && rootIsPlayground) ||
      relDir.toLowerCase() === "playground";

    for (const entry of entries) {
      if (signal?.aborted) {
        throw new Error("Operation aborted");
      }
      if (shouldStop()) {
        return;
      }
      if (scanned >= maxWalkEntries) {
        truncated = true;
        return;
      }
      scanned += 1;
      const name = entry.name;
      const lowerName = name.toLowerCase();
      const relPosix = relDir ? `${relDir}/${name}` : name;
      const fullPath = join(absDir, name);
      const kind = await classifyDirent(entry, fullPath);

      if (kind === "directory") {
        if (
          !isDefaultIgnoredDir(lowerName) &&
          !ignoreMatcher.isIgnored(relPosix, name, true)
        ) {
          await descendDir(fullPath, relPosix, name, depth);
        }
        continue;
      }

      if (kind === "symlink") {
        let info;
        try {
          info = await stat(fullPath);
        } catch {
          continue;
        }
        if (info.isDirectory()) {
          if (
            allowChildJunctions &&
            !isDefaultIgnoredDir(lowerName) &&
            !ignoreMatcher.isIgnored(relPosix, name, true)
          ) {
            await descendDir(fullPath, relPosix, name, depth);
          }
          continue;
        }
        if (info.isFile() && !ignoreMatcher.isIgnored(relPosix, name, false)) {
          await onFile(fullPath, relPosix, name);
        }
        continue;
      }

      if (kind === "file" && !ignoreMatcher.isIgnored(relPosix, name, false)) {
        await onFile(fullPath, relPosix, name);
      }
    }
  }

  await visit(searchPath, "", 0);
  return { truncated };
}

/**
 * Discovers unignored, non-cyclic first-level `./playground/<entry>`
 * directory symlinks / NTFS junctions so local `rg.exe` can search them as
 * explicit positional paths while honoring root `.gitignore`/`.ignore`/`.fdignore`.
 */
export async function discoverPlaygroundJunctions(
  searchPath,
  { readdirImpl = readdir, ignoreMatcher } = {},
) {
  const junctions = [];
  const visited = new Set();
  try {
    visited.add(canonicalRealpathKey(await realpath(searchPath)));
  } catch {
    return junctions;
  }
  const activeIgnore =
    ignoreMatcher ?? (await loadWorkspaceIgnoreMatcher(searchPath));
  const rootIsPlayground = basename(searchPath).toLowerCase() === "playground";
  const playgroundDir = rootIsPlayground
    ? searchPath
    : join(searchPath, "playground");
  if (!rootIsPlayground) {
    if (activeIgnore.isIgnored("playground", "playground", true)) {
      return junctions;
    }
    try {
      const info = await stat(playgroundDir);
      if (!info.isDirectory()) {
        return junctions;
      }
      visited.add(canonicalRealpathKey(await realpath(playgroundDir)));
    } catch {
      return junctions;
    }
  }
  let entries;
  try {
    entries = await readdirImpl(playgroundDir, { withFileTypes: true });
  } catch {
    return junctions;
  }
  entries.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
  for (const entry of entries) {
    const lower = entry.name.toLowerCase();
    const relPosix = rootIsPlayground ? entry.name : `playground/${entry.name}`;
    if (
      isDefaultIgnoredDir(lower) ||
      activeIgnore.isIgnored(relPosix, entry.name, true)
    ) {
      continue;
    }
    const fullPath = join(playgroundDir, entry.name);
    if ((await classifyDirent(entry, fullPath)) !== "symlink") {
      continue;
    }
    let info;
    let real;
    try {
      info = await stat(fullPath);
      if (!info.isDirectory()) {
        continue;
      }
      real = await realpath(fullPath);
    } catch {
      continue;
    }
    const key = canonicalRealpathKey(real);
    if (visited.has(key)) {
      continue;
    }
    visited.add(key);
    junctions.push(relPosix);
  }
  return junctions;
}

/**
 * Overrides Pi's built-in `find` tool on Windows with a bounded pure-Node glob
 * walker so offline hosts never download `fd` from GitHub and first-level
 * `./playground/<taskId>` NTFS junctions are traversed safely without cycles.
 */
export function registerWindowsFindTool(
  pi,
  {
    platform = process.platform,
    cwd = process.cwd(),
    homedir,
    homeDir,
    createToolDefinition,
    maxWalkEntries = MAX_WALK_ENTRIES,
    readdirImpl = readdir,
  } = {},
) {
  if (
    platform !== "win32" ||
    typeof pi?.registerTool !== "function" ||
    typeof createToolDefinition !== "function"
  ) {
    return false;
  }
  const resolvedHomeDir = homeDir ?? homedir;
  const operations = {
    async exists(targetPath) {
      try {
        await access(targetPath, fsConstants.F_OK);
        return true;
      } catch {
        return false;
      }
    },
    async glob(pattern, searchPath, opts = {}) {
      const callState = findCallStorage.getStore();
      const activeSignal = opts?.signal ?? callState?.signal;
      const maxResults = Math.max(
        1,
        Math.floor(opts?.limit ?? DEFAULT_FIND_LIMIT + 1),
      );
      const matcher = compileGlobMatcher(pattern);
      const ignorePatterns = Array.isArray(opts?.ignore) ? opts.ignore : [];
      const results = [];
      const { truncated } = await walkWorkspaceEntries(searchPath, {
        signal: activeSignal,
        ignorePatterns,
        maxWalkEntries,
        readdirImpl,
        shouldStop: () => results.length >= maxResults,
        onDir: matcher.matchDirs
          ? (_fullPath, relPosix, name) => {
              if (matcher.test(relPosix, name)) {
                results.push(`${relPosix}/`);
              }
            }
          : undefined,
        onFile: (_fullPath, relPosix, name) => {
          if (!matcher.matchDirs && matcher.test(relPosix, name)) {
            results.push(relPosix);
          }
        },
      });
      if (truncated && callState) {
        callState.walkTruncated = true;
      }
      return results;
    },
  };
  const tool = createToolDefinition(cwd, { operations });
  pi.registerTool({
    ...tool,
    async execute(toolCallId, params, signal, onUpdate, ctx) {
      const state = { signal, walkTruncated: false };
      const effectiveParams =
        typeof params?.path === "string" && params.path.trim()
          ? {
              ...params,
              path: resolveWindowsBuiltinPath(
                params.path,
                ctx?.cwd || cwd,
                resolvedHomeDir !== undefined
                  ? { homedir: resolvedHomeDir }
                  : undefined,
              ),
            }
          : params;
      const res = await findCallStorage.run(state, () =>
        tool.execute(toolCallId, effectiveParams, signal, onUpdate, ctx),
      );
      if (state.walkTruncated && res?.content?.[0]?.type === "text") {
        const notice = formatWalkTruncatedNotice(maxWalkEntries);
        res.content[0].text += `\n\n[${notice}]`;
        res.details = { ...(res.details ?? {}), walkTruncated: true };
      }
      return res;
    },
  });
  return true;
}
