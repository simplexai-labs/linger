import {
  Add01Icon,
  ArrowDown01Icon,
  ArrowRight01Icon,
  ArrowUpRight01Icon,
  Cancel01Icon,
  CheckmarkBadge02Icon,
  Delete02Icon,
  GridViewIcon,
  RefreshIcon,
  Search01Icon,
  Tick02Icon,
} from "@hugeicons/core-free-icons";
import { defaultMarketplace } from "@linger/service-kit/plugin-marketplace";
import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { Link, useParams, useSearchParams } from "react-router";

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
import { resolvePluginCapabilities } from "@/features/local-computer/local-plugin";
import { configureLocalComputerPlugin } from "@/features/local-computer/local-plugin-api";
import { ComputerPluginSetupDialog } from "@/features/local-computer/local-plugin-setup-dialog";
import { requireRoomRouteParam } from "@/features/rooms/room-route-params";
import {
  SettingRow,
  SettingsCard,
  SettingsPage,
  SettingsPageBody,
  SettingsPageHeader,
  settingsCardClassName,
} from "@/features/settings/settings-ui";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type {
  TeamHubLocalComputer,
  TeamHubLocalComputerPlugin,
  TeamHubPluginCapability,
  TeamHubPluginConfigureRequest,
} from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";
import { isImeComposition } from "@/lib/ime";

