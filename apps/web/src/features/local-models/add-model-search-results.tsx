import { ArrowDown01Icon } from "@hugeicons/core-free-icons";
import { useState } from "react";

import { AutoHeight } from "@/components/ui/auto-height";
import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { Skeleton } from "@/components/ui/skeleton";
import { settingsCardClassName } from "@/features/settings/settings-ui";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import {
  formatCompactCount,
  type HostMemoryProfile,
  type RankedSearchResults,
  type SearchFitItem,
} from "./custom-model-fit";
import { customModelsMessages as cm } from "./custom-models.messages";
import type { CustomModelSearchResultItem } from "./custom-models-queries";
import { ModelBrandIcon } from "./local-model-brand-icon";
import { formatGigabytes } from "./local-models-rules";

function SearchResultRow({
  actionKind,
  busy,
  onAction,
  result,
  topBestMatch,
}: {
  readonly actionKind: "check" | "download";
  readonly busy: boolean;
  readonly onAction: () => void;
  readonly result: SearchFitItem;
  readonly topBestMatch: boolean;
}) {
  const t = useT();
  const { displayName, estimatedBytes, estimatedMemoryBytes, item, verdict } =
    result;
  const sizeText =
    estimatedBytes && estimatedBytes > 0
      ? formatGigabytes(estimatedBytes, t)
      : undefined;
  const memoryText =
    estimatedMemoryBytes && estimatedMemoryBytes > 0
      ? formatGigabytes(estimatedMemoryBytes, t)
      : sizeText;

  let subtitle: string;
  if (
    verdict === "blocked" &&
    result.blockReason === "too_large" &&
    memoryText
  ) {
    subtitle = item.owner
      ? t(cm.ownerNeedsMemoryMeta, { owner: item.owner, size: memoryText })
      : t(cm.needsMemoryMeta, { size: memoryText });
  } else if (sizeText && item.owner) {
    subtitle = t(cm.ownerSizeMeta, { owner: item.owner, size: sizeText });
  } else if (sizeText) {
    subtitle = sizeText;
  } else if (item.owner) {
    subtitle = item.owner;
  } else {
    subtitle = t(cm.downloadsMeta, {
      count: formatCompactCount(item.downloads),
      owner: item.owner,
    });
  }

  const muted = verdict === "too_small" || verdict === "blocked";
  const actionLabel =
    actionKind === "check" ? t(cm.actionCheck) : t(cm.actionDownload);

  return (
    <div
      className={cn(
        "flex items-center gap-3 px-3.5 py-3 transition-colors",
        muted ? "bg-muted/15" : "bg-card hover:bg-muted/25",
      )}
      data-search-verdict={verdict}
    >
      <ModelBrandIcon
        model={{
          family: item.family,
          id: item.repo_id,
          source_url: item.url,
        }}
        muted={muted}
      />
      <div className="min-w-0 flex-1">
        <div className="flex min-w-0 items-center gap-1.5">
          <span
            className={cn(
              "truncate text-sm font-medium",
              muted ? "text-foreground/75" : "text-foreground",
            )}
          >
            {displayName}
          </span>
          {verdict === "best" ? (
            <span
              className="inline-flex h-5 shrink-0 items-center rounded-full bg-[var(--app-status-success-surface)] px-2 text-[11px] font-medium text-app-success"
              data-best-match-pill=""
            >
              {t(cm.bestMatchPill)}
            </span>
          ) : null}
        </div>
        <p className="mt-0.5 truncate text-xs leading-snug text-muted-foreground">
          {subtitle}
        </p>
      </div>
      <Button
        aria-label={`${actionLabel} ${displayName}`}
        disabled={busy}
        loading={busy}
        onClick={onAction}
        size="compact"
        tone={actionKind === "download" && topBestMatch ? "primary" : "subtle"}
      >
        {actionLabel}
      </Button>
    </div>
  );
}

export interface AddModelSearchResultsProps {
  readonly activeDownloadRepoId?: string;
  readonly host: HostMemoryProfile;
  readonly isError: boolean;
  readonly isPending: boolean;
  readonly onCheck: (item: CustomModelSearchResultItem) => void;
  readonly onDownload: (item: CustomModelSearchResultItem) => void;
  readonly probingRepoKey: string | null;
  readonly queryText: string;
  readonly ranked: RankedSearchResults;
}

