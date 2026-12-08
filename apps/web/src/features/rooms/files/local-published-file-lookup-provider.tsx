import type { PropsWithChildren } from "react";

import { useDesktopComputer } from "@/features/local-computer/desktop-computer";

import { PublishedFileLookupAvailability } from "./use-local-published-file";

/** Share one local Computer subscription across all cards in a timeline. */
export function LocalPublishedFileLookupProvider({
  children,
}: PropsWithChildren) {
  const computer = useDesktopComputer();
  const runtime = computer?.status?.runtime;
  const availability =
    !computer || runtime === "ready"
      ? "ready"
      : runtime === undefined || runtime === "starting"
        ? "waiting"
        : "unavailable";
  return (
    <PublishedFileLookupAvailability.Provider value={availability}>
      {children}
    </PublishedFileLookupAvailability.Provider>
  );
}
