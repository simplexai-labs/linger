// @vitest-environment jsdom
import type { BaseWindow, DesktopCapturerSource } from "electron";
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
    executedScripts: string[] = [];
    windowOpenHandler?: (details: { url: string }) => { action: string };
    readonly setWindowOpenHandler = vi.fn(
      (handler: (details: { url: string }) => { action: string }) => {
        this.windowOpenHandler = handler;
      },
    );
    readonly loadURL = vi.fn(async (url: string) => {
      this.loadedUrl = url;
    });
    readonly executeJavaScript = vi.fn(async (script: string) => {
      this.executedScripts.push(script);
      return undefined;
    });
    readonly focus = vi.fn();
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
    readonly setMenu = vi.fn();
    readonly setMenuBarVisibility = vi.fn();
    readonly getContentBounds = () => ({ x: 0, y: 0, width: 680, height: 500 });
    readonly isDestroyed = () => this.destroyed;
    readonly close = vi.fn(() => {
      if (this.destroyed) return;
      this.emit("close");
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
  desktopCapturer: {
    getSources: vi.fn(async () => []),
  },
}));

import {
  ArtifactScreenPickerController,
  buildScreenPickerItems,
  formatArtifactDisplaySourceLabels,
  openArtifactScreenPickerWindow,
  parseScreenPickerNavigation,
  renderScreenPickerShellHtml,
} from "./artifact-screen-picker.js";

