import { useEffectEvent, useLayoutEffect } from "react";

import { isMacLikePlatform } from "@/features/search/search-shortcut";

/**
 * Cmd+, opens Settings on macOS, matching the native desktop convention.
 * An IME composition in flight keeps the keystroke.
 */
export function isSettingsShortcut(event: KeyboardEvent) {
  if (!isMacLikePlatform()) return false;
  if (!event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) {
    return false;
  }
  if (event.isComposing || event.repeat) return false;
  return event.key === ",";
}

export function useSettingsShortcut(onOpen: () => void, enabled = true) {
  const open = useEffectEvent(onOpen);
  useLayoutEffect(() => {
    if (!enabled) return;
    function onKeyDown(event: KeyboardEvent) {
      if (!isSettingsShortcut(event)) return;
      event.preventDefault();
      event.stopPropagation();
      open();
    }
    window.addEventListener("keydown", onKeyDown, true);
    return () => window.removeEventListener("keydown", onKeyDown, true);
  }, [enabled]);
}
