// Upstream HTTP, HTTPS, SOCKS5, SOCKS4/4a, and PAC system proxy resolution and
// tunneling helpers for `ArtifactPreviewProxy`.
//
// Only invoked AFTER the request's host has passed local SSRF & DNS screening
// so private/loopback/metadata targets never reach an upstream proxy.

import net, { isIP, type Socket } from "node:net";
import tls from "node:tls";

import {
  noProxyEntries,
  noProxyValue,
  parseProxyUrl,
} from "@linger/local-installation/service-proxy";

import {
  expandIpv6Groups,
  parseIpv4Octets,
} from "./artifact-preview-policy.js";
import { awaitBounded } from "./system-proxy.js";

const PROXY_RESOLVE_TIMEOUT_MS = 1_500;
const UPSTREAM_HANDSHAKE_TIMEOUT_MS = 15_000;
const MAX_CONNECT_HEADER_BYTES = 16 * 1024;
// eslint-disable-next-line no-control-regex
const CONTROL_OR_SPACE = /[\u0000-\u0020\u007f]/;

export type ArtifactUpstreamProtocol = "http:" | "https:" | "ws:" | "wss:";

export interface ResolvedUpstreamProxyServer {
  readonly kind: "http" | "https" | "socks5" | "socks4";
  readonly host: string;
  readonly port: number;
  readonly username?: string;
  readonly password?: string;
}

export type ArtifactUpstreamRoute =
  | { readonly kind: "direct" }
  | ResolvedUpstreamProxyServer
  | { readonly kind: "error"; readonly reason: string };

export interface UpstreamProxyResolutionOptions {
  readonly env?: Readonly<Record<string, string | undefined>>;
  readonly loginShellEnv?: Promise<
    Readonly<Record<string, string>> | undefined
  >;
  readonly resolveProxy?: (url: string) => Promise<string>;
  readonly timeoutMs?: number;
}

export interface UpstreamTunnelTarget {
  /** Validated domain name (or canonical literal IP when `isLiteralIp` is true). */
  readonly host: string;
  readonly port: number;
  readonly isLiteralIp: boolean;
  readonly family: 4 | 6;
}

function normalizeHost(raw: string): string {
  return raw
    .trim()
    .replace(/^\[|\]$/g, "")
    .replace(/\.+$/, "")
    .toLowerCase();
}

export function formatAuthorityHost(host: string): string {
  const bare = host.replace(/^\[|\]$/g, "");
  return bare.includes(":") ? `[${bare}]` : bare;
}

export function parseHostPort(
  raw: string,
): { readonly host: string; readonly port: number } | undefined {
  const trimmed = raw.trim();
  if (!trimmed || CONTROL_OR_SPACE.test(trimmed)) return undefined;
  if (trimmed.startsWith("[")) {
    const end = trimmed.indexOf("]");
    if (end <= 1 || trimmed[end + 1] !== ":") return undefined;
    const host = trimmed.slice(1, end);
    const port = Number(trimmed.slice(end + 2));
    if (!host || !Number.isInteger(port) || port < 1 || port > 65535) {
      return undefined;
    }
    return { host, port };
  }
  const colon = trimmed.lastIndexOf(":");
  if (colon <= 0) return undefined;
  const host = trimmed.slice(0, colon);
  const port = Number(trimmed.slice(colon + 1));
  if (!host || !Number.isInteger(port) || port < 1 || port > 65535) {
    return undefined;
  }
  return { host, port };
}

function isLoopbackOrUnspecifiedIpv4(
  octets: readonly [number, number, number, number],
): boolean {
  const [a, b, c, d] = octets;
  return a === 127 || (a === 0 && b === 0 && c === 0 && d === 0);
}

/**
 * Reports whether `rawHost` canonicalizes to a local loopback or unspecified
 * host (`localhost`, `*.localhost`, `127.0.0.0/8` in dotted/shorthand/hex/octal/
 * decimal forms, `0.0.0.0`, `::1`, `::`, or IPv4-mapped/compatible IPv6
 * spellings such as `::ffff:127.0.0.1` or `::ffff:7f00:1`).
 */
