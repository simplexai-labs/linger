import {
  Add01Icon,
  ArrowDown01Icon,
  FolderOpenIcon,
} from "@hugeicons/core-free-icons";
import {
  defaultMarketplace,
  githubRepository,
  newerVersion,
  type CatalogPlugin,
  type Marketplace,
  type MarketplaceRequest,
  type MarketplaceResult,
  type MarketplaceState,
  type PackageReceipt,
  type PackageReview,
} from "@linger/service-kit/plugin-marketplace";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useEffectEvent, useRef, useState } from "react";

import { ActionMenu } from "@/components/ui/action-menu";
import { Button, buttonClassName } from "@/components/ui/button";
import { FormFeedback } from "@/components/ui/form-feedback";
import { Icon } from "@/components/ui/icon";
import { ModalDialog } from "@/components/ui/modal-dialog";
import { commonMessages } from "@/i18n/common.messages";
import type { Translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";
import { isImeComposition } from "@/lib/ime";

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

export interface Listing {
  plugin: CatalogPlugin;
  repo: string;
  release: string;
  icon?: string;
  previous?: PackageReceipt;
}

export function marketDisplayName(
  source: Marketplace | undefined,
  repo: string,
  t: Translate,
): string {
  if (repo === defaultMarketplace) return t(m.official);
  return source?.catalog?.name || repo;
}

export function useMarketplace(
  id: string | undefined,
  api: MarketApi | undefined,
  browsing: boolean,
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
  const triggerRefresh = useEffectEvent(() => {
    if (!id || opened.current === id || mutation.isPending) return;
    opened.current = id;
    mutation.mutate({ action: "refresh" });
  });

  useEffect(() => {
    if (browsing) triggerRefresh();
  }, [browsing, id]);

  const refreshFailed =
    query.error && mutation.data && "published" in mutation.data;
  return {
    state,
    dialog,
    show,
    mutation,
    error:
      mutation.error ??
      (refreshFailed ? new Error(t(m.refreshAfterInstall)) : query.error),
  };
}

export type Market = ReturnType<typeof useMarketplace>;

export function AddMenu({
  market,
  disabled,
  onImport,
}: {
  market: Market;
  disabled: boolean;
  onImport: () => void;
}) {
  const t = useT();
  return (
    <ActionMenu
      buttonClassName={buttonClassName({ size: "compact", tone: "subtle" })}
      items={[
        {
          label: t(m.localZip),
          voiceRisk: "never",
          icon: <Icon icon={FolderOpenIcon} size={14} />,
          disabled,
          onSelect: onImport,
        },
        {
          label: t(m.addMarket),
          icon: <Icon icon={Add01Icon} size={14} />,
          disabled: market.mutation.isPending,
          onSelect: () => market.show({ kind: "add" }),
        },
      ]}
      label={t(m.add)}
      trigger={
        <>
          {t(m.add)}
          <Icon icon={ArrowDown01Icon} size={14} />
        </>
      }
    />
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
          {previous ? `${previous.version} → ` : ""}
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
  onRemoved,
  disabled,
}: {
  market: Market;
  onAdded: (repo: string) => void;
  onRemoved: (repo: string) => void;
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
    if (dialog.kind === "add") {
      mutation.mutate(
        { action: "add", repo },
        { onSuccess: () => onAdded(repo) },
      );
    }
    if (dialog.kind === "remove") {
      mutation.mutate(
        { action: "remove", repo },
        { onSuccess: () => onRemoved(repo) },
      );
    }
    if (dialog.kind === "review") {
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
  }

  return (
    <ModalDialog
      description={dialog.kind === "add" ? t(m.publicRepo) : dialog.repo}
      footer={
        <>
          <Button data-voice-close disabled={pending} onClick={() => show()}>
            {t(commonMessages.cancel)}
          </Button>
          <Button
            data-voice-risk="never"
            disabled={!repo || (disabled && !!review)}
            loading={pending}
            onClick={confirm}
            tone={dialog.kind === "remove" ? "danger" : "primary"}
          >
            {dialog.kind === "add"
              ? t(m.addMarket)
              : dialog.kind === "remove"
                ? t(commonMessages.remove)
                : t(review?.previous ? m.update : m.install)}
          </Button>
        </>
      }
      onClose={() => show()}
      size="md"
      title={title}
    >
      <div className="px-5 py-2">
        {dialog.kind === "add" ? (
          <form
            onSubmit={(event) => {
              event.preventDefault();
              confirm();
            }}
          >
            <label className="block space-y-2 text-sm">
              <span>{t(m.repository)}</span>
              <input
                className="ui-field-control w-full"
                disabled={pending}
                onChange={(event) => {
                  setInput(event.target.value);
                  mutation.reset();
                }}
                onKeyDown={(event) => {
                  if (event.key === "Enter" && isImeComposition(event)) {
                    event.preventDefault();
                  }
                }}
                placeholder={t(m.repoHint)}
                value={input}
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
          <div className="mt-3">
            <FormFeedback tone="danger">{error.message}</FormFeedback>
          </div>
        ) : null}
      </div>
    </ModalDialog>
  );
}

export function availablePlugins(market: Market, source = ""): Listing[] {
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

export function installStatus(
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
