import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useEffect, useMemo, useRef, useState } from "react";

import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { useT } from "@/i18n/use-translation";

import {
  executeCustomModelProbe,
  findExistingCustomModelState,
  repoProbeKey,
  type AddModelInspectionState,
  type ExistingCustomModelState,
  type RunCustomModelProbeOptions,
  type ScopedGatedToken,
} from "./add-model-probe";
import {
  deriveHostMemoryProfile,
  evaluateProbedVariant,
  isCustomUnsupportedError,
  parseAddModelInput,
  rankSearchResults,
} from "./custom-model-fit";
import { customModelsMessages as cm } from "./custom-models.messages";
import {
  customModelSearchQueryOptions,
  downloadLocalComputerCustomModel,
  type CustomModelHub,
  type CustomModelQuantVariant,
  type CustomModelSearchResultItem,
} from "./custom-models-queries";
import { actionErrorCopy } from "./local-models-copy";
import {
  localModelsQueryKey,
  type LocalModelsView,
} from "./local-models-queries";

const SEARCH_DEBOUNCE_MS = 260;
const MAX_SEARCH_QUERY_CHARS = 256;

const STRUCTURED_DOWNLOAD_ERROR_CODES = new Set([
  "LOCAL_COMPUTER_OFFLINE",
  "LOCAL_MODEL_ACTION_FORBIDDEN",
  "LOCAL_MODEL_ACTION_UNCONFIRMED",
  "LOCAL_MODEL_CORRUPT_WEIGHTS",
  "LOCAL_MODEL_DRIVER_UPDATE_REQUIRED",
  "LOCAL_MODEL_GPU_UNSUPPORTED",
  "LOCAL_MODEL_HUB_AUTH_REQUIRED",
  "LOCAL_MODEL_HUB_FORBIDDEN",
  "LOCAL_MODEL_HUB_FORMAT_UNSUPPORTED",
  "LOCAL_MODEL_HUB_REPO_NOT_FOUND",
  "LOCAL_MODEL_HUB_UNREACHABLE",
  "LOCAL_MODEL_INVALID_STATE",
  "LOCAL_MODEL_JOB_RUNNING",
  "LOCAL_MODEL_MEMORY_INSUFFICIENT",
  "LOCAL_MODEL_NO_ROOM",
  "LOCAL_MODEL_PLATFORM_UNSUPPORTED",
  "LOCAL_MODEL_RUNTIME_DEPENDENCY_MISSING",
  "LOCAL_MODEL_UNKNOWN",
  "LOCAL_MODEL_UNSUPPORTED_ARCHITECTURE",
  "LOCAL_MODELS_SERVICE_UNAVAILABLE",
  "LOCAL_MODELS_UNAVAILABLE",
  "MODEL_BUSY",
]);

export type AddModelSearchWarningKind = "degraded" | "rate_limited";

export type {
  AddModelInspectionState,
  ExistingCustomModelState,
} from "./add-model-probe";

export interface UseAddModelFlowInput {
  /** Whether the Download tab is currently active; false cancels probes and skips auto-close. */
  readonly active?: boolean;
  readonly initialInput?: string;
  readonly offline: boolean;
  readonly onClose: () => void;
  readonly onDownloadStarted?: () => void;
  readonly tenantId: string;
  readonly view: LocalModelsView;
}

/**
 * State machine for Add model: universal search / URL parsing, hardware-tiered
 * search ranking, cancellable probe orchestration, and strictly repo-scoped
 * transient gated access tokens.
 */
