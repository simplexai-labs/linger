import { Loading03Icon } from "@hugeicons/core-free-icons";

import { Icon } from "@/components/ui/icon";
import { cn } from "@/lib/cn";

import type { RuntimeSetupStatus } from "./computer-runtime-setup-api";

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  const kb = bytes / 1024;
  if (kb < 1024) return `${kb.toFixed(0)} KB`;
  const mb = kb / 1024;
  if (mb < 1024) return `${mb.toFixed(1)} MB`;
  return `${(mb / 1024).toFixed(2)} GB`;
}

export function SetupProgress({
  label,
  message,
  progress,
}: {
  label: string;
  message?: string;
  progress?: RuntimeSetupStatus["progress"];
}) {
  const percent =
    progress?.total !== undefined && progress.total > 0
      ? Math.min(100, Math.round((progress.completed / progress.total) * 100))
      : undefined;
  const amount = progress ? (
    <span className="shrink-0 font-mono text-[11px] tabular-nums text-foreground">
      {percent !== undefined ? `${percent}%` : formatBytes(progress.completed)}
    </span>
  ) : null;

  return (
    <div className="space-y-2 rounded-xl bg-muted px-4 py-3 text-xs text-muted-foreground">
      {message ? (
        <div className="flex items-center justify-between gap-2.5">
          <div className="flex min-w-0 items-center gap-2.5">
            <Icon
              className="shrink-0 animate-spin motion-reduce:animate-none"
              icon={Loading03Icon}
              size={14}
            />
            <span>{message}</span>
          </div>
          {amount}
        </div>
      ) : null}
      {progress ? (
        <div className="flex items-center gap-3">
          <div
            aria-label={label}
            aria-valuemax={100}
            aria-valuemin={0}
            aria-valuenow={percent}
            className="h-1.5 min-w-0 flex-1 overflow-hidden rounded-full bg-background/80"
            role="progressbar"
          >
            <div
              className={cn(
                "h-full rounded-full bg-primary",
                percent === undefined
                  ? "file-download-bar-indeterminate"
                  : "transition-[width] duration-200",
              )}
              style={
                percent === undefined
                  ? undefined
                  : { width: `${Math.max(4, percent)}%` }
              }
            />
          </div>
          {message ? null : amount}
        </div>
      ) : null}
    </div>
  );
}
