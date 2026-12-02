import { describe, expect, it, vi } from "vitest";

import { DesktopShutdownController } from "./app-lifecycle.js";
import type { StopReason } from "./modules.js";

function createHarness(
  overrides: {
    prepareShutdown?: () => Promise<void>;
    stopLocalServicesOnQuit?: () => Promise<void>;
  } = {},
) {
  const order: string[] = [];
  let releaseStop: (() => void) | undefined;
  let releaseQuitStop: (() => void) | undefined;
  const prepareShutdown = vi.fn(
    overrides.prepareShutdown ??
      (async () => {
        order.push("prepareShutdown");
      }),
  );
  const stopHost = vi.fn((reason: StopReason) => {
    order.push(`stopHost:${reason}`);
    return new Promise<void>((resolve) => {
      releaseStop = () => {
        order.push(`stopHostDone:${reason}`);
        resolve();
      };
    });
  });
  const stopLocalServicesOnQuit = vi.fn(
    overrides.stopLocalServicesOnQuit ??
      (() => {
        order.push("stopLocalServicesOnQuit");
        return new Promise<void>((resolve) => {
          releaseQuitStop = () => {
            order.push("stopLocalServicesOnQuitDone");
            resolve();
          };
        });
      }),
  );
  const prepareQuit = vi.fn(() => {
    order.push("prepareQuit");
  });
  const stopLocalServicesNow = vi.fn(() => {
    order.push("stopLocalServicesNow");
  });
  const destroySessionWindow = vi.fn(() => {
    order.push("destroySessionWindow");
  });
  const relaunch = vi.fn(() => {
    order.push("relaunch");
  });
  const exit = vi.fn((code: number) => {
    order.push(`exit:${code}`);
  });
  const log = { info: vi.fn(), warn: vi.fn(), error: vi.fn() };
  const controller = new DesktopShutdownController({
    prepareQuit,
    prepareShutdown,
    stopLocalServicesOnQuit,
    stopLocalServicesNow,
    stopHost,
    destroySessionWindow,
    relaunch,
    exit,
    log,
  });
  const flush = async () => {
    for (let i = 0; i < 4; i++) {
      await new Promise((resolve) => setImmediate(resolve));
    }
  };
  return {
    controller,
    order,
    prepareShutdown,
    stopHost,
    stopLocalServicesOnQuit,
    prepareQuit,
    stopLocalServicesNow,
    destroySessionWindow,
    relaunch,
    exit,
    log,
    flush,
    finishStop: async () => {
      await flush();
      releaseStop?.();
      await flush();
    },
    finishQuitStop: async () => {
      await flush();
      releaseQuitStop?.();
      await flush();
    },
  };
}

