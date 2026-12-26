import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useEffect, useMemo, useRef, useState } from "react";

import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { useT } from "@/i18n/use-translation";

import {
  deriveHostMemoryProfile,
  deriveRescueSearchQuery,
  evaluateProbedVariant,
  isCustomUnsupportedError,
  parseAddModelInput,
  pickGgufRescueCandidate,
  rankSearchResults,
  selectBestQuantVariant,
} from "./custom-model-fit";
import { customModelsMessages as cm } from "./custom-models.messages";
import {
  customModelSearchQueryOptions,
  downloadLocalComputerCustomModel,
  probeLocalComputerCustomModel,
  searchLocalComputerCustomModels,
  type CustomModelHub,
  type CustomModelProbeResponse,
  type CustomModelQuantVariant,
  type CustomModelSearchResultItem,
} from "./custom-models-queries";
import {
  localModelsQueryKey,
  type LocalModelsView,
} from "./local-models-queries";

const SEARCH_DEBOUNCE_MS = 260;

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
      readonly hub: CustomModelHub;
      readonly invalidToken: boolean;
      readonly kind: "gated";
      readonly target: string;
    }
  | {
      readonly kind: "message";
      readonly text: string;
      readonly tone: "danger" | "neutral";
    };

interface ScopedGatedToken {
  readonly hub: CustomModelHub;
  readonly target: string;
  readonly token: string;
  readonly visible: boolean;
}

function isProbeSupportedArchitecture(
  probe: CustomModelProbeResponse,
): boolean {
  if (probe.outcome === "incompatible") return false;
  return (probe.quant_variants?.length ?? 0) > 0;
}

export interface UseAddModelFlowInput {
  readonly initialInput?: string;
  readonly offline: boolean;
  readonly onClose: () => void;
  readonly onDownloadStarted?: () => void;
  readonly tenantId: string;
  readonly view: LocalModelsView;
}

/**
 * State machine for Add model: universal search / URL parsing, hardware-tiered
 * search ranking, zero-download probe, raw non-GGUF auto-rescue, and strictly
 * repo-scoped transient gated access tokens.
 */