export function isLoopbackProxyHost(rawHost: string): boolean {
  const host = normalizeHost(rawHost);
  if (!host) return false;
  if (
    host === "localhost" ||
    (host.endsWith(".localhost") && host.length > ".localhost".length)
  ) {
    return true;
  }
  const ipv4 = parseIpv4Octets(host);
  if (ipv4) {
    return isLoopbackOrUnspecifiedIpv4(ipv4);
  }
  const ipv6 = expandIpv6Groups(host);
  if (ipv6) {
    const [g0, g1, g2, g3, g4, g5, g6, g7] = ipv6 as [
      number,
      number,
      number,
      number,
      number,
      number,
      number,
      number,
    ];
    const allZeroPrefix5 =
      g0 === 0 && g1 === 0 && g2 === 0 && g3 === 0 && g4 === 0;
    if (allZeroPrefix5 && g5 === 0 && g6 === 0 && (g7 === 0 || g7 === 1)) {
      return true;
    }
    if (allZeroPrefix5 && (g5 === 0xffff || g5 === 0)) {
      return isLoopbackOrUnspecifiedIpv4([
        (g6 >>> 8) & 0xff,
        g6 & 0xff,
        (g7 >>> 8) & 0xff,
        g7 & 0xff,
      ]);
    }
  }
  return false;
}

export type OwnProxyPortSet = number | ReadonlySet<number>;

function isOwnLoopbackProxy(
  proxyHost: string,
  proxyPort: number,
  ownProxyPorts: OwnProxyPortSet | undefined,
): boolean {
  if (ownProxyPorts === undefined) return false;
  const matchesPort =
    typeof ownProxyPorts === "number"
      ? proxyPort === ownProxyPorts
      : ownProxyPorts.has(proxyPort);
  if (!matchesPort) return false;
  return isLoopbackProxyHost(proxyHost);
}

function readEnvCaseInsensitive(
  env: Readonly<Record<string, string | undefined>>,
  upperName: string,
): string | undefined {
  const lower = upperName.toLowerCase();
  if (env[upperName]?.trim()) return env[upperName]!.trim();
  if (env[lower]?.trim()) return env[lower]!.trim();
  for (const [key, value] of Object.entries(env)) {
    if (key.toUpperCase() === upperName && value?.trim()) {
      return value.trim();
    }
  }
  return undefined;
}

function matchesNoProxyEntry(
  hostname: string,
  port: number,
  rawEntry: string,
): boolean {
  const entry = rawEntry.trim().toLowerCase();
  if (!entry) return false;
  if (entry === "*") return true;

  let ruleHost = entry;
  let rulePort: number | undefined;
  if (entry.startsWith("[")) {
    const end = entry.indexOf("]");
    if (end > 1) {
      ruleHost = entry.slice(1, end);
      if (entry[end + 1] === ":") {
        const parsedPort = Number(entry.slice(end + 2));
        if (Number.isInteger(parsedPort)) rulePort = parsedPort;
      }
    }
  } else {
    const firstColon = entry.indexOf(":");
    const lastColon = entry.lastIndexOf(":");
    if (firstColon > 0 && firstColon === lastColon) {
      const parsedPort = Number(entry.slice(lastColon + 1));
      if (Number.isInteger(parsedPort)) {
        ruleHost = entry.slice(0, lastColon);
        rulePort = parsedPort;
      }
    }
  }

  if (rulePort !== undefined && rulePort !== port) return false;
  const cleanHost = normalizeHost(hostname);
  const cleanRule = ruleHost.replace(/^\.+/, "").replace(/\.+$/, "");
  if (!cleanRule) return false;
  return cleanHost === cleanRule || cleanHost.endsWith(`.${cleanRule}`);
}

export function matchesNoProxy(
  hostname: string,
  port: number,
  noProxyRaw: string | undefined,
): boolean {
  return noProxyEntries(noProxyRaw).some((entry) =>
    matchesNoProxyEntry(hostname, port, entry),
  );
}

function decodeCredential(raw: string): string {
  try {
    return decodeURIComponent(raw);
  } catch {
    return raw;
  }
}

