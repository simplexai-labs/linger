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
