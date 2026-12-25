import http, {
  type IncomingMessage,
  type RequestOptions,
  type Server,
  type ServerResponse,
} from "node:http";
import https from "node:https";
import net, { isIP, type NetConnectOpts, type Socket } from "node:net";
import type { Duplex } from "node:stream";
import tls from "node:tls";

import {
  defaultArtifactHostResolver,
  isLoopbackOrPrivateHost,
  isNonPublicIpAddress,
  matchesServerHostPort,
  resolveAndPinPublicHost,
  type ArtifactHostResolver,
} from "./artifact-preview-policy.js";
import {
  HOP_BY_HOP_HEADERS,
  handleArtifactUpgrade,
  writeSocketError,
  type UpgradeRouteDecision,
} from "./artifact-preview-upgrade.js";
import {
  dialUpstreamProxyTunnel,
  formatAuthorityHost,
  isLoopbackProxyHost,
  parseHostPort,
  proxyAuthorizationHeader,
  resolveArtifactUpstreamProxy,
  type ArtifactUpstreamProtocol,
  type ArtifactUpstreamRoute,
  type ResolvedUpstreamProxyServer,
} from "./artifact-preview-upstream.js";

const SOCKET_IDLE_TIMEOUT_MS = 60_000;

export interface ArtifactPreviewProxyPorts {
  readonly http: number;
  readonly https: number;
  readonly ws: number;
  readonly wss: number;
}

export interface ArtifactPreviewElectronProxyConfig {
  readonly mode: "pac_script";
  readonly pacScript: string;
}

export interface ArtifactPreviewProxyOptions {
  readonly serverUrl: () => string | undefined;
  readonly resolveHost?: ArtifactHostResolver;
  /** System/PAC proxy resolver (e.g. `session.defaultSession.resolveProxy`). */
  readonly resolveProxy?: (url: string) => Promise<string>;
  /** Process environment for `HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY`/`NO_PROXY`. */
  readonly proxyEnv?: Readonly<Record<string, string | undefined>>;
  /** Optional login-shell environment for Dock/Finder launches. */
  readonly loginShellEnv?: Promise<
    Readonly<Record<string, string>> | undefined
  >;
  readonly warn?: (event: string, fields: Record<string, unknown>) => void;
  readonly connectSocket?: (options: NetConnectOpts) => Socket;
  readonly httpRequest?: (
    options: RequestOptions,
    callback: (res: IncomingMessage) => void,
  ) => http.ClientRequest;
  /** Optional trusted CA certificate(s) for HTTPS upstream proxies. */
  readonly upstreamTlsCa?: string | Buffer;
  /** Optional server factory override (used by tests to inject startup errors). */
  readonly createServer?: (requestListener: http.RequestListener) => Server;
}

function normalizePreviewOriginForPac(
  previewOrigin: string | undefined,
): string {
  if (!previewOrigin) return "";
  try {
    const parsed = new URL(previewOrigin);
    if (
      (parsed.protocol !== "http:" && parsed.protocol !== "https:") ||
      parsed.username ||
      parsed.password
    ) {
      return "";
    }
    return parsed.origin.toLowerCase();
  } catch {
    return "";
  }
}

/**
 * Generates an inline PAC script for an isolated Electron preview session that
 * dispatches every outbound request to its scheme-specific loopback listener:
 * `http://` -> `ports.http`, `https://` -> `ports.https`, `ws://` -> `ports.ws`,
 * `wss://` -> `ports.wss`.
 *
 * Only the active preview origin (exact scheme + host + port) returns `DIRECT`;
 * unknown schemes or runtime errors fail closed to `ports.https`. Because each
 * TCP listener encodes the exact originating URL scheme, concurrent `https://`
 * and `wss://` `CONNECT host:443` tunnels on the same host and port are
 * distinguished with zero shared state or race conditions.
 *
 * Note: Chromium's `pac_script` mode retains implicit bypass rules for literal
 * loopback and link-local hosts (`127.0.0.0/8`, `localhost`, `[::1]`,
 * `169.254.0.0/16`), so synchronous `webRequest.onBeforeRequest` policy
 * filtering (`classifyArtifactRequest`) remains the mandatory first gate for
 * literal non-public hosts, while all domains (including DNS aliases) and
 * RFC 1918 literals flow through this PAC to the scheme-pinned listeners.
 */
