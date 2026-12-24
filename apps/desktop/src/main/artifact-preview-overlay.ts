// Floating hover-action porcelain pill and Linger-styled custom dropdown menu
// controller for isolated HTML artifact `WebContentsView` previews.
//
// Renders a single shared transparent child `WebContentsView` (zero preload,
// strict CSP, zero network access) layered natively above the active artifact
// preview view. Hidden (`setVisible(false)`) when idle so the HTML page stays
// 100% pass-through with zero extra chrome; fades in over 150ms on pointer
// hover / download / focus and fades out after a 200ms leave delay. Clicking
// `...` expands the transparent overlay across the preview bounds and opens a
// Linger-styled custom rounded card menu directly above the HTML viewport
// (matching `ActionMenu` / `DocumentActionsMenu` tokens across Light and Black
// Dark themes, with zero whiteout and zero OS native menu chrome).

import { WebContentsView, screen, type BaseWindow } from "electron";

import type {
  ArtifactPreviewMenuItem,
  ArtifactPreviewOverlayButton,
  ArtifactPreviewOverlayIcon,
  ArtifactPreviewOverlayMenuIcon,
  ArtifactPreviewOverlaySpec,
} from "../shared/api.js";

const VALID_BUTTON_ICONS = new Set<ArtifactPreviewOverlayIcon>([
  "open-default",
  "download",
  "reveal",
  "retry",
  "cancel",
  "spinner",
]);

const VALID_MENU_ICONS = new Set<ArtifactPreviewOverlayMenuIcon>([
  "open-default",
  "download",
  "reveal",
  "retry",
  "cancel",
  "spinner",
  "open-document",
  "copy-link",
  "rename",
  "duplicate",
  "history",
  "delete",
]);

const MAX_BUTTONS = 4;
const MAX_MENU_ITEMS = 20;
const MAX_ID_LENGTH = 64;
const MAX_LABEL_LENGTH = 120;

const PILL_HEIGHT = 34;
const PILL_PADDING = 3;
const BUTTON_SIZE = 28;
const BUTTON_GAP = 2;
const DIVIDER_WIDTH = 5;
const INSET_TOP = 10;
const INSET_RIGHT = 10;
const TOOLTIP_PAD_BOTTOM = 44;
const OVERLAY_MIN_WIDTH = 184;

const CURSOR_POLL_MS = 60;
const LEAVE_DELAY_MS = 200;
const FADE_OUT_MS = 160;

const ACTION_URL_PREFIX = "https://overlay.linger.invalid/action/";
const MENU_URL_PREFIX = "https://overlay.linger.invalid/menu/";
const UI_URL_PREFIX = "https://overlay.linger.invalid/ui/";

function sanitizeText(value: unknown, maxLength: number): string | undefined {
  if (typeof value !== "string") return undefined;
  const trimmed = value.trim();
  if (!trimmed || trimmed.length > maxLength) return undefined;
  return trimmed;
}

/** Validates and clamps an untrusted renderer overlay spec payload. */
export function parseArtifactPreviewOverlaySpec(
  value: unknown,
): ArtifactPreviewOverlaySpec | null {
  if (value === null || value === undefined) return null;
  if (typeof value !== "object") return null;
  const raw = value as Record<string, unknown>;
  const rawButtons = Array.isArray(raw.buttons) ? raw.buttons : [];
  const rawMenuItems = Array.isArray(raw.menuItems) ? raw.menuItems : [];

  const buttons: ArtifactPreviewOverlayButton[] = [];
  for (const item of rawButtons) {
    if (buttons.length >= MAX_BUTTONS) break;
    if (typeof item !== "object" || item === null) continue;
    const candidate = item as Record<string, unknown>;
    const id = sanitizeText(candidate.id, MAX_ID_LENGTH);
    const label = sanitizeText(candidate.label, MAX_LABEL_LENGTH);
    const icon = candidate.icon;
    if (
      !id ||
      !label ||
      typeof icon !== "string" ||
      !VALID_BUTTON_ICONS.has(icon as ArtifactPreviewOverlayIcon)
    ) {
      continue;
    }
    buttons.push({
      id,
      icon: icon as ArtifactPreviewOverlayIcon,
      label,
      ...(candidate.disabled === true ? { disabled: true } : {}),
    });
  }

  const menuItems: ArtifactPreviewMenuItem[] = [];
  for (const item of rawMenuItems) {
    if (menuItems.length >= MAX_MENU_ITEMS) break;
    if (typeof item !== "object" || item === null) continue;
    const candidate = item as Record<string, unknown>;
    const id = sanitizeText(candidate.id, MAX_ID_LENGTH);
    const label = sanitizeText(candidate.label, MAX_LABEL_LENGTH);
    if (!id || !label) continue;
    const icon =
      typeof candidate.icon === "string" &&
      VALID_MENU_ICONS.has(candidate.icon as ArtifactPreviewOverlayMenuIcon)
        ? (candidate.icon as ArtifactPreviewOverlayMenuIcon)
        : undefined;
    menuItems.push({
      id,
      label,
      ...(icon ? { icon } : {}),
      ...(candidate.disabled === true ? { disabled: true } : {}),
      ...(candidate.danger === true ? { danger: true } : {}),
      ...(candidate.separatorBefore === true ? { separatorBefore: true } : {}),
    });
  }

  if (buttons.length === 0 && menuItems.length === 0) return null;
  const moreLabel = sanitizeText(raw.moreLabel, MAX_LABEL_LENGTH);
  return {
    buttons,
    menuItems,
    ...(moreLabel ? { moreLabel } : {}),
    ...(raw.keepVisible === true ? { keepVisible: true } : {}),
    ...(raw.dark === true ? { dark: true } : {}),
  };
}

