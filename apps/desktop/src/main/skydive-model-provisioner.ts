import path from "node:path";

import type {
  SkydiveConfiguredModelSummary,
  SkydiveConfiguredVoiceSummary,
  SkydiveModelSourcePreference,
  SkydiveMode,
  SkydivePointerSpeedMode,
} from "../shared/api.js";
import { readJsonObject } from "./skydive/fs-helpers.js";
import type { PersistedSkydiveByokOverride } from "./skydive/prefs.js";
import {
  discoverVisionModels,
  sameHttpOrigin,
} from "./skydive/vision-discovery.js";
import {
  discoverVoiceSidecars,
  type DiscoveredSttEndpoint,
  type DiscoveredTtsEndpoint,
} from "./skydive/voice-discovery.js";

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
  readonly isOverride?: boolean;
}

export interface SkydiveHostProvisionSpeech {
  readonly enabled: boolean;
  readonly sileroVadOnnxPath?: string;
  readonly stt?: DiscoveredSttEndpoint;
  readonly tts?: DiscoveredTtsEndpoint;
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
    readonly spokenRepliesEnabled?: boolean;
    readonly idleCaptureHibernateMs: number;
  };
}

export interface DiscoveredLocalModelsInventory {
  readonly activeSourceMode?: ActiveModelSourceMode;
  readonly byok?: SkydiveHostProvisionVisionModel;
  readonly modelsByokConfigured?: boolean;
  readonly localVision?: SkydiveHostProvisionVisionModel;
  readonly runnableLocalVision?: SkydiveHostProvisionVisionModel;
  readonly localVisionModels: readonly SkydiveHostProvisionVisionModel[];
  readonly stt?: DiscoveredSttEndpoint;
  readonly tts?: DiscoveredTtsEndpoint;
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
    ...(model.endpoint ? { endpoint: model.endpoint } : {}),
    model: model.model,
    ...(model.loaded !== undefined ? { loaded: model.loaded } : {}),
    ...(model.source === "byok" ? { apiKeySaved: Boolean(model.apiKey) } : {}),
    ...(model.isOverride !== undefined ? { isOverride: model.isOverride } : {}),
  };
}

export function discoverLocalModelsInventory(options: {
  readonly lingerHomeDir: string;
  readonly localmodelsStateDir?: string;
  readonly localmodelsBaseDir?: string;
  readonly selectedLocalModelId?: string;
}): DiscoveredLocalModelsInventory {
  const stateDir =
    options.localmodelsStateDir ??
    path.join(options.lingerHomeDir, "runtime", "localmodels", "state");
  const runtimeIndex = readJsonObject(
    path.join(stateDir, "runtime-index.json"),
    [stateDir],
  );

  const vision = discoverVisionModels({
    stateDir,
    lingerHomeDir: options.lingerHomeDir,
    ...(options.localmodelsBaseDir
      ? { localmodelsBaseDir: options.localmodelsBaseDir }
      : {}),
    runtimeIndex,
    ...(options.selectedLocalModelId
      ? { selectedLocalModelId: options.selectedLocalModelId }
      : {}),
  });
  const voice = discoverVoiceSidecars({
    stateDir,
    lingerHomeDir: options.lingerHomeDir,
    runtimeIndex,
  });

  return {
    ...vision,
    ...voice,
  };
}

export function resolveSkydiveProvision(options: {
  readonly lingerHomeDir: string;
  readonly localmodelsStateDir?: string;
  readonly localmodelsBaseDir?: string;
  readonly storageDir: string;
  readonly modelSourcePreference: SkydiveModelSourcePreference;
  readonly selectedLocalModelId?: string;
  readonly byokOverride?: PersistedSkydiveByokOverride;
  readonly speechEnabled: boolean;
  readonly spokenRepliesEnabled?: boolean;
  readonly mode: SkydiveMode;
  readonly launcherShortcut: string;
  readonly pointerSpeedMode?: SkydivePointerSpeedMode;
  readonly customInstructions?: string;
  readonly sendSystemAudio?: boolean;
}): ProvisionResolution {
  const discovered = discoverLocalModelsInventory({
    lingerHomeDir: options.lingerHomeDir,
    ...(options.localmodelsStateDir
      ? { localmodelsStateDir: options.localmodelsStateDir }
      : {}),
    ...(options.localmodelsBaseDir
      ? { localmodelsBaseDir: options.localmodelsBaseDir }
      : {}),
    ...(options.selectedLocalModelId
      ? { selectedLocalModelId: options.selectedLocalModelId }
      : {}),
  });

  const modelsByok = discovered.byok;
  let effectiveByok: SkydiveHostProvisionVisionModel | undefined;
  if (options.byokOverride) {
    const resolvedKey =
      options.byokOverride.apiKey ??
      (options.byokOverride.reuseInheritedKey &&
      sameHttpOrigin(options.byokOverride.baseUrl, modelsByok?.baseUrl)
        ? modelsByok?.apiKey
        : undefined);
    effectiveByok = {
      source: "byok",
      provider: options.byokOverride.provider,
      protocol: options.byokOverride.protocol,
      baseUrl: options.byokOverride.baseUrl,
      endpoint: options.byokOverride.endpoint,
      model: options.byokOverride.model,
      ...(resolvedKey ? { apiKey: resolvedKey } : {}),
      supportsVision: true,
      isOverride: true,
    };
  } else if (modelsByok) {
    effectiveByok = { ...modelsByok, isOverride: false };
  }

  const inventory: DiscoveredLocalModelsInventory = {
    ...discovered,
    ...(effectiveByok ? { byok: effectiveByok } : {}),
    modelsByokConfigured: Boolean(modelsByok),
  };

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
  const ttsActive =
    options.spokenRepliesEnabled !== false && Boolean(inventory.tts);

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
      ...(ttsActive && inventory.tts ? { tts: inventory.tts } : {}),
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
      spokenRepliesEnabled: ttsActive,
      // Keep hot frames warm briefly between consecutive turns, then hibernate
      // native capture and AX observation when idle.
      idleCaptureHibernateMs: 15_000,
    },
  };

  return {
    payload,
    inventory,
    modelStatus: visionModel ? "ready" : "MODEL_NOT_CONFIGURED",
  };
}
