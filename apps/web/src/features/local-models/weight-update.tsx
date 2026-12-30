import { useId } from "react";

import { commonMessages } from "@/i18n/common.messages";
import type { Translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";

import { localModelsMessages as m } from "./local-models.messages";
import type { LocalModel } from "./local-models-queries";

export function weightDownloadSize(bytes: number, t: Translate) {
  // Use decimal units for data plans. Keep small partials visible and
  // round up. The approval itself carries the exact number of bytes.
  return bytes >= 1_000_000_000
    ? t(m.gigabytes, { value: Math.ceil(bytes / 100_000_000) / 10 })
    : bytes >= 1_000_000
      ? t(m.weightMegabytes, { value: Math.ceil(bytes / 100_000) / 10 })
      : t(m.weightBytes, { value: bytes });
}

export type WeightAction = (
  action: "update_weights" | "update_weights_any_network" | "pause_weights",
  targetRevision: string,
) => void;

export function WeightUpdate({
  update,
  disabled,
  act,
}: {
  update: NonNullable<LocalModel["weight_update"]>;
  disabled: boolean;
  act: WeightAction;
}) {
  const t = useT();
  const {
    state,
    target_revision: revision,
    remaining_download_bytes: bytes,
  } = update;
  const descriptionId = useId();
  const size = weightDownloadSize(bytes, t);
  const labels = {
    available: bytes ? t(m.weightAvailable, { size }) : t(m.weightVerify),
    paused: t(
      update.verification_failed ? m.weightVerificationFailed : m.weightPaused,
      { size },
    ),
    queued: t(m.weightQueued, { size }),
    downloading: t(m.weightDownloading, { size }),
    waiting_for_network: t(m.weightNetwork, { size }),
    staged: t(m.weightReady),
    applying: t(m.weightApplying),
    disk_insufficient: t(m.weightDisk),
    blocked: t(m.weightBlocked),
    retrying: t(m.weightRetrying, { size }),
    failed: bytes ? t(m.weightFailedDownload, { size }) : t(m.weightFailed),
  };
  const start =
    state === "available" || state === "paused" || state === "failed";
  const waiting = state === "waiting_for_network";
  const limited = waiting || (start && update.network_cost !== "unmetered");
  const pause =
    update.can_pause ||
    state === "queued" ||
    state === "downloading" ||
    waiting ||
    state === "retrying" ||
    state === "staged";
  const actionClass =
    "min-h-6 rounded-sm text-left font-medium text-app-info underline-offset-2 hover:underline focus-visible:outline-2 disabled:pointer-events-none disabled:opacity-50";
  return (
    <>
      <span id={descriptionId} className="inline-flex flex-wrap gap-x-2">
        <span>{labels[state]}</span>
        {bytes > 0 && (state === "disk_insufficient" || state === "blocked") ? (
          <span>{t(m.weightAvailable, { size })}</span>
        ) : null}
        {limited ? (
          <span>
            {t(
              update.network_cost === "metered"
                ? m.weightMetered
                : m.weightUnknown,
            )}
          </span>
        ) : null}
      </span>
      {start ? (
        <button
          type="button"
          aria-describedby={descriptionId}
          className={actionClass}
          disabled={disabled}
          onClick={() => act("update_weights", revision)}
        >
          {t(
            limited
              ? m.weightWait
              : state === "paused"
                ? update.verification_failed
                  ? commonMessages.retry
                  : m.weightResume
                : state === "failed"
                  ? commonMessages.retry
                  : m.weightUpdate,
          )}
        </button>
      ) : null}
      {limited ? (
        <button
          type="button"
          aria-describedby={descriptionId}
          className={actionClass}
          disabled={disabled}
          onClick={() => act("update_weights_any_network", revision)}
        >
          {t(m.weightAnyNetwork)}
        </button>
      ) : null}
      {pause ? (
        <button
          type="button"
          aria-describedby={descriptionId}
          className={actionClass}
          disabled={disabled}
          onClick={() => act("pause_weights", revision)}
        >
          {t(state === "staged" ? commonMessages.cancel : m.weightPause)}
        </button>
      ) : null}
    </>
  );
}
