import { once } from "node:events";
import type { AddressInfo } from "node:net";
import { describe, expect, it, vi } from "vitest";
import { WebSocketServer } from "ws";

import { WebSocketChannel } from "../src/channel.js";

async function connectRelay() {
  const server = new WebSocketServer({ host: "127.0.0.1", port: 0 });
  await once(server, "listening");
  const accepted = once(server, "connection");
  const address = server.address() as AddressInfo;
  const channel = await WebSocketChannel.open(`ws://127.0.0.1:${address.port}`);
  const [peer] = (await accepted) as [import("ws").WebSocket];
  return {
    channel,
    peer,
    async close() {
      channel.close();
      for (const client of server.clients) client.terminate();
      await new Promise<void>((resolve) => server.close(() => resolve()));
    },
  };
}

describe("relay frames", () => {
  it.each(["null", '{"method":"chrome.tabs.create","params":{}}'])(
    "closes malformed input without dispatching it: %s",
    async (input) => {
      const relay = await connectRelay();
      const command = vi.fn(async () => ({}));
      relay.channel.onCommand = command;
      try {
        relay.peer.send(input);
        await vi.waitFor(() => expect(relay.channel.closed).toBe(true));
        expect(command).not.toHaveBeenCalled();
      } finally {
        await relay.close();
      }
    },
  );

  it("preserves valid command parameters and a zero request id", async () => {
    const relay = await connectRelay();
    relay.channel.onCommand = async (method, params) => ({ method, params });
    try {
      const response = once(relay.peer, "message");
      relay.peer.send(
        JSON.stringify({ id: 0, method: "command", params: [1] }),
      );
      const [raw] = (await response) as [Buffer];
      expect(JSON.parse(raw.toString())).toEqual({
        id: 0,
        result: { method: "command", params: [1] },
      });
    } finally {
      await relay.close();
    }
  });

  it("closes the transport when a diagnostic exceeds the close-frame budget", async () => {
    const relay = await connectRelay();
    const closed = vi.fn();
    relay.channel.onClose = closed;
    try {
      const peerClosed = once(relay.peer, "close");
      expect(() => relay.channel.close("\u00e9".repeat(100))).not.toThrow();
      expect(relay.channel.closed).toBe(true);
      const [code, reason] = (await peerClosed) as [number, Buffer];
      expect(code).toBe(1000);
      expect(reason.length).toBeLessThanOrEqual(123);
      expect(reason.toString()).not.toContain("\ufffd");
      expect(closed).toHaveBeenCalledTimes(1);
    } finally {
      await relay.close();
    }
  });
});
