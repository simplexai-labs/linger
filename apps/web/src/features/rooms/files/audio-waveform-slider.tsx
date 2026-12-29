import {
  useEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type PointerEvent,
} from "react";

import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { formatAudioTime } from "./audio-waveform";
import { filePreviewMessages as m } from "./file-preview.messages";

export interface AudioWaveformSliderProps {
  currentTime: number;
  disabled: boolean;
  duration: number;
  filename: string;
  loading: boolean;
  onPreviewTime: (seconds: number) => void;
  onScrubbingChange: (scrubbing: boolean) => void;
  onSeek: (seconds: number) => void;
  onTogglePlayback: () => void;
  peaks: readonly number[];
  playing: boolean;
}

/**
 * Interactive 34-bar audio waveform scrubber with pointer-capture dragging,
 * hover preview highlighting, keyboard seeking (+/-5s, Home/End, Space/Enter),
 * and primary-button-only capture so right-click context menus stay clean.
 */
export function AudioWaveformSlider({
  currentTime,
  disabled,
  duration,
  filename,
  loading,
  onPreviewTime,
  onScrubbingChange,
  onSeek,
  onTogglePlayback,
  peaks,
  playing,
}: AudioWaveformSliderProps) {
  const t = useT();
  const trackRef = useRef<HTMLDivElement>(null);
  const scrubbingRef = useRef(false);
  const scrubTimeRef = useRef<number | null>(null);
  const [scrubTime, setScrubTime] = useState<number | null>(null);
  const [hoverRatio, setHoverRatio] = useState<number | null>(null);

  useEffect(() => {
    if (disabled && scrubbingRef.current) {
      scrubbingRef.current = false;
      scrubTimeRef.current = null;
      setScrubTime(null);
      onScrubbingChange(false);
    }
  }, [disabled, onScrubbingChange]);

  useEffect(() => {
    return () => {
      if (scrubbingRef.current) {
        scrubbingRef.current = false;
        onScrubbingChange(false);
      }
    };
  }, [onScrubbingChange]);

  const ratioFromClientX = (clientX: number): number => {
    const track = trackRef.current;
    if (!track) return 0;
    const rect = track.getBoundingClientRect();
    if (rect.width <= 0) return 0;
    return Math.max(0, Math.min(1, (clientX - rect.left) / rect.width));
  };

  const handlePointerDown = (event: PointerEvent<HTMLDivElement>) => {
    // Only primary-button clicks initiate scrubbing so right-clicking opens
    // the Desktop context menu cleanly without seeking or wedging capture.
    // Let pointerdown continue bubbling to window so any open context menu
    // dismisses when the user starts scrubbing.
    if (event.button !== 0 || duration <= 0 || disabled) return;
    scrubbingRef.current = true;
    onScrubbingChange(true);
    const track = trackRef.current;
    if (track && typeof track.setPointerCapture === "function") {
      try {
        track.setPointerCapture(event.pointerId);
      } catch {
        // Ignore capture failures for synthetic test events.
      }
    }
    const nextTime = ratioFromClientX(event.clientX) * duration;
    scrubTimeRef.current = nextTime;
    setScrubTime(nextTime);
    onSeek(nextTime);
  };

  const handlePointerMove = (event: PointerEvent<HTMLDivElement>) => {
    const ratio = ratioFromClientX(event.clientX);
    if (scrubbingRef.current && duration > 0) {
      const nextTime = ratio * duration;
      scrubTimeRef.current = nextTime;
      setScrubTime(nextTime);
      onPreviewTime(nextTime);
      return;
    }
    setHoverRatio(ratio);
  };

  const finishScrub = (event: PointerEvent<HTMLDivElement>) => {
    if (!scrubbingRef.current) return;
    scrubbingRef.current = false;
    onScrubbingChange(false);
    const track = trackRef.current;
    if (
      track &&
      typeof track.hasPointerCapture === "function" &&
      track.hasPointerCapture(event.pointerId)
    ) {
      try {
        track.releasePointerCapture(event.pointerId);
      } catch {
        // Ignore release failures for synthetic test events.
      }
    }
    if (scrubTimeRef.current !== null) {
      onSeek(scrubTimeRef.current);
    }
    scrubTimeRef.current = null;
    setScrubTime(null);
    setHoverRatio(null);
  };

  const handleKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key === "ArrowRight") {
      event.preventDefault();
      onSeek(currentTime + 5);
    } else if (event.key === "ArrowLeft") {
      event.preventDefault();
      onSeek(currentTime - 5);
    } else if (event.key === "Home") {
      event.preventDefault();
      onSeek(0);
    } else if (event.key === "End") {
      event.preventDefault();
      if (duration > 0) onSeek(duration);
    } else if (event.key === " " || event.key === "Enter") {
      event.preventDefault();
      onTogglePlayback();
    }
  };

  const displayTime = scrubTime ?? currentTime;
  const ratio =
    duration > 0 ? Math.max(0, Math.min(1, displayTime / duration)) : 0;
  const playedCount = Math.floor(ratio * peaks.length);
  const hoverIndex =
    hoverRatio !== null
      ? Math.min(peaks.length - 1, Math.floor(hoverRatio * peaks.length))
      : -1;

  return (
    <div className="card-audio-wave-row">
      <div
        aria-label={t(m.audioProgressFor, { name: filename })}
        aria-valuemax={Math.floor(duration)}
        aria-valuemin={0}
        aria-valuenow={Math.floor(displayTime)}
        aria-valuetext={
          duration > 0
            ? `${formatAudioTime(displayTime)} / ${formatAudioTime(duration)}`
            : "--:--"
        }
        className="card-audio-wave-track"
        onKeyDown={handleKeyDown}
        onPointerCancel={finishScrub}
        onPointerDown={handlePointerDown}
        onPointerLeave={() => {
          if (!scrubbingRef.current) setHoverRatio(null);
        }}
        onPointerMove={handlePointerMove}
        onPointerUp={finishScrub}
        ref={trackRef}
        role="slider"
        tabIndex={disabled ? -1 : 0}
      >
        {peaks.map((peak, index) => {
          const isPlayed = index < playedCount;
          const isHover =
            hoverRatio !== null && index >= playedCount && index <= hoverIndex;
          const isCursor = hoverRatio !== null && index === hoverIndex;
          return (
            <span
              className={cn(
                "card-audio-wave-bar",
                isPlayed && "is-played",
                isHover && "is-hover",
                isCursor && "is-cursor",
              )}
              key={index}
              style={{ height: `${Math.round(4 + peak * 20)}px` }}
            />
          );
        })}
      </div>
      <span className="card-audio-time">
        {loading ? (
          t(m.audioLoading)
        ) : playing || displayTime > 0 ? (
          <>
            <strong>{formatAudioTime(displayTime)}</strong>
            {" / "}
            {duration > 0 ? formatAudioTime(duration) : "--:--"}
          </>
        ) : duration > 0 ? (
          formatAudioTime(duration)
        ) : (
          "--:--"
        )}
      </span>
    </div>
  );
}
