import { setTimeout as delay } from "node:timers/promises";

import {
  SYSTEM_NO_PROXY_VARIABLE,
  SYSTEM_PROXY_VARIABLE,
  applyProcessProxyEnvironment,
  collectNoProxyEntries,
  findEnvValue,
  hasConfiguredProxy,
  httpProxyUrl,
  noProxyEntries,
  normalizeNoProxy,
  parseProxyUrl,
  type ProcessProxyConfig,
} from "@linger/local-installation/service-proxy";

export { applyProcessProxyEnvironment };

// The voice websocket the services open; a PAC script is evaluated for it.
const SONIOX_URL = "wss://stt-rt.soniox.com/transcribe-websocket";
// Generic HTTPS target for resolving an outbound OS proxy when no specific URL
// is known yet (for example when launching the Computer daemon).
const DEFAULT_PROCESS_PROXY_PROBE_URL = "https://api.openai.com";
// A PAC, WPAD, or login-shell lookup can take seconds; startup never waits longer.
const RESOLVE_TIMEOUT_MS = 1_500;

const CHROMIUM_PROXY_SCHEMES: Readonly<Record<string, string>> = {
  "http:": "http:",
  "https:": "https:",
  "socks4:": "socks4:",
  "socks5:": "socks5:",
  "socks5h:": "socks5:",
};

const CHROMIUM_LOOPBACK_BYPASS = [
  "localhost",
  "127.0.0.1",
  "[::1]",
  "<local>",
] as const;

type BoundedOutcome<T> =
  | { readonly status: "resolved"; readonly value: T }
  | { readonly status: "rejected" }
  | { readonly status: "timeout" };

async function awaitBounded<T>(
  promise: Promise<T>,
  timeoutMs: number,
): Promise<BoundedOutcome<T>> {
  const timeout = new AbortController();
  // Always observe rejections so a late failure after timeout never surfaces
  // as an unhandled rejection.
  const settled: Promise<BoundedOutcome<T>> = promise.then(
    (value) => ({ status: "resolved", value }),
    () => ({ status: "rejected" }),
  );
  try {
    return await Promise.race([
      settled,
      delay(
        timeoutMs,
        { status: "timeout" as const },
        { ref: false, signal: timeout.signal },
      ),
    ]);
  } finally {
    timeout.abort();
  }
}

/**
 * The proxy URL for Chromium's first choice in a resolveProxy answer such as
 * "PROXY 127.0.0.1:7890; DIRECT". DIRECT and SOCKS give none: the services'
 * proxy support tunnels through HTTP proxies only.
 */
export function proxyUrlFromResolution(resolution: string): string | undefined {
  const [scheme, address] = (resolution.split(";")[0] ?? "")
    .trim()
    .split(/\s+/);
  if (!address) return undefined;
  if (scheme === "PROXY") return `http://${address}`;
  if (scheme === "HTTPS") return `https://${address}`;
  return undefined;
}

export interface SystemProxy {
  /** Variables for the installer that starts the services. */
  readonly env: Record<string, string>;
  /** For the log only; never the address. */
  readonly source:
    | "environment"
    | "login shell"
    | "system"
    | "none"
    | "unavailable";
}

export interface SystemProxyOptions {
  /** Login shell environment resolved at startup, for Dock/Finder launches. */
  readonly loginShellEnv?: Promise<
    Readonly<Record<string, string>> | undefined
  >;
  /** Maximum wait for Chromium's `resolveProxy`. */
  readonly timeoutMs?: number;
  /** Maximum wait for `loginShellEnv` before falling back to Chromium. */
  readonly loginShellTimeoutMs?: number;
  /** Target URL passed to Chromium's `resolveProxy`. */
  readonly probeUrl?: string;
}

export interface ResolvedProcessProxy extends ProcessProxyConfig {
  /** Extra NO_PROXY entries collected from the login shell, merged at apply time. */
  readonly extraNoProxy: readonly string[];
  /** For the log only; never the address. */
  readonly source: SystemProxy["source"];
}

interface AmbientProxyResolution {
  readonly source: SystemProxy["source"];
  readonly httpsProxy?: string;
  readonly httpProxy?: string;
  readonly shellNoProxy: readonly string[];
}

