import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import type { Translate } from "@/i18n/language";

import {
  deriveHostMemoryProfile,
  deriveRescueSearchQuery,
  evaluateProbedVariant,
  isCustomUnsupportedError,
  pickGgufRescueCandidate,
  selectBestQuantVariant,
  type ParsedAddModelInput,
} from "./custom-model-fit";
import { customModelsMessages as cm } from "./custom-models.messages";
import {
  probeLocalComputerCustomModel,
  searchLocalComputerCustomModels,
  type CustomModelHub,
  type CustomModelProbeRepo,
  type CustomModelProbeResponse,
  type CustomModelQuantVariant,
} from "./custom-models-queries";
import { actionErrorCopy } from "./local-models-copy";
import type { LocalModelsView } from "./local-models-queries";

export type ExistingCustomModelState = "downloading" | "installed";

const STRUCTURED_PROBE_ERROR_CODES = new Set([
  "LOCAL_COMPUTER_OFFLINE",
  "LOCAL_MODEL_ACTION_FORBIDDEN",
  "LOCAL_MODEL_ACTION_UNCONFIRMED",
  "LOCAL_MODEL_HUB_AUTH_REQUIRED",
  "LOCAL_MODEL_HUB_FORBIDDEN",
  "LOCAL_MODEL_HUB_FORMAT_UNSUPPORTED",
  "LOCAL_MODEL_HUB_REPO_NOT_FOUND",
  "LOCAL_MODEL_HUB_UNREACHABLE",
  "LOCAL_MODELS_SERVICE_UNAVAILABLE",
  "LOCAL_MODELS_UNAVAILABLE",
]);

/** Reports whether a probed custom variant is already installed or downloading on this Computer. */
export function findExistingCustomModelState(
  view: LocalModelsView,
  variant: CustomModelQuantVariant,
  repo?: CustomModelProbeRepo,
): ExistingCustomModelState | undefined {
  const customId = variant.custom_model_id;
  const repoIdLower = repo?.repo_id.toLowerCase();
  const variantIdLower = variant.id.toLowerCase();
  for (const entry of view.models) {
    const model = entry.model;
    if (model.state === "absent" || model.state === "failed") continue;
    const idMatch = Boolean(customId && model.id === customId);
    const customMatch =
      model.origin === "custom" &&
      model.custom !== undefined &&
      repo !== undefined &&
      model.custom.hub === repo.hub &&
      model.custom.repo_id.toLowerCase() === repoIdLower &&
      model.custom.variant_id.toLowerCase() === variantIdLower;
    if (idMatch || customMatch) {
      return model.state === "downloading" ? "downloading" : "installed";
    }
  }
  return undefined;
}

export type AddModelInspectionState =
  | { readonly kind: "idle" }
  | { readonly kind: "probing"; readonly target: string }
  | { readonly kind: "rescuing"; readonly originalRepo: string }
  | {
      /** Transient token scoped strictly to the exact gated repo it unlocked. */
      readonly authorizedToken?: string;
      readonly kind: "ready";
      readonly probe: CustomModelProbeResponse;
      readonly rescuedFrom?: string;
      readonly selectedVariantId: string;
    }
  | {
      readonly accessReason?: "gated" | "not_found_or_private";
      readonly fileName?: string;
      readonly hub: CustomModelHub;
      readonly invalidToken: boolean;
      readonly kind: "gated";
      readonly revision?: string;
      readonly target: string;
    }
  | {
      readonly kind: "message";
      readonly text: string;
      readonly tone: "danger" | "neutral";
    };

export interface ScopedGatedToken {
  readonly hub: CustomModelHub;
  readonly target: string;
  readonly token: string;
  readonly visible: boolean;
}

export interface RunCustomModelProbeOptions {
  readonly autoDownloadIfGood?: boolean;
  readonly fileName?: string;
  readonly hub?: CustomModelHub;
  readonly repoKey?: string;
  readonly revision?: string;
  readonly target: string;
  readonly tokenValue?: string;
}

