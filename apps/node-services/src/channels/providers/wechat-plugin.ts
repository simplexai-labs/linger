import type { JsonLogger } from "@linger/service-kit/node";
import type { ChannelPlugin } from "../plugins.js";
import { manifest } from "./wechat-manifest.js";
import {
  WeChatPairingManager,
  WeChatClawBotAdapter,
  assertSafeWeChatUrl,
} from "./wechat-ilink.js";

export function createWeChatPlugin(
  logger: JsonLogger,
  fetchImpl: typeof fetch,
): ChannelPlugin {
  const pairing = new WeChatPairingManager({ logger, fetchImpl });
  return {
    manifest,
    matches: (id) => id === manifest.id,
    start: () => pairing.startPairing(),
    poll: (id) => pairing.pollPairing(id),
    submitVerifyCode: (id, code) => pairing.submitVerifyCode(id, code),
    createAdapter(binding) {
      const botToken =
        typeof binding.credentials.bot_token === "string"
          ? binding.credentials.bot_token.trim()
          : "";
      if (!botToken) return undefined;
      const rawBaseUrl =
        typeof binding.credentials.base_url === "string"
          ? binding.credentials.base_url.trim()
          : undefined;
      let baseUrl: string | undefined;
      if (rawBaseUrl) {
        try {
          baseUrl = assertSafeWeChatUrl(rawBaseUrl);
        } catch (err) {
          logger.log("warn", "channels.wechat_untrusted_stored_base_url", {
            binding_id: binding.id,
            error: String(err),
          });
          return undefined;
        }
      }
      const remoteUserId =
        typeof binding.config.remote_user_id === "string"
          ? binding.config.remote_user_id.trim()
          : undefined;
      const cooldownMs = binding.cooldown_until
        ? Date.parse(binding.cooldown_until)
        : 0;
      return new WeChatClawBotAdapter({
        bindingId: binding.id,
        botToken,
        ...(baseUrl ? { baseUrl } : {}),
        ...(remoteUserId ? { remoteUserId } : {}),
        initialState: binding.adapter_state,
        ...(Number.isFinite(cooldownMs) && cooldownMs > Date.now()
          ? { initialCooldownUntilMs: cooldownMs }
          : {}),
        logger,
        fetchImpl,
      });
    },
  };
}
