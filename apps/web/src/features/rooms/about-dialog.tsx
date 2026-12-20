import { ModalDialog } from "@/components/ui/modal-dialog";
import {
  normalizeVersion,
  useDesktopUpdate,
} from "@/features/auth/desktop-update";
import { useT } from "@/i18n/use-translation";

import { navigationMessages } from "./room-navigation.messages";

/**
 * The rail's product identity card. Only the desktop shell reports the running
 * build's version; a browser tab has none to show.
 */
export function AboutDialog({ onClose }: { onClose: () => void }) {
  const t = useT();
  const m = navigationMessages;
  const desktop = useDesktopUpdate();
  const version = desktop ? normalizeVersion(desktop.version) : "";
  return (
    <ModalDialog onClose={onClose} size="sm" title="Linger">
      {version ? (
        <dl className="m-0 grid grid-cols-[auto_1fr] gap-x-4 gap-y-2 text-sm">
          <dt className="text-app-muted">{t(m.aboutVersion)}</dt>
          <dd className="m-0 text-app-ink">{version}</dd>
        </dl>
      ) : null}
    </ModalDialog>
  );
}
