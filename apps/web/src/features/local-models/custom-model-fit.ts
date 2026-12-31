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

export interface ParsedAddModelInput {
  readonly fileName?: string;
  readonly fromUrl?: boolean;
  readonly hub?: CustomModelHub;
  readonly mode: "empty" | "repo" | "search";
  readonly query: string;
  readonly repoId?: string;
  readonly revision?: string;
}

const RESERVED_HF_PREFIXES = new Set([
  "collections",
  "datasets",
  "docs",
  "models",
  "organizations",
  "spaces",
]);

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
    /^(?:https?:\/\/)?(?:www\.)?(?:huggingface\.co|hf\.co|hf-mirror\.com)\/(?:models\/)?([^/\s]+\/[^/\s?#]+)(?:\/(?:(?:blob|resolve)\/([^/\s]+)\/([^?\s#]+)|tree\/([^/\s?#]+)))?/i,
  );
  if (hfMatch?.[1]) {
    const owner = hfMatch[1].split("/")[0]?.toLowerCase() ?? "";
    if (!RESERVED_HF_PREFIXES.has(owner)) {
      return {
        fileName: hfMatch[3],
        fromUrl: true,
        hub: "huggingface",
        mode: "repo",
        query: trimmed,
        repoId: hfMatch[1].replace(/\.git$/i, ""),
        revision: hfMatch[2] ?? hfMatch[4],
      };
    }
  }

  const msMatch = trimmed.match(
    /^(?:https?:\/\/)?(?:www\.)?modelscope\.cn\/models\/([^/\s]+\/[^/\s?#]+)(?:\/(?:(?:file\/view|resolve)\/([^/\s]+)\/([^?\s#]+)|tree\/([^/\s?#]+)))?/i,
  );
  if (msMatch?.[1]) {
    return {
      fileName: msMatch[3],
      fromUrl: true,
      hub: "modelscope",
      mode: "repo",
      query: trimmed,
      repoId: msMatch[1].replace(/\.git$/i, ""),
      revision: msMatch[2] ?? msMatch[4],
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

export interface HostMemoryProfile {
  readonly diskFreeBytes: number;
  readonly engineDownloadBytes: number;
  readonly supportedFormats: readonly CustomModelFormat[];
}

/** Derives disk headroom and supported formats from snapshot/probe data. */
export function deriveHostMemoryProfile(
  view: LocalModelsView,
  probeHost?: CustomModelProbeHost,
): HostMemoryProfile {
  const host = view.computer.host;
  const diskFreeBytes =
    probeHost?.disk_free_bytes ?? host?.disk_free_bytes ?? 0;
  const supportedFormats: readonly CustomModelFormat[] = probeHost
    ?.supported_formats?.length
    ? probeHost.supported_formats
    : host?.supported_formats?.length
      ? host.supported_formats
      : ["gguf"];

  return {
    diskFreeBytes,
    engineDownloadBytes: probeHost?.engine_download_bytes ?? 0,
    supportedFormats,
  };
}

export type FitVerdictKind = "good" | "tight" | "blocked";

export type FitBlockReason = "too_large" | "disk" | "unsupported";

export interface SearchResultEntry {
  readonly displayName: string;
  readonly item: CustomModelSearchResultItem;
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

/** Removes trailing `-GGUF` / `_GGUF` / `-MLX` noise for calm card titles. */
export function cleanRepoDisplayName(title: string, repoId?: string): string {
  const raw = title.trim() || repoId?.split("/").at(-1)?.trim() || "";
  const cleaned = raw
    .replace(/[-_.\s]+gguf$/i, "")
    .replace(/[-_.\s]+mlx(?:[-_.\s]+\d+bit)?$/i, "")
    .replace(/\s+/g, " ")
    .trim();
  return cleaned || raw;
}

/**
 * Filters search results to compatible repos and sorts by real hub popularity
 * (downloads, then reputable quantizer tie-break) without guessing hardware fit
 * from repository names. Exact fit is computed by the Computer probe.
 */
export function rankSearchResults(
  items: readonly CustomModelSearchResultItem[],
): readonly SearchResultEntry[] {
  return items
    .filter((item) => item.compatible && !item.incompatibility_code)
    .map((item) => ({
      displayName: cleanRepoDisplayName(item.title, item.repo_id),
      item,
    }))
    .sort(
      (left, right) =>
        right.item.downloads - left.item.downloads ||
        quantizerReputationScore(right.item.owner) -
          quantizerReputationScore(left.item.owner),
    );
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

export function variantDiskRequiredBytes(
  variant: CustomModelQuantVariant,
  host: HostMemoryProfile,
): number {
  const weights =
    variant.disk_required_bytes > 0
      ? variant.disk_required_bytes
      : Math.max(0, variant.total_download_bytes);
  return weights + host.engineDownloadBytes;
}

function isVariantDiskOk(
  variant: CustomModelQuantVariant,
  host: HostMemoryProfile,
): boolean {
  if (!variant.disk_ok) return false;
  if (host.diskFreeBytes > 0 && host.engineDownloadBytes > 0) {
    return variantDiskRequiredBytes(variant, host) <= host.diskFreeBytes;
  }
  return true;
}

/**
 * Selects the default quantization from a Computer probe: honors a specific
 * matched file or Kit recommendation when it fits comfortably on disk and in
 * memory, falling back to the highest-quality comfortable quantized build,
 * then tight, then smallest variant so blocked messages stay honest.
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
    (variant) => variant.memory_status === "comfortable",
  );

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
    .filter((variant) => variant.memory_status === "tight")
    .sort(
      (left, right) => right.total_download_bytes - left.total_download_bytes,
    );
  if (options?.recommendedVariantId) {
    const recTight = tight.find((v) => v.id === options.recommendedVariantId);
    if (recTight) return recTight;
  }
  if (tight[0]) return tight[0];

  return [...variants].sort(
    (left, right) => left.total_download_bytes - right.total_download_bytes,
  )[0]!;
}

/** Sorts quant variants smallest first for the optional Size selector. */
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
  readonly verdict: FitVerdictKind;
}

/** Translates the Computer probe's variant verdict directly for UI guardrails. */
export function evaluateProbedVariant(input: {
  architectureSupported?: boolean;
  host: HostMemoryProfile;
  variant: CustomModelQuantVariant;
}): ProbedVariantVerdict {
  const { architectureSupported = true, host, variant } = input;
  const diskRequiredBytes = variantDiskRequiredBytes(variant, host);
  const diskOk = isVariantDiskOk(variant, host);
  const estimatedMemoryBytes = variant.estimated_memory_bytes;

  if (!architectureSupported) {
    return {
      acceptedRisk: false,
      blockReason: "unsupported",
      canDownload: false,
      diskFreeBytes: host.diskFreeBytes,
      diskRequiredBytes,
      downloadBytes: variant.total_download_bytes,
      estimatedMemoryBytes,
      verdict: "blocked",
    };
  }

  if (variant.memory_status === "exceeds") {
    return {
      acceptedRisk: false,
      blockReason: "too_large",
      canDownload: false,
      diskFreeBytes: host.diskFreeBytes,
      diskRequiredBytes,
      downloadBytes: variant.total_download_bytes,
      estimatedMemoryBytes,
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
      verdict: "blocked",
    };
  }

  if (variant.memory_status === "tight") {
    return {
      acceptedRisk: true,
      canDownload: true,
      diskFreeBytes: host.diskFreeBytes,
      diskRequiredBytes,
      downloadBytes: variant.total_download_bytes,
      estimatedMemoryBytes,
      verdict: "tight",
    };
  }

  return {
    acceptedRisk: false,
    canDownload: true,
    diskFreeBytes: host.diskFreeBytes,
    diskRequiredBytes,
    downloadBytes: variant.total_download_bytes,
    estimatedMemoryBytes,
    verdict: "good",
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
 * Picks a ready-to-run GGUF rescue candidate for an official raw-weights
 * repository. Requires an exact normalized model-stem match so a pasted base
 * repository is never silently swapped to a different model variant.
 */
export function pickGgufRescueCandidate(
  items: readonly CustomModelSearchResultItem[],
  originalRepoId: string,
  preferredQuery: string,
): CustomModelSearchResultItem | null {
  const targetStem = normalizeModelStem(
    preferredQuery || originalRepoId.split("/").at(-1) || "",
  );
  if (!targetStem) return null;

  const originalOwner = originalRepoId.includes("/")
    ? originalRepoId.split("/")[0]!.toLowerCase()
    : "";

  const exactMatches = items
    .filter((item) => {
      if (
        !item.compatible ||
        item.incompatibility_code ||
        item.format !== "gguf"
      ) {
        return false;
      }
      const itemRepoName = item.repo_id.split("/").at(-1) ?? item.title;
      return normalizeModelStem(itemRepoName) === targetStem;
    })
    .map((item) => {
      let score = quantizerReputationScore(item.owner);
      if (originalOwner && item.owner.toLowerCase() === originalOwner) {
        score += 96;
      }
      if (item.downloads > 0) {
        score += Math.min(40, Math.log10(item.downloads + 1) * 6);
      }
      return { item, score };
    })
    .sort(
      (left, right) =>
        right.score - left.score || right.item.downloads - left.item.downloads,
    );

  return exactMatches[0]?.item ?? null;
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

/** Whether an error indicates the Computer daemon does not support custom models. */
export function isCustomUnsupportedError(error: unknown): boolean {
  return (
    error instanceof TeamHubError &&
    error.code === "LOCAL_MODELS_CUSTOM_UNSUPPORTED"
  );
}
