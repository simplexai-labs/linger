import {
  Add01Icon,
  ArrowDown01Icon,
  ArrowRight01Icon,
  Cancel01Icon,
  Download01Icon,
  FolderOpenIcon,
  GithubIcon,
  LaptopIcon,
  Search01Icon,
  Tick02Icon,
} from "@hugeicons/core-free-icons";
import {
  defaultMarketplace,
  githubRepository,
} from "@linger/service-kit/plugin-marketplace";
import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { Link, useParams, useSearchParams } from "react-router";

import { AutoHeight } from "@/components/ui/auto-height";
import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import {
  SettingRow,
  SettingsCard,
  SettingsPage,
  SettingsPageBody,
  SettingsPageHeader,
  SettingsSection,
} from "@/features/settings/settings-ui";
import { configureLocalComputerPlugin } from "@/features/local-computer/local-plugin-api";
import {
  hasAcpRuntimeCapability,
  runtimeBlockedByPolicy,
} from "@/features/local-computer/local-plugin";
import { ComputerPluginSetupDialog } from "@/features/local-computer/local-plugin-setup-dialog";
import {
  desktopComputerApi,
  useDesktopComputer,
} from "@/features/local-computer/desktop-computer";
import {
  applyPluginConfigureView,
  localComputersQueryKey,
  localComputersQueryOptions,
} from "@/features/local-computer/local-computer-queries";
import { requireRoomRouteParam } from "@/features/rooms/room-route-params";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type {
  TeamHubLocalComputerPlugin,
  TeamHubPluginConfigureRequest,
} from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import {
  availablePlugins,
  MarketDialog,
  updateAction,
  useMarketplace,
  type MarketApi,
} from "./marketplace";
import { PluginDetails, PluginRow } from "./installed-plugin";
import { PluginIcon } from "./plugin-icon";
import { connectorState } from "./plugin-status";
import { pluginsMessages } from "./plugins.messages";

interface DesktopPluginImportResult {
  readonly ok: boolean;
  readonly canceled?: boolean;
  readonly pluginId?: string;
  readonly name?: string;
  readonly message?: string;
}

interface DesktopPluginsApi {
  marketplace?: MarketApi;
  importZip(computerId: string): Promise<DesktopPluginImportResult>;
}

function desktopPluginsApi(): DesktopPluginsApi | undefined {
  if (typeof window === "undefined") return undefined;
  return (window as { lingerDesktop?: { plugins?: DesktopPluginsApi } })
    .lingerDesktop?.plugins;
}

const LOCAL_POLICY_PLUGIN_ID = "local-policy";
const ALLOWED_UNVERIFIED_STORAGE_KEY = "linger:plugins:allowed-unverified";

function approvalKey(
  computerId: string,
  plugin: TeamHubLocalComputerPlugin,
): string {
  return `${computerId}:${plugin.id}:${plugin.fingerprint ?? ""}`;
}

function readApprovedUnverified(): Set<string> {
  if (typeof window === "undefined") return new Set();
  try {
    const raw = window.localStorage.getItem(ALLOWED_UNVERIFIED_STORAGE_KEY);
    if (!raw) return new Set();
    const parsed = JSON.parse(raw);
    return Array.isArray(parsed)
      ? new Set(
          parsed.filter((item): item is string => typeof item === "string"),
        )
      : new Set();
  } catch {
    return new Set();
  }
}

function recordApprovedUnverified(key: string): void {
  if (typeof window === "undefined") return;
  try {
    const set = readApprovedUnverified();
    set.add(key);
    window.localStorage.setItem(
      ALLOWED_UNVERIFIED_STORAGE_KEY,
      JSON.stringify([...set]),
    );
  } catch {
    // Ignore storage quota failures.
  }
}

function needsPerPluginRunApproval(
  computerId: string,
  plugin: TeamHubLocalComputerPlugin,
  blockedByPolicy: boolean,
  officialIds: ReadonlySet<string>,
): boolean {
  if (blockedByPolicy) return true;
  if (
    plugin.source === "local" &&
    hasAcpRuntimeCapability(plugin) &&
    !officialIds.has(plugin.id)
  ) {
    return !readApprovedUnverified().has(approvalKey(computerId, plugin));
  }
  return false;
}

