import { randomBytes } from "node:crypto";
import path from "node:path";

import {
  session,
  type DesktopCapturerSource,
  type DownloadItem,
  type Event,
  type Session,
  type Streams,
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
import {
  ArtifactPreviewProxy,
  type ArtifactPreviewProxyPorts,
} from "./artifact-preview-proxy.js";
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
 * Compares an Electron `securityOrigin` / `requestingOrigin` string against a
 * canonical `URL.origin`. Real Electron 44 serializes Chromium `GURL` origins
 * with a trailing `/` (for example `"http://127.0.0.1:51251/"`), whereas
 * `URL.origin` omits the trailing slash. Rejects opaque `"null"`, non-root
 * paths, query/hash fragments, userinfo, and foreign origins.
 */
function matchesSecurityOrigin(
  rawOrigin: string,
  expectedOrigin: string,
): boolean {
  try {
    const parsed = new URL(rawOrigin);
    if (
      parsed.origin === "null" ||
      parsed.pathname !== "/" ||
      parsed.search !== "" ||
      parsed.hash !== "" ||
      parsed.username !== "" ||
      parsed.password !== ""
    ) {
      return false;
    }
    return parsed.origin === expectedOrigin;
  } catch {
    return false;
  }
}

function invokeDisplayMediaCallback(
  callback: (streams: Streams | null) => void,
  streams: Streams | null,
): void {
  try {
    callback(streams);
  } catch {
    // Ignore if Electron already invalidated the display-media callback on
    // frame navigation or view teardown.
  }
}

// Module-level stateless fail-closed teardown handlers capture zero references
// to `ArtifactPreview` or `ArtifactPreviewSessionController` (preserving GC of
// closed views) while ensuring `fetch(..., { keepalive: true })`, `sendBeacon`,
// ServiceWorkers, or racing permission requests can never bypass SSRF guards or
// revert to Electron's default auto-grant behavior during async teardown.
function cancelDetachedBeforeRequest(
  _details: unknown,
  callback: (response: { cancel?: boolean }) => void,
): void {
  invokeBeforeRequestCallback(callback, { cancel: true });
}

function denyDetachedPermissionRequest(
  _webContents: unknown,
  _permission: unknown,
  callback: (allowed: boolean) => void,
): void {
  try {
    callback(false);
  } catch {
    // Ignore if Electron already invalidated the permission callback on teardown.
  }
}

function denyDetachedPermissionCheck(): boolean {
  return false;
}

function denyDetachedDisplayMedia(
  _request: unknown,
  callback: (streams: Streams | null) => void,
): void {
  invokeDisplayMediaCallback(callback, null);
}

/**
 * Owns isolated Electron session creation, DNS-pinning SSRF proxy routing,
 * `onBeforeRequest` policy wiring, hardware/privacy permission prompts,
 * display-capture source selection, download sanitization, and full
 * session/view teardown for HTML artifact previews.
 */
export class ArtifactPreviewSessionController {
  readonly #host: ArtifactPreviewViewsHost;
  readonly #isCurrentPreview: (preview: ArtifactPreview) => boolean;
  readonly #proxy: ArtifactPreviewProxy;
  #partitionSeq = 0;

  constructor(
    host: ArtifactPreviewViewsHost,
    isCurrentPreview: (preview: ArtifactPreview) => boolean,
  ) {
    this.#host = host;
    this.#isCurrentPreview = isCurrentPreview;
    this.#proxy = new ArtifactPreviewProxy({
      serverUrl: () => this.#host.serverUrl(),
      ...(this.#host.resolveHost
        ? { resolveHost: this.#host.resolveHost }
        : {}),
      ...(this.#host.resolveProxy
        ? { resolveProxy: this.#host.resolveProxy }
        : {}),
      proxyEnv: this.#host.proxyEnv ?? process.env,
      ...(this.#host.loginShellEnv
        ? { loginShellEnv: this.#host.loginShellEnv }
        : {}),
      warn: (event, fields) => this.#host.warn(event, fields),
    });
  }

  get proxyPort(): number | undefined {
    return this.#proxy.port;
  }

  get proxyPorts(): ArtifactPreviewProxyPorts | undefined {
    return this.#proxy.ports;
  }

  dispose(): void {
    this.#proxy.dispose();
  }

  networkPolicy(preview: ArtifactPreview): ArtifactNetworkPolicy {
    return {
      serverUrl: this.#host.serverUrl(),
      allowedPreviewOrigins: new Set([preview.origin]),
      blockedLoopbackPorts: new Set(),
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
      const allowProxyFakeIpRange = await this.#proxy.hasUpstreamProxy(rawUrl);
      const result = await isBlockedArtifactRequestAsync(
        rawUrl,
        this.networkPolicy(preview),
        resolver,
        { allowProxyFakeIpRange },
      );
      return !result.blocked;
    } catch {
      return false;
    }
  }

  async createIsolatedSession(preview: ArtifactPreview): Promise<{
    readonly session: Session;
    readonly attach: () => void;
    readonly detach: () => void;
  }> {
    await this.#proxy.ensureStarted();
    this.#partitionSeq += 1;
    const partition = artifactPreviewPartition(
      `${this.#partitionSeq}-${randomBytes(6).toString("hex")}`,
    );
    const target = session.fromPartition(partition);
    let onWillDownload:
      | ((event: Event, item: DownloadItem, webContents: WebContents) => void)
      | undefined;
    try {
      if (typeof target.setProxy !== "function") {
        throw new Error(
          "Isolated artifact preview proxy configuration unavailable",
        );
      }
      // Route all non-preview outbound traffic (http, https, ws, wss) through
      // the four scheme-separated loopback SSRF proxy listeners via inline PAC
      // before any WebContentsView is attached or navigated. Because Chromium
      // applies an implicit loopback/link-local bypass in `pac_script` mode,
      // `#wireNetworkGuard` synchronously blocks all literal non-public hosts
      // in `onBeforeRequest` as the first gate.
      await target.setProxy(this.#proxy.electronProxyConfig(preview.origin));
      this.#wireNetworkGuard(preview, target);
      this.#wirePermissions(preview, target);
      this.#wireDisplayMedia(preview, target);
      onWillDownload = this.#wireDownloads(preview, target);
    } catch (error) {
      if (onWillDownload && typeof target.off === "function") {
        try {
          target.off("will-download", onWillDownload);
        } catch {
          // Best-effort cleanup of partially wired session.
        }
      }
      this.cleanupDetachedSession(target);
      throw error;
    }
    const wiredDownloadListener = onWillDownload;
    return {
      session: target,
      attach: () => {
        preview.viewSession = target;
        preview.onWillDownload = wiredDownloadListener;
      },
      detach: () => {
        if (typeof target.off === "function") {
          target.off("will-download", wiredDownloadListener);
        }
        this.cleanupDetachedSession(target);
      },
    };
  }

  cleanupDetachedSession(target: Session): void {
    try {
      target.webRequest?.onBeforeRequest(cancelDetachedBeforeRequest);
    } catch {
      // Ignore partially initialized or already-disposed session handles.
    }
    try {
      target.setPermissionRequestHandler?.(denyDetachedPermissionRequest);
    } catch {
      // Ignore partially initialized or already-disposed session handles.
    }
    try {
      target.setPermissionCheckHandler?.(denyDetachedPermissionCheck);
    } catch {
      // Ignore partially initialized or already-disposed session handles.
    }
    try {
      if (typeof target.setDisplayMediaRequestHandler === "function") {
        target.setDisplayMediaRequestHandler(denyDetachedDisplayMedia);
      }
    } catch {
      // Ignore partially initialized or already-disposed session handles.
    }
    try {
      if (typeof target.closeAllConnections === "function") {
        void target.closeAllConnections().catch(() => undefined);
      }
    } catch {
      // Ignore connection-close failure during detached session cleanup.
    }
    try {
      if (typeof target.clearStorageData === "function") {
        void target.clearStorageData().catch(() => undefined);
      }
    } catch {
      // Ignore storage-clear failure during detached session cleanup.
    }
  }

  teardownViewAndSession(preview: ArtifactPreview): void {
    preview.grantedScopes.clear();
    preview.pendingPrompts.clear();
    for (const off of preview.cleanupWindowListeners.splice(0)) off();
    this.#host.dismissDisplayMediaPicker?.(preview.id);

    // Detach and close the view first while active SSRF and permission guards
    // remain armed, then swap the ephemeral session onto stateless fail-closed
    // teardown handlers, close active connections, and clear storage.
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

    const target = preview.viewSession;
    preview.viewSession = undefined;
    if (target) {
      if (preview.onWillDownload && typeof target.off === "function") {
        target.off("will-download", preview.onWillDownload);
      }
      preview.onWillDownload = undefined;
      this.cleanupDetachedSession(target);
    }
  }

  #wireNetworkGuard(preview: ArtifactPreview, target: Session): void {
    // Synchronously cancel disallowed schemes, main-server endpoints, and
    // literal/alternate-numeric loopback or private IPs before Chromium opens
    // a socket; external hostnames proceed straight to the session's pinned
    // `ArtifactPreviewProxy`, which resolves once, validates every IP, and
    // connects directly to the pinned public IP without DNS rebinding TOCTOU.
    target.webRequest.onBeforeRequest((details, callback) => {
      const policy = this.networkPolicy(preview);
      const decision = classifyArtifactRequest(details.url, policy);
      if (decision.kind === "block") {
        this.#host.warn("artifact_preview.blocked_request", {
          origin: blockedOriginOf(details.url),
          resourceType: details.resourceType,
          reason: decision.reason,
        });
        invokeBeforeRequestCallback(callback, { cancel: true });
        return;
      }
      invokeBeforeRequestCallback(callback, {});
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
        if (
          requestingOrigin &&
          !matchesSecurityOrigin(requestingOrigin, preview.origin)
        ) {
          return false;
        }
        if (
          details?.securityOrigin &&
          !matchesSecurityOrigin(details.securityOrigin, preview.origin)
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
        (request.securityOrigin &&
          !matchesSecurityOrigin(request.securityOrigin, preview.origin)) ||
        !sameDocumentUrl(
          contents.getURL() || preview.currentDocumentUrl,
          preview.currentDocumentUrl,
        )
      ) {
        invokeDisplayMediaCallback(callback, null);
        return;
      }
      const expectedSeq = preview.loadSeq;
      const expectedHideSeq = preview.hideSeq ?? 0;
      const expectedDocUrl = preview.currentDocumentUrl;
      void this.#authorizeScopes(preview, ["screen"], expectedDocUrl)
        .then(async (granted) => {
          if (
            !granted ||
            (preview.hideSeq ?? 0) !== expectedHideSeq ||
            !this.#isSameActiveDocument(preview, expectedSeq, expectedDocUrl)
          ) {
            preview.grantedScopes.delete("screen");
            invokeDisplayMediaCallback(callback, null);
            return;
          }
          const source = await this.#pickDisplaySource(
            preview.id,
            preview.filename,
          );
          if (
            !source ||
            (preview.hideSeq ?? 0) !== expectedHideSeq ||
            !this.#isSameActiveDocument(preview, expectedSeq, expectedDocUrl)
          ) {
            preview.grantedScopes.delete("screen");
            invokeDisplayMediaCallback(callback, null);
            return;
          }
          invokeDisplayMediaCallback(callback, { video: source });
        })
        .catch(() => {
          preview.grantedScopes.delete("screen");
          invokeDisplayMediaCallback(callback, null);
        });
    });
  }

  #wireDownloads(
    preview: ArtifactPreview,
    target: Session,
  ): (event: Event, item: DownloadItem, webContents: WebContents) => void {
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
    target.on("will-download", onWillDownload);
    return onWillDownload;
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
    id: string,
    filename: string,
  ): Promise<DesktopCapturerSource | undefined> {
    if (!this.#host.pickDisplayMediaSource) {
      return undefined;
    }
    try {
      return await this.#host.pickDisplayMediaSource({ id, filename });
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
    const expectedHideSeq = preview.hideSeq ?? 0;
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
        (preview.hideSeq ?? 0) !== expectedHideSeq ||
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
          (preview.hideSeq ?? 0) !== expectedHideSeq ||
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
