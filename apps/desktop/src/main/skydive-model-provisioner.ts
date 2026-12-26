import { existsSync, lstatSync, readdirSync, readFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";

import type {
  SkydiveConfiguredModelSummary,
  SkydiveConfiguredVoiceSummary,
  SkydiveModelSourcePreference,
  SkydiveMode,
  SkydivePointerSpeedMode,
} from "../shared/api.js";

const MAX_STATE_BYTES = 512 * 1024;
const MAX_KEY_BYTES = 4 * 1024;
const MAX_LIBRARY_MODEL_FILES = 128;

export type SkydiveByokWireProtocol =
  | "openai-chat"
  | "openai-responses"
  | "anthropic";
export type ActiveModelSourceMode = "local" | "byok" | "subscription";

export interface SkydiveHostProvisionVisionModel {
  readonly source: "byok" | "local-downloaded";
  readonly id?: string;
  readonly displayName?: string;
  readonly provider: "openai-compatible" | "anthropic";
  readonly protocol?: SkydiveByokWireProtocol;
  readonly baseUrl: string;
  readonly endpoint?: string;
  readonly model: string;
  readonly apiKey?: string;
  readonly supportsVision: true;
  readonly loaded?: boolean;
}

export interface SkydiveHostProvisionSpeech {
  readonly enabled: boolean;
  readonly sileroVadOnnxPath?: string;
  readonly stt?: {
    readonly baseUrl: string;
    readonly model?: string;
    readonly apiKey?: string;
  };
  readonly tts?: {
    readonly baseUrl: string;
    readonly model?: string;
    readonly voice?: string;
    readonly apiKey?: string;
  };
}

export interface SkydiveHostProvisionPayload {
  readonly schemaVersion: 1;
  readonly storageDir: string;
  readonly visionModel?: SkydiveHostProvisionVisionModel;
  readonly speech: SkydiveHostProvisionSpeech;
  readonly preferences: {
    readonly mode: SkydiveMode;
    readonly launcherShortcut: string;
    readonly pointerSpeedMode?: SkydivePointerSpeedMode;
    readonly customInstructions?: string;
    readonly sendSystemAudio?: boolean;
    readonly idleCaptureHibernateMs: number;
  };
}

export interface DiscoveredLocalModelsInventory {
  readonly activeSourceMode?: ActiveModelSourceMode;
  readonly byok?: SkydiveHostProvisionVisionModel;
  readonly localVision?: SkydiveHostProvisionVisionModel;
  readonly runnableLocalVision?: SkydiveHostProvisionVisionModel;
  readonly localVisionModels: readonly SkydiveHostProvisionVisionModel[];
  readonly stt?: {
    readonly baseUrl: string;
    readonly model?: string;
    readonly apiKey?: string;
  };
  readonly tts?: {
    readonly baseUrl: string;
    readonly model?: string;
    readonly voice?: string;
    readonly apiKey?: string;
  };
  readonly speechInstalled: boolean;
  readonly configuredVoice: SkydiveConfiguredVoiceSummary;
  readonly sileroVadPath?: string;
}

export interface ProvisionResolution {
  readonly payload: SkydiveHostProvisionPayload;
  readonly inventory: DiscoveredLocalModelsInventory;
  readonly modelStatus: "ready" | "MODEL_NOT_CONFIGURED";
}

export function toConfiguredModelSummary(
  model: SkydiveHostProvisionVisionModel,
): SkydiveConfiguredModelSummary {
  return {
    source: model.source,
    ...(model.id ? { id: model.id } : {}),
    ...(model.displayName ? { displayName: model.displayName } : {}),
    provider: model.provider,
    ...(model.protocol ? { protocol: model.protocol } : {}),
    baseUrl: model.baseUrl,
    model: model.model,
    ...(model.loaded !== undefined ? { loaded: model.loaded } : {}),
  };
}

function readRegularUtf8(
  filePath: string,
  maxBytes: number,
): string | undefined {
  try {
    const stat = lstatSync(filePath);
    if (!stat.isFile() || stat.isSymbolicLink() || stat.size > maxBytes) {
      return undefined;
    }
    return readFileSync(filePath, "utf8");
  } catch {
    return undefined;
  }
}

function readJsonObject(filePath: string): Record<string, unknown> | undefined {
  const raw = readRegularUtf8(filePath, MAX_STATE_BYTES);
  if (!raw) return undefined;
  try {
    const parsed: unknown = JSON.parse(raw);
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
      return parsed as Record<string, unknown>;
    }
    return undefined;
  } catch {
    return undefined;
  }
}

