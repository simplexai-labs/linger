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
import {
  OVERLAY_ACTION_URL_PREFIX,
  OVERLAY_BUTTON_GAP,
  OVERLAY_BUTTON_SIZE,
  OVERLAY_COMPACT_PAD_BOTTOM,
  OVERLAY_COMPACT_PAD_LEFT,
  OVERLAY_DIVIDER_WIDTH,
  OVERLAY_INSET_RIGHT,
  OVERLAY_INSET_TOP,
  OVERLAY_MENU_URL_PREFIX,
  OVERLAY_MIN_WIDTH,
  OVERLAY_PILL_HEIGHT,
  OVERLAY_PILL_PADDING,
  OVERLAY_TOOLTIP_PAD_BOTTOM,
  OVERLAY_UI_URL_PREFIX,
  renderArtifactOverlayHtml,
} from "./artifact-preview-overlay-html.js";

export { renderArtifactOverlayHtml };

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

const CURSOR_POLL_MS = 60;
const LEAVE_DELAY_MS = 200;
const FADE_OUT_MS = 160;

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

export interface ArtifactOverlayBoundsOptions {
  readonly menuOpen?: boolean;
  readonly expanded?: boolean;
}

/**
 * Computes overlay `WebContentsView` bounds anchored to the top-right corner of
 * `previewBounds`. Compact pill bounds, tooltip-expanded bounds, and menu-open
 * bounds share the exact same `top` (`previewBounds.y`) and `right`
 * (`previewBounds.x + width`), so `.pill { top: 10px; right: 10px }` never
 * shifts by even 1px across state transitions.
 *
 * Because Electron `WebContentsView` captures pointer/wheel events across its
 * entire bounds rectangle regardless of CSS `pointer-events`, the view hugs the
 * pill tightly while idle-hovering over the preview (`!menuOpen && !expanded`),
 * expands to include tooltip headroom only while the pill itself is hovered or
 * focused (`expanded: true`), and expands across `previewBounds` only while
 * `menuOpen` is true so clicks outside the menu dismiss it cleanly.
 */
