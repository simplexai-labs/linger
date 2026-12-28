import {
  Add01Icon,
  ArrowDown01Icon,
  CheckmarkBadge02Icon,
  Delete02Icon,
  GithubIcon,
  FolderOpenIcon,
} from "@hugeicons/core-free-icons";
import {
  defaultMarketplace,
  githubRepository,
  newerVersion,
  type Marketplace,
  type CatalogPlugin,
  type MarketplaceRequest,
  type MarketplaceResult,
  type MarketplaceState,
  type PackageReview,
  type PackageReceipt,
} from "@linger/service-kit/plugin-marketplace";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";

import { ActionMenu } from "@/components/ui/action-menu";
import { Button, buttonClassName } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { Hint } from "@/features/local-computer/computer-hint";
import type { TeamHubLocalComputerPlugin } from "@/features/teamhub/teamhub-types";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";
import { PluginIcon } from "./plugin-icon";
import { pluginsMessages as m } from "./plugins.messages";

export type MarketApi = (
  computerId: string,
  request: MarketplaceRequest,
) => Promise<MarketplaceResult>;
const initial: MarketplaceState = {
  sources: [{ repo: defaultMarketplace }],
  installed: [],
  platform: "",
};

interface Listing {
  plugin: CatalogPlugin;
  repo: string;
  release: string;
  icon?: string;
  previous?: PackageReceipt;
}

export function useMarketplace(
  id: string | undefined,
  api: MarketApi | undefined,
  onInstalled: (id: string) => Promise<void>,
) {
  const t = useT();
  const client = useQueryClient();
  const key = ["plugin-marketplaces", id] as const;
  const [dialog, setDialog] = useState<
    | { kind: "add" }
    | { kind: "remove"; repo: string }
    | ({ kind: "review" } & Listing)
  >();
  const [source, setSource] = useState("");
  const run = async (input: MarketplaceRequest) => {
    if (!id || !api) throw new Error(t(m.failed));
    const result = await api(id, input);
    if (!result.ok)
      throw new Error(
        result.message ||
          t(
            m[
              result.error === "unavailable"
                ? "marketUnavailable"
                : result.error
            ],
          ),
      );
    return result;
  };
  const query = useQuery({
    queryKey: key,
    enabled: !!api && !!id,
    queryFn: async () => {
      const result = await run({ action: "list" });
      if (!("state" in result)) throw new Error(t(m.failed));
      return result.state;
    },
    retry: false,
  });
  const state = query.data ?? initial;
  const mutation = useMutation({
    mutationFn: run,
    onMutate: () => key,
    // The Computer can enroll again meanwhile. File the answer under the one
    // that was asked, but always finish the dialog and report the installation.
    onSuccess: async (data, cmd, asked) => {
      if ("state" in data) client.setQueryData(asked, data.state);
      else {
        // Keep the confirmed receipt even when the subsequent list fails.
        client.setQueryData<MarketplaceState>(
          asked,
          (old) =>
            old && {
              ...old,
              installed: [
                ...old.installed.filter((p) => p.id !== data.published.id),
                data.published,
              ],
            },
        );
      }
      setDialog(undefined);
      if (cmd.action === "remove" && source === cmd.repo) setSource("");
      if (cmd.action === "install") {
        await Promise.all([
          client.invalidateQueries({ queryKey: key }),
          onInstalled(cmd.id),
        ]);
      }
    },
    onError: () => void client.invalidateQueries({ queryKey: key }),
  });
  function show(next?: typeof dialog) {
    if (mutation.isPending) return;
    mutation.reset();
    setDialog(next);
  }
  // Opening the settings page alone must not contact any GitHub repository.
  const opened = useRef<string | undefined>(undefined);
  function open() {
    if (!id || opened.current === id || mutation.isPending) return;
    opened.current = id;
    mutation.mutate({ action: "refresh" });
  }
  const refreshFailed =
    query.error && mutation.data && "published" in mutation.data;
  return {
    state,
    source,
    setSource,
    dialog,
    show,
    open,
    mutation,
    error:
      mutation.error ??
      (refreshFailed ? new Error(t(m.refreshAfterInstall)) : query.error),
  };
}

type Market = ReturnType<typeof useMarketplace>;

