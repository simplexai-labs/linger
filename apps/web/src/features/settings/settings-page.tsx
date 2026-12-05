import {
  AiChipIcon,
  ArrowLeft01Icon,
  LanguageSkillIcon,
  LaptopIcon,
  SmartPhone01Icon,
  Mic01Icon,
  UserIcon,
} from "@hugeicons/core-free-icons";
import { Icon } from "@/components/ui/icon";
import { Suspense, type ReactNode, useState } from "react";
import { Link, NavLink, Outlet, useLocation } from "react-router";

import { Skeleton } from "@/components/ui/skeleton";
import { commonMessages } from "@/i18n/common.messages";
import { useT } from "@/i18n/use-translation";
import { cn } from "@/lib/cn";

import {
  readSettingsReturnState,
  type SettingsReturnState,
} from "./settings-return-to";
import { settingsMessages } from "./settings.messages";

/** Settings is a page in the Space shell: its own sections beside the rail. */
export function SettingsLayout() {
  const { hash, pathname, search, state } = useLocation();
  const t = useT();
  const parsedReturn = readSettingsReturnState(state);
  const currentPath = `${pathname}${search}${hash}`;
  const incomingReturn =
    parsedReturn && parsedReturn.returnTo !== currentPath ? parsedReturn : null;
  const [retainedReturn, setRetainedReturn] =
    useState<SettingsReturnState | null>(incomingReturn);
  if (
    incomingReturn &&
    (incomingReturn.returnTo !== retainedReturn?.returnTo ||
      incomingReturn.returnLabel !== retainedReturn?.returnLabel)
  ) {
    setRetainedReturn(incomingReturn);
  } else if (
    !incomingReturn &&
    retainedReturn &&
    currentPath === retainedReturn.returnTo
  ) {
    setRetainedReturn(null);
  }
  const effectiveReturn = incomingReturn ?? retainedReturn;
  const returnState =
    effectiveReturn && effectiveReturn.returnTo !== currentPath
      ? effectiveReturn
      : null;

  return (
    <div className="flex min-h-0 flex-1 flex-col md:flex-row">
      <aside
        aria-label={t(settingsMessages.navigation)}
        className="flex min-w-0 shrink-0 flex-col border-b border-border px-3 pt-3 pb-2.5 md:w-[228px] md:border-r md:border-b-0 md:py-4"
      >
        {returnState ? (
          <Link
            className="mb-1.5 inline-flex h-7 w-fit max-w-full items-center gap-1.5 rounded-lg px-2 text-xs font-medium text-muted-foreground transition-colors duration-150 hover:bg-muted/70 hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring motion-reduce:transition-none md:mb-2"
            data-settings-return-link=""
            to={returnState.returnTo}
          >
            <Icon className="shrink-0" icon={ArrowLeft01Icon} size={14} />
            <span className="truncate">
              {returnState.returnLabel
                ? t(settingsMessages.backToContext, {
                    context: returnState.returnLabel,
                  })
                : t(commonMessages.back)}
            </span>
          </Link>
        ) : null}
        <div className="flex items-center pb-2 md:pt-0.5 md:pb-3.5">
          <h1 className="px-1 text-base font-semibold md:px-0 md:text-lg">
            {t(settingsMessages.title)}
          </h1>
        </div>
        <nav
          aria-label={t(settingsMessages.sections)}
          className="workspace-scrollbar flex min-h-0 min-w-0 flex-1 flex-nowrap gap-1 overflow-x-auto pb-0.5 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden md:flex-col md:gap-0.5 md:overflow-x-visible md:overflow-y-auto md:pb-0"
        >
          <SettingsLink
            icon={<Icon icon={UserIcon} size={14} />}
            label={t(settingsMessages.account)}
            returnState={returnState}
            to="account"
          />
          <SettingsLink
            icon={<Icon icon={LaptopIcon} size={14} />}
            label={t(settingsMessages.computers)}
            returnState={returnState}
            to="computers"
          />
          <SettingsLink
            icon={<Icon icon={AiChipIcon} size={14} />}
            label={t(settingsMessages.models)}
            returnState={returnState}
            to="models"
          />
          <SettingsLink
            icon={<Icon icon={SmartPhone01Icon} size={14} />}
            label={t(settingsMessages.phones)}
            returnState={returnState}
            to="phones"
          />
          <SettingsLink
            icon={<Icon icon={Mic01Icon} size={14} />}
            label={t(settingsMessages.voice)}
            returnState={returnState}
            to="voice"
          />
          <SettingsLink
            icon={<Icon icon={LanguageSkillIcon} size={14} />}
            label={t(settingsMessages.language)}
            returnState={returnState}
            to="language"
          />
        </nav>
      </aside>
      <div className="workspace-content-viewport workspace-scrollbar flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto px-4 py-4 [scrollbar-gutter:stable] md:px-8 md:py-6">
        <Suspense
          fallback={
            <SettingsSectionLoading
              computers={pathname.endsWith("/settings/computers")}
            />
          }
        >
          <Outlet />
        </Suspense>
      </div>
    </div>
  );
}

function SettingsSectionLoading({ computers }: { computers: boolean }) {
  const t = useT();
  const label = t(
    computers
      ? settingsMessages.loadingComputers
      : settingsMessages.loadingContent,
  );
  return (
    <div
      aria-busy="true"
      aria-label={label}
      className="mx-auto w-full max-w-(--app-settings-width) space-y-4"
      role="status"
    >
      <span className="sr-only">{label}...</span>
      <Skeleton className="h-6 w-40" />
      <Skeleton className="h-40 w-full" />
    </div>
  );
}

function SettingsLink({
  icon,
  label,
  returnState,
  to,
}: {
  icon: ReactNode;
  label: string;
  returnState: SettingsReturnState | null;
  to: string;
}) {
  return (
    <NavLink
      className={({ isActive }) =>
        cn(
          "flex h-8 shrink-0 items-center gap-1.5 whitespace-nowrap rounded-full px-3 text-[13px] transition-colors duration-150 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring motion-reduce:transition-none md:h-[33px] md:gap-2 md:rounded-md md:px-2 md:py-1.5 md:text-sm",
          isActive
            ? "bg-muted font-medium text-foreground"
            : "text-muted-foreground hover:bg-muted/60 hover:text-foreground",
        )
      }
      replace
      state={returnState ?? undefined}
      to={to}
    >
      {icon}
      {label}
    </NavLink>
  );
}
