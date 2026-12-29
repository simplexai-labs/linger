import { randomUUID } from "node:crypto";
import { existsSync, readFileSync } from "node:fs";

const schemaPath = new URL("./structured.json", import.meta.url);
const schema = existsSync(schemaPath)
  ? JSON.parse(readFileSync(schemaPath, "utf8"))
  : undefined;

const SKYDIVE_PRIORITY_HEADER = "X-Skydive-Priority";
const SKYDIVE_PRIORITY_CACHE_KEY = Symbol.for("linger.pi.skydivePriority");
const hasSkydivePriorityEnv = Object.hasOwn(
  process.env,
  "LINGER_PI_SKYDIVE_PRIORITY",
);
const rawSkydivePriority = hasSkydivePriorityEnv
  ? (process.env.LINGER_PI_SKYDIVE_PRIORITY ?? "").trim().toLowerCase()
  : typeof globalThis[SKYDIVE_PRIORITY_CACHE_KEY] === "string"
    ? globalThis[SKYDIVE_PRIORITY_CACHE_KEY]
    : "";
if (hasSkydivePriorityEnv) {
  delete process.env.LINGER_PI_SKYDIVE_PRIORITY;
}
const skydivePriority =
  rawSkydivePriority === "foreground" || rawSkydivePriority === "background"
    ? rawSkydivePriority
    : "";
globalThis[SKYDIVE_PRIORITY_CACHE_KEY] = skydivePriority;

function isManagedKitModel(model) {
  if (!model || typeof model !== "object" || Array.isArray(model)) {
    return false;
  }
  const provider =
    typeof model.provider === "string"
      ? model.provider.trim().toLowerCase()
      : "";
  const api = typeof model.api === "string" ? model.api.trim() : "";
  return (
    provider.startsWith("localmodels-lib-") && api === "openai-completions"
  );
}

function applySkydivePriorityHeader(headers, modelHeaders, priority) {
  if (!headers || typeof headers !== "object") return;
  const target = SKYDIVE_PRIORITY_HEADER.toLowerCase();
  if (!priority) {
    for (const source of [headers, modelHeaders]) {
      if (!source || typeof source !== "object") continue;
      for (const key of Object.keys(source)) {
        if (key.toLowerCase() === target) {
          headers[key] = null;
        }
      }
    }
    return;
  }
  for (const key of Object.keys(headers)) {
    if (key.toLowerCase() === target) {
      delete headers[key];
    }
  }
  const modelMatches = [];
  if (modelHeaders && typeof modelHeaders === "object") {
    for (const key of Object.keys(modelHeaders)) {
      if (key.toLowerCase() === target) {
        modelMatches.push(key);
      }
    }
  }
  for (const key of modelMatches) {
    headers[key] = null;
  }
  const writeKey =
    modelMatches.length > 0 &&
    modelMatches.includes(SKYDIVE_PRIORITY_HEADER) &&
    modelMatches[modelMatches.length - 1] !== SKYDIVE_PRIORITY_HEADER
      ? modelMatches[modelMatches.length - 1]
      : SKYDIVE_PRIORITY_HEADER;
  headers[writeKey] = priority;
}

const SCHEDULING_HEADER_NAMES = [
  "X-Linger-Tier",
  "X-Linger-Priority",
  "X-Linger-Blocking-Parent",
  "X-Linger-Session-Key",
  "X-Linger-Request-Id",
  "X-Linger-Room-Id",
  "X-Linger-Run-Kind",
];
const ALLOWED_TIERS = new Set(["interactive", "background", "system"]);
const ALLOWED_RUN_KINDS = new Set([
  "chat",
  "routine",
  "follow_up",
  "task",
  "compact",
  "warmup",
]);
const SAFE_HEADER_VALUE = /^[\x20-\x7e]{1,200}$/;
const QUEUE_ID_VALUE = /^[A-Za-z0-9._:/-]{1,128}$/;

function buildPerRequestId(baseId) {
  const id = randomUUID();
  if (typeof baseId !== "string") return id;
  const trimmed = baseId.trim();
  if (!trimmed || !QUEUE_ID_VALUE.test(trimmed)) return id;
  return `${trimmed.slice(0, 90)}:${id}`;
}