export function useAddModelFlow({
  active = true,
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
  const [debouncedState, setDebouncedState] = useState({
    epoch: 0,
    value: initialInput,
  });
  const [inspection, setInspection] = useState<AddModelInspectionState>({
    kind: "idle",
  });
  const [probingRepoKey, setProbingRepoKey] = useState<string | null>(null);
  const [downloadError, setDownloadError] = useState<string | null>(null);
  const [unsupported, setUnsupported] = useState(false);
  const [gatedToken, setGatedToken] = useState<ScopedGatedToken | null>(null);

  const probeSeqRef = useRef(0);
  const probeAbortRef = useRef<AbortController | null>(null);
  const lastAutoProbedRef = useRef<string | null>(null);
  const immediateProbeOnNextChangeRef = useRef(false);
  const activeRef = useRef(active);
  useEffect(() => {
    activeRef.current = active;
  }, [active]);

  function cancelActiveProbe() {
    probeSeqRef.current += 1;
    probeAbortRef.current?.abort();
    probeAbortRef.current = null;
    lastAutoProbedRef.current = null;
  }

  useEffect(() => {
    if (active && !offline) return;
    cancelActiveProbe();
    setProbingRepoKey(null);
    if (!active) {
      setDownloadError(null);
    }
    setInspection((current) =>
      current.kind === "probing" || current.kind === "rescuing"
        ? { kind: "idle" }
        : current,
    );
  }, [active, offline]);

  useEffect(() => {
    const timer = window.setTimeout(
      () =>
        setDebouncedState((current) => ({
          epoch: current.epoch + 1,
          value: rawInput,
        })),
      SEARCH_DEBOUNCE_MS,
    );
    return () => window.clearTimeout(timer);
  }, [rawInput]);

  // Abort in-flight probe/rescue requests, mark inactive so late download
  // responses never dismiss a newly opened dialog, reset auto-probe dedupe (so
  // React StrictMode remounts cleanly re-probe prefilled inputs), and clear
  // transient tokens on unmount.
  useEffect(
    () => () => {
      activeRef.current = false;
      cancelActiveProbe();
      setGatedToken(null);
    },
    [],
  );

  const parsedInput = useMemo(() => parseAddModelInput(rawInput), [rawInput]);
  const debouncedParsed = useMemo(
    () => parseAddModelInput(debouncedState.value),
    [debouncedState.value],
  );

  const rawSearchQuery =
    debouncedParsed.mode === "search" ||
    (debouncedParsed.mode === "repo" && !debouncedParsed.fromUrl)
      ? debouncedParsed.query
      : "";
  const searchQueryText = Array.from(rawSearchQuery)
    .slice(0, MAX_SEARCH_QUERY_CHARS)
    .join("");
  const showSearchList =
    inspection.kind === "idle" &&
    !(parsedInput.mode === "repo" && parsedInput.fromUrl);

  const searchQuery = useQuery({
    ...customModelSearchQueryOptions(client, tenantId, computerId, {
      format: "compatible",
      hub: "all",
      limit: 20,
      query: searchQueryText,
    }),
    enabled: active && !offline && !unsupported && showSearchList,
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
    () => rankSearchResults(searchQuery.data?.results ?? []),
    [searchQuery.data?.results],
  );

  const searchWarningKind: AddModelSearchWarningKind | undefined =
    useMemo(() => {
      if (rankedResults.length > 0) return undefined;
      const failureWarnings = (searchQuery.data?.warnings ?? []).filter(
        (warning) => warning.code !== "HUB_FALLBACK",
      );
      if (failureWarnings.length === 0) return undefined;
      return failureWarnings.some((warning) => warning.code === "RATE_LIMITED")
        ? "rate_limited"
        : "degraded";
    }, [rankedResults.length, searchQuery.data?.warnings]);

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
      if (error instanceof TeamHubError) {
        if (error.code === "LOCAL_MODEL_DISK_INSUFFICIENT") {
          setDownloadError(t(cm.blockedDiskHintSimple));
          return;
        }
        if (STRUCTURED_DOWNLOAD_ERROR_CODES.has(error.code)) {
          const detail = error.details?.find(
            (entry) => entry.field === "detail",
          )?.reason;
          setDownloadError(actionErrorCopy(error.code, t, detail));
          return;
        }
      }
      setDownloadError(t(cm.downloadFailed));
    },
    onMutate: () => setDownloadError(null),
    onSuccess: () => {
      setGatedToken(null);
      void queryClient.invalidateQueries({
        queryKey: localModelsQueryKey(tenantId, computerId),
      });
      onDownloadStarted?.();
      if (activeRef.current) {
        onClose();
      }
    },
  });

  async function runProbe(options: RunCustomModelProbeOptions) {
    if (offline) return;
    probeSeqRef.current += 1;
    probeAbortRef.current?.abort();
    const seq = probeSeqRef.current;
    const controller = new AbortController();
    probeAbortRef.current = controller;
    const isStale = () =>
      !activeRef.current ||
      probeSeqRef.current !== seq ||
      controller.signal.aborted;

    setDownloadError(null);
    if (!options.tokenValue?.trim()) {
      setGatedToken(null);
    }
    if (options.repoKey) {
      setProbingRepoKey(options.repoKey);
    } else {
      setInspection({ kind: "probing", target: options.target });
    }

    const result = await executeCustomModelProbe({
      client,
      computerId,
      onStageChange: (stage) => {
        if (!isStale()) setInspection(stage);
      },
      options,
      signal: controller.signal,
      t,
      tenantId,
      view,
    });
    if (isStale() || result.kind === "aborted") return;

    setProbingRepoKey(null);
    if (result.kind === "unsupported") {
      setGatedToken(null);
      setUnsupported(true);
      return;
    }
    if (result.kind === "auto_download") {
      downloadMutation.mutate({
        acceptedRisk: false,
        hub: result.hub,
        repoId: result.repoId,
        revision: result.revision,
        token: result.token,
        variant: result.variant,
      });
      return;
    }
    if (result.state.kind === "gated") {
      const { hub, target } = result.state;
      setGatedToken((current) =>
        current && current.hub === hub && current.target === target
          ? current
          : { hub, target, token: "", visible: false },
      );
    } else {
      setGatedToken(null);
    }
    setInspection(result.state);
  }

  // Flow B: auto-probe full Hugging Face / ModelScope URLs (or an explicit
  // prefilled retry target), never partial interactive `owner/repo` typing.
  useEffect(() => {
    if (!active || offline || searchUnsupported) return;
    const isPrefilledTarget =
      Boolean(initialInput.trim()) && debouncedState.value === initialInput;
    if (!debouncedParsed.fromUrl && !isPrefilledTarget) {
      lastAutoProbedRef.current = null;
      return;
    }
    const key = repoProbeKey(debouncedParsed);
    if (!key || !debouncedParsed.repoId) {
      lastAutoProbedRef.current = null;
      return;
    }
    if (lastAutoProbedRef.current === key) return;
    lastAutoProbedRef.current = key;
    void runProbe({
      fileName: debouncedParsed.fileName,
      hub: debouncedParsed.hub,
      revision: debouncedParsed.revision,
      target: debouncedParsed.fromUrl
        ? debouncedParsed.query
        : debouncedParsed.repoId,
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [
    active,
    debouncedParsed,
    debouncedState.epoch,
    debouncedState.value,
    initialInput,
    offline,
    searchUnsupported,
  ]);

  function handleInputChange(next: string) {
    const flushImmediately = immediateProbeOnNextChangeRef.current;
    immediateProbeOnNextChangeRef.current = false;

    const prevKey = repoProbeKey(parsedInput);
    const nextParsed = parseAddModelInput(next);
    const nextKey = repoProbeKey(nextParsed);

    setRawInput(next);
    setDownloadError(null);

    if (nextParsed.mode !== "repo") {
      cancelActiveProbe();
      setProbingRepoKey(null);
      setGatedToken(null);
      setInspection({ kind: "idle" });
      return;
    }

    if (nextKey !== prevKey) {
      cancelActiveProbe();
      setProbingRepoKey(null);
      setGatedToken(null);
      setInspection({ kind: "idle" });
    }
    if (flushImmediately) {
      setDebouncedState((current) => ({
        epoch: current.epoch + 1,
        value: next,
      }));
    }
  }

  function clearInput() {
    immediateProbeOnNextChangeRef.current = false;
    handleInputChange("");
    setDebouncedState((current) => ({ epoch: current.epoch + 1, value: "" }));
  }

  function handlePaste(pastedText: string) {
    const pasted = pastedText.trim();
    const parsed = parseAddModelInput(pasted);
    if (parsed.mode === "repo" && parsed.fromUrl) {
      // Let onChange apply the pasted URL and flush debouncedInput in one
      // batch instead of racing a probe ahead of handleInputChange.
      immediateProbeOnNextChangeRef.current = true;
    }
  }

  function handleSearchItemDownload(item: CustomModelSearchResultItem) {
    if (downloadMutation.isPending) return;
    const repoKey = `${item.hub}:${item.repo_id}`;
    void runProbe({
      autoDownloadIfGood: true,
      hub: item.hub,
      repoKey,
      target: item.repo_id,
    });
  }

  function handleSubmit(event: FormEvent) {
    event.preventDefault();
    if (offline || searchUnsupported) return;
    const key = repoProbeKey(parsedInput);
    if (key && parsedInput.repoId) {
      const target = parsedInput.fromUrl
        ? parsedInput.query
        : parsedInput.repoId;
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
        revision: parsedInput.revision,
        target,
        tokenValue: matchedGatedToken?.token.trim(),
      });
    } else {
      setDebouncedState((current) => ({
        epoch: current.epoch + 1,
        value: rawInput,
      }));
    }
  }

  function handleGatedSubmit(event: FormEvent) {
    event.preventDefault();
    const trimmedToken = gatedToken?.token.trim();
    if (inspection.kind !== "gated" || !trimmedToken) return;
    if (
      gatedToken?.hub !== inspection.hub ||
      gatedToken.target !== inspection.target
    ) {
      return;
    }
    void runProbe({
      fileName: inspection.fileName,
      hub: inspection.hub,
      revision: inspection.revision,
      target: inspection.target,
      tokenValue: trimmedToken,
    });
  }

  function updateGatedTokenValue(nextValue: string) {
    setGatedToken((current) => {
      if (current) return { ...current, token: nextValue };
      if (inspection.kind !== "gated") return null;
      return {
        hub: inspection.hub,
        target: inspection.target,
        token: nextValue,
        visible: false,
      };
    });
  }

  function toggleGatedTokenVisible() {
    setGatedToken((current) => {
      if (current) return { ...current, visible: !current.visible };
      if (inspection.kind !== "gated") return null;
      return {
        hub: inspection.hub,
        target: inspection.target,
        token: "",
        visible: true,
      };
    });
  }

  function returnToSearch() {
    cancelActiveProbe();
    setProbingRepoKey(null);
    setGatedToken(null);
    setInspection({ kind: "idle" });
    setDownloadError(null);
    if (parsedInput.mode === "repo") {
      setRawInput("");
      setDebouncedState((current) => ({
        epoch: current.epoch + 1,
        value: "",
      }));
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

  const readyExistingState: ExistingCustomModelState | undefined =
    inspection.kind === "ready" && readySelectedVariant
      ? findExistingCustomModelState(
          view,
          readySelectedVariant,
          inspection.probe.repo,
        )
      : undefined;

  function startReadyDownload() {
    if (
      downloadMutation.isPending ||
      inspection.kind !== "ready" ||
      !readySelectedVariant ||
      !readyVerdict ||
      readyExistingState
    ) {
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
    canReturnToSearch: !(parsedInput.mode === "repo" && parsedInput.fromUrl),
    clearInput,
    downloadError,
    downloading: downloadMutation.isPending,
    gatedToken,
    handleGatedSubmit,
    handleInputChange,
    handlePaste,
    handleSearchItemDownload,
    handleSubmit,
    inspection,
    parsedInput,
    probeHost,
    probingRepoKey,
    rankedResults,
    rawInput,
    readyExistingState,
    readySelectedVariant,
    readyVerdict,
    returnToSearch,
    searchError: searchQuery.isError,
    searchPending: searchQuery.isPending,
    searchQueryText,
    searchUnsupported,
    searchWarningKind,
    selectVariant,
    startReadyDownload,
    toggleGatedTokenVisible,
    updateGatedTokenValue,
  };
}