/**
 * Hardware-ranked community search list with oversized entries collapsed by
 * default behind a Show disclosure whose rows run a live zero-download probe.
 */
export function AddModelSearchResults({
  activeDownloadRepoId,
  host: _host,
  isError,
  isPending,
  onCheck,
  onDownload,
  probingRepoKey,
  queryText,
  ranked,
}: AddModelSearchResultsProps) {
  const t = useT();
  const [tooLargeOpen, setTooLargeOpen] = useState(false);

  const topBestIndex = ranked.visible.findIndex(
    (entry) => entry.verdict === "best",
  );

  return (
    <div className="space-y-2.5">
      <div className="flex items-center justify-between gap-2 px-0.5 text-xs text-muted-foreground">
        <span className="truncate font-medium">
          {queryText
            ? t(cm.resultsSortedForComputer)
            : t(cm.popularFromCommunity)}
        </span>
      </div>

      {isPending ? (
        <div
          aria-busy="true"
          className={cn(settingsCardClassName, "overflow-hidden")}
          role="status"
        >
          {[0, 1, 2].map((index) => (
            <div className="flex items-center gap-3 px-3.5 py-3" key={index}>
              <Skeleton className="size-8 shrink-0 rounded-lg" />
              <div className="min-w-0 flex-1 space-y-1.5">
                <Skeleton className="h-3.5 w-36" />
                <Skeleton className="h-3 w-48" />
              </div>
              <Skeleton className="h-7 w-20 rounded-lg" />
            </div>
          ))}
        </div>
      ) : isError ? (
        <FormFeedback tone="danger">{t(cm.searchFailed)}</FormFeedback>
      ) : ranked.visible.length === 0 && ranked.tooLarge.length === 0 ? (
        <p className="rounded-xl bg-muted/35 px-4 py-6 text-center text-xs text-muted-foreground">
          {t(cm.noSearchResults)}
        </p>
      ) : (
        <>
          {ranked.visible.length > 0 ? (
            <div
              className={cn(
                settingsCardClassName,
                "max-h-[340px] overflow-y-auto",
              )}
              data-add-model-results=""
            >
              {ranked.visible.map((entry, index) => {
                const key = `${entry.item.hub}:${entry.item.repo_id}`;
                return (
                  <SearchResultRow
                    actionKind="download"
                    busy={
                      probingRepoKey === key ||
                      activeDownloadRepoId === entry.item.repo_id
                    }
                    key={key}
                    onAction={() => onDownload(entry.item)}
                    result={entry}
                    topBestMatch={index === topBestIndex}
                  />
                );
              })}
            </div>
          ) : null}

          {ranked.tooLarge.length > 0 ? (
            <div className="space-y-2 pt-1">
              <button
                aria-expanded={tooLargeOpen}
                className="flex w-full items-center justify-between gap-2 rounded-xl border border-border/60 bg-muted/25 px-3.5 py-2 text-left text-xs text-muted-foreground transition-colors hover:bg-muted/45 hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                data-too-large-toggle=""
                data-voice-close=""
                onClick={() => setTooLargeOpen((open) => !open)}
                type="button"
              >
                <span className="truncate">
                  {t(cm.tooLargeSectionLabel, {
                    count: ranked.tooLarge.length,
                  })}
                </span>
                <span className="inline-flex shrink-0 items-center gap-0.5 font-medium">
                  {t(tooLargeOpen ? cm.hideMore : cm.showMore)}
                  <Icon
                    className={cn(
                      "transition-transform duration-150 motion-reduce:transition-none",
                      tooLargeOpen && "rotate-180",
                    )}
                    icon={ArrowDown01Icon}
                    size={12}
                  />
                </span>
              </button>
              <AutoHeight open={tooLargeOpen}>
                <div
                  className={cn(settingsCardClassName, "overflow-hidden")}
                  data-too-large-list=""
                >
                  {ranked.tooLarge.map((entry) => {
                    const key = `${entry.item.hub}:${entry.item.repo_id}`;
                    return (
                      <SearchResultRow
                        actionKind="check"
                        busy={probingRepoKey === key}
                        key={key}
                        onAction={() => onCheck(entry.item)}
                        result={entry}
                        topBestMatch={false}
                      />
                    );
                  })}
                </div>
              </AutoHeight>
            </div>
          ) : null}
        </>
      )}
    </div>
  );
}
