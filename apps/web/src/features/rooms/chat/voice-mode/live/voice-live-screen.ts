export const voiceLiveVisionTopic = "linger.voice.live.vision";
/**
 * Ceiling below livekit-client's 64,000-byte DEFAULT_MAX_MESSAGE_SIZE
 * (including protobuf framing) so publishData never rejects for packet size.
 */
export const maxVisionFrameBytes = 60 * 1024;
/** Target JPEG ceiling before stepping down quality. */
export const targetVisionFrameBytes = 52 * 1024;
export const visionMaxWidth = 640;
export const visionMaxHeight = 480;
export const visionCaptureIntervalMs = 1_000;
export const visionKeyframeIntervalMs = 5_000;
export const visionDiffThreshold = 0.015;

const minVisionDimension = 32;
const diffSampleSize = 16;
const initialJpegQuality = 0.7;
const fallbackJpegQuality = 0.5;
const lowJpegQuality = 0.35;
const downscaleFactor = 0.75;
const downscaleJpegQuality = 0.4;
const metadataReadyTimeoutMs = 2_000;

export interface VoiceLiveScreenDimensions {
  readonly width: number;
  readonly height: number;
}

export interface VoiceLiveScreenShare {
  readonly active: boolean;
  stop(): void;
}

export interface ShouldSendVisionFrameInput {
  readonly previousLuma: Uint8Array | undefined;
  readonly currentLuma: Uint8Array;
  readonly lastSentAt: number | undefined;
  readonly now: number;
  readonly diffThreshold?: number;
  readonly keyframeIntervalMs?: number;
}

export interface StartVoiceLiveScreenShareOptions {
  readonly sendFrame: (jpeg: Uint8Array) => boolean | Promise<boolean> | void;
  readonly onStateChange?: (active: boolean) => void;
  readonly onError?: (error: unknown) => void;
  readonly getDisplayMedia?: (
    constraints: DisplayMediaStreamOptions,
  ) => Promise<MediaStream>;
  readonly intervalMs?: number;
  readonly keyframeIntervalMs?: number;
  readonly diffThreshold?: number;
  readonly maxWidth?: number;
  readonly maxHeight?: number;
  readonly now?: () => number;
  readonly createVideo?: () => HTMLVideoElement;
  readonly createCanvas?: () => HTMLCanvasElement;
}

function evenFloor(value: number): number {
  return Math.floor(value / 2) * 2;
}

/** Validates a non-empty JPEG payload within the vision DataChannel ceiling. */
export function isValidVisionJpeg(jpeg: Uint8Array): boolean {
  return (
    jpeg.byteLength >= 4 &&
    jpeg.byteLength <= maxVisionFrameBytes &&
    jpeg[0] === 0xff &&
    jpeg[1] === 0xd8
  );
}

/**
 * Computes aspect-preserving even dimensions that fit inside
 * `maxWidth x maxHeight` while keeping a minimum of 32x32.
 */
export function fitVisionDimensions(
  sourceWidth: number,
  sourceHeight: number,
  maxWidth = visionMaxWidth,
  maxHeight = visionMaxHeight,
): VoiceLiveScreenDimensions {
  const boundW = Math.max(
    minVisionDimension,
    evenFloor(
      Number.isFinite(maxWidth) && maxWidth > 0 ? maxWidth : visionMaxWidth,
    ),
  );
  const boundH = Math.max(
    minVisionDimension,
    evenFloor(
      Number.isFinite(maxHeight) && maxHeight > 0 ? maxHeight : visionMaxHeight,
    ),
  );
  if (
    !Number.isFinite(sourceWidth) ||
    !Number.isFinite(sourceHeight) ||
    sourceWidth <= 0 ||
    sourceHeight <= 0
  ) {
    return { width: boundW, height: boundH };
  }
  const scale = Math.min(1, boundW / sourceWidth, boundH / sourceHeight);
  const width = Math.min(
    boundW,
    Math.max(minVisionDimension, evenFloor(sourceWidth * scale)),
  );
  const height = Math.min(
    boundH,
    Math.max(minVisionDimension, evenFloor(sourceHeight * scale)),
  );
  return { width, height };
}

/** Converts packed RGBA pixels into a compact 8-bit BT.601 grayscale buffer. */
export function extractLumaSignature(rgba: Uint8ClampedArray): Uint8Array {
  const pixels = Math.floor(rgba.length / 4);
  const luma = new Uint8Array(pixels);
  for (let i = 0; i < pixels; i += 1) {
    const offset = i * 4;
    luma[i] =
      (77 * rgba[offset]! + 150 * rgba[offset + 1]! + 29 * rgba[offset + 2]!) >>
      8;
  }
  return luma;
}

/** Mean absolute L1 difference in [0, 1] between two grayscale signatures. */
export function computeLumaDiff(
  previous: Uint8Array,
  current: Uint8Array,
): number {
  if (previous.length === 0 || previous.length !== current.length) return 1;
  let sum = 0;
  for (let i = 0; i < previous.length; i += 1) {
    sum += Math.abs(previous[i]! - current[i]!);
  }
  return sum / (previous.length * 255);
}

