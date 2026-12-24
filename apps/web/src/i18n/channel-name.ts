import type { Translate } from "./language";
import { channelNames } from "./locales/channel-names.messages";

export function channelName(t: Translate, provider: string, fallback: string) {
  return Object.hasOwn(channelNames, provider)
    ? t(channelNames[provider as keyof typeof channelNames])
    : fallback;
}
