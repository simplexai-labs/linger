import type { DesktopCapturerSource } from "electron";
import { beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => {
  /* eslint-disable @typescript-eslint/no-require-imports */
  const { EventEmitter } =
    require("node:events") as typeof import("node:events");
  /* eslint-enable @typescript-eslint/no-require-imports */
  const modals: MockBaseWindow[] = [];
  const views: MockWebContentsView[] = [];

  class MockWebContents extends EventEmitter {
    destroyed = false;
    loadedUrl = "";
    windowOpenHandler?: (details: { url: string }) => { action: string };
    readonly setWindowOpenHandler = vi.fn(
      (handler: (details: { url: string }) => { action: string }) => {
        this.windowOpenHandler = handler;
      },
    );
    readonly loadURL = vi.fn(async (url: string) => {
      this.loadedUrl = url;
    });
    readonly isDestroyed = () => this.destroyed;
    readonly close = vi.fn(() => {
      this.destroyed = true;
    });
  }

  class MockWebContentsView {
    readonly webContents = new MockWebContents();
    bounds = { x: 0, y: 0, width: 0, height: 0 };
    readonly setBounds = vi.fn((next: typeof this.bounds) => {
      this.bounds = next;
    });
    constructor() {
      views.push(this);
    }
  }

  class MockBaseWindow extends EventEmitter {
    destroyed = false;
    readonly contentView = {
      children: [] as unknown[],
      addChildView: vi.fn((child: unknown) => {
        this.contentView.children.push(child);
      }),
    };
    readonly getContentBounds = () => ({ x: 0, y: 0, width: 680, height: 500 });
    readonly isDestroyed = () => this.destroyed;
    readonly close = vi.fn(() => {
      if (this.destroyed) return;
      this.destroyed = true;
      this.emit("closed");
    });
    constructor(public readonly options: Record<string, unknown>) {
      super();
      modals.push(this);
    }
  }

  return { modals, views, MockBaseWindow, MockWebContentsView };
});

vi.mock("electron", () => ({
  BaseWindow: state.MockBaseWindow,
  WebContentsView: state.MockWebContentsView,
}));

import {
  buildScreenPickerItems,
  formatArtifactDisplaySourceLabels,
  openArtifactScreenPickerWindow,
  parseScreenPickerNavigation,
  renderScreenPickerHtml,
} from "./artifact-screen-picker.js";

function fakeSource(
  id: string,
  name: string,
  thumbnailDataUrl = "",
): DesktopCapturerSource {
  return {
    id,
    name,
    display_id: "",
    appIcon: null as never,
    thumbnail: {
      isEmpty: () => thumbnailDataUrl.length === 0,
      toDataURL: () => thumbnailDataUrl,
    } as never,
  };
}

const enFormat = {
  screen: (index: number, name: string) => `Screen ${index}: ${name}`,
  window: (index: number, name: string) => `Window ${index}: ${name}`,
  untitled: "Untitled",
};

