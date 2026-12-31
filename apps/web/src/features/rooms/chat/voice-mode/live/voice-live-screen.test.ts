// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";

import {
  computeLumaDiff,
  extractLumaSignature,
  fitVisionDimensions,
  isValidVisionJpeg,
  maxVisionFrameBytes,
  shouldSendVisionFrame,
  startVoiceLiveScreenShare,
  targetVisionFrameBytes,
  visionDiffThreshold,
  visionKeyframeIntervalMs,
} from "./voice-live-screen";

function makeJpeg(size: number): Uint8Array {
  const bytes = new Uint8Array(size);
  bytes[0] = 0xff;
  bytes[1] = 0xd8;
  bytes[size - 2] = 0xff;
  bytes[size - 1] = 0xd9;
  return bytes;
}

function makeSolidRgba(value: number, pixels = 256): Uint8ClampedArray {
  const rgba = new Uint8ClampedArray(pixels * 4);
  for (let i = 0; i < pixels; i += 1) {
    rgba[i * 4] = value;
    rgba[i * 4 + 1] = value;
    rgba[i * 4 + 2] = value;
    rgba[i * 4 + 3] = 255;
  }
  return rgba;
}

function createFakeTrack() {
  const target = new EventTarget();
  let readyState: MediaStreamTrackState = "live";
  const stop = vi.fn(() => {
    readyState = "ended";
  });
  return {
    track: Object.assign(target, {
      get readyState() {
        return readyState;
      },
      stop,
    }) as unknown as MediaStreamTrack,
    stop,
    endExternally() {
      readyState = "ended";
      target.dispatchEvent(new Event("ended"));
    },
  };
}

function createFakeStream(tracks: MediaStreamTrack[]): MediaStream {
  return {
    getTracks: () => tracks,
    getVideoTracks: () => tracks,
  } as unknown as MediaStream;
}

function createHarness(options: {
  videoWidth?: number;
  videoHeight?: number;
  luma?: () => number;
  encode?: (quality: number) => Uint8Array | null;
}) {
  let width = options.videoWidth ?? 1920;
  let height = options.videoHeight ?? 1080;
  const drawCalls: Array<{ width: number; height: number }> = [];
  const encodeCalls: number[] = [];

  const video = Object.assign(new EventTarget(), {
    muted: false,
    playsInline: false,
    autoplay: false,
    srcObject: null as MediaProvider | null,
    play: vi.fn(async () => undefined),
    pause: vi.fn(),
  });
  Object.defineProperty(video, "videoWidth", {
    configurable: true,
    get: () => width,
  });
  Object.defineProperty(video, "videoHeight", {
    configurable: true,
    get: () => height,
  });

  let canvasCount = 0;
  const canvases: Array<{ width: number; height: number }> = [];
  const createCanvas = () => {
    const index = canvasCount++;
    const canvas = {
      width: 0,
      height: 0,
      getContext: vi.fn(() => {
        if (index === 0) {
          return {
            drawImage: vi.fn(
              (_src: unknown, _x: number, _y: number, w: number, h: number) => {
                drawCalls.push({ width: w, height: h });
              },
            ),
          };
        }
        return {
          drawImage: vi.fn(),
          getImageData: vi.fn(() => ({
            data: makeSolidRgba(options.luma?.() ?? 120),
          })),
        };
      }),
      toBlob: vi.fn(
        (callback: BlobCallback, _type?: string, quality?: number) => {
          const q = quality ?? 0.7;
          encodeCalls.push(q);
          const bytes = options.encode
            ? options.encode(q)
            : makeJpeg(24 * 1024);
          if (!bytes) {
            callback(null);
            return;
          }
          callback({
            arrayBuffer: async () =>
              bytes.buffer.slice(
                bytes.byteOffset,
                bytes.byteOffset + bytes.byteLength,
              ),
          } as unknown as Blob);
        },
      ),
    };
    canvases.push(canvas);
    return canvas as unknown as HTMLCanvasElement;
  };

  return {
    video,
    canvases,
    drawCalls,
    encodeCalls,
    createVideo: () => video as unknown as HTMLVideoElement,
    createCanvas,
    setVideoSize(nextW: number, nextH: number) {
      width = nextW;
      height = nextH;
    },
  };
}

afterEach(() => {
  vi.useRealTimers();
  vi.clearAllMocks();
});

