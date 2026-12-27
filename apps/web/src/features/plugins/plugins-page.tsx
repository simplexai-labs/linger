import {
  Add01Icon,
  ArrowRight01Icon,
  Search01Icon,
} from "@hugeicons/core-free-icons";
import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query";
import { useState } from "react";
import { Link, useParams, useSearchParams } from "react-router";

import { Button } from "@/components/ui/button";
import { SegmentedTabs } from "@/components/ui/segmented-tabs";
import {
  SettingsCard,
  SettingsPage,
  SettingsPageHeader,
  SettingsPageBody,
  SettingRow,
} from "@/features/settings/settings-ui";
import { Icon } from "@/components/ui/icon";
import { configureLocalComputerPlugin } from "@/features/local-computer/local-plugin-api";
import { Hint } from "@/features/local-computer/computer-hint";
import {
  resolvePluginCapabilities,
  runtimeBlockedByPolicy,
} from "@/features/local-computer/local-plugin";
import { ComputerPluginSetupDialog } from "@/features/local-computer/local-plugin-setup-dialog";
import { computersMessages } from "@/features/local-computer/computers.messages";
import {
  desktopComputerApi,
  useDesktopComputer,
} from "@/features/local-computer/desktop-computer";
import {
  localComputersQueryKey,
  localComputersQueryOptions,
} from "@/features/local-computer/local-computer-queries";
import { requireRoomRouteParam } from "@/features/rooms/room-route-params";
import { useTeamHubRuntime } from "@/features/teamhub/teamhub-runtime";
import type {
  TeamHubLocalComputerPlugin,
  TeamHubPluginCapability,
  TeamHubPluginConfigureRequest,
} from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";

import {
  availablePlugins,
  updateAction,
  MarketActions,
  MarketDialog,
  MarketplaceRows,
  CatalogRows,
  useMarketplace,
  type MarketApi,
} from "./marketplace";
import { PluginDetails, PluginRow } from "./installed-plugin";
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

const filters = ["all", "runtime", "connector", "skill", "channel"] as const;
type PluginFilter = "all" | "markets" | TeamHubPluginCapability;

