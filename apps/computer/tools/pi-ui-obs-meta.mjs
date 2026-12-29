import { randomUUID } from "node:crypto";

// Shared UI observation metadata parsing, allowlist normalization, and mask
// stub builders for the managed Pi extension (staged alongside pi-mcp.mjs).

export const UI_OBS_DETAILS_KEY = "lingerUiObsMeta";

const UI_OBS_ESTIMATED_IMAGE_CHARS = 4800;
const UI_OBS_ERROR_CODE_PATTERN =
  /^(?:COMPUTER|BROWSER|UI|FILE_URL)_[A-Z0-9_]{1,48}$/u;
const UI_OBS_RECEIPT_SERVERS = new Set(["browser", "computer"]);
const UI_OBS_RECEIPT_METHOD_PATTERN = /^[a-z][a-z0-9_]{0,47}$/u;
const UI_OBS_RECEIPT_STATUSES = new Set([
  "confirmed",
  "dispatched",
  "failed",
  "not_dispatched",
  "unknown",
]);
const UI_OBS_RECEIPT_TOKEN_PATTERN =
  /^(browser|computer)\.([a-z][a-z0-9_]{0,47}):(confirmed|dispatched|failed|not_dispatched|unknown)$/u;
const UI_OBS_READ_ONLY_METHODS = new Set([
  "browser_console_messages",
  "browser_network_requests",
  "browser_snapshot",
  "browser_tabs",
  "browser_take_screenshot",
  "get_window_state",
  "inspect_window",
  "list_windows",
  "read_screen",
  "screenshot",
]);
const UI_OBS_ESCALATIONS = new Set([
  "ask_user",
  "retry",
  "stop",
  "use_different_tool",
]);
const UI_OBS_MAX_RECEIPTS = 6;
const UI_OBS_WINDOW_KEY_PATTERN = /^\d+:\d+$/u;
const UI_OBS_SNAPSHOT_ID_PATTERN = /^s[0-9a-f]{1,32}$/u;
const UI_OBS_WINDOW_KINDS = new Set(["full", "delta", "partial"]);
const UI_OBS_MAX_WINDOWS = 8;

export function isPlainRecord(value) {
  return Boolean(value && typeof value === "object" && !Array.isArray(value));
}

export function positiveInt(value) {
  return Number.isSafeInteger(value) && value > 0 ? value : undefined;
}

export function nonNegativeSafeInt(value) {
  return Number.isSafeInteger(value) && value >= 0 ? value : undefined;
}

export function finiteNonNegative(value) {
  return typeof value === "number" && Number.isFinite(value) && value >= 0
    ? value
    : 0;
}

export function isUiExecToolName(toolName) {
  return toolName === "mcp__computer__ui_exec" || toolName === "ui_exec";
}

const UI_INVALIDATE_BASELINES_LEADING_DIRECTIVES_RE =
  /^(?:[ \t]*\/\*\s*__linger_invalidate_baselines__:[\s\S]*?\*\/[ \t]*(?:\r?\n)?)+/u;

export function stripLeadingUiInvalidateBaselinesDirectives(code) {
  if (typeof code !== "string" || code.length === 0) {
    return "";
  }
  return code.replace(UI_INVALIDATE_BASELINES_LEADING_DIRECTIVES_RE, "");
}

export function isManagedLocalLibraryProviderId(provider) {
  const normalized =
    typeof provider === "string" ? provider.trim().toLowerCase() : "";
  return normalized.startsWith("localmodels-lib-");
}

export const SCHEDULING_HEADER_NAMES = [
  "X-Linger-Tier",
  "X-Linger-Priority",
  "X-Linger-Blocking-Parent",
  "X-Linger-Session-Key",
  "X-Linger-Request-Id",
  "X-Linger-Room-Id",
  "X-Linger-Run-Kind",
];
const ALLOWED_SCHEDULING_TIERS = new Set([
  "interactive",
  "background",
  "system",
]);
const ALLOWED_SCHEDULING_RUN_KINDS = new Set([
  "chat",
  "routine",
  "follow_up",
  "task",
  "compact",
  "warmup",
]);
const SAFE_SCHEDULING_HEADER_VALUE = /^[\x20-\x7e]{1,200}$/;
const QUEUE_ID_HEADER_VALUE = /^[A-Za-z0-9._:/-]{1,128}$/;

