import { describe, expect, it } from "vitest";
import { AdaptiveLimit } from "../../../src/agent/runner-gateway/adaptive-limit.js";

describe("AdaptiveLimit", () => {
  it("pins fixed ranges without probing or downgrading on slow latency or overload", () => {
    const limit = new AdaptiveLimit({ initial: 4, max: 4, fixed: true });
    expect(limit.value).toBe(4);
    expect(limit.probing).toBeUndefined();
    expect(limit.ceiling).toBeUndefined();

    // Establish a fast lone-unit baseline of 100 ms/1k tokens.
    let now = 1_000;
    for (let i = 0; i < 4; i += 1) {
      now += 100;
      const obs = limit.observe(
        {
          type: "latency",
          source: "call",
          latencyMs: 100,
          endedMsAgo: 0,
          workTokens: 1_000,
        },
        { concurrency: { mean: 1, peak: 1 }, saturated: false, now },
      );
      expect(obs.change).toBeUndefined();
      expect(obs.latency?.perThousand).toBe(100);
    }

    // Probing is completely disabled on fixed ranges.
    expect(limit.canStartProbe(now)).toBe(false);
    expect(limit.startProbe()).toBeUndefined();
    expect(limit.probing).toBeUndefined();

    // Sustained >3x slow latency at concurrency 4 reports telemetry without downgrading.
    for (let i = 0; i < 6; i += 1) {
      now += 400;
      const obs = limit.observe(
        {
          type: "latency",
          source: "run",
          latencyMs: 350,
          endedMsAgo: 0,
          workTokens: 1_000,
        },
        { concurrency: { mean: 4, peak: 4 }, saturated: true, now },
      );
      expect(obs.change).toBeUndefined();
      expect(obs.probeFailure).toBeUndefined();
      expect(obs.latency).toEqual(
        expect.objectContaining({
          source: "run",
          perThousand: 350,
        }),
      );
    }
    // Also verify with matching source ("call") where baseline exists (>1.8x and >3x).
    for (let i = 0; i < 6; i += 1) {
      now += 400;
      const obs = limit.observe(
        {
          type: "latency",
          source: "call",
          latencyMs: 350,
          endedMsAgo: 0,
          workTokens: 1_000,
        },
        { concurrency: { mean: 4, peak: 4 }, saturated: true, now },
      );
      expect(obs.change).toBeUndefined();
      expect(obs.probeFailure).toBeUndefined();
      expect(obs.latency?.baseline).toBe(100);
      expect(obs.latency?.perThousand).toBe(350);
    }
    expect(limit.value).toBe(4);
    expect(limit.ceiling).toBeUndefined();

    // Overload signals must never lower a fixed limit.
    const overloadObs = limit.observe(
      { type: "overload" },
      { concurrency: { mean: 4, peak: 4 }, saturated: true, now: now + 100 },
    );
    expect(overloadObs).toEqual({});
    expect(limit.value).toBe(4);
    expect(limit.ceiling).toBeUndefined();
  });
});