/**
 * Computes overlay `WebContentsView` bounds anchored to the top-right corner of
 * `previewBounds`. Both compact pill bounds and menu-open bounds share the
 * exact same `top` (`previewBounds.y`) and `right` (`previewBounds.x + width`),
 * so `.pill { top: 10px; right: 10px }` never shifts by even 1px when the
 * custom dropdown menu opens or closes.
 *
 * When `menuOpen` is true, the transparent overlay expands to cover
 * `previewBounds` so the menu gets generous shadow buffer on left/bottom and
 * clicking anywhere outside the menu card immediately dismisses it.
 */
export function computeArtifactOverlayBounds(
  previewBounds: Electron.Rectangle,
  spec: ArtifactPreviewOverlaySpec,
  menuOpen = false,
): Electron.Rectangle {
  if (menuOpen) {
    return {
      x: Math.round(previewBounds.x),
      y: Math.round(previewBounds.y),
      width: Math.max(1, Math.round(previewBounds.width)),
      height: Math.max(1, Math.round(previewBounds.height)),
    };
  }
  const primaryCount = spec.buttons.length;
  const hasMore = spec.menuItems.length > 0;
  const totalButtons = primaryCount + (hasMore ? 1 : 0);
  const hasDivider = primaryCount > 0 && hasMore;
  const pillWidth =
    PILL_PADDING * 2 +
    totalButtons * BUTTON_SIZE +
    Math.max(0, totalButtons - 1) * BUTTON_GAP +
    (hasDivider ? DIVIDER_WIDTH : 0);

  const desiredWidth = Math.max(pillWidth + INSET_RIGHT * 2, OVERLAY_MIN_WIDTH);
  const desiredHeight = PILL_HEIGHT + INSET_TOP + TOOLTIP_PAD_BOTTOM;

  const width = Math.max(1, Math.min(previewBounds.width, desiredWidth));
  const height = Math.max(1, Math.min(previewBounds.height, desiredHeight));
  const rightEdge = previewBounds.x + previewBounds.width;
  const x = Math.max(previewBounds.x, Math.round(rightEdge - width));
  const y = Math.round(previewBounds.y);
  return { x, y, width, height };
}

