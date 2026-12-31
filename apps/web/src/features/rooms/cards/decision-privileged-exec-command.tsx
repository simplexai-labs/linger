import { useT } from "@/i18n/use-translation";

import { CardInset } from "./card-shell";
import { cardsMessages as m } from "./cards.messages";
import type { DecisionMessageCard } from "./room-message-card-contract";

type PrivilegedExecView = NonNullable<DecisionMessageCard["privileged_exec"]>;

export interface PrivilegedExecCommandAuditProps {
  view: PrivilegedExecView;
}

/**
 * Displays the target host, working directory, risk tier badge, server-frozen
 * full command with SHA-256 prefix, and bounded redacted execution output.
 */
export function PrivilegedExecCommandAudit({
  view,
}: PrivilegedExecCommandAuditProps) {
  const t = useT();
  return (
    <>
      <div className="mt-2.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-app-muted">
        <span className="font-medium text-app-ink">{view.host_name}</span>
        <span aria-hidden="true">·</span>
        <span
          className="max-w-full truncate font-mono text-[11.5px]"
          title={view.cwd}
        >
          {view.cwd}
        </span>
        {view.risk_level === "high" ? (
          <span className="inline-flex items-center gap-1 text-app-warning">
            <span
              aria-hidden="true"
              className="size-1.5 rounded-full bg-app-warning"
            />
            <span>{t(m.privilegedHighRisk)}</span>
          </span>
        ) : null}
      </div>

      <CardInset className="mt-2.5">
        <div className="card-command-strip items-start">
          <span aria-hidden="true" className="card-command-prompt">
            $
          </span>
          <code className="min-w-0 flex-1 whitespace-pre-wrap [overflow-wrap:anywhere] font-mono text-[12.5px] leading-[18.5px] text-app-ink">
            {view.command_display}
          </code>
        </div>
        <div className="mt-2 flex items-center justify-between gap-2 border-t border-black/6 pt-1.5 text-[11px] text-app-muted dark:border-white/8">
          <span>
            {view.requires_password
              ? t(m.privilegedFrozenWithPassword)
              : t(m.privilegedFrozenNoPassword)}
          </span>
          <span className="shrink-0 font-mono tabular-nums">
            sha256:{view.command_digest.slice(0, 8)}
          </span>
        </div>
      </CardInset>

      {view.result?.output_preview ? (
        <div className="mt-2.5">
          <p className="mb-1 text-[11px] font-medium text-app-muted">
            {t(m.privilegedOutputLabel)}
          </p>
          <pre className="max-h-36 overflow-auto whitespace-pre-wrap break-words rounded-[10px] border border-black/6 bg-black/[0.025] px-2.5 py-2 font-mono text-[11.5px] leading-[17px] text-app-ink dark:border-white/8 dark:bg-white/[0.04]">
            {view.result.output_preview}
          </pre>
        </div>
      ) : null}
    </>
  );
}
