import { Alert02Icon, SparklesIcon } from "@hugeicons/core-free-icons";

import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import { commonMessages } from "@/i18n/common.messages";
import type { Translate } from "@/i18n/language";
import type { Message } from "@/i18n/messages";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { localModelsMessages as m } from "./local-models.messages";
import type {
  LocalModel,
  LocalModelAction,
  LocalModelVariantUpdate,
} from "./local-models-queries";
import {
  downloadProgressPercent,
  formatGigabytes,
  joinList,
  modelBaseName,
} from "./local-models-rules";

const benefitMessages: Readonly<
  Record<
    NonNullable<LocalModelVariantUpdate["benefit_codes"]>[number],
    Message<string>
  >
> = {
  better_compatibility: m.variantBenefitBugfix,
  faster_speed: m.variantBenefitFasterInference,
  higher_quality: m.variantBenefitBetterQuality,
  longer_context: m.variantBenefitLongerContext,
  lower_memory: m.variantBenefitLowerMemory,
  smaller_footprint: m.variantBenefitSmallerSize,
};

const requiredReasonMessages: Readonly<
  Record<
    NonNullable<LocalModelVariantUpdate["required_reason"]>,
    Message<string>
  >
> = {
  engine_incompatible: m.variantRequiredEngineIncompatible,
  format_incompatible: m.variantRequiredFormatIncompatible,
  variant_retired: m.variantRequiredRetired,
  weights_incompatible: m.variantRequiredWeightsCorrupted,
};

/**
 * Formats plain-user benefit copy strictly from structured `benefit_codes`
 * without ever surfacing raw quantization labels.
 */
export function variantUpdateBenefitSummary(
  update: LocalModelVariantUpdate,
  t: Translate,
): string {
  const labels: string[] = [];
  for (const code of update.benefit_codes ?? []) {
    if (Object.hasOwn(benefitMessages, code)) {
      labels.push(t(benefitMessages[code]));
    }
  }
  if (!labels.length) {
    return t(m.variantOptionalDefaultBenefit);
  }
  const joined = joinList(labels, t);
  return joined.charAt(0).toUpperCase() + joined.slice(1);
}

/** Plain-language explanation for a prominent compatibility or retired-variant update. */
export function variantRequiredReasonCopy(
  update: LocalModelVariantUpdate,
  t: Translate,
  unrunnableRetired = false,
): string {
  if (update.blocked_reason === "no_fitting_replacement") {
    return t(
      unrunnableRetired
        ? m.variantRequiredNoReplacement
        : m.variantCompatibilityNoReplacement,
    );
  }
  if (unrunnableRetired) {
    return t(m.variantRequiredRetired);
  }
  const reason = update.required_reason;
  if (reason && Object.hasOwn(requiredReasonMessages, reason)) {
    return t(requiredReasonMessages[reason]);
  }
  return t(m.variantCompatibilityGeneric);
}

/**
 * Whether an installed model is genuinely retired and unrunnable on disk
 * (so Start / Use must be withheld). Compatibility updates for runnable
 * installed versions (`catalog_status !== "retired"`) stay optional so users
 * can keep using their installed version or update when ready.
 */
export function isUnrunnableRetiredModel(
  model: Pick<LocalModel, "catalog_status">,
): boolean {
  return model.catalog_status === "retired";
}

/** Whether a model has a prominent compatibility/required variant update banner. */
export function isRequiredVariantUpdate(
  model: Pick<LocalModel, "variant_update">,
): boolean {
  const update = model.variant_update;
  return Boolean(update && update.policy === "required");
}

/** Whether a model has a visible in-card variant optimize/upgrade strip. */
export function hasVisibleVariantUpdate(
  model: Pick<LocalModel, "state" | "variant_update">,
): boolean {
  if (model.state === "absent") return false;
  const update = model.variant_update;
  if (!update) return false;
  if (update.upgrade_state) return true;
  return (
    update.available ||
    update.policy === "required" ||
    Boolean(update.blocked_reason)
  );
}

