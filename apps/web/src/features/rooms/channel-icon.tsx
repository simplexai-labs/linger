import { useQuery } from "@tanstack/react-query";
import { useParams } from "react-router";

import { localComputersQueryOptions } from "@/features/local-computer/local-computer-queries";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import { teamHubData } from "@/features/teamhub/teamhub-api";
import { sanitizeClientSvgDataUrl } from "@/features/local-computer/local-plugin-brand";
import { Message01Icon } from "@hugeicons/core-free-icons";

import { Icon } from "@/components/ui/icon";

export const channelsQueryKey = ["teamhub", "im-channels"] as const;
interface ChannelBrandIconProps {
  channel: string;
  size?: number;
  className?: string;
}

/** Crisp brand badge icon for external IM channels. */
export function ChannelBrandIcon({
  channel,
  size = 16,
  className = "",
}: ChannelBrandIconProps) {
  if (channel === "imessage") {
    return (
      <svg
        aria-hidden="true"
        className={`shrink-0 ${className}`}
        height={size}
        viewBox="0 0 24 24"
        width={size}
      >
        <rect fill="#34C759" height="24" rx="6" width="24" />
        <path
          d="M12 5.4c-3.98 0-7.2 2.66-7.2 5.95 0 1.82.99 3.45 2.55 4.54-.17 1.15-.74 2.13-1.45 2.68-.18.14-.09.43.14.43 1.41 0 2.65-.56 3.55-1.22.75.23 1.56.35 2.41.35 3.98 0 7.2-2.66 7.2-5.95S15.98 5.4 12 5.4z"
          fill="#FFFFFF"
        />
      </svg>
    );
  }

  if (channel.startsWith("plugin."))
    return (
      <PluginChannelIcon channel={channel} size={size} className={className} />
    );
  if (channel)
    return (
      <ServerChannelIcon channel={channel} size={size} className={className} />
    );
  return <GenericChannelIcon size={size} className={className} />;
}

function ServerChannelIcon({
  channel,
  size,
  className,
}: Required<ChannelBrandIconProps>) {
  const { client } = useTeamHubRuntime();
  const { data: icon } = useQuery({
    queryKey: channelsQueryKey,
    queryFn: () => teamHubData(client.api.GET("/v0/channels")),
    staleTime: 60_000,
    retry: false,
    select: (data) =>
      sanitizeClientSvgDataUrl(
        data.plugins?.find((p) => p.id === channel)?.icon_svg,
      ),
  });
  return <ChannelImage icon={icon} size={size} className={className} />;
}

/** The icon that a channel plugin on one of the owner's Computers ships. */
function PluginChannelIcon({
  channel,
  size,
  className,
}: Required<ChannelBrandIconProps>) {
  const { client } = useTeamHubRuntime();
  const { tenantId = "" } = useParams();
  const pluginId = channel.split(".")[1];
  const { data: icon } = useQuery({
    ...localComputersQueryOptions(client, tenantId),
    enabled: Boolean(tenantId),
    staleTime: 60_000,
    select: ({ items }) =>
      sanitizeClientSvgDataUrl(
        items
          .flatMap((computer) => computer.local_plugins ?? [])
          .find((plugin) => plugin.id === pluginId && plugin.icon_svg)
          ?.icon_svg,
      ),
  });
  return <ChannelImage icon={icon} size={size} className={className} />;
}

function ChannelImage({
  icon,
  size,
  className,
}: Omit<Required<ChannelBrandIconProps>, "channel"> & {
  icon: string | undefined;
}) {
  if (icon)
    return (
      <img alt="" className={className} width={size} height={size} src={icon} />
    );
  return <GenericChannelIcon size={size} className={className} />;
}

function GenericChannelIcon({
  size,
  className,
}: Omit<Required<ChannelBrandIconProps>, "channel">) {
  return (
    <span
      aria-hidden="true"
      className={`inline-flex shrink-0 items-center justify-center rounded-md bg-muted text-foreground ${className}`}
      style={{ height: size, width: size }}
    >
      <Icon icon={Message01Icon} size={Math.round(size * 0.65)} />
    </span>
  );
}
