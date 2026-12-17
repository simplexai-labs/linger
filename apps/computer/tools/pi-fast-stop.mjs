// Local-model Fast-Stop helpers and POSIX non-seekable stdin read guard for
// the managed Pi extension (staged alongside extensions/pi-mcp.mjs).

import { posix, win32 } from "node:path";
import { fileURLToPath } from "node:url";

const NON_SEEKABLE_STDIN_PATHS = new Set([
  "/dev/stdin",
  "/dev/fd/0",
  "/proc/self/fd/0",
  "/proc/thread-self/fd/0",
]);

const UNICODE_SPACES_PATTERN = /[\u00A0\u2000-\u200A\u202F\u205F\u3000]/gu;

/**
 * Refuses POSIX file `read` calls targeting non-seekable stdin device paths
 * (`/dev/stdin`, `/dev/fd/0`, `/proc/self/fd/0`, `/proc/thread-self/fd/0`)
 * before execution so models do not hit ESPIPE or stall on stdin, guiding them
 * to standalone `teamhub message send`. Mirrors Pi's `read` path normalization
 * (Unicode spaces, leading `@`, `file://` URLs, `.`/`..`, redundant slashes,
 * and relative resolution against `cwd`).
 */
export function refuseNonSeekableStdinRead(
  event,
  { platform = process.platform, cwd = process.cwd() } = {},
) {
  if (platform === "win32" || event?.toolName !== "read") {
    return undefined;
  }
  const rawPath = event?.input?.path;
  if (typeof rawPath !== "string") {
    return undefined;
  }
  let candidate = rawPath.replace(UNICODE_SPACES_PATTERN, " ").trim();
  if (candidate.startsWith("@")) {
    candidate = candidate.slice(1);
  }
  if (!candidate) {
    return undefined;
  }
  if (/^file:\/\//iu.test(candidate)) {
    try {
      candidate = fileURLToPath(candidate, { windows: false });
    } catch {
      return undefined;
    }
  }
  const effectiveCwd =
    typeof cwd === "string" && cwd.startsWith("/") ? cwd : "/";
  const normalized = posix
    .resolve(effectiveCwd, candidate)
    .replace(/\/+$/u, "");
  if (!NON_SEEKABLE_STDIN_PATHS.has(normalized)) {
    return undefined;
  }
  return {
    block: true,
    reason:
      `Cannot read "${normalized}" with the file \`read\` tool because stdin is a non-seekable pipe (ESPIPE). ` +
      'To deliver a visible Room reply, run a standalone shell command such as `teamhub message send --content "<your reply>"`, ' +
      "write a UTF-8 file and pass `teamhub message send --file <path>`, or pipe a quoted heredoc via `teamhub message send --file - <<'EOF'`.",
  };
}

const FAST_STOP_REJECTED_FLAGS = new Set([
  "--continuing",
  "--help",
  "-h",
  "--schema",
  "--version",
  "--dry-run",
]);

function isEligibleTeamHubSendTokens(tokens) {
  if (!Array.isArray(tokens) || tokens.length < 4) {
    return false;
  }
  const base = win32.basename(tokens[0].replace(/[\\/]+$/u, "")).toLowerCase();
  if (base !== "teamhub" && base !== "teamhub.exe" && base !== "teamhub.cmd") {
    return false;
  }
  if (tokens[1] !== "message") {
    return false;
  }
  if (tokens[2] !== "send") {
    return false;
  }
  for (let i = 3; i < tokens.length; i += 1) {
    const tok = tokens[i];
    if (FAST_STOP_REJECTED_FLAGS.has(tok) || tok.startsWith("--continuing=")) {
      return false;
    }
  }
  return true;
}

function validateBashHeredocBody(restText, heredoc) {
  const restLines = restText.split(/\r?\n/u);
  let closeIdx = -1;
  for (let lineIdx = 0; lineIdx < restLines.length; lineIdx += 1) {
    const candidate = heredoc.stripTabs
      ? restLines[lineIdx].replace(/^\t+/u, "")
      : restLines[lineIdx];
    if (candidate === heredoc.delim) {
      closeIdx = lineIdx;
      break;
    }
  }
  if (closeIdx < 0) {
    return false;
  }
  for (let lineIdx = closeIdx + 1; lineIdx < restLines.length; lineIdx += 1) {
    if (restLines[lineIdx].trim().length > 0) {
      return false;
    }
  }
  return true;
}

