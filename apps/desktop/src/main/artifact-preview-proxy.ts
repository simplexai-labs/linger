import http, {
  type IncomingMessage,
  type RequestOptions,
  type Server,
  type ServerResponse,
} from "node:http";
import net, { type NetConnectOpts, type Socket } from "node:net";
import type { Duplex } from "node:stream";

import {
  defaultArtifactHostResolver,
  isNonPublicIpAddress,
  matchesServerHostPort,
  resolveAndPinPublicHost,
  type ArtifactHostResolver,
} from "./artifact-preview-policy.js";

const SOCKET_IDLE_TIMEOUT_MS = 60_000;

const HOP_BY_HOP_HEADERS = new Set([
  "connection",
  "keep-alive",
  "proxy-authenticate",
  "proxy-authorization",
  "proxy-connection",
  "te",
  "trailer",
  "transfer-encoding",
  "upgrade",
]);

export interface ArtifactPreviewProxyOptions {
  readonly serverUrl: () => string | undefined;
  readonly resolveHost?: ArtifactHostResolver;
  readonly warn?: (event: string, fields: Record<string, unknown>) => void;
  readonly connectSocket?: (options: NetConnectOpts) => Socket;
  readonly httpRequest?: (
    options: RequestOptions,
    callback: (res: IncomingMessage) => void,
  ) => http.ClientRequest;
}

function parseConnectAuthority(
  authority: string,
): { readonly hostname: string; readonly port: number } | undefined {
  if (!authority) return undefined;
  if (authority.startsWith("[")) {
    const end = authority.indexOf("]");
    if (end <= 1 || authority[end + 1] !== ":") return undefined;
    const hostname = authority.slice(1, end);
    const port = Number(authority.slice(end + 2));
    if (!Number.isInteger(port) || port < 1 || port > 65535) return undefined;
    return { hostname, port };
  }
  const colon = authority.lastIndexOf(":");
  if (colon <= 0) return undefined;
  const hostname = authority.slice(0, colon);
  const port = Number(authority.slice(colon + 1));
  if (!Number.isInteger(port) || port < 1 || port > 65535) return undefined;
  return { hostname, port };
}

function stripHopByHopHeaders(
  rawHeaders: http.IncomingHttpHeaders,
  targetHost: string,
): Record<string, string | string[]> {
  const extraHop = new Set<string>();
  const connectionHeader = rawHeaders.connection;
  if (typeof connectionHeader === "string") {
    for (const token of connectionHeader.split(",")) {
      const cleaned = token.trim().toLowerCase();
      if (cleaned) extraHop.add(cleaned);
    }
  }
  const out: Record<string, string | string[]> = {};
  for (const [key, value] of Object.entries(rawHeaders)) {
    if (value === undefined) continue;
    const lower = key.toLowerCase();
    if (HOP_BY_HOP_HEADERS.has(lower) || extraHop.has(lower)) continue;
    out[lower] = value;
  }
  out.host = targetHost;
  return out;
}

function writeConnectError(socket: Duplex, statusLine: string): void {
  if (socket.destroyed) return;
  try {
    socket.end(`HTTP/1.1 ${statusLine}\r\nConnection: close\r\n\r\n`);
  } catch {
    socket.destroy();
  }
}

/**
 * Local loopback HTTP/CONNECT proxy for isolated HTML artifact preview
 * sessions. Resolves every outbound hostname once, verifies that all returned
 * addresses are global unicast public IPs, and pins the outbound TCP socket
 * directly to the validated IP (plus verifies `socket.remoteAddress` on
 * connect) so DNS rebinding cannot reach loopback, private, or metadata
 * endpoints.
 */
export class ArtifactPreviewProxy {
  readonly #options: ArtifactPreviewProxyOptions;
  #server: Server | undefined;
  #port: number | undefined;
  #starting: Promise<number> | undefined;
  #disposed = false;
  readonly #activeSockets = new Set<Duplex>();

  constructor(options: ArtifactPreviewProxyOptions) {
    this.#options = options;
  }

  get port(): number | undefined {
    return this.#port;
  }