/** Compact suffix for the collapsed row status line so the header stays quiet. */
export function variantUpdateHeaderHint(
  update: LocalModelVariantUpdate | undefined,
  t: Translate,
  unrunnableRetired = false,
): { label: string; tone: "info" | "muted" | "warning" } | undefined {
  if (!update) return undefined;
  switch (update.upgrade_state) {
    case "downloading": {
      const pct = update.progress
        ? downloadProgressPercent(update.progress)
        : undefined;
      return {
        label:
          pct !== undefined && update.progress?.total_bytes
            ? `${t(m.statusOptimizing)} ${pct}%`
            : t(m.statusOptimizing),
        tone: "info",
      };
    }
    case "paused":
      return { label: t(m.statusOptimizationPaused), tone: "muted" };
    case "verifying":
      return { label: t(m.statusOptimizing), tone: "info" };
    case "waiting_for_idle":
      return { label: t(m.statusReadyToSwitch), tone: "info" };
    case "switching":
    case "cleaning_up":
      return { label: t(m.statusSwitchingVersion), tone: "info" };
    case "rolled_back":
    case "failed":
      return update.policy === "required"
        ? {
            label: t(
              unrunnableRetired
                ? m.statusUpdateRequired
                : m.statusCompatibilityUpdate,
            ),
            tone: "warning",
          }
        : { label: t(m.statusOptimizationAvailable), tone: "muted" };
    default:
      if (update.policy === "required") {
        return {
          label: t(
            unrunnableRetired
              ? m.statusUpdateRequired
              : m.statusCompatibilityUpdate,
          ),
          tone: "warning",
        };
      }
      if (!update.available) return undefined;
      return { label: t(m.statusOptimizationAvailable), tone: "muted" };
  }
}

export interface LocalModelVariantUpgradeStripProps {
  disabled: boolean;
  model: LocalModel;
  onCancel?: () => void;
  onPause?: () => void;
  onRemove?: () => void;
  onUpgrade?: () => void;
  requested?: LocalModelAction;
}

/**
 * Slim, decoupled in-card strip for slot-level variant optimization and
 * required upgrades. Keeps the old variant visibly running and usable during
 * background download, supports pause/resume/cancel, and surfaces plain-user
 * benefit copy with zero quantization jargon.
 */