/**
 * Decides whether a captured frame should be JPEG-encoded and sent: always
 * sends the first frame, forces a periodic keyframe even when static, and
 * otherwise requires sufficient grayscale change.
 */
export function shouldSendVisionFrame(
  input: ShouldSendVisionFrameInput,
): boolean {
  const threshold = input.diffThreshold ?? visionDiffThreshold;
  const keyframeInterval = input.keyframeIntervalMs ?? visionKeyframeIntervalMs;
  if (input.previousLuma === undefined || input.lastSentAt === undefined) {
    return true;
  }
  if (input.now - input.lastSentAt >= keyframeInterval) {
    return true;
  }
  return computeLumaDiff(input.previousLuma, input.currentLuma) >= threshold;
}

async function blobToUint8Array(blob: Blob): Promise<Uint8Array> {
  if (typeof blob.arrayBuffer === "function") {
    return new Uint8Array(await blob.arrayBuffer());
  }
  return new Uint8Array(await new Response(blob).arrayBuffer());
}

function encodeCanvasJpeg(
  canvas: HTMLCanvasElement,
  quality: number,
): Promise<Uint8Array | undefined> {
  return new Promise((resolve) => {
    canvas.toBlob(
      (blob) => {
        if (!blob) {
          resolve(undefined);
          return;
        }
        void blobToUint8Array(blob).then(
          (bytes) => resolve(bytes),
          () => resolve(undefined),
        );
      },
      "image/jpeg",
      quality,
    );
  });
}

function stopMediaStreamTracks(
  stream: MediaStream,
  endedListener?: () => void,
): void {
  for (const track of stream.getTracks()) {
    if (endedListener) track.removeEventListener("ended", endedListener);
    try {
      track.stop();
    } catch {
      // Ignore already-stopped track errors during cleanup.
    }
  }
}

function waitForVideoMetadata(
  video: HTMLVideoElement,
  isStopped: () => boolean,
  registerAbort: (abort: () => void) => () => void,
): Promise<void> {
  if (isStopped() || (video.videoWidth > 0 && video.videoHeight > 0)) {
    return Promise.resolve();
  }
  return new Promise((resolve) => {
    let settled = false;
    const timer = setTimeout(() => finish(), metadataReadyTimeoutMs);
    const unregisterAbort = registerAbort(() => finish());
    const finish = () => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      unregisterAbort();
      video.removeEventListener("loadedmetadata", finish);
      video.removeEventListener("loadeddata", finish);
      resolve();
    };
    video.addEventListener("loadedmetadata", finish, { once: true });
    video.addEventListener("loadeddata", finish, { once: true });
  });
}

/**
 * Captures the user's chosen screen or window at 1 fps, skips unchanged static
 * frames between 5 s keyframes, encodes compact JPEGs sized for reliable
 * LiveKit DataChannel delivery, and stops all tracks immediately on teardown
 * or when the OS/browser "Stop sharing" control ends the track.
 */
