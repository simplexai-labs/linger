import {
  ArrowRight01Icon,
  CheckmarkCircle02Icon,
  Doc02Icon,
} from "@hugeicons/core-free-icons";
import type { ReactNode } from "react";

import { Icon } from "@/components/ui/icon";
import { Skeleton } from "@/components/ui/skeleton";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { chatMessages } from "../chat/chat.messages";
import {
  ArtifactCardActionControls,
  ArtifactCardDesktopContextMenu,
  ArtifactCardDesktopFeedback,
  useArtifactCardActionState,
} from "./artifact-card-actions";
import {
  resolveFileCardKind,
  type ArtifactFileKind,
} from "./artifact-file-kind";
import type { DesktopArtifactFileActions } from "./desktop-artifact-files";
import { FileCoverArt } from "./file-cover-art";
import { filePreviewMessages } from "./file-preview.messages";
import type { FileDownloadState } from "./use-file-download";

/**
 * The place of a file whose kind is not known yet: the card's size, with no
 * icon, name or type to replace once it is known.
 */
export function MessageFileItemSkeleton({ name }: { name: string }) {
  const t = useT();
  return (
    <div
      aria-label={t(chatMessages.loadingFile, { name })}
      className="card-surface card-file"
      data-message-file-item
      role="status"
    >
      <span className="flex items-center gap-3 p-(--chat-file-padding)">
        <Skeleton className="size-10 shrink-0 rounded-[11px]" />
        <span className="min-w-0 flex-1">
          <Skeleton className="h-3.5 w-3/5" />
          <Skeleton className="mt-2 h-3 w-1/4" />
        </span>
      </span>
    </div>
  );
}

/**
 * One file in a chat Message:
 * - `"attachment"` (default): semantic pastel radial-wash card with 12 crafted
 *   miniature carrier silhouettes and top-right floating circular PC actions.
 * - `"online-document"`: pure-white full-width card with a soft-blue document
 *   tile and trailing chevron, visually distinct from file attachments.
 */
