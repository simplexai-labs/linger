import {
  ClipboardItem as ElectronClipboardItem,
  WebContentsView,
  clipboard,
  ipcMain,
  type IpcMainInvokeEvent,
  type WebContents,
} from "electron";

import {
  IPC,
  type ArtifactClipboardWriteRequest,
  type ArtifactPreviewOpenRequest,
  type ArtifactPreviewOpenResult,
  type ArtifactPreviewViewState,
} from "../shared/api.js";
import {
  ArtifactPreviewOverlay,
  parseArtifactPreviewOverlaySpec,
} from "./artifact-preview-overlay.js";
import {
  artifactPreviewSessionRoot,
  artifactPreviewUrl,
  isApprovedArtifactPreviewUrl,
  sameDocumentUrl,
  sanitizeArtifactDisplayName,
} from "./artifact-preview-policy.js";
import { ArtifactPreviewSessionController } from "./artifact-preview-session.js";
import { isLoopbackProxyHost } from "./artifact-preview-upstream.js";
import type {
  ArtifactPreview,
  ArtifactPreviewViewsHost,
} from "./artifact-preview-types.js";
import {
  fitArtifactPreviewFullscreen,
  wireArtifactPreviewView,
} from "./artifact-preview-wiring.js";
import { sameOrigin } from "./navigation.js";
import { windowBounds } from "./preview-views.js";

export type { ArtifactPreviewViewsHost } from "./artifact-preview-types.js";

// Maximum simultaneous native HTML artifact preview views per window.
const MAX_VIEWS = 8;
const MAX_CACHED_REMOTE_SERVERS = 8;
const MAX_CLIPBOARD_TEXT_BYTES = 64 * 1024;
const MAX_CLIPBOARD_HTML_BYTES = 128 * 1024;
const DOCUMENT_VERSION_ID_RE = /^[A-Za-z0-9._-]{1,128}$/;

function parseClipboardWriteRequest(
  value: unknown,
): ArtifactClipboardWriteRequest | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const candidate = value as Record<string, unknown>;
  if (typeof candidate.text !== "string") return undefined;
  const text = candidate.text;
  if (
    text.length === 0 ||
    text.includes("\0") ||
    Buffer.byteLength(text, "utf8") > MAX_CLIPBOARD_TEXT_BYTES
  ) {
    return undefined;
  }
  if (candidate.html === undefined) {
    return { text };
  }
  if (typeof candidate.html !== "string") return undefined;
  const html = candidate.html;
  if (
    html.length === 0 ||
    html.includes("\0") ||
    Buffer.byteLength(html, "utf8") > MAX_CLIPBOARD_HTML_BYTES
  ) {
    return undefined;
  }
  return { text, html };
}

async function writeNativeClipboard(
  request: ArtifactClipboardWriteRequest,
): Promise<void> {
  if (
    request.html &&
    typeof ElectronClipboardItem === "function" &&
    typeof clipboard?.write === "function"
  ) {
    try {
      await clipboard.write([
        new ElectronClipboardItem({
          "text/plain": request.text,
          "text/html": request.html,
        }),
      ]);
      return;
    } catch {
      // Fall back to plain-text clipboard write if rich HTML fails on host.
    }
  }
  await clipboard.writeText(request.text);
}

function previewId(value: unknown): string | undefined {
  return typeof value === "string" && value.length > 0 && value.length <= 128
    ? value
    : undefined;
}

function parseDocumentVersionId(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined;
  const trimmed = value.trim();
  if (
    !trimmed ||
    trimmed === "." ||
    trimmed === ".." ||
    !DOCUMENT_VERSION_ID_RE.test(trimmed)
  ) {
    return undefined;
  }
  return trimmed;
}

function safeHttpOrigin(rawUrl: string | undefined): string | undefined {
  if (!rawUrl) return undefined;
  try {
    const parsed = new URL(rawUrl);
    if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
      return undefined;
    }
    return parsed.origin;
  } catch {
    return undefined;
  }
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
  const documentVersionId = parseDocumentVersionId(candidate.documentVersionId);
  return {
    id,
    url,
    filename,
    ...(documentVersionId ? { documentVersionId } : {}),
  };
}

/**
 * Isolated Electron `WebContentsView` coordinator for HTML document artifacts.
 *
 * Manages preload IPC registration, preview view placement/visibility,
 * close-to-tray suspension/resumption, and hover action overlay sync, while
 * delegating session isolation, SSRF/DNS policy, permission prompts, and
 * teardown to `ArtifactPreviewSessionController` and WebContents events to
 * `wireArtifactPreviewView`.
 */