export function MarketActions({
  market,
  disabled,
  onImport,
  browsing,
  toggle,
}: {
  market: Market;
  disabled: boolean;
  onImport: () => void;
  browsing: boolean;
  toggle: () => void;
}) {
  const t = useT();
  return (
    <>
      <Button onClick={toggle} size="compact">
        {t(browsing ? m.installed : m.browse)}
      </Button>
      <ActionMenu
        label={t(m.add)}
        buttonClassName={buttonClassName({ size: "compact", tone: "primary" })}
        trigger={
          <>
            {t(m.add)}
            <Icon icon={ArrowDown01Icon} size={14} />
          </>
        }
        items={[
          {
            label: t(m.addMarket),
            icon: <Icon icon={Add01Icon} size={16} />,
            disabled: market.mutation.isPending,
            onSelect: () => market.show({ kind: "add" }),
          },
          {
            label: t(m.localZip),
            voiceRisk: "never",
            icon: <Icon icon={FolderOpenIcon} size={16} />,
            disabled,
            onSelect: onImport,
          },
        ]}
      />
    </>
  );
}

function addedRequirements(
  plugin: CatalogPlugin,
  prior?: PackageReview,
): PackageReview {
  if (!prior) return plugin;
  return {
    capabilities: plugin.capabilities.filter(
      (c) => !prior.capabilities.includes(c),
    ),
    requirements: plugin.requirements.filter(
      (r) => !prior.requirements.includes(r),
    ),
    npm_packages: plugin.npm_packages.filter(
      (p) => !prior.npm_packages.includes(p),
    ),
    connector_urls: plugin.connector_urls.filter(
      (url) => !prior.connector_urls.includes(url),
    ),
    runs_local_code: plugin.runs_local_code && !prior.runs_local_code,
  };
}

function PackageDetails({ plugin, previous }: Listing) {
  const t = useT();
  const added = addedRequirements(plugin, previous?.review);
  const rows = [
    [t(m.category), added.capabilities.map((c) => t(m[c])).join(" · ")],
    [t(m.requirements), added.requirements.join(", ")],
    [t(m.npm), added.npm_packages.join(", ")],
    [t(m.connectsTo), added.connector_urls.join(", ")],
  ].filter(([, value]) => value);
  return (
    <div className="space-y-4 text-sm [overflow-wrap:anywhere]">
      <p>{plugin.description}</p>
      <div className="flex gap-6 text-xs">
        <span className="text-muted-foreground">{t(m.version)}</span>
        <span>
          {previous ? previous.version + " → " : ""}
          {plugin.version}
        </span>
      </div>
      {rows.length || added.runs_local_code ? (
        <div className="space-y-2 text-xs">
          {previous?.review ? (
            <p className="font-medium">{t(m.added)}</p>
          ) : null}
          {rows.map(([label, value]) => (
            <div className="flex gap-6" key={label}>
              <span className="shrink-0 text-muted-foreground">{label}</span>
              <span>{value}</span>
            </div>
          ))}
          {added.runs_local_code ? (
            <p className="font-medium">{t(m.runsCode)}</p>
          ) : null}
        </div>
      ) : null}
      <p className="text-xs text-muted-foreground">
        {t(previous ? m.updateWarning : m.review)}
      </p>
    </div>
  );
}

