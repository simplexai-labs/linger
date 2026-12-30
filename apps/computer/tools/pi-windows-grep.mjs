// Offline-safe Windows built-in `grep` override for the managed Pi extension
// (staged alongside extensions/pi-mcp.mjs): uses an already-installed local
// `rg.exe` (with unignored `./playground/<entry>` junctions appended
// explicitly) or falls back to a bounded pure-Node UTF-8 search.

import { spawn } from "node:child_process";
import { statSync } from "node:fs";
import { readdir, readFile, stat } from "node:fs/promises";
import os from "node:os";
import { basename, delimiter, join, relative, resolve } from "node:path";
import { createInterface } from "node:readline";
import { resolveWindowsBuiltinPath } from "./pi-windows-path-guards.mjs";
import {
  MAX_WALK_ENTRIES,
  compileGlobMatcher,
  discoverPlaygroundJunctions,
  escapeRegExp,
  formatWalkTruncatedNotice,
  walkWorkspaceEntries,
} from "./pi-windows-walk.mjs";

const DEFAULT_GREP_LIMIT = 100;
const DEFAULT_MAX_BYTES = 51200;
const GREP_MAX_LINE_LENGTH = 500;
export const MAX_GREP_FILE_BYTES = 4 * 1024 * 1024;
const BINARY_PROBE_BYTES = 8192;

function isExistingRegularFile(filePath) {
  try {
    return statSync(filePath).isFile();
  } catch {
    return false;
  }
}

/**
 * Checks only for an already-installed local `rg.exe` on `PATH` or under
 * `~/.pi/agent/bin/rg.exe` without ever downloading anything from the network.
 */
export function findLocalRgExecutable({
  env = process.env,
  agentDir,
  binaryName = "rg.exe",
  pathDelimiter = delimiter,
} = {}) {
  const pathKey = Object.keys(env ?? {}).find(
    (key) => key.toLowerCase() === "path",
  );
  const pathVal = pathKey ? env[pathKey] : "";
  if (typeof pathVal === "string" && pathVal) {
    for (const rawDir of pathVal.split(pathDelimiter)) {
      const dir = rawDir.trim().replace(/^"(.*)"$/u, "$1");
      if (!dir) {
        continue;
      }
      const candidate = join(dir, binaryName);
      if (isExistingRegularFile(candidate)) {
        return candidate;
      }
    }
  }
  const effectiveAgentDir = agentDir || join(os.homedir(), ".pi", "agent");
  const localCandidate = join(effectiveAgentDir, "bin", binaryName);
  if (isExistingRegularFile(localCandidate)) {
    return localCandidate;
  }
  return undefined;
}

/**
 * Resolves a Windows `grep` target path using the shared built-in path
 * normalizer so `file://`, `/mnt/<drive>`, `/cygdrive/<drive>`, `/<drive>`,
 * `~`, and home env references stay consistent with the wide-search guard.
 */
export function resolveGrepSearchPath(searchDir, baseCwd, opts) {
  return resolveWindowsBuiltinPath(searchDir || ".", baseCwd, opts);
}

/**
 * Builds the `rg` argument vector for offline local ripgrep execution,
 * appending discovered unignored `./playground/<entry>` junctions as explicit
 * positional targets rather than passing `--follow`.
 */
export function buildLocalRgArgs({
  isDirectory,
  searchPath,
  junctionRelPaths = [],
  pattern,
  glob,
  ignoreCase = false,
  literal = false,
  contextValue = 0,
}) {
  const args = [
    "--no-config",
    "--json",
    "--line-number",
    "--color=never",
    "--hidden",
  ];
  if (ignoreCase) {
    args.push("--ignore-case");
  }
  if (literal) {
    args.push("--fixed-strings");
  }
  if (glob) {
    args.push("--glob", glob.replace(/^(!?)(?:\.\/)+/u, "$1"));
  }
  if (contextValue > 0) {
    args.push("--context", String(contextValue));
  }
  if (isDirectory) {
    args.push("--", pattern, ".", ...junctionRelPaths);
  } else {
    args.push("--", pattern, searchPath);
  }
  return args;
}

