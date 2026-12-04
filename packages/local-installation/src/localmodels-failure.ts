/** Turns a failed localmodels run into a short cause and a redacted log. */
import { stripVTControlCharacters } from "node:util";
import { redact } from "./redaction.js";

export interface LocalmodelsFailure {
  /** The upstream error code, when its JSON error line was present. */
  code?: string;
  /** The upstream stack cause code (for example STACK_REPLAN_FAILED), when present. */
  causeCode?: string;
  /**
   * The upstream reason code of the first failed component (for example
   * OUT_OF_MEMORY) in a failed stack apply result, when present.
   */
  reasonCode?: string;
  /** Free and required GPU memory of a STACK_VRAM_INSUFFICIENT failure, when given. */
  gpuMemory?: GpuMemoryShortfall;
  /** One redacted line naming the cause, fit for the setup page. */
  cause?: string;
  /** Redacted stdout and stderr, split to fit installer log events. */
  log: string[];
}

/** How much GPU memory was free and how much the local model needed, in bytes. */
export interface GpuMemoryShortfall {
  freeBytes: number;
  requiredBytes: number;
}

/** Reads a shortfall only when both counts are non-negative safe integers. */
export function gpuMemoryShortfall(
  freeBytes: unknown,
  requiredBytes: unknown,
): GpuMemoryShortfall | undefined {
  const count = (value: unknown): value is number =>
    typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
  return count(freeBytes) && count(requiredBytes)
    ? { freeBytes, requiredBytes }
    : undefined;
}

/** A byte count in GiB with one decimal, labelled GB as the setup page does. */
export function formatGiB(bytes: number): string {
  return `${(bytes / 1024 ** 3).toFixed(1)} GB`;
}

/** "7.7 GB free, 6.0 GB needed" for a GPU memory shortfall. */
export function formatGpuMemoryShortfall(
  shortfall: GpuMemoryShortfall,
): string {
  return `${formatGiB(shortfall.freeBytes)} free, ${formatGiB(shortfall.requiredBytes)} needed`;
}

/** Diagnostic extracted from a failed localmodels stderr stream. */
export interface LocalmodelsStderrFailure {
  code?: string;
  message: string;
}

/** Options controlling shared localmodels stderr diagnostic extraction. */
export interface StderrCauseOptions {
  /**
   * When true, require an explicit or recognized error signal (error prefix,
   * Python exception, runtime-state owner refusal, or failure keyword) instead
   * of surfacing arbitrary trailing status lines such as "starting up"/"ready".
   */
  requireErrorSignal?: boolean;
  /**
   * Optional secret redactor applied before JSON parsing and line truncation
   * (and re-applied to decoded JSON error strings before truncation).
   */
  redactText?: (text: string) => string;
}

/**
 * Trims upstream text and collapses accidental double periods (`..`, while
 * preserving ellipses `...`).
 */
export function normalizeFailurePunctuation(text: string): string {
  return text.trim().replace(/(?<!\.)\.{2}(\s|$)/g, ".$1");
}

function isHighSurrogate(codeUnit: number): boolean {
  return codeUnit >= 0xd800 && codeUnit <= 0xdbff;
}

function isLowSurrogate(codeUnit: number): boolean {
  return codeUnit >= 0xdc00 && codeUnit <= 0xdfff;
}

function sliceSafePrefix(text: string, limit: number): string {
  if (text.length <= limit) return text;
  let end = limit;
  if (end > 0 && isHighSurrogate(text.charCodeAt(end - 1))) {
    end -= 1;
  }
  return text.slice(0, end);
}

/**
 * Joins a base message, optional redacted detail clause, and optional suffix
 * with single terminal punctuation so upstream sentences ending in a period
 * never produce double periods (`..`).
 */