  async ensureStarted(): Promise<number> {
    if (this.#disposed) {
      throw new Error("Artifact preview proxy has been disposed");
    }
    if (this.#port !== undefined) return this.#port;
    if (this.#starting) return this.#starting;
    const startPromise = this.#start().finally(() => {
      if (this.#starting === startPromise) this.#starting = undefined;
    });
    this.#starting = startPromise;
    return startPromise;
  }

  dispose(): void {
    this.#disposed = true;
    this.#port = undefined;
    for (const socket of this.#activeSockets) {
      socket.destroy();
    }
    this.#activeSockets.clear();
    const server = this.#server;
    this.#server = undefined;
    if (server) {
      server.close();
    }
  }

  async #start(): Promise<number> {
    const server = http.createServer((req, res) => {
      void this.#handleHttpRequest(req, res);
    });
    server.on("connect", (req, clientSocket, head) => {
      void this.#handleConnect(req, clientSocket, head);
    });
    server.on("connection", (socket) => {
      this.#trackSocket(socket);
    });
    await new Promise<void>((resolve, reject) => {
      server.once("error", reject);
      server.listen(0, "127.0.0.1", () => {
        server.off("error", reject);
        resolve();
      });
    });
    if (this.#disposed) {
      server.close();
      throw new Error("Artifact preview proxy disposed during startup");
    }
    const addr = server.address();
    if (!addr || typeof addr === "string") {
      server.close();
      throw new Error("Artifact preview proxy failed to bind loopback port");
    }
    this.#server = server;
    this.#port = addr.port;
    return addr.port;
  }