export async function startVoiceLiveScreenShare(
  options: StartVoiceLiveScreenShareOptions,
): Promise<VoiceLiveScreenShare> {
  const requestDisplayMedia =
    options.getDisplayMedia ??
    (typeof navigator !== "undefined" &&
    typeof navigator.mediaDevices?.getDisplayMedia === "function"
      ? (constraints: DisplayMediaStreamOptions) =>
          navigator.mediaDevices.getDisplayMedia(constraints)
      : undefined);
  if (!requestDisplayMedia) {
    throw new Error("Screen sharing is not supported in this environment.");
  }

  const stream = await requestDisplayMedia({
    video: {
      frameRate: { ideal: 1, max: 2 },
      width: { ideal: 1280, max: 1920 },
    },
    audio: false,
  });

  const videoTracks = stream.getVideoTracks();
  if (videoTracks.length === 0) {
    stopMediaStreamTracks(stream);
    throw new Error("No screen video track available.");
  }

  const createVideo =
    options.createVideo ?? (() => document.createElement("video"));
  const createCanvas =
    options.createCanvas ?? (() => document.createElement("canvas"));
  const now = options.now ?? (() => Date.now());
  const intervalMs = options.intervalMs ?? visionCaptureIntervalMs;
  const keyframeIntervalMs =
    options.keyframeIntervalMs ?? visionKeyframeIntervalMs;
  const diffThreshold = options.diffThreshold ?? visionDiffThreshold;
  const maxWidth = options.maxWidth ?? visionMaxWidth;
  const maxHeight = options.maxHeight ?? visionMaxHeight;

  const video = createVideo();
  video.muted = true;
  video.playsInline = true;
  video.autoplay = true;

  const frameCanvas = createCanvas();
  const diffCanvas = createCanvas();
  diffCanvas.width = diffSampleSize;
  diffCanvas.height = diffSampleSize;

  let active = true;
  let capturing = false;
  let timer: ReturnType<typeof setInterval> | undefined;
  let lastLuma: Uint8Array | undefined;
  let lastSentAt: number | undefined;
  const abortWaiters = new Set<() => void>();

  const stop = () => {
    if (!active) return;
    active = false;
    if (timer !== undefined) {
      clearInterval(timer);
      timer = undefined;
    }
    for (const waiter of abortWaiters) waiter();
    abortWaiters.clear();
    stopMediaStreamTracks(stream, stop);
    try {
      video.pause?.();
    } catch {
      // Ignore pause errors in minimal media environments.
    }
    video.srcObject = null;
    frameCanvas.width = 0;
    frameCanvas.height = 0;
    diffCanvas.width = 0;
    diffCanvas.height = 0;
    lastLuma = undefined;
    options.onStateChange?.(false);
  };

  for (const track of stream.getTracks()) {
    track.addEventListener("ended", stop, { once: true });
  }

  try {
    const frameCtx = frameCanvas.getContext("2d");
    const diffCtx = diffCanvas.getContext("2d", { willReadFrequently: true });
    if (!frameCtx || !diffCtx) {
      throw new Error("2D canvas context unavailable for screen sharing.");
    }

    video.srcObject = stream;
    try {
      void Promise.resolve(video.play?.()).catch(() => undefined);
    } catch {
      // Detached media playback may reject in non-DOM test environments.
    }

    await waitForVideoMetadata(
      video,
      () => !active,
      (waiter) => {
        abortWaiters.add(waiter);
        return () => {
          abortWaiters.delete(waiter);
        };
      },
    );

    if (
      !active ||
      stream.getVideoTracks().every((track) => track.readyState === "ended")
    ) {
      stop();
      return {
        get active() {
          return active;
        },
        stop,
      };
    }

    const captureFrame = async () => {
      if (!active || capturing) return;
      if (
        stream.getVideoTracks().every((track) => track.readyState === "ended")
      ) {
        stop();
        return;
      }
      const sourceWidth = video.videoWidth;
      const sourceHeight = video.videoHeight;
      if (sourceWidth <= 0 || sourceHeight <= 0) return;

      capturing = true;
      try {
        const { width, height } = fitVisionDimensions(
          sourceWidth,
          sourceHeight,
          maxWidth,
          maxHeight,
        );
        if (frameCanvas.width !== width) frameCanvas.width = width;
        if (frameCanvas.height !== height) frameCanvas.height = height;
        frameCtx.drawImage(video, 0, 0, width, height);

        if (diffCanvas.width !== diffSampleSize) {
          diffCanvas.width = diffSampleSize;
        }
        if (diffCanvas.height !== diffSampleSize) {
          diffCanvas.height = diffSampleSize;
        }
        diffCtx.drawImage(frameCanvas, 0, 0, diffSampleSize, diffSampleSize);
        const imageData = diffCtx.getImageData(
          0,
          0,
          diffSampleSize,
          diffSampleSize,
        );
        const currentLuma = extractLumaSignature(imageData.data);
        const timestamp = now();
        if (
          !shouldSendVisionFrame({
            previousLuma: lastLuma,
            currentLuma,
            lastSentAt,
            now: timestamp,
            diffThreshold,
            keyframeIntervalMs,
          })
        ) {
          return;
        }

        let jpeg = await encodeCanvasJpeg(frameCanvas, initialJpegQuality);
        if (!active) return;
        if (jpeg && jpeg.byteLength > targetVisionFrameBytes) {
          jpeg = await encodeCanvasJpeg(frameCanvas, fallbackJpegQuality);
          if (!active) return;
        }
        if (jpeg && jpeg.byteLength > maxVisionFrameBytes) {
          jpeg = await encodeCanvasJpeg(frameCanvas, lowJpegQuality);
          if (!active) return;
        }
        if (jpeg && jpeg.byteLength > maxVisionFrameBytes) {
          const scaledWidth = Math.max(
            minVisionDimension,
            evenFloor(width * downscaleFactor),
          );
          const scaledHeight = Math.max(
            minVisionDimension,
            evenFloor(height * downscaleFactor),
          );
          frameCanvas.width = scaledWidth;
          frameCanvas.height = scaledHeight;
          frameCtx.drawImage(video, 0, 0, scaledWidth, scaledHeight);
          jpeg = await encodeCanvasJpeg(frameCanvas, downscaleJpegQuality);
          if (!active) return;
        }
        if (!jpeg || !isValidVisionJpeg(jpeg)) return;

        const sent = await options.sendFrame(jpeg);
        if (!active || sent === false) return;
        lastLuma = currentLuma;
        lastSentAt = timestamp;
      } catch (error) {
        if (active) options.onError?.(error);
      } finally {
        capturing = false;
      }
    };

    options.onStateChange?.(true);
    void captureFrame();
    timer = setInterval(() => {
      void captureFrame();
    }, intervalMs);

    return {
      get active() {
        return active;
      },
      stop,
    };
  } catch (error) {
    stop();
    throw error;
  }
}