export function buildArtifactPreviewPacScript(
  ports: ArtifactPreviewProxyPorts,
  previewOrigin?: string,
): string {
  const normalizedPreview = normalizePreviewOriginForPac(previewOrigin);
  return [
    "function FindProxyForURL(url, host) {",
    "  try {",
    '    var lower = String(url || "").toLowerCase();',
    ...(normalizedPreview
      ? [
          `    var preview = ${JSON.stringify(normalizedPreview)};`,
          '    if (lower === preview || lower.indexOf(preview + "/") === 0 || lower.indexOf(preview + "?") === 0 || lower.indexOf(preview + "#") === 0) {',
          '      return "DIRECT";',
          "    }",
        ]
      : []),
    `    if (lower.indexOf("wss://") === 0) return "PROXY 127.0.0.1:${ports.wss}";`,
    `    if (lower.indexOf("ws://") === 0) return "PROXY 127.0.0.1:${ports.ws}";`,
    `    if (lower.indexOf("https://") === 0) return "PROXY 127.0.0.1:${ports.https}";`,
    `    if (lower.indexOf("http://") === 0) return "PROXY 127.0.0.1:${ports.http}";`,
    `    return "PROXY 127.0.0.1:${ports.https}";`,
    "  } catch (e) {",
    `    return "PROXY 127.0.0.1:${ports.https}";`,
    "  }",
    "}",
  ].join("\n");
}

/**
 * Builds the Electron `session.setProxy()` configuration carrying the inline
 * scheme-routing PAC script as a self-contained `data:` URL.
 */