function isOnDeviceLocalKitModel(model) {
  if (!model || typeof model !== "object" || Array.isArray(model)) return false;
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
  if (parsed.protocol !== "http:") return false;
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

function readSchedulingHeaders() {
  let raw;
  try {
    raw = readFileSync(
      new URL("./linger-scheduling.json", import.meta.url),
      "utf8",
    );
  } catch {
    return undefined;
  }
  let doc;
  try {
    doc = JSON.parse(raw);
  } catch {
    return undefined;
  }
  const src = doc?.headers;
  if (!src || typeof src !== "object" || Array.isArray(src)) return undefined;
  const out = {};
  for (const name of SCHEDULING_HEADER_NAMES) {
    const value = src[name];
    if (typeof value !== "string" || !SAFE_HEADER_VALUE.test(value)) continue;
    const trimmed = value.trim();
    if (!trimmed) continue;
    if (name === "X-Linger-Tier" && !ALLOWED_TIERS.has(trimmed)) continue;
    if (name === "X-Linger-Priority") {
      if (!/^\d{1,3}$/.test(trimmed)) continue;
      const num = Number(trimmed);
      if (!Number.isInteger(num) || num < 0 || num > 100) continue;
      out[name] = String(num);
      continue;
    }
    if (name === "X-Linger-Run-Kind" && !ALLOWED_RUN_KINDS.has(trimmed)) {
      continue;
    }
    if (name === "X-Linger-Session-Key" && trimmed.startsWith("__")) continue;
    if (
      (name === "X-Linger-Blocking-Parent" || name === "X-Linger-Request-Id") &&
      !QUEUE_ID_VALUE.test(trimmed)
    ) {
      continue;
    }
    if (name === "X-Linger-Room-Id" && trimmed.length > 128) {
      continue;
    }
    out[name] = trimmed;
  }
  return out;
}

export default function registerStructuredOutputExtension(pi) {
  let warmup;
  pi.on("before_provider_headers", (event, ctx) => {
    if (!event?.headers || typeof event.headers !== "object") {
      return undefined;
    }
    const effectivePriority =
      skydivePriority && isManagedKitModel(ctx?.model) ? skydivePriority : "";
    applySkydivePriorityHeader(
      event.headers,
      ctx?.model?.headers,
      effectivePriority,
    );
    for (const source of [event.headers, ctx?.model?.headers]) {
      if (!source || typeof source !== "object") continue;
      for (const key of Object.keys(source)) {
        if (key.toLowerCase().startsWith("x-linger-")) {
          event.headers[key] = null;
        }
      }
    }
    if (!isOnDeviceLocalKitModel(ctx?.model)) {
      return undefined;
    }
    const headers = readSchedulingHeaders();
    if (!headers) return undefined;
    for (const [key, value] of Object.entries(headers)) {
      if (key === "X-Linger-Request-Id") continue;
      event.headers[key] = value;
    }
    event.headers["X-Linger-Request-Id"] = buildPerRequestId(
      headers["X-Linger-Request-Id"],
    );
    return undefined;
  });
  pi.on("before_provider_request", (event) => {
    warmup = undefined;
    if (!event?.payload || typeof event.payload !== "object") {
      return undefined;
    }
    const payload = { ...event.payload };
    // A warm-up only needs the model to read the prompt. It starts this
    // process, so its request is the first one. The environment holds the mark
    // because Pi reloads this module for every new session.
    if (process.env.LINGER_PI_WARMUP_READ_ONLY === "1") {
      delete process.env.LINGER_PI_WARMUP_READ_ONLY;
      delete payload.max_completion_tokens;
      payload.max_tokens = 1;
      warmup = "capped";
    }
    if (!schema) {
      return warmup ? payload : undefined;
    }
    return {
      ...payload,
      response_format: {
        type: "json_schema",
        json_schema: {
          name: "structured_output",
          strict: true,
          schema,
        },
      },
    };
  });

  // Pi can mistake a length stop below the model's output limit for context
  // overflow. Only the intentional one-token stop should skip its retry.
  pi.on("message_end", ({ message }) => {
    if (warmup !== "capped" || message?.role !== "assistant") return;
    warmup =
      message.stopReason === "length" && message.usage?.output === 1
        ? "truncated"
        : undefined;
  });
  pi.on("session_before_compact", ({ reason, willRetry }) => {
    if (warmup === "truncated" && reason === "overflow" && willRetry) {
      warmup = undefined;
      return { cancel: true };
    }
    return undefined;
  });
  pi.on("agent_settled", () => {
    warmup = undefined;
    // A warm-up can settle without a request. Its mark must not cap a real turn.
    delete process.env.LINGER_PI_WARMUP_READ_ONLY;
  });
}