/**
 * Generates a unique ModelServer queue call_id per provider HTTP request so
 * multi-step Pi turns, inline compactions, and repeated warm-ups never collide
 * on ModelServer's idempotency check while keeping correlation with baseId.
 */
export function buildPerRequestId(baseId) {
  const id = randomUUID();
  if (typeof baseId !== "string") {
    return id;
  }
  const trimmed = baseId.trim();
  if (!trimmed || !QUEUE_ID_HEADER_VALUE.test(trimmed)) {
    return id;
  }
  return `${trimmed.slice(0, 90)}:${id}`;
}

/**
 * Strictly identifies on-device managed local Kit library models backed by
 * loopback ModelServer. Excludes remote Kits (localmodels-lib-remote.*), BYOK,
 * self-hosted endpoints, and hosted cloud providers so WS3 scheduling metadata
 * never leaks outside local ModelServer.
 */
export function isOnDeviceLocalKitModel(model) {
  if (!isPlainRecord(model)) {
    return false;
  }
  const provider =
    typeof model.provider === "string"
      ? model.provider.trim().toLowerCase()
      : "";
  const api =
    typeof model.api === "string" ? model.api.trim().toLowerCase() : "";
  if (
    !provider.startsWith("localmodels-lib-") ||
    provider.startsWith("localmodels-lib-remote.") ||
    api !== "openai-completions"
  ) {
    return false;
  }
  if (typeof model.baseUrl !== "string" || model.baseUrl.trim() === "") {
    return false;
  }
  let parsed;
  try {
    parsed = new URL(model.baseUrl.trim());
  } catch {
    return false;
  }
  if (parsed.protocol !== "http:") {
    return false;
  }
  const host = parsed.hostname.toLowerCase();
  if (
    host !== "127.0.0.1" &&
    host !== "localhost" &&
    host !== "::1" &&
    host !== "[::1]"
  ) {
    return false;
  }
  return true;
}

export function isSchedulingHeaderName(name) {
  return typeof name === "string" && name.toLowerCase().startsWith("x-linger-");
}

export function stripSchedulingHeaders(headers, modelHeaders) {
  if (!isPlainRecord(headers)) {
    return;
  }
  for (const source of [headers, modelHeaders]) {
    if (!isPlainRecord(source)) continue;
    for (const key of Object.keys(source)) {
      if (isSchedulingHeaderName(key)) {
        headers[key] = null;
      }
    }
  }
}

export function validateSchedulingHeaders(rawHeaders) {
  if (!isPlainRecord(rawHeaders)) {
    return undefined;
  }
  const out = {};
  for (const name of SCHEDULING_HEADER_NAMES) {
    const raw = rawHeaders[name];
    if (typeof raw !== "string" || !SAFE_SCHEDULING_HEADER_VALUE.test(raw)) {
      continue;
    }
    const trimmed = raw.trim();
    if (!trimmed) continue;
    if (name === "X-Linger-Tier" && !ALLOWED_SCHEDULING_TIERS.has(trimmed)) {
      continue;
    }
    if (name === "X-Linger-Priority") {
      if (!/^\d{1,3}$/.test(trimmed)) continue;
      const num = Number(trimmed);
      if (!Number.isInteger(num) || num < 0 || num > 100) continue;
      out[name] = String(num);
      continue;
    }
    if (
      name === "X-Linger-Run-Kind" &&
      !ALLOWED_SCHEDULING_RUN_KINDS.has(trimmed)
    ) {
      continue;
    }
    if (name === "X-Linger-Session-Key" && trimmed.startsWith("__")) {
      continue;
    }
    if (
      (name === "X-Linger-Blocking-Parent" || name === "X-Linger-Request-Id") &&
      !QUEUE_ID_HEADER_VALUE.test(trimmed)
    ) {
      continue;
    }
    if (name === "X-Linger-Room-Id" && trimmed.length > 128) {
      continue;
    }
    out[name] = trimmed;
  }
  return Object.keys(out).length > 0 ? out : undefined;
}

