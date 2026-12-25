import { randomBytes } from "node:crypto";
import path from "node:path";

import {
  session,
  type DesktopCapturerSource,
  type DownloadItem,
  type Event,
  type Session,
  type WebContents,
} from "electron";

import { sanitizeFolderSegment } from "./artifact-fs.js";
import {
  artifactPreviewPartition,
  classifyArtifactPermission,
  classifyArtifactRequest,
  defaultArtifactHostResolver,
  isBlockedArtifactRequestAsync,
  sameDocumentUrl,
  type ArtifactNetworkPolicy,
  type ArtifactPermissionScope,
} from "./artifact-preview-policy.js";
import type {
  ArtifactPreview,
  ArtifactPreviewViewsHost,
} from "./artifact-preview-types.js";

function blockedOriginOf(rawUrl: string): string {
  try {
    return new URL(rawUrl).origin;
  } catch {
    return "invalid";
  }
}

function invokeBeforeRequestCallback(
  callback: (response: { cancel?: boolean }) => void,
  response: { cancel?: boolean },
): void {
  try {
    callback(response);
  } catch {
    // Ignore if Electron already invalidated the request callback on teardown.
  }
}

/**
 * Owns isolated Electron session creation, SSRF/DNS network policy wiring,
 * hardware/privacy permission prompts, display-capture source selection,
 * download sanitization, and full session/view teardown for HTML artifact
 * previews.
 */
export class ArtifactPreviewSessionController {
  readonly #host: ArtifactPreviewViewsHost;
  readonly #isCurrentPreview: (preview: ArtifactPreview) => boolean;
  #blockedLoopbackPorts: ReadonlySet<number> = new Set();
  #portsInitialized = false;
  #partitionSeq = 0;

  constructor(
    host: ArtifactPreviewViewsHost,
    isCurrentPreview: (preview: ArtifactPreview) => boolean,
  ) {
    this.#host = host;
    this.#isCurrentPreview = isCurrentPreview;
  }

  async refreshInternalPorts(): Promise<void> {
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

  networkPolicy(preview: ArtifactPreview): ArtifactNetworkPolicy {
    return {
      serverUrl: this.#host.serverUrl(),
      allowedPreviewOrigins: new Set([preview.origin]),
      blockedLoopbackPorts: this.#blockedLoopbackPorts,
    };
  }

  async isSafeExternalLink(
    preview: ArtifactPreview,
    rawUrl: string,
  ): Promise<boolean> {
    try {
      const parsed = new URL(rawUrl);
      if (
        (parsed.protocol !== "http:" && parsed.protocol !== "https:") ||
        parsed.username ||
        parsed.password
      ) {
        return false;
      }
      const resolver = this.#host.resolveHost ?? defaultArtifactHostResolver;
      const result = await isBlockedArtifactRequestAsync(
        rawUrl,
        this.networkPolicy(preview),
        resolver,
      );
      return !result.blocked;
    } catch {
      return false;
    }
  }

  createIsolatedSession(preview: ArtifactPreview): Session {
    this.#partitionSeq += 1;
    const partition = artifactPreviewPartition(
      `${this.#partitionSeq}-${randomBytes(6).toString("hex")}`,
    );
    const target = session.fromPartition(partition);
    this.#wireNetworkGuard(preview, target);
    this.#wirePermissions(preview, target);
    this.#wireDisplayMedia(preview, target);
    this.#wireDownloads(preview, target);
    preview.viewSession = target;
    return target;
  }

  teardownViewAndSession(preview: ArtifactPreview): void {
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

  #wireNetworkGuard(preview: ArtifactPreview, target: Session): void {
    target.webRequest.onBeforeRequest((details, callback) => {
      const policy = this.networkPolicy(preview);
      const decision = classifyArtifactRequest(details.url, policy);
      if (decision.kind === "allow") {
        invokeBeforeRequestCallback(callback, {});
        return;
      }
      if (decision.kind === "block") {
        this.#host.warn("artifact_preview.blocked_request", {
          origin: blockedOriginOf(details.url),
          resourceType: details.resourceType,
          reason: decision.reason,
        });
        invokeBeforeRequestCallback(callback, { cancel: true });
        return;
      }
      const resolver = this.#host.resolveHost ?? defaultArtifactHostResolver;
      void isBlockedArtifactRequestAsync(details.url, policy, resolver)
        .then((result) => {
          if (preview.viewSession !== target) {
            invokeBeforeRequestCallback(callback, { cancel: true });
            return;
          }
          if (result.blocked) {
            this.#host.warn("artifact_preview.blocked_request", {
              origin: blockedOriginOf(details.url),
              resourceType: details.resourceType,
              reason: result.reason ?? "resolved_non_public_ip",
            });
            invokeBeforeRequestCallback(callback, { cancel: true });
            return;
          }
          invokeBeforeRequestCallback(callback, {});
        })
        .catch(() => {
          invokeBeforeRequestCallback(callback, { cancel: true });
        });
    });
  }

  #wirePermissions(preview: ArtifactPreview, target: Session): void {
    target.setPermissionRequestHandler(
      (webContents, permission, done, details) => {
        if (
          !preview.view ||
          webContents !== preview.view.webContents ||
          webContents.isDestroyed() ||
          !this.#isCurrentPreview(preview)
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
          !this.#isCurrentPreview(preview)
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
  }

  #wireDisplayMedia(preview: ArtifactPreview, target: Session): void {
    if (typeof target.setDisplayMediaRequestHandler !== "function") return;
    target.setDisplayMediaRequestHandler((request, callback) => {
      const contents = preview.view?.webContents;
      if (
        !contents ||
        contents.isDestroyed() ||
        !this.#isCurrentPreview(preview) ||
        !request.frame ||
        request.frame !== contents.mainFrame ||
        (request.securityOrigin && request.securityOrigin !== preview.origin) ||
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

  #wireDownloads(preview: ArtifactPreview, target: Session): void {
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
      !this.#isCurrentPreview(preview) ||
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
}
