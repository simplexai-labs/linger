import { constants } from "node:fs";
import { open } from "node:fs/promises";
import path from "node:path";
import type { WebPageSignal } from "./web-signals.js";

const maxBridgeConfigBytes = 16 * 1024;
const daemonRequestTimeoutMs = 35_000;

export type DaemonWebChannel = "anonymous_headless" | "anonymous_window";

export interface DaemonWebSearchRequest {
  readonly query: string;
  readonly limit?: number;
  readonly recency?: string;
  readonly sites?: readonly string[];
  readonly channel: DaemonWebChannel;
  readonly sources?: readonly string[];
  readonly free_sources?: readonly string[];
  readonly deadline_ms?: number;
}

export interface DaemonWebSearchResult {
  readonly title: string;
  readonly url: string;
  readonly snippet?: string;
}

export interface DaemonWebSearchResponse {
  readonly channel: string;
  readonly engine: string;
  readonly engines_used?: readonly string[];
  readonly query: string;
  readonly final_url?: string;
  readonly signal: WebPageSignal;
  readonly results: readonly DaemonWebSearchResult[];
}

export interface DaemonWebOpenRequest {
  readonly url: string;
  readonly channel: DaemonWebChannel;
}

export interface DaemonWebOpenResponse {
  readonly channel: string;
  readonly url: string;
  readonly final_url: string;
  readonly title: string;
  readonly text: string;
  readonly truncated: boolean;
  readonly http_status: number;
  readonly signal: WebPageSignal;
}

export interface DaemonWebLoginOpenRequest {
  readonly url: string;
  readonly tenant_id: string;
  readonly agent_id: string;
  readonly agent_token: string;
  readonly run_id?: string;
  readonly task_id?: string;
}

export interface DaemonWebLoginOpenResponse {
  readonly channel: string;
  readonly site_domain: string;
  readonly url: string;
  readonly final_url: string;
  readonly title?: string;
  readonly text: string;
  readonly truncated: boolean;
  readonly signal: WebPageSignal;
  readonly task_pages_used: number;
  readonly daily_pages_used: number;
  readonly max_pages_per_task?: number;
  readonly max_pages_per_day?: number;
}

export interface DaemonCapabilitiesResponse {
  readonly version: number;
  readonly capabilities: readonly string[];
  readonly search_engines?: readonly string[];
  readonly free_search_sources?: readonly string[];
  readonly browser_installed: boolean;
  readonly desktop_available: boolean;
}

export interface DaemonBridgeError {
  readonly ok: false;
  readonly code: string;
  readonly message: string;
}

export interface DaemonBridgeSuccess<T> {
  readonly ok: true;
  readonly data: T;
}

export type DaemonBridgeResult<T> = DaemonBridgeSuccess<T> | DaemonBridgeError;

export interface DaemonWebBridge {
  readonly capabilities: readonly string[];
  readonly searchEngines: readonly string[];
  readonly freeSearchSources: readonly string[];
  getCapabilities(): Promise<DaemonBridgeResult<DaemonCapabilitiesResponse>>;
  search(
    req: DaemonWebSearchRequest,
  ): Promise<DaemonBridgeResult<DaemonWebSearchResponse>>;
  open(
    req: DaemonWebOpenRequest,
  ): Promise<DaemonBridgeResult<DaemonWebOpenResponse>>;
  loginOpen(
    req: DaemonWebLoginOpenRequest,
  ): Promise<DaemonBridgeResult<DaemonWebLoginOpenResponse>>;
}

interface RawBridgeConfig {
  readonly version: number;
  readonly url: string;
  readonly token: string;
  readonly capabilities?: readonly string[];
  readonly search_engines?: readonly string[];
  readonly free_search_sources?: readonly string[];
}

function isLoopbackHttpURL(rawURL: string): boolean {
  try {
    const parsed = new URL(rawURL);
    return (
      parsed.protocol === "http:" &&
      !parsed.username &&
      !parsed.password &&
      (parsed.hostname === "127.0.0.1" || parsed.hostname === "localhost")
    );
  } catch {
    return false;
  }
}

