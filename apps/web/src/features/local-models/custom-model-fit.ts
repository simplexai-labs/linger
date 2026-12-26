import { TeamHubError } from "@/features/teamhub/teamhub-error";

import type {
  CustomModelFormat,
  CustomModelHub,
  CustomModelProbeHost,
  CustomModelProbeResponse,
  CustomModelQuantVariant,
  CustomModelSearchResultItem,
} from "./custom-models-queries";
import type { LocalModelsView } from "./local-models-queries";

const GIB = 1024 ** 3;
const DISK_HEADROOM_MULTIPLIER = 1.1;
const MEMORY_MULTIPLIER = 1.2;
const MEMORY_OVERHEAD_BYTES = Math.round(0.8 * GIB);
const TIGHT_MEMORY_RATIO = 0.78;

export interface ParsedAddModelInput {
  readonly fileName?: string;
  readonly fromUrl?: boolean;
  readonly hub?: CustomModelHub;
  readonly mode: "empty" | "repo" | "search";
  readonly query: string;
  readonly repoId?: string;
  readonly revision?: string;
}

/**
 * Parses the single Add model input into either a direct repository target
 * (Hugging Face URL, ModelScope URL, or `owner/repo`) or a search query.
 */
export function parseAddModelInput(rawInput: string): ParsedAddModelInput {
  const trimmed = rawInput.trim();
  if (!trimmed) {
    return { mode: "empty", query: "" };
  }

  const hfMatch = trimmed.match(
    /^(?:https?:\/\/)?(?:www\.)?(?:huggingface\.co|hf\.co)\/([^/\s]+\/[^/\s?#]+)(?:\/(?:blob|resolve)\/([^/\s]+)\/([^?\s#]+))?/i,
  );
  if (hfMatch?.[1]) {
    return {
      fileName: hfMatch[3],
      fromUrl: true,
      hub: "huggingface",
      mode: "repo",
      query: trimmed,
      repoId: hfMatch[1].replace(/\.git$/i, ""),
      revision: hfMatch[2],
    };
  }

  const msMatch = trimmed.match(
    /^(?:https?:\/\/)?(?:www\.)?modelscope\.cn\/models\/([^/\s]+\/[^/\s?#]+)(?:\/(?:file\/view|resolve)\/([^/\s]+)\/([^?\s#]+))?/i,
  );
  if (msMatch?.[1]) {
    return {
      fileName: msMatch[3],
      fromUrl: true,
      hub: "modelscope",
      mode: "repo",
      query: trimmed,
      repoId: msMatch[1].replace(/\.git$/i, ""),
      revision: msMatch[2],
    };
  }

  const shorthandMatch = trimmed.match(/^([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+)$/);
  if (shorthandMatch?.[1]) {
    return {
      fromUrl: false,
      mode: "repo",
      query: trimmed,
      repoId: shorthandMatch[1].replace(/\.git$/i, ""),
    };
  }

  return { mode: "search", query: trimmed };
}

export interface HostMemoryTier {
  readonly rangeLabel: string;
  /** Optional upper parameter bound for sweet-spot badge; undefined on 40+ GB hosts. */
  readonly sweetMaxBillions?: number;
  readonly sweetMinBillions: number;
  readonly tooSmallBelowBillions: number;
}

export interface HostMemoryProfile {
  readonly diskFreeBytes: number;
  readonly engineDownloadBytes: number;
  readonly maxUsableMemoryBytes: number;
  readonly memoryGb: number;
  readonly softMemoryBudgetBytes: number;
  readonly supportedFormats: readonly CustomModelFormat[];
  readonly tier: HostMemoryTier | null;
}

function hostPoolTotalBytes(view: LocalModelsView): number {
  const gpus = view.pools.filter((pool) => pool.kind === "gpu");
  const pools = gpus.length ? gpus : view.pools;
  return pools.reduce((max, pool) => Math.max(max, pool.total_bytes), 0);
}

/** Maps usable host memory in GiB to a human-friendly sweet-spot parameter band. */
export function memoryTierForGigabytes(
  memoryGb: number,
): HostMemoryTier | null {
  if (!Number.isFinite(memoryGb) || memoryGb <= 0) return null;
  if (memoryGb < 10) {
    return {
      rangeLabel: "3B–9B",
      sweetMaxBillions: 9,
      sweetMinBillions: 3,
      tooSmallBelowBillions: 1,
    };
  }
  if (memoryGb < 20) {
    return {
      rangeLabel: "4B–14B",
      sweetMaxBillions: 14,
      sweetMinBillions: 4,
      tooSmallBelowBillions: 3,
    };
  }
  if (memoryGb < 40) {
    return {
      rangeLabel: "14B–32B",
      sweetMaxBillions: 32,
      sweetMinBillions: 14,
      tooSmallBelowBillions: 4,
    };
  }
  return {
    rangeLabel: "27B–70B+",
    sweetMinBillions: 27,
    tooSmallBelowBillions: 7,
  };
}

/** Derives usable host memory, disk headroom, and sweet-spot tier from snapshot/probe data. */
export function deriveHostMemoryProfile(
  view: LocalModelsView,
  probeHost?: CustomModelProbeHost,
): HostMemoryProfile {
  const host = view.computer.host;
  const fallbackPoolBytes = view.available ? hostPoolTotalBytes(view) : 0;
  const maxUsableMemoryBytes =
    probeHost?.pool_hard_ceiling_bytes ??
    probeHost?.pool_total_bytes ??
    fallbackPoolBytes ??
    0;
  const softMemoryBudgetBytes =
    probeHost?.pool_soft_budget_bytes ??
    Math.round(maxUsableMemoryBytes * TIGHT_MEMORY_RATIO);
  const diskFreeBytes =
    probeHost?.disk_free_bytes ?? host?.disk_free_bytes ?? 0;
  const supportedFormats: readonly CustomModelFormat[] = probeHost
    ?.supported_formats?.length
    ? probeHost.supported_formats
    : host?.supported_formats?.length
      ? host.supported_formats
      : ["gguf"];
  const memoryGb =
    maxUsableMemoryBytes > 0 ? Math.round(maxUsableMemoryBytes / GIB) : 0;

  return {
    diskFreeBytes,
    engineDownloadBytes: probeHost?.engine_download_bytes ?? 0,
    maxUsableMemoryBytes,
    memoryGb,
    softMemoryBudgetBytes,
    supportedFormats,
    tier: memoryTierForGigabytes(memoryGb),
  };
}

export interface ParsedParamSize {
  readonly activeBillions?: number;
  readonly isMoe: boolean;
  readonly totalBillions: number;
}

/** Parses model parameter count (including MoE `30B-A3B` / `8x7B` and `135M`) from metadata or text. */
export function parseModelParamSize(
  text: string,
  structuredBillions?: number,
): ParsedParamSize | null {
  const moeMatch = text.match(
    /(?:^|[^0-9A-Za-z])(\d+(?:\.\d+)?)\s*[bB]\s*[-_ ]?\s*[aA](\d+(?:\.\d+)?)\s*[bB](?:$|[^0-9A-Za-z])/,
  );
  if (moeMatch?.[1] && moeMatch[2]) {
    const total = Number.parseFloat(moeMatch[1]);
    const active = Number.parseFloat(moeMatch[2]);
    if (Number.isFinite(total) && total > 0) {
      return {
        activeBillions:
          Number.isFinite(active) && active > 0 ? active : undefined,
        isMoe: true,
        totalBillions: total,
      };
    }
  }

  const expertMatch = text.match(
    /(?:^|[^0-9A-Za-z])(\d+)\s*[xX]\s*(\d+(?:\.\d+)?)\s*[bB](?:$|[^0-9A-Za-z])/,
  );
  if (expertMatch?.[1] && expertMatch[2]) {
    const count = Number.parseInt(expertMatch[1], 10);
    const perExpert = Number.parseFloat(expertMatch[2]);
    if (count > 1 && Number.isFinite(perExpert) && perExpert > 0) {
      return {
        activeBillions: perExpert * 2,
        isMoe: true,
        totalBillions: count * perExpert,
      };
    }
  }

  if (
    structuredBillions !== undefined &&
    Number.isFinite(structuredBillions) &&
    structuredBillions > 0
  ) {
    return { isMoe: false, totalBillions: structuredBillions };
  }

  // Active-per-expert MoE tags such as `17B-16E` or `17B-128E` report active
  // parameters rather than total weight footprint; leave size unknown so the
  // zero-download Computer probe measures exact GGUF bytes instead of guessing.
  const activeExpertsMatch = text.match(
    /(?:^|[^0-9A-Za-z])(\d+(?:\.\d+)?)\s*[bB]\s*[-_ ]\s*(\d+)\s*[eE](?:$|[^0-9A-Za-z])/,
  );
  if (activeExpertsMatch?.[2]) {
    const experts = Number.parseInt(activeExpertsMatch[2], 10);
    if (experts >= 2) return null;
  }

  const billionsMatch = text.match(
    /(?:^|[^0-9A-Za-z])(\d+(?:\.\d+)?)\s*[bB](?:$|[^0-9A-Za-z])/,
  );
  if (billionsMatch?.[1]) {
    const value = Number.parseFloat(billionsMatch[1]);
    if (Number.isFinite(value) && value > 0 && value <= 2000) {
      return { isMoe: false, totalBillions: value };
    }
  }

  const millionsMatch = text.match(
    /(?:^|[^0-9A-Za-z])(\d+(?:\.\d+)?)\s*[mM](?:$|[^0-9A-Za-z])/,
  );
  if (millionsMatch?.[1]) {
    const value = Number.parseFloat(millionsMatch[1]);
    if (Number.isFinite(value) && value >= 10 && value <= 999) {
      return { isMoe: false, totalBillions: value / 1000 };
    }
  }

  return null;
}

/** Rough Q4_K_M file footprint estimate from parameter count for search-list sorting and display. */
export function estimateQ4DownloadBytes(totalBillions: number): number {
  if (!Number.isFinite(totalBillions) || totalBillions <= 0) return 0;
  return Math.max(
    Math.round(0.1 * GIB),
    Math.round(totalBillions * 0.62 * GIB),
  );
}

export function variantDiskRequiredBytes(
  variant: CustomModelQuantVariant,
  host: HostMemoryProfile,
): number {
  const weights =
    variant.disk_required_bytes > 0
      ? variant.disk_required_bytes
      : Math.ceil(
          Math.max(0, variant.total_download_bytes) * DISK_HEADROOM_MULTIPLIER,
        );
  return weights + host.engineDownloadBytes;
}

export function variantEstimatedMemoryBytes(
  variant: CustomModelQuantVariant,
): number {
  if (variant.estimated_memory_bytes > 0) return variant.estimated_memory_bytes;
  return Math.round(
    Math.max(0, variant.weights_bytes + variant.mmproj_bytes) *
      MEMORY_MULTIPLIER +
      MEMORY_OVERHEAD_BYTES,
  );
}

export type FitVerdictKind =
  | "best"
  | "good"
  | "too_small"
  | "tight"
  | "blocked";

export type FitBlockReason = "too_large" | "disk" | "unsupported";

export interface SearchFitItem {
  readonly blockReason?: FitBlockReason;
  readonly displayName: string;
  readonly estimatedBytes?: number;
  readonly item: CustomModelSearchResultItem;
  readonly paramSize: ParsedParamSize | null;
  readonly verdict: FitVerdictKind;
}

const REPUTABLE_QUANTIZER_SCORES: Readonly<Record<string, number>> = {
  bartowski: 95,
  "ggml-org": 92,
  "lmstudio-community": 90,
  maziyarpanahi: 75,
  mungert: 78,
  unsloth: 100,
};

function quantizerReputationScore(owner: string): number {
  return REPUTABLE_QUANTIZER_SCORES[owner.trim().toLowerCase()] ?? 0;
}

/** Removes trailing `-GGUF` / `_GGUF` noise for calm card titles. */
export function cleanRepoDisplayName(title: string, repoId?: string): string {
  const raw = title.trim() || repoId?.split("/").at(-1)?.trim() || "";
  const cleaned = raw
    .replace(/[-_.\s]+gguf$/i, "")
    .replace(/[-_.\s]+mlx(?:[-_.\s]+\d+bit)?$/i, "")
    .replace(/\s+/g, " ")
    .trim();
  return cleaned || raw;
}

/** Classifies a search result item against the host's hardware sweet-spot. */
export function classifySearchItem(
  item: CustomModelSearchResultItem,
  host: HostMemoryProfile,
): SearchFitItem {
  const displayName = cleanRepoDisplayName(item.title, item.repo_id);
  const paramSize = parseModelParamSize(
    `${item.title} ${item.repo_id}`,
    item.parameter_billions,
  );
  const estimatedBytes =
    item.default_quant && item.default_quant.size_bytes > 0
      ? item.default_quant.size_bytes
      : paramSize
        ? estimateQ4DownloadBytes(paramSize.totalBillions)
        : undefined;

  if (!item.compatible || item.incompatibility_code) {
    return {
      blockReason: "unsupported",
      displayName,
      estimatedBytes,
      item,
      paramSize,
      verdict: "blocked",
    };
  }

  const tier = host.tier;
  if (!tier || host.maxUsableMemoryBytes <= 0) {
    return {
      displayName,
      estimatedBytes,
      item,
      paramSize,
      verdict: "good",
    };
  }

  const estMemBytes = estimatedBytes
    ? Math.round(estimatedBytes * MEMORY_MULTIPLIER + MEMORY_OVERHEAD_BYTES)
    : undefined;

  if (
    estMemBytes !== undefined &&
    estMemBytes > host.maxUsableMemoryBytes * 1.1
  ) {
    return {
      blockReason: "too_large",
      displayName,
      estimatedBytes,
      item,
      paramSize,
      verdict: "blocked",
    };
  }

  if (
    paramSize !== null &&
    paramSize.totalBillions < tier.tooSmallBelowBillions
  ) {
    return {
      displayName,
      estimatedBytes,
      item,
      paramSize,
      verdict: "too_small",
    };
  }

  if (
    estMemBytes !== undefined &&
    host.softMemoryBudgetBytes > 0 &&
    estMemBytes > host.softMemoryBudgetBytes
  ) {
    return {
      displayName,
      estimatedBytes,
      item,
      paramSize,
      verdict: "tight",
    };
  }

  const inSweetSpot =
    paramSize !== null &&
    paramSize.totalBillions >= tier.sweetMinBillions &&
    (tier.sweetMaxBillions === undefined ||
      paramSize.isMoe ||
      paramSize.totalBillions <= tier.sweetMaxBillions);

  return {
    displayName,
    estimatedBytes,
    item,
    paramSize,
    verdict: inSweetSpot ? "best" : "good",
  };
}

const searchVerdictOrder: Record<FitVerdictKind, number> = {
  best: 0,
  blocked: 4,
  good: 1,
  tight: 2,
  too_small: 3,
};

function searchEntrySortRank(entry: SearchFitItem): number {
  // Keep unmeasured repos (e.g. no parameter tag or structured byte size)
  // below confirmed fits so the Computer probe remains the authority.
  if (
    entry.verdict === "good" &&
    entry.estimatedBytes === undefined &&
    entry.paramSize === null
  ) {
    return 2.5;
  }
  return searchVerdictOrder[entry.verdict];
}

export interface RankedSearchResults {
  readonly tooLarge: readonly SearchFitItem[];
  readonly visible: readonly SearchFitItem[];
}

/**
 * Sorts community results with Best match first, then Fits, then Tight, then
 * unmeasured models, then muted Very small rows, and folds oversized models
 * into a collapsed disclosure.
 */
export function rankSearchResults(
  items: readonly CustomModelSearchResultItem[],
  host: HostMemoryProfile,
): RankedSearchResults {
  const classified = items.map((item) => classifySearchItem(item, host));
  const visible: SearchFitItem[] = [];
  const tooLarge: SearchFitItem[] = [];

  for (const entry of classified) {
    if (entry.verdict === "blocked" && entry.blockReason === "too_large") {
      tooLarge.push(entry);
    } else if (entry.verdict !== "blocked") {
      visible.push(entry);
    }
  }

  visible.sort(
    (left, right) =>
      searchEntrySortRank(left) - searchEntrySortRank(right) ||
      right.item.downloads - left.item.downloads ||
      quantizerReputationScore(right.item.owner) -
        quantizerReputationScore(left.item.owner),
  );
  tooLarge.sort((left, right) => right.item.downloads - left.item.downloads);

  return { tooLarge, visible };
}

function isUnquantizedFullPrecision(variant: CustomModelQuantVariant): boolean {
  const upper = variant.quant.toUpperCase();
  return (
    upper === "F16" ||
    upper === "FP16" ||
    upper === "BF16" ||
    upper === "F32" ||
    upper === "FP32"
  );
}

function isVariantDiskOk(
  variant: CustomModelQuantVariant,
  host: HostMemoryProfile,
): boolean {
  if (!variant.disk_ok) return false;
  if (host.diskFreeBytes > 0) {
    return variantDiskRequiredBytes(variant, host) <= host.diskFreeBytes;
  }
  return true;
}

function estimateBillionsFromVariant(
  variant: CustomModelQuantVariant,
): number | null {
  const weightsBytes =
    variant.weights_bytes > 0
      ? variant.weights_bytes
      : variant.total_download_bytes;
  if (weightsBytes <= 0) return null;
  if (
    variant.bits_per_weight !== undefined &&
    Number.isFinite(variant.bits_per_weight) &&
    variant.bits_per_weight > 0
  ) {
    return (weightsBytes * 8) / (variant.bits_per_weight * 1_000_000_000);
  }
  return weightsBytes / (0.62 * GIB);
}

function variantMemoryTier(
  variant: CustomModelQuantVariant,
  host: HostMemoryProfile,
): "comfortable" | "tight" | "exceeds" {
  const estMem = variantEstimatedMemoryBytes(variant);
  if (
    variant.memory_status === "exceeds" ||
    (host.maxUsableMemoryBytes > 0 && estMem > host.maxUsableMemoryBytes)
  ) {
    return "exceeds";
  }
  if (
    variant.memory_status === "tight" ||
    (host.softMemoryBudgetBytes > 0 && estMem > host.softMemoryBudgetBytes)
  ) {
    return "tight";
  }
  return "comfortable";
}

/**
 * Automatically selects the single best quantization for this computer:
 * highest quality that fits comfortably (up to Q8_0 before unquantized FP16),
 * falling back to tight, then smallest variant so guardrails stay accurate.
 */
export function selectBestQuantVariant(
  variants: readonly CustomModelQuantVariant[],
  host: HostMemoryProfile,
  options?: {
    matchedFileName?: string;
    recommendedVariantId?: string;
    selectedQuantId?: string;
  },
): CustomModelQuantVariant | null {
  if (variants.length === 0) return null;

  if (options?.matchedFileName) {
    const target = options.matchedFileName.toLowerCase();
    const match = variants.find((variant) =>
      variant.files.some((file) => file.path.toLowerCase().includes(target)),
    );
    if (match) return match;
  }

  if (options?.selectedQuantId) {
    const exact = variants.find((v) => v.id === options.selectedQuantId);
    if (exact) return exact;
  }

  const diskFitting = variants.filter((variant) =>
    isVariantDiskOk(variant, host),
  );
  const comfortable = diskFitting.filter(
    (variant) => variantMemoryTier(variant, host) === "comfortable",
  );

  // Honor the Computer probe's recommendation first whenever it fits
  // comfortably in memory and disk; fall back to the highest-quality
  // comfortable quantized build (up to Q8_0) when no recommendation fits.
  if (options?.recommendedVariantId) {
    const rec = comfortable.find((v) => v.id === options.recommendedVariantId);
    if (rec) return rec;
  }

  const comfortableQuantized = comfortable
    .filter((variant) => !isUnquantizedFullPrecision(variant))
    .sort(
      (left, right) => right.total_download_bytes - left.total_download_bytes,
    );
  if (comfortableQuantized[0]) return comfortableQuantized[0];

  if (comfortable[0]) {
    return [...comfortable].sort(
      (left, right) => right.total_download_bytes - left.total_download_bytes,
    )[0]!;
  }

  const tight = diskFitting
    .filter((variant) => variantMemoryTier(variant, host) === "tight")
    .sort(
      (left, right) => right.total_download_bytes - left.total_download_bytes,
    );
  if (options?.recommendedVariantId) {
    const recTight = tight.find((v) => v.id === options.recommendedVariantId);
    if (recTight) return recTight;
  }
  if (tight[0]) return tight[0];

  // Everything exceeds memory or disk: pick the smallest variant so the
  // blocked message reports the minimum requirement honestly.
  return [...variants].sort(
    (left, right) => left.total_download_bytes - right.total_download_bytes,
  )[0]!;
}

/** Sorts quant variants smallest first for the optional Change size disclosure. */
export function sortVariantsSmallestFirst(
  variants: readonly CustomModelQuantVariant[],
): CustomModelQuantVariant[] {
  return [...variants].sort(
    (left, right) =>
      left.total_download_bytes - right.total_download_bytes ||
      left.label.localeCompare(right.label),
  );
}

export interface ProbedVariantVerdict {
  readonly acceptedRisk: boolean;
  readonly blockReason?: FitBlockReason;
  readonly canDownload: boolean;
  readonly diskFreeBytes: number;
  readonly diskRequiredBytes: number;
  readonly downloadBytes: number;
  readonly estimatedMemoryBytes: number;
  readonly sweetSpotRange?: string;
  readonly verdict: FitVerdictKind;
}

/** Evaluates a probed variant into one of the 4 plain-language guardrail outcomes. */
export function evaluateProbedVariant(input: {
  architectureSupported?: boolean;
  host: HostMemoryProfile;
  variant: CustomModelQuantVariant;
}): ProbedVariantVerdict {
  const { architectureSupported = true, host, variant } = input;
  const diskRequiredBytes = variantDiskRequiredBytes(variant, host);
  const diskOk = isVariantDiskOk(variant, host);
  const estimatedMemoryBytes = variantEstimatedMemoryBytes(variant);
  const memTier = variantMemoryTier(variant, host);
  const sweetSpotRange = host.tier?.rangeLabel;

  if (!architectureSupported) {
    return {
      acceptedRisk: false,
      blockReason: "unsupported",
      canDownload: false,
      diskFreeBytes: host.diskFreeBytes,
      diskRequiredBytes,
      downloadBytes: variant.total_download_bytes,
      estimatedMemoryBytes,
      sweetSpotRange,
      verdict: "blocked",
    };
  }

  if (memTier === "exceeds") {
    return {
      acceptedRisk: false,
      blockReason: "too_large",
      canDownload: false,
      diskFreeBytes: host.diskFreeBytes,
      diskRequiredBytes,
      downloadBytes: variant.total_download_bytes,
      estimatedMemoryBytes,
      sweetSpotRange,
      verdict: "blocked",
    };
  }

  if (!diskOk) {
    return {
      acceptedRisk: false,
      blockReason: "disk",
      canDownload: false,
      diskFreeBytes: host.diskFreeBytes,
      diskRequiredBytes,
      downloadBytes: variant.total_download_bytes,
      estimatedMemoryBytes,
      sweetSpotRange,
      verdict: "blocked",
    };
  }

  if (memTier === "tight") {
    return {
      acceptedRisk: true,
      canDownload: true,
      diskFreeBytes: host.diskFreeBytes,
      diskRequiredBytes,
      downloadBytes: variant.total_download_bytes,
      estimatedMemoryBytes,
      sweetSpotRange,
      verdict: "tight",
    };
  }

  const estimatedBillions = estimateBillionsFromVariant(variant);
  if (
    host.tier &&
    estimatedBillions !== null &&
    estimatedBillions < host.tier.tooSmallBelowBillions
  ) {
    return {
      acceptedRisk: false,
      canDownload: true,
      diskFreeBytes: host.diskFreeBytes,
      diskRequiredBytes,
      downloadBytes: variant.total_download_bytes,
      estimatedMemoryBytes,
      sweetSpotRange,
      verdict: "too_small",
    };
  }

  const inSweetSpot =
    host.tier !== null &&
    estimatedBillions !== null &&
    estimatedBillions >= host.tier.sweetMinBillions &&
    (host.tier.sweetMaxBillions === undefined ||
      estimatedBillions <= host.tier.sweetMaxBillions);

  return {
    acceptedRisk: false,
    canDownload: true,
    diskFreeBytes: host.diskFreeBytes,
    diskRequiredBytes,
    downloadBytes: variant.total_download_bytes,
    estimatedMemoryBytes,
    sweetSpotRange,
    verdict: inSweetSpot ? "best" : "good",
  };
}

/** Derives a clean model search query when a pasted official repo has no GGUF files. */
export function deriveRescueSearchQuery(
  probe: CustomModelProbeResponse,
  fallbackRepoId?: string,
): string {
  const suggested = probe.suggested_search_query?.trim();
  if (suggested) return suggested;
  const repoId = probe.repo?.repo_id ?? probe.repo_id ?? fallbackRepoId ?? "";
  const name = repoId.includes("/")
    ? repoId.split("/").slice(1).join("/")
    : repoId;
  return cleanRepoDisplayName(name);
}

function normalizeModelStem(value: string): string {
  return cleanRepoDisplayName(value)
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "");
}

/**
 * Picks the best ready-to-run GGUF rescue candidate for an official raw-weights
 * repository, preferring exact model name matches from reputable quantizers.
 */
export function pickGgufRescueCandidate(
  items: readonly CustomModelSearchResultItem[],
  originalRepoId: string,
  preferredQuery: string,
): CustomModelSearchResultItem | null {
  const compatible = items.filter(
    (item) =>
      item.compatible && !item.incompatibility_code && item.format === "gguf",
  );
  if (compatible.length === 0) return null;

  const originalOwner = originalRepoId.includes("/")
    ? originalRepoId.split("/")[0]!.toLowerCase()
    : "";
  const targetStem = normalizeModelStem(
    preferredQuery || originalRepoId.split("/").at(-1) || "",
  );

  const scored = compatible.map((item) => {
    const itemRepoName = item.repo_id.split("/").at(-1) ?? item.title;
    const itemStem = normalizeModelStem(itemRepoName);
    let score = 0;

    if (targetStem && itemStem === targetStem) {
      score += 500;
    } else if (
      targetStem &&
      (itemStem.startsWith(targetStem) || itemStem.includes(targetStem))
    ) {
      // Penalize extra trailing words (like `-coder` when user pasted base model)
      // relative to an exact stem match.
      score +=
        220 - Math.min(80, Math.abs(itemStem.length - targetStem.length) * 4);
    }

    score += quantizerReputationScore(item.owner);
    if (originalOwner && item.owner.toLowerCase() === originalOwner) {
      score += 96;
    }
    if (item.downloads > 0) {
      score += Math.min(40, Math.log10(item.downloads + 1) * 6);
    }
    return { item, score };
  });

  scored.sort(
    (left, right) =>
      right.score - left.score || right.item.downloads - left.item.downloads,
  );
  const top = scored[0];
  if (!top) return null;
  if (targetStem && top.score < 140) return null;
  return top.item;
}

/** Compact count label for hub downloads (`12.1M`, `3.8M`, `184K`). */
export function formatCompactCount(count: number): string {
  if (count >= 1_000_000) {
    return `${(count / 1_000_000).toFixed(1)}M`;
  }
  if (count >= 1_000) {
    return `${(count / 1_000).toFixed(count >= 100_000 ? 0 : 1)}K`;
  }
  return String(count);
}

/** Whether an error indicates the Computer daemon predates custom model support (0.83.0). */
export function isCustomUnsupportedError(error: unknown): boolean {
  return (
    error instanceof TeamHubError &&
    error.code === "LOCAL_MODELS_CUSTOM_UNSUPPORTED"
  );
}