describe("artifact screen picker", () => {
  beforeEach(() => {
    state.modals.length = 0;
    state.views.length = 0;
  });

  it("includes every source beyond the 8th entry with distinct thumbnails and escapes untrusted titles", () => {
    const thumbA = "data:image/png;base64,AAAA";
    const thumbB = "data:image/png;base64,BBBB";
    const sources: DesktopCapturerSource[] = [
      fakeSource("screen:0:0", "Built-in Display", thumbA),
      fakeSource("window:1:0", "Cancel", thumbA),
      fakeSource("window:2:0", "Notes", thumbA),
      fakeSource("window:3:0", "Notes", thumbB),
      fakeSource("window:4:0", "a/index.html", thumbA),
      fakeSource("window:5:0", "b/index.html", thumbB),
      fakeSource("window:6:0", "<img src=x onerror=alert(1)>", thumbA),
      fakeSource("window:7:0", "Window 7", thumbA),
      fakeSource("window:8:0", "Window 8", thumbA),
      fakeSource("window:9:0", "Window 9", thumbA),
      fakeSource("window:10:0", "Target Beyond Eighth", thumbB),
    ];

    const items = buildScreenPickerItems(sources, enFormat);
    expect(items).toHaveLength(11);
    expect(items[2]!.label).toBe("Window 3: Notes");
    expect(items[3]!.label).toBe("Window 4: Notes");
    expect(items[2]!.thumbnailDataUrl).toBe(thumbA);
    expect(items[3]!.thumbnailDataUrl).toBe(thumbB);
    expect(items[10]!.label).toBe("Window 11: Target Beyond Eighth");

    const html = renderScreenPickerHtml({
      title: "Choose what to share",
      detail: "Select a screen or window.",
      cancelLabel: "Cancel",
      items,
    });
    expect(html).toContain('data-source-index="10"');
    expect(html).toContain("Window 11: Target Beyond Eighth");
    expect(html).toContain(thumbA);
    expect(html).toContain(thumbB);
    expect(html).not.toContain("<img src=x onerror=alert(1)>");
    expect(html).toContain("&lt;img src=x onerror=alert(1)&gt;");
    // Dark-mode overrides must appear after base light-mode .card/.cancel rules
    // so dark-mode cards keep a dark surface (#232321) behind light text (#f3f2ee).
    const baseCardIdx = html.indexOf(".card { display: flex;");
    const baseCancelIdx = html.indexOf(
      ".cancel:hover { background: #f2f1ed; }",
    );
    const darkMediaIdx = html.indexOf("@media (prefers-color-scheme: dark)");
    expect(baseCardIdx).toBeGreaterThan(-1);
    expect(baseCancelIdx).toBeGreaterThan(baseCardIdx);
    expect(darkMediaIdx).toBeGreaterThan(baseCancelIdx);
  });

  it("rejects non-image thumbnail data URLs and invalid navigation targets", () => {
    const items = buildScreenPickerItems(
      [fakeSource("window:1:0", "Malicious", "javascript:alert(1)")],
      enFormat,
    );
    expect(items[0]!.thumbnailDataUrl).toBe("");
    expect(parseScreenPickerNavigation("app-picker://select/0", 2)).toEqual({
      kind: "select",
      index: 0,
    });
    expect(parseScreenPickerNavigation("app-picker://select/2", 2)).toBeNull();
    expect(parseScreenPickerNavigation("app-picker://cancel", 2)).toEqual({
      kind: "cancel",
    });
    expect(parseScreenPickerNavigation("https://evil.example", 2)).toBeNull();
  });

  it("allows selecting a source beyond the 8th entry and resolves undefined on cancel or close", async () => {
    const sources = Array.from({ length: 12 }, (_, idx) =>
      fakeSource(
        idx === 0 ? "screen:0:0" : `window:${idx}:0`,
        idx === 10 ? "Notes" : idx === 11 ? "Notes" : `Source ${idx}`,
        `data:image/png;base64,AA${idx === 10 ? "AA" : "BB"}`,
      ),
    );

    const pickedPromise = openArtifactScreenPickerWindow({
      parent: undefined,
      title: "Share with app.html",
      detail: "Pick a screen or window",
      cancelLabel: "Cancel",
      sources,
      format: enFormat,
    });

    expect(state.modals).toHaveLength(1);
    expect(state.views).toHaveLength(1);
    const navEvent = { preventDefault: vi.fn() };
    state.views[0]!.webContents.emit(
      "will-navigate",
      navEvent,
      "app-picker://select/10",
    );
    expect(navEvent.preventDefault).toHaveBeenCalled();
    await expect(pickedPromise).resolves.toBe(sources[10]);
    expect(state.modals[0]!.destroyed).toBe(true);

    // Cancel returns undefined.
    const cancelPromise = openArtifactScreenPickerWindow({
      parent: undefined,
      title: "Share with app.html",
      detail: "Pick a screen or window",
      cancelLabel: "Cancel",
      sources,
      format: enFormat,
    });
    const cancelEvent = { preventDefault: vi.fn() };
    state.views[1]!.webContents.emit(
      "will-navigate",
      cancelEvent,
      "app-picker://cancel",
    );
    await expect(cancelPromise).resolves.toBeUndefined();

    // Closing the modal directly returns undefined.
    const closePromise = openArtifactScreenPickerWindow({
      parent: undefined,
      title: "Share with app.html",
      detail: "Pick a screen or window",
      cancelLabel: "Cancel",
      sources,
      format: enFormat,
    });
    state.modals[2]!.close();
    await expect(closePromise).resolves.toBeUndefined();

    expect(formatArtifactDisplaySourceLabels([sources[10]!], enFormat)).toEqual(
      ["Window 1: Notes"],
    );
  });
});
