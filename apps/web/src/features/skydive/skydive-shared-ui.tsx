import { ArrowDown01Icon, ArrowRight01Icon } from "@hugeicons/core-free-icons";
import { type ReactNode, useId, useState } from "react";
import { Link } from "react-router";

import { Icon } from "@/components/ui/icon";
import { cn } from "@/lib/cn";

export function SkydiveCollapsibleRow({
  actions,
  children,
  className,
  label,
  minHeaderHeight = "min-h-10",
  subtitle,
}: {
  actions: (expanded: boolean) => ReactNode;
  children: ReactNode;
  className?: string;
  label: string;
  minHeaderHeight?: string;
  subtitle?: ReactNode;
}) {
  const [expanded, setExpanded] = useState(false);
  const panelId = useId();

  return (
    <section
      aria-label={label}
      className={cn(
        "overflow-hidden transition-colors duration-150 first:rounded-t-2xl last:rounded-b-2xl motion-reduce:transition-none",
        expanded ? "bg-muted/[0.14]" : "hover:bg-muted/30",
        className,
      )}
    >
      <div className="relative px-4 py-3">
        <div
          className={cn(
            "flex items-center justify-between gap-3",
            minHeaderHeight,
          )}
        >
          <button
            aria-controls={panelId}
            aria-expanded={expanded}
            className="flex min-w-0 flex-1 cursor-pointer flex-col rounded-md text-left after:absolute after:inset-0 after:z-[1] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
            onClick={() => setExpanded((prev) => !prev)}
            type="button"
          >
            <span className="text-sm font-medium text-foreground">{label}</span>
            {!expanded && subtitle ? subtitle : null}
          </button>
          <div className="flex shrink-0 items-center gap-2">
            {actions(expanded)}
            <span
              aria-hidden
              className="flex size-7 shrink-0 items-center justify-center rounded-md text-muted-foreground/60"
            >
              <Icon
                className={cn(
                  "transition-transform duration-150 motion-reduce:transition-none",
                  expanded ? "rotate-0" : "-rotate-90",
                )}
                icon={ArrowDown01Icon}
                size={14}
              />
            </span>
          </div>
        </div>
      </div>

      {expanded ? (
        <div
          className="border-t border-border/40 bg-muted/20 px-4 py-3.5"
          id={panelId}
        >
          {children}
        </div>
      ) : null}
    </section>
  );
}

export function SkydiveRadioOptionRow({
  badge,
  checked,
  disabled,
  label,
  onSelect,
}: {
  badge?: string;
  checked: boolean;
  disabled?: boolean;
  label: string;
  onSelect: () => void;
}) {
  return (
    <button
      aria-checked={checked}
      className="flex w-full cursor-pointer items-center justify-between gap-3 px-3.5 py-2.5 text-left transition-colors hover:bg-muted/30 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-default disabled:opacity-60"
      disabled={disabled}
      onClick={() => {
        if (!checked) onSelect();
      }}
      role="radio"
      type="button"
    >
      <span className="flex min-w-0 flex-1 items-center gap-3">
        <span
          aria-hidden="true"
          className={cn(
            "size-4 shrink-0 rounded-full transition-[border-width,border-color] duration-150 motion-reduce:transition-none",
            checked
              ? "border-[5px] border-primary"
              : "border-[1.5px] border-border",
          )}
        />
        <span className="min-w-0 flex-1 truncate text-sm font-medium text-foreground">
          {label}
        </span>
      </span>
      {badge ? (
        <span className="inline-flex shrink-0 items-center gap-1.5 text-xs font-medium text-app-success">
          <span
            aria-hidden="true"
            className="size-1.5 rounded-full bg-app-success"
          />
          {badge}
        </span>
      ) : null}
    </button>
  );
}

export function SkydiveSettingsLinkCard({
  dataAttr,
  label,
  to,
}: {
  dataAttr?: "local" | "stt" | "tts";
  label: string;
  to: string;
}) {
  return (
    <Link
      className="flex items-center justify-between gap-2 rounded-xl bg-card px-3.5 py-2.5 text-xs font-medium text-foreground shadow-outline transition-colors hover:bg-muted/30"
      {...(dataAttr === "local" ? { "data-skydive-inline-local": "" } : {})}
      {...(dataAttr === "stt" ? { "data-skydive-inline-stt": "" } : {})}
      {...(dataAttr === "tts" ? { "data-skydive-inline-tts": "" } : {})}
      to={to}
    >
      <span>{label}</span>
      <Icon
        className="text-muted-foreground/70"
        icon={ArrowRight01Icon}
        size={14}
      />
    </Link>
  );
}
