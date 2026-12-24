import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => {
  /* eslint-disable @typescript-eslint/no-require-imports */
  const { EventEmitter } =
    require("node:events") as typeof import("node:events");
  /* eslint-enable @typescript-eslint/no-require-imports */

  class MockContents extends EventEmitter {
    destroyed = false;
    readonly loadURL = vi.fn(async () => {});
    readonly executeJavaScript = vi.fn(async () => undefined);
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

  it("keeps top-right anchor invariant between compact pill bounds and expanded custom menu bounds", () => {
    const spec = parseArtifactPreviewOverlaySpec({
      buttons: [
        { id: "open-default", icon: "open-default", label: "Open" },
        { id: "download", icon: "download", label: "Download" },
      ],
      menuItems: [{ id: "copy-link", label: "Copy link", icon: "copy-link" }],
    })!;
    const previewBounds = { x: 800, y: 44, width: 460, height: 756 };
    const compact = computeArtifactOverlayBounds(previewBounds, spec, false);
    const expanded = computeArtifactOverlayBounds(previewBounds, spec, true);

    // Top and right edges stay pinned to previewBounds so `.pill { top: 10px; right: 10px }`
    // never shifts when toggling the custom dropdown menu.
    expect(compact.x + compact.width).toBe(1260);
    expect(expanded.x + expanded.width).toBe(1260);
    expect(compact.y).toBe(44);
    expect(expanded.y).toBe(44);
    expect(compact.width).toBe(184);
    expect(compact.height).toBe(88);
    expect(expanded).toEqual(previewBounds);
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

    // Hover enters preview area -> pill shows in compact bounds.
    state.cursor = { x: 950, y: 200 };
    vi.advanceTimersByTime(65);
    expect(view.visible).toBe(true);
    expect(view.bounds).toEqual({ x: 1096, y: 44, width: 184, height: 88 });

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
    expect(view.bounds).toEqual({ x: 1096, y: 44, width: 184, height: 88 });
    vi.advanceTimersByTime(190);
    expect(view.visible).toBe(true);
    vi.advanceTimersByTime(200);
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
    expect(view.bounds).toEqual({ x: 1096, y: 44, width: 184, height: 88 });

    view.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "https://overlay.linger.invalid/menu/open",
    );
    expect(view.bounds).toEqual(previewBounds);
    view.webContents.emit("blur");
    expect(view.bounds).toEqual({ x: 1096, y: 44, width: 184, height: 88 });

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

    // Switching tab / collapsing sidebar hides immediately with zero residue.
    state.cursor = { x: 950, y: 200 };
    vi.advanceTimersByTime(65);
    expect(view.visible).toBe(true);
    overlay.hideFor("p1");
    expect(view.visible).toBe(false);

    overlay.dispose();
    expect(view.webContents.destroyed).toBe(true);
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
