import { readFileSync } from "node:fs";
import { isIP } from "node:net";

const {
  schema,
  reasoning_budget_tokens: budget,
  skydive_priority: rawSkydivePriority,
} = JSON.parse(
  readFileSync(new URL("./structured.json", import.meta.url), "utf8"),
);

const SKYDIVE_PRIORITY_HEADER = "X-Skydive-Priority";
const SKYDIVE_PRIORITY_HEADER_LOWER = "x-skydive-priority";

function normalizeSkydivePriority(value) {
  if (typeof value !== "string") return "";
  const normalized = value.trim().toLowerCase();
  return normalized === "foreground" || normalized === "background"
    ? normalized
    : "";
}

function isPrivateIPv4(host) {
  const parts = host.split(".");
  if (parts.length !== 4) return false;
  const nums = [];
  for (const part of parts) {
    if (!/^\d{1,3}$/.test(part)) return false;
    const n = Number(part);
    if (!Number.isInteger(n) || n < 0 || n > 255) return false;
    nums.push(n);
  }
  if (nums[0] === 127 || nums[0] === 10) return true;
  if (nums[0] === 172 && nums[1] >= 16 && nums[1] <= 31) return true;
  if (nums[0] === 192 && nums[1] === 168) return true;
  if (nums[0] === 169 && nums[1] === 254) return true;
  return false;
}

function isPrivateIPv6(host) {
  const bare = host.split("%")[0].toLowerCase();
  if (isIP(bare) !== 6) return false;
  if (bare === "::1") return true;
  if (/^f[cd][0-9a-f]{2}:/.test(bare) || /^fe[89ab][0-9a-f]:/.test(bare)) {
    return true;
  }
  if (bare.startsWith("::ffff:")) {
    const tail = bare.slice("::ffff:".length);
    if (isPrivateIPv4(tail)) return true;
    const hexMatch = /^([0-9a-f]{1,4}):([0-9a-f]{1,4})$/.exec(tail);
    if (hexMatch) {
      const hi = Number.parseInt(hexMatch[1], 16);
      const lo = Number.parseInt(hexMatch[2], 16);
      const dotted = `${(hi >> 8) & 0xff}.${hi & 0xff}.${(lo >> 8) & 0xff}.${lo & 0xff}`;
      return isPrivateIPv4(dotted);
    }
  }
  return false;
}

function isPrivateOrLoopbackBaseUrl(rawUrl) {
  if (typeof rawUrl !== "string" || !rawUrl.trim()) return false;
  try {
    const parsed = new URL(rawUrl.trim());
    if (
      (parsed.protocol !== "http:" && parsed.protocol !== "https:") ||
      parsed.username ||
      parsed.password
    ) {
      return false;
    }
    const host = parsed.hostname.toLowerCase().replace(/^\[|\]$/g, "");
    if (!host) return false;
    if (isIP(host) === 4) return isPrivateIPv4(host);
    if (isIP(host.split("%")[0]) === 6) return isPrivateIPv6(host);
    if (host === "localhost") return true;
    return (
      host.length > 6 &&
      host.endsWith(".local") &&
      !host.startsWith(".") &&
      !host.includes("..")
    );
  } catch {
    return false;
  }
}

function stripPriorityHeader(headers, modelHeaders) {
  if (!headers || typeof headers !== "object") return;
  for (const key of Object.keys(headers)) {
    if (key.toLowerCase() === SKYDIVE_PRIORITY_HEADER_LOWER) {
      headers[key] = null;
    }
  }
  if (modelHeaders && typeof modelHeaders === "object") {
    for (const key of Object.keys(modelHeaders)) {
      if (key.toLowerCase() === SKYDIVE_PRIORITY_HEADER_LOWER) {
        headers[key] = null;
      }
    }
  }
}

const skydivePriority = normalizeSkydivePriority(rawSkydivePriority);

export default function registerStructuredOutputExtension(pi) {
  if (schema !== undefined && schema !== null) {
    pi.on("before_provider_request", (event) => {
      if (!event?.payload || typeof event.payload !== "object") {
        return undefined;
      }
      return {
        ...event.payload,
        ...(budget ? { reasoning_budget_tokens: budget } : {}),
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
  }
  if (skydivePriority) {
    pi.on("before_provider_headers", (event, ctx) => {
      if (!event?.headers || typeof event.headers !== "object") {
        return;
      }
      stripPriorityHeader(event.headers, ctx?.model?.headers);
      if (isPrivateOrLoopbackBaseUrl(ctx?.model?.baseUrl)) {
        event.headers[SKYDIVE_PRIORITY_HEADER] = skydivePriority;
      }
    });
  }
}