import {
  blurPointerClick,
  groupByCapability,
  PluginDetails,
  PluginRow,
} from "./installed-plugin";
import {
  AddMenu,
  availablePlugins,
  CatalogGrid,
  marketDisplayName,
  MarketDialog,
  MarketplaceEntryRow,
  updateAction,
  useMarketplace,
  type MarketApi,
} from "./marketplace";
import { connectorState } from "./plugin-status";
import {
  markPluginsEntrySeen,
  markPluginsMarketplacesSeen,
  usePluginsMarketplacesSeen,
} from "./plugins-new-badge";
import { pluginsMessages } from "./plugins.messages";
import {
  isUnverifiedBlocked,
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

const filters = ["all", "runtime", "connector", "skill", "channel"] as const;
type PluginFilter = "all" | TeamHubPluginCapability;

function countByCapability<T>(
  items: readonly T[] | undefined,
  getCapabilities: (item: T) => readonly TeamHubPluginCapability[],
): Record<PluginFilter, number> {
  const counts: Record<PluginFilter, number> = {
    all: items?.length ?? 0,
    runtime: 0,
    connector: 0,
    skill: 0,
    channel: 0,
  };
  if (!items) return counts;
  for (const item of items) {
    const capSet = new Set(getCapabilities(item));
    for (const cap of capSet) counts[cap] += 1;
  }
  return counts;
}

function SearchBox({
  value,
  onChange,
  placeholder,
  clearLabel,
}: {
  value: string;
  onChange: (value: string) => void;
  placeholder: string;
  clearLabel: string;
}) {
  return (
    <div className="relative min-w-0 flex-1">
      <Icon
        className="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground"
        icon={Search01Icon}
        size={14}
      />
      <input
        aria-label={placeholder}
        className={cn(
          "h-9 w-full rounded-md border border-border bg-card pl-9 text-sm text-foreground placeholder:text-app-placeholder focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
          value ? "pr-9" : "pr-3",
        )}
        data-plugins-search=""
        onChange={(event) => onChange(event.target.value)}
        onKeyDown={(event) => {
          if (isImeComposition(event)) return;
          if (event.key === "Escape" && value) {
            event.preventDefault();
            onChange("");
          }
        }}
        placeholder={placeholder}
        role="searchbox"
        type="text"
        value={value}
      />
      {value ? (
        <span className="absolute inset-y-0 right-1 flex items-center">
          <Button
            aria-label={clearLabel}
            data-plugins-clear-search=""
            onClick={() => onChange("")}
            size="compactIcon"
            tone="ghost"
          >
            <Icon icon={Cancel01Icon} size={16} />
          </Button>
        </span>
      ) : null}
    </div>
  );
}

function CategoryDropdown({
  value,
  onChange,
  counts,
}: {
  value: PluginFilter;
  onChange: (next: PluginFilter) => void;
  counts: Record<PluginFilter, number>;
}) {
  const t = useT();
  return (
    <ActionMenu
      buttonClassName="inline-flex h-9 shrink-0 items-center gap-1.5 rounded-md border border-border bg-card px-3 text-xs font-medium text-foreground transition-colors hover:bg-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
      items={filters.map((cat) => ({
        label: t(pluginsMessages[cat]),
        icon: value === cat ? <Icon icon={Tick02Icon} size={14} /> : null,
        trailing: (
          <span className="text-xs text-muted-foreground tabular-nums">
            {counts[cat] ?? 0}
          </span>
        ),
        onSelect: () => onChange(cat),
      }))}
      label={t(pluginsMessages.category)}
      trigger={
        <>
          <span data-plugins-category-label={value}>
            {t(pluginsMessages[value])}
          </span>
          <Icon
            className="text-muted-foreground"
            icon={ArrowDown01Icon}
            size={16}
          />
        </>
      }
    />
  );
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
  const marketplacesSeen = usePluginsMarketplacesSeen();
  const viewKey = marketParam
    ? `market:${marketParam}`
    : viewMarkets
      ? "markets"
      : "home";

  useEffect(() => {
    markPluginsEntrySeen();
  }, []);

  useEffect(() => {
    if (inMarketplace) {
      markPluginsMarketplacesSeen();
    }
  }, [inMarketplace]);

  const [lastViewKey, setLastViewKey] = useState(viewKey);
  const [filter, setFilter] = useState<PluginFilter>("all");
  const [search, setSearch] = useState(() =>
    marketParam ? (searchParams.get("q") ?? "") : "",
  );
  if (viewKey !== lastViewKey) {
    setLastViewKey(viewKey);
    setFilter("all");
    setSearch(marketParam ? (searchParams.get("q") ?? "") : "");
  }

  const hasQueryParam = searchParams.has("q");
  useEffect(() => {
    if (!hasQueryParam) return;
    setSearchParams(
      (prev) => {
        if (!prev.has("q")) return prev;
        const next = new URLSearchParams(prev);
        next.delete("q");
        return next;
      },
      { replace: true },
    );
  }, [hasQueryParam, setSearchParams]);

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
    Boolean(marketParam || viewMarkets),
    async (pluginId) => {
      await refreshInstalledPlugin(pluginId);
      await invalidateInventory();
    },
  );

  const openInstalled = ({ replace = false } = {}) => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.delete("marketplace");
        next.delete("plugin");
        next.delete("view");
        next.delete("q");
        return next;
      },
      { replace },
    );
  };

  const openMarketsView = ({ replace = false } = {}) => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.delete("marketplace");
        next.delete("plugin");
        next.delete("q");
        next.set("view", "marketplaces");
        return next;
      },
      { replace },
    );
  };

  const openMarketplace = (
    repo: string,
    { replace = false, query }: { replace?: boolean; query?: string } = {},
  ) => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.set("marketplace", repo);
        next.delete("plugin");
        next.delete("view");
        if (query) next.set("q", query);
        else next.delete("q");
        return next;
      },
      { replace },
    );
  };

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
        openInstalled();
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
  listSearch.delete("q");

  const homeSearch = new URLSearchParams(listSearch);
  homeSearch.delete("marketplace");
  homeSearch.delete("view");

  const makeDetailSearch = (pluginId: string) => {
    const sp = new URLSearchParams(listSearch);
    sp.set("computer", selectedComputer.computer_id);
    sp.set("plugin", pluginId);
    return sp.toString();
  };

  const makeMarketSearch = (repo: string) => {
    const sp = new URLSearchParams(homeSearch);
    sp.set("marketplace", repo);
    return sp.toString();
  };

  const makeMarketsViewSearch = () => {
    const sp = new URLSearchParams(homeSearch);
    sp.set("view", "marketplaces");
    return sp.toString();
  };

  const marketsEntrySearch = hasMarket ? makeMarketsViewSearch() : "";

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
    if (enabled && isUnverifiedBlocked(selectedComputer, plugin)) {
      openUnverifiedConfirm();
      return;
    }
    configureMutation.mutate({ plugin, action: { enabled } });
  };

  const handleAuthorizeConnector = (
    plugin: TeamHubLocalComputerPlugin,
    connectorId: string,
  ) => {
    if (isUnverifiedBlocked(selectedComputer, plugin)) {
      openUnverifiedConfirm();
      return;
    }
    configureMutation.mutate({
      plugin,
      action: { authorize_connector: connectorId },
    });
  };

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

  const unverifiedModal = (
    <UnverifiedConfirmDialog
      disabled={!online || busy}
      error={confirmUnverified ? bannerError : null}
      loading={isAllowingUnverified}
      onClose={closeUnverifiedConfirm}
      onConfirm={() =>
        configureMutation.mutate(
          {
            plugin: { id: LOCAL_POLICY_PLUGIN_ID },
            action: { allow_unverified: true },
          },
          { onSuccess: () => setConfirmComputerId(undefined) },
        )
      }
      open={confirmUnverified}
    />
  );

  if (detail) {
    const fromMarketSrc = marketParam
      ? market.state.sources.find((src) => src.repo === marketParam)
      : undefined;
    const fromMarketTitle = marketParam
      ? marketDisplayName(fromMarketSrc, marketParam, t)
      : null;
    const detailBlocked = isUnverifiedBlocked(selectedComputer, detail);
    return (
      <SettingsPage>
        <nav className="flex items-center gap-2 text-sm">
          <Link
            className="shrink-0 text-muted-foreground hover:text-foreground"
            onClick={blurPointerClick}
            replace
            to={{ search: homeSearch.toString() }}
          >
            {t(pluginsMessages.title)}
          </Link>
          {marketParam ? (
            <>
              <Icon
                className="shrink-0 text-muted-foreground"
                icon={ArrowRight01Icon}
                size={14}
              />
              <Link
                className="shrink-0 text-muted-foreground hover:text-foreground"
                onClick={blurPointerClick}
                replace
                to={{ search: makeMarketsViewSearch() }}
              >
                {t(pluginsMessages.markets)}
              </Link>
              <Icon
                className="shrink-0 text-muted-foreground"
                icon={ArrowRight01Icon}
                size={14}
              />
              <Link
                className="max-w-52 shrink-0 truncate text-muted-foreground hover:text-foreground"
                onClick={blurPointerClick}
                replace
                to={{ search: listSearch.toString() }}
              >
                {fromMarketTitle}
              </Link>
            </>
          ) : null}
          <Icon
            className="shrink-0 text-muted-foreground"
            icon={ArrowRight01Icon}
            size={14}
          />
          <span aria-current="page" className="truncate text-foreground">
            {detail.name}
          </span>
        </nav>
        <SettingsPageBody>
          {notices}
          {detailBlocked ? (
            <UnverifiedPolicyBanner
              disabled={!online || busy}
              onReview={openUnverifiedConfirm}
            />
          ) : null}
          <PluginDetails
            blocked={detailBlocked}
            computerId={selectedComputer.computer_id}
            disabled={!online || busy}
            key={[
              selectedComputer.computer_id,
              detail.id,
              detail.fingerprint,
            ].join(":")}
            onAuthorize={(id) => handleAuthorizeConnector(detail, id)}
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

  const query = search.trim().toLowerCase();

  if (viewMarkets) {
    return (
      <SettingsPage>
        <nav className="flex items-center gap-2 text-sm">
          <Link
            className="shrink-0 text-muted-foreground hover:text-foreground"
            onClick={blurPointerClick}
            to={{ search: homeSearch.toString() }}
          >
            {t(pluginsMessages.title)}
          </Link>
          <Icon
            className="shrink-0 text-muted-foreground"
            icon={ArrowRight01Icon}
            size={14}
          />
          <span aria-current="page" className="truncate text-foreground">
            {t(pluginsMessages.markets)}
          </span>
        </nav>
        <div className="mt-4">
          <SettingsPageHeader
            actions={
              <Button
                data-marketplace-add=""
                disabled={market.mutation.isPending}
                onClick={() => market.show({ kind: "add" })}
                size="compact"
                tone="subtle"
              >
                <Icon icon={Add01Icon} size={16} />
                {t(pluginsMessages.addMarket)}
              </Button>
            }
            title={t(pluginsMessages.markets)}
          />
        </div>
        <SettingsPageBody>
          {notices}
          {!market.dialog && market.error ? (
            <FormFeedback tone="danger">{market.error.message}</FormFeedback>
          ) : null}
          <ul
            aria-label={t(pluginsMessages.markets)}
            className={cn(settingsCardClassName, "overflow-hidden")}
            data-plugins-marketplaces-list=""
          >
            {market.state.sources.map((source) => (
              <MarketplaceEntryRow
                key={source.repo}
                market={market}
                search={makeMarketSearch(source.repo)}
                source={source}
              />
            ))}
          </ul>
        </SettingsPageBody>
        {market.dialog ? (
          <MarketDialog
            disabled={!online || !plugins || busy}
            market={market}
            onAdded={(repo) => openMarketplace(repo)}
          />
        ) : null}
        {setupDialog}
      </SettingsPage>
    );
  }

  if (marketParam) {
    const activeSource = market.state.sources.find(
      (src) => src.repo === marketParam,
    );
    const isOfficial = marketParam === defaultMarketplace;
    const activeTitle = marketDisplayName(activeSource, marketParam, t);
    const marketItems = availablePlugins(market, marketParam);
    const hasMultiCategory =
      groupByCapability(marketItems, (it) => it.plugin.capabilities).length > 1;
    const filteredMarket = marketItems.filter(
      ({ plugin: pl, repo: rp }) =>
        (filter === "all" || pl.capabilities.includes(filter)) &&
        (!query ||
          [pl.name, pl.id, pl.description, rp].some((val) =>
            val.toLowerCase().includes(query),
          )),
    );
    const marketCategoryCounts = countByCapability(
      marketItems,
      (it) => it.plugin.capabilities,
    );
    const vars = market.mutation.variables;
    const isRefreshingActive =
      market.mutation.isPending &&
      vars?.action === "refresh" &&
      (!vars.repo || vars.repo === marketParam);

    const marketToolbar = (
      <div className="flex items-center gap-2">
        <SearchBox
          clearLabel={t(pluginsMessages.clearSearch)}
          onChange={setSearch}
          placeholder={t(pluginsMessages.searchInMarket)}
          value={search}
        />
        <CategoryDropdown
          counts={marketCategoryCounts}
          onChange={setFilter}
          value={filter}
        />
      </div>
    );

    return (
      <SettingsPage>
        <nav className="flex items-center gap-2 text-sm">
          <Link
            className="shrink-0 text-muted-foreground hover:text-foreground"
            onClick={blurPointerClick}
            to={{ search: homeSearch.toString() }}
          >
            {t(pluginsMessages.title)}
          </Link>
          <Icon
            className="shrink-0 text-muted-foreground"
            icon={ArrowRight01Icon}
            size={14}
          />
          <Link
            className="shrink-0 text-muted-foreground hover:text-foreground"
            onClick={blurPointerClick}
            to={{ search: makeMarketsViewSearch() }}
          >
            {t(pluginsMessages.markets)}
          </Link>
          <Icon
            className="shrink-0 text-muted-foreground"
            icon={ArrowRight01Icon}
            size={14}
          />
          <span aria-current="page" className="truncate text-foreground">
            {activeTitle}
          </span>
        </nav>
        <div className="mt-4">
          <SettingsPageHeader
            actions={
              <>
                <Button
                  aria-label={t(pluginsMessages.refresh)}
                  data-marketplace-refresh={marketParam}
                  disabled={market.mutation.isPending}
                  onClick={() =>
                    market.mutation.mutate({
                      action: "refresh",
                      repo: marketParam,
                    })
                  }
                  size="compactIcon"
                  title={t(pluginsMessages.refresh)}
                  tone="ghost"
                >
                  <Icon
                    className={isRefreshingActive ? "animate-spin" : undefined}
                    icon={RefreshIcon}
                    size={16}
                  />
                </Button>
                <span
                  className="inline-flex"
                  data-marketplace-more-menu={marketParam}
                >
                  <ActionMenu
                    items={[
                      {
                        label: t(pluginsMessages.openOnGithub),
                        icon: <Icon icon={ArrowUpRight01Icon} size={14} />,
                        onSelect: () =>
                          window.open(
                            `https://github.com/${marketParam}`,
                            "_blank",
                            "noopener,noreferrer",
                          ),
                      },
                      ...(isOfficial
                        ? []
                        : [
                            {
                              label: t(pluginsMessages.removeMarket),
                              danger: true,
                              separatorBefore: true,
                              voiceRisk: "never" as const,
                              icon: <Icon icon={Delete02Icon} size={14} />,
                              disabled: market.mutation.isPending,
                              onSelect: () =>
                                market.show({
                                  kind: "remove",
                                  repo: marketParam,
                                }),
                            },
                          ]),
                    ]}
                    label={t(pluginsMessages.moreOptions)}
                  />
                </span>
              </>
            }
            title={
              isOfficial ? (
                <span className="inline-flex min-w-0 items-center gap-2">
                  <span className="truncate">{activeTitle}</span>
                  <span aria-hidden="true" className="inline-flex shrink-0">
                    <Icon
                      className="fill-app-info text-background"
                      icon={CheckmarkBadge02Icon}
                      size={14}
                    />
                  </span>
                </span>
              ) : (
                activeTitle
              )
            }
          />
        </div>
        <SettingsPageBody tabs={marketToolbar}>
          {notices}
          {!market.dialog && market.error ? (
            <FormFeedback tone="danger">{market.error.message}</FormFeedback>
          ) : null}
          <CatalogGrid
            category={filter}
            disabled={!online || !plugins || busy || market.mutation.isPending}
            items={filteredMarket}
            makeDetailSearch={makeDetailSearch}
            market={market}
            multiCategory={hasMultiCategory}
            plugins={plugins ?? []}
            query={query}
            repo={marketParam}
          />
        </SettingsPageBody>
        {market.dialog ? (
          <MarketDialog
            disabled={!online || !plugins || busy}
            market={market}
            onAdded={(repo) => openMarketplace(repo)}
            onRemoved={(removedRepo) => {
              if (removedRepo === marketParam) {
                openMarketsView({ replace: true });
              }
            }}
          />
        ) : null}
        {setupDialog}
      </SettingsPage>
    );
  }

  const allCatalogItems = hasMarket ? availablePlugins(market, "") : [];
  const showToolbar = Boolean(plugins?.length);
  const isFiltering = showToolbar && (Boolean(query) || filter !== "all");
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

  const categoryCounts = countByCapability(plugins, resolvePluginCapabilities);

  const toolbar = showToolbar ? (
    <div className="flex items-center gap-2" data-plugins-toolbar="">
      <SearchBox
        clearLabel={t(pluginsMessages.clearSearch)}
        onChange={setSearch}
        placeholder={t(pluginsMessages.search)}
        value={search}
      />
      <CategoryDropdown
        counts={categoryCounts}
        onChange={setFilter}
        value={filter}
      />
    </div>
  ) : null;

  const renderInstalledList = (
    list: readonly TeamHubLocalComputerPlugin[],
    ariaLabel: string | undefined,
    groupKey: string,
  ) => (
    <ul
      aria-label={ariaLabel}
      className="grid grid-cols-1 gap-6 gap-y-2 sm:grid-cols-2"
      data-plugin-group={groupKey}
    >
      {list.map((plugin) => (
        <PluginRow
          blocked={isUnverifiedBlocked(selectedComputer, plugin)}
          disabled={!online || busy}
          key={plugin.id}
          onAuthorize={(id) => handleAuthorizeConnector(plugin, id)}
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
          search={makeDetailSearch(plugin.id)}
        />
      ))}
    </ul>
  );

  const hasBlockedUnverified = Boolean(
    selectedComputer.allow_unverified_plugins === false &&
    plugins?.some((plugin) => isUnverifiedBlocked(selectedComputer, plugin)),
  );

  const rawInstalledGroups =
    filteredInstalled?.length && filter === "all"
      ? groupByCapability(filteredInstalled, resolvePluginCapabilities)
      : [];
  const installedGroups =
    rawInstalledGroups.length > (isFiltering ? 1 : 0)
      ? rawInstalledGroups
      : null;

  const installedContent = plugins ? (
    plugins.length === 0 ? (
      <SettingsCard
        className="px-4 py-8 text-center"
        data-plugins-empty=""
        divided={false}
      >
        <p className="text-sm text-muted-foreground">
          {t(pluginsMessages.emptyTitle)}
        </p>
        {hasMarket ? (
          <div className="mt-3 flex justify-center">
            <Link
              className={buttonClassName({ size: "compact", tone: "subtle" })}
              onClick={(event) => {
                blurPointerClick(event);
                markPluginsMarketplacesSeen();
              }}
              to={{ search: marketsEntrySearch }}
            >
              <Icon icon={GridViewIcon} size={14} />
              {t(pluginsMessages.markets)}
            </Link>
          </div>
        ) : null}
      </SettingsCard>
    ) : filteredInstalled?.length ? (
      <div className="space-y-7" data-plugins-installed-grid="">
        {installedGroups
          ? installedGroups.map((grp) => (
              <section
                aria-label={
                  grp.key === "other" ? undefined : t(pluginsMessages[grp.key])
                }
                key={grp.key}
              >
                {grp.key === "other" ? null : (
                  <h2 className="mb-2.5 px-4 text-sm font-medium text-muted-foreground">
                    {t(pluginsMessages[grp.key])}
                  </h2>
                )}
                {renderInstalledList(
                  grp.items,
                  grp.key === "other" ? undefined : t(pluginsMessages[grp.key]),
                  grp.key,
                )}
              </section>
            ))
          : renderInstalledList(
              filteredInstalled,
              filter !== "all" ? t(pluginsMessages[filter]) : undefined,
              filter,
            )}
      </div>
    ) : (
      <SettingsCard
        className="px-4 py-8 text-center"
        data-plugins-no-results=""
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
            <Button
              data-plugins-search-markets=""
              onClick={() =>
                openMarketplace(
                  market.state.sources[0]?.repo ?? defaultMarketplace,
                  { query: search.trim() },
                )
              }
              size="compact"
              tone="subtle"
            >
              {t(pluginsMessages.searchInMarketplaces)}
            </Button>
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
                    (prev) => {
                      const next = new URLSearchParams(prev);
                      next.set("computer", nextId);
                      next.delete("plugin");
                      next.delete("marketplace");
                      next.delete("view");
                      next.delete("q");
                      return next;
                    },
                    { replace: true },
                  );
                }}
              />
            ) : null}
            {hasMarket ? (
              <Link
                className={buttonClassName({ size: "compact", tone: "subtle" })}
                data-plugins-marketplaces-entry=""
                onClick={(event) => {
                  blurPointerClick(event);
                  markPluginsMarketplacesSeen();
                }}
                to={{ search: marketsEntrySearch }}
              >
                <Icon icon={GridViewIcon} size={14} />
                <span>{t(pluginsMessages.markets)}</span>
                {!marketplacesSeen ? (
                  <span
                    aria-hidden="true"
                    className="shrink-0 rounded-full bg-primary/10 px-1.5 py-0.5 text-2xs leading-none font-medium text-primary"
                    data-plugins-new-badge="marketplaces"
                  >
                    {t(pluginsMessages.newBadge)}
                  </span>
                ) : null}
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
        {hasBlockedUnverified ? (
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
      </SettingsPageBody>
      {hasMarket && market.dialog ? (
        <MarketDialog
          disabled={!online || !plugins || busy}
          market={market}
          onAdded={(repo) => openMarketplace(repo)}
        />
      ) : null}
      {setupDialog}
      {unverifiedModal}
    </SettingsPage>
  );
}