export function MarketDialog({
  market,
  onAdded,
  disabled,
}: {
  market: Market;
  onAdded: () => void;
  disabled: boolean;
}) {
  const t = useT();
  const [input, setInput] = useState("");
  const { dialog, mutation, show, error } = market;
  if (!dialog) return null;
  const pending = mutation.isPending;
  const repo = dialog.kind === "add" ? githubRepository(input) : dialog.repo;
  const review = dialog.kind === "review" ? dialog : undefined;

  const title =
    dialog.kind === "add"
      ? t(m.addMarket)
      : dialog.kind === "remove"
        ? t(m.removeMarket)
        : dialog.plugin.name;
  function confirm() {
    if (!dialog || !repo || pending) return;
    if (dialog.kind === "add")
      mutation.mutate({ action: "add", repo }, { onSuccess: onAdded });
    if (dialog.kind === "remove") mutation.mutate({ action: "remove", repo });
    if (dialog.kind === "review")
      mutation.mutate({
        action: "install",
        repo,
        release: dialog.release,
        id: dialog.plugin.id,
        version: dialog.plugin.version,
        sha256: dialog.plugin.sha256,
        previous: dialog.previous?.sha256,
      });
  }
  return (
    <ModalDialog
      size="md"
      title={title}
      onClose={() => show()}
      description={dialog.kind === "add" ? t(m.publicRepo) : dialog.repo}
      footer={
        <>
          <Button disabled={pending} onClick={() => show()}>
            {t(commonMessages.cancel)}
          </Button>
          <Button
            data-voice-risk="never"
            tone={dialog.kind === "remove" ? "danger" : "primary"}
            loading={pending}
            disabled={!repo || (disabled && !!review)}
            onClick={confirm}
          >
            {dialog.kind === "add"
              ? t(m.addMarket)
              : dialog.kind === "remove"
                ? t(commonMessages.remove)
                : t(review?.previous ? m.update : m.install)}
          </Button>
        </>
      }
    >
      <div className="px-5 py-2">
        {dialog.kind === "add" ? (
          <form
            onSubmit={(e) => {
              e.preventDefault();
              confirm();
            }}
          >
            <label className="block space-y-2 text-sm">
              <span>{t(m.repository)}</span>
              <input
                className="h-10 w-full rounded-lg border border-border px-3 outline-none focus-visible:ring-2 focus-visible:ring-ring"
                value={input}
                onChange={(e) => {
                  setInput(e.target.value);
                  mutation.reset();
                }}
                disabled={pending}
                placeholder={t(m.repoHint)}
              />
            </label>
            {input.trim() && !repo ? (
              <p className="mt-2 text-xs text-muted-foreground">
                {t(m.invalid)}
              </p>
            ) : null}
          </form>
        ) : review ? (
          <PackageDetails {...review} />
        ) : (
          <p className="text-sm">{t(m.keepInstalled)}</p>
        )}
        {error ? (
          <p className="mt-3 text-xs text-app-danger" role="alert">
            {error.message}
          </p>
        ) : null}
      </div>
    </ModalDialog>
  );
}

export function availablePlugins(
  market: Market,
  source = market.source,
): Listing[] {
  const installed = new Map(market.state.installed.map((p) => [p.id, p]));
  return market.state.sources.flatMap(({ repo, catalog, icons }) =>
    !catalog || (source && repo !== source)
      ? []
      : catalog.plugins.map((plugin) => ({
          plugin,
          repo,
          release: catalog.release,
          icon: icons?.[plugin.icon_sha256 ?? ""],
          previous: installed.get(plugin.id),
        })),
  );
}

function installStatus(
  item: Listing,
  state: MarketplaceState,
  installed: boolean,
) {
  const { plugin, repo } = item;
  if (
    plugin.manifest_version !== 1 ||
    (plugin.platforms.length && !plugin.platforms.includes(state.platform))
  )
    return "unsupported";
  const old = item.previous;
  if (!old) return installed ? "conflict" : "install";
  if (old.repo !== repo) return "conflict";
  if (old.sha256 === plugin.sha256) return "installed";
  return newerVersion(plugin.version, old.version) ? "update" : "conflict";
}

export function updateAction(market: Market, entries: Listing[], id: string) {
  const entry = entries.find(
    (item) =>
      item.plugin.id === id &&
      installStatus(item, market.state, true) === "update",
  );
  return entry ? () => market.show({ kind: "review", ...entry }) : undefined;
}

