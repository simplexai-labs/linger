// Self-contained zero-preload HTML/CSS/JS template and geometry constants for
// the transparent HTML artifact hover porcelain pill and Linger-styled custom
// dropdown menu `WebContentsView`.

export const OVERLAY_PILL_HEIGHT = 34;
export const OVERLAY_PILL_PADDING = 3;
export const OVERLAY_BUTTON_SIZE = 28;
export const OVERLAY_BUTTON_GAP = 2;
export const OVERLAY_DIVIDER_WIDTH = 5;
export const OVERLAY_INSET_TOP = 10;
export const OVERLAY_INSET_RIGHT = 10;
export const OVERLAY_COMPACT_PAD_LEFT = 8;
export const OVERLAY_COMPACT_PAD_BOTTOM = 10;
export const OVERLAY_TOOLTIP_PAD_BOTTOM = 44;
export const OVERLAY_MIN_WIDTH = 184;

export const OVERLAY_ACTION_URL_PREFIX =
  "https://overlay.linger.invalid/action/";
export const OVERLAY_MENU_URL_PREFIX = "https://overlay.linger.invalid/menu/";
export const OVERLAY_UI_URL_PREFIX = "https://overlay.linger.invalid/ui/";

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
    pointer-events: none;
    font-family: "Geist Variable", -apple-system, BlinkMacSystemFont, "PingFang SC", "Segoe UI", Roboto, sans-serif;
    -webkit-font-smoothing: antialiased;
    user-select: none;
    -webkit-user-select: none;
  }
  .backdrop {
    position: fixed;
    inset: 0;
    background: transparent;
    pointer-events: none;
    display: none;
    z-index: 1;
  }
  body.menu-open .backdrop {
    display: block;
    pointer-events: auto;
  }
  .pill {
    position: fixed;
    top: ${OVERLAY_INSET_TOP}px;
    right: ${OVERLAY_INSET_RIGHT}px;
    height: ${OVERLAY_PILL_HEIGHT}px;
    padding: ${OVERLAY_PILL_PADDING}px;
    border-radius: 9px;
    display: inline-flex;
    align-items: center;
    gap: ${OVERLAY_BUTTON_GAP}px;
    background: rgba(255, 255, 255, 0.96);
    border: 1px solid rgba(28, 25, 23, 0.11);
    box-shadow: 0 4px 14px rgba(28, 25, 23, 0.09), 0 1px 2px rgba(28, 25, 23, 0.05);
    color: #57534E;
    pointer-events: auto;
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
    width: ${OVERLAY_BUTTON_SIZE}px;
    height: ${OVERLAY_BUTTON_SIZE}px;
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
    top: ${OVERLAY_INSET_TOP + OVERLAY_PILL_HEIGHT + 6}px;
    right: ${OVERLAY_INSET_RIGHT}px;
    max-width: calc(100vw - ${OVERLAY_INSET_RIGHT * 2}px);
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
    top: ${OVERLAY_INSET_TOP + OVERLAY_PILL_HEIGHT + 6}px;
    right: ${OVERLAY_INSET_RIGHT}px;
    min-width: 184px;
    max-width: 224px;
    padding: 4px;
    border-radius: 10px;
    background: #FFFFFF;
    box-shadow: 0 0 0 1px rgba(26, 25, 22, 0.08), 0 8px 24px -4px rgba(26, 25, 22, 0.12), 0 2px 6px rgba(26, 25, 22, 0.05);
    pointer-events: auto;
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
    const token = ++uiFlushToken;
    if (nextKey === lastUiKey) return;
    queueMicrotask(() => {
      if (token !== uiFlushToken) return;
      lastUiKey = nextKey;
      signal("${OVERLAY_UI_URL_PREFIX}" + nextKey);
    });
  }

  function positionTip() {
    if (!activeTipBtn || menuOpen) return;
    const btnRect = activeTipBtn.getBoundingClientRect();
    const tipRect = tip.getBoundingClientRect();
    const centerRight = window.innerWidth - (btnRect.left + btnRect.width / 2);
    const half = tipRect.width / 2;
    const rightPos = Math.max(${OVERLAY_INSET_RIGHT}, Math.min(window.innerWidth - tipRect.width - ${OVERLAY_INSET_RIGHT}, centerRight - half));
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
    signal("${OVERLAY_MENU_URL_PREFIX}close");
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
  window.addEventListener("blur", () => {
    focused = false;
    hideTip();
    flushUiState();
  });

  pill.addEventListener("pointerenter", () => {
    hovered = true;
    flushUiState();
  });
  pill.addEventListener("pointerleave", () => {
    hovered = false;
    hideTip();
    flushUiState();
  });
  document.addEventListener("focusin", (e) => {
    if (pill.contains(e.target) || menu.contains(e.target)) {
      focused = true;
      flushUiState();
    }
  });
  document.addEventListener("focusout", (e) => {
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
    if (document.activeElement instanceof HTMLElement && pill.contains(document.activeElement)) {
      document.activeElement.blur();
      focused = false;
    }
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
          signal("${OVERLAY_ACTION_URL_PREFIX}" + encodeURIComponent(item.id));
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
        signal("${OVERLAY_MENU_URL_PREFIX}" + (menuOpen ? "close" : "open"));
      });
      pill.appendChild(more);
    }
  }

  function renderMenu(spec) {
    const key = JSON.stringify(spec.menuItems);
    if (key === lastMenuKey) return;
    lastMenuKey = key;
    if (document.activeElement instanceof HTMLElement && menu.contains(document.activeElement)) {
      document.activeElement.blur();
      focused = false;
    }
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
        signal("${OVERLAY_ACTION_URL_PREFIX}" + encodeURIComponent(item.id));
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
      if (wasMenuOpen) {
        if (document.activeElement instanceof HTMLElement) {
          document.activeElement.blur();
        }
        focused = false;
        lastUiKey = (hovered ? "1" : "0") + "/0";
        uiFlushToken++;
      }
    }
    if (payload.visible) {
      pill.classList.add("visible");
      if (payload.clearHover) {
        hideTip();
        hovered = false;
        lastUiKey = "0/" + (focused ? "1" : "0");
        uiFlushToken++;
      }
    } else {
      hideTip();
      pill.classList.remove("visible");
      if (document.activeElement instanceof HTMLElement) {
        document.activeElement.blur();
      }
      hovered = false;
      focused = false;
      lastUiKey = "0/0";
      uiFlushToken++;
    }
  };
})();
</script>
</body>
</html>`;
}
