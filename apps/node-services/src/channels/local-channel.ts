import { randomUUID } from "node:crypto";
import { setTimeout as delay } from "node:timers/promises";
import { isRecord } from "@linger/service-kit";
import type {
  PluginChannelRequest,
  PluginChannelResult,
} from "@linger/wire-contracts/runner-gateway/types";
import {
  channelCapabilities,
  type ChannelManifest,
  type ChannelAdapter,
  type SendOutcome,
  type PairingPollResult,
  type OutboundChannelMedia,
} from "./adapter.js";
import type { InternalIMChannelBinding } from "./teamhub-client.js";

interface Target {
  tenantId: string;
  ownerActorId: string;
  computerId: string;
  pluginId: string;
  fingerprint: string;
  signal?: AbortSignal;
}
export type ChannelExchange = (
  target: Target,
  request: PluginChannelRequest,
) => Promise<
  PluginChannelResult &
    Partial<Pick<ChannelManifest, "capabilities" | "max_text_chars">> & {
      label?: string | undefined;
    }
>;

function address(provider: string) {
  const match =
    /^plugin\.([a-z0-9][a-z0-9_-]{0,31})\.([a-z0-9][a-z0-9_-]{0,31})$/u.exec(
      provider,
    );
  return match ? { pluginId: match[1]!, channelId: match[2]! } : undefined;
}

interface Pairing {
  provider: string;
  target: Target;
  channelId: string;
  expires: number;
  codeRequested?: boolean;
  pending?: Promise<PairingPollResult>;
}

// Pairing state never includes a provider token. The QR payload only travels in a live owner response.
export class LocalChannelPairings {
  readonly #sessions = new Map<string, Pairing>();
  readonly #exchange: ChannelExchange;
  constructor(exchange: ChannelExchange) {
    this.#exchange = exchange;
  }
  matches(provider: string) {
    return !!address(provider);
  }
  createAdapter(binding: InternalIMChannelBinding) {
    return localChannelAdapter(binding, this.#exchange);
  }
  async start(provider: string, input: unknown) {
    const addr = address(provider);
    if (
      !addr ||
      !isRecord(input) ||
      typeof input.computer_id !== "string" ||
      typeof input.owner_actor_id !== "string" ||
      typeof input.tenant_id !== "string" ||
      typeof input.fingerprint !== "string" ||
      !/^[0-9a-f]{64}$/u.test(input.fingerprint)
    )
      return;
    const target = {
      tenantId: input.tenant_id,
      ownerActorId: input.owner_actor_id,
      computerId: input.computer_id,
      fingerprint: input.fingerprint,
      pluginId: addr.pluginId,
    };
    for (const [id, job] of this.#sessions)
      if (
        job.expires < Date.now() ||
        (job.target.computerId === target.computerId &&
          job.provider === provider)
      )
        this.#sessions.delete(id);
    if (this.#sessions.size >= 256) return;
    const session = "local-" + randomUUID();
    this.#sessions.set(session, {
      target,
      channelId: addr.channelId,
      provider,
      expires: Date.now() + 300000,
    });
    return this.poll(session);
  }
  async submitVerifyCode(pairingId: string, code: string) {
    const job = this.#sessions.get(pairingId);
    if (!job?.codeRequested || job.pending || !code.trim() || code.length > 32)
      return;
    return this.poll(pairingId, code);
  }
  async poll(pairingId: string, code?: string) {
    const job = this.#sessions.get(pairingId);
    if (!job) return;
    if (job.expires <= Date.now()) {
      this.#sessions.delete(pairingId);
      return { pairingId, provider: job.provider, status: "expired" } as const;
    }
    job.pending ??= this.#step(pairingId, job, code).finally(() => {
      delete job.pending;
    });
    return job.pending;
  }
  async #step(
    pairingId: string,
    job: Pairing,
    code?: string,
  ): Promise<PairingPollResult> {
    const { target, channelId, provider } = job;
    try {
      const result = await this.#exchange(target, {
        method: "pair",
        ...(code ? { verify_code: code } : {}),
        session: pairingId,
        channel_id: channelId,
      });
      if (this.#sessions.has(pairingId) && Date.now() < job.expires) {
        if (result.state === "waiting") {
          const challenge =
            result.challenge ??
            (result.qr ? { type: "qr" as const, value: result.qr } : undefined);
          job.codeRequested = challenge?.type === "code";
          if (job.codeRequested)
            return {
              provider,
              pairingId,
              status: "need_verify_code",
              challenge: { type: "code" },
            };
          if (challenge?.type === "url") {
            const url = new URL(challenge.value ?? "");
            if (url.protocol !== "https:" || url.username || url.password)
              throw new Error("Invalid authorization link");
            return {
              provider,
              pairingId,
              status: "waiting_browser",
              challenge: { type: "url", value: url.href },
            };
          }
          return {
            provider,
            pairingId,
            status: "waiting_scan",
            ...(challenge?.value
              ? { challenge, qrCodeUrl: challenge.value }
              : {}),
          };
        }
        if (result.state === "paired" && result.peer?.trim()) {
          this.#sessions.delete(pairingId);
          return {
            provider,
            pairingId,
            status: "confirmed",
            credentials: { session: pairingId },
            config: {
              computer_id: target.computerId,
              capabilities: result.capabilities ?? ["text"],
              max_text_chars: result.max_text_chars ?? 3000,
              fingerprint: target.fingerprint,
              remote_user_id: result.peer,
              ...(result.label ? { display_label: result.label } : {}),
              ...(result.cursor ? { initial_cursor: result.cursor } : {}),
            },
          };
        }
      }
    } catch {
      /* Gateway refusals and transport failures reveal no pairing material. */
    }
    this.#sessions.delete(pairingId);
    return {
      provider,
      pairingId,
      status: "failed",
      errorCode: "CHANNEL_PAIRING_FAILED",
    };
  }
}

