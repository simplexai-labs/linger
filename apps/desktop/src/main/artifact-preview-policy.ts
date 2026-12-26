// Pure security, navigation, SSRF, DNS IP classification, and permission
// policy for isolated HTML artifact preview views, kept free of Electron
// imports for direct unit testing.

import { lookup as dnsLookup } from "node:dns/promises";
import { isIP } from "node:net";

import {
  DOCUMENT_PREVIEW_PATH_PREFIX,
  parseDocumentPreviewUrl,
} from "@linger/service-kit/document-preview-url";

const MAX_FILENAME_LENGTH = 120;
const DNS_LOOKUP_TIMEOUT_MS = 5_000;

const AUTO_ALLOW_PERMISSIONS = new Set([
  "fullscreen",
  "pointerLock",
  "clipboard-sanitized-write",
  "mediaKeySystem",
]);

export type ArtifactPermissionScope =
  | "camera"
  | "microphone"
  | "screen"
  | "geolocation"
  | "notifications"
  | "clipboard_read"
  | "midi";

export type ArtifactPermissionDecision =
  | { readonly kind: "allow" }
  | { readonly kind: "deny" }
  | {
      readonly kind: "prompt";
      readonly scopes: readonly ArtifactPermissionScope[];
    };

export interface ArtifactNetworkPolicy {
  readonly serverUrl: string | undefined;
  readonly allowedPreviewOrigins: ReadonlySet<string>;
  readonly blockedLoopbackPorts: ReadonlySet<number>;
}

export interface ArtifactPreviewOriginPolicy {
  readonly serverUrl: string | undefined;
  readonly approvedPreviewOrigins?: ReadonlySet<string>;
}

export type ArtifactRequestDecision =
  | { readonly kind: "allow" }
  | { readonly kind: "block"; readonly reason: string }
  | {
      readonly kind: "resolve";
      readonly hostname: string;
      readonly port: number;
    };

export type ArtifactHostResolver = (
  hostname: string,
) => Promise<readonly string[]>;

export interface ResolvePublicHostOptions {
  /**
   * When routing through an explicit upstream system proxy (such as Clash in
   * fake-ip + system-proxy mode), allow non-literal domain DNS responses in
   * RFC 2544 `198.18.0.0/15` while continuing to reject literal `198.18.x.x`
   * hosts and every loopback, RFC 1918, link-local, metadata, CGNAT, ULA,
   * unspecified, or multicast address. Never set for direct connections.
   */
  readonly allowProxyFakeIpRange?: boolean;
}

export type PinnedPublicHostResult =
  | {
      readonly ok: true;
      readonly address: string;
      readonly family: 4 | 6;
      readonly isLiteralIp: boolean;
    }
  | { readonly ok: false; readonly reason: string };

/**
 * Returns a non-persistent (in-memory) Electron session partition dedicated to
 * a single HTML artifact preview instance so separate documents served from
 * the same preview origin cannot read each other's localStorage or IndexedDB,
 * and remain physically separated from `defaultSession` and
 * `persist:linger-preview`.
 */
export function artifactPreviewPartition(instanceNonce: string): string {
  return `linger-artifact-${instanceNonce}`;
}

/**
 * Validates that a URL is an http(s) Document preview capability URL
 * (`/v0/document-previews/<token>/<path>`) without embedded credentials.
 */
export function artifactPreviewUrl(value: unknown): string | undefined {
  return parseDocumentPreviewUrl(value)?.href;
}

/**
 * Validates that `value` is a well-formed `/v0/document-previews/` capability
 * URL whose origin matches either an explicitly approved isolated preview
 * origin (such as `http://127.0.0.1:<documentPreviewPort>` from
 * `document-preview.env`) or the configured Linger `serverUrl` origin. Rejects
 * untrusted external hosts and unapproved local ports fail-closed.
 */
