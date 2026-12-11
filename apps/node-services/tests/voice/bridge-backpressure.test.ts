import { once } from "node:events";
import type { AddressInfo } from "node:net";
import { expect, it, vi } from "vitest";
import WebSocket, { WebSocketServer } from "ws";
import { startHttpHost } from "../../src/http-host.js";
import {
  proxyVoiceBridge,
  VOICE_BRIDGE_PATH,
} from "../../src/voice/bridge-proxy.js";

it("pauses a fast sender until a stalled bridge worker resumes reading", async () => {
  const workerServer = new WebSocketServer({ host: "127.0.0.1", port: 0 });
  await once(workerServer, "listening");
  const connected = new Promise<WebSocket>((resolve) => {
    workerServer.once("connection", (worker) => {
      worker.pause();
      resolve(worker);
    });
  });
  const host = await startHttpHost({ host: "127.0.0.1", port: 0 });
  const sockets = new Set<{ terminate(): void }>();
  host.mountUpgrade(
    VOICE_BRIDGE_PATH,
    proxyVoiceBridge({
      credential: "bridge-credential",
      target: () => ({
        port: (workerServer.address() as AddressInfo).port,
        token: "worker-token",
      }),
      logger: { log: vi.fn(), child: vi.fn() },
      sockets,
    }),
  );
  host.finishStartup();
  const phone = new WebSocket(
    `${host.url.replace("http:", "ws:")}${VOICE_BRIDGE_PATH}`,
    {
      headers: { authorization: "Bearer bridge-credential" },
    },
  );
  try {
    await once(phone, "open");
    const worker = await connected;
    let received = 0;
    worker.on("message", (data, binary) => {
      expect(binary).toBe(true);
      expect((data as Buffer).length).toBe(64 * 1024);
      received += 1;
    });
    const paused = vi.spyOn(WebSocket.prototype, "pause");
    const count = 320;
    const audio = Buffer.alloc(64 * 1024, 97);
    for (let index = 0; index < count; index++) phone.send(audio);
    await vi.waitFor(() => expect(paused).toHaveBeenCalled(), {
      timeout: 1_000,
    });
    expect(received).toBe(0);
    worker.resume();
    await vi.waitFor(() => expect(received).toBe(count), { timeout: 3_000 });
    expect(phone.readyState).toBe(WebSocket.OPEN);
  } finally {
    vi.restoreAllMocks();
    phone.terminate();
    for (const socket of sockets) socket.terminate();
    for (const worker of workerServer.clients) worker.terminate();
    await new Promise<void>((resolve) => workerServer.close(() => resolve()));
    host.server.closeAllConnections();
    await host.close();
  }
});