function tokenizeFastStopBash(script) {
  const effective = script.replace(/^(?:[ \t]*\r?\n)+/u, "");
  if (!effective) {
    return null;
  }
  const tokens = [];
  let current = "";
  let inToken = false;
  let heredoc = null;
  let restStart = effective.length;
  let idx = 0;
  while (idx < effective.length) {
    const ch = effective[idx];
    if (ch === " " || ch === "\t") {
      if (inToken) {
        tokens.push(current);
        current = "";
        inToken = false;
      }
      idx += 1;
      continue;
    }
    if (ch === "\n") {
      restStart = idx + 1;
      break;
    }
    if (ch === "\r") {
      if (effective[idx + 1] === "\n") {
        restStart = idx + 2;
        break;
      }
      return null;
    }
    if (ch === "<") {
      if (inToken && /^\d+$/u.test(current)) {
        return null;
      }
      if (inToken) {
        tokens.push(current);
        current = "";
        inToken = false;
      }
      if (heredoc !== null) {
        return null;
      }
      const match = /^<<(-?)[ \t]*'([A-Za-z0-9_.-]+)'(?=[ \t\r\n]|$)/u.exec(
        effective.slice(idx),
      );
      if (!match) {
        return null;
      }
      heredoc = { stripTabs: match[1] === "-", delim: match[2] };
      idx += match[0].length;
      continue;
    }
    if (
      ch === ";" ||
      ch === "&" ||
      ch === "|" ||
      ch === "(" ||
      ch === ")" ||
      ch === "{" ||
      ch === "}" ||
      ch === ">" ||
      ch === "`" ||
      ch === "$"
    ) {
      return null;
    }
    if (ch === "\\") {
      if (idx + 1 >= effective.length) return null;
      const next = effective[idx + 1];
      if (next === "\n") {
        idx += 2;
        continue;
      }
      if (next === "\r" && effective[idx + 2] === "\n") {
        idx += 3;
        continue;
      }
      if (next === "\r") return null;
      current += next;
      inToken = true;
      idx += 2;
      continue;
    }
    if (ch === "'") {
      inToken = true;
      idx += 1;
      let closed = false;
      while (idx < effective.length) {
        const qch = effective[idx];
        if (qch === "\n" || qch === "\r") return null;
        if (qch === "'") {
          closed = true;
          idx += 1;
          break;
        }
        current += qch;
        idx += 1;
      }
      if (!closed) return null;
      continue;
    }
    if (ch === '"') {
      inToken = true;
      idx += 1;
      let closed = false;
      while (idx < effective.length) {
        const qch = effective[idx];
        if (qch === "\\") {
          if (idx + 1 >= effective.length) return null;
          const next = effective[idx + 1];
          if (next === "\n") {
            idx += 2;
            continue;
          }
          if (next === "\r" && effective[idx + 2] === "\n") {
            idx += 3;
            continue;
          }
          if (next === "\r") return null;
          current += next;
          idx += 2;
          continue;
        }
        if (qch === "\n" || qch === "\r") return null;
        if (qch === '"') {
          closed = true;
          idx += 1;
          break;
        }
        if (
          qch === "`" ||
          (qch === "$" &&
            effective[idx + 1] !== undefined &&
            /[A-Za-z0-9_{(@*#?$!-]/u.test(effective[idx + 1]))
        ) {
          return null;
        }
        current += qch;
        idx += 1;
      }
      if (!closed) return null;
      continue;
    }
    current += ch;
    inToken = true;
    idx += 1;
  }
  if (inToken) {
    tokens.push(current);
  }

  const restText = effective.slice(restStart);
  if (heredoc) {
    if (
      restStart >= effective.length ||
      !validateBashHeredocBody(restText, heredoc)
    ) {
      return null;
    }
  } else if (restText.trim().length > 0) {
    return null;
  }
  return tokens;
}

function tokenizeFastStopPowerShell(script) {
  const effective = script.replace(/^(?:[ \t]*\r?\n)+/u, "");
  if (!effective) {
    return null;
  }
  const tokens = [];
  let current = "";
  let inToken = false;
  let idx = 0;
  while (idx < effective.length) {
    const ch = effective[idx];
    if (ch === " " || ch === "\t") {
      if (inToken) {
        tokens.push(current);
        current = "";
        inToken = false;
      }
      idx += 1;
      continue;
    }
    if (ch === "\n" || ch === "\r") {
      if (effective.slice(idx).trim().length > 0) {
        return null;
      }
      break;
    }
    if (ch === "@" && effective[idx + 1] === "'") {
      if (inToken) {
        return null;
      }
      const openMatch = /^@'[ \t]*\r?\n/u.exec(effective.slice(idx));
      if (!openMatch) {
        return null;
      }
      const bodyStart = idx + openMatch[0].length;
      const rest = effective.slice(bodyStart);
      const closeMatch = /(?:^|\r?\n)'@(?=[ \t]*(?:\r?\n|$))/u.exec(rest);
      if (!closeMatch) {
        return null;
      }
      tokens.push(rest.slice(0, closeMatch.index));
      idx = bodyStart + closeMatch.index + closeMatch[0].length;
      if (effective.slice(idx).trim().length > 0) {
        return null;
      }
      break;
    }
    if (ch === "@" && effective[idx + 1] === '"') {
      return null;
    }
    if (
      ch === ";" ||
      ch === "|" ||
      ch === "&" ||
      ch === ">" ||
      ch === "<" ||
      ch === "(" ||
      ch === ")" ||
      ch === "{" ||
      ch === "}" ||
      ch === "$"
    ) {
      return null;
    }
    if (ch === "`") {
      const contMatch = /^`[ \t]*\r?\n/u.exec(effective.slice(idx));
      if (contMatch) {
        if (inToken) {
          tokens.push(current);
          current = "";
          inToken = false;
        }
        idx += contMatch[0].length;
        continue;
      }
      if (effective[idx + 1] === "`") {
        current += "`";
        inToken = true;
        idx += 2;
        continue;
      }
      return null;
    }
    if (ch === "'") {
      inToken = true;
      idx += 1;
      let closed = false;
      while (idx < effective.length) {
        const qch = effective[idx];
        if (qch === "\n" || qch === "\r") return null;
        if (qch === "'") {
          if (effective[idx + 1] === "'") {
            current += "'";
            idx += 2;
            continue;
          }
          closed = true;
          idx += 1;
          break;
        }
        current += qch;
        idx += 1;
      }
      if (!closed) return null;
      continue;
    }
    if (ch === '"') {
      inToken = true;
      idx += 1;
      let closed = false;
      while (idx < effective.length) {
        const qch = effective[idx];
        if (qch === "\n" || qch === "\r") return null;
        if (qch === "`") {
          if (effective[idx + 1] === "`") {
            current += "`";
            idx += 2;
            continue;
          }
          return null;
        }
        if (
          qch === "$" &&
          effective[idx + 1] !== undefined &&
          /[A-Za-z0-9_{($?^]/u.test(effective[idx + 1])
        ) {
          return null;
        }
        if (qch === '"') {
          if (effective[idx + 1] === '"') {
            current += '"';
            idx += 2;
            continue;
          }
          closed = true;
          idx += 1;
          break;
        }
        current += qch;
        idx += 1;
      }
      if (!closed) return null;
      continue;
    }
    current += ch;
    inToken = true;
    idx += 1;
  }
  if (inToken) {
    tokens.push(current);
  }
  return tokens;
}

/**
 * Reports whether a shell tool command is a standalone, final
 * `teamhub message send` invocation safe to terminate the Pi turn loop
 * immediately upon success (zero follow-up LLM round trip).
 */
export function isFastStopEligibleShellCommand(
  toolName,
  command,
  { pipefailPrefix = "" } = {},
) {
  if (
    (toolName !== "bash" && toolName !== "powershell") ||
    typeof command !== "string"
  ) {
    return false;
  }
  let effective = command;
  if (
    toolName === "bash" &&
    pipefailPrefix &&
    effective.startsWith(pipefailPrefix)
  ) {
    effective = effective.slice(pipefailPrefix.length);
  }
  const tokens =
    toolName === "bash"
      ? tokenizeFastStopBash(effective)
      : tokenizeFastStopPowerShell(effective);
  return isEligibleTeamHubSendTokens(tokens);
}

/**
 * Wraps a Pi shell ToolDefinition so successful final `teamhub message send`
 * calls return `terminate: true`, letting Pi's agent loop finish without an
 * extra confirmation LLM turn.
 */
export function wrapShellToolForFastStop(
  definition,
  toolName,
  { enabled, onFastStop, pipefailPrefix = "" } = {},
) {
  if (!enabled || typeof definition?.execute !== "function") {
    return definition;
  }
  return {
    ...definition,
    async execute(toolCallId, params, signal, onUpdate, ctx) {
      const result = await definition.execute(
        toolCallId,
        params,
        signal,
        onUpdate,
        ctx,
      );
      if (
        result &&
        result.isError !== true &&
        isFastStopEligibleShellCommand(toolName, params?.command, {
          pipefailPrefix,
        })
      ) {
        onFastStop?.(toolCallId);
        return { ...result, terminate: true };
      }
      return result;
    },
  };
}

function isUserConvertedAgentMessage(msg) {
  if (!msg || typeof msg !== "object") {
    return false;
  }
  switch (msg.role) {
    case "user":
    case "custom":
    case "branchSummary":
    case "compactionSummary":
      return true;
    case "bashExecution":
      return msg.excludeFromContext !== true;
    default:
      return false;
  }
}

/**
 * Bridges Fast-Stop turn boundaries where one or more `toolResult` messages are
 * followed (possibly across intervening `system` messages) by a user-role
 * message with no closing `assistant` message in between. Inserting a minimal
 * deterministic synthetic assistant message keeps strict chat templates and
 * Anthropic's alternating user/assistant wire schema valid while preserving
 * byte-identical KV prefixes and any leading or mid-conversation `system`
 * messages. Returns `undefined` when no insertion is needed.
 */
export function insertFastStopClosingAssistantMessages(
  messages,
  fallbackModel,
) {
  if (!Array.isArray(messages) || messages.length === 0) {
    return undefined;
  }
  const out = [];
  let inserted = false;
  let lastNonSystemRole = "";
  let lastAssistant;
  let lastToolResultIndex = -1;
  let lastToolResultTimestamp = 0;

  for (const msg of messages) {
    if (msg?.role === "assistant") {
      lastNonSystemRole = "assistant";
      lastAssistant = msg;
      lastToolResultIndex = -1;
      lastToolResultTimestamp = 0;
      out.push(msg);
      continue;
    }
    if (msg?.role === "toolResult") {
      lastNonSystemRole = "toolResult";
      lastToolResultIndex = out.length;
      lastToolResultTimestamp =
        typeof msg.timestamp === "number" && Number.isFinite(msg.timestamp)
          ? msg.timestamp
          : 0;
      out.push(msg);
      continue;
    }
    if (isUserConvertedAgentMessage(msg)) {
      if (lastNonSystemRole === "toolResult" && lastToolResultIndex >= 0) {
        out.splice(lastToolResultIndex + 1, 0, {
          role: "assistant",
          api: lastAssistant?.api ?? fallbackModel?.api ?? "",
          provider: lastAssistant?.provider ?? fallbackModel?.provider ?? "",
          model: lastAssistant?.model ?? fallbackModel?.id ?? "",
          content: [
            { type: "text", text: "I have processed the tool results." },
          ],
          stopReason: "stop",
          usage: {
            input: 0,
            output: 0,
            cacheRead: 0,
            cacheWrite: 0,
            totalTokens: 0,
            cost: {
              input: 0,
              output: 0,
              cacheRead: 0,
              cacheWrite: 0,
              total: 0,
            },
          },
          timestamp: lastToolResultTimestamp,
        });
        inserted = true;
      }
      lastNonSystemRole = "user";
      lastToolResultIndex = -1;
      lastToolResultTimestamp = 0;
      out.push(msg);
      continue;
    }
    // `system` and ignored non-LLM roles stay transparent so insertion lands
    // immediately after the last `toolResult` and before intervening `system`
    // messages and the following user-role message; leading `messages[0]` is
    // never removed or moved.
    out.push(msg);
  }
  return inserted ? out : undefined;
}

/**
 * Reports whether an `agent_end` message list finished cleanly — either with a
 * normal `stop` assistant turn or a Fast-Stopped `toolUse` turn whose trailing
 * `toolResult` entries all succeeded via Fast-Stop.
 */
export function isCleanAgentEndReply(messages, fastStopToolCallIds) {
  if (!Array.isArray(messages)) {
    return false;
  }
  let lastAssistantIndex = -1;
  for (let i = messages.length - 1; i >= 0; i -= 1) {
    if (messages[i]?.role === "assistant") {
      lastAssistantIndex = i;
      break;
    }
  }
  if (lastAssistantIndex < 0) {
    return false;
  }
  const lastAssistant = messages[lastAssistantIndex];
  if (lastAssistant.stopReason === "stop") {
    return true;
  }
  if (
    lastAssistant.stopReason !== "toolUse" ||
    !fastStopToolCallIds ||
    !(fastStopToolCallIds.size > 0) ||
    typeof fastStopToolCallIds.has !== "function"
  ) {
    return false;
  }
  const trailing = messages.slice(lastAssistantIndex + 1);
  if (trailing.length === 0) {
    return false;
  }
  return trailing.every(
    (msg) =>
      msg?.role === "toolResult" &&
      msg.isError !== true &&
      fastStopToolCallIds.has(msg.toolCallId),
  );
}
