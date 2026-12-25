import type {
  BaseWindow,
  DesktopCapturerSource,
  DownloadItem,
  Event,
  Session,
  WebContents,
  WebContentsView,
} from "electron";

import type {
  ArtifactHostResolver,
  ArtifactPermissionScope,
} from "./artifact-preview-policy.js";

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
  resolveHost?: ArtifactHostResolver;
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
  failed: boolean;
  fullscreen: boolean;
  placedVisible: boolean;
  lastBounds?: Electron.Rectangle;
  readonly grantedScopes: Set<ArtifactPermissionScope>;
  readonly pendingPrompts: Map<string, Promise<boolean>>;
  readonly cleanupWindowListeners: (() => void)[];
}