async function resolveAmbientProxy(
  env: Readonly<Record<string, string | undefined>>,
  resolveProxy: ((url: string) => Promise<string>) | undefined,
  options: SystemProxyOptions | undefined,
  config: {
    readonly explicitKeys: readonly string[];
    readonly defaultProbeUrl: string;
    readonly includeHttpProxy: boolean;
  },
): Promise<AmbientProxyResolution> {
  if (hasConfiguredProxy(env, config.explicitKeys)) {
    return { source: "environment", shellNoProxy: [] };
  }

  const timeoutMs = options?.timeoutMs ?? RESOLVE_TIMEOUT_MS;
  const loginShellTimeoutMs = options?.loginShellTimeoutMs ?? timeoutMs;

  let shellEnv: Readonly<Record<string, string>> | undefined;
  if (options?.loginShellEnv) {
    const resolved = await awaitBounded(
      options.loginShellEnv,
      loginShellTimeoutMs,
    );
    if (resolved.status === "resolved") shellEnv = resolved.value;
  }

  const shellNoProxy = [...new Set(collectNoProxyEntries(shellEnv))];
  const shellHttpsProxy = httpProxyUrl(
    findEnvValue(shellEnv, "HTTPS_PROXY")?.value,
  );
  const shellHttpProxy = config.includeHttpProxy
    ? httpProxyUrl(findEnvValue(shellEnv, "HTTP_PROXY")?.value)
    : undefined;
  if (shellHttpsProxy || shellHttpProxy) {
    return {
      source: "login shell",
      ...(shellHttpsProxy ? { httpsProxy: shellHttpsProxy } : {}),
      ...(shellHttpProxy ? { httpProxy: shellHttpProxy } : {}),
      shellNoProxy,
    };
  }

  if (!resolveProxy) return { source: "none", shellNoProxy };
  let resolutionPromise: Promise<string>;
  try {
    resolutionPromise = resolveProxy(
      options?.probeUrl ?? config.defaultProbeUrl,
    );
  } catch {
    return { source: "unavailable", shellNoProxy };
  }
  const resolution = await awaitBounded(resolutionPromise, timeoutMs);
  if (resolution.status !== "resolved") {
    return { source: "unavailable", shellNoProxy };
  }
  const proxy = proxyUrlFromResolution(resolution.value);
  if (!proxy) return { source: "none", shellNoProxy };
  return {
    source: "system",
    httpsProxy: proxy,
    ...(config.includeHttpProxy ? { httpProxy: proxy } : {}),
    shellNoProxy,
  };
}

/**
 * Resolves an HTTP(S) proxy for child processes that read standard proxy
 * variables directly (`HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY`) such as BYOK
 * probes and the Computer daemon. Leaves the environment untouched when the
 * user already set `HTTPS_PROXY` or `HTTP_PROXY`.
 */
export async function resolveProcessProxyEnv(
  env: Readonly<Record<string, string | undefined>>,
  resolveProxy: ((url: string) => Promise<string>) | undefined,
  options?: SystemProxyOptions,
): Promise<ResolvedProcessProxy> {
  const resolved = await resolveAmbientProxy(env, resolveProxy, options, {
    explicitKeys: ["HTTPS_PROXY", "HTTP_PROXY"],
    defaultProbeUrl: DEFAULT_PROCESS_PROXY_PROBE_URL,
    includeHttpProxy: true,
  });
  return {
    ...(resolved.httpsProxy ? { httpsProxy: resolved.httpsProxy } : {}),
    ...(resolved.httpProxy ? { httpProxy: resolved.httpProxy } : {}),
    extraNoProxy: resolved.shellNoProxy,
    source: resolved.source,
  };
}

/**
 * The proxy for the installer, as `LINGER_SYSTEM_HTTPS_PROXY` (and optional
 * `LINGER_SYSTEM_NO_PROXY`), which passes it only to TeamHub and node-services.
 * Precedence: app environment (`process.env`) -> login shell HTTP(S) proxy ->
 * Chromium system proxy -> none.
 */
export async function systemProxy(
  env: NodeJS.ProcessEnv,
  resolveProxy: ((url: string) => Promise<string>) | undefined,
  options?: SystemProxyOptions,
): Promise<SystemProxy> {
  const resolved = await resolveAmbientProxy(env, resolveProxy, options, {
    explicitKeys: ["HTTPS_PROXY"],
    defaultProbeUrl: SONIOX_URL,
    includeHttpProxy: false,
  });
  if (!resolved.httpsProxy) return { env: {}, source: resolved.source };
  const shellNoProxy = normalizeNoProxy(resolved.shellNoProxy.join(","));
  return {
    env: {
      [SYSTEM_PROXY_VARIABLE]: resolved.httpsProxy,
      ...(shellNoProxy ? { [SYSTEM_NO_PROXY_VARIABLE]: shellNoProxy } : {}),
    },
    source: resolved.source,
  };
}