async function readBridgeConfig(
  configPath: string,
): Promise<RawBridgeConfig | undefined> {
  if (!configPath || !path.isAbsolute(configPath)) return undefined;
  let handle;
  try {
    handle = await open(configPath, constants.O_RDONLY | constants.O_NOFOLLOW);
    const stat = await handle.stat();
    if (!stat.isFile() || stat.size <= 0 || stat.size > maxBridgeConfigBytes)
      return undefined;
    const raw = await handle.readFile("utf8");
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed))
      return undefined;
    const rec = parsed as Record<string, unknown>;
    if (
      rec.version !== 1 ||
      typeof rec.url !== "string" ||
      !isLoopbackHttpURL(rec.url) ||
      typeof rec.token !== "string" ||
      !rec.token.trim()
    ) {
      return undefined;
    }
    const caps = Array.isArray(rec.capabilities)
      ? rec.capabilities.filter(
          (item): item is string => typeof item === "string",
        )
      : [];
    const searchEngines = Array.isArray(rec.search_engines)
      ? rec.search_engines.filter(
          (item): item is string => typeof item === "string",
        )
      : [];
    const freeSearchSources = Array.isArray(rec.free_search_sources)
      ? rec.free_search_sources.filter(
          (item): item is string => typeof item === "string",
        )
      : [];
    return {
      version: 1,
      url: rec.url.replace(/\/+$/u, ""),
      token: rec.token.trim(),
      capabilities: caps,
      search_engines: searchEngines,
      free_search_sources: freeSearchSources,
    };
  } catch {
    return undefined;
  } finally {
    await handle?.close().catch(() => undefined);
  }
}

/**
 * Loads the Local Computer Daemon's authenticated loopback web-access bridge
 * from the trusted LINGER_WEB_ACCESS_CONFIG file. Returns undefined when running
 * against an older Daemon or outside a managed Local Computer session.
 */
export async function loadDaemonWebBridge(
  configPath: string | undefined,
  fetchFn: typeof fetch = globalThis.fetch,
): Promise<DaemonWebBridge | undefined> {
  if (!configPath) return undefined;
  const config = await readBridgeConfig(configPath);
  if (!config) return undefined;

  async function requestJSON<T>(
    method: "GET" | "POST",
    pathname: string,
    body?: unknown,
    timeoutMs: number = daemonRequestTimeoutMs,
  ): Promise<DaemonBridgeResult<T>> {
    let response: Response;
    try {
      response = await fetchFn(`${config!.url}${pathname}`, {
        method,
        signal: AbortSignal.timeout(timeoutMs),
        headers: {
          authorization: `Bearer ${config!.token}`,
          ...(body !== undefined ? { "content-type": "application/json" } : {}),
        },
        ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
      });
    } catch {
      return {
        ok: false,
        code: "daemon_unavailable",
        message: "The Local Computer web-access bridge could not be reached.",
      };
    }

    let payload: unknown;
    try {
      payload = await response.json();
    } catch {
      return {
        ok: false,
        code: "invalid_response",
        message: "The Local Computer web-access bridge returned invalid JSON.",
      };
    }

    if (!response.ok) {
      const errObj =
        payload &&
        typeof payload === "object" &&
        "error" in payload &&
        payload.error &&
        typeof payload.error === "object"
          ? (payload.error as Record<string, unknown>)
          : undefined;
      const code =
        typeof errObj?.code === "string" && errObj.code.trim()
          ? errObj.code.trim()
          : `http_${response.status}`;
      const message =
        typeof errObj?.message === "string" && errObj.message.trim()
          ? errObj.message.trim()
          : `Local Computer web-access failed with HTTP ${response.status}.`;
      return { ok: false, code, message };
    }
    return { ok: true, data: payload as T };
  }

  return {
    capabilities: config.capabilities ?? [],
    searchEngines: config.search_engines ?? [],
    freeSearchSources: config.free_search_sources ?? [],
    getCapabilities: () =>
      requestJSON<DaemonCapabilitiesResponse>("GET", "/v1/web/capabilities"),
    search: (req) => {
      const timeoutMs =
        typeof req.deadline_ms === "number" && req.deadline_ms > 0
          ? Math.min(daemonRequestTimeoutMs, req.deadline_ms + 2_000)
          : daemonRequestTimeoutMs;
      return requestJSON<DaemonWebSearchResponse>(
        "POST",
        "/v1/web/search",
        req,
        timeoutMs,
      );
    },
    open: (req) =>
      requestJSON<DaemonWebOpenResponse>("POST", "/v1/web/open", req),
    loginOpen: (req) =>
      requestJSON<DaemonWebLoginOpenResponse>(
        "POST",
        "/v1/web/login-open",
        req,
      ),
  };
}
