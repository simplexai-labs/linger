import {
  Message01Icon,
  PlugSocketIcon,
  SparklesIcon,
} from "@hugeicons/core-free-icons";

import { Icon } from "@/components/ui/icon";
import {
  PluginLogo,
  sanitizeClientSvgDataUrl,
} from "@/features/local-computer/local-plugin-brand";
import type { TeamHubPluginCapability } from "@/features/teamhub/teamhub-types";
import { cn } from "@/lib/cn";

/** The publisher's icon, or one for what the plugin provides. */
export function PluginIcon({
  capabilities,
  iconSvg,
  large = false,
}: {
  capabilities: readonly TeamHubPluginCapability[];
  iconSvg?: string;
  large?: boolean;
}) {
  return (
    <span
      className={cn(
        "flex shrink-0 items-center justify-center border border-border",
        large ? "size-15 rounded-2xl" : "size-9 rounded-[10px]",
      )}
    >
      {sanitizeClientSvgDataUrl(iconSvg) || capabilities.includes("runtime") ? (
        <PluginLogo iconSvg={iconSvg} size={large ? 42 : 25} />
      ) : (
        <Icon
          icon={
            capabilities.includes("channel")
              ? Message01Icon
              : capabilities.includes("connector")
                ? PlugSocketIcon
                : SparklesIcon
          }
          size={large ? 34 : 20}
        />
      )}
    </span>
  );
}