function parseEnvProxyUrl(
  rawUrl: string | undefined,
  ownProxyPorts: OwnProxyPortSet | undefined,
): ArtifactUpstreamRoute | undefined {
  const parsed = parseProxyUrl(rawUrl);
  if (!parsed) return undefined;
  const host = parsed.hostname.replace(/^\[|\]$/g, "");
  let kind: ResolvedUpstreamProxyServer["kind"];
  let defaultPort: number;
  switch (parsed.protocol) {
    case "http:":
      kind = "http";
      defaultPort = 80;
      break;
    case "https:":
      kind = "https";
      defaultPort = 443;
      break;
    case "socks5:":
    case "socks5h:":
      kind = "socks5";
      defaultPort = 1080;
      break;
    case "socks:":
    case "socks4:":
    case "socks4a:":
      kind = "socks4";
      defaultPort = 1080;
      break;
    default:
      return undefined;
  }
  const port = parsed.port ? Number(parsed.port) : defaultPort;
  if (!Number.isInteger(port) || port < 1 || port > 65535) return undefined;
  if (isOwnLoopbackProxy(host, port, ownProxyPorts)) {
    return { kind: "error", reason: "proxy_self_loop" };
  }
  return {
    kind,
    host,
    port,
    ...(parsed.username ? { username: decodeCredential(parsed.username) } : {}),
    ...(parsed.password ? { password: decodeCredential(parsed.password) } : {}),
  };
}

function resolveFromEnvRecord(
  env: Readonly<Record<string, string | undefined>> | undefined,
  protocol: ArtifactUpstreamProtocol,
  hostname: string,
  port: number,
  ownProxyPorts: OwnProxyPortSet | undefined,
  fallbackNoProxy?: string,
): ArtifactUpstreamRoute | undefined {
  if (!env) return undefined;
  // Env variables only distinguish cleartext (HTTP_PROXY) vs TLS (HTTPS_PROXY),
  // so map ws: -> HTTP_PROXY and wss: -> HTTPS_PROXY while keeping the original
  // scheme intact for PAC / session.resolveProxy below.
  const isSecure = protocol === "https:" || protocol === "wss:";
  const rawProxy = isSecure
    ? (readEnvCaseInsensitive(env, "HTTPS_PROXY") ??
      readEnvCaseInsensitive(env, "ALL_PROXY"))
    : (readEnvCaseInsensitive(env, "HTTP_PROXY") ??
      readEnvCaseInsensitive(env, "ALL_PROXY"));
  if (!rawProxy) return undefined;
  const combinedNoProxy = [noProxyValue(env), fallbackNoProxy]
    .filter((value): value is string => Boolean(value))
    .join(",");
  if (matchesNoProxy(hostname, port, combinedNoProxy)) {
    return { kind: "direct" };
  }
  return (
    parseEnvProxyUrl(rawProxy, ownProxyPorts) ?? {
      kind: "error",
      reason: "invalid_env_proxy",
    }
  );
}

/**
 * Parses a Chromium `session.resolveProxy()` / PAC string such as
 * `"PROXY 127.0.0.1:7890; SOCKS5 127.0.0.1:7891; DIRECT"` into the first
 * actionable upstream route.
 */
export function parsePacProxyResolution(
  resolution: string,
  ownProxyPorts: OwnProxyPortSet | undefined,
): ArtifactUpstreamRoute {
  const candidates = resolution
    .split(";")
    .map((entry) => entry.trim())
    .filter((entry) => entry.length > 0);
  if (candidates.length === 0) return { kind: "direct" };

  let sawSelfLoop = false;
  for (const candidate of candidates) {
    const [rawScheme, rawAddress] = candidate.split(/\s+/);
    const scheme = (rawScheme ?? "").toUpperCase();
    if (scheme === "DIRECT") {
      return { kind: "direct" };
    }
    if (!rawAddress) continue;
    const parsed = parseHostPort(rawAddress);
    if (!parsed) continue;
    if (isOwnLoopbackProxy(parsed.host, parsed.port, ownProxyPorts)) {
      sawSelfLoop = true;
      continue;
    }
    if (scheme === "PROXY") {
      return { kind: "http", host: parsed.host, port: parsed.port };
    }
    if (scheme === "HTTPS") {
      return { kind: "https", host: parsed.host, port: parsed.port };
    }
    if (scheme === "SOCKS5") {
      return { kind: "socks5", host: parsed.host, port: parsed.port };
    }
    if (scheme === "SOCKS" || scheme === "SOCKS4") {
      return { kind: "socks4", host: parsed.host, port: parsed.port };
    }
  }
  if (sawSelfLoop) {
    return { kind: "error", reason: "proxy_self_loop" };
  }
  return { kind: "error", reason: "unsupported_upstream_proxy" };
}