export type ProbeExecutionResult =
  | { readonly kind: "aborted" }
  | { readonly kind: "unsupported" }
  | {
      readonly hub: CustomModelHub;
      readonly kind: "auto_download";
      readonly repoId: string;
      readonly revision?: string;
      readonly token?: string;
      readonly variant: CustomModelQuantVariant;
    }
  | {
      readonly kind: "inspection";
      readonly state: AddModelInspectionState;
    };

/** Builds a normalized identity key for a parsed repository target, including revision and file name. */
export function repoProbeKey(parsed: ParsedAddModelInput): string | null {
  if (parsed.mode !== "repo" || !parsed.repoId) return null;
  return `${parsed.hub ?? "auto"}:${parsed.repoId}:${parsed.revision ?? ""}:${parsed.fileName ?? ""}`;
}

function isProbeSupportedArchitecture(
  probe: CustomModelProbeResponse,
): boolean {
  if (probe.outcome === "incompatible") return false;
  return (probe.quant_variants?.length ?? 0) > 0;
}

async function rescueRawRepository(params: {
  readonly client: TeamHubClient;
  readonly computerId: string;
  readonly originalRepo: string;
  readonly rescueQuery: string;
  readonly signal: AbortSignal;
  readonly tenantId: string;
  readonly view: LocalModelsView;
}): Promise<AddModelInspectionState | null> {
  const {
    client,
    computerId,
    originalRepo,
    rescueQuery,
    signal,
    tenantId,
    view,
  } = params;
  const searchRes = await searchLocalComputerCustomModels(
    client,
    tenantId,
    computerId,
    {
      format: "compatible",
      hub: "all",
      limit: 12,
      query: rescueQuery,
    },
    signal,
  );
  if (signal.aborted) return null;

  const candidate = pickGgufRescueCandidate(
    searchRes.results,
    originalRepo,
    rescueQuery,
  );
  if (!candidate) return null;

  const rescuedProbe = await probeLocalComputerCustomModel(
    client,
    tenantId,
    computerId,
    {
      hub: candidate.hub,
      target: candidate.repo_id,
    },
    signal,
  );
  if (signal.aborted) return null;

  const rescuedHost = deriveHostMemoryProfile(view, rescuedProbe.host);
  const rescuedBest = selectBestQuantVariant(
    rescuedProbe.quant_variants ?? [],
    rescuedHost,
    { recommendedVariantId: rescuedProbe.recommended_variant_id },
  );
  if (rescuedProbe.outcome !== "ready" || !rescuedBest) return null;

  return {
    kind: "ready",
    probe: rescuedProbe,
    rescuedFrom: originalRepo,
    selectedVariantId: rescuedBest.id,
  };
}

/**
 * Runs a cancellable zero-download repository probe, including raw non-GGUF
 * community rescue and auto-download classification for good fits.
 */