function decodeRgText(data) {
  if (typeof data?.text === "string") {
    return data.text;
  }
  if (typeof data?.bytes === "string") {
    return Buffer.from(data.bytes, "base64").toString("utf-8");
  }
  return "";
}

/**
 * Parses a single ripgrep `--json` line into a normalized `match` or `context`
 * event, returning `undefined` for blank lines, non-JSON output, or other
 * event types (`begin`, `end`, `summary`).
 */
export function parseRgJsonLine(raw) {
  if (typeof raw !== "string" || !raw.trim()) {
    return undefined;
  }
  let ev;
  try {
    ev = JSON.parse(raw);
  } catch {
    return undefined;
  }
  const isMatch = ev?.type === "match";
  if (!isMatch && ev?.type !== "context") {
    return undefined;
  }
  const filePath = decodeRgText(ev.data?.path);
  const lineNumber = ev.data?.line_number;
  if (!filePath || typeof lineNumber !== "number") {
    return undefined;
  }
  return {
    isMatch,
    filePath,
    lineNumber,
    lineText: decodeRgText(ev.data?.lines),
  };
}

function formatByteLimit(bytes, formatSizeFn) {
  if (bytes >= 1024 * 1024 && bytes % (1024 * 1024) === 0) {
    return `${bytes / (1024 * 1024)} MB`;
  }
  return formatSizeFn(bytes);
}

function formatSkippedLargeFilesNotice(
  skippedLargeFiles,
  maxFileBytes,
  formatSizeFn,
) {
  const limitLabel = formatByteLimit(maxFileBytes, formatSizeFn);
  return `${skippedLargeFiles} file(s) skipped because they exceed ${limitLabel} pure-Node grep limit`;
}

function formatGrepResult({
  outputLines,
  outputBytes,
  outputLineCount,
  matchCount,
  matchLimitReached,
  linesTruncated,
  walkTruncated = false,
  maxWalkEntries = MAX_WALK_ENTRIES,
  skippedLargeFiles = 0,
  skippedSingleFilePath,
  maxFileBytes = MAX_GREP_FILE_BYTES,
  effectiveLimit,
  truncateHeadFn,
  formatSizeFn,
}) {
  if (matchCount === 0 && skippedLargeFiles > 0 && skippedSingleFilePath) {
    const limitLabel = formatByteLimit(maxFileBytes, formatSizeFn);
    return {
      content: [
        {
          type: "text",
          text: `Skipped ${skippedSingleFilePath} (exceeds ${limitLabel} pure-Node grep file size limit; install/use ripgrep or read a smaller slice).`,
        },
      ],
      details: { skippedLargeFiles, maxFileBytes },
    };
  }
  const details = {};
  const notices = [];
  let output;
  if (matchCount === 0) {
    output = "No matches found";
  } else {
    const truncation = truncateHeadFn(outputLines.join("\n"), {
      maxLines: Number.MAX_SAFE_INTEGER,
      maxBytes: DEFAULT_MAX_BYTES,
    });
    truncation.totalLines = outputLineCount;
    truncation.totalBytes = Math.max(0, outputBytes - 1);
    output = truncation.content;
    if (matchLimitReached) {
      notices.push(
        `${effectiveLimit} matches limit reached. Use limit=${effectiveLimit * 2} for more, or refine pattern`,
      );
      details.matchLimitReached = effectiveLimit;
    }
    if (truncation.truncated) {
      notices.push(`${formatSizeFn(DEFAULT_MAX_BYTES)} limit reached`);
      details.truncation = truncation;
    }
    if (linesTruncated) {
      notices.push(
        `Some lines truncated to ${GREP_MAX_LINE_LENGTH} chars. Use read tool to see full lines`,
      );
      details.linesTruncated = true;
    }
  }
  if (walkTruncated) {
    notices.push(formatWalkTruncatedNotice(maxWalkEntries));
    details.walkTruncated = true;
  }
  if (skippedLargeFiles > 0) {
    notices.push(
      formatSkippedLargeFilesNotice(
        skippedLargeFiles,
        maxFileBytes,
        formatSizeFn,
      ),
    );
    details.skippedLargeFiles = skippedLargeFiles;
    details.maxFileBytes = maxFileBytes;
  }
  if (notices.length > 0) {
    output += `\n\n[${notices.join(". ")}]`;
  }
  return {
    content: [{ type: "text", text: output }],
    details: Object.keys(details).length > 0 ? details : undefined,
  };
}