export function formatLocalmodelsFailureMessage(
  prefix: string,
  detail: string | undefined,
  suffix?: string,
): string {
  const cleanPrefix = prefix.trim().replace(/\.+$/, "");
  const cleanDetail = detail
    ? normalizeFailurePunctuation(
        sliceSafePrefix(
          redactLocalmodelsOutput(detail).replace(/\s+/g, " ").trim(),
          300,
        ),
      )
    : "";
  const head = cleanDetail ? `${cleanPrefix}: ${cleanDetail}` : cleanPrefix;
  const punctuated = /[.!?…]$/.test(head) ? head : `${head}.`;
  const cleanSuffix = suffix?.trim();
  return cleanSuffix ? `${punctuated} ${cleanSuffix}` : punctuated;
}

const LOG_PART = 1800;
const LOG_PARTS = 8;
const MAX_STDERR_SCAN_CHARS = 32_768;
const MAX_STDERR_WINDOW_CHARS = 16_384;

const RUNTIME_STATE = /\bruntime state\b/i;
const FOREIGN_OR_UNREADABLE = /\b(?:foreign|unreadable)\b/i;
const OWNER = /\bowner\b/i;
const FOREIGN_OR_UNREADABLE_OWNER = /\b(?:foreign|unreadable)\s+owner\b/i;
const PROGRESS_JSON_KINDS = new Set(["progress", "stage"]);
const PYTHON_TRACEBACK_HEADER = /^Traceback \(most recent call last\):$/i;
const PYTHON_CHAIN_LINE =
  /^(?:During handling of the above exception, another exception occurred:|The above exception was the direct cause of the following exception:)$/i;
const PYTHON_FRAME_LINE = /^File ".+", line \d+/;
const PYTHON_CARET_LINE = /^[~^]+$/;
const PYTHON_WARNING_LINE =
  /^(?:.+:\d+:\s*[A-Za-z_]*Warning:|(?:Deprecation|Future|PendingDeprecation|User|Runtime|Syntax|Import|Resource|Bytes|Encoding|NotOpenSSL|InsecureRequest)?Warning:)/i;
const DEBUG_LOG_LINE = /^(?:DEBUG|INFO|TRACE)\s*[:|-]/i;
const EXPLICIT_ERROR_LINE =
  /^(?:error|fatal|critical)\s*:|:\s*error\s*:|^[A-Za-z_][\w.]*(?:Error|Exception|SystemExit|KeyboardInterrupt)\s*:/i;
const EMBEDDED_ERROR_ANCHOR =
  /(?:^|\s)(?:(?:error|fatal|critical)\s*:|[A-Za-z_][\w.]*(?:Error|Exception|SystemExit|KeyboardInterrupt)\s*:)/gi;
const RECOGNIZED_ERROR_LINE =
  /\b(?:failed|failure|denied|refused|forbidden|unauthorized|unreadable|invalid|corrupt(?:ed)?|cannot|could not|unable to|no such file|not found|timed out|timeout|permission|not permitted|eacces|eperm|enoent|econnrefused|econnreset|etimedout|traceback|exception|panic|aborted|killed|segmentation fault)\b/i;

// Chained left-most searches instead of one regex with two `.*` gaps keep a
// long line full of near matches linear: the earliest match of each part is
// enough to prove some ordered match exists.
function searchAfter(text: string, pattern: RegExp, from: number): number {
  if (from < 0) return -1;
  const at = text.slice(from).search(pattern);
  return at < 0 ? -1 : from + at;
}

/**
 * Returns where a fail-closed runtime-state owner refusal starts in `text`
 * ("Runtime state has a foreign or unreadable owner", or "foreign owner ...
 * runtime state"), or -1 when there is none.
 */
function runtimeStateOwnerIndex(text: string): number {
  const state = text.search(RUNTIME_STATE);
  if (state >= 0) {
    const foreign = searchAfter(text, FOREIGN_OR_UNREADABLE, state);
    if (searchAfter(text, OWNER, foreign) >= 0) return state;
  }
  const owner = text.search(FOREIGN_OR_UNREADABLE_OWNER);
  return searchAfter(text, RUNTIME_STATE, owner) >= 0 ? owner : -1;
}

