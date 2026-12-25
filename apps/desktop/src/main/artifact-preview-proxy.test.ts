import crypto from "node:crypto";
import http from "node:http";
import https from "node:https";
import net, { type NetConnectOpts, type Socket } from "node:net";
import { PassThrough } from "node:stream";
import vm from "node:vm";

import { afterEach, describe, expect, it, vi } from "vitest";

import {
  ArtifactPreviewProxy,
  buildArtifactPreviewPacScript,
} from "./artifact-preview-proxy.js";
import {
  dialUpstreamProxyTunnel,
  isLoopbackProxyHost,
} from "./artifact-preview-upstream.js";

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

function sendRawUpgrade(
  proxyPort: number,
  rawRequestTarget: string,
  options: {
    readonly hostHeader: string;
    readonly extraHeaders?: Readonly<Record<string, string>>;
    readonly clientPayload?: string;
    readonly pipelinedHead?: string;
  },
): Promise<{
  readonly responseHead: string;
  readonly tunnelData: string;
}> {
  return new Promise((resolve, reject) => {
    const socket = net.connect({ host: "127.0.0.1", port: proxyPort });
    let raw = Buffer.alloc(0);
    let headerEnd = -1;
    let payloadSent = false;
    const headerLines = [
      `GET ${rawRequestTarget} HTTP/1.1`,
      `Host: ${options.hostHeader}`,
      "Connection: keep-alive, Upgrade, x-secret-hop",
      "Upgrade: websocket",
      "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==",
      "Sec-WebSocket-Version: 13",
      "Sec-WebSocket-Protocol: chat.v1",
      "X-Secret-Hop: must-be-stripped",
      "Proxy-Connection: keep-alive",
      "Proxy-Authorization: Basic c2hvdWxkLW5vdC1sZWFr",
      ...Object.entries(options.extraHeaders ?? {}).map(
        ([k, v]) => `${k}: ${v}`,
      ),
      "",
      "",
    ];
    socket.on("connect", () => {
      socket.write(headerLines.join("\r\n") + (options.pipelinedHead ?? ""));
    });
    socket.on("data", (chunk) => {
      raw = Buffer.concat([
        raw,
        Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk),
      ]);
      if (headerEnd === -1) {
        headerEnd = raw.indexOf("\r\n\r\n");
        if (
          headerEnd !== -1 &&
          options.clientPayload &&
          !payloadSent &&
          raw.subarray(0, headerEnd).toString("latin1").includes(" 101 ")
        ) {
          payloadSent = true;
          socket.write(options.clientPayload);
        }
      }
    });
    socket.on("end", () => {
      const split = headerEnd === -1 ? raw.length : headerEnd + 4;
      resolve({
        responseHead: raw.subarray(0, split).toString("utf8"),
        tunnelData: raw.subarray(split).toString("utf8"),
      });
    });
    socket.on("close", () => {
      const split = headerEnd === -1 ? raw.length : headerEnd + 4;
      resolve({
        responseHead: raw.subarray(0, split).toString("utf8"),
        tunnelData: raw.subarray(split).toString("utf8"),
      });
    });
    socket.on("error", reject);
  });
}

function derLength(n: number): Buffer {
  if (n < 128) return Buffer.from([n]);
  const bytes: number[] = [];
  for (let v = n; v > 0; v >>= 8) bytes.unshift(v & 0xff);
  return Buffer.from([0x80 | bytes.length, ...bytes]);
}

function derTag(tag: number, content: Buffer): Buffer {
  return Buffer.concat([
    Buffer.from([tag]),
    derLength(content.length),
    content,
  ]);
}

function derSeq(...items: Buffer[]): Buffer {
  return derTag(0x30, Buffer.concat(items));
}

function derInt(buf: Buffer): Buffer {
  const padded = buf[0]! & 0x80 ? Buffer.concat([Buffer.from([0]), buf]) : buf;
  return derTag(0x02, padded);
}

function derOid(oid: string): Buffer {
  const parts = oid.split(".").map(Number);
  const out = [parts[0]! * 40 + parts[1]!];
  for (let i = 2; i < parts.length; i += 1) {
    let v = parts[i]!;
    const enc = [v & 0x7f];
    v >>= 7;
    while (v > 0) {
      enc.unshift((v & 0x7f) | 0x80);
      v >>= 7;
    }
    out.push(...enc);
  }
  return derTag(0x06, Buffer.from(out));
}

function derUtcTime(date: Date): Buffer {
  const pad = (n: number) => String(n).padStart(2, "0");
  const text =
    String(date.getUTCFullYear()).slice(-2) +
    pad(date.getUTCMonth() + 1) +
    pad(date.getUTCDate()) +
    pad(date.getUTCHours()) +
    pad(date.getUTCMinutes()) +
    pad(date.getUTCSeconds()) +
    "Z";
  return derTag(0x17, Buffer.from(text, "ascii"));
}

