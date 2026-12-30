import {
  Add01Icon,
  ArrowRight01Icon,
  ArrowUpRight01Icon,
  CheckmarkBadge02Icon,
  Delete02Icon,
  GithubIcon,
  Loading03Icon,
  RefreshIcon,
  Tick02Icon,
} from "@hugeicons/core-free-icons";
import {
  defaultMarketplace,
  type Marketplace,
} from "@linger/service-kit/plugin-marketplace";
import type { ReactNode } from "react";
import { Link } from "react-router";

import { ActionMenu } from "@/components/ui/action-menu";
import { Button } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { Hint } from "@/features/local-computer/computer-hint";
import {
  SettingsCard,
  settingsCardClassName,
  SettingsPageBody,
  SettingsPageHeader,
} from "@/features/settings/settings-ui";
import type { TeamHubLocalComputerPlugin } from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import {
  availablePlugins,
  installStatus,
  marketDisplayName,
  type Listing,
  type Market,
} from "./marketplace";
import { PluginIcon } from "./plugin-icon";
import {
  blurPointerClick,
  Breadcrumbs,
  CategoryDropdown,
  groupByCapability,
  SearchBox,
  TileGroups,
  type Crumb,
  type PluginFilter,
  type TileGroup,
} from "./plugin-list";
import { pluginsMessages as m } from "./plugins.messages";

interface MarketViewProps {
  market: Market;
  parents: readonly Crumb[];
  notices: ReactNode;
  plugins: readonly TeamHubLocalComputerPlugin[];
  disabled: boolean;
  search: string;
  onSearch: (search: string) => void;
  detailSearch: (pluginId: string) => string;
}

function matchesQuery({ plugin, repo }: Listing, query: string): boolean {
  return [plugin.name, plugin.id, plugin.description, repo].some((text) =>
    text.toLowerCase().includes(query),
  );
}

/** A catalog picks its own name, so only the built-in repository gets this. */
function OfficialMark() {
  const t = useT();
  return (
    <Hint className="shrink-0" floating text={t(m.official)}>
      <span aria-label={t(m.official)} className="inline-flex" role="img">
        <Icon
          className="fill-app-info text-background"
          icon={CheckmarkBadge02Icon}
          size={14}
        />
      </span>
    </Hint>
  );
}

function RefreshButton({ market, repo }: { market: Market; repo: string }) {
  const t = useT();
  const { isPending, mutate, variables } = market.mutation;
  const refreshing =
    isPending &&
    variables?.action === "refresh" &&
    (!variables.repo || variables.repo === repo);
  return (
    <Button
      aria-label={t(m.refresh)}
      className="text-muted-foreground hover:text-foreground"
      disabled={isPending}
      onClick={() => mutate({ action: "refresh", repo })}
      size="compactIcon"
      title={t(m.refresh)}
      tone="ghost"
    >
      <Icon
        className={refreshing ? "animate-spin" : undefined}
        icon={RefreshIcon}
        size={16}
      />
    </Button>
  );
}

