const LEGACY_LOCAL_PI_PREFIX = "localmodels-library/";
const LOCAL_PI_PROVIDER_PREFIX = "localmodels-lib-";
const LEGACY_LOCAL_AGENT_PI_MODEL = "localmodels/localmodels-agent";
const LEGACY_BYOK_PI_MODEL = "localmodels/localmodels-byok";
const BYOK_PI_PROVIDER_PREFIX = "localmodels-byok/";
const LEGACY_BYOK_PI_PROVIDER = "localmodels-byok";

/** Minimal Runtime model entry accepted by `findRuntimeModelMatch`. */
export interface LocalPiRuntimeModelCandidate {
  readonly id: string;
  readonly isDefault?: boolean | undefined;
  readonly is_default?: boolean | undefined;
  readonly aliases?: readonly string[] | undefined;
}

/** Minimal local-models snapshot row carrying physical, slot, and legacy Pi selectors. */
export interface LocalPiAliasRow {
  readonly slot_id?: string | undefined;
  readonly pi_model?: string | undefined;
  readonly slot_pi_model?: string | undefined;
  readonly legacy_pi_models?: readonly string[] | undefined;
}

/**
 * Indexes normalized Pi selector aliases (physical `pi_model`, canonical
 * `slot_pi_model`, and `legacy_pi_models`) across local model rows, grouping
 * rows that share a `slot_id` so every selector for a slot maps to all its
 * known selectors.
 */
export function indexLocalPiModelAliases(
  rows: readonly LocalPiAliasRow[] | undefined,
): Map<string, readonly string[]> {
  const bySelector = new Map<string, Set<string>>();
  if (!rows || rows.length === 0) return new Map();

  const slotGroups = new Map<string, Set<string>>();
  const addNormalized = (set: Set<string>, raw: string | undefined) => {
    const normalized = normalizeLocalPiModel(raw);
    if (normalized) {
      set.add(normalized);
    }
  };

  for (const row of rows) {
    const group = row.slot_id
      ? (slotGroups.get(row.slot_id) ?? new Set<string>())
      : new Set<string>();
    if (row.slot_id && !slotGroups.has(row.slot_id)) {
      slotGroups.set(row.slot_id, group);
    }
    addNormalized(group, row.pi_model);
    addNormalized(group, row.slot_pi_model);
    for (const legacy of row.legacy_pi_models ?? []) {
      addNormalized(group, legacy);
    }
    for (const selector of group) {
      bySelector.set(selector, group);
    }
  }

  const result = new Map<string, readonly string[]>();
  for (const [selector, group] of bySelector) {
    const aliases: string[] = [];
    for (const candidate of group) {
      if (candidate !== selector) {
        aliases.push(candidate);
      }
    }
    if (aliases.length > 0) {
      result.set(selector, aliases);
    }
  }
  return result;
}

/**
 * Enriches Pi runtime model options with normalized physical/legacy aliases
 * derived from the computer's local models snapshot so persisted physical Pi
 * selectors match canonical `slot_pi_model` entries.
 */
export function attachLocalPiModelAliases<
  T extends LocalPiRuntimeModelCandidate,
>(
  models: readonly T[],
  rows: readonly LocalPiAliasRow[] | undefined,
): readonly T[] {
  if (models.length === 0 || !rows || rows.length === 0) return models;
  const aliasIndex = indexLocalPiModelAliases(rows);
  if (aliasIndex.size === 0) return models;
  let changed = false;
  const enriched = models.map((model) => {
    const normalizedId = normalizeLocalPiModel(model.id);
    const indexed = normalizedId ? aliasIndex.get(normalizedId) : undefined;
    if (!indexed || indexed.length === 0) return model;
    const seen = new Set<string>();
    const combined: string[] = [];
    for (const raw of [...(model.aliases ?? []), ...indexed]) {
      const normalized = normalizeLocalPiModel(raw);
      if (normalized && normalized !== normalizedId && !seen.has(normalized)) {
        seen.add(normalized);
        combined.push(normalized);
      }
    }
    if (combined.length === 0) return model;
    changed = true;
    return { ...model, aliases: combined };
  });
  return changed ? enriched : models;
}

/**
 * Strips the pre-direct-Pi `localmodels-library/` prefix from local library
 * model selectors so legacy Pi Agents match `localmodels-lib-<slug>/<served>`.
 */
export function normalizeLocalPiModel(modelId: string): string;
export function normalizeLocalPiModel(
  modelId: string | null | undefined,
): string | undefined;
export function normalizeLocalPiModel(
  modelId: string | null | undefined,
): string | undefined {
  if (typeof modelId !== "string") return undefined;
  const trimmed = modelId.trim();
  if (
    trimmed.startsWith(LEGACY_LOCAL_PI_PREFIX) &&
    trimmed
      .slice(LEGACY_LOCAL_PI_PREFIX.length)
      .startsWith(LOCAL_PI_PROVIDER_PREFIX)
  ) {
    return trimmed.slice(LEGACY_LOCAL_PI_PREFIX.length);
  }
  return trimmed;
}

