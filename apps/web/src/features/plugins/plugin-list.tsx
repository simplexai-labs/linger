import {
  ArrowDown01Icon,
  ArrowRight01Icon,
  Cancel01Icon,
  Search01Icon,
  Tick02Icon,
} from "@hugeicons/core-free-icons";
import { Fragment, type MouseEvent, type ReactNode } from "react";
import { Link } from "react-router";

import { ActionMenu } from "@/components/ui/action-menu";
import { Button } from "@/components/ui/button";
import { Icon } from "@/components/ui/icon";
import type { TeamHubPluginCapability } from "@/features/teamhub/teamhub-types";
import type { Translate } from "@/i18n/language";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";
import { isImeComposition } from "@/lib/ime";

import { pluginsMessages } from "./plugins.messages";

// What the installed list and the marketplaces share.

const capabilityOrder = ["runtime", "connector", "skill", "channel"] as const;
const filters = ["all", ...capabilityOrder] as const;

export type PluginFilter = "all" | TeamHubPluginCapability;

export function blurPointerClick(event: MouseEvent<HTMLElement>) {
  if (event.detail > 0) event.currentTarget.blur();
}

export interface Crumb {
  readonly label: string;
  readonly search: string;
}

export function Breadcrumbs({
  current,
  parents,
  replace = false,
}: {
  current: string;
  parents: readonly Crumb[];
  replace?: boolean;
}) {
  return (
    <nav className="flex items-center gap-2 text-sm">
      {parents.map(({ label, search }) => (
        <Fragment key={search}>
          <Link
            className="max-w-52 shrink-0 truncate text-muted-foreground hover:text-foreground"
            onClick={blurPointerClick}
            replace={replace}
            to={{ search }}
          >
            {label}
          </Link>
          <Icon
            className="shrink-0 text-muted-foreground"
            icon={ArrowRight01Icon}
            size={14}
          />
        </Fragment>
      ))}
      <span aria-current="page" className="truncate text-foreground">
        {current}
      </span>
    </nav>
  );
}

export function SearchBox({
  value,
  onChange,
  placeholder,
}: {
  value: string;
  onChange: (value: string) => void;
  placeholder: string;
}) {
  const t = useT();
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
            aria-label={t(pluginsMessages.clearSearch)}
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

export function CategoryDropdown({
  value,
  onChange,
  capabilities,
}: {
  value: PluginFilter;
  onChange: (next: PluginFilter) => void;
  /** The capabilities of each listed plugin, for the count beside a category. */
  capabilities: readonly (readonly TeamHubPluginCapability[])[];
}) {
  const t = useT();
  return (
    <ActionMenu
      buttonClassName="inline-flex h-9 shrink-0 items-center gap-1.5 rounded-md border border-border bg-card px-3 text-xs font-medium text-foreground transition-colors hover:bg-accent focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
      items={filters.map((filter) => ({
        label: t(pluginsMessages[filter]),
        icon: value === filter ? <Icon icon={Tick02Icon} size={14} /> : null,
        trailing: (
          <span className="text-xs text-muted-foreground tabular-nums">
            {filter === "all"
              ? capabilities.length
              : capabilities.filter((list) => list.includes(filter)).length}
          </span>
        ),
        onSelect: () => onChange(filter),
      }))}
      label={t(pluginsMessages.category)}
      trigger={
        <>
          {t(pluginsMessages[value])}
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

export interface TileGroup<T> {
  readonly key: string;
  readonly title?: string;
  readonly items: readonly T[];
}

/** One group per first capability, so a plugin with several appears once. */
export function groupByCapability<T>(
  items: readonly T[],
  getCapabilities: (item: T) => readonly TeamHubPluginCapability[],
  t: Translate,
): TileGroup<T>[] {
  const primary = (item: T) =>
    capabilityOrder.find((id) => getCapabilities(item).includes(id));
  return [...capabilityOrder, undefined]
    .map((id) => ({
      key: id ?? "other",
      title: id && t(pluginsMessages[id]),
      items: items.filter((item) => primary(item) === id),
    }))
    .filter((group) => group.items.length);
}

export function TileGroups<T>({
  groups,
  renderTile,
}: {
  groups: readonly TileGroup<T>[];
  renderTile: (item: T) => ReactNode;
}) {
  return (
    <div className="space-y-7">
      {groups.map(({ key, title, items }) => (
        <section key={key}>
          {title ? (
            <h2 className="mb-2.5 px-4 text-sm font-medium text-muted-foreground">
              {title}
            </h2>
          ) : null}
          <ul
            aria-label={title}
            className="grid grid-cols-1 gap-6 gap-y-2 sm:grid-cols-2"
            data-plugin-group={key}
          >
            {items.map(renderTile)}
          </ul>
        </section>
      ))}
    </div>
  );
}