export function isLocalManagedModel(model) {
  const provider =
    typeof model?.provider === "string"
      ? model.provider.trim().toLowerCase()
      : "";
  const id = typeof model?.id === "string" ? model.id.trim().toLowerCase() : "";
  // The context cap accounts for the local cache pool. A BYOK endpoint
  // may run the same engine without participating in that pool.
  if (
    provider === "localmodels-byok" ||
    provider.startsWith("localmodels-byok-") ||
    id === "localmodels-byok" ||
    id.startsWith("localmodels-byok/") ||
    id.endsWith("/localmodels-byok")
  ) {
    return false;
  }
  return (
    provider === "localmodels" ||
    provider === "localmodels-library" ||
    provider === "localmodels-llm" ||
    isManagedLocalLibraryProviderId(provider)
  );
}

export function estimateContentCharsAndImages(content) {
  if (typeof content === "string") {
    return { charLen: content.length, imageCount: 0, textBlocks: [content] };
  }
  if (!Array.isArray(content)) {
    return { charLen: 0, imageCount: 0, textBlocks: [] };
  }
  let charLen = 0;
  let imageCount = 0;
  const textBlocks = [];
  for (const block of content) {
    if (!block || typeof block !== "object") {
      continue;
    }
    if (block.type === "text" && typeof block.text === "string") {
      charLen += block.text.length;
      textBlocks.push(block.text);
    } else if (block.type === "image") {
      imageCount += 1;
    }
  }
  return { charLen, imageCount, textBlocks };
}

export function estimateContentTokens(content) {
  const { charLen, imageCount } = estimateContentCharsAndImages(content);
  return Math.ceil((charLen + imageCount * UI_OBS_ESTIMATED_IMAGE_CHARS) / 4);
}

function isTrustedUiExecSummaryObject(obj) {
  return (
    isPlainRecord(obj) &&
    nonNegativeSafeInt(obj.generation) !== undefined &&
    "receipts" in obj &&
    (Array.isArray(obj.receipts) || obj.receipts === null)
  );
}

function parseLastTextBlockSummary(textBlocks) {
  for (let i = textBlocks.length - 1; i >= 0; i -= 1) {
    const trimmed = textBlocks[i].trim();
    if (
      trimmed.startsWith("[Linger loop guard]") ||
      trimmed.startsWith("<ui_state_ledger>")
    ) {
      continue;
    }
    if (!trimmed.startsWith("{")) {
      return undefined;
    }
    try {
      const parsed = JSON.parse(trimmed);
      return isTrustedUiExecSummaryObject(parsed) ? parsed : undefined;
    } catch {
      return undefined;
    }
  }
  return undefined;
}

export function parseTrustedSummaryFromToolResultEvent(event) {
  const outer = event?.structuredContent;
  if (isPlainRecord(outer)) {
    if (isTrustedUiExecSummaryObject(outer.structuredContent)) {
      return outer.structuredContent;
    }
    if (Array.isArray(outer.content)) {
      const { textBlocks } = estimateContentCharsAndImages(outer.content);
      const fromRawContent = parseLastTextBlockSummary(textBlocks);
      if (fromRawContent) {
        return fromRawContent;
      }
    }
    if (isTrustedUiExecSummaryObject(outer)) {
      return outer;
    }
  }
  const { textBlocks } = estimateContentCharsAndImages(event?.content);
  return parseLastTextBlockSummary(textBlocks);
}

function emptyUiSummaryFields() {
  return {
    summaryParsed: false,
    errorCode: null,
    escalation: null,
    receipts: [],
    hadGuide: false,
    generation: null,
    stateReset: false,
    currentGeneration: null,
    hasUnknownActions: false,
    noChangeStreak: 0,
    hadAdvisorGuidance: false,
    stateLedger: null,
    appHint: null,
    windowObs: null,
  };
}

