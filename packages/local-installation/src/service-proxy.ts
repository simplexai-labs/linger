// The Desktop passes the proxy it resolved (from login shell or system proxy)
// under these names, not as HTTPS_PROXY / NO_PROXY, so that only TeamHub,
// node-services, and BYOK model-source commands get it: every https call
// TeamHub makes to the outside (voice keys and file transcription, Composio,
// web search, connected-app file transfers), the voice workers' Soniox and xAI
// websockets, and BYOK endpoint checks/model listing. The installer's own
// downloads, pnpm, the local models, LiveKit and the web server keep
// connecting as they did.
export const SYSTEM_PROXY_VARIABLE = "LINGER_SYSTEM_HTTPS_PROXY";
export const SYSTEM_NO_PROXY_VARIABLE = "LINGER_SYSTEM_NO_PROXY";

// Services reach each other over loopback, which a proxy must never carry.
const LOOPBACK = ["localhost", "127.0.0.1", "::1"];
export const DEFAULT_NO_PROXY = LOOPBACK.join(",");

// Reject ASCII control characters before URL parsing (WHATWG URL strips CR/LF/TAB)
// and before publishing values into generated dotenv files.
// eslint-disable-next-line no-control-regex
const CONTROL_CHAR = /[\u0000-\u001f\u007f]/;

/**
 * Parses and validates the syntactic shape of a single-line proxy URL
 * (no ASCII control characters, non-empty hostname, no path/query/hash).
 * Callers apply their own allowed-scheme and credential rules.
 */
export function parseProxyUrl(value: string | undefined): URL | undefined {
  if (!value || CONTROL_CHAR.test(value)) return undefined;
  const trimmed = value.trim();
  if (!trimmed) return undefined;
  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return undefined;
  }
  if (!parsed.hostname) return undefined;
  if (
    parsed.search ||
    parsed.hash ||
    (parsed.pathname !== "" && parsed.pathname !== "/")
  )
    return undefined;
  return parsed;
}

/**
 * Validates a proxy URL for HTTP/HTTPS proxy tunneling. Non-HTTP schemes such
 * as `socks5://`, malformed URLs, or values with control characters return
 * undefined.
 */
export function httpProxyUrl(value: string | undefined): string | undefined {
  const parsed = parseProxyUrl(value);
  if (!parsed || (parsed.protocol !== "http:" && parsed.protocol !== "https:"))
    return undefined;
  return value!.trim();
}

/** Splits and sanitizes a comma-separated NO_PROXY value. */
export function noProxyEntries(value: string | undefined): string[] {
  if (!value) return [];
  return value
    .split(",")
    .map((entry) => entry.trim())
    .filter((entry) => entry.length > 0 && !CONTROL_CHAR.test(entry));
}

/** Deduplicates and normalizes a NO_PROXY value, or undefined when empty. */
export function normalizeNoProxy(
  value: string | undefined,
): string | undefined {
  const entries = [...new Set(noProxyEntries(value))];
  return entries.length > 0 ? entries.join(",") : undefined;
}

export interface ProcessProxyConfig {
  /** Resolved HTTPS proxy URL to apply when the target env configures none. */
  readonly httpsProxy?: string;
  /** Resolved HTTP proxy URL to apply when the target env configures none. */
  readonly httpProxy?: string;
  /** Extra NO_PROXY entries (for example from a login shell), merged at apply time. */
  readonly extraNoProxy?: readonly string[];
}

/**
 * Looks up an environment variable case-insensitively, preferring the exact
 * spelling and skipping empty or whitespace-only values.
 */
export function findEnvValue(
  env: Readonly<Record<string, string | undefined>> | undefined,
  target: string,
): { readonly key: string; readonly value: string } | undefined {
  if (!env) return undefined;
  const exact = env[target];
  if (exact?.trim()) return { key: target, value: exact };
  const upper = target.toUpperCase();
  for (const [key, value] of Object.entries(env)) {
    if (key !== target && key.toUpperCase() === upper && value?.trim()) {
      return { key, value };
    }
  }
  return undefined;
}

/** Reports whether any of `names` has a non-empty value case-insensitively. */
export function hasConfiguredProxy(
  env: Readonly<Record<string, string | undefined>>,
  names: readonly string[],
): boolean {
  return names.some((name) => Boolean(findEnvValue(env, name)));
}

/** Collects sanitized `NO_PROXY` entries across all case variants in `env`. */
export function collectNoProxyEntries(
  env: Readonly<Record<string, string | undefined>> | undefined,
): string[] {
  if (!env) return [];
  const entries: string[] = [];
  for (const [key, value] of Object.entries(env)) {
    if (key.toUpperCase() === "NO_PROXY") {
      entries.push(...noProxyEntries(value));
    }
  }
  return entries;
}

