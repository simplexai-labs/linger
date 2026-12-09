import { createServer, type IncomingHttpHeaders } from "node:http";
import type { AddressInfo } from "node:net";
import type { Duplex } from "node:stream";
import { afterEach, describe, expect, it, vi } from "vitest";
import WebSocket, { WebSocketServer } from "ws";
import { startHttpHost, type HttpHost } from "../../src/http-host.js";
import {
  proxyVoiceBridge,
  VOICE_BRIDGE_PATH,
} from "../../src/voice/bridge-proxy.js";

const credential = "node-services-internal-credential";
const bridgeToken = "per-process-bridge-token";

const closers: Array<() => Promise<void>> = [];
afterEach(async () => {
  for (const close of closers.splice(0).reverse()) await close();
});

/** A stand-in Bridge worker that echoes each message with its kind. */
async function fakeBridge() {
  const headers: IncomingHttpHeaders[] = [];
  const server = new WebSocketServer({ host: "127.0.0.1", port: 0 });
  await new Promise<void>((resolve) => server.once("listening", resolve));
  server.on("connection", (socket, request) => {
    headers.push(request.headers);
    socket.on("message", (data, isBinary) =>
      socket.send(data, { binary: isBinary }),
    );
  });
  closers.push(
    () =>
      new Promise<void>((resolve) => {
        for (const client of server.clients) client.terminate();
        server.close(() => resolve());
      }),
  );
  return { port: (server.address() as AddressInfo).port, headers };
}

async function proxyHost(
  target: () => { port: number; token: string } | undefined,
) {
  const host: HttpHost = await startHttpHost({ host: "127.0.0.1", port: 0 });
  const sockets = new Set<{ terminate(): void }>();
  const logger = { log: vi.fn(), child: vi.fn() };
  host.mountUpgrade(
    VOICE_BRIDGE_PATH,
    proxyVoiceBridge({
      credential,
      target,
      logger,
      sockets,
    }),
  );
  host.finishStartup();
  closers.push(async () => {
    for (const socket of sockets) socket.terminate();
    host.server.closeAllConnections();
    await host.close();
  });
  return { host, sockets, logger };
}

async function handshakeWorker(status?: number) {
  const worker = createServer();
  const sockets = new Set<Duplex>();
  worker.on("upgrade", (_request, socket) => {
    sockets.add(socket);
    socket.on("error", () => socket.destroy());
    socket.on("end", () => socket.destroy());
    socket.on("close", () => sockets.delete(socket));
    socket.resume();
    if (status !== undefined)
      socket.end(
        `HTTP/1.1 ${status} Bad Request\r\nConnection: close\r\nContent-Length: 0\r\n\r\n`,
      );
  });
  await new Promise<void>((resolve) => worker.listen(0, "127.0.0.1", resolve));
  closers.push(async () => {
    for (const socket of sockets) socket.destroy();
    await new Promise<void>((resolve) => worker.close(() => resolve()));
  });
  return { port: (worker.address() as AddressInfo).port, sockets };
}

function pendingPhone(host: HttpHost) {
  const phone = new WebSocket(
    `ws://127.0.0.1:${host.port}${VOICE_BRIDGE_PATH}`,
    {
      headers: { authorization: `Bearer ${credential}` },
    },
  );
  phone.on("error", () => {});
  closers.push(async () => {
    if (phone.readyState === WebSocket.CLOSED) return;
    await new Promise<void>((resolve) => {
      phone.once("close", () => resolve());
      phone.terminate();
    });
  });
  return phone;
}

function open(
  host: HttpHost,
  headers: Record<string, string>,
  path = VOICE_BRIDGE_PATH,
) {
  const socket = new WebSocket(`ws://127.0.0.1:${host.port}${path}`, {
    headers,
  });
  return new Promise<WebSocket>((resolve, reject) => {
    socket.once("open", () => resolve(socket));
    socket.once("error", reject);
  });
}