function CatalogRow({
  item,
  status,
  localPlugin,
  detailSearch,
  installing,
  disabled,
  onReview,
}: {
  item: Listing;
  status: ReturnType<typeof installStatus>;
  localPlugin?: TeamHubLocalComputerPlugin;
  detailSearch: string;
  installing: boolean;
  disabled: boolean;
  onReview: () => void;
}) {
  const t = useT();
  const { icon, plugin } = item;
  const isInstalled = status === "installed";
  const canOpen = isInstalled && Boolean(localPlugin);
  const isUpdate = status === "update";
  const canInstall = status === "install";
  const canReview = canInstall || isUpdate;
  const desc = plugin.description.trim();

  const body = (
    <>
      <PluginIcon capabilities={plugin.capabilities} iconSvg={icon} />
      <span className="min-w-0 flex-1">
        <span className="block truncate text-sm font-medium text-foreground">
          {plugin.name}
        </span>
        {desc ? (
          <span className="mt-0.5 block truncate text-xs text-muted-foreground">
            {desc}
          </span>
        ) : null}
      </span>
    </>
  );

  const trigger = canOpen ? (
    <Link
      aria-description={desc}
      aria-label={plugin.name}
      className="flex min-w-0 flex-1 items-center gap-3 rounded-xl py-3 pl-4 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
      onClick={blurPointerClick}
      to={{ search: detailSearch }}
    >
      {body}
    </Link>
  ) : canReview ? (
    <button
      aria-label={plugin.name}
      className="flex min-w-0 flex-1 cursor-pointer items-center gap-3 rounded-xl py-3 pl-4 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
      onClick={onReview}
      type="button"
    >
      {body}
    </button>
  ) : (
    <div className="flex min-w-0 flex-1 items-center gap-3 py-3 pl-4">
      {body}
    </div>
  );

  return (
    <li
      className="group/row flex items-center gap-x-3 rounded-xl pr-4 transition-colors duration-150 hover:bg-accent motion-reduce:transition-none"
      data-catalog-row={plugin.id}
    >
      <Hint
        align="start"
        className="flex-1"
        floating
        fullWidth
        placement="bottom"
        text={desc}
      >
        {trigger}
      </Hint>
      <div className="flex shrink-0 items-center py-3">
        {installing ? (
          <span
            aria-label={t(commonMessages.loading)}
            className="flex size-7 items-center justify-center text-muted-foreground"
          >
            <Icon className="animate-spin" icon={Loading03Icon} size={14} />
          </span>
        ) : canInstall ? (
          <Button
            aria-label={t(m.installAction, { name: plugin.name })}
            data-catalog-install={plugin.id}
            disabled={disabled}
            onClick={onReview}
            size="compact"
            tone="secondary"
          >
            {t(m.install)}
          </Button>
        ) : isUpdate ? (
          <Button
            disabled={disabled}
            onClick={onReview}
            size="compact"
            tone="secondary"
          >
            {t(m.update)}
          </Button>
        ) : isInstalled ? (
          <span
            aria-label={t(m.installed)}
            className="flex size-7 items-center justify-center text-muted-foreground/70"
            data-catalog-installed={plugin.id}
            title={t(m.installed)}
          >
            <Icon icon={Tick02Icon} size={14} />
          </span>
        ) : (
          <span className="max-w-36 text-right text-xs text-muted-foreground">
            {t(m[status])}
          </span>
        )}
      </div>
    </li>
  );
}

function CatalogGrid({
  market,
  sources,
  groups,
  plugins,
  disabled,
  empty,
  detailSearch,
}: Pick<MarketViewProps, "market" | "plugins" | "disabled" | "detailSearch"> & {
  /** The marketplaces the groups come from. */
  sources: readonly Marketplace[];
  groups: readonly TileGroup<Listing>[];
  empty: string;
}) {
  const t = useT();
  const { state, show, mutation, error, dialog } = market;
  const installing =
    mutation.isPending && mutation.variables?.action === "install"
      ? mutation.variables
      : undefined;
  return (
    <>
      {!dialog && error ? (
        <FormFeedback tone="danger">{error.message}</FormFeedback>
      ) : null}
      {sources
        .filter((source) => source.failed)
        .map(({ repo, catalog }) => (
          <FormFeedback key={repo} tone="warning">
            {repo} · {t(catalog ? m.offlineCache : m.noCatalog)}
          </FormFeedback>
        ))}
      {groups.length ? (
        <TileGroups
          groups={groups}
          renderTile={(item) => {
            const localPlugin = plugins.find((p) => p.id === item.plugin.id);
            return (
              <CatalogRow
                detailSearch={localPlugin ? detailSearch(localPlugin.id) : ""}
                disabled={disabled || mutation.isPending}
                installing={
                  installing?.repo === item.repo &&
                  installing.id === item.plugin.id
                }
                item={item}
                key={`${item.repo}/${item.plugin.id}`}
                localPlugin={localPlugin}
                onReview={() => show({ kind: "review", ...item })}
                status={installStatus(item, state, Boolean(localPlugin))}
              />
            );
          }}
        />
      ) : (
        <SettingsCard
          className="px-4 py-8 text-center text-sm text-muted-foreground"
          divided={false}
          role="status"
        >
          {mutation.isPending ? t(commonMessages.loading) : empty}
        </SettingsCard>
      )}
    </>
  );
}

