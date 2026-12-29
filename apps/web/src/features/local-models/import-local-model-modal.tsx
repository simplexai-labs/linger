import {
  Alert02Icon,
  ArrowRight01Icon,
  Cancel01Icon,
  FileImportIcon,
  Folder01Icon,
  FolderAddIcon,
  RefreshIcon,
  Tick02Icon,
} from "@hugeicons/core-free-icons";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import {
  type FormEvent,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { AutoHeight } from "@/components/ui/auto-height";
import { Button } from "@/components/ui/button";
import { Field } from "@/components/ui/field";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { Skeleton } from "@/components/ui/skeleton";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type { Message } from "@/i18n/messages";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { getDesktopLocalModelsPicker } from "./desktop-local-models-storage";
import { localImportMessages as im } from "./local-import.messages";
import {
  basenameOfPath,
  discoverLocalImportModels,
  importLocalModel,
  localImportErrorCopy,
  manageLocalScanRoots,
  type LocalModelImportCandidate,
  type LocalModelImportDiscoverResponse,
  type LocalModelScanRoot,
} from "./local-import-queries";
import { localModelsQueryKey } from "./local-models-queries";
import { contextThousands, formatGigabytes } from "./local-models-rules";

interface ImportLocalModelModalProps {
  readonly computerId: string;
  readonly isLocalDesktop: boolean;
  readonly onClose: () => void;
  readonly tenantId: string;
}

type UnimportableReason = NonNullable<
  LocalModelImportCandidate["unimportable_reason"]
>;

const unimportableReasonCopy: Record<UnimportableReason, Message<string>> = {
  cloud_placeholder: im.unimportableCloudPlaceholder,
  extensionless_split_unsupported: im.unimportableExtensionlessSplit,
  incomplete_shards: im.unimportableIncompleteShards,
  invalid_gguf: im.unimportableInvalidGguf,
  lora_adapter: im.unimportableLoraAdapter,
  mmproj_only: im.unimportableMmprojOnly,
  permission_denied: im.unimportablePermissionDenied,
};

function unimportableLabel(
  reason: LocalModelImportCandidate["unimportable_reason"],
  t: ReturnType<typeof useT>,
): string {
  if (reason && Object.hasOwn(unimportableReasonCopy, reason)) {
    return t(unimportableReasonCopy[reason]);
  }
  return t(im.unimportableGeneric);
}

function fitTone(status: LocalModelImportCandidate["memory_status"]): string {
  switch (status) {
    case "comfortable":
      return "text-app-success";
    case "tight":
      return "text-app-warning";
    case "exceeds":
      return "text-app-danger";
    default:
      return "text-muted-foreground";
  }
}

function fitLabel(
  status: LocalModelImportCandidate["memory_status"],
  t: ReturnType<typeof useT>,
): string {
  switch (status) {
    case "comfortable":
      return t(im.fitComfortable);
    case "tight":
      return t(im.fitTight);
    case "exceeds":
      return t(im.fitExceeds);
    default:
      return t(im.fitUnknown);
  }
}

function isAbortError(error: unknown): boolean {
  return error instanceof DOMException
    ? error.name === "AbortError"
    : error instanceof Error && error.name === "AbortError";
}

export function ImportLocalModelModal({
  computerId,
  isLocalDesktop,
  onClose,
  tenantId,
}: ImportLocalModelModalProps) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const desktopPicker = useMemo(
    () => (isLocalDesktop ? getDesktopLocalModelsPicker() : null),
    [isLocalDesktop],
  );
  const hasNativePicker = Boolean(
    desktopPicker?.pickDirectory || desktopPicker?.pickModelFile,
  );

  const [discovery, setDiscovery] =
    useState<LocalModelImportDiscoverResponse | null>(null);
  const [savedRoots, setSavedRoots] = useState<readonly LocalModelScanRoot[]>(
    [],
  );
  const [scanning, setScanning] = useState(true);
  const [scanError, setScanError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [importedIds, setImportedIds] = useState<ReadonlySet<string>>(
    () => new Set(),
  );
  const [selectedMmproj, setSelectedMmproj] = useState<Record<string, string>>(
    {},
  );
  const [importingKey, setImportingKey] = useState<string | null>(null);
  const [manualOpen, setManualOpen] = useState(() => !hasNativePicker);
  const [manualMode, setManualMode] = useState<"file" | "folder">("file");
  const [manualFilePath, setManualFilePath] = useState("");
  const [manualFolderPath, setManualFolderPath] = useState("");

  const mountedRef = useRef(true);
  const scanAbortRef = useRef<AbortController | null>(null);

  const runScan = useCallback(async () => {
    if (!mountedRef.current) return;
    scanAbortRef.current?.abort();
    const controller = new AbortController();
    scanAbortRef.current = controller;
    setScanning(true);
    setScanError(null);
    try {
      const [discoverRes, rootsRes] = await Promise.all([
        discoverLocalImportModels(
          client,
          tenantId,
          computerId,
          {
            include_saved_roots: true,
            include_tier1: true,
            mode: "auto",
          },
          controller.signal,
        ),
        manageLocalScanRoots(
          client,
          tenantId,
          computerId,
          { op: "list" },
          controller.signal,
        ).catch(() => null),
      ]);
      if (!mountedRef.current || controller.signal.aborted) return;
      setDiscovery(discoverRes);
      if (rootsRes) setSavedRoots(rootsRes.roots);
    } catch (error) {
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        isAbortError(error)
      ) {
        return;
      }
      setScanError(
        error instanceof TeamHubError
          ? localImportErrorCopy(error.code, t)
          : t(im.errorFailed),
      );
    } finally {
      if (mountedRef.current && !controller.signal.aborted) {
        setScanning(false);
      }
    }
  }, [client, computerId, t, tenantId]);

  useEffect(() => {
    mountedRef.current = true;
    void runScan();
    return () => {
      mountedRef.current = false;
      scanAbortRef.current?.abort();
    };
  }, [runScan]);

  const importMutation = useMutation({
    mutationFn: (input: {
      candidateId?: string;
      displayName?: string;
      mmprojPath?: string;
      primaryPath: string;
      sourceLabel?: string;
      sourceTool?: string;
    }) =>
      importLocalModel(client, tenantId, computerId, {
        ...(input.displayName ? { display_name: input.displayName } : {}),
        ...(input.mmprojPath ? { mmproj_path: input.mmprojPath } : {}),
        primary_path: input.primaryPath,
        ...(input.sourceLabel ? { source_label: input.sourceLabel } : {}),
        ...(input.sourceTool ? { source_tool: input.sourceTool } : {}),
      }),
    onError: (error) => {
      setImportingKey(null);
      setActionError(
        error instanceof TeamHubError
          ? localImportErrorCopy(error.code, t)
          : t(im.errorFailed),
      );
    },
    onMutate: (input) => {
      setActionError(null);
      setImportingKey(input.candidateId ?? input.primaryPath);
    },
    onSuccess: (_response, input) => {
      if (mountedRef.current) {
        setImportingKey(null);
        if (input.candidateId) {
          setImportedIds((prev) => new Set(prev).add(input.candidateId!));
        } else {
          setManualFilePath("");
        }
      }
      void queryClient.invalidateQueries({
        queryKey: localModelsQueryKey(tenantId, computerId),
      });
      if (!input.candidateId && mountedRef.current) {
        void runScan();
      }
    },
  });

  const rootsMutation = useMutation({
    mutationFn: (input: { op: "add" | "remove"; path: string }) =>
      manageLocalScanRoots(client, tenantId, computerId, input),
    onError: (error) => {
      setActionError(
        error instanceof TeamHubError
          ? localImportErrorCopy(error.code, t)
          : t(im.errorFailed),
      );
    },
    onMutate: () => {
      setActionError(null);
    },
    onSuccess: (response, input) => {
      if (!mountedRef.current) return;
      setSavedRoots(response.roots);
      if (input.op === "add") {
        setManualFolderPath("");
      }
      void runScan();
    },
  });

  async function handlePickDirectory() {
    if (!desktopPicker?.pickDirectory) return;
    setActionError(null);
    try {
      const picked = await desktopPicker.pickDirectory();
      if (!picked.ok) {
        if (picked.code !== "CANCELLED") {
          setActionError(t(im.pickerFailed));
        }
        return;
      }
      rootsMutation.mutate({ op: "add", path: picked.path });
    } catch {
      setActionError(t(im.pickerFailed));
    }
  }

  async function handlePickModelFile() {
    if (!desktopPicker?.pickModelFile) return;
    setActionError(null);
    try {
      const picked = await desktopPicker.pickModelFile();
      if (!picked.ok) {
        if (picked.code !== "CANCELLED") {
          setActionError(t(im.pickerFailed));
        }
        return;
      }
      importMutation.mutate({
        primaryPath: picked.path,
        sourceTool: "manual",
      });
    } catch {
      setActionError(t(im.pickerFailed));
    }
  }

  function handleManualFileSubmit(event: FormEvent) {
    event.preventDefault();
    const trimmed = manualFilePath.trim();
    if (!trimmed) return;
    importMutation.mutate({
      primaryPath: trimmed,
      sourceTool: "manual",
    });
  }

  function handleManualFolderSubmit(event: FormEvent) {
    event.preventDefault();
    const trimmed = manualFolderPath.trim();
    if (!trimmed) return;
    rootsMutation.mutate({ op: "add", path: trimmed });
  }

  function mmprojValueFor(candidate: LocalModelImportCandidate): string {
    if (Object.hasOwn(selectedMmproj, candidate.candidate_id)) {
      return selectedMmproj[candidate.candidate_id] ?? "";
    }
    return candidate.mmproj_path ?? "";
  }

  const busy = importMutation.isPending || rootsMutation.isPending;
  const candidates = discovery?.candidates ?? [];
  const sources = discovery?.sources ?? [];

  return (
    <ModalDialog
      closeOnBackdrop
      description={t(im.modalDescription)}
      headerActions={
        <Button
          aria-label={t(im.rescan)}
          disabled={scanning || busy}
          onClick={() => void runScan()}
          size="compact"
          tone="ghost"
        >
          <Icon
            className={scanning ? "animate-spin" : undefined}
            icon={RefreshIcon}
            size={14}
          />
          <span className="hidden sm:inline">{t(im.rescan)}</span>
        </Button>
      }
      onClose={onClose}
      size="md"
      title={t(im.modalTitle)}
    >
      <div className="flex flex-col gap-4 px-5 py-4" data-import-local-modal="">
        {actionError ? (
          <FormFeedback tone="danger">{actionError}</FormFeedback>
        ) : null}

        {scanError ? (
          <FormFeedback tone="danger">{scanError}</FormFeedback>
        ) : null}

        {sources.length > 0 ? (
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="sr-only">{t(im.sourcesLabel)}</span>
            {sources.map((source) => (
              <span
                className={cn(
                  "inline-flex items-center gap-1 rounded-full px-2.5 py-0.5 text-xs",
                  source.found && source.candidate_count > 0
                    ? "bg-muted/80 font-medium text-foreground"
                    : "bg-muted/35 text-muted-foreground/75",
                )}
                key={source.kind}
              >
                {source.candidate_count > 0
                  ? t(im.sourceCount, {
                      count: source.candidate_count,
                      label: source.label,
                    })
                  : source.label}
              </span>
            ))}
          </div>
        ) : null}

        {discovery?.truncated ? (
          <div
            className="flex items-start gap-2 rounded-xl bg-[var(--app-status-warning-surface)]/70 px-3 py-2 text-xs text-app-warning"
            role="status"
          >
            <Icon className="mt-0.5 shrink-0" icon={Alert02Icon} size={14} />
            <span>{t(im.truncatedWarning)}</span>
          </div>
        ) : null}

        {discovery && discovery.warnings.length > 0 ? (
          <div className="rounded-xl bg-muted/45 px-3 py-2 text-xs text-muted-foreground">
            <p className="font-medium text-foreground/85">
              {t(im.warningsHeading)}
            </p>
            <ul className="mt-1 list-disc space-y-0.5 pl-4">
              {discovery.warnings.slice(0, 3).map((warning) => (
                <li key={`${warning.code}:${warning.path}`}>
                  {warning.detail || warning.code}
                  {warning.path ? ` (${warning.path})` : ""}
                </li>
              ))}
            </ul>
          </div>
        ) : null}

        {/* Tier 1 discovered weights */}
        <section aria-label={t(im.discoveredHeading)} className="space-y-2">
          <div className="flex items-center justify-between px-0.5">
            <h3 className="text-xs font-medium text-muted-foreground">
              {t(im.discoveredHeading)}
            </h3>
          </div>

          {scanning && !discovery ? (
            <div
              aria-busy="true"
              className="space-y-2 rounded-2xl border border-border/60 bg-muted/20 p-3"
              role="status"
            >
              <span className="sr-only">{t(im.scanning)}</span>
              {[0, 1, 2].map((index) => (
                <div
                  className="flex items-center justify-between gap-3 py-1.5"
                  key={index}
                >
                  <div className="min-w-0 flex-1 space-y-1.5">
                    <Skeleton className="h-4 w-44" />
                    <Skeleton className="h-3 w-60" />
                  </div>
                  <Skeleton className="h-7 w-16 rounded-full" />
                </div>
              ))}
            </div>
          ) : candidates.length === 0 ? (
            <div className="rounded-2xl border border-dashed border-border/70 bg-muted/20 px-4 py-6 text-center">
              <p className="text-sm font-medium text-foreground">
                {t(im.noDiscoveredTitle)}
              </p>
              <p className="mt-1 text-xs text-muted-foreground">
                {t(im.noDiscoveredBody)}
              </p>
            </div>
          ) : (
            <div className="max-h-80 divide-y divide-border/50 overflow-y-auto rounded-2xl border border-border/60 bg-card">
              {candidates.map((candidate) => {
                const alreadyImported =
                  candidate.already_managed ||
                  importedIds.has(candidate.candidate_id);
                const isImporting = importingKey === candidate.candidate_id;
                const ctxK = candidate.gguf_meta?.n_ctx_train
                  ? contextThousands(candidate.gguf_meta.n_ctx_train)
                  : undefined;
                const metaParts: string[] = [];
                if (candidate.quant) metaParts.push(candidate.quant);
                if (candidate.gguf_meta?.architecture) {
                  metaParts.push(
                    candidate.gguf_meta.moe
                      ? `${candidate.gguf_meta.architecture} · ${t(im.badgeMoe)}`
                      : candidate.gguf_meta.architecture,
                  );
                }
                metaParts.push(formatGigabytes(candidate.weights_bytes, t));
                if (ctxK !== undefined) {
                  metaParts.push(t(im.contextK, { thousands: ctxK }));
                }
                if (candidate.sharded) {
                  metaParts.push(
                    t(im.shardCount, { count: candidate.shard_count }),
                  );
                }
                const mmprojValue = mmprojValueFor(candidate);

                return (
                  <div
                    className="flex flex-col gap-2 px-3.5 py-3"
                    data-import-candidate={candidate.candidate_id}
                    key={candidate.candidate_id}
                  >
                    <div className="flex items-start justify-between gap-3">
                      <div className="min-w-0 flex-1">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="truncate text-sm font-medium text-foreground">
                            {candidate.display_name}
                          </span>
                          <span className="inline-flex h-5 shrink-0 items-center rounded-full bg-muted/80 px-2 text-[11px] font-medium text-muted-foreground">
                            {candidate.source_label}
                          </span>
                        </div>
                        <p className="mt-0.5 text-xs leading-relaxed tabular-nums text-muted-foreground">
                          {metaParts.map((part, partIndex) => (
                            <span key={`${part}-${partIndex}`}>
                              <span className="whitespace-nowrap">
                                {part}
                                <span
                                  aria-hidden
                                  className="text-muted-foreground/60"
                                >
                                  {"\u00a0·"}
                                </span>
                              </span>{" "}
                            </span>
                          ))}
                          <span
                            className={cn(
                              "font-medium whitespace-nowrap",
                              fitTone(candidate.memory_status),
                            )}
                          >
                            {fitLabel(candidate.memory_status, t)}
                          </span>
                        </p>
                      </div>
                      <div className="shrink-0">
                        {alreadyImported ? (
                          <span className="inline-flex h-7 items-center gap-1 rounded-full bg-muted/70 px-2.5 text-xs font-medium text-muted-foreground">
                            <Icon icon={Tick02Icon} size={13} />
                            {t(im.badgeImported)}
                          </span>
                        ) : !candidate.importable ? (
                          <span className="inline-flex items-center gap-1 text-xs font-medium text-app-warning">
                            <Icon icon={Alert02Icon} size={13} />
                            {candidate.missing_shards.length > 0
                              ? t(im.missingShardsSummary, {
                                  count: candidate.missing_shards.length,
                                })
                              : unimportableLabel(
                                  candidate.unimportable_reason,
                                  t,
                                )}
                          </span>
                        ) : (
                          <Button
                            disabled={busy}
                            loading={isImporting}
                            onClick={() =>
                              importMutation.mutate({
                                candidateId: candidate.candidate_id,
                                displayName: candidate.display_name
                                  .trim()
                                  .slice(0, 120),
                                ...(mmprojValue
                                  ? { mmprojPath: mmprojValue }
                                  : {}),
                                primaryPath: candidate.primary_path,
                                sourceLabel: candidate.source_label,
                                sourceTool: candidate.source_kind,
                              })
                            }
                            size="compact"
                            tone="primary"
                          >
                            {isImporting
                              ? t(im.actionImporting)
                              : t(im.actionImport)}
                          </Button>
                        )}
                      </div>
                    </div>

                    {candidate.importable &&
                    !alreadyImported &&
                    candidate.mmproj_candidates.length > 0 ? (
                      <label className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                        <span className="shrink-0">
                          {t(im.mmprojSelectLabel)}
                        </span>
                        <select
                          aria-label={t(im.mmprojSelectLabel)}
                          className="min-w-0 flex-1 truncate rounded-lg border border-border/70 bg-background py-1 pr-7 pl-2.5 text-xs text-foreground focus:outline-none focus:ring-2 focus:ring-ring"
                          disabled={busy}
                          onChange={(event) =>
                            setSelectedMmproj((prev) => ({
                              ...prev,
                              [candidate.candidate_id]: event.target.value,
                            }))
                          }
                          value={mmprojValue}
                        >
                          <option value="">{t(im.mmprojNoneOption)}</option>
                          {candidate.mmproj_candidates.map((mmproj) => {
                            const fileName = basenameOfPath(mmproj.path);
                            return (
                              <option key={mmproj.path} value={mmproj.path}>
                                {mmproj.recommended
                                  ? t(im.mmprojRecommendedOption, {
                                      name: fileName,
                                    })
                                  : fileName}
                              </option>
                            );
                          })}
                        </select>
                      </label>
                    ) : null}
                  </div>
                );
              })}
            </div>
          )}
        </section>

        {/* Saved custom scan folders */}
        {savedRoots.length > 0 ? (
          <div className="space-y-1.5">
            <p className="px-0.5 text-xs font-medium text-muted-foreground">
              {t(im.savedFoldersLabel)}
            </p>
            <div className="flex flex-wrap gap-1.5">
              {savedRoots.map((root) => (
                <span
                  className={cn(
                    "inline-flex max-w-full items-center gap-1.5 rounded-full border border-border/60 bg-muted/40 py-0.5 pr-1 pl-2.5 text-xs text-foreground",
                    !root.exists && "border-app-warning/40 text-app-warning",
                  )}
                  key={root.canonical_key}
                  title={root.path}
                >
                  <Icon
                    className="shrink-0 text-muted-foreground"
                    icon={Folder01Icon}
                    size={12}
                  />
                  <span className="max-w-48 truncate">
                    {basenameOfPath(root.path)}
                  </span>
                  {!root.exists ? (
                    <span className="text-[11px] text-app-warning">
                      ({t(im.savedFolderMissing)})
                    </span>
                  ) : null}
                  <button
                    aria-label={t(im.removeFolderAria, { path: root.path })}
                    className="grid size-4 shrink-0 place-items-center rounded-full text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:opacity-40"
                    data-voice-risk="never"
                    disabled={busy}
                    onClick={() =>
                      rootsMutation.mutate({ op: "remove", path: root.path })
                    }
                    type="button"
                  >
                    <Icon icon={Cancel01Icon} size={11} />
                  </button>
                </span>
              ))}
            </div>
          </div>
        ) : null}

        {/* Tier 2 native Desktop pickers */}
        {hasNativePicker ? (
          <div className="flex flex-wrap items-center gap-2 pt-0.5">
            {desktopPicker?.pickDirectory ? (
              <Button
                disabled={busy}
                onClick={() => void handlePickDirectory()}
                size="compact"
                tone="secondary"
              >
                <Icon icon={FolderAddIcon} size={14} />
                {t(im.addFolderAction)}
              </Button>
            ) : null}
            {desktopPicker?.pickModelFile ? (
              <Button
                disabled={busy}
                onClick={() => void handlePickModelFile()}
                size="compact"
                tone="secondary"
              >
                <Icon icon={FileImportIcon} size={14} />
                {t(im.chooseFileAction)}
              </Button>
            ) : null}
          </div>
        ) : null}

        {/* Manual path fallback (auto-expanded when native pickers unavailable) */}
        <div className="border-t border-border/50 pt-3">
          {hasNativePicker ? (
            <button
              aria-expanded={manualOpen}
              className="flex items-center gap-1 rounded-md text-xs font-medium text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              onClick={() => setManualOpen((open) => !open)}
              type="button"
            >
              <Icon
                className={cn(
                  "transition-transform duration-150 motion-reduce:transition-none",
                  manualOpen && "rotate-90",
                )}
                icon={ArrowRight01Icon}
                size={13}
              />
              {t(im.manualToggleLabel)}
            </button>
          ) : (
            <p className="text-xs font-medium text-muted-foreground">
              {t(im.manualToggleLabel)}
            </p>
          )}

          <AutoHeight open={!hasNativePicker || manualOpen}>
            <div className="mt-2.5 space-y-2.5 rounded-2xl bg-muted/35 p-3">
              <div className="inline-flex rounded-lg bg-muted p-0.5 text-xs">
                <button
                  className={cn(
                    "rounded-md px-2.5 py-1 font-medium transition-colors",
                    manualMode === "file"
                      ? "bg-background text-foreground shadow-xs"
                      : "text-muted-foreground hover:text-foreground",
                  )}
                  onClick={() => setManualMode("file")}
                  type="button"
                >
                  {t(im.manualFileTab)}
                </button>
                <button
                  className={cn(
                    "rounded-md px-2.5 py-1 font-medium transition-colors",
                    manualMode === "folder"
                      ? "bg-background text-foreground shadow-xs"
                      : "text-muted-foreground hover:text-foreground",
                  )}
                  onClick={() => setManualMode("folder")}
                  type="button"
                >
                  {t(im.manualFolderTab)}
                </button>
              </div>

              {manualMode === "file" ? (
                <form
                  className="flex flex-col gap-2 sm:flex-row sm:items-end"
                  onSubmit={handleManualFileSubmit}
                >
                  <Field
                    className="min-w-0 flex-1"
                    data-manual-gguf-path-input=""
                    disabled={busy}
                    label={t(im.manualFileLabel)}
                    onChange={(event) => setManualFilePath(event.target.value)}
                    placeholder={t(im.manualFilePlaceholder)}
                    value={manualFilePath}
                  />
                  <Button
                    className="shrink-0"
                    data-manual-import-submit=""
                    disabled={busy || manualFilePath.trim().length === 0}
                    loading={
                      importMutation.isPending &&
                      importingKey === manualFilePath.trim()
                    }
                    size="compact"
                    tone="primary"
                    type="submit"
                  >
                    {t(im.manualFileSubmit)}
                  </Button>
                </form>
              ) : (
                <form
                  className="flex flex-col gap-2 sm:flex-row sm:items-end"
                  onSubmit={handleManualFolderSubmit}
                >
                  <Field
                    className="min-w-0 flex-1"
                    data-manual-folder-path-input=""
                    disabled={busy}
                    label={t(im.manualFolderLabel)}
                    onChange={(event) =>
                      setManualFolderPath(event.target.value)
                    }
                    placeholder={t(im.manualFolderPlaceholder)}
                    value={manualFolderPath}
                  />
                  <Button
                    className="shrink-0"
                    data-manual-folder-submit=""
                    disabled={busy || manualFolderPath.trim().length === 0}
                    loading={rootsMutation.isPending}
                    size="compact"
                    tone="secondary"
                    type="submit"
                  >
                    {t(im.manualFolderSubmit)}
                  </Button>
                </form>
              )}
            </div>
          </AutoHeight>
        </div>

        <p className="text-xs text-muted-foreground/85">
          {t(im.zeroCopyFootnote)}
        </p>
      </div>
    </ModalDialog>
  );
}
