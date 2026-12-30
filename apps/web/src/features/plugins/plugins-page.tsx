import {
  Add01Icon,
  ArrowDown01Icon,
  GridViewIcon,
  Tick02Icon,
} from "@hugeicons/core-free-icons";
import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { useState } from "react";
import { Link, useLocation, useParams, useSearchParams } from "react-router";

import { ActionMenu } from "@/components/ui/action-menu";
import { Button, buttonClassName } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { Hint } from "@/features/local-computer/computer-hint";
import {
  desktopComputerApi,
  useDesktopComputer,
} from "@/features/local-computer/desktop-computer";
import {
  applyPluginConfigureView,
  localComputersQueryKey,
  localComputersQueryOptions,
} from "@/features/local-computer/local-computer-queries";
import {
  localExecutionBlocked,
  resolvePluginCapabilities,
  runtimeBlockedByPolicy,
} from "@/features/local-computer/local-plugin";
import { configureLocalComputerPlugin } from "@/features/local-computer/local-plugin-api";
import { ComputerPluginSetupDialog } from "@/features/local-computer/local-plugin-setup-dialog";
import { requireRoomRouteParam } from "@/features/rooms/room-route-params";
import {
  SettingRow,
  SettingsCard,
  SettingsPage,
  SettingsPageBody,
  SettingsPageHeader,
} from "@/features/settings/settings-ui";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type {
  TeamHubLocalComputer,
  TeamHubLocalComputerPlugin,
  TeamHubPluginConfigureRequest,
} from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";

import {
  NewBadge,
  PLUGINS_MARKETPLACES_SEEN_STORAGE_KEY,
  useFirstVisit,
} from "./first-visit-badge";
import { PluginDetails, PluginRow } from "./installed-plugin";
import {
  AddMenu,
  availablePlugins,
  marketDisplayName,
  MarketDialog,
  updateAction,
  useMarketplace,
  type MarketApi,
} from "./marketplace";
import { MarketplacesView, MarketplaceView } from "./marketplace-views";
import {
  blurPointerClick,
  Breadcrumbs,
  CategoryDropdown,
  groupByCapability,
  SearchBox,
  TileGroups,
  type PluginFilter,
} from "./plugin-list";
import { connectorState } from "./plugin-status";
import { pluginsMessages } from "./plugins.messages";
import {
  UnverifiedConfirmDialog,
  UnverifiedPolicyBanner,
} from "./unverified-policy";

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

/** The page address with `params` added, relative to the current page. */
function withParams(
  base: URLSearchParams,
  params: Record<string, string>,
): string {
  const next = new URLSearchParams(base);
  for (const [key, value] of Object.entries(params)) next.set(key, value);
  return next.toString();
}

function ComputerPillDropdown({
  computers,
  current,
  onSelect,
}: {
  computers: readonly TeamHubLocalComputer[];
  current: TeamHubLocalComputer;
  onSelect: (computerId: string) => void;
}) {
  const t = useT();
  return (
    <ActionMenu
      buttonClassName="inline-flex h-7 max-w-52 shrink-0 items-center gap-1 rounded-full border border-border bg-card px-2.5 text-xs font-medium text-foreground transition-colors hover:bg-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
      items={computers.map((comp) => ({
        label: comp.display_name,
        icon:
          comp.computer_id === current.computer_id ? (
            <Icon icon={Tick02Icon} size={14} />
          ) : null,
        onSelect: () => onSelect(comp.computer_id),
      }))}
      label={t(pluginsMessages.computerLabel)}
      trigger={
        <>
          <span className="truncate">{current.display_name}</span>
          <Icon
            className="shrink-0 text-muted-foreground"
            icon={ArrowDown01Icon}
            size={16}
          />
        </>
      }
    />
  );
}