export function LocalModelVariantUpgradeStrip({
  disabled,
  model,
  onCancel,
  onPause,
  onRemove,
  onUpgrade,
  requested,
}: LocalModelVariantUpgradeStripProps) {
  const t = useT();
  const update = model.variant_update;
  if (!update || !hasVisibleVariantUpdate(model)) return null;

  const displayName = modelBaseName(model);
  const state = update.upgrade_state;
  const isRequired = update.policy === "required";
  const isActionPending =
    requested === "upgrade_variant" ||
    requested === "pause_variant_upgrade" ||
    requested === "cancel_variant_upgrade";

  if (state === "downloading" || state === "verifying") {
    const progress = update.progress;
    const pct =
      state === "verifying" && !progress?.total_bytes
        ? 100
        : downloadProgressPercent(progress);
    const sizeText =
      progress && progress.total_bytes > 0
        ? t(m.variantDownloadingProgress, {
            done: formatGigabytes(progress.done_bytes, t),
            total: formatGigabytes(progress.total_bytes, t),
          })
        : undefined;
    return (
      <div
        className="mx-4 mb-3 rounded-xl border border-border/50 bg-muted/35 px-3 py-2.5"
        data-variant-upgrade={state}
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="min-w-0 text-xs font-medium text-foreground">
            {state === "verifying"
              ? t(m.variantVerifyingStatus)
              : t(m.variantDownloadingStatus)}
            {state === "downloading" && progress?.total_bytes
              ? ` · ${pct}%`
              : ""}
            {sizeText ? (
              <span className="ml-1.5 font-normal text-muted-foreground">
                ({sizeText})
              </span>
            ) : null}
          </span>
          <div className="flex shrink-0 items-center gap-1">
            {state === "downloading" && onPause ? (
              <Button
                aria-label={t(m.variantActionPauseNamed, { name: displayName })}
                disabled={disabled || isActionPending}
                onClick={onPause}
                size="compact"
                tone="subtle"
              >
                {t(m.variantActionPause)}
              </Button>
            ) : null}
            {onCancel ? (
              <Button
                aria-label={t(m.variantActionCancelNamed, {
                  name: displayName,
                })}
                data-voice-risk="never"
                disabled={disabled || isActionPending}
                onClick={onCancel}
                size="compact"
                tone="ghost"
              >
                {t(m.variantActionCancel)}
              </Button>
            ) : null}
          </div>
        </div>
        <span
          aria-label={t(m.downloadProgress, { name: displayName })}
          aria-valuemax={100}
          aria-valuemin={0}
          aria-valuenow={pct}
          className="mt-2 block h-1.5 overflow-hidden rounded-full bg-muted"
          role="progressbar"
        >
          <span
            className={cn(
              "block h-full origin-left rounded-full bg-app-info transition-transform duration-200 motion-reduce:transition-none",
              state === "verifying" &&
                "animate-pulse motion-reduce:animate-none",
            )}
            style={{ transform: `scaleX(${pct / 100})` }}
          />
        </span>
      </div>
    );
  }

  if (state === "paused") {
    const savedBytes = update.resumable_bytes ?? 0;
    const remainingBytes = update.download_bytes ?? 0;
    const totalBytes = savedBytes + remainingBytes;
    const pct =
      savedBytes > 0 && totalBytes > 0
        ? Math.min(
            100,
            Math.max(0, Math.floor((savedBytes / totalBytes) * 100)),
          )
        : 0;
    return (
      <div
        className="mx-4 mb-3 rounded-xl border border-border/50 bg-muted/35 px-3 py-2.5"
        data-variant-upgrade="paused"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="min-w-0 text-xs text-muted-foreground">
            {savedBytes > 0
              ? t(m.variantPausedStatus, {
                  saved: formatGigabytes(savedBytes, t),
                })
              : t(m.variantPausedStatusNoBytes)}
          </span>
          <div className="flex shrink-0 items-center gap-1">
            {onUpgrade ? (
              <Button
                aria-label={t(m.variantActionResumeNamed, {
                  name: displayName,
                })}
                disabled={disabled || isActionPending}
                onClick={onUpgrade}
                size="compact"
                tone="primary"
              >
                {t(m.variantActionResume)}
              </Button>
            ) : null}
            {onCancel ? (
              <Button
                aria-label={t(m.variantActionCancelNamed, {
                  name: displayName,
                })}
                data-voice-risk="never"
                disabled={disabled || isActionPending}
                onClick={onCancel}
                size="compact"
                tone="ghost"
              >
                {t(m.variantActionCancel)}
              </Button>
            ) : null}
          </div>
        </div>
        {pct > 0 ? (
          <span className="mt-2 block h-1.5 overflow-hidden rounded-full bg-muted">
            <span
              className="block h-full origin-left rounded-full bg-muted-foreground/45"
              style={{ transform: `scaleX(${pct / 100})` }}
            />
          </span>
        ) : null}
      </div>
    );
  }

  if (state === "waiting_for_idle") {
    return (
      <div
        className="mx-4 mb-3 flex flex-wrap items-center justify-between gap-2 rounded-xl border border-border/50 bg-[var(--app-mention-surface)]/45 px-3 py-2"
        data-variant-upgrade="waiting_for_idle"
      >
        <span className="min-w-0 text-xs font-medium text-app-info">
          {t(m.variantWaitingForIdleStatus)}
        </span>
        {onCancel ? (
          <Button
            aria-label={t(m.variantActionCancelNamed, { name: displayName })}
            data-voice-risk="never"
            disabled={disabled || isActionPending}
            onClick={onCancel}
            size="compact"
            tone="ghost"
          >
            {t(m.variantActionCancel)}
          </Button>
        ) : null}
      </div>
    );
  }

  if (state === "switching" || state === "cleaning_up") {
    return (
      <div
        className="mx-4 mb-3 flex items-center gap-2 rounded-xl border border-border/50 bg-muted/35 px-3 py-2"
        data-variant-upgrade={state}
      >
        <span className="town-shimmer-text text-xs font-medium text-foreground">
          {state === "cleaning_up"
            ? t(m.variantCleaningUpStatus)
            : t(m.variantSwitchingStatus)}
        </span>
      </div>
    );
  }

  if (state === "rolled_back" || state === "failed") {
    return (
      <div
        className="mx-4 mb-3 flex flex-wrap items-center justify-between gap-2 rounded-xl border border-border/50 bg-[var(--app-status-warning-surface)]/55 px-3 py-2"
        data-variant-upgrade={state}
      >
        <span className="min-w-0 text-xs text-app-warning">
          {state === "rolled_back"
            ? t(m.variantRolledBackStatus)
            : t(m.variantFailedStatus)}
        </span>
        <div className="flex shrink-0 items-center gap-1">
          {onUpgrade ? (
            <Button
              disabled={disabled || isActionPending}
              onClick={onUpgrade}
              size="compact"
              tone="secondary"
            >
              {t(commonMessages.retry)}
            </Button>
          ) : null}
          {onCancel ? (
            <Button
              data-voice-risk="never"
              disabled={disabled || isActionPending}
              onClick={onCancel}
              size="compact"
              tone="ghost"
            >
              {t(m.variantActionCancel)}
            </Button>
          ) : null}
        </div>
      </div>
    );
  }

  if (isRequired) {
    const unrunnableRetired = isUnrunnableRetiredModel(model);
    const noReplacement = update.blocked_reason === "no_fitting_replacement";
    const sizeText =
      update.download_bytes !== undefined && update.download_bytes > 0
        ? formatGigabytes(update.download_bytes, t)
        : undefined;
    return (
      <div
        className="mx-4 mb-3 flex flex-wrap items-center justify-between gap-2.5 rounded-xl border border-[var(--app-status-warning-text)]/20 bg-[var(--app-status-warning-surface)]/60 px-3 py-2.5"
        data-variant-upgrade="required"
      >
        <div className="flex min-w-0 flex-1 items-start gap-2">
          <Icon
            className="mt-0.5 shrink-0 text-app-warning"
            icon={Alert02Icon}
            size={14}
          />
          <p className="min-w-0 text-xs leading-snug text-foreground">
            {variantRequiredReasonCopy(update, t, unrunnableRetired)}
            {!noReplacement && sizeText ? (
              <span className="ml-1.5 whitespace-nowrap text-muted-foreground">
                ({sizeText})
              </span>
            ) : null}
          </p>
        </div>
        {noReplacement ? (
          unrunnableRetired && onRemove ? (
            <Button
              aria-label={t(m.removeModel, { name: displayName })}
              data-voice-risk="never"
              disabled={disabled}
              onClick={onRemove}
              size="compact"
              tone="danger"
            >
              {t(commonMessages.remove)}
            </Button>
          ) : null
        ) : onUpgrade ? (
          <Button
            aria-label={t(m.variantActionUpdateNamed, { name: displayName })}
            disabled={disabled || isActionPending}
            loading={requested === "upgrade_variant"}
            onClick={onUpgrade}
            size="compact"
            tone="primary"
          >
            {t(m.variantActionUpdate)}
          </Button>
        ) : null}
      </div>
    );
  }

  // Optional optimization available: slim, quiet in-card bar with plain-user benefit copy.
  const benefits = variantUpdateBenefitSummary(update, t);
  const summary =
    update.download_bytes !== undefined && update.download_bytes > 0
      ? t(m.variantOptionalSummary, {
          benefits,
          size: formatGigabytes(update.download_bytes, t),
        })
      : benefits;
  return (
    <div
      className="mx-4 mb-3 flex flex-wrap items-center justify-between gap-2 rounded-xl bg-muted/35 px-3 py-2"
      data-variant-upgrade="available"
    >
      <div className="flex min-w-0 flex-1 items-center gap-2">
        <Icon
          className="shrink-0 text-app-info"
          icon={SparklesIcon}
          size={13}
        />
        <span className="min-w-0 truncate text-xs text-muted-foreground">
          {summary}
        </span>
      </div>
      {onUpgrade ? (
        <Button
          aria-label={t(m.variantActionOptimizeNamed, { name: displayName })}
          disabled={disabled || isActionPending}
          loading={requested === "upgrade_variant"}
          onClick={onUpgrade}
          size="compact"
          tone="subtle"
        >
          {t(m.variantActionOptimize)}
        </Button>
      ) : null}
    </div>
  );
}
