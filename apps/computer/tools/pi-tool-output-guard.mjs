// Context-window-proportional single tool-result cap and lossless spill module
// for the managed Pi extension (staged alongside extensions/pi-mcp.mjs).

import { randomBytes } from "node:crypto";
import { writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { positiveInt } from "./pi-ui-obs-meta.mjs";

export const SMALL_CONTEXT_WINDOW_MAX_TOKENS = 65536;

export const SMALL_WINDOW_CAPPED_TOOLS = new Set([
  "read",
  "bash",
  "powershell",
  "grep",
  "find",
  "ls",
]);

/**
 * Computes the single tool-result UTF-8 byte cap for small context windows
 * (<= 65536 tokens) so one large file read or shell output cannot consume the
 * entire compaction keep-recent window; returns undefined above 65536 tokens.
 */
export function smallWindowToolOutputMaxBytes(contextWindow) {
  const cw = positiveInt(contextWindow);
  if (cw === undefined || cw > SMALL_CONTEXT_WINDOW_MAX_TOKENS) {
    return undefined;
  }
  return Math.min(51200, Math.max(8192, Math.floor(cw * 0.375)));
}

function sliceUtf8HeadBytes(buf, maxBytes) {
  if (maxBytes <= 0) {
    return "";
  }
  if (buf.length <= maxBytes) {
    return buf.toString("utf8");
  }
  let end = maxBytes;
  while (end > 0 && (buf[end] & 0xc0) === 0x80) {
    end -= 1;
  }
  return buf.subarray(0, end).toString("utf8");
}

function sliceUtf8TailBytes(buf, maxBytes) {
  if (maxBytes <= 0) {
    return "";
  }
  if (buf.length <= maxBytes) {
    return buf.toString("utf8");
  }
  let start = buf.length - maxBytes;
  while (start < buf.length && (buf[start] & 0xc0) === 0x80) {
    start += 1;
  }
  return buf.subarray(start).toString("utf8");
}

function countTextLines(text) {
  if (!text) {
    return 0;
  }
  return text.split("\n").length;
}

function writeSpillFile(fullBuf, spillDir) {
  try {
    const dir =
      typeof spillDir === "string" && spillDir.trim() ? spillDir : tmpdir();
    const candidate = join(
      dir,
      `linger-tool-output-${randomBytes(8).toString("hex")}.txt`,
    );
    writeFileSync(candidate, fullBuf, { mode: 0o600, flag: "wx" });
    return candidate;
  } catch {
    return undefined;
  }
}

function truncateReadOutput({
  combinedText,
  fullBuf,
  totalBytes,
  contextWindow,
  effectiveMaxBytes,
  startLine,
  inputPath,
  existingFullOutputPath,
  spillDir,
}) {
  const totalLines = countTextLines(combinedText);
  const formatReadNotice = (keptBytes, endLine) =>
    `\n\n[Output truncated for ${contextWindow}-token context window: showing ${keptBytes} of ${totalBytes} bytes (lines ${startLine}-${endLine}). Call read again with offset=${endLine + 1} to continue.]`;
  const worstCaseNoticeBytes = Buffer.byteLength(
    formatReadNotice(totalBytes, startLine + Math.max(1, totalLines)),
    "utf8",
  );
  const bodyBudget = Math.max(0, effectiveMaxBytes - worstCaseNoticeBytes);
  let keptText = sliceUtf8HeadBytes(fullBuf, bodyBudget);
  let truncatedMidLine = false;
  if (
    keptText.length < combinedText.length &&
    combinedText[keptText.length] !== "\n"
  ) {
    const lastNewline = keptText.lastIndexOf("\n");
    if (lastNewline > 0) {
      keptText = keptText.slice(0, lastNewline);
    } else {
      truncatedMidLine = true;
    }
  }
  if (!truncatedMidLine) {
    const keptBytes = Buffer.byteLength(keptText, "utf8");
    const keptLines = countTextLines(keptText);
    const endLine = startLine + Math.max(1, keptLines) - 1;
    return keptText + formatReadNotice(keptBytes, endLine);
  }

  // When a workspace file path is known, point directly at the source file
  // instead of copying Pi's already-bounded slice into a temporary spill file.
  const spillPath = inputPath
    ? undefined
    : (existingFullOutputPath ?? writeSpillFile(fullBuf, spillDir));
  const formatReadMidLineNotice = (keptBytes, endLine, hasMoreLines) => {
    const inspectPart = inputPath
      ? ` Use bash or python to inspect the rest of line ${endLine} in ${inputPath}.`
      : spillPath
        ? ` Full output saved to ${spillPath}; use bash or python to inspect the rest of line ${endLine}.`
        : ` Use bash or python to inspect the rest of line ${endLine}.`;
    const moreLinesPart = hasMoreLines
      ? ` For subsequent lines, call read with offset=${endLine + 1}.`
      : "";
    return `\n\n[Output truncated for ${contextWindow}-token context window: showing ${keptBytes} of ${totalBytes} bytes (line ${endLine} truncated mid-line).${inspectPart}${moreLinesPart}]`;
  };
  const worstCaseMidLineNoticeBytes = Buffer.byteLength(
    formatReadMidLineNotice(
      totalBytes,
      startLine + Math.max(1, totalLines),
      true,
    ),
    "utf8",
  );
  const midLineBodyBudget = Math.max(
    0,
    effectiveMaxBytes - worstCaseMidLineNoticeBytes,
  );
  keptText = sliceUtf8HeadBytes(fullBuf, midLineBodyBudget);
  const keptBytes = Buffer.byteLength(keptText, "utf8");
  const endLine = startLine + Math.max(1, countTextLines(keptText)) - 1;
  const hasMoreLines = startLine + totalLines - 1 > endLine;
  return keptText + formatReadMidLineNotice(keptBytes, endLine, hasMoreLines);
}

function truncateShellOrSearchOutput({
  fullBuf,
  totalBytes,
  contextWindow,
  effectiveMaxBytes,
  existingFullOutputPath,
  spillDir,
}) {
  const spillPath = existingFullOutputPath ?? writeSpillFile(fullBuf, spillDir);
  const formatShellNotice = (omittedBytes) =>
    spillPath
      ? `\n\n[... ${omittedBytes} bytes omitted to fit ${contextWindow}-token context window. Full output saved to ${spillPath}; use read with offset/limit to inspect more.]`
      : `\n\n[... ${omittedBytes} bytes omitted to fit ${contextWindow}-token context window.]`;
  const worstCaseNoticeBytes =
    Buffer.byteLength(formatShellNotice(totalBytes), "utf8") + 2;
  const bodyBudget = Math.max(0, effectiveMaxBytes - worstCaseNoticeBytes);
  const headBudget = Math.floor(bodyBudget * 0.6);
  const tailBudget = bodyBudget - headBudget;
  const headText = sliceUtf8HeadBytes(fullBuf, headBudget);
  const tailText = sliceUtf8TailBytes(fullBuf, tailBudget);
  const keptBytes =
    Buffer.byteLength(headText, "utf8") + Buffer.byteLength(tailText, "utf8");
  const omittedBytes = Math.max(0, totalBytes - keptBytes);
  const notice = formatShellNotice(omittedBytes);
  return bodyBudget > 0
    ? `${headText}${notice}\n\n${tailText}`
    : notice.trimStart();
}

/**
 * Bounds oversized text results from built-in read/shell/search tools on small
 * context windows (<= 65536 tokens) without altering image blocks, loop-guard
 * warning blocks, or MCP tools. File reads truncate cleanly at line/UTF-8
 * boundaries with an offset hint (referencing `input.path` directly on
 * mid-line truncations or spilling when `input.path` is absent); shell/search
 * tools retain a 60% head + 40% tail preview and reuse
 * `event.details.fullOutputPath` or spill to a private 0600 temp file.
 */
export function registerSmallWindowToolOutputGuard(pi, opts = {}, deps = {}) {
  if (typeof pi?.on !== "function") {
    return false;
  }
  const isLoopGuardWarningBlock =
    typeof deps?.isLoopGuardWarningBlock === "function"
      ? deps.isLoopGuardWarningBlock
      : typeof opts?.isLoopGuardWarningBlock === "function"
        ? opts.isLoopGuardWarningBlock
        : () => false;

  pi.on("tool_result", (event, ctx) => {
    if (event?.parentToolCallId !== undefined) {
      return undefined;
    }
    if (!SMALL_WINDOW_CAPPED_TOOLS.has(event?.toolName)) {
      return undefined;
    }
    const contextWindow = positiveInt(ctx?.model?.contextWindow);
    const maxBytes = smallWindowToolOutputMaxBytes(contextWindow);
    if (maxBytes === undefined) {
      return undefined;
    }
    if (!Array.isArray(event?.content) || event.content.length === 0) {
      return undefined;
    }
    const textParts = [];
    const warningBlocks = [];
    let warningBytes = 0;
    let firstTextIndex = -1;
    for (let i = 0; i < event.content.length; i += 1) {
      const block = event.content[i];
      if (isLoopGuardWarningBlock(block)) {
        warningBlocks.push(block);
        if (typeof block?.text === "string") {
          warningBytes += Buffer.byteLength(block.text, "utf8");
        }
        continue;
      }
      if (block?.type === "text" && typeof block.text === "string") {
        if (firstTextIndex === -1) {
          firstTextIndex = i;
        }
        textParts.push(block.text);
      }
    }
    if (textParts.length === 0) {
      return undefined;
    }
    const combinedText =
      textParts.length === 1 ? textParts[0] : textParts.join("\n");
    const fullBuf = Buffer.from(combinedText, "utf8");
    const totalBytes = fullBuf.length;
    if (totalBytes <= maxBytes) {
      return undefined;
    }

    const effectiveMaxBytes = Math.max(0, maxBytes - warningBytes);
    const existingFullOutputPath =
      typeof event?.details?.fullOutputPath === "string" &&
      event.details.fullOutputPath.trim() !== ""
        ? event.details.fullOutputPath.trim()
        : undefined;

    let truncatedText;
    if (event.toolName === "read") {
      const inputPath =
        typeof event?.input?.path === "string" && event.input.path.trim() !== ""
          ? event.input.path.trim()
          : undefined;
      truncatedText = truncateReadOutput({
        combinedText,
        fullBuf,
        totalBytes,
        contextWindow,
        effectiveMaxBytes,
        startLine: positiveInt(event?.input?.offset) ?? 1,
        inputPath,
        existingFullOutputPath,
        spillDir: opts?.spillDir,
      });
    } else {
      truncatedText = truncateShellOrSearchOutput({
        fullBuf,
        totalBytes,
        contextWindow,
        effectiveMaxBytes,
        existingFullOutputPath,
        spillDir: opts?.spillDir,
      });
    }

    const nextContent = [];
    for (let i = 0; i < event.content.length; i += 1) {
      const block = event.content[i];
      if (isLoopGuardWarningBlock(block)) {
        continue;
      }
      if (block?.type === "text" && typeof block.text === "string") {
        if (i === firstTextIndex) {
          nextContent.push({ ...block, text: truncatedText });
        }
        continue;
      }
      nextContent.push(block);
    }
    nextContent.push(...warningBlocks);
    return { content: nextContent };
  });
  return true;
}
