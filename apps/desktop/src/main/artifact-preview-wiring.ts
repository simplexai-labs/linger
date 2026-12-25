import type { ArtifactPreviewViewState } from "../shared/api.js";
import type { ArtifactPreviewOverlay } from "./artifact-preview-overlay.js";
import {
  isWithinPreviewSession,
  sameDocumentUrl,
  sanitizeArtifactDisplayName,
} from "./artifact-preview-policy.js";
import type { ArtifactPreviewSessionController } from "./artifact-preview-session.js";
import type {
  ArtifactPreview,
  ArtifactPreviewViewsHost,
} from "./artifact-preview-types.js";

export interface ArtifactPreviewWiringDeps {
  readonly host: ArtifactPreviewViewsHost;
  readonly overlay: ArtifactPreviewOverlay;
  readonly sessions: ArtifactPreviewSessionController;
  readonly report: (id: string, state: ArtifactPreviewViewState) => void;
}

export function fitArtifactPreviewFullscreen(
  host: ArtifactPreviewViewsHost,
  preview: ArtifactPreview,
): void {
  if (preview.failed) return;
  const window = host.window();
  if (
    !window ||
    window.isDestroyed() ||
    !preview.view ||
    preview.view.webContents.isDestroyed()
  ) {
    return;
  }
  const content = window.getContentBounds();
  preview.view.setBounds({
    x: 0,
    y: 0,
    width: content.width,
    height: content.height,
  });
  preview.view.setVisible(true);
}

function resetGrantsForDocument(
  preview: ArtifactPreview,
  nextUrl: string,
): void {
  if (sameDocumentUrl(preview.currentDocumentUrl, nextUrl)) return;
  preview.currentDocumentUrl = nextUrl;
  preview.filename = sanitizeArtifactDisplayName(undefined, nextUrl);
  preview.loadSeq += 1;
  preview.grantedScopes.clear();
  preview.pendingPrompts.clear();
}

function openExternalIfSafe(
  deps: ArtifactPreviewWiringDeps,
  preview: ArtifactPreview,
  rawUrl: string,
): void {
  void deps.sessions
    .isSafeExternalLink(preview, rawUrl)
    .then((safe) => {
      if (!safe) return;
      return deps.host.openExternal(rawUrl).catch((error: unknown) => {
        deps.host.warn("artifact_preview.open_external_failed", {
          error: String(error),
        });
      });
    })
    .catch(() => undefined);
}

/**
 * Attaches navigation, redirect, pop-up, HTTP/load failure, crash, and HTML
 * fullscreen listeners to an isolated HTML artifact preview `WebContentsView`.
 */
