import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { TeamHubRuntimeProvider } from "@/features/teamhub/teamhub-runtime";
import { createDocumentTestRuntime } from "@/test/document-scenarios";

import { AudioPreviewPlayer } from "./audio-preview-player";
import {
  AUDIO_CARD_WAVEFORM_BARS,
  formatAudioTime,
  generateDeterministicWaveformPeaks,
  MAX_AUDIO_WAVEFORM_DECODE_BYTES,
  resetActiveAudioPlaybackForTests,
} from "./audio-waveform";
import type { DesktopArtifactFileActions } from "./desktop-artifact-files";
import { MessageAudioCard } from "./message-audio-card";
import { IDLE_FILE_DOWNLOAD_STATE } from "./use-file-download";

function createDesktopActions(
  overrides: Partial<DesktopArtifactFileActions> = {},
): DesktopArtifactFileActions {
  return {
    actionError: null,
    blockedExecutable: false,
    dismissError: vi.fn(),
    downloadCopy: vi.fn(),
    downloadFile: vi.fn(),
    downloadState: IDLE_FILE_DOWNLOAD_STATE,
    downloaded: false,
    feedbackToast: null,
    openWithDefaultApp: vi.fn(),
    openingDefault: false,
    revealInFolder: vi.fn(),
    revealKind: "finder",
    revealLabel: "Show in Finder",
    revealing: false,
    ...overrides,
  };
}

function setMediaMetric(
  element: HTMLAudioElement,
  property: "duration" | "readyState",
  value: number,
) {
  Object.defineProperty(element, property, {
    configurable: true,
    value,
  });
}

function mockTrackRect(slider: HTMLElement, width = 200, left = 10) {
  vi.spyOn(slider, "getBoundingClientRect").mockReturnValue({
    bottom: 26,
    height: 26,
    left,
    right: left + width,
    toJSON: () => ({}),
    top: 0,
    width,
    x: left,
    y: 0,
  });
}

