import {
  connectorLabels,
  connectorState,
} from "@/features/plugins/plugin-status";
import type { TeamHubLocalComputer } from "@/features/teamhub/teamhub-types";
import type { Translate } from "@/i18n/language";

export function pluginConnectorRows(
  computer: TeamHubLocalComputer,
  t: Translate,
) {
  return (computer.local_plugins ?? [])
    .filter((plugin) => plugin.enabled)
    .flatMap((plugin) =>
      (plugin.connectors ?? []).map((connector) => {
        const state = connectorState(
          computer.status === "online",
          plugin,
          connector,
        );
        const connected = state === "connected" || state === "retained";
        const statusText = [
          t(connectorLabels[state]),
          computer.display_name,
        ].join(" · ");
        return { computer, plugin, connector, connected, statusText };
      }),
    );
}
