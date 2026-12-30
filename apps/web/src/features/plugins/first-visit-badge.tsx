import { useEffect, useState } from "react";

import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { pluginsMessages } from "./plugins.messages";

export const PLUGINS_ENTRY_SEEN_STORAGE_KEY = "linger.plugins.entry_seen.v1";
export const PLUGINS_MARKETPLACES_SEEN_STORAGE_KEY =
  "linger.plugins.marketplaces_seen.v1";

function readSeen(key: string): boolean {
  try {
    return window.localStorage.getItem(key) === "1";
  } catch {
    return false;
  }
}

/** True until the place behind `key` has been open once on this device. */
export function useFirstVisit(key: string, open: boolean): boolean {
  const [seen, setSeen] = useState(() => readSeen(key));
  if (open && !seen) setSeen(true);
  useEffect(() => {
    if (!open) return;
    try {
      window.localStorage.setItem(key, "1");
    } catch {
      // Without storage the badge only stays away until the next load.
    }
  }, [key, open]);
  return !seen;
}

export function NewBadge({ className }: { className?: string }) {
  const t = useT();
  return (
    <span
      aria-hidden="true"
      className={cn(
        "shrink-0 rounded-full bg-primary/10 px-1.5 py-0.5 text-2xs leading-none font-medium text-primary",
        className,
      )}
    >
      {t(pluginsMessages.newBadge)}
    </span>
  );
}
