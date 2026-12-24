import { randomBytes } from "node:crypto";
import path from "node:path";

import {
  WebContentsView,
  ipcMain,
  session,
  type BaseWindow,
  type DesktopCapturerSource,
  type DownloadItem,
  type Event,
  type IpcMainInvokeEvent,
  type Session,
  type WebContents,
} from "electron";

import {
  IPC,
  type ArtifactPreviewOpenRequest,
  type ArtifactPreviewOpenResult,
  type ArtifactPreviewViewState,
} from "../shared/api.js";
import { sanitizeFolderSegment } from "./artifact-fs.js";
import {
  ArtifactPreviewOverlay,
  parseArtifactPreviewOverlaySpec,
} from "./artifact-preview-overlay.js";
import {
  artifactPreviewPartition,
  artifactPreviewSessionRoot,
  artifactPreviewUrl,
  classifyArtifactPermission,
  isBlockedArtifactRequest,
  isWithinPreviewSession,
  sameDocumentUrl,
  sanitizeArtifactDisplayName,
  type ArtifactPermissionScope,
} from "./artifact-preview-policy.js";
import { sameOrigin } from "./navigation.js";
import { windowBounds } from "./preview-views.js";

// Maximum simultaneous native HTML artifact preview views per window.
const MAX_VIEWS = 8;

function previewId(value: unknown): string | undefined {
  return typeof value === "string" && value.length > 0 && value.length <= 128
    ? value
    : undefined;
}

function parseOpenRequest(
  value: unknown,
): ArtifactPreviewOpenRequest | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const candidate = value as Record<string, unknown>;
  const id = previewId(candidate.id);
  const url = artifactPreviewUrl(candidate.url);
  if (!id || !url) return undefined;
  const filename = sanitizeArtifactDisplayName(candidate.filename, url);
  return { id, url, filename };
}

export interface ArtifactPreviewViewsHost {
  window(): BaseWindow | undefined;
  content(): WebContentsView | undefined;
  serverUrl(): string | undefined;
  downloadsDir(): string;
  internalServicePorts(): Promise<ReadonlySet<number>>;
  openExternal(url: string): Promise<void>;
  confirmPermission(request: {
    readonly filename: string;
    readonly scopes: readonly ArtifactPermissionScope[];
  }): Promise<boolean>;
  ensureSystemMediaAccess?(kind: "camera" | "microphone"): Promise<boolean>;
  pickDisplayMediaSource?(request: {
    readonly filename: string;
  }): Promise<DesktopCapturerSource | undefined>;
  warn(event: string, fields: Record<string, unknown>): void;
}

interface ArtifactPreview {
  readonly id: string;
  view?: WebContentsView;
  viewSession?: Session;
  onWillDownload?: (
    event: Event,
    item: DownloadItem,
    webContents: WebContents,
  ) => void;
  url: string;
  currentDocumentUrl: string;
  origin: string;
  sessionRoot: string;
  filename: string;
  loadSeq: number;
  failed: boolean;
  fullscreen: boolean;
  placedVisible: boolean;
  lastBounds?: Electron.Rectangle;
  readonly grantedScopes: Set<ArtifactPermissionScope>;
  readonly pendingPrompts: Map<string, Promise<boolean>>;
  readonly cleanupWindowListeners: (() => void)[];
}

/**
 * Isolated Electron WebContentsView host for HTML document artifacts.
 *
 * Each preview instance gets its own ephemeral in-memory Electron session
 * partition (`linger-artifact-<nonce>`) so separate documents on the same
 * preview origin cannot read each other's localStorage/IndexedDB and stay
 * physically separated from Linger's `defaultSession` and
 * `persist:linger-preview`. Blocks SSRF requests toward Linger's main origin
 * and internal local ports, binds hardware/privacy permissions strictly to the
 * requesting main frame and document URL, routes `<a download>` / Blob exports
 * through Electron's download handler, requires an explicit user source picker
 * for display capture, and reports HTTP >= 400 / network / crash failures so
 * the renderer never shows a silent blank frame.
 */
