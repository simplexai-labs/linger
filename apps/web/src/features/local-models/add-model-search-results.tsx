import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Skeleton } from "@/components/ui/skeleton";
import { settingsCardClassName } from "@/features/settings/settings-ui";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { formatCompactCount, type SearchResultEntry } from "./custom-model-fit";
import { customModelsMessages as cm } from "./custom-models.messages";
import type { CustomModelSearchResultItem } from "./custom-models-queries";
import { ModelBrandIcon } from "./local-model-brand-icon";
import type { AddModelSearchWarningKind } from "./use-add-model-flow";

function SearchResultRow({
  busy,
  disabled,
  onAction,
  result,
}: {
  readonly busy: boolean;
  readonly disabled: boolean;
  readonly onAction: () => void;
  readonly result: SearchResultEntry;
}) {
  const t = useT();
  const { displayName, item } = result;
  const hubLabel =
    item.hub === "modelscope" ? t(cm.hubModelScope) : t(cm.hubHuggingFace);

  let subtitle: string;
  if (item.downloads > 0 && item.owner) {
    subtitle = t(cm.downloadsMeta, {
      count: formatCompactCount(item.downloads),
      owner: item.owner,
    });
  } else if (item.owner) {
    subtitle = `${item.owner} · ${hubLabel}`;
  } else {
    subtitle = hubLabel;
  }

  const actionLabel = t(cm.actionDownload);

  return (
    <div className="flex items-center gap-3 bg-card px-3.5 py-3 transition-colors hover:bg-muted/25">
      <ModelBrandIcon
        model={{
          family: item.family,
          id: item.repo_id,
          source_url: item.url,
        }}
      />
      <div className="min-w-0 flex-1">
        <div className="flex min-w-0 items-center gap-1.5">
          <span className="truncate text-sm font-medium text-foreground">
            {displayName}
          </span>
        </div>
        <p className="mt-0.5 truncate text-xs leading-snug text-muted-foreground">
          {subtitle}
        </p>
      </div>
      <Button
        aria-label={`${actionLabel} ${displayName}`}
        disabled={busy || disabled}
        loading={busy}
        onClick={onAction}
        size="compact"
        tone="subtle"
      >
        {actionLabel}
      </Button>
    </div>
  );
}

export interface AddModelSearchResultsProps {
  readonly activeDownloadRepoId?: string;
  readonly downloading?: boolean;
  readonly isError: boolean;
  readonly isPending: boolean;
  readonly onDownload: (item: CustomModelSearchResultItem) => void;
  readonly probingRepoKey: string | null;
  readonly queryText: string;
  readonly results: readonly SearchResultEntry[];
  readonly warningKind?: AddModelSearchWarningKind;
}

/**
 * Community search results sorted by hub popularity; clicking Download runs
 * the Computer's zero-download probe to measure exact fit and size.
 */
export function AddModelSearchResults({
  activeDownloadRepoId,
  downloading = false,
  isError,
  isPending,
  onDownload,
  probingRepoKey,
  queryText,
  results,
  warningKind,
}: AddModelSearchResultsProps) {
  const t = useT();

  return (
    <div className="space-y-2.5">
      <div className="flex items-center justify-between gap-2 px-0.5 text-xs text-muted-foreground">
        <span className="truncate font-medium">
          {queryText ? t(cm.resultsLabel) : t(cm.popularFromCommunity)}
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
      ) : results.length === 0 && warningKind ? (
        <FormFeedback tone="danger">
          {t(
            warningKind === "rate_limited"
              ? cm.searchRateLimited
              : cm.searchFailed,
          )}
        </FormFeedback>
      ) : results.length === 0 ? (
        <p className="rounded-xl bg-muted/35 px-4 py-6 text-center text-xs text-muted-foreground">
          {t(cm.noSearchResults)}
        </p>
      ) : (
        <div
          className={cn(settingsCardClassName, "max-h-80 overflow-y-auto")}
          data-add-model-results=""
        >
          {results.map((entry) => {
            const key = `${entry.item.hub}:${entry.item.repo_id}`;
            const isRowDownloading =
              activeDownloadRepoId?.toLowerCase() ===
              entry.item.repo_id.toLowerCase();
            return (
              <SearchResultRow
                busy={probingRepoKey === key || isRowDownloading}
                disabled={downloading}
                key={key}
                onAction={() => onDownload(entry.item)}
                result={entry}
              />
            );
          })}
        </div>
      )}
    </div>
  );
}
