import type { InternalIMChannelBinding } from "./teamhub-client.js";
import type { JsonLogger } from "@linger/service-kit/node";
import type { ChannelManifest, PairingPollResult } from "./adapter.js";
import { LocalChannelPairings, type ChannelExchange } from "./local-channel.js";
import { serverPlugins } from "./server-plugins.js";
import type { AdapterFactory } from "./supervisor.js";

export interface ChannelPlugin {
  readonly manifest?: ChannelManifest;
  matches(provider: string): boolean;
  start(
    provider: string,
    target: unknown,
  ): Promise<PairingPollResult | undefined>;
  poll(id: string): Promise<PairingPollResult | undefined>;
  submitVerifyCode?(
    id: string,
    code: string,
  ): Promise<PairingPollResult | undefined>;
  cleanup?(binding: InternalIMChannelBinding): Promise<boolean>;
  createAdapter: AdapterFactory;
}

export async function channelPlugins(
  logger: JsonLogger,
  fetchImpl: typeof fetch,
  exchange?: ChannelExchange,
): Promise<ChannelPlugin[]> {
  const installed = await Promise.all(
    serverPlugins.map(async (plugin) =>
      (await plugin.load())(logger, fetchImpl),
    ),
  );
  return [
    ...installed,
    ...(exchange ? [new LocalChannelPairings(exchange, logger)] : []),
  ];
}