export function CatalogRows({
  market,
  items,
  plugins,
  disabled,
  filtered,
}: {
  market: Market;
  items: Listing[];
  plugins: TeamHubLocalComputerPlugin[];
  disabled: boolean;
  filtered: boolean;
}) {
  const t = useT();
  const { state, show } = market;
  const sources = state.sources.filter(
    (s) => !market.source || market.source === s.repo,
  );
  return (
    <>
      {sources
        .filter((s) => s.failed)
        .map((s) => (
          <p
            role="status"
            className="text-xs text-muted-foreground"
            key={s.repo}
          >
            {s.repo} · {t(s.catalog ? m.offlineCache : m.noCatalog)}
          </p>
        ))}
      {items.length ? (
        <ul className="divide-y divide-border">
          {items.map((item) => {
            const { repo, icon, plugin: p } = item;

            const status = installStatus(
              item,
              state,
              plugins.some((o) => o.id === p.id),
            );
            const reason =
              status === "install" || status === "update"
                ? undefined
                : m[status];
            return (
              <li
                className="flex items-center gap-3 py-3.5"
                key={repo + "/" + p.id}
              >
                <PluginIcon capabilities={p.capabilities} iconSvg={icon} />
                <div className="min-w-0 flex-1">
                  <div className="flex items-baseline gap-2">
                    <span className="truncate text-sm font-medium">
                      {p.name}
                    </span>
                    <span className="truncate text-xs text-muted-foreground">
                      {market.source
                        ? p.capabilities.map((cap) => t(m[cap])).join(" · ")
                        : repo}
                    </span>
                  </div>
                  <p className="max-w-[60ch] truncate text-xs leading-5 text-muted-foreground">
                    {p.description}
                  </p>
                </div>
                {reason ? (
                  <span className="max-w-36 text-right text-xs text-muted-foreground">
                    {t(reason)}
                  </span>
                ) : (
                  <Button
                    size="compact"
                    disabled={disabled}
                    onClick={() => show({ kind: "review", ...item })}
                  >
                    {t(m[status])}
                  </Button>
                )}
              </li>
            );
          })}
        </ul>
      ) : (
        <p
          role="status"
          className="py-10 text-center text-sm text-muted-foreground"
        >
          {t(
            market.mutation.isPending
              ? commonMessages.loading
              : filtered
                ? m.noResults
                : sources.some((s) => s.catalog)
                  ? m.emptyCatalog
                  : m.noCatalog,
          )}
        </p>
      )}
    </>
  );
}

export function MarketplaceRows({
  market,
  query,
  onBrowse,
}: {
  market: Market;
  query: string;
  onBrowse: (repo: string) => void;
}) {
  const t = useT();
  const sources = market.state.sources.filter((s) =>
    [s.repo, s.catalog?.name].some((v) => v?.toLowerCase().includes(query)),
  );
  return sources.length ? (
    <ul className="divide-y divide-border">
      {sources.map((s: Marketplace) => {
        const { repo, catalog } = s;
        const cmd = market.mutation.variables;
        return (
          <li key={repo} className="flex items-center gap-3 py-4">
            <button
              className="group flex min-w-0 flex-1 items-center gap-3 text-left"
              onClick={() => onBrowse(repo)}
            >
              <span className="flex size-11 shrink-0 items-center justify-center rounded-xl bg-muted">
                <Icon icon={GithubIcon} size={22} />
              </span>
              <span className="min-w-0 space-y-0.5">
                <span className="flex items-center gap-1">
                  <span className="truncate text-sm font-medium group-hover:underline">
                    {catalog?.name ?? repo}
                  </span>
                  {/* A catalog picks its own name, so only the repository can prove this. */}
                  {repo === defaultMarketplace ? (
                    <Hint text={t(m.official)}>
                      <span
                        aria-label={t(m.official)}
                        className="inline-flex"
                        role="img"
                      >
                        <Icon
                          className="fill-app-info text-background"
                          icon={CheckmarkBadge02Icon}
                          size={16}
                        />
                      </span>
                    </Hint>
                  ) : null}
                </span>
                {catalog ? (
                  <span className="block text-xs text-muted-foreground [overflow-wrap:anywhere]">
                    {t(m.count, { count: catalog.plugins.length })} · {repo}
                  </span>
                ) : null}
                {s.failed ? (
                  <span className="block text-xs text-app-danger">
                    {t(catalog ? m.offlineCache : m.noCatalog)}
                  </span>
                ) : null}
              </span>
            </button>
            <Button
              size="compact"
              loading={
                market.mutation.isPending &&
                cmd?.action === "refresh" &&
                cmd.repo === repo
              }
              disabled={market.mutation.isPending}
              onClick={() =>
                market.mutation.mutate({ action: "refresh", repo })
              }
            >
              {t(m.refresh)}
            </Button>
            {repo !== defaultMarketplace ? (
              <Button
                size="compactIcon"
                tone="ghost"
                disabled={market.mutation.isPending}
                data-voice-risk="never"
                aria-label={t(m.removeMarket)}
                onClick={() => market.show({ kind: "remove", repo })}
              >
                <Icon icon={Delete02Icon} size={16} />
              </Button>
            ) : null}
          </li>
        );
      })}
    </ul>
  ) : (
    <p className="text-sm text-muted-foreground">{t(m.noResults)}</p>
  );
}