export function isApprovedArtifactPreviewUrl(
  value: unknown,
  policy: ArtifactPreviewOriginPolicy,
): string | undefined {
  const valid = artifactPreviewUrl(value);
  if (!valid || !policy.serverUrl) return undefined;
  let parsed: URL;
  let server: URL;
  try {
    parsed = new URL(valid);
    server = new URL(policy.serverUrl);
  } catch {
    return undefined;
  }
  if (policy.approvedPreviewOrigins?.has(parsed.origin)) {
    return valid;
  }
  if (parsed.origin === server.origin) {
    return valid;
  }
  return undefined;
}

/**
 * Returns the canonical session root (`<origin>/v0/document-previews/<token>/`)
 * for a validated preview URL, or `undefined` if invalid.
 */
export function artifactPreviewSessionRoot(rawUrl: string): string | undefined {
  return parseDocumentPreviewUrl(rawUrl)?.sessionRoot;
}

/**
 * Reports whether `candidateUrl` stays within the same preview session root as
 * `sessionRoot` (e.g. navigating from `index.html` to `./details.html`).
 */
export function isWithinPreviewSession(
  candidateUrl: string,
  sessionRoot: string,
): boolean {
  try {
    const parsed = new URL(candidateUrl);
    if (
      (parsed.protocol !== "http:" && parsed.protocol !== "https:") ||
      parsed.username ||
      parsed.password
    ) {
      return false;
    }
    return `${parsed.origin}${parsed.pathname}`.startsWith(sessionRoot);
  } catch {
    return false;
  }
}

/**
 * Reports whether two URLs refer to the same document (identical origin and
 * normalized pathname, ignoring fragment and query string).
 */
export function sameDocumentUrl(a: string, b: string): boolean {
  try {
    const parsedA = new URL(a);
    const parsedB = new URL(b);
    return (
      parsedA.origin === parsedB.origin && parsedA.pathname === parsedB.pathname
    );
  } catch {
    return false;
  }
}

function stripControlAndBidiChars(raw: string): string {
  return [...raw]
    .filter((ch) => {
      const code = ch.codePointAt(0) ?? 0;
      // Strip ASCII/C1 control characters and Unicode bidi override marks.
      return !(
        code <= 0x1f ||
        (code >= 0x7f && code <= 0x9f) ||
        (code >= 0x202a && code <= 0x202e) ||
        (code >= 0x2066 && code <= 0x2069)
      );
    })
    .join("");
}

/**
 * Sanitizes an artifact filename for display inside native dialogs (strips
 * control/bidi characters, keeps only the final path segment, and bounds length).
 */
export function sanitizeArtifactDisplayName(
  value: unknown,
  fallbackUrl?: string,
): string {
  const clean = (raw: string): string =>
    stripControlAndBidiChars(raw)
      .replaceAll("\\", "/")
      .split("/")
      .pop()
      ?.trim()
      .slice(0, MAX_FILENAME_LENGTH) ?? "";

  if (typeof value === "string") {
    const cleaned = clean(value);
    if (cleaned) return cleaned;
  }
  if (fallbackUrl) {
    try {
      const parsed = new URL(fallbackUrl);
      const leaf = parsed.pathname.split("/").pop() ?? "";
      const decoded = clean(decodeURIComponent(leaf));
      if (decoded) return decoded;
    } catch {
      // Ignore malformed fallback URL.
    }
  }
  return "preview.html";
}

function normalizeHostname(hostname: string): string {
  return hostname
    .replace(/^\[|\]$/g, "")
    .toLowerCase()
    .replace(/\.+$/, "");
}

function parseIpv4Part(part: string): number | undefined {
  if (!part) return undefined;
  let radix = 10;
  let digits = part;
  if (/^0x[0-9a-f]+$/i.test(part)) {
    radix = 16;
    digits = part.slice(2);
  } else if (/^0[0-7]+$/.test(part)) {
    radix = 8;
    digits = part.slice(1);
  } else if (!/^[0-9]+$/.test(part)) {
    return undefined;
  }
  const value = Number.parseInt(digits, radix);
  if (!Number.isSafeInteger(value) || value < 0 || value > 0xffffffff) {
    return undefined;
  }
  return value;
}