describe("voice live screen helpers", () => {
  it("fits dimensions inside 640x480 with even sizes and 32x32 floor", () => {
    expect(fitVisionDimensions(1920, 1080)).toEqual({
      width: 640,
      height: 360,
    });
    expect(fitVisionDimensions(2560, 1600)).toEqual({
      width: 640,
      height: 400,
    });
    expect(fitVisionDimensions(1080, 1920)).toEqual({
      width: 270,
      height: 480,
    });
    expect(fitVisionDimensions(301, 201)).toEqual({
      width: 300,
      height: 200,
    });
    expect(fitVisionDimensions(12, 18)).toEqual({
      width: 32,
      height: 32,
    });
    expect(fitVisionDimensions(0, 0)).toEqual({
      width: 640,
      height: 480,
    });
  });

  it("computes normalized L1 grayscale diff and keyframe/diff decisions", () => {
    const dark = extractLumaSignature(makeSolidRgba(0));
    const bright = extractLumaSignature(makeSolidRgba(255));
    const slightlyBrighter = extractLumaSignature(makeSolidRgba(2));
    const clearlyChanged = extractLumaSignature(makeSolidRgba(20));

    expect(computeLumaDiff(dark, dark)).toBe(0);
    expect(computeLumaDiff(dark, bright)).toBe(1);
    expect(computeLumaDiff(dark, new Uint8Array(0))).toBe(1);
    expect(computeLumaDiff(dark, slightlyBrighter)).toBeLessThan(
      visionDiffThreshold,
    );
    expect(computeLumaDiff(dark, clearlyChanged)).toBeGreaterThanOrEqual(
      visionDiffThreshold,
    );

    // Always sends the first frame.
    expect(
      shouldSendVisionFrame({
        previousLuma: undefined,
        currentLuma: dark,
        lastSentAt: undefined,
        now: 1_000,
      }),
    ).toBe(true);

    // Skips static/near-static frames before the 5 s keyframe interval.
    expect(
      shouldSendVisionFrame({
        previousLuma: dark,
        currentLuma: slightlyBrighter,
        lastSentAt: 1_000,
        now: 1_000 + visionKeyframeIntervalMs - 1,
      }),
    ).toBe(false);

    // Forces a keyframe at >= 5 s even when completely static.
    expect(
      shouldSendVisionFrame({
        previousLuma: dark,
        currentLuma: dark,
        lastSentAt: 1_000,
        now: 1_000 + visionKeyframeIntervalMs,
      }),
    ).toBe(true);

    // Sends immediately when visual change exceeds threshold.
    expect(
      shouldSendVisionFrame({
        previousLuma: dark,
        currentLuma: clearlyChanged,
        lastSentAt: 1_000,
        now: 2_000,
      }),
    ).toBe(true);
  });

  it("validates JPEG SOI and 60 KiB LiveKit DataChannel byte ceiling", () => {
    expect(maxVisionFrameBytes).toBe(60 * 1024);
    expect(targetVisionFrameBytes).toBe(52 * 1024);
    expect(isValidVisionJpeg(makeJpeg(1024))).toBe(true);
    expect(isValidVisionJpeg(makeJpeg(maxVisionFrameBytes))).toBe(true);
    expect(isValidVisionJpeg(makeJpeg(maxVisionFrameBytes + 1))).toBe(false);
    expect(isValidVisionJpeg(new Uint8Array([0x89, 0x50, 0x4e, 0x47]))).toBe(
      false,
    );
    expect(isValidVisionJpeg(new Uint8Array([0xff, 0xd8]))).toBe(false);
  });
});