export function buildArtifactPreviewElectronProxyConfig(
  ports: ArtifactPreviewProxyPorts,
  previewOrigin?: string,
): ArtifactPreviewElectronProxyConfig {
  const script = buildArtifactPreviewPacScript(ports, previewOrigin);
  return {
    mode: "pac_script",
    pacScript: `data:application/x-ns-proxy-autoconfig;charset=utf-8,${encodeURIComponent(script)}`,
  };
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

function normalizeDomainTarget(rawHost: string): string {
  return rawHost
    .trim()
    .replace(/^\[|\]$/g, "")
    .replace(/\.+$/, "")
    .toLowerCase();
}

function forwardHttpResponse(
  upstreamRes: IncomingMessage,
  res: ServerResponse,
): void {
  const outHeaders: Record<string, string | string[]> = {};
  for (const [k, v] of Object.entries(upstreamRes.headers)) {
    if (v === undefined) continue;
    if (HOP_BY_HOP_HEADERS.has(k.toLowerCase())) continue;
    outHeaders[k] = v;
  }
  res.writeHead(upstreamRes.statusCode ?? 502, outHeaders);
  upstreamRes.pipe(res);
}

/**
 * Local loopback HTTP/CONNECT/Upgrade proxy for isolated HTML artifact preview
 * sessions.
 *
 * Binds four dedicated loopback listeners (`http`, `https`, `ws`, `wss`) sharing
 * the same authorization and forwarding engine, paired with an inline Electron
 * PAC script (`electronProxyConfig()`). Each listener encodes the exact
 * originating URL scheme so upstream PAC evaluation preserves `http:`, `https:`,
 * `ws:`, and `wss:` without race conditions even on concurrent `host:443`
 * `https://` + `wss://` traffic.
 *
 * Dual-branch SSRF & proxy architecture (security & compatibility contract):
 * - **Always blocked locally (zero upstream proxy traffic)**: Linger's main
 *   `serverUrl` origin/port, `localhost` / `*.localhost`, and all literal or
 *   alternate numeric non-public IPv4/IPv6 addresses (including literal
 *   `198.18.0.0/15`).
 * - **Direct branch** (no upstream proxy / `DIRECT` / `NO_PROXY`): resolves
 *   every hostname once (fail-closed on lookup errors/empty answers), rejects
 *   all non-public ranges including `198.18.0.0/15`, dials the exact validated
 *   public IP directly, and re-verifies `socket.remoteAddress` on connect —
 *   eliminating DNS rebinding TOCTOU.
 * - **Explicit upstream proxy branch** (system/PAC/env HTTP, HTTPS, SOCKS5,
 *   or SOCKS4/4a proxy such as Clash): when host DNS returns real IPs
 *   (non-Fake-IP), local pre-screening rejects domains resolving to loopback,
 *   RFC 1918, link-local/metadata, CGNAT, or ULA before touching the upstream
 *   proxy.
 * - **Explicit Fake-IP trust boundary**: when an explicit upstream proxy is
 *   configured AND host DNS returns only synthetic RFC 2544 Fake-IP addresses
 *   (`198.18.0.0/15`, e.g., Clash Verge / FlClash / Surge default Fake-IP
 *   mode) for a non-literal hostname, Linger forwards the hostname so the
 *   upstream proxy applies domain routing and remote DNS resolution. Under
 *   that combination, final domain-to-IP resolution and loopback/private-target
 *   enforcement are delegated to the user's configured upstream proxy; local
 *   code cannot distinguish synthetic `198.18.x.x` answers for public domains
 *   from wildcard aliases (`127.0.0.1.nip.io`) or attacker `A 127.0.0.1`
 *   records and does not claim local zero-SSRF enforcement there.
 */
export class ArtifactPreviewProxy {
  readonly #options: ArtifactPreviewProxyOptions;
  #servers: Server[] = [];
  #ports: ArtifactPreviewProxyPorts | undefined;
  #ownPortSet: ReadonlySet<number> | undefined;
  #starting: Promise<ArtifactPreviewProxyPorts> | undefined;
  #disposed = false;
  readonly #activeSockets = new Set<Duplex>();

  constructor(options: ArtifactPreviewProxyOptions) {
    this.#options = options;
  }

  /** Primary HTTP listener port (convenience accessor alongside `ports`). */
  get port(): number | undefined {
    return this.#ports?.http;
  }

  /** All four scheme-specific loopback listener ports once started. */
  get ports(): ArtifactPreviewProxyPorts | undefined {
    return this.#ports;
  }

  /** Number of currently tracked active sockets (for leak verification in tests). */
  get activeSocketCount(): number {
    return this.#activeSockets.size;
  }

  /** Returns the Electron `session.setProxy()` PAC config for this proxy. */
  electronProxyConfig(
    previewOrigin?: string,
  ): ArtifactPreviewElectronProxyConfig {
    if (!this.#ports) {
      throw new Error("Artifact preview proxy has not been started");
    }
    return buildArtifactPreviewElectronProxyConfig(this.#ports, previewOrigin);
  }

  async ensureStarted(): Promise<ArtifactPreviewProxyPorts> {
    if (this.#disposed) {
      throw new Error("Artifact preview proxy has been disposed");
    }
    if (this.#ports !== undefined) return this.#ports;
    if (this.#starting) return this.#starting;
    const startPromise = this.#start().finally(() => {
      if (this.#starting === startPromise) this.#starting = undefined;
    });
    this.#starting = startPromise;
    return startPromise;
  }

  /** Reports whether `rawUrl` currently routes through an upstream proxy. */
  async hasUpstreamProxy(rawUrl: string): Promise<boolean> {
    try {
      const parsed = new URL(rawUrl);
      if (
        parsed.protocol !== "http:" &&
        parsed.protocol !== "https:" &&
        parsed.protocol !== "ws:" &&
        parsed.protocol !== "wss:"
      ) {
        return false;
      }
      const isSecure =
        parsed.protocol === "https:" || parsed.protocol === "wss:";
      const port = parsed.port ? Number(parsed.port) : isSecure ? 443 : 80;
      const route = await this.#resolveUpstream(
        parsed.protocol,
        parsed.hostname,
        port,
      );
      return route.kind !== "direct" && route.kind !== "error";
    } catch {
      return false;
    }
  }

  dispose(): void {
    this.#disposed = true;
    this.#ports = undefined;
    this.#ownPortSet = undefined;
    for (const socket of this.#activeSockets) {
      socket.destroy();
    }
    this.#activeSockets.clear();
    const servers = this.#servers;
    this.#servers = [];
    for (const server of servers) {
      server.close();
    }
  }

  async #startSchemeListener(
    listenerProtocol: ArtifactUpstreamProtocol,
  ): Promise<{ readonly server: Server; readonly port: number }> {
    const createServer = this.#options.createServer ?? http.createServer;
    const server = createServer((req, res) => {
      void this.#handleHttpRequest(req, res);
    });
    server.on("connect", (req, clientSocket, head) => {
      void this.#handleConnect(listenerProtocol, req, clientSocket, head);
    });
    server.on("upgrade", (req, clientSocket, head) => {
      void handleArtifactUpgrade(
        {
          idleTimeoutMs: SOCKET_IDLE_TIMEOUT_MS,
          listenerProtocol,
          ownProxyPorts: () => this.#ownPortSet,
          isDisposed: () => this.#disposed,
          ...(this.#options.upstreamTlsCa !== undefined
            ? { upstreamTlsCa: this.#options.upstreamTlsCa }
            : {}),
          ...(this.#options.connectSocket !== undefined
            ? { connectSocket: this.#options.connectSocket }
            : {}),
          trackSocket: (socket) => this.#trackSocket(socket),
          warnBlocked: (host, port, reason, method) =>
            this.#warnBlocked(host, port, reason, method),
          authorizeAndRoute: (protocol, hostname, port, method, isAborted) =>
            this.#authorizeAndRoute(
              protocol,
              hostname,
              port,
              method,
              isAborted,
            ),
        },
        req,
        clientSocket,
        head,
      );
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
    const addr = server.address();
    if (!addr || typeof addr === "string") {
      server.close();
      throw new Error("Artifact preview proxy failed to bind loopback port");
    }
    return { server, port: addr.port };
  }

  async #start(): Promise<ArtifactPreviewProxyPorts> {
    const results = await Promise.allSettled([
      this.#startSchemeListener("http:"),
      this.#startSchemeListener("https:"),
      this.#startSchemeListener("ws:"),
      this.#startSchemeListener("wss:"),
    ]);
    const started: Server[] = [];
    let hasRejection = false;
    let firstError: unknown;
    for (const result of results) {
      if (result.status === "fulfilled") {
        started.push(result.value.server);
      } else if (!hasRejection) {
        hasRejection = true;
        firstError = result.reason;
      }
    }
    if (hasRejection) {
      for (const server of started) server.close();
      throw firstError;
    }
    if (this.#disposed) {
      for (const server of started) server.close();
      throw new Error("Artifact preview proxy disposed during startup");
    }
    const [httpL, httpsL, wsL, wssL] = results as [
      PromiseFulfilledResult<{
        readonly server: Server;
        readonly port: number;
      }>,
      PromiseFulfilledResult<{
        readonly server: Server;
        readonly port: number;
      }>,
      PromiseFulfilledResult<{
        readonly server: Server;
        readonly port: number;
      }>,
      PromiseFulfilledResult<{
        readonly server: Server;
        readonly port: number;
      }>,
    ];
    const ports: ArtifactPreviewProxyPorts = {
      http: httpL.value.port,
      https: httpsL.value.port,
      ws: wsL.value.port,
      wss: wssL.value.port,
    };
    this.#servers = started;
    this.#ports = ports;
    this.#ownPortSet = new Set([ports.http, ports.https, ports.ws, ports.wss]);
    return ports;
  }

  #trackSocket(socket: Duplex): void {
    // Node's http.Server detaches its default 'error' listener before emitting
    // "connect" or "upgrade"; ensure every tracked socket has a safe error
    // handler before any async await or write so ECONNRESET/EPIPE never crashes
    // the Electron main process.
    if (socket.listenerCount("error") === 0) {
      socket.on("error", () => {
        socket.destroy();
      });
    }
    if (this.#activeSockets.has(socket)) return;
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

  #resolveUpstream(
    protocol: ArtifactUpstreamProtocol,
    hostname: string,
    port: number,
  ): Promise<ArtifactUpstreamRoute> {
    return resolveArtifactUpstreamProxy(
      protocol,
      hostname,
      port,
      this.#ownPortSet,
      {
        ...(this.#options.proxyEnv !== undefined
          ? { env: this.#options.proxyEnv }
          : {}),
        ...(this.#options.loginShellEnv
          ? { loginShellEnv: this.#options.loginShellEnv }
          : {}),
        ...(this.#options.resolveProxy
          ? { resolveProxy: this.#options.resolveProxy }
          : {}),
      },
    );
  }

  #bridgeTunnel(clientSocket: Duplex, upstream: Socket, head: Buffer): void {
    this.#trackSocket(upstream);
    upstream.setTimeout(SOCKET_IDLE_TIMEOUT_MS, () => {
      upstream.destroy();
      clientSocket.destroy();
    });
    upstream.on("error", () => {
      clientSocket.destroy();
    });
    clientSocket.on("error", () => {
      upstream.destroy();
    });
    clientSocket.once("close", () => {
      upstream.destroy();
    });
    clientSocket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
    if (head.length > 0) {
      upstream.write(head);
    }
    upstream.pipe(clientSocket);
    clientSocket.pipe(upstream);
  }

  async #authorizeAndRoute(
    protocol: ArtifactUpstreamProtocol,
    hostname: string,
    port: number,
    method: string,
    isAborted: () => boolean,
  ): Promise<UpgradeRouteDecision> {
    if (matchesServerHostPort(hostname, port, this.#options.serverUrl())) {
      this.#warnBlocked(hostname, port, "main_server_origin", method);
      return { kind: "reject", status: 403 };
    }
    if (isLoopbackOrPrivateHost(hostname)) {
      this.#warnBlocked(hostname, port, "non_public_host", method);
      return { kind: "reject", status: 403 };
    }

    const route = await this.#resolveUpstream(protocol, hostname, port);
    if (this.#disposed || isAborted()) return { kind: "aborted" };
    if (route.kind === "error") {
      this.#warnBlocked(hostname, port, route.reason, method);
      return { kind: "reject", status: 502 };
    }

    const resolver = this.#options.resolveHost ?? defaultArtifactHostResolver;
    // Direct routes reject 198.18.0.0/15 unconditionally; explicit upstream
    // proxy routes permit synthetic host Fake-IP answers (198.18.0.0/15) for
    // non-literal hostnames and delegate final domain resolution/loopback
    // enforcement to the user's configured upstream proxy.
    const pinned = await resolveAndPinPublicHost(hostname, resolver, {
      allowProxyFakeIpRange: route.kind !== "direct",
    });
    if (this.#disposed || isAborted()) return { kind: "aborted" };
    if (!pinned.ok) {
      this.#warnBlocked(hostname, port, pinned.reason, method);
      return { kind: "reject", status: 403 };
    }
    if (
      matchesServerHostPort(pinned.address, port, this.#options.serverUrl())
    ) {
      this.#warnBlocked(hostname, port, "main_server_origin", method);
      return { kind: "reject", status: 403 };
    }
    if (route.kind !== "direct") {
      return {
        kind: "proxy",
        proxy: route,
        upstreamHost: pinned.isLiteralIp
          ? pinned.address
          : normalizeDomainTarget(hostname),
        isLiteralIp: pinned.isLiteralIp,
        family: pinned.family,
      };
    }
    return {
      kind: "direct",
      address: pinned.address,
      family: pinned.family,
    };
  }

  async #handleConnect(
    listenerProtocol: ArtifactUpstreamProtocol,
    req: IncomingMessage,
    clientSocket: Duplex,
    head: Buffer,
  ): Promise<void> {
    this.#trackSocket(clientSocket);
    const target = parseHostPort(req.url ?? "");
    if (!target) {
      writeSocketError(clientSocket, "400 Bad Request");
      return;
    }

    const decision = await this.#authorizeAndRoute(
      listenerProtocol,
      target.host,
      target.port,
      "CONNECT",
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

    if (decision.kind === "proxy") {
      let upstream: Socket;
      try {
        upstream = await dialUpstreamProxyTunnel(
          decision.proxy,
          {
            host: decision.upstreamHost,
            port: target.port,
            isLiteralIp: decision.isLiteralIp,
            family: decision.family,
          },
          undefined,
          this.#ownPortSet,
          this.#options.upstreamTlsCa,
        );
      } catch {
        writeSocketError(clientSocket, "502 Bad Gateway");
        return;
      }
      if (this.#disposed || clientSocket.destroyed) {
        upstream.destroy();
        clientSocket.destroy();
        return;
      }
      this.#bridgeTunnel(clientSocket, upstream, head);
      return;
    }

    // Direct branch: pin the TCP socket directly to the validated public IP.
    const connectSocket = this.#options.connectSocket ?? net.connect;
    const upstream = connectSocket({
      host: decision.address,
      port: target.port,
      family: decision.family,
    });
    let established = false;
    upstream.on("error", () => {
      if (!established) {
        writeSocketError(clientSocket, "502 Bad Gateway");
      } else {
        clientSocket.destroy();
      }
    });
    this.#trackSocket(upstream);
    upstream.setTimeout(SOCKET_IDLE_TIMEOUT_MS, () => {
      upstream.destroy();
      clientSocket.destroy();
    });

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
          target.host,
          target.port,
          "connected_non_public_ip",
          "CONNECT",
        );
        upstream.destroy();
        writeSocketError(clientSocket, "403 Forbidden");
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

    clientSocket.on("error", () => {
      upstream.destroy();
    });
    clientSocket.once("close", () => {
      upstream.destroy();
    });
  }

  #wireUpstreamHttpLifecycle(
    req: IncomingMessage,
    res: ServerResponse,
    upstreamReq: http.ClientRequest,
  ): void {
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

  async #forwardHttpViaUpstreamProxy(
    route: ResolvedUpstreamProxyServer,
    upstreamHost: string,
    port: number,
    isLiteralIp: boolean,
    family: 4 | 6,
    parsed: URL,
    req: IncomingMessage,
    res: ServerResponse,
  ): Promise<void> {
    const headers = stripHopByHopHeaders(req.headers, parsed.host);
    if (route.kind === "http" || route.kind === "https") {
      const auth = proxyAuthorizationHeader(route);
      if (auth) headers["proxy-authorization"] = auth;
      const authority = `${formatAuthorityHost(upstreamHost)}${port === 80 ? "" : `:${port}`}`;
      const proxyPath = `http://${authority}${parsed.pathname}${parsed.search}`;
      const reqOptions: https.RequestOptions = {
        host: route.host,
        port: route.port,
        method: req.method,
        path: proxyPath,
        headers,
        ...(route.kind === "https"
          ? {
              // Node's https.request otherwise derives TLS servername/identity
              // from `headers.host` (the target origin) instead of the HTTPS
              // proxy host. Pin SNI and certificate verification to `route.host`.
              servername: isIP(route.host) === 0 ? route.host : "",
              checkServerIdentity: (_host: string, cert: tls.PeerCertificate) =>
                tls.checkServerIdentity(route.host, cert),
              ...(this.#options.upstreamTlsCa
                ? { ca: this.#options.upstreamTlsCa }
                : {}),
            }
          : {}),
      };
      const upstreamReq =
        route.kind === "https"
          ? https.request(reqOptions, (upstreamRes) =>
              forwardHttpResponse(upstreamRes, res),
            )
          : http.request(reqOptions, (upstreamRes) =>
              forwardHttpResponse(upstreamRes, res),
            );
      upstreamReq.once("socket", (socket) => {
        const checkSelfLoop = (): void => {
          if (
            this.#ownPortSet?.has(route.port) &&
            socket.remoteAddress &&
            isLoopbackProxyHost(socket.remoteAddress)
          ) {
            upstreamReq.destroy(
              new Error("Upstream proxy resolved to artifact proxy self-loop"),
            );
          }
        };
        if (socket.remoteAddress) {
          checkSelfLoop();
        } else {
          socket.once("connect", checkSelfLoop);
        }
      });
      this.#wireUpstreamHttpLifecycle(req, res, upstreamReq);
      return;
    }

    // SOCKS5 / SOCKS4a upstream proxy: establish tunnel first, then speak
    // HTTP/1.1 directly over the tunneled socket without `agent: false`.
    let tunnelSocket: Socket;
    try {
      tunnelSocket = await dialUpstreamProxyTunnel(
        route,
        {
          host: upstreamHost,
          port,
          isLiteralIp,
          family,
        },
        undefined,
        this.#ownPortSet,
        this.#options.upstreamTlsCa,
      );
    } catch {
      if (!res.headersSent) {
        res.writeHead(502, { connection: "close" });
        res.end("Bad Gateway");
      }
      return;
    }
    this.#trackSocket(tunnelSocket);
    if (this.#disposed || req.destroyed) {
      tunnelSocket.destroy();
      res.destroy();
      return;
    }
    try {
      const upstreamReq = http.request(
        {
          host: upstreamHost,
          port,
          method: req.method,
          path: `${parsed.pathname}${parsed.search}`,
          headers,
          // Omit `agent: false` because Node creates a default Agent when
          // `agent: false`, ignoring `options.createConnection`; supplying
          // `createConnection` without `agent` bypasses `globalAgent` pooling
          // and speaks HTTP/1.1 directly over our established SOCKS tunnel.
          createConnection: () => tunnelSocket,
        },
        (upstreamRes) => forwardHttpResponse(upstreamRes, res),
      );
      upstreamReq.once("socket", (socket) => {
        // `HandshakeReader.detach()` pauses the socket so any buffered bytes
        // stay intact until `http.ClientRequest` attaches its data listener.
        socket.resume();
      });
      this.#wireUpstreamHttpLifecycle(req, res, upstreamReq);
    } catch {
      tunnelSocket.destroy();
      if (!res.headersSent) {
        res.writeHead(502, { connection: "close" });
        res.end("Bad Gateway");
      }
    }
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

    const decision = await this.#authorizeAndRoute(
      "http:",
      parsed.hostname,
      port,
      req.method ?? "GET",
      () => req.destroyed,
    );
    if (decision.kind === "aborted") {
      res.destroy();
      return;
    }
    if (decision.kind === "reject") {
      res.writeHead(decision.status, { connection: "close" });
      res.end(decision.status === 502 ? "Bad Gateway" : "Forbidden");
      return;
    }

    if (decision.kind === "proxy") {
      await this.#forwardHttpViaUpstreamProxy(
        decision.proxy,
        decision.upstreamHost,
        port,
        decision.isLiteralIp,
        decision.family,
        parsed,
        req,
        res,
      );
      return;
    }

    // Direct branch: pin upstream HTTP connection directly to validated IP.
    const makeRequest = this.#options.httpRequest ?? http.request;
    const headers = stripHopByHopHeaders(req.headers, parsed.host);
    const upstreamReq = makeRequest(
      {
        host: decision.address,
        port,
        family: decision.family,
        method: req.method,
        path: `${parsed.pathname}${parsed.search}`,
        headers,
        // Pin Node's lookup callback (both single and `{ all: true }` modes
        // used by Node >=20 autoSelectFamily) to the validated IP so no second
        // DNS query can occur.
        lookup: (_hostname, opts, cb) => {
          if (opts && typeof opts === "object" && opts.all) {
            cb(null, [{ address: decision.address, family: decision.family }]);
            return;
          }
          cb(null, decision.address, decision.family);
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
        forwardHttpResponse(upstreamRes, res);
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
    this.#wireUpstreamHttpLifecycle(req, res, upstreamReq);
  }
}