export function wireArtifactPreviewView(
  deps: ArtifactPreviewWiringDeps,
  preview: ArtifactPreview,
): void {
  const view = preview.view!;
  const contents = view.webContents;

  const exitFullscreen = (): void => {
    const wasFullscreen = preview.fullscreen;
    preview.fullscreen = false;
    for (const off of preview.cleanupWindowListeners.splice(0)) off();
    if (!wasFullscreen) return;
    if (!preview.failed && preview.placedVisible && preview.lastBounds) {
      view.setBounds(preview.lastBounds);
      view.setVisible(true);
      deps.overlay.syncPreview(preview.id, preview.lastBounds);
    } else {
      view.setVisible(false);
      deps.overlay.hideFor(preview.id);
    }
  };

  contents.on("will-attach-webview", (event) => event.preventDefault());

  contents.on("will-navigate", (event) => {
    if (isWithinPreviewSession(event.url, preview.sessionRoot)) {
      return;
    }
    event.preventDefault();
    openExternalIfSafe(deps, preview, event.url);
  });

  contents.on("will-redirect", (event) => {
    // Subframe redirects (for example inside embedded external iframes) are
    // already constrained by `onBeforeRequest` and `ArtifactPreviewProxy`; only
    // main-frame redirects are restricted to the preview session root.
    if (!event.isMainFrame) return;
    if (isWithinPreviewSession(event.url, preview.sessionRoot)) {
      return;
    }
    event.preventDefault();
  });

  contents.setWindowOpenHandler((details) => {
    openExternalIfSafe(deps, preview, details.url);
    return { action: "deny" };
  });

  contents.on("did-navigate", (_event, navUrl, httpResponseCode) => {
    if (navUrl && !isWithinPreviewSession(navUrl, preview.sessionRoot)) {
      return;
    }
    deps.host.dismissDisplayMediaPicker?.(preview.id);
    if (navUrl) {
      resetGrantsForDocument(preview, navUrl);
    }
    if (typeof httpResponseCode === "number" && httpResponseCode >= 400) {
      preview.failed = true;
      exitFullscreen();
      view.setVisible(false);
      deps.overlay.hideFor(preview.id);
      deps.report(preview.id, {
        status: "failed",
        url: navUrl || preview.url,
        reason: "http_error",
        httpStatus: httpResponseCode,
      });
      return;
    }
    exitFullscreen();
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
      exitFullscreen();
      view.setVisible(false);
      deps.overlay.hideFor(preview.id);
      deps.host.dismissDisplayMediaPicker?.(preview.id);
      deps.report(preview.id, {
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
    if (loadedUrl && !isWithinPreviewSession(loadedUrl, preview.sessionRoot)) {
      return;
    }
    if (preview.fullscreen) {
      fitArtifactPreviewFullscreen(deps.host, preview);
    } else if (preview.placedVisible && preview.lastBounds) {
      view.setBounds(preview.lastBounds);
      view.setVisible(true);
      deps.overlay.syncPreview(preview.id, preview.lastBounds);
    }
    deps.report(preview.id, {
      status: "ready",
      url: loadedUrl || preview.url,
    });
  });

  contents.on("render-process-gone", (_event, details) => {
    if (details.reason === "clean-exit") return;
    deps.host.warn("artifact_preview.render_process_gone", {
      reason: details.reason,
    });
    preview.failed = true;
    exitFullscreen();
    view.setVisible(false);
    deps.overlay.hideFor(preview.id);
    deps.host.dismissDisplayMediaPicker?.(preview.id);
    deps.report(preview.id, {
      status: "failed",
      url: preview.url,
      reason: "crashed",
    });
  });

  const onWindowResize = (): void => {
    if (preview.fullscreen) fitArtifactPreviewFullscreen(deps.host, preview);
  };
  const onWindowLeaveFullScreen = (): void => {
    // BaseWindow + WebContentsView does not automatically exit DOM fullscreen
    // when OS fullscreen is exited via Ctrl+Cmd+F / F11 / menu bar.
    if (
      preview.fullscreen &&
      !contents.isDestroyed() &&
      typeof contents.executeJavaScript === "function"
    ) {
      void contents
        .executeJavaScript(
          "if (document.fullscreenElement) void document.exitFullscreen().catch(() => {});",
        )
        .catch(() => undefined);
    }
    exitFullscreen();
  };
  contents.on("enter-html-full-screen", () => {
    if (preview.failed) return;
    preview.fullscreen = true;
    deps.overlay.hideFor(preview.id);
    for (const off of preview.cleanupWindowListeners.splice(0)) off();
    fitArtifactPreviewFullscreen(deps.host, preview);
    const window = deps.host.window();
    if (window && !window.isDestroyed() && typeof window.on === "function") {
      window.on("resize", onWindowResize);
      window.on("leave-full-screen", onWindowLeaveFullScreen);
      preview.cleanupWindowListeners.push(() => {
        if (!window.isDestroyed() && typeof window.off === "function") {
          window.off("resize", onWindowResize);
          window.off("leave-full-screen", onWindowLeaveFullScreen);
        }
      });
    }
  });
  contents.on("leave-html-full-screen", exitFullscreen);
}
