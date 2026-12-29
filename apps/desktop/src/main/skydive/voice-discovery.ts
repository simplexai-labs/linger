import { existsSync, readdirSync } from "node:fs";
import path from "node:path";

import type { SkydiveConfiguredVoiceSummary } from "../../shared/api.js";
import {
  asRecord,
  MAX_KEY_BYTES,
  MAX_LIBRARY_MODEL_FILES,
  nonEmptyString,
  normalizeLoopbackV1Url,
  readContainedRegularUtf8,
  readJsonObject,
} from "./fs-helpers.js";

export interface DiscoveredSttEndpoint {
  readonly baseUrl: string;
  readonly model?: string;
  readonly apiKey?: string;
}

export interface DiscoveredTtsEndpoint {
  readonly baseUrl: string;
  readonly model?: string;
  readonly voice?: string;
  readonly apiKey?: string;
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
  if (apiKeyFile?.includes("\0")) return undefined;
  const candidate = apiKeyFile
    ? path.resolve(stateDir, apiKeyFile)
    : path.join(stateDir, kind, "api-key");
  const raw = readContainedRegularUtf8(candidate, MAX_KEY_BYTES, [
    stateDir,
  ])?.trim();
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
      const record = readJsonObject(path.join(modelsDir, name), [stateDir]);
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
      const data = readJsonObject(path.join(runDir, entry), [stateDir]);
      if (!data) continue;
      const parsed = parseSidecarEndpointObject(stateDir, kind, data, false);
      if (parsed.endpoint) return parsed.endpoint;
    }
  } catch {
    return undefined;
  }
  return undefined;
}

export function discoverSileroVadPath(
  lingerHomeDir: string,
): string | undefined {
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

export function discoverVoiceSidecars(options: {
  readonly stateDir: string;
  readonly lingerHomeDir: string;
  readonly runtimeIndex: Record<string, unknown> | undefined;
}): {
  readonly stt?: DiscoveredSttEndpoint;
  readonly tts?: DiscoveredTtsEndpoint;
  readonly speechInstalled: boolean;
  readonly configuredVoice: SkydiveConfiguredVoiceSummary;
  readonly sileroVadPath?: string;
} {
  const { stateDir, runtimeIndex } = options;
  const speechRuntime = readJsonObject(
    path.join(stateDir, "speech", "runtime.json"),
    [stateDir],
  );
  const ttsRuntime = readJsonObject(
    path.join(stateDir, "tts", "runtime.json"),
    [stateDir],
  );

  let stt: DiscoveredSttEndpoint | undefined;
  let tts: DiscoveredTtsEndpoint | undefined;
  let speechExplicitlyStopped = false;
  let ttsExplicitlyStopped = false;

  const sidecars = asRecord(runtimeIndex?.sidecars);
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

  if (!stt && !speechExplicitlyStopped) {
    const parsedRuntime = speechRuntime
      ? parseSidecarEndpointObject(stateDir, "speech", speechRuntime, true)
      : undefined;
    const fallback = parsedRuntime?.stopped
      ? undefined
      : (parsedRuntime?.endpoint ??
        discoverSidecarFromRunDir(stateDir, "speech"));
    if (fallback) {
      stt = {
        baseUrl: fallback.baseUrl,
        ...(fallback.model ? { model: fallback.model } : {}),
        ...(fallback.apiKey ? { apiKey: fallback.apiKey } : {}),
      };
    }
  }
  if (!tts && !ttsExplicitlyStopped) {
    const parsedRuntime = ttsRuntime
      ? parseSidecarEndpointObject(stateDir, "tts", ttsRuntime, true)
      : undefined;
    tts = parsedRuntime?.stopped
      ? undefined
      : (parsedRuntime?.endpoint ?? discoverSidecarFromRunDir(stateDir, "tts"));
  }

  const speechConfig = readJsonObject(
    path.join(stateDir, "speech", "config.json"),
    [stateDir],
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

  const ttsConfig = readJsonObject(path.join(stateDir, "tts", "config.json"), [
    stateDir,
  ]);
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
    ...(installedSpeechModels.length > 0
      ? { installedSttModels: installedSpeechModels }
      : {}),
    ...(effectiveTtsModel ? { ttsModel: effectiveTtsModel } : {}),
    ...(resolvedTtsVoice ? { ttsVoice: resolvedTtsVoice } : {}),
    ttsRunning: Boolean(tts),
    ttsInstalled,
    ...(installedTtsModels.length > 0
      ? { installedTtsModels: installedTtsModels }
      : {}),
  };

  const sileroVadPath = discoverSileroVadPath(options.lingerHomeDir);

  return {
    ...(stt ? { stt } : {}),
    ...(tts ? { tts } : {}),
    speechInstalled,
    configuredVoice,
    ...(sileroVadPath ? { sileroVadPath } : {}),
  };
}
