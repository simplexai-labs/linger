import vm from "node:vm";

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "electron";

interface FakeSession {
  readonly partition: string;
  setProxy?: ReturnType<typeof vi.fn>;
  readonly webRequest: {
    readonly onBeforeRequest: ReturnType<typeof vi.fn>;
  };
  readonly setPermissionRequestHandler: ReturnType<typeof vi.fn>;
  readonly setPermissionCheckHandler: ReturnType<typeof vi.fn>;
  readonly setDisplayMediaRequestHandler: ReturnType<typeof vi.fn>;
  readonly on: ReturnType<typeof vi.fn>;
  readonly off: ReturnType<typeof vi.fn>;
  readonly closeAllConnections: ReturnType<typeof vi.fn>;
  readonly clearStorageData: ReturnType<typeof vi.fn>;
}

const electronMock = vi.hoisted(() => {
  let nextSessionFactory: (partition: string) => FakeSession;
  const created: FakeSession[] = [];
  return {
    created,
    setFactory(factory: (partition: string) => FakeSession) {
      nextSessionFactory = factory;
    },
    fromPartition(partition: string): FakeSession {
      const ses = nextSessionFactory(partition);
      created.push(ses);
      return ses;
    },
  };
});

vi.mock("electron", () => ({
  session: {
    fromPartition: (partition: string) => electronMock.fromPartition(partition),
  },
}));

import { ArtifactPreviewSessionController } from "./artifact-preview-session.js";
import type {
  ArtifactPreview,
  ArtifactPreviewViewsHost,
} from "./artifact-preview-types.js";

function makeFakeSession(partition: string): FakeSession {
  return {
    partition,
    setProxy: vi.fn(async () => undefined),
    webRequest: {
      onBeforeRequest: vi.fn(),
    },
    setPermissionRequestHandler: vi.fn(),
    setPermissionCheckHandler: vi.fn(),
    setDisplayMediaRequestHandler: vi.fn(),
    on: vi.fn(),
    off: vi.fn(),
    closeAllConnections: vi.fn(async () => undefined),
    clearStorageData: vi.fn(async () => undefined),
  };
}

function expectStatelessFailClosedTeardown(ses: FakeSession): void {
  const beforeReq = ses.webRequest.onBeforeRequest.mock.lastCall?.[0] as
    | ((details: unknown, cb: (resp: { cancel?: boolean }) => void) => void)
    | undefined;
  expect(typeof beforeReq).toBe("function");
  const reqCb = vi.fn();
  beforeReq!({ url: "http://127.0.0.1:7797/v0/rooms" }, reqCb);
  expect(reqCb).toHaveBeenCalledWith({ cancel: true });
  const extCb = vi.fn();
  beforeReq!({ url: "https://example.com/beacon" }, extCb);
  expect(extCb).toHaveBeenCalledWith({ cancel: true });

  const permReq = ses.setPermissionRequestHandler.mock.lastCall?.[0] as
    | ((wc: unknown, perm: unknown, cb: (allowed: boolean) => void) => void)
    | undefined;
  expect(typeof permReq).toBe("function");
  const permCb = vi.fn();
  permReq!({}, "media", permCb);
  expect(permCb).toHaveBeenCalledWith(false);

  const permCheck = ses.setPermissionCheckHandler.mock.lastCall?.[0] as
    | (() => boolean)
    | undefined;
  expect(typeof permCheck).toBe("function");
  expect(permCheck!()).toBe(false);

  const displayMedia = ses.setDisplayMediaRequestHandler.mock.lastCall?.[0] as
    | ((req: unknown, cb: (streams: unknown) => void) => void)
    | undefined;
  expect(typeof displayMedia).toBe("function");
  const mediaCb = vi.fn();
  displayMedia!({}, mediaCb);
  expect(mediaCb).toHaveBeenCalledWith(null);

  expect(ses.closeAllConnections).toHaveBeenCalledTimes(1);
  expect(ses.clearStorageData).toHaveBeenCalledTimes(1);
}

