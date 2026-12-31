import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { CardActions, CardButton, CardError } from "./card-shell";
import { cardsMessages as m } from "./cards.messages";

function formatCountdown(remainingSeconds: number): string {
  const safe = Math.max(0, Math.ceil(remainingSeconds));
  const mins = Math.floor(safe / 60);
  const secs = safe % 60;
  return `${String(mins).padStart(2, "0")}:${String(secs).padStart(2, "0")}`;
}

export function PrivilegedExecBadge({
  isExecuting,
  isPending,
  remainingSeconds,
  warningCountdown,
}: {
  isExecuting: boolean;
  isPending: boolean;
  remainingSeconds: number | undefined;
  warningCountdown: boolean;
}) {
  const t = useT();
  if (isExecuting) {
    return (
      <span className="card-hero-badge is-success">
        <span
          aria-hidden="true"
          className="size-1.5 rounded-full bg-app-success"
        />
        <span>{t(m.privilegedExecutingBadge)}</span>
      </span>
    );
  }
  if (isPending && remainingSeconds !== undefined && remainingSeconds > 0) {
    return (
      <span
        className={cn(
          "card-hero-badge tabular-nums",
          warningCountdown && "is-warning",
        )}
      >
        <span
          aria-hidden="true"
          className={cn(
            "size-1.5 rounded-full",
            warningCountdown ? "bg-app-warning" : "bg-app-muted/60",
          )}
        />
        <span>{formatCountdown(remainingSeconds)}</span>
      </span>
    );
  }
  return null;
}

export interface PrivilegedExecClickOnlyActionsProps {
  canAct: boolean;
  declining: boolean;
  isHighRisk: boolean;
  onAuthorize: () => void;
  onCancelConfirm: () => void;
  onDecline: () => void;
  onEnterConfirm: () => void;
  step: "review" | "confirm";
  submittingExec: boolean;
  visibleError: string;
}

/** Click-only confirmation controls (`requires_password=false`) with high-risk two-click guard. */
export function PrivilegedExecClickOnlyActions({
  canAct,
  declining,
  isHighRisk,
  onAuthorize,
  onCancelConfirm,
  onDecline,
  onEnterConfirm,
  step,
  submittingExec,
  visibleError,
}: PrivilegedExecClickOnlyActionsProps) {
  const t = useT();
  return (
    <>
      {visibleError ? <CardError>{visibleError}</CardError> : null}
      {isHighRisk && step === "confirm" ? (
        <CardActions
          label={t(m.approvalActions)}
          leading={
            <span className="inline-flex items-center gap-1.5 whitespace-nowrap text-xs text-app-warning">
              <span
                aria-hidden="true"
                className="size-1.5 shrink-0 rounded-full bg-app-warning"
              />
              <span>{t(m.privilegedConfirmAgainHint)}</span>
            </span>
          }
        >
          <CardButton
            data-voice-close=""
            disabled={!canAct}
            onClick={onCancelConfirm}
            tone="subtle"
          >
            {t(m.privilegedCancel)}
          </CardButton>
          <CardButton
            data-voice-risk="never"
            disabled={!canAct}
            loading={submittingExec}
            onClick={onAuthorize}
            tone="primary"
          >
            {t(m.privilegedConfirmAndRun)}
          </CardButton>
        </CardActions>
      ) : (
        <CardActions label={t(m.approvalActions)}>
          <CardButton
            data-voice-risk="confirm"
            disabled={!canAct}
            loading={declining}
            onClick={onDecline}
            tone="subtle"
          >
            {t(m.deny)}
          </CardButton>
          <CardButton
            data-voice-risk="never"
            disabled={!canAct}
            loading={submittingExec}
            onClick={() => {
              if (isHighRisk) {
                onEnterConfirm();
              } else {
                onAuthorize();
              }
            }}
            tone="primary"
          >
            {t(m.privilegedConfirmAndRun)}
          </CardButton>
        </CardActions>
      )}
    </>
  );
}
