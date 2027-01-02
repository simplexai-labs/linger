// @vitest-environment jsdom
import { createElement } from "react";
import { render, screen, waitFor } from "@testing-library/react";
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

it("defaults Testing Library waitFor and findBy* polling to 5 ms while honoring overrides", async () => {
  const setIntervalSpy = vi.spyOn(globalThis, "setInterval");

  await waitFor(() => true);
  expect(setIntervalSpy).toHaveBeenCalledWith(expect.any(Function), 5);

  render(createElement("div", { "data-testid": "wait-for-probe" }, "ready"));
  setIntervalSpy.mockClear();
  expect(await screen.findByTestId("wait-for-probe")).toHaveTextContent(
    "ready",
  );
  expect(setIntervalSpy).toHaveBeenCalledWith(expect.any(Function), 5);

  setIntervalSpy.mockClear();
  await waitFor(() => true, { interval: 40 });
  expect(setIntervalSpy).toHaveBeenCalledWith(expect.any(Function), 40);

  setIntervalSpy.mockClear();
  await screen.findByTestId("wait-for-probe", undefined, { interval: 40 });
  expect(setIntervalSpy).toHaveBeenCalledWith(expect.any(Function), 40);
  setIntervalSpy.mockRestore();

  vi.useFakeTimers();
  try {
    const defaultStart = Date.now();
    await vi.waitFor(() => true);
    expect(Date.now() - defaultStart).toBe(5);

    const numericStart = Date.now();
    await vi.waitFor(() => true, 250);
    expect(Date.now() - numericStart).toBe(5);

    const overrideStart = Date.now();
    await vi.waitFor(() => true, { interval: 40 });
    expect(Date.now() - overrideStart).toBe(40);
  } finally {
    vi.useRealTimers();
  }
});