describe("DesktopShutdownController", () => {
  it("stops the host and local services on normal before-quit", async () => {
    const h = createHarness();
    expect(h.controller.isQuitting()).toBe(false);
    const event = { preventDefault: vi.fn() };
    h.controller.onBeforeQuit(event);
    expect(h.controller.isQuitting()).toBe(true);
    expect(event.preventDefault).toHaveBeenCalledOnce();
    await h.flush();
    expect(h.stopHost).toHaveBeenCalledWith("quit");
    expect(h.stopLocalServicesNow).not.toHaveBeenCalled();

    // Repeated before-quit while shutting down still holds Electron's quit
    // without starting a second host stop.
    const second = { preventDefault: vi.fn() };
    h.controller.onBeforeQuit(second);
    expect(second.preventDefault).toHaveBeenCalledOnce();
    expect(h.stopHost).toHaveBeenCalledTimes(1);

    await h.finishStop();
    expect(h.stopLocalServicesOnQuit).toHaveBeenCalledOnce();
    expect(h.exit).not.toHaveBeenCalled();

    await h.finishQuitStop();
    expect(h.order).toEqual([
      "prepareQuit",
      "prepareShutdown",
      "stopHost:quit",
      "stopHostDone:quit",
      "stopLocalServicesOnQuit",
      "stopLocalServicesOnQuitDone",
      "destroySessionWindow",
      "exit:0",
    ]);
    expect(h.relaunch).not.toHaveBeenCalled();
  });

  it("relaunches after explicit quit teardown when reopen is requested during quit", async () => {
    const h = createHarness();
    h.controller.onBeforeQuit({ preventDefault: vi.fn() });
    await h.finishStop();
    // Activating or launching a second instance during quit-stop schedules a
    // clean relaunch once local services finish stopping.
    h.controller.requestReopenDuringQuit();
    await h.finishQuitStop();
    expect(h.order).toEqual([
      "prepareQuit",
      "prepareShutdown",
      "stopHost:quit",
      "stopHostDone:quit",
      "stopLocalServicesOnQuit",
      "stopLocalServicesOnQuitDone",
      "destroySessionWindow",
      "relaunch",
      "exit:0",
    ]);
  });

  it("cancels a queued reopen when replacement --quit arrives during quit", async () => {
    const h = createHarness();
    h.controller.onBeforeQuit({ preventDefault: vi.fn() });
    await h.finishStop();
    h.controller.requestReopenDuringQuit();
    h.controller.markReplacing();
    await h.finishQuitStop();
    expect(h.relaunch).not.toHaveBeenCalled();
    expect(h.exit).toHaveBeenCalledWith(0);
  });

  it("continues quit teardown when prepareShutdown rejects", async () => {
    const h = createHarness({
      prepareShutdown: async () => {
        throw new Error("orchestrator failed");
      },
    });
    h.controller.onBeforeQuit({ preventDefault: vi.fn() });
    await h.finishStop();
    await h.finishQuitStop();
    expect(h.log.warn).toHaveBeenCalledWith(
      "release_orchestrator.prepare_shutdown_failed",
      { error: "Error: orchestrator failed" },
    );
    expect(h.stopHost).toHaveBeenCalledWith("quit");
    expect(h.stopLocalServicesOnQuit).toHaveBeenCalledOnce();
    expect(h.exit).toHaveBeenCalledWith(0);
  });

  it("stops the host with update, skips local-service quit stop, and relaunches when marked for relaunch", async () => {
    const h = createHarness();
    h.controller.markRelaunch();
    const event = { preventDefault: vi.fn() };
    h.controller.onBeforeQuit(event);
    await h.flush();
    expect(h.stopHost).toHaveBeenCalledWith("update");

    await h.finishStop();
    expect(h.stopLocalServicesOnQuit).not.toHaveBeenCalled();
    expect(h.order).toEqual([
      "prepareQuit",
      "prepareShutdown",
      "stopHost:update",
      "stopHostDone:update",
      "destroySessionWindow",
      "relaunch",
      "exit:0",
    ]);
  });

  it.each(["updating", "replacing"] as const)(
    "stops the host with update without relaunch or local-service stop when marked %s",
    async (mode) => {
      const h = createHarness();
      if (mode === "updating") h.controller.markUpdating();
      else h.controller.markReplacing();
      h.controller.onBeforeQuit({ preventDefault: vi.fn() });
      await h.flush();
      expect(h.stopHost).toHaveBeenCalledWith("update");

      await h.finishStop();
      expect(h.stopLocalServicesOnQuit).not.toHaveBeenCalled();
      expect(h.relaunch).not.toHaveBeenCalled();
      expect(h.exit).toHaveBeenCalledWith(0);
    },
  );

  it("synchronously stops local services before awaiting host logout on Windows session-end", async () => {
    const h = createHarness();
    h.controller.onSessionEnd(["logoff"]);
    expect(h.controller.isQuitting()).toBe(true);
    expect(h.log.info).toHaveBeenCalledWith("desktop.session_end", {
      reasons: ["logoff"],
    });
    // stopLocalServicesNow must execute synchronously before async shutdown
    // hooks resolve so Windows WM_ENDSESSION cannot terminate the app first.
    expect(h.order.slice(0, 2)).toEqual([
      "prepareQuit",
      "stopLocalServicesNow",
    ]);

    await h.flush();
    expect(h.order).toEqual([
      "prepareQuit",
      "stopLocalServicesNow",
      "prepareShutdown",
      "stopHost:logout",
    ]);

    // A subsequent before-quit still calls preventDefault so Electron does not
    // exit before stopHost("logout") finishes, while neither event starts a
    // second stop and reopen-during-quit stays disabled during OS logoff.
    h.controller.onSessionEnd(["shutdown"]);
    h.controller.requestReopenDuringQuit();
    const beforeQuit = { preventDefault: vi.fn() };
    h.controller.onBeforeQuit(beforeQuit);
    expect(beforeQuit.preventDefault).toHaveBeenCalledOnce();
    expect(h.stopLocalServicesNow).toHaveBeenCalledTimes(1);
    expect(h.stopHost).toHaveBeenCalledTimes(1);

    await h.finishStop();
    expect(h.stopLocalServicesOnQuit).not.toHaveBeenCalled();
    expect(h.relaunch).not.toHaveBeenCalled();
    expect(h.order).toEqual([
      "prepareQuit",
      "stopLocalServicesNow",
      "prepareShutdown",
      "stopHost:logout",
      "stopHostDone:logout",
      "destroySessionWindow",
      "exit:0",
    ]);
  });

  it("awaits an async relaunch helper before exiting", async () => {
    const order: string[] = [];
    let releaseRelaunch: (() => void) | undefined;
    const controller = new DesktopShutdownController({
      prepareQuit: () => order.push("prepareQuit"),
      stopLocalServicesNow: () => order.push("stopLocalServicesNow"),
      stopHost: async (reason) => {
        order.push(`stopHost:${reason}`);
      },
      destroySessionWindow: () => order.push("destroySessionWindow"),
      relaunch: () => {
        order.push("relaunch:start");
        return new Promise<void>((resolve) => {
          releaseRelaunch = () => {
            order.push("relaunch:done");
            resolve();
          };
        });
      },
      exit: (code) => order.push(`exit:${code}`),
      log: { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
    });

    controller.markRelaunch();
    controller.onBeforeQuit({ preventDefault: vi.fn() });
    for (let i = 0; i < 4; i++) {
      await new Promise((resolve) => setImmediate(resolve));
    }
    expect(order).toEqual([
      "prepareQuit",
      "stopHost:update",
      "destroySessionWindow",
      "relaunch:start",
    ]);

    releaseRelaunch?.();
    for (let i = 0; i < 4; i++) {
      await new Promise((resolve) => setImmediate(resolve));
    }
    expect(order).toEqual([
      "prepareQuit",
      "stopHost:update",
      "destroySessionWindow",
      "relaunch:start",
      "relaunch:done",
      "exit:0",
    ]);
  });

  it("still exits when an async relaunch rejects", async () => {
    const exit = vi.fn();
    const log = { info: vi.fn(), warn: vi.fn(), error: vi.fn() };
    const controller = new DesktopShutdownController({
      prepareQuit: vi.fn(),
      stopLocalServicesNow: vi.fn(),
      stopHost: async () => {},
      relaunch: async () => {
        throw new Error("launch failed");
      },
      exit,
      log,
    });

    controller.markRelaunch();
    controller.onBeforeQuit({ preventDefault: vi.fn() });
    for (let i = 0; i < 4; i++) {
      await new Promise((resolve) => setImmediate(resolve));
    }

    expect(log.error).toHaveBeenCalledWith("desktop.relaunch_failed", {
      error: "Error: launch failed",
    });
    expect(exit).toHaveBeenCalledWith(0);
  });

  it("ignores session-end if a before-quit shutdown is already in progress", async () => {
    const h = createHarness();
    h.controller.markUpdating();
    h.controller.onBeforeQuit({ preventDefault: vi.fn() });
    h.controller.onSessionEnd(["shutdown"]);
    await h.flush();
    expect(h.stopLocalServicesNow).not.toHaveBeenCalled();
    expect(h.stopHost).toHaveBeenCalledTimes(1);
    expect(h.stopHost).toHaveBeenCalledWith("update");
    await h.finishStop();
  });
});