  #trackSocket(socket: Duplex): void {
    this.#activeSockets.add(socket);
    socket.once("close", () => {
      this.#activeSockets.delete(socket);
    });
  }

  #warnBlocked(
    host: string,
    port: number,
    reason: string,
    method: string,
  ): void {
    this.#options.warn?.("artifact_preview.blocked_request", {
      host,
      port,
      method,
      reason,
    });
  }

  async #handleConnect(
    req: IncomingMessage,
    clientSocket: Duplex,
    head: Buffer,
  ): Promise<void> {
    this.#trackSocket(clientSocket);
    const target = parseConnectAuthority(req.url ?? "");
    if (!target) {
      writeConnectError(clientSocket, "400 Bad Request");
      return;
    }
    if (
      matchesServerHostPort(
        target.hostname,
        target.port,
        this.#options.serverUrl(),
      )
    ) {
      this.#warnBlocked(
        target.hostname,
        target.port,
        "main_server_origin",
        "CONNECT",
      );
      writeConnectError(clientSocket, "403 Forbidden");
      return;
    }

    const resolver = this.#options.resolveHost ?? defaultArtifactHostResolver;
    const pinned = await resolveAndPinPublicHost(target.hostname, resolver);
    if (this.#disposed || clientSocket.destroyed) {
      clientSocket.destroy();
      return;
    }
    if (!pinned.ok) {
      this.#warnBlocked(target.hostname, target.port, pinned.reason, "CONNECT");
      writeConnectError(clientSocket, "403 Forbidden");
      return;
    }
    if (
      matchesServerHostPort(
        pinned.address,
        target.port,
        this.#options.serverUrl(),
      )
    ) {
      this.#warnBlocked(
        target.hostname,
        target.port,
        "main_server_origin",
        "CONNECT",
      );
      writeConnectError(clientSocket, "403 Forbidden");
      return;
    }

    const connectSocket = this.#options.connectSocket ?? net.connect;
    const upstream = connectSocket({
      host: pinned.address,
      port: target.port,
      family: pinned.family,
    });
    this.#trackSocket(upstream);
    upstream.setTimeout(SOCKET_IDLE_TIMEOUT_MS, () => {
      upstream.destroy();
      clientSocket.destroy();
    });

    let established = false;
    upstream.once("connect", () => {
      if (this.#disposed || clientSocket.destroyed) {
        upstream.destroy();
        return;
      }
      // Defense-in-depth: re-verify the connected socket's peer IP before
      // acknowledging the tunnel.
      if (
        upstream.remoteAddress &&
        isNonPublicIpAddress(upstream.remoteAddress)
      ) {
        this.#warnBlocked(
          target.hostname,
          target.port,
          "connected_non_public_ip",
          "CONNECT",
        );
        upstream.destroy();
        writeConnectError(clientSocket, "403 Forbidden");
        return;
      }
      established = true;
      clientSocket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
      if (head.length > 0) {
        upstream.write(head);
      }
      upstream.pipe(clientSocket);
      clientSocket.pipe(upstream);
    });

    upstream.on("error", () => {
      if (!established) {
        writeConnectError(clientSocket, "502 Bad Gateway");
      } else {
        clientSocket.destroy();
      }
    });
    clientSocket.on("error", () => {
      upstream.destroy();
    });
    clientSocket.once("close", () => {
      upstream.destroy();
    });
  }

  async #handleHttpRequest(
    req: IncomingMessage,
    res: ServerResponse,
  ): Promise<void> {
    const rawUrl = req.url ?? "";
    let parsed: URL;
    try {
      // Proxy requests must use absolute-URI form; reject origin-form requests
      // so direct browser hits against 127.0.0.1:<proxyPort> are always denied.
      if (!/^http:\/\//i.test(rawUrl)) {
        res.writeHead(403, { connection: "close" });
        res.end("Forbidden");
        return;
      }
      parsed = new URL(rawUrl);
    } catch {
      res.writeHead(400, { connection: "close" });
      res.end("Bad Request");
      return;
    }

    if (parsed.protocol !== "http:" || parsed.username || parsed.password) {
      res.writeHead(403, { connection: "close" });
      res.end("Forbidden");
      return;
    }

    const port = parsed.port ? Number(parsed.port) : 80;
    if (!Number.isInteger(port) || port < 1 || port > 65535) {
      res.writeHead(400, { connection: "close" });
      res.end("Bad Request");
      return;
    }

    if (
      matchesServerHostPort(parsed.hostname, port, this.#options.serverUrl())
    ) {
      this.#warnBlocked(
        parsed.hostname,
        port,
        "main_server_origin",
        req.method ?? "GET",
      );
      res.writeHead(403, { connection: "close" });
      res.end("Forbidden");
      return;
    }

    const resolver = this.#options.resolveHost ?? defaultArtifactHostResolver;
    const pinned = await resolveAndPinPublicHost(parsed.hostname, resolver);
    if (this.#disposed || req.destroyed) {
      res.destroy();
      return;
    }
    if (!pinned.ok) {
      this.#warnBlocked(
        parsed.hostname,
        port,
        pinned.reason,
        req.method ?? "GET",
      );
      res.writeHead(403, { connection: "close" });
      res.end("Forbidden");
      return;
    }
    if (
      matchesServerHostPort(pinned.address, port, this.#options.serverUrl())
    ) {
      this.#warnBlocked(
        parsed.hostname,
        port,
        "main_server_origin",
        req.method ?? "GET",
      );
      res.writeHead(403, { connection: "close" });
      res.end("Forbidden");
      return;
    }

    const makeRequest = this.#options.httpRequest ?? http.request;
    const headers = stripHopByHopHeaders(req.headers, parsed.host);
    const upstreamReq = makeRequest(
      {
        host: pinned.address,
        port,
        family: pinned.family,
        method: req.method,
        path: `${parsed.pathname}${parsed.search}`,
        headers,
        // Pin Node's lookup callback (both single and `{ all: true }` modes
        // used by Node >=20 autoSelectFamily) to the validated IP so no second
        // DNS query can occur.
        lookup: (_hostname, opts, cb) => {
          if (opts && typeof opts === "object" && opts.all) {
            cb(null, [{ address: pinned.address, family: pinned.family }]);
            return;
          }
          cb(null, pinned.address, pinned.family);
        },
      },
      (upstreamRes) => {
        if (
          upstreamRes.socket?.remoteAddress &&
          isNonPublicIpAddress(upstreamRes.socket.remoteAddress)
        ) {
          this.#warnBlocked(
            parsed.hostname,
            port,
            "connected_non_public_ip",
            req.method ?? "GET",
          );
          upstreamReq.destroy();
          if (!res.headersSent) {
            res.writeHead(403, { connection: "close" });
            res.end("Forbidden");
          } else {
            res.destroy();
          }
          return;
        }
        const outHeaders: Record<string, string | string[]> = {};
        for (const [k, v] of Object.entries(upstreamRes.headers)) {
          if (v === undefined) continue;
          if (HOP_BY_HOP_HEADERS.has(k.toLowerCase())) continue;
          outHeaders[k] = v;
        }
        res.writeHead(upstreamRes.statusCode ?? 502, outHeaders);
        upstreamRes.pipe(res);
      },
    );

    upstreamReq.on("socket", (socket) => {
      const verifyConnectedPeer = (): void => {
        if (
          socket.remoteAddress &&
          isNonPublicIpAddress(socket.remoteAddress)
        ) {
          this.#warnBlocked(
            parsed.hostname,
            port,
            "connected_non_public_ip",
            req.method ?? "GET",
          );
          upstreamReq.destroy(new Error("Connected peer IP is not public"));
          if (!res.headersSent) {
            res.writeHead(403, { connection: "close" });
            res.end("Forbidden");
          } else {
            res.destroy();
          }
        }
      };
      if (socket.remoteAddress) {
        verifyConnectedPeer();
      } else {
        socket.once("connect", verifyConnectedPeer);
      }
    });
    upstreamReq.setTimeout(SOCKET_IDLE_TIMEOUT_MS, () => {
      upstreamReq.destroy(new Error("Upstream timeout"));
    });
    upstreamReq.on("error", () => {
      if (!res.headersSent) {
        res.writeHead(502, { connection: "close" });
        res.end("Bad Gateway");
      } else {
        res.destroy();
      }
    });
    req.on("aborted", () => {
      upstreamReq.destroy();
    });
    req.pipe(upstreamReq);
  }
}