describe("startVoiceLiveScreenShare", () => {
  it("captures immediately, skips static frames until keyframe, re-encodes large JPEGs, and tears down cleanly", async () => {
    vi.useFakeTimers();
    let currentTime = 10_000;
    let currentLuma = 40;
    let encodeBehavior = (quality: number): Uint8Array =>
      quality > 0.6
        ? makeJpeg(targetVisionFrameBytes + 4 * 1024)
        : makeJpeg(32 * 1024);

    const fakeTrack = createFakeTrack();
    const stream = createFakeStream([fakeTrack.track]);
    const harness = createHarness({
      luma: () => currentLuma,
      encode: (q) => encodeBehavior(q),
    });
    const sendFrame = vi.fn();
    const onStateChange = vi.fn();
    const getDisplayMedia = vi.fn(async () => stream);

    const share = await startVoiceLiveScreenShare({
      sendFrame,
      onStateChange,
      getDisplayMedia,
      now: () => currentTime,
      createVideo: harness.createVideo,
      createCanvas: harness.createCanvas,
    });

    expect(getDisplayMedia).toHaveBeenCalledWith({
      video: {
        frameRate: { ideal: 1, max: 2 },
        width: { ideal: 1280, max: 1920 },
      },
      audio: false,
    });
    expect(share.active).toBe(true);
    expect(onStateChange).toHaveBeenCalledWith(true);

    // First frame runs immediately and re-encodes at 0.50 when 0.70 exceeds 52 KiB.
    await vi.waitFor(() => expect(sendFrame).toHaveBeenCalledTimes(1));
    expect(harness.drawCalls[0]).toEqual({ width: 640, height: 360 });
    expect(harness.encodeCalls).toEqual([0.7, 0.5]);
    expect(sendFrame.mock.calls[0]![0]).toHaveLength(32 * 1024);

    // Static frame at +1 s is skipped without invoking toBlob.
    currentTime += 1_000;
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sendFrame).toHaveBeenCalledTimes(1);
    expect(harness.encodeCalls).toEqual([0.7, 0.5]);

    // Visible change at +2 s sends a fresh frame at 0.70 when <= 52 KiB.
    encodeBehavior = () => makeJpeg(20 * 1024);
    currentLuma = 120;
    currentTime += 1_000;
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sendFrame).toHaveBeenCalledTimes(2);
    expect(harness.encodeCalls).toEqual([0.7, 0.5, 0.7]);

    // Static frames stay quiet until 5 s elapsed, then force a keyframe.
    currentTime += 4_000;
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sendFrame).toHaveBeenCalledTimes(2);
    currentTime += 1_000;
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sendFrame).toHaveBeenCalledTimes(3);

    // Oversized frame still > 60 KiB after progressive downscale is dropped without advancing dedup state.
    encodeBehavior = () => makeJpeg(maxVisionFrameBytes + 128);
    currentLuma = 240;
    currentTime += 1_000;
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sendFrame).toHaveBeenCalledTimes(3);

    // Next tick with the exact same luma immediately retries and succeeds once encoding fits <= 60 KiB.
    encodeBehavior = () => makeJpeg(24 * 1024);
    currentTime += 1_000;
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sendFrame).toHaveBeenCalledTimes(4);

    // Idempotent stop clears interval, stops tracks, detaches video, releases canvases.
    share.stop();
    share.stop();
    expect(share.active).toBe(false);
    expect(fakeTrack.stop).toHaveBeenCalledTimes(1);
    expect(harness.video.srcObject).toBeNull();
    expect(harness.canvases[0]!.width).toBe(0);
    expect(harness.canvases[0]!.height).toBe(0);
    expect(onStateChange.mock.calls).toEqual([[true], [false]]);

    // No further frames after stop.
    encodeBehavior = () => makeJpeg(16 * 1024);
    currentLuma = 10;
    currentTime += 10_000;
    await vi.advanceTimersByTimeAsync(5_000);
    expect(sendFrame).toHaveBeenCalledTimes(4);
  });

  it("progressively lowers JPEG quality and downscales 0.75x when high-detail frames exceed 60 KiB", async () => {
    vi.useFakeTimers();
    let currentTime = 1_000;
    let currentLuma = 50;
    const fakeTrack = createFakeTrack();
    const stream = createFakeStream([fakeTrack.track]);
    const harness: ReturnType<typeof createHarness> = createHarness({
      videoWidth: 1920,
      videoHeight: 1080,
      luma: () => currentLuma,
      encode: (q) => {
        // First capture fits at q=0.35 after q=0.70 and q=0.50 exceed 60 KiB.
        if (currentLuma === 50) {
          return q <= 0.35
            ? makeJpeg(48 * 1024)
            : makeJpeg(maxVisionFrameBytes + 4 * 1024);
        }
        // Second capture stays > 60 KiB at full 640x360 even at q=0.35, then fits after 0.75x downscale (480x270) at q=0.40.
        return harness.canvases[0]!.width < 640
          ? makeJpeg(42 * 1024)
          : makeJpeg(maxVisionFrameBytes + 4 * 1024);
      },
    });
    const sendFrame = vi.fn(async (_jpeg: Uint8Array) => true);

    const share = await startVoiceLiveScreenShare({
      sendFrame,
      getDisplayMedia: async () => stream,
      now: () => currentTime,
      createVideo: harness.createVideo,
      createCanvas: harness.createCanvas,
    });

    await vi.waitFor(() => expect(sendFrame).toHaveBeenCalledTimes(1));
    expect(harness.encodeCalls).toEqual([0.7, 0.5, 0.35]);
    expect(harness.drawCalls).toEqual([{ width: 640, height: 360 }]);
    expect(sendFrame.mock.calls[0]![0]).toHaveLength(48 * 1024);

    // High-detail change triggers full fallback chain through 0.75x downscale at q=0.40.
    harness.encodeCalls.length = 0;
    harness.drawCalls.length = 0;
    currentLuma = 200;
    currentTime += 1_000;
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sendFrame).toHaveBeenCalledTimes(2);
    expect(harness.encodeCalls).toEqual([0.7, 0.5, 0.35, 0.4]);
    expect(harness.drawCalls).toEqual([
      { width: 640, height: 360 },
      { width: 480, height: 270 },
    ]);
    expect(sendFrame.mock.calls[1]![0]).toHaveLength(42 * 1024);

    share.stop();
  });

  it("does not advance dedup state when sendFrame returns false or rejects so the next tick retries immediately", async () => {
    vi.useFakeTimers();
    let currentTime = 5_000;
    let currentLuma = 40;
    const fakeTrack = createFakeTrack();
    const stream = createFakeStream([fakeTrack.track]);
    const harness = createHarness({
      luma: () => currentLuma,
      encode: () => makeJpeg(20 * 1024),
    });
    const onError = vi.fn();
    const sendFrame = vi
      .fn<() => Promise<boolean>>()
      .mockResolvedValueOnce(true)
      .mockResolvedValueOnce(false)
      .mockRejectedValueOnce(new Error("PublishDataError"))
      .mockResolvedValueOnce(true);

    const share = await startVoiceLiveScreenShare({
      sendFrame,
      onError,
      getDisplayMedia: async () => stream,
      now: () => currentTime,
      createVideo: harness.createVideo,
      createCanvas: harness.createCanvas,
    });

    // Initial frame succeeds and establishes baseline luma = 40.
    await vi.waitFor(() => expect(sendFrame).toHaveBeenCalledTimes(1));

    // Screen changes to luma = 180; sendFrame returns false (e.g. in-flight backpressure drop).
    currentLuma = 180;
    currentTime += 1_000;
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sendFrame).toHaveBeenCalledTimes(2);

    // Next tick (+1 s, luma unchanged at 180, well under 5 s keyframe) retries and hits rejection.
    currentTime += 1_000;
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sendFrame).toHaveBeenCalledTimes(3);
    expect(onError).toHaveBeenCalledTimes(1);

    // Next tick (+1 s, luma still 180) retries again and succeeds.
    currentTime += 1_000;
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sendFrame).toHaveBeenCalledTimes(4);

    // Now dedup state advanced to 180, so the next static tick is skipped.
    currentTime += 1_000;
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sendFrame).toHaveBeenCalledTimes(4);

    share.stop();
  });

  it("stops cleanly and notifies UI when the OS/browser ends the screen track", async () => {
    vi.useFakeTimers();
    const fakeTrack = createFakeTrack();
    const stream = createFakeStream([fakeTrack.track]);
    const harness = createHarness({});
    const sendFrame = vi.fn();
    const onStateChange = vi.fn();

    const share = await startVoiceLiveScreenShare({
      sendFrame,
      onStateChange,
      getDisplayMedia: async () => stream,
      createVideo: harness.createVideo,
      createCanvas: harness.createCanvas,
    });
    expect(share.active).toBe(true);

    fakeTrack.endExternally();
    expect(share.active).toBe(false);
    expect(fakeTrack.stop).toHaveBeenCalledTimes(1);
    expect(harness.video.srcObject).toBeNull();
    expect(onStateChange.mock.calls).toEqual([[true], [false]]);
  });

  it("stops acquired tracks if canvas initialization fails", async () => {
    const fakeTrack = createFakeTrack();
    const stream = createFakeStream([fakeTrack.track]);
    const onStateChange = vi.fn();

    await expect(
      startVoiceLiveScreenShare({
        sendFrame: vi.fn(),
        onStateChange,
        getDisplayMedia: async () => stream,
        createCanvas: () =>
          ({
            width: 0,
            height: 0,
            getContext: () => null,
          }) as unknown as HTMLCanvasElement,
      }),
    ).rejects.toThrow("2D canvas context unavailable");

    expect(fakeTrack.stop).toHaveBeenCalledTimes(1);
    expect(onStateChange).toHaveBeenCalledWith(false);
  });
});