function createGrepOutputBuffer(truncateLineFn) {
  const outputLines = [];
  let outputBytes = 0;
  let outputLineCount = 0;
  let linesTruncated = false;
  return {
    push(displayPath, lineNumber, lineText, isMatch) {
      const { text: truncatedText, wasTruncated } = truncateLineFn(
        lineText,
        GREP_MAX_LINE_LENGTH,
      );
      if (wasTruncated) {
        linesTruncated = true;
      }
      const line = isMatch
        ? `${displayPath}:${lineNumber}: ${truncatedText}`
        : `${displayPath}-${lineNumber}- ${truncatedText}`;
      if (outputBytes - 1 <= DEFAULT_MAX_BYTES) {
        outputLines.push(line);
      }
      outputBytes += Buffer.byteLength(line, "utf-8") + 1;
      outputLineCount += 1;
    },
    snapshot() {
      return { outputLines, outputBytes, outputLineCount, linesTruncated };
    },
  };
}

/**
 * Executes an already-installed local `rg` binary with `windowsHide: true`,
 * parsing its `--json` stream into Pi's grep output format and stopping early
 * once `effectiveLimit` matches (plus trailing context) are collected.
 */
export async function executeLocalRgGrep({
  rgPath,
  searchPath,
  isDirectory,
  junctionRelPaths = [],
  pattern,
  glob,
  ignoreCase,
  literal,
  contextValue,
  effectiveLimit,
  signal,
  spawnImpl = spawn,
  truncateHeadFn,
  truncateLineFn,
  formatSizeFn,
}) {
  return new Promise((resolvePromise, rejectPromise) => {
    if (signal?.aborted) {
      rejectPromise(new Error("Operation aborted"));
      return;
    }
    let settled = false;
    const settle = (fn) => {
      if (!settled) {
        settled = true;
        fn();
      }
    };
    const formatPath = (filePath) => {
      if (isDirectory) {
        const rel = relative(searchPath, resolve(searchPath, filePath));
        if (rel && !rel.startsWith("..")) {
          return rel.replace(/\\/gu, "/");
        }
      }
      return basename(filePath);
    };
    const args = buildLocalRgArgs({
      isDirectory,
      searchPath,
      junctionRelPaths,
      pattern,
      glob,
      ignoreCase,
      literal,
      contextValue,
    });
    const child = spawnImpl(rgPath, args, {
      cwd: isDirectory ? searchPath : undefined,
      stdio: ["ignore", "pipe", "pipe"],
      windowsHide: true,
    });
    const rl = createInterface({ input: child.stdout });
    const outputBuffer = createGrepOutputBuffer(truncateLineFn);
    let stderr = "";
    let matchCount = 0;
    let matchLimitReached = false;
    let aborted = false;
    let killedDueToLimit = false;
    const seenLineKeys = new Set();
    let lastFile;
    let limitHit = false;
    let trailingContextEnd = 0;
    let done = false;

    const cleanup = () => {
      rl.close();
      signal?.removeEventListener("abort", onAbort);
    };
    const stopChild = (dueToLimit = false) => {
      if (!child.killed) {
        killedDueToLimit = dueToLimit;
        child.kill();
      }
    };
    const onAbort = () => {
      aborted = true;
      stopChild(false);
    };
    signal?.addEventListener("abort", onAbort, { once: true });
    child.stderr?.on("data", (chunk) => {
      stderr += chunk.toString();
    });

    const finish = () => {
      done = true;
      stopChild(true);
    };
    const pushLine = (filePath, lineNumber, lineText, isMatch) => {
      const relativePath = formatPath(filePath);
      const lineKey = `${relativePath}\0${lineNumber}`;
      if (seenLineKeys.has(lineKey)) {
        return false;
      }
      seenLineKeys.add(lineKey);
      lastFile = filePath;
      outputBuffer.push(
        relativePath,
        lineNumber,
        lineText.replace(/\r?\n?$/u, ""),
        isMatch,
      );
      return true;
    };

    rl.on("line", (raw) => {
      if (done) {
        return;
      }
      const parsed = parseRgJsonLine(raw);
      if (!parsed) {
        return;
      }
      const { isMatch, filePath, lineNumber, lineText } = parsed;
      if (!limitHit) {
        const added = pushLine(filePath, lineNumber, lineText, isMatch);
        if (!added || !isMatch) {
          return;
        }
        matchCount += 1;
        if (matchCount >= effectiveLimit) {
          limitHit = true;
          trailingContextEnd = lineNumber + contextValue;
        }
        return;
      }
      const inWindow =
        filePath === lastFile && lineNumber <= trailingContextEnd;
      if (inWindow) {
        pushLine(filePath, lineNumber, lineText, false);
      }
      if (isMatch) {
        matchLimitReached = true;
      }
      if (matchLimitReached && !(inWindow && lineNumber < trailingContextEnd)) {
        finish();
      }
    });

    child.on("error", (error) => {
      cleanup();
      settle(() =>
        rejectPromise(new Error(`Failed to run ripgrep: ${error.message}`)),
      );
    });
    child.on("close", (code) => {
      cleanup();
      if (aborted) {
        settle(() => rejectPromise(new Error("Operation aborted")));
        return;
      }
      if (!killedDueToLimit && code !== 0 && code !== 1) {
        const errorMsg = stderr.trim() || `ripgrep exited with code ${code}`;
        settle(() => rejectPromise(new Error(errorMsg)));
        return;
      }
      settle(() =>
        resolvePromise(
          formatGrepResult({
            ...outputBuffer.snapshot(),
            matchCount,
            matchLimitReached,
            effectiveLimit,
            truncateHeadFn,
            formatSizeFn,
          }),
        ),
      );
    });
  });
}

