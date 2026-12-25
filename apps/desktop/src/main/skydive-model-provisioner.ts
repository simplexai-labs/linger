import { existsSync, lstatSync, readdirSync, readFileSync } from "node:fs";
import path from "node:path";

import type {
  SkydiveConfiguredModelSummary,
  SkydiveModelSourcePreference,
  SkydiveMode,
  SkydivePointerSpeedMode,
} from "../shared/api.js";

const MAX_STATE_BYTES = 512 * 1024;
const MAX_KEY_BYTES = 4 * 1024;

export type SkydiveByokWireProtocol =
  | "openai-chat"
  | "openai-responses"
  | "anthropic";
export type ActiveModelSourceMode = "local" | "byok" | "subscription";

export interface SkydiveHostProvisionVisionModel {
  readonly source: "byok" | "local-downloaded";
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

function discoverSidecarFromRunDir(
  stateDir: string,
  kind: "speech" | "tts",
): { baseUrl: string; model?: string; apiKey?: string } | undefined {
  const runDir = path.join(stateDir, kind, "run");
  if (!existsSync(runDir)) return undefined;
  try {
    const entries = readdirSync(runDir).filter((name) =>
      name.endsWith(".json"),
    );
    for (const entry of entries) {
      const data = readJsonObject(path.join(runDir, entry));
      if (!data) continue;
      const rawUrl =
        typeof data.base_url === "string"
          ? data.base_url
          : typeof data.url === "string"
            ? data.url
            : typeof data.port === "number"
              ? `http://127.0.0.1:${data.port}`
              : undefined;
      const baseUrl = rawUrl ? normalizeLoopbackV1Url(rawUrl) : undefined;
      if (!baseUrl) continue;
      const model =
        typeof data.model_id === "string" && data.model_id.trim()
          ? data.model_id.trim()
          : undefined;
      const apiKey = readSidecarApiKey(
        stateDir,
        kind,
        typeof data.api_key_file === "string" ? data.api_key_file : undefined,
      );
      return {
        baseUrl,
        ...(model ? { model } : {}),
        ...(apiKey ? { apiKey } : {}),
      };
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
    readonly model: SkydiveHostProvisionVisionModel;
  }> = [];
  let stt: { baseUrl: string; model?: string; apiKey?: string } | undefined;
  let tts:
    | { baseUrl: string; model?: string; voice?: string; apiKey?: string }
    | undefined;
  let speechExplicitlyStopped = false;
  let ttsExplicitlyStopped = false;

  const runtimeIndex = readJsonObject(
    path.join(stateDir, "runtime-index.json"),
  );
  if (runtimeIndex) {
    const rawModels = Array.isArray(runtimeIndex.models)
      ? runtimeIndex.models
      : runtimeIndex.models && typeof runtimeIndex.models === "object"
        ? Object.values(runtimeIndex.models as Record<string, unknown>)
        : [];
    for (const item of rawModels) {
      if (!item || typeof item !== "object" || Array.isArray(item)) continue;
      const entry = item as Record<string, unknown>;
      const rawUrl =
        typeof entry.base_url === "string" ? entry.base_url : undefined;
      const modelId = typeof entry.id === "string" ? entry.id.trim() : "";
      if (!rawUrl || !modelId) continue;
      const piSpec =
        entry.pi_spec && typeof entry.pi_spec === "object"
          ? (entry.pi_spec as Record<string, unknown>)
          : undefined;
      const supportsVision = Boolean(
        entry.supports_vision ?? entry.vision ?? piSpec?.vision,
      );
      if (!supportsVision) continue;
      const baseUrl = normalizeLoopbackV1Url(rawUrl);
      if (!baseUrl) continue;
      const apiKey =
        typeof entry.api_key_file === "string" && entry.api_key_file.trim()
          ? readRegularUtf8(
              path.resolve(stateDir, entry.api_key_file.trim()),
              MAX_KEY_BYTES,
            )?.trim()
          : undefined;
      const isLoaded = entry.state === "loaded";
      const candidate: SkydiveHostProvisionVisionModel = {
        source: "local-downloaded",
        provider: "openai-compatible",
        baseUrl,
        model: modelId,
        ...(apiKey ? { apiKey } : {}),
        supportsVision: true,
        loaded: isLoaded,
      };
      const entryShortId = modelId.split("/").pop() ?? modelId;
      const matchesPreferred = Boolean(
        preferredRuntimeModel &&
        (modelId === preferredRuntimeModel ||
          entryShortId === preferredRuntimeModel),
      );
      const rank =
        isLoaded && matchesPreferred
          ? 3
          : isLoaded
            ? 2
            : matchesPreferred
              ? 1
              : 0;
      rankedLocalModels.push({ rank, model: candidate });
    }

    const sidecars =
      runtimeIndex.sidecars && typeof runtimeIndex.sidecars === "object"
        ? (runtimeIndex.sidecars as Record<string, unknown>)
        : undefined;
    const parseSidecar = (
      kind: "speech" | "tts",
      raw: unknown,
    ): {
      stopped: boolean;
      endpoint?: { baseUrl: string; model?: string; apiKey?: string };
    } => {
      if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
        return { stopped: false };
      }
      const obj = raw as Record<string, unknown>;
      if (obj.state === "stopped" || obj.running === false) {
        return { stopped: true };
      }
      const rawUrl =
        typeof obj.base_url === "string"
          ? obj.base_url
          : typeof obj.url === "string"
            ? obj.url
            : undefined;
      const baseUrl = rawUrl ? normalizeLoopbackV1Url(rawUrl) : undefined;
      if (!baseUrl) return { stopped: false };
      const model =
        typeof obj.model_id === "string" && obj.model_id.trim()
          ? obj.model_id.trim()
          : typeof obj.model === "string" && obj.model.trim()
            ? obj.model.trim()
            : undefined;
      const apiKey = readSidecarApiKey(
        stateDir,
        kind,
        typeof obj.api_key_file === "string" ? obj.api_key_file : undefined,
      );
      return {
        stopped: false,
        endpoint: {
          baseUrl,
          ...(model ? { model } : {}),
          ...(apiKey ? { apiKey } : {}),
        },
      };
    };

    const speechParsed = parseSidecar("speech", sidecars?.speech);
    speechExplicitlyStopped = speechParsed.stopped;
    stt = speechParsed.endpoint;

    const ttsParsed = parseSidecar("tts", sidecars?.tts);
    ttsExplicitlyStopped = ttsParsed.stopped;
    tts = ttsParsed.endpoint;
  }

  rankedLocalModels.sort((a, b) => b.rank - a.rank);
  const localVisionModels = rankedLocalModels.map((entry) => entry.model);
  const selectedId = options.selectedLocalModelId?.trim();
  const localVision =
    (selectedId
      ? localVisionModels.find((entry) => entry.model === selectedId)
      : undefined) ?? localVisionModels[0];

  if (!stt && !speechExplicitlyStopped) {
    stt = discoverSidecarFromRunDir(stateDir, "speech");
  }
  if (!tts && !ttsExplicitlyStopped) {
    tts = discoverSidecarFromRunDir(stateDir, "tts");
  }

  const speechConfig = readJsonObject(
    path.join(stateDir, "speech", "config.json"),
  );
  const configuredSpeechModel =
    typeof speechConfig?.model_id === "string" && speechConfig.model_id.trim()
      ? speechConfig.model_id.trim()
      : undefined;
  if (stt && !stt.model && configuredSpeechModel) {
    stt = { ...stt, model: configuredSpeechModel };
  }

  const speechModelsDir = path.join(stateDir, "speech", "models");
  let speechInstalled = Boolean(stt || configuredSpeechModel);
  if (!speechInstalled && existsSync(speechModelsDir)) {
    try {
      speechInstalled = readdirSync(speechModelsDir).some((name) =>
        name.endsWith(".json"),
      );
    } catch {
      speechInstalled = false;
    }
  }

  const sileroVadPath = discoverSileroVadPath(options.lingerHomeDir);

  return {
    ...(activeSourceMode ? { activeSourceMode } : {}),
    ...(byok ? { byok } : {}),
    ...(localVision ? { localVision } : {}),
    localVisionModels,
    ...(stt ? { stt } : {}),
    ...(tts ? { tts } : {}),
    speechInstalled,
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

  let visionModel: SkydiveHostProvisionVisionModel | undefined;
  if (options.modelSourcePreference === "byok") {
    visionModel = inventory.byok ?? inventory.localVision;
  } else if (options.modelSourcePreference === "local-downloaded") {
    visionModel = inventory.localVision ?? inventory.byok;
  } else if (inventory.activeSourceMode === "local") {
    visionModel = inventory.localVision ?? inventory.byok;
  } else {
    visionModel = inventory.byok ?? inventory.localVision;
  }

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
      enabled: options.speechEnabled,
      ...(inventory.sileroVadPath
        ? { sileroVadOnnxPath: inventory.sileroVadPath }
        : {}),
      ...(options.speechEnabled && inventory.stt ? { stt: inventory.stt } : {}),
      ...(options.speechEnabled && inventory.tts ? { tts: inventory.tts } : {}),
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
