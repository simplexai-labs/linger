import {
  BYOK_PROTOCOL_ENDPOINTS,
  DEFAULT_BYOK_PATH,
  normalizeByokBaseUrl,
  normalizeByokPath,
  validByokPath,
} from "@linger/service-kit/byok-endpoint";
import type { components } from "@linger/wire-contracts/teamhub-public/types";

import { compareComputerVersion } from "@/features/local-computer/computer-version";
import type { Translate } from "@/i18n/language";

import { localModelsMessages as m } from "./local-models.messages";
import { contextThousands } from "./local-models-rules";
import type {
  ModelSourceRuntime,
  ModelSourceStatus,
} from "./model-source-queries";

type Schemas = components["schemas"];
type ByokProtocol = Schemas["ByokProtocol"];

const protocolEntries: readonly (readonly [ByokProtocol, string])[] = [
  ["openai-chat", BYOK_PROTOCOL_ENDPOINTS["openai-chat"]],
  ["openai-responses", BYOK_PROTOCOL_ENDPOINTS["openai-responses"]],
  ["anthropic", BYOK_PROTOCOL_ENDPOINTS.anthropic],
];

export interface ByokParsedUrl {
  readonly baseUrl: string;
  readonly endpoint: string;
  readonly explicitEndpoint: boolean;
  readonly origin: string;
  readonly path: string;
  readonly protocol: ByokProtocol;
  readonly runtime: ModelSourceRuntime;
}

export interface ParseByokUrlOptions {
  readonly preserveEmptyEndpointForUrl?: string;
  readonly preserveProtocol?: ByokProtocol;
}

/** Trims surrounding whitespace and trailing slashes from a full BYOK URL. */
export function normalizeByokFullUrl(value: string): string {
  return value.trim().replace(/\/+$/u, "");
}

/** Joins a saved BYOK base URL, path, and endpoint into one full URL string. */
export function formatByokFullUrl(
  saved: Pick<ModelSourceStatus["byok"], "base_url" | "endpoint" | "path">,
): string {
  const base = normalizeByokBaseUrl(saved.base_url ?? "");
  if (!base) return "";
  const path = normalizeByokPath(saved.path ?? "");
  const endpoint = normalizeByokPath(saved.endpoint ?? "");
  return `${base}${path}${endpoint}`;
}

function isAnthropicHostname(hostname: string): boolean {
  const lower = hostname.toLowerCase();
  return lower === "anthropic.com" || lower.endsWith(".anthropic.com");
}

/**
 * Splits a single user-entered BYOK URL into the wire fields TeamHub and
 * Linger's built-in Pi runtime expect (`base_url`, `path`, `endpoint`,
 * `protocol`). BYOK always runs directly on Pi regardless of API protocol.
 * Returns null when the input is not a clean http(s) URL without query,
 * hash, or embedded credentials.
 */
