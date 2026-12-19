// The ordinary repeat guard compares complete tool arguments. A scan can
// change just one offset each turn and still spend thousands of calls on a file.
const WARN_AFTER = 3;
const STOP_AFTER = 5;
const WARNING =
  "\n\n[Linger loop guard] Reading one character per call. Read a range in one call or finish with what you have.";
const STOPPED =
  "[Linger loop guard] Stopped the Run after repeated one-character file reads.";

// Keep changing page numbers, filenames and polling counters out of the guard.
// Check where the number occurs rather than parsing a complete shell program.
const PYTHON_READ_CALL = /\.read(?:_text|_bytes)?\s*\(/iu;
const GET_CONTENT_CALL = /\bGet-Content\b/giu;

function hasCompletedRead(source) {
  if (PYTHON_READ_CALL.test(source)) return true;
  let lastGetContent;
  for (const match of source.matchAll(GET_CONTENT_CALL)) lastGetContent = match;
  if (!lastGetContent || lastGetContent.index === undefined) return false;
  let depth = 0;
  for (
    let index = lastGetContent.index + lastGetContent[0].length;
    index < source.length;
    index += 1
  ) {
    const char = source[index];
    if (char === "(") depth += 1;
    if (char === ")") {
      if (depth === 0) return true;
      depth -= 1;
    }
    if (depth === 0 && (char === ";" || char === "\r" || char === "\n")) {
      return true;
    }
  }
  return false;
}

function usesAssignedReadOffset(command, end, variable) {
  if (!variable) return false;
  const escaped = variable.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&");
  const pattern = new RegExp(`\\[${escaped}\\]`, "gu");
  for (const match of command.slice(end).matchAll(pattern)) {
    if (hasCompletedRead(command.slice(0, end + match.index))) return true;
  }
  return false;
}

function isReadOffset(command, start, end) {
  const prefix = command.slice(0, start).trim();
  const suffix = command.slice(end);
  const readCall = /\.read(?:_text|_bytes)?\s*\(|\bGet-Content\b/iu;
  if (/^cut[ \t]+-[bc]$/u.test(prefix)) {
    return /^[ \t]+\S/u.test(suffix) && !/[;&|<>$\x60\r\n]/u.test(suffix);
  }
  if (/^dd[ \t]/u.test(prefix)) {
    return (
      prefix.endsWith(" skip=") && command.split(/\s+/u).includes("count=1")
    );
  }
  if (!readCall.test(command)) return false;
  const next = suffix.trimStart();
  if (prefix.endsWith("=") && next.startsWith(";")) {
    // A changing retry counter can accompany the same status-file read.
    // Require an assigned offset to be used as the subscript of an already
    // opened read result, not as the file-selection subscript.
    const variable = prefix
      .slice(0, -1)
      .trimEnd()
      .split(/[^\w$]+/u)
      .at(-1);
    return usesAssignedReadOffset(command, end, variable);
  }
  return (
    ((prefix.endsWith("[") || prefix.endsWith("+")) &&
      next.startsWith("]") &&
      hasCompletedRead(prefix)) ||
    (prefix.endsWith(".seek(") && next.startsWith(")"))
  );
}

// Find the first difference, then expand to the *whole* decimal field so
// that e.g. 19 -> 20 and 99 -> 100 work. Every other byte must stay fixed.
function advancingOffset(before, after) {
  if (before === after) return undefined;
  let start = 0;
  while (start < before.length && before[start] === after[start]) start++;
  while (start > 0 && isDigit(before[start - 1])) start--;
  let oldEnd = start;
  let newEnd = start;
  while (isDigit(before[oldEnd])) oldEnd++;
  while (isDigit(after[newEnd])) newEnd++;
  if (
    oldEnd === start ||
    newEnd === start ||
    before.slice(oldEnd) !== after.slice(newEnd)
  ) {
    return undefined;
  }
  const previous = Number(before.slice(start, oldEnd));
  const current = Number(after.slice(start, newEnd));
  if (
    Number.isSafeInteger(current) &&
    current === previous + 1 &&
    isReadOffset(after, start, newEnd)
  ) {
    return start;
  }
  return undefined;
}

function isDigit(char) {
  return char >= "0" && char <= "9";
}

function nextRead(message, last, stableJson) {
  if (message.stopReason !== "toolUse" && message.stopReason !== "stop")
    return undefined;
  if (!Array.isArray(message.content)) return undefined;
  const calls = message.content.filter((block) => block?.type === "toolCall");
  if (calls.length !== 1) return undefined;
  const [call] = calls;
  if (call.name !== "bash" && call.name !== "powershell") return undefined;
  const { command, ...options } = call.arguments ?? {};
  if (!call.id || typeof command !== "string") return undefined;

  const key = stableJson(options);
  const position =
    last?.toolName === call.name && last.key === key
      ? advancingOffset(last.command, command)
      : undefined;
  const continued =
    position !== undefined && (last.count === 1 || last.position === position);
  return {
    id: call.id,
    toolName: call.name,
    command,
    key,
    position,
    count: continued ? last.count + 1 : 1,
  };
}

function singleCharacter(event, read) {
  if (
    event.toolCallId !== read.id ||
    event.toolName !== read.toolName ||
    event.isError ||
    event.parentToolCallId !== undefined ||
    !Array.isArray(event.content) ||
    event.content.length !== 1
  )
    return false;
  const [block] = event.content;
  if (block?.type !== "text" || typeof block.text !== "string") return false;
  // At most a surrogate pair and CRLF. Avoid expanding large shell output.
  return (
    block.text.length <= 4 &&
    [...block.text.replace(/\r?\n$/u, "")].length === 1
  );
}

export function registerCharacterScanGuard(pi, stableJson) {
  if (typeof pi?.on !== "function") return;
  let pending;
  let last;
  const blocked = new WeakSet();
  function reset() {
    pending = undefined;
    last = undefined;
  }
  for (const name of [
    "session_start",
    "before_agent_start",
    "agent_start",
    "agent_end",
    "agent_settled",
  ]) {
    pi.on(name, reset);
  }

  pi.on("message_end", ({ message }) => {
    // Pi delivers tool_result first, then message_end for the toolResult.
    // Preserve the completed read, but never count a missing result.
    if (message?.role === "toolResult") {
      pending = undefined;
      return;
    }
    if (message?.role === "system") return;
    if (message?.role !== "assistant") return reset();
    pending = nextRead(message, last, stableJson);
    last = undefined;
    if (!pending || pending.count <= STOP_AFTER) return;
    pending = undefined;
    const stopped = { ...message, stopReason: "error", errorMessage: STOPPED };
    blocked.add(message);
    blocked.add(stopped);
    return { message: stopped };
  });

  pi.on("tool_result", (event) => {
    const read = pending;
    pending = undefined;
    if (!read || !singleCharacter(event, read)) return;
    last = read;
    if (read.count !== WARN_AFTER) return;
    return {
      content: [...event.content, { type: "text", text: WARNING }],
      ...(event.structuredContent !== undefined
        ? { structuredContent: event.structuredContent }
        : {}),
    };
  });

  pi.on("turn_end", ({ message, messageEntryId, entries = [] }) => {
    if (!blocked.delete(message) || !messageEntryId) return;
    return {
      entries: [
        ...entries,
        { type: "context_edit", targetId: messageEntryId, replacement: null },
      ],
    };
  });
}