function normalizeWindowObsList(rawList, { fromPersisted = false } = {}) {
  if (!Array.isArray(rawList)) {
    return null;
  }
  const byKey = new Map();
  const orderedKeys = [];
  for (const item of rawList) {
    if (!isPlainRecord(item)) {
      continue;
    }
    const rawWindowKey = fromPersisted ? item.windowKey : item.window_key;
    const rawSnap = fromPersisted ? item.snapshotId : item.snapshot_id;
    const rawBase = fromPersisted ? item.baselineId : item.baseline_id;
    const rawKind = item.kind;
    if (
      typeof rawWindowKey !== "string" ||
      !UI_OBS_WINDOW_KEY_PATTERN.test(rawWindowKey) ||
      typeof rawSnap !== "string" ||
      !UI_OBS_SNAPSHOT_ID_PATTERN.test(rawSnap) ||
      typeof rawKind !== "string" ||
      !UI_OBS_WINDOW_KINDS.has(rawKind)
    ) {
      continue;
    }
    const baselineId =
      typeof rawBase === "string" && UI_OBS_SNAPSHOT_ID_PATTERN.test(rawBase)
        ? rawBase
        : null;
    if (!byKey.has(rawWindowKey)) {
      if (orderedKeys.length >= UI_OBS_MAX_WINDOWS) {
        continue;
      }
      orderedKeys.push(rawWindowKey);
    }
    byKey.set(rawWindowKey, {
      windowKey: rawWindowKey,
      snapshotId: rawSnap,
      baselineId,
      kind: rawKind,
    });
  }
  return orderedKeys.map((k) => byKey.get(k));
}

function normalizeReceiptList(rawReceipts) {
  const priorityReceipts = [];
  const readReceipts = [];
  const seen = new Set();
  let sawUnknown = false;
  if (!Array.isArray(rawReceipts)) {
    return { receipts: [], sawUnknown };
  }
  for (const item of rawReceipts) {
    let token;
    let method;
    let status;
    if (typeof item === "string") {
      const match = UI_OBS_RECEIPT_TOKEN_PATTERN.exec(item);
      if (!match) {
        continue;
      }
      token = item;
      method = match[2];
      status = match[3];
    } else if (isPlainRecord(item)) {
      const server =
        typeof item.server === "string" &&
        UI_OBS_RECEIPT_SERVERS.has(item.server)
          ? item.server
          : "";
      method =
        typeof item.method === "string" &&
        UI_OBS_RECEIPT_METHOD_PATTERN.test(item.method)
          ? item.method
          : "";
      status =
        typeof item.status === "string" &&
        UI_OBS_RECEIPT_STATUSES.has(item.status)
          ? item.status
          : "";
      if (!server || !method || !status) {
        continue;
      }
      token = `${server}.${method}:${status}`;
    } else {
      continue;
    }
    if (status === "unknown") {
      sawUnknown = true;
    }
    if (seen.has(token)) {
      continue;
    }
    seen.add(token);
    if (status === "confirmed" && UI_OBS_READ_ONLY_METHODS.has(method)) {
      readReceipts.push(token);
    } else {
      priorityReceipts.push(token);
    }
  }
  return {
    receipts: [...priorityReceipts, ...readReceipts].slice(
      0,
      UI_OBS_MAX_RECEIPTS,
    ),
    sawUnknown,
  };
}

/**
 * Single allowlist normalizer shared by live ui_exec JSON summaries (snake_case
 * + structured receipts) and persisted lingerUiObsMeta details (camelCase +
 * receipt tokens).
 */
