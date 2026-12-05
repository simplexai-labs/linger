import { cn } from "@/lib/cn";

export type ChannelStatusTone =
  | "danger"
  | "info"
  | "neutral"
  | "success"
  | "warning";

export function ChannelStatusBadge({
  label,
  pending = false,
  tone = "neutral",
}: {
  label: string;
  pending?: boolean;
  tone?: ChannelStatusTone;
}) {
  return (
    <span
      className={cn(
        "inline-flex h-7 items-center gap-1.5 rounded-full px-2.5 text-xs font-medium",
        tone === "success"
          ? "bg-[var(--app-status-success-surface)] text-app-success"
          : tone === "warning"
            ? "bg-[var(--app-status-warning-surface)] text-app-warning"
            : tone === "danger"
              ? "bg-[var(--app-status-danger-surface)] text-app-danger"
              : "bg-muted text-muted-foreground",
      )}
      role="status"
    >
      {pending ? (
        <span className="town-shimmer-text">{label}</span>
      ) : (
        <>
          <span
            aria-hidden
            className={cn(
              "size-1.5 shrink-0 rounded-full",
              tone === "success"
                ? "bg-app-success"
                : tone === "warning"
                  ? "bg-app-warning"
                  : tone === "danger"
                    ? "bg-destructive"
                    : "bg-muted-foreground/50",
            )}
          />
          {label}
        </>
      )}
    </span>
  );
}