function makePreview(): ArtifactPreview {
  return {
    id: "preview-1",
    url: "http://127.0.0.1:7799/v0/document-previews/tok-1/index.html",
    currentDocumentUrl:
      "http://127.0.0.1:7799/v0/document-previews/tok-1/index.html",
    origin: "http://127.0.0.1:7799",
    sessionRoot: "http://127.0.0.1:7799/v0/document-previews/tok-1/",
    filename: "index.html",
    loadSeq: 1,
    failed: false,
    fullscreen: false,
    placedVisible: false,
    grantedScopes: new Set(),
    pendingPrompts: new Map(),
    cleanupWindowListeners: [],
  };
}

function makeHost(
  overrides: Partial<ArtifactPreviewViewsHost> = {},
): ArtifactPreviewViewsHost {
  return {
    window: () => undefined,
    content: () => undefined,
    serverUrl: () => "http://127.0.0.1:7797",
    downloadsDir: () => "/tmp",
    openExternal: async () => undefined,
    confirmPermission: async () => false,
    proxyEnv: {},
    warn: vi.fn(),
    ...overrides,
  };
}

describe("ArtifactPreviewSessionController", () => {
  const controllers: ArtifactPreviewSessionController[] = [];

  beforeEach(() => {
    electronMock.created.length = 0;
    electronMock.setFactory(makeFakeSession);
  });

  afterEach(() => {
    while (controllers.length > 0) {
      controllers.pop()!.dispose();
    }
  });

  it("cleans up the detached ephemeral session when setProxy() rejects", async () => {
    electronMock.setFactory((partition) => {
      const ses = makeFakeSession(partition);
      ses.setProxy = vi.fn(async () => {
        throw new Error("setProxy boom");
      });
      return ses;
    });
    const controller = new ArtifactPreviewSessionController(
      makeHost(),
      () => true,
    );
    controllers.push(controller);
    const preview = makePreview();

    await expect(controller.createIsolatedSession(preview)).rejects.toThrow(
      "setProxy boom",
    );
    expect(preview.viewSession).toBeUndefined();
    expect(electronMock.created).toHaveLength(1);
    const created = electronMock.created[0]!;
    expectStatelessFailClosedTeardown(created);
  });

  it("cleans up partially wired handlers and storage when wiring throws after setProxy() succeeds", async () => {
    electronMock.setFactory((partition) => {
      const ses = makeFakeSession(partition);
      ses.setPermissionRequestHandler.mockImplementationOnce(() => {
        throw new Error("permission wiring boom");
      });
      return ses;
    });
    const controller = new ArtifactPreviewSessionController(
      makeHost(),
      () => true,
    );
    controllers.push(controller);
    const preview = makePreview();

    await expect(controller.createIsolatedSession(preview)).rejects.toThrow(
      "permission wiring boom",
    );
    expect(preview.viewSession).toBeUndefined();
    const created = electronMock.created[0]!;
    expectStatelessFailClosedTeardown(created);
  });

  it("closes the view before swapping to stateless fail-closed teardown handlers on teardownViewAndSession", async () => {
    const events: string[] = [];
    const fakeSession = makeFakeSession("linger-artifact-teardown-order");
    fakeSession.webRequest.onBeforeRequest.mockImplementation(() => {
      events.push("onBeforeRequest");
    });
    fakeSession.closeAllConnections.mockImplementation(async () => {
      events.push("closeAllConnections");
    });
    fakeSession.clearStorageData.mockImplementation(async () => {
      events.push("clearStorageData");
    });

    const removeChildView = vi.fn(() => {
      events.push("removeChildView");
    });
    const closeWebContents = vi.fn(() => {
      events.push("webContents.close");
    });
    const controller = new ArtifactPreviewSessionController(
      makeHost({
        window: () =>
          ({
            isDestroyed: () => false,
            contentView: { removeChildView },
          }) as unknown as ReturnType<ArtifactPreviewViewsHost["window"]>,
      }),
      () => true,
    );
    controllers.push(controller);

    const preview = makePreview();
    preview.view = {
      webContents: {
        isDestroyed: () => false,
        close: closeWebContents,
      },
    } as unknown as ArtifactPreview["view"];
    preview.viewSession = fakeSession as unknown as Session;

    controller.teardownViewAndSession(preview);

    expect(events.slice(0, 3)).toEqual([
      "removeChildView",
      "webContents.close",
      "onBeforeRequest",
    ]);
    expect(events).toContain("closeAllConnections");
    expect(events).toContain("clearStorageData");
    expectStatelessFailClosedTeardown(fakeSession);
  });

  it("cleans up and fails closed when session.setProxy is unavailable", async () => {
    electronMock.setFactory((partition) => {
      const ses = makeFakeSession(partition);
      delete ses.setProxy;
      return ses;
    });
    const controller = new ArtifactPreviewSessionController(
      makeHost(),
      () => true,
    );
    controllers.push(controller);
    const preview = makePreview();

    await expect(controller.createIsolatedSession(preview)).rejects.toThrow(
      "proxy configuration unavailable",
    );
    const created = electronMock.created[0]!;
    expect(created.clearStorageData).toHaveBeenCalledTimes(1);
  });

  it("allows Clash Fake-IP external links only when an upstream proxy is active while always blocking literal 198.18.x.x and loopback aliases", async () => {
    const resolveHost = vi.fn(async (hostname: string) => {
      if (hostname === "google.com") return ["198.18.0.42"];
      if (hostname === "127.0.0.1.nip.io") return ["127.0.0.1"];
      return ["93.184.216.34"];
    });

    const directController = new ArtifactPreviewSessionController(
      makeHost({ resolveHost, proxyEnv: {} }),
      () => true,
    );
    controllers.push(directController);
    const preview = makePreview();
    expect(
      await directController.isSafeExternalLink(preview, "https://google.com/"),
    ).toBe(false);
    expect(
      await directController.isSafeExternalLink(
        preview,
        "https://example.com/",
      ),
    ).toBe(true);

    const clashController = new ArtifactPreviewSessionController(
      makeHost({
        resolveHost,
        resolveProxy: async () => "PROXY 127.0.0.1:7890",
      }),
      () => true,
    );
    controllers.push(clashController);
    expect(
      await clashController.isSafeExternalLink(preview, "https://google.com/"),
    ).toBe(true);
    // Literal 198.18.x.x and DNS loopback aliases stay blocked even with Clash active.
    expect(
      await clashController.isSafeExternalLink(preview, "http://198.18.0.42/"),
    ).toBe(false);
    expect(
      await clashController.isSafeExternalLink(
        preview,
        "http://127.0.0.1.nip.io:7797/v0/rooms",
      ),
    ).toBe(false);
    expect(clashController.proxyPort).toBeUndefined();
    // Ensure attach/detach signature stays compatible with Session typing and
    // wires the 4-port scheme-separated inline PAC config (never fixed_servers).
    const prepared = await clashController.createIsolatedSession(preview);
    const ses: Session = prepared.session;
    expect(ses).toBeDefined();
    const ports = clashController.proxyPorts;
    expect(ports).toBeDefined();
    expect(
      new Set([ports!.http, ports!.https, ports!.ws, ports!.wss]).size,
    ).toBe(4);
    const created = electronMock.created.at(-1)!;
    expect(created.setProxy).toHaveBeenCalledTimes(1);
    const proxyConfig = created.setProxy!.mock.calls[0]![0] as {
      mode: string;
      pacScript?: string;
    };
    expect(proxyConfig.mode).toBe("pac_script");
    expect(proxyConfig.pacScript).toMatch(
      /^data:application\/x-ns-proxy-autoconfig;charset=utf-8,/,
    );
    const script = decodeURIComponent(
      proxyConfig.pacScript!.slice(
        "data:application/x-ns-proxy-autoconfig;charset=utf-8,".length,
      ),
    );
    const findProxy = vm.runInNewContext(
      `${script}\nFindProxyForURL`,
      Object.create(null),
    ) as (url: string, host: string) => string;
    expect(
      findProxy(
        "http://127.0.0.1:7799/v0/document-previews/tok-1/index.html",
        "127.0.0.1",
      ),
    ).toBe("DIRECT");
    expect(findProxy("http://example.com/", "example.com")).toBe(
      `PROXY 127.0.0.1:${ports!.http}`,
    );
    expect(findProxy("https://example.com/", "example.com")).toBe(
      `PROXY 127.0.0.1:${ports!.https}`,
    );
    expect(findProxy("ws://example.com/socket", "example.com")).toBe(
      `PROXY 127.0.0.1:${ports!.ws}`,
    );
    expect(findProxy("wss://example.com/socket", "example.com")).toBe(
      `PROXY 127.0.0.1:${ports!.wss}`,
    );
    prepared.detach();
  });
});