/**
 * Parses canonical dotted-quad IPv4 addresses as well as alternate numeric
 * IPv4 encodings (32-bit decimal integer, hex, octal, and 2/3-part shorthand
 * forms like `127.1` or `0177.0.0.1`) into four octets.
 */
export function parseIpv4Octets(
  raw: string,
): readonly [number, number, number, number] | undefined {
  const parts = raw.split(".");
  if (parts.length < 1 || parts.length > 4) return undefined;
  const nums: number[] = [];
  for (const part of parts) {
    const parsed = parseIpv4Part(part);
    if (parsed === undefined) return undefined;
    nums.push(parsed);
  }
  if (nums.length === 1) {
    const n = nums[0]!;
    return [(n >>> 24) & 0xff, (n >>> 16) & 0xff, (n >>> 8) & 0xff, n & 0xff];
  }
  if (nums.length === 2) {
    const [a, rest] = nums as [number, number];
    if (a > 0xff || rest > 0xffffff) return undefined;
    return [a, (rest >>> 16) & 0xff, (rest >>> 8) & 0xff, rest & 0xff];
  }
  if (nums.length === 3) {
    const [a, b, rest] = nums as [number, number, number];
    if (a > 0xff || b > 0xff || rest > 0xffff) return undefined;
    return [a, b, (rest >>> 8) & 0xff, rest & 0xff];
  }
  const [a, b, c, d] = nums as [number, number, number, number];
  if (a > 0xff || b > 0xff || c > 0xff || d > 0xff) return undefined;
  return [a, b, c, d];
}

function isNonPublicIpv4Octets(
  octets: readonly [number, number, number, number],
): boolean {
  const [a, b, c] = octets;
  if (a === 0) return true; // 0.0.0.0/8 unspecified ("this network")
  if (a === 10) return true; // 10.0.0.0/8 RFC 1918
  if (a === 100 && b >= 64 && b <= 127) return true; // 100.64.0.0/10 CGNAT
  if (a === 127) return true; // 127.0.0.0/8 loopback
  if (a === 169 && b === 254) return true; // 169.254.0.0/16 link-local / metadata
  if (a === 172 && b >= 16 && b <= 31) return true; // 172.16.0.0/12 RFC 1918
  if (a === 192 && b === 0 && c === 0) return true; // 192.0.0.0/24 IETF protocol
  if (a === 192 && b === 0 && c === 2) return true; // 192.0.2.0/24 TEST-NET-1
  if (a === 192 && b === 168) return true; // 192.168.0.0/16 RFC 1918
  if (a === 198 && (b === 18 || b === 19)) return true; // 198.18.0.0/15 benchmark
  if (a === 198 && b === 51 && c === 100) return true; // 198.51.100.0/24 TEST-NET-2
  if (a === 203 && b === 0 && c === 113) return true; // 203.0.113.0/24 TEST-NET-3
  if (a >= 224) return true; // 224.0.0.0/4 multicast + 240.0.0.0/4 reserved
  return false;
}

function parseIpv6Half(tokens: readonly string[]): number[] | undefined {
  const groups: number[] = [];
  for (let i = 0; i < tokens.length; i += 1) {
    const token = tokens[i]!;
    if (token.includes(".")) {
      if (i !== tokens.length - 1) return undefined;
      const ipv4 = parseIpv4Octets(token);
      if (!ipv4) return undefined;
      groups.push(((ipv4[0] << 8) | ipv4[1]) & 0xffff);
      groups.push(((ipv4[2] << 8) | ipv4[3]) & 0xffff);
      continue;
    }
    if (!/^[0-9a-f]{1,4}$/i.test(token)) return undefined;
    groups.push(Number.parseInt(token, 16));
  }
  return groups;
}

export function expandIpv6Groups(raw: string): readonly number[] | undefined {
  const withoutZone = raw.split("%")[0] ?? "";
  if (!withoutZone.includes(":")) return undefined;
  const halves = withoutZone.split("::");
  if (halves.length > 2) return undefined;
  const leftTokens = halves[0] ? halves[0].split(":") : [];
  const left = parseIpv6Half(leftTokens);
  if (!left) return undefined;
  if (halves.length === 1) {
    return left.length === 8 ? left : undefined;
  }
  const rightTokens = halves[1] ? halves[1].split(":") : [];
  const right = parseIpv6Half(rightTokens);
  if (!right) return undefined;
  const missing = 8 - left.length - right.length;
  if (missing < 1) return undefined;
  return [...left, ...new Array<number>(missing).fill(0), ...right];
}

