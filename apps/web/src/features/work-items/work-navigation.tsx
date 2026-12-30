import { NavLink } from "react-router";
import { navigationMessages as nav } from "@/features/rooms/room-navigation.messages";
import { useT } from "@/i18n/use-translation";

export function WorkNavigation({ tenantId }: { tenantId: string }) {
  const t = useT();
  return (
    <nav
      aria-label={t(nav.workItems)}
      className="grid shrink-0 grid-cols-2 gap-1 border-b border-app-border px-4 py-2 sm:flex sm:px-7"
    >
      {(
        [
          ["dashboard", nav.workItems],
          ["live-center", nav.liveCenter],
          ["needs-you", nav.needsYou],
          ["automations", nav.automation],
        ] as const
      ).map(([path, label]) => (
        <NavLink
          key={path}
          className="rounded-lg px-3 py-2 text-center text-sm font-medium text-muted-foreground hover:bg-app-hover aria-[current=page]:bg-muted aria-[current=page]:text-app-ink"
          to={`/t/${encodeURIComponent(tenantId)}/${path}`}
        >
          {t(label)}
        </NavLink>
      ))}
    </nav>
  );
}
