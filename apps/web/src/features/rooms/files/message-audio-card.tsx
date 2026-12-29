import {
  AlertCircleIcon,
  CheckmarkCircle02Icon,
  PauseIcon,
  PlayIcon,
} from "@hugeicons/core-free-icons";
import type { ReactNode } from "react";

import { Icon } from "@/components/ui/icon";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { chatMessages } from "../chat/chat.messages";
import {
  ArtifactCardActionControls,
  ArtifactCardDesktopContextMenu,
  ArtifactCardDesktopFeedback,
  useArtifactCardActionState,
} from "./artifact-card-actions";
import { AudioWaveformSlider } from "./audio-waveform-slider";
import type { DesktopArtifactFileActions } from "./desktop-artifact-files";
import { filePreviewMessages as m } from "./file-preview.messages";
import type { FileDownloadState } from "./use-file-download";
import { useInlineAudioPlayer } from "./use-inline-audio-player";

export interface MessageAudioCardProps {
  /** Desktop-only output file actions; strictly absent in web browsers. */
  desktopActions?: DesktopArtifactFileActions;
  detail: string;
  disabled?: boolean;
  documentId?: string;
  downloadState?: FileDownloadState;
  extraAction?: ReactNode;
  filename: string;
  mediaType?: string;
  onCancelDownload?: () => void;
  onDownload?: () => void;
  onOpen?: () => void;
  sizeBytes?: number;
  sourceFilename?: string;
  /** Optional direct media URL (bypasses TeamHub version resolution when set). */
  src?: string;
  versionId?: string;
}

/**
 * First-class inline audio player card rendered inside the chat stream.
 * Composes `useInlineAudioPlayer`, `AudioWaveformSlider`, and shared
 * `useArtifactCardActionState` for full Desktop/Web parity.
 */
export function MessageAudioCard({
  desktopActions,
  detail,
  disabled = false,
  documentId,
  downloadState,
  extraAction,
  filename,
  mediaType,
  onCancelDownload,
  onDownload,
  onOpen,
  sizeBytes,
  sourceFilename = filename,
  src,
  versionId,
}: MessageAudioCardProps) {
  const t = useT();
  const player = useInlineAudioPlayer({
    disabled,
    documentId,
    sizeBytes,
    sourceFilename,
    src,
    versionId,
  });
  const actions = useArtifactCardActionState({
    desktopActions,
    detail,
    disabled,
    downloadState,
    extraAction,
    onCancelDownload,
    onDownload,
  });

  const headContent = (
    <>
      <span className="card-audio-title block truncate">{filename}</span>
      <span className="card-audio-sub">
        <span className="min-w-0 truncate">{actions.detailLine}</span>
        {actions.showDoneBadge ? (
          <span className="card-audio-done-inline shrink-0">
            <Icon icon={CheckmarkCircle02Icon} size={14} />
            <span>{t(m.downloaded)}</span>
          </span>
        ) : null}
      </span>
    </>
  );

  return (
    <div
      className={cn(
        "card-surface card-file card-audio relative",
        player.playing && "is-playing",
        actions.isFailed && "card-file-error",
        disabled && "opacity-55",
      )}
      data-audio-state={player.audioState}
      data-desktop-file-downloaded={
        actions.showRevealInPlace ? "true" : undefined
      }
      data-download-status={actions.effectiveDownloadState.status}
      data-file-variant="audio"
      data-kind="audio"
      data-media-type={mediaType}
      data-message-audio-card
      data-message-file-item
      onContextMenu={
        actions.effectiveDesktop ? actions.handleContextMenu : undefined
      }
    >
      {/* eslint-disable-next-line jsx-a11y/media-has-caption -- User-provided audio has no caption track to reference. */}
      <audio
        {...player.audioEventProps}
        preload="metadata"
        ref={player.audioRef}
        src={player.resolvedUrl}
        title={filename}
      />

      <div className="card-audio-top">
        <button
          aria-busy={player.loading || undefined}
          aria-label={
            player.loading
              ? t(m.audioBuffering)
              : player.playing
                ? t(m.pause)
                : t(m.play)
          }
          className="card-audio-play-btn"
          disabled={player.playbackFailed || disabled}
          onClick={(event) => {
            event.stopPropagation();
            player.togglePlayback();
          }}
          type="button"
        >
          {player.loading ? (
            <span aria-hidden="true" className="card-audio-spinner" />
          ) : player.playing ? (
            <Icon
              className="card-audio-pause-icon"
              icon={PauseIcon}
              size={14}
            />
          ) : (
            <Icon className="card-audio-play-icon" icon={PlayIcon} size={15} />
          )}
        </button>

        {onOpen && !disabled ? (
          <button
            aria-label={t(chatMessages.previewFile, { name: filename })}
            className="card-audio-head-text"
            onClick={onOpen}
            title={t(m.openAudioInSidebar)}
            type="button"
          >
            {headContent}
          </button>
        ) : (
          <div className="card-audio-head-text is-static">{headContent}</div>
        )}
      </div>

      {actions.hasFloatingActions ? (
        <span className="card-file-float-actions is-row">
          <ArtifactCardActionControls
            compact
            desktopActions={actions.effectiveDesktop}
            download={actions.download}
            downloadState={actions.effectiveDownloadState}
            extraAction={extraAction}
            name={filename}
            onCancelDownload={actions.effectiveOnCancel}
            onDownload={actions.effectiveOnDownload}
            showOpenDefault={actions.showOpenDefault}
            showRevealInPlace={actions.showRevealInPlace}
          />
        </span>
      ) : null}

      {player.playbackFailed ? (
        <div className="card-audio-error-strip" role="alert">
          <Icon
            aria-hidden="true"
            className="shrink-0"
            icon={AlertCircleIcon}
            size={14}
          />
          <span>
            {t(
              actions.showOpenDefault
                ? m.audioInlinePlaybackFailed
                : m.audioInlinePlaybackFailedDownloadOnly,
            )}
          </span>
        </div>
      ) : (
        <AudioWaveformSlider
          currentTime={player.currentTime}
          disabled={disabled}
          duration={player.duration}
          filename={filename}
          loading={player.loading}
          onPreviewTime={player.setCurrentTime}
          onScrubbingChange={player.setScrubbing}
          onSeek={player.seekTo}
          onTogglePlayback={player.togglePlayback}
          peaks={player.peaks}
          playing={player.playing}
        />
      )}

      <ArtifactCardDesktopFeedback
        desktopActions={actions.effectiveDesktop}
        download={actions.download}
        downloadState={actions.effectiveDownloadState}
        name={filename}
      />

      <ArtifactCardDesktopContextMenu
        desktopActions={actions.effectiveDesktop}
        isDownloading={actions.isDownloading}
        name={filename}
        onClose={actions.closeContextMenu}
        onOpen={onOpen && !disabled ? onOpen : undefined}
        position={actions.contextMenu}
        showOpenDefault={actions.showOpenDefault}
      />
    </div>
  );
}
