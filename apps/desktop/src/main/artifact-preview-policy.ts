// Pure security, navigation, SSRF, and permission policy for isolated HTML
// artifact preview views, kept free of Electron imports for direct unit testing.

import { isIP } from "node:net";

import {
  DOCUMENT_PREVIEW_PATH_PREFIX,
  parseDocumentPreviewUrl,
} from "@linger/service-kit/document-preview-url";

const MAX_FILENAME_LENGTH = 120;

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

function isLoopbackHost(hostname: string): boolean {
  const host = normalizeHostname(hostname);
  if (
    host === "localhost" ||
    (host.endsWith(".localhost") && host.length > ".localhost".length) ||
    host === "::1" ||
    host === "0.0.0.0" ||
    host === "::" ||
    host === "::ffff:0:0" ||
    host === "::ffff:0.0.0.0"
  ) {
    return true;
  }
  if (isIP(host) === 4) {
    return host.startsWith("127.");
  }
  if (host.startsWith("::ffff:")) {
    const mapped = host.slice("::ffff:".length);
    if (mapped.startsWith("127.")) return true;
    const hex = /^([0-9a-f]{1,4}):([0-9a-f]{1,4})$/.exec(mapped);
    if (hex) {
      const high = Number.parseInt(hex[1]!, 16);
      return high >> 8 === 0x7f;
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
  if (!serverUrl) return false;
  try {
    const server = new URL(serverUrl);
    return (
      normalizeHostname(parsed.hostname) ===
        normalizeHostname(server.hostname) &&
      effectivePort(parsed) === effectivePort(server)
    );
  } catch {
    return false;
  }
}

/**
 * Reports whether an HTTP(S)/WS(S) or non-web request originating from an
 * isolated HTML artifact preview must be cancelled to prevent SSRF against
 * Linger's main Web app or internal local services.
 */
export function isBlockedArtifactRequest(
  requestUrl: string,
  policy: ArtifactNetworkPolicy,
): boolean {
  let parsed: URL;
  try {
    parsed = new URL(requestUrl);
  } catch {
    return true;
  }

  // Allow safe in-page synthetic schemes only.
  if (
    parsed.protocol === "blob:" ||
    parsed.protocol === "data:" ||
    requestUrl === "about:blank" ||
    requestUrl === "about:srcdoc"
  ) {
    return false;
  }

  // Block file://, app://, chrome://, devtools://, and unknown schemes.
  if (
    parsed.protocol !== "http:" &&
    parsed.protocol !== "https:" &&
    parsed.protocol !== "ws:" &&
    parsed.protocol !== "wss:"
  ) {
    return true;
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
    return false;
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
      return false;
    }
    return true;
  }

  if (isLoopbackHost(parsed.hostname)) {
    const port = effectivePort(parsed);
    if (policy.blockedLoopbackPorts.has(port)) {
      return true;
    }
    // Also block the main server's port on every loopback alias (e.g. if
    // serverUrl is http://localhost:3000, block 127.0.0.1:3000, localhost.:3000,
    // and [::1]:3000).
    if (policy.serverUrl) {
      try {
        const serverParsed = new URL(policy.serverUrl);
        if (
          isLoopbackHost(serverParsed.hostname) &&
          effectivePort(serverParsed) === port
        ) {
          return true;
        }
      } catch {
        // Ignore invalid serverUrl.
      }
    }
  }

  return false;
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
      const types = details?.mediaTypes ?? [];
      const scopes: ArtifactPermissionScope[] = [];
      if (types.includes("video")) scopes.push("camera");
      if (types.includes("audio")) scopes.push("microphone");
      if (scopes.length > 0) {
        return { kind: "prompt", scopes };
      }
      if (details?.isRequest) {
        return { kind: "prompt", scopes: ["screen"] };
      }
      return { kind: "deny" };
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
