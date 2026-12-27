import type { ChannelExchange } from "./local-channel.js";
import { randomBytes } from "node:crypto";

import { isRecord } from "@linger/service-kit";
import type { JsonLogger } from "@linger/service-kit/node";

import { readBodyWithLimit, type HttpHost } from "../http-host.js";
import { hasBearerToken } from "../service-bearer-auth.js";
import { InvalidPairingInput, type PairingPollResult } from "./adapter.js";
import { readChannelsConfig, type ChannelsConfig } from "./config.js";
import { channelPlugins, type ChannelPlugin } from "./plugins.js";
import { ChannelSupervisor, type AdapterFactory } from "./supervisor.js";
import {
  HttpChannelsTeamHubClient,
  type ChannelsTeamHubClient,
} from "./teamhub-client.js";

const CHANNELS_PREFIX = "/v1/channels";
const RECONCILE_PATH = "/v1/channels:reconcile";
const WAKE_PATH = "/v1/channels:wake";
const PAIRINGS_PATH = "/v1/channels/pairings";
const MAX_JSON_BODY_BYTES = 64 * 1024;
const textDecoder = new TextDecoder();

export interface ChannelsServiceOptions {
  readonly http: HttpHost;
  readonly logger: JsonLogger;
  readonly config?: ChannelsConfig;
  readonly teamHub?: ChannelsTeamHubClient;
  readonly plugins?: readonly ChannelPlugin[];
  readonly createAdapter?: AdapterFactory;
  readonly exchangeChannel?: ChannelExchange;
  readonly fetchImpl?: typeof fetch;
}

export interface ChannelsServiceHandle {
  started(): void;
  stopping(): void;
  stop(): Promise<void>;
}

function errorResponse(
  status: number,
  code: string,
  message: string,
): Response {
  return Response.json(
    {
      error: {
        code,
        message,
        request_id: `request_${randomBytes(16).toString("hex")}`,
      },
    },
    { status },
  );
}

function decodePathSegment(segment: string): string | undefined {
  try {
    const decoded = decodeURIComponent(segment);
    return decoded.length > 0 ? decoded : undefined;
  } catch {
    return undefined;
  }
}

async function readJsonBody(
  request: Request,
): Promise<
  | { readonly ok: true; readonly value: unknown }
  | { readonly ok: false; readonly response: Response }
> {
  const bytes = await readBodyWithLimit(request, MAX_JSON_BODY_BYTES);
  if (!bytes) {
    return {
      ok: false,
      response: errorResponse(
        413,
        "PAYLOAD_TOO_LARGE",
        "Request body too large",
      ),
    };
  }
  try {
    return { ok: true, value: JSON.parse(textDecoder.decode(bytes)) };
  } catch {
    return {
      ok: false,
      response: errorResponse(400, "INVALID_REQUEST", "Invalid JSON body"),
    };
  }
}

function formatPairingResponse(
  result: PairingPollResult,
): Record<string, unknown> {
  const challenge =
    result.challenge ??
    (result.status === "need_verify_code"
      ? { type: "code" }
      : result.qrCodeUrl
        ? { type: "qr", value: result.qrCodeUrl }
        : undefined);
  return {
    pairing_id: result.pairingId,
    provider: result.provider,
    status: result.status,
    ...(challenge ? { challenge } : {}),
    ...(result.qrCodeUrl ? { qr_code_url: result.qrCodeUrl } : {}),
    ...(result.errorCode ? { error_code: result.errorCode } : {}),
    ...(result.credentials ? { credentials: result.credentials } : {}),
    ...(result.config ? { config: result.config } : {}),
  };
}

