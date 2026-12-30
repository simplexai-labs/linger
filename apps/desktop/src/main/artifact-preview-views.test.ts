import path from "node:path";
import vm from "node:vm";

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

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
    readonly executeJavaScript = vi.fn(async (_code: string) => undefined);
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
          callback: (streams: { video?: unknown } | null) => void,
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
    readonly closeAllConnections = vi.fn(async () => undefined);
    readonly clearStorageData = vi.fn(async () => undefined);
    readonly setProxy = vi.fn(
      async (_config: {
        mode: string;
        pacScript?: string;
        proxyRules?: string;
        proxyBypassRules?: string;
      }) => undefined,
    );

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

  const clipboardWrite = vi.fn(async (_items: unknown[]) => undefined);
  const clipboardWriteText = vi.fn(async (_text: string) => undefined);
  class MockClipboardItem {
    readonly items: Record<string, unknown>;
    constructor(items: Record<string, unknown>) {
      this.items = items;
    }
  }

  return {
    handlers,
    views,
    sessions,
    fromPartition,
    clipboardWrite,
    clipboardWriteText,
    MockClipboardItem,
    MockContents,
    MockView,
    MockWindow,
  };
});

vi.mock("electron", () => ({
  ClipboardItem: state.MockClipboardItem,
  WebContentsView: state.MockView,
  clipboard: {
    write: state.clipboardWrite,
    writeText: state.clipboardWriteText,
  },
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

const cleanups: Array<() => void> = [];

function setup(options?: {
  serverUrl?: () => string | undefined;
  approvedPreviewOrigins?: () => Promise<ReadonlySet<string>>;
  resolveRemotePreviewOrigin?: (request: {
    readonly serverUrl: string;
    readonly documentVersionId: string;
  }) => Promise<string | undefined>;
  confirmPermission?: (request: {
    readonly filename: string;
    readonly scopes: readonly ArtifactPermissionScope[];
  }) => Promise<boolean>;
  ensureSystemMediaAccess?: (kind: "camera" | "microphone") => Promise<boolean>;
  openExternal?: (url: string) => Promise<void>;
  pickDisplayMediaSource?: (request: {
    readonly id?: string;
    readonly filename: string;
  }) => Promise<DesktopCapturerSource | undefined>;
  dismissDisplayMediaPicker?: (previewId?: string) => void;
  resolveHost?: (hostname: string) => Promise<readonly string[]>;
}) {
  const resolveServerUrl = options?.serverUrl ?? (() => serverUrl);
  const page = new state.MockContents();
  page.url = `${resolveServerUrl() ?? serverUrl}/rooms/room-1`;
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
  const pickDisplayMediaSource = options?.pickDisplayMediaSource
    ? vi.fn(options.pickDisplayMediaSource)
    : undefined;
  const dismissDisplayMediaPicker = options?.dismissDisplayMediaPicker
    ? vi.fn(options.dismissDisplayMediaPicker)
    : undefined;
  const resolveHost = vi.fn(
    options?.resolveHost ?? (async () => ["93.184.216.34"] as const),
  );

  const resolveRemotePreviewOrigin = options?.resolveRemotePreviewOrigin
    ? vi.fn(options.resolveRemotePreviewOrigin)
    : undefined;

  const previews = new ArtifactPreviewViews({
    window: () => window as never,
    content: () => content as never,
    serverUrl: resolveServerUrl,
    downloadsDir: () => "/tmp/downloads",
    approvedPreviewOrigins:
      options?.approvedPreviewOrigins ??
      (async () => new Set(["http://127.0.0.1:7799"])),
    ...(resolveRemotePreviewOrigin ? { resolveRemotePreviewOrigin } : {}),
    openExternal,
    confirmPermission,
    ensureSystemMediaAccess,
    ...(pickDisplayMediaSource ? { pickDisplayMediaSource } : {}),
    ...(dismissDisplayMediaPicker ? { dismissDisplayMediaPicker } : {}),
    resolveHost,
    proxyEnv: {},
    warn,
  });
  const remove = previews.register();
  cleanups.push(remove);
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
    pickDisplayMediaSource,
    dismissDisplayMediaPicker,
    resolveRemotePreviewOrigin,
  };
}

afterEach(() => {
  while (cleanups.length > 0) {
    cleanups.pop()!();
  }
});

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

  it("registers the view synchronously so placement or close arriving during deferred origin discovery is honored", async () => {
    let resolveOrigins!: (origins: ReadonlySet<string>) => void;
    const deferredOrigins = new Promise<ReadonlySet<string>>((resolve) => {
      resolveOrigins = resolve;
    });
    const { call } = setup({ approvedPreviewOrigins: () => deferredOrigins });

    const openPromise = call(IPC.artifactPreviewOpen, {
      id: "art-1",
      url: previewUrlA,
      filename: "deferred.html",
    }) as Promise<void>;

    // Placement arrives before origin discovery settles.
    await call(IPC.artifactPreviewPlace, "art-1", {
      x: 600,
      y: 20,
      width: 400,
      height: 500,
    });
    expect(state.views).toHaveLength(0);

    resolveOrigins(new Set([previewOrigin]));
    await openPromise;
    expect(state.views).toHaveLength(1);
    expect(state.views[0]!.visible).toBe(true);
    expect(state.views[0]!.bounds).toEqual({
      x: 600,
      y: 60,
      width: 400,
      height: 500,
    });

    // Close arriving during deferred origin discovery cancels cleanly without creating a view.
    let resolveOrigins2!: (origins: ReadonlySet<string>) => void;
    const deferredOrigins2 = new Promise<ReadonlySet<string>>((resolve) => {
      resolveOrigins2 = resolve;
    });
    const second = setup({ approvedPreviewOrigins: () => deferredOrigins2 });
    const countBefore = state.views.length;
    const cancelledOpen = second.call(IPC.artifactPreviewOpen, {
      id: "art-cancel",
      url: previewUrlA,
      filename: "cancelled.html",
    }) as Promise<void>;
    await second.call(IPC.artifactPreviewClose, "art-cancel");
    resolveOrigins2(new Set([previewOrigin]));
    await cancelledOpen;
    expect(state.views).toHaveLength(countBefore);
  });

  it("fails closed on preview origin discovery failure with structured error, returns capacity_exceeded above MAX_VIEWS, and recovers once discovery succeeds", async () => {
    const originsMock = vi
      .fn<() => Promise<ReadonlySet<string>>>()
      .mockRejectedValueOnce(new Error("document-preview.env corrupt"));
    const first = setup({ approvedPreviewOrigins: originsMock });
    await expect(
      first.call(IPC.artifactPreviewOpen, {
        id: "art-fail",
        url: previewUrlA,
        filename: "demo.html",
      }),
    ).resolves.toEqual({
      status: "failed",
      message: "document-preview.env corrupt",
    });
    expect(state.views).toHaveLength(0);

    // A transient discovery failure rejects new opens fail-closed while already-open
    // views keep blocking loopback/private origins, and subsequent opens recover.
    const secondMock = vi
      .fn<() => Promise<ReadonlySet<string>>>()
      .mockResolvedValueOnce(new Set([previewOrigin]))
      .mockRejectedValueOnce(new Error("transient read error"))
      .mockResolvedValueOnce(new Set([previewOrigin]));
    const second = setup({ approvedPreviewOrigins: secondMock });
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
      message: "transient read error",
    });
    expect(state.views).toHaveLength(1);
    const session1 = state.views[0]!.options.webPreferences.session;
    const cb = vi.fn();
    session1.beforeRequestHandler!(
      { url: "http://localhost.:7797/v0/rooms", resourceType: "xhr" },
      cb,
    );
    expect(cb).toHaveBeenCalledWith({ cancel: true });

    // Once discovery recovers, new opens succeed cleanly.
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

  it("preserves main-frame grants on non-committing will-navigate downloads and ignores subframe will-redirect while still blocking external main-frame redirects", async () => {
    const confirmPermission = vi.fn(async () => true);
    const { call } = setup({ confirmPermission });
    await call(IPC.artifactPreviewOpen, {
      id: "art-nav-guard",
      url: previewUrlA,
      filename: "camera.html",
    });
    const view = state.views[0]!;
    const contents = view.webContents;
    const s = view.options.webPreferences.session;

    // Grant camera for the active document.
    const granted = vi.fn();
    s.permissionRequestHandler!(contents, "media", granted, {
      mediaTypes: ["video"],
      isMainFrame: true,
      requestingUrl: previewUrlA,
    });
    await vi.waitFor(() => expect(granted).toHaveBeenCalledWith(true));

    // 1. Clicking a downloadable sibling link fires `will-navigate` without
    // committing `did-navigate` (`contents.getURL()` remains on `index.html`).
    const downloadNav = {
      url: `${previewOrigin}/v0/document-previews/tok-a/report.csv`,
      preventDefault: vi.fn(),
    };
    contents.emit("will-navigate", downloadNav);
    expect(downloadNav.preventDefault).not.toHaveBeenCalled();
    expect(
      s.permissionCheckHandler!(contents, "media", previewOrigin, {
        mediaType: "video",
        isMainFrame: true,
        requestingUrl: previewUrlA,
      }),
    ).toBe(true);

    // 2. Subframe external 302 redirect and same-session subframe redirect must
    // NOT be blocked by the main-frame redirect guard and must NOT revoke grants.
    const subframeExternalRedirect = {
      url: "https://cdn.example/v2/embed.html",
      isMainFrame: false,
      preventDefault: vi.fn(),
    };
    contents.emit("will-redirect", subframeExternalRedirect);
    expect(subframeExternalRedirect.preventDefault).not.toHaveBeenCalled();

    const subframeSiblingRedirect = {
      url: previewUrlASibling,
      isMainFrame: false,
      preventDefault: vi.fn(),
    };
    contents.emit("will-redirect", subframeSiblingRedirect);
    expect(subframeSiblingRedirect.preventDefault).not.toHaveBeenCalled();
    expect(
      s.permissionCheckHandler!(contents, "media", previewOrigin, {
        mediaType: "video",
        isMainFrame: true,
        requestingUrl: previewUrlA,
      }),
    ).toBe(true);

    // 3. Main-frame external redirect IS still blocked, while a main-frame
    // same-session redirect does not revoke grants until `did-navigate` commits.
    const mainExternalRedirect = {
      url: "https://evil.example/phish",
      isMainFrame: true,
      preventDefault: vi.fn(),
    };
    contents.emit("will-redirect", mainExternalRedirect);
    expect(mainExternalRedirect.preventDefault).toHaveBeenCalledTimes(1);

    const mainSiblingRedirect = {
      url: previewUrlASibling,
      isMainFrame: true,
      preventDefault: vi.fn(),
    };
    contents.emit("will-redirect", mainSiblingRedirect);
    expect(mainSiblingRedirect.preventDefault).not.toHaveBeenCalled();
    expect(
      s.permissionCheckHandler!(contents, "media", previewOrigin, {
        mediaType: "video",
        isMainFrame: true,
        requestingUrl: previewUrlA,
      }),
    ).toBe(true);

    // Once `did-navigate` commits, grants are revoked for the new document.
    contents.url = previewUrlASibling;
    contents.emit("did-navigate", {}, previewUrlASibling, 200);
    expect(
      s.permissionCheckHandler!(contents, "media", previewOrigin, {
        mediaType: "video",
        isMainFrame: true,
        requestingUrl: previewUrlASibling,
      }),
    ).toBe(false);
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

    // Electron 44 throws TypeError synchronously if callback({}) is called
    // when video was requested; only callback(null) or callback({ video }) is valid.
    const makeElectron44Callback = () =>
      vi.fn((streams: { video?: unknown } | null) => {
        if (streams !== null && !streams.video) {
          throw new TypeError(
            "Video was requested, but no video stream was provided",
          );
        }
      });

    // Real Electron 44 serializes securityOrigin / requestingOrigin with a
    // trailing slash (e.g. "http://127.0.0.1:4123/").
    const trailingSlashOrigin = `${previewOrigin}/`;

    // Descendant subframe (even with top === mainFrame) is denied display capture with null.
    const subframeCb = makeElectron44Callback();
    s.displayMediaHandler!(
      {
        frame: { top: contents.mainFrame },
        securityOrigin: trailingSlashOrigin,
      },
      subframeCb,
    );
    expect(subframeCb).toHaveBeenCalledWith(null);

    // Foreign or malformed securityOrigin is denied with null without prompting.
    for (const badOrigin of [
      "http://127.0.0.1:3100/",
      "null",
      `${previewOrigin}/nested`,
    ]) {
      const badOriginCb = makeElectron44Callback();
      s.displayMediaHandler!(
        { frame: contents.mainFrame, securityOrigin: badOrigin },
        badOriginCb,
      );
      expect(badOriginCb).toHaveBeenCalledWith(null);
    }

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
    // setPermissionCheckHandler must also accept Electron 44 trailing-slash
    // origins while rejecting foreign or path-bearing origins.
    expect(
      s.permissionCheckHandler!(
        contents,
        "clipboard-sanitized-write",
        trailingSlashOrigin,
        {
          isMainFrame: true,
          requestingUrl: previewUrlA,
          securityOrigin: trailingSlashOrigin,
        },
      ),
    ).toBe(true);
    expect(
      s.permissionCheckHandler!(
        contents,
        "clipboard-sanitized-write",
        "http://127.0.0.1:3100/",
        {
          isMainFrame: true,
          requestingUrl: previewUrlA,
          securityOrigin: "http://127.0.0.1:3100/",
        },
      ),
    ).toBe(false);
    // Camera and microphone MUST remain ungranted after screen approval.
    expect(
      s.permissionCheckHandler!(contents, "media", trailingSlashOrigin, {
        mediaType: "video",
        isMainFrame: true,
        requestingUrl: previewUrlA,
        securityOrigin: trailingSlashOrigin,
      }),
    ).toBe(false);
    expect(
      s.permissionCheckHandler!(contents, "media", trailingSlashOrigin, {
        mediaType: "audio",
        isMainFrame: true,
        requestingUrl: previewUrlA,
        securityOrigin: trailingSlashOrigin,
      }),
    ).toBe(false);

    // Main frame chooses Display 2 via explicit picker (reusing the just-approved
    // "screen" grant) even when Electron passes trailing-slash securityOrigin.
    const cbChosen = makeElectron44Callback();
    s.displayMediaHandler!(
      { frame: contents.mainFrame, securityOrigin: trailingSlashOrigin },
      cbChosen,
    );
    await vi.waitFor(() =>
      expect(cbChosen).toHaveBeenCalledWith({ video: display2 }),
    );
    expect(confirmPermission).toHaveBeenCalledTimes(1);
    expect(pickDisplayMediaSource).toHaveBeenCalledWith({
      id: "art-1",
      filename: "recorder.html",
    });

    // User cancels source picker -> denied with null (never {}) and clears cached screen grant.
    const cbCancelled = makeElectron44Callback();
    s.displayMediaHandler!(
      { frame: contents.mainFrame, securityOrigin: trailingSlashOrigin },
      cbCancelled,
    );
    await vi.waitFor(() => expect(cbCancelled).toHaveBeenCalledWith(null));

    // Document navigates to a sibling while picker is open -> denied with null even if picker returns a source.
    const cbNavigated = makeElectron44Callback();
    s.displayMediaHandler!(
      { frame: contents.mainFrame, securityOrigin: trailingSlashOrigin },
      cbNavigated,
    );
    await vi.waitFor(() =>
      expect(pickDisplayMediaSource).toHaveBeenCalledTimes(3),
    );
    contents.url = previewUrlASibling;
    contents.emit("did-navigate", {}, previewUrlASibling, 200);
    resolvePicker(display1);
    await vi.waitFor(() => expect(cbNavigated).toHaveBeenCalledWith(null));
  });

  it("dismisses an active display-media picker when the owning preview tab hides, reloads, closes, fails, crashes, or hides during permission prompt", async () => {
    const activePickers = new Map<
      string,
      (source: DesktopCapturerSource | undefined) => void
    >();
    const pickDisplayMediaSource = vi.fn(
      (request: { readonly id?: string; readonly filename: string }) =>
        new Promise<DesktopCapturerSource | undefined>((resolve) => {
          activePickers.set(request.id ?? "", resolve);
        }),
    );
    const dismissDisplayMediaPicker = vi.fn((previewId?: string) => {
      if (previewId === undefined) {
        for (const [id, resolve] of [...activePickers.entries()]) {
          activePickers.delete(id);
          resolve(undefined);
        }
        return;
      }
      const resolve = activePickers.get(previewId);
      if (resolve) {
        activePickers.delete(previewId);
        resolve(undefined);
      }
    });
    const confirmPermission = vi.fn(async () => true);
    const { call, previews } = setup({
      confirmPermission,
      pickDisplayMediaSource,
      dismissDisplayMediaPicker,
    });

    await call(IPC.artifactPreviewOpen, {
      id: "tab-1",
      url: previewUrlA,
      filename: "probe.html",
    });
    const view1 = state.views[0]!;
    const s1 = view1.options.webPreferences.session;

    // 1. Hiding the preview tab (e.g. switching tabs or collapsing panel)
    //    dismisses the active picker immediately and cancels getDisplayMedia.
    const cbHide = vi.fn();
    s1.displayMediaHandler!(
      {
        frame: view1.webContents.mainFrame,
        securityOrigin: `${previewOrigin}/`,
      },
      cbHide,
    );
    await vi.waitFor(() => expect(activePickers.has("tab-1")).toBe(true));
    await call(IPC.artifactPreviewHide, "tab-1");
    expect(dismissDisplayMediaPicker).toHaveBeenCalledWith("tab-1");
    await vi.waitFor(() => expect(cbHide).toHaveBeenCalledWith(null));

    // 2. Reloading the preview tab, same-document did-navigate, and same-URL reopen
    //    all dismiss an active picker cleanly.
    const cbReload = vi.fn();
    s1.displayMediaHandler!(
      {
        frame: view1.webContents.mainFrame,
        securityOrigin: `${previewOrigin}/`,
      },
      cbReload,
    );
    await vi.waitFor(() => expect(activePickers.has("tab-1")).toBe(true));
    await call(IPC.artifactPreviewReload, "tab-1");
    expect(dismissDisplayMediaPicker).toHaveBeenCalledWith("tab-1");
    await vi.waitFor(() => expect(cbReload).toHaveBeenCalledWith(null));

    const cbSameDocNav = vi.fn();
    s1.displayMediaHandler!(
      {
        frame: view1.webContents.mainFrame,
        securityOrigin: `${previewOrigin}/`,
      },
      cbSameDocNav,
    );
    await vi.waitFor(() => expect(activePickers.has("tab-1")).toBe(true));
    view1.webContents.emit("did-navigate", {}, `${previewUrlA}?v=2`, 200);
    expect(dismissDisplayMediaPicker).toHaveBeenCalledWith("tab-1");
    await vi.waitFor(() => expect(cbSameDocNav).toHaveBeenCalledWith(null));

    const cbSameUrlReopen = vi.fn();
    s1.displayMediaHandler!(
      {
        frame: view1.webContents.mainFrame,
        securityOrigin: `${previewOrigin}/`,
      },
      cbSameUrlReopen,
    );
    await vi.waitFor(() => expect(activePickers.has("tab-1")).toBe(true));
    await call(IPC.artifactPreviewOpen, {
      id: "tab-1",
      url: previewUrlA,
      filename: "probe.html",
    });
    expect(dismissDisplayMediaPicker).toHaveBeenCalledWith("tab-1");
    await vi.waitFor(() => expect(cbSameUrlReopen).toHaveBeenCalledWith(null));

    // 3. Hiding while confirmPermission is still pending aborts both Electron 44's
    //    step-1 permissionRequestHandler("media", { mediaTypes: [] }) and direct
    //    displayMediaRequestHandler without caching "screen" or opening the picker.
    let deferStep1!: (ok: boolean) => void;
    confirmPermission.mockImplementationOnce(
      () =>
        new Promise<boolean>((resolve) => {
          deferStep1 = resolve;
        }),
    );
    const permDone = vi.fn();
    const picksBeforeStep1 = pickDisplayMediaSource.mock.calls.length;
    s1.permissionRequestHandler!(view1.webContents, "media", permDone, {
      mediaTypes: [],
      isMainFrame: true,
      requestingUrl: previewUrlA,
    });
    await vi.waitFor(() => expect(deferStep1).toBeDefined());
    await call(IPC.artifactPreviewHide, "tab-1");
    deferStep1(true);
    await vi.waitFor(() => expect(permDone).toHaveBeenCalledWith(false));
    expect(pickDisplayMediaSource).toHaveBeenCalledTimes(picksBeforeStep1);

    // Confirm "screen" was NOT leaked into grantedScopes: a subsequent request
    // must prompt again rather than bypassing confirmPermission.
    let deferResolve!: (ok: boolean) => void;
    confirmPermission.mockImplementationOnce(
      () =>
        new Promise<boolean>((resolve) => {
          deferResolve = resolve;
        }),
    );
    const cbHideDuringPrompt = vi.fn();
    s1.displayMediaHandler!(
      {
        frame: view1.webContents.mainFrame,
        securityOrigin: `${previewOrigin}/`,
      },
      cbHideDuringPrompt,
    );
    await vi.waitFor(() => expect(deferResolve).toBeDefined());
    const picksBefore = pickDisplayMediaSource.mock.calls.length;
    await call(IPC.artifactPreviewHide, "tab-1");
    deferResolve(true);
    await vi.waitFor(() =>
      expect(cbHideDuringPrompt).toHaveBeenCalledWith(null),
    );
    expect(pickDisplayMediaSource).toHaveBeenCalledTimes(picksBefore);

    // 4. Post-selection hide race: picker resolves a real source, then hide runs
    //    before the continuation resumes -> must callback(null), revoke cached
    //    "screen" grant, and re-prompt confirmPermission on the next request.
    const cbPostSelectionHide = vi.fn();
    s1.displayMediaHandler!(
      {
        frame: view1.webContents.mainFrame,
        securityOrigin: `${previewOrigin}/`,
      },
      cbPostSelectionHide,
    );
    await vi.waitFor(() => expect(activePickers.has("tab-1")).toBe(true));
    const resolvePicked = activePickers.get("tab-1")!;
    activePickers.delete("tab-1");
    resolvePicked({
      id: "screen:0:0",
      name: "Built-in Display",
    } as DesktopCapturerSource);
    call(IPC.artifactPreviewHide, "tab-1");
    await vi.waitFor(() =>
      expect(cbPostSelectionHide).toHaveBeenCalledWith(null),
    );

    const promptsBeforeNext = confirmPermission.mock.calls.length;
    const cbAfterPostSelectionHide = vi.fn();
    s1.displayMediaHandler!(
      {
        frame: view1.webContents.mainFrame,
        securityOrigin: `${previewOrigin}/`,
      },
      cbAfterPostSelectionHide,
    );
    await vi.waitFor(() => expect(activePickers.has("tab-1")).toBe(true));
    expect(confirmPermission).toHaveBeenCalledTimes(promptsBeforeNext + 1);
    expect(confirmPermission).toHaveBeenLastCalledWith({
      filename: "probe.html",
      scopes: ["screen"],
    });
    await call(IPC.artifactPreviewHide, "tab-1");
    await vi.waitFor(() =>
      expect(cbAfterPostSelectionHide).toHaveBeenCalledWith(null),
    );

    // 5. Closing the preview tab (e.g. clicking tab x) dismisses the active picker.
    const cbClose = vi.fn();
    s1.displayMediaHandler!(
      {
        frame: view1.webContents.mainFrame,
        securityOrigin: `${previewOrigin}/`,
      },
      cbClose,
    );
    await vi.waitFor(() => expect(activePickers.has("tab-1")).toBe(true));
    await call(IPC.artifactPreviewClose, "tab-1");
    expect(dismissDisplayMediaPicker).toHaveBeenCalledWith("tab-1");
    await vi.waitFor(() => expect(cbClose).toHaveBeenCalledWith(null));

    // 6. Render crash and closeAll() also dismiss active pickers cleanly.
    await call(IPC.artifactPreviewOpen, {
      id: "tab-2",
      url: previewUrlA,
      filename: "probe2.html",
    });
    const view2 = state.views[1]!;
    const s2 = view2.options.webPreferences.session;
    const cbCrash = vi.fn();
    s2.displayMediaHandler!(
      {
        frame: view2.webContents.mainFrame,
        securityOrigin: `${previewOrigin}/`,
      },
      cbCrash,
    );
    await vi.waitFor(() => expect(activePickers.has("tab-2")).toBe(true));
    view2.webContents.emit("render-process-gone", {}, { reason: "crashed" });
    expect(dismissDisplayMediaPicker).toHaveBeenCalledWith("tab-2");
    await vi.waitFor(() => expect(cbCrash).toHaveBeenCalledWith(null));

    previews.closeAll();
    expect(dismissDisplayMediaPicker).toHaveBeenCalledWith();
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

    // OS leave-full-screen exits DOM fullscreen best-effort, restores bounds,
    // and detaches resize listeners so subsequent resizes never trap the app.
    view.webContents.emit("enter-html-full-screen");
    // Repeated enter-html-full-screen drains existing listeners before re-attaching.
    view.webContents.emit("enter-html-full-screen");
    expect(window.listenerCount("resize")).toBe(1);
    expect(window.listenerCount("leave-full-screen")).toBe(1);
    window.emit("leave-full-screen");
    expect(view.webContents.executeJavaScript).toHaveBeenCalledWith(
      expect.stringContaining("document.exitFullscreen"),
    );
    expect(view.bounds).toEqual({ x: 640, y: 60, width: 500, height: 600 });
    expect(window.listenerCount("resize")).toBe(0);
    expect(window.listenerCount("leave-full-screen")).toBe(0);
    // Subsequent place/hide works normally once OS fullscreen exits.
    await call(IPC.artifactPreviewHide, "art-1");
    expect(view.visible).toBe(false);
    await call(IPC.artifactPreviewPlace, "art-1", {
      x: 640,
      y: 20,
      width: 500,
      height: 600,
    });
    expect(view.visible).toBe(true);

    // Sibling navigation exits fullscreen and restores placed bounds.
    view.webContents.emit("enter-html-full-screen");
    expect(view.bounds).toEqual({ x: 0, y: 0, width: 1440, height: 900 });
    view.webContents.emit("did-navigate", {}, previewUrlASibling, 200);
    expect(view.bounds).toEqual({ x: 640, y: 60, width: 500, height: 600 });
    expect(window.listenerCount("resize")).toBe(0);

    // HTTP error, load failure, or renderer crash while fullscreen clears
    // fullscreen and stays hidden even after subsequent window resizes.
    for (const trigger of [
      (c: typeof view.webContents) =>
        c.emit("did-navigate", {}, previewUrlA, 404),
      (c: typeof view.webContents) =>
        c.emit(
          "did-fail-load",
          {},
          -105,
          "ERR_NAME_NOT_RESOLVED",
          previewUrlA,
          true,
        ),
      (c: typeof view.webContents) =>
        c.emit("render-process-gone", {}, { reason: "crashed" }),
    ]) {
      const id = `art-fs-fail-${state.views.length}`;
      await call(IPC.artifactPreviewOpen, {
        id,
        url: previewUrlA,
        filename: "fail.html",
      });
      const v = state.views.at(-1)!;
      await call(IPC.artifactPreviewPlace, id, {
        x: 640,
        y: 20,
        width: 500,
        height: 600,
      });
      v.webContents.emit("enter-html-full-screen");
      expect(v.visible).toBe(true);
      trigger(v.webContents);
      expect(v.visible).toBe(false);
      expect(window.listenerCount("resize")).toBe(0);
      expect(window.listenerCount("leave-full-screen")).toBe(0);
      window.contentBounds = { x: 0, y: 0, width: 1600, height: 1000 };
      window.emit("resize");
      expect(v.visible).toBe(false);
      await call(IPC.artifactPreviewClose, id);
    }

    remove();
    expect(view.webContents.destroyed).toBe(true);
    expect(s.closeAllConnections).toHaveBeenCalled();
    expect(s.clearStorageData).toHaveBeenCalled();
    // Teardown swaps to stateless fail-closed handlers rather than clearing
    // them to null so late keepalive/sendBeacon/permission events stay denied.
    expect(typeof s.beforeRequestHandler).toBe("function");
    const lateBeacon = vi.fn();
    s.beforeRequestHandler!(
      { url: "http://127.0.0.1:7797/v0/rooms", resourceType: "xhr" },
      lateBeacon,
    );
    expect(lateBeacon).toHaveBeenCalledWith({ cancel: true });
    expect(typeof s.permissionRequestHandler).toBe("function");
    const latePerm = vi.fn();
    s.permissionRequestHandler!({}, "media", latePerm, {});
    expect(latePerm).toHaveBeenCalledWith(false);
    expect(typeof s.permissionCheckHandler).toBe("function");
    expect(s.permissionCheckHandler!({}, "media", previewOrigin, {})).toBe(
      false,
    );
    expect(typeof s.displayMediaHandler).toBe("function");
    const lateDisplayMedia = vi.fn();
    s.displayMediaHandler!({ frame: null }, lateDisplayMedia);
    expect(lateDisplayMedia).toHaveBeenCalledWith(null);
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

  it("configures every isolated session with the loopback DNS-pinning SSRF proxy, blocks literal/alternate numeric IPs synchronously, and filters DNS-aliased external links", async () => {
    const resolveHost = vi.fn(async (hostname: string) => {
      if (hostname === "127.0.0.1.nip.io") return ["127.0.0.1"];
      if (hostname === "169.254.169.254.nip.io") return ["169.254.169.254"];
      if (hostname === "dns-error.invalid") throw new Error("EAI_AGAIN");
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

    // Session proxy routes all non-preview outbound traffic through the four
    // scheme-separated loopback SSRF proxy listeners via inline PAC script,
    // returning DIRECT strictly for the active preview origin while
    // `onBeforeRequest` enforces literal loopback/link-local blocking first.
    expect(s.setProxy).toHaveBeenCalledTimes(1);
    const proxyConfig = s.setProxy.mock.calls[0]![0]!;
    expect(proxyConfig).toEqual({
      mode: "pac_script",
      pacScript: expect.stringMatching(
        /^data:application\/x-ns-proxy-autoconfig;charset=utf-8,/,
      ),
    });
    const decodedPac = decodeURIComponent(
      proxyConfig.pacScript!.slice(
        "data:application/x-ns-proxy-autoconfig;charset=utf-8,".length,
      ),
    );
    const findProxy = vm.runInNewContext(
      `${decodedPac}\nFindProxyForURL`,
      Object.create(null),
    ) as (url: string, host: string) => string;
    expect(findProxy(previewUrlA, "127.0.0.1")).toBe("DIRECT");
    expect(findProxy("ws://127.0.0.1:7799/ws", "127.0.0.1")).toMatch(
      /^PROXY 127\.0\.0\.1:\d+$/,
    );
    const schemeProxies = new Set([
      findProxy("http://example.com/", "example.com"),
      findProxy("https://example.com/", "example.com"),
      findProxy("ws://example.com/", "example.com"),
      findProxy("wss://example.com/", "example.com"),
    ]);
    expect(schemeProxies.size).toBe(4);
    for (const entry of schemeProxies) {
      expect(entry).toMatch(/^PROXY 127\.0\.0\.1:\d+$/);
    }
    expect(s.setProxy.mock.invocationCallOrder[0]!).toBeLessThan(
      view.webContents.loadURL.mock.invocationCallOrder[0]!,
    );

    // Alternate numeric IPv4 and private/metadata literals are blocked synchronously.
    const hexCb = vi.fn();
    s.beforeRequestHandler!(
      { url: "http://0x7f000001:7797/v0/rooms", resourceType: "xhr" },
      hexCb,
    );
    expect(hexCb).toHaveBeenCalledWith({ cancel: true });

    const metaCb = vi.fn();
    s.beforeRequestHandler!(
      {
        url: "http://169.254.169.254/latest/meta-data/",
        resourceType: "xhr",
      },
      metaCb,
    );
    expect(metaCb).toHaveBeenCalledWith({ cancel: true });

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
  });

  it("rejects spoofed external or unapproved-port /v0/document-previews/ origins before creating any view or session", async () => {
    const { call, warn } = setup();
    const attacker = await call(IPC.artifactPreviewOpen, {
      id: "art-evil",
      url: "https://attacker.example/v0/document-previews/tok-x/index.html",
      filename: "evil.html",
    });
    expect(attacker).toEqual({
      status: "failed",
      message: "Unapproved artifact preview origin",
    });

    const wrongPort = await call(IPC.artifactPreviewOpen, {
      id: "art-wrong-port",
      url: "http://127.0.0.1:8888/v0/document-previews/tok-x/index.html",
      filename: "other.html",
    });
    expect(wrongPort).toEqual({
      status: "failed",
      message: "Unapproved artifact preview origin",
    });

    expect(state.views).toHaveLength(0);
    expect(state.sessions.size).toBe(0);
    expect(warn).toHaveBeenCalledWith(
      "artifact_preview.unapproved_origin",
      expect.objectContaining({ origin: "https://attacker.example" }),
    );
  });

  it("discovers, caches, and scopes remote isolated preview origins via trusted main-process verification while rejecting spoofing and downgrades", async () => {
    let activeServer = "https://app.example.test";
    const resolveRemotePreviewOrigin = vi.fn(
      async ({
        serverUrl: targetServer,
        documentVersionId,
      }: {
        readonly serverUrl: string;
        readonly documentVersionId: string;
      }): Promise<string | undefined> => {
        if (documentVersionId === "ver_downgrade") {
          return "http://preview.example.test";
        }
        if (targetServer === "https://app.example.test") {
          return "https://preview.example.test";
        }
        return "https://preview-b.example.test";
      },
    );
    const { call, page } = setup({
      serverUrl: () => activeServer,
      approvedPreviewOrigins: async () => new Set<string>(),
      resolveRemotePreviewOrigin,
    });

    // 1. Remote isolated preview origin succeeds once verified against trusted serverUrl.
    const first = await call(IPC.artifactPreviewOpen, {
      id: "remote-1",
      url: "https://preview.example.test/v0/document-previews/tok-r1/index.html",
      filename: "dashboard.html",
      documentVersionId: "ver_101",
    });
    expect(first).toEqual({ status: "opened" });
    expect(resolveRemotePreviewOrigin).toHaveBeenCalledTimes(1);
    expect(resolveRemotePreviewOrigin).toHaveBeenCalledWith({
      serverUrl: "https://app.example.test",
      documentVersionId: "ver_101",
    });

    // 2. Subsequent previews on the same remote server hit the origin cache without re-fetching.
    const second = await call(IPC.artifactPreviewOpen, {
      id: "remote-2",
      url: "https://preview.example.test/v0/document-previews/tok-r2/chart.html",
      filename: "chart.html",
      documentVersionId: "ver_102",
    });
    expect(second).toEqual({ status: "opened" });
    expect(resolveRemotePreviewOrigin).toHaveBeenCalledTimes(1);

    // 3. Spoofed origin fails closed even when a valid documentVersionId is supplied.
    const spoofed = await call(IPC.artifactPreviewOpen, {
      id: "remote-evil",
      url: "https://evil.example.test/v0/document-previews/tok-evil/index.html",
      filename: "evil.html",
      documentVersionId: "ver_101",
    });
    expect(spoofed).toEqual({
      status: "failed",
      message: "Unapproved artifact preview origin",
    });

    // 4. Protocol downgrade (https server -> http preview origin) is rejected fail-closed.
    const downgraded = await call(IPC.artifactPreviewOpen, {
      id: "remote-downgrade",
      url: "http://preview.example.test/v0/document-previews/tok-http/index.html",
      filename: "http.html",
      documentVersionId: "ver_downgrade",
    });
    expect(downgraded).toEqual({
      status: "failed",
      message: "Unapproved artifact preview origin",
    });

    // 5. Path-traversal documentVersionId is ignored so discovery is not invoked.
    const callsBeforeInvalid = resolveRemotePreviewOrigin.mock.calls.length;
    const traversal = await call(IPC.artifactPreviewOpen, {
      id: "remote-traversal",
      url: "https://other.example.test/v0/document-previews/tok-t/index.html",
      filename: "bad.html",
      documentVersionId: "../escape",
    });
    expect(traversal).toEqual({
      status: "failed",
      message: "Unapproved artifact preview origin",
    });
    expect(resolveRemotePreviewOrigin).toHaveBeenCalledTimes(
      callsBeforeInvalid,
    );

    // 6. Switching to another server does not reuse the previous server's cached preview origin.
    activeServer = "https://other-tenant.example.test";
    page.url = `${activeServer}/rooms/room-2`;
    const crossServer = await call(IPC.artifactPreviewOpen, {
      id: "remote-cross-server",
      url: "https://preview.example.test/v0/document-previews/tok-r1/index.html",
      filename: "stale.html",
      documentVersionId: "ver_201",
    });
    expect(crossServer).toEqual({
      status: "failed",
      message: "Unapproved artifact preview origin",
    });

    // 7. A remote non-loopback server cannot whitelist a client loopback origin.
    resolveRemotePreviewOrigin.mockResolvedValueOnce("https://127.0.0.1:8443");
    const loopbackFromRemote = await call(IPC.artifactPreviewOpen, {
      id: "remote-loopback",
      url: "https://127.0.0.1:8443/v0/document-previews/tok-lb/index.html",
      filename: "lb.html",
      documentVersionId: "ver_lb",
    });
    expect(loopbackFromRemote).toEqual({
      status: "failed",
      message: "Unapproved artifact preview origin",
    });
  });

  it("aborts an in-flight suspended open cleanly when closed or superseded after resume", async () => {
    let resolveAuth!: (origin: string | undefined) => void;
    const resolveRemotePreviewOrigin = vi.fn(
      () =>
        new Promise<string | undefined>((resolve) => {
          resolveAuth = resolve;
        }),
    );
    const { call, page, previews, remove } = setup({
      serverUrl: () => "https://app.example.test",
      approvedPreviewOrigins: async () => new Set<string>(),
      resolveRemotePreviewOrigin,
    });
    previews.suspendAll();

    const suspendedOpen = call(IPC.artifactPreviewOpen, {
      id: "race-1",
      url: "https://preview.example.test/v0/document-previews/tok-1/a.html",
      filename: "a.html",
      documentVersionId: "ver_1",
    });
    await vi.waitFor(() =>
      expect(resolveRemotePreviewOrigin).toHaveBeenCalledTimes(1),
    );
    await call(IPC.artifactPreviewClose, "race-1");
    resolveAuth("https://preview.example.test");
    await suspendedOpen;

    // Closed during suspended authorization -> must NOT enqueue a suspended reopen.
    page.send.mockClear();
    previews.resumeSuspended();
    expect(page.send).not.toHaveBeenCalled();

    // Resuming + opening a newer view while an earlier suspended open is still
    // awaiting must NOT overwrite or leak the newer live view.
    remove();
    let resolveStale!: (origin: string | undefined) => void;
    const resolveStaleOrigin = vi
      .fn<() => Promise<string | undefined>>()
      .mockImplementationOnce(
        () =>
          new Promise<string | undefined>((resolve) => {
            resolveStale = resolve;
          }),
      )
      .mockResolvedValueOnce("https://preview2.example.test");
    const second = setup({
      serverUrl: () => "https://app2.example.test",
      approvedPreviewOrigins: async () => new Set<string>(),
      resolveRemotePreviewOrigin: resolveStaleOrigin,
    });
    second.previews.suspendAll();
    const staleOpen = second.call(IPC.artifactPreviewOpen, {
      id: "race-2",
      url: "https://preview2.example.test/v0/document-previews/tok-stale/a.html",
      filename: "a.html",
      documentVersionId: "ver_stale",
    });
    await vi.waitFor(() => expect(resolveStaleOrigin).toHaveBeenCalledTimes(1));
    second.previews.resumeSuspended();
    const freshOpen = await second.call(IPC.artifactPreviewOpen, {
      id: "race-2",
      url: "https://preview2.example.test/v0/document-previews/tok-fresh/b.html",
      filename: "b.html",
      documentVersionId: "ver_fresh",
    });
    expect(freshOpen).toEqual({ status: "opened" });
    const viewsAfterFresh = state.views.length;
    const liveView = state.views.at(-1)!;

    resolveStale("https://preview2.example.test");
    await staleOpen;
    expect(state.views).toHaveLength(viewsAfterFresh);
    expect(liveView.webContents.destroyed).toBe(false);
  });

  it("hides the shared hover overlay before tearing down an existing preview when switching to a session whose open fails", async () => {
    let failOrigins = false;
    const { call } = setup({
      approvedPreviewOrigins: vi.fn(async () => {
        if (failOrigins) throw new Error("preview origin metadata unavailable");
        return new Set(["http://127.0.0.1:7799"]);
      }),
    });

    await call(IPC.artifactPreviewOpen, {
      id: "art-switch",
      url: previewUrlA,
      filename: "doc-a.html",
    });
    await call(IPC.artifactPreviewPlace, "art-switch", {
      x: 500,
      y: 20,
      width: 460,
      height: 600,
    });
    await call(IPC.artifactPreviewSetOverlay, "art-switch", {
      buttons: [{ id: "download", icon: "download", label: "Download" }],
      menuItems: [],
      keepVisible: true,
    });

    // The shared overlay WebContentsView is the second view created after art-switch.
    const overlayView = state.views[1]!;
    expect(overlayView).toBeDefined();
    overlayView.setVisible.mockClear();

    // Switching to another session fails during origin discovery; overlay must hide
    // immediately so it never lingers visible over the page without a preview.
    failOrigins = true;
    const switched = await call(IPC.artifactPreviewOpen, {
      id: "art-switch",
      url: previewUrlB,
      filename: "doc-b.html",
    });
    expect(switched).toEqual({
      status: "failed",
      message: "preview origin metadata unavailable",
    });
    expect(overlayView.setVisible).toHaveBeenCalledWith(false);
  });

  it("returns focus to the main renderer WebContents before dispatching overlay menu actions", async () => {
    const { call, page } = setup();
    const focus = vi.fn();
    Object.assign(page, { focus });

    await call(IPC.artifactPreviewOpen, {
      id: "art-focus",
      url: previewUrlA,
      filename: "doc-a.html",
    });
    await call(IPC.artifactPreviewPlace, "art-focus", {
      x: 500,
      y: 20,
      width: 460,
      height: 600,
    });
    await call(IPC.artifactPreviewSetOverlay, "art-focus", {
      buttons: [{ id: "download", icon: "download", label: "Download" }],
      menuItems: [{ id: "copy-link", icon: "copy-link", label: "Copy link" }],
      moreLabel: "More",
      keepVisible: true,
    });

    const overlayView = state.views[1]!;
    overlayView.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "https://overlay.linger.invalid/menu/open",
    );
    focus.mockClear();
    page.send.mockClear();

    overlayView.webContents.emit(
      "will-navigate",
      { preventDefault: vi.fn() },
      "https://overlay.linger.invalid/action/copy-link",
    );

    expect(focus).toHaveBeenCalled();
    expect(page.send).toHaveBeenCalledWith(
      IPC.artifactPreviewAction,
      "art-focus",
      "copy-link",
    );
    expect(focus.mock.invocationCallOrder[0]!).toBeLessThan(
      page.send.mock.invocationCallOrder[0]!,
    );
  });

  it("writes rich and plain clipboard payloads via main-frame-gated Electron 44 clipboard IPC", async () => {
    state.clipboardWrite.mockClear();
    state.clipboardWriteText.mockClear();
    const { call, page, mainFrame, warn } = setup();
    const handler = state.handlers.get(IPC.artifactPreviewWriteClipboard)!;

    // Non-main frames, foreign origins, and non-page senders (such as isolated
    // preview WebContents) are strictly rejected.
    expect(() =>
      handler({ sender: page, senderFrame: {} }, { text: "https://ok.test" }),
    ).toThrow("Not allowed");
    expect(() =>
      handler(
        { sender: new state.MockContents(), senderFrame: mainFrame },
        { text: "https://ok.test" },
      ),
    ).toThrow("Not allowed");
    page.url = "https://evil.example/";
    expect(() =>
      handler(
        { sender: page, senderFrame: mainFrame },
        { text: "https://ok.test" },
      ),
    ).toThrow("Not allowed");
    page.url = `${serverUrl}/rooms/room-1`;

    // Invalid payloads return false without calling native clipboard.
    for (const bad of [
      null,
      {},
      { text: "" },
      { text: "a\0b" },
      { text: "x".repeat(65 * 1024) },
      { text: "https://ok.test", html: "" },
      { text: "https://ok.test", html: 123 },
      { text: "https://ok.test", html: "a\0b" },
    ]) {
      await expect(call(IPC.artifactPreviewWriteClipboard, bad)).resolves.toBe(
        false,
      );
    }
    expect(state.clipboardWrite).not.toHaveBeenCalled();
    expect(state.clipboardWriteText).not.toHaveBeenCalled();

    // Valid rich HTML + plain text uses Electron 44 clipboard.write([ClipboardItem]).
    const linkUrl = `${serverUrl}/t/tenant_1/documents/doc_1`;
    const linkHtml = `<a href="${linkUrl}" data-linger-document-id="doc_1">Spec</a>`;
    await expect(
      call(IPC.artifactPreviewWriteClipboard, {
        text: linkUrl,
        html: linkHtml,
      }),
    ).resolves.toBe(true);
    expect(state.clipboardWrite).toHaveBeenCalledTimes(1);
    const items = state.clipboardWrite.mock.calls[0]![0] as Array<{
      items: Record<string, unknown>;
    }>;
    expect(items).toHaveLength(1);
    expect(items[0]!.items).toEqual({
      "text/plain": linkUrl,
      "text/html": linkHtml,
    });

    // If rich clipboard.write throws, falls back to clipboard.writeText.
    state.clipboardWrite.mockRejectedValueOnce(new Error("rich failed"));
    await expect(
      call(IPC.artifactPreviewWriteClipboard, {
        text: linkUrl,
        html: linkHtml,
      }),
    ).resolves.toBe(true);
    expect(state.clipboardWriteText).toHaveBeenCalledWith(linkUrl);

    // Plain-text-only payload calls clipboard.writeText directly.
    state.clipboardWriteText.mockClear();
    await expect(
      call(IPC.artifactPreviewWriteClipboard, { text: linkUrl }),
    ).resolves.toBe(true);
    expect(state.clipboardWriteText).toHaveBeenCalledExactlyOnceWith(linkUrl);

    // Underlying failure logs warning and returns false without throwing.
    state.clipboardWriteText.mockRejectedValueOnce(new Error("pasteboard err"));
    await expect(
      call(IPC.artifactPreviewWriteClipboard, { text: linkUrl }),
    ).resolves.toBe(false);
    expect(warn).toHaveBeenCalledWith(
      "artifact_preview.clipboard_write_failed",
      expect.objectContaining({ error: expect.stringContaining("pasteboard") }),
    );
  });
});