export class ArtifactPreviewViews {
  readonly #host: ArtifactPreviewViewsHost;
  readonly #previews = new Map<string, ArtifactPreview>();
  readonly #suspended = new Map<string, string>();
  readonly #overlay: ArtifactPreviewOverlay;
  #isSuspended = false;
  #blockedLoopbackPorts: ReadonlySet<number> = new Set();
  #portsInitialized = false;
  #partitionSeq = 0;

  constructor(host: ArtifactPreviewViewsHost) {
    this.#host = host;
    this.#overlay = new ArtifactPreviewOverlay({
      window: () => this.#host.window(),
      onAction: (previewId, actionId) => this.#emitAction(previewId, actionId),
    });
  }

  /** Registers the preload IPC handlers and returns their teardown callback. */
  register(): () => void {
    const handle = (
      channel: string,
      run: (...args: unknown[]) => unknown,
    ): void => {
      ipcMain.handle(channel, (event, ...args: unknown[]) => {
        if (!this.#fromPage(event)) throw new Error("Not allowed");
        return run(...args);
      });
    };
    handle(IPC.artifactPreviewOpen, (request) => this.#open(request));
    handle(IPC.artifactPreviewPlace, (id, bounds) => {
      const valid = previewId(id);
      if (!valid) throw new Error("Invalid preview ID");
      return this.#place(valid, bounds);
    });
    handle(IPC.artifactPreviewHide, (id) => {
      const valid = previewId(id);
      if (!valid) throw new Error("Invalid preview ID");
      return this.#hide(valid);
    });
    handle(IPC.artifactPreviewReload, (id) => {
      const valid = previewId(id);
      if (!valid) throw new Error("Invalid preview ID");
      return this.#reload(valid);
    });
    handle(IPC.artifactPreviewClose, (id) => {
      const valid = previewId(id);
      if (!valid) throw new Error("Invalid preview ID");
      return this.#close(valid);
    });
    handle(IPC.artifactPreviewSetOverlay, (id, spec) => {
      const valid = previewId(id);
      if (!valid) throw new Error("Invalid preview ID");
      return this.#setOverlay(valid, spec);
    });
    return () => {
      for (const channel of [
        IPC.artifactPreviewOpen,
        IPC.artifactPreviewPlace,
        IPC.artifactPreviewHide,
        IPC.artifactPreviewReload,
        IPC.artifactPreviewClose,
        IPC.artifactPreviewSetOverlay,
      ]) {
        ipcMain.removeHandler(channel);
      }
      this.closeAll();
      this.#overlay.dispose();
    };
  }

  /**
   * Tears down every open artifact preview view and clears its isolated session
   * when the main window hides (for example, close-to-tray), immediately
   * stopping any active camera/microphone/display capture tracks. Records each
   * preview ID so `resumeSuspended()` can notify mounted renderer surfaces to
   * reopen a fresh view when the window becomes visible again.
   */
  suspendAll(): void {
    this.#isSuspended = true;
    const entries = [...this.#previews.entries()];
    for (const [id, preview] of entries) {
      this.#previews.delete(id);
      this.#suspended.set(id, preview.url);
      this.#overlay.hideFor(id);
      this.#teardownViewAndSession(preview);
      this.#report(id, { status: "suspended", url: preview.url });
    }
  }

  /**
   * Notifies renderer surfaces whose artifact preview views were torn down or
   * deferred by `suspendAll()` to reopen cleanly after the main window becomes
   * visible.
   */
  resumeSuspended(): void {
    this.#isSuspended = false;
    if (this.#suspended.size === 0) return;
    const entries = [...this.#suspended.entries()];
    this.#suspended.clear();
    for (const [id, url] of entries) {
      this.#report(id, { status: "resumed", url });
    }
  }

  /**
   * Closes all active artifact views (e.g. main-page navigation, reload, or
   * quit) without clearing window-visibility suspension state.
   */
  closeAll(): void {
    this.#suspended.clear();
    for (const id of [...this.#previews.keys()]) this.#close(id);
  }

  #fromPage(event: IpcMainInvokeEvent): boolean {
    const contents = this.#host.content()?.webContents;
    const server = this.#host.serverUrl();
    return Boolean(
      contents &&
      server &&
      !contents.isDestroyed() &&
      event.sender === contents &&
      event.senderFrame === contents.mainFrame &&
      sameOrigin(contents.getURL(), server),
    );
  }

  #networkPolicy(preview: ArtifactPreview): {
    readonly serverUrl: string | undefined;
    readonly allowedPreviewOrigins: ReadonlySet<string>;
    readonly blockedLoopbackPorts: ReadonlySet<number>;
  } {
    return {
      serverUrl: this.#host.serverUrl(),
      allowedPreviewOrigins: new Set([preview.origin]),
      blockedLoopbackPorts: this.#blockedLoopbackPorts,
    };
  }

  #createIsolatedSession(preview: ArtifactPreview): Session {
    this.#partitionSeq += 1;
    const partition = artifactPreviewPartition(
      `${this.#partitionSeq}-${randomBytes(6).toString("hex")}`,
    );
    const target = session.fromPartition(partition);

    target.webRequest.onBeforeRequest((details, callback) => {
      if (isBlockedArtifactRequest(details.url, this.#networkPolicy(preview))) {
        let blockedOrigin: string;
        try {
          blockedOrigin = new URL(details.url).origin;
        } catch {
          blockedOrigin = "invalid";
        }
        this.#host.warn("artifact_preview.blocked_request", {
          origin: blockedOrigin,
          resourceType: details.resourceType,
        });
        callback({ cancel: true });
        return;
      }
      callback({});
    });

    target.setPermissionRequestHandler(
      (webContents, permission, done, details) => {
        if (
          !preview.view ||
          webContents !== preview.view.webContents ||
          webContents.isDestroyed() ||
          this.#previews.get(preview.id) !== preview
        ) {
          done(false);
          return;
        }
        const mediaTypes =
          "mediaTypes" in details ? (details.mediaTypes ?? []) : undefined;
        const decision = classifyArtifactPermission(permission, {
          ...(mediaTypes ? { mediaTypes } : {}),
          isRequest: true,
        });
        if (decision.kind === "deny") {
          done(false);
          return;
        }
        const isMainFrame =
          "isMainFrame" in details ? details.isMainFrame === true : false;
        const requestingUrl =
          ("requestingUrl" in details &&
          typeof details.requestingUrl === "string" &&
          details.requestingUrl
            ? details.requestingUrl
            : webContents.getURL()) || "";
        const matchesDoc =
          requestingUrl !== "" &&
          sameDocumentUrl(requestingUrl, preview.currentDocumentUrl);
        if (decision.kind === "allow") {
          done(isMainFrame && matchesDoc);
          return;
        }
        if (!isMainFrame || !matchesDoc) {
          done(false);
          return;
        }
        void this.#authorizeScopes(
          preview,
          decision.scopes,
          preview.currentDocumentUrl,
        ).then(done);
      },
    );

    target.setPermissionCheckHandler(
      (webContents, permission, requestingOrigin, details) => {
        if (
          !preview.view ||
          !webContents ||
          webContents !== preview.view.webContents ||
          webContents.isDestroyed() ||
          this.#previews.get(preview.id) !== preview
        ) {
          return false;
        }
        if (details?.isMainFrame !== true) {
          return false;
        }
        if (requestingOrigin && requestingOrigin !== preview.origin) {
          return false;
        }
        if (
          details?.securityOrigin &&
          details.securityOrigin !== preview.origin
        ) {
          return false;
        }
        const requestingUrl =
          typeof details?.requestingUrl === "string"
            ? details.requestingUrl
            : "";
        if (
          !requestingUrl ||
          !sameDocumentUrl(requestingUrl, preview.currentDocumentUrl)
        ) {
          return false;
        }
        const currentUrl = webContents.getURL() || preview.currentDocumentUrl;
        if (!sameDocumentUrl(currentUrl, preview.currentDocumentUrl)) {
          return false;
        }
        const mediaTypes =
          details?.mediaType && details.mediaType !== "unknown"
            ? [details.mediaType]
            : undefined;
        const decision = classifyArtifactPermission(permission, {
          ...(mediaTypes ? { mediaTypes } : {}),
        });
        if (decision.kind === "allow") return true;
        if (decision.kind === "deny") return false;
        return decision.scopes.every((scope) =>
          preview.grantedScopes.has(scope),
        );
      },
    );

    if (typeof target.setDisplayMediaRequestHandler === "function") {
      target.setDisplayMediaRequestHandler((request, callback) => {
        const contents = preview.view?.webContents;
        if (
          !contents ||
          contents.isDestroyed() ||
          this.#previews.get(preview.id) !== preview ||
          !request.frame ||
          request.frame !== contents.mainFrame ||
          (request.securityOrigin &&
            request.securityOrigin !== preview.origin) ||
          !sameDocumentUrl(
            contents.getURL() || preview.currentDocumentUrl,
            preview.currentDocumentUrl,
          )
        ) {
          callback({});
          return;
        }
        const expectedSeq = preview.loadSeq;
        const expectedDocUrl = preview.currentDocumentUrl;
        void this.#authorizeScopes(preview, ["screen"], expectedDocUrl)
          .then(async (granted) => {
            if (
              !granted ||
              !this.#isSameActiveDocument(preview, expectedSeq, expectedDocUrl)
            ) {
              callback({});
              return;
            }
            const source = await this.#pickDisplaySource(preview.filename);
            if (
              !source ||
              !this.#isSameActiveDocument(preview, expectedSeq, expectedDocUrl)
            ) {
              if (!source) {
                preview.grantedScopes.delete("screen");
              }
              callback({});
              return;
            }
            callback({ video: source });
          })
          .catch(() => callback({}));
      });
    }

    const onWillDownload = (
      _event: Event,
      item: DownloadItem,
      webContents: WebContents,
    ): void => {
      if (!preview.view || webContents !== preview.view.webContents) {
        item.cancel();
        return;
      }
      const rawFilename =
        typeof item.getFilename === "function" ? item.getFilename() : "";
      const safeName = sanitizeFolderSegment(rawFilename) || "download";
      const downloadsDir = this.#host.downloadsDir();
      const defaultPath = downloadsDir
        ? path.join(downloadsDir, safeName)
        : safeName;
      item.setSaveDialogOptions({ defaultPath });
    };
    preview.onWillDownload = onWillDownload;
    target.on("will-download", onWillDownload);
    preview.viewSession = target;
    return target;
  }

  #teardownViewAndSession(preview: ArtifactPreview): void {
    preview.grantedScopes.clear();
    preview.pendingPrompts.clear();
    for (const off of preview.cleanupWindowListeners.splice(0)) off();

    const target = preview.viewSession;
    preview.viewSession = undefined;
    if (target) {
      if (preview.onWillDownload && typeof target.off === "function") {
        target.off("will-download", preview.onWillDownload);
      }
      preview.onWillDownload = undefined;
      target.webRequest.onBeforeRequest(null);
      target.setPermissionRequestHandler(null);
      target.setPermissionCheckHandler(null);
      if (typeof target.setDisplayMediaRequestHandler === "function") {
        target.setDisplayMediaRequestHandler(null);
      }
      if (typeof target.clearStorageData === "function") {
        void target.clearStorageData().catch(() => undefined);
      }
    }

    const view = preview.view;
    preview.view = undefined;
    if (view) {
      const window = this.#host.window();
      if (window && !window.isDestroyed()) {
        window.contentView.removeChildView(view);
      }
      if (!view.webContents.isDestroyed()) {
        view.webContents.close();
      }
    }
  }

  #isSameActiveDocument(
    preview: ArtifactPreview,
    expectedSeq: number,
    expectedDocUrl: string,
  ): boolean {
    const contents = preview.view?.webContents;
    if (
      !contents ||
      contents.isDestroyed() ||
      this.#previews.get(preview.id) !== preview ||
      preview.loadSeq !== expectedSeq
    ) {
      return false;
    }
    const activeUrl = contents.getURL() || preview.currentDocumentUrl;
    return (
      sameDocumentUrl(preview.currentDocumentUrl, expectedDocUrl) &&
      sameDocumentUrl(activeUrl, expectedDocUrl)
    );
  }

  async #pickDisplaySource(
    filename: string,
  ): Promise<DesktopCapturerSource | undefined> {
    if (!this.#host.pickDisplayMediaSource) {
      return undefined;
    }
    try {
      return await this.#host.pickDisplayMediaSource({ filename });
    } catch {
      return undefined;
    }
  }

  async #authorizeScopes(
    preview: ArtifactPreview,
    scopes: readonly ArtifactPermissionScope[],
    expectedDocUrl: string,
  ): Promise<boolean> {
    const expectedSeq = preview.loadSeq;
    const missing = scopes.filter((scope) => !preview.grantedScopes.has(scope));
    if (missing.length > 0) {
      const promptKey = `${expectedSeq}:${missing.join(",")}`;
      let pending = preview.pendingPrompts.get(promptKey);
      if (!pending) {
        pending = this.#host
          .confirmPermission({
            filename: preview.filename,
            scopes: missing,
          })
          .catch(() => false)
          .finally(() => {
            preview.pendingPrompts.delete(promptKey);
          });
        preview.pendingPrompts.set(promptKey, pending);
      }
      const approved = await pending;
      if (
        !approved ||
        !this.#isSameActiveDocument(preview, expectedSeq, expectedDocUrl)
      ) {
        return false;
      }
    }

    if (this.#host.ensureSystemMediaAccess) {
      for (const scope of scopes) {
        if (scope !== "camera" && scope !== "microphone") continue;
        const systemOk = await this.#host
          .ensureSystemMediaAccess(scope)
          .catch(() => false);
        if (
          !systemOk ||
          !this.#isSameActiveDocument(preview, expectedSeq, expectedDocUrl)
        ) {
          return false;
        }
      }
    }

    for (const scope of scopes) {
      preview.grantedScopes.add(scope);
    }
    return true;
  }

  async #refreshInternalPorts(): Promise<void> {
    try {
      const ports = await this.#host.internalServicePorts();
      this.#blockedLoopbackPorts = ports;
      this.#portsInitialized = true;
    } catch (error) {
      // Preserve cached restrictions for already-open views, but always reject
      // new opens fail-closed until internal service port discovery succeeds.
      this.#host.warn("artifact_preview.internal_ports_unavailable", {
        error: String(error),
        retainedCachedPolicy: this.#portsInitialized,
      });
      throw new Error("Internal service port policy unavailable", {
        cause: error,
      });
    }
  }

  async #open(value: unknown): Promise<ArtifactPreviewOpenResult> {
    const request = parseOpenRequest(value);
    if (!request) {
      return { status: "failed", message: "Invalid artifact preview request" };
    }
    const sessionRoot = artifactPreviewSessionRoot(request.url);
    if (!sessionRoot) {
      return { status: "failed", message: "Invalid artifact preview URL" };
    }
    const origin = new URL(request.url).origin;

    const existing = this.#previews.get(request.id);
    // While the window is hidden/suspended in the tray, defer late preview
    // opens instead of creating and loading an executable WebContentsView in a
    // hidden window. `resumeSuspended()` will prompt the renderer to reopen it.
    if (this.#isSuspended) {
      if (existing) {
        this.#previews.delete(request.id);
        this.#teardownViewAndSession(existing);
      }
      this.#suspended.set(request.id, request.url);
      this.#report(request.id, { status: "suspended", url: request.url });
      return { status: "opened" };
    }
    this.#suspended.delete(request.id);
    if (!existing) {
      const window = this.#host.window();
      if (!window || window.isDestroyed()) {
        return { status: "failed", message: "No window" };
      }
      if (this.#previews.size >= MAX_VIEWS) {
        return { status: "capacity_exceeded" };
      }
    }

    // Register or update the preview entry synchronously BEFORE awaiting
    // asynchronous port discovery so concurrent `#place()` calls retain their
    // bounds and `#close()`/`closeAll()` calls cancel the pending open cleanly.
    const switchingSession =
      existing !== undefined && existing.sessionRoot !== sessionRoot;
    let preview: ArtifactPreview;
    if (!existing) {
      preview = {
        id: request.id,
        url: request.url,
        currentDocumentUrl: request.url,
        origin,
        sessionRoot,
        filename: request.filename,
        loadSeq: 1,
        failed: false,
        fullscreen: false,
        placedVisible: false,
        grantedScopes: new Set(),
        pendingPrompts: new Map(),
        cleanupWindowListeners: [],
      };
      this.#previews.set(request.id, preview);
    } else {
      preview = existing;
      if (switchingSession) {
        this.#teardownViewAndSession(preview);
      } else if (!sameDocumentUrl(preview.currentDocumentUrl, request.url)) {
        preview.grantedScopes.clear();
        preview.pendingPrompts.clear();
      }
      preview.url = request.url;
      preview.currentDocumentUrl = request.url;
      preview.origin = origin;
      preview.sessionRoot = sessionRoot;
      preview.filename = request.filename;
      preview.loadSeq += 1;
      preview.failed = false;
    }
    const expectedSeq = preview.loadSeq;

    try {
      await this.#refreshInternalPorts();
    } catch (error) {
      if (
        this.#previews.get(request.id) === preview &&
        preview.loadSeq === expectedSeq &&
        !preview.view
      ) {
        this.#previews.delete(request.id);
      }
      return {
        status: "failed",
        message:
          error instanceof Error
            ? error.message
            : "Internal service port policy unavailable",
      };
    }

    // If `#close()`, `closeAll()`, or a newer `#open()` arrived while awaiting
    // port discovery, abort cleanly without creating or loading an orphan view.
    if (
      this.#previews.get(request.id) !== preview ||
      preview.loadSeq !== expectedSeq
    ) {
      return { status: "opened" };
    }

    if (!preview.view) {
      const window = this.#host.window();
      if (!window || window.isDestroyed()) {
        this.#previews.delete(request.id);
        return { status: "failed", message: "No window" };
      }
      const isolatedSession = this.#createIsolatedSession(preview);
      const view = new WebContentsView({
        webPreferences: {
          session: isolatedSession,
          sandbox: true,
          contextIsolation: true,
          nodeIntegration: false,
          webSecurity: true,
          safeDialogs: true,
        },
      });
      view.setBackgroundColor("#ffffff");
      view.setVisible(false);
      window.contentView.addChildView(view);
      preview.view = view;
      this.#wireView(preview);

      // Apply any placement that arrived while port discovery was in flight.
      if (preview.placedVisible && preview.lastBounds) {
        view.setBounds(preview.lastBounds);
        view.setVisible(true);
        this.#overlay.syncPreview(preview.id, preview.lastBounds);
      }
    }

    this.#report(preview.id, { status: "loading", url: preview.url });
    this.#load(preview.view.webContents, preview.url);
    return { status: "opened" };
  }

  #setOverlay(id: string, rawSpec: unknown): void {
    const spec = parseArtifactPreviewOverlaySpec(rawSpec);
    this.#overlay.setSpec(id, spec);
    const preview = this.#previews.get(id);
    if (
      spec &&
      preview &&
      preview.view &&
      preview.placedVisible &&
      preview.lastBounds &&
      !preview.failed &&
      !preview.fullscreen
    ) {
      this.#overlay.syncPreview(id, preview.lastBounds);
    }
  }

  #place(id: string, value: unknown): void {
    const preview = this.#previews.get(id);
    const page = this.#host.content();
    if (!preview || !page) return;
    const bounds = windowBounds(
      value,
      page.getBounds(),
      page.webContents.getZoomFactor(),
    );
    if (!bounds) throw new Error("Invalid bounds");
    preview.lastBounds = bounds;
    preview.placedVisible = true;
    if (!preview.view) return;
    if (preview.failed) {
      preview.view.setVisible(false);
      this.#overlay.hideFor(id);
      return;
    }
    if (preview.fullscreen) {
      this.#overlay.hideFor(id);
      this.#fitFullscreen(preview);
      return;
    }
    preview.view.setBounds(bounds);
    preview.view.setVisible(true);
    this.#overlay.syncPreview(id, bounds);
  }

  #hide(id: string): void {
    const preview = this.#previews.get(id);
    if (!preview) return;
    preview.placedVisible = false;
    this.#overlay.hideFor(id);
    if (!preview.view || preview.fullscreen) return;
    preview.view.setVisible(false);
  }

  #reload(id: string): void {
    const preview = this.#previews.get(id);
    if (!preview?.view || preview.view.webContents.isDestroyed()) return;
    preview.loadSeq += 1;
    preview.failed = false;
    this.#report(preview.id, { status: "loading", url: preview.url });
    this.#load(preview.view.webContents, preview.url);
  }

  #close(id: string): void {
    this.#suspended.delete(id);
    this.#overlay.removePreview(id);
    const preview = this.#previews.get(id);
    if (!preview) return;
    this.#previews.delete(id);
    this.#teardownViewAndSession(preview);
  }

  #load(contents: WebContents, url: string): void {
    contents.loadURL(url).catch(() => {
      // did-fail-load reports non-aborted navigation errors to the renderer.
    });
  }

  #fitFullscreen(preview: ArtifactPreview): void {
    const window = this.#host.window();
    if (!window || window.isDestroyed() || !preview.view) return;
    const content = window.getContentBounds();
    preview.view.setBounds({
      x: 0,
      y: 0,
      width: content.width,
      height: content.height,
    });
    preview.view.setVisible(true);
  }

  #isSafeExternalLink(preview: ArtifactPreview, rawUrl: string): boolean {
    try {
      const parsed = new URL(rawUrl);
      if (
        (parsed.protocol !== "http:" && parsed.protocol !== "https:") ||
        parsed.username ||
        parsed.password
      ) {
        return false;
      }
      return !isBlockedArtifactRequest(rawUrl, this.#networkPolicy(preview));
    } catch {
      return false;
    }
  }

  #resetGrantsForDocument(preview: ArtifactPreview, nextUrl: string): void {
    if (sameDocumentUrl(preview.currentDocumentUrl, nextUrl)) return;
    preview.currentDocumentUrl = nextUrl;
    preview.filename = sanitizeArtifactDisplayName(undefined, nextUrl);
    preview.loadSeq += 1;
    preview.grantedScopes.clear();
    preview.pendingPrompts.clear();
  }

  #wireView(preview: ArtifactPreview): void {
    const view = preview.view!;
    const contents = view.webContents;

    contents.on("will-attach-webview", (event) => event.preventDefault());

    contents.on("will-navigate", (event) => {
      if (isWithinPreviewSession(event.url, preview.sessionRoot)) {
        this.#resetGrantsForDocument(preview, event.url);
        return;
      }
      event.preventDefault();
      if (this.#isSafeExternalLink(preview, event.url)) {
        void this.#host.openExternal(event.url).catch((error: unknown) => {
          this.#host.warn("artifact_preview.open_external_failed", {
            error: String(error),
          });
        });
      }
    });

    contents.on("will-redirect", (event) => {
      if (isWithinPreviewSession(event.url, preview.sessionRoot)) {
        this.#resetGrantsForDocument(preview, event.url);
        return;
      }
      event.preventDefault();
    });

    contents.setWindowOpenHandler((details) => {
      if (this.#isSafeExternalLink(preview, details.url)) {
        void this.#host.openExternal(details.url).catch((error: unknown) => {
          this.#host.warn("artifact_preview.open_external_failed", {
            error: String(error),
          });
        });
      }
      return { action: "deny" };
    });

    contents.on("did-navigate", (_event, navUrl, httpResponseCode) => {
      if (navUrl && !isWithinPreviewSession(navUrl, preview.sessionRoot)) {
        return;
      }
      if (navUrl) {
        this.#resetGrantsForDocument(preview, navUrl);
      }
      if (typeof httpResponseCode === "number" && httpResponseCode >= 400) {
        preview.failed = true;
        view.setVisible(false);
        this.#overlay.hideFor(preview.id);
        this.#report(preview.id, {
          status: "failed",
          url: navUrl || preview.url,
          reason: "http_error",
          httpStatus: httpResponseCode,
        });
      }
    });

    contents.on(
      "did-fail-load",
      (_event, errorCode, errorDescription, validatedURL, isMainFrame) => {
        // Ignore subframe errors and benign ERR_ABORTED (-3) cancellations.
        if (!isMainFrame || errorCode === -3) return;
        if (
          validatedURL &&
          !isWithinPreviewSession(validatedURL, preview.sessionRoot)
        ) {
          return;
        }
        preview.failed = true;
        view.setVisible(false);
        this.#overlay.hideFor(preview.id);
        this.#report(preview.id, {
          status: "failed",
          url: validatedURL || preview.url,
          reason: "load_error",
          errorCode,
          errorDescription,
        });
      },
    );

    contents.on("did-finish-load", () => {
      if (preview.failed) return;
      const loadedUrl = contents.getURL();
      if (
        loadedUrl &&
        !isWithinPreviewSession(loadedUrl, preview.sessionRoot)
      ) {
        return;
      }
      if (preview.fullscreen) {
        this.#fitFullscreen(preview);
      } else if (preview.placedVisible && preview.lastBounds) {
        view.setBounds(preview.lastBounds);
        view.setVisible(true);
        this.#overlay.syncPreview(preview.id, preview.lastBounds);
      }
      this.#report(preview.id, {
        status: "ready",
        url: loadedUrl || preview.url,
      });
    });

    contents.on("render-process-gone", (_event, details) => {
      if (details.reason === "clean-exit") return;
      this.#host.warn("artifact_preview.render_process_gone", {
        reason: details.reason,
      });
      preview.failed = true;
      view.setVisible(false);
      this.#overlay.hideFor(preview.id);
      this.#report(preview.id, {
        status: "failed",
        url: preview.url,
        reason: "crashed",
      });
    });

    const onWindowResize = (): void => {
      if (preview.fullscreen) this.#fitFullscreen(preview);
    };
    contents.on("enter-html-full-screen", () => {
      preview.fullscreen = true;
      this.#overlay.hideFor(preview.id);
      this.#fitFullscreen(preview);
      const window = this.#host.window();
      if (window && !window.isDestroyed() && typeof window.on === "function") {
        window.on("resize", onWindowResize);
        preview.cleanupWindowListeners.push(() => {
          if (!window.isDestroyed() && typeof window.off === "function") {
            window.off("resize", onWindowResize);
          }
        });
      }
    });
    contents.on("leave-html-full-screen", () => {
      preview.fullscreen = false;
      for (const off of preview.cleanupWindowListeners.splice(0)) off();
      if (!preview.failed && preview.placedVisible && preview.lastBounds) {
        view.setBounds(preview.lastBounds);
        view.setVisible(true);
        this.#overlay.syncPreview(preview.id, preview.lastBounds);
      } else {
        view.setVisible(false);
        this.#overlay.hideFor(preview.id);
      }
    });
  }

  #report(id: string, state: ArtifactPreviewViewState): void {
    const page = this.#host.content()?.webContents;
    if (!page || page.isDestroyed()) return;
    page.send(IPC.artifactPreviewState, id, state);
  }

  #emitAction(id: string, actionId: string): void {
    const page = this.#host.content()?.webContents;
    if (!page || page.isDestroyed()) return;
    page.send(IPC.artifactPreviewAction, id, actionId);
  }
}
