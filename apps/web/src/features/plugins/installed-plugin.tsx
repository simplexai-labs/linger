import { PlugSocketIcon, SparklesIcon } from "@hugeicons/core-free-icons";
import { useState } from "react";
import { Link, useSearchParams } from "react-router";

import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { computersMessages } from "@/features/local-computer/computers.messages";
import {
  canPairChannel,
  hasAcpRuntimeCapability,
  needsRuntimeSetup,
  resolvePluginCapabilities,
  usableWithoutInstall,
} from "@/features/local-computer/local-plugin";
import { SettingRow, SettingsSection } from "@/features/settings/settings-ui";
import type { TeamHubLocalComputerPlugin } from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import type { Translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { PluginIcon } from "./plugin-icon";
import {
  canDisconnect,
  connectorAction,
  connectorDetailAction,
  connectorLabels,
  connectorState,
} from "./plugin-status";
import { pluginsMessages } from "./plugins.messages";

interface PluginProps {
  online: boolean;
  disabled: boolean;
  plugin: TeamHubLocalComputerPlugin;
  onConfigure: () => void;
  onRetryCredentials: (plugin: TeamHubLocalComputerPlugin) => void;
  onAuthorize: (id: string) => void;
}

function pluginCategory(plugin: TeamHubLocalComputerPlugin, t: Translate) {
  return resolvePluginCapabilities(plugin)
    .map((id) => t(pluginsMessages[id]))
    .join(" · ");
}

// Connector diagnostics belong to their own rows. A mixed package can also
// have a runtime or local dependency that needs attention independently.
function pluginIssue(plugin: TeamHubLocalComputerPlugin) {
  if (plugin.error_code === "PLUGIN_CREDENTIALS_LOCKED")
    return pluginsMessages.credentialsLocked;
  if (!plugin.enabled)
    return plugin.status === "error"
      ? pluginsMessages.statusNeedsAttention
      : null;
  if (plugin.connectors?.length && !hasAcpRuntimeCapability(plugin)) {
    const connectorError = plugin.connectors.some((c) => c.status === "error");
    if (plugin.status !== "error" || connectorError) return null;
  }
  if (plugin.status === "authentication_required")
    // An account replaces the key, so ask for a key only where it is in use.
    return plugin.allowed_env.some(
      (field) =>
        field.required &&
        field.secret &&
        (!plugin.sign_in || plugin.configured_env_keys.includes(field.key)),
    )
      ? pluginsMessages.statusApiKeyRequired
      : pluginsMessages.statusSignInRequired;
  if (!plugin.installed) return pluginsMessages.statusNotInstalled;
  return plugin.status === "ready"
    ? null
    : pluginsMessages.statusNeedsAttention;
}

export function PluginRow({
  online,
  plugin,
  search,
  disabled,
  onConfigure,
  onRetryCredentials,
  onAuthorize,
  onToggle,
  onUpdate,
}: PluginProps & {
  onUpdate?: () => void;
  search: string;
  onToggle: (enabled: boolean) => void;
}) {
  const t = useT();
  const issue = pluginIssue(plugin);
  const connectors = plugin.connectors ?? [];
  const connector = connectors.length === 1 ? connectors[0] : undefined;
  const states = connectors.map((c) => connectorState(online, plugin, c));
  const state =
    states.length === 1
      ? states[0]
      : (states.find(
          (s) => s !== "connected" && s !== "available" && s !== "discovered",
        ) ?? states.find((s) => s === "discovered"));
  const action =
    state && connector
      ? connectorAction(state, connector.transport)
      : undefined;
  const installing = plugin.install?.state === "installing";
  const setup = needsRuntimeSetup(plugin);
  const needsKey =
    plugin.status === "authentication_required" &&
    plugin.allowed_env.some(
      (field) =>
        field.required &&
        field.secret &&
        (!plugin.sign_in || plugin.configured_env_keys.includes(field.key)),
    );
  const description = plugin.description?.trim() || undefined;
  const subtitle = installing
    ? t(computersMessages.autoInstallHint)
    : issue
      ? needsKey
        ? t(pluginsMessages.addKeyToUse)
        : plugin.status === "authentication_required"
          ? t(pluginsMessages.signInToUse)
          : t(issue)
      : state && state !== "available" && state !== "connected"
        ? t(connectorLabels[state])
        : !plugin.enabled && !setup
          ? t(pluginsMessages.pluginOff)
          : (description ?? t(pluginsMessages.statusAvailable));
  return (
    <li className="group relative flex items-center gap-3 px-4 py-3.5">
      <Link
        aria-label={plugin.name}
        aria-description={subtitle}
        className="flex min-w-0 flex-1 items-center gap-3 after:absolute after:inset-0 after:rounded-lg hover:after:bg-muted/40 focus-visible:outline-none focus-visible:after:ring-2 focus-visible:after:ring-ring"
        to={{ search }}
      >
        <PluginIcon
          capabilities={resolvePluginCapabilities(plugin)}
          iconSvg={plugin.icon_svg}
        />
        <span className="min-w-0">
          <span className="block truncate text-sm font-medium text-foreground">
            {plugin.name}
          </span>
          <span
            className={cn(
              "block truncate text-xs",
              issue &&
                !installing &&
                plugin.status !== "authentication_required"
                ? "text-app-danger"
                : "text-muted-foreground",
            )}
          >
            {subtitle}
          </span>
        </span>
      </Link>
      {onUpdate ? (
        <Button
          className="relative z-10"
          size="compact"
          tone="subtle"
          disabled={disabled}
          onClick={onUpdate}
        >
          {t(pluginsMessages.update)}
        </Button>
      ) : null}
      {connector && action ? (
        <Button
          className="relative z-10"
          size="compact"
          tone="primary"
          disabled={disabled}
          onClick={() => onAuthorize(connector.id)}
        >
          {t(action)}
        </Button>
      ) : null}
      {plugin.error_code === "PLUGIN_CREDENTIALS_LOCKED" ? (
        <Button
          className="relative z-10"
          size="compact"
          disabled={disabled}
          onClick={() => onRetryCredentials(plugin)}
        >
          {t(commonMessages.retry)}
        </Button>
      ) : (
        <>
          {setup ? (
            <Button
              className="relative z-10"
              size="compact"
              tone="primary"
              disabled={disabled}
              onClick={onConfigure}
            >
              {needsKey
                ? t(pluginsMessages.addKeyAction)
                : plugin.status === "authentication_required"
                  ? t(pluginsMessages.authorize)
                  : t(
                      plugin.enabled
                        ? computersMessages.acpConfigure
                        : computersMessages.setUp,
                    )}
            </Button>
          ) : null}
          {!setup || usableWithoutInstall(plugin) ? (
            <input
              aria-label={t(pluginsMessages.enableAria, { name: plugin.name })}
              checked={plugin.enabled}
              className="agent-connector-switch relative z-10"
              disabled={disabled || !resolvePluginCapabilities(plugin).length}
              onChange={(event) => onToggle(event.target.checked)}
              role="switch"
              type="checkbox"
            />
          ) : null}
        </>
      )}
    </li>
  );
}

export function PluginDetails({
  repository,
  online,
  disabled,
  plugin,
  onConfigure,
  onRetryCredentials,
  onAuthorize,
  onUninstall,
  onDisconnect,
}: PluginProps & {
  repository?: string;
  onUninstall: () => void;
  onDisconnect: (id: string) => void;
}) {
  const t = useT();
  const [searchParams] = useSearchParams();
  const [confirming, setConfirming] = useState(false);
  const issue = pluginIssue(plugin);
  const canConfigure =
    Boolean(plugin.install) ||
    plugin.allowed_env.length > 0 ||
    Boolean(plugin.docs_url) ||
    (Boolean(plugin.install_hint) &&
      !plugin.connectors?.some((c) => c.authorization)) ||
    hasAcpRuntimeCapability(plugin);

  const about = [
    [t(pluginsMessages.category), pluginCategory(plugin, t)],
    [t(pluginsMessages.version), plugin.plugin_version],
    [
      t(pluginsMessages.runtimeVersion),
      hasAcpRuntimeCapability(plugin) &&
      plugin.version !== plugin.plugin_version
        ? plugin.version
        : undefined,
    ],
    [
      t(pluginsMessages.source),
      repository ??
        t(
          plugin.source === "local"
            ? pluginsMessages.local
            : pluginsMessages.builtin,
        ),
    ],
  ];
  return (
    <>
      <header className="flex flex-wrap items-center gap-3 [overflow-wrap:anywhere]">
        <PluginIcon
          capabilities={resolvePluginCapabilities(plugin)}
          iconSvg={plugin.icon_svg}
          large
        />
        <div className="min-w-0 flex-1 basis-52">
          <h1 className="break-words text-xl font-medium">{plugin.name}</h1>
          {plugin.description?.trim() ? (
            <p className="mt-1 break-words text-[13px] text-muted-foreground">
              {plugin.description}
            </p>
          ) : null}
          {issue ? (
            <p className="mt-1 text-xs text-app-danger">{t(issue)}</p>
          ) : null}
          {issue && plugin.status === "error" && plugin.message ? (
            <p className="mt-1 text-xs text-muted-foreground">
              {plugin.message}
            </p>
          ) : null}
        </div>
        <div className="flex items-center gap-2">
          {plugin.error_code === "PLUGIN_CREDENTIALS_LOCKED" ? (
            <Button
              disabled={disabled}
              onClick={() => onRetryCredentials(plugin)}
            >
              {t(commonMessages.retry)}
            </Button>
          ) : canConfigure ? (
            <Button disabled={disabled} onClick={onConfigure}>
              {t(
                needsRuntimeSetup(plugin) && !plugin.enabled
                  ? computersMessages.setUp
                  : pluginsMessages.configureButton,
              )}
            </Button>
          ) : null}
          <Button
            aria-label={t(pluginsMessages.uninstallAria, { name: plugin.name })}
            disabled={disabled}
            tone="danger"
            data-voice-risk="never"
            onClick={() => setConfirming(true)}
          >
            {t(pluginsMessages.uninstall)}
          </Button>
        </div>
      </header>
      {plugin.channels?.map((channel) => (
        <SettingRow key={channel.id} label={channel.name}>
          {online && canPairChannel(plugin, channel) ? (
            <Link
              className="text-sm underline-offset-4 hover:underline"
              to={
                "../channels?" +
                new URLSearchParams({
                  open: "plugin." + plugin.id + "." + channel.id,
                  computer: searchParams.get("computer") ?? "",
                })
              }
            >
              {t(pluginsMessages.openChannels)}
            </Link>
          ) : plugin.enabled ? (
            <span className="text-sm text-muted-foreground">
              {t(
                !online
                  ? connectorLabels.offline
                  : channel.status === "authentication_required"
                    ? pluginsMessages.statusApiKeyRequired
                    : channel.status === "not_installed"
                      ? pluginsMessages.statusNotInstalled
                      : pluginsMessages.statusNeedsAttention,
              )}
            </span>
          ) : null}
        </SettingRow>
      ))}
      {plugin.connectors?.length ? (
        <SettingsSection title={t(pluginsMessages.connectorSection)}>
          <div className="divide-y divide-border border-t border-border">
            {plugin.connectors.map((connector) => {
              const state = connectorState(online, plugin, connector);
              const action = connectorDetailAction(state, connector);
              return (
                <SettingRow
                  key={connector.id}
                  className="px-0 [overflow-wrap:anywhere]"
                  leading={<Icon icon={PlugSocketIcon} size={20} />}
                  label={connector.name}
                  description={
                    state === "unavailable" && connector.message
                      ? connector.message
                      : connector.description?.trim() !==
                          plugin.description?.trim()
                        ? connector.description
                        : undefined
                  }
                >
                  <span className="text-xs text-muted-foreground">
                    {t(connectorLabels[state])}
                  </span>
                  {plugin.enabled && canDisconnect(connector) ? (
                    <Button
                      size="compact"
                      disabled={disabled}
                      onClick={() => onDisconnect(connector.id)}
                    >
                      {t(pluginsMessages.disconnectLocal)}
                    </Button>
                  ) : null}
                  {action ? (
                    <Button
                      size="compact"
                      disabled={disabled}
                      onClick={() => onAuthorize(connector.id)}
                    >
                      {t(action)}
                    </Button>
                  ) : null}
                </SettingRow>
              );
            })}
          </div>
        </SettingsSection>
      ) : null}
      {plugin.skills?.length ? (
        <SettingsSection title={t(pluginsMessages.skillsSection)}>
          <div className="divide-y divide-border border-t border-border">
            {plugin.skills.map((skill) => (
              <SettingRow
                key={skill.name}
                className="px-0 [overflow-wrap:anywhere]"
                leading={<Icon icon={SparklesIcon} size={20} />}
                label={"/" + skill.name}
                description={
                  skill.description.trim() !== plugin.description?.trim()
                    ? skill.description
                    : undefined
                }
              />
            ))}
          </div>
        </SettingsSection>
      ) : null}
      <SettingsSection title={t(pluginsMessages.about)}>
        <dl className="divide-y divide-border border-t border-border text-sm">
          {about.map(([label, value]) =>
            value ? (
              <div
                key={label}
                className="grid grid-cols-[minmax(6rem,25%)_1fr] gap-3 py-3.5"
              >
                <dt className="text-muted-foreground">{label}</dt>
                <dd className="min-w-0 break-words">{value}</dd>
              </div>
            ) : null,
          )}
        </dl>
      </SettingsSection>
      {confirming ? (
        <ModalDialog
          size="sm"
          title={t(pluginsMessages.uninstallAria, { name: plugin.name })}
          onClose={() => setConfirming(false)}
          footer={
            <>
              <Button onClick={() => setConfirming(false)}>
                {t(commonMessages.cancel)}
              </Button>
              <Button
                tone="danger"
                data-voice-risk="never"
                disabled={disabled}
                onClick={() => {
                  setConfirming(false);
                  onUninstall();
                }}
              >
                {t(pluginsMessages.uninstall)}
              </Button>
            </>
          }
        >
          <p className="px-5 py-3 text-sm text-muted-foreground [overflow-wrap:anywhere]">
            {plugin.error_code === "PLUGIN_PACKAGE_UNVERIFIED"
              ? t(pluginsMessages.uninstallRecoveryNotice, {
                  path: `~/.linger/plugins/.removed-${plugin.id}-*/package`,
                })
              : t(pluginsMessages.uninstallNotice)}
          </p>
        </ModalDialog>
      ) : null}
    </>
  );
}
