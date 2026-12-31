import { Shield01Icon } from "@hugeicons/core-free-icons";
import { useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState } from "react";

import { Icon } from "@/components/ui/icon";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { useT } from "@/i18n/use-translation";

import { replaceLoadedRoomMessage } from "../chat/room-projection";
import {
  CardActions,
  CardBox,
  CardButton,
  CardError,
  CardHeader,
} from "./card-shell";
import { cardsMessages as m } from "./cards.messages";
import {
  PrivilegedExecBadge,
  PrivilegedExecClickOnlyActions,
} from "./decision-privileged-exec-actions";
import { PrivilegedExecCommandAudit } from "./decision-privileged-exec-command";
import { PrivilegedExecLockbox } from "./decision-privileged-exec-lockbox";
import { PrivilegedExecSettledFooter } from "./decision-privileged-exec-settled";
import { readDecisionMessage } from "./room-card-decision-controller";
import type { RoomMessageCardProps } from "./room-message-card-contract";
import { useCardDecision } from "./use-card-decision";

function readDetailInt(
  details: TeamHubError["details"],
  field: string,
): number | undefined {
  if (!Array.isArray(details)) return undefined;
  const entry = details.find((item) => item.field === field);
  if (!entry) return undefined;
  const parsed = Number.parseInt(entry.reason, 10);
  return Number.isSafeInteger(parsed) ? parsed : undefined;
}

function useRemainingSeconds(
  expiresAt: string | undefined,
  active: boolean,
  onExpire: () => void,
) {
  const [now, setNow] = useState(() => Date.now());
  const onExpireRef = useRef(onExpire);
  useEffect(() => {
    onExpireRef.current = onExpire;
  }, [onExpire]);

  useEffect(() => {
    if (!active || !expiresAt) return;
    const deadline = Date.parse(expiresAt);
    if (!Number.isFinite(deadline)) return;
    let fired = false;
    const id = window.setInterval(() => {
      const current = Date.now();
      setNow(current);
      if (!fired && current >= deadline) {
        fired = true;
        onExpireRef.current();
      }
    }, 1000);
    return () => window.clearInterval(id);
  }, [active, expiresAt]);

  if (!expiresAt) return undefined;
  const deadline = Date.parse(expiresAt);
  if (!Number.isFinite(deadline)) return undefined;
  return Math.max(0, Math.ceil((deadline - now) / 1000));
}

/**
 * Zero-disk privileged execution authorization card.
 * Displays the server-frozen command, target host, working directory, and
 * SHA-256 digest prefix, enforces two-step anti-misclick confirmation, and
 * posts any OS administrator password directly to
 * `POST /v0/decisions/:decisionId/privileged-exec` without ever storing it in
 * chat history, Postgres, or card receipts.
 */
