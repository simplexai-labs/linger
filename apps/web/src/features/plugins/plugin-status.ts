import { computersMessages } from "@/features/local-computer/computers.messages";
import type {
  TeamHubLocalComputerPlugin,
  TeamHubPluginConnector,
} from "@/features/teamhub/teamhub-types";

import { pluginsMessages as m } from "./plugins.messages";

// A login and a successful probe are separate facts.
export function connectorState(
  online: boolean,
  plugin: Pick<
    TeamHubLocalComputerPlugin,
    "enabled" | "status" | "allowed_env"
  >,
  connector: TeamHubPluginConnector,
) {
  if (!plugin.enabled && plugin.status === "error") return "unavailable";
  if (
    !plugin.enabled ||
    plugin.status === "disabled" ||
    connector.status === "disabled"
  )
    return "disabled";
  if (!online) return "offline";
  const { authorization, status, tool_count } = connector;
  if (connector.authorization_attempt === "pending") return "pending";
  if (
    connector.authorization_attempt === "failed" &&
    authorization &&
    authorization !== "expired"
  ) {
    if (authorization === "ready" && status === "ready" && tool_count)
      return "retained";
    return "failed";
  }
  if (authorization && authorization !== "ready") return authorization;
  if (status === "not_installed") return "missing";
  if (status === "authentication_required")
    return plugin.allowed_env.some((field) => field.secret && field.required)
      ? "setup"
      : "signIn";
  if (!tool_count) return "unavailable";
  if (status === "discovered") return "discovered";
  if (status !== "ready") return "unavailable";
  if (authorization === "ready") return "connected";
  return connector.transport === "http" ? "discovered" : "available";
}

export type ConnectorState = ReturnType<typeof connectorState>;

export const connectorLabels = {
  disabled: m.statusDisabled,
  offline: computersMessages.offline,
  failed: m.authorizationFailed,
  pending: m.waiting,
  required: m.statusSignInRequired,
  missing: m.statusNotInstalled,
  signIn: m.statusSignInRequired,
  setup: m.statusApiKeyRequired,
  expired: m.statusExpired,
  partial: m.partialAccess,
  unverified: m.unverifiedAccess,
  retained: m.signInRetained,
  unavailable: m.connectionUnavailable,
  discovered: m.statusDiscovered,
  connected: m.statusConnected,
  available: m.statusAvailable,
} satisfies Record<ConnectorState, unknown>;

export function canDisconnect(connector: TeamHubPluginConnector) {
  return connector.transport === "http" && connector.has_saved_grant === true;
}

export function connectorDetailAction(
  state: ConnectorState,
  connector: TeamHubPluginConnector,
) {
  // Rechecking a denied tool can also be pending for a static credential.
  if (
    state === "connected" ||
    (state === "unverified" && canDisconnect(connector))
  )
    return m.signInAgain;
  return connectorAction(state, connector.transport);
}

export function connectorAction(
  state: ConnectorState,
  transport: TeamHubPluginConnector["transport"],
) {
  switch (state) {
    case "required":
      return transport === "http" ? m.connect : m.authorize;
    case "expired":
      return m.reconnect;
    case "partial":
      return m.grantAccess;
    case "retained":
    case "failed":
      return m.retryAuthorization;
  }
}