/** Builds the self-contained zero-preload HTML for the transparent pill + custom menu view. */
export function renderArtifactOverlayHtml(): string {
  return `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'">
<style>
  *, *::before, *::after { box-sizing: border-box; }
  html, body {
    margin: 0;
    padding: 0;
    width: 100%;
    height: 100%;
    overflow: hidden;
    background: transparent;
    font-family: "Geist Variable", -apple-system, BlinkMacSystemFont, "PingFang SC", "Segoe UI", Roboto, sans-serif;
    -webkit-font-smoothing: antialiased;
    user-select: none;
    -webkit-user-select: none;
  }
  .backdrop {
    position: fixed;
    inset: 0;
    background: transparent;
    display: none;
    z-index: 1;
  }
  body.menu-open .backdrop {
    display: block;
  }
  .pill {
    position: fixed;
    top: ${INSET_TOP}px;
    right: ${INSET_RIGHT}px;
    height: ${PILL_HEIGHT}px;
    padding: ${PILL_PADDING}px;
    border-radius: 9px;
    display: inline-flex;
    align-items: center;
    gap: ${BUTTON_GAP}px;
    background: rgba(255, 255, 255, 0.96);
    border: 1px solid rgba(28, 25, 23, 0.11);
    box-shadow: 0 4px 14px rgba(28, 25, 23, 0.09), 0 1px 2px rgba(28, 25, 23, 0.05);
    color: #57534E;
    opacity: 0;
    transform: translateY(-1px);
    transition: opacity 150ms ease-out, transform 150ms ease-out;
    z-index: 3;
  }
  .pill.visible {
    opacity: 1;
    transform: translateY(0);
  }
  body.dark .pill {
    background: rgba(30, 30, 32, 0.94);
    border-color: rgba(255, 255, 255, 0.10);
    box-shadow: 0 6px 18px rgba(0, 0, 0, 0.42), 0 1px 2px rgba(0, 0, 0, 0.24);
    color: #A9A9B2;
  }
  .btn {
    width: ${BUTTON_SIZE}px;
    height: ${BUTTON_SIZE}px;
    padding: 0;
    border: 0;
    border-radius: 6px;
    background: transparent;
    color: inherit;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    cursor: pointer;
    outline: none;
    transition: background-color 120ms ease, color 120ms ease;
  }
  .btn:hover:not(:disabled) {
    background: #EFEFE9;
    color: #1A1A16;
  }
  .btn.active:not(:disabled) {
    background: #E9E9E3;
    color: #1A1A16;
  }
  body.dark .btn:hover:not(:disabled) {
    background: #2A2A2E;
    color: #F0F0F0;
  }
  body.dark .btn.active:not(:disabled) {
    background: #343438;
    color: #F0F0F0;
  }
  .btn:focus-visible {
    box-shadow: 0 0 0 2px rgba(26, 26, 22, 0.24);
  }
  body.dark .btn:focus-visible {
    box-shadow: 0 0 0 2px rgba(255, 255, 255, 0.28);
  }
  .btn:disabled {
    opacity: 0.45;
    cursor: default;
  }
  .divider {
    width: 1px;
    height: 14px;
    margin: 0 2px;
    background: rgba(28, 25, 23, 0.12);
    flex-shrink: 0;
  }
  body.dark .divider {
    background: rgba(255, 255, 255, 0.14);
  }
  .tip {
    position: fixed;
    top: ${INSET_TOP + PILL_HEIGHT + 6}px;
    right: ${INSET_RIGHT}px;
    max-width: calc(100vw - ${INSET_RIGHT * 2}px);
    padding: 5px 8px;
    border-radius: 6px;
    background: #1C1917;
    color: #FFFFFF;
    font-size: 11px;
    font-weight: 500;
    line-height: 1.15;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    pointer-events: none;
    box-shadow: 0 4px 12px rgba(0, 0, 0, 0.22);
    opacity: 0;
    transition: opacity 100ms ease-out;
    z-index: 2;
  }
  .tip.show { opacity: 1; }
  body.dark .tip {
    background: #F5F5F4;
    color: #1C1917;
  }
  .menu {
    position: fixed;
    top: ${INSET_TOP + PILL_HEIGHT + 6}px;
    right: ${INSET_RIGHT}px;
    min-width: 184px;
    max-width: 224px;
    padding: 4px;
    border-radius: 10px;
    background: #FFFFFF;
    box-shadow: 0 0 0 1px rgba(26, 25, 22, 0.08), 0 8px 24px -4px rgba(26, 25, 22, 0.12), 0 2px 6px rgba(26, 25, 22, 0.05);
    display: none;
    flex-direction: column;
    transform-origin: top right;
    opacity: 0;
    transform: scale(0.96) translateY(-2px);
    transition: opacity 150ms cubic-bezier(0, 0, 0.2, 1), transform 150ms cubic-bezier(0, 0, 0.2, 1);
    z-index: 4;
  }
  .menu.mounted {
    display: flex;
  }
  .menu.open {
    opacity: 1;
    transform: scale(1) translateY(0);
  }
  body.dark .menu {
    background: #1E1E20;
    box-shadow: 0 0 0 1px rgba(255, 255, 255, 0.10), 0 10px 28px rgba(0, 0, 0, 0.55);
  }
  .menu-sep {
    height: 1px;
    margin: 4px 6px;
    background: #ECECE8;
    flex-shrink: 0;
  }
  body.dark .menu-sep {
    background: #2D2D30;
  }
  .menu-item {
    height: 32px;
    width: 100%;
    padding: 0 8px;
    border: 0;
    border-radius: 6px;
    background: transparent;
    color: #1A1A16;
    font-family: inherit;
    font-size: 13px;
    font-weight: 470;
    line-height: 1;
    letter-spacing: -0.005em;
    white-space: nowrap;
    display: flex;
    align-items: center;
    gap: 8px;
    text-align: left;
    cursor: pointer;
    outline: none;
    transition: background-color 110ms ease, color 110ms ease;
  }
  .menu-item .mi-icon {
    width: 14px;
    height: 14px;
    flex-shrink: 0;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    color: #737267;
    transition: color 110ms ease;
  }
  .menu-item .mi-label {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .menu-item:hover:not(:disabled),
  .menu-item.focused:not(:disabled) {
    background: #F4F4F0;
    color: #1A1A16;
  }
  .menu-item:hover:not(:disabled) .mi-icon,
  .menu-item.focused:not(:disabled) .mi-icon {
    color: #1A1A16;
  }
  .menu-item.danger {
    color: #C6360B;
  }
  .menu-item.danger .mi-icon {
    color: #C6360B;
  }
  .menu-item.danger:hover:not(:disabled),
  .menu-item.danger.focused:not(:disabled) {
    background: rgba(198, 54, 11, 0.08);
    color: #C6360B;
  }
  .menu-item.danger:hover:not(:disabled) .mi-icon,
  .menu-item.danger.focused:not(:disabled) .mi-icon {
    color: #C6360B;
  }
  body.dark .menu-item {
    color: #F0F0F0;
  }
  body.dark .menu-item .mi-icon {
    color: #A9A9B2;
  }
  body.dark .menu-item:hover:not(:disabled),
  body.dark .menu-item.focused:not(:disabled) {
    background: #2A2A2E;
    color: #F0F0F0;
  }
  body.dark .menu-item:hover:not(:disabled) .mi-icon,
  body.dark .menu-item.focused:not(:disabled) .mi-icon {
    color: #F0F0F0;
  }
  body.dark .menu-item.danger {
    color: #FC7C73;
  }
  body.dark .menu-item.danger .mi-icon {
    color: #FC7C73;
  }
  body.dark .menu-item.danger:hover:not(:disabled),
  body.dark .menu-item.danger.focused:not(:disabled) {
    background: rgba(252, 124, 115, 0.12);
    color: #FC7C73;
  }
  body.dark .menu-item.danger:hover:not(:disabled) .mi-icon,
  body.dark .menu-item.danger.focused:not(:disabled) .mi-icon {
    color: #FC7C73;
  }
  .menu-item:disabled {
    opacity: 0.45;
    cursor: default;
  }
  @keyframes spin {
    to { transform: rotate(360deg); }
  }
  .spin {
    animation: spin 0.9s linear infinite;
  }
  @media (prefers-reduced-motion: reduce) {
    .pill, .btn, .tip, .menu, .menu-item { transition: none !important; transform: none !important; }
    .spin { animation: none !important; }
  }
</style>
</head>
<body>
<div id="backdrop" class="backdrop" aria-hidden="true"></div>
<div id="pill" class="pill" role="toolbar"></div>
<div id="tip" class="tip" role="tooltip"></div>
<div id="menu" class="menu" role="menu"></div>
<script>
(function() {
  const ICONS = {
    "open-default": '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M11 4H6a2 2 0 0 0-2 2v12a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-5"/><path d="M15 4h5v5"/><path d="M10 14L20 4"/></svg>',
    "download": '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 4v11"/><path d="M7.5 10.5L12 15l4.5-4.5"/><path d="M4 17.5V19a1.5 1.5 0 0 0 1.5 1.5h13A1.5 1.5 0 0 0 20 19v-1.5"/></svg>',
    "reveal": '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 7a2 2 0 0 1 2-2h4.2l2 2H19a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z"/></svg>',
    "retry": '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M20 11a8 8 0 1 0-2.1 5.4"/><path d="M20 4v7h-7"/></svg>',
    "cancel": '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><path d="M6 6l12 12M18 6L6 18"/></svg>',
    "spinner": '<svg class="spin" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><path d="M12 3a9 9 0 1 0 9 9"/></svg>',
    "open-document": '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z"/><path d="M14 3v5h5"/><path d="M9 13h6"/><path d="M9 17h4"/></svg>',
    "copy-link": '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>',
    "rename": '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M15.5 4.5l4 4L8 20H4v-4L15.5 4.5z"/><path d="M13 7l4 4"/></svg>',
    "duplicate": '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/></svg>',
    "history": '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="8.5"/><path d="M12 7.5v4.5l3 2"/></svg>',
    "delete": '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M4.5 7h15"/><path d="M9.5 4h5"/><path d="M6.5 7l1 12.5a1.5 1.5 0 0 0 1.5 1.5h6a1.5 1.5 0 0 0 1.5-1.5L17.5 7"/><path d="M10 11v6"/><path d="M14 11v6"/></svg>',
    "more": '<svg width="14" height="14" viewBox="0 0 24 24" fill="currentColor"><circle cx="5.5" cy="12" r="1.65"/><circle cx="12" cy="12" r="1.65"/><circle cx="18.5" cy="12" r="1.65"/></svg>'
  };

  const backdrop = document.getElementById("backdrop");
  const pill = document.getElementById("pill");
  const tip = document.getElementById("tip");
  const menu = document.getElementById("menu");
  let hovered = false;
  let focused = false;
  let activeTipBtn = null;
  let uiFlushToken = 0;
  let lastUiKey = "";
  let lastSpecKey = "";
  let lastMenuKey = "";
  let menuOpen = false;
  let activeMenuIndex = -1;

  function signal(url) {
    window.location.href = url;
  }

  function flushUiState() {
    const nextKey = (hovered ? "1" : "0") + "/" + (focused ? "1" : "0");
    if (nextKey === lastUiKey) return;
    lastUiKey = nextKey;
    const token = ++uiFlushToken;
    queueMicrotask(() => {
      if (token !== uiFlushToken) return;
      signal("${UI_URL_PREFIX}" + nextKey);
    });
  }

  function positionTip() {
    if (!activeTipBtn || menuOpen) return;
    const btnRect = activeTipBtn.getBoundingClientRect();
    const tipRect = tip.getBoundingClientRect();
    const centerRight = window.innerWidth - (btnRect.left + btnRect.width / 2);
    const half = tipRect.width / 2;
    const rightPos = Math.max(${INSET_RIGHT}, Math.min(window.innerWidth - tipRect.width - ${INSET_RIGHT}, centerRight - half));
    tip.style.right = Math.round(rightPos) + "px";
  }

  function showTip(btn, text) {
    if (!text || menuOpen) {
      hideTip();
      return;
    }
    activeTipBtn = btn;
    tip.textContent = text;
    tip.classList.add("show");
    positionTip();
  }

  function hideTip() {
    activeTipBtn = null;
    tip.classList.remove("show");
  }

  function enabledMenuButtons() {
    return Array.from(menu.querySelectorAll(".menu-item:not(:disabled)"));
  }

  function setMenuFocusIndex(index) {
    const items = enabledMenuButtons();
    for (const el of menu.querySelectorAll(".menu-item")) {
      el.classList.remove("focused");
    }
    if (items.length === 0 || index < 0) {
      activeMenuIndex = -1;
      return;
    }
    activeMenuIndex = ((index % items.length) + items.length) % items.length;
    const target = items[activeMenuIndex];
    target.classList.add("focused");
    target.focus();
  }

  function requestCloseMenu() {
    if (!menuOpen) return;
    uiFlushToken++;
    hideTip();
    signal("${MENU_URL_PREFIX}close");
  }

  backdrop.addEventListener("pointerdown", (ev) => {
    ev.preventDefault();
    requestCloseMenu();
  });

  document.addEventListener("keydown", (ev) => {
    if (!menuOpen) return;
    if (ev.key === "Escape") {
      ev.preventDefault();
      requestCloseMenu();
      return;
    }
    const items = enabledMenuButtons();
    if (items.length === 0) return;
    if (ev.key === "ArrowDown") {
      ev.preventDefault();
      setMenuFocusIndex(activeMenuIndex < 0 ? 0 : activeMenuIndex + 1);
      return;
    }
    if (ev.key === "ArrowUp") {
      ev.preventDefault();
      setMenuFocusIndex(activeMenuIndex < 0 ? items.length - 1 : activeMenuIndex - 1);
      return;
    }
    if (ev.key === "Home") {
      ev.preventDefault();
      setMenuFocusIndex(0);
      return;
    }
    if (ev.key === "End") {
      ev.preventDefault();
      setMenuFocusIndex(items.length - 1);
      return;
    }
    if ((ev.key === "Enter" || ev.key === " ") && activeMenuIndex >= 0 && items[activeMenuIndex]) {
      ev.preventDefault();
      items[activeMenuIndex].click();
    }
  });

  window.addEventListener("resize", positionTip);

  pill.addEventListener("pointerenter", () => {
    hovered = true;
    flushUiState();
  });
  pill.addEventListener("pointerleave", () => {
    hovered = false;
    hideTip();
    flushUiState();
  });
  pill.addEventListener("focusin", () => {
    focused = true;
    flushUiState();
  });
  pill.addEventListener("focusout", (e) => {
    if (!pill.contains(e.relatedTarget) && !menu.contains(e.relatedTarget)) {
      focused = false;
      hideTip();
      flushUiState();
    }
  });

  function renderButtons(spec) {
    const key = JSON.stringify({ b: spec.buttons, m: spec.menuItems.length > 0, l: spec.moreLabel || "" });
    if (key === lastSpecKey) return;
    lastSpecKey = key;
    activeTipBtn = null;
    pill.textContent = "";
    const hasMore = spec.menuItems.length > 0;
    for (const item of spec.buttons) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "btn";
      btn.dataset.actionId = item.id;
      btn.setAttribute("aria-label", item.label);
      if (item.disabled) btn.disabled = true;
      btn.innerHTML = ICONS[item.icon] || ICONS["open-default"];
      btn.addEventListener("pointerenter", () => showTip(btn, item.label));
      btn.addEventListener("pointerleave", hideTip);
      btn.addEventListener("focus", () => showTip(btn, item.label));
      btn.addEventListener("blur", hideTip);
      btn.addEventListener("click", (ev) => {
        ev.preventDefault();
        if (!btn.disabled) {
          uiFlushToken++;
          hideTip();
          signal("${ACTION_URL_PREFIX}" + encodeURIComponent(item.id));
        }
      });
      pill.appendChild(btn);
    }
    if (spec.buttons.length > 0 && hasMore) {
      const div = document.createElement("span");
      div.className = "divider";
      div.setAttribute("aria-hidden", "true");
      pill.appendChild(div);
    }
    if (hasMore) {
      const more = document.createElement("button");
      more.type = "button";
      more.className = "btn" + (menuOpen ? " active" : "");
      more.dataset.moreButton = "true";
      const label = spec.moreLabel || "More actions";
      more.setAttribute("aria-label", label);
      more.setAttribute("aria-haspopup", "menu");
      more.setAttribute("aria-expanded", menuOpen ? "true" : "false");
      more.innerHTML = ICONS["more"];
      more.addEventListener("pointerenter", () => showTip(more, label));
      more.addEventListener("pointerleave", hideTip);
      more.addEventListener("focus", () => showTip(more, label));
      more.addEventListener("blur", hideTip);
      more.addEventListener("click", (ev) => {
        ev.preventDefault();
        uiFlushToken++;
        hideTip();
        signal("${MENU_URL_PREFIX}" + (menuOpen ? "close" : "open"));
      });
      pill.appendChild(more);
    }
  }

  function renderMenu(spec) {
    const key = JSON.stringify(spec.menuItems);
    if (key === lastMenuKey) return;
    lastMenuKey = key;
    menu.textContent = "";
    activeMenuIndex = -1;
    let renderedCount = 0;
    for (const item of spec.menuItems) {
      if (item.separatorBefore && renderedCount > 0) {
        const sep = document.createElement("div");
        sep.className = "menu-sep";
        sep.setAttribute("role", "separator");
        menu.appendChild(sep);
      }
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "menu-item" + (item.danger ? " danger" : "");
      btn.setAttribute("role", "menuitem");
      btn.dataset.menuActionId = item.id;
      if (item.disabled) btn.disabled = true;
      const iconKey = item.icon && ICONS[item.icon] ? item.icon : null;
      if (iconKey) {
        const iconSpan = document.createElement("span");
        iconSpan.className = "mi-icon";
        iconSpan.setAttribute("aria-hidden", "true");
        iconSpan.innerHTML = ICONS[iconKey];
        btn.appendChild(iconSpan);
      }
      const labelSpan = document.createElement("span");
      labelSpan.className = "mi-label";
      labelSpan.textContent = item.label;
      btn.appendChild(labelSpan);
      btn.addEventListener("pointerenter", () => {
        if (btn.disabled) return;
        const enabled = enabledMenuButtons();
        const idx = enabled.indexOf(btn);
        for (const el of menu.querySelectorAll(".menu-item")) {
          el.classList.remove("focused");
        }
        activeMenuIndex = idx;
      });
      btn.addEventListener("click", (ev) => {
        ev.preventDefault();
        if (btn.disabled) return;
        uiFlushToken++;
        hideTip();
        signal("${ACTION_URL_PREFIX}" + encodeURIComponent(item.id));
      });
      menu.appendChild(btn);
      renderedCount++;
    }
  }

  window.__updateOverlay = function(payload) {
    const wasMenuOpen = menuOpen;
    document.body.classList.toggle("dark", Boolean(payload.dark));
    menuOpen = Boolean(payload.menuOpen);
    document.body.classList.toggle("menu-open", menuOpen);
    if (payload.spec) {
      renderButtons(payload.spec);
      renderMenu(payload.spec);
    }
    const moreBtn = pill.querySelector("[data-more-button]");
    if (moreBtn) {
      moreBtn.classList.toggle("active", menuOpen);
      moreBtn.setAttribute("aria-expanded", menuOpen ? "true" : "false");
      if (wasMenuOpen && !menuOpen && document.activeElement === moreBtn) {
        moreBtn.blur();
      }
    }
    if (menuOpen) {
      hideTip();
      menu.classList.add("mounted");
      if (!wasMenuOpen) {
        activeMenuIndex = -1;
        for (const el of menu.querySelectorAll(".menu-item")) {
          el.classList.remove("focused");
        }
        requestAnimationFrame(() => {
          if (menuOpen) menu.classList.add("open");
        });
      } else {
        menu.classList.add("open");
      }
    } else {
      activeMenuIndex = -1;
      menu.classList.remove("open");
      menu.classList.remove("mounted");
    }
    if (payload.visible) {
      pill.classList.add("visible");
    } else {
      hideTip();
      pill.classList.remove("visible");
      if (document.activeElement instanceof HTMLElement) {
        document.activeElement.blur();
      }
    }
  };
})();
</script>
</body>
</html>`;
}