function createLoopbackSelfSignedCert(): {
  readonly key: string;
  readonly cert: string;
} {
  const { publicKey, privateKey } = crypto.generateKeyPairSync("rsa", {
    modulusLength: 2048,
  });
  const spki = publicKey.export({ type: "spki", format: "der" });
  const sha256WithRsa = derSeq(
    derOid("1.2.840.113549.1.1.11"),
    derTag(0x05, Buffer.alloc(0)),
  );
  const subject = derSeq(
    derTag(
      0x31,
      derSeq(derOid("2.5.4.3"), derTag(0x0c, Buffer.from("127.0.0.1", "utf8"))),
    ),
  );
  const now = new Date(Date.now() - 60_000);
  const later = new Date(Date.now() + 86_400_000);
  const sanExt = derSeq(
    derOid("2.5.29.17"),
    derTag(0x04, derSeq(derTag(0x87, Buffer.from([127, 0, 0, 1])))),
  );
  const bcExt = derSeq(
    derOid("2.5.29.19"),
    derTag(0x01, Buffer.from([0xff])),
    derTag(0x04, derSeq(derTag(0x01, Buffer.from([0xff])))),
  );
  const tbs = derSeq(
    derTag(0xa0, derInt(Buffer.from([2]))),
    derInt(crypto.randomBytes(8)),
    sha256WithRsa,
    subject,
    derSeq(derUtcTime(now), derUtcTime(later)),
    subject,
    spki,
    derTag(0xa3, derSeq(bcExt, sanExt)),
  );
  const sig = crypto.sign("sha256", tbs, privateKey);
  const certDer = derSeq(
    tbs,
    sha256WithRsa,
    derTag(0x03, Buffer.concat([Buffer.from([0]), sig])),
  );
  const cert =
    "-----BEGIN CERTIFICATE-----\n" +
    certDer
      .toString("base64")
      .match(/.{1,64}/g)!
      .join("\n") +
    "\n-----END CERTIFICATE-----\n";
  const key = privateKey.export({ type: "pkcs8", format: "pem" }).toString();
  return { key, cert };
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
    const { https: port } = await proxy.ensureStarted();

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
    const { https: port } = await proxy.ensureStarted();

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
    const { http: port } = await proxy.ensureStarted();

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

  it("enforces local SSRF screening on non-Fake-IP / literal targets and delegates synthetic Fake-IP (198.18/15) non-literal domains to explicit upstream proxies", async () => {
    const seenConnects: { authority: string; auth?: string }[] = [];
    const seenHttp: { url: string; host?: string; auth?: string }[] = [];

    const upstreamProxy = http.createServer((req, res) => {
      seenHttp.push({
        url: req.url ?? "",
        host: req.headers.host,
        auth: req.headers["proxy-authorization"],
      });
      res.writeHead(200, { "content-type": "text/plain" });
      res.end("via-clash-http-proxy");
    });
    upstreamProxy.on("connect", (req, clientSocket, head) => {
      seenConnects.push({
        authority: req.url ?? "",
        auth: req.headers["proxy-authorization"],
      });
      clientSocket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
      if (head.length > 0) clientSocket.write(head);
      clientSocket.end(`CLASH-TUNNEL:${req.url ?? ""}`);
    });
    await new Promise<void>((resolve) =>
      upstreamProxy.listen(0, "127.0.0.1", resolve),
    );
    disposables.push(() => {
      upstreamProxy.close();
    });
    const upstreamPort = (upstreamProxy.address() as net.AddressInfo).port;

    const resolveHost = vi.fn(async (hostname: string) => {
      if (hostname === "127.0.0.1.nip.io") return ["127.0.0.1"];
      if (hostname === "169.254.169.254.nip.io") return ["169.254.169.254"];
      if (hostname === "mixed-fakeip.example")
        return ["198.18.0.42", "10.0.0.5"];
      if (hostname === "google.com") return ["198.18.0.42"];
      return ["93.184.216.34"];
    });

    const proxy = new ArtifactPreviewProxy({
      serverUrl: () => "http://127.0.0.1:3100",
      resolveHost,
      proxyEnv: {
        HTTPS_PROXY: `http://alice:s3cr3t@127.0.0.1:${upstreamPort}`,
        HTTP_PROXY: `http://alice:s3cr3t@127.0.0.1:${upstreamPort}`,
        NO_PROXY: "direct-only.example",
      },
      connectSocket: (opts) => {
        const host = "host" in opts ? String(opts.host) : "";
        return fakeConnectedSocket(host, `DIRECT:${host}`);
      },
    });
    disposables.push(() => proxy.dispose());
    const ports = await proxy.ensureStarted();
    const port = ports.https;

    // Literal non-public IPs (including literal 198.18.x.x), non-Fake-IP DNS
    // answers resolving to loopback/metadata/private IPs, and mixed Fake-IP +
    // private answers are always blocked locally with 403 and NEVER reach the
    // upstream proxy.
    expect(await sendRawConnect(port, "127.0.0.1.nip.io:7797")).toContain(
      "HTTP/1.1 403 Forbidden",
    );
    expect(await sendRawConnect(port, "169.254.169.254.nip.io:80")).toContain(
      "HTTP/1.1 403 Forbidden",
    );
    expect(await sendRawConnect(port, "mixed-fakeip.example:443")).toContain(
      "HTTP/1.1 403 Forbidden",
    );
    expect(await sendRawConnect(port, "198.18.0.42:443")).toContain(
      "HTTP/1.1 403 Forbidden",
    );
    expect(await sendRawConnect(port, "0x7f000001:443")).toContain(
      "HTTP/1.1 403 Forbidden",
    );
    expect(seenConnects).toHaveLength(0);
    expect(seenHttp).toHaveLength(0);

    // Explicit Fake-IP trust boundary: when an explicit upstream proxy is active
    // and host DNS emits only synthetic Fake-IP (198.18.0.0/15) for a non-literal
    // domain, forward by original domain name and delegate final DNS/loopback
    // enforcement to the user's configured upstream proxy.
    const tunneled = await sendRawConnect(port, "google.com:443");
    expect(tunneled).toContain("HTTP/1.1 200 Connection Established");
    expect(tunneled).toContain("CLASH-TUNNEL:google.com:443");
    expect(seenConnects).toEqual([
      {
        authority: "google.com:443",
        auth: `Basic ${Buffer.from("alice:s3cr3t").toString("base64")}`,
      },
    ]);

    // Plain HTTP request forwards through the upstream HTTP proxy preserving Host.
    const httpRes = await sendProxyHttp(
      ports.http,
      "http://cdn.example.com/app.js?v=2",
    );
    expect(httpRes).toEqual({ statusCode: 200, body: "via-clash-http-proxy" });
    expect(seenHttp).toEqual([
      {
        url: "http://cdn.example.com/app.js?v=2",
        host: "cdn.example.com",
        auth: `Basic ${Buffer.from("alice:s3cr3t").toString("base64")}`,
      },
    ]);

    // NO_PROXY match takes the direct DNS-pinned path instead of upstream proxy.
    const directRes = await sendRawConnect(port, "direct-only.example:443");
    expect(directRes).toContain("HTTP/1.1 200 Connection Established");
    expect(directRes).toContain("DIRECT:93.184.216.34");
    expect(seenConnects).toHaveLength(1);
  });

  it("tunnels validated domains via SOCKS5 (ATYP=DOMAIN + RFC 1929 auth) and SOCKS4a, and fails closed on proxy errors or self-loops", async () => {
    const socks5Requests: {
      atyp: number;
      host: string;
      port: number;
      user?: string;
    }[] = [];
    const socks5Server = net.createServer((socket) => {
      let state: "greeting" | "auth" | "request" | "done" = "greeting";
      let buf: Buffer = Buffer.alloc(0);
      let authedUser: string | undefined;
      socket.on("data", (chunk) => {
        if (state === "done") return;
        const data = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk);
        buf = Buffer.concat([buf, data]);
        while (state !== "done") {
          if (state === "greeting") {
            if (buf.length < 2) return;
            const nMethods = buf[1]!;
            if (buf.length < 2 + nMethods) return;
            const methods = buf.subarray(2, 2 + nMethods);
            buf = buf.subarray(2 + nMethods);
            if (methods.includes(0x02)) {
              socket.write(Buffer.from([0x05, 0x02]));
              state = "auth";
            } else {
              socket.write(Buffer.from([0x05, 0x00]));
              state = "request";
            }
          } else if (state === "auth") {
            if (buf.length < 2) return;
            const uLen = buf[1]!;
            if (buf.length < 2 + uLen + 1) return;
            const pLen = buf[2 + uLen]!;
            if (buf.length < 2 + uLen + 1 + pLen) return;
            authedUser = buf.subarray(2, 2 + uLen).toString("utf8");
            buf = buf.subarray(2 + uLen + 1 + pLen);
            socket.write(Buffer.from([0x01, 0x00]));
            state = "request";
          } else if (state === "request") {
            if (buf.length < 4) return;
            const atyp = buf[3]!;
            let host: string;
            let offset = 4;
            if (atyp === 0x01) {
              if (buf.length < offset + 6) return;
              host = [...buf.subarray(offset, offset + 4)].join(".");
              offset += 4;
            } else if (atyp === 0x03) {
              if (buf.length < offset + 1) return;
              const len = buf[offset]!;
              if (buf.length < offset + 1 + len + 2) return;
              host = buf
                .subarray(offset + 1, offset + 1 + len)
                .toString("utf8");
              offset += 1 + len;
            } else {
              socket.destroy();
              return;
            }
            const dstPort = buf.readUInt16BE(offset);
            offset += 2;
            buf = buf.subarray(offset);
            socks5Requests.push({
              atyp,
              host,
              port: dstPort,
              ...(authedUser ? { user: authedUser } : {}),
            });
            socket.write(
              Buffer.from([0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0]),
            );
            state = "done";
            if (dstPort === 80) {
              let reqText = "";
              socket.on("data", (httpChunk) => {
                reqText += httpChunk.toString("utf8");
                if (reqText.includes("\r\n\r\n")) {
                  socket.end(
                    "HTTP/1.1 200 OK\r\nContent-Length: 13\r\nConnection: close\r\n\r\nvia-socks5-ok",
                  );
                }
              });
            } else {
              socket.end(`SOCKS5-OK:${host}:${dstPort}`);
            }
          }
        }
      });
    });
    await new Promise<void>((resolve) =>
      socks5Server.listen(0, "127.0.0.1", resolve),
    );
    disposables.push(() => {
      socks5Server.close();
    });
    const socks5Port = (socks5Server.address() as net.AddressInfo).port;

    const socks4Requests: { dstIp: string; host?: string; port: number }[] = [];
    const socks4Server = net.createServer((socket) => {
      let buf: Buffer = Buffer.alloc(0);
      socket.on("data", (chunk) => {
        const data = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk);
        buf = Buffer.concat([buf, data]);
        if (buf.length < 9) return;
        const dstPort = buf.readUInt16BE(2);
        const dstIp = [...buf.subarray(4, 8)].join(".");
        const userEnd = buf.indexOf(0, 8);
        if (userEnd === -1) return;
        let host: string | undefined;
        if (dstIp === "0.0.0.1") {
          const hostEnd = buf.indexOf(0, userEnd + 1);
          if (hostEnd === -1) return;
          host = buf.subarray(userEnd + 1, hostEnd).toString("utf8");
        }
        socks4Requests.push({
          dstIp,
          port: dstPort,
          ...(host ? { host } : {}),
        });
        socket.write(Buffer.from([0x00, 0x5a, 0, 0, 0, 0, 0, 0]));
        socket.end(`SOCKS4A-OK:${host ?? dstIp}:${dstPort}`);
      });
    });
    await new Promise<void>((resolve) =>
      socks4Server.listen(0, "127.0.0.1", resolve),
    );
    disposables.push(() => {
      socks4Server.close();
    });
    const socks4Port = (socks4Server.address() as net.AddressInfo).port;

    // 1. Authenticated SOCKS5 via env proxy: domains use ATYP=0x03, literal IPv4 uses ATYP=0x01, plain HTTP tunnels cleanly.
    const socks5Proxy = new ArtifactPreviewProxy({
      serverUrl: () => "http://127.0.0.1:3100",
      resolveHost: async () => ["198.18.0.99"],
      proxyEnv: {
        ALL_PROXY: `socks5h://bob:pw@127.0.0.1:${socks5Port}`,
      },
    });
    disposables.push(() => socks5Proxy.dispose());
    const p5 = await socks5Proxy.ensureStarted();

    const s5Domain = await sendRawConnect(p5.https, "openai.com:443");
    expect(s5Domain).toContain("HTTP/1.1 200 Connection Established");
    expect(s5Domain).toContain("SOCKS5-OK:openai.com:443");
    const s5Ip = await sendRawConnect(p5.https, "93.184.216.34:443");
    expect(s5Ip).toContain("SOCKS5-OK:93.184.216.34:443");
    const s5Http = await sendProxyHttp(p5.http, "http://cdn.example.com/hello");
    expect(s5Http).toEqual({ statusCode: 200, body: "via-socks5-ok" });
    expect(socks5Requests).toEqual([
      { atyp: 0x03, host: "openai.com", port: 443, user: "bob" },
      { atyp: 0x01, host: "93.184.216.34", port: 443, user: "bob" },
      { atyp: 0x03, host: "cdn.example.com", port: 80, user: "bob" },
    ]);

    // 2. PAC resolution returning SOCKS4 / error / self-loop across all 4 ports.
    let pacAnswer = `SOCKS4 127.0.0.1:${socks4Port}`;
    const pacProxy = new ArtifactPreviewProxy({
      serverUrl: () => "http://127.0.0.1:3100",
      resolveHost: async () => ["93.184.216.34"],
      resolveProxy: async () => {
        if (pacAnswer === "THROW") throw new Error("PAC eval failed");
        return pacAnswer;
      },
    });
    disposables.push(() => pacProxy.dispose());
    const p4 = await pacProxy.ensureStarted();

    const s4Resp = await sendRawConnect(p4.https, "figma.com:443");
    expect(s4Resp).toContain("SOCKS4A-OK:figma.com:443");
    expect(socks4Requests).toEqual([
      { dstIp: "0.0.0.1", host: "figma.com", port: 443 },
    ]);

    // SOCKS4 rejects IPv6 literal targets fail-closed with 502.
    expect(
      await sendRawConnect(
        p4.https,
        "[2606:2800:220:1:248:1893:25c8:1946]:443",
      ),
    ).toContain("HTTP/1.1 502 Bad Gateway");

    // Self-loop proxy configs (canonical and alternate loopback spellings across
    // all 4 scheme listeners) fail closed with 502 instead of recursing.
    for (const selfLoopEntry of [
      `PROXY 127.0.0.1:${p4.http}`,
      `PROXY 127.0.0.1:${p4.https}`,
      `PROXY 127.0.0.1:${p4.ws}`,
      `PROXY 127.0.0.1:${p4.wss}`,
      `PROXY 127.1:${p4.https}`,
      `PROXY 127.0.1:${p4.https}`,
      `PROXY 0x7f000001:${p4.https}`,
      `PROXY 0177.0.0.1:${p4.https}`,
      `PROXY 2130706433:${p4.https}`,
      `PROXY [::ffff:127.0.0.1]:${p4.https}`,
      `PROXY [::ffff:7f00:1]:${p4.https}`,
      `PROXY [0:0:0:0:0:0:0:1]:${p4.https}`,
      `PROXY 0.0.0.0:${p4.https}`,
      `PROXY sub.localhost:${p4.https}`,
    ]) {
      pacAnswer = selfLoopEntry;
      expect(await sendRawConnect(p4.https, "figma.com:443")).toContain(
        "HTTP/1.1 502 Bad Gateway",
      );
    }

    // Non-loopback corporate/LAN proxies remain eligible even on matching ports.
    expect(isLoopbackProxyHost("10.0.0.5")).toBe(false);
    expect(isLoopbackProxyHost("192.168.1.2")).toBe(false);
    expect(isLoopbackProxyHost("proxy.corp.example")).toBe(false);

    // PAC lookup error fails closed with 502 instead of silently bypassing proxy.
    pacAnswer = "THROW";
    expect(await sendRawConnect(p4.https, "figma.com:443")).toContain(
      "HTTP/1.1 502 Bad Gateway",
    );
  });

  it("handles direct ws:// and http:// WebSocket upgrades with DNS pinning, header hygiene, bidirectional streaming, and SSRF/non-101 guards", async () => {
    const receivedUpgrades: Array<{
      url: string;
      headers: http.IncomingHttpHeaders;
    }> = [];
    const originServer = http.createServer((_req, res) => {
      res.writeHead(404);
      res.end();
    });
    originServer.on("upgrade", (req, socket, head) => {
      receivedUpgrades.push({ url: req.url ?? "", headers: req.headers });
      if (req.url === "/reject") {
        socket.end(
          "HTTP/1.1 401 Unauthorized\r\nContent-Length: 6\r\nConnection: close\r\n\r\ndenied",
        );
        return;
      }
      socket.write(
        [
          "HTTP/1.1 101 Switching Protocols",
          "Upgrade: websocket",
          "Connection: Upgrade",
          "Sec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo=",
          "Sec-WebSocket-Protocol: chat.v1",
          "",
          "",
        ].join("\r\n"),
      );
      let collected = head.toString("utf8");
      if (collected.includes("END")) {
        socket.end(`DIRECT-WS:${collected}`);
        return;
      }
      socket.on("data", (chunk) => {
        collected += chunk.toString("utf8");
        if (collected.includes("END")) {
          socket.end(`DIRECT-WS:${collected}`);
        }
      });
    });
    await new Promise<void>((resolve) =>
      originServer.listen(0, "127.0.0.1", resolve),
    );
    disposables.push(() => {
      originServer.close();
    });
    const originPort = (originServer.address() as net.AddressInfo).port;

    const connectCalls: NetConnectOpts[] = [];
    let simulateNonPublicPeer = false;
    const resolveHost = vi.fn(async (hostname: string) => {
      if (hostname === "127.0.0.1.nip.io") return ["127.0.0.1"];
      if (hostname === "169.254.169.254.nip.io") return ["169.254.169.254"];
      if (hostname === "10.0.0.1.nip.io") return ["10.0.0.1"];
      if (hostname === "dns-fail.invalid") throw new Error("ENOTFOUND");
      return ["93.184.216.34"];
    });

    const proxy = new ArtifactPreviewProxy({
      serverUrl: () => "https://linger.example:443",
      resolveHost,
      connectSocket: (opts) => {
        connectCalls.push(opts);
        const real = net.connect({ host: "127.0.0.1", port: originPort });
        if (!simulateNonPublicPeer) {
          Object.defineProperty(real, "remoteAddress", {
            get: () => "93.184.216.34",
            configurable: true,
          });
        }
        return real;
      },
    });
    disposables.push(() => proxy.dispose());
    const { ws: port } = await proxy.ensureStarted();

    // 1. Direct ws:// upgrade pins to 93.184.216.34:80, preserves WebSocket
    // headers, strips proxy/custom hop headers, and bridges pipelined + live bytes.
    const wsRes = await sendRawUpgrade(
      port,
      "ws://chat.example.com/room?id=1",
      {
        hostHeader: "chat.example.com",
        pipelinedHead: "HEAD+",
        clientPayload: "BODY-END",
      },
    );
    expect(wsRes.responseHead).toContain("HTTP/1.1 101 Switching Protocols");
    expect(wsRes.responseHead).toContain("Upgrade: websocket");
    expect(wsRes.responseHead).toContain("Sec-WebSocket-Protocol: chat.v1");
    expect(wsRes.tunnelData).toBe("DIRECT-WS:HEAD+BODY-END");
    expect(connectCalls).toEqual([
      { host: "93.184.216.34", port: 80, family: 4 },
    ]);
    expect(receivedUpgrades[0]).toMatchObject({
      url: "/room?id=1",
      headers: {
        host: "chat.example.com",
        connection: "Upgrade",
        upgrade: "websocket",
        "sec-websocket-key": "dGhlIHNhbXBsZSBub25jZQ==",
        "sec-websocket-version": "13",
        "sec-websocket-protocol": "chat.v1",
      },
    });
    expect(receivedUpgrades[0]!.headers["proxy-authorization"]).toBeUndefined();
    expect(receivedUpgrades[0]!.headers["proxy-connection"]).toBeUndefined();
    expect(receivedUpgrades[0]!.headers["x-secret-hop"]).toBeUndefined();

    // 2. Absolute-URI http:// Upgrade form works identically.
    const httpUpgradeRes = await sendRawUpgrade(
      port,
      "http://chat.example.com:8080/events",
      {
        hostHeader: "chat.example.com:8080",
        clientPayload: "HTTP-UPGRADE-END",
      },
    );
    expect(httpUpgradeRes.responseHead).toContain(
      "HTTP/1.1 101 Switching Protocols",
    );
    expect(httpUpgradeRes.tunnelData).toBe("DIRECT-WS:HTTP-UPGRADE-END");
    expect(connectCalls[1]).toEqual({
      host: "93.184.216.34",
      port: 8080,
      family: 4,
    });

    // 3. Non-101 upstream rejection is forwarded cleanly with Connection: close.
    const rejected = await sendRawUpgrade(
      port,
      "ws://chat.example.com/reject",
      { hostHeader: "chat.example.com" },
    );
    expect(rejected.responseHead).toContain("HTTP/1.1 401 Unauthorized");
    expect(rejected.tunnelData).toBe("denied");

    // 4. Origin-form, plaintext wss://, DNS aliases, RFC 1918, metadata,
    // alternate numeric IP, main server host:port, and DNS failure are blocked.
    const beforeBlocked = connectCalls.length;
    for (const badTarget of [
      "/ws",
      "wss://chat.example.com/ws",
      "ws://127.0.0.1.nip.io:7797/ws",
      "ws://169.254.169.254.nip.io/ws",
      "ws://10.0.0.1.nip.io/ws",
      "ws://0x7f000001:7797/ws",
      "ws://linger.example:443/ws",
      "ws://dns-fail.invalid/ws",
    ]) {
      const blocked = await sendRawUpgrade(port, badTarget, {
        hostHeader: "chat.example.com",
      });
      expect(blocked.responseHead).toContain("HTTP/1.1 403 Forbidden");
    }
    expect(connectCalls).toHaveLength(beforeBlocked);

    // 5. Defense-in-depth blocks direct upgrade if connected socket peer is 127.0.0.1.
    simulateNonPublicPeer = true;
    const peerBlocked = await sendRawUpgrade(
      port,
      "ws://chat.example.com/room",
      { hostHeader: "chat.example.com", clientPayload: "NEVER-END" },
    );
    expect(peerBlocked.responseHead).toContain("HTTP/1.1 403 Forbidden");
    expect(peerBlocked.tunnelData).toBe("");
  });

  it("tunnels ws:// upgrades, ws:// CONNECT:80, and wss:// CONNECT:443 through explicit HTTP, HTTPS (TLS), SOCKS5, and PAC/Clash upstream proxies while keeping plain HTTP hop-by-hop stripping intact", async () => {
    const httpProxyConnects: Array<{
      authority: string;
      auth?: string;
      innerUpgradeReq?: string;
    }> = [];
    const httpProxyPlainHeaders: http.IncomingHttpHeaders[] = [];
    const httpUpstream = http.createServer((req, res) => {
      httpProxyPlainHeaders.push(req.headers);
      res.writeHead(200, { "content-type": "text/plain" });
      res.end("plain-http-ok");
    });
    httpUpstream.on("connect", (req, socket, head) => {
      const entry: (typeof httpProxyConnects)[number] = {
        authority: req.url ?? "",
        auth: req.headers["proxy-authorization"],
      };
      httpProxyConnects.push(entry);
      socket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
      let buf = head.toString("utf8");
      let upgraded = false;
      let frameBuf = "";
      const handleChunk = (): void => {
        if (entry.authority.endsWith(":80") && buf.startsWith("GET ")) {
          if (!upgraded) {
            const idx = buf.indexOf("\r\n\r\n");
            if (idx === -1) return;
            entry.innerUpgradeReq = buf.slice(0, idx);
            frameBuf = buf.slice(idx + 4);
            upgraded = true;
            socket.write(
              "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n",
            );
            if (frameBuf.includes("END")) {
              socket.end(`HTTP-PROXY-WS:${frameBuf}`);
            }
            return;
          }
          if (frameBuf.includes("END")) {
            socket.end(`HTTP-PROXY-WS:${frameBuf}`);
          }
          return;
        }
        if (buf.includes("END")) {
          socket.end(`HTTP-CONNECT:${entry.authority}:${buf}`);
        }
      };
      if (buf.length > 0) handleChunk();
      socket.on("data", (chunk) => {
        const text = chunk.toString("utf8");
        if (upgraded) {
          frameBuf += text;
        } else {
          buf += text;
        }
        handleChunk();
      });
    });
    await new Promise<void>((resolve) =>
      httpUpstream.listen(0, "127.0.0.1", resolve),
    );
    disposables.push(() => {
      httpUpstream.close();
    });
    const httpUpstreamPort = (httpUpstream.address() as net.AddressInfo).port;

    // Real TLS HTTPS upstream proxy handling HTTP requests and RFC 6455 CONNECT
    // tunnels for both ws:// (port 80) and wss:// (port 443).
    const { key, cert } = createLoopbackSelfSignedCert();
    const httpsProxyConnects: Array<{
      authority: string;
      auth?: string;
      innerUpgradeReq?: string;
    }> = [];
    const httpsUpstream = https.createServer({ key, cert }, (_req, res) => {
      res.writeHead(200);
      res.end("https-proxy-ok");
    });
    httpsUpstream.on("connect", (req, socket, head) => {
      const entry: (typeof httpsProxyConnects)[number] = {
        authority: req.url ?? "",
        auth: req.headers["proxy-authorization"],
      };
      httpsProxyConnects.push(entry);
      socket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
      let buf = head.toString("utf8");
      let upgraded = false;
      let frameBuf = "";
      const handleChunk = (): void => {
        if (entry.authority.endsWith(":80") && buf.startsWith("GET ")) {
          if (!upgraded) {
            const idx = buf.indexOf("\r\n\r\n");
            if (idx === -1) return;
            entry.innerUpgradeReq = buf.slice(0, idx);
            frameBuf = buf.slice(idx + 4);
            upgraded = true;
            socket.write(
              "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n",
            );
            if (frameBuf.includes("END")) {
              socket.end(`HTTPS-PROXY-WS:${frameBuf}`);
            }
            return;
          }
          if (frameBuf.includes("END")) {
            socket.end(`HTTPS-PROXY-WS:${frameBuf}`);
          }
          return;
        }
        if (buf.includes("END")) {
          socket.end(`HTTPS-WSS:${entry.authority}:${buf}`);
        }
      };
      if (buf.length > 0) handleChunk();
      socket.on("data", (chunk) => {
        const text = chunk.toString("utf8");
        if (upgraded) {
          frameBuf += text;
        } else {
          buf += text;
        }
        handleChunk();
      });
    });
    await new Promise<void>((resolve) =>
      httpsUpstream.listen(0, "127.0.0.1", resolve),
    );
    disposables.push(() => {
      httpsUpstream.close();
    });
    const httpsUpstreamPort = (httpsUpstream.address() as net.AddressInfo).port;

    // Real SOCKS5 upstream proxy speaking HTTP/1.1 101 Upgrade inside tunnel for port 80
    // and raw wss:// echo inside tunnel for port 443.
    const socks5Seen: Array<{
      atyp: number;
      host: string;
      port: number;
      user?: string;
      rawUpgradeReq?: string;
    }> = [];
    const socks5Server = net.createServer((socket) => {
      let phase: "greeting" | "auth" | "request" | "tunnel" = "greeting";
      let buf = Buffer.alloc(0);
      let authedUser: string | undefined;
      let targetEntry: (typeof socks5Seen)[number] | undefined;
      let upgraded = false;
      let reqBuf = "";
      let frameBuf = "";
      socket.on("data", (chunk) => {
        const data = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk);
        if (phase === "tunnel") {
          if (targetEntry!.port === 443) {
            frameBuf += data.toString("utf8");
            if (frameBuf.includes("END")) {
              socket.end(`SOCKS5-WSS:${targetEntry!.host}:${frameBuf}`);
            }
            return;
          }
          if (!upgraded) {
            reqBuf += data.toString("utf8");
            const idx = reqBuf.indexOf("\r\n\r\n");
            if (idx === -1) return;
            targetEntry!.rawUpgradeReq = reqBuf.slice(0, idx);
            frameBuf = reqBuf.slice(idx + 4);
            upgraded = true;
            socket.write(
              "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n",
            );
            if (frameBuf.includes("END")) {
              socket.end(`SOCKS5-WS:${targetEntry!.host}:${frameBuf}`);
            }
            return;
          }
          frameBuf += data.toString("utf8");
          if (frameBuf.includes("END")) {
            socket.end(`SOCKS5-WS:${targetEntry!.host}:${frameBuf}`);
          }
          return;
        }

        buf = Buffer.concat([buf, data]);
        while (phase !== "tunnel") {
          if (phase === "greeting") {
            if (buf.length < 2) return;
            const nMethods = buf[1]!;
            if (buf.length < 2 + nMethods) return;
            const methods = buf.subarray(2, 2 + nMethods);
            buf = buf.subarray(2 + nMethods);
            if (methods.includes(0x02)) {
              socket.write(Buffer.from([0x05, 0x02]));
              phase = "auth";
            } else {
              socket.write(Buffer.from([0x05, 0x00]));
              phase = "request";
            }
          } else if (phase === "auth") {
            if (buf.length < 2) return;
            const uLen = buf[1]!;
            if (buf.length < 2 + uLen + 1) return;
            const pLen = buf[2 + uLen]!;
            if (buf.length < 2 + uLen + 1 + pLen) return;
            authedUser = buf.subarray(2, 2 + uLen).toString("utf8");
            buf = buf.subarray(2 + uLen + 1 + pLen);
            socket.write(Buffer.from([0x01, 0x00]));
            phase = "request";
          } else if (phase === "request") {
            if (buf.length < 4) return;
            const atyp = buf[3]!;
            let offset = 4;
            let host: string;
            if (atyp === 0x03) {
              if (buf.length < offset + 1) return;
              const len = buf[offset]!;
              if (buf.length < offset + 1 + len + 2) return;
              host = buf
                .subarray(offset + 1, offset + 1 + len)
                .toString("utf8");
              offset += 1 + len;
            } else {
              socket.destroy();
              return;
            }
            const dstPort = buf.readUInt16BE(offset);
            offset += 2;
            buf = buf.subarray(offset);
            targetEntry = {
              atyp,
              host,
              port: dstPort,
              ...(authedUser ? { user: authedUser } : {}),
            };
            socks5Seen.push(targetEntry);
            socket.write(
              Buffer.from([0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0]),
            );
            phase = "tunnel";
          }
        }
      });
    });
    await new Promise<void>((resolve) =>
      socks5Server.listen(0, "127.0.0.1", resolve),
    );
    disposables.push(() => {
      socks5Server.close();
    });
    const socks5Port = (socks5Server.address() as net.AddressInfo).port;

    const resolveHost = vi.fn(async (hostname: string) => {
      if (hostname === "127.0.0.1.nip.io") return ["127.0.0.1"];
      if (hostname === "mixed-fakeip.example")
        return ["198.18.0.42", "10.0.0.5"];
      if (hostname === "google.com" || hostname === "openai.com")
        return ["198.18.0.42"];
      return ["93.184.216.34"];
    });

    // 1. Explicit HTTP upstream proxy (Clash Fake-IP) for ws:// + wss:// + plain HTTP check.
    const httpProxy = new ArtifactPreviewProxy({
      serverUrl: () => "http://127.0.0.1:3100",
      resolveHost,
      proxyEnv: {
        HTTP_PROXY: `http://clash:pw@127.0.0.1:${httpUpstreamPort}`,
        HTTPS_PROXY: `http://clash:pw@127.0.0.1:${httpUpstreamPort}`,
      },
    });
    disposables.push(() => httpProxy.dispose());
    const pHttp = await httpProxy.ensureStarted();

    expect(await httpProxy.hasUpstreamProxy("ws://google.com/live")).toBe(true);
    expect(await httpProxy.hasUpstreamProxy("wss://google.com/live")).toBe(
      true,
    );

    // SSRF & literal Fake-IP blocked BEFORE hitting upstream HTTP proxy.
    for (const blocked of [
      "ws://127.0.0.1.nip.io:7797/ws",
      "ws://198.18.0.42/ws",
      "ws://mixed-fakeip.example/ws",
    ]) {
      expect(
        (await sendRawUpgrade(pHttp.ws, blocked, { hostHeader: "blocked" }))
          .responseHead,
      ).toContain("HTTP/1.1 403 Forbidden");
    }
    expect(httpProxyConnects).toHaveLength(0);

    // Clash Fake-IP domain ws:// Upgrade tunnels via CONNECT google.com:80,
    // speaks origin-form Upgrade inside the tunnel without leaking Proxy-Auth,
    // and ws:// CONNECT:80 + wss:// CONNECT:443 also tunnel cleanly.
    const httpWs = await sendRawUpgrade(pHttp.ws, "ws://google.com/live?k=1", {
      hostHeader: "google.com",
      clientPayload: "CLASH-WS-END",
    });
    expect(httpWs.responseHead).toContain("HTTP/1.1 101 Switching Protocols");
    expect(httpWs.tunnelData).toBe("HTTP-PROXY-WS:CLASH-WS-END");
    expect(httpProxyConnects[0]).toMatchObject({
      authority: "google.com:80",
      auth: `Basic ${Buffer.from("clash:pw").toString("base64")}`,
    });
    expect(httpProxyConnects[0]!.innerUpgradeReq).toContain(
      "GET /live?k=1 HTTP/1.1",
    );
    expect(httpProxyConnects[0]!.innerUpgradeReq?.toLowerCase()).toContain(
      "upgrade: websocket",
    );
    expect(httpProxyConnects[0]!.innerUpgradeReq?.toLowerCase()).not.toContain(
      "proxy-authorization",
    );

    const httpWsConnect = await sendRawConnect(
      pHttp.ws,
      "google.com:80",
      "CHROMIUM-WS80-END",
    );
    expect(httpWsConnect).toContain("HTTP/1.1 200 Connection Established");
    expect(httpWsConnect).toContain(
      "HTTP-CONNECT:google.com:80:CHROMIUM-WS80-END",
    );

    const httpWss = await sendRawConnect(
      pHttp.wss,
      "google.com:443",
      "WSS-END",
    );
    expect(httpWss).toContain("HTTP/1.1 200 Connection Established");
    expect(httpWss).toContain("HTTP-CONNECT:google.com:443:WSS-END");

    // Plain HTTP request through the same proxy still strips hop-by-hop headers.
    await new Promise<void>((resolve, reject) => {
      const req = http.request(
        {
          host: "127.0.0.1",
          port: pHttp.http,
          method: "GET",
          path: "http://google.com/plain",
          headers: {
            host: "google.com",
            connection: "keep-alive, x-plain-hop",
            "x-plain-hop": "must-strip",
            "proxy-connection": "keep-alive",
          },
        },
        (res) => {
          res.resume();
          res.on("end", resolve);
        },
      );
      req.on("error", reject);
      req.end();
    });
    expect(httpProxyPlainHeaders).toHaveLength(1);
    expect(httpProxyPlainHeaders[0]!["x-plain-hop"]).toBeUndefined();
    expect(httpProxyPlainHeaders[0]!["proxy-connection"]).toBeUndefined();
    expect(httpProxyPlainHeaders[0]!.upgrade).toBeUndefined();

    // 2. Explicit HTTPS (TLS) upstream proxy for ws:// Upgrade and wss:// CONNECT.
    const httpsProxy = new ArtifactPreviewProxy({
      serverUrl: () => "http://127.0.0.1:3100",
      resolveHost,
      upstreamTlsCa: cert,
      proxyEnv: {
        HTTP_PROXY: `https://tlsuser:tlspw@127.0.0.1:${httpsUpstreamPort}`,
        HTTPS_PROXY: `https://tlsuser:tlspw@127.0.0.1:${httpsUpstreamPort}`,
      },
    });
    disposables.push(() => httpsProxy.dispose());
    const pHttps = await httpsProxy.ensureStarted();

    const httpsPlain = await sendProxyHttp(
      pHttps.http,
      "http://google.com/tls-http",
    );
    expect(httpsPlain).toEqual({ statusCode: 200, body: "https-proxy-ok" });

    const httpsWs = await sendRawUpgrade(pHttps.ws, "ws://google.com/tls-ws", {
      hostHeader: "google.com",
      clientPayload: "TLS-WS-END",
    });
    expect(httpsWs.responseHead).toContain("HTTP/1.1 101 Switching Protocols");
    expect(httpsWs.tunnelData).toBe("HTTPS-PROXY-WS:TLS-WS-END");
    expect(httpsProxyConnects[0]).toMatchObject({
      authority: "google.com:80",
      auth: `Basic ${Buffer.from("tlsuser:tlspw").toString("base64")}`,
    });
    expect(httpsProxyConnects[0]!.innerUpgradeReq).toContain(
      "GET /tls-ws HTTP/1.1",
    );
    expect(httpsProxyConnects[0]!.innerUpgradeReq?.toLowerCase()).toContain(
      "upgrade: websocket",
    );
    expect(httpsProxyConnects[0]!.innerUpgradeReq?.toLowerCase()).not.toContain(
      "proxy-authorization",
    );

    const httpsWss = await sendRawConnect(
      pHttps.wss,
      "google.com:443",
      "TLS-WSS-END",
    );
    expect(httpsWss).toContain("HTTP/1.1 200 Connection Established");
    expect(httpsWss).toContain("HTTPS-WSS:google.com:443:TLS-WSS-END");
    expect(httpsProxyConnects[1]).toEqual({
      authority: "google.com:443",
      auth: `Basic ${Buffer.from("tlsuser:tlspw").toString("base64")}`,
    });

    // 3. SOCKS5 upstream proxy (RFC 1929 auth + ATYP=DOMAIN) for ws:// and wss://.
    const socks5Proxy = new ArtifactPreviewProxy({
      serverUrl: () => "http://127.0.0.1:3100",
      resolveHost,
      proxyEnv: {
        ALL_PROXY: `socks5h://bob:pw@127.0.0.1:${socks5Port}`,
      },
    });
    disposables.push(() => socks5Proxy.dispose());
    const pSocks5 = await socks5Proxy.ensureStarted();

    const s5Ws = await sendRawUpgrade(pSocks5.ws, "ws://openai.com/realtime", {
      hostHeader: "openai.com",
      clientPayload: "S5-WS-END",
    });
    expect(s5Ws.responseHead).toContain("HTTP/1.1 101 Switching Protocols");
    expect(s5Ws.tunnelData).toBe("SOCKS5-WS:openai.com:S5-WS-END");
    expect(socks5Seen[0]).toMatchObject({
      atyp: 0x03,
      host: "openai.com",
      port: 80,
      user: "bob",
    });
    expect(socks5Seen[0]!.rawUpgradeReq?.toLowerCase()).toContain(
      "upgrade: websocket",
    );
    expect(socks5Seen[0]!.rawUpgradeReq?.toLowerCase()).toContain(
      "connection: upgrade",
    );
    expect(socks5Seen[0]!.rawUpgradeReq?.toLowerCase()).not.toContain(
      "proxy-authorization",
    );

    const s5Wss = await sendRawConnect(
      pSocks5.wss,
      "openai.com:443",
      "S5-WSS-END",
    );
    expect(s5Wss).toContain("HTTP/1.1 200 Connection Established");
    expect(s5Wss).toContain("SOCKS5-WSS:openai.com:S5-WSS-END");

    // 4. Inline Electron PAC + 4 scheme-specific listeners: zero-race concurrent
    // same-host:443 https:// + wss:// alongside ws:// (CONNECT & Upgrade) and http://,
    // plus preview-origin DIRECT boundary and abnormal/self-loop fail-closed checks.
    const seenPacUrls: string[] = [];
    let pacOverride: string | undefined;
    let resolveCount = 0;
    const staggeredResolveHost = vi.fn(async (hostname: string) => {
      resolveCount += 1;
      // Stagger async DNS completion so concurrent https:// and wss:// on
      // dual.example:443 genuinely overlap in flight.
      await new Promise<void>((resolve) =>
        setTimeout(resolve, resolveCount % 2 === 0 ? 15 : 5),
      );
      return resolveHost(hostname);
    });
    const pacProxy = new ArtifactPreviewProxy({
      serverUrl: () => "http://127.0.0.1:3100",
      resolveHost: staggeredResolveHost,
      upstreamTlsCa: cert,
      connectSocket: (opts) => {
        const host = "host" in opts ? String(opts.host) : "";
        return fakeConnectedSocket(host, `DIRECT-PAC:${host}`);
      },
      resolveProxy: async (targetUrl) => {
        seenPacUrls.push(targetUrl);
        if (pacOverride === "THROW") throw new Error("PAC failure");
        if (pacOverride) return pacOverride;
        if (targetUrl.startsWith("ws://")) {
          return `SOCKS5 127.0.0.1:${socks5Port}`;
        }
        if (targetUrl.startsWith("wss://")) {
          return `HTTPS 127.0.0.1:${httpsUpstreamPort}`;
        }
        if (targetUrl.startsWith("http://")) {
          return `PROXY 127.0.0.1:${httpUpstreamPort}`;
        }
        return "DIRECT";
      },
    });
    disposables.push(() => pacProxy.dispose());

    // Calling electronProxyConfig() before ensureStarted() fails fast.
    expect(() => pacProxy.electronProxyConfig("http://127.0.0.1:7799")).toThrow(
      /not been started/i,
    );

    const pPac = await pacProxy.ensureStarted();
    expect(new Set([pPac.http, pPac.https, pPac.ws, pPac.wss]).size).toBe(4);
    expect(pacProxy.port).toBe(pPac.http);
    expect(pacProxy.ports).toEqual(pPac);

    // Evaluate the real generated Electron PAC script in a sandboxed VM context.
    const electronCfg = pacProxy.electronProxyConfig("http://127.0.0.1:7799");
    expect(electronCfg.mode).toBe("pac_script");
    expect(electronCfg.pacScript).toMatch(
      /^data:application\/x-ns-proxy-autoconfig;charset=utf-8,/,
    );
    const decodedPac = decodeURIComponent(
      electronCfg.pacScript.slice(
        "data:application/x-ns-proxy-autoconfig;charset=utf-8,".length,
      ),
    );
    const pacSandbox: {
      FindProxyForURL?: (url: string, host: string) => string;
    } = {};
    vm.runInNewContext(decodedPac, pacSandbox);
    const evalPac = (url: string): string =>
      pacSandbox.FindProxyForURL!(url, "dual.example");
    const portFromPac = (url: string): number => {
      const directive = evalPac(url);
      const match = /^PROXY 127\.0\.0\.1:(\d+)$/.exec(directive);
      if (!match) {
        throw new Error(
          `Expected local proxy directive for ${url}, got ${directive}`,
        );
      }
      return Number(match[1]);
    };

    // Preview origin matches exact scheme+host+port only; spoofs and ws:// never get DIRECT.
    expect(
      evalPac("http://127.0.0.1:7799/v0/document-previews/tok/index.html"),
    ).toBe("DIRECT");
    expect(evalPac("http://127.0.0.1:7799")).toBe("DIRECT");
    expect(evalPac("http://127.0.0.1:7799?v=1")).toBe("DIRECT");
    expect(evalPac("http://127.0.0.1:7799.evil.com/x")).toBe(
      `PROXY 127.0.0.1:${pPac.http}`,
    );
    expect(evalPac("http://127.0.0.1:77990/x")).toBe(
      `PROXY 127.0.0.1:${pPac.http}`,
    );
    expect(evalPac("https://127.0.0.1:7799/x")).toBe(
      `PROXY 127.0.0.1:${pPac.https}`,
    );
    expect(evalPac("ws://127.0.0.1:7799/ws")).toBe(
      `PROXY 127.0.0.1:${pPac.ws}`,
    );
    expect(evalPac("wss://127.0.0.1:7799/ws")).toBe(
      `PROXY 127.0.0.1:${pPac.wss}`,
    );
    // Unknown/malformed schemes and invalid preview origins fail closed (never DIRECT).
    expect(evalPac("ftp://dual.example/file")).toBe(
      `PROXY 127.0.0.1:${pPac.https}`,
    );
    expect(evalPac("")).toBe(`PROXY 127.0.0.1:${pPac.https}`);
    const invalidPreviewPac = buildArtifactPreviewPacScript(
      pPac,
      "javascript:alert(1)",
    );
    expect(invalidPreviewPac).not.toContain('"DIRECT"');

    // Truly concurrent same-host:443 https:// + wss:// + ws:// (CONNECT & Upgrade) + http://
    // dispatched dynamically through the real PAC script (zero resolveConnectProtocol hook).
    const [
      pacHttp,
      pacWsUpgrade,
      pacHttpWsUpgrade,
      pacWsConnect,
      pacWss,
      pacHttpsDirect,
    ] = await Promise.all([
      sendProxyHttp(
        portFromPac("http://dual.example/api"),
        "http://dual.example/api",
      ),
      sendRawUpgrade(
        portFromPac("ws://dual.example/pac"),
        "ws://dual.example/pac",
        {
          hostHeader: "dual.example",
          clientPayload: "PAC-WS-END",
        },
      ),
      sendRawUpgrade(
        portFromPac("ws://dual.example/pac-http-ws"),
        "http://dual.example/pac-http-ws",
        {
          hostHeader: "dual.example",
          clientPayload: "PAC-HTTP-WS-END",
        },
      ),
      sendRawConnect(
        portFromPac("ws://dual.example:80/live"),
        "dual.example:80",
        "GET /c80 HTTP/1.1\r\nHost: dual.example\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\nPAC-WS80-END",
      ),
      sendRawConnect(
        portFromPac("wss://dual.example:443/live"),
        "dual.example:443",
        "PAC-WSS-END",
      ),
      sendRawConnect(
        portFromPac("https://dual.example:443/api"),
        "dual.example:443",
      ),
    ]);

    expect(pacHttp).toEqual({ statusCode: 200, body: "plain-http-ok" });
    expect(pacWsUpgrade.responseHead).toContain(
      "HTTP/1.1 101 Switching Protocols",
    );
    expect(pacWsUpgrade.tunnelData).toBe("SOCKS5-WS:dual.example:PAC-WS-END");
    expect(pacHttpWsUpgrade.responseHead).toContain(
      "HTTP/1.1 101 Switching Protocols",
    );
    expect(pacHttpWsUpgrade.tunnelData).toBe(
      "SOCKS5-WS:dual.example:PAC-HTTP-WS-END",
    );
    expect(pacWsConnect).toContain("HTTP/1.1 200 Connection Established");
    expect(pacWsConnect).toContain("SOCKS5-WS:dual.example:PAC-WS80-END");
    expect(pacWss).toContain("HTTP/1.1 200 Connection Established");
    expect(pacWss).toContain("HTTPS-WSS:dual.example:443:PAC-WSS-END");
    expect(pacHttpsDirect).toContain("HTTP/1.1 200 Connection Established");
    expect(pacHttpsDirect).toContain("DIRECT-PAC:93.184.216.34");

    // Verify every single scheme-preserved URL passed to upstream PAC/resolveProxy.
    expect([...seenPacUrls].sort()).toEqual(
      [
        "http://dual.example:80/",
        "ws://dual.example:80/",
        "ws://dual.example:80/",
        "ws://dual.example:80/",
        "wss://dual.example:443/",
        "https://dual.example:443/",
      ].sort(),
    );

    // hasUpstreamProxy also preserves original ws:/wss:/http:/https: schemes.
    seenPacUrls.length = 0;
    expect(await pacProxy.hasUpstreamProxy("http://dual.example/api")).toBe(
      true,
    );
    expect(await pacProxy.hasUpstreamProxy("ws://dual.example/live")).toBe(
      true,
    );
    expect(await pacProxy.hasUpstreamProxy("wss://dual.example/live")).toBe(
      true,
    );
    expect(await pacProxy.hasUpstreamProxy("https://dual.example/page")).toBe(
      false,
    );
    expect(seenPacUrls).toEqual([
      "http://dual.example:80/",
      "ws://dual.example:80/",
      "wss://dual.example:443/",
      "https://dual.example:443/",
    ]);

    // Abnormal fallbacks & self-loops across all 4 ports fail closed with 502.
    for (const ownPort of [pPac.http, pPac.https, pPac.ws, pPac.wss]) {
      pacOverride = `PROXY 127.1:${ownPort}`;
      expect(
        (
          await sendRawUpgrade(pPac.ws, "ws://openai.com/pac", {
            hostHeader: "openai.com",
          })
        ).responseHead,
      ).toContain("HTTP/1.1 502 Bad Gateway");
      expect(await sendRawConnect(pPac.wss, "openai.com:443")).toContain(
        "HTTP/1.1 502 Bad Gateway",
      );
    }

    pacOverride = "THROW";
    expect(
      (
        await sendRawUpgrade(pPac.ws, "ws://openai.com/pac", {
          hostHeader: "openai.com",
        })
      ).responseHead,
    ).toContain("HTTP/1.1 502 Bad Gateway");
    expect(await sendRawConnect(pPac.wss, "openai.com:443")).toContain(
      "HTTP/1.1 502 Bad Gateway",
    );

    pacOverride = "UNSUPPORTED 127.0.0.1:9999";
    expect(await sendRawConnect(pPac.https, "openai.com:443")).toContain(
      "HTTP/1.1 502 Bad Gateway",
    );

    // Unreachable closed upstream proxy port fails closed with 502.
    const deadServer = net.createServer();
    await new Promise<void>((resolve) =>
      deadServer.listen(0, "127.0.0.1", resolve),
    );
    const closedPort = (deadServer.address() as net.AddressInfo).port;
    await new Promise<void>((resolve) => deadServer.close(() => resolve()));
    pacOverride = `PROXY 127.0.0.1:${closedPort}`;
    expect(await sendRawConnect(pPac.wss, "openai.com:443")).toContain(
      "HTTP/1.1 502 Bad Gateway",
    );

    // After dispose(), electronProxyConfig() fails fast.
    pacProxy.dispose();
    expect(() => pacProxy.electronProxyConfig("http://127.0.0.1:7799")).toThrow(
      /not been started/i,
    );
  });

  it("handles client TCP resets during async CONNECT/UPGRADE without uncaught exceptions and closes rejected upgrade sockets without leaking FDs", async () => {
    let releaseConnectDns!: () => void;
    let releaseUpgradeDns!: () => void;
    let callIndex = 0;
    const resolveHost = vi.fn(async () => {
      callIndex += 1;
      if (callIndex === 1) {
        await new Promise<void>((resolve) => {
          releaseConnectDns = resolve;
        });
      } else if (callIndex === 2) {
        await new Promise<void>((resolve) => {
          releaseUpgradeDns = resolve;
        });
      }
      return ["93.184.216.34"];
    });

    const proxy = new ArtifactPreviewProxy({
      serverUrl: () => "http://127.0.0.1:3100",
      resolveHost,
      connectSocket: () => fakeConnectedSocket("93.184.216.34", "OK"),
    });
    disposables.push(() => proxy.dispose());
    const ports = await proxy.ensureStarted();

    const uncaught: Error[] = [];
    const onUncaught = (err: Error) => {
      uncaught.push(err);
    };
    process.on("uncaughtException", onUncaught);
    try {
      // 1. Abrupt TCP reset during pending CONNECT DNS resolution must not throw.
      const s1 = net.connect({ host: "127.0.0.1", port: ports.wss });
      await new Promise<void>((resolve) => s1.once("connect", resolve));
      s1.write(
        "CONNECT slow.example:443 HTTP/1.1\r\nHost: slow.example:443\r\n\r\n",
      );
      await vi.waitFor(() => expect(resolveHost).toHaveBeenCalledTimes(1));
      s1.resetAndDestroy();
      await new Promise<void>((resolve) => setTimeout(resolve, 25));
      releaseConnectDns();
      await vi.waitFor(() => expect(proxy.activeSocketCount).toBe(0));

      // 2. Abrupt TCP reset during pending UPGRADE DNS resolution must not throw.
      const s2 = net.connect({ host: "127.0.0.1", port: ports.ws });
      await new Promise<void>((resolve) => s2.once("connect", resolve));
      s2.write(
        "GET ws://slow.example/chat HTTP/1.1\r\nHost: slow.example\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n",
      );
      await vi.waitFor(() => expect(resolveHost).toHaveBeenCalledTimes(2));
      s2.resetAndDestroy();
      await new Promise<void>((resolve) => setTimeout(resolve, 25));
      releaseUpgradeDns();
      await vi.waitFor(() => expect(proxy.activeSocketCount).toBe(0));

      // 3. Rejected paused UPGRADE (403) resumes & closes cleanly without leaking activeSockets.
      const rejected = await sendRawUpgrade(
        ports.ws,
        "ws://127.0.0.1:7797/ws",
        {
          hostHeader: "127.0.0.1:7797",
        },
      );
      expect(rejected.responseHead).toContain("HTTP/1.1 403 Forbidden");
      await vi.waitFor(() => expect(proxy.activeSocketCount).toBe(0));
      expect(uncaught).toEqual([]);
    } finally {
      process.off("uncaughtException", onUncaught);
    }
  });

  it("enforces Fake-IP trust-boundary contract across HTTP, HTTPS CONNECT, WS Upgrade, and WSS CONNECT", async () => {
    // 1. Direct branch (no upstream proxy and NO_PROXY) MUST hard-block synthetic
    //    Fake-IP (198.18.0.0/15) across all 4 protocols with zero outbound dials.
    const directConnects: NetConnectOpts[] = [];
    const directHttpCalls: http.RequestOptions[] = [];
    const directProxy = new ArtifactPreviewProxy({
      serverUrl: () => "http://127.0.0.1:3100",
      resolveHost: async () => ["198.18.0.42"],
      proxyEnv: {},
      connectSocket: (opts) => {
        directConnects.push(opts);
        return fakeConnectedSocket("198.18.0.42", "SHOULD-NOT-DIAL");
      },
      httpRequest: (opts) => {
        directHttpCalls.push(opts);
        throw new Error("unexpected direct HTTP request for Fake-IP target");
      },
    });
    disposables.push(() => directProxy.dispose());
    const directPorts = await directProxy.ensureStarted();

    expect(
      (await sendProxyHttp(directPorts.http, "http://google.com/ok"))
        .statusCode,
    ).toBe(403);
    expect(await sendRawConnect(directPorts.https, "google.com:443")).toContain(
      "HTTP/1.1 403 Forbidden",
    );
    expect(
      (
        await sendRawUpgrade(directPorts.ws, "ws://google.com/chat", {
          hostHeader: "google.com",
        })
      ).responseHead,
    ).toContain("HTTP/1.1 403 Forbidden");
    expect(await sendRawConnect(directPorts.wss, "google.com:443")).toContain(
      "HTTP/1.1 403 Forbidden",
    );
    expect(directConnects).toEqual([]);
    expect(directHttpCalls).toEqual([]);

    // 2. Explicit upstream proxy branch:
    //    - Literal non-public IPs (including 198.18.x.x), localhost/*.localhost,
    //      main serverUrl, non-Fake-IP private DNS answers, and mixed Fake-IP +
    //      private answers are ALL hard-blocked locally across all 4 protocols
    //      with zero upstream proxy traffic.
    //    - NO_PROXY direct target resolving to 198.18.x.x is still blocked.
    //    - Non-literal public domains resolving only to synthetic 198.18.x.x
    //      succeed through the explicit upstream proxy across all 4 protocols
    //      (explicitly delegating final DNS/loopback checks to the upstream proxy).
    const upstreamHits: string[] = [];
    const upstreamProxy = http.createServer((req, res) => {
      upstreamHits.push(`HTTP:${req.url ?? ""}`);
      res.writeHead(200, { "Content-Type": "text/plain" });
      res.end(`UPSTREAM-HTTP:${req.headers.host ?? ""}`);
    });
    upstreamProxy.on("connect", (req, clientSocket, head) => {
      const authority = req.url ?? "";
      upstreamHits.push(`CONNECT:${authority}`);
      clientSocket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
      if (head.length > 0) clientSocket.write(head);
      if (authority.endsWith(":443")) {
        clientSocket.end(`UPSTREAM-TLS:${authority}`);
        return;
      }
      let buf = "";
      let upgraded = false;
      clientSocket.on("data", (chunk) => {
        buf += chunk.toString("utf8");
        if (!upgraded && buf.toLowerCase().includes("upgrade: websocket")) {
          upgraded = true;
          clientSocket.write(
            [
              "HTTP/1.1 101 Switching Protocols",
              "Upgrade: websocket",
              "Connection: Upgrade",
              "Sec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo=",
              "",
              "",
            ].join("\r\n"),
          );
          if (buf.includes("END")) {
            clientSocket.end(`UPSTREAM-WS:${authority}`);
          }
          return;
        }
        if (upgraded && buf.includes("END")) {
          clientSocket.end(`UPSTREAM-WS:${authority}`);
        }
      });
    });
    await new Promise<void>((resolve) =>
      upstreamProxy.listen(0, "127.0.0.1", resolve),
    );
    disposables.push(() => {
      upstreamProxy.close();
    });
    const upstreamPort = (upstreamProxy.address() as net.AddressInfo).port;

    const resolveHost = vi.fn(async (hostname: string) => {
      if (hostname === "127.0.0.1.nip.io") return ["127.0.0.1"];
      if (hostname === "private.internal") return ["10.0.0.5"];
      if (hostname === "mixed-fakeip.example")
        return ["198.18.0.42", "10.0.0.5"];
      if (hostname === "direct-fakeip.example") return ["198.18.0.42"];
      if (hostname === "google.com") return ["198.18.0.42"];
      return ["93.184.216.34"];
    });

    const proxied = new ArtifactPreviewProxy({
      serverUrl: () => "http://linger-main.example:3100",
      resolveHost,
      proxyEnv: {
        HTTP_PROXY: `http://127.0.0.1:${upstreamPort}`,
        HTTPS_PROXY: `http://127.0.0.1:${upstreamPort}`,
        NO_PROXY: "direct-fakeip.example",
      },
      connectSocket: (opts) => {
        directConnects.push(opts);
        return fakeConnectedSocket("198.18.0.42", "SHOULD-NOT-DIAL");
      },
    });
    disposables.push(() => proxied.dispose());
    const ports = await proxied.ensureStarted();

    const blockedTargets = [
      // Literal non-public & benchmark Fake-IP
      { host: "127.0.0.1", port: 3100 },
      { host: "0x7f000001", port: 3100 },
      { host: "[::1]", port: 3100 },
      { host: "198.18.0.42", port: 443 },
      // Localhost & main server origin
      { host: "localhost", port: 3100 },
      { host: "sub.localhost", port: 3100 },
      { host: "linger-main.example", port: 3100 },
      // Non-Fake-IP DNS private/loopback answers & mixed Fake-IP + private
      { host: "127.0.0.1.nip.io", port: 3100 },
      { host: "private.internal", port: 8080 },
      { host: "mixed-fakeip.example", port: 443 },
      // NO_PROXY direct route returning Fake-IP
      { host: "direct-fakeip.example", port: 443 },
    ];

    for (const target of blockedTargets) {
      const authority = `${target.host}:${target.port}`;
      const httpRes = await sendProxyHttp(
        ports.http,
        `http://${authority}/check`,
      );
      expect(httpRes.statusCode, `HTTP ${authority}`).toBe(403);

      const httpsRes = await sendRawConnect(ports.https, authority);
      expect(httpsRes, `HTTPS ${authority}`).toContain(
        "HTTP/1.1 403 Forbidden",
      );

      const wsRes = await sendRawUpgrade(ports.ws, `ws://${authority}/ws`, {
        hostHeader: authority,
      });
      expect(wsRes.responseHead, `WS ${authority}`).toContain(
        "HTTP/1.1 403 Forbidden",
      );

      const wssRes = await sendRawConnect(ports.wss, authority);
      expect(wssRes, `WSS ${authority}`).toContain("HTTP/1.1 403 Forbidden");
    }

    expect(upstreamHits).toEqual([]);
    expect(directConnects).toEqual([]);

    // Non-literal public domain resolving to synthetic Fake-IP passes across
    // all 4 protocols via the explicit upstream proxy.
    expect(await sendProxyHttp(ports.http, "http://google.com/ok")).toEqual({
      statusCode: 200,
      body: "UPSTREAM-HTTP:google.com",
    });
    const okHttps = await sendRawConnect(ports.https, "google.com:443");
    expect(okHttps).toContain("HTTP/1.1 200 Connection Established");
    expect(okHttps).toContain("UPSTREAM-TLS:google.com:443");

    const okWs = await sendRawUpgrade(ports.ws, "ws://google.com/chat", {
      hostHeader: "google.com",
      clientPayload: "FAKEIP-WS-END",
    });
    expect(okWs.responseHead).toContain("HTTP/1.1 101 Switching Protocols");
    expect(okWs.tunnelData).toBe("UPSTREAM-WS:google.com:80");

    const okWss = await sendRawConnect(ports.wss, "google.com:443");
    expect(okWss).toContain("HTTP/1.1 200 Connection Established");
    expect(okWss).toContain("UPSTREAM-TLS:google.com:443");

    expect(upstreamHits).toEqual([
      "HTTP:http://google.com/ok",
      "CONNECT:google.com:443",
      "CONNECT:google.com:80",
      "CONNECT:google.com:443",
    ]);
  });

  it("closes all already-bound and late-binding sibling listeners if #start() fails partially or is disposed mid-startup", async () => {
    // 1. Listener #3 fails with EMFILE while #1 and #2 already bound and #4
    //    finishes binding asynchronously after #3 rejected. Every fulfilled
    //    sibling server must be closed with zero leaked listeners, and a
    //    subsequent retry must succeed cleanly.
    const createdServers: http.Server[] = [];
    let callIndex = 0;
    let shouldFailThird = true;
    const proxy = new ArtifactPreviewProxy({
      serverUrl: () => "http://127.0.0.1:3100",
      createServer: (listener) => {
        const idx = callIndex;
        callIndex += 1;
        const server = http.createServer(listener);
        createdServers.push(server);
        if (shouldFailThird && idx === 2) {
          server.listen = ((..._args: unknown[]) => {
            queueMicrotask(() => {
              server.emit(
                "error",
                Object.assign(new Error("EMFILE: too many open files"), {
                  code: "EMFILE",
                }),
              );
            });
            return server;
          }) as typeof server.listen;
        } else if (shouldFailThird && idx === 3) {
          const origListen = server.listen.bind(server);
          server.listen = ((...args: unknown[]) => {
            setTimeout(() => {
              (origListen as (...a: unknown[]) => http.Server)(...args);
            }, 20);
            return server;
          }) as typeof origListen;
        }
        return server;
      },
    });
    disposables.push(() => proxy.dispose());

    await expect(proxy.ensureStarted()).rejects.toThrow("EMFILE");
    expect(proxy.ports).toBeUndefined();
    expect(createdServers).toHaveLength(4);
    await vi.waitFor(() => {
      for (const srv of createdServers) {
        expect(srv.listening).toBe(false);
      }
    });

    // Retry after transient failure binds all 4 ports cleanly.
    shouldFailThird = false;
    const recoveredPorts = await proxy.ensureStarted();
    expect(recoveredPorts.http).toBeGreaterThan(0);
    expect(recoveredPorts.https).toBeGreaterThan(0);
    expect(recoveredPorts.ws).toBeGreaterThan(0);
    expect(recoveredPorts.wss).toBeGreaterThan(0);

    // 2. Disposal while startup listeners are still binding closes all 4 servers.
    const disposedServers: http.Server[] = [];
    let releaseListen!: () => void;
    const listenGate = new Promise<void>((resolve) => {
      releaseListen = resolve;
    });
    const disposingProxy = new ArtifactPreviewProxy({
      serverUrl: () => "http://127.0.0.1:3100",
      createServer: (listener) => {
        const server = http.createServer(listener);
        disposedServers.push(server);
        const origListen = server.listen.bind(server);
        server.listen = ((...args: unknown[]) => {
          void listenGate.then(() => {
            (origListen as (...a: unknown[]) => http.Server)(...args);
          });
          return server;
        }) as typeof origListen;
        return server;
      },
    });
    const startPromise = disposingProxy.ensureStarted();
    disposingProxy.dispose();
    releaseListen();
    await expect(startPromise).rejects.toThrow("disposed during startup");
    expect(disposingProxy.ports).toBeUndefined();
    expect(disposedServers).toHaveLength(4);
    await vi.waitFor(() => {
      for (const srv of disposedServers) {
        expect(srv.listening).toBe(false);
      }
    });
  });

  it("rejects truncated upstream HTTP CONNECT, SOCKS5, and SOCKS4 handshakes without unshifting after end or crashing the process", async () => {
    const uncaught: Error[] = [];
    const onUncaught = (err: Error): void => {
      uncaught.push(err);
    };
    process.on("uncaughtException", onUncaught);
    disposables.push(() => {
      process.off("uncaughtException", onUncaught);
    });

    const startTruncatedServer = async (
      reply: Buffer | string,
    ): Promise<number> => {
      const server = net.createServer((socket) => {
        socket.once("data", () => {
          socket.end(reply);
        });
      });
      await new Promise<void>((resolve) =>
        server.listen(0, "127.0.0.1", resolve),
      );
      disposables.push(
        () => new Promise<void>((resolve) => server.close(() => resolve())),
      );
      return (server.address() as net.AddressInfo).port;
    };

    const httpTruncPort = await startTruncatedServer(
      "HTTP/1.1 502 Bad Gateway\r\n",
    );
    const socks5TruncPort = await startTruncatedServer(Buffer.from([0x05]));
    const socks4TruncPort = await startTruncatedServer(
      Buffer.from([0x00, 0x5a, 0x00, 0x00]),
    );
    // Successful HTTP CONNECT with trailing bytes + immediate FIN must also
    // skip unshift() after "end" instead of raising ERR_STREAM_UNSHIFT_AFTER_END_EVENT.
    const httpOkThenFinPort = await startTruncatedServer(
      "HTTP/1.1 200 Connection Established\r\n\r\nEARLY-BANNER",
    );

    const target = {
      host: "api.example.com",
      port: 443,
      isLiteralIp: false,
      family: 4 as const,
    };

    await expect(
      dialUpstreamProxyTunnel(
        { kind: "http", host: "127.0.0.1", port: httpTruncPort },
        target,
      ),
    ).rejects.toThrow("Upstream proxy closed during handshake");

    await expect(
      dialUpstreamProxyTunnel(
        { kind: "socks5", host: "127.0.0.1", port: socks5TruncPort },
        target,
      ),
    ).rejects.toThrow("Upstream proxy closed during handshake");

    await expect(
      dialUpstreamProxyTunnel(
        { kind: "socks4", host: "127.0.0.1", port: socks4TruncPort },
        target,
      ),
    ).rejects.toThrow("Upstream proxy closed during handshake");

    const endedSocket = await dialUpstreamProxyTunnel(
      { kind: "http", host: "127.0.0.1", port: httpOkThenFinPort },
      target,
    );
    endedSocket.destroy();

    // End-to-end through ArtifactPreviewProxy: truncated upstream HTTP CONNECT
    // and SOCKS5 replies return 502 Bad Gateway cleanly without uncaught errors.
    let upstreamRule = `PROXY 127.0.0.1:${httpTruncPort}`;
    const proxy = new ArtifactPreviewProxy({
      serverUrl: () => "http://127.0.0.1:3100",
      resolveHost: async () => ["93.184.216.34"],
      resolveProxy: async () => upstreamRule,
    });
    disposables.push(() => proxy.dispose());
    const ports = await proxy.ensureStarted();

    const connectResp = await sendRawConnect(
      ports.https,
      "api.example.com:443",
    );
    expect(connectResp).toContain("502 Bad Gateway");

    upstreamRule = `SOCKS5 127.0.0.1:${socks5TruncPort}`;
    const socks5Resp = await sendRawConnect(ports.https, "api.example.com:443");
    expect(socks5Resp).toContain("502 Bad Gateway");

    // Verify a live HTTP CONNECT handshake still preserves pipelined trailing bytes.
    let liveServerSocket: Socket | undefined;
    const liveHttpProxy = net.createServer((socket) => {
      liveServerSocket = socket;
      socket.once("data", () => {
        socket.write("HTTP/1.1 200 Connection Established\r\n\r\nPIPELINED");
      });
    });
    await new Promise<void>((resolve) =>
      liveHttpProxy.listen(0, "127.0.0.1", resolve),
    );
    disposables.push(() => {
      liveServerSocket?.destroy();
      return new Promise<void>((resolve) =>
        liveHttpProxy.close(() => resolve()),
      );
    });
    const livePort = (liveHttpProxy.address() as net.AddressInfo).port;
    const liveTunnel = await dialUpstreamProxyTunnel(
      { kind: "http", host: "127.0.0.1", port: livePort },
      target,
    );
    const pipelined = await new Promise<string>((resolve) => {
      liveTunnel.once("data", (chunk) => resolve(chunk.toString("utf8")));
      liveTunnel.resume();
    });
    liveTunnel.destroy();
    expect(pipelined).toBe("PIPELINED");

    // Flush nextTick and macrotask queues so deferred stream errors would surface.
    await new Promise((resolve) => setTimeout(resolve, 30));
    expect(uncaught).toEqual([]);
  });
});