export function MessageFileItem({
  actionLabel = "Open",
  extraAction,
  desktopActions,
  detail,
  disabled = false,
  downloadState,
  iconKind,
  mediaType,
  name,
  onCancelDownload,
  onDownload,
  onOpen,
  sourceFilename,
  variant = "attachment",
  visual,
}: {
  actionLabel?: "Open" | "Preview";
  extraAction?: ReactNode;
  /** Desktop-only output file actions; strictly absent in web browsers. */
  desktopActions?: DesktopArtifactFileActions;
  detail: string;
  disabled?: boolean;
  downloadState?: FileDownloadState;
  iconKind?: ArtifactFileKind;
  mediaType?: string;
  name: string;
  onCancelDownload?: () => void;
  /** Absent when the file cannot be downloaded here. */
  onDownload?: () => void;
  /** Absent when the file has nothing to open here. */
  onOpen?: () => void;
  sourceFilename?: string;
  variant?: "attachment" | "online-document";
  /** Fallback icon when rendered in compact custom surfaces. */
  visual?: ReactNode;
}) {
  const t = useT();
  const isOnlineDoc = variant === "online-document";
  const resolvedSource = sourceFilename ?? name;
  const cardKind = isOnlineDoc
    ? undefined
    : resolveFileCardKind(resolvedSource, mediaType, iconKind);

  const actions = useArtifactCardActionState({
    desktopActions,
    detail,
    disabled,
    downloadState,
    extraAction,
    isOnlineDoc,
    onCancelDownload,
    onDownload,
  });

  const actionControls = (
    <ArtifactCardActionControls
      compact={!isOnlineDoc}
      desktopActions={actions.effectiveDesktop}
      download={actions.download}
      downloadState={actions.effectiveDownloadState}
      extraAction={extraAction}
      name={name}
      onCancelDownload={actions.effectiveOnCancel}
      onDownload={actions.effectiveOnDownload}
      showOpenDefault={actions.showOpenDefault}
      showRevealInPlace={actions.showRevealInPlace}
    />
  );

  const onlineDocContent = (
    <>
      <span
        aria-hidden="true"
        className="card-online-doc-tile"
        data-kind="document"
      >
        <Icon icon={Doc02Icon} size={20} />
      </span>
      <span className="min-w-0 flex-1">
        <span className="block truncate text-[15px] font-semibold leading-[20px] tracking-[-0.015em] text-app-ink">
          {name}
        </span>
        <span className="mt-0.5 block truncate text-[12.5px] leading-[18px] text-app-muted">
          {actions.detailLine}
        </span>
      </span>
    </>
  );

  const watercolorContent = (
    <>
      <span className="card-file-watercolor-text">
        <span className="card-file-watercolor-title block truncate">
          {name}
        </span>
        <span className="card-file-watercolor-detail block truncate">
          {actions.detailLine}
        </span>
        {actions.showDoneBadge ? (
          <span className="card-file-watercolor-done">
            <Icon icon={CheckmarkCircle02Icon} size={14} />
            <span>{t(filePreviewMessages.downloaded)}</span>
          </span>
        ) : null}
      </span>
      {sourceFilename || iconKind || mediaType || !visual ? (
        <FileCoverArt
          cardKind={cardKind}
          explicitKind={iconKind}
          mediaType={mediaType}
          name={name}
          sourceFilename={resolvedSource}
        />
      ) : (
        <span className="card-file-cover-stage flex items-center justify-center">
          {visual}
        </span>
      )}
    </>
  );

  const rowClass = isOnlineDoc
    ? "flex min-w-0 flex-1 items-center gap-3 rounded-[inherit] px-4 py-3 text-left focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-app-focus"
    : "card-file-row relative z-1 flex min-w-0 flex-1 items-center rounded-[inherit] text-left focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-app-focus";

  const triggerBody = isOnlineDoc ? onlineDocContent : watercolorContent;

  return (
    <div
      className={cn(
        "card-surface card-file relative",
        isOnlineDoc
          ? "card-online-doc transition-shadow duration-150 motion-reduce:transition-none"
          : "card-file-watercolor",
        actions.isFailed && "card-file-error",
        disabled && "opacity-55",
      )}
      data-desktop-file-downloaded={
        actions.showRevealInPlace ? "true" : undefined
      }
      data-download-status={actions.effectiveDownloadState.status}
      data-file-variant={variant}
      data-kind={cardKind}
      data-message-file-item
      onContextMenu={
        actions.effectiveDesktop ? actions.handleContextMenu : undefined
      }
    >
      <div className="flex items-center rounded-[inherit]">
        {disabled ? (
          <button
            aria-label={t(chatMessages.fileUnavailable, { name })}
            className={cn(rowClass, "cursor-not-allowed")}
            disabled
            type="button"
          >
            {triggerBody}
          </button>
        ) : onOpen ? (
          <button
            aria-label={t(
              actionLabel === "Open"
                ? chatMessages.openFile
                : chatMessages.previewFile,
              { name },
            )}
            className={cn(
              rowClass,
              "group/item cursor-pointer transition-colors duration-150 motion-reduce:transition-none",
              isOnlineDoc && "hover:bg-muted/35",
            )}
            onClick={onOpen}
            type="button"
          >
            {triggerBody}
          </button>
        ) : (
          <div aria-label={name} className={rowClass} role="group">
            {triggerBody}
          </div>
        )}
        {isOnlineDoc ? (
          <span className="flex shrink-0 items-center gap-1.5 pr-3.5">
            {actionControls}
            <Icon
              aria-hidden="true"
              className="text-app-muted"
              icon={ArrowRight01Icon}
              size={16}
            />
          </span>
        ) : actions.hasFloatingActions ? (
          <span className="card-file-float-actions">{actionControls}</span>
        ) : onOpen && !disabled ? (
          <span
            aria-hidden="true"
            className="card-file-float-actions pointer-events-none"
          >
            <span className="card-file-chevron-pill">
              <Icon icon={ArrowRight01Icon} size={13} />
            </span>
          </span>
        ) : null}
      </div>

      <ArtifactCardDesktopFeedback
        desktopActions={actions.effectiveDesktop}
        download={actions.download}
        downloadState={actions.effectiveDownloadState}
        name={name}
      />

      <ArtifactCardDesktopContextMenu
        desktopActions={actions.effectiveDesktop}
        isDownloading={actions.isDownloading}
        name={name}
        onClose={actions.closeContextMenu}
        onOpen={onOpen && !disabled ? onOpen : undefined}
        position={actions.contextMenu}
        showOpenDefault={actions.showOpenDefault}
      />
    </div>
  );
}