export interface ArtifactPreviewOverlayHost {
  window(): BaseWindow | undefined;
  onAction(previewId: string, actionId: string): void;
  cursorPoint?(): Electron.Point | undefined;
}

interface OverlayTarget {
  readonly id: string;
  bounds: Electron.Rectangle;
  spec: ArtifactPreviewOverlaySpec;
}

/**
 * Manages the single shared transparent native overlay view layered above the
 * active HTML artifact preview `WebContentsView`.
 */
export class ArtifactPreviewOverlay {
  readonly #host: ArtifactPreviewOverlayHost;
  readonly #specs = new Map<string, ArtifactPreviewOverlaySpec>();
  #view: WebContentsView | undefined;
  #viewReady = false;
  #attachedWindow: BaseWindow | undefined;
  #windowBlurListener: (() => void) | undefined;
  #active: OverlayTarget | undefined;
  #lastOverlayBounds: Electron.Rectangle | undefined;
  #pollTimer: NodeJS.Timeout | undefined;
  #leaveTimer: NodeJS.Timeout | undefined;
  #hideTimer: NodeJS.Timeout | undefined;
  #cursorInside = false;
  #pillHovered = false;
  #pillFocused = false;
  #menuOpen = false;
  #visible = false;

  constructor(host: ArtifactPreviewOverlayHost) {
    this.#host = host;
  }

