// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from "vitest";
import { defineGlobalProperty } from "@/test/global-properties";

import {
  clampPanelSidebarWidth,
  PANEL_SIDEBAR_DEFAULT_WIDTH,
  panelSidebarMaxWidth,
  PANEL_SIDEBAR_MIN_WIDTH,
  readPanelSidebarWidth,
  writePanelSidebarWidth,
} from "./panel-width";

describe("panel sidebar width", () => {
  beforeEach(() => {
    const store = new Map<string, string>();
    defineGlobalProperty(globalThis, "localStorage", {
      configurable: true,
      value: {
        get length() {
          return store.size;
        },
        clear() {
          store.clear();
        },
        getItem(key: string) {
          return store.get(key) ?? null;
        },
        key(index: number) {
          return [...store.keys()][index] ?? null;
        },
        removeItem(key: string) {
          store.delete(key);
        },
        setItem(key: string, value: string) {
          store.set(key, value);
        },
      } satisfies Storage,
    });
  });

  it("keeps the default width and reserves room for chat", () => {
    expect(PANEL_SIDEBAR_MIN_WIDTH).toBe(272);
    expect(PANEL_SIDEBAR_DEFAULT_WIDTH).toBe(430);
    expect(panelSidebarMaxWidth()).toBe(window.innerWidth - 440);
    expect(readPanelSidebarWidth()).toBe(PANEL_SIDEBAR_DEFAULT_WIDTH);
    expect(clampPanelSidebarWidth(200)).toBe(PANEL_SIDEBAR_MIN_WIDTH);
    expect(clampPanelSidebarWidth(2000)).toBe(panelSidebarMaxWidth());
    expect(clampPanelSidebarWidth(480)).toBe(480);
    globalThis.localStorage.setItem("linger.panel-sidebar.width", "400");
    expect(readPanelSidebarWidth()).toBe(PANEL_SIDEBAR_DEFAULT_WIDTH);
  });

  it.each([
    [768, 500],
    [1024, 650],
  ])(
    "preserves a saved preference when reopened at %ipx",
    (viewport, saved) => {
      defineGlobalProperty(window, "innerWidth", {
        configurable: true,
        value: viewport,
      });
      globalThis.localStorage.setItem(
        "linger.panel-sidebar.width:v2:account-a",
        String(saved),
      );
      expect(readPanelSidebarWidth("account-a")).toBe(saved);
      expect(clampPanelSidebarWidth(saved)).toBe(viewport - 440);
    },
  );

  it.each([
    [957.6, 517],
    [711.8, 711],
    [200.9, 200],
    [-0.5, 0],
  ])(
    "floors fractional container width %s to an integer bound %s",
    (available, expected) => {
      expect(panelSidebarMaxWidth(available)).toBe(expected);
      expect(
        clampPanelSidebarWidth(2000, panelSidebarMaxWidth(available)),
      ).toBe(expected);
    },
  );

  it("keeps continuous widths instead of snapping to presets", () => {
    expect(clampPanelSidebarWidth(500)).toBe(500);
    expect(clampPanelSidebarWidth(273)).toBe(273);
  });

  it("persists a clamped width for the next session", () => {
    writePanelSidebarWidth(500, "account-a");
    expect(readPanelSidebarWidth("account-a")).toBe(500);
    expect(readPanelSidebarWidth("account-b")).toBe(
      PANEL_SIDEBAR_DEFAULT_WIDTH,
    );
    writePanelSidebarWidth(120, "account-a");
    expect(readPanelSidebarWidth("account-a")).toBe(PANEL_SIDEBAR_MIN_WIDTH);
  });

  it("restores 400px when it was saved under the current account key", () => {
    writePanelSidebarWidth(400, "account-a");

    expect(readPanelSidebarWidth("account-a")).toBe(400);
  });
  it.each([
    [958, 518],
    [824, 384],
    [778, 338],
    [712, 272],
    [702, 702],
    [240, 240],
  ])("bounds the panel in %ipx of room space", (available, maximum) => {
    expect(panelSidebarMaxWidth(available)).toBe(maximum);
    expect(clampPanelSidebarWidth(1200, maximum)).toBe(maximum);
  });

  it("does not overwrite the saved preference when the layout shrinks", () => {
    writePanelSidebarWidth(500, "account-a");
    expect(
      clampPanelSidebarWidth(readPanelSidebarWidth("account-a"), 338),
    ).toBe(338);
    expect(readPanelSidebarWidth("account-a")).toBe(500);
  });

  it("persists the rendered bound after an explicit resize", () => {
    expect(writePanelSidebarWidth(900, "account-a", 338)).toBe(338);
    expect(readPanelSidebarWidth("account-a")).toBe(338);
  });
});