export async function executeCustomModelProbe(params: {
  readonly client: TeamHubClient;
  readonly computerId: string;
  readonly onStageChange: (state: AddModelInspectionState) => void;
  readonly options: RunCustomModelProbeOptions;
  readonly signal: AbortSignal;
  readonly t: Translate;
  readonly tenantId: string;
  readonly view: LocalModelsView;
}): Promise<ProbeExecutionResult> {
  const {
    client,
    computerId,
    onStageChange,
    options,
    signal,
    t,
    tenantId,
    view,
  } = params;
  const scopedToken = options.tokenValue?.trim() || undefined;

  try {
    const response = await probeLocalComputerCustomModel(
      client,
      tenantId,
      computerId,
      {
        file_name: options.fileName,
        hub: options.hub ?? "auto",
        revision: options.revision,
        target: options.target,
        token: scopedToken,
      },
      signal,
    );
    if (signal.aborted) return { kind: "aborted" };

    if (response.outcome === "gated") {
      return {
        kind: "inspection",
        state: {
          accessReason: response.access_reason,
          fileName: options.fileName,
          // The Kit names a gated repository's hub only inside `repo`.
          hub:
            response.repo?.hub ?? response.hub ?? options.hub ?? "huggingface",
          invalidToken: Boolean(scopedToken),
          kind: "gated",
          revision: options.revision,
          target: options.target,
        },
      };
    }

    if (response.outcome === "not_found") {
      return {
        kind: "inspection",
        state: {
          kind: "message",
          text: t(cm.repoNotFound),
          tone: "neutral",
        },
      };
    }

    if (
      response.outcome === "incompatible" ||
      !isProbeSupportedArchitecture(response)
    ) {
      const originalRepo =
        response.repo?.repo_id ?? response.repo_id ?? options.target;
      const rescueQuery = deriveRescueSearchQuery(response, originalRepo);
      if (
        rescueQuery &&
        (response.reason === "raw_safetensors" ||
          response.reason === "no_runnable_files" ||
          response.reason === "mlx_unsupported" ||
          !response.quant_variants?.length)
      ) {
        onStageChange({ kind: "rescuing", originalRepo });
        try {
          const rescued = await rescueRawRepository({
            client,
            computerId,
            originalRepo,
            rescueQuery,
            signal,
            tenantId,
            view,
          });
          if (signal.aborted) return { kind: "aborted" };
          if (rescued) {
            return { kind: "inspection", state: rescued };
          }
        } catch {
          if (signal.aborted) return { kind: "aborted" };
        }
      }
      return {
        kind: "inspection",
        state: {
          kind: "message",
          text: t(cm.rescueNotFound),
          tone: "neutral",
        },
      };
    }

    const nextHost = deriveHostMemoryProfile(view, response.host);
    const best = selectBestQuantVariant(
      response.quant_variants ?? [],
      nextHost,
      {
        matchedFileName: options.fileName,
        recommendedVariantId: response.recommended_variant_id,
        selectedQuantId: response.selected_quant_id,
      },
    );
    if (!best) {
      return {
        kind: "inspection",
        state: {
          kind: "message",
          text: t(cm.rescueNotFound),
          tone: "neutral",
        },
      };
    }

    const verdict = evaluateProbedVariant({
      host: nextHost,
      variant: best,
    });
    const existingState = findExistingCustomModelState(
      view,
      best,
      response.repo,
    );
    if (
      options.autoDownloadIfGood &&
      verdict.verdict === "good" &&
      !existingState &&
      response.repo
    ) {
      return {
        hub: response.repo.hub,
        kind: "auto_download",
        repoId: response.repo.repo_id,
        revision: response.repo.revision,
        token: scopedToken,
        variant: best,
      };
    }

    return {
      kind: "inspection",
      state: {
        authorizedToken: scopedToken,
        kind: "ready",
        probe: response,
        selectedVariantId: best.id,
      },
    };
  } catch (error) {
    if (signal.aborted) return { kind: "aborted" };
    if (isCustomUnsupportedError(error)) {
      return { kind: "unsupported" };
    }
    if (
      error instanceof TeamHubError &&
      error.code === "LOCAL_MODEL_UNSUPPORTED_ARCHITECTURE"
    ) {
      return {
        kind: "inspection",
        state: {
          kind: "message",
          text: t(cm.blockedUnsupportedHint),
          tone: "danger",
        },
      };
    }
    if (
      error instanceof TeamHubError &&
      STRUCTURED_PROBE_ERROR_CODES.has(error.code)
    ) {
      return {
        kind: "inspection",
        state: {
          kind: "message",
          text: actionErrorCopy(error.code, t),
          tone: "danger",
        },
      };
    }
    return {
      kind: "inspection",
      state: {
        kind: "message",
        text: t(cm.probeFailed),
        tone: "danger",
      },
    };
  }
}
