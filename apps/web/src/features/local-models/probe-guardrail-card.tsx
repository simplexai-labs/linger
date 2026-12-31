import { ArrowDown01Icon, Tick02Icon } from "@hugeicons/core-free-icons";
import { useMemo, useState } from "react";

import { AutoHeight } from "@/components/ui/auto-height";
import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import { settingsCardClassName } from "@/features/settings/settings-ui";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import type { ExistingCustomModelState } from "./add-model-probe";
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
  readonly existingState?: ExistingCustomModelState;
  readonly host: HostMemoryProfile;
  readonly onCancel?: () => void;
  readonly onDownload: () => void;
  readonly onSelectVariant: (variantId: string) => void;
  readonly probe: CustomModelProbeResponse;
  readonly rescuedFrom?: string;
  readonly selectedVariant: CustomModelQuantVariant;
  readonly verdict: ProbedVariantVerdict;
}

/**
 * Minimal probe outcome card:
 * model identity, single Size selector, one plain-language fit verdict, and Download.
 */
export function ProbeGuardrailCard({
  downloading,
  existingState,
  host,
  onCancel,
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
  const isRecommended = selectedVariant.id === recommendedVariantId;
  const hubLabel =
    probe.repo?.hub === "modelscope"
      ? t(cm.hubModelScope)
      : t(cm.hubHuggingFace);
  const owner = probe.repo?.owner ?? repoId.split("/")[0] ?? "";
  const sourceLine = owner ? `${owner} · ${hubLabel}` : hubLabel;

  let fitLine: {
    readonly ok?: boolean;
    readonly text: string;
    readonly tone: "danger" | "success" | "warning";
  };
  if (existingState) {
    fitLine = {
      ok: existingState === "installed",
      text: t(
        existingState === "downloading"
          ? cm.statusDownloading
          : cm.statusAlreadyAdded,
      ),
      tone: "success",
    };
  } else if (verdict.verdict === "blocked") {
    fitLine = {
      text:
        verdict.blockReason === "disk"
          ? t(cm.blockedDiskHintSimple)
          : verdict.blockReason === "unsupported"
            ? t(cm.blockedUnsupportedHint)
            : t(cm.blockedTooLargeHint),
      tone: "danger",
    };
  } else if (verdict.verdict === "tight") {
    fitLine = {
      text: t(cm.tightSubtitle),
      tone: "warning",
    };
  } else {
    fitLine = {
      ok: true,
      text: t(cm.fitsComputerSimple),
      tone: "success",
    };
  }

  let buttonLabel: string;
  let buttonTone: "primary" | "subtle";
  if (existingState) {
    buttonTone = "subtle";
    buttonLabel = t(
      existingState === "downloading"
        ? cm.actionDownloadingInProgress
        : cm.actionAdded,
    );
  } else if (verdict.verdict === "blocked") {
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
  } else {
    buttonTone = "primary";
    buttonLabel = t(cm.actionDownload);
  }

  return (
    <div
      className={cn(settingsCardClassName, "overflow-hidden")}
      data-probe-verdict={verdict.verdict}
      data-rescued={rescuedFrom ? "true" : undefined}
    >
      <div className="space-y-3.5 p-4">
        <div className="flex items-center gap-3">
          <ModelBrandIcon
            model={{
              family: probe.repo?.family,
              id: repoId,
              source_url: probe.repo?.url,
            }}
          />
          <div className="min-w-0 flex-1">
            <p className="truncate text-sm font-semibold text-foreground">
              {title}
            </p>
            <p className="mt-0.5 truncate text-xs text-muted-foreground">
              {sourceLine}
            </p>
            {rescuedFrom && rescuedFrom !== repoId ? (
              <p className="mt-0.5 truncate text-xs text-muted-foreground">
                {t(cm.rescuedFromNote, { original: rescuedFrom })}
              </p>
            ) : null}
          </div>
        </div>

        {variants.length > 0 ? (
          <div className="border-t border-border/50 pt-3">
            <div className="flex items-center justify-between gap-2 text-xs">
              <span className="text-muted-foreground">{t(cm.sizeLabel)}</span>
              {variants.length > 1 ? (
                <button
                  aria-expanded={sizeMenuOpen}
                  className="inline-flex shrink-0 items-center gap-1 font-medium text-foreground transition-colors hover:text-foreground/80 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                  onClick={() => setSizeMenuOpen((open) => !open)}
                  type="button"
                >
                  <span className="tabular-nums">
                    {downloadSize}
                    {isRecommended ? ` · ${t(cm.sizeOptionRecommended)}` : ""}
                  </span>
                  <Icon
                    className={cn(
                      "text-muted-foreground transition-transform duration-150 motion-reduce:transition-none",
                      sizeMenuOpen && "rotate-180",
                    )}
                    icon={ArrowDown01Icon}
                    size={14}
                  />
                </button>
              ) : (
                <span className="tabular-nums font-medium text-foreground">
                  {downloadSize}
                </span>
              )}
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
                          <span className="shrink-0 tabular-nums">
                            {formatGigabytes(variant.total_download_bytes, t)}
                          </span>
                          {optionNote ? (
                            <span className="truncate text-xs text-muted-foreground">
                              · {optionNote}
                            </span>
                          ) : null}
                        </span>
                        {chosen ? (
                          <Icon
                            className="shrink-0 text-foreground"
                            icon={Tick02Icon}
                            size={14}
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

        <div className="flex flex-wrap items-center justify-between gap-3 border-t border-border/50 pt-3">
          <p
            className={cn(
              "inline-flex items-center gap-1.5 text-xs font-medium",
              fitLine.tone === "success"
                ? "text-muted-foreground"
                : fitLine.tone === "warning"
                  ? "text-app-warning"
                  : "text-app-danger",
            )}
            role="status"
          >
            {fitLine.ok ? <Icon icon={Tick02Icon} size={14} /> : null}
            <span>{fitLine.text}</span>
          </p>

          <div className="ml-auto flex shrink-0 items-center gap-2">
            {onCancel ? (
              <Button
                disabled={downloading}
                onClick={onCancel}
                size="compact"
                tone="ghost"
              >
                {t(cm.actionCancel)}
              </Button>
            ) : null}
            <Button
              disabled={
                Boolean(existingState) || !verdict.canDownload || downloading
              }
              loading={downloading}
              onClick={onDownload}
              size="compact"
              tone={buttonTone}
            >
              {downloading ? t(cm.actionDownloading) : buttonLabel}
            </Button>
          </div>
        </div>
      </div>
    </div>
  );
}
