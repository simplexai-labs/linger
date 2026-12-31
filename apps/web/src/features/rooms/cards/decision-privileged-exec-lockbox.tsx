import {
  SquareLock02Icon,
  ViewIcon,
  ViewOffIcon,
} from "@hugeicons/core-free-icons";
import type { RefObject } from "react";

import { Icon } from "@/components/ui/icon";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";
import { isImeComposition } from "@/lib/ime";

import { CardActions, CardButton, CardError } from "./card-shell";
import { cardsMessages as m } from "./cards.messages";

export interface PrivilegedExecLockboxProps {
  attemptsRemaining: number;
  canAct: boolean;
  decisionId: string;
  effectiveAttemptsUsed: number;
  execError: string;
  inputRef: RefObject<HTMLInputElement | null>;
  maxAttempts: number;
  onAuthorize: () => void;
  onBack: () => void;
  onPasswordChange: (value: string) => void;
  onToggleShowPassword: () => void;
  password: string;
  passwordLabel: string;
  shaking: boolean;
  showPassword: boolean;
  submittingExec: boolean;
  visibleError: string;
}

/**
 * Step-2 elevated warm-stone password lockbox with 3-dot attempt meter,
 * visibility toggle, IME-safe Escape reset, and voice-disabled submit controls.
 */
export function PrivilegedExecLockbox({
  attemptsRemaining,
  canAct,
  decisionId,
  effectiveAttemptsUsed,
  execError,
  inputRef,
  maxAttempts,
  onAuthorize,
  onBack,
  onPasswordChange,
  onToggleShowPassword,
  password,
  passwordLabel,
  shaking,
  showPassword,
  submittingExec,
  visibleError,
}: PrivilegedExecLockboxProps) {
  const t = useT();
  return (
    <form
      onSubmit={(event) => {
        event.preventDefault();
        onAuthorize();
      }}
    >
      <div className="card-priv-lockbox-shell">
        <div className="mb-2 flex items-center justify-between gap-2 text-[11.5px]">
          <label
            className="font-medium text-app-ink"
            htmlFor={`priv-pw-${decisionId}`}
          >
            {passwordLabel}
          </label>
          <span className="inline-flex items-center gap-1.5 text-app-muted tabular-nums">
            <span aria-hidden="true" className="inline-flex items-center gap-1">
              {Array.from({ length: maxAttempts }, (_, index) => {
                const consumed = index < effectiveAttemptsUsed;
                return (
                  <span
                    key={index}
                    className={cn(
                      "size-1.5 rounded-full",
                      consumed ? "bg-app-danger" : "bg-app-success",
                    )}
                  />
                );
              })}
            </span>
            <span>
              {t(m.privilegedAttemptsLeft, { count: attemptsRemaining })}
            </span>
          </span>
        </div>

        <div
          className={cn(
            "card-priv-lockbox-input",
            Boolean(execError) && "is-invalid",
            shaking && "is-shaking",
          )}
        >
          <Icon
            aria-hidden="true"
            className="shrink-0 text-app-muted"
            icon={SquareLock02Icon}
            size={16}
          />
          <input
            ref={inputRef}
            aria-invalid={Boolean(execError) || undefined}
            autoCapitalize="none"
            autoComplete="off"
            autoCorrect="off"
            className="card-priv-lockbox-field"
            disabled={!canAct}
            id={`priv-pw-${decisionId}`}
            onChange={(event) => onPasswordChange(event.target.value)}
            onKeyDown={(event) => {
              if (isImeComposition(event)) return;
              if (event.key === "Escape") {
                event.preventDefault();
                onBack();
              }
            }}
            placeholder={t(m.privilegedPasswordPlaceholder)}
            spellCheck={false}
            type={showPassword ? "text" : "password"}
            value={password}
          />
          <button
            aria-label={
              showPassword
                ? t(m.privilegedHidePassword)
                : t(m.privilegedShowPassword)
            }
            className="card-priv-lockbox-eye"
            data-voice-risk="never"
            disabled={!canAct}
            onClick={onToggleShowPassword}
            type="button"
          >
            <Icon icon={showPassword ? ViewOffIcon : ViewIcon} size={16} />
          </button>
        </div>

        <div className="mt-1.5 flex items-center justify-between gap-2 text-[10.5px] text-app-muted">
          <span>{t(m.privilegedSecurityHintLeft)}</span>
          <span className="shrink-0">{t(m.privilegedSecurityHintRight)}</span>
        </div>
      </div>

      {visibleError ? <CardError>{visibleError}</CardError> : null}

      <CardActions label={t(m.approvalActions)}>
        <CardButton
          data-voice-close=""
          disabled={!canAct}
          onClick={onBack}
          tone="subtle"
          type="button"
        >
          {t(m.privilegedBack)}
        </CardButton>
        <CardButton
          data-voice-risk="never"
          disabled={!canAct || !password.trim()}
          loading={submittingExec}
          tone="primary"
          type="submit"
        >
          {t(m.privilegedAuthorizeAndRun)}
        </CardButton>
      </CardActions>
    </form>
  );
}
