import {
  WebContentsView,
  ipcMain,
  type IpcMainInvokeEvent,
  type WebContents,
} from "electron";

import {
  IPC,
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
  sameDocumentUrl,
  sanitizeArtifactDisplayName,
} from "./artifact-preview-policy.js";
import { ArtifactPreviewSessionController } from "./artifact-preview-session.js";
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
  readonly #overlay: ArtifactPreviewOverlay;
  readonly #sessions: ArtifactPreviewSessionController;
  #isSuspended = false;

  constructor(host: ArtifactPreviewViewsHost) {
    this.#host = host;
    this.#overlay = new ArtifactPreviewOverlay({
      window: () => this.#host.window(),
      onAction: (id, actionId) => this.#emitAction(id, actionId),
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
        this.#sessions.teardownViewAndSession(existing);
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

    try {
      await this.#sessions.refreshInternalPorts();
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
    this.#sessions.teardownViewAndSession(preview);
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

  #emitAction(id: string, actionId: string): void {
    const page = this.#host.content()?.webContents;
    if (!page || page.isDestroyed()) return;
    page.send(IPC.artifactPreviewAction, id, actionId);
  }
}
