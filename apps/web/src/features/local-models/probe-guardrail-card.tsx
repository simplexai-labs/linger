import { ArrowDown01Icon, Tick02Icon } from "@hugeicons/core-free-icons";
import { useMemo, useState } from "react";

import { AutoHeight } from "@/components/ui/auto-height";
import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import { settingsCardClassName } from "@/features/settings/settings-ui";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import {
  cleanRepoDisplayName,
  evaluateProbedVariant,
  selectBestQuantVariant,
  sortVariantsSmallestFirst,
  type HostMemoryProfile,
  type ProbedVariantVerdict,
} from "./custom-model-fit";
import { customModelsMessages as cm } from "./custom-models.messages";
import type {
  CustomModelProbeResponse,
  CustomModelQuantVariant,
} from "./custom-models-queries";
import { ModelBrandIcon } from "./local-model-brand-icon";
import { formatGigabytes } from "./local-models-rules";

export interface ProbeGuardrailCardProps {
  readonly downloading: boolean;
  readonly host: HostMemoryProfile;
  readonly onDownload: () => void;
  readonly onSelectVariant: (variantId: string) => void;
  readonly probe: CustomModelProbeResponse;
  readonly rescuedFrom?: string;
  readonly selectedVariant: CustomModelQuantVariant;
  readonly verdict: ProbedVariantVerdict;
}

/**
 * Single-column probe outcome card presenting one of four plain-language
 * hardware fit states with a single consistent recommended version and an
 * optional collapsed Change size picker.
 */