  setSpec(id: string, spec: ArtifactPreviewOverlaySpec | null): void {
    if (!spec) {
      this.#specs.delete(id);
      if (this.#active?.id === id) {
        this.hideFor(id);
      }
      return;
    }
    this.#specs.set(id, spec);
    if (this.#active?.id === id) {
      this.#active.spec = spec;
      if (this.#menuOpen && spec.menuItems.length === 0) {
        this.#menuOpen = false;
      }
      this.#syncVisibility(true);
    }
  }

  syncPreview(id: string, bounds: Electron.Rectangle): void {
    const spec = this.#specs.get(id);
    if (!spec) {
      if (this.#active?.id === id) this.hideFor(id);
      return;
    }
    const switched = this.#active?.id !== id;
    if (switched) {
      this.#resetInteractionState();
    }
    this.#active = { id, bounds, spec };
    this.#ensureView();
    this.#ensurePolling();
    this.#pollCursorOnce();
    this.#syncVisibility(switched);
  }

  hideFor(id: string): void {
    if (this.#active?.id !== id) return;
    this.#active = undefined;
    this.#clearTimers();
    this.#resetInteractionState();
    this.#visible = false;
    this.#lastOverlayBounds = undefined;
    if (this.#view && !this.#view.webContents.isDestroyed()) {
      this.#view.setVisible(false);
    }
  }

  removePreview(id: string): void {
    this.#specs.delete(id);
    this.hideFor(id);
  }

  /** Programmatically sets hover state (used by unit tests and cursor polling). */
  setHoveredForTesting(hovered: boolean): void {
    this.#onCursorPresenceChange(hovered);
  }

  dispose(): void {
    this.#specs.clear();
    this.#active = undefined;
    this.#clearTimers();
    this.#resetInteractionState();
    this.#visible = false;
    this.#lastOverlayBounds = undefined;
    this.#detachWindowBlur();
    const view = this.#view;
    this.#view = undefined;
    this.#viewReady = false;
    const window = this.#attachedWindow;
    this.#attachedWindow = undefined;
    if (view) {
      if (window && !window.isDestroyed()) {
        try {
          window.contentView.removeChildView(view);
        } catch {
          // Already detached.
        }
      }
      if (!view.webContents.isDestroyed()) {
        view.webContents.close();
      }
    }
  }

  #resetInteractionState(): void {
    this.#cursorInside = false;
    this.#pillHovered = false;
    this.#pillFocused = false;
    this.#menuOpen = false;
  }

  #clearTimers(): void {
    if (this.#pollTimer) {
      clearInterval(this.#pollTimer);
      this.#pollTimer = undefined;
    }
    if (this.#leaveTimer) {
      clearTimeout(this.#leaveTimer);
      this.#leaveTimer = undefined;
    }
    if (this.#hideTimer) {
      clearTimeout(this.#hideTimer);
      this.#hideTimer = undefined;
    }
  }

  #attachWindowBlur(window: BaseWindow): void {
    this.#detachWindowBlur();
    if (typeof window.on !== "function") return;
    const onBlur = () => {
      if (this.#menuOpen) {
        this.#closeCustomMenu();
      }
    };
    window.on("blur", onBlur);
    this.#windowBlurListener = () => {
      if (!window.isDestroyed() && typeof window.off === "function") {
        window.off("blur", onBlur);
      }
    };
  }

  #detachWindowBlur(): void {
    this.#windowBlurListener?.();
    this.#windowBlurListener = undefined;
  }

