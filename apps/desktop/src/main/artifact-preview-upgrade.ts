// Dedicated HTTP/1.1 `Upgrade` (`ws://` / `http://`) proxy forwarding helper
// for `ArtifactPreviewProxy`.
//
// Keeps ordinary HTTP hop-by-hop stripping untouched while supporting clients
// that send absolute-URI `Upgrade: websocket` requests instead of `CONNECT`.
// All upstream proxies (HTTP, HTTPS, SOCKS5, SOCKS4a) are tunneled via RFC 6455
// `dialUpstreamProxyTunnel()` so forward proxies (Clash/Mihomo, Squid, corporate
// TLS proxies) never reject or strip hop-by-hop Upgrade headers.

import http, { type IncomingMessage } from "node:http";
import net, { type NetConnectOpts, type Socket } from "node:net";
import type { Duplex } from "node:stream";

import { isNonPublicIpAddress } from "./artifact-preview-policy.js";
import {
  dialUpstreamProxyTunnel,
  type ArtifactUpstreamProtocol,
  type OwnProxyPortSet,
  type ResolvedUpstreamProxyServer,
} from "./artifact-preview-upstream.js";

// eslint-disable-next-line no-control-regex
const HEADER_VALUE_CTL = /[\r\n\u0000]/;

export const HOP_BY_HOP_HEADERS = new Set([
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

export type UpgradeRouteDecision =
  | { readonly kind: "aborted" }
  | { readonly kind: "reject"; readonly status: 403 | 502 }
  | {
      readonly kind: "direct";
      readonly address: string;
      readonly family: 4 | 6;
    }
  | {
      readonly kind: "proxy";
      readonly proxy: ResolvedUpstreamProxyServer;
      readonly upstreamHost: string;
      readonly isLiteralIp: boolean;
      readonly family: 4 | 6;
    };

export interface ArtifactUpgradeContext {
  readonly idleTimeoutMs: number;
  readonly listenerProtocol: ArtifactUpstreamProtocol;
  readonly ownProxyPorts: () => OwnProxyPortSet | undefined;
  readonly isDisposed: () => boolean;
  readonly upstreamTlsCa?: string | Buffer;
  readonly connectSocket?: (options: NetConnectOpts) => Socket;
  readonly trackSocket: (socket: Duplex) => void;
  readonly warnBlocked: (
    host: string,
    port: number,
    reason: string,
    method: string,
  ) => void;
  readonly authorizeAndRoute: (
    protocol: ArtifactUpstreamProtocol,
    hostname: string,
    port: number,
    method: string,
    isAborted: () => boolean,
  ) => Promise<UpgradeRouteDecision>;
}

/**
 * Writes a raw HTTP/1.1 error response onto a CONNECT or Upgrade socket,
 * resuming any paused readable side and destroying after flush so the socket
 * never leaks in `CLOSE_WAIT`.
 */
export function writeSocketError(socket: Duplex, statusLine: string): void {
  if (socket.destroyed) return;
  try {
    socket.resume();
    socket.end(`HTTP/1.1 ${statusLine}\r\nConnection: close\r\n\r\n`, () => {
      if (!socket.destroyed) socket.destroy();
    });
  } catch {
    socket.destroy();
  }
}

function connectionIncludesUpgrade(
  connectionHeader: string | string[] | undefined,
): boolean {
  const raw = Array.isArray(connectionHeader)
    ? connectionHeader.join(",")
    : (connectionHeader ?? "");
  return raw
    .split(",")
    .some((token) => token.trim().toLowerCase() === "upgrade");
}

function buildUpgradeRequestHeaders(
  rawHeaders: http.IncomingHttpHeaders,
  targetHost: string,
  upgradeProtocol: string,
): Record<string, string | string[]> {
  const extraHop = new Set<string>();
  const connectionHeader = rawHeaders.connection;
  const connectionRaw = Array.isArray(connectionHeader)
    ? connectionHeader.join(",")
    : (connectionHeader ?? "");
  for (const token of connectionRaw.split(",")) {
    const cleaned = token.trim().toLowerCase();
    if (cleaned && cleaned !== "upgrade") extraHop.add(cleaned);
  }
  const out: Record<string, string | string[]> = {};
  for (const [key, value] of Object.entries(rawHeaders)) {
    if (value === undefined) continue;
    const lower = key.toLowerCase();
    if (HOP_BY_HOP_HEADERS.has(lower) || extraHop.has(lower)) continue;
    out[lower] = value;
  }
  out.host = targetHost;
  out.connection = "Upgrade";
  out.upgrade = upgradeProtocol;
  return out;
}

function serializeResponseHead(
  upstreamRes: IncomingMessage,
  defaultStatus: number,
  defaultMessage: string,
  stripSet: ReadonlySet<string>,
  extraLines: readonly string[] = [],
): string {
  const statusCode = upstreamRes.statusCode ?? defaultStatus;
  const statusMessage = (upstreamRes.statusMessage || defaultMessage).replace(
    HEADER_VALUE_CTL,
    "",
  );
  const lines = [`HTTP/1.1 ${statusCode} ${statusMessage}`];
  const raw = upstreamRes.rawHeaders;
  if (raw && raw.length >= 2) {
    for (let i = 0; i + 1 < raw.length; i += 2) {
      const name = raw[i]!;
      const value = raw[i + 1]!;
      if (stripSet.has(name.toLowerCase())) continue;
      if (HEADER_VALUE_CTL.test(name) || HEADER_VALUE_CTL.test(value)) continue;
      lines.push(`${name}: ${value}`);
    }
  } else {
    for (const [name, value] of Object.entries(upstreamRes.headers)) {
      if (value === undefined || stripSet.has(name.toLowerCase())) continue;
      for (const entry of Array.isArray(value) ? value : [value]) {
        if (HEADER_VALUE_CTL.test(name) || HEADER_VALUE_CTL.test(entry)) {
          continue;
        }
        lines.push(`${name}: ${entry}`);
      }
    }
  }
  lines.push(...extraLines, "", "");
  return lines.join("\r\n");
}

const UPGRADE_RESPONSE_STRIP = new Set([
  "proxy-authenticate",
  "proxy-authorization",
  "proxy-connection",
]);

function wireUpstreamUpgrade(
  ctx: ArtifactUpgradeContext,
  clientSocket: Duplex,
  head: Buffer,
  upstreamReq: http.ClientRequest,
  options: {
    readonly targetHostname: string;
    readonly targetPort: number;
    readonly verifyPublicPeer: boolean;
    readonly resumeSocket?: boolean;
  },
): void {
  let responded = false;
  let upgraded = false;

  const onClientAbort = (): void => {
    if (!upgraded) upstreamReq.destroy();
  };
  clientSocket.once("close", onClientAbort);
  clientSocket.on("error", onClientAbort);

  upstreamReq.setTimeout(ctx.idleTimeoutMs, () => {
    upstreamReq.destroy(new Error("Upstream upgrade timeout"));
  });

  const rejectNonPublicPeer = (remoteAddress: string | undefined): boolean => {
    if (
      !options.verifyPublicPeer ||
      !remoteAddress ||
      !isNonPublicIpAddress(remoteAddress)
    ) {
      return false;
    }
    ctx.warnBlocked(
      options.targetHostname,
      options.targetPort,
      "connected_non_public_ip",
      "UPGRADE",
    );
    if (!responded) {
      responded = true;
      writeSocketError(clientSocket, "403 Forbidden");
    }
    return true;
  };

  upstreamReq.once("socket", (socket) => {
    ctx.trackSocket(socket);
    if (options.resumeSocket) socket.resume();
    const check = (): void => {
      if (rejectNonPublicPeer(socket.remoteAddress)) {
        upstreamReq.destroy(new Error("Connected peer IP is not public"));
      }
    };
    if (socket.remoteAddress) check();
    else socket.once("connect", check);
  });

  upstreamReq.on("upgrade", (upstreamRes, upstreamSocket, upstreamHead) => {
    if (responded || ctx.isDisposed() || clientSocket.destroyed) {
      upstreamSocket.destroy();
      clientSocket.destroy();
      return;
    }
    if (rejectNonPublicPeer(upstreamSocket.remoteAddress)) {
      upstreamSocket.destroy();
      return;
    }
    responded = true;
    upgraded = true;
    clientSocket.off("close", onClientAbort);
    clientSocket.off("error", onClientAbort);

    ctx.trackSocket(upstreamSocket);
    upstreamSocket.setTimeout(ctx.idleTimeoutMs, () => {
      upstreamSocket.destroy();
      clientSocket.destroy();
    });
    upstreamSocket.on("error", () => clientSocket.destroy());
    clientSocket.on("error", () => upstreamSocket.destroy());
    clientSocket.once("close", () => upstreamSocket.destroy());
    upstreamSocket.once("close", () => clientSocket.destroy());

    clientSocket.write(
      serializeResponseHead(
        upstreamRes,
        101,
        "Switching Protocols",
        UPGRADE_RESPONSE_STRIP,
      ),
    );
    if (upstreamHead.length > 0) clientSocket.write(upstreamHead);
    if (head.length > 0) upstreamSocket.write(head);
    upstreamSocket.pipe(clientSocket);
    clientSocket.pipe(upstreamSocket);
  });

  upstreamReq.on("response", (upstreamRes) => {
    if (responded || ctx.isDisposed() || clientSocket.destroyed) {
      upstreamRes.resume();
      upstreamReq.destroy();
      return;
    }
    if (rejectNonPublicPeer(upstreamRes.socket?.remoteAddress)) {
      upstreamRes.resume();
      upstreamReq.destroy();
      return;
    }
    responded = true;
    clientSocket.resume();
    clientSocket.write(
      serializeResponseHead(upstreamRes, 502, "Error", HOP_BY_HOP_HEADERS, [
        "Connection: close",
      ]),
    );
    upstreamRes.on("error", () => clientSocket.destroy());
    upstreamRes.once("end", () => {
      clientSocket.end(() => {
        if (!clientSocket.destroyed) clientSocket.destroy();
      });
    });
    upstreamRes.pipe(clientSocket, { end: false });
  });

  upstreamReq.on("error", () => {
    if (!responded) {
      responded = true;
      writeSocketError(clientSocket, "502 Bad Gateway");
    } else if (!upgraded) {
      clientSocket.destroy();
    }
  });

  upstreamReq.end();
}

/**
 * Handles an incoming proxy HTTP/1.1 `Upgrade` request (`ws://` or `http://`),
 * running full SSRF/DNS/proxy authorization and bridging the upgraded stream.
 */
export async function handleArtifactUpgrade(
  ctx: ArtifactUpgradeContext,
  req: IncomingMessage,
  clientSocket: Duplex,
  head: Buffer,
): Promise<void> {
  ctx.trackSocket(clientSocket);
  clientSocket.pause();

  const rawUrl = req.url ?? "";
  let parsed: URL;
  try {
    if (!/^(?:http|ws):\/\//i.test(rawUrl)) {
      writeSocketError(clientSocket, "403 Forbidden");
      return;
    }
    parsed = new URL(rawUrl);
  } catch {
    writeSocketError(clientSocket, "400 Bad Request");
    return;
  }

  if (
    (parsed.protocol !== "http:" && parsed.protocol !== "ws:") ||
    parsed.username ||
    parsed.password
  ) {
    writeSocketError(clientSocket, "403 Forbidden");
    return;
  }

  const rawUpgrade =
    typeof req.headers.upgrade === "string" ? req.headers.upgrade.trim() : "";
  if (
    !rawUpgrade ||
    HEADER_VALUE_CTL.test(rawUpgrade) ||
    !connectionIncludesUpgrade(req.headers.connection)
  ) {
    writeSocketError(clientSocket, "400 Bad Request");
    return;
  }

  const port = parsed.port ? Number(parsed.port) : 80;
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    writeSocketError(clientSocket, "400 Bad Request");
    return;
  }

  // Preserve `ws:` for WebSocket upgrades (the dedicated `ws:` listener,
  // `ws://` request targets, or `http://` targets carrying `Upgrade: websocket`)
  // so PAC scripts receive the real WebSocket URL scheme instead of `http://`.
  const routeProtocol: ArtifactUpstreamProtocol =
    ctx.listenerProtocol === "ws:" ||
    parsed.protocol === "ws:" ||
    rawUpgrade.toLowerCase() === "websocket"
      ? "ws:"
      : "http:";
  const decision = await ctx.authorizeAndRoute(
    routeProtocol,
    parsed.hostname,
    port,
    "UPGRADE",
    () => clientSocket.destroyed,
  );
  if (decision.kind === "aborted") {
    clientSocket.destroy();
    return;
  }
  if (decision.kind === "reject") {
    writeSocketError(
      clientSocket,
      decision.status === 502 ? "502 Bad Gateway" : "403 Forbidden",
    );
    return;
  }

  const headers = buildUpgradeRequestHeaders(
    req.headers,
    parsed.host,
    rawUpgrade,
  );
  const path = `${parsed.pathname}${parsed.search}`;

  if (decision.kind === "proxy") {
    // Tunnel ALL upstream proxy types (HTTP/HTTPS via CONNECT, SOCKS5/4a via
    // SOCKS) per RFC 6455 §4.1 before speaking origin-form HTTP/1.1 Upgrade.
    let tunnelSocket: Socket;
    try {
      tunnelSocket = await dialUpstreamProxyTunnel(
        decision.proxy,
        {
          host: decision.upstreamHost,
          port,
          isLiteralIp: decision.isLiteralIp,
          family: decision.family,
        },
        undefined,
        ctx.ownProxyPorts(),
        ctx.upstreamTlsCa,
      );
    } catch {
      writeSocketError(clientSocket, "502 Bad Gateway");
      return;
    }
    ctx.trackSocket(tunnelSocket);
    if (ctx.isDisposed() || clientSocket.destroyed) {
      tunnelSocket.destroy();
      clientSocket.destroy();
      return;
    }
    try {
      const upstreamReq = http.request({
        host: decision.upstreamHost,
        port,
        method: req.method ?? "GET",
        path,
        headers,
        createConnection: () => tunnelSocket,
      });
      wireUpstreamUpgrade(ctx, clientSocket, head, upstreamReq, {
        targetHostname: parsed.hostname,
        targetPort: port,
        verifyPublicPeer: false,
        resumeSocket: true,
      });
    } catch {
      tunnelSocket.destroy();
      writeSocketError(clientSocket, "502 Bad Gateway");
    }
    return;
  }

  // Direct branch: pin TCP directly to the validated public IP.
  const connectSocket = ctx.connectSocket ?? net.connect;
  const upstreamReq = http.request({
    host: decision.address,
    port,
    family: decision.family,
    method: req.method ?? "GET",
    path,
    headers,
    createConnection: () =>
      connectSocket({
        host: decision.address,
        port,
        family: decision.family,
      }),
  });
  wireUpstreamUpgrade(ctx, clientSocket, head, upstreamReq, {
    targetHostname: parsed.hostname,
    targetPort: port,
    verifyPublicPeer: true,
  });
}