export function PluginsPage() {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const tenantId = requireRoomRouteParam(useParams().tenantId, "Tenant");
  const [searchParams, setSearchParams] = useSearchParams();
  const location = useLocation() as { state: { search?: string } | null };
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
  const [confirmComputerId, setConfirmComputerId] = useState<
    string | undefined
  >(undefined);
  const confirmUnverified =
    confirmComputerId !== undefined &&
    confirmComputerId === selectedComputer?.computer_id;

  const api = desktopPluginsApi();
  const local = Boolean(
    api && thisComputerId && selectedComputer?.computer_id === thisComputerId,
  );
  const hasMarket = local && !!api?.marketplace;

  const marketParam = hasMarket ? searchParams.get("marketplace") : null;
  const viewMarkets =
    hasMarket && !marketParam && searchParams.get("view") === "marketplaces";
  const inMarketplace = Boolean(marketParam || viewMarkets);
  const marketplacesNew = useFirstVisit(
    PLUGINS_MARKETPLACES_SEEN_STORAGE_KEY,
    inMarketplace,
  );
  const viewKey = marketParam
    ? `market:${marketParam}`
    : viewMarkets
      ? "markets"
      : "home";

  // The home page can hand its search over to the marketplaces.
  const initialSearch = location.state?.search ?? "";
  const [lastViewKey, setLastViewKey] = useState(viewKey);
  const [filter, setFilter] = useState<PluginFilter>("all");
  const [search, setSearch] = useState(initialSearch);
  if (viewKey !== lastViewKey) {
    setLastViewKey(viewKey);
    setFilter("all");
    setSearch(initialSearch);
  }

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

  const refreshInstalledPlugin = async (pluginId: string) => {
    if (!selectedComputer) return;
    const current = await desktopComputerApi()
      ?.getStatus()
      .catch(() => undefined);
    if (current?.computerId !== selectedComputer.computer_id) {
      setBannerError(t(pluginsMessages.refreshAfterInstall));
      return;
    }
    // Only expedite discovery. A failed inventory refresh cannot undo publication.
    await configureLocalComputerPlugin(
      client,
      tenantId,
      selectedComputer.computer_id,
      pluginId,
      {},
    ).catch(() => undefined);
  };

  const market = useMarketplace(
    local ? thisComputerId : undefined,
    api?.marketplace,
    inMarketplace,
    async (pluginId) => {
      await refreshInstalledPlugin(pluginId);
      await invalidateInventory();
    },
  );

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
      if (imported.pluginId) {
        await refreshInstalledPlugin(imported.pluginId);
        // A filter must not hide the plugin that was just imported.
        setFilter("all");
        setSearch("");
      }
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
      ) {
        await queryClient.invalidateQueries({
          queryKey: ["plugin-marketplaces", thisComputerId],
        });
      }
      if (!result) return invalidateInventory();
      await applyPluginConfigureView(queryClient, client, tenantId, result);
    },
    mutationFn: async ({
      plugin,
      action,
    }: {
      plugin: Pick<TeamHubLocalComputerPlugin, "id" | "fingerprint">;
      action:
        | "retryCredentials"
        | { enabled: boolean }
        | { uninstall: true }
        | { allow_unverified: boolean }
        | { authorize_connector: string }
        | { disconnect_connector: string };
    }) => {
      if (!selectedComputer) return;
      const configure = (update: TeamHubPluginConfigureRequest) =>
        configureLocalComputerPlugin(
          client,
          tenantId,
          selectedComputer.computer_id,
          plugin.id,
          { ...update, fingerprint: plugin.fingerprint },
        );
      if (action === "retryCredentials") {
        // A fingerprint-only refresh cannot enable a plugin or start sign-in.
        const result = await configure({});
        if (result.plugin.error_code === "PLUGIN_CREDENTIALS_LOCKED")
          throw new Error(t(pluginsMessages.unlockHint));
        // The same key protects other plugins. Refresh the Computer, even if this switch did not change.
        return;
      }
      const result = await configure(action);
      // Only a local stdio connector can continue from enable into sign-in.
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
          await configure({ authorize_connector: needed[0]!.id });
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
        <SettingsCard className="space-y-3 p-5" divided={false}>
          <div className="text-sm font-medium text-foreground">
            {t(pluginsMessages.noComputersTitle)}
          </div>
          <p className="text-xs text-muted-foreground">
            {t(pluginsMessages.noComputersDescription)}
          </p>
          <div>
            <Link
              className={buttonClassName({ size: "compact", tone: "subtle" })}
              onClick={blurPointerClick}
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
    selectedId &&
    (!requestedComputerId ||
      requestedComputerId === selectedComputer.computer_id)
      ? plugins?.find((item) => item.id === selectedId)
      : undefined;

  const retryCredentials = (plugin: TeamHubLocalComputerPlugin) =>
    configureMutation.mutate({ plugin, action: "retryCredentials" });

  const busy =
    configureMutation.isPending ||
    importMutation.isPending ||
    (market.mutation.isPending &&
      market.mutation.variables?.action === "install");

  const listSearch = new URLSearchParams(searchParams);
  listSearch.delete("plugin");
  const homeSearch = new URLSearchParams(listSearch);
  homeSearch.delete("marketplace");
  homeSearch.delete("view");
  const marketsSearch = withParams(homeSearch, { view: "marketplaces" });
  const marketSearch = (repo: string) =>
    withParams(homeSearch, { marketplace: repo });
  const detailSearch = (plugin: string) =>
    withParams(listSearch, { computer: selectedComputer.computer_id, plugin });

  const homeCrumb = {
    label: t(pluginsMessages.title),
    search: homeSearch.toString(),
  };
  const marketsCrumb = {
    label: t(pluginsMessages.markets),
    search: marketsSearch,
  };

  const openUnverifiedConfirm = () => {
    setBannerError(null);
    setConfirmComputerId(selectedComputer.computer_id);
  };

  const closeUnverifiedConfirm = () => {
    if (busy) return;
    setBannerError(null);
    setConfirmComputerId(undefined);
  };

  const isAllowingUnverified =
    configureMutation.isPending &&
    typeof configureMutation.variables?.action === "object" &&
    "allow_unverified" in configureMutation.variables.action;

  const handleTogglePlugin = (
    plugin: TeamHubLocalComputerPlugin,
    enabled: boolean,
  ) => {
    if (enabled && runtimeBlockedByPolicy(selectedComputer, plugin)) {
      openUnverifiedConfirm();
      return;
    }
    configureMutation.mutate({ plugin, action: { enabled } });
  };

  const setAllowUnverified = (allow_unverified: boolean) =>
    configureMutation.mutate(
      { plugin: { id: LOCAL_POLICY_PLUGIN_ID }, action: { allow_unverified } },
      { onSuccess: () => setConfirmComputerId(undefined) },
    );

  const notices = (
    <>
      {selectedComputer.upgrade_required ? (
        <FormFeedback tone="warning">{t(pluginsMessages.upgrade)}</FormFeedback>
      ) : !online ? (
        <FormFeedback tone="info">
          {t(pluginsMessages.offlineHint, {
            computer: selectedComputer.display_name,
          })}
        </FormFeedback>
      ) : null}
      {!confirmUnverified && bannerError ? (
        <FormFeedback tone="danger">{bannerError}</FormFeedback>
      ) : null}
    </>
  );

  const setupDialog = configureTarget ? (
    <ComputerPluginSetupDialog
      computer={selectedComputer}
      onClose={() => setConfigurePluginId(null)}
      plugin={configureTarget}
      tenantId={tenantId}
    />
  ) : null;

  const marketDialog = market.dialog ? (
    <MarketDialog
      disabled={!online || !plugins || busy}
      market={market}
      onAdded={(repo) => setSearchParams(marketSearch(repo))}
      onRemoved={(repo) => {
        if (repo === marketParam)
          setSearchParams(marketsSearch, { replace: true });
      }}
    />
  ) : null;

  const unverifiedModal = (
    <UnverifiedConfirmDialog
      disabled={!online || busy}
      error={confirmUnverified ? bannerError : null}
      loading={isAllowingUnverified}
      onClose={closeUnverifiedConfirm}
      onConfirm={() => setAllowUnverified(true)}
      open={confirmUnverified}
    />
  );

  if (detail) {
    const parents = [homeCrumb];
    if (inMarketplace) parents.push(marketsCrumb);
    if (marketParam)
      parents.push({
        label: marketDisplayName(
          market.state.sources.find((src) => src.repo === marketParam),
          marketParam,
          t,
        ),
        search: listSearch.toString(),
      });
    return (
      <SettingsPage>
        <Breadcrumbs current={detail.name} parents={parents} replace />
        <SettingsPageBody>
          {notices}
          {localExecutionBlocked(selectedComputer, detail) ? (
            <UnverifiedPolicyBanner
              disabled={!online || busy}
              onReview={openUnverifiedConfirm}
            />
          ) : null}
          <PluginDetails
            blocked={runtimeBlockedByPolicy(selectedComputer, detail)}
            computerId={selectedComputer.computer_id}
            disabled={!online || busy}
            key={[
              selectedComputer.computer_id,
              detail.id,
              detail.fingerprint,
            ].join(":")}
            onAuthorize={(id) =>
              configureMutation.mutate({
                plugin: detail,
                action: { authorize_connector: id },
              })
            }
            onConfigure={() => setConfigurePluginId(detail.id)}
            onDisconnect={(id) =>
              configureMutation.mutate({
                plugin: detail,
                action: { disconnect_connector: id },
              })
            }
            onRetryCredentials={retryCredentials}
            onToggle={(enabled) => handleTogglePlugin(detail, enabled)}
            onUninstall={() =>
              configureMutation.mutate(
                { plugin: detail, action: { uninstall: true } },
                {
                  onSuccess: () =>
                    setSearchParams(listSearch, { replace: true }),
                },
              )
            }
            online={online}
            plugin={detail}
            repository={
              hasMarket
                ? market.state.installed.find((p) => p.id === detail.id)?.repo
                : undefined
            }
          />
        </SettingsPageBody>
        {setupDialog}
        {unverifiedModal}
      </SettingsPage>
    );
  }

  if (inMarketplace) {
    const view = {
      market,
      notices,
      plugins: plugins ?? [],
      disabled: !online || !plugins || busy,
      search,
      onSearch: setSearch,
      detailSearch,
    };
    return (
      <SettingsPage>
        {marketParam ? (
          <MarketplaceView
            {...view}
            filter={filter}
            onFilter={setFilter}
            parents={[homeCrumb, marketsCrumb]}
            repo={marketParam}
          />
        ) : (
          <MarketplacesView
            {...view}
            marketSearch={marketSearch}
            parents={[homeCrumb]}
          />
        )}
        {marketDialog}
      </SettingsPage>
    );
  }

  const query = search.trim().toLowerCase();
  const allCatalogItems = hasMarket ? availablePlugins(market, "") : [];
  const filteredInstalled = plugins?.filter(
    (plugin) =>
      (filter === "all" ||
        resolvePluginCapabilities(plugin).includes(filter)) &&
      (!query ||
        [
          plugin.name,
          plugin.id,
          plugin.description,
          ...(plugin.channels?.map((c) => c.name) ?? []),
          ...(plugin.connectors?.map((c) => c.name) ?? []),
          ...(plugin.skills?.map((skill) => skill.name) ?? []),
        ].some((text) => text?.toLowerCase().includes(query))),
  );

  const toolbar = plugins?.length ? (
    <div className="flex items-center gap-2">
      <SearchBox
        onChange={setSearch}
        placeholder={t(pluginsMessages.search)}
        value={search}
      />
      <CategoryDropdown
        capabilities={plugins.map(resolvePluginCapabilities)}
        onChange={setFilter}
        value={filter}
      />
    </div>
  ) : null;

  const capabilityGroups =
    filter === "all"
      ? groupByCapability(filteredInstalled ?? [], resolvePluginCapabilities, t)
      : [];

  const installedContent = plugins ? (
    plugins.length === 0 ? (
      <SettingsCard className="px-4 py-8 text-center" divided={false}>
        <p className="text-sm text-muted-foreground">
          {t(pluginsMessages.emptyTitle)}
        </p>
        {hasMarket ? (
          <div className="mt-3 flex justify-center">
            <Link
              className={buttonClassName({ size: "compact", tone: "subtle" })}
              onClick={blurPointerClick}
              to={{ search: marketsSearch }}
            >
              <Icon icon={GridViewIcon} size={14} />
              {t(pluginsMessages.markets)}
            </Link>
          </div>
        ) : null}
      </SettingsCard>
    ) : filteredInstalled?.length ? (
      <TileGroups
        groups={
          // One group left by a search needs no heading.
          capabilityGroups.length > (query ? 1 : 0)
            ? capabilityGroups
            : [{ key: filter, items: filteredInstalled }]
        }
        renderTile={(plugin) => (
          <PluginRow
            blocked={runtimeBlockedByPolicy(selectedComputer, plugin)}
            disabled={!online || busy}
            key={plugin.id}
            onAuthorize={(id) =>
              configureMutation.mutate({
                plugin,
                action: { authorize_connector: id },
              })
            }
            onConfigure={() => setConfigurePluginId(plugin.id)}
            onRetryCredentials={retryCredentials}
            onToggle={(enabled) => handleTogglePlugin(plugin, enabled)}
            onUpdate={
              market.mutation.isPending
                ? undefined
                : updateAction(market, allCatalogItems, plugin.id)
            }
            online={online}
            plugin={plugin}
            search={detailSearch(plugin.id)}
          />
        )}
      />
    ) : (
      <SettingsCard
        className="px-4 py-8 text-center"
        divided={false}
        role="status"
      >
        <p className="text-sm text-muted-foreground">
          {query
            ? t(pluginsMessages.noResults)
            : t(pluginsMessages.emptyCategory, {
                category: t(pluginsMessages[filter]),
              })}
        </p>
        {query && hasMarket ? (
          <div className="mt-3 flex justify-center">
            <Link
              className={buttonClassName({ size: "compact", tone: "subtle" })}
              onClick={blurPointerClick}
              state={{ search: search.trim() }}
              to={{ search: marketsSearch }}
            >
              {t(pluginsMessages.searchInMarketplaces)}
            </Link>
          </div>
        ) : null}
      </SettingsCard>
    )
  ) : online ? (
    <SettingsCard divided={false}>
      <SettingRow label={t(pluginsMessages.inventoryUnavailable)}>
        <Button
          onClick={() => void invalidateInventory()}
          size="compact"
          tone="subtle"
        >
          {t(commonMessages.retry)}
        </Button>
      </SettingRow>
    </SettingsCard>
  ) : null;

  return (
    <SettingsPage>
      <SettingsPageHeader
        actions={
          <>
            {computers.length > 1 ? (
              <ComputerPillDropdown
                computers={computers}
                current={selectedComputer}
                onSelect={(nextId) => {
                  setConfigurePluginId(null);
                  setFilter("all");
                  setSearch("");
                  market.show();
                  setSearchParams(
                    withParams(homeSearch, { computer: nextId }),
                    {
                      replace: true,
                    },
                  );
                }}
              />
            ) : null}
            {hasMarket ? (
              <Link
                className={buttonClassName({ size: "compact", tone: "subtle" })}
                onClick={blurPointerClick}
                to={{ search: marketsSearch }}
              >
                <Icon icon={GridViewIcon} size={14} />
                <span>{t(pluginsMessages.markets)}</span>
                {marketplacesNew ? <NewBadge /> : null}
              </Link>
            ) : null}
            {hasMarket ? (
              <AddMenu
                disabled={!online || !plugins || busy}
                market={market}
                onImport={() => importMutation.mutate()}
              />
            ) : (
              <Hint
                align="end"
                focusable
                placement="bottom"
                text={
                  online && !local
                    ? t(pluginsMessages.desktopOnlyHint, {
                        computer: selectedComputer.display_name,
                      })
                    : undefined
                }
              >
                <Button
                  disabled={!online || !local || !plugins || busy}
                  loading={importMutation.isPending}
                  onClick={() => importMutation.mutate()}
                  size="compact"
                  tone="subtle"
                >
                  <Icon icon={Add01Icon} size={14} />
                  {t(
                    importMutation.isPending
                      ? pluginsMessages.importingPlugin
                      : pluginsMessages.importPlugin,
                  )}
                </Button>
              </Hint>
            )}
          </>
        }
        title={t(pluginsMessages.title)}
      />
      <SettingsPageBody tabs={toolbar}>
        {notices}
        {plugins?.some((plugin) =>
          localExecutionBlocked(selectedComputer, plugin),
        ) ? (
          <UnverifiedPolicyBanner
            disabled={!online || busy}
            onReview={openUnverifiedConfirm}
          />
        ) : null}
        {hasMarket && !market.dialog && market.error ? (
          <FormFeedback tone="danger">{market.error.message}</FormFeedback>
        ) : null}
        {hasMarket
          ? market.state.installed.map((p) => {
              const src = market.state.sources.find((s) => s.repo === p.repo);
              const withdrawn = src?.catalog?.withdrawn.find(
                (w) => w.id === p.id && w.versions.includes(p.version),
              );
              if (!withdrawn) return null;
              const displayName =
                plugins?.find((pl) => pl.id === p.id)?.name ??
                src?.catalog?.plugins.find((pl) => pl.id === p.id)?.name ??
                p.id;
              return (
                <FormFeedback key={p.id} tone="danger">
                  {displayName} {p.version} · {t(pluginsMessages.withdrawn)} ·{" "}
                  {withdrawn.reason}
                </FormFeedback>
              );
            })
          : null}
        {installedContent}
        {plugins && selectedComputer.allow_unverified_plugins ? (
          <SettingsCard>
            <SettingRow
              description={t(pluginsMessages.allowUnverifiedDescription)}
              label={t(pluginsMessages.allowUnverifiedTitle)}
            >
              <input
                aria-label={t(pluginsMessages.allowUnverifiedTitle)}
                checked
                className="agent-connector-switch"
                disabled={!online || busy}
                onChange={() => setAllowUnverified(false)}
                role="switch"
                type="checkbox"
              />
            </SettingRow>
          </SettingsCard>
        ) : null}
      </SettingsPageBody>
      {marketDialog}
      {setupDialog}
      {unverifiedModal}
    </SettingsPage>
  );
}
