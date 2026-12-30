import { PlugSocketIcon, SparklesIcon } from "@hugeicons/core-free-icons";
import { type MouseEvent, useState } from "react";
import { Link, useSearchParams } from "react-router";

import { Button, buttonClassName } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { Hint } from "@/features/local-computer/computer-hint";
import { computersMessages } from "@/features/local-computer/computers.messages";
import {
  canPairChannel,
  hasAcpRuntimeCapability,
  needsRuntimeSetup,
  resolvePluginCapabilities,
  usableWithoutInstall,
} from "@/features/local-computer/local-plugin";
import {
  SettingRow,
  SettingsCard,
  SettingsSection,
} from "@/features/settings/settings-ui";
import type {
  TeamHubLocalComputerPlugin,
  TeamHubPluginCapability,
} from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import type { Translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import { summarizePluginDescription } from "./plugin-description";
import { PluginIcon } from "./plugin-icon";
import {
  canDisconnect,
  connectorAction,
  connectorDetailAction,
  connectorLabels,
  connectorState,
  type ConnectorState,
} from "./plugin-status";
import { pluginsMessages } from "./plugins.messages";

export const CAPABILITY_ORDER: readonly TeamHubPluginCapability[] = [
  "runtime",
  "connector",
  "skill",
  "channel",
];

export interface CapabilityGroup<T> {
  readonly key: TeamHubPluginCapability | "other";
  readonly items: readonly T[];
}

export function groupByCapability<T>(
  items: readonly T[],
  getCapabilities: (item: T) => readonly TeamHubPluginCapability[] | undefined,
): CapabilityGroup<T>[] {
  const buckets: Record<TeamHubPluginCapability, T[]> = {
    runtime: [],
    connector: [],
    skill: [],
    channel: [],
  };
  const other: T[] = [];
  for (const item of items) {
    const capSet = new Set(getCapabilities(item) ?? []);
    const primary = CAPABILITY_ORDER.find((cat) => capSet.has(cat));
    if (primary) buckets[primary].push(item);
    else other.push(item);
  }
  const groups: CapabilityGroup<T>[] = [];
  for (const cat of CAPABILITY_ORDER) {
    const list = buckets[cat];
    if (list.length) groups.push({ key: cat, items: list });
  }
  if (other.length) groups.push({ key: "other", items: other });
  return groups;
}

export function blurPointerClick(event: MouseEvent<HTMLElement>) {
  if (event.detail > 0) event.currentTarget.blur();
}

const CONNECTOR_ISSUE_STATES = new Set<ConnectorState>([
  "failed",
  "expired",
  "partial",
  "retained",
  "unavailable",
  "missing",
  "setup",
  "signIn",
  "pending",
  "unverified",
]);

const CONNECTOR_DANGER_STATES = new Set<ConnectorState>([
  "failed",
  "expired",
  "unavailable",
  "missing",
  "retained",
  "setup",
  "signIn",
]);

interface PluginProps {
  online: boolean;
  disabled: boolean;
  blocked?: boolean;
  plugin: TeamHubLocalComputerPlugin;
  onConfigure: () => void;
  onRetryCredentials: (plugin: TeamHubLocalComputerPlugin) => void;
  onAuthorize: (id: string) => void;
  onToggle: (enabled: boolean) => void;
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
  blocked = false,
  onConfigure,
  onRetryCredentials,
  onAuthorize,
  onToggle,
  onUpdate,
}: PluginProps & {
  onUpdate?: () => void;
  search: string;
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
  const multiConnectorNeedsAuth =
    connectors.length > 1 &&
    plugin.enabled &&
    states.some(
      (s) =>
        s === "required" ||
        s === "expired" ||
        s === "partial" ||
        s === "failed" ||
        s === "retained",
    );
  const connectedConnectors = states.filter(
    (s) => s === "connected" || s === "available" || s === "discovered",
  ).length;
  const connectorIssue =
    plugin.enabled && state && CONNECTOR_ISSUE_STATES.has(state) ? state : null;

  let statusText: string | null = null;
  let statusDanger = false;
  let statusWarning = false;
  if (installing) {
    statusText = t(computersMessages.autoInstallHint);
  } else if (issue) {
    statusText = t(issue);
    statusDanger = true;
  } else if (blocked) {
    statusText = t(pluginsMessages.unverifiedOff);
    statusWarning = true;
  } else if (connectorIssue) {
    statusText = t(connectorLabels[connectorIssue]);
    statusDanger = CONNECTOR_DANGER_STATES.has(connectorIssue);
  }

  const desc = plugin.description?.trim() || undefined;
  const shortDesc = summarizePluginDescription(desc);
  const categoryFallback = pluginCategory(plugin, t) || undefined;
  const subtitle = statusText ?? shortDesc ?? categoryFallback;
  const ariaDesc = statusText ?? desc ?? categoryFallback;

  const capabilities = resolvePluginCapabilities(plugin);
  const canSwitch = capabilities.length > 0;
  const enableSwitch = (
    <input
      aria-label={t(pluginsMessages.enableAria, { name: plugin.name })}
      checked={plugin.enabled}
      className="agent-connector-switch"
      disabled={disabled || !canSwitch}
      onChange={(event) => onToggle(event.target.checked)}
      role="switch"
      type="checkbox"
    />
  );

  let rightControl = enableSwitch;
  if (plugin.error_code === "PLUGIN_CREDENTIALS_LOCKED") {
    rightControl = (
      <Button
        disabled={disabled}
        onClick={() => onRetryCredentials(plugin)}
        size="compact"
        tone="secondary"
      >
        {t(commonMessages.retry)}
      </Button>
    );
  } else if (multiConnectorNeedsAuth) {
    const progressLabel = t(pluginsMessages.connectProgress, {
      connected: connectedConnectors,
      total: connectors.length,
    });
    rightControl = disabled ? (
      <Button disabled size="compact" tone="secondary">
        {progressLabel}
      </Button>
    ) : (
      <Link
        className={buttonClassName({ size: "compact", tone: "secondary" })}
        onClick={blurPointerClick}
        to={{ search }}
      >
        {progressLabel}
      </Link>
    );
  } else if (connector && action) {
    rightControl = (
      <Button
        disabled={disabled}
        onClick={() => onAuthorize(connector.id)}
        size="compact"
        tone="secondary"
      >
        {t(action)}
      </Button>
    );
  } else if (setup && !usableWithoutInstall(plugin)) {
    rightControl = (
      <Button
        disabled={disabled}
        onClick={onConfigure}
        size="compact"
        tone="secondary"
      >
        {t(
          plugin.enabled
            ? computersMessages.acpConfigure
            : computersMessages.setUp,
        )}
      </Button>
    );
  } else if (setup && usableWithoutInstall(plugin)) {
    rightControl = (
      <>
        <Button
          disabled={disabled}
          onClick={onConfigure}
          size="compact"
          tone="secondary"
        >
          {t(
            plugin.enabled
              ? computersMessages.acpConfigure
              : computersMessages.setUp,
          )}
        </Button>
        {enableSwitch}
      </>
    );
  }

  return (
    <li
      className="group/row flex items-center gap-x-3 rounded-xl pr-4 transition-colors duration-150 hover:bg-accent motion-reduce:transition-none"
      data-plugin-row={plugin.id}
    >
      <Hint
        align="start"
        className="flex-1"
        floating
        fullWidth
        placement="bottom"
        text={statusText ? undefined : desc}
      >
        <Link
          aria-description={ariaDesc}
          aria-label={plugin.name}
          className="flex min-w-0 flex-1 items-center gap-3 rounded-xl py-3 pl-4 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          onClick={blurPointerClick}
          to={{ search }}
        >
          <PluginIcon capabilities={capabilities} iconSvg={plugin.icon_svg} />
          <span className="min-w-0 flex-1">
            <span className="block truncate text-sm font-medium text-foreground">
              {plugin.name}
            </span>
            {subtitle ? (
              <span
                className={cn(
                  "mt-0.5 block truncate text-xs",
                  statusText && statusDanger
                    ? "text-app-danger"
                    : statusText && statusWarning
                      ? "text-app-warning"
                      : "text-muted-foreground",
                )}
                data-plugin-desc=""
              >
                {subtitle}
              </span>
            ) : null}
          </span>
        </Link>
      </Hint>
      <div className="flex shrink-0 items-center gap-2 py-3">
        {onUpdate ? (
          <Button
            disabled={disabled}
            onClick={onUpdate}
            size="compact"
            tone="secondary"
          >
            {t(pluginsMessages.update)}
          </Button>
        ) : null}
        {rightControl}
      </div>
    </li>
  );
}

export function PluginDetails({
  computerId,
  repository,
  online,
  disabled,
  blocked = false,
  plugin,
  onConfigure,
  onRetryCredentials,
  onAuthorize,
  onToggle,
  onUninstall,
  onDisconnect,
}: PluginProps & {
  computerId: string;
  repository?: string;
  onUninstall: () => void;
  onDisconnect: (id: string) => void;
}) {
  const t = useT();
  const [searchParams] = useSearchParams();
  const [confirming, setConfirming] = useState(false);
  const issue = pluginIssue(plugin);
  const capabilities = resolvePluginCapabilities(plugin);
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

  function handleEnableRequest(enabled: boolean) {
    if (enabled && blocked) {
      onToggle(true);
      return;
    }
    if (enabled && needsRuntimeSetup(plugin) && !usableWithoutInstall(plugin)) {
      onConfigure();
      return;
    }
    onToggle(enabled);
  }

  return (
    <>
      <header className="flex flex-wrap items-center gap-3 [overflow-wrap:anywhere]">
        <PluginIcon
          capabilities={capabilities}
          iconSvg={plugin.icon_svg}
          large
        />
        <div className="min-w-0 flex-1 basis-52">
          <h1 className="break-words text-xl font-medium text-foreground">
            {plugin.name}
          </h1>
          {plugin.description?.trim() ? (
            <p className="mt-1 break-words text-xs text-muted-foreground">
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
        <div className="flex items-center gap-2.5">
          {capabilities.length > 0 ? (
            <input
              aria-label={t(pluginsMessages.enableAria, { name: plugin.name })}
              checked={plugin.enabled}
              className="agent-connector-switch"
              disabled={disabled}
              onChange={(event) => handleEnableRequest(event.target.checked)}
              role="switch"
              type="checkbox"
            />
          ) : null}
          {plugin.error_code === "PLUGIN_CREDENTIALS_LOCKED" ? (
            <Button
              disabled={disabled}
              onClick={() => onRetryCredentials(plugin)}
              size="compact"
              tone="subtle"
            >
              {t(commonMessages.retry)}
            </Button>
          ) : canConfigure ? (
            <Button
              disabled={disabled}
              onClick={onConfigure}
              size="compact"
              tone="subtle"
            >
              {t(
                needsRuntimeSetup(plugin) && !plugin.enabled
                  ? computersMessages.setUp
                  : pluginsMessages.configureButton,
              )}
            </Button>
          ) : null}
          <Button
            aria-label={t(pluginsMessages.uninstallAria, { name: plugin.name })}
            data-voice-risk="never"
            disabled={disabled}
            onClick={() => setConfirming(true)}
            size="compact"
            tone="danger"
          >
            {t(pluginsMessages.uninstall)}
          </Button>
        </div>
      </header>
      {plugin.channels?.length ? (
        <SettingsCard className="overflow-hidden">
          {plugin.channels.map((channel) => (
            <SettingRow key={channel.id} label={channel.name}>
              {online && canPairChannel(plugin, channel) ? (
                <Link
                  className="text-sm underline-offset-4 hover:underline"
                  onClick={blurPointerClick}
                  to={`../channels?${new URLSearchParams({
                    open: `plugin.${plugin.id}.${channel.id}`,
                    computer: searchParams.get("computer") ?? computerId,
                  })}`}
                >
                  {t(pluginsMessages.openChannels)}
                </Link>
              ) : plugin.enabled ? (
                <span className="text-xs text-muted-foreground">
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
              ) : (
                <div className="flex items-center gap-2.5">
                  <span className="text-xs text-muted-foreground">
                    {t(pluginsMessages.enablePluginToPair)}
                  </span>
                  <Button
                    disabled={disabled}
                    onClick={() => handleEnableRequest(true)}
                    size="compact"
                    tone="subtle"
                  >
                    {t(pluginsMessages.enableButton)}
                  </Button>
                </div>
              )}
            </SettingRow>
          ))}
        </SettingsCard>
      ) : null}
      {plugin.connectors?.length ? (
        <SettingsSection title={t(pluginsMessages.connectorSection)}>
          <SettingsCard className="overflow-hidden">
            {plugin.connectors.map((connector) => {
              const state = connectorState(online, plugin, connector);
              const action = connectorDetailAction(state, connector);
              return (
                <SettingRow
                  className="[overflow-wrap:anywhere]"
                  description={
                    state === "unavailable" && connector.message
                      ? connector.message
                      : connector.description?.trim() !==
                          plugin.description?.trim()
                        ? connector.description
                        : undefined
                  }
                  key={connector.id}
                  label={connector.name}
                  leading={<Icon icon={PlugSocketIcon} size={14} />}
                >
                  <span className="text-xs text-muted-foreground">
                    {t(connectorLabels[state])}
                  </span>
                  {plugin.enabled && canDisconnect(connector) ? (
                    <Button
                      disabled={disabled}
                      onClick={() => onDisconnect(connector.id)}
                      size="compact"
                      tone="subtle"
                    >
                      {t(pluginsMessages.disconnectLocal)}
                    </Button>
                  ) : null}
                  {action ? (
                    <Button
                      disabled={disabled}
                      onClick={() => onAuthorize(connector.id)}
                      size="compact"
                      tone="subtle"
                    >
                      {t(action)}
                    </Button>
                  ) : null}
                </SettingRow>
              );
            })}
          </SettingsCard>
        </SettingsSection>
      ) : null}
      {plugin.skills?.length ? (
        <SettingsSection title={t(pluginsMessages.skillsSection)}>
          <SettingsCard className="overflow-hidden">
            {plugin.skills.map((skill) => (
              <SettingRow
                className="[overflow-wrap:anywhere]"
                description={
                  skill.description.trim() !== plugin.description?.trim()
                    ? skill.description
                    : undefined
                }
                key={skill.name}
                label={`/${skill.name}`}
                leading={<Icon icon={SparklesIcon} size={14} />}
              />
            ))}
          </SettingsCard>
        </SettingsSection>
      ) : null}
      <SettingsSection title={t(pluginsMessages.about)}>
        <SettingsCard className="overflow-hidden" divided={false}>
          <dl className="divide-inset text-sm">
            {about.map(([label, value]) =>
              value ? (
                <div
                  className="flex items-baseline gap-3 px-4 py-3"
                  key={label}
                >
                  <dt className="w-28 shrink-0 text-muted-foreground">
                    {label}
                  </dt>
                  <dd className="min-w-0 flex-1 break-words text-foreground">
                    {value}
                  </dd>
                </div>
              ) : null,
            )}
          </dl>
        </SettingsCard>
      </SettingsSection>
      {confirming ? (
        <ModalDialog
          footer={
            <>
              <Button data-voice-close onClick={() => setConfirming(false)}>
                {t(commonMessages.cancel)}
              </Button>
              <Button
                data-voice-risk="never"
                disabled={disabled}
                onClick={() => {
                  setConfirming(false);
                  onUninstall();
                }}
                tone="danger"
              >
                {t(pluginsMessages.uninstall)}
              </Button>
            </>
          }
          onClose={() => setConfirming(false)}
          size="sm"
          title={t(pluginsMessages.uninstallAria, { name: plugin.name })}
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
