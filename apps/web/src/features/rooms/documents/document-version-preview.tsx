/* oxlint-disable react-doctor/no-create-object-url-without-revoke -- Preview URLs are revoked on effect cleanup and late-response races. */
import {
  Alert02Icon,
  CheckmarkCircle02Icon,
  Download04Icon,
  File01Icon,
  FileNotFoundIcon,
  Folder01Icon,
  LinkSquare02Icon,
  RefreshIcon,
} from "@hugeicons/core-free-icons";
import { Spinner } from "@/components/ui/spinner";
import { Icon } from "@/components/ui/icon";
import { useCallback, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { useTheme } from "@/app/theme";
import { Button } from "@/components/ui/button";
import { documentFileName } from "@/features/library/document-display-name";
import { resolveWikiPageReference } from "@/features/wiki/wiki-document-links";
import type { TeamHubClient } from "@/features/teamhub/teamhub-client";
import type {
  TeamHubDocument,
  TeamHubDocumentVersion,
} from "@/features/teamhub/teamhub-types";
import { ArtifactContentRendererLoader } from "@/features/rooms/files/artifact-content-renderer-loader";
import {
  type ArtifactRendererDecision,
  resolveArtifactPreviewMediaType,
} from "@/features/rooms/files/artifact-renderer-policy";
import {
  loadArtifactPreview,
  triggerArtifactDownload,
} from "@/features/rooms/files/artifact-preview-loader";
import { useDesktopArtifactFileActions } from "@/features/rooms/files/desktop-artifact-files";
import { FileDownloadProgressBar } from "@/features/rooms/files/file-download-control";
import { filePreviewMessages } from "@/features/rooms/files/file-preview.messages";
import {
  desktopArtifactPreview,
  isHttpDocumentPreviewUrl,
  type DesktopArtifactPreviewMenuItem,
  type DesktopArtifactPreviewOverlayButton,
  type DesktopArtifactPreviewOverlaySpec,
} from "@/features/rooms/files/native-artifact-preview";
import { ArtifactReadingViewport } from "../files/artifact-reading-viewport";
import type { ArtifactReadingPosition } from "../files/artifact-preview-cache";
import { PreviewSessionExpiryNotice } from "../files/preview-session-expiry-notice";
import { libraryMessages } from "@/features/library/library.messages";
import { commonMessages } from "@/i18n/common.messages";
import { translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";

import { DocumentBodySkeleton } from "./document-body-skeleton";
import { documentPageMessages as m } from "./document-page.messages";
import { DocumentActionsMenu } from "./room-document-actions-menu";

export interface DocumentSidebarHtmlActions {
  readonly busy: boolean;
  readonly canDelete: boolean;
  readonly canDuplicate: boolean;
  readonly canExport: boolean;
  readonly canRename: boolean;
  readonly onCopyLink: () => void;
  readonly onDelete: () => void;
  readonly onDuplicate: () => void;
  readonly onExport: () => void;
  readonly onOpenDocument: () => void;
  readonly onRename: () => void;
  readonly onShowHistory: () => void;
  readonly openDocumentHref: string;
}

interface LoadedDocumentPreview {
  blob?: Blob;
  readingPosition?: ArtifactReadingPosition;
  sourceSizeBytes?: number;
  dispose?: () => void;
  decision: ArtifactRendererDecision;
  objectUrl?: string;
  previewUrl?: string;
  expiresAt?: string;
  textContent?: string;
  version: Pick<TeamHubDocumentVersion, "media_type"> & {
    id?: string;
    filename?: string;
  };
}

export function DocumentVersionPreview({
  client,
  document,
  hidden = false,
  knownVersion,
  sidebarHtmlActions,
}: {
  client: TeamHubClient;
  document: TeamHubDocument;
  hidden?: boolean;
  knownVersion?: TeamHubDocumentVersion;
  sidebarHtmlActions?: DocumentSidebarHtmlActions;
}) {
  const t = useT();
  const isDarkTheme = useTheme() === "dark";
  const [attempt, setAttempt] = useState(0);
  const [error, setError] = useState<string | null>(null);
  const [downloadError, setDownloadError] = useState<string | null>(null);
  const [preview, setPreview] = useState<LoadedDocumentPreview | null>(null);
  const [downloading, setDownloading] = useState(false);
  const transferRef = useRef<AbortController | null>(null);
  const versionId = document.current_version?.id;
  const previewFilename =
    preview?.version.filename ?? documentFileName(document);
  const canExportDocument = sidebarHtmlActions
    ? sidebarHtmlActions.canExport
    : document.capabilities.export;
  const desktopActions = useDesktopArtifactFileActions({
    disabled: !sidebarHtmlActions || (!preview && !versionId),
    documentId: document.id,
    filename: previewFilename,
    mediaType: preview?.version.media_type,
  });
  const wikiPage = document.from.find(
    (source) => source.binding_kind === "wiki_page",
  );
  const pageKey = wikiPage?.page_key;
  // Keep page references intact for useWikiDocumentLinks before the file
  // preview can rewrite them as assets or drop links to sibling directories.
  const resolveLink = useCallback(
    (reference: string) =>
      pageKey && resolveWikiPageReference(reference, pageKey)
        ? reference
        : undefined,
    [pageKey],
  );

  useEffect(() => {
    const controller = new AbortController();
    let active = true;
    let dispose: () => void = () => undefined;
    transferRef.current = controller;
    setError(null);
    setDownloadError(null);
    setPreview(null);

    if (!versionId && document.representation_format !== "html") {
      setError(translate(m.noPublishedVersion));
      transferRef.current = null;
      return () => controller.abort();
    }

    function handleLoaded(loaded: LoadedDocumentPreview) {
      if (!active) {
        loaded.dispose?.();
        if (!loaded.dispose && loaded.objectUrl)
          URL.revokeObjectURL(loaded.objectUrl);
        return;
      }
      dispose = () => {
        loaded.dispose?.();
        if (!loaded.dispose && loaded.objectUrl)
          URL.revokeObjectURL(loaded.objectUrl);
      };
      setPreview(loaded);
      if (transferRef.current === controller) transferRef.current = null;
    }

    function handleLoadError(loadError: unknown) {
      if (active && !controller.signal.aborted) {
        setError(
          loadError instanceof Error
            ? loadError.message
            : translate(m.previewLoadFailed),
        );
      }
      if (transferRef.current === controller) transferRef.current = null;
    }

    void (async () => {
      try {
        handleLoaded(
          await loadDocumentPreview(
            client,
            document.id,
            versionId,
            knownVersion,
            controller.signal,
          ),
        );
      } catch (loadError) {
        handleLoadError(loadError);
      }
    })();

    return () => {
      active = false;
      controller.abort();
      if (transferRef.current === controller) transferRef.current = null;
      dispose();
    };
  }, [
    attempt,
    client,
    document.id,
    document.representation_format,
    knownVersion,
    versionId,
  ]);

  async function download() {
    const downloadVersionId = preview?.version.id ?? versionId;
    if ((!downloadVersionId && !preview?.blob) || downloading) return;
    const controller = new AbortController();
    transferRef.current = controller;
    setDownloading(true);
    setDownloadError(null);
    try {
      const content = await client.downloadLatestDocument(document.id, {
        signal: controller.signal,
      });
      triggerArtifactDownload(content.blob, previewFilename);
    } catch (caughtError) {
      if (!controller.signal.aborted) {
        setDownloadError(
          caughtError instanceof Error
            ? caughtError.message
            : translate(m.downloadFailed),
        );
      }
    } finally {
      if (transferRef.current === controller) transferRef.current = null;
      setDownloading(false);
    }
  }

  const usesNativeHtmlView =
    !error &&
    preview?.decision.kind === "html" &&
    Boolean(desktopArtifactPreview()) &&
    isHttpDocumentPreviewUrl(preview.previewUrl);
  const isDesktopDownloading =
    desktopActions?.downloadState.status === "preparing" ||
    desktopActions?.downloadState.status === "downloading";
  const desktopDownloadError =
    desktopActions?.downloadState.status === "error"
      ? (desktopActions.downloadState.errorMessage ??
        t(filePreviewMessages.downloadFailed))
      : null;
  const activeBannerError =
    desktopActions?.actionError?.message ??
    desktopDownloadError ??
    downloadError;
  const keepFloatingActionsVisible =
    Boolean(error) ||
    preview?.decision.kind === "download" ||
    isDesktopDownloading ||
    downloading ||
    desktopActions?.downloadState.status === "error" ||
    Boolean(desktopActions?.openingDefault) ||
    Boolean(desktopActions?.revealing);
  const showFloatingOpenDefault =
    Boolean(desktopActions) &&
    !desktopActions!.blockedExecutable &&
    Boolean(sidebarHtmlActions?.canExport);

  const overlaySpec: DesktopArtifactPreviewOverlaySpec | null =
    sidebarHtmlActions && usesNativeHtmlView
      ? buildDocumentHtmlOverlaySpec({
          dark: isDarkTheme,
          desktopActions,
          downloading,
          isDesktopDownloading,
          sidebarHtmlActions,
          t,
        })
      : null;

  function handleOverlayAction(actionId: string) {
    if (!sidebarHtmlActions) return;
    switch (actionId) {
      case "open-default":
        if (sidebarHtmlActions.canExport) {
          desktopActions?.openWithDefaultApp();
        }
        break;
      case "reveal":
        desktopActions?.revealInFolder();
        break;
      case "download":
        if (!sidebarHtmlActions.canExport) break;
        if (desktopActions) desktopActions.downloadFile();
        else sidebarHtmlActions.onExport();
        break;
      case "open-document":
        sidebarHtmlActions.onOpenDocument();
        break;
      case "copy-link":
        sidebarHtmlActions.onCopyLink();
        break;
      case "rename":
        sidebarHtmlActions.onRename();
        break;
      case "duplicate":
        sidebarHtmlActions.onDuplicate();
        break;
      case "history":
        sidebarHtmlActions.onShowHistory();
        break;
      case "delete":
        sidebarHtmlActions.onDelete();
        break;
    }
  }

  return (
    <div
      className="group/artifact relative flex h-full min-h-0 flex-col"
      data-document-version-preview
    >
      {desktopActions ? (
        <div className="shrink-0">
          <FileDownloadProgressBar
            filename={previewFilename}
            state={desktopActions.downloadState}
          />
        </div>
      ) : null}
      {activeBannerError ? (
        <div
          className="flex items-center justify-between gap-2 border-b border-[var(--app-danger-border)] bg-[var(--app-status-danger-surface)] px-3 py-1.5 text-xs text-destructive sm:px-4"
          role="alert"
        >
          <span className="truncate">{activeBannerError}</span>
          {desktopActions?.actionError?.canRevealFallback ? (
            <Button
              onClick={() => {
                desktopActions.dismissError();
                desktopActions.revealInFolder();
              }}
              size="compact"
              tone="ghost"
            >
              <Icon icon={Folder01Icon} size={14} />
              {desktopActions.revealLabel}
            </Button>
          ) : desktopDownloadError && desktopActions && canExportDocument ? (
            <Button
              onClick={desktopActions.downloadFile}
              size="compact"
              tone="ghost"
            >
              <Icon icon={RefreshIcon} size={14} />
              {t(filePreviewMessages.retryDownload)}
            </Button>
          ) : downloadError && canExportDocument ? (
            <Button onClick={() => void download()} size="compact" tone="ghost">
              <Icon icon={RefreshIcon} size={14} />
              {t(filePreviewMessages.retryDownload)}
            </Button>
          ) : null}
        </div>
      ) : null}
      {!error && preview ? (
        <PreviewSessionExpiryNotice
          expiresAt={preview.expiresAt}
          onRefresh={() => setAttempt((value) => value + 1)}
        />
      ) : null}
      <div className="relative flex min-h-0 flex-1 flex-col">
        {sidebarHtmlActions && !usesNativeHtmlView ? (
          <div
            className={
              keepFloatingActionsVisible
                ? "absolute right-2.5 top-2.5 z-10 flex items-center gap-0.5 rounded-lg bg-popover/95 p-0.5 opacity-100 shadow-md transition-opacity"
                : "absolute right-2.5 top-2.5 z-10 flex items-center gap-0.5 rounded-lg bg-popover/95 p-0.5 opacity-0 shadow-md transition-opacity group-hover/artifact:opacity-100 focus-within:opacity-100"
            }
            data-preview-sidebar-actions="floating"
          >
            <a
              aria-label={t(filePreviewMessages.openDocument)}
              className="flex size-7 items-center justify-center rounded-md text-app-muted transition-colors hover:bg-accent hover:text-app-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              href={sidebarHtmlActions.openDocumentHref}
              title={t(filePreviewMessages.openDocument)}
            >
              <Icon icon={File01Icon} size={14} />
            </a>
            {showFloatingOpenDefault && desktopActions ? (
              <button
                aria-label={t(filePreviewMessages.openFileWithDefaultApp, {
                  name: previewFilename,
                })}
                className="flex size-7 items-center justify-center rounded-md text-app-muted transition-colors hover:bg-accent hover:text-app-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:pointer-events-none disabled:opacity-40"
                data-preview-open-default
                disabled={desktopActions.openingDefault}
                onClick={desktopActions.openWithDefaultApp}
                title={t(filePreviewMessages.openWithDefaultApp)}
                type="button"
              >
                {desktopActions.openingDefault ? (
                  <Spinner size={14} />
                ) : (
                  <Icon icon={LinkSquare02Icon} size={14} />
                )}
              </button>
            ) : null}
            <DocumentActionsMenu
              actions={{
                busy: sidebarHtmlActions.busy,
                canDelete: sidebarHtmlActions.canDelete,
                canDuplicate: sidebarHtmlActions.canDuplicate,
                canExport: sidebarHtmlActions.canExport,
                canRename: sidebarHtmlActions.canRename,
                canUseVersion: Boolean(versionId),
                onCopyLink: sidebarHtmlActions.onCopyLink,
                onDelete: sidebarHtmlActions.onDelete,
                onDuplicate: sidebarHtmlActions.onDuplicate,
                onExport: sidebarHtmlActions.onExport,
                onRename: sidebarHtmlActions.onRename,
                onShowHistory: sidebarHtmlActions.onShowHistory,
              }}
            />
          </div>
        ) : null}
        {error ? (
          <div
            className="flex min-h-full items-center justify-center p-6 text-center"
            role="alert"
          >
            <div className="max-w-md">
              <Icon
                icon={Alert02Icon}
                size={20}
                className="mx-auto text-app-danger"
              />
              <p className="mt-3 text-sm text-app-danger">{error}</p>
              <div className="mt-4 flex flex-wrap justify-center gap-2">
                {versionId ? (
                  <Button
                    onClick={() => setAttempt((value) => value + 1)}
                    tone="secondary"
                  >
                    <Icon icon={RefreshIcon} size={14} /> {t(m.retryPreview)}
                  </Button>
                ) : null}
                {versionId && canExportDocument ? (
                  <Button
                    disabled={downloading || isDesktopDownloading}
                    onClick={() => {
                      if (desktopActions) desktopActions.downloadFile();
                      else void download();
                    }}
                    tone="secondary"
                  >
                    {downloading || isDesktopDownloading ? (
                      <Spinner size={14} />
                    ) : (
                      <Icon icon={Download04Icon} size={14} />
                    )}
                    {t(libraryMessages.download)}
                  </Button>
                ) : null}
              </div>
            </div>
          </div>
        ) : !preview ? (
          wikiPage ? (
            <DocumentBodySkeleton />
          ) : (
            <div
              className="flex min-h-full items-center justify-center gap-2 text-sm text-app-muted"
              role="status"
            >
              <Spinner size={16} /> {t(m.loadingPreview)}
            </div>
          )
        ) : preview.decision.kind === "download" ? (
          <div className="flex min-h-full items-center justify-center p-6 text-center">
            <div className="max-w-sm">
              <Icon
                icon={FileNotFoundIcon}
                size={24}
                className="mx-auto text-app-muted"
              />
              <p className="mt-3 text-sm text-app-muted">
                {preview.decision.reason ?? t(m.previewUnavailable)}
              </p>
              {canExportDocument ? (
                <Button
                  className="mt-4"
                  disabled={downloading || isDesktopDownloading}
                  onClick={() => {
                    if (desktopActions) desktopActions.downloadFile();
                    else void download();
                  }}
                  tone="secondary"
                >
                  {downloading || isDesktopDownloading ? (
                    <Spinner size={14} />
                  ) : (
                    <Icon icon={Download04Icon} size={14} />
                  )}
                  {t(libraryMessages.download)}
                </Button>
              ) : null}
            </div>
          </div>
        ) : (
          <ArtifactReadingViewport
            position={
              ["text", "markdown"].includes(preview.decision.kind)
                ? preview.readingPosition
                : undefined
            }
          >
            <ArtifactContentRendererLoader
              blob={preview.blob}
              documentVersionId={preview.version.id ?? versionId}
              filename={previewFilename}
              hidden={hidden}
              kind={preview.decision.kind}
              mediaType={resolveArtifactPreviewMediaType(
                previewFilename,
                preview.version.media_type,
              )}
              objectUrl={preview.objectUrl}
              onError={setError}
              onOverlayAction={overlaySpec ? handleOverlayAction : undefined}
              overlaySpec={overlaySpec}
              previewUrl={preview.previewUrl}
              presentation={wikiPage ? "knowledge" : "default"}
              resolveLink={wikiPage ? resolveLink : undefined}
              sourceSizeBytes={preview.sourceSizeBytes ?? preview.blob?.size}
              readingPosition={preview.readingPosition}
              textContent={preview.textContent}
            />
          </ArtifactReadingViewport>
        )}
      </div>
      {desktopActions?.feedbackToast &&
      typeof globalThis.document !== "undefined"
        ? createPortal(
            <div aria-live="polite" className="folder-deck-toast" role="status">
              <Icon icon={CheckmarkCircle02Icon} size={14} />
              <span>{desktopActions.feedbackToast}</span>
            </div>,
            globalThis.document.body,
          )
        : null}
    </div>
  );
}

function buildDocumentHtmlOverlaySpec({
  dark,
  desktopActions,
  downloading,
  isDesktopDownloading,
  sidebarHtmlActions,
  t,
}: {
  dark: boolean;
  desktopActions: ReturnType<typeof useDesktopArtifactFileActions>;
  downloading: boolean;
  isDesktopDownloading: boolean;
  sidebarHtmlActions: DocumentSidebarHtmlActions;
  t: ReturnType<typeof useT>;
}): DesktopArtifactPreviewOverlaySpec {
  const showOpenDefault =
    Boolean(desktopActions) &&
    !desktopActions!.blockedExecutable &&
    sidebarHtmlActions.canExport;
  const showReveal =
    Boolean(desktopActions) &&
    desktopActions!.downloaded &&
    !isDesktopDownloading;

  const buttons: DesktopArtifactPreviewOverlayButton[] = [];
  if (showOpenDefault && desktopActions) {
    buttons.push({
      id: "open-default",
      icon: desktopActions.openingDefault ? "spinner" : "open-default",
      label: t(filePreviewMessages.openWithDefaultApp),
      disabled: desktopActions.openingDefault,
    });
  }
  if (showReveal && desktopActions) {
    buttons.push({
      id: "reveal",
      icon: desktopActions.revealing ? "spinner" : "reveal",
      label: desktopActions.revealLabel,
      disabled: desktopActions.revealing,
    });
  } else if (isDesktopDownloading || downloading) {
    buttons.push({
      id: "downloading",
      icon: "spinner",
      label: t(filePreviewMessages.downloading),
      disabled: true,
    });
  } else if (sidebarHtmlActions.canExport) {
    const failed = desktopActions?.downloadState.status === "error";
    buttons.push({
      id: "download",
      icon: failed ? "retry" : "download",
      label: failed
        ? t(filePreviewMessages.retryDownload)
        : t(libraryMessages.download),
      disabled: sidebarHtmlActions.busy,
    });
  }

  const menuItems: DesktopArtifactPreviewMenuItem[] = [
    {
      id: "open-document",
      icon: "open-document",
      label: t(filePreviewMessages.openDocument),
    },
    {
      id: "copy-link",
      icon: "copy-link",
      label: t(libraryMessages.copyLink),
      disabled: sidebarHtmlActions.busy,
    },
    {
      id: "rename",
      icon: "rename",
      label: t(libraryMessages.rename),
      disabled: sidebarHtmlActions.busy || !sidebarHtmlActions.canRename,
    },
    {
      id: "duplicate",
      icon: "duplicate",
      label: t(libraryMessages.duplicate),
      disabled: sidebarHtmlActions.busy || !sidebarHtmlActions.canDuplicate,
    },
    {
      id: "history",
      icon: "history",
      label: t(m.pageHistory),
      disabled: sidebarHtmlActions.busy,
    },
    {
      id: "delete",
      icon: "delete",
      label: t(commonMessages.delete),
      danger: true,
      separatorBefore: true,
      disabled: sidebarHtmlActions.busy || !sidebarHtmlActions.canDelete,
      voiceRisk: "never",
    },
  ];

  return {
    buttons,
    menuItems,
    moreLabel: t(m.moreActions),
    keepVisible:
      isDesktopDownloading ||
      downloading ||
      desktopActions?.downloadState.status === "error" ||
      Boolean(desktopActions?.openingDefault) ||
      Boolean(desktopActions?.revealing),
    dark,
  };
}

async function loadDocumentPreview(
  client: TeamHubClient,
  documentId: string,
  versionId: string | undefined,
  knownVersion: TeamHubDocumentVersion | undefined,
  signal: AbortSignal,
): Promise<LoadedDocumentPreview> {
  if (!versionId) {
    // A native HTML Document shows its latest HTML snapshot, the same bytes
    // Download returns.
    const content = await client.downloadLatestDocument(documentId, {
      signal,
    });
    const objectUrl = URL.createObjectURL(content.blob);
    return {
      blob: content.blob,
      objectUrl,
      previewUrl: objectUrl,
      decision: { kind: "html" },
      version: {
        media_type: content.mediaType,
      },
    };
  }
  return loadArtifactPreview({
    client,
    documentId,
    knownVersion,
    versionId,
    signal,
  });
}
