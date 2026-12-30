import {
  AlertCircleIcon,
  Cancel01Icon,
  Key01Icon,
  SquareLock02Icon,
  Tick02Icon,
} from "@hugeicons/core-free-icons";
import { useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";

import { Icon } from "@/components/ui/icon";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { useT } from "@/i18n/use-translation";

import { replaceLoadedRoomMessage } from "../chat/room-projection";
import { expiredOutcomeMeta } from "./card-expired-outcome";
import {
  CardBox,
  CardDockedInput,
  CardDone,
  CardError,
  CardHeader,
} from "./card-shell";
import { cardsMessages as m } from "./cards.messages";
import type {
  DecisionMessageCard,
  RoomMessageCardProps,
} from "./room-message-card-contract";
import { useCardDecision } from "./use-card-decision";

/**
 * Out-of-band secret input card: collects a password, token, or API key via a
 * masked input posted directly to `POST /v0/decisions/:id/secret` so the value
 * never enters `decisions.answer`, chat messages, or card receipts.
 */
export function SecretInputDecision(props: RoomMessageCardProps) {
  const {
    card,
    canDecide,
    submitting: declining,
    error: declineError,
    submit: decide,
    isCurrent,
  } = useCardDecision(props);
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const { tenantId, roomId } = props;
  const view = card.secret_input;

  const [secret, setSecret] = useState("");
  const [submittingSecret, setSubmittingSecret] = useState(false);
  const [submitFailure, setSubmitFailure] = useState<{
    message: string;
    id: string;
    version: number;
  }>();
  const submitInFlight = useRef(false);

  if (!view) return null;

  const pending = card.status === "pending";
  const showInteractive = pending && canDecide;
  const busy = declining || submittingSecret;
  const submitError =
    submitFailure &&
    submitFailure.id === card.decision_id &&
    submitFailure.version === card.version
      ? submitFailure.message
      : undefined;

  async function handleSecretSubmit() {
    if (submitInFlight.current || !isCurrent() || !secret.trim()) return;
    submitInFlight.current = true;
    setSubmittingSecret(true);
    setSubmitFailure(undefined);
    try {
      const updated = await teamHubData(
        client.api.POST("/v0/decisions/{decisionId}/secret", {
          params: { path: { decisionId: card.decision_id } },
          body: {
            expected_version: card.version,
            secret,
          },
        }),
      );
      setSecret("");
      if (!isCurrent()) return;
      replaceLoadedRoomMessage(queryClient, tenantId, roomId, updated);
    } catch (cause) {
      if (!isCurrent()) return;
      setSubmitFailure({
        message:
          cause instanceof Error ? cause.message : t(m.cardDecisionFailed),
        id: card.decision_id,
        version: card.version,
      });
    } finally {
      submitInFlight.current = false;
      setSubmittingSecret(false);
    }
  }

  return (
    <CardBox
      context={
        <CardHeader
          badge={
            showInteractive ? (
              <button
                aria-label={t(m.declineRequest)}
                className="card-hero-close"
                data-voice-risk="confirm"
                disabled={busy}
                onClick={() => void decide({ decision: "deny" })}
                type="button"
              >
                <Icon icon={Cancel01Icon} size={15} />
              </button>
            ) : undefined
          }
          icon={<Icon icon={Key01Icon} size={19} />}
          iconVariant="system"
          subtitle={view.purpose}
          title={view.title}
        />
      }
      label={t(m.labelSecretInput)}
    >
      {view.target ? (
        <div className="mt-2.5 flex items-center gap-1.5 rounded-lg bg-muted/45 px-2.5 py-1.5 text-xs text-app-muted">
          <Icon className="shrink-0" icon={SquareLock02Icon} size={13} />
          <span className="shrink-0 font-medium">{t(m.secretTarget)}:</span>
          <code className="min-w-0 truncate font-mono text-[11px] text-app-ink">
            {view.target}
          </code>
        </div>
      ) : null}

      {!pending ? (
        secretReceipt(card, t)
      ) : showInteractive ? (
        <div className="pt-3">
          <div className="mb-1.5 flex items-center justify-between gap-2 text-xs text-app-muted">
            <span className="font-medium text-app-ink">{view.field_label}</span>
            <span>{t(m.secretEphemeralHint)}</span>
          </div>
          <CardDockedInput
            ariaLabel={view.field_label}
            disabled={declining}
            invalid={Boolean(submitError)}
            onChange={(next) => {
              setSecret(next);
              if (submitFailure) setSubmitFailure(undefined);
            }}
            onSubmit={() => {
              void handleSecretSubmit();
            }}
            placeholder={view.placeholder ?? t(m.enterSecret)}
            submitDisabled={!secret.trim()}
            submitLabel={
              submittingSecret ? t(m.submittingSecret) : t(m.submitSecret)
            }
            submitLoading={submittingSecret}
            submitVoiceRisk="confirm"
            type="password"
            value={secret}
          />
        </div>
      ) : null}

      {submitError ? <CardError>{submitError}</CardError> : null}
      {declineError ? <CardError>{declineError}</CardError> : null}
    </CardBox>
  );
}

function secretReceipt(card: DecisionMessageCard, t: ReturnType<typeof useT>) {
  if (card.status === "expired") {
    const meta = expiredOutcomeMeta(card);
    return <CardDone icon={meta.icon} text={t(meta.text)} tone={meta.tone} />;
  }
  if (card.status === "denied") {
    const reason = card.answer?.comment?.trim();
    return (
      <CardDone
        icon={Cancel01Icon}
        text={
          reason
            ? t(m.deniedWithReason, { denied: t(m.declined), reason })
            : t(m.declined)
        }
        tone="muted"
      />
    );
  }
  if (card.status === "answered" && card.answer?.decision === "submitted") {
    return (
      <CardDone icon={Tick02Icon} text={t(m.secretSubmitted)} tone="success" />
    );
  }
  return (
    <CardDone icon={AlertCircleIcon} text={t(m.notCompleted)} tone="danger" />
  );
}
