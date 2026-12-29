import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type SyntheticEvent,
} from "react";

import { useOptionalTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";

import {
  AUDIO_CARD_WAVEFORM_BARS,
  claimActiveAudioPlayback,
  decodeAudioWaveformPeaks,
  generateDeterministicWaveformPeaks,
  MAX_AUDIO_WAVEFORM_DECODE_BYTES,
  MAX_AUDIO_WAVEFORM_DECODE_SECONDS,
  releaseActiveAudioPlayback,
} from "./audio-waveform";

export type InlineAudioState = "error" | "idle" | "loading" | "playing";

export interface UseInlineAudioPlayerOptions {
  disabled: boolean;
  documentId?: string;
  sizeBytes?: number;
  sourceFilename: string;
  src?: string;
  versionId?: string;
}

/**
 * Manages streaming URL resolution, `<audio>` playback + global mutual
 * exclusion, and bounded post-play waveform decoding for `MessageAudioCard`.
 */
export function useInlineAudioPlayer({
  disabled,
  documentId,
  sizeBytes,
  sourceFilename,
  src: explicitSrc,
  versionId,
}: UseInlineAudioPlayerOptions) {
  const client = useOptionalTeamHubRuntime()?.client;

  const audioRef = useRef<HTMLAudioElement>(null);
  const playIntentRef = useRef(false);
  const playAttemptIdRef = useRef(0);
  const pendingPlayForUrlRef = useRef(false);
  const scrubbingRef = useRef(false);
  const attemptedDecodeUrlRef = useRef<string | null>(null);
  const prevResolvedUrlRef = useRef<string | undefined>(explicitSrc);

  const [resolvedUrl, setResolvedUrl] = useState<string | undefined>(
    explicitSrc,
  );
  const [duration, setDuration] = useState(0);
  const [currentTime, setCurrentTime] = useState(0);
  const [playing, setPlaying] = useState(false);
  const [loading, setLoading] = useState(false);
  const [playbackFailed, setPlaybackFailed] = useState(false);
  const [hasPlayedOnce, setHasPlayedOnce] = useState(false);
  const [decodedPeaks, setDecodedPeaks] = useState<number[] | undefined>(
    undefined,
  );

  const fallbackPeaks = useMemo(
    () =>
      generateDeterministicWaveformPeaks(
        `${documentId ?? ""}:${sourceFilename}:${sizeBytes ?? 0}`,
        AUDIO_CARD_WAVEFORM_BARS,
      ),
    [documentId, sizeBytes, sourceFilename],
  );
  const peaks = decodedPeaks ?? fallbackPeaks;

  const pauseSelf = useCallback(() => {
    playAttemptIdRef.current += 1;
    playIntentRef.current = false;
    pendingPlayForUrlRef.current = false;
    setLoading(false);
    setPlaying(false);
    const audio = audioRef.current;
    if (audio && !audio.paused) {
      audio.pause();
    }
    releaseActiveAudioPlayback(pauseSelf);
  }, []);

  const startPlayback = useCallback(async () => {
    const audio = audioRef.current;
    if (!audio || !resolvedUrl) return;
    const attemptId = ++playAttemptIdRef.current;
    const knownDuration = Number.isFinite(audio.duration) ? audio.duration : 0;
    if (knownDuration > 0 && audio.currentTime >= knownDuration) {
      audio.currentTime = 0;
      setCurrentTime(0);
    }
    if (audio.readyState < 3) {
      setLoading(true);
    }
    try {
      await audio.play();
      if (playAttemptIdRef.current !== attemptId || !playIntentRef.current) {
        if (playAttemptIdRef.current === attemptId && !audio.paused) {
          audio.pause();
        }
        if (playAttemptIdRef.current === attemptId) {
          setLoading(false);
        }
        return;
      }
      setLoading(false);
      setPlaying(true);
      setHasPlayedOnce(true);
    } catch (error) {
      if (playAttemptIdRef.current !== attemptId) {
        return;
      }
      if (
        !playIntentRef.current ||
        (error instanceof DOMException && error.name === "AbortError")
      ) {
        playIntentRef.current = false;
        pendingPlayForUrlRef.current = false;
        setLoading(false);
        setPlaying(false);
        releaseActiveAudioPlayback(pauseSelf);
        return;
      }
      playIntentRef.current = false;
      pendingPlayForUrlRef.current = false;
      setLoading(false);
      setPlaying(false);
      releaseActiveAudioPlayback(pauseSelf);
      setPlaybackFailed(true);
    }
  }, [pauseSelf, resolvedUrl]);

  // Resolve streaming content URL from TeamHub without pre-downloading bytes.
  useEffect(() => {
    if (explicitSrc !== undefined) {
      setResolvedUrl(explicitSrc);
      return;
    }
    if (!client || !versionId) {
      setResolvedUrl(undefined);
      return;
    }
    let active = true;
    let dispose = () => {};
    client.getDocumentVersionContentLocation(versionId).then(
      (location) => {
        if (!active) {
          location.dispose();
          return;
        }
        dispose = location.dispose;
        setResolvedUrl(location.url);
      },
      () => {
        if (!active) return;
        playIntentRef.current = false;
        pendingPlayForUrlRef.current = false;
        setLoading(false);
        setPlaying(false);
        releaseActiveAudioPlayback(pauseSelf);
        setPlaybackFailed(true);
      },
    );
    return () => {
      active = false;
      dispose();
    };
  }, [client, explicitSrc, pauseSelf, versionId]);

  // Reset per-source playback/waveform state only when switching from one
  // resolved URL to a different URL (preserving queued play on undefined -> url).
  useEffect(() => {
    const previous = prevResolvedUrlRef.current;
    prevResolvedUrlRef.current = resolvedUrl;
    if (previous && previous !== resolvedUrl) {
      playAttemptIdRef.current += 1;
      playIntentRef.current = false;
      pendingPlayForUrlRef.current = false;
      scrubbingRef.current = false;
      attemptedDecodeUrlRef.current = null;
      setDuration(0);
      setCurrentTime(0);
      setPlaying(false);
      setLoading(false);
      setPlaybackFailed(false);
      setHasPlayedOnce(false);
      setDecodedPeaks(undefined);
      releaseActiveAudioPlayback(pauseSelf);
    }
  }, [pauseSelf, resolvedUrl]);

  // Start playback once when a Play click was queued before the content URL
  // resolved. Cleared immediately so subsequent metadata/duration updates never
  // re-trigger `audio.play()`.
  useEffect(() => {
    if (!resolvedUrl || !pendingPlayForUrlRef.current || playbackFailed) {
      return;
    }
    pendingPlayForUrlRef.current = false;
    void startPlayback();
  }, [playbackFailed, resolvedUrl, startPlayback]);

  // Release the global playback lock and pause audio on unmount.
  useEffect(() => {
    const audio = audioRef.current;
    return () => {
      playIntentRef.current = false;
      pendingPlayForUrlRef.current = false;
      if (audio && !audio.paused) {
        audio.pause();
      }
      releaseActiveAudioPlayback(pauseSelf);
    };
  }, [pauseSelf]);

  // Depend on a boolean threshold rather than raw `duration` so VBR
  // `durationchange` refinements never abort and restart up-to-8-MiB fetches.
  const withinDecodeDuration =
    duration > 0 && duration <= MAX_AUDIO_WAVEFORM_DECODE_SECONDS;

  useEffect(() => {
    if (
      !hasPlayedOnce ||
      !resolvedUrl ||
      !withinDecodeDuration ||
      attemptedDecodeUrlRef.current === resolvedUrl ||
      !sizeBytes ||
      sizeBytes > MAX_AUDIO_WAVEFORM_DECODE_BYTES
    ) {
      return;
    }
    const controller = new AbortController();
    void decodeAudioWaveformPeaks({
      barCount: AUDIO_CARD_WAVEFORM_BARS,
      minPeak: 0.18,
      signal: controller.signal,
      sourceSizeBytes: sizeBytes,
      url: resolvedUrl,
    }).then((decoded) => {
      if (controller.signal.aborted) return;
      // Record any settled non-aborted attempt (including silent PCM or
      // unsupported decode) so we never re-fetch on later state updates.
      attemptedDecodeUrlRef.current = resolvedUrl;
      if (decoded) {
        setDecodedPeaks(decoded);
      }
    });
    return () => controller.abort();
  }, [hasPlayedOnce, resolvedUrl, sizeBytes, withinDecodeDuration]);

  const togglePlayback = useCallback(() => {
    if (playbackFailed || disabled) return;
    if (playing || loading || playIntentRef.current) {
      pauseSelf();
      return;
    }
    playIntentRef.current = true;
    claimActiveAudioPlayback(pauseSelf);
    if (!resolvedUrl) {
      pendingPlayForUrlRef.current = true;
      setLoading(true);
      return;
    }
    void startPlayback();
  }, [
    disabled,
    loading,
    pauseSelf,
    playbackFailed,
    playing,
    resolvedUrl,
    startPlayback,
  ]);

  const seekTo = useCallback(
    (nextSeconds: number) => {
      const audio = audioRef.current;
      const limit =
        duration > 0
          ? duration
          : audio && Number.isFinite(audio.duration) && audio.duration > 0
            ? audio.duration
            : 0;
      if (limit <= 0) return;
      const clamped = Math.max(0, Math.min(limit, nextSeconds));
      if (audio) {
        audio.currentTime = clamped;
      }
      setCurrentTime(clamped);
    },
    [duration],
  );

  const setScrubbing = useCallback((active: boolean) => {
    scrubbingRef.current = active;
  }, []);

  const syncDuration = useCallback(
    (event: SyntheticEvent<HTMLAudioElement>) => {
      const next = event.currentTarget.duration;
      if (Number.isFinite(next) && next > 0) {
        setDuration(next);
      }
    },
    [],
  );

  const audioEventProps = {
    onCanPlay: () => {
      if (playIntentRef.current) setLoading(false);
    },
    onDurationChange: syncDuration,
    onEnded: () => {
      playIntentRef.current = false;
      pendingPlayForUrlRef.current = false;
      setLoading(false);
      setPlaying(false);
      setCurrentTime(0);
      releaseActiveAudioPlayback(pauseSelf);
    },
    onError: () => {
      playAttemptIdRef.current += 1;
      playIntentRef.current = false;
      pendingPlayForUrlRef.current = false;
      scrubbingRef.current = false;
      setLoading(false);
      setPlaying(false);
      releaseActiveAudioPlayback(pauseSelf);
      setPlaybackFailed(true);
    },
    onLoadedMetadata: syncDuration,
    onPause: () => {
      if (!scrubbingRef.current) {
        playIntentRef.current = false;
        pendingPlayForUrlRef.current = false;
        setLoading(false);
        setPlaying(false);
        releaseActiveAudioPlayback(pauseSelf);
      }
    },
    onPlay: (event: SyntheticEvent<HTMLAudioElement>) => {
      if (event.currentTarget.paused) return;
      playIntentRef.current = true;
      claimActiveAudioPlayback(pauseSelf);
      setHasPlayedOnce(true);
    },
    onPlaying: (event: SyntheticEvent<HTMLAudioElement>) => {
      if (event.currentTarget.paused) return;
      setLoading(false);
      setPlaying(true);
      setHasPlayedOnce(true);
    },
    onTimeUpdate: (event: SyntheticEvent<HTMLAudioElement>) => {
      if (!scrubbingRef.current) {
        setCurrentTime(event.currentTarget.currentTime);
      }
    },
    onWaiting: () => {
      if (playIntentRef.current) setLoading(true);
    },
  };

  const audioState: InlineAudioState = playbackFailed
    ? "error"
    : loading
      ? "loading"
      : playing
        ? "playing"
        : "idle";

  return {
    audioEventProps,
    audioRef,
    audioState,
    currentTime,
    duration,
    loading,
    peaks,
    playbackFailed,
    playing,
    resolvedUrl,
    seekTo,
    setCurrentTime,
    setScrubbing,
    togglePlayback,
  };
}
