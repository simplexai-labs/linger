import type {
  TeamHubAgentReasoningEffort,
  TeamHubPluginCapability,
  TeamHubLocalComputer,
  TeamHubLocalComputerPlugin,
} from "@/features/teamhub/teamhub-types";

export function splitPluginModelId(
  modelId: string | undefined | null,
): { readonly pluginId: string; readonly rawModel: string } | undefined {
  if (!modelId) return undefined;
  const trimmed = modelId.trim();
  const slashIndex = trimmed.indexOf("/");
  if (slashIndex <= 0 || slashIndex >= trimmed.length - 1) return undefined;
  return {
    pluginId: trimmed.slice(0, slashIndex),
    rawModel: trimmed.slice(slashIndex + 1),
  };
}

export function pluginModelName(id: string): string {
  // The catalog owns display names. Without a label, keep the route opaque.
  return splitPluginModelId(id)?.rawModel ?? id;
}

export function stripPluginPrefixFromModelLabel(
  label: string,
  harnessName: string,
): string {
  const trimmedName = harnessName.trim();
  if (!trimmedName) return label;
  for (const separator of [" \u00b7 ", " - ", ": "]) {
    const prefix = `${trimmedName}${separator}`;
    if (label.startsWith(prefix)) {
      return label.slice(prefix.length).trim() || label;
    }
  }
  return label;
}

export function resolvePluginCapabilities(
  plugin: Pick<TeamHubLocalComputerPlugin, "capabilities">,
): readonly TeamHubPluginCapability[] {
  return plugin.capabilities ?? [];
}

export function hasAcpRuntimeCapability(
  plugin: Pick<TeamHubLocalComputerPlugin, "capabilities">,
): boolean {
  return resolvePluginCapabilities(plugin).includes("runtime");
}

export function isStandaloneRuntime(
  plugin: TeamHubLocalComputerPlugin,
): boolean {
  const capabilities = resolvePluginCapabilities(plugin);
  return capabilities.length === 1 && capabilities[0] === "runtime";
}

export function localExecutionBlocked(
  computer: Pick<TeamHubLocalComputer, "allow_unverified_plugins">,
  plugin: TeamHubLocalComputerPlugin,
): boolean {
  return (
    plugin.source === "local" &&
    computer.allow_unverified_plugins === false &&
    !plugin.allow_unverified
  );
}

// A composite package may still provide Markdown skills or HTTP connectors.
export function runtimeBlockedByPolicy(
  computer: Pick<TeamHubLocalComputer, "allow_unverified_plugins">,
  plugin: TeamHubLocalComputerPlugin,
): boolean {
  return (
    localExecutionBlocked(computer, plugin) &&
    (isStandaloneRuntime(plugin) ||
      (!!plugin.channels?.length &&
        resolvePluginCapabilities(plugin).length === 1))
  );
}

// Connector discovery and plugin consent are not ACP diagnostics.
export function pluginRuntimeStatus(plugin: TeamHubLocalComputerPlugin) {
  if (
    !plugin.enabled ||
    plugin.status === "disabled" ||
    plugin.status === "discovered"
  )
    return "unknown";
  return plugin.status;
}

export function canPairChannel(
  plugin: TeamHubLocalComputerPlugin,
  channel: NonNullable<TeamHubLocalComputerPlugin["channels"]>[number],
) {
  return (
    plugin.enabled && !!plugin.fingerprint && channel.status === "pairable"
  );
}

// Skills and HTTP connectors do not start the programs that are missing.
export function usableWithoutInstall(
  plugin: TeamHubLocalComputerPlugin,
): boolean {
  return (
    Boolean(plugin.install) &&
    (resolvePluginCapabilities(plugin).includes("skill") ||
      Boolean(plugin.connectors?.some((c) => c.transport === "http")))
  );
}

