import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";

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

function stripSchedulingHeaders(headers, modelHeaders) {
  for (const source of [headers, modelHeaders]) {
    if (!source || typeof source !== "object") continue;
    for (const key of Object.keys(source)) {
      if (key.toLowerCase().startsWith("x-linger-")) {
        headers[key] = null;
      }
    }
  }
}

function validateHeaderValue(name, value) {
  if (typeof value !== "string" || !SAFE_HEADER_VALUE.test(value)) {
    return undefined;
  }
  const trimmed = value.trim();
  if (!trimmed) return undefined;
  switch (name) {
    case "X-Linger-Tier":
      return ALLOWED_TIERS.has(trimmed) ? trimmed : undefined;
    case "X-Linger-Priority": {
      if (!/^\d{1,3}$/.test(trimmed)) return undefined;
      const num = Number(trimmed);
      return Number.isInteger(num) && num >= 0 && num <= 100
        ? String(num)
        : undefined;
    }
    case "X-Linger-Run-Kind":
      return ALLOWED_RUN_KINDS.has(trimmed) ? trimmed : undefined;
    case "X-Linger-Session-Key":
      return trimmed.startsWith("__") ? undefined : trimmed;
    case "X-Linger-Blocking-Parent":
    case "X-Linger-Request-Id":
      return QUEUE_ID_VALUE.test(trimmed) ? trimmed : undefined;
    case "X-Linger-Room-Id":
      return trimmed.length <= 128 ? trimmed : undefined;
    default:
      return undefined;
  }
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
    const validated = validateHeaderValue(name, src[name]);
    if (validated !== undefined) {
      out[name] = validated;
    }
  }
  return out;
}

export default function registerSchedulingExtension(pi) {
  pi.on("before_provider_headers", (event, ctx) => {
    if (!event?.headers || typeof event.headers !== "object") {
      return undefined;
    }
    stripSchedulingHeaders(event.headers, ctx?.model?.headers);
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
}