function fakeSource(
  id: string,
  name: string,
  thumbnailDataUrl = "",
  jpegBytes?: Buffer,
): DesktopCapturerSource {
  return {
    id,
    name,
    display_id: "",
    appIcon: null as never,
    thumbnail: {
      isEmpty: () => thumbnailDataUrl.length === 0 && !jpegBytes,
      toDataURL: () => thumbnailDataUrl,
      ...(jpegBytes ? { toJPEG: () => jpegBytes } : {}),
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

  it("includes every source beyond the 8th entry with distinct thumbnails, prefers JPEG encoding, and escapes untrusted titles", () => {
    const thumbA = "data:image/png;base64,AAAA";
    const thumbB = "data:image/png;base64,BBBB";
    const jpegBuf = Buffer.from([0xff, 0xd8, 0xff, 0xd9]);
    const sources: DesktopCapturerSource[] = [
      fakeSource("screen:0:0", "Built-in Display", thumbA, jpegBuf),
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
    expect(items[0]!.thumbnailDataUrl).toBe(
      `data:image/jpeg;base64,${jpegBuf.toString("base64")}`,
    );
    expect(items[2]!.label).toBe("Window 3: Notes");
    expect(items[3]!.label).toBe("Window 4: Notes");
    expect(items[2]!.thumbnailDataUrl).toBe(thumbA);
    expect(items[3]!.thumbnailDataUrl).toBe(thumbB);
    expect(items[10]!.label).toBe("Window 11: Target Beyond Eighth");

    // Static shell must remain compact, keep dark-mode CSS after light-mode
    // rules, and render cards safely via `window.__setPickerData()`.
    const shell = renderScreenPickerShellHtml();
    expect(shell.length).toBeLessThan(6_000);
    expect(shell).toContain("window.__setPickerData");
    const baseCardIdx = shell.indexOf(".card { display: flex;");
    const baseCancelIdx = shell.indexOf(
      ".cancel:hover { background: #f2f1ed; }",
    );
    const darkMediaIdx = shell.indexOf("@media (prefers-color-scheme: dark)");
    expect(baseCardIdx).toBeGreaterThan(-1);
    expect(baseCancelIdx).toBeGreaterThan(baseCardIdx);
    expect(darkMediaIdx).toBeGreaterThan(baseCancelIdx);

    // Execute the live shell script in jsdom and drive `window.__setPickerData()`
    // with untrusted XSS titles and a hostile `javascript:` thumbnail payload.
    const [, bodyContent] = /<body>([\s\S]*)<\/body>/u.exec(shell)!;
    const [, inlineScript] = /<script>([\s\S]*)<\/script>/u.exec(bodyContent!)!;
    document.body.innerHTML = bodyContent!.replace(
      /<script>[\s\S]*<\/script>/u,
      "",
    );
    const navigations: string[] = [];
    const winListeners: Array<{
      type: string;
      listener: EventListenerOrEventListenerObject;
    }> = [];
    const origWinAdd = window.addEventListener.bind(window);
    const fakeLocation = {
      _href: "about:blank",
      get href() {
        return this._href;
      },
      set href(next: string) {
        this._href = next;
        navigations.push(next);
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
    try {
      new Function("window", inlineScript!)(fakeWindowObj);
      const setPickerData = (
        fakeWindowObj as unknown as {
          __setPickerData: (payload: unknown) => void;
        }
      ).__setPickerData;
      setPickerData({
        title: "Choose what to share",
        detail: "Select a screen or window.",
        cancelLabel: "Cancel",
        items: [
          ...items,
          {
            index: 11,
            id: "window:11:0",
            kind: "window",
            label: "Window 12: Bad Image",
            thumbnailDataUrl: "javascript:alert(1)",
          },
        ],
      });

      const cards = document.querySelectorAll<HTMLButtonElement>(".card");
      expect(cards).toHaveLength(12);
      const eleventh = document.querySelector<HTMLButtonElement>(
        '[data-source-index="10"]',
      )!;
      expect(eleventh.querySelector(".label")?.textContent).toBe(
        "Window 11: Target Beyond Eighth",
      );
      expect(eleventh.querySelector("img.thumb")?.getAttribute("src")).toBe(
        thumbB,
      );

      // Untrusted XSS title is inserted via textContent, never parsed as HTML.
      const xssCard = document.querySelector<HTMLButtonElement>(
        '[data-source-index="6"]',
      )!;
      expect(xssCard.querySelector(".label")?.textContent).toBe(
        "Window 7: <img src=x onerror=alert(1)>",
      );
      expect(xssCard.querySelector(".label img")).toBeNull();
      expect(document.querySelectorAll("img[onerror]")).toHaveLength(0);

      // SAFE_IMG_RE rejects hostile thumbnail URLs injected directly into payload.
      const hostileImgCard = document.querySelector<HTMLButtonElement>(
        '[data-source-index="11"]',
      )!;
      expect(hostileImgCard.querySelector("img")).toBeNull();
      expect(hostileImgCard.querySelector(".thumb--empty")).not.toBeNull();

      // Clicking a card, Cancel, or pressing Escape navigates with the expected URL.
      eleventh.click();
      document.getElementById("cancel-btn")!.click();
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
      expect(navigations).toEqual([
        "app-picker://select/10",
        "app-picker://cancel",
        "app-picker://cancel",
      ]);
    } finally {
      for (const { type, listener } of winListeners) {
        window.removeEventListener(type, listener);
      }
      document.body.innerHTML = "";
    }
  });

  it("keeps loadURL under 10 KB for 40 large thumbnails by injecting payload via executeJavaScript on did-finish-load", async () => {
    const bigJpeg = Buffer.alloc(64 * 1024, 0xab);
    const sources = Array.from({ length: 40 }, (_, idx) =>
      fakeSource(`window:${idx}:0`, `Big Window ${idx}`, "", bigJpeg),
    );

    const pickedPromise = openArtifactScreenPickerWindow({
      parent: undefined,
      title: "Share with app.html",
      detail: "Pick a screen or window",
      cancelLabel: "Cancel",
      sources,
      format: enFormat,
    });

    const view = state.views[0]!;
    expect(view.webContents.loadedUrl.length).toBeLessThan(10_000);
    expect(view.webContents.executeJavaScript).not.toHaveBeenCalled();

    view.webContents.emit("did-finish-load");
    expect(view.webContents.executeJavaScript).toHaveBeenCalledOnce();
    const script = view.webContents.executedScripts[0]!;
    expect(script).toContain("window.__setPickerData(");
    expect(script).toContain("Window 40: Big Window 39");
    expect(script).toContain("data:image/jpeg;base64,");

    view.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "app-picker://select/39",
    );
    await expect(pickedPromise).resolves.toBe(sources[39]);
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

  it("allows selecting a source beyond the 8th entry and resolves undefined on cancel, close, or render-process-gone", async () => {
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

    // Renderer crash (`render-process-gone`) closes the modal and resolves undefined.
    const crashPromise = openArtifactScreenPickerWindow({
      parent: undefined,
      title: "Share with app.html",
      detail: "Pick a screen or window",
      cancelLabel: "Cancel",
      sources,
      format: enFormat,
    });
    state.views[3]!.webContents.emit("render-process-gone");
    await expect(crashPromise).resolves.toBeUndefined();
    expect(state.modals[3]!.destroyed).toBe(true);

    expect(formatArtifactDisplaySourceLabels([sources[10]!], enFormat)).toEqual(
      ["Window 1: Notes"],
    );
  });

  it("deduplicates concurrent requests, aborts if window hides/destroys during getSources, and dismisses open modals cleanly", async () => {
    const source = fakeSource(
      "screen:0:0",
      "Primary",
      "data:image/png;base64,AA",
    );
    let canShow = true;
    let resolveSources!: (items: DesktopCapturerSource[]) => void;
    const getSources = vi.fn(
      () =>
        new Promise<DesktopCapturerSource[]>((resolve) => {
          resolveSources = resolve;
        }),
    );
    const parent = new state.MockBaseWindow({}) as unknown as BaseWindow;
    const controller = new ArtifactScreenPickerController({
      window: () => parent,
      canShow: () => canShow,
      strings: (filename) => ({
        title: `Share with ${filename}`,
        detail: "Pick",
        cancelLabel: "Cancel",
        format: enFormat,
      }),
      getSources,
      warn: vi.fn(),
    });

    // 1. Concurrent second request fails closed without invoking getSources twice or opening two modals.
    const first = controller.pick("a.html");
    const concurrent = await controller.pick("b.html");
    expect(concurrent).toBeUndefined();
    expect(getSources).toHaveBeenCalledTimes(1);

    resolveSources([source]);
    await vi.waitFor(() => expect(state.modals).toHaveLength(2));

    // Dismissing during open modal closes it cleanly and resolves undefined.
    controller.dismiss();
    await expect(first).resolves.toBeUndefined();
    expect(state.modals[1]!.destroyed).toBe(true);

    // 2. Window hiding/destroying while getSources() is pending must not open an orphaned modal.
    const duringHide = controller.pick("a.html");
    expect(getSources).toHaveBeenCalledTimes(2);
    canShow = false;
    resolveSources([source]);
    await expect(duringHide).resolves.toBeUndefined();
    expect(state.modals).toHaveLength(2);

    // 2b. dismiss() while getSources() is pending cancels even when canShow() stays true
    // (for example, main-page navigation or renderer crash during enumeration).
    canShow = true;
    const duringDismiss = controller.pick("a.html");
    expect(getSources).toHaveBeenCalledTimes(3);
    controller.dismiss();
    resolveSources([source]);
    await expect(duringDismiss).resolves.toBeUndefined();
    expect(state.modals).toHaveLength(2);

    // 3. Once window is visible again, a fresh pick succeeds normally.
    canShow = true;
    const fresh = controller.pick("a.html", "tab-a");
    resolveSources([source]);
    await vi.waitFor(() => expect(state.modals).toHaveLength(3));
    // Scoped dismiss for another preview ID must NOT close tab-a's picker.
    controller.dismiss("tab-b");
    expect(state.modals[2]!.destroyed).toBe(false);
    // Scoped dismiss for the owning preview ID closes it cleanly.
    controller.dismiss("tab-a");
    await expect(fresh).resolves.toBeUndefined();
    expect(state.modals[2]!.destroyed).toBe(true);

    // 4. Subsequent pick still succeeds after scoped dismiss.
    const nextPick = controller.pick("a.html", "tab-a");
    resolveSources([source]);
    await vi.waitFor(() => expect(state.modals).toHaveLength(4));
    state.views
      .at(-1)!
      .webContents.emit(
        "will-navigate",
        { preventDefault: vi.fn() },
        "app-picker://select/0",
      );
    await expect(nextPick).resolves.toBe(source);
  });

  it("removes the default menu bar, keeps Linux transient windows closable (without modal dialog flags), and handles close/Alt+F4/Ctrl+W/Escape", async () => {
    const source = fakeSource(
      "screen:0:0",
      "Primary",
      "data:image/png;base64,AA",
    );
    const parent = new state.MockBaseWindow({}) as unknown as BaseWindow;

    // 1. Linux: omits modal: true so X11/Openbox keeps titlebar close + WM_DELETE_WINDOW,
    //    strips menu bar before sizing, and handles native `close` event cleanly.
    const linuxPromise = openArtifactScreenPickerWindow({
      parent,
      title: "Share with probe.html",
      detail: "Pick",
      cancelLabel: "Cancel",
      sources: [source],
      format: enFormat,
      platform: "linux",
    });
    const linuxModal = state.modals.at(-1)!;
    expect(linuxModal.options).toMatchObject({
      parent,
      closable: true,
      autoHideMenuBar: true,
    });
    expect(linuxModal.options.modal).toBeUndefined();
    expect(linuxModal.setMenu).toHaveBeenCalledWith(null);
    expect(linuxModal.setMenuBarVisibility).toHaveBeenCalledWith(false);
    const linuxView = state.views.at(-1)!;
    linuxView.webContents.emit("did-finish-load");
    expect(linuxView.webContents.focus).toHaveBeenCalledTimes(1);
    linuxModal.emit("focus");
    expect(linuxView.webContents.focus).toHaveBeenCalledTimes(2);
    linuxModal.emit("close");
    await expect(linuxPromise).resolves.toBeUndefined();
    expect(linuxView.webContents.destroyed).toBe(true);

    // 2. Windows: keeps modal: true + strips menu bar + handles Alt+F4 via before-input-event.
    const winPromise = openArtifactScreenPickerWindow({
      parent,
      title: "Share with probe.html",
      detail: "Pick",
      cancelLabel: "Cancel",
      sources: [source],
      format: enFormat,
      platform: "win32",
    });
    const winModal = state.modals.at(-1)!;
    expect(winModal.options).toMatchObject({
      parent,
      modal: true,
      closable: true,
      autoHideMenuBar: true,
    });
    expect(winModal.setMenu).toHaveBeenCalledWith(null);
    expect(winModal.setMenuBarVisibility).toHaveBeenCalledWith(false);
    const altF4Event = { preventDefault: vi.fn() };
    state.views.at(-1)!.webContents.emit("before-input-event", altF4Event, {
      type: "keyDown",
      key: "F4",
      alt: true,
      control: false,
      meta: false,
    });
    expect(altF4Event.preventDefault).toHaveBeenCalledOnce();
    await expect(winPromise).resolves.toBeUndefined();
    expect(winModal.destroyed).toBe(true);

    // 3. Linux Ctrl+W via before-input-event dismisses cleanly.
    const ctrlWPromise = openArtifactScreenPickerWindow({
      parent,
      title: "Share with probe.html",
      detail: "Pick",
      cancelLabel: "Cancel",
      sources: [source],
      format: enFormat,
      platform: "linux",
    });
    const ctrlWEvent = { preventDefault: vi.fn() };
    state.views.at(-1)!.webContents.emit("before-input-event", ctrlWEvent, {
      type: "keyDown",
      key: "w",
      alt: false,
      control: true,
      meta: false,
    });
    expect(ctrlWEvent.preventDefault).toHaveBeenCalledOnce();
    await expect(ctrlWPromise).resolves.toBeUndefined();
  });

  it("allows overriding picker title and detail via optional copy parameter while falling back to host strings", async () => {
    const source = fakeSource(
      "screen:0:0",
      "Primary",
      "data:image/png;base64,AA",
    );
    const parent = new state.MockBaseWindow({}) as unknown as BaseWindow;
    const controller = new ArtifactScreenPickerController({
      window: () => parent,
      canShow: () => true,
      strings: (filename) => ({
        title: `Default title (${filename})`,
        detail: `Default detail (${filename})`,
        cancelLabel: "Cancel",
        format: enFormat,
      }),
      getSources: vi.fn(async () => [source]),
      warn: vi.fn(),
    });

    // 1. Both title and detail overridden.
    const customPick = controller.pick("", undefined, {
      title: "Choose what to share with Linger",
      detail: "Select a screen or window to share, or cancel to deny access.",
    });
    await vi.waitFor(() => expect(state.modals).toHaveLength(2));
    const customModal = state.modals.at(-1)!;
    const customView = state.views.at(-1)!;
    expect(customModal.options.title).toBe("Choose what to share with Linger");
    customView.webContents.emit("did-finish-load");
    expect(customView.webContents.executedScripts[0]).toContain(
      '"title":"Choose what to share with Linger"',
    );
    expect(customView.webContents.executedScripts[0]).toContain(
      '"detail":"Select a screen or window to share, or cancel to deny access."',
    );
    customView.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "app-picker://select/0",
    );
    await expect(customPick).resolves.toBe(source);

    // 2. Partial override keeps the host string for the omitted field.
    const partialPick = controller.pick("demo.html", undefined, {
      title: "Custom Title Only",
    });
    await vi.waitFor(() => expect(state.modals).toHaveLength(3));
    const partialView = state.views.at(-1)!;
    partialView.webContents.emit("did-finish-load");
    expect(partialView.webContents.executedScripts[0]).toContain(
      '"title":"Custom Title Only"',
    );
    expect(partialView.webContents.executedScripts[0]).toContain(
      '"detail":"Default detail (demo.html)"',
    );
    partialView.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "app-picker://cancel",
    );
    await expect(partialPick).resolves.toBeUndefined();
  });

  it("supports custom canShow and parentless standalone pickers when host.canShow() is false and handles abort, cancel, and scoped dismiss", async () => {
    const source = fakeSource(
      "screen:0:0",
      "Primary",
      "data:image/png;base64,AA",
    );
    let resolveSources!: (items: DesktopCapturerSource[]) => void;
    const getSources = vi.fn(
      () =>
        new Promise<DesktopCapturerSource[]>((resolve) => {
          resolveSources = resolve;
        }),
    );
    const parent = new state.MockBaseWindow({}) as unknown as BaseWindow;
    const controller = new ArtifactScreenPickerController({
      window: () => parent,
      canShow: () => false,
      strings: (filename) => ({
        title: `Default title (${filename})`,
        detail: `Default detail (${filename})`,
        cancelLabel: "Cancel",
        format: enFormat,
      }),
      getSources,
      warn: vi.fn(),
    });

    // Default host.canShow() === false blocks pick without enumerating sources.
    await expect(controller.pick("a.html")).resolves.toBeUndefined();
    expect(getSources).not.toHaveBeenCalled();

    // 1. Custom canShow + parent: () => undefined opens a standalone modal even
    // while host.canShow() is false and resolves the selected source.
    let customCanShow = true;
    const standalonePick = controller.pick("", "__display_media__", {
      title: "Choose what to share with Linger",
      detail: "Select a screen or window.",
      canShow: () => customCanShow,
      parent: () => undefined,
    });
    expect(getSources).toHaveBeenCalledTimes(1);
    resolveSources([source]);
    await vi.waitFor(() => expect(state.modals).toHaveLength(2));
    const standaloneModal = state.modals.at(-1)!;
    expect(standaloneModal.options.parent).toBeUndefined();
    expect(standaloneModal.options.modal).toBeUndefined();
    state.views
      .at(-1)!
      .webContents.emit(
        "will-navigate",
        { preventDefault: vi.fn() },
        "app-picker://select/0",
      );
    await expect(standalonePick).resolves.toBe(source);

    // 2. If custom canShow flips false while getSources() is pending, abort
    // without opening a modal.
    const abortedPick = controller.pick("", "__display_media__", {
      canShow: () => customCanShow,
      parent: () => undefined,
    });
    expect(getSources).toHaveBeenCalledTimes(2);
    customCanShow = false;
    resolveSources([source]);
    await expect(abortedPick).resolves.toBeUndefined();
    expect(state.modals).toHaveLength(2);

    // 3. Scoped dismiss closes only the matching standalone picker cleanly;
    // canceling via navigation also resolves undefined.
    customCanShow = true;
    const dismissedPick = controller.pick("", "__display_media__", {
      canShow: () => customCanShow,
      parent: () => undefined,
    });
    resolveSources([source]);
    await vi.waitFor(() => expect(state.modals).toHaveLength(3));
    const dismissModal = state.modals.at(-1)!;
    controller.dismiss("tab-other");
    expect(dismissModal.destroyed).toBe(false);
    controller.dismiss("__display_media__");
    await expect(dismissedPick).resolves.toBeUndefined();
    expect(dismissModal.destroyed).toBe(true);

    const canceledPick = controller.pick("", "__display_media__", {
      canShow: () => customCanShow,
      parent: () => undefined,
    });
    resolveSources([source]);
    await vi.waitFor(() => expect(state.modals).toHaveLength(4));
    state.views
      .at(-1)!
      .webContents.emit(
        "will-navigate",
        { preventDefault: vi.fn() },
        "app-picker://cancel",
      );
    await expect(canceledPick).resolves.toBeUndefined();
  });
});
