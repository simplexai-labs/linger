import {
  AlertCircleIcon,
  Cancel01Icon,
  Clock01Icon,
  Tick02Icon,
} from "@hugeicons/core-free-icons";

import { useT } from "@/i18n/use-translation";

import { expiredOutcomeMeta } from "./card-expired-outcome";
import { CardDone } from "./card-shell";
import { cardsMessages as m } from "./cards.messages";
import type { DecisionMessageCard } from "./room-message-card-contract";

type PrivilegedExecView = NonNullable<DecisionMessageCard["privileged_exec"]>;

function formatDurationMs(durationMs: number | undefined): string {
  if (durationMs === undefined || !Number.isFinite(durationMs)) return "0ms";
  if (durationMs < 1000) return `${Math.max(0, Math.round(durationMs))}ms`;
  return `${(durationMs / 1000).toFixed(1)}s`;
}

export interface PrivilegedExecSettledFooterProps {
  card: DecisionMessageCard;
  countdownExpired: boolean;
  maxAttempts: number;
  view: PrivilegedExecView;
}

/** Renders the terminal status footer once a privileged_exec card settles. */
export function PrivilegedExecSettledFooter({
  card,
  countdownExpired,
  maxAttempts,
  view,
}: PrivilegedExecSettledFooterProps) {
  const t = useT();
  const isPending = card.status === "pending";

  if (card.status === "succeeded") {
    return (
      <CardDone
        icon={Tick02Icon}
        text={t(m.privilegedSucceeded, {
          duration: formatDurationMs(view.result?.duration_ms),
        })}
        tone="success"
      />
    );
  }

  if (card.status === "failed") {
    return (
      <CardDone
        icon={AlertCircleIcon}
        text={
          card.outcome_code === "auth_failed_limit"
            ? t(m.privilegedAuthLimitLocked, { max: maxAttempts })
            : t(m.privilegedExecFailed, {
                code: view.result?.exit_code ?? 1,
                duration: formatDurationMs(view.result?.duration_ms),
              })
        }
        tone="danger"
      />
    );
  }

  if (card.status === "unknown") {
    return (
      <CardDone
        icon={AlertCircleIcon}
        text={t(m.privilegedExecUnknown)}
        tone="warning"
      />
    );
  }

  if (card.status === "denied") {
    return (
      <CardDone
        icon={Cancel01Icon}
        text={
          card.answer?.comment?.trim()
            ? t(m.deniedWithReason, {
                denied: t(m.declined),
                reason: card.answer.comment.trim(),
              })
            : t(m.declined)
        }
        tone="muted"
      />
    );
  }

  if (card.status === "expired" || (isPending && countdownExpired)) {
    if (card.outcome_code === "exec_timeout") {
      return (
        <CardDone
          icon={Clock01Icon}
          text={t(m.privilegedExecTimeout, {
            seconds: view.exec_timeout_seconds,
          })}
          tone="warning"
        />
      );
    }
    const meta = expiredOutcomeMeta(card);
    return (
      <CardDone
        icon={meta.icon}
        text={
          card.outcome_code === "stopped_by_user" ||
          card.outcome_code === "withdrawn_by_agent"
            ? t(meta.text)
            : t(m.privilegedExpiredDestroyed)
        }
        tone={meta.tone}
      />
    );
  }

  return null;
}