const BYOK_ENDPOINT_SUFFIXES = [
  "/chat/completions",
  "/responses",
  "/messages",
] as const;

function resolveByokProtocol(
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

function defaultByokEndpoint(protocol: SkydiveByokWireProtocol): string {
  switch (protocol) {
    case "anthropic":
      return "/messages";
    case "openai-responses":
      return "/responses";
    case "openai-chat":
      return "/chat/completions";
  }
}

function normalizeByokBaseUrl(
  rawUrl: string,
  rawPath?: string,
): string | undefined {
  try {
    const base = rawUrl.trim();
    if (!base) return undefined;
    const url = new URL(base);
    if (url.protocol !== "http:" && url.protocol !== "https:") return undefined;
    if (url.username || url.password) return undefined;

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

function normalizeLoopbackV1Url(rawUrl: string): string | undefined {
  try {
    const url = new URL(rawUrl.trim());
    if (url.protocol !== "http:") return undefined;
    if (url.username || url.password) return undefined;
    const host = url.hostname.toLowerCase();
    if (host !== "127.0.0.1" && host !== "localhost" && host !== "::1") {
      return undefined;
    }
    const cleanPath = url.pathname.replace(/\/+$/, "");
    url.pathname = cleanPath.endsWith("/v1")
      ? cleanPath
      : `${cleanPath}/v1`.replace(/\/+/g, "/");
    return url.toString().replace(/\/+$/, "");
  } catch {
    return undefined;
  }
}

function discoverByok(
  stateDir: string,
): SkydiveHostProvisionVisionModel | undefined {
  const data = readJsonObject(path.join(stateDir, "byok.json"));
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
  const customEndpoint =
    typeof data.endpoint === "string" && data.endpoint.trim().startsWith("/")
      ? data.endpoint.trim().replace(/\/+$/, "")
      : "";
  const endpoint = customEndpoint || defaultByokEndpoint(protocol);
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

function nonEmptyString(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() ? value.trim() : undefined;
}

function asRecord(value: unknown): Record<string, unknown> | undefined {
  return value && typeof value === "object" && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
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

function isSidecarRecordStopped(
  obj: Record<string, unknown> | undefined,
): boolean {
  return Boolean(obj && (obj.state === "stopped" || obj.running === false));
}

function readSidecarApiKey(
  stateDir: string,
  kind: "speech" | "tts",
  apiKeyFile?: string,
): string | undefined {
  const candidate = apiKeyFile
    ? path.resolve(stateDir, apiKeyFile)
    : path.join(stateDir, kind, "api-key");
  const raw = readRegularUtf8(candidate, MAX_KEY_BYTES)?.trim();
  return raw || undefined;
}

function parseSidecarEndpointObject(
  stateDir: string,
  kind: "speech" | "tts",
  obj: Record<string, unknown>,
  requireRunning = false,
): {
  stopped: boolean;
  endpoint?: {
    baseUrl: string;
    model?: string;
    voice?: string;
    apiKey?: string;
  };
} {
  if (obj.state === "stopped" || obj.running === false) {
    return { stopped: true };
  }
  if (
    requireRunning &&
    obj.running !== true &&
    obj.state !== "loaded" &&
    obj.state !== "running"
  ) {
    return { stopped: true };
  }
  const rawUrl =
    nonEmptyString(obj.base_url) ??
    nonEmptyString(obj.url) ??
    (typeof obj.port === "number" ? `http://127.0.0.1:${obj.port}` : undefined);
  const baseUrl = rawUrl ? normalizeLoopbackV1Url(rawUrl) : undefined;
  if (!baseUrl) return { stopped: false };
  const model =
    nonEmptyString(obj.active_model) ??
    nonEmptyString(obj.model_id) ??
    nonEmptyString(obj.model);
  const voice =
    kind === "tts"
      ? (nonEmptyString(obj.default_voice) ?? nonEmptyString(obj.voice))
      : undefined;
  const apiKey = readSidecarApiKey(
    stateDir,
    kind,
    nonEmptyString(obj.api_key_file) ?? nonEmptyString(obj.key_file),
  );
  return {
    stopped: false,
    endpoint: {
      baseUrl,
      ...(model ? { model } : {}),
      ...(voice ? { voice } : {}),
      ...(apiKey ? { apiKey } : {}),
    },
  };
}

function isRuntimeRecordAtLeastAsNew(
  runtimeRecord: Record<string, unknown> | undefined,
  runtimeIndex: Record<string, unknown> | undefined,
): boolean {
  if (!runtimeRecord) return false;
  if (!runtimeIndex) return true;
  const indexUpdated = nonEmptyString(runtimeIndex.updated_at);
  const recordUpdated = nonEmptyString(runtimeRecord.updated_at);
  if (!indexUpdated || !recordUpdated) return false;
  const indexMs = Date.parse(indexUpdated);
  const recordMs = Date.parse(recordUpdated);
  if (!Number.isFinite(indexMs) || !Number.isFinite(recordMs)) return false;
  return recordMs >= indexMs;
}

function listInstalledSidecarModelIds(
  stateDir: string,
  kind: "speech" | "tts",
): string[] {
  const modelsDir = path.join(stateDir, kind, "models");
  if (!existsSync(modelsDir)) return [];
  try {
    const names = readdirSync(modelsDir)
      .filter((name) => name.endsWith(".json"))
      .sort()
      .slice(0, MAX_LIBRARY_MODEL_FILES);
    const ids: string[] = [];
    for (const name of names) {
      const record = readJsonObject(path.join(modelsDir, name));
      if (!record) continue;
      if (
        record.state === "failed" ||
        record.state === "absent" ||
        record.state === "downloading"
      ) {
        continue;
      }
      const id = nonEmptyString(record.id) ?? name.slice(0, -".json".length);
      if (id) ids.push(id);
    }
    return ids;
  } catch {
    return [];
  }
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

function discoverSidecarFromRunDir(
  stateDir: string,
  kind: "speech" | "tts",
):
  | { baseUrl: string; model?: string; voice?: string; apiKey?: string }
  | undefined {
  const runDir = path.join(stateDir, kind, "run");
  if (!existsSync(runDir)) return undefined;
  try {
    const entries = readdirSync(runDir).filter((name) =>
      name.endsWith(".json"),
    );
    for (const entry of entries) {
      const data = readJsonObject(path.join(runDir, entry));
      if (!data) continue;
      const parsed = parseSidecarEndpointObject(stateDir, kind, data, false);
      if (parsed.endpoint) return parsed.endpoint;
    }
  } catch {
    return undefined;
  }
  return undefined;
}

function discoverSileroVadPath(lingerHomeDir: string): string | undefined {
  const platformKey = `${process.platform}-${process.arch}`;
  const bindingMap: Record<string, { pkg: string; file: string }> = {
    "darwin-arm64": {
      pkg: "@livekit/local-inference-darwin-arm64",
      file: "local-inference.darwin-arm64.node",
    },
    "darwin-x64": {
      pkg: "@livekit/local-inference-darwin-x64",
      file: "local-inference.darwin-x64.node",
    },
    "win32-x64": {
      pkg: "@livekit/local-inference-win32-x64-msvc",
      file: "local-inference.win32-x64-msvc.node",
    },
    "linux-x64": {
      pkg: "@livekit/local-inference-linux-x64-gnu",
      file: "local-inference.linux-x64-gnu.node",
    },
  };
  const binding = bindingMap[platformKey];
  if (!binding) return undefined;
  const subParts = binding.pkg.split("/");
  const candidates = [
    path.join(
      lingerHomeDir,
      "instances",
      "desktop",
      "data",
      "agent",
      "models",
      "node_modules",
      ...subParts,
      binding.file,
    ),
    path.join(
      lingerHomeDir,
      "models",
      "node_modules",
      ...subParts,
      binding.file,
    ),
  ];
  return candidates.find((p) => existsSync(p));
}

export function discoverLocalModelsInventory(options: {
  readonly lingerHomeDir: string;
  readonly localmodelsStateDir?: string;
  readonly selectedLocalModelId?: string;
}): DiscoveredLocalModelsInventory {
  const stateDir =
    options.localmodelsStateDir ??
    path.join(options.lingerHomeDir, "runtime", "localmodels", "state");

  const byok = discoverByok(stateDir);

  let activeSourceMode: ActiveModelSourceMode | undefined;
  let preferredRuntimeModel: string | undefined;
  const modelSource = readJsonObject(path.join(stateDir, "model-source.json"));
  if (
    modelSource &&
    (modelSource.schema === "localmodels.model-source/v1" ||
      typeof modelSource.mode === "string")
  ) {
    if (
      modelSource.mode === "local" ||
      modelSource.mode === "byok" ||
      modelSource.mode === "subscription"
    ) {
      activeSourceMode = modelSource.mode;
    }
    if (typeof modelSource.runtime_model === "string") {
      const shortModel = modelSource.runtime_model
        .trim()
        .split("/")
        .pop()
        ?.trim();
      if (shortModel) {
        preferredRuntimeModel = shortModel;
      }
    }
  }

  const rankedLocalModels: Array<{
    readonly rank: number;
    model: SkydiveHostProvisionVisionModel;
  }> = [];
  const seenLocalModelIndex = new Map<string, number>();
  let stt: { baseUrl: string; model?: string; apiKey?: string } | undefined;
  let tts:
    | { baseUrl: string; model?: string; voice?: string; apiKey?: string }
    | undefined;
  let speechExplicitlyStopped = false;
  let ttsExplicitlyStopped = false;

  const runtimeIndex = readJsonObject(
    path.join(stateDir, "runtime-index.json"),
  );
  const speechRuntime = readJsonObject(
    path.join(stateDir, "speech", "runtime.json"),
  );
  const ttsRuntime = readJsonObject(path.join(stateDir, "tts", "runtime.json"));

  if (runtimeIndex) {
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
      if (!servedModel) continue;
      if (isLoaded && !rawUrl) continue;
      const supportsVision =
        parseVisionFlag(entry.supports_vision) ??
        parseVisionFlag(entry.vision) ??
        parseVisionFlag(piSpec?.vision) ??
        false;
      if (!supportsVision) continue;
      const baseUrl = rawUrl ? normalizeLoopbackV1Url(rawUrl) : "";
      if (isLoaded && !baseUrl) continue;
      const dedupKey = entryId || servedModel;
      if (seenLocalModelIndex.has(dedupKey)) continue;
      const apiKeyFile = isLoaded
        ? (nonEmptyString(entry.api_key_file) ??
          nonEmptyString(piSpec?.api_key_file))
        : undefined;
      const apiKey = apiKeyFile
        ? readRegularUtf8(
            path.resolve(stateDir, apiKeyFile),
            MAX_KEY_BYTES,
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
      seenLocalModelIndex.set(dedupKey, rankedLocalModels.length);
      rankedLocalModels.push({ rank, model: candidate });
    }

    const sidecars = asRecord(runtimeIndex.sidecars);
    if (sidecars) {
      if (sidecars.speech === null) {
        speechExplicitlyStopped = !isRuntimeRecordAtLeastAsNew(
          speechRuntime,
          runtimeIndex,
        );
      } else if (
        isSidecarRecordStopped(speechRuntime) &&
        isRuntimeRecordAtLeastAsNew(speechRuntime, runtimeIndex)
      ) {
        speechExplicitlyStopped = true;
      } else {
        const speechObj = asRecord(sidecars.speech);
        if (speechObj) {
          const speechParsed = parseSidecarEndpointObject(
            stateDir,
            "speech",
            speechObj,
            false,
          );
          speechExplicitlyStopped = speechParsed.stopped;
          if (speechParsed.endpoint) {
            stt = {
              baseUrl: speechParsed.endpoint.baseUrl,
              ...(speechParsed.endpoint.model
                ? { model: speechParsed.endpoint.model }
                : {}),
              ...(speechParsed.endpoint.apiKey
                ? { apiKey: speechParsed.endpoint.apiKey }
                : {}),
            };
          }
        }
      }

      if (sidecars.tts === null) {
        ttsExplicitlyStopped = !isRuntimeRecordAtLeastAsNew(
          ttsRuntime,
          runtimeIndex,
        );
      } else if (
        isSidecarRecordStopped(ttsRuntime) &&
        isRuntimeRecordAtLeastAsNew(ttsRuntime, runtimeIndex)
      ) {
        ttsExplicitlyStopped = true;
      } else {
        const ttsObj = asRecord(sidecars.tts);
        if (ttsObj) {
          const ttsParsed = parseSidecarEndpointObject(
            stateDir,
            "tts",
            ttsObj,
            false,
          );
          ttsExplicitlyStopped = ttsParsed.stopped;
          tts = ttsParsed.endpoint;
        }
      }
    }
  }

  // Also scan `<state>/library/models/*.json` for downloaded local vision
  // models that are currently unloaded (`state: "idle"`), which
  // `runtime-index.json` omits `base_url` and `pi_spec` for.
  const libraryModelsDir = path.join(stateDir, "library", "models");
  if (existsSync(libraryModelsDir)) {
    try {
      const files = readdirSync(libraryModelsDir)
        .filter((name) => name.endsWith(".json"))
        .sort()
        .slice(0, MAX_LIBRARY_MODEL_FILES);
      for (const file of files) {
        const record = readJsonObject(path.join(libraryModelsDir, file));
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
        if (!servedModel) {
          continue;
        }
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
        const existingIdx = seenLocalModelIndex.get(dedupKey);
        if (existingIdx !== undefined) {
          const existing = rankedLocalModels[existingIdx];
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
        const deployDir = rawDeployDir
          ? rawDeployDir.startsWith("~/") || rawDeployDir.startsWith("~\\")
            ? path.join(os.homedir(), rawDeployDir.slice(2))
            : rawDeployDir
          : undefined;
        const apiKeyPath = piSpecApiKeyFile
          ? path.resolve(stateDir, piSpecApiKeyFile)
          : deployDir
            ? path.join(deployDir, "api-key")
            : undefined;
        const apiKey =
          isLoaded && apiKeyPath
            ? readRegularUtf8(apiKeyPath, MAX_KEY_BYTES)?.trim()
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
        seenLocalModelIndex.set(dedupKey, rankedLocalModels.length);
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
        rankedLocalModels.push({ rank, model: candidate });
      }
    } catch {
      // Best-effort scan of downloaded library records.
    }
  }

  rankedLocalModels.sort((a, b) => b.rank - a.rank);
  const localVisionModels = rankedLocalModels.map((entry) => entry.model);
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

  if (!stt && !speechExplicitlyStopped) {
    const fromRuntime = speechRuntime
      ? parseSidecarEndpointObject(stateDir, "speech", speechRuntime, true)
          .endpoint
      : undefined;
    const fallback =
      fromRuntime ?? discoverSidecarFromRunDir(stateDir, "speech");
    if (fallback) {
      stt = {
        baseUrl: fallback.baseUrl,
        ...(fallback.model ? { model: fallback.model } : {}),
        ...(fallback.apiKey ? { apiKey: fallback.apiKey } : {}),
      };
    }
  }
  if (!tts && !ttsExplicitlyStopped) {
    const fromRuntime = ttsRuntime
      ? parseSidecarEndpointObject(stateDir, "tts", ttsRuntime, true).endpoint
      : undefined;
    tts = fromRuntime ?? discoverSidecarFromRunDir(stateDir, "tts");
  }

  const speechConfig = readJsonObject(
    path.join(stateDir, "speech", "config.json"),
  );
  const runtimeSpeechModel =
    speechRuntime?.running === true
      ? nonEmptyString(speechRuntime.active_model)
      : undefined;
  const configuredSpeechModel = nonEmptyString(speechConfig?.model_id);
  const resolvedSttModel =
    stt?.model ?? runtimeSpeechModel ?? configuredSpeechModel;
  if (stt && !stt.model && resolvedSttModel) {
    stt = { ...stt, model: resolvedSttModel };
  }

  const installedSpeechModels = listInstalledSidecarModelIds(
    stateDir,
    "speech",
  );
  const effectiveSttModel = resolvedSttModel ?? installedSpeechModels[0];
  const speechInstalled = Boolean(
    stt || configuredSpeechModel || installedSpeechModels.length > 0,
  );

  const ttsConfig = readJsonObject(path.join(stateDir, "tts", "config.json"));
  const runtimeTtsModel =
    ttsRuntime?.running === true
      ? nonEmptyString(ttsRuntime.active_model)
      : undefined;
  const configuredTtsModel = nonEmptyString(ttsConfig?.model_id);
  const configuredTtsVoice =
    nonEmptyString(ttsRuntime?.default_voice) ??
    nonEmptyString(ttsRuntime?.voice) ??
    nonEmptyString(ttsConfig?.voice);
  const resolvedTtsModel = tts?.model ?? runtimeTtsModel ?? configuredTtsModel;
  const resolvedTtsVoice = tts?.voice ?? configuredTtsVoice;
  if (tts) {
    tts = {
      ...tts,
      ...(!tts.model && resolvedTtsModel ? { model: resolvedTtsModel } : {}),
      ...(!tts.voice && resolvedTtsVoice ? { voice: resolvedTtsVoice } : {}),
    };
  }
  const installedTtsModels = listInstalledSidecarModelIds(stateDir, "tts");
  const effectiveTtsModel = resolvedTtsModel ?? installedTtsModels[0];
  const ttsInstalled = Boolean(
    tts || configuredTtsModel || installedTtsModels.length > 0,
  );

  const configuredVoice: SkydiveConfiguredVoiceSummary = {
    ...(effectiveSttModel ? { sttModel: effectiveSttModel } : {}),
    sttRunning: Boolean(stt),
    sttInstalled: speechInstalled,
    ...(effectiveTtsModel ? { ttsModel: effectiveTtsModel } : {}),
    ...(resolvedTtsVoice ? { ttsVoice: resolvedTtsVoice } : {}),
    ttsRunning: Boolean(tts),
    ttsInstalled,
  };

  const sileroVadPath = discoverSileroVadPath(options.lingerHomeDir);

  return {
    ...(activeSourceMode ? { activeSourceMode } : {}),
    ...(byok ? { byok } : {}),
    ...(localVision ? { localVision } : {}),
    ...(runnableLocalVision ? { runnableLocalVision } : {}),
    localVisionModels,
    ...(stt ? { stt } : {}),
    ...(tts ? { tts } : {}),
    speechInstalled,
    configuredVoice,
    ...(sileroVadPath ? { sileroVadPath } : {}),
  };
}

export function resolveSkydiveProvision(options: {
  readonly lingerHomeDir: string;
  readonly localmodelsStateDir?: string;
  readonly storageDir: string;
  readonly modelSourcePreference: SkydiveModelSourcePreference;
  readonly selectedLocalModelId?: string;
  readonly speechEnabled: boolean;
  readonly mode: SkydiveMode;
  readonly launcherShortcut: string;
  readonly pointerSpeedMode?: SkydivePointerSpeedMode;
  readonly customInstructions?: string;
  readonly sendSystemAudio?: boolean;
}): ProvisionResolution {
  const inventory = discoverLocalModelsInventory({
    lingerHomeDir: options.lingerHomeDir,
    ...(options.localmodelsStateDir
      ? { localmodelsStateDir: options.localmodelsStateDir }
      : {}),
    ...(options.selectedLocalModelId
      ? { selectedLocalModelId: options.selectedLocalModelId }
      : {}),
  });

  const runnableLocal = inventory.runnableLocalVision;
  let visionModel: SkydiveHostProvisionVisionModel | undefined;
  if (options.modelSourcePreference === "byok") {
    visionModel = inventory.byok ?? runnableLocal;
  } else if (options.modelSourcePreference === "local-downloaded") {
    visionModel = runnableLocal ?? inventory.byok;
  } else if (inventory.activeSourceMode === "local") {
    visionModel = runnableLocal ?? inventory.byok;
  } else {
    visionModel = inventory.byok ?? runnableLocal;
  }

  const speechActive = options.speechEnabled && Boolean(inventory.stt);

  const payload: SkydiveHostProvisionPayload = {
    schemaVersion: 1,
    storageDir: options.storageDir,
    ...(visionModel
      ? {
          visionModel: {
            source: visionModel.source,
            provider: visionModel.provider,
            ...(visionModel.protocol ? { protocol: visionModel.protocol } : {}),
            baseUrl: visionModel.baseUrl,
            ...(visionModel.endpoint ? { endpoint: visionModel.endpoint } : {}),
            model: visionModel.model,
            ...(visionModel.apiKey ? { apiKey: visionModel.apiKey } : {}),
            supportsVision: true,
          },
        }
      : {}),
    speech: {
      enabled: speechActive,
      ...(inventory.sileroVadPath
        ? { sileroVadOnnxPath: inventory.sileroVadPath }
        : {}),
      ...(speechActive && inventory.stt ? { stt: inventory.stt } : {}),
      ...(speechActive && inventory.tts ? { tts: inventory.tts } : {}),
    },
    preferences: {
      mode: options.mode,
      launcherShortcut: options.launcherShortcut,
      ...(options.pointerSpeedMode
        ? { pointerSpeedMode: options.pointerSpeedMode }
        : {}),
      ...(options.customInstructions !== undefined
        ? { customInstructions: options.customInstructions }
        : {}),
      ...(options.sendSystemAudio !== undefined
        ? { sendSystemAudio: options.sendSystemAudio }
        : {}),
      // Keep hot frames resident during live active sessions (no 15s cold sleep).
      idleCaptureHibernateMs: 0,
    },
  };

  return {
    payload,
    inventory,
    modelStatus: visionModel ? "ready" : "MODEL_NOT_CONFIGURED",
  };
}