function chromiumProxyServer(value: string | undefined): string | undefined {
  const parsed = parseProxyUrl(value);
  // Chromium ProxyConfig.proxyRules does not carry embedded credentials; fall
  // back to the default session (which can use OS proxy auth) instead of
  // sending unauthenticated fixed-server rules.
  if (!parsed || parsed.username || parsed.password) return undefined;
  const scheme = CHROMIUM_PROXY_SCHEMES[parsed.protocol];
  return scheme ? `${scheme}//${parsed.host}` : undefined;
}

function chromiumBypassRule(entry: string): string {
  // Bare IPv6 literals such as `::1` need brackets in Chromium bypass rules,
  // while CIDR ranges (`fd00::/8`) and `host:port` stay as written.
  if (
    !entry.startsWith("[") &&
    !entry.includes("/") &&
    entry.split(":").length > 2
  )
    return `[${entry}]`;
  return entry;
}

function envNoProxyEntries(
  env: Readonly<Record<string, string | undefined>> | undefined,
): string[] {
  if (!env) return [];
  const upper = noProxyEntries(env.NO_PROXY);
  return upper.length > 0 ? upper : noProxyEntries(env.no_proxy);
}

export interface ChromiumProxyConfig {
  readonly mode: "fixed_servers";
  readonly proxyRules: string;
  readonly proxyBypassRules: string;
}

/**
 * Builds an Electron/Chromium `ProxyConfig` from `HTTPS_PROXY`/`https_proxy`
 * (and optional `HTTP_PROXY`/`http_proxy` and `NO_PROXY`/`no_proxy`). Returns
 * undefined when no valid HTTPS proxy is set so the caller keeps the OS system
 * proxy.
 */
export function chromiumProxyConfigFromEnv(
  env: Readonly<Record<string, string | undefined>> | undefined,
  fallbackNoProxyEnv?: Readonly<Record<string, string | undefined>>,
): ChromiumProxyConfig | undefined {
  if (!env) return undefined;
  const httpsProxy =
    chromiumProxyServer(env.HTTPS_PROXY) ??
    chromiumProxyServer(env.https_proxy);
  if (!httpsProxy) return undefined;
  const httpProxy =
    chromiumProxyServer(env.HTTP_PROXY) ?? chromiumProxyServer(env.http_proxy);
  const proxyRules = httpProxy
    ? `https=${httpsProxy};http=${httpProxy}`
    : `https=${httpsProxy}`;
  const bypass = [
    ...envNoProxyEntries(fallbackNoProxyEnv),
    ...envNoProxyEntries(env),
  ].map(chromiumBypassRule);
  return {
    mode: "fixed_servers",
    proxyRules,
    proxyBypassRules: [
      ...new Set([...bypass, ...CHROMIUM_LOOPBACK_BYPASS]),
    ].join(","),
  };
}

export interface ProxyFetchSession {
  setProxy(config: ChromiumProxyConfig): Promise<void>;
  fetch(input: string | Request, init?: RequestInit): Promise<Response>;
}

export interface ProxiedFetchOptions {
  readonly env?: NodeJS.ProcessEnv;
  readonly loginShellEnv?: Promise<
    Readonly<Record<string, string>> | undefined
  >;
  readonly loginShellTimeoutMs?: number;
  /** Chromium default-session fetch (e.g. `net.fetch`), honoring OS proxy. */
  readonly defaultFetch: (
    input: string | Request,
    init?: RequestInit,
  ) => Promise<Response>;
  /** Lazily creates an isolated in-memory Session for explicit env/shell proxy. */
  readonly createProxySession: () => ProxyFetchSession;
  /** Logged once when proxy routing settles; never receives the proxy address. */
  readonly onResolved?: (info: {
    readonly source: "environment" | "login shell" | "electron_net";
    readonly ms: number;
  }) => void;
  /** Called if configuring the isolated proxy session fails before falling back. */
  readonly onError?: (error: unknown) => void;
}