export class ArtifactPreviewViews {
  readonly #host: ArtifactPreviewViewsHost;
  readonly #previews = new Map<string, ArtifactPreview>();
  readonly #suspended = new Map<string, string>();
  readonly #remoteApprovedOrigins = new Map<string, Set<string>>();
  readonly #openTokens = new Map<string, number>();
  readonly #overlay: ArtifactPreviewOverlay;
  readonly #sessions: ArtifactPreviewSessionController;
  #globalEpoch = 0;
  #isSuspended = false;

  constructor(host: ArtifactPreviewViewsHost) {
    this.#host = host;
    this.#overlay = new ArtifactPreviewOverlay({
      window: () => this.#host.window(),
      onAction: (id, actionId) => this.#emitAction(id, actionId),
      restoreFocus: () => this.#focusMainPage(),
    });
    this.#sessions = new ArtifactPreviewSessionController(
      host,
      (preview) => this.#previews.get(preview.id) === preview,
    );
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
    handle(IPC.artifactPreviewWriteClipboard, (request) =>
      this.#writeClipboard(request),
    );
    return () => {
      for (const channel of [
        IPC.artifactPreviewOpen,
        IPC.artifactPreviewPlace,
        IPC.artifactPreviewHide,
        IPC.artifactPreviewReload,
        IPC.artifactPreviewClose,
        IPC.artifactPreviewSetOverlay,
        IPC.artifactPreviewWriteClipboard,
      ]) {
        ipcMain.removeHandler(channel);
      }
      this.closeAll();
      this.#overlay.dispose();
      this.#sessions.dispose();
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
    this.#host.dismissDisplayMediaPicker?.();
    const entries = [...this.#previews.entries()];
    for (const [id, preview] of entries) {
      this.#previews.delete(id);
      this.#suspended.set(id, preview.url);
      this.#overlay.hideFor(id);
      this.#sessions.teardownViewAndSession(preview);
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
    this.#globalEpoch += 1;
    this.#openTokens.clear();
    this.#suspended.clear();
    this.#remoteApprovedOrigins.clear();
    this.#host.dismissDisplayMediaPicker?.();
    for (const id of [...this.#previews.keys()]) this.#close(id);
  }

  #bumpOpenToken(id: string): {
    readonly epoch: number;
    readonly token: number;
  } {
    const token = (this.#openTokens.get(id) ?? 0) + 1;
    this.#openTokens.set(id, token);
    return { epoch: this.#globalEpoch, token };
  }

  #isStaleOpen(
    id: string,
    guard: { readonly epoch: number; readonly token: number },
  ): boolean {
    return (
      this.#globalEpoch !== guard.epoch ||
      this.#openTokens.get(id) !== guard.token
    );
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
    const openGuard = this.#bumpOpenToken(request.id);
    let alreadyAuthorized = false;

    // While the window is hidden/suspended in the tray, validate the preview
    // origin before recording a deferred reopen so unapproved origins never
    // enter `#suspended`.
    if (this.#isSuspended) {
      const auth = await this.#authorizeOpen(
        request,
        origin,
        () => !this.#isStaleOpen(request.id, openGuard),
      );
      if (auth.outcome === "stale") {
        return { status: "opened" };
      }
      if (auth.outcome !== "approved") {
        return { status: "failed", message: auth.message };
      }
      if (this.#isSuspended) {
        const current = this.#previews.get(request.id);
        if (current) {
          this.#overlay.hideFor(request.id);
          this.#previews.delete(request.id);
          this.#sessions.teardownViewAndSession(current);
        }
        this.#suspended.set(request.id, request.url);
        this.#report(request.id, { status: "suspended", url: request.url });
        return { status: "opened" };
      }
      // Window resumed while origin authorization was in flight: fall through
      // with a fresh `#previews` read and reuse the verified authorization.
      alreadyAuthorized = true;
    }
    this.#suspended.delete(request.id);
    const existing = this.#previews.get(request.id);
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
    // asynchronous origin discovery so concurrent `#place()` calls retain
    // their bounds and `#close()`/`closeAll()` calls cancel cleanly.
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
        hideSeq: 0,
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
      this.#host.dismissDisplayMediaPicker?.(preview.id);
      if (switchingSession) {
        // Hide the shared overlay before tearing down the old preview so a
        // subsequent port/origin/session failure never leaves a stale overlay
        // visible over the page.
        this.#overlay.hideFor(preview.id);
        this.#sessions.teardownViewAndSession(preview);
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

    if (!alreadyAuthorized) {
      const auth = await this.#authorizeOpen(
        request,
        origin,
        () =>
          !this.#isStaleOpen(request.id, openGuard) &&
          this.#previews.get(request.id) === preview &&
          preview.loadSeq === expectedSeq,
      );
      if (auth.outcome === "stale") {
        return { status: "opened" };
      }
      if (auth.outcome === "discovery_error") {
        if (
          this.#previews.get(request.id) === preview &&
          preview.loadSeq === expectedSeq &&
          !preview.view
        ) {
          this.#overlay.hideFor(request.id);
          this.#previews.delete(request.id);
        }
        return { status: "failed", message: auth.message };
      }
      if (auth.outcome === "unapproved") {
        this.#overlay.hideFor(request.id);
        this.#previews.delete(request.id);
        this.#sessions.teardownViewAndSession(preview);
        return { status: "failed", message: auth.message };
      }
    }

    if (!preview.view) {
      const window = this.#host.window();
      if (!window || window.isDestroyed()) {
        this.#overlay.hideFor(request.id);
        this.#previews.delete(request.id);
        return { status: "failed", message: "No window" };
      }
      let preparedSession: Awaited<
        ReturnType<ArtifactPreviewSessionController["createIsolatedSession"]>
      >;
      try {
        preparedSession = await this.#sessions.createIsolatedSession(preview);
      } catch (error) {
        if (
          this.#previews.get(request.id) === preview &&
          preview.loadSeq === expectedSeq &&
          !preview.view
        ) {
          this.#overlay.hideFor(request.id);
          this.#previews.delete(request.id);
        }
        return {
          status: "failed",
          message:
            error instanceof Error
              ? error.message
              : "Artifact preview session unavailable",
        };
      }
      if (
        this.#previews.get(request.id) !== preview ||
        preview.loadSeq !== expectedSeq
      ) {
        preparedSession.detach();
        return { status: "opened" };
      }
      const activeWindow = this.#host.window();
      if (!activeWindow || activeWindow.isDestroyed()) {
        preparedSession.detach();
        this.#overlay.hideFor(request.id);
        this.#previews.delete(request.id);
        this.#sessions.teardownViewAndSession(preview);
        return { status: "failed", message: "No window" };
      }
      preparedSession.attach();
      const view = new WebContentsView({
        webPreferences: {
          session: preparedSession.session,
          sandbox: true,
          contextIsolation: true,
          nodeIntegration: false,
          webSecurity: true,
          safeDialogs: true,
        },
      });
      view.setBackgroundColor("#ffffff");
      view.setVisible(false);
      activeWindow.contentView.addChildView(view);
      preview.view = view;
      wireArtifactPreviewView(
        {
          host: this.#host,
          overlay: this.#overlay,
          sessions: this.#sessions,
          report: (id, state) => this.#report(id, state),
        },
        preview,
      );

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
      fitArtifactPreviewFullscreen(this.#host, preview);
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
    preview.hideSeq = (preview.hideSeq ?? 0) + 1;
    this.#overlay.hideFor(id);
    this.#host.dismissDisplayMediaPicker?.(id);
    if (!preview.view || preview.fullscreen) return;
    preview.view.setVisible(false);
  }

  #reload(id: string): void {
    const preview = this.#previews.get(id);
    if (!preview?.view || preview.view.webContents.isDestroyed()) return;
    this.#host.dismissDisplayMediaPicker?.(id);
    preview.loadSeq += 1;
    preview.failed = false;
    this.#report(preview.id, { status: "loading", url: preview.url });
    this.#load(preview.view.webContents, preview.url);
  }

  #close(id: string): void {
    this.#bumpOpenToken(id);
    this.#suspended.delete(id);
    this.#overlay.removePreview(id);
    this.#host.dismissDisplayMediaPicker?.(id);
    const preview = this.#previews.get(id);
    if (!preview) return;
    this.#previews.delete(id);
    this.#sessions.teardownViewAndSession(preview);
  }

  async #authorizeOpen(
    request: ArtifactPreviewOpenRequest,
    origin: string,
    isStillCurrent: () => boolean,
  ): Promise<
    | { readonly outcome: "approved" }
    | { readonly outcome: "stale" }
    | { readonly outcome: "discovery_error"; readonly message: string }
    | { readonly outcome: "unapproved"; readonly message: string }
  > {
    let approvedOrigins: ReadonlySet<string> | undefined;
    try {
      approvedOrigins = await this.#resolveApprovedPreviewOrigins();
    } catch (error) {
      return {
        outcome: "discovery_error",
        message:
          error instanceof Error
            ? error.message
            : "Approved preview origin policy unavailable",
      };
    }
    if (!isStillCurrent()) {
      return { outcome: "stale" };
    }

    const approved = await this.#authorizePreviewUrl(
      request.url,
      request.documentVersionId,
      approvedOrigins,
    );
    if (!isStillCurrent()) {
      return { outcome: "stale" };
    }

    if (!approved) {
      this.#host.warn("artifact_preview.unapproved_origin", { origin });
      return {
        outcome: "unapproved",
        message: "Unapproved artifact preview origin",
      };
    }
    return { outcome: "approved" };
  }

  async #resolveApprovedPreviewOrigins(): Promise<
    ReadonlySet<string> | undefined
  > {
    if (!this.#host.approvedPreviewOrigins) {
      return undefined;
    }
    return this.#host.approvedPreviewOrigins();
  }

  async #authorizePreviewUrl(
    url: string,
    documentVersionId: string | undefined,
    approvedOrigins: ReadonlySet<string> | undefined,
  ): Promise<boolean> {
    const serverUrl = this.#host.serverUrl();
    const serverOrigin = safeHttpOrigin(serverUrl);
    const combined = new Set<string>(approvedOrigins ?? []);
    if (serverOrigin) {
      for (const cached of this.#remoteApprovedOrigins.get(serverOrigin) ??
        []) {
        combined.add(cached);
      }
    }
    if (
      isApprovedArtifactPreviewUrl(url, {
        serverUrl,
        approvedPreviewOrigins: combined,
      })
    ) {
      return true;
    }

    if (
      !serverUrl ||
      !serverOrigin ||
      !documentVersionId ||
      !this.#host.resolveRemotePreviewOrigin
    ) {
      return false;
    }

    let discovered: string | undefined;
    try {
      discovered = await this.#host.resolveRemotePreviewOrigin({
        serverUrl,
        documentVersionId,
      });
    } catch (error) {
      this.#host.warn("artifact_preview.remote_origin_discovery_failed", {
        error: String(error),
      });
      return false;
    }

    const discoveredOrigin = safeHttpOrigin(discovered);
    if (!discoveredOrigin) return false;
    // Reject protocol downgrade when the trusted server uses HTTPS.
    if (
      serverOrigin.startsWith("https://") &&
      !discoveredOrigin.startsWith("https://")
    ) {
      return false;
    }
    // Never allow a remote (non-loopback) server to whitelist a client loopback
    // origin into PAC DIRECT / allowedPreviewOrigins.
    if (
      !isLoopbackProxyHost(new URL(serverOrigin).hostname) &&
      isLoopbackProxyHost(new URL(discoveredOrigin).hostname)
    ) {
      return false;
    }

    let serverSet = this.#remoteApprovedOrigins.get(serverOrigin);
    if (!serverSet) {
      if (this.#remoteApprovedOrigins.size >= MAX_CACHED_REMOTE_SERVERS) {
        const oldestKey = this.#remoteApprovedOrigins.keys().next().value;
        if (oldestKey !== undefined) {
          this.#remoteApprovedOrigins.delete(oldestKey);
        }
      }
      serverSet = new Set<string>();
      this.#remoteApprovedOrigins.set(serverOrigin, serverSet);
    }
    serverSet.add(discoveredOrigin);
    combined.add(discoveredOrigin);

    return Boolean(
      isApprovedArtifactPreviewUrl(url, {
        serverUrl,
        approvedPreviewOrigins: combined,
      }),
    );
  }

  #load(contents: WebContents, url: string): void {
    contents.loadURL(url).catch(() => {
      // did-fail-load reports non-aborted navigation errors to the renderer.
    });
  }

  #report(id: string, state: ArtifactPreviewViewState): void {
    const page = this.#host.content()?.webContents;
    if (!page || page.isDestroyed()) return;
    page.send(IPC.artifactPreviewState, id, state);
  }

  #focusMainPage(): void {
    const page = this.#host.content()?.webContents;
    if (page && !page.isDestroyed() && typeof page.focus === "function") {
      page.focus();
    }
  }

  async #writeClipboard(value: unknown): Promise<boolean> {
    const request = parseClipboardWriteRequest(value);
    if (!request) return false;
    try {
      if (this.#host.writeClipboard) {
        await this.#host.writeClipboard(request);
      } else {
        await writeNativeClipboard(request);
      }
      return true;
    } catch (error) {
      this.#host.warn("artifact_preview.clipboard_write_failed", {
        error: String(error),
      });
      return false;
    }
  }

  #emitAction(id: string, actionId: string): void {
    const page = this.#host.content()?.webContents;
    if (!page || page.isDestroyed()) return;
    // Return focus from the overlay WebContentsView before dispatching the IPC
    // action so clipboard writes (Copy link) and dialogs (Rename/Delete) run
    // against a focused main document.
    if (typeof page.focus === "function") {
      page.focus();
    }
    page.send(IPC.artifactPreviewAction, id, actionId);
  }
}