function MarketplaceEntryRow({
  source,
  market,
  search,
}: {
  source: Marketplace;
  market: Market;
  search: string;
}) {
  const t = useT();
  const { repo, catalog, failed } = source;
  const isOfficial = repo === defaultMarketplace;
  const title = marketDisplayName(source, repo);
  const countText = catalog
    ? t(m.count, { count: catalog.plugins.length })
    : undefined;
  const failure = failed
    ? t(catalog ? m.offlineCache : m.noCatalog)
    : undefined;
  return (
    <li
      className="group/row flex min-h-14 items-center gap-3 pr-4 transition-colors duration-150 hover:bg-muted/45 motion-reduce:transition-none"
      data-marketplace-row={repo}
    >
      <Link
        aria-description={[isOfficial && t(m.official), countText, failure]
          .filter(Boolean)
          .join(" · ")}
        aria-label={title}
        className="flex min-w-0 flex-1 items-center gap-3 rounded-lg py-2.5 pl-4 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
        onClick={blurPointerClick}
        to={{ search }}
      >
        {isOfficial ? (
          <img alt="" className="size-9 shrink-0" src="/favicon.svg" />
        ) : (
          <span className="flex size-9 shrink-0 items-center justify-center rounded-xl bg-muted/55 text-foreground">
            <Icon icon={GithubIcon} size={16} />
          </span>
        )}
        <span className="min-w-0 flex-1">
          <span className="flex items-center gap-1">
            <span className="truncate text-sm font-medium text-foreground">
              {title}
            </span>
            {isOfficial ? <OfficialMark /> : null}
          </span>
          {countText ? (
            <span className="mt-0.5 block truncate text-xs text-muted-foreground">
              {countText}
            </span>
          ) : null}
          {failure ? (
            <span className="mt-0.5 block text-xs text-app-danger">
              {failure}
            </span>
          ) : null}
        </span>
      </Link>
      <div className="flex shrink-0 items-center gap-0.5 py-2.5">
        <RefreshButton market={market} repo={repo} />
        {isOfficial ? null : (
          <Button
            aria-label={t(m.removeMarket)}
            className="text-muted-foreground hover:text-app-danger"
            data-marketplace-remove={repo}
            data-voice-risk="never"
            disabled={market.mutation.isPending}
            onClick={() => market.show({ kind: "remove", repo })}
            size="compactIcon"
            title={t(m.removeMarket)}
            tone="ghost"
          >
            <Icon icon={Delete02Icon} size={16} />
          </Button>
        )}
      </div>
      <Icon
        aria-hidden="true"
        className="pointer-events-none shrink-0 text-muted-foreground/45 transition-transform duration-150 group-hover/row:translate-x-0.5 group-hover/row:text-muted-foreground motion-reduce:transition-none"
        icon={ArrowRight01Icon}
        size={14}
      />
    </li>
  );
}

/** Every marketplace, or the plugins of all of them that match a search. */
export function MarketplacesView({
  market,
  parents,
  notices,
  plugins,
  disabled,
  search,
  onSearch,
  detailSearch,
  marketSearch,
}: MarketViewProps & { marketSearch: (repo: string) => string }) {
  const t = useT();
  const { sources } = market.state;
  const query = search.trim().toLowerCase();
  return (
    <>
      <Breadcrumbs current={t(m.markets)} parents={parents} />
      <div className="mt-4">
        <SettingsPageHeader
          actions={
            <Button
              disabled={market.mutation.isPending}
              onClick={() => market.show({ kind: "add" })}
              size="compact"
              tone="subtle"
            >
              <Icon icon={Add01Icon} size={16} />
              {t(m.addMarket)}
            </Button>
          }
          title={t(m.markets)}
        />
      </div>
      <SettingsPageBody
        tabs={
          <SearchBox
            onChange={onSearch}
            placeholder={t(m.search)}
            value={search}
          />
        }
      >
        {notices}
        {query ? (
          <CatalogGrid
            detailSearch={detailSearch}
            disabled={disabled}
            empty={t(m.noResults)}
            groups={sources
              // A catalog picks its own name, so results name the repository.
              .map(({ repo }) => ({
                key: repo,
                title: repo,
                items: availablePlugins(market, repo).filter((item) =>
                  matchesQuery(item, query),
                ),
              }))
              .filter((group) => group.items.length)}
            market={market}
            plugins={plugins}
            sources={sources}
          />
        ) : (
          <>
            {!market.dialog && market.error ? (
              <FormFeedback tone="danger">{market.error.message}</FormFeedback>
            ) : null}
            <ul
              aria-label={t(m.markets)}
              className={cn(settingsCardClassName, "overflow-hidden")}
            >
              {sources.map((source) => (
                <MarketplaceEntryRow
                  key={source.repo}
                  market={market}
                  search={marketSearch(source.repo)}
                  source={source}
                />
              ))}
            </ul>
          </>
        )}
      </SettingsPageBody>
    </>
  );
}

