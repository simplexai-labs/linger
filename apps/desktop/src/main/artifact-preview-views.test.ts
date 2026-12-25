import path from "node:path";

import { beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => {
  /* eslint-disable @typescript-eslint/no-require-imports */
  const { EventEmitter } =
    require("node:events") as typeof import("node:events");
  /* eslint-enable @typescript-eslint/no-require-imports */
  const handlers = new Map<string, (...args: unknown[]) => unknown>();
  const views: MockView[] = [];
  const sessions = new Map<string, MockSession>();

  class MockContents extends EventEmitter {
    url = "";
    destroyed = false;
    readonly mainFrame = {} as { top?: unknown };
    openHandler:
      | ((details: { url: string; disposition: string }) => unknown)
      | undefined;
    constructor() {
      super();
      this.mainFrame.top = this.mainFrame;
    }
    readonly loadURL = vi.fn(async (url: string) => {
      this.url = url;
    });
    readonly send = vi.fn();
    readonly close = vi.fn(() => {
      this.destroyed = true;
    });
    readonly setWindowOpenHandler = vi.fn(
      (handler: MockContents["openHandler"]) => {
        this.openHandler = handler;
      },
    );
    getURL = () => this.url;
    isDestroyed = () => this.destroyed;
  }

  class MockView {
    readonly webContents = new MockContents();
    visible = true;
    bounds: Electron.Rectangle | undefined;
    readonly options: { webPreferences: { session: MockSession } };
    readonly setBackgroundColor = vi.fn();
    readonly setBounds = vi.fn((next: Electron.Rectangle) => {
      this.bounds = next;
    });
    readonly setVisible = vi.fn((visible: boolean) => {
      this.visible = visible;
    });
    constructor(options: { webPreferences: { session: MockSession } }) {
      this.options = options;
      views.push(this);
    }
  }

  class MockSession extends EventEmitter {
    readonly partition: string;
    beforeRequestHandler:
      | ((
          details: { url: string; resourceType: string },
          callback: (response: { cancel?: boolean }) => void,
        ) => void)
      | null = null;
    permissionRequestHandler:
      | ((
          webContents: unknown,
          permission: string,
          done: (allowed: boolean) => void,
          details: Record<string, unknown>,
        ) => void)
      | null = null;
    permissionCheckHandler:
      | ((
          webContents: unknown,
          permission: string,
          origin: string,
          details: Record<string, unknown>,
        ) => boolean)
      | null = null;
    displayMediaHandler:
      | ((
          request: {
            frame: { top?: unknown } | null;
            securityOrigin?: string;
          },
          callback: (streams: { video?: unknown }) => void,
        ) => void)
      | null = null;

    readonly webRequest = {
      onBeforeRequest: vi.fn((handler: MockSession["beforeRequestHandler"]) => {
        this.beforeRequestHandler = handler;
      }),
    };
    readonly setPermissionRequestHandler = vi.fn(
      (handler: MockSession["permissionRequestHandler"]) => {
        this.permissionRequestHandler = handler;
      },
    );
    readonly setPermissionCheckHandler = vi.fn(
      (handler: MockSession["permissionCheckHandler"]) => {
        this.permissionCheckHandler = handler;
      },
    );
    readonly setDisplayMediaRequestHandler = vi.fn(
      (handler: MockSession["displayMediaHandler"]) => {
        this.displayMediaHandler = handler;
      },
    );
    readonly clearStorageData = vi.fn(async () => undefined);

    constructor(partition: string) {
      super();
      this.partition = partition;
    }
  }

  class MockWindow extends EventEmitter {
    destroyed = false;
    contentBounds = { x: 0, y: 0, width: 1280, height: 820 };
    readonly contentView = {
      addChildView: vi.fn(),
      removeChildView: vi.fn(),
    };
    isDestroyed = () => this.destroyed;
    getContentBounds = () => this.contentBounds;
  }

  const fromPartition = vi.fn((partition: string) => {
    let existing = sessions.get(partition);
    if (!existing) {
      existing = new MockSession(partition);
      sessions.set(partition, existing);
    }
    return existing;
  });

  return {
    handlers,
    views,
    sessions,
    fromPartition,
    MockContents,
    MockView,
    MockWindow,
  };
});

vi.mock("electron", () => ({
  WebContentsView: state.MockView,
  ipcMain: {
    handle: (channel: string, run: (...args: unknown[]) => unknown) =>
      state.handlers.set(channel, run),
    removeHandler: (channel: string) => state.handlers.delete(channel),
  },
  session: { fromPartition: state.fromPartition },
}));

import type { DesktopCapturerSource } from "electron";