  #ensureView(): void {
    const window = this.#host.window();
    if (!window || window.isDestroyed()) return;
    if (this.#view && !this.#view.webContents.isDestroyed()) {
      if (this.#attachedWindow !== window) {
        if (this.#attachedWindow && !this.#attachedWindow.isDestroyed()) {
          try {
            this.#attachedWindow.contentView.removeChildView(this.#view);
          } catch {
            // Ignore detach failure.
          }
        }
        window.contentView.addChildView(this.#view);
        this.#attachedWindow = window;
        this.#attachWindowBlur(window);
      } else {
        // Re-adding ensures the overlay stays at the top of the z-order above
        // newly attached artifact WebContentsViews.
        window.contentView.addChildView(this.#view);
      }
      return;
    }

    const view = new WebContentsView({
      webPreferences: {
        sandbox: true,
        contextIsolation: true,
        nodeIntegration: false,
        webSecurity: true,
        backgroundThrottling: false,
      },
    });
    view.setBackgroundColor("#00000000");
    view.setVisible(false);
    window.contentView.addChildView(view);
    this.#view = view;
    this.#viewReady = false;
    this.#attachedWindow = window;
    this.#attachWindowBlur(window);

    const contents = view.webContents;
    contents.setWindowOpenHandler(() => ({ action: "deny" }));
    contents.on("will-navigate", (event, url) => {
      event.preventDefault();
      this.#handleOverlaySignal(url);
    });
    contents.on("blur", () => {
      if (this.#menuOpen) {
        this.#closeCustomMenu();
      }
    });
    contents.on("did-finish-load", () => {
      this.#viewReady = true;
      if (this.#active) {
        this.#pushPayload();
      }
    });
    const htmlUrl = `data:text/html;charset=utf-8,${encodeURIComponent(renderArtifactOverlayHtml())}`;
    contents.loadURL(htmlUrl).catch(() => undefined);
  }

  #handleOverlaySignal(url: string): void {
    const active = this.#active;
    if (!active) return;

    if (url.startsWith(ACTION_URL_PREFIX)) {
      const actionId = decodeURIComponent(url.slice(ACTION_URL_PREFIX.length));
      const allowedButton = active.spec.buttons.some(
        (b) => b.id === actionId && !b.disabled,
      );
      const allowedMenu = active.spec.menuItems.some(
        (m) => m.id === actionId && !m.disabled,
      );
      if (this.#menuOpen) {
        this.#closeCustomMenu();
      }
      if (allowedButton || allowedMenu) {
        this.#host.onAction(active.id, actionId);
      }
      return;
    }

    if (url.startsWith(MENU_URL_PREFIX)) {
      const action = url.slice(MENU_URL_PREFIX.length);
      if (action === "open" && active.spec.menuItems.length > 0) {
        this.#openCustomMenu();
      } else if (action === "close") {
        this.#closeCustomMenu();
      }
      return;
    }

    if (url.startsWith(UI_URL_PREFIX)) {
      const [h, f] = url.slice(UI_URL_PREFIX.length).split("/");
      this.#pillHovered = h === "1";
      this.#pillFocused = f === "1";
      this.#syncVisibility(false);
    }
  }

