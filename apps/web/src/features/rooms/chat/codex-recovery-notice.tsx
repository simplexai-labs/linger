import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { TeamHubError } from "@/features/teamhub/teamhub-error";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { formatLocale } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";

import type { RuntimeExecutionFailure } from "../runtime-status/runtime-presentation-events";
import { runtimeStatusMessages as m } from "../runtime-status/runtime-status.messages";

const route = "/v0/rooms/{roomId}/runs/{runId}/recovery";

export function CodexRecoveryNotice({
  name,
  roomId,
  runId,
  scopeKey,
  recovery,
  onActivity,
}: {
  name: string;
  roomId: string;
  runId: string;
  scopeKey: readonly string[];
  recovery: NonNullable<RuntimeExecutionFailure["recovery"]>;
  onActivity?: () => void;
}) {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const cache = useQueryClient();
  const [confirmed, setConfirmed] = useState(false);
  const [help, setHelp] = useState(false);
  const queryKey = [...scopeKey, "codex-recovery", roomId, runId];
  const params = { path: { roomId, runId } };
  const current = useQuery({
    queryKey,
    queryFn: () => teamHubData(client.api.GET(route, { params })),
    retry: false,
    refetchInterval: (query) =>
      query.state.data?.state === "paused" ? 15000 : false,
  });
  const decision = useMutation({
    mutationFn: (action: "resume" | "stop") =>
      teamHubData(
        client.api.POST(route, {
          params,
          body: {
            action,
            expected_revision: current.data!.revision,
            confirmed_effects: confirmed,
          },
        }),
      ),
    onSuccess: (receipt) => cache.setQueryData(queryKey, receipt),
    onError: () => void current.refetch(),
  });
  if (current.isPending) return null;
  const denied =
    current.error instanceof TeamHubError &&
    (current.error.status === 403 || current.error.status === 404);
  const state = current.data?.state;
  if (state === "resumed" || state === "stopped")
    return (
      <div
        className="room-notice-row py-2 text-center text-xs text-muted-foreground"
        role="status"
      >
        {t(state === "resumed" ? m.quotaResumed : m.quotaStopped)}
      </div>
    );
  const reset = recovery.reset_at;
  return (
    <section
      className="room-notice-row mx-auto my-2 max-w-lg rounded-xl border border-border bg-card px-4 py-3 text-sm text-foreground"
      role="status"
    >
      <div className="flex items-center gap-x-2 font-medium">
        <span
          aria-hidden="true"
          className="size-2 shrink-0 rounded-full bg-app-warning"
        />
        <span className="min-w-0 flex-1 wrap-anywhere">
          {t(m.quotaPaused, { name })}
        </span>
        {onActivity && (
          <Button
            tone="ghost"
            size="compact"
            className="ml-auto"
            onClick={onActivity}
          >
            {t(m.details)}
          </Button>
        )}
      </div>
      <div className="mt-1 flex flex-col gap-1 text-xs leading-5 text-muted-foreground">
        <p>{t(m.quotaProgress, { total: recovery.completed_tools })}</p>
        <p>
          {reset
            ? t(m.quotaReset, {
                time: new Date(reset).toLocaleString(formatLocale(), {
                  dateStyle: "medium",
                  timeStyle: "short",
                }),
              })
            : t(m.quotaUnknown)}
        </p>
        {recovery.retry_after_seconds !== undefined && (
          <p>{t(m.quotaRetry, { seconds: recovery.retry_after_seconds })}</p>
        )}
        <p>{t(m.quotaUnsupported)}</p>
        {recovery.safety === "execution_outcome_unknown" && (
          <p className="font-medium text-foreground">{t(m.quotaUncertain)}</p>
        )}
        {help && (
          <ol className="list-decimal space-y-1 rounded-lg bg-muted py-2 pr-3 pl-7 text-foreground">
            <li>{t(m.quotaLoginStep)}</li>
            <li>{t(m.quotaAuthStep)}</li>
            <li>{t(m.quotaContinueStep)}</li>
            <li>{t(m.quotaSwitchStep)}</li>
            <li>
              {t(m.quotaProviderStep)}{" "}
              <a
                className="underline"
                href="https://developers.openai.com/codex/auth/"
                target="_blank"
                rel="noopener noreferrer"
              >
                {t(m.quotaGuide)}
              </a>
            </li>
          </ol>
        )}
        {(current.isError || decision.isError) && (
          <p role="alert">{t(denied ? m.quotaAccess : m.quotaFailed)}</p>
        )}
        {current.data && !current.data.can_resume && <p>{t(m.quotaExpired)}</p>}
      </div>
      {current.data?.can_resume && (
        <label className="mt-3 flex items-start gap-2 text-xs leading-5">
          <input
            type="checkbox"
            className="mt-1"
            checked={confirmed}
            onChange={(event) => setConfirmed(event.target.checked)}
          />
          {t(m.quotaReview)}
        </label>
      )}
      <div className="mt-3 flex flex-wrap items-center gap-2">
        <Button
          size="compact"
          tone="secondary"
          aria-expanded={help}
          onClick={() => setHelp(!help)}
        >
          {t(m.quotaLogin)}
        </Button>
        {current.data && (
          <>
            <Button
              className="ml-auto"
              size="compact"
              tone="ghost"
              disabled={decision.isPending}
              onClick={() => decision.mutate("stop")}
            >
              {t(m.quotaStop)}
            </Button>
            <Button
              size="compact"
              tone="primary"
              disabled={
                !current.data.can_resume || !confirmed || decision.isPending
              }
              onClick={() => decision.mutate("resume")}
            >
              {t(m.quotaResume)}
            </Button>
          </>
        )}
      </div>
    </section>
  );
}