function groupsToIpv4Octets(
  high: number,
  low: number,
): readonly [number, number, number, number] {
  return [(high >>> 8) & 0xff, high & 0xff, (low >>> 8) & 0xff, low & 0xff];
}

function isPublicIpv6Groups(groups: readonly number[]): boolean {
  const [g0, g1, g2, g3, g4, g5, g6, g7] = groups as [
    number,
    number,
    number,
    number,
    number,
    number,
    number,
    number,
  ];
  // ::ffff:0:0/96 (IPv4-mapped IPv6): allow only when embedded IPv4 is public.
  // Deprecated ::/96 (IPv4-compatible) and RFC 2765 ::ffff:0:0:0/96
  // (IPv4-translated) stay rejected by the positive allowlist below.
  if (
    g0 === 0 &&
    g1 === 0 &&
    g2 === 0 &&
    g3 === 0 &&
    g4 === 0 &&
    g5 === 0xffff
  ) {
    return !isNonPublicIpv4Octets(groupsToIpv4Octets(g6, g7));
  }
  // 64:ff9b::/96 (RFC 6052 well-known NAT64): allow only when embedded IPv4
  // is public. 64:ff9b:1::/48 (RFC 8215 local NAT64) and other 64:ff9b::
  // prefixes stay rejected below.
  if (
    g0 === 0x0064 &&
    g1 === 0xff9b &&
    g2 === 0 &&
    g3 === 0 &&
    g4 === 0 &&
    g5 === 0
  ) {
    return !isNonPublicIpv4Octets(groupsToIpv4Octets(g6, g7));
  }
  // Positive global unicast allowlist: 2000::/3 only.
  if ((g0 & 0xe000) !== 0x2000) {
    return false;
  }
  // Exclude 2001::/23 (IETF protocol assignments: Teredo 2001::/32,
  // BMWG benchmarking 2001:2::/48, ORCHID/ORCHIDv2, etc.).
  if (g0 === 0x2001 && (g1 & 0xfe00) === 0x0000) {
    return false;
  }
  // Exclude 2001:db8::/32 (RFC 3849 documentation).
  if (g0 === 0x2001 && g1 === 0x0db8) {
    return false;
  }
  // Exclude 3fff::/20 (RFC 9637 documentation).
  if (g0 === 0x3fff && (g1 & 0xf000) === 0x0000) {
    return false;
  }
  // 2002::/16 (6to4): allow only when embedded IPv4 (groups 1 and 2) is public.
  if (g0 === 0x2002) {
    return !isNonPublicIpv4Octets(groupsToIpv4Octets(g1, g2));
  }
  return true;
}

const INTERNAL_NON_PUBLIC_HOSTS = new Set([
  "localhost",
  "localhost.localdomain",
  "metadata.google.internal",
  "metadata.goog",
  "instance-data.ec2.internal",
  "host.docker.internal",
  "gateway.docker.internal",
  "host.containers.internal",
  "host.lima.internal",
]);

const INTERNAL_NON_PUBLIC_HOST_SUFFIXES = [
  ".localhost",
  ".local",
  ".lan",
  ".internal",
  ".intranet",
  ".corp",
  ".home.arpa",
  ".localdomain",
  ".localnet",
  ".private",
];

/**
 * Reports whether `rawIp` falls inside RFC 2544 benchmark range
 * `198.18.0.0/15`, which Clash and similar transparent/fake-ip proxies assign
 * to synthetic DNS answers. Literal requests to `198.18.0.0/15` remain blocked
 * unconditionally; only non-literal hostnames routed through an explicit
 * upstream proxy may opt in via `allowProxyFakeIpRange`.
 */