function compileGrepPattern(pattern, { ignoreCase, literal }) {
  const source = literal ? escapeRegExp(pattern) : pattern;
  const flags = ignoreCase ? "iu" : "u";
  try {
    return new RegExp(source, flags);
  } catch (err) {
    if (literal) {
      throw err;
    }
    return new RegExp(source, ignoreCase ? "i" : "");
  }
}

function compileGrepGlobFilter(glob) {
  if (typeof glob !== "string" || !glob.trim()) {
    return undefined;
  }
  const cleaned = glob.trim().replace(/^(!?)(?:\.\/)+/u, "$1");
  const negated = cleaned.startsWith("!");
  const raw = negated ? cleaned.slice(1) : cleaned;
  if (!raw) {
    return undefined;
  }
  const matcher = compileGlobMatcher(raw);
  return (relPosix, name) => {
    const matched = matcher.test(relPosix, name);
    return negated ? !matched : matched;
  };
}

function isBinaryBuffer(buf) {
  const limit = Math.min(buf.length, BINARY_PROBE_BYTES);
  for (let i = 0; i < limit; i += 1) {
    if (buf[i] === 0) {
      return true;
    }
  }
  return false;
}

/**
 * Bounded pure-Node UTF-8 fallback grep used on Windows hosts without a local
 * `rg.exe`. Reports files skipped for exceeding `maxFileBytes` instead of
 * silently hiding them.
 */