export function ProbeGuardrailCard({
  downloading,
  host,
  onDownload,
  onSelectVariant,
  probe,
  rescuedFrom,
  selectedVariant,
  verdict,
}: ProbeGuardrailCardProps) {
  const t = useT();
  const [sizeMenuOpen, setSizeMenuOpen] = useState(false);
  const variants = useMemo(
    () => sortVariantsSmallestFirst(probe.quant_variants ?? []),
    [probe.quant_variants],
  );
  const recommendedVariantId = useMemo(
    () =>
      selectBestQuantVariant(probe.quant_variants ?? [], host, {
        recommendedVariantId: probe.recommended_variant_id,
      })?.id,
    [host, probe.quant_variants, probe.recommended_variant_id],
  );
  const repoId = probe.repo?.repo_id ?? probe.repo_id ?? "";
  const title = cleanRepoDisplayName(probe.repo?.title ?? repoId, repoId);
  const downloadSize = formatGigabytes(verdict.downloadBytes, t);
  const memoryNeed = formatGigabytes(verdict.estimatedMemoryBytes, t);
  const isRecommended = selectedVariant.id === recommendedVariantId;

  let subtitle: string;
  if (rescuedFrom) {
    const fitShort =
      verdict.verdict === "blocked"
        ? verdict.blockReason === "disk"
          ? t(cm.blockedDiskButton)
          : verdict.blockReason === "unsupported"
            ? t(cm.blockedUnsupportedButton)
            : t(cm.blockedTooLargeButton)
        : verdict.verdict === "tight"
          ? t(cm.sizeOptionMayBeSlow)
          : t(cm.fitsComputerSimple);
    subtitle = t(cm.rescueSubtitle, {
      fit: fitShort,
      repo: repoId,
      size: downloadSize,
    });
  } else if (verdict.verdict === "too_small") {
    subtitle = t(cm.veryLightSubtitle, { size: downloadSize });
  } else if (verdict.verdict === "tight") {
    subtitle = t(cm.tightSubtitle, { size: downloadSize });
  } else if (verdict.verdict === "blocked") {
    subtitle =
      verdict.blockReason === "too_large"
        ? t(cm.needsMemoryMeta, { size: memoryNeed })
        : verdict.blockReason === "disk"
          ? t(cm.blockedDiskButton)
          : t(cm.blockedUnsupportedButton);
  } else {
    subtitle = t(cm.goodFitSubtitle, { size: downloadSize });
  }

  let buttonLabel: string;
  let buttonTone: "primary" | "subtle";
  if (verdict.verdict === "blocked") {
    buttonTone = "subtle";
    buttonLabel =
      verdict.blockReason === "disk"
        ? t(cm.blockedDiskButton)
        : verdict.blockReason === "unsupported"
          ? t(cm.blockedUnsupportedButton)
          : t(cm.blockedTooLargeButton);
  } else if (verdict.verdict === "tight") {
    buttonTone = "subtle";
    buttonLabel = t(cm.actionDownloadAnyway);
  } else if (verdict.verdict === "too_small") {
    buttonTone = "subtle";
    buttonLabel = t(cm.actionDownload);
  } else {
    buttonTone = "primary";
    buttonLabel = t(cm.actionDownload);
  }

  let noteBox: {
    readonly text: string;
    readonly tone: "danger" | "neutral" | "warning";
  } | null = null;
  if (verdict.verdict === "too_small" && verdict.sweetSpotRange) {
    noteBox = {
      text: t(cm.veryLightHint, { range: verdict.sweetSpotRange }),
      tone: "neutral",
    };
  } else if (verdict.verdict === "tight") {
    noteBox = {
      text: t(cm.tightHint),
      tone: "warning",
    };
  } else if (verdict.verdict === "blocked") {
    if (verdict.blockReason === "too_large") {
      noteBox = {
        text: verdict.sweetSpotRange
          ? t(cm.blockedTooLargeHintWithRange, {
              range: verdict.sweetSpotRange,
            })
          : t(cm.blockedTooLargeHint),
        tone: "danger",
      };
    } else if (verdict.blockReason === "disk") {
      noteBox = {
        text:
          verdict.diskFreeBytes > 0
            ? t(cm.blockedDiskHint, {
                free: formatGigabytes(verdict.diskFreeBytes, t),
                need: formatGigabytes(verdict.diskRequiredBytes, t),
              })
            : t(cm.blockedDiskHintSimple),
        tone: "danger",
      };
    } else {
      noteBox = {
        text: t(cm.blockedUnsupportedHint),
        tone: "danger",
      };
    }
  }

  return (
    <div
      className={cn(settingsCardClassName, "overflow-hidden")}
      data-probe-verdict={verdict.verdict}
      data-rescued={rescuedFrom ? "true" : undefined}
    >
      <div className="space-y-3 p-4">
        <div className="flex items-start gap-3">
          <ModelBrandIcon
            model={{
              family: probe.repo?.family,
              id: repoId,
              source_url: probe.repo?.url,
            }}
          />
          <div className="min-w-0 flex-1">
            {rescuedFrom ? (
              <p className="text-sm font-semibold text-foreground">
                {t(cm.rescueFoundHeading)}
              </p>
            ) : (
              <p className="truncate text-sm font-semibold text-foreground">
                {title}
              </p>
            )}
            <p className="mt-0.5 text-xs text-muted-foreground">{subtitle}</p>
          </div>
          <Button
            className="shrink-0"
            disabled={!verdict.canDownload || downloading}
            loading={downloading}
            onClick={onDownload}
            size="compact"
            tone={buttonTone}
          >
            {downloading ? t(cm.actionDownloading) : buttonLabel}
          </Button>
        </div>

        {noteBox ? (
          <div
            className={cn(
              "rounded-xl border px-3 py-2.5 text-xs leading-relaxed",
              noteBox.tone === "danger"
                ? "border-[var(--app-status-danger-border)] bg-[var(--app-status-danger-surface)] text-app-danger"
                : noteBox.tone === "warning"
                  ? "border-[var(--app-status-warning-border)] bg-[var(--app-status-warning-surface)] text-app-warning"
                  : "border-border/70 bg-muted/45 text-muted-foreground",
            )}
            role="status"
          >
            {noteBox.text}
          </div>
        ) : null}

        {variants.length > 0 ? (
          <div className="border-t border-border/50 pt-2.5">
            <div className="flex items-center justify-between gap-2 text-xs text-muted-foreground">
              <span className="truncate">
                {verdict.verdict === "blocked" && isRecommended
                  ? t(cm.smallestVersion)
                  : isRecommended
                    ? t(cm.recommendedVersion)
                    : t(cm.selectedVersion, { label: selectedVariant.label })}
                {` · ~${downloadSize}`}
              </span>
              {variants.length > 1 ? (
                <button
                  aria-expanded={sizeMenuOpen}
                  className="inline-flex shrink-0 items-center gap-0.5 font-medium text-muted-foreground underline decoration-border underline-offset-2 transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                  onClick={() => setSizeMenuOpen((open) => !open)}
                  type="button"
                >
                  <span>{t(cm.changeSize)}</span>
                  <Icon
                    className={cn(
                      "transition-transform duration-150 motion-reduce:transition-none",
                      sizeMenuOpen && "rotate-180",
                    )}
                    icon={ArrowDown01Icon}
                    size={12}
                  />
                </button>
              ) : null}
            </div>

            {variants.length > 1 ? (
              <AutoHeight open={sizeMenuOpen}>
                <div
                  className="mt-2.5 max-h-48 space-y-1 overflow-y-auto rounded-xl bg-muted/35 p-1.5"
                  role="listbox"
                >
                  {variants.map((variant) => {
                    const optionVerdict = evaluateProbedVariant({
                      host,
                      variant,
                    });
                    const chosen = variant.id === selectedVariant.id;
                    const optionNote =
                      optionVerdict.verdict === "blocked"
                        ? optionVerdict.blockReason === "disk"
                          ? t(cm.sizeOptionNotEnoughDisk)
                          : t(cm.sizeOptionTooLarge)
                        : optionVerdict.verdict === "tight"
                          ? t(cm.sizeOptionMayBeSlow)
                          : variant.id === recommendedVariantId
                            ? t(cm.sizeOptionRecommended)
                            : undefined;

                    return (
                      <button
                        aria-selected={chosen}
                        className={cn(
                          "flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-xs transition-colors",
                          chosen
                            ? "bg-card font-medium text-foreground shadow-xs"
                            : "text-foreground/85 hover:bg-card/60",
                          optionVerdict.verdict === "blocked" && "opacity-60",
                        )}
                        key={variant.id}
                        onClick={() => {
                          onSelectVariant(variant.id);
                          setSizeMenuOpen(false);
                        }}
                        role="option"
                        type="button"
                      >
                        <span className="flex min-w-0 items-center gap-1.5">
                          <span className="truncate">{variant.label}</span>
                          <span className="shrink-0 tabular-nums text-muted-foreground">
                            ~{formatGigabytes(variant.total_download_bytes, t)}
                          </span>
                          {optionNote ? (
                            <span className="truncate text-[11px] text-muted-foreground">
                              · {optionNote}
                            </span>
                          ) : null}
                        </span>
                        {chosen ? (
                          <Icon
                            className="shrink-0 text-foreground"
                            icon={Tick02Icon}
                            size={13}
                          />
                        ) : null}
                      </button>
                    );
                  })}
                </div>
              </AutoHeight>
            ) : null}
          </div>
        ) : null}
      </div>
    </div>
  );
}
