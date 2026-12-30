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

/** The publisher's icon, or one for the plugin's primary capability. */
export function PluginIcon({
  capabilities,
  iconSvg,
  large = false,
}: {
  capabilities: readonly TeamHubPluginCapability[];
  iconSvg?: string;
  large?: boolean;
}) {
  const first = capabilities[0];
  const hasBrand =
    Boolean(sanitizeClientSvgDataUrl(iconSvg)) || first === "runtime";
  return (
    <span
      className={cn(
        "flex shrink-0 items-center justify-center text-foreground",
        large
          ? "size-15 rounded-2xl bg-muted/55"
          : hasBrand
            ? "size-10"
            : "size-10 rounded-xl bg-muted/55",
      )}
    >
      {hasBrand ? (
        <PluginLogo iconSvg={iconSvg} size={large ? 40 : 28} />
      ) : (
        <Icon
          icon={
            first === "channel"
              ? Message01Icon
              : first === "connector"
                ? PlugSocketIcon
                : SparklesIcon
          }
          size={large ? 24 : 20}
        />
      )}
    </span>
  );
}