export function MarketplaceView({
  market,
  repo,
  parents,
  notices,
  plugins,
  disabled,
  search,
  onSearch,
  filter,
  onFilter,
  detailSearch,
}: MarketViewProps & {
  repo: string;
  filter: PluginFilter;
  onFilter: (filter: PluginFilter) => void;
}) {
  const t = useT();
  const sources = market.state.sources.filter((s) => s.repo === repo);
  const isOfficial = repo === defaultMarketplace;
  const title = marketDisplayName(sources[0], repo);
  const listings = availablePlugins(market, repo);
  const query = search.trim().toLowerCase();
  const items = listings.filter(
    (item) =>
      (filter === "all" || item.plugin.capabilities.includes(filter)) &&
      matchesQuery(item, query),
  );
  const byCapability = (list: readonly Listing[]) =>
    groupByCapability(list, (item) => item.plugin.capabilities, t);
  return (
    <>
      <Breadcrumbs current={title} parents={parents} />
      <div className="mt-4">
        <SettingsPageHeader
          actions={
            <>
              <RefreshButton market={market} repo={repo} />
              <ActionMenu
                items={[
                  {
                    label: t(m.openOnGithub),
                    icon: <Icon icon={ArrowUpRight01Icon} size={14} />,
                    onSelect: () =>
                      window.open(
                        `https://github.com/${repo}`,
                        "_blank",
                        "noopener,noreferrer",
                      ),
                  },
                  ...(isOfficial
                    ? []
                    : [
                        {
                          label: t(m.removeMarket),
                          danger: true,
                          separatorBefore: true,
                          voiceRisk: "never" as const,
                          icon: <Icon icon={Delete02Icon} size={14} />,
                          disabled: market.mutation.isPending,
                          onSelect: () => market.show({ kind: "remove", repo }),
                        },
                      ]),
                ]}
                label={t(m.moreOptions)}
              />
            </>
          }
          title={
            isOfficial ? (
              <span className="inline-flex min-w-0 items-center gap-2">
                <span className="truncate">{title}</span>
                <OfficialMark />
              </span>
            ) : (
              title
            )
          }
        />
      </div>
      <SettingsPageBody
        tabs={
          <div className="flex items-center gap-2">
            <SearchBox
              onChange={onSearch}
              placeholder={t(m.searchInMarket)}
              value={search}
            />
            <CategoryDropdown
              capabilities={listings.map((item) => item.plugin.capabilities)}
              onChange={onFilter}
              value={filter}
            />
          </div>
        }
      >
        {notices}
        <CatalogGrid
          detailSearch={detailSearch}
          disabled={disabled}
          empty={
            query
              ? t(m.noResults)
              : filter !== "all"
                ? t(m.emptyCatalogCategory, { category: t(m[filter]) })
                : t(sources[0]?.catalog ? m.emptyCatalog : m.noCatalog)
          }
          groups={
            filter === "all" && byCapability(listings).length > 1
              ? byCapability(items)
              : items.length
                ? [{ key: filter, items }]
                : []
          }
          market={market}
          plugins={plugins}
          sources={sources}
        />
      </SettingsPageBody>
    </>
  );
}