export function PrivilegedExecDecision(props: RoomMessageCardProps) {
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
  const { currentActorId, messageId, roomId, tenantId } = props;
  const view = card.privileged_exec;

  const [step, setStep] = useState<"review" | "confirm">("review");
  const [draft, setDraft] = useState<{
    version: number;
    password: string;
    showPassword: boolean;
  }>(() => ({ version: card.version, password: "", showPassword: false }));
  const [submittingExec, setSubmittingExec] = useState(false);
  const [execError, setExecError] = useState("");
  const [shaking, setShaking] = useState(false);
  const [pendingShakeSeq, setPendingShakeSeq] = useState(0);
  const [syncOverride, setSyncOverride] = useState<{
    decisionId: string;
    version: number;
    attemptsUsed: number;
  }>();
  const inputRef = useRef<HTMLInputElement>(null);
  const shakeTimerRef = useRef<number | undefined>(undefined);
  const handledShakeSeqRef = useRef(0);
  const inFlightRef = useRef(false);

  const clearDraftPassword = useCallback(() => {
    if (inputRef.current) inputRef.current.value = "";
    setDraft({ version: -1, password: "", showPassword: false });
  }, []);

  const effectiveVersion =
    syncOverride &&
    syncOverride.decisionId === card.decision_id &&
    syncOverride.version > card.version
      ? syncOverride.version
      : card.version;

  const effectiveAttemptsUsed =
    syncOverride &&
    syncOverride.decisionId === card.decision_id &&
    syncOverride.version >= card.version
      ? Math.max(syncOverride.attemptsUsed, view?.attempts_used ?? 0)
      : (view?.attempts_used ?? 0);

  const maxAttempts = view?.max_attempts ?? 3;
  const attemptsRemaining = Math.max(0, maxAttempts - effectiveAttemptsUsed);
  const isOwner = currentActorId === card.decision_owner.id;
  const isExecuting = card.status === "executing" || submittingExec;
  const isPending = card.status === "pending";
  const isTerminal = card.status !== "pending" && card.status !== "executing";
  const remainingSeconds = useRemainingSeconds(
    view?.expires_at ?? card.expires_at,
    isPending,
    clearDraftPassword,
  );
  const countdownExpired =
    remainingSeconds !== undefined && remainingSeconds <= 0;
  const canAct = canDecide && !countdownExpired && !isExecuting && !declining;
  const warningCountdown =
    remainingSeconds !== undefined &&
    remainingSeconds > 0 &&
    remainingSeconds <= 30;

  // Derive active UI step and version-scoped draft visibility directly during
  // render so intermediate SSE "executing" updates keep step="confirm" open
  // across a 403 INVALID_PASSWORD retry, while any version bump, terminal
  // state, or countdown expiry immediately discards prior draft state.
  const activeStep: "review" | "confirm" =
    isTerminal || countdownExpired ? "review" : step;
  const draftMatchesVersion = draft.version === card.version;
  const activePassword =
    !isPending || countdownExpired || !draftMatchesVersion
      ? ""
      : draft.password;
  const activeShowPassword =
    !isPending || countdownExpired || !draftMatchesVersion
      ? false
      : draft.showPassword;

  useEffect(() => {
    if (!isPending || countdownExpired || !draftMatchesVersion) {
      if (inputRef.current) inputRef.current.value = "";
    }
  }, [countdownExpired, draftMatchesVersion, isPending]);

  useEffect(() => {
    const onBlur = () => clearDraftPassword();
    const onVisibility = () => {
      if (document.visibilityState === "hidden") clearDraftPassword();
    };
    window.addEventListener("blur", onBlur);
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      window.removeEventListener("blur", onBlur);
      document.removeEventListener("visibilitychange", onVisibility);
      if (shakeTimerRef.current !== undefined) {
        window.clearTimeout(shakeTimerRef.current);
      }
      clearDraftPassword();
    };
  }, [clearDraftPassword]);

  useEffect(() => {
    if (
      activeStep !== "confirm" ||
      !isPending ||
      isExecuting ||
      countdownExpired ||
      !view?.requires_password
    ) {
      return;
    }
    inputRef.current?.focus();
    if (pendingShakeSeq <= handledShakeSeqRef.current) return;
    handledShakeSeqRef.current = pendingShakeSeq;
    const raf = window.requestAnimationFrame(() => {
      setShaking(true);
      if (shakeTimerRef.current !== undefined) {
        window.clearTimeout(shakeTimerRef.current);
      }
      shakeTimerRef.current = window.setTimeout(() => setShaking(false), 360);
      inputRef.current?.focus();
    });
    return () => window.cancelAnimationFrame(raf);
  }, [
    activeStep,
    countdownExpired,
    isExecuting,
    isPending,
    pendingShakeSeq,
    view?.requires_password,
  ]);

  if (!view) return null;

  async function syncAuthoritativeCard(minVersion: number) {
    try {
      const latest = await readDecisionMessage(client, tenantId, roomId, {
        messageId,
        requestId: card.decision_id,
        expectedVersion: minVersion,
      });
      replaceLoadedRoomMessage(queryClient, tenantId, roomId, latest);
    } catch {
      // Fall back to the room SSE stream if the direct read fails.
    }
  }

  async function handleAuthorize() {
    if (!view || inFlightRef.current || !canAct || !isCurrent()) return;
    if (view.requires_password && !activePassword.trim()) return;
    const submittedPassword = activePassword;
    const submittedVersion = effectiveVersion;
    clearDraftPassword();
    setExecError("");
    inFlightRef.current = true;
    setSubmittingExec(true);
    try {
      const updated = await teamHubData(
        client.api.POST("/v0/decisions/{decisionId}/privileged-exec", {
          params: { path: { decisionId: card.decision_id } },
          body: {
            expected_version: submittedVersion,
            confirm_digest: view.command_digest,
            ...(view.requires_password ? { password: submittedPassword } : {}),
          },
        }),
      );
      if (updated) {
        replaceLoadedRoomMessage(queryClient, tenantId, roomId, updated);
      }
      setStep("review");
    } catch (cause) {
      clearDraftPassword();
      if (cause instanceof TeamHubError) {
        const nextVersion = readDetailInt(cause.details, "version");
        const nextUsed = readDetailInt(cause.details, "attempts_used");
        const nextRemaining = readDetailInt(
          cause.details,
          "attempts_remaining",
        );
        if (nextVersion !== undefined) {
          setSyncOverride({
            decisionId: card.decision_id,
            version: nextVersion,
            attemptsUsed: nextUsed ?? effectiveAttemptsUsed,
          });
        }
        let synced = false;
        const triggerSync = (minVersion: number) => {
          synced = true;
          void syncAuthoritativeCard(minVersion);
        };
        switch (cause.code) {
          case "INVALID_PASSWORD": {
            const rem =
              nextRemaining ??
              Math.max(
                0,
                maxAttempts - (nextUsed ?? effectiveAttemptsUsed + 1),
              );
            setStep("confirm");
            setShaking(false);
            setPendingShakeSeq((seq) => seq + 1);
            setExecError(t(m.privilegedWrongPassword, { remaining: rem }));
            triggerSync(nextVersion ?? submittedVersion);
            break;
          }
          case "AUTH_FAILED_LIMIT":
            setStep("review");
            setExecError(t(m.privilegedAuthLimitLocked, { max: maxAttempts }));
            triggerSync(nextVersion ?? submittedVersion);
            break;
          case "CARD_EXPIRED":
            setStep("review");
            setExecError(t(m.privilegedExpiredDestroyed));
            triggerSync(nextVersion ?? submittedVersion);
            break;
          case "CONFLICT":
            setStep("review");
            setExecError(cause.message || t(m.cardDecisionFailed));
            triggerSync(nextVersion ?? submittedVersion);
            break;
          case "LOCAL_DAEMON_UNAVAILABLE":
            setExecError(t(m.privilegedDaemonOffline));
            triggerSync(nextVersion ?? submittedVersion);
            break;
          case "LOCAL_DAEMON_REQUIRED":
            setExecError(t(m.privilegedLocalDaemonRequired));
            if (nextVersion !== undefined) triggerSync(nextVersion);
            break;
          case "COMPUTER_MISMATCH":
            setStep("review");
            setExecError(t(m.privilegedComputerMismatch));
            triggerSync(nextVersion ?? submittedVersion);
            break;
          case "COMMAND_DIGEST_MISMATCH":
            setStep("review");
            setExecError(t(m.privilegedDigestMismatch));
            triggerSync(nextVersion ?? submittedVersion);
            break;
          default:
            setExecError(cause.message || t(m.cardDecisionFailed));
            if (nextVersion !== undefined) triggerSync(nextVersion);
        }
        if (!synced && nextVersion !== undefined) {
          void syncAuthoritativeCard(nextVersion);
        }
      } else {
        setExecError(
          cause instanceof Error ? cause.message : t(m.cardDecisionFailed),
        );
      }
    } finally {
      inFlightRef.current = false;
      setSubmittingExec(false);
    }
  }

  async function handleDecline() {
    clearDraftPassword();
    setStep("review");
    setExecError("");
    await decide({ decision: "deny" });
  }

  const passwordLabel =
    view.platform === "linux"
      ? t(m.privilegedPasswordLabelLinux)
      : t(m.privilegedPasswordLabelMac);
  const visibleError = execError || declineError;

  return (
    <CardBox label={t(m.labelPrivilegedExec)}>
      <CardHeader
        badge={
          <PrivilegedExecBadge
            isExecuting={isExecuting}
            isPending={isPending}
            remainingSeconds={remainingSeconds}
            warningCountdown={warningCountdown}
          />
        }
        icon={<Icon icon={Shield01Icon} size={20} />}
        subtitle={view.purpose}
        title={view.title}
      />

      <PrivilegedExecCommandAudit view={view} />

      {isExecuting ? (
        <p
          aria-live="polite"
          className="mt-3 flex items-center gap-2 text-xs text-app-muted"
        >
          <span
            aria-hidden="true"
            className="size-1.5 animate-pulse rounded-full bg-app-success"
          />
          <span>{t(m.privilegedExecutingNote, { host: view.host_name })}</span>
        </p>
      ) : null}

      {isPending && !isExecuting && !countdownExpired ? (
        isOwner ? (
          view.requires_password ? (
            activeStep === "review" ? (
              <>
                {visibleError ? <CardError>{visibleError}</CardError> : null}
                <CardActions label={t(m.approvalActions)}>
                  <CardButton
                    data-voice-risk="confirm"
                    disabled={!canAct}
                    loading={declining}
                    onClick={() => void handleDecline()}
                    tone="subtle"
                  >
                    {t(m.deny)}
                  </CardButton>
                  <CardButton
                    data-voice-risk="never"
                    disabled={!canAct}
                    onClick={() => {
                      setExecError("");
                      setStep("confirm");
                    }}
                    tone="primary"
                  >
                    {t(m.privilegedEnterPasswordAction)}
                  </CardButton>
                </CardActions>
              </>
            ) : (
              <PrivilegedExecLockbox
                attemptsRemaining={attemptsRemaining}
                canAct={canAct}
                decisionId={card.decision_id}
                effectiveAttemptsUsed={effectiveAttemptsUsed}
                execError={execError}
                inputRef={inputRef}
                maxAttempts={maxAttempts}
                onAuthorize={() => void handleAuthorize()}
                onBack={() => {
                  clearDraftPassword();
                  setExecError("");
                  setStep("review");
                }}
                onPasswordChange={(nextValue) => {
                  setDraft((prev) => ({
                    version: card.version,
                    password: nextValue,
                    showPassword:
                      prev.version === card.version ? prev.showPassword : false,
                  }));
                  if (execError) setExecError("");
                }}
                onToggleShowPassword={() =>
                  setDraft((prev) => ({
                    version: card.version,
                    password:
                      prev.version === card.version ? prev.password : "",
                    showPassword:
                      prev.version === card.version ? !prev.showPassword : true,
                  }))
                }
                password={activePassword}
                passwordLabel={passwordLabel}
                shaking={shaking}
                showPassword={activeShowPassword}
                submittingExec={submittingExec}
                visibleError={visibleError}
              />
            )
          ) : (
            <PrivilegedExecClickOnlyActions
              canAct={canAct}
              declining={declining}
              isHighRisk={view.risk_level === "high"}
              onAuthorize={() => void handleAuthorize()}
              onCancelConfirm={() => setStep("review")}
              onDecline={() => void handleDecline()}
              onEnterConfirm={() => setStep("confirm")}
              step={activeStep}
              submittingExec={submittingExec}
              visibleError={visibleError}
            />
          )
        ) : (
          <p className="pt-3 text-xs text-app-muted">
            {t(m.privilegedOwnerOnly, {
              name: card.decision_owner.display_name,
            })}
          </p>
        )
      ) : null}

      <PrivilegedExecSettledFooter
        card={card}
        countdownExpired={countdownExpired}
        maxAttempts={maxAttempts}
        view={view}
      />
    </CardBox>
  );
}
