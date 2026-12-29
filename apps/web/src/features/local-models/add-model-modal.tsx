import {
  ArrowLeft01Icon,
  Cancel01Icon,
  Download01Icon,
  LaptopIcon,
  Link01Icon,
  Search01Icon,
  ViewIcon,
  ViewOffSlashIcon,
} from "@hugeicons/core-free-icons";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { Skeleton } from "@/components/ui/skeleton";
import { settingsCardClassName } from "@/features/settings/settings-ui";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { AddModelSearchResults } from "./add-model-search-results";
import { customModelsMessages as cm } from "./custom-models.messages";
import type { CustomModelHub } from "./custom-models-queries";
import { ImportLocalModelPanel } from "./import-local-model-modal";
import type { LocalModelsView } from "./local-models-queries";
import { ProbeGuardrailCard } from "./probe-guardrail-card";
import { useAddModelFlow } from "./use-add-model-flow";

export type AddModelTab = "download" | "local";

export interface AddModelModalProps {
  /** Whether the Computer supports zero-copy local GGUF import. */
  readonly canImportLocal?: boolean;
  /** Optional prefilled URL or repo ID (for example when retrying an auth-failed download). */
  readonly initialInput?: string;
  /** Optional starting tab ("download" by default). */
  readonly initialTab?: AddModelTab;
  /** Whether this browser session is Linger Desktop on the selected Computer. */
  readonly isLocalDesktop?: boolean;
  readonly offline: boolean;
  readonly onClose: () => void;
  readonly onDownloadStarted?: () => void;
  readonly tenantId: string;
  readonly view: LocalModelsView;
}

function hubDisplayName(
  hub: CustomModelHub | undefined,
  t: ReturnType<typeof useT>,
): string {
  return hub === "modelscope" ? t(cm.hubModelScope) : t(cm.hubHuggingFace);
}

/**
 * Unified two-tab Add model modal:
 * - Download: search or paste a Hugging Face / ModelScope link with hardware fit guardrails
 * - From this computer: auto-scan local GGUF models, zero-copy Add, or native file/folder picker
 */