export function isBenchmarkFakeIpAddress(rawIp: string): boolean {
  const host = normalizeHostname(rawIp);
  if (!host) return false;
  const ipv4 = parseIpv4Octets(host);
  return (
    ipv4 !== undefined && ipv4[0] === 198 && (ipv4[1] === 18 || ipv4[1] === 19)
  );
}

/**
 * Reports whether `rawIp` is a non-public IPv4/IPv6 address (loopback,
 * unspecified, private, link-local, CGNAT, ULA, multicast, reserved,
 * documentation/benchmarking, Teredo/non-global-unicast IPv6, scoped zone ID,
 * or embedded non-public IPv4). Fails closed (`true`) on unparseable inputs.
 */
export function isNonPublicIpAddress(rawIp: string): boolean {
  const host = normalizeHostname(rawIp);
  if (!host || host.includes("%")) return true;
  const ipv4 = parseIpv4Octets(host);
  if (ipv4) {
    return isNonPublicIpv4Octets(ipv4);
  }
  const ipv6 = expandIpv6Groups(host);
  if (ipv6) {
    return !isPublicIpv6Groups(ipv6);
  }
  return true;
}

function isLiteralIpHost(hostname: string): boolean {
  const host = normalizeHostname(hostname);
  return (
    isIP(host) !== 0 ||
    parseIpv4Octets(host) !== undefined ||
    expandIpv6Groups(host) !== undefined
  );
}

function isNumericOrHexIpv4LikeHost(host: string): boolean {
  const idx = host.lastIndexOf(".");
  if (idx < 0 || idx === host.length - 1) return false;
  const lastLabel = host.slice(idx + 1);
  return /^[0-9]+$/.test(lastLabel) || /^0x[0-9a-f]+$/i.test(lastLabel);
}

export function isLoopbackOrPrivateHost(hostname: string): boolean {
  const host = normalizeHostname(hostname);
  if (!host) return false;
  if (host.includes("%")) return true;
  if (isLiteralIpHost(host)) {
    return isNonPublicIpAddress(host);
  }
  if (isNumericOrHexIpv4LikeHost(host)) {
    return true;
  }
  if (INTERNAL_NON_PUBLIC_HOSTS.has(host) || !host.includes(".")) {
    return true;
  }
  for (const suffix of INTERNAL_NON_PUBLIC_HOST_SUFFIXES) {
    if (host.endsWith(suffix)) {
      return true;
    }
  }
  return false;
}

function effectivePort(parsed: URL): number {
  if (parsed.port) {
    const num = Number(parsed.port);
    if (Number.isInteger(num) && num >= 0 && num <= 65535) return num;
  }
  return parsed.protocol === "https:" || parsed.protocol === "wss:" ? 443 : 80;
}

function matchesServerEndpoint(
  parsed: URL,
  serverUrl: string | undefined,
): boolean {
  return matchesServerHostPort(
    parsed.hostname,
    effectivePort(parsed),
    serverUrl,
  );
}

/**
 * Reports whether a `(hostname, port)` pair matches the configured Linger main
 * server endpoint (case-insensitive, trailing-dot normalized).
 */
export function matchesServerHostPort(
  hostname: string,
  port: number,
  serverUrl: string | undefined,
): boolean {
  if (!serverUrl) return false;
  try {
    const server = new URL(serverUrl);
    return (
      normalizeHostname(hostname) === normalizeHostname(server.hostname) &&
      port === effectivePort(server)
    );
  } catch {
    return false;
  }
}

/**
 * Resolves `hostname` once and pins a single validated global unicast IPv4/IPv6
 * address for socket-level connection, eliminating DNS rebinding TOCTOU windows
 * on direct connections. Rejects `localhost`, literal non-public/alternate
 * numeric IPs (including literal `198.18.0.0/15`), DNS responses containing
 * any loopback/private/link-local/metadata/ULA IP, and DNS failures.
 */
