import {
  connectorLabels,
  connectorState,
} from "@/features/plugins/plugin-status";
import type {
  TeamHubLocalComputer,
  TeamHubLocalComputerPlugin,
} from "@/features/teamhub/teamhub-types";
import type { Translate } from "@/i18n/language";

import { connectorMessages as m } from "./connectors.messages";

export interface PluginConnectorRow {
  readonly computer: TeamHubLocalComputer;
  readonly plugin: TeamHubLocalComputerPlugin;
  readonly id: string;
  readonly name: string;
  // Undefined when only the plugin's CLI knows whether it is signed in.
  readonly connected: boolean | undefined;
  readonly statusText: string;
}

export function pluginConnectorRows(
  computer: TeamHubLocalComputer,
  t: Translate,
): PluginConnectorRow[] {
  const online = computer.status === "online";
  const statusText = (label: string) =>
    [label, computer.display_name].join(" · ");
  return (computer.local_plugins ?? [])
    .filter((plugin) => plugin.enabled)
    .flatMap((plugin): PluginConnectorRow[] => {
      // Sign-in addresses mark a CLI Skill that uses an outside account.
      if (!plugin.connectors?.length && plugin.authorization_origins?.length)
        return [
          {
            computer,
            plugin,
            id: plugin.id,
            name: plugin.name,
            connected: online ? undefined : false,
            statusText: statusText(
              t(online ? m.signsInFromChat : connectorLabels.offline),
            ),
          },
        ];
      return (plugin.connectors ?? []).map((connector) => {
        const state = connectorState(online, plugin, connector);
        return {
          computer,
          plugin,
          id: connector.id,
          name: connector.name,
          connected: state === "connected" || state === "retained",
          statusText: statusText(t(connectorLabels[state])),
        };
      });
    });
}