/** Starts the network IM channels supervision role on the shared HTTP listener. */
export async function startChannelsService(
  options: ChannelsServiceOptions,
): Promise<ChannelsServiceHandle> {
  const config = options.config ?? readChannelsConfig(process.env);
  const plugins =
    options.plugins ??
    (await channelPlugins(
      options.logger,
      options.fetchImpl ?? fetch,
      options.exchangeChannel,
    ));
  const pluginFor = (id: string) =>
    plugins.find((plugin) => plugin.matches(id));

  const teamHub =
    options.teamHub ??
    (config.teamHubCredential
      ? new HttpChannelsTeamHubClient({
          baseUrl: config.teamHubBaseUrl,
          credential: config.teamHubCredential,
          ...(options.fetchImpl ? { fetchImpl: options.fetchImpl } : {}),
        })
      : undefined);

  const supervisor = teamHub
    ? new ChannelSupervisor({
        teamHub,
        logger: options.logger,
        cleanup: async (binding) =>
          pluginFor(binding.provider)?.cleanup?.(binding) ?? false,
        createAdapter:
          options.createAdapter ??
          ((binding) => pluginFor(binding.provider)?.createAdapter(binding)),
      })
    : undefined;

  const handleRequest = async (request: Request): Promise<Response> => {
    if (
      !config.managementCredential ||
      !hasBearerToken(
        request.headers.get("authorization") ?? undefined,
        config.managementCredential,
      )
    ) {
      return errorResponse(401, "UNAUTHENTICATED", "Unauthorized");
    }
    const url = new URL(request.url);
    const pathname = url.pathname;

    if (pathname === CHANNELS_PREFIX + "/plugins" && request.method === "GET")
      return Response.json(
        plugins.flatMap((p) => (p.manifest ? [p.manifest] : [])),
      );

    if (pathname === RECONCILE_PATH && request.method === "POST") {
      const activeBindings = supervisor ? await supervisor.reconcile() : 0;
      return Response.json({ active_bindings: activeBindings });
    }

    if (pathname === WAKE_PATH && request.method === "POST") {
      const parsed = await readJsonBody(request);
      if (!parsed.ok) return parsed.response;
      const body = parsed.value;
      if (
        !isRecord(body) ||
        typeof body.room_id !== "string" ||
        !body.room_id
      ) {
        return errorResponse(400, "INVALID_REQUEST", "room_id is required");
      }
      supervisor?.wakeRoom(body.room_id);
      return new Response(null, { status: 204 });
    }

    if (pathname === PAIRINGS_PATH && request.method === "POST") {
      const parsed = await readJsonBody(request);
      if (!parsed.ok) return parsed.response;
      const body = parsed.value;
      const provider =
        isRecord(body) && typeof body.provider === "string"
          ? pluginFor(body.provider)
          : undefined;
      if (!provider || !isRecord(body) || typeof body.provider !== "string") {
        return errorResponse(
          400,
          "CHANNEL_PROVIDER_UNSUPPORTED",
          "Unsupported IM channel provider",
        );
      }
      try {
        const started = await provider.start(body.provider, body.target);
        if (!started)
          return errorResponse(
            503,
            "CHANNEL_UNAVAILABLE",
            "Pairing provider is unavailable",
          );
        return Response.json(formatPairingResponse(started), { status: 201 });
      } catch (err) {
        options.logger.log("warn", "channels.pairing_start_failed", {
          provider: body.provider,
          error: String(err),
        });
        return errorResponse(
          503,
          "CHANNEL_PAIRING_UNAVAILABLE",
          "Could not start IM channel pairing",
        );
      }
    }

    const verifyMatch = /^\/v1\/channels\/pairings\/([^/]+)\/verify-code$/.exec(
      pathname,
    );
    if (verifyMatch && request.method === "POST") {
      const pairingId = decodePathSegment(verifyMatch[1]!);
      if (!pairingId) {
        return errorResponse(400, "INVALID_REQUEST", "Invalid pairing_id");
      }
      const parsed = await readJsonBody(request);
      if (!parsed.ok) return parsed.response;
      const body = parsed.value;
      if (
        !isRecord(body) ||
        typeof body.verify_code !== "string" ||
        !body.verify_code.trim()
      ) {
        return errorResponse(400, "INVALID_REQUEST", "verify_code is required");
      }
      for (const provider of plugins) {
        if (!provider.submitVerifyCode) continue;
        try {
          const result = await provider.submitVerifyCode(
            pairingId,
            body.verify_code,
          );
          if (result) return Response.json(formatPairingResponse(result));
        } catch (error) {
          if (error instanceof InvalidPairingInput)
            return errorResponse(
              400,
              "INVALID_REQUEST",
              "Invalid or stale pairing input",
            );
          throw error;
        }
      }
      return errorResponse(
        404,
        "CHANNEL_PAIRING_NOT_FOUND",
        "Pairing session was not found",
      );
    }

    const pollMatch = /^\/v1\/channels\/pairings\/([^/]+)$/.exec(pathname);
    if (pollMatch && request.method === "GET") {
      const pairingId = decodePathSegment(pollMatch[1]!);
      if (!pairingId) {
        return errorResponse(400, "INVALID_REQUEST", "Invalid pairing_id");
      }
      for (const provider of plugins) {
        const result = await provider.poll(pairingId);
        if (result) {
          return Response.json(formatPairingResponse(result));
        }
      }
      return errorResponse(
        404,
        "CHANNEL_PAIRING_NOT_FOUND",
        "Pairing session was not found",
      );
    }

    return errorResponse(404, "NOT_FOUND", "Channel route not found");
  };

  const unmount = options.http.mount({
    prefixes: [CHANNELS_PREFIX, RECONCILE_PATH, WAKE_PATH],
    fetch: handleRequest,
  });

  return {
    started() {
      supervisor?.startBackgroundLoops();
    },
    stopping() {
      void supervisor?.stop();
    },
    async stop() {
      unmount();
      await supervisor?.stop();
    },
  };
}