afterEach(() => {
  resetActiveAudioPlaybackForTests();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("audio-waveform helpers", () => {
  it("generates deterministic normalized 34-bar peaks for a given seed", () => {
    const first = generateDeterministicWaveformPeaks("doc-1:demo.mp3:1024");
    const second = generateDeterministicWaveformPeaks("doc-1:demo.mp3:1024");
    const other = generateDeterministicWaveformPeaks("doc-2:other.mp3:1024");

    expect(first).toHaveLength(AUDIO_CARD_WAVEFORM_BARS);
    expect(first).toEqual(second);
    expect(first).not.toEqual(other);
    for (const peak of first) {
      expect(peak).toBeGreaterThanOrEqual(0.18);
      expect(peak).toBeLessThanOrEqual(1);
    }
  });

  it("formats durations in MM:SS and H:MM:SS with invalid fallback", () => {
    expect(formatAudioTime(Number.NaN)).toBe("--:--");
    expect(formatAudioTime(-1)).toBe("--:--");
    expect(formatAudioTime(0)).toBe("00:00");
    expect(formatAudioTime(65.9)).toBe("01:05");
    expect(formatAudioTime(3661)).toBe("1:01:01");
  });
});

describe("MessageAudioCard", () => {
  it("renders idle metadata without fetching audio bytes and transitions loading -> playing -> pause -> ended", async () => {
    const fetchSpy = vi.fn();
    vi.stubGlobal("fetch", fetchSpy);

    const { container } = render(
      <MessageAudioCard
        detail="MP3 · 4.2 MB"
        documentId="doc-audio-1"
        filename="weekly-sync.mp3"
        mediaType="audio/mpeg"
        sizeBytes={4 * 1024 * 1024}
        src="https://example.test/weekly-sync.mp3"
      />,
    );

    const card = container.querySelector("[data-message-audio-card]")!;
    const audio = container.querySelector("audio")!;
    expect(card).toHaveAttribute("data-audio-state", "idle");
    expect(audio).toHaveAttribute("preload", "metadata");
    expect(container.querySelectorAll(".card-audio-wave-bar")).toHaveLength(
      AUDIO_CARD_WAVEFORM_BARS,
    );
    expect(screen.getByText("--:--")).toBeVisible();
    expect(fetchSpy).not.toHaveBeenCalled();

    setMediaMetric(audio, "duration", 105);
    setMediaMetric(audio, "readyState", 1);
    fireEvent.loadedMetadata(audio);
    expect(screen.getByText("01:45")).toBeVisible();

    let resolvePlay!: () => void;
    const playSpy = vi.spyOn(audio, "play").mockImplementation(
      () =>
        new Promise<void>((resolve) => {
          resolvePlay = resolve;
        }),
    );
    const pauseSpy = vi.spyOn(audio, "pause").mockImplementation(() => {});

    fireEvent.click(screen.getByRole("button", { name: "Play" }));
    expect(playSpy).toHaveBeenCalledOnce();
    expect(card).toHaveAttribute("data-audio-state", "loading");
    expect(screen.getByText("Loading...")).toBeVisible();

    await act(async () => {
      resolvePlay();
    });
    expect(card).toHaveAttribute("data-audio-state", "playing");
    expect(card).toHaveClass("is-playing");
    expect(screen.getByRole("button", { name: "Pause" })).toBeVisible();

    // Pause returns cleanly to idle.
    Object.defineProperty(audio, "paused", {
      configurable: true,
      value: false,
    });
    fireEvent.click(screen.getByRole("button", { name: "Pause" }));
    expect(pauseSpy).toHaveBeenCalledOnce();
    expect(card).toHaveAttribute("data-audio-state", "idle");

    // Playing then receiving `ended` resets playback position and state.
    playSpy.mockResolvedValueOnce(undefined);
    fireEvent.click(screen.getByRole("button", { name: "Play" }));
    await waitFor(() =>
      expect(card).toHaveAttribute("data-audio-state", "playing"),
    );
    audio.currentTime = 42;
    fireEvent.timeUpdate(audio);
    fireEvent.ended(audio);
    expect(card).toHaveAttribute("data-audio-state", "idle");
    expect(screen.getByText("01:45")).toBeVisible();
  });

  it("shows download-only error copy on Web and default-app error copy on Desktop", () => {
    const webView = render(
      <MessageAudioCard
        detail="OGG · 1.2 MB"
        filename="voice-note.ogg"
        mediaType="audio/ogg"
        src="https://example.test/voice-note.ogg"
      />,
    );

    const webAudio = webView.container.querySelector("audio")!;
    fireEvent.error(webAudio);
    const webAlert = screen.getByRole("alert");
    expect(webAlert).toHaveTextContent(
      "Unable to play inline · Download to play locally",
    );
    expect(webAlert.textContent).not.toContain("default app");
    expect(screen.getByRole("button", { name: "Play" })).toBeDisabled();
    webView.unmount();

    const desktopView = render(
      <MessageAudioCard
        desktopActions={createDesktopActions()}
        detail="OGG · 1.2 MB"
        filename="voice-note.ogg"
        mediaType="audio/ogg"
        src="https://example.test/voice-note.ogg"
      />,
    );
    const desktopAudio = desktopView.container.querySelector("audio")!;
    fireEvent.error(desktopAudio);
    expect(screen.getByRole("alert")).toHaveTextContent(
      "Unable to play inline · Download or open with default app",
    );
  });

  it("enforces global single-active playback across multiple audio cards", async () => {
    const { container } = render(
      <>
        <MessageAudioCard
          detail="MP3 · 1 MB"
          documentId="doc-a"
          filename="first.mp3"
          mediaType="audio/mpeg"
          src="https://example.test/first.mp3"
        />
        <MessageAudioCard
          detail="MP3 · 1 MB"
          documentId="doc-b"
          filename="second.mp3"
          mediaType="audio/mpeg"
          src="https://example.test/second.mp3"
        />
      </>,
    );

    const cards = container.querySelectorAll("[data-message-audio-card]");
    const audioA = cards[0]!.querySelector("audio")!;
    const audioB = cards[1]!.querySelector("audio")!;
    let pausedA = true;
    Object.defineProperty(audioA, "paused", {
      configurable: true,
      get: () => pausedA,
    });
    vi.spyOn(audioA, "play").mockImplementation(async () => {
      pausedA = false;
    });
    const pauseASpy = vi.spyOn(audioA, "pause").mockImplementation(() => {
      pausedA = true;
    });
    vi.spyOn(audioB, "play").mockResolvedValue(undefined);

    const playButtons = screen.getAllByRole("button", { name: "Play" });
    fireEvent.click(playButtons[0]!);
    await waitFor(() =>
      expect(cards[0]).toHaveAttribute("data-audio-state", "playing"),
    );

    fireEvent.click(playButtons[1]!);
    await waitFor(() =>
      expect(cards[1]).toHaveAttribute("data-audio-state", "playing"),
    );
    expect(pauseASpy).toHaveBeenCalledOnce();
    expect(cards[0]).toHaveAttribute("data-audio-state", "idle");
  });

  it("supports left-button pointer scrubbing and keyboard seeking", () => {
    const { container } = render(
      <MessageAudioCard
        detail="MP3 · 2 MB"
        filename="podcast.mp3"
        mediaType="audio/mpeg"
        src="https://example.test/podcast.mp3"
      />,
    );

    const audio = container.querySelector("audio")!;
    setMediaMetric(audio, "duration", 100);
    fireEvent.loadedMetadata(audio);

    const slider = screen.getByRole("slider", {
      name: "podcast.mp3 playback progress",
    });
    mockTrackRect(slider, 200, 10);

    fireEvent.pointerDown(slider, { button: 0, clientX: 110, pointerId: 1 });
    expect(audio.currentTime).toBeCloseTo(50, 1);

    fireEvent.pointerMove(slider, { clientX: 160, pointerId: 1 });
    expect(slider).toHaveAttribute("aria-valuenow", "75");

    fireEvent.pointerUp(slider, { clientX: 160, pointerId: 1 });
    expect(audio.currentTime).toBeCloseTo(75, 1);

    fireEvent.keyDown(slider, { key: "ArrowRight" });
    expect(audio.currentTime).toBeCloseTo(80, 1);
    fireEvent.keyDown(slider, { key: "ArrowLeft" });
    expect(audio.currentTime).toBeCloseTo(75, 1);
    fireEvent.keyDown(slider, { key: "Home" });
    expect(audio.currentTime).toBe(0);
    fireEvent.keyDown(slider, { key: "End" });
    expect(audio.currentTime).toBe(100);
  });

  it("ignores right-click on the waveform slider without seeking, wedging scrubbing, or blocking window pointerdown", () => {
    const windowPointerDown = vi.fn();
    window.addEventListener("pointerdown", windowPointerDown);
    try {
      const { container } = render(
        <MessageAudioCard
          desktopActions={createDesktopActions()}
          detail="MP3 · 2 MB"
          filename="podcast.mp3"
          mediaType="audio/mpeg"
          src="https://example.test/podcast.mp3"
        />,
      );

      const audio = container.querySelector("audio")!;
      setMediaMetric(audio, "duration", 120);
      fireEvent.loadedMetadata(audio);
      audio.currentTime = 15;
      fireEvent.timeUpdate(audio);

      const slider = screen.getByRole("slider", {
        name: "podcast.mp3 playback progress",
      });
      mockTrackRect(slider, 200, 0);
      const captureSpy = vi.fn();
      Object.defineProperty(slider, "setPointerCapture", {
        configurable: true,
        value: captureSpy,
      });

      fireEvent.pointerDown(slider, { button: 2, clientX: 150, pointerId: 7 });
      expect(captureSpy).not.toHaveBeenCalled();
      expect(audio.currentTime).toBe(15);
      expect(windowPointerDown).toHaveBeenCalledOnce();

      // Confirm scrubbingRef was NOT wedged: subsequent timeUpdate events
      // still advance the slider normally.
      audio.currentTime = 42;
      fireEvent.timeUpdate(audio);
      expect(slider).toHaveAttribute("aria-valuenow", "42");
    } finally {
      window.removeEventListener("pointerdown", windowPointerDown);
    }
  });

  it("starts queued playback once when URL resolves and ignores VBR durationchange for both play() and waveform decode", async () => {
    const runtime = createDocumentTestRuntime();
    let resolveLocation!: (location: {
      dispose: () => void;
      url: string;
    }) => void;
    vi.spyOn(
      runtime.client,
      "getDocumentVersionContentLocation",
    ).mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveLocation = resolve;
        }),
    );

    const fetchCalls: AbortSignal[] = [];
    let resolveFetch!: (response: {
      arrayBuffer: () => Promise<ArrayBuffer>;
      ok: boolean;
    }) => void;
    vi.stubGlobal(
      "fetch",
      vi.fn((_url: string, init?: RequestInit) => {
        if (init?.signal) fetchCalls.push(init.signal);
        return new Promise((resolve) => {
          resolveFetch = resolve;
        });
      }),
    );
    vi.stubGlobal(
      "AudioContext",
      class {
        close = vi.fn().mockResolvedValue(undefined);
        decodeAudioData = vi.fn().mockResolvedValue({
          duration: 42,
          getChannelData: () => new Float32Array([0.2, 0.9, 0.4, 0.7]),
          numberOfChannels: 1,
        });
      },
    );

    const { container } = render(
      <TeamHubRuntimeProvider runtime={runtime}>
        <MessageAudioCard
          detail="MP3 · 2.4 MB"
          documentId="doc-vbr"
          filename="vbr-track.mp3"
          mediaType="audio/mpeg"
          sizeBytes={2 * 1024 * 1024}
          versionId="ver-vbr-1"
        />
      </TeamHubRuntimeProvider>,
    );

    const card = container.querySelector("[data-message-audio-card]")!;
    const audio = container.querySelector("audio")!;
    const playSpy = vi.spyOn(audio, "play").mockResolvedValue(undefined);

    // User clicks Play before URL resolves.
    fireEvent.click(screen.getByRole("button", { name: "Play" }));
    expect(card).toHaveAttribute("data-audio-state", "loading");
    expect(playSpy).not.toHaveBeenCalled();

    // URL resolves -> starts playback exactly once.
    await act(async () => {
      resolveLocation({
        dispose: vi.fn(),
        url: "https://example.test/vbr-track.mp3",
      });
    });
    await waitFor(() =>
      expect(card).toHaveAttribute("data-audio-state", "playing"),
    );
    expect(playSpy).toHaveBeenCalledOnce();

    // Initial metadata triggers a single waveform decode fetch.
    setMediaMetric(audio, "duration", 42.1);
    fireEvent.loadedMetadata(audio);
    await waitFor(() => expect(fetchCalls).toHaveLength(1));

    // VBR duration refinements while playing must NOT re-invoke play(),
    // flash loading, or abort/restart the in-flight waveform fetch.
    setMediaMetric(audio, "duration", 42.6);
    fireEvent.durationChange(audio);
    setMediaMetric(audio, "duration", 43.2);
    fireEvent.durationChange(audio);

    expect(playSpy).toHaveBeenCalledOnce();
    expect(card).toHaveAttribute("data-audio-state", "playing");
    expect(fetchCalls).toHaveLength(1);
    expect(fetchCalls[0]!.aborted).toBe(false);

    await act(async () => {
      resolveFetch({
        arrayBuffer: async () => new ArrayBuffer(16),
        ok: true,
      });
    });
    expect(fetchCalls).toHaveLength(1);
  });

  it("clears loading cleanly on terminal AbortError and does not let stale AbortError clobber a newer play attempt", async () => {
    const { container } = render(
      <MessageAudioCard
        detail="MP3 · 1 MB"
        filename="abort-test.mp3"
        mediaType="audio/mpeg"
        src="https://example.test/abort-test.mp3"
      />,
    );

    const card = container.querySelector("[data-message-audio-card]")!;
    const audio = container.querySelector("audio")!;
    setMediaMetric(audio, "readyState", 1);

    // Terminal AbortError resets loading -> idle without entering error state.
    vi.spyOn(audio, "play").mockRejectedValueOnce(
      new DOMException("The play() request was interrupted.", "AbortError"),
    );
    fireEvent.click(screen.getByRole("button", { name: "Play" }));
    await waitFor(() =>
      expect(card).toHaveAttribute("data-audio-state", "idle"),
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    // Rapid Play #1 -> Pause -> Play #2 where Play #1 rejects late with AbortError.
    let rejectFirst!: (reason: unknown) => void;
    vi.spyOn(audio, "play")
      .mockImplementationOnce(
        () =>
          new Promise<void>((_resolve, reject) => {
            rejectFirst = reject;
          }),
      )
      .mockResolvedValueOnce(undefined);
    vi.spyOn(audio, "pause").mockImplementation(() => {});

    fireEvent.click(screen.getByRole("button", { name: "Play" }));
    expect(card).toHaveAttribute("data-audio-state", "loading");
    fireEvent.click(screen.getByRole("button", { name: "Buffering" }));
    expect(card).toHaveAttribute("data-audio-state", "idle");

    fireEvent.click(screen.getByRole("button", { name: "Play" }));
    await waitFor(() =>
      expect(card).toHaveAttribute("data-audio-state", "playing"),
    );

    await act(async () => {
      rejectFirst(new DOMException("Aborted", "AbortError"));
    });
    expect(card).toHaveAttribute("data-audio-state", "playing");
  });

  it("keeps deterministic fallback peaks on silent PCM without re-fetching, and skips decode above 8 MiB", async () => {
    const fetchSpy = vi.fn().mockResolvedValue({
      arrayBuffer: async () => new ArrayBuffer(16),
      ok: true,
    });
    vi.stubGlobal("fetch", fetchSpy);
    vi.stubGlobal(
      "AudioContext",
      class {
        close = vi.fn().mockResolvedValue(undefined);
        decodeAudioData = vi.fn().mockResolvedValue({
          duration: 12,
          getChannelData: () => new Float32Array([0, 0, 0, 0]),
          numberOfChannels: 1,
        });
      },
    );

    const { container, rerender } = render(
      <MessageAudioCard
        detail="WAV · 1 MB"
        documentId="doc-silent"
        filename="silent.wav"
        mediaType="audio/wav"
        sizeBytes={1024 * 1024}
        src="https://example.test/silent.wav"
      />,
    );

    const audio = container.querySelector("audio")!;
    vi.spyOn(audio, "play").mockResolvedValue(undefined);
    setMediaMetric(audio, "duration", 12);
    fireEvent.loadedMetadata(audio);
    fireEvent.click(screen.getByRole("button", { name: "Play" }));
    await waitFor(() => expect(fetchSpy).toHaveBeenCalledOnce());

    // Subsequent durationchange must not re-fetch after settled silent decode.
    setMediaMetric(audio, "duration", 12.2);
    fireEvent.durationChange(audio);
    await new Promise((resolve) => setTimeout(resolve, 10));
    expect(fetchSpy).toHaveBeenCalledOnce();

    // Waveform heights remain varied (fallback peaks preserved).
    const heights = new Set(
      Array.from(
        container.querySelectorAll<HTMLElement>(".card-audio-wave-bar"),
      ).map((bar) => bar.style.height),
    );
    expect(heights.size).toBeGreaterThan(3);

    // Oversized audio (> 8 MiB) never attempts waveform fetch.
    fetchSpy.mockClear();
    rerender(
      <MessageAudioCard
        detail="WAV · 12 MB"
        documentId="doc-large"
        filename="large.wav"
        mediaType="audio/wav"
        sizeBytes={MAX_AUDIO_WAVEFORM_DECODE_BYTES + 1024}
        src="https://example.test/large.wav"
      />,
    );
    const largeAudio = container.querySelector("audio")!;
    vi.spyOn(largeAudio, "play").mockResolvedValue(undefined);
    setMediaMetric(largeAudio, "duration", 30);
    fireEvent.loadedMetadata(largeAudio);
    fireEvent.click(screen.getByRole("button", { name: "Play" }));
    await waitFor(() =>
      expect(
        container.querySelector("[data-message-audio-card]"),
      ).toHaveAttribute("data-audio-state", "playing"),
    );
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it("wires Desktop horizontal actions, downloaded badge, sidebar open, and right-click context menu", () => {
    const onOpen = vi.fn();
    const desktopActions = createDesktopActions({ downloaded: true });
    const { container } = render(
      <MessageAudioCard
        desktopActions={desktopActions}
        detail="M4A · 3.1 MB"
        filename="meeting.m4a"
        mediaType="audio/mp4"
        onOpen={onOpen}
        src="https://example.test/meeting.m4a"
      />,
    );

    expect(
      container.querySelector(".card-file-float-actions.is-row"),
    ).not.toBeNull();
    expect(screen.getByText("Downloaded")).toBeVisible();

    fireEvent.click(
      screen.getByRole("button", { name: "Preview meeting.m4a" }),
    );
    expect(onOpen).toHaveBeenCalledOnce();

    fireEvent.click(
      screen.getByRole("button", { name: "Show meeting.m4a in Finder" }),
    );
    expect(desktopActions.revealInFolder).toHaveBeenCalledOnce();

    fireEvent.click(
      screen.getByRole("button", {
        name: "Open meeting.m4a with default app",
      }),
    );
    expect(desktopActions.openWithDefaultApp).toHaveBeenCalledOnce();

    const card = container.querySelector("[data-message-audio-card]")!;
    fireEvent.contextMenu(card, { clientX: 80, clientY: 90 });
    const menu = screen.getByRole("menu", { name: "meeting.m4a" });
    expect(menu).toBeVisible();
    fireEvent.click(screen.getByRole("menuitem", { name: "Download a copy" }));
    expect(desktopActions.downloadCopy).toHaveBeenCalledOnce();
  });

  it("dismisses an open Desktop context menu when left-clicking the waveform to scrub", () => {
    const { container } = render(
      <MessageAudioCard
        desktopActions={createDesktopActions()}
        detail="MP3 · 2 MB"
        filename="scrub-menu.mp3"
        mediaType="audio/mpeg"
        src="https://example.test/scrub-menu.mp3"
      />,
    );

    const card = container.querySelector("[data-message-audio-card]")!;
    const audio = container.querySelector("audio")!;
    setMediaMetric(audio, "duration", 100);
    fireEvent.loadedMetadata(audio);

    fireEvent.contextMenu(card, { clientX: 80, clientY: 90 });
    expect(screen.getByRole("menu", { name: "scrub-menu.mp3" })).toBeVisible();

    const slider = screen.getByRole("slider", {
      name: "scrub-menu.mp3 playback progress",
    });
    mockTrackRect(slider, 200, 0);
    fireEvent.pointerDown(slider, { button: 0, clientX: 100, pointerId: 3 });

    expect(
      screen.queryByRole("menu", { name: "scrub-menu.mp3" }),
    ).not.toBeInTheDocument();
    expect(audio.currentTime).toBeCloseTo(50, 1);
  });

  it("ignores late play/playing events on a paused audio element and mutual-exclusion AbortError in AudioPreviewPlayer", async () => {
    const { container, unmount } = render(
      <>
        <MessageAudioCard
          detail="MP3 · 1 MB"
          documentId="doc-late-a"
          filename="late-a.mp3"
          mediaType="audio/mpeg"
          src="https://example.test/late-a.mp3"
        />
        <MessageAudioCard
          detail="MP3 · 1 MB"
          documentId="doc-late-b"
          filename="late-b.mp3"
          mediaType="audio/mpeg"
          src="https://example.test/late-b.mp3"
        />
      </>,
    );

    const cards = container.querySelectorAll("[data-message-audio-card]");
    const audioA = cards[0]!.querySelector("audio")!;
    const audioB = cards[1]!.querySelector("audio")!;
    let pausedB = true;
    Object.defineProperty(audioA, "paused", {
      configurable: true,
      value: true,
    });
    Object.defineProperty(audioB, "paused", {
      configurable: true,
      get: () => pausedB,
    });
    vi.spyOn(audioB, "play").mockImplementation(async () => {
      pausedB = false;
    });
    const pauseBSpy = vi.spyOn(audioB, "pause").mockImplementation(() => {
      pausedB = true;
    });

    const playButtons = screen.getAllByRole("button", { name: "Play" });
    fireEvent.click(playButtons[1]!);
    await waitFor(() =>
      expect(cards[1]).toHaveAttribute("data-audio-state", "playing"),
    );

    // Late queued play/playing events on already-paused audioA must NOT steal
    // the global lock back or pause audioB.
    fireEvent.play(audioA);
    fireEvent.playing(audioA);
    expect(pauseBSpy).not.toHaveBeenCalled();
    expect(cards[1]).toHaveAttribute("data-audio-state", "playing");
    expect(cards[0]).toHaveAttribute("data-audio-state", "idle");

    // Sidebar AudioPreviewPlayer: mutual-exclusion AbortError must not show
    // a playback failure alert.
    unmount();
    const sidebar = render(
      <AudioPreviewPlayer
        filename="sidebar.mp3"
        mediaType="audio/mpeg"
        objectUrl="https://example.test/sidebar.mp3"
        onError={vi.fn()}
      />,
    );
    const sidebarAudio = sidebar.container.querySelector("audio")!;
    vi.spyOn(sidebarAudio, "play").mockRejectedValueOnce(
      new DOMException("Interrupted by pause", "AbortError"),
    );
    fireEvent.click(sidebar.getByRole("button", { name: "Play" }));
    await act(async () => {
      await Promise.resolve();
    });
    expect(sidebar.queryByRole("alert")).not.toBeInTheDocument();
  });
});