import { IPC } from "../shared/api.js";
import type { ArtifactPermissionScope } from "./artifact-preview-policy.js";
import { ArtifactPreviewViews } from "./artifact-preview-views.js";

const serverUrl = "http://127.0.0.1:3100";
const previewOrigin = "http://127.0.0.1:7799";
const previewUrlA = `${previewOrigin}/v0/document-previews/tok-a/index.html`;
const previewUrlASibling = `${previewOrigin}/v0/document-previews/tok-a/other.html`;
const previewUrlB = `${previewOrigin}/v0/document-previews/tok-b/app.html`;

function setup(options?: {
  confirmPermission?: (request: {
    readonly filename: string;
    readonly scopes: readonly ArtifactPermissionScope[];
  }) => Promise<boolean>;
  ensureSystemMediaAccess?: (kind: "camera" | "microphone") => Promise<boolean>;
  openExternal?: (url: string) => Promise<void>;
  internalServicePorts?: () => Promise<ReadonlySet<number>>;
  pickDisplayMediaSource?: (request: {
    readonly filename: string;
  }) => Promise<DesktopCapturerSource | undefined>;
  resolveHost?: (hostname: string) => Promise<readonly string[]>;
}) {
  const page = new state.MockContents();
  page.url = `${serverUrl}/rooms/room-1`;
  const mainFrame = page.mainFrame;
  Object.assign(page, { getZoomFactor: () => 1 });
  const content = {
    webContents: page,
    getBounds: () => ({ x: 0, y: 40, width: 1280, height: 780 }),
  };
  const window = new state.MockWindow();
  const warn = vi.fn();
  const openExternal = vi.fn(
    options?.openExternal ?? (async (_url: string) => undefined),
  );
  const confirmPermission = vi.fn(
    options?.confirmPermission ??
      (async (_request: {
        readonly filename: string;
        readonly scopes: readonly ArtifactPermissionScope[];
      }) => true),
  );
  const ensureSystemMediaAccess = vi.fn(
    options?.ensureSystemMediaAccess ??
      (async (_kind: "camera" | "microphone") => true),
  );
  const internalServicePorts = vi.fn(
    options?.internalServicePorts ??
      (async () => new Set([3100, 7797, 7798, 5432]) as ReadonlySet<number>),
  );
  const pickDisplayMediaSource = options?.pickDisplayMediaSource
    ? vi.fn(options.pickDisplayMediaSource)
    : undefined;
  const resolveHost = vi.fn(
    options?.resolveHost ?? (async () => ["93.184.216.34"] as const),
  );

  const previews = new ArtifactPreviewViews({
    window: () => window as never,
    content: () => content as never,
    serverUrl: () => serverUrl,
    downloadsDir: () => "/tmp/downloads",
    internalServicePorts,
    openExternal,
    confirmPermission,
    ensureSystemMediaAccess,
    ...(pickDisplayMediaSource ? { pickDisplayMediaSource } : {}),
    resolveHost,
    warn,
  });
  const remove = previews.register();
  const call = (channel: string, ...args: unknown[]) =>
    state.handlers.get(channel)!(
      { sender: page, senderFrame: mainFrame },
      ...args,
    );
  return {
    page,
    window,
    call,
    remove,
    mainFrame,
    previews,
    warn,
    openExternal,
    confirmPermission,
    ensureSystemMediaAccess,
    internalServicePorts,
    pickDisplayMediaSource,
  };
}

beforeEach(() => {
  state.handlers.clear();
  state.views.length = 0;
  state.sessions.clear();
  vi.clearAllMocks();
});