export function needsRuntimeSetup(plugin: TeamHubLocalComputerPlugin): boolean {
  if (plugin.install) return true;
  if (
    plugin.channels?.some(
      (channel) => channel.status === "authentication_required",
    )
  )
    return true;
  if (!isStandaloneRuntime(plugin) && !plugin.channels?.length) return false;
  // A running CLI can authenticate through its own login without a saved key.
  if (plugin.status === "authentication_required") return true;
  if (plugin.enabled) return false;
  const signedIn = plugin.sign_in === "signed_in";
  return (
    (Boolean(plugin.sign_in) &&
      !signedIn &&
      plugin.configured_env_keys.length === 0) ||
    plugin.allowed_env.some(
      (field) =>
        field.required &&
        !(signedIn && field.secret) &&
        !plugin.configured_env_keys.includes(field.key),
    )
  );
}

export function resolveAgentPlugin(
  computer: Pick<TeamHubLocalComputer, "local_plugins"> | undefined,
  runtimeType: string | undefined,
  modelId: string | undefined | null,
): TeamHubLocalComputerPlugin | undefined {
  if (runtimeType !== "acp") return undefined;
  const plugins = (computer?.local_plugins ?? []).filter(
    hasAcpRuntimeCapability,
  );
  if (plugins.length === 0) return undefined;
  const parsed = splitPluginModelId(modelId);
  if (parsed) {
    return plugins.find((item) => item.id === parsed.pluginId);
  }
  return (
    plugins.find((item) => pluginRuntimeStatus(item) === "ready") ??
    plugins.find((item) => item.enabled) ??
    plugins[0]
  );
}

export function pluginChoice(
  plugin: Pick<TeamHubLocalComputerPlugin, "id">,
): string {
  return `acp:${plugin.id}`;
}

type Runtime = TeamHubLocalComputer["runtimes"][number];

export interface LocalRuntimeChoice {
  computerId: string;
  runtimeType?: Runtime["type"];
  pluginId?: string;
  modelId?: string;
  effort?: TeamHubAgentReasoningEffort;
}

export function pluginRuntimeSelection({
  computer,
  runtime,
  pluginId,
  modelId,
  models,
}: {
  computer: Pick<TeamHubLocalComputer, "local_plugins"> | undefined;
  runtime: Runtime | undefined;
  pluginId?: string;
  modelId?: string;
  models: readonly Runtime["models"][number][];
}) {
  const enabledPlugins = (computer?.local_plugins ?? []).filter(
    (plugin) => plugin.enabled && hasAcpRuntimeCapability(plugin),
  );
  // The aggregate ACP catalog may belong to another plugin while this one signs in.
  const activePlugin = pluginId
    ? enabledPlugins.find((plugin) => plugin.id === pluginId)
    : resolveAgentPlugin(computer, runtime?.type, modelId);
  const modelOptions =
    activePlugin?.enabled &&
    pluginRuntimeStatus(activePlugin) === "ready" &&
    runtime?.type === "acp"
      ? models.filter(
          (item) => splitPluginModelId(item.id)?.pluginId === activePlugin.id,
        )
      : pluginId || (runtime?.type === "acp" && computer?.local_plugins)
        ? []
        : models;
  const preferredId = activePlugin?.models.find((item) => item.is_default)?.id;
  return {
    enabledPlugins,
    activePlugin,
    runtime:
      runtime?.type === "acp" && activePlugin
        ? {
            ...runtime,
            status: pluginRuntimeStatus(activePlugin),
            message: activePlugin.message,
          }
        : runtime,
    modelOptions,
    defaultModel:
      modelOptions.find((item) => item.id === preferredId) ??
      modelOptions.find((item) => item.is_default) ??
      modelOptions[0],
    runtimeChoice(value: string) {
      const plugin = enabledPlugins.find(
        (item) => pluginChoice(item) === value,
      );
      return plugin
        ? { runtimeType: "acp" as const, pluginId: plugin.id }
        : { runtimeType: value as Runtime["type"] };
    },
  };
}
