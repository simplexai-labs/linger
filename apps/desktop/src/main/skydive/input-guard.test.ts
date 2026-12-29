import { afterEach, describe, expect, it, vi } from "vitest";
import type { ForegroundLeaseAckResult } from "../computer-daemon.js";
import { SkydiveInputGuard } from "./input-guard.js";

const drive = {
  mode: "drive",
  buddyState: "working",
  companionConnected: true,
} as const;
function grant(holderId: string, ttl = 15_000): ForegroundLeaseAckResult {
  return {
    ok: true,
    lease: {
      active: true,
      ownerKind: "skydive",
      mode: "drive",
      holderId,
      expiresAt: new Date(Date.now() + ttl).toISOString(),
      deferLocalUnifiedMemory: false,
    },
  };
}

function setup() {
  vi.useFakeTimers();
  const daemon = {
    state: vi.fn((): "ready" | "stopped" => "ready"),
    running: vi.fn(() => 2),
    stopAllComputerUse: vi.fn(),
    acquireForegroundLeaseAsync: vi.fn(
      async ({ holderId }: { holderId: string }) => grant(holderId),
    ),
    releaseForegroundLease: vi.fn(),
  };
  const callRpc = vi.fn(
    async (_method: string, _params: Record<string, unknown>) => ({}),
  );
  const stopSession = vi.fn();
  const guard = new SkydiveInputGuard(
    daemon,
    { callRpc },
    vi.fn(),
    stopSession,
  );
  const barrier = (requestId = "r", timestampMs = Date.now()) =>
    guard.handle("event.request_foreground_lease", {
      requestId,
      mode: "drive",
      timestampMs,
    });
  return { guard, daemon, callRpc, barrier, stopSession };
}