/**
 * Resolves the upstream route for an outbound artifact request using Desktop's
 * standard proxy precedence: explicit `env` proxy -> `loginShellEnv` proxy ->
 * Chromium/OS `resolveProxy` (system HTTP/HTTPS/SOCKS/PAC) -> `direct`.
 */
export async function resolveArtifactUpstreamProxy(
  protocol: ArtifactUpstreamProtocol,
  hostname: string,
  port: number,
  ownProxyPorts: OwnProxyPortSet | undefined,
  options: UpstreamProxyResolutionOptions,
): Promise<ArtifactUpstreamRoute> {
  const timeoutMs = options.timeoutMs ?? PROXY_RESOLVE_TIMEOUT_MS;

  const fromEnv = resolveFromEnvRecord(
    options.env,
    protocol,
    hostname,
    port,
    ownProxyPorts,
  );
  if (fromEnv) return fromEnv;

  if (options.loginShellEnv) {
    const shell = await awaitBounded(options.loginShellEnv, timeoutMs);
    if (shell.status === "resolved") {
      const fromShell = resolveFromEnvRecord(
        shell.value,
        protocol,
        hostname,
        port,
        ownProxyPorts,
        options.env ? noProxyValue(options.env) : undefined,
      );
      if (fromShell) return fromShell;
    }
  }

  if (!options.resolveProxy) {
    return { kind: "direct" };
  }

  const targetUrl = `${protocol}//${formatAuthorityHost(hostname)}:${port}/`;
  let promise: Promise<string>;
  try {
    promise = options.resolveProxy(targetUrl);
  } catch {
    return { kind: "error", reason: "proxy_lookup_failed" };
  }
  const resolved = await awaitBounded(promise, timeoutMs);
  if (resolved.status !== "resolved") {
    return { kind: "error", reason: "proxy_lookup_failed" };
  }
  return parsePacProxyResolution(resolved.value, ownProxyPorts);
}

export function proxyAuthorizationHeader(
  proxy: ResolvedUpstreamProxyServer,
): string | undefined {
  if (proxy.username === undefined && proxy.password === undefined) {
    return undefined;
  }
  const token = Buffer.from(
    `${proxy.username ?? ""}:${proxy.password ?? ""}`,
    "utf8",
  ).toString("base64");
  return `Basic ${token}`;
}

function encodeIpv4Bytes(address: string): Buffer {
  const parts = address.split(".").map((n) => Number(n));
  if (
    parts.length !== 4 ||
    parts.some((n) => !Number.isInteger(n) || n < 0 || n > 255)
  ) {
    throw new Error(`Invalid IPv4 literal: ${address}`);
  }
  return Buffer.from(parts);
}

function encodeIpv6Bytes(address: string): Buffer {
  const bare = address.replace(/^\[|\]$/g, "");
  const groups = expandIpv6Groups(bare);
  if (!groups || groups.length !== 8) {
    throw new Error(`Invalid IPv6 literal: ${address}`);
  }
  const buf = Buffer.alloc(16);
  for (let i = 0; i < 8; i += 1) {
    buf.writeUInt16BE(groups[i]!, i * 2);
  }
  return buf;
}

class HandshakeReader {
  readonly #socket: Socket;
  #buffer: Buffer = Buffer.alloc(0);
  #ended = false;
  #error: Error | undefined;
  #waiter: (() => void) | undefined;