/** Returns true when a diagnostic describes a fail-closed runtime-state owner refusal. */
export function isRuntimeStateOwnerMessage(message: string): boolean {
  return runtimeStateOwnerIndex(message) >= 0;
}

// A refusal past the 300-character cap would be cut off, so a long line keeps
// only the part from the refusal on.
function ownerSegment(line: string): string | undefined {
  const at = runtimeStateOwnerIndex(line);
  if (at < 0) return undefined;
  return line.length > 300 ? line.slice(at) : line;
}

/**
 * Takes at most `maxChars` from the end of `text` on a valid UTF-16 code-point
 * boundary, dropping any bisected first line (or leading partial token on a
 * single-line stream) so a credential straddling the cut cannot leak its suffix.
 */
export function sliceSafeStderrTail(text: string, maxChars = 32_768): string {
  if (text.length <= maxChars) return text;
  let start = text.length - maxChars;
  if (start < text.length && isLowSurrogate(text.charCodeAt(start))) {
    start += 1;
  }
  let tail = text.slice(start);
  const contentEnd = tail.trimEnd().length;
  const interior = tail.slice(0, contentEnd);
  const firstBreak = interior.search(/[\r\n]/);
  if (firstBreak >= 0) {
    const afterBreak =
      tail[firstBreak] === "\r" && tail[firstBreak + 1] === "\n"
        ? firstBreak + 2
        : firstBreak + 1;
    tail = tail.slice(afterBreak);
  } else {
    const firstSpace = interior.search(/\s/);
    tail =
      firstSpace >= 0 ? tail.slice(firstSpace + 1).replace(/^[ \t]+/, "") : "";
  }
  if (tail.length > 0 && isLowSurrogate(tail.charCodeAt(0))) {
    tail = tail.slice(1);
  }
  return tail;
}

/**
 * Takes at most `maxChars` from the start of `text` on a valid UTF-16
 * code-point boundary, dropping any bisected trailing line (or bisected
 * trailing token on a single-line stream when a meaningful prefix remains).
 */
export function sliceSafeStderrHead(text: string, maxChars = 16_384): string {
  if (text.length <= maxChars) return text;
  let end = maxChars;
  if (end > 0 && isHighSurrogate(text.charCodeAt(end - 1))) {
    end -= 1;
  }
  let head = text.slice(0, end);
  const lastBreak = Math.max(head.lastIndexOf("\n"), head.lastIndexOf("\r"));
  if (lastBreak > 0 && head.slice(0, lastBreak).trim().length > 0) {
    head = head.slice(0, lastBreak);
  } else {
    const lastSpace = head.search(/\s[^\s]*$/);
    if (lastSpace > 0) {
      const prefix = head.slice(0, lastSpace);
      if (prefix.replace(/^(?:error|fatal|critical)\s*:\s*/i, "").trim()) {
        head = prefix;
      }
    }
  }
  if (head.length > 0 && isHighSurrogate(head.charCodeAt(head.length - 1))) {
    head = head.slice(0, -1);
  }
  return head;
}

