import http from "node:http";
import net, { type NetConnectOpts, type Socket } from "node:net";
import { PassThrough } from "node:stream";

import { afterEach, describe, expect, it, vi } from "vitest";

import { ArtifactPreviewProxy } from "./artifact-preview-proxy.js";

const disposables: Array<() => Promise<void> | void> = [];

afterEach(async () => {
  while (disposables.length > 0) {
    const fn = disposables.pop()!;
    await fn();
  }
});

function sendRawConnect(
  proxyPort: number,
  authority: string,
  payload?: string,
): Promise<string> {
  return new Promise((resolve, reject) => {
    const socket = net.connect({ host: "127.0.0.1", port: proxyPort });
    let data = "";
    socket.on("connect", () => {
      socket.write(
        `CONNECT ${authority} HTTP/1.1\r\nHost: ${authority}\r\n\r\n`,
      );
      if (payload) {
        socket.once("data", () => {
          socket.write(payload);
        });
      }
    });
    socket.on("data", (chunk) => {
      data += chunk.toString("utf8");
    });
    socket.on("end", () => resolve(data));
    socket.on("close", () => resolve(data));
    socket.on("error", reject);
  });
}

function sendProxyHttp(
  proxyPort: number,
  rawRequestPath: string,
): Promise<{ readonly statusCode: number; readonly body: string }> {
  return new Promise((resolve, reject) => {
    const req = http.request(
      {
        host: "127.0.0.1",
        port: proxyPort,
        method: "GET",
        path: rawRequestPath,
      },
      (res) => {
        let body = "";
        res.setEncoding("utf8");
        res.on("data", (chunk) => {
          body += chunk;
        });
        res.on("end", () => {
          resolve({ statusCode: res.statusCode ?? 0, body });
        });
      },
    );
    req.on("error", reject);
    req.end();
  });
}

function fakeConnectedSocket(
  remoteAddress: string,
  replyPayload?: string,
): Socket {
  const sock = new PassThrough() as unknown as Socket & {
    setTimeout: () => unknown;
    remoteAddress: string;
  };
  sock.remoteAddress = remoteAddress;
  sock.setTimeout = () => sock;
  queueMicrotask(() => {
    sock.emit("connect");
    if (replyPayload) {
      sock.push(replyPayload);
      sock.push(null);
    }
  });
  return sock;
}