export function localChannelAdapter(
  binding: InternalIMChannelBinding,
  exchange: ChannelExchange,
): ChannelAdapter | undefined {
  const { provider, config, credentials, adapter_state: state } = binding;
  const addr = address(provider);
  const { session } = credentials;
  const { computer_id: computerId, fingerprint, remote_user_id: peer } = config;
  if (
    !addr ||
    typeof session !== "string" ||
    typeof computerId !== "string" ||
    typeof fingerprint !== "string" ||
    typeof peer !== "string" ||
    !peer
  )
    return;
  const target = {
    tenantId: binding.tenant_id,
    ownerActorId: binding.human_actor_id,
    computerId,
    pluginId: addr.pluginId,
    fingerprint,
  };
  const request = { session, channel_id: addr.channelId, peer };
  let connected = false;
  let signal: AbortSignal | undefined;
  let cursor =
    typeof state.cursor === "string"
      ? state.cursor
      : typeof config.initial_cursor === "string"
        ? config.initial_cursor
        : "";
  async function send(
    content: Pick<
      PluginChannelRequest,
      "method" | "text" | "data_base64" | "filename" | "media_type"
    >,
    id: string,
  ): Promise<SendOutcome> {
    if (!connected || signal?.aborted)
      return { ok: false, retryable: false, errorCode: "CHANNEL_OFFLINE" };
    try {
      const result = await exchange(
        { ...target, signal },
        { ...request, ...content, delivery_id: id },
      );
      if (result.state === "sent") return { ok: true };
      if (result.state === "rejected")
        return {
          ok: false,
          retryable: false,
          errorCode: "CHANNEL_SEND_REJECTED",
          runtimeStatus: "error",
        };
    } catch {
      /* Never replay an external action after an ambiguous acknowledgement. */
    }
    return {
      ok: false,
      retryable: false,
      errorCode: "CHANNEL_SEND_UNKNOWN",
      runtimeStatus: "error",
    };
  }
  const capabilities = channelCapabilities({
    max_text_chars:
      typeof config.max_text_chars === "number" ? config.max_text_chars : 3000,
    capabilities: Array.isArray(config.capabilities)
      ? config.capabilities
      : ["text"],
  });
  return {
    provider,
    capabilities,
    async start(ctx) {
      signal = ctx.signal;
      try {
        while (!ctx.signal.aborted) {
          const result = await exchange(
            { ...target, signal: ctx.signal },
            { ...request, method: "receive", cursor },
          );
          if (ctx.signal.aborted) return;
          if (result.state !== "message" && result.state !== "idle") break;
          if (!connected) {
            connected = true;
            await ctx.onStatus({ runtimeStatus: "connected", errorCode: null });
          }
          const next = result.cursor ?? cursor;
          // Check before card handling as well as TeamHub ingestion. A stranger cannot approve an action.
          if (
            result.state === "message" &&
            result.peer === peer &&
            result.text?.trim() &&
            result.external_id
          ) {
            if (
              !(await ctx.onInbound({
                senderExternalId: peer,
                externalId: result.external_id,
                text: result.text,
                receivedAtMs: Date.now(),
                adapterStatePatch: { cursor: next },
              }))
            )
              throw new Error("Inbound not committed");
          } else {
            if (
              next !== cursor &&
              !(await ctx.onStatus({
                runtimeStatus: "connected",
                adapterStatePatch: { cursor: next },
              }))
            )
              break;
            await delay(350, undefined, { signal: ctx.signal });
          }
          cursor = next;
        }
      } catch {
        /* The supervisor recreates failed sessions on reconciliation. */
      } finally {
        connected = false;
        if (ctx.signal.aborted)
          await exchange(target, { ...request, method: "stop" }).catch(
            () => undefined,
          );
        else
          await ctx.onStatus({
            runtimeStatus: "error",
            errorCode: "CHANNEL_UNAVAILABLE",
          });
      }
    },
    canSend() {
      return connected && !signal?.aborted
        ? { ok: true }
        : {
            ok: false,
            errorCode: "CHANNEL_OFFLINE",
            runtimeStatus: "disconnected",
          };
    },
    sendText(msg) {
      return send(
        { method: "send", text: msg.text },
        msg.teamHubMessageId ?? String(msg.roomSeq),
      );
    },
    ...(capabilities.supportsTyping
      ? {
          async setTyping(active: boolean) {
            if (connected && signal && !signal.aborted)
              await exchange(
                { ...target, signal },
                { ...request, method: "typing", active },
              );
          },
        }
      : {}),
    ...(capabilities.media?.length
      ? {
          async sendMedia(media: OutboundChannelMedia): Promise<SendOutcome> {
            if (media.bytes.byteLength > 524288)
              return {
                ok: false,
                retryable: false,
                errorCode: "CHANNEL_MEDIA_TOO_LARGE",
              };
            return send(
              {
                method: "send_media",
                filename: media.filename,
                media_type: media.mediaType ?? "application/octet-stream",
                data_base64: Buffer.from(media.bytes).toString("base64"),
              },
              media.teamHubMessageId ?? String(media.roomSeq),
            );
          },
        }
      : {}),
  };
}