describe("ArtifactPreviewViews", () => {
  it("isolates storage between separate documents on the same preview origin using distinct non-persistent partitions", async () => {
    const { call, window } = setup();
    await call(IPC.artifactPreviewOpen, {
      id: "art-a",
      url: previewUrlA,
      filename: "doc-a.html",
    });
    await call(IPC.artifactPreviewOpen, {
      id: "art-b",
      url: previewUrlB,
      filename: "doc-b.html",
    });

    expect(state.views).toHaveLength(2);
    const sessionA = state.views[0]!.options.webPreferences.session;
    const sessionB = state.views[1]!.options.webPreferences.session;
    expect(sessionA.partition).not.toBe(sessionB.partition);
    expect(sessionA.partition.startsWith("persist:")).toBe(false);
    expect(sessionB.partition.startsWith("persist:")).toBe(false);
    expect(window.contentView.addChildView).toHaveBeenCalledTimes(2);

    // Switching art-a to a different preview session root destroys its old view
    // and allocates a fresh ephemeral partition so storage cannot carry across.
    await call(IPC.artifactPreviewOpen, {
      id: "art-a",
      url: previewUrlB,
      filename: "doc-b-copy.html",
    });
    expect(state.views[0]!.webContents.destroyed).toBe(true);
    expect(sessionA.clearStorageData).toHaveBeenCalledTimes(1);
    const sessionA2 = state.views[2]!.options.webPreferences.session;
    expect(sessionA2.partition).not.toBe(sessionA.partition);
    expect(sessionA2.partition).not.toBe(sessionB.partition);
  });

  it("registers the view synchronously so placement or close arriving during deferred port discovery is honored", async () => {
    let resolvePorts!: (ports: ReadonlySet<number>) => void;
    const deferredPorts = new Promise<ReadonlySet<number>>((resolve) => {
      resolvePorts = resolve;
    });
    const { call } = setup({ internalServicePorts: () => deferredPorts });

    const openPromise = call(IPC.artifactPreviewOpen, {
      id: "art-1",
      url: previewUrlA,
      filename: "deferred.html",
    }) as Promise<void>;

    // Placement arrives before port discovery settles.
    await call(IPC.artifactPreviewPlace, "art-1", {
      x: 600,
      y: 20,
      width: 400,
      height: 500,
    });
    expect(state.views).toHaveLength(0);

    resolvePorts(new Set([3100, 7797]));
    await openPromise;
    expect(state.views).toHaveLength(1);
    expect(state.views[0]!.visible).toBe(true);
    expect(state.views[0]!.bounds).toEqual({
      x: 600,
      y: 60,
      width: 400,
      height: 500,
    });

    // Close arriving during deferred port discovery cancels cleanly without creating a view.
    let resolvePorts2!: (ports: ReadonlySet<number>) => void;
    const deferredPorts2 = new Promise<ReadonlySet<number>>((resolve) => {
      resolvePorts2 = resolve;
    });
    const second = setup({ internalServicePorts: () => deferredPorts2 });
    const countBefore = state.views.length;
    const cancelledOpen = second.call(IPC.artifactPreviewOpen, {
      id: "art-cancel",
      url: previewUrlA,
      filename: "cancelled.html",
    }) as Promise<void>;
    await second.call(IPC.artifactPreviewClose, "art-cancel");
    resolvePorts2(new Set([3100, 7797]));
    await cancelledOpen;
    expect(state.views).toHaveLength(countBefore);
  });

  it("fails closed on initial port discovery failure with structured error, returns capacity_exceeded above MAX_VIEWS, and retains cached protections on later failures", async () => {
    const portsMock = vi
      .fn<() => Promise<ReadonlySet<number>>>()
      .mockRejectedValueOnce(new Error("instance.json corrupt"));
    const first = setup({ internalServicePorts: portsMock });
    await expect(
      first.call(IPC.artifactPreviewOpen, {
        id: "art-fail",
        url: previewUrlA,
        filename: "demo.html",
      }),
    ).resolves.toEqual({
      status: "failed",
      message: "Internal service port policy unavailable",
    });
    expect(state.views).toHaveLength(0);

    // Once a valid port set is established, a subsequent discovery failure
    // retains cached protections for already-open views while failing closed
    // on new opens until discovery succeeds again.
    const secondMock = vi
      .fn<() => Promise<ReadonlySet<number>>>()
      .mockResolvedValueOnce(new Set([3100, 7797, 7798]))
      .mockRejectedValueOnce(new Error("transient read error"))
      .mockResolvedValueOnce(new Set([3100, 7797, 7798, 8797]));
    const second = setup({ internalServicePorts: secondMock });
    await expect(
      second.call(IPC.artifactPreviewOpen, {
        id: "art-1",
        url: previewUrlA,
        filename: "a.html",
      }),
    ).resolves.toEqual({ status: "opened" });
    await expect(
      second.call(IPC.artifactPreviewOpen, {
        id: "art-2",
        url: previewUrlB,
        filename: "b.html",
      }),
    ).resolves.toEqual({
      status: "failed",
      message: "Internal service port policy unavailable",
    });
    expect(state.views).toHaveLength(1);
    const session1 = state.views[0]!.options.webPreferences.session;
    const cb = vi.fn();
    session1.beforeRequestHandler!(
      { url: "http://localhost.:7797/v0/rooms", resourceType: "xhr" },
      cb,
    );
    expect(cb).toHaveBeenCalledWith({ cancel: true });

    // Once discovery recovers, new opens succeed with the refreshed port set.
    await expect(
      second.call(IPC.artifactPreviewOpen, {
        id: "art-2",
        url: previewUrlB,
        filename: "b.html",
      }),
    ).resolves.toEqual({ status: "opened" });
    expect(state.views).toHaveLength(2);
    const session2 = state.views[1]!.options.webPreferences.session;
    const cb2 = vi.fn();
    session2.beforeRequestHandler!(
      { url: "http://127.0.0.1:8797/v0/rooms", resourceType: "xhr" },
      cb2,
    );
    expect(cb2).toHaveBeenCalledWith({ cancel: true });

    // Opening past MAX_VIEWS (8) returns structured capacity_exceeded instead of throwing.
    const cap = setup();
    for (let i = 1; i <= 8; i++) {
      await expect(
        cap.call(IPC.artifactPreviewOpen, {
          id: `cap-${i}`,
          url: `${previewOrigin}/v0/document-previews/tok-${i}/index.html`,
          filename: `doc-${i}.html`,
        }),
      ).resolves.toEqual({ status: "opened" });
    }
    await expect(
      cap.call(IPC.artifactPreviewOpen, {
        id: "cap-9",
        url: `${previewOrigin}/v0/document-previews/tok-9/index.html`,
        filename: "doc-9.html",
      }),
    ).resolves.toEqual({ status: "capacity_exceeded" });
  });

  it("binds permission requests and checks strictly to the requesting main frame and document URL, denying same-origin subframes and invalidating grants on sibling navigation", async () => {
    const confirmPermission = vi.fn(async () => true);
    const { call } = setup({ confirmPermission });
    await call(IPC.artifactPreviewOpen, {
      id: "art-1",
      url: previewUrlA,
      filename: "camera.html",
    });
    const view = state.views[0]!;
    const contents = view.webContents;
    const s = view.options.webPreferences.session;

    // Subframes are denied camera access even inside the same preview view.
    const subframeDone = vi.fn();
    s.permissionRequestHandler!(contents, "media", subframeDone, {
      mediaTypes: ["video"],
      isMainFrame: false,
      requestingUrl: "https://embedded.example/frame.html",
    });
    expect(subframeDone).toHaveBeenCalledWith(false);
    expect(confirmPermission).not.toHaveBeenCalled();

    // Main frame for current document prompts once and caches grant.
    const mainDone = vi.fn();
    s.permissionRequestHandler!(contents, "media", mainDone, {
      mediaTypes: ["video"],
      isMainFrame: true,
      requestingUrl: previewUrlA,
    });
    await vi.waitFor(() => expect(mainDone).toHaveBeenCalledWith(true));
    expect(confirmPermission).toHaveBeenCalledTimes(1);

    // Permission check rejects mismatched origins, same-origin subframes
    // (even after the main frame received a grant), and mismatched document URLs.
    expect(
      s.permissionCheckHandler!(contents, "media", "https://other.example", {
        mediaType: "video",
        isMainFrame: true,
        requestingUrl: previewUrlA,
      }),
    ).toBe(false);
    expect(
      s.permissionCheckHandler!(contents, "media", previewOrigin, {
        mediaType: "video",
        isMainFrame: false,
        requestingUrl: previewUrlA,
      }),
    ).toBe(false);
    expect(
      s.permissionCheckHandler!(contents, "media", previewOrigin, {
        mediaType: "video",
        isMainFrame: true,
        requestingUrl: previewUrlASibling,
      }),
    ).toBe(false);
    expect(
      s.permissionCheckHandler!(contents, "media", previewOrigin, {
        mediaType: "unknown",
        isMainFrame: true,
        requestingUrl: previewUrlA,
      }),
    ).toBe(false);
    expect(
      s.permissionCheckHandler!(contents, "media", previewOrigin, {
        mediaType: "video",
        isMainFrame: true,
        requestingUrl: previewUrlA,
      }),
    ).toBe(true);

    // Navigating to a sibling document under the same token revokes grants and updates filename.
    contents.url = previewUrlASibling;
    contents.emit("did-navigate", {}, previewUrlASibling, 200);
    expect(
      s.permissionCheckHandler!(contents, "media", previewOrigin, {
        mediaType: "video",
        isMainFrame: true,
        requestingUrl: previewUrlASibling,
      }),
    ).toBe(false);

    // A permission request for the sibling prompts again using the sibling's filename.
    const siblingDone = vi.fn();
    s.permissionRequestHandler!(contents, "media", siblingDone, {
      mediaTypes: ["video"],
      isMainFrame: true,
      requestingUrl: previewUrlASibling,
    });
    await vi.waitFor(() => expect(siblingDone).toHaveBeenCalledWith(true));
    expect(confirmPermission).toHaveBeenCalledTimes(2);
    expect(confirmPermission).toHaveBeenLastCalledWith({
      filename: "other.html",
      scopes: ["camera"],
    });
  });

  it("handles Electron 44 screen capture permission sequence without authorizing camera/mic, uses explicit picker, and revalidates after selection", async () => {
    const display1 = {
      id: "screen:0:0",
      name: "Built-in Display",
    } as DesktopCapturerSource;
    const display2 = {
      id: "screen:1:0",
      name: "External Display",
    } as DesktopCapturerSource;
    let resolvePicker!: (source: DesktopCapturerSource | undefined) => void;
    const confirmPermission = vi.fn(async () => true);
    const ensureSystemMediaAccess = vi.fn(async () => true);
    const pickDisplayMediaSource = vi
      .fn<
        (request: {
          readonly filename: string;
        }) => Promise<DesktopCapturerSource | undefined>
      >()
      .mockResolvedValueOnce(display2)
      .mockResolvedValueOnce(undefined)
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolvePicker = resolve;
          }),
      );
    const { call } = setup({
      confirmPermission,
      ensureSystemMediaAccess,
      pickDisplayMediaSource,
    });
    await call(IPC.artifactPreviewOpen, {
      id: "art-1",
      url: previewUrlA,
      filename: "recorder.html",
    });
    const view = state.views[0]!;
    const contents = view.webContents;
    const s = view.options.webPreferences.session;

    // Descendant subframe (even with top === mainFrame) is denied display capture.
    const subframeCb = vi.fn();
    s.displayMediaHandler!(
      { frame: { top: contents.mainFrame }, securityOrigin: previewOrigin },
      subframeCb,
    );
    expect(subframeCb).toHaveBeenCalledWith({});

    // Electron 44 fires setPermissionRequestHandler("media", { mediaTypes: [] })
    // immediately before setDisplayMediaRequestHandler for getDisplayMedia().
    // Verify it prompts ONLY for "screen" (never camera/microphone) and skips
    // camera/mic macOS TCC checks, then hands directly off to the source picker
    // without prompting twice.
    const screenPermDone = vi.fn();
    s.permissionRequestHandler!(contents, "media", screenPermDone, {
      mediaTypes: [],
      isMainFrame: true,
      requestingUrl: previewUrlA,
    });
    await vi.waitFor(() => expect(screenPermDone).toHaveBeenCalledWith(true));
    expect(confirmPermission).toHaveBeenCalledTimes(1);
    expect(confirmPermission).toHaveBeenCalledWith({
      filename: "recorder.html",
      scopes: ["screen"],
    });
    expect(ensureSystemMediaAccess).not.toHaveBeenCalled();
    // Camera and microphone MUST remain ungranted after screen approval.
    expect(
      s.permissionCheckHandler!(contents, "media", previewOrigin, {
        mediaType: "video",
        isMainFrame: true,
        requestingUrl: previewUrlA,
      }),
    ).toBe(false);
    expect(
      s.permissionCheckHandler!(contents, "media", previewOrigin, {
        mediaType: "audio",
        isMainFrame: true,
        requestingUrl: previewUrlA,
      }),
    ).toBe(false);

    // Main frame chooses Display 2 via explicit picker (reusing the just-approved "screen" grant).
    const cbChosen = vi.fn();
    s.displayMediaHandler!(
      { frame: contents.mainFrame, securityOrigin: previewOrigin },
      cbChosen,
    );
    await vi.waitFor(() =>
      expect(cbChosen).toHaveBeenCalledWith({ video: display2 }),
    );
    expect(confirmPermission).toHaveBeenCalledTimes(1);
    expect(pickDisplayMediaSource).toHaveBeenCalledWith({
      filename: "recorder.html",
    });

    // User cancels source picker -> denied with {} and clears cached screen grant.
    const cbCancelled = vi.fn();
    s.displayMediaHandler!(
      { frame: contents.mainFrame, securityOrigin: previewOrigin },
      cbCancelled,
    );
    await vi.waitFor(() => expect(cbCancelled).toHaveBeenCalledWith({}));

    // Document navigates to a sibling while picker is open -> denied even if picker returns a source.
    const cbNavigated = vi.fn();
    s.displayMediaHandler!(
      { frame: contents.mainFrame, securityOrigin: previewOrigin },
      cbNavigated,
    );
    await vi.waitFor(() =>
      expect(pickDisplayMediaSource).toHaveBeenCalledTimes(3),
    );
    contents.url = previewUrlASibling;
    contents.emit("did-navigate", {}, previewUrlASibling, 200);
    resolvePicker(display1);
    await vi.waitFor(() => expect(cbNavigated).toHaveBeenCalledWith({}));
  });

  it("blocks IPC calls from non-main frames or non-Linger origins and rejects non-preview URLs", async () => {
    const { page, mainFrame, call } = setup();
    const open = state.handlers.get(IPC.artifactPreviewOpen)!;
    expect(() =>
      open(
        { sender: page, senderFrame: {} },
        { id: "art-1", url: previewUrlA, filename: "demo.html" },
      ),
    ).toThrow("Not allowed");

    page.url = "https://evil.example/";
    expect(() =>
      open(
        { sender: page, senderFrame: mainFrame },
        { id: "art-1", url: previewUrlA, filename: "demo.html" },
      ),
    ).toThrow("Not allowed");

    page.url = `${serverUrl}/rooms/room-1`;
    await expect(
      call(IPC.artifactPreviewOpen, {
        id: "art-1",
        url: "https://example.com/index.html",
        filename: "index.html",
      }),
    ).resolves.toEqual({
      status: "failed",
      message: "Invalid artifact preview request",
    });
    expect(state.views).toHaveLength(0);
  });

  it("routes external links to system browser, pre-fills Downloads, and reports HTTP 404 / load / crash failures", async () => {
    const { call, openExternal, page } = setup();
    await call(IPC.artifactPreviewOpen, {
      id: "art-1",
      url: previewUrlA,
      filename: "chart.html",
    });
    const view = state.views[0]!;
    const contents = view.webContents;
    const s = view.options.webPreferences.session;

    await call(IPC.artifactPreviewPlace, "art-1", {
      x: 500,
      y: 10,
      width: 400,
      height: 500,
    });
    expect(view.visible).toBe(true);

    // External link opens in system browser; internal loopback SSRF link is blocked.
    const externalNav = {
      url: "https://example.com/docs",
      preventDefault: vi.fn(),
    };
    contents.emit("will-navigate", externalNav);
    expect(externalNav.preventDefault).toHaveBeenCalled();
    await vi.waitFor(() =>
      expect(openExternal).toHaveBeenCalledWith("https://example.com/docs"),
    );

    openExternal.mockClear();
    const internalNav = {
      url: "http://localhost.:7797/v0/rooms",
      preventDefault: vi.fn(),
    };
    contents.emit("will-navigate", internalNav);
    expect(internalNav.preventDefault).toHaveBeenCalled();
    await new Promise((resolve) => setTimeout(resolve, 10));
    expect(openExternal).not.toHaveBeenCalled();

    // will-download pre-fills Downloads folder.
    const allowedItem = {
      getFilename: () => "../../quarterly-report.csv",
      setSaveDialogOptions: vi.fn(),
      cancel: vi.fn(),
    };
    s.emit("will-download", {}, allowedItem, contents);
    expect(allowedItem.setSaveDialogOptions).toHaveBeenCalledWith({
      defaultPath: path.join("/tmp/downloads", "quarterly-report.csv"),
    });

    // HTTP 404 hides the view and reports http_error.
    contents.emit("did-navigate", {}, previewUrlA, 404);
    expect(view.visible).toBe(false);
    expect(page.send).toHaveBeenLastCalledWith(
      IPC.artifactPreviewState,
      "art-1",
      {
        status: "failed",
        url: previewUrlA,
        reason: "http_error",
        httpStatus: 404,
      },
    );

    // Reload recovers visibility on did-finish-load.
    await call(IPC.artifactPreviewReload, "art-1");
    contents.emit("did-finish-load");
    expect(view.visible).toBe(true);

    // Main-frame load failure hides view; crash reports crashed.
    contents.emit(
      "did-fail-load",
      {},
      -102,
      "ERR_CONNECTION_REFUSED",
      previewUrlA,
      true,
    );
    expect(view.visible).toBe(false);
    contents.emit("render-process-gone", {}, { reason: "crashed" });
    expect(page.send).toHaveBeenLastCalledWith(
      IPC.artifactPreviewState,
      "art-1",
      { status: "failed", url: previewUrlA, reason: "crashed" },
    );
  });

  it("expands to full window bounds on HTML fullscreen and tears down views + sessions on unregister", async () => {
    const { call, window, remove } = setup();
    await call(IPC.artifactPreviewOpen, {
      id: "art-1",
      url: previewUrlA,
      filename: "slides.html",
    });
    const view = state.views[0]!;
    const s = view.options.webPreferences.session;
    await call(IPC.artifactPreviewPlace, "art-1", {
      x: 640,
      y: 20,
      width: 500,
      height: 600,
    });

    view.webContents.emit("enter-html-full-screen");
    expect(view.bounds).toEqual({ x: 0, y: 0, width: 1280, height: 820 });
    window.contentBounds = { x: 0, y: 0, width: 1440, height: 900 };
    window.emit("resize");
    expect(view.bounds).toEqual({ x: 0, y: 0, width: 1440, height: 900 });
    view.webContents.emit("leave-html-full-screen");
    expect(view.bounds).toEqual({ x: 640, y: 60, width: 500, height: 600 });

    remove();
    expect(view.webContents.destroyed).toBe(true);
    expect(s.clearStorageData).toHaveBeenCalled();
    expect(s.beforeRequestHandler).toBeNull();
    expect(s.permissionRequestHandler).toBeNull();
    expect(s.permissionCheckHandler).toBeNull();
    expect(state.handlers.size).toBe(0);
  });

  it("tears down views and isolated sessions on suspendAll (close-to-tray) and notifies mounted surfaces once on resumeSuspended", async () => {
    const { call, previews, page, window } = setup();
    await call(IPC.artifactPreviewOpen, {
      id: "art-a",
      url: previewUrlA,
      filename: "camera.html",
    });
    await call(IPC.artifactPreviewOpen, {
      id: "art-b",
      url: previewUrlB,
      filename: "screen.html",
    });
    const viewA = state.views[0]!;
    const viewB = state.views[1]!;
    const sessionA = viewA.options.webPreferences.session;
    const sessionB = viewB.options.webPreferences.session;

    page.send.mockClear();
    previews.suspendAll();

    // Both views and ephemeral sessions are destroyed immediately so hidden
    // close-to-tray windows cannot keep capturing camera/mic/screen tracks.
    expect(viewA.webContents.destroyed).toBe(true);
    expect(viewB.webContents.destroyed).toBe(true);
    expect(window.contentView.removeChildView).toHaveBeenCalledWith(viewA);
    expect(window.contentView.removeChildView).toHaveBeenCalledWith(viewB);
    expect(sessionA.clearStorageData).toHaveBeenCalledTimes(1);
    expect(sessionB.clearStorageData).toHaveBeenCalledTimes(1);
    expect(page.send).toHaveBeenCalledWith(IPC.artifactPreviewState, "art-a", {
      status: "suspended",
      url: previewUrlA,
    });
    expect(page.send).toHaveBeenCalledWith(IPC.artifactPreviewState, "art-b", {
      status: "suspended",
      url: previewUrlB,
    });

    // Closing one preview while hidden prevents it from being resumed later.
    await call(IPC.artifactPreviewClose, "art-b");

    page.send.mockClear();
    previews.resumeSuspended();
    expect(page.send).toHaveBeenCalledTimes(1);
    expect(page.send).toHaveBeenCalledWith(IPC.artifactPreviewState, "art-a", {
      status: "resumed",
      url: previewUrlA,
    });

    // Subsequent resumeSuspended() calls are idempotent once drained.
    page.send.mockClear();
    previews.resumeSuspended();
    expect(page.send).not.toHaveBeenCalled();

    // Reopening after resume allocates a fresh isolated session partition.
    await call(IPC.artifactPreviewOpen, {
      id: "art-a",
      url: previewUrlA,
      filename: "camera.html",
    });
    const reopenedSession = state.views[2]!.options.webPreferences.session;
    expect(reopenedSession.partition).not.toBe(sessionA.partition);
  });

  it("defers late preview opens arriving after an empty suspendAll until resumeSuspended", async () => {
    const { call, previews, page } = setup();
    // Window hides to tray before any preview has finished opening (e.g. while
    // the renderer is still awaiting a preview-session API response).
    previews.suspendAll();
    page.send.mockClear();

    const late = await call(IPC.artifactPreviewOpen, {
      id: "art-late",
      url: previewUrlA,
      filename: "late.html",
    });
    expect(late).toEqual({ status: "opened" });
    expect(state.views).toHaveLength(0);
    expect(page.send).toHaveBeenCalledWith(
      IPC.artifactPreviewState,
      "art-late",
      {
        status: "suspended",
        url: previewUrlA,
      },
    );

    // When the window returns, resumeSuspended emits resumed so the renderer
    // opens the view visibly and creates its first WebContentsView.
    page.send.mockClear();
    previews.resumeSuspended();
    expect(page.send).toHaveBeenCalledWith(
      IPC.artifactPreviewState,
      "art-late",
      {
        status: "resumed",
        url: previewUrlA,
      },
    );

    await call(IPC.artifactPreviewOpen, {
      id: "art-late",
      url: previewUrlA,
      filename: "late.html",
    });
    expect(state.views).toHaveLength(1);
    expect(state.views[0]!.webContents.loadURL).toHaveBeenCalledWith(
      previewUrlA,
    );

    // Main-page navigation/reload (`closeAll`) while hidden must NOT clear
    // tray suspension; replacement page opens stay deferred until show.
    previews.suspendAll();
    previews.closeAll();
    page.send.mockClear();
    const afterReload = await call(IPC.artifactPreviewOpen, {
      id: "art-after-reload",
      url: previewUrlB,
      filename: "reloaded.html",
    });
    expect(afterReload).toEqual({ status: "opened" });
    expect(state.views).toHaveLength(1);
    expect(page.send).toHaveBeenCalledWith(
      IPC.artifactPreviewState,
      "art-after-reload",
      { status: "suspended", url: previewUrlB },
    );

    page.send.mockClear();
    previews.resumeSuspended();
    expect(page.send).toHaveBeenCalledWith(
      IPC.artifactPreviewState,
      "art-after-reload",
      { status: "resumed", url: previewUrlB },
    );
    await call(IPC.artifactPreviewOpen, {
      id: "art-after-reload",
      url: previewUrlB,
      filename: "reloaded.html",
    });
    expect(state.views).toHaveLength(2);
    expect(state.views[1]!.webContents.loadURL).toHaveBeenCalledWith(
      previewUrlB,
    );
  });

  it("blocks DNS loopback/private aliases and alternate numeric IPs in onBeforeRequest and external links, and fails closed on teardown or DNS errors", async () => {
    let releasePendingDns!: (ips: readonly string[]) => void;
    const resolveHost = vi.fn(async (hostname: string) => {
      if (hostname === "127.0.0.1.nip.io") return ["127.0.0.1"];
      if (hostname === "169.254.169.254.nip.io") return ["169.254.169.254"];
      if (hostname === "dns-error.invalid") throw new Error("EAI_AGAIN");
      if (hostname === "slow-public.example") {
        return await new Promise<readonly string[]>((resolve) => {
          releasePendingDns = resolve;
        });
      }
      return ["93.184.216.34"];
    });
    const { call, openExternal } = setup({ resolveHost });
    await call(IPC.artifactPreviewOpen, {
      id: "art-ssrf",
      url: previewUrlA,
      filename: "ssrf.html",
    });
    const view = state.views[0]!;
    const s = view.options.webPreferences.session;

    // Alternate numeric IPv4 is blocked synchronously.
    const hexCb = vi.fn();
    s.beforeRequestHandler!(
      { url: "http://0x7f000001:7797/v0/rooms", resourceType: "xhr" },
      hexCb,
    );
    expect(hexCb).toHaveBeenCalledWith({ cancel: true });

    // DNS loopback alias resolving to 127.0.0.1 is cancelled asynchronously.
    const nipCb = vi.fn();
    s.beforeRequestHandler!(
      { url: "http://127.0.0.1.nip.io:7797/v0/rooms", resourceType: "xhr" },
      nipCb,
    );
    await vi.waitFor(() =>
      expect(nipCb).toHaveBeenCalledWith({ cancel: true }),
    );

    // Cloud metadata alias resolving to 169.254.169.254 is cancelled.
    const metaCb = vi.fn();
    s.beforeRequestHandler!(
      {
        url: "http://169.254.169.254.nip.io/latest/meta-data/",
        resourceType: "xhr",
      },
      metaCb,
    );
    await vi.waitFor(() =>
      expect(metaCb).toHaveBeenCalledWith({ cancel: true }),
    );

    // DNS failure fails closed.
    const errCb = vi.fn();
    s.beforeRequestHandler!(
      { url: "https://dns-error.invalid/script.js", resourceType: "script" },
      errCb,
    );
    await vi.waitFor(() =>
      expect(errCb).toHaveBeenCalledWith({ cancel: true }),
    );

    // Public CDN resolving to global unicast IP is allowed.
    const okCb = vi.fn();
    s.beforeRequestHandler!(
      { url: "https://cdn.example.com/lib.js", resourceType: "script" },
      okCb,
    );
    await vi.waitFor(() => expect(okCb).toHaveBeenCalledWith({}));

    // External link targeting a DNS loopback alias is never opened in system browser.
    openExternal.mockClear();
    const aliasNav = {
      url: "http://127.0.0.1.nip.io:7797/v0/rooms",
      preventDefault: vi.fn(),
    };
    view.webContents.emit("will-navigate", aliasNav);
    expect(aliasNav.preventDefault).toHaveBeenCalled();
    await new Promise((resolve) => setTimeout(resolve, 10));
    expect(openExternal).not.toHaveBeenCalled();

    // Closing the preview while a DNS lookup is in flight cancels the pending request.
    const slowCb = vi.fn();
    s.beforeRequestHandler!(
      { url: "https://slow-public.example/app.js", resourceType: "script" },
      slowCb,
    );
    await vi.waitFor(() => expect(releasePendingDns).toBeDefined());
    await call(IPC.artifactPreviewClose, "art-ssrf");
    releasePendingDns(["93.184.216.34"]);
    await vi.waitFor(() =>
      expect(slowCb).toHaveBeenCalledWith({ cancel: true }),
    );
  });
});