function preferredNoProxyKey(
  env: Readonly<Record<string, string | undefined>>,
): string {
  if (env.NO_PROXY !== undefined) return "NO_PROXY";
  for (const key of Object.keys(env)) {
    if (key.toUpperCase() === "NO_PROXY" && env[key] !== undefined) {
      return key;
    }
  }
  return "NO_PROXY";
}

/**
 * Reads `LINGER_SYSTEM_HTTPS_PROXY` and `LINGER_SYSTEM_NO_PROXY` from `env`
 * into a validated `ProcessProxyConfig`, or undefined when no valid HTTP(S)
 * system proxy was passed.
 */
export function systemProxyConfig(
  env: NodeJS.ProcessEnv,
  options?: { readonly includeHttpProxy?: boolean },
): ProcessProxyConfig | undefined {
  // Read by their literal names: the env inventory check finds only literal reads.
  const httpsProxy = httpProxyUrl(env.LINGER_SYSTEM_HTTPS_PROXY);
  const inheritedNoProxy = env.LINGER_SYSTEM_NO_PROXY;
  if (!httpsProxy) return undefined;
  return {
    httpsProxy,
    ...(options?.includeHttpProxy ? { httpProxy: httpsProxy } : {}),
    extraNoProxy: noProxyEntries(inheritedNoProxy),
  };
}

/**
 * Unified child-process proxy environment exit. Merges validated HTTP(S) proxy
 * settings onto `env` without overwriting user-configured proxy variables,
 * removes empty/alternate-case duplicate keys, and always guarantees one merged
 * `NO_PROXY` (or existing `no_proxy`) key containing `localhost,127.0.0.1,::1`.
 */
export function applyProcessProxyEnvironment(
  env: Readonly<Record<string, string>>,
  proxy: ProcessProxyConfig | undefined,
): Record<string, string>;
export function applyProcessProxyEnvironment(
  env: NodeJS.ProcessEnv,
  proxy: ProcessProxyConfig | undefined,
): NodeJS.ProcessEnv;
export function applyProcessProxyEnvironment(
  env: Readonly<Record<string, string | undefined>>,
  proxy: ProcessProxyConfig | undefined,
): Record<string, string | undefined> {
  const httpsProxy = httpProxyUrl(proxy?.httpsProxy);
  const httpProxy = httpProxyUrl(proxy?.httpProxy);
  if (!httpsProxy && !httpProxy) {
    return { ...env };
  }
  const explicitKeys = httpProxy
    ? (["HTTPS_PROXY", "HTTP_PROXY"] as const)
    : (["HTTPS_PROXY"] as const);
  if (hasConfiguredProxy(env, explicitKeys)) {
    return { ...env };
  }

  const noProxyKey = preferredNoProxyKey(env);
  const extraNoProxy = (proxy?.extraNoProxy ?? []).flatMap(noProxyEntries);
  const mergedNoProxy = [
    ...new Set([...collectNoProxyEntries(env), ...extraNoProxy, ...LOOPBACK]),
  ].join(",");

  const merged: Record<string, string | undefined> = { ...env };
  for (const key of Object.keys(merged)) {
    const upper = key.toUpperCase();
    if (
      (upper === "NO_PROXY" && key !== noProxyKey) ||
      (httpsProxy && upper === "HTTPS_PROXY" && key !== "HTTPS_PROXY") ||
      (httpProxy && upper === "HTTP_PROXY" && key !== "HTTP_PROXY")
    ) {
      delete merged[key];
    }
  }
  if (httpsProxy) merged.HTTPS_PROXY = httpsProxy;
  if (httpProxy) merged.HTTP_PROXY = httpProxy;
  merged[noProxyKey] = mergedNoProxy;
  return merged;
}

/**
 * The variables TeamHub and node-services add to `env` for the system or login
 * shell proxy: none when the person set HTTPS_PROXY themselves (the services
 * already inherit it) or no valid HTTP/HTTPS proxy was passed. Delegates to
 * `applyProcessProxyEnvironment` with HTTPS-only proxy (keeping HTTP_PROXY
 * unset for local LiveKit/service traffic) and loopback-guaranteed NO_PROXY.
 */
export function systemProxyEnvironment(
  env: NodeJS.ProcessEnv,
): Record<string, string> {
  const proxy = systemProxyConfig(env);
  if (!proxy || hasConfiguredProxy(env, ["HTTPS_PROXY"])) return {};
  const applied = applyProcessProxyEnvironment(env, proxy);
  const noProxyKey = preferredNoProxyKey(env);
  const noProxy = applied[noProxyKey];
  if (!applied.HTTPS_PROXY || !noProxy) return {};
  return {
    HTTPS_PROXY: applied.HTTPS_PROXY,
    [noProxyKey]: noProxy,
  };
}
