// @vitest-environment jsdom
import { waitFor } from "@testing-library/react";
import { expect, it, vi } from "vitest";

it("stamps animation frames with the performance.now() clock", async () => {
  const lag = (request: typeof requestAnimationFrame) =>
    new Promise<number>((resolve) =>
      request((timestamp) => resolve(performance.now() - timestamp)),
    );

  for (const request of [requestAnimationFrame, window.requestAnimationFrame]) {
    const elapsed = await lag(request);
    // jsdom's own frame clock trails performance.now() by the time between
    // process start and window creation, which is never this short.
    expect(elapsed).toBeGreaterThanOrEqual(0);
    expect(elapsed).toBeLessThan(50);
  }
});

it("skips animations through the same config object motion/react reads", async () => {
  const { MotionGlobalConfig } = await import("motion/react");
  const { MotionGlobalConfig: setupConfig } = await import("motion-utils");
  expect(setupConfig).toBe(MotionGlobalConfig);
  expect(MotionGlobalConfig.skipAnimations).toBe(true);
});

it("polls waitFor and vi.waitFor at 5ms by default while honoring explicit intervals", async () => {
  // Real timers prove @testing-library/react waitFor uses the 5ms poll
  // interval (3 polls settle well under one 50ms default tick) and honors an
  // explicit caller interval.
  let domAttempts = 0;
  const domStarted = performance.now();
  await waitFor(() => {
    domAttempts += 1;
    if (domAttempts < 3) throw new Error("pending");
  });
  expect(domAttempts).toBe(3);
  expect(performance.now() - domStarted).toBeLessThan(80);

  let domExplicitAttempts = 0;
  const domExplicitStarted = performance.now();
  await waitFor(
    () => {
      domExplicitAttempts += 1;
      if (domExplicitAttempts < 2) throw new Error("pending");
    },
    { interval: 40 },
  );
  expect(domExplicitAttempts).toBe(2);
  expect(performance.now() - domExplicitStarted).toBeGreaterThanOrEqual(30);

  vi.useFakeTimers();
  let vitestAttempts = 0;
  const vitestWait = vi.waitFor(() => {
    vitestAttempts += 1;
    if (vitestAttempts < 3) throw new Error("pending");
  });
  await vi.advanceTimersByTimeAsync(10);
  await vitestWait;
  expect(vitestAttempts).toBe(3);

  let explicitAttempts = 0;
  const explicitWait = vi.waitFor(
    () => {
      explicitAttempts += 1;
      if (explicitAttempts < 2) throw new Error("pending");
    },
    { interval: 40 },
  );
  await vi.advanceTimersByTimeAsync(35);
  expect(explicitAttempts).toBe(1);
  await vi.advanceTimersByTimeAsync(10);
  await explicitWait;
  expect(explicitAttempts).toBe(2);
});
