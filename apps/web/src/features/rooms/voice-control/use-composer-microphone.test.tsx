import { act, cleanup, render } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { useComposerMicrophone } from "./use-composer-microphone";
import type { VoiceControlState } from "./use-voice-control-state";

const leaseMock = vi.hoisted(() => ({
  release: vi.fn(),
  tryAcquire: vi.fn(),
}));

vi.mock("./voice-publisher-lease", () => ({
  tryAcquireVoicePublisherLease: leaseMock.tryAcquire,
}));

function makeState() {
  let active = false;
  const setComposerMicrophoneActive = vi.fn((next: boolean) => {
    active = next;
  });
  const setListenerStatus = vi.fn();
  const refs = {
    bindingRef: { current: undefined as unknown },
    captureRef: { current: undefined as unknown },
    composerLeaseRef: { current: false },
    enablePromiseRef: { current: undefined as Promise<void> | undefined },
    manuallyDisabledRef: { current: true },
    publisherLeaseRef: { current: undefined as (() => void) | undefined },
    startPromiseRef: { current: undefined as Promise<void> | undefined },
  } as unknown as VoiceControlState["refs"];

  return {
    getActive: () => active,
    refs,
    setComposerMicrophoneActive,
    setListenerStatus,
    state: {
      refs,
      setComposerMicrophoneActive,
      setListenerStatus,
    } as unknown as VoiceControlState,
  };
}

function mountComposerMicrophone(options: {
  cleanupMedia?: () => Promise<void>;
  enable?: (automatic?: boolean) => Promise<void>;
  leavePage?: () => Promise<void>;
  state: VoiceControlState;
}) {
  let acquire!: ReturnType<typeof useComposerMicrophone>;
  const enable = options.enable ?? vi.fn(async () => undefined);
  const leavePage = options.leavePage ?? vi.fn(async () => undefined);
  const cleanupMedia = options.cleanupMedia ?? vi.fn(async () => undefined);

  function Harness() {
    acquire = useComposerMicrophone(
      options.state,
      "tenant-1",
      enable,
      leavePage,
      cleanupMedia,
    );
    return null;
  }

  render(<Harness />);
  return { acquire, cleanupMedia, enable, leavePage };
}

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

describe("useComposerMicrophone", () => {
  it("rolls back composerMicrophoneActive and newly acquired publisher lease when cleanupMedia throws", async () => {
    const releasePublisher = vi.fn();
    leaseMock.tryAcquire.mockResolvedValueOnce(releasePublisher);
    const ctx = makeState();
    const { acquire } = mountComposerMicrophone({
      cleanupMedia: vi.fn(async () => {
        throw new Error("media cleanup failed");
      }),
      state: ctx.state,
    });

    await expect(
      act(() => acquire({ resumeListening: false })),
    ).rejects.toThrow("media cleanup failed");

    expect(ctx.refs.composerLeaseRef.current).toBe(false);
    expect(ctx.getActive()).toBe(false);
    expect(ctx.refs.publisherLeaseRef.current).toBeUndefined();
    expect(releasePublisher).toHaveBeenCalledOnce();
  });

  it("does not re-enable hardware listening on release when resumeListening is false", async () => {
    const releasePublisher = vi.fn();
    leaseMock.tryAcquire.mockResolvedValueOnce(releasePublisher);
    const ctx = makeState();
    ctx.refs.bindingRef.current = {
      deviceId: "mic-1",
      groupId: "group-1",
      label: "Desk Mic",
    };
    const enable = vi.fn(async () => undefined);
    const leavePage = vi.fn(async () => {
      ctx.refs.manuallyDisabledRef.current = true;
    });
    const { acquire } = mountComposerMicrophone({
      enable,
      leavePage,
      state: ctx.state,
    });

    const release = await act(() => acquire({ resumeListening: false }));
    // Even if another operation clears manuallyDisabledRef while dictation is
    // active, releasing a resumeListening:false lease must not restart hardware listening.
    ctx.refs.manuallyDisabledRef.current = false;

    await act(() => release());
    expect(enable).not.toHaveBeenCalled();
    expect(ctx.refs.composerLeaseRef.current).toBe(false);
    expect(ctx.getActive()).toBe(false);
    expect(releasePublisher).toHaveBeenCalledOnce();
    expect(ctx.setListenerStatus).toHaveBeenLastCalledWith("disabled");
  });

  it("releases composerMicrophoneActive cleanly across consecutive dictation leases", async () => {
    leaseMock.tryAcquire.mockImplementation(async () => vi.fn());
    const ctx = makeState();
    const { acquire } = mountComposerMicrophone({ state: ctx.state });

    for (let i = 0; i < 4; i += 1) {
      const release = await act(() => acquire({ resumeListening: false }));
      expect(ctx.getActive()).toBe(true);
      expect(ctx.refs.composerLeaseRef.current).toBe(true);
      await act(() => release());
      expect(ctx.getActive()).toBe(false);
      expect(ctx.refs.composerLeaseRef.current).toBe(false);
    }
  });
});