export async function executePureNodeGrep({
  searchPath,
  isDirectory,
  pattern,
  glob,
  ignoreCase,
  literal,
  contextValue,
  effectiveLimit,
  maxWalkEntries,
  maxFileBytes = MAX_GREP_FILE_BYTES,
  readdirImpl,
  signal,
  truncateHeadFn,
  truncateLineFn,
  formatSizeFn,
}) {
  if (signal?.aborted) {
    throw new Error("Operation aborted");
  }
  const effectiveMaxFileBytes =
    typeof maxFileBytes === "number" && maxFileBytes > 0
      ? Math.floor(maxFileBytes)
      : MAX_GREP_FILE_BYTES;
  const regex = compileGrepPattern(pattern, { ignoreCase, literal });
  const globFilter = compileGrepGlobFilter(glob);

  const outputBuffer = createGrepOutputBuffer(truncateLineFn);
  let matchCount = 0;
  let matchLimitReached = false;
  let walkTruncated = false;
  let skippedLargeFiles = 0;
  let skippedSingleFilePath;

  const searchOneFile = async (fullPath, displayPath) => {
    if (signal?.aborted) {
      throw new Error("Operation aborted");
    }
    let info;
    try {
      info = await stat(fullPath);
    } catch {
      return;
    }
    if (!info.isFile()) {
      return;
    }
    if (info.size > effectiveMaxFileBytes) {
      skippedLargeFiles += 1;
      if (!isDirectory) {
        skippedSingleFilePath = displayPath;
      }
      return;
    }
    let buf;
    try {
      buf = await readFile(fullPath);
    } catch {
      return;
    }
    if (isBinaryBuffer(buf)) {
      return;
    }
    const text = buf.toString("utf-8");
    const rawLines = text.split(/\r?\n/u);
    if (rawLines.length > 0 && rawLines[rawLines.length - 1] === "") {
      rawLines.pop();
    }
    const matchingIndices = [];
    for (let idx = 0; idx < rawLines.length; idx += 1) {
      if (regex.test(rawLines[idx])) {
        if (matchCount >= effectiveLimit) {
          matchLimitReached = true;
          break;
        }
        matchingIndices.push(idx);
        matchCount += 1;
      }
    }
    if (matchingIndices.length === 0) {
      return;
    }
    const matchSet = new Set(matchingIndices);
    const emitIndices = new Set();
    for (const idx of matchingIndices) {
      const start = Math.max(0, idx - contextValue);
      const end = Math.min(rawLines.length - 1, idx + contextValue);
      for (let i = start; i <= end; i += 1) {
        emitIndices.add(i);
      }
    }
    const sorted = [...emitIndices].sort((a, b) => a - b);
    for (const idx of sorted) {
      outputBuffer.push(displayPath, idx + 1, rawLines[idx], matchSet.has(idx));
    }
  };

  if (!isDirectory) {
    await searchOneFile(searchPath, basename(searchPath));
  } else {
    const res = await walkWorkspaceEntries(searchPath, {
      signal,
      maxWalkEntries,
      readdirImpl,
      shouldStop: () => matchLimitReached,
      onFile: async (fullPath, relPosix, name) => {
        if (globFilter && !globFilter(relPosix, name)) {
          return;
        }
        await searchOneFile(fullPath, relPosix);
      },
    });
    walkTruncated = res.truncated;
  }

  return formatGrepResult({
    ...outputBuffer.snapshot(),
    matchCount,
    matchLimitReached,
    walkTruncated,
    maxWalkEntries,
    skippedLargeFiles,
    skippedSingleFilePath,
    maxFileBytes: effectiveMaxFileBytes,
    effectiveLimit,
    truncateHeadFn,
    formatSizeFn,
  });
}