describe("Skydive input guard", () => {
  afterEach(() => vi.useRealTimers());
  it("negotiates only control, shares a pending grant and releases on guide", async () => {
    const { guard, daemon, callRpc, barrier } = setup();
    guard.update({ ...drive, mode: "guide" });
    guard.syncActivity();
    expect(callRpc).toHaveBeenCalledTimes(1);
    expect(callRpc.mock.calls[0]![1].features).toEqual([
      "client_hello_v1",
      "oob_control_v1",
      "global_brake_v1",
      "foreground_lease_barrier_v1",
      "background_state_v1",
    ]);
    guard.update({ ...drive, buddyState: "listening" });
    expect(daemon.acquireForegroundLeaseAsync).not.toHaveBeenCalled();
    guard.update(drive);
    guard.update(drive);
    await Promise.all([barrier("a"), barrier("b")]);
    expect(daemon.acquireForegroundLeaseAsync).toHaveBeenCalledTimes(1);
    const { holderId } = daemon.acquireForegroundLeaseAsync.mock.calls[0]![0];
    expect(callRpc).toHaveBeenCalledWith("host.update_background_state", {
      activeCount: 2,
    });
    for (const requestId of ["a", "b"])
      expect(callRpc).toHaveBeenCalledWith("host.resolve_foreground_lease", {
        requestId,
        holderId,
        granted: true,
        expiresAtMs: Date.now() + 1_000,
      });
    await vi.advanceTimersByTimeAsync(5_000);
    expect(daemon.acquireForegroundLeaseAsync).toHaveBeenCalledTimes(2);
    guard.update({ ...drive, mode: "guide" });
    expect(callRpc).toHaveBeenLastCalledWith("host.update_background_state", {
      activeCount: 0,
    });
    expect(daemon.releaseForegroundLease).toHaveBeenCalledWith(holderId);
    await vi.advanceTimersByTimeAsync(30_000);
    expect(daemon.acquireForegroundLeaseAsync).toHaveBeenCalledTimes(2);
  });

  it.each([
    { ok: false, error: "lease_barrier_timeout" },
    { ok: true },
    grant("other"),
  ])("rejects missing, unconfirmed or foreign grants", async (result) => {
    const { guard, daemon, callRpc, barrier, stopSession } = setup();
    daemon.acquireForegroundLeaseAsync.mockResolvedValueOnce(result);
    guard.update(drive);
    await barrier();
    expect(callRpc).toHaveBeenLastCalledWith("host.resolve_foreground_lease", {
      requestId: "r",
      granted: false,
      error: "lease_unavailable",
    });
    expect(stopSession).toHaveBeenCalledOnce();
    expect(daemon.releaseForegroundLease).not.toHaveBeenCalled();
    guard.update({ mode: "drive", buddyState: "idle" });
    expect(daemon.releaseForegroundLease).not.toHaveBeenCalledWith("other");
    await vi.advanceTimersByTimeAsync(10_000);
    expect(daemon.acquireForegroundLeaseAsync).toHaveBeenCalledTimes(1);
  });

  it("fences a late ACK across stop and resume, and only double Escape stops other owners", async () => {
    const { guard, daemon, callRpc, barrier } = setup();
    guard.update(drive);
    const old = barrier();
    await guard.handle("event.global_brake", {
      origin: "skydive",
      reason: "user_stop",
    });
    guard.update(drive);
    await old;
    const [prior, next] = daemon.acquireForegroundLeaseAsync.mock.calls;
    expect(prior![0].holderId).not.toBe(next![0].holderId);
    expect(callRpc).toHaveBeenCalledWith(
      "host.resolve_foreground_lease",
      expect.objectContaining({ granted: false }),
    );
    expect(daemon.releaseForegroundLease).toHaveBeenCalledWith(
      prior![0].holderId,
    );
    await guard.handle("event.global_brake", {
      origin: "desktop_brake",
      reason: "double_escape",
    });
    expect(daemon.stopAllComputerUse).not.toHaveBeenCalled();
    await guard.handle("event.global_brake", {
      origin: "skydive",
      reason: "double_escape",
    });
    expect(daemon.stopAllComputerUse).toHaveBeenCalledOnce();
    expect(daemon.releaseForegroundLease).toHaveBeenLastCalledWith(
      next![0].holderId,
    );
  });

  it("never replies on a replacement socket or renews after disconnect", async () => {
    const { guard, daemon, callRpc, barrier } = setup();
    daemon.running.mockReturnValue(0);
    guard.update(drive);
    const old = barrier();
    guard.close();
    await old;
    await vi.advanceTimersByTimeAsync(20_000);
    expect(callRpc).toHaveBeenCalledTimes(1);
    expect(daemon.releaseForegroundLease).toHaveBeenCalledOnce();
    expect(daemon.acquireForegroundLeaseAsync).toHaveBeenCalledOnce();
  });
  it("denies late requests and stops after a failed renewal without releasing early", async () => {
    const { daemon, guard, barrier, callRpc, stopSession } = setup();
    guard.update(drive);
    await barrier("late", Date.now() - 400);
    expect(callRpc).toHaveBeenLastCalledWith("host.resolve_foreground_lease", {
      requestId: "late",
      granted: false,
      error: "lease_unavailable",
    });
    daemon.acquireForegroundLeaseAsync.mockResolvedValueOnce({ ok: false });
    await vi.advanceTimersByTimeAsync(5_000);
    expect(stopSession).toHaveBeenCalledOnce();
    expect(daemon.releaseForegroundLease).not.toHaveBeenCalled();
    guard.update({ mode: "drive", state: "idle" });
    expect(daemon.releaseForegroundLease).toHaveBeenCalledOnce();
  });
  it("works without a daemon, then protects input when it starts", async () => {
    const { daemon, guard, stopSession } = setup();
    daemon.state.mockReturnValueOnce("stopped");
    daemon.acquireForegroundLeaseAsync.mockResolvedValueOnce({ ok: false });
    guard.update(drive);
    await vi.advanceTimersByTimeAsync(1);
    expect(stopSession).not.toHaveBeenCalled();
    guard.daemonReady();
    await vi.advanceTimersByTimeAsync(5_000);
    expect(daemon.acquireForegroundLeaseAsync).toHaveBeenCalledTimes(3);
    guard.close();
  });
});
