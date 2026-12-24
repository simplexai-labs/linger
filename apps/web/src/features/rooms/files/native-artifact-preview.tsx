import { useEffect, useEffectEvent, useId, useState } from "react";

import { parseDocumentPreviewUrl } from "@linger/service-kit/document-preview-url";

import {
  NativeViewSurface,
  type NativeViewBounds,
} from "@/components/native-view-surface";
import { Spinner } from "@/components/ui/spinner";
import { translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";

import { filePreviewMessages as m } from "./file-preview.messages";

export type DesktopArtifactPreviewFailureReason =
  | "http_error"
  | "load_error"
  | "crashed";

export type DesktopArtifactPreviewState =
  | { readonly status: "loading"; readonly url: string }
  | { readonly status: "ready"; readonly url: string }
  | { readonly status: "suspended"; readonly url: string }
  | { readonly status: "resumed"; readonly url: string }
  | {
      readonly status: "failed";
      readonly url: string;
      readonly reason: DesktopArtifactPreviewFailureReason;
      readonly httpStatus?: number;
      readonly errorCode?: number;
      readonly errorDescription?: string;
    };

export type DesktopArtifactPreviewOpenResult =
  | { readonly status: "opened" }
  | { readonly status: "capacity_exceeded" }
  | { readonly status: "failed"; readonly message: string };

export type DesktopArtifactPreviewOverlayIcon =
  | "open-default"
  | "download"
  | "reveal"
  | "retry"
  | "cancel"
  | "spinner";

export type DesktopArtifactPreviewOverlayMenuIcon =
  | DesktopArtifactPreviewOverlayIcon
  | "open-document"
  | "copy-link"
  | "rename"
  | "duplicate"
  | "history"
  | "delete";

export interface DesktopArtifactPreviewOverlayButton {
  readonly id: string;
  readonly icon: DesktopArtifactPreviewOverlayIcon;
  readonly label: string;
  readonly disabled?: boolean;
}

export interface DesktopArtifactPreviewMenuItem {
  readonly id: string;
  readonly label: string;
  readonly icon?: DesktopArtifactPreviewOverlayMenuIcon;
  readonly disabled?: boolean;
  readonly danger?: boolean;
  readonly separatorBefore?: boolean;
  readonly voiceRisk?: "confirm" | "never";
}

export interface DesktopArtifactPreviewOverlaySpec {
  readonly buttons: readonly DesktopArtifactPreviewOverlayButton[];
  readonly menuItems: readonly DesktopArtifactPreviewMenuItem[];
  readonly moreLabel?: string;
  readonly keepVisible?: boolean;
  readonly dark?: boolean;
}

export interface DesktopArtifactPreviewApi {
  open(request: {
    readonly id: string;
    readonly url: string;
    readonly filename: string;
  }): Promise<DesktopArtifactPreviewOpenResult>;
  place(id: string, bounds: NativeViewBounds): Promise<void>;
  hide(id: string): Promise<void>;
  reload(id: string): Promise<void>;
  close(id: string): Promise<void>;
  setOverlay?(
    id: string,
    spec: DesktopArtifactPreviewOverlaySpec | null,
  ): Promise<void>;
  onState(
    callback: (id: string, state: DesktopArtifactPreviewState) => void,
  ): () => void;
  onAction?(callback: (id: string, actionId: string) => void): () => void;
}

interface WindowWithDesktopArtifactPreview {
  lingerDesktop?: {
    artifactPreview?: DesktopArtifactPreviewApi;
  };
}

/**
 * Returns the Electron isolated HTML artifact preview bridge when running in
 * a desktop shell that provides `window.lingerDesktop.artifactPreview`.
 */
export function desktopArtifactPreview():
  | DesktopArtifactPreviewApi
  | undefined {
  if (typeof window === "undefined") return undefined;
  return (window as WindowWithDesktopArtifactPreview).lingerDesktop
    ?.artifactPreview;
}

/**
 * Reports whether `url` is an http(s) TeamHub Document preview capability URL
 * suitable for the isolated desktop `WebContentsView` host.
 */
export function isHttpDocumentPreviewUrl(
  url: string | undefined,
): url is string {
  return parseDocumentPreviewUrl(url) !== null;
}

/** Tracks whether the app root currently uses the dark visual theme. */
export function useIsDarkTheme(): boolean {
  const [dark, setDark] = useState(() =>
    typeof document !== "undefined"
      ? document.documentElement.dataset.theme === "dark"
      : false,
  );
  useEffect(() => {
    if (typeof document === "undefined") return;
    const root = document.documentElement;
    const sync = () => setDark(root.dataset.theme === "dark");
    sync();
    if (typeof MutationObserver === "undefined") return;
    const observer = new MutationObserver(sync);
    observer.observe(root, {
      attributes: true,
      attributeFilter: ["data-theme"],
    });
    return () => observer.disconnect();
  }, []);
  return dark;
}

export function formatArtifactPreviewError(
  state: Extract<DesktopArtifactPreviewState, { readonly status: "failed" }>,
): string {
  if (state.reason === "http_error") {
    if (state.httpStatus === 404) {
      return translate(m.htmlPreviewNotFound);
    }
    return translate(m.htmlPreviewHttpError, {
      status: state.httpStatus ?? 500,
    });
  }
  if (state.reason === "crashed") {
    return translate(m.htmlPreviewCrashed);
  }
  return translate(m.htmlPreviewUnreachable);
}

/**
 * Hosts an HTML Document preview inside the desktop shell's isolated
 * `WebContentsView`.
 *
 * Temporary page overlays (dialogs, dropdowns, tooltips) hide the native view
 * via `NativeViewSurface` without tearing down the page, whereas tab
 * deactivation (`hidden === true`, switching to another file or collapsing the
 * sidebar) closes the native view immediately so per-preview hardware grants
 * and active camera/microphone/screen capture stop as promised.
 */
export function NativeArtifactPreview({
  filename,
  hidden = false,
  onError,
  onOverlayAction,
  overlaySpec,
  previewUrl,
  view,
}: {
  filename: string;
  hidden?: boolean;
  onError?: (message: string) => void;
  onOverlayAction?: (actionId: string) => void;
  overlaySpec?: DesktopArtifactPreviewOverlaySpec | null;
  previewUrl: string;
  view: DesktopArtifactPreviewApi;
}) {
  const t = useT();
  const id = useId();
  const [reopenEpoch, setReopenEpoch] = useState(0);
  const [viewState, setViewState] = useState<{
    readonly url: string;
    readonly status: "loading" | "ready" | "failed" | "suspended";
    readonly errorMessage?: string;
  } | null>(null);
  const reportError = useEffectEvent((message: string) => {
    onError?.(message);
  });
  const handleOverlayAction = useEffectEvent((actionId: string) => {
    onOverlayAction?.(actionId);
  });
  const openView = useEffectEvent((targetUrl: string) =>
    view.open({ id, url: targetUrl, filename }),
  );

  const currentStatus =
    viewState?.url === previewUrl ? viewState.status : "loading";
  const currentError =
    viewState?.url === previewUrl ? viewState.errorMessage : undefined;
  const serializedOverlaySpec = overlaySpec ? JSON.stringify(overlaySpec) : "";

  useEffect(() => {
    if (hidden || !view.onAction) return;
    let active = true;
    const unsubscribe = view.onAction((viewId, actionId) => {
      if (active && viewId === id) {
        handleOverlayAction(actionId);
      }
    });
    return () => {
      active = false;
      unsubscribe();
    };
  }, [hidden, id, view]);

  useEffect(() => {
    if (!view.setOverlay) return;
    const nextSpec =
      hidden || currentStatus === "failed" || !serializedOverlaySpec
        ? null
        : (JSON.parse(
            serializedOverlaySpec,
          ) as DesktopArtifactPreviewOverlaySpec);
    void view.setOverlay(id, nextSpec).catch(() => undefined);
  }, [currentStatus, hidden, id, reopenEpoch, serializedOverlaySpec, view]);

  useEffect(() => {
    if (!view.setOverlay) return;
    return () => {
      void view.setOverlay?.(id, null).catch(() => undefined);
    };
  }, [id, view]);

  useEffect(() => {
    if (hidden) return;
    let active = true;
    const unsubscribe = view.onState((viewId, next) => {
      if (!active || viewId !== id) return;
      if (next.status === "suspended") {
        setViewState({ url: previewUrl, status: "suspended" });
        return;
      }
      if (next.status === "resumed") {
        setReopenEpoch((value) => value + 1);
        return;
      }
      if (next.status === "failed") {
        const message = formatArtifactPreviewError(next);
        setViewState({
          url: previewUrl,
          status: "failed",
          errorMessage: message,
        });
        reportError(message);
        return;
      }
      setViewState({ url: previewUrl, status: next.status });
    });

    void openView(previewUrl)
      .then((result) => {
        if (!active) return;
        if (result?.status === "capacity_exceeded") {
          // Never fall back to an executable iframe in the main WebContents
          // session: that would bypass WebContentsView SSRF & permission gates.
          const message = translate(m.htmlPreviewCapacityExceeded);
          setViewState({
            url: previewUrl,
            status: "failed",
            errorMessage: message,
          });
          reportError(message);
          return;
        }
        if (result?.status === "failed") {
          const message = translate(m.htmlPreviewUnreachable);
          setViewState({
            url: previewUrl,
            status: "failed",
            errorMessage: message,
          });
          reportError(message);
        }
      })
      .catch(() => {
        if (!active) return;
        const message = translate(m.htmlPreviewUnreachable);
        setViewState({
          url: previewUrl,
          status: "failed",
          errorMessage: message,
        });
        reportError(message);
      });

    return () => {
      active = false;
      unsubscribe();
      setViewState(null);
      void view.close(id).catch(() => undefined);
    };
  }, [hidden, id, previewUrl, reopenEpoch, view]);

  if (hidden) {
    return null;
  }

  if (currentStatus === "failed") {
    return (
      <div
        className="flex h-full items-center justify-center bg-app-surface p-6 text-center text-sm text-app-muted"
        role="alert"
      >
        {currentError ?? t(m.htmlPreviewUnreachable)}
      </div>
    );
  }

  return (
    <div
      className="h-full min-h-0 w-full bg-app-surface"
      data-native-artifact-preview={currentStatus}
    >
      <NativeViewSurface
        key={reopenEpoch}
        className="flex h-full w-full items-center justify-center bg-app-surface"
        hidden={hidden}
        id={id}
        view={view}
      >
        {currentStatus === "loading" ? (
          <div
            aria-label={t(m.loadingPreview)}
            className="flex items-center gap-2 text-sm text-app-muted"
            role="status"
          >
            <Spinner size={16} />
            {t(m.loadingPreview)}
          </div>
        ) : null}
      </NativeViewSurface>
    </div>
  );
}