export function AddModelModal({
  canImportLocal = true,
  initialInput,
  initialTab = "download",
  isLocalDesktop = false,
  offline,
  onClose,
  onDownloadStarted,
  tenantId,
  view,
}: AddModelModalProps) {
  const t = useT();
  const [tab, setTab] = useState<AddModelTab>(
    initialInput ? "download" : canImportLocal ? initialTab : "download",
  );
  const [localAddedCount, setLocalAddedCount] = useState(0);

  const flow = useAddModelFlow({
    initialInput,
    offline,
    onClose,
    onDownloadStarted,
    tenantId,
    view,
  });

  const inDetailView =
    tab === "download" &&
    (flow.inspection.kind === "ready" || flow.inspection.kind === "gated");

  const backToSearchButton = flow.canReturnToSearch ? (
    <button
      className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground hover:text-foreground"
      onClick={flow.returnToSearch}
      type="button"
    >
      <Icon icon={ArrowLeft01Icon} size={13} />
      {t(cm.backToSearch)}
    </button>
  ) : null;

  return (
    <ModalDialog
      closeOnBackdrop
      footer={
        tab === "local" && localAddedCount > 0 ? (
          <Button onClick={onClose} size="compact" tone="primary">
            {t(cm.doneAction)}
          </Button>
        ) : undefined
      }
      onClose={onClose}
      size="md"
      title={t(cm.addModelTitle)}
    >
      <div className="space-y-4 px-5 pb-5 pt-1">
        {!inDetailView && canImportLocal ? (
          <div
            aria-label={t(cm.addTabsLabel)}
            className="grid grid-cols-2 gap-1 rounded-xl bg-muted/75 p-1"
            role="tablist"
          >
            <button
              aria-selected={tab === "download"}
              className={cn(
                "inline-flex h-8 items-center justify-center gap-1.5 rounded-lg px-3 text-xs font-medium transition-colors",
                tab === "download"
                  ? "bg-background text-foreground shadow-xs"
                  : "text-muted-foreground hover:text-foreground",
              )}
              data-add-model-tab="download"
              onClick={() => setTab("download")}
              role="tab"
              type="button"
            >
              <Icon icon={Download01Icon} size={14} />
              {t(cm.tabDownload)}
            </button>
            <button
              aria-selected={tab === "local"}
              className={cn(
                "inline-flex h-8 items-center justify-center gap-1.5 rounded-lg px-3 text-xs font-medium transition-colors",
                tab === "local"
                  ? "bg-background text-foreground shadow-xs"
                  : "text-muted-foreground hover:text-foreground",
              )}
              data-add-model-tab="local"
              onClick={() => setTab("local")}
              role="tab"
              type="button"
            >
              <Icon icon={LaptopIcon} size={14} />
              {t(cm.tabFromComputer)}
            </button>
          </div>
        ) : null}

        {tab === "local" && canImportLocal ? (
          offline ? (
            <FormFeedback tone="info">{t(cm.offlineNotice)}</FormFeedback>
          ) : (
            <ImportLocalModelPanel
              computerId={view.computer.computer_id}
              isLocalDesktop={isLocalDesktop}
              onImportedCountChange={setLocalAddedCount}
              tenantId={tenantId}
            />
          )
        ) : (
          <>
            <form onSubmit={flow.handleSubmit}>
              <div className="relative flex items-center">
                <span
                  aria-hidden
                  className="pointer-events-none absolute left-3 text-muted-foreground"
                >
                  <Icon
                    icon={
                      flow.parsedInput.mode === "repo"
                        ? Link01Icon
                        : Search01Icon
                    }
                    size={15}
                  />
                </span>
                <input
                  aria-label={t(cm.inputLabel)}
                  className="h-10 w-full rounded-xl border border-[var(--app-field-border)] bg-[var(--app-field-surface)] pl-9 pr-9 text-sm text-foreground placeholder:text-muted-foreground/75 transition-colors hover:border-[var(--app-field-border-hover)] focus:border-[var(--app-field-focus)] focus:outline-none"
                  data-autofocus=""
                  disabled={offline || flow.searchUnsupported}
                  onChange={(event) =>
                    flow.handleInputChange(event.target.value)
                  }
                  onPaste={(event) =>
                    flow.handlePaste(event.clipboardData.getData("text"))
                  }
                  placeholder={t(cm.inputPlaceholder)}
                  type="text"
                  value={flow.rawInput}
                />
                {flow.rawInput ? (
                  <button
                    aria-label={t(cm.clearInput)}
                    className="absolute right-2 inline-flex size-6 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-muted/70 hover:text-foreground"
                    onClick={flow.clearInput}
                    type="button"
                  >
                    <Icon icon={Cancel01Icon} size={13} />
                  </button>
                ) : null}
              </div>
            </form>

            {offline ? (
              <FormFeedback tone="info">{t(cm.offlineNotice)}</FormFeedback>
            ) : flow.searchUnsupported ? (
              <FormFeedback tone="info">{t(cm.upgradeRequired)}</FormFeedback>
            ) : (
              <>
                {flow.downloadError ? (
                  <FormFeedback tone="danger">
                    {flow.downloadError}
                  </FormFeedback>
                ) : null}

                {flow.inspection.kind === "probing" ||
                flow.inspection.kind === "rescuing" ? (
                  <div
                    aria-busy="true"
                    className={cn(settingsCardClassName, "space-y-2.5 p-4")}
                    role="status"
                  >
                    <div className="flex items-center gap-3">
                      <Skeleton className="size-8 shrink-0 rounded-lg" />
                      <div className="min-w-0 flex-1 space-y-1.5">
                        <Skeleton className="h-4 w-40" />
                        <p className="text-xs text-muted-foreground">
                          {flow.inspection.kind === "rescuing"
                            ? t(cm.lookingForRunnable)
                            : t(cm.checkingModel)}
                        </p>
                      </div>
                    </div>
                  </div>
                ) : flow.inspection.kind === "gated" ? (
                  <div className="space-y-2.5">
                    {backToSearchButton}
                    <div
                      className={cn(settingsCardClassName, "space-y-3 p-4")}
                      data-probe-gated=""
                    >
                      <div>
                        <p className="text-sm font-medium text-foreground">
                          {t(cm.gatedTitle)}
                        </p>
                        <p className="mt-1 text-xs text-muted-foreground">
                          {flow.inspection.invalidToken
                            ? t(cm.gatedInvalidToken, {
                                hub: hubDisplayName(flow.inspection.hub, t),
                              })
                            : t(cm.gatedBody, {
                                hub: hubDisplayName(flow.inspection.hub, t),
                              })}
                        </p>
                      </div>
                      <form
                        className="flex items-center gap-2"
                        onSubmit={flow.handleGatedSubmit}
                      >
                        <div className="relative flex-1">
                          <input
                            aria-label={t(cm.tokenLabel)}
                            autoComplete="off"
                            className="h-9 w-full rounded-lg border border-[var(--app-field-border)] bg-[var(--app-field-surface)] pl-3 pr-8 text-xs text-foreground placeholder:text-muted-foreground/70 focus:border-[var(--app-field-focus)] focus:outline-none"
                            onChange={(event) =>
                              flow.updateGatedTokenValue(event.target.value)
                            }
                            placeholder={
                              flow.inspection.hub === "modelscope"
                                ? t(cm.tokenPlaceholderMs)
                                : t(cm.tokenPlaceholderHf)
                            }
                            spellCheck={false}
                            type={
                              flow.gatedToken?.visible ? "text" : "password"
                            }
                            value={flow.gatedToken?.token ?? ""}
                          />
                          <button
                            aria-label={t(
                              flow.gatedToken?.visible
                                ? cm.hideToken
                                : cm.showToken,
                            )}
                            className="absolute right-1.5 top-1/2 inline-flex size-6 -translate-y-1/2 items-center justify-center rounded-md text-muted-foreground hover:text-foreground"
                            data-voice-close=""
                            onClick={flow.toggleGatedTokenVisible}
                            type="button"
                          >
                            <Icon
                              icon={
                                flow.gatedToken?.visible
                                  ? ViewOffSlashIcon
                                  : ViewIcon
                              }
                              size={13}
                            />
                          </button>
                        </div>
                        <Button
                          disabled={!flow.gatedToken?.token.trim()}
                          size="compact"
                          tone="primary"
                          type="submit"
                        >
                          {t(cm.tokenContinue)}
                        </Button>
                      </form>
                    </div>
                  </div>
                ) : flow.inspection.kind === "message" ? (
                  <div className="space-y-2.5">
                    <FormFeedback
                      tone={
                        flow.inspection.tone === "danger" ? "danger" : "info"
                      }
                    >
                      {flow.inspection.text}
                    </FormFeedback>
                    {backToSearchButton}
                  </div>
                ) : flow.inspection.kind === "ready" &&
                  flow.readySelectedVariant &&
                  flow.readyVerdict ? (
                  <div className="space-y-2.5">
                    {backToSearchButton}
                    <ProbeGuardrailCard
                      downloading={flow.downloading}
                      host={flow.probeHost}
                      onCancel={
                        flow.canReturnToSearch ? flow.returnToSearch : onClose
                      }
                      onDownload={flow.startReadyDownload}
                      onSelectVariant={flow.selectVariant}
                      probe={flow.inspection.probe}
                      rescuedFrom={flow.inspection.rescuedFrom}
                      selectedVariant={flow.readySelectedVariant}
                      verdict={flow.readyVerdict}
                    />
                  </div>
                ) : (
                  <AddModelSearchResults
                    activeDownloadRepoId={flow.activeDownloadRepoId}
                    host={flow.baseHost}
                    isError={flow.searchError}
                    isPending={flow.searchPending}
                    onCheck={flow.handleSearchItemCheck}
                    onDownload={flow.handleSearchItemDownload}
                    probingRepoKey={flow.probingRepoKey}
                    queryText={flow.searchQueryText}
                    ranked={flow.rankedResults}
                  />
                )}
              </>
            )}
          </>
        )}
      </div>
    </ModalDialog>
  );
}
