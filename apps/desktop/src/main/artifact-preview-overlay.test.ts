// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => {
  /* eslint-disable @typescript-eslint/no-require-imports */
  const { EventEmitter } =
    require("node:events") as typeof import("node:events");
  /* eslint-enable @typescript-eslint/no-require-imports */

  class MockContents extends EventEmitter {
    destroyed = false;
    readonly loadURL = vi.fn(async () => {});
    readonly executeJavaScript = vi.fn(async (_js: string) => undefined);
    readonly focus = vi.fn();
    readonly close = vi.fn(() => {
      this.destroyed = true;
    });
    readonly setWindowOpenHandler = vi.fn();
    isDestroyed = () => this.destroyed;
  }

  class MockView {
    readonly webContents = new MockContents();
    visible = true;
    bounds: Electron.Rectangle | undefined;
    readonly setBackgroundColor = vi.fn();
    readonly setBounds = vi.fn((next: Electron.Rectangle) => {
      this.bounds = next;
    });
    readonly setVisible = vi.fn((next: boolean) => {
      this.visible = next;
    });
    constructor() {
      views.push(this);
    }
  }

  const views: MockView[] = [];

  return {
    views,
    MockView,
    EventEmitter,
    cursor: { x: 0, y: 0 },
  };
});

vi.mock("electron", () => ({
  WebContentsView: state.MockView,
  screen: {
    getCursorScreenPoint: () => state.cursor,
  },
}));

import type { BaseWindow } from "electron";

import {
  ArtifactPreviewOverlay,
  computeArtifactOverlayBounds,
  parseArtifactPreviewOverlaySpec,
  renderArtifactOverlayHtml,
} from "./artifact-preview-overlay.js";

function createMockWindow(
  contentBounds: Electron.Rectangle = {
    x: 100,
    y: 100,
    width: 1280,
    height: 800,
  },
) {
  const emitter = new state.EventEmitter();
  const childViews: unknown[] = [];
  const win = {
    isDestroyed: () => false,
    isVisible: () => true,
    isMinimized: () => false,
    getContentBounds: () => contentBounds,
    on: (event: string, listener: (...args: unknown[]) => void) => {
      emitter.on(event, listener);
    },
    off: (event: string, listener: (...args: unknown[]) => void) => {
      emitter.off(event, listener);
    },
    contentView: {
      addChildView: vi.fn((view: unknown) => {
        const idx = childViews.indexOf(view);
        if (idx >= 0) childViews.splice(idx, 1);
        childViews.push(view);
      }),
      removeChildView: vi.fn((view: unknown) => {
        const idx = childViews.indexOf(view);
        if (idx >= 0) childViews.splice(idx, 1);
      }),
    },
  };
  return { win: win as unknown as BaseWindow, emitter, childViews };
}

