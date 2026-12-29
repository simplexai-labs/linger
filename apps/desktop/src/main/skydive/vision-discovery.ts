import { existsSync, readdirSync } from "node:fs";
import os from "node:os";
import path from "node:path";

import {
  BYOK_PROTOCOL_ENDPOINTS,
  normalizeByokPath,
  validByokPath,
} from "@linger/service-kit/byok-endpoint";

import type {
  ActiveModelSourceMode,
  SkydiveByokWireProtocol,
  SkydiveHostProvisionVisionModel,
} from "../skydive-model-provisioner.js";
import {
  asRecord,
  MAX_KEY_BYTES,
  MAX_LIBRARY_MODEL_FILES,
  nonEmptyString,
  normalizeLoopbackV1Url,
  readContainedRegularUtf8,
  readJsonObject,
} from "./fs-helpers.js";

const BYOK_ENDPOINT_SUFFIXES = Object.values(BYOK_PROTOCOL_ENDPOINTS);

function hasDotPathSegment(pathname: string): boolean {
  return pathname
    .split("/")
    .some((segment) => segment === "." || segment === "..");
}

export function resolveByokProtocol(
  rawProtocol: unknown,
  rawEndpoint: unknown,
  rawBaseUrl: unknown,
): SkydiveByokWireProtocol {
  const proto =
    typeof rawProtocol === "string" ? rawProtocol.trim().toLowerCase() : "";
  if (proto === "anthropic" || proto.includes("anthropic")) {
    return "anthropic";
  }
  if (proto === "openai-responses" || proto === "responses") {
    return "openai-responses";
  }
  if (proto === "openai-chat" || proto === "chat") {
    return "openai-chat";
  }

  const endpointHint =
    typeof rawEndpoint === "string"
      ? rawEndpoint.trim().replace(/\/+$/, "").toLowerCase()
      : "";
  const urlHint =
    typeof rawBaseUrl === "string"
      ? rawBaseUrl.trim().replace(/\/+$/, "").toLowerCase()
      : "";
  for (const hint of [endpointHint, urlHint]) {
    if (!hint) continue;
    if (hint.endsWith("/messages")) return "anthropic";
    if (hint.endsWith("/responses")) return "openai-responses";
    if (hint.endsWith("/chat/completions")) return "openai-chat";
  }
  return "openai-chat";
}

export function defaultByokEndpoint(protocol: SkydiveByokWireProtocol): string {
  return BYOK_PROTOCOL_ENDPOINTS[protocol];
}

export function normalizeByokEndpoint(
  rawEndpoint: unknown,
  protocol: SkydiveByokWireProtocol,
): string {
  const trimmed = typeof rawEndpoint === "string" ? rawEndpoint.trim() : "";
  if (trimmed.startsWith("/")) {
    const cleaned = normalizeByokPath(trimmed);
    if (cleaned && validByokPath(cleaned) && !hasDotPathSegment(cleaned)) {
      return cleaned;
    }
  }
  return defaultByokEndpoint(protocol);
}

export function sameHttpOrigin(
  a: string | undefined,
  b: string | undefined,
): boolean {
  if (!a?.trim() || !b?.trim()) return false;
  try {
    const ua = new URL(a.trim());
    const ub = new URL(b.trim());
    return (
      (ua.protocol === "http:" || ua.protocol === "https:") &&
      ua.origin === ub.origin
    );
  } catch {
    return false;
  }
}

