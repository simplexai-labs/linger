export const AUDIO_CARD_WAVEFORM_BARS = 34;
export const MAX_AUDIO_WAVEFORM_DECODE_BYTES = 8 * 1024 * 1024;
export const MAX_AUDIO_WAVEFORM_DECODE_SECONDS = 10 * 60;

/**
 * Generates deterministic normalized waveform heights in [0.18, 1] using FNV-1a
 * + xorshift32 with a gentle sine envelope so audio cards render immediately
 * without pre-downloading audio bytes.
 */
export function generateDeterministicWaveformPeaks(
  seed: string,
  count = AUDIO_CARD_WAVEFORM_BARS,
): number[] {
  let hash = 2166136261;
  for (let i = 0; i < seed.length; i += 1) {
    hash ^= seed.charCodeAt(i);
    hash = Math.imul(hash, 16777619);
  }
  const peaks: number[] = [];
  for (let i = 0; i < count; i += 1) {
    hash ^= hash << 13;
    hash ^= hash >>> 17;
    hash ^= hash << 5;
    const random = ((hash >>> 0) % 1000) / 1000;
    const envelope = Math.sin(((i + 0.5) / count) * Math.PI) * 0.45 + 0.55;
    peaks.push(Math.max(0.18, Math.min(1, (0.22 + random * 0.78) * envelope)));
  }
  return peaks;
}

/**
 * Formats playback duration/current time as MM:SS (or H:MM:SS for >= 1 hour).
 * Returns "--:--" when duration is unknown or invalid.
 */
export function formatAudioTime(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return "--:--";
  const total = Math.floor(seconds);
  const hours = Math.floor(total / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const remainder = String(total % 60).padStart(2, "0");
  if (hours > 0) {
    return `${hours}:${String(minutes).padStart(2, "0")}:${remainder}`;
  }
  return `${String(minutes).padStart(2, "0")}:${remainder}`;
}

/**
 * Decodes real audio waveform peaks for small files (<= 8 MiB, <= 10 min).
 * Returns undefined on silent PCM, unsupported codec, abort, or limit exceeded
 * so playback itself is never impacted.
 */
export async function decodeAudioWaveformPeaks({
  barCount,
  minPeak = 0.18,
  signal,
  sourceSizeBytes,
  url,
}: {
  barCount: number;
  minPeak?: number;
  signal: AbortSignal;
  sourceSizeBytes?: number;
  url: string;
}): Promise<number[] | undefined> {
  if (
    typeof AudioContext === "undefined" ||
    typeof fetch === "undefined" ||
    !sourceSizeBytes ||
    sourceSizeBytes > MAX_AUDIO_WAVEFORM_DECODE_BYTES
  ) {
    return undefined;
  }

  let context: AudioContext | undefined;
  try {
    const response = await fetch(url, {
      credentials: "include",
      signal,
    });
    if (!response.ok || signal.aborted) return undefined;
    const bytes = await response.arrayBuffer();
    if (bytes.byteLength > MAX_AUDIO_WAVEFORM_DECODE_BYTES || signal.aborted) {
      return undefined;
    }
    context = new AudioContext();
    const decoded = await context.decodeAudioData(bytes);
    if (
      decoded.duration > MAX_AUDIO_WAVEFORM_DECODE_SECONDS ||
      signal.aborted
    ) {
      return undefined;
    }
    const channels = Array.from(
      { length: decoded.numberOfChannels },
      (_, index) => decoded.getChannelData(index),
    );
    const samples = channels[0];
    if (!samples || samples.length === 0) return undefined;

    const rawPeaks = Array.from({ length: barCount }, (_, index) => {
      const start = Math.floor((index * samples.length) / barCount);
      const end = Math.max(
        start + 1,
        Math.floor(((index + 1) * samples.length) / barCount),
      );
      let peak = 0;
      for (const channel of channels) {
        for (let sample = start; sample < end; sample += 1) {
          peak = Math.max(peak, Math.abs(channel[sample] ?? 0));
        }
      }
      return peak;
    });
    const max = Math.max(...rawPeaks, 0);
    if (max < 0.001) return undefined;
    return rawPeaks.map((peak) => Math.max(minPeak, peak / max));
  } catch {
    return undefined;
  } finally {
    if (context) void context.close();
  }
}

// Single-active audio playback lock shared across all inline audio cards and
// sidebar audio preview players so starting audio B immediately pauses audio A.
let activeAudioPause: (() => void) | null = null;

export function claimActiveAudioPlayback(pauseSelf: () => void): void {
  if (activeAudioPause && activeAudioPause !== pauseSelf) {
    const previous = activeAudioPause;
    activeAudioPause = pauseSelf;
    previous();
    return;
  }
  activeAudioPause = pauseSelf;
}

export function releaseActiveAudioPlayback(pauseSelf: () => void): void {
  if (activeAudioPause === pauseSelf) {
    activeAudioPause = null;
  }
}

export function resetActiveAudioPlaybackForTests(): void {
  activeAudioPause = null;
}