describe("ArtifactPreviewOverlay", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    state.views.length = 0;
    state.cursor = { x: 0, y: 0 };
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("validates overlay specs, menu icons, and rejects unknown button icons or empty inputs", () => {
    expect(parseArtifactPreviewOverlaySpec(null)).toBeNull();
    expect(
      parseArtifactPreviewOverlaySpec({ buttons: [], menuItems: [] }),
    ).toBeNull();
    const parsed = parseArtifactPreviewOverlaySpec({
      buttons: [
        { id: "open-default", icon: "open-default", label: "Open" },
        { id: "bad", icon: "script-inject", label: "Bad" },
      ],
      moreLabel: "More",
      menuItems: [
        { id: "copy-link", label: "Copy link", icon: "copy-link" },
        {
          id: "delete",
          label: "Delete",
          icon: "delete",
          danger: true,
          separatorBefore: true,
        },
        { id: "other", label: "Other", icon: "unknown-icon" },
      ],
      keepVisible: true,
      dark: true,
    });
    expect(parsed).toEqual({
      buttons: [{ id: "open-default", icon: "open-default", label: "Open" }],
      moreLabel: "More",
      menuItems: [
        { id: "copy-link", label: "Copy link", icon: "copy-link" },
        {
          id: "delete",
          label: "Delete",
          icon: "delete",
          danger: true,
          separatorBefore: true,
        },
        { id: "other", label: "Other" },
      ],
      keepVisible: true,
      dark: true,
    });
  });

  it("keeps top-right anchor invariant across compact pill, tooltip-expanded, and custom-menu bounds", () => {
    const spec = parseArtifactPreviewOverlaySpec({
      buttons: [
        { id: "open-default", icon: "open-default", label: "Open" },
        { id: "download", icon: "download", label: "Download" },
      ],
      menuItems: [{ id: "copy-link", label: "Copy link", icon: "copy-link" }],
    })!;
    const previewBounds = { x: 800, y: 44, width: 460, height: 756 };
    const compact = computeArtifactOverlayBounds(previewBounds, spec, {
      menuOpen: false,
      expanded: false,
    });
    const tooltipExpanded = computeArtifactOverlayBounds(previewBounds, spec, {
      menuOpen: false,
      expanded: true,
    });
    const menuExpanded = computeArtifactOverlayBounds(previewBounds, spec, {
      menuOpen: true,
      expanded: false,
    });

    // Top and right edges stay pinned to previewBounds so `.pill { top: 10px; right: 10px }`
    // never shifts across compact, tooltip-expanded, and menu-open states.
    expect(compact.x + compact.width).toBe(1260);
    expect(tooltipExpanded.x + tooltipExpanded.width).toBe(1260);
    expect(menuExpanded.x + menuExpanded.width).toBe(1260);
    expect(compact.y).toBe(44);
    expect(tooltipExpanded.y).toBe(44);
    expect(menuExpanded.y).toBe(44);
    // Compact bounds hug the pill tightly (no dead tooltip strip over preview content).
    expect(compact.width).toBe(117);
    expect(compact.height).toBe(54);
    expect(tooltipExpanded.width).toBe(184);
    expect(tooltipExpanded.height).toBe(88);
    expect(menuExpanded).toEqual(previewBounds);
  });

  it("manages hover fade, custom overlay dropdown expand/shrink, blur/close dismissal, and tab-switch teardown", () => {
    const { win, emitter } = createMockWindow({
      x: 0,
      y: 0,
      width: 1280,
      height: 800,
    });
    const actions: Array<{ id: string; action: string }> = [];
    const overlay = new ArtifactPreviewOverlay({
      window: () => win,
      onAction: (id, action) => actions.push({ id, action }),
    });
    const spec = parseArtifactPreviewOverlaySpec({
      buttons: [
        { id: "open-default", icon: "open-default", label: "Open in app" },
        { id: "download", icon: "download", label: "Download" },
      ],
      moreLabel: "More actions",
      menuItems: [
        { id: "copy-link", label: "Copy link", icon: "copy-link" },
        {
          id: "delete",
          label: "Delete",
          icon: "delete",
          danger: true,
          separatorBefore: true,
        },
      ],
    })!;
    const previewBounds = { x: 820, y: 44, width: 460, height: 756 };

    overlay.setSpec("p1", spec);
    overlay.syncPreview("p1", previewBounds);
    expect(state.views).toHaveLength(1);
    const view = state.views[0]!;
    expect(view.setBackgroundColor).toHaveBeenCalledWith("#00000000");
    expect(view.visible).toBe(false);
    view.webContents.emit("did-finish-load");

    // Hover enters preview area -> pill shows in compact pill-hugging bounds.
    state.cursor = { x: 950, y: 200 };
    vi.advanceTimersByTime(65);
    expect(view.visible).toBe(true);
    expect(view.bounds).toEqual({ x: 1163, y: 44, width: 117, height: 54 });

    // Hovering the pill itself expands bounds for tooltip headroom, then shrinks back on leave.
    view.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "https://overlay.linger.invalid/ui/1/0",
    );
    expect(view.bounds).toEqual({ x: 1096, y: 44, width: 184, height: 88 });
    view.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "https://overlay.linger.invalid/ui/0/0",
    );
    expect(view.bounds).toEqual({ x: 1163, y: 44, width: 117, height: 54 });

    // Primary button click dispatches directly back to main renderer.
    const prevent1 = vi.fn();
    view.webContents.emit(
      "will-navigate",
      { preventDefault: prevent1 },
      "https://overlay.linger.invalid/action/open-default",
    );
    expect(prevent1).toHaveBeenCalledOnce();
    expect(actions).toEqual([{ id: "p1", action: "open-default" }]);

    // Clicking `...` expands overlay across previewBounds for the custom menu and focuses it.
    const prevent2 = vi.fn();
    view.webContents.emit(
      "will-navigate",
      { preventDefault: prevent2 },
      "https://overlay.linger.invalid/menu/open",
    );
    expect(prevent2).toHaveBeenCalledOnce();
    expect(view.bounds).toEqual(previewBounds);
    expect(view.webContents.focus).toHaveBeenCalledOnce();

    // While custom menu is open, leaving cursor keeps pill + menu visible.
    state.cursor = { x: 10, y: 10 };
    vi.advanceTimersByTime(500);
    expect(view.visible).toBe(true);
    expect(view.bounds).toEqual(previewBounds);

    // Selecting a custom menu item dispatches action, shrinks overlay back to compact bounds,
    // and fades out after 200ms leave delay + 160ms fade-out.
    view.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "https://overlay.linger.invalid/action/copy-link",
    );
    expect(actions).toEqual([
      { id: "p1", action: "open-default" },
      { id: "p1", action: "copy-link" },
    ]);
    expect(view.bounds).toEqual({ x: 1163, y: 44, width: 117, height: 54 });
    vi.advanceTimersByTime(190);
    expect(view.visible).toBe(true);
    vi.advanceTimersByTime(200);
    expect(view.visible).toBe(false);

    // Opening menu while focused/hovered (`ui/1/1`), executing a menu action, and
    // leaving the preview must clear `#pillFocused` so the overlay never stays stuck open.
    state.cursor = { x: 950, y: 200 };
    vi.advanceTimersByTime(65);
    view.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "https://overlay.linger.invalid/ui/1/1",
    );
    view.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "https://overlay.linger.invalid/menu/open",
    );
    view.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "https://overlay.linger.invalid/action/copy-link",
    );
    state.cursor = { x: 10, y: 10 };
    vi.advanceTimersByTime(450);
    expect(view.visible).toBe(false);

    // Opening menu then losing window focus or overlay blur dismisses menu and shrinks overlay.
    state.cursor = { x: 950, y: 200 };
    vi.advanceTimersByTime(65);
    view.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "https://overlay.linger.invalid/menu/open",
    );
    expect(view.bounds).toEqual(previewBounds);
    emitter.emit("blur");
    expect(view.bounds).toEqual({ x: 1163, y: 44, width: 117, height: 54 });

    view.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "https://overlay.linger.invalid/menu/open",
    );
    expect(view.bounds).toEqual(previewBounds);
    view.webContents.emit("blur");
    expect(view.bounds).toEqual({ x: 1163, y: 44, width: 117, height: 54 });

    // Overlay blur while pill was focused without menu clears `#pillFocused` and allows fade-out.
    view.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "https://overlay.linger.invalid/ui/0/1",
    );
    state.cursor = { x: 10, y: 10 };
    vi.advanceTimersByTime(450);
    expect(view.visible).toBe(true);
    view.webContents.emit("blur");
    vi.advanceTimersByTime(450);
    expect(view.visible).toBe(false);

    // Even if pill reported hover=1 before cursor exited without pointerleave,
    // cursor leaving preview bounds clears pillHovered and hides cleanly.
    view.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "https://overlay.linger.invalid/ui/1/0",
    );
    state.cursor = { x: 10, y: 10 };
    vi.advanceTimersByTime(65);
    vi.advanceTimersByTime(400);
    expect(view.visible).toBe(false);

    // Switching tab / collapsing sidebar hides immediately and pushes a reset payload.
    state.cursor = { x: 950, y: 200 };
    vi.advanceTimersByTime(65);
    expect(view.visible).toBe(true);
    view.webContents.executeJavaScript.mockClear();
    overlay.hideFor("p1");
    expect(view.visible).toBe(false);
    expect(view.webContents.executeJavaScript).toHaveBeenCalledWith(
      expect.stringContaining('"visible":false'),
    );
    expect(view.webContents.executeJavaScript).toHaveBeenCalledWith(
      expect.stringContaining('"menuOpen":false'),
    );

    overlay.dispose();
    expect(view.webContents.destroyed).toBe(true);
  });

  it("resets inline overlay renderer hover/focus/menu DOM on fade-out and hideFor, and cancels reverted flushUiState microtasks", async () => {
    const { win } = createMockWindow({
      x: 0,
      y: 0,
      width: 1280,
      height: 800,
    });
    const overlay = new ArtifactPreviewOverlay({
      window: () => win,
      onAction: vi.fn(),
    });
    const spec = parseArtifactPreviewOverlaySpec({
      buttons: [
        { id: "open-default", icon: "open-default", label: "Open in app" },
        { id: "download", icon: "download", label: "Download" },
      ],
      moreLabel: "More actions",
      menuItems: [{ id: "copy-link", label: "Copy link", icon: "copy-link" }],
    })!;
    const previewBounds = { x: 820, y: 44, width: 460, height: 756 };

    // Mount the actual `renderArtifactOverlayHtml()` DOM and inline script in jsdom,
    // bridging `window.location.href` signals and `executeJavaScript` directly to
    // the `ArtifactPreviewOverlay` controller under test.
    const html = renderArtifactOverlayHtml();
    const [, bodyContent] = /<body>([\s\S]*)<\/body>/u.exec(html)!;
    const [, inlineScript] = /<script>([\s\S]*)<\/script>/u.exec(bodyContent!)!;
    document.body.className = "";
    document.body.innerHTML = bodyContent!.replace(
      /<script>[\s\S]*<\/script>/u,
      "",
    );

    const docListeners: Array<{
      type: string;
      listener: EventListenerOrEventListenerObject;
    }> = [];
    const winListeners: Array<{
      type: string;
      listener: EventListenerOrEventListenerObject;
    }> = [];
    const origDocAdd = document.addEventListener.bind(document);
    const origWinAdd = window.addEventListener.bind(window);
    const signals: string[] = [];
    let viewRef: (typeof state.views)[number] | undefined;

    const fakeLocation = {
      _href: "about:blank",
      get href() {
        return this._href;
      },
      set href(next: string) {
        this._href = next;
        signals.push(next);
        viewRef?.webContents.emit(
          "will-navigate",
          { preventDefault: vi.fn() },
          next,
        );
      },
    };
    const fakeWindowObj = new Proxy(window, {
      get(target, prop) {
        if (prop === "location") return fakeLocation;
        if (prop === "addEventListener") {
          return (
            type: string,
            listener: EventListenerOrEventListenerObject,
          ) => {
            winListeners.push({ type, listener });
            origWinAdd(type, listener);
          };
        }
        const val = Reflect.get(target, prop, target);
        return typeof val === "function" ? val.bind(target) : val;
      },
      set(target, prop, value) {
        return Reflect.set(target, prop, value, target);
      },
    });

    document.addEventListener = ((
      type: string,
      listener: EventListenerOrEventListenerObject,
    ) => {
      docListeners.push({ type, listener });
      origDocAdd(type, listener);
    }) as typeof document.addEventListener;
    try {
      new Function("window", inlineScript!)(fakeWindowObj);
    } finally {
      document.addEventListener = origDocAdd;
    }

    try {
      overlay.setSpec("p1", spec);
      overlay.syncPreview("p1", previewBounds);
      const view = state.views[0]!;
      viewRef = view;
      view.webContents.executeJavaScript.mockImplementation(
        async (js: string) => {
          new Function("window", js)(fakeWindowObj);
          return undefined;
        },
      );
      view.webContents.emit("did-finish-load");

      const pill = document.getElementById("pill")!;
      const menu = document.getElementById("menu")!;

      // 1. Show overlay, hover pill -> emits ui/1/0 and expands bounds to 184x88.
      state.cursor = { x: 950, y: 200 };
      vi.advanceTimersByTime(65);
      expect(view.bounds).toEqual({ x: 1163, y: 44, width: 117, height: 54 });
      pill.dispatchEvent(new Event("pointerenter"));
      await Promise.resolve();
      expect(signals.at(-1)).toBe("https://overlay.linger.invalid/ui/1/0");
      expect(view.bounds).toEqual({ x: 1096, y: 44, width: 184, height: 88 });

      // Fast exit across 10px margin without Chromium firing pointerleave on #pill:
      // main shrinks and fades out -> __updateOverlay(visible=false) resets hovered/lastUiKey.
      state.cursor = { x: 10, y: 10 };
      vi.advanceTimersByTime(65);
      expect(view.bounds).toEqual({ x: 1163, y: 44, width: 117, height: 54 });
      vi.advanceTimersByTime(400);
      expect(view.visible).toBe(false);
      expect(pill.classList.contains("visible")).toBe(false);

      // Re-hover preview and pill -> inline script MUST emit ui/1/0 again so
      // tooltip bounds expand to 184x88 (never clipped to 4px).
      signals.length = 0;
      state.cursor = { x: 950, y: 200 };
      vi.advanceTimersByTime(65);
      expect(view.bounds).toEqual({ x: 1163, y: 44, width: 117, height: 54 });
      pill.dispatchEvent(new Event("pointerenter"));
      await Promise.resolve();
      expect(signals).toContain("https://overlay.linger.invalid/ui/1/0");
      expect(view.bounds).toEqual({ x: 1096, y: 44, width: 184, height: 88 });

      // 2. Focus button + open dropdown menu, then call hideFor() (tab switch/collapse):
      // stale menu/pill DOM and focus must clear immediately, and next focus re-expands.
      const primaryBtn = pill.querySelector<HTMLButtonElement>(
        "[data-action-id='open-default']",
      )!;
      const moreBtn = pill.querySelector<HTMLButtonElement>(
        "[data-more-button='true']",
      )!;
      primaryBtn.focus();
      primaryBtn.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
      await Promise.resolve();
      moreBtn.click();
      expect(view.bounds).toEqual(previewBounds);
      expect(menu.classList.contains("mounted")).toBe(true);
      expect(document.body.classList.contains("menu-open")).toBe(true);

      overlay.hideFor("p1");
      expect(view.visible).toBe(false);
      expect(menu.classList.contains("mounted")).toBe(false);
      expect(menu.classList.contains("open")).toBe(false);
      expect(pill.classList.contains("visible")).toBe(false);
      expect(document.body.classList.contains("menu-open")).toBe(false);
      expect(document.activeElement).not.toBe(primaryBtn);

      // Re-sync preview: focusing primary button emits ui/0/1 cleanly and expands bounds.
      signals.length = 0;
      overlay.syncPreview("p1", previewBounds);
      expect(view.bounds).toEqual({ x: 1163, y: 44, width: 117, height: 54 });
      primaryBtn.focus();
      primaryBtn.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
      await Promise.resolve();
      expect(signals).toContain("https://overlay.linger.invalid/ui/0/1");
      expect(view.bounds).toEqual({ x: 1096, y: 44, width: 184, height: 88 });

      // 3. Reverted state before microtask drains (0/0 -> 0/1 -> 0/0) cancels the pending flush.
      primaryBtn.dispatchEvent(
        new FocusEvent("focusout", { bubbles: true, relatedTarget: null }),
      );
      await Promise.resolve();
      expect(view.bounds).toEqual({ x: 1163, y: 44, width: 117, height: 54 });

      signals.length = 0;
      primaryBtn.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
      primaryBtn.dispatchEvent(
        new FocusEvent("focusout", { bubbles: true, relatedTarget: null }),
      );
      await Promise.resolve();
      expect(signals).toEqual([]);
      expect(view.bounds).toEqual({ x: 1163, y: 44, width: 117, height: 54 });

      // 4. Fast cursor exit during LEAVE_DELAY_MS (< 200ms) immediately clears
      //    stale tooltip and hover state so re-entry within 200ms neither shows
      //    a clipped 4px tooltip nor drops the next ui/1/0 hover expansion.
      const tip = document.getElementById("tip")!;
      state.cursor = { x: 950, y: 200 };
      vi.advanceTimersByTime(65);
      pill.dispatchEvent(new Event("pointerenter"));
      primaryBtn.dispatchEvent(
        new PointerEvent("pointerenter", { bubbles: false }),
      );
      await Promise.resolve();
      expect(view.bounds).toEqual({ x: 1096, y: 44, width: 184, height: 88 });
      expect(tip.classList.contains("show")).toBe(true);

      // Fast exit without Chromium firing pointerleave on #pill or button:
      state.cursor = { x: 10, y: 10 };
      vi.advanceTimersByTime(65);
      expect(view.bounds).toEqual({ x: 1163, y: 44, width: 117, height: 54 });
      expect(tip.classList.contains("show")).toBe(false);
      expect(pill.classList.contains("visible")).toBe(true);

      // Re-enter preview within 200ms LEAVE_DELAY_MS (cancelling fade-out),
      // then re-hover #pill: ui/1/0 must fire again and re-expand to 184x88.
      signals.length = 0;
      state.cursor = { x: 950, y: 200 };
      vi.advanceTimersByTime(65);
      expect(tip.classList.contains("show")).toBe(false);
      pill.dispatchEvent(new Event("pointerenter"));
      await Promise.resolve();
      expect(signals).toContain("https://overlay.linger.invalid/ui/1/0");
      expect(view.bounds).toEqual({ x: 1096, y: 44, width: 184, height: 88 });

      // 5. Fast cursor exit while keepVisible: true keeps the pill visible,
      //    immediately clears stale tooltip/hover state, and re-hovering #pill
      //    emits ui/1/0 to expand bounds again.
      overlay.setSpec("p1", { ...spec, keepVisible: true });
      primaryBtn.dispatchEvent(
        new PointerEvent("pointerenter", { bubbles: false }),
      );
      expect(tip.classList.contains("show")).toBe(true);
      state.cursor = { x: 10, y: 10 };
      vi.advanceTimersByTime(65);
      expect(view.visible).toBe(true);
      expect(pill.classList.contains("visible")).toBe(true);
      expect(view.bounds).toEqual({ x: 1163, y: 44, width: 117, height: 54 });
      expect(tip.classList.contains("show")).toBe(false);

      signals.length = 0;
      state.cursor = { x: 950, y: 200 };
      vi.advanceTimersByTime(65);
      pill.dispatchEvent(new Event("pointerenter"));
      await Promise.resolve();
      expect(signals).toContain("https://overlay.linger.invalid/ui/1/0");
      expect(view.bounds).toEqual({ x: 1096, y: 44, width: 184, height: 88 });

      overlay.dispose();
    } finally {
      for (const { type, listener } of docListeners) {
        document.removeEventListener(type, listener);
      }
      for (const { type, listener } of winListeners) {
        window.removeEventListener(type, listener);
      }
      document.body.innerHTML = "";
    }
  });

  it("renders strict-CSP overlay HTML with Linger Light/Black custom menu tokens and reduced-motion support", () => {
    const html = renderArtifactOverlayHtml();
    expect(html).toContain("default-src 'none'");
    expect(html).toContain("prefers-reduced-motion: reduce");
    expect(html).toContain("border-radius: 10px");
    expect(html).toContain("min-width: 184px");
    expect(html).toContain("#1E1E20");
    expect(html).toContain("#C6360B");
    expect(html).toContain("#FC7C73");
    expect(html).toContain('role="menu"');
  });
});