export function normalizeAllowlistedUiSummary(
  raw,
  { fromPersisted = false } = {},
) {
  if (!isPlainRecord(raw)) {
    return fromPersisted ? undefined : emptyUiSummaryFields();
  }
  if (fromPersisted && raw.summaryParsed !== true) {
    return undefined;
  }

  const rawErrorCode = fromPersisted ? raw.errorCode : raw.error_code;
  const errorCode =
    typeof rawErrorCode === "string" &&
    UI_OBS_ERROR_CODE_PATTERN.test(rawErrorCode)
      ? rawErrorCode
      : null;

  const escalation =
    typeof raw.escalation === "string" && UI_OBS_ESCALATIONS.has(raw.escalation)
      ? raw.escalation
      : null;

  const rawLedger = fromPersisted ? raw.stateLedger : raw.ui_state_ledger;
  const stateLedger =
    typeof rawLedger === "string" &&
    rawLedger.startsWith("<ui_state_ledger>") &&
    rawLedger.length <= 640
      ? rawLedger
      : null;

  const rawAppHint = fromPersisted ? raw.appHint : raw.app_hint;
  const appHint =
    typeof rawAppHint === "string" &&
    rawAppHint.trim().length > 0 &&
    rawAppHint.length <= 480
      ? rawAppHint.trim()
      : null;

  const { receipts, sawUnknown } = normalizeReceiptList(raw.receipts);
  const hadGuide = fromPersisted
    ? raw.hadGuide === true
    : typeof raw.ui_guide === "string" && raw.ui_guide.length > 0;
  const generation = nonNegativeSafeInt(raw.generation) ?? null;
  const stateReset =
    (fromPersisted ? raw.stateReset : raw.state_reset) === true;
  const currentGeneration =
    nonNegativeSafeInt(
      fromPersisted ? raw.currentGeneration : raw.current_generation,
    ) ?? null;
  const hasUnknownActions =
    (fromPersisted
      ? raw.hasUnknownActions === true
      : Array.isArray(raw.unknown_actions) && raw.unknown_actions.length > 0) ||
    errorCode === "COMPUTER_ACTION_UNKNOWN" ||
    sawUnknown;
  const noChangeStreak =
    nonNegativeSafeInt(
      fromPersisted ? raw.noChangeStreak : raw.no_change_streak,
    ) ?? 0;
  const hadAdvisorGuidance = fromPersisted
    ? raw.hadAdvisorGuidance === true
    : typeof raw.advisor_guidance === "string" &&
      raw.advisor_guidance.length > 0;
  const windowObs = normalizeWindowObsList(
    fromPersisted ? raw.windowObs : raw.window_obs,
    { fromPersisted },
  );

  return {
    summaryParsed: true,
    errorCode,
    escalation,
    receipts,
    hadGuide,
    generation,
    stateReset,
    currentGeneration,
    hasUnknownActions,
    noChangeStreak,
    hadAdvisorGuidance,
    stateLedger,
    appHint,
    windowObs,
  };
}

const UI_OBS_WINDOW_HEADER_RE =
  /^window_id=(\d+)\s+pid=(\d+)\b[^\n]*\bsnapshot_id=(s[0-9a-f]{1,32})\b/;
const UI_OBS_FIRST_ROW_RE = /^\s*(?:(?:[-+~]\s+)?\[\d+\]\*?\s+|-\s+[A-Za-z])/m;
const UI_OBS_TREE_ROW_RE = /^\s*(?:-\s+)?\[\d+\]\*?\s+\S/m;
const UI_OBS_REINDEXED_LINE0_RE = /\bsince_status=reindexed\b/;
const UI_OBS_REINDEXED_FOOTER_RE = /^reindexed:/m;
const UI_OBS_DELTA_RE =
  /(?:\bsince_status=(?:diff|no_change)\b|\bno change since\s+(s[0-9a-f]{1,32})\b|^since\s+(s[0-9a-f]{1,32}):)/m;
const UI_OBS_BASELINE_RE =
  /(?:^since\s+(s[0-9a-f]{1,32}):|\bno change since\s+(s[0-9a-f]{1,32})\b|\bsince=(s[0-9a-f]{1,32})\b)/m;