  readonly #onData = (chunk: Buffer): void => {
    this.#buffer =
      this.#buffer.length === 0 ? chunk : Buffer.concat([this.#buffer, chunk]);
    const wake = this.#waiter;
    this.#waiter = undefined;
    wake?.();
  };

  readonly #onEnd = (): void => {
    this.#ended = true;
    const wake = this.#waiter;
    this.#waiter = undefined;
    wake?.();
  };

  readonly #onError = (err: Error): void => {
    this.#error = err;
    const wake = this.#waiter;
    this.#waiter = undefined;
    wake?.();
  };

  constructor(socket: Socket) {
    this.#socket = socket;
    if (socket.readableEnded || socket.destroyed) {
      this.#ended = true;
    }
    socket.on("data", this.#onData);
    socket.once("end", this.#onEnd);
    socket.once("close", this.#onEnd);
    socket.once("error", this.#onError);
  }

  async #waitMore(): Promise<void> {
    if (this.#error) throw this.#error;
    if (this.#ended) throw new Error("Upstream proxy closed during handshake");
    await new Promise<void>((resolve) => {
      this.#waiter = resolve;
    });
    if (this.#error) throw this.#error;
  }

  async readExact(count: number): Promise<Buffer> {
    while (this.#buffer.length < count) {
      await this.#waitMore();
    }
    const out = this.#buffer.subarray(0, count);
    this.#buffer = this.#buffer.subarray(count);
    return out;
  }

  async readUntil(delimiter: Buffer, maxBytes: number): Promise<Buffer> {
    for (;;) {
      const idx = this.#buffer.indexOf(delimiter);
      if (idx !== -1) {
        const end = idx + delimiter.length;
        const out = this.#buffer.subarray(0, end);
        this.#buffer = this.#buffer.subarray(end);
        return out;
      }
      if (this.#buffer.length > maxBytes) {
        throw new Error("Upstream proxy handshake response exceeded limit");
      }
      await this.#waitMore();
    }
  }

  detach(preserveTrailing = false): void {
    this.#socket.pause();
    this.#socket.off("data", this.#onData);
    this.#socket.off("end", this.#onEnd);
    this.#socket.off("close", this.#onEnd);
    this.#socket.off("error", this.#onError);
    const trailing = this.#buffer;
    this.#buffer = Buffer.alloc(0);
    // Only unshift buffered post-handshake bytes back onto a live socket after
    // a successful handshake; calling unshift() after an "end" event emits
    // ERR_STREAM_UNSHIFT_AFTER_END_EVENT on nextTick and crashes the process.
    if (
      preserveTrailing &&
      trailing.length > 0 &&
      !this.#ended &&
      !this.#socket.readableEnded &&
      !this.#socket.destroyed
    ) {
      this.#socket.unshift(trailing);
    }
  }
}

async function openProxySocket(
  proxy: ResolvedUpstreamProxyServer,
  timeoutMs: number,
  ownProxyPorts?: OwnProxyPortSet,
  tlsCa?: string | Buffer,
): Promise<Socket> {
  const socket: Socket =
    proxy.kind === "https"
      ? tls.connect({
          host: proxy.host,
          port: proxy.port,
          ...(isIP(proxy.host) === 0 ? { servername: proxy.host } : {}),
          ...(tlsCa ? { ca: tlsCa } : {}),
        })
      : net.connect({ host: proxy.host, port: proxy.port });
  // Keep a baseline "error" listener on the socket across connect, handshake,
  // failure teardown, and caller handoff so deferred socket errors can never
  // escape as an uncaught exception in the Electron main process.
  socket.on("error", () => {});

  await new Promise<void>((resolve, reject) => {
    const event = proxy.kind === "https" ? "secureConnect" : "connect";
    const timer = setTimeout(() => {
      cleanup();
      socket.destroy();
      reject(new Error("Upstream proxy connect timeout"));
    }, timeoutMs);
    timer.unref?.();
    const onReady = (): void => {
      cleanup();
      if (
        socket.remoteAddress &&
        isOwnLoopbackProxy(socket.remoteAddress, proxy.port, ownProxyPorts)
      ) {
        socket.destroy();
        reject(
          new Error("Upstream proxy resolved to artifact proxy self-loop"),
        );
        return;
      }
      resolve();
    };
    const onError = (err: Error): void => {
      cleanup();
      socket.destroy();
      reject(err);
    };
    const cleanup = (): void => {
      clearTimeout(timer);
      socket.off(event, onReady);
      socket.off("error", onError);
    };
    socket.once(event, onReady);
    socket.once("error", onError);
  });
  return socket;
}

async function performHttpConnectHandshake(
  socket: Socket,
  proxy: ResolvedUpstreamProxyServer,
  target: UpstreamTunnelTarget,
): Promise<void> {
  if (CONTROL_OR_SPACE.test(target.host)) {
    throw new Error("Invalid CONNECT target host");
  }
  const authority = `${formatAuthorityHost(target.host)}:${target.port}`;
  const auth = proxyAuthorizationHeader(proxy);
  const lines = [
    `CONNECT ${authority} HTTP/1.1`,
    `Host: ${authority}`,
    "Proxy-Connection: keep-alive",
    ...(auth ? [`Proxy-Authorization: ${auth}`] : []),
    "",
    "",
  ];
  const reader = new HandshakeReader(socket);
  let handshakeSucceeded = false;
  try {
    socket.write(lines.join("\r\n"));
    const headerBuf = await reader.readUntil(
      Buffer.from("\r\n\r\n"),
      MAX_CONNECT_HEADER_BYTES,
    );
    const statusLine = headerBuf.toString("latin1").split("\r\n")[0] ?? "";
    if (!/^HTTP\/1\.[01]\s+200(?:\s|$)/.test(statusLine)) {
      throw new Error(`Upstream HTTP CONNECT rejected: ${statusLine}`);
    }
    handshakeSucceeded = true;
  } finally {
    reader.detach(handshakeSucceeded);
  }
}

async function performSocks5Handshake(
  socket: Socket,
  proxy: ResolvedUpstreamProxyServer,
  target: UpstreamTunnelTarget,
): Promise<void> {
  const reader = new HandshakeReader(socket);
  let handshakeSucceeded = false;
  try {
    const hasAuth =
      proxy.username !== undefined || proxy.password !== undefined;
    socket.write(
      hasAuth
        ? Buffer.from([0x05, 0x02, 0x00, 0x02])
        : Buffer.from([0x05, 0x01, 0x00]),
    );
    const methodReply = await reader.readExact(2);
    if (methodReply[0] !== 0x05) {
      throw new Error("Invalid SOCKS5 greeting reply");
    }
    if (methodReply[1] === 0x02) {
      if (!hasAuth) throw new Error("SOCKS5 proxy requested credentials");
      const userBuf = Buffer.from(proxy.username ?? "", "utf8");
      const passBuf = Buffer.from(proxy.password ?? "", "utf8");
      if (userBuf.length > 255 || passBuf.length > 255) {
        throw new Error("SOCKS5 credentials exceed 255 bytes");
      }
      socket.write(
        Buffer.concat([
          Buffer.from([0x01, userBuf.length]),
          userBuf,
          Buffer.from([passBuf.length]),
          passBuf,
        ]),
      );
      const authReply = await reader.readExact(2);
      if (authReply[1] !== 0x00) {
        throw new Error("SOCKS5 authentication failed");
      }
    } else if (methodReply[1] !== 0x00) {
      throw new Error(`Unsupported SOCKS5 auth method: ${methodReply[1]}`);
    }

    let addrPayload: Buffer;
    if (target.isLiteralIp && target.family === 4) {
      addrPayload = Buffer.concat([
        Buffer.from([0x01]),
        encodeIpv4Bytes(target.host),
      ]);
    } else if (target.isLiteralIp && target.family === 6) {
      addrPayload = Buffer.concat([
        Buffer.from([0x04]),
        encodeIpv6Bytes(target.host),
      ]);
    } else {
      const hostBuf = Buffer.from(target.host, "utf8");
      if (hostBuf.length === 0 || hostBuf.length > 255) {
        throw new Error("SOCKS5 domain name out of range");
      }
      addrPayload = Buffer.concat([
        Buffer.from([0x03, hostBuf.length]),
        hostBuf,
      ]);
    }
    const portBuf = Buffer.alloc(2);
    portBuf.writeUInt16BE(target.port, 0);
    socket.write(
      Buffer.concat([Buffer.from([0x05, 0x01, 0x00]), addrPayload, portBuf]),
    );

    const replyHead = await reader.readExact(4);
    if (replyHead[0] !== 0x05 || replyHead[1] !== 0x00) {
      throw new Error(`SOCKS5 CONNECT failed with code ${replyHead[1]}`);
    }
    const atyp = replyHead[3];
    if (atyp === 0x01) {
      await reader.readExact(4 + 2);
    } else if (atyp === 0x04) {
      await reader.readExact(16 + 2);
    } else if (atyp === 0x03) {
      const lenBuf = await reader.readExact(1);
      await reader.readExact(lenBuf[0]! + 2);
    } else {
      throw new Error(`Invalid SOCKS5 reply ATYP: ${atyp}`);
    }
    handshakeSucceeded = true;
  } finally {
    reader.detach(handshakeSucceeded);
  }
}

async function performSocks4Handshake(
  socket: Socket,
  proxy: ResolvedUpstreamProxyServer,
  target: UpstreamTunnelTarget,
): Promise<void> {
  if (target.isLiteralIp && target.family === 6) {
    throw new Error("SOCKS4 does not support IPv6 literal targets");
  }
  const reader = new HandshakeReader(socket);
  let handshakeSucceeded = false;
  try {
    const userBuf = Buffer.from(proxy.username ?? "", "utf8");
    const portBuf = Buffer.alloc(2);
    portBuf.writeUInt16BE(target.port, 0);
    if (target.isLiteralIp) {
      socket.write(
        Buffer.concat([
          Buffer.from([0x04, 0x01]),
          portBuf,
          encodeIpv4Bytes(target.host),
          userBuf,
          Buffer.from([0x00]),
        ]),
      );
    } else {
      // SOCKS4a domain extension: DSTIP 0.0.0.1 + null-terminated hostname.
      const hostBuf = Buffer.from(target.host, "utf8");
      socket.write(
        Buffer.concat([
          Buffer.from([0x04, 0x01]),
          portBuf,
          Buffer.from([0x00, 0x00, 0x00, 0x01]),
          userBuf,
          Buffer.from([0x00]),
          hostBuf,
          Buffer.from([0x00]),
        ]),
      );
    }
    const reply = await reader.readExact(8);
    if (reply[0] !== 0x00 || reply[1] !== 0x5a) {
      throw new Error(`SOCKS4 CONNECT failed with code ${reply[1]}`);
    }
    handshakeSucceeded = true;
  } finally {
    reader.detach(handshakeSucceeded);
  }
}

/**
 * Opens an established TCP tunnel through an upstream HTTP, HTTPS, SOCKS5, or
 * SOCKS4/4a proxy to `target`. Any bytes received immediately after the proxy
 * handshake remain buffered on the returned socket via `unshift()`.
 */
export async function dialUpstreamProxyTunnel(
  proxy: ResolvedUpstreamProxyServer,
  target: UpstreamTunnelTarget,
  timeoutMs = UPSTREAM_HANDSHAKE_TIMEOUT_MS,
  ownProxyPorts?: OwnProxyPortSet,
  tlsCa?: string | Buffer,
): Promise<Socket> {
  const socket = await openProxySocket(proxy, timeoutMs, ownProxyPorts, tlsCa);
  const timer = setTimeout(() => {
    socket.destroy(new Error("Upstream proxy handshake timeout"));
  }, timeoutMs);
  timer.unref?.();
  try {
    if (proxy.kind === "http" || proxy.kind === "https") {
      await performHttpConnectHandshake(socket, proxy, target);
    } else if (proxy.kind === "socks5") {
      await performSocks5Handshake(socket, proxy, target);
    } else {
      await performSocks4Handshake(socket, proxy, target);
    }
    return socket;
  } catch (error) {
    socket.destroy();
    throw error;
  } finally {
    clearTimeout(timer);
  }
}