/**
 * Overrides Pi's built-in `grep` tool on Windows so offline hosts never
 * download `rg` from GitHub, local `rg.exe` includes unignored
 * `./playground/<entry>` NTFS junctions explicitly without global `--follow`,
 * non-file/non-directory targets are rejected before spawning `rg`, and
 * missing `rg.exe` falls back to a bounded pure-Node UTF-8 line search.
 */
export function registerWindowsGrepTool(
  pi,
  {
    platform = process.platform,
    cwd = process.cwd(),
    homedir,
    homeDir,
    createToolDefinition,
    truncateHead: truncateHeadFn,
    truncateLine: truncateLineFn,
    formatSize: formatSizeFn = (bytes) => `${Math.round(bytes / 1024)}KB`,
    getAgentDir,
    findLocalRg,
    spawnImpl = spawn,
    maxWalkEntries = MAX_WALK_ENTRIES,
    maxFileBytes = MAX_GREP_FILE_BYTES,
    readdirImpl = readdir,
  } = {},
) {
  if (
    platform !== "win32" ||
    typeof pi?.registerTool !== "function" ||
    typeof createToolDefinition !== "function" ||
    typeof truncateHeadFn !== "function" ||
    typeof truncateLineFn !== "function"
  ) {
    return false;
  }
  const resolvedHomeDir = homeDir ?? homedir;
  const baseTool = createToolDefinition(cwd);
  const resolveLocalRg =
    typeof findLocalRg === "function"
      ? findLocalRg
      : () =>
          findLocalRgExecutable({
            agentDir:
              typeof getAgentDir === "function" ? getAgentDir() : undefined,
          });

  pi.registerTool({
    ...baseTool,
    async execute(
      _toolCallId,
      { pattern, path: searchDir, glob, ignoreCase, literal, context, limit },
      signal,
      _onUpdate,
      ctx,
    ) {
      if (signal?.aborted) {
        throw new Error("Operation aborted");
      }
      const searchPath = resolveGrepSearchPath(
        searchDir || ".",
        ctx?.cwd || cwd,
        resolvedHomeDir !== undefined
          ? { homedir: resolvedHomeDir }
          : undefined,
      );
      let searchStat;
      try {
        searchStat = await stat(searchPath);
      } catch {
        throw new Error(`Path not found: ${searchPath}`);
      }
      const isDirectory = searchStat.isDirectory();
      if (!isDirectory && !searchStat.isFile()) {
        throw new Error(
          `Cannot search "${searchPath}" because it is neither a regular file nor a directory.`,
        );
      }
      const contextValue =
        context && context > 0
          ? Math.min(Math.floor(context), Number.MAX_SAFE_INTEGER)
          : 0;
      const effectiveLimit = Math.max(
        1,
        Math.floor(limit ?? DEFAULT_GREP_LIMIT),
      );
      const rgPath = resolveLocalRg();
      if (rgPath) {
        const junctionRelPaths = isDirectory
          ? await discoverPlaygroundJunctions(searchPath, { readdirImpl })
          : [];
        return executeLocalRgGrep({
          rgPath,
          searchPath,
          isDirectory,
          junctionRelPaths,
          pattern,
          glob,
          ignoreCase: Boolean(ignoreCase),
          literal: Boolean(literal),
          contextValue,
          effectiveLimit,
          signal,
          spawnImpl,
          truncateHeadFn,
          truncateLineFn,
          formatSizeFn,
        });
      }
      return executePureNodeGrep({
        searchPath,
        isDirectory,
        pattern,
        glob,
        ignoreCase: Boolean(ignoreCase),
        literal: Boolean(literal),
        contextValue,
        effectiveLimit,
        maxWalkEntries,
        maxFileBytes,
        readdirImpl,
        signal,
        truncateHeadFn,
        truncateLineFn,
        formatSizeFn,
      });
    },
  });
  return true;
}