export function PluginsPage() {
  const t = useT();
  const { client } = useTeamHubRuntime();
  const queryClient = useQueryClient();
  const tenantId = requireRoomRouteParam(useParams().tenantId, "Tenant");
  const [searchParams, setSearchParams] = useSearchParams();
  const [browsing, setBrowsing] = useState(false);
  const [filter, setFilter] = useState<PluginFilter>("all");
  const [search, setSearch] = useState("");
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
    // Only expedite discovery. A failed inventory refresh cannot undo publication.
    await configureLocalComputerPlugin(
      client,
      tenantId,
      selectedComputer.computer_id,
      pluginId,
      {},
    ).catch(() => undefined);
    setBrowsing(false);
    setSearch("");
    setFilter("all");
  };
  const market = useMarketplace(
    local ? thisComputerId : undefined,
    api?.marketplace,
    async (id) => {
      await installed(id);
      await invalidateInventory();
    },
  );
  const catalog = hasMarket && browsing;
  const markets = hasMarket && filter === "markets";
  const browse = (repo: string) => {
    market.setSource(repo);
    setBrowsing(true);
    setFilter("all");
    setSearch("");
    market.open();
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
      const current = await desktopComputerApi()?.getStatus();
      if (current?.computerId !== selectedComputer.computer_id)
        throw new Error(
          t(pluginsMessages.desktopOnlyHint, {
            computer: selectedComputer.display_name,
          }),
        );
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
      // The Computer answers before its inventory event. An immediate GET
      // can undo the confirmed switch until the event arrives.
      const { queryKey } = localComputersQueryOptions(client, tenantId);
      await queryClient.cancelQueries({ queryKey });
      queryClient.setQueryData(queryKey, (page) => {
        if (!page) return page;
        const { plugin, allow_unverified } = result;
        const items = page.items.map((item) => {
          if (item.computer_id !== result.computer_id) return item;
          const computer =
            allow_unverified === undefined
              ? item
              : { ...item, allow_unverified_plugins: allow_unverified };
          const plugins = computer.local_plugins;
          const changed = plugins?.find(
            (item) =>
              item.id === plugin.id && item.fingerprint === plugin.fingerprint,
          );
          if (!plugins || !changed || changed.enabled === plugin.enabled)
            return computer;
          return {
            ...computer,
            local_plugins: plugins.map((item) =>
              item === changed ? plugin : item,
            ),
          };
        });
        return { ...page, items };
      });
      await queryClient.invalidateQueries({ queryKey, refetchType: "none" });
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
        <SettingsCard className="p-5 space-y-3">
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

  const query = search.trim().toLowerCase();
  const entries = hasMarket
    ? availablePlugins(market, catalog ? market.source : "")
    : [];
  const listings = entries.filter(
    ({ plugin, repo }) =>
      (filter === "all" ||
        (filter !== "markets" && plugin.capabilities.includes(filter))) &&
      [plugin.name, plugin.id, plugin.description, repo].some((s) =>
        s.toLowerCase().includes(query),
      ),
  );
  const tabs: PluginFilter[] =
    hasMarket && !catalog ? [...filters, "markets"] : [...filters];
  const matches = plugins?.filter(
    (plugin) =>
      (filter === "all" ||
        (filter !== "markets" &&
          resolvePluginCapabilities(plugin).includes(filter))) &&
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

  return (
    <SettingsPage>
      <SettingsPageHeader
        title={t(catalog ? pluginsMessages.catalog : pluginsMessages.title)}
        actions={
          <>
            {computers.length > 1 ? (
              <select
                aria-label={t(pluginsMessages.computerLabel)}
                className="h-8 rounded-md border border-border bg-background px-2.5 text-xs text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                onChange={(event) => {
                  setConfigurePluginId(null);
                  setBrowsing(false);
                  setFilter("all");
                  setSearch("");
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
                  <option
                    key={computer.computer_id}
                    value={computer.computer_id}
                  >
                    {computer.display_name}
                  </option>
                ))}
              </select>
            ) : null}
            {hasMarket ? (
              <MarketActions
                market={market}
                browsing={catalog}
                toggle={() => {
                  if (!catalog) browse("");
                  else {
                    setBrowsing(false);
                    setFilter("all");
                    setSearch("");
                  }
                }}
                disabled={!online || !plugins || busy}
                onImport={() => importMutation.mutate()}
              />
            ) : (
              <Hint
                align="end"
                placement="bottom"
                focusable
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
                  tone="primary"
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
      />
      <p className="mt-1 text-sm text-muted-foreground">
        {t(pluginsMessages.subtitle)}
      </p>
      <SettingsPageBody
        tabs={
          plugins?.length || hasMarket ? (
            <div className="flex flex-wrap items-center justify-between gap-3">
              <SegmentedTabs<PluginFilter>
                className="flex-wrap"
                items={tabs.map((id) => ({
                  id,
                  label: (
                    <>
                      {t(pluginsMessages[id])}
                      <span className="text-muted-foreground tabular-nums">
                        {id === "markets"
                          ? market.state.sources.length
                          : catalog
                            ? entries.filter(
                                (e) =>
                                  id === "all" ||
                                  e.plugin.capabilities.includes(id),
                              ).length
                            : (plugins?.filter(
                                (p) =>
                                  id === "all" ||
                                  resolvePluginCapabilities(p).includes(id),
                              ).length ?? 0)}
                      </span>
                    </>
                  ),
                }))}
                label={t(pluginsMessages.category)}
                onChange={(id) => {
                  if (id === "markets") market.open();
                  if (id === "markets" || markets) setSearch("");
                  setFilter(id);
                }}
                value={filter}
              />
              <div className="flex flex-wrap items-center gap-2">
                {catalog ? (
                  <select
                    aria-label={t(pluginsMessages.source)}
                    className="h-8 max-w-56 rounded-lg border border-border bg-background px-2 text-xs"
                    value={market.source}
                    onChange={(ev) => market.setSource(ev.target.value)}
                  >
                    <option value="">{t(pluginsMessages.allSources)}</option>
                    {market.state.sources.map((s) => (
                      <option value={s.repo} key={s.repo}>
                        {s.repo}
                      </option>
                    ))}
                  </select>
                ) : null}
                <label className="relative w-full sm:w-48">
                  <Icon
                    icon={Search01Icon}
                    className="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground"
                    size={14}
                  />
                  <input
                    className="h-8 w-full rounded-lg border border-border bg-background pr-3 pl-9 text-sm placeholder:text-app-placeholder focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                    type="search"
                    aria-label={t(
                      markets
                        ? pluginsMessages.searchMarket
                        : pluginsMessages.search,
                    )}
                    placeholder={t(
                      markets
                        ? pluginsMessages.searchMarket
                        : pluginsMessages.search,
                    )}
                    value={search}
                    onChange={(event) => setSearch(event.target.value)}
                  />
                </label>
              </div>
            </div>
          ) : null
        }
      >
        {notices}
        {hasMarket && !market.dialog && market.error ? (
          <p role="alert" className="text-xs text-app-danger">
            {market.error.message}
          </p>
        ) : null}
        {hasMarket
          ? market.state.installed.map((p) => {
              const withdrawn = market.state.sources
                .find((s) => s.repo === p.repo)
                ?.catalog?.withdrawn.find(
                  (w) => w.id === p.id && w.versions.includes(p.version),
                );
              return withdrawn ? (
                <p role="alert" className="text-xs text-app-danger" key={p.id}>
                  {p.id} {p.version} · {t(pluginsMessages.withdrawn)} ·{" "}
                  {withdrawn.reason}
                </p>
              ) : null;
            })
          : null}
        {markets ? (
          <MarketplaceRows market={market} query={query} onBrowse={browse} />
        ) : catalog ? (
          <CatalogRows
            market={market}
            items={listings}
            plugins={plugins ?? []}
            filtered={!!query || filter !== "all"}
            disabled={!online || !plugins || busy || market.mutation.isPending}
          />
        ) : !plugins ? (
          online ? (
            <SettingRow label={t(pluginsMessages.inventoryUnavailable)}>
              <Button size="compact" onClick={() => void invalidateInventory()}>
                {t(commonMessages.retry)}
              </Button>
            </SettingRow>
          ) : null
        ) : plugins.length === 0 ? (
          <SettingsCard className="space-y-1 px-4 py-5">
            <div className="text-sm font-medium text-foreground">
              {t(pluginsMessages.emptyTitle)}
            </div>
            <p className="text-xs text-muted-foreground">
              {t(
                hasMarket
                  ? pluginsMessages.marketEmptyDescription
                  : pluginsMessages.emptyDescription,
              )}
            </p>
          </SettingsCard>
        ) : !matches?.length ? (
          <p
            role="status"
            className="py-8 text-center text-sm text-muted-foreground"
          >
            {t(pluginsMessages.noResults)}
          </p>
        ) : (
          <ul className="divide-y divide-border">
            {matches.map((plugin) => {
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
                      : updateAction(market, entries, plugin.id)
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
                      runtimeBlockedByPolicy(selectedComputer, plugin)
                    ) {
                      setBannerError(t(computersMessages.acpExecutionBlocked));
                      return;
                    }
                    configureMutation.mutate({ plugin, action: { enabled } });
                  }}
                />
              );
            })}
          </ul>
        )}
        {!catalog &&
        !markets &&
        plugins &&
        selectedComputer.allow_unverified_plugins !== undefined ? (
          <SettingsCard>
            <SettingRow
              label={t(pluginsMessages.allowUnverifiedTitle)}
              description={t(pluginsMessages.allowUnverifiedDescription)}
            >
              <input
                aria-label={t(pluginsMessages.allowUnverifiedTitle)}
                checked={selectedComputer.allow_unverified_plugins}
                className="agent-connector-switch mt-0.5 shrink-0"
                disabled={!online || busy}
                onChange={(event) =>
                  configureMutation.mutate({
                    plugin: { id: LOCAL_POLICY_PLUGIN_ID },
                    action: { allow_unverified: event.target.checked },
                  })
                }
                role="switch"
                type="checkbox"
              />
            </SettingRow>
          </SettingsCard>
        ) : null}
      </SettingsPageBody>
      {hasMarket && market.dialog ? (
        <MarketDialog
          market={market}
          disabled={!online || !plugins || busy}
          onAdded={() => {
            setBrowsing(false);
            setFilter("markets");
            setSearch("");
          }}
        />
      ) : null}
      {setupDialog}
    </SettingsPage>
  );
}
