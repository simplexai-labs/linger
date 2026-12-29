import { authorizationLink } from "@linger/service-kit";
import { randomUUID } from "node:crypto";
import { setTimeout as delay } from "node:timers/promises";
import { isRecord } from "@linger/service-kit";
import type { JsonLogger } from "@linger/service-kit/node";
import type {
  PluginChannelRequest,
  PluginPairingComponent,
  PluginChannelResult,
} from "@linger/wire-contracts/runner-gateway/types";
import {
  InvalidPairingInput,
  channelCapabilities,
  type AdapterRunContext,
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
  media?: Uint8Array,
) => Promise<
  PluginChannelResult &
    Partial<Pick<ChannelManifest, "capabilities" | "max_text_chars">> & {
      label?: string | undefined;
    }
>;

// A coded refusal comes from the Computer, so its text can quote the plugin.
// Log only its code.
export function failureReason(error: unknown): string {
  return error instanceof Error && "code" in error
    ? String(error.code)
    : String(error);
}

// Messages, sessions and pairing values stay out of the log.
function logFailure(
  logger: JsonLogger,
  request: {
    readonly provider: string;
    readonly computer_id: string;
    readonly binding_id?: string;
    readonly method: PluginChannelRequest["method"];
  },
  error: unknown,
): void {
  logger.log("warn", "channels.plugin_request_failed", {
    ...request,
    error: failureReason(error),
  });
}

function address(provider: string) {
  const match =
    /^plugin\.([a-z0-9][a-z0-9_-]{0,31})\.([a-z0-9][a-z0-9_-]{0,31})$/u.exec(
      provider,
    );
  return match ? { pluginId: match[1]!, channelId: match[2]! } : undefined;
}

// A view may mix prompts with one response. A second action would make a submission ambiguous.
function pairingAction(parts?: PluginPairingComponent[]) {
  if (!parts?.length || parts.length > 8)
    throw new Error("Invalid pairing view");
  let action: PluginPairingComponent | undefined;
  for (const part of parts) {
    switch (part.type) {
      case "qr":
        if (!part.value?.trim() || Buffer.byteLength(part.value) > 2048)
          throw new Error("Invalid QR payload");
        continue;
      case "link":
        checkedLink(part.value);
        continue;
      case "notice":
        if (!part.label?.trim() && !part.value?.trim())
          throw new Error("Missing notice");
        continue;
      case "confirm":
      case "select": {
        const options = part.options ?? [];
        if (
          !options.length ||
          options.length > 32 ||
          (part.type === "confirm" && options.length !== 2) ||
          options.some(
            (o) =>
              !o.label.trim() ||
              !o.value ||
              o.value !== o.value.trim() ||
              Buffer.byteLength(o.value) > 128,
          ) ||
          new Set(options.map((o) => o.value)).size !== options.length
        )
          throw new Error("Invalid pairing options");
        break;
      }
      case "input":
        if (part.options || part.value) throw new Error("Invalid input prompt");
        break;
      default:
        throw new Error("Unknown pairing component");
    }
    if (action) throw new Error("Multiple pairing actions");
    action = part;
  }
  return action;
}

function checkedLink(value?: string) {
  const url = authorizationLink(value);
  if (!url) throw new Error("Invalid authorization link");
  return url.href;
}

interface Pairing {
  reserved: boolean;
  provider: string;
  target: Target;
  channelId: string;
  language?: string;
  expires: number;
  action?: PluginPairingComponent | undefined;
  pending?: Promise<PairingPollResult>;
  prompt?: PairingPollResult;
  last?: PairingPollResult;
}

