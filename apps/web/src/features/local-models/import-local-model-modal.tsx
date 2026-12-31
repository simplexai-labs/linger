import {
  Alert02Icon,
  Cancel01Icon,
  FileImportIcon,
  Folder01Icon,
  FolderAddIcon,
  RefreshIcon,
  Tick02Icon,
} from "@hugeicons/core-free-icons";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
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
import { ModelBrandIcon } from "./local-model-brand-icon";
import { localModelsQueryKey } from "./local-models-queries";
import { formatGigabytes } from "./local-models-rules";

export interface ImportLocalModelPanelProps {
  readonly computerId: string;
  readonly isLocalDesktop: boolean;
  readonly onImportedCountChange?: (count: number) => void;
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

function isAbortError(error: unknown): boolean {
  return error instanceof DOMException
    ? error.name === "AbortError"
    : error instanceof Error && error.name === "AbortError";
}

export function ImportLocalModelPanel({
  computerId,
  isLocalDesktop,
  onImportedCountChange,
  tenantId,
}: ImportLocalModelPanelProps) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const desktopPicker = useMemo(
    () => (isLocalDesktop ? getDesktopLocalModelsPicker() : null),
    [isLocalDesktop],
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
  const [directImportedCount, setDirectImportedCount] = useState(0);
  useEffect(() => {
    onImportedCountChange?.(importedIds.size + directImportedCount);
  }, [directImportedCount, importedIds.size, onImportedCountChange]);
  const [importingKey, setImportingKey] = useState<string | null>(null);
  const [pickerBusy, setPickerBusy] = useState(false);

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
          setDirectImportedCount((count) => count + 1);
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
    onSuccess: (response) => {
      if (!mountedRef.current) return;
      setSavedRoots(response.roots);
      void runScan();
    },
  });

  async function handlePickDirectory() {
    if (!desktopPicker?.pickDirectory || pickerBusy) return;
    setActionError(null);
    setPickerBusy(true);
    try {
      const picked = await desktopPicker.pickDirectory();
      if (!mountedRef.current) return;
      if (!picked.ok) {
        if (picked.code !== "CANCELLED") {
          setActionError(t(im.pickerFailed));
        }
        return;
      }
      rootsMutation.mutate({ op: "add", path: picked.path });
    } catch {
      if (mountedRef.current) {
        setActionError(t(im.pickerFailed));
      }
    } finally {
      if (mountedRef.current) {
        setPickerBusy(false);
      }
    }
  }

  async function handlePickModelFile() {
    if (!desktopPicker?.pickModelFile || pickerBusy) return;
    setActionError(null);
    setPickerBusy(true);
    try {
      const picked = await desktopPicker.pickModelFile();
      if (!mountedRef.current) return;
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
      if (mountedRef.current) {
        setActionError(t(im.pickerFailed));
      }
    } finally {
      if (mountedRef.current) {
        setPickerBusy(false);
      }
    }
  }

  const busy =
    importMutation.isPending || rootsMutation.isPending || pickerBusy;
  const hasDesktopPicker = Boolean(
    desktopPicker?.pickModelFile || desktopPicker?.pickDirectory,
  );
  const candidates = discovery?.candidates ?? [];

  return (
    <div className="flex flex-col gap-4" data-import-local-modal="">
      {actionError ? (
        <FormFeedback tone="danger">{actionError}</FormFeedback>
      ) : null}

      {scanError ? (
        <FormFeedback tone="danger">{scanError}</FormFeedback>
      ) : null}

      <section aria-label={t(im.foundOnThisComputer)} className="space-y-2">
        {scanning && !discovery ? (
          <div
            aria-busy="true"
            className="flex flex-col items-center justify-center rounded-2xl border border-border/60 bg-muted/15 px-4 py-8 text-center"
            role="status"
          >
            <Icon
              className="animate-spin text-muted-foreground"
              icon={RefreshIcon}
              size={16}
            />
            <p className="mt-2.5 text-sm font-medium text-foreground">
              {t(im.lookingForModels)}
            </p>
            <p className="mt-1 text-xs text-muted-foreground">
              {t(im.lookingForModelsHint)}
            </p>
          </div>
        ) : (
          <>
            <div className="flex items-center justify-between px-0.5">
              <h3 className="text-xs font-medium text-muted-foreground">
                {t(im.foundOnThisComputer)}
              </h3>
              <button
                aria-label={t(im.rescan)}
                className="inline-flex size-6 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-muted/70 hover:text-foreground disabled:opacity-40"
                disabled={scanning || busy}
                onClick={() => void runScan()}
                title={t(im.rescan)}
                type="button"
              >
                <Icon
                  className={scanning ? "animate-spin" : undefined}
                  icon={RefreshIcon}
                  size={14}
                />
              </button>
            </div>

            {candidates.length === 0 ? (
              discovery !== null || (!scanError && !actionError) ? (
                <div className="rounded-2xl border border-dashed border-border/70 bg-muted/20 px-4 py-6 text-center">
                  <p className="text-sm font-medium text-foreground">
                    {t(im.noDiscoveredTitle)}
                  </p>
                  <p className="mt-1 text-xs text-muted-foreground">
                    {t(
                      hasDesktopPicker
                        ? im.noDiscoveredBody
                        : im.noDiscoveredRemoteBody,
                    )}
                  </p>
                </div>
              ) : null
            ) : (
              <div className="max-h-72 divide-y divide-border/50 overflow-y-auto rounded-2xl border border-border/60 bg-card">
                {candidates.map((candidate) => {
                  const alreadyImported =
                    candidate.already_managed ||
                    importedIds.has(candidate.candidate_id);
                  const isImporting = importingKey === candidate.candidate_id;
                  const sizeLabel = formatGigabytes(candidate.weights_bytes, t);
                  const missingText =
                    candidate.missing_shards.length > 0
                      ? t(im.missingFilesOfTotal, {
                          missing: candidate.missing_shards.length,
                          total: candidate.shard_count,
                        })
                      : unimportableLabel(candidate.unimportable_reason, t);

                  return (
                    <div
                      className="flex items-center gap-3 px-3.5 py-3"
                      data-import-candidate={candidate.candidate_id}
                      key={candidate.candidate_id}
                    >
                      <ModelBrandIcon
                        model={{
                          id: candidate.suggested_model_id,
                          name: candidate.display_name,
                        }}
                        muted={!candidate.importable}
                      />
                      <div className="min-w-0 flex-1">
                        <span className="block truncate text-sm font-medium text-foreground">
                          {candidate.display_name}
                        </span>
                        <p className="mt-0.5 truncate text-xs tabular-nums text-muted-foreground">
                          {!candidate.importable ? (
                            <span className="inline-flex items-center gap-1 font-medium text-app-warning">
                              <Icon icon={Alert02Icon} size={14} />
                              {missingText}
                            </span>
                          ) : (
                            `${candidate.source_label} · ${sizeLabel}`
                          )}
                        </p>
                      </div>
                      <div className="shrink-0">
                        {alreadyImported ? (
                          <span className="inline-flex h-7 items-center gap-1 rounded-full bg-muted/70 px-2.5 text-xs font-medium text-muted-foreground">
                            <Icon icon={Tick02Icon} size={14} />
                            {t(im.badgeAdded)}
                          </span>
                        ) : !candidate.importable ? null : (
                          <Button
                            disabled={busy}
                            loading={isImporting}
                            onClick={() =>
                              importMutation.mutate({
                                candidateId: candidate.candidate_id,
                                displayName: candidate.display_name
                                  .trim()
                                  .slice(0, 120),
                                ...(candidate.mmproj_path
                                  ? { mmprojPath: candidate.mmproj_path }
                                  : {}),
                                primaryPath: candidate.primary_path,
                                sourceLabel: candidate.source_label,
                                sourceTool: candidate.source_kind,
                              })
                            }
                            size="compact"
                            tone="secondary"
                          >
                            {isImporting ? t(im.actionAdding) : t(im.actionAdd)}
                          </Button>
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </>
        )}
      </section>

      {savedRoots.length > 0 ? (
        <div className="flex flex-wrap gap-1.5">
          {savedRoots.map((root) => (
            <span
              className={cn(
                "inline-flex max-w-full items-center gap-1.5 rounded-full border border-border/60 bg-muted/40 py-0.5 pr-1 pl-2.5 text-xs text-foreground",
                !root.exists && "border-app-warning/40 text-app-warning",
              )}
              key={root.canonical_key}
              title={
                root.exists
                  ? root.path
                  : t(im.folderMissingSuffix, { path: root.path })
              }
            >
              <Icon
                className={cn(
                  "shrink-0",
                  root.exists ? "text-muted-foreground" : "text-app-warning",
                )}
                icon={root.exists ? Folder01Icon : Alert02Icon}
                size={14}
              />
              <span className="max-w-48 truncate">
                {basenameOfPath(root.path)}
              </span>
              <button
                aria-label={t(im.removeFolderAria, { path: root.path })}
                className="grid size-4 shrink-0 place-items-center rounded-full text-muted-foreground transition-colors hover:bg-muted hover:text-foreground disabled:opacity-40"
                data-voice-risk="never"
                disabled={scanning || busy}
                onClick={() =>
                  rootsMutation.mutate({ op: "remove", path: root.path })
                }
                type="button"
              >
                <Icon icon={Cancel01Icon} size={14} />
              </button>
            </span>
          ))}
        </div>
      ) : null}

      {desktopPicker?.pickModelFile || desktopPicker?.pickDirectory ? (
        <div className="space-y-2">
          {!scanning || discovery ? (
            <p className="px-0.5 text-xs text-muted-foreground">
              {t(im.notListed)}
            </p>
          ) : null}
          <div className="flex flex-wrap items-center gap-2">
            {desktopPicker?.pickModelFile ? (
              <Button
                disabled={busy}
                onClick={() => void handlePickModelFile()}
                size="compact"
                tone="secondary"
              >
                <Icon icon={FileImportIcon} size={14} />
                {t(im.chooseFileSimpleAction)}
              </Button>
            ) : null}
            {desktopPicker?.pickDirectory ? (
              <Button
                disabled={busy}
                onClick={() => void handlePickDirectory()}
                size="compact"
                tone="secondary"
              >
                <Icon icon={FolderAddIcon} size={14} />
                {t(im.chooseFolderAction)}
              </Button>
            ) : null}
          </div>
        </div>
      ) : null}

      <p className="text-xs text-muted-foreground/85">{t(im.filesStayNote)}</p>
    </div>
  );
}