export function normalizeByokBaseUrl(
  rawUrl: string,
  rawPath?: string,
): string | undefined {
  try {
    const base = rawUrl.trim();
    if (!base || /[\s?#\\]/.test(base)) return undefined;
    const schemeEnd = base.indexOf("://");
    const rawPathStart = schemeEnd >= 0 ? base.indexOf("/", schemeEnd + 3) : -1;
    if (rawPathStart >= 0 && hasDotPathSegment(base.slice(rawPathStart))) {
      return undefined;
    }
    const url = new URL(base);
    if (url.protocol !== "http:" && url.protocol !== "https:") return undefined;
    if (url.username || url.password || url.search || url.hash) {
      return undefined;
    }

    const originalPathnameEmpty = url.pathname === "" || url.pathname === "/";
    let basePath = url.pathname.replace(/\/+$/, "");
    for (const suffix of BYOK_ENDPOINT_SUFFIXES) {
      if (basePath.toLowerCase().endsWith(suffix)) {
        basePath = basePath.slice(0, -suffix.length).replace(/\/+$/, "");
        break;
      }
    }

    if (typeof rawPath === "string") {
      const trimmedPath = rawPath
        .trim()
        .replace(/^\/+/, "")
        .replace(/\/+$/, "");
      const extra = trimmedPath ? `/${trimmedPath}` : "";
      const joined =
        extra && !basePath.endsWith(extra) ? `${basePath}${extra}` : basePath;
      url.pathname = joined || "/";
    } else if (originalPathnameEmpty) {
      url.pathname = "/v1";
    } else {
      url.pathname = basePath || "/";
    }
    return url.toString().replace(/\/+$/, "");
  } catch {
    return undefined;
  }
}

function parseVisionFlag(value: unknown): boolean | undefined {
  if (typeof value === "boolean") return value;
  if (typeof value === "string") {
    const trimmed = value.trim().toLowerCase();
    if (!trimmed) return false;
    return trimmed !== "off" && trimmed !== "false" && trimmed !== "0";
  }
  return undefined;
}

function findSelectedLocalModel(
  models: readonly SkydiveHostProvisionVisionModel[],
  selectedId: string,
): SkydiveHostProvisionVisionModel | undefined {
  return (
    models.find((entry) => entry.id === selectedId) ??
    models.find((entry) => entry.model === selectedId)
  );
}

function matchesPreferredModel(
  preferredRuntimeModel: string | undefined,
  ...candidates: Array<string | undefined>
): boolean {
  if (!preferredRuntimeModel) return false;
  for (const candidate of candidates) {
    if (!candidate) continue;
    const shortId = candidate.split("/").pop() ?? candidate;
    if (
      candidate === preferredRuntimeModel ||
      shortId === preferredRuntimeModel
    ) {
      return true;
    }
  }
  return false;
}

export function discoverByok(
  stateDir: string,
): SkydiveHostProvisionVisionModel | undefined {
  const data = readJsonObject(path.join(stateDir, "byok.json"), [stateDir]);
  if (!data) return undefined;

  const baseUrl =
    typeof data.base_url === "string"
      ? normalizeByokBaseUrl(
          data.base_url,
          typeof data.path === "string" ? data.path : undefined,
        )
      : undefined;
  const model =
    (typeof data.model_id === "string" ? data.model_id.trim() : "") ||
    (typeof data.model === "string" ? data.model.trim() : "");
  if (!baseUrl || !model) return undefined;

  const protocol = resolveByokProtocol(
    data.protocol,
    data.endpoint,
    data.base_url,
  );
  const provider: "openai-compatible" | "anthropic" =
    protocol === "anthropic" ? "anthropic" : "openai-compatible";
  const endpoint = normalizeByokEndpoint(data.endpoint, protocol);
  const apiKey =
    typeof data.api_key === "string" && data.api_key.trim()
      ? data.api_key.trim()
      : undefined;

  return {
    source: "byok",
    provider,
    protocol,
    baseUrl,
    endpoint,
    model,
    ...(apiKey ? { apiKey } : {}),
    supportsVision: true,
  };
}

export function readActiveModelSource(stateDir: string): {
  readonly activeSourceMode?: ActiveModelSourceMode;
  readonly preferredRuntimeModel?: string;
} {
  const modelSource = readJsonObject(path.join(stateDir, "model-source.json"), [
    stateDir,
  ]);
  if (
    !modelSource ||
    (modelSource.schema !== "localmodels.model-source/v1" &&
      typeof modelSource.mode !== "string")
  ) {
    return {};
  }
  const activeSourceMode =
    modelSource.mode === "local" ||
    modelSource.mode === "byok" ||
    modelSource.mode === "subscription"
      ? modelSource.mode
      : undefined;
  const preferredRuntimeModel =
    typeof modelSource.runtime_model === "string"
      ? modelSource.runtime_model.trim().split("/").pop()?.trim() || undefined
      : undefined;
  return {
    ...(activeSourceMode ? { activeSourceMode } : {}),
    ...(preferredRuntimeModel ? { preferredRuntimeModel } : {}),
  };
}

interface RankedVisionModel {
  readonly rank: number;
  model: SkydiveHostProvisionVisionModel;
}

function collectRuntimeIndexVisionModels(
  stateDir: string,
  allowedKeyRoots: readonly (string | undefined)[],
  runtimeIndex: Record<string, unknown> | undefined,
  preferredRuntimeModel: string | undefined,
  ranked: RankedVisionModel[],
  seenIndex: Map<string, number>,
): void {
  if (!runtimeIndex) return;
  const rawModels = Array.isArray(runtimeIndex.models)
    ? runtimeIndex.models
    : runtimeIndex.models && typeof runtimeIndex.models === "object"
      ? Object.values(runtimeIndex.models as Record<string, unknown>)
      : [];
  for (const item of rawModels) {
    const entry = asRecord(item);
    if (
      !entry ||
      entry.state === "failed" ||
      entry.state === "absent" ||
      entry.state === "downloading"
    ) {
      continue;
    }
    const piSpec = asRecord(entry.pi_spec);
    const isLoaded = entry.state === "loaded";
    const rawUrl = isLoaded
      ? (nonEmptyString(entry.base_url) ?? nonEmptyString(piSpec?.base_url))
      : undefined;
    const entryId = nonEmptyString(entry.id) ?? "";
    const servedModel = nonEmptyString(piSpec?.model) ?? entryId;
    if (!servedModel || (isLoaded && !rawUrl)) continue;
    const supportsVision =
      parseVisionFlag(entry.supports_vision) ??
      parseVisionFlag(entry.vision) ??
      parseVisionFlag(piSpec?.vision) ??
      false;
    if (!supportsVision) continue;
    const baseUrl = rawUrl ? normalizeLoopbackV1Url(rawUrl) : "";
    if (isLoaded && !baseUrl) continue;
    const dedupKey = entryId || servedModel;
    if (seenIndex.has(dedupKey)) continue;
    const apiKeyFile = isLoaded
      ? (nonEmptyString(entry.api_key_file) ??
        nonEmptyString(piSpec?.api_key_file))
      : undefined;
    const apiKey =
      apiKeyFile && !apiKeyFile.includes("\0")
        ? readContainedRegularUtf8(
            path.resolve(stateDir, apiKeyFile),
            MAX_KEY_BYTES,
            allowedKeyRoots,
          )?.trim()
        : undefined;
    const displayName = nonEmptyString(piSpec?.name);
    const candidate: SkydiveHostProvisionVisionModel = {
      source: "local-downloaded",
      ...(entryId && entryId !== servedModel ? { id: entryId } : {}),
      ...(displayName ? { displayName } : {}),
      provider: "openai-compatible",
      baseUrl: baseUrl ?? "",
      model: servedModel,
      ...(apiKey ? { apiKey } : {}),
      supportsVision: true,
      loaded: isLoaded,
    };
    const matchesPreferred = matchesPreferredModel(
      preferredRuntimeModel,
      entryId,
      servedModel,
    );
    const rank =
      isLoaded && matchesPreferred
        ? 3
        : isLoaded
          ? 2
          : matchesPreferred
            ? 1
            : 0;
    seenIndex.set(dedupKey, ranked.length);
    ranked.push({ rank, model: candidate });
  }
}

function collectLibraryVisionModels(
  stateDir: string,
  allowedKeyRoots: readonly (string | undefined)[],
  preferredRuntimeModel: string | undefined,
  ranked: RankedVisionModel[],
  seenIndex: Map<string, number>,
): void {
  // Scan `<state>/library/models/*.json` for downloaded local vision models
  // that are currently unloaded (`state: "idle"`), which `runtime-index.json`
  // omits `base_url` and `pi_spec` for.
  const libraryModelsDir = path.join(stateDir, "library", "models");
  if (!existsSync(libraryModelsDir)) return;
  try {
    const files = readdirSync(libraryModelsDir)
      .filter((name) => name.endsWith(".json"))
      .sort()
      .slice(0, MAX_LIBRARY_MODEL_FILES);
    for (const file of files) {
      const record = readJsonObject(path.join(libraryModelsDir, file), [
        stateDir,
      ]);
      if (
        !record ||
        record.state === "failed" ||
        record.state === "absent" ||
        record.state === "downloading"
      ) {
        continue;
      }
      const recordId = nonEmptyString(record.id) ?? "";
      const plan = asRecord(record.plan);
      const launch = asRecord(plan?.launch);
      const endpoint = asRecord(plan?.endpoint);
      const planModel = asRecord(plan?.model);
      const catalogEntry = asRecord(record.catalog_entry);
      const piSpec = asRecord(record.pi_spec);
      const registration = asRecord(record.registration);

      const supportsVision =
        parseVisionFlag(piSpec?.vision) === true ||
        parseVisionFlag(launch?.vision) === true ||
        parseVisionFlag(record.supports_vision) === true ||
        parseVisionFlag(record.vision) === true;
      if (!supportsVision) continue;

      const servedModel =
        nonEmptyString(piSpec?.model) ??
        nonEmptyString(endpoint?.model) ??
        nonEmptyString(planModel?.model_id) ??
        nonEmptyString(registration?.model) ??
        recordId;
      const dedupKey = recordId || servedModel;
      if (!servedModel) continue;

      const baseDisplayName =
        nonEmptyString(piSpec?.name) ??
        nonEmptyString(planModel?.display_name) ??
        nonEmptyString(catalogEntry?.display_name);
      const quant =
        nonEmptyString(planModel?.quant) ?? nonEmptyString(record.quant);
      const displayName =
        baseDisplayName && quant && !baseDisplayName.includes(quant)
          ? `${baseDisplayName} (${quant})`
          : baseDisplayName;
      const existingIdx = seenIndex.get(dedupKey);
      if (existingIdx !== undefined) {
        const existing = ranked[existingIdx];
        if (existing) {
          existing.model = {
            ...existing.model,
            ...(!existing.model.loaded && recordId && recordId !== servedModel
              ? { id: recordId, model: servedModel }
              : {}),
            ...(!existing.model.displayName && displayName
              ? { displayName }
              : {}),
          };
        }
        continue;
      }

      const isLoaded = record.state === "loaded";
      const rawUrl = isLoaded
        ? (nonEmptyString(piSpec?.base_url) ??
          nonEmptyString(endpoint?.base_url) ??
          nonEmptyString(registration?.base_url))
        : undefined;
      const baseUrl = rawUrl ? (normalizeLoopbackV1Url(rawUrl) ?? "") : "";
      const piSpecApiKeyFile = nonEmptyString(piSpec?.api_key_file);
      const service = asRecord(plan?.service);
      const rawDeployDir =
        nonEmptyString(service?.deploy_dir) ??
        nonEmptyString(record.last_deploy_dir);
      const deployDir =
        rawDeployDir && !rawDeployDir.includes("\0")
          ? rawDeployDir.startsWith("~/") || rawDeployDir.startsWith("~\\")
            ? path.join(os.homedir(), rawDeployDir.slice(2))
            : rawDeployDir
          : undefined;
      const apiKeyPath =
        piSpecApiKeyFile && !piSpecApiKeyFile.includes("\0")
          ? path.resolve(stateDir, piSpecApiKeyFile)
          : deployDir
            ? path.join(deployDir, "api-key")
            : undefined;
      const apiKey =
        isLoaded && apiKeyPath
          ? readContainedRegularUtf8(
              apiKeyPath,
              MAX_KEY_BYTES,
              allowedKeyRoots,
            )?.trim()
          : undefined;

      const candidate: SkydiveHostProvisionVisionModel = {
        source: "local-downloaded",
        ...(recordId && recordId !== servedModel ? { id: recordId } : {}),
        ...(displayName ? { displayName } : {}),
        provider: "openai-compatible",
        baseUrl,
        model: servedModel,
        ...(apiKey ? { apiKey } : {}),
        supportsVision: true,
        loaded: isLoaded,
      };
      seenIndex.set(dedupKey, ranked.length);
      const matchesPreferred = matchesPreferredModel(
        preferredRuntimeModel,
        recordId,
        servedModel,
      );
      const rank =
        isLoaded && baseUrl
          ? matchesPreferred
            ? 3
            : 2
          : matchesPreferred
            ? -1
            : -2;
      ranked.push({ rank, model: candidate });
    }
  } catch {
    // Best-effort scan of downloaded library records.
  }
}

export function discoverVisionModels(options: {
  readonly stateDir: string;
  readonly lingerHomeDir?: string;
  readonly localmodelsBaseDir?: string;
  readonly runtimeIndex: Record<string, unknown> | undefined;
  readonly selectedLocalModelId?: string;
}): {
  readonly activeSourceMode?: ActiveModelSourceMode;
  readonly byok?: SkydiveHostProvisionVisionModel;
  readonly localVision?: SkydiveHostProvisionVisionModel;
  readonly runnableLocalVision?: SkydiveHostProvisionVisionModel;
  readonly localVisionModels: readonly SkydiveHostProvisionVisionModel[];
} {
  const byok = discoverByok(options.stateDir);
  const { activeSourceMode, preferredRuntimeModel } = readActiveModelSource(
    options.stateDir,
  );
  const allowedKeyRoots = [
    options.stateDir,
    options.lingerHomeDir,
    options.localmodelsBaseDir,
  ];
  const ranked: RankedVisionModel[] = [];
  const seenIndex = new Map<string, number>();

  collectRuntimeIndexVisionModels(
    options.stateDir,
    allowedKeyRoots,
    options.runtimeIndex,
    preferredRuntimeModel,
    ranked,
    seenIndex,
  );
  collectLibraryVisionModels(
    options.stateDir,
    allowedKeyRoots,
    preferredRuntimeModel,
    ranked,
    seenIndex,
  );

  ranked.sort((a, b) => b.rank - a.rank);
  const localVisionModels = ranked.map((entry) => entry.model);
  const runnableLocalModels = localVisionModels.filter((entry) =>
    Boolean(entry.baseUrl),
  );
  const selectedId = options.selectedLocalModelId?.trim();
  const localVision =
    (selectedId
      ? findSelectedLocalModel(localVisionModels, selectedId)
      : undefined) ?? localVisionModels[0];
  const runnableLocalVision =
    (selectedId
      ? findSelectedLocalModel(runnableLocalModels, selectedId)
      : undefined) ?? runnableLocalModels[0];

  return {
    ...(activeSourceMode ? { activeSourceMode } : {}),
    ...(byok ? { byok } : {}),
    ...(localVision ? { localVision } : {}),
    ...(runnableLocalVision ? { runnableLocalVision } : {}),
    localVisionModels,
  };
}