export async function resolveAndPinPublicHost(
  hostname: string,
  resolveHost: ArtifactHostResolver = defaultArtifactHostResolver,
  options?: ResolvePublicHostOptions,
): Promise<PinnedPublicHostResult> {
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u0020\u007f]/.test(hostname)) {
    return { ok: false, reason: "invalid_host" };
  }
  const host = normalizeHostname(hostname);
  if (!host) {
    return { ok: false, reason: "empty_host" };
  }
  if (isLoopbackOrPrivateHost(host)) {
    return { ok: false, reason: "non_public_host" };
  }
  const ipv4 = parseIpv4Octets(host);
  if (ipv4) {
    return {
      ok: true,
      address: `${ipv4[0]}.${ipv4[1]}.${ipv4[2]}.${ipv4[3]}`,
      family: 4,
      isLiteralIp: true,
    };
  }
  if (isIP(host) === 6 || expandIpv6Groups(host) !== undefined) {
    const stripped = host.split("%")[0] ?? host;
    if (isIP(stripped) !== 6) {
      return { ok: false, reason: "invalid_ip" };
    }
    return { ok: true, address: stripped, family: 6, isLiteralIp: true };
  }

  let addresses: readonly string[];
  try {
    addresses = await resolveHost(host);
  } catch {
    return { ok: false, reason: "dns_lookup_failed" };
  }
  if (addresses.length === 0) {
    return { ok: false, reason: "dns_empty_result" };
  }
  let firstAddress: string | undefined;
  let firstFamily: 4 | 6 | undefined;
  for (const ip of addresses) {
    const family = isIP(ip);
    if (family !== 4 && family !== 6) {
      return { ok: false, reason: "invalid_resolved_ip" };
    }
    if (isNonPublicIpAddress(ip)) {
      if (options?.allowProxyFakeIpRange && isBenchmarkFakeIpAddress(ip)) {
        if (!firstAddress) {
          firstAddress = ip;
          firstFamily = family;
        }
        continue;
      }
      return { ok: false, reason: "resolved_non_public_ip" };
    }
    if (!firstAddress) {
      firstAddress = ip;
      firstFamily = family;
    }
  }
  if (!firstAddress || !firstFamily) {
    return { ok: false, reason: "invalid_resolved_ip" };
  }
  return {
    ok: true,
    address: firstAddress,
    family: firstFamily,
    isLiteralIp: false,
  };
}

/**
 * Computes Chromium `proxyBypassRules` for an isolated HTML artifact preview
 * session: disables Chromium's implicit loopback bypass (`<-loopback>`) and
 * allows direct connections ONLY to the active preview origin's `host:port`.
 */
export function artifactPreviewProxyBypassRules(previewOrigin: string): string {
  try {
    const parsed = new URL(previewOrigin);
    if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
      return "<-loopback>";
    }
    const hostPort = parsed.port
      ? parsed.host
      : `${parsed.hostname}:${effectivePort(parsed)}`;
    return `<-loopback>,${hostPort}`;
  } catch {
    return "<-loopback>";
  }
}

/**
 * Synchronously classifies a request originating from an isolated HTML
 * artifact preview:
 * - `"allow"`: safe synthetic scheme, active isolated preview origin, or
 *   explicitly public literal IP address.
 * - `"block"`: disallowed scheme, Linger main server origin, or any literal
 *   loopback/private/link-local/unspecified host (including alternate numeric
 *   IPv4 forms and IPv4-mapped/compatible/NAT64 IPv6 encodings).
 * - `"resolve"`: non-IP hostname that must be resolved to IPs before allowing
 *   so DNS loopback/private aliases (such as `127.0.0.1.nip.io`) cannot bypass
 *   SSRF protection.
 */