export function computeArtifactOverlayBounds(
  previewBounds: Electron.Rectangle,
  spec: ArtifactPreviewOverlaySpec,
  options: ArtifactOverlayBoundsOptions = {},
): Electron.Rectangle {
  if (options.menuOpen) {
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
    OVERLAY_PILL_PADDING * 2 +
    totalButtons * OVERLAY_BUTTON_SIZE +
    Math.max(0, totalButtons - 1) * OVERLAY_BUTTON_GAP +
    (hasDivider ? OVERLAY_DIVIDER_WIDTH : 0);

  const desiredWidth = options.expanded
    ? Math.max(pillWidth + OVERLAY_INSET_RIGHT * 2, OVERLAY_MIN_WIDTH)
    : pillWidth + OVERLAY_INSET_RIGHT + OVERLAY_COMPACT_PAD_LEFT;
  const desiredHeight = options.expanded
    ? OVERLAY_PILL_HEIGHT + OVERLAY_INSET_TOP + OVERLAY_TOOLTIP_PAD_BOTTOM
    : OVERLAY_PILL_HEIGHT + OVERLAY_INSET_TOP + OVERLAY_COMPACT_PAD_BOTTOM;

  const width = Math.max(1, Math.min(previewBounds.width, desiredWidth));
  const height = Math.max(1, Math.min(previewBounds.height, desiredHeight));
  const rightEdge = previewBounds.x + previewBounds.width;
  const x = Math.max(previewBounds.x, Math.round(rightEdge - width));
  const y = Math.round(previewBounds.y);
  return { x, y, width, height };
}

export interface ArtifactPreviewOverlayHost {
  window(): BaseWindow | undefined;
  onAction(previewId: string, actionId: string): void;
  restoreFocus?(): void;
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
    const wasDark = Boolean(this.#active.spec.dark);
    this.#active = undefined;
    this.#clearTimers();
    this.#resetInteractionState();
    this.#visible = false;
    this.#lastOverlayBounds = undefined;
    if (this.#view && !this.#view.webContents.isDestroyed()) {
      if (this.#viewReady) {
        const js = `window.__updateOverlay && window.__updateOverlay(${JSON.stringify(
          {
            visible: false,
            dark: wasDark,
            menuOpen: false,
          },
        )});`;
        void this.#view.webContents
          .executeJavaScript(js)
          .catch(() => undefined);
      }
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
      const hadFocus = this.#pillFocused;
      this.#pillFocused = false;
      if (this.#menuOpen) {
        this.#closeCustomMenu();
      } else if (hadFocus) {
        this.#syncVisibility(false);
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

    if (url.startsWith(OVERLAY_ACTION_URL_PREFIX)) {
      const actionId = decodeURIComponent(
        url.slice(OVERLAY_ACTION_URL_PREFIX.length),
      );
      const allowedButton = active.spec.buttons.some(
        (b) => b.id === actionId && !b.disabled,
      );
      const allowedMenu = active.spec.menuItems.some(
        (m) => m.id === actionId && !m.disabled,
      );
      if (this.#menuOpen) {
        this.#closeCustomMenu(true);
      } else if (this.#pillFocused) {
        this.#pillFocused = false;
        this.#syncVisibility(false);
        this.#host.restoreFocus?.();
      }
      if (allowedButton || allowedMenu) {
        this.#host.onAction(active.id, actionId);
      }
      return;
    }

    if (url.startsWith(OVERLAY_MENU_URL_PREFIX)) {
      const action = url.slice(OVERLAY_MENU_URL_PREFIX.length);
      if (action === "open" && active.spec.menuItems.length > 0) {
        this.#openCustomMenu();
      } else if (action === "close") {
        this.#closeCustomMenu(true);
      }
      return;
    }

    if (url.startsWith(OVERLAY_UI_URL_PREFIX)) {
      const [h, f] = url.slice(OVERLAY_UI_URL_PREFIX.length).split("/");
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

  #closeCustomMenu(restoreMainFocus = false): void {
    if (!this.#menuOpen) return;
    this.#menuOpen = false;
    this.#pillFocused = false;
    this.#pollCursorOnce();
    this.#syncVisibility(true);
    if (restoreMainFocus) {
      this.#host.restoreFocus?.();
    }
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
    const staleHover = !inside && this.#pillHovered;
    if (inside === this.#cursorInside && !staleHover) return;
    this.#cursorInside = inside;
    if (!inside) {
      // The overlay pill lives strictly inside `active.bounds`, so once the OS
      // cursor exits the preview rectangle the pointer cannot still be hovering
      // the pill (Chromium can skip `pointerleave` on fast exits or deliver a
      // queued hover signal after the cursor has already left).
      this.#pillHovered = false;
    }
    this.#syncVisibility(staleHover, staleHover);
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

  #syncVisibility(forcePush: boolean, clearHover = false): void {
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
        this.#pushPayload(clearHover);
      }
      return;
    }

    if (!this.#visible) {
      if (forcePush) {
        this.#applyOverlayBounds();
        this.#pushPayload(clearHover);
      }
      return;
    }

    // Always shrink back to compact bounds immediately if the menu just closed
    // or a stale hover was cleared, pushing clearHover so the renderer resets
    // its tooltip and hover dedup state before LEAVE_DELAY_MS completes.
    this.#applyOverlayBounds();
    if (forcePush) {
      this.#pushPayload(clearHover);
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
    const next = computeArtifactOverlayBounds(active.bounds, active.spec, {
      menuOpen: this.#menuOpen,
      expanded: this.#pillHovered || this.#pillFocused,
    });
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

  #pushPayload(clearHover = false): void {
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
      ...(clearHover ? { clearHover: true } : {}),
      spec: active.spec,
    };
    const js = `window.__updateOverlay && window.__updateOverlay(${JSON.stringify(payload)});`;
    void view.webContents.executeJavaScript(js).catch(() => undefined);
  }
}