/** Reports whether two selectors name the same non-empty local Pi model. */
export function sameLocalPiModel(
  a: string | null | undefined,
  b: string | null | undefined,
): boolean {
  const na = normalizeLocalPiModel(a);
  const nb = normalizeLocalPiModel(b);
  return Boolean(na && nb && na === nb);
}

/**
 * Identifies whether a Pi model selector explicitly targets a managed local
 * library model or a BYOK model (including pre-direct-Pi sentinels).
 */
export function managedPiModelSource(
  modelId: string | null | undefined,
): "local" | "byok" | undefined {
  const normalized = normalizeLocalPiModel(modelId);
  if (!normalized) return undefined;
  if (
    normalized === LEGACY_LOCAL_AGENT_PI_MODEL ||
    normalized.startsWith(LOCAL_PI_PROVIDER_PREFIX)
  ) {
    return "local";
  }
  if (
    normalized === LEGACY_BYOK_PI_MODEL ||
    normalized === LEGACY_BYOK_PI_PROVIDER ||
    normalized.startsWith(BYOK_PI_PROVIDER_PREFIX)
  ) {
    return "byok";
  }
  return undefined;
}

/**
 * Reports whether `modelId` identifies a Daemon-managed local or BYOK Pi model
 * (`localmodels/<id>`, `localmodels-library/<id>`, `localmodels-llm/<id>`,
 * `localmodels-lib-<slug>/<id>`, `localmodels-byok`, `localmodels-byok/<id>`,
 * `localmodels-byok-<slug>/<id>`). Kept aligned with `IsManagedLocalPiModel` in
 * `apps/computer/local-daemon/internal/provider/native/pi_skills.go`.
 */
export function isManagedLocalOrByokPiModel(
  modelId: string | null | undefined,
): boolean {
  const trimmed = typeof modelId === "string" ? modelId.trim() : "";
  if (!trimmed) return false;
  if (trimmed === LEGACY_BYOK_PI_PROVIDER) return true;
  const slash = trimmed.indexOf("/");
  if (slash <= 0 || slash === trimmed.length - 1) return false;
  const provider = trimmed.slice(0, slash).trim();
  const rest = trimmed.slice(slash + 1).trim();
  if (!provider || !rest) return false;
  return (
    provider === "localmodels" ||
    provider === "localmodels-library" ||
    provider === "localmodels-llm" ||
    provider.startsWith(LOCAL_PI_PROVIDER_PREFIX) ||
    provider === LEGACY_BYOK_PI_PROVIDER ||
    provider.startsWith("localmodels-byok-")
  );
}

function pickPreferred<T extends LocalPiRuntimeModelCandidate>(
  models: readonly T[],
): T | undefined {
  return (
    models.find(
      ({ isDefault, is_default }) => isDefault === true || is_default === true,
    ) ?? models[0]
  );
}

/**
 * Resolves a configured model selector against a Runtime's discovered models,
 * handling `<runtimeType>-default` and pre-direct-Pi local/BYOK Pi selectors
 * (`localmodels-library/localmodels-lib-*`, `localmodels/localmodels-agent`,
 * `localmodels/localmodels-byok`, `localmodels-byok`).
 */
export function findRuntimeModelMatch<T extends LocalPiRuntimeModelCandidate>(
  models: readonly T[] | undefined,
  runtimeType: string,
  modelId: string,
): T | undefined {
  if (!models || models.length === 0) return undefined;
  const exact = models.find(({ id }) => id === modelId);
  if (exact) return exact;
  if (modelId === `${runtimeType}-default`) {
    return pickPreferred(models);
  }
  if (runtimeType !== "pi") {
    return undefined;
  }
  const normalized = normalizeLocalPiModel(modelId);
  if (!normalized) return undefined;
  const byNormalized = models.find(
    ({ id }) => normalizeLocalPiModel(id) === normalized,
  );
  if (byNormalized) return byNormalized;
  const byAlias = models.find(({ aliases }) =>
    aliases?.some((alias) => {
      const normalizedAlias = normalizeLocalPiModel(alias);
      return Boolean(normalizedAlias && normalizedAlias === normalized);
    }),
  );
  if (byAlias) return byAlias;
  if (normalized === LEGACY_LOCAL_AGENT_PI_MODEL) {
    const localModels = models.filter(({ id }) =>
      normalizeLocalPiModel(id).startsWith(LOCAL_PI_PROVIDER_PREFIX),
    );
    return pickPreferred(localModels);
  }
  if (
    normalized === LEGACY_BYOK_PI_MODEL ||
    normalized === LEGACY_BYOK_PI_PROVIDER
  ) {
    const byokModels = models.filter(({ id }) =>
      id.startsWith(BYOK_PI_PROVIDER_PREFIX),
    );
    return pickPreferred(byokModels);
  }
  return undefined;
}