describe("ArtifactPreviewProxy DNS-pinning SSRF guard", () => {
  it("resolves CONNECT targets once, pins the TCP socket to the validated public IP, and prevents DNS rebinding", async () => {
    // Simulate a DNS rebinding domain: 1st lookup returns a public IP, 2nd
    // lookup flips to 127.0.0.1. Because the proxy resolves ONCE and passes the
    // pinned literal IP to net.connect, the 1st connection connects strictly to
    // the validated public IP (never re-resolving to 127.0.0.1), and a later
    // connection that resolves to 127.0.0.1 is rejected with 403 Forbidden.
    let rebindCalls = 0;
    const resolveHost = vi.fn(async (hostname: string) => {
      if (hostname === "rebind.attacker.example") {
        rebindCalls += 1;
        return rebindCalls === 1 ? ["93.184.216.34"] : ["127.0.0.1"];
      }
      if (hostname === "127.0.0.1.nip.io") return ["127.0.0.1"];
      if (hostname === "169.254.169.254.nip.io") return ["169.254.169.254"];
      if (hostname === "dual-stack.example") {
        return ["93.184.216.34", "::ffff:127.0.0.1"];
      }
      if (hostname === "dns-fail.invalid") throw new Error("ENOTFOUND");
      return ["93.184.216.34"];
    });
    const connectCalls: NetConnectOpts[] = [];
    const connectSocket = vi.fn((opts: NetConnectOpts) => {
      connectCalls.push(opts);
      const host = "host" in opts ? String(opts.host) : "";
      return fakeConnectedSocket(host, "PINNED-TUNNEL-OK");
    });
    const warn = vi.fn();

    const proxy = new ArtifactPreviewProxy({
      serverUrl: () => "https://linger.example:443",
      resolveHost,
      connectSocket,
      warn,
    });
    disposables.push(() => proxy.dispose());
    const port = await proxy.ensureStarted();

    // 1. First CONNECT resolves once to 93.184.216.34 and pins TCP connect to
    // that exact literal IP (zero second lookup).
    const okResp = await sendRawConnect(port, "rebind.attacker.example:443");
    expect(okResp).toContain("HTTP/1.1 200 Connection Established");
    expect(okResp).toContain("PINNED-TUNNEL-OK");
    expect(connectCalls).toEqual([
      { host: "93.184.216.34", port: 443, family: 4 },
    ]);
    expect(rebindCalls).toBe(1);

    // 2. Second CONNECT sees the rebound loopback IP and blocks with 403
    // without touching connectSocket.
    const reboundResp = await sendRawConnect(
      port,
      "rebind.attacker.example:7797",
    );
    expect(reboundResp).toContain("HTTP/1.1 403 Forbidden");
    expect(connectCalls).toHaveLength(1);

    // 3. DNS loopback aliases, cloud metadata aliases, dual-stack non-public
    // answers, alternate numeric IPv4, main server endpoint, and DNS errors
    // are all denied with 403 Forbidden and never connect.
    for (const target of [
      "127.0.0.1.nip.io:7797",
      "169.254.169.254.nip.io:80",
      "dual-stack.example:443",
      "dns-fail.invalid:443",
      "0x7f000001:7797",
      "2130706433:7797",
      "[::ffff:7f00:1]:7797",
      "linger.example:443",
    ]) {
      const resp = await sendRawConnect(port, target);
      expect(resp).toContain("HTTP/1.1 403 Forbidden");
    }
    expect(connectCalls).toHaveLength(1);
  });

  it("aborts CONNECT as defense-in-depth if the connected socket peer IP is non-public", async () => {
    const proxy = new ArtifactPreviewProxy({
      serverUrl: () => "http://127.0.0.1:3100",
      resolveHost: async () => ["93.184.216.34"],
      connectSocket: () => fakeConnectedSocket("127.0.0.1", "SHOULD-NOT-LEAK"),
    });
    disposables.push(() => proxy.dispose());
    const port = await proxy.ensureStarted();

    const resp = await sendRawConnect(port, "public.example:443");
    expect(resp).toContain("HTTP/1.1 403 Forbidden");
    expect(resp).not.toContain("SHOULD-NOT-LEAK");
  });

  it("pins plain HTTP proxy requests to the validated public IP and rejects non-public aliases or origin-form hits", async () => {
    const requestCalls: http.RequestOptions[] = [];
    const resolveHost = vi.fn(async (hostname: string) => {
      if (hostname === "127.0.0.1.nip.io") return ["127.0.0.1"];
      if (hostname === "10.0.0.1.nip.io") return ["10.0.0.1"];
      return ["93.184.216.34"];
    });
    const fakeHttpRequest = vi.fn(
      (
        opts: http.RequestOptions,
        cb: (res: http.IncomingMessage) => void,
      ): http.ClientRequest => {
        requestCalls.push(opts);
        const reqStream = new PassThrough() as unknown as http.ClientRequest;
        reqStream.setTimeout = () => reqStream;
        const resPass = new PassThrough();
        const resStream = resPass as unknown as http.IncomingMessage;
        resStream.statusCode = 200;
        resStream.headers = { "content-type": "text/plain" };
        Object.defineProperty(resStream, "socket", {
          value: { remoteAddress: "93.184.216.34" },
        });
        queueMicrotask(() => {
          cb(resStream);
          resPass.end("pinned-http-ok");
        });
        return reqStream;
      },
    );

    const proxy = new ArtifactPreviewProxy({
      serverUrl: () => "http://127.0.0.1:3100",
      resolveHost,
      httpRequest: fakeHttpRequest,
    });
    disposables.push(() => proxy.dispose());
    const port = await proxy.ensureStarted();

    // Origin-form direct hit against 127.0.0.1:<proxyPort> is refused.
    const direct = await sendProxyHttp(port, "/v0/rooms");
    expect(direct.statusCode).toBe(403);

    // DNS loopback and private aliases are refused with 403.
    const nip = await sendProxyHttp(
      port,
      "http://127.0.0.1.nip.io:7797/v0/rooms",
    );
    expect(nip.statusCode).toBe(403);
    const rfc1918 = await sendProxyHttp(
      port,
      "http://10.0.0.1.nip.io:8080/internal",
    );
    expect(rfc1918.statusCode).toBe(403);
    expect(requestCalls).toHaveLength(0);

    // Public hostname pins upstream request to 93.184.216.34 while preserving Host header.
    const ok = await sendProxyHttp(port, "http://cdn.example.com/lib.js?v=1");
    expect(ok).toEqual({ statusCode: 200, body: "pinned-http-ok" });
    expect(requestCalls).toHaveLength(1);
    expect(requestCalls[0]).toMatchObject({
      host: "93.184.216.34",
      port: 80,
      family: 4,
      path: "/lib.js?v=1",
    });
    expect((requestCalls[0]!.headers as Record<string, unknown>).host).toBe(
      "cdn.example.com",
    );
    // Verify custom pinned lookup supports both single and Node >=20 `{ all: true }` modes.
    const lookupFn = requestCalls[0]!.lookup!;
    const singleResult = await new Promise<[string, number]>(
      (resolve, reject) =>
        lookupFn("cdn.example.com", {}, (err, addr, fam) =>
          err ? reject(err) : resolve([addr as string, fam!]),
        ),
    );
    expect(singleResult).toEqual(["93.184.216.34", 4]);
    const allResult = await new Promise<unknown>((resolve, reject) =>
      lookupFn("cdn.example.com", { all: true }, (err, addrs) =>
        err ? reject(err) : resolve(addrs),
      ),
    );
    expect(allResult).toEqual([{ address: "93.184.216.34", family: 4 }]);
  });
});
