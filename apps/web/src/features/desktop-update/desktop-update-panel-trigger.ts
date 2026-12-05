// Lightweight opener bridge so callers outside the lazy desktop-update chunk
// (such as AccountMenu's "Updates" row in settings IA v4) can open the v11
// software update sheet without importing its runtime, UI, or styles eagerly.

type PanelOpener = () => void;

let currentOpener: PanelOpener | undefined;

export function registerDesktopUpdatePanelOpener(
  opener: PanelOpener,
): () => void {
  currentOpener = opener;
  return () => {
    if (currentOpener === opener) {
      currentOpener = undefined;
    }
  };
}

/** Opens the v11 software update sheet when the desktop update runtime is mounted. */
export function openDesktopUpdatePanel(): boolean {
  if (!currentOpener) return false;
  currentOpener();
  return true;
}