export function parseByokFullUrl(
  rawUrl: string,
  options?: ParseByokUrlOptions,
): ByokParsedUrl | null {
  const normalized = normalizeByokFullUrl(rawUrl);
  if (!normalized || /[\s?#\\]/u.test(normalized)) return null;

  let parsed: URL;
  try {
    parsed = new URL(normalized);
  } catch {
    return null;
  }

  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return null;
  if (!parsed.hostname || parsed.username || parsed.password) return null;
  if (parsed.search || parsed.hash) return null;

  const rawPathname = parsed.pathname.replace(/\/+$/u, "");
  const matchedSuffix = protocolEntries.find(([, suffix]) =>
    rawPathname.endsWith(suffix),
  );

  let path: string;
  let endpoint: string;
  let protocol: ByokProtocol;
  let explicitEndpoint: boolean;

  if (matchedSuffix) {
    [protocol, endpoint] = matchedSuffix;
    path = rawPathname.slice(0, -endpoint.length);
    explicitEndpoint = true;
  } else if (
    options?.preserveEmptyEndpointForUrl &&
    normalized === options.preserveEmptyEndpointForUrl
  ) {
    path = rawPathname;
    endpoint = "";
    protocol =
      options.preserveProtocol ??
      (isAnthropicHostname(parsed.hostname) ? "anthropic" : "openai-chat");
    explicitEndpoint = true;
  } else {
    path = rawPathname || DEFAULT_BYOK_PATH;
    protocol = isAnthropicHostname(parsed.hostname)
      ? "anthropic"
      : "openai-chat";
    endpoint = BYOK_PROTOCOL_ENDPOINTS[protocol];
    explicitEndpoint = false;
  }

  if (!validByokPath(path) || !validByokPath(endpoint)) return null;

  return {
    baseUrl: parsed.origin,
    endpoint,
    explicitEndpoint,
    origin: parsed.origin,
    path,
    protocol,
    runtime: "pi",
  };
}

/** Independent Kit and standard discovery share one origin and the /v1 API root. */
export function parseHostedUrl(raw: string) {
  const parsed = parseByokFullUrl(raw);
  if (
    !parsed ||
    parsed.path !== DEFAULT_BYOK_PATH ||
    parsed.protocol !== "openai-chat"
  )
    return null;
  // DNS resolution and the private-network HTTP policy belong to the
  // Computer making the request, just as they do for BYOK.
  return parsed;
}

export interface ByokDraftState {
  audio?: boolean;
  apiKey: string;
  editing: boolean;
  /** The saved BYOK endpoint being edited, on a Computer that keeps several. */
  endpointId?: string;
  /** What the model field holds: the model itself, or the next one to add. */
  modelId: string;
  /** The enabled models, default first, on a Computer that keeps several. */
  modelIds?: readonly string[];
  urlValue: string;
}

const FIRST_SEVERAL_BYOK_MODELS_VERSION = "0.84.0";

/** Whether a Computer keeps several models for one BYOK endpoint. */
export function keepsSeveralByokModels(daemonVersion: string | undefined) {
  if (!daemonVersion) return false;
  const order = compareComputerVersion(
    daemonVersion,
    FIRST_SEVERAL_BYOK_MODELS_VERSION,
  );
  // A development build has no comparable version.
  return order === undefined || order >= 0;
}

/** The models a draft enables, default first. A typed one counts before it is added. */
export function enabledByokModels({
  modelId,
  modelIds = [],
}: Pick<ByokDraftState, "modelId" | "modelIds">): string[] {
  const typed = modelId.trim();
  return typed && !modelIds.includes(typed)
    ? [...modelIds, typed]
    : [...modelIds];
}

/** A fresh ID for a BYOK endpoint the person is adding. */
export function newByokEndpointId(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(4)), (byte) =>
    byte.toString(16).padStart(2, "0"),
  ).join("");
}

export function savedEndpoint(
  status: ModelSourceStatus,
  hosted: boolean,
  endpointId?: string,
): ModelSourceStatus["byok"] {
  const saved = hosted
    ? status.self_hosted?.endpoint
    : endpointId
      ? status.byok_endpoints?.find(({ id }) => id === endpointId)?.endpoint
      : status.byok;
  return saved ?? { configured: false, key_saved: false };
}

export function initialByokDraft(
  status: ModelSourceStatus,
  hosted = false,
  endpointId?: string,
  severalModels = false,
): ByokDraftState {
  const saved = savedEndpoint(status, hosted, endpointId);
  const initialUrl = hosted ? (saved.base_url ?? "") : formatByokFullUrl(saved);
  const initialModelId = saved.model_id ?? "";
  const hasSavedConfig = Boolean(
    saved.configured && initialUrl && initialModelId,
  );
  return {
    ...(hosted ? { audio: status.self_hosted?.audio ?? false } : {}),
    ...(endpointId ? { endpointId } : {}),
    apiKey: "",
    editing: !hasSavedConfig,
    ...(severalModels || endpointId
      ? {
          modelId: "",
          modelIds: initialModelId
            ? [
                initialModelId,
                ...(status.byok_endpoints?.find(({ id }) => id === endpointId)
                  ?.other_model_ids ?? []),
              ]
            : [],
        }
      : { modelId: initialModelId }),
    urlValue: initialUrl,
  };
}

export function isByokDraftDirty(
  draft: ByokDraftState,
  status: ModelSourceStatus,
  hosted = false,
): boolean {
  if (!draft.editing) return false;
  const baseline = initialByokDraft(
    status,
    hosted,
    draft.endpointId,
    draft.modelIds !== undefined,
  );
  return (
    draft.urlValue !== baseline.urlValue ||
    enabledByokModels(draft).join("\n") !==
      enabledByokModels(baseline).join("\n") ||
    draft.apiKey !== baseline.apiKey ||
    draft.audio !== baseline.audio
  );
}

/** A context window as the BYOK form shows it. */
export function byokContextLabel(tokens: number, t: Translate) {
  const thousands = contextThousands(tokens);
  return thousands === undefined
    ? t(m.byokContextTokens, { tokens })
    : t(m.byokContextKilo, { thousands });
}
