import type { ReactNode } from "react";

import { cn } from "@/lib/cn";

export interface DownloadStatusTextProps {
  className?: string;
  /** Core progress metrics (status, percentage, speed, ETA) prioritized on line 1. */
  primary: string;
  /** Optional rich node matching `primary` text (for example, solid status word before shimmering metrics). */
  primaryNode?: ReactNode;
  shimmer?: boolean;
  /** Secondary download mirror/source name rendered as an indivisible unit. */
  source?: string;
}

/**
 * Single-line fixed-height download status text that keeps core progress
 * metrics readable and never splits a source name across lines. When horizontal
 * space tightens, the indivisible source drops below the single-line clip box
 * first before the primary progress ellipsizes; the full status stays exposed
 * via `title`.
 */
export function DownloadStatusText({
  className,
  primary,
  primaryNode,
  shimmer = false,
  source,
}: DownloadStatusTextProps) {
  const fullText = source ? `${primary} · ${source}` : primary;
  return (
    <span
      className={cn(
        "flex h-[1.5em] min-w-0 flex-1 flex-wrap content-start items-center gap-x-[0.28em] gap-y-2 overflow-hidden leading-[1.5em] tabular-nums",
        className,
      )}
      data-download-status-text=""
      title={fullText}
    >
      <span
        className={cn("max-w-full truncate", shimmer && "town-shimmer-text")}
        data-download-primary=""
      >
        {primaryNode ?? primary}
      </span>
      {source ? (
        <span
          className={cn(
            "shrink-0 whitespace-nowrap",
            shimmer && "town-shimmer-text",
          )}
          data-download-source=""
        >
          {` · ${source}`}
        </span>
      ) : null}
    </span>
  );
}
