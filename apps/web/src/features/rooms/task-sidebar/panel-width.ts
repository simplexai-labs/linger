export const PANEL_SIDEBAR_DEFAULT_WIDTH = 430;
export const PANEL_SIDEBAR_MIN_WIDTH = 272;
export const ROOM_CHAT_MIN_WIDTH = 440;
export function panelSidebarMaxWidth(
  availableWidth = typeof window === "undefined" ? 1024 : window.innerWidth,
) {
  // Below the two-pane minimum, CSS presents the panel as a single view.
  if (availableWidth < ROOM_CHAT_MIN_WIDTH + PANEL_SIDEBAR_MIN_WIDTH) {
    return Math.max(0, Math.floor(availableWidth));
  }
  return Math.floor(availableWidth - ROOM_CHAT_MIN_WIDTH);
}

function storageKey(accountId: string) {
  return `linger.panel-sidebar.width:v2:${encodeURIComponent(accountId)}`;
}

export function clampPanelSidebarWidth(
  width: number,
  maxWidth = panelSidebarMaxWidth(),
) {
  if (!Number.isFinite(width)) {
    width = PANEL_SIDEBAR_DEFAULT_WIDTH;
  }
  return Math.min(
    maxWidth,
    Math.max(PANEL_SIDEBAR_MIN_WIDTH, Math.round(width)),
  );
}

export function readPanelSidebarWidth(accountId = "default") {
  try {
    const raw = globalThis.localStorage?.getItem(storageKey(accountId));
    if (!raw) return PANEL_SIDEBAR_DEFAULT_WIDTH;
    const parsed = Number(raw);
    if (!Number.isFinite(parsed) || parsed <= 0) {
      return PANEL_SIDEBAR_DEFAULT_WIDTH;
    }
    return Math.max(PANEL_SIDEBAR_MIN_WIDTH, Math.round(parsed));
  } catch {
    return PANEL_SIDEBAR_DEFAULT_WIDTH;
  }
}

export function writePanelSidebarWidth(
  width: number,
  accountId = "default",
  maxWidth = panelSidebarMaxWidth(),
) {
  const next = clampPanelSidebarWidth(width, maxWidth);
  try {
    globalThis.localStorage?.setItem(storageKey(accountId), String(next));
  } catch {
    // session-only fallback
  }
  return next;
}