export function PluginsPage() {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const tenantId = requireRoomRouteParam(useParams().tenantId, "Tenant");
  const [searchParams, setSearchParams] = useSearchParams();
  const desktopComputer = useDesktopComputer();
  const thisComputerId = desktopComputer?.status?.computerId;

  const { data: inventory } = useSuspenseQuery(
    localComputersQueryOptions(client, tenantId),
  );
  const computers = inventory.items;
  const requestedComputerId = searchParams.get("computer");
  const selectedComputer =
    (requestedComputerId
      ? computers.find((c) => c.computer_id === requestedComputerId)
      : undefined) ??
    (thisComputerId
      ? computers.find((c) => c.computer_id === thisComputerId)
      : undefined) ??
    computers.find((c) => c.status === "online") ??
    computers[0];

  const [configurePluginId, setConfigurePluginId] = useState<string | null>(
    null,
  );
  const [bannerError, setBannerError] = useState<string | null>(null);
  const [addOpen, setAddOpen] = useState(false);
  const [addTab, setAddTab] = useState<"download" | "local">("download");
  const [addQuery, setAddQuery] = useState("");
  const [sourcesOpen, setSourcesOpen] = useState(false);
  const [allowConfirmPlugin, setAllowConfirmPlugin] =
    useState<TeamHubLocalComputerPlugin | null>(null);

  const invalidateInventory = async () => {
    await queryClient.invalidateQueries({
      queryKey: localComputersQueryKey(tenantId),
    });
  };

  const mutationOptions = {
    onMutate: () => setBannerError(null),
    onError: (error: unknown) =>
      setBannerError(
        error instanceof Error
          ? error.message
          : t(pluginsMessages.importFailedFallback),
      ),
  };

  const api = desktopPluginsApi();
  const local = Boolean(
    api && thisComputerId && selectedComputer?.computer_id === thisComputerId,
  );
  const hasMarket = local && !!api?.marketplace;
  const installed = async (pluginId: string) => {
    if (!selectedComputer) return;
    const current = await desktopComputerApi()
      ?.getStatus()
      .catch(() => undefined);
    if (current?.computerId !== selectedComputer.computer_id) {
      setBannerError(t(pluginsMessages.refreshAfterInstall));
      return;
    }
    await configureLocalComputerPlugin(
      client,
      tenantId,
      selectedComputer.computer_id,
      pluginId,
      {},
    ).catch(() => undefined);
    setAddOpen(false);
    setAddQuery("");
  };
  const market = useMarketplace(
    local ? thisComputerId : undefined,
    api?.marketplace,
    async (id) => {
      await installed(id);
      await invalidateInventory();
    },
  );

  const openMarket = market.open;
  // Plugin Market lives directly below My Plugins on the same page.
  useEffect(() => {
    if (hasMarket) {
      openMarket();
    }
  }, [hasMarket, openMarket, thisComputerId]);

  const importMutation = useMutation({
    ...mutationOptions,
    onSettled: invalidateInventory,
    mutationFn: async () => {
      if (!selectedComputer) {
        throw new Error(t(pluginsMessages.noComputersDescription));
      }
      if (!api || !local) {
        throw new Error(
          t(pluginsMessages.desktopOnlyHint, {
            computer: selectedComputer.display_name,
          }),
        );
      }
      const imported = await api.importZip(selectedComputer.computer_id);
      if (!imported.ok) {
        if (imported.canceled) return null;
        throw new Error(
          imported.message || t(pluginsMessages.importFailedFallback),
        );
      }
      if (imported.pluginId) await installed(imported.pluginId);
      return imported;
    },
  });

  const configureMutation = useMutation({
    ...mutationOptions,
    onSettled: async (result, _error, variables) => {
      if (
        typeof variables.action === "object" &&
        "uninstall" in variables.action &&
        hasMarket
      )
        await queryClient.invalidateQueries({
          queryKey: ["plugin-marketplaces", thisComputerId],
        });
      if (!result) return invalidateInventory();
      await applyPluginConfigureView(queryClient, client, tenantId, result);
    },
    mutationFn: async ({
      plugin,
      action,
      allowUnverifiedFirst,
    }: {
      plugin: Pick<TeamHubLocalComputerPlugin, "id" | "fingerprint">;
      action:
        | "retryCredentials"
        | { enabled: boolean }
        | { uninstall: true }
        | { allow_unverified: boolean }
        | { authorize_connector: string }
        | { disconnect_connector: string };
      allowUnverifiedFirst?: boolean;
    }) => {
      if (!selectedComputer) return;
      const configure = (
        targetPluginId: string,
        update: TeamHubPluginConfigureRequest,
        fingerprint?: string,
      ) =>
        configureLocalComputerPlugin(
          client,
          tenantId,
          selectedComputer.computer_id,
          targetPluginId,
          fingerprint ? { ...update, fingerprint } : update,
        );
      if (action === "retryCredentials") {
        const result = await configure(plugin.id, {}, plugin.fingerprint);
        if (result.plugin.error_code === "PLUGIN_CREDENTIALS_LOCKED")
          throw new Error(t(pluginsMessages.unlockHint));
        return;
      }
      if (
        allowUnverifiedFirst &&
        selectedComputer.allow_unverified_plugins === false
      ) {
        await configure(LOCAL_POLICY_PLUGIN_ID, { allow_unverified: true });
      }
      const result = await configure(plugin.id, action, plugin.fingerprint);
      if (
        "enabled" in action &&
        action.enabled &&
        result.plugin.enabled &&
        plugin.fingerprint &&
        result.plugin.fingerprint === plugin.fingerprint
      ) {
        const needed = result.plugin.connectors?.filter(
          (c) =>
            c.transport === "stdio" &&
            connectorState(result.online, result.plugin, c) === "required",
        );
        if (needed?.length === 1) {
          await configure(
            plugin.id,
            { authorize_connector: needed[0]!.id },
            plugin.fingerprint,
          );
          return;
        }
      }
      return "enabled" in action || "allow_unverified" in action
        ? result
        : undefined;
    },
  });

  if (!selectedComputer) {
    return (
      <SettingsPage title={t(pluginsMessages.title)}>
        <SettingsCard className="space-y-3 p-5">
          <div className="text-sm font-medium text-foreground">
            {t(pluginsMessages.noComputersTitle)}
          </div>
          <p className="text-xs text-muted-foreground">
            {t(pluginsMessages.noComputersDescription)}
          </p>
          <div>
            <Link
              className="inline-flex h-8 items-center rounded-md border border-border px-3 text-xs font-medium text-foreground hover:bg-accent"
              to={`/t/${tenantId}/settings/computers`}
            >
              {t(pluginsMessages.openComputers)}
            </Link>
          </div>
        </SettingsCard>
      </SettingsPage>
    );
  }

  const online =
    selectedComputer.status === "online" && !selectedComputer.upgrade_required;
  const plugins = selectedComputer.local_plugins;
  const configureTarget: TeamHubLocalComputerPlugin | null = configurePluginId
    ? (plugins?.find((item) => item.id === configurePluginId) ?? null)
    : null;

  const selectedId = searchParams.get("plugin");
  const detail =
    requestedComputerId === selectedComputer.computer_id
      ? plugins?.find((item) => item.id === selectedId)
      : undefined;
  const retryCredentials = (plugin: TeamHubLocalComputerPlugin) =>
    configureMutation.mutate({ plugin, action: "retryCredentials" });
  const busy =
    configureMutation.isPending ||
    importMutation.isPending ||
    (market.mutation.isPending &&
      market.mutation.variables?.action === "install");
  const listParams = new URLSearchParams(searchParams);
  listParams.delete("plugin");

  const notices = (
    <>
      {selectedComputer.upgrade_required ? (
        <p role="status">{t(pluginsMessages.upgrade)}</p>
      ) : !online ? (
        <div
          className="rounded-lg border border-border bg-muted/40 px-3.5 py-2.5 text-xs text-muted-foreground"
          role="status"
        >
          {t(pluginsMessages.offlineHint, {
            computer: selectedComputer.display_name,
          })}
        </div>
      ) : null}

      {bannerError ? (
        <div
          className="rounded-lg border border-destructive/30 bg-destructive/5 px-3.5 py-2.5 text-xs text-app-danger"
          role="alert"
        >
          {bannerError}
        </div>
      ) : null}
    </>
  );

  const setupDialog = configureTarget ? (
    <ComputerPluginSetupDialog
      tenantId={tenantId}
      computer={selectedComputer}
      plugin={configureTarget}
      onClose={() => setConfigurePluginId(null)}
    />
  ) : null;

  if (detail) {
    return (
      <SettingsPage>
        <nav className="flex items-center gap-3 text-sm">
          <Link
            className="shrink-0 text-muted-foreground hover:text-foreground"
            replace
            to={{ search: listParams.toString() }}
          >
            {t(pluginsMessages.title)}
          </Link>
          <Icon
            icon={ArrowRight01Icon}
            size={14}
            className="shrink-0 text-muted-foreground"
          />
          <span aria-current="page" className="truncate">
            {detail.name}
          </span>
        </nav>
        <SettingsPageBody>
          {notices}
          <PluginDetails
            online={online}
            key={[
              selectedComputer.computer_id,
              detail.id,
              detail.fingerprint,
            ].join(":")}
            plugin={detail}
            repository={
              hasMarket
                ? market.state.installed.find((p) => p.id === detail.id)?.repo
                : undefined
            }
            disabled={!online || busy}
            onAuthorize={(id) =>
              configureMutation.mutate({
                plugin: detail,
                action: { authorize_connector: id },
              })
            }
            onDisconnect={(id) =>
              configureMutation.mutate({
                plugin: detail,
                action: { disconnect_connector: id },
              })
            }
            onRetryCredentials={retryCredentials}
            onConfigure={() => setConfigurePluginId(detail.id)}
            onUninstall={() =>
              configureMutation.mutate(
                { plugin: detail, action: { uninstall: true } },
                {
                  onSuccess: () =>
                    setSearchParams(listParams, { replace: true }),
                },
              )
            }
          />
        </SettingsPageBody>
        {setupDialog}
      </SettingsPage>
    );
  }

  const allMarketEntries = hasMarket ? availablePlugins(market, "") : [];
  const installedIds = new Set((plugins ?? []).map((p) => p.id));
  const officialInstalledIds = new Set(
    market.state.installed
      .filter((item) => item.repo === defaultMarketplace)
      .map((item) => item.id),
  );
  const marketNotInstalled = allMarketEntries.filter(
    (entry) => !installedIds.has(entry.plugin.id),
  );

  // Add plugin modal: search or GitHub repository link detection
  const trimmedAddQuery = addQuery.trim();
  const parsedRepo = githubRepository(trimmedAddQuery);
  const knownSource = parsedRepo
    ? market.state.sources.find(
        (s) => s.repo.toLowerCase() === parsedRepo.toLowerCase(),
      )
    : undefined;
  const modalMarketHits = allMarketEntries.filter(({ plugin, repo }) => {
    if (knownSource) return repo === knownSource.repo;
    if (!trimmedAddQuery) return true;
    const q = trimmedAddQuery.toLowerCase();
    return [plugin.name, plugin.id, plugin.description, repo].some((s) =>
      s.toLowerCase().includes(q),
    );
  });

  const canAddPlugin = online && Boolean(plugins) && (hasMarket || local);

  function openAddPlugin() {
    setBannerError(null);
    setAddQuery("");
    setAddTab(hasMarket ? "download" : "local");
    setAddOpen(true);
    if (hasMarket) market.open();
  }

  return (
    <SettingsPage>
      <SettingsPageHeader
        actions={
          computers.length > 1 ? (
            <select
              aria-label={t(pluginsMessages.computerLabel)}
              className="h-7 rounded-full border border-border bg-background px-2.5 text-xs text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              onChange={(event) => {
                setConfigurePluginId(null);
                setAddOpen(false);
                market.show();
                const nextId = event.target.value;
                setSearchParams(
                  (prev) => {
                    const next = new URLSearchParams(prev);
                    next.set("computer", nextId);
                    next.delete("plugin");
                    return next;
                  },
                  { replace: true },
                );
              }}
              value={selectedComputer.computer_id}
            >
              {computers.map((computer) => (
                <option key={computer.computer_id} value={computer.computer_id}>
                  {computer.display_name}
                </option>
              ))}
            </select>
          ) : null
        }
        title={t(pluginsMessages.title)}
      />

      <SettingsPageBody>
        <div className="flex min-w-0 flex-col gap-8">
          {notices}
          {hasMarket && !market.dialog && market.error ? (
            <p role="alert" className="text-xs text-app-danger">
              {market.error.message}
            </p>
          ) : null}

          {!plugins ? (
            online ? (
              <SettingsCard>
                <SettingRow label={t(pluginsMessages.inventoryUnavailable)}>
                  <Button
                    size="compact"
                    onClick={() => void invalidateInventory()}
                  >
                    {t(commonMessages.retry)}
                  </Button>
                </SettingRow>
              </SettingsCard>
            ) : null
          ) : (
            <>
              {/* Section 1: My Plugins */}
              <SettingsSection
                actions={
                  canAddPlugin && plugins.length > 0 ? (
                    <Button
                      data-add-plugin-trigger=""
                      disabled={busy}
                      onClick={openAddPlugin}
                      size="compact"
                      tone="subtle"
                    >
                      <Icon icon={Add01Icon} size={13} />
                      {t(pluginsMessages.addPlugin)}
                    </Button>
                  ) : null
                }
                title={t(pluginsMessages.myPlugins)}
              >
                {plugins.length === 0 ? (
                  <SettingsCard className="flex flex-wrap items-center justify-between gap-4 px-4 py-5">
                    <div className="min-w-0">
                      <p className="text-sm font-medium text-foreground">
                        {t(pluginsMessages.emptyPluginsTitle)}
                      </p>
                      <p className="mt-0.5 text-xs text-muted-foreground">
                        {t(pluginsMessages.emptyPluginsBody)}
                      </p>
                    </div>
                    {canAddPlugin ? (
                      <Button
                        data-add-plugin-trigger=""
                        disabled={busy}
                        onClick={openAddPlugin}
                        size="compact"
                        tone="primary"
                      >
                        {t(pluginsMessages.addPlugin)}
                      </Button>
                    ) : null}
                  </SettingsCard>
                ) : (
                  <SettingsCard divided={false}>
                    <ul className="divide-y divide-border/60">
                      {plugins.map((plugin) => {
                        const params = new URLSearchParams(listParams);
                        params.set("computer", selectedComputer.computer_id);
                        params.set("plugin", plugin.id);
                        return (
                          <PluginRow
                            online={online}
                            key={plugin.id}
                            onUpdate={
                              market.mutation.isPending
                                ? undefined
                                : updateAction(
                                    market,
                                    allMarketEntries,
                                    plugin.id,
                                  )
                            }
                            plugin={plugin}
                            search={params.toString()}
                            disabled={!online || busy}
                            onRetryCredentials={retryCredentials}
                            onConfigure={() => setConfigurePluginId(plugin.id)}
                            onAuthorize={(id) =>
                              configureMutation.mutate({
                                plugin,
                                action: { authorize_connector: id },
                              })
                            }
                            onToggle={(enabled) => {
                              if (
                                enabled &&
                                needsPerPluginRunApproval(
                                  selectedComputer.computer_id,
                                  plugin,
                                  runtimeBlockedByPolicy(
                                    selectedComputer,
                                    plugin,
                                  ),
                                  officialInstalledIds,
                                )
                              ) {
                                setAllowConfirmPlugin(plugin);
                                return;
                              }
                              configureMutation.mutate({
                                plugin,
                                action: { enabled },
                              });
                            }}
                          />
                        );
                      })}
                    </ul>
                  </SettingsCard>
                )}
              </SettingsSection>

              {/* Section 2: Plugin Market */}
              {hasMarket ? (
                <SettingsSection title={t(pluginsMessages.pluginMarket)}>
                  <SettingsCard divided={false}>
                    {marketNotInstalled.length > 0 ? (
                      <ul className="divide-y divide-border/60">
                        {marketNotInstalled.map((entry) => (
                          <li
                            className="flex items-center gap-3 px-4 py-3.5"
                            key={`${entry.repo}:${entry.plugin.id}`}
                          >
                            <PluginIcon
                              capabilities={entry.plugin.capabilities}
                              iconSvg={entry.icon}
                            />
                            <div className="min-w-0 flex-1">
                              <p className="truncate text-sm font-medium text-foreground">
                                {entry.plugin.name}
                              </p>
                              <p className="truncate text-xs text-muted-foreground">
                                {entry.plugin.description}
                                {entry.repo !== defaultMarketplace
                                  ? ` · ${entry.repo}`
                                  : ""}
                              </p>
                            </div>
                            <Button
                              aria-label={t(pluginsMessages.installPluginAria, {
                                name: entry.plugin.name,
                              })}
                              disabled={
                                !online || busy || market.mutation.isPending
                              }
                              onClick={() =>
                                market.show({ kind: "review", ...entry })
                              }
                              size="compact"
                              title={t(pluginsMessages.installPluginAria, {
                                name: entry.plugin.name,
                              })}
                              tone="ghost"
                            >
                              <Icon icon={Download01Icon} size={15} />
                            </Button>
                          </li>
                        ))}
                      </ul>
                    ) : (
                      <p className="px-4 py-4 text-sm text-muted-foreground">
                        {t(pluginsMessages.allMarketInstalled)}
                      </p>
                    )}
                  </SettingsCard>

                  {market.state.sources.length > 0 ? (
                    <div className="grid gap-2">
                      <button
                        aria-expanded={sourcesOpen}
                        className="flex w-fit items-center gap-1 rounded-md px-1 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                        onClick={() => setSourcesOpen((prev) => !prev)}
                        type="button"
                      >
                        {t(pluginsMessages.sourcesCount, {
                          count: market.state.sources.length,
                        })}
                        <Icon
                          className={cn(
                            "transition-transform duration-150 motion-reduce:transition-none",
                            sourcesOpen && "rotate-180",
                          )}
                          icon={ArrowDown01Icon}
                          size={13}
                        />
                      </button>
                      <AutoHeight open={sourcesOpen}>
                        <SettingsCard>
                          {market.state.sources.map((src) => (
                            <SettingRow
                              key={src.repo}
                              label={src.repo}
                              leading={<Icon icon={GithubIcon} size={16} />}
                            >
                              {src.repo === defaultMarketplace ? (
                                <span className="inline-flex h-6 items-center rounded-full bg-muted px-2.5 text-xs font-medium text-muted-foreground">
                                  {t(pluginsMessages.officialBadge)}
                                </span>
                              ) : (
                                <Button
                                  disabled={market.mutation.isPending}
                                  onClick={() =>
                                    market.show({
                                      kind: "remove",
                                      repo: src.repo,
                                    })
                                  }
                                  size="compact"
                                  tone="subtle"
                                >
                                  {t(commonMessages.remove)}
                                </Button>
                              )}
                            </SettingRow>
                          ))}
                        </SettingsCard>
                      </AutoHeight>
                    </div>
                  ) : null}
                </SettingsSection>
              ) : null}
            </>
          )}
        </div>
      </SettingsPageBody>

      {/* Unified Add plugin modal (matching Add model's 2-tab layout) */}
      {addOpen ? (
        <ModalDialog
          closeOnBackdrop
          onClose={() => setAddOpen(false)}
          size="md"
          title={t(pluginsMessages.addPlugin)}
        >
          <div className="space-y-4 px-5 pb-5 pt-1">
            {hasMarket ? (
              <div
                aria-label={t(pluginsMessages.addPluginTabsLabel)}
                className="grid grid-cols-2 gap-1 rounded-xl bg-muted/75 p-1"
                role="tablist"
              >
                <button
                  aria-selected={addTab === "download"}
                  className={cn(
                    "inline-flex h-8 items-center justify-center gap-1.5 rounded-lg px-3 text-xs font-medium transition-colors",
                    addTab === "download"
                      ? "bg-background text-foreground shadow-xs"
                      : "text-muted-foreground hover:text-foreground",
                  )}
                  onClick={() => setAddTab("download")}
                  role="tab"
                  type="button"
                >
                  <Icon icon={Download01Icon} size={14} />
                  {t(pluginsMessages.tabDownload)}
                </button>
                <button
                  aria-selected={addTab === "local"}
                  className={cn(
                    "inline-flex h-8 items-center justify-center gap-1.5 rounded-lg px-3 text-xs font-medium transition-colors",
                    addTab === "local"
                      ? "bg-background text-foreground shadow-xs"
                      : "text-muted-foreground hover:text-foreground",
                  )}
                  onClick={() => setAddTab("local")}
                  role="tab"
                  type="button"
                >
                  <Icon icon={LaptopIcon} size={14} />
                  {t(pluginsMessages.tabFromComputer)}
                </button>
              </div>
            ) : null}

            {addTab === "download" && hasMarket ? (
              <div className="space-y-3">
                <div className="relative flex items-center">
                  <span
                    aria-hidden
                    className="pointer-events-none absolute left-3 text-muted-foreground"
                  >
                    <Icon icon={Search01Icon} size={15} />
                  </span>
                  <input
                    aria-label={t(pluginsMessages.searchOrGithubPlaceholder)}
                    className="h-10 w-full rounded-xl border border-[var(--app-field-border)] bg-[var(--app-field-surface)] pl-9 pr-9 text-sm text-foreground placeholder:text-muted-foreground/75 focus:border-[var(--app-field-focus)] focus:outline-none"
                    data-autofocus=""
                    onChange={(event) => {
                      setAddQuery(event.target.value);
                      market.mutation.reset();
                    }}
                    placeholder={t(pluginsMessages.searchOrGithubPlaceholder)}
                    type="text"
                    value={addQuery}
                  />
                  {addQuery ? (
                    <button
                      aria-label={t(pluginsMessages.clearSearch)}
                      className="absolute right-2 inline-flex size-6 items-center justify-center rounded-md text-muted-foreground hover:bg-muted/70 hover:text-foreground"
                      onClick={() => setAddQuery("")}
                      type="button"
                    >
                      <Icon icon={Cancel01Icon} size={13} />
                    </button>
                  ) : null}
                </div>

                {market.error ? (
                  <p className="text-xs text-app-danger" role="alert">
                    {market.error.message}
                  </p>
                ) : null}

                {parsedRepo && !knownSource ? (
                  <SettingsCard>
                    <SettingRow
                      description={t(pluginsMessages.addRepoHint)}
                      label={parsedRepo}
                      leading={<Icon icon={GithubIcon} size={18} />}
                    >
                      <Button
                        disabled={market.mutation.isPending}
                        loading={market.mutation.isPending}
                        onClick={() =>
                          market.mutation.mutate({
                            action: "add",
                            repo: parsedRepo,
                          })
                        }
                        size="compact"
                        tone="primary"
                      >
                        {market.mutation.isPending
                          ? t(pluginsMessages.checkingRepo)
                          : t(pluginsMessages.add)}
                      </Button>
                    </SettingRow>
                  </SettingsCard>
                ) : modalMarketHits.length > 0 ? (
                  <SettingsCard divided={false}>
                    <ul className="max-h-72 divide-y divide-border/60 overflow-y-auto">
                      {modalMarketHits.map((entry) => {
                        const alreadyHave = installedIds.has(entry.plugin.id);
                        return (
                          <li
                            className="flex items-center gap-3 px-4 py-3"
                            key={`${entry.repo}:${entry.plugin.id}`}
                          >
                            <PluginIcon
                              capabilities={entry.plugin.capabilities}
                              iconSvg={entry.icon}
                            />
                            <div className="min-w-0 flex-1">
                              <p className="truncate text-sm font-medium text-foreground">
                                {entry.plugin.name}
                              </p>
                              <p className="truncate text-xs text-muted-foreground">
                                {entry.plugin.description}
                              </p>
                            </div>
                            {alreadyHave ? (
                              <span className="inline-flex h-7 items-center gap-1 rounded-full bg-muted/70 px-2.5 text-xs font-medium text-muted-foreground">
                                <Icon icon={Tick02Icon} size={13} />
                                {t(pluginsMessages.installed)}
                              </span>
                            ) : (
                              <Button
                                aria-label={t(
                                  pluginsMessages.installPluginAria,
                                  { name: entry.plugin.name },
                                )}
                                disabled={busy || market.mutation.isPending}
                                onClick={() => {
                                  setAddOpen(false);
                                  market.show({ kind: "review", ...entry });
                                }}
                                size="compact"
                                tone="ghost"
                              >
                                <Icon icon={Download01Icon} size={15} />
                              </Button>
                            )}
                          </li>
                        );
                      })}
                    </ul>
                  </SettingsCard>
                ) : (
                  <div className="py-6 text-center">
                    <p className="text-sm font-medium text-foreground">
                      {t(pluginsMessages.noResults)}
                    </p>
                  </div>
                )}
              </div>
            ) : (
              <button
                className="flex w-full cursor-pointer flex-col items-center justify-center gap-1.5 rounded-2xl border border-dashed border-border bg-muted/20 px-4 py-8 text-center transition-colors hover:border-foreground/30 hover:bg-muted/35 disabled:cursor-not-allowed disabled:opacity-50"
                data-voice-risk="never"
                disabled={!online || !local || busy}
                onClick={() => importMutation.mutate()}
                type="button"
              >
                <Icon
                  className="text-muted-foreground"
                  icon={FolderOpenIcon}
                  size={24}
                />
                <span className="text-sm font-medium text-foreground">
                  {importMutation.isPending
                    ? t(pluginsMessages.importingPlugin)
                    : t(pluginsMessages.choosePluginFileTitle)}
                </span>
                <span className="text-xs text-muted-foreground">
                  {t(pluginsMessages.choosePluginFileHint)}
                </span>
              </button>
            )}
          </div>
        </ModalDialog>
      ) : null}

      {/* Per-plugin first-enable confirmation for unverified local plugins */}
      {allowConfirmPlugin ? (
        <ModalDialog
          closeOnBackdrop
          footer={
            <>
              <Button
                onClick={() => setAllowConfirmPlugin(null)}
                size="compact"
                tone="secondary"
              >
                {t(commonMessages.cancel)}
              </Button>
              <Button
                data-voice-risk="never"
                disabled={busy}
                onClick={() => {
                  const target = allowConfirmPlugin;
                  setAllowConfirmPlugin(null);
                  recordApprovedUnverified(
                    approvalKey(selectedComputer.computer_id, target),
                  );
                  configureMutation.mutate({
                    plugin: target,
                    action: { enabled: true },
                    allowUnverifiedFirst: true,
                  });
                }}
                size="compact"
                tone="primary"
              >
                {t(pluginsMessages.allowAndTurnOn)}
              </Button>
            </>
          }
          onClose={() => setAllowConfirmPlugin(null)}
          size="sm"
          title={t(pluginsMessages.allowRunTitle, {
            name: allowConfirmPlugin.name,
          })}
        >
          <p className="px-5 py-3 text-sm text-muted-foreground">
            {t(pluginsMessages.allowRunBody, { name: allowConfirmPlugin.name })}
          </p>
        </ModalDialog>
      ) : null}

      {hasMarket && market.dialog ? (
        <MarketDialog
          market={market}
          disabled={!online || !plugins || busy}
          onAdded={() => {
            setAddQuery("");
          }}
        />
      ) : null}
      {setupDialog}
    </SettingsPage>
  );
}