const UI_OBS_OMITTED_RE =
  /(?:^-\s+Compact view:|\.\.\.\s+\(\d+\s+middle\s+\S+\s+omitted\)\s+\.\.\.|\b\d+\s+(?:more\s+)?(?:elements|controls)\s+omitted\b|\bmore controls than one read covers\b|\[truncated\b|\.\.\.\(truncated\b|\bwindow_tree_empty\b)/im;

function extractWindowObsFromTextBlocks(textBlocks) {
  if (!Array.isArray(textBlocks) || textBlocks.length === 0) {
    return [];
  }
  const byKey = new Map();
  const orderedKeys = [];
  for (let i = 0; i < textBlocks.length; i += 1) {
    const block = textBlocks[i];
    if (typeof block !== "string") {
      continue;
    }
    const trimmed = block.trimStart();
    if (!trimmed.startsWith("window_id=")) {
      continue;
    }
    const hdrMatch = UI_OBS_WINDOW_HEADER_RE.exec(trimmed);
    if (!hdrMatch) {
      continue;
    }
    const windowKey = `${hdrMatch[2]}:${hdrMatch[1]}`;
    const snapshotId = hdrMatch[3];
    const firstRowIdx = trimmed.search(UI_OBS_FIRST_ROW_RE);
    const headerEnd = Math.min(
      firstRowIdx >= 0 ? firstRowIdx : trimmed.length,
      2048,
    );
    const firstNlIdx = trimmed.indexOf("\n");
    const firstLine = firstNlIdx >= 0 ? trimmed.slice(0, firstNlIdx) : trimmed;
    const headerPrefix = trimmed.slice(0, headerEnd);
    let kind;
    let baselineId = null;
    if (
      UI_OBS_REINDEXED_LINE0_RE.test(firstLine) ||
      UI_OBS_REINDEXED_FOOTER_RE.test(trimmed)
    ) {
      kind = "partial";
    } else if (UI_OBS_DELTA_RE.test(headerPrefix)) {
      kind = "delta";
      const bm = UI_OBS_BASELINE_RE.exec(headerPrefix);
      if (bm) {
        baselineId = bm[1] || bm[2] || bm[3] || null;
      }
    } else if (
      UI_OBS_TREE_ROW_RE.test(trimmed) &&
      !UI_OBS_OMITTED_RE.test(trimmed)
    ) {
      kind = "full";
    } else {
      kind = "partial";
    }
    if (!byKey.has(windowKey)) {
      if (orderedKeys.length >= UI_OBS_MAX_WINDOWS) {
        continue;
      }
      orderedKeys.push(windowKey);
    }
    byKey.set(windowKey, {
      windowKey,
      snapshotId,
      baselineId,
      kind,
    });
  }
  return orderedKeys.map((k) => byKey.get(k));
}

export function extractUiExecObservationMeta(result) {
  const { charLen, imageCount, textBlocks } = estimateContentCharsAndImages(
    result?.content,
  );
  const approxTokens = Math.ceil(
    (charLen + imageCount * UI_OBS_ESTIMATED_IMAGE_CHARS) / 4,
  );
  const isError = Boolean(result?.isError);
  const persisted = normalizeAllowlistedUiSummary(
    result?.details?.[UI_OBS_DETAILS_KEY],
    { fromPersisted: true },
  );
  const summaryFields =
    persisted ??
    normalizeAllowlistedUiSummary(
      isTrustedUiExecSummaryObject(result?.details?.structuredContent)
        ? result.details.structuredContent
        : parseLastTextBlockSummary(textBlocks),
    );
  const windowObs =
    summaryFields.windowObs ?? extractWindowObsFromTextBlocks(textBlocks);
  const lastWin = windowObs.length > 0 ? windowObs[windowObs.length - 1] : null;
  return {
    charLen,
    imageCount,
    approxTokens,
    isError,
    ...summaryFields,
    windowObs,
    isDelta: Boolean(lastWin && lastWin.kind === "delta"),
    windowKey: lastWin ? lastWin.windowKey : null,
  };
}

export function buildUiObservationMaskStub(entry) {
  const statusPart = `status=${entry.isError ? "error" : "ok"}`;
  const errorPart = entry.errorCode ? `, error_code=${entry.errorCode}` : "";
  const escalationPart = entry.escalation
    ? `, escalation=${entry.escalation}`
    : "";
  const unknownPart = entry.hasUnknownActions ? ", unknown_actions=true" : "";
  const noChangePart =
    entry.noChangeStreak > 0
      ? `, no_change_streak=${entry.noChangeStreak}`
      : "";
  const receiptsPart =
    Array.isArray(entry.receipts) && entry.receipts.length > 0
      ? `, receipts=${entry.receipts.join(",")}`
      : "";
  let statePart;
  if (entry.summaryParsed === false) {
    statePart = "QuickJS state unknown";
  } else if (entry.stateReset) {
    const gen = entry.currentGeneration ?? entry.generation;
    statePart =
      gen !== null && gen !== undefined
        ? `QuickJS state reset (gen=${gen})`
        : "QuickJS state reset";
  } else if (entry.generation !== null && entry.generation !== undefined) {
    statePart = `QuickJS state persists (gen=${entry.generation})`;
  } else {
    statePart = "QuickJS state persists";
  }
  const guidePart = entry.hadGuide
    ? "; call ui.help('guide') if playbook needed"
    : "";
  return `[ui_exec obs #${entry.seq} masked (${entry.charLen} chars, ${entry.imageCount} image(s)); ${statusPart}${errorPart}${escalationPart}${unknownPart}${noChangePart}${receiptsPart}; ${statePart}${guidePart}; current UI is in latest ui_exec]`;
}