export function classifyArtifactRequest(
  requestUrl: string,
  policy: ArtifactNetworkPolicy,
): ArtifactRequestDecision {
  let parsed: URL;
  try {
    parsed = new URL(requestUrl);
  } catch {
    return { kind: "block", reason: "invalid_url" };
  }

  // Allow safe in-page synthetic schemes only.
  if (
    parsed.protocol === "blob:" ||
    parsed.protocol === "data:" ||
    requestUrl === "about:blank" ||
    requestUrl === "about:srcdoc"
  ) {
    return { kind: "allow" };
  }

  // Block file://, app://, chrome://, devtools://, and unknown schemes.
  if (
    parsed.protocol !== "http:" &&
    parsed.protocol !== "https:" &&
    parsed.protocol !== "ws:" &&
    parsed.protocol !== "wss:"
  ) {
    return { kind: "block", reason: "disallowed_scheme" };
  }

  // Always allow HTTP(S) requests targeting an active isolated preview origin,
  // unless that origin shares host:port with Linger's main serverUrl (legacy
  // unisolated deployments must still block non-preview API and WS paths).
  const isHttp = parsed.protocol === "http:" || parsed.protocol === "https:";
  const matchesMainServer = matchesServerEndpoint(parsed, policy.serverUrl);

  if (
    isHttp &&
    policy.allowedPreviewOrigins.has(parsed.origin) &&
    !matchesMainServer
  ) {
    return { kind: "allow" };
  }

  if (matchesMainServer) {
    // When running against a legacy unisolated deployment where previewUrl
    // shares serverUrl, allow only `/v0/document-previews/` requests and block
    // every other path on the main Linger origin.
    if (
      isHttp &&
      policy.allowedPreviewOrigins.has(parsed.origin) &&
      parsed.pathname.startsWith(DOCUMENT_PREVIEW_PATH_PREFIX)
    ) {
      return { kind: "allow" };
    }
    return { kind: "block", reason: "main_server_origin" };
  }

  if (isLoopbackOrPrivateHost(parsed.hostname)) {
    return { kind: "block", reason: "non_public_host" };
  }

  const normalizedHost = normalizeHostname(parsed.hostname);
  if (!normalizedHost) {
    return { kind: "block", reason: "empty_host" };
  }

  // Literal public unicast IPs need no DNS resolution.
  if (isLiteralIpHost(normalizedHost)) {
    return { kind: "allow" };
  }

  return {
    kind: "resolve",
    hostname: normalizedHost,
    port: effectivePort(parsed),
  };
}

/**
 * Synchronous SSRF check for requests originating from an isolated HTML
 * artifact preview. Rejects disallowed schemes, Linger's main origin, and all
 * literal loopback/private/link-local/unspecified hosts (including alternate
 * numeric IPv4/IPv6 forms). Use `isBlockedArtifactRequestAsync` when DNS
 * resolution of hostnames is also required.
 */
export function isBlockedArtifactRequest(
  requestUrl: string,
  policy: ArtifactNetworkPolicy,
): boolean {
  return classifyArtifactRequest(requestUrl, policy).kind === "block";
}

/**
 * Resolves a hostname to all IPv4/IPv6 addresses using the OS resolver with a
 * bounded timeout so stalled DNS lookups fail closed instead of wedging views.
 */
export async function defaultArtifactHostResolver(
  hostname: string,
): Promise<readonly string[]> {
  let timer: NodeJS.Timeout | undefined;
  try {
    const lookupPromise = dnsLookup(hostname, { all: true, verbatim: true });
    const timeoutPromise = new Promise<never>((_resolve, reject) => {
      timer = setTimeout(() => {
        reject(new Error("DNS lookup timed out"));
      }, DNS_LOOKUP_TIMEOUT_MS);
      timer.unref?.();
    });
    const records = await Promise.race([lookupPromise, timeoutPromise]);
    return records.map((record) => record.address);
  } finally {
    if (timer) clearTimeout(timer);
  }
}

/**
 * Full SSRF check combining synchronous static checks with DNS resolution for
 * non-IP hostnames so DNS loopback/private aliases (e.g. `127.0.0.1.nip.io`,
 * `localtest.me`, `10.0.0.1.nip.io`) are blocked before any socket connects.
 * Fails closed when DNS resolution errors or returns no addresses.
 */