export function useAddModelFlow({
  initialInput = "",
  offline,
  onClose,
  onDownloadStarted,
  tenantId,
  view,
}: UseAddModelFlowInput) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const computerId = view.computer.computer_id;

  const [rawInput, setRawInput] = useState(initialInput);
  const [debouncedInput, setDebouncedInput] = useState(initialInput);
  const [inspection, setInspection] = useState<AddModelInspectionState>({
    kind: "idle",
  });
  const [probingRepoKey, setProbingRepoKey] = useState<string | null>(null);
  const [downloadError, setDownloadError] = useState<string | null>(null);
  const [unsupported, setUnsupported] = useState(false);
  const [gatedToken, setGatedToken] = useState<ScopedGatedToken | null>(null);

  const probeSeqRef = useRef(0);
  const lastAutoProbedRef = useRef<string | null>(null);

  useEffect(() => {
    const timer = window.setTimeout(
      () => setDebouncedInput(rawInput),
      SEARCH_DEBOUNCE_MS,
    );
    return () => window.clearTimeout(timer);
  }, [rawInput]);

  // Clear transient token on unmount.
  useEffect(() => () => setGatedToken(null), []);

  const parsedInput = useMemo(() => parseAddModelInput(rawInput), [rawInput]);
  const debouncedParsed = useMemo(
    () => parseAddModelInput(debouncedInput),
    [debouncedInput],
  );

  const searchQueryText =
    debouncedParsed.mode === "search" ? debouncedParsed.query : "";
  const showSearchList =
    inspection.kind === "idle" && parsedInput.mode !== "repo";

  const searchQuery = useQuery({
    ...customModelSearchQueryOptions(client, tenantId, computerId, {
      format: "compatible",
      hub: "all",
      limit: 20,
      query: searchQueryText,
    }),
    enabled: !offline && !unsupported && showSearchList,
  });

  const searchUnsupported =
    unsupported || isCustomUnsupportedError(searchQuery.error);

  const baseHost = useMemo(() => deriveHostMemoryProfile(view), [view]);
  const probeHost = useMemo(
    () =>
      inspection.kind === "ready"
        ? deriveHostMemoryProfile(view, inspection.probe.host)
        : baseHost,
    [baseHost, inspection, view],
  );

  const rankedResults = useMemo(
    () => rankSearchResults(searchQuery.data?.results ?? [], baseHost),
    [baseHost, searchQuery.data?.results],
  );

  const downloadMutation = useMutation({
    mutationFn: (input: {
      acceptedRisk: boolean;
      hub: CustomModelHub;
      repoId: string;
      revision?: string;
      token?: string;
      variant: CustomModelQuantVariant;
    }) =>
      downloadLocalComputerCustomModel(client, tenantId, computerId, {
        files: input.variant.files.map((file) => file.path),
        force_memory: input.acceptedRisk || undefined,
        hub: input.hub,
        mmproj: input.variant.mmproj_file || undefined,
        repo_id: input.repoId,
        revision: input.revision || undefined,
        token: input.token || undefined,
        variant_id: input.variant.id,
      }),
    onError: (error) => {
      if (isCustomUnsupportedError(error)) {
        setUnsupported(true);
        return;
      }
      setDownloadError(
        error instanceof TeamHubError &&
          error.code === "LOCAL_MODEL_DISK_INSUFFICIENT"
          ? t(cm.blockedDiskHintSimple)
          : t(cm.downloadFailed),
      );
    },
    onMutate: () => setDownloadError(null),
    onSuccess: () => {
      setGatedToken(null);
      void queryClient.invalidateQueries({
        queryKey: localModelsQueryKey(tenantId, computerId),
      });
      onDownloadStarted?.();
      onClose();
    },
  });

  async function runProbe(options: {
    autoDownloadIfGood?: boolean;
    fileName?: string;
    hub?: CustomModelHub;
    repoKey?: string;
    target: string;
    tokenValue?: string;
  }) {
    if (offline) return;
    const seq = ++probeSeqRef.current;
    const scopedToken = options.tokenValue?.trim() || undefined;
    setDownloadError(null);
    if (!scopedToken) {
      setGatedToken(null);
    }
    if (options.repoKey) {
      setProbingRepoKey(options.repoKey);
    } else {
      setInspection({ kind: "probing", target: options.target });
    }

    try {
      const response = await probeLocalComputerCustomModel(
        client,
        tenantId,
        computerId,
        {
          file_name: options.fileName,
          hub: options.hub ?? "auto",
          target: options.target,
          token: scopedToken,
        },
      );
      if (probeSeqRef.current !== seq) return;
      setProbingRepoKey(null);

      if (response.outcome === "gated") {
        const gatedHub = response.hub ?? options.hub ?? "huggingface";
        setGatedToken((current) =>
          current &&
          current.hub === gatedHub &&
          current.target === options.target
            ? current
            : {
                hub: gatedHub,
                target: options.target,
                token: "",
                visible: false,
              },
        );
        setInspection({
          hub: gatedHub,
          invalidToken: Boolean(scopedToken),
          kind: "gated",
          target: options.target,
        });
        return;
      }

      if (response.outcome === "not_found") {
        setGatedToken(null);
        setInspection({
          kind: "message",
          text: t(cm.repoNotFound),
          tone: "neutral",
        });
        return;
      }

      if (
        response.outcome === "incompatible" ||
        !isProbeSupportedArchitecture(response)
      ) {
        setGatedToken(null);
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
          setInspection({ kind: "rescuing", originalRepo });
          try {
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
            );
            if (probeSeqRef.current !== seq) return;
            const candidate = pickGgufRescueCandidate(
              searchRes.results,
              originalRepo,
              rescueQuery,
            );
            if (candidate) {
              const rescuedProbe = await probeLocalComputerCustomModel(
                client,
                tenantId,
                computerId,
                {
                  hub: candidate.hub,
                  target: candidate.repo_id,
                },
              );
              if (probeSeqRef.current !== seq) return;
              const rescuedHost = deriveHostMemoryProfile(
                view,
                rescuedProbe.host,
              );
              const rescuedBest = selectBestQuantVariant(
                rescuedProbe.quant_variants ?? [],
                rescuedHost,
                { recommendedVariantId: rescuedProbe.recommended_variant_id },
              );
              if (rescuedProbe.outcome === "ready" && rescuedBest) {
                setInspection({
                  kind: "ready",
                  probe: rescuedProbe,
                  rescuedFrom: originalRepo,
                  selectedVariantId: rescuedBest.id,
                });
                return;
              }
            }
          } catch {
            if (probeSeqRef.current !== seq) return;
          }
        }
        setInspection({
          kind: "message",
          text: t(cm.rescueNotFound),
          tone: "neutral",
        });
        return;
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
        setGatedToken(null);
        setInspection({
          kind: "message",
          text: t(cm.rescueNotFound),
          tone: "neutral",
        });
        return;
      }

      const verdict = evaluateProbedVariant({
        host: nextHost,
        variant: best,
      });

      if (
        options.autoDownloadIfGood &&
        (verdict.verdict === "best" || verdict.verdict === "good") &&
        response.repo
      ) {
        downloadMutation.mutate({
          acceptedRisk: false,
          hub: response.repo.hub,
          repoId: response.repo.repo_id,
          revision: response.repo.revision,
          token: scopedToken,
          variant: best,
        });
        return;
      }

      setGatedToken(null);
      setInspection({
        authorizedToken: scopedToken,
        kind: "ready",
        probe: response,
        selectedVariantId: best.id,
      });
    } catch (error) {
      if (probeSeqRef.current !== seq) return;
      setProbingRepoKey(null);
      setGatedToken(null);
      if (isCustomUnsupportedError(error)) {
        setUnsupported(true);
        return;
      }
      if (
        error instanceof TeamHubError &&
        error.code === "LOCAL_MODEL_UNSUPPORTED_ARCHITECTURE"
      ) {
        setInspection({
          kind: "message",
          text: t(cm.blockedUnsupportedHint),
          tone: "danger",
        });
        return;
      }
      setInspection({
        kind: "message",
        text: t(cm.probeFailed),
        tone: "danger",
      });
    }
  }

  // Flow B: auto-probe pasted Hugging Face / ModelScope links immediately.
  useEffect(() => {
    if (offline || searchUnsupported) return;
    if (debouncedParsed.mode !== "repo" || !debouncedParsed.repoId) {
      lastAutoProbedRef.current = null;
      return;
    }
    const key = `${debouncedParsed.hub ?? "auto"}:${debouncedParsed.repoId}:${debouncedParsed.fileName ?? ""}`;
    if (lastAutoProbedRef.current === key) return;
    lastAutoProbedRef.current = key;
    void runProbe({
      fileName: debouncedParsed.fileName,
      hub: debouncedParsed.hub,
      target: debouncedParsed.fromUrl
        ? debouncedParsed.query
        : debouncedParsed.repoId,
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [debouncedParsed, offline, searchUnsupported]);

  function handleInputChange(next: string) {
    setRawInput(next);
    setDownloadError(null);
    setGatedToken(null);
    const parsed = parseAddModelInput(next);
    if (parsed.mode !== "repo") {
      probeSeqRef.current += 1;
      setProbingRepoKey(null);
      setInspection({ kind: "idle" });
      lastAutoProbedRef.current = null;
    }
  }

  function clearInput() {
    handleInputChange("");
    setDebouncedInput("");
  }

  function handlePaste(pastedText: string) {
    const pasted = pastedText.trim();
    const parsed = parseAddModelInput(pasted);
    if (parsed.mode === "repo") {
      setGatedToken(null);
      setDebouncedInput(pasted);
    }
  }

  function handleSearchItemDownload(item: CustomModelSearchResultItem) {
    const repoKey = `${item.hub}:${item.repo_id}`;
    void runProbe({
      autoDownloadIfGood: true,
      hub: item.hub,
      repoKey,
      target: item.repo_id,
    });
  }

  function handleSearchItemCheck(item: CustomModelSearchResultItem) {
    const repoKey = `${item.hub}:${item.repo_id}`;
    void runProbe({
      autoDownloadIfGood: false,
      hub: item.hub,
      repoKey,
      target: item.repo_id,
    });
  }

  function handleSubmit(event: FormEvent) {
    event.preventDefault();
    if (offline || searchUnsupported) return;
    if (parsedInput.mode === "repo" && parsedInput.repoId) {
      const target = parsedInput.fromUrl
        ? parsedInput.query
        : parsedInput.repoId;
      const key = `${parsedInput.hub ?? "auto"}:${parsedInput.repoId}:${parsedInput.fileName ?? ""}`;
      lastAutoProbedRef.current = key;
      const matchedGatedToken =
        gatedToken &&
        gatedToken.token.trim() &&
        gatedToken.target === target &&
        (parsedInput.hub === undefined || gatedToken.hub === parsedInput.hub)
          ? gatedToken
          : undefined;
      void runProbe({
        fileName: parsedInput.fileName,
        hub: matchedGatedToken ? matchedGatedToken.hub : parsedInput.hub,
        target,
        tokenValue: matchedGatedToken?.token,
      });
    } else {
      setDebouncedInput(rawInput);
    }
  }

  function handleGatedSubmit(event: FormEvent) {
    event.preventDefault();
    if (inspection.kind !== "gated" || !gatedToken?.token.trim()) return;
    if (
      gatedToken.hub !== inspection.hub ||
      gatedToken.target !== inspection.target
    ) {
      return;
    }
    void runProbe({
      hub: inspection.hub,
      target: inspection.target,
      tokenValue: gatedToken.token,
    });
  }

  function updateGatedTokenValue(nextValue: string) {
    setGatedToken((current) =>
      current ? { ...current, token: nextValue } : current,
    );
  }

  function toggleGatedTokenVisible() {
    setGatedToken((current) =>
      current ? { ...current, visible: !current.visible } : current,
    );
  }

  function returnToSearch() {
    probeSeqRef.current += 1;
    setProbingRepoKey(null);
    setGatedToken(null);
    setInspection({ kind: "idle" });
    setDownloadError(null);
    if (parsedInput.mode === "repo") {
      setRawInput("");
      setDebouncedInput("");
      lastAutoProbedRef.current = null;
    }
  }

  function selectVariant(variantId: string) {
    setInspection((current) =>
      current.kind === "ready"
        ? { ...current, selectedVariantId: variantId }
        : current,
    );
  }

  const readySelectedVariant =
    inspection.kind === "ready"
      ? (inspection.probe.quant_variants?.find(
          (variant) => variant.id === inspection.selectedVariantId,
        ) ?? inspection.probe.quant_variants?.[0])
      : undefined;

  const readyVerdict =
    inspection.kind === "ready" && readySelectedVariant
      ? evaluateProbedVariant({
          host: probeHost,
          variant: readySelectedVariant,
        })
      : undefined;

  function startReadyDownload() {
    if (inspection.kind !== "ready" || !readySelectedVariant || !readyVerdict) {
      return;
    }
    const repo = inspection.probe.repo;
    if (!repo) return;
    downloadMutation.mutate({
      acceptedRisk: readyVerdict.acceptedRisk,
      hub: repo.hub,
      repoId: repo.repo_id,
      revision: repo.revision,
      token: inspection.authorizedToken,
      variant: readySelectedVariant,
    });
  }

  return {
    activeDownloadRepoId: downloadMutation.isPending
      ? downloadMutation.variables?.repoId
      : undefined,
    baseHost,
    canReturnToSearch: parsedInput.mode !== "repo",
    clearInput,
    downloadError,
    downloading: downloadMutation.isPending,
    gatedToken,
    handleGatedSubmit,
    handleInputChange,
    handlePaste,
    handleSearchItemCheck,
    handleSearchItemDownload,
    handleSubmit,
    inspection,
    parsedInput,
    probeHost,
    probingRepoKey,
    rankedResults,
    rawInput,
    readySelectedVariant,
    readyVerdict,
    returnToSearch,
    searchError: searchQuery.isError,
    searchPending: searchQuery.isPending,
    searchQueryText,
    searchUnsupported,
    selectVariant,
    startReadyDownload,
    toggleGatedTokenVisible,
    updateGatedTokenValue,
  };
}
