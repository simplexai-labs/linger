import type {
  BaseWindow,
  DesktopCapturerSource,
  DownloadItem,
  Event,
  Session,
  WebContents,
  WebContentsView,
} from "electron";

import type { ArtifactClipboardWriteRequest } from "../shared/api.js";
import type {
  ArtifactHostResolver,
  ArtifactPermissionScope,
} from "./artifact-preview-policy.js";

export interface ArtifactPreviewViewsHost {
  window(): BaseWindow | undefined;
  content(): WebContentsView | undefined;
  serverUrl(): string | undefined;
  downloadsDir(): string;
  /** Approved isolated preview origins (e.g. `http://127.0.0.1:<documentPreviewPort>`). */
  approvedPreviewOrigins?(): Promise<ReadonlySet<string>>;
  /**
   * Authoritatively resolves a remote TeamHub deployment's isolated
   * `DocumentPreviewPublicOrigin` directly from the trusted `serverUrl`
   * (without trusting the renderer-supplied preview URL origin).
   */
  resolveRemotePreviewOrigin?(request: {
    readonly serverUrl: string;
    readonly documentVersionId: string;
  }): Promise<string | undefined>;
  openExternal(url: string): Promise<void>;
  confirmPermission(request: {
    readonly filename: string;
    readonly scopes: readonly ArtifactPermissionScope[];
  }): Promise<boolean>;
  ensureSystemMediaAccess?(kind: "camera" | "microphone"): Promise<boolean>;
  pickDisplayMediaSource?(request: {
    readonly id?: string;
    readonly filename: string;
  }): Promise<DesktopCapturerSource | undefined>;
  /** Dismisses any active display-media picker (scoped to `previewId` when given). */
  dismissDisplayMediaPicker?(previewId?: string): void;
  resolveHost?: ArtifactHostResolver;
  /** Resolves the system/PAC proxy string for an outbound URL (e.g. `session.defaultSession.resolveProxy`). */
  resolveProxy?: (url: string) => Promise<string>;
  /** Process environment override for proxy env vars (`HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY`/`NO_PROXY`). */
  proxyEnv?: Readonly<Record<string, string | undefined>>;
  /** Optional login-shell environment for Dock/Finder launches on macOS/Linux. */
  loginShellEnv?: Promise<Readonly<Record<string, string>> | undefined>;
  /** Optional native clipboard writer override (defaults to Electron clipboard). */
  writeClipboard?(request: ArtifactClipboardWriteRequest): Promise<void>;
  warn(event: string, fields: Record<string, unknown>): void;
}

export interface ArtifactPreview {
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
  hideSeq?: number;
  failed: boolean;
  fullscreen: boolean;
  placedVisible: boolean;
  lastBounds?: Electron.Rectangle;
  readonly grantedScopes: Set<ArtifactPermissionScope>;
  readonly pendingPrompts: Map<string, Promise<boolean>>;
  readonly cleanupWindowListeners: (() => void)[];
}