export async function isBlockedArtifactRequestAsync(
  requestUrl: string,
  policy: ArtifactNetworkPolicy,
  resolveHost: ArtifactHostResolver = defaultArtifactHostResolver,
  options?: ResolvePublicHostOptions,
): Promise<{ readonly blocked: boolean; readonly reason?: string }> {
  const decision = classifyArtifactRequest(requestUrl, policy);
  if (decision.kind === "allow") {
    return { blocked: false };
  }
  if (decision.kind === "block") {
    return { blocked: true, reason: decision.reason };
  }
  let addresses: readonly string[];
  try {
    addresses = await resolveHost(decision.hostname);
  } catch {
    return { blocked: true, reason: "dns_lookup_failed" };
  }
  if (addresses.length === 0) {
    return { blocked: true, reason: "dns_empty_result" };
  }
  for (const ip of addresses) {
    const family = isIP(ip);
    if (family !== 4 && family !== 6) {
      return { blocked: true, reason: "invalid_resolved_ip" };
    }
    if (isNonPublicIpAddress(ip)) {
      if (options?.allowProxyFakeIpRange && isBenchmarkFakeIpAddress(ip)) {
        continue;
      }
      return { blocked: true, reason: "resolved_non_public_ip" };
    }
    if (matchesServerHostPort(ip, decision.port, policy.serverUrl)) {
      return { blocked: true, reason: "main_server_origin" };
    }
  }
  return { blocked: false };
}

/**
 * Sanitizes an OS window or display title for native screen-picker button
 * labels: strips control characters, collapses whitespace, and truncates
 * cleanly without dropping path segments (so distinct titles like
 * `a/index.html` and `b/index.html` remain distinguishable).
 */
export function sanitizeArtifactDisplaySourceTitle(raw: string): string {
  const cleaned = stripControlAndBidiChars(raw.replace(/[\r\n\t]+/g, " "))
    .replace(/\s+/g, " ")
    .trim();
  if (!cleaned) return "";
  return cleaned.length > 60 ? `${cleaned.slice(0, 59)}…` : cleaned;
}

/**
 * Classifies an Electron permission request or check from an HTML artifact
 * preview:
 * - Low-risk ergonomic capabilities are allowed automatically.
 * - Sensitive hardware and privacy permissions require an explicit per-preview
 *   user confirmation dialog.
 * - On Electron <=44, `getDisplayMedia()` invokes `setPermissionRequestHandler`
 *   with `permission === "media"` and an empty `mediaTypes` array before
 *   invoking `setDisplayMediaRequestHandler`; treat that request as `"screen"`
 *   instead of prompting for camera and microphone. Permission checks with
 *   unknown media type fail closed.
 * - All other capabilities are denied fail-closed.
 */
export function classifyArtifactPermission(
  permission: string,
  details?: {
    readonly mediaTypes?: readonly string[];
    readonly isRequest?: boolean;
  },
): ArtifactPermissionDecision {
  if (AUTO_ALLOW_PERMISSIONS.has(permission)) {
    return { kind: "allow" };
  }
  switch (permission) {
    case "media": {
      const types = details?.mediaTypes;
      if (types === undefined) {
        return { kind: "deny" };
      }
      if (types.length === 0) {
        return details?.isRequest
          ? { kind: "prompt", scopes: ["screen"] }
          : { kind: "deny" };
      }
      const scopes: ArtifactPermissionScope[] = [];
      let hasVideo = false;
      let hasAudio = false;
      for (const type of types) {
        if (type === "video") {
          hasVideo = true;
        } else if (type === "audio") {
          hasAudio = true;
        } else {
          // Fail closed if any requested media type is unrecognized.
          return { kind: "deny" };
        }
      }
      if (hasVideo) scopes.push("camera");
      if (hasAudio) scopes.push("microphone");
      return { kind: "prompt", scopes };
    }
    case "display-capture":
      return { kind: "prompt", scopes: ["screen"] };
    case "geolocation":
      return { kind: "prompt", scopes: ["geolocation"] };
    case "notifications":
      return { kind: "prompt", scopes: ["notifications"] };
    case "clipboard-read":
      return { kind: "prompt", scopes: ["clipboard_read"] };
    case "midi":
    case "midiSysex":
      return { kind: "prompt", scopes: ["midi"] };
    default:
      return { kind: "deny" };
  }
}
