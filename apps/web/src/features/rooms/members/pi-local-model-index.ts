import {
  managedPiModelSource,
  normalizeLocalPiModel,
} from "@linger/service-kit/local-pi-model";

import type { LocalModelsView } from "@/features/local-models/local-models-queries";
import {
  downloadStopped,
  modelStatus,
  type ModelEntry,
  type ModelStatus,
} from "@/features/local-models/local-model-status";

const LEGACY_LOCAL_LIBRARY_PI_PREFIX = "localmodels-library/";

/**
 * Whether `modelId` identifies a Computer-managed local library model on Pi
 * (rather than a cloud provider model or a BYOK route).
 */
export function isLocalLibraryPiModelId(modelId: string | undefined): boolean {
  if (!modelId) return false;
  const trimmed = modelId.trim();
  return (
    managedPiModelSource(trimmed) === "local" ||
    trimmed.startsWith(LEGACY_LOCAL_LIBRARY_PI_PREFIX)
  );
}

const piLocalModelReadinessOrder: Partial<Record<ModelStatus, number>> = {
  failed: 3,
  idle: 2,
  loaded: 0,
  loading: 1,
};

/** Readiness rank for ordering Pi model options: loaded -> loading -> idle -> failed. */
export function localModelReadinessRank(
  status: ModelStatus | undefined,
): number {
  if (!status) return 0;
  return piLocalModelReadinessOrder[status] ?? 4;
}

/**
 * Indexes installed local models by their normalized `pi_model` catalog ID,
 * skipping absent, in-progress, and stopped partial downloads and preferring
 * the readiest row if a snapshot ever names the same `pi_model` twice.
 */
export function indexLocalModelsByPiModel(
  view: LocalModelsView | undefined,
): Map<string, ModelEntry> {
  const index = new Map<string, ModelEntry>();
  if (!view?.available) return index;
  for (const item of view.models) {
    const key = normalizeLocalPiModel(item.model.pi_model);
    if (!key || downloadStopped(item.model)) continue;
    const status = modelStatus(item.model);
    if (
      status === "available" ||
      status === "downloading" ||
      status === "unavailable"
    ) {
      continue;
    }
    const entry: ModelEntry = { ...item, status };
    const previous = index.get(key);
    if (
      !previous ||
      localModelReadinessRank(entry.status) <
        localModelReadinessRank(previous.status)
    ) {
      index.set(key, entry);
    }
  }
  return index;
}

/**
 * Looks up a local model entry from `indexLocalModelsByPiModel` across both
 * direct-Pi (`localmodels-lib-*`) and legacy (`localmodels-library/...`) IDs.
 */
export function findLocalModelByPiModel(
  byPiModel: ReadonlyMap<string, ModelEntry>,
  modelId: string | null | undefined,
): ModelEntry | undefined {
  const key = normalizeLocalPiModel(modelId);
  return key ? byPiModel.get(key) : undefined;
}

/** Stable sort putting ready/loaded Pi models ahead of loading, standby, and failed ones. */
export function sortPiModelOptions<T extends { id: string }>(
  models: readonly T[],
  byPiModel: ReadonlyMap<string, ModelEntry>,
): T[] {
  if (models.length <= 1 || byPiModel.size === 0) {
    return [...models];
  }
  return [...models].sort((left, right) => {
    const leftRank = localModelReadinessRank(
      findLocalModelByPiModel(byPiModel, left.id)?.status,
    );
    const rightRank = localModelReadinessRank(
      findLocalModelByPiModel(byPiModel, right.id)?.status,
    );
    return leftRank - rightRank;
  });
}