  #openCustomMenu(): void {
    const active = this.#active;
    if (!active || active.spec.menuItems.length === 0) return;
    if (this.#menuOpen) return;
    this.#menuOpen = true;
    this.#syncVisibility(true);
    if (
      this.#view &&
      !this.#view.webContents.isDestroyed() &&
      typeof this.#view.webContents.focus === "function"
    ) {
      this.#view.webContents.focus();
    }
  }

  #closeCustomMenu(): void {
    if (!this.#menuOpen) return;
    this.#menuOpen = false;
    this.#pollCursorOnce();
    this.#syncVisibility(true);
  }

  #ensurePolling(): void {
    if (this.#pollTimer) return;
    this.#pollTimer = setInterval(() => {
      this.#pollCursorOnce();
    }, CURSOR_POLL_MS);
    this.#pollTimer.unref?.();
  }

  #pollCursorOnce(): void {
    const active = this.#active;
    const window = this.#host.window();
    if (!active || !window || window.isDestroyed()) {
      this.#onCursorPresenceChange(false);
      return;
    }
    if (
      (typeof window.isVisible === "function" && !window.isVisible()) ||
      (typeof window.isMinimized === "function" && window.isMinimized())
    ) {
      this.#onCursorPresenceChange(false);
      return;
    }
    let pt: Electron.Point | undefined;
    try {
      pt = this.#host.cursorPoint
        ? this.#host.cursorPoint()
        : screen?.getCursorScreenPoint?.();
    } catch {
      pt = undefined;
    }
    if (!pt || typeof window.getContentBounds !== "function") return;
    const content = window.getContentBounds();
    const relX = pt.x - content.x;
    const relY = pt.y - content.y;
    const b = active.bounds;
    const inside =
      relX >= b.x &&
      relX <= b.x + b.width &&
      relY >= b.y &&
      relY <= b.y + b.height;
    this.#onCursorPresenceChange(inside);
  }

  #onCursorPresenceChange(inside: boolean): void {
    if (inside === this.#cursorInside) return;
    this.#cursorInside = inside;
    if (!inside) {
      // The overlay pill lives strictly inside `active.bounds`, so once the OS
      // cursor exits the preview rectangle the pointer cannot still be hovering
      // the pill (Chromium can skip `pointerleave` on fast exits).
      this.#pillHovered = false;
    }
    this.#syncVisibility(false);
  }

  #shouldBeVisible(): boolean {
    const active = this.#active;
    if (!active) return false;
    return (
      this.#cursorInside ||
      this.#pillHovered ||
      this.#pillFocused ||
      this.#menuOpen ||
      Boolean(active.spec.keepVisible)
    );
  }

  #syncVisibility(forcePush: boolean): void {
    const active = this.#active;
    if (!active) return;

    const wantVisible = this.#shouldBeVisible();
    if (wantVisible) {
      if (this.#leaveTimer) {
        clearTimeout(this.#leaveTimer);
        this.#leaveTimer = undefined;
      }
      if (this.#hideTimer) {
        clearTimeout(this.#hideTimer);
        this.#hideTimer = undefined;
      }
      const changed = !this.#visible;
      this.#visible = true;
      this.#applyOverlayBounds();
      if (this.#view && !this.#view.webContents.isDestroyed()) {
        this.#view.setVisible(true);
      }
      if (changed || forcePush) {
        this.#pushPayload();
      }
      return;
    }

    if (!this.#visible) {
      if (forcePush) {
        this.#applyOverlayBounds();
        this.#pushPayload();
      }
      return;
    }

    // Always shrink back to compact bounds immediately if the menu just closed.
    this.#applyOverlayBounds();
    if (forcePush) {
      this.#pushPayload();
    }

    if (!this.#leaveTimer) {
      this.#leaveTimer = setTimeout(() => {
        this.#leaveTimer = undefined;
        if (this.#shouldBeVisible()) return;
        this.#visible = false;
        this.#pushPayload();
        this.#hideTimer = setTimeout(() => {
          this.#hideTimer = undefined;
          if (
            !this.#visible &&
            this.#view &&
            !this.#view.webContents.isDestroyed()
          ) {
            this.#view.setVisible(false);
          }
        }, FADE_OUT_MS);
        this.#hideTimer.unref?.();
      }, LEAVE_DELAY_MS);
      this.#leaveTimer.unref?.();
    }
  }

  #applyOverlayBounds(): void {
    const active = this.#active;
    const view = this.#view;
    if (!active || !view || view.webContents.isDestroyed()) return;
    const next = computeArtifactOverlayBounds(
      active.bounds,
      active.spec,
      this.#menuOpen,
    );
    const prev = this.#lastOverlayBounds;
    if (
      prev &&
      prev.x === next.x &&
      prev.y === next.y &&
      prev.width === next.width &&
      prev.height === next.height
    ) {
      return;
    }
    this.#lastOverlayBounds = next;
    view.setBounds(next);
  }

  #pushPayload(): void {
    const active = this.#active;
    const view = this.#view;
    if (
      !active ||
      !view ||
      !this.#viewReady ||
      view.webContents.isDestroyed()
    ) {
      return;
    }
    const payload = {
      visible: this.#visible,
      dark: Boolean(active.spec.dark),
      menuOpen: this.#menuOpen,
      spec: active.spec,
    };
    const js = `window.__updateOverlay && window.__updateOverlay(${JSON.stringify(payload)});`;
    void view.webContents.executeJavaScript(js).catch(() => undefined);
  }
}
