import {
  CheckmarkCircle02Icon,
  Download04Icon,
  Folder01Icon,
  LinkSquare02Icon,
  ViewIcon,
} from "@hugeicons/core-free-icons";
import {
  useCallback,
  useEffect,
  useState,
  type MouseEvent,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";

import { Icon } from "@/components/ui/icon";
import type { Translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";
import { formatBytes } from "@/lib/format-bytes";

import { CardIconButton } from "../cards/card-shell";
import { chatMessages } from "../chat/chat.messages";
import type { DesktopArtifactFileActions } from "./desktop-artifact-files";
import {
  FileDownloadActionButton,
  FileDownloadProgressBar,
  formatFileDownloadProgressText,
} from "./file-download-control";
import { filePreviewMessages } from "./file-preview.messages";
import {
  IDLE_FILE_DOWNLOAD_STATE,
  type FileDownloadState,
} from "./use-file-download";

export interface ArtifactContextMenuPosition {
  readonly x: number;
  readonly y: number;
}

export function clampContextMenuPosition(
  event: MouseEvent<HTMLDivElement>,
): ArtifactContextMenuPosition {
  const x =
    typeof window !== "undefined"
      ? Math.min(event.clientX, Math.max(8, window.innerWidth - 208))
      : event.clientX;
  const y =
    typeof window !== "undefined"
      ? Math.min(event.clientY, Math.max(8, window.innerHeight - 196))
      : event.clientY;
  return { x, y };
}

export function renderArtifactCardDetailLine({
  desktopActions,
  detail,
  downloadState,
  t,
}: {
  desktopActions?: DesktopArtifactFileActions;
  detail: string;
  downloadState: FileDownloadState;
  t: Translate;
}) {
  if (desktopActions?.openingDefault) {
    return (
      <span className="text-app-muted">
        {t(filePreviewMessages.openingWithDefaultApp)}
      </span>
    );
  }
  if (
    downloadState.status === "preparing" ||
    downloadState.status === "downloading"
  ) {
    return (
      <span className="tabular-nums">
        {formatFileDownloadProgressText(downloadState, t)}
      </span>
    );
  }
  if (downloadState.status === "done") {
    const typeOnly = detail.split(" · ")[0] ?? detail;
    const size =
      downloadState.totalBytes !== undefined && downloadState.totalBytes > 0
        ? formatBytes(downloadState.totalBytes)
        : undefined;
    return size ? `${typeOnly} · ${size}` : typeOnly;
  }
  if (downloadState.status === "error") {
    return (
      <span
        className="font-medium text-destructive"
        title={downloadState.errorMessage}
      >
        {t(filePreviewMessages.downloadFailedShort)}
      </span>
    );
  }
  return detail;
}

/**
 * Shared Desktop/Web action-state derivation and context-menu wiring used by
 * both `MessageFileItem` and `MessageAudioCard`.
 */
export function useArtifactCardActionState({
  desktopActions,
  detail,
  disabled = false,
  downloadState = IDLE_FILE_DOWNLOAD_STATE,
  extraAction,
  isOnlineDoc = false,
  onCancelDownload,
  onDownload,
}: {
  desktopActions?: DesktopArtifactFileActions;
  detail: string;
  disabled?: boolean;
  downloadState?: FileDownloadState;
  extraAction?: ReactNode;
  isOnlineDoc?: boolean;
  onCancelDownload?: () => void;
  onDownload?: () => void;
}) {
  const t = useT();
  const [contextMenu, setContextMenu] =
    useState<ArtifactContextMenuPosition | null>(null);
  const closeContextMenu = useCallback(() => setContextMenu(null), []);

  const effectiveDesktop = !disabled ? desktopActions : undefined;
  const effectiveDownloadState = effectiveDesktop
    ? effectiveDesktop.downloadState
    : downloadState;
  const effectiveOnDownload = effectiveDesktop
    ? effectiveDesktop.downloadFile
    : onDownload;
  const effectiveOnCancel = effectiveDesktop ? undefined : onCancelDownload;
  const download = Boolean(effectiveOnDownload) && !disabled;
  const isDownloading =
    effectiveDownloadState.status === "preparing" ||
    effectiveDownloadState.status === "downloading";
  const showOpenDefault =
    Boolean(effectiveDesktop) &&
    !effectiveDesktop!.blockedExecutable &&
    !isOnlineDoc;
  const showRevealInPlace =
    Boolean(effectiveDesktop) && effectiveDesktop!.downloaded && !isDownloading;
  const isFailed =
    effectiveDownloadState.status === "error" ||
    Boolean(effectiveDesktop?.actionError);

  const hasPrimaryFloat = Boolean(
    (showRevealInPlace && effectiveDesktop) ||
    (download && effectiveOnDownload),
  );
  const hasFloatingActions = Boolean(
    extraAction || (showOpenDefault && effectiveDesktop) || hasPrimaryFloat,
  );
  const showDoneBadge =
    (effectiveDownloadState.status === "done" || showRevealInPlace) &&
    effectiveDownloadState.status !== "error" &&
    !effectiveDesktop?.openingDefault &&
    !isDownloading;

  const detailLine = renderArtifactCardDetailLine({
    desktopActions: effectiveDesktop,
    detail,
    downloadState: effectiveDownloadState,
    t,
  });

  const handleContextMenu = useCallback(
    (event: MouseEvent<HTMLDivElement>) => {
      if (!effectiveDesktop) return;
      event.preventDefault();
      setContextMenu(clampContextMenuPosition(event));
    },
    [effectiveDesktop],
  );

  return {
    closeContextMenu,
    contextMenu,
    detailLine,
    download,
    effectiveDesktop,
    effectiveDownloadState,
    effectiveOnCancel,
    effectiveOnDownload,
    handleContextMenu,
    hasFloatingActions,
    isDownloading,
    isFailed,
    showDoneBadge,
    showOpenDefault,
    showRevealInPlace,
  };
}

export function ArtifactCardActionControls({
  compact = true,
  desktopActions,
  download,
  downloadState,
  extraAction,
  name,
  onCancelDownload,
  onDownload,
  showOpenDefault,
  showRevealInPlace,
}: {
  compact?: boolean;
  desktopActions?: DesktopArtifactFileActions;
  download: boolean;
  downloadState: FileDownloadState;
  extraAction?: ReactNode;
  name: string;
  onCancelDownload?: () => void;
  onDownload?: () => void;
  showOpenDefault: boolean;
  showRevealInPlace: boolean;
}) {
  const t = useT();
  const iconSize = compact ? 13 : 15;
  const revealFileAriaLabel = desktopActions
    ? desktopActions.revealKind === "finder"
      ? t(filePreviewMessages.showFileInFinder, { name })
      : desktopActions.revealKind === "explorer"
        ? t(filePreviewMessages.showFileInExplorer, { name })
        : t(filePreviewMessages.showFileInFolder, { name })
    : "";

  return (
    <>
      {extraAction}
      {showRevealInPlace && desktopActions ? (
        <CardIconButton
          aria-label={revealFileAriaLabel}
          data-file-reveal-folder
          loading={desktopActions.revealing}
          onClick={desktopActions.revealInFolder}
          title={desktopActions.revealLabel}
          type="button"
        >
          <Icon icon={Folder01Icon} size={iconSize} />
        </CardIconButton>
      ) : download && onDownload ? (
        <FileDownloadActionButton
          className="card-icon-action"
          compact={compact}
          filename={name}
          onCancel={onCancelDownload}
          onDownload={onDownload}
          state={downloadState}
        />
      ) : null}
      {showOpenDefault && desktopActions ? (
        <CardIconButton
          aria-label={t(filePreviewMessages.openFileWithDefaultApp, { name })}
          data-file-open-default
          loading={desktopActions.openingDefault}
          onClick={desktopActions.openWithDefaultApp}
          title={t(filePreviewMessages.openWithDefaultApp)}
          type="button"
        >
          <Icon icon={LinkSquare02Icon} size={iconSize} />
        </CardIconButton>
      ) : null}
    </>
  );
}

export function ArtifactCardDesktopContextMenu({
  desktopActions,
  isDownloading,
  name,
  onClose,
  onOpen,
  position,
  showOpenDefault,
}: {
  desktopActions?: DesktopArtifactFileActions;
  isDownloading: boolean;
  name: string;
  onClose: () => void;
  onOpen?: () => void;
  position: ArtifactContextMenuPosition | null;
  showOpenDefault: boolean;
}) {
  const t = useT();

  useEffect(() => {
    if (!position) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") onClose();
    };
    window.addEventListener("pointerdown", onClose);
    window.addEventListener("keydown", onKeyDown);
    window.addEventListener("scroll", onClose, true);
    window.addEventListener("blur", onClose);
    return () => {
      window.removeEventListener("pointerdown", onClose);
      window.removeEventListener("keydown", onKeyDown);
      window.removeEventListener("scroll", onClose, true);
      window.removeEventListener("blur", onClose);
    };
  }, [onClose, position]);

  if (!position || !desktopActions || typeof document === "undefined") {
    return null;
  }

  return createPortal(
    <div
      aria-label={name}
      className="artifact-context-menu"
      data-artifact-context-menu
      onPointerDown={(event) => event.stopPropagation()}
      role="menu"
      style={{ left: position.x, top: position.y }}
    >
      {onOpen ? (
        <button
          className="artifact-context-menu-item"
          onClick={() => {
            onClose();
            onOpen();
          }}
          role="menuitem"
          type="button"
        >
          <Icon icon={ViewIcon} size={14} />
          <span>{t(filePreviewMessages.previewInLinger)}</span>
        </button>
      ) : null}
      {showOpenDefault ? (
        <button
          className="artifact-context-menu-item"
          disabled={desktopActions.openingDefault}
          onClick={() => {
            onClose();
            desktopActions.openWithDefaultApp();
          }}
          role="menuitem"
          type="button"
        >
          <Icon icon={LinkSquare02Icon} size={14} />
          <span>{t(filePreviewMessages.openWithDefaultApp)}</span>
        </button>
      ) : null}
      <button
        className="artifact-context-menu-item"
        disabled={desktopActions.revealing}
        onClick={() => {
          onClose();
          desktopActions.revealInFolder();
        }}
        role="menuitem"
        type="button"
      >
        <Icon icon={Folder01Icon} size={14} />
        <span>{desktopActions.revealLabel}</span>
      </button>
      <div className="artifact-context-menu-sep" role="separator" />
      <button
        className="artifact-context-menu-item"
        disabled={isDownloading}
        onClick={() => {
          onClose();
          if (desktopActions.downloaded) {
            desktopActions.downloadCopy();
          } else {
            desktopActions.downloadFile();
          }
        }}
        role="menuitem"
        type="button"
      >
        <Icon icon={Download04Icon} size={14} />
        <span>
          {t(
            desktopActions.downloaded
              ? filePreviewMessages.downloadCopy
              : filePreviewMessages.download,
          )}
        </span>
      </button>
    </div>,
    document.body,
  );
}

export function ArtifactCardDesktopFeedback({
  desktopActions,
  download,
  downloadState,
  name,
}: {
  desktopActions?: DesktopArtifactFileActions;
  download: boolean;
  downloadState: FileDownloadState;
  name: string;
}) {
  const t = useT();
  return (
    <>
      {desktopActions?.actionError ? (
        <div
          className="relative z-1 flex items-center justify-between gap-2 border-t border-[var(--app-danger-border)] bg-[var(--app-status-danger-surface)] px-3.5 py-2 text-xs text-destructive"
          role="alert"
        >
          <span className="truncate">{desktopActions.actionError.message}</span>
          {desktopActions.actionError.canRevealFallback ? (
            <button
              className="shrink-0 font-medium underline underline-offset-2 hover:opacity-80"
              onClick={() => {
                desktopActions.dismissError();
                desktopActions.revealInFolder();
              }}
              type="button"
            >
              {desktopActions.revealLabel}
            </button>
          ) : null}
        </div>
      ) : null}
      {download ? (
        <div className="pointer-events-none absolute inset-x-0 bottom-0 z-3 overflow-hidden">
          <FileDownloadProgressBar filename={name} state={downloadState} />
        </div>
      ) : null}
      {download && downloadState.status === "error" ? (
        <span
          aria-label={t(chatMessages.downloadFileFailed, { name })}
          className="sr-only"
          role="alert"
        >
          {t(filePreviewMessages.downloadFailedShort)}
        </span>
      ) : download &&
        (downloadState.status === "preparing" ||
          downloadState.status === "done") ? (
        <span className="sr-only" role="status">
          {t(
            downloadState.status === "done"
              ? filePreviewMessages.downloaded
              : filePreviewMessages.preparingDownload,
          )}
        </span>
      ) : null}
      {desktopActions?.feedbackToast && typeof document !== "undefined"
        ? createPortal(
            <div aria-live="polite" className="folder-deck-toast" role="status">
              <Icon icon={CheckmarkCircle02Icon} size={14} />
              <span>{desktopActions.feedbackToast}</span>
            </div>,
            document.body,
          )
        : null}
    </>
  );
}