// Pairing state never includes a provider token. The QR payload only travels in a live owner response.
export class LocalChannelPairings {
  readonly #sessions = new Map<string, Pairing>();
  readonly #exchange: ChannelExchange;
  readonly #logger: JsonLogger;
  constructor(exchange: ChannelExchange, logger: JsonLogger) {
    this.#exchange = exchange;
    this.#logger = logger;
  }
  matches(provider: string) {
    return !!address(provider);
  }
  createAdapter(binding: InternalIMChannelBinding) {
    return localChannelAdapter(binding, this.#exchange, this.#logger);
  }
  async cleanup(binding: InternalIMChannelBinding) {
    const addr = address(binding.provider);
    const { session } = binding.credentials;
    const { computer_id: computerId, fingerprint } = binding.config;
    if (
      !addr ||
      typeof session !== "string" ||
      typeof computerId !== "string" ||
      typeof fingerprint !== "string"
    )
      return false;
    const job = this.#sessions.get(session);
    if (job) {
      this.#sessions.delete(session);
      await job.pending;
    }
    const result = await this.#exchange(
      {
        tenantId: binding.tenant_id,
        ownerActorId: binding.human_actor_id,
        computerId,
        pluginId: addr.pluginId,
        fingerprint,
      },
      { method: "disconnect", session, channel_id: addr.channelId },
    );
    return result.state === "stopped";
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
      (input.session !== undefined &&
        (typeof input.session !== "string" ||
          !/^local-imc_[0-9a-f]{32}$/u.test(input.session))) ||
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
    // TeamHub owns the binding slot. Its requests can arrive out of order.
    // Only older callers without a reservation need local supersession.
    const session = input.session ?? "local-" + randomUUID();
    if (this.#sessions.has(session)) return;
    for (const [id, job] of this.#sessions)
      if (
        job.expires < Date.now() ||
        (input.session === undefined &&
          !job.reserved &&
          job.target.tenantId === target.tenantId &&
          job.target.ownerActorId === target.ownerActorId &&
          job.provider === provider)
      )
        this.#sessions.delete(id);
    if (this.#sessions.size >= 256) return;
    this.#sessions.set(session, {
      reserved: input.session !== undefined,
      target,
      channelId: addr.channelId,
      ...(typeof input.language === "string"
        ? { language: input.language }
        : {}),
      provider,
      expires: Date.now() + 600000,
    });
    return this.poll(session);
  }
  async submitVerifyCode(pairingId: string, code: string) {
    const job = this.#sessions.get(pairingId);
    if (!job) return;
    if (job.expires <= Date.now()) return this.#poll(pairingId, job);
    if (
      !job.action ||
      job.pending ||
      !code.trim() ||
      Buffer.byteLength(code) > 512 ||
      (job.action.type !== "input" &&
        !job.action.options?.some((o) => o.value === code))
    )
      throw new InvalidPairingInput();
    return this.#poll(pairingId, job, code);
  }
  async poll(pairingId: string) {
    const job = this.#sessions.get(pairingId);
    if (job) return this.#poll(pairingId, job);
    return undefined;
  }
  async #poll(pairingId: string, job: Pairing, code?: string) {
    if (job.expires <= Date.now()) {
      this.#sessions.delete(pairingId);
      return { pairingId, provider: job.provider, status: "expired" } as const;
    }
    // A passive poll may read an action but must never consume or advance it.
    if (!code && job.prompt) return job.prompt;
    job.pending ??= this.#step(pairingId, job, code)
      .then((result) => {
        if (job.action && result.status !== "confirmed") job.prompt = result;
        else delete job.prompt;
        job.last = result;
        return result;
      })
      .finally(() => {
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
    let answered = false;
    try {
      const result = await this.#exchange(target, {
        method: "pair",
        ...(code ? { verify_code: code } : {}),
        ...(job.language ? { language: job.language } : {}),
        session: pairingId,
        channel_id: channelId,
      });
      answered = true;
      if (this.#sessions.has(pairingId) && Date.now() < job.expires) {
        if (result.state === "waiting") {
          const challenge =
            result.challenge ??
            (result.qr ? { type: "qr" as const, value: result.qr } : undefined);
          job.action = undefined;
          if (challenge?.type === "view") {
            job.action = pairingAction(challenge.components);
            return {
              provider,
              pairingId,
              status: job.action ? "waiting_action" : "waiting",
              challenge,
            };
          }
          if (challenge?.type === "code") {
            job.action = { type: "input" };
            return {
              provider,
              pairingId,
              status: "need_verify_code",
              challenge,
            };
          }
          if (challenge?.type === "url") {
            return {
              provider,
              pairingId,
              status: "waiting_browser",
              challenge: { type: "url", value: checkedLink(challenge.value) },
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
              ...(result.account ? { bot_id: result.account } : {}),
              ...(result.label ? { display_label: result.label } : {}),
              ...(result.cursor ? { initial_cursor: result.cursor } : {}),
            },
          };
        }
      }
    } catch (error) {
      // A dropped connection must not end a pairing that only waits. Never
      // repeat a submitted answer: the plugin may already have used it.
      if (
        !answered &&
        !code &&
        job.last &&
        !(isRecord(error) && error.retryable === false) &&
        this.#sessions.has(pairingId) &&
        Date.now() < job.expires
      )
        return job.last;
      logFailure(
        this.#logger,
        { provider, computer_id: target.computerId, method: "pair" },
        error,
      );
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
  logger: JsonLogger,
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
  const logged = { provider, computer_id: computerId, binding_id: binding.id };
  let connected = false;
  let failedSend = false;
  let onStatus: AdapterRunContext["onStatus"] | undefined;
  function deliveryId(msg: {
    roomSeq: number;
    teamHubMessageId?: string;
    deliveryPart?: string;
  }) {
    return [
      msg.teamHubMessageId ?? msg.roomSeq,
      msg.deliveryPart ?? randomUUID(),
    ].join(":");
  }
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
      "method" | "text" | "filename" | "media_type"
    >,
    id: string,
    media?: Uint8Array,
  ): Promise<SendOutcome> {
    if (!connected || signal?.aborted)
      return { ok: false, retryable: false, errorCode: "CHANNEL_OFFLINE" };
    try {
      const result = await exchange(
        { ...target, signal },
        { ...request, ...content, delivery_id: id },
        media,
      );
      if (result.state === "sent") {
        if (failedSend && onStatus) {
          // Persistence failure cannot turn a delivered message into a retry.
          try {
            failedSend =
              (await onStatus({
                runtimeStatus: "connected",
                errorCode: null,
              })) === false;
          } catch {
            failedSend = true;
          }
        }
        return { ok: true };
      }
      failedSend = true;
      if (result.state === "rejected")
        return {
          ok: false,
          retryable: false,
          errorCode: "CHANNEL_SEND_REJECTED",
          runtimeStatus: "error",
        };
    } catch (error) {
      // Refused before it left Linger, so the channel itself is fine.
      if (failureReason(error) === "CHANNEL_MEDIA_TOO_LARGE")
        return {
          ok: false,
          retryable: false,
          errorCode: "CHANNEL_MEDIA_TOO_LARGE",
        };
      failedSend = true;
      // Never replay an external action after an ambiguous acknowledgement.
      logFailure(logger, { ...logged, method: content.method }, error);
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
      onStatus = ctx.onStatus;
      try {
        while (!ctx.signal.aborted) {
          const result = await exchange(
            { ...target, signal: ctx.signal },
            { ...request, method: "receive", cursor },
          );
          if (ctx.signal.aborted) return;
          if (result.state !== "message" && result.state !== "idle") break;
          if (!connected) {
            if (
              (await ctx.onStatus({
                runtimeStatus: "connected",
                errorCode: null,
              })) === false
            )
              break;
            connected = true;
          }
          const next = result.cursor ?? cursor;
          // Check before card handling as well as TeamHub ingestion. A stranger cannot approve an action.
          if (
            result.state === "message" &&
            result.peer === peer &&
            (result.text?.trim() || result.data_base64) &&
            result.external_id
          ) {
            if (
              !(await ctx.onInbound({
                senderExternalId: peer,
                externalId: result.external_id,
                text: result.text ?? "",
                ...(result.data_base64
                  ? {
                      attachments: [
                        {
                          filename: result.filename?.trim() || "attachment",
                          ...(result.media_type
                            ? { mediaType: result.media_type }
                            : {}),
                          bytes: Buffer.from(result.data_base64, "base64"),
                          transcribe:
                            result.media_type?.startsWith("audio/") ?? false,
                        },
                      ],
                    }
                  : {}),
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
      } catch (error) {
        // The supervisor recreates failed sessions on every reconciliation.
        // Log the first failure, not each retry while the Computer is away.
        if (
          !ctx.signal.aborted &&
          (connected || binding.runtime_status !== "error")
        )
          logFailure(logger, { ...logged, method: "receive" }, error);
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
      return send({ method: "send", text: msg.text }, deliveryId(msg));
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
            // Wire limits count Unicode code points. Preserve the file extension.
            const name = Array.from(media.filename);
            return send(
              {
                method: "send_media",
                filename:
                  name.length <= 255
                    ? media.filename
                    : [...name.slice(0, 222), "…", ...name.slice(-32)].join(""),
                media_type:
                  media.mediaType && media.mediaType.length <= 128
                    ? media.mediaType
                    : "application/octet-stream",
              },
              deliveryId(media),
              media.bytes,
            );
          },
        }
      : {}),
  };
}