/** Removes credentials, signed URL parameters and terminal bytes. */
export function redactLocalmodelsOutput(text: string): string {
  let scrubbedQueries = stripVTControlCharacters(text);
  if (scrubbedQueries.includes("?")) {
    if (scrubbedQueries.includes("://")) {
      // Negative lookbehind + bounded RFC 3986 scheme length enter once per
      // token so hyphen-heavy strings never backtrack quadratically.
      scrubbedQueries = scrubbedQueries.replace(
        /(?<![a-z0-9+.-])([a-z][a-z0-9+.-]{0,31}:\/\/[^\s?#"')\]}>]+)\?(?:\[REDACTED\]|[^\s"'<>)\]}])*/gi,
        "$1?[REDACTED]",
      );
    }
    // Scrub credential-bearing query parameters on scheme-less paths too.
    scrubbedQueries = scrubbedQueries.replace(
      /([?&](?:api[_-]?key|key|token|access[_-]?token|auth|secret|sig|signature)=)(?:\[REDACTED\]|[^&\s"'<>)\]}]+)/gi,
      "$1[REDACTED]",
    );
  }
  return (
    redact(scrubbedQueries)
      .replace(/\bsk-[A-Za-z0-9_-]{8,}/g, "[REDACTED]")
      .replace(/\b(?:pk|rk)-[A-Za-z0-9_-]{16,}/g, "[REDACTED]")
      .replace(/\b(?:gh[pousr]|glpat)[-_][A-Za-z0-9_-]{16,}/g, "[REDACTED]")
      // eslint-disable-next-line no-control-regex -- Strip C0/C1 control bytes from upstream output.
      .replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f]/g, "")
  );
}

/** Redacts, collapses whitespace, normalizes punctuation, and caps a failure line. */
export function formatFailureLine(
  text: string,
  limit = 300,
): string | undefined {
  const value = normalizeFailurePunctuation(
    redactLocalmodelsOutput(text).replace(/\s+/g, " ").trim(),
  );
  if (!value) return undefined;
  if (value.length <= limit) return value;
  return `${sliceSafePrefix(value, Math.max(1, limit - 1))}…`;
}

interface ParsedErrorEvent {
  code?: string;
  causeCode?: string;
  reasonCode?: string;
  gpuMemory?: GpuMemoryShortfall;
  message?: string;
  reason?: string;
  host?: string;
}

const SAFE_TOKEN = /^[a-z][a-z0-9_-]{0,40}$/;
const SAFE_CODE = /^[A-Z][A-Z0-9_]{0,63}$/;

const APPLY_FAILED = "Applying the local model plan did not finish.";

const STACK_CAUSE_MESSAGES: Record<string, string> = {
  STACK_REPLAN_FAILED:
    "The saved local model plan no longer fits this computer's current memory or model catalog.",
  STACK_PLAN_CHANGED:
    "This computer's state or local model runtime changed since the plan was approved.",
  STACK_APPROVAL_MISMATCH:
    "The saved local model plan no longer matches its approval code.",
  STACK_APPLY_LOCKED: "Another local model operation is already running.",
  STACK_APPLY_INTERRUPTED: "The local model operation was interrupted.",
  STACK_COMPONENT_FAILED: "A local model component did not pass verification.",
  SEARCH_UNAVAILABLE: "No free web search engine answered from this network.",
  STACK_APPLY_FAILED: APPLY_FAILED,
};

function parseJson(raw: string): unknown {
  try {
    return JSON.parse(raw);
  } catch {
    return undefined;
  }
}

// A known explanation of the cause, followed by the tool's own words (which
// say what actually failed) instead of being replaced by them.
function explainCause(
  known: string | undefined,
  own: string | undefined,
): string {
  if (!known) return own ?? APPLY_FAILED;
  return own && own !== known
    ? `${known.replace(/\.$/, "")} (${normalizeFailurePunctuation(own).replace(/\.$/, "")}).`
    : known;
}

// The kit's own sentence for this cause says no more than this one, so only
// its byte counts are kept.
function gpuMemoryCause(shortfall: GpuMemoryShortfall | undefined): string {
  const counts = shortfall ? ` (${formatGpuMemoryShortfall(shortfall)})` : "";
  return `The graphics card doesn't have enough free memory to start the local model${counts}. Close programs that use the GPU and try again.`;
}

const VRAM_INSUFFICIENT = "STACK_VRAM_INSUFFICIENT";

function knownCause(code: string | undefined): string | undefined {
  return code && Object.hasOwn(STACK_CAUSE_MESSAGES, code)
    ? STACK_CAUSE_MESSAGES[code]
    : undefined;
}

function extractEvent(value: unknown): ParsedErrorEvent | undefined {
  if (!value || typeof value !== "object" || Array.isArray(value))
    return undefined;
  const event = value as Record<string, unknown>;
  const text = (key: string) =>
    typeof event[key] === "string" && event[key].trim()
      ? event[key].trim()
      : undefined;

  if (event.schema === "localmodels.stack-error/v1") {
    const code = text("code") ?? "STACK_APPLY_FAILED";
    const stackCause = text("causeCode");
    const changedFields = Array.isArray(event.changedFields)
      ? event.changedFields.filter(
          (field): field is string =>
            typeof field === "string" && SAFE_TOKEN.test(field),
        )
      : [];
    const known =
      stackCause === "STACK_PLAN_CHANGED" && changedFields.length > 0
        ? `This computer's state or local model runtime changed since the plan was approved (${changedFields.join(", ")}).`
        : knownCause(stackCause);
    // A guard (`category: "guard"`) and an execution failure read the same:
    // the cause code alone names what happened.
    if (stackCause === VRAM_INSUFFICIENT) {
      const gpuMemory = gpuMemoryShortfall(
        event.freeBytes,
        event.requiredBytes,
      );
      return {
        code,
        causeCode: stackCause,
        ...(gpuMemory ? { gpuMemory } : {}),
        message: gpuMemoryCause(gpuMemory),
      };
    }
    const message = explainCause(known, text("message"));
    // Without a cause code the error code is the most specific one the tool
    // gave, so the setup page can still name it.
    return { code, causeCode: stackCause ?? code, message };
  }

  // A failed `stack apply` result: the JSONL line (camelCase) or the
  // `localmodels.stack-result/v1` report of `--json` (snake_case).
  if (
    (event.event === "result" ||
      event.schema === "localmodels.stack-result/v1") &&
    event.ok === false
  ) {
    const code = (camel: string, snake: string) => {
      const value = text(camel) ?? text(snake);
      return value && SAFE_CODE.test(value) ? value : undefined;
    };
    const causeCode = code("causeCode", "cause_code");
    const reasonCode = code("reasonCode", "reason_code");
    const failed = Array.isArray(event.components)
      ? event.components.flatMap((entry) => {
          const item = entry as { component?: unknown; status?: unknown };
          return typeof item?.component === "string" &&
            SAFE_TOKEN.test(item.component) &&
            item.status !== "ok"
            ? [item.component]
            : [];
        })
      : Array.isArray(event.failed_components)
        ? event.failed_components.filter(
            (name): name is string =>
              typeof name === "string" && SAFE_TOKEN.test(name),
          )
        : [];
    const reason = reasonCode ? ` (${reasonCode})` : "";
    const gpuMemory =
      causeCode === VRAM_INSUFFICIENT
        ? gpuMemoryShortfall(
            event.freeBytes ?? event.free_bytes,
            event.requiredBytes ?? event.required_bytes,
          )
        : undefined;
    const message =
      causeCode === "SEARCH_UNAVAILABLE"
        ? STACK_CAUSE_MESSAGES.SEARCH_UNAVAILABLE
        : causeCode === VRAM_INSUFFICIENT
          ? gpuMemoryCause(gpuMemory)
          : failed.length > 0
            ? `Local model setup failed at: ${failed.join(", ")}${reason}.`
            : (knownCause(causeCode) ?? APPLY_FAILED);
    return {
      code: "STACK_APPLY_FAILED",
      causeCode,
      ...(reasonCode ? { reasonCode } : {}),
      ...(gpuMemory ? { gpuMemory } : {}),
      message,
    };
  }

  if (event.schema === "localmodels.stack-up/v1" && event.ok === false) {
    const parts = Array.isArray(event.parts)
      ? (event.parts as Record<string, unknown>[])
      : [];
    const failedPart = parts.find(
      (part) =>
        part?.action === "failed" ||
        part?.state !== "active" ||
        (part?.health !== "ok" && part?.health !== "ready"),
    );
    const partName =
      typeof failedPart?.name === "string" && failedPart.name.trim()
        ? failedPart.name.trim()
        : undefined;
    const partDetail =
      typeof failedPart?.detail === "string" && failedPart.detail.trim()
        ? failedPart.detail.trim()
        : undefined;
    const gateway = text("gateway");
    const message = partDetail
      ? partName
        ? `${partName}: ${partDetail}`
        : partDetail
      : partName
        ? `${partName} did not become ready.`
        : gateway && gateway !== "started" && gateway !== "reused"
          ? `Local model gateway failed: ${gateway}`
          : "The installed local model stack did not start.";
    return { code: "STACK_UP_FAILED", message };
  }

  if (event.schema === "localmodels.stack-plan-error/v1") {
    const code = text("code");
    const causeCode = text("causeCode") ?? code;
    return {
      code: code ?? "STACK_PLAN_FAILED",
      ...(causeCode ? { causeCode } : {}),
      message: text("message"),
    };
  }

  const isProgress =
    (typeof event.kind === "string" && PROGRESS_JSON_KINDS.has(event.kind)) ||
    (typeof event.event === "string" && PROGRESS_JSON_KINDS.has(event.event));
  if (isProgress) return undefined;

  const nestedError =
    event.error &&
    typeof event.error === "object" &&
    !Array.isArray(event.error) &&
    typeof (event.error as Record<string, unknown>).message === "string" &&
    ((event.error as Record<string, unknown>).message as string).trim()
      ? ((event.error as Record<string, unknown>).message as string).trim()
      : undefined;

  if (
    (typeof event.schema === "string" &&
      /^localmodels\.[a-z-]+-error\/v1$/.test(event.schema)) ||
    event.kind === "error" ||
    event.event === "error" ||
    event.ok === false ||
    (event.ok !== true &&
      (typeof event.error === "string" || nestedError !== undefined))
  ) {
    return {
      code: text("code"),
      message:
        text("message") ?? nestedError ?? text("detail") ?? text("error"),
      reason: text("reason"),
      host: text("host"),
    };
  }
  return undefined;
}

function errorEvent(text: string): ParsedErrorEvent | undefined {
  const trimmed = text.trim();
  if (!trimmed) return undefined;
  if (trimmed.startsWith("{")) {
    const whole = extractEvent(parseJson(trimmed));
    if (whole) return whole;
  }
  const lines = trimmed.split(/\r?\n/);
  for (let i = lines.length - 1; i >= 0; i -= 1) {
    const raw = lines[i]!.trim();
    if (!raw.startsWith("{")) continue;
    const found = extractEvent(parseJson(raw));
    if (found) return found;
  }
  return undefined;
}

function isJsonObjectLine(line: string): boolean {
  if (!line.startsWith("{") || !line.endsWith("}")) return false;
  const parsed = parseJson(line);
  return Boolean(
    parsed && typeof parsed === "object" && !Array.isArray(parsed),
  );
}

function extractEmbeddedErrorSegment(line: string): string | undefined {
  let lastIndex = -1;
  EMBEDDED_ERROR_ANCHOR.lastIndex = 0;
  let match: RegExpExecArray | null;
  while ((match = EMBEDDED_ERROR_ANCHOR.exec(line)) !== null) {
    lastIndex = match.index;
  }
  if (lastIndex < 0) return undefined;
  return line.slice(lastIndex).trimStart();
}

function cleanStderrCandidate(line: string): string | undefined {
  const stripped = line.replace(/^error:\s*/i, "").trim();
  if (!stripped) return undefined;
  return formatFailureLine(stripped);
}

function extractStderrFailureFromWindow(
  windowText: string,
  options?: StderrCauseOptions,
): LocalmodelsStderrFailure | undefined {
  if (!windowText.trim()) return undefined;
  const preRedacted = options?.redactText
    ? options.redactText(windowText)
    : windowText;
  if (!preRedacted.trim()) return undefined;

  const event = errorEvent(preRedacted);
  if (event) {
    const raw =
      event.message ??
      (event.reason
        ? event.host
          ? `${event.host}: ${event.reason}`
          : event.reason
        : undefined);
    if (raw) {
      // Re-apply caller secret redaction after JSON string decoding in case
      // the secret used JSON unicode escapes before formatFailureLine caps it.
      const secretRedacted = options?.redactText
        ? options.redactText(raw)
        : raw;
      const cleaned = cleanStderrCandidate(secretRedacted);
      if (cleaned) {
        return {
          ...(event.code ? { code: event.code } : {}),
          message: cleaned,
        };
      }
    }
  }

  // Skip telemetry and non-error JSON objects before redactLocalmodelsOutput()
  // replaces quoted JSON values with unquoted [REDACTED] placeholders;
  // structured error events were already handled by errorEvent() above.
  const nonJsonText = stripVTControlCharacters(preRedacted)
    .split(/\r\n|\r|\n/)
    .filter((raw) => !isJsonObjectLine(raw.trim()))
    .join("\n");
  const redacted = redactLocalmodelsOutput(nonJsonText);
  if (!redacted.trim()) return undefined;
  const rawLines = redacted.split(/\r\n|\r|\n/);

  const candidates: string[] = [];
  let skipIndentedContext = false;
  for (const raw of rawLines) {
    const trimmed = raw.trim();
    if (!trimmed) {
      skipIndentedContext = false;
      continue;
    }
    if (PYTHON_WARNING_LINE.test(trimmed) || PYTHON_FRAME_LINE.test(trimmed)) {
      skipIndentedContext = true;
      continue;
    }
    if (skipIndentedContext && raw !== raw.trimStart()) {
      continue;
    }
    skipIndentedContext = false;
    if (
      PYTHON_TRACEBACK_HEADER.test(trimmed) ||
      PYTHON_CHAIN_LINE.test(trimmed) ||
      PYTHON_CARET_LINE.test(trimmed) ||
      DEBUG_LOG_LINE.test(trimmed) ||
      /^error:\s*$/i.test(trimmed)
    ) {
      continue;
    }
    candidates.push(trimmed);
  }
  // An ownership refusal explains every later failure in this window, including
  // a trailing `error:` line and a traceback's terminal exception.
  for (const candidate of candidates) {
    const owner = ownerSegment(candidate);
    if (!owner) continue;
    const cleaned = cleanStderrCandidate(owner);
    if (cleaned) return { message: cleaned };
  }

  let lastTraceback = -1;
  for (let i = rawLines.length - 1; i >= 0; i -= 1) {
    if (PYTHON_TRACEBACK_HEADER.test(rawLines[i]!.trim())) {
      lastTraceback = i;
      break;
    }
  }
  if (lastTraceback >= 0) {
    let fallbackLine: string | undefined;
    for (let i = rawLines.length - 1; i > lastTraceback; i -= 1) {
      const raw = rawLines[i]!;
      const trimmed = raw.trim();
      if (!trimmed) continue;
      if (raw !== raw.trimStart()) continue;
      if (
        PYTHON_CHAIN_LINE.test(trimmed) ||
        PYTHON_FRAME_LINE.test(trimmed) ||
        PYTHON_CARET_LINE.test(trimmed) ||
        PYTHON_WARNING_LINE.test(trimmed) ||
        DEBUG_LOG_LINE.test(trimmed)
      ) {
        continue;
      }
      const cleaned = cleanStderrCandidate(trimmed);
      if (!cleaned) continue;
      if (
        EXPLICIT_ERROR_LINE.test(trimmed) ||
        RECOGNIZED_ERROR_LINE.test(trimmed)
      ) {
        return { message: cleaned };
      }
      if (!fallbackLine && !options?.requireErrorSignal) {
        fallbackLine = cleaned;
      }
    }
    if (fallbackLine) return { message: fallbackLine };
  }

  if (candidates.length === 0) return undefined;

  let picked: string | undefined;
  for (let i = candidates.length - 1; i >= 0; i -= 1) {
    const candidate = candidates[i]!;
    if (EXPLICIT_ERROR_LINE.test(candidate) && candidate.length <= 300) {
      picked = candidate;
      break;
    }
    picked = extractEmbeddedErrorSegment(candidate);
    if (picked) break;
    if (EXPLICIT_ERROR_LINE.test(candidate)) {
      picked = candidate;
      break;
    }
  }
  if (!picked) {
    for (let i = candidates.length - 1; i >= 0; i -= 1) {
      const candidate = candidates[i]!;
      if (
        !/^usage:/i.test(candidate) &&
        RECOGNIZED_ERROR_LINE.test(candidate)
      ) {
        picked = candidate;
        break;
      }
    }
  }
  if (!picked && !options?.requireErrorSignal) {
    for (let i = candidates.length - 1; i >= 0; i -= 1) {
      const candidate = candidates[i]!;
      if (!/^usage:/i.test(candidate)) {
        picked = candidate;
        break;
      }
    }
  }
  const cleaned = picked ? cleanStderrCandidate(picked) : undefined;
  return cleaned ? { message: cleaned } : undefined;
}

/**
 * Extracts a bounded, control-stripped, secret-redacted diagnostic from a
 * failed localmodels stderr stream. A long stream is read from its tail and
 * its head; a runtime-state ownership refusal in either window, or anywhere
 * in one window, wins, since it explains every later failure.
 */
export function extractLocalmodelsStderrFailure(
  stderr: string,
  options?: StderrCauseOptions,
): LocalmodelsStderrFailure | undefined {
  const text = stderr.trimEnd();
  if (!text) return undefined;
  if (text.length <= MAX_STDERR_SCAN_CHARS)
    return extractStderrFailureFromWindow(text, options);
  const tail = extractStderrFailureFromWindow(
    sliceSafeStderrTail(text, MAX_STDERR_WINDOW_CHARS),
    options,
  );
  if (tail && isRuntimeStateOwnerMessage(tail.message)) return tail;
  const head = extractStderrFailureFromWindow(
    sliceSafeStderrHead(text, MAX_STDERR_WINDOW_CHARS),
    options,
  );
  return head && (!tail || isRuntimeStateOwnerMessage(head.message))
    ? head
    : tail;
}

export function localmodelsFailure(
  args: string[],
  result: { code: number; stdout: string; stderr: string },
): LocalmodelsFailure {
  const event = errorEvent(result.stdout) ?? errorEvent(result.stderr);
  let cause = event?.message ? formatFailureLine(event.message) : undefined;
  if (!cause && event?.reason)
    cause = formatFailureLine(
      event.host ? `${event.host}: ${event.reason}` : event.reason,
    );
  if (!cause) cause = extractLocalmodelsStderrFailure(result.stderr)?.message;
  // Byte progress repeats thousands of times and says nothing about the cause.
  const stdout = result.stdout
    .split("\n")
    .filter((item) => !/^\{"(?:kind|event)": ?"progress"/.test(item.trim()))
    .join("\n")
    .trim();
  const detailCode = [event?.causeCode ?? event?.code, event?.reasonCode]
    .filter(Boolean)
    .join(", ");
  const full = redactLocalmodelsOutput(
    [
      `localmodels ${args.slice(0, 2).join(" ")} exited with code ${result.code}${detailCode ? ` (${detailCode})` : ""}.`,
      stdout && `stdout:\n${stdout}`,
      result.stderr.trim() && `stderr:\n${result.stderr.trim()}`,
    ]
      .filter(Boolean)
      .join("\n"),
  );
  const log: string[] = [];
  for (let at = 0; at < full.length; at += LOG_PART)
    log.push(full.slice(at, at + LOG_PART));
  // The end holds the error line and any traceback.
  if (log.length > LOG_PARTS)
    log.splice(1, log.length - LOG_PARTS, "[earlier output omitted]");
  return {
    ...(event?.code ? { code: event.code } : {}),
    ...(event?.causeCode ? { causeCode: event.causeCode } : {}),
    ...(event?.reasonCode ? { reasonCode: event.reasonCode } : {}),
    ...(event?.gpuMemory ? { gpuMemory: event.gpuMemory } : {}),
    cause,
    log,
  };
}