type ElectronFetch = (
  input: string | Request,
  init?: RequestInit,
) => Promise<Response>;

/**
 * Returns a `typeof fetch` for Desktop outbound HTTPS calls that follow
 * redirects natively (such as `UpdaterModule`), backed by Chromium's network
 * stack. Honors `process.env` proxy, then bounded `loginShellEnv` proxy via an
 * isolated in-memory Electron session, otherwise delegates to `defaultFetch`
 * (`net.fetch`, reported as `"electron_net"` because it handles both direct
 * connections and OS system proxies without resolving an explicit proxy URL).
 * Do not wire to `redirect: "manual"` callers such as `followHttps`: Electron's
 * `net.fetch` rejects 3xx responses under `redirect: "manual"`.
 */
export function createProxiedFetch(options: ProxiedFetchOptions): typeof fetch {
  const env = options.env ?? process.env;
  const timeoutMs = options.loginShellTimeoutMs ?? RESOLVE_TIMEOUT_MS;
  let settled:
    | { readonly kind: "default" }
    | {
        readonly kind: "proxy";
        readonly session: Promise<ProxyFetchSession | undefined>;
      }
    | undefined;
  let initialShellWait: Promise<void> | undefined;
  let shellTimedOut = false;
  let reported = false;

  const report = (
    source: "environment" | "login shell" | "electron_net",
    ms: number,
  ): void => {
    if (reported) return;
    reported = true;
    options.onResolved?.({ source, ms });
  };

  const configureProxy = (
    config: ChromiumProxyConfig,
    source: "environment" | "login shell",
    startedAt: number,
  ): Promise<ProxyFetchSession | undefined> => {
    let ses: ProxyFetchSession;
    try {
      ses = options.createProxySession();
    } catch (error) {
      options.onError?.(error);
      return Promise.resolve(undefined);
    }
    return ses.setProxy(config).then(
      () => {
        report(source, Date.now() - startedAt);
        return ses;
      },
      (error) => {
        options.onError?.(error);
        return undefined;
      },
    );
  };

  const resolveFetcher = async (): Promise<ElectronFetch> => {
    if (!settled) {
      const hasEnvHttpsProxy = Boolean(
        env.HTTPS_PROXY?.trim() || env.https_proxy?.trim(),
      );
      const envConfig = chromiumProxyConfigFromEnv(env);
      if (envConfig) {
        settled = {
          kind: "proxy",
          session: configureProxy(envConfig, "environment", Date.now()),
        };
      } else if (hasEnvHttpsProxy || !options.loginShellEnv) {
        settled = { kind: "default" };
        report("electron_net", 0);
      } else if (shellTimedOut) {
        // Yield one microtask so a loginShellEnv that already resolved in the
        // current turn upgrades `settled` before falling back, without waiting
        // another timeout window.
        await Promise.resolve();
      } else {
        if (!initialShellWait) {
          const startedAt = Date.now();
          // Observe loginShellEnv once in the background so a slow shell still
          // upgrades `settled` once it finishes without stalling later fetches.
          const shellSettled = options.loginShellEnv.then(
            (shellEnv) => {
              const shellConfig = chromiumProxyConfigFromEnv(shellEnv, env);
              if (shellConfig) {
                settled = {
                  kind: "proxy",
                  session: configureProxy(
                    shellConfig,
                    "login shell",
                    startedAt,
                  ),
                };
              } else {
                settled = { kind: "default" };
                report("electron_net", Date.now() - startedAt);
              }
            },
            () => {
              settled = { kind: "default" };
              report("electron_net", Date.now() - startedAt);
            },
          );
          initialShellWait = awaitBounded(shellSettled, timeoutMs).then(
            (outcome) => {
              if (outcome.status === "timeout") shellTimedOut = true;
            },
          );
        }
        await initialShellWait;
      }
    }
    if (settled?.kind === "proxy") {
      const ses = await settled.session;
      if (ses) return (input, init) => ses.fetch(input, init);
    }
    return options.defaultFetch;
  };

  return (async (input, init) => {
    const fetcher = await resolveFetcher();
    const target = input instanceof URL ? input.toString() : input;
    const requestInit: RequestInit =
      init?.credentials !== undefined ? init : { ...init, credentials: "omit" };
    return fetcher(target, requestInit);
  }) as typeof fetch;
}