describe("Voice Bridge proxy", () => {
  it("opens only with the node-services credential", async () => {
    const bridge = await fakeBridge();
    const { host } = await proxyHost(() => ({
      port: bridge.port,
      token: bridgeToken,
    }));
    await expect(open(host, {})).rejects.toThrow(/401/);
    await expect(open(host, { authorization: "Bearer wrong" })).rejects.toThrow(
      /401/,
    );
    expect(bridge.headers).toHaveLength(0);
  });

  it("answers other upgrade paths 404 and a missing worker 503", async () => {
    const { host } = await proxyHost(() => undefined);
    const authorization = `Bearer ${credential}`;
    await expect(
      open(host, { authorization }, "/v1/elsewhere"),
    ).rejects.toThrow(/404/);
    await expect(open(host, { authorization })).rejects.toThrow(/503/);
  });

  it("relays text and binary messages to the worker with its own token", async () => {
    const bridge = await fakeBridge();
    const { host } = await proxyHost(() => ({
      port: bridge.port,
      token: bridgeToken,
    }));
    const phone = await open(host, {
      authorization: `Bearer ${credential}`,
      "x-linger-phone-id": "phone_1",
    });
    const received: Array<{ text: string; binary: boolean }> = [];
    phone.on("message", (data, isBinary) =>
      received.push({
        text: (data as Buffer).toString("utf8"),
        binary: isBinary,
      }),
    );
    phone.send(JSON.stringify({ type: "start" }));
    phone.send(Buffer.from("pcm"));
    await vi.waitFor(() => expect(received).toHaveLength(2));
    expect(received).toEqual([
      { text: '{"type":"start"}', binary: false },
      { text: "pcm", binary: true },
    ]);
    expect(bridge.headers[0]).toMatchObject({
      authorization: `Bearer ${bridgeToken}`,
      "x-linger-phone-id": "phone_1",
    });
    phone.close(1000);
  });

  it("closes pending worker handshakes quietly when the role stops", async () => {
    const worker = await handshakeWorker();
    const { host, sockets, logger } = await proxyHost(() => ({
      port: worker.port,
      token: bridgeToken,
    }));
    const phone = pendingPhone(host);
    await vi.waitFor(() => expect(worker.sockets.size).toBe(1));
    expect(sockets.size).toBe(1);
    for (const socket of sockets) socket.terminate();
    await vi.waitFor(() => {
      expect(phone.readyState).toBe(WebSocket.CLOSED);
      expect(worker.sockets.size).toBe(0);
      expect(sockets.size).toBe(0);
    });
    expect(logger.log).not.toHaveBeenCalled();
  });

  it("cancels pending worker handshakes quietly when the phone leaves", async () => {
    const worker = await handshakeWorker();
    const { host, sockets, logger } = await proxyHost(() => ({
      port: worker.port,
      token: bridgeToken,
    }));
    const phone = pendingPhone(host);
    await vi.waitFor(() => expect(worker.sockets.size).toBe(1));
    phone.terminate();
    await vi.waitFor(() => {
      expect(worker.sockets.size).toBe(0);
      expect(sockets.size).toBe(0);
    });
    expect(logger.log).not.toHaveBeenCalled();
  });

  it("forwards a worker rejection once without a socket write error", async () => {
    const worker = await handshakeWorker(400);
    const { host, sockets, logger } = await proxyHost(() => ({
      port: worker.port,
      token: bridgeToken,
    }));
    const errors: Error[] = [];
    const closed = new Promise<void>((resolve) => {
      host.server.once("connection", (socket) => {
        socket.on("error", (error) => errors.push(error));
        socket.once("close", () => resolve());
      });
    });
    await expect(
      open(host, { authorization: `Bearer ${credential}` }),
    ).rejects.toThrow(/400/);
    await closed;
    expect(errors).toEqual([]);
    expect(logger.log).not.toHaveBeenCalled();
    expect(sockets.size).toBe(0);
    await expect(open(host, {})).rejects.toThrow(/401/);
  });

  it("reports a real worker connection failure once", async () => {
    const worker = createServer();
    await new Promise<void>((resolve) =>
      worker.listen(0, "127.0.0.1", resolve),
    );
    const port = (worker.address() as AddressInfo).port;
    await new Promise<void>((resolve) => worker.close(() => resolve()));
    const { host, sockets, logger } = await proxyHost(() => ({
      port,
      token: bridgeToken,
    }));
    await expect(
      open(host, { authorization: `Bearer ${credential}` }),
    ).rejects.toThrow(/502/);
    expect(logger.log).toHaveBeenCalledExactlyOnceWith(
      "warn",
      "voice.bridge_unreachable",
      { error: expect.any(Error) },
    );
    expect(sockets.size).toBe(0);
  });
});
